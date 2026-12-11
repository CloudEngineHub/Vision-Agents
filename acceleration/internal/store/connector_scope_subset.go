package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ErrNoConnectorScopeSubset means the customer has no subset, so its consents ask for every
// scope the connector lists.
var ErrNoConnectorScopeSubset = errors.New("store: no scope subset for this connector")

// errNoScopeSubsetKey is returned when a call names no customer or no connector.
var errNoScopeSubsetKey = errors.New("store: a customer and a connector id are required")

// ConnectorScopeSubset holds the scopes one customer asks its users for at one connector, when
// it asks for fewer than the manifest lists. A consent asks for these instead of the full list.
type ConnectorScopeSubset struct {
	bun.BaseModel `bun:"table:connector_scope_subsets,alias:css"`

	CustomerID  string    `bun:"customer_id,pk"`
	ConnectorID string    `bun:"connector_id,pk"`
	Scopes      []string  `bun:"scopes,type:jsonb,notnull"`
	CreatedAt   time.Time `bun:"created_at,notnull"`
	UpdatedAt   time.Time `bun:"updated_at,notnull"`
}

// Validate refuses the empty list the table refuses (connector_scope_subsets_scopes_check). It
// also refuses a blank or repeated scope, since a consent cannot ask for one.
func (s *ConnectorScopeSubset) Validate() error {
	const field = "scopes"
	v := validate("connector scope subset").
		required("customer_id", s.CustomerID).
		required("connector_id", s.ConnectorID).
		check(len(s.Scopes) > 0, field, "is empty")
	for i, scope := range s.Scopes {
		v.check(strings.TrimSpace(scope) != "", field, "has a blank scope").
			check(slices.Index(s.Scopes, scope) == i, field, fmt.Sprintf("lists %q twice", scope))
	}
	return v.done()
}

// ConnectorScopeSubsets reads and writes the scope subsets that customers chose for their
// connectors.
type ConnectorScopeSubsets struct {
	store *Store
}

// Upsert stores the customer's subset for the connector, replacing the one it had.
func (r *ConnectorScopeSubsets) Upsert(ctx context.Context, subset *ConnectorScopeSubset) error {
	if err := subset.Validate(); err != nil {
		return stack.Wrap(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := *subset
	row.CreatedAt, row.UpdatedAt = now, now
	err := r.store.global.NewInsert().Model(&row).
		On("CONFLICT (customer_id, connector_id) DO UPDATE").
		Set("scopes = EXCLUDED.scopes").
		Set("updated_at = EXCLUDED.updated_at").
		Returning("css.created_at").
		Scan(ctx, &row.CreatedAt)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: put connector scope subset: %w", err))
	}
	subset.CreatedAt, subset.UpdatedAt = row.CreatedAt, now
	return nil
}

// Get returns the customer's subset for the connector.
func (r *ConnectorScopeSubsets) Get(ctx context.Context, customerID, connectorID string) (ConnectorScopeSubset, error) {
	if customerID == "" || connectorID == "" {
		return ConnectorScopeSubset{}, stack.Wrap(errNoScopeSubsetKey)
	}
	var subset ConnectorScopeSubset
	err := r.store.global.NewSelect().Model(&subset).
		Where("css.customer_id = ? AND css.connector_id = ?", customerID, connectorID).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorScopeSubset{}, stack.Wrap(fmt.Errorf("%w: %s", ErrNoConnectorScopeSubset, connectorID))
	}
	if err != nil {
		return ConnectorScopeSubset{}, stack.Wrap(fmt.Errorf("store: connector scope subset: %w", err))
	}
	return subset, nil
}

// Asked returns the scopes the customer asks for at the connector, nil when it asks for every
// scope. A connector whose scopes are not narrowable takes no subset, so nothing is read for it.
func (r *ConnectorScopeSubsets) Asked(ctx context.Context, customerID, connectorID string, scopes core.ScopePolicy) ([]string, error) {
	if !scopes.Narrowable {
		return nil, nil
	}
	subset, err := r.Get(ctx, customerID, connectorID)
	if errors.Is(err, ErrNoConnectorScopeSubset) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return subset.Scopes, nil
}

// Delete removes the customer's subset for the connector, so its consents ask for the full
// list again. A subset already gone is not an error.
func (r *ConnectorScopeSubsets) Delete(ctx context.Context, customerID, connectorID string) error {
	if customerID == "" || connectorID == "" {
		return stack.Wrap(errNoScopeSubsetKey)
	}
	_, err := r.store.global.NewDelete().Model((*ConnectorScopeSubset)(nil)).
		Where("customer_id = ? AND connector_id = ?", customerID, connectorID).
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: delete connector scope subset: %w", err))
	}
	return nil
}
