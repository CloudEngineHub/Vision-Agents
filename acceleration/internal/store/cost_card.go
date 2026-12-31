package store

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// CostCardEntry is one private operator vendor-cost schedule entry in the global database.
// Rows are append-only: the entry in force at time `at` is the newest row for the same
// (cost_card, modality, provider, model, region, attributes) with effective_at <= at.
type CostCardEntry struct {
	bun.BaseModel `bun:"table:provider_cost_card_entries,alias:cce"`

	ID          int64                          `bun:"id,pk,autoincrement"`
	CostCard    string                         `bun:"cost_card,notnull"`
	Change      string                         `bun:"change,notnull"`
	Modality    string                         `bun:"modality,notnull"`
	Provider    string                         `bun:"provider,notnull"`
	Model       string                         `bun:"model,notnull"`
	Region      string                         `bun:"region,notnull"`
	Attributes  map[string]string              `bun:"attributes,type:jsonb,nullzero"`
	Rates       map[pricing.Meter]pricing.Rate `bun:"rates,type:jsonb,nullzero"`
	Tiers       []pricing.Tier                 `bun:"tiers,type:jsonb,nullzero"`
	Withdrawn   bool                           `bun:"withdrawn,notnull"`
	EffectiveAt time.Time                      `bun:"effective_at,nullzero,notnull,default:current_timestamp"`
	CreatedAt   time.Time                      `bun:"created_at,nullzero,notnull,default:current_timestamp"`
}

// Validate checks required fields and rate validity.
func (e *CostCardEntry) Validate() error {
	if err := validate("cost card entry").
		required("cost_card", e.CostCard).
		required("change", e.Change).
		required("modality", e.Modality).
		required("provider", e.Provider).
		required("model", e.Model).
		required("region", e.Region).
		done(); err != nil {
		return err
	}
	return pricing.ValidateCostCardEntry(e.CostCardEntry())
}

// CostCardEntry converts the DB row into pricing.CostCardEntry.
func (e CostCardEntry) CostCardEntry() pricing.CostCardEntry {
	return pricing.CostCardEntry{
		CostCard:  e.CostCard,
		Modality:  e.Modality,
		Provider:  e.Provider,
		Model:     e.Model,
		Region:    e.Region,
		When:      maps.Clone(e.Attributes),
		Rates:     maps.Clone(e.Rates),
		Tiers:     slices.Clone(e.Tiers),
		Withdrawn: e.Withdrawn,
		Version:   e.Change,
	}
}

// CostCards reads and writes private provider cost card entries in the global database.
type CostCards struct {
	store *Store
}

// Insert appends one or more cost card entries.
func (r *CostCards) Insert(ctx context.Context, entries ...CostCardEntry) error {
	if len(entries) == 0 {
		return nil
	}
	for i := range entries {
		if err := entries[i].Validate(); err != nil {
			return stack.Wrap(err)
		}
		if entries[i].EffectiveAt.IsZero() {
			entries[i].EffectiveAt = time.Now().UTC()
		}
	}
	if _, err := r.store.global.NewInsert().Model(&entries).Exec(ctx); err != nil {
		return stack.Wrap(fmt.Errorf("store: insert cost card entries: %w", err))
	}
	return nil
}

// Active returns the effective CostCardEntry rows at `at`, keeping the newest row per
// (cost_card, modality, provider, model, region, attributes).
func (r *CostCards) Active(ctx context.Context, at time.Time) ([]CostCardEntry, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	var all []CostCardEntry
	err := r.store.global.NewSelect().
		Model(&all).
		Where("effective_at <= ?", at.UTC()).
		OrderExpr("effective_at DESC, id DESC").
		Scan(ctx)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: active cost cards: %w", err))
	}
	seen := map[string]struct{}{}
	active := make([]CostCardEntry, 0, len(all))
	for _, row := range all {
		k := costCardIdentity(row)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		active = append(active, row)
	}
	return active, nil
}

// LoadList compiles an immutable *pricing.CostList from the entries active at `at`.
func (r *CostCards) LoadList(ctx context.Context, at time.Time, logger *slog.Logger) (*pricing.CostList, error) {
	rows, err := r.Active(ctx, at)
	if err != nil {
		return nil, err
	}
	entries := make([]pricing.CostCardEntry, len(rows))
	version := ""
	for i, row := range rows {
		entries[i] = row.CostCardEntry()
		if version == "" {
			version = row.Change
		}
	}
	list, err := pricing.NewCostList(version, entries, logger)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return list, nil
}

func costCardIdentity(row CostCardEntry) string {
	var b strings.Builder
	b.WriteString(row.CostCard)
	b.WriteByte(0)
	b.WriteString(row.Modality)
	b.WriteByte(0)
	b.WriteString(row.Provider)
	b.WriteByte(0)
	b.WriteString(row.Model)
	b.WriteByte(0)
	b.WriteString(row.Region)
	for _, k := range slices.Sorted(maps.Keys(row.Attributes)) {
		b.WriteByte(0)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(row.Attributes[k])
	}
	return b.String()
}
