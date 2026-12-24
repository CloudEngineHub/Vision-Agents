//go:build integration

package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// everyPreregistration is a client.registration listing every registration a record can have.
const everyPreregistration = "customer, managed, operator"

// oauthConnector seeds a built-in connector id whose client.registration is registrations,
// as a router start with that file would. Seeding it again with the same list changes nothing.
func (s *StoreSuite) oauthConnector(id, registrations string) {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{id + ".yaml": {Data: []byte(fmt.Sprintf(`
id: %s
revision: 1
name: Acme
category: Testing
endpoints:
  mcp: https://mcp.acme.example/mcp
schemes: [oauth2_code]
client:
  registration: [%s]
tool_sources:
  - kind: mcp
    endpoint: mcp
`, id, registrations))}}))
}

// oauthClient puts a customer client for the connector, with a sealed secret unless change
// says otherwise, and returns it as stored. The connector is seeded taking every registration.
func (s *StoreSuite) oauthClient(customerID, connectorID string, change func(*ConnectorOAuthClient)) ConnectorOAuthClient {
	s.oauthConnector(connectorID, everyPreregistration)
	client := &ConnectorOAuthClient{
		CustomerID:   customerID,
		ConnectorID:  connectorID,
		Registration: core.ClientCustomer,
		ClientID:     "client-" + newID(),
		AuthMethod:   core.AuthClientSecretBasic,
		SecretSealed: []byte("sealed secret"),
		KEKVersion:   1,
	}
	if change != nil {
		change(client)
	}
	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, client)
	s.Require().NoError(err)
	return *client
}

func (s *StoreSuite) TestPuttingAnOAuthClientAgainReplacesItsOneRow() {
	first := s.oauthClient("acme-app", "github", nil)

	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, AuthMethod: core.AuthClientSecretPost,
		SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)

	s.Require().NoError(err)
	s.False(created)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.Require().NoError(err)
	s.Equal([]byte("rotated secret"), found.SecretSealed)
	s.Equal(2, found.KEKVersion)
	s.Equal(core.AuthClientSecretPost, found.AuthMethod)
	s.True(first.CreatedAt.Equal(found.CreatedAt), "created once")
	s.True(found.UpdatedAt.After(first.UpdatedAt))
	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM connector_oauth_clients").Scan(&rows))
	s.Equal(1, rows)
}

func (s *StoreSuite) TestTheFirstPutOfAnOAuthClientCreatesIt() {
	s.oauthConnector("github", everyPreregistration)
	client := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer, ClientID: "public",
		AuthMethod: core.AuthNone,
	}

	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, client)

	s.Require().NoError(err)
	s.True(created)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.Require().NoError(err)
	s.Equal("public", found.ClientID)
	s.Empty(found.SecretSealed, "a public client has no secret")
	s.Zero(found.KEKVersion)
}

func (s *StoreSuite) TestAnOAuthClientIsOnlyItsOwnCustomers() {
	s.oauthClient("acme-app", "github", nil)

	_, err := s.store.ConnectorOAuthClients.Get(s.ctx, "other-app", "github")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
	s.ErrorIs(s.store.ConnectorOAuthClients.Delete(s.ctx, "other-app", "github", core.ClientCustomer), ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.NoError(err, "the other customer's delete left it")
}

func (s *StoreSuite) TestAnOAuthClientIsPerConnector() {
	s.oauthClient("acme-app", "github", nil)

	_, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "salesforce")

	s.ErrorIs(err, ErrNoConnectorOAuthClient)
}

func (s *StoreSuite) TestDeletingAnOAuthClientRemovesIt() {
	s.oauthClient("acme-app", "github", nil)

	s.Require().NoError(s.store.ConnectorOAuthClients.Delete(s.ctx, "acme-app", "github", core.ClientCustomer))

	_, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
	s.ErrorIs(s.store.ConnectorOAuthClients.Delete(s.ctx, "acme-app", "github", core.ClientCustomer), ErrNoConnectorOAuthClient)
}

func (s *StoreSuite) TestDeletingAnOAuthClientIfUnchangedLeavesReplacedOrOtherClientsAlone() {
	first := s.oauthClient("acme-app", "github", nil)

	// Each filter column must match or the row stays.
	deleted, err := s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "other-app", "github", core.ClientCustomer, first.ClientID, first.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)
	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "other-connector", core.ClientCustomer, first.ClientID, first.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)
	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientOperator, first.ClientID, first.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)
	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, "other-client", first.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)

	// Rotating the secret with the same client_id advances updated_at, so the stale timestamp misses.
	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, AuthMethod: core.AuthClientSecretPost,
		SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)
	s.Require().NoError(err)
	s.Require().True(rotated.UpdatedAt.After(first.UpdatedAt))

	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, first.ClientID, first.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.Require().NoError(err)
	s.Equal(rotated.UpdatedAt, found.UpdatedAt)

	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, rotated.ClientID, rotated.UpdatedAt)
	s.Require().NoError(err)
	s.True(deleted)
	_, err = s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)

	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, rotated.ClientID, rotated.UpdatedAt)
	s.Require().NoError(err)
	s.False(deleted)
}

func (s *StoreSuite) TestUpsertAdvancesUpdatedAtAndBlocksStaleDeleteUnderClockSkew() {
	first := s.oauthClient("acme-app", "github", nil)
	s.True(first.CreatedAt.Equal(first.UpdatedAt))

	future := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_oauth_clients SET updated_at = ? WHERE customer_id = 'acme-app' AND connector_id = 'github'",
		future)
	s.Require().NoError(err)

	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, AuthMethod: core.AuthClientSecretPost,
		SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)
	s.Require().NoError(err)
	s.False(created)
	wantUpdatedAt := future.Add(time.Microsecond)
	s.True(rotated.UpdatedAt.Equal(wantUpdatedAt), "got %s want %s", rotated.UpdatedAt, wantUpdatedAt)

	deleted, err := s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, first.ClientID, future)
	s.Require().NoError(err)
	s.False(deleted)

	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "github")
	s.Require().NoError(err)
	s.Equal([]byte("rotated secret"), found.SecretSealed)
	s.True(found.UpdatedAt.Equal(wantUpdatedAt), "got %s want %s", found.UpdatedAt, wantUpdatedAt)

	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "github", core.ClientCustomer, rotated.ClientID, rotated.UpdatedAt)
	s.Require().NoError(err)
	s.True(deleted)
}

func (s *StoreSuite) TestUpsertReportsUpdateViaXmaxWhenUpdatedAtMatchesCreatedAt() {
	first := s.oauthClient("acme-app", "github", nil)
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_oauth_clients SET created_at = ?, updated_at = ? WHERE customer_id = 'acme-app' AND connector_id = 'github'",
		future.Add(time.Microsecond), future)
	s.Require().NoError(err)

	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)
	s.Require().NoError(err)
	s.False(created)
	s.True(rotated.CreatedAt.Equal(rotated.UpdatedAt))
}

func (s *StoreSuite) TestUpsertReportsUpdateViaXmaxWhenUpsertRunsInSameMicrosecondAsInsert() {
	s.oauthConnector("github", everyPreregistration)
	t0 := s.base
	first := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: "client-1", AuthMethod: core.AuthClientSecretBasic,
		SecretSealed: []byte("sealed secret"), KEKVersion: 1,
	}
	created, err := s.store.ConnectorOAuthClients.upsertAt(s.ctx, first, t0)
	s.Require().NoError(err)
	s.True(created)
	s.True(first.CreatedAt.Equal(t0), "got %s want %s", first.CreatedAt, t0)
	s.True(first.UpdatedAt.Equal(t0), "got %s want %s", first.UpdatedAt, t0)

	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, AuthMethod: core.AuthClientSecretPost,
		SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	created, err = s.store.ConnectorOAuthClients.upsertAt(s.ctx, rotated, t0)
	s.Require().NoError(err)
	s.False(created)
	s.True(rotated.CreatedAt.Equal(t0), "got %s want %s", rotated.CreatedAt, t0)
	wantUpdatedAt := t0.Add(time.Microsecond)
	s.True(rotated.UpdatedAt.Equal(wantUpdatedAt), "got %s want %s", rotated.UpdatedAt, wantUpdatedAt)
}

func (s *StoreSuite) TestUpsertUsesCurrentTimeWhenExistingUpdatedAtIsInThePast() {
	first := s.oauthClient("acme-app", "github", nil)
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_oauth_clients SET updated_at = ? WHERE customer_id = 'acme-app' AND connector_id = 'github'",
		past)
	s.Require().NoError(err)

	before := time.Now().UTC().Truncate(time.Microsecond)
	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: first.ClientID, SecretSealed: []byte("rotated secret"), KEKVersion: 2,
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)
	s.Require().NoError(err)
	s.False(created)
	s.False(rotated.UpdatedAt.Before(before), "got %s before %s", rotated.UpdatedAt, before)
}

func (s *StoreSuite) TestUpsertAdvancesUpdatedAtForProviderAppOnlyRowUnderClockSkew() {
	first := s.oauthClient("acme-app", "acme_line", func(c *ConnectorOAuthClient) {
		c.ClientID, c.AuthMethod, c.SecretSealed, c.KEKVersion = "", "", nil, 0
		c.ProviderAppID = "line-" + newID()
		c.SigningSecretSealed, c.SigningKEKVersion = []byte("initial signing"), 1
	})
	future := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_oauth_clients SET updated_at = ? WHERE customer_id = 'acme-app' AND connector_id = 'acme_line'",
		future)
	s.Require().NoError(err)

	rotated := &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_line", Registration: core.ClientCustomer,
		ProviderAppID: first.ProviderAppID, SigningSecretSealed: []byte("rotated signing"), SigningKEKVersion: 2,
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, rotated)
	s.Require().NoError(err)
	s.False(created)
	wantUpdatedAt := future.Add(time.Microsecond)
	s.True(rotated.UpdatedAt.Equal(wantUpdatedAt), "got %s want %s", rotated.UpdatedAt, wantUpdatedAt)

	deleted, err := s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "acme_line", core.ClientCustomer, "", future)
	s.Require().NoError(err)
	s.False(deleted)

	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_line")
	s.Require().NoError(err)
	s.Equal([]byte("rotated signing"), found.SigningSecretSealed)
	s.True(found.UpdatedAt.Equal(wantUpdatedAt), "got %s want %s", found.UpdatedAt, wantUpdatedAt)

	deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "acme_line", core.ClientCustomer, "", rotated.UpdatedAt)
	s.Require().NoError(err)
	s.True(deleted)
}

func (s *StoreSuite) TestUpsertAcceptsProviderAppIDAtMaxLength() {
	s.oauthConnector("acme_chat", everyPreregistration)
	want := strings.Repeat("A", 2048)
	created, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: core.ClientManaged,
		ClientID: "created", ProviderAppID: want,
	})

	s.Require().NoError(err)
	s.True(created)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
	s.Require().NoError(err)
	s.Equal(want, found.ProviderAppID)
}

func (s *StoreSuite) TestUpsertRejectsProviderAppIDOverMaxLength() {
	s.oauthConnector("acme_chat", everyPreregistration)
	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: core.ClientManaged,
		ClientID: "created", ProviderAppID: strings.Repeat("A", 2049),
	})

	var invalid *ValidationError
	s.Require().ErrorAs(err, &invalid)
	s.Equal("provider_app_id", invalid.Field)
	_, err = s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
}

// The guard is in the statement of the write, so a put of the provider app alone leaves a stored
// signing secret alone, and a put that sends the secret or a client replaces it.
func (s *StoreSuite) TestAProviderAppPutWithNoClientAndNoSigningSecretKeepsTheStoredSecret() {
	first := s.oauthClient("acme-app", "acme_line", func(c *ConnectorOAuthClient) {
		c.ClientID, c.AuthMethod, c.SecretSealed, c.KEKVersion = "", "", nil, 0
		c.ProviderAppID = "line-" + newID()
		c.SigningSecretSealed, c.SigningKEKVersion = []byte("signing"), 1
	})
	alone := func() *ConnectorOAuthClient {
		return &ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: "acme_line", Registration: core.ClientCustomer,
			ProviderAppID: first.ProviderAppID}
	}

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, alone())

	s.ErrorIs(err, ErrSigningSecretKept)
	s.NotErrorIs(err, ErrOAuthClientRegistration)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_line")
	s.Require().NoError(err)
	s.Equal([]byte("signing"), found.SigningSecretSealed)

	// A record of another registration still gets the registration refusal. The signing secret guard
	// applies to the customer's record only, so the operator's record takes the same put.
	other := s.oauthClient("acme-app", "acme_other", func(c *ConnectorOAuthClient) { c.Registration = core.ClientOperator })
	_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_other", Registration: core.ClientCustomer, ProviderAppID: "line-" + newID()})
	s.ErrorIs(err, ErrOAuthClientRegistration)
	s.NotErrorIs(err, ErrSigningSecretKept)
	s.Equal(core.ClientOperator, other.Registration)

	// The guard applies to the customer's record only: a provider app put on a record of another
	// registration replaces the secret.
	for _, registration := range []core.ClientRegistrationMethod{core.ClientOperator, core.ClientManaged} {
		connector := "acme_" + string(registration)
		held := s.oauthClient("acme-app", connector, func(c *ConnectorOAuthClient) {
			c.Registration = registration
			c.ClientID, c.AuthMethod, c.SecretSealed, c.KEKVersion = "", "", nil, 0
			c.ProviderAppID = "line-" + newID()
			c.SigningSecretSealed, c.SigningKEKVersion = []byte("signing"), 1
		})
		_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: connector,
			Registration: registration, ProviderAppID: held.ProviderAppID})
		s.NoError(err, registration)
	}

	withClient := alone()
	withClient.ClientID = "the-apps-client"
	_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, withClient)
	s.Require().NoError(err)
	found, err = s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_line")
	s.Require().NoError(err)
	s.Empty(found.SigningSecretSealed)
	_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, alone())
	s.Require().NoError(err, "a record without a signing secret takes the put")
}

func (s *StoreSuite) TestACustomerClientNeitherReplacesNorDeletesTheOperatorsOne() {
	operator := s.oauthClient("acme-app", "slack", func(c *ConnectorOAuthClient) { c.Registration = core.ClientOperator })

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "slack", Registration: core.ClientCustomer, ClientID: "the-apps-own",
	})

	s.ErrorIs(err, ErrOAuthClientRegistration)
	s.ErrorIs(s.store.ConnectorOAuthClients.Delete(s.ctx, "acme-app", "slack", core.ClientCustomer), ErrNoConnectorOAuthClient)

	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "slack")
	s.Require().NoError(err)
	s.Equal(core.ClientOperator, found.Registration)
	s.Equal(operator.ClientID, found.ClientID)
}

// managedClient puts the app the router created for the customer at the connector, with its
// provider app and a sealed signing secret, and returns it as stored.
func (s *StoreSuite) managedClient(customerID, connectorID, providerAppID string) ConnectorOAuthClient {
	return s.eventsClient(customerID, connectorID, providerAppID, "")
}

// eventsClient is managedClient for a record put with an events id; eventsID may be empty.
func (s *StoreSuite) eventsClient(customerID, connectorID, providerAppID, eventsID string) ConnectorOAuthClient {
	return s.oauthClient(customerID, connectorID, func(c *ConnectorOAuthClient) {
		c.Registration = core.ClientManaged
		c.ProviderAppID = providerAppID
		c.SigningSecretSealed = []byte("sealed signing secret of " + providerAppID)
		c.SigningKEKVersion = 1
		c.EventsID = eventsID
	})
}

func (s *StoreSuite) TestARecordIsFoundByItsEventsIDAtItsConnectorOnly() {
	acme := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())
	globex := s.eventsClient("globex-app", "acme_chat", "A0GLOBEX", rand.Text())

	found, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", acme.EventsID)
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
	s.Equal(acme.EventsID, found.EventsID)
	s.Equal([]byte("sealed signing secret of A012ABCD0A0"), found.SigningSecretSealed)
	found, err = s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", globex.EventsID)
	s.Require().NoError(err)
	s.Equal("globex-app", found.CustomerID)
	_, err = s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_other", acme.EventsID)
	s.ErrorIs(err, ErrNoConnectorOAuthClient, "an events id is the connector's")
	_, err = s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", rand.Text())
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
}

func (s *StoreSuite) TestAFailedReadByEventsIDIsNotARecord() {
	acme := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()

	_, err := s.store.ConnectorOAuthClients.GetByEventsID(ctx, "acme_chat", acme.EventsID)

	s.Require().Error(err)
	s.NotErrorIs(err, ErrNoConnectorOAuthClient, "a failed read is not a missing record")
}

// A record with an events id is found only by that id. The provider app's old URL finds the one
// record that has none.
func (s *StoreSuite) TestARecordWithAnEventsIDIsNotFoundByItsProviderApp() {
	s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())

	_, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)

	s.eventsClient("globex-app", "acme_chat", "A012ABCD0A0", "")
	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
	s.Require().NoError(err)
	s.Equal("globex-app", found.CustomerID)
	s.Empty(found.EventsID)
}

func (s *StoreSuite) TestRecordsWithEventsIDsMayNameTheSameProviderApp() {
	acme := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())
	globex := s.eventsClient("globex-app", "acme_chat", "A012ABCD0A0", rand.Text())

	for customer, record := range map[string]ConnectorOAuthClient{"acme-app": acme, "globex-app": globex} {
		found, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", record.EventsID)
		s.Require().NoError(err)
		s.Equal(customer, found.CustomerID)
		s.Equal("A012ABCD0A0", found.ProviderAppID)
	}
}

// An events id finds one record, so a second record cannot be put with it.
func (s *StoreSuite) TestTwoRecordsCannotShareAnEventsID() {
	acme := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())
	s.oauthConnector("acme_chat", everyPreregistration)

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "globex-app", ConnectorID: "acme_chat", Registration: core.ClientCustomer, ClientID: "globex-client",
		ProviderAppID: "A0GLOBEX", EventsID: acme.EventsID,
	})

	s.Require().Error(err)
	_, err = s.store.ConnectorOAuthClients.Get(s.ctx, "globex-app", "acme_chat")
	s.ErrorIs(err, ErrNoConnectorOAuthClient, "nothing was stored")
	found, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", acme.EventsID)
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
}

func (s *StoreSuite) TestAPutNeverChangesAStoredEventsID() {
	stored := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())

	for _, put := range []struct{ providerAppID, eventsID string }{
		{"A012ABCD0A0", rand.Text()}, {"A012ABCD0A0", ""}, {"A0MOVED", rand.Text()}, {"A0AGAIN", ""},
	} {
		again := s.eventsClient("acme-app", "acme_chat", put.providerAppID, put.eventsID)
		s.Equal(stored.EventsID, again.EventsID, "the put hands back the id the record has")
		found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
		s.Require().NoError(err)
		s.Equal(stored.EventsID, found.EventsID)
		s.Equal(put.providerAppID, found.ProviderAppID)
	}
}

// A secret rotated on a record without an events id leaves it at the URL set up at the
// provider, even when the put brings an events id.
func (s *StoreSuite) TestAPutOfTheSameProviderAppKeepsARecordWithoutAnEventsID() {
	s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", "")

	again := s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", rand.Text())

	s.Empty(again.EventsID, "the put hands back the id the record has")
	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
	s.Empty(found.EventsID)
}

func (s *StoreSuite) TestAPutOfAnotherProviderAppWithAnEventsIDMovesARecordWithoutOne() {
	s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", "")
	eventsID := rand.Text()

	moved := s.eventsClient("acme-app", "acme_chat", "A0MOVED", eventsID)

	s.Equal(eventsID, moved.EventsID)
	found, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", eventsID)
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
	s.Equal("A0MOVED", found.ProviderAppID)
	_, err = s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A0MOVED")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
}

// No record holds an events id without a provider app, so a later put of a provider app takes a
// new one.
func (s *StoreSuite) TestAPutThatClearsTheProviderAppClearsTheEventsID() {
	first := rand.Text()
	s.Require().Equal(first, s.customerClient("acme_chat", "A0FIRST", first).EventsID)

	cleared := s.customerClient("acme_chat", "", "")

	s.Empty(cleared.EventsID, "the put hands back the id the record has")
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
	s.Require().NoError(err)
	s.Empty(found.EventsID)
	_, err = s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", first)
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
	second := rand.Text()
	s.Equal(second, s.customerClient("acme_chat", "A0FIRST", second).EventsID)
}

// customerClient puts acme-app's own client for the connector with providerAppID and eventsID,
// either of which may be empty.
func (s *StoreSuite) customerClient(connectorID, providerAppID, eventsID string) ConnectorOAuthClient {
	return s.oauthClient("acme-app", connectorID, func(c *ConnectorOAuthClient) {
		c.ProviderAppID, c.EventsID = providerAppID, eventsID
	})
}

func (s *StoreSuite) TestAPutOfAnotherProviderAppWithoutAnEventsIDLeavesARecordWithoutOne() {
	s.eventsClient("acme-app", "acme_chat", "A012ABCD0A0", "")

	moved := s.eventsClient("acme-app", "acme_chat", "A0MOVED", "")

	s.Empty(moved.EventsID)
	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A0MOVED")
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
	s.Empty(found.EventsID)
}

func (s *StoreSuite) TestAManagedClientKeepsItsProviderAppAndSigningSecret() {
	put := s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")

	s.Require().NoError(err)
	s.Equal(core.ClientManaged, found.Registration)
	s.Equal("A012ABCD0A0", found.ProviderAppID)
	s.Equal([]byte("sealed signing secret of A012ABCD0A0"), found.SigningSecretSealed)
	s.Equal(1, found.SigningKEKVersion)
	s.Equal(put.ClientID, found.ClientID)
}

func (s *StoreSuite) TestAConnectorListingOnlyTheOperatorRefusesAManagedClient() {
	s.oauthConnector("acme_operator_only", "operator")

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_operator_only", Registration: core.ClientManaged,
		ClientID: "created", ProviderAppID: "A012ABCD0A0",
	})

	s.ErrorIs(err, ErrOAuthClientRegistrationNotListed)
	_, err = s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_operator_only")
	s.ErrorIs(err, ErrNoConnectorOAuthClient, "nothing was stored")
}

func (s *StoreSuite) TestAnUnknownConnectorTakesNoOAuthClient() {
	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_nowhere", Registration: core.ClientCustomer, ClientID: "id",
	})

	s.ErrorIs(err, ErrNoConnectorDefinition)
}

func (s *StoreSuite) TestASecondRecordForTheSameAppAndConnectorIsRefused() {
	managed := s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: core.ClientCustomer, ClientID: "the-apps-own",
	})

	s.ErrorIs(err, ErrOAuthClientRegistration)
	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
	s.Require().NoError(err)
	s.Equal(managed.ClientID, found.ClientID)
	s.Equal("A012ABCD0A0", found.ProviderAppID)
}

// Each writer is a router of its own with a pool of its own, so the inserts overlap in
// Postgres: one record is stored, and the other writer is told whose registration it is.
func (s *StoreSuite) TestTwoRegistrationsRacingForOneAppAndConnectorStoreOneRecord() {
	s.oauthConnector("acme_chat", everyPreregistration)
	registrations := []core.ClientRegistrationMethod{core.ClientManaged, core.ClientCustomer, core.ClientOperator}
	routers := make([]*Store, len(registrations))
	for i := range routers {
		routers[i] = s.router()
	}

	errs := make([]error, len(routers))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, router := range routers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = router.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
				CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: registrations[i],
				ClientID: "client-" + string(registrations[i]), ProviderAppID: "A0" + string(registrations[i]),
			})

		}()
	}
	close(start)
	wg.Wait()

	won := 0
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		s.True(errors.Is(err, ErrOAuthClientRegistration), "a losing writer is told the record is another registration's: %v", err)
	}
	s.Equal(1, won)
	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM connector_oauth_clients").Scan(&rows))
	s.Equal(1, rows)
}

func (s *StoreSuite) TestAProviderAppIsFoundOnlyForTheCustomerWhoseAppItIs() {
	s.managedClient("acme-app", "acme_chat", "A0ACME")
	s.managedClient("globex-app", "acme_chat", "A0GLOBEX")

	acme, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A0ACME")
	s.Require().NoError(err)
	globex, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A0GLOBEX")
	s.Require().NoError(err)

	s.Equal("acme-app", acme.CustomerID)
	s.Equal([]byte("sealed signing secret of A0ACME"), acme.SigningSecretSealed)
	s.Equal("globex-app", globex.CustomerID)
	s.Equal([]byte("sealed signing secret of A0GLOBEX"), globex.SigningSecretSealed)
	_, err = s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A0INITECH")
	s.ErrorIs(err, ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_other", "A0ACME")
	s.ErrorIs(err, ErrNoConnectorOAuthClient, "an app id is the connector's")
}

func (s *StoreSuite) TestAProviderAppBelongsToOneCustomer() {
	s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "globex-app", ConnectorID: "acme_chat", Registration: core.ClientManaged,
		ClientID: "globex-client", ProviderAppID: "A012ABCD0A0",
	})

	s.ErrorIs(err, ErrProviderAppTaken)
	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
	s.Require().NoError(err)
	s.Equal("acme-app", found.CustomerID)
}

// As TestTwoRegistrationsRacingForOneAppAndConnectorStoreOneRecord: a router and a pool per
// customer, all naming one app at once, and the unique index lets one of them have it.
func (s *StoreSuite) TestCustomersRacingForOneProviderAppStoreOneRecord() {
	s.oauthConnector("acme_chat", everyPreregistration)
	const customers = 8
	routers := make([]*Store, customers)
	for i := range routers {
		routers[i] = s.router()
	}

	errs := make([]error, customers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, router := range routers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = router.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
				CustomerID: fmt.Sprintf("app-%d", i), ConnectorID: "acme_chat", Registration: core.ClientManaged,
				ClientID: fmt.Sprintf("client-%d", i), ProviderAppID: "A012ABCD0A0",
			})

		}()
	}
	close(start)
	wg.Wait()

	won := 0
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		s.True(errors.Is(err, ErrProviderAppTaken), "a losing customer is told the app is taken: %v", err)
	}
	s.Equal(1, won)
}

func (s *StoreSuite) TestOneProviderAppIdAtTwoConnectorsIsTwoApps() {
	s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	s.managedClient("globex-app", "acme_other", "A012ABCD0A0")

	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_other", "A012ABCD0A0")
	s.Require().NoError(err)
	s.Equal("globex-app", found.CustomerID)
}

func (s *StoreSuite) TestRecordsWithoutAProviderAppDoNotCollide() {
	s.oauthClient("acme-app", "acme_chat", nil)
	s.oauthClient("globex-app", "acme_chat", nil)

	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM connector_oauth_clients WHERE provider_app_id = ''").Scan(&rows))
	s.Equal(2, rows)
}

// Acme was in Stream app 4242 when the router created its Slack app, then registered app 5555:
// the provider app's work still goes to 4242, where its threads were made.
func (s *StoreSuite) TestARecordKeepsTheStreamAppItWasCreatedIn() {
	s.oauthClient("acme-app", "acme_chat", func(c *ConnectorOAuthClient) {
		c.Registration, c.ProviderAppID, c.StreamAppPK = core.ClientManaged, "A012ABCD0A0", 4242
	})

	rotated := s.oauthClient("acme-app", "acme_chat", func(c *ConnectorOAuthClient) {
		c.Registration, c.ProviderAppID, c.StreamAppPK = core.ClientManaged, "A012ABCD0A0", 5555
	})

	s.Equal(int64(4242), rotated.StreamAppPK, "the put hands back the pin the record has")
	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
	s.Require().NoError(err)
	s.Equal(int64(4242), found.StreamAppPK)
}

func (s *StoreSuite) TestARecordMadeInTheDeploymentsAppHasNoPin() {
	s.oauthClient("acme-app", "acme_chat", nil)

	var pinned bool
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT stream_app_pk IS NOT NULL FROM connector_oauth_clients WHERE customer_id = 'acme-app'").Scan(&pinned))
	s.False(pinned, "NULL is the deployment's own app, as on every other pinned table")
}

func (s *StoreSuite) TestARewrapOfAnOAuthClientAppliesOnlyToTheSecretItRead() {
	put := s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	applied, err := s.store.ConnectorOAuthClients.RewrapSigningSecret(s.ctx, "acme-app", "acme_chat", put.SigningSecretSealed, []byte("signing under v2"), 2, nil)
	s.Require().NoError(err)
	s.True(applied)
	stale, err := s.store.ConnectorOAuthClients.RewrapSigningSecret(s.ctx, "acme-app", "acme_chat", put.SigningSecretSealed, []byte("from a stale read"), 3, nil)
	s.Require().NoError(err)
	s.False(stale, "the secret it read was replaced meanwhile")
	applied, err = s.store.ConnectorOAuthClients.RewrapSecret(s.ctx, "acme-app", "acme_chat", put.SecretSealed, []byte("client under v2"), 2, nil)
	s.Require().NoError(err)
	s.True(applied)

	found, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
	s.Require().NoError(err)
	s.Equal([]byte("signing under v2"), found.SigningSecretSealed)
	s.Equal(2, found.SigningKEKVersion)
	s.Equal([]byte("client under v2"), found.SecretSealed)
	s.Equal(2, found.KEKVersion)
}

// AI-863: a provider app with no OAuth client, such as the customer's Linq account, whose
// events are signed with a secret of its own and whose messages go out with a bearer token.
func (s *StoreSuite) TestAProviderAppWithASigningSecretAndNoClientIDIsStored() {
	stored := s.oauthClient("acme-app", "acme_line", func(c *ConnectorOAuthClient) {
		c.ClientID, c.AuthMethod, c.SecretSealed, c.KEKVersion = "", "", nil, 0
		c.ProviderAppID = "line-" + newID()
		c.SigningSecretSealed, c.SigningKEKVersion = []byte("sealed signing secret"), 1
	})

	found, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_line", stored.ProviderAppID)
	s.Require().NoError(err)
	s.Empty(found.ClientID)
	s.Equal([]byte("sealed signing secret"), found.SigningSecretSealed)
}

// Some providers give the signing secret only after the events URL is set at them, so a record
// may name only its provider app until then.
func (s *StoreSuite) TestARecordWithOnlyAProviderAppIsStored() {
	s.oauthConnector("acme_line", everyPreregistration)
	app := "line-" + newID()

	_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{
		CustomerID: "acme-app", ConnectorID: "acme_line", Registration: core.ClientCustomer, ProviderAppID: app,
	})

	s.Require().NoError(err)
	stored, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_line")
	s.Require().NoError(err)
	s.Equal(app, stored.ProviderAppID)
	s.Empty(stored.ClientID)
	s.Empty(stored.SigningSecretSealed)
}

// The CHECK refuses a row that has nothing to find or sign it by, for a writer that skips the
// store, such as a later migration's backfill.
func (s *StoreSuite) TestTheTableRefusesARowWithNoClientIDSigningSecretOrProviderApp() {
	_, err := s.store.GlobalDB().ExecContext(s.ctx, `INSERT INTO connector_oauth_clients
    (customer_id, connector_id, registration, client_id, provider_app_id) VALUES (?, 'acme_line', 'customer', '', '')`,
		"acme-"+newID())

	s.ErrorContains(err, "connector_oauth_clients_client_or_signing_secret")
}

// Some providers give the signing secret only after the events URL is set at them, so the
// table takes a row that names only its provider app.
func (s *StoreSuite) TestTheTableTakesARowWithOnlyAProviderApp() {
	_, err := s.store.GlobalDB().ExecContext(s.ctx, `INSERT INTO connector_oauth_clients
    (customer_id, connector_id, registration, client_id, provider_app_id) VALUES (?, 'acme_line', 'customer', '', ?)`,
		"acme-"+newID(), "line-"+newID())

	s.NoError(err)
}

func (s *StoreSuite) TestConnectorOAuthClientQueryBudgets() {
	s.oauthConnector("acme_chat", everyPreregistration)
	managed := s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")

	s.Equal(8, s.countQueries(func() { s.managedClient("acme-app", "acme_chat", "A012ABCD0A0") }), "Upsert")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.Get(s.ctx, "acme-app", "acme_chat")
		s.Require().NoError(err)
	}), "Get")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.GetByProviderApp(s.ctx, "acme_chat", "A012ABCD0A0")
		s.Require().NoError(err)
	}), "GetByProviderApp")
	withEventsID := s.eventsClient("globex-app", "acme_chat", "A012ABCD0A0", rand.Text())
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", withEventsID.EventsID)
		s.Require().NoError(err)
	}), "GetByEventsID")
	s.Zero(s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "acme_chat", "")
		s.Require().Error(err)
		s.NotErrorIs(err, ErrNoConnectorOAuthClient, "an empty events id is the caller's mistake, not a missing record")
	}), "GetByEventsID without an events id")
	s.Zero(s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.GetByEventsID(s.ctx, "", withEventsID.EventsID)
		s.Require().Error(err)
		s.NotErrorIs(err, ErrNoConnectorOAuthClient, "an empty connector id is the caller's mistake, not a missing record")
	}), "GetByEventsID without a connector id")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.RewrapSecret(s.ctx, "acme-app", "acme_chat", managed.SecretSealed, []byte("rewrapped"), 2, nil)
		s.Require().NoError(err)
	}), "RewrapSecret")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorOAuthClients.RewrapSigningSecret(s.ctx, "acme-app", "acme_chat", managed.SigningSecretSealed, []byte("rewrapped"), 2, nil)
		s.Require().NoError(err)
	}), "RewrapSigningSecret")
	s.Equal(1, s.countQueries(func() {
		s.Require().NoError(s.store.ConnectorOAuthClients.Delete(s.ctx, "acme-app", "acme_chat", core.ClientManaged))
	}), "Delete")
	reloaded := s.managedClient("acme-app", "acme_chat", "A012ABCD0A0")
	s.Equal(1, s.countQueries(func() {
		deleted, err := s.store.ConnectorOAuthClients.DeleteIfUnchanged(s.ctx, "acme-app", "acme_chat", core.ClientManaged, reloaded.ClientID, reloaded.UpdatedAt)
		s.Require().NoError(err)
		s.True(deleted)
	}), "DeleteIfUnchanged")
}
