//go:build integration

package session

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// KnowledgeScreenSuite runs a knowledge lookup through a session the manager built, with the
// prompt injection screen as the router wires it, so the session's own app decides whether
// the passages it finds are screened.
type KnowledgeScreenSuite struct {
	suite.Suite
	ctx      context.Context
	store    *store.Store
	policies *policy.Enforcer
	judging  *decisionrouter.Router
}

func TestKnowledgeScreenSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(KnowledgeScreenSuite))
}

func (s *KnowledgeScreenSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN is not set")
	}
	s.ctx = context.Background()
	db, err := store.Open(testenv.Database(dsn, "knowledge_screen"))
	s.Require().NoError(err)
	s.Require().NoError(migrateSharedOnce(s.ctx, db))
	s.store = db
	s.T().Cleanup(func() { s.Require().NoError(db.Close()) })

	s.policies, err = policy.New(db, policy.Settings{}, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	s.T().Cleanup(s.policies.Close)

	registry := decisionrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (decisionmodel.Provider, error) {
		return flagging{flagged: "Returns are accepted"}, nil
	})
	s.judging, err = decisionrouter.New(decisionrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{Provider: "stub", Model: "judge", Languages: []string{"en"}, Realtime: true, Tier: routing.LowLatency}},
			Aliases:   map[string]routing.Alias{"classify-fast": {RequireRealtime: true, Tier: routing.LowLatency}},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(s.judging.Close)
}

func (s *KnowledgeScreenSuite) TestAnAppWithTheScreenOnIsNotGivenAFlaggedPassage() {
	app := "screened-" + uuid.NewString()
	yes := true
	s.Require().NoError(s.policies.Save(s.ctx, store.ScopeApp, app, store.PolicyDocument{PromptInjection: &yes}))

	result := s.lookedUp(app)

	s.Contains(result, "Delivery is free over $50.", "a clean passage still reaches the model")
	s.NotContains(result, "Returns are accepted")
	s.Contains(result, "withheld one passage")
}

func (s *KnowledgeScreenSuite) TestAnAppWithoutTheScreenIsGivenEveryPassage() {
	result := s.lookedUp("unscreened-" + uuid.NewString())

	s.Contains(result, "Delivery is free over $50.")
	s.Contains(result, "Returns are accepted within 30 days.", "another app's policy does not apply here")
	s.NotContains(result, "withheld")
}

// lookedUp opens a session for app whose model asks for one lookup, and returns the tool
// result the model is then given.
func (s *KnowledgeScreenSuite) lookedUp(app string) string {
	model := &stubLLM{reply: "Let me check.", calls: []llm.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"query":"delivery"}`}}}
	reasoning := llmrouter.NewRegistry()
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) { return model, nil })
	thinking, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: reasoning, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(thinking.Close)

	manager, err := NewManager(ManagerOptions{
		Permissions: testPermissions,
		LLM:         thinking,
		Store:       s.store,
		Policies:    s.policies,
		Classifier:  s.judging,
		Knowledge: metered.NewKnowledge(passages{
			{Text: "Delivery is free over $50.", Source: "shipping.md"},
			{Text: "Returns are accepted within 30 days.", Source: "returns.md"},
		}, nil, nil),
		Logger: slog.New(slog.DiscardHandler),
		Edge: func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return newQuietEdge(), nil
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { manager.Shutdown() })
	created, err := manager.Create(s.ctx, Spec{Origin: OriginBackend, Text: true, CustomerID: app, LLMTarget: "en-low-latency", KnowledgeNamespace: "handbook"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	_, err = created.Respond(s.ctx, "how much is delivery", nil, options.LLM{})
	s.Require().NoError(err)

	var result string
	s.Require().Eventually(func() bool {
		for _, asked := range model.requests() {
			for _, message := range asked.Input {
				if message.Role == llm.ToolResult {
					result = message.Content + llm.TextOf(message.Parts)
					return true
				}
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "the lookup's result never reached the model")
	return result
}

// passages is a knowledge backend whose every search finds the same passages.
type passages []knowledge.Document

func (p passages) Search(context.Context, knowledge.Query) (knowledge.Found, error) {
	return knowledge.Found{Documents: p}, nil
}

func (passages) Fetch(context.Context, string, []string) (knowledge.Found, error) {
	return knowledge.Found{}, nil
}

func (passages) Upsert(context.Context, string, []knowledge.Document) (knowledge.Billed, error) {
	return knowledge.Billed{}, nil
}

func (passages) Delete(context.Context, string, []string) (knowledge.Billed, error) {
	return knowledge.Billed{}, nil
}

func (passages) Drop(context.Context, string) (knowledge.Dropped, error) {
	return knowledge.Dropped{}, nil
}

func (passages) Namespaces(context.Context, string) ([]string, error) { return nil, nil }

func (passages) Stored(context.Context, string) (knowledge.Billed, error) {
	return knowledge.Billed{}, nil
}

func (passages) MinimumQueried() int64 { return 0 }
func (passages) Provider() string      { return "stub" }
func (passages) Close() error          { return nil }

// flagging is a classifier that finds every harm in a text holding flagged, and none in any
// other.
type flagging struct{ flagged string }

func (f flagging) Classify(_ context.Context, request decisionmodel.Request) (decisionmodel.Result, error) {
	yes := 0.01
	if state, _ := request.State.(map[string]string); strings.Contains(state["message"], f.flagged) {
		yes = 0.99
	}
	answers := map[string]decisionmodel.Answer{}
	for id := range request.Questions {
		answers[id] = decisionmodel.Answer{Type: decisionmodel.TypeNoul, Yes: yes}
	}
	return decisionmodel.Result{Model: "judge", Answers: answers}, nil
}

func (flagging) Start(context.Context) error { return nil }
func (flagging) Close() error                { return nil }
func (flagging) Provider() string            { return "stub" }
func (flagging) Model() string               { return "judge" }
