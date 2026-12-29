package agent

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// finishedKept is how many finished syntheses the agent remembers, so a delta sent for one
// after it settled does not open it again. Only the last few can be sent to: a turn's
// syntheses settle within it.
const finishedKept = 64

// MessageSpan is where an utterance is in the text of the Chat message its reply is written
// into, in Unicode code points: from Start up to End. The voice is sent other words than
// the message holds (a direction a voice acts, "last four digits, 1234" for "last four
// 1234", sentences without the space between them), so a page revealing the message as it
// is heard goes by this rather than by how much the voice said.
type MessageSpan struct {
	Start, End int
}

// inflightChunk is an audio chunk whose edge publish has not returned yet. Holding its
// base publishedUs alongside its queue instant and pause snapshot lets a reader measure
// what could have played before the cut without double-counting or dropping audio across
// the publish return.
type inflightChunk struct {
	baseUs        int64
	queuedAt      time.Time
	pausedAtQueue time.Duration
	durationUs    int64
	unmarked      bool
}

// utterance is one synthesis on its way to the caller, kept so that the moment it starts
// being heard can be reported with what it says (Speaking), and how much of it was heard
// if it is cut off (Interrupted).
type utterance struct {
	agent       *Agent
	turnID      string
	synthesisID string
	// text is what the voice has been sent for it, and message where that is in the
	// reply's message. Agent.mu guards both, and timings when the voice reports word alignment.
	text    string
	message MessageSpan
	timings []tts.WordTiming
	// closed is set once a streaming voice was told the utterance is over. Agent.mu guards it.
	closed bool
	// cutAt and cutPaused record when the utterance was interrupted and the cumulative
	// soft-pause duration at that instant, so a chunk publish returning after the cut
	// measures what was heard up to the cut even after dropSpeech clears an active pause.
	// Agent.mu guards both.
	cutAt     time.Time
	cutPaused time.Duration
	// published is set once any of its audio went to the edge.
	published atomic.Bool
	// abandoned is set once its turn is abandoned, checked lock-free under the edge queue lock
	// so chunks already in flight across DropSpeech cannot enqueue after an interruption.
	abandoned atomic.Bool
	// publishedUs is how much of its audio went to the edge, in microseconds.
	publishedUs atomic.Int64
	// inflight holds the chunk whose publish is currently waiting in the edge, stored lock-free
	// so a gated edge's predicate can mark it under the edge lock without taking Agent.mu.
	inflight atomic.Pointer[inflightChunk]
	// pulledAt is when the track took its first audible frame, in Unix nanoseconds, zero
	// until it has. The edge may report that more than once. pausedAtStart snapshots the
	// agent's cumulative soft-pause duration when pulledAt is set so earlier pauses are not
	// subtracted from later sentences.
	pulledAt      atomic.Int64
	pausedAtStart time.Duration
	// mu is held while Speaking is sent, so the Spoke after it cannot overtake it.
	mu        sync.Mutex
	announced bool
}

func (u *utterance) FirstFrameQueued(time.Time) {}

// FirstAudiblePulled runs on the track's goroutine, or the voice's for an edge that cannot
// say, and neither may wait on a consumer, so Speaking is sent from a goroutine of its own.
func (u *utterance) FirstAudiblePulled(at time.Time) {
	if u.pulledAt.Load() != 0 {
		return
	}
	if u.agent == nil {
		u.pulledAt.CompareAndSwap(0, at.UnixNano())
		return
	}
	u.agent.mu.Lock()
	if u.pulledAt.Load() != 0 {
		u.agent.mu.Unlock()
		return
	}
	u.pausedAtStart = u.agent.pausedTotalAtLocked(at)
	u.pulledAt.Store(at.UnixNano())
	u.agent.mu.Unlock()
	goroutine.Go(u.agent.ctx, func() { u.agent.announce(u, at, 0) })
}

// firstAudiblePulledAt records the first audible instant for an unmarked edge whose first
// chunk was queued at at, pairing it with the cumulative pause snapshot taken at queue time
// because soft pauses may have started and resumed while the publish waited.
func (u *utterance) firstAudiblePulledAt(at time.Time, pausedAtQueue time.Duration) {
	if u == nil || u.pulledAt.Load() != 0 {
		return
	}
	if u.agent == nil {
		u.pulledAt.CompareAndSwap(0, at.UnixNano())
		return
	}
	u.agent.mu.Lock()
	if u.pulledAt.Load() != 0 {
		u.agent.mu.Unlock()
		return
	}
	u.pausedAtStart = pausedAtQueue
	u.pulledAt.Store(at.UnixNano())
	u.agent.mu.Unlock()
	goroutine.Go(u.agent.ctx, func() { u.agent.announce(u, at, 0) })
}

// marks is what the edge is told to report the utterance's first frames to, nil once the
// track has taken them.
func (u *utterance) marks() PlayoutMarks {
	if u == nil || u.pulledAt.Load() != 0 {
		return nil
	}
	return u
}

// sent notes a chunk of it published to the edge, and reports whether it was the first.
// It runs once per chunk on the goroutine publishing, and costs two atomic operations.
func (u *utterance) sent(durationMs float64) (first bool) {
	if u == nil {
		return false
	}
	u.publishedUs.Add(int64(durationMs * 1000))
	return !u.published.Swap(true)
}

// beginPublish marks a chunk of durationMs as accepted by the edge at queuedAt with the
// cumulative soft-pause snapshot pausedAtQueue, so a cut arriving while the publish waits
// for room counts what could have played of it. unmarked is true when the edge reports no
// playout marks and queuedAt is also the first audible instant.
func (u *utterance) beginPublish(queuedAt time.Time, pausedAtQueue time.Duration, durationMs float64, unmarked bool) {
	if u == nil {
		return
	}
	u.inflight.Store(&inflightChunk{
		baseUs:        u.publishedUs.Load(),
		queuedAt:      queuedAt,
		pausedAtQueue: pausedAtQueue,
		durationUs:    int64(durationMs * 1000),
		unmarked:      unmarked,
	})
}

// clearInflight drops the in-flight chunk once its publish has returned and any committed
// audio and first-audible mark have been recorded.
func (u *utterance) clearInflight() {
	if u == nil {
		return
	}
	u.inflight.Store(nil)
}

// startedAtLocked is when the caller could first hear u, in Unix nanoseconds, along with
// the cumulative soft-pause duration at that instant and whether u has started. On an edge
// without playout marks whose first chunk is still publishing, it falls back to that chunk's
// queue instant and pause snapshot. Agent.mu must be held.
func (u *utterance) startedAtLocked() (pulled int64, pausedAtStart time.Duration, ok bool) {
	if u == nil {
		return 0, 0, false
	}
	if pulled := u.pulledAt.Load(); pulled != 0 {
		return pulled, u.pausedAtStart, true
	}
	if cur := u.inflight.Load(); cur != nil && cur.unmarked {
		return cur.queuedAt.UnixNano(), cur.pausedAtQueue, true
	}
	// A concurrent publish without an agent can commit pulledAt and clear inflight between
	// the two atomic loads above, so re-check pulledAt before concluding u has not started.
	if pulled := u.pulledAt.Load(); pulled != 0 {
		return pulled, u.pausedAtStart, true
	}
	return 0, 0, false
}

// publishedMsAtLocked is how much of u's audio could have played by now, given the agent's
// cumulative soft-pause duration pausedAtNow at that instant: every completed publish, plus
// the part of an in-flight chunk that could have played between its queuing and now,
// excluding muted pauses. Agent.mu must be held.
func (u *utterance) publishedMsAtLocked(now time.Time, pausedAtNow time.Duration) float64 {
	if u == nil {
		return 0
	}
	if cur := u.inflight.Load(); cur != nil {
		elapsed := now.Sub(cur.queuedAt)
		if u.agent != nil {
			elapsed -= max(0, pausedAtNow-cur.pausedAtQueue)
		}
		playedUs := max(int64(0), min(cur.durationUs, elapsed.Microseconds()))
		return float64(cur.baseUs+playedUs) / 1000
	}
	return float64(u.publishedUs.Load()) / 1000
}

// heardBy is how much of u had been heard by now, in milliseconds, using the agent's live
// cumulative soft-pause duration at now. Agent.mu must be held.
func (u *utterance) heardBy(now time.Time) (float64, bool) {
	if u == nil {
		return 0, false
	}
	var pausedAtNow time.Duration
	if u.agent != nil {
		pausedAtNow = u.agent.pausedTotalAtLocked(now)
	}
	return u.heardAtLocked(now, pausedAtNow)
}

// heardAtLocked is how much of it had been heard by now, in milliseconds, given the agent's
// cumulative soft-pause duration pausedAtNow at that instant: from when the track took its
// first audible frame, excluding muted pause intervals, and never more than was published or
// could have played of an in-flight chunk. False for one the track has not started on.
// Agent.mu must be held.
func (u *utterance) heardAtLocked(now time.Time, pausedAtNow time.Duration) (float64, bool) {
	if u == nil {
		return 0, false
	}
	pulled, pausedAtStart, ok := u.startedAtLocked()
	if !ok {
		return 0, false
	}
	pulledAt := time.Unix(0, pulled)
	elapsed := now.Sub(pulledAt)
	if u.agent != nil {
		elapsed -= max(0, pausedAtNow-pausedAtStart)
	}
	heard := float64(elapsed) / 1e6
	return max(0, min(heard, u.publishedMsAtLocked(now, pausedAtNow))), true
}

// publishChunk sends pcm of heard's turn to the edge, tracking it while the publish waits so
// a cut arriving mid-publish measures what could have played before it. It returns when the
// chunk was queued, whether the turn was abandoned by the time the publish returned, and the
// edge error. ErrCallLeft is returned without failing the agent or counting the chunk.
func (a *Agent) publishChunk(turnID string, heard *utterance, pcm audio.PcmData, durationMs float64) (queued time.Time, cut bool, err error) {
	queued = time.Now()
	pausedAtQueue := a.pausedTotalSnapshotAt(queued)
	marked, marks := a.options.Edge.(MarkedPlayout)
	gated, hasGate := a.options.Edge.(GatedPlayout)
	playoutMarks := a.carried.marked(withUtterance(a.turns.marksFor(turnID), heard))
	took := true
	if hasGate {
		var abandoned func() bool
		if heard != nil {
			abandoned = func() bool {
				gone := heard.abandoned.Load()
				took = !gone
				if !gone {
					queued = time.Now()
					pausedAtQueue = a.pausedTotalSnapshotAt(queued)
					heard.beginPublish(queued, pausedAtQueue, durationMs, !marks)
				}
				return gone
			}
		}
		err = gated.PublishAudioGated(pcm, playoutMarks, abandoned)
	} else {
		heard.beginPublish(queued, pausedAtQueue, durationMs, !marks)
		if marks {
			err = marked.PublishAudioMarked(pcm, playoutMarks)
		} else {
			err = a.options.Edge.PublishAudio(pcm)
		}
	}
	if errors.Is(err, ErrCallLeft) {
		heard.clearInflight()
		return queued, false, err
	}
	if err != nil {
		a.fail(err, "edge")
	}
	a.mu.Lock()
	_, cut = a.abandoned[turnID]
	var cutAt time.Time
	var paused time.Duration
	if cut {
		var cutPaused time.Duration
		if heard != nil && !heard.cutAt.IsZero() {
			cutAt = heard.cutAt
			cutPaused = heard.cutPaused
		} else {
			cutAt = time.Now()
			cutPaused = a.pausedTotalAtLocked(cutAt)
		}
		paused = max(0, cutPaused-pausedAtQueue)
	}
	a.mu.Unlock()
	counted := durationMs
	if cut {
		// A chunk the edge took while the caller cut in is counted only as far as it could have
		// played before the cut, since its publish may have waited a long time for the track.
		counted = max(0, min(counted, float64(cutAt.Sub(queued)-paused)/float64(time.Millisecond)))
	}
	first := took && (err == nil || !cut) && heard.sent(counted)
	if first && !marks {
		// An edge without marks cannot say when the track took the first chunk, so it counts as
		// heard from when it was queued, and cuts during or right after its publish match what
		// played. That instant may include up to 400 ms of earlier speech still held ahead.
		heard.firstAudiblePulledAt(queued, pausedAtQueue)
	}
	// Clear inflight only after sent and firstAudiblePulledAt have committed so a concurrent
	// reader never sees a window where neither inflight nor publishedUs reflects the chunk.
	heard.clearInflight()
	// A gated edge checks abandonment under its own queue lock before enqueuing, so only an
	// ungated edge or an unknown reply without an utterance can leave a late cut chunk queued.
	if cut && took && (!hasGate || heard == nil) {
		a.dropCutSpeech()
	}
	return queued, cut, err
}

// bothMarks tells the turn's measurement and the utterance the same moments. The turn's
// are its first reply frame and close with the turn; an utterance's are each synthesis's
// own, so the two are kept apart rather than folded into one.
type bothMarks [2]PlayoutMarks

func (m bothMarks) FirstFrameQueued(at time.Time) {
	m[0].FirstFrameQueued(at)
	m[1].FirstFrameQueued(at)
}

func (m bothMarks) FirstAudiblePulled(at time.Time) {
	m[0].FirstAudiblePulled(at)
	m[1].FirstAudiblePulled(at)
}

// withUtterance adds an utterance's marks to a turn's. Either may be nil.
func withUtterance(turn PlayoutMarks, heard *utterance) PlayoutMarks {
	marks := heard.marks()
	switch {
	case marks == nil:
		return turn
	case turn == nil:
		return marks
	}
	return bothMarks{turn, marks}
}

// announce reports an utterance as being heard, once. A time the track reported wins over
// at, which is for an edge that reports none, or an utterance that finished before the
// track got to it; for that one, delayMs is how long after at it is expected to be heard.
func (a *Agent) announce(heard *utterance, at time.Time, delayMs float64) {
	heard.mu.Lock()
	defer heard.mu.Unlock()
	if heard.announced {
		return
	}
	heard.announced = true
	if pulled := heard.pulledAt.Load(); pulled != 0 {
		at, delayMs = time.Unix(0, pulled), 0
	}
	a.mu.Lock()
	_, abandoned := a.abandoned[heard.turnID]
	text, message := heard.text, heard.message
	a.mu.Unlock()
	if abandoned {
		return
	}
	a.emitter.Send(Speaking{TurnID: heard.turnID, SynthesisID: heard.synthesisID, Text: text, Message: &message, At: at, DelayMs: delayMs})
}

// span is where the utterance is in its reply's message, nil for one the agent has no
// record of. It is read once the utterance is taken, when nothing changes it any more.
func (u *utterance) span() *MessageSpan {
	if u == nil {
		return nil
	}
	return &u.message
}

// synthesize sends a request to the voice, keeping what each utterance is sent and where
// that is in the reply's message. It is kept first, since a voice may send audio back
// before Synthesize returns. A request the voice refuses leaves nothing more of the
// utterance to be heard, so it is let go of. One refused for money leaves what was sent
// before it, which is still spoken.
func (a *Agent) synthesize(voice *ttsrouter.Session, turnID string, request tts.Request, message MessageSpan) error {
	a.mu.Lock()
	before, end := "", 0
	if heard := a.heard[request.ID]; heard != nil {
		before, end = heard.text, heard.message.End
	}
	a.sendingLocked(turnID, request.ID, request.Text, message)
	a.mu.Unlock()
	a.turns.voiced(turnID)
	err := voice.Synthesize(request)
	if err == nil {
		return nil
	}
	if before != "" && refusedMoney(err) {
		a.mu.Lock()
		if heard := a.heard[request.ID]; heard != nil {
			heard.text, heard.message.End = before, end
		}
		a.mu.Unlock()
		return err
	}
	a.takeUtterance(request.ID)
	return err
}

// sending adds text to what an utterance has been sent, opening it if it is new, and
// stretches it to the end of message: a streaming voice's utterance is a reply's sentences
// one after another. One that already finished is not opened again: a delta sent after it
// settled is never heard, and would be kept forever.
func (a *Agent) sending(turnID, synthesisID, text string, message MessageSpan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sendingLocked(turnID, synthesisID, text, message)
}

// sendingLocked is sending with Agent.mu held.
func (a *Agent) sendingLocked(turnID, synthesisID, text string, message MessageSpan) {
	heard := a.heard[synthesisID]
	if heard == nil {
		if _, done := a.finished[synthesisID]; done {
			return
		}
		heard = &utterance{agent: a, turnID: turnID, synthesisID: synthesisID, message: message}
		if _, gone := a.abandoned[turnID]; gone {
			heard.abandoned.Store(true)
		}
		a.heard[synthesisID] = heard
	}
	heard.text += text
	heard.message.End = max(heard.message.End, message.End)
}

// recordCutLocked stamps cutAt and cutPaused on every open utterance of turnID that does not
// have one yet, so a chunk publish returning after the cut measures what played up to now.
// Agent.mu must be held.
func (a *Agent) recordCutLocked(turnID string, now time.Time) {
	cutPaused := a.pausedTotalAtLocked(now)
	for _, heard := range a.heard {
		if heard.turnID == turnID && heard.cutAt.IsZero() {
			heard.cutAt = now
			heard.cutPaused = cutPaused
		}
	}
}

// markAbandonedLocked records turnID as abandoned and flips the lock-free flag on every open
// utterance belonging to it so the edge drops in-flight chunks without acquiring Agent.mu.
// Agent.mu must be held.
func (a *Agent) markAbandonedLocked(turnID string) {
	a.abandoned[turnID] = struct{}{}
	for _, heard := range a.heard {
		if heard.turnID == turnID {
			heard.abandoned.Store(true)
		}
	}
	for _, heard := range a.tailHeard {
		if heard.turnID == turnID {
			heard.abandoned.Store(true)
		}
	}
}

// utteranceLocked is the utterance a synthesis is, nil for one the agent has no record of.
// Agent.mu must be held.
func (a *Agent) utteranceLocked(synthesisID string) *utterance {
	return a.heard[synthesisID]
}

// takeUtterance forgets an utterance that has finished, and returns it.
func (a *Agent) takeUtterance(synthesisID string) *utterance {
	a.mu.Lock()
	defer a.mu.Unlock()
	heard := a.heard[synthesisID]
	delete(a.heard, synthesisID)
	// Keep finished utterances of the current turn until the turn ends or is abandoned so
	// interruptions during edge playout tail still report accurate SynthesisID, HeardMs and
	// replyHeardLocked progress.
	if heard != nil && heard.published.Load() && heard.turnID == a.speakingTurn && !heard.abandoned.Load() {
		if a.tailHeard == nil {
			a.tailHeard = map[string]*utterance{}
		}
		a.tailHeard[synthesisID] = heard
	}
	if _, done := a.finished[synthesisID]; !done {
		a.finished[synthesisID] = struct{}{}
		a.finishedOrder = append(a.finishedOrder, synthesisID)
		if len(a.finishedOrder) > finishedKept {
			delete(a.finished, a.finishedOrder[0])
			a.finishedOrder = a.finishedOrder[1:]
		}
	}
	return heard
}

// clearTailHeardLocked forgets utterances retained for playout-tail measurement once the
// turn they belonged to is replaced or abandoned. Agent.mu must be held.
func (a *Agent) clearTailHeardLocked() {
	clear(a.tailHeard)
	a.cutByVoice = false
}

// forgetUtterancesLocked lets go of every utterance and of what finished, once what was
// saying them is gone: a voice lost, a speech-to-speech session ended, the agent closed. A
// voice that replaces a lost one may say the same synthesis again. Agent.mu must be held.
func (a *Agent) forgetUtterancesLocked() {
	clear(a.heard)
	clear(a.tailHeard)
	clear(a.finished)
	a.finishedOrder = a.finishedOrder[:0]
}

// unsaidUtterance is what a voice replacing a lost one is to be sent of an utterance: its
// synthesis, the text and where that is in the reply's message, and whether it ends the
// utterance. counts is whether it is an utterance being said rather than more of one, and
// counted whether that is counted now.
type unsaidUtterance struct {
	synthesisID string
	text        string
	message     MessageSpan
	final       bool
	counts      bool
	counted     bool
}

// heldReply is a reply the voice that replaces a lost one goes on with, and what of it that
// voice has still to be sent, in the order of the reply's message: what the lost voice said
// none of, and what was written for it while the next was opened. written is whether the
// model had finished writing it when the voice was lost, and lostAt when that was. greeting
// is whether a caller's lone greeting holds it instead, while it may still grow into more,
// and releaseAt when it goes out then.
type heldReply struct {
	turnID    string
	unsaid    []unsaidUtterance
	written   bool
	lostAt    time.Time
	greeting  bool
	releaseAt time.Time
}

// hold keeps a request for a reply held for the voice replacing a lost one, which would
// otherwise go to the lost voice or ahead of what is held, and reports whether it did.
// counted is whether the request was counted as being said.
func (a *Agent) hold(turnID string, request tts.Request, message MessageSpan, counted bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	// The turn can be given up on after the consumer read it as still spoken, as a voice lost
	// drops the reply held for a greeting: sent now, it would go to the voice replacing that one.
	if _, gone := a.abandoned[turnID]; gone {
		if counted {
			a.utterances = max(0, a.utterances-1)
		}
		return true
	}
	if !a.heldLocked(turnID) {
		// A voice lost once it was told the utterance is over hands that on with it.
		if heard := a.heard[request.ID]; heard != nil && request.Final && request.Text == "" {
			heard.closed = true
		}
		return false
	}
	a.held.unsaid = append(a.held.unsaid, unsaidUtterance{
		synthesisID: request.ID, text: request.Text, message: message, final: request.Final,
		counts: counted, counted: counted,
	})
	return true
}

// heldLocked reports whether a turn is held for the voice that replaces a lost one.
// Agent.mu must be held.
func (a *Agent) heldLocked(turnID string) bool {
	return a.held != nil && a.held.turnID == turnID
}

// unsaidLocked is every utterance of a turn the voice has not finished, in the order of the
// reply's message. A streaming voice's utterance of a reply still being written is not over
// until it was told so. Agent.mu must be held.
func (a *Agent) unsaidLocked(turnID string, streaming bool) []unsaidUtterance {
	var unsaid []unsaidUtterance
	for _, heard := range a.heard {
		if heard.turnID == turnID {
			unsaid = append(unsaid, unsaidUtterance{
				synthesisID: heard.synthesisID, text: heard.text, message: heard.message,
				final: !streaming || !a.generating || heard.closed, counts: true,
			})
		}
	}
	slices.SortFunc(unsaid, func(x, y unsaidUtterance) int { return x.message.Start - y.message.Start })
	return unsaid
}

// cutShort is the utterance of a turn being heard when it was cut off, how many
// milliseconds of it had been, and where all it had been sent is in the reply's message.
type cutShort struct {
	synthesisID string
	heardMs     float64
	message     *MessageSpan
}

// cut says so on an interruption, which is left saying nothing of it when cut is empty.
func (cut cutShort) cut(interrupted Interrupted) Interrupted {
	if cut.synthesisID != "" {
		interrupted.SynthesisID, interrupted.HeardMs, interrupted.Message = cut.synthesisID, cut.heardMs, cut.message
	}
	return interrupted
}

// cutShortLocked is the utterance of a turn being heard when it was cut off, empty for a
// turn none of whose open utterances the track had started on. Of several, it is the one
// the track took last. Agent.mu must be held.
func (a *Agent) cutShortLocked(turnID string, now time.Time) cutShort {
	var cut *utterance
	var latest int64
	scan := func(utterances map[string]*utterance) {
		for _, heard := range utterances {
			if heard.turnID != turnID {
				continue
			}
			pulled, _, _ := heard.startedAtLocked()
			if pulled > latest || (pulled > 0 && pulled == latest && (cut == nil || heard.message.End > cut.message.End)) {
				cut, latest = heard, pulled
			}
		}
	}
	scan(a.heard)
	scan(a.tailHeard)
	if cut == nil {
		return cutShort{}
	}
	heardMs, _ := cut.heardBy(now)
	message := cut.message
	return cutShort{synthesisID: cut.synthesisID, heardMs: heardMs, message: &message}
}

// replyHeardLocked is reply, the message of the turn the agent is saying, as far as the caller
// has heard it by now, and whether the agent could tell. When the voice reports word timings
// for the utterance being played, those exact played words are used directly; otherwise an
// utterance is heard from when the edge's track took its first audible frame, never more than
// was published (heardBy), and what the voice says in that time is told by its speaking rate on
// this call, from the syntheses it finished whole; before one has finished the agent can't
// tell. Utterances of the turn ahead of the one being played were heard whole, none of a turn
// whose audio has not gone out was, and all of one whose every utterance has finished was, but
// for what the edge still had queued. It is cut back to a whole word. The rate is the voice's
// saying it: one that replaced another can't tell until it has finished a synthesis whole.
// Agent.mu must be held.
func (a *Agent) replyHeardLocked(reply string, now time.Time) (string, bool) {
	turnID := a.speakingTurn
	if turnID == "" {
		return "", false
	}
	rated := a.voicedMs > 0 && a.ratedVoice == a.tts
	var playing *utterance
	var playingFromTail bool
	var latest int64
	start := -1
	scan := func(utterances map[string]*utterance, tail bool) {
		for _, heard := range utterances {
			if heard.turnID != turnID {
				continue
			}
			if start < 0 || heard.message.Start < start {
				start = heard.message.Start
			}
			pulled, _, _ := heard.startedAtLocked()
			if pulled > latest || (pulled > 0 && pulled == latest && (playing == nil || heard.message.End > playing.message.End)) {
				playing, playingFromTail, latest = heard, tail, pulled
			}
		}
	}
	scan(a.heard, false)
	scan(a.tailHeard, true)
	hasTimings := playing != nil && len(playing.timings) > 0
	if !rated && !hasTimings {
		return "", false
	}
	if a.voiced != turnID {
		return "", true
	}
	runes := []rune(reply)
	end := len(runes)
	switch {
	case start < 0:
	case playing == nil:
		end = start
	case playingFromTail && playing.publishedUs.Load() > 0 && func() bool {
		heardMs, _ := playing.heardBy(now)
		return heardMs >= float64(playing.publishedUs.Load())/1000
	}():
		end = playing.message.End
	case hasTimings:
		heardMs, _ := playing.heardBy(now)
		prefix := strings.TrimSpace(string(runes[:max(0, min(playing.message.Start, len(runes)))]))
		played := playedWords(playing.timings, heardMs)
		return strings.TrimSpace(prefix + " " + played), true
	default:
		heardMs, _ := playing.heardBy(now)
		share := 1.0
		if voiced := utf8.RuneCountInString(playing.text); voiced > 0 {
			share = min(1, heardMs*a.voicedChars/a.voicedMs/float64(voiced))
		}
		end = playing.message.Start + int(share*float64(playing.message.End-playing.message.Start))
	}
	return wholeWords(runes, max(0, min(end, len(runes)))), true
}

// playedWords is the words in timings whose speech finished by heardMs, joined by spaces.
func playedWords(timings []tts.WordTiming, heardMs float64) string {
	var words []string
	for _, w := range timings {
		if w.EndMs <= heardMs && w.Word != "" {
			words = append(words, w.Word)
		}
	}
	return strings.Join(words, " ")
}

// wholeWords is text up to end, without the word end falls part way through.
func wholeWords(text []rune, end int) string {
	inWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	if end < len(text) && end > 0 && inWord(text[end]) && inWord(text[end-1]) {
		for end > 0 && !unicode.IsSpace(text[end-1]) {
			end--
		}
	}
	return strings.TrimSpace(string(text[:end]))
}

// heardBefore reports an utterance that is about to be reported spoken as being heard, if
// the track has not yet said so: a short one behind speech already queued finishes before
// the track gets to it. ahead is how many milliseconds of speech are queued ahead of it,
// which is how long until it is heard.
func (a *Agent) heardBefore(heard *utterance, ahead func() float64) {
	if heard == nil || !heard.published.Load() {
		return
	}
	delayMs := 0.0
	if heard.pulledAt.Load() == 0 && ahead != nil {
		delayMs = ahead()
	}
	a.announce(heard, time.Now(), delayMs)
}

// queuedAhead is how many milliseconds of the speech waiting at the edge are ahead of the
// last ownMs of it, zero for an edge that does not count its queue.
func queuedAhead(stats PlayoutStats, counted bool, ownMs float64) float64 {
	if !counted {
		return 0
	}
	return max(0, float64(stats.Waiting.Microseconds())/1000-ownMs)
}

// messageText is a piece of the reply's text without directions as its message has it. The
// message starts at the reply's first word, and where each sentence is in it is counted
// from there.
func (a *Agent) messageText(plain string) string {
	if a.spoken.Len() == 0 {
		return strings.TrimLeftFunc(plain, unicode.IsSpace)
	}
	return plain
}

// sentencesOf gives the chunker more of the reply, keeping it for a voice that acts
// directions so that its sentences can be found in the message. performs is whether the voice
// acts directions.
func (a *Agent) sentencesOf(performs bool, text string) []sentence {
	if performs {
		a.performed = append(a.performed, []rune(text)...)
	}
	return a.chunk.Add(text)
}

// inMessage is where a sentence the chunker cut is in the reply's message. A voice that does
// not act directions is given the message's own text, so it is where the chunker found it.
// One that does is given the reply with its directions, and a position in that is how much
// of the message the text before it makes once they are taken out.
func (a *Agent) inMessage(performs bool, cut sentence) MessageSpan {
	if !performs {
		return MessageSpan{Start: cut.start, End: cut.end}
	}
	return MessageSpan{Start: a.plainBefore(cut.start), End: a.plainBefore(cut.end)}
}

// plainBefore is how many characters of the message the first at characters of what a
// voice that acts directions was given come to.
func (a *Agent) plainBefore(at int) int {
	before := tts.Unperformed(string(a.performed[:min(at, len(a.performed))]))
	return utf8.RuneCountInString(strings.TrimLeftFunc(before, unicode.IsSpace))
}

// appendSpoken adds a line the agent says of its own accord to the reply, a filler or an
// apology, and returns where it is in the reply's message.
func (a *Agent) appendSpoken(line string) MessageSpan {
	start := utf8.RuneCountInString(a.spoken.String())
	a.spoken.WriteString(line)
	return MessageSpan{Start: start, End: start + utf8.RuneCountInString(line)}
}
