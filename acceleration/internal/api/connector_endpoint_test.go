//go:build integration

package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectorEndpointSuite is a custom MCP connector whose endpoint a new revision moves. The
// endpoints are https://8.8.8.8/<path>, a public IP literal the create's own check takes
// without resolving anything, and every connector client dials the suite's one server
// whatever the address, so nothing leaves the machine.
type ConnectorEndpointSuite struct {
	RouterSuite
	server *httptest.Server
	// counted is how many requests reached /counted, an MCP server like /mcp.
	counted atomic.Int64
}

func TestConnectorEndpointSuite(t *testing.T) {
	runSuite(t, new(ConnectorEndpointSuite))
}

// SetupSuite serves these paths: /mcp, /moved and /counted are MCP servers. /lists-nothing answers initialize and nothing else.
// /needs-key asks for a credential. Every other path is a web server that is no MCP server.
func (s *ConnectorEndpointSuite) SetupSuite() {
	tools := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "crm", Version: "1"}, nil)
	tools.AddTool(&sdkmcp.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			return &sdkmcp.CallToolResult{}, nil
		})
	answering := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return tools },
		// The suite's server listens on loopback and is dialed as 8.8.8.8, which go-sdk's DNS
		// rebinding protection answers 403.
		&sdkmcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp", "/moved":
			answering.ServeHTTP(w, r)
		case "/counted":
			s.counted.Add(1)
			answering.ServeHTTP(w, r)
		case "/lists-nothing":
			// Answers initialize as an MCP server (MCP 2025-11-25, Lifecycle, «Initialization»)
			// and fails every other request, server/discover before it included.
			var call struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					ProtocolVersion string `json:"protocolVersion"`
				} `json:"params"`
			}
			if json.NewDecoder(r.Body).Decode(&call) != nil || call.Method != "initialize" {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": map[string]any{
				"protocolVersion": call.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "crm", "version": "1"},
			}})
		case "/busy":
			http.Error(w, "busy", http.StatusServiceUnavailable)
		case "/throttled":
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "/hangs-up":
			// Closes the connection before any answer, as a server that restarts does.
			connection, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = connection.Close()
			}
		case "/refuses-then-hangs-up":
			// Refuses whatever comes before initialize, then closes the connection on it, as a
			// server that restarts between two requests does.
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"initialize"`) {
				http.Error(w, "no", http.StatusMethodNotAllowed)
				return
			}
			connection, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = connection.Close()
			}
		case "/never-answers":
			// Holds the request until the client gives up on it.
			select {
			case <-r.Context().Done():
			case <-time.After(time.Minute):
			}
		case "/needs-key":
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
		default:
			// What https://example.com/not-mcp answered the audit's initialize.
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		}
	}))
	s.T().Cleanup(s.server.Close)
	s.connectors = core.Registry{
		Schemes:     map[string]core.Scheme{bearer.Name: bearer.New(), none.Name: none.New()},
		ToolSources: map[string]core.ToolSource{mcp.Kind: mcp.New()},
	}
	listening := s.server.Listener.Addr().String()
	s.connectorHTTP = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, listening)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the suite's own server
	}}
	s.RouterSuite.SetupSuite()
}

func (s *ConnectorEndpointSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// TestANewEndpointThatIsNoMCPServerIsRefusedAndTheRevisionStays: moving the endpoint to a URL
// that answers initialize with 405 is refused before a revision is stored, so no connection
// can be moved onto it, and the answer names the URL and none of what failed.
func (s *ConnectorEndpointSuite) TestANewEndpointThatIsNoMCPServerIsRefusedAndTheRevisionStays() {
	id := s.connector("https://8.8.8.8/mcp")

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", s.body(id, "https://8.8.8.8/not-mcp"))

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", answered.Error.Code)
	s.Equal(`the endpoint "https://8.8.8.8/not-mcp" did not answer as an MCP server, so the connector "`+id+`" was not changed: check the URL`,
		answered.Error.Message)
	s.Equal(1, s.revision(id))
}

// TestANewEndpointThatIsAnMCPServerIsStored is the control: a server that answers initialize
// and lists its tools takes the move, as the next revision.
func (s *ConnectorEndpointSuite) TestANewEndpointThatIsAnMCPServerIsStored() {
	id := s.connector("https://8.8.8.8/mcp")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, movedEndpoint), nil))

	s.Equal(2, s.revision(id))
}

// TestANewEndpointThatAsksForACredentialIsStored: the try sends none, and a server that
// answers 401 asks for one, which is what an MCP server behind a key or a sign-in answers.
func (s *ConnectorEndpointSuite) TestANewEndpointThatAsksForACredentialIsStored() {
	id := s.connector("https://8.8.8.8/mcp")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, "https://8.8.8.8/needs-key"), nil))

	s.Equal(2, s.revision(id))
}

// TestANewEndpointThatAnswersInitializeAsAnMCPServerIsStored: a server whose answer to
// initialize is an MCP server's is one, though it fails tools/list without a credential.
func (s *ConnectorEndpointSuite) TestANewEndpointThatAnswersInitializeAsAnMCPServerIsStored() {
	id := s.connector("https://8.8.8.8/mcp")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, "https://8.8.8.8/lists-nothing"), nil))

	s.Equal(2, s.revision(id))
}

// TestANewConnectorWhoseEndpointIsNoMCPServerIsRefusedAndNotStored: a first revision is tried
// as a moved endpoint is, so a URL that answers initialize with 405 leaves no connector behind.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointIsNoMCPServerIsRefusedAndNotStored() {
	id := s.newID()

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", s.body(id, "https://8.8.8.8/not-mcp"))

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", answered.Error.Code)
	s.Equal(`the endpoint "https://8.8.8.8/not-mcp" did not answer as an MCP server, so the connector "`+id+`" was not created: check the URL`,
		answered.Error.Message)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// TestANewConnectorWhoseEndpointAsksForACredentialIsStored: a first revision at a server that
// answers 401 is taken, as a moved endpoint is.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointAsksForACredentialIsStored() {
	id := s.connector("https://8.8.8.8/needs-key")

	s.Equal(1, s.revision(id))
}

// TestANewConnectorWhoseEndpointAnswersInitializeAsAnMCPServerIsStored: a first revision at a
// server whose answer to initialize is an MCP server's is taken, as a moved endpoint is.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointAnswersInitializeAsAnMCPServerIsStored() {
	id := s.connector("https://8.8.8.8/lists-nothing")

	s.Equal(1, s.revision(id))
}

// TestANewConnectorWhoseEndpointAnswers503IsToldToTryAgain: a server that answers 5xx may
// answer as an MCP server later, so the refusal says to retry rather than to check the URL, and
// nothing is stored.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointAnswers503IsToldToTryAgain() {
	id := s.newID()

	status, answered := s.refused(s.body(id, "https://8.8.8.8/busy"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", answered.Code)
	s.Equal(`the endpoint "https://8.8.8.8/busy" answered 503, so the connector "`+id+`" was not created: try again`, answered.Message)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// TestAMovedEndpointThatAnswers429IsToldToTryAgain: the update path gives the same answer.
func (s *ConnectorEndpointSuite) TestAMovedEndpointThatAnswers429IsToldToTryAgain() {
	id := s.connector("https://8.8.8.8/mcp")

	status, answered := s.refused(s.body(id, "https://8.8.8.8/throttled"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", answered.Code)
	s.Equal(`the endpoint "https://8.8.8.8/throttled" answered 429, so the connector "`+id+`" was not changed: try again`, answered.Message)
	s.Equal(1, s.revision(id))
}

// TestANewConnectorWhoseEndpointHangsUpIsToldToTryAgain: a connection closed before any answer
// is a server that may be restarting.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointHangsUpIsToldToTryAgain() {
	id := s.newID()

	status, answered := s.refused(s.body(id, "https://8.8.8.8/hangs-up"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", answered.Code)
	s.Equal(`the endpoint "https://8.8.8.8/hangs-up" closed the connection before it answered, so the connector "`+id+`" was not created: try again`,
		answered.Message)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// TestANewConnectorWhoseEndpointHangsUpAfterARefusalIsToldToTryAgain: the last thing the server
// did decides, so a hang-up after an earlier 405 is still a hang-up.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointHangsUpAfterARefusalIsToldToTryAgain() {
	id := s.newID()

	status, answered := s.refused(s.body(id, "https://8.8.8.8/refuses-then-hangs-up"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", answered.Code)
	s.Equal(`the endpoint "https://8.8.8.8/refuses-then-hangs-up" closed the connection before it answered, so the connector "`+id+`" was not created: try again`,
		answered.Message)
}

// TestANewConnectorWhoseEndpointNeverAnswersIsToldToTryAgain: the source's startup timeout (10 s)
// cuts the try, which says the server did not answer in time. It waits for that timeout.
func (s *ConnectorEndpointSuite) TestANewConnectorWhoseEndpointNeverAnswersIsToldToTryAgain() {
	id := s.newID()

	status, answered := s.refused(s.body(id, "https://8.8.8.8/never-answers"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", answered.Code)
	s.Equal(`the endpoint "https://8.8.8.8/never-answers" did not answer in time, so the connector "`+id+`" was not created: try again`,
		answered.Message)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// refused posts body and reads the error it is answered with.
func (s *ConnectorEndpointSuite) refused(body map[string]any) (int, ErrorDetail) {
	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// connector stores a custom MCP connector of the test's app at endpoint, as revision 1.
func (s *ConnectorEndpointSuite) connector(endpoint string) string {
	id := s.newID()
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, endpoint), nil))
	s.Require().Equal(1, s.revision(id))
	return id
}

func (s *ConnectorEndpointSuite) body(id, endpoint string) map[string]any {
	return map[string]any{"id": id, "name": "Our CRM", "endpoint": endpoint, "schemes": []string{bearer.Name}}
}

func (s *ConnectorEndpointSuite) revision(id string) int {
	var read Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, &read))
	return read.Revision
}

// This is the control for the update that leaves the endpoint out: sending the stored URL again changes nothing.
func (s *ConnectorEndpointSuite) TestAnUpdateThatSendsTheSameEndpointKeepsTheRevisionAndReachesNoServer() {
	id := s.connector(countedEndpoint)
	connection := s.connectionTo(id)
	reached := s.counted.Load()

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, countedEndpoint), &updated))

	s.Equal(1, updated.Revision)
	s.Equal(1, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
	s.Equal(reached, s.counted.Load(), "the endpoint did not change, so no server is tried")
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), s.definitionStatus(connection))
}

// TestAnUpdateWithoutTheEndpointThatChangesNothingKeepsTheRevisionAndReachesNoServer: the router
// never shows the endpoint, so an update that leaves it out reads as one that sends the stored URL.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointThatChangesNothingKeepsTheRevisionAndReachesNoServer() {
	id := s.connector(countedEndpoint)
	connection := s.connectionTo(id)
	reached := s.counted.Load()

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.withoutEndpoint(id), &updated))

	s.Equal(1, updated.Revision)
	s.Equal(1, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
	s.Equal(reached, s.counted.Load(), "the endpoint did not change, so no server is tried")
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), s.definitionStatus(connection))
}

// TestAnUpdateWithoutTheEndpointThatChangesTheDescriptionKeepsTheEndpointAndTheConnection: a new
// description is a new revision at the stored URL, and a connection does not read the description.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointThatChangesTheDescriptionKeepsTheEndpointAndTheConnection() {
	id := s.connector(countedEndpoint)
	connection := s.connectionTo(id)
	reached := s.counted.Load()
	sent := s.withoutEndpoint(id)
	sent["description"] = newDescription

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", sent, &updated))

	s.Equal(2, updated.Revision)
	s.Equal(newDescription, updated.Description)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
	s.Equal(reached, s.counted.Load(), "the endpoint did not change, so no server is tried")
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), s.definitionStatus(connection))
}

// A connection reads the name, so a name change outdates it whether or not the update sends the endpoint.
// The stored URL stays the same.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointThatChangesTheNameOutdatesAConnectionAsOneWithTheEndpointDoes() {
	resent, left := s.connector(countedEndpoint), s.connector(countedEndpoint)
	resentConnection, leftConnection := s.connectionTo(resent), s.connectionTo(left)
	withEndpoint, withoutEndpoint := s.body(resent, countedEndpoint), s.withoutEndpoint(left)
	withEndpoint["name"], withoutEndpoint["name"] = "Our new CRM", "Our new CRM"

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", withEndpoint, nil))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", withoutEndpoint, nil))

	s.Equal(2, s.revision(left))
	s.Equal(countedEndpoint, s.storedEndpoint(left))
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.definitionStatus(resentConnection))
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.definitionStatus(leftConnection))
}

// TestAnUpdateWithoutTheEndpointCanMarkEveryToolReadOnly: read_only needs an MCP connector. The
// stored endpoint makes the update an MCP one, as the same URL sent again does.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointCanMarkEveryToolReadOnly() {
	resent, left := s.updatedBoth(func(sent map[string]any) { sent["read_only"] = true })

	s.Equal(2, left.Revision)
	s.Equal([]ConnectorSource{{Kind: ConnectorSourceKind(mcp.Kind), ReadOnly: true}}, left.ToolSources)
	s.Equal(resent.ToolSources, left.ToolSources)
	s.Equal(countedEndpoint, s.storedEndpoint(left.ID))
}

// TestAnUpdateWithoutTheEndpointCanMarkSomeToolsReadOnly: read_only_tools needs an MCP connector
// too.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointCanMarkSomeToolsReadOnly() {
	resent, left := s.updatedBoth(func(sent map[string]any) { sent["read_only_tools"] = []string{"lookup"} })

	s.Equal(2, left.Revision)
	s.Equal([]ConnectorSource{{Kind: ConnectorSourceKind(mcp.Kind), ReadOnlyTools: []string{"lookup"}}}, left.ToolSources)
	s.Equal(resent.ToolSources, left.ToolSources)
	s.Equal(countedEndpoint, s.storedEndpoint(left.ID))
}

// check_changes compares the definition. An update without the endpoint has the same definition as one that
// sends the stored URL, so both get the same refusal.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointIsRefusedAChangeOutsideASyncAsOneWithItIs() {
	resent, left := s.connector(countedEndpoint), s.connector(countedEndpoint)
	changed := func(sent map[string]any) map[string]any {
		sent["description"], sent["check_changes"], sent["sync_hash"] = newDescription, true, fileHash
		return sent
	}

	resentStatus, resentAnswer := s.refused(changed(s.body(resent, countedEndpoint)))
	leftStatus, leftAnswer := s.refused(changed(s.withoutEndpoint(left)))

	s.Equal(http.StatusConflict, leftStatus)
	s.Equal(resentStatus, leftStatus)
	s.Equal(resentAnswer, leftAnswer)
	s.Equal(1, s.revision(left))
}

// A sync of the same definition stores its hash on the latest revision, with or without the endpoint in the update.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointStoresTheSyncHashAsOneWithItDoes() {
	resent, left := s.updatedBoth(func(sent map[string]any) { sent["sync_hash"] = fileHash })

	s.Equal(1, left.Revision)
	s.Equal(fileHash, left.SyncHash)
	s.Equal(resent.Revision, left.Revision)
	s.Equal(resent.SyncHash, left.SyncHash)
	s.Equal(countedEndpoint, s.storedEndpoint(left.ID))
}

// TestAnUpdateOfAnHTTPConnectorWithoutHTTPIsRefused: only an MCP connector keeps a URL that the
// update leaves out, so an http connector still needs http.
func (s *ConnectorEndpointSuite) TestAnUpdateOfAnHTTPConnectorWithoutHTTPIsRefused() {
	id := s.newID()
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.httpBody(id), nil))

	status, answered := s.refused(s.withoutEndpoint(id))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(neitherEndpointNorHTTP, answered)
	s.Equal(1, s.revision(id))
}

// TestAnMCPConnectorUpdatedWithHTTPBecomesAnHTTPConnector: an update that sends http does not
// get the stored endpoint, since a connector cannot have both.
func (s *ConnectorEndpointSuite) TestAnMCPConnectorUpdatedWithHTTPBecomesAnHTTPConnector() {
	id := s.connector(countedEndpoint)
	reached := s.counted.Load()

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.httpBody(id), &updated))

	s.Equal(2, updated.Revision)
	stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(map[string]string{core.SourceKindHTTP: "https://8.8.8.8/api"}, stored.Manifest.Endpoints)
	s.Equal(reached, s.counted.Load())
}

// A custom connector's ID must start with custom_. The pattern check refuses a built-in's ID
// before the router reads any stored endpoint.
func (s *ConnectorEndpointSuite) TestABuiltInIDWithoutAnEndpointIsRefusedByItsPattern() {
	status, answered := s.refused(s.withoutEndpoint("linear"))

	s.Equal(http.StatusBadRequest, status)
	pattern := "expected string to be custom_ then a lowercase letter, then up to 56 lowercase letters, digits or underscores"
	s.Equal(ErrorDetail{Message: "validation failed: " + pattern + " (body.id: linear)", Type: ErrorTypeInvalidRequest,
		Code: "validation_failed", DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{"id": pattern}}, answered)
}

// TestAnotherAppsConnectorIDWithoutAnEndpointIsRefusedAsANewOne: an app never gets the endpoint of
// another app's connector. For this app the ID names a new connector, and a new one needs an endpoint.
func (s *ConnectorEndpointSuite) TestAnotherAppsConnectorIDWithoutAnEndpointIsRefusedAsANewOne() {
	id := s.connector(countedEndpoint)
	s.useApp(s.data.createApp())

	status, answered := s.refused(s.withoutEndpoint(id))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(neitherEndpointNorHTTP, answered)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// TestAFailedReadOfTheStoredEndpointIsAFailureAndStoresNothing: without the stored endpoint the
// router cannot tell what the update means, so it stores nothing.
func (s *ConnectorEndpointSuite) TestAFailedReadOfTheStoredEndpointIsAFailureAndStoresNothing() {
	id := s.connector(countedEndpoint)
	sent := s.withoutEndpoint(id)
	sent["description"] = newDescription
	s.failFirstQueries(id, 1)

	status, answered := s.refused(sent)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("something went wrong", answered.Message)
	s.Equal(1, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithAnEmptyEndpointKeepsTheStoredOne: an empty endpoint is an endpoint not sent, so
// it keeps the stored URL as an update without the key does.
func (s *ConnectorEndpointSuite) TestAnUpdateWithAnEmptyEndpointKeepsTheStoredOne() {
	id := s.connector(countedEndpoint)
	reached := s.counted.Load()

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, ""), &updated))

	s.Equal(1, updated.Revision)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
	s.Equal(reached, s.counted.Load(), "the endpoint did not change, so no server is tried")
}

// TestAnUpdateWithoutTheEndpointWhoseStoredHostNameIsNoLongerPublicNamesNoHost: the caller did not
// send the stored URL and cannot read it, so the refusal names no part of it.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointWhoseStoredHostNameIsNoLongerPublicNamesNoHost() {
	s.refusesAStoredEndpointWithoutNamingIt("https://localhost/mcp/" + hiddenPath)
}

// TestAnUpdateWithoutTheEndpointWhoseStoredAddressIsNoLongerPublicNamesNoHost is the same for an
// IP address, which CheckPublicURL judges on another branch than a host name.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointWhoseStoredAddressIsNoLongerPublicNamesNoHost() {
	s.refusesAStoredEndpointWithoutNamingIt("https://127.0.0.1/mcp/" + hiddenPath)
}

func (s *ConnectorEndpointSuite) refusesAStoredEndpointWithoutNamingIt(endpoint string) {
	id := s.storedAt(endpoint)

	status, answered := s.refused(s.withoutEndpoint(id))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Message: `the stored endpoint of the connector with ID "` + id + `" has no public address now: ` +
		"send a new endpoint", Type: ErrorTypeInvalidRequest, Code: "invalid_request",
		DocURL:          "https://getstream.io/agents/docs/api/errors/#invalid_request",
		ExceptionFields: map[string]string{"endpoint": answered.Message}}, answered)
	s.Equal(endpoint, s.storedEndpoint(id))
}

// TestAFailedWriteOfAnUpdateWithoutTheEndpointIsAFailureAndStoresNothing: a store failure at the
// write is not a conflict, so the caller is not told to send the update again.
func (s *ConnectorEndpointSuite) TestAFailedWriteOfAnUpdateWithoutTheEndpointIsAFailureAndStoresNothing() {
	id := s.connector(countedEndpoint)
	s.failFirstQueries(insertDefinition, 1)

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("something went wrong", answered.Message)
	s.Equal(1, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointSentTwiceIsStoredOnce: the second request reads the connector
// before the first one is stored and writes after it. It says what the connector already says, so
// it is answered as on main.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointSentTwiceIsStoredOnce() {
	id := s.connector(countedEndpoint)
	first := s.writesBetween(id, s.describedWithoutEndpoint(id))

	var second Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.describedWithoutEndpoint(id), &second))

	s.Equal(http.StatusOK, *first)
	s.Equal(2, second.Revision)
	s.Equal(2, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointTriesNoServerWhenAnotherWriteMovesTheEndpoint: the kept endpoint is
// the stored one, so the router never tries it. Had it tried the old URL after another write moved
// the endpoint, its refusal would have shown that URL to a caller that never sent it.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointTriesNoServerWhenAnotherWriteMovesTheEndpoint() {
	id := s.storedAt("https://8.8.8.8/dead/" + hiddenPath)
	moved := s.writesBetween(id, s.body(id, countedEndpoint))
	sent := s.withoutEndpoint(id)
	sent["description"] = newDescription

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusOK, *moved)
	s.Equal(http.StatusConflict, status, string(payload))
	s.NotContains(string(payload), hiddenPath)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointAfterAnotherWriteMovedItIsAConflict: storing the update would move
// the endpoint back to the URL the update read, which the other write replaced.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterAnotherWriteMovedItIsAConflict() {
	id := s.connector(countedEndpoint)
	moved := s.writesBetween(id, s.body(id, movedEndpoint))

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusOK, *moved)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	s.Equal(2, s.revision(id))
	s.Equal(movedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointAfterAnotherWriteChangedTheDescriptionIsAConflict: the update was
// made from a revision that is no longer the latest, so it is refused even though the endpoint is
// the same.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterAnotherWriteChangedTheDescriptionIsAConflict() {
	id := s.connector(countedEndpoint)
	other := s.body(id, countedEndpoint)
	other["description"] = otherDescription
	described := s.writesBetween(id, other)

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusOK, *described)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	var stored Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, &stored))
	s.Equal(2, stored.Revision)
	s.Equal(otherDescription, stored.Description)
}

// TestAnUpdateWithoutTheEndpointAfterASyncOfTheSameDefinitionIsStored: a sync that changes nothing
// stores no revision, so the revision the update read is still the latest.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterASyncOfTheSameDefinitionIsStored() {
	id := s.connector(countedEndpoint)
	synced := s.body(id, countedEndpoint)
	synced["sync_hash"] = fileHash
	sync := s.writesBetween(id, synced)

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.describedWithoutEndpoint(id), &updated))

	s.Equal(http.StatusOK, *sync)
	s.Equal(2, updated.Revision)
	s.Equal(newDescription, updated.Description)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestASecondUpdateWithoutTheEndpointKeepsItToo: each update keeps the endpoint of the revision it
// read, the latest one, which is no longer revision 1 after the first update.
func (s *ConnectorEndpointSuite) TestASecondUpdateWithoutTheEndpointKeepsItToo() {
	id := s.connector(countedEndpoint)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.describedWithoutEndpoint(id), nil))
	sent := s.withoutEndpoint(id)
	sent["description"] = otherDescription

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", sent, &updated))

	s.Equal(3, updated.Revision)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointAfterADeleteIsAConflictAndTheConnectorStaysDeleted: storing the
// update would bring back a connector, and its URL, that another request deleted.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterADeleteIsAConflictAndTheConnectorStaysDeleted() {
	id := s.connector(countedEndpoint)
	deleted := new(int)
	s.between(id, func() {
		*deleted = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+id+"?force=true", nil, nil)
	})

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusNoContent, *deleted)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
}

// TestAnUpdateWithoutTheEndpointAfterADeleteAndANewCreateIsAConflict: a connector created again
// starts at revision 1, as the deleted one did. Its other endpoint tells it apart as well.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterADeleteAndANewCreateIsAConflict() {
	id := s.connector(countedEndpoint)
	deleted, created := new(int), new(int)
	s.between(id, func() {
		*deleted = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+id+"?force=true", nil, nil)
		*created = s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, movedEndpoint), nil)
	})

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusNoContent, *deleted)
	s.Equal(http.StatusOK, *created)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	s.Equal(1, s.revision(id))
	s.Equal(movedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointAfterADeleteAndANewCreateAtTheSameEndpointIsAConflict: the new
// connector is not the one the update read, even at the same URL and at the same revision number.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterADeleteAndANewCreateAtTheSameEndpointIsAConflict() {
	id := s.connector(countedEndpoint)
	deleted, created := new(int), new(int)
	s.between(id, func() {
		*deleted = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+id+"?force=true", nil, nil)
		*created = s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, countedEndpoint), nil)
	})

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusNoContent, *deleted)
	s.Equal(http.StatusOK, *created)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	s.Equal(1, s.revision(id))
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// TestAnUpdateWithoutTheEndpointAfterADeleteAndTwoNewWritesAtTheSameEndpointIsAConflict: the update
// read revision 2, and another connector of the same ID has reached revision 2 at the same URL
// since, so neither the number nor the endpoint tells the two apart.
func (s *ConnectorEndpointSuite) TestAnUpdateWithoutTheEndpointAfterADeleteAndTwoNewWritesAtTheSameEndpointIsAConflict() {
	id := s.connector(countedEndpoint)
	again := s.body(id, countedEndpoint)
	again["description"] = otherDescription
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", again, nil))
	deleted, created, updated := new(int), new(int), new(int)
	s.between(id, func() {
		*deleted = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+id+"?force=true", nil, nil)
		*created = s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.body(id, countedEndpoint), nil)
		*updated = s.serverClient.do(http.MethodPost, "/v1/agents/connectors", again, nil)
	})

	status, answered := s.refused(s.describedWithoutEndpoint(id))

	s.Equal(http.StatusNoContent, *deleted)
	s.Equal(http.StatusOK, *created)
	s.Equal(http.StatusOK, *updated)
	s.Equal(http.StatusConflict, status)
	s.Equal(changedDuringUpdate(id), answered)
	s.Equal(2, s.revision(id))
	var stored Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, &stored))
	s.Equal(otherDescription, stored.Description)
}

// TestAnUpdateThatSendsTheEndpointAfterAnotherWriteMovedItIsStored is the control for the
// conflicts above: an update that sends its endpoint is stored as on main, so the last write wins.
func (s *ConnectorEndpointSuite) TestAnUpdateThatSendsTheEndpointAfterAnotherWriteMovedItIsStored() {
	id := s.connector(countedEndpoint)
	moved := s.writesBetween(id, s.body(id, movedEndpoint))
	sent := s.body(id, countedEndpoint)
	sent["description"] = newDescription

	var updated Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", sent, &updated))

	s.Equal(http.StatusOK, *moved)
	s.Equal(3, updated.Revision)
	s.Equal(countedEndpoint, s.storedEndpoint(id))
}

// updatedBoth stores two connectors at countedEndpoint and applies the change func to the body of an update of each.
// The first update sends the endpoint again, the second leaves it out. It returns both answers.
func (s *ConnectorEndpointSuite) updatedBoth(change func(sent map[string]any)) (resent, left Connector) {
	withEndpoint, withoutEndpoint := s.body(s.connector(countedEndpoint), countedEndpoint), s.withoutEndpoint(s.connector(countedEndpoint))
	change(withEndpoint)
	change(withoutEndpoint)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", withEndpoint, &resent))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", withoutEndpoint, &left))
	return resent, left
}

// changedDuringUpdate is the answer to an update without the endpoint of id when another write
// changed or deleted the connector after the update read it.
func changedDuringUpdate(id string) ErrorDetail {
	return ErrorDetail{Message: `the connector with ID "` + id + `" changed during this update: ` +
		"get the connector and send the update again", Type: ErrorTypeConflict, Code: "conflict",
		DocURL: "https://getstream.io/agents/docs/api/errors/#conflict"}
}

// insertDefinition is the start of the query that stores a revision.
const insertDefinition = `INSERT INTO "connector_definitions"`

// newID is an ID no other test of the suite uses.
func (s *ConnectorEndpointSuite) newID() string {
	return "custom_e" + strings.ReplaceAll(s.utils.uuid(), "-", "")
}

// describedWithoutEndpoint is the body of an update of id that changes the description and
// leaves the endpoint out.
func (s *ConnectorEndpointSuite) describedWithoutEndpoint(id string) map[string]any {
	sent := s.withoutEndpoint(id)
	sent["description"] = newDescription
	return sent
}

// storedAt stores a connector at endpoint directly in the store, so the router neither checks nor
// tries the endpoint. It stands for a server or host that changed after the router stored it.
// It returns the connector's ID.
func (s *ConnectorEndpointSuite) storedAt(endpoint string) string {
	id := s.newID()
	manifest, err := core.CustomManifest(core.CustomConnector{ID: id, Name: "Our CRM", Endpoint: endpoint, Schemes: []string{bearer.Name}})
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// between runs write, which stands for another request, while an update of id waits between its
// read of the stored endpoint and its write. The hook runs it just before the second query that names id.
func (s *ConnectorEndpointSuite) between(id string, write func()) {
	s.hangUpOnQuery(id, write)
	s.failQueriesAfter(id, 1, 1)
}

// writesBetween runs another create or update of id with body, at the same point as between.
// It returns a pointer to the status of that request.
func (s *ConnectorEndpointSuite) writesBetween(id string, body map[string]any) *int {
	status := new(int)
	s.between(id, func() { *status = s.serverClient.do(http.MethodPost, "/v1/agents/connectors", body, nil) })
	return status
}

// neitherEndpointNorHTTP is the answer to a new custom connector that sets neither endpoint nor http.
var neitherEndpointNorHTTP = ErrorDetail{Message: "you must set exactly one of endpoint and http", Type: ErrorTypeInvalidRequest,
	Code: "invalid_request", DocURL: "https://getstream.io/agents/docs/api/errors/#invalid_request"}

// countedEndpoint is the suite's MCP server that counts the requests it gets.
const countedEndpoint = "https://8.8.8.8/counted"

// The values the tests below send and then look for in what the router stored or answered.
const (
	// movedEndpoint is the suite's MCP server at another path, where another write moves a connector.
	movedEndpoint = "https://8.8.8.8/moved"
	// hiddenPath is the part of a stored URL that no answer may show.
	hiddenPath       = "tok_hidden"
	newDescription   = "Looks up our customers."
	otherDescription = "Finds our customers."
	fileHash         = "sha256:abc"
)

// withoutEndpoint is the body of an update of id that leaves the endpoint out.
func (s *ConnectorEndpointSuite) withoutEndpoint(id string) map[string]any {
	sent := s.body(id, "")
	delete(sent, "endpoint")
	return sent
}

// httpBody is the body of an http connector id with one tool.
func (s *ConnectorEndpointSuite) httpBody(id string) map[string]any {
	return map[string]any{"id": id, "name": "Our CRM", "schemes": []string{bearer.Name}, "http": map[string]any{
		"base_url": "https://8.8.8.8/api",
		"tools":    []map[string]any{{"name": "lookup", "description": "Looks up a customer.", "method": "GET", "path": "/customers"}},
	}}
}

// connectionTo is a pending app-owned connection to the connector id, on its latest revision.
func (s *ConnectorEndpointSuite) connectionTo(id string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		withScheme(appOwned(id), bearer.Name), &created))
	return created.ID
}

func (s *ConnectorEndpointSuite) definitionStatus(connection string) ConnectionDefinitionStatus {
	var read Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+connection, nil, &read))
	return read.DefinitionStatus
}

// storedEndpoint is the MCP endpoint of the latest revision of id. No API answer shows it.
func (s *ConnectorEndpointSuite) storedEndpoint(id string) string {
	stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return stored.Manifest.Endpoints[core.SourceKindMCP]
}
