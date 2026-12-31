//go:build integration

package qwenlive

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/stssuite"
)

// QwenLiveIntegrationSuite inherits what every speech-to-speech provider owes a call.
type QwenLiveIntegrationSuite struct {
	stssuite.Suite
}

func TestQwenLiveIntegrationSuite(t *testing.T) {
	suite.Run(t, &QwenLiveIntegrationSuite{Suite: stssuite.Suite{
		New: func(ask stssuite.Ask) sts.STS {
			provider, err := New(Options{Instructions: ask.Instructions, Tools: ask.Tools})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}
