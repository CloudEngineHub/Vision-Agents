package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// testPermissions is the Checker of the sessions a test builds, in enforce as the tests run.
var testPermissions = permission.NewChecker(config.Permissions{Mode: config.PermissionsEnforce}, slog.New(slog.DiscardHandler))

func TestBuildSessionsSupportsAnLLMOnlyDeployment(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	model, err := llmrouter.New(llmrouter.Options{Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "deepseek", Model: "DeepSeek-V4-Flash-0731", Languages: []string{"en"}}},
	}, Registry: llmrouter.DefaultRegistry(), Logger: logger})
	require.NoError(t, err)
	t.Cleanup(model.Close)
	manager, err := buildSessions(config.Defaults(), &api.Streams{LLM: model}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, session.Connectors{}, nil, nil, nil, nil, nil, testPermissions, logger)
	require.NoError(t, err)
	require.NotNil(t, manager)
	t.Cleanup(func() { require.NoError(t, manager.Shutdown()) })
	missing, err := buildSessions(config.Defaults(), &api.Streams{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, session.Connectors{}, nil, nil, nil, nil, nil, testPermissions, logger)
	require.NoError(t, err)
	require.Nil(t, missing)
}

// TestBuildSessionsGivesTheProxyBrokerItsProxy: code_sandbox.broker proxy reaches the session
// manager with the store the proxy reads, and without Redis the router does not start.
func TestBuildSessionsGivesTheProxyBrokerItsProxy(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	model, err := llmrouter.New(llmrouter.Options{Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "deepseek", Model: "DeepSeek-V4-Flash-0731", Languages: []string{"en"}}},
	}, Registry: llmrouter.DefaultRegistry(), Logger: logger})
	require.NoError(t, err)
	t.Cleanup(model.Close)
	settings := config.Defaults()
	settings.CodeSandbox.Broker, settings.CodeSandbox.ProxyPublicURL = config.CodeSandboxBrokerProxy, "http://203.0.113.7:8091"
	settings.CodeSandbox.ProxyCACert = "cert"

	_, err = buildSessions(settings, &api.Streams{LLM: model}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, session.Connectors{}, nil, nil, nil, nil, nil, testPermissions, logger)
	require.ErrorContains(t, err, "redis.addr")

	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		t.Skip("ROUTER_REDIS_ADDR not set")
	}
	liveClient, err := redisready.Retry(address, func() (*live.Client, error) { return live.New(live.Options{Address: address}) })
	require.NoError(t, err)
	t.Cleanup(liveClient.Close)
	manager, err := buildSessions(settings, &api.Streams{LLM: model}, nil, liveClient, nil, nil, nil, nil, nil, nil, nil, nil,
		session.Connectors{}, nil, nil, nil, nil, nil, testPermissions, logger)
	require.NoError(t, err)
	require.NotNil(t, manager)
	t.Cleanup(func() { require.NoError(t, manager.Shutdown()) })
}

func TestADeploymentWithNoDefaultDailyLimitStillCapsAnAppThatSetsOne(t *testing.T) {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		t.Skip("ROUTER_REDIS_ADDR not set")
	}
	logger := slog.New(slog.DiscardHandler)
	liveClient, err := redisready.Retry(address, func() (*live.Client, error) { return live.New(live.Options{Address: address}) })
	require.NoError(t, err)
	t.Cleanup(liveClient.Close)
	policies, err := policy.New(&store.Store{}, policy.Settings{}, logger)
	require.NoError(t, err)
	t.Cleanup(policies.Close)

	limiter, err := newDailyLimiter(liveClient, quota.Limits{}, nil, logger)
	require.NoError(t, err)
	require.Nil(t, limiter, "nothing configured anywhere caps nobody")

	limiter, err = newDailyLimiter(liveClient, quota.Limits{}, policies, logger)
	require.NoError(t, err)
	require.NotNil(t, limiter, "an app's policy may set a limit of its own")

	limiter, err = newDailyLimiter(nil, quota.Limits{MessagesPerDay: 10}, policies, logger)
	require.NoError(t, err)
	require.Nil(t, limiter, "a limit nothing can count caps nobody")
}

// TestAnIdleRouterHoldsTheDrainForNothing is the drain's control: a router
// with no sessions holds nothing, with or without an idle scheduled-task
// worker, as before the worker counted.
func TestAnIdleRouterHoldsTheDrainForNothing(t *testing.T) {
	require.Zero(t, running(nil, nil, nil, nil, nil, nil))
	require.Zero(t, running(nil, scheduling.NewScheduler(nil, nil, nil), nil, nil, nil, nil))
}

// TestKnowledgeURLsAreNotServedWithoutRedis: with a database, a knowledge base and a crawler
// key but no Redis, the url paths are off rather than queueing on nothing.
func TestKnowledgeURLsAreNotServedWithoutRedis(t *testing.T) {
	t.Setenv("EXA_API_KEY", "exa-key")

	pages, err := buildKnowledgeURLs(&store.Store{}, config.Redis{}, nil, &metered.Knowledge{}, ingest.Limits{}, slog.New(slog.DiscardHandler))

	require.NoError(t, err)
	require.Nil(t, pages)
}

// A provider that echoes the request's headers in its error puts the key the router sent into the
// failure; the router's log keeps the provider's reason and not the key, and still logs at its level.
func TestTheRoutersLogKeepsAProvidersReasonAndNotTheKeyItEchoed(t *testing.T) {
	key := rand.Text()
	var out bytes.Buffer
	logger := newLoggers(config.Config{LogLevel: "warn"}, nil, &out).Default()
	logger.Info("below the level")
	logger.Error("agent failure", "error", errors.New("502 Bad Gateway: upstream error: failed to connect to local service\n"+
		"request headers: Authorization: Bearer sk-test-"+key))

	require.NotContains(t, out.String(), key)
	require.NotContains(t, out.String(), "below the level")
	require.Contains(t, out.String(), `msg="agent failure" error="502 Bad Gateway: upstream error: failed to connect to local service\nrequest headers: [redacted]"`)
}

// A line the router logs with an authenticated request's context names its app and public key,
// and the router's logger still takes a credential out of what else the line holds.
func TestTheRoutersLogNamesTheAppAndPublicKeyOfTheRequestAndStillRedacts(t *testing.T) {
	key := rand.Text()
	var out bytes.Buffer
	logger := newLoggers(config.Config{}, nil, &out).Default()
	ctx := api.WithLoggedApp(context.Background(), "1732479", "pubkey123")

	logger.InfoContext(ctx, "probe", "reason", "Authorization: Bearer sk-test-"+key)
	logger.Info("without the request")

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 2)
	require.Contains(t, lines[0], " app_id=1732479 api_key=pubkey123")
	require.NotContains(t, lines[0], key)
	require.NotContains(t, lines[1], "app_id")
}

// The turn logger writes JSON to stdout, which a log pipeline routes by its name, at a level of
// its own, redacted and with the request's app like the router's; turned off, sessions log no
// turns.
func TestTheTurnLoggerWritesJSONAtItsOwnLevel(t *testing.T) {
	key := rand.Text()
	var stdout, stderr bytes.Buffer
	loggers := newLoggers(config.Config{LogLevel: `{"*": "warn", "turn": "info"}`}, &stdout, &stderr)
	ctx := api.WithLoggedApp(context.Background(), "1732479", "pubkey123")

	loggers.Named(session.TurnLogger).InfoContext(ctx, session.TurnLine, "client_ip", "203.0.113.9",
		"prompt", "Authorization: Bearer sk-test-"+key)
	loggers.Default().Info("below the router's level")

	require.Empty(t, stderr.String())
	var line map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &line), stdout.String())
	require.Equal(t, "turn", line["logger"])
	require.Equal(t, session.TurnLine, line["msg"])
	require.Equal(t, "203.0.113.9", line["client_ip"])
	require.Equal(t, "1732479", line["app_id"])
	require.NotContains(t, stdout.String(), key)

	off := newLoggers(config.Config{LogLevel: `{"turn": "off"}`}, &stdout, &stderr).Named(session.TurnLogger)
	require.False(t, off.Enabled(context.Background(), slog.LevelError))
}

// The router's Sentry events carry a failure's text: the key a provider echoed in it is taken
// out of the exception and the breadcrumbs, and the reason is kept.
func TestTheRoutersSentryEventsKeepAProvidersReasonAndNotTheKeyItEchoed(t *testing.T) {
	key := rand.Text()
	options := sentryOptions()
	require.NotNil(t, options.BeforeSend, "the router's events are sent as they are")
	var sent []*sentry.Event
	redact := options.BeforeSend
	options.BeforeSend = func(event *sentry.Event, hint *sentry.EventHint) *sentry.Event {
		sent = append(sent, redact(event, hint))
		return nil
	}
	client, err := sentry.NewClient(options)
	require.NoError(t, err)
	hub := sentry.NewHub(client, sentry.NewScope())
	echoed := "502 Bad Gateway: upstream error: failed to connect to local service\nrequest headers: Authorization: Bearer sk-test-" + key
	hub.AddBreadcrumb(&sentry.Breadcrumb{Message: echoed}, nil)
	hub.CaptureException(errors.New(echoed))

	require.Len(t, sent, 1)
	reason := "502 Bad Gateway: upstream error: failed to connect to local service\nrequest headers: [redacted]"
	require.Equal(t, reason, sent[0].Exception[len(sent[0].Exception)-1].Value)
	require.Equal(t, reason, sent[0].Breadcrumbs[0].Message)
}

// A request's staff keys never reach Sentry: sentry-go scrubs every header whose name holds
// "key" (data_collection_filter.go, defaultSensitiveTerms), and the router's options keep that.
// The client header beside them shows the request's headers are sent at all.
func TestTheRoutersSentryEventsCarryNoStaffKey(t *testing.T) {
	keys := map[string]string{"X-Activity-Key": rand.Text(), "X-Ops-Key": rand.Text(), "X-Manage-Key": rand.Text()}
	options := sentryOptions()
	var sent []*sentry.Event
	redact := options.BeforeSend
	options.BeforeSend = func(event *sentry.Event, hint *sentry.EventHint) *sentry.Event {
		sent = append(sent, redact(event, hint))
		return nil
	}
	client, err := sentry.NewClient(options)
	require.NoError(t, err)
	scope := sentry.NewScope()
	request := httptest.NewRequest(http.MethodGet, "/v1/ops/activity", nil)
	request.Header.Set("X-Stream-Client", "stream-agents-go")
	for header, key := range keys {
		request.Header.Set(header, key)
	}
	scope.SetRequest(request)
	sentry.NewHub(client, scope).CaptureException(errors.New("boom"))

	require.Len(t, sent, 1)
	require.NotNil(t, sent[0].Request)
	require.Equal(t, "stream-agents-go", sent[0].Request.Headers["X-Stream-Client"])
	for header, key := range keys {
		require.NotContains(t, sent[0].Request.Headers[header], key, header)
		require.NotEmpty(t, sent[0].Request.Headers[header], "the header is sent, its value scrubbed: "+header)
	}
}

// A socket's JWT rides in Sec-WebSocket-Protocol, which sentry-go's header filter does not
// scrub, so the router's own redaction takes the header out.
func TestTheRoutersSentryEventsCarryNoSocketToken(t *testing.T) {
	token := rand.Text()
	options := sentryOptions()
	var sent []*sentry.Event
	redact := options.BeforeSend
	options.BeforeSend = func(event *sentry.Event, hint *sentry.EventHint) *sentry.Event {
		sent = append(sent, redact(event, hint))
		return nil
	}
	client, err := sentry.NewClient(options)
	require.NoError(t, err)
	scope := sentry.NewScope()
	request := httptest.NewRequest(http.MethodGet, "/v1/agents/socket?api_key=k", nil)
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("X-Stream-Client", "stream-agents-go")
	request.Header.Set("Sec-WebSocket-Protocol", "stream-agents.v1, stream-auth."+token)
	scope.SetRequest(request)
	sentry.NewHub(client, scope).CaptureException(errors.New("boom"))

	require.Len(t, sent, 1)
	require.Equal(t, "stream-agents-go", sent[0].Request.Headers["X-Stream-Client"])
	for header, value := range sent[0].Request.Headers {
		require.NotContains(t, value, token, header)
	}
}

// The logger main builds takes a key out of a startup failure: a config path that names one is
// unreadable, and the failure is logged without it. A path, not ROUTER_ENV: the integration
// build's testenv resets ROUTER_ENV in the child.
func TestTheRouterBinaryLogsAStartupFailureWithoutTheKeyInIt(t *testing.T) {
	if path := os.Getenv("ROUTER_MAIN_TEST_CONFIG"); path != "" {
		os.Args = []string{"router", "--config", path}
		main()
		return
	}
	key := rand.Text()
	command := exec.Command(os.Args[0], "-test.run=^TestTheRouterBinaryLogsAStartupFailureWithoutTheKeyInIt$")
	command.Env = append(os.Environ(), "ROUTER_MAIN_TEST_CONFIG=/missing/Bearer sk-test-"+key)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	require.Error(t, command.Run(), "the router started with a config it cannot read")

	require.NotContains(t, stderr.String(), key)
	require.Contains(t, stderr.String(), `msg="router stopped" error="config: read /missing/[redacted] open /missing/[redacted]`)
}

// The line the router writes when it stops for a key set pasted without its key id names the
// setting and holds no secret.
func TestTheStartLineForABadKeySetHoldsNoSecret(t *testing.T) {
	for _, secret := range []string{"PROBE0123456789abcdefghijklmnopqrstuv", "Zq3vR8pLx2Nw7Ks9Tb4Hc6Md1Fg5Jy0Ae8Uo2Wi"} {
		t.Setenv("ROUTER_AUTH_MANAGE_KEYS", secret)
		_, _, err := config.Load("")
		require.Error(t, err)
		var out bytes.Buffer

		newLoggers(config.Config{LogLevel: "info"}, io.Discard, &out).Default().Error("router stopped", "error", err)

		require.Contains(t, out.String(), "ROUTER_AUTH_MANAGE_KEYS")
		require.NotContains(t, out.String(), secret)
	}
}

func TestShadowSentryReceivesRedactedCopyBesidePrimary(t *testing.T) {
	var mu sync.Mutex
	var primaryBodies, shadowBodies []string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		primaryBodies = append(primaryBodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(primary.Close)

	shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		shadowBodies = append(shadowBodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(shadow.Close)

	dsn := func(base string) string {
		return strings.Replace(base, "http://", "http://testkey@", 1) + "/1"
	}
	t.Setenv("ROUTER_SHADOW_SENTRY_DSN", dsn(shadow.URL))

	options, flushShadow := configureSentryOptions()
	options.Dsn = dsn(primary.URL)
	client, err := sentry.NewClient(options)
	require.NoError(t, err)

	key := rand.Text()
	echoed := "502 Bad Gateway: Authorization: Bearer sk-test-" + key
	sentry.NewHub(client, sentry.NewScope()).CaptureException(errors.New(echoed))

	require.True(t, client.Flush(2*time.Second))
	require.True(t, flushShadow(2*time.Second))

	// Flush can return just before the client's own queue hands over the event.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(primaryBodies) > 0
	}, 5*time.Second, 5*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, primaryBodies, 1)
	require.Len(t, shadowBodies, 1)
	require.NotContains(t, primaryBodies[0], key)
	require.NotContains(t, shadowBodies[0], key)
	require.Contains(t, shadowBodies[0], "[redacted]")
}

func TestADeadShadowSentryDoesNotBlockOrDropPrimaryEvents(t *testing.T) {
	var mu sync.Mutex
	var primaryBodies []string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		primaryBodies = append(primaryBodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(primary.Close)

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	dsn := func(base string) string {
		return strings.Replace(base, "http://", "http://testkey@", 1) + "/1"
	}
	t.Setenv("ROUTER_SHADOW_SENTRY_DSN", dsn(deadURL))

	options, flushShadow := configureSentryOptions()
	options.Dsn = dsn(primary.URL)
	client, err := sentry.NewClient(options)
	require.NoError(t, err)

	start := time.Now()
	sentry.NewHub(client, sentry.NewScope()).CaptureException(errors.New("primary still lands"))
	require.True(t, client.Flush(2*time.Second))
	require.Less(t, time.Since(start), time.Second)
	flushShadow(500 * time.Millisecond)

	// Flush can return just before the client's own queue hands over the event.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(primaryBodies) > 0
	}, 5*time.Second, 5*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, primaryBodies, 1)
	require.Contains(t, primaryBodies[0], "primary still lands")
}
