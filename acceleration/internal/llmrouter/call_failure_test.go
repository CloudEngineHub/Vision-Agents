package llmrouter

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go/v3"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// sdkOpenAIRefusal is the error openai-go returns from Create for a request the API answered with
// status and body.
func sdkOpenAIRefusal(t *testing.T, status int, body string) error {
	refused := &openai.Error{}
	require.NoError(t, refused.UnmarshalJSON([]byte(body)))
	refused.StatusCode = status
	refused.Request = httptest.NewRequest(http.MethodPost, "https://api.openai.com/v1/responses", nil)
	refused.Response = &http.Response{StatusCode: status}
	return stack.Wrap(refused)
}

// sdkAnthropicRefusal is the same from anthropic-sdk-go.
func sdkAnthropicRefusal(t *testing.T, status int, body string) error {
	refused := &anthropic.Error{}
	require.NoError(t, refused.UnmarshalJSON([]byte(body)))
	refused.StatusCode = status
	refused.Request = httptest.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	refused.Response = &http.Response{StatusCode: status}
	return stack.Wrap(refused)
}

var (
	ownKey     = &Session{config: routing.ProviderConfig{Provider: "openai", BYOK: true}}
	ownModel   = &Session{config: routing.ProviderConfig{Provider: routing.CustomProvider}}
	deployment = &Session{config: routing.ProviderConfig{Provider: "openai"}}
)

const outOfQuota = `{"message":"You exceeded your current quota, please check your plan and billing details.","type":"insufficient_quota","code":"insufficient_quota"}`

const creditTooLow = `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`

func TestARequestOnTheCustomersOwnAccountIsNamedTheirs(t *testing.T) {
	err := ownKey.callFailure(sdkOpenAIRefusal(t, http.StatusTooManyRequests, outOfQuota))

	require.Equal(t, llm.ReasonQuota, llm.FailureReason(err))
	_, own := llm.OnCustomerAccount(err)
	require.True(t, own)
	require.Equal(t, llm.ReasonKeyRefused, llm.FailureReason(ownModel.callFailure(sdkOpenAIRefusal(t, http.StatusUnauthorized, `{"message":"no"}`))))
}

// The deployment's own account running out is not told to the caller.
func TestARequestOnTheDeploymentsAccountIsNotNamedTheirs(t *testing.T) {
	err := deployment.callFailure(sdkOpenAIRefusal(t, http.StatusTooManyRequests, outOfQuota))

	require.Empty(t, llm.FailureReason(err))
	_, own := llm.OnCustomerAccount(err)
	require.False(t, own)
	require.Equal(t, err.Error(), errors.Unwrap(err).Error(), "what the error says is unchanged")
}

func TestAnAnthropicCreditBalanceTooLowIsQuota(t *testing.T) {
	require.Equal(t, llm.ReasonQuota, llm.FailureReason(ownKey.callFailure(sdkAnthropicRefusal(t, http.StatusBadRequest, creditTooLow))))
	require.Empty(t, llm.FailureReason(ownKey.callFailure(sdkAnthropicRefusal(t, http.StatusBadRequest,
		`{"type":"error","error":{"type":"invalid_request_error","message":"tools.0: Your credit balance is too low is not a valid name"}}`))),
		"only a message that starts so")
}

func TestAnAnthropicOverloadIsUnavailable(t *testing.T) {
	require.Equal(t, llm.ReasonUnavailable, llm.FailureReason(deployment.callFailure(sdkAnthropicRefusal(t, 529,
		`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))))
}

// A failure the provider never answered, such as a dropped connection, has no status.
func TestAFailureWithNoAnswerHasNoStatus(t *testing.T) {
	err := ownKey.callFailure(errors.New("dial tcp: connection refused"))

	call, ok := errors.AsType[*llm.CallFailure](err)
	require.True(t, ok)
	require.Zero(t, call.Status)
	require.Empty(t, llm.FailureReason(err))
}
