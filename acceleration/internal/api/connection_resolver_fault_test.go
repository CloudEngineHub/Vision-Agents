//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// pinGoneRevision points a connection at a revision of its connector that the store does not hold.
const pinGoneRevision = "UPDATE connector_connections SET definition_revision = 99 WHERE id = ?"

// TestAResolverFaultIsAnsweredAndStoredAsAFixedSentence: a validate whose resolver failed on the
// router's side (here the store holds no definition for the revision the connection reads) says
// so in a fixed sentence, in the answer and in the last validation GET shows. The store's own
// text goes to the request log with the request id.
func (s *ConnectionToolsSuite) TestAResolverFaultIsAnsweredAndStoredAsAFixedSentence() {
	id := s.connected(bearer.Name)
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		pinGoneRevision, id)
	s.Require().NoError(err)

	response := s.serverClient.raw(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
	read, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	var validation ConnectionValidation
	s.Require().NoError(json.Unmarshal(read, &validation), string(read))

	s.Equal(http.StatusOK, response.StatusCode, string(read))
	s.Equal(validationFailed, string(validation.Status))
	s.Equal(connectionFault, validation.Error)
	s.NotContains(string(read), "store:")
	got := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionConnected), got.Status)
	s.Require().NotNil(got.LastValidation)
	s.Equal(validationFailed, string(got.LastValidation.Status))
	s.Equal(connectionFault, got.LastValidation.Error)
	requestID := response.Header.Get(RequestIDHeader)
	served := func() string { return lineWith(s.logged, `msg="served a request"`, " request_id="+requestID) }
	s.Require().Eventually(func() bool { return served() != "" }, 5*time.Second, 20*time.Millisecond)
	s.Contains(served(), "no such connector definition", "the log keeps the cause")
}

// TestAConnectionThatNeedsAReconnectKeepsItsAnswer is the control for the fixed sentence: an
// OAuth connection on a revision a later one marked broken fails with the resolver's own
// sentence, which tells the person to reconnect. The text is what base d734ca0bb answered
// (probe: the validate of this connection).
func (s *ConnectionToolsSuite) TestAConnectionThatNeedsAReconnectKeepsItsAnswer() {
	connector := s.builtin(oauth2code.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.importedGrant(s.token, "chat:write"), nil))
	s.builtin(oauth2code.Name, 2, brokenFirst)

	validation := s.validate(id)

	s.Equal(validationFailed, string(validation.Status))
	s.Equal(`revision 1 of the connector "`+connector+`" is broken: reconnect the connection`, validation.Error)
}

// TestAProviderFailureKeepsTheProvidersWordsInTheAnswer is the control for the fixed sentence:
// what the provider answered to the listing is no router fault, so the validate says it as on base
// d734ca0bb (probe: the validate of this connection).
func (s *ConnectionToolsSuite) TestAProviderFailureKeepsTheProvidersWordsInTheAnswer() {
	id := s.connected(bearer.Name)
	s.answerMCP(http.StatusServiceUnavailable)

	validation := s.validate(id)

	s.Equal(validationFailed, string(validation.Status))
	said := `calling "initialize": rejected by transport: sending "initialize": Service Unavailable`
	s.Equal(said, validation.Error)
	s.Equal(said, s.get(id).LastValidation.Error)
}

// TestAResolverFaultDuringTheListingIsAnsweredAndStoredAsAFixedSentence: the transport gets
// the credential again for each request the source sends, and a store error there is the
// router's fault too, not the provider's: the answer and the last validation are the fixed
// sentence, and the request log keeps the cause. Base d734ca0bb answered that the provider could
// not be reached, since the request's error wraps the store's in a *url.Error.
func (s *ConnectionToolsSuite) TestAResolverFaultDuringTheListingIsAnsweredAndStoredAsAFixedSentence() {
	var id string
	var moved error
	mcpURL := s.mcpThatRunsOnce(func() {
		_, moved = s.store.GlobalDB().ExecContext(context.Background(),
			pinGoneRevision, id)
		s.dropCached(id)
	})
	id = s.connectionTo(s.connectorAt(mcpURL))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))

	response := s.serverClient.raw(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
	read, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	s.Require().NoError(moved)
	var validation ConnectionValidation
	s.Require().NoError(json.Unmarshal(read, &validation), string(read))

	s.Equal(validationFailed, string(validation.Status))
	s.Equal(connectionFault, validation.Error)
	got := s.get(id)
	s.Require().NotNil(got.LastValidation)
	s.Equal(connectionFault, got.LastValidation.Error)
	requestID := response.Header.Get(RequestIDHeader)
	served := func() string { return lineWith(s.logged, `msg="served a request"`, " request_id="+requestID) }
	s.Require().Eventually(func() bool { return served() != "" }, 5*time.Second, 20*time.Millisecond)
	s.Contains(served(), "no such connector definition", "the log keeps the cause")
}

// TestAReconnectTheListingRunsIntoKeepsItsAnswer is the control for the fixed sentence: a
// revision marked broken while the source lists the tools fails the transport's credential with
// a reconnect, which the caller can act on, so the validate answers as base d734ca0bb did
// (probe: this test on that base).
func (s *ConnectionToolsSuite) TestAReconnectTheListingRunsIntoKeepsItsAnswer() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	var mcpURL, id string
	seed := func(revision int, extra string) error {
		yaml := strings.Replace(s.manifest(connector, revision, oauth2code.Name, ""), s.provider.URL+fakeprovider.PathMCP, mcpURL, 1)
		return s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {Data: []byte(yaml + extra)}})
	}
	var broke error
	mcpURL = s.mcpThatRunsOnce(func() {
		broke = seed(2, brokenFirst)
		s.dropCached(id)
	})
	s.Require().NoError(seed(1, ""))
	id = s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.importedGrant(s.token, "chat:write"), nil))

	response := s.serverClient.raw(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
	read, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	s.Require().NoError(broke)
	var validation ConnectionValidation
	s.Require().NoError(json.Unmarshal(read, &validation), string(read))

	s.Equal(validationFailed, string(validation.Status))
	s.Equal(providerUnreachable, validation.Error)
	requestID := response.Header.Get(RequestIDHeader)
	served := func() string { return lineWith(s.logged, `msg="served a request"`, " request_id="+requestID) }
	s.Require().Eventually(func() bool { return served() != "" }, 5*time.Second, 20*time.Millisecond)
	s.Contains(served(), "is broken: reconnect the connection", "the transport's credential was refused with a reconnect")
}

// TestARefusedRenewalEndpointKeepsItsAnswer is the control for the fixed sentence: a renewal
// whose endpoint the egress policy refuses names that endpoint, which the app can correct in its
// connector, so the validate answers as base d734ca0bb did (probe: this test on that base).
func (s *ConnectionToolsSuite) TestARefusedRenewalEndpointKeepsItsAnswer() {
	connector := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	const refresh = "https://10.0.0.1/token"
	yaml := strings.Replace(s.manifest(connector, 1, oauth2code.Name, ""),
		"  mcp: ", "  refresh: "+refresh+"\n  mcp: ", 1)
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.withFakeClient(connector)
	id := s.connectionTo(connector)
	grant := s.importedGrant(s.token, "chat:write")
	grant["values"].(map[string]string)[oauth2code.SuppliedRefreshToken] = "a-refresh-token"
	grant["values"].(map[string]string)[oauth2code.SuppliedExpiresAt] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", grant, nil))

	validation := s.validate(id)

	s.Equal(validationFailed, string(validation.Status))
	said := `the endpoint "` + refresh + `" must be an https URL of a public host that has a DNS record`
	s.Equal(said, validation.Error)
	s.Equal(said, s.get(id).LastValidation.Error)
}

// mcpThatRunsOnce is an MCP endpoint in front of the fake's that runs then at the first request
// it is sent: after the transport resolved that request's credential, before the next one's.
func (s *ConnectionToolsSuite) mcpThatRunsOnce(then func()) string {
	target, err := url.Parse(s.provider.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = s.provider.Client().Transport
	var once sync.Once
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(then)
		proxy.ServeHTTP(w, r)
	}))
	s.T().Cleanup(server.Close)
	return server.URL + fakeprovider.PathMCP
}

// dropCached drops the resolver's cached credential of connection id, and nothing else: a
// refusal of a credential that had expired only drops the cache entry (Resolver.Invalidate).
func (s *ConnectionToolsSuite) dropCached(id string) {
	_ = s.resolver.Invalidate(context.Background(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id},
		core.AccessCredential{ExpiresAt: time.Unix(1, 0)}, core.Outcome{Kind: core.OutcomeInvalidGrant})
}
