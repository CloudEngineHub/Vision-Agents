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
const deviceSetupRefusal = "the setup of the agent does not allow this session: " +
	"create the session from your backend to see the reason"

// deviceAccountRefusal is what an end user's device is told when a required binding needs the
// user's own connection, and the user has none or has to connect it again.
const deviceAccountRefusal = "the agent uses an account that is not connected or needs a new connection: " +
	"connect the account, then start the session again"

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
	slack := storedFixedBinding("inbox", "slack", s.storedConnection("slack", "oauth2_code", ""))
	slack.Required = false
	user := s.storedConnection("telnyx", "bearer", "user-"+s.utils.uuid())
	line := storedFixedBinding("sms", "telnyx", user)
	line.Required = false
	cases := []struct {
		name    string
		request CreateSessionRequest
		full    string
	}{
		{"a config that binds a sensitive connector beside one that sends data out", s.session(sensitive, nil),
			`connector binding "customers" binds "` + internaltest.ID + `", whose tools read private data, ` +
				`and connector binding "code" can send data out with no person's approval: take them out of this ` +
				`config, or add to each binding's require_approval its tools that do not only read: "code" create_issue`},
		{"a fixed binding given a connection of the caller's", s.session(fixed, map[string]string{"crm": mine}),
			`the connector binding "crm" has a fixed connection in the agent config: remove the binding from connector_bindings`},
		{"a connection for a binding the config does not have", s.session(fixed, map[string]string{"billing": mine}),
			`the agent config has no connector binding "billing"`},
		{"a fixed binding to a connector that takes only user connections", s.session(s.storedConfig(slack), nil),
			fixedSlackRefusal("inbox")},
		{"a fixed binding to a user's connection of a connector that takes only app connections",
			s.session(s.storedConfig(line), nil), ownerOfConnectionRefusal("sms", "telnyx")},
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
	full := `the required connector binding "crm" cannot be used (reason "no_selection") because ` +
		`connector_bindings of the session has no connection for it`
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
	s.Equal(`the required connector binding "crm" cannot be used (reason "no_selection") because `+
		`connector_bindings of the session has no connection for it`, backend["error"])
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
			`the required connector binding "crm" cannot be used (reason "no_selection") because ` +
				`connector_bindings of the session has no connection for it`},
		{"a connection whose consent expired", s.session(required, map[string]string{"crm": expired}), deviceAccountRefusal,
			`the required connector binding "crm" cannot be used (reason "needs_reauthorization") because ` +
				`the provider does not accept the credential of the connection now: reconnect the connection`},
		{"a connection whose token the provider rejected", s.session(required, map[string]string{"crm": rejected}), deviceAccountRefusal,
			`the required connector binding "crm" cannot be used (reason "credential_rejected") because ` +
				`the provider rejected the token or key of the connection, or the connector revision of the connection is marked as broken: ` +
				`save the credentials again with PUT /v1/agents/connections/{id}/credentials`},
		{"a disconnected connection", s.session(required, map[string]string{"crm": disconnected}), deviceAccountRefusal,
			`the required connector binding "crm" cannot be used (reason "not_connected") because the connection is not connected`},
		{"the app's disconnected connection on a fixed binding", s.session(fixed, nil), deviceSetupRefusal,
			`the required connector binding "crm" cannot be used (reason "not_connected") because the connection is not connected`},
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
	s.Equal(`the binding "crm" is in connector_bindings more than once`, failure)
}

// TestAToolNameClashIsHiddenFromADeviceOnlyWhenTheDeviceDidNotSendTheTool: a connector tool
// called what a worker's tool is names two tools the device never sent, so a device gets the
// setup sentence. One called what the device's own tool is keeps its text, since the device
// can rename its tool. The backend gets the full text in both.
func (s *SessionConnectorsSuite) TestAToolNameClashIsHiddenFromADeviceOnlyWhenTheDeviceDidNotSendTheTool() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	full := `the session has two tools with the name "crm__echo", and one of them is from a connector`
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

// storedConfig stores a config of the suite's app with binding as its only binding. It skips the
// check of a config write, as an older router did.
func (s *SessionConnectorsSuite) storedConfig(binding store.ConnectorBinding) string {
	config := s.config()
	s.storeBindings(config, binding)
	return config
}

// TestAnOptionalFixedBindingToSlackOpensNoSession catches one person's slack token shared with every
// session. The session is refused although the binding is optional, and the connection is kept.
func (s *SessionConnectorsSuite) TestAnOptionalFixedBindingToSlackOpensNoSession() {
	slack := s.storedConnection("slack", "oauth2_code", "")
	binding := storedFixedBinding("inbox", "slack", slack)
	binding.Required = false
	config := s.storedConfig(binding)

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", refused.Code)
	s.Equal(fixedSlackRefusal("inbox"), refused.Message)
	kept, err := s.store.ConnectorConnections.Get(s.T().Context(), s.customerID(), slack)
	s.Require().NoError(err)
	s.Equal(store.OwnerApp, kept.OwnerType)
}

// TestAnOptionalSessionBindingToAChannelOpensNoSession catches the opposite case: telnyx takes
// only app connections, so a stored session binding to it refuses the session.
func (s *SessionConnectorsSuite) TestAnOptionalSessionBindingToAChannelOpensNoSession() {
	config := s.storedConfig(storedSessionBinding("sms", "telnyx"))

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", refused.Code)
	s.Equal(userChannelRefusal("sms", "telnyx"), refused.Message)
}

// TestAFixedBindingToAUsersConnectionOfAChannelOpensNoSession catches a check of the type alone: telnyx
// does not take the binding's user connection, so the session is refused and the connection is kept.
func (s *SessionConnectorsSuite) TestAFixedBindingToAUsersConnectionOfAChannelOpensNoSession() {
	user := s.storedConnection("telnyx", "bearer", "user-"+s.utils.uuid())
	binding := storedFixedBinding("sms", "telnyx", user)
	binding.Required = false
	config := s.storedConfig(binding)

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", refused.Code)
	s.Equal(ownerOfConnectionRefusal("sms", "telnyx"), refused.Message)
	_, err := s.store.ConnectorConnections.Get(s.T().Context(), s.customerID(), user)
	s.NoError(err)
}

// TestAnAppConnectionSelectedForASlackSessionBindingLeavesTheBindingOut catches the fixed binding check
// running for a session binding. The caller picked the wrong connection, so only the binding is left out.
func (s *SessionConnectorsSuite) TestAnAppConnectionSelectedForASlackSessionBindingLeavesTheBindingOut() {
	slack := s.storedConnection("slack", "oauth2_code", "")
	binding := storedSessionBinding("inbox", "slack")
	binding.Required = false
	config := s.storedConfig(binding)

	for name, caller := range map[string]*testClient{"a backend": s.serverClient.actingFor(s.client), "a device": s.client} {
		s.Run(name, func() {
			opened := caller.createSession(s.session(config, map[string]string{"inbox": slack}))
			left := s.await(caller.opens("/v1/agents/sessions/"+opened.Id+"/events"), "connector_unavailable")
			caller.stopSession(opened.Id)

			s.Equal("inbox", left["name"])
			s.Equal("connection_unavailable", left["reason"])
		})
	}
}

// TestAnOptionalFixedBindingToGitHubStillOpensTheSession is the control: github takes app connections,
// so the session opens without the unconnected binding. It catches a check of every fixed binding.
func (s *SessionConnectorsSuite) TestAnOptionalFixedBindingToGitHubStillOpensTheSession() {
	binding := storedFixedBinding("code", "github", s.storedConnection("github", "oauth2_code", ""))
	binding.Required = false
	config := s.storedConfig(binding)

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// ownerOfConnectionRefusal is the message for a fixed binding named alias to a connector that takes
// only app connections, when the binding's connection is a user's.
func ownerOfConnectionRefusal(alias, connector string) string {
	return `the connector with ID "` + connector + `" takes only connections with owner.type "app": ` +
		`set connection.connection_id of the connector binding "` + alias + `" to an app connection`
}

// TestASessionOpenReadsTheLatestDefinitionOfABindingOnce: the sensitive and owner checks share one
// read, so a failed second read of github's definition leaves the session open.
func (s *SessionConnectorsSuite) TestASessionOpenReadsTheLatestDefinitionOfABindingOnce() {
	binding := storedFixedBinding("code", "github", s.storedConnection("github", "oauth2_code", ""))
	binding.Required = false
	config := s.storedConfig(binding)
	s.failQueriesAfter("id = 'github'", 1, 1)

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestAConfigThatBindsOneConnectorTwiceReadsItsDefinitionOnce: a config that binds one connector
// under two aliases reads its definition once, so a failed second read leaves the session open.
func (s *SessionConnectorsSuite) TestAConfigThatBindsOneConnectorTwiceReadsItsDefinitionOnce() {
	connection := s.storedConnection("github", "oauth2_code", "")
	first := storedFixedBinding("code", "github", connection)
	first.Required = false
	second := storedFixedBinding("code2", "github", connection)
	second.Required = false
	config := s.config()
	s.storeBindings(config, first, second)
	s.failQueriesAfter("id = 'github'", 1, 1)

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestAFixedBindingWhoseConnectionAForcedDeleteRemovedStillOpensTheSession: a forced delete keeps the
// binding on purpose, so the session opens without it.
func (s *SessionConnectorsSuite) TestAFixedBindingWhoseConnectionAForcedDeleteRemovedStillOpensTheSession() {
	connector := s.connector()
	appOwned, echo := s.connection(nil, connector)
	config := s.config(s.binding("crm", connector, "fixed", appOwned, echo))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+appOwned+"?force=true", nil, nil))

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestABindingWhoseConnectorAForcedDeleteRemovedStillOpensTheSession: a forced delete of a custom
// connector leaves its bindings, so the session opens without them.
func (s *SessionConnectorsSuite) TestABindingWhoseConnectorAForcedDeleteRemovedStillOpensTheSession() {
	connector := s.connector()
	appOwned, echo := s.connection(nil, connector)
	config := s.config(s.binding("crm", connector, "fixed", appOwned, echo))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"?force=true", nil, nil))

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestAFixedBindingToSlackAfterAnotherBindingOpensNoSession catches an owner check that stops at
// the first binding. The github binding before it is fine.
func (s *SessionConnectorsSuite) TestAFixedBindingToSlackAfterAnotherBindingOpensNoSession() {
	github := storedFixedBinding("code", "github", s.storedConnection("github", "oauth2_code", ""))
	github.Required = false
	// Slack is sensitive, so a github tool grant would refuse the session before the owner check runs.
	github.Tools = []store.ToolGrant{}
	slack := storedFixedBinding("inbox", "slack", s.storedConnection("slack", "oauth2_code", ""))
	slack.Required = false
	config := s.config()
	s.storeBindings(config, github, slack)

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(fixedSlackRefusal("inbox"), refused.Message)
}

// TestAUsersConnectionInTheSecondFixedBindingOpensNoSession catches a connection owner check that
// stops at the first binding. The github binding before it is fine.
func (s *SessionConnectorsSuite) TestAUsersConnectionInTheSecondFixedBindingOpensNoSession() {
	github := storedFixedBinding("code", "github", s.storedConnection("github", "oauth2_code", ""))
	github.Required = false
	user := s.storedConnection("telnyx", "bearer", "user-"+s.utils.uuid())
	line := storedFixedBinding("sms", "telnyx", user)
	line.Required = false
	config := s.config()
	s.storeBindings(config, github, line)

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ownerOfConnectionRefusal("sms", "telnyx"), refused.Message)
}

// TestAFixedBindingToAUsersConnectionOfGitHubStillOpensTheSession is the control: github takes both
// owners, so the session opens without the binding. It catches a refusal of every user connection.
func (s *SessionConnectorsSuite) TestAFixedBindingToAUsersConnectionOfGitHubStillOpensTheSession() {
	binding := storedFixedBinding("code", "github", s.storedConnection("github", "oauth2_code", "user-"+s.utils.uuid()))
	binding.Required = false
	config := s.storedConfig(binding)

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}

// TestAFailedReadOfTheLatestDefinitionRefusesTheSession catches an owner check that fails open:
// a session that skipped the binding would run with one person's Slack token.
func (s *SessionConnectorsSuite) TestAFailedReadOfTheLatestDefinitionRefusesTheSession() {
	binding := storedFixedBinding("inbox", "slack", s.storedConnection("slack", "oauth2_code", ""))
	binding.Required = false
	config := s.storedConfig(binding)
	s.failQueriesAfter("id = 'slack'", 0, 1)

	status, _ := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusInternalServerError, status)
}

// TestAFailedReadOfAFixedBindingsConnectionRefusesTheSession catches an owner check that fails
// open: a session that skipped the binding would not know whose connection it holds.
func (s *SessionConnectorsSuite) TestAFailedReadOfAFixedBindingsConnectionRefusesTheSession() {
	user := s.storedConnection("telnyx", "bearer", "user-"+s.utils.uuid())
	binding := storedFixedBinding("sms", "telnyx", user)
	binding.Required = false
	config := s.storedConfig(binding)
	s.failQueriesAfter("id = '"+user+"'", 0, 1)

	status, _ := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions", s.session(config, nil))

	s.Equal(http.StatusInternalServerError, status)
}

// TestABindingWhoseConnectorIsGoneDoesNotCountBesideASensitiveOne catches a removed connector read as
// an empty manifest, whose sandbox binding would then count as sending data out beside slack.
func (s *SessionConnectorsSuite) TestABindingWhoseConnectorIsGoneDoesNotCountBesideASensitiveOne() {
	slack := storedSessionBinding("inbox", "slack")
	slack.Tools = []store.ToolGrant{{Name: slackReadTool}}
	connector := s.connector()
	appOwned, _ := s.connection(nil, connector)
	gone := storedFixedBinding("crm", connector, appOwned)
	gone.Required = false
	// A sandbox binding sends data out whatever its connector's manifest says.
	gone.Sandbox = true
	config := s.config()
	s.storeBindings(config, slack, gone)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"?force=true", nil, nil))

	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)

	s.Equal(config, value(opened.ConfigId))
}
