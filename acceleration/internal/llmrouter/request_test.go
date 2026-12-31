package llmrouter

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/mock"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type RequestBuilderSuite struct {
	suite.Suite
}

func TestRequestBuilderSuite(t *testing.T) {
	suite.Run(t, new(RequestBuilderSuite))
}

func testRequest(customerID, target string) Request {
	return Direct(customerID, options.DataPolicy{}, target)
}

func testRegionalRequest(customerID, region, target string) Request {
	return ForAgent(customerID, region, options.DataPolicy{}, target)
}

func (s *RequestBuilderSuite) policyRouter(screen Screen) *Router {
	registry := NewRegistry()
	for _, name := range []string{"open-us", "baa-us", "baa-eu"} {
		registry.Register(name, func(spec routing.Spec) (Provider, error) {
			return Started(mock.New(mock.Options{Model: spec.Model}))
		}, routing.OverrideBaseURL)
	}
	discards := options.DataHandling{TrainsOnData: options.ClaimNo, Retention: options.RetentionNone}
	keeps := options.DataHandling{TrainsOnData: options.ClaimYes, Retention: options.Retention("30d")}
	router, err := New(Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "open-us", Model: "m", Languages: []string{"en"}, Region: pricing.RegionUS, DataPolicy: keeps},
				{Provider: "baa-us", Model: "m", Languages: []string{"en"}, Region: pricing.RegionUS, DataPolicy: discards, BAA: true},
				{Provider: "baa-eu", Model: "m", Languages: []string{"en"}, Region: pricing.RegionEU, Endpoint: "https://eu.example.invalid", DataPolicy: discards, BAA: true},
			},
			Aliases: map[string]routing.Alias{
				"llm-fast": {Languages: []string{"en"}},
			},
		},
		Registry: registry,
		Screen:   screen,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

func (s *RequestBuilderSuite) TestAZeroRequestIsRefusedByStart() {
	router := s.policyRouter(nil)

	_, err := router.Start(s.T().Context(), Request{})
	s.Require().Error(err)
	s.Contains(err.Error(), "ForConfig")
}

func (s *RequestBuilderSuite) TestForConfigEnforcesAgentRegionHIPAAAndDataPolicy() {
	router := s.policyRouter(nil)
	no := false
	config := store.AgentConfig{
		CustomerID: "acme",
		Region:     pricing.RegionEU,
		HIPAA:      true,
		Models: store.AgentModels{
			LLMDataPolicy: store.PolicyDataPolicy{
				AllowTraining: &no,
				Retention:     options.RetentionNone,
			},
		},
	}

	session, err := router.Start(s.T().Context(), ForConfig(config, "llm-fast"))
	s.Require().NoError(err)
	defer session.Close()

	s.Equal("baa-eu", session.Provider())
}

func (s *RequestBuilderSuite) TestForConfigDefaultsEmptyRegionToUS() {
	config := store.AgentConfig{CustomerID: "acme"}

	req := ForConfig(config, "llm-fast")
	s.Equal(pricing.DefaultRegion, req.Region())
}

func (s *RequestBuilderSuite) TestForOwnerPropagatesAttributionHIPAAIntoDataPolicy() {
	router := s.policyRouter(nil)
	owner := routing.Owner{
		CustomerID:  "acme",
		Region:      pricing.RegionEU,
		Attribution: routing.Attribution{HIPAA: true},
	}

	session, err := router.Start(s.T().Context(), ForOwner(owner, options.DataPolicy{}, "llm-fast"))
	s.Require().NoError(err)
	defer session.Close()

	s.Equal("baa-eu", session.Provider())
}

func (s *RequestBuilderSuite) TestForAgentPreservesConflictBetweenRegionAndDataPolicyRegion() {
	router := s.policyRouter(nil)

	_, err := router.Start(s.T().Context(), ForAgent("acme", pricing.RegionUS, options.DataPolicy{Region: pricing.RegionEU}, "llm-fast"))
	s.Require().ErrorIs(err, options.ErrRegionConflict)
}

func (s *RequestBuilderSuite) TestStartPropagatesRequestHIPAAIntoOwnerAttributionForScreening() {
	var screened routing.Owner
	router := s.policyRouter(func(_ context.Context, owner routing.Owner, _ []llm.Message) <-chan error {
		screened = owner
		return nil
	})
	yes := true

	session, err := router.Start(s.T().Context(), Direct("acme", options.DataPolicy{HIPAA: &yes, Region: pricing.RegionEU}, "llm-fast"))
	s.Require().NoError(err)
	defer session.Close()

	stream, err := session.Create(s.T().Context(), llm.ResponseParams{
		Input: []llm.Message{{Role: llm.User, Content: "hello"}},
	})
	s.Require().NoError(err)
	_, err = llm.Collect(stream)
	s.Require().NoError(err)

	s.True(screened.Attribution.HIPAA, "prompt-injection screening must inherit request-level HIPAA")
	s.Equal(pricing.RegionEU, screened.Region)
}
