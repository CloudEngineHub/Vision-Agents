package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/search"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
)

// FallbackAnswerSuite is what a caller is told when a model failed and its fallbacks were
// refused: only a refusal's own text, the fixed words for the kind of the model's failure, or
// that something went wrong.
type FallbackAnswerSuite struct {
	suite.Suite
}

func TestFallbackAnswerSuite(t *testing.T) {
	suite.Run(t, new(FallbackAnswerSuite))
}

// allowingOnly is a customer whose policies allow only the models named.
type allowingOnly []string

func (a allowingOnly) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{Models: a}, nil
}

// erringSearch is a search vendor that fails every query with err.
type erringSearch struct{ err error }

func (f erringSearch) Search(context.Context, search.Query) (search.Result, error) {
	return search.Result{}, f.err
}
func (erringSearch) Start(context.Context) error { return nil }
func (erringSearch) Close() error                { return nil }
func (erringSearch) Provider() string            { return "stub" }
func (erringSearch) Model() string               { return "fast" }

func (s *FallbackAnswerSuite) TestATurnWhoseFallbackThePolicyDoesNotAllowSaysOnlyThatTheModelIsUnavailable() {
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"vendor-internal-body","type":"server_error"}}`)
	}))
	s.T().Cleanup(vendor.Close)
	registry := llmrouter.NewRegistry()
	registry.Register("openai", func(spec routing.Spec) (llmrouter.Provider, error) {
		return llmrouter.Started(openai.New(openai.Options{APIKey: "test", BaseURL: vendor.URL, Model: spec.Model}))
	})
	registry.Register("anthropic", func(spec routing.Spec) (llmrouter.Provider, error) {
		return llmrouter.Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: vendor.URL, Model: spec.Model}))
	})
	router, err := llmrouter.New(llmrouter.Options{Registry: registry, Gate: allowingOnly{"openai/gpt-5.6-luna"}, Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "openai", Model: "gpt-5.6-luna", Languages: []string{"en"}},
			{Provider: "anthropic", Model: "claude-opus-5", Languages: []string{"en"}},
		},
	}})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.T().Context(), llmrouter.Direct("acme", options.DataPolicy{}, "").
		WithProviders([]string{"openai/gpt-5.6-luna", "anthropic/claude-opus-5"}))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	_, err = session.Create(s.T().Context(), llm.ResponseParams{Input: []llm.Message{{Role: llm.User, Content: "Hello"}}})

	s.Require().Error(err)
	s.Equal(llm.FailureReasonText(llm.ReasonUnavailable), socketFailure(err).Message)
	s.NotContains(socketFailure(err).Message, "vendor-internal-body")
}

// searched is the error a search on a priority list of quick/fast and spare/fast answers,
// quick failing with quickErr and spare with spareErr; allowed, when set, is every model the
// customer's policies allow.
func (s *FallbackAnswerSuite) searched(quickErr, spareErr error, allowed ...string) error {
	registry := searchrouter.NewRegistry()
	registry.Register("quick", func(routing.Spec) (search.Provider, error) { return erringSearch{err: quickErr}, nil })
	registry.Register("spare", func(routing.Spec) (search.Provider, error) { return erringSearch{err: spareErr}, nil })
	opts := searchrouter.Options{Registry: registry, Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "quick", Model: "fast", Languages: []string{"en"}},
			{Provider: "spare", Model: "fast", Languages: []string{"en"}},
		},
	}}
	if len(allowed) > 0 {
		opts.Gate = allowingOnly(allowed)
	}
	router, err := searchrouter.New(opts)
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.T().Context(), searchrouter.Request{CustomerID: "acme", Target: "quick/fast",
		Options: options.Search{Providers: []string{"quick/fast", "spare/fast"}}})
	s.Require().NoError(err)

	_, err = session.Search(s.T().Context(), search.Query{Text: "traffic"})
	s.Require().Error(err)
	return searchFailed(s.T().Context(), err)
}

func (s *FallbackAnswerSuite) TestASearchWhoseFallbackThePolicyDoesNotAllowAnswersSomethingWentWrong() {
	answer := s.searched(errors.New(`GET "https://vendor.example.com/search": 502 vendor-internal-body`), nil, "quick/fast")

	_, refused := apierr.Of(answer)
	s.False(refused, "a failure goes on as is, and the caller is told only that something went wrong")
}

func (s *FallbackAnswerSuite) TestASearchEveryModelRefusedAnswersTheirTexts() {
	answer := s.searched(routing.Refused(errors.New("the query is too long")), routing.Refused(errors.New("the query is too long")))

	refused, ok := apierr.Of(answer)
	s.Require().True(ok)
	s.Equal(`for the model "quick/fast", the query is too long; for the model "spare/fast", the query is too long`,
		refused.Message)
}
