package llmrouter

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// errVendorDown is a failure on the vendor's side, whose text the caller is never sent.
var errVendorDown = errors.New(`POST "https://vendor.example.com/responses": 503 vendor-internal-body`)

// turnFailing asks one turn of a session started on the priority list of models, each of
// which fails the turn with its error in fails; allowed, when set, is every model the
// customer's policies allow.
func (s *LLMRouterSuite) turnFailing(fails map[string]error, providers []string, allowed ...string) error {
	registry := NewRegistry()
	var configs []routing.ProviderConfig
	for _, name := range providers {
		provider := newStubLLM()
		provider.createErr = fails[name]
		registry.Register(name, func(routing.Spec) (Provider, error) { return Started[llm.LLM](provider, nil) })
		configs = append(configs, routing.ProviderConfig{Provider: name, Model: "m", Languages: []string{"en"}})
	}
	options := Options{Registry: registry, Config: routing.ModalityConfig{Providers: configs}}
	if len(allowed) > 0 {
		options.Gate = allowing(allowed)
	}
	router, err := New(options)
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	var list []string
	for _, name := range providers {
		list = append(list, name+"/m")
	}
	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Providers: list})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	_, err = session.Create(s.ctx, llm.ResponseParams{Input: []llm.Message{{Role: llm.User, Content: "Hello"}}})
	s.Require().Error(err)
	return err
}

func (s *LLMRouterSuite) TestATurnAFallbackFailedOnIsNotTheCallersMistakeForTheOthersRefusingIt() {
	err := s.turnFailing(map[string]error{
		"first":  routing.Refused(errors.New("first: the prompt is too long")),
		"second": routing.Refused(errors.New("second: the prompt is too long")),
		"third":  errVendorDown,
	}, []string{"first", "second", "third"})

	s.NotErrorIs(err, routing.ErrRequest)
}

func (s *LLMRouterSuite) TestATurnThatFailedIsNotTheCallersMistakeForAFallbackThePolicyDoesNotAllow() {
	err := s.turnFailing(map[string]error{"first": errVendorDown}, []string{"first", "second"}, "first/m")

	s.NotErrorIs(err, routing.ErrModelNotAllowed)
	s.NotErrorIs(err, routing.ErrRequest)
}

func (s *LLMRouterSuite) TestATurnEveryModelRefusedIsRefusedWithTheirTexts() {
	err := s.turnFailing(map[string]error{
		"first":  routing.Refused(errors.New("the prompt is too long")),
		"second": routing.Refused(errors.New("the prompt is too long")),
	}, []string{"first", "second"})

	s.ErrorIs(err, routing.ErrRequest)
	s.Equal(`for the model "first/m", the prompt is too long; for the model "second/m", the prompt is too long`, err.Error())
}
