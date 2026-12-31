package apierr

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

// A constructor that takes another type's code or status would send a client down the wrong branch.
func (s *APIErrSuite) TestEveryConstructorAnswersItsOwnStatusTypeAndCode() {
	for _, want := range []struct {
		failure   APIError
		status    int
		errorType string
		code      string
	}{
		{InvalidRequest("x"), 400, "invalid_request", "invalid_request"},
		{Unauthenticated("x"), 401, "authentication", "unauthenticated"},
		{PaymentRequired("top_up", "x"), 402, "payment_required", "top_up"},
		{Forbidden("x"), 403, "permission", "forbidden"},
		{NotFound("x"), 404, "not_found", "not_found"},
		{Conflict("x"), 409, "conflict", "conflict"},
		{Gone("x"), 410, "gone", "gone"},
		{PayloadTooLarge("x"), 413, "payload_too_large", "payload_too_large"},
		{RateLimited("x"), 429, "rate_limited", "rate_limited"},
		{Unavailable("x"), 503, "unavailable", "unavailable"},
		{NotConfigured("billing", "x"), 400, "invalid_request", "not_configured"},
		{InvalidTimezone("x"), 400, "invalid_request", "invalid_timezone"},
		{New(ErrorTypeNotAcceptable, "x"), 406, "not_acceptable", "not_acceptable"},
	} {
		s.Equal(want.status, want.failure.Status(), want.code)
		s.Equal(want.errorType, string(want.failure.Type), want.code)
		s.Equal(want.code, want.failure.Code)
		s.Equal("x", want.failure.Message, want.code)
	}
}

func (s *APIErrSuite) TestANotConfiguredSetsItsFeature() {
	failure := NotConfigured("billing", "x")

	s.Equal("billing", failure.Feature)
	s.Equal("not_configured", failure.Code)
	s.Equal(ErrorTypeInvalidRequest, failure.Type)
}

// ToolNotConfigured tells the caller where to add the tool.
func (s *APIErrSuite) TestAToolThatIsNotConfiguredIsToldWhereToAddIt() {
	failure := ToolNotConfigured(errors.New(`no tool group of the agent config has the tools "book"`))

	s.Equal(APIError{Type: "invalid_request", Code: "tool_not_configured",
		Message: `no tool group of the agent config has the tools "book": add them to a tool group under tools in the agent config`}, failure)
}

// A database failure answered as a missing resource would tell the caller that its resource is gone.
func (s *APIErrSuite) TestOnlyTheMissingRowIsAnsweredAsUnknown() {
	missing := errors.New("store: no such row")
	other := errors.New("dial tcp 10.0.0.7")

	s.Equal(ErrUnknownConfig, UnknownOr(fmt.Errorf("read: %w", missing), missing, ErrUnknownConfig))
	s.Equal(other, UnknownOr(other, missing, ErrUnknownConfig))
	s.NoError(UnknownOr(nil, missing, ErrUnknownConfig))
}

// A 5xx answered with its own message would tell the caller what failed inside the router.
func (s *APIErrSuite) TestAnInternalFailureSaysNothingOfWhatFailed() {
	want := APIError{Type: "internal", Code: "internal_error", Message: "something went wrong"}

	s.Equal(want, Internal())
	s.Equal(want, StatusError(http.StatusInternalServerError, "dial tcp 10.0.0.7"))
	s.Equal(want, StatusError(http.StatusBadGateway, "dial tcp 10.0.0.7"))
}

// A client branches on these strings, so a changed one is an API change.
func (s *APIErrSuite) TestEveryCodeIsSentAsTheStringClientsBranchOn() {
	for want, code := range map[string]string{
		"missing_customer":        errcode.MissingCustomer,
		"not_configured":          errcode.NotConfigured,
		"invalid_timezone":        errcode.InvalidTimezone,
		"call_unanswered":         errcode.CallUnanswered,
		"tool_not_configured":     errcode.ToolNotConfigured,
		"account_suspended":       errcode.AccountSuspended,
		"insufficient_credits":    errcode.InsufficientCredits,
		"top_up_required":         errcode.TopUpRequired,
		"system_limit_reached":    errcode.SystemLimitReached,
		"spend_limit_reached":     errcode.SpendLimitReached,
		"user_limit_reached":      errcode.UserLimitReached,
		"spend_check_unavailable": errcode.SpendCheckUnavailable,
		"call_not_confirmed":      errcode.CallNotConfirmed,
		"call_refused":            errcode.CallRefused,
	} {
		s.Equal(want, code)
	}
}

// It catches a refusal that names the field without body, or lists it under another key.
func (s *APIErrSuite) TestABodyFieldRefusalNamesTheFieldAndListsItUnderThePath() {
	failure := BodyFieldRefused(field.Invalid("scopes[2]", "must be a scope that the connector lists", nil), "scopes.2")

	s.Equal(400, failure.Status())
	s.Equal(errcode.ValidationFailed, failure.Code)
	s.Equal("validation failed: must be a scope that the connector lists (body.scopes[2])", failure.Message)
	s.Equal(map[string]string{"scopes.2": "must be a scope that the connector lists"}, failure.ExceptionFields())
}

func (s *APIErrSuite) TestInvalidBodyFieldNormalizesArrayIndicesForExceptionFields() {
	indexed := InvalidBodyField("tools[0].parameters", "must be 16384 bytes or less as JSON")
	s.Equal(400, indexed.Status())
	s.Equal(errcode.ValidationFailed, indexed.Code)
	s.Equal("validation failed: must be 16384 bytes or less as JSON (body.tools[0].parameters)", indexed.Message)
	s.Equal(map[string]string{"tools.0.parameters": "must be 16384 bytes or less as JSON"}, indexed.ExceptionFields())

	top := InvalidBodyField("tools", "must have 64 items or fewer")
	s.Equal(400, top.Status())
	s.Equal(errcode.ValidationFailed, top.Code)
	s.Equal("validation failed: must have 64 items or fewer (body.tools)", top.Message)
	s.Equal(map[string]string{"tools": "must have 64 items or fewer"}, top.ExceptionFields())
}
