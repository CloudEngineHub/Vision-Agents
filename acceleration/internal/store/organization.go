package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// tierTTL is how long SetTier skips rewriting the same tier in this process.
const tierTTL = time.Minute

// tierStripes is how many locks SetTier and Upsert share per organization.
const tierStripes = 64

// Organization owns apps. It exists so a bill, a tier and a rate limit have something to name
// that outlives any one app.
type Organization struct {
	bun.BaseModel `bun:"table:organizations,alias:o"`

	ID        string    `bun:"id,pk"`
	Name      string    `bun:"name,notnull"`
	Tier      string    `bun:"tier,notnull"`
	CreatedAt time.Time `bun:"created_at,notnull"`
}

// Validate refuses an organization with no name.
func (o *Organization) Validate() error {
	return validate("organization").required("name", o.Name).done()
}

// ErrNoOrganization says no organization has that id.
var ErrNoOrganization = errors.New("store: no such organization")

// Organizations are the organizations apps belong to, in the shared database.
type Organizations struct {
	store *Store
	// named is the name this process last wrote for each organization (Named).
	named *seen
	// tiered caches each organization's last written billing tier to skip duplicate Postgres writes.
	tiered *seen
	// tierTTL is how long SetTier skips rewriting the same tier; tests shorten it.
	tierTTL time.Duration
	// tierLocks serialize SetTier and Upsert per organization so cache and Postgres stay aligned.
	tierLocks [tierStripes]sync.Mutex
}

func newOrganizations(s *Store) *Organizations {
	return &Organizations{
		store:   s,
		named:   newSeen(seenCapacity),
		tiered:  newSeen(seenCapacity),
		tierTTL: tierTTL,
	}
}

func (r *Organizations) tierLock(id string) *sync.Mutex {
	hash := fnv.New32a()
	hash.Write([]byte(id))
	return &r.tierLocks[hash.Sum32()%tierStripes]
}

// Insert stores a new organization and fills in its id (when empty) and timestamp.
func (r *Organizations) Insert(ctx context.Context, org *Organization) error {
	if err := org.Validate(); err != nil {
		return stack.Wrap(err)
	}

	if org.ID == "" {
		org.ID = newID()
	}
	org.CreatedAt = time.Now().UTC()

	if _, err := r.store.global.NewInsert().Model(org).Exec(ctx); err != nil {
		return stack.Wrap(fmt.Errorf("store: create organization: %w", err))
	}
	return nil
}

// Get returns one organization, or ErrNoOrganization.
func (r *Organizations) Get(ctx context.Context, id string) (Organization, error) {
	var org Organization
	err := r.store.global.NewSelect().Model(&org).Where("id = ?", id).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return Organization{}, stack.Wrap(ErrNoOrganization)
	}
	if err != nil {
		return Organization{}, stack.Wrap(fmt.Errorf("store: organization: %w", err))
	}
	return org, nil
}

// Tier returns an organization's billing tier, or empty when no organization has that id or
// its tier is unset.
func (r *Organizations) Tier(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	var tier string
	err := r.store.global.NewSelect().Model((*Organization)(nil)).
		Column("tier").
		Where("id = ?", id).
		Limit(1).
		Scan(ctx, &tier)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("store: organization tier: %w", err))
	}
	return tier, nil
}

// Ensure inserts a placeholder organization row if one does not already exist,
// without modifying an existing organization's name or tier.
func (r *Organizations) Ensure(ctx context.Context, id string) error {
	if err := validate("organization").required("id", id).done(); err != nil {
		return stack.Wrap(err)
	}
	org := &Organization{ID: id, Name: id, CreatedAt: time.Now().UTC()}
	_, err := r.store.global.NewInsert().Model(org).On("CONFLICT (id) DO NOTHING").Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: ensure organization: %w", err))
	}
	return nil
}

// Named records the name Stream's proxy gave an organization, adding the organization when it
// is new and keeping its tier. The proxy names it on every request, so the name this process
// last wrote for it is not written again. A failed write is not held, so the next request
// tries again.
func (r *Organizations) Named(ctx context.Context, id, name string) error {
	if id == "" || name == "" || r.named.Holds("", id, name, time.Now()) {
		return nil
	}
	org := &Organization{ID: id, Name: name, CreatedAt: time.Now().UTC()}
	_, err := r.store.global.NewInsert().Model(org).
		On("CONFLICT (id) DO UPDATE").
		Set("name = EXCLUDED.name").
		Where("o.name <> EXCLUDED.name").
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: name organization: %w", err))
	}
	r.named.Keep("", id, name, time.Time{})
	return nil
}

// SetTier adds an organization with tier when missing or updates only its tier when it changed,
// and reports whether Postgres was checked. It returns false when id or tier is blank or when
// the local tierTTL cache already holds tier, and true whenever the Postgres upsert succeeds.
func (r *Organizations) SetTier(ctx context.Context, id, tier string) (bool, error) {
	if id == "" || tier == "" || r.tiered.Holds("", id, tier, time.Now()) {
		return false, nil
	}
	lock := r.tierLock(id)
	lock.Lock()
	defer lock.Unlock()
	now := time.Now()
	if r.tiered.Holds("", id, tier, now) {
		return false, nil
	}
	org := &Organization{ID: id, Name: id, Tier: tier, CreatedAt: now.UTC()}
	_, err := r.store.global.NewInsert().Model(org).
		On("CONFLICT (id) DO UPDATE").
		Set("tier = EXCLUDED.tier").
		Where("o.tier <> EXCLUDED.tier").
		Exec(ctx)
	if err != nil {
		r.tiered.Remove("", id)
		return false, stack.Wrap(fmt.Errorf("store: set organization tier: %w", err))
	}
	r.tiered.Keep("", id, tier, now.Add(r.tierTTL))
	return true, nil
}

// Upsert creates or updates an organization's name and tier.
func (r *Organizations) Upsert(ctx context.Context, org *Organization) error {
	return r.upsert(ctx, org, false)
}

// UpsertPreservingTier creates or updates an organization's name and tier, keeping the existing
// tier in Postgres when org.Tier is empty.
func (r *Organizations) UpsertPreservingTier(ctx context.Context, org *Organization) error {
	return r.upsert(ctx, org, true)
}

func (r *Organizations) upsert(ctx context.Context, org *Organization, preserveEmptyTier bool) error {
	if err := validate("organization").
		required("id", org.ID).
		required("name", org.Name).
		done(); err != nil {
		return stack.Wrap(err)
	}
	lock := r.tierLock(org.ID)
	lock.Lock()
	defer lock.Unlock()
	if org.CreatedAt.IsZero() {
		org.CreatedAt = time.Now().UTC()
	}
	query := r.store.global.NewInsert().Model(org).
		On("CONFLICT (id) DO UPDATE").
		Set("name = EXCLUDED.name")
	if preserveEmptyTier {
		query = query.Set("tier = COALESCE(NULLIF(EXCLUDED.tier, ''), o.tier)")
	} else {
		query = query.Set("tier = EXCLUDED.tier")
	}
	_, err := query.
		Returning("tier, created_at").
		Exec(ctx, &org.Tier, &org.CreatedAt)
	if err != nil {
		r.tiered.Remove("", org.ID)
		return stack.Wrap(fmt.Errorf("store: upsert organization: %w", err))
	}
	r.tiered.Remove("", org.ID)
	return nil
}
