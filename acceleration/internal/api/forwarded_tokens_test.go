//go:build integration

package api

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// ForwardedTokensSuite verifies gateway-vouched webhook routing in proxy mode.
type ForwardedTokensSuite struct {
	suite.Suite
	ctx      context.Context
	store    *store.Store
	sealer   *auth.Sealer
	app      int64
	customer string
	logged   *lockedLog
}

func TestForwardedTokensSuite(t *testing.T) {
	runSuite(t, new(ForwardedTokensSuite))
}

func (s *ForwardedTokensSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN must be set")
	}
	s.ctx = context.Background()
	opened, err := store.Open(testDatabase(s.T(), dsn))
	s.Require().NoError(err)
	s.Require().NoError(opened.Migrate(s.ctx))
	s.store = opened
	s.T().Cleanup(func() { s.Require().NoError(opened.Close()) })
	s.sealer, err = auth.NewSealer("forwarded tokens suite")
	s.Require().NoError(err)
}

func (s *ForwardedTokensSuite) SetupTest() {
	s.app = 1_000_000_000 + rand.Int64N(8_000_000_000)
	s.customer = streamapp.CustomerOf(s.app)
	s.logged = &lockedLog{}
}

func (s *ForwardedTokensSuite) router(mode auth.Mode) *httptest.Server {
	forwarded, err := streamapp.NewForwarded(streamapp.ForwardedOptions{
		Store: s.store, Sealer: s.sealer, BaseURL: "https://chat.stream-io-api.com",
		Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	return s.serve(mode, forwarded)
}

// serve runs a router in mode. forwarded holds the tokens the gateway forwards. A nil forwarded
// is a deployment that forwards no clients.
func (s *ForwardedTokensSuite) serve(mode auth.Mode, forwarded *streamapp.Forwarded) *httptest.Server {
	stored, err := streamapp.NewStored(streamapp.StoredOptions{
		Store: s.store, Forwarded: forwarded, Logger: slog.New(slog.DiscardHandler),
		Deployment: streamapp.NewDeployment(streamapp.DeploymentOptions{APIKey: "deploy-key", Secret: "deploy-secret", App: 1, Strict: true}),
	})
	s.Require().NoError(err)
	keys, err := auth.ParseKeySet(suiteProxyKeyID + ":" + suiteProxySigningKey)
	s.Require().NoError(err)
	opts := auth.Options{Mode: mode}
	if mode == auth.Proxy {
		opts.SigningKeys = keys
	} else {
		opts.Development = true
	}
	authenticator, err := auth.New(opts)
	s.Require().NoError(err)
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Auth:        authenticator,
		AuthMode:    mode,
		SigningKeys: keys,
		Stream:      streamapp.NewClients(stored, streamapp.ClientsOptions{}),
		Logger:      slog.New(slog.NewTextHandler(s.logged, nil)),
	})
	s.Require().NoError(err)
	running := httptest.NewServer(server.Handler())
	s.T().Cleanup(running.Close)
	return running
}

func (s *ForwardedTokensSuite) send(router *httptest.Server, method, path, body string, headers map[string]string) int {
	request, err := http.NewRequest(method, router.URL+path, strings.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := router.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

func (s *ForwardedTokensSuite) hook() string {
	return `{"type":"message.new","channel_type":"agent","channel_id":"room-1","message":{"id":"m-1","text":"hi","user":{"id":"u-1"}}}`
}

// hookClaims are the claims the gateway signs for a hook of the suite's app whose signature it checked.
func (s *ForwardedTokensSuite) hookClaims() auth.TokenClaims {
	return auth.TokenClaims{Kind: auth.KindHook, AppID: s.customer, ExpiresAt: time.Now().Add(time.Minute)}
}

// bearer is the Authorization header holding a token signed with secret under kid.
func (s *ForwardedTokensSuite) bearer(kid, secret string, claims auth.TokenClaims) map[string]string {
	token, err := auth.SignTokenHS256(kid, secret, claims)
	s.Require().NoError(err)
	return map[string]string{"Authorization": "Bearer " + token}
}

// sendHook sends the suite's chat hook to its app's path with the token given, and no signature.
func (s *ForwardedTokensSuite) sendHook(claims auth.TokenClaims) int {
	return s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims))
}

func (s *ForwardedTokensSuite) TestTheAppHeaderAloneIsNoVouchForAHook() {
	headers := map[string]string{auth.HookAppHeader: s.customer}

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAChatHookTheGatewaySignedATokenForIsTakenWithoutTheAppsSecret() {
	s.Equal(http.StatusOK, s.sendHook(s.hookClaims()))
}

func (s *ForwardedTokensSuite) TestAHookTokenNeedsNoAppInThePath() {
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims())

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(), headers)

	s.Equal(http.StatusOK, status)
}

func (s *ForwardedTokensSuite) TestACallHookTheGatewaySignedATokenForIsTakenWithoutTheAppsSecret() {
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims())
	event := `{"type":"call.created","call_cid":"agent:c-1"}`

	status := s.send(s.router(auth.Proxy), http.MethodPost, phone.CallHookPath+"/"+s.customer, event, headers)

	s.Equal(http.StatusOK, status)
}

func (s *ForwardedTokensSuite) TestTheTokenNotTheAppHeaderSaysWhoseAHookIs() {
	other := strconv.FormatInt(s.app+1, 10)
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims())
	headers[auth.HookAppHeader] = other
	router := s.router(auth.Proxy)

	toTokenApp := s.send(router, http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)
	toHeaderApp := s.send(router, http.MethodPost, chat.MessageHookPath+"/"+other, s.hook(), headers)

	s.Equal([]int{http.StatusOK, http.StatusUnauthorized}, []int{toTokenApp, toHeaderApp})
}

func (s *ForwardedTokensSuite) TestAHookTokenForAnotherAppIsNoVouch() {
	claims := s.hookClaims()
	claims.AppID = strconv.FormatInt(s.app+1, 10)

	s.Equal(http.StatusUnauthorized, s.sendHook(claims))
}

func (s *ForwardedTokensSuite) TestAHookTokenForTheDeploymentsOwnAppIsNoVouch() {
	claims := s.hookClaims()
	claims.AppID = "1"

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAnExpiredHookTokenIsNoVouch() {
	claims := s.hookClaims()
	claims.IssuedAt = time.Now().Add(-2 * time.Minute)
	claims.ExpiresAt = time.Now().Add(-time.Minute)

	s.Equal(http.StatusUnauthorized, s.sendHook(claims))
}

func (s *ForwardedTokensSuite) TestAHookTokenUnderAnUnknownKeyIdIsNoVouch() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer("p9", suiteProxySigningKey, s.hookClaims()))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAHookTokenWithoutAKeyIdIsNoVouch() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer("", suiteProxySigningKey, s.hookClaims()))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAHookTokenSignedWithAnotherSecretIsNoVouch() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer(suiteProxyKeyID, "another-signing-key-of-32-bytes!", s.hookClaims()))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAServerTokenOfTheProxyIsNoVouchForAHook() {
	claims := s.hookClaims()
	claims.Kind = auth.KindServer

	s.Equal(http.StatusUnauthorized, s.sendHook(claims))
}

func (s *ForwardedTokensSuite) TestATokenThatNamesNoKindIsNoVouch() {
	claims := s.hookClaims()
	claims.Kind = ""

	s.Equal(http.StatusUnauthorized, s.sendHook(claims))
}

func (s *ForwardedTokensSuite) TestAHookTokenThatNamesNoAppIsNoVouch() {
	claims := s.hookClaims()
	claims.AppID = ""

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAHookTokenWhoseAppIsNotANumberIsNoVouch() {
	claims := s.hookClaims()
	claims.AppID = "0" + s.customer

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims))

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAHookTokenOpensNoAPIRoute() {
	server := s.hookClaims()
	server.Kind = auth.KindServer
	router := s.router(auth.Proxy)

	asHook := s.send(router, http.MethodGet, "/v1/agents/logs", "", s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims()))
	asServer := s.send(router, http.MethodGet, "/v1/agents/logs", "", s.bearer(suiteProxyKeyID, suiteProxySigningKey, server))

	// The server token passes auth and then gets 503, since this router has no store to read logs from. The hook token gets 401.
	s.Equal([]int{http.StatusUnauthorized, http.StatusServiceUnavailable}, []int{asHook, asServer})
}

func (s *ForwardedTokensSuite) TestAHookStreamSignedIsTakenWithoutAToken() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		map[string]string{signatureHeader: sign(s.hook(), "deploy-secret")})

	s.Equal(http.StatusOK, status)
}

func (s *ForwardedTokensSuite) TestAHookNobodyVouchedForIsRefused() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		map[string]string{signatureHeader: "not-a-signature"})

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAVouchIsNotBelievedOutsideProxyMode() {
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims())
	headers[auth.HookAppHeader] = s.customer

	status := s.send(s.router(auth.NoAuth), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	s.Equal(http.StatusUnauthorized, status)
}

func (s *ForwardedTokensSuite) TestAVouchIsNotBelievedWithoutForwardedClients() {
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, s.hookClaims())
	headers[auth.HookAppHeader] = s.customer

	status := s.send(s.serve(auth.Proxy, nil), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	s.Equal(http.StatusUnauthorized, status)
}

// refusedTokenLines are the lines the router logged about a hook token it refused.
func (s *ForwardedTokensSuite) refusedTokenLines() []string {
	var lines []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, `msg="refused the token of a hook and checked its signature instead"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// onlyRefusedTokenLine is the one line the router logged about a refused hook token.
func (s *ForwardedTokensSuite) onlyRefusedTokenLine() string {
	lines := s.refusedTokenLines()
	s.Require().Len(lines, 1, "not logged once: %v", lines)
	return lines[0]
}

func (s *ForwardedTokensSuite) TestARefusedHookTokenIsLoggedOnceAMinuteWithItsKeyId() {
	router := s.router(auth.Proxy)

	for range 2 {
		status := s.send(router, http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
			s.bearer("p9", suiteProxySigningKey, s.hookClaims()))
		s.Require().Equal(http.StatusUnauthorized, status)
	}

	line := s.onlyRefusedTokenLine()
	s.Contains(line, "level=WARN")
	s.Contains(line, "kid=p9")
	s.Contains(line, "route=/v1/chat/hooks/stream/{app}")
}

func (s *ForwardedTokensSuite) TestARefusedHookTokenIsLoggedWithItsKeyIdTrimmed() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer(" p9 ", suiteProxySigningKey, s.hookClaims()))
	s.Require().Equal(http.StatusUnauthorized, status)

	s.Contains(s.onlyRefusedTokenLine(), "kid=p9 ")
}

func (s *ForwardedTokensSuite) TestEachRouteLogsItsRefusedHookTokenOnceAMinute() {
	router := s.router(auth.Proxy)
	headers := s.bearer("p9", suiteProxySigningKey, s.hookClaims())

	s.send(router, http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)
	s.send(router, http.MethodPost, phone.CallHookPath+"/"+s.customer, `{"type":"call.created","call_cid":"agent:c-1"}`, headers)

	lines := s.refusedTokenLines()
	if s.Len(lines, 2, "one line per route: %v", lines) {
		s.Contains(lines[0], "route=/v1/chat/hooks/stream/{app}")
		s.Contains(lines[1], "route=/v1/phone/hooks/stream/{app}")
	}
}

func (s *ForwardedTokensSuite) TestARefusedHookTokenLineHoldsNeitherTheTokenNorItsClaims() {
	headers := s.bearer("p9", suiteProxySigningKey, s.hookClaims())
	token := strings.TrimPrefix(headers["Authorization"], "Bearer ")
	signature := token[strings.LastIndex(token, ".")+1:]

	s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	line := s.onlyRefusedTokenLine()
	s.NotContains(line, token)
	s.NotContains(line, signature)
	s.NotContains(line, s.customer)
	s.NotContains(line, "Authorization")
}

func (s *ForwardedTokensSuite) TestAKeyIdTheCallerPicksIsCutInTheLog() {
	long := strings.Repeat("k", 500)

	s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		s.bearer(long, suiteProxySigningKey, s.hookClaims()))

	s.Contains(s.onlyRefusedTokenLine(), "kid="+long[:200]+" ")
}

func (s *ForwardedTokensSuite) TestABearerThatIsNoTokenIsLoggedWithNoKeyId() {
	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		map[string]string{"Authorization": "Bearer not-a-token"})

	s.Equal(http.StatusUnauthorized, status)
	s.Contains(s.onlyRefusedTokenLine(), `kid=""`)
}

func (s *ForwardedTokensSuite) TestAHookTokenTheRouterTookIsNotLogged() {
	s.Equal(http.StatusOK, s.sendHook(s.hookClaims()))

	s.Empty(s.refusedTokenLines())
}

func (s *ForwardedTokensSuite) TestAHookWithNoTokenIsNotLoggedAsARefusedToken() {
	s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(),
		map[string]string{signatureHeader: "not-a-signature"})
	s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		map[string]string{signatureHeader: sign(s.hook(), "deploy-secret")})

	s.Empty(s.refusedTokenLines())
}

func (s *ForwardedTokensSuite) TestARefusedHookTokenLineNamesTheRequest() {
	headers := s.bearer("p9", suiteProxySigningKey, s.hookClaims())
	headers[RequestIDHeader] = "hook-request-7"

	s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	s.Contains(s.onlyRefusedTokenLine(), "request_id=hook-request-7")
}

func (s *ForwardedTokensSuite) TestAHookTokenWhoseAppIsNotANumberIsLogged() {
	claims := s.hookClaims()
	claims.AppID = "0" + s.customer

	status := s.send(s.router(auth.Proxy), http.MethodPost, chat.MessageHookPath, s.hook(),
		s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims))

	s.Equal(http.StatusUnauthorized, status)
	s.Contains(s.onlyRefusedTokenLine(), "kid="+suiteProxyKeyID+" ")
}

func (s *ForwardedTokensSuite) TestAHookTokenForAnotherAppThanThePathIsLogged() {
	claims := s.hookClaims()
	claims.AppID = strconv.FormatInt(s.app+1, 10)

	status := s.sendHook(claims)

	s.Equal(http.StatusUnauthorized, status)
	s.Contains(s.onlyRefusedTokenLine(), "route=/v1/chat/hooks/stream/{app}")
}

func (s *ForwardedTokensSuite) TestAHookTokenForTheDeploymentsOwnAppIsNotLogged() {
	claims := s.hookClaims()
	claims.AppID = "1"
	router := s.router(auth.Proxy)
	headers := s.bearer(suiteProxyKeyID, suiteProxySigningKey, claims)

	s.send(router, http.MethodPost, chat.MessageHookPath, s.hook(), headers)
	s.send(router, http.MethodPost, chat.MessageHookPath+"/"+s.customer, s.hook(), headers)

	s.Empty(s.refusedTokenLines())
}
