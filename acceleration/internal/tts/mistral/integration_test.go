//go:build integration

package mistral

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/ttssuite"
)

type MistralIntegrationSuite struct {
	ttssuite.Suite
}

func TestMistralIntegrationSuite(t *testing.T) {
	suite.Run(t, &MistralIntegrationSuite{Suite: ttssuite.Suite{
		New: func() ttssuite.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires:           []string{"MISTRAL_API_KEY"},
		Interruptible:      true,
		MaxTimeToFirstByte: 2_000,
		Timeout:            time.Minute,
	}})
}
