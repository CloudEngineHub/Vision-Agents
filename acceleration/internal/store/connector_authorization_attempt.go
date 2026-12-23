package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// Attempt kinds, from the architecture doc («Add» item 5): consent and reconnect for T17,
// step_up and admin_consent for T27.
const (
	AttemptConsent      = "consent"
	AttemptReconnect    = "reconnect"
	AttemptStepUp       = "step_up"
	AttemptAdminConsent = "admin_consent"
)

// ErrNoAuthorizationAttempt says the attempt is absent, expired, already consumed, or for a
// connection that was deleted. One error for all four, so a callback learns nothing about
// which.
var ErrNoAuthorizationAttempt = errors.New("store: authorization attempt is absent, expired or already used")

// ConnectorAuthorizationAttempt is one interactive acquisition in flight. Its state is sealed
// by the caller; only the hash of the OAuth state is searchable.
type ConnectorAuthorizationAttempt struct {
	bun.BaseModel `bun:"table:connector_authorization_attempts,alias:caa"`

	// ID is chosen by the caller, so it can be sealed into the attempt before the row exists.
	ID           string `bun:"id,pk"`
	CustomerID   string `bun:"customer_id,notnull"`
	ConnectionID string `bun:"connection_id,notnull"`
	Kind         string `bun:"kind,notnull"`
	StateHash    string `bun:"state_hash,notnull"`
	// AttemptSealed is sealed under KEKVersion, or under the app's data key when
	// AttemptDataKeyVersion is set.
	AttemptSealed []byte `bun:"attempt_sealed,notnull"`
	KEKVersion    int    `bun:"kek_version,notnull"`
	// AttemptDataKeyVersion is the version of the app's data key that sealed AttemptSealed. Nil
	// means the router's key sealed it. KEKVersion still holds the router's current version,
	// because the table's CHECK requires one beside every sealed attempt.
	AttemptDataKeyVersion *int       `bun:"attempt_data_key_version"`
	ExpiresAt             time.Time  `bun:"expires_at,notnull"`
	ConsumedAt            *time.Time `bun:"consumed_at"`
	CreatedAt             time.Time  `bun:"created_at,notnull"`
}

// Validate refuses an attempt no callback could finish: one without its keys, of an unknown kind,
// or not sealed under a key version.
func (a *ConnectorAuthorizationAttempt) Validate() error {
	return validate("connector authorization attempt").
		required("id", a.ID).
		required("customer_id", a.CustomerID).
		required("connection_id", a.ConnectionID).
		oneOf("kind", a.Kind, AttemptConsent, AttemptReconnect, AttemptStepUp, AttemptAdminConsent).
		required("state_hash", a.StateHash).
		check(len(a.AttemptSealed) > 0, "attempt_sealed", "is empty: an attempt is sealed").
		check(a.KEKVersion >= 1, "kek_version", "is below 1").
		check(!a.ExpiresAt.IsZero(), "expires_at", "is required").
		done()
}

// ConnectorAuthorizationAttempts are the interactive acquisitions in flight.
type ConnectorAuthorizationAttempts struct {
	store *Store
}

// Insert stores a sealed attempt for a live connection of the
// customer's, after deleting the customer's expired ones that no callback used. Every read
// already ignores an expired attempt, so expiry is the earliest a row is dead and the cleanup
// needs no age of its own. A used one may hold a grant that must be revoked before it goes, so
// the prune deletes it (ExpiredConsumed).
func (r *ConnectorAuthorizationAttempts) Insert(ctx context.Context, attempt *ConnectorAuthorizationAttempt) error {
	if err := attempt.Validate(); err != nil {
		return stack.Wrap(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !attempt.ExpiresAt.After(now) {
		return errors.New("store: an attempt expires in the future")
	}
	if _, err := r.store.ConnectorConnections.Get(ctx, attempt.CustomerID, attempt.ConnectionID); err != nil {
		return err
	}

	if _, err := r.store.global.NewDelete().Model((*ConnectorAuthorizationAttempt)(nil)).
		Where("customer_id = ?", attempt.CustomerID).
		Where(attemptUnusedExpiredWhere).
		Exec(ctx); err != nil {
		return fmt.Errorf("store: clean expired authorization attempts: %w", err)
	}
	attempt.ConsumedAt = nil
	attempt.CreatedAt = now
	if _, err := r.store.global.NewInsert().Model(attempt).Exec(ctx); err != nil {
		return fmt.Errorf("store: create authorization attempt: %w", err)
	}
	return nil
}

// GetByState reads an open attempt by its OAuth state without
// consuming it, so the callback can check the browser that began it first. A callback
// carries no app credential, so the state, not a customer, is what finds the row.
func (r *ConnectorAuthorizationAttempts) GetByState(ctx context.Context, state string) (ConnectorAuthorizationAttempt, error) {
	if state == "" {
		return ConnectorAuthorizationAttempt{}, errors.New("store: an oauth state is required")
	}
	return r.open(ctx, "caa.state_hash = ?", AuthorizationStateHash(state))
}

// Get reads an open attempt by id, for the launch page and the
// browser handoff, which carry no app credential either.
func (r *ConnectorAuthorizationAttempts) Get(ctx context.Context, id string) (ConnectorAuthorizationAttempt, error) {
	if id == "" {
		return ConnectorAuthorizationAttempt{}, errors.New("store: an attempt id is required")
	}
	return r.open(ctx, "caa.id = ?", id)
}

// Consume claims an open attempt by its OAuth state, once. It
// is one statement: Postgres locks the row for the first UPDATE, and every other caller's
// UPDATE then re-reads it, finds consumed_at set and matches nothing. So of any number of
// callbacks racing with the same state exactly one gets the attempt.
func (r *ConnectorAuthorizationAttempts) Consume(ctx context.Context, state string) (ConnectorAuthorizationAttempt, error) {
	if state == "" {
		return ConnectorAuthorizationAttempt{}, errors.New("store: an oauth state is required")
	}
	var attempt ConnectorAuthorizationAttempt
	err := r.store.global.NewUpdate().Model(&attempt).
		Set("consumed_at = now()").
		Where("caa.state_hash = ?", AuthorizationStateHash(state)).
		ApplyQueryBuilder(attemptOpen).
		Returning("caa.*").
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorAuthorizationAttempt{}, ErrNoAuthorizationAttempt
	}
	if err != nil {
		return ConnectorAuthorizationAttempt{}, fmt.Errorf("store: consume authorization attempt: %w", err)
	}
	return attempt, nil
}

// HandOff replaces an open attempt's sealed blob with sealed, but only while the row still
// holds previous, the blob the caller read. Every seal has a fresh random nonce, under the
// router's key (auth.Sealer.SealWithAAD) and under the app's data key alike, so no two blobs
// are equal. When several handoffs race from the same read, exactly one wins.
// dataKeyVersion is the version of the app's data key that sealed it, or nil for the
// router's key.
func (r *ConnectorAuthorizationAttempts) HandOff(ctx context.Context, id string, previous, sealed []byte, kekVersion int,
	dataKeyVersion *int) error {
	return r.reseal(ctx, "handoff", "hand off", id, previous, sealed, kekVersion, dataKeyVersion, attemptOpen)
}

// GetConsumed reads a consumed attempt by id that has not expired, for a consent whose grant
// waits for its user to confirm it after the callback.
func (r *ConnectorAuthorizationAttempts) GetConsumed(ctx context.Context, id string) (ConnectorAuthorizationAttempt, error) {
	if id == "" {
		return ConnectorAuthorizationAttempt{}, ErrNoAuthorizationAttempt
	}
	var attempt ConnectorAuthorizationAttempt
	err := r.store.global.NewSelect().Model(&attempt).
		Where("caa.id = ?", id).
		ApplyQueryBuilder(attemptConsumed).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorAuthorizationAttempt{}, ErrNoAuthorizationAttempt
	}
	if err != nil {
		return ConnectorAuthorizationAttempt{}, fmt.Errorf("store: consumed authorization attempt: %w", err)
	}
	return attempt, nil
}

// Hold replaces a consumed attempt's sealed blob as HandOff replaces an open one's, so the
// callback can keep the grant there until the user confirms it.
func (r *ConnectorAuthorizationAttempts) Hold(ctx context.Context, id string, previous, sealed []byte, kekVersion int,
	dataKeyVersion *int) error {
	return r.reseal(ctx, "hold", "hold", id, previous, sealed, kekVersion, dataKeyVersion, attemptConsumed)
}

// ExpiredConsumed reads at most limit attempts, of every customer, that expired after a callback used them. Each may
// hold a grant for its user to confirm, which the caller revokes before it deletes the attempt.
func (r *ConnectorAuthorizationAttempts) ExpiredConsumed(ctx context.Context, limit int) ([]ConnectorAuthorizationAttempt, error) {
	var attempts []ConnectorAuthorizationAttempt
	if err := r.store.global.NewSelect().Model(&attempts).
		Where(attemptUsedExpiredWhere).
		Limit(limit).
		Scan(ctx); err != nil {
		return nil, fmt.Errorf("store: expired authorization attempts: %w", err)
	}
	return attempts, nil
}

// ConsumedOfConnector reads the used attempts, expired or not, of the customer's connections to connectorID, live or
// deleted, which a ConnectorDefinitions.Delete leaves with no definition to revoke a grant with. Each may hold one.
func (r *ConnectorAuthorizationAttempts) ConsumedOfConnector(ctx context.Context, customerID, connectorID string) ([]ConnectorAuthorizationAttempt, error) {
	connections := r.store.global.NewSelect().Model((*ConnectorConnection)(nil)).Column("cc.id").
		Where("cc.customer_id = ?", customerID).
		Where("cc.connector_id = ?", connectorID)
	var attempts []ConnectorAuthorizationAttempt
	if err := r.store.global.NewSelect().Model(&attempts).
		Where("caa.connection_id IN (?)", connections).
		Where(attemptUsedWhere).
		Scan(ctx); err != nil {
		return nil, fmt.Errorf("store: used authorization attempts of a connector: %w", err)
	}
	return attempts, nil
}

// Delete deletes the customer's attempt id, whatever its state, with the grant it may hold.
func (r *ConnectorAuthorizationAttempts) Delete(ctx context.Context, customerID, id string) error {
	result, err := r.store.global.NewDelete().Model((*ConnectorAuthorizationAttempt)(nil)).
		Where("caa.customer_id = ?", customerID).
		Where("caa.id = ?", id).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("store: delete authorization attempt: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete authorization attempt: %w", err)
	}
	if deleted == 0 {
		return ErrNoAuthorizationAttempt
	}
	return nil
}

// Prune deletes every expired attempt that no callback used. Insert deletes only the expired attempts of the customer
// it stores for, so an app that begins no new consent would keep its own for good. A used one may hold a grant, which
// the caller revokes before it deletes it (ExpiredConsumed).
func (r *ConnectorAuthorizationAttempts) Prune(ctx context.Context) (int64, error) {
	removed, err := r.store.deleteInBatches(ctx, r.store.global, "connector_authorization_attempts", attemptUnusedExpiredWhere)
	if err != nil {
		return removed, fmt.Errorf("store: prune authorization attempts: %w", err)
	}
	return removed, nil
}

// Take deletes a consumed attempt that still holds previous, the blob the caller read.
// When callers race with the same blob, exactly one gets nil and the others get ErrNoAuthorizationAttempt, so a held grant is stored once.
func (r *ConnectorAuthorizationAttempts) Take(ctx context.Context, id string, previous []byte) error {
	if id == "" || len(previous) == 0 {
		return errors.New("store: a take needs an attempt id and the blob it read")
	}
	result, err := r.store.global.NewDelete().Model((*ConnectorAuthorizationAttempt)(nil)).
		Where("caa.id = ?", id).
		Where("caa.attempt_sealed = ?", previous).
		ApplyQueryBuilder(attemptConsumed).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("store: take authorization attempt: %w", err)
	}
	taken, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: take authorization attempt: %w", err)
	}
	if taken == 0 {
		return ErrNoAuthorizationAttempt
	}
	return nil
}

// reseal replaces the blob of the attempt that matches where and still holds previous. name and verb are the step's,
// as its errors say them.
func (r *ConnectorAuthorizationAttempts) reseal(ctx context.Context, name, verb, id string, previous, sealed []byte, kekVersion int,
	dataKeyVersion *int, where func(bun.QueryBuilder) bun.QueryBuilder) error {
	if id == "" || len(previous) == 0 || len(sealed) == 0 || kekVersion < 1 {
		return fmt.Errorf("store: a %s needs an attempt id, the blob it read and a new one under a key version of 1 or more", name)
	}
	result, err := r.store.global.NewUpdate().Model((*ConnectorAuthorizationAttempt)(nil)).
		Set("attempt_sealed = ?", sealed).
		Set("kek_version = ?", kekVersion).
		Set("attempt_data_key_version = ?", dataKeyVersion).
		Where("caa.id = ?", id).
		Where("caa.attempt_sealed = ?", previous).
		ApplyQueryBuilder(where).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("store: %s authorization attempt: %w", verb, err)
	}
	replaced, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s authorization attempt: %w", verb, err)
	}
	if replaced == 0 {
		return ErrNoAuthorizationAttempt
	}
	return nil
}

// AuthorizationStateHash is how an OAuth state is stored and looked up: hashed, so the
// table never holds the bearer value a callback presents.
func AuthorizationStateHash(state string) string {
	hash := sha256.Sum256([]byte(state))
	return hex.EncodeToString(hash[:])
}

// attemptOpen keeps the attempts that are unconsumed, unexpired and for a live connection.
func attemptOpen(q bun.QueryBuilder) bun.QueryBuilder {
	return attemptLive(q.Where("caa.consumed_at IS NULL"))
}

// attemptUsedWhere is the condition of an attempt that a callback used.
const attemptUsedWhere = "caa.consumed_at IS NOT NULL"

// attemptConsumed keeps the attempts that are consumed, unexpired and for a live connection.
func attemptConsumed(q bun.QueryBuilder) bun.QueryBuilder {
	return attemptLive(q.Where(attemptUsedWhere))
}

// attemptUnusedExpiredWhere and attemptUsedExpiredWhere are the conditions of an attempt whose ten minutes are over,
// that no callback used or that one used, for a query that names no alias.
const (
	attemptUnusedExpiredWhere = "consumed_at IS NULL AND expires_at <= now()"
	attemptUsedExpiredWhere   = "consumed_at IS NOT NULL AND expires_at <= now()"
)

func attemptLive(q bun.QueryBuilder) bun.QueryBuilder {
	return q.
		Where("caa.expires_at > now()").
		Where("EXISTS (SELECT 1 FROM connector_connections AS cc WHERE cc.id = caa.connection_id AND cc.customer_id = caa.customer_id AND cc.deleted_at IS NULL)")
}

// open is the one attempt matching where that is unconsumed, unexpired and for a
// live connection.
func (r *ConnectorAuthorizationAttempts) open(ctx context.Context, where string, arg any) (ConnectorAuthorizationAttempt, error) {
	var attempt ConnectorAuthorizationAttempt
	err := r.store.global.NewSelect().Model(&attempt).
		Where(where, arg).
		ApplyQueryBuilder(attemptOpen).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorAuthorizationAttempt{}, ErrNoAuthorizationAttempt
	}
	if err != nil {
		return ConnectorAuthorizationAttempt{}, fmt.Errorf("store: authorization attempt: %w", err)
	}
	return attempt, nil
}
