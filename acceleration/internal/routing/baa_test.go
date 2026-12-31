package routing

import (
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
