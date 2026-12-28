// Package minimax reaches MiniMax's own models on MiniMax's OpenAI-compatible API.
//
// M3.1 Flash and M4 run here on MiniMax's API while weights are unpublished. Both use
// adaptive thinking that cannot be switched off: a request with effort "none" is refused
// with a 400, so the lowest effort is the fastest they can answer.
package minimax

import (
	"errors"
	"log/slog"
	"os"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "minimax"

// apiKeyEnvVars hold the credentials when Options does not, in order.
var apiKeyEnvVars = []string{"MINIMAX_API_KEY", "MINIMAX"}

// baseURLEnvVar overrides the endpoint, for MiniMax's mainland host. The prices in
// prices/vendor.json are for defaultBaseURL: MiniMax's US-hosted endpoint
// (api-us.minimax.io) bills M4 at 1.5 times them, so change the price with the host.
const baseURLEnvVar = "MINIMAX_BASE_URL"

const defaultBaseURL = "https://api.minimax.io/v1"

const defaultModel = "MiniMax-M3.1-Flash"

// efforts are what reasoning_effort accepts. M3.1 Flash and M4 default to max on MiniMax's
// side, which is far too slow for a turn, so a request that names none is sent at low.
var efforts = []string{"low", "medium", "high", "xhigh", "max"}

const defaultEffort = "low"

// temperature is what a request that names none is answered at, Gemma's 0.2.
const temperature = 0.2

// Options configures the provider.
type Options struct {
	APIKey  string
	Model   string
	BaseURL string
	// ReasoningEffort is the effort a request that names none is sent at.
	ReasoningEffort string
	Logger          *slog.Logger
}

// New builds the provider, reading the API key from the environment when it is not given.
func New(options Options) (*openaicompat.LLM, error) {
	for _, name := range apiKeyEnvVars {
		if options.APIKey != "" {
			break
		}
		options.APIKey = keypool.Getenv(name)
	}
	if options.APIKey == "" {
		return nil, stack.Wrap(errors.New("minimax: MINIMAX_API_KEY is required"))
	}
	if options.Model == "" {
		options.Model = defaultModel
	}
	if options.BaseURL == "" {
		options.BaseURL = os.Getenv(baseURLEnvVar)
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}
	if options.ReasoningEffort == "" {
		options.ReasoningEffort = defaultEffort
	}
	capabilities := llm.Capabilities{
		ReasoningEfforts: efforts,
		DefaultEffort:    options.ReasoningEffort,
		// MiniMax's adaptive thinking may omit reasoning_content on simple turns, so the
		// model cannot promise reasoning ahead of every answer; openaicompat still emits
		// ReasoningTextDelta whenever reasoning_content arrives.
		StreamsReasoning: false,
		InputModalities:  []string{llm.ModalityImage},
		// MiniMax's chat completions endpoint ignores tool_choice: required answers without
		// a tool call and none still calls tools. Listing only auto refuses required here
		// and lets the harness drop tools instead of sending none.
		ToolChoices: []string{"auto"},
	}
	if err := capabilities.Validate(llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: options.ReasoningEffort}}); err != nil {
		return nil, err
	}
	return openaicompat.New(openaicompat.Options{
		Provider:           ProviderName,
		Model:              options.Model,
		APIKey:             options.APIKey,
		BaseURL:            options.BaseURL,
		Capabilities:       capabilities,
		RequestFields:      requestFields(options.ReasoningEffort),
		ResultsFollowCalls: true,
		Logger:             options.Logger,
	})
}

func requestFields(fallback string) func(llm.ResponseParams, string) map[string]any {
	return func(params llm.ResponseParams, effort string) map[string]any {
		if effort == "" {
			effort = fallback
		}
		fields := map[string]any{"reasoning_effort": effort}
		if params.Temperature == nil {
			fields["temperature"] = temperature
		}
		return fields
	}
}
