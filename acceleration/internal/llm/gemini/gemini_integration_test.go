//go:build integration

package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmsuite"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

type GeminiIntegrationSuite struct {
	llmsuite.Suite
}

func TestGeminiIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// This suite runs on 3.8 Flash at the low thinking level, the lowest level of 3.8 Flash.
// 3.8 Flash is a failover of llm-fast.
func TestGeminiFlashIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-3.8-flash"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// Argon runs the same suite, signed calls included, at the high thinking level it
// defaults to.
func TestGeminiArgonIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-4-argon"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

func TestGeminiHydrogenIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-4-hydrogen"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// Neon runs the suite at low, the level a live conversation would ask it for.
func TestGeminiNeonIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-4-neon", ReasoningEffort: lowEffort})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// Carbon runs the suite at high, the level the Gemini 4 family defaults to here.
func TestGeminiCarbonIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-4-carbon"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// Helium runs the suite at high, the level it defaults to here.
func TestGeminiHeliumIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
		New: func() llm.LLM {
			provider, err := New(Options{Model: "gemini-helium"})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

// TestGeminiOnVertexIntegrationSuite holds every model routed on Google Cloud to the same promises,
// at low, the level all of them take.
func TestGeminiOnVertexIntegrationSuite(t *testing.T) {
	models := []string{"gemini-3.8-flash", "gemini-3.5-flash-lite", "gemini-4-argon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon"}
	for location, served := range map[string][]string{
		"us": append([]string{"gemini-helium"}, models...),
		"eu": models,
	} {
		for _, model := range served {
			t.Run(location+"/"+model, func(t *testing.T) {
				suite.Run(t, &GeminiIntegrationSuite{Suite: llmsuite.Suite{
					New: func() llm.LLM {
						provider, err := New(Options{
							Provider:        vertex.ProviderName,
							Model:           model,
							BaseURL:         "https://aiplatform." + location + ".rep.googleapis.com",
							ReasoningEffort: lowEffort,
						})
						require.NoError(t, err)
						return provider
					},
					Requires: []string{"VERTEX_PROJECT_ID"},
				}})
			})
		}
	}
}

func (s *GeminiIntegrationSuite) TestAToolCallComesBackSigned() {
	// Google signs every call it asks for and rejects the turn that carries the result
	// back unless the signature comes with it. The suite checks that turn is answered;
	// this is the signature it depends on.
	called, _ := s.Ask(llm.ResponseParams{
		Instructions: "Use the tool to answer.",
		Input:        []llm.Message{{Role: llm.User, Content: "What is the weather in Paris?"}},
		Tools: []llm.Tool{{
			Name:        "get_weather",
			Description: "Look up the weather somewhere",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]any{"type": "string"}},
				"required":   []string{"city"},
			},
		}},
	})

	s.Require().Len(called.ToolCalls, 1)
	s.NotEmpty(called.ToolCalls[0].Signature, "Google signs its calls and wants them back signed")
}

func (s *GeminiIntegrationSuite) TestACallAnotherModelMadeIsAnswered() {
	// A fallback leaves calls in the conversation that Google never signed, and the turn
	// after the fallback comes back here with their results.
	answered, _ := s.Ask(llm.ResponseParams{
		Input: []llm.Message{
			{Role: llm.User, Content: "What is the weather in Paris?"},
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{
				{ID: "call-1", Name: "get_weather", Arguments: `{"city":"Paris"}`},
				{ID: "call-2", Name: "get_weather", Arguments: `{"city":"Lyon"}`},
			}},
			{Role: llm.ToolResult, ToolCallID: "call-1", Content: "20C and sunny"},
			{Role: llm.ToolResult, ToolCallID: "call-2", Content: "18C and cloudy"},
		},
		Tools: []llm.Tool{{
			Name:        "get_weather",
			Description: "Look up the weather somewhere",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"city": map[string]any{"type": "string"}},
				"required":   []string{"city"},
			},
		}},
	})

	s.NotEmpty(answered.OutputText)
}
