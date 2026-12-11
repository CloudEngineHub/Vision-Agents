//go:build integration

package api

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// What every write of a config (create, update, patch, sync) checks of a session binding: one
// to a channel connector is refused unless the config already stores it, and a sync warns about
// one that no user can sign in to.

// sessionBinding binds connector through the connection a session's end user picks, granting
// every tool: a binding that grants nothing is refused (toollessBindingRefusal).
func sessionBinding(alias, connector string) map[string]any {
	return map[string]any{
		"name": alias, "connector_id": connector,
		"connection":    map[string]any{"type": "session"},
		"tools":         []map[string]any{},
		"tool_patterns": []string{"*"},
		"required":      false,
	}
}

// userChannelRefusal is what a write of a session binding named alias to the channel connector
// is refused with.
func userChannelRefusal(alias, connector string) string {
	return `the connector binding "` + alias + `" is a user connection to the channel "` + connector + `": ` +
		`set connection.type to fixed and connection.connection_id to an app connection`
}

// storeBindings writes bindings into the stored config with that id, as a router from before a
// rule stored them: no endpoint writes them any more.
func (r *RouterSuite) storeBindings(id string, bindings ...store.ConnectorBinding) {
	ctx := context.Background()
	config, err := r.store.AgentConfigs.Get(ctx, r.customerID(), id)
	r.Require().NoError(err)
	config.Connectors = bindings
	r.Require().NoError(r.store.AgentConfigs.Update(ctx, &config))
}

// storedSessionBinding is sessionBinding as a config row holds it.
func storedSessionBinding(alias, connector string) store.ConnectorBinding {
	return store.ConnectorBinding{Name: alias, ConnectorID: connector, Tools: []store.ToolGrant{},
		Connection: store.ConnectionBinding{Type: string(AgentConnectorSelectionTypeSession)}}
}

// TestAUserConnectionToAChannelIsRefusedOnEveryWrite catches a channel bound per user, where
// no message ever reaches it: a channel answers on one account of the app. Each built-in
// channel is refused by create, update and patch, whichever registration its client lists.
func (s *ConfigsSuite) TestAUserConnectionToAChannelIsRefusedOnEveryWrite() {
	for _, connector := range []string{"whatsapp", "telnyx", "linq", "slack_bot"} {
		s.refusedEverywhere(sessionBinding("line", connector), userChannelRefusal("line", connector))
	}
}

// TestTheRefusalOfAUserConnectionToAChannelNamesTheField catches a refusal a form cannot show
// at the binding that caused it.
func (s *ConfigsSuite) TestTheRefusalOfAUserConnectionToAChannelNamesTheField() {
	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "support",
		"connectors": []map[string]any{sessionSlack("inbox"), sessionBinding("line", "whatsapp")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"connectors.1.connection.type": "a channel takes an app connection"}, answered.ExceptionFields)
}

// TestAUserConnectionToSlackIsKept is the control: slack's channel block reads signals and
// answers no message, so each user connecting their own Slack is what it is for. Defect caught:
// a rule that refuses every connector with a channel block.
func (s *ConfigsSuite) TestAUserConnectionToSlackIsKept() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}}, nil))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sessionSlack("mail")}}, nil))

	s.Equal("mail", value(s.read(created.Id).Connectors)[0].Name)
}

// TestAnAppConnectionToAChannelIsKept is the control: a fixed binding is how a channel is bound.
// Defect caught: a rule that refuses every binding to a channel.
func (s *ConfigsSuite) TestAnAppConnectionToAChannelIsKept() {
	line := fixedWhatsApp(s.appWhatsApp("1234567890"))
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{line}})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{line}}, nil))
	line["name"] = "support_line"
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{line}}, nil))

	s.Equal("support_line", value(s.read(created.Id).Connectors)[0].Name)
}

// TestAStoredUserConnectionToAChannelDoesNotRefuseAnUnrelatedSave catches a rule that locks a
// config stored before it: a save that leaves the binding as it is, or sends it again as it is
// stored, is kept, by an update and a patch alike.
func (s *ConfigsSuite) TestAStoredUserConnectionToAChannelDoesNotRefuseAnUnrelatedSave() {
	created := s.createConfig(map[string]any{"name": "support"})
	s.storeBindings(created.Id, storedSessionBinding("line", "whatsapp"))
	same := []map[string]any{sessionBinding("line", "whatsapp")}

	for _, write := range []struct {
		method string
		body   map[string]any
	}{
		{http.MethodPut, map[string]any{"name": "support", "instructions": "Be brief."}},
		{http.MethodPut, map[string]any{"name": "support", "connectors": same}},
		{http.MethodPatch, map[string]any{"instructions": "Be briefer."}},
		{http.MethodPatch, map[string]any{"connectors": same}},
	} {
		status, payload := s.serverClient.call(write.method, "/v1/agents/configs/"+created.Id, write.body)
		s.Equal(http.StatusOK, status, "%s %v: %s", write.method, write.body, payload)
	}
	s.Equal("whatsapp", value(s.read(created.Id).Connectors)[0].ConnectorId)
}

// TestAUserConnectionToAChannelAddedBesideAStoredOneIsRefused catches the stored binding letting
// through any other: one under a new name beside it, or the same name moved to another channel,
// is new and refused.
func (s *ConfigsSuite) TestAUserConnectionToAChannelAddedBesideAStoredOneIsRefused() {
	created := s.createConfig(map[string]any{"name": "support"})
	s.storeBindings(created.Id, storedSessionBinding("line", "whatsapp"))
	beside := []map[string]any{sessionBinding("line", "whatsapp"), sessionBinding("sms", "whatsapp")}
	moved := []map[string]any{sessionBinding("line", "telnyx")}

	for _, write := range []struct {
		method   string
		bindings []map[string]any
		says     string
	}{
		{http.MethodPut, beside, userChannelRefusal("sms", "whatsapp")},
		{http.MethodPatch, beside, userChannelRefusal("sms", "whatsapp")},
		{http.MethodPut, moved, userChannelRefusal("line", "telnyx")},
		{http.MethodPatch, moved, userChannelRefusal("line", "telnyx")},
	} {
		status, answered := s.refusalOf(write.method, "/v1/agents/configs/"+created.Id,
			map[string]any{"name": "support", "connectors": write.bindings})
		s.Equal(http.StatusBadRequest, status, write.method)
		s.Equal("validation_failed", answered.Code, write.method)
		s.Equal(write.says, answered.Message, write.method)
	}
	s.Equal([]string{"whatsapp"}, boundConnectors(s.read(created.Id)), "a refused write left the stored bindings alone")
}

// boundConnectors are the connectors config binds, in order.
func boundConnectors(config AgentConfig) []string {
	var ids []string
	for _, binding := range value(config.Connectors) {
		ids = append(ids, binding.ConnectorId)
	}
	return ids
}

// TestAnAppConnectionToAChannelTurnedIntoAUserConnectionIsRefused catches the stored match
// reading only the name and the connector: a fixed binding sent again as a session binding is
// changed, and refused like a new one.
func (s *ConfigsSuite) TestAnAppConnectionToAChannelTurnedIntoAUserConnectionIsRefused() {
	line := fixedWhatsApp(s.appWhatsApp("1234567890"))
	line["name"] = "line"
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{line}})

	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		status, answered := s.refusalOf(method, "/v1/agents/configs/"+created.Id,
			map[string]any{"name": "support", "connectors": []map[string]any{sessionBinding("line", "whatsapp")}})
		s.Equal(http.StatusBadRequest, status, method)
		s.Equal("validation_failed", answered.Code, method)
		s.Equal(userChannelRefusal("line", "whatsapp"), answered.Message, method)
	}
	s.Equal(AgentConnectorSelectionTypeFixed, value(s.read(created.Id).Connectors)[0].Connection.Type)
}

// TestATestCopyKeepsTheUserConnectionToAChannelItsAgentStores catches a stored agent that can no
// longer be tested: the dashboard makes a test copy by creating a config tagged draft_of with the
// agent's bindings unchanged. A config that names no source, as a duplicate does, gets the binding
// refused as new, and a copy cannot add one its source does not store.
func (s *ConfigsSuite) TestATestCopyKeepsTheUserConnectionToAChannelItsAgentStores() {
	agent := s.createConfig(map[string]any{"name": "support"})
	s.storeBindings(agent.Id, storedSessionBinding("line", "whatsapp"))
	stored := []map[string]any{sessionBinding("line", "whatsapp")}

	copied := s.createConfig(map[string]any{"name": "support-test", "connectors": stored,
		"tags": map[string]string{store.DraftOfTag: agent.Id}})
	s.Equal([]string{"whatsapp"}, boundConnectors(s.read(copied.Id)))

	for name, body := range map[string]map[string]any{
		"a duplicate naming no source": {"name": "support-copy", "connectors": stored},
		"a copy adding another channel": {"name": "support-test-2", "tags": map[string]string{store.DraftOfTag: agent.Id},
			"connectors": append(stored, sessionBinding("sms", "telnyx"))},
		"a copy naming no config of the app": {"name": "support-test-3", "connectors": stored,
			"tags": map[string]string{store.DraftOfTag: s.utils.uuid()}},
	} {
		status, answered := s.refusalOf(http.MethodPost, "/v1/agents/configs", body)
		s.Equal(http.StatusBadRequest, status, name)
		s.Equal("validation_failed", answered.Code, name)
	}
}

// TestASyncRefusesAUserConnectionToAChannelAddedBesideAStoredOne catches the stored binding
// letting another one through a sync.
func (s *SyncSuite) TestASyncRefusesAUserConnectionToAChannelAddedBesideAStoredOne() {
	first := s.sync(map[string]any{"name": "support", "hash": "v0"})
	s.storeBindings(first.Config.Id, storedSessionBinding("whatsapp", "whatsapp"))

	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync", map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{sessionBinding("whatsapp", "whatsapp"), sessionBinding("sms", "telnyx")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Equal(userChannelRefusal("sms", "telnyx"), answered.Message)
	s.Len(value(s.configsNamed("support")[0].Connectors), 1, "the refused sync left the stored bindings alone")
}

// TestASyncWithoutConnectorsKeepsAStoredUserConnectionToAChannelAndWarns catches a sync of a
// directory that declares no connectors failing on, or forgetting, a binding stored before the
// rule.
func (s *SyncSuite) TestASyncWithoutConnectorsKeepsAStoredUserConnectionToAChannelAndWarns() {
	first := s.sync(map[string]any{"name": "support", "hash": "v0"})
	s.storeBindings(first.Config.Id, storedSessionBinding("whatsapp", "whatsapp"))

	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})

	s.False(synced.Unchanged)
	s.Equal([]string{userChannelRefusal("whatsapp", "whatsapp")}, synced.Warnings)
	s.Equal([]string{"whatsapp"}, boundConnectors(s.configsNamed("support")[0]))
}

// TestASyncRefusesAUserConnectionToAChannel catches agent.yaml binding a channel without a
// connection, which the sync stored as each user's own.
func (s *SyncSuite) TestASyncRefusesAUserConnectionToAChannel() {
	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync", map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{sessionBinding("whatsapp", "whatsapp")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Equal(userChannelRefusal("whatsapp", "whatsapp"), answered.Message)
	s.Empty(s.configsNamed("support"))
}

// TestASyncKeepsAStoredUserConnectionToAChannelAndWarns catches a sync of a config stored before
// the rule refused: it is kept, and each sync says what to do about it, also one that finds the
// directory unchanged.
func (s *SyncSuite) TestASyncKeepsAStoredUserConnectionToAChannelAndWarns() {
	declaration := map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{sessionBinding("whatsapp", "whatsapp")}}
	first := s.sync(map[string]any{"name": "support", "hash": "v0"})
	s.storeBindings(first.Config.Id, storedSessionBinding("whatsapp", "whatsapp"))
	warning := userChannelRefusal("whatsapp", "whatsapp")

	changed := s.sync(declaration)
	unchanged := s.sync(declaration)

	s.False(changed.Unchanged)
	s.Contains(changed.Warnings, warning)
	s.True(unchanged.Unchanged)
	s.Contains(unchanged.Warnings, warning)
}

// sessionGoogleDrive binds google_drive per user. Its client.registration is customer only, so each
// user signs in with the app's own OAuth client.
func sessionGoogleDrive() map[string]any {
	return sessionBinding("drive", "google_drive")
}

// noClientWarning is what a sync says about a session binding named alias to a connector whose
// users sign in only with the app's own OAuth client, when the app has none.
func noClientWarning(alias, name, connector string) string {
	return `the connector binding "` + alias + `" is a user connection to "` + name + `", whose users sign in with ` +
		`the app's own OAuth client, and the app has none: set it with PUT /v1/agents/connectors/` + connector + `/oauth-client`
}

// TestASyncWarnsOfAUserConnectionWithoutTheAppsOAuthClient catches a binding every user would
// fail to sign in to, found only when they try: the sync that writes it and the one that finds
// it unchanged both say so.
func (s *SyncSuite) TestASyncWarnsOfAUserConnectionWithoutTheAppsOAuthClient() {
	declaration := map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionGoogleDrive()}}

	changed := s.sync(declaration)
	unchanged := s.sync(declaration)

	s.False(changed.Unchanged)
	s.Equal([]string{noClientWarning("drive", "Google Drive", "google_drive")}, changed.Warnings)
	s.True(unchanged.Unchanged)
	s.Equal([]string{noClientWarning("drive", "Google Drive", "google_drive")}, unchanged.Warnings)
}

// TestASyncDoesNotWarnOnceTheAppHasItsOAuthClient catches the warning staying after the app set
// its client.
func (s *SyncSuite) TestASyncDoesNotWarnOnceTheAppHasItsOAuthClient() {
	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connectors/google_drive/oauth-client",
		ConnectorOAuthClientRequest{ClientID: "drive-client", ClientSecret: "drive-secret"})
	s.Require().Contains([]int{http.StatusCreated, http.StatusOK}, status, string(payload))

	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionGoogleDrive()}})

	s.Empty(synced.Warnings)
}

// TestASyncDoesNotWarnOfAConnectorAUserCanSignInToWithoutTheAppsClient is the control: linear
// registers a client at each consent (dcr), so it does not need the app's own. An app connection
// never signs a user in. Defect caught: a warning on every OAuth connector the app has no client for.
func (s *SyncSuite) TestASyncDoesNotWarnOfAConnectorAUserCanSignInToWithoutTheAppsClient() {
	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{
		sessionBinding("linear", "linear"), fixedWhatsApp(s.appWhatsApp("1234567890")),
	}})

	s.Empty(synced.Warnings)
}

// TestASyncWarnsOfASlackUserConnectionWithoutTheAppsOAuthClient: slack lists only the app's own
// client, so a sync must warn that each user would be refused at Connect.
func (s *SyncSuite) TestASyncWarnsOfASlackUserConnectionWithoutTheAppsOAuthClient() {
	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("inbox")}})

	s.Equal([]string{noClientWarning("inbox", "Slack", "slack")}, synced.Warnings)
}

// TestASyncDoesNotWarnOfSlackOnceTheAppHasItsOAuthClient is the control: the warning goes once
// the app puts its Slack app.
func (s *SyncSuite) TestASyncDoesNotWarnOfSlackOnceTheAppHasItsOAuthClient() {
	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connectors/slack/oauth-client", confidentialClient("the-apps-secret"))
	s.Require().Contains([]int{http.StatusCreated, http.StatusOK}, status, string(payload))

	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("inbox")}})

	s.Empty(synced.Warnings)
}

// TestASyncWarnsOfEveryConnectorThatTakesOnlyTheAppsOAuthClient catches the check reading one
// connector's manifest: linear_app, the customer's own Linear app, warns as google_drive does.
func (s *SyncSuite) TestASyncWarnsOfEveryConnectorThatTakesOnlyTheAppsOAuthClient() {
	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{
		sessionBinding("linear", "linear_app"), sessionGoogleDrive(),
	}})

	s.Equal([]string{
		noClientWarning("linear", "Linear (own OAuth app)", "linear_app"),
		noClientWarning("drive", "Google Drive", "google_drive"),
	}, synced.Warnings)
}
