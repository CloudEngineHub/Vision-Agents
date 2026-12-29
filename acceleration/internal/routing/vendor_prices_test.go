package routing

import "github.com/GetStream/Vision-Agents/acceleration/internal/pricing"

// The usages below are what each vendor reported for real calls on 2026-10-20, and the
// costs what its published prices make of them: what vendor.json's rates must cost.

// builtIn is the built-in config's provider for that modality and model, and the price
// list it is priced by.
func (s *RoutingSuite) builtIn(modality Modality, name string) (ProviderConfig, *pricing.List) {
	config, list := s.defaultPrices()
	for _, provider := range config[modality].Providers {
		if provider.Name() == name {
			return provider, list
		}
	}
	s.FailNow("the built-in config has no " + name)
	return ProviderConfig{}, nil
}

// vendorCost is what a row recording the stat on the provider costs at the vendor's rates.
func vendorCost(list *pricing.List, modality Modality, provider ProviderConfig, stat Stat) int64 {
	return quote(list, modality, provider, stat.Attributes, row(modality, provider, stat).Quantities()).BaseCostMicros
}

// realtimeTurn is one reply as OpenAI Realtime reported it: input by modality with its
// cached part, which was all text, and output by modality.
type realtimeTurn struct {
	model                   string
	text, audio, cachedText int64
	outputText, outputAudio int64
	billed                  int64
}

func (s *RoutingSuite) TestARealtimeTurnCostsWhatOpenAIBills() {
	for _, turn := range []realtimeTurn{
		{"gpt-realtime-2.1", 760, 0, 0, 61, 111, 11_608},
		{"gpt-realtime-2.1", 795, 33, 768, 95, 176, 15_015},
		{"gpt-realtime-2.1", 844, 33, 768, 61, 101, 9_595},
		{"gpt-realtime-2.1", 890, 33, 768, 71, 67, 7_843},
		{"gpt-realtime-2", 760, 0, 0, 30, 68, 8_112},
		{"gpt-realtime-2", 799, 101, 768, 61, 120, 12_807},
		{"gpt-realtime-2", 847, 221, 0, 27, 61, 15_012},
		{"gpt-realtime-2", 894, 282, 0, 27, 72, 17_856},
	} {
		provider, list := s.builtIn(STS, "openai/"+turn.model)
		totals := Usage{
			InputTokens:       turn.text + turn.audio,
			CachedInputTokens: turn.cachedText,
			OutputTokens:      turn.outputText + turn.outputAudio,
		}
		split := pricing.Quantities{
			pricing.InputTextTokens:       turn.text - turn.cachedText,
			pricing.InputAudioTokens:      turn.audio,
			pricing.CachedInputTextTokens: turn.cachedText,
			pricing.OutputTextTokens:      turn.outputText,
			pricing.OutputAudioTokens:     turn.outputAudio,
		}

		s.EqualValuesf(turn.billed, vendorCost(list, STS, provider, Stat{Usage: totals, Meters: split}), "%+v", turn)
	}
}

// liveTurn is one turn as Gemini Live reported it: the prompt's total and its details by
// modality, the response by modality, and the thinking, outside the response count.
type liveTurn struct {
	model                      string
	prompt, text, audio, image int64
	response, responseText     int64
	responseAudio, thoughts    int64
	billed                     int64
}

func (s *RoutingSuite) TestAGeminiLiveTurnCostsWhatGoogleBills() {
	for _, turn := range []liveTurn{
		{"gemini-3.8-live-extended-thinking", 3162, 2829, 222, 0, 54, 0, 54, 60, 3_706},
		{"gemini-3.8-live-extended-thinking", 3337, 2849, 361, 0, 51, 0, 51, 35, 3_989},
		{"gemini-3.8-live-extended-thinking", 3753, 2920, 412, 256, 104, 0, 104, 118, 5_461},
		{"gemini-3.8-live-extended-thinking", 3898, 2943, 516, 256, 47, 0, 47, 86, 4_962},
		{"gemini-3.8-live-extended-thinking", 7319, 6199, 563, 352, 119, 27, 92, 696, 11_048},
		{"gemini-3.8-live-extended-thinking", 4138, 3006, 655, 256, 63, 0, 63, 39, 5_407},
		{"gemini-3.8-live", 625, 354, 222, 0, 53, 0, 53, 49, 1_788},
		{"gemini-3.8-live", 799, 374, 360, 0, 47, 0, 47, 53, 2_163},
		{"gemini-3.8-live", 1212, 445, 407, 256, 109, 0, 109, 112, 3_623},
		{"gemini-3.8-live", 1362, 468, 516, 256, 12, 0, 0, 49, 2_430},
		{"gemini-3.8-live", 1394, 482, 516, 256, 95, 0, 95, 86, 3_693},
		{"gemini-3.1-flash-live-preview", 222, 175, 0, 0, 55, 0, 55, 0, 791},
		{"gemini-3.1-flash-live-preview", 400, 195, 138, 0, 58, 0, 58, 0, 1_256},
		{"gemini-3.1-flash-live-preview", 572, 214, 196, 64, 102, 0, 102, 0, 2_037},
		{"gemini-3.1-flash-live-preview", 1462, 480, 596, 128, 79, 0, 67, 0, 3_134},
		{"gemini-3.1-flash-live-preview", 850, 265, 365, 64, 61, 0, 61, 0, 2_090},
	} {
		provider, list := s.builtIn(STS, "gemini/"+turn.model)
		totals := Usage{InputTokens: turn.prompt, OutputTokens: turn.response + turn.thoughts}
		// What the response details leave out, such as a function call, is text, and so is
		// the thinking.
		outputText := turn.response - turn.responseAudio + turn.thoughts
		split := pricing.Quantities{
			pricing.InputTextTokens:   turn.text,
			pricing.InputAudioTokens:  turn.audio,
			pricing.InputImageTokens:  turn.image,
			pricing.OutputTextTokens:  outputText,
			pricing.OutputAudioTokens: turn.responseAudio,
		}

		s.EqualValuesf(turn.billed, vendorCost(list, STS, provider, Stat{Usage: totals, Meters: split}), "%+v", turn)
	}
}

func (s *RoutingSuite) TestAnOpenAICacheWriteCostsWhatOpenAIBills() {
	terra, list := s.builtIn(LLM, "openai/gpt-5.6-terra")
	first := Stat{
		Usage:  Usage{InputTokens: 2_389, OutputTokens: 22},
		Meters: pricing.Quantities{pricing.CacheWriteInputTokens: 2_386},
	}

	s.EqualValues(6_235, vendorCost(list, LLM, terra, first), "3 fresh, 2,386 written at 1.25 times and 22 generated")
}

func (s *RoutingSuite) TestALongOpenAIPromptIsPricedAtItsTier() {
	luna, list := s.builtIn(LLM, "openai/gpt-6-luna")
	long := Stat{
		Usage:  Usage{InputTokens: 279_024, OutputTokens: 5},
		Meters: pricing.Quantities{pricing.CacheWriteInputTokens: 279_021},
	}
	short := Stat{Usage: Usage{InputTokens: 272_000}}

	s.EqualValues(69_760, vendorCost(list, LLM, luna, long), "twice the input and write rates, 1.5 times the output")
	s.EqualValues(27_200, vendorCost(list, LLM, luna, short), "272,000 tokens are not over the threshold")
}

func (s *RoutingSuite) TestTheTierOpenAIServedATurnAtPricesIt() {
	luna, list := s.builtIn(LLM, "openai/gpt-6-luna")
	astra, _ := s.builtIn(LLM, "openai/gpt-6-astra")
	at := func(provider ProviderConfig, tier string) int64 {
		return vendorCost(list, LLM, provider, Stat{
			Usage:      Usage{InputTokens: 9, OutputTokens: 5},
			Attributes: map[string]string{"service_tier": tier},
		})
	}

	s.EqualValues(3, at(luna, "default"))
	s.EqualValues(2, at(luna, "flex"))
	s.EqualValues(2, at(luna, "batch"))
	s.EqualValues(7, at(luna, "fast"))
	s.EqualValues(3, at(luna, "ultrafast"), "GPT-6 Luna has no ultrafast tier, so the name prices nothing extra")
	for _, older := range []string{"openai/gpt-5.6-luna", "openai/gpt-5.6-terra", "openai/gpt-5.6-sol"} {
		provider, _ := s.builtIn(LLM, older)
		s.Equalf(2*at(provider, "default"), at(provider, "priority"),
			"%s answers priority for a fast request, which is billed as fast", older)
	}
	s.EqualValues(2_040, at(astra, "ultrafast"), "six times 90 + 250 µ$")
}

func (s *RoutingSuite) TestGPT56SolIsPricedAtItsPromotion() {
	sol, list := s.builtIn(LLM, "openai/gpt-5.6-sol")
	plain := Stat{Usage: Usage{InputTokens: 23, OutputTokens: 6}}

	s.EqualValues(212, vendorCost(list, LLM, sol, plain))
}

func (s *RoutingSuite) TestGrokAndHaikuLongPromptsArePricedAtTheirTiers() {
	grok, list := s.builtIn(LLM, "xai/grok-4.7")
	haiku, _ := s.builtIn(LLM, "anthropic/claude-haiku-5-5")

	s.EqualValues(405_998, vendorCost(list, LLM, grok, Stat{Usage: Usage{InputTokens: 199_999, OutputTokens: 1_000}}))
	s.EqualValues(812_000, vendorCost(list, LLM, grok, Stat{Usage: Usage{InputTokens: 200_000, OutputTokens: 1_000}}),
		"200,000 tokens and more are billed at twice the rates")
	s.EqualValues(10_500, vendorCost(list, LLM, haiku, Stat{Usage: Usage{InputTokens: 100_000, OutputTokens: 1_000}}))
	s.EqualValues(52_501, vendorCost(list, LLM, haiku, Stat{Usage: Usage{InputTokens: 100_001, OutputTokens: 1_000}}),
		"over 100,000 tokens is billed at five times the rates")
}

// decisionAnswer is one answer from a decision model and the cost OpenRouter returned with
// it, in millionths of a dollar. Output tokens are reported and never billed.
type decisionAnswer struct {
	model        string
	inputTokens  int64
	cost, before float64
}

func (s *RoutingSuite) TestTheDecisionModelsCostWhatOpenRouterCharged() {
	for _, answer := range []decisionAnswer{
		{"cloudflare/clef-flash", 337, 12.806, 7.077},
		{"cloudflare/clef", 337, 14.154, 80.88},
		{"liquid/d1", 138, 2.76, 5.52},
	} {
		provider, list := s.builtIn(DecisionModel, "openrouter/"+answer.model)
		used := Stat{Usage: Usage{InputTokens: answer.inputTokens, OutputTokens: 1}}

		s.InDeltaf(answer.cost, float64(vendorCost(list, DecisionModel, provider, used)), 0.5,
			"%s, which cost %v µ$ at the old rate", answer.model, answer.before)
	}
}

func (s *RoutingSuite) TestGeminiLive1AndDuplexCostWhatGoogleBills() {
	live, list := s.builtIn(STS, "gemini/gemini-live-1")
	// 1M text ($0.75), 1M audio ($3.00), 1M image ($1.00) with 50% implicit caching across all
	// three modalities (95% off -> $0.0375 text, $0.15 audio, $0.05 image) plus 1M text output
	// ($4.50) and 1M audio output ($12.00):
	// fresh = 0.375 + 1.50 + 0.50 = $2.375; cached = 0.01875 + 0.075 + 0.025 = $0.11875;
	// output = 4.50 + 12.00 = $16.50; total = $18.99375 = 18_993_750 µ$.
	liveStat := Stat{
		Usage: Usage{InputTokens: 3_000_000, CachedInputTokens: 1_500_000, OutputTokens: 2_000_000},
		Meters: pricing.Quantities{
			pricing.InputTextTokens:   1_000_000,
			pricing.InputAudioTokens:  1_000_000,
			pricing.InputImageTokens:  1_000_000,
			pricing.OutputTextTokens:  1_000_000,
			pricing.OutputAudioTokens: 1_000_000,
		},
	}
	s.EqualValues(18_993_750, vendorCost(list, STS, live, liveStat))

	duplex, _ := s.builtIn(STS, "gemini/gemini-live-duplex-1")
	audioMinute := Stat{Meters: pricing.Quantities{pricing.SessionSeconds: 60}}
	s.EqualValues(90_000, vendorCost(list, STS, duplex, audioMinute), "$0.09/min audio session")

	videoMinute := Stat{
		Attributes: map[string]string{"video": "true"},
		Meters:     pricing.Quantities{pricing.SessionSeconds: 60},
	}
	s.EqualValues(105_000, vendorCost(list, STS, duplex, videoMinute), "$0.105/min audio+video session")

	// Thinking tokens: 1M fresh input ($1.50) + 1M cached input ($0.075) + 1M output ($7.50) = $9.075.
	thinking := Stat{Usage: Usage{InputTokens: 2_000_000, CachedInputTokens: 1_000_000, OutputTokens: 1_000_000}}
	s.EqualValues(9_075_000, vendorCost(list, STS, duplex, thinking))
}

func (s *RoutingSuite) TestGPTLiveCostsWhatOpenAIBills() {
	for _, model := range []string{"openai/gpt-live-1.2", "openai/gpt-live-1"} {
		live, list := s.builtIn(STS, model)

		minute := Stat{Meters: pricing.Quantities{pricing.SessionSeconds: 60}}
		s.EqualValues(50_000, vendorCost(list, STS, live, minute), "%s: $0.05/min active audio session", model)

		// OpenAI bills the open session only, with no separate audio charge, so audio_ms
		// carries no rate in vendor.json.
		audio := Stat{Usage: Usage{AudioMs: 60_000}}
		s.Zero(vendorCost(list, STS, live, audio), "%s: audio_ms has no separate rate", model)
	}
}

func (s *RoutingSuite) TestMistralModelsCostItsListPricePlusTheEUEndpointsTenPercent() {
	used := Stat{Usage: Usage{InputTokens: 2_000_000, CachedInputTokens: 1_000_000, OutputTokens: 1_000_000}}

	// 1M fresh, 1M cached and 1M out at the list price, times 1.1. Small lists no cached rate,
	// so its cached tokens cost what fresh ones do.
	for model, cost := range map[string]int64{
		"mistral/mistral-large-latest": 3_157_000, // $0.70 + $0.07 + $2.10
		"mistral/mistral-small-latest": 990_000,   // $0.15 + $0.15 + $0.60
		"mistral/mistral-5-flash":      918_500,   // $0.21 + $0.025 + $0.60
		"mistral/mistral-5-nano":       459_250,   // $0.105 + $0.0125 + $0.30
	} {
		provider, list := s.builtIn(LLM, model)
		s.EqualValues(cost, vendorCost(list, LLM, provider, used), model)
	}
}
