package stsrouter

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/geminilive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/muse"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openailive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openairealtime"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/qwenlive"
)

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return routing.NewRegistry[sts.STS]() }

// DefaultRegistry returns a registry with every speech-to-speech provider this build
// supports.
func DefaultRegistry() *Registry {
	registry := NewRegistry()
	// Every factory here only reads config, so a model the deployment has no key for is
	// listed unavailable and never routed to.
	registry.Probe()

	// Four vendors, one package: xAI, Alibaba and Fish speak OpenAI's events, and differ from
	// it only in how a session is configured, which the vendor value says. OpenAI's Live
	// models are the exception: same vendor, different API, so the model says which.
	openaiRealtime := realtime(openairealtime.OpenAI)
	registry.Register(openairealtime.OpenAI.Provider, func(spec routing.Spec) (sts.STS, error) {
		if !openailive.Serves(spec.Model) {
			return openaiRealtime(spec)
		}
		settings := liveSettings{}
		if err := spec.Settings(&settings); err != nil {
			return nil, err
		}
		return openailive.New(openailive.Options{
			APIKey:            spec.APIKey,
			URL:               spec.BaseURL,
			Model:             spec.Model,
			Voice:             spec.Voice,
			Instructions:      spec.STS.Instructions,
			Tools:             spec.Tools,
			Backend:           settings.BackendModel,
			SpeechEagerness:   settings.SpeechEagerness,
			IncludeInputAudio: settings.IncludeInputAudio,
			Logger:            spec.Logger,
		})
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)
	registry.Register(openairealtime.XAI.Provider, realtime(openairealtime.XAI))
	// Alibaba serves two speech-to-speech dialects on the same key: the Realtime models on
	// dashscope, and Qwen-Audio-Live on its own socket and events, which the model says.
	// Qwen-Audio-Live takes no tools through a backend and no tuning of a turn detector, so
	// only the model and the voice go to it from here.
	qwenRealtime := realtime(openairealtime.Qwen)
	registry.Register(openairealtime.Qwen.Provider, func(spec routing.Spec) (sts.STS, error) {
		if !qwenlive.Serves(spec.Model) {
			return qwenRealtime(spec)
		}
		// Qwen-Audio-Live takes no settings of its own, so the block is decoded into an
		// empty struct: a request that sends one has its fields refused, as every other
		// provider's, rather than accepted and dropped.
		if err := spec.Settings(&struct{}{}); err != nil {
			return nil, err
		}
		return qwenlive.New(qwenlive.Options{
			Model:        spec.Model,
			Voice:        spec.Voice,
			Instructions: spec.STS.Instructions,
			Tools:        spec.Tools,
			Logger:       spec.Logger,
		})
	})
	registry.Register(openairealtime.Fish.Provider, realtime(openairealtime.Fish))

	registry.Register(gemini.ProviderName, func(spec routing.Spec) (sts.STS, error) {
		if geminilive.Serves(spec.Model) {
			settings := geminiLiveSettings{}
			if err := spec.Settings(&settings); err != nil {
				return nil, err
			}
			return geminilive.New(geminilive.Options{
				Model:         spec.Model,
				Voice:         spec.Voice,
				Language:      firstLanguage(spec),
				Instructions:  spec.STS.Instructions,
				Tools:         spec.Tools,
				ThinkingLevel: settings.ThinkingLevel,
				Logger:        spec.Logger,
			})
		}
		settings := geminiSettings{}
		if err := spec.Settings(&settings); err != nil {
			return nil, err
		}
		return gemini.New(gemini.Options{
			Model:            spec.Model,
			Voice:            spec.Voice,
			Language:         firstLanguage(spec),
			Instructions:     spec.STS.Instructions,
			Tools:            spec.Tools,
			NonBlocking:      gemini.TakesNonBlocking(spec.Model, settings.ThinkingLevel),
			SilenceMs:        spec.STS.SilenceMs,
			PrefixPaddingMs:  spec.STS.PrefixPaddingMs,
			StartSensitivity: settings.StartSensitivity,
			EndSensitivity:   settings.EndSensitivity,
			ThinkingLevel:    settings.ThinkingLevel,
			ProactiveAudio:   settings.ProactiveAudio,
			AffectiveDialog:  settings.AffectiveDialog,
			MediaResolution:  settings.MediaResolution,
			InputTranscript:  on(spec.STS.InputTranscript),
			OutputTranscript: on(spec.STS.OutputTranscript),
			Logger:           spec.Logger,
		})
	})

	registry.Register(muse.ProviderName, func(spec routing.Spec) (sts.STS, error) {
		settings := museSettings{}
		if err := spec.Settings(&settings); err != nil {
			return nil, err
		}
		return muse.New(muse.Options{
			Model:        spec.Model,
			Voice:        spec.Voice,
			Instructions: spec.STS.Instructions,
			Tools:        spec.Tools,
			Backend:      settings.BackendModel,
			Logger:       spec.Logger,
		})
	})

	return registry
}

// realtime builds the factory for one vendor reached over the OpenAI realtime protocol.
func realtime(vendor openairealtime.Vendor) routing.Factory[sts.STS] {
	return func(spec routing.Spec) (sts.STS, error) {
		settings := realtimeSettings{}
		if err := spec.Settings(&settings); err != nil {
			return nil, err
		}
		return openairealtime.New(openairealtime.Options{
			Vendor:             vendor,
			APIKey:             spec.APIKey,
			URL:                spec.BaseURL,
			Model:              spec.Model,
			Voice:              spec.Voice,
			Language:           firstLanguage(spec),
			Instructions:       spec.STS.Instructions,
			Tools:              spec.Tools,
			TurnDetection:      spec.STS.TurnDetection,
			SilenceMs:          spec.STS.SilenceMs,
			PrefixPaddingMs:    spec.STS.PrefixPaddingMs,
			Threshold:          settings.Threshold,
			Eagerness:          settings.Eagerness,
			InterruptResponse:  spec.STS.InterruptResponse,
			InputTranscript:    on(spec.STS.InputTranscript),
			TranscriptionModel: settings.TranscriptionModel,
			SafetyIdentifier:   spec.SafetyIdentifier,
			Logger:             spec.Logger,
		})
	}
}

// capabilitiesFor is what a model at a provider this build ships can be asked for, from the
// providers' own tables. It is how New checks the config before any session exists, and it
// reports false for a provider it does not know by name.
func capabilitiesFor(provider, model string) (sts.Capabilities, bool) {
	switch provider {
	case openairealtime.OpenAI.Provider:
		if openailive.Serves(model) {
			return openailive.CapabilitiesFor(model), true
		}
		return openairealtime.CapabilitiesFor(openairealtime.OpenAI, model), true
	case openairealtime.XAI.Provider:
		return openairealtime.CapabilitiesFor(openairealtime.XAI, model), true
	case openairealtime.Qwen.Provider:
		if qwenlive.Serves(model) {
			return qwenlive.CapabilitiesFor(model), true
		}
		return openairealtime.CapabilitiesFor(openairealtime.Qwen, model), true
	case openairealtime.Fish.Provider:
		return openairealtime.CapabilitiesFor(openairealtime.Fish, model), true
	case gemini.ProviderName:
		if geminilive.Serves(model) {
			return geminilive.CapabilitiesFor(model), true
		}
		return gemini.CapabilitiesFor(model), true
	case muse.ProviderName:
		return muse.CapabilitiesFor(model), true
	default:
		return sts.Capabilities{}, false
	}
}

// realtimeSettings are what a caller can reach at the OpenAI-protocol vendors through
// overwrites. A threshold is the silence timer's own activation level, which only this
// family takes as a number; eagerness is how quickly the semantic detector decides, which
// only OpenAI has; the transcription model is the transcriber's name where one can be
// chosen. None of them is in the shared vocabulary because there is no second family to
// standardise them against.
type realtimeSettings struct {
	Threshold          *float64 `json:"threshold"`
	Eagerness          string   `json:"eagerness"`
	TranscriptionModel string   `json:"transcription_model"`
}

// liveSettings are what a caller can reach at OpenAI's Live models through overwrites: the
// Responses model that reasoning and tools are delegated to (billed on its own), how readily
// the model starts replying during a pause, and whether delegated requests include caller audio.
type liveSettings struct {
	BackendModel      string `json:"backend_model"`
	SpeechEagerness   string `json:"speech_eagerness"`
	IncludeInputAudio *bool  `json:"include_input_audio"`
}

// museSettings are what a caller can reach at Meta's voice through overwrites: the Muse text
// model its tool calls are delegated to, billed on its own.
type museSettings struct {
	BackendModel string `json:"backend_model"`
}

// geminiLiveSettings exposes only the thinking level overwrite supported by Google's Live
// Interactions API so BidiGenerateContent-only settings are rejected.
type geminiLiveSettings struct {
	ThinkingLevel string `json:"thinking_level"`
}

// geminiSettings are what a caller can reach at Google through overwrites: the detector's
// named sensitivities in place of a threshold, how long a 3.1 model thinks, the 2.5 models'
// proactive and affective modes, and how closely the model looks at a frame.
type geminiSettings struct {
	StartSensitivity string `json:"start_sensitivity"`
	EndSensitivity   string `json:"end_sensitivity"`
	ThinkingLevel    string `json:"thinking_level"`
	ProactiveAudio   *bool  `json:"proactive_audio"`
	AffectiveDialog  *bool  `json:"affective_dialog"`
	MediaResolution  string `json:"media_resolution"`
}

func on(flag *bool) bool  { return flag != nil && *flag }
func off(flag *bool) bool { return flag != nil && !*flag }

func firstLanguage(spec routing.Spec) string {
	for _, lang := range spec.LanguageHints {
		if lang != "" {
			return lang
		}
	}
	for _, lang := range spec.STS.Languages {
		if lang != "" {
			return lang
		}
	}
	return ""
}
