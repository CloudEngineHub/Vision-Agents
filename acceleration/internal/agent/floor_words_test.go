package agent

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// endsAtOnce is a chorus-asr server's ruling that the turn has ended, at the first check.
const endsAtOnce = `{"answer":"respond","answer_probability":0.99,"p_eot":0.999,"options":[],"decide_ms":1,"ruling":{"disposition":"respond","floor":"continue"}}`

// ignoresAtOnce is a chorus-asr server's ruling that the turn has ended and is none for the agent.
const ignoresAtOnce = `{"answer":"ignore","answer_probability":0.99,"p_eot":0.999,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`

// floorRules has the agent joined next act on chorus-asr at a server ruling every check as
// decision, while the stub transcriber, another than chorus-asr's, writes its callers' words. It
// says how many decisions the server has answered.
func (s *AgentSuite) floorRules(decision string) *atomic.Int64 {
	var decided atomic.Int64
	ruling := floorServer(s.T(), decision)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ruling.Config.Handler.ServeHTTP(w, r)
		if r.URL.Path == "/v1/decide" {
			decided.Add(1)
		}
	}))
	s.T().Cleanup(srv.Close)
	s.floor, s.floorMode = audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act
	return &decided
}

// callerLine is a caller's line as the edge hears it: a voice the speech detector takes for
// speech, or quiet, over a line's faint noise, a 20 ms frame at a time, four times as fast as
// it is said.
type callerLine struct {
	s           *AgentSuite
	participant stt.Participant
	phase       float64
	at          int
	noise       uint32
}

func (l *callerLine) say(ms int, voiced bool) {
	l.sayPaced(ms, voiced, 5*time.Millisecond)
}

func (l *callerLine) sayPaced(ms int, voiced bool, pace time.Duration) {
	const rate = 16000
	for range ms / 20 {
		frame := make([]int16, rate/50)
		for i := range frame {
			l.noise = l.noise*1664525 + 1013904223
			frame[i] = int16((float64(l.noise>>16)/65535*2 - 1) * 16)
		}
		if voiced {
			// A wandering pitch, its harmonics and a syllable's rhythm.
			for i := range frame {
				second := float64(l.at) / rate
				pitch := 150 + 30*math.Sin(2*math.Pi*0.5*second) + 12*math.Sin(2*math.Pi*1.3*second)
				l.phase += 2 * math.Pi * pitch / rate
				value := 0.6*math.Sin(l.phase) + 0.25*math.Sin(2*l.phase) + 0.15*math.Sin(3*l.phase)
				envelope := 0.5 + 0.5*math.Pow(0.5+0.5*math.Sin(2*math.Pi*4.2*second), 1.5)
				frame[i] += int16(24000 * value * envelope)
				l.at++
			}
		}
		l.s.edge.inbound <- InboundAudio{Participant: l.participant, Audio: audio.PcmData{Samples: frame, SampleRate: rate, Channels: 1}}
		time.Sleep(pace)
	}
}

// transcriberWrites has the stub transcriber write words of run, as one that numbers its runs does.
// The words wait until the agent has read every frame said before them. The agent gives each
// frame to the floor before the transcriber (consumeEdge), so a real transcriber never writes the
// words of a frame that the floor has not heard. Words that overtake the frames in the edge's buffer
// start the floor's held-still clock up to 16 frames too early.
func (s *AgentSuite) transcriberWrites(participant stt.Participant, run int64, mode stt.Mode, text string) {
	s.eventually(func() bool { return len(s.edge.inbound) == 0 }, "the agent never read the audio said before the words")
	s.ears.emitter.Send(stt.Transcript{Participant: participant, Mode: mode, Utterance: run, Text: text, Language: "en",
		Confidence: 1, Provider: "stub", Model: "stub-model"})
}

// asksOverTheFloor has participant say text, the stub transcriber writing it, and pause, for a
// floor of chorus-asr's own to end the turn.
func (s *AgentSuite) asksOverTheFloor(participant stt.Participant, text string) {
	line := &callerLine{s: s, participant: participant}
	line.say(300, false)
	line.say(600, true)
	s.transcriberWrites(participant, 1, stt.ModeFinal, text)
	line.say(600, false)
}

// heardOnly waits for the conversation to have heard lines, and only them, then closes the agent
// and requires that it heard nothing more and answered each once.
func (s *AgentSuite) heardOnly(lines ...string) {
	s.T().Helper()
	s.eventually(func() bool { return slices.Equal(s.heardLines(), lines) }, "the lines heard were not "+`"`+lines[0]+`"`)
	s.eventually(func() bool { return len(s.model.turns()) == len(lines) }, "the lines heard were never answered")
	s.Require().NoError(s.agent.Close())
	s.Equal(lines, s.heardLines(), "heard more")
	s.Len(s.model.turns(), len(lines), "answered more than once")
}

// heardLines are the lines the conversation heard, in order.
func (s *AgentSuite) heardLines() []string {
	var lines []string
	for _, event := range s.reported() {
		if heard, ok := event.(Heard); ok {
			lines = append(lines, heard.Text)
		}
	}
	return lines
}

// Acting on chorus-asr with another transcriber, the turn ends where chorus-asr rules it did,
// at the caller's pause: the run of speech the transcriber ended at a breath mid-sentence is
// no turn, and the turn's words are all it wrote of the utterance, its final of the last run
// waited for.
func (s *AgentSuite) TestActingWithAnotherTranscriberARunItEndsMidSentenceIsNoTurn() {
	decided := s.floorRules(endsAtOnce)
	s.join(true)
	s.model.reply = []string{"Booked."}
	caller := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: caller}
	line.say(300, false)
	line.say(1200, true)
	s.transcriberWrites(caller, 1, stt.ModeReplacement, "A table for two at 7:30")
	s.transcriberWrites(caller, 1, stt.ModeFinal, "A table for two at 7:30, patio.")
	line.say(800, true)
	s.Empty(s.model.turns(), "answered while the caller was talking")
	s.transcriberWrites(caller, 2, stt.ModeReplacement, "peanut allergy")
	line.say(600, false)
	s.eventually(func() bool { return decided.Load() > 0 }, "chorus-asr was never asked about the pause")
	s.Empty(s.model.turns(), "answered before the transcriber settled the words")
	s.True(s.agent.actsOnChorusASR(), "the loop's contract is kept")
	s.transcriberWrites(caller, 2, stt.ModeFinal, "Peanut allergy.")

	s.heardOnly("A table for two at 7:30, patio. Peanut allergy.")
}

// The transcriber's words holding still while the caller talks on are no pause: the turn is
// answered after chorus-asr rules on the caller's pause, on the words as they stood when no
// final came in finalWait.
func (s *AgentSuite) TestActingWithAnotherTranscriberWordsHoldingStillAreNoPause() {
	decided := s.floorRules(endsAtOnce)
	s.join(true)
	caller := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: caller}
	line.say(300, false)
	line.say(600, true)
	s.transcriberWrites(caller, 1, stt.ModeReplacement, "I'd like to book a table")
	// 800 ms of voiced audio stays below audiofloor's noisy-room held-still bound (1100 ms),
	// while real-time pacing (800 ms wall clock) exceeds cadence's gap (350 ms), proving cadence
	// does not end the turn on words holding still while the caller is still talking.
	line.sayPaced(800, true, 20*time.Millisecond)
	s.Zero(decided.Load(), "chorus-asr was asked while the caller was talking")
	s.Empty(s.model.turns(), "answered while the caller was talking")
	line.say(600, false)

	s.heardOnly("I'd like to book a table")
}

// A final that comes after chorus-asr ruled the turn over, correcting what the transcriber had
// written of it, is waited for: the turn is answered on the final.
func (s *AgentSuite) TestActingWithAnotherTranscriberALateFinalIsWaitedFor() {
	decided := s.floorRules(endsAtOnce)
	s.join(true)
	caller := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: caller}
	line.say(300, false)
	line.say(1200, true)
	s.transcriberWrites(caller, 1, stt.ModeReplacement, "a table at seven thirty")
	line.say(600, false)
	s.eventually(func() bool { return decided.Load() > 0 }, "chorus-asr was never asked about the pause")
	s.Empty(s.model.turns(), "answered before the transcriber's final")
	s.transcriberWrites(caller, 1, stt.ModeFinal, "A table at 7:13.")

	s.heardOnly("A table at 7:13.")
}

// A chorus-asr server that can't rule has its floor step aside: the transcriber writing the
// words ends the turns, as with no floor, and the loop's contract goes with it.
func (s *AgentSuite) TestActingWithAnotherTranscriberAServerThatCantRuleLeavesTheTurnsToIt() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"error":"no policy for this model"}`))
	}))
	s.T().Cleanup(srv.Close)
	s.floor, s.floorMode = audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act
	s.join(true)
	caller := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: caller}
	line.say(300, false)
	s.eventually(s.agent.actsOnChorusASR, "chorus-asr never ruled on the caller's floor")
	line.say(600, true)
	line.say(400, false)
	s.eventually(func() bool { return !s.agent.actsOnChorusASR() }, "the contract was kept with no floor to keep it")

	s.transcriberWrites(caller, 2, stt.ModeFinal, "What time do you open?")
	s.heardOnly("What time do you open?")
}

// The floor numbers the caller's utterances itself, and numbers on when the transcriber writing
// their words fails over: a stop ruled before it is still spent on the utterance it was ruled in,
// whose words the next transcriber writes.
func (s *AgentSuite) TestAStopIsSpentOnTheFloorsUtteranceAfterItsTranscriberFailsOver() {
	s.backup = newStubSTT()
	s.logs = &logLines{}
	s.floorRules(endsAtOnce)
	s.join(true)
	participant := stt.Participant{ID: "alice"}
	s.model.reply = nil
	s.asksOverTheFloor(participant, "tell me a long story")
	s.eventually(func() bool { return countOf[Responding](s.reported()) == 1 && len(s.model.requests()) == 1 }, "the reply never started")
	s.heardSomeOf(s.model.requests()[0].ID)
	s.replyWentOut()
	s.stopsIn(participant, 2)

	s.transcriberRefuses()
	s.model.reply, s.model.then = []string{"[ignore]"}, []string{"[ignore]"}
	s.asksOverTheFloor(participant, "Stop.")

	s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the stop's words were never put to the reply model")
	s.True(s.askedAfterAStop(1), "the stop was forgotten, and its words were taken for a new turn")
}

// A floor's late final is its own transcriber's too, so it does not silence the first utterance of
// the floor that took over.
func (s *AgentSuite) TestALateFinalOfAReplacedFloorDoesNotSilenceTheNextOnesFirstUtterance() {
	s.floorRules(endsAtOnce)
	s.join(true)
	participant := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: participant}
	line.say(300, false)
	line.say(600, true)
	s.transcriberWrites(participant, 1, stt.ModeReplacement, "My name is")
	line.say(600, false)

	replaced := s.leavesAndComesBack(participant)
	s.transcribes(replaced, participant, stt.ModeFinal, 1, "My name is Dana.")
	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the late final was never answered")
	s.asksOverTheFloor(participant, "What name did I tell you?")

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 2 }, "what the new transcriber heard was never answered")
}

// ignoredByTheFloor has chorus-asr ignore a caller's "So exactly." with the agent quiet, the
// reply model set to open its reply with reply, and waits for the words to be heard.
func (s *AgentSuite) ignoredByTheFloor(reply string) {
	s.floorRules(ignoresAtOnce)
	s.join(true)
	s.model.reply = []string{reply}
	s.asksOverTheFloor(stt.Participant{ID: "alice"}, "So exactly.")
	s.eventually(func() bool { return slices.Equal(s.heardLines(), []string{"So exactly."}) }, "the words were never ruled on")
}

// The reply model is the second opinion on words chorus-asr ignored with the agent quiet, told
// what chorus-asr made of them. Agreeing, nothing is said, and the
// words are set aside as chorus-asr had them: heard, and no turn in the history.
func (s *AgentSuite) TestActingOnChorusASRAReplyThatAgreesWithItsIgnoreSaysNothing() {
	s.ignoredByTheFloor("[ignore]")

	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the reply model was never asked")
	told := slices.ContainsFunc(s.model.requests()[0].Input, func(message llm.Message) bool {
		return strings.Contains(message.Content, harness.HeardIgnoredNote)
	})
	s.True(told, "the reply model was not told chorus-asr ignored the words")
	edge := s.edge
	s.Never(func() bool { return len(edge.heard()) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"words both models ignored were answered")
	s.Len(s.model.requests(), 1, "the reply model was asked again about the same words")
	s.Empty(harness.WithoutNotes(s.agent.History()))
}

// Session test-8a88d5dd: chorus-asr ignored "So Exactly.", the caller agreeing with the agent,
// which it cannot tell from the room without the conversation. The reply model reads the
// conversation, and its [respond] answers the caller.
func (s *AgentSuite) TestActingOnChorusASRTheReplyAnswersWordsItIgnoredThatWereForTheAgent() {
	s.ignoredByTheFloor("[respond] Glad we agree.")

	s.eventually(func() bool { return len(s.edge.heard()) > 0 }, "the caller's words were never answered")
	s.Len(s.model.requests(), 1, "the reply that ruled is the reply spoken")
	history := harness.WithoutNotes(s.agent.History())
	s.Require().Len(history, 2)
	s.Equal("So exactly.", history[0].Content)
	s.Equal("Glad we agree.", history[1].Content, "the tag is never part of the reply")
}

// talkedThrough has the agent mid-line, its voice never finishing, when a caller says words
// that chorus-asr lets it talk through, with the reply model set to open with reply and then,
// for a request after it, to say then. It returns what lets the voice finish.
func (s *AgentSuite) talkedThrough(words, reply, then string) (release chan struct{}) {
	held, release := make(chan struct{}), make(chan struct{})
	s.floorRules(ignoresAtOnce)
	s.joinWithVoice(true, func(voice *stubTTS) tts.TTS { return newHeldCompletionTTS(voice, held, release) })
	s.model.reply, s.model.then = []string{reply}, []string{then}
	s.Require().NoError(s.agent.Say(s.ctx, "Once upon a time there was a fox who lived by a river."))
	<-held
	s.asksOverTheFloor(stt.Participant{ID: "alice"}, words)
	s.eventually(func() bool { return slices.Equal(s.heardLines(), []string{words}) }, "the words were never ruled on")
	return release
}

// Session test-d3ca41d7: chorus-asr let the agent talk through "Can you stop?" and it told
// its story for 18 s more. The reply model is asked about words said over the agent that
// chorus-asr ignored, and its [respond] stops the agent, which then answers them.
func (s *AgentSuite) TestActingOnChorusASRTheReplyModelStopsTheAgentOverWordsItTalkedThrough() {
	release := s.talkedThrough("Can you stop?", "[respond]", "Sure, I'll stop.")
	defer close(release)

	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the agent talked on over the caller's stop")
	s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the caller's words were never answered")
	told := slices.ContainsFunc(s.model.requests()[0].Input, func(message llm.Message) bool {
		return strings.Contains(message.Content, harness.TalkedThroughNote)
	})
	s.True(told, "the reply model was not told chorus-asr let the agent talk through the words")
	input := harness.WithoutNotes(s.model.requests()[1].Input)
	s.Equal("Can you stop?", input[len(input)-1].Content, "the answer is to the words that stopped the agent")
}

// An acknowledgement in words ("that makes sense") is no reason to stop: the reply model
// agrees with chorus-asr, the agent talks on, and the words are kept as chorus-asr had them.
func (s *AgentSuite) TestActingOnChorusASRTheReplyModelAgreeingLetsTheAgentTalkOn() {
	release := s.talkedThrough("That makes sense.", "[ignore]", "unused")
	defer close(release)

	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the reply model was never asked")
	s.never(func() bool { return countOf[Interrupted](s.reported()) > 0 },
		"the agent was stopped over words both models ignored")
	s.Len(s.model.requests(), 1, "the reply model was asked again about the same words")
}

// A murmur over the agent is somebody listening: the reply model is not asked about it.
func (s *AgentSuite) TestActingOnChorusASRAMurmurTalkedThroughIsNotPutToTheReplyModel() {
	release := s.talkedThrough("Mm-hmm.", "[respond]", "unused")
	defer close(release)

	s.never(func() bool { return len(s.model.requests()) > 0 || countOf[Interrupted](s.reported()) > 0 },
		"a murmur over the agent was put to the reply model")
}

// Non-chorus agents hear the transcriber as they always have: no floor of chorus-asr's, and its
// words holding still are put to the flow controller.
func (s *AgentSuite) TestWithoutChorusASRTheTranscribersWordsHoldingStillAreATurn() {
	s.onFakeClock(func() {
		s.join(true)
		caller := stt.Participant{ID: "alice"}
		s.speak(caller)
		s.transcriberWrites(caller, 1, stt.ModeReplacement, "what time do you open")
		s.eventually(func() bool { return len(s.model.turns()) == 1 }, "the words that held still were never answered")
		s.Nil(s.agent.audioFloor)
		s.False(s.agent.actsOnChorusASR())
	})
}

// Session test-ebb97f0e: when the transcriber writing a participant's words disconnects
// mid-utterance while chorus-asr rules on the floor (e.g. right after shortening a reply),
// any open or settled words buffered on the floor must be flushed as a final before the floor
// closes, rather than silently dropped while the caller waits and gets an idle check-in.
func (s *AgentSuite) TestActingOnChorusASRFlushesOpenWordsWhenTranscriberDropsMidUtterance() {
	s.floorRules(endsAtOnce)
	s.join(true)
	participant := stt.Participant{ID: "alice"}

	// Turn 1: caller asks a question and agent starts replying.
	s.asksOverTheFloor(participant, "Can you tell me something in Japanese?")
	s.eventually(func() bool { return len(s.model.turns()) == 1 }, "the first turn was never answered")
	s.replyWentOut()
	s.edge.holdSpeech(true)
	turnID := s.agent.floor().Speaking
	s.Require().NotEmpty(turnID)

	// Caller interrupts (shorten) and starts a follow-up that only reaches an interim before
	// the STT session disconnects.
	line := &callerLine{s: s, participant: participant}
	line.say(400, true)
	s.transcriberWrites(participant, 2, stt.ModeReplacement, "And now in Spanish")
	s.agent.perform(Action{Kind: ActShorten, Participant: participant, TurnID: turnID,
		Interruption: interruption{cause: causeShortened, words: "And now in Spanish"}})
	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the shortened reply was never cut")
	s.edge.holdSpeech(false)

	// STT disconnects mid-utterance without emitting a final; the next audio opens a new one.
	cut := s.ears
	s.ears = newStubSTT()
	cut.emitter.Send(stt.Disconnected{Provider: "stub", Model: "stub-model", Reason: "eof", Clean: false})

	// The buffered partial must be flushed and answered rather than lost.
	s.eventually(func() bool {
		return slices.Contains(s.heardLines(), "And now in Spanish")
	}, "the open words were lost when the transcriber dropped")
	s.eventually(func() bool { return len(s.model.turns()) == 2 }, "the flushed utterance was never answered")
	second := harness.WithoutNotes(s.model.turns()[1].Input)
	s.Equal("And now in Spanish", second[len(second)-1].Content)

	// A subsequent turn after STT reopens on the next audio frame works normally.
	s.asksOverTheFloor(participant, "Thanks, that helps.")
	s.eventually(func() bool { return len(s.model.turns()) == 3 }, "the turn after STT reopened was never answered")
	third := harness.WithoutNotes(s.model.turns()[2].Input)
	s.Equal("Thanks, that helps.", third[len(third)-1].Content)
}

// Echo must be stripped in consumeSTT before audiofloor.Heard can slice a long run with
// pastWords; otherwise an echo run whose prefix timed out leaves a short tail under
// echoWords (e.g. "step rundown.") that droppingEcho in consumeFloor cannot recognize.
func (s *AgentSuite) TestEchoRunIsDroppedInConsumeSTTBeforeFloorCanSliceIt() {
	s.floorRules(ignoresAtOnce)
	s.join(true)
	// Unified second opinion agrees with Chorus's ignore on the first partial, leaving
	// the agent's in-flight line ("Here's the five-step rundown...") intact.
	s.model.reply = []string{"[ignore]"}
	participant := stt.Participant{ID: "alice"}

	// Put the agent in the middle of speaking the echoed sentence (as in a real reply).
	s.agent.mu.Lock()
	s.agent.saying = "Here's the five-step rundown of how a commercial jet engine works."
	s.agent.voiceOut = voiceOut{from: time.Now().Add(-3 * time.Second), to: time.Now().Add(5 * time.Second)}
	s.agent.mu.Unlock()

	// Run 3 begins with a misheard 2-word fragment ("Here's the -- I've") that times out on
	// finalWait (setting spentText), then finishes with the full 5-word echo.
	line := &callerLine{s: s, participant: participant}
	line.say(400, true)
	s.transcriberWrites(participant, 3, stt.ModeReplacement, "Here's the -- I've")
	line.say(260, false)
	s.eventually(func() bool {
		return slices.Contains(s.heardLines(), "Here's the -- I've")
	}, "first timed-out partial never settled")

	line.say(400, true)
	s.transcriberWrites(participant, 3, stt.ModeFinal, "Here's the -- five step rundown.")
	line.say(260, false)

	// Without consumeSTT echo stripping before floor.Heard, pastWords slices the full echo
	// down to "step rundown." (2 words < echoWords) and delivers it as a new Heard turn.
	s.never(func() bool {
		return slices.ContainsFunc(s.heardLines(), func(line string) bool {
			return strings.Contains(strings.ToLower(line), "step rundown")
		})
	}, "sliced echo tail leaked past consumeSTT into Heard")
}

// A server-initiated Clean: true WebSocket close (RFC 6455 1000/1001) must still drop the
// dead listener and flush buffered floor words so the participant is not left deaf.
func (s *AgentSuite) TestCleanServerDisconnectDropsListenerAndReopensOnNextAudio() {
	s.floorRules(endsAtOnce)
	s.join(true)
	participant := stt.Participant{ID: "alice"}

	s.asksOverTheFloor(participant, "First turn")
	s.eventually(func() bool { return len(s.model.turns()) == 1 }, "first turn never answered")

	// Start a second utterance, then server closes the STT socket cleanly (1000/1001).
	line := &callerLine{s: s, participant: participant}
	line.say(300, true)
	s.transcriberWrites(participant, 2, stt.ModeReplacement, "Buffered before clean close")

	cut := s.ears
	s.ears = newStubSTT()
	cut.emitter.Send(stt.Disconnected{Provider: "stub", Model: "stub-model", Reason: "normal closure", Clean: true})

	s.eventually(func() bool {
		return slices.Contains(s.heardLines(), "Buffered before clean close")
	}, "buffered words were not flushed on server-initiated clean close")

	// Next audio must open the replacement STT session and answer normally.
	s.asksOverTheFloor(participant, "Still listening")
	s.eventually(func() bool { return len(s.model.turns()) == 3 }, "participant stayed deaf after clean disconnect")
}

// When chorus-asr's floor has stepped aside and the external transcriber fails over to a backup
// model that restarts utterance numbering at 1, consumeSTT must renumber converse/cadence so
// the backup model's first final is not dropped as a restatement of the previous utterance 1.
func (s *AgentSuite) TestSTTFailoverWhileFloorSteppedAsideRenumberedNextTurn() {
	s.onFakeClock(func() {
		s.floor = audiofloor.New("http://chorus.test", audiofloor.PCM, &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/v1/info":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(floorInfo)),
					}, nil
				case "/v1/agents":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"agent":"a"}`)),
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusNotImplemented,
						Header:     http.Header{"Content-Type": []string{"text/plain"}},
						Body:       io.NopCloser(strings.NewReader("unsupported")),
					}, nil
				}
			}),
		})
		s.floorMode = audiofloor.Act
		s.join(true)

		participant := stt.Participant{ID: "alice"}
		line := &callerLine{s: s, participant: participant}
		line.sayPaced(240, false, time.Millisecond)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never started for participant")
		line.sayPaced(200, true, time.Millisecond)
		line.sayPaced(300, false, time.Millisecond)
		s.eventually(func() bool { return !s.agent.actsOnChorusASR() }, "floor never stepped aside on 501")

		// Turn 1 on primary external STT (utterance 1).
		s.transcriberWrites(participant, 1, stt.ModeFinal, "Hello")
		s.eventually(func() bool { return len(s.model.turns()) == 1 }, "first turn after step-aside never answered")
		s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 }, "first reply never finished")

		// Primary external STT fails over to a backup model that restarts utterance numbering at 1.
		s.ears.emitter.Send(stt.Failover{From: "stub", Provider: "backup", Model: "backup-model"})
		s.transcriberWrites(participant, 1, stt.ModeFinal, "What is my balance?")
		s.eventually(func() bool {
			return len(s.model.turns()) == 2 && slices.Contains(s.heardLines(), "What is my balance?")
		}, "turn after STT failover while floor stepped aside was dropped as a restatement")
	})
}

// A pause-check ruling left unconsumed in audioFloor.checked by an afterStop turn must not
// hijack a later utterance that happens to end with the same word when v.floors[participant]
// is active.
func (s *AgentSuite) TestStaleStoppedOnRulingDoesNotHijackLaterUtterance() {
	s.onFakeClock(func() {
		const stopRuling = `{"answer":"stop","answer_probability":0.96,"options":[{"name":"stop","p":0.96},{"name":"shorten","p":0.02},{"name":"continue","p":0.02},{"name":"ignore","p":0}],"ruling":{"disposition":"respond","floor":"stop"}}`
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		var freeChecks atomic.Int32
		s.floor = audiofloor.New("http://chorus.test", audiofloor.PCM, &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.Path {
				case "/v1/info":
					body = floorInfo
				case "/v1/agents":
					body = `{"agent":"a"}`
				case "/v1/decide":
					raw, _ := io.ReadAll(r.Body)
					if bytes.Contains(raw, []byte(`"speaking":true`)) {
						body = stopRuling
					} else {
						switch freeChecks.Add(1) {
						case 1:
							body = endsAtOnce
						case 2:
							return &http.Response{
								StatusCode: http.StatusInternalServerError,
								Header:     http.Header{"Content-Type": []string{"text/plain"}},
								Body:       io.NopCloser(strings.NewReader("transient error")),
							}, nil
						default:
							body = ignoresAtOnce
						}
					}
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		})
		s.floorMode = audiofloor.Act
		s.join(true)

		alice := stt.Participant{ID: "alice"}
		edge.holdSpeech(true)
		s.Require().NoError(s.agent.Say(s.ctx, "Here is the full weather forecast for Lisbon tomorrow."))
		s.eventually(func() bool { return countOf[Said](s.reported()) == 1 }, "the line was never said")
		s.replyWentOut()

		// Utterance 1: caller says "Stop." over the agent. checkOver interrupts the reply and
		// records stoppedOn{utterance: 1, words: "Stop."}; the free-floor pause check returns
		// Ignore and stores utterance 1's ruling in audioFloor.checked, which Agent.ask leaves
		// unconsumed because ready.Stopped takes the afterStop path.
		s.model.reply = []string{"[ignore]"}
		line := &callerLine{s: s, participant: alice}
		line.sayPaced(240, false, time.Millisecond)
		line.sayPaced(400, true, time.Millisecond)
		s.transcriberWrites(alice, 1, stt.ModeReplacement, "Stop.")
		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "stop never interrupted reply")
		s.transcriberWrites(alice, 1, stt.ModeFinal, "Stop.")
		line.sayPaced(300, false, time.Millisecond)
		s.eventually(func() bool { return freeChecks.Load() >= 1 && slices.Contains(s.heardLines(), "Stop.") }, "utterance 1 never settled")

		// Utterance 2 (within ruledFor = 5 s): ends with the same word "stop", and its own
		// pause check hits a transient 500 -> pauseFailedFallback -> endOnWords. ruledFirst.Hear
		// must ask chorus-asr (freeChecks == 3 -> Ignore) instead of reusing utterance 1's stale
		// Respond ruling. With Ignore, the reply model is only asked as a second opinion carrying
		// HeardIgnoredNote rather than answering directly as a Respond turn.
		s.model.reply = []string{"[ignore]"}
		reqsBefore := len(s.model.requests())
		line.sayPaced(300, true, time.Millisecond)
		s.transcriberWrites(alice, 2, stt.ModeFinal, "Next bus stop.")
		line.sayPaced(400, false, time.Millisecond)
		s.eventually(func() bool { return freeChecks.Load() >= 3 }, "utterance 2 was hijacked by utterance 1's stale Respond ruling instead of asking chorus-asr")
		s.eventually(func() bool { return len(s.model.requests()) > reqsBefore }, "second-opinion request for ignored utterance 2 never ran")
		reqs := s.model.requests()
		told := slices.ContainsFunc(reqs[len(reqs)-1].Input, func(message llm.Message) bool {
			return strings.Contains(message.Content, harness.HeardIgnoredNote)
		})
		s.True(told, "utterance 2 was answered directly as Respond instead of ruled Ignore by chorus-asr")
	})
}
