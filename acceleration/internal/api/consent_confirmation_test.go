//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// With require_consent_confirmation in the app policy, a consent that a session begins with a
// native app or loopback return_url keeps its grant until the session's own client confirms it.

// heldGrantRevoked is what the fake provider was sent when a held grant is revoked once: its refresh token.
var heldGrantRevoked = []string{"refresh_token"}

// loopbackReturnURL is a CLI's local page, which the tests list without a port.
const loopbackReturnURL = "http://127.0.0.1:8080/done?from=cli"

// refusedConfirmation is the error frame of a confirm_consent that confirms nothing.
var refusedConfirmation = map[string]any{
	"type": "error", "context": "consent", "code": "invalid_request", "error_type": "invalid_request",
	"error":   "no consent waits for this confirmation: check authorization_id and confirmation_code",
	"doc_url": "https://getstream.io/agents/docs/api/errors/#invalid_request",
}

func (s *ChatLoginsSuite) TestAChatLoginReturningToANativeAppIsSavedOnlyOnceTheSessionConfirmsIt() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	id, connection := asked["authorization_id"].(string), asked["connection_id"].(string)

	back := s.finishedElsewhere(asked)

	s.Equal("io.getstream.assistant", back.Scheme)
	code := back.Query().Get("confirmation_code")
	s.Regexp(handoffToken, code)
	s.Equal(url.Values{"from": {"composer"}, "connection_id": {connection}, "status": {consentAwaitingConfirmation},
		"authorization_id": {id}, "confirmation_code": {code}}, back.Query())
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, connection).Status, "nothing is saved yet")

	s.Equal(refusedConfirmation, s.confirm(events, id, "not-"+code))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, connection).Status)

	confirmed, after := s.confirmedAndCarriedOn(events, id, code)
	s.Equal(map[string]any{"type": "consent_confirmed", "authorization_id": id, "connection_id": connection,
		"status": consentConnected}, confirmed)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionOf(s.client, connection).Status)
	s.Equal(connectorEchoText, after.ran["result"], "the chat carries on as after any login")
	s.Equal([]string{"connected"}, after.statuses, "the button says the login is done")
	connectedAt := s.connectedAt(connection)

	s.Equal(refusedConfirmation, s.confirm(events, id, code), "a consent is confirmed once")
	s.Equal(connectedAt, s.connectedAt(connection), "the grant is stored once")
}

func (s *ChatLoginsSuite) TestAStepUpReturningToALoopbackPageIsSavedOnlyOnceTheSessionConfirmsIt() {
	s.confirmingConsents(true)
	mine, events, opened := s.steppingUpReturningTo(pointerTo(loopbackReturnURL))
	before := s.connectionOf(s.client, mine)
	s.ask(opened)
	asked := s.stepUpOn(events)
	id := asked["authorization_id"].(string)

	back := s.finishedElsewhere(asked)

	s.Equal("127.0.0.1:8080", back.Host)
	s.Equal(consentAwaitingConfirmation, back.Query().Get("status"))
	s.Equal(id, back.Query().Get("authorization_id"))
	s.Equal(before.GrantedScopes, s.connectionOf(s.client, mine).GrantedScopes, "the old grant stays until the confirmation")

	s.Equal(map[string]any{"type": "consent_confirmed", "authorization_id": id, "connection_id": mine, "status": consentConnected},
		s.confirm(events, id, back.Query().Get("confirmation_code")))
	s.NotEqual(before.GrantedScopes, s.connectionOf(s.client, mine).GrantedScopes, "the step-up's grant is stored")
}

// TestOnlyTheUserOfTheSessionCanConfirmItsConsent: another user sends the right code on a session
// of their own and is refused.
func (s *ChatLoginsSuite) TestOnlyTheUserOfTheSessionCanConfirmItsConsent() {
	s.confirmingConsents(true)
	connector, grant := s.connector()
	config := s.config(connector, grant)
	opened := s.client.createSession(s.returningTo(s.session(config, nil), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	id, connection := asked["authorization_id"].(string), asked["connection_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	bob := s.data.createUser()
	bobs := bob.createSession(s.session(config, nil))

	s.Equal(refusedConfirmation, s.confirm(bob.opens("/v1/agents/sessions/"+bobs.Id+"/events"), id, code))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, connection).Status)

	s.Equal(consentConnected, s.confirm(events, id, code)["status"], "the user of the session still can")
}

func (s *ChatLoginsSuite) TestAConfirmationAfterTheConsentExpiredIsRefused() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	id := asked["authorization_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	s.expireConsent(id)

	s.Equal(refusedConfirmation, s.confirm(events, id, code))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
	s.Equal(1, s.attemptsOn(asked["connection_id"].(string)), "the prune deletes the expired grant")
}

// The reply stopped before the person signed in, so no call waits for the login: the confirmation alone hands the
// consent back, and the chat carries on.
func (s *ChatLoginsSuite) TestAConfirmationAfterTheReplyStoppedCarriesTheChatOn() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "interrupt"}))
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		if frame["type"] == "tool_ran" && frame["tool"] == loginCallTool {
			break
		}
	}
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")

	s.Equal(consentConnected, s.confirm(events, asked["authorization_id"].(string), code)["status"])
	s.Equal(connectorEchoText, s.carryOn(events).ran["result"], "the chat carries on as after a callback")
}

// A refused confirmation is the sender's to fix, so only its socket hears of it.
func (s *ChatLoginsSuite) TestARefusedConfirmationReachesOnlyTheSocketThatSentIt() {
	s.confirmingConsents(true)
	opened, events, asked := s.askedReturningTo(nativeReturnURL)
	other := s.client.opens("/v1/agents/sessions/" + opened + "/events")
	id := asked["authorization_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")

	s.Equal(refusedConfirmation, s.confirm(events, id, "not-"+code))
	s.Equal("consent_confirmed", s.confirm(events, id, code)["type"])
	s.Equal("consent_confirmed", s.consentFrameOn(other)["type"], "the other watcher saw no refusal")
}

// A confirmation whose read of the consent fails gets the socket's answer to any failure, and the consent stays, so
// the same confirmation succeeds when it is sent again.
func (s *ChatLoginsSuite) TestAConfirmationWhoseReadFailsCanBeSentAgain() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	id := asked["authorization_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	s.failFirstQueries("caa.consumed_at IS NOT NULL", 1)

	failed := s.confirm(events, id, code)

	s.Equal(map[string]any{"type": "error", "context": "consent", "code": "model_failed", "error_type": "unavailable",
		"error": "something went wrong", "doc_url": "https://getstream.io/agents/docs/api/errors/#model_failed"}, failed)
	s.Equal(consentConnected, s.confirm(events, id, code)["status"])
}

// A chat whose chosen connection's scheme was dropped begins its consent again without it, and that consent still
// waits for the confirmation of the session that asked.
func (s *ChatLoginsSuite) TestAChatLoginBegunAgainWithoutADroppedSchemeWaitsForTheSessionsConfirmation() {
	s.confirmingConsents(true)
	s.enableClientCredentials()
	connector, grant := s.connectorOf(oauth2code.Name+", "+oauth2cc.Name, "scopes:\n  list: [chat:write]\n")
	old := s.userConnection(s.client, connector, oauth2cc.Name)
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_connections SET status = ? WHERE id = ?", store.ConnectionNeedsReauthorization, old)
	s.Require().NoError(err)
	s.revise(connector, func(manifest *core.Manifest) { manifest.Schemes = []string{oauth2code.Name} })
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), map[string]string{"crm": old}), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	s.Require().NotEqual(old, asked["connection_id"])

	back := s.finishedElsewhere(asked)

	s.Equal(consentAwaitingConfirmation, back.Query().Get("status"))
	s.Equal(consentConnected, s.confirm(events, asked["authorization_id"].(string), back.Query().Get("confirmation_code"))["status"])
}

// The connection was deleted while its grant waited, so there is nothing to store the grant in.
func (s *ChatLoginsSuite) TestAConfirmationAfterTheConnectionWasDeletedIsRefused() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	id, connection := asked["authorization_id"].(string), asked["connection_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))

	s.Equal(refusedConfirmation, s.confirm(events, id, code))
	_, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), connection)
	s.ErrorIs(err, store.ErrNoConnectorConnection, "the confirmation stores no connection again")
}

// The user's connections were deleted while the grant waited, so there is nothing to store the grant in.
func (s *ChatLoginsSuite) TestAConfirmationAfterTheUsersConnectionsWereDeletedIsRefused() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+s.client.userID+"/connections", nil, nil))

	s.Equal(refusedConfirmation, s.confirm(events, asked["authorization_id"].(string), code))
	_, err := s.store.ConnectorConnections.GetAny(context.Background(), s.customerID(), asked["connection_id"].(string))
	s.ErrorIs(err, store.ErrNoConnectorConnection, "the confirmation stores no connection again")
}

// The user's other session is another conversation, so the consent of the first is not its to confirm.
func (s *ChatLoginsSuite) TestAnotherSessionOfTheUserCannotConfirmTheConsent() {
	s.confirmingConsents(true)
	connector, grant := s.connector()
	config := s.config(connector, grant)
	opened := s.client.createSession(s.returningTo(s.session(config, nil), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	id, connection := asked["authorization_id"].(string), asked["connection_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	second := s.client.createSession(s.session(config, nil))

	s.Equal(refusedConfirmation, s.confirm(s.client.opens("/v1/agents/sessions/"+second.Id+"/events"), id, code))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, connection).Status)

	confirmed, after := s.confirmedAndCarriedOn(events, id, code)
	s.Equal(consentConnected, confirmed["status"], "the session that asked still can")
	s.Equal(connectorEchoText, after.ran["result"])
}

// A guest named as the session's user is another person than that user.
func (s *ChatLoginsSuite) TestAGuestNamedAsTheUserCannotConfirmTheConsent() {
	s.confirmingConsents(true)
	connector, grant := s.connector()
	config := s.config(connector, grant)
	opened := s.client.createSession(s.returningTo(s.session(config, nil), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	id, connection := asked["authorization_id"].(string), asked["connection_id"].(string)
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")
	named := s.signedIn(auth.KindGuest, s.client.userID, guest)
	guests := named.createSession(s.session(config, nil))

	s.Equal(refusedConfirmation, s.confirm(named.opens("/v1/agents/sessions/"+guests.Id+"/events"), id, code))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, connection).Status)
	s.Equal(consentConnected, s.confirm(events, id, code)["status"], "the user of the session still can")
}

// A backend that watches the session acting for its user confirms as the user's device does.
func (s *ChatLoginsSuite) TestABackendWatchingTheSessionForItsUserConfirmsTheConsent() {
	s.confirmingConsents(true)
	opened, events, asked := s.askedReturningTo(nativeReturnURL)
	backend := s.serverClient.actingFor(s.client).opens("/v1/agents/sessions/" + opened + "/events")
	code := s.finishedElsewhere(asked).Query().Get("confirmation_code")

	s.Equal(map[string]any{"type": "consent_confirmed", "authorization_id": asked["authorization_id"],
		"connection_id": asked["connection_id"], "status": consentConnected}, s.confirm(backend, asked["authorization_id"].(string), code))
	s.Equal(connectorEchoText, s.carryOn(events).ran["result"])
}

// The router cannot tell whether the app asked for a confirmation, so it begins no consent, and the model is told
// the connector cannot be connected now. A later ask, once the policy reads again, begins one that waits.
func (s *ChatLoginsSuite) TestAChatLoginIsNotBegunWhileTheAppPolicyCannotBeRead() {
	s.confirmingConsents(true)
	connector, grant := s.connector()
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.uncachedAppPolicy()
	s.failFirstQueries("(scope = 'app') AND (scope_id = '"+s.customerID()+"')", 1)

	s.ask(opened.Id)
	told := s.carryOn(events).ran["result"]

	s.Contains(told, `"status":"unavailable"`, "no consent was begun")
	s.await(events, "responded")
	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	s.Equal(consentAwaitingConfirmation, s.finishedElsewhere(asked).Query().Get("status"))
}

// With the setting false, a native app's login connects at the callback as on the base, and the used attempt stays
// until it expires, as the base keeps it.
func (s *ChatLoginsSuite) TestWithConfirmationFalseANativeChatLoginConnectsAtTheCallback() {
	s.confirmingConsents(false)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	connection := asked["connection_id"].(string)

	back := s.finishedElsewhere(asked)

	s.Equal(url.Values{"from": {"composer"}, "connection_id": {connection}, "status": {consentConnected}}, back.Query())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionOf(s.client, connection).Status)
	s.Equal(1, s.attemptsOn(connection))
	s.Equal(connectorEchoText, s.carryOn(events).ran["result"])
}

// The setting is read once, when the consent begins: turning it off mid-consent still holds the grant of a consent
// begun with it on.
func (s *ChatLoginsSuite) TestASettingTurnedOffAfterAConsentBeganStillHoldsItsGrant() {
	s.confirmingConsents(true)
	_, _, asked := s.askedReturningTo(nativeReturnURL)
	s.requireConsentConfirmation(false)

	s.Equal(consentAwaitingConfirmation, s.finishedElsewhere(asked).Query().Get("status"))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
}

// The setting is read once, when the consent begins: turning it on mid-consent stores the grant of a consent begun
// with it off at the callback.
func (s *ChatLoginsSuite) TestASettingTurnedOnAfterAConsentBeganStoresItsGrantAtTheCallback() {
	s.confirmingConsents(false)
	_, _, asked := s.askedReturningTo(nativeReturnURL)
	s.requireConsentConfirmation(true)

	s.Equal(consentConnected, s.finishedElsewhere(asked).Query().Get("status"))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
}

// A grant the router could not hold is stored nowhere, so the router revokes it at a provider that asks for that,
// as it does for any grant it leaves unstored.
func (s *ChatLoginsSuite) TestAGrantThatCouldNotBeHeldIsRevoked() {
	s.confirmingConsents(true)
	_, events, asked := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	b, authorize := s.handedOffElsewhere(asked)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failQueries("attempt_data_key_version = ")

	back, err := url.Parse(b.finish(s.consent(authorize)).Header.Get("Location"))

	s.Require().NoError(err)
	s.Equal(consentFailed, back.Query().Get("status"))
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke), "the tokens nothing stored are revoked")
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
	s.Contains(s.carryOn(events).ran["result"], `"status":"failed"`, "the waiting call ends")
}

// A PUT that stores another client_id after the exchange read its client does not stop the revoke of a grant the router
// could not hold: the revoke is made as the client the exchange used.
func (s *ChatLoginsSuite) TestAGrantThatCouldNotBeHeldIsRevokedAsTheClientTheExchangeUsedWhenAPutReplacesIt() {
	s.confirmingConsents(true)
	connector, events, asked := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	b, authorize := s.handedOffElsewhere(asked)
	callback := s.consent(authorize)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	s.failQueries("attempt_data_key_version = ")
	putStatus := s.putReplacementClientAfterTheNextClientRead(connector)

	back, err := url.Parse(b.finish(callback).Header.Get("Location"))

	s.Require().NoError(err)
	s.Equal(int32(http.StatusOK), putStatus.Load(), "the PUT ran after the exchange read its client")
	s.Equal(consentFailed, back.Query().Get("status"))
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke), "the tokens nothing stored are revoked")
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
	s.Contains(s.carryOn(events).ran["result"], `"status":"failed"`, "the waiting call ends")
}

// A new revision that no longer takes a user's connection ends the confirmation without storing the grant. Nothing
// can store it later, so the router revokes it.
func (s *ChatLoginsSuite) TestAHeldGrantThatAConfirmationCannotStoreIsRevoked() {
	connector, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	s.revise(connector, func(m *core.Manifest) { m.Owners = []string{core.OwnerApp} })
	before := len(s.provider.Revoked())

	s.Equal(consentFailed, s.confirm(events, asked["authorization_id"].(string), code)["status"])

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
	s.Equal(ConnectionStatus(store.ConnectionPending), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
}

// The connector checks the user's email, which cannot be read, so the confirmation ends without the grant and the
// router revokes it.
func (s *ChatLoginsSuite) TestAHeldGrantWhoseOwnersEmailCannotBeReadIsRevoked() {
	s.provider.Use(fakeprovider.OpenID)
	_, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke, `
owner_email: true
scopes:
  list: [chat:write, openid]
capture:
  - name: sub
    from: id_token
    path: $.sub
  - name: email
    from: id_token
    path: $.email
identity: [sub]
`)
	before := len(s.provider.Revoked())
	s.failQueries(`"u"."email" FROM "users"`)

	s.Equal(consentFailed, s.confirm(events, asked["authorization_id"].(string), code)["status"])

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// A confirmed grant is stored, and nothing revokes it.
func (s *ChatLoginsSuite) TestAConfirmedGrantAtARevokingConnectorIsNotRevoked() {
	_, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	before := len(s.provider.Revoked())

	s.Equal(consentConnected, s.confirm(events, asked["authorization_id"].(string), code)["status"])

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionOf(s.client, asked["connection_id"].(string)).Status)
}

// The connection is deleted while the confirmation runs, after it took the held grant, so the grant has nowhere to go
// and the router revokes it.
func (s *ChatLoginsSuite) TestAHeldGrantWhoseConnectionIsDeletedDuringTheConfirmationIsRevoked() {
	connector, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	connection := asked["connection_id"].(string)
	before := len(s.provider.Revoked())
	s.hangUpOnQuery("(id = '"+connector+"') ORDER BY", func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET deleted_at = now() WHERE id = ?", connection)
		s.NoError(err)
	})

	s.Equal(consentFailed, s.confirm(events, asked["authorization_id"].(string), code)["status"])

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// The connection is deleted before the confirmation reads it, after the confirmation took the held grant, so the
// router reads the deleted connection to revoke the grant.
func (s *ChatLoginsSuite) TestAHeldGrantWhoseConnectionIsDeletedBeforeTheConfirmationReadsItIsRevoked() {
	_, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	connection := asked["connection_id"].(string)
	before := len(s.provider.Revoked())
	s.hangUpOnQuery("(id = '"+connection+"') AND (deleted_at IS NULL)", func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET deleted_at = now() WHERE id = ?", connection)
		s.NoError(err)
	})

	s.Equal(consentFailed, s.confirm(events, asked["authorization_id"].(string), code)["status"])

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// A confirmation that comes after the consent expired is refused, and leaves the consent and its grant to the prune.
func (s *ChatLoginsSuite) TestAConfirmationAfterTheConsentExpiredLeavesItsGrantToThePrune() {
	_, events, asked, code := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	id := asked["authorization_id"].(string)
	s.expireConsent(id)
	before := len(s.provider.Revoked())

	s.Equal(refusedConfirmation, s.confirm(events, id, code))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(1, s.attemptsOn(asked["connection_id"].(string)))
	_, err := s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// Deleting the connection leaves the grants that its consents held to the prune, which revokes each of them once they
// expire, from the deleted connection.
func (s *ChatLoginsSuite) TestTheHeldGrantsOfADeletedConnectionAreRevokedByThePrune() {
	s.confirmingConsents(true)
	first, second := s.twoHeldConsents(s.revokingConnector(fakeprovider.PathRevoke))
	connection := first["connection_id"].(string)
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))

	s.Empty(s.provider.Revoked()[before:], "the connection stored no grant, and the held ones wait for the prune")
	s.Equal(2, s.attemptsOn(connection))
	s.expireConsent(first["authorization_id"].(string))
	s.expireConsent(second["authorization_id"].(string))
	_, err := s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(connection))
}

// consentsOfAConnector is in the query that reads the used consents of a connector's connections, and in no other
// query of its delete.
const consentsOfAConnector = "caa.connection_id IN (SELECT"

// Deleting a user's connections revokes the grant that each of their consents held for them, after the delete
// removed the consents.
func (s *ChatLoginsSuite) TestDeletingAUsersConnectionsRevokesTheGrantEachOfTheirConsentsHeld() {
	_, _, first, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, second := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(second).Query().Get("status"))
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+s.client.userID+"/connections", nil, nil))

	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:],
		"only the two held grants: the connections stored none")
	s.Zero(s.attemptsOn(first["connection_id"].(string)) + s.attemptsOn(second["connection_id"].(string)))
}

// Two sessions' consents hold grants on the user's one connection, and deleting the user's connections revokes both.
func (s *ChatLoginsSuite) TestDeletingAUsersConnectionsRevokesEveryGrantHeldOnOneConnection() {
	s.confirmingConsents(true)
	first, _ := s.twoHeldConsents(s.revokingConnector(fakeprovider.PathRevoke))
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+s.client.userID+"/connections", nil, nil))

	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(first["connection_id"].(string)))
}

// A user whose consent was never finished holds no grant, so deleting their connections calls the provider for nothing.
func (s *ChatLoginsSuite) TestDeletingAUsersConnectionsWithAnUnfinishedConsentRevokesNothing() {
	s.confirmingConsents(true)
	connector, _, _ := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+s.client.userID+"/connections", nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.connectionsOf(s.client, connector))
}

// A callback holds a grant after the user delete read the user's stored grants and before it removed the consents,
// and the delete still revokes it.
func (s *ChatLoginsSuite) TestDeletingAUsersConnectionsRevokesAGrantHeldWhileTheDeleteRuns() {
	s.confirmingConsents(true)
	_, _, asked := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	b, authorize := s.handedOffElsewhere(asked)
	callback := s.consent(authorize)
	before := len(s.provider.Revoked())
	var held string
	s.hangUpOnQuery("''::bytea AS had_grant", func() {
		response, err := b.client.Get(callback.String())
		if err == nil {
			response.Body.Close()
			held = response.Header.Get("Location")
		}
	})

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+s.client.userID+"/connections", nil, nil))

	s.Contains(held, "status="+consentAwaitingConfirmation, "the callback held the grant while the delete ran")
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// A forced delete of a custom connector revokes the grant that one of its consents held for its user, while the
// definition the revoke reads is still there.
func (s *ChatLoginsSuite) TestAForcedDeleteOfAConnectorRevokesTheGrantItsConsentHeld() {
	connector, _, asked, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:], "only the held grant: the connection stored none")
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// A forced delete of a custom connector revokes the grant of each consent of its connections, the deleted ones too,
// and deletes those consents.
func (s *ChatLoginsSuite) TestAForcedDeleteOfAConnectorRevokesTheGrantOfEachConsentOfItsConnections() {
	s.confirmingConsents(true)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	first, _ := s.twoHeldConsents(connector, grant)
	connection := first["connection_id"].(string)
	before := len(s.provider.Revoked())
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(connection))
}

// A forced delete that refuses, here since it cannot read the definition of a stored grant, revokes no held grant
// either, and leaves the consent that holds it.
func (s *ChatLoginsSuite) TestAForcedDeleteThatRefusesRevokesNoHeldGrant() {
	s.confirmingConsents(true)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	_, asked := s.askedAt(connector, grant)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(asked).Query().Get("status"))
	s.requireConsentConfirmation(false)
	_, stored := s.askedAt(connector, grant)
	s.Require().Equal(consentConnected, s.finishedElsewhere(stored).Query().Get("status"), "the second consent stores its grant")
	before := len(s.provider.Revoked())
	s.failFirstQueries("(id = '"+connector+"') AND (revision = ", 1)

	s.Equal(http.StatusInternalServerError, s.deleteConnector(connector, true))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(asked["connection_id"].(string)), "the held consent stays, beside the used one that connected")
}

// A consent that connected at its callback holds no grant, so a forced delete leaves it to the prune, as before.
func (s *ChatLoginsSuite) TestAForcedDeleteLeavesAConsentThatHoldsNoGrant() {
	s.confirmingConsents(false)
	connector, _, asked := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentConnected, s.finishedElsewhere(asked).Query().Get("status"))

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Equal(1, s.attemptsOn(asked["connection_id"].(string)))
}

// The connection of a held consent cannot be read, so the forced delete cannot revoke its grant: it leaves the consent
// and deletes the connector all the same.
func (s *ChatLoginsSuite) TestAForcedDeleteThatCannotReadTheConnectionOfAHeldConsentLeavesIt() {
	connector, _, asked, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	before := len(s.provider.Revoked())
	s.failQueries("(id = '" + asked["connection_id"].(string) + "')")

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(1, s.attemptsOn(asked["connection_id"].(string)))
}

// A connector whose consent was never finished holds no grant, so its forced delete calls the provider for nothing.
func (s *ChatLoginsSuite) TestAForcedDeleteOfAConnectorWithAnUnfinishedConsentRevokesNothing() {
	s.confirmingConsents(true)
	connector, _, _ := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.connectionsOf(s.client, connector))
}

// The connector's consents cannot be read, so their held grant is not revoked, and the connector is deleted all the
// same.
func (s *ChatLoginsSuite) TestAForcedDeleteOfAConnectorWhoseConsentsCannotBeReadStillDeletesIt() {
	connector, _, _, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	before := len(s.provider.Revoked())
	s.failQueries(consentsOfAConnector)

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	s.Empty(s.provider.Revoked()[before:])
	s.Zero(s.connectionsOf(s.client, connector))
}

// connectorLiveConnections is in the query that asks whether a connector has a live connection, and in no query of the
// consent reads or revokes before it.
const connectorLiveConnections = "SELECT EXISTS (SELECT"

// deleteConnector is the app's delete of connector, forced or not, answered with its status.
func (s *RouterSuite) deleteConnector(connector string, force bool) int {
	path := "/v1/agents/connectors/" + connector
	if force {
		path = s.forcedConnectorPath(connector)
	}
	return s.serverClient.do(http.MethodDelete, path, nil, nil)
}

// deleteConnection is the suite's user's delete of connection, answered with its status.
func (s *ChatLoginsSuite) deleteConnection(connection string) int {
	return s.serverClient.actingFor(s.client).do(http.MethodDelete, "/v1/agents/connections/"+connection, nil, nil)
}

// connectorBindings is in the query that reads the agent configs that bind a connector, the last read of the check
// whether a connector is in use.
const connectorBindings = "binding ->> 'connector_id'"

// builtinRevokingConnector is revokingConnector seeded as a built-in, which no app can delete. It returns the
// connector and the grant of a config that binds it.
func (s *ChatLoginsSuite) builtinRevokingConnector(revoke string) (string, map[string]any) {
	id := "crm" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := s.fakeManifest(id, oauth2code.Name, "client:\n  registration: [customer]\n  auth_method: client_secret_post\n"+optInRevoke)
	manifest = strings.Replace(manifest, "  mcp: ", "  revoke: "+s.provider.URL+revoke+"\n  mcp: ", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{id + ".yaml": {Data: []byte(manifest)}}))
	s.withFakeClient(id)
	return id, s.twinGrant(id)
}

// heldOnDeletedConnection is a revoking connector whose one connection was deleted after two sessions' consents held
// a grant each, and whose configs were deleted too, so nothing keeps an unforced delete of the connector off. It
// returns the connector, the connection and the length of the fake provider's revoke log.
func (s *ChatLoginsSuite) heldOnDeletedConnection() (string, string, int) {
	s.confirmingConsents(true)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	first, _ := s.twoHeldConsents(connector, grant)
	connection := first["connection_id"].(string)
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))
	s.deleteConfigs()
	return connector, connection, len(s.provider.Revoked())
}

// deleteConfigs soft deletes the agent configs of the suite's app, which are what bind its connectors.
func (s *ChatLoginsSuite) deleteConfigs() {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE agent_configs SET deleted_at = now() WHERE customer_id = ? AND deleted_at IS NULL", s.customerID())
	s.Require().NoError(err)
}

// An unforced delete of a custom connector revokes the grant that each consent of its deleted connections held, while
// the definition the revoke reads is still there, and deletes those consents.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteOfAConnectorRevokesTheGrantOfEachConsentOfItsDeletedConnections() {
	connector, connection, before := s.heldOnDeletedConnection()

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, false))

	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(connection))
	s.Equal(http.StatusNotFound, s.deleteConnector(connector, false), "the definition is gone")
}

// A built-in cannot be deleted, so the delete of its id revokes no grant that a consent of the app's connections to it
// held.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteOfABuiltinRevokesNoHeldGrant() {
	s.confirmingConsents(true)
	connector, grant := s.builtinRevokingConnector(fakeprovider.PathRevoke)
	first, _ := s.twoHeldConsents(connector, grant)
	connection := first["connection_id"].(string)
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))
	s.deleteConfigs()
	before := len(s.provider.Revoked())

	s.Equal(http.StatusNotFound, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(connection))
}

// A connector that a binding keeps is not deleted, so its delete revokes nothing and leaves the consents to the prune.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatABindingRefusesRevokesNoHeldGrant() {
	s.confirmingConsents(true)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	first, _ := s.twoHeldConsents(connector, grant)
	connection := first["connection_id"].(string)
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))
	before := len(s.provider.Revoked())

	s.Equal(http.StatusConflict, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(connection))
}

// A live connection keeps a connector from being deleted, whatever its own consents hold.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatALiveConnectionRefusesRevokesNoHeldGrant() {
	s.confirmingConsents(true)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	first, _ := s.twoHeldConsents(connector, grant)
	s.deleteConfigs()
	before := len(s.provider.Revoked())

	s.Equal(http.StatusConflict, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(first["connection_id"].(string)))
}

// A connector whose consents hold no grant is deleted with no call to the provider, as before.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteOfAConnectorWhoseConsentsHoldNoGrantRevokesNothing() {
	s.confirmingConsents(false)
	connector, grant := s.revokingConnector(fakeprovider.PathRevoke)
	_, asked := s.askedAt(connector, grant)
	s.Require().Equal(consentConnected, s.finishedElsewhere(asked).Query().Get("status"))
	connection := asked["connection_id"].(string)
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(connection))
	s.deleteConfigs()
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(1, s.attemptsOn(connection), "the consent that held nothing waits for the prune, as before")
}

// A caller who hangs up once the delete found its grants does not stop it: the grants are revoked, the consents are
// deleted and the connector goes.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteWhoseCallerHangsUpAfterItsReadsStillDeletesTheConnector() {
	connector, connection, before := s.heldOnDeletedConnection()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpAfterQuery(connectorBindings, cancel)
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete,
		s.serverClient.requestURL(s.serverClient.base(), "/v1/agents/connectors/"+connector), nil)
	request.Header = s.serverClient.header.Clone()
	recorder := httptest.NewRecorder()

	s.server.Config.Handler.ServeHTTP(recorder, request)

	s.Equal(http.StatusNoContent, recorder.Code)
	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(connection))
	s.Equal(http.StatusNotFound, s.deleteConnector(connector, false))
}

// A delete that waits on the definition's lock after it revoked the grants ends at the bound of a forced delete, so a
// delete that no caller waits for cannot wait for the lock to go, and the connector stays.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatWaitsOnTheDefinitionEndsAtTheBound() {
	connector, _, _ := s.heldOnDeletedConnection()
	s.boundForcedDelete(300 * time.Millisecond)
	tx := s.lockDefinition(connector)
	release := time.AfterFunc(2*time.Second, func() { _ = tx.Rollback() })
	defer release.Stop()
	defer func() { _ = tx.Rollback() }()

	status := s.deleteConnector(connector, false)

	s.Equal(http.StatusInternalServerError, status)
	_ = tx.Rollback()
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil), "the connector stays")
}

// One consent that holds a grant is enough for the delete to revoke it.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteOfAConnectorRevokesTheGrantOfASingleConsent() {
	connector, _, asked, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnection(asked["connection_id"].(string)))
	s.deleteConfigs()
	before := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, false))

	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// The connector's consents cannot be read, so their grants are not revoked, and the connector is deleted all the same.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteOfAConnectorWhoseConsentsCannotBeReadStillDeletesIt() {
	connector, _, before := s.heldOnDeletedConnection()
	s.failQueries(consentsOfAConnector)

	s.Require().Equal(http.StatusNoContent, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
}

// The delete cannot read whether a live connection keeps the connector, so it refuses with a 500 before it revokes or
// changes anything.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatCannotReadTheConnectionsOfTheConnectorChangesNothing() {
	s.assertUnforcedDeleteRefusedWhenReadFails(connectorLiveConnections)
}

// The delete cannot read whether a binding keeps the connector, so it refuses with a 500 before it revokes or changes
// anything.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatCannotReadTheBindingsOfTheConnectorChangesNothing() {
	s.assertUnforcedDeleteRefusedWhenReadFails(connectorBindings)
}

// connectorStillThere says a later delete finds the connector that an earlier one left.
const connectorStillThere = "the connector is still there to delete"

// assertUnforcedDeleteRefusedWhenReadFails fails the first read that contains read, and asks for the delete.
func (s *ChatLoginsSuite) assertUnforcedDeleteRefusedWhenReadFails(read string) {
	connector, connection, before := s.heldOnDeletedConnection()
	s.failFirstQueries(read, 1)

	s.Equal(http.StatusInternalServerError, s.deleteConnector(connector, false))

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(connection))
	s.Equal(http.StatusNoContent, s.deleteConnector(connector, false), connectorStillThere)
}

// A consent that holds its grant while the delete waits for the connector's OAuth client lock is read again under
// the lock, so its grant is revoked with the others.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteRevokesAGrantHeldWhileItWaitsForTheLock() {
	connector, connection, before := s.heldOnDeletedConnection()
	consent := s.attemptIDsOn(connection)[0]
	s.setConsumed(consent, false)

	status := s.deleteConnectorUnforcedWhileLocked(connector, func() { s.setConsumed(consent, true) })

	s.Equal(http.StatusNoContent, status)
	s.Equal(slices.Concat(heldGrantRevoked, heldGrantRevoked), s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(connection))
}

// A binding that appears while the delete waits for the lock refuses the delete, and the delete revokes nothing.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatABindingRefusesUnderTheLockRevokesNothing() {
	connector, connection, before := s.heldOnDeletedConnection()

	status := s.deleteConnectorUnforcedWhileLocked(connector, s.restoreConfigs)

	s.Equal(http.StatusConflict, status)
	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(connection))
}

// A delete that cannot take the connector's OAuth client lock in time answers as a forced delete does, and changes
// nothing.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteThatCannotTakeTheLockInTimeChangesNothing() {
	connector, connection, before := s.heldOnDeletedConnection()
	s.boundForcedDelete(300 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	type answer struct {
		status int
		body   string
	}
	answered := make(chan answer, 1)
	go func() {
		status, body := s.serverClient.call(http.MethodDelete, "/v1/agents/connectors/"+connector, nil)
		answered <- answer{status, string(body)}
	}()
	got := awaitWithin(s, answered, "the delete did not answer at the bound of an unforced delete")
	status, body := got.status, []byte(got.body)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(string(body), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	s.Empty(s.provider.Revoked()[before:])
	s.Equal(2, s.attemptsOn(connection))
	s.Len(s.logged.gaveUpReading(connector), 1)
	release()
	s.Equal(http.StatusNoContent, s.deleteConnector(connector, false), connectorStillThere)
}

// The held consents went while the delete waited, so it has no grant to revoke, and a caller who hangs up still stops
// it, as before.
func (s *ChatLoginsSuite) TestAnUnforcedDeleteWhoseHeldConsentsWentWhileItWaitedStopsWhenItsCallerHangsUp() {
	connector, connection, before := s.heldOnDeletedConnection()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpAfterQuery(consentsOfAConnector, func() {
		for _, consent := range s.attemptIDsOn(connection) {
			s.setConsumed(consent, false)
		}
		s.hangUpAfterQuery(connectorBindings, cancel)
	})
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete,
		s.serverClient.requestURL(s.serverClient.base(), "/v1/agents/connectors/"+connector), nil)
	request.Header = s.serverClient.header.Clone()

	s.server.Config.Handler.ServeHTTP(httptest.NewRecorder(), request)

	s.Empty(s.provider.Revoked()[before:])
	s.Equal(http.StatusNoContent, s.deleteConnector(connector, false), connectorStillThere)
}

// deleteConnectorUnforcedWhileLocked asks for the delete of connector while the test holds the connector's OAuth
// client lock. Once the delete has read the connector's consents, it runs meanwhile, then lets the lock go. It returns
// the delete's status.
func (s *ChatLoginsSuite) deleteConnectorUnforcedWhileLocked(connector string, meanwhile func()) int {
	release := s.holdOAuthClientLock(connector)
	defer release()
	read := make(chan struct{})
	s.hangUpAfterQuery(consentsOfAConnector, func() { close(read) })
	answered := make(chan int, 1)
	go func() { answered <- s.deleteConnector(connector, false) }()
	awaitWithin(s, read, "the delete did not read the connector's consents")
	meanwhile()
	release()
	return awaitWithin(s, answered, "the delete did not answer")
}

// attemptIDsOn are the ids of the consents of connection, oldest first.
func (s *ChatLoginsSuite) attemptIDsOn(connection string) []string {
	var ids []string
	s.Require().NoError(s.store.GlobalDB().NewSelect().Table("connector_authorization_attempts").Column("id").
		Where("connection_id = ?", connection).OrderExpr("created_at, id").Scan(context.Background(), &ids))
	return ids
}

// setConsumed marks the consent as used, as its callback does, or as not used yet.
func (s *ChatLoginsSuite) setConsumed(consent string, used bool) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_authorization_attempts SET consumed_at = CASE WHEN ? THEN now() END WHERE id = ?", used, consent)
	s.Require().NoError(err)
}

// restoreConfigs undoes deleteConfigs, so the configs bind the app's connectors again.
func (s *ChatLoginsSuite) restoreConfigs() {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE agent_configs SET deleted_at = NULL WHERE customer_id = ?", s.customerID())
	s.Require().NoError(err)
}

// The hourly prune revokes the grant that an expired consent held, then deletes the consent.
func (s *ChatLoginsSuite) TestThePruneRevokesTheGrantAnExpiredConsentHeld() {
	_, _, asked, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	s.expireConsent(asked["authorization_id"].(string))
	before := len(s.provider.Revoked())

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Require().NoError(err)
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// The provider refuses the revoke, and the prune deletes the consent all the same.
func (s *ChatLoginsSuite) TestThePruneDeletesAnExpiredConsentWhoseRevokeFails() {
	_, _, asked, _ := s.heldAtARevokingConnector("/no-revoke-here")
	s.expireConsent(asked["authorization_id"].(string))

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Require().NoError(err)
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// A consent that connected at its callback holds no grant, so the prune deletes it with no call to the provider.
func (s *ChatLoginsSuite) TestThePruneDeletesAnExpiredConsentThatHoldsNoGrantWithoutARevoke() {
	s.confirmingConsents(false)
	_, _, asked := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Equal(consentConnected, s.finishedElsewhere(asked).Query().Get("status"))
	s.expireConsent(asked["authorization_id"].(string))
	before := s.provider.Hits(fakeprovider.PathRevoke)

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Require().NoError(err)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.attemptsOn(asked["connection_id"].(string)))
}

// The prune cannot read the expired consents, and says so.
func (s *ChatLoginsSuite) TestThePruneReportsAReadOfTheExpiredConsentsThatFailed() {
	s.failQueries("consumed_at IS NOT NULL AND expires_at <= now()")

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Error(err)
}

// Another router's prune deletes a consent between this prune's read and its delete, and this prune goes on.
func (s *ChatLoginsSuite) TestThePruneGoesOnWhenAnotherRouterDeletedTheConsent() {
	_, _, gone, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, kept := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(kept).Query().Get("status"))
	s.expireConsent(gone["authorization_id"].(string))
	s.expireConsent(kept["authorization_id"].(string))
	s.hangUpOnQuery("(caa.id = '"+gone["authorization_id"].(string)+"')", func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"DELETE FROM connector_authorization_attempts WHERE id = ?", gone["authorization_id"].(string))
		s.NoError(err)
	})

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.NoError(err)
	s.Zero(s.attemptsOn(kept["connection_id"].(string)))
}

// The delete of one consent fails, and the prune still deletes the others it read before it says so.
func (s *ChatLoginsSuite) TestThePruneDeletesTheRestOfItsBatchWhenOneDeleteFails() {
	_, _, failing, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, deleted := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(deleted).Query().Get("status"))
	s.expireConsent(failing["authorization_id"].(string))
	s.expireConsent(deleted["authorization_id"].(string))
	s.failQueries("(caa.id = '" + failing["authorization_id"].(string) + "')")

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Error(err)
	s.Equal(1, s.attemptsOn(failing["connection_id"].(string)))
	s.Zero(s.attemptsOn(deleted["connection_id"].(string)))
}

// The deletes of two consents fail in one batch, and the prune's error names both.
func (s *ChatLoginsSuite) TestThePruneNamesEveryDeleteThatFailedInItsBatch() {
	_, _, first, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, second := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(second).Query().Get("status"))
	s.expireConsent(first["authorization_id"].(string))
	s.expireConsent(second["authorization_id"].(string))
	s.failFirstQueries(consentDelete, 2)

	_, err := s.router.PruneExpiredConsents(context.Background())

	s.Require().Error(err)
	s.Equal(2, strings.Count(err.Error(), "store: delete authorization attempt"), err.Error())
	_, err = s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Zero(s.attemptsOn(first["connection_id"].(string))+s.attemptsOn(second["connection_id"].(string)),
		"the next prune deletes both")
}

// More expired consents than the prune reads at once are all deleted, and so are the ones no callback used.
func (s *ChatLoginsSuite) TestThePruneDeletesMoreExpiredConsentsThanItReadsAtOnce() {
	connector, _ := s.connector()
	connection := s.userConnection(s.client, connector, oauth2code.Name)
	for i := range consentPruneBatch + 1 {
		s.storeExpiredConsent(connection, fmt.Sprintf("used-%d", i), true)
	}
	s.storeExpiredConsent(connection, "unused", false)

	removed, err := s.router.PruneExpiredConsents(context.Background())

	s.Require().NoError(err)
	s.Zero(s.attemptsOn(connection))
	s.GreaterOrEqual(removed, int64(consentPruneBatch+2), "the count holds every consent it deleted")
}

// consentDelete starts the query that deletes a consent.
const consentDelete = "DELETE FROM \"connector_authorization_attempts\""

// The prune's context ends while it handles its first consent: it ends there and says why, and the next prune takes
// the consent it left.
func (s *ChatLoginsSuite) TestThePruneStopsBetweenConsentsWhenItsContextIsDone() {
	_, _, first, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, second := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(second).Query().Get("status"))
	s.expireConsent(first["authorization_id"].(string))
	s.expireConsent(second["authorization_id"].(string))
	before := len(s.provider.Revoked())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpOnQuery(consentDelete, cancel)

	_, err := s.router.PruneExpiredConsents(ctx)

	s.ErrorIs(err, context.Canceled)
	s.Len(s.provider.Revoked()[before:], 1, "the second consent waits for the next prune")
	s.Equal(2, s.attemptsOn(first["connection_id"].(string))+s.attemptsOn(second["connection_id"].(string)))
	_, err = s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.GreaterOrEqual(len(s.provider.Revoked()[before:]), 2, "the next prune revokes the second consent's grant")
	s.Zero(s.attemptsOn(first["connection_id"].(string)) + s.attemptsOn(second["connection_id"].(string)))
}

// The prune's context ends after it deleted its first consent, so no delete failed, and the prune still says why it
// ended and leaves the other consent to the next prune.
func (s *ChatLoginsSuite) TestThePruneThatEndsBetweenConsentsSaysWhy() {
	_, _, first, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, second := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(second).Query().Get("status"))
	s.expireConsent(first["authorization_id"].(string))
	s.expireConsent(second["authorization_id"].(string))
	before := len(s.provider.Revoked())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpAfterQuery(consentDelete, cancel)

	removed, err := s.router.PruneExpiredConsents(ctx)

	s.ErrorIs(err, context.Canceled)
	s.Equal(int64(1), removed)
	s.Len(s.provider.Revoked()[before:], 1)
	s.Equal(1, s.attemptsOn(first["connection_id"].(string))+s.attemptsOn(second["connection_id"].(string)))
	_, err = s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Zero(s.attemptsOn(first["connection_id"].(string)) + s.attemptsOn(second["connection_id"].(string)))
}

// The prune's first delete of a consent fails and its context ends right after, so the error names both causes.
func (s *ChatLoginsSuite) TestThePruneThatEndsAfterAFailedDeleteNamesBothCauses() {
	_, _, first, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	_, _, second := s.askedAtARevokingConnector(fakeprovider.PathRevoke)
	s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(second).Query().Get("status"))
	s.expireConsent(first["authorization_id"].(string))
	s.expireConsent(second["authorization_id"].(string))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.failFirstQueries(consentDelete, 1)
	s.hangUpAfterQuery(consentDelete, cancel)

	removed, err := s.router.PruneExpiredConsents(ctx)

	s.ErrorIs(err, context.DeadlineExceeded, "the delete that failed")
	s.ErrorIs(err, context.Canceled, "the context that ended")
	s.Zero(removed)
	s.Equal(2, s.attemptsOn(first["connection_id"].(string))+s.attemptsOn(second["connection_id"].(string)))
	_, err = s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Zero(s.attemptsOn(first["connection_id"].(string))+s.attemptsOn(second["connection_id"].(string)),
		"the next prune deletes the consents, which no other test's prune may find")
}

// The prune's context ends while it reads the connection of a consent, and the grant is still revoked.
func (s *ChatLoginsSuite) TestThePruneRevokesAGrantWhoseConnectionIsReadAfterItsContextEnded() {
	_, _, asked, _ := s.heldAtARevokingConnector(fakeprovider.PathRevoke)
	s.expireConsent(asked["authorization_id"].(string))
	before := len(s.provider.Revoked())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpOnQuery("(id = '"+asked["connection_id"].(string)+"')", cancel)

	_, err := s.router.PruneExpiredConsents(ctx)

	s.Error(err, "the delete of the consent ran after the context ended")
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
	_, err = s.router.PruneExpiredConsents(context.Background())
	s.Require().NoError(err)
	s.Zero(s.attemptsOn(asked["connection_id"].(string)), "the next prune deletes the consent, which no other test's prune may find")
}

// These tests expect the same results as the existing tests of the same consents, now with the setting on.

func (s *ChatLoginsSuite) TestWithConfirmationOnAChatLoginReturningToAnHTTPSPageConnectsAtTheCallback() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(appReturnURL)

	page, location, _ := s.loggedIn(asked)

	s.Equal(launchPageFrom(appOrigin), page)
	s.Equal(s.backAtTheApp(asked["connection_id"].(string)), location)
	s.Equal(connectorEchoText, s.carryOn(events).ran["result"])
}

func (s *ChatLoginsSuite) TestWithConfirmationOnAChatLoginWithoutAReturnURLEndsExactlyAsOnBase() {
	s.confirmingConsents(true)
	connector, grant := s.connector()
	opened := s.client.createSession(s.session(s.config(connector, grant), nil))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.ask(opened.Id)
	asked := s.loginOn(events, "")
	page, location, body := s.loggedIn(asked)

	s.assertEndsAsOnBase(asked["connection_id"].(string), page, location, body)
}

// TestWithConfirmationOnABackendsConsentReturningToANativeAppConnectsAtTheCallback: a consent
// that the backend begins (createAuthorization) has no session to confirm it.
func (s *ChatLoginsSuite) TestWithConfirmationOnABackendsConsentReturningToANativeAppConnectsAtTheCallback() {
	s.confirmingConsents(true)
	connector, _ := s.connector()
	as := s.serverClient.actingFor(s.client)
	var created Connection
	s.Require().Equal(http.StatusCreated, as.do(http.MethodPost, "/v1/agents/connections", userOwned(connector, s.client), &created))
	var started Authorization
	s.Require().Equal(http.StatusCreated, as.do(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations",
		AuthorizationRequest{ReturnURL: nativeReturnURL}, &started))

	b := newBrowser(&s.RouterSuite, s.provider)
	back, err := url.Parse(b.finish(s.consent(b.handOff(started))).Header.Get("Location"))
	s.Require().NoError(err)

	s.Equal(url.Values{"from": {"composer"}, "connection_id": {created.ID}, "status": {consentConnected}}, back.Query())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.connectionOf(s.client, created.ID).Status)
}

func (s *ChatLoginsSuite) TestWithConfirmationOnALoginDeniedAtTheProviderEndsAsOnBase() {
	s.confirmingConsents(true)
	_, events, asked := s.askedReturningTo(nativeReturnURL)
	s.provider.Use(fakeprovider.ClientCredentials, fakeprovider.ConsentDenied)

	back := s.finishedElsewhere(asked)

	s.Equal(url.Values{"from": {"composer"}, "connection_id": {asked["connection_id"].(string)}, "status": {consentDenied}},
		back.Query())
	s.Equal(conversation.AuthorizationDeclined, s.loginEndedOn(events), "the waiting call is told the person declined")
	s.Zero(s.attemptsOn(asked["connection_id"].(string)), "no used attempt is left that a session could read as a held grant")
}

// askedAtARevokingConnector is a session of the suite's user returning to a native app that asked for a login at a
// connector that revokes the grants it leaves unstored, at revoke, a path of the fake provider. It returns the
// connector, the session's events socket and the login.
func (s *ChatLoginsSuite) askedAtARevokingConnector(revoke string, extra ...string) (string, *websocket.Conn, map[string]any) {
	connector, grant := s.revokingConnector(revoke, extra...)
	events, asked := s.askedAt(connector, grant)
	return connector, events, asked
}

// revokingConnector is a connector that revokes the grants it leaves unstored, at revoke, a path of the fake provider.
// It returns the connector and the grant of a config that binds it.
func (s *ChatLoginsSuite) revokingConnector(revoke string, extra ...string) (string, map[string]any) {
	connector, grant := s.connectorWith(optInRevoke + strings.Join(extra, ""))
	s.revise(connector, func(m *core.Manifest) { m.Endpoints["revoke"] = s.provider.URL + revoke })
	return connector, grant
}

// askedAt is a new session of the suite's user, returning to a native app, that asked for a login at connector. It
// returns the session's events socket and the login.
func (s *ChatLoginsSuite) askedAt(connector string, grant map[string]any) (*websocket.Conn, map[string]any) {
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), nativeReturnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	return events, s.loginOn(events, "")
}

// twoHeldConsents is two sessions' logins at connector, each finished in another browser, whose grants the router
// holds on the user's one connection.
func (s *ChatLoginsSuite) twoHeldConsents(connector string, grant map[string]any) (map[string]any, map[string]any) {
	var logins []map[string]any
	for range 2 {
		_, asked := s.askedAt(connector, grant)
		s.Require().Equal(consentAwaitingConfirmation, s.finishedElsewhere(asked).Query().Get("status"))
		logins = append(logins, asked)
	}
	s.Require().Equal(logins[0]["connection_id"], logins[1]["connection_id"], "both sessions use the user's one connection")
	return logins[0], logins[1]
}

// heldAtARevokingConnector is askedAtARevokingConnector with require_consent_confirmation on, its login finished in
// another browser, so the router holds its grant. It returns the confirmation code too.
func (s *ChatLoginsSuite) heldAtARevokingConnector(revoke string, extra ...string) (string, *websocket.Conn, map[string]any, string) {
	s.confirmingConsents(true)
	connector, events, asked := s.askedAtARevokingConnector(revoke, extra...)
	back := s.finishedElsewhere(asked)
	s.Require().Equal(consentAwaitingConfirmation, back.Query().Get("status"))
	return connector, events, asked, back.Query().Get("confirmation_code")
}

// expireConsent moves the expiry of the consent id into the past, which no caller can ask for.
func (s *RouterSuite) expireConsent(id string) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_authorization_attempts SET expires_at = now() - interval '1 second' WHERE id = ?", id)
	s.Require().NoError(err)
}

// storeExpiredConsent stores an expired consent on connection under state, used by a callback when used. Its blob
// does not open, as a consent sealed under a key the router no longer has.
func (s *ChatLoginsSuite) storeExpiredConsent(connection, state string, used bool) {
	attempt := &store.ConnectorAuthorizationAttempt{ID: store.NewID(), CustomerID: s.customerID(), ConnectionID: connection,
		Kind: store.AttemptConsent, StateHash: store.AuthorizationStateHash(state + connection), AttemptSealed: []byte("sealed"),
		KEKVersion: 1, ExpiresAt: time.Now().Add(time.Minute)}
	s.Require().NoError(s.store.ConnectorAuthorizationAttempts.Insert(context.Background(), attempt))
	if used {
		_, err := s.store.ConnectorAuthorizationAttempts.Consume(context.Background(), state+connection)
		s.Require().NoError(err)
	}
	s.expireConsent(attempt.ID)
}

// confirmingConsents gives the test an app of its own, and sets require_consent_confirmation to confirm.
func (s *ChatLoginsSuite) confirmingConsents(confirm bool) {
	s.useApp(s.data.createApp())
	s.requireConsentConfirmation(confirm)
}

// requireConsentConfirmation puts the policy of the test's app, which lists the return URLs the tests send, with
// require_consent_confirmation set to confirm.
func (s *ChatLoginsSuite) requireConsentConfirmation(confirm bool) {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app", map[string]any{
		"allowed_return_urls": []string{"https://app.example/connectors/done", "io.getstream.assistant:/gmail",
			"http://127.0.0.1/done"},
		"require_consent_confirmation": confirm,
	}, nil))
}

// finishedElsewhere finishes the consent in a browser that opened launch_url with the token in the fragment.
// It returns the URL that the callback sent that browser to.
func (s *ChatLoginsSuite) finishedElsewhere(asked map[string]any) *url.URL {
	b, authorize := s.handedOffElsewhere(asked)
	back, err := url.Parse(b.finish(s.consent(authorize)).Header.Get("Location"))
	s.Require().NoError(err)
	return back
}

// handedOffElsewhere opens launch_url with the token in the fragment in a new browser, which hands the consent off.
// It returns that browser and the provider's authorize URL it was given.
func (s *ChatLoginsSuite) handedOffElsewhere(asked map[string]any) (*browser, string) {
	b := newBrowser(&s.RouterSuite, s.provider)
	b.get(asked["launch_url"].(string) + "#handoff_token=" + asked["handoff_token"].(string)).Body.Close()
	return b, b.handOff(s.started(asked))
}

// uncachedAppPolicy writes the policy of the test's app again, as it is, so the next read of it goes to Postgres.
// The API's own write reads the policy back, which caches it again.
func (s *ChatLoginsSuite) uncachedAppPolicy() {
	document, err := s.store.Policies.Get(context.Background(), store.ScopeApp, s.customerID())
	s.Require().NoError(err)
	s.Require().NoError(s.store.Policies.Upsert(context.Background(),
		&store.Policy{Scope: store.ScopeApp, ScopeID: s.customerID(), Document: document}))
}

// askedReturningTo is a session of the suite's user returning to returnURL that asked for a login, with its events
// socket and the login it shows.
func (s *ChatLoginsSuite) askedReturningTo(returnURL string) (string, *websocket.Conn, map[string]any) {
	connector, grant := s.connector()
	opened := s.client.createSession(s.returningTo(s.session(s.config(connector, grant), nil), returnURL))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.ask(opened.Id)
	return opened.Id, events, s.loginOn(events, "")
}

// confirm sends confirm_consent on events, and returns its answer: consent_confirmed, or the
// error frame of the consent.
func (s *ChatLoginsSuite) confirm(events *websocket.Conn, id, code string) map[string]any {
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "confirm_consent", "authorization_id": id, "confirmation_code": code}))
	return s.consentFrameOn(events)
}

// consentFrameOn is the next consent_confirmed or consent error frame on events.
func (s *ChatLoginsSuite) consentFrameOn(events *websocket.Conn) map[string]any {
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		if frame["type"] == "consent_confirmed" || frame["type"] == "error" && frame["context"] == "consent" {
			return frame
		}
	}
}

// confirmedAndCarriedOn sends the right code and returns the answer with what the chat showed.
// The call that waited for the login may run before or after consent_confirmed.
func (s *ChatLoginsSuite) confirmedAndCarriedOn(events *websocket.Conn, id, code string) (map[string]any, carriedOn) {
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "confirm_consent", "authorization_id": id, "confirmation_code": code}))
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	var confirmed map[string]any
	var seen carriedOn
	for confirmed == nil || seen.ran == nil {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		switch {
		case frame["type"] == "consent_confirmed" || frame["type"] == "error" && frame["context"] == "consent":
			confirmed = frame
		case frame["type"] == "tool_ran" && frame["tool"] == loginCallTool:
			seen.ran = frame
		case frame["type"] == "conversation_updated" && loginIn(frame, "connected") != nil && len(seen.statuses) == 0:
			seen.statuses = append(seen.statuses, "connected")
		}
	}
	return confirmed, seen
}

// loginEndedOn is the authorization status of the step of loginCallTool once its login ended.
func (s *ChatLoginsSuite) loginEndedOn(events *websocket.Conn) string {
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		message, _ := frame["message"].(map[string]any)
		parts, _ := message["parts"].([]any)
		for _, part := range parts {
			step, _ := part.(map[string]any)
			authorization, _ := step["authorization"].(map[string]any)
			if step["name"] == loginCallTool && step["status"] == "cancelled" {
				return authorization["status"].(string)
			}
		}
	}
}

// connectedAt is when the connection's grant was stored.
func (s *ChatLoginsSuite) connectedAt(id string) time.Time {
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Require().NotNil(connection.ConnectedAt)
	return *connection.ConnectedAt
}
