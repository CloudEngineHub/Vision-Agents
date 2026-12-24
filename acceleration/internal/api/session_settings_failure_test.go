package api

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

func TestAModelKeyTheDeploymentCannotOpenIsNoRefusalOfTheCaller(t *testing.T) {
	sealed := fmt.Errorf("%w: custom/acme-llm: %w", llmrouter.ErrCustomModelKey,
		errors.New("auth: open secret: cipher: message authentication failed"))

	answered := settingsRefused(context.Background(), sealed, nil, nil)

	_, refused := errors.AsType[APIError](answered)
	require.False(t, refused, "a key the deployment cannot open is answered as its own failure, not a 400 quoting the sealer")
	require.ErrorIs(t, answered, llmrouter.ErrCustomModelKey)
}

func TestADatabaseThatFailedReadingAModelIsNoRefusalOfTheCaller(t *testing.T) {
	answered := settingsRefused(context.Background(), fmt.Errorf("agent: start llm: store: custom model: %w", driver.ErrBadConn), nil, nil)

	_, refused := errors.AsType[APIError](answered)
	require.False(t, refused, "a database that failed is answered as the router's own failure, not a 400 quoting it")
}

func TestASettingTheCallerGotWrongIsRefusedWithItsWords(t *testing.T) {
	answered := settingsRefused(context.Background(), errors.New(`session: "fast" is no turn detection mode`), nil, nil)

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, http.StatusBadRequest, refusal.GetStatus())
	require.Contains(t, refusal.Message, `"fast" is no turn detection mode`)
}

func TestAModelThatTheRouterCannotReachIsAFailureOfTheRouter(t *testing.T) {
	unreached := &agent.CannotAnswerError{Target: "openai/gpt-4.1",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}}

	answered := settingsRefused(t.Context(), unreached, nil, nil)

	_, refused := errors.AsType[APIError](answered)
	require.False(t, refused, "a model that the router cannot reach is a failure of the router, not a 400")
}

// A provider that refused the test request with a status, such as a key of the app's own that
// it does not know, refuses the move: it is no failure of the router.
func TestATestRequestTheProviderRefusedIsARefusalOfTheMove(t *testing.T) {
	answered := settingsRefused(t.Context(), &agent.CannotAnswerError{Target: "custom/own",
		Err: &llm.CallFailure{Err: errors.New("401 Unauthorized"), Status: http.StatusUnauthorized, Code: "invalid_api_key", CustomerAccount: true}}, nil, nil)

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, http.StatusBadRequest, refusal.GetStatus())
	require.Equal(t, `the model "custom/own" cannot answer`, refusal.Message)
}

func TestAMoneyRefusalOfTheTestRequestKeepsItsText(t *testing.T) {
	answered := settingsRefused(t.Context(),
		&agent.CannotAnswerError{Target: "openai/gpt-4.1", Err: stack.Wrap(policy.ErrNoCredits)}, nil, nil)

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, http.StatusBadRequest, refusal.GetStatus())
	require.Contains(t, refusal.Message, "no credit left")
}

func TestAQuotaRefusalOfTheTestRequestKeepsItsText(t *testing.T) {
	answered := settingsRefused(t.Context(),
		&agent.CannotAnswerError{Target: "openai/gpt-4.1", Err: stack.Wrap(fmt.Errorf("%w: 50 messages a day, for the user", quota.ErrExhausted))}, nil, nil)

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, http.StatusBadRequest, refusal.GetStatus())
	require.Contains(t, refusal.Message, "the caller used all of the daily limit")
}

func TestAProviderKeyThatKMSCannotOpenIsAnswered503WithoutSayingWhy(t *testing.T) {
	cause := errors.New("kms: projects/p/keyRings/r/cryptoKeys/k: ROUTER_AUTH_APP_KEYS_KMS_KEY timed out")
	failure := fmt.Errorf("providerkeys: openai key of app a does not open: %w: %w", routing.ErrCustomerKeyUnavailable, cause)

	answered := settingsRefused(context.Background(), failure, nil, nil)

	refusal, ok := errors.AsType[APIError](answered)
	require.True(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, refusal.GetStatus())
	require.Equal(t, ErrorTypeUnavailable, refusal.Type)
	for _, hidden := range []string{"cryptoKeys", "ROUTER_AUTH_APP_KEYS_KMS_KEY", "timed out"} {
		require.NotContains(t, refusal.Message, hidden)
	}
}

// madeUpTTS is a tts that no model and no shortcut of the suites' deployments has.
const madeUpTTS = "cartesia/sonic-3"

// refusedTTS is the refusal of a move onto a tts that the deployment does not have.
func refusedTTS(t *testing.T, target string) error {
	voice, err := ttsrouter.New(ttsrouter.Options{
		Config: routing.ModalityConfig{Providers: []routing.ProviderConfig{
			{Provider: "stub", Model: "voice", Languages: []string{"en"}, Realtime: true},
		}},
		Registry: ttsrouter.NewRegistry(), Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(voice.Close)
	return agent.CheckTTS(voice, target)
}

func TestAMoveOntoATTSThatDoesNotExistNamesTheTTSItSent(t *testing.T) {
	answered := settingsRefused(t.Context(), refusedTTS(t, madeUpTTS), new("stub/stt"), new(madeUpTTS))

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, errcode.ValidationFailed, refusal.Code)
	require.Equal(t, map[string]string{"tts": `the target "` + madeUpTTS + `" does not exist`}, refusal.ExceptionFields())
}

func TestAMoveOntoTheSessionsTTSThatDoesNotExistIsToldToSendATTSThoughItSentAnSTT(t *testing.T) {
	answered := settingsRefused(t.Context(), refusedTTS(t, madeUpTTS), new("stub/stt"), nil)

	refusal, refused := errors.AsType[APIError](answered)
	require.True(t, refused)
	require.Equal(t, errcode.ValidationFailed, refusal.Code)
	require.Equal(t, map[string]string{
		"tts": `the tts model "` + madeUpTTS + `" of the session does not exist: send tts`,
	}, refusal.ExceptionFields())
}
