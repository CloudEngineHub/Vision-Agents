package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing/synctest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// stubSTS is a speech-to-speech model that hears whatever it is sent and says nothing.
type stubSTS struct {
	emitter      *sts.Emitter
	instructions string

	mu          sync.Mutex
	heard       int
	closed      bool
	interrupted []int
}

func newStubSTS(instructions string) *stubSTS {
	return &stubSTS{emitter: sts.NewEmitter(sts.EmitterBuffer), instructions: instructions}
}

func (s *stubSTS) Start(context.Context) error { return nil }

func (s *stubSTS) ProcessAudio(sts.PcmData, sts.Participant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heard++
	return nil
}

func (s *stubSTS) SendText(string, sts.Participant) error { return nil }
func (s *stubSTS) SendFrame(llm.ImagePart) error          { return sts.ErrNoImages }
func (s *stubSTS) SetInstructions(string) error           { return nil }
func (s *stubSTS) SetTools([]llm.Tool) error              { return nil }
func (s *stubSTS) Answer(string, string, error) error     { return nil }
func (s *stubSTS) Prompt(string) error                    { return nil }
func (s *stubSTS) Interrupt(heardMs int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interrupted = append(s.interrupted, heardMs)
	return nil
}

func (s *stubSTS) interruptedMs() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.interrupted)
}
func (s *stubSTS) Events() <-chan sts.Event { return s.emitter.Events() }

func (s *stubSTS) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.emitter.Close()
	return nil
}

func (s *stubSTS) Provider() string { return "openai" }
func (s *stubSTS) Model() string    { return "gpt-realtime-2" }
func (s *stubSTS) SampleRate() int  { return 24_000 }

func (s *stubSTS) Capabilities() sts.Capabilities {
	return sts.Capabilities{
		InputModalities: []string{"image"},
		Text:            true, Tools: true, InputTranscript: true, OutputTranscript: true,
		SemanticTurns: true, ManualTurns: true, Endpointing: true,
		InstructionsMidSession: true, ToolsMidSession: true, Usage: true,
	}
}

func (s *stubSTS) hearing() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heard, s.closed
}

// swappable is what a session that moves between models opened: every provider is a
// fresh stub per session, by provider name, so a test can tell the old ones from the new.
type swappable struct {
	mu     sync.Mutex
	opens  map[string]int
	models map[string][]*stubLLM
	voices map[string][]*stubTTS
	ears   []*stubSTT
	// flows are the flow controllers opened, in order.
	flows  []*stubLLM
	speech []*stubSTS

	// refuses is the error a provider's conversation models answer with, so a test can
	// offer a model that a session opens onto but that never replies.
	refuses map[string]error
	// deaf is the error a provider's transcribers fail to start with.
	deaf map[string]error
	// held is a gate a provider's transcribers wait on in Start until it is closed.
	held map[string]chan struct{}
	// muted is the error a provider's voices fail to open with.
	muted map[string]error
}

// mute makes every voice opened on a provider from now on fail to open with err.
func (w *swappable) mute(provider string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.muted[provider] = err
}

// holdStart makes every transcriber opened on a provider from now on wait in Start until the
// returned release is called.
func (w *swappable) holdStart(provider string) (release func()) {
	gate := make(chan struct{})
	w.mu.Lock()
	w.held[provider] = gate
	w.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

// deafen makes every transcriber opened on a provider from now on fail to start with err.
func (w *swappable) deafen(provider string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deaf[provider] = err
}

// refuse makes every conversation model opened on a provider from now on answer with err.
func (w *swappable) refuse(provider string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refuses[provider] = err
}

func (w *swappable) model(provider string) *stubLLM {
	w.mu.Lock()
	defer w.mu.Unlock()
	opened := w.models[provider]
	if len(opened) == 0 {
		return nil
	}
	return opened[len(opened)-1]
}

func (w *swappable) voice(provider string) *stubTTS {
	w.mu.Lock()
	defer w.mu.Unlock()
	opened := w.voices[provider]
	if len(opened) == 0 {
		return nil
	}
	return opened[len(opened)-1]
}

func (w *swappable) listener() *stubSTT {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.ears) == 0 {
		return nil
	}
	return w.ears[len(w.ears)-1]
}

// opened is how many transcribers the router has built.
func (w *swappable) opened() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.ears)
}

func (w *swappable) conversing() *stubSTS {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.speech) == 0 {
		return nil
	}
	return w.speech[len(w.speech)-1]
}

// swapConfig routes two providers, so a session can be moved from one to the other. The
// "either" shortcut routes to both, so one can take over from the other.
func swapConfig() routing.ModalityConfig {
	return routing.ModalityConfig{Providers: []routing.ProviderConfig{
		{Provider: "stub", Model: "stub-model", Languages: []string{"en"}, Realtime: true},
		{Provider: "other", Model: "other-model", Languages: []string{"en"}, Realtime: true},
	}, Aliases: map[string]routing.Alias{"either": {Only: []string{"stub/stub-model", otherTarget}}}}
}

// joinSwappable joins a cascade on the stub providers, with the other providers and a
// speech-to-speech model available to move it onto.
func (s *AgentSuite) joinSwappable() *swappable {
	w := &swappable{
		opens:   map[string]int{},
		models:  map[string][]*stubLLM{},
		voices:  map[string][]*stubTTS{},
		refuses: map[string]error{},
		deaf:    map[string]error{},
		held:    map[string]chan struct{}{},
		muted:   map[string]error{},
	}
	logger := slog.New(slog.DiscardHandler)

	// Each cascade opens its conversation model and then its flow controller, so the opens
	// alternate between the two.
	reasoning := llmrouter.NewRegistry()
	transcription := sttrouter.NewRegistry()
	speaking := ttsrouter.NewRegistry()
	for _, provider := range []string{"stub", "other"} {
		reasoning.Register(provider, func(routing.Spec) (llmrouter.Provider, error) {
			opened := newStubLLM()
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.opens[provider]%2 == 0 {
				opened.reply = []string{"Hello there."}
				opened.refuses = w.refuses[provider]
				w.models[provider] = append(w.models[provider], opened)
			} else {
				opened.reply = []string{`{"disposition":"respond","floor":"stop"}`}
				w.flows = append(w.flows, opened)
			}
			w.opens[provider]++
			return opened, nil
		})
		transcription.Register(provider, func(routing.Spec) (stt.STT, error) {
			opened := newStubSTT()
			w.mu.Lock()
			defer w.mu.Unlock()
			opened.startErr = w.deaf[provider]
			opened.startGate = w.held[provider]
			w.ears = append(w.ears, opened)
			return opened, nil
		})
		speaking.Register(provider, func(routing.Spec) (tts.TTS, error) {
			opened := newStubTTS(true)
			w.mu.Lock()
			defer w.mu.Unlock()
			if err := w.muted[provider]; err != nil {
				return nil, err
			}
			w.voices[provider] = append(w.voices[provider], opened)
			return opened, nil
		})
	}
	reasoner, err := llmrouter.New(llmrouter.Options{Config: swapConfig(), Registry: reasoning, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	transcriber, err := sttrouter.New(sttrouter.Options{Config: swapConfig(), Registry: transcription, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)
	speaker, err := ttsrouter.New(ttsrouter.Options{Config: swapConfig(), Registry: speaking, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	models := stsrouter.NewRegistry()
	models.Register("openai", func(spec routing.Spec) (sts.STS, error) {
		opened := newStubSTS(spec.STS.Instructions)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.speech = append(w.speech, opened)
		return opened, nil
	}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	conversing, err := stsrouter.New(stsrouter.Options{Config: config[routing.STS], Registry: models, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(conversing.Close)

	s.edge = newLoopbackEdge()
	var edge Edge = s.edge
	if s.edgeFactory != nil {
		edge = s.edgeFactory(s.edge)
	}
	s.agent, err = New(Options{
		Edge:           edge,
		Instructions:   "be brief",
		CustomerID:     "acme",
		LLM:            reasoner,
		LLMTarget:      "stub/stub-model",
		STT:            transcriber,
		STTTarget:      "stub/stub-model",
		TTS:            speaker,
		TTSTarget:      "stub/stub-model",
		STS:            conversing,
		AudioFloor:     s.floor,
		AudioFloorMode: s.floorMode,
		Logger:         logger,
	})
	s.Require().NoError(err)
	s.Require().NoError(s.agent.Join(s.ctx))
	s.events = collect(s.agent)
	s.T().Cleanup(func() { <-s.events.done })
	s.T().Cleanup(func() { _ = s.agent.Close() })
	return w
}

// hears has a participant say something the transcriber settles on.
func (s *AgentSuite) hears(w *swappable, participant stt.Participant, text string, answered int) {
	s.hearsIn(w, participant, 0, text, answered)
}

// hearsIn is hears from a transcriber that numbers the participant's utterances, in the
// utterance given.
func (s *AgentSuite) hearsIn(w *swappable, participant stt.Participant, utterance int64, text string, answered int) {
	s.speak(participant)
	// A move closes the listeners it replaces, so the words go to the one the agent holds
	// now, which is the newest one opened.
	s.eventually(func() bool {
		s.agent.mu.Lock()
		_, listening := s.agent.listeners[participant.ID]
		s.agent.mu.Unlock()
		return listening && len(w.listener().transcribed()) > 0
	}, "nobody listened")
	w.listener().emitter.Send(stt.Transcript{Participant: participant, Mode: stt.ModeFinal, Utterance: utterance, Text: text,
		Language: "en", Confidence: 1})
	s.eventually(func() bool { return countOf[Spoke](s.reported()) >= answered }, "the turn was never answered")
}

// otherTarget is the model a session moves onto in the move tests.
const otherTarget = "other/other-model"

// oldTargetUnreported is why a move test expects no failure: the one that came was the old target's.
const oldTargetUnreported = "a failure of a target the session no longer uses is not reported"

var cascadeOnStub = Settings{LLMTarget: "stub/stub-model", STTTarget: "stub/stub-model", TTSTarget: "stub/stub-model"}

// movesTheSTTToOther moves the session's transcriber onto otherTarget and keeps its other models.
func (s *AgentSuite) movesTheSTTToOther() {
	moved := cascadeOnStub
	moved.STTTarget = otherTarget
	s.Require().NoError(s.agent.SetSettings(s.ctx, moved))
}

// holdSettling holds each open of a transcriber, once it has returned, just before the agent
// records its failure or keeps the session, until release is called. reached waits until the
// first open gets there, and fails the test if none does.
func (s *AgentSuite) holdSettling() (reached func(), release func()) {
	arrived, gate := make(chan struct{}), make(chan struct{})
	arrive := sync.OnceFunc(func() { close(arrived) })
	s.agent.mu.Lock()
	s.agent.afterOpen = func() {
		arrive()
		<-gate
	}
	s.agent.mu.Unlock()
	reached = func() {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			s.FailNow("no open of a transcriber returned")
		}
	}
	return reached, sync.OnceFunc(func() { close(gate) })
}

// heardOn is the stt provider the participant's transcriber is open on, or "" when none is.
func (s *AgentSuite) heardOn(participantID string) string {
	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	if listener, ok := s.agent.listeners[participantID]; ok {
		return listener.Provider()
	}
	return ""
}

func (s *AgentSuite) TestMovingASessionOntoOtherModelsAnswersTheNextTurnOnThem() {
	w := s.joinSwappable()
	alice := stt.Participant{ID: "alice"}
	s.hears(w, alice, "hello", 1)
	first, firstVoice := w.model("stub"), w.voice("stub")
	spoken := len(firstVoice.spoken())

	s.Require().NoError(s.agent.SetSettings(s.ctx, Settings{
		LLMTarget: otherTarget, STTTarget: "stub/stub-model", TTSTarget: otherTarget, Voice: "ada",
	}))
	s.hears(w, alice, "and again", 2)

	s.Len(first.turns(), 1, "the old model must not answer once the session moved")
	s.Require().Len(w.model("other").turns(), 1)
	input := w.model("other").turns()[0].Input
	s.Equal("hello", input[0].Content, "the new model is handed the conversation so far")
	s.Equal("and again", input[len(input)-1].Content)
	s.NotEmpty(w.voice("other").spoken(), "the new voice speaks the reply")
	s.Len(firstVoice.spoken(), spoken, "the old voice says nothing more")
	changed, ok := firstOf[ModelsChanged](s.reported())
	s.Require().True(ok)
	s.False(changed.Native)
	s.Equal("ada", changed.Voice)
	s.Empty(changed.STS)
}

func (s *AgentSuite) TestAMoveThatCannotOpenEverythingLeavesTheSessionAsItWas() {
	w := s.joinSwappable()
	alice := stt.Participant{ID: "alice"}
	model := s.agent.LLM()
	// The transcriber fails after the model opened, since a target that does not exist is
	// refused before anything opens.
	w.deafen("other", errConnectFailed)

	err := s.agent.SetSettings(s.ctx, Settings{
		LLMTarget: otherTarget, STTTarget: otherTarget, TTSTarget: "stub/stub-model",
	})

	s.Require().ErrorContains(err, "the stt model of the session cannot start")
	s.Same(model, s.agent.LLM())
	s.hears(w, alice, "hello", 1)
	s.Len(w.model("stub").turns(), 1, "the session still answers on the model it had")
	s.Empty(w.model("other").turns())
	s.Zero(countOf[ModelsChanged](s.reported()))
}

func (s *AgentSuite) TestAMoveOntoAVoiceThatCannotOpenNamesTheVoice() {
	w := s.joinSwappable()
	w.mute("other", errConnectFailed)

	err := s.agent.SetSettings(s.ctx, Settings{
		LLMTarget: "stub/stub-model", STTTarget: "stub/stub-model", TTSTarget: otherTarget,
	})

	s.Require().ErrorContains(err, "the tts model of the session cannot start")
	s.Zero(countOf[ModelsChanged](s.reported()))
}

func (s *AgentSuite) TestAChangeFromSpeechToSpeechOntoAVoiceThatCannotOpenNamesTheVoice() {
	w := s.joinSwappable()
	native := cascadeOnStub
	native.STSTarget = "openai/gpt-realtime-2"
	s.Require().NoError(s.agent.SetSettings(s.ctx, native))
	w.mute("other", errConnectFailed)

	err := s.agent.SetSettings(s.ctx, Settings{
		LLMTarget: "stub/stub-model", STTTarget: "stub/stub-model", TTSTarget: otherTarget,
	})

	s.Require().ErrorContains(err, "the tts model of the session cannot start")
}

func (s *AgentSuite) TestAMoveOntoAModelThatAnswersNothingIsRefusedRatherThanGoingQuiet() {
	w := s.joinSwappable()
	alice := stt.Participant{ID: "alice"}
	w.refuse("other", errors.New("403 Forbidden"))

	err := s.agent.SetSettings(s.ctx, Settings{
		LLMTarget: otherTarget, STTTarget: "stub/stub-model", TTSTarget: "stub/stub-model",
	})

	s.Require().Error(err)
	s.Contains(err.Error(), "403 Forbidden", "the caller is told why the model would not do")
	s.hears(w, alice, "hello", 1)
	s.Len(w.model("stub").turns(), 1, "the session keeps answering on the model that works")
	s.Zero(countOf[ModelsChanged](s.reported()))
}

func (s *AgentSuite) TestAChangeFromSpeechToSpeechToAModelThatFailsTheTestRequestNamesTheModel() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))
		w.refuse("other", errors.New("403 Forbidden"))

		err := s.agent.SetSettings(s.ctx, Settings{
			LLMTarget: otherTarget, STTTarget: "stub/stub-model", TTSTarget: "stub/stub-model",
		})

		failed, ok := errors.AsType[*CannotAnswerError](err)
		s.Require().True(ok, "the restart path marks the failure of the model: %v", err)
		s.Equal(otherTarget, failed.Target)
	})
}

func (s *AgentSuite) TestASessionCanMoveOffAModelThatFailsEveryTurn() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		broken := w.model("stub")
		broken.mu.Lock()
		broken.refuses = errors.New("400 Bad Request: model version is deactivated")
		broken.mu.Unlock()

		s.speak(alice)
		s.eventually(func() bool {
			s.agent.mu.Lock()
			_, listening := s.agent.listeners[alice.ID]
			s.agent.mu.Unlock()
			return listening && len(w.listener().transcribed()) > 0
		}, "nobody listened")
		w.listener().emitter.Send(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: "hello", Language: "en", Confidence: 1})
		s.eventually(func() bool { return countOf[Error](s.reported()) > 0 }, "the failure was never reported")

		moving, cancel := context.WithTimeout(s.ctx, settleFor)
		defer cancel()
		s.Require().NoError(s.agent.SetSettings(moving, Settings{
			LLMTarget: otherTarget, STTTarget: "stub/stub-model", TTSTarget: "stub/stub-model",
		}), "a failed turn is over, so the move does not wait for the caller to talk over it")
		// The failed turn was spoken too, as the apology for it.
		s.hears(w, alice, "are you there", 2)
		s.Len(w.model("other").turns(), 1)
	})
}

func (s *AgentSuite) TestASessionMovesOntoASpeechToSpeechModelAndBackWithoutLeavingTheCall() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		s.hears(w, alice, "my name is Ada", 1)

		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))

		s.True(s.agent.Native())
		s.Nil(s.agent.LLM())
		speech := w.conversing()
		s.Require().NotNil(speech)
		s.Contains(speech.instructions, "Caller: my name is Ada", "the model taking over is told the conversation so far")
		s.Contains(speech.instructions, "You: Hello there.")
		s.speak(alice)
		s.eventually(func() bool { heard, _ := speech.hearing(); return heard > 0 }, "the caller's audio never reached the new model")

		s.Require().NoError(s.agent.SetSettings(s.ctx, cascadeOnStub))

		s.False(s.agent.Native())
		_, closed := speech.hearing()
		s.True(closed, "the speech-to-speech model is closed once the session moved off it")
		s.hears(w, alice, "are you still there", 2)
		requests := w.model("stub").turns()
		s.Require().Len(requests, 1)
		s.Equal("my name is Ada", harness.WithoutNotes(requests[0].Input)[0].Content, "the cascade picks the conversation back up")
		s.Equal(2, countOf[ModelsChanged](s.reported()))
		s.edge.mu.Lock()
		defer s.edge.mu.Unlock()
		s.False(s.edge.left, "the call is never left")
	})
}

// A cascade that comes back from a speech-to-speech model opens a new transcriber, which numbers
// the caller's utterances from one again. Its first utterance has the number of the one the agent
// answered before the switch, but it is a new turn. Before AI-4160 it was dropped as a
// restatement of that one, so the caller's first turn after the switch went unanswered.
func (s *AgentSuite) TestAfterASwitchBackFromASpeechToSpeechModelTheNewTranscribersFirstUtteranceIsAnswered() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		s.hearsIn(w, alice, 1, "My name is Dana. What is the capital of Spain?", 1)
		before := w.listener()

		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))
		s.Require().NoError(s.agent.SetSettings(s.ctx, cascadeOnStub))

		s.hearsIn(w, alice, 1, "What name did I tell you at the start?", 2)
		s.NotSame(before, w.listener(), "a new transcriber heard the turn after the switch back")
		requests := w.model("stub").turns()
		s.Require().Len(requests, 1)
		s.Equal("What name did I tell you at the start?", requests[0].Input[len(requests[0].Input)-1].Content)
	})
}

// Words being ruled on when the session moves to a speech-to-speech model lose their ruling with
// the cascade. A cascade that comes back later does not answer them in front of the caller's next
// turn: the speech-to-speech model may have dealt with them since.
func (s *AgentSuite) TestWordsBeingRuledOnWhenASpeechToSpeechModelTookOverAreNotAnsweredAfterTheSwitchBack() {
	s.onFakeClock(func() { s.switchesOverARuling(1, "Book a table.", "What name did I tell you?") })
}

func (s *AgentSuite) TestWordsBeingRuledOnWhenASpeechToSpeechModelTookOverAreNotAnsweredUnderAnotherNumber() {
	s.onFakeClock(func() { s.switchesOverARuling(3, "Can you cancel my order", "Is it raining in Porto?") })
}

// switchesOverARuling moves the session to a speech-to-speech model while the flow controller is
// ruling on said, in utterance, and back half a minute later, and has the new transcriber hear
// next as utterance 1. The reply model is asked about next alone.
func (s *AgentSuite) switchesOverARuling(utterance int64, said, next string) {
	w := s.joinSwappable()
	alice := stt.Participant{ID: "alice"}
	flow := w.flows[0]
	flow.mu.Lock()
	flow.holdCreate = make(chan struct{})
	flow.mu.Unlock()
	s.hearsIn(w, alice, utterance, said, 0)
	s.eventually(func() bool { return len(flow.requests()) == 1 }, "the turn was never put to the flow controller")

	s.switchesToNativeAndBack()

	s.hearsIn(w, alice, 1, next, 1)
	s.Equal([]string{next}, s.prompts())
}

// prompts are the words each reply the agent began was asked about.
func (s *AgentSuite) prompts() []string {
	var prompts []string
	for _, event := range s.reported() {
		if responding, ok := event.(Responding); ok {
			prompts = append(prompts, responding.Prompt)
		}
	}
	return prompts
}

// switchesToNativeAndBack moves the session to a speech-to-speech model, and back half a
// minute later.
func (s *AgentSuite) switchesToNativeAndBack() {
	native := cascadeOnStub
	native.STSTarget = "openai/gpt-realtime-2"
	s.Require().NoError(s.agent.SetSettings(s.ctx, native))
	time.Sleep(30 * time.Second)
	s.Require().NoError(s.agent.SetSettings(s.ctx, cascadeOnStub))
}

// A transcriber that refuses the session mid-call hands it to the next one, which numbers the
// caller's utterances from one again too, so its first is answered as well.
func (s *AgentSuite) TestAfterATranscriberFailoverTheNextTranscribersFirstUtteranceIsAnswered() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		either := cascadeOnStub
		either.STTTarget = "either"
		s.Require().NoError(s.agent.SetSettings(s.ctx, either))
		alice := stt.Participant{ID: "alice"}
		s.hearsIn(w, alice, 1, "My name is Dana. What is the capital of Spain?", 1)
		before := w.listener()

		before.emitter.Send(stt.Error{Err: errors.New("401 Unauthorized"), Fatal: true})
		s.eventually(func() bool { return w.listener() != before }, "no other transcriber took the session over")
		w.listener().emitter.Send(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1,
			Text: "What name did I tell you at the start?", Language: "en", Confidence: 1})

		s.eventually(func() bool { return countOf[Spoke](s.reported()) >= 2 }, "the turn after the failover was never answered")
		requests := w.model("stub").turns()
		s.Require().Len(requests, 2)
		s.Equal("What name did I tell you at the start?", requests[1].Input[len(requests[1].Input)-1].Content)
	})
}

// turnFrames counts what the agent reported of a turn: that it began answering it, that it
// answered it, and that it cut it off.
func (s *AgentSuite) turnFrames(turnID string) (responding, responded, interrupted int) {
	for _, event := range s.reported() {
		switch typed := event.(type) {
		case Responding:
			if typed.TurnID == turnID {
				responding++
			}
		case Responded:
			if typed.TurnID == turnID {
				responded++
			}
		case Interrupted:
			if typed.TurnID == turnID {
				interrupted++
			}
		}
	}
	return responding, responded, interrupted
}

// A question typed while the tools change was told it was being answered, then dropped: the
// person was left at "responding" with no reply and no end.
func (s *AgentSuite) TestAQuestionTypedWhileTheToolsChangeIsAnsweredOnceTheyHave() {
	s.onFakeClock(func() {
		s.joinText()
		var turnID string
		s.Require().NoError(s.agent.SetTools(s.ctx, harness.Tools{}, func() {
			id, err := s.agent.RespondTo(s.ctx, "where is my order", nil, options.LLM{})
			s.Require().NoError(err)
			turnID = id
			s.never(func() bool { return len(s.model.turns()) > 0 },
				"the question was put to the model while its tools were still changing")
		}))

		s.eventually(func() bool { _, responded, _ := s.turnFrames(turnID); return responded > 0 },
			"the question typed while the tools changed was never answered")
		responding, responded, interrupted := s.turnFrames(turnID)
		s.Equal(1, responding)
		s.Equal(1, responded)
		s.Zero(interrupted)
		s.Require().Len(s.model.turns(), 1)
		input := harness.WithoutNotes(s.model.turns()[0].Input)
		s.Equal("where is my order", input[len(input)-1].Content)
	})
}

func (s *AgentSuite) TestAQuestionTakenBackWhileTheToolsChangeIsNotAnsweredOnceTheyHave() {
	s.onFakeClock(func() {
		s.joinText()
		var turnID string
		s.Require().NoError(s.agent.SetTools(s.ctx, harness.Tools{}, func() {
			id, err := s.agent.RespondTo(s.ctx, "where is my order", nil, options.LLM{})
			s.Require().NoError(err)
			turnID = id
			s.agent.Interrupt()
		}))

		s.never(func() bool { return len(s.model.turns()) > 0 }, "a question taken back was put to the model")
		responding, responded, interrupted := s.turnFrames(turnID)
		s.Equal(1, responding)
		s.Zero(responded)
		s.Equal(1, interrupted, "the question is cut off once, when it was taken back")
	})
}

// Off the fake clock: Close waits on the swap's lock, and a goroutine waiting on a mutex does
// not let the fake clock move.
func (s *AgentSuite) TestAQuestionTypedWhileTheToolsChangeIsCutOffWhenTheAgentLeavesMeanwhile() {
	s.joinText()
	var turnID string
	closing := make(chan error, 1)
	s.Require().NoError(s.agent.SetTools(s.ctx, harness.Tools{}, func() {
		id, err := s.agent.RespondTo(s.ctx, "where is my order", nil, options.LLM{})
		s.Require().NoError(err)
		turnID = id
		go func() { closing <- s.agent.Close() }()
		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			return s.agent.closed
		}, "the agent never began to leave")
	}))
	s.Require().NoError(<-closing)

	s.eventually(func() bool { return s.cutOff(turnID) }, "a question the agent left without answering was never ended")
	responding, responded, interrupted := s.turnFrames(turnID)
	s.Equal(1, responding)
	s.Zero(responded)
	s.Equal(1, interrupted)
	s.Zero(countOf[Error](s.reported()), "a session fails every turn still open on an error, and nothing failed")
	s.agent.mu.Lock()
	phase := s.agent.turnPhaseLocked()
	s.agent.mu.Unlock()
	s.Equal(turnIdle, phase, "the turn that was never answered is not left generating")
}

func (s *AgentSuite) TestAMoveOffATranscriberThatFailsToStartHearsTheCallerOnTheNextFrame() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		w.deafen("stub", errConnectFailed)
		s.speak(alice)
		synctest.Wait()
		s.Require().Len(s.hearingFailures(), 1)
		s.movesTheSTTToOther()

		s.speak(alice)
		synctest.Wait()

		s.True(s.listening(alice.ID), "the new target is tried on the next frame, not a second later")
		s.NotEmpty(w.listener().transcribed())
	})
}

func (s *AgentSuite) TestAMoveOffATranscriberStillFailingToStartHearsTheCallerOnTheNextFrame() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		w.deafen("stub", errConnectFailed)
		release := w.holdStart("stub")
		defer release()
		s.speak(alice)
		synctest.Wait()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		synctest.Wait()

		s.True(s.listening(alice.ID), "the old target's late failure must not hold the new target back")
		s.Empty(s.hearingFailures(), oldTargetUnreported)
	})
}

func (s *AgentSuite) TestAMoveJustBeforeAFailedOpenIsRecordedHearsTheCallerOnTheNextFrame() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		w.deafen("stub", errConnectFailed)
		reached, release := s.holdSettling()
		defer release()
		s.speak(alice)
		reached()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		synctest.Wait()

		s.Equal("other", s.heardOn(alice.ID), "the old target's late failure must not hold the new target back")
		s.Empty(s.hearingFailures(), oldTargetUnreported)
	})
}

func (s *AgentSuite) TestAMoveWhileAnOpenIsInFlightHearsTheCallerOnTheNewTarget() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		release := w.holdStart("stub")
		defer release()
		s.speak(alice)
		synctest.Wait()
		old := w.listener()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		synctest.Wait()

		s.Equal("other", s.heardOn(alice.ID), "the caller is heard on the target the session moved onto")
		s.EqualValues(1, old.closes.Load(), "the transcriber opened on the old target is closed")
	})
}

func (s *AgentSuite) TestAMoveJustBeforeAnOpenedTranscriberIsKeptHearsTheCallerOnTheNewTarget() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		reached, release := s.holdSettling()
		defer release()
		s.speak(alice)
		reached()
		old := w.listener()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		synctest.Wait()

		s.Equal("other", s.heardOn(alice.ID), "the caller is heard on the target the session moved onto")
		s.EqualValues(1, old.closes.Load(), "the transcriber opened on the old target is closed")
	})
}

func (s *AgentSuite) TestTheFloorHearsTheFrameWhoseTranscriberAMoveOvertook() {
	s.onFakeClock(func() {
		s.floor, s.floorMode = audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act
		s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		reached, release := s.holdSettling()
		defer release()
		s.speak(alice)
		reached()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.EqualValues(1, streamOf(s.agent.audioFloor, alice.ID).Frames(), "the floor still times the caller's pauses")
	})
}

func (s *AgentSuite) TestAMoveWhileTwoCallersOpensFailHearsBothOnTheNewTarget() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice, bob := stt.Participant{ID: "alice"}, stt.Participant{ID: "bob"}
		w.deafen("stub", errConnectFailed)
		reached, release := s.holdSettling()
		defer release()
		s.speak(alice)
		s.speak(bob)
		reached()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		s.speak(bob)
		synctest.Wait()

		s.Equal("other", s.heardOn(alice.ID))
		s.Equal("other", s.heardOn(bob.ID))
		s.Empty(s.hearingFailures(), oldTargetUnreported)
	})
}

func (s *AgentSuite) TestAMoveWhileAnOpenIsRefusedMoneyHearsTheCallerOnTheNewTarget() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		w.deafen("stub", policy.ErrNoCredits)
		release := w.holdStart("stub")
		defer release()
		s.speak(alice)
		synctest.Wait()
		s.movesTheSTTToOther()
		release()
		synctest.Wait()

		s.speak(alice)
		synctest.Wait()

		s.Equal("other", s.heardOn(alice.ID), "the old target's refusal does not hold the new target back")
		s.Empty(s.hearingFailures(), "a refusal of a target the session no longer uses is not reported")
		s.False(s.callEnded())
	})
}

func (s *AgentSuite) TestATranscriberThatFailsToStartAfterAMoveIsReportedOnce() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		s.movesTheSTTToOther()
		w.deafen("other", errConnectFailed)

		s.speak(alice)
		synctest.Wait()
		s.speak(alice)
		synctest.Wait()

		failures := s.hearingFailures()
		s.Require().Len(failures, 1, "the new target's own failure is reported once")
		s.ErrorContains(failures[0], otherTarget)
	})
}

func (s *AgentSuite) TestAMoveOffAFailingTranscriberHearsEveryCallerOnTheirNextFrame() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice, bob := stt.Participant{ID: "alice"}, stt.Participant{ID: "bob"}
		w.deafen("stub", errConnectFailed)
		s.speak(alice)
		s.speak(bob)
		synctest.Wait()
		s.movesTheSTTToOther()

		s.speak(alice)
		s.speak(bob)
		synctest.Wait()

		s.True(s.listening(alice.ID))
		s.True(s.listening(bob.ID))
	})
}

func (s *AgentSuite) TestAMoveOfTheModelAloneKeepsAFailingTranscriberHeldBack() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		w.deafen("stub", errConnectFailed)
		s.speak(alice)
		synctest.Wait()
		asked := w.opened()
		moved := cascadeOnStub
		moved.LLMTarget = otherTarget
		s.Require().NoError(s.agent.SetSettings(s.ctx, moved))

		s.speak(alice)
		synctest.Wait()

		s.Equal(asked, w.opened(), "the same target is not asked for again within listenRetry")
		s.Len(s.hearingFailures(), 1)
	})
}
