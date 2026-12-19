package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/apikey"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func TestRevokeBudgetDefaultsToRevokeTimeoutWhenZero(t *testing.T) {
	require.Equal(t, 30*time.Second, (&Server{}).revokeBudget())
	require.Equal(t, 250*time.Millisecond, (&Server{revokeTimeout: 250 * time.Millisecond}).revokeBudget())
}

func TestRevokeGrantsReportsPanicToCurrentHubWhenContextHasNoHub(t *testing.T) {
	transport := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Transport:  transport,
		BeforeSend: store.RedactSentryEvent,
	})
	require.NoError(t, err)
	hub := sentry.CurrentHub()
	previous := hub.Client()
	hub.BindClient(client)
	t.Cleanup(func() { hub.BindClient(previous) })

	server := &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	conn := store.ConnectorConnection{ID: "conn-1", CustomerID: "app-1", ConnectorID: "custom"}
	held := map[string]core.CredentialState{
		conn.ID: {Credentials: core.StoredCredentials{Scheme: oauth2code.Name}},
	}
	revoked := server.revokeGrants(context.Background(), []store.ConnectorConnection{conn}, held, "test_panic")
	require.Empty(t, revoked)

	require.True(t, hub.Flush(5*time.Second))
	events := transport.Events()
	require.Len(t, events, 1)
	require.Equal(t, sentry.LevelFatal, events[0].Level)
	require.NotEmpty(t, events[0].Exception)
}

type pastDeadlineNilErrContext struct {
	context.Context
	deadline time.Time
}

func (c pastDeadlineNilErrContext) Deadline() (time.Time, bool) {
	return c.deadline, true
}

func TestReadRevocableGrantsStopsOnceDeadlinePassesBeforeCtxErr(t *testing.T) {
	ctx := pastDeadlineNilErrContext{
		Context:  context.Background(),
		deadline: time.Now().Add(-time.Millisecond),
	}
	connections := []store.ConnectorConnection{
		{ID: "expired-conn-1"},
		{ID: "expired-conn-2"},
	}

	held, err := (&Server{}).readRevocableGrants(ctx, connections)

	require.Empty(t, held)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), "stop reading grants before connection expired-conn-1 (2 remaining)")
}

func TestContextEndedReturnsNilWithoutDeadline(t *testing.T) {
	require.NoError(t, contextEnded(context.Background()))
}

func TestContextEndedReturnsNilBeforeDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	defer cancel()

	require.NoError(t, contextEnded(ctx))
}

func TestContextEndedReturnsCancelErrorBeforeDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	cancel()

	require.ErrorIs(t, contextEnded(ctx), context.Canceled)
}

func assertStaticRevokeSkipped(t *testing.T, authScheme string) {
	t.Helper()
	var logged bytes.Buffer
	server := &Server{
		logger: slog.New(slog.NewTextHandler(&logged, nil)),
		connectors: core.Registry{
			Schemes: map[string]core.Scheme{
				bearer.Name: bearer.New(),
				apikey.Name: apikey.New(),
			},
		},
	}
	conn := store.ConnectorConnection{ID: "static-conn-1", CustomerID: "app-1", ConnectorID: "custom_mixed", AuthScheme: authScheme}
	held := core.CredentialState{Credentials: core.StoredCredentials{Scheme: authScheme, Version: 1, Payload: []byte(`{}`)}}

	// We leave server.store nil because any helper that reaches ConnectorDefinitions.Get must panic.
	require.False(t, server.revokeAtProvider(context.Background(), conn, held, "connection_delete"))
	read, err := server.readRevocableGrants(context.Background(), []store.ConnectorConnection{conn})
	require.NoError(t, err)
	require.Empty(t, read)
	revoked, err := server.revokeHeld(context.Background(), conn, held)
	require.NoError(t, err)
	require.False(t, revoked)
	require.False(t, server.revokeOne(context.Background(), conn, held, "connection_delete"))
	require.Empty(t, logged.String())
}

func TestRevokeHelpersSkipBearerWithoutReadingStore(t *testing.T) {
	assertStaticRevokeSkipped(t, bearer.Name)
}

func TestRevokeHelpersSkipAPIKeyWithoutReadingStore(t *testing.T) {
	assertStaticRevokeSkipped(t, apikey.Name)
}

func TestIsRevokeWarningIsFalseWhenClientRemovedWrapsTokenError(t *testing.T) {
	err := &core.OutcomeError{
		Outcome: core.Outcome{Kind: core.OutcomeInvalidGrant},
		Err: fmt.Errorf("%w: %w",
			&oauth2code.ClientRemovedError{Registration: core.ClientCustomer},
			&oauth2code.TokenError{Status: http.StatusBadRequest, Code: "invalid_grant"}),
	}
	require.False(t, isRevokeWarning(err))
}

func TestIsRevokeWarningIsFalseWithoutOutcomeError(t *testing.T) {
	err := &oauth2code.TokenError{Status: http.StatusBadRequest, Code: "invalid_grant"}
	require.False(t, isRevokeWarning(err))
}

func TestIsRevokeWarningIsFalseWithoutTokenError(t *testing.T) {
	err := &core.OutcomeError{
		Outcome: core.Outcome{Kind: core.OutcomeInvalidGrant},
		Err:     errors.New("not a token error"),
	}
	require.False(t, isRevokeWarning(err))
}

func TestIsRevokeWarningIsTrueForClientErrorInvalidGrantWithCode(t *testing.T) {
	err := &core.OutcomeError{
		Outcome: core.Outcome{Kind: core.OutcomeInvalidGrant},
		Err:     &oauth2code.TokenError{Status: http.StatusBadRequest, Code: "invalid_grant"},
	}
	require.True(t, isRevokeWarning(err))
}
