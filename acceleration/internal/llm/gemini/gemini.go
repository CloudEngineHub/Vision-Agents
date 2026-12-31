// Package gemini reaches Google's Gemini models over their OpenAI-compatible endpoint.
//
// Google serves chat completions alongside their own API, which means these models need no
// implementation of their own: the difference from OpenAI is a base URL, a key and how
// reasoning is asked for.
package gemini

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"golang.org/x/oauth2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "gemini"

// apiKeyEnvVar holds the credentials when Options does not. It is the name the Python side
// of this repository already uses for the same key.
const apiKeyEnvVar = "GOOGLE_API_KEY"

// defaultBaseURL is Google's OpenAI-compatible endpoint. The trailing slash is theirs: the
// compatibility layer lives under the versioned path rather than replacing it.
const defaultBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai/"

// defaultModel is used when the caller names no model. It is the same model llm-fast
// prefers, so the provider does not give a second answer to the question of which Gemini a
// conversation gets.
const defaultModel = "gemini-3.5-flash-lite"

// unsignedCall is the signature Google accepts on calls it never made, so a conversation
// a fallback continued on another model can come back here.
const unsignedCall = "skip_thought_signature_validator"

// Options configures the provider.
type Options struct {
	APIKey string
	Model  string
	// Provider is the name the model is reported under, ProviderName when it is empty. A model
	// routed as vertex.ProviderName is reported as that, so its work is priced as Google Cloud's.
	Provider string
	// BaseURL overrides the endpoint, for a gateway, a Google Cloud host
	// (e.g. https://aiplatform.eu.rep.googleapis.com) or a test server.
	BaseURL string
	// ProjectID overrides the Google Cloud project ID for Vertex AI workload-identity accounts.
	ProjectID string
	// CustomerKey says APIKey is a customer's own key. Customer API keys cannot
	// authenticate against Google Cloud Vertex AI endpoints.
	CustomerKey bool
	// TokenSource overrides Application Default Credentials on Vertex AI hosts,
	// for tests.
	TokenSource oauth2.TokenSource
	// ReasoningEffort is how long the model may think before answering. Empty leaves the
	// default its family declares, which on the Flash models is their floor, because
	// thinking spends the latency budget before the first word and a live conversation has
	// none to spend.
	//
	// It cannot be turned off altogether: unlike the 2.5 series, every Gemini 3 model
	// thinks, and the floor is as low as the setting goes.
	ReasoningEffort string
	Logger          *slog.Logger
}

// minimalEffort is the least thinking the Gemini 3 models up to 3.5 will do.
const minimalEffort = "minimal"

// lowEffort is the floor from 3.8 Flash onwards, which took minimal away.
const lowEffort = "low"

// modelCapabilities is what each model family accepts.
//
// 3.8 Flash made thinking a level rather than a budget and dropped minimal with it, so low
// is as far down as it goes. Asking for minimal there is a 400 halfway through a call
// rather than a slower turn, which is why the floor is a table and not one constant.
//
// Gemini 4 Argon takes the same three levels but defaults to high. It is routed only in
// the quality tier, where nobody is waiting on the first word, and high is the level
// Artificial Analysis score it at.
var modelCapabilities = map[string]llm.Capabilities{
	"gemini-3.8": {
		ReasoningEfforts: []string{lowEffort, "medium", "high"},
		DefaultEffort:    lowEffort,
		StreamsReasoning: false,
	},
	"gemini-4": {
		ReasoningEfforts: []string{lowEffort, "medium", "high"},
		DefaultEffort:    "high",
		StreamsReasoning: false,
	},
	"gemini-4-hydrogen": {
		ReasoningEfforts: []string{lowEffort, "medium", "high", "xhigh"},
		DefaultEffort:    "high",
		StreamsReasoning: false,
	},
	// Neon takes Hydrogen's four levels; without its own entry the Gemini 4 family would
	// refuse xhigh on it.
	"gemini-4-neon": {
		ReasoningEfforts: []string{lowEffort, "medium", "high", "xhigh"},
		DefaultEffort:    "high",
		StreamsReasoning: false,
	},
	// Helium takes all five levels because it reintroduces minimal alongside xhigh, and
	// defaults to high as Google do; without its own entry it would fall back to the
	// Gemini 3 table and refuse xhigh.
	"gemini-helium": {
		ReasoningEfforts: []string{minimalEffort, lowEffort, "medium", "high", "xhigh"},
		DefaultEffort:    "high",
		StreamsReasoning: false,
	},
}

// fallbackCapabilities is the older Gemini 3 line, where minimal is still the floor. There
// is no none: every Gemini 3 model thinks.
var fallbackCapabilities = llm.Capabilities{
	ReasoningEfforts: []string{minimalEffort, lowEffort, "medium", "high"},
	DefaultEffort:    minimalEffort,
	// Google reports thinking as tokens rather than streaming it, so there is no
	// reasoning text for a caller to separate out.
	StreamsReasoning: false,
}

// capabilitiesFor returns what one model accepts, by longest matching family.
func capabilitiesFor(model string) llm.Capabilities {
	best := ""
	for family := range modelCapabilities {
		if strings.HasPrefix(model, family) && len(family) > len(best) {
			best = family
		}
	}
	if best == "" {
		return withVision(fallbackCapabilities)
	}
	return withVision(modelCapabilities[best])
}

// outputCaps is the most each model writes to one response that sets no cap, thinking included:
// "Max output" on https://aistudio.google.com/docs/models.
var outputCaps = llm.OutputCaps{
	"gemini-3.5-flash-lite": 65_536,
	"gemini-3.8-flash":      65_536,
	"gemini-4-argon":        65_536,
	"gemini-4-hydrogen":     65_536,
	"gemini-4-neon":         65_536,
	"gemini-4-carbon":       65_536,
	"gemini-helium":         65_536,
}

// LLM is a Gemini model that knows the most one response may bill. Its model is the name the
// catalog gives it, without the prefix Vertex AI adds.
type LLM struct {
	*openaicompat.LLM
}

// maxImageTokens is what one image costs at ultra_high, Google's highest media resolution, on Gemini 3 and 4:
// https://aistudio.google.com/docs/media-resolution
const maxImageTokens = 2_240

// mostImageTokens counts every image and video frame at that figure. A video frame is sent as an image,
// and Google documents no detail setting on its OpenAI-compatible endpoint that costs less.
func mostImageTokens(llm.ImagePart) int64 { return maxImageTokens }

// MostBilled is the most Google may bill for one response to request. It assumes the whole
// output cap is written. Google publishes no cache write rate, so the prompt counts as input.
func (l *LLM) MostBilled(request llm.ResponseParams) pricing.Quantities {
	output := int64(request.MaxOutputTokens)
	if output <= 0 {
		output = outputCaps.For(l.Model())
	}
	return pricing.Quantities{pricing.OutputTokens: output, pricing.InputTokens: llm.ComposeWith(request, mostImageTokens).Total()}
}

func withVision(c llm.Capabilities) llm.Capabilities {
	if len(c.InputModalities) == 0 {
		c.InputModalities = []string{llm.ModalityImage}
	}
	return c
}

// New builds the provider, reading the API key from the environment when it is not given.
// When BaseURL names a Vertex AI regional host, the client authenticates with Google
// Application Default Credentials against Vertex AI's OpenAI-compatible endpoint so traffic
// stays pinned to that GCP region.
func New(options Options) (*LLM, error) {
	if options.Model == "" {
		options.Model = defaultModel
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}

	model := capabilitiesFor(options.Model)
	if options.ReasoningEffort != "" {
		if err := model.Validate(
			llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: options.ReasoningEffort}},
		); err != nil {
			return nil, stack.Wrap(fmt.Errorf("gemini: %s: %w", options.Model, err))
		}
		model.DefaultEffort = options.ReasoningEffort
	}

	compat := openaicompat.Options{
		// Google's compatibility layer is not known to keep a later system message in
		// place, and lifting it into the system prompt would change the prefix every turn.
		SystemTurnsAsUser: true,
		Provider:          cmp.Or(options.Provider, ProviderName),
		Model:             options.Model,
		StatsModel:        options.Model,
		BaseURL:           options.BaseURL,
		Capabilities:      model,
		RequestFields: func(_ llm.ResponseParams, effort string) map[string]any {
			return map[string]any{"reasoning_effort": effort}
		},
		UnsignedCall: unsignedCall,
		Logger:       options.Logger,
	}

	if _, ok := vertex.Location(options.BaseURL); ok {
		if options.CustomerKey {
			return nil, stack.Wrap(errors.New("gemini: customer API keys are not supported on Vertex AI endpoints"))
		}
		endpoint, err := vertex.NewWithProject(options.BaseURL, options.ProjectID)
		if err != nil {
			return nil, stack.Wrap(fmt.Errorf("gemini: %w", err))
		}
		if options.TokenSource != nil {
			endpoint.TokenSource = options.TokenSource
		}
		compat.Model = "google/" + strings.TrimPrefix(options.Model, "google/")
		compat.BaseURL = endpoint.ChatURL()
		compat.Keyless = true
		compat.HTTPClient = endpoint.Client(nil)
		return bounded(openaicompat.New(compat))
	}

	if options.APIKey == "" {
		options.APIKey = keypool.Getenv(apiKeyEnvVar)
	}
	if options.APIKey == "" {
		return nil, stack.Wrap(errors.New("gemini: " + apiKeyEnvVar + " is required"))
	}
	compat.APIKey = options.APIKey
	compat.KeyVar = apiKeyEnvVar
	return bounded(openaicompat.New(compat))
}

// bounded wraps the client openaicompat built, so the LLM it returns can report the most one
// response may bill.
func bounded(compat *openaicompat.LLM, err error) (*LLM, error) {
	if err != nil {
		return nil, err
	}
	return &LLM{LLM: compat}, nil
}
