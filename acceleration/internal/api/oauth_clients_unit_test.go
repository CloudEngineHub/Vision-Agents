package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type lockedUnitLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedUnitLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedUnitLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

const (
	resolverPanicMessage   = "boom in resolver.Revoke"
	concurrentPanicMessage = "concurrent boom in resolver.Revoke"
)

type panickingMarkResolver struct {
	panicID string
	mu      sync.Mutex
	marked  []string
}

func (r *panickingMarkResolver) Resolve(context.Context, core.ConnectionRef, core.CredentialRequest) (core.AccessCredential, error) {
	panic("unexpected Resolve call")
}

func (r *panickingMarkResolver) Invalidate(context.Context, core.ConnectionRef, core.AccessCredential, core.Outcome) error {
	panic("unexpected Invalidate call")
}

func (r *panickingMarkResolver) Revoke(_ context.Context, ref core.ConnectionRef, _ core.SignalKind, _ time.Time) error {
	if ref.ConnectionID == r.panicID {
		panic(resolverPanicMessage)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marked = append(r.marked, ref.ConnectionID)
	return nil
}

func (r *panickingMarkResolver) RevokeOfClient(ctx context.Context, ref core.ConnectionRef, why core.SignalKind, _ core.ClientRegistrationMethod, _ string) error {
	return r.Revoke(ctx, ref, why, time.Time{})
}

func TestMarkRevokedRecoversFromPanickingResolverAndMarksRemaining(t *testing.T) {
	transport := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Transport:  transport,
		BeforeSend: store.RedactSentryEvent,
	})
	require.NoError(t, err)
	hub := sentry.NewHub(client, sentry.NewScope())

	logs := &lockedUnitLog{}
	logger := slog.New(NewLogHandler(slog.NewTextHandler(logs, nil)))
	resolver := &panickingMarkResolver{panicID: "conn-panic"}
	srv := &Server{connectorResolver: resolver, logger: logger}

	ctx := WithLoggedApp(sentry.SetHubOnContext(context.Background(), hub), "app-panic", "key-panic")
	conns := []store.ConnectorConnection{
		{CustomerID: "app-panic", ConnectorID: "github", ID: "conn-panic"},
		{CustomerID: "app-panic", ConnectorID: "github", ID: "conn-1"},
		{CustomerID: "app-panic", ConnectorID: "github", ID: "conn-2"},
	}

	srv.markRevoked(ctx, conns, nil)

	require.ElementsMatch(t, []string{"conn-1", "conn-2"}, resolver.marked)
	logged := logs.String()
	require.Contains(t, logged, "a grant mark panicked")
	require.Contains(t, logged, "level=ERROR")
	require.Contains(t, logged, "stack=")
	require.Contains(t, logged, "oauth_clients.go")
	require.Contains(t, logged, "app_id=app-panic")
	require.Contains(t, logged, "connection=conn-panic")

	require.True(t, hub.Flush(5*time.Second))
	events := transport.Events()
	require.Len(t, events, 1)
	require.Equal(t, sentry.LevelFatal, events[0].Level)
	require.Equal(t, resolverPanicMessage, events[0].Message)
}

func TestMarkRevokedReportsPanicToCurrentHubWhenContextHasNoHub(t *testing.T) {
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

	const panicID = "conn-nil-hub-panic"
	const okID = "conn-nil-hub-ok"
	const appID = "app-nil-hub"
	resolver := &panickingMarkResolver{panicID: panicID}
	srv := &Server{
		connectorResolver: resolver,
		logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	conns := []store.ConnectorConnection{
		{CustomerID: appID, ConnectorID: "github", ID: panicID},
		{CustomerID: appID, ConnectorID: "github", ID: okID},
	}

	srv.markRevoked(context.Background(), conns, nil)

	require.Equal(t, []string{okID}, resolver.marked)
	require.True(t, hub.Flush(5*time.Second))
	events := transport.Events()
	require.Len(t, events, 1)
	require.Equal(t, sentry.LevelFatal, events[0].Level)
	require.Equal(t, resolverPanicMessage, events[0].Message)
}

type concurrentPanickingMarkResolver struct {
	*panickingMarkResolver
	ready     chan struct{}
	arrivals  atomic.Int32
	closeOnce sync.Once
}

func (r *concurrentPanickingMarkResolver) Revoke(ctx context.Context, _ core.ConnectionRef, _ core.SignalKind, _ time.Time) error {
	if r.arrivals.Add(1) >= 2 {
		r.closeOnce.Do(func() { close(r.ready) })
	}
	select {
	case <-r.ready:
		panic(concurrentPanicMessage)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *concurrentPanickingMarkResolver) RevokeOfClient(ctx context.Context, ref core.ConnectionRef, why core.SignalKind, _ core.ClientRegistrationMethod, _ string) error {
	return r.Revoke(ctx, ref, why, time.Time{})
}

func TestMarkRevokedClonesHubAcrossConcurrentPanickingWorkers(t *testing.T) {
	transport := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Transport:  transport,
		BeforeSend: store.RedactSentryEvent,
	})
	require.NoError(t, err)
	hub := sentry.NewHub(client, sentry.NewScope())

	resolver := &concurrentPanickingMarkResolver{ready: make(chan struct{})}
	srv := &Server{
		connectorResolver: resolver,
		logger:            slog.New(slog.DiscardHandler),
	}
	ctx := sentry.SetHubOnContext(context.Background(), hub)
	const appID = "app-concurrent-panic"
	const connectorID = "github"
	conns := []store.ConnectorConnection{
		{CustomerID: appID, ConnectorID: connectorID, ID: "conn-concurrent-1"},
		{CustomerID: appID, ConnectorID: connectorID, ID: "conn-concurrent-2"},
	}

	srv.markRevoked(ctx, conns, nil)

	require.True(t, hub.Flush(5*time.Second))
	events := transport.Events()
	require.Len(t, events, 2)
	for _, event := range events {
		require.Equal(t, sentry.LevelFatal, event.Level)
		require.Equal(t, concurrentPanicMessage, event.Message)
	}
}

type countingMarkResolver struct {
	inFlight, maxInFlight, arrivals atomic.Int32
	firstWaveReady                  chan struct{}
	closeOnce                       sync.Once
	mu                              sync.Mutex
	marked                          []string
}

func (r *countingMarkResolver) Resolve(context.Context, core.ConnectionRef, core.CredentialRequest) (core.AccessCredential, error) {
	panic("unexpected Resolve call")
}

func (r *countingMarkResolver) Invalidate(context.Context, core.ConnectionRef, core.AccessCredential, core.Outcome) error {
	panic("unexpected Invalidate call")
}

func (r *countingMarkResolver) Revoke(ctx context.Context, ref core.ConnectionRef, _ core.SignalKind, _ time.Time) error {
	cur := r.inFlight.Add(1)
	defer r.inFlight.Add(-1)
	for {
		prev := r.maxInFlight.Load()
		if cur <= prev || r.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if r.arrivals.Add(1) >= revokeConcurrency {
		r.closeOnce.Do(func() { close(r.firstWaveReady) })
	}
	select {
	case <-r.firstWaveReady:
		select {
		case <-time.After(40 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marked = append(r.marked, ref.ConnectionID)
	return nil
}

func (r *countingMarkResolver) RevokeOfClient(ctx context.Context, ref core.ConnectionRef, why core.SignalKind, _ core.ClientRegistrationMethod, _ string) error {
	return r.Revoke(ctx, ref, why, time.Time{})
}

func TestMarkRevokedCapsConcurrentWorkersAtRevokeConcurrency(t *testing.T) {
	const total = 16
	resolver := &countingMarkResolver{firstWaveReady: make(chan struct{})}
	srv := &Server{
		connectorResolver: resolver,
		logger:            slog.New(slog.DiscardHandler),
		revokeTimeout:     500 * time.Millisecond,
	}
	conns := make([]store.ConnectorConnection, total)
	for i := range conns {
		conns[i] = store.ConnectorConnection{CustomerID: "app", ConnectorID: "github", ID: fmt.Sprintf("conn-%d", i)}
	}

	srv.markRevoked(context.Background(), conns, nil)

	require.Equal(t, int32(revokeConcurrency), resolver.maxInFlight.Load())
	require.Len(t, resolver.marked, total)
}

func TestHasRevocableGrantChecksEveryEntryForNonEmptyScheme(t *testing.T) {
	require.False(t, hasRevocableGrant(nil))
	require.False(t, hasRevocableGrant(map[string]core.CredentialState{"a": {}}))
	require.True(t, hasRevocableGrant(map[string]core.CredentialState{
		"a": {},
		"b": {Credentials: core.StoredCredentials{Scheme: oauth2code.Name}},
	}))
}

// slack_bot's operator client goes only to the app with its record, and slack and hubspot list
// none, so their users sign in with a record of the app's own. github offers the operator's
// client to every app.
func TestOnlyAChannelSignedByTheProviderAppMakesTheOperatorsClientTheAppsOwn(t *testing.T) {
	manifest := func(id string) core.Manifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		parsed, err := core.ParseManifest(raw)
		require.NoError(t, err)
		return parsed
	}

	require.True(t, usesOwnClient(manifest("slack_bot")))
	require.True(t, usesOwnClient(manifest("slack")))
	require.True(t, usesOwnClient(manifest("hubspot")))
	require.False(t, usesOwnClient(manifest("github")))
}

// A custom connector cannot declare a channel, so a bearer one that lists customer has no
// events to read and no client to store: no put can succeed, and the answer says so once.
func TestAConnectorThatReadsNoProviderAppsEventsAndNoClientRefusesEveryPut(t *testing.T) {
	manifest := core.Manifest{ID: "custom", Schemes: []string{"bearer"},
		Client: core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientCustomer}}}
	for _, sent := range []ConnectorOAuthClientRequest{
		{},
		{ClientID: "client"},
		{ProviderAppID: "app", SigningSecret: "secret"},
	} {
		err := checkOAuthClient(manifest, sent)
		require.EqualError(t, err, `the connector with ID "custom" does not accept your own OAuth client`)
		_, isAPIError := errors.AsType[APIError](err)
		require.False(t, isAPIError)
	}
}

// The refusal is for a connector that neither reads a client nor gets a provider app's events:
// linq keeps its provider app and github (oauth2_code, no channel) keeps its client.
func TestAConnectorThatReadsAClientOrAProviderAppsEventsStillTakesAPut(t *testing.T) {
	manifest := func(id string) core.Manifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		parsed, err := core.ParseManifest(raw)
		require.NoError(t, err)
		return parsed
	}

	require.NoError(t, checkOAuthClient(manifest("linq"), ConnectorOAuthClientRequest{ProviderAppID: "app", SigningSecret: "secret"}))
	require.NoError(t, checkOAuthClient(manifest("github"), ConnectorOAuthClientRequest{ClientID: "client", ClientSecret: "secret"}))
}

// Each missing field is refused with a text that names that field, not the other one.
func TestAMissingProviderAppFieldIsNamedByItsOwnRefusal(t *testing.T) {
	raw, err := fs.ReadFile(providers.FS, "linq.yaml")
	require.NoError(t, err)
	manifest, err := core.ParseManifest(raw)
	require.NoError(t, err)

	for _, missing := range []string{"provider_app_id", "signing_secret"} {
		sent := ConnectorOAuthClientRequest{ProviderAppID: "app", SigningSecret: "secret"}
		if missing == "provider_app_id" {
			sent.ProviderAppID = ""
		} else {
			sent.SigningSecret = ""
		}

		failure, ok := errors.AsType[APIError](checkOAuthClient(manifest, sent))

		require.True(t, ok, missing)
		require.Equal(t, map[string]string{missing: `the connector with ID "linq" gets no events without this field: send it`}, failure.ExceptionFields(), missing)
	}
}

// A put with neither field names both, so each is refused on its own and not only when the
// other is sent.
func TestAPutWithNeitherProviderAppFieldNamesBoth(t *testing.T) {
	raw, err := fs.ReadFile(providers.FS, "linq.yaml")
	require.NoError(t, err)
	manifest, err := core.ParseManifest(raw)
	require.NoError(t, err)

	failure, ok := errors.AsType[APIError](checkOAuthClient(manifest, ConnectorOAuthClientRequest{}))

	require.True(t, ok)
	require.Equal(t, map[string]string{
		"provider_app_id": `the connector with ID "linq" gets no events without this field: send it`,
		"signing_secret":  `the connector with ID "linq" gets no events without this field: send it`,
	}, failure.ExceptionFields())
}

// Only the operator's registration on a channel signed with the provider app's secret counts as
// the app's own. dcr lets a user sign in without a client, and a channel signed with the
// operator's secret gives every app the environment's client.
func TestTheOperatorsClientIsTheAppsOwnOnlyOnAChannelSignedByTheProviderApp(t *testing.T) {
	channel := func(secret core.SecretSource) *core.ChannelRule {
		rule := &core.ChannelRule{Messages: core.MessageRule{Text: "$.text"}}
		rule.Verifier.Secret = secret
		return rule
	}
	manifest := func(secret core.SecretSource, registration ...core.ClientRegistrationMethod) core.Manifest {
		return core.Manifest{Schemes: []string{"oauth2_code"}, Channel: channel(secret),
			Client: core.ClientPolicy{Registration: registration}}
	}

	require.True(t, usesOwnClient(manifest(core.SecretProviderApp, core.ClientOperator, core.ClientCustomer)))
	require.False(t, usesOwnClient(manifest(core.SecretProviderApp, core.ClientCustomer, core.ClientDCR)),
		"dcr lets a user sign in without the app's client")
	require.False(t, usesOwnClient(manifest(core.SecretOperator, core.ClientOperator, core.ClientCustomer)),
		"the operator's secret: every app gets the environment's client")
}

// The environment's client goes to every app only for a connector with no channel or a channel
// on the operator's secret. A channel on any other secret, such as one added later, gets none
// until someone decides it should.
func TestTheEnvironmentsClientGoesOnlyToAConnectorWithNoChannelOrTheOperatorsChannel(t *testing.T) {
	environment := map[string]string{
		"SLACK_BOT_MCP_CLIENT_ID": "streams-bot", "SLACK_BOT_MCP_CLIENT_SECRET": "bot-secret",
		"SLACK_MCP_CLIENT_ID": "streams-slack", "SLACK_MCP_CLIENT_SECRET": "slack-secret",
		"GITHUB_MCP_CLIENT_ID": "operators", "GITHUB_MCP_CLIENT_SECRET": "operators-secret",
	}
	lookup := ConnectorClients(nil, nil, nil, func(name string) string { return environment[name] })
	resolved := func(id string, secret core.SecretSource) core.ResolvedManifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		manifest, err := core.ParseManifest(raw)
		require.NoError(t, err)
		channel := manifest.Channel
		if channel != nil && secret != "" {
			changed := *channel
			changed.Verifier.Secret = secret
			channel = &changed
		}
		return core.ResolvedManifest{ConnectorID: id, Builtin: true, Client: manifest.Client, Channel: channel}
	}
	offered := func(manifest core.ResolvedManifest) bool {
		_, found, err := lookup(context.Background(), core.ConnectionRef{CustomerID: "app"}, manifest, core.ClientOperator)
		require.NoError(t, err)
		return found
	}

	require.True(t, offered(resolved("github", "")), "no channel")
	require.True(t, offered(resolved("slack", "")), "a channel on the operator's secret")
	require.False(t, offered(resolved("slack_bot", "")), "a channel on the provider app's secret")
	require.False(t, offered(resolved("slack_bot", core.SecretSource("customer_app"))), "a secret source nobody decided on")
}

func TestOAuthClientLockWaitSpansDeleteReadsRevokesAndDelete(t *testing.T) {
	require.Equal(t, 150*time.Second, (&Server{}).oauthClientLockWait())
	require.Equal(t, 500*time.Millisecond, (&Server{forcedDeleteWait: 200 * time.Millisecond, revokeTimeout: 100 * time.Millisecond}).oauthClientLockWait())
}

// putClientID and putClientSecret are the client a PUT stores in a test, and earlierClientID the client_id a grant was
// issued to before.
const (
	putClientID     = "replacement-client"
	putClientSecret = "replacement-secret"
	earlierClientID = "earlier-client"
)

// deleteRead returns the context a client delete gives its revokes, the client that delete read, and a copy of that
// client for a test to change into what a PUT stored.
func deleteRead() (ctx context.Context, read, stored store.ConnectorOAuthClient) {
	read = store.ConnectorOAuthClient{CustomerID: "app", ConnectorID: "custom_fake", Registration: core.ClientCustomer,
		ClientID: "read-client", SecretSealed: []byte("read-secret")}
	return context.WithValue(context.Background(), revokingClientKey{}, read), read, read
}

func TestALookupOutsideAClientDeleteOpensTheStoredClient(t *testing.T) {
	_, _, stored := deleteRead()
	stored.ClientID = putClientID

	require.Equal(t, stored, clientToRevokeWith(context.Background(), stored))
}

func TestARevokeOfAClientDeleteUsesTheClientItReadWhenAPutStoredAnotherClientID(t *testing.T) {
	ctx, read, stored := deleteRead()
	stored.ClientID, stored.SecretSealed = putClientID, []byte(putClientSecret)
	stored.AuthMethod, stored.KEKVersion = core.AuthClientSecretPost, 2
	dataKeyVersion := 3
	stored.SecretDataKeyVersion = &dataKeyVersion

	require.Equal(t, read, clientToRevokeWith(ctx, stored))
}

func TestARevokeOfAClientDeleteUsesTheStoredSecretWhenAPutKeptTheClientID(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.SecretSealed = []byte("rotated-secret")

	require.Equal(t, stored, clientToRevokeWith(ctx, stored))
}

func TestARevokeOfAClientDeleteOpensTheStoredClientOfAnotherApp(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.CustomerID, stored.ClientID = "other-app", "other-client"

	require.Equal(t, stored, clientToRevokeWith(ctx, stored))
}

func TestARevokeOfAClientDeleteOpensTheStoredClientOfAnotherConnector(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.ConnectorID, stored.ClientID = "custom_other", "other-client"

	require.Equal(t, stored, clientToRevokeWith(ctx, stored))
}

func TestARevokeOfAClientDeleteOpensAStoredClientOfAnotherRegistration(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.Registration, stored.ClientID = core.ClientManaged, "managed-client"

	require.Equal(t, stored, clientToRevokeWith(ctx, stored))
}

func TestAConsentsExchangeLeavesTheClientItOpened(t *testing.T) {
	_, read, _ := deleteRead()
	into := &atomic.Pointer[store.ConnectorOAuthClient]{}

	recordOpenedClient(withExchangeClient(context.Background(), into), read)

	require.NotNil(t, into.Load())
	require.Equal(t, read, *into.Load())
}

func TestALookupWithNoPlaceToLeaveAClientLeavesNone(t *testing.T) {
	_, read, _ := deleteRead()

	require.NotPanics(t, func() { recordOpenedClient(context.Background(), read) })
}

func TestARevokeUnderAConsentsClientOpensTheClientTheExchangeUsed(t *testing.T) {
	_, read, stored := deleteRead()
	stored.ClientID = putClientID

	require.Equal(t, read, clientToRevokeWith(withRevokingClient(context.Background(), read), stored))
}

func TestARevokeAfterAnExchangeOpensTheClientTheExchangeUsed(t *testing.T) {
	_, read, stored := deleteRead()
	stored.ClientID = putClientID
	exchanged := &atomic.Pointer[store.ConnectorOAuthClient]{}
	exchanged.Store(&read)

	require.Equal(t, read, clientToRevokeWith(withExchangedClient(context.Background(), exchanged), stored))
}

func TestARevokeAfterAnExchangeThatOpenedNoClientOpensTheStoredClient(t *testing.T) {
	_, _, stored := deleteRead()
	stored.ClientID = putClientID

	require.Equal(t, stored, clientToRevokeWith(withExchangedClient(context.Background(), &atomic.Pointer[store.ConnectorOAuthClient]{}), stored))
}

// issuedTo is a scheme whose grants are all issued to the client with id.
type issuedTo struct {
	core.Scheme
	id string
}

func (i issuedTo) Client(core.StoredCredentials) (core.OAuthClient, error) {
	return core.OAuthClient{Registration: core.ClientCustomer, ID: i.id}, nil
}

// grantIssuedTo is a server and the credentials of a grant that its scheme says were issued to the client with id.
func grantIssuedTo(id string) (*Server, core.StoredCredentials) {
	return &Server{connectors: core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: issuedTo{id: id}}}},
		core.StoredCredentials{Scheme: oauth2code.Name}
}

func TestAGrantIssuedToTheClientAReadOpensItWhenAPutStoredAnotherClientID(t *testing.T) {
	ctx, read, stored := deleteRead()
	stored.ClientID = putClientID
	s, grant := grantIssuedTo(read.ClientID)

	require.Equal(t, read, clientToRevokeWith(s.revokingClientFor(ctx, grant), stored))
}

func TestAGrantIssuedToAnotherClientOpensTheStoredClientWhenAPutStoredYetAnother(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.ClientID = putClientID
	s, grant := grantIssuedTo(earlierClientID)

	require.Equal(t, stored, clientToRevokeWith(s.revokingClientFor(ctx, grant), stored))
}

func TestAGrantIssuedToAnotherClientOpensTheStoredClientWhenAPutStoredThatClientBack(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.ClientID = earlierClientID
	s, grant := grantIssuedTo(earlierClientID)

	require.Equal(t, stored, clientToRevokeWith(s.revokingClientFor(ctx, grant), stored))
}

func TestAGrantOfASchemeThatNamesNoClientOpensTheStoredClient(t *testing.T) {
	ctx, _, stored := deleteRead()
	stored.ClientID = putClientID
	s := &Server{connectors: core.Registry{Schemes: map[string]core.Scheme{}}}

	require.Equal(t, stored, clientToRevokeWith(s.revokingClientFor(ctx, core.StoredCredentials{Scheme: oauth2code.Name}), stored))
}

func TestARevokeOutsideADeleteOrAnExchangeKeepsItsContext(t *testing.T) {
	s, grant := grantIssuedTo("any-client")
	ctx := context.WithValue(context.Background(), revokingClientKey{}, "not a client")

	require.Equal(t, ctx, s.revokingClientFor(ctx, grant))
}
