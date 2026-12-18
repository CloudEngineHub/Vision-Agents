//go:build integration

package api

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"
	"gopkg.in/yaml.v3"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/apikey"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The sensitive-connector rule weighs a binding at its connector's latest revision and at its
// connection's revision, since a session opens the binding at the connection's revision.

// echoTool is an http tool that sends its text to the API, read-only when asked.
func echoTool(readOnly bool) core.HTTPTool {
	tool := core.HTTPTool{Name: "echo", Description: "Says the text back.", Method: http.MethodPost, Path: "/echo"}
	if readOnly {
		tool.Method, tool.ReadOnly = http.MethodGet, true
	}
	return tool
}

// httpConnector stores a custom connector whose revision 1 has tool as its only http tool, and a
// connection to it: the app's when user is empty, else that user's. It returns the connector, the
// connection and the digest of tool. An empty id creates a new connector.
func (r *RouterSuite) httpConnector(id string, tool core.HTTPTool, user string) (string, string, string) {
	if id == "" {
		id = "custom_r" + strings.ReplaceAll(r.utils.uuid(), "-", "")
	}
	_, err := r.store.ConnectorDefinitions.Revise(r.T().Context(), r.customerID(), httpManifest(id, tool))
	r.Require().NoError(err)
	digest, err := httpsource.ToolSchemaDigest(tool)
	r.Require().NoError(err)
	return id, r.storedConnection(id, apikey.Name, user), digest
}

// httpManifest is the manifest of connector id with tool as the one tool of its one source, http.
func httpManifest(id string, tool core.HTTPTool) core.Manifest {
	return core.Manifest{ID: id, Name: "CRM", Schemes: []string{apikey.Name}, Endpoints: map[string]string{core.SourceKindHTTP: "https://8.8.8.8/api"},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{tool}}}}
}

// switchedConnector is httpConnector with a revision 2 whose one source is mcp and only reads,
// so the connection stays on revision 1.
func (r *RouterSuite) switchedConnector(id string, first core.HTTPTool, user string) (string, string, string) {
	id, connection, digest := r.httpConnector(id, first, user)
	_, err := r.store.ConnectorDefinitions.Revise(r.T().Context(), r.customerID(), core.Manifest{ID: id, Name: "CRM",
		Schemes: []string{apikey.Name}, Endpoints: map[string]string{core.SourceKindMCP: "https://8.8.8.8/mcp"},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, Outbound: new(false)}}})
	r.Require().NoError(err)
	return id, connection, digest
}

// switchedBuiltin is switchedConnector as a built-in connector, whose revision 2 marks revision
// 1 broken when broken is true.
func (r *RouterSuite) switchedBuiltin(broken bool) (string, string, string) {
	id := "crm" + strings.ReplaceAll(r.utils.uuid(), "-", "")
	first := httpManifest(id, echoTool(false))
	first.Revision = 1
	r.seedBuiltin(first)
	connection := r.storedConnection(id, apikey.Name, "")
	later := core.Manifest{ID: id, Revision: 2, Name: "CRM", Schemes: []string{apikey.Name},
		Endpoints:   map[string]string{core.SourceKindMCP: "https://8.8.8.8/mcp"},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, Outbound: new(false)}}}
	if broken {
		later.BrokenRevisions = []core.BrokenRevisions{{Revisions: []int{1}, Reason: "reads the wrong path"}}
	}
	r.seedBuiltin(later)
	digest, err := httpsource.ToolSchemaDigest(echoTool(false))
	r.Require().NoError(err)
	return id, connection, digest
}

// seedBuiltin stores manifest as a built-in connector, as the seeder does.
func (r *RouterSuite) seedBuiltin(manifest core.Manifest) {
	raw, err := yaml.Marshal(manifest)
	r.Require().NoError(err)
	r.Require().NoError(r.store.ConnectorDefinitions.Seed(r.T().Context(), fstest.MapFS{manifest.ID + ".yaml": {Data: raw}}))
}

// echoBinding is a binding of alias to connector granting echo at digest, through connection
// when it is fixed.
func echoBinding(alias, connector, selection, connection, digest string) map[string]any {
	chosen := map[string]any{"type": selection}
	if connection != "" {
		chosen["connection_id"] = connection
	}
	return map[string]any{"name": alias, "connector_id": connector, "connection": chosen,
		"tools": []map[string]any{{"name": "echo", "schema_digest": digest}}}
}

// setConnection sets column of the connection with id to value.
func (r *RouterSuite) setConnection(id, column string, value any) {
	_, err := r.store.GlobalDB().NewUpdate().Model((*store.ConnectorConnection)(nil)).Set("? = ?", bun.Ident(column), value).
		Where("id = ?", id).Exec(r.T().Context())
	r.Require().NoError(err)
}

// storedEcho is echoBinding as a config row holds it. The binding is optional.
func storedEcho(alias, connector, selection, connection, digest string) store.ConnectorBinding {
	return store.ConnectorBinding{Name: alias, ConnectorID: connector,
		Connection: store.ConnectionBinding{Type: selection, ConnectionID: connection},
		Tools:      []store.ToolGrant{{Name: "echo", SchemaDigest: digest}}}
}

// storedInternal is sessionInternal as a config row holds it.
func storedInternal(alias string) store.ConnectorBinding {
	return store.ConnectorBinding{Name: alias, ConnectorID: internaltest.ID, Connection: store.ConnectionBinding{Type: "session"},
		Tools: []store.ToolGrant{{Name: "lookup"}}}
}

// atRevision1Refusal is the message that refuses "customers" beside "crm", when the connection of
// crm is on revision 1 of connector.
func atRevision1Refusal(connector string) string {
	return `connector binding "customers" binds "` + internaltest.ID + `", whose tools read private data, and connector ` +
		`binding "crm" (its connection uses revision 1 of "` + connector + `") can send data out with no person's ` +
		`approval: take them out of this config, or add to each binding's require_approval its tools that do not only read: "crm" echo`
}

// TestAFixedBindingIsWeighedAtTheRevisionItsConnectionIsOn: revision 1 of crm has a POST, and the
// latest revision has an mcp source that only reads. The fixed connection stays on revision 1. A
// config create and an update are refused, and a config stored anyway opens no session. Each
// answers with the status and code of a refusal at the latest revision.
func (s *SessionConnectorsSuite) TestAFixedBindingIsWeighedAtTheRevisionItsConnectionIsOn() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.setConnection(connection, "status", store.ConnectionConnected)
	crm := echoBinding("crm", connector, "fixed", connection, digest)
	latest, latestConnection, latestDigest := s.httpConnector("", echoTool(false), "")
	control, controlDetail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "latest-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
			sessionInternal("customers"), echoBinding("crm", latest, "fixed", latestConnection, latestDigest)}})
	s.Require().Equal(http.StatusBadRequest, control, controlDetail.Message)
	s.Require().Equal(`connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, and connector `+
		`binding "crm" can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "crm" echo`, controlDetail.Message, "a POST at the latest revision is refused as before")

	created, createdDetail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{sessionInternal("customers"), crm}})
	config := s.config(sessionInternal("customers"))
	updated, updatedDetail := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+config, map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{sessionInternal("customers"), crm}})
	s.storeBindings(config, storedInternal("customers"), storedEcho("crm", connector, "fixed", connection, digest))
	opened, openedDetail := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	for name, answer := range map[string]struct {
		status int
		detail ErrorDetail
	}{"create": {created, createdDetail}, "update": {updated, updatedDetail}} {
		s.Equal(control, answer.status, name)
		s.Equal(controlDetail.Code, answer.detail.Code, name)
		s.Equal(atRevision1Refusal(connector), answer.detail.Message, name)
	}
	s.Equal(http.StatusBadRequest, opened)
	s.Equal("invalid_request", openedDetail.Code)
	s.Equal(atRevision1Refusal(connector), openedDetail.Message)
}

// TestASessionBindingIsWeighedAtTheRevisionOfTheConnectionTheSessionOpens: a config write knows no
// connection for a session binding, so it stores the config. The session then opens the binding
// on the caller's connection on revision 1, whether the session names it or implies it, and
// refuses it.
func (s *SessionConnectorsSuite) TestASessionBindingIsWeighedAtTheRevisionOfTheConnectionTheSessionOpens() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), s.client.userID)
	// Only a connected connection is implied.
	s.setConnection(connection, "status", store.ConnectionConnected)

	config := s.config(sessionInternal("customers"), echoBinding("crm", connector, "session", "", digest))

	for name, chosen := range map[string]map[string]string{"named": {"crm": connection}, "implied": nil} {
		status, detail := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, chosen))

		s.Equal(http.StatusBadRequest, status, name)
		s.Equal("invalid_request", detail.Code, name)
		s.Equal(atRevision1Refusal(connector), detail.Message, name)
	}
}

// TestARevisionThatReadsAsTheLatestIsWeighedAtTheLatestAlone: revision 2 of crm differs from
// revision 1 only in a field the rule reads from the latest revision, so a fixed connection on
// revision 1 is weighed at revision 2, where echo only reads. The config is stored and its
// session opens, as before.
func (s *SessionConnectorsSuite) TestARevisionThatReadsAsTheLatestIsWeighedAtTheLatestAlone() {
	for name, field := range map[string]string{"read_only_tools": "read_only_tools: [echo]", "outbound": "outbound: false"} {
		s.Run(name, func() {
			s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
			connector := s.connector()
			connection, grant := s.connection(nil, connector)
			later, err := core.ParseManifest([]byte(strings.Replace(strings.Replace(s.manifest(), "custom_crm", connector, 1),
				"revision: 1", "revision: 2", 1) + "    " + field + "\n"))
			s.Require().NoError(err)
			_, err = s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), later)
			s.Require().NoError(err)
			stored, err := s.store.ConnectorConnections.Get(s.T().Context(), s.customerID(), connection)
			s.Require().NoError(err)
			s.Require().Equal(1, stored.DefinitionRevision)

			config := s.config(sessionInternal("customers"), s.binding("crm", connector, "fixed", connection, grant))
			opened := s.client.createSession(s.session(config, nil))
			s.client.stopSession(opened.Id)

			s.Equal(config, value(opened.ConfigId))
		})
	}
}

// TestABindingThatOnlyReadsAtItsConnectionsRevisionIsAccepted: the grant pins a digest, and
// revision 1's GET only reads at that digest, so the config is stored and its session opens.
func (s *SessionConnectorsSuite) TestABindingThatOnlyReadsAtItsConnectionsRevisionIsAccepted() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(true), "")

	config := s.config(sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest))
	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestAFailedReadOfTheConnectionAtTheSensitiveCheckRefusesTheSession: the check reads the
// connection first. If the check went on without that read, the open would read the connection again.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheConnectionAtTheSensitiveCheckRefusesTheSession() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	config := s.config(sessionInternal("customers"))
	s.storeBindings(config, storedInternal("customers"), storedEcho("crm", connector, "fixed", connection, digest))
	s.failQueriesAfter("id = '"+connection+"'", 0, 1)

	status, _ := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusInternalServerError, status)
}

// TestAFailedReadOfTheBrokenRevisionsAtTheSensitiveCheckRefusesTheSession: the check reads whether
// the connection's revision is marked broken, and a failed read refuses the session.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheBrokenRevisionsAtTheSensitiveCheckRefusesTheSession() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.setConnection(connection, "status", store.ConnectionConnected)
	config := s.config(sessionInternal("customers"))
	s.storeBindings(config, storedInternal("customers"), storedEcho("crm", connector, "fixed", connection, digest))
	s.failQueriesAfter("connector_broken_revisions", 0, 1)

	status, _ := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusInternalServerError, status)
}

// TestAFailedReadOfTheCallersConnectionsAtTheSensitiveCheckRefusesTheSession: the check first looks
// up the connection that a session binding implies. If the check went on without it, the open would
// look it up again.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheCallersConnectionsAtTheSensitiveCheckRefusesTheSession() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), s.client.userID)
	s.setConnection(connection, "status", store.ConnectionConnected)
	config := s.config(sessionInternal("customers"), echoBinding("crm", connector, "session", "", digest))
	s.failQueriesAfter("owner_id = '"+s.client.userID+"'", 0, 1)

	status, _ := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusInternalServerError, status)
}

// TestAConfigWriteWeighsAnOlderRevisionThatOnlyReadsAtTheLatestAsBefore: revision 1 of crm has an
// mcp source that sends nothing out, and the latest revision a POST. A config with a fixed
// connection on revision 1 is refused for the POST, as before, and names no revision.
func (s *SessionConnectorsSuite) TestAConfigWriteWeighsAnOlderRevisionThatOnlyReadsAtTheLatestAsBefore() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := "custom_r" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	_, err := s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), core.Manifest{ID: connector, Name: "CRM",
		Schemes: []string{apikey.Name}, Endpoints: map[string]string{core.SourceKindMCP: "https://8.8.8.8/mcp"},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, Outbound: new(false)}}})
	s.Require().NoError(err)
	connection := s.storedConnection(connector, apikey.Name, "")
	_, _, digest := s.httpConnector(connector, echoTool(false), "")

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
			sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", detail.Code)
	s.Equal(`connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, and connector `+
		`binding "crm" can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "crm" echo`, detail.Message)
}

// TestAConfigWriteWeighsOnlyAConnectionASessionWouldOpen: revision 1 of crm has a POST, and
// revision 2 only reads. A session opens only a connected connection on a revision that is not
// marked broken, so a config write weighs any other connection at the latest revision, as before.
func (s *SessionConnectorsSuite) TestAConfigWriteWeighsOnlyAConnectionASessionWouldOpen() {
	for name, c := range map[string]struct {
		status          string
		broken, refused bool
	}{
		"pending":               {status: store.ConnectionPending},
		"needs reauthorization": {status: store.ConnectionNeedsReauthorization},
		"disconnected":          {status: store.ConnectionDisconnected},
		"on a broken revision":  {status: store.ConnectionConnected, broken: true},
		"connected":             {status: store.ConnectionConnected, refused: true},
	} {
		s.Run(name, func() {
			s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
			connector, connection, digest := s.switchedBuiltin(c.broken)
			s.setConnection(connection, "status", c.status)

			status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
				"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
					sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest)}})

			if !c.refused {
				s.Equal(http.StatusCreated, status, detail.Message)
				return
			}
			s.Equal(http.StatusBadRequest, status)
			s.Equal(atRevision1Refusal(connector), detail.Message)
		})
	}
}

// TestAFailedReadOfTheConnectionAtTheSensitiveCheckFailsAConfigWrite: the config write's check
// reads the fixed connection, and a failed read fails the write, as a failed read of the latest
// definition does.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheConnectionAtTheSensitiveCheckFailsAConfigWrite() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.failQueriesAfter(`definition_revision", "cc"."status", "cc"."owner_type" FROM`, 0, 1)

	status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
			sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest)}})

	s.Equal(http.StatusInternalServerError, status)
}

// TestAConfigWriteWeighsAConnectionOnAnOlderRevisionWithOneReadOfTheLatestDefinition: the check has the
// latest definition already, so it reads it again for no connection. A read that would fail after
// the check's own reads never happens, and the write is refused for what the check found.
func (s *SessionConnectorsSuite) TestAConfigWriteWeighsAConnectionOnAnOlderRevisionWithOneReadOfTheLatestDefinition() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.setConnection(connection, "status", store.ConnectionConnected)
	s.failQueriesAfter(`FROM "connector_definitions" AS "cd"`, 5, 1)

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
			sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(atRevision1Refusal(connector), detail.Message)
}

// TestAFailedReadOfTheBrokenRevisionsAtTheSensitiveCheckFailsAConfigWrite: the config write's
// check reads whether the connection's revision is marked broken, and a failed read fails the
// write.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheBrokenRevisionsAtTheSensitiveCheckFailsAConfigWrite() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.setConnection(connection, "status", store.ConnectionConnected)
	s.failQueriesAfter("connector_broken_revisions", 0, 1)

	status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "stale-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{
			sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest)}})

	s.Equal(http.StatusInternalServerError, status)
}

// TestASessionOpensTheConnectionItsCheckRead: the open takes the connection the check read. So when
// a second read of that connection fails, the session still opens, without the binding whose
// connection is not connected.
func (s *SessionConnectorsSuite) TestASessionOpensTheConnectionItsCheckRead() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(true), "")
	config := s.config(sessionInternal("customers"), echoBinding("crm", connector, "fixed", connection, digest))
	s.failQueriesAfter("id = '"+connection+"'", 1, 1)

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestASessionOpensTheImpliedConnectionItsCheckRead: the open takes the connection the check
// implied. So when a second look-up of the caller's connections fails, the session still opens.
func (s *SessionConnectorsSuite) TestASessionOpensTheImpliedConnectionItsCheckRead() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector, connection, digest := s.switchedConnector("", echoTool(true), s.client.userID)
	s.setConnection(connection, "status", store.ConnectionConnected)
	config := s.config(sessionInternal("customers"), echoBinding("crm", connector, "session", "", digest))
	s.failQueriesAfter("owner_id = '"+s.client.userID+"'", 2, 1)

	status, body := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusCreated, status, string(body))
}

// TestABindingWithAnEmptyToolPatternsListOpensNoSessionBesideASensitiveConnector: a session offers
// every tool for an empty list, a POST among them.
func (s *SessionConnectorsSuite) TestABindingWithAnEmptyToolPatternsListOpensNoSessionBesideASensitiveConnector() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.customConnector(s.provider)
	empty := storedEcho("crm", connector, "fixed", s.storedConnection(connector, "bearer", ""), "")
	empty.Tools, empty.ToolPatterns = nil, &[]string{}
	config := s.config(sessionInternal("customers"))
	s.storeBindings(config, storedInternal("customers"), empty)

	status, detail := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, and connector `+
		`binding "crm" can send data out with no person's approval: take them out of this config, or add to each `+
		`binding's require_approval its tools that do not only read: "crm" *`, detail.Message)
}

// An import weighs a fixed binding at the revision of a connection the app already holds, since a
// page of changes can name one. It does not weigh a connection the app does not hold. It does not
// weigh the connection_id of a session binding either, since a session never opens it. A user's
// connection is not one a fixed binding opens, so it is not weighed.
func (s *DataMoveSuite) TestAChangedAgentIsWeighedAtTheRevisionItsConnectionIsOn() {
	s.useInternalApp()
	// Another app's connection to a connector of the same id, on revision 1.
	shared, elsewhere, _ := s.switchedConnector("", echoTool(false), "")
	s.setConnection(elsewhere, "status", store.ConnectionConnected)
	for name, c := range map[string]struct {
		selection, connection string
		deleted, refused      bool
		status, user          string
		owners                []string
	}{
		"a fixed binding": {selection: "fixed", refused: true},
		"a fixed binding, a latest revision that takes only apps":  {selection: "fixed", owners: []string{core.OwnerApp}, refused: true},
		"a fixed binding, a latest revision that takes only users": {selection: "fixed", owners: []string{core.OwnerUser}},
		"a fixed binding to a pending connection":                  {selection: "fixed", status: store.ConnectionPending},
		"a fixed binding to a user's connection":                   {selection: "fixed", user: "someone"},
		"a session binding naming the connection":                  {selection: "session"},
		"a fixed binding to a missing connection":                  {selection: "fixed", connection: store.NewID()},
		"a fixed binding to another app's":                         {selection: "fixed", connection: elsewhere},
		"a fixed binding to a deleted connection":                  {selection: "fixed", deleted: true},
	} {
		s.Run(name, func() {
			s.useInternalApp()
			connector, connection, digest := s.switchedConnector(shared, echoTool(false), c.user)
			s.setConnection(connection, "status", cmp.Or(c.status, store.ConnectionConnected))
			if c.owners != nil {
				_, err := s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), core.Manifest{ID: connector, Name: "CRM",
					Schemes: []string{apikey.Name}, Owners: c.owners, Endpoints: map[string]string{core.SourceKindMCP: "https://8.8.8.8/mcp"},
					ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, Outbound: new(false)}}})
				s.Require().NoError(err)
			}
			if c.connection != "" {
				connection = c.connection
			}
			if c.deleted {
				s.setConnection(connection, "deleted_at", time.Now())
			}
			agent := s.textAgent(map[string]any{"connectors": []map[string]any{sessionInternal("customers")}})
			changed := s.with(s.exportedAgent(agent.Id), map[string]any{
				"connectors": []map[string]any{sessionInternal("customers"), echoBinding("crm", connector, c.selection, connection, digest)}})
			line := dataLine{Change: &store.DataChange{Table: "agent_configs", Op: store.ChangeUpdate,
				Key: json.RawMessage(`{"id":"` + agent.Id + `"}`), Payload: changed}}

			status, failure := s.serverClient.failure(http.MethodPost, "/v1/data/import", ndjson([]dataLine{line}))

			var stored AgentConfig
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+agent.Id, nil, &stored))
			if !c.refused {
				s.Equal(http.StatusOK, status, failure)
				s.Len(*stored.Connectors, 2)
				return
			}
			s.Equal(http.StatusBadRequest, status)
			s.Equal(`the agent config with ID "`+agent.Id+`" cannot be imported: `+atRevision1Refusal(connector), failure)
			s.Len(*stored.Connectors, 1, "the refused change is not written")
		})
	}
}

// An empty tool_patterns list offers every tool to a session. An import that stores such a binding
// beside a sensitive connector is refused, unless require_approval holds every tool or the
// connector's source sends nothing out.
func (s *DataMoveSuite) TestAnImportedEmptyToolPatternsListIsWeighedAsEveryTool() {
	template := s.agentTemplate()
	quietID := "custom_q" + store.NewID()
	quiet := dataLine{Table: "connector_definitions", Row: json.RawMessage(`{"id": "` + quietID + `", "revision": 1,
		"name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": {"id": "` + quietID +
		`", "revision": 1, "name": "Acme", "schemes": ["api_key"], "endpoints": {"mcp": "https://8.8.8.8/mcp"},
		"sources": [{"kind": "mcp", "endpoint": "mcp", "outbound": false}]}}`)}
	for name, c := range map[string]struct {
		held    []string
		quiet   bool
		written bool
	}{
		"beside a sensitive connector":   {},
		"held by require_approval":       {held: []string{"*"}, written: true},
		"of a source that sends nothing": {quiet: true, written: true},
	} {
		s.Run(name, func() {
			s.useInternalApp()
			lines := []dataLine{}
			binding := sessionGitHub("code", false)
			binding["tool_patterns"], binding["tools"] = []string{}, []map[string]any{}
			if c.held != nil {
				binding["require_approval"] = c.held
			}
			if c.quiet {
				lines = append(lines, quiet)
				binding["connector_id"] = quietID
			}
			agent, id := s.importedAgent(template, map[string]any{"connectors": []map[string]any{sessionInternal("customers"), binding}})

			status, failure := s.serverClient.failure(http.MethodPost, "/v1/data/import", ndjson(append([]dataLine{agent}, lines...)))

			if c.written {
				s.Equal(http.StatusOK, status, failure)
				s.True(s.holds(id))
				return
			}
			s.Equal(http.StatusBadRequest, status)
			// This is github.yaml's list of read-only tools, which the refusal offers in place of the wildcard.
			s.True(strings.HasPrefix(failure, `the agent config with ID "`+id+`" cannot be imported: connector binding "customers" `+
				`binds "`+internaltest.ID+`", whose tools read private data, and connector binding "code" can send data out with `+
				`no person's approval: take them out of this config, or add to each binding's require_approval its tools `+
				`that do not only read: "code" *, or grant "code" only its read-only tools, by name: "get_me", `), failure)
			s.False(s.holds(id))
		})
	}
}

// TestAChildsBindingIsWeighedAtTheRevisionItsConnectionIsOn: the child's crm connection is on
// revision 1, whose POST sends out what the sensitive parent reads. Saving the parent with that
// child is refused, and for a parent stored anyway each delegation is refused.
func (s *ChildAgentsSuite) TestAChildsBindingIsWeighedAtTheRevisionItsConnectionIsOn() {
	s.useInternalApp()
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	s.setConnection(connection, "status", store.ConnectionConnected)
	child := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{
		echoBinding("crm", connector, "fixed", connection, digest)}})
	parent := s.agentWith("fanning/fanning-model", map[string]any{"connectors": []map[string]any{sessionInternal("customers")}})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "agent-" + s.utils.uuid(), "mode": "text", "llm": "fanning/fanning-model", "instructions": "be brief",
		"connectors": []map[string]any{sessionInternal("customers")},
		"agents":     []map[string]any{{"config": child.Name, "tool": "ask_a"}}})
	s.delegate(parent, map[string]AgentConfig{"ask_a": child})
	run := s.run(CreateRunRequest{ConfigId: parent.Id, Input: "review this"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `'s connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, and `+
		`connector binding "crm" (its connection uses revision 1 of "`+connector+`") of the agent `+strconv.Quote(child.Name)+
		` can send data out with no person's approval`)
	s.refusedAll(run)
	s.Contains(s.refusals(parent), strconv.Quote(parent.Name)+`'s connector binding "customers" binds "`+internaltest.ID+
		`", whose tools read private data, and connector binding "crm" (its connection uses revision 1 of "`+connector+
		`") of the agent `+strconv.Quote(child.Name)+" can send data out")
}

// TestAChildsBindingOnAConnectionThatIsNotConnectedIsWeighedAtTheLatestRevision: no session opens
// the child's pending connection, so saving the parent weighs crm at its latest revision, which
// only reads, and stores the parent, as before.
func (s *ChildAgentsSuite) TestAChildsBindingOnAConnectionThatIsNotConnectedIsWeighedAtTheLatestRevision() {
	s.useInternalApp()
	connector, connection, digest := s.switchedConnector("", echoTool(false), "")
	child := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{
		echoBinding("crm", connector, "fixed", connection, digest)}})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "agent-" + s.utils.uuid(), "mode": "text", "llm": "fanning/fanning-model", "instructions": "be brief",
		"connectors": []map[string]any{sessionInternal("customers")},
		"agents":     []map[string]any{{"config": child.Name, "tool": "ask_a"}}})

	s.Equal(http.StatusCreated, status, failure)
}

// A child's binding with an empty tool_patterns list offers every tool, so its delegation beside a
// sensitive parent is refused.
func (s *ChildAgentsSuite) TestADelegationIsRefusedWhenAChildGrantsEveryToolByAnEmptyList() {
	s.useInternalApp()
	parent := s.agentWith("fanning/fanning-model", map[string]any{"connectors": []map[string]any{sessionInternal("customers")}})
	writer := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{sessionGitHubGranting("code", "list_issues")}})
	s.change(writer.Id, func(config *store.AgentConfig) {
		config.Connectors[0].Tools, config.Connectors[0].ToolPatterns = nil, &[]string{}
	})
	s.delegate(parent, map[string]AgentConfig{"ask_a": writer})

	run := s.run(CreateRunRequest{ConfigId: parent.Id, Input: "review this"})

	s.refusedAll(run)
	s.Contains(s.refusals(parent), `and connector binding "code" of the agent `+strconv.Quote(writer.Name)+" can send data out")
}

// TestAConnectionsToolIsReadOnlyExactlyWhereTheRuleLetsAFixedBindingGrantIt: revision 2 lists
// lookup in read_only_tools, and the connection stays on revision 1, whose mcp source may send.
// When revision 1 differs only in that list, both read lookup at revision 2. When its endpoint
// differs too, both read it at revision 1.
func (s *ConfigsSuite) TestAConnectionsToolIsReadOnlyExactlyWhereTheRuleLetsAFixedBindingGrantIt() {
	s.useInternalApp()
	linear, err := s.store.ConnectorDefinitions.Latest(s.T().Context(), s.customerID(), "linear")
	s.Require().NoError(err)
	digest := strings.Repeat("d", 64)
	for name, c := range map[string]struct {
		endpoint string
		readOnly bool
	}{
		"a revision that reads as the latest": {"https://8.8.8.8/mcp", true},
		"a revision on another endpoint":      {"https://8.8.4.4/mcp", false},
	} {
		s.Run(name, func() {
			manifest := linear.Manifest
			manifest.ID = "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
			manifest.Endpoints = map[string]string{core.SourceKindMCP: c.endpoint}
			manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP}}
			_, err := s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), manifest)
			s.Require().NoError(err)
			connection := s.connectionTo(manifest.ID, "")
			s.setConnection(connection, "status", store.ConnectionConnected)
			s.Require().NoError(s.store.ConnectorConnections.SetTools(s.T().Context(), s.customerID(), connection,
				[]store.ConnectorTool{{Name: "lookup", InputSchema: map[string]any{"type": "object"}, SchemaDigest: digest}}, "digest", time.Now()))
			manifest.Endpoints = map[string]string{core.SourceKindMCP: "https://8.8.8.8/mcp"}
			manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, ReadOnlyTools: []string{"lookup"}}}
			_, err = s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), manifest)
			s.Require().NoError(err)

			readOnly := s.readOnlyTools(connection)
			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
				"name": "triage-" + s.utils.uuid(), "connectors": []map[string]any{sessionInternal("customers"), {
					"name": "tracker", "connector_id": manifest.ID, "connection": map[string]any{"type": "fixed", "connection_id": connection},
					"tools": []map[string]any{{"name": "lookup", "schema_digest": digest}}}}})

			s.Equal(map[string]bool{"lookup": c.readOnly}, readOnly)
			if c.readOnly {
				s.Equal(http.StatusCreated, status, failure)
				return
			}
			s.Equal(http.StatusBadRequest, status)
			s.Contains(failure, `(its connection uses revision 1 of "`+manifest.ID+`") can send data out`)
		})
	}
}

// TestAConnectionsToolIsReadOnlyAtItsOwnRevisionWhenThatRevisionHasAnHTTPSource: revision 2 has
// echo as a read-only http GET and an mcp source that may send. Revision 3 differs only in that
// source's outbound or read_only_tools, so it reads as the same connection, which stays on
// revision 2. The rule judges crm at revision 3 alone and allows it. The tools list judges an
// http revision at its own manifest, so echo is not read-only there, as before.
func (s *ConfigsSuite) TestAConnectionsToolIsReadOnlyAtItsOwnRevisionWhenThatRevisionHasAnHTTPSource() {
	for _, field := range []string{"outbound", "read_only_tools"} {
		s.Run(field, func() {
			s.useInternalApp()
			tool := echoTool(true)
			id, connection, digest := s.httpConnector("", tool, "")
			s.setConnection(connection, "status", store.ConnectionConnected)
			mcpSource := core.SourceRule{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP}
			for _, source := range []core.SourceRule{mcpSource, readOnlyBy(mcpSource, field)} {
				manifest := httpManifest(id, tool)
				manifest.Endpoints[core.SourceKindMCP] = "https://8.8.8.8/mcp"
				manifest.ToolSources = append(manifest.ToolSources, source)
				_, err := s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), manifest)
				s.Require().NoError(err)
			}
			s.setConnection(connection, "definition_revision", 2)
			s.Require().NoError(s.store.ConnectorConnections.SetTools(s.T().Context(), s.customerID(), connection,
				[]store.ConnectorTool{{Name: "echo", InputSchema: map[string]any{"type": "object"}, SchemaDigest: digest}}, "digest", time.Now()))

			readOnly := s.readOnlyTools(connection)
			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
				"name": "triage-" + s.utils.uuid(), "connectors": []map[string]any{sessionInternal("customers"),
					echoBinding("crm", id, store.ConnectionFixed, connection, digest)}})

			s.Equal(map[string]bool{"echo": false}, readOnly)
			s.Equal(http.StatusCreated, status, failure)
		})
	}
}

// readOnlyBy is source with its tools marked read-only by field: outbound false, or echo in
// read_only_tools.
func readOnlyBy(source core.SourceRule, field string) core.SourceRule {
	if field == "outbound" {
		source.Outbound = new(false)
	} else {
		source.ReadOnlyTools = []string{"echo"}
	}
	return source
}
