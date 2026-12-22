//go:build integration

package nvidia

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel/decisionmodelsuite"
)

// NvidiaIntegrationSuite asks NVIDIA Nemotron 3.5 Decision 8B directly.
type NvidiaIntegrationSuite struct {
	decisionmodelsuite.Suite
}

func TestNvidiaIntegrationSuite(t *testing.T) {
	suite.Run(t, &NvidiaIntegrationSuite{Suite: decisionmodelsuite.Suite{
		New: func() decisionmodel.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}
