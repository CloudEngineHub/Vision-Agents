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

// An export of a connection whose connector the app cannot see answers 404, as for an unknown
// connector. The scheme does not matter, even one that never exports.
func (s *ConnectionTokenSuite) TestAnExportOfAConnectionToAConnectorTheAppNoLongerSeesIsNotFound() {
	for _, scheme := range []string{bearer.Name, apikey.Name} {
		s.Run(scheme, func() {
			s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
			connector := s.connectorWith(scheme, internalLine)
			id := s.connection(appOwned(connector))
			credentials := keyValues()
			if scheme == bearer.Name {
				credentials = map[string]any{"expected_revision": 1, "values": map[string]string{bearer.SuppliedToken: "the-token"}}
			}
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", credentials, nil))
			s.dropInternalConnectors()

			status, failure := s.refusedExport(id)

			s.Equal(http.StatusNotFound, status)
			s.Equal(connectorNotFound(connector), failure)
			s.Empty(s.exports(id))
		})
	}
}

// An export right after one that cached the key reads the connector too, so it answers 404 and
// hands out nothing more.
func (s *ConnectionTokenSuite) TestAnExportWithACachedKeyOfAConnectionToAConnectorTheAppNoLongerSeesIsNotFound() {
	s.useInternalApp()
	connector := s.connectorWith(apikey.Name, internalLine)
	id := s.connection(appOwned(connector))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", keyValues(), nil))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, tokenPath(id), nil, nil))
	s.dropInternalConnectors()

	status, payload := s.serverClient.call(http.MethodPost, tokenPath(id), nil)

	s.Equal(http.StatusNotFound, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(connectorNotFound(connector), answered.Error)
	s.NotContains(string(payload), "the-key")
	s.Len(s.exports(id), 1)
}

// The control: a connection whose pinned revision is gone, of a connector the app still sees, is
// the router's fault. The export answers 500, not the 404 of a connector the app cannot see.
func (s *ConnectionTokenSuite) TestAnExportWhosePinnedRevisionIsGoneAnswersInternalError() {
	id := s.connection(appOwned(s.connector(apikey.Name)))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", keyValues(), nil))
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		pinGoneRevision, id)
	s.Require().NoError(err)

	status, failure := s.refusedExport(id)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Empty(s.exports(id))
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
