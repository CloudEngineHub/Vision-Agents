//go:build integration

package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel/decisionmodelsuite"
)

// OpenAIIntegrationSuite asks OpenAI's Decisions API (gpt-6-luna) directly.
type OpenAIIntegrationSuite struct {
	decisionmodelsuite.Suite
}

func TestOpenAIIntegrationSuite(t *testing.T) {
	suite.Run(t, &OpenAIIntegrationSuite{Suite: decisionmodelsuite.Suite{
		New: func() decisionmodel.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}
