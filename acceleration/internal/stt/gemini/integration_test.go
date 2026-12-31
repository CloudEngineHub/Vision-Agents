//go:build integration

package gemini

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt/sttsuite"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

// GeminiIntegrationSuite inherits what every provider owes a call from sttsuite, once for
// each live model routed, and adds the two options of this one that only the server can
// answer for.
type GeminiIntegrationSuite struct {
	sttsuite.Suite
	model string
	// host is the Google Cloud host the model is reached on, empty for the Gemini API.
	host string
}

// vertexHosts are the Google Cloud hosts router.yaml names.
var vertexHosts = map[string]string{
	"us": "https://aiplatform.us.rep.googleapis.com",
	"eu": "https://aiplatform.eu.rep.googleapis.com",
}

// TestGeminiOnVertexIntegrationSuite holds the same models to the same promises on Google Cloud.
func TestGeminiOnVertexIntegrationSuite(t *testing.T) {
	for location, host := range vertexHosts {
		for _, model := range []string{"gemini-transcribe-live-1", "gemini-3.5-transcribe-live"} {
			t.Run(location+"/"+model, func(t *testing.T) {
				suite.Run(t, &GeminiIntegrationSuite{model: model, host: host, Suite: sttsuite.Suite{
					New: func() stt.STT {
						endpoint, err := vertex.New(host)
						require.NoError(t, err)
						provider, err := New(Options{Model: model, Vertex: endpoint})
						require.NoError(t, err)
						return provider
					},
					Requires: []string{"VERTEX_PROJECT_ID"},
					// The first words came after 0.8 to 2.9 seconds over 24 turns heard from Europe.
					MaxToFirstWords: 3500 * time.Millisecond,
					SettlesOnClose:  true,
					ClockFixture:    "saturday_seven_thirty.wav",
				}})
			})
		}
	}
}

func TestGeminiIntegrationSuite(t *testing.T) {
	for _, model := range []string{"gemini-transcribe-live-1", "gemini-3.5-transcribe-live"} {
		t.Run(model, func(t *testing.T) {
			suite.Run(t, &GeminiIntegrationSuite{model: model, Suite: sttsuite.Suite{
				New: func() stt.STT {
					provider, err := New(Options{Model: model})
					require.NoError(t, err)
					return provider
				},
				Requires: []string{apiKeyEnvVar},
				// Ending the audio stream makes the server transcribe what it is still holding.
				SettlesOnClose: true,
				ClockFixture:   "saturday_seven_thirty.wav",
			}})
		})
	}
}

// TestAKeytermIsSpelledTheWayItWasGiven exercises the custom vocabulary, which is where
// keyterms go. "Mia" is a name the model is free to hear as Mya or Maya.
func (s *GeminiIntegrationSuite) TestAKeytermIsSpelledTheWayItWasGiven() {
	provider := s.started(Options{Keyterms: []string{"Mia"}})
	defer s.Hangup(provider)

	s.Contains(s.SettledText(provider), "Mia")
}

// TestEitherTranscriptionModeIsAcceptedAndStillWritesTheWordsDown covers the mode
// reaching the server at all: a field it did not recognise would be rejected in the setup
// exchange rather than ignored. What each mode does with filler and false starts is the
// model's business; that the words themselves survive either one is ours.
func (s *GeminiIntegrationSuite) TestEitherTranscriptionModeIsAcceptedAndStillWritesTheWordsDown() {
	for _, mode := range []TranscriptionMode{ModeVerbatim, ModeSmart} {
		s.Run(string(mode), func() {
			provider := s.started(Options{Mode: mode})
			defer s.Hangup(provider)

			s.RequireAccurate(s.SettledText(provider))
		})
	}
}

// started opens a provider with options of its own, for the tests that are about those
// options rather than about a plain call.
func (s *GeminiIntegrationSuite) started(options Options) *STT {
	if options.Model == "" {
		options.Model = s.model
	}
	if s.host != "" {
		endpoint, err := vertex.New(s.host)
		s.Require().NoError(err)
		options.Vertex = endpoint
	}
	provider, err := New(options)
	s.Require().NoError(err)
	s.Start(provider)
	return provider
}
