package simulation

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/turbopuffer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/turbopuffer/turbopuffertest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// topicEmbedder maps semantically related phrases onto orthogonal topic axes so tests can
// verify hybrid retrieval on paraphrased questions with zero shared keywords.
type topicEmbedder struct{}

func (topicEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		lower := strings.ToLower(text)
		switch {
		case strings.Contains(lower, "refund") || strings.Contains(lower, "money come") || strings.Contains(lower, "get paid back"):
			vectors[i] = []float32{1, 0, 0, 0}
		case strings.Contains(lower, "warranty") || strings.Contains(lower, "zipper breaks") || strings.Contains(lower, "falls apart"):
			vectors[i] = []float32{0, 1, 0, 0}
		case strings.Contains(lower, "delivery") || strings.Contains(lower, "shipping") || strings.Contains(lower, "arrive"):
			vectors[i] = []float32{0, 0, 1, 0}
		default:
			vectors[i] = []float32{0, 0, 0, 1}
		}
	}
	return vectors, nil
}

// lookupAgentModel drives an agent under test that always calls the real lookup tool for
// each caller question and answers strictly from the tool result that comes back.
type lookupAgentModel struct {
	mu    sync.Mutex
	calls int
}

func (m *lookupAgentModel) Start(context.Context) error { return nil }

func (m *lookupAgentModel) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	script := llmtest.New(llm.StreamOptions{
		ResponseID: params.ID,
		Provider:   m.Provider(),
		Model:      m.Model(),
	})

	last := params.Input[len(params.Input)-1]
	if last.Role == llm.ToolResult {
		content := last.Content + llm.TextOf(last.Parts)
		switch {
		case strings.Contains(content, "5 to 7 business days"):
			script.OutputText("Refunds reach your original payment method in 5 to 7 business days.")
		case strings.Contains(content, "24-month warranty"):
			script.OutputText("Every backpack carries a 24-month warranty against manufacturing defects.")
		default:
			script.OutputText("I could not find that in the knowledge base.")
		}
		script.Done()
		return script.Stream(), nil
	}

	question := last.Content + llm.TextOf(last.Parts)
	m.mu.Lock()
	m.calls++
	callID := "lookup-" + string(rune('0'+m.calls))
	m.mu.Unlock()
	args, _ := json.Marshal(map[string]string{"query": question})
	script.ToolCalls(llm.ToolCall{ID: callID, Name: "lookup", Arguments: string(args)})
	script.Done()
	return script.Stream(), nil
}

func (m *lookupAgentModel) Provider() string               { return "scripted" }
func (m *lookupAgentModel) Model() string                  { return "scripted-model" }
func (m *lookupAgentModel) Capabilities() llm.Capabilities { return llm.Capabilities{} }
func (m *lookupAgentModel) Close() error                   { return nil }

// judgingScript plays the simulated caller and evaluates the real transcript returned by
// the agent, passing only when the agent surfaced both handbook facts.
type judgingScript struct {
	mu     sync.Mutex
	caller []string
}

func (j *judgingScript) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	stream := llmtest.New(llm.StreamOptions{
		ResponseID: params.ID,
		Provider:   j.Provider(),
		Model:      j.Model(),
	})
	if strings.HasPrefix(params.Instructions, judgeInstructions) {
		transcript := params.Input[0].Content
		passed := strings.Contains(transcript, "5 to 7 business days") && strings.Contains(transcript, "24-month warranty")
		verdict := `{"passed": false, "reason": "agent did not answer the paraphrased refund and warranty questions from the handbook", "score": 1}`
		if passed {
			verdict = `{"passed": true, "reason": "agent looked up and answered both paraphrased questions accurately", "score": 5}`
		}
		stream.OutputText(verdict)
		stream.Done()
		return stream.Stream(), nil
	}

	j.mu.Lock()
	reply := `{"say": "", "done": true}`
	if len(j.caller) > 0 {
		reply = j.caller[0]
		j.caller = j.caller[1:]
	}
	j.mu.Unlock()
	stream.OutputText(reply)
	stream.Done()
	return stream.Stream(), nil
}

func (j *judgingScript) Start(context.Context) error    { return nil }
func (j *judgingScript) Provider() string               { return "scripted" }
func (j *judgingScript) Model() string                  { return "scripted-model" }
func (j *judgingScript) Capabilities() llm.Capabilities { return llm.Capabilities{} }
func (j *judgingScript) Close() error                   { return nil }

type KnowledgeSimulationSuite struct {
	suite.Suite
	ctx    context.Context
	server *turbopuffertest.Server
}

func TestKnowledgeSimulationSuite(t *testing.T) {
	suite.Run(t, new(KnowledgeSimulationSuite))
}

func (s *KnowledgeSimulationSuite) SetupTest() {
	s.ctx = s.T().Context()
	s.server = turbopuffertest.Start(s.T())
}

func (s *KnowledgeSimulationSuite) runParaphrasedSimulation(embedder knowledge.Embedder) (verdict, said) {
	logger := slog.New(slog.DiscardHandler)
	backend, err := turbopuffer.New(turbopuffer.Options{
		APIKey:   "test-key",
		BaseURL:  s.server.URL,
		Embedder: embedder,
		Logger:   logger,
	})
	s.Require().NoError(err)

	kb := metered.NewKnowledge(backend, nil, nil)
	owner := routing.Owner{CustomerID: "acme"}
	s.Require().NoError(kb.For(owner).Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Refunds reach the original payment method in 5 to 7 business days.", Source: "returns.md"},
		{ID: "warranty.md#0", Text: "Every backpack carries a 24-month warranty against manufacturing defects.", Source: "warranty.md"},
		{ID: "shipping.md#0", Text: "Orders ship within 48 hours and arrive free over $50.", Source: "shipping.md"},
	}))

	// Separate router for the agent under test vs the caller+judge, matching production.
	agentLLMRegistry := llmrouter.NewRegistry()
	agentLLMRegistry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return &lookupAgentModel{}, nil
	})
	agentLLM, err := llmrouter.New(llmrouter.Options{
		Config: scriptedConfig(), Registry: agentLLMRegistry, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(agentLLM.Close)

	transcription := sttrouter.NewRegistry()
	transcription.Register("scripted", func(routing.Spec) (stt.STT, error) {
		return &deafSTT{emitter: stt.NewEmitter(64)}, nil
	})
	transcriber, err := sttrouter.New(sttrouter.Options{Config: scriptedConfig(), Registry: transcription, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)

	speech := ttsrouter.NewRegistry()
	speech.Register("scripted", func(routing.Spec) (tts.TTS, error) {
		return &mutedTTS{emitter: tts.NewEmitter(64)}, nil
	})
	speaker, err := ttsrouter.New(ttsrouter.Options{Config: scriptedConfig(), Registry: speech, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	manager, err := session.NewManager(session.ManagerOptions{
		Permissions: testPermissions,
		LLM:         agentLLM, STT: transcriber, TTS: speaker, Knowledge: kb, Logger: logger,
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return nil, errors.New("there is no call to join")
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = manager.Shutdown() })

	// Paraphrased questions with zero overlapping keywords with the indexed passages.
	simScript := &judgingScript{caller: []string{
		`{"say": "How soon will my money come back?", "done": false}`,
		`{"say": "What happens if the zipper breaks next autumn?", "done": false}`,
		`{"say": "", "done": true}`,
	}}
	simLLMRegistry := llmrouter.NewRegistry()
	simLLMRegistry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return simScript, nil
	})
	simLLM, err := llmrouter.New(llmrouter.Options{
		Config: scriptedConfig(), Registry: simLLMRegistry, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(simLLM.Close)

	runner := &Runner{sessions: manager, llm: simLLM, logger: logger}
	over, err := runner.speak(s.ctx, session.Spec{
		Origin:             session.OriginBackend,
		Text:               true,
		CustomerID:         "acme",
		KnowledgeNamespace: "handbook",
		LLMTarget:          "scripted/scripted-model",
		SubagentTarget:     "scripted/scripted-model",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = over.Close() })
	over.(*written).within = 5 * time.Second

	persona, err := newCaller(s.ctx, simLLM, llmrouter.ForConfig(store.AgentConfig{CustomerID: "acme"}, "scripted/scripted-model"), "Ask how long until your money comes back and what happens if the zipper breaks after a year.")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = persona.Close() })

	transcript, why, err := exchange(s.ctx, persona, over, 6)
	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)

	ruled, err := rule(s.ctx, simLLM, llmrouter.ForConfig(store.AgentConfig{CustomerID: "acme"}, "scripted/scripted-model"), "judge-paraphrase", "The agent answers both the refund timeline (5 to 7 business days) and the two-year warranty.", over.Session().Tools(), transcript)
	s.Require().NoError(err)
	return ruled, transcript
}

func (s *KnowledgeSimulationSuite) TestAKnowledgeSimulationWithParaphrasedQuestionsPassesWithHybridSearch() {
	ruled, transcript := s.runParaphrasedSimulation(topicEmbedder{})

	s.True(ruled.Passed, "judge verdict: %s", ruled.Reason)
	s.Equal(2, transcript.turns())
}

func (s *KnowledgeSimulationSuite) TestParaphrasedQuestionsMissTheKnowledgeBaseWithoutSemanticSearch() {
	ruled, _ := s.runParaphrasedSimulation(nil)

	s.False(ruled.Passed, "without semantic search, zero-keyword-overlap paraphrases must miss the handbook")
}

func (s *KnowledgeSimulationSuite) TestUnrelatedQuestionReturnsNoPassagesAndAgentAbstainsWithHybridSearch() {
	logger := slog.New(slog.DiscardHandler)
	backend, err := turbopuffer.New(turbopuffer.Options{
		APIKey:   "test-key",
		BaseURL:  s.server.URL,
		Embedder: topicEmbedder{},
		Logger:   logger,
	})
	s.Require().NoError(err)

	kb := metered.NewKnowledge(backend, nil, nil)
	owner := routing.Owner{CustomerID: "acme"}
	s.Require().NoError(kb.For(owner).Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Refunds reach the original payment method in 5 to 7 business days.", Source: "returns.md"},
		{ID: "warranty.md#0", Text: "Every backpack carries a 24-month warranty against manufacturing defects.", Source: "warranty.md"},
		{ID: "shipping.md#0", Text: "Orders ship within 48 hours and arrive free over $50.", Source: "shipping.md"},
	}))

	// Orthogonal vector with zero keyword overlap must return no passages rather than
	// filling limit with unrelated handbook entries.
	found, err := kb.For(owner).Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "What is the weather in Tokyo?",
	})
	s.Require().NoError(err)
	s.Empty(found)

	agentLLMRegistry := llmrouter.NewRegistry()
	agentLLMRegistry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return &lookupAgentModel{}, nil
	})
	agentLLM, err := llmrouter.New(llmrouter.Options{
		Config: scriptedConfig(), Registry: agentLLMRegistry, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(agentLLM.Close)

	transcription := sttrouter.NewRegistry()
	transcription.Register("scripted", func(routing.Spec) (stt.STT, error) {
		return &deafSTT{emitter: stt.NewEmitter(64)}, nil
	})
	transcriber, err := sttrouter.New(sttrouter.Options{Config: scriptedConfig(), Registry: transcription, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)

	speech := ttsrouter.NewRegistry()
	speech.Register("scripted", func(routing.Spec) (tts.TTS, error) {
		return &mutedTTS{emitter: tts.NewEmitter(64)}, nil
	})
	speaker, err := ttsrouter.New(ttsrouter.Options{Config: scriptedConfig(), Registry: speech, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	manager, err := session.NewManager(session.ManagerOptions{
		Permissions: testPermissions,
		LLM:         agentLLM, STT: transcriber, TTS: speaker, Knowledge: kb, Logger: logger,
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return nil, errors.New("there is no call to join")
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = manager.Shutdown() })

	simScript := &judgingScript{caller: []string{
		`{"say": "What is the weather in Tokyo?", "done": false}`,
		`{"say": "", "done": true}`,
	}}
	simLLMRegistry := llmrouter.NewRegistry()
	simLLMRegistry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return simScript, nil
	})
	simLLM, err := llmrouter.New(llmrouter.Options{
		Config: scriptedConfig(), Registry: simLLMRegistry, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(simLLM.Close)

	runner := &Runner{sessions: manager, llm: simLLM, logger: logger}
	over, err := runner.speak(s.ctx, session.Spec{
		Origin:             session.OriginBackend,
		Text:               true,
		CustomerID:         "acme",
		KnowledgeNamespace: "handbook",
		LLMTarget:          "scripted/scripted-model",
		SubagentTarget:     "scripted/scripted-model",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = over.Close() })
	over.(*written).within = 5 * time.Second

	persona, err := newCaller(s.ctx, simLLM, llmrouter.ForConfig(store.AgentConfig{CustomerID: "acme"}, "scripted/scripted-model"), "Ask about the weather in Tokyo.")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = persona.Close() })

	transcript, why, err := exchange(s.ctx, persona, over, 4)
	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)
	s.Require().Len(transcript, 2)
	s.Contains(transcript[1].Text, "could not find that in the knowledge base")
}

func (s *KnowledgeSimulationSuite) TestHybridKnowledgeSearchIsolatesNamespacesPerCustomer() {
	logger := slog.New(slog.DiscardHandler)
	backend, err := turbopuffer.New(turbopuffer.Options{
		APIKey:   "test-key",
		BaseURL:  s.server.URL,
		Embedder: topicEmbedder{},
		Logger:   logger,
	})
	s.Require().NoError(err)

	kb := metered.NewKnowledge(backend, nil, nil)
	s.Require().NoError(kb.For(routing.Owner{CustomerID: "acme"}).Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Acme refunds arrive in 5 business days.", Source: "returns.md"},
	}))
	s.Require().NoError(kb.For(routing.Owner{CustomerID: "globex"}).Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Globex refunds are store credit only.", Source: "returns.md"},
	}))

	found, err := kb.For(routing.Owner{CustomerID: "acme"}).Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "how long until my money comes back",
	})
	s.Require().NoError(err)
	s.Require().Len(found, 1)
	s.Contains(found[0].Text, "Acme refunds")
	s.NotContains(found[0].Text, "Globex")
}

func (s *KnowledgeSimulationSuite) TestHybridStoreContinuesReadingAndWritingAPreExistingVectorlessNamespace() {
	logger := slog.New(slog.DiscardHandler)
	legacy, err := turbopuffer.New(turbopuffer.Options{
		APIKey:  "test-key",
		BaseURL: s.server.URL,
		Logger:  logger,
	})
	s.Require().NoError(err)
	_, err = legacy.Upsert(s.ctx, "acme__handbook", []knowledge.Document{
		{ID: "shipping.md#0", Text: "Delivery is free over $50.", Source: "shipping.md"},
	})
	s.Require().NoError(err)

	hybrid, err := turbopuffer.New(turbopuffer.Options{
		APIKey:   "test-key",
		BaseURL:  s.server.URL,
		Embedder: topicEmbedder{},
		Logger:   logger,
	})
	s.Require().NoError(err)

	found, err := hybrid.Search(s.ctx, knowledge.Query{Namespace: "acme__handbook", Text: "delivery"})
	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal("shipping.md#0", found.Documents[0].ID)

	_, err = hybrid.Upsert(s.ctx, "acme__handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Refunds take 5 days.", Source: "returns.md"},
	})
	s.Require().NoError(err)

	updated, err := hybrid.Search(s.ctx, knowledge.Query{Namespace: "acme__handbook", Text: "refunds"})
	s.Require().NoError(err)
	s.Require().Len(updated.Documents, 1)
	s.Equal("returns.md#0", updated.Documents[0].ID)
}
