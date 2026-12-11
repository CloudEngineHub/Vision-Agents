package audiofloor

import (
	"context"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// checkGrace is how long past the policy's cap a pause's checks have to end it before the
// pause ends as it would with no agent: on its words alone.
const checkGrace = time.Second

// preSpeculatePEOT is the soft p_eot bar on a free-floor pause check at which the agent may
// start speculating a reply before the official end-of-turn bar confirms.
const preSpeculatePEOT = 0.60

// PreSpeculator is an optional interface an Asker may implement to start speculating a reply
// when a free-floor pause check reaches preSpeculatePEOT with words in hand, and cancel it
// if the caller resumes speaking before the turn ends.
type PreSpeculator interface {
	PreSpeculate(participant stt.Participant, text string)
	CancelPreSpeculate(participant stt.Participant)
}

// PlayoutPauser is an optional interface an Asker may implement to mute outgoing agent audio
// immediately on caller speech onset and resume it if floor control keeps the floor.
// participant identifies the speaker holding the mute so multi-speaker calls do not unmute
// while another participant is still barging in.
type PlayoutPauser interface {
	PausePlayout(participant string)
	ResumePlayout(participant string)
}

// Asker is an agent whose transcriber asks the chorus-asr server about each of the caller's
// pauses on its behalf (Pauses), timed from the audio: the first check of a pause asks for
// the decision and the words in one pass, so a pause costs one request, and the turn ends
// when the model says so, counted from the voice's last frame rather than from the words'
// last change. The words of an utterance that ended go out as its one final, and there are
// no others: words of a pause the model waited on are kept for its end.
type Asker interface {
	// Moment is the call as participant's words would be put to the flow controller now:
	// what the agent was told, its customer's tools, the conversation and what the agent is
	// saying. The audio and the pause are the transcriber's to fill in.
	Moment(participant stt.Participant) harness.FlowTurn
	// Ruled is a check's ruling on an utterance that ended, with its words, handed over just
	// before they go out as the utterance's final.
	Ruled(participant stt.Participant, ruled Ruled)
	// Hearer is the agent's, whose choice of how to end a turn (EndOfTurn) reads each check:
	// the point's bars, and how many checks in a row must reach them.
	Hearer() *Hearer
	// Speaking says the agent is talking now: a caller voiced over it is asked about without
	// waiting for a pause (checksOver), as a pause may never come over the agent's own echo
	// or the room.
	Speaking() bool
	// Overheard is a check's ruling over the agent to stop or shorten, asked while the
	// caller talked on, with the words so far: the agent acts on it at once, unless the
	// words are its own voice heard back, a murmur, or a lone non-stop partial, and reports
	// whether it acted on the ruling (interrupted or shortened). The utterance goes on, and
	// ends by its pause checks.
	Overheard(participant stt.Participant, ruled Ruled) bool
	// GivenWay says the agent has given the floor up to the caller over what it was saying:
	// it stopped it, or shortened it and is playing out the tail.
	GivenWay() bool
	// HeardBefore says the caller had heard the agent when they began at: some of its answer
	// to them, as its voice played it, or a line of its own. One who had not was going on
	// with their own turn, which the agent began to answer over.
	HeardBefore(at time.Time) bool
	// Hearing says the caller is in an utterance, voiced or in a pause no check has ended,
	// whether or not any words of it have been written: the line is not silent. It is said
	// every interval of the policy while the utterance lasts, on the session's goroutine,
	// and must not block.
	Hearing(participant stt.Participant)
}

// Ruled is what a check ruled on an utterance, and the words it was about: a pause check's
// on an utterance that ended, or a check over the agent's (Overheard) on one going on.
type Ruled struct {
	Check
	Words string
	// AudioMs and WordsMs are how much audio the words are of and how long they took, as the
	// transcript of them says, by which the agent tells its own echo from the caller.
	AudioMs, WordsMs float64
	// Speaking says the agent was talking when the check was asked, and Paused how far into
	// the pause it was, from the voice's last frame.
	Speaking bool
	Paused   time.Duration
	// Overheard says the check was asked over the agent without a pause, to be acted on at
	// once, and Began when the caller began the utterance, at its first voiced frame: what
	// they had heard of the agent by then is what they could be stopping. Zero is not known.
	Overheard bool
	Began     time.Time
	// Utterance is the utterance the words are of, which its final names.
	Utterance int64
}

// Pauses is a transcriber an agent can have ask about each pause.
type Pauses interface {
	// AskOnPauses has the transcriber ask about the pauses from now on for agent.
	AskOnPauses(agent Asker)
}

// neutralInstructions is what the transcriber's own agent is told, for a session no agent
// asks on behalf of (AskOnPauses): transcription alone, or an agent that acts on nothing the
// model says. The point of the model is that it ends turns, and it does so under a prompt,
// as it was trained to; with no app agent to supply one the transcriber brings its own, so
// that an utterance still ends when the model says so rather than at the silence cap. The
// prompt is a plain voice assistant with no tools and no conversation: it names no business
// and asks for no behaviour, so what it adds to the decision is as near nothing as a prompt
// can be, and p_eot is the audio's. It goes through POST /v1/agents like any other agent,
// once per server (the client remembers it by content), and the turn ends by the server's
// default preset, the point it publishes for an agent that chooses none. Its ruling goes
// nowhere: what to do with the words is the listener's to decide, as with any transcriber.
const neutralInstructions = "You are a voice assistant on a phone call. Listen to what the caller says and answer them."

// neutralAgent is the Asker of a session no agent asks for: the transcriber's own.
type neutralAgent struct{ hearer *Hearer }

// Moment is the call with nothing said yet: the words are the audio's, and the agent is
// saying nothing.
func (n neutralAgent) Moment(stt.Participant) harness.FlowTurn {
	return harness.FlowTurn{Instructions: neutralInstructions}
}

// Ruled hands the ruling to nobody.
func (neutralAgent) Ruled(stt.Participant, Ruled) {}

// Hearer ends turns by the server's default preset.
func (n neutralAgent) Hearer() *Hearer { return n.hearer }

// Speaking is never: the transcriber's own agent says nothing, so nobody talks over it.
func (neutralAgent) Speaking() bool { return false }

// Overheard is never asked, as nobody talks over an agent that says nothing.
func (neutralAgent) Overheard(stt.Participant, Ruled) bool { return false }

// GivenWay is never asked either: an agent that says nothing has no floor to give up.
func (neutralAgent) GivenWay() bool { return false }

// HeardBefore is never asked: nobody talks over an agent that says nothing.
func (neutralAgent) HeardBefore(time.Time) bool { return false }

// Hearing tells nobody: the transcriber's own agent fills no silence.
func (neutralAgent) Hearing(stt.Participant) {}

// pauseState is the per-epoch lifecycle of a pause's checks.
type pauseState uint8

const (
	pauseIdle pauseState = iota
	pauseChecking
	pauseWaitingNextCheck
	pauseStandingOverAgent
	pauseEndedAwaitingWords
	pauseDone
	pauseFailedFallback
)

// pause is the pause going on in the utterance being heard, and what its checks said.
type pause struct {
	// epoch tells this pause from the next: speech resuming, or the utterance ending,
	// begins another, and a check of an earlier one answers no one.
	epoch       int64
	state       pauseState
	checks      int
	asked       time.Duration
	participant stt.Participant
	utterance   int64
	// resumed says speech came while a check was out (resumed): the pause is over unless
	// that check ended the turn.
	resumed bool
	// words are the first check's, once written, and audioMs and wordsMs how much audio
	// they are of and how long they took. language and speaker preserve metadata from the
	// underlying transcriber; noise is why the server wrote none, if it said.
	words            *string
	language         string
	speaker          string
	audioMs, wordsMs float64
	noise            string
	// inARow counts consecutive free-floor checks of this pause reaching their bar, and
	// freePauseNum is this pause's 1-based free-floor pause number within the utterance (0
	// until a free-floor check of this pause has completed).
	inARow       int
	freePauseNum int
	// standing is a check's ruling over the agent that ended nothing, which stands for the
	// pause while the agent talks on (standsOver), and polled how far into the pause the
	// agent was last asked whether it still is. recheck says it is not any more: the pause
	// is asked about again at once, with the floor free.
	standing *Ruled
	polled   time.Duration
	recheck  bool
	// ended is the check that ended the turn, and endedAt where its audio ended, in frames.
	// resumedFrom, resumedLast, and resumedTalked track voiced frames arriving while the
	// ended turn waits for its words (pauseEndedAwaitingWords) so the next utterance starts
	// with them intact instead of dropping them.
	ended         *Ruled
	endedAt       int64
	resumedFrom   int64
	resumedLast   int64
	resumedTalked int64
	resumedCut    bool
	// softEOT says a free-floor check of this pause reached preSpeculatePEOT without ending
	// the turn, and preSpeculated says PreSpeculate was called for this pause.
	softEOT       bool
	preSpeculated bool
}

func (p *pause) isEnded() bool {
	return p.state == pauseEndedAwaitingWords || p.state == pauseDone
}

// pauseCheck is one question about a pause, asked off the session's goroutine. voiced is how
// much of the utterance so far was speech, and length how long it is, the pause included; talked
// is the speech in frames, and free says the check was answered with the floor free, which its
// words then move the clock of a pause the gate can't hear by (stillWords).
type pauseCheck struct {
	epoch          int64
	utterance      int64
	sessionID      string
	first          bool
	firstPause     bool
	paused         time.Duration
	voiced, length time.Duration
	at, talked     int64
	free           bool
	participant    stt.Participant
	audio          harness.Audio
	asked, began   time.Time
}

// pendingStop is an over-agent Stop/Shorten ruling awaiting words (from await or external
// STT) or retrying revised external STT partials after Overheard rejected an early one.
type pendingStop struct {
	utterance int64
	fromOver  bool // true for checkOver; false for pause checks (scoped to epoch)
	epoch     int64
	ruled     Ruled
	checked   Checked
	tried     string
}

func (t *Transcriber) pausePlayout(participant string) {
	t.mu.Lock()
	asker := t.asker
	t.playoutHolder = participant
	t.mu.Unlock()
	pauser, ok := asker.(PlayoutPauser)
	if !ok {
		return
	}
	pauser.PausePlayout(participant)
	t.mu.Lock()
	gone := t.asker != asker || t.closed.Load() || !t.voiced
	t.mu.Unlock()
	if gone {
		pauser.ResumePlayout(participant)
	}
}

func (t *Transcriber) resumePlayout() {
	t.mu.Lock()
	asker, holder := t.asker, t.playoutHolder
	t.mu.Unlock()
	if pauser, ok := asker.(PlayoutPauser); ok {
		pauser.ResumePlayout(holder)
	}
}

// resumePlayoutIfClear unmutes playout only when neither a pending stop nor an over-agent
// stop/shorten check is waiting on words to cut the reply.
func (t *Transcriber) resumePlayoutIfClear() {
	t.mu.Lock()
	var asker Asker
	var holder string
	if t.pendingStop == nil && t.stopInFlight == 0 && !t.over.taking {
		asker, holder = t.asker, t.playoutHolder
	}
	t.mu.Unlock()
	if pauser, ok := asker.(PlayoutPauser); ok {
		pauser.ResumePlayout(holder)
	}
}

// resumePlayoutForOver clears taking for utterance and unmutes playout only when utterance
// is still current and no pending stop is holding the mute.
func (t *Transcriber) resumePlayoutForOver(utterance int64) {
	t.mu.Lock()
	var asker Asker
	var holder string
	if t.over.utterance == utterance {
		t.over.taking = false
		if t.pendingStop == nil && t.stopInFlight == 0 {
			asker, holder = t.asker, t.playoutHolder
		}
	}
	t.mu.Unlock()
	if pauser, ok := asker.(PlayoutPauser); ok {
		pauser.ResumePlayout(holder)
	}
}

func (t *Transcriber) startPreSpeculate(asker Asker, participant stt.Participant, epoch int64, text string) {
	pre, ok := asker.(PreSpeculator)
	if !ok {
		return
	}
	t.preSpecMu.Lock()
	defer t.preSpecMu.Unlock()
	t.mu.Lock()
	still := t.pause.epoch == epoch && !t.pause.isEnded() && !t.pause.resumed && t.pause.preSpeculated && !t.closed.Load()
	t.mu.Unlock()
	if !still {
		return
	}
	pre.PreSpeculate(participant, text)
}

func (t *Transcriber) cancelPreSpeculate(asker Asker, participant stt.Participant) {
	pre, ok := asker.(PreSpeculator)
	if !ok {
		return
	}
	t.preSpecMu.Lock()
	defer t.preSpecMu.Unlock()
	pre.CancelPreSpeculate(participant)
}

// AskOnPauses has the transcriber ask about each pause for agent, from the next on, in place
// of its own (neutralAgent). Nil has it ask about none, and end utterances on the words alone.
func (t *Transcriber) AskOnPauses(agent Asker) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.asker = agent
}

// checkTimes are the server's policy's: the first check into a pause, the interval after it,
// and the pause that ends a turn whatever the model says. Until the server has said, they are
// what the transcriber writes and ends utterances at.
func (t *Transcriber) checkTimes() (first, every, cap time.Duration) {
	t.client.mu.Lock()
	defer t.client.mu.Unlock()
	if t.client.policy == nil {
		return writeAfter, 300 * time.Millisecond, endAfter
	}
	p := t.client.policy
	return time.Duration(p.FirstCheckMs) * time.Millisecond, p.Interval(), p.Cap()
}

// checksPause asks about the pause going on, when an agent has the transcriber do so: at the
// policy's first check into it, then every interval, each once the one before has answered.
// It says whether the pause is the checks' to end, which it is until one fails, or none has
// ended it by the policy's cap and checkGrace, or the utterance has run to maxUtterance. A
// check that ended it is waited on for its words, which a long utterance takes seconds to
// write. A ruling over the agent that stands asks nothing more of the pause (standsOver).
func (t *Transcriber) checksPause(participant stt.Participant, heard int64) bool {
	var cancelPre func()
	defer func() {
		if cancelPre != nil {
			cancelPre()
		}
	}()
	first, every, cap := t.checkTimes()
	t.mu.Lock()
	p := &t.pause
	if t.asker == nil || t.floorMode != floorActive || p.state == pauseFailedFallback || (!p.isEnded() && heard-t.start >= int64(maxUtterance/frame)) {
		t.mu.Unlock()
		return false
	}
	if p.state == pauseStandingOverAgent {
		asker := t.asker
		t.mu.Unlock()
		if t.standsOver(asker, heard, cap) {
			return true
		}
		t.mu.Lock()
		if t.asker == nil || t.floorMode != floorActive || p.state == pauseFailedFallback {
			t.mu.Unlock()
			return false
		}
	}
	if t.quiet >= cap+checkGrace && !p.isEnded() {
		t.logger.Warn("no check of a pause ended it, its words are asked for alone", "participant", participant.ID)
		hadPre, asker, holder := p.preSpeculated, t.asker, t.playoutHolder
		p.preSpeculated = false
		p.state = pauseFailedFallback
		if t.pendingStop != nil {
			t.clearPendingStopLocked()
		}
		resume := !t.over.taking && t.stopInFlight == 0
		t.mu.Unlock()
		cancelPre = func() {
			if resume {
				if pauser, ok := asker.(PlayoutPauser); ok {
					pauser.ResumePlayout(holder)
				}
			}
			t.reportDroppedStops()
			if hadPre {
				t.cancelPreSpeculate(asker, participant)
			}
		}
		return false
	}
	if (p.state != pauseIdle && p.state != pauseWaitingNextCheck) || t.quiet < first ||
		(p.state == pauseWaitingNextCheck && !p.recheck && t.quiet < cap && t.quiet < p.asked+every) {
		t.mu.Unlock()
		return true
	}
	p.checks++
	p.recheck = false
	p.state = pauseChecking
	p.asked, p.participant, p.utterance = t.quiet, participant, t.utterance+1
	if p.checks == 1 {
		// The first check writes the words so far, so no interim is due for a while.
		t.spoken = 0
	}
	firstPause := t.freePauses == 0 || p.freePauseNum == 1
	utLen := time.Duration(heard-t.start) * frame
	var sid string
	if !t.over.inFlight && !t.still.inFlight {
		sid = t.sessionID(p.utterance, utLen)
	}
	c := pauseCheck{epoch: p.epoch, utterance: p.utterance, sessionID: sid,
		first: p.checks == 1, firstPause: firstPause,
		paused: t.quiet, at: heard, talked: t.talked, voiced: time.Duration(t.talked) * frame, length: utLen,
		participant: participant, asked: time.Now()}
	c.began = c.asked.Add(-time.Duration(heard-t.voicedFrom) * frame)
	// The check that asks for words sends the whole utterance: the model decides on its
	// last 16 s and writes all of it. The others, and any floor that rules alone (whose
	// words come from another transcriber), send only what a decision hears.
	length := c.length
	if !c.first || t.words != nil {
		length = min(length, Window)
	}
	asker := t.asker
	t.mu.Unlock()
	c.audio = t.heard.Last(length)
	if t.startRunning() {
		goroutine.Go(t.call, func() { t.check(asker, c) })
	} else {
		t.mu.Lock()
		if t.pause.epoch == c.epoch && t.pause.state == pauseChecking {
			t.pause.state = pauseIdle
		}
		t.mu.Unlock()
	}
	return true
}

// standsOver keeps a ruling over the agent standing through the pause (check): nothing more
// is asked of it while the agent talks on, and at the policy's cap the turn ends on that
// ruling, with no request. The agent is asked every overPoll whether it is still talking:
// once it is not, the pause is the caller's, and it is asked about at once with the floor
// free. It runs on the session's goroutine, and says whether the ruling still stands.
func (t *Transcriber) standsOver(asker Asker, heard int64, cap time.Duration) bool {
	t.mu.Lock()
	p := &t.pause
	switch {
	case p.state != pauseStandingOverAgent:
		t.mu.Unlock()
		return false
	case t.quiet >= cap:
		ended := *p.standing
		ended.Ended, ended.Paused = true, t.quiet
		p.state = pauseEndedAwaitingWords
		p.ended, p.endedAt, p.standing = &ended, heard, nil
		epoch := p.epoch
		hadDeferred := t.clearPendingStopLocked()
		if t.words != nil {
			t.cutLocked(pauseCheck{epoch: epoch, utterance: p.utterance, participant: p.participant,
				length: time.Duration(heard-t.start) * frame, asked: time.Now()}, time.Now().Add(-t.quiet))
		}
		t.mu.Unlock()
		if hadDeferred {
			t.resumePlayoutIfClear()
			t.reportDroppedStops()
		}
		if t.words == nil && t.startRunning() {
			goroutine.Go(t.call, func() {
				defer t.running.Done()
				t.finish(epoch)
			})
		}
		return true
	case p.polled > 0 && t.quiet < p.polled+overPoll:
		t.mu.Unlock()
		return true
	}
	p.polled = t.quiet
	epoch := p.epoch
	t.mu.Unlock()
	if asker.Speaking() && !asker.GivenWay() {
		return true
	}
	t.mu.Lock()
	hadDeferred := false
	if p := &t.pause; p.epoch == epoch && p.state == pauseStandingOverAgent {
		p.state = pauseWaitingNextCheck
		p.standing, p.recheck = nil, true
		hadDeferred = t.clearPendingStopLocked()
	}
	t.mu.Unlock()
	if hadDeferred {
		t.resumePlayoutIfClear()
		t.reportDroppedStops()
	}
	return false
}

// resumed is speech in the utterance: a pause that had been asked about is over, unless a
// check has ended the turn on it. That turn is over whatever comes next, the caller going on
// or somebody else in the room: its words go out as its final when they are written, and
// the speech is the next utterance's (endedOnCheck). A check still out is waited for: the
// model was asked about the pause as it was, and its answer stands (check). A pause whose
// words failed falls to the words alone, and the next pause is asked about afresh.
func (t *Transcriber) resumed(heard int64) {
	t.mu.Lock()
	p := &t.pause
	var cancelPre bool
	var reportDropped bool
	var participant stt.Participant
	var asker Asker
	switch p.state {
	case pauseIdle:
		t.mu.Unlock()
		return
	case pauseDone:
		if p.resumedFrom == 0 {
			p.resumedFrom = heard
		}
		p.resumedLast = heard
		p.resumedTalked++
		t.mu.Unlock()
		return
	case pauseEndedAwaitingWords:
		if p.resumedFrom == 0 {
			p.resumedFrom = heard
		}
		p.resumedLast = heard
		p.resumedTalked++
		if t.words != nil && !p.resumedCut && p.resumedTalked >= resumedCutFrames {
			p.resumedCut = true
			t.words.cutOnResume(p.utterance)
		}
		t.mu.Unlock()
		return
	case pauseChecking:
		p.resumed = true
		if p.resumedFrom == 0 {
			p.resumedFrom = heard
		}
		p.resumedLast = heard
		p.resumedTalked++
		if t.still.utterance == t.stillOf && t.still.written {
			// Speech resumed after a real pause that was already checked; restart the
			// still-words clock so checkHeld cannot fire mid-phrase before STT writes the
			// newly resumed words.
			t.still.since, t.still.sinceTalked, t.still.confirmed = heard, t.talked, false
		}
		if p.preSpeculated {
			p.preSpeculated = false
			cancelPre, participant, asker = true, p.participant, t.asker
		}
	case pauseWaitingNextCheck, pauseStandingOverAgent, pauseFailedFallback:
		if t.still.utterance == t.stillOf && t.still.written {
			t.still.since, t.still.sinceTalked, t.still.confirmed = heard, t.talked, false
		}
		if p.preSpeculated {
			cancelPre, participant, asker = true, p.participant, t.asker
		}
		// A stop ruling that Overheard already rejected on an earlier partial belongs to
		// before the pause: once the caller resumes speaking, later words must be judged
		// by fresh checks rather than retried under the stale ruling.
		if t.pendingStop != nil && t.pendingStop.tried != "" {
			reportDropped = t.clearPendingStopLocked()
		}
		t.pause = pause{epoch: p.epoch + 1}
	}
	t.mu.Unlock()
	if reportDropped {
		t.reportDroppedStops()
	}
	if cancelPre {
		t.cancelPreSpeculate(asker, participant)
	}
}

// endedOnCheck says a check ended the utterance and its words have gone out, where its
// audio ended, and any voiced frames heard while waiting for its words.
func (t *Transcriber) endedOnCheck() (at, resumedFrom, resumedLast, resumedTalked int64, ok bool) {
	t.mu.Lock()
	if t.pause.state != pauseDone {
		t.mu.Unlock()
		return 0, 0, 0, 0, false
	}
	at = t.pause.endedAt
	resumedFrom, resumedLast, resumedTalked = t.pause.resumedFrom, t.pause.resumedLast, t.pause.resumedTalked
	hadPlayoutHold := t.newUtteranceLocked()
	t.mu.Unlock()
	if hadPlayoutHold {
		t.resumePlayout()
	}
	t.reportDroppedStops()
	return at, resumedFrom, resumedLast, resumedTalked, true
}

// reportDroppedStops reports the checks of stops the utterance ending forgot before their
// words came, as not acted on.
func (t *Transcriber) reportDroppedStops() {
	t.mu.Lock()
	dropped, asker := t.droppedStops, t.asker
	t.droppedStops = nil
	t.mu.Unlock()
	if asker == nil {
		return
	}
	for _, checked := range dropped {
		checked.Acted = false
		asker.Hearer().report(checked)
	}
}

func (t *Transcriber) setPendingStopLocked(ps pendingStop) {
	if t.pendingStop != nil {
		t.droppedStops = append(t.droppedStops, t.pendingStop.checked)
	}
	t.pendingStop = &ps
}

func (t *Transcriber) clearPendingStopLocked() bool {
	if t.pendingStop == nil {
		return false
	}
	t.droppedStops = append(t.droppedStops, t.pendingStop.checked)
	t.pendingStop = nil
	return true
}

func (t *Transcriber) clearPendingStopAfterAct() {
	t.mu.Lock()
	dropped := t.clearPendingStopLocked()
	t.mu.Unlock()
	if dropped {
		t.reportDroppedStops()
	}
}

func (t *Transcriber) newUtteranceLocked() bool {
	hadTaking := t.over.taking
	t.pause = pause{epoch: t.pause.epoch + 1}
	t.freePauses = 0
	t.over = overChecks{}
	t.still = stillWords{}
	hadStopping := t.clearPendingStopLocked()
	return hadStopping || hadTaking
}

// overAfter is how long the caller is voiced in an utterance before they are first asked
// about over the agent, without a pause. A murmur over the agent, "uh-huh", is voiced for
// about 400 ms, so the first check hears most of it and the model rules on a murmur, which
// it was trained to let the agent talk through, rather than on the first syllable of
// anything; a word that stops the agent, "no" or "stop", is said inside it. The agent's own
// echo is voiced for as long as it talks, and is told from the caller by the words, which
// the check asks for with the decision.
const overAfter = 350 * time.Millisecond

// overChecks are the checks of the utterance going on asked over the agent, without a pause
// (checksOver): whether one is out, when the last was asked, in frames, when the agent was
// last asked whether it is speaking and whether it was, which says whether interims are the
// checks' to write meanwhile.
type overChecks struct {
	inFlight bool
	taking   bool
	at       int64
	polled   int64
	speaking bool
	// utterance is the utterance the checks are of: a new one starts them again.
	utterance int64
	// words are the last the checks wrote of it, which its final falls back on if its own
	// come back empty (finish).
	words string
}

// overPoll is how often the agent is asked whether it is speaking while the caller is
// voiced and no check is due: a lock of the agent's, a few times a second.
const overPoll = 100 * time.Millisecond

// overCheck is one question about the caller talking over the agent, asked off the
// session's goroutine: the utterance so far, up to Window of it, and whether that is all of
// it, which its words are an interim of, and when the caller began it.
type overCheck struct {
	participant    stt.Participant
	utterance      int64
	sessionID      string
	audio          harness.Audio
	whole          bool
	voiced, length time.Duration
	asked, began   time.Time
}

// checksOver asks about the caller talking over the agent, without waiting for a pause,
// when an agent has the transcriber ask (AskOnPauses) and says it is speaking: once the
// caller has been voiced for overAfter in the utterance, then every interval of the policy,
// each once the one before has answered. A pause may never come over the agent: its echo on
// the caller's line or the room keeps the speech gate open, and a caller who talks straight
// over it leaves none the policy's first check would catch, so the pause checks alone left
// the agent talking until its reply ended. On its own echo the model rules ignore and
// writes the echo's words, which the agent drops as its own, so a line with no echo
// cancellation costs a decision and the words an interval while the agent talks and
// nothing is done. It says whether the checks are the words' to write meanwhile, as each
// asks for them: interims are not asked for besides. It runs on the session's goroutine, on
// a frame of speech.
// overAfterTime is how long the caller must be voiced over the agent before the first
// over-agent check fires: the server policy's OverAfterMs when set, or overAfter otherwise.
func (t *Transcriber) overAfterTime() time.Duration {
	t.client.mu.Lock()
	defer t.client.mu.Unlock()
	if t.client.policy == nil {
		return overAfter
	}
	return t.client.policy.OverAfter()
}

func (t *Transcriber) checksOver(participant stt.Participant, heard int64) bool {
	if time.Duration(t.talked)*frame < t.overAfterTime() || heard-t.start >= int64(maxUtterance/frame) {
		return false
	}
	_, every, _ := t.checkTimes()
	t.mu.Lock()
	asker, o, pauseEnded, active := t.asker, t.over, t.pause.isEnded(), t.floorMode == floorActive
	t.mu.Unlock()
	if asker == nil || !active || pauseEnded {
		return false
	}
	if o.inFlight || (o.at > 0 && time.Duration(heard-o.at)*frame < every) {
		return o.speaking
	}
	if !o.speaking && o.polled > 0 && time.Duration(heard-o.polled)*frame < overPoll {
		return false
	}
	speaking := asker.Speaking()
	t.mu.Lock()
	if t.asker == nil || t.floorMode != floorActive || t.pause.isEnded() {
		t.mu.Unlock()
		return false
	}
	t.over.speaking, t.over.polled = speaking, heard
	if !speaking {
		hadStop := t.pendingStop != nil && t.pendingStop.fromOver && t.clearPendingStopLocked()
		t.mu.Unlock()
		if hadStop {
			t.resumePlayoutIfClear()
			t.reportDroppedStops()
		}
		return false
	}
	t.over.inFlight, t.over.at, t.over.utterance = true, heard, t.utterance+1
	length := time.Duration(heard-t.start) * frame
	var sid string
	if t.pause.state != pauseChecking && !t.still.inFlight {
		sid = t.sessionID(t.utterance+1, length)
	}
	c := overCheck{participant: participant, utterance: t.utterance + 1, sessionID: sid,
		whole: length <= Window, voiced: time.Duration(t.talked) * frame, length: length, asked: time.Now()}
	// The frames come as they are said, so the utterance's first voiced frame was this long
	// before the one being heard.
	c.began = c.asked.Add(-time.Duration(heard-t.voicedFrom) * frame)
	// The check writes the words so far, so no interim is due for a while.
	t.spoken = 0
	t.mu.Unlock()
	c.audio = t.heard.Last(min(length, Window))
	if !t.startRunning() {
		t.mu.Lock()
		if t.over.utterance == c.utterance {
			t.over.inFlight = false
		}
		t.mu.Unlock()
		return false
	}
	goroutine.Go(t.call, func() { t.checkOver(asker, c) })
	return true
}

// checkOver asks the server about the caller talking over the agent, the decision and the
// words in one request, and hands a ruling to stop or shorten to the agent at once with the
// words (Overheard), which it tells its own echo by: a ruling with no words is not acted on.
// The words are shown meanwhile as an interim when they are of the whole utterance. The
// utterance goes on: when it ends is the pause checks' to say, with the floor free once the
// agent has stopped.
func (t *Transcriber) checkOver(asker Asker, c overCheck) {
	defer t.running.Done()
	defer func() {
		t.mu.Lock()
		if t.over.utterance == c.utterance {
			t.over.inFlight = false
			t.over.taking = false
		}
		t.mu.Unlock()
	}()
	turn := asker.Moment(c.participant)
	if !turn.Speaking {
		t.resumePlayoutForOver(c.utterance)
		// The agent has stopped since: when the turn ends is the pause checks' to say.
		return
	}
	turn.ParticipantID, turn.Audio, turn.Unfinished = c.participant.ID, c.audio, true
	deadline := t.client.HearDeadline(turn)
	ctx, cancel := context.WithTimeout(t.ctx, deadline)
	defer cancel()
	var said <-chan Words
	var latency time.Duration
	checked, err := func() (Check, error) {
		policy, err := t.client.Policy(ctx)
		if err != nil {
			return Check{}, err
		}
		agent := Agent{Instructions: turn.Instructions, Tools: turn.Tools, Languages: t.languages}
		reqTurn := turnOf(turn)
		reqTurn.SessionID = c.sessionID
		var answer Answer
		sent := time.Now()
		answer, said, err = t.decideWords(ctx, agent, reqTurn, turn.Audio)
		latency = time.Since(sent)
		if err != nil {
			return Check{}, err
		}
		return asker.Hearer().rule(policy, turn, answer)
	}()
	t.checked(err, deadline, c.participant)
	checks.WithLabelValues(outcome(err)).Inc()
	if err == nil {
		checkSeconds.Observe(time.Since(c.asked).Seconds())
	}
	t.logCheck(turn, pauseCheck{first: true, voiced: c.voiced, length: c.length, participant: c.participant, asked: c.asked}, checked, false, err)
	if err != nil {
		t.resumePlayoutForOver(c.utterance)
		return
	}
	// Resume immediately on line 1 when floor control lets the agent keep talking;
	// keep muted while Stop/Shorten awaits line-2 words.
	overTakes := checked.Ruling.Disposition != harness.Ignore && checked.Ruling.Floor != harness.Continue
	if overTakes {
		t.mu.Lock()
		if t.over.utterance == c.utterance {
			t.over.taking = true
		}
		t.mu.Unlock()
	} else {
		t.resumePlayoutForOver(c.utterance)
	}
	// The check is reported once it is known whether its ruling was handed to the agent, which
	// waits for its words, about the reply it was asked over: a stop ends that reply.
	reported := Checked{Participant: c.participant.ID, Turn: turn.ReplyID, Source: t.id, At: c.asked, Latency: latency, OverAgent: true,
		Answer: checked.Answer}
	reportDeferred := false
	defer func() {
		if !reportDeferred {
			asker.Hearer().report(reported)
		}
	}()
	var words Words
	select {
	case words = <-said:
	case <-t.ctx.Done():
		if overTakes {
			t.resumePlayoutForOver(c.utterance)
		}
		return
	}
	if words.Err != nil {
		if overTakes {
			t.resumePlayoutForOver(c.utterance)
		}
		transcribeFailures.WithLabelValues(failure(words.Err)).Inc()
		t.logger.Debug("the chorus-asr server did not write the words of a check over the agent, whose ruling is not acted on",
			"participant", c.participant.ID, "error", words.Err)
		return
	}
	audioMs, wordsMs := float64(c.audio.Duration.Microseconds())/1000, float64(time.Since(c.asked).Microseconds())/1000
	text := strings.TrimSpace(words.Text)
	if text == "" && overTakes && t.words != nil {
		// Re-check external STT under t.mu so words arriving between decideWords and here are
		// delivered immediately; otherwise park the Stop/Shorten ruling until Heard receives them.
		parked := false
		t.mu.Lock()
		if latest := strings.TrimSpace(t.words.soFar().Text); latest != "" {
			text = latest
		} else if t.floorMode == floorActive && t.over.utterance == c.utterance && !t.pause.isEnded() && t.over.speaking &&
			(t.pendingStop == nil || t.pendingStop.fromOver) {
			t.setPendingStopLocked(pendingStop{
				utterance: c.utterance,
				fromOver:  true,
				ruled:     Ruled{Check: checked, Speaking: true, Overheard: true, Began: c.began, AudioMs: audioMs, Utterance: c.utterance},
				checked:   reported,
			})
			parked = true
			reportDeferred = true
		}
		t.mu.Unlock()
		if parked {
			t.reportDroppedStops()
			return
		}
	}
	if text == "" {
		if overTakes {
			t.resumePlayoutForOver(c.utterance)
		}
		return
	}
	spoken := t.sent.establish(c.utterance, words.Language)
	if words.Language == "" || words.Language == spoken {
		t.mu.Lock()
		if t.over.utterance == c.utterance {
			t.over.words = text
		}
		t.mu.Unlock()
	}
	if c.whole && t.interims && (words.Language == "" || words.Language == spoken) && t.sent.over(c.utterance-1) {
		t.send(stt.Transcript{
			Participant:      c.participant,
			Mode:             stt.ModeReplacement,
			Interim:          true,
			Utterance:        c.utterance,
			Text:             text,
			Language:         words.Language,
			Speaker:          words.Speaker,
			Provider:         ProviderName,
			Model:            t.model,
			ProcessingTimeMs: wordsMs,
			AudioDurationMs:  audioMs,
		})
	}
	if !overTakes {
		return
	}
	if t.overtaken(c) {
		t.resumePlayoutForOver(c.utterance)
		t.logger.Debug("a check over the agent answered after its utterance ended, which is not acted on",
			"participant", c.participant.ID, "utterance", c.utterance, "floor", checked.Ruling.Floor)
		return
	}
	ruled := Ruled{Check: checked, Words: text, Speaking: true, Overheard: true, Began: c.began, AudioMs: audioMs, WordsMs: wordsMs, Utterance: c.utterance}
	acted := asker.Overheard(c.participant, ruled)
	if acted {
		t.clearPendingStopAfterAct()
	}
	if acted || t.words == nil {
		reported.Acted = acted
		return
	}
	// External STT may still be revising an early partial (e.g. a 1-word non-stop prefix or
	// short echo prefix). Keep the ruling retryable on subsequent Heard updates.
	reportDeferred = true
	t.retryOrParkStop(asker, c.participant, c.utterance, true, 0, c.asked, ruled, reported, false)
}

// wroteWords says words of utterance have been written: an interim shown while the caller
// talked, or a check over the agent's in the utterance's language (over.words).
func (t *Transcriber) wroteWords(utterance int64) bool {
	t.mu.Lock()
	over := t.over.utterance == utterance && t.over.words != ""
	t.mu.Unlock()
	return over || t.sent.wrote(utterance)
}

// overtaken says the utterance a check over the agent asked about has ended since, a pause
// check having ended it with a ruling of its own: the check is about an utterance that is
// over, and that ruling is the one that stands.
func (t *Transcriber) overtaken(c overCheck) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.over.utterance != c.utterance || t.pause.isEnded()
}

// check asks the server about a pause, and keeps what it said if the pause is still going on.
func (t *Transcriber) check(asker Asker, c pauseCheck) {
	defer t.running.Done()
	turn := asker.Moment(c.participant)
	// Consecutive free-floor checks reaching the bar are tracked per pause on t.pause.inARow;
	// over-agent checks have no p_eot to count.
	turn.ParticipantID = c.participant.ID
	turn.Audio, turn.Paused, turn.FirstPause = c.audio, c.paused, c.firstPause
	deadline := harness.HearDeadline(turn)
	ctx, cancel := context.WithTimeout(t.ctx, deadline)
	defer cancel()
	var said <-chan Words
	var policy Policy
	var latency time.Duration
	checked, err := func() (Check, error) {
		var err error
		if policy, err = t.client.Policy(ctx); err != nil {
			return Check{}, err
		}
		agent := Agent{Instructions: turn.Instructions, Tools: turn.Tools, Languages: t.languages}
		reqTurn := turnOf(turn)
		reqTurn.SessionID = c.sessionID
		var answer Answer
		sent := time.Now()
		if c.first && t.words == nil {
			answer, said, err = t.client.decideWordsFor(t.ctx, ctx, agent, reqTurn, turn.Audio)
		} else {
			// The others' words are written already, and a floor that rules alone has the
			// other transcriber's.
			answer, err = t.client.Decide(ctx, agent, reqTurn, turn.Audio)
		}
		latency = time.Since(sent)
		if err != nil {
			return Check{}, err
		}
		return asker.Hearer().eval(policy, turn, answer)
	}()
	t.checked(err, deadline, c.participant)
	checks.WithLabelValues(outcome(err)).Inc()
	if err == nil {
		checkSeconds.Observe(time.Since(c.asked).Seconds())
	}
	// Over the agent the model says what to do about the floor, and not whether the caller
	// has finished: its answer has no p_eot. Whose the pause is says what the ruling means.
	//
	// The caller's, where they began the utterance before they had heard the agent: they
	// were going on with their own turn, which the agent began to answer over, and a ruling
	// that the agent may talk on says nothing of whether they have finished. Ended at once, a
	// pause of 200 ms in "Last four 9821, 14 Cedar Lane", begun 2 s before the reply could be
	// heard, ended the utterance on its first half, its words written as nothing. The check
	// ends nothing before the policy's cap, where the turn has ended whatever the model says,
	// and its ruling stands while the agent talks on (standsOver). That is for a caller who was
	// saying words, some of them written by then (wroteWords). An utterance none of which has
	// been written is a noise the speech gate opened on before the reply, a room's babble, and
	// ends as one begun over the agent does: left standing, babble that never paused for the
	// cap ran on through the reply and took the caller's next line in with it, which was
	// answered a babble cycle late or cut at the utterance limit.
	//
	// The agent's, where they began over it, while they could hear it: a ruling that it may
	// talk on ends the utterance, as the model let the agent talk through it (a murmur, a
	// cough, the agent's own voice heard back), and what the caller says next is an utterance
	// of its own. Run on, the agent's echo took the caller's question in with it.
	//
	// Either way a ruling to stop or shorten is acted on at once, as a check over the agent
	// without a pause is (Overheard), and the ruling stands. Once the agent has given way,
	// stopped or playing out the tail of a reply it shortened, the floor is the caller's: a
	// ruling that they take it, made with the conversation in view, ends their turn ("And in
	// Lisbon." over a forecast the agent shortened is answered at once, where with the floor
	// free the model waited on it for 2 s), and one that the agent go on ends nothing.
	var stopping *Ruled
	standing, heard := false, false
	if err == nil && turn.Speaking {
		floor := checked.Ruling.Floor
		takes := checked.Ruling.Disposition != harness.Ignore && (floor == harness.Stop || floor == harness.Shorten)
		given := asker.GivenWay()
		heard = asker.HeardBefore(c.began)
		switch {
		case c.paused >= policy.Cap():
			checked.Ended = true
		case takes && given:
			checked.Ended = true
		case !takes && !given && (heard || !t.wroteWords(c.utterance)):
			checked.Ended = true
		default:
			checked.Ended, standing = false, true
			if takes {
				stopping = &Ruled{Check: checked, Speaking: true, Overheard: true, Began: c.began, Paused: c.paused, Utterance: c.utterance}
			}
		}
	}
	// The check is reported where its ruling is applied, or let go of: acted on if it ended
	// the turn, or its stop is handed to the agent now, and before its words can go out as the
	// utterance's final, which the turn it leads to is put to the flow controller with.
	reported := Checked{Participant: c.participant.ID, Turn: checkedTurn(turn, ""), Source: t.id, Utterance: c.utterance, At: c.asked,
		Latency: latency, OverAgent: turn.Speaking, Paused: c.paused, Answer: checked.Answer, Point: checked.Ending.Name}
	report := func(acted bool) {
		if err == nil {
			reported.Acted = acted
			asker.Hearer().report(reported)
		}
	}
	t.mu.Lock()
	p := &t.pause
	if p.epoch != c.epoch || p.state != pauseChecking {
		// The caller spoke again, the utterance ended, or the pause already fell back:
		// nobody waits for this check, and it must not mutate inARow on a newer pause.
		t.mu.Unlock()
		t.logCheck(turn, c, checked, heard, err)
		report(false)
		return
	}
	if err != nil {
		hadPre := p.preSpeculated
		p.preSpeculated = false
		if p.resumed {
			t.pause = pause{epoch: p.epoch + 1}
		} else {
			p.state = pauseFailedFallback
		}
		// A server that will never rule, with no policy for its model or refusing the
		// request, is asked no more on the transcriber's own behalf: every pause would
		// otherwise cost a request that fails. An agent asking keeps asking, as it chose to.
		_, own := t.asker.(neutralAgent)
		if own && Misconfigured(err) {
			t.asker = nil
			t.mu.Unlock()
			t.logCheck(turn, c, checked, heard, err)
			t.logger.Warn("the chorus-asr server can't rule on pauses, so this session's utterances end on the words alone",
				"participant", c.participant.ID, "error", err)
			return
		}
		t.mu.Unlock()
		t.logCheck(turn, c, checked, heard, err)
		t.resumePlayoutIfClear()
		if hadPre {
			t.cancelPreSpeculate(asker, c.participant)
		}
		t.logger.Debug("the chorus-asr server did not rule on a pause, its words are asked for alone",
			"participant", c.participant.ID, "error", err)
		return
	}
	if !turn.Speaking {
		if *checked.Answer.PEOT >= checked.Bar {
			p.inARow++
		} else {
			p.inARow = 0
		}
		checked = applyInARow(policy, turn, checked, p.inARow)
		t.stillBound = stillBound(checked.Ending)
		if p.freePauseNum == 0 {
			t.freePauses++
			p.freePauseNum = t.freePauses
		}
		if t.pendingStop != nil && t.pendingStop.fromOver {
			t.clearPendingStopLocked()
		}
	}
	deferred := false
	hasDropped := false
	// A stop is handed over with the pause's words, which the agent tells its own echo by:
	// the first check's, now if they are written, and otherwise once they are (await), though
	// the caller is voiced again before then. A floor that rules alone has the other
	// transcriber's so far.
	if stopping != nil {
		switch {
		case t.words != nil:
			if text := strings.TrimSpace(t.words.soFar().Text); text != "" {
				stopping.Words, stopping.AudioMs, stopping.WordsMs = text, milliseconds(c.length), milliseconds(time.Since(c.asked))
			} else {
				// External STT has not emitted words yet; defer the stop until Heard receives them.
				stopping.AudioMs = milliseconds(c.length)
				t.setPendingStopLocked(pendingStop{utterance: c.utterance, epoch: c.epoch, ruled: *stopping, checked: reported})
				stopping = nil
				deferred = true
			}
		case p.words == nil:
			// Handed over with the words, if they come (await), where the check is reported.
			t.setPendingStopLocked(pendingStop{utterance: c.utterance, epoch: c.epoch, ruled: *stopping, checked: reported})
			stopping = nil
			deferred = true
		default:
			stopping.Words, stopping.AudioMs, stopping.WordsMs = *p.words, p.audioMs, p.wordsMs
		}
	}
	ended := checked.Ended
	var preSpecText string
	var cancelPre bool
	switch {
	case ended:
		p.state = pauseEndedAwaitingWords
		p.ended, p.endedAt = &Ruled{Check: checked, Speaking: turn.Speaking, Paused: c.paused, Utterance: c.utterance}, c.at
		t.clearPendingStopLocked()
		if t.words != nil {
			t.cutLocked(c, c.asked.Add(-c.paused))
		}
	case p.resumed:
		// Speech came while the check was out, and it did not end the turn: the pause is
		// over. Its words, if asked for, are still the utterance's so far (await).
		cancelPre = p.preSpeculated
		t.pause = pause{epoch: p.epoch + 1}
	case standing:
		cancelPre = p.preSpeculated
		p.preSpeculated = false
		p.state = pauseStandingOverAgent
		p.standing, p.polled = &Ruled{Check: checked, Speaking: true, Paused: c.paused, Utterance: c.utterance}, 0
	default:
		p.state = pauseWaitingNextCheck
		if !turn.Speaking && checked.Answer.PEOT != nil && *checked.Answer.PEOT >= preSpeculatePEOT &&
			(checked.Answer.Ruling == nil || checked.Answer.Ruling.Disposition != string(harness.Ignore)) {
			p.softEOT = true
			if !p.preSpeculated {
				switch {
				case t.words != nil:
					preSpecText = strings.TrimSpace(t.words.soFar().Text)
				case p.words != nil:
					preSpecText = *p.words
				}
				if preSpecText != "" {
					p.preSpeculated = true
				}
			}
		}
	}
	handed := stopping != nil && stopping.Words != ""
	hasDropped = len(t.droppedStops) > 0
	t.mu.Unlock()
	t.logCheck(turn, c, checked, heard, err)
	if hasDropped {
		t.reportDroppedStops()
	}
	if !deferred && !handed {
		t.resumePlayoutIfClear()
	}
	if cancelPre {
		t.cancelPreSpeculate(asker, c.participant)
	} else if preSpecText != "" {
		t.startPreSpeculate(asker, c.participant, c.epoch, preSpecText)
	}
	if !deferred && !handed {
		// An utterance ended over the agent on a ruling to go on was no interruption of it.
		report(actedOn(turn.Speaking, ended, checked.Ruling))
	}
	if handed {
		acted := asker.Overheard(c.participant, *stopping)
		if acted {
			t.clearPendingStopAfterAct()
		}
		if acted || t.words == nil {
			report(acted)
		} else {
			// External STT may still be revising an early partial (e.g. "Start." -> "Stop.").
			// Keep the standing stop retryable on subsequent Heard updates until the pause
			// ends or the revised words take the floor.
			t.retryOrParkStop(asker, c.participant, c.utterance, false, c.epoch, c.asked, *stopping, reported, false)
		}
	}
	if said != nil {
		c.free = !turn.Speaking
		if t.startRunning() {
			goroutine.Go(t.call, func() { t.await(c, said) })
		}
	}
	t.finish(c.epoch)
}

// logCheck says what a check asked and what came of it, for a call's debug log: no audio
// and no words. heardBefore says, over the agent, whether the caller had heard it when they
// began the utterance.
func (t *Transcriber) logCheck(turn harness.FlowTurn, c pauseCheck, checked Check, heardBefore bool, err error) {
	attributes := []any{"participant", c.participant.ID, "speaking", turn.Speaking, "paused_ms", c.paused.Milliseconds(),
		"voiced_ms", c.voiced.Milliseconds(), "utterance_ms", c.length.Milliseconds(), "first", c.first, "first_pause", c.firstPause,
		"heard_before", heardBefore, "took_ms", time.Since(c.asked).Milliseconds()}
	if err != nil {
		t.logger.Debug("chorus-asr did not rule on a check", append(attributes, "error", err)...)
		return
	}
	var pEOT any
	if checked.Answer.PEOT != nil {
		pEOT = *checked.Answer.PEOT
	}
	t.logger.Debug("chorus-asr checked", append(attributes, "answer", checked.Answer.Answer, "p_eot", pEOT, "bar", checked.Bar,
		"in_a_row", checked.InARow, "ended", checked.Ended, "disposition", checked.Ruling.Disposition, "floor", checked.Ruling.Floor)...)
}

// await keeps the words of a pause's first check, once written, and shows them meanwhile
// (Interim) when the check did not end the turn: they are the words so far, written anyway,
// and the final is as it would be without them. A stop a check of the pause ruled over the
// agent is handed over with them (Overheard), the pause over or not, while its utterance goes
// on and no later pause has ended it.
func (t *Transcriber) await(c pauseCheck, said <-chan Words) {
	defer t.running.Done()
	var words Words
	select {
	case words = <-said:
	case <-t.ctx.Done():
		return
	}
	audioMs, wordsMs := float64(c.audio.Duration.Microseconds())/1000, float64(time.Since(c.asked).Microseconds())/1000
	t.mu.Lock()
	p := &t.pause
	// The pause may be over, the caller having gone on: its words are still the utterance's
	// so far, to show and to say what language it is in, though no final is made of them.
	same := p.epoch == c.epoch && p.utterance == c.utterance
	// A stop ruled at the pause waits for no other words. One ruled at a pause the caller went
	// on from is handed over unless a later pause of the utterance has ended it with a ruling
	// of its own, which is the one that stands, as for a check over the agent (overtaken).
	var stopping Ruled
	var stoppedAt Checked
	var ruledStop bool
	if ps := t.pendingStop; ps != nil && !ps.fromOver && ps.epoch == c.epoch {
		stopping, stoppedAt, ruledStop = ps.ruled, ps.checked, true
		t.pendingStop = nil
	}
	stopped := ruledStop && stopping.Utterance == c.utterance && (same || !p.isEnded())
	asker := t.asker
	// The check the stop was ruled at is reported as it is handed over, or not.
	reportStop := func(acted bool) {
		if ruledStop && asker != nil {
			stoppedAt.Acted = acted
			asker.Hearer().report(stoppedAt)
		}
	}
	if words.Err != nil {
		var hadPre bool
		if same {
			hadPre = p.preSpeculated
			p.preSpeculated = false
			if p.resumed || p.resumedTalked > 0 {
				t.pause = pause{epoch: p.epoch + 1}
			} else {
				p.state = pauseFailedFallback
			}
		}
		t.mu.Unlock()
		if hadPre {
			t.cancelPreSpeculate(asker, c.participant)
		}
		if ruledStop {
			t.resumePlayoutIfClear()
		}
		reportStop(false)
		transcribeFailures.WithLabelValues(failure(words.Err)).Inc()
		t.logger.Warn("the chorus-asr server did not write a pause's words, they are asked for alone",
			"participant", c.participant.ID, "error", words.Err)
		return
	}
	text := strings.TrimSpace(words.Text)
	if text != "" {
		t.fallbackText, t.fallbackLang, t.fallbackUtterance = text, words.Language, c.utterance
	}
	if c.free && words.Noise == "" {
		t.wroteLocked(c.utterance, c.at, c.talked, text)
	}
	waiting := true
	var preSpecText string
	if same {
		p.words, p.language, p.audioMs, p.wordsMs, p.noise = &text, words.Language, audioMs, wordsMs, words.Noise
		waiting = !p.isEnded()
		if waiting && !p.resumed && p.softEOT && !p.preSpeculated && text != "" {
			p.preSpeculated = true
			preSpecText = text
		}
	}
	handed := stopped && text != "" && asker != nil
	t.mu.Unlock()
	if preSpecText != "" {
		t.startPreSpeculate(asker, c.participant, c.epoch, preSpecText)
	}
	if ruledStop && !handed {
		t.resumePlayoutIfClear()
	}
	if handed {
		stopping.Words, stopping.AudioMs, stopping.WordsMs = text, audioMs, wordsMs
		acted := asker.Overheard(c.participant, stopping)
		reportStop(acted)
	} else {
		reportStop(false)
	}
	if text == "" {
		t.finish(c.epoch)
		return
	}
	// The utterance's first words at a pause say what language it is spoken in, which its
	// interims are held to: a pause's words in another are kept for the final, not shown.
	// Nor are they shown before the utterance before has had its final.
	spoken := t.sent.establish(c.utterance, words.Language)
	if waiting && t.interims && (words.Language == "" || words.Language == spoken) && t.sent.over(c.utterance-1) {
		t.send(stt.Transcript{
			Participant:      c.participant,
			Mode:             stt.ModeReplacement,
			Interim:          true,
			Utterance:        c.utterance,
			Text:             text,
			Language:         words.Language,
			Provider:         ProviderName,
			Model:            t.model,
			ProcessingTimeMs: wordsMs,
			AudioDurationMs:  audioMs,
		})
	}
	t.finish(c.epoch)
}

// finish sends the words of a pause a check ended, once both are in: the ruling to the
// agent, then the words as the utterance's final. Words that came back empty are nothing
// heard, and end the utterance with nothing sent.
func (t *Transcriber) finish(epoch int64) {
	t.mu.Lock()
	p := &t.pause
	if p.epoch != epoch || p.state != pauseEndedAwaitingWords || p.words == nil {
		t.mu.Unlock()
		return
	}
	p.state = pauseDone
	ruled, asker, participant, utterance, noise := *p.ended, t.asker, p.participant, p.utterance, p.noise
	language, speaker := p.language, p.speaker
	ruled.Words, ruled.AudioMs, ruled.WordsMs = *p.words, p.audioMs, p.wordsMs
	// The words of the pause that ended the utterance may come back empty where a check over
	// the agent wrote some of it: the utterance is those words, as far as that check heard it.
	// Not where the server said why it wrote none (a voice in another language, a murmur it
	// ruled ignored): the pause heard the whole of it, and a check over the agent that heard
	// less may have taken a room's voice for words in the caller's language.
	// Only for chorus-asr's own transcription (t.words == nil): a floor backed by another
	// transcriber snapshots words.soFar() into over.words, which is stale once the cut settles
	// empty (e.g. a retracted partial or failover).
	if t.words == nil && ruled.Words == "" && noise == "" && t.over.utterance == utterance && t.over.words != "" {
		ruled.Words = t.over.words
	}
	cancelPre := ruled.Words == "" && p.preSpeculated
	if cancelPre {
		p.preSpeculated = false
	}
	t.mu.Unlock()
	if ruled.Words == "" {
		if cancelPre {
			t.cancelPreSpeculate(asker, participant)
		}
		// Nothing is lost where the server wrote no words on purpose, saying why (a murmur over
		// the agent, "uh-huh", ruled ignored; a voice in another language), or the model ruled
		// there was nothing to answer. Words it ruled were to be answered, and that came back
		// as nothing with no reason, were.
		log := t.logger.Debug
		if d := ruled.Ruling.Disposition; noise == "" && (d == harness.Respond || d == harness.Clarify) {
			log = t.logger.Warn
		}
		log("an utterance a check ended came back with no words, so nothing of it is sent",
			"participant", participant.ID, "utterance", utterance, "speaking", ruled.Speaking, "paused_ms", ruled.Paused.Milliseconds(),
			"disposition", ruled.Ruling.Disposition, "floor", ruled.Ruling.Floor, "noise", noise)
		t.sent.ended(utterance)
		return
	}
	if asker != nil {
		asker.Ruled(participant, ruled)
	}
	provider, model := t.writer()
	t.send(stt.Transcript{
		Participant:      participant,
		Mode:             stt.ModeFinal,
		Utterance:        utterance,
		Text:             ruled.Words,
		Language:         language,
		Speaker:          speaker,
		Provider:         provider,
		Model:            model,
		ProcessingTimeMs: ruled.WordsMs,
		AudioDurationMs:  ruled.AudioMs,
	})
}
