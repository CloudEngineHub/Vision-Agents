//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// TestDeletingAUsersConnectionsEndsTheirGrantsAtTheProvider: the user delete revokes as a
// connection's own delete does, with the refresh token, and the provider then refuses it.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsEndsTheirGrantsAtTheProvider() {
	alice := s.data.createUser()
	id := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	stored, manifest := s.held(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	var refused *core.OutcomeError
	s.Require().ErrorAs(s.renew(stored, manifest), &refused)
	s.Equal(core.OutcomeInvalidGrant, refused.Outcome.Kind)
	s.Empty(s.logged.lines(revokeFailed, id))
}

// TestDeletingAUsersConnectionsWithoutTheOptInLeavesTheirGrantsAtTheProvider is the control:
// without revoke_on_delete nothing is sent and the held refresh token still renews, as on the
// base (2c083b25b), probed there.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsWithoutTheOptInLeavesTheirGrantsAtTheProvider() {
	alice := s.data.createUser()
	id := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, "")
	stored, manifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(stored, manifest))
}

// Each of the user's grants is revoked, not only the first.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsEndsEachOfTheirGrants() {
	alice := s.data.createUser()
	first := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	second := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	firstStored, firstManifest := s.held(first)
	secondStored, secondManifest := s.held(second)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertRefusedAtTheProvider(secondStored, secondManifest)
}

// A grant whose tokens cannot be opened does not stop the user delete, as it stops a forced
// delete of a connector: it is logged, and the grant that was read is still revoked.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsRevokesTheGrantItCouldRead() {
	alice := s.data.createUser()
	first := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	second := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	firstStored, firstManifest := s.held(first)
	s.sealUnderUnknownKey(second)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+second, nil, nil))
	s.Contains(s.logged.String(), "read the tokens of connection "+second)
}

// A store that fails after it read a grant's tokens still read them, so the user delete
// revokes that grant too.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsRevokesAGrantWhoseStoreFailsAfterTheRead() {
	alice := s.data.createUser()
	first := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	second := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	firstStored, firstManifest := s.held(first)
	secondStored, secondManifest := s.held(second)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failAfterTheRead(second)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertRefusedAtTheProvider(secondStored, secondManifest)
	s.Contains(s.logged.String(), "read the tokens of connection "+second)
}

// A revoke the provider refuses is logged, and the user's connections are deleted all the same.
func (s *AuthorizationsSuite) TestARevokeTheProviderRefusesStillDeletesTheUsersConnections() {
	alice := s.data.createUser()
	// The fake serves no such path, so it answers 404: nothing was revoked.
	id := s.usersConnection(alice, s.provider.URL+"/no-revoke-here", optInRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
	s.Contains(s.logged.line(s.T(), revokeFailed, id), "HTTP 404")
}

// TestARefusedFirstConsentEndsTheTokensItGotAtTheProvider is AI-1643's Done when: Bob finishes
// Alice's consent, nothing is stored, and the tokens the provider issued him are revoked with
// the refresh token.
func (s *AuthorizationsSuite) TestARefusedFirstConsentEndsTheTokensItGotAtTheProvider() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"+optInRevoke), alice)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAsWithEmail(alice, id, "alice@fake.example"))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertNothingStored(id)
	s.Empty(s.logged.lines(revokeFailed, id))
}

// TestARefusedFirstConsentWithoutTheOptInRevokesNothing is the control: as on the base
// (2c083b25b, probed there), the refused tokens are dropped and left to expire.
func (s *AuthorizationsSuite) TestARefusedFirstConsentWithoutTheOptInRevokesNothing() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAsWithEmail(alice, id, "alice@fake.example"))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertNothingStored(id)
}

// The opt-in is the attempt's revision's, the one the refused consent ran on: a connection made
// on a revision without it, whose consent starts on a later one with it, revokes.
func (s *AuthorizationsSuite) TestARefusedConsentReadsTheOptInFromTheRevisionItRanOn() {
	alice := s.data.createUser()
	connector := s.ownerChecked("owner_email: true\n")
	id := s.ownersConnection(connector, alice)
	s.revise(connector, func(m *core.Manifest) { m.RevokeOnDelete = true })
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAsWithEmail(alice, id, "alice@fake.example"))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
}

// A reconnect for another account drops what it got as a refused first consent does, so it
// revokes that too. The grant the connection keeps is another one, and still renews.
func (s *AuthorizationsSuite) TestAReconnectForAnotherAccountEndsOnlyTheTokensItGot() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	stored, manifest := s.held(id)
	s.provider.SwitchAccount()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Equal(s.landing(id, consentAccountMismatch), finished.Header.Get("Location"))
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.NoError(s.renew(stored, manifest))
}

// Reconnecting a connection on a revoke_on_delete connector revokes the replaced grant and keeps
// the new grant active.
func (s *AuthorizationsSuite) TestAReconnectEndsTheReplacedGrantAtTheProvider() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// A first connect sends no revoke request even when revoke_on_delete is set because no
// previous grant exists.
func (s *AuthorizationsSuite) TestAFirstConnectRevokesNothing() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	stored, manifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(stored, manifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// A reconnect without revoke_on_delete skips revokeAtProvider to avoid an extra definition read.
// The replaced grant stays valid without a revoke request.
func (s *AuthorizationsSuite) TestAReconnectWithoutTheOptInLeavesTheReplacedGrantAtTheProvider() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.connect(id)
	connector := s.get(id).ConnectorID
	firstStored, firstManifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	reads := s.definitionReads.during(connector, func() {
		s.connect(id)
	})
	secondStored, secondManifest := s.held(id)

	s.Equal(int64(4), reads)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
	s.NoError(s.renew(secondStored, secondManifest))
}

// Moving from a revision with revoke_on_delete to one without still revokes the replaced
// grant because revoke_on_delete is read from that grant's revision.
func (s *AuthorizationsSuite) TestAReconnectFromARevokingRevisionToOneWithoutEndsTheOldGrant() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	s.revise(s.get(id).ConnectorID, func(m *core.Manifest) { m.RevokeOnDelete = false })
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
}

// Moving from a revision without revoke_on_delete to one with revoke_on_delete leaves the
// replaced grant working because revoke_on_delete is read from that grant's revision.
func (s *AuthorizationsSuite) TestAReconnectFromANonRevokingRevisionToOneWithOptInLeavesTheOldGrant() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	s.revise(s.get(id).ConnectorID, func(m *core.Manifest) { m.RevokeOnDelete = true })
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
	s.NoError(s.renew(secondStored, secondManifest))
}

// A reconnect started on a non-revoking revision revokes the grant it replaces when a
// concurrent reconnect moves the connection to a revoking revision before the update commits.
func (s *AuthorizationsSuite) TestAReconnectAfterConcurrentMoveToRevokingRevisionRevokesReplacedGrant() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.connect(id)
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	var rev2Stored core.StoredCredentials
	var rev2Manifest core.ResolvedManifest
	attempts := s.retryUpdateAfterThen(id, core.CredentialState{},
		func(context.Context, core.ConnectionRef) error {
			s.revise(s.get(id).ConnectorID, func(m *core.Manifest) { m.RevokeOnDelete = true })
			s.connect(id)
			rev2Stored, rev2Manifest = s.held(id)
			return nil
		})
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	finished := alice.finish(callback)
	finalStored, finalManifest := s.held(id)

	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
	s.Equal(int32(2), attempts.Load())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(rev2Stored, rev2Manifest)
	s.NoError(s.renew(finalStored, finalManifest))
}

// A reconnect whose revoke returns 404 logs the failure and leaves the connection connected
// with the new grant working.
func (s *AuthorizationsSuite) TestAReconnectWhoseRevokeReturns404StillConnects() {
	id := s.revokingConnection(s.provider.URL+"/no-revoke-here", optInRevoke)
	s.connect(id)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, true)
	s.Contains(line, "HTTP 404")
	s.Contains(line, "after=reconnect")
	s.NoError(s.renew(secondStored, secondManifest))
}

// A reconnect whose revoke returns 500 logs the failure and leaves the connection connected
// with the new grant working.
func (s *AuthorizationsSuite) TestAReconnectWhoseRevokeReturns500StillConnects() {
	srv := s.newProxyingRevokeServer(func(string, *http.Request) (int, bool) {
		return http.StatusInternalServerError, false
	})
	id := s.revokingConnection(srv.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.assertRevoke500Logged(id)
	s.NoError(s.renew(secondStored, secondManifest))
}

func (s *AuthorizationsSuite) assertRevoke500Logged(id string) {
	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusInternalServerError)
	s.Contains(line, "after=reconnect")
}

// Reconnect revocation writes no grant_revoked audit row because the two grant_created rows
// from the consents already record the grant change.
func (s *AuthorizationsSuite) TestAReconnectThatRevokesWritesNoGrantRevokedAuditRow() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	rows := s.connectorAudit(id)
	s.Require().Len(rows, 2)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[0].Action)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[1].Action)
}

// When the credential store returns an error after the update runs, completeConsent returns
// consentFailed and sends no revoke request so the replaced grant stays usable.
func (s *AuthorizationsSuite) TestAReconnectWhoseUpdateFailsRevokesNothing() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failAfterTheRead(id)

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Equal(s.landing(id, consentFailed), finished.Header.Get("Location"))
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
}

// A consent whose update closure retries after seeing another account still connects when the
// real store holds the expected account.
func (s *AuthorizationsSuite) TestAConsentWhoseUpdateRetriesAfterAccountSwitchConnects() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.retryUpdateAfter(id, core.CredentialState{AccountID: "other-" + s.utils.uuid()})

	s.connect(id)
}

// A reconnect whose update closure retries after seeing an empty first-connect state with an
// email mismatch still connects when the real store already holds the owner's account.
func (s *AuthorizationsSuite) TestAReconnectWhoseUpdateRetriesAfterOwnerMismatchConnects() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"+optInRevoke), alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAsWithEmail(alice, id, s.provider.Email()))
	s.retryUpdateAfter(id, core.CredentialState{})

	s.Equal(s.landing(id, consentConnected), s.finishAsWithEmail(alice, id, "other@fake.example"))
}

// A reconnect resolves endpoints.revoke from the replaced grant's captured metadata so removing
// that capture rule on a later revision still revokes the previous grant.
func (s *AuthorizationsSuite) TestAReconnectRevokesAtTheReplacedGrantsMetadataEndpoint() {
	id, paths := s.revokingConnectionWithCapturedMetadata()
	firstStored, firstManifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertCapturedRevokePath(paths)
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
}

func (s *AuthorizationsSuite) revokingConnectionWithCapturedMetadata() (string, *sync.Map) {
	var paths sync.Map
	srv := s.newProxyingRevokeServer(func(token string, r *http.Request) (int, bool) {
		paths.Store(token, r.URL.Path)
		return 0, true
	})
	id := s.revokingConnection(srv.URL+fakeprovider.PathRevoke, optInRevoke)
	connector := s.get(id).ConnectorID
	s.revise(connector, func(m *core.Manifest) {
		m.Capture = append(m.Capture, core.CaptureRule{Name: "app_id", From: "token_response", Path: "$.app_id"})
		m.Endpoints["revoke"] = srv.URL + "/revoke-{metadata.app_id}"
	})
	s.connect(id)
	s.revise(connector, func(m *core.Manifest) {
		m.Capture = m.Capture[:2]
		m.Endpoints["revoke"] = srv.URL + "/wrong"
	})
	return id, &paths
}

func (s *AuthorizationsSuite) assertCapturedRevokePath(paths *sync.Map) {
	var gotPath string
	paths.Range(func(_, v any) bool { gotPath = v.(string); return false })
	s.Equal("/revoke-A0000APP", gotPath)
}

// Reconnecting when the provider reuses the same refresh token skips revocation so the
// newly stored grant stays renewable at the provider.
func (s *AuthorizationsSuite) TestAReconnectWithReusedRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstRefresh string
	id := s.revokingConnectionWithTokenRewrite(func(attempt int, token map[string]any) {
		if attempt == 1 {
			firstRefresh, _ = token[oauth2code.SuppliedRefreshToken].(string)
			return
		}
		token[oauth2code.SuppliedRefreshToken] = firstRefresh
	})
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(secondStored, secondManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Reconnecting without refresh tokens when the provider reuses the same access token skips
// revocation so the stored access token still reaches the provider.
func (s *AuthorizationsSuite) TestAReconnectWithReusedAccessTokenAndNoRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstAccess string
	id := s.revokingConnectionWithTokenRewrite(func(attempt int, token map[string]any) {
		delete(token, oauth2code.SuppliedRefreshToken)
		if attempt == 1 {
			firstAccess, _ = token[oauth2code.SuppliedAccessToken].(string)
			return
		}
		token[oauth2code.SuppliedAccessToken] = firstAccess
	})
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Reconnecting when the provider rotates the refresh token but reuses the access token skips
// revocation so a connector revoking access tokens cannot invalidate the new grant.
func (s *AuthorizationsSuite) TestAReconnectWithReusedAccessTokenAndNewRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstAccess string
	id := s.revokingConnectionWithTokenRewrite(func(attempt int, token map[string]any) {
		if attempt == 1 {
			firstAccess, _ = token[oauth2code.SuppliedAccessToken].(string)
			return
		}
		token[oauth2code.SuppliedAccessToken] = firstAccess
	})
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(secondStored, secondManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Reconnecting without refresh tokens when the provider issues distinct access tokens revokes
// the replaced access token while keeping the new grant active.
func (s *AuthorizationsSuite) TestAReconnectWithDistinctAccessTokensAndNoRefreshTokenRevokesTheOldGrant() {
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		delete(token, oauth2code.SuppliedRefreshToken)
	})
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.connect(id)
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{oauth2code.SuppliedAccessToken}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(firstStored, firstManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Replacing an oauth2_code grant through PUT /v1/agents/connections/{id}/credentials on a
// revoke_on_delete connector revokes the replaced grant at the provider and keeps the new grant
// stored and working with no extra grant_revoked audit row.
func (s *AuthorizationsSuite) TestPuttingCredentialsReplacesAndRevokesThePreviousOAuthGrant() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{oauth2code.SuppliedRefreshToken}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
	s.Empty(s.logged.lines(revokeFailed, id))
	rows := s.connectorAudit(id)
	s.Require().Len(rows, 2)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[0].Action)
	s.Equal(store.AuditReasonCredentials, rows[0].Reason)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[1].Action)
}

// Putting credentials on a pending connection sends no revoke request even when revoke_on_delete
// is set because no previous grant exists.
func (s *AuthorizationsSuite) TestPuttingCredentialsFirstTimeRevokesNothing() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	access, refresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, 1, access, refresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	stored, manifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(stored, manifest))
	s.Equal(http.StatusOK, s.mcpStatus(stored, manifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// PUT .../credentials without revoke_on_delete skips revokeAtProvider to avoid an extra
// definition read. The replaced grant stays valid without a revoke request.
func (s *AuthorizationsSuite) TestPuttingCredentialsWithoutOptInLeavesTheReplacedGrantAtTheProvider() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.connect(id)
	connection := s.get(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	var status int
	var body []byte
	reads := s.definitionReads.during(connection.ConnectorID, func() {
		status, body = s.putOAuthCredentials(id, connection.Revision, secondAccess, secondRefresh)
	})
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(int64(3), reads)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
	s.NoError(s.renew(secondStored, secondManifest))
}

// Moving the connector from revoke_on_delete: true to false after connect still revokes the
// replaced grant on PUT .../credentials because oauth2_code reads the previous grant's revision.
func (s *AuthorizationsSuite) TestPuttingCredentialsFromARevokingRevisionWhenLatestDropsItStillRevokes() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	s.revise(s.get(id).ConnectorID, func(m *core.Manifest) { m.RevokeOnDelete = false })
	secondAccess, secondRefresh := s.issueOAuthPair()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{oauth2code.SuppliedRefreshToken}, s.provider.Revoked()[revoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
}

// Replacing credentials through PUT .../credentials resolves endpoints.revoke from the replaced
// grant's captured metadata even when a later revision drops that capture rule.
func (s *AuthorizationsSuite) TestPuttingCredentialsRevokesAtTheReplacedGrantsMetadataEndpoint() {
	id, paths := s.revokingConnectionWithCapturedMetadata()
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertCapturedRevokePath(paths)
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
}

// Replacing credentials through PUT .../credentials with the same refresh token skips
// revocation so the stored grant stays renewable at the provider.
func (s *AuthorizationsSuite) TestPuttingCredentialsWithReusedRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstRefresh string
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		firstRefresh, _ = token[oauth2code.SuppliedRefreshToken].(string)
	})
	s.connect(id)
	secondAccess, _ := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, firstRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(secondStored, secondManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Replacing credentials through PUT .../credentials without refresh tokens when the access
// token is reused skips revocation so the access token still reaches the provider.
func (s *AuthorizationsSuite) TestPuttingCredentialsWithReusedAccessTokenAndNoRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstAccess string
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		delete(token, oauth2code.SuppliedRefreshToken)
		firstAccess, _ = token[oauth2code.SuppliedAccessToken].(string)
	})
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, firstAccess, "")
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Replacing credentials through PUT .../credentials with the same access token and a new
// refresh token skips revocation so access-token revocation cannot invalidate the new grant.
func (s *AuthorizationsSuite) TestPuttingCredentialsWithReusedAccessTokenAndNewRefreshTokenSkipsRevokeAndKeepsGrantActive() {
	var firstAccess string
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		firstAccess, _ = token[oauth2code.SuppliedAccessToken].(string)
	})
	s.connect(id)
	_, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, firstAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(secondStored, secondManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Replacing credentials without refresh tokens when the access token differs revokes the
// replaced access token while keeping the new grant active.
func (s *AuthorizationsSuite) TestPuttingCredentialsWithDistinctAccessTokensAndNoRefreshTokenRevokesTheOldGrant() {
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		delete(token, oauth2code.SuppliedRefreshToken)
	})
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, _ := s.issueOAuthPair()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, "")
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{oauth2code.SuppliedAccessToken}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(firstStored, firstManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// When the provider returns 500 during PUT .../credentials revocation, the router logs the
// failure and still returns 200 with the new grant stored and working.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseRevokeReturns500StillConnects() {
	srv := s.newProxyingRevokeServer(func(string, *http.Request) (int, bool) {
		return http.StatusInternalServerError, false
	})
	id := s.revokingConnection(srv.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	secondAccess, secondRefresh := s.issueOAuthPair()

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.assertRevoke500Logged(id)
	s.NoError(s.renew(secondStored, secondManifest))
}

// When the credential store returns an error after the update runs, PUT .../credentials returns
// 500 and sends no revoke request so the replaced grant stays usable.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseUpdateFailsRevokesNothing() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failAfterTheRead(id)

	status, _ := s.putOAuthCredentials(id, s.get(id).Revision, secondAccess, secondRefresh)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
}

// A credentials write whose update closure retries after a stale attempt still connects when
// the real store matches expected_revision.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseUpdateRetriesAfterStaleRevisionConnects() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	rev := s.get(id).Revision
	s.retryUpdateAfter(id, core.CredentialState{Revision: rev + 99})
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, rev, secondAccess, secondRefresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	secondStored, secondManifest := s.held(id)

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
}

// A credentials write whose update closure retries after a matching attempt and then sees a
// stale real revision returns 409 and sends no revoke request.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseUpdateRetriesAfterMatchingAttemptThenConflictRevokesNothing() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	rev := s.get(id).Revision
	realCredentials := s.router.credentials
	attempts := s.retryUpdateAfterThen(id, core.CredentialState{Revision: rev, Credentials: firstStored},
		func(ctx context.Context, ref core.ConnectionRef) error {
			return realCredentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
				state.Credentials.Version++
				return true, nil
			})
		})
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status, body := s.putOAuthCredentials(id, rev, secondAccess, secondRefresh)

	s.Equal(http.StatusConflict, status, string(body))
	s.Contains(string(body), "the revision of the connection is different from expected_revision")
	s.Equal(int32(2), attempts.Load())
	s.Equal(rev+1, s.get(id).Revision)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(firstStored, firstManifest))
}

// TestRemovingTheAppsClientEndsTheGrantsIssuedToItFirst (AI-1648): the revoke needs the
// client's secret, so it runs before the client goes. The connection stays, and needs a
// reconnect: it says so at once, and its export answers that rather than the revoked access
// token. Its grant is refused at the provider even once the same client is put back.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientEndsTheGrantsIssuedToItFirst() {
	connector, id := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	stored, manifest := s.held(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, "the connection stays, needing a reconnect")
	s.putClient(connector, s.provider.ClientSecret)
	status, exported := s.serverClient.call(http.MethodPost, tokenPath(id), nil)
	s.Equal(http.StatusConflict, status, string(exported))
	s.Contains(string(exported), "connect the account first")
	err := s.renew(stored, manifest)
	var refused *core.OutcomeError
	s.Require().ErrorAs(err, &refused)
	s.Equal(core.OutcomeInvalidGrant, refused.Outcome.Kind)
	var removed *oauth2code.ClientRemovedError
	s.False(errors.As(err, &removed), "the provider refused it, not the router: %v", err)
}

// Each grant the client issued is revoked, not only the first.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientEndsEachGrantIssuedToIt() {
	connector, first := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	second := s.clientUsersConnection(connector)
	firstStored, firstManifest := s.held(first)
	secondStored, secondManifest := s.held(second)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.putClient(connector, s.provider.ClientSecret)
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertRefusedAtTheProvider(secondStored, secondManifest)
}

// A store that fails after it read a grant's tokens still read them, so the client removal
// revokes that grant too.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientRevokesAGrantWhoseStoreFailsAfterTheRead() {
	connector, first := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	second := s.clientUsersConnection(connector)
	firstStored, firstManifest := s.held(first)
	secondStored, secondManifest := s.held(second)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failAfterTheRead(second)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.putClient(connector, s.provider.ClientSecret)
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertRefusedAtTheProvider(secondStored, secondManifest)
}

// The client's connections of one revision read it once, not once each (R1.3): a client delete
// reads every connection the client issued, opted in or not.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientReadsEachRevisionOnce() {
	connector, _ := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.clientUsersConnection(connector)

	var status int
	reads := s.definitionReads.during(connector, func() {
		status = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)
	})

	s.Require().Equal(http.StatusNoContent, status)
	s.Equal(int64(1), reads)
}

// The opt-in is each connection's revision's: of a client's connection made before the
// connector opted in and one made after, only the second is revoked.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientReadsTheOptInOfEachConnectionsRevision() {
	connector, before := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	s.revise(connector, func(m *core.Manifest) { m.RevokeOnDelete = true })
	after := s.clientUsersConnection(connector)
	beforeStored, beforeManifest := s.held(before)
	afterStored, afterManifest := s.held(after)
	hits := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(hits+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.putClient(connector, s.provider.ClientSecret)
	s.NoError(s.renew(beforeStored, beforeManifest))
	s.assertRefusedAtTheProvider(afterStored, afterManifest)
}

// TestRemovingTheAppsClientWithoutTheOptInRevokesNothing is the control: as on the base
// (2c083b25b, probed there), nothing is sent, and with the client put back the grant renews.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutTheOptInRevokesNothing() {
	connector, id := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	stored, manifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.putClient(connector, s.provider.ClientSecret)
	s.NoError(s.renew(stored, manifest))
}

// Without the opt-in the connection's credentials are not even read, so a row whose blob does
// not open stays connected, as on the base (2c083b25b, probed there); a read would have moved it
// to needs_reauthorization.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutTheOptInLeavesItsConnectionsAsTheyWere() {
	connector, id := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_connections SET credentials_sealed = 'not a sealed blob' WHERE id = ?", id)
	s.Require().NoError(err)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

// A provider app's record holds no client, so removing it revokes nothing and still removes it.
func (s *AuthorizationsSuite) TestRemovingAProviderAppWithoutAClientRemovesIt() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, "/v1/agents/connectors/linq/oauth-client",
		ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid(), SigningSecret: "whsec_" + s.utils.uuid()}, nil))
	var listQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/linq/oauth-client", nil, nil))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, nil))
	s.Zero(listQueries.Load())
}

// A revoke the provider refuses is logged, and the client is removed all the same.
func (s *AuthorizationsSuite) TestARevokeTheProviderRefusesStillRemovesTheClient() {
	connector, id := s.clientConnection(s.provider.URL+"/no-revoke-here", optInRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Contains(s.logged.line(s.T(), revokeFailed, id), "HTTP 404")
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, "nothing was revoked")
}

// usersConnection is owner's connected connection to a connector at the fake with its revoke
// endpoint at revoke; extra is more manifest YAML.
func (s *AuthorizationsSuite) usersConnection(owner *testClient, revoke, extra string) string {
	id := s.ownersConnection(s.withFakeClient(s.revokingConnector("customer", revoke, extra)), owner)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(owner, id))
	return id
}

// clientUsersConnection is a new user's connection to connector, connected with the app's
// client clientConnection put.
func (s *AuthorizationsSuite) clientUsersConnection(connector string) string {
	bob := s.data.createUser()
	id := s.ownersConnection(connector, bob)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(bob, id))
	return id
}

// assertRefusedAtTheProvider is stored's refresh token refused by the provider: its grant was
// revoked.
func (s *AuthorizationsSuite) assertRefusedAtTheProvider(stored core.StoredCredentials, manifest core.ResolvedManifest) {
	var refused *core.OutcomeError
	s.Require().ErrorAs(s.renew(stored, manifest), &refused)
	s.Equal(core.OutcomeInvalidGrant, refused.Outcome.Kind)
}

// definitionReads counts the queries that read the definitions of one connector, from the
// moment its connector field is set.
type definitionReads struct {
	connector atomic.Pointer[string]
	reads     atomic.Int64
	expired   atomic.Int64
}

func (r *definitionReads) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if ctx.Err() != nil {
		if connector := r.connector.Load(); connector != nil && strings.Contains(event.Query, "connector_definitions") &&
			strings.Contains(event.Query, *connector) {
			r.expired.Add(1)
		}
	}
	return ctx
}

func (r *definitionReads) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if connector := r.connector.Load(); connector != nil && strings.Contains(event.Query, "connector_definitions") &&
		strings.Contains(event.Query, *connector) {
		r.reads.Add(1)
	}
}

// expiredDuring counts queries to connector's definitions whose context had already expired
// when the query started.
func (r *definitionReads) expiredDuring(connector string, run func()) int64 {
	r.expired.Store(0)
	r.connector.Store(&connector)
	defer r.connector.Store(nil)
	run()
	return r.expired.Load()
}

// clientConnection is a connector whose client is the app's own, put as the fake's, with its
// revoke endpoint at revoke, and an app-owned connection to it connected with that client.
func (s *AuthorizationsSuite) clientConnection(revoke, extra string) (connector, id string) {
	connector = s.revokingConnector("customer", revoke, extra)
	s.putClient(connector, s.provider.ClientSecret)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	return connector, created.ID
}

// failingAfterTheRead is a credential store whose Update of the connections in ids runs as the
// store's does, then fails, as a store does whose unlock fails after it read the tokens.
type failingAfterTheRead struct {
	core.CredentialStore
	ids []string
}

func (f failingAfterTheRead) Update(ctx context.Context, ref core.ConnectionRef,
	fn func(*core.CredentialState, func() error) (bool, error)) error {
	err := f.CredentialStore.Update(ctx, ref, fn)
	if err == nil && slices.Contains(f.ids, ref.ConnectionID) {
		return errors.New("test: the store failed after the read")
	}
	return err
}

// failAfterTheRead makes the router's credential store fail after it read the tokens of each of
// ids, until the test ends.
func (s *AuthorizationsSuite) failAfterTheRead(ids ...string) {
	credentials := s.router.credentials
	s.router.credentials = failingAfterTheRead{CredentialStore: credentials, ids: ids}
	s.T().Cleanup(func() { s.router.credentials = credentials })
}

// retryingUpdateAfterFirstAttempt runs fn once against a throwaway copy of initial before
// calling the real store, simulating an optimistic-concurrency retry.
type retryingUpdateAfterFirstAttempt struct {
	core.CredentialStore
	id         string
	initial    core.CredentialState
	afterFirst func(context.Context, core.ConnectionRef) error
	retried    atomic.Bool
	attempts   atomic.Int32
}

func (r *retryingUpdateAfterFirstAttempt) Update(ctx context.Context, ref core.ConnectionRef,
	fn func(*core.CredentialState, func() error) (bool, error)) error {
	if ref.ConnectionID == r.id && !r.retried.Swap(true) {
		attempt := r.initial
		r.attempts.Add(1)
		_, _ = fn(&attempt, func() error { return nil })
		if r.afterFirst != nil {
			if err := r.afterFirst(ctx, ref); err != nil {
				return err
			}
		}
		return r.CredentialStore.Update(ctx, ref, func(state *core.CredentialState, checkpoint func() error) (bool, error) {
			r.attempts.Add(1)
			return fn(state, checkpoint)
		})
	}
	return r.CredentialStore.Update(ctx, ref, fn)
}

// retryUpdateAfter makes the next Update of id invoke fn once with initial before running
// against the real store.
func (s *AuthorizationsSuite) retryUpdateAfter(id string, initial core.CredentialState) {
	s.retryUpdateAfterThen(id, initial, nil)
}

// retryUpdateAfterThen makes the next Update of id invoke fn once with initial, run afterFirst
// before retrying against the real store, and return the count of fn attempts.
func (s *AuthorizationsSuite) retryUpdateAfterThen(id string, initial core.CredentialState,
	afterFirst func(context.Context, core.ConnectionRef) error) *atomic.Int32 {
	credentials := s.router.credentials
	wrapper := &retryingUpdateAfterFirstAttempt{
		CredentialStore: credentials,
		id:              id,
		initial:         initial,
		afterFirst:      afterFirst,
	}
	s.router.credentials = wrapper
	s.T().Cleanup(func() { s.router.credentials = credentials })
	return &wrapper.attempts
}

// revokingConnectionWithTokenRewrite creates a pending connection whose token endpoint
// proxies through a rewriting server for each consent exchange.
func (s *AuthorizationsSuite) revokingConnectionWithTokenRewrite(rewrite func(attempt int, token map[string]any)) string {
	srv := s.newRewritingTokenServer(rewrite)
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.revise(s.get(id).ConnectorID, func(m *core.Manifest) {
		m.Endpoints["token"] = srv.URL + fakeprovider.PathToken
	})
	return id
}

// newRewritingTokenServer proxies token exchanges to the fake provider and calls rewrite on
// each 200 JSON payload before returning it.
func (s *AuthorizationsSuite) newRewritingTokenServer(rewrite func(attempt int, token map[string]any)) *httptest.Server {
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, s.provider.URL+fakeprovider.PathToken, bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := s.provider.Client().Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var parsed map[string]any
		if resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &parsed) == nil && rewrite != nil {
			rewrite(int(attempts.Add(1)), parsed)
			if updated, err := json.Marshal(parsed); err == nil {
				raw = updated
			}
		}
		for k, values := range resp.Header {
			if strings.EqualFold(k, "Content-Length") {
				continue
			}
			for _, v := range values {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
	}))
	s.T().Cleanup(srv.Close)
	return srv
}

func (s *AuthorizationsSuite) mcpStatus(stored core.StoredCredentials, manifest core.ResolvedManifest) int {
	accessCred, _, err := s.scheme.Retrieve(context.Background(), stored, manifest, core.RetrieveOptions{})
	s.Require().NoError(err)
	client := &http.Client{Transport: s.scheme.Wrap(s.provider.Client().Transport, accessCred)}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, s.provider.URL+fakeprovider.PathMCP,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	s.Require().NoError(err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	s.Require().NoError(err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// issueOAuthPair obtains a fresh access and refresh token pair from the fake provider via a
// temporary connection consent, so tests can pass real provider tokens to PUT .../credentials.
func (s *AuthorizationsSuite) issueOAuthPair() (access, refresh string) {
	id := s.revokingConnectionWithTokenRewrite(func(_ int, token map[string]any) {
		access, _ = token[oauth2code.SuppliedAccessToken].(string)
		refresh, _ = token[oauth2code.SuppliedRefreshToken].(string)
	})
	s.connect(id)
	s.Require().NotEmpty(access)
	s.Require().NotEmpty(refresh)
	return access, refresh
}

// Reading the connection before revoking lets PUT .../credentials return 200 even if the caller
// cancels during a slow revoke. The detached revoke still ends the replaced grant.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseSlowRevokeOutlastsDeadlineReturns200() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := make(chan struct{})
	var once sync.Once
	target, err := url.Parse(s.provider.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = s.provider.Client().Transport
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		once.Do(func() { close(reached) })
		cancel()
		r.URL.Path = fakeprovider.PathRevoke
		proxy.ServeHTTP(w, r)
	}))
	defer slow.Close()
	id := s.revokingConnection(slow.URL+"/revoke", optInRevoke)
	s.connect(id)
	prev := s.get(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.servePutOAuthCredentials(ctx, id, prev.Revision, secondAccess, secondRefresh)
	select {
	case <-reached:
	default:
		s.Require().FailNow("the slow revoke endpoint was never reached")
	}
	s.ErrorIs(ctx.Err(), context.Canceled)
	s.Require().Equal(http.StatusOK, answer.Code, answer.Body.String())
	var updated Connection
	s.Require().NoError(json.Unmarshal(answer.Body.Bytes(), &updated))
	s.Equal(prev.Revision+1, updated.Revision)
	s.Equal(ConnectionStatus(store.ConnectionConnected), updated.Status)
	secondStored, secondManifest := s.held(id)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// If reading the updated connection fails after PUT .../credentials commits, the router returns 500.
// The router still revokes the replaced grant because the new credentials are already saved.
func (s *AuthorizationsSuite) TestPuttingCredentialsWhoseGetConnectionFailsStillRevokesPreviousGrant() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	prev := s.get(id)
	firstStored, firstManifest := s.held(id)
	secondAccess, secondRefresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.beforeQueryOnce("agent_configs AS ac", cancel)

	answer := s.servePutOAuthCredentials(ctx, id, prev.Revision, secondAccess, secondRefresh)
	secondStored, secondManifest := s.held(id)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.NoError(s.renew(secondStored, secondManifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

func (s *AuthorizationsSuite) putOAuthCredentials(id string, expectedRevision int, access, refresh string) (int, []byte) {
	return s.putOAuthCredentialsFor(s.serverClient, id, expectedRevision, access, refresh)
}

func (s *AuthorizationsSuite) putOAuthCredentialsAs(owner *testClient, id string, expectedRevision int, access, refresh string) (int, []byte) {
	return s.putOAuthCredentialsFor(s.serverClient.actingFor(owner), id, expectedRevision, access, refresh)
}

func (s *AuthorizationsSuite) putOAuthCredentialsFor(client *testClient, id string, expectedRevision int, access, refresh string) (int, []byte) {
	values := oauthCredentialValues(access, refresh)
	return client.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{
		"expected_revision": expectedRevision,
		"values":            values,
	})
}

func (s *AuthorizationsSuite) servePutOAuthCredentials(ctx context.Context, id string, expectedRevision int, access, refresh string) *httptest.ResponseRecorder {
	body, err := json.Marshal(map[string]any{
		"expected_revision": expectedRevision,
		"values":            oauthCredentialValues(access, refresh),
	})
	s.Require().NoError(err)
	client := s.serverClient
	request := httptest.NewRequestWithContext(ctx, http.MethodPut, client.requestURL(client.base(), "/v1/agents/connections/"+id+"/credentials"), bytes.NewReader(body))
	request.Header = client.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	s.server.Config.Handler.ServeHTTP(recorder, request)
	return recorder
}

func oauthCredentialValues(access, refresh string) map[string]string {
	values := map[string]string{
		oauth2code.SuppliedAccessToken: access,
		oauth2code.SuppliedExpiresAt:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		oauth2code.SuppliedScope:       "chat:write",
	}
	if refresh != "" {
		values[oauth2code.SuppliedRefreshToken] = refresh
	}
	return values
}

func (s *AuthorizationsSuite) assertRevokeLogLevel(line string, wantError bool) {
	expected, forbidden := "level=WARN", "level=ERROR"
	if wantError {
		expected, forbidden = forbidden, expected
	}
	s.Contains(line, expected)
	s.NotContains(line, forbidden)
}

func (s *AuthorizationsSuite) assertRevokeHTTPStatus(line string, status int) {
	s.Contains(line, fmt.Sprintf("HTTP %d", status))
}

func (s *AuthorizationsSuite) assertRevokeAppFields(line string) {
	s.Contains(line, "app_id="+s.customerID())
	s.Contains(line, "api_key="+s.app.key)
}

func (s *AuthorizationsSuite) revokeHeaders(jsonBody, bearerInvalidToken bool) http.Header {
	header := http.Header{}
	if jsonBody {
		header.Set("Content-Type", "application/json")
	}
	if bearerInvalidToken {
		header.Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	}
	return header
}

func (s *AuthorizationsSuite) newRevokeResponseServer(status int, header http.Header, body string) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		for k, values := range header {
			for _, v := range values {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	s.T().Cleanup(srv.Close)
	return srv
}

func (s *AuthorizationsSuite) deleteWithRevokeAnswer(status int, jsonBody, bearerInvalidToken bool, body string) string {
	srv := s.newRevokeResponseServer(status, s.revokeHeaders(jsonBody, bearerInvalidToken), body)
	id := s.revokingConnection(srv.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))
	return s.logged.line(s.T(), revokeFailed, id)
}

func (s *AuthorizationsSuite) deleteWithRevokeErrorCode(status int, code string) string {
	return s.deleteWithRevokeAnswer(status, true, false, fmt.Sprintf(`{"error":%q}`, code))
}

func (s *AuthorizationsSuite) deleteClientCredentialsWithRevokeAnswer(status int, jsonBody, bearerInvalidToken bool, body string) string {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ClientCredentials)
	clientCredentials, err := oauth2cc.New(oauth2cc.Config{HTTP: s.provider.Client(), PublicEndpoint: loopbackOrPublic})
	s.Require().NoError(err)
	s.connectors.Schemes[oauth2cc.Name] = clientCredentials
	s.T().Cleanup(func() { delete(s.connectors.Schemes, oauth2cc.Name) })

	srv := s.newRevokeResponseServer(status, s.revokeHeaders(jsonBody, bearerInvalidToken), body)
	connector := "fakecc" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := fmt.Sprintf("id: %s\nrevision: 1\nname: Fake CC\nschemes: [%s]\nrevoke_on_delete: true\nendpoints:\n  token: %s\n  revoke: %s\n  mcp: %s\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n",
		connector, oauth2cc.Name, s.provider.URL+fakeprovider.PathToken, srv.URL+fakeprovider.PathRevoke, s.provider.URL+fakeprovider.PathMCP)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {Data: []byte(manifest)}}))

	sent := appOwned(connector)
	sent["auth_scheme"] = oauth2cc.Name
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", sent, &created))
	putStatus, putBody := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", map[string]any{
		"expected_revision": created.Revision,
		"values": map[string]string{
			oauth2cc.SuppliedClientID:     s.provider.ClientID,
			oauth2cc.SuppliedClientSecret: s.provider.ClientSecret,
		},
	})
	s.Require().Equal(http.StatusOK, putStatus, string(putBody))

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+created.ID, nil, nil))
	return s.logged.line(s.T(), revokeFailed, created.ID)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseClientWasRemovedLogsErrorWithNoRevokeHit() {
	connector, id := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.Require().NoError(s.store.ConnectorOAuthClients.Delete(context.Background(), s.customerID(), connector, core.ClientCustomer))
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, true)
	s.Contains(line, "was removed")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns500InvalidGrantLogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusInternalServerError, "invalid_grant")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusInternalServerError)
	s.Contains(line, "invalid_grant")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns500InvalidAuthLogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusInternalServerError, "invalid_auth")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusInternalServerError)
	s.Contains(line, "invalid_auth")
}

func (s *AuthorizationsSuite) TestDeletingAClientCredentialsConnectionWhoseRevokeReturns500InvalidGrantLogsError() {
	line := s.deleteClientCredentialsWithRevokeAnswer(http.StatusInternalServerError, true, false, `{"error":"invalid_grant"}`)
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusInternalServerError)
	s.Contains(line, "invalid_grant")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns401BearerInvalidTokenLogsError() {
	line := s.deleteWithRevokeAnswer(http.StatusUnauthorized, false, true, "")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusUnauthorized)
}

func (s *AuthorizationsSuite) TestDeletingAClientCredentialsConnectionWhoseRevokeReturns401BearerInvalidTokenLogsError() {
	line := s.deleteClientCredentialsWithRevokeAnswer(http.StatusUnauthorized, false, true, "")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusUnauthorized)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns401InvalidClientLogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusUnauthorized, "invalid_client")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusUnauthorized)
	s.Contains(line, "invalid_client")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns200OkFalseWithInvalidTokenHeaderLogsError() {
	line := s.deleteWithRevokeAnswer(http.StatusOK, true, true, `{"ok":false}`)
	s.assertRevokeLogLevel(line, true)
	s.Contains(line, "ok_false")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns429LogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusTooManyRequests, "rate_limited")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusTooManyRequests)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns403InsufficientScopeLogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusForbidden, "insufficient_scope")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusForbidden)
	s.Contains(line, "insufficient_scope")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns400ServerErrorLogsError() {
	line := s.deleteWithRevokeErrorCode(http.StatusBadRequest, "server_error")
	s.assertRevokeLogLevel(line, true)
	s.assertRevokeHTTPStatus(line, http.StatusBadRequest)
	s.Contains(line, "server_error")
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWhoseRevokeReturns400InvalidGrantLogsWarn() {
	line := s.deleteWithRevokeErrorCode(http.StatusBadRequest, "invalid_grant")
	s.assertRevokeLogLevel(line, false)
	s.assertRevokeHTTPStatus(line, http.StatusBadRequest)
	s.Contains(line, "invalid_grant")
}
