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

// ErrorTypeEntry is one type of failure, with its HTTP status and its default code.
type ErrorTypeEntry struct {
	Type   ErrorType
	Status int
	Code   string
}

// ErrorTypeEntries returns the types of failure. The order is the order of the list x-error-types in the spec.
func ErrorTypeEntries() []ErrorTypeEntry {
	types := make([]ErrorTypeEntry, 0, len(errorTypes))
	for _, entry := range errorTypes {
		types = append(types, ErrorTypeEntry{Type: entry.errorType, Status: entry.status, Code: entry.code})
	}
	return types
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
		DocURL:          e.DocURL(),
		ExceptionFields: e.ExceptionFields(),
		Context:         e.errorContext(),
	}})
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), err
}

// DocURL is the section of the error codes page that explains the failure's code.
func (e APIError) DocURL() string {
	return errcode.DocURL(e.Code)
}

// errorContext is what the failure's code adds to it, nil when it adds nothing.
func (e APIError) errorContext() *ErrorContext {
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
	Message         string            `json:"message" doc:"The text that tells a person what failed. The text can change, so a program must not read it. A program must read code."`
	Type            ErrorType         `json:"type"`
	Code            string            `json:"code" doc:"The code that identifies the failure. A program reads this code to select what to do. Each code has a section on https://getstream.io/agents/docs/api/errors/. A program must also accept a code that has no section on that page."`
	DocURL          string            `json:"doc_url" format:"uri" doc:"The URL of the section of the code on https://getstream.io/agents/docs/api/errors/."`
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
