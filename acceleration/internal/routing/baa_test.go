package routing

import (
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
