package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoKnowledgeURLs is what these paths say on a deployment that cannot honour a
// subscription: it takes a database to remember one and a reader to fetch the page.
var errNoKnowledgeURLs = notConfigured("knowledge_urls", "this deployment cannot read web pages into knowledge bases")

// knowledgeURLNotFound is the error for a page that the caller does not own. A page that
// never existed gets the same error.
func knowledgeURLNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the knowledge URL with ID %q does not exist", quote.Value(id)))
}

// listKnowledgeUrls returns the pages the calling customer's knowledge bases are filled
// from, newest first.
func (s *Server) listKnowledgeUrls(ctx context.Context, request *listKnowledgeUrlsRequest) (*listKnowledgeUrlsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil {
		return nil, errNoKnowledgeURLs
	}

	namespace := ""
	if request.Namespace.ptr() != nil {
		namespace = *request.Namespace.ptr()
	}

	stored, err := s.pages.List(ctx, customerID, namespace)
	if err != nil {
		return nil, err
	}

	listed := make([]KnowledgeUrl, 0, len(stored))
	for _, page := range stored {
		listed = append(listed, toKnowledgeURL(page))
	}
	return &listKnowledgeUrlsResponse{Body: listed}, nil
}

// addKnowledgeUrl subscribes a knowledge base to a page and reads it.
//
// A page that could not be read is a 201 with the row in the failed state rather than an
// error: the subscription was made, and what went wrong reading it is on the row where the
// caller can see it and try again.
func (s *Server) addKnowledgeUrl(ctx context.Context, request *addKnowledgeUrlRequest) (*addKnowledgeUrlResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil {
		return nil, errNoKnowledgeURLs
	}
	wanted := urls.Subscription{Namespace: request.Body.Namespace, URL: request.Body.Url}
	if request.Body.Title != nil {
		wanted.Title = *request.Body.Title
	}
	if request.Body.Description != nil {
		wanted.Description = *request.Body.Description
	}
	if request.Body.RefreshHours != nil {
		wanted.RefreshHours = *request.Body.RefreshHours
	}

	// The page is read later, by a worker, so what it could not keep is refused here.
	if s.knowledge != nil {
		namespace := strings.TrimSpace(wanted.Namespace)
		owner, err := s.knowledgeOwner(ctx, customerID, "", namespace)
		if err != nil {
			return nil, err
		}
		if err := knowledgeRefusal(s.pages.Covered(ctx, owner, namespace)); err != nil {
			return nil, err
		}
	}
	page, err := s.pages.Add(ctx, customerID, wanted)
	if errors.Is(err, urls.ErrRefused) {
		return nil, invalidRequest(err.Error())
	}
	if err != nil {
		return nil, err
	}
	subscribed := toKnowledgeURL(page)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditKnowledgeURL, ResourceID: page.ID, ResourceName: page.URL,
		AgentID: s.agentOfKnowledge(ctx, customerID, page.Namespace),
		Action:  store.AuditCreated, Changes: auditDiff(nil, subscribed),
	})
	return &addKnowledgeUrlResponse{Body: subscribed}, nil
}

// getKnowledgeUrl returns one page.
func (s *Server) getKnowledgeUrl(ctx context.Context, request *getKnowledgeUrlRequest) (*getKnowledgeUrlResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil {
		return nil, errNoKnowledgeURLs
	}

	page, err := s.pages.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
	}
	return &getKnowledgeUrlResponse{Body: toKnowledgeURL(page)}, nil
}

// listKnowledgeUrlPassages reads back what a page was last read into.
func (s *Server) listKnowledgeUrlPassages(ctx context.Context, request *listKnowledgeUrlPassagesRequest) (*listKnowledgeUrlPassagesResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil || s.knowledge == nil {
		return nil, errNoKnowledgeURLs
	}

	page, err := s.pages.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
	}
	passages, err := s.knowledgePassages(ctx, customerID, page.Namespace, page.URL, page.Passages)
	if err != nil {
		return nil, err
	}
	return &listKnowledgeUrlPassagesResponse{Body: passages}, nil
}

// deleteKnowledgeUrl stops filling a knowledge base from a page, and removes the passages
// it wrote.
func (s *Server) deleteKnowledgeUrl(ctx context.Context, request *deleteKnowledgeUrlRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil {
		return nil, errNoKnowledgeURLs
	}

	// Read before it goes, so the entry recording the deletion can say which page it was.
	existing, err := s.pages.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
	}
	if err := s.removeKnowledgeURL(ctx, existing); err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
	}
	return nil, nil
}

// removeKnowledgeURL unsubscribes a page, passages and all, and records that it went.
func (s *Server) removeKnowledgeURL(ctx context.Context, page store.KnowledgeURL) error {
	if err := s.pages.Remove(ctx, page.CustomerID, page.ID); err != nil {
		return err
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditKnowledgeURL, ResourceID: page.ID, ResourceName: page.URL,
		AgentID: s.agentOfKnowledge(ctx, page.CustomerID, page.Namespace),
		Action:  store.AuditDeleted, Changes: auditDiff(toKnowledgeURL(page), nil),
	})
	return nil
}

// indexKnowledgeUrl reads a page again.
func (s *Server) indexKnowledgeUrl(ctx context.Context, request *indexKnowledgeUrlRequest) (*indexKnowledgeUrlResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.pages == nil {
		return nil, errNoKnowledgeURLs
	}

	if s.knowledge != nil {
		held, err := s.pages.Get(ctx, customerID, request.Id)
		if err != nil {
			return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
		}
		owner, err := s.knowledgeOwner(ctx, customerID, "", held.Namespace)
		if err != nil {
			return nil, err
		}
		if err := knowledgeRefusal(s.pages.Covered(ctx, owner, held.Namespace)); err != nil {
			return nil, err
		}
	}
	page, err := s.pages.Reindex(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeURL, knowledgeURLNotFound(request.Id))
	}
	return &indexKnowledgeUrlResponse{Body: toKnowledgeURL(page)}, nil
}

// toKnowledgeURL is the stored row as the API describes it.
func toKnowledgeURL(page store.KnowledgeURL) KnowledgeUrl {
	described := KnowledgeUrl{
		Id:            page.ID,
		Namespace:     page.Namespace,
		Url:           page.URL,
		State:         KnowledgeUrlState(page.State),
		Passages:      page.Passages,
		LastIndexedAt: page.LastIndexedAt,
		CreatedAt:     page.CreatedAt,
		UpdatedAt:     page.UpdatedAt,
	}
	// What the subscription calls the page wins over what the page calls itself: a caller
	// who named it said what they wanted it filed under.
	title := page.DeclaredTitle
	if title == "" {
		title = page.Title
	}
	if title != "" {
		described.Title = &title
	}
	if page.Description != "" {
		described.Description = &page.Description
	}
	if page.Error != "" {
		described.Error = &page.Error
	}
	if page.ErrorCode != "" {
		described.ErrorCode = &page.ErrorCode
	}
	if page.RefreshHours > 0 {
		described.RefreshHours = &page.RefreshHours
	}
	return described
}

// registerKnowledgeurls declares the operations served in knowledgeurls.go.
func (s *Server) registerKnowledgeurls(route *apirouting.Router) {
	route.Get("/agents/knowledge/urls", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listKnowledgeUrls",
		Summary:     "List knowledge URLs",
		Description: "Lists the web pages of the knowledge bases of the app, newest first. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The pages, newest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listKnowledgeUrls))
	route.Post("/agents/knowledge/urls", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "addKnowledgeUrl",
		Summary:     "Add a web page to a knowledge base",
		Description: "Adds a web page to a knowledge base. The router reads the page in the background, converts it " +
			"to Markdown and splits it into passages. For a new page, the response has the state pending. After the " +
			"read, the state is indexed or failed. The router tries a failed read again. If all attempts fail, the " +
			"page gets the state failed with the reason in error. If the knowledge base already has the page, the router " +
			"updates the page and reads it again. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The stored page, before the read"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.addKnowledgeUrl))
	route.Get("/agents/knowledge/urls/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getKnowledgeUrl",
		Summary:     "Get a knowledge URL",
		Description: "Returns a web page of a knowledge base, with the time of its last read. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The page"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getKnowledgeUrl))
	route.Delete("/agents/knowledge/urls/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteKnowledgeUrl",
		Summary:     "Delete a knowledge URL",
		Description: "Deletes a web page and its passages from a knowledge base. The agent then cannot find the " +
			"passages. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The page and its passages are deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteKnowledgeUrl))
	route.Get("/agents/knowledge/urls/{id}/passages", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listKnowledgeUrlPassages",
		Summary:     "List the passages of a knowledge URL",
		Description: "Lists the passages from the last read of the page, in order. The list is empty until the " +
			"router reads the page. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The passages"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listKnowledgeUrlPassages))
	route.Post("/agents/knowledge/urls/{id}/index", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "indexKnowledgeUrl",
		Summary:     "Read a web page again",
		Description: "Reads the page again in the background. The read has the same steps as the read after you add the page. After a " +
			"successful read, last_indexed_at changes. The router deletes the old passages that the new version of the page does " +
			"not have. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The page, before the read"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.indexKnowledgeUrl))
}

type listKnowledgeUrlsRequest struct {
	Namespace optionalParam[string] `query:"namespace" doc:"The namespace of a knowledge base. By default, the list has the pages of all knowledge bases."`
}

type listKnowledgeUrlsResponse struct {
	Body []KnowledgeUrl `nullable:"false"`
}

type addKnowledgeUrlRequest struct {
	Body KnowledgeUrlRequest
}

type addKnowledgeUrlResponse struct {
	Body KnowledgeUrl
}

type getKnowledgeUrlRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge URL."`
}

type getKnowledgeUrlResponse struct {
	Body KnowledgeUrl
}

type deleteKnowledgeUrlRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge URL."`
}

type listKnowledgeUrlPassagesRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge URL."`
}

type listKnowledgeUrlPassagesResponse struct {
	Body []KnowledgePassage `nullable:"false"`
}

type indexKnowledgeUrlRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge URL."`
}

type indexKnowledgeUrlResponse struct {
	Body KnowledgeUrl
}

// KnowledgeUrl is the KnowledgeUrl schema.
type KnowledgeUrl struct {
	CreatedAt     time.Time         `json:"created_at"`
	Description   *string           `json:"description,omitempty" doc:"The description of the page from the request."`
	Error         *string           `json:"error,omitempty" doc:"Why the last read failed. It is absent after a successful read."`
	ErrorCode     *string           `json:"error_code,omitempty" doc:"The code of the error, so that a caller can select an action. It is a code of the error envelope, for example document_unreadable or insufficient_credits. With invalid_request, the router cannot reach the URL of the page. With unavailable, the router could not read the page. It is absent when error is absent. An older page can have error and no error_code."`
	Id            string            `json:"id"`
	LastIndexedAt *time.Time        `json:"last_indexed_at,omitempty" doc:"The time of the last successful read. It is absent if no read was successful." nullable:"true"`
	Namespace     string            `json:"namespace"`
	Passages      int               `json:"passages" doc:"The number of passages from the last read."`
	RefreshHours  *int              `json:"refresh_hours,omitempty" doc:"The interval of automatic reads of the page, in hours. After a read that fails with unavailable, the router tries again. After the last try, it reads the page at the next automatic read. It is absent if the page has no automatic reads."`
	State         KnowledgeUrlState `json:"state"`
	Title         *string           `json:"title,omitempty" doc:"The title of the page: the title from the request, or else the title of the page from the last read."`
	UpdatedAt     time.Time         `json:"updated_at"`
	Url           string            `json:"url"`
}

func (*KnowledgeUrl) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["passages"].Format = ""
	schema.Properties["refresh_hours"].Format = ""
	return schema
}

// KnowledgeUrlRequest is the KnowledgeUrlRequest schema.
type KnowledgeUrlRequest struct {
	Description  *string `json:"description,omitempty" doc:"A description of the page, for people who read the list of pages. The router stores it as you set it." example:"What each plan includes and where the limits are."`
	Namespace    string  `json:"namespace" doc:"The namespace of the knowledge base. To use the knowledge base, set this value in knowledge_namespace of an agent config." example:"docs"`
	RefreshHours *int    `json:"refresh_hours,omitempty" doc:"The interval of automatic reads of the page, in hours. With 0, the router reads the page only when you add the page or call indexKnowledgeUrl. The page has no automatic reads by default." minimum:"0" example:"24"`
	Title        *string `json:"title,omitempty" doc:"The title of the page, for people who read the list of pages. By default, the router uses the title of the page from the last read." example:"Pricing"`
	Url          string  `json:"url" maxLength:"2048" doc:"The URL of the page. It must start with http:// or https://." example:"https://example.com/pricing"`
}

func (*KnowledgeUrlRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["refresh_hours"].Format = ""
	return schema
}

// KnowledgeUrlState Where the page has got to. Pending means it has been added and its first read is queued or being retried; failed means every attempt failed.
type KnowledgeUrlState string

// Defines values for KnowledgeUrlState.
const (
	KnowledgeUrlStateFailed  KnowledgeUrlState = "failed"
	KnowledgeUrlStateIndexed KnowledgeUrlState = "indexed"
	KnowledgeUrlStatePending KnowledgeUrlState = "pending"
)

// Valid indicates whether the value is a known member of the KnowledgeUrlState enum.
func (e KnowledgeUrlState) Valid() bool {
	switch e {
	case KnowledgeUrlStateFailed:
		return true
	case KnowledgeUrlStateIndexed:
		return true
	case KnowledgeUrlStatePending:
		return true
	default:
		return false
	}
}

func (KnowledgeUrlState) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "KnowledgeUrlState", "The state of a knowledge URL. With pending, the router waits for "+
		"a read of the page or tries the read again. With indexed, the agent can find the passages of the page. "+
		"With failed, all attempts of the last read failed.", "pending", "indexed", "failed")
}
