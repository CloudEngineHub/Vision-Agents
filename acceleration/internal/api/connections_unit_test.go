package api

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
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
