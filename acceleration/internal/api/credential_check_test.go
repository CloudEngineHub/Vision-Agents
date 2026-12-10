//go:build integration

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/ed25519header"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/standardwebhooks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// CredentialCheckSuite validates connections of the built-in channel connectors that take a
// bearer token, whose manifests name a read that checks it (endpoints.credential_check). They
// have no tool source, so before that read a validate sent nothing and took any token. Every
// connector client dials the suite's one server whatever the host, so nothing leaves the
// machine; the server answers each check with the status the test sets and notes the request.
type CredentialCheckSuite struct {
	RouterSuite
	server *httptest.Server

	mu     sync.Mutex
	status int
	// challenge is the WWW-Authenticate the server answers with, when set.
	challenge string
	got       []string
}

func TestCredentialCheckSuite(t *testing.T) {
	runSuite(t, new(CredentialCheckSuite))
}

func (s *CredentialCheckSuite) SetupSuite() {
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.got = append(s.got, r.Method+" "+r.Host+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if s.challenge != "" {
			w.Header().Set("WWW-Authenticate", s.challenge)
		}
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	s.T().Cleanup(s.server.Close)
	hmac, ed, standard := hmacheader.New(), ed25519header.New(), standardwebhooks.New()
	s.connectors = core.Registry{
		Schemes:   map[string]core.Scheme{bearer.Name: bearer.New()},
		Verifiers: map[string]core.Verifier{hmac.Name(): hmac, ed.Name(): ed, standard.Name(): standard},
	}
	listening := s.server.Listener.Addr().String()
	s.connectorHTTP = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, listening)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the suite's own server
	}}
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
}

func (s *CredentialCheckSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.challenge, s.got = http.StatusOK, "", nil
}

// checked is a channel connector with the request its check sends for token.
type checked struct {
	connector, input, value, sent string
}

// lines are the three channels, each with the GET its vendor page gives.
func (s *CredentialCheckSuite) lines() []checked {
	return []checked{
		{"whatsapp", "phone_number_id", "200000000000001", "GET graph.facebook.com/v25.0/200000000000001/whatsapp_business_profile"},
		{"telnyx", "phone_number", "+17735550002", "GET api.telnyx.com/v2/messaging_profiles"},
		{"linq", "phone_number", "+12025550100", "GET api.linqapp.com/api/partner/v3/phone_numbers"},
	}
}

// TestATokenTheProviderTakesIsConnected: the check goes to the provider's read with the token,
// once, and its 200 leaves the connection connected.
func (s *CredentialCheckSuite) TestATokenTheProviderTakesIsConnected() {
	for _, line := range s.lines() {
		id, token := s.connection(line)
		s.reset(http.StatusOK)

		validation := s.validate(id)

		s.Equal(validationConnected, string(validation.Status), line.connector)
		s.Empty(validation.Code, line.connector)
		s.Equal([]string{line.sent + " Bearer " + token}, s.requests(), line.connector)
	}
}

// TestATokenTheProviderRefusesIsRejected: a 401 to the check is the provider refusing the
// token, and so is a 400 with a Bearer challenge naming invalid_token (RFC 6750 section 3.1),
// as a token that expired may get. The connection needs a new one and the validate says so
// with the code the CLI deletes a just-made connection on. Meta, Telnyx and Linq each answer a
// made-up token 401.
func (s *CredentialCheckSuite) TestATokenTheProviderRefusesIsRejected() {
	for _, refusal := range []struct {
		status    int
		challenge string
	}{
		{http.StatusUnauthorized, ""},
		{http.StatusBadRequest, `Bearer error="invalid_token"`},
	} {
		status := refusal.status
		for _, line := range s.lines() {
			id, _ := s.connection(line)
			s.reset(status)
			s.challengeWith(refusal.challenge)

			validation := s.validate(id)

			s.Equal(validationNeedsReauthorization, string(validation.Status), "%s %d", line.connector, status)
			s.Equal(codeCredentialRejected, validation.Code, "%s %d", line.connector, status)
			s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.connectionStatus(id), "%s %d", line.connector, status)
		}
	}
}

// TestAnAnswerThatSaysNothingOfTheTokenLeavesItConnected: a 429 says to wait, a 503 is the
// provider's own fault, a bare 403 may be an edge's (Cloudflare fronts Telnyx and Linq), and a
// 400 or a 404 may be the read's (a moved path, a number the token cannot reach), so the
// validate fails and the connection stays connected.
func (s *CredentialCheckSuite) TestAnAnswerThatSaysNothingOfTheTokenLeavesItConnected() {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound,
		http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		for _, line := range s.lines() {
			id, _ := s.connection(line)
			s.reset(status)

			validation := s.validate(id)

			s.Equal(validationFailed, string(validation.Status), "%s %d", line.connector, status)
			s.NotEqual(codeCredentialRejected, validation.Code, "%s %d", line.connector, status)
			s.Equal("the provider sent the HTTP status "+strconv.Itoa(status)+" to the credential check", validation.Error,
				"%s %d", line.connector, status)
			s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionStatus(id), "%s %d", line.connector, status)
		}
	}
}

// connection makes an app-owned connection of line's connector with a fresh token, after the
// provider app its events are verified with, and returns its id and the token.
func (s *CredentialCheckSuite) connection(line checked) (string, string) {
	secret := "synthetic-secret-" + s.utils.uuid()
	switch line.connector {
	case "telnyx":
		public, _, err := ed25519.GenerateKey(rand.Reader)
		s.Require().NoError(err)
		secret = base64.StdEncoding.EncodeToString(public)
	case "linq":
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		secret = "whsec_" + base64.StdEncoding.EncodeToString(key)
	}
	app := strings.ReplaceAll(s.utils.uuid(), "-", "")
	status := s.serverClient.do(http.MethodPut, oauthClientPath(line.connector),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: secret}, nil)
	s.Require().Contains([]int{http.StatusCreated, http.StatusOK}, status, line.connector)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(line.connector, line.input, line.value), &created))
	token := "synthetic-token-" + s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		map[string]any{"expected_revision": created.Revision, "values": map[string]string{bearer.SuppliedToken: token}}, &created))
	return created.ID, token
}

func (s *CredentialCheckSuite) reset(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.challenge, s.got = status, "", nil
}

func (s *CredentialCheckSuite) challengeWith(challenge string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.challenge = challenge
}

func (s *CredentialCheckSuite) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

func (s *CredentialCheckSuite) validate(id string) ConnectionValidation {
	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, &validation))
	return validation
}

func (s *CredentialCheckSuite) connectionStatus(id string) ConnectionStatus {
	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, &connection))
	return connection.Status
}

// credentialCheckBlock is the endpoints block that names the credential check in raw, a
// manifest file, for a test that stores a revision from before it.
func credentialCheckBlock(t *testing.T, raw string) string {
	start := strings.Index(raw, "\nendpoints:\n")
	end := strings.Index(raw, "  credential_check: ")
	if start < 0 || end < start {
		t.Fatalf("no endpoints block naming credential_check")
	}
	return raw[start+1 : end+strings.Index(raw[end:], "\n")+1]
}
