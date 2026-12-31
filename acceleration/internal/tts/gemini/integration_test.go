//go:build integration

package gemini

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/ttssuite"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

type GeminiIntegrationSuite struct {
	ttssuite.Suite
	model string
	// host is the Google Cloud host the model is reached on, empty for the Gemini API.
	host string
}

// TestGeminiOnVertexIntegrationSuite holds the same voices to the same promises on Google Cloud.
func TestGeminiOnVertexIntegrationSuite(t *testing.T) {
	for location, host := range map[string]string{
		"us": "https://aiplatform.us.rep.googleapis.com",
		"eu": "https://aiplatform.eu.rep.googleapis.com",
	} {
		for _, model := range []string{"gemini-3.8-flash-tts", "gemini-3.8-flash-lite-tts"} {
			t.Run(location+"/"+model, func(t *testing.T) {
				suite.Run(t, &GeminiIntegrationSuite{model: model, host: host, Suite: ttssuite.Suite{
					New: func() ttssuite.Provider {
						endpoint, err := vertex.New(host)
						require.NoError(t, err)
						provider, err := New(Options{Model: model, Vertex: endpoint})
						require.NoError(t, err)
						return provider
					},
					Requires:           []string{"VERTEX_PROJECT_ID"},
					MaxTimeToFirstByte: 2_500,
					Interruptible:      true,
					Timeout:            90 * time.Second,
				}})
			})
		}
	}
}

func TestGeminiIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: ttssuite.Suite{
		New: func() ttssuite.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{"GOOGLE_API_KEY"},
		// A whole sentence goes up per request, so this is the wait before the model has
		// begun speaking it rather than a socket's first flush. It measures about a second.
		MaxTimeToFirstByte: 2_500,
		Interruptible:      true,
		Timeout:            90 * time.Second,
	}})
}

func TestGeminiFlashLiteIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{model: "gemini-3.8-flash-lite-tts", Suite: ttssuite.Suite{
		New: func() ttssuite.Provider {
			provider, err := New(Options{Model: "gemini-3.8-flash-lite-tts"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{"GOOGLE_API_KEY"},
		// Still a request per sentence, but it measures about half a second.
		MaxTimeToFirstByte: 1_500,
		Interruptible:      true,
		Timeout:            90 * time.Second,
	}})
}

// TestSpeaksInTheVoiceAndLanguageAskedFor is the one option worth a live request: the
// server refuses a voice it does not know, so a request that comes back as speech is one
// whose voice and language it accepted.
func (s *GeminiIntegrationSuite) TestSpeaksInTheVoiceAndLanguageAskedFor() {
	options := Options{Model: s.model, Voice: "Kore", Language: "en-US"}
	if s.host != "" {
		endpoint, err := vertex.New(s.host)
		s.Require().NoError(err)
		options.Vertex = endpoint
	}
	provider, err := New(options)
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)

	complete, chunks := s.Say(provider, tts.Request{Text: ttssuite.Sentence, Final: true})

	s.Require().NotEmpty(chunks)
	s.Greater(complete.AudioDurationMs, 2_000.0)
	s.False(complete.Interrupted)

	complete, chunks = s.Say(provider, tts.Request{Text: "Bonjour, comment allez-vous aujourd'hui ?", Voice: "Puck", Language: "fr", Final: true})

	s.Require().NotEmpty(chunks)
	s.Greater(complete.AudioDurationMs, 1_000.0)
	s.False(complete.Interrupted)
}
