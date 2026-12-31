package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

const (
	// MaxCallerTools bounds how many tools an end user's device may declare across creation,
	// resume and AddTools, so a device cannot inflate every turn with an unbounded tool list.
	MaxCallerTools = 64
	// MaxCallerToolDescription bounds one device caller tool's description in characters.
	MaxCallerToolDescription = 4096
	// MaxCallerToolParametersBytes bounds one device caller tool's JSON Schema parameters in JSON bytes.
	MaxCallerToolParametersBytes = 16 << 10
	// MaxCallerToolParametersDepth bounds how deeply objects and arrays may nest in one device
	// caller tool's parameters.
	MaxCallerToolParametersDepth = 32
	// MaxCallerToolsBytes bounds the combined byte size of all device caller tools on a session,
	// counting each tool's name, description and JSON-encoded parameters, so a device cannot
	// inflate every model turn by splitting large definitions across tools or AddTools calls.
	MaxCallerToolsBytes = 64 << 10
)

// CallerToolsLimitError reports that caller-declared session tools exceed a count, length,
// size or nesting limit.
type CallerToolsLimitError struct {
	Field  string
	Reason string
}

func (e *CallerToolsLimitError) Error() string {
	return e.Field + " " + e.Reason
}

// ParametersJSONBytes returns the JSON byte length of parameters without HTML escaping, or 0
// when parameters is nil.
func ParametersJSONBytes(parameters map[string]any) (int, error) {
	if parameters == nil {
		return 0, nil
	}
	// The encoder's default writes <, > and & as six bytes, so a schema would count more than it holds.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(parameters); err != nil {
		return 0, stack.Wrap(err)
	}
	return encoded.Len() - 1, nil
}

// ParametersJSONDepth is how many objects and arrays nest in v, the outermost one counting as 1.
func ParametersJSONDepth(v any) int {
	deepest := 0
	switch v := v.(type) {
	case map[string]any:
		for _, child := range v {
			deepest = max(deepest, ParametersJSONDepth(child))
		}
		return deepest + 1
	case []any:
		for _, child := range v {
			deepest = max(deepest, ParametersJSONDepth(child))
		}
		return deepest + 1
	}
	return 0
}

// CheckCallerTools refuses caller-declared tools that exceed the per-session count, description
// length, parameters JSON size and depth, or total session tool size limits.
func CheckCallerTools(tools []harness.Tool) error {
	if len(tools) > MaxCallerTools {
		return stack.Wrap(&CallerToolsLimitError{
			Field:  "tools",
			Reason: fmt.Sprintf("must have %d items or fewer", MaxCallerTools),
		})
	}
	total := 0
	for i, tool := range tools {
		if utf8.RuneCountInString(tool.Description) > MaxCallerToolDescription {
			return stack.Wrap(&CallerToolsLimitError{
				Field:  fmt.Sprintf("tools[%d].description", i),
				Reason: fmt.Sprintf("must have %d characters or fewer", MaxCallerToolDescription),
			})
		}
		paramBytes, err := ParametersJSONBytes(tool.Parameters)
		if err != nil {
			return stack.Wrap(&CallerToolsLimitError{
				Field:  fmt.Sprintf("tools[%d].parameters", i),
				Reason: "must be valid JSON",
			})
		}
		if paramBytes > MaxCallerToolParametersBytes {
			return stack.Wrap(&CallerToolsLimitError{
				Field:  fmt.Sprintf("tools[%d].parameters", i),
				Reason: fmt.Sprintf("must be %d bytes or less as JSON", MaxCallerToolParametersBytes),
			})
		}
		if tool.Parameters != nil && ParametersJSONDepth(tool.Parameters) > MaxCallerToolParametersDepth {
			return stack.Wrap(&CallerToolsLimitError{
				Field:  fmt.Sprintf("tools[%d].parameters", i),
				Reason: fmt.Sprintf("must have %d levels or fewer", MaxCallerToolParametersDepth),
			})
		}
		total += len(tool.Name) + len(tool.Description) + paramBytes
	}
	if total > MaxCallerToolsBytes {
		return stack.Wrap(&CallerToolsLimitError{
			Field:  "tools",
			Reason: fmt.Sprintf("must be %d bytes or less in total", MaxCallerToolsBytes),
		})
	}
	return nil
}

// checkCallerToolsTotals enforces only the cumulative session-wide count and total byte caps,
// so AddTools can validate existing plus incoming tools without re-blaming per-tool fields on
// pre-cap stored tools that the request did not send.
func checkCallerToolsTotals(tools []harness.Tool) error {
	if len(tools) > MaxCallerTools {
		return stack.Wrap(&CallerToolsLimitError{
			Field:  "tools",
			Reason: fmt.Sprintf("must have %d items or fewer", MaxCallerTools),
		})
	}
	total := 0
	for _, tool := range tools {
		paramBytes, err := ParametersJSONBytes(tool.Parameters)
		if err != nil {
			return stack.Wrap(&CallerToolsLimitError{
				Field:  "tools",
				Reason: "must be valid JSON",
			})
		}
		total += len(tool.Name) + len(tool.Description) + paramBytes
	}
	if total > MaxCallerToolsBytes {
		return stack.Wrap(&CallerToolsLimitError{
			Field:  "tools",
			Reason: fmt.Sprintf("must be %d bytes or less in total", MaxCallerToolsBytes),
		})
	}
	return nil
}

// ErrToolTaken is a tool named as one the session offers that is not its caller's: the
// router's own, a connector's, a worker's or another agent's.
var ErrToolTaken = errors.New("the session already has a tool from another source with the name")

// ErrCallerHasTool is a tool to add that the session's caller already has. A tool is changed
// by removing it first, which waits for its calls, so no call runs half under each.
var ErrCallerHasTool = errors.New("the caller of the session already has the tool")

// ErrNoCallerTool is a tool to withdraw that the session's caller does not have.
var ErrNoCallerTool = errors.New("session: the session's caller has no tool by that name")

// AddTools gives the session's caller more tools while the session runs, as though they had
// been declared when it opened, and their calls go to whoever runs the caller's tools. One
// named as a tool the caller already has is refused (ErrCallerHasTool). It waits for the turn
// in progress and every call in flight to finish (agent.SetTools), and the model is offered
// them from the next turn.
func (s *Session) AddTools(ctx context.Context, tools []harness.Tool) error {
	// s.spec.Origin and s.spec.CallerKind are immutable after creation; read the fields directly
	// instead of copying s.spec by value (whose mutable fields are guarded by s.labelMu). Check
	// DeviceKind(CallerKind) as well as OriginDevice so a scheduled run carrying a device session
	// on (OriginScheduledRun + KindAuthenticated) enforces the same caps when the device calls
	// AddTools.
	device := s.spec.Origin == OriginDevice || DeviceKind(s.spec.CallerKind)
	// Check the incoming tools before waiting for the floor so an oversized request from a
	// device fails at its own index instead of shifting indices behind existing tools.
	if device {
		if err := CheckCallerTools(tools); err != nil {
			return err
		}
	}
	if ungrouped := s.loading.ungrouped(tools, "AddSessionTools"); len(ungrouped) > 0 {
		return stack.Wrap(fmt.Errorf("%w %q", ErrToolNotConfigured, quote.Value(strings.Join(ungrouped, ", "))))
	}
	return s.changeTools(ctx, func(declared []harness.Tool) ([]harness.Tool, error) {
		next := slices.Clone(declared)
		for _, tool := range tools {
			if slices.ContainsFunc(next, named(tool.Name)) {
				return nil, stack.Wrap(fmt.Errorf("%w %q", ErrCallerHasTool, quote.Value(tool.Name)))
			}
			next = append(next, tool)
		}
		if device {
			if err := checkCallerToolsTotals(next); err != nil {
				return nil, err
			}
		}
		return next, nil
	}, func(added map[string]bool) {
		for _, tool := range tools {
			added[tool.Name] = true
		}
	})
}

// RemoveTool withdraws one of the caller's tools. It waits as AddTools does, so once it
// returns no call of the tool is in flight and the model is no longer offered it.
func (s *Session) RemoveTool(ctx context.Context, name string) error {
	return s.changeTools(ctx, func(declared []harness.Tool) ([]harness.Tool, error) {
		at := slices.IndexFunc(declared, named(name))
		if at < 0 {
			return nil, stack.Wrap(fmt.Errorf("%w: %s", ErrNoCallerTool, name))
		}
		return slices.Delete(slices.Clone(declared), at, at+1), nil
	}, func(added map[string]bool) {
		delete(added, name)
	})
}

// changeTools replaces the caller's tools with what change makes of them, and marks which of
// them were added while the session ran. The agent takes them first, so a model that cannot
// change its tools mid-call leaves the session as it was, and the session's own record of
// them changes while the agent holds the floor, so no call is routed by the record before.
func (s *Session) changeTools(ctx context.Context, change func([]harness.Tool) ([]harness.Tool, error), mark func(map[string]bool)) error {
	// Taken as a settings change takes it, so a swap to or from voice builds its agent with
	// the tools this leaves.
	moved, err := s.move(ctx)
	if err != nil {
		return err
	}
	defer moved()
	if s.State() == Ended {
		return stack.Wrap(errors.New("the session ended"))
	}
	next, err := change(s.declaredTools())
	if err != nil {
		return err
	}
	for _, tool := range next {
		if slices.ContainsFunc(s.others(), named(tool.Name)) {
			return stack.Wrap(fmt.Errorf("%w %q", ErrToolTaken, quote.Value(tool.Name)))
		}
	}
	if err := s.current().SetTools(ctx, s.offering(next), func() {
		s.labelMu.Lock()
		s.declare(next)
		if s.addedTools == nil {
			s.addedTools = map[string]bool{}
		}
		mark(s.addedTools)
		s.labelMu.Unlock()
		s.tools.setTimeouts(next)
	}); err != nil {
		return err
	}
	if s.persisted != nil {
		s.persisted.DescribeTools(toolDisplays(next))
	}
	if s.records != nil {
		s.afterRow(func() { s.records.Offered(s.spec.CustomerID, s.id, toolRows(s)) })
	}
	return nil
}

// declaredTools are the caller's own tools as they are now.
func (s *Session) declaredTools() []harness.Tool {
	s.labelMu.Lock()
	defer s.labelMu.Unlock()
	return s.spec.Tools
}

// callerTool reports whether the caller has a tool called name, and whether it was added
// while the session ran (AddTools).
func (s *Session) callerTool(name string) (declared, added bool) {
	s.labelMu.Lock()
	defer s.labelMu.Unlock()
	return slices.ContainsFunc(s.spec.Tools, named(name)), s.addedTools[name]
}

// declare replaces the caller's tools with next, remembering the names of the ones it had and
// the ones it now has (declaredEver). The caller holds labelMu.
func (s *Session) declare(next []harness.Tool) {
	if s.declaredEver == nil {
		s.declaredEver = map[string]bool{}
	}
	for _, tool := range slices.Concat(s.spec.Tools, next) {
		s.declaredEver[tool.Name] = true
	}
	s.spec.Tools = next
}

// devicesTool reports whether the session's end user's device declared a tool called name,
// now or earlier in the session (agent.Options.CallersTool).
func (s *Session) devicesTool(name string) bool {
	s.labelMu.Lock()
	defer s.labelMu.Unlock()
	return s.declaredEver[name] || slices.ContainsFunc(s.spec.Tools, named(name))
}

// offering is everything the session offers with declared as the caller's tools, which go
// first as they did when it opened, each loaded as its group or connector binding says.
func (s *Session) offering(declared []harness.Tool) harness.Tools {
	return s.loading.arrange(slices.Concat(declared, s.others()))
}

// others are the tools the session offers besides its caller's, as they are now.
func (s *Session) others() []harness.Tool {
	s.labelMu.Lock()
	defer s.labelMu.Unlock()
	return s.otherTools
}

// toolPolicy is next with the caller's and the workers' tools that asked to be cancelled by an
// interruption, read when a call is made since both change while the session runs.
func (s *Session) toolPolicy(next func(string) agent.ToolPolicy) func(string) agent.ToolPolicy {
	return func(name string) agent.ToolPolicy {
		if policy := interruptible(slices.Concat(s.declaredTools(), s.others()), next); policy != nil {
			return policy(name)
		}
		if next != nil {
			return next(name)
		}
		return agent.ToolPolicy{}
	}
}

// toolDisplays is how a persistent conversation shows the calls of the caller's tools.
func toolDisplays(tools []harness.Tool) map[string]persistent.ToolDisplay {
	displays := map[string]persistent.ToolDisplay{}
	for _, tool := range tools {
		display := persistent.ToolDisplay{Client: tool.Client}
		if approval := tool.Approval; approval != nil {
			display.Approval = &persistent.ToolApproval{
				Title: tool.ApprovalTitle(), Message: approval.Message, ReasonArgument: approval.ReasonArgument,
				AllowTitle: approval.AllowTitle, DeclineTitle: approval.DeclineTitle,
			}
		}
		displays[tool.Name] = display
	}
	return displays
}

func named(name string) func(harness.Tool) bool {
	return func(tool harness.Tool) bool { return tool.Name == name }
}
