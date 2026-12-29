package audiofloor

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// resumedCutFrames is how many voiced frames of new speech (160 ms) during
// pauseEndedAwaitingWords settle an open external-STT cut early: streaming transcribers
// that keep one run open across a brief pause will otherwise append the next utterance's
// words into w.open before finalWait expires, letting giveUp steal them into the ended turn.
const resumedCutFrames = 8

// finalWait bounds how long an utterance the floor ended waits for the final of the run of
// speech the transcriber writing its words still had open: a final asked for (Finalizer)
// comes in a few hundred milliseconds, and one heard at the run's own end within a second in
// most calls. Past it the utterance ends on the words of that run as they stand.
const finalWait = time.Second

// runLead is how long after a run of speech begins the transcriber writing the words has shown
// some of it: AssemblyAI's first words of a run came 260 to 440 ms after its voice began on a
// live call. An utterance the floor ended with nothing open and words settled waits for a run
// begun before the voice stopped only until runLead after it stopped, not finalWait: past that,
// what kept the speech gate voiced after the transcriber's last final (a breath, the room, the
// line) was no words.
const runLead = 700 * time.Millisecond

var floorWords = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "chorus_asr_floor_words_total",
	Help: "Utterances the chorus-asr floor ended on another transcriber's words, by how those words were settled: " +
		"settled (the transcriber had written its final since the voice stopped), final (its final came within the wait), " +
		"run (it began another run first), partial (no final within the wait: the words as they stood), none (it wrote nothing) " +
		"or handover (runs it had settled when the floor handed the participant's turns over or took them back, sent as a turn of their own).",
}, []string{"settled"})

var floorHandovers = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "chorus_asr_floor_handovers_total",
	Help: "Times a chorus-asr floor that rules alone handed a participant's turns to the transcriber writing their words, " +
		"its server answering no check for a while (to=transcriber), and took them back once it answered again (to=chorus-asr).",
}, []string{"to"})

// cutTimer is a stoppable, resettable timer backing a cut's wait for external STT words.
type cutTimer interface {
	Stop() bool
	Reset(time.Duration) bool
}

// cutClock provides the current time and timers for spoken word cuts so tests can drive
// finalWait and runLead deterministically without racing a busy machine's wall clock.
type cutClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) cutTimer
}

type realClock struct{}

func (realClock) Now() time.Time                               { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) cutTimer { return time.AfterFunc(d, f) }

// spokenWords are the words another transcriber settled for an utterance ended by the floor.
type spokenWords struct {
	Text     string
	Language string
	Speaker  string
	Ms       float64
}

// sentWords tracks the latest utterance sent on the floor's event channel so no interim goes
// out after its utterance's final or out of order behind a newer utterance.
type sentWords struct {
	mu        sync.Mutex
	utterance int64
	text      string
	final     int64
}

// send emits transcript unless its utterance has already ended or a newer utterance's words
// went out first. A final always goes out and marks its utterance ended.
func (t *Transcriber) send(transcript stt.Transcript) {
	s := &t.sent
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case transcript.Utterance <= s.final:
		return
	case transcript.Final():
		s.final = transcript.Utterance
	case transcript.Utterance < s.utterance:
		return
	}
	// Whoever wrote the words, the floor timed them: it ended the utterance.
	transcript.Floor = true
	if transcript.Utterance >= s.utterance {
		s.utterance, s.text = transcript.Utterance, transcript.Text
	}
	t.emitter.Send(transcript)
}

// ended records that utterance is over with nothing more to send (e.g. settled empty).
func (s *sentWords) ended(utterance int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.final = max(s.final, utterance)
}

// over says utterance's final has gone out, or it ended with nothing heard.
func (s *sentWords) over(utterance int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return utterance <= s.final
}

// wrote says words of utterance have gone out as an interim.
func (s *sentWords) wrote(utterance int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.utterance == utterance && s.text != ""
}

// NewFloor returns an unstarted floor that rules on turns for a participant whose words another
// transcriber writes. It hears their audio and asks chorus-asr about each of their pauses
// (AskOnPauses), and over the agent as well, so that when a turn ends and what is done about
// the floor over the agent come from the audio whatever writes the words. The server writes no
// words: decisions are asked alone, and the words come from the other transcriber via Heard and
// are shown meanwhile as interims, whichever kind they are, so that nothing is read into how
// they hold still. A check that ends an utterance asks that transcriber for its final
// (finalize, where it can be told: stt.Finalizer), and the utterance's words are its finals
// since the last utterance ended, the one it was asked for or heard last included, waited for
// up to finalWait. A run of speech the other transcriber ends on its own is a run, not a turn:
// its words wait for the floor's end.
//
// A pause no check can rule on ends at the other transcriber's own end of a run, once the
// voice has paused, or at endAfter. A server that will never rule (Misconfigured), or that
// answers none of failoverAfter checks in a row over failoverWindow (Unreachable), is down: the
// floor steps aside, says so on its events (stt.Disconnected), and takes no more words (Heard),
// which are then the listener's, as they would be with no floor. It asks the server again
// meanwhile (probe), and once it answers takes the floor back at the caller's next quiet moment
// (retake), saying so (stt.Connected).
//
// The floor rules on when a turn ends, never on whether the words count: every final the
// other transcriber writes reaches the listener. Runs it had settled when it stepped aside,
// or when it took the floor back, go out as a turn of their own (flushWords); what more a
// run says after an utterance ended on its words as they stood is the next utterance's
// (pastWords); and words settled with no voice heard since, a final that came after the
// floor gave up waiting for it or speech too quiet for the gate, are a turn of their own
// once no voice has begun runLead after them (stray).
func NewFloor(client *Client, languages []string, finalize func() (bool, error), logger *slog.Logger) *Transcriber {
	if logger == nil {
		logger = slog.Default()
	}
	return &Transcriber{
		id:            transcribers.Add(1),
		sessionPrefix: rand.Text(),
		client:        client,
		model:         DefaultModel,
		languages:     languages,
		logger:        logger,
		emitter:       stt.NewEmitter(eventBuffer),
		now:           time.Now,
		words:         &spoken{utterance: 1, logger: logger, clock: realClock{}},
		finalize:      finalize,
		asker:         neutralAgent{hearer: NewHearer(client, EndOfTurn{}, logger)},
		stillBound:    stillFor,
		probeFirst:    probeFirst,
		probeCap:      probeCap,
	}
}

// floorMode is the failover and retake state of a floor that rules alone (NewFloor).
type floorMode uint8

const (
	// floorActive means the floor rules on pauses and takes the other transcriber's words.
	floorActive floorMode = iota
	// floorSteppedAsideProbing means the floor stepped aside and is probing until the server
	// answers again.
	floorSteppedAsideProbing
	// floorSteppedAsideReady means a probe succeeded and the floor will retake once the caller
	// is quiet for retakeQuiet, or ask the other transcriber to settle first if a run is open.
	floorSteppedAsideReady
	// floorWaitingWriterClose means the floor asked the other transcriber once to settle its
	// open run and waits for that run to close or speech to resume.
	floorWaitingWriterClose
)

func (t *Transcriber) isSteppedAside() bool {
	t.mu.Lock()
	aside := t.floorMode != floorActive
	t.mu.Unlock()
	return aside
}

// Active reports whether this floor is currently ruling on pauses and taking the other
// transcriber's words (not stepped aside).
func (t *Transcriber) Active() bool {
	return !t.isSteppedAside()
}

// Heard takes a transcript of the participant's audio from the transcriber that writes their
// words, and says whether it took it: once the floor has stepped aside it takes none. What the
// floor makes of the words goes out on Events.
func (t *Transcriber) Heard(transcript stt.Transcript) bool {
	t.mu.Lock()
	if t.floorMode != floorActive {
		// The words are the listener's, but whether the transcriber has a run open is what says
		// the floor can be taken back without cutting into one.
		t.writerOpen = !transcript.Final()
		if !t.writerOpen && t.floorMode == floorWaitingWriterClose {
			t.floorMode = floorSteppedAsideReady
		}
		t.mu.Unlock()
		return false
	}
	interim, show, force := t.words.heard(transcript)
	var deferred *pendingStop
	var deferredText string
	var stopAsker Asker
	var dropDeferred bool
	if ps := t.pendingStop; ps != nil {
		switch {
		case t.asker == nil, t.pause.isEnded(), !ps.fromOver && ps.tried != "" && ps.epoch != t.pause.epoch:
			dropDeferred = t.clearPendingStopLocked()
		default:
			if text := strings.TrimSpace(t.words.soFar().Text); text != "" && text != ps.tried {
				deferred = ps
				deferredText = text
				stopAsker = t.asker
				t.pendingStop = nil
				t.stopInFlight++
			}
		}
	}
	hasDropped := len(t.droppedStops) > 0
	t.mu.Unlock()
	if dropDeferred {
		t.resumePlayoutIfClear()
	}
	if deferred != nil && stopAsker != nil {
		acted := false
		speaking := stopAsker.Speaking()
		if speaking {
			ruled := deferred.ruled
			ruled.Words = deferredText
			ruled.WordsMs = milliseconds(time.Since(deferred.checked.At))
			acted = stopAsker.Overheard(transcript.Participant, ruled)
			deferred.ruled = ruled
		}
		switch {
		case acted:
			t.mu.Lock()
			t.stopInFlight--
			t.clearPendingStopLocked()
			hasDropped = hasDropped || len(t.droppedStops) > 0
			t.mu.Unlock()
			deferred.checked.Acted = true
			stopAsker.Hearer().report(deferred.checked)
		case !speaking:
			t.mu.Lock()
			t.stopInFlight--
			t.mu.Unlock()
			deferred.checked.Acted = false
			stopAsker.Hearer().report(deferred.checked)
			t.resumePlayoutIfClear()
		default:
			// Transfer the stopInFlight hold to retryOrParkStop so there is no gap where
			// stopInFlight == 0 && pendingStop == nil while retrying revised partials.
			t.retryOrParkStop(stopAsker, transcript.Participant, deferred.utterance, deferred.fromOver, deferred.epoch, deferred.checked.At, deferred.ruled, deferred.checked, true)
		}
	}
	if hasDropped {
		t.reportDroppedStops()
	}
	if force {
		t.force()
	}
	if show && t.sent.over(interim.Utterance-1) {
		t.send(interim)
	}
	return true
}

// FailedOver tells a floor that rules alone that the transcriber writing the words has handed
// the session to another, which numbers its runs afresh: the run the last one had open is
// over, its words as they stand. It reports whether the floor is currently active and owning
// the participant's utterance numbering; when false (stepped aside), the listener owns
// utterance numbering directly.
func (t *Transcriber) FailedOver() bool {
	t.mu.Lock()
	active := t.floorMode == floorActive
	if !active {
		t.writerOpen = false
		if t.floorMode == floorWaitingWriterClose {
			t.floorMode = floorSteppedAsideReady
		}
	}
	t.words.failedOver()
	t.mu.Unlock()
	return active
}

// force asks the transcriber writing the words for the final of the run it has open.
func (t *Transcriber) force() {
	if t.finalize == nil {
		return
	}
	asked, err := t.finalize()
	switch {
	case err != nil:
		t.logger.Debug("the transcriber writing the words was not told to settle them", "error", err)
	case !asked:
		t.logger.Debug("the transcriber writing the words can't be told to settle them, its final is waited for")
	}
}

// cutLocked ends the words of the utterance check c ended, for a floor that rules alone, at
// the voice's last frame, stopped: they go out as its final once the transcriber writing them
// has settled them (settle). t.mu is held.
func (t *Transcriber) cutLocked(c pauseCheck, stopped time.Time) {
	said, force := t.words.end(c.utterance, stopped)
	if !t.pause.resumedCut && t.pause.resumedTalked >= resumedCutFrames {
		t.pause.resumedCut = true
		t.words.cutOnResume(c.utterance)
		force = false
	}
	if t.startRunning() {
		goroutine.Go(t.call, func() { t.settle(c, said, force) })
	}
}

// settle keeps the words of the utterance check c ended, once the transcriber writing them
// has settled them, and sends them as its final with the check's ruling (finish).
func (t *Transcriber) settle(c pauseCheck, said <-chan spokenWords, force bool) {
	defer t.running.Done()
	if force {
		t.force()
	}
	var words spokenWords
	select {
	case words = <-said:
	case <-t.ctx.Done():
		return
	}
	text := strings.TrimSpace(words.Text)
	t.mu.Lock()
	if p := &t.pause; p.epoch == c.epoch && p.utterance == c.utterance {
		p.words, p.language, p.speaker = &text, words.Language, words.Speaker
		p.audioMs, p.wordsMs = milliseconds(c.length), milliseconds(time.Since(c.asked))
	}
	t.mu.Unlock()
	t.finish(c.epoch)
}

// wordsEnded says the pause going on is the end of a run the transcriber writing the words
// settled, for a floor whose checks can't rule on it: the voice has paused, and that
// transcriber has written its final since.
func (t *Transcriber) wordsEnded() bool {
	return t.quiet >= writeAfter && t.words.settledSince(t.words.clockNow().Add(-t.quiet))
}

// endOnWords ends the utterance being heard with no check's ruling, and sends its words as its
// final once the transcriber writing them has settled them. It runs on the session's goroutine.
func (t *Transcriber) endOnWords(participant stt.Participant, heard int64) {
	utterance, length, asked := t.utterance+1, time.Duration(heard-t.start)*frame, time.Now()
	said, force := t.words.end(utterance, t.words.clockNow().Add(-t.quiet))
	if !t.startRunning() {
		return
	}
	goroutine.Go(t.call, func() {
		defer t.running.Done()
		if force {
			t.force()
		}
		var words spokenWords
		select {
		case words = <-said:
		case <-t.ctx.Done():
			return
		}
		t.sendWords(participant, utterance, words, length, asked)
	})
}

// sendWords sends words as the final of utterance, with no check's ruling, the other
// transcriber's words timed by the floor: an utterance that ended with none is over with
// nothing sent.
func (t *Transcriber) sendWords(participant stt.Participant, utterance int64, words spokenWords, length time.Duration, asked time.Time) {
	text := strings.TrimSpace(words.Text)
	if text == "" {
		t.sent.ended(utterance)
		return
	}
	provider, model := t.writer()
	t.send(stt.Transcript{
		Participant:      participant,
		Mode:             stt.ModeFinal,
		Utterance:        utterance,
		Text:             text,
		Language:         words.Language,
		Speaker:          words.Speaker,
		Provider:         provider,
		Model:            model,
		ProcessingTimeMs: milliseconds(time.Since(asked)),
		AudioDurationMs:  milliseconds(length),
	})
}

// flushWords sends the runs the other transcriber had settled of the utterance being heard,
// if any, as a final of their own with no check's ruling, for a floor handing the
// participant's turns over (aside) or taking them back (retake): no check will rule on them
// now, and no pause of the voice end an utterance on them, so they would otherwise be the
// floor's alone, which is nobody's. It says whether it sent any, and begins the next
// utterance when it did. It runs on the session's goroutine.
func (t *Transcriber) flushWords(participant stt.Participant, heard int64, why string) bool {
	utterance, words, ok := t.words.take()
	if !ok {
		return false
	}
	floorWords.WithLabelValues("handover").Inc()
	t.logger.Info("the chorus-asr floor sends the words the transcriber had settled of the caller's utterance as a turn of their own, as no check will rule on them",
		"participant", participant.ID, "utterance", utterance, "why", why, "words", len(strings.Fields(words.Text)))
	t.sendWords(participant, utterance, words, time.Duration(heard-t.start)*frame, time.Now())
	if utterance > t.utterance {
		t.utterance = utterance - 1
	}
	t.nextUtterance(heard)
	return true
}

// Flush sends any words the other transcriber had written of the utterance being heard —
// settled runs and any open partial alike — as a final of their own, before the floor is
// closed because the other transcriber's session ended mid-call. Safe to call from the
// listener's goroutine right before Close.
func (t *Transcriber) Flush(participant stt.Participant) bool {
	if t.closed.Load() {
		return false
	}
	t.mu.Lock()
	if t.floorMode != floorActive {
		t.mu.Unlock()
		return false
	}
	utterance, words, resolvedCut, ok := t.words.flush()
	if ok {
		// Prevent a pending finish(epoch) waiter from resurrecting over.words as a duplicate
		// final when flush resolved its cut (or flushed the same utterance the pause ended on).
		if t.pause.state == pauseEndedAwaitingWords && (resolvedCut || (t.pause.ended != nil && t.pause.ended.Utterance == utterance)) {
			t.pause.state = pauseDone
		}
		if t.over.utterance == utterance {
			t.over.words = ""
		}
	}
	t.mu.Unlock()
	if !ok {
		return false
	}
	floorWords.WithLabelValues("handover").Inc()
	t.logger.Info("the chorus-asr floor flushed buffered words before closing",
		"participant", participant.ID, "utterance", utterance, "words", len(strings.Fields(words.Text)))
	t.sendWords(participant, utterance, words, 0, time.Now())
	return true
}

// writer is the transcriber that wrote the last words.
func (t *Transcriber) writer() (provider, model string) {
	return t.words.writer()
}

// checked counts a check of a floor, asked of participant within deadline, which err says the
// server did not rule on, and has the floor step aside once the server is down: it will never
// rule (Misconfigured), or it answered none of failoverAfter checks in a row, the last at least
// failoverWindow after the first. A check answered starts the count again. One that ran out of
// a deadline shorter than a check at a pause has, a check over the agent's (harness.HearDeadline),
// counts neither way: it says the server took longer than that to answer, not that it is down.
// Nor does one held back while the server asked for time (ErrBackingOff), which was never
// asked, or one a replica answered without knowing the agent though it was told again
// (ErrAgentUnknown): the server is up, but did not rule, so the checks it did not answer before
// it are still in a row with those after it.
func (t *Transcriber) checked(err error, deadline time.Duration, participant stt.Participant) {
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrBackingOff) || errors.Is(err, ErrAgentUnknown) {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) && deadline < pauseDeadline() {
		return
	}
	t.mu.Lock()
	if t.floorMode != floorActive {
		t.mu.Unlock()
		return
	}
	switch {
	case err == nil, !Misconfigured(err) && !Unreachable(err):
		t.unruled = 0
		t.mu.Unlock()
		return
	case Unreachable(err):
		if t.unruled++; t.unruled == 1 {
			t.unruledSince = t.now()
		}
		if t.unruled < failoverAfter || t.now().Sub(t.unruledSince) < failoverWindow {
			t.mu.Unlock()
			return
		}
		err = fmt.Errorf("audiofloor: the server ruled on none of %d checks in %s, the last: %w",
			t.unruled, t.now().Sub(t.unruledSince).Round(time.Second), err)
	}
	t.floorMode = floorSteppedAsideProbing
	t.asideSince = time.Now()
	t.writerOpen = t.words.openRun()
	cancelPre, preParticipant, preAsker := t.pause.preSpeculated, t.pause.participant, t.asker
	t.pause.preSpeculated = false
	// Cancel any pending cut so giveUp cannot emit a duplicate final after Heard hands
	// transcripts directly back to the listener. When the cut had not yet delivered, abort
	// the pause epoch so settle/finish cannot mark the utterance ended before aside flushes
	// settled runs; when the cut already delivered, let finish transition to pauseDone so
	// aside consumes it via endedOnCheck.
	cancelledCut := t.words.cancelCut()
	if t.pause.state != pauseDone && (t.pause.state != pauseEndedAwaitingWords || cancelledCut) {
		t.pause = pause{epoch: t.pause.epoch + 1}
	}
	// Take any already-settled runs synchronously before emitting Disconnected so they go out
	// in chronological order ahead of subsequent transcripts routed directly to the listener
	// (and are not trapped indefinitely if inbound audio pauses under DTX). Skip while an
	// already-delivered previous utterance is still finishing (pauseEndedAwaitingWords) so its
	// final is not overtaken and dropped as late.
	var flushedUtterance int64
	var flushedWords spokenWords
	var hasFlushed bool
	if t.pause.state != pauseEndedAwaitingWords {
		flushedUtterance, flushedWords, hasFlushed = t.words.take()
	}
	t.over = overChecks{}
	t.still = stillWords{}
	t.clearPendingStopLocked()
	t.mu.Unlock()
	t.resumePlayout()
	if cancelPre {
		t.cancelPreSpeculate(preAsker, preParticipant)
	}
	t.reportDroppedStops()
	if hasFlushed {
		floorWords.WithLabelValues("handover").Inc()
		t.logger.Info("the chorus-asr floor sends the words the transcriber had settled of the caller's utterance as a turn of their own, as no check will rule on them",
			"participant", participant.ID, "utterance", flushedUtterance, "why", "aside", "words", len(strings.Fields(flushedWords.Text)))
		t.sendWords(participant, flushedUtterance, flushedWords, 0, time.Now())
	}
	floorHandovers.WithLabelValues("transcriber").Inc()
	t.logger.Warn("the chorus-asr server can't rule on this participant's floor, so the transcriber writing the words ends their turns until it answers again",
		"error", err)
	t.emitter.Send(stt.Disconnected{Provider: ProviderName, Model: t.model, Reason: stack.Wrap(err).Error(), At: time.Now()})
	if t.startRunning() {
		goroutine.Go(t.call, func() { t.probe(participant) })
	}
}

// pauseDeadline is how long a check at a pause has for its ruling (harness.HearDeadline): a
// check given less, over the agent, that runs out of it is no sign of a server that is down.
func pauseDeadline() time.Duration { return harness.HearDeadline(harness.FlowTurn{}) }

// probe asks the server, once a wait from probeFirst doubling to probeCap has passed, whether it
// rules again, until it answers one within a pause's deadline (answered) or the session closes.
// It asks what a check asks, the policy and a decision about the participant's last second, so
// that an answer says the checks will be answered, not only that the server is up.
func (t *Transcriber) probe(participant stt.Participant) {
	defer t.running.Done()
	for {
		t.mu.Lock()
		if t.probeWait == 0 {
			t.probeWait = t.probeFirst
		} else {
			t.probeWait = min(2*t.probeWait, t.probeCap)
		}
		wait := t.probeWait
		t.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-t.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		err := t.probeOnce(participant)
		if err == nil {
			t.mu.Lock()
			if t.floorMode == floorSteppedAsideProbing {
				t.floorMode = floorSteppedAsideReady
			}
			t.mu.Unlock()
			return
		}
		if t.ctx.Err() != nil {
			return
		}
		t.logger.Debug("the chorus-asr server still does not rule on the floor", "waited_ms", wait.Milliseconds(), "error", err)
	}
}

// probeOnce is one probe: what a check at a pause asks, the policy and a decision about the
// participant's last second, within a pause's deadline.
func (t *Transcriber) probeOnce(participant stt.Participant) error {
	ctx, cancel := context.WithTimeout(t.ctx, pauseDeadline())
	defer cancel()
	if _, err := t.client.Policy(ctx); err != nil {
		return err
	}
	t.mu.Lock()
	asker := t.asker
	t.mu.Unlock()
	turn := harness.FlowTurn{}
	if asker != nil {
		turn = asker.Moment(participant)
	}
	turn.ParticipantID, turn.Audio, turn.Paused, turn.Unfinished = participant.ID, t.heard.Last(time.Second), writeAfter, false
	_, err := t.client.Decide(ctx, Agent{Instructions: turn.Instructions, Tools: turn.Tools, Languages: t.languages}, turnOf(turn), turn.Audio)
	return err
}

// aside hears pcm for a floor that stepped aside: it asks about nothing, but keeps the audio and
// the speech detector going, and takes the floor back (retake) once the server answered a probe
// and the caller has been quiet for retakeQuiet with nothing open at the other transcriber,
// which is asked to settle what it has open once. The runs that transcriber had settled when
// the floor stepped aside, or wrote to it just as it did, go out first, as a turn of their
// own (flushWords): the words it writes after are the listener's (Heard). It runs on the
// session's goroutine.
func (t *Transcriber) aside(pcm stt.PcmData, participant stt.Participant) error {
	if at, _, _, _, ok := t.endedOnCheck(); ok {
		t.utterance++
		t.start, t.ended = at, at
		t.voiced, t.quiet, t.talked = false, 0, 0
	}
	t.flushWords(participant, t.heard.Frames(), "aside")
	spoke := false
	for samples := pcm.Samples; len(samples) > 0; {
		var speech, ready bool
		var err error
		samples, speech, ready, err = t.readFrame(samples)
		if err != nil {
			return err
		}
		if !ready {
			break
		}
		if speech {
			t.asideQuiet = 0
			spoke = true
		} else {
			t.asideQuiet += frame
		}
	}
	var shouldForce, shouldRetake bool
	t.mu.Lock()
	if spoke && t.floorMode == floorWaitingWriterClose {
		t.floorMode = floorSteppedAsideReady
		t.writerWaitSince = time.Time{}
	}
	if t.floorMode == floorWaitingWriterClose && !t.writerWaitSince.IsZero() && t.now().Sub(t.writerWaitSince) >= finalWait {
		// External STT did not emit a final within finalWait (e.g. retracted empty noise final):
		// stop waiting so retake cannot wedge indefinitely.
		t.writerOpen = false
		t.writerWaitSince = time.Time{}
		t.floorMode = floorSteppedAsideReady
	}
	if t.asideQuiet >= retakeQuiet && t.floorMode == floorSteppedAsideReady {
		if t.writerOpen {
			t.floorMode = floorWaitingWriterClose
			t.writerWaitSince = t.now()
			shouldForce = true
		} else {
			shouldRetake = true
		}
	}
	t.mu.Unlock()
	if shouldForce {
		t.force()
		return nil
	}
	if shouldRetake {
		t.retake(participant)
	}
	return nil
}

// retake gives the floor back to chorus-asr once its server rules again, at a quiet moment: the
// utterance it left open is over, its words the listener's, and the next begins with no audio
// and no words of its own yet, as a session's first does. Runs the other transcriber settled
// that are still the floor's, written to it as it stepped aside, go out first, as a turn of
// their own (flushWords), rather than with the utterance left open. It runs on the session's
// goroutine.
func (t *Transcriber) retake(participant stt.Participant) {
	heard := t.heard.Frames()
	t.flushWords(participant, heard, "retake")
	t.sent.ended(t.utterance + 1)
	t.utterance = max(t.utterance+1, t.words.currentUtterance()-1)
	t.start, t.ended, t.voiced, t.quiet, t.talked, t.toldAt = heard, heard, false, 0, 0, 0
	t.asideQuiet = 0
	t.mu.Lock()
	t.newUtteranceLocked()
	t.unruled = 0
	out := time.Since(t.asideSince)
	t.words.restart(t.utterance + 1)
	t.writerOpen = false
	t.writerWaitSince = time.Time{}
	t.floorMode = floorActive
	t.mu.Unlock()
	t.reportDroppedStops()
	floorHandovers.WithLabelValues("chorus-asr").Inc()
	t.logger.Info("the chorus-asr server rules on this participant's floor again, so it ends their turns again",
		"participant", participant.ID, "out_ms", out.Milliseconds())
	t.emitter.Send(stt.Connected{Provider: ProviderName, Model: t.model, At: time.Now()})
}

func milliseconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// spoken is what another transcriber has written of a participant's utterance being heard,
// for a floor that rules alone: its finals since the floor's last cut, each the words of a run
// of speech it settled, and its revision of the run it has not. It is written on the
// listener's goroutine (Heard) and read on the session's and the checks'.
type spoken struct {
	logger *slog.Logger

	mu    sync.Mutex
	clock cutClock
	// utterance is the floor's utterance the words are of, numbered as its finals are, and
	// began when its first words came.
	utterance int64
	began     time.Time
	settled   []settledRun
	// open is the revision of the run not settled, numbered run (stt.Transcript.Utterance),
	// rawOpen is its full pre-pastWords text for ModeReplacement (so consecutive giveUps
	// after a mid-word prefix split do not double-count words in spentText), and finalAt when
	// the last final came.
	open    string
	rawOpen string
	run     int64
	finalAt time.Time
	// language and speaker are the last language and diarized speaker reported by the
	// underlying transcriber, and provider and model identify that transcriber.
	language        string
	speaker         string
	provider, model string
	// cut is the utterance the floor ended, waiting for its words, if one is.
	cut *cut
	// spent is a run whose final the wait gave up on, and spentText the words of it the
	// utterance ended on: what more the transcriber writes of the run past them is the next
	// utterance's (pastWords), and the words again are nothing new. deliveredRun remembers a
	// run already delivered when a newer run preempted its cut, so a late ModeFinal for that
	// older run does not duplicate it into the next utterance.
	spent        int64
	spentText    string
	deliveredRun int64
}

// settledRun is the words of a run the transcriber settled, and the run's number, none when
// zero.
type settledRun struct {
	run  int64
	text string
}

// cut is an utterance the floor ended, waiting for its words: the final of run, the run the
// transcriber had open when it ended (none: the first it writes after), or of any run it ends
// before it.
type cut struct {
	utterance int64
	run       int64
	at        time.Time
	forced    bool
	said      chan spokenWords
	// timer gives up on the words at until: finalWait after the cut, or after the run it
	// waits for began, and runLead after the voice stopped for one with nothing open.
	timer cutTimer
	until time.Time
}

func (w *spoken) clockLocked() cutClock {
	if w.clock != nil {
		return w.clock
	}
	return realClock{}
}

func (w *spoken) clockNow() time.Time {
	w.mu.Lock()
	clock := w.clockLocked()
	w.mu.Unlock()
	return clock.Now()
}

func (w *spoken) setClock(clock cutClock) {
	w.mu.Lock()
	w.clock = clock
	w.mu.Unlock()
}

// heard keeps transcript, and says what to show of the utterance's words meanwhile, and
// whether the transcriber is to be asked for its final: an utterance the floor ended with
// nothing written of it, whose run has now begun.
func (w *spoken) heard(transcript stt.Transcript) (interim stt.Transcript, show, force bool) {
	text := strings.TrimSpace(transcript.Text)
	rawText := text
	run := transcript.Utterance
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.deliveredRun != 0 && run != 0 {
		if run == w.deliveredRun {
			if transcript.Final() {
				w.deliveredRun = 0
			}
			return stt.Transcript{}, false, false
		}
		if transcript.Final() {
			// A newer run has finalized, so any late final of the older preempted run is
			// past (or was retracted); clear deliveredRun so reused run IDs are not dropped.
			w.deliveredRun = 0
		}
	}
	if w.spent != 0 {
		if run != w.spent {
			w.spent, w.spentText = 0, ""
		} else if transcript.Mode != stt.ModeDelta {
			// The run restated, the words the utterance ended on and whatever came after
			// them: those are the next utterance's, said after the cut, and the rest is
			// nothing new. A delta is the words after them already.
			text = pastWords(text, w.spentText)
			if text == "" {
				w.logger.Debug("words of a run the floor ended an utterance in, after it gave up waiting for its final, say nothing more than it ended on",
					"provider", transcript.Provider, "run", run, "mode", transcript.Mode, "text", transcript.Text)
				if w.run == run {
					w.open, w.rawOpen, w.run = "", "", 0
				}
				if !transcript.Final() {
					return stt.Transcript{}, false, false
				}
				w.finalAt = w.clockLocked().Now()
				if c := w.cut; c != nil && c.run == run {
					w.deliverLocked(c, "final")
				}
				return stt.Transcript{}, false, false
			}
			w.logger.Debug("words of a run the floor ended an utterance in came after it gave up waiting for its final: the ones past those it ended on are the next utterance's",
				"provider", transcript.Provider, "run", run, "mode", transcript.Mode, "ended_on", w.spentText, "kept", text)
		}
	}
	alreadySettled := w.hasSettledLocked(run)
	if c := w.cut; c != nil && c.run != 0 && run != 0 && run != c.run && !alreadySettled {
		// Another run began before the one the cut was in settled: that one is over, its
		// words as they stand, and these are the next utterance's. Remember c.run so a late
		// ModeFinal for the older run cannot duplicate it into the next utterance.
		w.deliveredRun = c.run
		w.deliverLocked(c, "run")
	}
	if c := w.cut; c != nil && c.run == 0 && run != 0 && !(transcript.Final() && alreadySettled) {
		c.run = run
		force = !transcript.Final() && !c.forced
		c.forced = c.forced || force
		// A run begun while the cut waited out runLead has its final waited for as one open at
		// the cut is.
		if until := w.clockLocked().Now().Add(finalWait); until.After(c.until) {
			c.until = until
			if c.timer != nil {
				c.timer.Reset(finalWait)
			}
		}
	}
	w.provider, w.model = transcript.Provider, transcript.Model
	if transcript.Language != "" {
		w.language = transcript.Language
	}
	if transcript.Speaker != "" {
		w.speaker = transcript.Speaker
	}
	if w.began.IsZero() && text != "" {
		w.began = w.clockLocked().Now()
	}
	if last := len(w.settled) - 1; last >= 0 && run != 0 && w.settled[last].run == run && w.open == "" && text != "" {
		// The run its last final settled carries on, restated whole, as a transcriber that took
		// the end of a run back does, or its final came again: these are its words now.
		w.settled = w.settled[:last]
	}
	switch transcript.Mode {
	case stt.ModeFinal:
		if text != "" {
			if idx := w.settledIndexLocked(run); idx >= 0 {
				w.settled[idx].text = text
			} else {
				w.settled = append(w.settled, settledRun{run: run, text: text})
			}
		}
		if w.run == 0 || run == 0 || w.run == run {
			w.open, w.rawOpen, w.run = "", "", 0
		}
		w.finalAt = w.clockLocked().Now()
	case stt.ModeDelta:
		w.open, w.rawOpen, w.run = w.open+transcript.Text, "", run
	default:
		if w.open != "" && w.run != 0 && run != 0 && run != w.run {
			// A run that ended without a final: its words as they stood.
			w.settled = append(w.settled, settledRun{run: w.run, text: strings.TrimSpace(w.open)})
		}
		w.open, w.rawOpen, w.run = text, rawText, run
	}
	if c := w.cut; c != nil && transcript.Final() && !alreadySettled && (c.run == 0 || run == 0 || run == c.run) {
		w.deliverLocked(c, "final")
		return stt.Transcript{}, false, force
	}
	said := w.textLocked()
	if said == "" {
		return stt.Transcript{}, false, force
	}
	return stt.Transcript{
		Participant:     transcript.Participant,
		Mode:            stt.ModeReplacement,
		Interim:         true,
		Utterance:       w.utterance,
		Text:            said,
		Language:        w.language,
		Speaker:         w.speaker,
		Provider:        w.provider,
		Model:           w.model,
		AudioDurationMs: milliseconds(w.clockLocked().Now().Sub(w.began)),
	}, true, force
}

// end ends the words of utterance, which the floor ended at a pause the voice stopped for at
// stopped: at once if the transcriber has written its final since and has nothing open, and
// otherwise once it writes the final of the run it has open, or of the first it writes, up to
// finalWait, or, with nothing open and words settled, up to runLead after stopped. It says
// whether the transcriber is to be asked for that final: it has a run open.
func (w *spoken) end(utterance int64, stopped time.Time) (<-chan spokenWords, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c := w.cut; c != nil {
		// The floor ended the utterance before at endAfter, with no check's ruling, and this
		// one before that one's words came: the words are this one's, which goes on from it.
		if c.timer != nil {
			c.timer.Stop()
		}
		w.cut = nil
		c.said <- spokenWords{}
	}
	clock := w.clockLocked()
	now := clock.Now()
	c := &cut{utterance: utterance, at: now, said: make(chan spokenWords, 1)}
	if strings.TrimSpace(w.open) == "" && len(w.settled) > 0 && w.finalAt.After(stopped) {
		w.deliverLocked(c, "settled")
		return c.said, false
	}
	wait := finalWait
	switch {
	case strings.TrimSpace(w.open) != "":
		c.run, c.forced = w.run, true
	default:
		if wait = stopped.Add(runLead).Sub(now); wait <= 0 {
			settled := "none"
			if len(w.settled) > 0 {
				settled = "settled"
			}
			w.deliverLocked(c, settled)
			return c.said, false
		}
	}
	w.cut, c.until = c, now.Add(wait)
	c.timer = clock.AfterFunc(wait, func() { w.giveUp(c) })
	return c.said, c.forced
}

// retryOrParkStop keeps an over-agent stop ruling (from either check or checkOver) retryable
// on subsequent Heard updates when Overheard rejected an early streaming STT partial (e.g.
// "Start." before "Stop." or a short echo prefix). If STT already revised its words while
// Overheard ran, it retries immediately before parking in t.pendingStop. When holdingFlight
// is true, the caller already incremented t.stopInFlight and hands off that hold.
func (t *Transcriber) retryOrParkStop(asker Asker, participant stt.Participant, utterance int64, fromOver bool, epoch int64, asked time.Time, stopping Ruled, reported Checked, holdingFlight bool) {
	if !holdingFlight {
		t.mu.Lock()
		t.stopInFlight++
		t.mu.Unlock()
	}
	resume := false
	defer func() {
		t.mu.Lock()
		t.stopInFlight--
		t.mu.Unlock()
		if resume {
			t.resumePlayoutIfClear()
		}
	}()
	tried := stopping.Words
	for {
		if !asker.Speaking() {
			reported.Acted = false
			asker.Hearer().report(reported)
			resume = true
			return
		}
		t.mu.Lock()
		p := &t.pause
		valid := t.floorMode == floorActive && !p.isEnded() &&
			((!fromOver && p.epoch == epoch && p.state == pauseStandingOverAgent) ||
				(fromOver && t.over.utterance == utterance))
		if !valid {
			t.mu.Unlock()
			reported.Acted = false
			asker.Hearer().report(reported)
			resume = true
			return
		}
		latest := strings.TrimSpace(t.words.soFar().Text)
		if latest == "" || latest == tried {
			// Do not overwrite a newer pause-epoch stop with an older one.
			canPark := t.pendingStop == nil ||
				(fromOver && t.pendingStop.fromOver) ||
				(!fromOver && (t.pendingStop.fromOver || epoch >= t.pendingStop.epoch))
			if canPark {
				t.setPendingStopLocked(pendingStop{
					utterance: utterance,
					fromOver:  fromOver,
					epoch:     epoch,
					ruled:     stopping,
					checked:   reported,
					tried:     tried,
				})
			} else {
				t.droppedStops = append(t.droppedStops, reported)
				resume = true
			}
			hasDropped := len(t.droppedStops) > 0
			t.mu.Unlock()
			if hasDropped {
				t.reportDroppedStops()
			}
			return
		}
		t.mu.Unlock()
		tried = latest
		stopping.Words = latest
		stopping.WordsMs = milliseconds(time.Since(asked))
		if asker.Overheard(participant, stopping) {
			t.clearPendingStopAfterAct()
			reported.Acted = true
			asker.Hearer().report(reported)
			return
		}
	}
}

// giveUp ends the words of an utterance whose final did not come within finalWait, on the
// words as they stand, or whose words were settled and no run began within runLead of the
// voice stopping.
func (w *spoken) giveUp(c *cut) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut != c || w.clockLocked().Now().Before(c.until) {
		return
	}
	w.settleOpenLocked(c)
}

// cutOnResume settles the pending cut for utterance immediately once the caller has resumed
// speaking for the next utterance, preventing streaming STT words of the new utterance from
// accumulating into the ended turn before finalWait expires.
func (w *spoken) cutOnResume(utterance int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut == nil || w.cut.utterance != utterance {
		return
	}
	w.settleOpenLocked(w.cut)
}

// settleUnboundCutBefore settles a pending cut belonging to an earlier utterance that has not
// bound to any STT run yet (c.run == 0), so new speech for nextUtterance cannot have its
// fresh STT run hijacked into the already-ended utterance.
func (w *spoken) settleUnboundCutBefore(nextUtterance int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut == nil || w.cut.run != 0 || w.cut.utterance >= nextUtterance {
		return
	}
	w.settleOpenLocked(w.cut)
}

func (w *spoken) settleOpenLocked(c *cut) {
	settled := "none"
	switch {
	case strings.TrimSpace(w.open) != "":
		open := strings.TrimSpace(w.open)
		if w.rawOpen != "" {
			w.spent, w.spentText = w.run, strings.TrimSpace(w.rawOpen)
		} else if w.spent != 0 && w.spent == w.run {
			w.spentText = strings.TrimSpace(w.spentText + " " + open)
		} else {
			w.spent, w.spentText = w.run, open
		}
		settled = "partial"
	case len(w.settled) > 0:
		settled = "settled"
	}
	w.deliverLocked(c, settled)
}

func (w *spoken) settledIndexLocked(run int64) int {
	if run == 0 {
		return -1
	}
	for i := len(w.settled) - 1; i >= 0; i-- {
		if w.settled[i].run == run {
			return i
		}
	}
	return -1
}

func (w *spoken) hasSettledLocked(run int64) bool {
	return w.settledIndexLocked(run) >= 0
}

func (w *spoken) cancelCut() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c := w.cut; c != nil {
		if c.timer != nil {
			c.timer.Stop()
		}
		w.cut = nil
		c.said <- spokenWords{}
		return true
	}
	return false
}

// pastWords returns the words of text that follow said: when a streaming run restates itself
// after an utterance ended on said, it anchors on the tail of said (handling ASR contractions
// and expansions like "I wanna check" -> "I want to check." or "I will go" -> "I'll go home")
// and falls back to word-count slicing plus mid-word prefix completion ("hel" -> "hello").
func pastWords(text, said string) string {
	fields, ended := strings.Fields(text), strings.Fields(said)
	if len(ended) == 0 {
		return strings.Join(fields, " ")
	}
	if len(fields) == 0 {
		return ""
	}
	if last := bareWord(ended[len(ended)-1]); last != "" {
		anchor := -1
		bestDist := len(fields) + len(ended) + 1
		prev := ""
		if len(ended) >= 2 {
			prev = bareWord(ended[len(ended)-2])
		}
		maxShift := max(2, len(ended)/2)
		for i, f := range fields {
			if bareWord(f) != last {
				continue
			}
			dist := i - (len(ended) - 1)
			if dist < 0 {
				dist = -dist
			}
			if dist > maxShift {
				continue
			}
			if dist > 0 {
				prevMatches := prev != "" && i > 0 && bareWord(fields[i-1]) == prev
				if !prevMatches && !sharesPrefixContext(ended, fields, i) {
					continue
				}
			}
			if dist < bestDist {
				bestDist = dist
				anchor = i
			}
		}
		if anchor >= 0 {
			if anchor+1 >= len(fields) {
				return ""
			}
			return strings.Join(fields[anchor+1:], " ")
		}
	}
	if len(fields) >= len(ended) {
		from := len(ended)
		last, next := bareWord(ended[from-1]), bareWord(fields[from-1])
		if last != "" && last != next && strings.HasPrefix(next, last) {
			return strings.Join(fields[from-1:], " ")
		}
		if len(fields) > len(ended) {
			return strings.Join(fields[from:], " ")
		}
	}
	return ""
}

// sharesPrefixContext reports whether fields[:anchor] shares a leading or prior word/prefix
// with ended[:len(ended)-1], preventing a shifted tail anchor from jumping onto an unrelated
// repeated word later in the sentence.
func sharesPrefixContext(ended, fields []string, anchor int) bool {
	if anchor == 0 || len(ended) < 2 {
		return false
	}
	if firstE, firstF := bareWord(ended[0]), bareWord(fields[0]); firstE != "" && firstF != "" {
		if firstE == firstF || strings.HasPrefix(firstF, firstE) || strings.HasPrefix(firstE, firstF) {
			return true
		}
	}
	for _, ef := range ended[:len(ended)-1] {
		be := bareWord(ef)
		if be == "" {
			continue
		}
		for _, ff := range fields[:anchor] {
			if bareWord(ff) == be {
				return true
			}
		}
	}
	return false
}

// bareWord is word in lower case, its punctuation gone.
func bareWord(word string) string {
	return strings.ToLower(strings.TrimFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }))
}

// take is the runs settled of the utterance being heard, taken out of it under its own
// utterance number, for a floor handing its turns over or taking them back: the run still
// open, if one is, stays, as the transcriber will write its final again, to the listener.
// Nothing is taken while an utterance the floor ended waits for its words: they are its.
func (w *spoken) take() (int64, spokenWords, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut != nil || len(w.settled) == 0 {
		return 0, spokenWords{}, false
	}
	utterance := w.utterance
	texts := make([]string, 0, len(w.settled))
	for _, settled := range w.settled {
		texts = append(texts, settled.text)
	}
	w.settled, w.utterance = nil, utterance+1
	if strings.TrimSpace(w.open) == "" {
		w.began = time.Time{}
	}
	return utterance, spokenWords{Text: strings.TrimSpace(strings.Join(texts, " ")), Language: w.language, Speaker: w.speaker}, true
}

func (w *spoken) currentUtterance() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.utterance
}

// flush takes every word gathered of the utterance being heard — settled runs and any open
// revision alike — for a transcriber session ending before the floor ended the utterance.
// An in-flight cut waiting for its final is resolved with empty words so its waiter sends
// nothing, and its utterance number and words are returned for synchronous delivery.
func (w *spoken) flush() (utterance int64, words spokenWords, resolvedCut, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	utterance = w.utterance
	if c := w.cut; c != nil {
		if c.timer != nil {
			c.timer.Stop()
		}
		utterance = c.utterance
		w.cut = nil
		resolvedCut = true
		c.said <- spokenWords{}
	}
	text := w.textLocked()
	if text == "" {
		return 0, spokenWords{}, resolvedCut, false
	}
	words = spokenWords{Text: text, Language: w.language, Speaker: w.speaker}
	w.settled, w.open, w.rawOpen, w.run, w.began = nil, "", "", 0, time.Time{}
	w.utterance = utterance + 1
	return utterance, words, resolvedCut, true
}

// stray says the transcriber has settled words of the utterance being heard, has nothing
// open and wrote its last final at least after ago, while no utterance the floor ended waits
// for words: words written with no voice heard (step), of a run that came in after the floor
// gave up waiting for it, or too quiet for the speech gate, which no pause of the voice will
// end an utterance on.
func (w *spoken) stray(after time.Duration) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cut == nil && strings.TrimSpace(w.open) == "" && len(w.settled) > 0 && w.clockLocked().Now().Sub(w.finalAt) >= after
}

// deliverLocked hands c its words, the words gathered so far, and begins the next utterance's.
// w.mu is held.
func (w *spoken) deliverLocked(c *cut, settled string) {
	said := spokenWords{Text: w.textLocked(), Language: w.language, Speaker: w.speaker, Ms: milliseconds(w.clockLocked().Now().Sub(c.at))}
	if said.Text == "" && settled != "settled" {
		settled = "none"
	}
	floorWords.WithLabelValues(settled).Inc()
	w.logger.Debug("the floor's utterance has the words of the transcriber that writes them",
		"utterance", c.utterance, "provider", w.provider, "model", w.model, "settled", settled, "asked_final", c.forced,
		"waited_ms", int64(said.Ms))
	if c.timer != nil {
		c.timer.Stop()
	}
	w.settled, w.open, w.rawOpen, w.run, w.began = nil, "", "", 0, time.Time{}
	w.cut, w.utterance = nil, c.utterance+1
	c.said <- said
}

// textLocked is the words gathered so far. w.mu is held.
func (w *spoken) textLocked() string {
	texts := make([]string, 0, len(w.settled)+1)
	for _, settled := range w.settled {
		texts = append(texts, settled.text)
	}
	return strings.TrimSpace(strings.Join(append(texts, w.open), " "))
}

// soFar is the words of the utterance being heard as they stand.
func (w *spoken) soFar() spokenWords {
	w.mu.Lock()
	defer w.mu.Unlock()
	return spokenWords{Text: w.textLocked(), Language: w.language, Speaker: w.speaker}
}

// of is the words so far of utterance, and whether they are its: none are while an utterance
// the floor ended waits for its words.
func (w *spoken) of(utterance int64) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut != nil || w.utterance != utterance {
		return "", false
	}
	return w.textLocked(), true
}

// settledSince says the transcriber has written its final since at, and has nothing open.
func (w *spoken) settledSince(at time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.open) == "" && len(w.settled) > 0 && w.finalAt.After(at)
}

// writer is the transcriber that wrote the last words, the server until one has.
func (w *spoken) writer() (provider, model string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.provider == "" {
		return ProviderName, DefaultModel
	}
	return w.provider, w.model
}

// failedOver ends the run the transcriber that handed the session over had open, its words as
// they stand: the next numbers its runs afresh.
// openRun says the transcriber has a run open: words it has not settled.
func (w *spoken) openRun() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.open) != ""
}

// restart begins utterance afresh, for a floor that takes the floor back: what was gathered
// while it stood aside was the listener's, and an utterance still waiting for its words has
// them as they stand.
func (w *spoken) restart(utterance int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c := w.cut; c != nil {
		w.deliverLocked(c, "none")
	}
	w.settled, w.open, w.rawOpen, w.run, w.spent, w.spentText, w.deliveredRun, w.speaker, w.began = nil, "", "", 0, 0, "", 0, "", time.Time{}
	w.cut, w.utterance = nil, utterance
}

func (w *spoken) failedOver() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if open := strings.TrimSpace(w.open); open != "" {
		w.settled = append(w.settled, settledRun{text: open})
	}
	w.open, w.rawOpen, w.run, w.spent, w.spentText, w.deliveredRun = "", "", 0, 0, "", 0
	if c := w.cut; c != nil && c.run != 0 {
		w.deliverLocked(c, "run")
	}
}
