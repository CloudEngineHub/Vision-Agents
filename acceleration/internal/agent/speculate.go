package agent

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// speculation is a reply started while the flow controller is still deciding whether the
// words were meant for the agent.
//
// Deciding is a model round trip of its own, and the reply used to wait for it, so every
// answered turn paid for the two one after the other. A speculative reply is asked for
// beside the ruling instead and held on this side of pump, where a guardrail holds one
// too: nothing the model writes is heard, written down or acted on until an answer for the
// same words releases it. Any other ruling drops it, which costs the tokens of a reply
// nobody hears.
type speculation struct {
	// id is what the reply's usage row shares with every other speculative reply to the same
	// turn of the caller's, and kept is set once the reply is spoken: a reply thrown away is
	// billed all the same, and tagged so it can be found.
	id      string
	kept    atomic.Bool
	ready   candidate
	turn    harness.Turn
	harness *harness.Harness
	// model is the reply model beside harness, which a failed request is reported against.
	model *llmrouter.Session
	// history is how long the conversation was when the reply was built on it, and
	// contextVersion tracks documents, deferred tools, and settled subagent notes. A turn
	// that changed either in the meantime is not what the reply answers.
	history        int
	contextVersion uint64
	// extraNote is the missedNote/asideNote already folded into turn.Note when speculated.
	extraNote string
	startedAt time.Time
	ctx       context.Context
	cancel    context.CancelFunc
	// release says what became of the ruling, and is sent on exactly once: true speaks the
	// reply, false drops it. Whoever takes the speculation out of the map sends it.
	release chan bool
	// unified says the reply opens with the tag that rules on it, so no flow controller
	// was asked.
	unified bool
	// preEOT says the reply started before the official end-of-turn bar confirmed, on a
	// pause check that reached the soft p_eot bar with words in hand. adoptedID is the
	// settled candidate ID assigned on adoption before release is sent.
	preEOT    bool
	adoptedID string
	// opinion says the reply rules on words chorus-asr ignored, and where they were said.
	opinion opinion
}

// opinion is which second opinion on chorus-asr's ignore a reply is asked for.
type opinion int

const (
	// noOpinion is a reply chorus-asr's ignore has nothing to do with.
	noOpinion opinion = iota
	// onQuietFloor rules on words chorus-asr ignored with the agent quiet: its [respond] is
	// the reply the caller hears.
	onQuietFloor
	// overAgent rules on words chorus-asr let the agent talk through: its [respond] stops
	// the agent, and the words are then answered as any that interrupt it are.
	overAgent
	// afterStop rules on the words a stop over the agent was ruled on, once it has stopped:
	// its [respond] is the reply the caller hears, and its [ignore] says they only told it
	// to stop.
	afterStop
)

// secondOpinion puts words chorus-asr ignored to the reply model, and reports whether it
// did: the reply's tag is then the ruling, and chorus-asr's is not acted on. Chorus-asr
// hears the audio and not the conversation, so it cannot tell a caller answering the agent
// ("So exactly.") from the room, and it let the agent talk through "Can you stop?" for 18 s
// (session test-d3ca41d7); the reply model reads the conversation and is told what
// chorus-asr made of the sound.
//
// With the agent quiet it is the reply's own request: one that opens with [respond] is what
// the caller hears. Over the agent it only rules, on words that are more than a murmur
// (takesFloor), and not while the reply is still being written: its [respond] stops the
// agent, and the answer is asked for as after any interruption.
func (a *Agent) secondOpinion(current *harness.Harness, ruling harness.Decided) bool {
	if ruling.Ruler != harness.Heard || ruling.Disposition != harness.Ignore || ruling.Err != nil || ruling.SecondOpinion {
		return false
	}
	ready, ok := a.converse.settled(ruling.CandidateID)
	if !ok || words(ready.Text) == "" || overlapNoise(ready.Text) ||
		a.isShortEchoPrefix(stt.Transcript{AudioDurationMs: 1000}, ready.Text) {
		return false
	}
	asking := onQuietFloor
	if state := a.floor(); !state.Quiet || state.PlayoutPending {
		if !takesFloor(ready.Text) {
			return false
		}
		asking = overAgent
	}
	a.mu.Lock()
	asked := a.speculations[ready.ID] != nil && a.speculations[ready.ID].opinion != noOpinion
	anotherVoice := a.anotherVoiceLocked(ready)
	a.mu.Unlock()
	// The reply agreed with chorus-asr: its ignore is acted on as chorus-asr's.
	if asked {
		return false
	}
	return a.speculate(current, ready, false, anotherVoice, asking)
}

// speculate starts the reply to a settled turn before the flow controller has ruled on it.
//
// It only does so for a turn the agent would simply answer: nothing of the agent's own is
// still going out, the words are the caller's and finished, and no guardrail has to see
// them before the model does. Only the newest words are worth a reply, so whatever was
// speculated on before them is dropped: it is about to be superseded anyway.
//
// It runs before the ruling is asked for, so a ruling that comes back at once still finds
// the reply it is about.
//
// With UnifiedReplies the reply also rules on the words, and it reports true: nobody else
// is asked, so the caller must not ask the flow controller as well. With chorus-asr its
// ruling, made from the audio, decides the turn, and the reply rules only as the second
// opinion on words it ignored (secondOpinion), told so.
func (a *Agent) speculate(current *harness.Harness, ready candidate, speaking, anotherVoice bool, asking opinion) bool {
	unified := asking != noOpinion || a.options.UnifiedReplies && a.audioFloor == nil
	if !a.options.SpeculativeReplies && !unified {
		return false
	}
	if a.options.Text || a.options.Guardrail != nil || speaking || (anotherVoice && !unified) ||
		ready.Unfinished || strings.TrimSpace(ready.Text) == "" {
		a.cancelPreSpeculation(ready.Participant.ID)
		return false
	}

	var aside string
	if asking != overAgent && a.converse != nil {
		aside = a.converse.peekAside(ready.Participant.ID)
	}
	a.mu.Lock()
	if a.closed || a.harness != current || a.replies == nil || a.generating || a.switching.Load() || a.introduction != nil || callsOpen(a.history) {
		a.mu.Unlock()
		a.cancelPreSpeculation(ready.Participant.ID)
		return false
	}
	var extraNote string
	if asking != overAgent {
		extraNote = joinNotes(missedNote(a.missedLocked(ready.Participant)), asideNote(aside))
	}
	note := joinNotes(extraNote, a.duplex.Note(ready.Confidence))
	if unified {
		var parts []string
		switch asking {
		case overAgent:
			// Over the agent the model only decides whether to stop its still-playing reply;
			// UnifiedNote and UnifiedReminder instruct it to [respond] to short finished
			// replies addressed to it, which contradicts TalkedThroughNote.
			parts = append(parts, harness.TalkedThroughNote)
		case afterStop:
			// StoppedNote states its own [ignore]/[respond] contract without UnifiedNote's
			// bias towards [respond] on short utterances such as a bare "Stop.".
			parts = append(parts, harness.StoppedNote)
		default:
			parts = append(parts, harness.UnifiedNote)
		}
		if anotherVoice {
			parts = append(parts, harness.AnotherVoiceNote)
		}
		if asking == onQuietFloor {
			parts = append(parts, harness.HeardIgnoredNote)
		}
		if note != "" {
			parts = append(parts, note)
		}
		if asking != overAgent && asking != afterStop {
			// The reminder to rule first goes with this reply alone, after the caller's words,
			// which are kept as they were said.
			parts = append(parts, harness.UnifiedReminder)
		}
		note = strings.Join(parts, "\n\n")
	} else {
		// Reuse a pre-EOT speculation already running for these words rather than starting
		// a second reply request.
		for id, existing := range a.speculations {
			if existing.preEOT && existing.harness == current && existing.history == len(a.history) &&
				existing.contextVersion == a.contextVersion &&
				existing.ready.Participant.ID == ready.Participant.ID &&
				sameWords(existing.ready.Text, ready.Text) && sameWords(existing.ready.Said(), ready.Said()) &&
				existing.turn.Note == note {
				delete(a.speculations, id)
				stale := a.takePrefetchesLocked()
				a.speculations[ready.ID] = existing
				a.mu.Unlock()
				for _, dropped := range stale {
					dropped.drop()
				}
				return false
			}
		}
	}
	stale := a.takePrefetchesLocked()
	said := a.userTurnLocked(ready.Participant, ready.Said(), 0)
	people := len(a.speakers)
	if said.Speaker != "" && people == 1 {
		// The second person's first turn: the reply is written as the turn will be answered,
		// told about them, without counting them before the ruling says it is answered.
		people = 2
	}
	instructions := a.prompted()
	tell := a.tellLocked(ready.ID, people)
	ctx, cancel := context.WithCancel(a.ctx)
	if a.speculating == "" {
		a.speculating = uuid.NewString()
	}
	a.speculated++
	spec := &speculation{
		id:             a.speculating,
		ready:          ready,
		harness:        current,
		model:          a.llm,
		history:        len(a.history),
		contextVersion: a.contextVersion,
		extraNote:      extraNote,
		turn: harness.Turn{
			ID:           ready.ID,
			Instructions: instructions,
			Tell:         tell,
			History:      append(a.replayLocked(), named(said)),
			Documents:    a.pinnedLocked(),
			Note:         note,
			Generation:   a.speculated,
			NoTools:      asking == overAgent,
			ReadOnly:     asking == overAgent,
		},
		startedAt: time.Now(),
		ctx:       ctx,
		cancel:    cancel,
		release:   make(chan bool, 1),
		unified:   unified,
		opinion:   asking,
	}
	spec.turn.Attributes = spec.attributes
	if existing := a.speculations[ready.ID]; existing != nil {
		stale = append(stale, existing)
	}
	a.speculations[ready.ID] = spec
	a.pumps.Add(1)
	a.mu.Unlock()

	for _, dropped := range stale {
		dropped.drop()
	}
	goroutine.Go(a.ctx, func() { a.runSpeculation(spec) })
	return unified
}

// runSpeculation asks for the reply and holds it until the ruling says what to do with it.
// Once released it is drained exactly as startReply drains a reply asked for afterwards.
func (a *Agent) runSpeculation(spec *speculation) {
	defer a.pumps.Done()

	turn := spec.turn
	a.mu.Lock()
	if adopted := spec.adoptedID; adopted != "" {
		turn.ID = adopted
	}
	a.mu.Unlock()
	origID := turn.ID
	rekeyed := origID
	stream, err := spec.harness.Respond(spec.ctx, turn)
	a.mu.Lock()
	adoptedAfter := spec.adoptedID
	if adoptedAfter != "" && adoptedAfter != rekeyed {
		// Rekey under a.mu before checking a.abandoned so abandonReply cannot slip between
		// Rekey and ReleaseTalkedOver.
		spec.harness.Rekey(rekeyed, adoptedAfter)
		rekeyed = adoptedAfter
	}
	_, abandonedAfter := a.abandoned[adoptedAfter]
	a.mu.Unlock()
	if abandonedAfter {
		spec.harness.ReleaseTalkedOver(adoptedAfter)
	}
	if spec.unified {
		a.ruleFromLead(spec, stream, err)
	}
	if spec.opinion == overAgent {
		// An over-agent second opinion is never spoken as a reply. If the model stopped
		// right after its opening tag, drain the completion event so telemetry records
		// success=true; cancel immediately on any extra output (text, reasoning, or tool call).
		defer spec.cancel()
		if stream != nil {
			defer stream.Close()
			for stream.Next() {
				switch ev := stream.Current().(type) {
				case llm.OutputTextDelta:
					if strings.TrimSpace(ev.Delta) == "" {
						continue
					}
				case llm.ResponseCreated, llm.ResponseCompleted, llm.ResponseFailed:
					continue
				}
				spec.cancel()
				stream.Close()
				for stream.Next() {
				}
				break
			}
		}
		a.mu.Lock()
		if a.speculations[spec.ready.ID] == spec {
			delete(a.speculations, spec.ready.ID)
		}
		a.mu.Unlock()
		return
	}

	var speak bool
	select {
	case speak = <-spec.release:
	case <-spec.ctx.Done():
	}
	if !speak {
		// Read out to its end, which is what records it: what it generated before it was
		// dropped is billed.
		if stream != nil {
			stream.Close()
			for stream.Next() {
			}
		}
		if !spec.turn.ReadOnly {
			spec.harness.Forget(rekeyed, spec.turn.Generation)
		}
		return
	}

	a.mu.Lock()
	turnID := spec.adoptedID
	a.mu.Unlock()
	if turnID == "" {
		turnID = origID
	}
	if turnID != rekeyed {
		spec.harness.Rekey(rekeyed, turnID)
	}
	defer a.finishGenerate(turnID)
	if err != nil {
		if spec.ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		replies := a.replies
		a.mu.Unlock()
		replies <- createFailed(turnID, spec.model, err)
		replies <- llm.ResponseCompleted{Response: llm.Response{ID: turnID, Status: llm.StatusFailed}}
		return
	}

	a.mu.Lock()
	a.streams[turnID] = stream
	_, abandoned := a.abandoned[turnID]
	closed := a.closed
	a.mu.Unlock()
	if abandoned || closed {
		stream.Close()
	}
	// A unified reply was ruled on from its first stream's lead; a second stream would be
	// spoken without a ruling of its own.
	var again func() (*llm.Stream, error)
	if !spec.unified {
		again = func() (*llm.Stream, error) {
			if err := spec.ctx.Err(); err != nil {
				return nil, err
			}
			retryTurn := spec.turn
			retryTurn.ID = turnID
			return spec.harness.Respond(spec.ctx, retryTurn)
		}
	}
	a.pumpAs(origID, turnID, stream, again)
}

// adoptSpeculation answers a turn with the reply already started for it, and reports
// whether there was one to use. It is not used when the answer carries a note the reply
// was not written with, when the conversation moved on while the flow controller decided,
// or when something else took the floor in the meantime: those are answered the ordinary
// way, from the start.
//
// When it is not used, speculated is the id of the speculative replies thrown away on the
// turn, which the answer asked for instead shares, and empty when nothing was speculated.
func (a *Agent) adoptSpeculation(ready candidate, note string) (adopted bool, speculated string) {
	// Read like at every site that counts a caller turn. No test reaches this with the edge busy:
	// speculate refuses while the agent speaks and a reply under way makes usable false, so
	// the edge can fill between the two only by speech that is neither.
	drained := !a.waitingForPlayout()
	a.mu.Lock()
	// The turn is answered here, with the reply started for it or another, so whatever is
	// speculated on next is a turn of its own.
	speculated, a.speculating = a.speculating, ""
	spec, known := a.speculations[ready.ID]
	if !known {
		a.mu.Unlock()
		return false, speculated
	}
	delete(a.speculations, ready.ID)
	noteOK := note == spec.extraNote || (spec.unified && note == joinNotes(ambiguousNote, spec.extraNote))
	usable := spec.opinion != overAgent && noteOK && !a.closed && !a.generating && !a.switching.Load() &&
		a.harness == spec.harness && len(a.history) == spec.history && a.contextVersion == spec.contextVersion &&
		sameWords(ready.Text, spec.ready.Text) && sameWords(ready.Said(), spec.ready.Said())
	if !usable {
		a.mu.Unlock()
		spec.drop()
		return false, spec.id
	}
	a.heardLocked(drained)
	a.keepTurnLocked(ready.Participant, ready.Said(), 0, nil, false)
	spec.adoptedID = ready.ID
	if spec.turn.ID != ready.ID {
		// Rekey under a.mu before speakingTurn = ready.ID becomes visible, so an immediate
		// abandonReply releases notes claimed by the pre-EOT request under ready.ID.
		spec.harness.Rekey(spec.turn.ID, ready.ID)
		if told, ok := a.telling[spec.turn.ID]; ok {
			delete(a.telling, spec.turn.ID)
			a.telling[ready.ID] = told
		}
	}
	a.speakingTurn = ready.ID
	a.clearTailHeardLocked()
	a.generating = true
	a.toolRounds = 0
	a.toolReply = false
	a.asked = options.LLM{}
	a.sender = routing.Caller{}
	a.scheduled = false
	a.lastParticipant = ready.Participant
	a.lastWriter = writer{}
	a.heardCaller = true
	a.generatingCancel[ready.ID] = spec.cancel
	a.mu.Unlock()

	// The model is counted as starting now, when the ruling came back, so the decision is
	// still measured in full and the head start shows up as a shorter wait for the model.
	at := time.Now()
	a.turns.started(ready.ID, kindCaller)
	a.turns.begin(ready.ID, ready.Participant, ready.ReadyAt, ready.RevisedAt, ready.STTLatencyMs)
	a.turns.modelStarted(ready.ID, at)
	a.emitter.Send(Responding{TurnID: ready.ID, Participant: ready.Participant, Prompt: ready.Said()})
	a.logger.Debug("answering with a reply started before the ruling",
		"turn", ready.ID, "head_start_ms", at.Sub(spec.startedAt).Milliseconds())
	spec.kept.Store(true)
	spec.release <- true
	return true, ""
}

// preSpeculate starts a speculative reply before the official end-of-turn bar confirms,
// when a free-floor pause check reaches the soft p_eot bar with words in hand. The reply
// stays held until the final settles with the same words and the ruling adopts it, and is
// cancelled cleanly if the caller resumes speaking.
func (a *Agent) preSpeculate(participant stt.Participant, text string) {
	text = strings.TrimSpace(text)
	if !a.options.SpeculativeReplies || a.options.Text || a.options.Guardrail != nil ||
		text == "" || a.speechPending() {
		return
	}
	var aside string
	if a.converse != nil {
		aside = a.converse.peekAside(participant.ID)
	}
	a.mu.Lock()
	if a.closed || a.harness == nil || a.replies == nil || a.generating || a.switching.Load() || a.talkingLocked() || a.introduction != nil || callsOpen(a.history) {
		a.mu.Unlock()
		return
	}
	current := a.harness
	extraNote := joinNotes(missedNote(a.missedLocked(participant)), asideNote(aside))
	for _, existing := range a.speculations {
		if existing.preEOT && existing.harness == current && existing.history == len(a.history) &&
			existing.contextVersion == a.contextVersion && existing.extraNote == extraNote &&
			existing.ready.Participant.ID == participant.ID && sameWords(existing.ready.Text, text) {
			a.mu.Unlock()
			return
		}
	}
	ready := candidate{ID: uuid.NewString(), Participant: participant, Text: text}
	stale := a.takePrefetchesLocked()
	said := a.userTurnLocked(ready.Participant, ready.Said(), 0)
	people := len(a.speakers)
	if said.Speaker != "" && people == 1 {
		people = 2
	}
	instructions := a.prompted()
	tell := a.tellLocked(ready.ID, people)
	ctx, cancel := context.WithCancel(a.ctx)
	if a.speculating == "" {
		a.speculating = uuid.NewString()
	}
	a.speculated++
	spec := &speculation{
		id:             a.speculating,
		ready:          ready,
		harness:        current,
		model:          a.llm,
		history:        len(a.history),
		contextVersion: a.contextVersion,
		extraNote:      extraNote,
		turn: harness.Turn{
			ID:           ready.ID,
			Instructions: instructions,
			Tell:         tell,
			History:      append(a.replayLocked(), named(said)),
			Documents:    a.pinnedLocked(),
			Note:         joinNotes(extraNote, a.duplex.Note(0)),
			Generation:   a.speculated,
		},
		startedAt: time.Now(),
		ctx:       ctx,
		cancel:    cancel,
		release:   make(chan bool, 1),
		preEOT:    true,
	}
	spec.turn.Attributes = spec.attributes
	if existing := a.speculations[ready.ID]; existing != nil {
		stale = append(stale, existing)
	}
	a.speculations[ready.ID] = spec
	a.pumps.Add(1)
	a.mu.Unlock()

	for _, dropped := range stale {
		dropped.drop()
	}
	goroutine.Go(a.ctx, func() { a.runSpeculation(spec) })
}

// cancelPreSpeculation drops any pre-EOT speculation for participantID, called when the
// caller resumes speaking before the turn ends.
func (a *Agent) cancelPreSpeculation(participantID string) {
	a.mu.Lock()
	var dropped []*speculation
	for id, spec := range a.speculations {
		if spec.preEOT && spec.ready.Participant.ID == participantID {
			delete(a.speculations, id)
			dropped = append(dropped, spec)
		}
	}
	a.mu.Unlock()
	for _, spec := range dropped {
		spec.drop()
	}
}

// stopSpeculating ends the turn speculative replies were being started for, which a ruling
// not to answer it does: whatever is speculated on next is a turn of its own.
func (a *Agent) stopSpeculating() {
	a.mu.Lock()
	a.speculating = ""
	a.mu.Unlock()
}

// attributes are what the reply's usage row says about it: the turn it speculated on, and
// whether it was spoken.
func (s *speculation) attributes() map[string]string {
	return map[string]string{
		routing.AttributeSpeculation: s.id,
		routing.AttributeKept:        strconv.FormatBool(s.kept.Load()),
	}
}

// dropSpeculation drops the reply started for a turn the ruling did not answer.
func (a *Agent) dropSpeculation(candidateID string) {
	if candidateID == "" {
		return
	}
	a.mu.Lock()
	spec, known := a.speculations[candidateID]
	delete(a.speculations, candidateID)
	a.mu.Unlock()
	if known {
		spec.drop()
	}
}

// dropSpeculations drops every reply still waiting on a ruling. A pipeline being released
// waits for every reply goroutine, and a held one would otherwise wait for a ruling that
// is never coming.
func (a *Agent) dropSpeculations() {
	a.mu.Lock()
	stale := a.takeSpeculationsLocked()
	a.mu.Unlock()
	for _, spec := range stale {
		spec.drop()
	}
}

// dropPrefetches drops only optional speculative prefetches (!unified), leaving sole-ruler
// requests (UnifiedReplies, secondOpinion, afterStop) intact so their candidates are never
// orphaned without a Decided event.
func (a *Agent) dropPrefetches() {
	a.mu.Lock()
	stale := a.takePrefetchesLocked()
	a.mu.Unlock()
	for _, spec := range stale {
		spec.drop()
	}
}

// takePrefetchesLocked empties only optional prefetches (!unified) and returns them for dropping.
// The caller holds the lock.
func (a *Agent) takePrefetchesLocked() []*speculation {
	var stale []*speculation
	for id, spec := range a.speculations {
		if spec.unified {
			continue
		}
		delete(a.speculations, id)
		stale = append(stale, spec)
	}
	return stale
}

// hasUnifiedSpeculationLocked reports whether any sole-ruler request (UnifiedReplies,
// secondOpinion, afterStop) is still in flight. The caller holds the lock.
func (a *Agent) hasUnifiedSpeculationLocked() bool {
	for _, spec := range a.speculations {
		if spec.unified {
			return true
		}
	}
	return false
}

// takeSpeculationsLocked empties all held replies (for full teardown) and returns them for dropping.
// The caller holds the lock.
func (a *Agent) takeSpeculationsLocked() []*speculation {
	stale := make([]*speculation, 0, len(a.speculations))
	for id, spec := range a.speculations {
		delete(a.speculations, id)
		stale = append(stale, spec)
	}
	return stale
}

// drop lets go of a held reply. Only whoever took it out of the map calls this, so it
// happens once.
func (s *speculation) drop() {
	s.release <- false
	s.cancel()
}

// ruleFromLead reads the tag a unified reply opened with and reports it as the ruling on
// its words. The tag is taken off the reply, which is then spoken or dropped exactly as a
// speculative one is once a controller has ruled.
func (a *Agent) ruleFromLead(spec *speculation, stream *llm.Stream, err error) {
	releaseOverAgent := func() {
		if spec.opinion != overAgent {
			return
		}
		// Unregister before delivering Decided so consumeHarness's dropSpeculation does
		// not cancel spec.ctx mid-drain, and quiesce() is unblocked right away.
		a.mu.Lock()
		if a.speculations[spec.ready.ID] == spec {
			delete(a.speculations, spec.ready.ID)
		}
		a.mu.Unlock()
	}
	if err != nil {
		if spec.ctx.Err() == nil {
			took := float64(time.Since(spec.startedAt).Microseconds()) / 1000
			if spec.opinion == onQuietFloor || spec.opinion == overAgent {
				// Chorus-asr already ruled Ignore; do not fail open into a false barge-in or
				// reply to background noise on a transient LLM error.
				a.logger.Warn("second opinion failed, keeping chorus-asr ignore",
					"candidate", spec.ready.ID, "took_ms", took)
				releaseOverAgent()
				spec.harness.Rule(harness.Decided{
					CandidateID:   spec.ready.ID,
					Disposition:   harness.Ignore,
					Floor:         harness.Continue,
					Ruler:         harness.Heard,
					SecondOpinion: true,
					TookMs:        took,
				})
				return
			}
			spec.harness.Rule(harness.Decided{
				CandidateID:   spec.ready.ID,
				Err:           err,
				SecondOpinion: spec.opinion != noOpinion,
				TookMs:        took,
			})
		}
		return
	}
	lead := stream.Lead(harness.UnifiedLead)
	disposition, from, to := harness.ParseUnified(lead)
	stream.Cut(from, to)
	if spec.ctx.Err() != nil {
		return
	}
	took := float64(time.Since(spec.startedAt).Microseconds()) / 1000
	a.logger.Debug("the reply ruled on its own turn",
		"candidate", spec.ready.ID, "disposition", disposition, "lead", lead, "took_ms", took)
	ruling := harness.Decided{
		CandidateID:   spec.ready.ID,
		Disposition:   disposition,
		Floor:         harness.Continue,
		SecondOpinion: spec.opinion != noOpinion,
		TookMs:        took,
	}
	if spec.opinion == overAgent {
		// Words still coming are no reason to stop either: over the agent it is stop or go on.
		if disposition == harness.Wait {
			ruling.Disposition = harness.Ignore
		}
		if ruling.Disposition != harness.Ignore {
			ruling.Floor = harness.Stop
		}
		releaseOverAgent()
	}
	// Agreeing with chorus-asr's ignore, the words are set aside as it had them: heard, and
	// kept for the next reply to see.
	if spec.opinion != noOpinion && ruling.Disposition == harness.Ignore {
		ruling.Ruler = harness.Heard
	}
	spec.harness.Rule(ruling)
}
