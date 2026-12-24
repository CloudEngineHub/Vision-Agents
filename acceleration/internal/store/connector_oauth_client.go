package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// oauthClientRegistrations are the registration methods a client record can have: the three
// kinds of client registered in advance (core.ClientRegistrationMethod). dcr and cimd clients
// are registered during a consent and live in its connection, never here.
var oauthClientRegistrations = []core.ClientRegistrationMethod{core.ClientCustomer, core.ClientManaged, core.ClientOperator}

// maxProviderAppIDLength caps provider_app_id at the published API's 2048-character limit so
// values stay bounded in URLs, indexes, and errors.
const maxProviderAppIDLength = 2048

// providerAppIDPattern is what a provider app id may be: RFC 3986 section 2.3's unreserved
// characters, so it is one path segment of an events URL (T38) as it is, unescaped. Slack's
// look like A012ABCD0A0 (https://docs.slack.dev/reference/methods/apps.manifest.create).
var providerAppIDPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// eventsIDPattern is the shape of an events id. It is what crypto/rand.Text returns: 26 base32
// characters, 130 random bits, all of them unreserved in a URL path.
var eventsIDPattern = regexp.MustCompile(`^[A-Z2-7]{26}$`)

// IsEventsID reports whether id has the shape of an events id. The events route checks it first,
// so a segment of another shape costs no lookup by events id.
func IsEventsID(id string) bool { return eventsIDPattern.MatchString(id) }

// ErrNoConnectorOAuthClient says the customer has no client record of that registration for
// the connector.
var ErrNoConnectorOAuthClient = errors.New("store: no OAuth client for this connector")

// ErrOAuthClientRegistration says a write would replace a client record of another
// registration: an app's own client cannot overwrite the one the operator registered for it,
// nor the other way round.
var ErrOAuthClientRegistration = errors.New("store: the connector's OAuth client is of another registration")

// ErrOAuthClientRegistrationNotListed says the connector's latest manifest does not list the
// record's registration in client.registration, so no consent would ever use it.
var ErrOAuthClientRegistrationNotListed = errors.New("store: the connector's client.registration does not list this registration")

// ErrSigningSecretKept says a customer's put with no client id and no signing secret would have
// erased the signing secret the record holds. Nothing was written.
var ErrSigningSecretKept = errors.New("store: the put would erase the stored signing secret")

// ErrProviderAppTaken says a put left a record without an events id while another customer's
// record without one names the same provider app. A put that saves an events id never gets this
// error. Only the operator provider app put reaches it, since it saves no events id.
var ErrProviderAppTaken = errors.New("store: another customer's OAuth client is this provider app")

// Get is the OAuth client one customer uses at one connector, registered in
// advance, and the provider app it belongs to. Its secrets are sealed by the caller before they
// reach the store.
//
// Registration says whose app it is and who registered it: operator is Stream's app,
// registered by this deployment's operator; customer is the customer's app, registered by the
// customer and put through the API; managed is the customer's app, registered by the router
// (T54). So no column repeats either.
type ConnectorOAuthClient struct {
	bun.BaseModel `bun:"table:connector_oauth_clients,alias:coc"`

	CustomerID   string                        `bun:"customer_id,pk"`
	ConnectorID  string                        `bun:"connector_id,pk"`
	Registration core.ClientRegistrationMethod `bun:"registration,notnull"`
	ClientID     string                        `bun:"client_id,notnull"`
	// AuthMethod is empty when the scheme chooses it.
	AuthMethod core.ClientAuthMethod `bun:"auth_method,notnull"`
	// SecretSealed is the client secret, sealed under KEKVersion, or under the app's data key
	// when SecretDataKeyVersion is set. It is empty, and KEKVersion is 0, when the client has no
	// secret.
	SecretSealed []byte `bun:"secret_sealed,notnull"`
	KEKVersion   int    `bun:"kek_version,notnull"`
	// SecretDataKeyVersion is the version of the app's data key that sealed SecretSealed. Nil
	// means the router's key sealed it. KEKVersion still holds the router's current version,
	// because the table's CHECK requires one for every sealed secret.
	SecretDataKeyVersion *int `bun:"secret_data_key_version"`
	// ProviderAppID is the provider's id for the app, such as a Slack app id: unique among the
	// connector's records that have no EventsID. Empty when the router needs none; a managed
	// record always has one.
	ProviderAppID string `bun:"provider_app_id,notnull"`
	// EventsID names the record in its own events URL, so records with one may share a
	// ProviderAppID. It is empty, and stored as NULL, on a record that is found by its
	// ProviderAppID. Once set it never changes, so the URL a customer pasted at the provider keeps
	// working.
	EventsID string `bun:"events_id,nullzero"`
	// StreamAppPK is the Stream app the record was created in, and the one the provider app's
	// work is finished in. Zero, stored as NULL, is the deployment's own app. Set when the
	// record is created; a put that replaces it keeps the pin it has.
	StreamAppPK int64 `bun:"stream_app_pk,nullzero"`
	// SigningSecretSealed is the secret the provider signs the app's inbound requests with,
	// sealed under SigningKEKVersion, or under the app's data key when
	// SigningSecretDataKeyVersion is set. It is empty, and the version is 0, when the app
	// posts no signed requests.
	SigningSecretSealed []byte `bun:"signing_secret_sealed,notnull"`
	SigningKEKVersion   int    `bun:"signing_kek_version,notnull"`
	// SigningSecretDataKeyVersion is SecretDataKeyVersion for the signing secret.
	SigningSecretDataKeyVersion *int      `bun:"signing_secret_data_key_version"`
	CreatedAt                   time.Time `bun:"created_at,notnull"`
	UpdatedAt                   time.Time `bun:"updated_at,notnull"`
}

// errNoOAuthClientKey is returned when a call omits the customer or connector ID.
var errNoOAuthClientKey = errors.New("store: a customer and a connector id are required")

// oauthClientLockNamespace separates OAuth client locks from the other SHA-256 advisory lock
// families (839, 872, 3659).
const oauthClientLockNamespace int32 = 846

// ConnectorOAuthClients are the OAuth clients customers registered in advance, one per
// customer and connector.
type ConnectorOAuthClients struct {
	store *Store
}

// WithOAuthClientLock runs fn under an exclusive client advisory lock so deletes wait for active
// consents and block new ones until the client row is gone. It uses clientLocks because fn may
// take credential locks on locks; never take this lock again inside fn.
func (r *ConnectorOAuthClients) WithOAuthClientLock(ctx context.Context, customerID, connectorID string, fn func() error) error {
	return r.withOAuthClientLock(ctx, customerID, connectorID, false, fn)
}

// WithOAuthClientSharedLock runs fn under a shared client advisory lock so concurrent consents
// for the same connector run together while client deletes wait for them. It uses clientLocks
// because fn may take credential locks on locks; never take an exclusive client lock inside fn.
func (r *ConnectorOAuthClients) WithOAuthClientSharedLock(ctx context.Context, customerID, connectorID string, fn func() error) error {
	return r.withOAuthClientLock(ctx, customerID, connectorID, true, fn)
}

func (r *ConnectorOAuthClients) withOAuthClientLock(ctx context.Context, customerID, connectorID string, shared bool, fn func() error) error {
	if customerID == "" || connectorID == "" {
		return stack.Wrap(errNoOAuthClientKey)
	}
	_, unlock, err := r.store.acquireAdvisoryLock(ctx, r.store.clientLocks, &r.store.clientLockSlots,
		customerID, credentialLockKey(oauthClientLockNamespace, customerID, connectorID), "oauth client lock", shared)
	if err != nil {
		return stack.Wrap(err)
	}
	defer unlock()
	return fn()
}

// Upsert stores the customer's client for the connector and returns whether it created the record.
// It returns ErrOAuthClientRegistration when a client of another registration exists,
// ErrSigningSecretKept when a put with no client id and no signing secret would erase a stored
// signing secret, ErrOAuthClientRegistrationNotListed when the connector's latest manifest does not
// list the registration, and ErrProviderAppTaken when the put leaves the record without an events
// id and another customer's record without one names the same provider app. A new record takes its
// pin from client.StreamAppPK. On return client.StreamAppPK and client.EventsID are the values the
// record has.
func (r *ConnectorOAuthClients) Upsert(ctx context.Context, client *ConnectorOAuthClient) (created bool, err error) {
	return r.upsertAt(ctx, client, time.Now().UTC().Truncate(time.Microsecond))
}

func (r *ConnectorOAuthClients) upsertAt(ctx context.Context, client *ConnectorOAuthClient, now time.Time) (created bool, err error) {
	client.SecretSealed = orEmpty(client.SecretSealed)
	client.SigningSecretSealed = orEmpty(client.SigningSecretSealed)
	if err := client.Validate(); err != nil {
		return false, stack.Wrap(err)
	}
	// Truncated to what Postgres keeps, so the created_at an insert returns equals it.
	now = now.UTC().Truncate(time.Microsecond)
	var createdAt, updatedAt time.Time
	var pin sql.NullInt64
	var eventsID sql.NullString
	var inserted bool
	err = r.store.global.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// A custom definition is held until the client is stored, so a delete of the connector
		// waits and then deletes it too, or went first and leaves no definition to find
		// (ConnectorDefinitions.Delete): no client secret outlives its connector.
		if _, err := lockCustomDefinitions(ctx, tx, client.CustomerID, []string{client.ConnectorID}); err != nil {
			return err
		}
		definition, err := latestDefinition(ctx, tx, visibleTo(client.CustomerID), client.ConnectorID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrNoConnectorDefinition, client.ConnectorID)
		}
		if err != nil {
			return fmt.Errorf("store: latest connector definition: %w", err)
		}
		if !slices.Contains(definition.Manifest.Client.Registration, client.Registration) {
			return fmt.Errorf("%w: %s lists %v, not %s", ErrOAuthClientRegistrationNotListed,
				client.ConnectorID, definition.Manifest.Client.Registration, client.Registration)
		}
		row := *client
		row.CreatedAt, row.UpdatedAt = now, now
		err = tx.NewInsert().Model(&row).
			On("CONFLICT (customer_id, connector_id) DO UPDATE").
			Set("client_id = EXCLUDED.client_id").
			Set("auth_method = EXCLUDED.auth_method").
			Set("secret_sealed = EXCLUDED.secret_sealed").
			Set("kek_version = EXCLUDED.kek_version").
			Set("secret_data_key_version = EXCLUDED.secret_data_key_version").
			Set("provider_app_id = EXCLUDED.provider_app_id").
			// A record without an events id takes one only when its provider app changes. Taking one
			// at any other put would move the record off the URL set up at the provider. A record with
			// no provider app has no events URL, so it keeps no events id.
			Set("events_id = CASE WHEN EXCLUDED.provider_app_id = '' THEN NULL "+
				"ELSE COALESCE(coc.events_id, CASE WHEN coc.provider_app_id <> EXCLUDED.provider_app_id THEN EXCLUDED.events_id END) END").
			Set("signing_secret_sealed = EXCLUDED.signing_secret_sealed").
			Set("signing_kek_version = EXCLUDED.signing_kek_version").
			Set("signing_secret_data_key_version = EXCLUDED.signing_secret_data_key_version").
			// Keep updated_at strictly increasing so DeleteIfUnchanged cannot match a replaced row
			// during same-microsecond updates or backward clock skew.
			Set("updated_at = GREATEST(EXCLUDED.updated_at, coc.updated_at + interval '1 microsecond')").
			Where("coc.registration = EXCLUDED.registration").
			// A provider app with no client and no signing secret may only replace a record that has no
			// signing secret, so a put that left the secret out cannot erase it.
			Where("NOT (EXCLUDED.registration = ? AND EXCLUDED.client_id = '' AND "+
				"EXCLUDED.signing_secret_sealed = ''::bytea AND coc.signing_secret_sealed <> ''::bytea)", core.ClientCustomer).
			// xmax is 0 only on an inserted row, so it separates insert from update even under clock skew.
			Returning("coc.created_at, coc.updated_at, coc.stream_app_pk, coc.events_id, coc.xmax = 0").
			Scan(ctx, &createdAt, &updatedAt, &pin, &eventsID, &inserted)
		// The conflict's WHERE kept the row, so nothing was written or returned.
		if errors.Is(err, sql.ErrNoRows) {
			// The statement was refused for one of two reasons. If the record has the same registration,
			// the signing secret guard refused it. Otherwise the registration differs.
			var kept core.ClientRegistrationMethod
			if err := tx.NewSelect().Model((*ConnectorOAuthClient)(nil)).Column("registration").
				Where("customer_id = ?", client.CustomerID).Where("connector_id = ?", client.ConnectorID).
				Scan(ctx, &kept); err != nil {
				return fmt.Errorf("store: connector oauth client registration: %w", err)
			}
			if kept == client.Registration {
				return fmt.Errorf("%w: %s", ErrSigningSecretKept, client.ConnectorID)
			}
			return fmt.Errorf("%w: %s", ErrOAuthClientRegistration, client.ConnectorID)
		}
		// ON CONFLICT arbitrates the primary key alone, so another customer's row with the app
		// fails the unique index.
		if constraint(err) == "connector_oauth_clients_provider_app" {
			return fmt.Errorf("%w: %s %s", ErrProviderAppTaken, client.ConnectorID, client.ProviderAppID)
		}
		if err != nil {
			return fmt.Errorf("store: put connector oauth client: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, stack.Wrap(err)
	}
	client.CreatedAt, client.UpdatedAt, client.StreamAppPK, client.EventsID = createdAt, updatedAt, pin.Int64, eventsID.String
	return inserted, nil
}

// Get returns the customer's client for the connector, of whichever
// registration it is.
func (r *ConnectorOAuthClients) Get(ctx context.Context, customerID, connectorID string) (ConnectorOAuthClient, error) {
	if customerID == "" || connectorID == "" {
		return ConnectorOAuthClient{}, stack.Wrap(errNoOAuthClientKey)
	}
	var client ConnectorOAuthClient
	err := r.store.global.NewSelect().Model(&client).
		Where("customer_id = ?", customerID).
		Where("connector_id = ?", connectorID).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("%w: %s", ErrNoConnectorOAuthClient, connectorID))
	}
	if err != nil {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("store: connector oauth client: %w", err))
	}
	return client, nil
}

// GetByProviderApp returns the record of the connector's provider app. An inbound request names
// the app and carries no app credential, so the app id finds the row. It reads only records
// without an events id: a record with one is found by that id and may share its provider app id.
func (r *ConnectorOAuthClients) GetByProviderApp(ctx context.Context, connectorID, providerAppID string) (ConnectorOAuthClient, error) {
	if connectorID == "" || providerAppID == "" {
		return ConnectorOAuthClient{}, stack.Wrap(errors.New("store: a connector id and a provider app id are required"))
	}
	var client ConnectorOAuthClient
	err := r.store.global.NewSelect().Model(&client).
		Where("connector_id = ?", connectorID).
		Where("provider_app_id = ?", providerAppID).
		Where("events_id IS NULL").
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("%w: %s provider app %s", ErrNoConnectorOAuthClient, connectorID, providerAppID))
	}
	if err != nil {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("store: connector oauth client by provider app: %w", err))
	}
	return client, nil
}

// GetByEventsID returns the connector's record with that events id. Like GetByProviderApp it
// serves an inbound request, which names the record in its URL and carries no app credential.
func (r *ConnectorOAuthClients) GetByEventsID(ctx context.Context, connectorID, eventsID string) (ConnectorOAuthClient, error) {
	if connectorID == "" || eventsID == "" {
		return ConnectorOAuthClient{}, stack.Wrap(errors.New("store: a connector id and an events id are required"))
	}
	var client ConnectorOAuthClient
	err := r.store.global.NewSelect().Model(&client).
		Where("connector_id = ?", connectorID).
		Where("events_id = ?", eventsID).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("%w: %s events id", ErrNoConnectorOAuthClient, connectorID))
	}
	if err != nil {
		return ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("store: connector oauth client by events id: %w", err))
	}
	return client, nil
}

// RewrapSecret seals the record's client secret again under a newer router key, or under the
// given version of the app's data key when dataKeyVersion is not nil. It changes nothing and
// returns false when the secret was replaced meanwhile.
func (r *ConnectorOAuthClients) RewrapSecret(ctx context.Context, customerID, connectorID string, was, sealed []byte, version int,
	dataKeyVersion *int) (bool, error) {
	return r.rewrap(ctx, "secret_sealed", "kek_version", "secret_data_key_version", customerID, connectorID, was, sealed, version,
		dataKeyVersion)
}

// RewrapSigningSecret is RewrapSecret for the provider app's signing secret.
func (r *ConnectorOAuthClients) RewrapSigningSecret(ctx context.Context, customerID, connectorID string, was, sealed []byte, version int,
	dataKeyVersion *int) (bool, error) {
	return r.rewrap(ctx, "signing_secret_sealed", "signing_kek_version", "signing_secret_data_key_version", customerID, connectorID,
		was, sealed, version, dataKeyVersion)
}

func (r *ConnectorOAuthClients) rewrap(ctx context.Context, column, versionColumn, dataKeyColumn, customerID, connectorID string,
	was, sealed []byte, version int, dataKeyVersion *int) (bool, error) {
	if len(was) == 0 || len(sealed) == 0 || version < 1 {
		return false, stack.Wrap(errors.New("store: a rewrap replaces one sealed secret with another, under a key version of 1 or more"))
	}
	result, err := r.store.global.NewUpdate().Model((*ConnectorOAuthClient)(nil)).
		Set("? = ?", bun.Ident(column), sealed).
		Set("? = ?", bun.Ident(versionColumn), version).
		Set("? = ?", bun.Ident(dataKeyColumn), dataKeyVersion).
		Where("customer_id = ?", customerID).
		Where("connector_id = ?", connectorID).
		Where("? = ?", bun.Ident(column), was).
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: rewrap connector oauth client: %w", err))
	}
	written, err := result.RowsAffected()
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: rewrap connector oauth client: %w", err))
	}
	return written > 0, nil
}

// Delete removes the customer's client of that registration for the
// connector. A client of another registration is not the caller's to remove, so it is
// ErrNoConnectorOAuthClient as a missing one is.
func (r *ConnectorOAuthClients) Delete(ctx context.Context, customerID, connectorID string, registration core.ClientRegistrationMethod) error {
	deleted, err := r.delete(ctx, customerID, connectorID, registration, nil)
	if err != nil {
		return err
	}
	if !deleted {
		return stack.Wrap(fmt.Errorf("%w: %s", ErrNoConnectorOAuthClient, connectorID))
	}
	return nil
}

// DeleteIfUnchanged removes the customer's client of that registration for the connector only when
// its client_id and updated_at still match what the caller read. It returns false without modifying
// a replacement client or a row that was already deleted.
func (r *ConnectorOAuthClients) DeleteIfUnchanged(ctx context.Context, customerID, connectorID string,
	registration core.ClientRegistrationMethod, clientID string, updatedAt time.Time) (bool, error) {
	return r.delete(ctx, customerID, connectorID, registration, func(query *bun.DeleteQuery) *bun.DeleteQuery {
		return query.Where("client_id = ?", clientID).Where("updated_at = ?", updatedAt)
	})
}

func (r *ConnectorOAuthClients) delete(ctx context.Context, customerID, connectorID string,
	registration core.ClientRegistrationMethod, filter func(*bun.DeleteQuery) *bun.DeleteQuery) (bool, error) {
	if customerID == "" || connectorID == "" {
		return false, stack.Wrap(errNoOAuthClientKey)
	}
	query := r.store.global.NewDelete().Model((*ConnectorOAuthClient)(nil)).
		Where("customer_id = ?", customerID).
		Where("connector_id = ?", connectorID).
		Where("registration = ?", registration)
	if filter != nil {
		query = filter(query)
	}
	result, err := query.Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: delete connector oauth client: %w", err))
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: delete connector oauth client: %w", err))
	}
	return deleted > 0, nil
}

// Validate refuses a client the table refuses: a secret that does not match its key version, or a
// signing secret without a provider app. It also checks what the migration leaves to the store: a
// client has a client id or a provider app; the registration is a known one; a managed client has a
// provider app; an events id has a provider app; the provider app id and the events id are each one
// path segment of an events URL.
func (c *ConnectorOAuthClient) Validate() error {
	const providerAppIDField, eventsIDField = "provider_app_id", "events_id"
	v := validate("connector oauth client").
		required("customer_id", c.CustomerID).
		required("connector_id", c.ConnectorID).
		check(slices.Contains(oauthClientRegistrations, c.Registration), "registration",
			fmt.Sprintf("is not one of %v", oauthClientRegistrations)).
		check(c.ClientID != "" || c.ProviderAppID != "", "client_id",
			"is required unless the record is a provider app").
		check((len(c.SecretSealed) == 0) == (c.KEKVersion == 0) && c.KEKVersion >= 0, "kek_version",
			"is 1 or more for a sealed secret and 0 without one").
		// The router created a managed app, so it has the id the provider gave it.
		check(c.Registration != core.ClientManaged || c.ProviderAppID != "", providerAppIDField,
			"is required for a managed client").
		// We cap length before matching the pattern so oversized input skips regex scanning.
		maxLength(providerAppIDField, c.ProviderAppID, maxProviderAppIDLength)
	if v.err == nil {
		// RFC 3986 section 3.3: a dot segment would be removed from the events URL it is in.
		v.check(c.ProviderAppID == "" || providerAppIDPattern.MatchString(c.ProviderAppID) && c.ProviderAppID != "." && c.ProviderAppID != "..",
			providerAppIDField, "is not unreserved characters (RFC 3986 section 2.3) or is a dot segment")
	}
	return v.
		check(c.EventsID == "" || eventsIDPattern.MatchString(c.EventsID), eventsIDField,
			"is not 26 characters of A-Z and 2-7").
		check(c.EventsID == "" || c.ProviderAppID != "", eventsIDField,
			"is only for a record with a provider app, whose events URL it is in").
		check((len(c.SigningSecretSealed) == 0) == (c.SigningKEKVersion == 0) && c.SigningKEKVersion >= 0, "signing_kek_version",
			"is 1 or more for a sealed signing secret and 0 without one").
		check(len(c.SigningSecretSealed) == 0 || c.ProviderAppID != "", providerAppIDField,
			"is required with a signing secret, which is found by its provider app").
		done()
}
