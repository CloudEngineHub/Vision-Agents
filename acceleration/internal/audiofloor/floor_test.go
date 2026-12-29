package audiofloor

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/parallel"
)

// FloorSuite is a floor that rules alone (NewFloor): the server is asked about each pause and
// about the caller talking over the agent, and another transcriber writes the words, handed
// over as it writes them.
type FloorSuite struct {
	transcribing
	agent *asking

	mu sync.Mutex
	// settles says the other transcriber can be asked for its final, and asked counts the
	// times it was.
	settles bool
	asked   int
}

func TestFloorSuite(t *testing.T) {
	parallel.RunParallelSuite(t, 4, func(int) *FloorSuite { return new(FloorSuite) })
}

func (s *FloorSuite) SequentialTests() map[string]bool {
	return map[string]bool{
		"TestAFloorCountsNoCheckHeldBackWhileTheServerAsksForTime":         true,
		"TestAFloorThatStepsAsideMidUtteranceSendsTheRunsItHadSettled":     true,
		"TestANoisyTailEndsTheTurnOnTheOtherTranscribersWordsHoldingStill": true,
	}
}

func (s *FloorSuite) SetupTest() {
	s.settles, s.asked = true, 0
	s.finalize = func() (bool, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.settles {
			s.asked++
		}
		return s.settles, nil
	}
	s.transcribing.SetupTest()
	s.agent = &asking{hearer: NewHearer(s.client, EndOfTurn{}, slog.New(slog.DiscardHandler))}
	s.transcriber.AskOnPauses(s.agent)
	s.ending(0.999)
}

// ending has the server answer p_eot, with the floor free, and a ruling to respond.
func (s *FloorSuite) ending(pEOT float64) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.server.decision = fmt.Sprintf(`{"answer":"respond","answer_probability":0.99,"p_eot":%v,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"continue"}}`, pEOT)
}

// askedForFinals is how many times the other transcriber was asked for its final.
func (s *FloorSuite) askedForFinals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

// counts are the server's decisions, those that wrote words too, and its transcripts.
func (s *FloorSuite) counts() (decisions, withWords, transcripts int) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	return len(s.server.turns), s.server.withWords, len(s.server.audio) - len(s.server.turns)
}

// final is the next final, past the words shown meanwhile.
func (s *FloorSuite) final() stt.Transcript {
	s.T().Helper()
	for {
		if said := next[stt.Transcript](&s.transcribing); said.Mode == stt.ModeFinal {
			return said
		}
	}
}

// noFinal is none for a while: the words shown may come, a final not.
func (s *FloorSuite) noFinal() {
	s.T().Helper()
	for {
		select {
		case event := <-s.transcriber.Events():
			said, ok := event.(stt.Transcript)
			s.Require().False(ok && !said.Interim, "a final: %+v", event)
		case <-time.After(150 * time.Millisecond):
			return
		}
	}
}

func (s *FloorSuite) TestFloorChecksOfOneUtteranceShareSessionHeaderAndNextChangesIt() {
	// Utterance 1: first pause check waits (p_eot=0.1), second ends (p_eot=0.999) — both must carry
	// the exact same non-empty X-Session-Id so the server reuses the causal streaming KV cache.
	s.ending(0.1)
	s.say(600, true)
	s.True(s.writes(1, stt.ModeFinal, "First utterance."))
	s.say(220, false)
	s.answered()
	s.ending(0.999)
	s.say(320, false)
	_ = s.final()

	// Utterance 2: must carry a distinct X-Session-Id.
	s.say(600, true)
	s.True(s.writes(2, stt.ModeFinal, "Second utterance."))
	s.say(220, false)
	_ = s.final()

	s.server.mu.Lock()
	sessions := append([]string(nil), s.server.sessions...)
	hasHeader := append([]bool(nil), s.server.hasSessionHeader...)
	s.server.mu.Unlock()
	s.Require().Len(sessions, 3)
	s.Require().Equal([]bool{true, true, true}, hasHeader)
	s.NotEmpty(sessions[0])
	s.Equal(sessions[0], sessions[1], "checks of the same utterance must share X-Session-Id")
	s.NotEmpty(sessions[2])
	s.NotEqual(sessions[0], sessions[2], "a new utterance must get a fresh X-Session-Id")

	// A separate floor instance must use an independent random prefix.
	other := NewFloor(s.client, nil, nil, slog.New(slog.DiscardHandler))
	s.NotEqual(s.transcriber.sessionPrefix, other.sessionPrefix)
}

func (s *FloorSuite) TestOverAgentHeldAndLongUtteranceSessionHeaders() {
	// 1. checkOver (over_agent) carries X-Session-Id, and a subsequent pause check on the same
	// utterance after the agent stops shares that exact X-Session-Id.
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"continue","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"continue"}}`
	s.server.mu.Unlock()
	s.say(500, true)
	s.Eventually(func() bool {
		decisions, _, _ := s.counts()
		return decisions >= 1
	}, 5*time.Second, time.Millisecond)
	s.idle()

	s.agent.speaks(false)
	s.True(s.writes(1, stt.ModeFinal, "Wait a second."))
	s.say(220, false)
	_ = s.final()

	s.server.mu.Lock()
	overAndPause := append([]string(nil), s.server.sessions...)
	overAndPauseHas := append([]bool(nil), s.server.hasSessionHeader...)
	s.server.mu.Unlock()
	s.Require().GreaterOrEqual(len(overAndPause), 2)
	s.True(overAndPauseHas[0], "over_agent check must send X-Session-Id")
	s.NotEmpty(overAndPause[0])
	s.Equal(overAndPause[0], overAndPause[len(overAndPause)-1], "over_agent and pause check on one utterance must share X-Session-Id")

	// 2. checkHeld (noisy tail where words hold still) carries X-Session-Id for its utterance.
	beforeHeld := len(overAndPause)
	s.ending(0.3)
	s.writes(2, stt.ModeFinal, "Still speaking in a noisy room.")
	_, _, ended := s.holding(4000, true)
	s.Require().True(ended)

	s.server.mu.Lock()
	afterHeld := append([]string(nil), s.server.sessions...)
	afterHeldHas := append([]bool(nil), s.server.hasSessionHeader...)
	s.server.mu.Unlock()
	s.Require().Greater(len(afterHeld), beforeHeld)
	s.True(afterHeldHas[beforeHeld], "held check must send X-Session-Id")
	s.NotEmpty(afterHeld[beforeHeld])
	s.NotEqual(overAndPause[0], afterHeld[beforeHeld], "held check on utterance 2 must use utterance 2's session ID")
}

// The server is asked about the pause alone, without the words, which are the other
// transcriber's: shown as they come, whatever kind they are, and its final since the voice
// stopped is the utterance's, ended by the check's ruling and timed by the floor's clock.
func (s *FloorSuite) TestAPauseIsAskedAboutAloneAndEndsOnTheOtherTranscribersWords() {
	s.say(1000, true)
	s.True(s.writes(1, stt.ModeReplacement, "Two tickets"))
	shown := next[stt.Transcript](&s.transcribing)
	s.True(shown.Interim, "a revision is shown, not acted on: %+v", shown)
	s.True(shown.Floor)
	s.Equal("Two tickets", shown.Text)
	s.Equal(int64(1), shown.Utterance)
	s.Equal("stub", shown.Provider)
	s.True(s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please."))
	s.say(160, false)
	decisions, _, _ := s.counts()
	s.Zero(decisions, "not before the first check")
	s.say(60, false)

	end := s.final()
	s.Equal(int64(1), end.Utterance)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.True(end.Floor, "the floor timed it")
	s.Equal("stub", end.Provider, "the words are the other transcriber's")
	s.Equal("stub-1", end.Model)
	s.InDelta(float64(300+1000+200), end.AudioDurationMs, 40, "the utterance's audio, by the floor's clock")
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1, "handed over before the final")
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, rulings[0].Ruling)
	s.Equal("Two tickets to Bilbao, please.", rulings[0].Words)
	s.True(rulings[0].Ended)
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{1, 0, 0}, [3]int{decisions, withWords, transcripts}, "one decision, asked alone, and no words asked for")
	s.Zero(s.askedForFinals(), "its final had come since the voice stopped")

	s.say(4000, false)
	s.none()
}

// A floor that rules alone (NewFloor) never asks the server to transcribe, only to decide
// on the last Window (16 s) of audio; first pause checks on utterances longer than Window
// must cap the audio sent to Window rather than uploading the whole utterance.
func (s *FloorSuite) TestFirstPauseCheckCapsAudioAtWindowWhenFloorRulesAlone() {
	s.say(20000, true)
	s.writes(1, stt.ModeFinal, "Long monologue that exceeds sixteen seconds.")
	s.say(220, false)

	_ = s.final()
	asked := s.requests()
	s.Require().NotEmpty(asked)
	maxSamples := int(Window/time.Second)*SampleRate + frameSamples*2
	s.LessOrEqual(asked[0], maxSamples, "NewFloor first pause check must cap audio at Window")
	s.server.mu.Lock()
	hasHeader := append([]bool(nil), s.server.hasSessionHeader...)
	s.server.mu.Unlock()
	s.Require().NotEmpty(hasHeader)
	s.False(hasHeader[0], "utterance exceeding Window must omit X-Session-Id to avoid server LRU thrashing")
}

// A run of speech the other transcriber ends on its own while the caller talks on, as it may at
// a breath, is a run: its final is no turn, and the utterance's words are its finals since the
// floor last ended one, the one it was asked for at the floor's end included.
func (s *FloorSuite) TestARunTheOtherTranscriberEndsMidSentenceIsNoTurn() {
	s.say(800, true)
	s.writes(1, stt.ModeReplacement, "A table for two at 7:30")
	s.writes(1, stt.ModeFinal, "A table for two at 7:30, patio.")
	s.say(600, true)
	s.noFinal()
	s.writes(2, stt.ModeReplacement, "peanut allergy")
	s.say(220, false)
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 5*time.Second, time.Millisecond,
		"asked for the final of the run it had open")
	s.noFinal()
	decisions, _, _ := s.counts()
	s.Equal(1, decisions)
	s.Len(s.agent.rulings(), 0, "the ruling waits for the words")

	s.writes(2, stt.ModeFinal, "Peanut allergy.")
	end := s.final()
	s.Equal("A table for two at 7:30, patio. Peanut allergy.", end.Text)
	s.Equal(int64(1), end.Utterance)
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1)
	s.Equal(end.Text, rulings[0].Words)
}

// A run the other transcriber settled and then carries on, restated whole, as one that takes the
// end of a run back does, or whose final comes twice, is its newest words, not two runs.
func (s *FloorSuite) TestARunRestatedAfterItsFinalIsItsNewestWords() {
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "A table for two")
	s.writes(1, stt.ModeReplacement, "A table for two at seven")
	s.writes(1, stt.ModeFinal, "A table for two at 7.")
	s.writes(1, stt.ModeFinal, "A table for two at 7.")
	s.say(220, false)
	s.Equal("A table for two at 7.", s.final().Text)
}

// A final that comes after the floor ended the utterance, correcting the words it had open, is
// waited for: the utterance's words are the final's, not the revision's.
func (s *FloorSuite) TestALateFinalThatCorrectsTheWordsIsWaitedFor() {
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "a table at seven thirty")
	s.say(220, false)
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 5*time.Second, time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	s.noFinal()

	s.writes(1, stt.ModeFinal, "A table at 7:13.")
	s.Equal("A table at 7:13.", s.final().Text)
}

// A transcriber that can't be told to settle its words, and whose final doesn't come within
// finalWait, has the utterance end on its words as they stood. What more it writes of that run
// is the ended utterance's, which is over, and its next run is the next utterance's.
func (s *FloorSuite) TestAFinalThatNeverComesEndsTheUtteranceOnTheWordsAsTheyStood() {
	s.settles = false
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "a table for two")
	pause := time.Now()
	s.say(220, false)
	end := s.final()
	waited := time.Since(pause)
	s.Equal("a table for two", end.Text)
	s.GreaterOrEqual(waited, finalWait-50*time.Millisecond, "the final was waited for")
	s.Less(waited, finalWait+time.Second, "for no longer than finalWait")
	s.Zero(s.askedForFinals())

	s.writes(1, stt.ModeFinal, "A table for two.")
	s.none()
	s.writes(2, stt.ModeReplacement, "by the window")
	shown := next[stt.Transcript](&s.transcribing)
	s.True(shown.Interim)
	s.Equal(int64(2), shown.Utterance, "the next run's words are the next utterance's")
	s.Equal("by the window", shown.Text)
}

// Words of a run the other transcriber begins before the one the floor ended its utterance in
// has settled end that one, on its words as they stand, and are the next utterance's alone.
func (s *FloorSuite) TestWordsOfALaterRunAreTheNextUtterances() {
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "I want the vegan menu")
	s.say(220, false)
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 5*time.Second, time.Millisecond)
	s.writes(2, stt.ModeReplacement, "and a glass")
	end := s.final()
	s.Equal("I want the vegan menu", end.Text)
	s.Equal(int64(1), end.Utterance)

	s.say(800, true)
	s.writes(2, stt.ModeFinal, "And a glass of water.")
	s.say(220, false)
	end = s.final()
	s.Equal("And a glass of water.", end.Text)
	s.Equal(int64(2), end.Utterance)
}

// Over the agent the caller is asked about without a pause, the decision alone, and a ruling to
// stop is handed over with the other transcriber's words so far, which the agent tells its own
// echo by.
func (s *FloorSuite) TestOverTheAgentAStopCarriesTheOtherTranscribersWords() {
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	s.server.mu.Unlock()
	s.say(200, true)
	s.writes(1, stt.ModeReplacement, "No, no, stop.")
	s.say(300, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) >= 1 }, 5*time.Second, time.Millisecond)
	ruled := s.agent.overheardSoFar()[0]
	s.True(ruled.Overheard)
	s.Equal(harness.Stop, ruled.Ruling.Floor)
	s.Equal("No, no, stop.", ruled.Words)
	decisions, withWords, transcripts := s.counts()
	s.GreaterOrEqual(decisions, 1)
	s.Equal([2]int{0, 0}, [2]int{withWords, transcripts}, "no words asked of the server")
}

// A pause no check can rule on, the server failing, ends at the other transcriber's own end of
// its run once the voice has paused, rather than at endAfter, with no ruling handed over.
func (s *FloorSuite) TestAPauseNoCheckRulesOnEndsAtTheOtherTranscribersEnd() {
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "what time do you open")
	s.say(220, false)
	s.answered()
	s.say(300, false)
	s.noFinal()

	s.writes(1, stt.ModeFinal, "What time do you open?")
	s.say(40, false)
	end := s.final()
	s.Equal("What time do you open?", end.Text)
	s.True(end.Floor)
	s.Empty(s.agent.rulings(), "no check ruled")
}

// A server that will never rule has the floor step aside for the session: it says so, and
// takes no more words, which are the listener's to act on as they would be with no floor.
func (s *FloorSuite) TestAFloorWhoseServerCantRuleStepsAside() {
	s.server.mu.Lock()
	s.server.noPolicy = true
	s.server.mu.Unlock()
	s.say(1000, true)
	s.True(s.writes(1, stt.ModeReplacement, "hello"))
	s.say(220, false)
	gone := next[stt.Disconnected](&s.transcribing)
	s.False(gone.Clean)
	s.False(s.writes(1, stt.ModeFinal, "Hello."), "the words are no longer the floor's")
}

// One that answers none of failoverAfter checks in a row over failoverWindow is down for the
// session as well; one that answers between them is not.
func (s *FloorSuite) TestAFloorWhoseServerAnswersNoCheckForAWhileStepsAside() {
	clock := time.Now()
	var mu sync.Mutex
	s.transcriber.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	for i := range failoverAfter {
		s.say(600, true)
		s.say(220, false)
		s.answered()
		s.say(2600, false)
		if i < failoverAfter-1 {
			s.True(s.writes(int64(i+1), stt.ModeFinal, "hello"), "still the floor's after %d", i+1)
		}
		mu.Lock()
		clock = clock.Add(failoverWindow / 2)
		mu.Unlock()
	}
	gone := next[stt.Disconnected](&s.transcribing)
	s.False(gone.Clean)
	s.False(s.writes(9, stt.ModeReplacement, "hello"))
}

// In a room that keeps the speech gate voiced the caller never pauses, so a floor that rules alone
// ends their turn as one whose server writes the words does (still.go): once the other
// transcriber's words have held still for stillFor, the gate voiced all the while, a held check
// ends it on its own ruling. The check asks for the decision alone, nothing is asked to write the
// words, and the turn's words are the other transcriber's, whose final, come with them, settles
// them at once. The words come as they are written, not once a writing, so the turn ends as
// soon as they have held still for stillFor.
func (s *FloorSuite) TestANoisyTailEndsTheTurnOnTheOtherTranscribersWordsHoldingStill() {
	s.ending(0.3)
	ends := testutil.ToFloat64(stillEnds)
	s.writes(1, stt.ModeReplacement, "Two tickets")
	_, _, ended := s.holding(800, true)
	s.Require().False(ended, "not while the caller talks")
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	_, _, ended = s.holding(800, true)
	s.Require().False(ended, "not before the words have held still for stillFor")

	final, after, ended := s.holding(4000, true)
	s.Require().True(ended, "the turn ends though the gate never heard a pause")
	s.GreaterOrEqual(800*time.Millisecond+after, stillFor, "not before the words held still for stillFor")
	s.LessOrEqual(800*time.Millisecond+after, stillFor+2*frame, "as soon as they have")
	s.Equal("Two tickets to Bilbao, please.", final.Text)
	s.Equal("stub", final.Provider, "the words are the other transcriber's")
	s.True(final.Floor)
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1)
	s.True(rulings[0].Ended)
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, rulings[0].Ruling, "the model's own ruling, as at the cap")
	s.Equal(final.Text, rulings[0].Words)
	s.Equal(ends+1, testutil.ToFloat64(stillEnds))
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{1, 0, 0}, [3]int{decisions, withWords, transcripts}, "one decision, asked alone, and no words asked for")
	s.Zero(s.askedForFinals(), "its final had come with the words")
}

// A held end with the other transcriber's run still open asks it for that run's final, and the
// turn's words are the final when it comes.
func (s *FloorSuite) TestANoisyTailWithARunOpenAsksForItsFinal() {
	s.ending(0.3)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao")
	for sent := 0; s.askedForFinals() == 0; sent += 20 {
		s.Require().Less(sent, 4000, "the held check ends the turn")
		s.say(20, true)
		// A check that ended the turn asks for the final off its own goroutine (settle), so the
		// next frame waits for that too: the turn ended at this frame.
		s.Eventually(func() bool {
			s.transcriber.mu.Lock()
			out, ended := s.transcriber.still.inFlight, s.transcriber.pause.isEnded()
			s.transcriber.mu.Unlock()
			return !out && (!ended || s.askedForFinals() > 0)
		}, 5*time.Second, time.Millisecond)
	}
	s.noFinal()
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	final := s.final()
	s.Equal("Two tickets to Bilbao, please.", final.Text)
	s.Equal(1, s.askedForFinals())
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{1, 0, 0}, [3]int{decisions, withWords, transcripts}, "one decision, asked alone, and no words asked for")
}

// A caller who talks on in a noisy room, the other transcriber's words changing as they go, is not
// cut however long the gate stays voiced, and nothing is asked meanwhile: the words come by
// themselves.
func (s *FloorSuite) TestACallerStillSpeakingInANoisyRoomIsNotCut() {
	said := []string{"I'd like"}
	for _, word := range strings.Fields("to book two tickets on the morning crossing to Bilbao on Friday for me and my wife") {
		s.writes(1, stt.ModeReplacement, strings.Join(said, " "))
		_, _, ended := s.holding(400, true)
		s.Require().False(ended, "cut while still talking at %q", strings.Join(said, " "))
		said = append(said, word)
	}
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{0, 0, 0}, [3]int{decisions, withWords, transcripts}, "nothing asked while the words change")
}

// A final that came before the voice's last frame, a breath or the room holding the speech gate
// voiced a little longer, settles the words: with nothing open, the floor waits for a run begun
// before the voice stopped only until runLead after it stopped, which a pause long enough to end
// the turn is past, so the words go out with the ruling and not finalWait later.
//
// p_eot 0.3 reaches the default point's bar from 1100 ms into the pause, its fourth check. A
// check is asked on a frame once the one before has answered, so the pause is held a check at a
// time up to just short of that one: sent at once, the frames ran out before it was asked.
func (s *FloorSuite) TestAFinalBeforeTheVoiceStoppedSettlesTheWords() {
	s.ending(0.3)
	s.say(800, true)
	s.writes(1, stt.ModeReplacement, "Tell me a story")
	s.writes(1, stt.ModeFinal, "Tell me a story.")
	time.Sleep(1300 * time.Millisecond) // the final is older than the voice's last frame will be
	s.say(300, true)
	_, _, ended := s.holding(1080, false)
	s.Require().False(ended, "ended before the check that reaches the bar")
	began := time.Now()
	s.say(120, false)
	end := s.final()
	s.Less(time.Since(began), finalWait/2, "with the ruling, not finalWait later")
	s.Equal("Tell me a story.", end.Text)
	s.Zero(s.askedForFinals(), "nothing was open")
}

// A run the transcriber begins while the floor waits out runLead was speech before the voice
// stopped: its final is asked for and waited for, as a run open at the cut is, and the turn's words
// are both runs'.
func (s *FloorSuite) TestARunBegunJustBeforeTheVoiceStoppedIsWaitedFor() {
	s.say(800, true)
	s.writes(1, stt.ModeFinal, "Two tickets.")
	time.Sleep(1300 * time.Millisecond)
	s.say(300, true)
	s.say(220, false)
	s.Eventually(func() bool { decisions, _, _ := s.counts(); return decisions == 1 }, 5*time.Second, time.Millisecond)
	s.writes(2, stt.ModeReplacement, "to Bilbao")
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 5*time.Second, time.Millisecond, "asked for the run's final")
	time.Sleep(runLead)
	s.noFinal()
	s.writes(2, stt.ModeFinal, "to Bilbao.")
	end := s.final()
	s.Equal("Two tickets. to Bilbao.", end.Text)
}

// stepAside has the server answer no check for failoverWindow, by the floor's clock, so that the
// floor steps aside, and returns what it said as it did, at once.
func (s *FloorSuite) stepAside() stt.Disconnected {
	s.T().Helper()
	clock := time.Now()
	var mu sync.Mutex
	s.transcriber.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	for i := range failoverAfter {
		s.say(600, true)
		s.say(220, false)
		s.answered()
		if i < failoverAfter-1 {
			s.say(2600, false)
		}
		mu.Lock()
		clock = clock.Add(failoverWindow / 2)
		mu.Unlock()
	}
	gone := next[stt.Disconnected](&s.transcribing)
	s.Require().False(gone.Clean)
	return gone
}

// rulesAgain has the server answer decisions again, and the caller stay quiet until the floor
// takes the floor back, which it says.
func (s *FloorSuite) rulesAgain() {
	s.T().Helper()
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()
	s.Require().Eventually(func() bool {
		s.say(100, false)
		return !s.transcriber.isSteppedAside()
	}, 5*time.Second, time.Millisecond, "the floor never took the floor back")
	back := next[stt.Connected](&s.transcribing)
	s.Equal(ProviderName, back.Provider)
}

// decidedSince is when each decision asked for after at was.
func (s *FloorSuite) decidedSince(at time.Time) []time.Time {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	var out []time.Time
	for _, asked := range s.server.decidesAt {
		if asked.After(at) {
			out = append(out, asked)
		}
	}
	return out
}

// A floor whose server stalled past the window steps aside, asks the server again meanwhile,
// and once it answers takes the floor back at the caller's next quiet moment: the words are its
// own again, and its checks end their turns, not the other transcriber.
func (s *FloorSuite) TestAFloorThatSteppedAsideTakesTheFloorBackOnceItsServerAnswers() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	s.False(s.writes(9, stt.ModeReplacement, "hello"), "the words are the listener's while it stands aside")
	s.False(s.writes(9, stt.ModeFinal, "Hello."))
	s.rulesAgain()

	s.say(1000, true)
	s.True(s.writes(10, stt.ModeReplacement, "Two tickets"), "the words are the floor's again")
	s.True(s.writes(10, stt.ModeFinal, "Two tickets to Bilbao, please."))
	s.say(220, false)
	end := s.final()
	s.Equal("Two tickets to Bilbao, please.", end.Text, "only what was said since it took the floor back")
	s.True(end.Floor, "the floor ended the turn")
	rulings := s.agent.rulings()
	s.Require().NotEmpty(rulings)
	s.True(rulings[len(rulings)-1].Ended, "a check's ruling ended it")
}

// One that has a run open at the other transcriber when the server answers again asks it to
// settle the run, and takes the floor back only once it has.
func (s *FloorSuite) TestAFloorTakesTheFloorBackOnlyWithNothingOpenAtTheOtherTranscriber() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	asked := s.askedForFinals()
	s.False(s.writes(9, stt.ModeReplacement, "and one more"))
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()
	s.Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() > asked
	}, 5*time.Second, time.Millisecond, "the other transcriber was not asked to settle its run")
	s.say(1000, false)
	s.True(s.transcriber.isSteppedAside(), "not with a run open")
	s.False(s.writes(9, stt.ModeFinal, "And one more."))
	s.rulesAgain()
}

// A final from the other transcriber arriving concurrently with the floor stepping aside
// must not leave the floor thinking a run is still open and unable to retake once the
// server answers again.
func (s *FloorSuite) TestConcurrentFinalDuringStepAsideDoesNotWedgeRetake() {
	p := stt.Participant{ID: "p"}
	s.transcriber.probeFirst, s.transcriber.probeCap = 10*time.Millisecond, 20*time.Millisecond
	s.True(s.writes(1, stt.ModeReplacement, "hello there"))

	// Hold words.mu while checked() transitions to stepped-aside so a concurrent Heard(final)
	// races with snapshotting words.openRun().
	s.transcriber.words.mu.Lock()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
	}()
	time.Sleep(5 * time.Millisecond)
	go func() {
		defer wg.Done()
		s.writes(1, stt.ModeFinal, "Hello there.")
	}()
	time.Sleep(5 * time.Millisecond)
	s.transcriber.words.mu.Unlock()
	wg.Wait()

	gone := next[stt.Disconnected](&s.transcribing)
	s.Require().False(gone.Clean)

	// The server is healthy for probes and the caller is quiet with no open run: the floor
	// must retake without waiting for another transcript.
	var back bool
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !back {
		s.say(100, false)
		select {
		case event := <-s.transcriber.Events():
			if _, ok := event.(stt.Connected); ok {
				back = true
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	s.Require().True(back, "the floor never took the floor back after a concurrent final during step-aside")
	s.True(s.writes(2, stt.ModeReplacement, "next turn"), "the floor takes words again after retake")
}

// Resuming speech while waiting for the other transcriber to close its run resets the
// one-shot force guard so a later quiet window with an open run asks the other transcriber
// to settle again.
func (s *FloorSuite) TestResumedSpeechWhileWaitingForWriterCloseForcesAgainOnNextQuietWindow() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	asked := s.askedForFinals()
	s.False(s.writes(9, stt.ModeReplacement, "first phrase"))
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()

	s.Require().Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() == asked+1
	}, 5*time.Second, time.Millisecond, "the other transcriber was not asked to settle its first open run")

	// Staying quiet does not ask a second time for the same quiet window.
	s.say(600, false)
	s.Equal(asked+1, s.askedForFinals(), "force is called once per quiet window")

	// Speech resumes and a new quiet window arrives while a run is still open: force must
	// be called again.
	s.say(600, true)
	s.False(s.writes(10, stt.ModeReplacement, "second phrase"))
	s.say(600, false)
	s.Equal(asked+2, s.askedForFinals(), "resumed speech did not allow forcing again on the next quiet window")

	s.False(s.writes(10, stt.ModeFinal, "Second phrase."))
	s.rulesAgain()
}

// A final closing the forced run followed by a new open run before the next audio frame
// resets the force guard so the new run is forced on the next quiet frame.
func (s *FloorSuite) TestNewOpenRunAfterFinalWhileSteppedAsideIsForcedAgain() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	asked := s.askedForFinals()
	s.False(s.writes(9, stt.ModeReplacement, "first run"))
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()

	s.Require().Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() == asked+1
	}, 5*time.Second, time.Millisecond, "first open run was not forced")

	// First run closes and a second run opens before the next audio chunk arrives.
	s.False(s.writes(9, stt.ModeFinal, "First run."))
	s.False(s.writes(10, stt.ModeReplacement, "second run"))
	s.say(100, false)
	s.Equal(asked+2, s.askedForFinals(), "second open run after final was not forced")

	s.False(s.writes(10, stt.ModeFinal, "Second run."))
	s.rulesAgain()
}

// If the other transcriber fails over while the floor is stepped aside with an open run,
// the open run is over and the floor can retake once the server answers and the caller is quiet.
func (s *FloorSuite) TestWriterFailoverWhileSteppedAsideClearsOpenRunAndAllowsRetake() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	asked := s.askedForFinals()
	s.False(s.writes(9, stt.ModeReplacement, "interrupted run"))
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()

	s.Require().Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() == asked+1
	}, 5*time.Second, time.Millisecond, "open run was not forced")

	s.transcriber.FailedOver()
	s.rulesAgain()
}

// Concurrent checked, Heard, FailedOver, and audio calls across failover and retake cycles
// must stay race-free and always allow the floor to retake once quiet with no open run.
func (s *FloorSuite) TestConcurrentFailoverAndHeardTransitionsAreRaceFree() {
	p := stt.Participant{ID: "p"}
	s.transcriber.probeFirst, s.transcriber.probeCap = 10*time.Millisecond, 20*time.Millisecond

	for cycle := range 10 {
		run := int64(cycle*10 + 1)
		s.writes(run, stt.ModeReplacement, "talking")

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
		}()
		go func() {
			defer wg.Done()
			s.writes(run, stt.ModeFinal, "Talking.")
			if cycle%2 == 0 {
				s.writes(run+1, stt.ModeReplacement, "more")
				s.writes(run+1, stt.ModeFinal, "More.")
			} else {
				s.writes(run+1, stt.ModeReplacement, "cut off")
				s.transcriber.FailedOver()
			}
		}()
		go func() {
			defer wg.Done()
			s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
		}()
		wg.Wait()

		s.Require().Eventually(func() bool {
			s.say(100, false)
			return !s.transcriber.isSteppedAside()
		}, 5*time.Second, time.Millisecond, "floor wedged on cycle %d", cycle)
	}
	s.True(s.writes(999, stt.ModeReplacement, "recovered"), "floor takes words after concurrent cycles")
}

// A probe that answers after the floor is already active must not transition floorActive
// back to a stepped-aside state.
func (s *FloorSuite) TestLateProbeAnswerDoesNotRevertActiveFloor() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 30*time.Millisecond, 60*time.Millisecond
	s.stepAside()
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()
	afterRetake := time.Now()
	s.transcriber.retake(stt.Participant{ID: "p"})

	s.Require().Eventually(func() bool {
		return len(s.decidedSince(afterRetake)) > 0
	}, 5*time.Second, time.Millisecond, "the in-flight probe never answered")
	time.Sleep(30 * time.Millisecond)

	s.False(s.transcriber.isSteppedAside(), "late probe answer reverted an active floor")
	s.True(s.writes(11, stt.ModeReplacement, "still active"), "floor still takes words")
}

// A second checked failure while the floor is already stepped aside must not emit another
// Disconnected event or reset floorMode back to probing.
func (s *FloorSuite) TestSecondCheckedFailureWhileSteppedAsideDoesNotEmitDisconnectOrResetMode() {
	p := stt.Participant{ID: "p"}
	s.transcriber.probeFirst, s.transcriber.probeCap = 10*time.Millisecond, 20*time.Millisecond
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()

	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
	gone := next[stt.Disconnected](&s.transcribing)
	s.Require().False(gone.Clean)

	// A second failure while probing must not emit another Disconnected.
	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
	select {
	case event := <-s.transcriber.Events():
		s.Failf("unexpected event", "second checked failure while probing emitted %T", event)
	default:
	}

	// Let a probe succeed so floorMode becomes floorSteppedAsideReady, then fail the server
	// again so a reset to probing could not recover on its own.
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()
	s.Require().Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.floorMode == floorSteppedAsideReady
	}, 5*time.Second, time.Millisecond, "probe never reached ready state")

	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)

	// Quiet audio must still retake immediately, and the next event must be Connected with
	// no second Disconnected before it.
	s.say(600, false)
	s.False(s.transcriber.isSteppedAside(), "second checked failure reset floorMode and prevented retake")
	select {
	case event := <-s.transcriber.Events():
		_, ok := event.(stt.Connected)
		s.Require().True(ok, "expected Connected after retake, got %T", event)
	case <-time.After(time.Second):
		s.Fail("expected Connected event after retake")
	}
}

// Stepping aside while the other transcriber already has an open run must snapshot
// writerOpen so the floor asks it to settle before retaking even if no further transcript
// arrives while stepped aside.
func (s *FloorSuite) TestSteppingAsideMidRunForcesWriterBeforeRetakeWithoutFurtherTranscripts() {
	p := stt.Participant{ID: "p"}
	s.transcriber.probeFirst, s.transcriber.probeCap = 10*time.Millisecond, 20*time.Millisecond
	s.True(s.writes(1, stt.ModeReplacement, "still talking"))
	asked := s.askedForFinals()

	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
	gone := next[stt.Disconnected](&s.transcribing)
	s.Require().False(gone.Clean)

	s.Require().Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() > asked || !s.transcriber.isSteppedAside()
	}, 5*time.Second, time.Millisecond, "the floor neither forced nor retook")
	s.Require().Equal(asked+1, s.askedForFinals(), "force must be called for the run open before step-aside")
	s.True(s.transcriber.isSteppedAside(), "must not retake while the pre-step-aside run is still open")
	s.say(600, false)
	s.True(s.transcriber.isSteppedAside(), "still stepped aside until the open run closes")

	s.False(s.writes(1, stt.ModeFinal, "Still talking."))
	s.rulesAgain()
}

// An interim transcript arriving while waiting for the other transcriber to close its run
// must keep floorWaitingWriterClose so the next quiet audio chunk does not call force again.
func (s *FloorSuite) TestInterimWhileWaitingForWriterCloseDoesNotForceAgain() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	asked := s.askedForFinals()
	s.False(s.writes(9, stt.ModeReplacement, "first partial"))
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()

	s.Require().Eventually(func() bool {
		s.say(100, false)
		return s.askedForFinals() == asked+1
	}, 5*time.Second, time.Millisecond, "open run was not forced")

	// Another interim for the still-open run must not reset floorWaitingWriterClose.
	s.False(s.writes(9, stt.ModeReplacement, "first partial revised"))
	s.say(600, false)
	s.Equal(asked+1, s.askedForFinals(), "interim while waiting for writer close must not trigger a second force")
	s.True(s.transcriber.isSteppedAside(), "still stepped aside while the run is open")

	s.False(s.writes(9, stt.ModeFinal, "First partial revised."))
	s.rulesAgain()
}

// A server that never comes back keeps the floor aside: it is asked again at waits that double
// up to probeCap, and not at all once the session closes.
func (s *FloorSuite) TestAFloorWhoseServerStaysDownIsAskedLessOftenAndNotAfterClose() {
	s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
	s.stepAside()
	aside := time.Now()
	time.Sleep(450 * time.Millisecond)
	s.say(1000, false)
	s.True(s.transcriber.isSteppedAside(), "still aside")
	s.False(s.writes(9, stt.ModeReplacement, "hello"))
	probes := s.decidedSince(aside)
	s.Require().GreaterOrEqual(len(probes), 3, "asked again: %v", probes)
	for i := 1; i < len(probes); i++ {
		s.GreaterOrEqual(probes[i].Sub(probes[i-1]), s.transcriber.probeFirst-5*time.Millisecond, "never sooner than the first wait: %v", probes)
	}
	s.GreaterOrEqual(probes[len(probes)-1].Sub(probes[len(probes)-2]), s.transcriber.probeCap-5*time.Millisecond,
		"the waits doubled up to the cap: %v", probes)

	s.Require().NoError(s.transcriber.Close())
	closed := time.Now()
	time.Sleep(250 * time.Millisecond)
	// A probe sent just before Close can reach the server just after it; a probe asked after
	// Close would come a wait of at least probeFirst later.
	s.Empty(s.decidedSince(closed.Add(s.transcriber.probeFirst)), "nothing asked once the session closed")
}

// A check over the agent that runs out of its short deadline says the server took longer than
// that, not that it is down: however many there are, the floor does not step aside.
func (s *FloorSuite) TestChecksOverTheAgentOutOfTheirShortDeadlineDoNotMakeTheFloorStepAside() {
	clock := time.Now()
	var mu sync.Mutex
	s.transcriber.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.unfinishedAfter = 400 * time.Millisecond
	s.server.mu.Unlock()
	// The audio goes faster than it is said: each check over the agent is given the time to run
	// out of its deadline before the caller says more.
	for range 10 {
		s.say(320, true)
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		clock = clock.Add(failoverWindow / 4)
		mu.Unlock()
	}
	s.GreaterOrEqual(len(s.decidedSince(time.Time{})), failoverAfter+2, "checks over the agent were asked")
	time.Sleep(300 * time.Millisecond)
	s.False(s.transcriber.isSteppedAside(), "the floor stands")
	s.True(s.writes(1, stt.ModeReplacement, "wait"), "the words are still the floor's")
}

// A floor that took the floor back steps aside again if the server stalls again, and asks it
// again after a wait that goes on from the last, rather than starting over.
func (s *FloorSuite) TestAFloorThatRelapsesStepsAsideAgainAndWaitsLonger() {
	first := 40 * time.Millisecond
	s.transcriber.probeFirst, s.transcriber.probeCap = first, 400*time.Millisecond
	s.stepAside()
	s.rulesAgain()

	// The first wait was at least probeFirst, so the next is at least twice it.
	aside := s.stepAside().At
	s.Require().Eventually(func() bool { return len(s.decidedSince(aside)) > 0 }, 5*time.Second, time.Millisecond, "asked again")
	s.GreaterOrEqual(s.decidedSince(aside)[0].Sub(aside), 2*first-5*time.Millisecond, "the wait goes on from the last")
	s.rulesAgain()
}

// stalls has the server answer no check, by a clock the test moves (failoverWindow is
// measured by it), and returns the clock's hands.
func (s *FloorSuite) stalls() func(time.Duration) {
	clock := time.Now()
	var mu sync.Mutex
	s.transcriber.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
	}
}

// noCutWaiting waits until no utterance the floor ended is waiting for its words, as none is
// by the time a floor takes the floor back (probeFirst, against finalWait). A cut gives up by
// a timer, which a loaded runner fires late: a final handed to one still waiting is that
// utterance's, which retake ends, and no sleep says when the timer has fired.
func (s *FloorSuite) noCutWaiting() {
	s.T().Helper()
	w := s.transcriber.words
	s.Require().Eventually(func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.cut == nil
	}, 5*time.Second, time.Millisecond, "an utterance the floor ended still waits for its words")
}

// quietUntilFinal feeds the line's silence, a frame at a time, until the floor sends a final,
// which only its own clock can bring with no voice (stray), or d has passed.
func (s *FloorSuite) quietUntilFinal(d time.Duration) (stt.Transcript, bool) {
	s.T().Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		s.say(20, false)
		select {
		case event := <-s.transcriber.Events():
			if said, ok := event.(stt.Transcript); ok && said.Mode == stt.ModeFinal {
				return said, true
			}
		case <-time.After(20 * time.Millisecond):
		}
	}
	return stt.Transcript{}, false
}

// A floor whose server stalls while the caller spells their name, the other transcriber
// settling run after run of it with no check to rule on any, steps aside with the runs settled:
// they go out as a turn of their own, a final with no ruling, and the words after are the
// listener's.
func (s *FloorSuite) TestAFloorThatStepsAsideMidUtteranceSendsTheRunsItHadSettled() {
	handovers := testutil.ToFloat64(floorWords.WithLabelValues("handover"))
	advance := s.stalls()
	for i := range failoverAfter - 1 {
		s.say(600, true)
		s.say(220, false)
		s.answered()
		s.True(s.writes(int64(i+1), stt.ModeFinal, "hello"))
		s.say(40, false)
		s.Equal("hello", s.final().Text, "the turn ends at the transcriber's end of its run")
		advance(failoverWindow / 2)
	}
	s.say(600, true)
	s.True(s.writes(3, stt.ModeFinal, "My name is"))
	s.say(400, true)
	s.True(s.writes(4, stt.ModeFinal, "J O N E S."))
	// The finals are older than the voice's last frame will be, so the pause is no end of a
	// run the transcriber settled: the check is what ends it, and the check stalls.
	time.Sleep(300 * time.Millisecond)
	s.say(220, false)
	s.answered()
	s.Require().True(s.transcriber.isSteppedAside(), "the floor stepped aside")
	s.say(100, false)

	end := s.final()
	s.Equal("My name is J O N E S.", end.Text)
	s.True(end.Floor)
	s.Equal("stub", end.Provider)
	s.Equal(handovers+1, testutil.ToFloat64(floorWords.WithLabelValues("handover")))
	s.False(s.writes(5, stt.ModeReplacement, "zip"), "the words after are the listener's")
	s.Empty(s.agent.rulings(), "no check ruled on them")
}

// A final the listener handed the floor as it stepped aside, the listener having read that it
// stood before it did, is the floor's: it goes out when the floor takes the floor back, a
// turn of its own, rather than with the utterance left open, which is over.
func (s *FloorSuite) TestAFloorThatTakesTheFloorBackSendsAFinalWrittenAsItSteppedAside() {
	s.stepAside()
	s.noCutWaiting()
	s.transcriber.words.heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: stt.ModeFinal, Utterance: 9,
		Text: "Yeah, zip is 46281.", Provider: "stub", Model: "stub-1"})
	// The floor takes the floor back because the server answered a probe: it rules again.
	// Left failing, the next pause's check would fail, and the utterance end on the words
	// alone at a later frame, which this test feeds none of.
	s.server.mu.Lock()
	s.server.failDecide = false
	s.server.mu.Unlock()
	s.transcriber.retake(stt.Participant{ID: "p"})

	end := s.final()
	s.Equal("Yeah, zip is 46281.", end.Text)
	s.True(end.Floor)
	s.False(s.transcriber.isSteppedAside())
	s.say(1000, true)
	s.True(s.writes(10, stt.ModeFinal, "Two tickets to Bilbao, please."), "the words are the floor's again")
	s.say(220, false)
	s.Equal("Two tickets to Bilbao, please.", s.final().Text, "only what was said since")
	rulings := s.agent.rulings()
	s.Require().NotEmpty(rulings)
	s.True(rulings[len(rulings)-1].Ended, "a check's ruling ended it")
}

// A run whose final came after the floor gave up waiting for it, the utterance ended on its
// words as they stood, says those words again and perhaps more: the more is the next
// utterance's, and with no voice heard since goes out as a turn of its own; the words again
// are nothing new.
func (s *FloorSuite) TestWordsOfARunPastThoseTheFloorGaveUpOnAreTheNextUtterances() {
	s.settles = false
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "a table for two")
	s.say(220, false)
	end := s.final()
	s.Equal("a table for two", end.Text)
	s.Equal(int64(1), end.Utterance)

	s.writes(1, stt.ModeFinal, "A table for two.")
	_, came := s.quietUntilFinal(runLead + 300*time.Millisecond)
	s.False(came, "the final said nothing more than the utterance ended on")

	s.writes(1, stt.ModeFinal, "A table for two by the window.")
	began := time.Now()
	end, came = s.quietUntilFinal(3 * time.Second)
	s.Require().True(came, "the words past those the utterance ended on never went out")
	s.Equal("by the window.", end.Text)
	s.Equal(int64(2), end.Utterance)
	s.True(end.Floor)
	s.GreaterOrEqual(time.Since(began), runLead-50*time.Millisecond, "once no voice has begun runLead after them")
}

// Words the transcriber settles with no voice heard since, the final of a turn a check ended
// that came too late for it (the turn came back with no words), are a turn of their own once
// no voice has begun runLead after them, rather than the next utterance's, which may never
// come.
func (s *FloorSuite) TestWordsSettledWithNoVoiceHeardSinceAreATurnOfTheirOwn() {
	s.say(1000, true)
	s.say(220, false)
	time.Sleep(finalWait + 100*time.Millisecond)
	s.none()
	s.Empty(s.agent.rulings(), "the turn came back with no words, so nothing was handed over")

	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	began := time.Now()
	end, came := s.quietUntilFinal(3 * time.Second)
	s.Require().True(came, "the late words never went out")
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Equal(int64(2), end.Utterance)
	s.True(end.Floor)
	s.GreaterOrEqual(time.Since(began), runLead-50*time.Millisecond)
	s.Less(time.Since(began), runLead+time.Second)
}

// Every final the other transcriber writes reaches the conversation, whatever path the floor
// takes with it: as a final of the floor's, or, once the floor has stepped aside, as the
// listener's own (Heard false). The words are compared as a multiset: what the transcriber
// wrote, its last final of each run, against what came out.
func (s *FloorSuite) TestNoWordTheOtherTranscriberWritesIsLost() {
	p := stt.Participant{ID: "p"}
	type recorder struct {
		wrote   map[int64]string
		reached []string
	}
	// wrote hands the floor a transcript and keeps what the transcriber wrote: its final of
	// the run, and, for one the floor did not take, that it reached the listener.
	wrote := func(r *recorder, run int64, mode stt.Mode, text string) {
		took := s.writes(run, mode, text)
		if mode == stt.ModeFinal {
			r.wrote[run] = text
			if !took {
				r.reached = append(r.reached, text)
			}
		}
	}
	// drain feeds silence for d and keeps the floor's finals.
	drain := func(r *recorder, d time.Duration) {
		for end := time.Now().Add(d); time.Now().Before(end); {
			s.say(20, false)
			select {
			case event := <-s.transcriber.Events():
				if said, ok := event.(stt.Transcript); ok && said.Mode == stt.ModeFinal {
					r.reached = append(r.reached, said.Text)
				}
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	cases := []struct {
		name string
		run  func(r *recorder)
	}{
		{"a turn a check ended", func(r *recorder) {
			s.say(1000, true)
			wrote(r, 1, stt.ModeReplacement, "Two tickets")
			wrote(r, 1, stt.ModeFinal, "Two tickets to Bilbao, please.")
			s.say(220, false)
		}},
		{"a run the transcriber ended mid-sentence", func(r *recorder) {
			s.say(800, true)
			wrote(r, 1, stt.ModeFinal, "A table for two at 7:30, patio.")
			s.say(600, true)
			wrote(r, 2, stt.ModeReplacement, "peanut allergy")
			s.say(220, false)
			wrote(r, 2, stt.ModeFinal, "Peanut allergy.")
		}},
		{"the floor stepped aside mid-utterance", func(r *recorder) {
			advance := s.stalls()
			for i := range failoverAfter - 1 {
				s.say(600, true)
				s.say(220, false)
				s.answered()
				wrote(r, int64(i+1), stt.ModeFinal, "hello")
				s.say(40, false)
				advance(failoverWindow / 2)
			}
			s.say(600, true)
			wrote(r, 3, stt.ModeFinal, "My name is")
			s.say(400, true)
			wrote(r, 4, stt.ModeFinal, "J O N E S.")
			time.Sleep(300 * time.Millisecond)
			s.say(220, false)
			s.answered()
			s.Require().True(s.transcriber.isSteppedAside())
			s.say(100, false)
			wrote(r, 5, stt.ModeFinal, "Zip is 46281.")
		}},
		{"a final written as the floor stepped aside, and the floor back", func(r *recorder) {
			s.transcriber.probeFirst, s.transcriber.probeCap = 20*time.Millisecond, 80*time.Millisecond
			s.stepAside()
			s.noCutWaiting()
			s.transcriber.words.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 9, Text: "Yeah, zip is 46281.", Provider: "stub"})
			r.wrote[9] = "Yeah, zip is 46281."
			s.say(100, false)
			// Read before rulesAgain, which reads past every event but the Connected it waits for.
			r.reached = append(r.reached, s.final().Text)
			s.rulesAgain()
			s.say(1000, true)
			wrote(r, 10, stt.ModeFinal, "Two tickets to Bilbao, please.")
			s.say(220, false)
		}},
		{"a final after the floor gave up waiting for it", func(r *recorder) {
			s.settles = false
			s.say(1000, true)
			wrote(r, 1, stt.ModeReplacement, "a table for two")
			s.say(220, false)
			time.Sleep(finalWait + 100*time.Millisecond)
			wrote(r, 1, stt.ModeFinal, "A table for two.")
			wrote(r, 1, stt.ModeFinal, "A table for two by the window.")
		}},
		{"words settled with no voice heard since", func(r *recorder) {
			s.say(1000, true)
			s.say(220, false)
			time.Sleep(finalWait + 100*time.Millisecond)
			wrote(r, 1, stt.ModeFinal, "Two tickets to Bilbao, please.")
		}},
	}
	for _, test := range cases {
		s.Run(test.name, func() {
			s.SetupTest()
			r := &recorder{wrote: map[int64]string{}}
			test.run(r)
			drain(r, 2*time.Second)
			var wrote, reached []string
			for _, text := range r.wrote {
				wrote = append(wrote, bareWords(text)...)
			}
			for _, text := range r.reached {
				reached = append(reached, bareWords(text)...)
			}
			s.ElementsMatch(wrote, reached, "wrote %q, reached %q", r.wrote, r.reached)
		})
	}
}

// When the transcriber writing a participant's words closes mid-utterance, Flush delivers both
// settled runs and any unfinalized partial as one final before Close tears down the floor.
func (s *FloorSuite) TestFlushEmitsSettledAndOpenWordsBeforeClose() {
	participant := stt.Participant{ID: "p"}
	s.say(600, true)
	s.True(s.writes(1, stt.ModeFinal, "And"))
	s.True(s.writes(2, stt.ModeReplacement, "now in Spanish"))
	s.True(s.transcriber.Flush(participant))
	s.Require().NoError(s.transcriber.Close())

	final := s.final()
	s.Equal("And now in Spanish", final.Text)
	s.Equal(int64(1), final.Utterance)
	s.False(s.transcriber.Flush(participant), "a closed floor flushes nothing")
}

// If the floor already cut an utterance and is waiting for the other transcriber's final when
// that transcriber closes, Flush resolves the pending cut synchronously so the words are not
// lost to Close cancelling the cut waiter.
func (s *FloorSuite) TestFlushResolvesPendingCutBeforeClose() {
	participant := stt.Participant{ID: "p"}
	s.say(1000, true)
	s.True(s.writes(1, stt.ModeReplacement, "Tell me in Japanese"))
	s.say(220, false)
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, time.Second, 10*time.Millisecond, "the floor never cut the utterance")

	s.True(s.transcriber.Flush(participant))
	s.Require().NoError(s.transcriber.Close())

	final := s.final()
	s.Equal("Tell me in Japanese", final.Text)
	s.Equal(int64(1), final.Utterance)
}

// If an over-agent check already populated over.words on a pending cut, Flush must emit the
// final exactly once rather than letting finish(epoch) resurrect over.words as a duplicate.
func (s *FloorSuite) TestFlushDoesNotDuplicateOverAgentWordsOnPendingCut() {
	participant := stt.Participant{ID: "p"}
	s.say(1000, true)
	s.True(s.writes(1, stt.ModeReplacement, "Tell me in Japanese"))
	s.say(220, false)
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 5*time.Second, 10*time.Millisecond, "the floor never cut the utterance")

	// Simulate an over-agent check having recorded words for utterance 1.
	s.transcriber.mu.Lock()
	s.transcriber.over.utterance = 1
	s.transcriber.over.words = "Tell me"
	s.transcriber.mu.Unlock()

	s.True(s.transcriber.Flush(participant))
	s.Require().NoError(s.transcriber.Close())

	var finals []stt.Transcript
	for event := range s.transcriber.Events() {
		if said, ok := event.(stt.Transcript); ok && said.Mode == stt.ModeFinal {
			finals = append(finals, said)
		}
	}
	s.Require().Len(finals, 1, "expected exactly one flushed final, got %+v", finals)
	s.Equal("Tell me in Japanese", finals[0].Text)
}

// Flush is a no-op when the floor has no buffered words.
func (s *FloorSuite) TestFlushReturnsFalseWhenEmpty() {
	s.False(s.transcriber.Flush(stt.Participant{ID: "p"}))
	s.noFinal()
}

// When giveUp ended a run on partial words (spentText), a later interim may add a word to
// w.open and then ModeFinal may revise back to spentText (pastWords == ""). That ModeFinal
// must still clear w.open so the retracted word does not leak into the next utterance.
func (s *FloorSuite) TestPastWordsEmptyFinalClearsOpenPartial() {
	participant := stt.Participant{ID: "p"}
	s.transcriber.words.mu.Lock()
	s.transcriber.words.spent = 1
	s.transcriber.words.spentText = "I want to book"
	s.transcriber.words.mu.Unlock()

	s.True(s.transcriber.Heard(stt.Transcript{
		Participant: participant, Mode: stt.ModeReplacement, Utterance: 1, Text: "I want to book a",
	}))
	s.True(s.transcriber.Heard(stt.Transcript{
		Participant: participant, Mode: stt.ModeFinal, Utterance: 1, Text: "I want to book",
	}))

	s.transcriber.words.mu.Lock()
	open, run := s.transcriber.words.open, s.transcriber.words.run
	s.transcriber.words.mu.Unlock()
	s.Empty(open, "retracted partial must be cleared when its run finalizes with no new words")
	s.Zero(run)
}

// An empty final for the same run number as the last settled run must not erase the
// already-settled words.
func (s *FloorSuite) TestEmptyFinalForSameRunPreservesSettledWords() {
	s.True(s.writes(5, stt.ModeFinal, "hello there"))
	s.True(s.writes(5, stt.ModeFinal, ""))
	s.transcriber.words.mu.Lock()
	got := s.transcriber.words.textLocked()
	s.transcriber.words.mu.Unlock()
	s.Equal("hello there", got, "empty final for an already-settled run must not pop settled words")
}

// When an earlier utterance's cut was already delivered (w.cut == nil) while finish(epoch)
// is still awaiting settle, Flush of the next utterance must not mark the earlier pause done
// and swallow the already-cut utterance's final.
func (s *FloorSuite) TestFlushOfNextUtteranceDoesNotSwallowAlreadyCutPause() {
	participant := stt.Participant{ID: "p"}
	s.transcriber.mu.Lock()
	s.transcriber.pause.state = pauseEndedAwaitingWords
	s.transcriber.pause.ended = &Ruled{Utterance: 1}
	s.transcriber.mu.Unlock()

	s.transcriber.words.mu.Lock()
	s.transcriber.words.utterance = 2
	s.transcriber.words.settled = []settledRun{{run: 2, text: "next turn words"}}
	s.transcriber.words.mu.Unlock()

	s.True(s.transcriber.Flush(participant))
	s.Equal("next turn words", s.final().Text)

	s.transcriber.mu.Lock()
	state := s.transcriber.pause.state
	s.transcriber.mu.Unlock()
	s.Equal(pauseEndedAwaitingWords, state, "flushing utterance 2 must not mark utterance 1's pause done")
}

// Close running concurrently with ProcessAudio must not race WaitGroup.Add against
// WaitGroup.Wait or panic.
func (s *FloorSuite) TestCloseDuringConcurrentProcessAudioDoesNotRaceWaitGroup() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 10 {
			s.say(200, true)
			s.say(240, false)
		}
	}()
	time.Sleep(5 * time.Millisecond)
	s.Require().NoError(s.transcriber.Close())
	<-done
}

// bareWords is text as its words, lower case and without punctuation.
func bareWords(text string) []string {
	var out []string
	for _, field := range strings.Fields(text) {
		if word := bareWord(field); word != "" {
			out = append(out, word)
		}
	}
	return out
}

func (s *FloorSuite) TestShortBargeInStopDeferredUntilExternalSTTWritesWords() {
	// Agent is speaking; caller says a short 200 ms word ("Stop") and pauses 200 ms.
	// Chorus rules Stop at the pause before external STT emits any words.
	// Once external STT delivers "Stop" to Heard, Overheard must fire immediately.
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.say(200, true)
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, 10*time.Millisecond, "stop ruling was not deferred while external STT had no words")
	s.agent.mu.Lock()
	s.Empty(s.agent.overheard, "must not call Overheard with empty words")
	s.agent.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "Stop")
	s.Eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return len(s.agent.overheard) == 1
	}, 2*time.Second, 10*time.Millisecond, "deferred Stop was never delivered when external STT wrote words")
	s.agent.mu.Lock()
	got := s.agent.overheard[0]
	s.agent.mu.Unlock()
	s.Equal("Stop", got.Words)
	s.Equal(harness.Stop, got.Ruling.Floor)
}

func (s *FloorSuite) TestDeferredStopWithoutWordsResumesPlayoutWhenUtteranceHitsCap() {
	// If Chorus rules Stop before external STT writes words and no words ever arrive,
	// playout must resume when the standing pause hits cap rather than staying muted.
	resumed := make(chan struct{}, 4)
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.resumedCh = resumed
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.say(200, true)
	s.say(240, false)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, 10*time.Millisecond, "stop ruling was not deferred")

	// Advance silence past cap (2500 ms) without writing any words.
	s.say(2400, false)
	select {
	case <-resumed:
	case <-time.After(2 * time.Second):
		s.Fail("playout was never resumed when deferred stop hit cap without words")
	}
}

func (s *FloorSuite) TestDoubleGiveUpOnSameRunAccumulatesSpentWordsWithoutPhantomTurn() {
	// Two consecutive cuts that give up waiting for ModeFinal on the same long run must
	// accumulate spentText ("one two three four five") so a subsequent ModeFinal carrying
	// no new words does not spawn a phantom duplicate turn.
	s.settles = false
	s.say(400, true)
	s.writes(1, stt.ModeReplacement, "one two three")
	s.say(240, false)
	s.Equal("one two three", s.final().Text)

	s.say(400, true)
	s.writes(1, stt.ModeReplacement, "one two three four five")
	s.say(240, false)
	s.Equal("four five", s.final().Text)

	s.writes(1, stt.ModeFinal, "one two three four five")
	_, came := s.quietUntilFinal(runLead + 300*time.Millisecond)
	s.False(came, "final with no words past the accumulated spent prefix must not emit a phantom turn")
}

func (s *FloorSuite) TestLateEmptyFinalOfSpentRunDoesNotHijackNextUtteranceCut() {
	// After run 1 gave up and set w.spent = 1, a late ModeFinal for run 1 with no new words
	// must not bind utterance 2's cut (c.run == 0) and close utterance 2 with empty words.
	w := &spoken{utterance: 1, logger: slog.New(slog.DiscardHandler)}
	w.heard(stt.Transcript{Utterance: 1, Mode: stt.ModeReplacement, Text: "hello world"})
	c1, _ := w.end(1, time.Now().Add(-time.Second))
	w.mu.Lock()
	w.cut.until = time.Now().Add(-time.Millisecond)
	cut1 := w.cut
	w.mu.Unlock()
	w.giveUp(cut1)
	s.Equal("hello world", (<-c1).Text)

	// Utterance 2 ends before external STT emits run 2; w.cut has c.run == 0.
	c2, _ := w.end(2, time.Now())

	// Late ModeFinal for spent run 1 arrives with no new words.
	w.heard(stt.Transcript{Utterance: 1, Mode: stt.ModeFinal, Text: "hello world"})

	// Utterance 2's cut must still be open for run 2.
	w.heard(stt.Transcript{Utterance: 2, Mode: stt.ModeFinal, Text: "next turn"})
	select {
	case got := <-c2:
		s.Equal("next turn", got.Text)
	case <-time.After(time.Second):
		s.Fail("utterance 2 never received run 2's final")
	}
}

func (s *FloorSuite) TestOutOfOrderFinalDoesNotDuplicateEarlierRunOrWipeOpenRun() {
	// Providers like Muse can start run 2 while run 1 is still unfinalized, then emit run 1's
	// final. That final must replace run 1 in settled without duplicating it or wiping run 2.
	w := &spoken{utterance: 1, logger: slog.New(slog.DiscardHandler)}
	w.heard(stt.Transcript{Utterance: 1, Mode: stt.ModeReplacement, Text: "hello"})
	w.heard(stt.Transcript{Utterance: 2, Mode: stt.ModeReplacement, Text: "goodbye"})
	w.heard(stt.Transcript{Utterance: 1, Mode: stt.ModeFinal, Text: "Hello."})

	s.Equal("Hello. goodbye", w.soFar().Text)
}

func (s *FloorSuite) TestEndDoesNotDeliverEmptySettledWhenPreviousFinalJustLanded() {
	// When an earlier utterance's ModeFinal arrived after utterance 2's voice stopped
	// (setting w.finalAt > stopped and clearing w.settled), end() for utterance 2 must wait
	// for utterance 2's words rather than delivering empty words immediately.
	w := &spoken{utterance: 2, logger: slog.New(slog.DiscardHandler)}
	stopped := time.Now().Add(-50 * time.Millisecond)
	w.mu.Lock()
	w.finalAt = time.Now()
	w.mu.Unlock()

	c2, _ := w.end(2, stopped)
	select {
	case got := <-c2:
		s.Failf("end delivered early with empty settled runs", "got %q", got.Text)
	default:
	}

	w.heard(stt.Transcript{Utterance: 2, Mode: stt.ModeFinal, Text: "Yes"})
	select {
	case got := <-c2:
		s.Equal("Yes", got.Text)
	case <-time.After(time.Second):
		s.Fail("utterance 2 never delivered after run 2 arrived")
	}
}

func (s *FloorSuite) TestVoicedFramesDuringTurnEndingPauseCheckArePreservedAsNextUtterance() {
	// Short speech spoken during the HTTP RTT of a turn-ending pause check must not be
	// dropped when the check returns ended == true.
	gate := make(chan struct{})
	s.server.mu.Lock()
	s.server.decideGate = gate
	s.server.mu.Unlock()

	s.say(300, true)
	s.writes(1, stt.ModeFinal, "Book a flight")
	s.say(220, false)
	s.Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld >= 1
	}, time.Second, 10*time.Millisecond)

	// Caller says a short follow-up during the check's HTTP RTT and stops.
	s.say(120, true)
	close(gate)

	first := s.final()
	s.Equal("Book a flight", first.Text)

	// External STT delivers the follow-up's words; silence after the preserved voiced frames
	// must run utterance 2's pause check rather than dropping the follow-up.
	s.writes(2, stt.ModeFinal, "to Paris")
	s.say(300, false)
	second := s.final()
	s.Equal("to Paris", second.Text)
}

func (s *FloorSuite) TestSteppingAsideCancelsPendingCutWithoutDuplicateFinal() {
	// When the floor steps aside while a cut is active, the pending cut must be cancelled so
	// giveUp cannot later emit a duplicate final after Heard hands transcripts to the caller.
	w := s.transcriber.words
	w.heard(stt.Transcript{Utterance: 1, Mode: stt.ModeReplacement, Text: "pending words"})
	said, _ := w.end(1, time.Now())

	s.transcriber.checked(fmt.Errorf("server down: %w", ErrUnsupported), pauseDeadline(), stt.Participant{ID: "p"})
	s.False(s.transcriber.Active(), "floor should have stepped aside")

	select {
	case got := <-said:
		s.Empty(got.Text, "stepping aside must cancel the pending cut with empty words")
	case <-time.After(time.Second):
		s.Fail("pending cut was not cancelled on step-aside")
	}
}

func (s *FloorSuite) TestStandingStopRetriesWhenExternalSTTRevisesPartial() {
	// Chorus rules Stop at a pause while streaming STT still holds a non-stop partial
	// ("Start."). Overheard rejects "Start.", so the standing stop must stay pending and
	// retry immediately when STT revises the partial to "Stop." — without spamming on
	// duplicate partials or waiting out the 2.5 s policy cap.
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	var attempts []string
	var attemptsMu sync.Mutex
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.rejectOverheard = func(r Ruled) bool {
		attemptsMu.Lock()
		attempts = append(attempts, r.Words)
		attemptsMu.Unlock()
		return r.Words != "Stop."
	}
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "Start.")
	s.say(200, true)
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, 10*time.Millisecond, "rejected early partial must keep the standing stop retryable")

	// Identical partial must not re-invoke Overheard.
	s.writes(1, stt.ModeReplacement, "Start.")
	attemptsMu.Lock()
	s.Equal([]string{"Start."}, attempts)
	attemptsMu.Unlock()

	// Revised partial ("Stop.") must immediately trigger Overheard and report Acted=true once.
	s.writes(1, stt.ModeReplacement, "Stop.")
	s.Eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return len(s.agent.overheard) == 1
	}, 2*time.Second, 10*time.Millisecond, "revised partial must immediately deliver the standing stop")

	s.agent.mu.Lock()
	got := s.agent.overheard[0]
	s.agent.mu.Unlock()
	s.Equal("Stop.", got.Words)
	s.Equal(harness.Stop, got.Ruling.Floor)

	s.transcriber.mu.Lock()
	s.Nil(s.transcriber.pendingStop)
	s.transcriber.mu.Unlock()

	checkedMu.Lock()
	s.Len(checked, 1, "check must be reported exactly once")
	s.True(checked[0].Acted)
	checkedMu.Unlock()
}

func (s *FloorSuite) TestCutOnResumeSettlesEndedTurnBeforeNextUtteranceWordsArrive() {
	// Streaming STT keeps one run open across a brief pause without emitting ModeFinal.
	// When Chorus ends utterance 1 and the caller resumes speaking for resumedCutFrames
	// (160 ms) before STT emits words of utterance 2, utterance 1 must settle immediately on
	// its own words so giveUp cannot later steal the first words of utterance 2.
	s.settles = false
	s.say(300, true)
	s.writes(1, stt.ModeReplacement, "Wait, actually make it super short.")
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseEndedAwaitingWords
	}, 2*time.Second, 10*time.Millisecond, "utterance 1 should be awaiting external STT final")

	// Caller resumes speaking for 160 ms (resumedCutFrames); utterance 1 settles without
	// waiting out finalWait (1 s).
	start := time.Now()
	s.say(int(resumedCutFrames*20), true)
	first := s.final()
	s.Equal("Wait, actually make it super short.", first.Text)
	s.Less(time.Since(start), 500*time.Millisecond, "cut should settle on resume instead of waiting out finalWait")

	// Streaming STT now emits the continued run with the next clause; utterance 2 keeps it intact.
	s.writes(1, stt.ModeFinal, "Wait, actually make it super short. Just one sentence.")
	s.say(260, false)
	second := s.final()
	s.Equal("Just one sentence.", second.Text)
}

func (s *FloorSuite) TestRejectedStandingStopIsDroppedWhenSpeechResumes() {
	// If Overheard rejects an early partial ("Start.") and the caller then resumes speaking
	// (resetting the pause epoch), the stale rejected stop must be dropped and reported
	// Acted=false rather than retried against later unrelated words.
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.rejectOverheard = func(r Ruled) bool { return r.Words == "Start." }
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "Start.")
	s.say(200, true)
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, 10*time.Millisecond, "rejected early partial should park the standing stop")

	// Caller resumes speaking; pause epoch advances and stale rejected stop must be cleared.
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"continue","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	s.server.mu.Unlock()
	s.say(100, true)

	s.transcriber.mu.Lock()
	s.Nil(s.transcriber.pendingStop, "resuming speech must drop previously rejected standing stop")
	s.transcriber.mu.Unlock()

	// Later unrelated words must not trigger the stale rejected stop ruling.
	s.writes(1, stt.ModeReplacement, "Start. actually never mind")
	s.agent.mu.Lock()
	s.Empty(s.agent.overheard, "later words after resume must not be judged by a stale rejected stop")
	s.agent.mu.Unlock()

	checkedMu.Lock()
	s.Require().Len(checked, 1)
	s.False(checked[0].Acted, "dropped rejected stop must report Acted=false once")
	checkedMu.Unlock()
}

func (s *FloorSuite) TestCutOnResumeWithDelayedWordsPreservesWordsForNextUtterance() {
	// If slow external STT has not emitted any words yet when cutOnResume settles utterance 1,
	// utterance 1 closes empty without setting w.spent, so delayed words attach intact to
	// utterance 2 instead of being dropped.
	s.settles = false
	s.say(300, true)
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseEndedAwaitingWords
	}, 2*time.Second, 10*time.Millisecond)

	// Caller resumes speaking before STT has written anything.
	s.say(int(resumedCutFrames*20), true)

	// Wait until utterance 1 finishes empty and the resumed frames carry into utterance 2.
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state != pauseEndedAwaitingWords
	}, 2*time.Second, 10*time.Millisecond)

	s.writes(1, stt.ModeFinal, "delayed words plus follow up")
	s.say(260, false)
	got := s.final()
	s.Equal("delayed words plus follow up", got.Text)
}

func (s *FloorSuite) TestFailoverDuringPauseEndedAwaitingWordsFlushesSettledRuns() {
	// If failover fires while utterance 1 is in pauseEndedAwaitingWords with a settled run and
	// a pending open run, checked() must abort the pause without marking utterance 1 ended in
	// t.sent or resurrecting over.words, unmute playout unconditionally, and let aside() flush
	// the settled run rather than dropping it as "late".
	s.settles = false
	s.agent.mu.Lock()
	s.agent.resumedCh = make(chan struct{}, 4)
	s.agent.mu.Unlock()

	s.say(300, true)
	s.writes(1, stt.ModeFinal, "First sentence.")
	s.writes(2, stt.ModeReplacement, "second part")
	s.say(240, false)

	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseEndedAwaitingWords
	}, 2*time.Second, 10*time.Millisecond)

	s.transcriber.mu.Lock()
	s.transcriber.over.utterance = 1
	s.transcriber.over.words = "stale over words"
	s.transcriber.mu.Unlock()

	p := stt.Participant{ID: "p"}
	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)

	select {
	case <-s.agent.resumedCh:
	case <-time.After(time.Second):
		s.Require().Fail("checked() failover must resume playout even when no stopping entry is parked")
	}

	// Next ProcessAudio enters aside() and flushes the settled run as utterance 1.
	s.say(20, false)
	flushed := s.final()
	s.Equal("First sentence.", flushed.Text)
	s.Equal(int64(1), flushed.Utterance)
}

func (s *FloorSuite) TestFailoverAfterPauseDoneAdvancesUtteranceBeforeAsideFlushes() {
	// If utterance 1 already finished (pauseDone, s.sent.final == 1) before ProcessAudio ran
	// endedOnCheck(), and failover then moves ProcessAudio straight into aside(), aside() must
	// consume endedOnCheck() before flushWords() so settled runs for utterance 2 are not sent
	// with utterance 1 (<= s.sent.final) and dropped.
	s.say(300, true)
	s.writes(1, stt.ModeFinal, "Turn one.")
	s.say(240, false)
	first := s.final()
	s.Equal("Turn one.", first.Text)
	s.Equal(int64(1), first.Utterance)

	// External STT settles a run for utterance 2 before the next ProcessAudio frame runs.
	s.writes(2, stt.ModeFinal, "Turn two.")
	s.transcriber.checked(ErrUnsupported, pauseDeadline(), stt.Participant{ID: "p"})

	s.say(20, false)
	second := s.final()
	s.Equal("Turn two.", second.Text)
	s.Equal(int64(2), second.Utterance)
}

func (s *FloorSuite) TestEmptyUtteranceAtSilenceCapSettlesImmediatelyWithoutStealingNextUtterance() {
	// An utterance with no words written that ends past runLead (e.g. a cough hitting cap)
	// must settle immediately instead of leaving a 1 s zombie cut that binds and finalizes the
	// caller's next utterance mid-sentence.
	stopped := time.Now().Add(-endAfter)
	said, force := s.transcriber.words.end(1, stopped)
	s.False(force)
	select {
	case got := <-said:
		s.Empty(got.Text)
	case <-time.After(100 * time.Millisecond):
		s.Require().Fail("empty utterance past runLead must settle immediately, not wait finalWait")
	}
	s.transcriber.words.mu.Lock()
	cut := s.transcriber.words.cut
	s.transcriber.words.mu.Unlock()
	s.Nil(cut, "no zombie cut may remain to steal the next utterance")
}

func (s *FloorSuite) TestCutOnResumeFiresWhenResumedFramesAccumulatedDuringCheck() {
	// If >= resumedCutFrames voiced frames arrive while check() is in flight (pauseChecking),
	// cutLocked() must settle the open cut immediately without waiting out finalWait or calling
	// Finalize() against the new utterance.
	s.settles = false
	decideGate := make(chan struct{})
	releaseDecide := sync.OnceFunc(func() { close(decideGate) })
	s.T().Cleanup(releaseDecide)
	s.server.mu.Lock()
	s.server.decideGate = decideGate
	s.server.mu.Unlock()

	s.say(300, true)
	s.writes(1, stt.ModeReplacement, "First part.")
	s.say(240, false)

	s.Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld == 1
	}, 2*time.Second, 10*time.Millisecond)

	// Caller resumes speaking for resumedCutFrames + 2 frames while check() is still in flight.
	s.say(int((resumedCutFrames+2)*20), true)

	releaseDecide()
	first := s.final()
	s.Equal("First part.", first.Text)
	s.Zero(s.askedForFinals(), "must not send Finalize() into the already-resumed next utterance")
}

func (s *FloorSuite) TestDuplicateModeFinalOfSettledRunDoesNotEndPendingCutEarly() {
	// When a cut has c.run == 0 (waiting for a new run within runLead), a duplicate or
	// reformatted ModeFinal for a run already in w.settled must not bind c.run and deliver
	// the cut early before run 2's partial arrives.
	synctest.Test(s.T(), func(t *testing.T) {
		w := &spoken{logger: slog.Default(), utterance: 1}
		w.heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: stt.ModeFinal, Utterance: 1, Text: "Hello"})
		time.Sleep(500 * time.Millisecond)

		// stopped is 200ms ago (after w.finalAt, within runLead), so end() opens a cut with c.run == 0.
		said, force := w.end(1, time.Now().Add(-200*time.Millisecond))
		s.False(force)

		// Duplicate/reformatted ModeFinal for already-settled run 1 must not deliver the cut.
		w.heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: stt.ModeFinal, Utterance: 1, Text: "Hello."})
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		select {
		case got := <-said:
			s.Require().Failf("duplicate ModeFinal of settled run delivered cut early", "got=%q", got.Text)
		default:
		}

		// Run 2 arrives and finalizes; both runs are delivered together.
		w.heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: stt.ModeReplacement, Utterance: 2, Text: "world"})
		w.heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: stt.ModeFinal, Utterance: 2, Text: "world."})
		synctest.Wait()
		select {
		case got := <-said:
			s.Equal("Hello. world.", got.Text)
		case <-time.After(time.Second):
			s.Require().Fail("cut did not deliver after run 2 finalized")
		}
	})
}

func (s *FloorSuite) TestRetryStandingStopDoesNotReinsertAfterAgentStopsOrFailover() {
	// retryStandingStop must abandon the rejected stop if the pause left pauseStandingOverAgent
	// (e.g. agent stopped talking or fallback) or the floor stepped aside.
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	s.transcriber.mu.Lock()
	s.transcriber.pause = pause{epoch: 3, state: pauseWaitingNextCheck}
	s.transcriber.mu.Unlock()

	c := pauseCheck{epoch: 3, utterance: 1, participant: stt.Participant{ID: "p"}, asked: time.Now()}
	s.transcriber.retryOrParkStop(s.agent, c.participant, c.utterance, false, c.epoch, c.asked, Ruled{Words: "Start."}, Checked{Utterance: 1}, false)

	s.transcriber.mu.Lock()
	s.Nil(s.transcriber.pendingStop, "must not park stop once pause is no longer pauseStandingOverAgent")
	s.transcriber.mu.Unlock()
	checkedMu.Lock()
	s.Require().Len(checked, 1)
	s.False(checked[0].Acted)
	checkedMu.Unlock()
}

func (s *FloorSuite) TestConsecutiveGiveUpAfterMidWordSplitPreservesNextWords() {
	// Two consecutive giveUps on the same streaming run after a mid-word prefix split
	// ("hello wh" -> "hello what time") must record rawOpen ("hello what time") as spentText
	// so the next word ("is") is not dropped by double-counting "wh" and "what".
	w := s.transcriber.words
	p := stt.Participant{ID: "p"}

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello wh"})
	said1, _ := w.end(1, time.Now())
	w.cutOnResume(1)
	s.Equal("hello wh", (<-said1).Text)

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello what time"})
	said2, _ := w.end(2, time.Now())
	w.cutOnResume(2)
	s.Equal("what time", (<-said2).Text)

	interim, show, _ := w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello what time is"})
	s.True(show)
	s.Equal("is", interim.Text)
}

func (s *FloorSuite) TestRetractedReplacementOnSpentRunClearsOpenPartial() {
	// A non-final ModeReplacement on a spent run that retracts back to spentText (pastWords == "")
	// must clear w.open so the retracted word does not leak into the next utterance.
	w := s.transcriber.words
	p := stt.Participant{ID: "p"}

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello world"})
	said1, _ := w.end(1, time.Now())
	w.cutOnResume(1)
	s.Equal("hello world", (<-said1).Text)

	// STT temporarily hallucinates an extra word then retracts it via ModeReplacement.
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello world noise"})
	s.Equal("noise", w.soFar().Text)
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "hello world"})
	s.Empty(w.soFar().Text, "retracted ModeReplacement must clear stale w.open")
}

func TestPastWords(t *testing.T) {
	cases := []struct{ text, said, want string }{
		{"A table for two.", "a table for two", ""},
		{"A table for 2.", "a table for two", ""},
		{"a table", "a table for two", ""},
		{"A table for two by the window.", "a table for two", "by the window."},
		{"A table for two, by the window.", "a table for two", "by the window."},
		{"What time do you open?", "wh", "What time do you open?"},
		{"What time do you open?", "what", "time do you open?"},
		{"by the window", "", "by the window"},
		{"hello — world", "hello —", "world"},
		{"hello", "hel", "hello"},
		{"hello world", "hello wor", "world"},
		{"I want to check.", "I wanna check", ""},
		{"I want to check my balance.", "I wanna check", "my balance."},
		{"I'll go home", "I will go", "home"},
		{"cannot help you", "can not help", "you"},
		{"two tickets to Porto", "to", "tickets to Porto"},
		{"four five for six", "for", "five for six"},
	}
	for _, test := range cases {
		if got := pastWords(test.text, test.said); got != test.want {
			t.Errorf("pastWords(%q, %q) = %q, want %q", test.text, test.said, got, test.want)
		}
	}
}

func (s *FloorSuite) TestCheckOverParksStopWhenExternalSTTHasNoWordsYetAndDeliversOnFirstPartial() {
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	resumed := make(chan struct{}, 4)
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.resumedCh = resumed
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	// Continuous speech over the agent triggers checkOver before external STT emits any word.
	s.say(400, true)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil && s.transcriber.pendingStop.fromOver
	}, 2*time.Second, 10*time.Millisecond, "checkOver Stop without words must park instead of discarding")
	s.Empty(resumed, "playout must stay muted while checkOver Stop waits for external STT words")
	s.Empty(s.agent.overheardSoFar(), "must not invoke Overheard with empty words")

	s.writes(1, stt.ModeReplacement, "Stop")
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 2*time.Second, 10*time.Millisecond)
	s.Equal("Stop", s.agent.overheardSoFar()[0].Words)
	s.Eventually(func() bool {
		checkedMu.Lock()
		defer checkedMu.Unlock()
		return len(checked) == 1 && checked[0].Acted
	}, 2*time.Second, 10*time.Millisecond)
}

func (s *FloorSuite) TestCheckOverRetriesWhenExternalSTTRevisesEarlyRejectedPartial() {
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.rejectOverheard = func(r Ruled) bool { return r.Words != "Stop." }
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "Start.")
	s.say(400, true)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil && s.transcriber.pendingStop.fromOver
	}, 2*time.Second, 10*time.Millisecond, "rejected checkOver partial must stay retryable")

	s.writes(1, stt.ModeReplacement, "Stop.")
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 2*time.Second, 10*time.Millisecond)
	s.Equal("Stop.", s.agent.overheardSoFar()[0].Words)
	checkedMu.Lock()
	s.Require().Len(checked, 1)
	s.True(checked[0].Acted)
	checkedMu.Unlock()
}

func (s *FloorSuite) TestNewFloorPreservesSpeakerAndLanguageThroughInterimsAndFinals() {
	s.say(400, true)
	s.True(s.transcriber.Heard(stt.Transcript{
		Participant: stt.Participant{ID: "p"},
		Mode:        stt.ModeReplacement,
		Utterance:   1,
		Text:        "Hola",
		Language:    "es",
		Speaker:     "speaker-B",
		Provider:    "stub",
		Model:       "stub-1",
	}))
	interim := next[stt.Transcript](&s.transcribing)
	s.True(interim.Interim)
	s.Equal("es", interim.Language)
	s.Equal("speaker-B", interim.Speaker)

	s.True(s.transcriber.Heard(stt.Transcript{
		Participant: stt.Participant{ID: "p"},
		Mode:        stt.ModeFinal,
		Utterance:   1,
		Text:        "Hola mundo",
		Language:    "es",
		Speaker:     "speaker-B",
		Provider:    "stub",
		Model:       "stub-1",
	}))
	s.say(240, false)
	final := s.final()
	s.Equal("Hola mundo", final.Text)
	s.Equal("es", final.Language)
	s.Equal("speaker-B", final.Speaker)
}

func (s *FloorSuite) TestNewFloorInterimsAreNotFrozenByCodeSwitchingOrContractions() {
	s.say(400, true)
	s.writes(1, stt.ModeReplacement, "four one five")
	first := next[stt.Transcript](&s.transcribing)
	s.Equal("four one five", first.Text)

	s.writes(1, stt.ModeReplacement, "four one five zero")
	second := next[stt.Transcript](&s.transcribing)
	s.Equal("four one five zero", second.Text)

	// ITN contraction has fewer words than shown; external STT interims must not freeze
	// even when arriving back-to-back within the same microsecond.
	s.writes(1, stt.ModeReplacement, "4150")
	third := next[stt.Transcript](&s.transcribing)
	s.Equal("4150", third.Text)

	// Code-switching scripts on external STT must also pass through.
	s.writes(1, stt.ModeReplacement, "4150 東京")
	fourth := next[stt.Transcript](&s.transcribing)
	s.Equal("4150 東京", fourth.Text)
}

func (s *FloorSuite) TestLateModeFinalOfPreemptedRunDoesNotDuplicateIntoNextUtterance() {
	w := s.transcriber.words
	p := stt.Participant{ID: "p"}

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: "first utterance"})
	said, _ := w.end(1, time.Now())

	// Run 2 starts before Run 1 finalizes, delivering Run 1 via "run".
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 2, Text: "second"})
	s.Equal("first utterance", (<-said).Text)

	// Late ModeFinal of Run 1 must be ignored instead of prepended onto Run 2.
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 1, Text: "first utterance."})
	s.Equal("second", w.soFar().Text)

	// When a preempted run is retracted without sending a final, a newer run finalizing
	// clears deliveredRun so a reused run ID in a later turn is accepted normally.
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 2, Text: "second."})
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 3, Text: "third"})
	said3, _ := w.end(2, time.Now())
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 4, Text: "fourth"})
	s.Equal("second. third", (<-said3).Text)
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 4, Text: "fourth."})
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 3, Text: "reused id"})
	s.Equal("fourth. reused id", w.soFar().Text, "reused run ID after newer run finalizes must not be dropped")
}

func (s *FloorSuite) TestUnboundCutSettledOnNewSpeechDoesNotHijackNextUtteranceRun() {
	w := s.transcriber.words
	p := stt.Participant{ID: "p"}

	// Utterance 1 ended with nothing open and an unbound cut (c.run == 0).
	said, force := w.end(1, time.Now())
	s.False(force)

	// New speech begins for Utterance 2 before STT emits run 2.
	w.settleUnboundCutBefore(2)
	s.Equal("", (<-said).Text)

	// Run 2 must stay in Utterance 2 and must not trigger Finalize mid-speech.
	interim, show, force2 := w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 2, Text: "Actually check my balance"})
	s.True(show)
	s.False(force2)
	s.Equal(int64(2), interim.Utterance)
	s.Equal("Actually check my balance", interim.Text)
}

func (s *FloorSuite) TestEmptyNonFinalDoesNotEraseSettledWords() {
	w := s.transcriber.words
	p := stt.Participant{ID: "p"}

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 1, Text: "keep these words"})
	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 1, Text: ""})
	s.Equal("keep these words", w.soFar().Text)
}

func (s *FloorSuite) TestStepAsideFlushesSettledRunsBeforeDisconnectedWithoutMoreAudio() {
	advance := s.stalls()
	for i := range failoverAfter - 1 {
		s.say(600, true)
		s.say(220, false)
		s.answered()
		s.True(s.writes(int64(i+1), stt.ModeFinal, "hello"))
		s.say(40, false)
		s.Equal("hello", s.final().Text)
		advance(failoverWindow / 2)
	}
	s.say(600, true)
	s.True(s.writes(3, stt.ModeFinal, "settled before disconnect"))
	time.Sleep(300 * time.Millisecond)
	s.say(220, false)
	s.answered()
	s.Require().True(s.transcriber.isSteppedAside())

	// Without feeding any more audio frames, the settled final must arrive ahead of Disconnected.
	var sawFinalFirst bool
	for {
		select {
		case ev := <-s.transcriber.Events():
			if tr, ok := ev.(stt.Transcript); ok && tr.Final() && tr.Text == "settled before disconnect" {
				sawFinalFirst = true
			}
			if _, ok := ev.(stt.Disconnected); ok {
				s.True(sawFinalFirst, "settled words must be flushed before stt.Disconnected")
				return
			}
		case <-time.After(2 * time.Second):
			s.Require().Fail("timed out waiting for flushed final and Disconnected")
		}
	}
}

func (s *FloorSuite) TestFloorWaitingWriterCloseTimesOutAndAllowsRetake() {
	s.stepAside()
	var clockMu sync.Mutex
	now := time.Now()
	s.transcriber.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	s.transcriber.mu.Lock()
	s.transcriber.floorMode = floorSteppedAsideReady
	s.transcriber.writerOpen = true
	s.transcriber.mu.Unlock()

	// Quiet past retakeQuiet enters floorWaitingWriterClose and asks external STT to finalize.
	s.say(int(retakeQuiet/time.Millisecond)+40, false)
	s.Equal(1, s.askedForFinals())
	s.True(s.transcriber.isSteppedAside())

	// External STT never emits a final (e.g. retracted empty noise); advancing past finalWait unblocks retake.
	clockMu.Lock()
	now = now.Add(finalWait + 50*time.Millisecond)
	clockMu.Unlock()
	s.say(40, false)
	s.False(s.transcriber.isSteppedAside(), "floor must retake after finalWait instead of wedging in floorWaitingWriterClose")
}

func (s *FloorSuite) TestStepAsideDuringPauseEndedAwaitingWordsDoesNotDropUtteranceOneAsLate() {
	// Utterance 1's cut already delivered (w.utterance == 2) while finish(1) has not yet run,
	// and Utterance 2 already settled a run. Stepping aside must not flush Utterance 2 ahead of
	// Utterance 1 (which would cause t.send to drop Utterance 1 as "late").
	p := stt.Participant{ID: "p"}
	s.writes(1, stt.ModeFinal, "first utterance")
	said, _ := s.transcriber.words.end(1, time.Time{})
	firstWords := <-said
	s.Require().Equal("first utterance", firstWords.Text)
	s.writes(2, stt.ModeFinal, "second utterance")

	firstText := firstWords.Text
	s.transcriber.mu.Lock()
	s.transcriber.pause = pause{
		epoch:       1,
		state:       pauseEndedAwaitingWords,
		participant: p,
		utterance:   1,
		ended:       &Ruled{Check: Check{Ended: true}, Utterance: 1},
		words:       &firstText,
	}
	s.transcriber.mu.Unlock()

	s.transcriber.checked(ErrUnsupported, pauseDeadline(), p)
	// Disconnected must arrive without Utterance 2's final jumping ahead of Utterance 1.
	for {
		select {
		case ev := <-s.transcriber.Events():
			if tr, ok := ev.(stt.Transcript); ok && tr.Final() {
				s.Require().Failf("unexpected final transcript before Disconnected", "got %#v", ev)
			}
			if _, isDisc := ev.(stt.Disconnected); isDisc {
				goto disconnected
			}
		case <-time.After(2 * time.Second):
			s.Require().Fail("timed out waiting for Disconnected")
		}
	}
disconnected:

	// finish(1) still delivers Utterance 1 cleanly, followed by aside() flushing Utterance 2.
	s.transcriber.finish(1)
	first := s.final()
	s.Equal(int64(1), first.Utterance)
	s.Equal("first utterance", first.Text)

	s.say(20, false)
	second := s.final()
	s.Equal(int64(2), second.Utterance)
	s.Equal("second utterance", second.Text)
}

func (s *FloorSuite) TestACutWaitsOutFinalWaitOnItsClockBeforeGivingUp() {
	clock := newFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	s.transcriber.words.setClock(clock)
	s.settles = false
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "a table for two")
	s.say(220, false)
	s.answered()

	clock.Advance(finalWait - time.Millisecond)
	s.Equal(1, clock.activeTimers(), "the cut timer must remain armed until finalWait elapses")
	s.noFinal()

	clock.Advance(time.Millisecond)
	end := s.final()
	s.Equal("a table for two", end.Text)
	s.Zero(clock.activeTimers())
}

func (s *FloorSuite) TestARunArrivingDuringRunLeadResetsTheCutTimerToFinalWait() {
	clock := newFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	w := &spoken{utterance: 1, logger: slog.New(slog.DiscardHandler), clock: clock}
	p := stt.Participant{ID: "p"}

	w.heard(stt.Transcript{Participant: p, Mode: stt.ModeFinal, Utterance: 1, Text: "Two tickets."})
	clock.Advance(runLead)

	// Voice stopped 200ms ago (after w.finalAt, within runLead), so end opens a runLead wait.
	said, force := w.end(1, clock.Now().Add(-200*time.Millisecond))
	s.False(force)

	// A new run begins 300ms into the runLead wait, extending the timer to finalWait from now.
	clock.Advance(300 * time.Millisecond)
	_, _, force = w.heard(stt.Transcript{Participant: p, Mode: stt.ModeReplacement, Utterance: 2, Text: "to Bilbao"})
	s.True(force)

	// Passing the original runLead deadline must not give up; finalWait from run 2's arrival does.
	clock.Advance(finalWait - time.Millisecond)
	select {
	case got := <-said:
		s.Require().Failf("cut gave up before finalWait after run 2 began", "got=%q", got.Text)
	default:
	}

	clock.Advance(time.Millisecond)
	select {
	case got := <-said:
		s.Equal("Two tickets. to Bilbao", got.Text)
	default:
		s.Require().Fail("cut did not give up once finalWait elapsed")
	}
}

func (s *FloorSuite) TestClosingTheFloorStopsAPendingCutTimer() {
	clock := newFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	s.transcriber.words.setClock(clock)
	s.settles = false
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "a table for two")
	s.say(220, false)
	s.answered()
	s.Require().Equal(1, clock.activeTimers())

	s.Require().NoError(s.transcriber.Close())
	s.Zero(clock.activeTimers(), "Close must stop any pending cut timer")
	clock.Advance(2 * finalWait)
}
