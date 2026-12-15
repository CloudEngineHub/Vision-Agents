package session

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// ToolHosts are the workers that run tools for sessions they did not open. The dispatch pool
// is the one there is.
type ToolHosts interface {
	HostedTools(customerID, agentID string) ([]dispatch.Tool, time.Duration)
	RunHosted(ctx context.Context, customerID, agentID string, call dispatch.ToolCall) ([]llm.ContentPart, error)
	OnHost(hosted func(customerID, agentID string))
}

// HostTools lets sessions under an agent id use the tools a connected worker runs for it,
// including the ones a worker comes to host while they run. Set once, before sessions are
// served.
func (m *Manager) HostTools(hosts ToolHosts) {
	m.hosts = hosts
	if hosts != nil {
		hosts.OnHost(m.workerHosts)
	}
}

// workerHosts offers the live sessions under an agent id, or under any for dispatch.EveryAgent,
// what workers host for it now that they were not offered. Each waits for its turn in
// progress, so it is not waited on here: the hosting worker's socket is.
func (m *Manager) workerHosts(customerID, agentID string) {
	m.mu.Lock()
	var under []*Session
	for _, running := range m.sessions {
		spec := running.Spec()
		if spec.CustomerID == customerID && (agentID == dispatch.EveryAgent || agentID == spec.AgentID || agentID == spec.AgentName) {
			under = append(under, running)
		}
	}
	m.mu.Unlock()
	for _, running := range under {
		goroutine.Go(running.ctx, func() { m.takeHostedTools(running.ctx, running) })
	}
}

// takeHostedTools offers a running session the tools workers host for its agent that it is
// not offered yet, chosen as hostedTools chose them when it opened, from its next turn. A
// name the session offers already stays as it is, and a tool a worker stops hosting stays
// offered: its calls fail as a worker gone (dispatch.NoWorkerError).
func (m *Manager) takeHostedTools(ctx context.Context, s *Session) {
	if s.hosted == nil {
		return
	}
	moved, err := s.move(ctx)
	if err != nil {
		return
	}
	defer moved()
	if s.State() == Ended {
		return
	}
	declared, others := s.declaredTools(), s.others()
	taken := slices.Concat(declared, others)
	tools, found, _ := m.hostedTools(s.Spec(), s.loading, s.id, hostedProgress{s}, taken, nil)
	if len(tools) == len(taken) {
		return
	}
	others = slices.Concat(others, tools[len(taken):])
	if err := s.current().SetTools(ctx, s.loading.arrange(slices.Concat(declared, others)), func() {
		s.labelMu.Lock()
		s.otherTools = others
		s.labelMu.Unlock()
		s.hosted.host(found.hostedAs)
	}); err != nil {
		// A model that cannot change its tools mid-call (sts.ErrToolsFixed) carries on with
		// the ones it has.
		m.logger.Warn("could not offer a running session the tools a worker came to host",
			"session", s.id, "error", err)
		return
	}
	if s.records != nil {
		s.afterRow(func() { s.records.Offered(s.Spec().CustomerID, s.id, toolRows(s)) })
	}
}

// hostedTools adds what workers run for the session's agent to what the caller declared,
// and returns the runner that sends those calls to them (nil without m.hosts) and the sorted
// names of the tools a worker hosts that it left out because no group names them. A name the caller declared stays
// the caller's: whoever opened the session is the one it asked to run it.
//
// The agent is the session's agent id, or failing that the name its config was opened by,
// since a session opened by name carries an agent id of its own. The worker running a call
// reaches the session through conversation. A tool no group of the session's config names
// is left out: the worker connected before the session opened, so there is nobody to refuse.
//
// Tools hosted for every agent (dispatch.EveryAgent) come after the agent's own, and only
// where a group of the session's config names them: registered once for the app, each agent
// takes the ones its agent.yaml enables, so the others are not worth a warning. They are still
// among the names left out, which the session's tools list tells whoever set the agent up.
func (m *Manager) hostedTools(spec Spec, loading toolLoading, sessionID string, conversation dispatch.Progress, declared []harness.Tool, next agent.ToolRunner) ([]harness.Tool, *hostedRunner, []string) {
	if m.hosts == nil {
		return declared, nil, nil
	}
	var offered []dispatch.Tool
	hostedAs := ""
	for _, agentID := range []string{spec.AgentID, spec.AgentName} {
		if agentID == "" {
			continue
		}
		if offered, _ = m.hosts.HostedTools(spec.CustomerID, agentID); len(offered) > 0 {
			hostedAs = agentID
			break
		}
	}
	taken := map[string]bool{}
	for _, tool := range declared {
		taken[tool.Name] = true
	}
	// hosted is the agent id each offered tool is hosted under, which its calls go to.
	hosted := map[string]string{}
	offer := func(agentID string, tool dispatch.Tool) {
		taken[tool.Name] = true
		hosted[tool.Name] = agentID
		offered := harness.Tool{
			Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters,
			DisplayTitle: tool.DisplayTitle, Interruptible: tool.Interruptible, Timeout: tool.Timeout,
		}
		if tool.Approval != "" {
			offered.Approval = &harness.ToolApproval{Title: tool.Approval}
		}
		declared = append(declared, offered)
	}
	var ungrouped []string
	for _, tool := range offered {
		if taken[tool.Name] {
			continue
		}
		if !loading.grouped(tool.Name) {
			ungrouped = append(ungrouped, tool.Name)
			continue
		}
		offer(hostedAs, tool)
	}
	leftOut := slices.Clone(ungrouped)
	if loading.configured {
		everyAgent, _ := m.hosts.HostedTools(spec.CustomerID, dispatch.EveryAgent)
		for _, tool := range everyAgent {
			switch {
			case taken[tool.Name]:
			case loading.grouped(tool.Name):
				offer(dispatch.EveryAgent, tool)
			default:
				leftOut = append(leftOut, tool.Name)
			}
		}
	}
	// A name hosted for the agent and for every agent alike is left out once.
	slices.Sort(leftOut)
	leftOut = slices.Compact(leftOut)
	if len(ungrouped) > 0 {
		m.logger.Warn("not offering tools a worker hosts that no tool group of the agent's config names",
			"session", sessionID, "agent", hostedAs, "tools", ungrouped)
	}
	if len(hosted) > 0 {
		m.logger.Info("offering tools a worker hosts", "session", sessionID, "agent", hostedAs, "tools", len(hosted))
	}
	return declared, &hostedRunner{
		hosts: m.hosts, spec: spec, sessionID: sessionID, conversation: conversation, hostedAs: hosted, next: next,
		logger: m.logger,
	}, leftOut
}

// hostedRunner runs the tools a worker hosts through that worker, and hands the rest on.
//
// The worker's own timeout bounds the call rather than the session's, because the session's
// is the caller's estimate of its own tools: a browser that answers a search in a few
// seconds says so, and a source investigation takes a minute.
type hostedRunner struct {
	hosts        ToolHosts
	spec         Spec
	sessionID    string
	conversation dispatch.Progress
	next         agent.ToolRunner
	logger       *slog.Logger

	mu sync.Mutex
	// hostedAs is the agent id each hosted tool's calls go to.
	hostedAs map[string]string
}

// host sends the calls of more tools to the workers hosting them, by agent id.
func (r *hostedRunner) host(hostedAs map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.Copy(r.hostedAs, hostedAs)
}

// runs reports whether the calls of the tool called name go to a worker.
func (r *hostedRunner) runs(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.hostedAs[name]
	return ok
}

func (r *hostedRunner) Run(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
	r.mu.Lock()
	agentID, ok := r.hostedAs[call.Name]
	r.mu.Unlock()
	if !ok {
		return r.next.Run(ctx, call)
	}
	hosted := dispatch.ToolCall{
		ID: call.ID, SessionID: r.sessionID, TurnID: call.TurnID, Name: call.Name, Arguments: call.Arguments,
		Approved:     agent.Approved(ctx),
		Conversation: &dispatch.Conversation{CID: r.spec.ConversationID, Custom: r.spec.Custom},
		Progress:     r.conversation,
	}
	if requester, ok := agent.RequesterFrom(ctx); ok {
		hosted.User = &dispatch.User{ID: requester.UserID, Name: requester.Name}
	} else if r.spec.Caller.UserID != "" {
		hosted.User = &dispatch.User{ID: r.spec.Caller.UserID}
	}
	parts, err := r.hosts.RunHosted(ctx, r.spec.CustomerID, agentID, hosted)
	if gone := (dispatch.NoWorkerError{}); errors.As(err, &gone) {
		r.logger.Warn("a tool a worker hosted for the session has no worker running it now; the agent carries on without it",
			"session", r.sessionID, "agent", agentID, "tool", call.Name, "tool_call", call.ID)
	}
	return parts, err
}

// hostedProgress is a session as the worker running one of its hosted calls reaches it. The
// call is the agent's, not the session's bridge's, which waits only on calls its watchers run.
type hostedProgress struct{ session *Session }

func (p hostedProgress) HoldTool(id string) bool { return p.session.current().HoldTool(id) }

func (p hostedProgress) ToolUpdate(id, text string, verbatim bool, custom map[string]any) {
	p.session.current().ToolUpdate(id, text, verbatim, custom)
}
