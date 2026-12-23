// Package mistral serves Mistral AI models over Mistral's native EU OpenAI-compatible API.
package mistral

import (
	"errors"
	"log/slog"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "mistral"

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "MISTRAL_API_KEY"

// defaultBaseURL is Mistral's EU endpoint, since the global api.mistral.ai commits to no
// inference location.
const defaultBaseURL = "https://api.eu.mistral.ai/v1"

const defaultModel = "mistral-large-latest"

// Options configures the provider.
type Options struct {
	APIKey, Model, BaseURL string
	Logger                 *slog.Logger
}

// New builds the provider, reading the API key from the environment when it is not given.
func New(options Options) (*openaicompat.LLM, error) {
	if options.APIKey == "" {
		options.APIKey = keypool.Getenv(apiKeyEnvVar)
	}
	if options.APIKey == "" {
		return nil, stack.Wrap(errors.New("mistral: " + apiKeyEnvVar + " is required"))
	}
	if options.Model == "" {
		options.Model = defaultModel
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}

	return openaicompat.New(openaicompat.Options{
		Provider:          ProviderName,
		Model:             options.Model,
		APIKey:            options.APIKey,
		KeyVar:            apiKeyEnvVar,
		BaseURL:           options.BaseURL,
		StrictRoles:       true,
		SystemTurnsAsUser: true,
		Capabilities:      capabilities(options.Model),
		RequestFields: func(_ llm.ResponseParams, effort string) map[string]any {
			if effort == "" {
				return nil
			}
			return map[string]any{"reasoning_effort": effort}
		},
		Logger: options.Logger,
	})
}

// capabilities is what one model accepts.
//
// Mistral Large 4, which mistral-large-latest names, always thinks, at high unless told
// otherwise. Mistral 5 Flash and Nano always think too: they answer reasoning_effort none,
// minimal, medium and xhigh with a 400. Their own default is high, so low is always sent
// unless the request names another, since a caller waits through the thinking.
func capabilities(model string) llm.Capabilities {
	capabilities := llm.Capabilities{
		InputModalities: []string{llm.ModalityImage},
		JSONSchema:      true,
	}
	switch model {
	case "mistral-large-latest", "mistral-large-4", "mistral-large-4-0":
		capabilities.ReasoningEfforts = []string{"low", "medium", "high"}
		capabilities.DefaultEffort = "high"
		capabilities.StreamsReasoning = true
	case "mistral-5-flash", "mistral-5-0-flash", "mistral-5-nano", "mistral-5-0-nano":
		capabilities.ReasoningEfforts = []string{"low", "high", "max"}
		capabilities.DefaultEffort = "low"
		capabilities.StreamsReasoning = true
	}
	return capabilities
}
