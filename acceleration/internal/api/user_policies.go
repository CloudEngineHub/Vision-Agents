package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// errUserPolicyQuotaOnly answers a user's policy that sets anything but a quota.
var errUserPolicyQuotaOnly = invalidRequest("a user policy can have only quota: set the other fields in the app policy or the organization policy")

// customerPolicyPath is the route of a customer's policy, whose {id} of a user's policy is
// <app>/<user id>.
const customerPolicyPath = "/v1/manage/organizations/{organization_id}/policies/{scope}/{id}"

// UserPolicy is one end user's own quota, what they are held to, and what they spent today.
type UserPolicy struct {
	UserId    string         `json:"user_id"`
	Quota     *Quota         `json:"quota,omitempty" doc:"The user's own quota. It is absent if the user has no quota of their own. Then the defaults apply."`
	Effective EffectiveQuota `json:"effective"`
	Messages  int64          `json:"messages" doc:"The number of responses today that count toward a quota from a policy, including the requests of the app backend for the user. It does not include the requests that the router counts for its default quota."`
	Tokens    int64          `json:"tokens" doc:"The number of tokens today that count toward a quota from a policy, counted as for messages."`
	ResetsAt  time.Time      `json:"resets_at" doc:"The time when the count starts again: the next UTC midnight."`
}

func (*UserPolicy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An end user of the calling app: the user's own quota, the quota that applies, " +
		"and the use today."
	return schema
}

// EffectiveQuota is the quota a user is held to, each number and who set it.
type EffectiveQuota struct {
	MessagesPerUserPerDay int64      `json:"messages_per_user_per_day" doc:"The maximum number of responses for the user today. With 0, there is no limit."`
	MessagesSetBy         QuotaLevel `json:"messages_set_by"`
	TokensPerUserPerDay   int64      `json:"tokens_per_user_per_day" doc:"The maximum number of tokens of the responses of the user today. With 0, there is no limit."`
	TokensSetBy           QuotaLevel `json:"tokens_set_by"`
}

func (*EffectiveQuota) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The quota that applies to a user. For each value, the first level that sets it " +
		"applies: the user, the app, the organization, then the default of the router. Both values are 0 on a " +
		"router that counts nothing."
	return schema
}

// QuotaLevel is who set one number of a quota.
type QuotaLevel string

const (
	QuotaLevelUser         QuotaLevel = "user"
	QuotaLevelApp          QuotaLevel = "app"
	QuotaLevelOrganization QuotaLevel = "organization"
	QuotaLevelDefault      QuotaLevel = "default"
)

func (QuotaLevel) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "QuotaLevel", namedEnum(registry, "QuotaLevel", "The level that set a "+
		"value of a quota. With user, the policy of the user set it. With app, the app policy set it. With "+
		"organization, the organization policy set it. With default, it is the default of the router. For the "+
		"default of the router, the router counts only the requests of the devices of the user. For the other "+
		"levels, it also counts the requests of the app backend for the user.",
		string(QuotaLevelUser), string(QuotaLevelApp), string(QuotaLevelOrganization), string(QuotaLevelDefault)))
}

// UserPolicyInput is what a user's policy is replaced with.
type UserPolicyInput struct {
	Quota *Quota `json:"quota,omitempty" doc:"The user's own quota. If you do not set it, set it to null, or set neither value in it, the router removes the user's own quota. Then the defaults apply."`
}

func (*UserPolicyInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An end user's own policy. It has only a quota."
	schema.AdditionalProperties = false
	return schema
}

// UserPolicyEntry is one user with a policy of their own, as a list names them.
type UserPolicyEntry struct {
	UserId    string    `json:"user_id"`
	Quota     *Quota    `json:"quota,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// UserPolicyPage is a page of the app's users with a policy of their own.
type UserPolicyPage struct {
	Items      []UserPolicyEntry `json:"items"`
	HasMore    bool              `json:"has_more"`
	NextCursor *string           `json:"next_cursor,omitempty"`
}

// userPolicyPosition is where a page of users ends.
type userPolicyPosition struct {
	UserID string `json:"u"`
}

// ListUserPoliciesParams page through the app's users with a policy.
type ListUserPoliciesParams struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"100" doc:"The maximum number of users on a page. Defaults to 100."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page."`
}

type userIDRequest struct {
	UserId string `path:"user_id" doc:"The ID of the end user, from the tokens of the app."`
}

type updateUserPolicyRequest struct {
	UserId string `path:"user_id" doc:"The ID of the end user, from the tokens of the app."`
	Body   UserPolicyInput
}

type userPolicyResponse struct{ Body UserPolicy }
type userPolicyPageResponse struct{ Body UserPolicyPage }

// PolicyScopeName is which policy a staff operation reads or writes.
type PolicyScopeName string

func (PolicyScopeName) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "PolicyScope", namedEnum(registry, "PolicyScope",
		"The scope of a policy. With organization, it is the policy of an organization. With app, it is the "+
			"policy of an app. With user, it is the policy of one end user.",
		string(store.ScopeOrganization), string(store.ScopeApp), string(store.ScopeUser)))
}

type customerPolicyRequest struct {
	OrganizationId string          `path:"organization_id"`
	Scope          PolicyScopeName `path:"scope"`
	Id             string          `path:"id" doc:"The ID of the organization, the ID of the app, or <app id>/<user id> for a user, URL-encoded."`
}

type updateCustomerPolicyRequest struct {
	OrganizationId string          `path:"organization_id"`
	Scope          PolicyScopeName `path:"scope"`
	Id             string          `path:"id" doc:"The ID of the organization, the ID of the app, or <app id>/<user id> for a user, URL-encoded."`
	Body           Policy
}

func (s *Server) registerUserPolicies(app, manage *apirouting.Router) {
	errs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	serverSide := " A client device cannot call it."
	app.Get("/policies/users", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUserPolicies",
		Summary:     "List the users with a policy",
		Description: "Lists the users of the calling app that have their own policy, by user ID in byte order. " +
			"The list does not include a user with no policy of their own: the app quota, the organization quota or the " +
			"default of the router applies to that user." + serverSide,
		Responses: map[string]*huma.Response{"200": {Description: "A page of users"}},
		Errors:    errs,
	}, s.listUserPolicies))
	app.Get("/policies/users/{user_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getUserPolicy",
		Summary:     "Get the quota of a user",
		Description: "Gets an end user's own quota, the quota that applies with the level of each value, and " +
			"the use today toward a quota from a policy. You can get any user ID, including a user with no " +
			"policy of their own." + serverSide,
		Responses: map[string]*huma.Response{"200": {Description: "The quota of the user"}},
		Errors:    errs,
	}, s.getUserPolicy))
	app.Put("/policies/users/{user_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateUserPolicy",
		Summary:     "Replace the quota of a user",
		Description: "Replaces an end user's own quota. It overrides the app quota, the organization quota and " +
			"the default of the router, for each value separately. For this quota, the router counts the requests " +
			"of the app backend for the user and the requests of the devices of the user. If you do not set quota, " +
			"set it to null, or set neither value in it, the router removes the user's own quota. A user policy can have only a quota. " +
			"The change applies at once on this router and within some seconds on the other routers." + serverSide,
		Responses: map[string]*huma.Response{"200": {Description: "The updated quota of the user"}},
		Errors:    errs,
	}, s.updateUserPolicy))
	app.Delete("/policies/users/{user_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteUserPolicy",
		Summary:       "Delete the quota of a user",
		Description:   "Deletes an end user's own quota. Then the app quota, the organization quota or the default of the router applies. If the user has no quota of their own, the response is a 204." + serverSide,
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "The user has no policy of their own"}},
		Errors:        errs,
	}, s.deleteUserPolicy))

	staff := " Only Stream staff can call it, with a management JWT that has the scope `manage`. The audit log records " +
		"a change with the source manage. If the app or the app of the user policy is not in the organization, the response is a 404. " +
		"If the ID of an organization policy is not the organization in the path, the response is also a 404."
	manageErrs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	managePolicyPath := strings.TrimPrefix(customerPolicyPath, "/v1/manage")
	manage.Get(managePolicyPath, apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCustomerPolicy",
		Summary:     "Get a customer policy",
		Description: "Gets the policy of an organization, an app or an end user, as the customer gets it." + staff,
		Tags:        []string{staffTag},
		Security:    manageSecurity,
		Responses:   map[string]*huma.Response{"200": {Description: "The policy"}},
		Errors:      manageErrs,
	}, s.getCustomerPolicy))
	manage.Put(managePolicyPath, apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateCustomerPolicy",
		Summary:     "Replace a customer policy",
		Description: "Replaces the policy of an organization, an app or an end user, with the same rules as for the " +
			"customer. A user policy can have only a quota. If you set budget, the response is a 400 budget_moved: " +
			"use /v1/manage/spend/limits. This operation cannot change require_own_stream_app of an organization " +
			"policy. The customer can change a policy that Stream staff write. The audit log records a change of an " +
			"app policy or a user policy under the app, so queryAudit of the app shows it. It records a change of " +
			"an organization policy under the organization ID, so only the management audit shows it." + staff,
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The stored policy"}},
		Errors:    manageErrs,
	}, s.updateCustomerPolicy))
}

// userPolicyCaller is the app a user policy call is about.
func (s *Server) userPolicyCaller(ctx context.Context) (string, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return "", errMissingCustomer
	}
	if s.policies == nil {
		return "", errNoPolicies
	}
	return customerID, nil
}

// refuseReservedUserID refuses a user id that Stream keeps for itself (validation.UserID). name is the field the id
// came in, and the error names it.
func refuseReservedUserID(name, userID string) (APIError, bool) {
	if refused := validation.UserID(name, userID); refused != nil {
		return invalidRequest(name + " " + refused.Message), true
	}
	return APIError{}, false
}

// checkUserID holds a user id to Stream Chat's rule, as a spend limit's is.
func checkUserID(userID string) error {
	if !limitUserID.MatchString(userID) || usage.IDProblem(userID) != "" {
		return invalidRequest("user_id must have 1 to 255 characters of A-Z, a-z, 0-9, @, _, ., - and space")
	}
	return nil
}

func (s *Server) listUserPolicies(ctx context.Context, request *ListUserPoliciesParams) (*userPolicyPageResponse, error) {
	appID, err := s.userPolicyCaller(ctx)
	if err != nil {
		return nil, err
	}
	after, err := decodeCursor[userPolicyPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	var position string
	if after != nil {
		position = after.UserID
	}
	rows, err := s.store.Policies.SelectUsers(ctx, appID, position, request.Limit)
	if err != nil {
		return nil, err
	}
	limit := request.Limit
	if limit <= 0 || limit > store.UserPolicyLimit {
		limit = store.UserPolicyLimit
	}
	rows, more := page(rows, limit)
	answer := UserPolicyPage{Items: make([]UserPolicyEntry, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		_, userID, _ := store.SplitUserScopeID(row.ScopeID)
		answer.Items = append(answer.Items, UserPolicyEntry{UserId: userID, Quota: quotaFor(row.Document.Quota), UpdatedAt: row.UpdatedAt})
	}
	if more && len(answer.Items) > 0 {
		answer.NextCursor = encodeCursor(userPolicyPosition{UserID: answer.Items[len(answer.Items)-1].UserId})
	}
	return &userPolicyPageResponse{Body: answer}, nil
}

func (s *Server) getUserPolicy(ctx context.Context, request *userIDRequest) (*userPolicyResponse, error) {
	appID, err := s.userPolicyCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkUserID(request.UserId); err != nil {
		return nil, err
	}
	answer, err := s.loadUserPolicy(ctx, appID, request.UserId)
	if err != nil {
		return nil, err
	}
	return &userPolicyResponse{Body: answer}, nil
}

func (s *Server) updateUserPolicy(ctx context.Context, request *updateUserPolicyRequest) (*userPolicyResponse, error) {
	appID, err := s.userPolicyCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkUserID(request.UserId); err != nil {
		return nil, err
	}
	if err := s.saveUserPolicy(ctx, appID, request.UserId, request.Body.Quota, appID); err != nil {
		return nil, err
	}
	answer, err := s.loadUserPolicy(ctx, appID, request.UserId)
	if err != nil {
		return nil, err
	}
	return &userPolicyResponse{Body: answer}, nil
}

func (s *Server) deleteUserPolicy(ctx context.Context, request *userIDRequest) (*struct{}, error) {
	appID, err := s.userPolicyCaller(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkUserID(request.UserId); err != nil {
		return nil, err
	}
	return nil, s.saveUserPolicy(ctx, appID, request.UserId, nil, appID)
}

// saveUserPolicy replaces a user's own quota, or removes it when sent sets no number, and
// audits the change under auditedAs.
func (s *Server) saveUserPolicy(ctx context.Context, appID, userID string, sent *Quota, auditedAs string) error {
	id := store.UserScopeID(appID, userID)
	before, err := s.store.Policies.Get(ctx, store.ScopeUser, id)
	if err != nil {
		return err
	}
	after := store.PolicyDocument{Quota: toStoreQuota(sent)}
	action := store.AuditUpdated
	if after.Quota == nil {
		if _, err := s.policies.Delete(ctx, store.ScopeUser, id); err != nil {
			return err
		}
		action = store.AuditDeleted
	} else if err := s.policies.Save(ctx, store.ScopeUser, id, after); err != nil {
		return err
	}
	s.auditAs(ctx, auditedAs, auditRecord{
		ResourceType: store.AuditPolicy, ResourceID: "user:" + id, ResourceName: string(store.ScopeUser),
		Action: action, Changes: auditDiff(before, after),
	})
	return nil
}

// loadUserPolicy is a user's own quota, what they are held to and what they spent today.
func (s *Server) loadUserPolicy(ctx context.Context, appID, userID string) (UserPolicy, error) {
	own, err := s.store.Policies.Get(ctx, store.ScopeUser, store.UserScopeID(appID, userID))
	if err != nil {
		return UserPolicy{}, err
	}
	held := s.quota.Effective(ctx, appID, userID)
	messages, tokens, reset, err := s.quota.Today(ctx, appID, userID)
	if err != nil {
		s.logger.Error("could not read what a user spent today", "app_id", appID, "error", err)
	}
	return UserPolicy{
		UserId: userID, Quota: quotaFor(own.Quota),
		Effective: EffectiveQuota{
			MessagesPerUserPerDay: held.Messages.PerDay, MessagesSetBy: quotaLevel(held.Messages.By),
			TokensPerUserPerDay: held.Tokens.PerDay, TokensSetBy: quotaLevel(held.Tokens.By),
		},
		Messages: messages, Tokens: tokens, ResetsAt: reset,
	}, nil
}

func quotaLevel(by quota.Setter) QuotaLevel {
	switch by.Level {
	case quota.LevelUser:
		return QuotaLevelUser
	case quota.LevelApp:
		return QuotaLevelApp
	case quota.LevelOrganization:
		return QuotaLevelOrganization
	}
	return QuotaLevelDefault
}

// customerScope is the scope and id a staff call names, once the id is known to be the
// organization's: the organization itself, one of its apps, or a user of one.
func (s *Server) customerScope(ctx context.Context, organizationID string, scope PolicyScopeName, id string) (store.PolicyScope, string, error) {
	unknown := notFound(fmt.Sprintf("the %s with ID %q does not exist in the organization %q", scope, quote.Value(id), quote.Value(organizationID)))
	switch store.PolicyScope(scope) {
	case store.ScopeOrganization:
		if id != organizationID {
			return "", "", unknown
		}
		return store.ScopeOrganization, id, nil
	case store.ScopeApp:
		return store.ScopeApp, id, s.checkOrganizationApp(ctx, organizationID, id, unknown)
	case store.ScopeUser:
		appID, userID, ok := store.SplitUserScopeID(id)
		if !ok {
			return "", "", invalidRequest("the ID of a user policy must have the form <app id>/<user id>")
		}
		if err := checkUserID(userID); err != nil {
			return "", "", err
		}
		unknownApp := notFound(fmt.Sprintf("the app with ID %q does not exist in the organization %q", quote.Value(appID), quote.Value(organizationID)))
		return store.ScopeUser, id, s.checkOrganizationApp(ctx, organizationID, appID, unknownApp)
	}
	return "", "", invalidRequest(`scope must be "organization", "app" or "user"`)
}

// checkOrganizationApp answers unknown for an app that is not the organization's.
func (s *Server) checkOrganizationApp(ctx context.Context, organizationID, appID string, unknown APIError) error {
	in, err := s.store.Apps.Holds(ctx, organizationID, appID)
	if err != nil {
		return err
	}
	if !in {
		return unknown
	}
	return nil
}

func (s *Server) getCustomerPolicy(ctx context.Context, request *customerPolicyRequest) (*policyResponse, error) {
	if s.policies == nil {
		return nil, errNoPolicies
	}
	scope, id, err := s.customerScope(ctx, request.OrganizationId, request.Scope, request.Id)
	if err != nil {
		return nil, err
	}
	policy, err := s.loadPolicy(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}

func (s *Server) updateCustomerPolicy(ctx context.Context, request *updateCustomerPolicyRequest) (*policyResponse, error) {
	if s.policies == nil {
		return nil, errNoPolicies
	}
	scope, id, err := s.customerScope(ctx, request.OrganizationId, request.Scope, request.Id)
	if err != nil {
		return nil, err
	}
	sent := request.Body
	if sent.Budget != nil {
		return nil, errBudgetMoved
	}
	// The audit log keeps an app's and its users' under the app, and an organization's under it.
	auditedAs := id
	if scope == store.ScopeUser {
		appID, userID, _ := store.SplitUserScopeID(id)
		if refusal := appPolicyOnly(sent, "a user policy"); refusal != nil {
			return nil, refusal
		}
		if sent.DataPolicy != nil || sent.PromptInjection != nil || sent.PromptInjectionFailClosed != nil ||
			sent.AllowedModels != nil || sent.Tags != nil || sent.RequireOwnStreamApp != nil || sent.BalanceWarningMicros != nil ||
			sent.ToolOutputRetention != nil || sent.ConversationRetention != nil || sent.ResumeHistory != nil {
			return nil, errUserPolicyQuotaOnly
		}
		if err := s.saveUserPolicy(ctx, appID, userID, sent.Quota, appID); err != nil {
			return nil, err
		}
		policy, err := s.loadPolicy(ctx, scope, id)
		if err != nil {
			return nil, err
		}
		return &policyResponse{Body: policy}, nil
	}
	policy, err := s.savePolicy(ctx, scope, id, sent, auditedAs)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}
