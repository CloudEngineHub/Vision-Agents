//go:build integration

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/ed25519header"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/standardwebhooks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// OAuthClientEventsSuite tests the events route of a record that has an events id: POST and GET
// /v1/connectors/events/{connector_id}/{events_id}. A record without one is served on its provider
// app id. Most records are written through the store, so a test picks their events ids. A test
// reads what reached the customer at the customer's event destinations, which take every event.
type OAuthClientEventsSuite struct {
	RouterSuite

	// legacy is a Slack app of the test's app without an events id, on the provider app URL.
	legacy store.ConnectorOAuthClient
	logged *lockedLog
}

func TestOAuthClientEventsSuite(t *testing.T) {
	runSuite(t, new(OAuthClientEventsSuite))
}

// SetupSuite registers the three verifiers the built-in channels use and an event forwarder. The
// suite has a database of its own, since its forwarder sends every forward queued in it.
func (s *OAuthClientEventsSuite) SetupSuite() {
	s.database = "oauth_client_events"
	hmac, webhooks, signature := hmacheader.New(), standardwebhooks.New(), ed25519header.New()
	s.connectors = core.Registry{Verifiers: map[string]core.Verifier{
		hmac.Name(): hmac, webhooks.Name(): webhooks, signature.Name(): signature,
	}}
	s.forwardHTTP = destinationClient()
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
}

func (s *OAuthClientEventsSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.legacy = seedSlackProviderApp(&s.RouterSuite, "slack_bot", s.secret())
}

func (s *OAuthClientEventsSuite) TestTwoRecordsThatShareAProviderAppIDEachTakeOnlyTheirOwnEvents() {
	app := slackAppID()
	mineSecret, theirsSecret := s.secret(), s.secret()
	mine := s.withEventsID("slack_bot", app, mineSecret)
	mineTarget := s.everyEvent("slack_bot")
	s.useApp(s.data.createApp())
	theirs := s.withEventsID("slack_bot", app, theirsSecret)
	theirsTarget := s.everyEvent("slack_bot")
	mineBody, theirsBody := s.slackReaction(app), s.slackReaction(app)

	mineStatus, _, _ := s.post(eventsPathOf(mine), s.signedWith(mineBody, time.Now(), mineSecret))
	theirsStatus, _, _ := s.post(eventsPathOf(theirs), s.signedWith(theirsBody, time.Now(), theirsSecret))

	s.Equal(http.StatusOK, mineStatus)
	s.Equal(http.StatusOK, theirsStatus)
	s.Equal(mineBody, s.forwardedTo(mineTarget, 1)[0].body)
	s.Equal(theirsBody, s.forwardedTo(theirsTarget, 1)[0].body)
	s.Never(func() bool { return len(mineTarget.requests()) > 1 || len(theirsTarget.requests()) > 1 }, dropped, 20*time.Millisecond)
}

// Two apps put the same Slack app id through the API. An event signed with one app's secret and
// posted to the events_url that app was answered reaches only that app.
func (s *OAuthClientEventsSuite) TestAnEventToTheEventsURLAPutAnsweredReachesOnlyThatApp() {
	s.servePublicURL()
	// The app SetupTest made already has a Slack app, so the test starts with apps that have none.
	s.useApp(s.data.createApp())
	app, mineSecret := slackAppID(), s.secret()
	var mine, theirs ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, mineSecret), &mine))
	mineTarget := s.everyEvent("slack_bot")
	s.useApp(s.data.createApp())
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, s.secret()), &theirs))
	theirsTarget := s.everyEvent("slack_bot")
	body := s.slackReaction(app)

	status, _, _ := s.post(strings.TrimPrefix(mine.EventsURL, s.server.URL), s.signedWith(body, time.Now(), mineSecret))

	s.Equal(http.StatusOK, status)
	s.NotEqual(mine.EventsURL, theirs.EventsURL)
	s.Equal(body, s.forwardedTo(mineTarget, 1)[0].body)
	s.Never(func() bool { return len(theirsTarget.requests()) > 0 }, dropped, 20*time.Millisecond)
}

// A record put with only its provider app has an events URL, which takes no event until the
// signing secret is put.
func (s *OAuthClientEventsSuite) TestTheEventsURLOfARecordPutWithoutASigningSecretIsRefusedAsUnsigned() {
	s.servePublicURL()
	var saved ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid()}, &saved))

	last, found := strings.CutPrefix(saved.EventsURL, s.eventsURL("linq", ""))
	s.Require().True(found, saved.EventsURL)
	s.refusedAsUnsigned("linq/" + last)
}

func (s *OAuthClientEventsSuite) TestAnEventSignedWithAnotherRecordsSecretIsRefusedOnThisRecordsURL() {
	app := slackAppID()
	mineSecret := s.secret()
	s.withEventsID("slack_bot", app, mineSecret)
	mineTarget := s.everyEvent("slack_bot")
	s.useApp(s.data.createApp())
	theirs := s.withEventsID("slack_bot", app, s.secret())
	theirsTarget := s.everyEvent("slack_bot")

	status, body, _ := s.post(eventsPathOf(theirs), s.signedWith(s.slackReaction(app), time.Now(), mineSecret))

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(unverifiedRefusal.body, withoutDuration([]byte(body)))
	s.Never(func() bool { return len(mineTarget.requests())+len(theirsTarget.requests()) > 0 }, dropped, 20*time.Millisecond)
}

// https://docs.linqapp.com/guides/webhooks/index.md
func (s *OAuthClientEventsSuite) TestALinqEventOnARecordsOwnURLReachesOnlyItsCustomer() {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	record := s.withEventsID("linq", "line-"+s.utils.uuid(), secret)
	mine := s.everyEvent("linq")
	s.useApp(s.data.createApp())
	theirs := s.everyEvent("linq")
	body := []byte(`{"event_type":"message.delivered","data":{"id":"` + s.utils.uuid() + `"}}`)

	status, _, _ := s.post(eventsPathOf(record), s.linqSigned(body, time.Now(), secret))

	s.Equal(http.StatusOK, status)
	s.Equal(body, s.forwardedTo(mine, 1)[0].body)
	s.Never(func() bool { return len(theirs.requests()) > 0 }, dropped, 20*time.Millisecond)
}

// https://developers.telnyx.com/docs/messaging/messages/receiving-webhooks
func (s *OAuthClientEventsSuite) TestATelnyxEventOnARecordsOwnURLReachesOnlyItsCustomer() {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	s.Require().NoError(err)
	record := s.withEventsID("telnyx", "profile-"+s.utils.uuid(), base64.StdEncoding.EncodeToString(public))
	mine := s.everyEvent("telnyx")
	s.useApp(s.data.createApp())
	theirs := s.everyEvent("telnyx")
	body := []byte(`{"data":{"event_type":"message.finalized","id":"` + s.utils.uuid() + `","payload":{}}}`)

	status, _, _ := s.post(eventsPathOf(record), s.telnyxSigned(body, time.Now(), private))

	s.Equal(http.StatusOK, status)
	s.Equal(body, s.forwardedTo(mine, 1)[0].body)
	s.Never(func() bool { return len(theirs.requests()) > 0 }, dropped, 20*time.Millisecond)
}

func (s *OAuthClientEventsSuite) TestABadSignatureOnARecordsOwnURLIsRefusedAsUnsigned() {
	record := s.withEventsID("slack_bot", slackAppID(), s.secret())

	s.refusedAsUnsigned(eventsRouteOf(record))
}

// The slack_bot manifest refuses a signature older than five minutes (channel.verifier.max_age).
func (s *OAuthClientEventsSuite) TestAStaleSignatureOnARecordsOwnURLIsRefused() {
	secret := s.secret()
	record := s.withEventsID("slack_bot", slackAppID(), secret)
	target := s.everyEvent("slack_bot")

	status, body, _ := s.post(eventsPathOf(record), s.signedWith(s.slackReaction(record.ProviderAppID), time.Now().Add(-10*time.Minute), secret))

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(unverifiedRefusal.body, withoutDuration([]byte(body)))
	s.Never(func() bool { return len(target.requests()) > 0 }, dropped, 20*time.Millisecond)
}

// An id of another shape is never an events id, so the route looks it up only by provider app id.
// The test makes every lookup by events id fail with a 500.
func (s *OAuthClientEventsSuite) TestAMalformedEventsIDIsLookedUpOnlyAsAProviderAppID() {
	unsigned := s.unsignedAnswer()
	s.failQueries(byEventsID)
	id := rand.Text()
	for _, malformed := range []string{strings.ToLower(id), id[:25], id + "A", "1" + id[1:], "8" + id[1:]} {
		s.Equal(unsigned, s.unverified("slack_bot/"+malformed), malformed)
	}
}

func (s *OAuthClientEventsSuite) TestAnEventsIDNoRecordHasIsRefusedAsUnsigned() {
	s.refusedAsUnsigned("slack_bot/" + rand.Text())
}

// The event is signed with the record's own secret in the shape the URL's connector checks, so
// only the record's connector decides the answer.
func (s *OAuthClientEventsSuite) TestAnEventsIDOfAnotherConnectorIsRefusedEvenWhenItsOwnSecretSignedTheEvent() {
	secret := s.secret()
	record := s.withEventsID("whatsapp", metaAppID(), secret)
	target := s.everyEvent("slack_bot")

	status, body, _ := s.post(eventsPath("slack_bot", record.EventsID),
		s.signedWith(s.slackReaction(record.ProviderAppID), time.Now(), secret))

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(unverifiedRefusal.body, withoutDuration([]byte(body)))
	s.Never(func() bool { return len(target.requests()) > 0 }, dropped, 20*time.Millisecond)
}

func (s *OAuthClientEventsSuite) TestARecordWithoutASigningSecretIsRefusedAsUnsigned() {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: "slack_bot", Registration: core.ClientCustomer,
		ClientID: "synthetic-client", ProviderAppID: slackAppID(), EventsID: rand.Text(),
	}
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)

	s.refusedAsUnsigned(eventsRouteOf(*record))
}

// github has no channel, so it reads no provider app's events.
func (s *OAuthClientEventsSuite) TestARecordOfAConnectorThatReadsNoProviderAppEventsIsRefusedAsUnsigned() {
	record := s.withEventsID("github", "synthetic-github-"+s.utils.uuid(), s.secret())

	s.refusedAsUnsigned(eventsRouteOf(record))
	s.Contains(s.logged.String(), "the connector reads no provider app's events\" connector=github provider_app="+record.ProviderAppID+" app_id="+s.customerID())
	s.NotContains(s.logged.String(), "provider_app="+record.EventsID)
}

func (s *OAuthClientEventsSuite) TestARecordWhoseCustomerHasNoDefinitionIsRefusedAsUnsigned() {
	connector := "no_such_definition_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	app, eventsID := "synthetic-gone-"+s.utils.uuid(), rand.Text()
	sealed, err := s.sealer.SealWithAAD("synthetic-signing", providerAppAAD(s.customerID(), connector, app))
	s.Require().NoError(err)
	// Put refuses a client whose connector has no definition, so the row is written as it was
	// before the definition went.
	_, err = s.store.GlobalDB().NewRaw(`INSERT INTO connector_oauth_clients (customer_id, connector_id, registration, client_id,
provider_app_id, events_id, signing_secret_sealed, signing_kek_version) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		s.customerID(), connector, core.ClientCustomer, "synthetic-client", app, eventsID, sealed, s.sealer.CurrentVersion()).Exec(context.Background())
	s.Require().NoError(err)

	s.refusedAsUnsigned(connector + "/" + eventsID)
	s.Contains(s.logged.String(), "the customer has no definition of the connector\" connector="+connector+" provider_app="+app+" app_id="+s.customerID())
	s.NotContains(s.logged.String(), "provider_app="+eventsID)
}

// A failed read is not a missing record, so the route does not go on to the provider app ids.
func (s *OAuthClientEventsSuite) TestARecordThatCannotBeReadIsAFailure() {
	s.failQueries(byEventsID)

	status, _, _ := s.post(eventsPath("slack_bot", rand.Text()),
		s.signedWith([]byte(`{"type":"event_callback"}`), time.Now(), "synthetic-signing"))

	s.Equal(http.StatusInternalServerError, status)
}

// A secret that does not open is a fault of the router, not of the request, so the provider
// sends the event again.
func (s *OAuthClientEventsSuite) TestARecordWhoseSigningSecretDoesNotOpenIsAFailure() {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: "slack_bot", Registration: core.ClientCustomer,
		ProviderAppID: slackAppID(), EventsID: rand.Text(),
		SigningSecretSealed: []byte("sealed"), SigningKEKVersion: s.sealer.CurrentVersion(),
	}
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)

	status, _, _ := s.post(eventsPathOf(*record), s.signedWith(s.slackReaction(record.ProviderAppID), time.Now(), ""))

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(s.logged.String(), "the signing secret of provider app "+record.ProviderAppID+" of slack_bot does not open")
}

func (s *OAuthClientEventsSuite) TestABodyOverTheCapIsRefusedOnARecordsOwnURL() {
	secret := s.secret()
	record := s.withEventsID("slack_bot", slackAppID(), secret)

	status, body, _ := s.post(eventsPathOf(record), s.signedWith(make([]byte, maxConnectorEventBytes+1), time.Now(), secret))

	s.Equal(http.StatusRequestEntityTooLarge, status)
	s.Contains(body, `"message":"the event must be 256 KiB or smaller"`)
}

// A record with an events id is found only by it, so the provider app URL of its app id has
// no record to verify with.
func (s *OAuthClientEventsSuite) TestARecordWithAnEventsIDIsNotServedOnTheProviderAppURL() {
	secret := s.secret()
	record := s.withEventsID("slack_bot", slackAppID(), secret)
	target := s.everyEvent("slack_bot")

	status, body, _ := s.post(eventsPath("slack_bot", record.ProviderAppID),
		s.signedWith(s.slackReaction(record.ProviderAppID), time.Now(), secret))

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(unverifiedRefusal.body, withoutDuration([]byte(body)))
	s.Never(func() bool { return len(target.requests()) > 0 }, dropped, 20*time.Millisecond)
}

// A record saved before events ids may have a provider app id in the shape of an events id. No
// record has that events id, so the URL still names the old record.
func (s *OAuthClientEventsSuite) TestARecordWithoutAnEventsIDIsServedWhenItsProviderAppIDHasTheShapeOfOne() {
	secret := s.secret()
	legacy := s.saved("slack_bot", rand.Text(), "", secret)
	target := s.everyEvent("slack_bot")
	body := s.slackReaction(legacy.ProviderAppID)

	status, _, _ := s.post(eventsPath("slack_bot", legacy.ProviderAppID), s.signedWith(body, time.Now(), secret))

	s.Equal(http.StatusOK, status)
	s.Equal(body, s.forwardedTo(target, 1)[0].body)
}

// When a new record's events id is an old record's provider app id, the URL names the new record.
// The old record's secret is refused there.
func (s *OAuthClientEventsSuite) TestAnEventsIDWinsOverTheSameProviderAppIDOfAnOlderRecord() {
	id, oldSecret, newSecret := rand.Text(), s.secret(), s.secret()
	s.saved("slack_bot", id, "", oldSecret)
	oldTarget := s.everyEvent("slack_bot")
	s.useApp(s.data.createApp())
	s.saved("slack_bot", slackAppID(), id, newSecret)
	newTarget := s.everyEvent("slack_bot")
	body := s.slackReaction(id)

	refused, _, _ := s.post(eventsPath("slack_bot", id), s.signedWith(s.slackReaction(id), time.Now(), oldSecret))
	accepted, _, _ := s.post(eventsPath("slack_bot", id), s.signedWith(body, time.Now(), newSecret))

	s.Equal(http.StatusUnauthorized, refused)
	s.Equal(http.StatusOK, accepted)
	s.Equal(body, s.forwardedTo(newTarget, 1)[0].body)
	s.Never(func() bool { return len(oldTarget.requests()) > 0 || len(newTarget.requests()) > 1 }, dropped, 20*time.Millisecond)
}

func (s *OAuthClientEventsSuite) TestARecordWithoutAnEventsIDIsStillServedOnTheProviderAppURL() {
	secret := s.secret()
	legacy := seedSlackProviderApp(&s.RouterSuite, "slack_bot", secret)
	target := s.everyEvent("slack_bot")
	body := s.slackReaction(legacy.ProviderAppID)

	status, _, _ := s.post(eventsPath("slack_bot", legacy.ProviderAppID), s.signedWith(body, time.Now(), secret))

	s.Equal(http.StatusOK, status)
	s.Equal(body, s.forwardedTo(target, 1)[0].body)
}

// https://developers.facebook.com/docs/graph-api/webhooks/getting-started («Verification Requests»)
func (s *OAuthClientEventsSuite) TestAHandshakeOnARecordsOwnURLIsAnsweredWithTheProviderAppIDAsItsToken() {
	record := s.withEventsID("whatsapp", metaAppID(), s.secret())

	status, body := s.handshake(eventsRouteOf(record), record.ProviderAppID)

	s.Equal(http.StatusOK, status)
	s.Equal("987", body)
}

func (s *OAuthClientEventsSuite) TestAHandshakeWithAnotherVerifyTokenIsNotAnswered() {
	record := s.withEventsID("whatsapp", metaAppID(), s.secret())

	s.notAnswered(s.handshake(eventsRouteOf(record), record.ProviderAppID+"0"))
}

func (s *OAuthClientEventsSuite) TestAHandshakeOnAnEventsIDNoRecordHasIsNotAnswered() {
	s.notAnswered(s.handshake("whatsapp/"+rand.Text(), "1234"))
}

func (s *OAuthClientEventsSuite) TestAHandshakeOnAMalformedEventsIDIsLookedUpOnlyAsAProviderAppID() {
	s.failQueries(byEventsID)

	s.notAnswered(s.handshake("whatsapp/"+strings.ToLower(rand.Text()), "1234"))
}

// A failed read is not a missing record, so the handshake is a failure the provider tries again.
func (s *OAuthClientEventsSuite) TestAHandshakeWhoseRecordCannotBeReadIsAFailure() {
	record := s.withEventsID("whatsapp", metaAppID(), s.secret())
	s.failQueries(byEventsID)

	status, _ := s.handshake(eventsRouteOf(record), record.ProviderAppID)

	s.Equal(http.StatusInternalServerError, status)
}

func (s *OAuthClientEventsSuite) TestAHandshakeOnTheProviderAppURLOfARecordWithAnEventsIDIsNotAnswered() {
	record := s.withEventsID("whatsapp", metaAppID(), s.secret())

	s.notAnswered(s.handshake("whatsapp/"+record.ProviderAppID, record.ProviderAppID))
}

func (s *OAuthClientEventsSuite) TestAHandshakeOnAnEventsIDOfAnotherConnectorIsNotAnswered() {
	record := s.withEventsID("slack_bot", slackAppID(), s.secret())

	s.notAnswered(s.handshake("whatsapp/"+record.EventsID, record.ProviderAppID))
}

// methodNotAllowedBody is the body of the 405 that a GET to an events route answers when the
// route does not serve it: with connectors off, or a record that cannot answer a handshake.
const methodNotAllowedBody = `{"error":{"message":"the method \"GET\" is not allowed on this route","type":"method_not_allowed","code":"method_not_allowed","doc_url":"https://getstream.io/agents/docs/api/errors/#method_not_allowed"}}`

// byEventsID is in the query of a lookup by events id alone. The lookup by provider app id has
// "events_id IS NULL" instead.
const byEventsID = "events_id = '"

// withEventsID writes a record of the test's app for connector with an events id of its own,
// and with signingSecret sealed for it.
func (s *OAuthClientEventsSuite) withEventsID(connector, providerAppID, signingSecret string) store.ConnectorOAuthClient {
	return s.saved(connector, providerAppID, rand.Text(), signingSecret)
}

// saved writes a record of the test's app for connector with signingSecret sealed for it. An
// empty eventsID is a record saved before events ids.
func (s *OAuthClientEventsSuite) saved(connector, providerAppID, eventsID, signingSecret string) store.ConnectorOAuthClient {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: connector, Registration: core.ClientCustomer,
		ProviderAppID: providerAppID, EventsID: eventsID,
	}
	var err error
	record.SigningSecretSealed, err = s.sealer.SealWithAAD(signingSecret, providerAppAAD(record.CustomerID, connector, providerAppID))
	s.Require().NoError(err)
	record.SigningKEKVersion = s.sealer.CurrentVersion()
	_, err = s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
	return *record
}

// everyEvent is a destination of the test's app for connector that takes every event.
func (s *OAuthClientEventsSuite) everyEvent(connector string) *destination {
	target := newDestination(s.T())
	s.createDestination(connector, target.URL, store.ForwardAll)
	return target
}

// refusedAsUnsigned checks that an unsigned event on route, under the provider app path, gets
// the same answer as an unsigned event on the test app's Slack app without an events id.
func (s *OAuthClientEventsSuite) refusedAsUnsigned(route string) {
	s.T().Helper()
	s.Equal(s.unsignedAnswer(), s.unverified(route), route)
}

// unsignedAnswer is the answer to an unsigned event on the test app's Slack app without an
// events id.
func (s *OAuthClientEventsSuite) unsignedAnswer() providerAppRefusal {
	s.T().Helper()
	registered := s.unverified("slack_bot/" + s.legacy.ProviderAppID)
	pinned := registered
	pinned.headers = nil
	s.Equal(unverifiedRefusal, pinned)
	return registered
}

// handshake asks route, under the provider app path, for Meta's verification with token as
// the verify token.
func (s *OAuthClientEventsSuite) handshake(route, token string) (int, string) {
	query := url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {token}, "hub.challenge": {"987"}}
	request, err := http.NewRequest(http.MethodGet, s.server.URL+providerAppEventsPath+route+"?"+query.Encode(), nil)
	s.Require().NoError(err)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	return response.StatusCode, string(body)
}

// notAnswered checks a handshake got the 405 of a method the route does not serve.
func (s *OAuthClientEventsSuite) notAnswered(status int, body string) {
	s.T().Helper()
	s.Equal(http.StatusMethodNotAllowed, status)
	s.Equal(methodNotAllowedBody, withoutDuration([]byte(body)))
}

// slackReaction is a reaction_added event of app (https://docs.slack.dev/reference/events/reaction_added),
// which the router reads nothing from.
func (s *OAuthClientEventsSuite) slackReaction(app string) []byte {
	return []byte(`{"token":"synthetic","team_id":"T0000TEAM","api_app_id":"` + app + `","event":{"type":"reaction_added",` +
		`"user":"U0000ALICE","reaction":"thumbsup","item":{"type":"message","channel":"C0000CHAN","ts":"1759740000.000100"}},` +
		`"type":"event_callback","event_id":"Ev` + strings.ReplaceAll(s.utils.uuid(), "-", "") + `"}`)
}

// secret is a signing secret made for one record.
func (s *OAuthClientEventsSuite) secret() string {
	return "synthetic-signing-" + s.utils.uuid()
}

// slackAppID is an id in the shape of a Slack app id, A and uppercase letters and digits.
func slackAppID() string {
	return "A" + rand.Text()
}

// metaAppID is an id in the shape of a Meta app id: 15 digits.
func metaAppID() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1e14))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("1%014d", n)
}

// eventsRouteOf is the record's own events URL under the provider app path.
func eventsRouteOf(record store.ConnectorOAuthClient) string {
	return eventsRoute(record.ConnectorID, record.EventsID)
}

// eventsPathOf is the path of the record's own events URL.
func eventsPathOf(record store.ConnectorOAuthClient) string {
	return eventsPath(record.ConnectorID, record.EventsID)
}
