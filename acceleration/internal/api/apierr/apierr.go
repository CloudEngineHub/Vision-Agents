// Package apierr holds the failure the API answers a request with, and the envelope it is sent in.
package apierr

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

// SomethingWentWrong is all a client is told of a failure that is not its own: what went
// wrong is in the access log, under the request id.
const SomethingWentWrong = "something went wrong"

// ErrorType is the kind of a failure, and decides the status it is answered with.
type ErrorType string

const (
	ErrorTypeInvalidRequest       ErrorType = "invalid_request"
	ErrorTypeAuthentication       ErrorType = "authentication"
	ErrorTypePermission           ErrorType = "permission"
	ErrorTypePaymentRequired      ErrorType = "payment_required"
	ErrorTypeNotFound             ErrorType = "not_found"
	ErrorTypeMethodNotAllowed     ErrorType = "method_not_allowed"
	ErrorTypeNotAcceptable        ErrorType = "not_acceptable"
	ErrorTypeConflict             ErrorType = "conflict"
	ErrorTypeGone                 ErrorType = "gone"
	ErrorTypePayloadTooLarge      ErrorType = "payload_too_large"
	ErrorTypeUnsupportedMediaType ErrorType = "unsupported_media_type"
	ErrorTypeRateLimited          ErrorType = "rate_limited"
	ErrorTypeInternal             ErrorType = "internal"
	ErrorTypeUnavailable          ErrorType = "unavailable"
	ErrorTypeTimeout              ErrorType = "timeout"
)

// errorTypes are the types in the order the spec lists them, with the status each is
// answered with and the code a failure of that type has when nothing names it better.
var errorTypes = []struct {
	errorType ErrorType
	status    int
	code      string
}{
	{ErrorTypeInvalidRequest, http.StatusBadRequest, errcode.InvalidRequest},
	{ErrorTypeAuthentication, http.StatusUnauthorized, errcode.Unauthenticated},
	{ErrorTypePermission, http.StatusForbidden, errcode.Forbidden},
	{ErrorTypePaymentRequired, http.StatusPaymentRequired, errcode.PaymentRequired},
	{ErrorTypeNotFound, http.StatusNotFound, errcode.NotFound},
	{ErrorTypeMethodNotAllowed, http.StatusMethodNotAllowed, errcode.MethodNotAllowed},
	{ErrorTypeNotAcceptable, http.StatusNotAcceptable, errcode.NotAcceptable},
	{ErrorTypeConflict, http.StatusConflict, errcode.Conflict},
	{ErrorTypeGone, http.StatusGone, errcode.Gone},
	{ErrorTypePayloadTooLarge, http.StatusRequestEntityTooLarge, errcode.PayloadTooLarge},
	{ErrorTypeUnsupportedMediaType, http.StatusUnsupportedMediaType, errcode.UnsupportedMediaType},
	{ErrorTypeRateLimited, http.StatusTooManyRequests, errcode.RateLimited},
	{ErrorTypeInternal, http.StatusInternalServerError, errcode.InternalError},
	{ErrorTypeUnavailable, http.StatusServiceUnavailable, errcode.Unavailable},
	{ErrorTypeTimeout, http.StatusGatewayTimeout, errcode.Timeout},
}

func (ErrorType) Schema(registry huma.Registry) *huma.Schema {
	values := make([]string, 0, len(errorTypes))
	for _, known := range errorTypes {
		values = append(values, string(known.errorType))
	}
	return schema.NamedEnum(registry, "ErrorType", "The kind of failure. Each type has one HTTP status: "+
		`"invalid_request" 400, "authentication" 401, "payment_required" 402, `+
		`"permission" 403, "not_found" 404, "method_not_allowed" 405, "not_acceptable" 406, "conflict" 409, "gone" 410, `+
		`"payload_too_large" 413, "unsupported_media_type" 415, "rate_limited" 429, "internal" 500, `+
		`"unavailable" 503, "timeout" 504.`, values...)
}

// APIError is a failure an operation answers with on purpose: its type decides the
// status, and the client reads all of it. Any other error an operation returns is answered
// as an internal one, saying nothing of what went wrong.
type APIError struct {
	Type    ErrorType
	Code    string
	Message string
	// Limit is the limit a tier_limit_reached is over, empty for every other code.
	Limit string
	// Feature is the feature a not_configured is about, empty for every other code.
	Feature string
	// Uses lists what uses a connector when the router refuses to delete it. It is nil for every
	// other failure.
	Uses *ConnectorUses
	// exceptionFields is a pointer so that APIError stays comparable. errors.Is matches a shared
	// failure with == only when its type is comparable. callFailure also compares an APIError with ==.
	exceptionFields *map[string]string
	// reason is the text the access line gives as error for this failure. The caller is not sent it.
	reason LoggedReason
}

func (e APIError) Error() string { return e.Message }

// Status is the HTTP status the failure is answered with.
func (e APIError) Status() int {
	for _, known := range errorTypes {
		if known.errorType == e.Type {
			return known.status
		}
	}
	return http.StatusInternalServerError
}

// GetStatus is Status, under the name Huma asks for it by.
func (e APIError) GetStatus() int { return e.Status() }

// LoggedReason is text the router wrote to say why a request was refused. It is a type of its own
// so that only a literal or a constant can be logged: err.Error() or any other string does not
// compile as one, and those can quote what a caller or a provider sent.
type LoggedReason string

// Because is the failure with the reason its access line gives as error. The answer's message is
// not logged, so a refusal is logged by its reason alone.
func (e APIError) Because(reason LoggedReason) APIError {
	e.reason = reason
	return e
}

// WithExceptionFields returns the failure with the fields of the request that it is about. Each
// key is the path of a field in the JSON of the request. Each value is a text to show at that field.
func (e APIError) WithExceptionFields(fields map[string]string) APIError {
	if len(fields) == 0 {
		e.exceptionFields = nil
		return e
	}
	e.exceptionFields = &fields
	return e
}

// ExceptionFields returns the fields of the request that the failure is about. It returns nil
// when the failure has no fields.
func (e APIError) ExceptionFields() map[string]string {
	if e.exceptionFields == nil {
		return nil
	}
	return *e.exceptionFields
}

// Reason is the reason the failure is logged with, empty when it has none.
func (e APIError) Reason() LoggedReason { return e.reason }

// LoggedText is Reason as a string (core.LoggedError), empty when the failure has none.
func (e APIError) LoggedText() string { return string(e.reason) }

// apiError lets Of read the APIError out of a type that embeds it.
func (e APIError) apiError() APIError { return e }

// Of returns the APIError v answers with: an APIError itself, or a type embedding one
// (refusal.MoneyAnswer); false for anything else.
func Of(v any) (APIError, bool) {
	answer, ok := v.(interface{ apiError() APIError })
	if !ok {
		return APIError{}, false
	}
	return answer.apiError(), true
}

// MarshalJSON answers the failure in the error envelope every failure has.
func (e APIError) MarshalJSON() ([]byte, error) {
	encoded := &bytes.Buffer{}
	encoder := json.NewEncoder(encoded)
	// A message quotes what was wrong with the request, which is read rather than put in
	// a page: "expected length >= 1" should not arrive as "\u003e=".
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(ErrorResponse{Error: ErrorDetail{
		Message:         e.Message,
		Type:            e.Type,
		Code:            e.Code,
		ExceptionFields: e.ExceptionFields(),
		Context:         e.context(),
	}})
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), err
}

// context is what the failure's code adds to it, nil when it adds nothing.
func (e APIError) context() *ErrorContext {
	if e.Limit == "" && e.Feature == "" && e.Uses == nil {
		return nil
	}
	return &ErrorContext{Limit: e.Limit, Feature: e.Feature, Uses: e.Uses}
}

// Schema documents the failure as the envelope it is answered in.
func (APIError) Schema(registry huma.Registry) *huma.Schema {
	return registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")
}

// ErrorResponse is the body of every failure the router answers with.
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

func (*ErrorResponse) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The body of each error response. An unexpected failure is a 500 with the type internal " +
		"and the message \"" + SomethingWentWrong + "\". The X-Request-Id response header identifies " +
		"the request in the log of the router."
	return schema
}

// ErrorDetail is what went wrong.
type ErrorDetail struct {
	Message         string            `json:"message" doc:"The description of the failure, for a person. The text can change. A program must use code."`
	Type            ErrorType         `json:"type"`
	Code            string            `json:"code" doc:"The code of the failure, for a program. Each type has a default code: invalid_request, unauthenticated, forbidden, payment_required, not_found, method_not_allowed, not_acceptable, conflict, gone, payload_too_large, unsupported_media_type, rate_limited, internal_error, unavailable and timeout. A failure has the default code of its type when no other code is more specific. A 404 always has the code not_found. The message gives the details of each failure. The router can add more codes. A client must handle a code that is not in this list. The other codes are: validation_failed (400: exception_fields gives each incorrect field), missing_customer, missing_organization, server_side_only, permission_denied (403: the token does not give a permission that the request needs), not_configured (400: this deployment does not have the feature), unsynced_changes (a sync with a check would write over the edits of another person), name_taken (409: use a different name), role_taken (409: another agent config has the role), import_running (409: try again after the current import of the app ends), channel_connection_taken (409: another agent config binds the channel connection), call_unanswered (409: nobody answered the call), call_not_confirmed (503: the phone vendor did not confirm the call: do not place it again at once), call_refused (403: the router refused a call to the number: a retry does not fix this), sandbox_minutes_reached (403: the sandboxed app used its call minutes for the day), no_oauth_client (400: the connector has no OAuth client), scope_subset_outdated (409: the scopes that the app asks its users for do not cover what the request needs: set them again with PUT /v1/agents/connectors/{id}/scopes), invalid_config (400: the agent config cannot start a session), tool_not_configured (400: a function is in no tool group of the agent config), insufficient_credits (402: the organization has no credit), top_up_required (402: the organization has only trial credit), system_limit_reached (402: the organization reached its hard spend limit for the day or the month), spend_limit_reached (402: a spend limit is spent until its reset), user_limit_reached (429: a spend limit on the end user is spent: see Retry-After), spend_check_unavailable (503: the router cannot check the spend now: see Retry-After), budget_moved (400: use a spend limit, not a budget in a policy), limit_above_parent (400: the limit is above a limit of its parent), limit_exists (409: the subject already has a limit at that level and interval), no_limit (409: the subject has no spend limit: make one first), use_team (400: use the team field for a team), invalid_expiry (400: expires_at must be in the future and at most 366 days away), too_many_grants (409: the organization has the maximum of 20 live grants), tier_limit_reached (400: the work is above a tier limit of the organization: context.limit gives the limit), account_suspended (403: the organization is suspended: contact support), telephony_suspended (403: the telephony of the app is suspended: contact support), verification_required (403: verify the organization in the Stream dashboard), wrong_region (403: send the request again to the URL in the Stream-Region-URL header), phone_number_needs_address (400: the phone number needs a verified address: select another number), phone_vendor_failed (503: the phone vendor did not complete the request), phone_number_settling (409: release the new phone number again in a minute), phone_number_held_elsewhere (409: another app has the phone number), phone_taken (409: another user of the app has the phone number), concurrency_limited (429: the app has the maximum number of runs in progress: see Retry-After), shard_unavailable (503: no region can do the work now), model_failed (503: the model failed or gave no answer), prompt_injection (400: the prompt injection screen refused the input: a retry does not fix this), prompt_injection_unchecked (503: the prompt injection screen could not check the input in time), image_unavailable (400: the router could not get the image, or it is not a JPEG, PNG, WebP or GIF), invalid_image (400: the image is not a JPEG, PNG, WebP or GIF), document_too_large (413: a file has too many pages or too much text), document_unreadable (400: the router cannot read the file), invalid_usage_categories (400: the usage categories of the token are not valid), memory_unavailable (503: the memory store deleted nothing: try again later), knowledge_base_in_use (409: agent configs use the knowledge base), carded_session_to_native (400: a session with episode cards cannot change to a speech-to-speech model), provider_takes_no_key (400: the provider does not accept the key of a customer), campaign_locked (409: the state of the campaign does not allow the change), campaign_not_ready (400: the campaign does not have what it needs to call people), consent_required (400: set consent to true), contact_duplicate (409: another contact of the campaign has the same to_number), branch_limit_reached (409: the conversation has 100 edit and regenerate points: continue in a new chat), branch_too_long (409: the branch has more than 100 messages to send again: continue in a new chat), branch_unavailable (410: the copies of the hidden branch were deleted), switch_unfinished (409: a branch switch did not complete: try again). Scheduled tasks also have invalid_schedule, schedule_in_past, schedule_too_far, invalid_timezone, timezone_unknown, invalid_repeat, interval_too_short, too_many_tasks (409) and task_changed (409: read the task again and retry). The price list operations of Stream staff also have invalid_price, price_meters_mismatch, price_tiers_mismatch, sku_in_use and sku_changed (400), confirmation_required (409: set confirm to true), idempotency_key_reused, price_change_in_force and price_change_exists (409), and price_list_not_seeded and price_list_busy (503)."`
	DocURL          string            `json:"doc_url" format:"uri" deprecated:"true" doc:"Deprecated: always empty."`
	ExceptionFields map[string]string `json:"exception_fields,omitempty" doc:"The fields of the request that caused the failure, with any code. Each key is the path of a field in the request JSON, with dots between the parts. An array index is a part, for example skills.0.name. The path of a query parameter starts with \"query.\", for example query.limit. Each value is a text to show at that field, usually a sentence for a person."`
	Context         *ErrorContext     `json:"context,omitempty" doc:"More data about the failure. Only some codes have it. The description of each field gives its code."`
}

// ErrorContext is what one code adds to a failure. Each field is present only with its own code.
type ErrorContext struct {
	Limit   string         `json:"limit,omitempty" doc:"The tier limit that caused the refusal. Only a failure with the code tier_limit_reached has it. For a call or a transfer: \"country\", \"per_day\", \"recipients_per_day\" or \"concurrent\". For the sandbox of an agent config: \"sandbox_network\", \"sandbox_cpu\", \"sandbox_memory_gb\" or \"sandbox_disk_gb\". The router can add more values."`
	Feature string         `json:"feature,omitempty" doc:"The feature that this deployment does not have. Only a failure with the code not_configured has it. For example: agent_configs, sessions, memory, spend_limits, connectors, connections, knowledge, knowledge_urls, telephony, sip_trunks, dlc, campaigns, billing, price_list, policies, scheduled_tasks, voices, simulations, management or agent_call_type. The router can add more values."`
	Uses    *ConnectorUses `json:"uses,omitempty" doc:"All the connections and bindings that use the connector. Only the 409 response to a request that deletes the connector without force=true contains it."`
}

// ConnectorUses lists what uses a connector. A delete without force=true is refused while the
// connector has uses.
type ConnectorUses struct {
	Connections []ConnectorUseConnection `json:"connections" nullable:"false" doc:"The live connections to the connector."`
	Bindings    []ConnectorUseBinding    `json:"bindings" nullable:"false" doc:"The bindings of live agent configs that use the connector."`
}

// ConnectorUseConnection is one connection to a connector.
type ConnectorUseConnection struct {
	ID string `json:"id" doc:"The ID of the connection."`
}

// ConnectorUseBinding is one binding of an agent config that names a connector.
type ConnectorUseBinding struct {
	ConfigName string `json:"config_name" doc:"The name of the agent config."`
	Binding    string `json:"binding" doc:"The alias of the binding in the agent config."`
}

// MarshalJSON writes an empty list as [].
func (u ConnectorUses) MarshalJSON() ([]byte, error) {
	type plain ConnectorUses
	if u.Connections == nil {
		u.Connections = []ConnectorUseConnection{}
	}
	if u.Bindings == nil {
		u.Bindings = []ConnectorUseBinding{}
	}
	return json.Marshal(plain(u))
}
