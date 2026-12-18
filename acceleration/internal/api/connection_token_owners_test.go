//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/apikey"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A token export follows the connector's owners, as a consent and a credentials put do.

// An app connection made before its connector took only user connections exports no token, and
// its expired grant is not renewed for the export.
func (s *ConnectionTokenSuite) TestTheTokenOfAConnectionWhoseOwnerTheConnectorNoLongerTakesIsRefusedBeforeAnyRenewal() {
	connector, id := s.appConnectionDueForRenewal()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {
		Data: []byte(strings.Replace(s.manifest(connector, oauth2code.Name), "revision: 1", "revision: 2", 1) + "owners: [user]\n"),
	}}))
	renewals := s.provider.Refreshes()

	status, failure := s.refusedExport(id)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, "user"), failure)
	s.Equal(renewals, s.provider.Refreshes(), "the export asked for a renewal")
	s.Empty(s.exports(id))
}

// The control: a connector that still takes the app renews the grant on export. The fake provider
// refuses the renewal, so the answer is a 503.
func (s *ConnectionTokenSuite) TestAnExportForAConnectionTheConnectorStillTakesRenewsItsGrant() {
	_, id := s.appConnectionDueForRenewal()
	renewals := s.provider.Refreshes()

	status, failure := s.refusedExport(id)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal("unavailable", failure.Code)
	s.Equal(renewals+1, s.provider.Refreshes())
	s.Empty(s.exports(id))
}

// An app slack connection made before slack took only user connections exports no token.
func (s *ConnectionTokenSuite) TestTheTokenOfAnAppConnectionToSlackIsRefused() {
	shipped, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	seedBuiltInAs(s.T(), s.store, withoutOwners(s.T(), string(shipped)), "slack", 10, "")
	old := store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: "slack", DefinitionRevision: 10,
		OwnerType: store.OwnerApp, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.store.ConnectorConnections.Insert(context.Background(), s.connectors, &old))

	status, failure := s.refusedExport(old.ID)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict("slack", "user"), failure)
	s.Empty(s.exports(old.ID))
}

// A user's connection to a connector that now takes only app connections exports no key either,
// even for a backend acting for that user.
func (s *ConnectionTokenSuite) TestTheTokenOfAUserConnectionToAConnectorThatNowTakesOnlyTheAppIsRefused() {
	alice := s.data.createUser()
	asAlice := s.serverClient.actingFor(alice)
	connector := s.connector(apikey.Name)
	var created Connection
	s.Require().Equal(http.StatusCreated, asAlice.do(http.MethodPost, "/v1/agents/connections", userOwned(connector, alice), &created))
	s.Require().Equal(http.StatusOK, asAlice.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", keyValues(), nil))
	s.reviseOwners(connector, apikey.Name, store.OwnerApp)

	status, payload := asAlice.call(http.MethodPost, tokenPath(created.ID), nil)

	s.Equal(http.StatusConflict, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(ownerConflict(connector, store.OwnerApp), answered.Error)
	s.NotContains(string(payload), "the-key")
	s.Empty(s.exports(created.ID))
}

// An export whose connector cannot be read exports nothing and says only that something went
// wrong, as a credentials put does.
func (s *ConnectionTokenSuite) TestAnExportWhoseConnectorCannotBeReadExportsNothing() {
	_, id := s.appConnectionDueForRenewal()
	renewals := s.provider.Refreshes()
	s.failFirstQueries(definitionsTable, 1)

	status, failure := s.refusedExport(id)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Equal(renewals, s.provider.Refreshes(), "the export asked for a renewal")
	s.Empty(s.exports(id))
}

// appConnectionDueForRenewal is an app connection to a built-in at the fake whose manifest leaves
// owners out. Its grant, from the app's own client, has expired, so an export asks for a renewal first.
func (s *ConnectionTokenSuite) appConnectionDueForRenewal() (connector, id string) {
	connector = s.builtin(oauth2code.Name)
	s.putOwnClient(connector)
	id = s.connection(appOwned(connector))
	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": 1, "values": map[string]string{
			oauth2code.SuppliedAccessToken: "the-access-token", oauth2code.SuppliedRefreshToken: "the-refresh-token",
			oauth2code.SuppliedExpiresAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), oauth2code.SuppliedScope: "chat:write"}})
	s.Require().Equal(http.StatusOK, status, string(body))
	return connector, id
}

// An export of a connection whose internal connector the app no longer sees answers as it did
// before the owner rule: a scheme that does not export is still a 403, and one that does is a 500.
func (s *ConnectionTokenSuite) TestAnExportOfAConnectionToAConnectorTheAppNoLongerSeesAnswersAsBefore() {
	for scheme, want := range map[string]struct {
		status int
		error  ErrorDetail
	}{
		bearer.Name: {http.StatusForbidden, ErrorDetail{Type: ErrorTypePermission, Code: errcode.Forbidden, DocURL: "https://getstream.io/agents/docs/api/errors/#forbidden",
			Message: `the token of a connection with the auth scheme "bearer" cannot be exported`}},
		apikey.Name: {http.StatusInternalServerError, internalFailure},
	} {
		s.Run(scheme, func() {
			s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
			// The connector is the app's own, so no other test's app lists it.
			connector := "custom_export" + strings.ReplaceAll(s.utils.uuid(), "-", "")
			manifest, err := core.ParseManifest([]byte(s.manifest(connector, scheme) + "internal: true\n"))
			s.Require().NoError(err)
			_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
			s.Require().NoError(err)
			id := s.connection(appOwned(connector))
			credentials := keyValues()
			if scheme == bearer.Name {
				credentials = map[string]any{"expected_revision": 1, "values": map[string]string{bearer.SuppliedToken: "the-token"}}
			}
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", credentials, nil))
			s.dropInternalConnectors()

			status, failure := s.refusedExport(id)

			s.Equal(want.status, status)
			s.Equal(want.error, failure)
			s.Empty(s.exports(id))
		})
	}
}

// reviseOwners stores revision 2 of the app's own connector, taking scheme and only owner.
func (s *ConnectionTokenSuite) reviseOwners(connector, scheme, owner string) {
	manifest, err := core.ParseManifest([]byte(strings.Replace(s.manifest(connector, scheme), "revision: 1", "revision: 2", 1) +
		"owners: [" + owner + "]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
}

// refusedExport asks for the token of the connection with ID id and returns the status and the error.
func (s *ConnectionTokenSuite) refusedExport(id string) (int, ErrorDetail) {
	status, payload := s.serverClient.call(http.MethodPost, tokenPath(id), nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}
