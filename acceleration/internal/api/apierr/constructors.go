package apierr

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

var bodyFieldArrayIndex = regexp.MustCompile(`\[(\d+)\]`)

// New is a failure of errorType with the code of its type. A failure a client
// tells apart by more than its type is an APIError value of its own, with a code of its own.
func New(errorType ErrorType, message string) APIError {
	failure := APIError{Type: errorType, Message: message}
	for _, known := range errorTypes {
		if known.errorType == errorType {
			failure.Code = known.code
		}
	}
	return failure
}

func InvalidRequest(message string) APIError {
	return New(ErrorTypeInvalidRequest, message)
}

func Unauthenticated(message string) APIError {
	return New(ErrorTypeAuthentication, message)
}

func Forbidden(message string) APIError {
	return New(ErrorTypePermission, message)
}

// PermissionDenied refuses a device that lacks the permissions the message names.
func PermissionDenied(message string) APIError {
	return APIError{Type: ErrorTypePermission, Code: errcode.PermissionDenied, Message: message}
}

// PaymentRequired is work refused for money: the code says whose money and why.
func PaymentRequired(code, message string) APIError {
	return APIError{Type: ErrorTypePaymentRequired, Code: code, Message: message}
}

func NotFound(message string) APIError {
	return New(ErrorTypeNotFound, message)
}

// UnknownOr returns unknown if err wraps missing, the error of the store when it has no such row.
// It returns all other errors without change, so that the router logs them and sends a 500.
func UnknownOr(err, missing error, unknown APIError) error {
	if errors.Is(err, missing) {
		return unknown
	}
	return err
}

func Conflict(message string) APIError {
	return New(ErrorTypeConflict, message)
}

func Gone(message string) APIError {
	return New(ErrorTypeGone, message)
}

func PayloadTooLarge(message string) APIError {
	return New(ErrorTypePayloadTooLarge, message)
}

func RateLimited(message string) APIError {
	return New(ErrorTypeRateLimited, message)
}

func Unavailable(message string) APIError {
	return New(ErrorTypeUnavailable, message)
}

// NotConfigured is a feature this deployment does not offer: the caller asked for it, so
// it is the request that cannot be served, whatever it says. feature is the name of the missing
// feature in snake_case (billing, sip_trunks). A caller uses it to select its behavior.
func NotConfigured(feature, message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: errcode.NotConfigured, Feature: feature, Message: message}
}

// ToolNotConfigured is a function a session under an agent config was asked to offer that
// none of the config's tool groups names.
func ToolNotConfigured(err error) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: errcode.ToolNotConfigured,
		Message: err.Error() + ": add them to a tool group under tools in the agent config"}
}

// InvalidTimezone is a zone a request named that nobody knows.
func InvalidTimezone(message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: errcode.InvalidTimezone, Message: message}
}

// ValidationFailed is a request whose fields broke a rule checked before the handler runs.
func ValidationFailed(message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: errcode.ValidationFailed, Message: message}
}

// BodyFieldRefused is the 400 validation_failed for one field of the request body, when only a
// stored value can say the field is wrong. path is the field's key in exception_fields.
func BodyFieldRefused(refused *field.Error, path string) APIError {
	return ValidationFailed(field.List(refused).Prefix("body").Error()).
		WithExceptionFields(map[string]string{path: refused.Message})
}

// InvalidBodyField is the 400 validation_failed for one field of the request body, formatting
// bracketed array indices in name (for example "tools[0].parameters") as dotted indices in
// exception_fields ("tools.0.parameters").
func InvalidBodyField(name, message string) APIError {
	path := bodyFieldArrayIndex.ReplaceAllString(name, ".$1")
	return BodyFieldRefused(field.Invalid(name, message, nil), path)
}

// Internal is the answer to a failure that is not the caller's.
func Internal() APIError {
	return New(ErrorTypeInternal, SomethingWentWrong)
}

// StatusError is the failure Huma reports with a status of its own: a body it could not
// read, one that does not validate, a media type it does not serve.
func StatusError(status int, message string) APIError {
	if status >= http.StatusInternalServerError {
		return Internal()
	}
	for _, known := range errorTypes {
		if known.status == status {
			return New(known.errorType, message)
		}
	}
	return InvalidRequest(message)
}
