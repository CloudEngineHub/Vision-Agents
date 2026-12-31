// Package refusal turns an error returned by a session, a turn or routing into the answer the caller reads.
package refusal

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// MoneyError is the answer for a refusal about money, and false for any other error. A
// suspension is the organization's, for every request, so it is a 403; a spent limit on one
// end user stops that user alone, so it is a 429 like the daily quota's, with Retry-After; a
// router that cannot share what it holds with the others is a 503 to retry shortly; the rest
// refuse only work that costs money, and are a 402 the caller fixes by paying or waiting for a
// reset.
func MoneyError(err error) (apierr.APIError, bool) {
	for _, refusal := range moneyRefusals {
		if found := wrapRefusal(err, refusal.kind); found != nil {
			return refusal.answer(found.Error()), true
		}
	}
	return apierr.APIError{}, false
}

// moneyRefusals are the refusals about money MoneyError answers, each with its answer.
var moneyRefusals = []struct {
	kind   error
	answer func(message string) apierr.APIError
}{
	{policy.ErrSuspended, func(message string) apierr.APIError {
		return apierr.APIError{Type: apierr.ErrorTypePermission, Code: errcode.AccountSuspended, Message: message}
	}},
	{policy.ErrNoCredits, func(message string) apierr.APIError {
		return apierr.PaymentRequired(errcode.InsufficientCredits, message)
	}},
	{policy.ErrTopUpRequired, func(message string) apierr.APIError { return apierr.PaymentRequired(errcode.TopUpRequired, message) }},
	{policy.ErrSystemLimit, func(message string) apierr.APIError {
		return apierr.PaymentRequired(errcode.SystemLimitReached, message)
	}},
	{policy.ErrBudgetSpent, func(message string) apierr.APIError {
		return apierr.PaymentRequired(errcode.SpendLimitReached, message)
	}},
	{policy.ErrUserLimit, func(message string) apierr.APIError {
		return apierr.APIError{Type: apierr.ErrorTypeRateLimited, Code: errcode.UserLimitReached, Message: message}
	}},
	{policy.ErrSpendCheckUnavailable, func(message string) apierr.APIError {
		return apierr.APIError{Type: apierr.ErrorTypeUnavailable, Code: errcode.SpendCheckUnavailable, Message: message}
	}},
}

// MoneyCode reports whether code is one MoneyError answers a refusal about money with.
func MoneyCode(code string) bool {
	for _, refusal := range moneyRefusals {
		if refusal.answer("").Code == code {
			return true
		}
	}
	return false
}

// spendCheckRetry is how soon a caller refused because spend could not be shared is told to
// try again, in seconds.
const spendCheckRetry = "5"

// MoneyHeaders is what a refusal about money answers beside its body: Retry-After, in seconds
// until the window ends, for a user's spent limit, and spendCheckRetry when spend could not be
// shared; nothing for the rest.
func MoneyHeaders(err error) http.Header {
	if errors.Is(err, policy.ErrSpendCheckUnavailable) {
		return http.Header{"Retry-After": {spendCheckRetry}}
	}
	if !errors.Is(err, policy.ErrUserLimit) {
		return nil
	}
	resets, ok := policy.ResetsAt(err)
	if !ok {
		return nil
	}
	seconds := int64(math.Ceil(time.Until(resets).Seconds()))
	return http.Header{"Retry-After": {strconv.FormatInt(max(seconds, 1), 10)}}
}

// MoneyAnswer is a refusal about money as an operation returns it, with its headers.
type MoneyAnswer struct {
	apierr.APIError
	headers http.Header
}

func (m MoneyAnswer) GetHeaders() http.Header { return m.headers }

// RefusedRequest turns an error from routing into the answer the caller sees. Any other error
// goes on unchanged, so Huma logs it with its stack and tells the caller only that something
// went wrong, since such an error can name the database.
func RefusedRequest(err error) error {
	if answer, ok := MoneyError(err); ok {
		if headers := MoneyHeaders(err); headers != nil {
			return MoneyAnswer{APIError: answer, headers: headers}
		}
		return answer
	}
	if answer, unkept := unkeptAnswer(err); unkept {
		return answer
	}
	if denied, ok := errors.AsType[*permission.DeniedError](err); ok {
		return apierr.PermissionDenied(denied.Error())
	}
	if limit, ok := errors.AsType[*session.CallerToolsLimitError](err); ok {
		return apierr.InvalidBodyField(limit.Field, limit.Reason)
	}
	switch {
	case errors.Is(err, routing.ErrCustomerKeyUnavailable):
		return apierr.ErrProviderKeyUnavailable
	case errors.Is(err, store.ErrCallUnchecked):
		return apierr.ErrCallUnchecked
	case errors.Is(err, session.ErrToolNotConfigured):
		return apierr.ToolNotConfigured(err)
	case errors.Is(err, session.ErrNoMemory):
		return apierr.ErrNoMemory
	case errors.Is(err, session.ErrNotConfigured):
		return ErrSessionNotConfigured
	case errors.Is(err, conversation.ErrNotYours):
		return apierr.ErrUnknownSession
	case errors.Is(err, conversation.ErrAlreadyOpen):
		return apierr.Conflict(err.Error())
	case errors.Is(err, session.ErrConcurrencyLimited):
		return ErrConcurrencyLimited
	case errors.Is(err, agent.ErrNoVideo):
		return errNoVideo
	case session.CallerMistake(err):
		return apierr.InvalidRequest(session.CallerText(err))
	}
	return err
}

// wrapRefusal is the error in err's tree that is kind or wraps it directly, which reads as the
// policy wrote it rather than with whatever the errors around it added; nil when there is none.
func wrapRefusal(err, kind error) error {
	if err == nil || !errors.Is(err, kind) {
		return nil
	}
	if err == kind {
		return err
	}
	switch wrapper := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range wrapper.Unwrap() {
			if found := wrapRefusal(inner, kind); found != nil {
				return found
			}
		}
	case interface{ Unwrap() error }:
		inner := wrapper.Unwrap()
		if inner == kind {
			return err
		}
		return wrapRefusal(inner, kind)
	}
	return nil
}

// ErrConcurrencyLimited refuses opening or reopening a session when the agent config's
// max_concurrent active session cap has been reached.
var ErrConcurrencyLimited = apierr.APIError{
	Type:    apierr.ErrorTypeRateLimited,
	Code:    errcode.ConcurrencyLimited,
	Message: "maximum concurrent sessions reached for this agent; try again later",
}

// ErrUnkept is the answer for a session that is not incognito, on a deployment whose Stream app
// is missing or refuses its keys. The keys are the operator's, so the caller is not told which
// of the two it is, and the router logs which.
var ErrUnkept = apierr.NotConfigured("incognito", "this deployment cannot store a session: set incognito to true")

// ErrSessionNotConfigured is the answer for session.ErrNotConfigured, whose text names a
// setting of the deployment, so the router logs it and the caller does not read it.
var ErrSessionNotConfigured = apierr.NotConfigured("sessions", "this deployment cannot run this session")

// errNoVideo is the error when Stream does not let the agent join the call. Stream Video is not
// enabled for the account or for the server of the Stream app of the call. The caller gets this
// fixed message instead of the error text from Stream.
var errNoVideo = apierr.InvalidRequest("Stream Video is not enabled for the Stream app of the call").
	Because("Stream refused the join of the agent: Stream Video is not enabled for the Stream app of the call")

// unkeptAnswer is the answer for a session refused because the deployment's Stream app is
// missing or refuses its keys: a setting of the deployment rather than anything in the
// request, so not_configured, in words of our own. False for any other error.
func unkeptAnswer(err error) (apierr.APIError, bool) {
	for _, refusal := range []error{session.ErrNoStreamKeys, session.ErrStreamKeysRejected} {
		if errors.Is(err, refusal) {
			return ErrUnkept, true
		}
	}
	return apierr.APIError{}, false
}

// errConnectorSetupRefused is what a device is told when the agent config's connector bindings
// refuse its session. The full reason names the app's bindings and connectors.
var errConnectorSetupRefused = apierr.InvalidRequest("the setup of the agent does not allow this session: " +
	"create the session from your backend to see the reason")

// errConnectorAccountRefused is what a device is told when the session needs one of the end
// user's own accounts, and that account is not connected or has to be connected again. The
// full reason names the app's binding.
var errConnectorAccountRefused = apierr.InvalidRequest("the agent uses an account that is not connected or needs a new connection: " +
	"connect the account, then start the session again")

// RefusalFor hides the reason a connector binding refused a session from an end user's device,
// since it names the app's bindings and connectors. A device whose own account needs connecting
// is told to connect it. A server-side caller and every other error get err unchanged.
func RefusalFor(serverSide bool, err error) error {
	switch {
	case serverSide:
		return err
	case errors.Is(err, session.ErrConnectorAccount):
		return errConnectorAccountRefused
	case errors.Is(err, session.ErrConnectorSetup):
		return errConnectorSetupRefused
	}
	return err
}

// ErrNoAgentCallType refuses a call in a Stream app of the customer's own that has no agent
// call type, which Stream would refuse the agent's call for.
var ErrNoAgentCallType = apierr.NotConfigured("agent_call_type", `the Stream app has no "`+streamapp.AgentCallType+
	`" call type: create it with `+
	`getstream api CreateCallType --request '{"name":"`+streamapp.AgentCallType+`"}'`)
