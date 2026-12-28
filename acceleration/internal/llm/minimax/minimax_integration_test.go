//go:build integration

package minimax

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmsuite"
	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// apiKeyVar returns whichever configured MiniMax credential variable is present, falling
// back to the canonical name so llmsuite skips with a clear message when neither is set.
func apiKeyVar() string {
	for _, name := range apiKeyEnvVars {
		if os.Getenv(name) != "" {
			return name
		}
	}
	return apiKeyEnvVars[0]
}

// MiniMaxIntegrationSuite runs every routed MiniMax model through the shared LLM suite plus
// a reasoning check that triggers adaptive thinking reliably.
type MiniMaxIntegrationSuite struct {
	llmsuite.Suite
}

func TestMiniMaxIntegrationSuite(t *testing.T) {
	for _, model := range []string{"MiniMax-M3.1-Flash", "MiniMax-M4"} {
		t.Run(model, func(t *testing.T) {
			suite.Run(t, &MiniMaxIntegrationSuite{Suite: llmsuite.Suite{
				New: func() llm.LLM {
					provider, err := New(Options{Model: model})
					require.NoError(t, err)
					return provider
				},
				Requires: []string{apiKeyVar()},
				// Thinking shares the output budget, and M3.1 Flash occasionally spends
				// more than the 512-token default before a one-word answer.
				MaxOutputTokens: 2048,
			}})
		})
	}
}

func (s *MiniMaxIntegrationSuite) TestAdaptiveThinkingStreamsReasoningAheadOfTheAnswer() {
	complete, events := s.Ask(llm.ResponseParams{
		Input:           []llm.Message{{Role: llm.User, Content: "Compute 347 * 529. Reply with only the final integer."}},
		Reasoning:       llm.ReasoningParams{Effort: "high"},
		MaxOutputTokens: 2048,
	})

	var thinking strings.Builder
	var answered bool
	for _, event := range events {
		switch typed := event.(type) {
		case llm.ReasoningTextDelta:
			s.False(answered, "reasoning arrives before the answer")
			thinking.WriteString(typed.Delta)
		case llm.OutputTextDelta:
			answered = true
		}
	}
	s.NotEmpty(thinking.String(), "multi-digit multiplication at high effort should trigger adaptive thinking")
	s.Contains(strings.ReplaceAll(complete.OutputText, ",", ""), "183563")
	s.Positive(complete.Usage.OutputTokensDetails.ReasoningTokens)
	s.LessOrEqual(complete.Usage.OutputTokensDetails.ReasoningTokens, complete.Usage.OutputTokens,
		"reasoning is part of output, not billed on top of it")
}
