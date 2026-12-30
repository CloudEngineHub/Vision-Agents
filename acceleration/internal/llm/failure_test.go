package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// onCustomer is a request the provider failed with status and code on the customer's own key.
func onCustomer(status int, code, said string) error {
	return stack.Wrap(&CallFailure{Err: errors.New(said), Status: status, Code: code, CustomerAccount: true})
}

// onDeployment is the same request on the deployment's own key.
func onDeployment(status int, code, said string) error {
	return stack.Wrap(&CallFailure{Err: errors.New(said), Status: status, Code: code})
}

func TestAnInactiveBillingAccountIsOutOfQuota(t *testing.T) {
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(http.StatusTooManyRequests, "billing_not_active", "Your account is not active")))
}

func TestAnAccountOutOfQuotaIsNamedOnTheCustomersOwnKey(t *testing.T) {
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(http.StatusTooManyRequests, "insufficient_quota", "You exceeded your current quota")),
		"OpenAI's code, not a rate limit")
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(http.StatusBadRequest, CreditTooLow, "Your credit balance is too low")))
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(http.StatusPaymentRequired, "", "payment required")))
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(http.StatusPaymentRequired, "", `{"status":"RESOURCE_EXHAUSTED"}`)))
}

func TestARefusedKeyIsNamedOnTheCustomersOwnKey(t *testing.T) {
	require.Equal(t, ReasonKeyRefused, FailureReason(onCustomer(http.StatusUnauthorized, "", "invalid key")))
	require.Equal(t, ReasonKeyRefused, FailureReason(onCustomer(http.StatusForbidden, "authentication_error", "invalid x-api-key")))
}

// The deployment's own account and key are none of the caller's business, and not theirs to fix.
func TestTheDeploymentsQuotaAndKeyAreNeverNamed(t *testing.T) {
	require.Empty(t, FailureReason(onDeployment(http.StatusTooManyRequests, "insufficient_quota", "You exceeded your current quota")))
	require.Empty(t, FailureReason(onDeployment(http.StatusPaymentRequired, "", "payment required")))
	require.Empty(t, FailureReason(onDeployment(http.StatusUnauthorized, "", "invalid key")))
	require.Empty(t, FailureReason(&ProviderFailure{Err: errors.New("openai: insufficient_quota"), Code: "insufficient_quota"}),
		"a failure in the stream says nothing of whose key it was")
}

// A 403 is not always the key: a region or a model the account may not use answers it too.
func TestAForbiddenWithNoKeyCodeIsNoKeyFailure(t *testing.T) {
	require.Empty(t, FailureReason(onCustomer(http.StatusForbidden, "permission_error", "model not available in your region")))
}

// Gemini's per-minute limit says "You exceeded your current quota" too, with no quota code.
func TestAGeminiPerMinuteLimitIsARateLimit(t *testing.T) {
	said := `gemini: http 429: {"error":{"code":429,"message":"You exceeded your current quota, please check your plan and billing details.","status":"RESOURCE_EXHAUSTED"}}`
	require.Equal(t, ReasonRateLimited, FailureReason(onCustomer(http.StatusTooManyRequests, "", said)))
	require.Equal(t, ReasonRateLimited, FailureReason(&ProviderFailure{Err: errors.New(said), Transient: true, Status: http.StatusTooManyRequests}))
}

func TestARateLimitIsARateLimitOnAnyKey(t *testing.T) {
	require.Equal(t, ReasonRateLimited, FailureReason(onDeployment(http.StatusTooManyRequests, "rate_limit_exceeded", "slow down")))
	require.Equal(t, ReasonRateLimited, FailureReason(&ProviderFailure{Err: errors.New("openai: rate_limit_exceeded"), Code: "rate_limit_exceeded", Transient: true}))
}

// Anthropic sends an error event on a stream that opened with a 200, and its client names the
// error with that status: the error's type says why.
func TestAFailureOnAStreamThatOpenedIsNamedByItsCode(t *testing.T) {
	require.Equal(t, ReasonRateLimited, FailureReason(&ProviderFailure{Err: errors.New("busy"), Status: http.StatusOK, Code: "rate_limit_error", Transient: true}))
	require.Equal(t, ReasonUnavailable, FailureReason(&ProviderFailure{Err: errors.New("busy"), Status: http.StatusOK, Code: "overloaded_error", Transient: true}))
}

// A vendor's own numeric error code in a stream is not an HTTP status.
func TestAVendorsNumericCodeIsNoServerError(t *testing.T) {
	require.Empty(t, FailureReason(&ProviderFailure{Err: errors.New("code 5001: bad tool"), Status: 5001}))
}

func TestAnOverloadedProviderIsUnavailable(t *testing.T) {
	require.Equal(t, ReasonUnavailable, FailureReason(onDeployment(529, "overloaded_error", "Overloaded")))
	require.Equal(t, ReasonUnavailable, FailureReason(onDeployment(http.StatusServiceUnavailable, "", "busy")))
	require.Equal(t, ReasonUnavailable, FailureReason(&ProviderFailure{Err: errors.New("server_error"), Transient: true}))
}

func TestAProviderThatDidNotAnswerInTimeTimedOut(t *testing.T) {
	require.Equal(t, ReasonTimeout, FailureReason(fmt.Errorf("provider request timed out: %w", context.DeadlineExceeded)))
	require.Equal(t, ReasonTimeout, FailureReason(onDeployment(http.StatusGatewayTimeout, "", "gateway timeout")))
}

// What the request sent can come back in a refusal's text, so the text never names a kind: only
// the status and code the provider answered with do.
func TestTheWordsOfABadRequestNameNoKind(t *testing.T) {
	for _, said := range []string{
		"Invalid schema for function 'get_rate_limit'",
		"Invalid schema for function 'set_spend_limit': insufficient_quota is not a type",
		`{"error":{"message":"Unknown parameter: 'invalid_api_key'","code":"unknown_parameter"}}`,
	} {
		require.Empty(t, FailureReason(onCustomer(http.StatusBadRequest, "invalid_request_error", said)), said)
		require.Empty(t, FailureReason(&ProviderFailure{Err: errors.New(said)}), said)
	}
	require.Empty(t, FailureReason(onCustomer(http.StatusBadRequest, "invalid_api_key", "echoed")), "a key code on a 400")
	require.Empty(t, FailureReason(onCustomer(http.StatusNotFound, "", "no such model")))
	require.Empty(t, FailureReason(onCustomer(http.StatusUnprocessableEntity, "", "unprocessable")))
}

func TestAFailureNothingNamesHasNoReason(t *testing.T) {
	require.Empty(t, FailureReason(errors.New("the provider is down")))
	require.Empty(t, FailureReason(context.Canceled))
	require.Empty(t, FailureReason(nil))
}

// One model's spent account does not speak for another's outage: models that failed in
// different ways are unavailable if any of them may pass.
func TestModelsThatFailedDifferentlyAreUnavailable(t *testing.T) {
	joined := errors.Join(onCustomer(http.StatusPaymentRequired, "", "payment required"), onDeployment(http.StatusServiceUnavailable, "", "busy"))
	require.Equal(t, ReasonUnavailable, FailureReason(fmt.Errorf("every candidate failed: %w", joined)))

	refused := errors.Join(onCustomer(http.StatusPaymentRequired, "", "payment required"), onCustomer(http.StatusBadRequest, "", "bad"))
	require.Empty(t, FailureReason(refused))

	spent := errors.Join(onCustomer(http.StatusPaymentRequired, "", "a"), onCustomer(http.StatusTooManyRequests, "insufficient_quota", "b"))
	require.Equal(t, ReasonQuota, FailureReason(spent))
}

// A priority list whose first model was never answered and whose second was refused with a
// status was refused.
func TestARefusalLaterInAPriorityListIsARefusal(t *testing.T) {
	unanswered := &CallFailure{Err: errors.New("dial tcp: connection refused")}
	require.False(t, Refused(unanswered))
	require.True(t, Refused(errors.Join(unanswered, onDeployment(http.StatusServiceUnavailable, "", "busy"))))
}

func TestOnCustomerAccountNeedsEveryRequestOnTheirAccount(t *testing.T) {
	said, own := OnCustomerAccount(onCustomer(http.StatusPaymentRequired, "", "a"))
	require.True(t, own)
	require.Equal(t, "a", said)
	for name, err := range map[string]error{
		"deployment":    onDeployment(http.StatusPaymentRequired, "", "a"),
		"and its twin":  errors.Join(onCustomer(402, "", "a"), onDeployment(503, "", "b")),
		"in the stream": &ProviderFailure{Err: errors.New("in the stream")},
		"nothing":       nil,
	} {
		_, own := OnCustomerAccount(err)
		require.False(t, own, name)
	}
}

// A fallback the router could not start, or one that failed in its stream, is no request on the
// customer's account: the router's words about its own settings are not the customer's to read.
func TestAFailureBesideTheCustomersIsNotTheirs(t *testing.T) {
	notStarted := errors.New("routing: every candidate names its key in OPENAI_API_KEY, which is not set")
	for name, err := range map[string]error{
		"plain error":      errors.Join(onCustomer(http.StatusUnauthorized, "invalid_api_key", "401"), notStarted),
		"provider failure": errors.Join(onCustomer(http.StatusUnauthorized, "invalid_api_key", "401"), &ProviderFailure{Err: errors.New("server_error")}),
	} {
		said, own := OnCustomerAccount(err)
		require.False(t, own, name)
		require.Empty(t, said, name)
	}
}

// A fallback with no other model to ask adds nothing beside the customer's request.
func TestAFallbackWithNoOtherModelLeavesTheCustomersWords(t *testing.T) {
	said, own := OnCustomerAccount(errors.Join(fmt.Errorf("for the model %q, %w", "custom/own", onCustomer(429, "insufficient_quota", "quota")),
		stack.Wrap(ErrNoOtherModel)))
	require.True(t, own)
	require.Equal(t, "quota", said)
}

// The words are the failed requests' own, not what the router wrapped them in.
func TestTheCustomersWordsLeaveOutWhatWrapsThem(t *testing.T) {
	said, own := OnCustomerAccount(fmt.Errorf("routing: OPENAI_API_KEY: %w",
		errors.Join(onCustomer(429, "insufficient_quota", "quota"), onCustomer(401, "", "key"))))
	require.True(t, own)
	require.Equal(t, "quota; key", said)
}

func TestEveryReasonHasWordsAndNoneSaysNothing(t *testing.T) {
	for _, reason := range []string{ReasonQuota, ReasonKeyRefused, ReasonRateLimited, ReasonUnavailable, ReasonTimeout} {
		require.NotEmpty(t, FailureReasonText(reason), reason)
	}
	require.Empty(t, FailureReasonText(""))
}

func TestCreditBalanceExhaustedIsQuotaOnCustomersAccountAndHiddenOnDeployments(t *testing.T) {
	require.Equal(t, ReasonQuota, FailureReason(onCustomer(0, "credit_balance_exhausted", "Your credit balance is too low")))
	require.Empty(t, FailureReason(onDeployment(0, "credit_balance_exhausted", "Your credit balance is too low")))
	require.Empty(t, FailureReason(&ProviderFailure{Err: errors.New("openai: credit_balance_exhausted"), Code: "credit_balance_exhausted"}))
}

func TestFailoverableAcceptsCreditQuotaAuthAndTransientFailures(t *testing.T) {
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("openai: credit_balance_exhausted"), Code: "credit_balance_exhausted"}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("openai: insufficient_quota"), Code: "insufficient_quota"}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("openai: billing_not_active"), Code: "billing_not_active"}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("anthropic: billing_error"), Code: "billing_error"}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("anthropic: credit too low"), Status: http.StatusBadRequest, Code: CreditTooLow}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("payment required"), Status: http.StatusPaymentRequired}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("invalid key"), Status: http.StatusUnauthorized}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("invalid key"), Code: "invalid_api_key"}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("rate limited"), Code: "rate_limit_exceeded", Transient: true}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("overloaded"), Code: "overloaded_error", Transient: true}))
	require.True(t, Failoverable(&ProviderFailure{Err: errors.New("server error"), Status: http.StatusServiceUnavailable}))
	require.True(t, Failoverable(io.ErrUnexpectedEOF))
	require.True(t, Failoverable(context.DeadlineExceeded))
}

func TestFailoverableRejectsBadRequestsCancellationsAndUnclassifiedErrors(t *testing.T) {
	require.False(t, Failoverable(&ProviderFailure{Err: errors.New("bad request"), Status: http.StatusBadRequest, Code: "invalid_request_error"}))
	require.False(t, Failoverable(&ProviderFailure{Err: errors.New("invalid prompt"), Code: "invalid_prompt"}))
	require.False(t, Failoverable(&ProviderFailure{Err: errors.New("unprocessable"), Status: http.StatusUnprocessableEntity}))
	require.False(t, Failoverable(&ProviderFailure{Err: errors.New("echoed key error"), Status: http.StatusBadRequest, Code: "invalid_api_key"}))
	require.False(t, Failoverable(context.Canceled))
	require.False(t, Failoverable(nil))
	require.False(t, Failoverable(errors.New("unclassified error")))
}
