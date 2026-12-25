package session

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// subagentTag labels what an inline subagent spends with its tool name.
const subagentTag = "subagent"

// The tools an agent runs itself, so a subagent is given them by its own spec rather than
// through its parent's runner.
const (
	searchTool = "search"
	lookupTool = "lookup"
)

// inline is the spec of a subagent written in its parent's config. It is the parent's session
// as it is now, with nothing of the parent's but its model, and the tools child names.
func (r *childRunner) inline(ctx context.Context, call llm.ToolCall, child store.ChildAgent) Spec {
	parent := r.parent.Spec()
	unlimited := 0
	spec := FromConfig(store.AgentConfig{
		// It has no name, so no worker takes it for its parent and hosts it tools (workerHosts).
		ID: parent.ConfigID, Region: parent.Region, Mode: store.AgentModeText,
		Instructions: child.Instructions, PromptCacheTTL: parent.PromptCacheTTL,
		Models: store.AgentModels{LLM: child.LLM, Search: NoSearch},
		// The parent's session holds the config's slot.
		Limits: store.AgentLimits{MaxConcurrent: &unlimited},
	})
	r.inherit(&spec, child)
	spec.Team, spec.Timezone = parent.Team, parent.Timezone
	spec.MaxToolRounds = r.parent.current().SubagentRounds(child.MaxToolRounds)
	if child.LLM == "" {
		spec.LLMTarget, spec.LLMFallbacks = parent.LLMTarget, parent.LLMFallbacks
		spec.ModelOverwrites = parent.ModelOverwrites
		spec.ModelOverwrites.Search = ""
	}
	if _, taken := spec.Tags[subagentTag]; !taken && len(spec.Tags) < routing.TagLimit {
		if spec.Tags == nil {
			spec.Tags = routing.Tags{}
		}
		spec.Tags[subagentTag] = child.Tool
	}

	offered := slices.Concat(r.parent.declaredTools(), r.parent.others())
	spec.within = &parentTools{parent: r.parent, next: r.next, ctx: ctx, call: call, rounds: map[string]bool{}}
	for _, name := range child.Tools {
		at := slices.IndexFunc(offered, named(name))
		_, subagent := r.children[name]
		switch {
		case at < 0 || subagent:
			r.manager.logger.Warn("a subagent names a tool its parent's session does not have; it carries on without it",
				"config", parent.ConfigID, "subagent", child.Tool, "tool", name)
		case name == searchTool:
			spec.SearchTarget = parent.SearchTarget
		case name == lookupTool:
			spec.KnowledgeNamespace = parent.KnowledgeNamespace
		default:
			spec.within.tools = append(spec.within.tools, offered[at])
		}
	}
	return spec
}

// spendingAgent is the agent id spec's requests are counted under: an inline subagent's are its
// parent's, since a session's usage is read by both ids. Its own AgentID stays apart, so a Chat
// message for the parent never finds the subagent's session.
func spendingAgent(spec Spec) string {
	if spec.within != nil {
		return spec.within.parent.Spec().AgentID
	}
	return spec.AgentID
}

// parentTools runs what an inline subagent calls as calls of its parent's session, so each has
// the parent's user, connections, approvals and session id, and is shown in the parent's reply.
type parentTools struct {
	parent *Session
	// tools are the parent's the subagent may call. The runner refuses any other, since a
	// model can write a name it was never offered.
	tools []harness.Tool
	next  agent.ToolRunner
	// ctx and call are the parent's call to the subagent.
	ctx  context.Context
	call llm.ToolCall

	mu sync.Mutex
	// rounds is whether each of the subagent's tool rounds, by its turn id, was the parent's
	// turn's to spend.
	rounds map[string]bool
}

// spend counts a tool round of the subagent on the parent's turn once, however many calls it has.
func (p *parentTools) spend(round string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	allowed, counted := p.rounds[round]
	if !counted {
		allowed = p.parent.current().SpendSubagentRound()
		p.rounds[round] = allowed
	}
	return allowed
}

func (p *parentTools) Run(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
	if !slices.ContainsFunc(p.tools, named(call.Name)) {
		return nil, harness.Correctable(fmt.Errorf("there is no tool called %s", call.Name))
	}
	// The parent's context says whom the call is for. The subagent's ends it too.
	running, cancel := context.WithCancel(p.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	running, report := agent.WithToolReport(running)

	// Two subagents' models may give their calls the same id.
	call.ID, call.TurnID = p.call.ID+"-"+call.ID, p.call.TurnID
	p.parent.current().ShowSubagentTool(running, agent.ToolStarted{ID: call.ID, TurnID: call.TurnID, Tool: call.Name, Arguments: call.Arguments,
		StartedAt: time.Now().UTC(), ParentID: p.call.ID})
	answer, err := p.next.Run(running, call)
	agent.ReportTool(ctx, *report)
	p.parent.current().ShowSubagentTool(running, agent.ToolRan{ID: call.ID, TurnID: call.TurnID, Tool: call.Name,
		Arguments: call.Arguments, Result: llm.TextOf(answer), Err: err, ParentID: p.call.ID})
	return answer, err
}
