package routing

import (
	"embed"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"

	// quotes is internal/quote, which cuts values. The name quote is the function of this package that prices a request.
	quotes "github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// defaultConfigFS carries the built-in capability config so the router works without an
// external file.
//
//go:embed router.yaml
var defaultConfigFS embed.FS

// Modality is the kind of model a provider serves. Every statistic and health key is
// scoped by it, so the same provider can serve two modalities without their numbers
// mixing.
type Modality string

const (
	STT Modality = "stt"
	TTS Modality = "tts"
	LLM Modality = "llm"
	// Search is routed like the three above: several providers will answer the same
	// question, they differ in what they cost and how long they take, and which one is
	// worth asking changes with their health.
	Search Modality = "search"
	// DecisionModel answers named questions about a piece of text with a typed value and
	// the probability behind it, rather than with prose. It is routed
	// rather than called directly for the same reasons the others are: it is on the live
	// path, so which provider is worth asking changes with their health, and what each
	// judgement cost is worth reporting beside what the conversation cost.
	//
	// It is its own modality rather than a mode of LLM because nothing about it is a
	// language model's shape: there is no stream, no generated text and no token budget,
	// and a caller asks for named questions instead of a prompt.
	DecisionModel Modality = "decision_model"
	// STS is speech-to-speech: one native audio model that hears the caller and speaks
	// back, in place of the three above. It is its own modality rather than a flag on a
	// language model because it is served over a different protocol, billed in different
	// units and asked for different things.
	STS Modality = "sts"
	// Image is a picture drawn from a prompt. It is routed like search: several providers
	// will draw the same prompt, they differ in price and in how long a picture takes, and
	// one call is one unit of work with nothing arriving in pieces.
	Image Modality = "image"
	// Detection is boxes found in one image. It is routed like image generation: one call
	// is one unit of work, and the vendors differ in what they can find, what it costs and
	// how long it takes.
	Detection Modality = "detection"
	// OCR is the text of a picture of a page. It is routed like detection: one page is one
	// unit of work, and OCR models and vision language models will both read it, at
	// different prices and speeds.
	OCR Modality = "ocr"
	// Memory, Knowledge and Phone are recorded but not routed: there is one memory store,
	// one knowledge base and one vendor per number, so there is nothing to choose
	// between. They are modalities so what they cost shows up in the same reporting as
	// the models.
	Memory    Modality = "memory"
	Knowledge Modality = "knowledge"
	Phone     Modality = "phone"
	// Runtime is the time an agent session is open, recorded a slice at a time (Slices) and
	// priced by what holds it: text, voice or video. It is the deployment's own work rather
	// than a vendor's, so it is recorded but never routed.
	Runtime Modality = store.RuntimeModality
	// Sandbox is the time a sandbox holds its provider's vCPUs, memory and disk, recorded a
	// slice at a time by the state it is in and checked daily against the provider's records.
	// There is one provider, so it is recorded but not routed.
	Sandbox Modality = store.SandboxModality
)

// Tier separates models tuned for latency from models tuned for output quality. It is
// what lets a shortcut ask for the fastest option rather than the best one.
type Tier string

const (
	// LowLatency models answer quickly, which is what a live conversation needs.
	LowLatency Tier = "low-latency"
	// HighQuality models sound or score better but take longer.
	HighQuality Tier = "high-quality"
)

// Benchmark holds the Artificial Analysis numbers for a model. A field the model was
// not measured on is zero.
type Benchmark struct {
	// Elo is the speech arena rating of a voice model.
	Elo int `yaml:"elo"`
	// CharactersPerSecond is how fast a voice model synthesises on the vendor's API.
	CharactersPerSecond float64 `yaml:"characters_per_second"`
	// WordErrorRate is the streaming AA-WER of a transcriber, from 0 to 1.
	WordErrorRate float64 `yaml:"word_error_rate"`
	// LatencyMs is how long a transcriber takes to its final transcript after speech ends.
	LatencyMs int `yaml:"latency_ms"`
	// SearchIndex is the Artificial Analysis Search Index of a search provider, 0 to 100.
	SearchIndex int `yaml:"search_index"`
	// CostPerTask is what one task of that benchmark cost in US dollars, the searches and
	// the answering model's tokens together.
	CostPerTask float64 `yaml:"cost_per_task"`
	// IntelligenceIndex is the Artificial Analysis Intelligence Index of a text model at
	// the reasoning effort the router asks for.
	IntelligenceIndex int `yaml:"intelligence_index"`
	// OutputTokensPerSecond is how fast a text model writes on the host the router calls.
	OutputTokensPerSecond float64 `yaml:"output_tokens_per_second"`
}

// Price is what a provider charges, in US dollars. Providers bill by different units, so
// a model sets whichever rates apply to it and leaves the rest at zero.
type Price struct {
	// PerMillionChars prices synthesised text.
	PerMillionChars float64 `yaml:"per_million_chars"`
	// PerAudioHour prices audio, whether transcribed or produced.
	PerAudioHour float64 `yaml:"per_audio_hour"`
	// PerMillionInputTokens prices the prompt the model read.
	PerMillionInputTokens float64 `yaml:"per_million_input_tokens"`
	// PerMillionCachedInputTokens prices prompt tokens served from the provider's cache,
	// which is cheaper than reading them afresh.
	PerMillionCachedInputTokens float64 `yaml:"per_million_cached_input_tokens"`
	// PerMillionCacheWriteInputTokens prices prompt tokens written into the provider's cache
	// for a later turn to read (OpenAI: 1.25× input). Zero prices them as fresh input.
	PerMillionCacheWriteInputTokens float64 `yaml:"per_million_cache_write_input_tokens"`
	// PerMillionOutputTokens prices what the model generated.
	PerMillionOutputTokens float64 `yaml:"per_million_output_tokens"`
	// PerThousandRequests prices work a provider bills by the call rather than by what it
	// read or wrote, which is how a search API charges.
	PerThousandRequests float64 `yaml:"per_thousand_requests"`
	// PerImage prices each picture a model drew.
	PerImage float64 `yaml:"per_image"`
	// PerMegapixel prices the pixels a model drew, a million to the megapixel, for a
	// vendor whose bill grows with the size of the picture rather than the count.
	PerMegapixel float64 `yaml:"per_megapixel"`
	// Free says the vendor charges nothing for this model. It is written out rather than
	// left as no rates at all, so a price somebody forgot still reads as a mistake.
	Free bool `yaml:"free"`
	// Rates prices meters the per_* fields do not name, such as speech to speech's tokens by
	// modality, in the price list's own shape.
	Rates map[pricing.Meter]pricing.Rate `yaml:"rates"`
	// ContextTiers price a long prompt at other rates, for the whole request.
	ContextTiers []ContextTier `yaml:"context_tiers"`
	// ServiceTiers multiply every rate for a request the vendor says it served at that tier,
	// by the name it answers with (OpenAI's response.service_tier: flex, batch, fast,
	// ultrafast). The default tier is the rates above.
	ServiceTiers map[string]float64 `yaml:"service_tiers"`
}

// ContextTier is a prompt size past which the vendor charges more for the whole request.
type ContextTier struct {
	// AboveInputTokens is the prompt, cached tokens included, past which the tier applies.
	AboveInputTokens int64 `yaml:"above_input_tokens"`
	// Input multiplies every input rate (fresh, cached, cache write); Output every output
	// rate. Zero leaves the rate as it is.
	Input  float64 `yaml:"input"`
	Output float64 `yaml:"output"`
}

// Usage is what one unit of work consumed. A modality fills in the units it bills by and
// leaves the rest at zero: audio for speech-to-text, characters for text-to-speech,
// tokens for an LLM, pictures for image generation.
type Usage struct {
	// AudioMs is billable audio, transcribed or produced.
	AudioMs int64
	// Characters is billable text.
	Characters int64
	// InputTokens is the whole prompt, including any part of it that was cached.
	InputTokens int64
	// CachedInputTokens is the part of the prompt the provider served from its cache. It
	// is priced at the cheaper cached rate and excluded from the standard input rate.
	CachedInputTokens int64
	// CacheWriteInputTokens is the part of the prompt written into the provider's cache. It
	// is priced at the write rate where the model has one, and as fresh input otherwise.
	CacheWriteInputTokens int64
	// OutputTokens is everything generated, reasoning included.
	OutputTokens int64
	// Images is how many pictures were drawn.
	Images int64
	// Pixels is how many pixels those pictures hold between them, counted on what came
	// back rather than what was asked for. It prices a model billed by the megapixel. It
	// has no column of its own: the picture count is what a customer reads.
	Pixels int64
	// Requests is how many calls a provider billed by the call was asked.
	Requests int64
}

// TagLimit caps how many labels one request may carry, and tagValueLimit how long each
// one may be. Every label becomes a row in the tag rollups, so an unbounded map would
// turn the aggregates back into one row per request.
const (
	TagLimit      = 16
	tagValueLimit = 256
)

// envName is what an environment variable an instance names its key in may be called.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// tagKeyPattern is what a label key may look like.
var tagKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

// Tags are the customer's own labels for a request, for example
// {"customer_id": "123", "project": "moderation", "environment": "dev"}. The keys mean
// whatever the customer wants them to mean; nothing here interprets them.
type Tags map[string]string

// Validate reports the first label the rollups could not carry.
func (t Tags) Validate() error {
	if len(t) > TagLimit {
		return stack.Wrap(fmt.Errorf("the number of tags must be %d or fewer", TagLimit))
	}
	// Sorted so a request with two bad labels always reports the same one.
	for _, key := range slices.Sorted(maps.Keys(t)) {
		if !tagKeyPattern.MatchString(key) {
			return stack.Wrap(fmt.Errorf(`the tag key %q must have 1 to 64 characters from A-Z, a-z, 0-9, "_", "." and "-"`,
				quotes.Value(key)))
		}
		if len(t[key]) > tagValueLimit {
			return stack.Wrap(fmt.Errorf("the value of the tag %q must have %d bytes or fewer", quotes.Value(key), tagValueLimit))
		}
		if strings.ContainsRune(t[key], 0) {
			return stack.Wrap(fmt.Errorf("the value of the tag %q cannot contain a NUL character", quotes.Value(key)))
		}
	}
	return nil
}

// ModelVoice is a built-in voice a native speech model accepts by ID.
type ModelVoice struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Gender      string `yaml:"gender"`
	Default     bool   `yaml:"default"`
}

// RegionEndpoint is where one model runs in a region, and which environment variable holds
// its key in place of the vendor's default host and variable.
type RegionEndpoint struct {
	Endpoint  string `yaml:"endpoint"`
	APIKeyEnv string `yaml:"api_key_env"`
}

// ProviderConfig declares what one provider and model combination can do.
type ProviderConfig struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// Thinking enables provider-specific reasoning for this concrete model.
	Thinking bool `yaml:"thinking"`
	// ReasoningEffort selects the provider-specific reasoning budget.
	ReasoningEffort string `yaml:"reasoning_effort"`
	// Description is one sentence for someone choosing a model: what it is good at, and
	// what it costs them in speed or money to get it.
	Description string `yaml:"description"`
	// Languages are the ISO codes the model handles.
	Languages []string `yaml:"languages"`
	// Voices are the built-in voices a native speech model accepts by ID. Empty for
	// modalities whose voices come from a voice library or that do not speak.
	Voices []ModelVoice `yaml:"voices"`
	// Realtime is false for models that only make sense off the live path.
	Realtime bool `yaml:"realtime"`
	// Tier is what the model optimises for. It defaults to low-latency, since a model
	// that says nothing is assumed to be usable in a conversation.
	Tier Tier `yaml:"tier"`
	// Terms are the optional terms this model can express - diarization, a speaking
	// speed, a domain filter. A request asking for one is only routed here if it is
	// declared, so a term is either honoured or the request is refused.
	Terms []options.Term `yaml:"supports"`
	// DataPolicy is what happens to what this model is sent: whether the provider trains
	// on it and how long they keep it. Like the price, it is what this deployment's
	// contract and account settings amount to rather than what a vendor's documentation
	// says, because a retention window depends on which plan we are on and whether an
	// admin switched zero retention on. A request naming a data policy is only routed to
	// a model that meets it.
	DataPolicy options.DataHandling `yaml:"data_policy"`
	// BAA is a model of a vendor the config's hipaa_providers names, reached on the deployment's
	// own account. A customer's own key or model is not covered by an agreement of ours.
	BAA bool `yaml:"-"`
	// Price is what a customer's own model costs, which its stored config carries. The router
	// prices every other model from its price list, so it ignores a price: block in its
	// routing config, with a warning; router prices export moves one into a price file.
	Price Price `yaml:"price"`
	// Benchmark is what Artificial Analysis measured, for someone choosing a model.
	// Routing never reads it.
	Benchmark Benchmark `yaml:"benchmark"`
	// InputModalities are extra input kinds this model accepts, e.g. "image". Empty
	// means text only, and a request carrying anything else is not routed here.
	InputModalities []string `yaml:"input_modalities"`
	// SeesOnlyWhenNamed keeps InputModalities to a caller who names the model: reached as a
	// member of a shortcut, a vendor's name or a failover, it is text-only, so adding vision
	// to a model changes no shortcut's candidates.
	SeesOnlyWhenNamed bool `yaml:"sees_only_when_named"`
	// IgnoresTools is a model that takes the tools it is offered and never calls one. A
	// shortcut that requires tools leaves it out, and a response offering tools is failed
	// over and hedged around it.
	IgnoresTools bool `yaml:"ignores_tools"`
	// ContextWindow is how many tokens of prompt this host serves the model with, which
	// can be less than its maker's. Compaction reads it; routing does not.
	ContextWindow int64 `yaml:"context_window"`
	// Local is a model this deployment runs itself. With no price it is free rather than
	// unpriced.
	Local bool `yaml:"local"`
	// ExplicitOnly keeps a model out of capability shortcuts unless an alias names it
	// outright in Only, so it can declare its real languages and appear in the provider
	// list while still being reached only by name.
	ExplicitOnly bool `yaml:"explicit_only"`
	// HIPAAOnly keeps a model out of a shortcut unless the request needs a vendor with a BAA. It
	// is for a dearer route to a model the shortcut already reaches, there because its vendor
	// signed one: any request may still name the model or its vendor.
	HIPAAOnly bool `yaml:"hipaa_only"`
	// Region is where this instance runs its work, such as pricing.RegionUS, which picks the
	// entries it is priced by. A parsed config always names one: parsing sets
	// pricing.DefaultRegion where router.yaml leaves it out. Empty, in a config built in code,
	// is pricing.DefaultRegion too.
	Region string `yaml:"region"`
	// Endpoint is the base URL of this instance's regional API, in place of the vendor's
	// default host. Every vendor's default host is taken to be in pricing.DefaultRegion, so
	// an instance anywhere else sets one, unless its factory picks the host for the region
	// itself (OverrideRegion). Only a factory that honors OverrideBaseURL takes one.
	Endpoint string `yaml:"endpoint"`
	// APIKeyEnv names the environment variable holding this instance's key, in place of the
	// vendor's own variable. It is read once, when the router starts, which fails when neither
	// it nor NAME_1, NAME_2 and on holds a key. Only a factory that honors OverrideAPIKey takes one.
	APIKeyEnv string `yaml:"api_key_env"`
	// Regions declares multiple regional instances of one model on a single entry, keyed by
	// region (such as "us" and "eu"). Parsing expands it into one ProviderConfig per region
	// with that region's Endpoint and APIKeyEnv, so callers keep one model name and routing
	// picks the instance matching the request's region. Cannot be combined with Region,
	// Endpoint or APIKeyEnv on the same entry.
	Regions map[string]RegionEndpoint `yaml:"regions"`
	// Profiles names a serving profile in the private provider-accounts overlay. Parsing
	// expands it into one compiled Binding per authorized regional route and mode. Cannot be
	// combined with Region, Endpoint, APIKeyEnv or Regions on the same entry.
	Profiles string `yaml:"profiles"`
	// Binding is the immutable compiled route attached to this ProviderConfig when loaded.
	Binding Binding `yaml:"-"`
	// BYOK is an instance built with the customer's own key, whose vendor bills the customer:
	// its work is priced by the BYOK entries. It is never read from a file.
	BYOK bool `yaml:"-"`
}

// Supports reports whether this model can express every term a request named.
func (p ProviderConfig) Supports(terms []options.Term) bool {
	return options.Expressible(p.Terms, terms)
}

// Permits reports whether this model may serve a request asking for that data policy. A
// model that has declared nothing permits nothing, since the alternative is answering a
// request that asked to stay away from providers whose policy is unknown.
func (p ProviderConfig) Permits(policy options.DataPolicy) bool {
	return policy.SatisfiedBy(p.DataPolicy) && (p.BAA || !policy.NeedsBAA())
}

// Name is the registry key, for example "deepgram/flux-general-en". It is what a target, a
// priority list, an allowlist and live health name, so every instance of a model answers to
// it, whatever its region.
func (p ProviderConfig) Name() string { return p.Provider + "/" + p.Model }

// instance is what tells two declarations of one model apart: the region each runs in.
type instance struct{ name, region string }

func instanceOf(p ProviderConfig) instance { return instance{name: p.Name(), region: regionOf(p)} }

// String names the instance in an error: the model, then the region.
func (i instance) String() string { return i.name + " in " + i.region }

// Multilingual reports whether the model covers more than one language.
func (p ProviderConfig) Multilingual() bool { return len(p.Languages) > 1 }

// Speaks reports whether the model covers every requested language.
func (p ProviderConfig) Speaks(languages []string) bool {
	for _, wanted := range languages {
		if !slices.Contains(p.Languages, strings.ToLower(wanted)) {
			return false
		}
	}
	return true
}

// Sees reports whether the model accepts every requested input kind besides text.
func (p ProviderConfig) Sees(modalities []string) bool {
	for _, wanted := range modalities {
		if wanted == "" || wanted == "text" {
			continue
		}
		if !slices.Contains(p.InputModalities, wanted) {
			return false
		}
	}
	return true
}

// tier returns the declared tier, defaulting to low-latency.
func (p ProviderConfig) tier() Tier {
	if p.Tier == "" {
		return LowLatency
	}
	return p.Tier
}

// Alias is a capability shortcut such as en-low-latency. It describes the requirements a
// provider must meet, so the candidate list follows from the config rather than from a
// hand-maintained list of names.
type Alias struct {
	// Title is what the shortcut is called where someone picks one, and Description says
	// what it is for. A shortcut with no title is plumbing, such as the one the flow
	// controller runs on, and is not offered as a choice.
	Title       string `yaml:"title"`
	Description string `yaml:"description"`

	RequireInputModalities []string `yaml:"require_input_modalities"`
	// RequireTerms are the terms every candidate must be able to express.
	RequireTerms []options.Term `yaml:"require_terms"`
	// Only names the candidates outright, for the shortcut whose members have nothing
	// declarable in common. It is the exception to everything above: a name here is a
	// judgement about which models are wanted rather than a fact about what they can do,
	// so it goes stale in a way the requirements do not, and a shortcut that can say what
	// it means in requirements should. Empty leaves the choice to them.
	Only []string `yaml:"only"`
	// Languages every candidate must cover.
	Languages []string `yaml:"languages"`
	// Multilingual requires candidates that handle more than one language.
	Multilingual bool `yaml:"multilingual"`
	// RequireRealtime excludes models that are not suitable for the live path.
	RequireRealtime bool `yaml:"require_realtime"`
	// RequireRecorded is the other way round: it excludes the live models, so a whole
	// recording routes to the batch endpoint that is cheaper and more accurate than the
	// same vendor's streaming one rather than being streamed at a socket.
	RequireRecorded bool `yaml:"require_recorded"`
	// RequireTools excludes models that ignore the tools they are offered, for a shortcut
	// an agent holds a conversation on: its tools are how it ends, transfers or looks
	// something up, and a turn answered by such a model does none of that.
	RequireTools bool `yaml:"require_tools"`
	// Tier restricts candidates to one tier. Empty accepts any.
	Tier Tier `yaml:"tier"`
	// Prefer is a "provider/model" that goes ahead of the ranking for as long as it is
	// available. It is how a shortcut names the model it means while keeping the rest of
	// the tier as failover; empty leaves the order to health alone.
	Prefer string `yaml:"prefer"`
	// PreferNext is the "provider/model" that goes ahead of the ranking where Prefer cannot:
	// in a region Prefer is not declared in, and while it is unavailable.
	PreferNext string `yaml:"prefer_next"`
}

// unnamed is the model as a shortcut or a vendor's name reaches it.
func (p ProviderConfig) unnamed() ProviderConfig {
	if p.SeesOnlyWhenNamed {
		p.InputModalities = nil
	}
	return p
}

// matches reports whether a provider satisfies the alias.
func (a Alias) matches(provider ProviderConfig) bool {
	if len(a.Only) > 0 {
		if !slices.Contains(a.Only, provider.Name()) {
			return false
		}
	} else if provider.ExplicitOnly {
		return false
	}
	if a.RequireRealtime && !provider.Realtime {
		return false
	}
	if a.RequireRecorded && provider.Realtime {
		return false
	}
	if a.RequireTools && provider.IgnoresTools {
		return false
	}
	if a.Multilingual && !provider.Multilingual() {
		return false
	}
	if a.Tier != "" && provider.tier() != a.Tier {
		return false
	}
	return provider.Speaks(a.Languages) && provider.Sees(a.RequireInputModalities) && provider.Supports(a.RequireTerms)
}

// ModalityConfig is the capability configuration for one modality.
type ModalityConfig struct {
	Providers []ProviderConfig `yaml:"providers"`
	Aliases   map[string]Alias `yaml:"aliases"`
	// Retired names a model that is no longer offered and the target to ask for instead,
	// so a caller still pinned to it is told where to go rather than that it never existed.
	Retired map[string]string `yaml:"retired"`
	// aliasOrder is the order the aliases were written in, which a map forgets.
	aliasOrder []string
}

// UnmarshalYAML decodes the section and keeps the order its aliases were written in.
func (c *ModalityConfig) UnmarshalYAML(node *yaml.Node) error {
	type plain ModalityConfig
	if err := node.Decode((*plain)(c)); err != nil {
		return err
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value != "aliases" {
			continue
		}
		aliases := node.Content[i+1].Content
		for j := 0; j < len(aliases); j += 2 {
			c.aliasOrder = append(c.aliasOrder, aliases[j].Value)
		}
	}
	return nil
}

// Offered returns the shortcuts that carry a title, in the order the config wrote them.
// Those are the ones someone picking a model is shown.
func (c ModalityConfig) Offered() []string {
	order := c.aliasOrder
	// A config built in code has no written order, so it is offered alphabetically.
	if len(order) == 0 {
		order = slices.Sorted(maps.Keys(c.Aliases))
	}
	var offered []string
	for _, name := range order {
		if c.Aliases[name].Title != "" {
			offered = append(offered, name)
		}
	}
	return offered
}

// Provider returns the first declaration for a "provider/model" name. A model declared once
// per region has one per region, which Instances returns.
func (c ModalityConfig) Provider(name string) (ProviderConfig, bool) {
	for _, provider := range c.Providers {
		if provider.Name() == name {
			return provider, true
		}
	}
	return ProviderConfig{}, false
}

// Members returns the models a shortcut routes over, one declaration per instance, in config
// order and before health or preference orders them. It leaves out the ones only a request that
// needs a BAA reaches. It is nil for a name that is not a shortcut.
func (c ModalityConfig) Members(alias string) []ProviderConfig {
	a, ok := c.Aliases[alias]
	if !ok {
		return nil
	}
	var members []ProviderConfig
	for _, provider := range c.Providers {
		if a.matches(provider) && !provider.HIPAAOnly {
			members = append(members, provider)
		}
	}
	return members
}

// Instances returns every declaration of a "provider/model" name, one per region it runs
// in, in config order.
func (c ModalityConfig) Instances(name string) []ProviderConfig {
	var instances []ProviderConfig
	for _, provider := range c.Providers {
		if provider.Name() == name {
			instances = append(instances, provider)
		}
	}
	return instances
}

// Declares reports whether a vendor is configured here at all, whichever of their models
// it is. It is what tells a priority list naming a vendor from one with a typo in it.
func (c ModalityConfig) Declares(vendor string) bool {
	return slices.ContainsFunc(c.Providers, func(provider ProviderConfig) bool {
		return provider.Provider == vendor
	})
}

// Names reports whether this is something a priority list may hold: a vendor, one of
// their models, or a capability shortcut. A vendor alone names only its models that are not
// reached by name alone, as resolveEntry routes it, so a vendor whose every model is
// explicit_only is refused rather than saved as a list that can never route.
func (c ModalityConfig) Names(target string) bool {
	if _, ok := c.Aliases[target]; ok {
		return true
	}
	if _, ok := c.Provider(target); ok {
		return true
	}
	return slices.ContainsFunc(c.Providers, func(provider ProviderConfig) bool {
		return provider.Provider == target && !provider.ExplicitOnly
	})
}

// Spoken reports whether any of the languages is not English: the one question that decides
// between the English and the multilingual shortcuts for a job that named no target.
func Spoken(languages []string) bool {
	return slices.ContainsFunc(languages, func(language string) bool {
		return language != "" && !strings.HasPrefix(language, "en")
	})
}

// Recorded is the target a whole recording sent to target goes to. A live-only shortcut
// holds streaming models, which a vendor's batch endpoint refuses, so a recording sent to
// one goes to the recorded shortcut for the same languages. A live shortcut that names no
// language (stt-fast) goes by the recording's language hints: English or none, the English
// recorded shortcut; any other, the multilingual one. A provider/model naming a
// streaming-only model is refused, and any other target is its own answer.
func (c ModalityConfig) Recorded(target string, hints []string) (string, error) {
	if provider, ok := c.Provider(target); ok {
		if provider.Realtime {
			return "", Refused(stack.Wrap(fmt.Errorf("the model %q is for live calls: %s", target, c.recordedAdvice())))
		}
		return target, nil
	}
	live, ok := c.Aliases[target]
	if !ok || !live.RequireRealtime {
		return target, nil
	}
	multilingual, languages := live.Multilingual, live.Languages
	if !multilingual && len(languages) == 0 {
		multilingual = Spoken(hints)
		if !multilingual {
			languages = []string{"en"}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Aliases)) {
		alias := c.Aliases[name]
		if alias.RequireRecorded && alias.Multilingual == multilingual && slices.Equal(alias.Languages, languages) {
			return name, nil
		}
	}
	return "", Refused(stack.Wrap(fmt.Errorf("the shortcut %q is for live calls: %s", target, c.recordedAdvice())))
}

// recordedAdvice tells a caller whose recording was refused where one goes.
func (c ModalityConfig) recordedAdvice() string {
	var recorded []string
	for _, name := range slices.Sorted(maps.Keys(c.Aliases)) {
		if c.Aliases[name].RequireRecorded {
			recorded = append(recorded, fmt.Sprintf("%q", name))
		}
	}
	if len(recorded) == 0 {
		return "for a recording, use a batch model"
	}
	return "for a recording, use " + strings.Join(recorded, " or ") + " or a batch model"
}

// UnknownTargetError is a target that names no model or shortcut of this deployment. Instead is
// the target that replaced it when it was retired, and empty otherwise.
type UnknownTargetError struct {
	Target, Instead string
}

func (e *UnknownTargetError) Error() string {
	if e.Instead != "" {
		return fmt.Sprintf("the target %q is retired: use %q", e.Target, e.Instead)
	}
	return fmt.Sprintf("the target %q does not exist", quotes.Value(e.Target))
}

// CheckTarget refuses a target that is neither a provider/model nor a shortcut of this
// deployment, with an UnknownTargetError. An empty target passes, because the router picks one.
// A vendor's name alone is refused: only a priority list may hold one.
func (c ModalityConfig) CheckTarget(target string) error {
	if target == "" || len(c.Instances(target)) > 0 {
		return nil
	}
	return c.checkShortcut(target)
}

// checkShortcut refuses a target that is no shortcut, for a caller that found no instances of it.
func (c ModalityConfig) checkShortcut(target string) error {
	if _, ok := c.Aliases[target]; ok {
		return nil
	}
	return Refused(stack.Wrap(&UnknownTargetError{Target: target, Instead: c.Retired[target]}))
}

// Live refuses a live session pinned to a batch-only model, or to a shortcut every
// candidate of which is one, which the vendor's streaming endpoint would turn away only
// once dialled. It names the live models and shortcuts to use instead. A shortcut with a live
// candidate passes. A vendor in a priority list passes too, because routing keeps it to its live
// models. A target that does not exist passes here: CheckTarget refuses it.
func (c ModalityConfig) Live(target string) error {
	if alias, ok := c.Aliases[target]; ok {
		if !c.batchOnly(alias) {
			return nil
		}
		return Refused(stack.Wrap(fmt.Errorf("the shortcut %q is for recordings: for a live call, %s",
			target, c.liveAdvice(""))))
	}
	provider, ok := c.Provider(target)
	if !ok || provider.Realtime {
		return nil
	}
	return Refused(stack.Wrap(fmt.Errorf("the model %q is a batch model for recordings: for a live call, %s",
		target, c.liveAdvice(provider.Provider))))
}

// batchOnly reports whether a shortcut has candidates and none of them is live. One with
// no candidates at all is left to fail as it always has.
func (c ModalityConfig) batchOnly(alias Alias) bool {
	return slices.ContainsFunc(c.Providers, alias.matches) &&
		!slices.ContainsFunc(c.Providers, func(provider ProviderConfig) bool {
			return provider.Realtime && alias.matches(provider)
		})
}

// liveAdvice tells a caller whose live session was refused where one goes: the vendor's
// live models, then the live shortcuts offered.
func (c ModalityConfig) liveAdvice(vendor string) string {
	var live []string
	for _, candidate := range c.Providers {
		if candidate.Provider == vendor && candidate.Realtime {
			if name := fmt.Sprintf("%q", candidate.Name()); !slices.Contains(live, name) {
				live = append(live, name)
			}
		}
	}
	for _, name := range c.Offered() {
		if c.Aliases[name].RequireRealtime {
			live = append(live, fmt.Sprintf("%q", name))
		}
	}
	if len(live) == 0 {
		return "use a live model"
	}
	return "use " + strings.Join(live, " or ")
}

// Meets reports whether any model here could serve a request asking for that data policy,
// in the region it names. A policy nothing meets is worth refusing when it is written down,
// since every request made under it afterwards would be refused anyway. Each binding is
// evaluated on its own guarantees — never unioning guarantees across separate bindings.
func (c ModalityConfig) Meets(policy options.DataPolicy) bool {
	if !policy.Asks() {
		return true
	}
	now := time.Now().UTC()
	return slices.ContainsFunc(c.Providers, func(provider ProviderConfig) bool {
		region := policy.Region
		if region == "" {
			region = regionOf(provider)
		}
		eff := EffectivePolicyFor(region, policy, policy.NeedsBAA(), "")
		return EvaluateBinding(provider, eff, now).Allowed
	})
}

// Expresses reports whether any model here can express every one of those terms, which is
// the same question serving() asks of a request's candidates.
func (c ModalityConfig) Expresses(terms []options.Term) bool {
	if len(terms) == 0 {
		return true
	}
	return slices.ContainsFunc(c.Providers, func(provider ProviderConfig) bool {
		return provider.Supports(terms)
	})
}

// Validate reports the first problem that would make routing decisions meaningless.
func (c ModalityConfig) Validate() error {
	if err := c.validate(); err != nil {
		return fmt.Errorf("routing: %w", err)
	}
	return nil
}

func (c ModalityConfig) validate() error {
	if len(c.Providers) == 0 {
		return errors.New("config must declare at least one provider")
	}

	seen := make(map[instance]struct{}, len(c.Providers))
	seenBindings := make(map[string]struct{}, len(c.Providers))
	modelExplicit := make(map[string]bool, len(c.Providers))
	for _, provider := range c.Providers {
		if provider.Provider == "" || provider.Model == "" {
			return errors.New("every provider needs a provider and a model")
		}
		if prev, seenStyle := modelExplicit[provider.Name()]; seenStyle && prev != provider.Binding.Explicit {
			return fmt.Errorf("%s mixes legacy region declarations and serving profiles", provider.Name())
		}
		modelExplicit[provider.Name()] = provider.Binding.Explicit
		if len(provider.Languages) == 0 {
			return fmt.Errorf("%s declares no languages", provider.Name())
		}
		if provider.Tier != "" && provider.Tier != LowLatency && provider.Tier != HighQuality {
			return fmt.Errorf("%s declares unknown tier %q", provider.Name(), provider.Tier)
		}
		if provider.Region != "" && !pricing.ValidRegion(provider.Region) {
			return fmt.Errorf("%s declares the region %q: a region is a letter and up to 31 of a-z, 0-9 and hyphens, such as %s",
				provider.Name(), provider.Region, pricing.RegionUS)
		}
		if provider.DataPolicy != (options.DataHandling{}) && !provider.DataPolicy.Valid() {
			return fmt.Errorf("%s declares a data policy of %q and %q, which a request cannot be compared against",
				provider.Name(), provider.DataPolicy.TrainsOnData, provider.DataPolicy.Retention)
		}
		for _, tier := range slices.Sorted(maps.Keys(provider.Price.ServiceTiers)) {
			if factor := provider.Price.ServiceTiers[tier]; factor <= 0 {
				return fmt.Errorf("%s prices service tier %s at %v times its rates, which must be above zero", provider.Name(), tier, factor)
			}
		}
		if provider.Endpoint != "" {
			endpoint, err := url.Parse(provider.Endpoint)
			scheme := ""
			if err == nil {
				scheme = endpoint.Scheme
			}
			if err != nil || (scheme != "https" && scheme != "http" && scheme != "wss" && scheme != "ws") || endpoint.Host == "" {
				return fmt.Errorf("%s declares the endpoint %q: an endpoint is the base URL of the instance's API, such as https://eu.api.example.com/v1",
					instanceOf(provider), provider.Endpoint)
			}
		}
		if provider.APIKeyEnv != "" && !envName.MatchString(provider.APIKeyEnv) {
			return fmt.Errorf("%s declares api_key_env %q: it names an environment variable, such as ANTHROPIC_EU_API_KEY",
				instanceOf(provider), provider.APIKeyEnv)
		}
		voices := make(map[string]struct{}, len(provider.Voices))
		defaults := 0
		for _, voice := range provider.Voices {
			if voice.ID == "" || voice.Name == "" {
				return fmt.Errorf("%s declares a voice without both id and name", provider.Name())
			}
			if _, duplicate := voices[voice.ID]; duplicate {
				return fmt.Errorf("%s declares voice %q twice", provider.Name(), voice.ID)
			}
			voices[voice.ID] = struct{}{}
			if voice.Default {
				defaults++
			}
		}
		if defaults > 1 {
			return fmt.Errorf("%s declares %d default voices, at most one is allowed", provider.Name(), defaults)
		}
		if provider.Binding.Explicit {
			if provider.Binding.ID == "" {
				return fmt.Errorf("%s declares an explicit binding with no id", instanceOf(provider))
			}
			if _, duplicate := seenBindings[provider.Binding.ID]; duplicate {
				return fmt.Errorf("%s declares duplicate binding %q", instanceOf(provider), provider.Binding.ID)
			}
			seenBindings[provider.Binding.ID] = struct{}{}
		} else {
			if _, duplicate := seen[instanceOf(provider)]; duplicate {
				return fmt.Errorf("%s is declared twice", instanceOf(provider))
			}
			seen[instanceOf(provider)] = struct{}{}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(c.Aliases)) {
		alias := c.Aliases[name]
		if !slices.ContainsFunc(c.Providers, alias.matches) {
			return fmt.Errorf("alias %s matches no provider", name)
		}
		// A name nobody answers to would quietly shrink the shortcut instead of failing,
		// which is the one way naming candidates is worse than describing them.
		for _, only := range alias.Only {
			named, ok := c.Provider(only)
			if !ok {
				return fmt.Errorf("alias %s names %s, which is not declared", name, only)
			}
			if !alias.matches(named) {
				return fmt.Errorf("alias %s names %s, which does not meet its own requirements", name, only)
			}
		}
		for _, pin := range []string{alias.Prefer, alias.PreferNext} {
			if pin == "" {
				continue
			}
			// A pin that no candidate answers to would be silently ignored, which is the one
			// way this config can lie about where a request goes.
			preferred, ok := c.Provider(pin)
			if !ok {
				return fmt.Errorf("alias %s prefers %s, which is not declared", name, pin)
			}
			if !alias.matches(preferred) {
				return fmt.Errorf("alias %s prefers %s, which does not meet its own requirements", name, pin)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(c.Retired)) {
		if c.declares(name) {
			return fmt.Errorf("%s is retired and still declared", name)
		}
		if instead := c.Retired[name]; !c.declares(instead) {
			return fmt.Errorf("%s is retired for %s, which is not declared", name, instead)
		}
	}
	return nil
}

// declares reports whether target is a provider/model or a shortcut of this modality.
func (c ModalityConfig) declares(target string) bool {
	if _, ok := c.Provider(target); ok {
		return true
	}
	_, ok := c.Aliases[target]
	return ok
}

// Config is the whole capability configuration, one section per modality. A modality the
// deployment does not serve is simply absent.
type Config map[Modality]ModalityConfig

// DefaultConfig returns the built-in configuration.
func DefaultConfig() (Config, error) { return LoadConfig("") }

// LoadConfig reads a configuration file, or the built-in default when path is empty.
func LoadConfig(path string) (Config, error) {
	raw, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	return parseConfig(raw)
}

func readConfig(path string) ([]byte, error) {
	if path == "" {
		raw, err := defaultConfigFS.ReadFile("router.yaml")
		if err != nil {
			return nil, fmt.Errorf("routing: read default config: %w", err)
		}
		return raw, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("routing: read config %s: %w", path, err)
	}
	return raw, nil
}

func parseConfig(raw []byte) (Config, error) {
	config, _, err := parseFile(raw)
	return config, err
}

// parseFile is a config and the vendors its hipaa_providers names.
func parseFile(raw []byte) (Config, BAAs, error) {
	return parseFileWithAccounts(raw, nil)
}

func parseFileWithAccounts(raw []byte, accounts *ProviderAccountsConfig) (Config, BAAs, error) {
	var file struct {
		BAAs     BAAs                      `yaml:"hipaa_providers"`
		Sections map[string]ModalityConfig `yaml:",inline"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, nil, fmt.Errorf("routing: parse config: %w", err)
	}
	config := make(Config, len(file.Sections))
	for modality, section := range file.Sections {
		expanded, err := expandProvidersWithAccounts(Modality(modality), section.Providers, accounts)
		if err != nil {
			return nil, nil, fmt.Errorf("routing: %s: %w", modality, err)
		}
		section.Providers = expanded
		config[Modality(modality)] = section
	}
	if err := config.Validate(); err != nil {
		return nil, nil, err
	}
	for _, vendor := range file.BAAs {
		if !config.coverByBAA(vendor) && !slices.Contains(unroutedVendors, vendor) {
			return nil, nil, fmt.Errorf("routing: hipaa_providers names %q, which serves no model of this config and is none of %s",
				vendor, strings.Join(unroutedVendors, ", "))
		}
	}
	return config, file.BAAs, nil
}

// expandRegions turns any provider entry with a regions map into one ProviderConfig per
// region, keeping pricing.DefaultRegion first when present so single-instance lookups stay
// deterministic. Entries without regions default an empty Region to pricing.DefaultRegion.
func expandRegions(providers []ProviderConfig) ([]ProviderConfig, error) {
	expanded := make([]ProviderConfig, 0, len(providers))
	for _, provider := range providers {
		if len(provider.Regions) == 0 {
			if provider.Region == "" {
				provider.Region = pricing.DefaultRegion
			}
			expanded = append(expanded, provider)
			continue
		}
		if provider.Region != "" || provider.Endpoint != "" || provider.APIKeyEnv != "" {
			return nil, fmt.Errorf("%s cannot declare both regions and region, endpoint or api_key_env", provider.Name())
		}
		regions := slices.Sorted(maps.Keys(provider.Regions))
		if idx := slices.Index(regions, pricing.DefaultRegion); idx > 0 {
			copy(regions[1:idx+1], regions[:idx])
			regions[0] = pricing.DefaultRegion
		}
		for _, region := range regions {
			endpoint := provider.Regions[region]
			instance := provider
			instance.Regions = nil
			instance.Region = region
			instance.Endpoint = endpoint.Endpoint
			instance.APIKeyEnv = endpoint.APIKeyEnv
			expanded = append(expanded, instance)
		}
	}
	return expanded, nil
}

// coverByBAA marks every legacy model of vendor as under a business associate agreement, and
// reports whether vendor serves any model in this config. Explicit bindings carry their own
// verified BAA status from provider accounts and never inherit vendor-wide BAA coverage.
func (c Config) coverByBAA(vendor string) bool {
	found := false
	for _, section := range c {
		for i := range section.Providers {
			if section.Providers[i].Provider == vendor {
				found = true
				if !section.Providers[i].Binding.Explicit {
					section.Providers[i].BAA = true
				}
			}
		}
	}
	return found
}

// Validate checks every modality section.
func (c Config) Validate() error {
	if len(c) == 0 {
		return errors.New("routing: config must declare at least one modality")
	}
	// Sorted so a config with two broken sections always reports the same one.
	for _, modality := range slices.Sorted(maps.Keys(c)) {
		if err := c[modality].validate(); err != nil {
			return fmt.Errorf("routing: %s: %w", modality, err)
		}
		// Speech in, speech out and the models that do both are the modalities a data
		// policy can be asked of, so they are the ones where every model has to have said
		// what happens to what it is sent. An undeclared model would not answer such a
		// request anyway; failing here is how that is found out when the provider is
		// added rather than when a customer asks.
		if modality != STT && modality != TTS && modality != STS {
			continue
		}
		for _, provider := range c[modality].Providers {
			if !provider.DataPolicy.Declared() {
				return fmt.Errorf("routing: %s: %s declares no data_policy", modality, provider.Name())
			}
		}
	}
	return nil
}
