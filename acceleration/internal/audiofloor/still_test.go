package audiofloor

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// holding sends ms of frames, voiced or quiet, 20 ms at a time, each once the checks asked by the
// one before have answered, so that a check's answer comes at the frame it was asked at, as it
// nearly does on a call, where a frame takes 20 ms and a check about as long. A check that ended
// the turn has its final sent off its own goroutine (await, settle): idle waits for that goroutine,
// so the next frame comes after the final, or after the turn ended with nothing sent, however long
// the goroutine takes to be run. It returns the final, if one came, and how far into the frames it
// came.
func (s *transcribing) holding(ms int, voiced bool) (stt.Transcript, time.Duration, bool) {
	s.T().Helper()
	for sent := 0; sent < ms; sent += 20 {
		s.say(20, voiced)
		s.Eventually(func() bool {
			s.transcriber.mu.Lock()
			out := s.transcriber.still.inFlight || s.transcriber.pause.state == pauseChecking
			s.transcriber.mu.Unlock()
			return !out
		}, 5*time.Second, time.Millisecond)
		s.idle()
		for {
			select {
			case event := <-s.transcriber.Events():
				if said, ok := event.(stt.Transcript); ok && said.Final() {
					return said, time.Duration(sent+20) * time.Millisecond, true
				}
				continue
			default:
			}
			break
		}
	}
	return stt.Transcript{}, 0, false
}

// A held check that fails waits the policy's interval (every) before another is asked rather
// than hammering the server on every voiced frame.
func (s *PausesSuite) TestAFailedHeldCheckWaitsBeforeTryingAgain() {
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	attempts := func() int {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return len(s.server.decidesAt)
	}
	_, _, ended := s.holding(int(stillFor/time.Millisecond)+40, true)
	s.Require().False(ended, "a failed held check ends nothing")
	s.Require().Equal(1, attempts(), "first held check fires once words have held still for stillFor")

	// Inside the policy's interval (300 ms), voiced frames must not re-fire a failed held check.
	_, _, ended = s.holding(240, true)
	s.Require().False(ended)
	s.Equal(1, attempts(), "a failed held check waits the policy interval before trying again")

	// Past the interval, another held check is tried.
	_, _, ended = s.holding(100, true)
	s.Require().False(ended)
	s.Equal(2, attempts(), "a failed held check retries once the policy interval has passed")
}

// freeChecks counts the decisions the server was asked for with the floor free, held checks and
// pauses' checks.
func (s *PausesSuite) freeChecks() int {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	decisions := 0
	for _, turn := range s.server.turns {
		if !turn.Speaking {
			decisions++
		}
	}
	return decisions
}

// A caller who finishes in a room that keeps the speech gate voiced, a TV or a street, never
// pauses: the policy's checks, counted from the voice's last frame, never begin. Their words hold
// still, and once they have for stillFor, the gate voiced all the while, a held check ends the turn
// on its own ruling, as the cap would, though the model is unsure in the room (p_eot under every
// bar). The turn ends once the words have held still for stillFor, and not before.
func (s *PausesSuite) TestANoisyWordlessTailEndsTheTurnWithinTheBound() {
	s.ending(0.3)
	ends := testutil.ToFloat64(stillEnds)
	s.writes(1, stt.ModeReplacement, "Two tickets")
	_, _, ended := s.holding(1000, true)
	s.Require().False(ended, "not while the caller talks")
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	_, _, ended = s.holding(600, true)
	s.Require().False(ended, "not before the words held still for stillFor")

	// The caller has finished; the room holds the gate open, and the transcriber writes nothing more.
	final, after, ended := s.holding(2000, true)
	s.Require().True(ended, "the turn ends though the gate never heard a pause")
	s.Equal("Two tickets to Bilbao, please.", final.Text)
	s.LessOrEqual(600*time.Millisecond+after, stillFor+400*time.Millisecond, "within the bound of the caller's last word")
	s.GreaterOrEqual(600*time.Millisecond+after, stillFor, "not before the words held still for stillFor")
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1)
	s.True(rulings[0].Ended)
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, rulings[0].Ruling, "the model's own ruling, as at the cap")
	s.Equal(final.Text, rulings[0].Words)
	s.Less(rulings[0].Paused, s.firstCheck(), "no pause the gate heard")
	s.Equal(ends+1, testutil.ToFloat64(stillEnds))

	// The utterance is over: the room after it is the next one, which has no words and ends nothing,
	// so that a caller who begins as it would have ended keeps their first word.
	_, _, ended = s.holding(3000, true)
	s.False(ended, "words that are none end nothing")
	s.Equal(ends+1, testutil.ToFloat64(stillEnds), "words that are none end nothing")
}

// A caller who talks on, their words changing, is not cut however long the gate stays voiced:
// no held check is asked while the words grow. Their pause ends the turn as ever.
func (s *PausesSuite) TestACallerStillSpeakingIsNotCut() {
	said := []string{"I'd like"}
	for _, word := range strings.Fields("to book two tickets on the morning crossing to Bilbao on Friday for me and my wife") {
		s.writes(1, stt.ModeReplacement, strings.Join(said, " "))
		_, _, ended := s.holding(400, true)
		s.Require().False(ended, "cut while still talking at %q", strings.Join(said, " "))
		said = append(said, word)
	}
	s.Zero(s.freeChecks(), "no held check asked while words keep changing")

	s.writes(1, stt.ModeFinal, strings.Join(said[:len(said)-1], " "))
	final, _, ended := s.holding(400, false)
	s.Require().True(ended, "their pause ends the turn")
	s.Equal(strings.Join(said[:len(said)-1], " "), final.Text)
	s.GreaterOrEqual(s.agent.rulings()[0].Paused, s.firstCheck(), "ended by the pause's check")
}

// A slow dictation on a quiet line, a digit voiced for 300 ms and 1.4 s of quiet after it, the
// model waiting on each pause, is as it was: each pause's checks rule on it, nothing is asked
// while the gate is voiced, and the turn ends at the cap of the pause after the last digit.
func (s *PausesSuite) TestASlowDictationStaysAsItWas() {
	s.ending(0.1)
	digits := strings.Fields("four one two two")
	for i := range digits {
		s.writes(int64(i+1), stt.ModeFinal, digits[i])
		_, _, ended := s.holding(300, true)
		s.Require().False(ended)
		if i < len(digits)-1 {
			_, _, ended = s.holding(1400, false)
			s.Require().False(ended, "the model waits on the pause after %q", digits[i])
		}
	}
	final, after, ended := s.holding(3000, false)
	s.Require().True(ended)
	s.Equal("four one two two", final.Text)
	_, _, cap := s.transcriber.checkTimes()
	s.GreaterOrEqual(after, cap, "at the cap")
}

// Coughs in a pause on a quiet line, words unchanged, are no room holding the gate: voiced for less
// than half the time the words have held still, they end nothing and have nothing asked, and the
// pauses' checks rule as they did, the turn ending at the cap of the pause after the last cough.
func (s *PausesSuite) TestCoughsInAQuietPauseEndNothing() {
	s.ending(0.1)
	_, _, ended := s.holding(1000, true)
	s.Require().False(ended)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	for range 2 {
		_, _, ended = s.holding(600, false)
		s.Require().False(ended, "the model waits")
		_, _, ended = s.holding(300, true)
		s.Require().False(ended, "a cough ends nothing")
	}
	final, after, ended := s.holding(3000, false)
	s.Require().True(ended)
	_, _, cap := s.transcriber.checkTimes()
	s.GreaterOrEqual(after, cap, "at the cap of the last pause")
	s.Equal("Two tickets to Bilbao, please.", final.Text)
}

// Over the agent nothing is held: a caller voiced over it is the checks over the agent's to ask
// about, however long their words hold still.
func (s *PausesSuite) TestNothingIsHeldOverTheAgent() {
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.decision = `{"answer":"continue","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	s.server.mu.Unlock()
	s.writes(1, stt.ModeReplacement, "uh huh")
	_, _, ended := s.holding(4000, true)
	s.False(ended)
	s.Zero(s.freeChecks(), "nothing asked with the floor free")
}

// A session no agent of the app's asks for (neutralAgent) has nothing held.
func (s *PausesSuite) TestNothingIsHeldForATranscriberOfItsOwn() {
	s.transcriber.AskOnPauses(neutralAgent{hearer: NewHearer(s.client, EndOfTurn{}, slog.New(slog.DiscardHandler))})
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	_, _, ended := s.holding(4000, true)
	s.False(ended)
	s.Zero(s.freeChecks())
}

// An agent whose point lets a caller who has finished wait longer than stillFor has the words hold
// still that long: 1.4 s under the point fitted to 1400 ms.
func (s *PausesSuite) TestTheWordsHoldStillAsLongAsTheAgentsPointWaits() {
	s.agent.hearer = NewHearer(s.client, EndOfTurn{MaxWaitMs: 1400}, slog.New(slog.DiscardHandler))
	s.ending(0.3)
	// First pause check resolves stillBound from the agent's 1400 ms point.
	s.writes(1, stt.ModeReplacement, "Two tickets")
	_, _, ended := s.holding(300, true)
	s.Require().False(ended)
	_, _, ended = s.holding(240, false)
	s.Require().False(ended)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	final, after, ended := s.holding(4000, true)
	s.Require().True(ended)
	s.Equal("Two tickets to Bilbao, please.", final.Text)
	s.GreaterOrEqual(after, 1400*time.Millisecond-100*time.Millisecond, "the words held still for the point's wait")
}

func (s *PausesSuite) firstCheck() time.Duration {
	first, _, _ := s.transcriber.checkTimes()
	return first
}

// Resuming speech after a checked pause must reset the still-words clock; otherwise a
// 350-450 ms thinking pause followed by new speech trips checkHeld before STT emits the
// new words, cutting the caller off mid-sentence even when Chorus returns wait.
func (s *FloorSuite) TestResumingAfterCheckedPauseDoesNotTripCheckHeldMidPhrase() {
	s.ending(0.01)
	s.writes(1, stt.ModeReplacement, "What I actually wanted to ask was")
	_, _, ended := s.holding(600, true)
	s.Require().False(ended)

	// Thinking pause long enough for a pause check (which returns wait at p_eot=0.01).
	_, _, ended = s.holding(400, false)
	s.Require().False(ended, "pause check returned wait")

	// Caller resumes speaking; STT takes ~400 ms before emitting the next word.
	// Elapsed since last word is 1400 ms (> stillFor) with >50% voiced, but checkHeld
	// must NOT fire right after resuming from a checked pause.
	_, _, ended = s.holding(400, true)
	s.Require().False(ended, "resuming speech after a checked pause must not end the turn mid-phrase")
}

func (s *FloorSuite) TestHeldCheckDoesNotAdvanceStillClockWhileAgentSpeaks() {
	// Words written by external STT while the agent is speaking must not advance stillWords
	// in NewFloor; otherwise the turn ends immediately as soon as the agent goes quiet.
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.mu.Unlock()
	s.ending(0.01)
	s.writes(1, stt.ModeReplacement, "uh huh")
	_, _, ended := s.holding(1400, true)
	s.Require().False(ended, "must not end while agent is speaking")

	// Agent finishes speaking; the still clock must start fresh rather than firing immediately.
	s.agent.mu.Lock()
	s.agent.speaking = false
	s.agent.mu.Unlock()
	_, _, ended = s.holding(200, true)
	s.Require().False(ended, "must not end immediately after agent stops speaking on words from while it spoke")
}

// newUtteranceLocked must invalidate t.still so a stale checkHeld from an ended utterance
// cannot fire during quiet frames and rewind t.start/t.ended or emit a duplicate ruling.
func (s *PausesSuite) TestNewUtteranceInvalidatesStaleCheckHeld() {
	s.transcriber.mu.Lock()
	s.transcriber.still = stillWords{utterance: 1, inFlight: true}
	s.transcriber.newUtteranceLocked()
	utterance, inFlight := s.transcriber.still.utterance, s.transcriber.still.inFlight
	s.transcriber.mu.Unlock()
	s.Zero(utterance, "newUtteranceLocked must clear still.utterance")
	s.False(inFlight, "newUtteranceLocked must clear still.inFlight")
}

// If the agent starts speaking while checkHeld is in flight, checkHeld must not commit a
// free-floor turn end over the agent.
func (s *PausesSuite) TestCheckHeldDoesNotEndTurnIfAgentStartedSpeakingInFlight() {
	s.ending(0.3)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")

	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	s.T().Cleanup(release)
	s.server.mu.Lock()
	s.server.decideGate = gate
	s.server.mu.Unlock()

	// Trigger checkHeld and wait until the server has received the decision request and parked
	// on decideGate (proving checkHeld passed its initial turn.Speaking guard).
	for range 80 {
		s.say(20, true)
		s.server.mu.Lock()
		reached := s.server.decideHeld > 0
		s.server.mu.Unlock()
		if reached {
			break
		}
	}
	s.Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld > 0
	}, 2*time.Second, time.Millisecond, "checkHeld must reach decideGate before agent starts speaking")
	s.agent.speaks(true)
	release()
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return !s.transcriber.still.inFlight
	}, 2*time.Second, time.Millisecond)

	s.Empty(s.agent.rulings(), "checkHeld must not end turn once agent started speaking")
}

// Room noise arriving while checkHeld is in flight must not be copied into resumedTalked as
// a phantom next utterance that skips Finalize or triggers PausePlayout.
func (s *FloorSuite) TestCheckHeldDoesNotCopyRoomNoiseIntoNextUtterance() {
	s.ending(0.99)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	s.T().Cleanup(release)
	s.server.mu.Lock()
	s.server.decideGate = gate
	s.server.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao")
	// Advance until checkHeld fires while room noise holds VAD voiced.
	for range 80 {
		s.say(20, true)
		s.transcriber.mu.Lock()
		inFlight := s.transcriber.still.inFlight
		s.transcriber.mu.Unlock()
		if inFlight {
			break
		}
	}
	s.Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld == 1
	}, 2*time.Second, time.Millisecond)

	// Feed >= resumedCutFrames of room noise while checkHeld is in flight.
	s.say(int((resumedCutFrames+2)*20), true)
	release()

	// checkHeld must still ask external STT for its final (not skip Finalize via cutOnResume).
	s.Eventually(func() bool { return s.askedForFinals() == 1 }, 2*time.Second, 10*time.Millisecond)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.Equal("Two tickets to Bilbao, please.", s.final().Text)

	s.transcriber.mu.Lock()
	resumedTalked := s.transcriber.pause.resumedTalked
	s.transcriber.mu.Unlock()
	s.Zero(resumedTalked, "room noise during checkHeld must not seed resumedTalked for a phantom Utterance 2")
}
