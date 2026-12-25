package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

type InlineAgentsSuite struct {
	suite.Suite
}

func TestInlineAgentsSuite(t *testing.T) {
	suite.Run(t, new(InlineAgentsSuite))
}

// The harness drops a call to a tool that was not offered. The runner holds the parent's every
// tool, so it refuses one too.
func (s *InlineAgentsSuite) TestAToolTheSubagentWasNotGivenNeverReachesTheParentsRunner() {
	reached := false
	tools := &parentTools{tools: []harness.Tool{{Name: "search_docs"}}, next: runnerFunc(func() { reached = true })}

	_, err := tools.Run(context.Background(), llm.ToolCall{ID: "call-0", Name: "refund"})

	s.EqualError(err, "there is no tool called refund")
	s.False(reached)
}

type runnerFunc func()

func (f runnerFunc) Run(context.Context, llm.ToolCall) ([]llm.ContentPart, error) {
	f()
	return nil, nil
}
