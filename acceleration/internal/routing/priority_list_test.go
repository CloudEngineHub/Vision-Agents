package routing

import (
	"context"
	"log/slog"
	"slices"
	"sync/atomic"
)

// countedModels is heldModels that counts every lookup of a customer's model.
type countedModels struct {
	heldModels
	lookups *atomic.Int64
}

func (m countedModels) CustomModel(ctx context.Context, customerID, name string) (ProviderConfig, Endpoint, error) {
	m.lookups.Add(1)
	return m.heldModels.CustomModel(ctx, customerID, name)
}

// llmRouterCounting is an LLM router that serves the customer's model "held" and counts each
// lookup of a customer's model in lookups.
func (s *RoutingSuite) llmRouterCounting(lookups *atomic.Int64) *Router[*stubProvider] {
	registry := NewRegistry[*stubProvider]()
	registry.Register(CustomProvider, func(spec Spec) (*stubProvider, error) { return &stubProvider{model: spec.Model}, nil })
	router, err := New(Options[*stubProvider]{
		Modality: LLM, Config: s.config(), Registry: registry, Models: countedModels{lookups: lookups},
		Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

// heldLast is a priority list of n entries: models the customer does not have, then "custom/held".
func heldLast(n int) []string {
	return append(slices.Repeat([]string{"custom/absent"}, n-1), "custom/held")
}

func (s *RoutingSuite) TestAPriorityListLongerThanTheLimitIsRefusedBeforeAnyEntryIsLookedUp() {
	var lookups atomic.Int64
	router := s.llmRouterCounting(&lookups)

	providers := heldLast(MaxPriorityList + 1)
	_, _, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: providers[0], Providers: providers})

	s.Require().Error(err)
	s.ErrorIs(err, ErrRequest)
	s.Equal("providers must have 16 items or fewer", err.Error())
	s.Zero(lookups.Load())

	_, err = router.Candidates(s.ctx, Request{CustomerID: "acme", Providers: providers})
	s.ErrorIs(err, ErrRequest, "a fallback walks Candidates, and is refused the same way")
	s.Zero(lookups.Load())
}

func (s *RoutingSuite) TestAPriorityListAtTheLimitStillRoutes() {
	var lookups atomic.Int64
	router := s.llmRouterCounting(&lookups)

	providers := heldLast(MaxPriorityList)
	_, config, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: providers[0], Providers: providers})

	s.Require().NoError(err)
	s.Equal(CustomProvider+"/held", config.Name())
}
