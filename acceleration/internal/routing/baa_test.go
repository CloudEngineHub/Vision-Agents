package routing

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

const baaConfig = `
hipaa_providers: [%s]
llm:
  providers:
    - { provider: signed, model: m, languages: [en] }
    - { provider: unsigned, model: m, languages: [en] }
`

func (s *RoutingSuite) TestOnlyAVendorTheConfigNamesIsUnderABAA() {
	yes := true
	config, err := parseConfig([]byte(strings.Replace(baaConfig, "%s", "signed", 1)))
	s.Require().NoError(err)
	s.Len(config, 1, "the list is not a modality")

	kept, err := permitted([]Candidate{{Config: config[LLM].Providers[1]}, {Config: config[LLM].Providers[0]}},
		options.DataPolicy{HIPAA: &yes})

	s.Require().NoError(err)
	s.Equal([]string{"signed/m"}, names(kept))
}

func (s *RoutingSuite) TestABAAWithAVendorTheConfigDoesNotHaveIsRefused() {
	_, err := parseConfig([]byte(strings.Replace(baaConfig, "%s", "sigend", 1)))

	s.ErrorContains(err, `hipaa_providers names "sigend"`)
}

// The vendors of sandboxes, memory and knowledge bases serve no model, and sign agreements too.
func (s *RoutingSuite) TestABAAWithAVendorNoRouterReachesIsRead() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(strings.Replace(baaConfig, "%s", "signed, turbopuffer", 1)), 0o600))

	signed, err := LoadBAAs(path)

	s.Require().NoError(err)
	s.True(signed.Cover("turbopuffer"))
	s.False(signed.Cover("mem0"))
}

func (s *RoutingSuite) TestTheBuiltInListNamesOnlyTheVendorsThatSigned() {
	signed, err := LoadBAAs("")

	s.Require().NoError(err)
	s.Equal(BAAs{"openai", "vertex", "turbopuffer", "typesafe", "deepgram"}, signed)
}

func (s *RoutingSuite) TestDeepgramIsUnderABAAInUSAndEU() {
	config, err := DefaultConfig()
	s.Require().NoError(err)

	var us, eu int
	for _, provider := range config[STT].Providers {
		if provider.Provider != "deepgram" {
			continue
		}
		s.True(provider.BAA, provider.Name())
		s.Equal(options.ClaimNo, provider.DataPolicy.TrainsOnData, provider.Name())
		s.Equal(options.RetentionNone, provider.DataPolicy.Retention, provider.Name())
		switch provider.Region {
		case "", pricing.RegionUS:
			us++
		case pricing.RegionEU:
			eu++
		}
	}
	s.Positive(us, "Deepgram US STT models are covered")
	s.Positive(eu, "Deepgram EU STT models are covered")

	registry := NewRegistry[*stubProvider]()
	for _, provider := range config[STT].Providers {
		registry.Register(provider.Provider, func(Spec) (*stubProvider, error) { return &stubProvider{}, nil }, OverrideBaseURL, OverrideAPIKey)
	}
	router, err := New(Options[*stubProvider]{
		Modality: STT,
		Config:   config[STT],
		Registry: registry,
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	yes := true
	zdrHIPAA := options.DataPolicy{HIPAA: &yes, Retention: options.RetentionNone}
	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		live, err := router.Candidates(s.ctx, Request{
			CustomerID: "acme",
			Target:     "stt-fast",
			Region:     region,
			DataPolicy: zdrHIPAA,
		})
		s.Require().NoError(err)
		live, err = permitted(live, zdrHIPAA)
		s.Require().NoError(err)
		live, err = regional(live, region)
		s.Require().NoError(err)
		s.Equal([]string{"deepgram/flux-general-en", "deepgram/flux-general-multi"}, names(live), "stt-fast in %s", region)

		batch, err := router.Candidates(s.ctx, Request{
			CustomerID: "acme",
			Target:     "en-recorded",
			Region:     region,
			DataPolicy: zdrHIPAA,
		})
		s.Require().NoError(err)
		batch, err = permitted(batch, zdrHIPAA)
		s.Require().NoError(err)
		batch, err = regional(batch, region)
		s.Require().NoError(err)
		s.Equal([]string{"deepgram/nova-3"}, names(batch), "en-recorded in %s", region)
	}
}

func (s *RoutingSuite) TestTypeSafeIsUnderABAAInTheUSOnly() {
	config, err := DefaultConfig()
	s.Require().NoError(err)

	var found int
	for _, provider := range config[DecisionModel].Providers {
		if provider.Provider != "typesafe" {
			continue
		}
		found++
		s.True(provider.BAA, provider.Name())
		s.Equal(pricing.RegionUS, provider.Region, provider.Name())
	}
	s.Equal(1, found)

	registry := NewRegistry[*stubProvider]()
	for _, provider := range config[DecisionModel].Providers {
		registry.Register(provider.Provider, func(Spec) (*stubProvider, error) { return &stubProvider{}, nil }, OverrideBaseURL, OverrideAPIKey)
	}
	s.T().Setenv("OPENAI_EU_API_KEY", "eu-key")
	router, err := New(Options[*stubProvider]{
		Modality: DecisionModel,
		Config:   config[DecisionModel],
		Registry: registry,
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	yes := true
	zdrHIPAA := options.DataPolicy{HIPAA: &yes, Retention: options.RetentionNone}

	inUS, err := router.InRegion(s.ctx, "typesafe/jev-latest", pricing.RegionUS, nil)
	s.Require().NoError(err)
	s.True(inUS)

	inEU, err := router.InRegion(s.ctx, "typesafe/jev-latest", pricing.RegionEU, nil)
	s.Require().NoError(err)
	s.False(inEU, "agents restricted to EU must never route to TypeSafe's US endpoint")

	all, err := router.Candidates(s.ctx, Request{
		CustomerID: "acme",
		Target:     "classify-guardrail",
		DataPolicy: zdrHIPAA,
	})
	s.Require().NoError(err)

	hipaaAllowed, err := permitted(all, zdrHIPAA)
	s.Require().NoError(err)

	usGuardrail, err := regional(hipaaAllowed, pricing.RegionUS)
	s.Require().NoError(err)
	s.Equal([]string{"typesafe/jev-latest", "openai/gpt-6-luna"}, names(usGuardrail))

	euGuardrail, err := regional(hipaaAllowed, pricing.RegionEU)
	s.Require().NoError(err)
	s.Equal([]string{"openai/gpt-6-luna"}, names(euGuardrail),
		"EU HIPAA guardrails use OpenAI EU with ZDR and never TypeSafe")
}

func (s *RoutingSuite) TestARequestNoVendorUnderABAACanServeIsRefused() {
	yes := true
	_, err := permitted([]Candidate{{Config: ProviderConfig{Provider: "lush", Model: "multi", DataPolicy: discard}}},
		options.DataPolicy{HIPAA: &yes, Retention: options.RetentionNone})

	s.ErrorContains(err, "no model for the request meets the data policy: hipaa true")
}

// The account behind a customer's key is theirs: neither our agreement nor our zero retention
// is on it, so the deployment's instance answers.
func (s *RoutingSuite) TestACustomersOwnKeyIsNotUnderOurAgreements() {
	yes := true
	first, second := failoverVendors()
	keys := keptKeys{"acme/" + first + "/" + pricing.DefaultRegion: "theirs"}
	router := s.failoverRouter(first, second, keys, starting(nil))
	router.config.Providers[0].BAA = true
	router.config.Providers[0].DataPolicy.OwnKeyRetention = "30d"

	for name, asked := range map[string]struct {
		policy options.DataPolicy
		own    bool
	}{
		"nothing":        {options.DataPolicy{}, true},
		"thirty days":    {options.DataPolicy{Retention: "30d"}, true},
		"zero retention": {options.DataPolicy{Retention: options.RetentionNone}, false},
		"a baa":          {options.DataPolicy{HIPAA: &yes}, false},
	} {
		_, config, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: first + "/m", DataPolicy: asked.policy})
		s.Require().NoError(err, name)
		s.Equal(asked.own, config.BYOK, name)
	}
}

// Every request a session makes carries its attribution, so the rule holds for one that asks for
// no data policy of its own, as a search or a guardrail's check does.
func (s *RoutingSuite) TestWorkAttributedToASessionUnderABAAGoesOnlyToAVendorWithOne() {
	first, second := failoverVendors()
	router := s.failoverRouter(first, second, nil, starting(nil))
	router.config.Providers[1].BAA = true
	router.config.Aliases = map[string]Alias{"both": {Languages: []string{"en"}, Prefer: first + "/m"}}

	_, free, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: "both"})
	s.Require().NoError(err)
	s.Require().Equal(first, free.Provider)

	_, held, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: "both", Attribution: Attribution{HIPAA: true}})

	s.Require().NoError(err)
	s.Equal(second, held.Provider)
}

// withADearerRoute is a router whose shortcut has an ordinary model first and one kept to
// requests that need a BAA.
func (s *RoutingSuite) withADearerRoute() (router *Router[*stubProvider], ordinary, covered string) {
	ordinary, covered = failoverVendors()
	router = s.failoverRouter(ordinary, covered, nil, starting(nil))
	router.config.Providers[1].BAA, router.config.Providers[1].HIPAAOnly = true, true
	router.config.Aliases = map[string]Alias{"both": {Languages: []string{"en"}}}
	return router, ordinary, covered
}

func (s *RoutingSuite) TestAHIPAAOnlyModelIsLeftOutOfAShortcutUnlessTheRequestNeedsABAA() {
	yes := true
	router, ordinary, covered := s.withADearerRoute()

	free, err := router.Candidates(s.ctx, Request{CustomerID: "acme", Target: "both"})
	s.Require().NoError(err)
	s.Equal([]string{ordinary + "/m"}, names(free))

	for _, needs := range []Request{{DataPolicy: options.DataPolicy{HIPAA: &yes}}, {Attribution: Attribution{HIPAA: true}}} {
		needs.CustomerID, needs.Target = "acme", "both"
		_, held, err := router.Select(s.ctx, needs)
		s.Require().NoError(err)
		s.Equal(covered, held.Provider)
	}
}

func (s *RoutingSuite) TestAHIPAAOnlyModelIsLeftOutOfAShortcutInAPriorityList() {
	router, ordinary, _ := s.withADearerRoute()

	chain, err := router.Candidates(s.ctx, Request{CustomerID: "acme", Providers: []string{"both"}})

	s.Require().NoError(err)
	s.Equal([]string{ordinary + "/m"}, names(chain))
}

func (s *RoutingSuite) TestAnyRequestMayNameAHIPAAOnlyModelOrItsVendor() {
	router, _, covered := s.withADearerRoute()

	for _, request := range []Request{{Target: covered + "/m"}, {Providers: []string{covered + "/m"}}, {Providers: []string{covered}}} {
		request.CustomerID = "acme"
		_, config, err := router.Select(s.ctx, request)
		s.Require().NoError(err)
		s.Equal(covered, config.Provider)
	}
}

func (s *RoutingSuite) TestAShortcutOfOnlyHIPAAOnlyModelsIsRefusedToAnyOtherRequest() {
	router, ordinary, covered := s.withADearerRoute()
	router.config.Aliases["held"] = Alias{Only: []string{covered + "/m"}}
	s.Require().NotEqual(ordinary, covered)

	_, _, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: "held"})

	s.ErrorIs(err, ErrRequest)
	s.ErrorContains(err, "has only models for a request with hipaa")
}

func (s *RoutingSuite) TestAPriorityListOfOnlyHIPAAOnlyShortcutsIsRefusedToAnyOtherRequest() {
	router, _, covered := s.withADearerRoute()
	router.config.Aliases["held"] = Alias{Only: []string{covered + "/m"}}

	_, _, err := router.Select(s.ctx, Request{CustomerID: "acme", Providers: []string{"held"}})

	s.ErrorIs(err, ErrRequest)
	s.ErrorContains(err, "has only models for a request with hipaa")
}

// What a save is told has to be what the session is then given.
func (s *RoutingSuite) TestAShortcutMeetsWithAHIPAAOnlyModelOnlyWhatNeedsABAA() {
	yes := true
	router, _, covered := s.withADearerRoute()
	router.config.Aliases["held"] = Alias{Only: []string{covered + "/m"}}

	met, err := router.Meets(s.ctx, "acme", "held", "", options.DataPolicy{HIPAA: &yes})
	s.Require().NoError(err)
	s.True(met)

	met, err = router.Meets(s.ctx, "acme", "held", "", options.DataPolicy{Retention: options.RetentionNone})
	s.Require().NoError(err)
	s.False(met)

	in, err := router.InRegion(s.ctx, "held", "", nil)
	s.Require().NoError(err)
	s.False(in)
}

// Google signs a BAA for Google Cloud and not for the Gemini API, though the models are the same.
func (s *RoutingSuite) TestGoogleIsUnderABAAOnGoogleCloudAndNotOnTheGeminiAPI() {
	config, err := DefaultConfig()
	s.Require().NoError(err)

	cloud := 0
	for modality, section := range config {
		for _, provider := range section.Providers {
			switch provider.Provider {
			case "gemini":
				s.False(provider.BAA, "%s %s", modality, provider.Name())
			case "vertex":
				cloud++
				s.True(provider.BAA, "%s %s", modality, provider.Name())
				s.True(provider.HIPAAOnly, "%s %s costs more than the same model elsewhere", modality, provider.Name())
			}
		}
	}
	s.NotZero(cloud)
}

// Every shortcut a conversation runs on has to have somewhere to send a hipaa agent, in each
// region agents are kept in.
func (s *RoutingSuite) TestEverySpeechShortcutServesAHIPAAAgentInTheUSAndTheEU() {
	config, err := DefaultConfig()
	s.Require().NoError(err)

	for _, modality := range []Modality{STT, TTS} {
		for name, alias := range config[modality].Aliases {
			if modality == TTS && alias.RequireRecorded {
				continue
			}
			for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
				s.True(slices.ContainsFunc(config[modality].Providers, func(provider ProviderConfig) bool {
					return provider.BAA && regionOf(provider) == region && alias.matches(provider)
				}), "%s %s in %s", modality, name, region)
			}
		}
	}
}

func (s *RoutingSuite) TestHIPAAConversationalAndOCRShortcutsHaveCrossVendorFallbacksInUSAndEU() {
	config, err := DefaultConfig()
	s.Require().NoError(err)

	vendorsFor := func(modality Modality, shortcut, region string, hipaa bool) []string {
		alias, ok := config[modality].Aliases[shortcut]
		s.Require().True(ok, "%s missing shortcut %s", modality, shortcut)
		seen := map[string]bool{}
		for _, provider := range config[modality].Providers {
			if regionOf(provider) != region || !alias.matches(provider) {
				continue
			}
			if hipaa && !provider.BAA {
				continue
			}
			if !hipaa && provider.HIPAAOnly {
				continue
			}
			seen[provider.Provider] = true
		}
		vendors := make([]string, 0, len(seen))
		for vendor := range seen {
			vendors = append(vendors, vendor)
		}
		slices.Sort(vendors)
		return vendors
	}

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		s.Equal([]string{"openai", "vertex"}, vendorsFor(LLM, "llm-conversational", region, true), "llm-conversational HIPAA in %s", region)
		s.NotContains(vendorsFor(LLM, "llm-conversational", region, false), "vertex", "vertex stays hipaa_only for llm-conversational in %s", region)

		for _, shortcut := range []string{"ocr-default", "ocr-vision", "ocr-figures"} {
			s.Equal([]string{"openai", "vertex"}, vendorsFor(OCR, shortcut, region, true), "%s HIPAA in %s", shortcut, region)
			s.NotContains(vendorsFor(OCR, shortcut, region, false), "vertex", "vertex stays hipaa_only for %s in %s", shortcut, region)
		}
	}
}
