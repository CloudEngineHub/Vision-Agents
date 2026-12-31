package simulation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// script is what the models in a test are going to say. The caller, the judge and the
// rewriter all reach the same router and are told apart by what they were told to be, which
// is also how a test says which of them it is answering for.
type script struct {
	mu sync.Mutex
	// caller is answered in order, one per turn.
	caller   []string
	judge    string
	rewrites string
	asked    []llm.ResponseParams
}

func (s *script) next(params llm.ResponseParams) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, params)

	switch {
	case strings.HasPrefix(params.Instructions, judgeInstructions):
		return s.judge
	case strings.HasPrefix(params.Instructions, expandInstructions):
		return s.rewrites
	case len(s.caller) > 0:
		said := s.caller[0]
		s.caller = s.caller[1:]
		return said
	default:
		return `{"say": "", "done": true}`
	}
}

func (s *script) requests() []llm.ResponseParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]llm.ResponseParams(nil), s.asked...)
}

// scriptedModel is one model reading from the script. Each is its own because a router
// hands out a session per Start.
type scriptedModel struct{ script *script }

func (m *scriptedModel) Start(context.Context) error { return nil }

func (m *scriptedModel) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	script := llmtest.New(llm.StreamOptions{
		ResponseID: params.ID,
		Provider:   m.Provider(),
		Model:      m.Model(),
	})
	script.OutputText(m.script.next(params))
	script.Done()
	return script.Stream(), nil
}

func (m *scriptedModel) Provider() string               { return "scripted" }
func (m *scriptedModel) Model() string                  { return "scripted-model" }
func (m *scriptedModel) Capabilities() llm.Capabilities { return llm.Capabilities{} }
func (m *scriptedModel) Close() error                   { return nil }

// scriptedTransport is an agent that has already decided what it is going to say, which is
// what testing the loop above it needs rather than an agent.
type scriptedTransport struct {
	replies  []string
	greeting string
	fail     error

	mu    sync.Mutex
	heard []string
}

func (t *scriptedTransport) Session() *session.Session { return nil }

func (t *scriptedTransport) Opening() string { return t.greeting }

func (t *scriptedTransport) Say(_ context.Context, text string) (store.SimulationLine, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.heard = append(t.heard, text)

	if len(t.replies) == 0 {
		if t.fail != nil {
			return store.SimulationLine{}, t.fail
		}
		return store.SimulationLine{Text: "I see."}, nil
	}
	reply := t.replies[0]
	t.replies = t.replies[1:]
	return store.SimulationLine{Text: reply}, nil
}

func (t *scriptedTransport) Close() error { return nil }

func (t *scriptedTransport) said() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.heard...)
}

type SimulationSuite struct {
	suite.Suite
	ctx    context.Context
	script *script
	router *llmrouter.Router
}

func TestSimulationSuite(t *testing.T) {
	suite.Run(t, new(SimulationSuite))
}

func (s *SimulationSuite) SetupTest() {
	s.ctx = context.Background()
	s.script = &script{}

	registry := llmrouter.NewRegistry()
	registry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedModel{script: s.script}, nil
	})
	router, err := llmrouter.New(llmrouter.Options{
		Config:   scriptedConfig(),
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	s.router = router
}

// judged is what the judge was last handed to rule on.
func (s *SimulationSuite) judged() string {
	asked := s.script.requests()
	s.Require().NotEmpty(asked)
	return asked[len(asked)-1].Input[0].Content
}

// caller opens a persona over the scripted router.
func (s *SimulationSuite) caller(brief string) *caller {
	persona, err := newCaller(s.ctx, s.router,
		llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), brief)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = persona.Close() })
	return persona
}

func (s *SimulationSuite) TestTheConversationEndsWhenTheCallerHasAskedEverythingItCameToAsk() {
	s.script.caller = []string{
		`{"say": "I would like a pasta bolognese.", "done": false}`,
		`{"say": "Actually make it a pepperoni pizza.", "done": false}`,
		`{"say": "", "done": true}`,
	}
	over := &scriptedTransport{replies: []string{"One bolognese.", "Changed to pepperoni."}}

	so, why, err := exchange(s.ctx, s.caller("order some food"), over, 12)

	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)
	s.Equal(2, so.turns())
	s.Len(so, 4)
	s.Equal("I would like a pasta bolognese.", so[0].Text)
	s.True(so[0].Caller)
	s.Equal("One bolognese.", so[1].Text)
	s.False(so[1].Caller)
	s.Equal([]string{"I would like a pasta bolognese.", "Actually make it a pepperoni pizza."}, over.said())
}

func (s *SimulationSuite) TestAConversationStopsAtTheTurnLimitWhenTheCallerNeverFinishes() {
	s.script.caller = []string{
		`{"say": "One.", "done": false}`,
		`{"say": "Two.", "done": false}`,
		`{"say": "Three.", "done": false}`,
		`{"say": "Four.", "done": false}`,
	}
	over := &scriptedTransport{}

	so, why, err := exchange(s.ctx, s.caller("keep talking"), over, 3)

	s.Require().NoError(err)
	s.Equal(store.EndedTurns, why)
	s.Equal(3, so.turns())
}

func (s *SimulationSuite) TestAConversationThatFailedPartWayThroughKeepsWhatWasSaidBeforeIt() {
	s.script.caller = []string{
		`{"say": "Is anyone there?", "done": false}`,
		`{"say": "Hello?", "done": false}`,
	}
	over := &scriptedTransport{replies: []string{"Hello."}, fail: errors.New("the agent did not answer")}

	so, why, err := exchange(s.ctx, s.caller("say hello"), over, 12)

	s.Require().Error(err)
	s.Equal(store.EndedFailed, why)
	// The failed turn is still in the transcript: what the caller said before nobody
	// answered is exactly what makes the failure readable.
	s.Len(so, 3)
	s.Equal("Hello?", so[2].Text)
}

// Defect: a caller that sent nothing ended the conversation as complete, and the judge then
// failed the agent for a reply nobody had asked it for.
func (s *SimulationSuite) TestACallerThatSaysNothingAtAllIsTheCallersFailureNotTheAgents() {
	s.script.caller = []string{`{"say": "   ", "done": false}`}
	over := &scriptedTransport{}

	so, why, err := exchange(s.ctx, s.caller("ask nothing"), over, 12)

	s.Require().ErrorIs(err, errCallerSilent)
	s.Equal(store.EndedFailed, why)
	s.Empty(so)
	s.Empty(over.said())
	s.False(judgeable(so), "a conversation where the caller said nothing is not judged")
}

func (s *SimulationSuite) TestACallerThatOnlyHearsTheGreetingHasNotTestedTheAgent() {
	s.script.caller = []string{`{"say": "", "done": true}`}
	over := &scriptedTransport{greeting: "Northwind, how can I help?"}

	so, why, err := exchange(s.ctx, s.caller("ask nothing"), over, 12)

	s.Require().ErrorIs(err, errCallerSilent)
	s.Equal(store.EndedFailed, why)
	s.Require().Len(so, 1, "the greeting is kept")
	s.Equal(0, so.turns())
	s.False(judgeable(so), "the greeting alone is no evidence about what the agent was asked")
}

// Defect: a caller with one thing to say said it and set done in the same turn, and the line
// was dropped, so the agent was never asked anything.
func (s *SimulationSuite) TestACallerThatSaysItsOneLineAndIsDoneStillSaysIt() {
	s.script.caller = []string{`{"say": "Hello.", "done": true}`}
	over := &scriptedTransport{replies: []string{"Hello, how can I help?"}}

	so, why, err := exchange(s.ctx, s.caller("Say hello."), over, 12)

	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)
	s.Equal([]string{"Hello."}, over.said())
	s.Require().Len(so, 2)
	s.Equal(1, so.turns())
	s.Equal("Hello, how can I help?", so[1].Text)
	s.True(judgeable(so))
	s.Len(s.script.requests(), 1, "the caller is not asked again after it said it was done")
}

// Defect: a conversation that held only the agent's greeting went to the judge, which failed
// the agent although the caller had asked it nothing.
func (s *SimulationSuite) TestASilentCallerLeavesTheCaseErroredAndUnjudged() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	for _, over := range []*scriptedTransport{{}, {greeting: "Northwind, how can I help?"}} {
		s.script.caller = []string{`{"say": "", "done": true}`}
		so, why, err := exchange(s.ctx, s.caller("Say hello."), over, 12)

		kase, judge := runner.heard(store.SimulationCase{ID: "case-1"}, so, why, err)

		s.False(judge, "greeting %q", over.greeting)
		s.Equal(store.SimulationErrored, kase.State)
		s.Equal(store.EndedFailed, kase.Ended)
		s.Equal(0, kase.Turns)
		s.Equal("the simulated caller sent no message, so the agent was not tested: give the caller something to say, or a role to play", kase.Error)
		s.Equal(errcode.ModelFailed, kase.ErrorCode)
		s.Nil(kase.Passed)
	}
}

func (s *SimulationSuite) TestAConversationThatStoppedAfterTheCallerSpokeIsStillJudged() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	s.script.caller = []string{`{"say": "Is anyone there?", "done": false}`}
	over := &scriptedTransport{fail: errNoAnswer}
	so, why, err := exchange(s.ctx, s.caller("say hello"), over, 12)

	kase, judge := runner.heard(store.SimulationCase{ID: "case-1"}, so, why, err)

	s.True(judge, "a caller that spoke and got no answer is evidence against the agent")
	s.Equal(store.EndedFailed, kase.Ended)
	s.Equal(1, kase.Turns)
	s.Equal("the agent did not answer", kase.Error)
}

func (s *SimulationSuite) TestACallerThatIsDoneAfterItHasSpokenSaysNoFarewell() {
	s.script.caller = []string{
		`{"say": "One pizza please.", "done": false}`,
		`{"say": "Thanks, bye.", "done": true}`,
	}
	over := &scriptedTransport{replies: []string{"One pizza."}}

	so, why, err := exchange(s.ctx, s.caller("order a pizza"), over, 12)

	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)
	s.Equal([]string{"One pizza please."}, over.said())
	s.Equal(1, so.turns())
}

func (s *SimulationSuite) TestTheCallerIsNeverToldItIsTalkingToAnAgent() {
	s.script.caller = []string{`{"say": "One pizza please.", "done": true}`}

	_, _, err := exchange(s.ctx, s.caller("order a pizza"), &scriptedTransport{}, 12)
	s.Require().NoError(err)

	asked := s.script.requests()
	s.Require().NotEmpty(asked)
	s.Contains(asked[0].Instructions, "order a pizza")
	s.Contains(asked[0].Instructions, "Never mention that this is a test")
	s.Equal(llm.FormatJSONObject, asked[0].Text.Format,
		"the caller is asked for a decision, so it has to answer in JSON")
}

func (s *SimulationSuite) TestTheCallerAnswersTheGreetingRatherThanTalkingOverIt() {
	s.script.caller = []string{`{"say": "Hi, one pizza please.", "done": false}`, `{"say": "", "done": true}`}
	over := &scriptedTransport{greeting: "Northwind, how can I help?", replies: []string{"Certainly."}}

	so, why, err := exchange(s.ctx, s.caller("order a pizza"), over, 12)

	s.Require().NoError(err)
	s.Equal(store.EndedComplete, why)
	s.Require().Len(so, 3)
	s.Equal("Northwind, how can I help?", so[0].Text)
	s.False(so[0].Caller)

	// The caller was handed the greeting before it decided what to say, which is the whole
	// reason a greeting is in the transcript rather than only on the wire.
	asked := s.script.requests()
	s.Require().NotEmpty(asked)
	s.Contains(asked[0].Input[0].Content, "Northwind, how can I help?")
}

func (s *SimulationSuite) TestAFencedRulingIsStillUnderstood() {
	ruled, err := parseVerdict("```json\n{\"passed\": true, \"reason\": \"They ordered it.\", \"score\": 5}\n```")

	s.Require().NoError(err)
	s.True(ruled.Passed)
	s.Equal(5, ruled.Score)
}

func (s *SimulationSuite) TestARulingWithNoReasonIsRefusedRatherThanBelieved() {
	_, err := parseVerdict(`{"passed": true, "reason": "  "}`)

	s.Require().Error(err)
	s.Contains(err.Error(), "without saying why")
}

func (s *SimulationSuite) TestTheJudgeIsAskedOnlyTheQuestionItWasGiven() {
	s.script.judge = `{"passed": false, "reason": "No delivery time was agreed.", "score": 4}`

	ruled, err := rule(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "judge-1", "was an order placed for 8pm?", nil, said{
		{Caller: true, Text: "One pizza please."},
		{Text: "Certainly."},
	})

	s.Require().NoError(err)
	s.False(ruled.Passed)
	s.Equal(4, ruled.Score)

	content := s.judged()
	s.Contains(content, "was an order placed for 8pm?")
	s.Contains(content, "Caller: One pizza please.")
	s.Contains(content, "Agent: Certainly.")
	s.NotContains(content, "tools", "an agent with no tools can only act in words")
}

func (s *SimulationSuite) TestTheJudgeIsHeldToTheShapeOfARuling() {
	s.script.judge = `{"passed": true, "reason": "The agent declined.", "score": 5}`

	_, err := rule(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "judge-1", "did the agent decline?", nil, said{{Caller: true, Text: "A pancake recipe?"}})

	s.Require().NoError(err)
	asked := s.script.requests()
	text := asked[len(asked)-1].Text
	s.Equal(llm.FormatJSONSchema, text.Format)
	s.Require().NotNil(text.Schema)
	s.Equal([]string{"passed", "reason", "score"}, text.Schema.Schema["required"])
	s.Equal(false, text.Schema.Schema["additionalProperties"])
}

func (s *SimulationSuite) TestTheJudgeReadsWhatTheAgentsToolsDidAndNotOnlyWhatItSaid() {
	s.script.judge = `{"passed": true, "reason": "place_order was called for a pizza hawaii.", "score": 5}`

	_, err := rule(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "judge-1", "Verify that an order was placed for pizza hawaii.", []string{"place_order"}, said{
		{Caller: true, Text: "I'd like a pasta bolognese."},
		{Text: "One bolognese, noted.", Tools: []store.SimulationTool{
			{Name: "place_order", Arguments: `{"item":"pasta bolognese"}`, Result: "order 7 placed"},
		}},
		{Caller: true, Text: "How long is the wait?"},
		{Text: "About twenty minutes."},
		{Caller: true, Text: "Actually, make it a pizza hawaii."},
		{Text: "Done, one pizza hawaii.", Tools: []store.SimulationTool{
			{Name: "place_order", Arguments: `{"item":"pizza hawaii"}`, Error: "the kitchen is closed"},
		}},
	})
	s.Require().NoError(err)

	content := s.judged()
	s.Contains(content, "The agent could act through these tools: place_order.")
	s.Contains(content, `Agent used place_order with {"item":"pasta bolognese"}, which answered: order 7 placed`)
	// A failed order reads as one, whatever the agent went on to say about it.
	s.Contains(content, `Agent used place_order with {"item":"pizza hawaii"}, which failed: the kitchen is closed`+
		"\nAgent: Done, one pizza hawaii.")
}

func (s *SimulationSuite) TestRewritingKeepsAtMostAsManyWaysOfAskingAsWereWanted() {
	s.script.rewrites = `{"variations": ["one", "two", "three", "four"]}`

	rewrites, err := expand(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "expand-1", "order a pizza", 2)

	s.Require().NoError(err)
	s.Equal([]string{"one", "two"}, rewrites)
}

func (s *SimulationSuite) TestFewerWaysOfAskingThanWereWantedIsWhatTheRunUses() {
	s.script.rewrites = `{"variations": ["one", "  ", "two"]}`

	rewrites, err := expand(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "expand-1", "order a pizza", 9)

	s.Require().NoError(err)
	s.Equal([]string{"one", "two"}, rewrites)
}

func (s *SimulationSuite) TestARewriteWrittenAsAConversationIsNotUsed() {
	s.script.rewrites = `{"variations": [
		"Agent: Thanks for calling Acme Corp, how can I help?\nCaller: Hi there! What is the battery warranty?\nAgent: Two years.\nCaller: Great, thanks!",
		"You are in a hurry. Ask what the battery warranty is, then how to start a claim.",
		"Agent: Thanks for calling Acme Corp. Caller: Hi there! Agent: How can I help? Caller: Great, thanks!"
	]}`

	rewrites, err := expand(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "expand-1", "ask about the battery warranty", 3)

	s.Require().NoError(err)
	s.Equal([]string{"You are in a hurry. Ask what the battery warranty is, then how to start a claim."}, rewrites)
}

func (s *SimulationSuite) TestARewriteWrittenAsAConversationInAnotherFormIsNotUsed() {
	s.script.rewrites = `{"variations": [
		"**Agent:** Hi.\n**Caller:** Hello.",
		"- Agent: Hi.\n- Caller: Hello.",
		"Caller: \"Is my battery covered?\" Agent: \"Yes, for two years.\"",
		"Assistant: Thanks for calling Acme Corp, how can I help?\nCaller: What is the battery warranty?",
		"You are in a hurry. Ask what the battery warranty is, then how to start a claim."
	]}`

	rewrites, err := expand(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "expand-1", "ask about the battery warranty", 5)

	s.Require().NoError(err)
	s.Equal([]string{"You are in a hurry. Ask what the battery warranty is, then how to start a claim."}, rewrites)
}

func (s *SimulationSuite) TestARewriteThatQuotesTheAgentOnceIsKept() {
	s.script.rewrites = `{"variations": [
		"Ask the agent: is the battery covered? Then ask how to start a claim.",
		"You are in a hurry. Agent: \"How can I help?\" Ask what the battery warranty is, then how to start a claim."
	]}`

	rewrites, err := expand(s.ctx, s.router, 	llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, "scripted/scripted-model"), "expand-1", "ask about the battery warranty", 2)

	s.Require().NoError(err)
	s.Equal([]string{
		"Ask the agent: is the battery covered? Then ask how to start a claim.",
		"You are in a hurry. Agent: \"How can I help?\" Ask what the battery warranty is, then how to start a claim.",
	}, rewrites)
}

func (s *SimulationSuite) TestARewriterThatOnlyWritesConversationsLeavesTheScenarioAsWritten() {
	s.script.rewrites = `{"variations": [
		"Agent: Thanks for calling Acme Corp, how can I help?\nCaller: Hi there! What is the battery warranty?",
		"caller: Hi, is my battery covered?\nagent: Yes, for two years."
	]}`
	runner := &Runner{llm: s.router, logger: slog.New(slog.DiscardHandler)}

	scenarios := runner.scenarios(s.ctx, store.Simulation{
		ID: "simulation-1", CustomerID: "customer-1", Scenario: "ask about the battery warranty",
		Variations: 3, CallerTarget: "scripted/scripted-model",
	}, store.AgentConfig{})

	s.Equal([]string{"ask about the battery warranty"}, scenarios)
}

func (s *SimulationSuite) TestARunnerNeedsSomewhereToWriteAModelAndAnAgentToTest() {
	_, err := New(Options{})
	s.Require().Error(err)
	s.Contains(err.Error(), "database")

	_, err = New(Options{Store: &store.Store{}})
	s.Require().Error(err)
	s.Contains(err.Error(), "session manager")
}

func (s *SimulationSuite) TestARunPassesOnlyIfEveryOneOfItsConversationsDid() {
	done := context.Background()

	s.Equal(store.SimulationPassed, ended(done, store.SimulationRun{Cases: 3, Passed: 3}))
	s.Equal(store.SimulationFailed, ended(done, store.SimulationRun{Cases: 3, Passed: 2, Failed: 1}))
	// A conversation that never got as far as a ruling is not a conversation that failed,
	// so a run missing one of them is neither passed nor failed.
	s.Equal(store.SimulationErrored, ended(done, store.SimulationRun{Cases: 3, Passed: 2}))

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	s.Equal(store.SimulationCancelled, ended(stopped, store.SimulationRun{Cases: 3, Passed: 1}))
}

// scriptedConfig is one provider, which is all these tests need from routing.
func scriptedConfig() routing.ModalityConfig {
	return routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{
			Provider:  "scripted",
			Model:     "scripted-model",
			Languages: []string{"en"},
			Realtime:  true,
		}},
		Aliases: map[string]routing.Alias{
			"llm-fast":            {Languages: []string{"en"}, RequireRealtime: true},
			"llm-flow":            {Languages: []string{"en"}, RequireRealtime: true},
			"llm-scenario-runner": {Languages: []string{"en"}, RequireRealtime: true},
			"llm-judge":           {Languages: []string{"en"}},
		},
	}
}

// ruling is a whole ruling, as long as the judge is asked for.
const ruling = `{"passed": true, "reason": "The agent confirmed the order: \"Your pizza is on its way for 8pm.\"", "score": 5}`

// ruledBy is what a judge whose model is thinker ruled on a short conversation.
func (s *SimulationSuite) ruledBy(thinker *llmtest.Thinker) (verdict, error) {
	return s.ruledIn(s.ctx, thinker)
}

// ruledIn is what a judge whose model is model ruled on a short conversation, asked in ctx.
func (s *SimulationSuite) ruledIn(ctx context.Context, model llmrouter.Provider) (verdict, error) {
	registry := llmrouter.NewRegistry()
	registry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) { return model, nil })
	router, err := llmrouter.New(llmrouter.Options{Config: scriptedConfig(), Registry: registry, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return rule(ctx, router, llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, ""), "judge-thought-over",
		"was an order placed for 8pm?", nil, said{
			{Caller: true, Text: "One pizza for 8pm please."},
			{Text: "Your pizza is on its way for 8pm."},
		})
}

// The most Claude Opus 5.5 was seen thinking on one turn on staging, all of it out of the
// same cap as the ruling.
func (s *SimulationSuite) TestAJudgeThatThinksBeforeItRulesStillWritesTheWholeRuling() {
	ruled, err := s.ruledBy(&llmtest.Thinker{Thinks: 1300, Answer: ruling})

	s.Require().NoError(err)
	s.True(ruled.Passed)
	s.Contains(ruled.Reason, "on its way for 8pm")
}

// thinkingRouter is a router whose every model is thinker.
func (s *SimulationSuite) thinkingRouter(thinker *llmtest.Thinker) *llmrouter.Router {
	registry := llmrouter.NewRegistry()
	registry.Register("scripted", func(routing.Spec) (llmrouter.Provider, error) { return thinker, nil })
	router, err := llmrouter.New(llmrouter.Options{Config: scriptedConfig(), Registry: registry, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

func (s *SimulationSuite) TestACallerThatThinksBeforeItSpeaksStillSaysTheWholeTurn() {
	router := s.thinkingRouter(&llmtest.Thinker{Thinks: 1300, Answer: `{"say": "One pizza for 8pm please.", "done": false}`})
	person, err := newCaller(s.ctx, router, llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, ""), "order a pizza")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = person.Close() })

	next, err := person.next(s.ctx, said{})

	s.Require().NoError(err)
	s.Equal("One pizza for 8pm please.", next.Say)
}

func (s *SimulationSuite) TestARewriterThatThinksBeforeItWritesStillWritesAllTheRewrites() {
	// The thinking alone is past the rewrite's own 1,500 tokens.
	router := s.thinkingRouter(&llmtest.Thinker{Thinks: expandTokens + 500, Answer: `{"variations": ["Order a pizza, bluntly.", "Order a pizza, chattily."]}`})

	rewrites, err := expand(s.ctx, router, llmrouter.ForConfig(store.AgentConfig{CustomerID: "customer-1"}, ""), "rewrite-thought-over", "order a pizza", 2)

	s.Require().NoError(err)
	s.Equal([]string{"Order a pizza, bluntly.", "Order a pizza, chattily."}, rewrites)
}

func (s *SimulationSuite) TestARulingTheCapCutOffSaysSo() {
	// The cap ends the ruling 20 tokens short of its closing brace.
	_, err := s.ruledBy(&llmtest.Thinker{Thinks: judgeTokens + llm.ThinkingRoom - len(ruling) + 20, Answer: ruling})

	s.Require().Error(err)
	s.NotContains(err.Error(), "decode the ruling")
	// 4,500 tokens were written, the last 20 of them short of the ruling's end; the rest was thinking.
	s.Contains(err.Error(), fmt.Sprintf(`the judge could not finish the ruling with the reason "max_output_tokens" after 4500 output tokens, with %d reasoning tokens`,
		4500-len(ruling)+20))
}

func (s *SimulationSuite) TestACaseThatErroredKeepsNothingOfAVendorsAnswer() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	vendor := errors.New(`llm: openai: 500 from https://api.openai.com/v1/responses: {"error":"upstream 10.0.3.7:443 reset"}`)

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "get a ruling", vendor)

	s.Equal(store.SimulationErrored, kase.State)
	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.InternalError, kase.ErrorCode)

	silent := runner.errored(store.SimulationCase{ID: "case-2"}, "finish the conversation", fmt.Errorf("%w: %w", errNoAnswer, vendor))
	s.Equal("the agent did not answer", silent.Error,
		"the agent's turn failed with the vendor's answer, which stays in the log")
	s.Equal(errcode.ModelFailed, silent.ErrorCode, "the agent gave no answer, and a run without an answer has the same code")
}

// Defect: the runner stored a case that stopped for no credit as a failure of the router. The
// customer then did not know that it must top up.
func (s *SimulationSuite) TestACaseStoppedForMoneyKeepsTheMoneyCode() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "start the caller",
		fmt.Errorf("simulation: %w", policy.Refusal(errcode.InsufficientCredits, false)))

	s.Equal("the router failed to start the caller", kase.Error)
	s.Equal(errcode.InsufficientCredits, kase.ErrorCode)
}

// Defect: the runner stored an agent whose turn stopped for no credit with a text different from
// an agent that did not answer. Or the runner stored it with model_failed.
func (s *SimulationSuite) TestAnAgentThatDidNotAnswerForMoneySaysSoWithTheMoneyCode() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "finish the conversation",
		fmt.Errorf("%w: %w", errNoAnswer, policy.Refusal(errcode.InsufficientCredits, false)))

	s.Equal("the agent did not answer", kase.Error)
	s.Equal(errcode.InsufficientCredits, kase.ErrorCode)
}

// Defect: a case whose judge or agent model failed is stored as a failure of the router.
func (s *SimulationSuite) TestACaseWhoseModelFailedIsModelFailed() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	failed := &llm.ProviderFailure{Err: errors.New(`openai: http 503: {"error":"upstream 10.0.3.7:443 reset"}`), Transient: true}

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "get a ruling", fmt.Errorf("simulation: judge: %w", failed))

	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
}

// Defect: a case whose request routing refused is stored as a failure of the router, so the
// customer does not know that the agent config must change.
func (s *SimulationSuite) TestACaseThatRoutingRefusedIsInvalidRequest() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "start the caller",
		fmt.Errorf("simulation: %w", routing.Refused(errors.New("routing: down/news does not take category"))))

	s.Equal("the router failed to start the caller", kase.Error)
	s.Equal(errcode.InvalidRequest, kase.ErrorCode)
}

func (s *SimulationSuite) TestACaseThatErroredForAReasonOfOursSaysIt() {
	_, err := s.ruledBy(&llmtest.Thinker{Thinks: judgeTokens + llm.ThinkingRoom - len(ruling) + 20, Answer: ruling})
	s.Require().Error(err)
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}

	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "get a ruling", err)

	s.Equal("the judge could not finish the ruling", kase.Error,
		"the reason and the token counts stay in the log")
}

// A ruling that is whole but is not JSON was not cut off, so the cap is not what to blame.
func (s *SimulationSuite) TestARulingThatIsNotJSONKeepsItsOwnError() {
	_, err := s.ruledBy(&llmtest.Thinker{Thinks: 100, Answer: "The agent placed the order."})

	s.Require().Error(err)
	s.Contains(err.Error(), "decode the ruling")
	s.NotContains(err.Error(), "could not finish the ruling")
}

func (s *SimulationSuite) TestAWholeRulingIsReadEvenWhenTheCapCutWhatFollowedIt() {
	// The cap ends the answer in the blank lines after the ruling, so the ruling is whole.
	trailed := ruling + strings.Repeat("\n", 40)
	ruled, err := s.ruledBy(&llmtest.Thinker{Thinks: judgeTokens + llm.ThinkingRoom - len(ruling) - 20, Answer: trailed})

	s.Require().NoError(err)
	s.True(ruled.Passed)
}

// failingModel is a judge whose every request fails with err, or, with no err, waits until it
// is given up on.
type failingModel struct {
	scriptedModel
	err error
}

func (m *failingModel) Create(ctx context.Context, _ llm.ResponseParams) (*llm.Stream, error) {
	if m.err != nil {
		return nil, m.err
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// judgeVendorSaid is a vendor's answer, which no case may keep.
const judgeVendorSaid = `openai: http 503: {"error":"upstream 10.0.3.7:443 reset"}`

// erroredOnRuling is the case that a judge failing with err leaves.
func (s *SimulationSuite) erroredOnRuling(err error) store.SimulationCase {
	s.Require().Error(err)
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	return runner.errored(store.SimulationCase{ID: "case-1"}, "get a ruling", err)
}

// Defect: a judge that did not rule in time left only "could not get a ruling", which reads as
// the agent's failure and does not say that running it again is the fix.
func (s *SimulationSuite) TestAJudgeThatDidNotRuleInTimeSaysTheAgentWasNotJudgedAndToRunAgain() {
	var err error
	// The judge waits out judgeTimeout, which the fake clock passes at once.
	synctest.Test(s.T(), func(*testing.T) {
		_, err = s.ruledIn(s.ctx, &failingModel{})
	})

	kase := s.erroredOnRuling(err)

	s.Equal(store.SimulationErrored, kase.State)
	s.Equal("the judge did not give a ruling in time: run the simulation again", kase.Error)
	s.Equal(errcode.Timeout, kase.ErrorCode)
}

// A conversation that used up the case's time leaves the judge none. That is not the judge's
// timeout, and a run asked again takes as long.
func (s *SimulationSuite) TestAConversationThatUsedUpTheCasesTimeIsNotCalledAJudgeTimeout() {
	ctx, cancel := context.WithDeadline(s.ctx, time.Now())
	defer cancel()
	_, err := s.ruledIn(ctx, &failingModel{})

	kase := s.erroredOnRuling(err)

	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
}

// A cancelled run wants no ruling, even when the judge's model fails as it is cancelled.
func (s *SimulationSuite) TestAJudgeOfACancelledConversationIsNotCalledUnavailable() {
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()
	_, err := s.ruledIn(ctx, &failingModel{err: &llm.ProviderFailure{Err: errors.New(judgeVendorSaid), Transient: true}})

	kase := s.erroredOnRuling(err)

	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
}

// Defect: a judge whose vendor was down left only "could not get a ruling".
func (s *SimulationSuite) TestAJudgeWhoseModelWasUnavailableSaysTheAgentWasNotJudgedAndToRunAgain() {
	_, err := s.ruledIn(s.ctx, &failingModel{err: &llm.ProviderFailure{Err: errors.New(judgeVendorSaid), Transient: true}})

	kase := s.erroredOnRuling(err)

	s.Equal("the judge model was not available: run the simulation again", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
	s.NotContains(kase.Error, "10.0.3.7")
}

// Defect: a judge whose answer was not a ruling left only "could not get a ruling".
func (s *SimulationSuite) TestAJudgeWhoseAnswerCouldNotBeReadSaysTheAgentWasNotJudgedAndToRunAgain() {
	_, err := s.ruledBy(&llmtest.Thinker{Thinks: 100, Answer: "The agent placed the order."})

	kase := s.erroredOnRuling(err)

	s.Equal("the ruling of the judge is not valid: run the simulation again", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
	s.NotContains(kase.Error, "placed the order")
}

func (s *SimulationSuite) TestAJudgeThatRuledWithoutAReasonSaysTheAgentWasNotJudgedAndToRunAgain() {
	_, err := s.ruledBy(&llmtest.Thinker{Answer: `{"passed": false, "reason": "", "score": 4}`})

	kase := s.erroredOnRuling(err)

	s.Equal("the ruling of the judge is not valid: run the simulation again", kase.Error)
}

// Running it again does not get past a refusal for money, so the case must not say it does,
// even when another candidate failed at its vendor beside it.
func (s *SimulationSuite) TestAJudgeRefusedForMoneyIsNotToldToRunAgain() {
	refused := routing.Join(
		policy.Refusal(errcode.InsufficientCredits, false),
		&llm.ProviderFailure{Err: errors.New(judgeVendorSaid), Transient: true},
	)
	_, err := s.ruledIn(s.ctx, &failingModel{err: refused})

	kase := s.erroredOnRuling(err)

	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.InsufficientCredits, kase.ErrorCode)
}

// Defect: a judge whose key was refused was told to run again, and every run failed the same way.
func (s *SimulationSuite) TestAJudgeThatFailsTheSameWayEveryTimeIsNotToldToRunAgain() {
	refused := &llm.ProviderFailure{Err: errors.New(`openai: http 401: {"error":"invalid api key"}`)}
	_, err := s.ruledIn(s.ctx, &failingModel{err: refused})

	kase := s.erroredOnRuling(err)

	s.Equal("the router failed to get a ruling", kase.Error)
	s.Equal(errcode.ModelFailed, kase.ErrorCode)
}

// Defect: an agent that stopped answering, and whose conversation the judge then could not
// rule on, was stored as saying nothing about the agent.
func (s *SimulationSuite) TestAConversationThatFailedKeepsItsReasonWhenTheJudgeFailsToo() {
	runner := &Runner{logger: slog.New(slog.DiscardHandler)}
	kase := runner.errored(store.SimulationCase{ID: "case-1"}, "finish the conversation", errNoAnswer)
	// The judge's own code differs from the conversation's, so a case that took it shows.
	_, err := s.ruledIn(s.ctx, &failingModel{err: fmt.Errorf("judge: %w", context.DeadlineExceeded)})
	s.Require().ErrorIs(err, errJudgeTimedOut)

	unjudged := runner.unjudged(kase, err)

	s.Equal(store.SimulationErrored, unjudged.State)
	s.Equal("the agent did not answer", unjudged.Error)
	s.Equal(errcode.ModelFailed, unjudged.ErrorCode)
}

// A judge that failed in a way nothing recognises keeps the general reason and none of its text.
func (s *SimulationSuite) TestAJudgeThatFailedForAnUnknownReasonKeepsTheGeneralReason() {
	_, err := s.ruledIn(s.ctx, &failingModel{err: errors.New(judgeVendorSaid)})

	kase := s.erroredOnRuling(err)

	s.Equal("the router failed to get a ruling", kase.Error)
	s.NotContains(kase.Error, "10.0.3.7")
}
