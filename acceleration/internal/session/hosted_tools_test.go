package session

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type fakeHosts struct {
	ran        []dispatch.ToolCall
	agents     []string
	everyAgent []dispatch.Tool
}

func (f *fakeHosts) HostedTools(customerID, agentID string) ([]dispatch.Tool, time.Duration) {
	if customerID != "acme" {
		return nil, 0
	}
	if agentID == dispatch.EveryAgent {
		return f.everyAgent, time.Minute
	}
	if agentID != "stream-support" {
		return nil, 0
	}
	return []dispatch.Tool{
		{Name: "investigate_sdk", Description: "Read SDK source", DisplayTitle: "Reading the SDK source"},
		{Name: "search_docs", Description: "The worker's search"},
	}, time.Minute
}

func (f *fakeHosts) RunHosted(_ context.Context, _, agentID string, call dispatch.ToolCall) ([]llm.ContentPart, error) {
	f.ran = append(f.ran, call)
	f.agents = append(f.agents, agentID)
	return llm.TextParts("from the worker"), nil
}

func (f *fakeHosts) OnHost(func(customerID, agentID string)) {}

// lateHosts is a worker that hosts the agent's tools only from when host is called.
type lateHosts struct {
	fakeHosts
	mu      sync.Mutex
	hosting bool
	hosted  func(customerID, agentID string)
}

func (l *lateHosts) HostedTools(customerID, agentID string) ([]dispatch.Tool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hosting {
		return nil, 0
	}
	return l.fakeHosts.HostedTools(customerID, agentID)
}

func (l *lateHosts) RunHosted(ctx context.Context, customerID, agentID string, call dispatch.ToolCall) ([]llm.ContentPart, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fakeHosts.RunHosted(ctx, customerID, agentID, call)
}

func (l *lateHosts) OnHost(hosted func(customerID, agentID string)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hosted = hosted
}

func (l *lateHosts) host() {
	l.mu.Lock()
	l.hosting = true
	hosted := l.hosted
	l.mu.Unlock()
	hosted("acme", "stream-support")
}

func (l *lateHosts) ran() []dispatch.ToolCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.fakeHosts.ran)
}

type callerTools struct{ ran []string }

func (c *callerTools) Run(_ context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
	c.ran = append(c.ran, call.Name)
	return llm.TextParts("from the caller"), nil
}

func TestASessionNamingAHostedAgentIsOfferedTheWorkersTools(t *testing.T) {
	hosts := &fakeHosts{}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	caller := &callerTools{}
	declared := []harness.Tool{{Name: "search_docs", Description: "The browser's search"}}

	// The shape a browser opens: an agent id, no stored config, and its own search.
	spec := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "stream-support"}
	tools, runner, _ := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, declared, caller)

	if len(tools) != 2 || tools[0].Description != "The browser's search" || tools[1].Name != "investigate_sdk" {
		t.Fatalf("offered %+v", tools)
	}
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "1", Name: "investigate_sdk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "2", Name: "search_docs"}); err != nil {
		t.Fatal(err)
	}
	if len(hosts.ran) != 1 || hosts.ran[0].SessionID != "session-1" {
		t.Errorf("the worker ran %+v", hosts.ran)
	}
	if len(caller.ran) != 1 || caller.ran[0] != "search_docs" {
		t.Errorf("a tool the caller declared was not left to the caller: %v", caller.ran)
	}
}

func TestASessionOpenedByAgentNameIsOfferedTheWorkersTools(t *testing.T) {
	hosts := &fakeHosts{}
	m := &Manager{logger: slog.Default(), hosts: hosts}

	// The shape a server SDK opens: a stored config found by name, and an agent id of its own.
	spec := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "stream-support",
		ToolGroups: []store.ToolGroup{{Name: "support", Tools: []string{"investigate_sdk", "search_docs"}}},
	}
	tools, runner, _ := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	if len(tools) != 2 || tools[0].Name != "investigate_sdk" {
		t.Fatalf("offered %+v", tools)
	}
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "1", Name: "investigate_sdk"}); err != nil {
		t.Fatal(err)
	}
	if len(hosts.agents) != 1 || hosts.agents[0] != "stream-support" {
		t.Errorf("the call went to the workers hosting %v", hosts.agents)
	}
}

func TestASessionNamingAnotherAgentIsOfferedNothingHosted(t *testing.T) {
	m := &Manager{logger: slog.Default(), hosts: &fakeHosts{}}
	caller := &callerTools{}

	sales := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "sales"}
	tools, runner, _ := m.hostedTools(sales, newToolLoading(sales), "s", nil, nil, caller)
	if len(tools) != 0 || runner.runs("investigate_sdk") {
		t.Fatalf("offered %+v", tools)
	}
	byConfig := Spec{Origin: OriginBackend, CustomerID: "acme", ConfigID: "stream-support"}
	tools, _, _ = m.hostedTools(byConfig, newToolLoading(byConfig), "s", nil, nil, caller)
	if len(tools) != 0 {
		t.Fatalf("a session naming the agent only as a config was offered %+v", tools)
	}
}

// Defect: the step of a call to a worker's tool was kept in the conversation with no title,
// though its worker titled the tool and the live events showed it, since the conversation was
// told only the caller's tools. An app reading the channel named the step from the tool.
func (s *SessionSuite) TestAWorkersToolIsKeptInTheConversationWithTheTitleItsWorkerGaveIt() {
	chat := chattest.NewServer(s.T())
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.manages()
	s.manager.HostTools(&fakeHosts{})
	s.model.calls = []llm.ToolCall{{ID: "call-1", Name: "investigate_sdk", Arguments: `{}`}}
	running, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CustomerID:          "acme",
		AgentID:             "stream-support",
		Text:                true,
		PersistConversation: true,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
		VisibleTools:        []string{"investigate_sdk"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	_, _, err = running.RespondCommand(s.ctx, "command-a", "Why does the SDK crash?", "", nil, options.LLM{})
	s.Require().NoError(err)

	channel := strings.TrimPrefix(running.Spec().ConversationID, "agent:")
	var step map[string]any
	s.eventually(func() bool {
		for _, message := range chat.Stored(channel) {
			attachments, _ := message["attachments"].([]any)
			for _, attachment := range attachments {
				if part, _ := attachment.(map[string]any); part["name"] == "investigate_sdk" && part["status"] == "completed" {
					step = part
					return true
				}
			}
		}
		return false
	}, "the call to the worker's tool was never kept as a step")
	s.Equal("Reading the SDK source", step["display_title"])
}

// hostedConversation is a session as the worker running one of its calls reaches it.
type hostedConversation struct{ dispatch.Progress }

func TestAHostedCallCarriesTheConversationItWasMadeIn(t *testing.T) {
	hosts := &fakeHosts{}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	conversation := hostedConversation{}

	spec := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "stream-support"}
	_, runner, _ := m.hostedTools(spec, newToolLoading(spec), "session-1", conversation, nil, nil)
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "1", Name: "investigate_sdk"}); err != nil {
		t.Fatal(err)
	}

	if len(hosts.ran) != 1 || hosts.ran[0].Progress != conversation {
		t.Errorf("the worker cannot reach the conversation: %+v", hosts.ran)
	}
}

func TestAWorkersToolNoGroupNamesIsNotOffered(t *testing.T) {
	m := &Manager{logger: slog.Default(), hosts: &fakeHosts{}}
	spec := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "stream-support",
		ToolGroups: []store.ToolGroup{{Name: "docs", Tools: []string{"search_docs"}}},
	}

	tools, _, _ := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	if len(tools) != 1 || tools[0].Name != "search_docs" {
		t.Fatalf("offered %+v", tools)
	}
}

func TestAToolHostedForEveryAgentIsOfferedWhereAToolGroupNamesIt(t *testing.T) {
	hosts := &fakeHosts{everyAgent: []dispatch.Tool{
		{Name: "weather_lookup", Description: "The app's weather"},
		{Name: "refund_order", Description: "The app's refunds"},
	}}
	m := &Manager{logger: slog.Default(), hosts: hosts}

	weather := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "concierge",
		ToolGroups: []store.ToolGroup{{Name: "outside", Tools: []string{"weather_lookup"}}},
	}
	tools, runner, _ := m.hostedTools(weather, newToolLoading(weather), "session-1", nil, nil, &callerTools{})
	if len(tools) != 1 || tools[0].Name != "weather_lookup" {
		t.Fatalf("offered %+v", tools)
	}
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "1", Name: "weather_lookup"}); err != nil {
		t.Fatal(err)
	}
	if len(hosts.agents) != 1 || hosts.agents[0] != dispatch.EveryAgent {
		t.Errorf("the call went to the workers hosting %q, not those hosting for every agent", hosts.agents)
	}

	unconfigured := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "browser-agent"}
	if tools, _, _ := m.hostedTools(unconfigured, newToolLoading(unconfigured), "s", nil, nil, &callerTools{}); len(tools) != 0 {
		t.Errorf("a session with no config to enable them was offered %+v", tools)
	}
}

func TestAnAgentsOwnHostedToolWinsOverOneHostedForEveryAgent(t *testing.T) {
	hosts := &fakeHosts{everyAgent: []dispatch.Tool{{Name: "search_docs", Description: "The app's search"}}}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	spec := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "stream-support",
		ToolGroups: []store.ToolGroup{{Name: "docs", Tools: []string{"search_docs"}}},
	}

	tools, runner, _ := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})
	if len(tools) != 1 || tools[0].Description != "The worker's search" {
		t.Fatalf("offered %+v", tools)
	}
	if _, err := runner.Run(context.Background(), llm.ToolCall{ID: "1", Name: "search_docs"}); err != nil {
		t.Fatal(err)
	}
	if len(hosts.agents) != 1 || hosts.agents[0] != "stream-support" {
		t.Errorf("the call went to the workers hosting %q", hosts.agents)
	}
}

func TestAWorkersToolNoGroupNamesIsListedAsLeftOut(t *testing.T) {
	m := &Manager{logger: slog.Default(), hosts: &fakeHosts{}}
	spec := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "stream-support",
		ToolGroups: []store.ToolGroup{{Name: "docs", Tools: []string{"search_docs"}}},
	}

	_, _, leftOut := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	if !slices.Equal(leftOut, []string{"investigate_sdk"}) {
		t.Fatalf("left out %q", leftOut)
	}
}

func TestAToolHostedForEveryAgentThatNoGroupNamesIsListedAsLeftOut(t *testing.T) {
	hosts := &fakeHosts{everyAgent: []dispatch.Tool{
		{Name: "weather_lookup", Description: "The app's weather"},
		{Name: "refund_order", Description: "The app's refunds"},
		{Name: "investigate_sdk", Description: "The app's own investigation"},
	}}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	spec := Spec{Origin: OriginBackend,

		CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "stream-support",
		ToolGroups: []store.ToolGroup{{Name: "outside", Tools: []string{"weather_lookup"}}},
	}

	_, _, leftOut := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	// investigate_sdk is hosted for the agent and for every agent, and is listed once.
	if !slices.Equal(leftOut, []string{"investigate_sdk", "refund_order", "search_docs"}) {
		t.Fatalf("left out %q", leftOut)
	}
}

func TestAnAgentWithNoToolGroupListsEveryHostedToolAsLeftOut(t *testing.T) {
	hosts := &fakeHosts{everyAgent: []dispatch.Tool{{Name: "weather_lookup", Description: "The app's weather"}}}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	spec := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "01JC-generated", ConfigID: "cfg-1", AgentName: "concierge"}

	tools, _, leftOut := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	if len(tools) != 0 || !slices.Equal(leftOut, []string{"weather_lookup"}) {
		t.Fatalf("offered %+v, left out %q", tools, leftOut)
	}
}

func TestASessionWithoutAConfigLeavesNoHostedToolOut(t *testing.T) {
	hosts := &fakeHosts{everyAgent: []dispatch.Tool{{Name: "weather_lookup", Description: "The app's weather"}}}
	m := &Manager{logger: slog.Default(), hosts: hosts}
	spec := Spec{Origin: OriginBackend, CustomerID: "acme", AgentID: "stream-support"}

	tools, _, leftOut := m.hostedTools(spec, newToolLoading(spec), "session-1", nil, nil, &callerTools{})

	if len(tools) != 2 || len(leftOut) != 0 {
		t.Fatalf("offered %+v, left out %q", tools, leftOut)
	}
}

func (s *SessionSuite) TestASessionOpenedBeforeAWorkerHostedItsAgentsToolsIsOfferedThemFromItsNextTurn() {
	s.manages()
	hosts := &lateHosts{}
	s.manager.HostTools(hosts)
	s.model.calls = []llm.ToolCall{{ID: "call-1", Name: "investigate_sdk", Arguments: `{}`}}
	running, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CustomerID: "acme",
		AgentID:    "stream-support",
		Text:       true,
		LLMTarget:  "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })
	_, err = running.Respond(s.ctx, "Hello", nil, options.LLM{})
	s.Require().NoError(err)
	s.Require().NotContains(running.Tools(), "investigate_sdk")

	hosts.host()
	s.eventually(func() bool { return slices.Contains(running.Tools(), "investigate_sdk") },
		"the tool the worker came to host was never offered")
	_, err = running.Respond(s.ctx, "Why does the SDK crash?", nil, options.LLM{})
	s.Require().NoError(err)

	s.eventually(func() bool { return len(hosts.ran()) == 1 }, "the call never reached the worker")
	s.Equal("investigate_sdk", hosts.ran()[0].Name)
	s.Equal(ToolFromWorker, running.ToolSource("investigate_sdk"))
}

func (s *SessionSuite) TestAToolTheCallerDeclaredStaysTheCallersWhenAWorkerComesToHostIt() {
	s.manages()
	hosts := &lateHosts{}
	s.manager.HostTools(hosts)
	running, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CustomerID: "acme",
		AgentID:    "stream-support",
		Text:       true,
		LLMTarget:  "en-low-latency",
		Tools:      []harness.Tool{{Name: "search_docs", Description: "The browser's search"}},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	hosts.host()
	s.eventually(func() bool { return slices.Contains(running.Tools(), "investigate_sdk") },
		"the tool the worker came to host was never offered")

	s.Equal(ToolFromSession, running.ToolSource("search_docs"))
	s.NoError(running.RemoveTool(s.ctx, "search_docs"), "the caller's tool is no longer the caller's")
}
