//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Each test seeds a built-in connector with a fresh ID, so parallel suites and repeated
// runs never read or move each other's counter series.

func (s *ConnectorEventsSuite) TestAMessageAnAgentAnswersIsCountedHandled() {
	connector := s.seedEventBot("events_handled", "", eventsBot)
	s.countedOnce(connector, eventHandled, http.StatusOK, s.signed(s.messageEvent(""), time.Now()))
}

func (s *ConnectorEventsSuite) TestASignalIsCountedHandled() {
	connector := s.seedEventBot("events_signal", "", eventsBot)
	s.countedOnce(connector, eventHandled, http.StatusOK, s.signed(uninstall(s.team()), time.Now()))
}

// The manifest skips a bot's own message, so the delivery carries nothing the router acts on.
func (s *ConnectorEventsSuite) TestASkippedMessageIsCountedUnhandled() {
	connector := s.seedEventBot("events_skipped", "", eventsBot)
	s.countedOnce(connector, eventUnhandled, http.StatusOK, s.signed(s.messageEvent("B0000BOT"), time.Now()))
}

func (s *ConnectorEventsSuite) TestAnUnsignedEventIsCountedRefused() {
	connector := s.seedEventBot("events_unsigned", "", eventsBot)
	s.countedOnce(connector, eventRefused, http.StatusUnauthorized,
		s.signedWith(s.messageEvent(""), time.Now(), "another-secret"))
}

// The connector's verifier, ed25519, is not registered in this suite's router.
func (s *ConnectorEventsSuite) TestAnEventNothingHereVerifiesIsCountedRefused() {
	manifest := strings.NewReplacer(
		"kind: hmac_header", "kind: ed25519",
		"    algorithm: sha256\n", "", "    encoding: hex\n", "", "    prefix: v0=\n", "",
	).Replace(eventsBot)
	connector := s.seedEventBot("events_unverifiable", "EVENTS_TEST_UNVERIFIABLE", manifest)
	s.countedOnce(connector, eventRefused, http.StatusNotFound, s.signed(s.messageEvent(""), time.Now()))
}

// No EVENTS_TEST_SECRETLESS_MCP_SIGNING_SECRET is in the suite's environment.
func (s *ConnectorEventsSuite) TestAnEventOfABuiltInWithoutASecretIsCountedRefused() {
	connector := s.seedEventBot("events_secretless", "EVENTS_TEST_SECRETLESS", eventsBot)
	s.countedOnce(connector, eventRefused, http.StatusNotFound, s.signed(s.messageEvent(""), time.Now()))
}

// The connector's manifest has no channel block, so every delivery to its events route is refused.
func (s *ConnectorEventsSuite) TestAnEventOfABuiltInWithoutAChannelIsCountedRefused() {
	connector := "events_no_channel_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := "id: " + connector + "\nrevision: 1\nname: No channel probe\n" +
		"endpoints:\n  mcp: https://crm.example/mcp\nschemes: [oauth2_code]\nclient:\n  registration: [operator]\n"
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {Data: []byte(manifest)}}))
	s.countedOnce(connector, eventRefused, http.StatusNotFound, s.signed(uninstall(s.team()), time.Now()))
}

func (s *ConnectorEventsSuite) TestAnEventTheBridgeFailsOnIsCountedFailed() {
	connector := s.seedEventBot("events_failed", "", eventsBot)
	s.delivered.failing(s.T(), errors.New("synthetic bridge failure"))
	s.countedOnce(connector, eventFailed, http.StatusInternalServerError, s.signed(s.messageEvent(""), time.Now()))
}

func (s *ConnectorEventsSuite) TestAHandshakeIsCountedAsAChallenge() {
	connector := s.seedEventBot("events_challenge", "", eventsBot)
	s.countedOnce(connector, eventChallenge, http.StatusOK,
		s.signed([]byte(`{"challenge":"synthetic-challenge-value","type":"url_verification"}`), time.Now()))
}

// An id under no definition is the sender's choice, so it is not counted at all.
func (s *ConnectorEventsSuite) TestAnEventOfAConnectorNobodyDefinedIsNotCounted() {
	id := "no_such_connector_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.countedOnce(id, "", http.StatusNotFound, s.signed(uninstall(s.team()), time.Now()))
}

// A customer's own connector is counted as custom, never under the id the customer chose.
// Other suites may count custom events at the same time, so the count only has to rise.
func (s *ConnectorEventsSuite) TestACustomConnectorsEventIsCountedAsCustom() {
	connector := store.CustomPrefix + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte("id: " + connector + "\nrevision: 1\nname: Metrics probe\n" +
		"endpoints:\n  mcp: https://crm.example/mcp\nschemes: [oauth2_code]\nclient:\n  registration: [customer]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	appID, secret := "synthetic-custom-"+s.utils.uuid(), "synthetic-custom-signing-"+s.utils.uuid()
	record := &store.ConnectorOAuthClient{CustomerID: s.customerID(), ConnectorID: connector,
		Registration: core.ClientCustomer, ClientID: "synthetic-client", ProviderAppID: appID}
	record.SigningSecretSealed, err = s.sealer.SealWithAAD(secret, providerAppAAD(record.CustomerID, connector, appID))
	s.Require().NoError(err)
	record.SigningKEKVersion = s.sealer.CurrentVersion()
	_, err = s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
	before := eventsOf("custom", eventRefused)

	response, err := http.Post(s.server.URL+providerAppEventsPath+connector+"/"+appID, "application/json",
		strings.NewReader(`{"synthetic":"custom"}`))
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())

	s.Equal(http.StatusUnauthorized, response.StatusCode, "its manifest has no channel")
	s.Greater(eventsOf("custom", eventRefused), before)
	s.Zero(eventSeries(connector))
}

// The provider app's route carries Slack's, WhatsApp's, Telnyx's and Linq's events, and a
// customer's own: an event on it is counted under the connector the route names.
func (s *SlackChannelSuite) TestAMessageOnTheProviderAppRouteIsCountedHandledUnderItsConnector() {
	connector := "slack_metrics_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	seedSlackChannelClone(s.T(), s.store, connector)
	app := seedSlackProviderApp(&s.RouterSuite, connector, s.secret)
	bot := seedSlackConnection(&s.RouterSuite, connector, s.workspace, s.botToken)
	seedSlackAgentConfig(&s.RouterSuite, connector, bot.ConnectionID)
	before := eventsOf(connector, eventHandled)

	status, _ := s.slack.Deliver(s.server.URL+providerAppEventsPath+connector+"/"+app.ProviderAppID, s.secret,
		s.message("U0000ALICE", "synthetic counted text", "1759740000.009100", ""), 0)
	s.Require().Equal(http.StatusOK, status)
	s.written(s.threadChannel("C0000CHAN:1759740000.009100"), 1)

	s.Equal(before+1, eventsOf(connector, eventHandled))
	s.Equal(1, eventSeries(connector))
}

// The ids in the path of a provider app's route are the sender's choice: a request naming a
// provider app nobody holds, or one whose connector has no definition for its customer, leaves
// no series under the id it names.
func (s *SlackChannelSuite) TestAnEventOnTheProviderAppRouteOfAnIdNobodyDefinedIsNotCounted() {
	unknown := "no_such_connector_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	status, _ := s.slack.Deliver(s.server.URL+providerAppEventsPath+unknown+"/A"+s.utils.uuid(), s.secret,
		[]byte(`{"synthetic":"unknown"}`), 0)
	s.Equal(http.StatusUnauthorized, status)
	s.Zero(eventSeries(unknown), "a provider app nobody holds")

	// Not a custom_ id, so the label of a counted event would be the id itself, which no other
	// suite sends: no series under it proves the event was not counted, whatever runs beside.
	connector := "no_such_definition_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	appID, secret := "synthetic-gone-"+s.utils.uuid(), "synthetic-gone-signing-"+s.utils.uuid()
	sealed, err := s.sealer.SealWithAAD(secret, providerAppAAD(s.customerID(), connector, appID))
	s.Require().NoError(err)
	// Put refuses a client whose connector has no definition, so the row is written as it was
	// before the definition went: the race the store's cascade makes rare.
	_, err = s.store.GlobalDB().NewRaw(`INSERT INTO connector_oauth_clients (customer_id, connector_id, registration, client_id,
provider_app_id, signing_secret_sealed, signing_kek_version) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.customerID(), connector, core.ClientCustomer, "synthetic-client", appID, sealed, s.sealer.CurrentVersion()).Exec(context.Background())
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, err := s.store.GlobalDB().NewRaw(`DELETE FROM connector_oauth_clients WHERE customer_id = ? AND connector_id = ?`,
			s.customerID(), connector).Exec(context.Background())
		s.Require().NoError(err)
	})

	before := len(s.logged.String())
	status, _ = s.slack.Deliver(s.server.URL+providerAppEventsPath+connector+"/"+appID, secret, []byte(`{"synthetic":"gone"}`), 0)

	s.Equal(http.StatusUnauthorized, status)
	s.Zero(eventSeries(connector), "an event no definition reads is not counted")
	s.Contains(s.since(before), `level=INFO msg="dropped a provider app's event: the customer has no definition of the connector" `+
		"connector="+connector+" provider_app="+appID+" app_id="+s.customerID())
	s.answeredAsABadSignature(connector + "/" + appID)
}

// An event the forwarder fails to queue is answered 500 so the provider delivers it again, and
// counted failed, not as the unhandled event it would be.
func (s *EventForwardingSuite) TestAnEventTheForwarderFailsOnIsCountedFailed() {
	connector := "slack_metrics_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	seedSlackChannelClone(s.T(), s.store, connector)
	app := seedSlackProviderApp(&s.RouterSuite, connector, s.secret)
	closed, err := store.OpenShards(store.Options{DSN: testDatabase(s.T(), os.Getenv("ROUTER_POSTGRES_DSN"))})
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	broken, err := eventforward.New(eventforward.Options{Store: closed, Secrets: s.sealer, HTTP: s.forwardHTTP, Logger: s.router.logger})
	s.Require().NoError(err)
	working, workingEvents := s.router.eventForwarder, s.router.connectorEvents
	s.router.eventForwarder, s.router.connectorEvents = broken, broken
	s.T().Cleanup(func() { s.router.eventForwarder, s.router.connectorEvents = working, workingEvents })
	failed, unhandled := eventsOf(connector, eventFailed), eventsOf(connector, eventUnhandled)

	status, _ := s.slack.Deliver(s.server.URL+providerAppEventsPath+connector+"/"+app.ProviderAppID, s.secret, s.reaction(), 0)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(failed+1, eventsOf(connector, eventFailed))
	s.Equal(unhandled, eventsOf(connector, eventUnhandled))
}

// countedOnce delivers request to connector's events route, requires status, and that the
// connector's events counted outcome once more and no other outcome ("" for none at all).
func (s *ConnectorEventsSuite) countedOnce(connector, outcome string, status int, request *http.Request) {
	if outcome == "" {
		answered, _, _ := s.deliver(connector, request)
		s.Equal(status, answered)
		s.Zero(eventSeries(connector))
		return
	}
	outcomes := []string{eventHandled, eventUnhandled, eventRefused, eventFailed, eventChallenge}
	before := map[string]float64{}
	for _, each := range outcomes {
		before[each] = eventsOf(connector, each)
	}

	answered, _, _ := s.deliver(connector, request)

	s.Equal(status, answered)
	for _, each := range outcomes {
		want := before[each]
		if each == outcome {
			want++
		}
		s.Equal(want, eventsOf(connector, each), each)
	}
}

// seedEventBot clones manifest under a fresh connector ID, overriding env when set, so each
// test reads its own connectorEvents series.
func (s *ConnectorEventsSuite) seedEventBot(prefix, env, manifest string) string {
	id := prefix + "_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	pairs := []string{"id: events_test_bot", "id: " + id}
	if env != "" {
		pairs = append(pairs, "env: EVENTS_TEST_BOT", "env: "+env)
	}
	body := strings.NewReplacer(pairs...).Replace(manifest)
	s.Require().Contains(body, "id: "+id)
	if env != "" {
		s.Require().Contains(body, "env: "+env)
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{id + ".yaml": {Data: []byte(body)}}))
	return id
}

// seedSlackChannelClone seeds a test-unique built-in copy of slack_bot.yaml so provider-app
// metric tests do not share the slack_bot counter series with parallel suites.
func seedSlackChannelClone(t *testing.T, st *store.Store, id string) {
	t.Helper()
	raw, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	require.NoError(t, err)
	body := strings.Replace(string(raw), "\nid: slack_bot\n", "\nid: "+id+"\n", 1)
	require.Contains(t, body, "\nid: "+id+"\n")
	require.NoError(t, st.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{id + ".yaml": {Data: []byte(body)}}))
}

// seedSlackProviderApp stores a customer provider app for connector signed with signingSecret.
func seedSlackProviderApp(s *RouterSuite, connector, signingSecret string) store.ConnectorOAuthClient {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: connector, Registration: core.ClientCustomer,
		ClientID: "synthetic-client", AuthMethod: core.AuthClientSecretPost,
		ProviderAppID: "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", "")),
	}
	var err error
	record.SecretSealed, err = s.sealer.SealWithAAD("synthetic-client-secret", oauthClientAAD(record.CustomerID, connector))
	s.Require().NoError(err)
	record.KEKVersion = s.sealer.CurrentVersion()
	record.SigningSecretSealed, err = s.sealer.SealWithAAD(signingSecret, providerAppAAD(record.CustomerID, connector, record.ProviderAppID))
	s.Require().NoError(err)
	record.SigningKEKVersion = s.sealer.CurrentVersion()
	_, err = s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
	return *record
}

// seedSlackConnection creates an app-owned connection for connector and seals a bot token for team.
func seedSlackConnection(s *RouterSuite, connector, team, token string) core.ConnectionRef {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	payload, err := json.Marshal(map[string]string{"access_token": token, "token_type": "bot"})
	s.Require().NoError(err)
	credentials, err := pgsealed.New(s.store, s.sealer)
	s.Require().NoError(err)
	s.Require().NoError(credentials.Update(context.Background(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.Credentials = core.StoredCredentials{Scheme: oauth2code.Name, Version: 1, Payload: payload}
		state.Status = store.ConnectionConnected
		state.AccountID = team
		state.Metadata = map[string]string{"team_id": team, "bot_user_id": "U0000BOT"}
		state.ConnectedAt = time.Now().UTC()
		return true, nil
	}))
	return ref
}

// seedSlackAgentConfig inserts a text agent config binding connector to connectionID as fixed.
func seedSlackAgentConfig(s *RouterSuite, connector, connectionID string) store.AgentConfig {
	config := store.AgentConfig{
		CustomerID: s.customerID(), Name: "slack-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"},
		Connectors: []store.ConnectorBinding{{
			Name: "slack", ConnectorID: connector,
			Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: connectionID},
		}},
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	return config
}

// messageEvent is a Slack message in a team of the test's own, from bot when it is not "".
func (s *ConnectorEventsSuite) messageEvent(bot string) []byte {
	from := `"user":"U0000USER"`
	if bot != "" {
		from = `"bot_id":"` + bot + `"`
	}
	return []byte(`{"team_id":"` + s.team() + `","type":"event_callback","event":{"type":"message","channel":"C0000CHAN",` +
		from + `,"text":"hello","ts":"1759740000.000300"}}`)
}

// eventsOf is how many events of connector were counted as outcome.
func eventsOf(connector, outcome string) float64 {
	return testutil.ToFloat64(connectorEvents.WithLabelValues(connector, outcome))
}

// eventSeries is how many series of connectorEvents are under connector, whatever the outcome.
func eventSeries(connector string) int {
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(connectorEvents)
	families, err := registry.Gather()
	if err != nil {
		panic(err)
	}
	found := 0
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "connector" && label.GetValue() == connector {
					found++
				}
			}
		}
	}
	return found
}
