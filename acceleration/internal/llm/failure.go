package llm

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// The reasons a model provider failed a request, as FailureReason names them. Each is a
// category with fixed words (FailureReasonText), never the provider's own text, which can name
// a host or quote what the request sent.
const (
	// ReasonQuota is the customer's own account at the provider out of quota or credit: a 402,
	// or an error code that says so at any status (OpenAI's insufficient_quota,
	// billing_not_active, or credit_balance_exhausted, Anthropic's billing_error or its credit
	// balance too low).
	ReasonQuota = "provider_quota"
	// ReasonKeyRefused is the customer's own key refused: a 401, or a 403 whose error code says
	// the key is not valid.
	ReasonKeyRefused = "provider_key_refused"
	// ReasonRateLimited is a 429 that is not about quota.
	ReasonRateLimited = "provider_rate_limited"
	// ReasonUnavailable is the provider failing or overloaded on its own side.
	ReasonUnavailable = "provider_unavailable"
	// ReasonTimeout is a provider that did not answer in time.
	ReasonTimeout = "provider_timeout"
)

// CallFailure is a request to a provider that failed before its stream began, as the router that
// made it saw it: the HTTP status and error code the provider answered with, when it answered,
// and whether the request ran on the customer's own account at the provider (their own key or
// their own model) rather than the deployment's.
type CallFailure struct {
	Err             error
	Status          int
	Code            string
	CustomerAccount bool
}

func (f *CallFailure) Error() string { return f.Err.Error() }

func (f *CallFailure) Unwrap() error { return f.Err }

// CreditTooLow is the code CallFailure names Anthropic's refusal of an account whose credit
// balance is too low, which Anthropic answers as a 400 invalid_request_error that only its
// message tells from a bad request.
const CreditTooLow = "credit_balance_too_low"

// quotaCodes are the error codes that say an account is out of quota or credit. A message is
// never read for it: Gemini's per-minute 429 says "You exceeded your current quota" too.
var quotaCodes = []string{"insufficient_quota", "billing_not_active", "billing_error", "credit_balance_exhausted", CreditTooLow}

// keyCodes are the error codes that say a key is not valid.
var keyCodes = []string{"invalid_api_key", "authentication_error"}

// unavailableCodes are the error codes that say the provider failed or was overloaded.
var unavailableCodes = []string{"server_error", "api_error", "overloaded_error", "server_is_overloaded"}

// rateCodes are the error codes that say a request was rate limited.
var rateCodes = []string{"rate_limit_exceeded", "rate_limit_error"}

// FailureReason is the category of a model provider's failure in err, or "" when nothing names
// one. It reads only the status and error code the provider answered with (CallFailure,
// ProviderFailure), never the text, which can quote what the request sent. An account out of
// quota or a key refused is named only on the customer's own account: on the deployment's it is
// none of the caller's business, and not theirs to fix. When the failures of several models
// disagree, the request is said to be unavailable if any of them may pass, and otherwise nothing.
func FailureReason(err error) string {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	var found []string
	collectReasons(err, &found, false)
	if len(found) == 0 {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return ReasonTimeout
		case Transient(err):
			return ReasonUnavailable
		}
		return ""
	}
	agreed := found[0]
	for _, reason := range found[1:] {
		if reason != agreed {
			agreed = ""
		}
	}
	if agreed != "" || len(found) == 1 {
		return agreed
	}
	for _, reason := range found {
		if reason == ReasonUnavailable || reason == ReasonTimeout || reason == ReasonRateLimited {
			return ReasonUnavailable
		}
	}
	return ""
}

// Failoverable reports whether err is a failure on the provider's or account's side — out of
// credit or quota, a refused key, rate limiting, a timeout, or an unavailable provider — rather
// than a bad request that another model would refuse for the same reason. Caller cancellation
// and unclassified errors return false.
func Failoverable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if Transient(err) {
		return true
	}
	var found []string
	collectReasons(err, &found, true)
	return slices.ContainsFunc(found, func(reason string) bool { return reason != "" })
}

// collectReasons adds the reason of every failed request in err's tree to found: one per
// CallFailure, and one per ProviderFailure outside a CallFailure. When includeAccount is true,
// quota and refused-key errors are classified regardless of whether the request ran on the
// customer's own account or the deployment's, because routing failover handles both.
func collectReasons(err error, found *[]string, includeAccount bool) {
	switch typed := err.(type) {
	case *CallFailure:
		transient := Transient(typed.Err)
		status, code := typed.Status, typed.Code
		if named, ok := errors.AsType[*ProviderFailure](typed.Err); ok {
			status, code = cmp.Or(status, named.Status), cmp.Or(code, named.Code)
		}
		*found = append(*found, reasonOf(status, code, transient, typed.Err, includeAccount || typed.CustomerAccount))
		return
	case *ProviderFailure:
		*found = append(*found, reasonOf(typed.Status, typed.Code, typed.Transient, typed.Err, includeAccount))
		return
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		if inner := wrapped.Unwrap(); inner != nil {
			collectReasons(inner, found, includeAccount)
		}
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if inner != nil {
				collectReasons(inner, found, includeAccount)
			}
		}
	}
}

// reasonOf is the reason of one failed request, from the status and code its provider
// answered with. Quota and key reasons are the customer's only (FailureReason).
func reasonOf(status int, code string, transient bool, err error, customer bool) string {
	code = strings.ToLower(code)
	// Only an error status says why: a 200 is the stream an error event arrived on, and a
	// vendor's own numeric error code (openaicompat) need not be an HTTP status at all.
	if status < http.StatusBadRequest || status > 599 {
		status = 0
	}
	reason := ""
	switch {
	case status == http.StatusPaymentRequired || slices.Contains(quotaCodes, code):
		reason = ReasonQuota
	case status == http.StatusUnauthorized ||
		slices.Contains(keyCodes, code) && (status == 0 || status == http.StatusForbidden):
		reason = ReasonKeyRefused
	case status == http.StatusTooManyRequests || status == 0 && slices.Contains(rateCodes, code):
		reason = ReasonRateLimited
	case status == http.StatusGatewayTimeout || errors.Is(err, context.DeadlineExceeded):
		reason = ReasonTimeout
	case status >= http.StatusInternalServerError || status == 0 && (transient || slices.Contains(unavailableCodes, code)):
		reason = ReasonUnavailable
	}
	if !customer && (reason == ReasonQuota || reason == ReasonKeyRefused) {
		return ""
	}
	return reason
}

// OnCustomerAccount reports whether err is only model requests that failed on the customer's
// own account at the provider: every error at the end of its tree is a request that failed
// before its stream began (CallFailure) on their own key or their own model. Text is the
// failures' own words, without what wraps them, such as the router naming a setting of its own.
func OnCustomerAccount(err error) (text string, ok bool) {
	var said []string
	if err == nil || !customerLeaves(err, &said) || len(said) == 0 {
		return "", false
	}
	return strings.Join(said, "; "), true
}

// ErrNoOtherModel is a fallback that found no other model to ask. It is no request a provider
// failed, and says nothing of the router's settings.
var ErrNoOtherModel = errors.New("no other model is available")

// customerLeaves adds the text of every CallFailure in err's tree to said, and reports whether
// each error at the end of the tree is one on the customer's account. Any other error there,
// such as a fallback the router could not start or a failure inside a stream, is not. A
// fallback that had no other model to ask (ErrNoOtherModel) is passed over.
func customerLeaves(err error, said *[]string) bool {
	if err == ErrNoOtherModel { //nolint:errorlint // only the sentinel itself, not what wraps it
		return true
	}
	if call, ok := err.(*CallFailure); ok {
		*said = append(*said, call.Error())
		return call.CustomerAccount
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		if inner := wrapped.Unwrap(); inner != nil {
			return customerLeaves(inner, said)
		}
	case interface{ Unwrap() []error }:
		every := true
		for _, inner := range wrapped.Unwrap() {
			if inner != nil && !customerLeaves(inner, said) {
				every = false
			}
		}
		return every
	}
	return false
}

// Refused reports whether a provider answered any request in err with an HTTP status before its
// stream began: every CallFailure in err's tree is read, not only the first.
func Refused(err error) bool {
	var calls []*CallFailure
	gather(err, &calls)
	return slices.ContainsFunc(calls, func(call *CallFailure) bool { return call.Status != 0 })
}

// gather adds every CallFailure in err's tree to calls.
func gather(err error, calls *[]*CallFailure) {
	if call, ok := err.(*CallFailure); ok {
		*calls = append(*calls, call)
		return
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		if inner := wrapped.Unwrap(); inner != nil {
			gather(inner, calls)
		}
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if inner != nil {
				gather(inner, calls)
			}
		}
	}
}

// FailureReasonText is the fixed words a caller is told for reason, or "" for none.
func FailureReasonText(reason string) string {
	switch reason {
	case ReasonQuota:
		return "the model provider refused the request because the app's own account with it is out of quota or credit"
	case ReasonKeyRefused:
		return "the model provider refused the app's own API key"
	case ReasonRateLimited:
		return "the model provider is rate limiting requests; try again shortly"
	case ReasonUnavailable:
		return "the model provider is unavailable or overloaded; try again shortly"
	case ReasonTimeout:
		return "the model provider did not answer in time; try again"
	}
	return ""
}
