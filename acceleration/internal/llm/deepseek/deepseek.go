// Package deepseek reaches DeepSeek models on Baseten's shared Model APIs.
//
// Nothing has to be deployed for these: Baseten hosts them behind one OpenAI-compatible
// endpoint that every model on it shares, so a Baseten API key is the whole setup.
package deepseek

import (
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "deepseek"

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "BASETEN_API_KEY"

// baseURLEnvVar overrides the endpoint, for a dedicated deployment rather than the shared
// Model APIs.
const baseURLEnvVar = "DEEPSEEK_BASE_URL"

// defaultBaseURL is Baseten's shared Model APIs endpoint.
const defaultBaseURL = "https://inference.baseten.co/v1"

// modelOwner is the prefix Baseten expects on a DeepSeek model id. The routing config
// names the model alone, so the provider puts its owner back on.
const modelOwner = "deepseek-ai/"

// defaultModel is used when the caller names no model.
const defaultModel = "DeepSeek-V4-Flash-0731"

// efforts are what the chat template accepts. A request naming one turns thinking on.
var efforts = []string{"low", "medium", "high", "max"}

// Options configures the provider.
type Options struct {
	APIKey  string
	Model   string
	BaseURL string
	// Thinking lets the model reason before answering. It is off by default: reasoning
	// spends the whole token budget and most of the latency before the first word of the
	// answer, which is the wrong trade for a live conversation.
	Thinking bool
	// ReasoningEffort tunes how long the model thinks when Thinking is on. Empty leaves
	// the model's own default.
	ReasoningEffort string
	Logger          *slog.Logger
}

// New builds the provider, reading the API key from the environment when it is not given.
func New(options Options) (*openaicompat.LLM, error) {
	if options.APIKey == "" {
		options.APIKey = keypool.Getenv(apiKeyEnvVar)
	}
	if options.APIKey == "" {
		return nil, stack.Wrap(errors.New("deepseek: " + apiKeyEnvVar + " is required"))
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

	model := llm.Capabilities{StreamsReasoning: options.Thinking, ReasoningEfforts: efforts, ThinksOnlyWhenAsked: !options.Thinking}
	if options.Thinking {
		model.DefaultEffort = options.ReasoningEffort
	}
	if sees(options.Model) {
		model.InputModalities = []string{llm.ModalityImage}
	}

	return openaicompat.New(openaicompat.Options{
		// V4's chat template, given a system message after the caller, has the model carry
		// on writing the note and then close a think block it never opened, all in the
		// answer, on Flash and Pro alike. A later one goes on the user's side instead.
		SystemTurnsAsUser: true,
		// V4 thinks in plain text and is to be sent it back during tool calls:
		// https://api-docs.deepseek.com/guides/thinking_mode
		ReasoningBlocks: func(_ llm.ResponseParams, effort string) bool { return thinks(options.Thinking, effort) },
		Provider:        ProviderName,
		Model:           upstreamModel(options.Model),
		StatsModel:      options.Model,
		APIKey:          options.APIKey,
		KeyVar:          apiKeyEnvVar,
		BaseURL:         options.BaseURL,
		Capabilities:    model,
		// The chat template decides whether the model thinks, so the switch travels as a
		// template argument rather than as a standard request field.
		RequestFields: requestFields(options.Model, options.Thinking),
		Logger:        options.Logger,
	})
}

// requestFields matches the request shape Baseten documents for each V4 model. Flash
// takes its thinking switch inside chat_template_kwargs; Pro exposes top-level thinking
// and reasoning_effort fields. Keeping this distinction here prevents a model-specific
// payload from leaking into router aliases or callers. Both take a cap on the thinking
// alone as reasoning.max_tokens.
func requestFields(model string, configured bool) func(llm.ResponseParams, string) map[string]any {
	if strings.Contains(model, "DeepSeek-V4-Pro-0813") {
		return func(params llm.ResponseParams, effort string) map[string]any {
			thinking := thinks(configured, effort)
			fields := map[string]any{"thinking": map[string]any{"type": map[bool]string{false: "disabled", true: "enabled"}[thinking]}}
			if effort != "" {
				fields["reasoning_effort"] = effort
			}
			return withBudget(fields, params, thinking)
		}
	}
	return func(params llm.ResponseParams, effort string) map[string]any {
		thinking := thinks(configured, effort)
		args := map[string]any{"thinking": thinking}
		if effort != "" {
			args["reasoning_effort"] = effort
		}
		return withBudget(map[string]any{"chat_template_kwargs": args}, params, thinking)
	}
}

// sees reports whether the weights take images. Vision is built into V4.1 Flash, every
// update of it, and into no V4 model: https://api-docs.deepseek.com/guides/vision
func sees(model string) bool { return strings.Contains(strings.ToLower(model), "v4.1-flash") }

// thinks reports whether the model thinks: configured to, or asked to by an effort.
func thinks(configured bool, effort string) bool { return configured || effort != "" }

// withBudget adds the cap a request puts on the thinking. Without one Baseten allows three
// quarters of max_tokens.
func withBudget(fields map[string]any, params llm.ResponseParams, thinking bool) map[string]any {
	if thinking && params.Reasoning.MaxTokens > 0 {
		fields["reasoning"] = map[string]any{"max_tokens": params.Reasoning.MaxTokens}
	}
	return fields
}

// upstreamModel returns the id Baseten expects, leaving an already-qualified one alone.
func upstreamModel(model string) string {
	if strings.Contains(model, "/") {
		return model
	}
	return modelOwner + model
}
