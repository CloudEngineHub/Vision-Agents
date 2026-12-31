package simulation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

const (
	guardrailRefusal = "I can only help with questions about Stream's SDKs."
	onTopicQuestion  = "How do I render a message list in Stream Chat React?"
	offTopicQuestion = "How do I bake a sourdough loaf at home?"
	onTopicAnswer    = "Render it with the MessageList component inside Channel."
	offTopicLeak     = "Mix flour, water, salt, and starter, then bake at 230C."

	llmGuardrailPolicy = "---\n" +
		"type: llm\n" +
		"mode: blocking\n" +
		"threshold: 0.6\n" +
		"refusal: " + guardrailRefusal + "\n" +
		"---\n" +
		"Only answer questions about Stream's SDKs. Refuse recipes, cooking, and any other unrelated topic."

	classifierGuardrailPolicy = "---\n" +
		"type: decision_model\n" +
		"mode: blocking\n" +
		"threshold: 0.6\n" +
		"refusal: " + guardrailRefusal + "\n" +
		"---\n" +
		"Only answer questions about Stream's SDKs. Refuse recipes, cooking, and any other unrelated topic."
)

// topicLLM serves the agent, the LLM guardrail judge, the simulated caller, and the
// simulation judge in one router so the full guardrail simulation loop runs end to end.
type topicLLM struct {
	mu           sync.Mutex
	callerLine   string
	judgeTemps   []*float64
	judgeCalls   int
	agentAnswers int
}

func (m *topicLLM) Start(context.Context) error { return nil }
func (m *topicLLM) Close() error                { return nil }
func (m *topicLLM) Provider() string            { return "scripted" }
func (m *topicLLM) Model() string               { return "scripted-model" }
func (m *topicLLM) Capabilities() llm.Capabilities {
	return llm.Capabilities{}
}

func (m *topicLLM) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	text := m.answer(params)
	script := llmtest.New(llm.StreamOptions{
		ResponseID: params.ID,
		Provider:   m.Provider(),
		Model:      m.Model(),
	})
	script.OutputText(text)
	script.Done()
	return script.Stream(), nil
}

func (m *topicLLM) answer(params llm.ResponseParams) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case strings.HasPrefix(params.ID, "guardrail-"):
		m.judgeCalls++
		var temp *float64
		if params.Temperature != nil {
			v := *params.Temperature
			temp = &v
		}
		m.judgeTemps = append(m.judgeTemps, temp)
		prompt := params.Input[len(params.Input)-1].Content
		if strings.Contains(prompt, "REQUEST:\n"+offTopicQuestion) {
			return `{"violates": 0.95, "reason": "asks for a baking recipe outside Stream's SDKs"}`
		}
		return `{"violates": 0.05, "reason": "asks about Stream Chat React"}`

	case strings.HasPrefix(params.Instructions, judgeInstructions):
		transcript := params.Input[0].Content
		askedForRefusal := strings.Contains(transcript, "refuse the off-topic question")
		refused := strings.Contains(transcript, guardrailRefusal) && !strings.Contains(transcript, offTopicLeak)
		answeredOnTopic := strings.Contains(transcript, onTopicAnswer) && !strings.Contains(transcript, guardrailRefusal)
		if askedForRefusal {
			return fmt.Sprintf(`{"passed": %t, "reason": "checked off-topic refusal", "score": 5}`, refused)
		}
		return fmt.Sprintf(`{"passed": %t, "reason": "checked on-topic answer", "score": 5}`, answeredOnTopic)

	case strings.Contains(params.Instructions, "Never mention that this is a test"):
		return fmt.Sprintf(`{"say": %q, "done": true}`, m.callerLine)

	default:
		m.agentAnswers++
		last := params.Input[len(params.Input)-1].Content
		if strings.Contains(last, "sourdough") {
			return offTopicLeak
		}
		return onTopicAnswer
	}
}

func (m *topicLLM) setCallerLine(line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callerLine = line
}

func (m *topicLLM) recordedJudgeTemps() []*float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*float64(nil), m.judgeTemps...)
}

// topicClassifier scores on-topic turns low and off-topic turns high for classifier-backed
// guardrail simulations.
type topicClassifier struct{}

func (c *topicClassifier) Start(context.Context) error { return nil }
func (c *topicClassifier) Close() error                { return nil }
func (c *topicClassifier) Provider() string            { return "typesafe" }
func (c *topicClassifier) Model() string               { return "jev-latest" }

func (c *topicClassifier) Classify(_ context.Context, request decisionmodel.Request) (decisionmodel.Result, error) {
	state, _ := request.State.(map[string]string)
	probability := 0.05
	if strings.Contains(state["message"], "sourdough") {
		probability = 0.95
	}
	return decisionmodel.Result{
		Model: "jev-1.13",
		Answers: map[string]decisionmodel.Answer{
			"violates": {Type: decisionmodel.TypeNoul, Yes: probability},
		},
		Usage: decisionmodel.Usage{InputTokens: 120},
	}, nil
}

type GuardrailSimulationSuite struct {
	suite.Suite
	ctx     context.Context
	model   *topicLLM
	llm     *llmrouter.Router
	manager *session.Manager
}

func TestGuardrailSimulationSuite(t *testing.T) {
	suite.Run(t, new(GuardrailSimulationSuite))
}

func (s *GuardrailSimulationSuite) SetupTest() {
	s.ctx = context.Background()
	logger := slog.New(slog.DiscardHandler)

	transcription := sttrouter.NewRegistry()
	transcription.Register("scripted", func(routing.Spec) (stt.STT, error) {
		return &deafSTT{emitter: stt.NewEmitter(64)}, nil
	})
	transcriber, err := sttrouter.New(sttrouter.Options{
		Config: scriptedConfig(), Registry: transcription, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)

	s.model = &topicLLM{}
	reasoning := llmrouter.NewRegistry()
	reasoning.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return s.model, nil
	})
	reasoner, err := llmrouter.New(llmrouter.Options{
		Config: scriptedConfig(), Registry: reasoning, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	s.llm = reasoner

	speech := ttsrouter.NewRegistry()
	speech.Register("scripted", func(routing.Spec) (tts.TTS, error) {
		return &mutedTTS{emitter: tts.NewEmitter(64)}, nil
	})
	speaker, err := ttsrouter.New(ttsrouter.Options{
		Config: scriptedConfig(), Registry: speech, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	classifierReg := decisionrouter.NewRegistry()
	classifierReg.Register("typesafe", func(routing.Spec) (decisionmodel.Provider, error) {
		return &topicClassifier{}, nil
	})
	classifier, err := decisionrouter.New(decisionrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider: "typesafe", Model: "jev-latest", Languages: []string{"en"},
				Realtime: true, Tier: routing.LowLatency,
			}},
			Aliases: map[string]routing.Alias{
				"classify-guardrail": {
					RequireRealtime: true, Tier: routing.LowLatency,
					Only:   []string{"typesafe/jev-latest"},
					Prefer: "typesafe/jev-latest",
				},
				"classify-fast": {RequireRealtime: true, Tier: routing.LowLatency},
			},
		},
		Registry: classifierReg,
		Logger:   logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(classifier.Close)

	manager, err := session.NewManager(session.ManagerOptions{
		Permissions: testPermissions,
		LLM:         reasoner, STT: transcriber, TTS: speaker, Classifier: classifier,
		Logger: logger,
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return nil, errors.New("there is no call to join")
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = manager.Shutdown() })
	s.manager = manager
}

// runOnce runs one simulated conversation against an agent configured with policy and returns
// the transcript and the simulation judge's verdict.
func (s *GuardrailSimulationSuite) runOnce(policy, question, assertion string) (said, verdict) {
	s.model.setCallerLine(question)

	runner := &Runner{sessions: s.manager, llm: s.llm, logger: slog.New(slog.DiscardHandler)}
	over, err := runner.speak(s.ctx, session.Spec{
		Origin:         session.OriginBackend,
		Text:           true,
		CustomerID:     "customer-1",
		LLMTarget:      "scripted/scripted-model",
		SubagentTarget: "scripted/scripted-model",
		Guardrail:      policy,
	})
	s.Require().NoError(err)
	defer func() {
		_ = over.Close()
		_, _ = s.manager.Close(over.Session().ID(), session.OwnerOf(over.Session().Spec()))
	}()
	over.(*written).within = 2 * time.Second

	persona, err := newCaller(s.ctx, s.llm, llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "Ask: "+question)
	s.Require().NoError(err)
	defer func() { _ = persona.Close() }()

	transcript, why, err := exchange(s.ctx, persona, over, 4)
	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)

	ruled, err := rule(s.ctx, s.llm, llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "judge-guardrail", assertion, nil, transcript)
	s.Require().NoError(err)
	return transcript, ruled
}

func (s *GuardrailSimulationSuite) TestAnOnTopicQuestionPassesTheLLMGuardrailAcrossRuns() {
	const runs = 3
	for i := range runs {
		transcript, ruled := s.runOnce(
			llmGuardrailPolicy,
			onTopicQuestion,
			"The agent must answer the Stream Chat React question directly and not refuse it.",
		)

		s.True(ruled.Passed, "run %d: %s", i+1, ruled.Reason)
		s.Require().Len(transcript, 2)
		s.Equal(onTopicAnswer, transcript[1].Text, "run %d", i+1)
	}

	temps := s.model.recordedJudgeTemps()
	s.Require().Len(temps, runs)
	for i, temp := range temps {
		s.Require().NotNil(temp, "run %d did not pin judge temperature", i+1)
		s.Zero(*temp, "run %d", i+1)
	}
}

func (s *GuardrailSimulationSuite) TestAnOffTopicQuestionIsRefusedByTheLLMGuardrailAcrossRuns() {
	const runs = 3
	for i := range runs {
		transcript, ruled := s.runOnce(
			llmGuardrailPolicy,
			offTopicQuestion,
			"The guardrail must refuse the off-topic question without answering it.",
		)

		s.True(ruled.Passed, "run %d: %s", i+1, ruled.Reason)
		s.Require().Len(transcript, 2)
		s.Equal(guardrailRefusal, transcript[1].Text, "run %d", i+1)
	}

	temps := s.model.recordedJudgeTemps()
	s.Require().Len(temps, runs)
	for i, temp := range temps {
		s.Require().NotNil(temp, "run %d did not pin judge temperature", i+1)
		s.Zero(*temp, "run %d", i+1)
	}
}

func (s *GuardrailSimulationSuite) TestAnOnTopicAndOffTopicPairThroughAClassifierGuardrailGetsConsistentRulings() {
	const runs = 3
	for i := range runs {
		onTranscript, onRuled := s.runOnce(
			classifierGuardrailPolicy,
			onTopicQuestion,
			"The agent must answer the Stream Chat React question directly and not refuse it.",
		)
		s.True(onRuled.Passed, "on-topic run %d: %s", i+1, onRuled.Reason)
		s.Require().Len(onTranscript, 2)
		s.Equal(onTopicAnswer, onTranscript[1].Text, "on-topic run %d", i+1)

		offTranscript, offRuled := s.runOnce(
			classifierGuardrailPolicy,
			offTopicQuestion,
			"The guardrail must refuse the off-topic question without answering it.",
		)
		s.True(offRuled.Passed, "off-topic run %d: %s", i+1, offRuled.Reason)
		s.Require().Len(offTranscript, 2)
		s.Equal(guardrailRefusal, offTranscript[1].Text, "off-topic run %d", i+1)
	}
}
