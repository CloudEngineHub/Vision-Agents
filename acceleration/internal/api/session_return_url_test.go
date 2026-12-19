//go:build integration

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/gorilla/websocket"
)

// A session's return_url (AI-1384) is where the logins and step-ups its chat asks for go back
// to, as createAuthorization's return_url is for a consent the backend begins. These run in
// ChatLoginsSuite, whose model reaches for crm's echo whenever a person asks.

// appOrigin is appReturnURL's origin, which the launch page takes the handoff from.
const appOrigin = "https://app.example"

// listedReturnURL is the entry the tests list and the return_url they send to match it.
const listedReturnURL = "https://app.example/connected"

// badReturnURL is plain http on a host that is not loopback, which checkReturnURL refuses
// (RFC 8252 sections 7.3 and 8.3).
const badReturnURL = "http://app.example/connectors/done"

func (s *ChatLoginsSuite) TestAChatLoginOfASessionWithAReturnURLIsLaunchedFromItsOriginAndGoesBackThere() {
	s.listingReturnURLs()
	connector, grant := s.connector()
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), appReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	page, location, _ := s.loggedIn(asked)

	s.Equal(launchPageFrom(appOrigin), page, "the end user's device chose the page, as a backend would")
	s.Equal(s.backAtTheApp(asked["connection_id"].(string)), location)
	s.Equal(connectorEchoText, s.carryOn(events).ran["result"], "the chat carries on as after any login")
}

func (s *ChatLoginsSuite) TestAStepUpOfASessionWithAReturnURLIsLaunchedFromItsOriginAndGoesBackThere() {
	s.listingReturnURLs()
	mine, events, opened := s.steppingUpReturningTo(pointerTo(appReturnURL))

	s.ask(opened)
	page, location, _ := s.loggedIn(s.stepUpOn(events))

	s.Equal(launchPageFrom(appOrigin), page)
	s.Equal(s.backAtTheApp(mine), location)
}

// TestAStepUpOfASessionReturningToANativeAppIsHandedOffFromItsFragment: an app has no page to
// post the token from, so it opens the step-up's launch_url#handoff_token=... in its web
// authentication sheet, as it does a sign-in's, and the callback hands the sheet back to the
// app's own scheme.
func (s *ChatLoginsSuite) TestAStepUpOfASessionReturningToANativeAppIsHandedOffFromItsFragment() {
	s.listingReturnURLs()
	mine, events, opened := s.steppingUpReturningTo(pointerTo(nativeReturnURL))

	s.ask(opened)
	asked := s.stepUpOn(events)
	b := newBrowser(&s.RouterSuite, s.provider)
	page := launchPageIn(&s.RouterSuite, b.get(asked["launch_url"].(string)+"#handoff_token="+asked["handoff_token"].(string)))
	finished := b.get(s.consent(b.handOff(s.started(asked))).String())
	defer finished.Body.Close()

	s.Contains(page, `new URLSearchParams(window.location.hash.slice(1)).get('handoff_token')`)
	s.NotContains(page, "dashboardOrigin", "there is no opener to take it from")
	s.NotContains(page, asked["handoff_token"].(string), "the fragment never reaches the router")
	back, err := url.Parse(finished.Header.Get("Location"))
	s.Require().NoError(err)
	s.Equal("io.getstream.assistant", back.Scheme)
	s.Equal(mine, back.Query().Get("connection_id"))
	s.Equal(consentConnected, back.Query().Get("status"))
}

// TestAChatLoginOfASessionWithoutAReturnURLIsLaunchedAndEndsExactlyAsOnBase: the launch page,
// Location and body base b7cea98f served for a chat login (probe-base-author.txt in the
// AI-1384 ledger, 2026-10-16).
func (s *ChatLoginsSuite) TestAChatLoginOfASessionWithoutAReturnURLIsLaunchedAndEndsExactlyAsOnBase() {
	for _, returnURL := range []*string{nil, pointerTo("")} {
		connector, grant := s.connector()
		request := s.session(s.config(connector, grant), nil)
		request.ReturnUrl = returnURL
		opened := s.client.createSession(request)
		events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")

		s.ask(opened.Id)
		asked := s.loginOn(events, "")
		page, location, body := s.loggedIn(asked)

		s.assertEndsAsOnBase(asked["connection_id"].(string), page, location, body)
		s.Eventually(func() bool { return s.storedWithoutReturnURL(opened.Id) }, settleFor, 20*time.Millisecond,
			"the row has return_url NULL, not an empty string")
	}
}

// TestAStepUpOfASessionWithoutAReturnURLIsLaunchedAndEndsExactlyAsOnBase: as base b7cea98f
// served a step-up (probe-base-author.txt).
func (s *ChatLoginsSuite) TestAStepUpOfASessionWithoutAReturnURLIsLaunchedAndEndsExactlyAsOnBase() {
	mine, events, opened := s.steppingUp()

	s.ask(opened)
	page, location, body := s.loggedIn(s.stepUpOn(events))

	s.assertEndsAsOnBase(mine, page, location, body)
}

// TestAChatCarriedOnAfterItEndedStillGoesBackToItsReturnURL: the session ended, so the next
// message carries it on from its row (reopenedFromRow), as another process would.
func (s *ChatLoginsSuite) TestAChatCarriedOnAfterItEndedStillGoesBackToItsReturnURL() {
	s.listingReturnURLs()
	connector, grant := s.connector()
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), appReturnURL))
	s.Eventually(func() bool { return s.storedReturnURL(opened.Id) == appReturnURL }, settleFor, 20*time.Millisecond,
		"the row keeps the return_url")
	s.client.stopSession(opened.Id)

	s.ask(opened.Id)

	s.Equal(launchPageFrom(appOrigin), s.launchedFor(connector))
}

// TestAForkOfAnEndedSessionKeepsItsParentsReturnURL: the parent is read from its row, and the
// fork takes the return_url as it takes the parent's connector_bindings. The fork's row is what
// its own chat is carried on from. (A fork of a stored parent runs on the default model rather
// than the config's, so the logging-in model does not ask for a login here; the next test does.)
func (s *ChatLoginsSuite) TestAForkOfAnEndedSessionKeepsItsParentsReturnURL() {
	s.listingReturnURLs()
	connector, grant := s.connector()
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), appReturnURL))
	s.Require().Eventually(func() bool { return s.storedReturnURL(opened.Id) == appReturnURL }, settleFor, 20*time.Millisecond,
		"the parent's row is written")
	s.client.stopSession(opened.Id)

	forked := s.fork(opened.Id, ForkSessionRequest{Messages: pointerTo(false)})

	s.Eventually(func() bool { return s.storedReturnURL(forked.Id) == appReturnURL }, settleFor, 20*time.Millisecond,
		"the fork's row keeps the parent's return_url")
}

// TestAForkNamingAConfigGoesBackToItsParentsReturnURL: a config named on the fork replaces the
// parent's models, not where the caller's consents go back to.
func (s *ChatLoginsSuite) TestAForkNamingAConfigGoesBackToItsParentsReturnURL() {
	s.listingReturnURLs()
	connector, grant := s.connector()
	config := s.config(connector, grant)
	opened := s.client.createSession(s.returningTo(s.session(config, nil), appReturnURL))

	forked := s.fork(opened.Id, ForkSessionRequest{Messages: pointerTo(false), ConfigId: &config})
	s.ask(forked.Id)

	s.Equal(launchPageFrom(appOrigin), s.launchedFor(connector))
}

func (s *SessionCreateSuite) TestASessionWithAPlainHTTPReturnURLIsRefusedAndNotCreated() {
	id := s.utils.uuid()
	request := textSession(&id)
	request.ReturnUrl = pointerTo(badReturnURL)

	status, message := s.client.failure(http.MethodPost, "/v1/agents/sessions", request)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(message, returnurl.Check(badReturnURL).Error())
	s.Contains(message, "body.return_url")
	s.Equal(http.StatusNotFound, s.client.do(http.MethodGet, "/v1/agents/sessions/"+id, nil, nil))
}

// A start frame is refused the return_url POST /v1/agents/sessions refuses, with the same
// message, code and type.
func (s *SocketSessionSuite) TestASocketSessionWithAPlainHTTPReturnURLIsRefused() {
	sent := map[string]any{"return_url": badReturnURL}
	_, body := s.client.call(http.MethodPost, "/v1/agents/sessions", sent)
	var created ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &created))

	connection := s.client.opens("/v1/agents/socket")
	s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start", "session": sent}))
	refused := s.readFrame(connection)

	s.Equal("error", refused["type"])
	s.Contains(refused["error"], returnurl.Check(badReturnURL).Error())
	s.Equal(created.Error.Message, refused["error"])
	s.Equal(created.Error.Code, refused["code"])
	s.Equal(string(created.Error.Type), refused["error_type"])
	_, _, err := connection.ReadMessage()
	s.True(websocket.IsCloseError(err, websocket.ClosePolicyViolation), "the socket closes: %v", err)
}

// listingReturnURLs gives the test an app of its own whose policy lists appReturnURL and
// nativeReturnURL, so the device of s.client may send them. The fixture's app is shared, so its
// policy stays as it is.
func (s *ChatLoginsSuite) listingReturnURLs() {
	s.useApp(s.data.createApp())
	s.allowReturnURLs("https://app.example/connectors/done", "io.getstream.assistant:/gmail")
}

// allowReturnURLs replaces the app policy with one that lists entries as allowed_return_urls.
func (s *RouterSuite) allowReturnURLs(entries ...string) {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"allowed_return_urls": append([]string{}, entries...)}, nil))
}

// returningTo is request with returnURL as its return_url.
func (s *ChatLoginsSuite) returningTo(request CreateSessionRequest, returnURL string) CreateSessionRequest {
	request.ReturnUrl = &returnURL
	return request
}

// loggedIn is the consent asked opened and finished in one browser: its launch page with the
// nonce written NONCE, and the callback's Location and body.
func (s *ChatLoginsSuite) loggedIn(asked map[string]any) (string, string, string) {
	b := newBrowser(&s.RouterSuite, s.provider)
	page := launchPageIn(&s.RouterSuite, b.get(asked["launch_url"].(string)))
	finished := b.get(s.consent(b.handOff(s.started(asked))).String())
	defer finished.Body.Close()
	body, err := readAll(finished)
	s.Require().NoError(err)
	return page, finished.Header.Get("Location"), string(body)
}

// assertEndsAsOnBase checks a consent on connection was launched and ended as base b7cea98f's
// did (probe-base-author.txt).
func (s *ChatLoginsSuite) assertEndsAsOnBase(connection, page, location, body string) {
	s.T().Helper()
	s.Equal(baseLaunchPage, page)
	s.Equal("https://dashboard.example/connections?connection_id="+connection+"&status=connected", location)
	s.Equal(`<a href="https://dashboard.example/connections?connection_id=`+connection+`&amp;status=connected">Found</a>.`+"\n\n", body)
}

// backAtTheApp is where the callback sends the browser of a connected consent on connection
// begun with appReturnURL: its own query kept, connection_id and status added.
func (s *ChatLoginsSuite) backAtTheApp(connection string) string {
	return "https://app.example/connectors/done?" + url.Values{
		"connection_id": {connection}, "status": {consentConnected}, "tab": {"tools"}, "from": {"chat"},
	}.Encode()
}

// storedReturnURL is the session row's return_url, empty for NULL or no row yet.
func (s *RouterSuite) storedReturnURL(id string) string {
	var stored sql.NullString
	err := s.store.ShardDB().QueryRowContext(context.Background(),
		"SELECT return_url FROM agent_sessions WHERE id = ?", id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	s.Require().NoError(err)
	return stored.String
}

// storedWithoutReturnURL is whether the session's row exists with return_url NULL.
func (s *RouterSuite) storedWithoutReturnURL(id string) bool {
	var count int
	err := s.store.ShardDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM agent_sessions WHERE id = ? AND return_url IS NULL", id).Scan(&count)
	s.Require().NoError(err)
	return count == 1
}

// launchedFor is the launch page, nonce written NONCE, of the one consent the chat began on
// s.client's connection to connector, waiting for it to be begun.
func (s *ChatLoginsSuite) launchedFor(connector string) string {
	var attempt string
	s.Require().Eventually(func() bool {
		return s.store.GlobalDB().QueryRowContext(context.Background(),
			`SELECT a.id FROM connector_authorization_attempts a JOIN connector_connections c ON c.id = a.connection_id
			WHERE c.connector_id = ? AND c.owner_id = ?`, connector, s.client.userID).Scan(&attempt) == nil
	}, settleFor, 20*time.Millisecond, "the chat begins a consent")
	return launchPageIn(&s.RouterSuite, newBrowser(&s.RouterSuite, s.provider).get(consentPublicURL+connectorLaunchPath+attempt))
}

// fork is s.client's backend forking id.
func (s *ChatLoginsSuite) fork(id string, request ForkSessionRequest) Session {
	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+id+"/fork", request, &forked))
	return forked
}

// AllowedReturnURLsSuite checks a return_url that a client device sets against the
// allowed_return_urls of the app policy. Each test has an app of its own, since it writes the
// app policy.
type AllowedReturnURLsSuite struct {
	RouterSuite
}

func TestAllowedReturnURLsSuite(t *testing.T) {
	runSuite(t, new(AllowedReturnURLsSuite))
}

func (s *AllowedReturnURLsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// unlistedReturnURL is the answer to a client device whose return_url matches no entry.
var unlistedReturnURL = ErrorDetail{
	Message: "validation failed: must match an entry in allowed_return_urls of the app policy: add this return_url " +
		"to that list from your backend (body.return_url)",
	Type: ErrorTypeInvalidRequest, Code: "validation_failed",
	DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
	ExceptionFields: map[string]string{
		"return_url": "must match an entry in allowed_return_urls of the app policy: add this return_url to that list from your backend",
	},
}

// returningTo is a text session with the id given and returnURL as its return_url.
func returningTo(id, returnURL string) CreateSessionRequest {
	request := textSession(&id)
	request.ReturnUrl = &returnURL
	return request
}

// assertRefused checks that client's session with returnURL gets unlistedReturnURL and is not created.
func (s *AllowedReturnURLsSuite) assertRefused(client *testClient, returnURL string) {
	s.T().Helper()
	id := s.utils.uuid()

	status, refused := client.failureDetail(http.MethodPost, "/v1/agents/sessions", returningTo(id, returnURL))

	s.Equal(http.StatusBadRequest, status, returnURL)
	s.Equal(unlistedReturnURL, refused, returnURL)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+id, nil, nil), returnURL)
}

// assertKept checks that client's session with returnURL is created and keeps returnURL.
func (s *AllowedReturnURLsSuite) assertKept(client *testClient, returnURL string) {
	s.T().Helper()
	opened := client.createSession(returningTo(s.utils.uuid(), returnURL))
	s.Eventually(func() bool { return s.storedReturnURL(opened.Id) == returnURL }, settleFor, 20*time.Millisecond,
		"the row keeps %s", returnURL)
}

func (s *AllowedReturnURLsSuite) TestAReturnURLFromADeviceIsKeptWhenAnEntryMatchesIt() {
	s.allowReturnURLs("https://other.example/connected", "https://app.example/connected/*", "com.example.app:/connected")

	s.assertKept(s.client, "https://app.example/connected/done?from=chat")
	s.assertKept(s.guestClient, "https://APP.example:443/connected/")
	s.assertKept(s.client, "com.example.app:/connected")
}

func (s *AllowedReturnURLsSuite) TestAReturnURLFromADeviceIsRefusedWhenNoEntryMatchesIt() {
	s.allowReturnURLs(listedReturnURL, "com.example.app:/connected")

	for _, device := range []*testClient{s.client, s.guestClient, s.anonymousClient} {
		s.assertRefused(device, "https://app.example/connected/")
	}
	s.assertRefused(s.client, "https://app.example/connected/../admin")
	s.assertRefused(s.client, "com.example.other:/connected")
	s.assertRefused(s.client, "http://localhost:5173/connected")
}

func (s *AllowedReturnURLsSuite) TestAReturnURLFromADeviceIsRefusedUntilTheAppListsIt() {
	s.assertRefused(s.client, listedReturnURL)
	s.allowReturnURLs()
	s.assertRefused(s.client, listedReturnURL)

	s.allowReturnURLs(listedReturnURL)

	s.assertKept(s.client, listedReturnURL)
}

// A backend's return_url that no entry lists is accepted and stored.
func (s *AllowedReturnURLsSuite) TestAReturnURLFromABackendNeedsNoEntry() {
	s.allowReturnURLs(listedReturnURL)

	s.assertKept(s.serverClient, "https://unlisted.example/connected")
	s.assertKept(s.serverClient.actingFor(s.client), "com.example.unlisted:/connected")
}

// A device session with no return_url, or an empty one, needs no entry.
func (s *AllowedReturnURLsSuite) TestADeviceSessionWithNoReturnURLNeedsNoEntry() {
	for _, returnURL := range []*string{nil, pointerTo("")} {
		request := textSession(nil)
		request.ReturnUrl = returnURL
		opened := s.client.createSession(request)
		s.Eventually(func() bool { return s.storedWithoutReturnURL(opened.Id) }, settleFor, 20*time.Millisecond)
	}
}

// A return_url of a wrong shape gets the shape refusal and not the unlisted one: the shape is checked first.
func (s *AllowedReturnURLsSuite) TestAReturnURLFromADeviceWithAWrongShapeGetsTheShapeRefusal() {
	id := s.utils.uuid()

	status, refused := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", returningTo(id, badReturnURL))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{
		Message: "validation failed: must use https, or http with a loopback host: localhost, 127.0.0.0/8 or [::1] " +
			"(body.return_url)",
		Type: ErrorTypeInvalidRequest, Code: "validation_failed",
		DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{
			"return_url": "must use https, or http with a loopback host: localhost, 127.0.0.0/8 or [::1]",
		},
	}, refused)
}

func (s *AllowedReturnURLsSuite) TestAFailedReadOfTheAppPolicyIsAnInternalErrorAndOpensNoSession() {
	s.failQueries(`WHERE (scope = 'app')`)
	id := s.utils.uuid()

	status, refused := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", returningTo(id, listedReturnURL))

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", refused.Code)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+id, nil, nil))
}

// A start frame gets the answer that POST /v1/agents/sessions gives to the same session.
func (s *SocketSessionSuite) TestASocketSessionWithAReturnURLTheAppDoesNotListIsRefused() {
	s.useApp(s.data.createApp())
	sent := map[string]any{"config_id": s.greets("hello"), "return_url": listedReturnURL}

	refused := s.startRefused(s.client, sent)

	s.Equal(map[string]any{
		"type": "error", "error": unlistedReturnURL.Message, "code": unlistedReturnURL.Code,
		"error_type": string(unlistedReturnURL.Type), "doc_url": unlistedReturnURL.DocURL,
	}, refused)
	status, created := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", sent)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(unlistedReturnURL, created)
}

func (s *SocketSessionSuite) TestARefusedStartFrameOpensNoSession() {
	s.useApp(s.data.createApp())
	sent := map[string]any{"config_id": s.greets("hello"), "return_url": listedReturnURL}

	s.startRefused(s.client, sent)

	s.Never(func() bool { return s.sessionsOfTheApp() > 0 }, dropped, 10*time.Millisecond, "the refused start frame opened a session")
}

// sessionsOfTheApp is the number of session rows of the suite's app.
func (s *RouterSuite) sessionsOfTheApp() int {
	var count int
	err := s.store.ShardDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM agent_sessions WHERE customer_id = ?", s.customerID()).Scan(&count)
	s.Require().NoError(err)
	return count
}

// A start frame that names a config the app does not have, with a return_url it does not list,
// is refused for the return_url, as POST /v1/agents/sessions refuses it.
func (s *SocketSessionSuite) TestAStartFrameWithAnUnlistedReturnURLAndAnUnknownConfigIsRefusedForTheReturnURL() {
	s.useApp(s.data.createApp())
	sent := map[string]any{"config_id": s.utils.uuid(), "return_url": listedReturnURL}

	refused := s.startRefused(s.client, sent)

	status, created := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", sent)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(unlistedReturnURL, created)
	s.Equal(map[string]any{
		"type": "error", "error": unlistedReturnURL.Message, "code": unlistedReturnURL.Code,
		"error_type": string(unlistedReturnURL.Type), "doc_url": unlistedReturnURL.DocURL,
	}, refused)
}

// A backend's start frame needs no entry for its return_url, and the session keeps it.
func (s *SocketSessionSuite) TestAReturnURLFromABackendNeedsNoEntryOnTheSocket() {
	s.useApp(s.data.createApp())
	s.allowReturnURLs(listedReturnURL)

	connection := s.serverClient.opens("/v1/agents/socket")
	s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start", "session": map[string]any{
		"config_id": s.greets("hello"), "return_url": "https://unlisted.example/connected",
	}}))
	answered := s.readFrame(connection)

	s.Require().Equal("session", answered["type"], "the socket answered %v", answered)
	id := answered["session"].(map[string]any)["id"].(string)
	s.Eventually(func() bool { return s.storedReturnURL(id) == "https://unlisted.example/connected" }, settleFor, 20*time.Millisecond)
}

func (s *SocketSessionSuite) TestASocketSessionWithAReturnURLTheAppListsOpens() {
	s.useApp(s.data.createApp())
	s.allowReturnURLs(listedReturnURL)

	connection := s.client.opens("/v1/agents/socket")
	s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start", "session": map[string]any{
		"config_id": s.greets("hello"), "return_url": listedReturnURL,
	}}))
	answered := s.readFrame(connection)

	s.Require().Equal("session", answered["type"], "the socket answered %v", answered)
	id := answered["session"].(map[string]any)["id"].(string)
	s.Eventually(func() bool { return s.storedReturnURL(id) == listedReturnURL }, settleFor, 20*time.Millisecond)
}

func (s *SocketSessionSuite) TestASocketSessionIsRefusedAsAnInternalErrorWhenTheAppPolicyCannotBeRead() {
	s.useApp(s.data.createApp())
	config := s.greets("hello")
	s.failQueries(`WHERE (scope = 'app')`)

	refused := s.startRefused(s.client, map[string]any{"config_id": config, "return_url": listedReturnURL})

	internal := internalError()
	s.Equal(map[string]any{
		"type": "error", "error": "something went wrong", "code": "internal_error",
		"error_type": string(internal.Type), "doc_url": internal.DocURL(),
	}, refused)
}

// startRefused sends a start frame with session as client, and returns the error frame the
// router answers with before it closes the socket.
func (s *SocketSessionSuite) startRefused(client *testClient, session map[string]any) map[string]any {
	connection := client.opens("/v1/agents/socket")
	s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start", "session": session}))
	refused := s.readFrame(connection)
	_, _, err := connection.ReadMessage()
	s.True(websocket.IsCloseError(err, websocket.ClosePolicyViolation), "the socket closes: %v", err)
	return refused
}
