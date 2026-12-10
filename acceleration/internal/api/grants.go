package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// The codes the grant operations answer beside the limits' own.
const (
	codeInvalidExpiry  = errcode.InvalidExpiry
	codeTooManyGrants  = errcode.TooManyGrants
	longestGrant       = 366 * 24 * time.Hour
	grantReasonMaximum = 500
)

// grantNotFound is the error for a grant that does not exist or is of another organization.
func grantNotFound(id int64) APIError {
	return notFound(fmt.Sprintf("the grant with ID %q does not exist", strconv.FormatInt(id, 10)))
}

// LimitGrantState is where a grant stands.
type LimitGrantState string

const (
	GrantLive    LimitGrantState = "live"
	GrantUsed    LimitGrantState = "used"
	GrantExpired LimitGrantState = "expired"
	GrantRevoked LimitGrantState = "revoked"
)

func (LimitGrantState) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "LimitGrantState", namedEnum(registry, "LimitGrantState",
		"The state of a grant. With live, the router uses the grant when a limit of its subject is spent. "+
			"With used, the grant has no amount left. With expired, the expires_at time is in the past. "+
			"With revoked, somebody revoked the grant.",
		string(GrantLive), string(GrantUsed), string(GrantExpired), string(GrantRevoked)))
}

// LimitGrant is a one-time amount one subject may spend past its own spent limits.
type LimitGrant struct {
	Id              int64           `json:"id"`
	Subject         LimitSubject    `json:"subject"`
	AppId           string          `json:"app_id,omitempty"`
	ApiKey          string          `json:"api_key,omitempty"`
	UserId          string          `json:"user_id,omitempty"`
	Team            string          `json:"team,omitempty"`
	Category        string          `json:"category,omitempty"`
	AmountMicros    int64           `json:"amount_micros"`
	UsedMicros      int64           `json:"used_micros" doc:"The billable cost of the work that the grant paid for. The last request on the grant can make it higher than amount_micros."`
	RemainingMicros int64           `json:"remaining_micros" doc:"The amount that is left: amount_micros minus used_micros. If used_micros is higher than amount_micros, it is 0."`
	State           LimitGrantState `json:"state"`
	ExpiresAt       *time.Time      `json:"expires_at,omitempty"`
	RevokedAt       *time.Time      `json:"revoked_at,omitempty"`
	RevokedBy       string          `json:"revoked_by,omitempty"`
	Reason          string          `json:"reason"`
	CreatedBy       string          `json:"created_by" doc:"The actor that created the grant, with the same name as in the audit log."`
	CreatedAt       time.Time       `json:"created_at"`
}

func (*LimitGrant) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A one-time amount that one subject can spend after one of its own limits is spent. " +
		"The balance of the organization still pays for the work."
	return schema
}

// LimitGrantInput is a grant to make.
type LimitGrantInput struct {
	LimitTarget
	AmountMicros int64      `json:"amount_micros" minimum:"1" maximum:"1000000000000000"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty" doc:"The time when the grant expires. It must be in the future and 366 days from now or earlier. The grant has no expiry time by default. For a grant for today only, set the next midnight UTC."`
	Reason       string     `json:"reason" minLength:"1" maxLength:"500" validate:"notblank" doc:"The reason for the grant."`
}

func (*LimitGrantInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A one-time grant to create for one subject. Set all IDs of the subject.")
}

// ManageLimitGrantInput is a grant staff make for an organization.
type ManageLimitGrantInput struct {
	LimitGrantInput
	OrganizationId string `json:"organization_id" minLength:"1" maxLength:"255"`
}

func (*ManageLimitGrantInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A one-time grant that Stream staff create for an organization. "+
		"It has the same effect as a grant that the customer creates.")
}

// LimitGrantRevocation says why a grant ends.
type LimitGrantRevocation struct {
	Reason string `json:"reason" minLength:"1" maxLength:"500" validate:"notblank" doc:"The reason to revoke the grant."`
}

func (*LimitGrantRevocation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "The reason to revoke a grant.")
}

// LimitGrantUnrevocation says why a revoked grant is live again.
type LimitGrantUnrevocation struct {
	Reason string `json:"reason" minLength:"1" maxLength:"500" validate:"notblank" doc:"The reason to make the grant live again."`
}

func (*LimitGrantUnrevocation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "The reason to make a revoked grant live again.")
}

// LimitGrantPage is one page of grants, newest first.
type LimitGrantPage struct {
	Items      []LimitGrant `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextCursor *string      `json:"next_cursor,omitempty"`
}

// ListGrantsParams pick the grants a list answers.
type ListGrantsParams struct {
	Subject  LimitSubject    `query:"subject"`
	AppId    string          `query:"app_id"`
	ApiKeyId string          `query:"api_key_id" doc:"Returns only the grants with this api_key."`
	UserId   string          `query:"user_id"`
	Team     string          `query:"team"`
	Category string          `query:"category"`
	State    LimitGrantState `query:"state" doc:"Returns only the grants in this state. The list has grants in all states by default."`
	Limit    int             `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of grants on a page. Defaults to 50."`
	Cursor   string          `query:"cursor" doc:"The next_cursor of the previous page. Set the same filters as for the previous page."`
}

type manageListGrantsRequest struct {
	ListGrantsParams
	OrganizationId string `query:"organization_id" required:"true"`
}

type grantIDRequest struct {
	GrantId int64 `path:"grant_id"`
	Body    LimitGrantRevocation
}

type grantUnrevokeRequest struct {
	GrantId int64 `path:"grant_id"`
	Body    LimitGrantUnrevocation
}

type createGrantRequest struct{ Body LimitGrantInput }
type manageCreateGrantRequest struct{ Body ManageLimitGrantInput }

type grantResponse struct{ Body LimitGrant }
type createdGrantResponse struct {
	Status int
	Body   LimitGrant
}
type grantPageResponse struct{ Body LimitGrantPage }

// grantPosition is where a page of grants ends.
type grantPosition struct {
	ID int64 `json:"id"`
}

func (s *Server) registerLimitGrants(app, manage *apirouting.Router) {
	errs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	serverSide := " A server-side caller of any app of the organization can manage the grants of all subjects " +
		"of the organization. A client device cannot call it."
	staff := " Only Stream staff can call it, with a management JWT that has the scope `manage`. The audit log records " +
		"the change with the source manage. A grant that Stream staff create has the same effect as a grant that the customer creates."
	op := func(id, summary, description string, extra ...int) huma.Operation {
		return huma.Operation{
			OperationID: id, Summary: summary, Description: description + serverSide,
			Errors: append(slices.Clone(errs), extra...),
		}
	}
	manageOp := func(operation huma.Operation) huma.Operation {
		operation.OperationID = "manage" + strings.ToUpper(operation.OperationID[:1]) + operation.OperationID[1:]
		operation.Description = strings.TrimSuffix(operation.Description, serverSide) + staff
		operation.Tags, operation.Security = []string{staffTag}, manageSecurity
		return operation
	}

	create := op("createLimitGrant", "Create a grant",
		"Creates a one-time grant for a subject. When a limit of the subject is spent in any interval, the "+
			"router admits the work of the subject on the grant. It does this until the grant is used up, expires or is revoked. "+
			"Work that fits under all limits does not use the grant. The grant applies only to the limits of its "+
			"subject. The balance, the spend hard limit and the limits of a parent subject still apply. "+
			"If the subject has no limit, the response is a 409 no_limit. If expires_at is in the past or more "+
			"than 366 days from now, the response is a 400 invalid_expiry. If the organization already has 20 "+
			"live grants, the response is a 409 too_many_grants. A used-up grant is not live. "+
			"The router that created the grant uses it immediately. The other routers use it after approximately 5 seconds.",
		http.StatusConflict)
	create.DefaultStatus = http.StatusCreated
	create.Responses = map[string]*huma.Response{"201": {Description: "The new grant"}}
	app.Post("/spend/limits/grants", apirouting.LegacyHumaController(create, func(ctx context.Context, request *createGrantRequest) (*createdGrantResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.createGrant(ctx, organization, s.billedOrganization(ctx), request.Body, audit)
	}))
	manageCreate := manageOp(create)
	manageCreate.Responses = map[string]*huma.Response{"201": {Description: "The new grant"}}
	manage.Post("/spend/limits/grants", apirouting.LegacyHumaController(manageCreate, func(ctx context.Context, request *manageCreateGrantRequest) (*createdGrantResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		organization := strings.TrimSpace(request.Body.OrganizationId)
		if organization == "" {
			return nil, errManageOrganization
		}
		return s.createGrant(ctx, organization, true, request.Body.LimitGrantInput, s.manageAudit(ctx, organization))
	}))

	list := op("listLimitGrants", "List the grants",
		"Lists the grants of the organization in all states, newest first. Each grant has the amount that it paid "+
			"for and the amount that is left.")
	app.Get("/spend/limits/grants", apirouting.LegacyHumaController(list, func(ctx context.Context, request *ListGrantsParams) (*grantPageResponse, error) {
		organization, _, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.listGrants(ctx, organization, request)
	}))
	manage.Get("/spend/limits/grants", apirouting.LegacyHumaController(manageOp(list), func(ctx context.Context, request *manageListGrantsRequest) (*grantPageResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.listGrants(ctx, request.OrganizationId, &request.ListGrantsParams)
	}))

	revoke := op("revokeLimitGrant", "Revoke a grant",
		"Revokes a grant. The router does not admit new work on it. Work that the router admitted before "+
			"continues and the grant pays for it. The list still contains the grant and its used amount. A revoke of a "+
			"revoked grant changes nothing. To make the grant live again, unrevoke it.")
	app.Post("/spend/limits/grants/{grant_id}/revoke", apirouting.LegacyHumaController(revoke, func(ctx context.Context, request *grantIDRequest) (*grantResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.revokeGrant(ctx, organization, request, audit)
	}))
	manage.Post("/spend/limits/grants/{grant_id}/revoke", apirouting.LegacyHumaController(manageOp(revoke), func(ctx context.Context, request *grantIDRequest) (*grantResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.revokeGrant(ctx, "", request, NewLimitAudit(managedBy(ctx), RequestIDFrom(ctx), ""))
	}))

	unrevoke := op("unrevokeLimitGrant", "Unrevoke a grant",
		"Makes a revoked grant live again. The router admits work on it again when a limit of its subject is "+
			"spent. The grant does not pay for work that the router admitted while it was revoked. An unrevoke of "+
			"a grant that is not revoked changes nothing. If the grant expired, the response is a 400 "+
			"invalid_expiry. If the organization already has 20 live grants, the response is a 409 "+
			"too_many_grants. A used-up grant is not live. The router that made the change uses the grant "+
			"immediately. The other routers use it after approximately 5 seconds.",
		http.StatusConflict)
	app.Post("/spend/limits/grants/{grant_id}/unrevoke", apirouting.LegacyHumaController(unrevoke, func(ctx context.Context, request *grantUnrevokeRequest) (*grantResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.unrevokeGrant(ctx, organization, request, audit)
	}))
	manage.Post("/spend/limits/grants/{grant_id}/unrevoke", apirouting.LegacyHumaController(manageOp(unrevoke), func(ctx context.Context, request *grantUnrevokeRequest) (*grantResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.unrevokeGrant(ctx, "", request, NewLimitAudit(managedBy(ctx), RequestIDFrom(ctx), ""))
	}))
}

// toLimitGrant is a stored grant as the API reads it at now.
func toLimitGrant(grant store.LimitGrant, now time.Time) LimitGrant {
	used := grant.UsedMicros
	subject, team, category := apiSubject(grant.Subject, grant.Category)
	answer := LimitGrant{
		Id: grant.ID, Subject: subject, AppId: grant.AppID, ApiKey: grant.APIKey, UserId: grant.UserID, Team: team,
		Category: category, AmountMicros: grant.AmountMicros, UsedMicros: used, RemainingMicros: max(grant.AmountMicros-used, 0),
		ExpiresAt: grant.ExpiresAt, RevokedAt: grant.RevokedAt, RevokedBy: grant.RevokedBy, Reason: grant.Reason,
		CreatedBy: grant.Actor, CreatedAt: grant.CreatedAt,
	}
	switch {
	case grant.RevokedAt != nil:
		answer.State = GrantRevoked
	case grant.ExpiresAt != nil && !now.Before(*grant.ExpiresAt):
		answer.State = GrantExpired
	case used >= grant.AmountMicros:
		answer.State = GrantUsed
	default:
		answer.State = GrantLive
	}
	return answer
}

func (s *Server) createGrant(ctx context.Context, organization string, billed bool, sent LimitGrantInput, audit store.LimitAudit) (*createdGrantResponse, error) {
	ref, err := usageTarget(sent.LimitTarget, organization, "api_key", "category")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if sent.ExpiresAt != nil && (!sent.ExpiresAt.After(now) || sent.ExpiresAt.Sub(now) > longestGrant) {
		return nil, APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidExpiry,
			Message: "expires_at must be in the future and 366 days from now or earlier"}
	}
	if err := s.checkLimitApps(ctx, organization, billed, ref); err != nil {
		return nil, err
	}
	limits, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(usage.Intervals, func(interval usage.Interval) bool {
		_, ok := policy.Resolve(limits, ref, interval)
		return ok
	}) {
		return nil, APIError{Type: ErrorTypeConflict, Code: codeNoLimit,
			Message: "the subject of the grant has no limit: create a limit first"}
	}
	grant := store.LimitGrant{
		OrganizationID: organization, Subject: ref.Subject, AppID: ref.AppID, APIKey: ref.APIKey, UserID: ref.UserID,
		Category: ref.Category, AmountMicros: sent.AmountMicros, ExpiresAt: sent.ExpiresAt, Reason: sent.Reason,
		Actor: actorName(audit),
	}
	err = s.store.LimitGrants.Insert(ctx, &grant, audit)
	if errors.Is(err, store.ErrTooManyGrants) {
		return nil, APIError{Type: ErrorTypeConflict, Code: codeTooManyGrants, Message: fmt.Sprintf(
			"the organization already has the maximum of %d live grants: revoke a grant first", store.MaxLiveGrants)}
	}
	if err != nil {
		return nil, err
	}
	s.policies.LimitsChanged(ctx, organization)
	return &createdGrantResponse{Status: http.StatusCreated, Body: toLimitGrant(grant, now)}, nil
}

func (s *Server) listGrants(ctx context.Context, organization string, request *ListGrantsParams) (*grantPageResponse, error) {
	before, err := decodeCursor[grantPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	now := time.Now()
	filter := store.GrantFilter{
		OrganizationID: organization, AppID: request.AppId, APIKey: request.ApiKeyId, UserID: request.UserId,
		Category: request.Category, Now: now,
	}
	switch request.Subject {
	case LimitSubjectTeam, LimitSubjectAppTeam:
		filter.Subject = usage.SubjectCategory
		if request.Subject == LimitSubjectAppTeam {
			filter.Subject = usage.SubjectAppCategory
		}
		filter.CategoryPrefix = usage.TeamPrefix
	case LimitSubjectCategory, LimitSubjectAppCategory:
		filter.Subject, filter.NotCategoryPrefix = usage.Subject(request.Subject), usage.TeamPrefix
	default:
		filter.Subject = usage.Subject(request.Subject)
	}
	if request.Team != "" {
		filter.Category, filter.CategoryPrefix = usage.TeamPrefix+request.Team, ""
	}
	yes, no := true, false
	switch request.State {
	case GrantRevoked:
		filter.Revoked = &yes
	case GrantExpired:
		filter.Revoked, filter.Expired = &no, &yes
	case GrantUsed:
		filter.Revoked, filter.Expired, filter.Used = &no, &no, &yes
	case GrantLive:
		filter.Revoked, filter.Expired, filter.Used = &no, &no, &no
	}
	if before != nil {
		filter.Before = before.ID
	}
	filter.Limit = request.Limit
	rows, err := s.store.LimitGrants.Select(ctx, filter)
	if err != nil {
		return nil, err
	}
	batch, more := page(rows, store.LimitPage(request.Limit))
	answer := LimitGrantPage{Items: make([]LimitGrant, 0, len(batch)), HasMore: more}
	for _, row := range batch {
		answer.Items = append(answer.Items, toLimitGrant(row, now))
	}
	if more {
		answer.NextCursor = encodeCursor(grantPosition{ID: batch[len(batch)-1].ID})
	}
	return &grantPageResponse{Body: answer}, nil
}

func (s *Server) revokeGrant(ctx context.Context, organization string, request *grantIDRequest, audit store.LimitAudit) (*grantResponse, error) {
	revoked, err := s.store.LimitGrants.Revoke(ctx, organization, request.GrantId, actorName(audit), request.Body.Reason, audit)
	if errors.Is(err, store.ErrNoGrant) {
		return nil, grantNotFound(request.GrantId)
	}
	if err != nil {
		return nil, err
	}
	s.policies.LimitsChanged(ctx, revoked.OrganizationID)
	return &grantResponse{Body: toLimitGrant(revoked, time.Now())}, nil
}

func (s *Server) unrevokeGrant(ctx context.Context, organization string, request *grantUnrevokeRequest, audit store.LimitAudit) (*grantResponse, error) {
	unrevoked, err := s.store.LimitGrants.Unrevoke(ctx, organization, request.GrantId, request.Body.Reason, audit)
	switch {
	case errors.Is(err, store.ErrNoGrant):
		return nil, grantNotFound(request.GrantId)
	case errors.Is(err, store.ErrGrantExpired):
		return nil, APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidExpiry,
			Message: fmt.Sprintf("the grant with ID %q has expired: create a new grant", strconv.FormatInt(request.GrantId, 10))}
	case errors.Is(err, store.ErrTooManyGrants):
		return nil, APIError{Type: ErrorTypeConflict, Code: codeTooManyGrants, Message: fmt.Sprintf(
			"the organization already has the maximum of %d live grants: revoke a grant first", store.MaxLiveGrants)}
	case err != nil:
		return nil, err
	}
	s.policies.LimitsChanged(ctx, unrevoked.OrganizationID)
	return &grantResponse{Body: toLimitGrant(unrevoked, time.Now())}, nil
}
