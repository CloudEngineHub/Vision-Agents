package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// maxChildrenAtOnce is how many child agents one session runs at once. A call past it waits
// for one to finish, within its own deadline.
const maxChildrenAtOnce = 8

// defaultChildTimeout is how long a call to a child agent may take when its entry names no
// timeout: as long as a run that names none.
const defaultChildTimeout = 2 * time.Minute

// childInput is the one argument a child agent's tool takes.
const childInput = "input"

// childAgents offers a text session the subagents its config names, each as a tool: the app's
// other text agents, and those written in the config itself (inline). A call runs the child on
// its input as an incognito run of its own and answers with what the child said last. A name
// any other tool has stays that tool's.
//
// A child's run is held to the parent's: it ends when the parent's tool call does, and never
// after the parent's RunDeadline. It takes none of the app's run slots: the parent's slot
// covers it, and maxChildrenAtOnce bounds how many one parent holds.
func (m *Manager) childAgents(spec Spec, parent *Session, declared []harness.Tool, next agent.ToolRunner) ([]harness.Tool, agent.ToolRunner) {
	if !spec.Text || len(spec.Agents) == 0 || m.options.Store == nil {
		return declared, next
	}
	// The agent offers these itself, past the tools it is handed.
	taken := map[string]bool{harness.LoadSkillTool: true, sandbox.ToolName: true, "confirm_tool_call": true}
	for _, tool := range declared {
		taken[tool.Name] = true
	}
	runner := &childRunner{
		manager: m, parent: parent, spec: spec, next: next,
		children: map[string]store.ChildAgent{}, slots: make(chan struct{}, maxChildrenAtOnce),
	}
	if parent.connectors != nil {
		runner.held = parent.connectors.held
		if parent.connectors.logins != nil {
			parent.connectors.logins.graph = runner.loginComplaint
		}
	}
	for _, child := range spec.Agents {
		if taken[child.Tool] {
			m.logger.Warn("a child agent's tool has the name of another tool, which keeps it",
				"config", spec.ConfigID, "tool", child.Tool)
			continue
		}
		taken[child.Tool] = true
		runner.children[child.Tool] = child
		declared = append(declared, harness.Tool{
			Name: child.Tool,
			Description: cmp.Or(strings.TrimSpace(child.Description),
				"Hands work to the "+cmp.Or(child.Config, child.Tool)+" agent and answers with what it said."),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{childInput: map[string]any{
					"type":        "string",
					"description": "Everything the agent needs for the work. It sees nothing else of this conversation.",
				}},
				"required": []string{childInput},
			},
		})
	}
	if len(runner.children) == 0 {
		return declared, next
	}
	return declared, runner
}

// childRunner runs the child agents childAgents offered, and hands every other tool on.
type childRunner struct {
	manager  *Manager
	parent   *Session
	spec     Spec
	next     agent.ToolRunner
	children map[string]store.ChildAgent
	slots    chan struct{}
	// held are the connections the parent's bindings are open on, nil when it binds none.
	held *heldConnections
}

func (r *childRunner) Run(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
	child, ok := r.children[call.Name]
	if !ok {
		return r.next.Run(ctx, call)
	}
	var arguments map[string]any
	_ = json.Unmarshal([]byte(call.Arguments), &arguments)
	input, _ := arguments[childInput].(string)
	if strings.TrimSpace(input) == "" {
		return nil, harness.Correctable(fmt.Errorf("%s was called with no %s", call.Name, childInput))
	}

	timeout := defaultChildTimeout
	if child.TimeoutMs > 0 {
		timeout = time.Duration(child.TimeoutMs) * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	if !r.spec.RunDeadline.IsZero() && r.spec.RunDeadline.Before(deadline) {
		deadline = r.spec.RunDeadline
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return nil, childEnded(call.Name, ctx.Err())
	}

	var spec Spec
	var err error
	if child.Config == "" {
		spec = r.inline(ctx, call, child)
	} else if spec, err = r.stored(ctx, call, child); err != nil {
		return nil, err
	}
	spec.maxCostMicros = child.MaxCostMicros

	run, err := r.manager.Run(ctx, spec, input, nil)
	// Spent is spent, whether or not the child answered.
	r.parent.events.Publish(ChildRan{Tool: call.Name, Usage: run.Usage})
	switch {
	case err != nil:
		return nil, err
	case ctx.Err() != nil:
		return nil, childEnded(call.Name, ctx.Err())
	case run.Failed != nil:
		return nil, run.Failed
	case run.FinalText == "":
		return nil, fmt.Errorf("%s gave no answer", call.Name)
	}
	return llm.TextParts(run.FinalText), nil
}

// stored is the spec of a child that is another of the app's agents, checked again as the
// child runs since it may have changed since the parent was saved.
func (r *childRunner) stored(ctx context.Context, call llm.ToolCall, child store.ChildAgent) (Spec, error) {
	config, err := r.manager.options.Store.AgentConfigs.GetByName(ctx, r.spec.CustomerID, child.Config)
	if err != nil && !errors.Is(err, store.ErrNoAgentConfig) {
		return Spec{}, err
	}
	switch {
	case err != nil:
		return Spec{}, fmt.Errorf("the agent %q behind %s no longer exists", child.Config, call.Name)
	case config.Mode != store.AgentModeText:
		return Spec{}, fmt.Errorf("the agent %q behind %s is no text agent", child.Config, call.Name)
	case len(config.Agents) > 0:
		return Spec{}, fmt.Errorf("the agent %q behind %s calls agents of its own", child.Config, call.Name)
	}
	if geography, err := r.policyGeography(ctx); err != nil {
		return Spec{}, err
	} else if geography != "" && cmp.Or(config.Region, pricing.DefaultRegion) != geography {
		return Spec{}, fmt.Errorf("the agent %q behind %s runs its models outside %s, where the parent's routing policy keeps work",
			child.Config, call.Name, geography)
	}
	spec := FromConfig(config)
	r.inherit(&spec, child)
	if message, ok, err := r.sensitiveComplaint(ctx, config, &spec); err != nil {
		return Spec{}, err
	} else if !ok {
		// The complaint names bindings, connectors and tools of server-side configs: only the
		// log has it. The model, whose words the end user reads, is told only that the tool
		// failed (harness.ToolFailure).
		r.manager.logger.Warn("a delegation was refused: the agent and its children break the sensitive connector rule",
			"config", r.spec.ConfigID, "tool", call.Name, "complaint", message)
		return Spec{}, fmt.Errorf("%s was not run: the agents it works with together read private data and can send data out", call.Name)
	}
	return spec, nil
}

// inherit gives a child's spec what every child takes from its parent.
func (r *childRunner) inherit(spec *Spec, child store.ChildAgent) {
	spec.CustomerID = r.spec.CustomerID
	// The child's session gets the same permission check as its parent's. Without it, a device could
	// use a feature through the child that it may not use itself.
	spec.Caller, spec.CallerKind, spec.Origin, spec.personKind = r.spec.Caller, r.spec.CallerKind, r.spec.Origin, r.spec.personKind
	// What the parent's conversation is, as the router opened it, goes on to the child: a child of a
	// thread everyone writes in, or of a conversation open to its members, is as shared as its
	// parent, so it attaches no one person's connection. Dispatched and HandedOutBy only mark the
	// child as the same hand-out as its parent; nothing reads them for a child today.
	spec.Thread, spec.MembersShared, spec.Dispatched, spec.HandedOutBy = r.spec.Thread, r.spec.MembersShared, r.spec.Dispatched, r.spec.HandedOutBy
	spec.MaxToolRounds = child.MaxToolRounds
	// The child is told what was said to its parent, so it is held to the parent's data rules as
	// well as its own.
	spec.LLMDataPolicy = spec.LLMDataPolicy.Stricter(r.spec.LLMDataPolicy)
	spec.HIPAA = spec.HIPAA || r.spec.HIPAA
	// The parent's cost labels go on the child's requests too, so its spend is counted
	// where the parent's is.
	if len(r.spec.Tags) > 0 {
		tags := routing.Tags{}
		maps.Copy(tags, spec.Tags)
		maps.Copy(tags, r.spec.Tags)
		spec.Tags = tags
	}
}

// policyGeography is the geography the parent's routing policy keeps its work in, empty for none.
// A parent config deleted since the session opened follows its app's policy.
func (r *childRunner) policyGeography(ctx context.Context) (string, error) {
	apps := r.manager.options.Store.Apps
	policy, err := apps.RoutingPolicy(ctx, r.spec.CustomerID, r.spec.ConfigID)
	if errors.Is(err, store.ErrNoAgentConfig) {
		policy, err = apps.RoutingPolicy(ctx, r.spec.CustomerID, "")
	}
	return policy.Residency(), err
}

// sensitiveComplaint is sensitive.GraphComplaint over the parent as it runs, called and every
// other child the parent offers as the store holds it now: a stored graph may break the rule,
// having been saved before the rule held across agents or changed since, as a child can be.
// The parent's bindings are weighed on the connections they are open on. opens is the spec
// called's session opens with: it gets the connections the check implied for called.
func (r *childRunner) sensitiveComplaint(ctx context.Context, called store.AgentConfig, opens *Spec) (string, bool, error) {
	message, ok, reads, err := r.graphComplaint(ctx, &called, nil)
	if err != nil {
		return "", false, err
	}
	opens.weighed = reads.impliedFor(called)
	return message, ok, nil
}

// loginComplaint refuses a login that would open the parent's binding alias on connectionID
// when the parent and every child it offers would then break the sensitive rule, since a child's
// answer may already be in the conversation. A graph that breaks the rule with the binding at
// the latest revision is refused at each delegation, so the login, which changes nothing there, opens.
func (r *childRunner) loginComplaint(ctx context.Context, alias, connectionID string) error {
	if _, ok, _, err := r.graphComplaint(ctx, nil, nil); err != nil || !ok {
		return err
	}
	message, ok, _, err := r.graphComplaint(ctx, nil, map[string]string{alias: connectionID})
	if err != nil {
		return err
	}
	if !ok {
		return stack.Wrap(connectorSetup(errors.New(message)))
	}
	return nil
}

// graphComplaint is sensitive.GraphComplaint over the parent, called (when not nil) and every
// other child the parent offers. The parent's bindings are weighed on the connections they are
// open on, and those in login on the connection a login opens them on.
func (r *childRunner) graphComplaint(ctx context.Context, called *store.AgentConfig, login map[string]string) (string, bool, *connectorReads, error) {
	configs := []store.AgentConfig{{
		ID: r.spec.ConfigID, Name: r.spec.AgentName, Connectors: r.spec.ConnectorBindings,
		Sandbox: store.AgentSandbox{Provider: r.spec.Sandbox, Options: r.spec.SandboxOptions},
	}}
	read := map[string]bool{}
	if called != nil {
		configs = append(configs, *called)
		read[called.Name] = true
	}
	for _, child := range r.spec.Agents {
		// An inline child has only tools of its parent's, which is weighed already.
		if _, offered := r.children[child.Tool]; !offered || child.Config == "" || read[child.Config] {
			continue
		}
		read[child.Config] = true
		config, err := r.manager.options.Store.AgentConfigs.GetByName(ctx, r.spec.CustomerID, child.Config)
		// A child deleted since runs nothing, as its own call says.
		if errors.Is(err, store.ErrNoAgentConfig) {
			continue
		}
		if err != nil {
			return "", false, nil, err
		}
		configs = append(configs, config)
	}
	held := r.held.of(r.spec.ConnectorBindings)
	selected := maps.Clone(held)
	maps.Copy(selected, login)
	reads := r.manager.connectorReads(r.spec, r.manager.options.Store.ConnectorDefinitions, nil, selected)
	reads.held = held
	message, ok, err := sensitive.GraphComplaint(ctx, reads, r.spec.CustomerID, configs)
	return message, ok, reads, err
}

// childEnded is a child given up on before it answered.
func childEnded(tool string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return endedError{message: tool + " did not finish in the time it had", cause: err}
	}
	return endedError{message: tool + " was stopped before it finished", cause: err}
}

// endedError says for the tool call's line how the child ended and keeps why, so the line names
// a timeout or a cancellation rather than a plain error. The model is told only that the tool
// failed (harness.ToolFailure).
type endedError struct {
	message string
	cause   error
}

func (e endedError) Error() string { return e.message }

func (e endedError) Unwrap() error { return e.cause }
