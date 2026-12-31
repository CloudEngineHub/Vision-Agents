package session

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

type CallerToolsLimitSuite struct {
	suite.Suite
}

func TestCallerToolsLimitSuite(t *testing.T) {
	suite.Run(t, new(CallerToolsLimitSuite))
}

// nestedJSON builds an object or array value of the given nesting depth.
func nestedJSON(depth int, arrays bool) any {
	if depth == 1 {
		return map[string]any{}
	}
	if arrays {
		return []any{nestedJSON(depth-1, arrays)}
	}
	return map[string]any{"a": nestedJSON(depth-1, arrays)}
}

// paramsOfBytes returns a JSON object whose unescaped encoding is exactBytes long (must be >= 8).
func paramsOfBytes(exactBytes int) map[string]any {
	// {"a":"<x>"} is 8 bytes plus the string value.
	return map[string]any{"a": strings.Repeat("x", exactBytes-8)}
}

func (s *CallerToolsLimitSuite) TestNormalToolsPassValidation() {
	tools := []harness.Tool{
		{
			Name:        "lookup_order",
			Description: "Find an order by its number.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"order_id": map[string]any{"type": "string"},
				},
			},
		},
	}

	s.NoError(CheckCallerTools(tools))
}

func (s *CallerToolsLimitSuite) TestTooManyToolsAreRefused() {
	tools := make([]harness.Tool, MaxCallerTools)
	for i := range tools {
		tools[i] = harness.Tool{Name: fmt.Sprintf("tool_%d", i), Description: "ok"}
	}
	s.NoError(CheckCallerTools(tools))

	tools = append(tools, harness.Tool{Name: "tool_over", Description: "ok"})
	err := CheckCallerTools(tools)
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools", limit.Field)
	s.Equal(fmt.Sprintf("must have %d items or fewer", MaxCallerTools), limit.Reason)
}

func (s *CallerToolsLimitSuite) TestOversizedDescriptionIsRefused() {
	s.NoError(CheckCallerTools([]harness.Tool{{Name: "t", Description: strings.Repeat("a", MaxCallerToolDescription)}}))
	s.NoError(CheckCallerTools([]harness.Tool{{Name: "t", Description: strings.Repeat("é", MaxCallerToolDescription)}}))

	err := CheckCallerTools([]harness.Tool{{Name: "t", Description: strings.Repeat("a", MaxCallerToolDescription+1)}})
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].description", limit.Field)
	s.Equal(fmt.Sprintf("must have %d characters or fewer", MaxCallerToolDescription), limit.Reason)
}

func (s *CallerToolsLimitSuite) TestOversizedParametersAreRefused() {
	s.NoError(CheckCallerTools([]harness.Tool{{
		Name: "t", Description: "ok", Parameters: paramsOfBytes(MaxCallerToolParametersBytes),
	}}))

	// Angle brackets and ampersands count as one byte each rather than six-byte HTML escapes.
	escapedChars := strings.Repeat("<>&", MaxCallerToolParametersBytes/3+1)[:MaxCallerToolParametersBytes-8]
	s.NoError(CheckCallerTools([]harness.Tool{{
		Name: "t", Description: "ok", Parameters: map[string]any{"a": escapedChars},
	}}))

	err := CheckCallerTools([]harness.Tool{{
		Name: "t", Description: "ok", Parameters: paramsOfBytes(MaxCallerToolParametersBytes + 1),
	}})
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].parameters", limit.Field)
	s.Equal(fmt.Sprintf("must be %d bytes or less as JSON", MaxCallerToolParametersBytes), limit.Reason)
}

func (s *CallerToolsLimitSuite) TestDeeplyNestedParametersAreRefused() {
	for _, arrays := range []bool{false, true} {
		s.NoError(CheckCallerTools([]harness.Tool{{
			Name: "t", Description: "ok", Parameters: map[string]any{"a": nestedJSON(MaxCallerToolParametersDepth-1, arrays)},
		}}))

		err := CheckCallerTools([]harness.Tool{{
			Name: "t", Description: "ok", Parameters: map[string]any{"a": nestedJSON(MaxCallerToolParametersDepth, arrays)},
		}})
		limit, ok := errors.AsType[*CallerToolsLimitError](err)
		s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
		s.Equal("tools[0].parameters", limit.Field)
		s.Equal(fmt.Sprintf("must have %d levels or fewer", MaxCallerToolParametersDepth), limit.Reason)
	}
}

func (s *CallerToolsLimitSuite) TestCumulativeToolBytesExceedingLimitAreRefused() {
	// Four tools at 16 KiB of parameters each fit within 64 KiB once names and descriptions fit.
	eachParams := 16000
	var tools []harness.Tool
	used := 0
	for i := range 4 {
		name := fmt.Sprintf("t%d", i)
		desc := "ok"
		tools = append(tools, harness.Tool{Name: name, Description: desc, Parameters: paramsOfBytes(eachParams)})
		used += len(name) + len(desc) + eachParams
	}
	remaining := MaxCallerToolsBytes - used
	// Add a fifth tool that lands right on the limit.
	fitName, fitDesc := "last", "ok"
	fitParams := remaining - len(fitName) - len(fitDesc)
	atLimit := append(tools, harness.Tool{Name: fitName, Description: fitDesc, Parameters: paramsOfBytes(fitParams)})
	s.NoError(CheckCallerTools(atLimit))

	overLimit := append(tools, harness.Tool{Name: fitName, Description: fitDesc, Parameters: paramsOfBytes(fitParams + 1)})
	err := CheckCallerTools(overLimit)
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools", limit.Field)
	s.Equal(fmt.Sprintf("must be %d bytes or less in total", MaxCallerToolsBytes), limit.Reason)
}

func (s *CallerToolsLimitSuite) TestSpecNormalizeEnforcesCallerToolLimitsForDevices() {
	spec := Spec{
		Origin:     OriginDevice,
		CustomerID: "acme",
		Text:       true,
		Incognito:  true,
		Tools: []harness.Tool{{
			Name:        "big",
			Description: "ok",
			Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 1),
		}},
	}

	err := spec.Normalize()
	s.Require().Error(err)
	s.True(errors.Is(err, routing.ErrRequest), "expected routing.ErrRequest, got %v", err)
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].parameters", limit.Field)
}

func (s *CallerToolsLimitSuite) TestSpecNormalizeAllowsOversizedToolsForBackend() {
	tools := make([]harness.Tool, MaxCallerTools+1)
	for i := range tools {
		tools[i] = harness.Tool{
			Name:        fmt.Sprintf("server_tool_%d", i),
			Description: strings.Repeat("d", MaxCallerToolDescription+100),
			Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 100),
		}
	}
	spec := Spec{
		Origin:     OriginBackend,
		CustomerID: "acme",
		Text:       true,
		Incognito:  true,
		Tools:      tools,
	}

	s.NoError(spec.Normalize())
}

func (s *CallerToolsLimitSuite) TestNormalizeAllowsOversizedStoredToolsWhenReopened() {
	spec := Spec{
		Origin:              OriginDevice,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		ConversationID:      "conv-1",
		Reopened:            time.Now().UTC(),
		Tools: []harness.Tool{{
			Name:        "big",
			Description: "ok",
			Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 1),
		}},
	}

	s.NoError(spec.Normalize())
}

func (s *CallerToolsLimitSuite) TestNormalizeAllowsOversizedStoredToolsWhenForked() {
	spec := Spec{
		Origin:              OriginDevice,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		ConversationID:      "conv-2",
		ForkedFrom:          "parent-session",
		Tools: []harness.Tool{{
			Name:        "big",
			Description: "ok",
			Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 1),
		}},
	}

	s.NoError(spec.Normalize())
}

func (s *SessionSuite) TestABackendSessionCanDeclareAndAddOversizedTools() {
	s.manages()
	largeDescription := strings.Repeat("d", MaxCallerToolDescription+500)
	largeTools := make([]harness.Tool, 5)
	for i := range largeTools {
		largeTools[i] = harness.Tool{
			Name:        fmt.Sprintf("srv_%d", i),
			Description: largeDescription,
			Parameters:  paramsOfBytes(14 << 10),
		}
	}
	running, err := s.manager.Create(s.ctx, Spec{
		Origin:     OriginBackend,
		CustomerID: "acme",
		Text:       true,
		LLMTarget:  "en-low-latency",
		Tools:      largeTools,
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	s.NoError(running.AddTools(s.ctx, []harness.Tool{{
		Name:        "srv_added",
		Description: largeDescription,
		Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 100),
	}}))
}

func (s *SessionSuite) TestADeviceSessionRefusesOversizedToolsOnCreateAndAddTools() {
	s.manages()
	_, err := s.manager.Create(s.ctx, Spec{
		Origin:     OriginDevice,
		CustomerID: "acme",
		Text:       true,
		LLMTarget:  "en-low-latency",
		Tools: []harness.Tool{{
			Name:        "dev_big",
			Description: strings.Repeat("a", MaxCallerToolDescription+1),
		}},
	})
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].description", limit.Field)

	running, err := s.manager.Create(s.ctx, Spec{
		Origin:     OriginDevice,
		CustomerID: "acme",
		Text:       true,
		LLMTarget:  "en-low-latency",
		Tools: []harness.Tool{
			{Name: "existing_0", Description: "ok", Parameters: paramsOfBytes(15 << 10)},
			{Name: "existing_1", Description: "ok", Parameters: paramsOfBytes(15 << 10)},
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	// An oversized incoming tool reports its own index (tools[0]), not shifted behind existing tools.
	err = running.AddTools(s.ctx, []harness.Tool{{
		Name:        "incoming_big",
		Description: strings.Repeat("b", MaxCallerToolDescription+1),
	}})
	limit, ok = errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].description", limit.Field)

	// Cumulative bytes across existing and added tools are still refused.
	err = running.AddTools(s.ctx, []harness.Tool{
		{Name: "chunk_2", Description: "ok", Parameters: paramsOfBytes(15 << 10)},
		{Name: "chunk_3", Description: "ok", Parameters: paramsOfBytes(15 << 10)},
		{Name: "chunk_4", Description: "ok", Parameters: paramsOfBytes(10 << 10)},
	})
	limit, ok = errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools", limit.Field)
}

func (s *SessionSuite) TestAForkedPreCapDeviceSessionCanAddSmallToolsWithinTotals() {
	s.manages()
	running, err := s.manager.Create(s.ctx, Spec{
		Origin:     OriginDevice,
		CustomerID: "acme",
		Text:       true,
		LLMTarget:  "en-low-latency",
		ForkedFrom: "parent-session",
		Tools: []harness.Tool{{
			Name:        "legacy_big_params",
			Description: strings.Repeat("a", MaxCallerToolDescription+500),
			Parameters:  paramsOfBytes(MaxCallerToolParametersBytes + 500),
		}},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	// Adding a small tool stays within cumulative count and total bytes and does not blame
	// the pre-cap stored tool's description or parameters.
	s.NoError(running.AddTools(s.ctx, []harness.Tool{{
		Name:        "small_new_tool",
		Description: "fits fine",
	}}))
}

func (s *SessionSuite) TestAScheduledRunCarryingADeviceSessionStillCapsAddTools() {
	s.manages()
	running, err := s.manager.Create(s.ctx, Spec{
		Origin:     OriginScheduledRun,
		CallerKind: auth.KindAuthenticated,
		CustomerID: "acme",
		Text:       true,
		LLMTarget:  "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })

	err = running.AddTools(s.ctx, []harness.Tool{{
		Name:        "oversized_after_carryon",
		Description: strings.Repeat("x", MaxCallerToolDescription+1),
	}})
	limit, ok := errors.AsType[*CallerToolsLimitError](err)
	s.Require().True(ok, "expected CallerToolsLimitError, got %v", err)
	s.Equal("tools[0].description", limit.Field)
}
