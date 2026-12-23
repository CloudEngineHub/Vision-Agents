// Package pgsealed is the core.CredentialStore that keeps a connection's credential state in
// Postgres: the connection row in connector_connections, its StoredCredentials sealed with
// auth.Sealer, under a session-level advisory lock held across replicas
// (store.ConnectorConnections.WithLocked).
package pgsealed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// unreadableError is what LastError says when the stored credentials do not open: the key
// that sealed them is gone, or the blob is not this row's at this revision. Either way only a
// reconnect gives the connection credentials again (core.CredentialState.LastError says what
// to do).
const unreadableError = "the router cannot open the stored credential: reconnect the account, or replace a static credential with PUT /v1/agents/connections/{id}/credentials"

// errRevisionIsTheStores says fn moved CredentialState.Revision. The credential store
// advances it, by one, whenever the StoredCredentials change, so the revision a blob is
// sealed for is never chosen by fn.
var errRevisionIsTheStores = errors.New("pgsealed: the credential store advances the revision; fn must not change it")

// ErrKeyUnavailable means the credentials could not be opened because the key they are sealed under
// cannot be used: the keyring does not hold its version, the router has no data keys, or KMS did not
// unwrap the app's data key. The credentials are fine, so the caller keeps the connection as it is and
// fails only this use. The wrapped cause can name a setting or a KMS key, so log it and answer through
// core.KeyFault. A seal never fails with it, since a seal falls back to the router's key.
var ErrKeyUnavailable = core.ErrKeyUnavailable

// credentialsRecord is the record label of connector credentials in the appkeys counters.
const credentialsRecord = "connector_credentials"

// The router served router_app_key_seal_fallbacks_total at 0 from its start before the counters
// moved into appkeys, so dashboards and alerts on it keep a series to read.
func init() { appkeys.StartCounting(credentialsRecord) }

// record is ref's credentials as the appkeys counters and log lines name them.
func record(ref core.ConnectionRef) appkeys.Record {
	return appkeys.Record{Kind: credentialsRecord, CustomerID: ref.CustomerID,
		Attrs: []slog.Attr{slog.String("connection", ref.ConnectionID)}}
}

// CredentialStore implements core.CredentialStore over a store and a sealer.
type CredentialStore struct {
	store  *store.Store
	sealer *auth.Sealer
	// dataKeys opens credentials sealed under the app's data key, and seals new ones under it
	// when its sealing is on. It is nil when no KMS key wraps data keys.
	dataKeys *appkeys.Keys
}

var _ core.CredentialStore = (*CredentialStore)(nil)

// Option changes how New builds a credential store.
type Option func(*CredentialStore)

// WithDataKeys opens credentials sealed under the app's data key with keys, and seals new ones
// with them when keys.Seals(). A nil keys leaves the store as it would be without the option.
func WithDataKeys(keys *appkeys.Keys) Option {
	return func(b *CredentialStore) { b.dataKeys = keys }
}

// New is a credential store over db, sealing with sealer's current key version.
func New(db *store.Store, sealer *auth.Sealer, options ...Option) (*CredentialStore, error) {
	if db == nil || sealer == nil {
		return nil, errors.New("pgsealed: a store and a sealer are required")
	}
	b := &CredentialStore{store: db, sealer: sealer}
	for _, option := range options {
		option(b)
	}
	return b, nil
}

// Update loads the credential state under the connection's lock, opens its
// StoredCredentials and runs fn. What it writes depends on the row:
//
//   - The credential store owns CredentialState.Revision. A commit whose StoredCredentials
//     differ from the stored ones seals them for the next revision; one that keeps them keeps
//     the revision.
//   - StoredCredentials under an older key are sealed again under the current one by the first
//     use that returns no error, even one that changed nothing. When fn returned changed false,
//     the rewrap writes what was stored, not fn's edits.
//   - With sealing on, the first use that returns no error also moves StoredCredentials from
//     the router's key to the app's data key. If that move fails, the row stays as it was and
//     the use still succeeds.
//   - StoredCredentials that do not authenticate for this row and revision are handed to fn
//     empty, with the state at needs_reauthorization, committed before fn runs. No use can get
//     an access credential from them, and a reconnect can still replace them. Their blob stays
//     as it is until then.
//   - StoredCredentials under a key version the keyring does not hold are a configuration
//     fault, not the connection's. Update returns auth.ErrKeyVersionUnavailable without running
//     fn or writing anything, so restoring the key restores the connection.
//   - StoredCredentials under the app's data key fail with appkeys.ErrUnavailable when KMS does
//     not unwrap the key.
func (b *CredentialStore) Update(ctx context.Context, ref core.ConnectionRef,
	fn func(state *core.CredentialState, checkpoint func() error) (changed bool, err error)) error {
	return b.store.ConnectorConnections.WithLocked(ctx, ref.CustomerID, ref.ConnectionID,
		func(connection *store.ConnectorConnection, save func() error) (bool, error) {
			stored := &locked{connection: connection}
			var err error
			stored.credentials, stored.opened, err = b.open(ctx, ref, connection)
			if err != nil {
				return false, err
			}
			state := stored.state()
			if !stored.opened && connection.Status != store.ConnectionNeedsReauthorization {
				state.Status = store.ConnectionNeedsReauthorization
				state.LastError = unreadableError
				if err := b.commit(ctx, ref, stored, &state, save); err != nil {
					return false, err
				}
			}
			changed, err := fn(&state, func() error { return b.commit(ctx, ref, stored, &state, save) })
			if err != nil {
				return false, err
			}
			if changed {
				return false, b.commit(ctx, ref, stored, &state, save)
			}
			if b.stale(stored) {
				rewrap := stored.state()
				return false, b.commit(ctx, ref, stored, &rewrap, save)
			}
			if b.resealable(stored) {
				if err := b.reseal(ctx, ref, stored, save); err != nil {
					// The credentials opened and fn has used them, so the use succeeds and the
					// row stays under the router's key until a later use moves it.
					slog.WarnContext(ctx, "left connector credentials under the router's key, since they could not "+
						"be sealed again under the app's data key", "app_id", ref.CustomerID, "connection", ref.ConnectionID,
						"error", err)
				}
			}
			return false, nil
		})

}

// locked is the connection as last committed, and the StoredCredentials it holds when they
// opened.
type locked struct {
	connection  *store.ConnectorConnection
	credentials core.StoredCredentials
	opened      bool
}

// state is what fn sees of the connection.
func (l *locked) state() core.CredentialState {
	state := core.CredentialState{
		Revision:    l.connection.Revision,
		Status:      l.connection.Status,
		Credentials: cloneCredentials(l.credentials),
		LastError:   l.connection.LastError,
		AccountID:   l.connection.AccountID,
		Metadata:    maps.Clone(l.connection.Metadata),
		Scopes:      slices.Clone(l.connection.GrantedScopes),
		// The revision is read under the lock, since a consent moves it with the grant.
		DefinitionRevision: l.connection.DefinitionRevision,
		Inputs:             maps.Clone(l.connection.Inputs),
		Client:             core.OAuthClient{Registration: l.connection.Client.Registration, ID: l.connection.Client.ClientID},
	}
	if l.connection.ExpiresAt != nil {
		state.ExpiresAt = *l.connection.ExpiresAt
	}
	if l.connection.ConnectedAt != nil {
		state.ConnectedAt = *l.connection.ConnectedAt
	}
	return state
}

// stale reports StoredCredentials that opened under a key version other than the current one.
// Credentials under the app's data key are not stale, since sealing them again under the
// router's key would undo the data key.
func (b *CredentialStore) stale(stored *locked) bool {
	return stored.opened && len(stored.connection.CredentialsSealed) > 0 &&
		stored.connection.CredentialsDataKeyVersion == nil &&
		stored.connection.CredentialsKEKVersion != b.sealer.CurrentVersion()
}

// resealable reports StoredCredentials that opened under the router's key while sealing is on,
// so the use can move them under the app's data key.
func (b *CredentialStore) resealable(stored *locked) bool {
	return b.dataKeys != nil && b.dataKeys.Seals() && stored.opened &&
		len(stored.connection.CredentialsSealed) > 0 && stored.connection.CredentialsDataKeyVersion == nil
}

// reseal seals the StoredCredentials as stored again under the app's data key, at the same
// revision, and saves them. It fails when KMS cannot give the key, or when another writer saved
// the row first. Either way the row in the database stays as it is.
func (b *CredentialStore) reseal(ctx context.Context, ref core.ConnectionRef, stored *locked, save func() error) error {
	connection := stored.connection
	raw, err := json.Marshal(stored.credentials)
	if err != nil {
		return fmt.Errorf("pgsealed: encode credentials: %w", err)
	}
	sealed, err := b.dataKeys.ResealRecord(ctx, record(ref), raw, credentialsAAD(ref, connection.Revision))
	if err != nil {
		return err
	}
	connection.CredentialsSealed, connection.CredentialsKEKVersion, connection.CredentialsDataKeyVersion =
		sealed.Blob, 0, sealed.DataKeyVersion
	return save()
}

// commit writes state onto the connection and saves it at the revision last committed. New
// StoredCredentials are sealed for the next revision; stale ones are sealed again under the
// current key at the same revision, since the AAD binds the revision, not the key. A save that fails
// leaves the connection as it was.
func (b *CredentialStore) commit(ctx context.Context, ref core.ConnectionRef, stored *locked, state *core.CredentialState,
	save func() error) error {
	connection := stored.connection
	if state.Revision != connection.Revision {
		return errRevisionIsTheStores
	}
	previous := *connection
	revision := connection.Revision
	if !sameCredentials(state.Credentials, stored.credentials) {
		revision++
	}
	if revision != connection.Revision || b.stale(stored) {
		sealed, version, dataKeyVersion, err := b.seal(ctx, ref, revision, state.Credentials)
		if err != nil {
			return err
		}
		connection.Revision, connection.CredentialsSealed, connection.CredentialsKEKVersion = revision, sealed, version
		connection.CredentialsDataKeyVersion = dataKeyVersion
	}
	connection.Status = state.Status
	connection.LastError = state.LastError
	connection.AccountID = state.AccountID
	connection.Metadata = maps.Clone(state.Metadata)
	connection.GrantedScopes = slices.Clone(state.Scopes)
	connection.DefinitionRevision = state.DefinitionRevision
	connection.Inputs = maps.Clone(state.Inputs)
	connection.Client.Registration, connection.Client.ClientID = state.Client.Registration, state.Client.ID
	connection.ExpiresAt = nil
	if !state.ExpiresAt.IsZero() {
		expires := state.ExpiresAt.UTC().Truncate(time.Microsecond)
		connection.ExpiresAt = &expires
	}
	// The time is fn's: whatever writes a new grant, a consent or a credentials write, names
	// when it began, and a renewal keeps it, even one whose save is retried in an Update of its
	// own after its checkpoint (the resolver's saveAgain), which loads needs_reauthorization.
	connection.ConnectedAt = nil
	if !state.ConnectedAt.IsZero() {
		connected := state.ConnectedAt.UTC().Truncate(time.Microsecond)
		connection.ConnectedAt = &connected
	}
	if err := save(); err != nil {
		*connection = previous
		return err
	}
	if revision != previous.Revision {
		stored.credentials, stored.opened = cloneCredentials(state.Credentials), true
	}
	state.Revision = connection.Revision
	return nil
}

// seal is StoredCredentials as stored: empty at key version 0 when there are none, else their JSON
// sealed for this row and revision. With sealing on it uses the app's data key, and when KMS is
// unavailable it uses the router's key instead, so a write never fails because of KMS.
//
// The data key version is written in the same statement as the blob, so a row never names a key
// other than the one that sealed it. Turn sealing on only after every replica opens data key
// credentials (see auth.app_keys_seal).
func (b *CredentialStore) seal(ctx context.Context, ref core.ConnectionRef, revision int,
	c core.StoredCredentials) ([]byte, int, *int, error) {
	if isEmpty(c) {
		return []byte{}, 0, nil, nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("pgsealed: encode credentials: %w", err)
	}
	aad := credentialsAAD(ref, revision)
	sealed, err := b.dataKeys.SealRecord(ctx, record(ref), raw, aad, func() ([]byte, int, error) {
		blob, err := b.sealer.SealWithAAD(string(raw), aad)
		return blob, b.sealer.CurrentVersion(), err
	})
	if err != nil {
		return nil, 0, nil, fmt.Errorf("pgsealed: seal credentials: %w", err)
	}
	return sealed.Blob, sealed.KEKVersion, sealed.DataKeyVersion, nil
}

// open is the connection's StoredCredentials, and false when there is a blob that does not open for
// this row at this revision. A key version the keyring does not hold is an error instead, and so
// is a data key that KMS did not unwrap.
func (b *CredentialStore) open(ctx context.Context, ref core.ConnectionRef,
	connection *store.ConnectorConnection) (core.StoredCredentials, bool, error) {
	if len(connection.CredentialsSealed) == 0 {
		return core.StoredCredentials{}, true, nil
	}
	plain, err := b.openSealed(ctx, ref, connection)
	if errors.Is(err, errDoesNotOpen) {
		return core.StoredCredentials{}, false, nil
	}
	if errors.Is(err, auth.ErrKeyVersionUnavailable) || errors.Is(err, appkeys.ErrNoKeys) ||
		errors.Is(err, appkeys.ErrUnavailable) {
		return core.StoredCredentials{}, false, fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	}
	if err != nil {
		return core.StoredCredentials{}, false, fmt.Errorf("pgsealed: open credentials: %w", err)
	}
	var credentials core.StoredCredentials
	if err := json.Unmarshal(plain, &credentials); err != nil {
		return core.StoredCredentials{}, false, nil
	}
	return credentials, true, nil
}

// errDoesNotOpen marks a blob that is not this row's at this revision, under the key the row
// names. Any other error from openSealed is a fault of the keys, not of the connection.
var errDoesNotOpen = errors.New("pgsealed: the credentials do not open for this row")

// openSealed opens the connection's blob under the router's key at the row's key version, or
// under the app's data key when the row names a data key version.
func (b *CredentialStore) openSealed(ctx context.Context, ref core.ConnectionRef,
	connection *store.ConnectorConnection) ([]byte, error) {
	aad := credentialsAAD(ref, connection.Revision)
	dataKeyVersion := connection.CredentialsDataKeyVersion
	plain, err := b.dataKeys.OpenRecord(ctx, record(ref), dataKeyVersion, connection.CredentialsSealed, aad,
		func() ([]byte, error) {
			plain, err := b.sealer.OpenWithAADVersion(connection.CredentialsSealed, aad, connection.CredentialsKEKVersion)
			if err != nil && !errors.Is(err, auth.ErrKeyVersionUnavailable) {
				return nil, fmt.Errorf("%w: %w", errDoesNotOpen, err)
			}
			return []byte(plain), err
		})
	if errors.Is(err, appkeys.ErrDoesNotOpen) {
		return nil, fmt.Errorf("%w: %w", errDoesNotOpen, err)
	}
	return plain, err
}

// credentialsAAD binds sealed StoredCredentials to their tenant, connection and revision, so a
// blob copied to another row, or written back at a later revision, does not open. Each string
// is length-prefixed, so no customer and id split the same bytes two ways. The label is not
// the prototype's ("accelerate:connector-credentials:v1", connectors/secrets.go:113 at
// cf62af0d): what is sealed is a core.StoredCredentials, not the prototype's credentials, so
// neither opens as the other. The label keeps its old word "material" on purpose: blobs
// already sealed under it must still open. v1 changes with the layout.
func credentialsAAD(ref core.ConnectionRef, revision int) []byte {
	return fmt.Appendf(nil, "accelerate:connector-material:v1:%d:%s:%d:%s:%d",
		len(ref.CustomerID), ref.CustomerID, len(ref.ConnectionID), ref.ConnectionID, revision)
}

func isEmpty(c core.StoredCredentials) bool {
	return c.Scheme == "" && c.Version == 0 && len(c.Payload) == 0
}

func sameCredentials(a, b core.StoredCredentials) bool {
	return a.Scheme == b.Scheme && a.Version == b.Version && bytes.Equal(a.Payload, b.Payload)
}

// cloneCredentials copies Payload, so fn changing it in place is a change commit sees.
func cloneCredentials(c core.StoredCredentials) core.StoredCredentials {
	c.Payload = bytes.Clone(c.Payload)
	return c
}
