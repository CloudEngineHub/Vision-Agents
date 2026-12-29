package audiofloor

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesyncim/gopus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName and DefaultModel name the transcriber in routing.
const (
	ProviderName = "stream"
	DefaultModel = "chorus-asr"
)

// A frame is speech when it is loud enough and the speech detector, Opus's neural speech
// analysis, scores it as speech: the level says when the voice stops, as the detector's
// score lingers for about 200 ms after it, and the score tells speech from noise, hum and
// clicks, however loud.
const (
	// voiceLevel is the root mean square, as a fraction of full scale, from which a frame
	// can be speech: about -48 dBFS, below quiet speech and above a phone line's hiss.
	voiceLevel = 0.004
	// speechScore is the detector's score from which a frame is speech, and detectorWarmup
	// the windows it adapts for first, as the server's speech gate reads them.
	speechScore    = 0.5
	detectorWarmup = 10
	// writeAfter is the pause at which a run settled by the transcriber writing the words
	// ends the utterance when no pause check could rule on it, and endAfter the silence cap
	// fallback.
	writeAfter = 200 * time.Millisecond
	endAfter   = 2500 * time.Millisecond
	// preroll is the audio kept ahead of an utterance's first voiced frame, so that a gate
	// that opens late doesn't cut the first sound off.
	preroll = 300 * time.Millisecond
	// maxUtterance bounds one that never pauses, and with it what a session holds: at it,
	// the utterance ends as it is.
	maxUtterance = 60 * time.Second
	// failoverAfter is how many checks in a row the server must not answer (Unreachable),
	// none answered in between and the last at least failoverWindow after the first, before
	// the floor steps aside for the call.
	failoverAfter  = 3
	failoverWindow = 8 * time.Second
	// probeFirst is how long a floor that stepped aside waits before it first asks the server
	// whether it rules again, each wait after it twice the last, up to probeCap; a floor that
	// steps aside again goes on from the last wait rather than starting over. A stall of the
	// server, or of the line to it, lasts seconds; one that outlasts a minute is asked about
	// once a minute, which a server that is down costs nothing.
	probeFirst = 10 * time.Second
	probeCap   = time.Minute
	// retakeQuiet is how long the caller must have been quiet before a floor whose server
	// rules again takes the floor back: past the other transcriber's final of what they said,
	// which comes in a few hundred milliseconds, so the utterance it begins is a new one.
	retakeQuiet = 500 * time.Millisecond
	eventBuffer = 64
)

// Isolator preprocesses a 20 ms 16 kHz mono PCM frame for the speech gate alone, leaving the
// raw audio written to the utterance stream untouched. Separating aggressive
// noise/background-speaker isolation onto the floor-gating path prevents distant speakers or
// steady room noise from holding the speech gate open.
type Isolator interface {
	Isolate(frame []int16) []int16
}

// Transcriber is a chorus-asr floor that rules on a participant's turns (NewFloor) while
// another transcriber writes their words. It hears the caller's audio, asks chorus-asr about
// each pause and about speech over the agent, and settles the other transcriber's words into
// each turn the floor ends.
type Transcriber struct {
	// id tells this floor's checks from another's (Checked.Source), whose utterances are
	// numbered alike. sessionPrefix prefixes X-Session-Id for this floor's utterances.
	id            uint64
	sessionPrefix string
	client        *Client
	model         string
	languages     []string
	logger        *slog.Logger
	emitter       *stt.Emitter
	// now is the clock the failover window is measured by: time.Now, but in tests.
	now func() time.Time
	// ctx is the session's lifetime, made in Start.
	ctx    context.Context
	cancel context.CancelFunc
	// call is the context of the call that Start got. The goroutines of the session start
	// under it, so a panic in one of them stops that call.
	call context.Context

	// What ProcessAudio keeps, on the session's own goroutine: the frame being filled, the
	// optional speech-gate isolator, the detector that scores each, and the stream of them.
	isolator Isolator
	detector *gopus.SpeechDetector
	frame    [frameSamples]int16
	filled   int
	windows  int
	heard    *Stream
	// The utterance being heard: its audio is heard's from frame start on, and no earlier
	// than the frame ended, where the last one ended. voiced says it has had speech, from
	// frame voicedFrom, talked counts its voiced frames, and quiet how long the pause going
	// on has lasted.
	start, ended int64
	voiced       bool
	voicedFrom   int64
	quiet        time.Duration
	utterance    int64
	talked       int64
	// sent is the last words of the utterance to have gone out, which every transcript is
	// held to (send): none after the final.
	sent sentWords
	// toldAt is when the asker was last told the caller is in an utterance (Hearing), in
	// frames.
	toldAt int64
	// stillOf is the utterance the clock of a pause the gate can't hear is of (still).
	stillOf int64
	// words are what another transcriber writes of the participant's audio, which this
	// floor's utterances are made of, and finalize asks that transcriber for the final of
	// the run it has open.
	words    *spoken
	finalize func() (bool, error)
	closeMu  sync.Mutex
	closed   atomic.Bool

	// The checks of the pause going on, asked for asker (AskOnPauses), each run on a
	// goroutine of its own, and how many of the utterance's free-floor pauses have been
	// checked. Nil asks about none.
	mu            sync.Mutex
	preSpecMu     sync.Mutex
	asker         Asker
	pause         pause
	freePauses    int
	over          overChecks
	running       sync.WaitGroup
	playoutHolder string
	// pendingStop is an over-agent Stop/Shorten ruling (from either check or checkOver)
	// waiting for external STT words or for a revised partial after Overheard rejected an
	// earlier one. droppedStops are checks of stops cleared before they could act.
	pendingStop  *pendingStop
	stopInFlight int
	droppedStops []Checked
	// still is the utterance's words as the other transcriber last wrote them with the floor
	// free, which end a turn the speech gate held voiced (still.go), and stillBound how long
	// they must hold still, under the agent's point as its last check resolved it.
	still      stillWords
	stillBound time.Duration
	// unruled counts the checks in a row the server did not rule on, and unruledSince is when
	// the first of them was asked (checked).
	unruled      int
	unruledSince time.Time

	// Probe backoff for a stepped-aside floor; probeFirst and probeCap are fields so tests
	// can shorten them, and probeWait (guarded by mu) tracks the last wait used.
	probeFirst, probeCap time.Duration
	probeWait            time.Duration
	// asideQuiet is how long the caller has been quiet while stepped aside, owned by the
	// session's goroutine.
	asideQuiet time.Duration
	// Failover and retake state (guarded by mu): asideSince is when it stepped aside,
	// floorMode tracks probing/ready/waiting-for-writer-close, writerOpen tracks whether
	// the other transcriber has an unsettled run, and writerWaitSince bounds
	// floorWaitingWriterClose by finalWait.
	asideSince      time.Time
	floorMode       floorMode
	writerOpen      bool
	writerWaitSince time.Time
}

// sessionID returns the streaming session key for an utterance whose audio still
// begins at utterance start (length <= Window). Once an utterance exceeds Window,
// Last(Window) slides forward on every tick and cannot prefix-hit, so it returns "".
func (t *Transcriber) sessionID(utterance int64, length time.Duration) string {
	if t.sessionPrefix == "" || length > Window {
		return ""
	}
	return t.sessionPrefix + "-" + strconv.FormatInt(utterance, 10)
}

// WithIsolator sets an optional voice isolator for the speech-gate stream while keeping the
// raw audio intact for decision inference. Call before Start.
func (t *Transcriber) WithIsolator(isolator Isolator) *Transcriber {
	t.isolator = isolator
	return t
}

// gateFrame returns the frame to feed the speech gate: isolated when an Isolator is set, or
// the raw frame otherwise.
func (t *Transcriber) gateFrame(raw []int16) []int16 {
	if t.isolator != nil {
		return t.isolator.Isolate(raw)
	}
	return raw
}

// Start opens the session. It asks the server nothing.
func (t *Transcriber) Start(ctx context.Context) error {
	t.call = ctx
	var err error
	if t.heard, err = t.client.NewStream(maxUtterance); err != nil {
		return err
	}
	if t.detector, err = gopus.NewSpeechDetector(SampleRate); err != nil {
		return stack.Wrap(err)
	}
	t.ctx, t.cancel = context.WithCancel(context.WithoutCancel(ctx))
	t.emitter.Send(stt.Connected{Provider: ProviderName, Model: t.model, At: time.Now()})
	return nil
}

// readFrame accumulates 20 ms of 16 kHz PCM, appends it to the utterance stream, and scores
// it with the speech detector. Used by both active processing and stepped-aside mode.
func (t *Transcriber) readFrame(samples []int16) (rest []int16, speech, ready bool, err error) {
	n := copy(t.frame[t.filled:], samples)
	rest, t.filled = samples[n:], t.filled+n
	if t.filled < frameSamples {
		return rest, false, false, nil
	}
	t.filled = 0
	if err := t.heard.Write(t.frame[:]); err != nil {
		return nil, false, false, err
	}
	gate := t.gateFrame(t.frame[:])
	score, err := t.detector.AnalyzeInt16(gate)
	if err != nil {
		return nil, false, false, stack.Wrap(err)
	}
	t.windows++
	return rest, t.windows > detectorWarmup && score >= speechScore && level(gate) >= voiceLevel, true, nil
}

// ProcessAudio keeps the utterance's audio, 20 ms at a time, and asks for its words at its
// pauses.
func (t *Transcriber) ProcessAudio(pcm stt.PcmData, participant stt.Participant) error {
	if t.ctx == nil {
		return stack.Wrap(errors.New("audiofloor: the session is not open"))
	}
	if t.closed.Load() {
		// A floor's audio comes on the listener's goroutine, which may not have heard yet that
		// it is closed.
		return nil
	}
	if err := pcm.Validate(stt.SampleRate); err != nil {
		return err
	}
	if t.isSteppedAside() {
		// A floor that stepped aside asks about nothing, but keeps hearing, so that it can take
		// the floor back at a quiet moment with the audio before it at hand.
		return t.aside(pcm, participant)
	}
	for samples := pcm.Samples; len(samples) > 0; {
		if t.isSteppedAside() {
			return t.aside(stt.PcmData{Samples: samples, SampleRate: pcm.SampleRate, Channels: pcm.Channels}, participant)
		}
		var speech, ready bool
		var err error
		samples, speech, ready, err = t.readFrame(samples)
		if err != nil {
			return err
		}
		if !ready {
			break
		}
		t.step(speech, participant)
	}
	return nil
}

// step reads one frame, speech or not, and asks chorus-asr about pauses and speech over
// the agent.
func (t *Transcriber) step(speech bool, participant stt.Participant) {
	onset := false
	if at, rFrom, rLast, rTalked, ok := t.endedOnCheck(); ok {
		// A pause check ended the utterance on its words: the next begins after its audio.
		// Preserve any voiced frames that arrived while the previous turn waited for its words,
		// clamping start so dead silence ahead of resumed speech is not prepended.
		t.utterance++
		t.start, t.ended = at, at
		if rTalked > 0 {
			t.start = max(rFrom-int64(preroll/frame), at)
			t.voiced = true
			t.voicedFrom = rFrom
			t.talked = rTalked
			t.quiet = time.Duration(max(t.heard.Frames()-1-rLast, 0)) * frame
			onset = true
		} else {
			t.voiced, t.quiet, t.talked = false, 0, 0
		}
	}
	if speech {
		if !t.voiced {
			t.voicedFrom = t.heard.Frames()
			onset = true
		}
		t.voiced, t.quiet = true, 0
		t.talked++
		t.resumed(t.heard.Frames())
	} else {
		t.quiet += frame
	}
	if onset {
		// New speech for this utterance must not let a lingering unbound cut from a
		// previous utterance (e.g. endOnWords waiting out runLead) hijack the new STT run.
		t.words.settleUnboundCutBefore(t.utterance + 1)
		t.pausePlayout(participant.ID)
	}
	heard := t.heard.Frames()
	if t.voiced && t.stillOf != t.utterance+1 {
		t.newStill()
	}
	switch {
	case !t.voiced:
		t.start = max(heard-int64(preroll/frame), t.ended)
		if t.words.stray(runLead) {
			// Words the other transcriber settled with no voice heard since: of a run that
			// came in after the floor gave up waiting for it, or too quiet for the speech
			// gate. No pause will end an utterance on them, as none began, so they are a
			// turn of their own once no voice has begun runLead after them, rather than the
			// next utterance's, which may never come.
			t.endOnWords(participant, heard)
			t.nextUtterance(heard)
		}
	case t.checksPause(participant, heard):
		// An agent's checks of the pause end the utterance, with its words.
	case t.quiet >= endAfter || heard-t.start >= int64(maxUtterance/frame) || t.wordsEnded():
		t.endOnWords(participant, heard)
		t.nextUtterance(heard)
	}
	if t.voiced {
		t.checksHeld(participant, heard)
	}
	if speech && !t.pauseEnded() {
		t.checksOver(participant, heard)
	}
	t.hearing(participant, heard)
}

func (t *Transcriber) pauseEnded() bool {
	t.mu.Lock()
	ended := t.pause.isEnded()
	t.mu.Unlock()
	return ended
}

// nextUtterance begins the next utterance after the one being heard ended at frame heard,
// with no audio and no speech yet. It runs on the session's goroutine.
func (t *Transcriber) nextUtterance(heard int64) {
	t.utterance++
	t.start, t.ended, t.voiced, t.quiet, t.talked = heard, heard, false, 0, 0
	t.mu.Lock()
	cancelPre, preAsker, preParticipant := t.pause.preSpeculated, t.asker, t.pause.participant
	t.newUtteranceLocked()
	t.mu.Unlock()
	if cancelPre {
		t.cancelPreSpeculate(preAsker, preParticipant)
	}
	t.resumePlayout()
	t.reportDroppedStops()
}

// hearing tells the asker the caller is in an utterance, every interval of the policy while
// it lasts, so an agent waiting on a caller who has not finished hears an active line.
func (t *Transcriber) hearing(participant stt.Participant, heard int64) {
	if !t.voiced {
		return
	}
	_, every, _ := t.checkTimes()
	if t.toldAt > 0 && time.Duration(heard-t.toldAt)*frame < every {
		return
	}
	t.mu.Lock()
	asker := t.asker
	t.mu.Unlock()
	if asker == nil {
		return
	}
	t.toldAt = heard
	asker.Hearing(participant)
}

// Events carries the transcripts back.
func (t *Transcriber) Events() <-chan stt.Event { return t.emitter.Events() }

// startRunning reserves a slot in t.running unless Close has started, serializing
// WaitGroup.Add against Close's WaitGroup.Wait.
func (t *Transcriber) startRunning() bool {
	t.closeMu.Lock()
	defer t.closeMu.Unlock()
	if t.closed.Load() {
		return false
	}
	t.running.Add(1)
	return true
}

// Close stops a request still out and waits for it.
func (t *Transcriber) Close() error {
	t.closeMu.Lock()
	t.closed.Store(true)
	t.closeMu.Unlock()
	if t.cancel != nil {
		t.cancel()
		t.running.Wait()
	}
	if t.words != nil {
		t.words.cancelCut()
	}
	t.mu.Lock()
	cancelPre, preAsker, preParticipant := t.pause.preSpeculated, t.asker, t.pause.participant
	t.pause.preSpeculated = false
	t.mu.Unlock()
	if cancelPre {
		t.cancelPreSpeculate(preAsker, preParticipant)
	}
	t.resumePlayout()
	t.emitter.Send(stt.Disconnected{Provider: ProviderName, Model: t.model, Clean: true, At: time.Now()})
	t.emitter.Close()
	return nil
}

// LastAudio returns up to length of the most recent encoded audio heard by this floor,
// allowing callers to reuse its Opus stream instead of encoding a second copy alongside it.
func (t *Transcriber) LastAudio(length time.Duration) harness.Audio {
	if t == nil || t.heard == nil {
		return harness.Audio{}
	}
	return t.heard.Last(length)
}

// Provider is the stable provider name used in stats.
func (t *Transcriber) Provider() string { return ProviderName }

// Model is the model identifier used in stats.
func (t *Transcriber) Model() string { return t.model }

// failure is why a request failed, as requestErrors counts it: the HTTP status the server
// answered, timeout, or connection when nothing answered.
func failure(err error) string {
	var status *StatusError
	switch {
	case errors.As(err, &status):
		return strconv.Itoa(status.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "connection"
}

// level is a frame's root mean square, as a fraction of full scale.
func level(samples []int16) float64 {
	var sum float64
	for _, sample := range samples {
		sum += float64(sample) * float64(sample)
	}
	return math.Sqrt(sum/float64(len(samples))) / math.MaxInt16
}

// transcribers numbers transcribers (Transcriber.id).
var transcribers atomic.Uint64
