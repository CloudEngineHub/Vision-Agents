package searchrouter

import (
	"context"
	"errors"
	"log/slog"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/search"
)

// errVendorDown is a failure on the vendor's side, whose text the caller is never sent.
var errVendorDown = errors.New(`GET "https://vendor.example.com/search?q=traffic": 502 vendor-internal-body`)

// allowing is a customer whose policies allow only the models named.
type allowing []string

func (a allowing) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{Models: a}, nil
}

// searchFailing asks one search of a session started on a priority list of one model of each
// vendor, n of them, the ith failing with fails[i]; allowed, when set, is the indexes of the
// models the customer's policies allow. It returns the vendors' names and the error.
func (s *SearchRouterSuite) searchFailing(fails []error, allowed ...int) ([]string, error) {
	names := vendors(len(fails))
	stubs := map[string]*stubSearch{}
	var list, allows []string
	for i, name := range names {
		stubs[name] = &stubSearch{model: "fast", err: fails[i]}
		list = append(list, name+"/fast")
	}
	for _, i := range allowed {
		allows = append(allows, list[i])
	}
	config := routing.ModalityConfig{}
	registry := NewRegistry()
	for _, name := range names {
		config.Providers = append(config.Providers, routing.ProviderConfig{Provider: name, Model: "fast", Languages: []string{"en"}})
		registry.Register(name, func(routing.Spec) (search.Provider, error) { return stubs[name], nil })
	}
	opts := Options{Config: config, Registry: registry, Logger: slog.New(slog.DiscardHandler)}
	if len(allows) > 0 {
		opts.Gate = allowing(allows)
	}
	router, err := New(opts)
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: list[0], Options: options.Search{Providers: list}})
	s.Require().NoError(err)

	_, err = session.Search(s.ctx, search.Query{Text: "traffic"})
	s.Require().Error(err)
	return names, err
}

func (s *SearchRouterSuite) TestASearchThatFailedIsNotTheCallersMistakeForAFallbackThePolicyDoesNotAllow() {
	_, err := s.searchFailing([]error{errVendorDown, nil}, 0)

	s.NotErrorIs(err, routing.ErrModelNotAllowed)
	s.NotErrorIs(err, routing.ErrRequest)
}

func (s *SearchRouterSuite) TestASearchAFallbackFailedIsNotTheCallersMistakeForTheOthersRefusingIt() {
	_, err := s.searchFailing([]error{
		routing.Refused(errors.New("the query is too long")),
		routing.Refused(errors.New("the query is too long")),
		errVendorDown,
	})

	s.NotErrorIs(err, routing.ErrRequest)
}

func (s *SearchRouterSuite) TestASearchEveryModelRefusedIsRefusedWithTheirTexts() {
	names, err := s.searchFailing([]error{
		routing.Refused(errors.New("the query is too long")),
		routing.Refused(errors.New("the query is too long")),
	})

	s.ErrorIs(err, routing.ErrRequest)
	s.Equal(`for the model "`+names[0]+`/fast", the query is too long; for the model "`+names[1]+`/fast", the query is too long`, err.Error())
}
