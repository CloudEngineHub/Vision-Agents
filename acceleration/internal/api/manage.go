package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// manageSecurity marks a Management API operation requiring a ManageAuth JWT with the "manage" scope.
var manageSecurity = []map[string][]string{{"ManageAuth": {auth.ScopeManage}}}

// activitySecurity marks an activity read operation accepting a ManageAuth JWT with either
// "manage" or "activity:read" scope.
var activitySecurity = []map[string][]string{{"ManageAuth": {auth.ScopeManage}}, {"ManageAuth": {auth.ScopeActivityRead}}}

// staffTag keeps an operation out of every generated SDK: it is Stream's, not a customer's.
const staffTag = "Staff"

// actorIDLimit is the longest actor a management call may name, in characters.
const actorIDLimit = 256

type managePrincipalContextKey struct{}

var (
	// errNoManagement is what a management path says on a deployment with no manage keys.
	errNoManagement = apierr.ErrNoManagement
	errActorID      = invalidRequest("the actor_id claim must be valid UTF-8 with 256 characters or fewer and no control characters")
)

// staffOperation reports whether an operation is reached with ManageAuth rather than as a customer.
func staffOperation(operation *huma.Operation) bool {
	if operation == nil {
		return false
	}
	for _, requirement := range operation.Security {
		if _, ok := requirement["ManageAuth"]; ok {
			return true
		}
	}
	return false
}

// manageAuthMiddleware builds the Management API auth middleware configuration for routes.MountManageAPI.
func (s *Server) manageAuthMiddleware() *apiauth.ManageAuth {
	return &apiauth.ManageAuth{
		Authenticator: s.manageAuth,
		WrapHTTP: func(next http.Handler) http.Handler {
			return s.withRequestLog(s.mux, next)
		},
		OnOperation: func(ctx context.Context, op *huma.Operation) {
			if op != nil {
				nameOperation(ctx, pascalCase(op.OperationID))
			}
		},
		OnAuthenticated: func(ctx context.Context, principal auth.ManagePrincipal) (context.Context, error) {
			actor, err := manageActorFromPrincipal(principal)
			if err != nil {
				return nil, err
			}
			ctx = context.WithValue(ctx, actorContextKey{}, actor)
			ctx = context.WithValue(ctx, managePrincipalContextKey{}, principal)
			return ctx, nil
		},
		WriteError: func(w http.ResponseWriter, _ *http.Request, err error) {
			var failure APIError
			switch {
			case errors.Is(err, auth.ErrManageDisabled):
				failure = errNoManagement
			case errors.Is(err, auth.ErrForbidden):
				failure = forbidden(`the scope claim of the management JWT does not allow this operation: use the scope "manage", or "activity:read" for the activity operations`)
			case errors.Is(err, auth.ErrUnauthenticated):
				failure = unauthenticated("this operation requires a valid management JWT")
			case errors.As(err, &failure):
			default:
				failure = internalError()
			}
			writeError(w, failure)
		},
	}
}

func manageActorFromPrincipal(principal auth.ManagePrincipal) (Actor, error) {
	id := strings.TrimSpace(principal.ActorID)
	if id != "" {
		if utf8.RuneCountInString(id) > actorIDLimit || !utf8.ValidString(id) || strings.ContainsFunc(id, unicode.IsControl) {
			return Actor{}, errActorID
		}
	}
	name := trimmedTo(withoutControls(principal.ActorName), actorNameLimit)
	return Actor{
		Source: store.AuditSourceManage,
		ID:     id,
		Name:   name,
	}, nil
}

// managedBy is who a management call is made by, source manage, as parsed from the management JWT.
func managedBy(ctx context.Context) Actor {
	return ActorFrom(ctx)
}

func managePrincipalFrom(ctx context.Context) auth.ManagePrincipal {
	p, _ := ctx.Value(managePrincipalContextKey{}).(auth.ManagePrincipal)
	return p
}

// ManageStatus is who the management API took a call to be from.
type ManageStatus struct {
	Actor string `json:"actor,omitempty" doc:"The actor_id claim of the management JWT."`
	Name  string `json:"name,omitempty" doc:"The actor_name claim of the management JWT. It is absent if the token has no actor_name."`
	Scope string `json:"scope" doc:"The scope claim of the management JWT."`
	KeyID string `json:"kid" doc:"The ID (kid) of the key that signed the management JWT."`
}

func (*ManageStatus) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The actor of a management call, from its management JWT. The audit log records the same actor."
	return schema
}

type manageStatusResponse struct {
	Body ManageStatus
}

// getManageStatus answers who the call is from, so the management JWT and actor claims can be
// checked end to end without changing anything.
func (s *Server) getManageStatus(ctx context.Context, _ *struct{}) (*manageStatusResponse, error) {
	actor := managedBy(ctx)
	principal := managePrincipalFrom(ctx)
	return &manageStatusResponse{Body: ManageStatus{
		Actor: actor.ID,
		Name:  actor.Name,
		Scope: principal.Scope,
		KeyID: principal.KeyID,
	}}, nil
}

// UpsertOrganizationRequest creates or updates an organization in the router's store.
type UpsertOrganizationRequest struct {
	Name string `json:"name" minLength:"1" doc:"The display name of the organization."`
	Tier string `json:"tier,omitempty" doc:"The billing tier of the organization. If you do not set it in an update, the stored value does not change."`
}

// ManagedOrganization is an organization record returned by the Management API.
type ManagedOrganization struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Tier      string    `json:"tier,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type upsertOrganizationRequest struct {
	OrganizationID string `path:"organization_id" doc:"The ID of the organization."`
	Body           UpsertOrganizationRequest
}

type managedOrganizationResponse struct {
	Body ManagedOrganization
}

func (s *Server) upsertOrganization(ctx context.Context, request *upsertOrganizationRequest) (*managedOrganizationResponse, error) {
	if s.store == nil {
		return nil, notConfigured("organizations", "this deployment cannot store organizations")
	}
	id := strings.TrimSpace(request.OrganizationID)
	name := strings.TrimSpace(request.Body.Name)
	if id == "" || name == "" {
		return nil, invalidRequest("organization_id and name must not be blank")
	}
	var before *ManagedOrganization
	if existing, err := s.store.Organizations.Get(ctx, id); err == nil {
		before = &ManagedOrganization{
			ID:        existing.ID,
			Name:      existing.Name,
			Tier:      existing.Tier,
			CreatedAt: existing.CreatedAt,
		}
	} else if !errors.Is(err, store.ErrNoOrganization) {
		return nil, err
	}
	tier := strings.TrimSpace(request.Body.Tier)
	if tier == "" && before != nil {
		// A request that names no tier leaves the stored one, as the proxy's tier policy reads it.
		tier = before.Tier
	}
	org := store.Organization{
		ID:   id,
		Name: name,
		Tier: tier,
	}
	if err := s.store.Organizations.Upsert(ctx, &org); err != nil {
		return nil, err
	}
	if s.policies != nil {
		s.policies.DropOrganization(org.ID, "")
	}
	after := ManagedOrganization{
		ID:        org.ID,
		Name:      org.Name,
		Tier:      org.Tier,
		CreatedAt: org.CreatedAt,
	}
	action := store.AuditCreated
	if before != nil {
		action = store.AuditUpdated
	}
	s.auditAs(ctx, "", auditRecord{
		ResourceType: store.AuditOrganization,
		ResourceID:   org.ID,
		ResourceName: org.Name,
		Action:       action,
		Changes:      auditDiff(before, after),
	})
	return &managedOrganizationResponse{Body: after}, nil
}

// UpsertAppRequest creates or updates an app under an organization in the router's store.
type UpsertAppRequest struct {
	OrganizationID string `json:"organization_id" minLength:"1" doc:"The ID of the organization of the app."`
	Name           string `json:"name" minLength:"1" doc:"The display name of the app."`
}

// ManagedApp is an app record returned by the Management API.
type ManagedApp struct {
	ID             string    `json:"id"`
	OrganizationID string    `json:"organization_id"`
	Name           string    `json:"name"`
	CreatedAt      time.Time `json:"created_at"`
}

type upsertAppRequest struct {
	AppID string `path:"app_id" doc:"The ID of the app."`
	Body  UpsertAppRequest
}

type managedAppResponse struct {
	Body ManagedApp
}

func (s *Server) upsertApp(ctx context.Context, request *upsertAppRequest) (*managedAppResponse, error) {
	if s.store == nil {
		return nil, notConfigured("apps", "this deployment cannot store apps")
	}
	id := strings.TrimSpace(request.AppID)
	orgID := strings.TrimSpace(request.Body.OrganizationID)
	name := strings.TrimSpace(request.Body.Name)
	if id == "" || orgID == "" || name == "" {
		return nil, invalidRequest("app_id, organization_id and name must not be blank")
	}
	if _, err := s.store.Organizations.Get(ctx, orgID); errors.Is(err, store.ErrNoOrganization) {
		return nil, APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
			Message: fmt.Sprintf("the organization with ID %q does not exist (body.organization_id)", quote.Value(orgID))}
	} else if err != nil {
		return nil, err
	}
	var before *ManagedApp
	if existing, err := s.store.Apps.Get(ctx, id); err == nil {
		before = &ManagedApp{
			ID:             existing.ID,
			OrganizationID: existing.OrganizationID,
			Name:           existing.Name,
			CreatedAt:      existing.CreatedAt,
		}
	} else if !errors.Is(err, store.ErrNoApp) {
		return nil, err
	}
	app := store.App{
		ID:             id,
		OrganizationID: orgID,
		Name:           name,
	}
	if err := s.store.Apps.Upsert(ctx, &app); err != nil {
		return nil, err
	}
	if s.policies != nil {
		s.policies.DropOrganization(app.OrganizationID, app.ID)
	}
	after := ManagedApp{
		ID:             app.ID,
		OrganizationID: app.OrganizationID,
		Name:           app.Name,
		CreatedAt:      app.CreatedAt,
	}
	action := store.AuditCreated
	if before != nil {
		action = store.AuditUpdated
	}
	s.auditAs(ctx, app.ID, auditRecord{
		ResourceType: store.AuditApp,
		ResourceID:   app.ID,
		ResourceName: app.Name,
		Action:       action,
		Changes:      auditDiff(before, after),
	})
	return &managedAppResponse{Body: after}, nil
}

// registerManage declares the management API's own operations, which take a management JWT.
func (s *Server) registerManage(route *apirouting.Router) {
	manageErrs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	route.Get("/status", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getManageStatus",
		Summary:     "Get the actor of a management call",
		Description: "Returns the actor of the call from the claims of the management JWT. It changes nothing. " +
			"Use it to check that the management JWT and the actor get to the router.\n\n" +
			"If the token of a management call has no actor_id claim, the response is a 401. If actor_id has more " +
			"than 256 characters or has control characters, the response is a 400. " +
			"On a deployment with no management JWT keys, the response of each management operation is a 400 `not_configured`.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The actor of the call"}},
		Errors:    manageErrs,
	}, s.getManageStatus))
	route.Put("/organizations/{organization_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "upsertOrganization",
		Summary:     "Create or update an organization",
		Description: "Creates or updates an organization with its name and billing tier. " +
			"A field that you do not set gets its default value, unless its description says otherwise.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The organization"}},
		Errors:    manageErrs,
	}, s.upsertOrganization))
	route.Put("/apps/{app_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "upsertApp",
		Summary:     "Create or update an app",
		Description: "Creates or updates an app with its organization and name.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The app"}},
		Errors:    manageErrs,
	}, s.upsertApp))
}
