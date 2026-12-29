package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// ProxyKindSuite runs a proxy-mode router and sends it HS256-signed JWTs shaped the way the
// hosted gateway forwards them. No Stream keys are configured, so an operation that gets past
// the server-side check answers 400 for want of them, and one stopped at the check answers 403.
type ProxyKindSuite struct {
	suite.Suite
	signingKey string
}

func TestProxyKindSuite(t *testing.T) {
	suite.Run(t, new(ProxyKindSuite))
}

// A proxy router without signing keys would answer every forwarded hook with a 401, so it refuses
// to start instead.
func TestAProxyServerNeedsSigningKeys(t *testing.T) {
	_, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		AuthMode:    auth.Proxy,
		Logger:      slog.New(slog.DiscardHandler),
	})

	require.EqualError(t, err, "api: proxy mode requires signing keys")
}

func TestAServerOutsideProxyModeNeedsNoSigningKeys(t *testing.T) {
	_, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		AuthMode:    auth.NoAuth,
		Logger:      slog.New(slog.DiscardHandler),
	})

	require.NoError(t, err)
}

func (s *ProxyKindSuite) SetupTest() {
	s.signingKey = "proxy-kind-test-signing-key-32-bytes!!"
}

func (s *ProxyKindSuite) router() *httptest.Server {
	keys, err := auth.ParseKeySet("k1:" + s.signingKey)
	s.Require().NoError(err)
	authenticator, err := auth.New(auth.Options{
		Mode:        auth.Proxy,
		SigningKeys: keys,
	})
	s.Require().NoError(err)
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Auth:        authenticator,
		AuthMode:    auth.Proxy,
		SigningKeys: keys,
		Logger:      slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	running := httptest.NewServer(server.Handler())
	s.T().Cleanup(running.Close)
	return running
}

// chatToken asks for a server-only operation with a proxy-signed JWT carrying the given kind.
func (s *ProxyKindSuite) chatToken(router *httptest.Server, kind auth.Kind, userID string) int {
	body, err := json.Marshal(map[string]string{"agent_id": "support-agent", "user_id": "someone-else"})
	s.Require().NoError(err)
	tok, err := auth.SignTokenHS256("k1", s.signingKey, auth.TokenClaims{
		Kind:           kind,
		UserID:         userID,
		OrganizationID: "7",
		AppID:          "42",
		IssuedAt:       time.Now(),
		ExpiresAt:      time.Now().Add(time.Minute),
	})
	s.Require().NoError(err)
	request, err := http.NewRequest(http.MethodPost, router.URL+"/v1/agents/chat-token", bytes.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+tok)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

func (s *ProxyKindSuite) TestOnlyServerKindReachesServerOnlyOperations() {
	router := s.router()

	s.Equal(http.StatusForbidden, s.chatToken(router, auth.KindGuest, "guest-visitor"), "a guest token must not reach a server-only operation")
	s.Equal(http.StatusForbidden, s.chatToken(router, auth.KindAuthenticated, "user-1"), "an end-user token must not reach a server-only operation")
	s.Equal(http.StatusForbidden, s.chatToken(router, auth.KindAnonymous, ""), "an anonymous token must not reach a server-only operation")
	s.Equal(http.StatusBadRequest, s.chatToken(router, auth.KindServer, ""), "a server token gets past the check")
	s.Equal(http.StatusBadRequest, s.chatToken(router, auth.KindServer, "user-1"), "a server token acting for a user also gets past the check")
}

// idleInspector is a router with nothing to route, which is all a server needs to start.
type idleInspector struct{}

func (idleInspector) Modality() routing.Modality                    { return routing.LLM }
func (idleInspector) Config() routing.ModalityConfig                { return routing.ModalityConfig{} }
func (idleInspector) Providers(context.Context) []routing.Candidate { return nil }
func (idleInspector) Resolve(context.Context, string, []string) ([]routing.Candidate, error) {
	return nil, nil
}
func (idleInspector) Meets(context.Context, string, string, string, options.DataPolicy) (bool, error) {
	return true, nil
}
func (idleInspector) InRegion(context.Context, string, string, []string) (bool, error) {
	return true, nil
}
