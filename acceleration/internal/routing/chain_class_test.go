package routing

import (
	"context"
	"errors"
	"log/slog"
)

// heldModels is a customer with two models: "held" works, and "unreadable" fails because its
// lookup breaks on the deployment's side. Every other name is refused.
type heldModels struct{}

var errStoreDown = errors.New("store: custom model: connection refused to db.internal:5432")

func (heldModels) CustomModel(_ context.Context, _, name string) (ProviderConfig, Endpoint, error) {
	switch name {
	case "held":
		return ProviderConfig{Provider: CustomProvider, Model: name}, Endpoint{BaseURL: "https://models.example.com/v1", Model: name}, nil
	case "unreadable":
		return ProviderConfig{}, Endpoint{}, errStoreDown
	}
	return ProviderConfig{}, Endpoint{}, Refused(errors.New(`routing: "custom/` + name + `" is not one of this customer's models`))
}

func (s *RoutingSuite) TestAPriorityListKeepsTheClassOfEachEntrysError() {
	registry := NewRegistry[*stubProvider]()
	registry.Register(CustomProvider, func(spec Spec) (*stubProvider, error) { return &stubProvider{model: spec.Model}, nil })
	router, err := New(Options[*stubProvider]{
		Modality: LLM, Config: s.config(), Registry: registry, Models: heldModels{}, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	start := func(providers ...string) error {
		_, _, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: providers[0], Providers: providers})
		return err
	}

	for name, test := range map[string]struct {
		providers []string
		refused   bool
	}{
		"an entry that failed beside one that was refused": {[]string{"custom/unreadable", "custom/absent"}, false},
		"a refused entry before one that failed":           {[]string{"custom/absent", "custom/unreadable"}, false},
		"an entry that failed alone":                       {[]string{"custom/unreadable"}, false},
		"every entry refused":                              {[]string{"custom/absent", "custom/missing"}, true},
	} {
		err := start(test.providers...)
		s.Require().Error(err, name)
		s.Equal(test.refused, errors.Is(err, ErrRequest), name)
	}
	s.NoError(start("custom/absent", "custom/held"), "a model the customer holds serves a list whose first entry is refused")
}

// An empty entry, and a model of the customer's own on a router that serves none, are the
// caller's to correct. Beside an entry nothing answers to, the list is still refused with
// every entry's text.
func (s *RoutingSuite) TestAPriorityListEntryTheCallerGotWrongIsRefusedBesideAnother() {
	router := s.newRouter()
	for name, test := range map[string]struct {
		providers []string
		text      string
	}{
		"an empty entry": {[]string{"", "unknown"}, `no model in the priority list ", unknown" can serve the request: ` +
			"the target must not be empty; the target \"unknown\" does not exist"},
		"a model of the customer's own": {[]string{"custom/mine", "unknown"}, `no model in the priority list "custom/mine, unknown" can serve the request: ` +
			"this deployment cannot use the custom model \"custom/mine\"; the target \"unknown\" does not exist"},
	} {
		_, _, err := router.Select(s.ctx, Request{CustomerID: "acme", Target: test.providers[0], Providers: test.providers})
		s.Require().Error(err, name)
		s.ErrorIs(err, ErrRequest, name)
		s.Equal(test.text, err.Error(), name)
	}
}
