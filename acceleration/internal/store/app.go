package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// App is the tenant. Its id is what every other table's customer_id holds.
type App struct {
	bun.BaseModel `bun:"table:apps,alias:ap"`

	ID             string      `bun:"id,pk"`
	OrganizationID string      `bun:"organization_id,notnull"`
	Name           string      `bun:"name,notnull"`
	Settings       AppSettings `bun:"settings,type:jsonb,notnull"`
	CreatedAt      time.Time   `bun:"created_at,notnull"`
}

// AppSettings is what an app has turned on or off.
//
// Every field is a pointer because the document is sparse and the absent key has to mean
// something other than false. A key nobody has written is a feature nobody has expressed
// an opinion on, and reading that as "off" would turn every app that predates a setting
// into one that has opted out of it.
type AppSettings struct {
	// AllowAnonymous and AllowGuest are which levels of end user this app admits. Nil is
	// yes for both: an app that has never been configured takes everybody, and a
	// deployment turning authentication on for the first time must not lock its users
	// out on the way.
	AllowAnonymous *bool `json:"allow_anonymous,omitempty"`
	AllowGuest     *bool `json:"allow_guest,omitempty"`
	// InternalConnectors is whether the app sees the connectors whose manifest says internal
	// (visibleTo in connector_definition.go). Stream sets it on its own apps; no operation writes
	// it, so an app cannot set it on itself. Nil is no.
	InternalConnectors *bool `json:"internal_connectors,omitempty"`
	// AgentTeams is whether an end user opens only the agent configs of a team they are in,
	// by Chat's shared-team rule (userteams.Scope). Stream sets it, as it does
	// InternalConnectors. Nil is no: an app that never asked keeps every config open to
	// every user, as before the setting existed.
	AgentTeams *bool `json:"agent_teams,omitempty"`
	// RoutingPolicy is which shards the app's work may be placed in, a shardmap.Policy, unless
	// its agent sets its own. Empty is shardmap.PolicyClosest. The app writes it itself
	// (SetRoutingPolicy).
	RoutingPolicy string `json:"routing_policy,omitempty"`
}

// AgentTeamsChecked reports whether the app keeps each team's agent configs to its own users.
func (s AppSettings) AgentTeamsChecked() bool {
	return s.AgentTeams != nil && *s.AgentTeams
}

// AnonymousAllowed reports whether the app takes callers who presented no token.
func (s AppSettings) AnonymousAllowed() bool {
	return s.AllowAnonymous == nil || *s.AllowAnonymous
}

// GuestAllowed reports whether the app takes callers holding a guest token.
func (s AppSettings) GuestAllowed() bool {
	return s.AllowGuest == nil || *s.AllowGuest
}

// Validate refuses an app outside an organization or with no name.
func (a *App) Validate() error {
	return validate("app").
		required("organization_id", a.OrganizationID).
		required("name", a.Name).
		done()
}

// ErrNoApp says no app has that id.
var ErrNoApp = errors.New("store: no such app")

// Apps are the tenants, in the shared database. An app's settings are read on every session
// an end user starts, so they are cached.
type Apps struct {
	store *Store
	// guests is what GuestAllowed read, in a router with no Redis to hold it.
	guests *seen
}

// Insert stores a new app and fills in its timestamp. An id the caller already chose is
// kept, which is what moving a deployment needs: every other table's customer_id holds the
// app id, so the rows only mean the same thing somewhere else if the app does.
func (r *Apps) Insert(ctx context.Context, app *App) error {
	if err := app.Validate(); err != nil {
		return stack.Wrap(err)
	}

	if app.ID == "" {
		app.ID = newID()
	}
	app.CreatedAt = time.Now().UTC()

	err := r.store.detachedWrite(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.NewInsert().Model(app).Exec(ctx)
		return err
	}, func() []string {
		return []string{appOrganizationKey(app.ID), appPoliciesKey(app.ID)}
	})
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: create app: %w", err))
	}
	return nil
}

// Upsert creates or updates an app's organization and name, keeping any existing settings,
// and drops cached app-organization and app-policies entries across replicas.
func (r *Apps) Upsert(ctx context.Context, app *App) error {
	if err := validate("app").
		required("id", app.ID).
		required("organization_id", app.OrganizationID).
		required("name", app.Name).
		done(); err != nil {
		return stack.Wrap(err)
	}
	if app.CreatedAt.IsZero() {
		app.CreatedAt = time.Now().UTC()
	}
	err := r.store.detachedWrite(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.NewInsert().Model(app).
			On("CONFLICT (id) DO UPDATE").
			Set("organization_id = EXCLUDED.organization_id").
			Set("name = EXCLUDED.name").
			Returning("created_at").
			Exec(ctx, &app.CreatedAt)
		return err
	}, func() []string {
		return []string{appOrganizationKey(app.ID), appPoliciesKey(app.ID)}
	})
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: upsert app: %w", err))
	}
	return nil
}

// Get returns one app, or ErrNoApp.
func (r *Apps) Get(ctx context.Context, id string) (App, error) {
	var app App
	err := r.store.global.NewSelect().Model(&app).Where("id = ?", id).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return App{}, stack.Wrap(ErrNoApp)
	}
	if err != nil {
		return App{}, stack.Wrap(fmt.Errorf("store: app: %w", err))
	}
	return app, nil
}

// OrganizationOf returns the organization an app belongs to, through the cache, or empty
// when no app has that id.
func (r *Apps) OrganizationOf(ctx context.Context, appID string) (string, error) {
	if appID == "" {
		return "", nil
	}
	return cached(ctx, r.store, appOrganizationKey(appID), func(ctx context.Context) (string, error) {
		var orgID string
		err := r.store.global.NewSelect().Model((*App)(nil)).
			Column("organization_id").
			Where("id = ?", appID).
			Limit(1).
			Scan(ctx, &orgID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", stack.Wrap(fmt.Errorf("store: organization of app: %w", err))
		}
		return orgID, nil
	})
}

// OrganizationsOf returns the organization of each app in appIDs, leaving out apps that
// do not exist in apps.
func (r *Apps) OrganizationsOf(ctx context.Context, appIDs []string) (map[string]string, error) {
	owners := make(map[string]string, len(appIDs))
	if len(appIDs) == 0 {
		return owners, nil
	}
	var apps []App
	err := r.store.global.NewSelect().Model(&apps).
		Column("id", "organization_id").
		Where("id IN (?)", bun.In(appIDs)).
		Scan(ctx)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: organizations of apps: %w", err))
	}
	for _, app := range apps {
		if app.OrganizationID != "" {
			owners[app.ID] = app.OrganizationID
		}
	}
	return owners, nil
}

// Holds reports whether appID belongs to organizationID.
func (r *Apps) Holds(ctx context.Context, organizationID, appID string) (bool, error) {
	if appID == "" || organizationID == "" {
		return false, nil
	}
	owner, err := r.OrganizationOf(ctx, appID)
	if err != nil {
		return false, err
	}
	return owner == organizationID, nil
}

// Members returns every app belonging to organizationID, in id order.
func (r *Apps) Members(ctx context.Context, organizationID string) ([]string, error) {
	var members []string
	err := r.store.global.NewSelect().Model((*App)(nil)).
		Column("id").
		Where("organization_id = ?", organizationID).
		Order("id").
		Scan(ctx, &members)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: organization apps: %w", err))
	}
	return members, nil
}

// Apps returns every app of an organization: its Members, plus organizationID itself for an
// app that acts as its own organization.
func (r *Apps) Apps(ctx context.Context, organizationID string) ([]string, error) {
	members, err := r.Members(ctx, organizationID)
	if err != nil {
		return nil, err
	}
	apps := []string{organizationID}
	for _, app := range members {
		if app != organizationID {
			apps = append(apps, app)
		}
	}
	return apps, nil
}

// ActivityApps is Apps for a read of what an organization did: an app whose id equals
// organizationID is included unless it is registered under a different organization.
func (r *Apps) ActivityApps(ctx context.Context, organizationID string) ([]string, error) {
	apps, err := r.Apps(ctx, organizationID)
	if err != nil {
		return nil, err
	}
	var otherOwner bool
	err = r.store.global.NewRaw(
		`SELECT EXISTS (SELECT 1 FROM apps WHERE id = ?0 AND organization_id <> ?0)`,
		organizationID,
	).Scan(ctx, &otherOwner)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: organization activity apps: %w", err))
	}
	if otherOwner {
		return apps[1:], nil
	}
	return apps, nil
}

// GetSettings returns what an app has turned on or off, through the cache.
func (r *Apps) GetSettings(ctx context.Context, appID string) (AppSettings, error) {
	if appID == "" {
		return AppSettings{}, stack.Wrap(errors.New("store: an app id is required"))
	}
	return cached(ctx, r.store, cacheKey("app-settings", appID), func(ctx context.Context) (AppSettings, error) {
		return r.readSettings(ctx, appID)
	})
}

func (r *Apps) readSettings(ctx context.Context, appID string) (AppSettings, error) {
	var app App
	err := r.store.global.NewSelect().Model(&app).
		Column("settings").
		Where("id = ?", appID).
		Limit(1).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return AppSettings{}, nil
	}
	if err != nil {
		return AppSettings{}, stack.Wrap(fmt.Errorf("store: app settings: %w", err))
	}
	return app.Settings, nil
}

// SetRoutingPolicy writes an app's routing policy, empty for shardmap.PolicyClosest, and leaves
// the rest of its settings as they are, dropping what every replica had cached of them
// (detachedWrite). ErrNoApp is an app with no row.
func (r *Apps) SetRoutingPolicy(ctx context.Context, appID string, policy shardmap.Policy) error {
	if err := validate("app").check(policy == "" || policy.Valid(), "routing_policy", "is not a routing policy").done(); err != nil {
		return stack.Wrap(err)
	}
	var found bool
	err := r.store.detachedWrite(ctx, func(ctx context.Context, tx bun.Tx) error {
		update := tx.NewUpdate().Model((*App)(nil)).Where("id = ?", appID)
		// A change of the one key, so a concurrent write of another setting is kept.
		if policy == "" {
			update.Set("settings = settings - 'routing_policy'")
		} else {
			update.Set("settings = settings || jsonb_build_object('routing_policy', ?::text)", string(policy))
		}
		result, err := update.Exec(ctx)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		found = updated > 0
		return err
	}, func() []string {
		if !found {
			return nil
		}
		return []string{cacheKey("app-settings", appID)}
	})
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: app routing policy: %w", err))
	}
	if !found {
		return stack.Wrap(ErrNoApp)
	}
	return nil
}

// RoutingPolicy is the policy work for customerID under configID is placed by, the agent's and
// the app's as shardmap.Effective puts them together. configID "" reads the app's alone. Both
// are read through their caches (GetSettings, AgentConfigs.Get).
func (r *Apps) RoutingPolicy(ctx context.Context, customerID, configID string) (shardmap.Policy, error) {
	var agentPolicy string
	if configID != "" {
		config, err := r.store.AgentConfigs.Get(ctx, customerID, configID)
		if err != nil {
			return "", err
		}
		agentPolicy = config.RoutingPolicy
	}
	settings, err := r.GetSettings(ctx, customerID)
	if err != nil {
		return "", err
	}
	return shardmap.Effective(settings.RoutingPolicy, agentPolicy), nil
}

// GuestAllowed reports whether an app takes guests, as its settings say and GetSettings reads
// them: an app with no row does.
func (r *Apps) GuestAllowed(ctx context.Context, appID string) (bool, error) {
	if appID == "" {
		return false, stack.Wrap(errors.New("store: an app id is required"))
	}
	return cachedFact(ctx, r.store, r.guests, appID, "", cacheKey("app-guests", appID), keyCacheTTL, keyCacheTTL,
		func(ctx context.Context) (bool, error) {
			settings, err := r.readSettings(ctx, appID)
			return settings.GuestAllowed(), err
		})
}

// Known is which of ids this deployment knows.
func (r *Apps) Known(ctx context.Context, ids []string) (map[string]bool, error) {
	known := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return known, nil
	}
	var found []string
	err := r.store.global.NewSelect().Model((*App)(nil)).
		Column("id").
		Where("id IN (?)", bun.In(ids)).
		Scan(ctx, &found)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: known apps: %w", err))
	}
	for _, id := range found {
		known[id] = true
	}
	return known, nil
}

func appOrganizationKey(appID string) string { return cacheKey("app-org", appID) }
