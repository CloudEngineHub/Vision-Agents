//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// deviceSetupRefusal is what an end user's device is told when the agent config's connector
// bindings refuse its session.
const deviceSetupRefusal = "This agent's setup does not allow this session. " +
	"Your app's developer can see the reason by creating the session from the app's server."

// deviceAccountRefusal is what an end user's device is told when a required binding needs the
// user's own connection, and the user has none or has to connect it again.
const deviceAccountRefusal = "This agent uses an account you have not connected, or one you need to connect again. " +
	"Connect or reconnect the account, then start the session again."

// refusedAs is the status and the error body that client is answered request with.
func (s *SessionConnectorsSuite) refusedAs(client *testClient, method, path string, body any) (int, ErrorDetail) {
	status, payload := client.call(method, path, body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// sensitiveConfig is a config of the internal app that binds the internal connector beside a github binding,
// stored past the config writes' check, as one stored before the rule held was.
func (s *SessionConnectorsSuite) sensitiveConfig() string {
	config := s.config(sessionInternal("customers"))
	stored, err := s.store.AgentConfigs.Get(s.T().Context(), s.customerID(), config)
	s.Require().NoError(err)
	stored.Connectors = append(stored.Connectors, store.ConnectorBinding{Name: "code", ConnectorID: "github",
		Connection: store.ConnectionBinding{Type: "session"}, Tools: []store.ToolGrant{{Name: "create_issue"}}})
	s.Require().NoError(s.store.AgentConfigs.Update(s.T().Context(), &stored))
	return config
}

// TestADeviceRefusedByTheConfigsConnectorBindingsIsNotToldWhichBindings: each rule that refuses
// a session for what its config binds gives a device the same fixed sentence, with the status
// and code the full text has, and gives the app's backend the full text as before.
func (s *SessionConnectorsSuite) TestADeviceRefusedByTheConfigsConnectorBindingsIsNotToldWhichBindings() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.connector()
	mine, _ := s.connection(s.client, connector)
	appOwned, appsEcho := s.connection(nil, connector)
	fixed := s.config(s.binding("crm", connector, "fixed", appOwned, appsEcho))
	sensitive := s.sensitiveConfig()
	cases := []struct {
		name    string
		request CreateSessionRequest
		full    string
	}{
		{"a config that binds a sensitive connector beside one that sends data out", s.session(sensitive, nil),
			`session: connector binding "customers" binds "` + internaltest.ID + `", whose tools read private data, ` +
				`and connector binding "code" can send data out with no person's approval: take them out of this ` +
				`config, or add to each binding's require_approval its tools that do not only read: "code" create_issue`},
		{"a fixed binding given a connection of the caller's", s.session(fixed, map[string]string{"crm": mine}),
			`session: connector "crm" has the agent config's fixed connection, which a session cannot replace`},
		{"a connection for a binding the config does not have", s.session(fixed, map[string]string{"billing": mine}),
			`session: the agent config has no connector binding "billing" to choose a connection for`},
	}

	for _, refused := range cases {
		s.Run(refused.name, func() {
			serverStatus, server := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", refused.request)
			status, device := s.refusedAs(s.client, http.MethodPost, "/v1/agents/sessions", refused.request)

			s.Equal(http.StatusBadRequest, serverStatus)
			s.Equal(refused.full, server.Message)
			s.Equal(http.StatusBadRequest, status)
			s.Equal(deviceSetupRefusal, device.Message)
			s.Equal(server.Code, device.Code)
			s.Equal(server.Type, device.Type)
		})
	}
}

// TestACarriedOnChatTheConfigNowRefusesIsAnsweredAsANewSessionIs: a config that gained a
// required binding after a chat ended refuses the fork, the resume and the watch that carry the chat on,
// and each answers a device as createSession does and the backend with the full text.
func (s *SessionConnectorsSuite) TestACarriedOnChatTheConfigNowRefusesIsAnsweredAsANewSessionIs() {
	connector := s.connector()
	_, echo := s.connection(nil, connector)
	config := s.config()
	opened := s.client.createSession(s.session(config, nil))
	s.storedSelections(opened.Id)
	s.client.stopSession(opened.Id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config,
		map[string]any{"connectors": []map[string]any{s.binding("crm", connector, "session", "", echo, true)}}, nil))
	full := `session: required connector "crm" cannot be used: no_selection: ` +
		`the session named no connection for it in connector_bindings`
	routes := []struct {
		name, method, path string
		body               any
	}{
		{"a fork", http.MethodPost, "/v1/agents/sessions/" + opened.Id + "/fork", ForkSessionRequest{Messages: pointerTo(false)}},
		{"a resume", http.MethodPost, "/v1/agents/sessions/" + opened.Id + "/resume", ResumeSessionRequest{}},
		{"a watch", http.MethodGet, "/v1/agents/sessions/" + opened.Id + "/events", nil},
	}

	for _, route := range routes {
		s.Run(route.name, func() {
			_, device := s.refusedAs(s.client, route.method, route.path, route.body)
			serverStatus, server := s.refusedAs(s.serverClient.actingFor(s.client), route.method, route.path, route.body)

			s.Equal(deviceAccountRefusal, device.Message)
			s.Equal(http.StatusBadRequest, serverStatus)
			s.Equal(full, server.Message)
			s.Equal(server.Code, device.Code)
		})
	}
}

// TestASocketStartRefusedByTheConfigsConnectorBindingsIsAnsweredAsASessionIs: the start frame
// carries createSession's body, so its refusal frame says what createSession answers.
func (s *SessionConnectorsSuite) TestASocketStartRefusedByTheConfigsConnectorBindingsIsAnsweredAsASessionIs() {
	connector := s.connector()
	_, echo := s.connection(nil, connector)
	config := s.config(s.binding("crm", connector, "session", "", echo, true))
	start := map[string]any{"type": "start", "sample_rate": 24_000, "session": map[string]any{"config_id": config}}

	asDevice := s.client.opens("/v1/agents/socket")
	s.Require().NoError(asDevice.WriteJSON(start))
	device := s.await(asDevice, "error")
	asBackend := s.serverClient.actingFor(s.client).opens("/v1/agents/socket")
	s.Require().NoError(asBackend.WriteJSON(start))
	backend := s.await(asBackend, "error")

	s.Equal(deviceAccountRefusal, device["error"])
	s.Equal(`session: required connector "crm" cannot be used: no_selection: `+
		`the session named no connection for it in connector_bindings`, backend["error"])
}

// TestADeviceWhoseOwnAccountNeedsConnectingIsToldToConnectIt: a required binding refused because
// of the end user's own connection tells a device to connect or reconnect the account, without
// naming the binding, and gives the app's backend the full text as before. A fixed binding uses
// the app's connection, which the user cannot fix, so its refusal gives a device the setup sentence.
func (s *SessionConnectorsSuite) TestADeviceWhoseOwnAccountNeedsConnectingIsToldToConnectIt() {
	connector := s.connector()
	expired, echo := s.connection(s.client, connector)
	rejected, _ := s.connection(s.client, connector)
	disconnected, _ := s.connection(s.client, connector)
	appsDisconnected, _ := s.connection(nil, connector)
	required := s.config(s.binding("crm", connector, "session", "", echo, true))
	fixed := s.config(s.binding("crm", connector, "fixed", appsDisconnected, echo, true))
	setConnection := func(id, status, scheme string) {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET status = ?, auth_scheme = ? WHERE id = ?", status, scheme, id)
		s.Require().NoError(err)
	}
	// An OAuth connection is reconnected with a consent; a bearer one has its token saved again.
	setConnection(expired, store.ConnectionNeedsReauthorization, oauth2code.Name)
	setConnection(rejected, store.ConnectionNeedsReauthorization, bearer.Name)
	setConnection(disconnected, store.ConnectionDisconnected, bearer.Name)
	setConnection(appsDisconnected, store.ConnectionDisconnected, bearer.Name)
	cases := []struct {
		name    string
		request CreateSessionRequest
		device  string
		full    string
	}{
		// None of the caller's connections is connected, so none is implied either.
		{"no connection chosen", s.session(required, nil), deviceAccountRefusal,
			`session: required connector "crm" cannot be used: no_selection: ` +
				`the session named no connection for it in connector_bindings`},
		{"a connection whose consent expired", s.session(required, map[string]string{"crm": expired}), deviceAccountRefusal,
			`session: required connector "crm" cannot be used: needs_reauthorization: ` +
				`the provider no longer takes the connection's credential; reconnect it`},
		{"a connection whose token the provider rejected", s.session(required, map[string]string{"crm": rejected}), deviceAccountRefusal,
			`session: required connector "crm" cannot be used: credential_rejected: ` +
				`the provider rejected the connection's token or key, or the connector revision it was saved on is marked broken; ` +
				`save it again with PUT /v1/agents/connections/{id}/credentials`},
		{"a disconnected connection", s.session(required, map[string]string{"crm": disconnected}), deviceAccountRefusal,
			`session: required connector "crm" cannot be used: not_connected: the connection is not connected`},
		{"the app's disconnected connection on a fixed binding", s.session(fixed, nil), deviceSetupRefusal,
			`session: required connector "crm" cannot be used: not_connected: the connection is not connected`},
	}

	for _, refused := range cases {
		s.Run(refused.name, func() {
			serverStatus, server := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", refused.request)
			status, device := s.refusedAs(s.client, http.MethodPost, "/v1/agents/sessions", refused.request)

			s.Equal(http.StatusBadRequest, serverStatus)
			s.Equal(refused.full, server.Message)
			s.Equal(http.StatusBadRequest, status)
			s.Equal(refused.device, device.Message)
			s.Equal(server.Code, device.Code)
		})
	}
}

// TestADeviceStillReadsTheRefusalOfItsOwnConnectorSelections: choosing one binding's connection
// twice is a mistake in what the device sent, not in the config, so the device is told as before.
func (s *SessionConnectorsSuite) TestADeviceStillReadsTheRefusalOfItsOwnConnectorSelections() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	config := s.config(s.binding("crm", connector, "session", "", echo))
	twice := []SessionConnectorBinding{{Name: "crm", ConnectionId: mine}, {Name: "crm", ConnectionId: mine}}

	status, failure := s.client.failure(http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{ConfigId: &config, ConnectorBindings: &twice})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`session: connector "crm" is chosen twice`, failure)
}

// TestAToolNameClashIsHiddenFromADeviceOnlyWhenTheDeviceDidNotSendTheTool: a connector tool
// called what a worker's tool is names two tools the device never sent, so a device gets the
// setup sentence. One called what the device's own tool is keeps its text, since the device
// can rename its tool. The backend gets the full text in both.
func (s *SessionConnectorsSuite) TestAToolNameClashIsHiddenFromADeviceOnlyWhenTheDeviceDidNotSendTheTool() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	full := `session: the tool "crm__echo" is both a connector's and another of the session's`
	// A config offers the caller's and the workers' tools only when a tool group names them.
	grouped := func() string {
		config := s.config(s.binding("crm", connector, "session", "", echo))
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config,
			map[string]any{"tools": []map[string]any{{"name": "echoes", "tools": []string{"crm__echo"}}}}, nil))
		return config
	}
	own := s.session(grouped(), map[string]string{"crm": mine})
	own.Tools = &[]SessionTool{{Name: "crm__echo", Description: "the device's own echo", Parameters: &map[string]any{"type": "object"}}}
	hosted := grouped()
	// Sessions of this suite offer no worker's tools unless asked to, as cmd/router does.
	s.manager.HostTools(s.dispatch)
	s.T().Cleanup(func() { s.manager.HostTools(nil) })
	worker := s.serverClient.opens("/v1/dispatch")
	s.await(worker, "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], dispatch.EveryAgent,
		[]dispatch.Tool{{Name: "crm__echo", Description: "the worker's echo"}}, time.Minute))
	cases := []struct {
		name    string
		request CreateSessionRequest
		device  string
	}{
		{"a clash with a worker's tool", s.session(hosted, map[string]string{"crm": mine}), deviceSetupRefusal},
		{"a clash with the device's own tool", own, full},
	}

	for _, refused := range cases {
		s.Run(refused.name, func() {
			serverStatus, server := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", refused.request)
			status, device := s.refusedAs(s.client, http.MethodPost, "/v1/agents/sessions", refused.request)

			s.Equal(http.StatusBadRequest, serverStatus)
			s.Equal(full, server.Message)
			s.Equal(http.StatusBadRequest, status)
			s.Equal(refused.device, device.Message)
		})
	}
}
