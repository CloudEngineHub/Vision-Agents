package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var (
	errNoPolicies     = notConfigured("policies", "this deployment cannot store policies")
	errNoOrganization = APIError{
		Type: ErrorTypeInvalidRequest, Code: codeMissingOrganization,
		Message: "the request has no organization: use an API key of an organization, " +
			"or a token with an organization_id claim",
	}

	// errBudgetMoved answers a policy that still sends a budget.
	errBudgetMoved = APIError{
		Type: ErrorTypeInvalidRequest, Code: codeBudgetMoved,
		Message: "budget is not accepted: set spend limits with /v1/spend/limits",
	}
)

// Policy is what an organization or an app decided about data handling, prompt injection,
// which models may be used and how usage is labelled.
type Policy struct {
	Budget                     map[string]any    `json:"budget,omitempty" deprecated:"true" doc:"Deprecated: use /v1/spend/limits. If you set it, the response is a 400 budget_moved."`
	Quota                      *Quota            `json:"quota,omitempty"`
	DataPolicy                 *PolicyDataPolicy `json:"data_policy,omitempty"`
	PromptInjection            *bool             `json:"prompt_injection,omitempty" doc:"If true, the router checks the input of each LLM response for prompt injection: the user turn and the tool results. The check runs while the model answers and adds no time to the first token. If it finds an injection, the response fails with prompt_injection before the router acts on its tool calls. The router also removes each knowledge passage that is an injection before the model reads it. The check cannot read images, so a response with an image in its newest input fails with prompt_injection. Images include photos, camera and video frames, and tool screenshots. Do not turn it on for an agent that must see images."`
	PromptInjectionFailClosed  *bool             `json:"prompt_injection_fail_closed,omitempty" doc:"If true, the router refuses a response when the prompt injection check cannot finish, for example because the decision model is not available or too slow. The response fails with prompt_injection_unchecked, a 503, and the router does not act on its tool calls. You can send the request again. On a deployment with no decision model, the router refuses all checked responses. It applies only when prompt_injection is on. A true value in the organization policy or the app policy applies to the app."`
	AllowedModels              *[]string         `json:"allowed_models,omitempty" example:"[\"deepseek/DeepSeek-V4-Flash-0731\"]" doc:"The models that the router can route requests to, as provider/model, in all modalities. Each model must be available on this deployment or be a custom model. By default, all models are allowed. With an empty list, no model is allowed. The router refuses a request if all of its models are outside the list. A failover never uses such a model."`
	Tags                       map[string]string `json:"tags,omitempty" example:"{\"application\":\"support\"}" doc:"Labels that the router records on each usage row. They override the labels of the request with the same keys. The tags of the request and these tags together must have 16 tags or fewer."`
	RequireOwnStreamApp        *bool             `json:"require_own_stream_app,omitempty" doc:"If true, the router never writes the data of the app to the Stream app of the router in app mode, also when the app has no registered Stream app of its own. The app can only read the data that it wrote there before. A true value in the organization policy or the app policy applies to the app. In the organization policy, only the operator of the router can change it. If you do not set it in an update of the organization policy, the stored value does not change."`
	ResumeHistory              *ResumeHistory    `json:"resume_history,omitempty" doc:"How the sessions of this scope get the history of a conversation that they continue. The most specific level applies, for each field: a server-side session request, then its agent config, then the app policy, then the organization policy, then the default of the router."`
	BalanceWarningMicros       *int64            `json:"balance_warning_micros,omitempty" minimum:"0" example:"20000000" doc:"The balance warning threshold of the organization, in millionths of a dollar. At or below it, each response to a backend has the header X-Stream-Balance-Warning: low. The stream event destinations of the organization get one account.balance_low event. It overrides the threshold of the tier and the threshold that Stream set for the organization. By default, one of those applies. You can set it only in the organization policy."`
	AllowedReturnURLs          []string          `json:"allowed_return_urls,omitempty" maxItems:"32" uniqueItems:"true" example:"[\"https://app.example/connected\",\"com.example.app:/connected\"]" doc:"The return URLs that a client device of the app can send as return_url when it creates a session. A return_url from a client device must match one entry, so with no entry a device cannot set one. A return_url from your backend needs no entry. When you continue or fork a session that a client device opened, the new session keeps the return_url only while an entry still matches it. Otherwise the return_url is dropped, and the continue or fork still succeeds. A fork that a client device makes is checked the same way, whoever opened the session it forks. An entry matches a URL with the same scheme, host, port and path, and the router ignores the query of the URL. An entry that ends in /* also matches each path under it, for example https://app.example/connected/*. An http loopback entry with no port matches each port. An entry must not have a query. Set this list only in the app policy."`
	RequireConsentConfirmation *bool             `json:"require_consent_confirmation,omitempty" doc:"If true, a consent that a session starts with a return_url of a native app scheme or a loopback http URL connects only after the user of the session confirms it. The browser goes back to return_url with status awaiting_confirmation, authorization_id and confirmation_code, and the client of the session sends them in a confirm_consent frame on the events socket of the session (/v1/agents/sessions/{id}/events). Set it only in the app policy."`
	ToolOutputRetention        *string           `json:"tool_output_retention,omitempty" pattern:"^(|none|[1-9][0-9]*[hd])$" patternDescription:"none, a number of hours such as 12h, or a number of days such as 30d" example:"30d" doc:"How long a session stores the tool data of its recorded turns: the tool arguments and result, the search query and the tool error text. With none, the session stores no tool data. With a duration from 1h to 3650d, such as 12h or 30d, the router removes the data within minutes after that time from the call. The item still has its tool name, time, call ID and failure state, so the item order and the tool usage do not change. By default, or with an empty string, the session stores the data for its full life. The shortest value of the organization policy, the app policy and the output_retention of the tool group or connector binding applies. A change applies to the tool calls that the router records after it. When you delete a session, the router deletes all its data at once."`
	ConversationRetention      *string           `json:"conversation_retention,omitempty" pattern:"^(|none|[1-9][0-9]*[hd])$" patternDescription:"none, a number of hours such as 24h, or a number of days such as 90d" example:"90d" doc:"How long the router keeps inactive conversations, turns, documents, calls, and closed episodes before deleting them in the background. Defaults to 90d when neither the organization policy nor the app policy sets a value. With none, automatic pruning is disabled. Set a duration from 24h to 1825d, or up to 3650d in an enterprise organization policy. The shortest finite value of the organization policy and the app policy applies; an app cannot weaken a finite organization ceiling with none. Pinned sessions, aggregated usage metrics, and learned memories are not deleted."`
}

func (*Policy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The policy of an organization or an app: data handling, prompt injection, allowed " +
		"models and usage labels. If you do not set a field, the policy has no value for it, and the value of " +
		"the other level applies. The exception is allowed_return_urls, which only the app policy has."
	return schema
}

// Resolve refuses a retired budget (with its own budget_moved code) and any retention,
// data policy, tag or allowed return URL that no tag on the struct can check.
func (p *Policy) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if p.Budget != nil {
		return []error{errBudgetMoved}
	}
	var retention, conversationRetention *huma.ErrorDetail
	if message, ok := toolOutputRetentionComplaint("tool_output_retention", options.Retention(value(p.ToolOutputRetention))); !ok {
		retention = invalid(prefix, "tool_output_retention", message, nil)
	}
	if message, ok := conversationRetentionComplaint("conversation_retention", options.Retention(value(p.ConversationRetention))); !ok {
		conversationRetention = invalid(prefix, "conversation_retention", message, nil)
	}
	found := problems(
		retention,
		conversationRetention,
		errorDetailFrom(prefix, "data_policy", toStorePolicyDataPolicy(p.DataPolicy).Floor().Validate()),
		errorDetailFrom(prefix, "tags", routing.Tags(p.Tags).Validate()),
	)
	for i, entry := range p.AllowedReturnURLs {
		if err := returnurl.CheckEntry(entry); err != nil {
			location := fmt.Sprintf("%s[%d]", prefix.With("allowed_return_urls"), i)
			found = append(found, &huma.ErrorDetail{Message: err.Error(), Location: location})
		}
	}
	return found
}

// PolicyDataPolicy is what a policy requires of what happens to what its requests send. It has
// no region: where work is done is an agent's own, or a direct call's.
type PolicyDataPolicy struct {
	AllowTraining *bool   `json:"allow_training,omitempty" doc:"If false, the router uses only providers that state that they do not train on the data. A provider with no published statement counts as a provider that trains on the data. By default, there is no training rule."`
	Retention     *string `json:"retention,omitempty" doc:"The maximum time that a provider can store the data: none, or a duration such as 30d or 24h. By default, there is no retention rule." example:"none"`
	Hipaa         *bool   `json:"hipaa,omitempty" doc:"If true, every agent of the app has hipaa, and an agent that sets it to false is refused. The router sends data only to providers that have a signed business associate agreement (BAA) with this deployment: for models, knowledge bases, sandboxes and memory. For health data that HIPAA protects, set it to true. A model on your own provider key, a custom model and your own account at a provider do not count. Only the app policy can have it: the organization policy refuses it. By default, there is no BAA rule."`
}

func (*PolicyDataPolicy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The data rules of an organization or an app for its requests. They apply to each routed " +
		"request with the rules of the request. The router routes a request only to a model whose declared data " +
		"handling meets both, and refuses it otherwise. These rules do not set the region: it comes from the agent " +
		"or from data_policy.region of a direct call. The object must not have region or other unknown fields."
	schema.AdditionalProperties = false
	return schema
}

// toStorePolicyDataPolicy and policyDataPolicyFor move a policy's data policy between the two shapes.
func toStorePolicyDataPolicy(sent *PolicyDataPolicy) store.PolicyDataPolicy {
	if sent == nil {
		return store.PolicyDataPolicy{}
	}
	return store.PolicyDataPolicy{AllowTraining: sent.AllowTraining, Retention: options.Retention(value(sent.Retention)), HIPAA: sent.Hipaa}
}

func policyDataPolicyFor(stored store.PolicyDataPolicy) *PolicyDataPolicy {
	if !stored.Floor().Asks() {
		return nil
	}
	return &PolicyDataPolicy{AllowTraining: stored.AllowTraining, Retention: optional(string(stored.Retention)), Hipaa: stored.HIPAA}
}

// Quota is what one end user may spend in a UTC day: on an organization's policy the default
// for every user of its apps, on an app's the default for its users, and on a user's their own.
type Quota struct {
	// The maximums only catch a typo: a person who asked for a response every ten seconds
	// round the clock would still be under 10,000 a day, so 10,000,000 is a thousand of
	// them, and 10^12 tokens is a thousand times 10,000,000 responses of 100,000 tokens.
	MessagesPerUserPerDay *int64 `json:"messages_per_user_per_day,omitempty" minimum:"0" maximum:"10000000" example:"20000" doc:"The maximum number of responses for one end user in a UTC day. With 0, there is no limit. By default, the value of the next level applies: the app, then the organization, then the default of the router."`
	TokensPerUserPerDay   *int64 `json:"tokens_per_user_per_day,omitempty" minimum:"0" maximum:"1000000000000" example:"50000000" doc:"The maximum number of input and output tokens of the responses for one end user in a UTC day. With 0, there is no limit. By default, the value of the next level applies, as for messages_per_user_per_day."`
}

func (*Quota) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The maximum use of one end user in a UTC day. For each value, the first level with a " +
		"value applies: the user policy (/v1/policies/users/{user_id}), the app policy, the organization policy, " +
		"then the default of the router. A quota in a policy counts only by user, and counts all use of the user: " +
		"from their devices and from the app backend for the user. The default of the router counts only the " +
		"requests of devices. It also counts by device IP address, and an IPv6 address by its /64. In a session " +
		"that the app backend opened, a turn counts toward the quota of its sender, on the UTC day of the turn. " +
		"A request over the quota gets a 429 rate_limited with Retry-After, and its message gives the quota. " +
		"A counted request has the headers X-Quota-Limit, X-Quota-Remaining and X-Quota-Reset."
	return schema
}

type policyRequest struct {
	Body Policy
}

type policyResponse struct {
	Body Policy
}

func (s *Server) registerPolicies(route *apirouting.Router) {
	errs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	route.Get("/policies/app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAppPolicy",
		Summary:     "Get the app policy",
		Description: "Gets the policy of the calling app. The organization policy also applies. For data_policy, " +
			"prompt_injection, prompt_injection_fail_closed, allowed_models, require_own_stream_app, " +
			"tool_output_retention and conversation_retention, the app can make it stricter. The app cannot make it weaker. The tags of the organization " +
			"override the tags of the app. The quota and resume_history of the app replace those of the " +
			"organization, for each value that the app sets. Only the app policy has allowed_return_urls. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The app policy"},
		},
		Errors: errs,
	}, s.getAppPolicy))
	route.Put("/policies/app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateAppPolicy",
		Summary:     "Replace the app policy",
		Description: "Replaces the policy of the calling app. If you do not set a field, the app policy has no " +
			"value for it, and the value of the organization policy applies. The exception is allowed_return_urls: " +
			"the organization policy has none, so with no entry here a client device cannot set return_url. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The stored policy"}},
		Errors:    errs,
	}, s.updateAppPolicy))
	route.Get("/policies/organization", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getOrganizationPolicy",
		Summary:     "Get the organization policy",
		Description: "Gets the policy of the organization of the calling app. It applies to each app that the " +
			"router saw with this organization. If the request has no organization, the response is a 400. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The organization policy"},
		},
		Errors: errs,
	}, s.getOrganizationPolicy))
	route.Put("/policies/organization", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateOrganizationPolicy",
		Summary:     "Replace the organization policy",
		Description: "Replaces the policy of the organization of the calling app. If you do not set a field, " +
			"the policy has no value for it, unless its description says otherwise. If the request has no " +
			"organization, the response is a 400. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The stored policy"}},
		Errors:    errs,
	}, s.updateOrganizationPolicy))
}

// getAppPolicy returns what the calling app decided.
func (s *Server) getAppPolicy(ctx context.Context, _ *struct{}) (*policyResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.policies == nil {
		return nil, errNoPolicies
	}
	policy, err := s.loadPolicy(ctx, store.ScopeApp, customerID)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}

// updateAppPolicy replaces what the calling app decided.
func (s *Server) updateAppPolicy(ctx context.Context, request *policyRequest) (*policyResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.policies == nil {
		return nil, errNoPolicies
	}
	policy, err := s.savePolicy(ctx, store.ScopeApp, customerID, request.Body, customerID)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}

// getOrganizationPolicy returns what the calling app's organization decided.
func (s *Server) getOrganizationPolicy(ctx context.Context, _ *struct{}) (*policyResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.policies == nil {
		return nil, errNoPolicies
	}
	organizationID := OrganizationFrom(ctx)
	if organizationID == "" {
		return nil, errNoOrganization
	}
	policy, err := s.loadPolicy(ctx, store.ScopeOrganization, organizationID)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}

// updateOrganizationPolicy replaces what the calling app's organization decided.
func (s *Server) updateOrganizationPolicy(ctx context.Context, request *policyRequest) (*policyResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.policies == nil {
		return nil, errNoPolicies
	}
	organizationID := OrganizationFrom(ctx)
	if organizationID == "" {
		return nil, errNoOrganization
	}
	policy, err := s.savePolicy(ctx, store.ScopeOrganization, organizationID, request.Body, customerID)
	if err != nil {
		return nil, err
	}
	return &policyResponse{Body: policy}, nil
}

// savePolicy validates and stores a policy, audits it under auditedAs, and returns it as it
// now reads.
func (s *Server) savePolicy(ctx context.Context, scope store.PolicyScope, id string, sent Policy, auditedAs string) (Policy, error) {
	document := store.PolicyDocument{
		Quota:                      toStoreQuota(sent.Quota),
		DataPolicy:                 toStorePolicyDataPolicy(sent.DataPolicy),
		PromptInjection:            sent.PromptInjection,
		PromptInjectionFailClosed:  sent.PromptInjectionFailClosed,
		AllowedModels:              sent.AllowedModels,
		Tags:                       sent.Tags,
		RequireOwnStreamApp:        sent.RequireOwnStreamApp,
		BalanceWarningMicros:       sent.BalanceWarningMicros,
		ToolOutputRetention:        options.Retention(value(sent.ToolOutputRetention)),
		ConversationRetention:      options.Retention(value(sent.ConversationRetention)),
		AllowedReturnURLs:          sent.AllowedReturnURLs,
		RequireConsentConfirmation: sent.RequireConsentConfirmation,
	}
	if sent.ResumeHistory != nil {
		resume := resumeHistoryOr(store.ResumeHistory{}, sent.ResumeHistory)
		document.ResumeHistory = &resume
	}
	// Credit is the organization's, so the balance it is warned at is too.
	if scope == store.ScopeApp && sent.BalanceWarningMicros != nil {
		return Policy{}, invalidRequest("an app policy must not have balance_warning_micros: set it in the organization policy")
	}
	// These settings belong to one app, but any app's backend can write its organization's policy, so the organization policy refuses them.
	if scope == store.ScopeOrganization {
		if refusal := appPolicyOnly(sent, "the organization policy"); refusal != nil {
			return Policy{}, refusal
		}
	}
	// Any app's backend can write its organization's policy, so the one setting that keeps
	// every app of an organization out of the shared Stream app is the operator's alone. It
	// is never written over HTTP, and the store keeps it as it was. Sending back what was
	// read is fine, so a policy read and written again round-trips; changing it is refused.
	if scope == store.ScopeOrganization {
		if sent.RequireOwnStreamApp != nil {
			existing, err := s.store.Policies.Get(ctx, scope, id)
			if err != nil {
				return Policy{}, err
			}
			if *sent.RequireOwnStreamApp != value(existing.RequireOwnStreamApp) {
				return Policy{}, invalidRequest("only the operator of the router can change require_own_stream_app of an organization policy")
			}
		}
		document.RequireOwnStreamApp = nil
	}
	// Retention above 1825d (up to 3650d) is reserved for enterprise organization policies.
	if document.ConversationRetention != "" && document.ConversationRetention != options.RetentionNone {
		if window, ok := document.ConversationRetention.Window(); ok && window > store.MaxConversationRetention {
			if scope != store.ScopeOrganization {
				return Policy{}, validationError(field.List(field.Invalid("body.conversation_retention",
					"must be none or a duration from 24h to 1825d (values up to 3650d require an enterprise organization policy)", nil)).Err())
			}
			tier, err := s.store.Organizations.Tier(ctx, id)
			if err != nil {
				return Policy{}, err
			}
			if !isEnterpriseTier(tier) {
				return Policy{}, validationError(field.List(field.Invalid("body.conversation_retention",
					"must be none or a duration from 24h to 1825d (values up to 3650d require an enterprise organization)", nil)).Err())
			}
		}
	}
	for _, model := range value(sent.AllowedModels) {
		if !s.routes(model) {
			return Policy{}, invalidRequest(fmt.Sprintf("the model %q in allowed_models is not available on this deployment", quote.Value(model)))
		}
	}
	// Read before the write, so the entry can say what the setting was.
	before, err := s.store.Policies.Get(ctx, scope, id)
	if err != nil {
		return Policy{}, err
	}
	if err := s.policies.Save(ctx, scope, id, document); err != nil {
		return Policy{}, err
	}
	s.auditAs(ctx, auditedAs, auditRecord{
		ResourceType: store.AuditPolicy, ResourceID: id, ResourceName: string(scope),
		Action: store.AuditUpdated, Changes: auditDiff(before, document),
	})
	if before.ConversationRetention != document.ConversationRetention {
		switch scope {
		case store.ScopeApp:
			s.syncChatRetentionForApp(ctx, id)
		case store.ScopeOrganization:
			s.syncChatRetentionForOrg(ctx, id, auditedAs)
		}
	}
	return s.loadPolicy(ctx, scope, id)
}

// appPolicyOnly refuses allowed_return_urls, require_consent_confirmation and data_policy.hipaa in a policy that is not an app's.
func appPolicyOnly(sent Policy, policy string) error {
	message := "must be set in the app policy, not in " + policy
	var returnURLs, confirmation, hipaa *field.Error
	if sent.DataPolicy != nil && sent.DataPolicy.Hipaa != nil {
		hipaa = field.Invalid("body.data_policy.hipaa", message, nil)
	}
	if sent.AllowedReturnURLs != nil {
		returnURLs = field.Invalid("body.allowed_return_urls", message, nil)
	}
	if sent.RequireConsentConfirmation != nil {
		confirmation = field.Invalid("body.require_consent_confirmation", message, nil)
	}
	return validationError(field.List(returnURLs, confirmation, hipaa).Err())
}

// loadPolicy reads a scope's policy.
func (s *Server) loadPolicy(ctx context.Context, scope store.PolicyScope, id string) (Policy, error) {
	document, err := s.store.Policies.Get(ctx, scope, id)
	if err != nil {
		return Policy{}, err
	}
	return Policy{
		Quota:                      quotaFor(document.Quota),
		DataPolicy:                 policyDataPolicyFor(document.DataPolicy),
		PromptInjection:            document.PromptInjection,
		PromptInjectionFailClosed:  document.PromptInjectionFailClosed,
		AllowedModels:              document.AllowedModels,
		Tags:                       document.Tags,
		RequireOwnStreamApp:        document.RequireOwnStreamApp,
		ResumeHistory:              renderedResumeHistory(value(document.ResumeHistory)),
		BalanceWarningMicros:       document.BalanceWarningMicros,
		ToolOutputRetention:        optional(string(document.ToolOutputRetention)),
		ConversationRetention:      optional(string(document.ConversationRetention)),
		AllowedReturnURLs:          document.AllowedReturnURLs,
		RequireConsentConfirmation: document.RequireConsentConfirmation,
	}, nil
}

// The shortest and longest tool output retention a setting may name. Less than an hour is
// within reach of how often redaction runs, so it would promise more than is done; ten
// years only catches a typo, since leaving it out keeps it for as long as the session.
const (
	minToolOutputRetention = time.Hour
	maxToolOutputRetention = 3650 * 24 * time.Hour
)

// toolOutputRetentionComplaint refuses a tool output retention that is not none, empty, or
// a duration between the bounds.
func toolOutputRetentionComplaint(field string, retention options.Retention) (string, bool) {
	if retention == "" || retention == options.RetentionNone {
		return "", true
	}
	window, ok := retention.Window()
	if !ok || window < minToolOutputRetention || window > maxToolOutputRetention {
		return fmt.Sprintf("%s must be none or a duration from 1h to 3650d, for example 30d", field), false
	}
	return "", true
}

// conversationRetentionComplaint refuses a conversation retention that is not none, empty, or
// a duration within the outer 24h..3650d bounds; the 1825d standard cap is enforced per scope
// and organization tier in savePolicy.
func conversationRetentionComplaint(field string, retention options.Retention) (string, bool) {
	if retention == "" || retention == options.RetentionNone {
		return "", true
	}
	window, ok := retention.Window()
	if !ok || window < store.MinConversationRetention || window > store.MaxEnterpriseConversationRetention {
		return fmt.Sprintf("%s must be none or a duration from 24h to 1825d (up to 3650d for enterprise organizations), for example 90d", field), false
	}
	return "", true
}

// isEnterpriseTier reports whether an organization's billing tier grants enterprise overrides.
func isEnterpriseTier(tier string) bool {
	lower := strings.ToLower(strings.TrimSpace(tier))
	return lower == "enterprise" || strings.HasPrefix(lower, "enterprise-") || strings.HasPrefix(lower, "enterprise_")
}

// toStoreQuota is a sent quota as it is stored. One that sets neither number is no opinion.
func toStoreQuota(sent *Quota) *store.Quota {
	if sent == nil || sent.MessagesPerUserPerDay == nil && sent.TokensPerUserPerDay == nil {
		return nil
	}
	return &store.Quota{
		MessagesPerUserPerDay: sent.MessagesPerUserPerDay,
		TokensPerUserPerDay:   sent.TokensPerUserPerDay,
	}
}

// quotaFor is a stored quota as it reads out.
func quotaFor(stored *store.Quota) *Quota {
	if stored == nil {
		return nil
	}
	return &Quota{
		MessagesPerUserPerDay: stored.MessagesPerUserPerDay,
		TokensPerUserPerDay:   stored.TokensPerUserPerDay,
	}
}

// routes reports whether a "provider/model" is one some modality here routes to. A
// customer's own model is taken on its word, since it may be added after the policy is.
func (s *Server) routes(model string) bool {
	if _, own := routing.CustomName(model); own {
		return true
	}
	for _, router := range s.routers {
		if _, ok := router.Config().Provider(model); ok {
			return true
		}
	}
	return false
}
