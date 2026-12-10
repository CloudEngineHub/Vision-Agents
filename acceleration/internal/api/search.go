package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/search"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
	"github.com/danielgtaylor/huma/v2"
)

// search answers one question out of what is true now.
//
// It is the one routed modality with no socket: a question and its answer are one round
// trip, and holding a connection open between them would buy nothing. Everything else is
// the same as the three that do have one - a config to take the options from, per-call
// overrides, failover down the candidate list, and a row recording what it cost.
func (s *Server) search(ctx context.Context, request *searchRequest) (*searchResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.streams == nil || s.streams.Search == nil {
		return nil, notConfigured("search", "this deployment cannot search")
	}

	config, err := s.routerOptions(ctx, customerID, value(request.Body.ConfigId))
	if err != nil {
		return nil, err
	}
	held := config.Search.Merge(toSearchOptions(request.Body.Options))
	tags := tagsSent(request.Body.Tags)

	hold, status, err := s.quota.Reserve(ctx, customerID, CallerFrom(ctx), 0)
	if err != nil {
		if errors.Is(err, quota.ErrExhausted) {
			setQuotaHeaders(ctx, status)
			return nil, huma.ErrorWithHeaders(rateLimited(err.Error()), http.Header{
				"Retry-After": {strconv.Itoa(max(int(time.Until(status.Reset).Seconds()), 1))},
			})
		}
		return nil, err
	}
	defer hold.Release(context.WithoutCancel(ctx))

	session, err := s.streams.Search.Start(ctx, searchrouter.Request{
		CustomerID:    customerID,
		Tags:          tags,
		Target:        held.Route(),
		LanguageHints: nil,
		Options:       held,
	})
	if err != nil {
		return nil, searchFailed(ctx, err)
	}
	defer session.Close()

	found, err := session.Search(ctx, search.Query{
		Text:           request.Body.Query,
		Limit:          count(held.Results),
		IncludeDomains: held.IncludeDomains,
		ExcludeDomains: held.ExcludeDomains,
		Category:       held.Category,
		MaxAgeHours:    count(held.MaxAgeHours),
		Location:       held.Location,
		Contents:       held.Contents,
		OutputSchema:   held.OutputSchema,
	})
	if err != nil {
		return nil, searchFailed(ctx, err)
	}
	// A search is one answer, counted on the caller's day as a response is.
	hold.Commit(context.WithoutCancel(ctx), 0)

	results := make([]SearchResult, 0, len(found.Documents))
	for _, document := range found.Documents {
		score := float32(document.Score)
		results = append(results, SearchResult{
			Title: optional(document.Title),
			Url:   document.URL,
			Text:  optional(document.Text),
			Score: &score,
		})
	}
	return &searchResponse{Body: SearchAnswer{Provider: session.Provider(),
		Model:   session.Model(),
		Answer:  optional(found.Answer),
		Results: results}}, nil
}

// searchFailed is the answer to a search that did not start or did not answer. A request the router
// refused and a model the customer's policies do not allow are the caller's to change, and are
// answered as refusedRequest does. Any other failure is a provider's, so it is returned as is: a
// refusal about money is answered as such by answerFailure, and the rest is a 500 that says only
// "something went wrong", which the API 5xx monitor counts and which does not repeat the provider's
// response body to the caller. A search the caller hung up on is no provider's failure either, and is
// answered with errSearchAbandoned: the caller's own context ending is what says so, not the error,
// which a vendor's own timeout makes a context.DeadlineExceeded too.
func searchFailed(ctx context.Context, err error) error {
	if errors.Is(err, routing.ErrRequest) || errors.Is(err, routing.ErrModelNotAllowed) {
		return refusedRequest(err)
	}
	if ctx.Err() != nil {
		return errSearchAbandoned
	}
	return err
}

// errSearchAbandoned is a search whose caller went away before it was answered. Nobody reads the
// answer; it is a 400 so that the API 5xx monitor does not count a caller's hang-up as an outage.
var errSearchAbandoned = invalidRequest("the caller stopped the request before the search ended")

// registerSearch declares the operations served in search.go.
func (s *Server) registerSearch(route *apirouting.Router) {
	route.Post("/search", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "search",
		Summary:     "Search with a query",
		Description: "Runs a search with the query and returns the results of the provider. " +
			"The router selects the model from the search options of the router config and the options of the request. " +
			"A client device can set config_id. If a client device sets options, the response is a 403. " +
			"Each search counts as one message in the daily limit of the user. " +
			"A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The results of the search"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.search))
}

type searchRequest struct {
	Body SearchRequest
}

type searchResponse struct {
	Body SearchAnswer
}

// SearchAnswer is the SearchAnswer schema.
type SearchAnswer struct {
	Answer   *string        `json:"answer,omitempty" doc:"A short answer from the provider. Only some providers give it."`
	Model    string         `json:"model"`
	Provider string         `json:"provider"`
	Results  []SearchResult `json:"results" doc:"The sources, the most relevant first." nullable:"false"`
}

// SearchRequest is the SearchRequest schema.
type SearchRequest struct {
	ConfigId *string            `json:"config_id,omitempty" doc:"The ID or the name of a router config. The search uses the search options of the config. A field that you set in options replaces the same field of the config."`
	Options  *SearchOptions     `json:"options,omitempty" serverside:"true"`
	Query    string             `json:"query" doc:"The search query." example:"perioperative antibiotic guidance"`
	Tags     *map[string]string `json:"tags,omitempty"`

	// Model is never accepted: it is read only to refuse it (topLevelModelProblem).
	Model any `json:"model,omitempty" hidden:"true"`
}

// Resolve refuses what a search request may not hold, before the search is asked for.
func (r *SearchRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	var query *huma.ErrorDetail
	if strings.TrimSpace(r.Query) == "" {
		query = invalid(prefix, "query", "must not be empty", nil)
	}
	return problems(topLevelModelProblem(prefix, r.Model), query, tagsProblem(prefix, r.Tags))
}

// SearchResult is the SearchResult schema.
type SearchResult struct {
	Score *float32 `json:"score,omitempty" doc:"The relevance score from the provider."`
	Text  *string  `json:"text,omitempty" doc:"The relevant text from the source."`
	Title *string  `json:"title,omitempty"`
	Url   string   `json:"url"`
}
