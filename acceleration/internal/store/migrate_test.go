//go:build integration

package store

import (
	"context"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// MigrateSuite covers migrations, schema files, and historical upgrades on dedicated databases.
// It runs once in parallel with StoreSuite and ShardedStoreSuite rather than twice.
type MigrateSuite struct {
	suite.Suite
	ctx context.Context
}

func TestMigrateSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(MigrateSuite))
}

func (s *MigrateSuite) SetupSuite() {
	if os.Getenv(DSNEnvVar) == "" {
		s.T().Skipf("%s not set", DSNEnvVar)
	}
	s.ctx = context.Background()
}

func (s *MigrateSuite) emptyDatabase(name string) string {
	var helper StoreSuite
	helper.SetT(s.T())
	helper.ctx = s.ctx
	return helper.emptyDatabase(name)
}

func (s *MigrateSuite) cleanMigratedDatabase(name, kind string) string {
	dsn := os.Getenv(DSNEnvVar)
	tpl, err := storeTemplate(s.ctx, dsn, kind, false)
	s.Require().NoError(err)
	own, err := testenv.CloneDatabase(s.ctx, dsn, name, tpl, true)
	s.Require().NoError(err)
	return own
}

func (s *MigrateSuite) TestTheSchemaFilesAreCurrent() {
	split, err := OpenShards(Options{
		DSN:      s.cleanMigratedDatabase("schema_global", "global"),
		ShardDSN: s.cleanMigratedDatabase("schema_shard", "shard"),
	})
	s.Require().NoError(err)
	defer split.Close()

	global, shard, err := split.Schema(s.ctx)
	s.Require().NoError(err)

	for name, described := range map[string]string{"global.sql": global, "shard.sql": shard} {
		committed, err := os.ReadFile(filepath.Join("..", "..", "schema", name))
		s.Require().NoError(err)
		s.Equal(string(committed), described, "schema/%s is out of date: run go run ./cmd/schema in acceleration/", name)
	}
}

func (s *MigrateSuite) TestEachDatabaseHoldsOnlyItsOwnSet() {
	split, err := OpenShards(Options{
		DSN:      s.cleanMigratedDatabase("set_global", "global"),
		ShardDSN: s.cleanMigratedDatabase("set_shard", "shard"),
	})
	s.Require().NoError(err)
	defer split.Close()

	var configs, requests bool
	s.Require().NoError(split.shard.QueryRowContext(s.ctx, "SELECT to_regclass('agent_configs') IS NOT NULL").Scan(&configs))
	s.Require().NoError(split.global.QueryRowContext(s.ctx, "SELECT to_regclass('requests') IS NOT NULL").Scan(&requests))
	s.False(configs, "a shard keeps no agent configs")
	s.False(requests, "the shared database keeps no requests")
}

// record_data_change locks the one data_change_starts row on a repeatable read write, on either
// set, so a new database of each starts with it.
func (s *MigrateSuite) TestARepeatableReadWriteOnANewDatabaseIsRecorded() {
	split, err := OpenShards(Options{DSN: s.emptyDatabase("fresh_global"), ShardDSN: s.emptyDatabase("fresh_shard")})
	s.Require().NoError(err)
	defer split.Close()
	s.Require().NoError(split.Migrate(s.ctx))

	for name, db := range map[string]*bun.DB{"shared": split.global, "shard": split.shard} {
		var starts int
		s.Require().NoError(db.QueryRowContext(s.ctx, "SELECT count(*) FROM data_change_starts").Scan(&starts))
		s.Equal(1, starts, "the %s database starts with its data_change_starts row", name)
	}
	err = split.shard.RunInTx(s.ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO call_bridges (token_hash, customer_id, call_id, vendor, trunk_uri, expires_at)
			VALUES ('t', 'app', 'call', 'telnyx', 'sip:x', now() + interval '1 minute')`)
		return err
	})
	s.NoError(err, "a repeatable read write on a new shard")
}

// ranHistory is a database of the suite's own that recorded, besides each set's initial
// migration, the version given of the history squashed into it.
func (s *StoreSuite) ranHistory(name string, global, shard int64) *Store {
	dsn := os.Getenv(DSNEnvVar)
	if dsn == "" {
		s.T().Skipf("%s not set", DSNEnvVar)
	}
	tpl, err := storeTemplate(s.ctx, dsn, "all", false)
	s.Require().NoError(err)
	own, err := testenv.CloneDatabase(s.ctx, dsn, name, tpl, true)
	s.Require().NoError(err)
	db, err := Open(own)
	s.Require().NoError(err)
	for _, ran := range []struct {
		set     migrationSet
		version int64
	}{{globalSet, global}, {shardSet, shard}} {
		_, err := db.global.ExecContext(s.ctx, "INSERT INTO ? (version_id, is_applied) VALUES (?, true)", bun.Ident(ran.set.table), ran.version)
		s.Require().NoError(err)
	}
	return db
}

func (s *MigrateSuite) ranHistory(name string, global, shard int64) *Store {
	var helper StoreSuite
	helper.SetT(s.T())
	helper.ctx = s.ctx
	return helper.ranHistory(name, global, shard)
}

func (s *MigrateSuite) TestTheSessionLogAndCampaignAttemptIndexesStepBackAndForward() {
	stepped := s.shardTo("stepped_indexes", math.MaxInt64)
	defer stepped.Close()
	versions, err := database.NewStore(database.DialectPostgres, globalSet.table)
	s.Require().NoError(err)
	provider, err := goose.NewProvider("", stepped.global.DB, globalSet.files, goose.WithStore(versions))
	s.Require().NoError(err)
	built := func() (logs, attempts bool) {
		s.Require().NoError(stepped.global.QueryRowContext(s.ctx, `SELECT to_regclass('agent_logs_session_order') IS NOT NULL,
			to_regclass('campaign_attempts_campaign_idx') IS NOT NULL`).Scan(&logs, &attempts))
		return logs, attempts
	}

	_, err = provider.ApplyVersion(s.ctx, 20270202000000, false)
	s.Require().NoError(err)
	logs, attempts := built()
	s.False(logs, "the session log index is gone")
	s.False(attempts, "the campaign attempt index is gone")

	_, err = provider.ApplyVersion(s.ctx, 20270202000000, true)
	s.Require().NoError(err)
	logs, attempts = built()
	s.True(logs)
	s.True(attempts)
}

// Rows stored before this migration keep every value and get no events id. Stepping back restores
// the provider app index and the CHECK they had.
func (s *MigrateSuite) TestTheEventsIDMigrationKeepsStoredRecordsAndStepsBack() {
	const before, eventsID = int64(20270301010530), int64(20270301010900)
	opened, err := Open(s.emptyDatabase("events_id"))
	s.Require().NoError(err)
	defer opened.Close()
	s.upTo(opened, globalSet, before)
	_, err = opened.global.ExecContext(s.ctx, `INSERT INTO connector_oauth_clients
		(customer_id, connector_id, registration, client_id, secret_sealed, kek_version, provider_app_id,
		 signing_secret_sealed, signing_kek_version, stream_app_pk, created_at, updated_at) VALUES
		('acme-app', 'slack_bot', 'managed', 'acme-client', 'sealed', 1, 'A012ABCD0A0', 'signing', 1, 4242, '2026-11-02 10:00:00Z', '2026-11-03 10:00:00Z'),
		('globex-app', 'github', 'customer', 'globex-client', '', 0, '', '', 0, NULL, '2026-11-04 10:00:00Z', '2026-11-04 10:00:00Z'),
		('initech-app', 'linq', 'customer', '', '', 0, 'initech-line', 'signing', 2, NULL, '2026-11-05 10:00:00Z', '2026-11-06 10:00:00Z')`)
	s.Require().NoError(err)
	rows := func(columns string) string {
		var stored string
		s.Require().NoError(opened.global.QueryRowContext(s.ctx, `SELECT jsonb_agg(`+columns+` ORDER BY customer_id)::text
			FROM connector_oauth_clients c`).Scan(&stored))
		return stored
	}
	definitions := func() (index, check string) {
		s.Require().NoError(opened.global.QueryRowContext(s.ctx, `SELECT pg_get_indexdef('connector_oauth_clients_provider_app'::regclass),
			(SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'connector_oauth_clients_client_or_signing_secret')`).
			Scan(&index, &check))
		return index, check
	}
	stored := rows("to_jsonb(c)")
	oldIndex, oldCheck := definitions()

	s.upTo(opened, globalSet, eventsID)
	s.JSONEq(stored, rows("to_jsonb(c) - 'events_id'"), "no stored value changes")
	s.JSONEq(`[null, null, null]`, rows("c.events_id"), "no stored record gets an events id")
	index, check := definitions()
	s.Equal(`CREATE UNIQUE INDEX connector_oauth_clients_provider_app ON public.connector_oauth_clients USING btree (connector_id, provider_app_id) WHERE ((provider_app_id <> ''::text) AND (events_id IS NULL))`, index)
	s.Equal(`CHECK (((client_id <> ''::text) OR (signing_secret_sealed <> '\x'::bytea) OR (provider_app_id <> ''::text)))`, check)

	versions, err := database.NewStore(database.DialectPostgres, globalSet.table)
	s.Require().NoError(err)
	provider, err := goose.NewProvider("", opened.global.DB, globalSet.files, goose.WithStore(versions))
	s.Require().NoError(err)
	_, err = provider.ApplyVersion(s.ctx, eventsID, false)
	s.Require().NoError(err)
	index, check = definitions()
	s.Equal(oldIndex, index)
	s.Equal(oldCheck, check)
	s.JSONEq(stored, rows("to_jsonb(c)"), "stepping back leaves the rows as they were")
}

// Every database deployed before the squash ran the whole history, so it holds the initial
// migration's schema and starts as it is.
func (s *MigrateSuite) TestADatabaseThatRanTheSquashedHistoryStartsAsItIs() {
	db := s.ranHistory("squashed", globalSet.squashed, shardSet.squashed)
	defer db.Close()

	s.Require().NoError(db.Migrate(s.ctx))
}

func (s *MigrateSuite) TestADatabaseThatRanPartOfTheSquashedHistoryIsRefused() {
	db := s.ranHistory("behind", globalSet.squashed-1, shardSet.squashed)
	defer db.Close()

	s.ErrorContains(db.Migrate(s.ctx), "has not applied migration 20270124093000")
}

func (s *MigrateSuite) TestADatabaseFromBeforeTheSplitIsRefused() {
	db, err := Open(s.emptyDatabase("unsplit"))
	s.Require().NoError(err)
	defer db.Close()
	_, err = db.global.ExecContext(s.ctx, "CREATE TABLE agent_configs (id text PRIMARY KEY)")
	s.Require().NoError(err)

	s.ErrorContains(db.Migrate(s.ctx), "ran the migrations from before they were split")
}

// A version counts by its latest row, so one recorded and then rolled back is not applied: a
// database holding such a version with no file is no history the squash left out.
func (s *MigrateSuite) TestARolledBackVersionWithNoFileIsNotRefused() {
	db, err := Open(s.cleanMigratedDatabase("rolled_back", "all"))
	s.Require().NoError(err)
	defer db.Close()
	_, err = db.global.ExecContext(s.ctx, "INSERT INTO goose_global_version (version_id, is_applied) VALUES (20270105090000, true), (20270105090000, false)")
	s.Require().NoError(err)

	s.Require().NoError(db.Migrate(s.ctx))
}

// A database a later release migrated holds versions this one has no file for, after the
// squashed history and before any of it is recorded once the cleanup has run: rolling back to
// this release starts on it.
func (s *MigrateSuite) TestADatabaseALaterReleaseMigratedStartsAfterTheCleanup() {
	db, err := Open(s.cleanMigratedDatabase("later_release", "all"))
	s.Require().NoError(err)
	defer db.Close()
	for _, set := range []migrationSet{globalSet, shardSet} {
		_, err = db.global.ExecContext(s.ctx, "INSERT INTO ? (version_id, is_applied) VALUES (29991231000000, true)", bun.Ident(set.table))
		s.Require().NoError(err)
	}

	s.Require().NoError(db.Migrate(s.ctx))
}

// shardTo opens an empty database of the suite's own with the shared set applied and the shard
// set up to version, the order Migrate runs them in.
func (s *MigrateSuite) shardTo(name string, version int64) *Store {
	opened, err := Open(s.emptyDatabase(name))
	s.Require().NoError(err)
	s.upTo(opened, globalSet, math.MaxInt64)
	s.upTo(opened, shardSet, version)
	return opened
}

// An index built concurrently waits for every write open on its table, which may be longer than
// the serving pool's read timeout; the migration still finishes.
func (s *MigrateSuite) TestAMigrationThatWaitsPastTheReadTimeoutFinishes() {
	split := s.shardTo("migrate_waits", 20270127000100-1)
	defer split.Close()
	writing, err := split.shard.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer writing.Rollback() //nolint:errcheck // a no-op once rolled back
	_, err = writing.ExecContext(s.ctx, "UPDATE calls SET summary = summary WHERE false")
	s.Require().NoError(err)
	ended := time.AfterFunc(11*time.Second, func() { _ = writing.Rollback() })
	defer ended.Stop()

	s.NoError(split.Migrate(s.ctx))
}

// A database that ran 20270117000400 while its function still refused writes through old
// triggers ends with the function that records them, on the shared database and the shard.
func (s *MigrateSuite) TestADatabaseThatRanTheRefusingFunctionGetsTheOneThatRecords() {
	opened, err := OpenShards(Options{DSN: s.emptyDatabase("refusing_global"), ShardDSN: s.emptyDatabase("refusing_shard")})
	s.Require().NoError(err)
	defer opened.Close()
	refusing := `CREATE OR REPLACE FUNCTION record_data_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'record_data_change: % was attached without its secret columns', TG_TABLE_NAME; END $$`
	for set, db := range map[migrationSet]*bun.DB{globalSet: opened.global, shardSet: opened.shard} {
		s.upToOn(db, set, 20270127000400-1)
		_, err := db.ExecContext(s.ctx, refusing)
		s.Require().NoError(err)
	}

	s.Require().NoError(opened.Migrate(s.ctx))

	fresh, err := OpenShards(Options{DSN: s.cleanMigratedDatabase("recording_global", "global"), ShardDSN: s.cleanMigratedDatabase("recording_shard", "shard")})
	s.Require().NoError(err)
	defer fresh.Close()
	body := func(db *bun.DB) string {
		var body string
		s.Require().NoError(db.QueryRowContext(s.ctx, "SELECT pg_get_functiondef('record_data_change'::regproc)").Scan(&body))
		return body
	}
	s.Equal(body(fresh.global), body(opened.global), "the shared database ends with the function a new one has")
	s.Equal(body(fresh.shard), body(opened.shard), "the shard ends with the function a new one has")
}

// A trigger attached by the release before passes no secret columns, and stays in place from
// the migration that replaces the function until Migrate attaches the triggers again. A write
// in between is recorded without its secrets rather than refused.
func (s *MigrateSuite) TestAWriteThroughATriggerAttachedBeforeIsRecordedWithoutItsSecrets() {
	opened, err := Open(s.cleanMigratedDatabase("old_trigger", "all"))
	s.Require().NoError(err)
	defer opened.Close()
	s.writeThroughAnOldTrigger(opened)
}

// The shared database of a deployment with shards runs the shared set's copy of the function
// alone, where a database of one runs the shard set's copy last.
func (s *MigrateSuite) TestAWriteThroughATriggerAttachedBeforeOnTheSharedDatabaseIsRecordedWithoutItsSecrets() {
	opened, err := OpenShards(Options{
		DSN:      s.cleanMigratedDatabase("old_trigger_global", "global"),
		ShardDSN: s.cleanMigratedDatabase("old_trigger_shard", "shard"),
	})
	s.Require().NoError(err)
	defer opened.Close()
	s.writeThroughAnOldTrigger(opened)
}

// writeThroughAnOldTrigger migrates opened, attaches triggers of the release before to two
// shared tables and checks what a captured write through them records.
func (s *MigrateSuite) writeThroughAnOldTrigger(opened *Store) {
	s.Require().NoError(opened.Migrate(s.ctx))
	// provider_keys carries no trigger of its own: one there shows a secret column the release
	// before did not know of is left out too.
	_, err := opened.global.ExecContext(s.ctx, `CREATE OR REPLACE TRIGGER data_changes_recorded
AFTER INSERT OR UPDATE OR DELETE ON users FOR EACH ROW EXECUTE FUNCTION record_data_change('customer_id', '', '', 'customer_id', 'id');
CREATE OR REPLACE TRIGGER data_changes_recorded
AFTER INSERT OR UPDATE OR DELETE ON provider_keys FOR EACH ROW EXECUTE FUNCTION record_data_change('customer_id', '', '', 'customer_id', 'provider', 'region')`)
	s.Require().NoError(err)
	s.Require().NoError(opened.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	_, hash, err := NewGuestSecret()
	s.Require().NoError(err)

	s.Require().NoError(opened.Users.InsertGuest(s.ctx, &User{ID: "guest-1", CustomerID: "acme", Name: "Alice", RefreshSecretHash: hash}))
	_, err = opened.global.ExecContext(s.ctx, `INSERT INTO provider_keys (customer_id, provider, region, api_key_sealed, kek_version, key_hint)
		VALUES ('acme', 'openai', 'us', 'sealed', 1, 'sk-...abcd')`)
	s.Require().NoError(err)

	changes, _, err := opened.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	byTable := map[string][]DataChange{}
	for _, change := range changes {
		byTable[change.Table] = append(byTable[change.Table], change)
	}
	s.Require().Len(byTable["users"], 1)
	s.JSONEq(`{"customer_id": "acme", "id": "guest-1"}`, string(byTable["users"][0].Key))
	s.Contains(string(byTable["users"][0].Payload), "Alice")
	s.NotContains(string(byTable["users"][0].Payload), "refresh_secret_hash")
	s.Require().Len(byTable["provider_keys"], 1)
	s.Contains(string(byTable["provider_keys"][0].Payload), "sk-...abcd")
	s.NotContains(string(byTable["provider_keys"][0].Payload), "api_key_sealed")
}

// The auth rebuild copies what the old tables hold into organizations and apps, and
// copy_legacy_organizations() copies again what routers of the release before wrote since.
func (s *MigrateSuite) TestTheLegacyOrganizationTablesAreCopiedAndThenCopiedAgain() {
	opened, err := Open(s.emptyDatabase("legacy_orgs"))
	s.Require().NoError(err)
	defer opened.Close()
	s.upTo(opened, globalSet, 20270301009900)
	exec := func(query string, args ...any) {
		_, err := opened.global.ExecContext(s.ctx, query, args...)
		s.Require().NoError(err)
	}
	// An app registered under one organization that an old router saw under another is the
	// other organization's, as OrganizationOf answered before the rebuild, and a registered app
	// no old router saw stays where it is.
	exec(`INSERT INTO organizations (id, name) VALUES ('org-registered', 'org-registered')`)
	exec(`INSERT INTO apps (id, organization_id, name, settings) VALUES
		('app-seen-elsewhere', 'org-registered', 'a', '{"guest":true}'), ('app-registered-only', 'org-registered', 'b', '{}')`)
	exec(`INSERT INTO app_organizations (app_id, organization_id, seen_at) VALUES ('app-seen-elsewhere', 'org-old', now())`)
	exec(`INSERT INTO organization_tiers (organization_id, tier, seen_at) VALUES ('org-old', 'pro', now()), ('org-moved', 'free', now())`)
	exec(`INSERT INTO app_organizations (app_id, organization_id, seen_at) VALUES ('app-old', 'org-old', now()), ('app-moved', 'org-moved', now())`)

	s.upTo(opened, globalSet, 20270301009910)
	s.Equal(map[string]string{"org-old": "pro", "org-moved": "free", "org-registered": ""}, s.organizationTiers(opened), "the first copy brings the tiers")
	s.Equal(map[string]string{"app-old": "org-old", "app-moved": "org-moved", "app-seen-elsewhere": "org-old", "app-registered-only": "org-registered"},
		s.appOrganizations(opened), "the first copy brings the apps")
	var settings string
	s.Require().NoError(opened.global.QueryRowContext(s.ctx, `SELECT settings::text FROM apps WHERE id = 'app-seen-elsewhere'`).Scan(&settings))
	s.JSONEq(`{"guest":true}`, settings, "the copy keeps the settings of an app it moves")

	// An old router writes on: a new app, an app seen under another organization and a new tier.
	exec(`INSERT INTO app_organizations (app_id, organization_id, seen_at) VALUES ('app-late', 'org-late', now())`)
	exec(`UPDATE app_organizations SET organization_id = 'org-old' WHERE app_id = 'app-moved'`)
	exec(`INSERT INTO organization_tiers (organization_id, tier, seen_at) VALUES ('org-late', 'team', now())
		ON CONFLICT (organization_id) DO NOTHING`)
	exec(`UPDATE organization_tiers SET tier = 'enterprise' WHERE organization_id = 'org-old'`)
	exec(`INSERT INTO organizations (id, name) VALUES ('org-untiered', 'org-untiered')`)
	exec(`INSERT INTO organization_tiers (organization_id, tier, seen_at) VALUES ('org-untiered', 'late', now())`)

	s.upTo(opened, globalSet, math.MaxInt64)
	_, err = opened.global.ExecContext(s.ctx, `SELECT copy_legacy_organizations()`)
	s.Require().NoError(err)

	s.Equal(map[string]string{"app-old": "org-old", "app-moved": "org-old", "app-late": "org-late", "app-seen-elsewhere": "org-old", "app-registered-only": "org-registered"}, s.appOrganizations(opened),
		"an app an old router saw late is copied, and one it saw under another organization moves")
	s.Equal(map[string]string{"org-old": "enterprise", "org-moved": "free", "org-late": "team", "org-untiered": "late", "org-registered": ""}, s.organizationTiers(opened),
		"an organization an old router saw late is copied, and a tier it changed is copied over the first one")
}

func (s *MigrateSuite) organizationTiers(opened *Store) map[string]string {
	var rows []struct {
		ID   string
		Tier string
	}
	s.Require().NoError(opened.global.NewRaw(`SELECT id, tier FROM organizations`).Scan(s.ctx, &rows))
	tiers := map[string]string{}
	for _, row := range rows {
		tiers[row.ID] = row.Tier
	}
	return tiers
}

func (s *MigrateSuite) appOrganizations(opened *Store) map[string]string {
	var rows []struct {
		ID             string
		OrganizationID string
	}
	s.Require().NoError(opened.global.NewRaw(`SELECT id, organization_id FROM apps`).Scan(s.ctx, &rows))
	apps := map[string]string{}
	for _, row := range rows {
		apps[row.ID] = row.OrganizationID
	}
	return apps
}

// upTo applies set's migrations to the store's one database up to version.
func (s *MigrateSuite) upTo(opened *Store, set migrationSet, version int64) {
	s.upToOn(opened.global, set, version)
}

// upToOn applies set's migrations to db up to version.
func (s *MigrateSuite) upToOn(db *bun.DB, set migrationSet, version int64) {
	versions, err := database.NewStore(database.DialectPostgres, set.table)
	s.Require().NoError(err)
	provider, err := goose.NewProvider("", db.DB, set.files, goose.WithStore(versions))
	s.Require().NoError(err)
	_, err = provider.UpTo(s.ctx, version)
	s.Require().NoError(err)
}
