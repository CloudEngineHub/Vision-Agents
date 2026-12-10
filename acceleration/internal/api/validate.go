package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/serverside"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
)

// How the router validates what a request sends, in the order a request meets it:
//
//   - The request's struct says what it takes: a required field is a value, an optional
//     one a pointer, and tags (minimum, enum, pattern, maxItems, ...) bound it. Huma
//     validates all of it before a handler runs and answers a 400 validation_failed.
//   - A rule on one value that Huma has no tag for, such as notblank, is a validate tag
//     (package valuerule). It is written into the body's schema, so Huma checks it with the
//     other tags.
//   - A field only a backend may send carries a serverside tag (package serverside).
//     validateServerSideFields refuses a request an end user's device sent it in, with
//     a 403 server_side_only, before input rules run.
//   - A rule a tag cannot say, such as two fields that exclude each other or a value that
//     has to parse, is Validate(context.Context) error (inputValidator), returning field.Errors
//     (answered as 400 validation_failed) or an apierr.APIError when the refusal needs its own
//     status or code. Put it on the body type: validateInput runs it and writes "body" before
//     the field names. Put it on the input only for a rule that needs a path or query parameter
//     too: validateInput runs that one only when the body had no errors, and its field names are
//     written in full.
//
// Legacy operations still in package api may implement huma.ResolverWithPath directly;
// new controllers implement Validate with no Huma dependency.
//
// A handler is left with what only stored state can decide.

type inputValidator interface {
	Validate(ctx context.Context) error
}

// validators run in order before the handler of every operation registered on humabind.API.
var validators = []humabind.ValidateFunc{
	validateServerSideFields,
	validateInput,
}

// validateServerSideFields refuses a request when a caller that is not server-side sent a field
// marked serverside.
func validateServerSideFields(ctx context.Context, input any) error {
	if failure, refused := serverside.Refuse(ctx, input); refused {
		return failure
	}
	return nil
}

// validateInput runs the Validate method of a request's body and then, when the body had no
// errors, the one of the request itself, and turns field.Errors into a 400 validation_failed
// envelope. Any other error (such as an apierr.APIError with its own status or code) is
// returned as is.
func validateInput(ctx context.Context, input any) error {
	if body := bodyValidator(input); body != nil {
		if err := validateBody(ctx, body); err != nil {
			return err
		}
	}
	validator, ok := input.(inputValidator)
	if !ok {
		return nil
	}
	return validationError(validator.Validate(ctx))
}

// validateBody runs the Validate method of a request body. It is the one place that writes
// "body" before the field names, for a request and for the first frame of the session socket.
func validateBody(ctx context.Context, body inputValidator) error {
	return validationError(field.Prefix("body", body.Validate(ctx)))
}

// bodyValidator returns the Body field of a request as a validator. It returns nil when the
// Body type has no Validate method, or when Body is a pointer that was not sent. It finds Body
// the way Huma does, so a Body promoted from an embedded struct counts too.
func bodyValidator(input any) inputValidator {
	value := reflect.ValueOf(input)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil
	}
	value = value.Elem()
	found, ok := value.Type().FieldByName("Body")
	if !ok {
		return nil
	}
	body, err := value.FieldByIndexErr(found.Index)
	if err != nil {
		return nil // an embedded pointer that is nil
	}
	if body.Kind() == reflect.Pointer {
		if body.IsNil() {
			return nil
		}
	} else {
		body = body.Addr()
	}
	validator, _ := body.Interface().(inputValidator)
	return validator
}

// validationError turns an error returned by Validate or Check into an APIError when it is
// field.Errors, leaving an APIError (or nil) unchanged.
func validationError(err error) error {
	if err == nil {
		return nil
	}
	if errs, ok := errors.AsType[field.Errors](err); ok {
		return apierr.ValidationFailed(errs.Error()).WithExceptionFields(fieldErrorsOf(errs))
	}
	return err
}

// validationRefusal is the failure a request is refused with for the errors Huma's schema
// validator returned: an APIError is answered as it is, and huma.ErrorDetails are a 400
// validation_failed naming each.
func validationRefusal(problems []error) APIError {
	for _, problem := range problems {
		if failure, ok := errors.AsType[APIError](problem); ok {
			return failure
		}
	}
	failure, _ := huma.NewError(http.StatusUnprocessableEntity, "validation failed", problems...).(APIError)
	return failure
}

// bodyFieldRefusal is the 400 validation_failed for one field of the request body. A handler uses
// it when the rule needs stored state, which a Validate method cannot read. With a nil value, the
// message names the field and no value.
func bodyFieldRefusal(field, message string, value any) APIError {
	var prefix huma.PathBuffer
	prefix.Push("body")
	return validationRefusal([]error{invalid(&prefix, field, message, value)})
}

// invalid is a Huma-shaped field refusal for legacy Resolve methods still in package api.
func invalid(prefix *huma.PathBuffer, name, message string, value any) *huma.ErrorDetail {
	location := prefix.String()
	if name != "" {
		location = prefix.With(name)
	}
	return &huma.ErrorDetail{Message: message, Location: location, Value: value}
}

// problems collects the non-nil Huma field refusals among details.
func problems(details ...*huma.ErrorDetail) []error {
	var found []error
	for _, detail := range details {
		if detail != nil {
			found = append(found, detail)
		}
	}
	return found
}

// blankProblem refuses a required text that is empty or only spaces, for legacy Resolve methods.
func blankProblem(prefix *huma.PathBuffer, name, text, message string) *huma.ErrorDetail {
	if strings.TrimSpace(text) != "" {
		return nil
	}
	return invalid(prefix, name, message, nil)
}

// topLevelModelProblem refuses a model named beside the options rather than in them. The
// request types of the routed modalities declare model only to read it here: a client that
// sent one would otherwise be answered by a provider it did not choose.
func topLevelModelProblem(prefix *huma.PathBuffer, model any) *huma.ErrorDetail {
	if model == nil {
		return nil
	}
	return invalid(prefix, "model", "a request takes no top-level model: name it in options.target", nil)
}

// tagsProblem refuses cost labels a request's tags may not hold.
func tagsProblem(prefix *huma.PathBuffer, sent *map[string]string) *huma.ErrorDetail {
	if err := tagsSent(sent).Validate(); err != nil {
		return invalid(prefix, "tags", err.Error(), nil)
	}
	return nil
}

// errorDetailFrom is a refusal a domain package's validation made of the request as a whole, or of
// the field when it names one, and nil when err is nil.
func errorDetailFrom(prefix *huma.PathBuffer, name string, err error) *huma.ErrorDetail {
	if err == nil {
		return nil
	}
	return invalid(prefix, name, err.Error(), nil)
}
