//go:build integration

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// OAuthClientsSuite is an app's own OAuth client for a connector: put, replaced, removed, and
// found by the lookup oauth2_code is started with. The built-ins are seeded, and each test has
// an app of its own.
type OAuthClientsSuite struct {
	RouterSuite

	// logged is what the router logged, for a test that no secret is in it.
	logged *lockedLog
}

func TestOAuthClientsSuite(t *testing.T) {
	runSuite(t, new(OAuthClientsSuite))
}

func (s *OAuthClientsSuite) SetupSuite() {
	s.connectors = core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: namedScheme(oauth2code.Name)}}
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

func (s *OAuthClientsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *OAuthClientsSuite) TestOnlyTheAppsBackendMaySetAnOAuthClient() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPut, oauthClientPath("github"), confidentialClient("secret-"+s.utils.uuid()), nil)
	})
}

func (s *OAuthClientsSuite) TestOnlyTheAppsBackendMayRemoveAnOAuthClient() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		s.put("github", confidentialClient("secret-"+s.utils.uuid()))
		return as.do(http.MethodDelete, oauthClientPath("github"), nil, nil)
	})
}

func (s *OAuthClientsSuite) TestTheFirstPutCreatesTheClientAndTheNextReplacesItsOneRow() {
	first := confidentialClient("first-" + s.utils.uuid())
	second := ConnectorOAuthClientRequest{ClientID: "rotated-id", ClientSecret: "second-" + s.utils.uuid(), AuthMethod: "client_secret_post"}

	var created, replaced ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("github"), first, &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("github"), second, &replaced))

	s.Equal(ConnectorOAuthClient{
		ConnectorID: "github", Registration: ConnectorClientRegistrationMethod(core.ClientCustomer),
		ClientID: "rotated-id", AuthMethod: "client_secret_post",
		CreatedAt: created.CreatedAt, UpdatedAt: replaced.UpdatedAt,
	}, replaced)
	s.True(replaced.UpdatedAt.After(created.UpdatedAt))
	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_oauth_clients WHERE customer_id = ?", s.customerID()).Scan(&rows))
	s.Equal(1, rows)
}

func (s *OAuthClientsSuite) TestTheSecretIsNeverInAnAnswer() {
	secret := "never-shown-" + s.utils.uuid()

	created, createdBody := s.serverClient.call(http.MethodPut, oauthClientPath("github"), confidentialClient(secret))
	replaced, replacedBody := s.serverClient.call(http.MethodPut, oauthClientPath("github"), confidentialClient(secret))

	s.Equal(http.StatusCreated, created)
	s.Equal(http.StatusOK, replaced)
	for _, body := range []string{string(createdBody), string(replacedBody)} {
		s.NotContains(body, secret)
		s.NotContains(body, "client_secret")
	}
}

// A put without provider_app_id and signing_secret answers with exactly the fields it did
// before them, and stores no app and no signing secret: the control for AI-906.
func (s *OAuthClientsSuite) TestAPutWithoutAProviderAppAnswersAndStoresAsBefore() {
	s.servePublicURL()
	status, body := s.serverClient.call(http.MethodPut, oauthClientPath("github"), confidentialClient("secret-"+s.utils.uuid()))

	s.Require().Equal(http.StatusCreated, status)
	var fields map[string]any
	s.Require().NoError(json.Unmarshal(body, &fields))
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	// duration is what the server adds to every answered object (server.go, timedResponse).
	s.ElementsMatch([]string{"connector_id", "registration", "client_id", "created_at", "updated_at", "duration"}, keys)
	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "github")
	s.Require().NoError(err)
	s.Empty(record.ProviderAppID)
	s.Empty(record.SigningSecretSealed)
	s.Zero(record.SigningKEKVersion)
}

// AI-906's acceptance: a put with both fields is the provider app the events route opens.
func (s *OAuthClientsSuite) TestAPutWithAProviderAppAndItsSigningSecretIsTheAppTheEventsRouteOpens() {
	app, signing := s.slackAppID(), "signing-"+s.utils.uuid()

	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"),
		slackApp(app, signing), &answered))

	s.Equal(app, answered.ProviderAppID)
	record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", s.eventsIDOf("slack_bot"))
	s.Require().NoError(err)
	s.Equal(signing, secret)
	s.Equal(s.customerID(), record.CustomerID)
	s.Equal(core.ClientCustomer, record.Registration)
	s.NotContains(string(record.SigningSecretSealed), signing, "sealed at rest")
	found, ok, err := ConnectorClients(s.store, s.sealer, nil, func(string) string { return "" })(context.Background(),
		core.ConnectionRef{CustomerID: s.customerID()}, core.ResolvedManifest{ConnectorID: "slack_bot"}, core.ClientCustomer)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: "the-apps-client", Secret: "client-secret"}, found,
		"the client secret is sealed apart from the signing secret")
}

func (s *OAuthClientsSuite) TestTheSigningSecretIsNeverInAnAnswerNorInTheLog() {
	app, signing := s.slackAppID(), "never-shown-signing-"+s.utils.uuid()
	sent := slackApp(app, signing)

	created, createdBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), sent)
	replaced, replacedBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), sent)
	refusedPattern := sent
	refusedPattern.SigningSecret = signing + "\n"
	refused, refusedBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), refusedPattern)
	noApp := sent
	noApp.ProviderAppID = ""
	unnamed, unnamedBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), noApp)
	// An unknown field is refused with the whole object as the value it names.
	unknown, unknownBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), map[string]string{
		"client_id": sent.ClientID, "provider_app_id": app, "signing_secret": signing, "unknown": "field",
	})
	s.useApp(s.data.createApp())
	taken, takenBody := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), sent)

	s.Equal(http.StatusCreated, created)
	s.Equal(http.StatusOK, replaced)
	s.Equal(http.StatusBadRequest, refused)
	s.Equal(http.StatusBadRequest, unnamed)
	s.Equal(http.StatusBadRequest, unknown)
	s.Equal(http.StatusCreated, taken)
	for _, body := range []string{string(createdBody), string(replacedBody), string(refusedBody), string(unnamedBody), string(unknownBody), string(takenBody)} {
		s.NotContains(body, signing)
	}
	for _, body := range []string{string(createdBody), string(replacedBody), string(takenBody)} {
		s.NotContains(body, "signing_secret")
	}
	s.NotContains(s.logged.String(), signing)
}

// Two apps may save the same provider app id. Each record gets its own events URL, and each URL
// opens only its own record's signing secret.
func (s *OAuthClientsSuite) TestTwoAppsSaveTheSameProviderAppEachWithItsOwnEventsURL() {
	s.servePublicURL()
	app := s.slackAppID()
	var first, second ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"),
		slackApp(app, "first-signing"), &first))
	firstCustomer := s.customerID()
	s.useApp(s.data.createApp())

	status := s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, "second-signing"), &second)

	s.Equal(http.StatusCreated, status)
	s.Equal(app, second.ProviderAppID)
	s.NotEqual(first.EventsURL, second.EventsURL)
	for _, saved := range []struct {
		eventsURL, customer, signing string
	}{{first.EventsURL, firstCustomer, "first-signing"}, {second.EventsURL, s.customerID(), "second-signing"}} {
		eventsID, found := strings.CutPrefix(saved.eventsURL, s.eventsURL("slack_bot", ""))
		s.Require().True(found, saved.eventsURL)
		record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", eventsID)
		s.Require().NoError(err)
		s.Equal(saved.customer, record.CustomerID)
		s.Equal(saved.signing, secret)
	}
}

// The answers of a put naming a provider app id that another app's record saved before events
// ids holds are the answers for an id nobody uses, for each kind of connector that takes a
// provider app id: slack_bot and linq (events from the app), telnyx (events, no client) and github
// (a client, no events).
func (s *OAuthClientsSuite) TestAProviderAppIDARecordSavedBeforeEventsIDsHoldsAnswersAsAnUnusedOne() {
	s.servePublicURL()
	held := s.slackAppID()
	s.savedBeforeEventsIDs("slack_bot", "theirs", held, "their-signing")
	heldLinq := "line-" + s.utils.uuid()
	s.savedBeforeEventsIDs("linq", "", heldLinq, "whsec_theirs")
	heldGithub := s.slackAppID()
	s.savedBeforeEventsIDs("github", "their-client", heldGithub, "")
	heldTelnyx := "line-" + s.utils.uuid()
	s.savedBeforeEventsIDs("telnyx", "", heldTelnyx, "")
	holder := s.customerID()

	slackSteps := []ConnectorOAuthClientRequest{slackApp("", "s1"), slackApp("", ""), slackApp("", "s2")}
	linqSteps := []ConnectorOAuthClientRequest{{}, {SigningSecret: "whsec_a"}, {}, {SigningSecret: "whsec_b"}}
	githubSteps := []ConnectorOAuthClientRequest{confidentialClient("s1"), confidentialClient("s2")}
	telnyxSteps := []ConnectorOAuthClientRequest{{}, {SigningSecret: telnyxSigningSecret}, {}}
	linqID := func() string { return "line-" + s.utils.uuid() }
	for _, scenario := range []struct {
		name, connector string
		setup           func()
		steps           []ConnectorOAuthClientRequest
		held            string
		unused          func() string
	}{
		{"new slack record", "slack_bot", nil, slackSteps, held, s.slackAppID},
		{"legacy client-only record", "slack_bot", func() { s.savedBeforeEventsIDs("slack_bot", "mine", "", "") }, slackSteps, held, s.slackAppID},
		{"legacy record with another app", "slack_bot", func() { s.savedBeforeEventsIDs("slack_bot", "mine", s.slackAppID(), "mine-signing") }, slackSteps, held, s.slackAppID},
		{"new linq record", "linq", nil, linqSteps, heldLinq, linqID},
		{"legacy linq record with another id", "linq", func() { s.savedBeforeEventsIDs("linq", "", linqID(), "whsec_mine") }, linqSteps, heldLinq, linqID},
		{"new github record", "github", nil, githubSteps, heldGithub, s.slackAppID},
		{"legacy github client-only record", "github", func() { s.savedBeforeEventsIDs("github", "mine", "", "") }, githubSteps, heldGithub, s.slackAppID},
		{"legacy github record with another app", "github", func() { s.savedBeforeEventsIDs("github", "mine", s.slackAppID(), "") }, githubSteps, heldGithub, s.slackAppID},
		{"new telnyx record", "telnyx", nil, telnyxSteps, heldTelnyx, linqID},
		{"legacy telnyx record with another id", "telnyx", func() { s.savedBeforeEventsIDs("telnyx", "", linqID(), "") }, telnyxSteps, heldTelnyx, linqID},
	} {
		used := s.answersOfPuts(scenario.connector, scenario.setup, scenario.steps, scenario.held)
		fresh := s.answersOfPuts(scenario.connector, scenario.setup, scenario.steps, scenario.unused())
		s.Equal(fresh, used, scenario.name)
	}
	// The holder still gets its own events on its legacy URL, with its own secret.
	record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", held)
	s.Require().NoError(err)
	s.Equal(holder, record.CustomerID)
	s.Equal("their-signing", secret)
	record, secret, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", heldLinq)
	s.Require().NoError(err)
	s.Equal(holder, record.CustomerID)
	s.Equal("whsec_theirs", secret)
}

// A put replaces the record whole: put again without the signing secret, the app takes no
// events, as a put without client_secret drops that one.
func (s *OAuthClientsSuite) TestPuttingTheClientAgainWithoutTheSigningSecretRemovesIt() {
	app := s.slackAppID()
	s.put("slack_bot", slackApp(app, "signing-"+s.utils.uuid()))

	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, ""), &answered))

	s.Equal(app, answered.ProviderAppID)
	_, _, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", app)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *OAuthClientsSuite) TestASigningSecretWithoutAProviderAppIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("slack_bot"), slackApp("", "signing"))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "provider_app_id must not be empty if you set signing_secret")
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// github has no channel, so no route would ever read a signing secret put for it.
func (s *OAuthClientsSuite) TestASigningSecretForAConnectorThatReadsNoAppsEventsIsRefused() {
	sent := confidentialClient("secret")
	sent.ProviderAppID, sent.SigningSecret = s.slackAppID(), "signing"

	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("github"), sent)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "github" does not get events from your own provider app: remove signing_secret`, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "github")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// AI-863: the customer's Linq account is a provider app with no OAuth client. Its webhook
// subscription's signing secret is put alone, and the events route opens it.
func (s *OAuthClientsSuite) TestALinqAccountIsAProviderAppWithoutAClient() {
	app, signing := "line-"+s.utils.uuid(), "whsec_"+s.utils.uuid()

	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: signing}, &answered))

	s.Empty(answered.ClientID)
	s.Equal(app, answered.ProviderAppID)
	s.Empty(answered.EventsURL, "this router has no ROUTER_PUBLIC_URL")
	record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", s.eventsIDOf("linq"))
	s.Require().NoError(err)
	s.Equal(signing, secret)
	s.Equal(s.customerID(), record.CustomerID)
}

// oauth2_code reads the client at every consent, so slack_bot's provider app is still a client.
func (s *OAuthClientsSuite) TestAConnectorConsentedThroughOAuth2CodeNeedsAClientID() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("slack_bot"),
		ConnectorOAuthClientRequest{ProviderAppID: s.slackAppID(), SigningSecret: "signing"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "client_id must not be empty")
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// linq, telnyx and whatsapp read no OAuth client, so a put that sends one stored fields
// nothing reads. Each such field is named, and nothing is stored.
func (s *OAuthClientsSuite) TestAConnectorWithoutOAuth2CodeRefusesEachFieldOfAClient() {
	for _, connector := range []string{"linq", "telnyx"} {
		sent := ConnectorOAuthClientRequest{ClientID: "the-apps-client", ClientSecret: "secret",
			AuthMethod: ConnectorOAuthClientAuthMethod(core.AuthClientSecretPost), ProviderAppID: "line-" + s.utils.uuid(),
			SigningSecret: "whsec_" + s.utils.uuid()}

		status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath(connector), sent)

		unused := `the connector with ID "` + connector + `" takes no OAuth client: remove this field`
		s.Equal(http.StatusBadRequest, status, connector)
		s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "validation_failed", DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
			Message: "validation failed: " + unused + " (body.client_id); " + unused + " (body.client_secret); " +
				unused + " (body.auth_method)",
			ExceptionFields: map[string]string{"client_id": unused, "client_secret": unused, "auth_method": unused},
		}, failure, connector)
		_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), connector)
		s.ErrorIs(err, store.ErrNoConnectorOAuthClient, connector)
	}
}

// A put of the provider app alone over a record that holds its signing secret is refused, since it
// would erase the secret and the events of the app would answer 401.
func (s *OAuthClientsSuite) TestAProviderAppPutWithoutItsSigningSecretKeepsTheStoredOne() {
	s.servePublicURL()
	app, signing := "line-"+s.utils.uuid(), "whsec_"+s.utils.uuid()
	var created, withSecret ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app}, &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: signing}, &withSecret))
	s.NotEmpty(created.EventsURL)
	s.Equal(created.EventsURL, withSecret.EventsURL)
	before, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "linq")
	s.Require().NoError(err)

	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app})

	kept := `the connector with ID "linq" has a signing secret that this put would erase: send signing_secret to replace it`
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "validation_failed", DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		Message:         "validation failed: " + kept + " (body.signing_secret)",
		ExceptionFields: map[string]string{"signing_secret": kept},
	}, failure)
	after, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "linq")
	s.Require().NoError(err)
	s.Equal(before, after, "nothing is written")
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", s.eventsIDOf("linq"))
	s.Require().NoError(err)
	s.Equal(signing, secret)
}

// The refusal names the connector of the put, not a fixed one, and a connector without a client
// is refused the same way.
func (s *OAuthClientsSuite) TestAProviderAppPutThatWouldEraseTheSigningSecretNamesItsOwnConnector() {
	app := "profile-" + s.utils.uuid()
	s.put("telnyx", ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: telnyxSigningSecret})

	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("telnyx"),
		ConnectorOAuthClientRequest{ProviderAppID: app})

	kept := `the connector with ID "telnyx" has a signing secret that this put would erase: send signing_secret to replace it`
	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"signing_secret": kept}, failure.ExceptionFields)
}

// A put of the provider app alone is refused by the write, and the read that tells why the write
// was refused can fail. That is a failure of the router, not a client that cannot be replaced.
func (s *OAuthClientsSuite) TestAProviderAppPutWhoseRefusalCannotBeReadIsAFailure() {
	app := "line-" + s.utils.uuid()
	s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: "whsec_" + s.utils.uuid()})
	s.failQueries(`"coc"."registration" FROM`)

	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app})

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", failure.Code)
}

// Only a record that holds a signing secret refuses the put. A record without one takes it, and a
// put that sends the new secret rotates it.
func (s *OAuthClientsSuite) TestAProviderAppPutWithoutItsSigningSecretIsTakenWhenNoneIsStored() {
	app := "line-" + s.utils.uuid()
	s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: app})
	events := s.eventsIDOf("linq")

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("linq"), ConnectorOAuthClientRequest{ProviderAppID: app}, nil))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: "whsec_1"}, nil))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: "whsec_2"}, nil))

	s.Equal(events, s.eventsIDOf("linq"))
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", events)
	s.Require().NoError(err)
	s.Equal("whsec_2", secret)
}

// Only a put of the provider app alone is refused. A put that sends a client behaves as before:
// slack_bot takes the client and its app without the signing secret, and the stored secret is
// erased.
func (s *OAuthClientsSuite) TestAClientPutWithoutTheSigningSecretStillReplacesIt() {
	app := s.slackAppID()
	s.put("slack_bot", slackApp(app, "old-signing"))
	events := s.eventsIDOf("slack_bot")

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, ""), nil))

	_, _, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", events)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// A put with the signing secret and a put without it run at the same time on a record that has no
// secret. Either order leaves the secret stored. The put without it answers 200 if it ran first and
// 400 if the secret was already saved.
func (s *OAuthClientsSuite) TestAProviderAppPutWithAndWithoutItsSigningSecretNeverEraseTheSecret() {
	app := "line-" + s.utils.uuid()
	for round := range 8 {
		s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: app})
		signing := fmt.Sprintf("whsec_%d_%s", round, s.utils.uuid())
		with := s.serverClient.request(http.MethodPut, oauthClientPath("linq"), ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: signing})
		without := s.serverClient.request(http.MethodPut, oauthClientPath("linq"), ConnectorOAuthClientRequest{ProviderAppID: app})
		var withStatus, withoutStatus int
		var withErr, withoutErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			withStatus, withErr = s.statusOf(with)
		}()
		go func() {
			defer wg.Done()
			<-start
			withoutStatus, withoutErr = s.statusOf(without)
		}()
		close(start)
		wg.Wait()

		s.Require().NoError(withErr)
		s.Require().NoError(withoutErr)
		s.Equal(http.StatusOK, withStatus)
		s.Contains([]int{http.StatusOK, http.StatusBadRequest}, withoutStatus)
		_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", s.eventsIDOf("linq"))
		s.Require().NoError(err, "round %d", round)
		s.Equal(signing, secret, "round %d: the put without it answered %d", round, withoutStatus)
		s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, oauthClientPath("linq"), nil, nil))
	}
}

// The events route finds the app by provider_app_id, so a put without it is refused too.
func (s *OAuthClientsSuite) TestAProviderAppPutWithoutItsIDIsRefused() {
	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("telnyx"),
		ConnectorOAuthClientRequest{SigningSecret: telnyxSigningSecret})

	noEvents := `the connector with ID "telnyx" gets no events without this field: send it`
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "validation_failed", DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		Message:         "validation failed: " + noEvents + " (body.provider_app_id)",
		ExceptionFields: map[string]string{"provider_app_id": noEvents},
	}, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "telnyx")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// A put with a client and without the signing secret is refused for the client alone, since the
// signing secret may come later.
func (s *OAuthClientsSuite) TestAWhatsAppPutWithAClientAndNoSigningSecretNamesTheClientOnly() {
	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("whatsapp"),
		ConnectorOAuthClientRequest{ClientID: "the-apps-client", ProviderAppID: "1" + strings.Repeat("0", 14)})

	unused := `the connector with ID "whatsapp" takes no OAuth client: remove this field`
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "validation_failed", DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		Message:         "validation failed: " + unused + " (body.client_id)",
		ExceptionFields: map[string]string{"client_id": unused},
	}, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "whatsapp")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// A put with only the provider app creates the record, and a second put replaces it.
func (s *OAuthClientsSuite) TestAProviderAppAloneIsCreatedThenReplaced() {
	sent := ConnectorOAuthClientRequest{ProviderAppID: "profile-" + s.utils.uuid(), SigningSecret: telnyxSigningSecret}

	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("telnyx"), sent, nil))
	events := s.eventsIDOf("telnyx")
	sent.SigningSecret = "cm90YXRlZA=="
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("telnyx"), sent, nil))

	s.Equal(events, s.eventsIDOf("telnyx"), "a rotated secret keeps the events URL")
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "telnyx", events)
	s.Require().NoError(err)
	s.Equal("cm90YXRlZA==", secret)
}

// Linq gives its signing secret only after the events URL is set at Linq, so a put of the provider
// app alone answers with the record's own events URL, and GET shows the same URL.
func (s *OAuthClientsSuite) TestAProviderAppPutAloneAnswersWithItsOwnEventsURL() {
	s.servePublicURL()
	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid()}, &answered))
	var stored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, &stored))

	s.Equal(s.eventsURL("linq", s.eventsIDOf("linq")), answered.EventsURL)
	s.Equal(answered.EventsURL, stored.EventsURL)
	s.False(stored.HasSigningSecret)
}

func (s *OAuthClientsSuite) TestPuttingTheSigningSecretLaterKeepsTheEventsURL() {
	s.servePublicURL()
	app, signing := "line-"+s.utils.uuid(), "whsec_"+s.utils.uuid()
	var first, second ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app}, &first))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: signing}, &second))

	s.Equal(s.eventsURL("linq", s.eventsIDOf("linq")), first.EventsURL)
	s.Equal(first.EventsURL, second.EventsURL)
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", s.eventsIDOf("linq"))
	s.Require().NoError(err)
	s.Equal(signing, secret)
}

// A put that keeps the provider app of a record saved before events ids keeps the record on its
// provider app URL, so the URL set up at the provider keeps working after a secret rotation.
func (s *OAuthClientsSuite) TestARecordSavedBeforeEventsIDsKeepsItsProviderAppURL() {
	s.servePublicURL()
	legacy := s.providerApp("slack_bot", core.ClientCustomer, "client-secret", "old-signing")
	legacyURL := s.eventsURL("slack_bot", legacy.ProviderAppID)
	var before StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("slack_bot"), nil, &before))

	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"),
		slackApp(legacy.ProviderAppID, "rotated-signing"), &answered))

	s.Equal(legacyURL, before.EventsURL)
	s.Equal(legacyURL, answered.EventsURL)
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", legacy.ProviderAppID)
	s.Require().NoError(err)
	s.Equal("rotated-signing", secret)
}

// A put that changes the provider app of a record saved before events ids moves the record to its
// own events URL. The old URL stops serving it, and the new one opens the secret put with it.
func (s *OAuthClientsSuite) TestAPutOfAnotherProviderAppMovesARecordSavedBeforeEventsIDsToItsOwnURL() {
	s.servePublicURL()
	legacy := s.providerApp("slack_bot", core.ClientCustomer, "client-secret", "old-signing")
	moved := s.slackAppID()

	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"),
		slackApp(moved, "new-signing"), &answered))

	events := s.eventsIDOf("slack_bot")
	s.Equal(s.eventsURL("slack_bot", events), answered.EventsURL)
	for _, old := range []string{legacy.ProviderAppID, moved} {
		_, _, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", old)
		s.ErrorIs(err, store.ErrNoConnectorOAuthClient, old)
	}
	record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", events)
	s.Require().NoError(err)
	s.Equal("new-signing", secret)
	s.Equal(moved, record.ProviderAppID)
}

// A put without provider_app_id leaves the record without an events URL, and a later put of a
// provider app gets a new one.
func (s *OAuthClientsSuite) TestAPutWithoutTheProviderAppClearsTheEventsURL() {
	s.servePublicURL()
	app := s.slackAppID()
	var first, cleared, again ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, ""), &first))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp("", ""), &cleared))
	var stored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("slack_bot"), nil, &stored))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, ""), &again))

	s.Empty(cleared.EventsURL)
	s.Empty(stored.EventsURL)
	s.NotEmpty(first.EventsURL)
	s.NotEmpty(again.EventsURL)
	s.NotEqual(first.EventsURL, again.EventsURL)
}

// github gets no events from the app's own provider app, so its record shows no events URL.
func (s *OAuthClientsSuite) TestARecordOfAConnectorThatGetsNoEventsHasNoEventsURL() {
	s.servePublicURL()
	sent := confidentialClient("secret")
	sent.ProviderAppID = s.slackAppID()
	var answered ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("github"), sent, &answered))
	var stored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("github"), nil, &stored))

	s.Equal(sent.ProviderAppID, stored.ProviderAppID)
	s.Empty(answered.EventsURL)
	s.Empty(stored.EventsURL)
}

// github gets no events from the app's own provider app, but its record still gets an events id,
// so no record of any connector is held by the app that named its provider app first.
func (s *OAuthClientsSuite) TestARecordOfAConnectorThatGetsNoEventsGetsAnEventsID() {
	sent := confidentialClient("secret")
	sent.ProviderAppID = s.slackAppID()

	s.put("github", sent)

	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "github")
	s.Require().NoError(err)
	s.Equal(sent.ProviderAppID, record.ProviderAppID)
	s.Len(record.EventsID, 26)
}

// Two apps may save the same provider app id of a connector that gets no events too: both answer
// 201, without an events URL, and each record holds its own events id.
func (s *OAuthClientsSuite) TestTwoAppsSaveTheSameProviderAppOfAConnectorThatGetsNoEvents() {
	s.servePublicURL()
	sent := confidentialClient("secret")
	sent.ProviderAppID = s.slackAppID()
	var first, second ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("github"), sent, &first))
	firstID := s.eventsIDOf("github")
	s.useApp(s.data.createApp())

	status := s.serverClient.do(http.MethodPut, oauthClientPath("github"), sent, &second)

	s.Equal(http.StatusCreated, status)
	s.Equal(sent.ProviderAppID, second.ProviderAppID)
	s.Empty(first.EventsURL)
	s.Empty(second.EventsURL)
	s.NotEqual(firstID, s.eventsIDOf("github"))
}

func (s *OAuthClientsSuite) TestAProviderAppAloneIsRefusedForAConnectorThatGetsNoEvents() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("github"),
		ConnectorOAuthClientRequest{ProviderAppID: s.slackAppID()})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`client_id must not be empty: for a connector that does not use "oauth2_code", `+
		"you can set only provider_app_id and signing_secret", failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "github")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// Only the router makes an events id, so a put that names one is refused.
func (s *OAuthClientsSuite) TestAPutCannotNameItsEventsID() {
	for _, name := range []string{"events_id", "events_url"} {
		status := s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
			map[string]string{"provider_app_id": "line-" + s.utils.uuid(), name: rand.Text()}, nil)

		s.Equal(http.StatusBadRequest, status, name)
		_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "linq")
		s.ErrorIs(err, store.ErrNoConnectorOAuthClient, name)
	}
}

// A put without client_id on an oauth2_code connector still answers with the same 400.
func (s *OAuthClientsSuite) TestAnOAuth2CodePutWithoutAClientIDAnswersAsOnBase() {
	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("slack_bot"),
		ConnectorOAuthClientRequest{ProviderAppID: s.slackAppID()})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "invalid_request", DocURL: "https://getstream.io/agents/docs/api/errors/#invalid_request",
		Message: `client_id must not be empty: for a connector that does not use "oauth2_code", ` +
			"you can set only provider_app_id and signing_secret"}, failure)
}

func (s *OAuthClientsSuite) TestAProviderAppThatIsADotSegmentIsRefused() {
	for _, app := range []string{".", ".."} {
		status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("slack_bot"), slackApp(app, "signing"))

		s.Equal(http.StatusBadRequest, status, app)
		s.Contains(failure, `provider_app_id must not be "." or ".."`, app)
	}
}

func (s *OAuthClientsSuite) TestAProviderAppOutsideUnreservedCharactersIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPut, oauthClientPath("slack_bot"), slackApp("A012/ABCD", "signing"))

	s.Equal(http.StatusBadRequest, status)
}

// linear's client.registration is [dcr], so it takes no app's own client. github's is
// [operator, customer], which the other tests put a client for.
func (s *OAuthClientsSuite) TestAConnectorThatDoesNotListCustomerRefusesTheAppsOwnClient() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("linear"), confidentialClient("secret"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "linear" does not accept your own OAuth client`, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "linear")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *OAuthClientsSuite) TestAPublicClientTakesNoSecret() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("github"),
		ConnectorOAuthClientRequest{ClientID: "public", ClientSecret: "a-secret", AuthMethod: "none"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `client_secret must be empty for the auth method "none"`)
}

func (s *OAuthClientsSuite) TestAPublicClientIsStoredWithoutASecret() {
	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("github"),
		ConnectorOAuthClientRequest{ClientID: "public", AuthMethod: "none"}, nil))

	found, ok, err := s.lookup("github", core.ClientCustomer)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: "public", AuthMethod: core.AuthNone}, found)
}

func (s *OAuthClientsSuite) TestASecretMethodNeedsASecret() {
	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath("github"),
		ConnectorOAuthClientRequest{ClientID: "confidential", AuthMethod: "client_secret_basic"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`client_secret must not be empty for the auth method "client_secret_basic"`, failure)
}

func (s *OAuthClientsSuite) TestAMethodNeedingAKeyIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPut, oauthClientPath("github"),
		map[string]string{"client_id": "keyed", "auth_method": "private_key_jwt"})

	s.Equal(http.StatusBadRequest, status)
}

func (s *OAuthClientsSuite) TestAConnectorWhoseMethodNeedsAKeyRefusesAClientThatLeavesTheMethodOut() {
	id := s.customConnector("  registration: [customer]\n  auth_method: private_key_jwt\n  alg: PS256")

	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath(id), confidentialClient("secret"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`your own OAuth client cannot use the auth method "private_key_jwt" of the connector: `+
		`set auth_method to "none", "client_secret_basic" or "client_secret_post"`, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), id)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *OAuthClientsSuite) TestAClientIDOutsidePrintableASCIIIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPut, oauthClientPath("github"),
		ConnectorOAuthClientRequest{ClientID: "tab\there", ClientSecret: "secret"})

	s.Equal(http.StatusBadRequest, status)
}

func (s *OAuthClientsSuite) TestAnUnknownConnectorIsNotFound() {
	id := "custom_nothing_" + strings.ReplaceAll(s.utils.uuid(), "-", "")

	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath(id), confidentialClient("secret"))

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "`+id+`" does not exist`, failure)
}

// An app Stream marks internal saves the client its staff registered for the internal
// connector, and any other app is told there is no such connector.
func (s *OAuthClientsSuite) TestAnAppMarkedInternalSavesTheInternalConnectorsClient() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))

	var created ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath(internaltest.ID),
		confidentialClient("secret-"+s.utils.uuid()), &created))
	s.Equal(ConnectorClientRegistrationMethod(core.ClientCustomer), created.Registration)
	s.Equal("the-apps-client", created.ClientID)
}

// The record of an internal connector stays readable after the app loses internal_connectors, as
// it was before events URLs.
func (s *OAuthClientsSuite) TestReadingARecordOfAConnectorTheAppNoLongerSeesStillAnswers() {
	s.servePublicURL()
	app := s.slackAppID()
	_, err := s.store.GlobalDB().ExecContext(context.Background(), `INSERT INTO connector_oauth_clients
    (customer_id, connector_id, registration, client_id, provider_app_id) VALUES (?, ?, 'customer', 'the-apps-client', ?)`,
		s.customerID(), internaltest.ID, app)
	s.Require().NoError(err)

	var stored StoredConnectorOAuthClient
	status := s.serverClient.do(http.MethodGet, oauthClientPath(internaltest.ID), nil, &stored)

	s.Equal(http.StatusOK, status)
	s.Equal(app, stored.ProviderAppID)
	s.Empty(stored.EventsURL)
	s.Empty(s.eventsURLUnreadLines(internaltest.ID), "an app that cannot see the connector is no failure")
}

// A GET read no connector before events URLs, so one that cannot be read still answers the record.
// Every record with a provider app saved by this release has an events id, so the record keeps its events URL.
// The router logs the failure once.
func (s *OAuthClientsSuite) TestReadingTheClientWhenTheConnectorCannotBeReadStillAnswersItsEventsURL() {
	s.servePublicURL()
	app := "line-" + s.utils.uuid()
	s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: app})
	eventsURL := s.eventsURL("linq", s.eventsIDOf("linq"))
	s.failQueries(`FROM "connector_definitions"`)

	var stored StoredConnectorOAuthClient
	status := s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, &stored)

	s.Equal(http.StatusOK, status)
	s.Equal(app, stored.ProviderAppID)
	s.Equal(eventsURL, stored.EventsURL)
	logged := s.eventsURLUnreadLines("linq")
	s.Require().Len(logged, 1)
	s.Contains(logged[0], "level=WARN")
}

// A record saved before events ids may be of a connector that gets no events, so when the connector
// cannot be read its GET answers as before events URLs: without one. The router logs the failure
// once.
func (s *OAuthClientsSuite) TestReadingARecordSavedBeforeEventsIDsWhenTheConnectorCannotBeReadAnswersWithoutItsEventsURL() {
	s.servePublicURL()
	app := "line-" + s.utils.uuid()
	s.savedBeforeEventsIDs("linq", "", app, "whsec_saved")
	s.failQueries(`FROM "connector_definitions"`)

	var stored StoredConnectorOAuthClient
	status := s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, &stored)

	s.Equal(http.StatusOK, status)
	s.Equal(app, stored.ProviderAppID)
	s.True(stored.HasSigningSecret)
	s.Empty(stored.EventsURL)
	logged := s.eventsURLUnreadLines("linq")
	s.Require().Len(logged, 1)
	s.Contains(logged[0], "level=WARN")
}

// A record of a connector that gets no events has an events id like every record saved by this
// release, so when the connector cannot be read its GET answers the events URL of that id. The
// router logs the failure once.
func (s *OAuthClientsSuite) TestReadingAClientOfAConnectorThatGetsNoEventsWhenTheConnectorCannotBeReadAnswersItsEventsURL() {
	s.servePublicURL()
	sent := confidentialClient("secret")
	sent.ProviderAppID = s.slackAppID()
	s.put("github", sent)
	eventsURL := s.eventsURL("github", s.eventsIDOf("github"))
	s.failQueries(`FROM "connector_definitions"`)

	var stored StoredConnectorOAuthClient
	status := s.serverClient.do(http.MethodGet, oauthClientPath("github"), nil, &stored)

	s.Equal(http.StatusOK, status)
	s.Equal(sent.ProviderAppID, stored.ProviderAppID)
	s.Equal(eventsURL, stored.EventsURL)
	s.Len(s.eventsURLUnreadLines("github"), 1)
}

// A record that names no provider app has no events URL, so reading it needs no connector.
func (s *OAuthClientsSuite) TestReadingAClientWithoutAProviderAppNeedsNoConnectorRead() {
	s.servePublicURL()
	s.put("github", confidentialClient("secret-"+s.utils.uuid()))
	s.failQueries(`FROM "connector_definitions"`)

	var stored StoredConnectorOAuthClient
	status := s.serverClient.do(http.MethodGet, oauthClientPath("github"), nil, &stored)

	s.Equal(http.StatusOK, status)
	s.Equal("github", stored.ConnectorID)
	s.Empty(stored.EventsURL)
	s.Empty(s.eventsURLUnreadLines("github"))
}

// Every GET of a record with a provider app reads the connector again while the store is down, so the
// line logs once a minute for each app, and another app's GET still logs its own.
func (s *OAuthClientsSuite) TestTheLineOfAConnectorThatCannotBeReadIsLoggedOncePerApp() {
	first, second := s.data.createApp(), s.data.createApp()
	for _, app := range []testApp{first, second} {
		s.useApp(app)
		s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid()})
	}
	s.failQueries(`FROM "connector_definitions"`)

	for _, app := range []testApp{first, first, first, second, second} {
		s.useApp(app)
		s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, nil))
	}

	s.useApp(first)
	s.Len(s.eventsURLUnreadLines("linq"), 1)
	s.useApp(second)
	s.Len(s.eventsURLUnreadLines("linq"), 1)
}

// A caller that hangs up while the connector is read is no failure of the router: nothing is logged,
// and the minute of its line is not used up, so a GET that fails afterwards logs.
func (s *OAuthClientsSuite) TestACallerThatHangsUpOnTheConnectorReadIsNotLogged() {
	s.servePublicURL()
	s.put("linq", ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid()})
	ctx, hangUp := context.WithCancel(s.T().Context())
	s.hangUpOnQuery(`FROM "connector_definitions"`, hangUp)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, s.serverClient.requestURL("", oauthClientPath("linq")), nil)
	request.Header = s.serverClient.header
	answer := httptest.NewRecorder()

	s.server.Config.Handler.ServeHTTP(answer, request)

	s.Equal(http.StatusOK, answer.Code)
	s.Empty(s.eventsURLUnreadLines("linq"))
	s.failing.hangUp.Store(nil)
	s.failQueries(`FROM "connector_definitions"`)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, nil))
	s.Len(s.eventsURLUnreadLines("linq"), 1)
}

func (s *OAuthClientsSuite) TestAnAppNotMarkedInternalCannotSaveTheInternalConnectorsClient() {
	for _, settings := range []store.AppSettings{{}, {InternalConnectors: new(false)}} {
		s.useApp(s.data.createAppAdmitting(settings))
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodPut, oauthClientPath(internaltest.ID),
			confidentialClient("secret-"+s.utils.uuid()), nil))
		_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), internaltest.ID)
		s.ErrorIs(err, store.ErrNoConnectorOAuthClient, "nothing stored")
	}
}

func (s *OAuthClientsSuite) TestOnlyTheAppsBackendMayReadTheOAuthClient() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		s.put("github", confidentialClient("secret-"+s.utils.uuid()))
		return as.do(http.MethodGet, oauthClientPath("github"), nil, nil)
	})
}

// AI-990 F15: a read says which client and app are stored and whether each secret is, and
// carries neither secret.
func (s *OAuthClientsSuite) TestReadingTheClientSaysWhichSecretsAreStoredAndShowsNone() {
	app, clientSecret, signing := s.slackAppID(), "never-shown-"+s.utils.uuid(), "never-shown-signing-"+s.utils.uuid()
	sent := slackApp(app, signing)
	sent.ClientSecret = clientSecret
	var put ConnectorOAuthClient
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack_bot"), sent, &put))

	status, body := s.serverClient.call(http.MethodGet, oauthClientPath("slack_bot"), nil)

	s.Require().Equal(http.StatusOK, status, string(body))
	var read StoredConnectorOAuthClient
	s.Require().NoError(json.Unmarshal(body, &read))
	s.Equal(StoredConnectorOAuthClient{
		ConnectorID: "slack_bot", Registration: ConnectorClientRegistrationMethod(core.ClientCustomer),
		ClientID: "the-apps-client", ProviderAppID: app, HasClientSecret: true, HasSigningSecret: true,
		CreatedAt: put.CreatedAt, UpdatedAt: put.UpdatedAt,
	}, read)
	s.NotContains(string(body), clientSecret)
	s.NotContains(string(body), signing)
}

func (s *OAuthClientsSuite) TestReadingAPublicClientSaysNoSecretIsStored() {
	s.put("github", ConnectorOAuthClientRequest{ClientID: "public", AuthMethod: "none"})

	var read StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("github"), nil, &read))

	s.Equal("public", read.ClientID)
	s.Equal(ConnectorOAuthClientAuthMethod(core.AuthNone), read.AuthMethod)
	s.False(read.HasClientSecret)
	s.False(read.HasSigningSecret)
}

func (s *OAuthClientsSuite) TestReadingTheClientTheRouterCreatedSaysItIsManaged() {
	id := s.customConnector("  registration: [managed, customer]")
	record := s.providerApp(id, core.ClientManaged, "the-routers-secret", "")

	var read StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(id), nil, &read))

	s.Equal(ConnectorClientRegistrationMethod(core.ClientManaged), read.Registration)
	s.Equal("created-by-the-router", read.ClientID)
	s.Equal(record.ProviderAppID, read.ProviderAppID)
	s.True(read.HasClientSecret)
	s.False(read.HasSigningSecret)
}

func (s *OAuthClientsSuite) TestReadingAConnectorWithoutAClientIsNotFound() {
	status, failure := s.serverClient.failure(http.MethodGet, oauthClientPath("github"), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "github" has no stored OAuth client or provider app`, failure)

	s.put("github", confidentialClient("secret"))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, oauthClientPath("github"), nil, nil))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath("github"), nil, nil), "removed")
}

func (s *OAuthClientsSuite) TestAnotherAppCannotReadTheAppsClient() {
	s.put("github", confidentialClient("secret"))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, oauthClientPath("github"), nil, nil)
	})
}

func (s *OAuthClientsSuite) TestAnotherAppCannotSetAClientForTheAppsCustomConnector() {
	id := s.customConnector("  registration: [customer]")

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPut, oauthClientPath(id), confidentialClient("secret"), nil)
	})
}

func (s *OAuthClientsSuite) TestAnotherAppCannotRemoveTheAppsClient() {
	s.put("github", confidentialClient("secret"))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodDelete, oauthClientPath("github"), nil, nil)
	})
	_, ok, err := s.lookup("github", core.ClientCustomer)
	s.Require().NoError(err)
	s.True(ok, "still the app's")
}

func (s *OAuthClientsSuite) TestRemovingTheClientForgetsIt() {
	s.put("github", confidentialClient("secret"))

	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, oauthClientPath("github"), nil, nil))

	_, ok, err := s.lookup("github", core.ClientCustomer)
	s.Require().NoError(err)
	s.False(ok)
	status, failure := s.serverClient.failure(http.MethodDelete, oauthClientPath("github"), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(`no OAuth client is set for the connector with ID "github"`, failure)
}

func (s *OAuthClientsSuite) TestTheOperatorsClientForTheAppCannotBeReplacedThroughTheAPI() {
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: "github", Registration: core.ClientOperator, ClientID: "operators",
	})

	s.Require().NoError(err)

	s.Equal(http.StatusConflict, s.serverClient.do(http.MethodPut, oauthClientPath("github"), confidentialClient("secret"), nil))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodDelete, oauthClientPath("github"), nil, nil))
	found, ok, err := s.lookup("github", core.ClientOperator)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("operators", found.ID)
}

func (s *OAuthClientsSuite) TestTheLookupFindsTheAppsOwnClientWithTheSecretPutLast() {
	s.put("github", ConnectorOAuthClientRequest{ClientID: "the-apps", ClientSecret: "first", AuthMethod: "client_secret_post"})
	s.put("github", ConnectorOAuthClientRequest{ClientID: "the-apps", ClientSecret: "rotated", AuthMethod: "client_secret_post"})

	found, ok, err := s.lookup("github", core.ClientCustomer)

	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: "the-apps", Secret: "rotated", AuthMethod: core.AuthClientSecretPost}, found)
}

func (s *OAuthClientsSuite) TestTheAppsOwnClientNeverStandsInForTheOperators() {
	s.put("github", confidentialClient("the-apps-secret"))
	environment := map[string]string{"GITHUB_MCP_CLIENT_ID": "operators", "GITHUB_MCP_CLIENT_SECRET": "operators-secret"}
	lookup := ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })

	found, ok, err := lookup(context.Background(), core.ConnectionRef{CustomerID: s.customerID()}, githubManifest(), core.ClientOperator)

	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: "operators", Secret: "operators-secret"}, found, "the environment's, read by client.env GITHUB")
	_, ok, err = s.lookup("github", core.ClientOperator)
	s.Require().NoError(err)
	s.False(ok, "no operator client in an empty environment")
}

// slack_bot's events are signed with the Slack app's own secret, so they reach only the app
// whose record names that Slack app. Stream's bot from the environment therefore goes only to
// the app staff gave it. slack and github keep the environment's client.
func (s *OAuthClientsSuite) TestStreamsBotFromTheEnvironmentGoesOnlyToTheAppWithItsRecord() {
	environment := map[string]string{
		"SLACK_BOT_MCP_CLIENT_ID": "streams-bot", "SLACK_BOT_MCP_CLIENT_SECRET": "streams-bot-secret",
		"SLACK_MCP_CLIENT_ID": "streams-slack", "SLACK_MCP_CLIENT_SECRET": "streams-slack-secret",
		"GITHUB_MCP_CLIENT_ID": "operators", "GITHUB_MCP_CLIENT_SECRET": "operators-secret",
	}
	lookup := ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })

	_, found, err := lookup(context.Background(), s.ref(), s.resolved("slack_bot"), core.ClientOperator)
	s.Require().NoError(err)
	s.False(found, "an app without the operator's record")
	slack, found, err := lookup(context.Background(), s.ref(), s.resolved("slack"), core.ClientOperator)
	s.Require().NoError(err)
	s.True(found)
	s.Equal(oauth2code.Client{ID: "streams-slack", Secret: "streams-slack-secret"}, slack)
	github, found, err := lookup(context.Background(), s.ref(), s.resolved("github"), core.ClientOperator)
	s.Require().NoError(err)
	s.True(found)
	s.Equal(oauth2code.Client{ID: "operators", Secret: "operators-secret"}, github)

	record := s.providerApp("slack_bot", core.ClientOperator, "streams-bot-secret", "streams-bot-signing")
	bot, found, err := lookup(context.Background(), s.ref(), s.resolved("slack_bot"), core.ClientOperator)
	s.Require().NoError(err)
	s.True(found, "the app staff gave Stream's bot")
	s.Equal(oauth2code.Client{ID: record.ClientID, Secret: "streams-bot-secret", AuthMethod: record.AuthMethod}, bot)
}

// HubSpot's token endpoint takes client_secret_post alone, so a client without a secret used to
// be stored and then refused at every consent.
func (s *OAuthClientsSuite) TestAHubSpotClientNeedsASecret() {
	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("hubspot"),
		ConnectorOAuthClientRequest{ClientID: "the-apps-client"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "invalid_request", DocURL: "https://getstream.io/agents/docs/api/errors/#invalid_request",
		Message: `client_secret must not be empty for the auth method "client_secret_post"`}, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "hubspot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("hubspot"), confidentialClient("secret"), nil))
}

// Gong's token endpoint takes client_secret_basic or client_secret_post, both with a secret, so
// a client without one used to be stored and then refused at every consent.
func (s *OAuthClientsSuite) TestAGongClientNeedsASecret() {
	status, failure := s.serverClient.failureDetail(http.MethodPut, oauthClientPath("gong"),
		ConnectorOAuthClientRequest{ClientID: "the-apps-client"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "invalid_request", DocURL: "https://getstream.io/agents/docs/api/errors/#invalid_request",
		Message: `client_secret must not be empty for the auth method "client_secret_basic"`}, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "gong")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("gong"), confidentialClient("secret"), nil))
}

// TestACustomDefinitionNamingTheOperatorsClientNeverGetsItFromTheEnvironment: a custom
// definition stored with registration operator and client.env GITHUB, as an import stored them
// before it was held to the API's rules, gets no client. The built-in github, with the same
// client.env, gets the environment's.
func (s *OAuthClientsSuite) TestACustomDefinitionNamingTheOperatorsClientNeverGetsItFromTheEnvironment() {
	environment := map[string]string{"GITHUB_MCP_CLIENT_ID": "operators", "GITHUB_MCP_CLIENT_SECRET": "operators-secret"}
	lookup := ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })
	custom := "custom_imported" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.storeDefinition(custom, custom, `{"registration": ["operator"], "auth_method": "client_secret_post", "env": "GITHUB"}`)

	_, customFound, customErr := lookup(context.Background(), s.ref(), s.resolved(custom), core.ClientOperator)
	builtin, builtinFound, builtinErr := lookup(context.Background(), s.ref(), s.resolved("github"), core.ClientOperator)

	s.Require().NoError(customErr)
	s.False(customFound, "a custom definition's manifest is its customer's")
	s.Require().NoError(builtinErr)
	s.True(builtinFound)
	s.Equal(oauth2code.Client{ID: "operators", Secret: "operators-secret"}, builtin)
}

// TestACustomDefinitionNamedAsABuiltInNeverGetsTheOperatorsRecord: a custom definition whose
// manifest's id is github's finds no record of the operator's app kept for the app's github,
// which the built-in finds.
func (s *OAuthClientsSuite) TestACustomDefinitionNamedAsABuiltInNeverGetsTheOperatorsRecord() {
	s.providerApp("github", core.ClientOperator, "operators-record-secret", "")
	custom := "custom_imported" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.storeDefinition(custom, "github", `{"registration": ["operator"], "auth_method": "client_secret_post"}`)
	lookup := ConnectorClients(s.store, s.sealer, nil, func(string) string { return "" })

	_, customFound, customErr := lookup(context.Background(), s.ref(), s.resolved(custom), core.ClientOperator)
	builtin, builtinFound, builtinErr := lookup(context.Background(), s.ref(), s.resolved("github"), core.ClientOperator)

	s.Require().NoError(customErr)
	s.False(customFound, "the record is the built-in's")
	s.Require().NoError(builtinErr)
	s.True(builtinFound)
	s.Equal("operators-record-secret", builtin.Secret)
}

func (s *OAuthClientsSuite) TestASecretMovedToAnotherConnectorDoesNotOpen() {
	s.put("github", confidentialClient("github-secret"))
	s.put("gong", confidentialClient("gong-secret"))

	s.moveSecret(s.customerID(), "github", s.customerID(), "gong")

	_, _, err := s.lookup("gong", core.ClientCustomer)
	s.ErrorContains(err, "does not open")
}

func (s *OAuthClientsSuite) TestASecretMovedToAnotherAppDoesNotOpen() {
	s.put("github", confidentialClient("first-apps-secret"))
	first := s.customerID()
	s.useApp(s.data.createApp())
	s.put("github", confidentialClient("second-apps-secret"))

	s.moveSecret(first, "github", s.customerID(), "github")

	_, _, err := s.lookup("github", core.ClientCustomer)
	s.ErrorContains(err, "does not open")
}

func (s *OAuthClientsSuite) TestTheLookupFindsTheClientTheRouterCreatedForTheApp() {
	id := s.customConnector("  registration: [managed, customer]")
	s.providerApp(id, core.ClientManaged, "the-routers-secret", "")

	found, ok, err := s.lookup(id, core.ClientManaged)

	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: "created-by-the-router", Secret: "the-routers-secret", AuthMethod: core.AuthClientSecretPost}, found)
	_, ok, err = s.lookup(id, core.ClientCustomer)
	s.Require().NoError(err)
	s.False(ok, "the router's app is not the app's own")
}

func (s *OAuthClientsSuite) TestTheClientTheRouterCreatedCannotBeReplacedThroughTheAPI() {
	id := s.customConnector("  registration: [managed, customer]")
	s.providerApp(id, core.ClientManaged, "the-routers-secret", "")

	status, failure := s.serverClient.failure(http.MethodPut, oauthClientPath(id), confidentialClient("secret"))

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "the router created")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodDelete, oauthClientPath(id), nil, nil))
	found, ok, err := s.lookup(id, core.ClientManaged)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("created-by-the-router", found.ID)
}

func (s *OAuthClientsSuite) TestASigningSecretIsOpenedOnlyForTheProviderAppItSignsFor() {
	first := s.providerApp("github", core.ClientCustomer, "first-client-secret", "first-signing-secret")
	s.useApp(s.data.createApp())
	second := s.providerApp("github", core.ClientCustomer, "second-client-secret", "second-signing-secret")

	record, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "github", first.ProviderAppID)
	s.Require().NoError(err)
	s.Equal(first.CustomerID, record.CustomerID)
	s.Equal("first-signing-secret", secret)

	record, secret, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "github", second.ProviderAppID)
	s.Require().NoError(err)
	s.Equal(second.CustomerID, record.CustomerID)
	s.Equal("second-signing-secret", secret)

	_, _, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "github", "A"+strings.ReplaceAll(s.utils.uuid(), "-", ""))
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, _, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "gong", first.ProviderAppID)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient, "the app is github's")
}

func (s *OAuthClientsSuite) TestASigningSecretMovedToAnotherProviderAppDoesNotOpen() {
	first := s.providerApp("github", core.ClientCustomer, "first-client-secret", "first-signing-secret")
	s.useApp(s.data.createApp())
	second := s.providerApp("github", core.ClientCustomer, "second-client-secret", "second-signing-secret")

	_, err := s.store.GlobalDB().ExecContext(context.Background(), `
UPDATE connector_oauth_clients AS target
SET signing_secret_sealed = source.signing_secret_sealed, signing_kek_version = source.signing_kek_version
FROM connector_oauth_clients AS source
WHERE source.connector_id = 'github' AND source.provider_app_id = ?
  AND target.connector_id = 'github' AND target.provider_app_id = ?`, first.ProviderAppID, second.ProviderAppID)
	s.Require().NoError(err)

	_, _, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "github", second.ProviderAppID)
	s.ErrorContains(err, "does not open")
}

func (s *OAuthClientsSuite) TestAProviderAppWithoutASigningSecretIsNotFound() {
	app := s.providerApp("github", core.ClientCustomer, "client-secret", "")

	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "github", app.ProviderAppID)

	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	s.Empty(secret, "no event verifies under an empty key")
}

func (s *OAuthClientsSuite) TestASigningSecretSealedUnderAnOlderKeyIsSealedAgainOnUse() {
	app := s.providerApp("github", core.ClientCustomer, "client-secret", "signing-secret")
	rotated := s.rotatedKeyring()

	record, secret, err := ProviderApp(context.Background(), s.store, rotated, nil, "github", app.ProviderAppID)

	s.Require().NoError(err)
	s.Equal("signing-secret", secret)
	resealSigningSecret(context.Background(), s.store, rotated, nil, record, secret)
	found, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "github")
	s.Require().NoError(err)
	s.Equal(2, found.SigningKEKVersion)
	_, secret, err = ProviderApp(context.Background(), s.store, s.onlyTheNewKey(), nil, "github", app.ProviderAppID)
	s.Require().NoError(err, "the old key can go")
	s.Equal("signing-secret", secret)
}

func (s *OAuthClientsSuite) TestAClientSecretSealedUnderAnOlderKeyIsSealedAgainOnUse() {
	id := s.customConnector("  registration: [managed]")
	s.providerApp(id, core.ClientManaged, "the-routers-secret", "")
	lookup := func(secrets *auth.Sealer) (oauth2code.Client, bool, error) {
		return ConnectorClients(s.store, secrets, nil, func(string) string { return "" })(context.Background(),
			core.ConnectionRef{CustomerID: s.customerID()}, core.ResolvedManifest{ConnectorID: id}, core.ClientManaged)
	}

	found, ok, err := lookup(s.rotatedKeyring())

	s.Require().NoError(err)
	s.True(ok)
	s.Equal("the-routers-secret", found.Secret)
	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(2, record.KEKVersion)
	found, _, err = lookup(s.onlyTheNewKey())
	s.Require().NoError(err, "the old key can go")
	s.Equal("the-routers-secret", found.Secret)
}

// A refresh uses the client that issued the grant, so a grant from revision 7 still refreshes with
// Stream's client after the app puts its own Slack app. Revision 14 marks 7 broken, so the resolver
// never refreshes such a connection. This test calls the scheme directly.
func (s *OAuthClientsSuite) TestASlackConnectionFromRevisionSevenRefreshesWithStreamsClientAfterTheAppPutsItsOwn() {
	srv := fakeprovider.New(s.T(), fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	environment := map[string]string{"SLACK_MCP_CLIENT_ID": srv.ClientID, "SLACK_MCP_CLIENT_SECRET": srv.ClientSecret}
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: srv.Client(), PublicEndpoint: loopbackOrPublic,
		Clients: ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })})
	s.Require().NoError(err)
	seven, ref := s.slackRevisionSevenAt(srv), s.ref()
	out, err := scheme.Begin(context.Background(), core.BeginInput{Ref: ref, Manifest: seven, RedirectURI: fakeprovider.RedirectURI})
	s.Require().NoError(err)
	callback, err := srv.Consent(out.AuthorizeURL)
	s.Require().NoError(err)
	stored, _, err := scheme.Complete(context.Background(), core.CompleteInput{Ref: ref, Manifest: seven, State: out.State, Query: callback.Query()})
	s.Require().NoError(err)
	s.put("slack", confidentialClient("the-apps-secret"))

	_, renewed, err := scheme.Retrieve(context.Background(), stored, seven, core.RetrieveOptions{ValidUntil: time.Now().Add(24 * time.Hour)})

	s.Require().NoError(err)
	s.Equal(1, srv.Refreshes())
	s.NotEmpty(renewed.Payload, "a refresh stores the rotated token")
}

// slackRevisionSevenAt is the built-in slack at revision 7, which listed only Stream's client,
// resolved as a connection pinned to it reads it, with every endpoint at srv.
func (s *OAuthClientsSuite) slackRevisionSevenAt(srv *fakeprovider.Server) core.ResolvedManifest {
	raw, err := os.ReadFile(filepath.Join("..", "store", "testdata", "slack-revision-7.yaml"))
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	seven, err := store.ConnectorDefinition{CustomerID: store.BuiltinCustomer, ID: "slack", Revision: 7, Name: manifest.Name,
		Manifest: manifest}.Resolve(oauth2code.Name, nil, nil)
	s.Require().NoError(err)
	s.Require().True(seven.Builtin)
	for role, path := range map[string]string{"authorize": fakeprovider.PathAuthorize, "token": fakeprovider.PathToken,
		"revoke": fakeprovider.PathRevoke, "mcp": fakeprovider.PathMCP, "resource": fakeprovider.PathMCP} {
		s.Require().Contains(seven.Endpoints, role)
		seven.Endpoints[role] = srv.URL + path
	}
	return seven
}

// rotatedKeyring is the suite's key as version 1 and a new current version 2, as a deployment
// holds them between adding a key and removing the old one.
func (s *OAuthClientsSuite) rotatedKeyring() *auth.Sealer {
	keyring, err := auth.NewSealerWithKeyring(2, map[int]string{1: suiteKEK, 2: suiteKEK + " v2"})
	s.Require().NoError(err)
	return keyring
}

// onlyTheNewKey is the keyring once version 1 is removed.
func (s *OAuthClientsSuite) onlyTheNewKey() *auth.Sealer {
	keyring, err := auth.NewSealerWithKeyring(2, map[int]string{2: suiteKEK + " v2"})
	s.Require().NoError(err)
	return keyring
}

// providerApp stores the test app's record for connector as the router would write one it
// created or was handed (T54): with a provider app id of its own and both secrets sealed, the
// signing secret only when one is given. Written to the store directly, since the API writes
// only a customer record.
func (s *OAuthClientsSuite) providerApp(connector string, registration core.ClientRegistrationMethod, clientSecret, signingSecret string) store.ConnectorOAuthClient {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: connector, Registration: registration,
		ClientID: "created-by-the-router", AuthMethod: core.AuthClientSecretPost,
		ProviderAppID: "A" + strings.ReplaceAll(s.utils.uuid(), "-", ""),
	}
	var err error
	record.SecretSealed, err = s.sealer.SealWithAAD(clientSecret, oauthClientAAD(record.CustomerID, connector))
	s.Require().NoError(err)
	record.KEKVersion = s.sealer.CurrentVersion()
	if signingSecret != "" {
		record.SigningSecretSealed, err = s.sealer.SealWithAAD(signingSecret, providerAppAAD(record.CustomerID, connector, record.ProviderAppID))
		s.Require().NoError(err)
		record.SigningKEKVersion = s.sealer.CurrentVersion()
	}
	_, err = s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
	return *record
}

// savedBeforeEventsIDs writes a record of the current app as it was saved before events ids: with
// no events id, as the store takes a put that names none.
func (s *OAuthClientsSuite) savedBeforeEventsIDs(connector, clientID, providerApp, signing string) {
	record := &store.ConnectorOAuthClient{CustomerID: s.customerID(), ConnectorID: connector,
		Registration: core.ClientCustomer, ClientID: clientID, ProviderAppID: providerApp}
	if signing != "" {
		var err error
		record.SigningSecretSealed, err = s.sealer.SealWithAAD(signing, providerAppAAD(record.CustomerID, connector, providerApp))
		s.Require().NoError(err)
		record.SigningKEKVersion = s.sealer.CurrentVersion()
	}
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
}

// telnyxSigningSecret is the base64 text of a signing secret a telnyx record takes.
const telnyxSigningSecret = "c2lnbmluZw=="

var maskedAnswerParts = regexp.MustCompile(`"(created_at|updated_at|duration)":"[^"]*"|/[A-Z2-7]{26}"|"provider_app_id":"[^"]*"|"connector_id":"[^"]*"|app_[0-9a-f-]+|line-[0-9a-f-]+|A[0-9A-F]{32}`)

// answersOfPuts runs the steps as a new app, after a setup of that app's own record, each with the
// provider app id id. It returns the answer to each step and to the GET after it, with the ids masked.
func (s *OAuthClientsSuite) answersOfPuts(connector string, setup func(), steps []ConnectorOAuthClientRequest, id string) []string {
	s.useApp(s.data.createApp())
	if setup != nil {
		setup()
	}
	var answers []string
	for _, step := range steps {
		step.ProviderAppID = id
		status, body := s.serverClient.call(http.MethodPut, oauthClientPath(connector), step)
		var got ConnectorOAuthClient
		_ = json.Unmarshal(body, &got)
		if got.EventsURL != "" {
			s.False(strings.HasSuffix(got.EventsURL, "/"+id), "events_url ends in the provider app id: %s", got.EventsURL)
		}
		answers = append(answers, http.StatusText(status)+" "+maskedAnswerParts.ReplaceAllString(string(body), "X"))
		status, body = s.serverClient.call(http.MethodGet, oauthClientPath(connector), nil)
		answers = append(answers, "GET "+http.StatusText(status)+" "+maskedAnswerParts.ReplaceAllString(string(body), "X"))
	}
	return answers
}

// eventsURLUnreadLines are the lines saying the router could not read connector to give the events
// URL of the test app's record. Tests run in parallel and share the log, so lines of other apps are
// left out.
func (s *OAuthClientsSuite) eventsURLUnreadLines(connector string) []string {
	var found []string
	for _, line := range s.logged.linesOfConnector(eventsURLUnreadLog, connector) {
		if strings.Contains(line, " app_id="+s.customerID()+" ") {
			found = append(found, line)
		}
	}
	return found
}

// statusOf sends request and returns the status of its answer. It asserts nothing, so it may run
// off the test's goroutine.
func (s *OAuthClientsSuite) statusOf(request *http.Request) (int, error) {
	response, err := s.server.Client().Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, response.Body)
	return response.StatusCode, err
}

// put is the app's backend putting its own client for connector.
func (s *OAuthClientsSuite) put(connector string, client ConnectorOAuthClientRequest) {
	status, payload := s.serverClient.call(http.MethodPut, oauthClientPath(connector), client)
	s.Require().Contains([]int{http.StatusCreated, http.StatusOK}, status, string(payload))
}

// lookup is what oauth2_code finds for the app's connection to connector, with no operator
// variables set.
func (s *OAuthClientsSuite) lookup(connector string, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
	manifest := core.ResolvedManifest{ConnectorID: connector, Builtin: !strings.HasPrefix(connector, store.CustomPrefix)}
	if connector == "github" {
		manifest = githubManifest()
	}
	return ConnectorClients(s.store, s.sealer, nil, func(string) string { return "" })(context.Background(),
		core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: s.utils.uuid()}, manifest, registration)
}

// moveSecret copies one row's sealed secret onto another, as somebody with write access to
// the table could, which the secret's AAD is there to defeat.
func (s *OAuthClientsSuite) moveSecret(fromCustomer, fromConnector, toCustomer, toConnector string) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(), `
UPDATE connector_oauth_clients AS target
SET secret_sealed = source.secret_sealed, kek_version = source.kek_version
FROM connector_oauth_clients AS source
WHERE source.customer_id = ? AND source.connector_id = ?
  AND target.customer_id = ? AND target.connector_id = ?`, fromCustomer, fromConnector, toCustomer, toConnector)
	s.Require().NoError(err)
}

// customConnector stores a custom connector of the test's app with client, the lines of its
// client block. Stored directly, since the API resolves a custom connector's endpoint.
func (s *OAuthClientsSuite) customConnector(client string) string {
	id := "custom_byo" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(`
id: ` + id + `
revision: 1
name: Bring your own
endpoints:
  mcp: https://mcp.example/mcp
schemes: [oauth2_code]
client:
` + client + `
tool_sources:
  - kind: mcp
    endpoint: mcp
`))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// storeDefinition writes a custom definition id of the test's app straight into the table,
// as an import wrote one: its manifest's own id is manifestID, its client client (JSON), its
// endpoints an MCP server and a token endpoint of its customer's.
func (s *OAuthClientsSuite) storeDefinition(id, manifestID, client string) {
	manifest := `{"id": "` + manifestID + `", "revision": 1, "name": "Imported", "schemes": ["oauth2_code"],
		"endpoints": {"mcp": "https://mcp.example/mcp", "authorize": "https://example.com/authorize", "token": "https://example.com/token"},
		"client": ` + client + `, "sources": [{"kind": "mcp", "endpoint": "mcp"}]}`
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"INSERT INTO connector_definitions (customer_id, id, revision, name, manifest) VALUES (?, ?, 1, 'Imported', ?::jsonb)",
		s.customerID(), id, manifest)
	s.Require().NoError(err)
}

// resolved is the latest revision of connector as the test's app sees it, resolved for an
// oauth2_code connection as a consent resolves it.
func (s *OAuthClientsSuite) resolved(connector string) core.ResolvedManifest {
	definition, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), connector)
	s.Require().NoError(err)
	resolved, err := definition.Resolve(oauth2code.Name, nil, nil)
	s.Require().NoError(err)
	return resolved
}

// ref is a connection of the test's app.
func (s *OAuthClientsSuite) ref() core.ConnectionRef {
	return core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: s.utils.uuid()}
}

// githubManifest is the part of the built-in github manifest the lookup reads: its id and the
// prefix of the operator's variables (providers/github.yaml, client.env).
func githubManifest() core.ResolvedManifest {
	return core.ResolvedManifest{ConnectorID: "github", Builtin: true, Client: core.ClientPolicy{Env: "GITHUB"}}
}

// servePublicURL gives the router the test's server as ROUTER_PUBLIC_URL for one test.
func (s *RouterSuite) servePublicURL() {
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = s.server.URL
}

// eventsRoute is the part of an events URL after the provider app path, for a record of connector
// whose URL ends in last. Every events URL and path the tests use is built from it.
func eventsRoute(connector, last string) string {
	return connector + "/" + last
}

// eventsPath is the path of the events URL of a record of connector whose URL ends in last.
func eventsPath(connector, last string) string {
	return providerAppEventsPath + eventsRoute(connector, last)
}

// eventsURL is the events URL the test's router answers for a record of connector. The URL ends in
// last.
func (s *RouterSuite) eventsURL(connector, last string) string {
	return s.server.URL + eventsPath(connector, last)
}

// eventsIDOf is the events id the test's app's record for the connector holds, the last segment
// of the record's events URL.
func (s *RouterSuite) eventsIDOf(connector string) string {
	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), connector)
	s.Require().NoError(err)
	s.Require().True(store.IsEventsID(record.EventsID), "the put gave the record an events id")
	return record.EventsID
}

func oauthClientPath(connector string) string {
	return "/v1/agents/connectors/" + connector + "/oauth-client"
}

// slackAppID is a fresh app id starting with A, as Slack's do (A012ABCD0A0 in
// https://docs.slack.dev/reference/methods/apps.manifest.create), and as long as a UUID so no
// two tests share one.
func (s *OAuthClientsSuite) slackAppID() string {
	return "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", ""))
}

// slackApp is the app's own Slack app for slack_bot: its client, app id and signing secret.
func slackApp(appID, signingSecret string) ConnectorOAuthClientRequest {
	return ConnectorOAuthClientRequest{ClientID: "the-apps-client", ClientSecret: "client-secret",
		ProviderAppID: appID, SigningSecret: signingSecret}
}

func confidentialClient(secret string) ConnectorOAuthClientRequest {
	return ConnectorOAuthClientRequest{ClientID: "the-apps-client", ClientSecret: secret}
}

// OAuthClientsOffSuite is connectors off, the control: the router has no connector keyring, as
// cmd/router gives it none with ROUTER_CONNECTORS_ENABLED unset, so the put answers as on base
// whatever it carries, and the provider app's events route takes nothing.
type OAuthClientsOffSuite struct {
	RouterSuite
}

func TestOAuthClientsOffSuite(t *testing.T) {
	runSuite(t, new(OAuthClientsOffSuite))
}

func (s *OAuthClientsOffSuite) SetupSuite() {
	s.connectorsOff = true
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
}

func (s *OAuthClientsOffSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *OAuthClientsOffSuite) TestThePutAnswersAsBeforeAndStoresNothing() {
	app := "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", ""))
	for _, sent := range []ConnectorOAuthClientRequest{confidentialClient("secret"), slackApp(app, "signing")} {
		status, body := s.serverClient.call(http.MethodPut, oauthClientPath("slack_bot"), sent)

		s.Equal(http.StatusBadRequest, status)
		s.Contains(string(body), `"code":"not_configured"`)
		s.Contains(string(body), "this deployment cannot store OAuth clients")
	}
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	s.Equal(http.StatusNotFound, s.unauthenticatedClient.do(http.MethodPost, eventsPath("slack_bot", app),
		map[string]string{"type": "url_verification", "challenge": "c"}, nil))
}

// AI-863: a put without client_id answers as it did when the schema required it, whatever the
// connector and whatever else the body carries.
func (s *OAuthClientsOffSuite) TestAPutWithoutAClientIDIsRefusedAsBeforeProviderApps() {
	for _, connector := range []string{"slack_bot", "linq", "nope"} {
		status, body := s.serverClient.call(http.MethodPut, oauthClientPath(connector),
			ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid(), SigningSecret: "whsec_c2lnbmluZw=="})

		s.Equal(http.StatusBadRequest, status, connector)
		s.Contains(string(body), `"message":"validation failed: expected required property client_id to be present (body)"`, connector)
		s.Contains(string(body), `"type":"invalid_request","code":"validation_failed"`, connector)
	}
}

// AI-881: with connectors off Telnyx's account put alone and a Telnyx-signed event on its
// route answer byte for byte as on base f5462686, captured by a probe of this suite there:
// PUT 400 validation_failed, POST 404 not_found.
func (s *OAuthClientsOffSuite) TestATelnyxAccountAndItsEventsAnswerAsOnBase() {
	app := "profile-" + s.utils.uuid()

	status, body := s.serverClient.call(http.MethodPut, oauthClientPath("telnyx"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: telnyxSigningSecret})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"error":{"message":"validation failed: expected required property client_id to be present (body)","type":"invalid_request","code":"validation_failed","doc_url":"https://getstream.io/agents/docs/api/errors/#validation_failed","exception_fields":{"client_id":"Enter a value."}}}`)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "telnyx")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)

	request, err := http.NewRequest(http.MethodPost, s.eventsURL("telnyx", app),
		strings.NewReader(`{"data":{"event_type":"message.received"}}`))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Telnyx-Signature-Ed25519", "c2ln")
	request.Header.Set("Telnyx-Timestamp", "1700000000")
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	s.Equal(http.StatusNotFound, response.StatusCode)
	s.Equal("application/json", response.Header.Get("Content-Type"))
	s.Contains(string(answer), `"error":{"message":"this connector takes no events here","type":"not_found","code":"not_found","doc_url":"https://getstream.io/agents/docs/api/errors/#not_found"}}`)
}

// AI-879: with connectors off a Meta app put alone, a WhatsApp-signed event on its route and
// Meta's handshake there answer byte for byte as on base ad3fffd0, captured by a probe of this
// suite there: PUT 400 validation_failed, POST 404 not_found, GET and HEAD 405
// method_not_allowed with no Allow header.
func (s *OAuthClientsOffSuite) TestAWhatsAppAppItsEventsAndItsHandshakeAnswerAsOnBase() {
	app := "1" + strings.Repeat("0", 14)

	status, body := s.serverClient.call(http.MethodPut, oauthClientPath("whatsapp"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: "app-secret"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"error":{"message":"validation failed: expected required property client_id to be present (body)","type":"invalid_request","code":"validation_failed","doc_url":"https://getstream.io/agents/docs/api/errors/#validation_failed","exception_fields":{"client_id":"Enter a value."}}}`)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "whatsapp")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)

	route := s.eventsURL("whatsapp", app)
	answer := func(method, target string, payload io.Reader) (*http.Response, string) {
		request, err := http.NewRequest(method, target, payload)
		s.Require().NoError(err)
		request.Header.Set("X-Hub-Signature-256", "sha256=00")
		response, err := http.DefaultClient.Do(request)
		s.Require().NoError(err)
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		s.Require().NoError(err)
		return response, string(read)
	}
	response, read := answer(http.MethodPost, route, strings.NewReader(`{"object":"whatsapp_business_account","entry":[]}`))
	s.Equal(http.StatusNotFound, response.StatusCode)
	s.Contains(read, `"error":{"message":"this connector takes no events here","type":"not_found","code":"not_found","doc_url":"https://getstream.io/agents/docs/api/errors/#not_found"}}`)

	response, read = answer(http.MethodGet, route+"?hub.mode=subscribe&hub.verify_token="+app+"&hub.challenge=987", nil)
	s.Equal(http.StatusMethodNotAllowed, response.StatusCode)
	s.Equal("application/json", response.Header.Get("Content-Type"))
	s.Empty(response.Header.Get("Allow"))
	s.Equal(methodNotAllowedBody, withoutDuration([]byte(read)))
	s.NotContains(read, "987")

	response, read = answer(http.MethodHead, route, nil)
	s.Equal(http.StatusMethodNotAllowed, response.StatusCode)
	s.Empty(read)
}

// AI-879: a Meta app stored while connectors were on, read by Meta's handshake with connectors
// off, gets the route's 405 as on base, not a failure from the keyring the router does not have.
func (s *OAuthClientsOffSuite) TestAStoredWhatsAppAppIsStillAnsweredAsOnBaseByTheHandshake() {
	app := "app-" + s.utils.uuid()
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: "whatsapp", Registration: core.ClientCustomer,
		ClientID: "synthetic-client", AuthMethod: core.AuthClientSecretPost, ProviderAppID: app,
		SecretSealed: []byte("sealed"), KEKVersion: 1, SigningSecretSealed: []byte("sealed"), SigningKEKVersion: 1,
	})

	s.Require().NoError(err)

	response, err := http.Get(s.eventsURL("whatsapp", app) + "?hub.mode=subscribe&hub.verify_token=" + app + "&hub.challenge=987")
	s.Require().NoError(err)
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	s.Require().NoError(err)

	s.Equal(http.StatusMethodNotAllowed, response.StatusCode)
	s.Equal(methodNotAllowedBody, withoutDuration(read))
}

// With connectors off, a record's own events URL answers like the provider app URL does:
// a 404 to an event and a 405 to a handshake.
func (s *OAuthClientsOffSuite) TestARecordsOwnEventsURLAnswersAsTheProviderAppURL() {
	record := &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: "whatsapp", Registration: core.ClientCustomer,
		ProviderAppID: "app-" + s.utils.uuid(), EventsID: rand.Text(), SigningSecretSealed: []byte("sealed"), SigningKEKVersion: 1,
	}
	_, err := s.store.ConnectorOAuthClients.Upsert(context.Background(), record)
	s.Require().NoError(err)
	route := s.eventsURL("whatsapp", record.EventsID)
	answer := func(method, target string) (int, string) {
		request, err := http.NewRequest(method, target, strings.NewReader(`{"object":"whatsapp_business_account","entry":[]}`))
		s.Require().NoError(err)
		response, err := http.DefaultClient.Do(request)
		s.Require().NoError(err)
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		s.Require().NoError(err)
		return response.StatusCode, withoutDuration(read)
	}

	status, body := answer(http.MethodPost, route)
	s.Equal(http.StatusNotFound, status)
	s.Equal(`{"error":{"message":"this connector takes no events here","type":"not_found","code":"not_found","doc_url":"https://getstream.io/agents/docs/api/errors/#not_found"}}`, body)

	status, body = answer(http.MethodGet, route+"?hub.mode=subscribe&hub.verify_token="+record.ProviderAppID+"&hub.challenge=987")
	s.Equal(http.StatusMethodNotAllowed, status)
	s.Equal(methodNotAllowedBody, body)
}

// AI-863: Linq's account put alone answers as any put does with connectors off, and its
// events route takes nothing, as slack_bot's.
func (s *OAuthClientsOffSuite) TestALinqAccountIsNotStoredAndItsEventsRouteTakesNothing() {
	app := "line-" + s.utils.uuid()

	status, body := s.serverClient.call(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ClientID: "client", ProviderAppID: app, SigningSecret: "whsec_c2lnbmluZw=="})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"code":"not_configured"`)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "linq")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	s.Equal(http.StatusNotFound, s.unauthenticatedClient.do(http.MethodPost, eventsPath("linq", app),
		map[string]string{"event_type": "message.received"}, nil))
}
