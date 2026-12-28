package minimax

import (
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/stretchr/testify/suite"
)

type MiniMaxSuite struct {
	suite.Suite
}

func TestMiniMaxSuite(t *testing.T) {
	suite.Run(t, new(MiniMaxSuite))
}

func (s *MiniMaxSuite) SetupTest() {
	for _, name := range apiKeyEnvVars {
		s.T().Setenv(name, "")
	}
	s.T().Setenv(baseURLEnvVar, "")
}

func (s *MiniMaxSuite) TestCredentialsComeFromEitherVariable() {
	_, err := New(Options{})
	s.ErrorContains(err, "MINIMAX_API_KEY is required")

	s.T().Setenv("MINIMAX", "from-env")
	provider, err := New(Options{})
	s.Require().NoError(err)
	s.Equal(ProviderName, provider.Provider())
	s.Equal(defaultModel, provider.Model())
}

func (s *MiniMaxSuite) TestItAlwaysThinksAtLowUnlessTold() {
	provider, err := New(Options{APIKey: "k"})
	s.Require().NoError(err)

	model := provider.Capabilities()
	s.False(model.StreamsReasoning, "adaptive thinking may omit reasoning on simple turns")
	s.Equal("low", model.DefaultEffort)
	s.Equal(map[string]any{"reasoning_effort": "low", "temperature": temperature},
		requestFields("low")(llm.ResponseParams{}, ""))
}

func (s *MiniMaxSuite) TestARequestedEffortAndTemperatureWin() {
	zero := 0.0
	s.Equal(map[string]any{"reasoning_effort": "medium"},
		requestFields("low")(llm.ResponseParams{Temperature: &zero}, "medium"))
}

func (s *MiniMaxSuite) TestMiniMaxM4Capabilities() {
	provider, err := New(Options{APIKey: "k", Model: "MiniMax-M4"})
	s.Require().NoError(err)

	model := provider.Capabilities()
	s.Equal("MiniMax-M4", provider.Model())
	s.Equal([]string{"low", "medium", "high", "xhigh", "max"}, model.ReasoningEfforts)
	s.Equal("low", model.DefaultEffort)
	s.False(model.StreamsReasoning, "adaptive thinking may omit reasoning on simple turns")
	s.Equal([]string{llm.ModalityImage}, model.InputModalities)
	s.Equal([]string{"auto"}, model.ToolChoices)
	s.False(model.JSONSchema)
}

func (s *MiniMaxSuite) TestUnsupportedEffortsAndToolChoicesAreRefusedBeforeNetworkAccess() {
	_, err := New(Options{APIKey: "k", Model: "MiniMax-M4", ReasoningEffort: "none"})
	s.ErrorContains(err, "reasoning_effort")

	provider, err := New(Options{APIKey: "k", Model: "MiniMax-M4", BaseURL: "http://127.0.0.1:1"})
	s.Require().NoError(err)

	for _, effort := range []string{"none", "minimal"} {
		_, err := provider.Create(s.T().Context(), llm.ResponseParams{
			Input:     []llm.Message{{Role: llm.User, Content: "hi"}},
			Reasoning: llm.ReasoningParams{Effort: effort},
		})
		s.ErrorContains(err, "reasoning_effort", effort)
	}
	for _, choice := range []string{"required", "none"} {
		_, err := provider.Create(s.T().Context(), llm.ResponseParams{
			Input:      []llm.Message{{Role: llm.User, Content: "hi"}},
			ToolChoice: choice,
		})
		s.ErrorContains(err, "tool_choice", choice)
	}
}
