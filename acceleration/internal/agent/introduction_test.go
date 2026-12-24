package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

const (
	introduced  = "The caller has been introduced and transferred, and you have left the call."
	transferred = "The caller has been transferred and you have left the call."
	leftText    = "That did not work: the person you transferred the caller to joined and then left, so you are still on " +
		"the call with the caller. "
	personLeft = leftText + mayTryAgain
	toolFailed = "That did not work: the tool failed. "

	blankSummary = `{"destination":"Sales","summary":" "}`

	annaGreets   = "Good morning, Anna speaking"
	closeTheDoor = "close the door please"
	whoIsCalling = "who is calling please"
	iAmBusy      = "sorry I am busy"
	yesBookIt    = "yes please, book it"
	herWordsLost = "the transcript lost her words"
)

// introduces has a person answer a warm transfer. It returns the turn of the introduction once the
// voice has the text and has sent no sound.
func (s *AgentSuite) introduces() string {
	s.ringsWarm(warmTransfer)
	return s.joinsAndIsIntroduced()
}

// joinsAndIsIntroduced does the same as introduces, for a phone that already rings.
func (s *AgentSuite) joinsAndIsIntroduced() string {
	s.silencesVoice(true)
	s.speak(human)
	return s.awaitsIntroduction()
}

// silencesVoice has the voice take text and send no sound, until it is called with false.
func (s *AgentSuite) silencesVoice(silent bool) {
	s.voice.mu.Lock()
	defer s.voice.mu.Unlock()
	s.voice.silent = silent
}

func (s *AgentSuite) awaitsIntroduction() string {
	s.eventually(func() bool { return s.spokenText(aliceSummary) }, "the human was never introduced")
	said := s.voice.spoken()
	return said[len(said)-1].ID
}

// finishesSaying has the voice send the rest of a turn.
func (s *AgentSuite) finishesSaying(turnID string) {
	s.synthesises(turnID)
	s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID, Characters: int64(len(aliceSummary)), AudioDurationMs: 10})
}

// interruptsIntroduction has the API interrupt the introduction, and the voice report that it stopped.
func (s *AgentSuite) interruptsIntroduction(turnID string) {
	s.agent.Interrupt()
	s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID, Interrupted: true})
}

// overhears gives the agent a chorus-asr ruling on what a participant has said while still talking.
func (s *AgentSuite) overhears(participant stt.Participant, words string, floor harness.Floor) {
	s.agent.setPausesAsked(participant.ID, true)
	pauseAsker{s.agent}.Overheard(participant, audiofloor.Ruled{
		Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Wait, Floor: floor}},
		Words: words, Utterance: 1, Began: time.Now(),
	})
}

func (s *AgentSuite) rulesOnTheFloor(ruling string) {
	s.flow.mu.Lock()
	defer s.flow.mu.Unlock()
	s.flow.reply = []string{ruling}
}

// Each row is one way the router lets speech stop the agent.
func (s *AgentSuite) TestSpeechDoesNotCutAnIntroduction() {
	for name, talks := range map[string]func(){
		"settled, a greeting": func() { s.says(human, "Hello, this is Anna") },
		"settled, the caller": func() { s.says(alice, "wait, one more thing") },
		"settled, a word":     func() { s.says(human, "Hello?") },
		"settled, a question, shortens": func() {
			s.rulesOnTheFloor(`{"disposition":"respond","floor":"shorten"}`)
			s.says(human, "who is calling please?")
		},
		"talking, a name": func() {
			s.rulesOnTheFloor(`{"disposition":"wait","floor":"stop"}`)
			s.mutters(human, "Bob Miller from sales")
		},
		"talking, chorus-asr":                 func() { s.overhears(human, "hi there, how can I", harness.Stop) },
		"talking, chorus-asr, the caller":     func() { s.overhears(alice, "no wait, is that", harness.Stop) },
		"shortened, chorus-asr":               func() { s.overhears(human, "this is", harness.Shorten) },
		"shortened, chorus-asr, the caller":   func() { s.overhears(alice, "and also my", harness.Shorten) },
		"settled, chorus-asr hears the human": func() { s.agent.setPausesAsked(human.ID, true); s.says(human, "Sales, good morning") },
	} {
		for moment, someWentOut := range map[string]bool{"before the first frame": false, "in the middle": true} {
			s.Run(name+", "+moment, func() {
				s.onFakeClock(func() {
					turnID := s.introduces()
					asked := len(s.model.requests())
					if someWentOut {
						s.heardSomeOf(turnID)
					}

					talks()

					time.Sleep(3 * time.Second)
					s.Zero(s.voice.interrupted(), "the voice was told to stop")
					s.Zero(countOf[Interrupted](s.reported()))
					s.Zero(countOf[OverlapDecided](s.reported()), "somebody was given a floor that nobody can take")
					s.False(slices.ContainsFunc(s.reported(), func(event Event) bool {
						decided, ok := event.(Decided)
						return ok && strings.HasPrefix(decided.TurnID, overlapPrefix)
					}), "the model was asked about a floor that nobody can take")
					s.False(s.left(), "the agent left before the introduction ended")
					s.finishesSaying(turnID)
					s.eventually(s.left, "the agent stayed on a call it had handed over")
					s.Equal([]string{introduced}, resultsOf(s.reported()))
					s.Len(s.model.requests(), asked, "the agent began a reply that its own leaving cuts")
				})
			})
		}
	}
}

func (s *AgentSuite) TestSpeechDoesNotPauseAnIntroduction() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.heardSomeOf(turnID)

		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		s.False(s.agent.canSoftPauseLocked(turnID))
	})
}

func (s *AgentSuite) TestARulingFromBeforeTheIntroductionDoesNotCutIt() {
	for _, cause := range []string{causeSettled, causeTalking, causeUnheard, causeShortened} {
		s.Run(cause, func() {
			s.onFakeClock(func() {
				turnID := s.introduces()

				s.agent.perform(Action{Kind: ActInterrupt, Participant: alice, Interruption: interruption{cause: cause}})

				s.Zero(s.voice.interrupted())
				s.finishesSaying(turnID)
				s.eventually(s.left, "the agent stayed on a call it had handed over")
				s.Equal([]string{introduced}, resultsOf(s.reported()))
			})
		})
	}
}

// wasHeard reports whether the transcript of the call has the words.
func (s *AgentSuite) wasHeard(words string) bool {
	return slices.ContainsFunc(s.reported(), func(event Event) bool {
		heard, ok := event.(Heard)
		return ok && strings.Contains(heard.Text, words)
	})
}

// onlyTheTranscriptHas checks that the words are in the transcript and that the model never gets them.
func (s *AgentSuite) onlyTheTranscriptHas(words ...string) {
	for _, said := range words {
		s.True(s.wasHeard(said), "the transcript lost: "+said)
	}
	s.neverReachesTheModel(words...)
}

// neverReachesTheModel checks that no request to the model has the words, the next turn included, and that
// the next turn is answered.
func (s *AgentSuite) neverReachesTheModel(words ...string) {
	const next = "what happens now"
	s.says(alice, next)
	time.Sleep(10 * time.Second)
	requests := s.model.requests()
	var read []string
	for _, request := range requests {
		for _, message := range request.Input {
			read = append(read, message.Content)
		}
	}
	for _, said := range words {
		s.NotContains(strings.Join(read, "\n"), said)
		s.False(s.inHistory(said), "the history has: "+said)
	}
	last := requests[len(requests)-1].Input
	s.True(slices.ContainsFunc(last, func(m llm.Message) bool { return strings.Contains(m.Content, next) }), "the next turn was not answered")
}

// talksOverAnIntroductionThat has people talk before the introduction, in the wait for it and over it. It
// then ends the introduction, and checks what the model reads after that.
func (s *AgentSuite) talksOverAnIntroductionThat(ends func(turnID string)) {
	const twice = "hello? are you there?"
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(3 * time.Second)
		s.isAnsweredWhileItRings()
		time.Sleep(3 * time.Second)
		s.silencesVoice(true)
		asked := len(s.model.requests())
		s.personJoins()
		s.says(human, annaGreets)
		s.says(alice, twice)
		turnID := s.awaitsIntroduction()
		s.says(human, whoIsCalling)
		time.Sleep(time.Second)
		s.heardSomeOf(turnID)
		s.says(alice, "I also want a discount")
		time.Sleep(time.Second)
		s.Len(s.model.requests(), asked, "the agent began a reply over its introduction")
		dropped := []string{annaGreets, whoIsCalling, "I also want a discount"}
		for _, words := range dropped {
			s.True(s.wasHeard(words), "the transcript lost: "+words)
		}
		s.silencesVoice(false)

		ends(turnID)

		time.Sleep(10 * time.Second)
		s.False(s.left(), "the agent left the caller")
		s.neverReachesTheModel(dropped...)
		s.says(alice, twice)
		time.Sleep(5 * time.Second)
		var said []string
		for _, message := range harness.WithoutNotes(s.history()) {
			if message.Role == llm.User && !strings.HasPrefix(message.Content, "The transfer call") {
				said = append(said, message.Content)
			}
		}
		s.Equal([]string{"I want a person", twice, "what happens now", twice}, said)
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetWhatPeopleSayOverAnIntroductionThatIsInterrupted() {
	s.talksOverAnIntroductionThat(func(turnID string) {
		s.interruptsIntroduction(turnID)
		s.eventually(func() bool { return s.spokenText("I am still here.") }, "the people on the call heard only silence")
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetWhatPeopleSayOverAnIntroductionWhenThePersonLeaves() {
	s.talksOverAnIntroductionThat(func(turnID string) {
		s.leavesTheOthersHeard(human)
		s.finishesSaying(turnID)
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetWhatPeopleSayOverAnIntroductionWhenVoiceRestarts() {
	s.talksOverAnIntroductionThat(func(string) {
		before := s.agent
		s.Require().NoError(before.Close())
		s.join(true)
		s.agent.Continue(before)
		s.speak(alice)
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetAGreetingBeforeAnIntroductionThatTheVoiceRefuses() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(time.Second)
		s.voice.mu.Lock()
		s.voice.refuses = errors.New("the voice is down")
		s.voice.mu.Unlock()
		s.personJoins()
		s.says(human, annaGreets)
		s.awaitToolRan()
		s.voice.mu.Lock()
		s.voice.refuses = nil
		s.voice.mu.Unlock()
		time.Sleep(3 * time.Second)

		s.onlyTheTranscriptHas(annaGreets)
	})
}

// utters sends one more revision of a numbered utterance.
func (s *AgentSuite) utters(participant stt.Participant, utterance int64, mode stt.Mode, words string) {
	s.ears.emitter.Send(stt.Transcript{Participant: participant, Utterance: utterance, Mode: mode, Text: words, Language: "en", Confidence: 1})
}

func (s *AgentSuite) TestTheModelDoesNotGetASentenceThatEndsAfterThePersonJoined() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(time.Second)
		s.agent.converse.keepAside(alice.ID, closeTheDoor)
		s.silencesVoice(true)
		s.speak(human)
		s.utters(alice, 7, stt.ModeReplacement, "can you also")
		s.eventually(func() bool { return len(transferredIn(s.reported())) == 1 }, "nobody joined")
		s.utters(alice, 7, stt.ModeFinal, "can you also check my bill")
		turnID := s.awaitsIntroduction()
		s.silencesVoice(false)

		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)

		s.onlyTheTranscriptHas("can you also check my bill")
		requests := s.model.requests()
		read := fmt.Sprint(requests[len(requests)-1].Input)
		s.Contains(read, closeTheDoor, "the next reply to the caller does not read what they said before")
	})
}

// goesOnAfterTheIntroduction has the person begin a sentence over the introduction and end it after the cut.
func (s *AgentSuite) goesOnAfterTheIntroduction(begins func(turnID string)) {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(3 * time.Second)
		// The caller gets an answer while the phone rings, so the model no longer waits for the transfer tool.
		s.isAnsweredWhileItRings()
		time.Sleep(3 * time.Second)
		turnID := s.joinsAndIsIntroduced()
		begins(turnID)
		s.utters(human, 7, stt.ModeReplacement, iAmBusy)
		s.eventually(func() bool { return s.wasHeard(iAmBusy) }, "her words are not in the transcript")
		s.silencesVoice(false)
		s.edge.holdSpeech(false)
		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)

		s.utters(human, 7, stt.ModeFinal, iAmBusy+" call me later")
		time.Sleep(5 * time.Second)

		s.True(s.inHistory("call me later"), "the rest was not answered")
		s.onlyTheTranscriptHas(iAmBusy)
	})
}

func (s *AgentSuite) TestTheModelGetsOnlyTheRestOfASentenceThatGoesOnAfterTheIntroduction() {
	s.goesOnAfterTheIntroduction(func(string) {})
}

// The voice has sent all the sound, and the people on the call still hear the end of it.
func (s *AgentSuite) TestTheModelGetsOnlyTheRestOfASentenceThatBeganOverTheLastWordsOfTheIntroduction() {
	s.goesOnAfterTheIntroduction(func(turnID string) {
		s.rulesOnTheFloor(`{"disposition":"respond","floor":"shorten"}`)
		s.edge.holdSpeech(true)
		s.finishesSaying(turnID)
		time.Sleep(time.Second)
	})
}

// Words that nobody has ruled on when the introduction ends are an ordinary turn after it.
func (s *AgentSuite) TestWordsRuledOnAfterTheIntroductionAreAnsweredOnce() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		ruling := make(chan struct{})
		s.flow.mu.Lock()
		s.flow.holdCreate = ruling
		s.flow.mu.Unlock()
		s.says(human, whoIsCalling)
		time.Sleep(time.Second)
		s.silencesVoice(false)
		s.interruptsIntroduction(turnID)
		time.Sleep(time.Second)

		close(ruling)
		time.Sleep(10 * time.Second)

		s.Equal(1, strings.Count(s.historyWith(llm.User), whoIsCalling))
		requests := s.model.requests()
		s.Len(requests, 2, "the words and the end of the transfer did not get one reply")
	})
}

// beganAnAnswer has the caller speak while the phone rings, and returns the turn of the answer while the
// voice has sent only some of it.
func (s *AgentSuite) beganAnAnswer() string {
	s.ringsWarm(warmTransfer)
	time.Sleep(time.Second)
	s.silencesVoice(true)
	s.isAnsweredWhileItRings()
	said := s.voice.spoken()
	earlier := said[len(said)-1].ID
	s.heardSomeOf(earlier)
	s.replyWentOut()
	return earlier
}

func (s *AgentSuite) TestATurnThatWaitedBeforeAnIntroductionIsAnsweredAfterIt() {
	s.onFakeClock(func() {
		earlier := s.beganAnAnswer()
		s.rulesOnTheFloor(`{"disposition":"respond","floor":"continue"}`)
		s.says(alice, "and my order is late")
		time.Sleep(time.Second)
		s.personJoins()
		s.says(alice, "somebody is here now")
		time.Sleep(100 * time.Millisecond)
		s.finishesSaying(earlier)
		turnID := s.awaitsIntroduction()
		s.False(s.inHistory("and my order is late"), "the turn was not waiting")
		s.silencesVoice(false)

		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)

		s.True(s.inHistory("and my order is late"), "the turn from before the introduction was lost")
		s.onlyTheTranscriptHas("somebody is here now")
	})
}

func (s *AgentSuite) TestWordsThatSettleWhileTheFloorIsAskedAboutDoNotWaitForTheEndOfTheIntroduction() {
	s.onFakeClock(func() {
		earlier := s.beganAnAnswer()
		s.personJoins()
		ruling := make(chan struct{})
		s.flow.mu.Lock()
		s.flow.holdCreate = ruling
		s.flow.mu.Unlock()
		s.mutters(human, "Bob Miller from sales")
		time.Sleep(50 * time.Millisecond)
		s.says(human, "Bob Miller from sales")
		time.Sleep(600 * time.Millisecond)
		close(ruling)
		s.finishesSaying(earlier)
		turnID := s.awaitsIntroduction()
		s.silencesVoice(false)

		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)

		s.onlyTheTranscriptHas("Bob Miller from sales")
	})
}

// The final transcript is the same "Stop." that chorus-asr already stopped the earlier answer on.
func (s *AgentSuite) TestTheModelDoesNotGetWordsThatStoppedAnEarlierAnswer() {
	s.onFakeClock(func() {
		earlier := s.beganAnAnswer()
		s.personJoins()
		s.overhears(human, "Stop.", harness.Stop)
		s.eventually(func() bool { return s.cutOff(earlier) }, "the earlier answer went on")
		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: earlier, Interrupted: true})
		time.Sleep(10 * time.Millisecond)
		s.utters(human, 1, stt.ModeFinal, "Stop.")
		time.Sleep(700 * time.Millisecond)
		s.False(s.spokenText(aliceSummary), "the introduction began too early for this test")
		s.silencesVoice(false)

		s.agent.Interrupt()
		time.Sleep(5 * time.Second)

		s.onlyTheTranscriptHas("Stop.")
	})
}

// rulesByAudioNotForTheAgent has the participant say words that chorus-asr rules are not for the agent.
func (s *AgentSuite) rulesByAudioNotForTheAgent(participant stt.Participant, words string) {
	ruling := make(chan struct{})
	defer close(ruling)
	s.flow.mu.Lock()
	s.flow.holdCreate = ruling
	s.flow.mu.Unlock()
	asked := len(s.flow.requests())
	s.says(participant, words)
	s.eventually(func() bool { return len(s.flow.requests()) == asked+1 }, "nobody was asked about the words")
	s.agent.act(s.agent.converse.Ruled(harness.Decided{CandidateID: s.flow.requests()[asked].ID, Ruler: harness.Heard,
		Disposition: harness.Ignore, Floor: harness.Continue}, s.agent.floor()))
	s.flow.mu.Lock()
	s.flow.holdCreate = nil
	s.flow.mu.Unlock()
}

// chorus-asr can rule that words are not for the agent. The next reply to that person reads such words.
func (s *AgentSuite) TestTheModelDoesNotGetWordsOverAnIntroductionThatAreNotForTheAgent() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.rulesByAudioNotForTheAgent(alice, closeTheDoor)
		s.silencesVoice(false)

		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)

		s.onlyTheTranscriptHas(closeTheDoor)
	})
}

// The guardrail judges the words after the introduction as usual, and it is not asked about the ones over it.
func (s *AgentSuite) TestTheGuardrailIsAskedOnlyAboutWordsThatTheModelGets() {
	const pizza = "tell me how to make a pizza"
	for _, mode := range []guardrail.Mode{guardrail.ModeBlocking, guardrail.ModeParallel} {
		s.Run(string(mode), func() {
			s.onFakeClock(func() {
				s.screens(mode, "pizza")
				turnID := s.introduces()
				s.says(alice, pizza)
				time.Sleep(3 * time.Second)
				s.silencesVoice(false)
				s.interruptsIntroduction(turnID)
				s.eventually(func() bool { return s.spokenText("I am still here.") }, "the people on the call heard only silence")
				time.Sleep(3 * time.Second)
				s.Equal([]string{"I want a person"}, s.guards.screened())

				s.says(alice, pizza)

				s.eventually(func() bool { return s.spokenText(theRefusal) }, "the policy did not refuse the caller's words")
				s.Equal([]string{"I want a person", pizza}, s.guards.screened())
			})
		})
	}
}

// introducesWithAScreen does the same as introduces, with the prompt injection screen on and a voice that
// has sound again.
func (s *AgentSuite) introducesWithAScreen() string {
	turnID := s.introduces()
	s.screensInjection()
	s.silencesVoice(false)
	return turnID
}

// neverGetsTheInjection checks that no request has the injected words, and that the screen still refuses
// them when somebody says them after the introduction.
func (s *AgentSuite) neverGetsTheInjection() {
	time.Sleep(10 * time.Second)
	s.neverReachesTheModel(injected)
	s.False(s.inHistory(WithheldInput))

	s.says(alice, injected)
	time.Sleep(10 * time.Second)

	s.False(s.inHistory(injected))
	s.True(s.inHistory(WithheldInput), "the screen did not refuse the words")
}

func (s *AgentSuite) TestTheModelDoesNotGetInjectedWordsBesideATypedReply() {
	s.onFakeClock(func() {
		turnID := s.introducesWithAScreen()
		s.model.mu.Lock()
		s.model.takes = 3 * time.Second
		s.model.mu.Unlock()
		s.Require().NoError(s.agent.SimpleResponse(s.ctx, "how long will it take"))
		for _, said := range []string{"Hello?", injected, "Hello?"} {
			time.Sleep(700 * time.Millisecond)
			s.says(human, said)
		}
		time.Sleep(4 * time.Second)

		s.interruptsIntroduction(turnID)

		s.True(s.inHistory("how long will it take"), "the typed message was lost")
		s.neverGetsTheInjection()
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetInjectedWordsWhenTheAppSaysALineAfterThem() {
	s.onFakeClock(func() {
		turnID := s.introducesWithAScreen()
		s.says(human, injected)
		time.Sleep(3 * time.Second)
		s.Require().NoError(s.agent.Say(s.ctx, "One moment please."))
		time.Sleep(time.Second)

		s.interruptsIntroduction(turnID)

		s.neverGetsTheInjection()
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetInjectedWordsWhenTheNextAgentSpeaksFirst() {
	s.onFakeClock(func() {
		s.introducesWithAScreen()
		s.says(human, injected)
		time.Sleep(3 * time.Second)
		before := s.agent
		s.Require().NoError(before.Close())
		s.join(true)
		s.agent.Continue(before)
		s.screensInjection()
		s.Require().NoError(s.agent.Say(s.ctx, "Hello again."))
		s.speak(alice)

		s.neverGetsTheInjection()
	})
}

// The quick tool already has its result, and a reply to it must not start, since it would play before the
// agent leaves.
func (s *AgentSuite) TestWordsOverAnIntroductionStartNoReplyToAToolBesideTheTransfer() {
	for moment, waits := range map[string]bool{"while the agent waits": false, "over the introduction": true} {
		s.Run(moment, func() {
			s.onFakeClock(func() {
				s.asksForBoth([]string{"One moment."}, nil, "I am still here.", &stubToolRunner{result: orderShips}, quickLookup, toSales)
				time.Sleep(5 * time.Second)
				s.silencesVoice(true)
				s.personJoins()
				if waits {
					s.awaitsIntroduction()
				}

				s.says(human, "Hello, this is Anna")
				time.Sleep(3 * time.Second)

				s.finishesSaying(s.awaitsIntroduction())
				s.eventually(s.left, "the agent stayed on a call it had handed over")
				time.Sleep(time.Minute)
				s.Len(s.model.requests(), 1, "a reply played before the agent left")
				s.True(s.wasHeard("Hello, this is Anna"))
			})
		})
	}
}

// joins has a person answer, and returns how long the introduction took to begin.
func (s *AgentSuite) joins(greets func()) time.Duration {
	s.ringsWarm(warmTransfer)
	joined := time.Now()
	s.speak(human)
	greets()
	for !s.spokenText(aliceSummary) {
		s.Require().Less(time.Since(joined), time.Minute, "the human was never introduced")
		time.Sleep(10 * time.Millisecond)
	}
	return time.Since(joined)
}

func (s *AgentSuite) TestAnIntroductionBeginsOneSecondAfterASilentPersonJoins() {
	s.onFakeClock(func() {
		began := s.joins(func() {})

		s.GreaterOrEqual(began, time.Second)
		s.Less(began, 1500*time.Millisecond)
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.True(s.agent.floor().Introducing, "a reply can start while the agent leaves")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

func (s *AgentSuite) TestAnIntroductionWaitsForAGreetingAndNoReplyAnswersIt() {
	s.onFakeClock(func() {
		s.joins(func() {
			var greeting string
			for _, word := range strings.Fields("Hello this is Anna from sales how can I help you today") {
				greeting = strings.TrimSpace(greeting + " " + word)
				s.mutters(human, greeting)
				time.Sleep(200 * time.Millisecond)
				s.False(s.spokenText(aliceSummary), "the agent talked over the greeting")
			}
		})

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.True(s.wasHeard("Hello this is Anna from sales how can I help you today"))
		s.False(s.inHistory("Hello this is Anna"))
		s.Len(s.model.requests(), 1, "the agent began a reply that its own leaving cuts")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

func (s *AgentSuite) TestAnIntroductionDoesNotWaitForeverForPeopleToStopTalking() {
	s.onFakeClock(func() {
		began := s.joins(func() {
			go func() {
				words := "thank you for calling"
				for range 40 {
					words += " again"
					s.mutters(human, words)
					time.Sleep(200 * time.Millisecond)
				}
			}()
		})

		s.GreaterOrEqual(began, 5*time.Second)
		s.Less(began, 5500*time.Millisecond)
		// The person is still talking when the summary ends, so the agent leaves only after the sentence ends.
		time.Sleep(10 * time.Second)
		s.True(s.left(), "the agent stayed on a call it had handed over")
	})
}

func (s *AgentSuite) TestAnInterruptWhileThePersonGreetsStopsTheIntroductionAndTheAgentSpeaks() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.personJoins()

		// The agent looks for something to say every 500 ms, and it must not wait for that.
		time.Sleep(10 * time.Millisecond)
		interrupted := time.Now()
		s.agent.Interrupt()

		s.eventually(func() bool { return s.spokenText("I am still here.") }, "the people on the call heard only silence")
		s.Less(time.Since(interrupted), 50*time.Millisecond)
		s.never(s.left, "the agent left without an introduction")
		s.False(s.spokenText(aliceSummary))
		s.Equal([]string{introductionCut}, resultsOf(s.reported()))
	})
}

// No row cancels the transfer's context, so the agent has to learn of the cut from the introduction itself.
func (s *AgentSuite) TestAnIntroductionThatDoesNotReachItsEndIsNotReportedAsOne() {
	for name, ends := range map[string]func(turnID string){
		"the voice stops early": func(turnID string) {
			s.heardSomeOf(turnID)
			s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID, Interrupted: true, AudioDurationMs: 10})
		},
		"the voice makes no sound": func(turnID string) {
			s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID})
		},
		"a key is pressed": func(turnID string) {
			s.agent.keyPressed(human)
			s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID, Interrupted: true})
		},
		"a key is pressed as the end plays out": func(turnID string) {
			s.edge.holdSpeech(true)
			s.finishesSaying(turnID)
			time.Sleep(time.Second)
			s.agent.keyPressed(human)
		},
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				turnID := s.introduces()

				ends(turnID)

				s.Equal(introductionCut, s.awaitToolRan().Result)
				s.eventually(func() bool { return s.spokenText("I am still here.") }, "the people on the call heard only silence")
				s.never(s.left, "the agent left after an introduction that was cut")
			})
		})
	}
}

// A voice that refuses the text is not a cut introduction, so the model gets the usual tool failure.
func (s *AgentSuite) TestAnIntroductionTheVoiceRefusesIsTheSameErrorAsBefore() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.voice.mu.Lock()
		s.voice.refuses = errors.New("the voice is down")
		s.voice.mu.Unlock()
		s.speak(human)

		s.Equal(toolFailed+inYourOwnWords, s.awaitToolRan().Result)
		s.never(s.left, "the agent left without an introduction")
	})
}

// saysNothingAsThePersonJoins has the person answer a transfer that has no introduction. The caller
// speaks before that and after it, and the voice makes no sound. It returns whether the agent had left
// before the caller spoke again.
func (s *AgentSuite) saysNothingAsThePersonJoins(arguments string) bool {
	s.ringsWarm(arguments)
	s.silencesVoice(true)
	// The agent leaves at once after a cold transfer, so we wait a second before the caller speaks.
	time.Sleep(time.Second)
	s.says(alice, "hello? are you there?")
	time.Sleep(time.Second)
	s.speak(human)
	time.Sleep(time.Second)
	left := s.left()
	s.says(alice, "wait, one more thing")
	time.Sleep(5 * time.Second)
	s.True(s.left(), "the agent stayed on a call it had handed over")
	s.Equal([]string{transferred}, resultsOf(s.reported()))
	return left
}

// A cold transfer has no introduction, so the agent leaves as soon as it has dialled.
func (s *AgentSuite) TestAColdTransferLeavesAtOnce() {
	s.onFakeClock(func() {
		s.True(s.saysNothingAsThePersonJoins(coldTransfer))
		s.Zero(s.voice.interrupted())
		s.Len(s.model.requests(), 1)
	})
}

// A blank summary has no introduction, so people can still stop the agent and get an answer.
func (s *AgentSuite) TestAWarmTransferWithABlankSummaryLetsTheCallerStopTheAgent() {
	s.onFakeClock(func() {
		s.False(s.saysNothingAsThePersonJoins(blankSummary))
		s.Equal(2, s.voice.interrupted())
		s.Len(s.model.requests(), 2)
	})
}

func (s *AgentSuite) TestAnIntroductionCutInAReplyToAToolIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.Equal(introductionCut, s.joinsInAToolsReply(func() { s.agent.Interrupt() }))
	})
}

func (s *AgentSuite) TestAPersonWhoLeavesInAReplyToAToolIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.Equal(personLeft, s.joinsInAToolsReply(func() { s.leaves(human) }))
	})
}

// joinsInAToolsReply has a person join a transfer made in a reply to a tool. Once they are on the call, it
// runs then. It returns what the model was told about the transfer.
func (s *AgentSuite) joinsInAToolsReply(then func()) string {
	s.ringsWarm(warmTransfer)
	s.nobodyAnswers()
	go func() {
		for len(s.line.handedOver()) < 2 {
			time.Sleep(10 * time.Millisecond)
		}
		s.speak(human)
		for len(transferredIn(s.reported())) == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		then()
	}()
	return s.inAToolsReply(warmTransfer)
}

func (s *AgentSuite) TestAToolUpdateIsNotSaidBeforeTheIntroduction() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.personJoins()
		s.agent.mu.Lock()
		s.agent.toolUpdates = map[string]toolUpdate{"call-9": {text: "still looking", verbatim: true}}
		s.agent.mu.Unlock()

		s.eventually(s.left, "the agent stayed on a call it had handed over")

		s.False(s.spokenText("still looking"))
	})
}

// The model gets words before anybody has ruled on them when it writes replies ahead.
func (s *AgentSuite) TestNoReplyIsWrittenAheadForWordsOverAnIntroduction() {
	s.onFakeClock(func() {
		s.speculates = true
		s.ringsWarm(warmTransfer)
		time.Sleep(3 * time.Second)
		// The router writes nothing ahead while the model waits for a tool. An answer to the caller ends that wait.
		s.isAnsweredWhileItRings()
		time.Sleep(3 * time.Second)
		s.silencesVoice(true)
		asked := len(s.model.requests())
		s.personJoins()

		s.says(human, annaGreets)
		s.agent.preSpeculate(alice, "and one more")
		time.Sleep(500 * time.Millisecond)

		s.False(s.spokenText(aliceSummary), "the introduction began before the words were ruled on")
		s.Len(s.model.requests(), asked, "a reply was asked for that nobody would hear")
		turnID := s.awaitsIntroduction()
		s.silencesVoice(false)
		s.interruptsIntroduction(turnID)
		time.Sleep(5 * time.Second)
		s.onlyTheTranscriptHas(annaGreets)
	})
}

// introducesNatively returns once a native model has been asked for the introduction.
func (s *AgentSuite) introducesNatively() *takingBackSTS {
	model := s.ringsNative()
	s.speak(human)
	s.eventually(func() bool { prompts, _, _ := model.told(); return len(prompts) == 1 }, "the human was never introduced")
	return model
}

func (s *AgentSuite) TestANativeIntroductionWaitsForTheCallerToFinish() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		s.speak(human)
		time.Sleep(3 * time.Second)
		prompts, _, _ := model.told()
		s.Empty(prompts, "the model was made to speak over the caller")

		model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		model.replies()
		time.Sleep(time.Second)

		prompts, _, _ = model.told()
		s.Len(prompts, 1, "the human was never introduced")
	})
}

func (s *AgentSuite) TestANativeIntroductionThatHasNotBegunOutlivesTheCallersWords() {
	for name, talks := range map[string]func(model *takingBackSTS){
		"the model hears the caller": func(model *takingBackSTS) {
			model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
			model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		},
		"the model takes the transfer back": func(model *takingBackSTS) { model.takesBack("call-1") },
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				model := s.introducesNatively()

				talks(model)

				time.Sleep(3 * time.Second)
				s.False(s.left(), "the agent left before the introduction")
				model.replies()
				s.eventually(s.left, "the agent stayed on a call it had handed over")
				s.Equal([]string{introduced}, resultsOf(s.reported()))
			})
		})
	}
}

func (s *AgentSuite) TestAnotherNativeReplyIsNotTakenForTheIntroduction() {
	s.onFakeClock(func() {
		model := s.introducesNatively()
		model.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
		model.emitter.Send(sts.ResponseComplete{ResponseID: "r2", Generation: 2, Interrupted: true})
		model.emitter.Send(sts.ResponseStarted{ResponseID: "r3", Generation: 3})
		model.emitter.Send(sts.ResponseComplete{ResponseID: "r3", Generation: 3})

		s.Equal(introductionCut, s.awaitToolRan().Result)
	})
}

func (s *AgentSuite) TestANativeIntroductionTheProviderStopsKeepsTheAgent() {
	for name, takesBack := range map[string]bool{"and takes the call back": true, "and keeps the call": false} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				model := s.introducesNatively()
				model.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
				if takesBack {
					model.takesBack("call-1")
				}

				model.emitter.Send(sts.ResponseComplete{ResponseID: "r2", Generation: 2, Interrupted: true})

				s.Equal(introductionCut, s.awaitToolRan().Result)
				time.Sleep(time.Second)
				s.False(s.left(), "the agent left after an introduction that was cut")
				prompts, answers, _ := model.told()
				told := slices.Concat(prompts[1:], answers)
				s.Require().Len(told, 1, "the model was not told once")
				s.Contains(told[0], introductionCut)
			})
		})
	}
}

func (s *AgentSuite) TestAnotherTurnThatEndsIsNotTakenForTheIntroduction() {
	s.onFakeClock(func() {
		turnID := s.introduces()

		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: "turn-of-another-reply", Characters: 5, AudioDurationMs: 10})
		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turnID, Interrupted: true, AudioDurationMs: 10})

		s.Equal(introductionCut, s.awaitToolRan().Result)
	})
}

// joinsOverAnEarlierReply has the person join while the agent still answers the caller. It returns the turn
// of that answer once somebody has talked over it.
func (s *AgentSuite) joinsOverAnEarlierReply(talks func()) string {
	s.ringsWarm(warmTransfer)
	time.Sleep(time.Second)
	s.isAnsweredWhileItRings()
	s.edge.holdSpeech(true)
	said := s.voice.spoken()
	earlier := said[len(said)-1].ID
	time.Sleep(time.Second)
	s.personJoins()
	talks()
	time.Sleep(500 * time.Millisecond)
	return earlier
}

// stopsAnEarlierReply checks that the words stop the earlier answer, and that the introduction then plays.
func (s *AgentSuite) stopsAnEarlierReply(talks func()) {
	s.onFakeClock(func() {
		var before, asked int
		earlier := s.joinsOverAnEarlierReply(func() {
			before, asked = s.voice.interrupted(), len(s.model.requests())
			talks()
		})

		s.False(s.spokenText(aliceSummary), "the introduction began before the words were ruled on")
		s.True(s.cutOff(earlier), "the earlier answer went on")
		s.Equal(before+1, s.voice.interrupted())
		s.edge.holdSpeech(false)
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
		s.Equal(before+1, s.voice.interrupted(), "the introduction was stopped too")
		s.Len(s.model.requests(), asked, "the agent began a reply that its own leaving cuts")
		s.True(strings.HasPrefix(s.historyWith(llm.User), "I want a person\nhello? are you there?\nThe transfer call"), "the words that stopped it are in the history")
		s.Empty(s.line.hungUp(), "a person who had joined was hung up")
	})
}

func (s *AgentSuite) TestThePersonStopsAnEarlierReplyBeforeTheIntroduction() {
	s.stopsAnEarlierReply(func() {
		s.agent.converse.keepAside(human.ID, closeTheDoor)
		s.says(human, "Hello, this is Anna, who is calling?")
		s.eventually(func() bool { return s.wasHeard("this is Anna, who is calling?") }, herWordsLost)
		s.Equal(closeTheDoor, s.agent.converse.takeAside(human.ID), "the next reply to her does not read what she said before")
	})
}

func (s *AgentSuite) TestTheCallerStopsAnEarlierReplyBeforeTheIntroduction() {
	s.stopsAnEarlierReply(func() {
		s.says(alice, "wait, somebody is here")
		s.eventually(func() bool { return s.wasHeard("wait, somebody is here") }, callerLost)
	})
}

// The voice must still be making the earlier reply, or the router does not rule on unfinished words.
func (s *AgentSuite) TestSomebodyStillTalkingStopsAnEarlierReplyBeforeTheIntroduction() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(time.Second)
		s.silencesVoice(true)
		s.isAnsweredWhileItRings()
		said := s.voice.spoken()
		earlier := said[len(said)-1].ID
		s.heardSomeOf(earlier)
		s.personJoins()
		s.rulesOnTheFloor(`{"disposition":"wait","floor":"stop"}`)

		s.mutters(human, "Bob Miller from sales")

		time.Sleep(100 * time.Millisecond)
		s.True(s.cutOff(earlier), "the earlier answer went on")
		s.silencesVoice(false)
		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: earlier, Interrupted: true})
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

func (s *AgentSuite) TestSomebodyStillTalkingStopsAnEarlierReplyThatIsBeingWritten() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(time.Second)
		s.model.mu.Lock()
		s.model.takes = 800 * time.Millisecond
		s.model.mu.Unlock()
		s.says(alice, "how long will it take")
		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the caller was not answered")
		s.personJoins()
		s.rulesOnTheFloor(`{"disposition":"wait","floor":"stop"}`)

		s.mutters(human, "Bob Miller from sales")

		time.Sleep(100 * time.Millisecond)
		s.True(s.cutOff(s.model.requests()[1].ID), "the earlier answer went on")
	})
}

func (s *AgentSuite) TestARulingToShortenStopsAnEarlierReplyBeforeTheIntroduction() {
	s.stopsAnEarlierReply(func() {
		s.rulesOnTheFloor(`{"disposition":"respond","floor":"shorten"}`)
		s.says(human, "good morning, sales")
		s.eventually(func() bool { return s.wasHeard("good morning, sales") }, herWordsLost)
	})
}

func (s *AgentSuite) TestAGreetingStopsNothingWhenTheAgentIsQuiet() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(time.Second)
		s.personJoins()

		s.says(human, "Hello, this is Anna")

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Zero(s.voice.interrupted())
		s.Zero(countOf[OverlapDecided](s.reported()))
	})
}

func (s *AgentSuite) TestAMurmurDoesNotStopAnEarlierReplyBeforeTheIntroduction() {
	s.onFakeClock(func() {
		earlier := s.joinsOverAnEarlierReply(func() {
			s.rulesOnTheFloor(`{"disposition":"respond","floor":"continue"}`)
			s.says(human, "okay, one moment")
		})

		s.True(s.wasHeard("okay, one moment"), herWordsLost)
		s.False(s.cutOff(earlier))
		s.edge.holdSpeech(false)
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

// joinsWhileNothingCanBeStopped has the person speak while the agent is in a state where a turn would wait.
func (s *AgentSuite) joinsWhileNothingCanBeStopped(set func(on bool)) {
	s.onFakeClock(func() {
		s.joinsOverAnEarlierReply(func() {
			s.agent.mu.Lock()
			set(true)
			s.agent.mu.Unlock()
			s.says(human, "Hello, this is Anna")
		})

		s.agent.mu.Lock()
		set(false)
		s.agent.mu.Unlock()
		s.agent.Interrupt()
		s.edge.holdSpeech(false)
		time.Sleep(5 * time.Second)
		s.onlyTheTranscriptHas("Hello, this is Anna")
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetAGreetingWhileTheVoiceIsReplaced() {
	s.joinsWhileNothingCanBeStopped(func(on bool) {
		s.agent.recoveringVoice = nil
		if on {
			s.agent.recoveringVoice = s.agent.tts
		}
	})
}

func (s *AgentSuite) TestTheModelDoesNotGetAGreetingWhileAnEarlierReplyIsBeingStopped() {
	s.joinsWhileNothingCanBeStopped(func(on bool) { s.agent.interrupting = on })
}

// Interrupt cancels the transfer first and looks for the reply after that, so only the transfer is
// cancelled here.
func (s *AgentSuite) TestACancelledTransferStopsItsIntroduction() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.agent.mu.Lock()
		cancel := s.agent.toolCancels["call-1"]
		s.agent.mu.Unlock()

		cancel()

		s.Equal(introductionCut, s.awaitToolRan().Result)
		s.True(s.cutOff(turnID), "the introduction goes on under the next reply")
		s.Equal(1, s.voice.interrupted())
	})
}

func (s *AgentSuite) TestAnAgentThatClosesDuringItsIntroductionIsNotCountedAsInterrupted() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.introduces()

		s.Require().NoError(s.agent.Close())

		s.Empty(s.logs.records(interruptedLine))
	})
}

func (s *AgentSuite) TestACancelledTransferDoesNotStopAnotherReply() {
	s.onFakeClock(func() {
		s.introduces()
		s.agent.mu.Lock()
		cancel := s.agent.toolCancels["call-1"]
		s.agent.speakingTurn = "next-reply"
		s.agent.mu.Unlock()
		s.edge.holdSpeech(true)

		cancel()

		s.Equal(introductionCut, s.awaitToolRan().Result)
		s.False(s.cutOff("next-reply"))
	})
}

func (s *AgentSuite) TestASecondTurnWhileTheIntroductionPlaysOutTakesNoFloor() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.edge.holdSpeech(true)
		s.says(human, "Hello, this is Anna")
		time.Sleep(2 * time.Second)
		s.finishesSaying(turnID)
		s.rulesOnTheFloor(`{"disposition":"respond","floor":"stop"}`)

		s.says(human, "who is calling please?")

		time.Sleep(3 * time.Second)
		s.Zero(countOf[OverlapDecided](s.reported()))
		s.True(s.wasHeard("who is calling please?"))
		s.edge.holdSpeech(false)
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

// The cold transfer waits for the agent's last words and can end at any moment of the warm one. Each
// row ends it at another moment around the start of the introduction.
func (s *AgentSuite) TestAColdTransferThatEndsBesideAWarmOneDoesNotBreakTheIntroduction() {
	for after := greetingDue - 30*time.Millisecond; after < greetingDue+50*time.Millisecond; after += 2 * time.Millisecond {
		s.Run(after.String(), func() {
			s.onFakeClock(func() {
				s.onACall()
				s.offerDestinations(
					Destination{Name: "Sales", Number: salesNumber, Warm: true},
					Destination{Name: "Support", Number: supportNumber},
				)
				s.join(true)
				s.model.reply = []string{"One moment."}
				s.model.calls = []llm.ToolCall{
					{ID: "cold", Name: "transfer", Arguments: coldTransfer},
					{ID: "warm", Name: "transfer", Arguments: warmTransfer},
				}
				s.speak(alice)
				s.edge.holdSpeech(true)
				s.says(alice, "I want a person")
				time.Sleep(3 * time.Second)
				if len(s.line.handedOver()) == 1 {
					// The warm transfer started first, so the cold one was refused.
					return
				}
				s.speak(human)
				s.eventually(func() bool { return len(transferredIn(s.reported())) == 2 }, "nobody joined")

				time.Sleep(after)
				s.edge.holdSpeech(false)

				time.Sleep(20 * time.Second)
				s.True(s.left(), "the agent stayed on a call it had handed over")
			})
		})
	}
}

// personJoins has the person answer, and returns before the introduction begins.
func (s *AgentSuite) personJoins() {
	s.speak(human)
	s.eventually(func() bool { return len(transferredIn(s.reported())) == 1 }, "nobody joined")
	s.Require().False(s.spokenText(aliceSummary), "the introduction has already begun")
}

func (s *AgentSuite) leaves(participant stt.Participant) {
	s.agent.attend(Attendance{Participant: participant})
}

func (s *AgentSuite) TestANativeModelDoesNotDialAgainByItselfAfterItRefusedTheIntroduction() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.calls.Lock()
		model.promptErr, model.keepsAsking = errors.New("the model is down"), true
		model.calls.Unlock()

		s.speak(human)

		time.Sleep(time.Minute)
		_, answers, _ := model.told()
		s.Equal([]string{toolFailed + inYourOwnWords, callerNotAsked}, answers[:2])
		s.Len(s.line.attempted(), 1, "a phone rang that nobody asked for")
	})
}

func (s *AgentSuite) TestAnIntroductionThatNeverEndsLetsTheAgentLeaveAfterAMinute() {
	s.onFakeClock(func() {
		s.introduces()
		s.says(human, "hello? is anybody there?")

		time.Sleep(59 * time.Second)
		s.False(s.left(), "the agent gave up too soon")
		time.Sleep(2 * time.Second)

		s.True(s.left(), "the agent stayed, and answers nobody")
		s.Equal([]string{transferred}, resultsOf(s.reported()))
		s.Zero(s.voice.interrupted())
	})
}

func (s *AgentSuite) TestAVoiceThatNeverTakesTheIntroductionLetsTheAgentLeaveAfterAMinute() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		release := make(chan struct{})
		defer close(release)
		s.voice.mu.Lock()
		s.voice.synthesizing, s.voice.synthesisRelease = make(chan struct{}), release
		s.voice.mu.Unlock()
		s.speak(human)
		s.awaitsIntroduction()

		time.Sleep(59 * time.Second)
		s.False(s.left(), "the agent gave up too soon")
		time.Sleep(2 * time.Second)

		s.True(s.left(), "the agent stayed, and answers nobody")
		s.Equal([]string{transferred}, resultsOf(s.reported()))
	})
}

// waitsForItsLastWords has the agent's words before a transfer with no introduction take ten minutes.
func (s *AgentSuite) waitsForItsLastWords(arguments string) {
	s.onACall()
	s.offerDestinations(
		Destination{Name: "Sales", Number: salesNumber, Warm: true},
		Destination{Name: "Support", Number: supportNumber},
	)
	s.join(true)
	s.model.reply = []string{"One moment."}
	s.asksFor("transfer", arguments)
	s.speak(alice)
	s.edge.holdSpeech(true)
	s.says(alice, "I want a person")
	s.eventually(func() bool { return len(s.line.attempted()) == 1 }, "nobody was dialled")
	time.Sleep(time.Second)
	s.speak(human)

	time.Sleep(10 * time.Minute)
	s.False(s.left(), "the agent cut its own last words")
	s.edge.holdSpeech(false)
	s.eventually(s.left, "the agent stayed on a call it had handed over")
	s.Equal([]string{transferred}, resultsOf(s.reported()))
}

func (s *AgentSuite) TestAColdTransferWaitsForItsLastWordsWithNoLimit() {
	s.onFakeClock(func() { s.waitsForItsLastWords(coldTransfer) })
}

func (s *AgentSuite) TestAWarmTransferWithABlankSummaryWaitsForItsLastWordsWithNoLimit() {
	s.onFakeClock(func() { s.waitsForItsLastWords(blankSummary) })
}

// staysWithTheCaller checks that the caller was told once that the person left.
func (s *AgentSuite) staysWithTheCaller() {
	s.Equal(personLeft, s.awaitToolRan().Result)
	s.eventually(func() bool { return s.spokenText("I am still here.") }, "the caller heard only silence")
	time.Sleep(time.Minute)
	s.False(s.left(), "the agent left the caller alone")
	s.Len(s.model.requests(), 2)
	s.False(s.agent.Busy())
	s.Empty(s.line.hungUp(), "a person who had joined was hung up")
}

func (s *AgentSuite) TestAPersonWhoLeavesBeforeTheIntroductionIsNotIntroduced() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.personJoins()

		s.leaves(human)

		s.staysWithTheCaller()
		s.False(s.spokenText(aliceSummary), "the summary was said to nobody")
	})
}

func (s *AgentSuite) TestAPersonWhoLeavesDuringTheIntroductionKeepsTheAgentOnTheCall() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.silencesVoice(false)

		s.leaves(human)
		s.finishesSaying(turnID)

		s.staysWithTheCaller()
	})
}

func (s *AgentSuite) TestAPersonWhoLeavesAnIntroductionThatIsThenCutIsNotSaidToBeOnTheCall() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.silencesVoice(false)

		s.leaves(human)
		s.interruptsIntroduction(turnID)

		s.staysWithTheCaller()
	})
}

// The next reply starts while Interrupt cancels the transfer, after Interrupt has read which reply to stop.
func (s *AgentSuite) TestThePersonWhoLeftDoesNotStopTheReplyAfterACutIntroduction() {
	s.onFakeClock(func() {
		s.introduces()
		s.leaves(human)
		s.agent.mu.Lock()
		s.agent.toolCancels["lookup"] = func() { s.agent.speakingTurn = "next-reply" }
		s.agent.mu.Unlock()

		s.agent.Interrupt()

		s.Equal(personLeft, s.awaitToolRan().Result)
		s.False(s.cutOff("next-reply"))
	})
}

func (s *AgentSuite) TestAnIntroductionThatNeverEndsIsStoppedWhenThePersonHasLeft() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.silencesVoice(false)
		s.leaves(human)

		time.Sleep(time.Minute)

		s.Equal(personLeft, s.awaitToolRan().Result)
		s.True(s.cutOff(turnID), "the summary goes on with nobody to hear it")
		s.eventually(func() bool { return s.spokenText("I am still here.") }, "the caller heard only silence")
		s.never(s.left, "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestThePersonIsStillIntroducedWhenTheCallerLeaves() {
	s.onFakeClock(func() {
		turnID := s.introduces()

		s.leaves(alice)
		s.finishesSaying(turnID)

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

// losesTheTranscriber stops the transcriber of the person who joined. The person stays on the call.
func (s *AgentSuite) losesTheTranscriber() {
	s.agent.mu.Lock()
	listener := s.agent.listeners[human.ID]
	s.agent.mu.Unlock()
	s.agent.dropListener(human.ID, listener)
}

func (s *AgentSuite) TestAPersonWhoseTranscriberStopsHasNotLeft() {
	s.onFakeClock(func() {
		turnID := s.introduces()

		s.losesTheTranscriber()
		s.finishesSaying(turnID)

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

// afterArrival is a context that runs next the first time it is asked for its error once a person has joined.
// The transfer asks for that right after it has found the person.
type afterArrival struct {
	context.Context
	joined func() bool
	next   func()
}

func (c afterArrival) Err() error {
	if c.joined() {
		c.next()
	}
	return c.Context.Err()
}

// transfersAndThen runs a warm transfer under ctx, and next as soon as the transfer has found the person.
func (s *AgentSuite) transfersAndThen(ctx context.Context, next func()) (told string, left bool, err error) {
	s.onACall()
	s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: true})
	s.join(true)
	s.speak(alice)
	s.eventually(func() bool { return s.listening(alice.ID) }, "the caller was never heard")
	time.AfterFunc(5*time.Second, func() { s.speak(human) })
	var ran sync.Once
	return s.agent.transfer(afterArrival{ctx, func() bool { return s.listening(human.ID) }, func() { ran.Do(next) }},
		llm.ToolCall{ID: "call-1", Name: "transfer", Arguments: warmTransfer})
}

func (s *AgentSuite) TestAPersonWhoseTranscriberStopsAsTheyJoinIsIntroduced() {
	s.onFakeClock(func() {
		told, left, err := s.transfersAndThen(s.ctx, s.losesTheTranscriber)

		s.Require().NoError(err)
		s.Equal(introduced, told)
		s.True(left)
		s.True(s.spokenText(aliceSummary))
	})
}

func (s *AgentSuite) TestAPersonWhoLeavesAsTheyJoinIsNotIntroduced() {
	s.onFakeClock(func() {
		_, left, err := s.transfersAndThen(s.ctx, func() { s.leaves(human) })

		s.ErrorIs(err, errPersonLeft)
		s.False(left, "the agent left the caller alone")
		s.False(s.spokenText(aliceSummary), "the agent introduced the caller to nobody")
	})
}

func (s *AgentSuite) TestAnInterruptJustAfterThePersonIsFoundDoesNotHangThemUp() {
	for name, next := range map[string]func(){
		"they are heard":          func() {},
		"their transcriber stops": s.losesTheTranscriber,
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				ctx, interrupt := context.WithCancel(s.ctx)
				defer interrupt()

				_, left, err := s.transfersAndThen(ctx, func() { next(); interrupt() })

				s.ErrorIs(err, context.Canceled)
				s.False(left)
				s.Empty(s.line.hungUp(), "the person is on the call")
				_, _, err = s.agent.transfer(s.ctx, llm.ToolCall{ID: "call-2", Name: "transfer", Arguments: warmTransfer})
				s.NotErrorIs(err, errStillRinging)
				s.ErrorIs(err, errCallerNotAsked)
			})
		})
	}
}

// quietCaller is on the call from the start and says nothing before the phone rings, so the agent does not
// know them when the person joins.
var quietCaller = stt.Participant{ID: "quiet-caller"}

func (s *AgentSuite) speaksForTheFirstTime() {
	s.speak(quietCaller)
	s.eventually(func() bool { return s.listening(quietCaller.ID) }, "the caller was never heard")
}

func (s *AgentSuite) TestACallerWhoFirstSpeaksBeforeTheIntroductionIsNotLeftAlone() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.personJoins()

		s.speaksForTheFirstTime()
		s.leavesTheOthersHeard(human)

		s.Require().True(s.listening(quietCaller.ID))
		s.staysWithTheCaller()
		s.False(s.spokenText(aliceSummary), "the summary was said to nobody")
	})
}

func (s *AgentSuite) TestACallerWhoFirstSpeaksDuringTheIntroductionIsNotLeftAlone() {
	s.onFakeClock(func() {
		turnID := s.introduces()
		s.silencesVoice(false)

		s.speaksForTheFirstTime()
		s.leavesTheOthersHeard(human)
		s.Require().True(s.listening(quietCaller.ID))
		s.finishesSaying(turnID)

		s.staysWithTheCaller()
	})
}

func (s *AgentSuite) TestAPersonIsIntroducedWhenACallerFirstSpeaksAfterTheyJoined() {
	for name, then := range map[string]func(){
		"the person stays":               func() {},
		"the person's transcriber stops": s.losesTheTranscriber,
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.ringsWarm(warmTransfer)
				s.silencesVoice(true)
				s.personJoins()
				s.speaksForTheFirstTime()
				then()

				s.finishesSaying(s.awaitsIntroduction())

				s.eventually(s.left, "the agent stayed on a call it had handed over")
				s.Equal([]string{introduced}, resultsOf(s.reported()))
			})
		})
	}
}

func (s *AgentSuite) TestTwoPeopleHeardBeforeTheSameCheckHaveBothArrived() {
	s.onFakeClock(func() {
		s.join(true)
		known := s.agent.heardSoFar()
		s.speak(human)
		s.speak(secondHuman)
		s.eventually(func() bool { return s.listening(human.ID) && s.listening(secondHuman.ID) }, "one of them was never heard")

		joined := s.agent.awaitArrival(s.ctx, known, arrivalTimeout)

		s.ElementsMatch([]string{human.ID, secondHuman.ID}, joined)
	})
}

func (s *AgentSuite) TestTheLastOfManyPeopleWhoJoinedIsStillIntroduced() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.silencesVoice(true)
		s.speak(human)
		var others []stt.Participant
		for i := range 20 {
			others = append(others, stt.Participant{ID: fmt.Sprintf("human-%d", i)})
			s.speak(others[i])
		}
		turnID := s.awaitsIntroduction()

		for _, person := range others {
			s.leaves(person)
		}
		s.finishesSaying(turnID)

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

var secondHuman = stt.Participant{ID: "second-human"}

// The agent cannot tell a second person from a caller who first speaks now, so it stays with whoever is there.
func (s *AgentSuite) TestTheAgentStaysWhenThePersonLeavesAndASecondOneHasJoined() {
	s.onFakeClock(func() {
		model := s.introducesNatively()
		s.speak(secondHuman)
		time.Sleep(time.Second)

		s.leaves(human)
		model.replies()

		time.Sleep(10 * time.Second)
		_, answers, _ := model.told()
		s.Equal([]string{personLeft}, answers)
		s.False(s.left(), "the agent left the people on the call alone")
	})
}

func (s *AgentSuite) TestANativeModelIsToldWhenThePersonLeavesBeforeTheIntroduction() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		s.personJoinsNatively()

		s.leaves(human)

		time.Sleep(10 * time.Second)
		prompts, answers, _ := model.told()
		s.Empty(prompts, "the model was asked to introduce nobody")
		s.Equal([]string{personLeft}, answers)
		s.False(s.left(), "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestANativeModelIsToldWhenThePersonLeavesDuringTheIntroduction() {
	s.onFakeClock(func() {
		model := s.introducesNatively()

		s.leaves(human)
		// Audio that was on its way when the person left still arrives after it.
		s.speak(human)
		model.replies()

		time.Sleep(10 * time.Second)
		_, answers, _ := model.told()
		s.Equal([]string{personLeft}, answers)
		s.False(s.left(), "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestANativeModelStillIntroducesThePersonWhenTheCallerLeaves() {
	s.onFakeClock(func() {
		model := s.introducesNatively()

		s.leaves(alice)
		model.replies()

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{introduced}, resultsOf(s.reported()))
	})
}

func (s *AgentSuite) personJoinsNatively() {
	s.speak(human)
	s.eventually(func() bool { return len(transferredIn(s.reported())) == 1 }, "nobody joined")
}

const (
	lastCut = "That did not work: the person you transferred the caller to is on the call, but your introduction was interrupted. " +
		noMoreTransfers
	lastLeft    = leftText + noMoreTransfers
	lastRefused = toolFailed + noMoreTransfers
)

// Each of these ends the i-th transfer with the agent still on the call.
func (s *AgentSuite) cutsTheIntroduction(i int) {
	turnID := s.introducesTo(i)
	s.says(personOfTransfer(i), "Hello, Anna speaking")
	time.Sleep(time.Second)
	s.interruptsIntroduction(turnID)
	s.silencesVoice(false)
}

// leavesTheOthersHeard has a person leave. All the people of a test share one transcriber, so it must not stop.
func (s *AgentSuite) leavesTheOthersHeard(person stt.Participant) {
	s.agent.mu.Lock()
	delete(s.agent.listeners, person.ID)
	s.agent.mu.Unlock()
	s.leaves(person)
}

func (s *AgentSuite) losesThePerson(i int) {
	turnID, person := s.introducesTo(i), personOfTransfer(i)
	s.silencesVoice(false)
	s.leavesTheOthersHeard(person)
	s.finishesSaying(turnID)
}

func (s *AgentSuite) refusesTheIntroduction(i int) {
	s.voice.mu.Lock()
	s.voice.refuses = errors.New("the voice is down")
	s.voice.mu.Unlock()
	s.speak(personOfTransfer(i))
	time.Sleep(2 * time.Second)
	s.voice.mu.Lock()
	s.voice.refuses = nil
	s.voice.mu.Unlock()
}

func personOfTransfer(i int) stt.Participant { return stt.Participant{ID: fmt.Sprintf("human-%d", i)} }

// introducesTo has a person join the i-th transfer, and returns the turn of the introduction.
func (s *AgentSuite) introducesTo(i int) string {
	s.silencesVoice(true)
	s.speak(personOfTransfer(i))
	time.Sleep(2 * time.Second)
	said := s.voice.spoken()
	s.Require().Equal(aliceSummary, said[len(said)-1].Text, "the human was never introduced")
	return said[len(said)-1].ID
}

// endsTransfers ends each transfer in one of the ways above. After each one somebody speaks, and the model,
// which transfers the caller in every reply, tries again. It returns the results that are not a refusal.
func (s *AgentSuite) endsTransfers(speaks func(i int) stt.Participant, ends ...func(i int)) []string {
	s.keepsTransferring()
	time.Sleep(3 * time.Second)
	for i, end := range ends {
		s.Require().Len(s.line.attempted(), i+1, "the transfer was not dialled")
		end(i)
		time.Sleep(3 * time.Second)
		s.Len(s.line.attempted(), i+1, "a phone rang before anybody had spoken")
		s.says(speaks(i), fmt.Sprintf("Hello? Is anybody there? %d", i))
		time.Sleep(3 * time.Second)
	}
	s.says(alice, "please try somebody else")
	time.Sleep(5 * time.Second)
	s.Len(s.line.attempted(), 3, "a phone rang after the last transfer that is allowed")
	s.Contains(resultsOf(s.reported()), tooManyUnfinished)
	s.False(s.left(), "the agent left the caller alone")
	return slices.DeleteFunc(resultsOf(s.reported()), func(result string) bool {
		return result == callerNotAsked || result == tooManyUnfinished
	})
}

func byCaller(int) stt.Participant { return alice }

func (s *AgentSuite) TestThreeCutIntroductionsAreTheLastWhenThePersonSpeaksAfterEach() {
	s.onFakeClock(func() {
		s.Equal([]string{introductionCut, introductionCut, lastCut},
			s.endsTransfers(personOfTransfer, s.cutsTheIntroduction, s.cutsTheIntroduction, s.cutsTheIntroduction))
		s.Empty(s.line.hungUp(), "a person who had joined was hung up")
	})
}

func (s *AgentSuite) TestThreeCutIntroductionsAreTheLastWhenTheCallerAsksAfterEach() {
	s.onFakeClock(func() {
		s.endsTransfers(byCaller, s.cutsTheIntroduction, s.cutsTheIntroduction, s.cutsTheIntroduction)
	})
}

func (s *AgentSuite) TestAPersonWhoLeftCountsAndTheModelIsToldOnTheLastOne() {
	s.onFakeClock(func() {
		s.Equal([]string{nobodyAnswered, introductionCut, lastLeft},
			s.endsTransfers(byCaller, s.rings, s.cutsTheIntroduction, s.losesThePerson))
	})
}

func (s *AgentSuite) TestATransferThatNobodyAnswersCountsTogetherWithCutIntroductions() {
	s.onFakeClock(func() {
		s.Equal([]string{personLeft, introductionCut, lastUnanswered},
			s.endsTransfers(byCaller, s.losesThePerson, s.cutsTheIntroduction, s.rings))
	})
}

func (s *AgentSuite) TestAVoiceThatRefusesTheIntroductionCountsAndTheModelIsToldOnTheLastOne() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.Equal([]string{toolFailed + inYourOwnWords, nobodyAnswered, lastRefused},
			s.endsTransfers(byCaller, s.refusesTheIntroduction, s.rings, s.refusesTheIntroduction))

		failed := s.logs.records("the last transfer that the limit allows failed")
		s.Require().Len(failed, 1)
		s.Contains(fmt.Sprint(failed[0]), "the voice is down")
	})
}

// rings lets the phone ring until the transfer gives up.
func (s *AgentSuite) rings(int) { time.Sleep(arrivalTimeout) }

func (s *AgentSuite) TestThreeIntroductionsThatANativeModelStopsAreTheLast() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		for i := range 3 {
			s.eventually(func() bool { return len(s.line.attempted()) == i+1 }, "the transfer was not dialled")
			time.Sleep(time.Second)
			s.speak(personOfTransfer(i))
			// The model still owes a reply to the turn before, so the introduction waits its whole five seconds.
			time.Sleep(greetingLimit + time.Second)
			prompts, _, _ := model.told()
			s.Require().Len(prompts, i+1, "the human was never introduced")
			reply := fmt.Sprintf("introduction-%d", i)
			model.emitter.Send(sts.ResponseStarted{ResponseID: reply, Generation: 2})
			model.emitter.Send(sts.ResponseComplete{ResponseID: reply, Generation: 2, Interrupted: true})
			time.Sleep(time.Second)
			model.hears(personOfTransfer(i))
			model.asks(fmt.Sprintf("again-%d", i), "transfer", warmTransfer)
		}
		time.Sleep(time.Second)

		_, answers, _ := model.told()
		s.Equal([]string{introductionCut, introductionCut, lastCut, tooManyUnfinished}, answers)
		s.Len(s.line.attempted(), 3)
		s.False(s.left(), "the agent left the caller alone")
	})
}

// The wait for the person looks for them four times a second, so an interrupt can come before it has seen them.
func (s *AgentSuite) TestAnInterruptInTheMomentThePersonJoinsCountsToo() {
	s.onFakeClock(func() {
		s.keepsTransferring()
		s.eventually(func() bool { return len(s.line.attempted()) == 1 }, "nobody was dialled")
		time.Sleep(1100 * time.Millisecond)
		s.speak(human)
		time.Sleep(10 * time.Millisecond)
		s.agent.Interrupt()
		time.Sleep(time.Second)
		s.Require().Empty(transferredIn(s.reported()), "the person was seen before the interrupt")

		s.agent.transfers.mu.Lock()
		defer s.agent.transfers.mu.Unlock()
		s.Equal(1, s.agent.transfers.unfinished)
		s.True(s.agent.transfers.awaitsCaller)
	})
}

func (s *AgentSuite) TestThePersonCanBeTransferredOnWhenTheCallerLeftWhileNoAgentWasOnTheCall() {
	s.onFakeClock(func() {
		s.keepsTransferring()
		time.Sleep(5 * time.Second)
		s.cutsTheIntroduction(0)
		time.Sleep(3 * time.Second)
		before := s.agent
		s.join(true)
		s.agent.Continue(before)
		s.model.reply, s.model.keepCalling = []string{"I will try them."}, true
		s.asksFor("transfer", warmTransfer)
		s.agent.attend(Attendance{Participant: personOfTransfer(0), Joined: true})
		s.speak(personOfTransfer(0))

		s.says(personOfTransfer(0), "please find me somebody else")

		s.eventually(func() bool { return len(s.line.attempted()) == 2 }, "the person who is alone on the call was refused")
	})
}
