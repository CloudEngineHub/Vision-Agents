//go:build integration

package muse

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/stssuite"
)

// MuseIntegrationSuite holds Meta's voice to what every speech-to-speech provider owes a call.
// It takes no typed turn, so the suite's prompt and tool tests skip, and the ones below drive
// both through Prompt instead, the way a greeting or a delegated request reaches it.
type MuseIntegrationSuite struct {
	stssuite.Suite
}

func TestMuseIntegrationSuite(t *testing.T) {
	suite.Run(t, &MuseIntegrationSuite{Suite: stssuite.Suite{
		New: func(ask stssuite.Ask) sts.STS {
			provider, err := New(Options{Instructions: ask.Instructions, Tools: ask.Tools})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// weather is a function the backend model should reach for when asked about the weather.
var weather = llm.Tool{
	Name:        "get_weather",
	Description: "Get the current weather in a city.",
	Parameters: map[string]any{
		"type":       "object",
		"properties": map[string]any{"city": map[string]any{"type": "string", "description": "The city to look up."}},
		"required":   []string{"city"},
	},
}

const briefly = "You are a helpful assistant on a phone call. Answer in one short sentence."

func (s *MuseIntegrationSuite) TestAPromptMakesTheModelSpeakUnasked() {
	provider := s.Started(stssuite.Ask{Instructions: briefly})
	defer s.Hangup(provider)

	s.Require().NoError(provider.Prompt("Greet the caller warmly in one sentence."))
	reply := s.Settled(provider)
	s.NotEmpty(reply.Chunks, "the model should have greeted the caller")
	s.False(reply.Complete.Interrupted)
	s.Zero(reply.Complete.TimeToFirstByteMs, "nobody was waiting for a prompted reply")
}

// TestALongPromptIsActedOnWhole: a prompt too long for one of Meta's instructions goes up as
// several, and the model uses a fact from the first of them and one from the last.
func (s *MuseIntegrationSuite) TestALongPromptIsActedOnWhole() {
	provider := s.Started(stssuite.Ask{Instructions: briefly})
	defer s.Hangup(provider)

	policy := strings.Repeat("The clinic is open on weekdays, the parking lot is behind the building, and patients "+
		"bring a photo identification card and their insurance details to every visit. ", 14)
	s.Require().NoError(provider.Prompt("The caller's name is Priya. " + policy +
		"The caller's appointment is on Thursday. Greet the caller by name and confirm the day of their appointment."))
	var said strings.Builder
	for _, piece := range s.Spoken(provider).Said {
		said.WriteString(piece.Text)
	}
	heard := strings.ToLower(said.String())
	s.Contains(heard, "priya", "the name was in the first instruction")
	s.Contains(heard, "thursday", "the day was in the last instruction")
}

// TestAToolCallIsAnsweredAndTheBackendIsBilled: the voice hands a weather question to the
// backend model, which calls the tool; its answer is spoken, and each step of the backend is
// reported as a row of the meta text model that ran it.
func (s *MuseIntegrationSuite) TestAToolCallIsAnsweredAndTheBackendIsBilled() {
	provider := s.Started(stssuite.Ask{Instructions: briefly, Tools: []llm.Tool{weather}})
	defer s.Hangup(provider)

	s.Require().NoError(provider.Prompt("The caller asked: what is the weather in Paris right now? Look it up."))
	asked := s.Asked(provider)
	s.Require().NotEmpty(asked.ToolCalls)
	call := asked.ToolCalls[0]
	s.Equal(weather.Name, call.Name)
	s.Contains(strings.ToLower(call.Arguments), "paris")

	s.Require().NoError(provider.Answer(call.CallID, `{"forecast":"sunny","temperature_c":21}`, nil))
	var said strings.Builder
	var backend []sts.BackendUsage
	s.Collect(provider, func(event sts.Event) bool {
		switch typed := event.(type) {
		case sts.BackendUsage:
			backend = append(backend, typed)
		case sts.OutputTranscript:
			said.WriteString(typed.Text)
		}
		heard := strings.ToLower(said.String())
		return len(backend) >= 2 && (strings.Contains(heard, "21") || strings.Contains(heard, "twenty"))
	})

	s.Require().Len(backend, 2, "the step that called the tool and the step that answered")
	s.NotEqual(backend[0].ResponseID, backend[1].ResponseID, "each step is a row of its own")
	for _, used := range backend {
		s.Equal(BackendProvider, used.Provider)
		s.Equal(DefaultBackend, used.Model)
		s.Positive(used.Usage.InputTokens)
		s.Positive(used.Usage.OutputTokens)
	}
}

// TestAVoiceMetaDoesNotHaveIsRefused: Meta speaks an unknown voice id as jade without a word,
// so the session is refused rather than opened in a voice nobody asked for.
func (s *MuseIntegrationSuite) TestAVoiceMetaDoesNotHaveIsRefused() {
	provider, err := New(Options{Voice: "no-such-voice"})
	s.Require().NoError(err)
	err = provider.Start(s.T().Context())
	s.Require().Error(err)
	s.Contains(err.Error(), `no voice "no-such-voice"`)
}

func (s *MuseIntegrationSuite) TestAVoiceMetaHasIsSpoken() {
	provider, err := New(Options{Voice: "rain", Instructions: briefly})
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)
	s.Equal("rain", provider.Voice())
}

func (s *MuseIntegrationSuite) TestAKeyMetaRefusesFailsTheStart() {
	provider, err := New(Options{APIKey: "not-a-key"})
	s.Require().NoError(err)
	err = provider.Start(context.WithoutCancel(s.T().Context()))
	s.Require().Error(err)
	s.Contains(err.Error(), "invalid_api_key")
}
