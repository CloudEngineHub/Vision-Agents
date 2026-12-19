//go:build integration

package api

import (
	"context"
	"maps"
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// backendReturnURL is a return_url that no entry matches, as a backend may set. otherReturnURL is
// the entry the app keeps after it removes listedReturnURL.
const (
	backendReturnURL = "https://unlisted.example/connected"
	otherReturnURL   = "https://app.example/elsewhere"
)

// A session that is continued or forked takes the return_url of the session it comes from. A
// device's return_url is kept only while an entry in allowed_return_urls of the app policy matches it.

// carryOns are the ways a caller continues or forks a session. Each one returns the return_url
// of the new session.
func (s *AllowedReturnURLsSuite) carryOns(caller *testClient) map[string]func(id string) string {
	ways := s.continues(caller)
	maps.Copy(ways, s.forks(caller))
	return ways
}

// continues are the ways caller continues a session that is not running.
func (s *AllowedReturnURLsSuite) continues(caller *testClient) map[string]func(id string) string {
	return map[string]func(id string) string{
		"continued after it ended here": func(id string) string {
			s.endHere(id)
			return s.resumed(caller, id)
		},
		"continued from its row": func(id string) string {
			s.stopped(id)
			return s.resumed(caller, id)
		},
	}
}

// forks are the ways caller forks a session.
func (s *AllowedReturnURLsSuite) forks(caller *testClient) map[string]func(id string) string {
	config := s.config("echo/local-model")
	return map[string]func(id string) string{
		"forked while it runs": func(id string) string { return s.forked(caller, id, nil) },
		"forked after it stopped": func(id string) string {
			s.stopped(id)
			return s.forked(caller, id, nil)
		},
		"forked with a config": func(id string) string { return s.forked(caller, id, &config) },
	}
}

func (s *AllowedReturnURLsSuite) TestASessionCarriedOnLosesADevicesReturnURLThatTheAppNoLongerLists() {
	for way, carryOn := range s.carryOns(s.client) {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.client, listedReturnURL)
		s.allowReturnURLs(otherReturnURL)

		s.Empty(carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestASessionCarriedOnKeepsADevicesReturnURLThatTheAppStillLists() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.carryOns(s.client) {
		opened := s.openedWith(s.client, listedReturnURL)

		s.Equal(listedReturnURL, carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestASessionCarriedOnLosesADevicesReturnURLWhenTheAppListsNothing() {
	for way, carryOn := range s.carryOns(s.client) {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.client, listedReturnURL)
		s.allowReturnURLs()

		s.Empty(carryOn(opened), way)
	}
}

// The app has no policy, so a device cannot open a session with a return_url. The test writes one
// into the row by hand, so it covers only the ways that read the row.
func (s *AllowedReturnURLsSuite) TestASessionCarriedOnFromItsRowLosesADevicesReturnURLWhenTheAppHasNoPolicy() {
	carryOns := s.carryOns(s.client)
	for _, way := range []string{"continued from its row", "forked after it stopped"} {
		opened := s.stoppedBeforeThePolicy()

		s.Empty(carryOns[way](opened), way)
	}
}

// A device's return_url is checked again when the backend continues or forks the session too.
func (s *AllowedReturnURLsSuite) TestABackendCarryingOnADevicesSessionKeepsItsReturnURLOnlyWhileTheAppListsIt() {
	for way, carryOn := range s.carryOns(s.serverClient.actingFor(s.client)) {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.client, listedReturnURL)
		s.allowReturnURLs(otherReturnURL)

		s.Empty(carryOn(opened), way)
	}
}

// A backend chose this return_url, so it is kept without an entry.
func (s *AllowedReturnURLsSuite) TestASessionThatABackendOpenedKeepsItsReturnURLWhenItsDeviceContinuesIt() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.continues(s.client) {
		opened := s.openedWith(s.serverClient.actingFor(s.client), backendReturnURL)

		s.Equal(backendReturnURL, carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestABackendsForkOfABackendsSessionKeepsItsReturnURL() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.forks(s.serverClient.actingFor(s.client)) {
		opened := s.openedWith(s.serverClient.actingFor(s.client), backendReturnURL)

		s.Equal(backendReturnURL, carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestADevicesForkOfABackendsSessionStartsWithoutAnUnlistedReturnURL() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.forks(s.client) {
		opened := s.openedWith(s.serverClient.actingFor(s.client), backendReturnURL)

		s.Empty(carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestADevicesForkOfABackendsSessionKeepsAListedReturnURL() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.forks(s.client) {
		opened := s.openedWith(s.serverClient.actingFor(s.client), listedReturnURL)

		s.Equal(listedReturnURL, carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestADevicesForkOfABackendsForkStartsWithoutAReturnURLTheAppRemoved() {
	for way, carryOn := range s.forks(s.client) {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.client, listedReturnURL)
		backendsFork := s.forkedFrom(s.serverClient.actingFor(s.client), opened)
		s.allowReturnURLs(otherReturnURL)

		s.Empty(carryOn(backendsFork), way)
	}
}

// A fork counts as opened by whoever forks it. The check ran once, when the backend made the fork,
// so a later continue keeps the return_url.
func (s *AllowedReturnURLsSuite) TestABackendsForkOfADevicesSessionKeepsItsReturnURLWhenItIsContinuedLater() {
	for end, ends := range s.ends() {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.client, listedReturnURL)
		fork := s.forkedFrom(s.serverClient.actingFor(s.client), opened)
		s.Equal(listedReturnURL, s.heldSession(fork).Spec().ReturnURL, end)
		s.allowReturnURLs(otherReturnURL)
		ends(fork)

		s.Equal(listedReturnURL, s.resumed(s.client, fork), end)
	}
}

// A device's fork keeps a listed return_url at the fork. A later continue checks it again, because
// the device opened the fork.
func (s *AllowedReturnURLsSuite) TestADevicesForkOfABackendsSessionLosesAReturnURLTheAppRemovedWhenItIsContinuedLater() {
	for end, ends := range s.ends() {
		s.allowReturnURLs(listedReturnURL)
		opened := s.openedWith(s.serverClient.actingFor(s.client), listedReturnURL)
		fork := s.forkedFrom(s.client, opened)
		s.Equal(listedReturnURL, s.heldSession(fork).Spec().ReturnURL, end)
		s.allowReturnURLs(otherReturnURL)
		ends(fork)

		s.Empty(s.resumed(s.client, fork), end)
	}
}

func (s *AllowedReturnURLsSuite) TestASessionWithNoReturnURLHasNoneWhenCarriedOn() {
	s.allowReturnURLs(listedReturnURL)
	for way, carryOn := range s.carryOns(s.client) {
		opened := s.openedWith(s.client, "")

		s.Empty(carryOn(opened), way)
	}
}

func (s *AllowedReturnURLsSuite) TestASessionStoredWithAnUnknownOpenerKindIsCheckedWhenItIsCarriedOn() {
	s.assertStoredKindIsChecked("kiosk")
}

func (s *AllowedReturnURLsSuite) TestASessionStoredWithNoOpenerKindIsCheckedWhenItIsCarriedOn() {
	s.assertStoredKindIsChecked("")
}

func (s *AllowedReturnURLsSuite) assertStoredKindIsChecked(kind string) {
	s.T().Helper()
	carryOns := s.carryOns(s.serverClient.actingFor(s.client))
	for _, way := range []string{"continued from its row", "forked after it stopped"} {
		s.allowReturnURLs(otherReturnURL)
		opened := s.storedAs(kind, backendReturnURL)

		s.Empty(carryOns[way](opened), way)
	}
}

// A running session was checked when it opened, so a continue of it reads no policy and keeps its
// return_url. The policy is written straight to the store, which leaves the cache cold.
func (s *AllowedReturnURLsSuite) TestAContinueOfARunningSessionKeepsItsReturnURLWithoutReadingTheAppPolicy() {
	s.allowReturnURLs(listedReturnURL)
	opened := s.openedWith(s.client, listedReturnURL)
	s.Require().NoError(s.store.Policies.Upsert(context.Background(), &store.Policy{
		Scope: store.ScopeApp, ScopeID: s.customerID(),
		Document: store.PolicyDocument{AllowedReturnURLs: []string{otherReturnURL}},
	}))
	s.failQueries(`WHERE (scope = 'app')`)

	s.Equal(listedReturnURL, s.resumed(s.client, opened))
}

func (s *AllowedReturnURLsSuite) TestAFailedReadOfTheAppPolicyFailsAContinueAsAnInternalError() {
	opened := s.stoppedBeforeThePolicy()
	s.failQueries(`WHERE (scope = 'app')`)

	status, refused := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened+"/resume", ResumeSessionRequest{})

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", refused.Code)
}

func (s *AllowedReturnURLsSuite) TestAFailedReadOfTheAppPolicyFailsAForkAsAnInternalError() {
	opened := s.stoppedBeforeThePolicy()
	s.failQueries(`WHERE (scope = 'app')`)

	status, refused := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)})

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", refused.Code)
}

// stoppedBeforeThePolicy is the id of a stopped session that a device opened with listedReturnURL
// before the app had a policy. The row gets the return_url by hand, because a device cannot send
// one while the app lists nothing.
func (s *AllowedReturnURLsSuite) stoppedBeforeThePolicy() string {
	opened := s.openedWith(s.client, "")
	s.stopped(opened)
	_, err := s.store.ShardDB().ExecContext(context.Background(),
		"UPDATE agent_sessions SET return_url = ? WHERE id = ?", listedReturnURL, opened)
	s.Require().NoError(err)
	return opened
}

// storedAs is the id of a stopped session whose row holds opener kind and returnURL. The row is
// written by hand, since a request cannot carry a kind other than the four the router knows. Only
// a backend reaches a row with such a kind.
func (s *AllowedReturnURLsSuite) storedAs(kind, returnURL string) string {
	opened := s.openedWith(s.client, "")
	s.stopped(opened)
	_, err := s.store.ShardDB().ExecContext(context.Background(),
		"UPDATE agent_sessions SET return_url = ?, caller_kind = ? WHERE id = ?", returnURL, kind, opened)
	s.Require().NoError(err)
	return opened
}

// openedWith is the id of a text session that client opens with returnURL, once its row is written.
func (s *AllowedReturnURLsSuite) openedWith(client *testClient, returnURL string) string {
	request := textSession(nil)
	if returnURL != "" {
		request.ReturnUrl = &returnURL
	}
	opened := client.createSession(request)
	s.Require().Eventually(func() bool { return s.storedReturnURL(opened.Id) == returnURL && s.stored(opened.Id) },
		settleFor, 20*time.Millisecond, "the row of %s is written", opened.Id)
	return opened.Id
}

// resumed is the return_url of session id once caller resumes it.
func (s *AllowedReturnURLsSuite) resumed(caller *testClient, id string) string {
	status, body := caller.call(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", ResumeSessionRequest{})
	s.Require().Equal(http.StatusOK, status, string(body))
	return s.heldSession(id).Spec().ReturnURL
}

// forked is the return_url of the fork that caller makes of session id, with config when it is not nil.
func (s *AllowedReturnURLsSuite) forked(caller *testClient, id string, config *string) string {
	return s.heldSession(s.forkedWith(caller, id, config)).Spec().ReturnURL
}

// forkedFrom is the id of the fork that caller makes of session id.
func (s *AllowedReturnURLsSuite) forkedFrom(caller *testClient, id string) string {
	return s.forkedWith(caller, id, nil)
}

func (s *AllowedReturnURLsSuite) forkedWith(caller *testClient, id string, config *string) string {
	var fork Session
	s.Require().Equal(http.StatusCreated, caller.do(http.MethodPost, "/v1/agents/sessions/"+id+"/fork",
		ForkSessionRequest{Messages: pointerTo(false), ConfigId: config}, &fork))
	return fork.Id
}
