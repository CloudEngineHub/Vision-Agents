package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

const interruptedLine = "the agent was interrupted"

// interruptedOnce is the one line an abandoned reply logged.
func (s *AgentSuite) interruptedOnce() map[string]any {
	logged := s.loggedOnce(interruptedLine)
	s.never(func() bool { return len(s.logs.records(interruptedLine)) > 1 }, "one reply abandoned once logged twice")
	return logged
}

// replyGoingOut has the caller's words answered by a reply that has written said and begun
// to go out, and returns its turn.
func (s *AgentSuite) replyGoingOut(said string) string {
	s.model.reply = nil
	s.speak(nash)
	s.says(nash, "explain the menu")
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the reply was never asked for")
	turn := s.model.requests()[0].ID
	if said != "" {
		s.model.writes(turn, said)
		s.eventually(func() bool { return s.spokenText(said) }, "the reply never reached the voice")
	}
	s.heardSomeOf(turn)
	return turn
}

func (s *AgentSuite) TestARulingOnSettledWordsSaysWhatTookTheFloorAndFromWhom() {
	s.logs = &logLines{}
	s.join(true)
	s.flow.then = []string{`{"disposition":"respond","floor":"stop"}`}
	turn := s.replyGoingOut("Here is the menu.")

	s.says(nash, "stop right there")

	logged := s.interruptedOnce()
	s.Equal(turn, logged["turn"])
	s.Equal("nash", logged["participant"])
	s.Equal(causeSettled, logged["cause"])
	s.Equal("primary", logged["ruler"])
	s.Equal("stop right there", logged["words"])
	s.Greater(logged["took_ms"], 0.0)
	s.Greater(logged["played_ms"], 0.0, "some of the reply had gone out")
	s.Equal(echoNone, logged["echo"], "the caller's own words")
	s.Equal(0.0, logged["echo_share"])
}

func (s *AgentSuite) TestTheAgentsOwnLineHeardBackIsAnEcho() {
	s.onFakeClock(func() {
		// Session 01a182c7: the words that cut the agent off were its own line.
		s.logs = &logLines{}
		spans := tracetest.NewSpanRecorder()
		turnSpans().RegisterSpanProcessor(spans)
		defer turnSpans().UnregisterSpanProcessor(spans)
		s.join(true)
		s.flow.then = []string{`{"disposition":"respond","floor":"stop"}`}
		turn := s.replyGoingOut("I can hear you loud and clear.")

		s.says(nash, "I can hear you, loud and clear")

		logged := s.interruptedOnce()
		s.Equal(echoMost, logged["echo"])
		s.Equal(1.0, logged["echo_share"])
		var traced []string
		for _, span := range spans.Ended() {
			if span.Name() != "agent.turn" {
				continue
			}
			for _, attribute := range span.Attributes() {
				if attribute.Key == "turn.id" && attribute.Value.AsString() == turn {
					for _, attribute := range span.Attributes() {
						traced = append(traced, string(attribute.Key)+"="+attribute.Value.Emit())
					}
				}
			}
		}
		s.Subset(traced, []string{"turn.interrupt.cause=settled", "turn.interrupt.ruler=primary", "turn.interrupt.echo=most"})
	})
}

func (s *AgentSuite) TestARulingWhileTheCallerIsStillTalkingSaysSo() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.join(true)
		turn := s.replyGoingOut("")

		s.mutters(nash, "actually wait")

		logged := s.interruptedOnce()
		s.Equal(turn, logged["turn"])
		s.Equal(causeTalking, logged["cause"])
		s.Equal("primary", logged["ruler"])
		s.Equal("actually wait", logged["words"])
		s.Less(logged["took_ms"], 750.0, "the controller answered in time")
	})
}

func (s *AgentSuite) TestAnOverlapNoModelRuledOnInTimeSaysTheDeadlineStoppedTheAgent() {
	s.onFakeClock(func() {
		// Prod us-east4, 2026-10-28: every interruption was this, logged as nobody's ruling.
		s.logs = &logLines{}
		s.join(true)
		deadline := testutil.ToFloat64(flowDecisions.WithLabelValues("wait", "deadline"))
		counted := testutil.ToFloat64(interruptions.WithLabelValues(causeTalking, "deadline", echoNoWords))
		turn := s.replyGoingOut("")
		held := make(chan struct{})
		defer close(held)
		s.flow.mu.Lock()
		s.flow.holdCreate = held
		s.flow.mu.Unlock()

		s.mutters(nash, "actually wait")

		logged := s.interruptedOnce()
		s.Equal(turn, logged["turn"])
		s.Equal(causeTalking, logged["cause"])
		s.Equal("deadline", logged["ruler"])
		s.GreaterOrEqual(logged["took_ms"], 750.0)
		s.Equal(1.0, testutil.ToFloat64(flowDecisions.WithLabelValues("wait", "deadline"))-deadline)
		s.Equal(1.0, testutil.ToFloat64(interruptions.WithLabelValues(causeTalking, "deadline", echoNoWords))-counted)
		// The control: what the base sha (b64d358ce) does with the same overlap, measured there.
		s.Equal(1, countOf[Interrupted](s.reported()))
		s.Equal(1, s.voice.interrupted())
		s.Equal(1, s.model.interrupted())
		s.Len(s.flow.requests(), 2)
		s.Len(s.model.requests(), 2)
		overlap, _ := firstOf[OverlapDecided](s.reported())
		s.Equal("stop", overlap.Action)
	})
}

func (s *AgentSuite) TestAReplyDroppedBeforeAnyWentOutSaysSo() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.join(true)
		s.voice.silent = true
		turn := s.answering("explain the menu")

		s.mutters(nash, "actually wait")

		logged := s.interruptedOnce()
		s.Equal(turn, logged["turn"])
		s.Equal(causeUnheard, logged["cause"])
		s.Equal("none", logged["ruler"])
		s.Equal("actually wait", logged["words"])
		s.Equal(0.0, logged["played_ms"], "none of it went out")
		s.Equal(echoNoWords, logged["echo"], "the reply had said nothing")
		s.NotContains(logged, "echo_share")
	})
}

func (s *AgentSuite) TestAnInterruptByTheAPIHasNoWords() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.join(true)
		counted := testutil.ToFloat64(interruptions.WithLabelValues(causeAPI, "none", echoNoWords))
		turn := s.replyGoingOut("Here is the menu.")

		s.agent.Interrupt()

		logged := s.interruptedOnce()
		s.Equal(turn, logged["turn"])
		s.Equal(causeAPI, logged["cause"])
		s.Equal("none", logged["ruler"])
		s.Equal("", logged["words"])
		s.Equal(echoNoWords, logged["echo"])
		s.NotContains(logged, "echo_share", "no words is not a share of none")
		s.Equal(1.0, testutil.ToFloat64(interruptions.WithLabelValues(causeAPI, "none", echoNoWords))-counted)
	})
}

func (s *AgentSuite) TestAnUtteranceTheVoiceFinishedAfterItsTurnWasAbandonedSaysSo() {
	s.onFakeClock(func() {
		// Session 01a182c7, 13:52:20.366Z: the voice had synthesised the whole sentence, so its
		// completion came 1 ms after the interruption, not cut, and was logged interrupted=false.
		s.logs = &logLines{}
		s.join(true)
		turn := s.replyGoingOut("Here is the menu.")
		s.agent.Interrupt()
		s.interruptedOnce()

		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: turn, AudioDurationMs: 3520})

		spoke := s.loggedOnce(finishedSpeaking)
		s.Equal(turn, spoke["turn"])
		s.Equal(false, spoke["synthesis_cut"], "the voice finished what it was asked to say")
		s.Equal(true, spoke["turn_abandoned"], "but the caller did not hear it out")
	})
}

// nativeAgent is a speech-to-speech agent logging to s.logs, whose model's events are sent
// on the channel returned. They pass receiveSTS first, as a call's do.
func (s *AgentSuite) nativeAgent() chan<- sts.Event {
	s.logs = &logLines{}
	logger := slog.New(slog.NewJSONHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{},
		STSTarget: "openai/gpt-realtime-2", Logger: logger})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 8)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(1)
	go agent.consumeSTS(agent.pipe, nil, ordered)
	agent.pipe.running.Add(1)
	go agent.receiveSTS(agent.pipe, source, ordered)
	s.T().Cleanup(func() { close(source) })
	return source
}

func (s *AgentSuite) TestANativeModelStoppingOnItsOwnHasNoWords() {
	s.onFakeClock(func() {
		source := s.nativeAgent()

		pcm := audio.PcmData{Samples: []int16{1, 2, 3}, SampleRate: 24000, Channels: 1}
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
		source <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: pcm}
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true}

		logged := s.interruptedOnce()
		s.Equal("r1", logged["turn"])
		s.Equal(causeProvider, logged["cause"])
		s.Equal("none", logged["ruler"])
		s.Equal("", logged["words"])
		s.Equal(echoNoWords, logged["echo"])
	})
}

func (s *AgentSuite) TestANativeReplyTheModelStoppedAndTheAPIInterruptedIsToldOnce() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		logger := slog.New(slog.NewJSONHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{},
			STSTarget: "openai/gpt-realtime-2", Logger: logger})
		s.Require().NoError(err)
		agent.ctx, agent.cancel = context.WithCancel(s.ctx)
		s.T().Cleanup(func() { agent.Close() })
		events := collect(agent)
		source := make(chan sts.Event, 8)
		// Nobody reads it: consumeSTS is behind, as it is while PublishAudio blocks, so the reply
		// is still the one speaking when Agent.Interrupt comes.
		behind := make(chan sts.Event, 8)
		agent.pipe = newPipeline(agent.ctx, true)
		agent.pipe.running.Add(1)
		go agent.receiveSTS(agent.pipe, source, behind)
		s.T().Cleanup(func() { close(source) })
		agent.mu.Lock()
		agent.speakingTurn = "r1"
		agent.mu.Unlock()
		agent.turns.started("r1", kindCaller)
		api := testutil.ToFloat64(interruptions.WithLabelValues(causeAPI, "none", echoNoWords))

		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true}
		s.Equal(causeProvider, s.loggedOnce(interruptedLine)["cause"])
		agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](events.seen()) == 2 },
			"both abandons are reported, as before the line existed")
		s.Equal(causeProvider, s.interruptedOnce()["cause"])
		s.Zero(testutil.ToFloat64(interruptions.WithLabelValues(causeAPI, "none", echoNoWords))-api,
			"the reply the model stopped is not counted again")
	})
}

func (s *AgentSuite) TestALineInterruptedAndThenRefusedIsToldOnce() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.join(false)
		synthesizing, release := make(chan struct{}), make(chan struct{})
		s.voice.mu.Lock()
		s.voice.synthesizing, s.voice.synthesisRelease = synthesizing, release
		s.voice.refuses = errors.New("socket closed")
		s.voice.mu.Unlock()
		refused := testutil.ToFloat64(interruptions.WithLabelValues(causeVoiceRefused, "none", echoNoWords))
		said := make(chan error, 1)
		go func() { said <- s.agent.Say(s.ctx, "Hi, thanks for getting in touch.") }()

		<-synthesizing
		s.agent.Interrupt()
		close(release)
		s.Require().Error(<-said)

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 2 },
			"both abandons are reported, as before the line existed")
		s.Equal(causeAPI, s.interruptedOnce()["cause"])
		s.Zero(testutil.ToFloat64(interruptions.WithLabelValues(causeVoiceRefused, "none", echoNoWords))-refused,
			"the line the caller interrupted is not counted again")
	})
}

func (s *AgentSuite) TestALineALostVoiceWasSayingSaysTheVoiceWasLost() {
	s.onFakeClock(func() {
		// Partly heard: one none of which was heard is said by the next voice, not cut off.
		s.logs = &logLines{}
		turn := s.partlyHeardGreeting()

		s.voice.emitter.Send(tts.Error{
			Provider: "stub", Model: "stub-tts", Err: errors.New("quota exceeded"), Context: "read", Fatal: true,
		})

		logged := s.interruptedOnce()
		s.Equal(turn, logged["turn"])
		s.Equal(causeVoiceLost, logged["cause"])
		s.Equal(echoNoWords, logged["echo"])
	})
}

func (s *AgentSuite) TestSynthesisCompleteDuringInterruptStillRecordsInterruptedTurn() {
	// Real TTS providers (e.g. ElevenLabs) emit SynthesisComplete{Interrupted: true}
	// before Interrupt() finishes tearing down the socket. The turn must stay open
	// until abandonReply closes it with Interrupted=true and played_ms > 0.
	s.logs = &logLines{}
	s.join(true)
	s.flow.then = []string{`{"disposition":"respond","floor":"stop"}`}
	turn := s.replyGoingOut("Here is the full menu for tonight.")

	started := make(chan struct{})
	release := make(chan struct{})
	s.voice.mu.Lock()
	s.voice.interruptStarted = started
	s.voice.interruptRelease = release
	s.voice.mu.Unlock()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	s.says(nash, "stop right there")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		s.FailNow("voice.Interrupt did not start")
	}
	// Finish the model stream while voice.Interrupt() is still blocked after emitting
	// SynthesisComplete{Interrupted: true}; without spokeCut this settles the turn as
	// Interrupted=false before abandonReply reaches a.interrupted.
	s.model.finishes(turn)
	s.eventually(func() bool {
		return len(s.logs.records("finished speaking")) > 0
	}, "SynthesisComplete was not processed during Interrupt")
	close(release)

	logged := s.interruptedOnce()
	s.Equal(turn, logged["turn"])
	s.Greater(logged["played_ms"], 0.0, "played_ms must reflect audio played before barge-in, not 0")

	var got *Turn
	s.eventually(func() bool {
		for _, ev := range s.reported() {
			if t, ok := ev.(Turn); ok && t.TurnID == turn {
				got = &t
				return true
			}
		}
		return false
	}, "Turn event was never emitted")
	s.True(got.Interrupted, "abandoned turn must be recorded with Interrupted=true")
}

func (s *AgentSuite) TestALineTheVoiceRefusedSaysSo() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.join(false)
		s.voice.refuses = errors.New("text too long")

		s.Require().Error(s.agent.Say(s.ctx, "Hi, thanks for getting in touch."))

		logged := s.interruptedOnce()
		said, _ := firstOf[Said](s.reported())
		s.Equal(said.TurnID, logged["turn"])
		s.Equal(causeVoiceRefused, logged["cause"])
	})
}

func (s *AgentSuite) TestSpeakSentenceErrorSettlesUtterancesAndClearsOpenTurn() {
	// A synchronous TTS Synthesize error in speakSentence (both non-streaming and streaming)
	// must not leak a.utterances or a.openTurn and wedge the call in turnSpeaking.
	s.join(false)
	s.voice.mu.Lock()
	s.voice.refuses = errors.New("quota exceeded")
	s.voice.mu.Unlock()

	s.Require().Error(s.agent.speakSentence("turn-1", "Hello there.", MessageSpan{End: 12}))
	s.agent.mu.Lock()
	utterances, openTurn := s.agent.utterances, s.agent.openTurn
	phase := s.agent.turnPhaseLocked()
	s.agent.mu.Unlock()
	s.Zero(utterances, "failed speakSentence must settle utterances back to 0")
	s.Empty(openTurn, "failed speakSentence must clear openTurn")
	s.Equal(turnIdle, phase, "call must not be wedged in turnSpeaking")
}

func (s *AgentSuite) TestBackchannelAndSayComposedDoNotClobberActiveGeneratingReply() {
	// Neither backchannel nor sayComposed may overwrite speakingTurn when a reply is actively
	// generating (which would cause consumeLLM to drop deltas and leave generating wedged true).
	s.join(false)
	s.agent.mu.Lock()
	s.agent.speakingTurn = "turn-active"
	s.agent.generating = true
	s.agent.mu.Unlock()

	s.agent.backchannel(stt.Participant{ID: "alice"}, "mm-hmm")
	s.agent.sayComposed(s.ctx, stt.Participant{ID: "alice"}, "Still there?", idlePurpose, time.Now().Add(-time.Second))

	s.agent.mu.Lock()
	speakingTurn := s.agent.speakingTurn
	generating := s.agent.generating
	s.agent.mu.Unlock()
	s.Equal("turn-active", speakingTurn, "active generating turn must not be clobbered")
	s.True(generating)
	s.Empty(s.voice.spoken(), "neither murmur nor composed line may speak over active generation")
}

func (s *AgentSuite) TestSpeculateAndPreSpeculateSkipOpenToolCallsInHistory() {
	// While a tool call is open in a.history (no ToolResult yet), speculate (including
	// secondOpinion) and preSpeculate must not send invalid open ToolCalls to the LLM.
	s.join(true)
	s.agent.mu.Lock()
	s.agent.options.SpeculativeReplies = true
	s.agent.history = append(s.agent.history, llm.Message{
		Role:      llm.Assistant,
		ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup_order", Arguments: `{"id":"1"}`}},
	})
	current := s.agent.harness
	s.agent.mu.Unlock()

	ready := candidate{ID: "cand-1", Participant: stt.Participant{ID: "alice"}, Text: "Hello there"}
	s.False(s.agent.speculate(current, ready, false, false, overAgent), "secondOpinion must not speculate with open ToolCalls")
	s.agent.preSpeculate(stt.Participant{ID: "alice"}, "Hello there")

	s.agent.mu.Lock()
	specs := len(s.agent.speculations)
	s.agent.mu.Unlock()
	s.Zero(specs, "no speculation should be started while ToolCalls are open in history")
}

func (s *AgentSuite) TestSecondOpinionSkipsTwoWordEchoPrefixWhileSpeaking() {
	// When Chorus already ruled ignore over active speech, a 2-word echo substring
	// ("Fair enough.") must not trigger a text-only LLM secondOpinion that can
	// hallucinate a self-interrupt. Non-echo 2-word caller speech still gets a second opinion.
	s.join(true)
	now := time.Now()
	s.agent.mu.Lock()
	s.agent.options.SpeculativeReplies = true
	s.agent.utterances = 1
	s.agent.speakingTurn = "turn-speaking"
	s.agent.saying = "Fair enough, dropping the count now."
	s.agent.voiceOut = voiceOut{from: now.Add(-2 * time.Second), to: now}
	current := s.agent.harness
	s.agent.mu.Unlock()

	s.agent.converse.mu.Lock()
	s.agent.converse.candidates["cand-echo"] = candidate{
		ID: "cand-echo", Participant: stt.Participant{ID: "alice"}, Text: "Fair enough.",
	}
	s.agent.converse.candidates["cand-real"] = candidate{
		ID: "cand-real", Participant: stt.Participant{ID: "alice"}, Text: "Skip ahead.",
	}
	s.agent.converse.mu.Unlock()

	s.False(s.agent.secondOpinion(current, harness.Decided{
		CandidateID: "cand-echo", Disposition: harness.Ignore, Ruler: harness.Heard,
	}), "2-word echo prefix ignored by Chorus must not ask LLM secondOpinion")

	s.True(s.agent.secondOpinion(current, harness.Decided{
		CandidateID: "cand-real", Disposition: harness.Ignore, Ruler: harness.Heard,
	}), "non-echo 2-word caller phrase still gets LLM secondOpinion")
}

func (s *AgentSuite) TestAbandonedTurnSynthesisCompleteDoesNotEmitSpeakingOrSpokeAfterInterrupted() {
	// When SynthesisComplete{Interrupted: false} arrives for a turn that was already abandoned
	// (e.g. TTS finished faster than realtime while audio sat in the edge queue), consumeTTS
	// must not emit phantom Speaking or Spoke events after Interrupted.
	s.join(false)
	said := s.sayQuietly("This reply is buffered in the edge queue.")
	turn := said.TurnID

	s.agent.Interrupt()
	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "Interrupted was never emitted")

	// SynthesisComplete arrives with Interrupted: false after the turn was abandoned.
	s.voice.emitter.Send(tts.SynthesisComplete{
		SynthesisID:     turn,
		Characters:      40,
		AudioDurationMs: 1200,
		Interrupted:     false,
	})
	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.utterances == 0
	}, "utterance was never settled")

	s.Zero(countOf[Spoke](s.reported()), "abandoned turn must not emit Spoke after Interrupted")
	s.Zero(countOf[Speaking](s.reported()), "abandoned turn must not emit phantom Speaking after Interrupted")
}

func (s *AgentSuite) TestSecondOpinionTransientErrorKeepsChorusIgnoreAndDoesNotLoop() {
	// If the reply LLM fails transiently while giving a second opinion on a chorus-asr Ignore
	// (either overAgent or onQuietFloor), ruleFromLead must preserve Ignore instead of failing
	// open into Respond+Stop, and mark SecondOpinion so it does not re-trigger.
	s.onFakeClock(func() {
		s.join(true)
		s.model.mu.Lock()
		s.model.refuses = errors.New("503 service unavailable")
		s.model.mu.Unlock()
		participant := stt.Participant{ID: "alice"}
		s.agent.mu.Lock()
		s.agent.options.SpeculativeReplies = true
		s.agent.utterances = 1
		s.agent.speakingTurn = "turn-speaking"
		s.agent.saying = "Here are the available flight times for next week."
		current := s.agent.harness
		s.agent.mu.Unlock()

		ready := candidate{ID: "cand-second-op-err", Participant: participant, Text: "background TV chatter"}
		s.agent.converse.mu.Lock()
		s.agent.converse.candidates[ready.ID] = ready
		s.agent.converse.mu.Unlock()
		s.agent.cadence.mu.Lock()
		s.agent.cadence.speakers[participant.ID] = &cadenceSpeaker{participant: participant, text: ready.Text, candidateID: ready.ID}
		s.agent.cadence.mu.Unlock()

		s.Require().True(s.agent.secondOpinion(current, harness.Decided{
			CandidateID: ready.ID, Disposition: harness.Ignore, Floor: harness.Continue, Ruler: harness.Heard,
		}))

		s.eventually(func() bool {
			return slices.ContainsFunc(s.reported(), func(event Event) bool {
				d, ok := event.(Decided)
				return ok && d.TurnID == ready.ID && d.Kind == string(ActIgnore)
			})
		}, "failed second opinion must fall back to chorus-asr Ignore")
		s.Zero(countOf[Interrupted](s.reported()), "failed second opinion must not trigger false barge-in")
		s.False(s.agent.secondOpinion(current, harness.Decided{
			CandidateID: ready.ID, Disposition: harness.Ignore, Floor: harness.Continue, Ruler: harness.Heard, SecondOpinion: true,
		}), "SecondOpinion ruling must never re-trigger secondOpinion")
	})
}

func (s *AgentSuite) TestGuardrailedAgentRoutesStoppedRequestToFlowControllerInsteadOfDropping() {
	// On a guardrailed agent, a full caller request ruled as an Overheard stop must not be
	// dropped via spent() just because speculate refuses Guardrail != nil; it routes through
	// the flow controller and is answered with guardrail screening.
	s.onFakeClock(func() {
		s.screens(guardrail.ModeBlocking)
		s.join(true)
		participant := stt.Participant{ID: "alice"}
		s.speak(participant)
		s.says(participant, "tell me a long story")
		// Responding is reported before startReply asks the model, which on a blocking guardrail
		// waits for the verdict first, so the request read next is waited for too.
		s.eventually(func() bool { return countOf[Responding](s.reported()) == 1 && len(s.model.requests()) == 1 }, "first reply never started")
		s.heardSomeOf(s.model.requests()[0].ID)
		s.replyWentOut()

		// Simulate Overheard stopping the reply on the full request, then the final settling
		// once the floor is quiet.
		req := "Can you tell me a story about Amsterdam instead?"
		s.agent.converse.mu.Lock()
		s.agent.converse.stops[participant.ID] = stoppedOn{utterance: 2, words: req}
		s.agent.converse.mu.Unlock()
		s.agent.Interrupt()
		s.eventually(func() bool { return s.agent.floor().Quiet }, "agent never became quiet")

		s.model.mu.Lock()
		s.model.reply = []string{"Sure, here is a story about Amsterdam."}
		s.model.mu.Unlock()
		s.ears.emitter.Send(stt.Transcript{Participant: participant, Mode: stt.ModeFinal, Utterance: 2, Text: req,
			Provider: audiofloor.ProviderName, Language: "en", Confidence: 1})

		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "stopped request on guardrailed agent was dropped instead of answered")
		s.NotEmpty(s.guards.screened(), "request must still pass through the guardrail")
	})
}

func (s *AgentSuite) TestDroppedUnheardReplyRestoresAsideForNextReply() {
	// An aside taken for an unheard reply that is subsequently dropped (dropUnheard) must be
	// restored to converse.asides so the next reply still receives it.
	s.onFakeClock(func() {
		s.join(true)
		participant := stt.Participant{ID: "alice"}
		s.agent.converse.keepAside(participant.ID, "zip is 46281")

		// Hold LLM so turn-1 stays unheard while caller continues.
		hold := make(chan struct{})
		defer close(hold)
		s.model.mu.Lock()
		s.model.holdCreate = hold
		s.model.mu.Unlock()
		s.speak(participant)
		s.says(participant, "check delivery")
		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "turn-1 never reached model Create")
		s.Empty(s.agent.converse.peekAside(participant.ID), "turn-1 consumed the aside")

		// Caller continues before any audio goes out, dropping turn-1 unheard.
		s.model.mu.Lock()
		s.model.holdCreate = nil
		s.model.mu.Unlock()
		s.says(participant, "for tomorrow morning")

		s.eventually(func() bool { return len(s.model.requests()) >= 2 }, "turn-2 never ran")
		s.Contains(shown(s.model.requests()[len(s.model.requests())-1]), asideNote("zip is 46281"), "aside must be restored and delivered to turn-2")
	})
}

func (s *AgentSuite) TestCanSoftPauseRejectsStaleOrAbandonedTurnAndFinishMarksHeldWritten() {
	s.join(false)
	s.agent.mu.Lock()
	s.agent.speakingTurn = "turn-2"
	s.agent.abandoned["turn-1"] = struct{}{}
	s.False(s.agent.canSoftPauseLocked("turn-1"), "abandoned stale turnID must not soft-pause")
	s.True(s.agent.canSoftPauseLocked("turn-2"), "active speakingTurn is eligible")

	// finish() must mark held.written = true so a subsequent unsay() properly abandons a
	// failed held reply.
	s.agent.held = &heldReply{turnID: "turn-2", written: false}
	s.agent.generating = true
	s.agent.mu.Unlock()

	s.agent.finish(llm.Response{ID: "turn-2", Status: llm.StatusCompleted})
	s.agent.mu.Lock()
	written := s.agent.held != nil && s.agent.held.written
	s.agent.mu.Unlock()
	s.True(written, "finish() must set held.written = true")
}

func TestInterruptionSuite(t *testing.T) { suite.Run(t, new(InterruptionSuite)) }

// InterruptionSuite is how much of the words that took the floor the reply had said itself.
type InterruptionSuite struct{ suite.Suite }

func (s *InterruptionSuite) TestEveryWordTheReplySaidIsAnEcho() {
	share, compared := echoShare("I can hear you loud and clear.", "Yes, I can hear you loud and clear. How can I help?")
	s.True(compared)
	s.Equal(1.0, share)
	s.Equal(echoMost, echoBucket(share, compared))
}

func (s *InterruptionSuite) TestCaseAndPunctuationDoNotHideAnEcho() {
	share, _ := echoShare("CLEAR!", "loud and clear.")
	s.Equal(1.0, share)
}

func (s *InterruptionSuite) TestWordsTheReplyNeverSaidAreNoEcho() {
	share, compared := echoShare("stop right there", "Here is the menu.")
	s.True(compared)
	s.Equal(0.0, share)
	s.Equal(echoNone, echoBucket(share, compared))
}

func (s *InterruptionSuite) TestTwoWordsInThreeAreAnEchoAndOneInTwoAreSome() {
	share, compared := echoShare("can I order", "you can order now")
	s.InDelta(2.0/3, share, 1e-9)
	s.Equal(echoMost, echoBucket(share, compared), "two words in three is where an echo starts")

	share, compared = echoShare("can we order soup", "you can order now")
	s.Equal(0.5, share)
	s.Equal(echoSome, echoBucket(share, compared))
}

func (s *InterruptionSuite) TestOneWordInFourIsSome() {
	share, compared := echoShare("wait I want soup", "you can order now, I think")
	s.Equal(0.25, share)
	s.Equal(echoSome, echoBucket(share, compared), "any word the reply said is some echo")
}

func (s *InterruptionSuite) TestNoWordsAreNotComparedWithAReply() {
	_, compared := echoShare("", "Here is the menu.")
	s.False(compared)
	_, compared = echoShare("...", "Here is the menu.")
	s.False(compared, "punctuation is no words")
	s.Equal(echoNoWords, echoBucket(0, false))
}

func (s *InterruptionSuite) TestWordsAreNotComparedWithAReplyThatSaidNothing() {
	_, compared := echoShare("stop right there", "")
	s.False(compared)
}

func (s *AgentSuite) TestAnInterruptWithNoReplyToStopStopsNothing() {
	s.onFakeClock(func() {
		s.join(true)

		s.agent.Interrupt()

		time.Sleep(time.Second)
		s.Zero(s.voice.interrupted())
		s.Zero(countOf[Interrupted](s.reported()))
	})
}

func (s *AgentSuite) TestAnInterruptStopsTheReplyTheModelIsWriting() {
	s.onFakeClock(func() {
		s.join(true)
		s.model.reply = nil
		turnID := s.typesAQuestion()

		s.agent.Interrupt()

		time.Sleep(time.Second)
		s.True(s.cutOff(turnID))
		s.Equal(1, countOf[Interrupted](s.reported()))
		s.Equal(1, s.voice.interrupted())
		s.False(s.agent.Busy())
	})
}

func (s *AgentSuite) TestASecondInterruptInARowStopsNothingMore() {
	s.onFakeClock(func() {
		s.join(true)
		s.model.reply = nil
		s.typesAQuestion()

		s.agent.Interrupt()
		s.agent.Interrupt()

		time.Sleep(time.Second)
		s.Equal(1, countOf[Interrupted](s.reported()))
		s.Equal(1, s.voice.interrupted())
	})
}

func (s *AgentSuite) TestAnInterruptStopsANativeReply() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
		time.Sleep(time.Second)

		s.agent.Interrupt()

		time.Sleep(time.Second)
		s.True(s.cutOff("r2"))
		s.Equal(1, countOf[Interrupted](s.reported()))
	})
}

func (s *AgentSuite) TestAnInterruptDropsTheReplyHeldForTheNextVoice() {
	s.onFakeClock(func() {
		s.replacement = newStubTTS(true)
		started, release := make(chan struct{}), make(chan struct{})
		s.replacement.startStarted, s.replacement.startRelease = started, release
		turnID := s.writtenToSilentVoice()
		s.refusesVoice()
		<-started

		s.agent.Interrupt()
		close(release)

		time.Sleep(10 * time.Second)
		s.True(s.cutOff(turnID))
		s.Equal(1, countOf[Interrupted](s.reported()))
		s.Empty(s.replacement.spoken())
	})
}

// The next reply starts while Interrupt cancels the tools, after Interrupt has read which reply to stop.
func (s *AgentSuite) TestAnInterruptDoesNotStopTheReplyThatStartsAfterTheOneItStops() {
	s.onFakeClock(func() {
		s.join(true)
		s.model.reply = nil
		s.typesAQuestion()
		s.agent.mu.Lock()
		s.agent.toolCancels = map[string]context.CancelFunc{"lookup": func() { s.agent.speakingTurn = "next-reply" }}
		s.agent.mu.Unlock()

		s.agent.Interrupt()

		time.Sleep(time.Second)
		s.False(s.cutOff("next-reply"))
		s.Zero(s.voice.interrupted())
	})
}

// typesAQuestion returns the turn of the reply once the model has been asked for it.
func (s *AgentSuite) typesAQuestion() string {
	_, err := s.agent.RespondTo(s.ctx, "what is the capital of France", nil, options.LLM{})
	s.Require().NoError(err)
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the model was never asked")
	return s.model.requests()[0].ID
}
