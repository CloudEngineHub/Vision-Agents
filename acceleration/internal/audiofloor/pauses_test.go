package audiofloor

import (
	"bytes"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/parallel"
)

// asking is an agent that has its transcriber ask about each pause, ending turns by hearer's
// choice of a point.
type asking struct {
	hearer   *Hearer
	mu       sync.Mutex
	speaking bool
	// gaveWay says the agent has given the floor up over what it is saying, and heard that the
	// caller had heard it when they began: unset, they began before it could be heard.
	gaveWay bool
	heard   bool
	asked   int
	ruled   []Ruled
	// overheard are the rulings over the agent handed over at once.
	overheard []Ruled
	// hearing counts the times the agent was told the caller is in an utterance.
	hearing int
	// reply is the turn the agent is saying, which a ruling to stop over it ends.
	reply string
	// onSpeaking, when set, runs once when Speaking() is polled.
	onSpeaking func()
	// rejectOverheard, when set, decides whether Overheard rejects a ruling (e.g. an early
	// streaming partial not yet taking the floor) and returns false.
	rejectOverheard func(Ruled) bool
	// preSpeculated records pre-EOT texts handed to PreSpeculate, and preCancelled counts
	// CancelPreSpeculate calls.
	preSpeculated []string
	preCancelled  int
	// pausedCh and resumedCh record PlayoutPauser lifecycle signals in tests.
	pausedCh  chan struct{}
	resumedCh chan struct{}
}

func (a *asking) PausePlayout(string) {
	a.mu.Lock()
	speaking, ch := a.speaking, a.pausedCh
	a.mu.Unlock()
	if !speaking || ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *asking) ResumePlayout(string) {
	a.mu.Lock()
	ch := a.resumedCh
	a.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (a *asking) PreSpeculate(_ stt.Participant, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.preSpeculated = append(a.preSpeculated, text)
}

func (a *asking) CancelPreSpeculate(stt.Participant) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.preCancelled++
}

func (a *asking) preSpecs() ([]string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.preSpeculated...), a.preCancelled
}

func (a *asking) Hearing(stt.Participant) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hearing++
}

func (a *asking) heardSoFar() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hearing
}

func (a *asking) Hearer() *Hearer { return a.hearer }

func (a *asking) Speaking() bool {
	a.mu.Lock()
	speaking, hook := a.speaking, a.onSpeaking
	a.onSpeaking = nil
	a.mu.Unlock()
	if hook != nil {
		hook()
	}
	return speaking
}

func (a *asking) Overheard(_ stt.Participant, ruled Ruled) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rejectOverheard != nil && a.rejectOverheard(ruled) {
		return false
	}
	a.overheard = append(a.overheard, ruled)
	a.reply = ""
	return true
}

func (a *asking) GivenWay() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gaveWay
}

func (a *asking) HeardBefore(time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.heard
}

// givesWay has the agent give the floor up over what it is saying, as on a shortening.
func (a *asking) givesWay() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gaveWay = true
}

// heardIt has the caller begin over the agent, having heard it.
func (a *asking) heardIt() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.heard = true
}

func (a *asking) overheardSoFar() []Ruled {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Ruled(nil), a.overheard...)
}

// speaks has the agent talking, or not.
func (a *asking) speaks(speaking bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.speaking = speaking
}

func (a *asking) Moment(stt.Participant) harness.FlowTurn {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	return harness.FlowTurn{Instructions: "You book ferry crossings.", Speaking: a.speaking, Reply: "Your crossing is", ReplyID: a.reply}
}

func (a *asking) Ruled(_ stt.Participant, ruled Ruled) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ruled = append(a.ruled, ruled)
}

func (a *asking) rulings() []Ruled {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Ruled(nil), a.ruled...)
}

// PausesSuite is a transcriber whose agent has it ask about each pause.
type PausesSuite struct {
	transcribing
	agent *asking
}

func TestPausesSuite(t *testing.T) {
	parallel.RunParallelSuite(t, 4, func(int) *PausesSuite { return new(PausesSuite) })
}

func (s *PausesSuite) SequentialTests() map[string]bool {
	return map[string]bool{
		"TestACheckOverTheAgentHasTheDeploymentsWait":                true,
		"TestACheckOverTheAgentPastTheWaitIsADeadlineMissed":         true,
		"TestANoisyWordlessTailEndsTheTurnWithinTheBound":            true,
		"TestAPausesCheckKeepsItsOwnDeadline":                        true,
		"TestARetryAfterHoldsTheChecksOverTheAgentButNotThePauses":   true,
		"TestStaleOutOfOrderPauseCheckDoesNotCorruptNewerPauseInARow": true,
	}
}

func (s *PausesSuite) SetupTest() {
	s.transcribing.SetupTest()
	s.agent = &asking{hearer: NewHearer(s.client, EndOfTurn{}, slog.New(slog.DiscardHandler))}
	s.transcriber.AskOnPauses(s.agent)
	s.ending(0.999)
}

// ending has the server answer p_eot, with the floor free, and a ruling to respond.
func (s *PausesSuite) ending(pEOT float64) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.server.decision = fmt.Sprintf(`{"answer":"respond","answer_probability":%v,"p_eot":%v,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"continue"}}`, pEOT, pEOT)
}

// sendsPCM reopens the floor to send PCM, which takes a tenth of the time Opus does to encode under -race.
// A test that holds a check while it sends seconds of frames needs this, since the check gives up after a second.
func (s *PausesSuite) sendsPCM() {
	s.client.format = PCM
	s.reopen(time.Now)
	s.transcriber.AskOnPauses(s.agent)
}

// counts are the server's decisions, those that wrote words too, and its transcripts.
func (s *PausesSuite) counts() (decisions, withWords, transcripts int) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	return len(s.server.turns), s.server.withWords, len(s.server.audio) - len(s.server.turns)
}

// Languages are an add-on: an agent that names none is registered with none, not a guess,
// and its pauses are asked about all the same.
func (s *PausesSuite) TestAnAgentWithNoLanguagesIsAskedAboutAsIs() {
	s.languages = nil
	s.reopen(time.Now)
	s.transcriber.AskOnPauses(s.agent)
	s.ending(0.999)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Duas passagens para Bilbau, por favor.")
	s.say(220, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Duas passagens para Bilbau, por favor.", end.Text)
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1, "the pause was asked about")
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, rulings[0].Ruling)
	decisions, withWords, _ := s.counts()
	s.Equal([2]int{1, 0}, [2]int{decisions, withWords})
	s.Require().NotEmpty(s.server.registered)
	s.Nil(s.server.registered[len(s.server.registered)-1].Languages, "registered with no languages, none invented")
}

// The first check of a pause, at the policy's first check counted from the voice's last
// frame, asks for the decision alone. A turn it ends goes out as one final, its ruling handed
// over first.
func (s *PausesSuite) TestAPauseIsOneRequestAndItsWordsTheFinal() {
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(160, false)
	decisions, _, _ := s.counts()
	s.Zero(decisions, "not before the first check")
	s.say(60, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1, "handed over before the final")
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, rulings[0].Ruling)
	s.Equal("Two tickets to Bilbao, please.", rulings[0].Words)
	s.InDelta(float64(200), float64(rulings[0].Paused.Milliseconds()), 40, "asked 200 ms after the voice")
	s.True(rulings[0].Ended)
	s.InDelta(end.AudioDurationMs, rulings[0].AudioMs, 1, "the ruling says what audio its words are of, as the final does")
	s.Equal(end.ProcessingTimeMs, rulings[0].WordsMs)
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{1, 0, 0}, [3]int{decisions, withWords, transcripts})
	s.InDelta(float64(300+1000+200)*SampleRate/1000-104, float64(s.requests()[0]), float64(2*frameSamples), "the whole utterance")
	s.Equal("en,pt-BR", s.server.registered[0].Languages[0]+","+s.server.registered[0].Languages[1], "the callers' languages")

	s.say(4000, false)
	s.noFinal()
	decisions, _, _ = s.counts()
	s.Equal(1, decisions, "an ended utterance is asked about no more")
}

func (s *PausesSuite) TestAPauseCheckAboveTheSoftBarStartsPreSpeculationAndCancelsOnResume() {
	s.ending(0.70)
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()

	s.Eventually(func() bool {
		specs, _ := s.agent.preSpecs()
		return len(specs) == 1
	}, 2*time.Second, 10*time.Millisecond, "soft p_eot with words in hand starts pre-EOT speculation")

	specs, cancelled := s.agent.preSpecs()
	s.Require().Equal([]string{"Two tickets to Bilbao, please."}, specs)
	s.Zero(cancelled)
	s.Empty(s.agent.rulings(), "turn has not reached the official end-of-turn bar yet")

	// Caller resumes speaking: pre-EOT speculation is cancelled.
	s.say(100, true)
	_, cancelled = s.agent.preSpecs()
	s.Equal(1, cancelled, "resuming speech cancels pre-EOT speculation")
}

func (s *PausesSuite) TestAPauseCheckBelowTheSoftBarDoesNotStartPreSpeculation() {
	s.ending(0.40)
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()
	s.say(40, false)

	specs, cancelled := s.agent.preSpecs()
	s.Empty(specs, "p_eot below the soft bar must not pre-speculate")
	s.Zero(cancelled)
}

// A check over the agent is about the reply it was asked over, which its stop ends: it is
// reported with that reply's turn though the agent is on none by then, every option's
// probability, and that it was acted on.
func (s *PausesSuite) TestACheckOverTheAgentIsReportedForTheReplyItStopped() {
	var mu sync.Mutex
	var reported []Checked
	s.agent.hearer.OnCheck(func(c Checked) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, c)
	})
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "No, no, stop.")
	s.True(next[stt.Transcript](&s.transcribing).Interim)

	s.agent.mu.Lock()
	s.agent.speaking, s.agent.reply = true, "turn-7"
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.decision = `{"answer":"stop","answer_probability":0.9,"decide_ms":1,"options":[{"name":"stop","p":0.9},` +
		`{"name":"shorten","p":0.06},{"name":"continue","p":0.03},{"name":"ignore","p":0.01}],"ruling":{"disposition":"wait","floor":"stop"}}`
	s.server.mu.Unlock()
	s.say(120, true)
	s.Require().Eventually(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reported) == 1
	}, 5*time.Second, time.Millisecond)

	mu.Lock()
	checked := reported[0]
	mu.Unlock()
	s.Equal("turn-7", checked.Turn, "the reply it stopped, as it was when asked")
	s.agent.mu.Lock()
	s.Empty(s.agent.reply, "the agent had given that reply up by the time the check was reported")
	s.agent.mu.Unlock()
	s.True(checked.OverAgent)
	s.True(checked.Acted, "its stop was handed to the agent")
	s.Zero(checked.Paused)
	s.Equal([]Option{{Name: "stop", P: 0.9}, {Name: "shorten", P: 0.06}, {Name: "continue", P: 0.03}, {Name: "ignore", P: 0.01}},
		checked.Answer.Options)
	s.Positive(checked.Latency)
}

// Over the agent, a caller voiced for overAfter is asked about without waiting for a pause,
// then every interval while they talk on and the agent speaks: a ruling to stop is handed over
// at once with the other transcriber's words (Overheard), and the utterance goes on, to end at
// a pause as ever. With the agent quiet nothing is asked until a pause.
func (s *PausesSuite) TestACallerTalkingOverTheAgentIsAskedAboutWithoutAPause() {
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "No, no, stop.")
	first := next[stt.Transcript](&s.transcribing)
	s.True(first.Interim)
	decisions, _, _ := s.counts()
	s.Zero(decisions, "nothing asked while the agent is quiet and the caller talks on")

	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.decision = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	s.server.mu.Unlock()
	s.say(120, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 5*time.Second, time.Millisecond,
		"asked within overPoll of the agent speaking: the caller has been voiced for overAfter")
	ruled := s.agent.overheardSoFar()[0]
	s.True(ruled.Overheard)
	s.True(ruled.Speaking)
	s.Equal(harness.Stop, ruled.Ruling.Floor)
	s.Equal("No, no, stop.", ruled.Words)
	s.InDelta(float64(300+1100), ruled.AudioMs, 40, "the utterance so far")
	s.InDelta(ruled.AudioMs-float64(preroll.Milliseconds()), float64(time.Since(ruled.Began).Milliseconds()), 100,
		"the caller began at the utterance's first voiced frame, as long before the check as the utterance so far less its preroll")
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{1, 0, 0}, [3]int{decisions, withWords, transcripts})

	s.say(220, true)
	s.noFinal()
	s.Len(s.agent.overheardSoFar(), 1, "not before the interval")
	s.say(100, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 2 }, 5*time.Second, time.Millisecond, "asked again after the interval")
	s.say(300, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 3 }, 5*time.Second, time.Millisecond)

	s.agent.speaks(false)
	s.ending(0.999)
	s.writes(1, stt.ModeFinal, "No, no, stop.")
	s.say(220, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance, "the utterance went on through the checks over the agent, and ended at its pause")
	s.Len(s.agent.rulings(), 1)
}

// The agent is told the caller is in an utterance every interval while it lasts, voiced or in
// a pause the model is waiting on, whether or not any words have been written of it. Once the
// utterance has ended it is told nothing.
func (s *PausesSuite) TestTheAgentIsToldTheCallerIsTalkingUntilTheTurnEnds() {
	s.ending(0.1)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	voiced := s.agent.heardSoFar()
	s.GreaterOrEqual(voiced, 3, "told while the caller talked")
	s.say(900, false)
	s.Greater(s.agent.heardSoFar(), voiced, "told while the model waited on the pause")
	s.ending(0.999)
	if _, _, ended := s.holding(600, false); !ended {
		_ = s.final()
	}
	told := s.agent.heardSoFar()
	s.say(2000, false)
	s.Equal(told, s.agent.heardSoFar(), "told nothing once the turn had ended")
}

// An utterance a check over the agent stopped it in goes on, uncut, and ends by the free
// floor's end-of-turn policy like any other once the agent has stopped: a pause whose words are
// the stop's alone and which the model waits on ("No, [pause] Porto.") does not end it, and the
// words after the pause are the same utterance's.
func (s *PausesSuite) TestAnUtteranceThatStoppedTheAgentEndsByThePolicy() {
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.decision = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	s.server.mu.Unlock()
	s.writes(1, stt.ModeReplacement, "No.")
	s.say(400, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 5*time.Second, time.Millisecond, "the stop was never asked about")
	s.agent.speaks(false)
	s.ending(0.17)
	s.say(400, false)
	s.noFinal()
	s.writes(1, stt.ModeFinal, "No, Porto.")
	s.say(600, true)
	s.ending(0.999)
	s.say(300, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance, "one utterance, through the pause the model waited on")
	s.Equal("No, Porto.", end.Text)
}

// A check over the agent that answers once its utterance has ended, a pause check over the
// agent having ended it with a ruling of its own, is about an utterance that is over: it is not
// acted on, and the final's ruling is the one that stands.
func (s *PausesSuite) TestACheckOverTheAgentAnsweredAfterItsUtteranceEndedIsNotActedOn() {
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	// Late, and inside the 250 ms a check over the agent has.
	s.server.unfinishedAfter = 200 * time.Millisecond
	s.server.mu.Unlock()
	s.writes(1, stt.ModeFinal, "Don't stop.")
	s.say(400, true)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.over.inFlight
	}, 5*time.Second, time.Millisecond, "the caller was never asked about over the agent")
	// The agent is quiet by the pause, which ends the utterance by its bars.
	s.agent.speaks(false)
	s.say(220, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return !s.transcriber.over.inFlight
	}, 5*time.Second, time.Millisecond, "the check over the agent never answered")
	s.Empty(s.agent.overheardSoFar(), "a check about an utterance that has ended is not acted on")
	s.Len(s.agent.rulings(), 1)
	s.noFinal()
}

// A check still out when speech resumes is waited for, the model having been asked about the
// pause as it was: a ruling that ended the turn stands, the final goes out with its words,
// and the speech is the next utterance's; one that did not ends the pause as speech does,
// and the next pause is asked about afresh.
func (s *PausesSuite) TestACheckOutWhenSpeechResumesIsWaitedFor() {
	s.server.mu.Lock()
	s.server.decideAfter = 150 * time.Millisecond
	s.server.mu.Unlock()
	s.ending(0.1)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.say(400, true)
	s.answered()
	s.say(220, false)
	s.answered()
	decisions, withWords, _ := s.counts()
	s.Equal([2]int{2, 0}, [2]int{decisions, withWords}, "the next pause is asked about afresh")

	s.ending(0.999)
	s.say(400, true)
	s.say(220, false)
	s.say(400, true)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance, "the ruling that ended the turn stands, though the caller went on before it came")
	s.writes(2, stt.ModeFinal, "Tomorrow morning.")
	s.say(400, true)
	s.say(220, false)
	again := s.final()
	s.Equal(int64(2), again.Utterance, "the speech that resumed is the next utterance")
}

// A turn a check ended is over whatever comes next. Speech that resumes before its words are
// settled, the caller going on or somebody else in the room, is the next utterance's: the
// final goes out with the words when they settle, rather than being thrown away with the pause.
func (s *PausesSuite) TestATurnACheckEndedIsOverThoughSpeechResumesBeforeItsWords() {
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao")
	s.say(220, false)
	s.answered()
	// Speech resumes briefly (< resumedCutFrames) before external STT settles run 1.
	s.say(120, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Len(s.agent.rulings(), 1, "the ruling handed over")

	s.writes(2, stt.ModeFinal, "Morning crossing.")
	s.say(800, true)
	s.say(220, false)
	again := s.final()
	s.Equal(stt.ModeFinal, again.Mode)
	s.Equal(int64(2), again.Utterance, "the speech that resumed is the next utterance")
	decisions, withWords, _ := s.counts()
	s.Equal([2]int{2, 0}, [2]int{decisions, withWords})
}

// A pause the model waits on is asked about again every interval, for the decision alone,
// and the turn it ends goes out with the other transcriber's words.
func (s *PausesSuite) TestAPauseTheModelWaitsOnIsAskedAgainForTheDecisionAlone() {
	s.ending(0.5)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()
	s.noFinal()
	s.ending(0.999)
	s.say(200, false)
	s.noFinal()
	s.say(120, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.InDelta(500, float64(s.agent.rulings()[0].Paused.Milliseconds()), 40, "the second check, 300 ms after the first")
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{2, 0, 0}, [3]int{decisions, withWords, transcripts})
}

// The session's choice of a point reads each check: a point that asks for two checks in a
// row ends the turn on the second, 300 ms after the first.
func (s *PausesSuite) TestTheSessionsPointReadsEachCheck() {
	s.agent.hearer = NewHearer(s.client, EndOfTurn{MaxWaitMs: 1400}, slog.New(slog.DiscardHandler))
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()
	s.noFinal()
	s.say(320, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	ruled := s.agent.rulings()[0]
	s.Equal("max_wait_ms:1400", ruled.Ending.Name)
	s.Equal(2, ruled.InARow)
	s.InDelta(500, float64(ruled.Paused.Milliseconds()), 40)
	decisions, withWords, _ := s.counts()
	s.Equal([2]int{2, 0}, [2]int{decisions, withWords})
}

// A check is asked once the one before has answered, so a slow answer makes the next check
// late. It is still the one after the last: a point of two checks in a row ends the turn on
// it, rather than at the cap.
func (s *PausesSuite) TestACheckAfterASlowAnswerIsStillTheNextInTheRow() {
	s.agent.hearer = NewHearer(s.client, EndOfTurn{MaxWaitMs: 1400}, slog.New(slog.DiscardHandler))
	s.server.mu.Lock()
	s.server.decideAfter = 300 * time.Millisecond
	s.server.mu.Unlock()
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	// The caller stays quiet for twice the interval while the first check is answered.
	s.say(600, false)
	s.answered()
	s.server.mu.Lock()
	s.server.decideAfter = 0
	s.server.mu.Unlock()
	s.say(40, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	ruled := s.agent.rulings()[0]
	s.Equal(2, ruled.InARow)
	s.True(ruled.Ended)
	s.InDelta(860, float64(ruled.Paused.Milliseconds()), 40, "the second check, as soon as the first had answered")
}

// Speech after a pause the model waited on begins another pause, whose check hears the whole
// utterance up to Window; the check of the pause before answers no one.
func (s *PausesSuite) TestSpeechAfterAPauseBeginsAnother() {
	s.ending(0.5)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets")
	s.say(220, false)
	s.answered()
	s.idle()
	s.say(600, true)
	s.writes(2, stt.ModeFinal, "to Bilbao, please.")
	s.ending(0.999)
	s.say(220, false)
	end := s.final()
	s.Equal(int64(1), end.Utterance)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	requests := s.requests()
	s.Greater(requests[1], requests[0]+500*SampleRate/1000, "the whole utterance, the second time too")
	s.Len(s.agent.rulings(), 1)
}

// The utterance a check ended is over: the next speech is the next utterance, with none of
// its audio.
func (s *PausesSuite) TestTheNextUtteranceBeginsAfterTheOneACheckEnded() {
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "First turn.")
	s.say(220, false)
	s.Equal(int64(1), s.final().Utterance)
	s.say(100, false)
	s.say(600, true)
	s.writes(2, stt.ModeFinal, "Second turn.")
	s.say(220, false)
	again := s.final()
	s.Equal(int64(2), again.Utterance)
	s.InDelta(float64(100+40+600+200), again.AudioDurationMs, 60, "from where the last ended")
}

// The answers of the server's frames over the agent: at a pause it says what to do about the
// floor, with no p_eot.
const (
	stopping   = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	continuing = `{"answer":"continue","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
)

// final is the next final, past the words shown meanwhile.
func (s *PausesSuite) final() stt.Transcript {
	s.T().Helper()
	for {
		if said := next[stt.Transcript](&s.transcribing); said.Mode == stt.ModeFinal {
			return said
		}
	}
}

// pausing has the caller quiet for ms, a check at a time: frames come faster than the server
// answers, and a check is asked only once the one before has.
func (s *PausesSuite) pausing(ms int) {
	for ; ms > 0; ms -= 100 {
		s.say(100, false)
		s.answered()
	}
}

// noFinal is none for a caller whose words so far are shown: interims may come, a final not.
func (s *PausesSuite) noFinal() {
	s.T().Helper()
	for {
		select {
		case event := <-s.transcriber.Events():
			said, ok := event.(stt.Transcript)
			s.Require().False(ok && !said.Interim, "a final: %+v", event)
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

// Over the agent the model's answer at a pause says what to do about the floor, and not whether
// the caller has finished: it has no p_eot. A pause the agent talks through, in words the caller
// began before they could hear it, ends at the policy's cap, on the ruling of its one check,
// which stands until then: it costs one request, not one every interval to the cap.
func (s *PausesSuite) TestOverTheAgentAPauseEndsAtTheCap() {
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.mu.Unlock()
	s.say(600, true)
	s.writes(1, stt.ModeFinal, "Uh-huh.")
	s.agent.speaks(true)
	s.say(280, true)
	s.pausing(2300)
	s.noFinal()
	s.Empty(s.agent.rulings(), "a check over the agent ended the turn before the cap")
	s.pausing(500)
	s.Equal("Uh-huh.", s.final().Text)
	ruled := s.agent.rulings()[0]
	s.True(ruled.Speaking)
	s.Equal(harness.Decided{Disposition: harness.Ignore, Floor: harness.Continue}, ruled.Ruling)
	s.GreaterOrEqual(ruled.Paused, 2500*time.Millisecond, "the cap ended the turn")
	decisions, withWords, transcripts := s.counts()
	s.Equal([3]int{2, 0, 0}, [3]int{decisions, withWords, transcripts}, "one check while the caller talked over the agent, one at the pause whose ruling stood to the cap")
	s.True(s.server.turns[0].Speaking)
}

// shortening is the server's ruling over the agent that the caller added one more item for
// the request being answered, at a pause (respond) and while they talk on (wait).
const (
	shortening  = `{"answer":"shorten","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"shorten"}}`
	shortenedOn = `{"answer":"shorten","answer_probability":0.99,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"shorten"}}`
)

// Once the agent has given way, the floor is the caller's, and a ruling at their pause that
// they take it ends their turn.
func (s *PausesSuite) TestAShortenedFollowUpIsAnsweredAtItsPausesFirstCheck() {
	s.server.mu.Lock()
	s.server.unfinishedDecision, s.server.speakingDecision = shortenedOn, shortening
	s.server.mu.Unlock()
	s.ending(0.05)
	s.agent.speaks(true)
	s.writes(1, stt.ModeFinal, "And in Lisbon.")
	s.say(800, true)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) > 0 }, 5*time.Second, time.Millisecond,
		"the shortening was never handed over")
	s.agent.givesWay()
	s.pausing(200)
	end := s.final()
	s.Equal("And in Lisbon.", end.Text)
	s.Equal(int64(1), end.Utterance)
	ruled := s.agent.rulings()[0]
	s.True(ruled.Speaking, "the check over the agent's tail ended the turn")
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Shorten}, ruled.Ruling)
	s.Less(ruled.Paused, 300*time.Millisecond, "at the pause's first check")
}

// Once the agent has given way, a ruling at the caller's pause that it go on ends nothing.
func (s *PausesSuite) TestOnceTheAgentGaveWayARulingThatItGoOnEndsNothing() {
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.unfinishedDecision = continuing
	s.server.mu.Unlock()
	s.agent.speaks(true)
	s.agent.givesWay()
	s.say(800, true)
	s.writes(1, stt.ModeReplacement, "Last four 9821,")
	s.pausing(200)
	s.say(800, true)
	s.writes(1, stt.ModeFinal, "Last four 9821, 14 Cedar Lane.")
	s.agent.speaks(false)
	s.pausing(200)
	end := s.final()
	s.Equal(int64(1), end.Utterance, "one utterance, through the pause at the comma")
	s.Equal("Last four 9821, 14 Cedar Lane.", end.Text)
}

// A ruling over the agent stands while it talks on, and once it is quiet the pause is the
// caller's: it is asked about at once with the floor free, not at the next interval, nor at
// the cap.
func (s *PausesSuite) TestAPauseOverTheAgentIsAskedAboutOnceItIsQuiet() {
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.mu.Unlock()
	s.say(600, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.agent.speaks(true)
	s.say(280, true)
	s.pausing(200)
	s.pausing(300)
	s.idle()
	decisions, _, _ := s.counts()
	s.Equal(2, decisions, "one check while the caller talked over the agent, and one at the pause, whose ruling stands while it talks on")
	s.agent.speaks(false)
	s.pausing(200)
	end := s.final()
	s.Equal(int64(1), end.Utterance)
	ruled := s.agent.rulings()[0]
	s.False(ruled.Speaking, "ended with the floor free")
	s.Less(ruled.Paused, 800*time.Millisecond, "asked about as soon as the agent was quiet, %v into the pause", ruled.Paused)
}

// warnings is what the transcriber warns of, from goroutines of its own.
type warnings struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *warnings) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *warnings) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// An utterance that ends with no words sends nothing, and is a warning only where the model
// ruled it to be answered (respond/clarify): an ignored murmur with no words is no warning.
func (s *PausesSuite) TestOnlyWordsLostAreAWarning() {
	warned := &warnings{}
	s.transcriber.logger = slog.New(slog.NewTextHandler(warned, &slog.HandlerOptions{Level: slog.LevelWarn}))
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.mu.Unlock()
	s.agent.speaks(true)
	s.say(280, true)
	s.pausing(2800)
	s.idle()
	s.noFinal()
	s.Empty(warned.String(), "a murmur over the agent")

	s.agent.speaks(false)
	s.say(400, true)
	s.pausing(300)
	s.Eventually(func() bool { return warned.String() != "" }, 3*time.Second, 10*time.Millisecond)
	s.Contains(warned.String(), "came back with no words", "words ruled to be answered with no words settled")
}

// An utterance begun over the agent, while the caller could hear it, that the model rules the
// agent may talk through ends at its pause's first check, on that one request: a murmur, a
// cough, the agent's own voice heard back. What the caller says next is an utterance of its
// own.
func (s *PausesSuite) TestATalkOverTheAgentGoesOnThroughEndsAtItsPause() {
	s.server.mu.Lock()
	s.server.speakingDecision, s.server.unfinishedDecision = continuing, continuing
	s.server.mu.Unlock()
	s.agent.heardIt()
	s.agent.speaks(true)
	s.say(800, true)
	s.writes(1, stt.ModeFinal, "Here are the forecasts you asked for.")
	s.pausing(200)
	end := s.final()
	s.Equal(int64(1), end.Utterance)
	ruled := s.agent.rulings()[0]
	s.True(ruled.Speaking)
	s.Equal(harness.Decided{Disposition: harness.Ignore, Floor: harness.Continue}, ruled.Ruling)
	s.Less(ruled.Paused, 300*time.Millisecond, "at the pause's first check")
	s.server.mu.Lock()
	pauseChecks := 0
	for _, turn := range s.server.turns {
		if turn.Speaking && !turn.Unfinished {
			pauseChecks++
		}
	}
	s.server.mu.Unlock()
	s.Equal(1, pauseChecks, "one request for the pause")

	s.say(800, true)
	s.writes(2, stt.ModeFinal, "Sorry, what was the second one?")
	s.pausing(200)
	again := s.final()
	s.Equal(int64(2), again.Utterance, "the caller's own utterance")
	s.Equal("Sorry, what was the second one?", again.Text)
}

// Over the agent a check at a pause ends nothing before the cap when the caller began before
// hearing the agent and has words written.
func (s *PausesSuite) TestAPauseOverTheAgentDoesNotEndTheUtterance() {
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.unfinishedDecision = continuing
	s.server.mu.Unlock()
	s.agent.speaks(true)
	s.say(800, true)
	s.writes(1, stt.ModeReplacement, "Last four 9821,")
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return !s.transcriber.over.inFlight
	}, 5*time.Second, time.Millisecond, "the check over the agent never answered")
	s.pausing(200)
	s.say(800, true)
	s.writes(1, stt.ModeFinal, "Last four 9821, 14 Cedar Lane.")
	s.agent.speaks(false)
	s.pausing(200)
	end := s.final()
	s.Equal(int64(1), end.Utterance, "one utterance, through the pause at the comma")
	s.Equal("Last four 9821, 14 Cedar Lane.", end.Text)
	s.Len(s.agent.rulings(), 1)
}

// An utterance none of which has been written by its pause over the agent is a noise the speech
// gate opened on before the reply, not a caller going on with their turn, and ends at that check
// as one begun over the agent does: what the caller says next is an utterance of its own.
func (s *PausesSuite) TestANoiseBegunBeforeTheReplyEndsAtItsPausesFirstCheck() {
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.unfinishedDecision = continuing
	s.server.mu.Unlock()
	s.say(280, true)
	s.agent.speaks(true)
	s.say(280, true)
	s.pausing(200)
	s.idle()
	s.noFinal()
	s.agent.speaks(false)
	s.say(800, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.pausing(200)
	end := s.final()
	s.Equal(int64(2), end.Utterance, "the caller's line is an utterance of its own")
	s.Equal("Two tickets to Bilbao, please.", end.Text)
}

// A stop ruled at a pause over the agent is acted on at once, with the other transcriber's
// words, as one ruled while the caller talks on is (Overheard): a "stop" too short for a check
// over the agent without a pause, voiced for less than overAfter, is ruled on at its pause
// alone. The turn ends by the bars once the agent is quiet.
func (s *PausesSuite) TestAStopAtAPauseOverTheAgentIsActedOnAtOnce() {
	s.server.mu.Lock()
	s.server.speakingDecision = stopping
	s.server.mu.Unlock()
	s.agent.speaks(true)
	s.say(280, true)
	s.writes(1, stt.ModeFinal, "Stop.")
	s.pausing(200)
	s.Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 5*time.Second, time.Millisecond, "the stop was not acted on")
	ruled := s.agent.overheardSoFar()[0]
	s.Equal(harness.Stop, ruled.Ruling.Floor)
	s.Equal("Stop.", ruled.Words)
	s.True(ruled.Overheard)
	s.Equal(int64(1), ruled.Utterance)
	s.False(ruled.Began.IsZero(), "when the caller began the stop")
	s.Empty(s.agent.rulings(), "a stop is no end of the turn")
	s.noFinal()

	s.agent.speaks(false)
	s.pausing(300)
	end := s.final()
	s.Equal("Stop.", end.Text)
	s.Equal(int64(1), end.Utterance)
	s.False(s.agent.rulings()[0].Speaking, "the turn was ended by a check with the floor free")
}

// A check at a pause while the agent talks is asked the question over the agent, whether the
// caller stops or shortens it, and is reported as one, with how far into the pause it was and
// the reply it was about.
func (s *PausesSuite) TestAPauseCheckOverTheAgentIsReportedAsOneOverTheAgent() {
	var mu sync.Mutex
	var reported []Checked
	s.agent.hearer.OnCheck(func(c Checked) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, c)
	})
	s.server.mu.Lock()
	s.server.speakingDecision = stopping
	s.server.mu.Unlock()
	s.agent.mu.Lock()
	s.agent.speaking, s.agent.reply = true, "turn-3"
	s.agent.mu.Unlock()
	s.say(280, true)
	s.writes(1, stt.ModeFinal, "Stop.")
	s.pausing(200)
	s.Require().Eventually(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reported) > 0
	}, 5*time.Second, time.Millisecond)

	mu.Lock()
	checked := reported[0]
	mu.Unlock()
	s.True(checked.OverAgent, "asked whether the caller stops the agent")
	s.InDelta(200, float64(checked.Paused.Milliseconds()), 40, "at the pause's first check")
	s.Equal("turn-3", checked.Turn)
	s.Equal(harness.Stop, harness.Floor(checked.Answer.Ruling.Floor))
	s.Require().Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 5*time.Second, time.Millisecond,
		"the stop was handed to the agent")
	handed := s.agent.overheardSoFar()[0]
	s.Equal(harness.Stop, handed.Ruling.Floor)
	s.Equal("Stop.", handed.Words)
	s.True(checked.Acted, "reported as the handoff it was")
	s.Empty(checked.Point, "no bar over the agent")
}

// A stop waiting for its pause's words that the utterance ending forgets is reported all the
// same, not acted on.
func (s *PausesSuite) TestAStopForgottenAsItsUtteranceEndsIsReportedNotActedOn() {
	var mu sync.Mutex
	var reported []Checked
	s.agent.hearer.OnCheck(func(c Checked) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, c)
	})
	s.transcriber.mu.Lock()
	s.transcriber.pendingStop = &pendingStop{
		utterance: 1,
		epoch:     1,
		ruled:     Ruled{Utterance: 1},
		checked:   Checked{Participant: "alice", OverAgent: true, Acted: true},
	}
	s.transcriber.newUtteranceLocked()
	s.transcriber.mu.Unlock()
	s.transcriber.reportDroppedStops()
	mu.Lock()
	defer mu.Unlock()
	s.Require().Len(reported, 1)
	s.False(reported[0].Acted)
	s.True(reported[0].OverAgent)
}

// overEcho is a bare "no, no" said over the agent's forecast on a line that hears the agent
// back: the agent's own voice, then the caller's.
const overEcho = "Tomorrow in Lisbon, it will be sunny. No, no."

// stopAtAPause has the caller say words over the agent, voiced for less than a check over
// the agent waits for, and pause: the server rules at the pause's first check that the agent
// stop.
func (s *PausesSuite) stopAtAPause(words string) {
	s.T().Helper()
	s.server.mu.Lock()
	s.server.speakingDecision = stopping
	s.server.mu.Unlock()
	s.agent.speaks(true)
	if words != "" {
		s.writes(1, stt.ModeReplacement, words)
	}
	s.say(280, true)
	s.say(240, false)
	s.transcriber.mu.Lock()
	asked := s.transcriber.pause.checks
	s.transcriber.mu.Unlock()
	s.Require().Equal(1, asked, "the pause was not asked about")
}

// handedOver says the stop ruled at the pause reached the agent once, with the pause's words.
func (s *PausesSuite) handedOver() {
	s.T().Helper()
	s.Require().Eventually(func() bool { return len(s.agent.overheardSoFar()) > 0 }, 2*time.Second, time.Millisecond,
		"the stop was thrown away with the pause")
	// Never returns without waiting for its last check, so the check reads agent: the next
	// test's SetupTest replaces s.agent.
	agent := s.agent
	s.Never(func() bool { return len(agent.overheardSoFar()) > 1 }, 100*time.Millisecond, time.Millisecond, "handed over twice")
	ruled := s.agent.overheardSoFar()[0]
	s.Equal(harness.Stop, ruled.Ruling.Floor)
	s.Equal(overEcho, ruled.Words, "the pause's words, which the agent tells its own echo by")
	s.True(ruled.Overheard)
	s.InDelta(200, float64(ruled.Paused.Milliseconds()), 40, "ruled at the pause's first check")
	s.Equal(int64(1), ruled.Utterance)
	s.False(ruled.Began.IsZero(), "when the caller began the stop")
	s.Empty(s.agent.rulings(), "a stop is no end of the turn")
}

// A stop ruled at a pause over the agent is handed over though the caller is voiced again while
// its check is out: on a line that hears the agent back, or in a noisy room, the speech gate
// opens again almost at once, which ends the pause and not what was ruled on it.
func (s *PausesSuite) TestAStopAtAPauseOverTheAgentIsHandedOverThoughSpeechResumesWhileItsCheckIsOut() {
	s.server.mu.Lock()
	s.server.decideAfter = 150 * time.Millisecond
	s.server.mu.Unlock()
	s.stopAtAPause(overEcho)
	s.say(200, true)
	s.handedOver()
}

// So is one whose check answered before speech resumed, its words still to arrive from external STT.
func (s *PausesSuite) TestAStopAtAPauseOverTheAgentIsHandedOverThoughSpeechResumesBeforeItsWords() {
	s.stopAtAPause("")
	s.answered()
	s.Empty(s.agent.overheardSoFar(), "not before its words")
	s.say(200, true)
	s.writes(1, stt.ModeReplacement, overEcho)
	s.handedOver()
}

// A stop at a pause with no words is not handed over, the caller voiced again or not: there is
// nothing to tell the agent's own echo from the caller by, and nothing heard is no reason to stop.
func (s *PausesSuite) TestAStopAtAPauseWithNoWordsIsNotHandedOver() {
	s.stopAtAPause("")
	s.answered()
	s.say(200, true)
	agent := s.agent
	s.Never(func() bool { return len(agent.overheardSoFar()) > 0 }, 300*time.Millisecond, time.Millisecond,
		"a stop with no words was handed over")
}

// A stop at a pause whose words arrive only once its utterance has ended, a later pause's check
// having ended it with a ruling of its own, is about an utterance that is over: it is not
// handed over, and the final's ruling is the one that stands.
func (s *PausesSuite) TestAStopAtAPauseIsNotHandedOverOnceItsUtteranceHasEnded() {
	s.agent.heardIt()
	s.stopAtAPause("")
	s.answered()
	// The caller goes on, and at their next pause the model lets the agent talk on, which ends
	// the utterance, as they had heard the agent when they began it.
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.mu.Unlock()
	s.say(200, true)
	s.say(240, false)
	// Wait for the later pause check to answer and end utterance 1 before the late final arrives.
	s.answered()
	s.writes(1, stt.ModeFinal, "Tomorrow in Lisbon, it will be sunny with a high of 24.")
	end := s.final()
	s.Equal(int64(1), end.Utterance)
	s.Require().Len(s.agent.rulings(), 1)
	s.say(20, false)
	agent := s.agent
	s.Never(func() bool { return len(agent.overheardSoFar()) > 0 }, 200*time.Millisecond, time.Millisecond,
		"a stop about an utterance that has ended was handed over")
}

// The checks in a row a point asks for are counted from a pause's first check with the floor
// free: one asked over the agent has no p_eot to count.
func (s *PausesSuite) TestChecksInARowAreCountedFromThePausesFirstWithTheFloorFree() {
	s.agent.hearer = NewHearer(s.client, EndOfTurn{MaxWaitMs: 1400}, slog.New(slog.DiscardHandler))
	s.server.mu.Lock()
	s.server.speakingDecision = continuing
	s.server.mu.Unlock()
	s.say(600, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.pausing(200)
	s.say(400, true)
	s.noFinal()
	s.agent.speaks(true)
	s.pausing(200)
	s.agent.speaks(false)
	s.pausing(300)
	s.noFinal()
	s.Empty(s.agent.rulings(), "the turn ended on one check with the floor free")
	s.pausing(300)
	s.Equal(stt.ModeFinal, s.final().Mode)
	// The first with the floor free was asked as soon as the agent was quiet, 220 ms in.
	s.Equal(520*time.Millisecond, s.agent.rulings()[0].Paused, "the second check in a row with the floor free ended it")
}

// A noise the other transcriber writes no words for ends nothing it sends: no final, no ruling.
func (s *PausesSuite) TestNoWordsAreNothingHeard() {
	s.say(400, true)
	s.say(3000, false)
	s.idle()
	s.noFinal()
	s.Empty(s.agent.rulings())
}

// A turn a check ended waits for external STT's final up to finalWait, past endAfter+checkGrace.
func (s *PausesSuite) TestATurnACheckEndedWaitsForItsWords() {
	s.sendsPCM()
	clock := newFakeClock(time.Now())
	s.transcriber.words.setClock(clock)
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao")
	s.say(220, false)
	s.answered()
	s.say(int((endAfter+checkGrace)/time.Millisecond)+200, false)
	clock.Advance(finalWait - time.Millisecond)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Len(s.agent.rulings(), 1)
}

// A pause the server can't rule on ends on the other transcriber's settled words, with no ruling.
func (s *PausesSuite) TestAPauseTheServerCantRuleOnIsLeftToTheWordsAlone() {
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()
	s.say(int(endAfter/time.Millisecond), false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Empty(s.agent.rulings())
}

// Clearing the asker with AskOnPauses(nil) while an ended pause is waiting for its words must
// not panic in finish(), and the utterance's final transcript is still delivered.
func (s *PausesSuite) TestClearingAskerWhileEndedPauseAwaitsWordsDoesNotPanic() {
	s.ending(0.999)
	s.say(1000, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao")
	s.say(220, false)
	s.answered()

	s.transcriber.AskOnPauses(nil)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")

	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Empty(s.agent.rulings())
}

// A check still in flight when cap+checkGrace elapses (before endAfter) must be ignored when
// it returns: checksPause marks the pause failed, so the late check reports Acted=false and
// the pause ends on the other transcriber's words alone.
func (s *PausesSuite) TestALateCheckAfterCapAndGraceFailsIsNotReportedAsActed() {
	s.sendsPCM()
	var mu sync.Mutex
	var reported []Checked
	s.agent.hearer.OnCheck(func(c Checked) {
		mu.Lock()
		defer mu.Unlock()
		reported = append(reported, c)
	})
	decideGate := make(chan struct{})
	releaseDecide := sync.OnceFunc(func() { close(decideGate) })
	s.T().Cleanup(releaseDecide)
	s.ending(0.999)
	s.server.mu.Lock()
	// cap_ms=1000 so cap+checkGrace (2000ms) fires before endAfter (2500ms), keeping the epoch
	// alive while the in-flight check is still pending.
	s.server.info = `{"template":"t","end_of_turn":{"first_check_ms":200,"first_pause_logit":0.5,"interval_ms":300,"cap_ms":1000,` +
		`"default":"safe","presets":{"safe":1100,"fast":500},"frontier":[` + testFrontier + `]}}`
	s.server.decideGate = decideGate
	s.server.mu.Unlock()

	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.Require().Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld == 1
	}, 5*time.Second, time.Millisecond)

	// Advance past cap + checkGrace (2000ms) but before endAfter (2500ms).
	s.say(1820, false)
	releaseDecide()
	s.Require().Eventually(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reported) == 1
	}, 5*time.Second, time.Millisecond)
	mu.Lock()
	first := reported[0]
	mu.Unlock()
	s.False(first.Acted, "a late check returning after cap+checkGrace must not report Acted=true")

	// Finish the pause: falls back to external STT words alone, no agent ruling.
	s.say(int(endAfter/time.Millisecond), false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Empty(s.agent.rulings())
}

// Clearing the asker while standsOver is polling Speaking() must not launch a recheck with a
// nil asker; the pause falls back to ending on the other transcriber's words alone.
func (s *PausesSuite) TestClearingAskerDuringStandsOverPollDoesNotPanic() {
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"stop","answer_probability":0.9,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	s.server.mu.Unlock()
	s.say(280, true)
	s.writes(1, stt.ModeReplacement, "Two tickets to Bilbao, please.")
	s.say(240, false)
	s.answered()

	// Next poll of Speaking() reports false and clears the asker concurrently.
	s.agent.mu.Lock()
	s.agent.speaking = false
	s.agent.onSpeaking = func() { s.transcriber.AskOnPauses(nil) }
	s.agent.mu.Unlock()

	s.say(120, false)
	s.transcriber.mu.Lock()
	checks := s.transcriber.pause.checks
	s.transcriber.mu.Unlock()
	s.Equal(1, checks, "no recheck may be launched after AskOnPauses(nil) during standsOver")

	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(int(endAfter/time.Millisecond), false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Empty(s.agent.rulings())
}

// Clearing the asker while checksHeld is polling Speaking() must not launch checkHeld with a
// nil asker; the utterance falls back to ending on the other transcriber's words alone without panicking.
func (s *PausesSuite) TestClearingAskerDuringChecksHeldPollDoesNotPanic() {
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(1080, true)

	s.agent.mu.Lock()
	s.agent.speaking = false
	s.agent.onSpeaking = func() { s.transcriber.AskOnPauses(nil) }
	s.agent.mu.Unlock()

	s.say(40, true)
	s.transcriber.mu.Lock()
	asked := s.transcriber.still.asked
	s.transcriber.mu.Unlock()
	s.Zero(asked, "no held check may be launched after AskOnPauses(nil) during Speaking() poll")

	s.say(int(endAfter/time.Millisecond)+40, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.Empty(s.agent.rulings())
}

// Speech that begins and ends while the previous utterance is in pauseEndedAwaitingWords
// must be carried into the next utterance rather than wiped when endedOnCheck runs.
func (s *PausesSuite) TestShortSpeechDuringPauseEndedAwaitingWordsIsNotDropped() {
	s.ending(0.999)

	// Utterance 1 speaks and pauses with an open partial so settle() waits in pauseEndedAwaitingWords.
	s.say(300, true)
	s.writes(1, stt.ModeReplacement, "First")
	s.say(240, false)
	s.Require().Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseEndedAwaitingWords
	}, 2*time.Second, time.Millisecond)

	// Caller says a brief utterance (120ms < resumedCutFrames) and stops while utterance 1 still awaits words.
	s.say(120, true)
	s.say(80, false)

	// Settle utterance 1's words; utterance 1 finishes, then utterance 2 must still be heard.
	s.writes(1, stt.ModeFinal, "First turn.")
	first := s.final()
	s.Equal(stt.ModeFinal, first.Mode)
	s.Equal(int64(1), first.Utterance)

	// Quiet frames complete utterance 2's pause; utterance 2 must be emitted rather than dropped.
	s.writes(2, stt.ModeFinal, "Yes.")
	s.say(300, false)
	second := s.final()
	s.Equal(stt.ModeFinal, second.Mode)
	s.Equal(int64(2), second.Utterance)
	s.Equal("Yes.", second.Text)
}

// A stale checkOver from an earlier utterance finishing after a new utterance has started
// its own checkOver must not clear the newer utterance's inFlight flag.
func (s *PausesSuite) TestStaleCheckOverDoesNotClearNextUtteranceInFlight() {
	s.agent.speaks(false) // causes checkOver to return immediately without hitting the server
	s.transcriber.mu.Lock()
	s.transcriber.over = overChecks{utterance: 2, inFlight: true}
	s.transcriber.mu.Unlock()

	s.transcriber.running.Add(1)
	s.transcriber.checkOver(s.agent, overCheck{participant: stt.Participant{ID: "p"}, utterance: 1})

	s.transcriber.mu.Lock()
	inFlight := s.transcriber.over.inFlight
	s.transcriber.mu.Unlock()
	s.True(inFlight, "checkOver for utterance 1 must not clear utterance 2's inFlight flag")
}

// AloneSuite is a floor before any app agent attaches (neutralAgent).
type AloneSuite struct{ transcribing }

func TestAloneSuite(t *testing.T) {
	suite.Run(t, new(AloneSuite))
}

// ending has the server answer p_eot, with the floor free, and a ruling to respond.
func (s *AloneSuite) ending(pEOT float64) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.server.decision = fmt.Sprintf(`{"answer":"respond","answer_probability":%v,"p_eot":%v,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"continue"}}`, pEOT, pEOT)
}

// With no app agent asking, the floor asks about each pause for its own neutral agent,
// registered once, and the utterance ends when the model says so by the server's default preset.
func (s *AloneSuite) TestWithNoAgentTheModelEndsTheUtteranceUnderTheFloorsOwn() {
	s.ending(0.999)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	var end stt.Transcript
	for {
		if said := next[stt.Transcript](&s.transcribing); said.Mode == stt.ModeFinal {
			end = said
			break
		}
	}
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal(int64(1), end.Utterance)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.InDelta(float64(300+1000+200), end.AudioDurationMs, 40, "the whole utterance, 200 ms into the pause")

	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.Require().Len(s.server.registered, 1)
	s.Equal(neutralInstructions, s.server.registered[0].Instructions)
	s.Empty(s.server.registered[0].Tools)
	s.Equal([]string{"en", "pt-BR"}, s.server.registered[0].Languages)
	s.Len(s.server.turns, 1)
	s.False(s.server.turns[0].Speaking)
	s.Empty(s.server.turns[0].Conversation)
	s.Zero(s.server.withWords)
	s.Len(s.server.audio, 1, "one decision request")
}

// A pause the model waits on is checked again every interval, and the utterance ends at the
// cap whatever the model says.
func (s *AloneSuite) TestWithNoAgentAPauseTheModelWaitsOnEndsAtTheCap() {
	s.ending(0.1)
	s.say(1000, true)
	s.writes(1, stt.ModeFinal, "Two tickets to Bilbao, please.")
	s.say(220, false)
	s.answered()
	for quiet := 220; quiet < int(endAfter/time.Millisecond); quiet += 300 {
		s.say(300, false)
		s.answered()
	}
	var end stt.Transcript
	for {
		if said := next[stt.Transcript](&s.transcribing); said.Mode == stt.ModeFinal {
			end = said
			break
		}
	}
	s.Equal(stt.ModeFinal, end.Mode)
	s.Equal("Two tickets to Bilbao, please.", end.Text)
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.Zero(s.server.withWords)
	s.GreaterOrEqual(len(s.server.turns), 8, "checked every interval to the cap")
}

func (s *PausesSuite) TestSoftPauseDecisionsAndErrorRecovery() {
	initPaused := func() {
		s.agent.mu.Lock()
		s.agent.pausedCh, s.agent.resumedCh = make(chan struct{}, 4), make(chan struct{}, 4)
		s.agent.speaking, s.agent.reply = true, "reply-1"
		s.agent.mu.Unlock()
	}

	// Continue resumes immediately when floor control lets the agent keep talking.
	initPaused()
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"continue","answer_probability":0.95,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	s.server.mu.Unlock()
	s.say(220, false)
	s.say(20, true)
	<-s.agent.pausedCh
	s.say(340, true)
	<-s.agent.resumedCh
	s.Empty(s.agent.overheardSoFar())

	// Stop stays muted while awaiting external STT words for Overheard; once Heard delivers them, Overheard fires.
	s.SetupTest()
	initPaused()
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.95,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()
	s.say(220, false)
	s.say(360, true)
	<-s.agent.pausedCh
	s.Require().Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, time.Millisecond)
	select {
	case <-s.agent.resumedCh:
		s.Require().Fail("premature resume while Stop awaits words")
	case <-time.After(40 * time.Millisecond):
	}
	s.writes(1, stt.ModeReplacement, "Stop right there.")
	s.Require().Eventually(func() bool { return len(s.agent.overheardSoFar()) == 1 }, 2*time.Second, time.Millisecond)
	s.Empty(s.agent.resumedCh)

	// Errors resume playout with raw PCM intact.
	s.SetupTest()
	initPaused()
	s.server.mu.Lock()
	s.server.failDecide = true
	s.server.mu.Unlock()
	before := s.transcriber.heard.Frames()
	s.say(220, false)
	s.say(360, true)
	<-s.agent.pausedCh
	<-s.agent.resumedCh
	s.Equal(before+int64((220+360)/20), s.transcriber.heard.Frames())
}

func (s *PausesSuite) TestStaleCheckOverDoesNotResumeNextUtterancesPlayoutPause() {
	// A stale checkOver from utterance 1 finishing after utterance 2 started must not unmute
	// utterance 2's playout pause, and a pause check must not unmute while checkOver holds
	// over.taking == true.
	s.agent.mu.Lock()
	s.agent.resumedCh = make(chan struct{}, 4)
	s.agent.speaking = false // forces checkOver to hit the !turn.Speaking early return
	s.agent.mu.Unlock()

	s.transcriber.mu.Lock()
	s.transcriber.over = overChecks{utterance: 2, inFlight: true, taking: true}
	s.transcriber.mu.Unlock()

	s.transcriber.running.Add(1)
	s.transcriber.checkOver(s.agent, overCheck{participant: stt.Participant{ID: "p"}, utterance: 1})
	s.Empty(s.agent.resumedCh, "stale checkOver from utterance 1 must not unmute utterance 2")

	// While over.taking is true on utterance 2, resumePlayoutIfClear must keep playout muted.
	s.transcriber.resumePlayoutIfClear()
	s.Empty(s.agent.resumedCh, "pause check must not unmute while over-agent Stop/Shorten awaits words")

	// Once over.taking clears on utterance 2 (with no deferred stop), resume succeeds.
	s.transcriber.resumePlayoutForOver(2)
	s.Len(s.agent.resumedCh, 1)

	// If a pause check ends the utterance while over.taking is still held, endedOnCheck must
	// resume playout immediately instead of leaving it muted until maxPlayoutPause.
	s.transcriber.mu.Lock()
	s.transcriber.pause.state = pauseDone
	s.transcriber.over = overChecks{utterance: 2, inFlight: true, taking: true}
	s.transcriber.mu.Unlock()
	_, _, _, _, ok := s.transcriber.endedOnCheck()
	s.True(ok)
	s.Len(s.agent.resumedCh, 2, "endedOnCheck must unmute playout when over.taking was held")
}

func (s *PausesSuite) TestPreSpeculateDoesNotFireAfterConcurrentResumeCancelsPause() {
	// Serializing PreSpeculate/CancelPreSpeculate via preSpecMu and re-checking the pause epoch
	// ensures a concurrent resumed() cancellation prevents a stale PreSpeculate from launching
	// an orphaned speculative reply, and Close() cancels any active pre-speculation.
	p := stt.Participant{ID: "p"}
	s.transcriber.mu.Lock()
	s.transcriber.pause = pause{epoch: 5, state: pauseWaitingNextCheck, participant: p, preSpeculated: true}
	s.transcriber.mu.Unlock()

	// Caller resumes before startPreSpeculate runs for epoch 5.
	s.transcriber.resumed(100)
	s.transcriber.startPreSpeculate(s.agent, p, 5, "what is the weather")

	specs, cancelled := s.agent.preSpecs()
	s.Empty(specs, "stale PreSpeculate must not run after resumed() advanced the pause epoch")
	s.Equal(1, cancelled)

	// Active pre-speculation at Close() is also cancelled.
	s.transcriber.mu.Lock()
	s.transcriber.pause = pause{epoch: 6, state: pauseWaitingNextCheck, participant: p, preSpeculated: true}
	s.transcriber.mu.Unlock()
	s.Require().NoError(s.transcriber.Close())
	_, cancelledAfterClose := s.agent.preSpecs()
	s.Equal(2, cancelledAfterClose, "Close() must cancel an active pre-speculation")
}

func (s *PausesSuite) TestEndedOnCheckCarryoverPausesPlayoutOnNextUtterance() {
	// Voiced frames that began during pauseEndedAwaitingWords and are carried into utterance 2
	// by endedOnCheck() must still trigger PausePlayout() on the new utterance's onset.
	s.ending(0.999)

	s.agent.mu.Lock()
	s.agent.pausedCh = make(chan struct{}, 8)
	s.agent.resumedCh = make(chan struct{}, 8)
	s.agent.speaking = false
	s.agent.mu.Unlock()

	// Utterance 1 speaks with an open partial so settle() waits in pauseEndedAwaitingWords.
	s.say(300, true)
	s.writes(1, stt.ModeReplacement, "Hello")
	s.say(240, false)
	s.Require().Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseEndedAwaitingWords
	}, 2*time.Second, time.Millisecond)

	// Agent starts speaking and caller begins talking (< resumedCutFrames) while utterance 1 still awaits words.
	s.agent.speaks(true)
	s.say(120, true)
	s.Empty(s.agent.pausedCh, "t.voiced was still true from utterance 1 while awaiting words")

	// Settle utterance 1's words; next frame consumes endedOnCheck() with rTalked > 0 and
	// must trigger PausePlayout() for utterance 2.
	s.writes(1, stt.ModeFinal, "Hello there.")
	_ = s.final()

	s.say(20, true)
	select {
	case <-s.agent.pausedCh:
	case <-time.After(time.Second):
		s.Require().Fail("carryover onset from endedOnCheck() must call PausePlayout()")
	}
}

func (s *PausesSuite) TestCheckOverReportsActedFalseWhenOverheardRejects() {
	var checked []Checked
	var checkedMu sync.Mutex
	s.agent.hearer.OnCheck(func(c Checked) {
		checkedMu.Lock()
		checked = append(checked, c)
		checkedMu.Unlock()
	})
	s.agent.mu.Lock()
	s.agent.speaking = true
	s.agent.rejectOverheard = func(Ruled) bool { return true }
	s.agent.mu.Unlock()
	s.server.mu.Lock()
	s.server.unfinishedDecision = `{"answer":"stop","answer_probability":0.95,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"stop"}}`
	s.server.mu.Unlock()

	s.writes(1, stt.ModeReplacement, "uh huh")
	s.say(400, true)
	// Rejected early partial is parked in pendingStop until the agent finishes speaking or the turn ends.
	s.Require().Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pendingStop != nil
	}, 2*time.Second, 10*time.Millisecond)
	s.agent.speaks(false)
	s.say(320, true)
	s.Eventually(func() bool {
		checkedMu.Lock()
		defer checkedMu.Unlock()
		return len(checked) == 1
	}, 2*time.Second, 10*time.Millisecond)
	checkedMu.Lock()
	s.False(checked[0].Acted, "Acted must reflect Overheard's actual return value")
	checkedMu.Unlock()
}

func (s *PausesSuite) TestStaleOutOfOrderPauseCheckDoesNotCorruptNewerPauseInARow() {
	// Under a 2-check-in-a-row point (1400 ms), two bugs previously corrupted inARow:
	// 1) a stale check from an ended utterance returning below bar after the next utterance's
	//    first check passed, and
	// 2) another floor sharing the same Hearer checking below bar between checks.
	s.sendsPCM()
	sharedHearer := NewHearer(s.client, EndOfTurn{MaxWaitMs: 1400}, slog.New(slog.DiscardHandler))
	var reportedMu sync.Mutex
	reportedCount := 0
	sharedHearer.OnCheck(func(Checked) {
		reportedMu.Lock()
		reportedCount++
		reportedMu.Unlock()
	})
	s.agent.hearer = sharedHearer
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	s.T().Cleanup(release)
	s.server.mu.Lock()
	s.server.decideGate = gate
	s.server.mu.Unlock()

	// Utterance 1 launches Check 1 (held on decideGate) and times out past cap+checkGrace so
	// Utterance 1 ends on fallback while Check 1 is still in flight.
	s.say(600, true)
	s.writes(1, stt.ModeFinal, "First utterance.")
	s.say(220, false)
	s.Eventually(func() bool {
		s.server.mu.Lock()
		defer s.server.mu.Unlock()
		return s.server.decideHeld == 1
	}, 2*time.Second, time.Millisecond)
	s.say(int((endAfter+checkGrace)/time.Millisecond)+40, false)
	_ = s.final()

	// Utterance 2 enters its first pause with high p_eot -> Check 1 passes (1 of 2 in a row).
	s.ending(0.999)
	s.say(600, true)
	s.writes(2, stt.ModeFinal, "Second utterance.")
	s.say(220, false)
	s.answered()

	// Release Utterance 1's stale Check 1 with low p_eot (0.1), and also have a second
	// floor sharing the same Hearer (even with the same participant ID) run a low-p_eot check.
	s.ending(0.1)
	release()
	other := NewFloor(s.client, nil, nil, slog.New(slog.DiscardHandler))
	otherAgent := &asking{hearer: sharedHearer}
	other.AskOnPauses(otherAgent)
	s.Require().NoError(other.Start(s.T().Context()))
	s.T().Cleanup(func() { _ = other.Close() })
	var at int
	var phase float64
	for range 30 {
		buf := make([]int16, frameSamples)
		for i := range buf {
			sec := float64(at) / SampleRate
			pitch := 150 + 30*math.Sin(2*math.Pi*0.5*sec) + 12*math.Sin(2*math.Pi*1.3*sec)
			phase += 2 * math.Pi * pitch / SampleRate
			val := 0.6*math.Sin(phase) + 0.25*math.Sin(2*phase) + 0.15*math.Sin(3*phase)
			env := 0.5 + 0.5*math.Pow(0.5+0.5*math.Sin(2*math.Pi*4.2*sec), 1.5)
			buf[i] = int16(24000 * val * env)
			at++
		}
		s.Require().NoError(other.ProcessAudio(stt.PcmData{Samples: buf, SampleRate: SampleRate, Channels: 1}, stt.Participant{ID: "p"}))
	}
	for range 12 {
		s.Require().NoError(other.ProcessAudio(stt.PcmData{Samples: make([]int16, frameSamples), SampleRate: SampleRate, Channels: 1}, stt.Participant{ID: "p"}))
	}
	// Wait deterministically until all 3 checks (Utterance 1 stale, Utterance 2 Check 1, and
	// other's check) have reported back on the client side.
	s.Eventually(func() bool {
		reportedMu.Lock()
		defer reportedMu.Unlock()
		return reportedCount >= 3
	}, 2*time.Second, time.Millisecond)

	// Utterance 2's second check at +300 ms must still complete 2-in-a-row and end the turn.
	s.ending(0.999)
	s.say(320, false)
	end := s.final()
	s.Equal(stt.ModeFinal, end.Mode)
	rulings := s.agent.rulings()
	s.Require().Len(rulings, 1)
	s.Equal(2, rulings[0].InARow, "neither stale Check 1 nor another floor's check may reset Utterance 2's inARow")
}

func (s *PausesSuite) TestOverAgentPauseDoesNotConsumeFirstPauseLogit() {
	// An over-agent pause must not increment freePauses; the first free-floor pause afterward
	// in the same utterance must still be counted as free pause #1.
	s.agent.speaks(true)
	s.server.mu.Lock()
	s.server.speakingDecision = `{"answer":"continue","answer_probability":0.95,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	s.server.unfinishedDecision = `{"answer":"continue","answer_probability":0.95,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	s.server.mu.Unlock()
	s.writes(1, stt.ModeReplacement, "hello")
	s.say(600, true)
	s.Eventually(func() bool { return s.transcriber.wroteWords(1) }, 2*time.Second, time.Millisecond)

	s.say(220, false)
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state == pauseStandingOverAgent
	}, 2*time.Second, time.Millisecond, "over-agent pause must stay open in Utterance 1")
	beforeFree, _, _ := s.counts()

	s.agent.speaks(false)
	s.ending(0.1)
	s.say(300, true)
	s.say(220, false)
	s.Eventually(func() bool {
		decisions, _, _ := s.counts()
		return decisions > beforeFree
	}, 2*time.Second, time.Millisecond)
	s.answered()

	s.server.mu.Lock()
	lastSpeaking := s.server.turns[len(s.server.turns)-1].Speaking
	s.server.mu.Unlock()
	s.False(lastSpeaking, "second pause must have been evaluated on the free floor")

	s.transcriber.mu.Lock()
	utt, freePauses, freeNum := s.transcriber.pause.utterance, s.transcriber.freePauses, s.transcriber.pause.freePauseNum
	s.transcriber.mu.Unlock()
	s.Equal(int64(1), utt, "both pauses must belong to Utterance 1")
	s.Equal(1, freePauses)
	s.Equal(1, freeNum, "first free-floor pause after an over-agent pause must still be free pause #1")
}
