package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
)

// Catches the overlap deploy that leaves a pod without ChatBridge: the router taking over finds
// chat.bridge_addr held by the one before it, and must serve once that one lets it go.
func TestChatBridgeIsServedOnceAHeldAddressIsFreed(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := held.Addr().String()
	server := chatbridge.New(chatbridge.Options{Callers: []string{"spiffe://chat/c1"},
		Peers: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(func() { server.Stop(context.WithoutCancel(t.Context())) })
	served := make(chan error, 1)
	refused := &warned{seen: make(chan struct{})}
	go func() {
		served <- serveChatBridge(t.Context(), server, addr, nil, 20*time.Millisecond, slog.New(refused))
	}()

	// The first bind must have failed on the held address, or the test proves no retry.
	select {
	case <-refused.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("serveChatBridge never found the address held")
	}
	require.NoError(t, held.Close())

	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		answer, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{})
		return err == nil && answer.GetStatus() == healthv1.HealthCheckResponse_SERVING
	}, 10*time.Second, 50*time.Millisecond, "ChatBridge was not served once the address was free")
	server.Stop(t.Context())
	require.NoError(t, <-served, "a stop is no failure")
}

// warned closes seen on the first warning logged.
type warned struct {
	seen chan struct{}
	once sync.Once
}

func (w *warned) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelWarn }
func (w *warned) Handle(context.Context, slog.Record) error {
	w.once.Do(func() { close(w.seen) })
	return nil
}
func (w *warned) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warned) WithGroup(string) slog.Handler      { return w }

// Catches a bind error that never clears, such as a malformed address, retried for good with
// ChatBridge off: only a held address is tried again.
func TestChatBridgeFailsOnABindErrorOtherThanAHeldAddress(t *testing.T) {
	// A deadline, so a regression that retries fails here instead of timing out the package.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := serveChatBridge(ctx, chatbridge.New(chatbridge.Options{}), "not-an-address", nil, time.Hour,
		slog.New(slog.DiscardHandler))

	require.Error(t, err)
	require.NoError(t, ctx.Err(), "the bind error was retried until the test's deadline")
}

// Catches a router that keeps trying to bind the address after it was told to shut down.
func TestChatBridgeStopsTryingTheBindWhenTheRouterShutsDown(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		served <- serveChatBridge(ctx, chatbridge.New(chatbridge.Options{}), held.Addr().String(), nil, 20*time.Millisecond,
			slog.New(slog.DiscardHandler))
	}()

	cancel()

	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("serveChatBridge kept trying after the router shut down")
	}
}

// Catches a router whose startup bind succeeded never serving ChatBridge: the listener bound at
// startup is the one served, not bound again.
func TestChatBridgeServesTheListenerBoundAtStartup(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	server := chatbridge.New(chatbridge.Options{Callers: []string{"spiffe://chat/c1"},
		Peers: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(func() { server.Stop(context.WithoutCancel(t.Context())) })
	go func() {
		_ = serveChatBridge(t.Context(), server, addr, listener, time.Hour, slog.New(slog.DiscardHandler))
	}()

	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		answer, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{})
		return err == nil && answer.GetStatus() == healthv1.HealthCheckResponse_SERVING
	}, 5*time.Second, 50*time.Millisecond, "the startup listener was not served")
}

// Public HTTP must stop taking requests at once, even while a ChatBridge call such as a health
// watch is open. Catches a shutdown that stops ChatBridge first: the open call used up the grace,
// and public HTTP requests accepted in the meantime were cut off.
func TestAnOpenChatBridgeCallDoesNotHoldThePublicListenerOpen(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := chatbridge.New(chatbridge.Options{Callers: []string{"spiffe://chat/c1"},
		Peers: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Logger: slog.New(slog.DiscardHandler)})
	go func() {
		_ = serveChatBridge(t.Context(), server, listener.Addr().String(), listener, time.Second, slog.New(slog.DiscardHandler))
	}()
	conn, err := grpc.NewClient("passthrough:///"+listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	watch, err := healthv1.NewHealthClient(conn).Watch(t.Context(), &healthv1.HealthCheckRequest{})
	require.NoError(t, err)
	_, err = watch.Recv()
	require.NoError(t, err, "the watch is open")
	public := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		ReadHeaderTimeout: time.Second,
	}
	httpListener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = public.Serve(httpListener) }()
	require.True(t, answers(httpListener.Addr().String()))

	stopped := make(chan error, 1)
	go func() {
		stopped <- stopServing(stopping{
			public:     public,
			chatBridge: server,
			drainWork:  func() {},
			held:       func() int { return 0 },
			telephony:  idlePhone(t),
			grace:      3 * time.Second,
			logger:     slog.New(slog.DiscardHandler),
		})
	}()

	require.Eventually(t, func() bool { return !answers(httpListener.Addr().String()) }, time.Second, 10*time.Millisecond,
		"the public listener kept taking requests while ChatBridge stopped")
	require.NoError(t, <-stopped)
}
