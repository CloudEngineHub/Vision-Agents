//go:build integration

package store

import (
	"context"
	cryptorand "crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"math/rand/v2"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// DataMoveSuite has two databases rather than one, because a move is between two
// deployments and the interesting mistakes are the ones a single database hides: rows
// keep their primary keys, so an import into the same tables would overwrite the very
// rows it was reading rather than copying them anywhere.
type DataMoveSuite struct {
	suite.Suite
	source       *Store
	destination  *Store
	shardedDest  *Store
	dirtyTracked bool
	ctx          context.Context
}

func TestDataMoveSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(DataMoveSuite))
}

func (s *DataMoveSuite) SetupSuite() {
	dsn := os.Getenv(DSNEnvVar)
	if dsn == "" {
		s.T().Skipf("%s not set", DSNEnvVar)
	}
	s.ctx = context.Background()
	tpl, err := storeTemplate(s.ctx, dsn, "all", true)
	s.Require().NoError(err)
	leavingDSN, err := testenv.CloneDatabase(s.ctx, dsn, "leaving", tpl, true)
	s.Require().NoError(err)
	movedDSN, err := testenv.CloneDatabase(s.ctx, dsn, "moved", tpl, true)
	s.Require().NoError(err)
	movedShardDSN, err := testenv.CloneDatabase(s.ctx, dsn, "moved_shard", tpl, true)
	s.Require().NoError(err)

	s.source, err = Open(leavingDSN)
	s.Require().NoError(err)
	s.destination, err = Open(movedDSN)
	s.Require().NoError(err)
	s.shardedDest, err = OpenShards(Options{DSN: movedDSN, ShardDSN: movedShardDSN})
	s.Require().NoError(err)
	s.Require().NoError(s.shardedDest.Migrate(s.ctx))
	s.dirtyTracked = true
}

// open connects to a database, creating it if this is the first run, and brings the
// schema up to date.
func (s *DataMoveSuite) open(dsn string) *Store {
	parsed, err := url.Parse(dsn)
	s.Require().NoError(err)
	name := strings.TrimPrefix(parsed.Path, "/")
	s.Require().True(strings.HasSuffix(name, "_test"), "refusing to run against %s", name)

	server := *parsed
	server.Path = "/postgres"
	admin := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(server.String())))
	defer admin.Close()
	var exists bool
	s.Require().NoError(admin.QueryRowContext(s.ctx,
		"SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists))
	if !exists {
		_, err = admin.ExecContext(s.ctx, `CREATE DATABASE "`+name+`"`)
		s.Require().NoError(err)
	}

	store, err := Open(dsn)
	s.Require().NoError(err)
	s.Require().NoError(store.Migrate(s.ctx))
	return store
}

// elsewhere is a deployment's database, which is the configured name with a word in front
// of the suffix that keeps it a test database. Both ends belong to this suite, which
// empties them between tests.
func elsewhere(dsn, deployment string) string {
	return testenv.Database(dsn, deployment)
}

func (s *DataMoveSuite) TearDownSuite() {
	for _, store := range []*Store{s.shardedDest, s.source, s.destination} {
		if store != nil {
			s.Require().NoError(store.Close())
		}
	}
}

func (s *DataMoveSuite) SetupTest() {
	if s.dirtyTracked {
		s.Require().NoError(testenv.CleanDirtyTables(s.ctx, s.source.GlobalDB().DB))
		s.Require().NoError(testenv.CleanDirtyTables(s.ctx, s.destination.GlobalDB().DB))
		if s.shardedDest != nil {
			s.Require().NoError(testenv.CleanDirtyTables(s.ctx, s.shardedDest.ShardDB().DB))
		}
		s.source.SetStreamPins(StreamPins{})
		s.destination.SetStreamPins(StreamPins{})
		if s.shardedDest != nil {
			s.shardedDest.SetStreamPins(StreamPins{})
		}
		return
	}
	tables := []string{"data_changes", "data_change_capture"}
	for _, table := range dataTables {
		tables = append(tables, table.name)
	}
	for _, store := range []*Store{s.source, s.destination} {
		_, err := store.GlobalDB().ExecContext(s.ctx, "TRUNCATE "+strings.Join(tables, ", ")+" CASCADE")
		s.Require().NoError(err)
		store.SetStreamPins(StreamPins{})
	}
}

// move copies everything a customer has to the other deployment, the way the replicate
// command does, and returns the cursor their changes carry on from.
func (s *DataMoveSuite) move(from, to string) int64 {
	return s.moveTo(s.destination, from, to)
}

// moveTo is move into the destination as the store given reads it.
func (s *DataMoveSuite) moveTo(destination *Store, from, to string) int64 {
	export := s.export(from)
	reservation, err := destination.ReserveImportedIDs(s.ctx)
	s.Require().NoError(err)
	for _, row := range export.rows {
		encoded, err := json.Marshal(row.row)
		s.Require().NoError(err)
		s.Require().NoError(reservation.Cover(s.ctx, row.table, encoded))
		s.Require().NoError(destination.ImportRow(s.ctx, to, row.table, encoded))
	}
	return export.cursor
}

// cachedDestination is the destination as a router with Redis reads it, where a row once
// served stays served until a write forgets it. Its customers need ids of their own, since
// Redis keeps what an earlier test cached.
func (s *DataMoveSuite) cachedDestination() *Store {
	address := os.Getenv(redisAddressVar)
	if address == "" {
		s.T().Skipf("%s not set: the cache is what this test reads", redisAddressVar)
	}
	store, err := OpenShards(Options{DSN: elsewhere(os.Getenv(DSNEnvVar), "moved"), Redis: Redis{Address: address}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(store.Close()) })
	return store
}

// replay applies to the destination given what changed at the source since a cursor.
func (s *DataMoveSuite) replay(destination *Store, from, to string, cursor int64) {
	changes, _, err := s.source.Changes(s.ctx, from, cursor, 100)
	s.Require().NoError(err)
	s.Require().NotEmpty(changes)
	s.Require().NoError(destination.ApplyChanges(s.ctx, to, changes))
}

// moveEdited is move with the rows of one table edited first, as a file the importer wrote
// itself would carry them.
func (s *DataMoveSuite) moveEdited(from, to, table string, edit func(map[string]any)) {
	reservation, err := s.destination.ReserveImportedIDs(s.ctx)
	s.Require().NoError(err)
	for _, row := range s.export(from).rows {
		if row.table == table {
			edit(row.row)
		}
		encoded, err := json.Marshal(row.row)
		s.Require().NoError(err)
		s.Require().NoError(reservation.Cover(s.ctx, row.table, encoded))
		s.Require().NoError(s.destination.ImportRow(s.ctx, to, row.table, encoded))
	}
}

type exported struct {
	cursor int64
	rows   []exportedRow
}

type exportedRow struct {
	table string
	row   map[string]any
}

func (e exported) of(table string) []map[string]any {
	var rows []map[string]any
	for _, row := range e.rows {
		if row.table == table {
			rows = append(rows, row.row)
		}
	}
	return rows
}

func (s *DataMoveSuite) export(customerID string) exported {
	return s.exportFrom(s.source, customerID)
}

func (s *DataMoveSuite) exportFrom(store *Store, customerID string) exported {
	var collected exported
	cursor, err := store.ExportCustomer(s.ctx, customerID, func(table string, row json.RawMessage) error {
		var decoded map[string]any
		if err := json.Unmarshal(row, &decoded); err != nil {
			return err
		}
		collected.rows = append(collected.rows, exportedRow{table: table, row: decoded})
		return nil
	})
	s.Require().NoError(err)
	collected.cursor = cursor
	return collected
}

// capture turns on change recording for a customer, which is what an export does.
func (s *DataMoveSuite) capture(customerID string) {
	s.Require().NoError(s.source.StartDataCapture(s.ctx, customerID, time.Hour, time.Second))
}

func (s *DataMoveSuite) TestExportCarriesOnlyTheCallersRows() {
	s.seedAgentConfig(s.source, "acme", "acme-agent")
	s.seedAgentConfig(s.source, "other", "other-agent")

	configs := s.export("acme").of("agent_configs")

	s.Require().Len(configs, 1)
	s.Equal("acme-agent", configs[0]["name"])
}

// A column named like a credential in a table an export carries is left out (isSecret), or is
// vouched for here as no credential. A new one fails until somebody decides which it is.
func (s *DataMoveSuite) TestEveryColumnNamedLikeASecretIsLeftOutOrVouchedFor() {
	looksSecret := regexp.MustCompile(`seal|secret|token|password`)
	notSecret := map[string]string{
		"token_endpoint":              "the OAuth server's URL",
		"credentials_kek_version":     "which key sealed the credentials",
		"password_kek_version":        "which key sealed the password",
		"bridge_password_kek_version": "which key sealed the password",
		"password_data_key_version":   "which data key sealed the password",
		"refresh_secret_expires_at":   "when the refresh secret stops working: vouched, since the secret is not moved",
	}
	for _, data := range dataTables {
		table := data.name
		shape, err := s.source.shapeOf(s.ctx, table)
		s.Require().NoError(err)
		for _, column := range shape.columns {
			counted := strings.HasSuffix(column, "_tokens") || strings.HasSuffix(column, "_tokens_total")
			if looksSecret.MatchString(column) && !isSecret(column) && notSecret[column] == "" && !counted {
				s.Failf("a column that looks secret is exported", "%s.%s", table, column)
			}
		}
	}
}

func (s *DataMoveSuite) TestAGuestsRefreshSecretDoesNotLeaveWithThem() {
	// It is what lets a guest come back as themselves; a moved guest is handed a new one.
	secret, hash, err := NewGuestSecret()
	s.Require().NoError(err)
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{
		ID: "guest-1", CustomerID: "acme", Name: "Alice", RefreshSecretHash: hash, RefreshFamilySecretHash: GuestSecretFamilyHash(secret),
	}))
	_, err = s.source.Users.RotateGuestSecret(s.ctx, "acme", "guest-1", secret, "next")
	s.Require().NoError(err)

	users := s.export("acme").of("users")
	s.Require().Len(users, 1)
	s.NotContains(users[0], "refresh_secret_hash", "a credential is not part of a customer's data")
	s.NotContains(users[0], "previous_refresh_secret_hash")
	s.NotContains(users[0], "refresh_family_secret_hash")
}

func (s *DataMoveSuite) TestAChangeToAGuestLeavesTheirRefreshSecretBehind() {
	// The change feed strips the columns isSecret names in its trigger, passed to it when attached.
	s.capture("acme")
	_, hash, err := NewGuestSecret()
	s.Require().NoError(err)
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "guest-1", CustomerID: "acme", Name: "Alice", RefreshSecretHash: hash}))
	next, _, err := NewGuestSecret()
	s.Require().NoError(err)
	s.Require().NoError(s.source.Users.SetGuestSecret(s.ctx, "acme", "guest-1", next))
	_, err = s.source.Users.RotateGuestSecret(s.ctx, "acme", "guest-1", next, "rotated")
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	recorded := 0
	for _, change := range changes {
		if change.Table != "users" {
			continue
		}
		recorded++
		// Matches previous_refresh_secret_hash too.
		s.NotContains(string(change.Payload), "refresh_secret_hash")
		s.NotContains(string(change.Payload), "refresh_family_secret_hash")
	}
	s.Equal(3, recorded, "the insert, the new secret and its rotation")
}

func (s *DataMoveSuite) TestImportingAGuestAgainLeavesTheExpiryOfTheSecretHandedOutHere() {
	// The source's expiry dates a secret that never moved: an old one, or one from a release
	// before the column, would lock the guest out of the secret this deployment handed them.
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "guest-1", CustomerID: "acme", Name: "Alice"}))
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE users SET refresh_secret_expires_at = now() - interval '1 day' WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	s.move("acme", "moved")
	given, err := s.destination.Users.GiveGuestSecret(s.ctx, "moved", "guest-1", "handed-out-here")
	s.Require().NoError(err)
	s.Require().True(given)

	s.move("acme", "moved")
	s.moveEdited("acme", "moved", "users", func(row map[string]any) { delete(row, "refresh_secret_expires_at") })

	_, err = s.destination.Users.RotateGuestSecret(s.ctx, "moved", "guest-1", "handed-out-here", "next")
	s.NoError(err)
}

func (s *DataMoveSuite) TestAGuestsRefreshSecretInAFileIsNotImported() {
	// A file the importer wrote could otherwise plant a secret it knows for a guest.
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "guest-1", CustomerID: "acme", Name: "Alice"}))

	s.moveEdited("acme", "moved", "users", func(row map[string]any) {
		row["refresh_secret_hash"] = "\\x" + hex.EncodeToString(GuestSecretHash("planted"))
	})

	var held []byte
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT refresh_secret_hash FROM users WHERE customer_id = 'moved' AND id = 'guest-1'").Scan(&held))
	s.Empty(held)
}

func (s *DataMoveSuite) TestAMoveKeepsWhoItsUsersAre() {
	// What the router recorded of a user is the customer's data: an account arrives an account,
	// and a claimed guest arrives claimed by the same account, so nobody else can claim it.
	s.Require().NoError(s.source.Users.RecordAccount(s.ctx, "acme", "alice"))
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "guest-1", CustomerID: "acme", Name: "Guest"}))
	_, err := s.source.Users.ClaimGuest(s.ctx, "acme", "guest-1", "alice")
	s.Require().NoError(err)

	s.move("acme", "moved")

	_, err = s.destination.Users.GetGuest(s.ctx, "moved", "alice")
	s.Error(err, "an account is nobody's guest to claim")
	guest, err := s.destination.Users.GetGuest(s.ctx, "moved", "guest-1")
	s.Require().NoError(err)
	s.Equal("alice", guest.ClaimedBy)
	_, err = s.destination.Users.ClaimGuest(s.ctx, "moved", "guest-1", "mallory")
	s.ErrorIs(err, ErrGuestClaimed)
}

// mintedOn is whether a guest of customerID's was minted by store's own router, and whether an
// import said another deployment's did.
func (s *DataMoveSuite) mintedOn(store *Store, customerID, id string) [2]bool {
	guest, err := store.Users.GetGuest(s.ctx, customerID, id)
	s.Require().NoError(err)
	return [2]bool{guest.Minted, guest.MintedElsewhere}
}

// moveBack is move the other way, from the destination to the source.
func (s *DataMoveSuite) moveBack(from, to string) {
	for _, row := range s.exportFrom(s.destination, from).of("users") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, to, "users", encoded))
	}
}

func (s *DataMoveSuite) TestAMoveKeepsWhichGuestsARouterMintedAsTheSourcesWord() {
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "minted", CustomerID: "acme"}))
	s.Require().NoError(s.source.Users.Seen(s.ctx, "acme", "signed", UserKindGuest))

	for range 2 {
		s.move("acme", "moved")
		s.Equal([2]bool{false, true}, s.mintedOn(s.destination, "moved", "minted"))
		s.Equal([2]bool{false, false}, s.mintedOn(s.destination, "moved", "signed"))
	}

	// Their own token, of no role, leaves the minted one a guest; the other is an account's.
	for _, id := range []string{"minted", "signed"} {
		s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", id, UserKindAuthenticated))
	}
	s.Equal(UserKindGuest, s.userKind(s.destination, "moved", "minted"))
	s.Equal(UserKindAuthenticated, s.userKind(s.destination, "moved", "signed"))
}

func (s *DataMoveSuite) TestAGuestMovedBackIsTheRoutersOwnWhereItWasMinted() {
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "minted", CustomerID: "acme"}))
	s.move("acme", "moved")

	s.moveBack("moved", "acme")
	s.Equal([2]bool{true, true}, s.mintedOn(s.source, "acme", "minted"))

	// Where its row is gone, it is back as one minted somewhere, however many moves ago.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM users WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	s.moveBack("moved", "acme")
	s.Equal([2]bool{false, true}, s.mintedOn(s.source, "acme", "minted"))
}

func (s *DataMoveSuite) TestAReplayedGuestKeepsThatARouterMintedIt() {
	s.capture("acme")
	cursor := s.move("acme", "moved")
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "minted", CustomerID: "acme"}))
	s.Require().NoError(s.source.Users.SetGuestProfile(s.ctx, "acme", "minted", "Alice", nil))

	for range 2 {
		s.replay(s.destination, "acme", "moved", cursor)
		s.Equal([2]bool{false, true}, s.mintedOn(s.destination, "moved", "minted"))
	}

	_, err := s.source.ForgetUserSettings(s.ctx, "acme", "minted", "deleted-user", &AuditEntry{
		CustomerID: "acme", ResourceType: AuditEndUser, ResourceID: "forgotten", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "tester"})
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)
	s.Zero(s.usersHeld(s.destination, "moved", "minted"))
}

// An export of a release that kept neither column says nothing of either, and the release before has minted alone.
func (s *DataMoveSuite) TestAGuestWhoseRowDoesNotSayItWasMintedArrivesAsNone() {
	s.Require().NoError(s.source.Users.InsertGuest(s.ctx, &User{ID: "minted", CustomerID: "acme"}))

	s.moveEdited("acme", "moved", "users", func(row map[string]any) {
		delete(row, "minted")
		delete(row, "minted_elsewhere")
	})
	s.Equal([2]bool{false, false}, s.mintedOn(s.destination, "moved", "minted"))
	s.moveEdited("acme", "moved", "users", func(row map[string]any) { row["minted"], row["minted_elsewhere"] = nil, nil })
	s.Equal([2]bool{false, false}, s.mintedOn(s.destination, "moved", "minted"))
	s.moveEdited("acme", "moved", "users", func(row map[string]any) { delete(row, "minted_elsewhere") })
	s.Equal([2]bool{false, true}, s.mintedOn(s.destination, "moved", "minted"))
}

// What a file says never takes from a guest minted here that it was.
func (s *DataMoveSuite) TestAGuestMintedHereStaysSoWhateverAFileSays() {
	s.Require().NoError(s.destination.Users.InsertGuest(s.ctx, &User{ID: "minted", CustomerID: "moved"}))
	s.Require().NoError(s.source.Users.Seen(s.ctx, "acme", "minted", UserKindGuest))

	s.move("acme", "moved")

	s.Equal([2]bool{true, false}, s.mintedOn(s.destination, "moved", "minted"))
	s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", "minted", UserKindAuthenticated))
	s.Equal(UserKindGuest, s.userKind(s.destination, "moved", "minted"))
}

func (s *DataMoveSuite) TestAMovedConnectionKeepsItsOwnerAndWhatItsConsentGranted() {
	// The owner is who reaches it, and the account is what a reconnect has to match.
	id := s.seedConnectorConnection(s.source, "acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_connections SET owner_type = ?, owner_id = 'bob', account_id = 'bob-at-acme',"+
			" granted_scopes = '[\"read\"]' WHERE id = ?", OwnerUser, id)
	s.Require().NoError(err)

	s.move("acme", "moved")

	listed, err := s.destination.ConnectorConnections.Select(s.ctx, "moved",
		ConnectionFilter{OwnerType: OwnerUser, OwnerID: "bob"})

	s.Require().NoError(err)
	s.Require().Len(listed, 1)
	s.Equal(id, listed[0].ID)
	s.Equal("bob-at-acme", listed[0].AccountID)
	s.Equal([]string{"read"}, listed[0].GrantedScopes)
}

func (s *DataMoveSuite) TestAMovedModeratorIsStillTheAppsModerator() {
	id := s.seedAgentConfig(s.source, "acme", "nora")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE agent_configs SET role = ? WHERE id = ?", RoleAgentModerator, id)
	s.Require().NoError(err)

	s.move("acme", "moved")

	moderator, err := s.destination.AgentConfigs.GetByRole(s.ctx, "moved", RoleAgentModerator)
	s.Require().NoError(err, "the chat worker finds the app's moderator by its role")
	s.Equal(id, moderator.ID)
}

func (s *DataMoveSuite) TestImportWritesTheRowsUnderTheImportingCustomer() {
	s.seedAgentConfig(s.source, "acme", "acme-agent")

	// The same rows arriving at a deployment where the app goes by another id.
	s.move("acme", "moved")

	configs := s.exportFrom(s.destination, "moved").of("agent_configs")
	s.Require().Len(configs, 1)
	s.Equal("acme-agent", configs[0]["name"])
	s.Equal("moved", configs[0]["customer_id"], "whose row it is comes from the credential, not the file")
}

// Defect: customer_activity left out of what a move carries, or carried under the app it came
// from. The apps are new ones: SetupTest empties only the tables a move carries.
func (s *DataMoveSuite) TestAMoveCarriesTheAppsActivityUnderTheImportingApp() {
	from, to := uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	s.Require().NoError(s.source.Activities.Add(s.ctx, []ActivityDelta{{
		OrganizationID: "org", AppID: from, Area: "agent_setup", Client: AuditSourceCLI,
		Day: at, Requests: 3, FirstAt: at, LastAt: at,
	}}))

	s.move(from, to)

	var requests int64
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT requests FROM customer_activity WHERE app_id = ? AND area = 'agent_setup'", to).Scan(&requests))
	s.Equal(int64(3), requests)
}

func (s *DataMoveSuite) TestImportingTwiceIsImportingOnce() {
	s.seedAgentConfig(s.source, "acme", "acme-agent")

	s.move("acme", "acme")
	s.move("acme", "acme")

	s.Len(s.exportFrom(s.destination, "acme").of("agent_configs"), 1)
}

func (s *DataMoveSuite) TestAnImportBringsLaterEditsAcross() {
	id := s.seedAgentConfig(s.source, "acme", "first-draft")
	s.move("acme", "acme")

	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE agent_configs SET name = ? WHERE id = ?", "second-draft", id)
	s.Require().NoError(err)
	s.move("acme", "acme")

	configs := s.exportFrom(s.destination, "acme").of("agent_configs")
	s.Require().Len(configs, 1)
	s.Equal("second-draft", configs[0]["name"])
}

func (s *DataMoveSuite) TestImportRefusesATableAnExportDoesNotCarry() {
	s.ErrorContains(s.destination.ImportRow(s.ctx, "acme", "api_keys", json.RawMessage(`{"id":"vak_live_x"}`)),
		`the table "api_keys" is not in an export`)
}

func (s *DataMoveSuite) TestChangesFollowWhatHappenedAfterTheExport() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "before")
	cursor := s.move("acme", "acme")

	s.seedAgentConfig(s.source, "acme", "after")

	changes, next, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Equal("agent_configs", changes[0].Table)
	s.Equal(ChangeInsert, changes[0].Op)
	s.Greater(next, cursor)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	s.Len(s.exportFrom(s.destination, "acme").of("agent_configs"), 2)
}

func (s *DataMoveSuite) TestNothingIsRecordedForACustomerThatIsNotMoving() {
	s.seedAgentConfig(s.source, "acme", "quiet")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)

	s.Require().NoError(err)
	s.Empty(changes, "a deployment nobody is leaving records nothing")
}

func (s *DataMoveSuite) TestChangesStopAtTheCustomerAskingForThem() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "other", "not-yours")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)

	s.Require().NoError(err)
	s.Empty(changes)
}

func (s *DataMoveSuite) TestAPageCursorNeverPassesTheCustomersOwnLastChange() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "greeter")
	_, ownCursor, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	s.seedAgentConfig(s.source, "other", "not-yours")

	_, cursor, err := s.source.Changes(s.ctx, "acme", 0, 100)

	s.Require().NoError(err)
	s.Equal(ownCursor, cursor)
}

func (s *DataMoveSuite) TestADeleteIsReplayedToo() {
	s.capture("acme")
	id := s.seedAgentConfig(s.source, "acme", "doomed")
	cursor := s.move("acme", "acme")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_configs WHERE id = ?", id)
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Equal(ChangeDelete, changes[0].Op)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	s.Empty(s.exportFrom(s.destination, "acme").of("agent_configs"))
}

// Defect: opt_outs left out of what a move carries, so whoever texted STOP is reached again.
func (s *DataMoveSuite) TestAMovedRecipientIsStillOptedOut() {
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550101", Channel: "sms", Source: "keyword"}))

	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550101", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
}

// Defect: a STOP or START at the source after the copy recorded no change, or replayed as
// something else.
func (s *DataMoveSuite) TestAStopAndAStartAfterTheCopyArriveThroughTheChanges() {
	s.capture("acme")
	cursor := s.move("acme", "moved")

	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550102", Channel: "sms", Source: "keyword"}))
	changes, cursor, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))
	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550102", "sms")
	s.Require().NoError(err)
	s.True(optedOut, "the STOP")

	s.Require().NoError(s.source.OptOuts.RevokeAll(s.ctx, "acme", "+12025550102", "sms"))
	changes, _, err = s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))
	optedOut, err = s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550102", "sms")
	s.Require().NoError(err)
	s.False(optedOut, "the START")
}

// Defect: the source's opt-out for a recipient already opted out here breaks the one-live-row
// index and fails the import, or replaces the one recorded here.
func (s *DataMoveSuite) TestAnImportOverALiveOptOutLeavesIt() {
	here := OptOut{CustomerID: "moved", Recipient: "+12025550103", Channel: "sms", Source: "keyword"}
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &here))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550103", Channel: "sms", Source: "api"}))

	s.move("acme", "moved")

	live, err := s.destination.OptOuts.Select(s.ctx, "moved", 10, nil)
	s.Require().NoError(err)
	s.Require().Len(live, 1)
	s.Equal(here.ID, live[0].ID)
	s.Equal("keyword", live[0].Source)
}

// Defect: a move wrote an opt-out the source stored as written as it came, and checked it
// against the opt-outs here as it came, so it neither matched the number dialled nor met the
// live one here for the same number.
func (s *DataMoveSuite) TestAMoveKeepsAnOptOutStoredAsWrittenInE164() {
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO opt_outs (id, customer_id, recipient, channel, source, created_at)
		VALUES (?, 'acme', '12025550106', 'sms', 'api', now()), (?, 'acme', '12025550107', 'sms', 'api', now())`, newID(), newID())
	s.Require().NoError(err)
	here := OptOut{CustomerID: "moved", Recipient: "+12025550107", Channel: "sms", Source: "keyword"}
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &here))

	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550106", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
	live, err := s.destination.OptOuts.Select(s.ctx, "moved", 10, nil)
	s.Require().NoError(err)
	recipients := map[string]string{}
	for _, optOut := range live {
		recipients[optOut.Recipient] = optOut.ID
	}
	s.Equal(map[string]string{"+12025550106": recipients["+12025550106"], "+12025550107": here.ID}, recipients)
}

// Defect: a second copy read the source's new live opt-out before the revoked one it replaced,
// so the import skipped it beside the old copy here, and the revoked row then lifted that copy.
func (s *DataMoveSuite) TestASecondCopyAfterAStartAndAStopKeepsTheRecipientOptedOut() {
	first := OptOut{CustomerID: "acme", Recipient: "+12025550105", Channel: "sms", Source: "keyword"}
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &first))
	s.move("acme", "moved")

	s.Require().NoError(s.source.OptOuts.RevokeAll(s.ctx, "acme", "+12025550105", "sms"))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550105", Channel: "sms", Source: "keyword"}))
	// Store the rows newest first: an export may meet them in any order the table holds them.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "CLUSTER opt_outs USING opt_outs_customer_idx")
	s.Require().NoError(err)
	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550105", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
}

// Defect: a START at the source, replayed here, lifts the opt-out recorded here for the same
// recipient.
func (s *DataMoveSuite) TestAnImportedRevokedOptOutDoesNotLiftOneRecordedHere() {
	here := OptOut{CustomerID: "moved", Recipient: "+12025550104", Channel: "sms", Source: "keyword"}
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &here))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550104", Channel: "sms", Source: "keyword"}))
	s.capture("acme")
	cursor := s.move("acme", "moved")

	s.Require().NoError(s.source.OptOuts.RevokeAll(s.ctx, "acme", "+12025550104", "sms"))
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NotEmpty(changes)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))

	live, err := s.destination.OptOuts.Select(s.ctx, "moved", 10, nil)
	s.Require().NoError(err)
	s.Require().Len(live, 1)
	s.Equal(here.ID, live[0].ID)
	s.Len(s.exportFrom(s.destination, "moved").of("opt_outs"), 2, "the revoked copy is kept beside it as history")
}

// Defect: a live opt-out here on another channel kept the source's one out.
func (s *DataMoveSuite) TestAnOptOutHereOnAnotherChannelDoesNotKeepOneOut() {
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "moved", Recipient: "+12025550107", Channel: "voice", Source: "keyword"}))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550107", Channel: "sms", Source: "keyword"}))

	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550107", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
}

// Defect: a live opt-out here for another recipient kept the source's one out.
func (s *DataMoveSuite) TestAnOptOutHereForAnotherRecipientDoesNotKeepOneOut() {
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "moved", Recipient: "+12025550108", Channel: "sms", Source: "keyword"}))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550109", Channel: "sms", Source: "keyword"}))

	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550109", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
}

// Defect: another app's live opt-out here for the same recipient kept the source's one out.
func (s *DataMoveSuite) TestAnotherAppsOptOutHereDoesNotKeepOneOut() {
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "other", Recipient: "+12025550110", Channel: "sms", Source: "keyword"}))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550110", Channel: "sms", Source: "keyword"}))

	s.move("acme", "moved")

	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550110", "sms")
	s.Require().NoError(err)
	s.True(optedOut)
}

// Defect: an imported row under the id of an opt-out recorded here, for another recipient or
// channel, moved that opt-out off what it was recorded for, or lifted it.
func (s *DataMoveSuite) TestAnImportedRowUnderTheIdOfAnOptOutHereLeavesItsRecipientOptedOut() {
	here := OptOut{CustomerID: "moved", Recipient: "+12025550111", Channel: "sms", Source: "keyword"}
	s.Require().NoError(s.destination.OptOuts.Insert(s.ctx, &here))
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550112", Channel: "sms", Source: "keyword"}))

	s.Require().NoError(s.importEdited("opt_outs", "moved", func(row map[string]any) { row["id"] = here.ID }))
	optedOut, err := s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550111", "sms")
	s.Require().NoError(err)
	s.True(optedOut, "a live row for another recipient")

	s.Require().NoError(s.importEdited("opt_outs", "moved", func(row map[string]any) {
		row["id"] = here.ID
		row["recipient"] = here.Recipient
		row["channel"] = "voice"
		row["revoked_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}))
	optedOut, err = s.destination.OptOuts.OptedOut(s.ctx, "moved", "+12025550111", "sms")
	s.Require().NoError(err)
	s.True(optedOut, "a revoked row for another channel")
}

// Defect: an imported opt-out that names no recipient was stored, one the API refuses.
func (s *DataMoveSuite) TestAnImportedOptOutWithoutARecipientIsRefused() {
	s.Require().NoError(s.source.OptOuts.Insert(s.ctx, &OptOut{CustomerID: "acme", Recipient: "+12025550106", Channel: "sms", Source: "keyword"}))

	err := s.importEdited("opt_outs", "moved", func(row map[string]any) { row["recipient"] = "" })

	s.ErrorContains(err, "recipient")
	s.Empty(s.exportFrom(s.destination, "moved").of("opt_outs"))
}

// The columns a move copies are read from the catalog, so the bindings come with the
// config without being named anywhere.
func (s *DataMoveSuite) TestAConfigsBindingsMoveWithIt() {
	config := &AgentConfig{CustomerID: "acme", Name: "bound", Connectors: []ConnectorBinding{{
		// Per session: a fixed binding needs a live connection of the source's to be stored.
		Name: "crm", ConnectorID: "slack", Connection: ConnectionBinding{Type: "session"},
		Tools: []ToolGrant{{Name: "search", SchemaDigest: strings.Repeat("a", 64)}}, Required: true,
	}}}
	s.Require().NoError(s.source.AgentConfigs.Insert(s.ctx, config))

	s.move("acme", "moved")

	moved, err := s.destination.AgentConfigs.Get(s.ctx, "moved", config.ID)
	s.Require().NoError(err)
	s.Equal(config.Connectors, moved.Connectors)
}

func (s *DataMoveSuite) TestAnImportCannotOverwriteAnotherCustomersRow() {
	id := s.seedAgentConfig(s.source, "acme", "mine")
	// The destination already holds a row with that id, belonging to somebody else.
	// Primary keys come across as they are, so an import naming an id it has no business
	// with is the shape of the attack.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES (?, ?, ?, ?)",
		id, "resident", "theirs", "be brief")
	s.Require().NoError(err)
	row, err := json.Marshal(s.export("acme").of("agent_configs")[0])
	s.Require().NoError(err)

	err = s.destination.ImportRow(s.ctx, "intruder", "agent_configs", row)

	s.ErrorIs(err, ErrAnotherCustomersRow)
	s.ErrorIs(err, ErrInvalidImport, "the export's to correct, not the router's failure")
	s.EqualError(err, `store: the row with the key {"id":"`+id+`"} in the table "agent_configs" cannot be imported: `+
		"another customer has a row with this key here")
	var name, owner string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT name, customer_id FROM agent_configs WHERE id = ?", id).Scan(&name, &owner))
	s.Equal("theirs", name)
	s.Equal("resident", owner)
}

// Defect: a row from a release before error codes, with an error and no error_code, refused, or
// read back with a code it never had.
func (s *DataMoveSuite) TestAnImportedRowWithoutAnErrorCodeKeepsNone() {
	page := KnowledgeURL{CustomerID: "acme", Namespace: "docs", URL: "https://acme.example/faq", RefreshHours: 24}
	s.Require().NoError(s.source.KnowledgeURLs.Insert(s.ctx, &page))
	exported := s.export("acme").of("knowledge_urls")[0]
	delete(exported, "error_code")
	exported["state"], exported["error"] = KnowledgeURLFailed, "urls: the page could not be read"
	row, err := json.Marshal(exported)
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "knowledge_urls", row))

	imported, err := s.destination.KnowledgeURLs.Get(s.ctx, "acme", page.ID)
	s.Require().NoError(err)
	s.Equal("urls: the page could not be read", imported.Error)
	s.Empty(imported.ErrorCode)
}

// A refused import reads the row it would replace only among the importer's own rows: another
// customer's row of that id is not forgotten under the importer's cached names.
func (s *DataMoveSuite) TestAnImportOverAnotherCustomersIdKeepsTheImportersCachedConfig() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.seedAgentConfig(s.source, "acme", "greeter")
	s.moveTo(destination, "acme", app)
	_, err := destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.Require().NoError(err)
	theirs := newID()
	_, err = destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES (?, ?, 'greeter', 'be brief')",
		theirs, "resident-"+newID())
	s.Require().NoError(err)
	imported := s.export("acme").of("agent_configs")[0]
	imported["id"], imported["name"] = theirs, "other"
	row, err := json.Marshal(imported)
	s.Require().NoError(err)

	err = destination.ImportRow(s.ctx, app, "agent_configs", row)

	s.Require().ErrorIs(err, ErrAnotherCustomersRow)
	// Only the cache can still serve it once its row is gone.
	_, err = destination.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_configs WHERE customer_id = ?", app)
	s.Require().NoError(err)
	_, err = destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.NoError(err, "the importer's own config is still served from the cache")
}

// cachedRow must carry every column cachedKeys reads, so a write that reads
// back only cachedRow forgets the same keys as one that reads the whole row.
func (s *DataMoveSuite) TestTheCachedPartOfARowNamesTheSameKeysAsTheWholeRow() {
	customer := "part-" + newID()
	config := s.seedAgentConfig(s.source, customer, "greeter")
	s.seedVoice(s.source, customer, "narrator")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO router_configs (id, customer_id, name) VALUES (?, ?, 'fast')", newID(), customer)
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO skills (id, customer_id, config_id, name, description, instructions) VALUES (?, ?, ?, 'greet', 'greets', 'wave')",
		newID(), customer, config)
	s.Require().NoError(err)
	for _, table := range []string{"agent_configs", "router_configs", "skills", "voices"} {
		var part, whole []byte
		s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx, fmt.Sprintf(
			"SELECT %s, to_jsonb(t) FROM %s AS t WHERE t.customer_id = ?", cachedRow(table, "t"), table), customer).Scan(&part, &whole))
		s.Equal(cachedKeys(customer, table, whole), cachedKeys(customer, table, part), table)
	}
}

// A voice with a binding names the binding's key in the cached part of its row, so a
// write that forgets the cached keys of a voice forgets its binding too.
func (s *DataMoveSuite) TestTheCachedPartOfAVoiceNamesItsBindings() {
	customer := "part-" + newID()
	voice := s.seedVoice(s.source, customer, "narrator")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO voice_bindings (id, voice_id, provider, external_id, state) VALUES (?, ?, 'elevenlabs', 'x', 'ready')",
		newID(), voice)
	s.Require().NoError(err)
	var part []byte
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx, fmt.Sprintf(
		"SELECT %s FROM voices AS t WHERE t.id = ?", cachedRow("voices", "t")), voice).Scan(&part))
	s.Contains(cachedKeys(customer, "voices", part), voiceBindingKey(customer, voice, "elevenlabs"))
}

func (s *DataMoveSuite) TestARefusedRowIsNamedByEveryColumnOfItsKey() {
	session := AgentSession{ID: "session-1", CustomerID: "acme", State: SessionClosed}
	s.Require().NoError(session.Validate())
	s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &session))
	s.Require().NoError(s.source.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
		SessionID: "session-1", OriginalMessageID: "message-1", CustomerID: "acme", SwitchID: "switch-1"}}))
	refused := 0
	for _, row := range s.export("acme").rows {
		encoded, err := json.Marshal(row.row)
		s.Require().NoError(err)
		if row.table != "agent_branch_messages" {
			s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", row.table, encoded))
			continue
		}
		s.Require().NoError(s.destination.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
			SessionID: "session-1", OriginalMessageID: "message-1", CustomerID: "resident", SwitchID: "theirs"}}))

		err = s.destination.ImportRow(s.ctx, "moved", row.table, encoded)

		s.Require().ErrorIs(err, ErrAnotherCustomersRow)
		s.ErrorContains(err, `the row with the key {"original_message_id":"message-1","session_id":"session-1"} in the table "agent_branch_messages"`)
		refused++
	}
	s.Equal(1, refused)
}

func (s *DataMoveSuite) TestAReplayedChangeCannotDeleteAnotherCustomersRow() {
	s.capture("acme")
	id := s.seedAgentConfig(s.source, "acme", "mine")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_configs WHERE id = ?", id)
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)

	_, err = s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES (?, ?, ?, ?)",
		id, "resident", "theirs", "be brief")
	s.Require().NoError(err)

	err = s.destination.ApplyChanges(s.ctx, "intruder", changes)
	s.ErrorIs(err, ErrAnotherCustomersRow, "the insert is refused")
	s.ErrorContains(err, `the row with the key {"id":"`+id+`"} in the table "agent_configs"`)
	deletes := slices.DeleteFunc(changes, func(change DataChange) bool { return change.Op != ChangeDelete })
	s.Require().NotEmpty(deletes)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "intruder", deletes))

	var count int
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM agent_configs WHERE id = ?", id).Scan(&count))
	s.Equal(1, count)
}

func (s *DataMoveSuite) TestAnExpiredCursorSaysToExportAgain() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	_, cursor, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM data_changes")
	s.Require().NoError(err)
	s.seedAgentConfig(s.source, "acme", "two")

	_, _, err = s.source.Changes(s.ctx, "acme", cursor-1, 100)
	s.ErrorIs(err, ErrChangesExpired)
}

// The numbers are shared by every customer, so the ones between an export's cursor and the
// customer's first change after it can be another customer's.
func (s *DataMoveSuite) TestTheFirstChangeAfterAnExportIsAnsweredWhenOthersChangedInBetween() {
	s.capture("other")
	s.seedAgentConfig(s.source, "other", "before")
	s.capture("acme")
	cursor := s.export("acme").cursor
	s.seedAgentConfig(s.source, "other", "between")
	first := s.seedAgentConfig(s.source, "acme", "first")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), first)
}

func (s *DataMoveSuite) TestACursorWhoseNextChangeWasPrunedSaysToExportAgain() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	cursor := s.export("acme").cursor
	s.seedAgentConfig(s.source, "acme", "lost")
	s.age()
	s.seedAgentConfig(s.source, "acme", "kept")
	s.prune()

	_, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

func (s *DataMoveSuite) TestACursorRightBeforeTheOldestChangeKeptIsAnswered() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	cursor := s.export("acme").cursor
	s.age()
	next := s.seedAgentConfig(s.source, "acme", "next")
	s.prune()

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// lapse lets a customer's capture expire, as it does when nobody reads their changes for longer
// than the retention.
func (s *DataMoveSuite) lapse(customerID string) {
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE data_change_capture SET expires_at = now() - interval '1 minute' WHERE customer_id = ?", customerID)
	s.Require().NoError(err)
}

// Nothing is recorded while a capture is off, so a cursor from before it lapsed is refused once
// the recording starts again, whatever was recorded after the start.
func (s *DataMoveSuite) TestACursorFromBeforeTheCaptureLapsedSaysToExportAgain() {
	cases := []struct {
		name string
		// between runs while the capture is off, after acme's write there.
		between func()
		// since runs after the capture is started again.
		since func()
	}{
		{name: "nothing recorded since", between: func() {}, since: func() {}},
		{name: "a change recorded since", between: func() {},
			since: func() { s.seedAgentConfig(s.source, "acme", "after") }},
		{name: "a prune while it was off", since: func() {}, between: func() {
			_, err := s.source.PruneDataChanges(s.ctx, 7*24*time.Hour)
			s.Require().NoError(err)
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.SetupTest()
			s.capture("acme")
			s.seedAgentConfig(s.source, "acme", "followed")
			_, cursor, err := s.source.Changes(s.ctx, "acme", s.export("acme").cursor, 100)
			s.Require().NoError(err)
			s.lapse("acme")
			s.seedAgentConfig(s.source, "acme", "written while nothing was recorded")
			c.between()
			s.capture("acme")
			c.since()

			for _, after := range []int64{0, cursor} {
				_, _, err = s.source.Changes(s.ctx, "acme", after, 100)
				s.ErrorIs(err, ErrChangesExpired, "after %d", after)
			}
		})
	}
}

// A follower reading within the retention pushes the capture out, which is no lapse: it is
// answered every change since its cursor, as before.
func (s *DataMoveSuite) TestACursorFollowedWithinTheRetentionIsAnsweredEveryChange() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	first := s.seedAgentConfig(s.source, "acme", "first")
	s.capture("acme")
	second := s.seedAgentConfig(s.source, "acme", "second")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 2)
	s.Contains(string(changes[0].Key), first)
	s.Contains(string(changes[1].Key), second)
}

// A capture renewed in the last moments before it expires may have missed a write whose trigger
// ran after the expiry and before the renewal committed, so it counts as lapsed.
func (s *DataMoveSuite) TestACaptureRenewedJustBeforeItExpiresCountsAsLapsed() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE data_change_capture SET expires_at = now() + interval '1 second' WHERE customer_id = ?", "acme")
	s.Require().NoError(err)
	s.capture("acme")

	_, _, err = s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

// One customer's lapse does not touch another's follower.
func (s *DataMoveSuite) TestAnotherCustomersLapseLeavesAFollowerAlone() {
	s.capture("other")
	s.capture("acme")
	cursor := s.export("acme").cursor
	s.lapse("other")
	s.capture("other")
	seeded := s.seedAgentConfig(s.source, "acme", "after")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), seeded)
}

// An export after a lapse carries on from where the recording started again, even with no change
// kept at that number and the number after it rolled back.
func (s *DataMoveSuite) TestAnExportAfterALapseIsFollowedFromItsCursor() {
	s.capture("other")
	s.capture("acme")
	stale := s.export("acme").cursor
	s.seedAgentConfig(s.source, "acme", "followed")
	s.lapse("acme")
	lost := s.seedAgentConfig(s.source, "acme", "written while nothing was recorded")
	s.age()
	s.prune()
	s.capture("acme")
	_, _, err := s.source.Changes(s.ctx, "acme", stale, 100)
	s.Require().ErrorIs(err, ErrChangesExpired)

	exported := s.export("acme")
	rolledBack := s.begin()
	s.writeIn(rolledBack, "other", "rolled back")
	s.Require().NoError(rolledBack.Rollback())
	next := s.seedAgentConfig(s.source, "acme", "next")
	changes, _, err := s.source.Changes(s.ctx, "acme", exported.cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
	var ids []any
	for _, row := range exported.of("agent_configs") {
		ids = append(ids, row["id"])
	}
	s.Contains(ids, lost, "the write made while nothing was recorded is in the new export")
}

// exportAtRestart starts a customer's recording again after it lapsed and exports them, with
// nothing recorded since: the cursor is the number the recording started again from.
func (s *DataMoveSuite) exportAtRestart(customerID string) int64 {
	s.capture(customerID)
	s.lapse(customerID)
	s.capture(customerID)
	cursor := s.export(customerID).cursor
	var since int64
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT recorded_since FROM data_change_capture WHERE customer_id = ?", customerID).Scan(&since))
	s.Require().Positive(since)
	s.Require().Equal(since, cursor)
	return cursor
}

// A follower with nothing to read after the restart stays at its cursor while its reads keep
// the capture on. A change recorded after it that aged out and was pruned is refused, not
// skipped.
func (s *DataMoveSuite) TestAFollowerAtTheRestartWhoseNextChangeWasPrunedSaysToExportAgain() {
	cursor := s.exportAtRestart("acme")
	s.seedAgentConfig(s.source, "acme", "lost")
	s.age()
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "kept")
	s.prune()

	_, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

// A follower whose every change after its cursor was pruned has none of its own kept, as a
// quiet one has, and is refused all the same.
func (s *DataMoveSuite) TestAFollowerWhoseEveryChangeSinceWasPrunedSaysToExportAgain() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "one")
	cursor := s.export("acme").cursor
	s.seedAgentConfig(s.source, "acme", "lost")
	s.age()
	s.prune()
	s.seedAgentConfig(s.source, "other", "later")

	_, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

// A number rolled back after the restart and another customer's changes pruned after it leave
// the same gap after the cursor as a pruned change, but the follower lost nothing.
func (s *DataMoveSuite) TestAFollowerAtTheRestartIsAnsweredPastNumbersThatWereNeverItsChanges() {
	s.capture("other")
	cursor := s.exportAtRestart("acme")
	rolledBack := s.begin()
	s.writeIn(rolledBack, "acme", "rolled back")
	s.Require().NoError(rolledBack.Rollback())
	s.seedAgentConfig(s.source, "other", "aged out")
	s.age()
	s.capture("acme")
	next := s.seedAgentConfig(s.source, "acme", "next")
	s.prune()

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// An export reads the rows its customer's pruned changes left behind, so the first read after it
// is answered even with none of their changes kept and no other number below its cursor.
func (s *DataMoveSuite) TestTheFirstReadAfterAnExportIsAnsweredWhenEveryChangeWasPruned() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	s.age()
	s.prune()
	cursor := s.export("acme").cursor
	next := s.seedAgentConfig(s.source, "acme", "next")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// An export after a prune carries on from the last change of theirs pruned. Another customer's
// change pruned right after it leaves a gap there, but the first read lost nothing.
func (s *DataMoveSuite) TestTheFirstReadAfterAnExportIsAnsweredPastAnotherCustomersPrunedChange() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "one")
	s.seedAgentConfig(s.source, "other", "aged out")
	s.age()
	s.prune()
	cursor := s.export("acme").cursor
	next := s.seedAgentConfig(s.source, "acme", "next")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// A number rolled back right after an export's cursor at the last change of theirs pruned leaves
// a gap there, but the first read lost nothing.
func (s *DataMoveSuite) TestTheFirstReadAfterAnExportIsAnsweredPastANumberRolledBack() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	s.age()
	s.prune()
	cursor := s.export("acme").cursor
	rolledBack := s.begin()
	s.writeIn(rolledBack, "acme", "rolled back")
	s.Require().NoError(rolledBack.Rollback())
	next := s.seedAgentConfig(s.source, "acme", "next")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// A follower that read its customer's change stays at it while the customer is quiet. That
// change and another customer's after it age out and are pruned; the follower lost nothing and is
// answered the customer's next change.
func (s *DataMoveSuite) TestAFollowerWhoseOwnReadChangeWasPrunedIsAnsweredTheNextOne() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "one")
	_, cursor := s.follow("acme", 0)
	s.seedAgentConfig(s.source, "other", "aged out")
	s.age()
	s.prune()
	next := s.seedAgentConfig(s.source, "acme", "next")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Contains(string(changes[0].Key), next)
}

// The same follower, with a change of its customer's after its cursor pruned too, lost it and is
// refused.
func (s *DataMoveSuite) TestAFollowerWhoseUnreadChangeWasPrunedSaysToExportAgain() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "one")
	_, cursor := s.follow("acme", 0)
	s.seedAgentConfig(s.source, "acme", "lost")
	s.seedAgentConfig(s.source, "other", "aged out")
	s.age()
	s.prune()
	s.seedAgentConfig(s.source, "acme", "next")

	_, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

// Every replica prunes, and of two prunes running at once the one that dropped the lower numbers
// can commit last: the highest number noted stays.
func (s *DataMoveSuite) TestAPruneCommittingAfterOneThatDroppedHigherNumbersKeepsTheirs() {
	s.capture("acme")
	s.ageChange(s.seedAgentConfig(s.source, "acme", "aged out"))
	_, cursor := s.follow("acme", 0)
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE data_change_capture SET pruned_through = ? WHERE customer_id = 'acme'", cursor+10)
	s.Require().NoError(err)
	s.prune()

	_, _, err = s.source.Changes(s.ctx, "acme", cursor, 100)

	s.ErrorIs(err, ErrChangesExpired)
}

// afterQuery runs a function once, after the first query mentioning a phrase.
type afterQuery struct {
	mu     sync.Mutex
	phrase string
	run    func()
}

func (*afterQuery) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (a *afterQuery) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	a.mu.Lock()
	run := a.run
	if run != nil && strings.Contains(event.Query, a.phrase) {
		a.run = nil
	} else {
		run = nil
	}
	a.mu.Unlock()
	if run != nil {
		run()
	}
}

// disarm stops the hook from running again, so it cannot fire in a later test.
func (a *afterQuery) disarm() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.run = nil
}

// A prune between the read of what is kept and the read of the rows drops the rows right
// after a cursor. Read apart, the rows start above them and the follower jumps over them
// with no refusal; read in one snapshot, it is handed them.
func (s *DataMoveSuite) TestAPruneBetweenTheTwoReadsOfAFeedDoesNotLoseRowsAfterTheCursor() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "one")
	cursor := s.export("acme").cursor
	first := s.seedAgentConfig(s.source, "acme", "first after the cursor")
	second := s.seedAgentConfig(s.source, "acme", "second after the cursor")
	s.age()
	young := s.seedAgentConfig(s.source, "acme", "young")
	hook := &afterQuery{phrase: "MIN(seq) FROM data_changes", run: func() {
		removed, err := s.source.PruneDataChanges(s.ctx, 7*24*time.Hour)
		s.NoError(err)
		s.Positive(removed)
	}}
	s.source.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(hook.disarm)

	changes, next, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(changes, 3)
	s.Contains(string(changes[0].Key), first)
	s.Contains(string(changes[1].Key), second)
	s.Contains(string(changes[2].Key), young)
	s.Equal(changes[2].Seq, next)
}

// A customer with nothing kept may have had nothing to record: a follower waiting out a quiet
// spell longer than the retention gets an empty page, as it did before the numbers were read
// across customers.
func (s *DataMoveSuite) TestAQuietCustomerWhoseCursorAgedOutIsNotRefused() {
	s.capture("acme")
	s.capture("other")
	s.seedAgentConfig(s.source, "acme", "one")
	cursor := s.export("acme").cursor
	s.seedAgentConfig(s.source, "other", "aged out too")
	s.age()
	s.prune()
	s.seedAgentConfig(s.source, "other", "later")

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Empty(changes)
}

// age makes every change recorded so far older than the retention prune keeps.
func (s *DataMoveSuite) age() {
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_changes SET at = now() - interval '30 days'")
	s.Require().NoError(err)
}

func (s *DataMoveSuite) prune() {
	removed, err := s.source.PruneDataChanges(s.ctx, 7*24*time.Hour)
	s.Require().NoError(err)
	s.Require().Positive(removed)
}

func (s *DataMoveSuite) TestPruningDropsWhatNobodyCanResumeFrom() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "old")
	s.seedAgentConfig(s.source, "acme", "older")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_changes SET at = now() - interval '30 days'")
	s.Require().NoError(err)

	removed, err := s.source.PruneDataChanges(s.ctx, 7*24*time.Hour)

	s.Require().NoError(err)
	s.Equal(int64(2), removed)
}

// A change is numbered when it is written and seen when its transaction commits, so a
// transaction that started later can hold a lower number than one that already committed.
func (s *DataMoveSuite) TestAChangeOfATransactionThatCommitsLateIsNotSteppedOver() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	older := s.begin()
	first := s.writeIn(older, "acme", "older, first")
	newer := s.begin()
	late := s.writeIn(newer, "acme", "newer, in flight")
	second := s.writeIn(older, "acme", "older, second")
	s.Require().NoError(older.Commit())

	handed, cursor := s.follow("acme", cursor)
	s.Equal([]string{first}, handed, "nothing past the change still in flight")

	s.Require().NoError(newer.Commit())
	rest, _ := s.follow("acme", cursor)
	s.Equal([]string{late, second}, rest)
}

// With every change up to the cursor pruned, nothing older is kept, so the number in flight
// right after the cursor is the only gap.
func (s *DataMoveSuite) TestAChangeInFlightRightAfterTheCursorDoesNotExpireIt() {
	s.capture("acme")
	s.ageChange(s.seedAgentConfig(s.source, "acme", "aged out"))
	_, cursor := s.follow("acme", 0)
	s.prune()
	inFlight := s.begin()
	late := s.writeIn(inFlight, "acme", "in flight")
	committed := s.seedAgentConfig(s.source, "acme", "committed")

	handed, next := s.follow("acme", cursor)
	s.Empty(handed)
	s.Require().NoError(inFlight.Commit())
	rest, _ := s.follow("acme", next)

	s.Equal([]string{late, committed}, rest)
}

// A number handed out and rolled back is never a change. Right after an export onto a
// table with no change kept, it is not one pruned either.
func (s *DataMoveSuite) TestANumberRolledBackRightAfterAnExportCursorIsNotAPrunedChange() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "SELECT setval('data_changes_seq_seq', 1000, true)")
	s.Require().NoError(err)
	cursor := s.export("acme").cursor
	rolledBack := s.begin()
	s.writeIn(rolledBack, "acme", "rolled back")
	s.Require().NoError(rolledBack.Rollback())
	committed := s.seedAgentConfig(s.source, "acme", "committed")

	handed, _ := s.follow("acme", cursor)

	s.Equal([]string{committed}, handed)
}

// The lock naming a number is keyed by its two 32-bit halves, so a number whose low half
// has the sign bit set, or whose high half is not 0, is held back as well as a small one.
func (s *DataMoveSuite) TestAChangeInFlightIsHeldBackWhateverTheHalvesOfItsNumber() {
	s.capture("acme")
	for _, start := range []int64{1<<31 + 5, 1<<32 + 3, 1<<32 + 1<<31 + 7} {
		_, err := s.source.GlobalDB().ExecContext(s.ctx, "SELECT setval('data_changes_seq_seq', ?, true)", start)
		s.Require().NoError(err)
		cursor := s.export("acme").cursor
		older := s.begin()
		first := s.writeIn(older, "acme", fmt.Sprintf("older, first, from %d", start))
		newer := s.begin()
		late := s.writeIn(newer, "acme", fmt.Sprintf("newer, in flight, from %d", start))
		second := s.writeIn(older, "acme", fmt.Sprintf("older, second, from %d", start))
		s.Require().NoError(older.Commit())

		handed, next := s.follow("acme", cursor)
		s.Equal([]string{first}, handed, "numbers from %d", start)

		s.Require().NoError(newer.Commit())
		rest, _ := s.follow("acme", next)
		s.Equal([]string{late, second}, rest, "numbers from %d", start)
	}
}

func (s *DataMoveSuite) TestAQuietFeedHandsOutEveryChangeUpToTheNewest() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	want := []string{
		s.seedAgentConfig(s.source, "acme", "one"),
		s.seedAgentConfig(s.source, "acme", "two"),
		s.seedAgentConfig(s.source, "acme", "three"),
	}
	var newest int64
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx, "SELECT MAX(seq) FROM data_changes").Scan(&newest))

	handed, next := s.follow("acme", cursor)

	s.Equal(want, handed)
	s.Equal(newest, next)
	s.Equal(newest, s.export("acme").cursor)
}

// The numbers are shared by every customer, so another customer's change in flight holds
// this customer's feed back too, whichever of them commits first.
func (s *DataMoveSuite) TestChangesInFlightForSeveralCustomersHoldEveryFeedBack() {
	s.capture("acme")
	s.capture("other")
	start := s.export("acme").cursor
	older := s.begin()
	first := s.writeIn(older, "acme", "older, first")
	acme := s.begin()
	acmeLate := s.writeIn(acme, "acme", "acme, in flight")
	second := s.writeIn(older, "acme", "older, second")
	other := s.begin()
	otherLate := s.writeIn(other, "other", "other, in flight")
	third := s.writeIn(older, "acme", "older, third")
	s.Require().NoError(older.Commit())

	handed, acmeCursor := s.follow("acme", start)
	s.Equal([]string{first}, handed)
	theirs, otherCursor := s.follow("other", start)
	s.Empty(theirs)

	s.Require().NoError(other.Commit())
	handed, acmeCursor = s.follow("acme", acmeCursor)
	s.Empty(handed, "acme's own change is still in flight")
	theirs, otherCursor = s.follow("other", otherCursor)
	s.Empty(theirs, "acme's change in flight holds a lower number")

	s.Require().NoError(acme.Commit())
	handed, _ = s.follow("acme", acmeCursor)
	s.Equal([]string{acmeLate, second, third}, handed)
	theirs, _ = s.follow("other", otherCursor)
	s.Equal([]string{otherLate}, theirs)
}

func (s *DataMoveSuite) TestAnOpenTransactionThatRecordsNothingDoesNotHoldTheFeedBack() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	s.writeIn(s.begin(), "not-moving", "open")
	committed := s.seedAgentConfig(s.source, "acme", "committed")

	handed, _ := s.follow("acme", cursor)

	s.Equal([]string{committed}, handed)
}

func (s *DataMoveSuite) TestAChangeInFlightInAnotherDatabaseDoesNotHoldTheFeedBack() {
	s.capture("acme")
	cursor := s.export("acme").cursor
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	elsewhere, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = elsewhere.Rollback() })
	_, err = elsewhere.ExecContext(s.ctx, "SELECT setval('data_changes_seq_seq', 1, false)")
	s.Require().NoError(err)
	s.writeIn(elsewhere, "acme", "in flight in the other database")
	committed := s.seedAgentConfig(s.source, "acme", "committed")

	handed, _ := s.follow("acme", cursor)

	s.Equal([]string{committed}, handed)
}

func (s *DataMoveSuite) TestAnExportCursorStaysBelowAChangeInFlight() {
	s.capture("acme")
	// A sequence that has handed out nothing yet holds the first number it will hand out.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "SELECT setval('data_changes_seq_seq', 1, false)")
	s.Require().NoError(err)
	inFlight := s.begin()
	late := s.writeIn(inFlight, "acme", "in flight")
	s.seedAgentConfig(s.source, "acme", "committed")

	cursor := s.export("acme").cursor
	s.Require().NoError(inFlight.Commit())
	handed, _ := s.follow("acme", cursor)

	s.Contains(handed, late)
}

// A transaction that started earlier and wrote later records an older time under a higher
// number: pruning by time alone drops it and keeps the lower one, and a cursor between them
// would carry on past the gap.
func (s *DataMoveSuite) TestPruningKeepsAChangeNumberedAboveOneStillKept() {
	s.capture("acme")
	old := s.seedAgentConfig(s.source, "acme", "aged out")
	s.seedAgentConfig(s.source, "acme", "young")
	late := s.seedAgentConfig(s.source, "acme", "started earlier")
	_, cursor, err := s.source.Changes(s.ctx, "acme", 0, 2)
	s.Require().NoError(err)
	s.ageChange(old)
	s.ageChange(late)
	s.prune()

	handed, _ := s.follow("acme", cursor)

	s.Equal([]string{late}, handed)
}

func (s *DataMoveSuite) TestPruningKeepsWhatIsNumberedAboveAChangeInFlight() {
	s.capture("acme")
	s.ageChange(s.seedAgentConfig(s.source, "acme", "aged out"))
	_, cursor := s.follow("acme", 0)
	inFlight := s.begin()
	held := s.writeIn(inFlight, "acme", "in flight")
	after := s.seedAgentConfig(s.source, "acme", "committed above it")
	s.ageChange(after)
	s.prune()
	s.Require().NoError(inFlight.Commit())

	handed, _ := s.follow("acme", cursor)

	s.Equal([]string{held, after}, handed)
}

// A write whose trigger looked before the capture committed recorded nothing, and an export
// read while it is open misses it too, so the wait holds it until it ends.
func (s *DataMoveSuite) TestWaitingForOpenWritesHoldsAWriteFromBeforeTheCaptureStarted() {
	before := s.begin()
	id := s.writeIn(before, "acme", "straddles the capture start")
	s.capture("acme")

	started := time.Now()
	s.ErrorIs(s.source.WaitForOpenWrites(s.ctx, 50*time.Millisecond), ErrWritesOpen)
	s.Less(time.Since(started), 5*time.Second, "it gives up once its bound is past")

	waited := make(chan error, 1)
	go func() { waited <- s.source.WaitForOpenWrites(s.ctx, time.Minute) }()
	s.Never(func() bool { return len(waited) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the wait returned while the write was open")
	s.Require().NoError(before.Commit())
	s.Require().NoError(<-waited)
	exported := s.export("acme")
	handed, _ := s.follow("acme", exported.cursor)
	s.True(slices.ContainsFunc(exported.of("agent_configs"), func(row map[string]any) bool { return row["id"] == id }) ||
		slices.Contains(handed, id), "the write is in neither the export nor the changes")
}

// The wait is for the writes open when it started. One that opens later sees the capture, so it
// records its own change, and waiting for it would make a busy database refuse every export.
func (s *DataMoveSuite) TestWaitingForOpenWritesIgnoresAWriteOpenedAfterItStarted() {
	first := s.begin()
	s.writeIn(first, "acme", "open before the wait")
	s.capture("acme")

	waited := make(chan error, 1)
	go func() { waited <- s.source.WaitForOpenWrites(s.ctx, time.Minute) }()
	s.Never(func() bool { return len(waited) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the wait returned while the first write was open")

	later := s.begin()
	s.writeIn(later, "acme", "opened after the wait started")
	s.Require().NoError(first.Commit())

	select {
	case err := <-waited:
		s.NoError(err)
	case <-time.After(10 * time.Second):
		s.Fail("the wait held on a write that opened after it started")
	}
}

// With nothing open there is nothing to wait for, so even no time at all is enough.
func (s *DataMoveSuite) TestWaitingForOpenWritesReturnsAtOnceWithNoneOpen() {
	s.NoError(s.source.WaitForOpenWrites(s.ctx, 0))
}

// A transaction that only reads holds no transaction id, and can hold no change.
func (s *DataMoveSuite) TestWaitingForOpenWritesIgnoresATransactionThatOnlyReads() {
	reading := s.begin()
	s.Require().NoError(reading.QueryRowContext(s.ctx, "SELECT count(*) FROM agent_configs").Scan(new(int)))

	s.NoError(s.source.WaitForOpenWrites(s.ctx, 0))
}

// Transaction ids are counted across the whole Postgres server; another database's writes are
// none of this one's.
func (s *DataMoveSuite) TestWaitingForOpenWritesIgnoresAnotherDatabase() {
	elsewhere, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = elsewhere.Rollback() })
	s.writeIn(elsewhere, "acme", "in the other database")

	s.NoError(s.source.WaitForOpenWrites(s.ctx, 0))
}

// A repeatable read or serializable transaction reads with the snapshot of its first query, so
// its trigger sees no capture that started after it, and it has no transaction id for the wait
// to hold. Its write is refused instead, which those levels are retried on, and the retry is in
// the changes.
func (s *DataMoveSuite) TestARepeatableReadWriteOnASnapshotFromBeforeTheCaptureIsNotLost() {
	s.writeOnASnapshotFromBeforeTheCaptureIsNotLost(sql.LevelRepeatableRead)
}

func (s *DataMoveSuite) TestASerializableWriteOnASnapshotFromBeforeTheCaptureIsNotLost() {
	s.writeOnASnapshotFromBeforeTheCaptureIsNotLost(sql.LevelSerializable)
}

func (s *DataMoveSuite) writeOnASnapshotFromBeforeTheCaptureIsNotLost(level sql.IsolationLevel) {
	before := s.beginAt(level)
	s.capture("acme")
	s.Require().NoError(s.source.WaitForOpenWrites(s.ctx, time.Second))
	exported := s.export("acme")

	lost, err := s.tryWriteIn(before, "acme", "first write after the capture")
	if err == nil {
		err = before.Commit()
	}
	s.True(isViolation(err, serializationFailure), "the write on the old snapshot was not refused: %v", err)
	retry := s.beginAt(level)
	again := s.writeIn(retry, "acme", "the same write again")
	s.Require().NoError(retry.Commit())

	handed, _ := s.follow("acme", exported.cursor)
	s.NotContains(handed, lost)
	s.Equal([]string{again}, handed)
}

// A repeatable read write that looked for a capture before the start recorded nothing, so the
// start waits for it to end, and gives up rather than hangs, even when given no time at all.
func (s *DataMoveSuite) TestACaptureStartWaitsForARepeatableReadWriteThatLookedBeforeIt() {
	before := s.beginAt(sql.LevelRepeatableRead)
	id := s.writeIn(before, "acme", "looked before the start")

	bounded, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	s.ErrorIs(s.source.StartDataCapture(bounded, "acme", time.Hour, 0), ErrWritesOpen)

	started := make(chan error, 1)
	go func() { started <- s.source.StartDataCapture(s.ctx, "acme", time.Hour, time.Minute) }()
	s.Never(func() bool { return len(started) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the start did not wait for the write")
	s.Require().NoError(before.Commit())
	s.Require().NoError(<-started)
	s.True(slices.ContainsFunc(s.export("acme").of("agent_configs"), func(row map[string]any) bool { return row["id"] == id }))
}

// Following the changes pushes out a capture still on, which is no start: it waits for nobody.
func (s *DataMoveSuite) TestPushingOutACaptureStillOnWaitsForNobody() {
	s.capture("acme")
	writing := s.beginAt(sql.LevelRepeatableRead)
	s.writeIn(writing, "not-moving", "holds the starts")

	s.NoError(s.source.StartDataCapture(s.ctx, "acme", time.Hour, 50*time.Millisecond))
}

// A capture that expired is off, so turning it on again is a start.
func (s *DataMoveSuite) TestRenewingAnExpiredCaptureIsAStart() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE data_change_capture SET expires_at = now() - interval '1 minute' WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	before := s.beginAt(sql.LevelRepeatableRead)
	s.capture("acme")

	_, err = s.tryWriteIn(before, "acme", "on a snapshot of the expired capture")

	s.True(isViolation(err, serializationFailure), "the write on the old snapshot was not refused: %v", err)
}

// With nobody moving, a repeatable read write commits and records nothing, as before.
func (s *DataMoveSuite) TestARepeatableReadWriteWithNobodyMovingRecordsNothing() {
	writing := s.beginAt(sql.LevelRepeatableRead)
	s.writeIn(writing, "acme", "nobody moving")
	s.Require().NoError(writing.Commit())

	var recorded int
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM data_changes").Scan(&recorded))
	s.Zero(recorded)
}

// A transaction that only reads writes nothing a capture could miss, however old its snapshot,
// so an export neither waits for it nor is refused for it.
func (s *DataMoveSuite) TestALongReadDoesNotHoldAnExport() {
	reading, err := s.source.GlobalDB().BeginTx(s.ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = reading.Rollback() })
	s.Require().NoError(reading.QueryRowContext(s.ctx,
		"SELECT count(*) FROM agent_configs, data_change_capture").Scan(new(int)))

	s.capture("acme")
	s.NoError(s.source.WaitForOpenWrites(s.ctx, 0))
}

// serializationFailure is the SQLSTATE of a transaction Postgres refused to let go on at its
// isolation level, the one such a transaction is retried on.
const serializationFailure = "40001"

// beginAt opens a transaction at an isolation level and takes its snapshot.
func (s *DataMoveSuite) beginAt(level sql.IsolationLevel) bun.Tx {
	tx, err := s.source.GlobalDB().BeginTx(s.ctx, &sql.TxOptions{Isolation: level})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = tx.Rollback() })
	s.Require().NoError(tx.QueryRowContext(s.ctx, "SELECT count(*) FROM agent_configs").Scan(new(int)))
	return tx
}

// begin opens a transaction on the source that the test commits when it says so.
func (s *DataMoveSuite) begin() bun.Tx {
	tx, err := s.source.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func (s *DataMoveSuite) writeIn(tx bun.Tx, customerID, name string) string {
	id, err := s.tryWriteIn(tx, customerID, name)
	s.Require().NoError(err)
	return id
}

// tryWriteIn is writeIn for a write the test expects may be refused.
func (s *DataMoveSuite) tryWriteIn(tx bun.Tx, customerID, name string) (string, error) {
	id := newID()
	_, err := tx.ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES (?, ?, ?, ?)",
		id, customerID, name, "be brief")
	return id, err
}

// follow reads a customer's changes after a cursor and returns the ids of the rows they name,
// oldest first, and the cursor to read on from.
func (s *DataMoveSuite) follow(customerID string, cursor int64) ([]string, int64) {
	changes, next, err := s.source.Changes(s.ctx, customerID, cursor, 100)
	s.Require().NoError(err)
	var ids []string
	for _, change := range changes {
		var key struct {
			ID string `json:"id"`
		}
		s.Require().NoError(json.Unmarshal(change.Key, &key))
		ids = append(ids, key.ID)
	}
	return ids, next
}

// ageChange makes the change of one row older than the retention prune keeps.
func (s *DataMoveSuite) ageChange(id string) {
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE data_changes SET at = now() - interval '30 days' WHERE key ->> 'id' = ?", id)
	s.Require().NoError(err)
}

func (s *DataMoveSuite) TestChildRowsFollowTheirParent() {
	campaign := s.seedCampaign("acme", Draft)
	_, _, err := s.source.CampaignContacts.InsertMany(s.ctx, campaign, []Contact{{ToNumber: "+15550101"}})
	s.Require().NoError(err)

	s.move("acme", "acme")

	s.Len(s.exportFrom(s.destination, "acme").of("campaign_contacts"), 1)
}

func (s *DataMoveSuite) TestAChildRowCannotBeImportedOntoSomebodyElsesParent() {
	campaign := &Campaign{CustomerID: "resident", Name: "Renewals", ConfigID: "config-1", FromNumber: "+15550100"}
	s.Require().NoError(s.destination.Campaigns.Insert(s.ctx, campaign))
	contact, err := json.Marshal(map[string]any{
		"id": newID(), "campaign_id": campaign.ID, "to_number": "+15550101", "stage": Enrolled,
	})
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "intruder", "campaign_contacts", contact))

	var count int
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM campaign_contacts WHERE campaign_id = ?", campaign.ID).Scan(&count))
	s.Zero(count, "a row is only written where its parent belongs to the importing customer")
}

// countOf counts the rows of a table a voice holds on a deployment.
func (s *DataMoveSuite) countOf(store *Store, table, voice string) int {
	var count int
	s.Require().NoError(store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM "+table+" WHERE voice_id = ?", voice).Scan(&count))
	return count
}

func (s *DataMoveSuite) TestAMovedVoiceArrivesWithoutItsSamplesOrBindings() {
	voice := s.seedVoice(s.source, "acme", "narrator")
	s.Require().NoError(s.source.VoiceSamples.Insert(s.ctx, &VoiceSample{VoiceID: voice, ObjectKey: "voices/acme/1.wav"}))
	s.Require().NoError(s.source.VoiceBindings.Upsert(s.ctx, &VoiceBinding{
		VoiceID: voice, Provider: "elevenlabs", ExternalID: "provider-voice-1", State: VoiceReady,
	}))

	s.move("acme", "moved")

	voices := s.exportFrom(s.destination, "moved").of("voices")
	s.Require().Len(voices, 1)
	s.Equal(voice, voices[0]["id"])
	s.Equal("narrator", voices[0]["name"])
	s.Zero(s.countOf(s.destination, "voice_samples", voice), "the audio is in the source's bucket")
	s.Zero(s.countOf(s.destination, "voice_bindings", voice), "the clone is in the source's account at the provider")
}

func (s *DataMoveSuite) TestAnImportOfAVoiceSampleOrBindingIsRefused() {
	voice := s.seedVoice(s.destination, "moved", "narrator")
	now := time.Now().UTC()
	// Whole rows, as an export from before carried them.
	rows := map[string]map[string]any{
		"voice_samples": {"id": newID(), "voice_id": voice, "object_key": "voices/moved/1.wav",
			"content_type": "audio/wav", "bytes": 1024, "transcript": "", "created_at": now},
		"voice_bindings": {"id": newID(), "voice_id": voice, "provider": "elevenlabs", "external_id": "provider-voice-1",
			"state": VoiceReady, "error": "", "created_at": now, "updated_at": now},
	}
	for table, row := range rows {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)

		s.ErrorContains(s.destination.ImportRow(s.ctx, "moved", table, encoded), "is not in an export", table)

		s.Zero(s.countOf(s.destination, table, voice), table)
	}
}

// importEdited imports the source's one row of a table, edited first, as the given customer.
func (s *DataMoveSuite) importEdited(table, customerID string, edit func(map[string]any)) error {
	rows := s.export("acme").of(table)
	s.Require().Len(rows, 1)
	edit(rows[0])
	encoded, err := json.Marshal(rows[0])
	s.Require().NoError(err)
	return s.destination.ImportRow(s.ctx, customerID, table, encoded)
}

func (s *DataMoveSuite) TestAnImportedCampaignAboveTheConcurrencyCapIsRefused() {
	s.seedCampaign("acme", Draft)

	err := s.importEdited("campaigns", "moved", func(row map[string]any) { row["concurrency"] = 100000 })

	s.ErrorContains(err, "concurrency")
	s.Empty(s.exportFrom(s.destination, "moved").of("campaigns"))
}

func (s *DataMoveSuite) TestAnImportedConfigOverTheSandboxLimitsIsRefused() {
	s.seedAgentConfig(s.source, "acme", "coder")

	err := s.importEdited("agent_configs", "moved", func(row map[string]any) {
		row["sandbox_provider"] = SandboxDaytona
		row["sandbox_options"] = map[string]any{"cpu": 64}
	})

	s.ErrorContains(err, "sandbox_options.cpu")
	s.Empty(s.exportFrom(s.destination, "moved").of("agent_configs"))
}

func (s *DataMoveSuite) TestAnImportedRequestIsNotBilledAndCountsAgainstTheAppsOwnOrganization() {
	s.Require().NoError(s.destination.Organizations.Ensure(s.ctx, "acme-org"))
	s.Require().NoError(s.destination.Apps.Upsert(s.ctx, &App{ID: "acme", OrganizationID: "acme-org", Name: "acme"}))
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{UsageID: uuid.Must(uuid.NewV7()), Modality: "stt",
		CustomerID: "acme", OrganizationID: "another-org", Billable: true, CostMicros: -5_000_000,
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true}))

	moved := s.movedRequest(false)

	s.Equal(false, moved["billable"])
	s.Equal("acme-org", moved["organization_id"])
}

func (s *DataMoveSuite) TestAnImportedRequestOfAnAppRegisteredButUnseenHereCountsAgainstItsOrganization() {
	// A move's destination has seen no request of the app yet, but registered it.
	org := Organization{Name: "moving"}
	s.Require().NoError(s.destination.Organizations.Insert(s.ctx, &org))
	app := App{OrganizationID: org.ID, Name: "moving"}
	s.Require().NoError(s.destination.Apps.Insert(s.ctx, &app))
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{UsageID: uuid.Must(uuid.NewV7()), Modality: "stt",
		CustomerID: app.ID, OrganizationID: "another-org", Provider: "deepgram", Model: "flux",
		StartedAt: time.Now().UTC(), Success: true}))
	exported := s.export(app.ID).of("requests")
	s.Require().Len(exported, 1)
	encoded, err := json.Marshal(exported[0])
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ImportRow(s.ctx, app.ID, "requests", encoded))

	moved := s.exportFrom(s.destination, app.ID).of("requests")
	s.Require().Len(moved, 1)
	s.Equal(org.ID, moved[0]["organization_id"])
}

func (s *DataMoveSuite) TestOnlyTheAppsOwnPolicyMoves() {
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at)"+
			" VALUES ('app', ?, ?, now()), ('organization', ?, ?, now())",
		"acme", `{"prompt_injection": true}`, "acme", `{"prompt_injection": false}`)
	s.Require().NoError(err)

	policies := s.export("acme").of("policies")

	s.Require().Len(policies, 1)
	s.Equal("app", policies[0]["scope"])
}

// A scheduled task is keyed by its customer and its id, and the customer in a delete's key is
// the source's.
func (s *DataMoveSuite) TestADeletedTaskIsReplayedUnderTheIDTheAppMovedTo() {
	s.capture("acme")
	s.seedScheduledTask("cancelled", "acme", ScheduledTaskActive)
	s.seedScheduledTask("kept", "acme", ScheduledTaskActive)
	cursor := s.move("acme", "moved")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM scheduled_tasks WHERE id = 'cancelled'")
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)

	var left []string
	s.Require().NoError(s.destination.GlobalDB().NewSelect().Table("scheduled_tasks").Column("id").
		Where("customer_id = 'moved'").Scan(s.ctx, &left))
	s.Equal([]string{"kept"}, left)
}

// The changes of a task deleted, or pruned, before its follower read them are deletes, which
// replayed, twice too, leave the follower neither the task nor its run, and the rest as it was.
func (s *DataMoveSuite) TestAFollowerThatHasNotReadATaskDeletedOrPrunedReplaysItsDelete() {
	s.capture("acme")
	s.seedScheduledTask("kept", "acme", ScheduledTaskActive)
	s.seedScheduledTask("moved", "acme", ScheduledTaskCompleted)
	cursor := s.move("acme", "moved")
	s.seedScheduledTask("unread", "acme", ScheduledTaskCompleted)
	s.seedScheduledTask("deleted", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_task_runs SET prompt = 'words', finished_at = now() - interval '91 days' WHERE task_id <> 'kept'")
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET updated_at = now() - interval '91 days' WHERE state = 'completed'")
	s.Require().NoError(err)
	s.Require().NoError(s.source.ScheduledTasks.Delete(s.ctx, "acme", "deleted"))
	_, tasks, err := s.source.ScheduledTasks.Prune(s.ctx)
	s.Require().NoError(err)
	s.Require().EqualValues(2, tasks)

	for range 2 {
		s.replay(s.destination, "acme", "moved", cursor)

		var left []string
		s.Require().NoError(s.destination.GlobalDB().NewRaw(
			"SELECT id FROM scheduled_tasks UNION ALL SELECT id FROM scheduled_task_runs").Scan(s.ctx, &left))
		s.Equal([]string{"kept", "kept-run"}, left)
	}
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 1000)
	s.Require().NoError(err)
	s.Require().NotEmpty(changes)
	for _, change := range changes {
		s.Equal(ChangeDelete, change.Op, string(change.Key))
		s.Empty(change.Payload)
	}
}

// An organization's policy is recorded under its id, which can be an app's too.
func (s *DataMoveSuite) TestAnOrganizationsPolicyIsNotReplayedOverTheAppsOfTheSameID() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)
	s.move("acme", "acme")

	// As a source from before Changes left such a change out records it.
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{{
		Seq: 1, Table: "policies", Op: ChangeInsert, At: time.Now(),
		Key:     json.RawMessage(`{"scope": "organization", "scope_id": "acme"}`),
		Payload: json.RawMessage(`{"scope": "organization", "scope_id": "acme", "document": {"prompt_injection": false}, "updated_at": "2026-11-23T00:00:00Z"}`),
	}}))

	document, err := s.destination.Policies.Get(s.ctx, ScopeApp, "acme")
	s.Require().NoError(err)
	s.Require().NotNil(document.PromptInjection)
	s.True(*document.PromptInjection)
}

// A change whose key names no scope is no app's either.
func (s *DataMoveSuite) TestAPolicyChangeNamingNoScopeIsNotReplayed() {
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{{
		Seq: 1, Table: "policies", Op: ChangeUpdate, At: time.Now(), Key: json.RawMessage(`{}`),
		Payload: json.RawMessage(`{"scope": "organization", "scope_id": "acme", "document": {"prompt_injection": false}, "updated_at": "2026-11-23T00:00:00Z"}`),
	}}))

	document, err := s.destination.Policies.Get(s.ctx, ScopeApp, "acme")
	s.Require().NoError(err)
	s.Require().NotNil(document.PromptInjection)
	s.True(*document.PromptInjection)
}

// A change whose key is not an object names no scope either.
func (s *DataMoveSuite) TestAPolicyChangeWhoseKeyIsNotAnObjectIsNotReplayed() {
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{{
		Seq: 1, Table: "policies", Op: ChangeUpdate, At: time.Now(), Key: json.RawMessage(`"acme"`),
		Payload: json.RawMessage(`{"scope": "organization", "scope_id": "acme", "document": {"prompt_injection": false}, "updated_at": "2026-11-23T00:00:00Z"}`),
	}}))

	document, err := s.destination.Policies.Get(s.ctx, ScopeApp, "acme")
	s.Require().NoError(err)
	s.Require().NotNil(document.PromptInjection)
	s.True(*document.PromptInjection)
}

// The organization's policy is left out before the limit, so the page still holds the app's
// own change after it, and a follower is not told it caught up early.
// The organization's policy is still one of the app's rows in the feed, so pruning it would expire
// a cursor left behind it.
func (s *DataMoveSuite) TestACursorPastAnOrganizationsPolicyLeftOutIsNotExpiredByItsPruning() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "greeter")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('organization', 'acme', ?, now())",
		`{"prompt_injection": false}`)
	s.Require().NoError(err)
	_, cursor, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_changes SET at = at - interval '8 days'")
	s.Require().NoError(err)
	_, err = s.source.PruneDataChanges(s.ctx, 7*day)
	s.Require().NoError(err)

	_, _, err = s.source.Changes(s.ctx, "acme", cursor, 100)
	s.NoError(err)
}

// A full page may end before the customer's last change, so its cursor is its own last change.
func (s *DataMoveSuite) TestAFullPageOfChangesResumesAfterItsLastChange() {
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "greeter")
	s.seedAgentConfig(s.source, "acme", "welcomer")

	first, cursor, err := s.source.Changes(s.ctx, "acme", 0, 1)
	s.Require().NoError(err)
	s.Require().Len(first, 1)
	rest, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)

	s.Require().NoError(err)
	s.Require().Len(rest, 1)
	var config struct {
		Name string `json:"name"`
	}
	s.Require().NoError(json.Unmarshal(rest[0].Payload, &config))
	s.Equal("welcomer", config.Name)
}

func (s *DataMoveSuite) TestChangesCarryNoOrganizationsPolicyOfTheAppsID() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('organization', 'acme', ?, now())",
		`{"prompt_injection": false}`)
	s.Require().NoError(err)
	s.seedAgentConfig(s.source, "acme", "greeter")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 1)

	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Equal("agent_configs", changes[0].Table)
}

func (s *DataMoveSuite) TestAnAppsPolicyChangeIsReplayed() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)
	cursor := s.move("acme", "moved")

	_, err = s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE policies SET document = ? WHERE scope = 'app' AND scope_id = 'acme'", `{"prompt_injection": false}`)
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)

	document, err := s.destination.Policies.Get(s.ctx, ScopeApp, "moved")
	s.Require().NoError(err)
	s.Require().NotNil(document.PromptInjection)
	s.False(*document.PromptInjection)
}

// Before the move the destination had no such config, and said so to whoever asked.
func (s *DataMoveSuite) TestAnImportedConfigIsServedRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.seedAgentConfig(s.source, "acme", "greeter")
	_, err := destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.Require().ErrorIs(err, ErrNoAgentConfig)

	s.moveTo(destination, "acme", app)

	config, err := destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.Require().NoError(err)
	s.Equal("be brief", config.Instructions)
}

func (s *DataMoveSuite) TestAReplayedConfigChangeIsServedRightAfterIt() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	id := s.seedAgentConfig(s.source, "acme", "greeter")
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.AgentConfigs.Get(s.ctx, app, id)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE agent_configs SET instructions = 'be thorough' WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	config, err := destination.AgentConfigs.Get(s.ctx, app, id)
	s.Require().NoError(err)
	s.Equal("be thorough", config.Instructions)
}

func (s *DataMoveSuite) TestAConfigRenamedByAReplayIsNoLongerServedByItsOldName() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	id := s.seedAgentConfig(s.source, "acme", "greeter")
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE agent_configs SET name = 'welcomer' WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	_, err = destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.ErrorIs(err, ErrNoAgentConfig)
}

func (s *DataMoveSuite) TestAConfigDeletedByAReplayIsNoLongerServed() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	s.seedAgentConfig(s.source, "acme", "greeter")
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_configs WHERE name = 'greeter'")
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	_, err = destination.AgentConfigs.GetByName(s.ctx, app, "greeter")
	s.ErrorIs(err, ErrNoAgentConfig)
}

func (s *DataMoveSuite) TestARouterConfigImportedIsServedRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO router_configs (id, customer_id, name) VALUES (?, 'acme', 'fast')", newID())
	s.Require().NoError(err)
	_, err = destination.RouterConfigs.GetByName(s.ctx, app, "fast")
	s.Require().ErrorIs(err, ErrNoRouterConfig)

	s.moveTo(destination, "acme", app)

	_, err = destination.RouterConfigs.GetByName(s.ctx, app, "fast")
	s.NoError(err)
}

func (s *DataMoveSuite) TestAVoiceImportedIsServedRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.seedVoice(s.source, "acme", "narrator")
	_, err := destination.Voices.GetByName(s.ctx, app, "narrator")
	s.Require().ErrorIs(err, ErrNoVoice)

	s.moveTo(destination, "acme", app)

	_, err = destination.Voices.GetByName(s.ctx, app, "narrator")
	s.NoError(err)
}

func (s *DataMoveSuite) TestAReplayedSkillChangeIsServedRightAfterIt() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	config := s.seedAgentConfig(s.source, "acme", "greeter")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO skills (id, customer_id, config_id, name, description, instructions) VALUES (?, 'acme', ?, 'greet', 'greets', 'wave')",
		newID(), config)
	s.Require().NoError(err)
	cursor := s.moveTo(destination, "acme", app)
	_, err = destination.Skills.GetByNames(s.ctx, app, config, []string{"greet"})
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE skills SET instructions = 'bow' WHERE name = 'greet'")
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	skills, err := destination.Skills.GetByNames(s.ctx, app, config, []string{"greet"})
	s.Require().NoError(err)
	s.Require().Len(skills, 1)
	s.Equal("bow", skills[0].Instructions)
}

func (s *DataMoveSuite) TestAnImportedPolicyIsServedRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)
	document, err := destination.Policies.Get(s.ctx, ScopeApp, app)
	s.Require().NoError(err)
	s.Require().Nil(document.PromptInjection)

	s.moveTo(destination, "acme", app)

	document, err = destination.Policies.Get(s.ctx, ScopeApp, app)
	s.Require().NoError(err)
	s.Require().NotNil(document.PromptInjection)
	s.True(*document.PromptInjection)
}

// What decides an app's requests is cached apart from its own document (Policies.OfApp).
func (s *DataMoveSuite) TestAnImportedPolicyDecidesTheAppsRequestsRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)
	policies, err := destination.Policies.OfApp(s.ctx, app)
	s.Require().NoError(err)
	s.Require().Nil(policies.App.PromptInjection)

	s.moveTo(destination, "acme", app)

	policies, err = destination.Policies.OfApp(s.ctx, app)
	s.Require().NoError(err)
	s.Require().NotNil(policies.App.PromptInjection)
	s.True(*policies.App.PromptInjection)
}

func (s *DataMoveSuite) TestAPolicyDeletedByAReplayIsNoLongerServed() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, document, updated_at) VALUES ('app', 'acme', ?, now())",
		`{"prompt_injection": true}`)
	s.Require().NoError(err)
	cursor := s.moveTo(destination, "acme", app)
	_, err = destination.Policies.Get(s.ctx, ScopeApp, app)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM policies WHERE scope = 'app' AND scope_id = 'acme'")
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	document, err := destination.Policies.Get(s.ctx, ScopeApp, app)
	s.Require().NoError(err)
	s.Nil(document.PromptInjection)
}

// A name is a text column, which an imported row can carry as a number.
func (s *DataMoveSuite) TestAConfigImportedWithANumericNameIsServedRightAfterTheImport() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	name := rand.Int64N(1 << 50)
	_, err := destination.AgentConfigs.GetByName(s.ctx, app, strconv.FormatInt(name, 10))
	s.Require().ErrorIs(err, ErrNoAgentConfig)

	s.seedAgentConfig(s.source, "acme", "greeter")
	exported := s.export("acme").of("agent_configs")[0]
	exported["name"] = name
	row, err := json.Marshal(exported)
	s.Require().NoError(err)
	s.Require().NoError(destination.ImportRow(s.ctx, app, "agent_configs", row))

	_, err = destination.AgentConfigs.GetByName(s.ctx, app, strconv.FormatInt(name, 10))
	s.NoError(err)
}

func (s *DataMoveSuite) TestAReplayedRouterConfigChangeIsServedRightAfterIt() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	id := newID()
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO router_configs (id, customer_id, name) VALUES (?, 'acme', 'fast')", id)
	s.Require().NoError(err)
	cursor := s.moveTo(destination, "acme", app)
	_, err = destination.RouterConfigs.Get(s.ctx, app, id)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE router_configs SET name = 'slow' WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	config, err := destination.RouterConfigs.Get(s.ctx, app, id)
	s.Require().NoError(err)
	s.Equal("slow", config.Name)
}

// TestARouterConfigFromAReleaseBeforeSyncHashesImportsWithNone: an export from before
// sync_hash has no such key, and its row written over one synced here leaves no hash a sync
// did not write.
func (s *DataMoveSuite) TestARouterConfigFromAReleaseBeforeSyncHashesImportsWithNone() {
	id := newID()
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO router_configs (id, customer_id, name, sync_hash) VALUES (?, 'moved', ?, 'hash-one')", id, "synced-"+id[:8])
	s.Require().NoError(err)
	row := `{"id": "` + id + `", "customer_id": "moved", "name": "old-` + id[:8] + `", "stt": {}, "tts": {}, "llm": {}, "sts": {}, "search": {},
	  "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"}`

	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "router_configs", json.RawMessage(row)))

	config, err := s.destination.RouterConfigs.Get(s.ctx, "moved", id)
	s.Require().NoError(err)
	s.Equal("old-"+id[:8], config.Name)
	s.Empty(config.SyncHash)
}

func (s *DataMoveSuite) TestASkillMovedByAReplayLeavesItsOldConfig() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	from := s.seedAgentConfig(s.source, "acme", "greeter")
	to := s.seedAgentConfig(s.source, "acme", "welcomer")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO skills (id, customer_id, config_id, name, description, instructions) VALUES (?, 'acme', ?, 'greet', 'greets', 'wave')",
		newID(), from)
	s.Require().NoError(err)
	cursor := s.moveTo(destination, "acme", app)
	skills, err := destination.Skills.GetByNames(s.ctx, app, from, []string{"greet"})
	s.Require().NoError(err)
	s.Require().Len(skills, 1)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE skills SET config_id = ? WHERE name = 'greet'", to)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	skills, err = destination.Skills.GetByNames(s.ctx, app, from, []string{"greet"})
	s.Require().NoError(err)
	s.Empty(skills)
}

func (s *DataMoveSuite) TestAVoiceRenamedByAReplayIsNoLongerServedByItsOldName() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	id := s.seedVoice(s.source, "acme", "narrator")
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.Voices.GetByName(s.ctx, app, "narrator")
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE voices SET name = 'announcer' WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	_, err = destination.Voices.GetByName(s.ctx, app, "narrator")
	s.ErrorIs(err, ErrNoVoice)
}

func (s *DataMoveSuite) TestAReplayedVoiceChangeIsServedRightAfterIt() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	id := s.seedVoice(s.source, "acme", "narrator")
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.Voices.Get(s.ctx, app, id)
	s.Require().NoError(err)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE voices SET name = 'announcer' WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	voice, err := destination.Voices.Get(s.ctx, app, id)
	s.Require().NoError(err)
	s.Equal("announcer", voice.Name)
}

func (s *DataMoveSuite) TestAVoiceDeletedAtTheSourceIsNoLongerSpokenInAfterTheReplay() {
	destination, app, id, cursor := s.voiceSpokenInHere()

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE voices SET deleted_at = now() WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	_, err = destination.VoiceBindings.GetReady(s.ctx, app, id, "elevenlabs")
	s.ErrorIs(err, ErrNoVoice)
}

func (s *DataMoveSuite) TestAVoiceRemovedAtTheSourceIsNoLongerSpokenInAfterTheReplay() {
	destination, app, id, cursor := s.voiceSpokenInHere()

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM voices WHERE id = ?", id)
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)

	_, err = destination.VoiceBindings.GetReady(s.ctx, app, id, "elevenlabs")
	s.ErrorIs(err, ErrNoVoice)
}

func (s *DataMoveSuite) TestAVoiceImportedDeletedIsNoLongerSpokenIn() {
	destination, app, id, _ := s.voiceSpokenInHere()
	exported := s.export("acme").of("voices")[0]
	exported["deleted_at"] = "2026-01-01T00:00:00Z"
	row, err := json.Marshal(exported)
	s.Require().NoError(err)

	s.Require().NoError(destination.ImportRow(s.ctx, app, "voices", row))

	_, err = destination.VoiceBindings.GetReady(s.ctx, app, id, "elevenlabs")
	s.ErrorIs(err, ErrNoVoice)
}

// The name an import forgets is the one the row had when the import wrote it: a rename here that
// commits while the import waits for the row is not left served.
func (s *DataMoveSuite) TestAnImportForgetsTheNameARenameWhileItWaitedGaveTheVoice() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	id := s.seedVoice(s.source, "acme", "narrator")
	s.moveTo(destination, "acme", app)
	row, err := json.Marshal(s.export("acme").of("voices")[0])
	s.Require().NoError(err)
	db := destination.GlobalDB()

	renaming, err := db.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = renaming.Rollback() }()
	_, err = renaming.ExecContext(s.ctx, "UPDATE voices SET name = 'announcer' WHERE id = ?", id)
	s.Require().NoError(err)
	holding, err := db.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = holding.Rollback() }()
	held := make(chan error, 1)
	go func() {
		_, err := holding.ExecContext(s.ctx, "SELECT 1 FROM voices WHERE id = ? FOR UPDATE", id)
		held <- err
	}()
	s.waitingOnALock(db, "SELECT 1 FROM voices")
	imported := make(chan error, 1)
	go func() { imported <- destination.ImportRow(s.ctx, app, "voices", row) }()
	s.waitingOnALock(db, "INSERT INTO voices")

	s.Require().NoError(renaming.Commit())
	s.Require().NoError(<-held)
	_, err = destination.Voices.GetByName(s.ctx, app, "announcer")
	s.Require().NoError(err)
	s.Require().NoError(holding.Commit())
	s.Require().NoError(<-imported)

	_, err = destination.Voices.GetByName(s.ctx, app, "announcer")
	s.ErrorIs(err, ErrNoVoice)
}

// A binding being added to a voice locks the voice only against a change of its key, which an
// import does not make, so the import does not wait for the binding's transaction to end.
func (s *DataMoveSuite) TestAnImportOfAVoiceDoesNotWaitForABindingBeingAddedToIt() {
	id := s.seedVoice(s.source, "acme", "narrator")
	s.move("acme", "moved")
	row, err := json.Marshal(s.export("acme").of("voices")[0])
	s.Require().NoError(err)
	binding, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = binding.Rollback() }()
	_, err = binding.ExecContext(s.ctx, "INSERT INTO voice_bindings (id, voice_id, provider, external_id, state) VALUES (?, ?, 'elevenlabs', 'x', 'ready')", newID(), id)
	s.Require().NoError(err)

	began := time.Now()
	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "voices", row))

	s.Less(time.Since(began), time.Second)
}

// Imports of one voice at once wait for each other in turn.
func (s *DataMoveSuite) TestImportsOfOneVoiceAtOnceAllLand() {
	id := s.seedVoice(s.source, "acme", "narrator")
	s.move("acme", "moved")
	row, err := json.Marshal(s.export("acme").of("voices")[0])
	s.Require().NoError(err)
	holding, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = holding.Rollback() }()
	_, err = holding.ExecContext(s.ctx, "SELECT 1 FROM voices WHERE id = ? FOR UPDATE", id)
	s.Require().NoError(err)

	imported := make(chan error, 4)
	for range 4 {
		go func() { imported <- s.destination.ImportRow(s.ctx, "moved", "voices", row) }()
	}
	s.Require().Eventually(func() bool { return s.waitingHere() == 4 }, 2*time.Second, 10*time.Millisecond)
	s.Require().NoError(holding.Commit())

	for range 4 {
		s.NoError(<-imported)
	}
}

// An import naming a voice another customer holds here is refused without waiting on that
// customer's row, which a binding being added to it holds.
func (s *DataMoveSuite) TestAnImportOfAnotherCustomersVoiceIsRefusedWithoutWaitingForABindingBeingAddedToIt() {
	id := s.seedVoice(s.source, "acme", "narrator")
	s.move("acme", "moved")
	row, err := json.Marshal(s.export("acme").of("voices")[0])
	s.Require().NoError(err)
	binding, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = binding.Rollback() }()
	_, err = binding.ExecContext(s.ctx, "INSERT INTO voice_bindings (id, voice_id, provider, external_id, state) VALUES (?, ?, 'elevenlabs', 'x', 'ready')", newID(), id)
	s.Require().NoError(err)

	began := time.Now()
	err = s.destination.ImportRow(s.ctx, "somebody-else", "voices", row)

	s.ErrorIs(err, ErrAnotherCustomersRow)
	s.Less(time.Since(began), time.Second)
}

// A delete whose key its column cannot take is refused as an invalid import.
func (s *DataMoveSuite) TestADeleteWhoseKeyItsColumnCannotTakeIsRefused() {
	for _, key := range []string{
		`{"modality": "llm", "customer_id": "acme", "provider": "openai", "model": "gpt-4o", "bucket": "yesterday at noon"}`,
		`"llm"`,
	} {
		err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{{Seq: 1, Table: "stats_hourly", Op: ChangeDelete, At: time.Now(), Key: json.RawMessage(key)}})
		s.ErrorIs(err, ErrInvalidImport, key)
	}
}

// A delete of a row whose recorded changes a delete empties is refused the same way.
func (s *DataMoveSuite) TestADeleteOfAForgottenTableWhoseKeyIsNoObjectIsRefused() {
	for _, key := range []string{`"anya"`, ``} {
		err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{{Seq: 1, Table: "users", Op: ChangeDelete, At: time.Now(), Key: json.RawMessage(key)}})
		s.ErrorIs(err, ErrInvalidImport, key)
	}
}

// A day and a number are keys too.
func (s *DataMoveSuite) TestARowKeyedByADayAndANumberIsDeletedByTheReplay() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO turn_latency_hourly (customer_id, agent_id, bucket, leg, bin, count)
		VALUES ('acme', 'agent', '2026-01-01 05:00:00+00', 'stt', 3, 2)`)
	s.Require().NoError(err)
	cursor := s.move("acme", "moved")
	s.Require().Len(s.exportFrom(s.destination, "moved").of("turn_latency_hourly"), 1)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM turn_latency_hourly WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)

	s.Empty(s.exportFrom(s.destination, "moved").of("turn_latency_hourly"))
}

// waitingOnALock waits for a statement holding text to wait on a lock.
func (s *DataMoveSuite) waitingOnALock(db *bun.DB, text string) {
	s.Require().Eventually(func() bool {
		var waiting bool
		s.Require().NoError(db.QueryRowContext(s.ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity"+
			" WHERE datname = current_database() AND wait_event_type = 'Lock' AND strpos(query, ?) > 0)", text).Scan(&waiting))
		return waiting
	}, 5*time.Second, 10*time.Millisecond)
}

// voiceSpokenInHere is a voice of acme's moved to a cached destination, prepared there and spoken
// in, so its ready binding is cached, with the cursor its changes carry on from.
func (s *DataMoveSuite) voiceSpokenInHere() (destination *Store, app, id string, cursor int64) {
	destination = s.cachedDestination()
	app = "moved-" + newID()
	s.capture("acme")
	id = s.seedVoice(s.source, "acme", "narrator")
	cursor = s.moveTo(destination, "acme", app)
	s.Require().NoError(destination.VoiceBindings.Upsert(s.ctx, &VoiceBinding{
		VoiceID: id, Provider: "elevenlabs", ExternalID: "el-narrator", State: VoiceReady,
	}))
	external, err := destination.VoiceBindings.GetReady(s.ctx, app, id, "elevenlabs")
	s.Require().NoError(err)
	s.Require().Equal("el-narrator", external)
	return destination, app, id, cursor
}

// A rollup row is keyed by its hour, which a change carries as JSON text.
func (s *DataMoveSuite) TestARollupRowDeletedAtTheSourceIsDeletedByTheReplay() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO stats_hourly
		(modality, customer_id, provider, model, bucket, audio_ms_total, characters_total, cost_micros_total, error_count, request_count)
		VALUES ('llm', 'acme', 'openai', 'gpt-4o', '2026-01-01 00:00:00+00', 0, 0, 0, 0, 3)`)
	s.Require().NoError(err)
	cursor := s.move("acme", "moved")
	s.Require().Len(s.exportFrom(s.destination, "moved").of("stats_hourly"), 1)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM stats_hourly WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)

	s.Empty(s.exportFrom(s.destination, "moved").of("stats_hourly"))
}

func (s *DataMoveSuite) TestATurnRollupRowDeletedAtTheSourceIsDeletedByTheReplay() {
	s.capture("acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		`INSERT INTO turn_stats_hourly (customer_id, agent_id, bucket, audio_out_ms_total, interrupted_count, turn_count)
		VALUES ('acme', 'agent', '2026-01-01 05:00:00+00', 0, 0, 2)`)
	s.Require().NoError(err)
	cursor := s.move("acme", "moved")
	s.Require().Len(s.exportFrom(s.destination, "moved").of("turn_stats_hourly"), 1)

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM turn_stats_hourly WHERE customer_id = 'acme'")
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)

	s.Empty(s.exportFrom(s.destination, "moved").of("turn_stats_hourly"))
}

// A user the destination already recorded is held in its memory; a replay that removes their row
// drops that, so their next request records them again.
func (s *DataMoveSuite) TestAUserRemovedByAReplayIsRecordedAgainOnTheirNextRequest() {
	s.capture("acme")
	s.Require().NoError(s.source.Users.RecordAccount(s.ctx, "acme", "alice"))
	cursor := s.move("acme", "moved")
	s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", "alice", UserKindAuthenticated))

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM users WHERE customer_id = 'acme' AND id = 'alice'")
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "moved", cursor)
	s.Require().Zero(s.usersHeld(s.destination, "moved", "alice"))

	s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", "alice", UserKindAuthenticated))
	s.Equal(1, s.usersHeld(s.destination, "moved", "alice"))
}

// The same through Redis, which every replica reads.
func (s *DataMoveSuite) TestAUserRemovedByAReplayIsRecordedAgainByARouterWithRedis() {
	destination := s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	s.Require().NoError(s.source.Users.RecordAccount(s.ctx, "acme", "alice"))
	cursor := s.moveTo(destination, "acme", app)
	s.Require().NoError(destination.Users.Seen(s.ctx, app, "alice", UserKindAuthenticated))

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM users WHERE customer_id = 'acme' AND id = 'alice'")
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)
	// Another replica: its memory holds nothing, so only Redis can say alice was recorded.
	other := s.cachedDestination()

	s.Require().NoError(other.Users.Seen(s.ctx, app, "alice", UserKindAuthenticated))
	s.Equal(1, s.usersHeld(destination, app, "alice"))
}

// A replica that wrote the user itself, rather than read them from Redis, forgets them too.
func (s *DataMoveSuite) TestAUserRemovedByAReplayIsRecordedAgainByTheReplicaThatWroteThem() {
	destination, other := s.cachedDestination(), s.cachedDestination()
	app := "moved-" + newID()
	s.capture("acme")
	s.Require().NoError(s.source.Users.RecordAccount(s.ctx, "acme", "alice"))
	cursor := s.moveTo(destination, "acme", app)
	_, err := destination.GlobalDB().ExecContext(s.ctx, "DELETE FROM users WHERE customer_id = ? AND id = 'alice'", app)
	s.Require().NoError(err)
	s.Require().NoError(other.Users.Seen(s.ctx, app, "alice", UserKindAuthenticated))
	s.Require().Equal(1, s.usersHeld(destination, app, "alice"))

	_, err = s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM users WHERE customer_id = 'acme' AND id = 'alice'")
	s.Require().NoError(err)
	s.replay(destination, "acme", app, cursor)
	s.Require().Zero(s.usersHeld(destination, app, "alice"))

	s.Eventually(func() bool {
		s.Require().NoError(other.Users.Seen(s.ctx, app, "alice", UserKindAuthenticated))
		return s.usersHeld(destination, app, "alice") == 1
	}, settleFor, 10*time.Millisecond, "the replica that wrote alice is still answering from a stale cache")
}

// A user recorded here from their own token, then imported as the guest the source still had them
// as, is recorded again from their next token.
func (s *DataMoveSuite) TestAUserImportedOverOneSeenHereIsRecordedAgainOnTheirNextRequest() {
	s.Require().NoError(s.source.Users.Seen(s.ctx, "acme", "bob", UserKindGuest))
	s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", "bob", UserKindAuthenticated))
	row, err := json.Marshal(s.export("acme").of("users")[0])
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "users", row))
	s.Require().Equal("guest", s.userKind(s.destination, "moved", "bob"))

	s.Require().NoError(s.destination.Users.Seen(s.ctx, "moved", "bob", UserKindAuthenticated))
	s.Equal("authenticated", s.userKind(s.destination, "moved", "bob"))
}

func (s *DataMoveSuite) usersHeld(store *Store, customerID, id string) int {
	var held int
	s.Require().NoError(store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM users WHERE customer_id = ? AND id = ?", customerID, id).Scan(&held))
	return held
}

func (s *DataMoveSuite) userKind(store *Store, customerID, id string) string {
	var kind string
	s.Require().NoError(store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT kind FROM users WHERE customer_id = ? AND id = ?", customerID, id).Scan(&kind))
	return kind
}

func (s *DataMoveSuite) seedAgentConfig(store *Store, customerID, name string) string {
	id := newID()
	_, err := store.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES (?, ?, ?, ?)",
		id, customerID, name, "be brief")
	s.Require().NoError(err)
	return id
}

func (s *DataMoveSuite) seedVoice(store *Store, customerID, name string) string {
	id := newID()
	_, err := store.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO voices (id, customer_id, name) VALUES (?, ?, ?)", id, customerID, name)
	s.Require().NoError(err)
	return id
}

// pinnedSession is a session row on the source, pinned to the app given; zero leaves it
// unpinned, as everything written before pins was.
func (s *DataMoveSuite) pinnedSession(customerID string, app int64) string {
	id := uuid.NewString()
	s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &AgentSession{
		ID: id, CustomerID: customerID, StreamAppPK: app, AgentID: "agent", UserID: "user",
	}))
	return id
}

// A session's tools name their customer, and two customers may each have a session of one id
// once the tools are keyed by both: an export carries none naming another customer under the id
// of the customer's own session.
func (s *DataMoveSuite) TestAnExportCarriesNoToolsNamingAnotherCustomer() {
	id := s.pinnedSession("acme", 0)
	s.toolsNaming(s.source, id, "globex")

	s.Empty(s.export("acme").of("agent_session_tools"))
}

// An exported row of a session's tools names the source's customer, and an import writes the
// customer importing it.
func (s *DataMoveSuite) TestImportedToolsAreTheImportersOwn() {
	id := s.pinnedSession("acme", 0)
	s.Require().NoError(s.source.SessionTools.Upsert(s.ctx, "acme", id, []ToolDefinition{{Name: "lookup_order"}}))

	s.move("acme", "initech")

	var customer string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT customer_id FROM agent_session_tools WHERE session_id = ?", id).Scan(&customer))
	s.Equal("initech", customer)
	tools, err := s.destination.SessionTools.Get(s.ctx, "initech", id)
	s.Require().NoError(err)
	s.Equal([]ToolDefinition{{Name: "lookup_order"}}, tools)
}

// A replayed delete of a session's tools is scoped to the customer replaying it, whose session
// of the id does not make another customer's tools under it theirs.
func (s *DataMoveSuite) TestADeletedToolsChangeLeavesToolsNamingAnotherCustomer() {
	id := uuid.NewString()
	s.Require().NoError(s.destination.Sessions.Upsert(s.ctx, &AgentSession{ID: id, CustomerID: "acme", AgentID: "agent", UserID: "user"}))
	s.toolsNaming(s.destination, id, "globex")

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{{
		Seq: 1, Table: "agent_session_tools", Op: ChangeDelete, At: time.Now(),
		Key: json.RawMessage(fmt.Sprintf(`{"session_id": %q}`, id)),
	}}))

	var left int
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM agent_session_tools WHERE session_id = ?", id).Scan(&left))
	s.Equal(1, left, "globex's tools are still there")
}

// toolsNaming writes tools under a session's id naming another customer than the session's.
func (s *DataMoveSuite) toolsNaming(store *Store, session, customer string) {
	_, err := store.GlobalDB().ExecContext(s.ctx,
		`INSERT INTO agent_session_tools (session_id, customer_id, tools, updated_at) VALUES (?, ?, '[{"name":"refund_order"}]', now())`,
		session, customer)
	s.Require().NoError(err)
}

// pinOnDestination is the pin a moved session arrived with, nil for none.
func (s *DataMoveSuite) pinOnDestination(id string) *int64 {
	var pin *int64
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT stream_app_pk FROM agent_sessions WHERE id = ?", id).Scan(&pin))
	return pin
}

func (s *DataMoveSuite) TestAnImportedRowCannotChooseItsStreamApp() {
	// A pin decides which app a row's work is finished in, so an import may name only the
	// app its customer acts in on this side.
	s.destination.SetStreamPins(StreamPins{For: func(context.Context, string) (int64, error) { return 4242, nil }})
	own, other, unpinned := s.pinnedSession("acme", 4242), s.pinnedSession("acme", 999), s.pinnedSession("acme", 0)

	s.move("acme", "acme")

	s.Equal(int64(4242), *s.pinOnDestination(own))
	s.Equal(ForeignStreamApp, *s.pinOnDestination(other))
	s.Equal(ForeignStreamApp, *s.pinOnDestination(unpinned), "an unpinned row was in somebody's deployment app, not this customer's")
}

// A session's project tag moves with it, there and back, as a row and as a change. A row of a
// source from before it was kept arrives not knowing.
func (s *DataMoveSuite) TestASessionsMemoryScopeMovesWithItAndAnOlderCopyLeavesIt() {
	kept := &SessionMemoryScope{UserID: "alice", AppID: "shop", Filter: map[string]string{"company": "acme"}}
	s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &AgentSession{
		ID: "one", CustomerID: "acme", AgentID: "agent", UserID: "user", MemoryScope: kept,
	}))

	s.move("acme", "acme")
	moved, err := s.destination.Sessions.Get(s.ctx, "acme", "one")
	s.Require().NoError(err)
	s.Equal(kept, moved.MemoryScope, "the scope moves with the session")

	older := s.export("acme").of("agent_sessions")[0]
	delete(older, "memory_scope")
	encoded, err := json.Marshal(older)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded))
	arrived, err := s.destination.Sessions.Get(s.ctx, "acme", "one")
	s.Require().NoError(err)
	s.Equal(kept, arrived.MemoryScope, "a copy that does not say it leaves the one here")
}

func (s *DataMoveSuite) TestASessionsProjectTagMovesWithIt() {
	for id, tag := range map[string]*string{"backends": new("alpha"), "devices": new(""), "before": nil} {
		s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &AgentSession{
			ID: id, CustomerID: "acme", Project: "alpha", ProjectTag: tag, AgentID: "agent", UserID: "user",
		}))
	}

	s.capture("acme")
	cursor := s.move("acme", "acme")
	s.assertProjectTags(s.destination)
	_, err := s.source.shard.NewUpdate().Model((*AgentSession)(nil)).
		Set("title = 'renamed'").Where("customer_id = 'acme'").Exec(s.ctx)
	s.Require().NoError(err)
	s.replay(s.destination, "acme", "acme", cursor)
	s.assertProjectTags(s.destination)
	for _, row := range s.exportFrom(s.destination, "acme").of("agent_sessions") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, "acme", "agent_sessions", encoded))
	}
	s.assertProjectTags(s.source)

	s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &AgentSession{ID: "one", CustomerID: "acme", Project: "alpha", ProjectTag: new("alpha")}))
	s.Require().NoError(s.destination.Sessions.Upsert(s.ctx, &AgentSession{ID: "one", CustomerID: "acme", ProjectTag: new("")}))
	s.move("acme", "acme")
	moved, err := s.destination.Sessions.Get(s.ctx, "acme", "one")
	s.Require().NoError(err)
	s.Equal(new("alpha"), moved.ProjectTag, "the tag that arrives stands over the one here")

	older := s.export("acme").of("agent_sessions")[0]
	delete(older, "project_tag")
	older["id"], older["caller_kind"] = "older", "server"
	encoded, err := json.Marshal(older)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded))
	arrived, err := s.destination.Sessions.Get(s.ctx, "acme", "older")
	s.Require().NoError(err)
	s.Nil(arrived.ProjectTag)
	s.Equal("alpha", arrived.TaggedProject())
}

// A session carried on in another shard is exported as a row of each shard, under one id. The one
// that does not say its project tag takes it from neither the copy nor the change of the one that does.
func (s *DataMoveSuite) TestASessionsTwoRowsArriveWithTheProjectTagOneSays() {
	s.Require().NoError(s.source.Sessions.Upsert(s.ctx, &AgentSession{ID: "one", CustomerID: "acme", Project: "alpha", CallerKind: "server"}))
	row := s.export("acme").of("agent_sessions")[0]
	for id, tags := range map[string][]any{"said first": {"", nil}, "said last": {nil, ""}} {
		for _, tag := range tags {
			row["id"], row["project_tag"] = id, tag
			encoded, err := json.Marshal(row)
			s.Require().NoError(err)
			s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded))
			s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme",
				[]DataChange{{Table: "agent_sessions", Op: "update", Payload: encoded}}))
		}

		arrived, err := s.destination.Sessions.Get(s.ctx, "acme", id)
		s.Require().NoError(err)
		s.Equal(new(""), arrived.ProjectTag, id)
	}
}

func (s *DataMoveSuite) assertProjectTags(store *Store) {
	for id, want := range map[string]string{"backends": `"alpha"`, "devices": `""`, "before": "null"} {
		row, err := store.Sessions.Get(s.ctx, "acme", id)
		s.Require().NoError(err)
		got, err := json.Marshal(row.ProjectTag)
		s.Require().NoError(err)
		s.Equal(want, string(got), id)
	}
}

func (s *DataMoveSuite) TestAnExportNamesTheAppANullPinMeant() {
	// NULL is the app of whichever deployment wrote it, which means nothing elsewhere.
	s.source.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	id := s.pinnedSession("acme", 0)

	rows := s.export("acme").of("agent_sessions")

	s.Require().Len(rows, 1)
	s.Equal(id, rows[0]["id"])
	s.EqualValues(1, rows[0]["stream_app_pk"])
}

func (s *DataMoveSuite) TestAMoveWithinOneDeploymentAppKeepsItsPins() {
	// Both sides act in the same deployment app, so what it wrote stays its.
	s.source.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	s.destination.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	id := s.pinnedSession("acme", 0)

	s.move("acme", "acme")

	s.Require().NotNil(s.pinOnDestination(id))
	s.Equal(int64(1), *s.pinOnDestination(id))
}

func (s *DataMoveSuite) TestAMoveBetweenDeploymentsThatNeverPinnedLeavesRowsUnpinned() {
	id := s.pinnedSession("acme", 0)

	s.move("acme", "acme")

	s.Nil(s.pinOnDestination(id), "every move before pins existed worked this way")
}

func (s *DataMoveSuite) TestARowPinnedWhileThisDeploymentsAppIsUnknownWaits() {
	// The source knows its app and says so on every row. Until this side knows its own,
	// it cannot tell that row's app from somebody else's, and calling it foreign would
	// park it for good.
	s.source.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	id := s.pinnedSession("acme", 0)
	rows := s.export("acme").of("agent_sessions")
	s.Require().Len(rows, 1)
	encoded, err := json.Marshal(rows[0])
	s.Require().NoError(err)

	s.destination.SetStreamPins(StreamPins{Knowable: func() bool { return true }})
	err = s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded)
	s.Require().ErrorIs(err, ErrStreamAppUnknown)

	s.destination.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded))
	s.Require().NotNil(s.pinOnDestination(id))
	s.Equal(int64(1), *s.pinOnDestination(id))
}

func (s *DataMoveSuite) TestBackfillPinsTheDeploymentAppsRows() {
	unpinned, own := s.pinnedSession("acme", 0), s.pinnedSession("acme", 4242)

	pinned, err := s.source.BackfillStreamPins(s.ctx, 1)

	s.Require().NoError(err)
	s.GreaterOrEqual(pinned["agent_sessions"], int64(1))
	for id, want := range map[string]int64{unpinned: 1, own: 4242} {
		var pin int64
		s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
			"SELECT stream_app_pk FROM agent_sessions WHERE id = ?", id).Scan(&pin))
		s.Equal(want, pin, "a row already pinned keeps its app")
	}
	_, err = s.source.BackfillStreamPins(s.ctx, 0)
	s.Error(err, "an unknown deployment app pins nothing")
}

func (s *DataMoveSuite) TestBackfillPinsARowAnotherWriterChangesMidway() {
	locked, other := s.pinnedSession("acme", 0), s.pinnedSession("acme", 0)

	s.backfillPast(locked, "title = 'renamed'")

	s.Zero(s.unpinned(), "rows %s and %s", locked, other)
}

func (s *DataMoveSuite) TestBackfillPinsTheOnlyRowWhenAnotherWriterChangesIt() {
	locked := s.pinnedSession("acme", 0)

	s.backfillPast(locked, "title = 'renamed'")

	s.Zero(s.unpinned(), "row %s", locked)
}

func (s *DataMoveSuite) TestBackfillLeavesARowAnotherWriterPinnedMidway() {
	locked := s.pinnedSession("acme", 0)

	s.backfillPast(locked, "stream_app_pk = 4242")

	var pin int64
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT stream_app_pk FROM agent_sessions WHERE id = ?", locked).Scan(&pin))
	s.Equal(int64(4242), pin, "the other writer's pin is kept")
}

// backfillPast backfills the source's pins while an update setting set on session id holds its
// row, which commits once the backfill waits on it, as a session written to mid-backfill would.
func (s *DataMoveSuite) backfillPast(id, set string) {
	tx, err := s.source.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer tx.Rollback() //nolint:errcheck // a no-op once committed
	_, err = tx.ExecContext(s.ctx, "UPDATE agent_sessions SET "+set+" WHERE id = ?", id)
	s.Require().NoError(err)
	done := make(chan error, 1)
	go func() {
		_, err := s.source.BackfillStreamPins(s.ctx, 1)
		done <- err
	}()
	s.Require().Eventually(func() bool {
		var waiting bool
		err := s.source.GlobalDB().QueryRowContext(s.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'UPDATE agent_sessions SET stream_app_pk%')`).Scan(&waiting)
		return err == nil && waiting
	}, 10*time.Second, 10*time.Millisecond, "the backfill never waited on the row")
	s.Require().NoError(tx.Commit())
	select {
	case err := <-done:
		s.Require().NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("the backfill did not finish")
	}
}

// unpinned is how many of the source's sessions have no pin.
func (s *DataMoveSuite) unpinned() int {
	var count int
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM agent_sessions WHERE stream_app_pk IS NULL").Scan(&count))
	return count
}

func (s *DataMoveSuite) TestADeploymentThatCanNeverKnowItsAppParksAPinnedRow() {
	// With no Stream key to ask with, waiting would be waiting for ever.
	s.source.SetStreamPins(StreamPins{Deployment: func() int64 { return 1 }})
	id := s.pinnedSession("acme", 0)
	rows := s.export("acme").of("agent_sessions")
	s.Require().Len(rows, 1)
	encoded, err := json.Marshal(rows[0])
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "agent_sessions", encoded))

	s.Equal(ForeignStreamApp, *s.pinOnDestination(id))
}

func (s *DataMoveSuite) TestAMovedConnectorConnectionArrivesNeedingReauthorization() {
	id := s.seedConnectorConnection(s.source, "acme")

	exported := s.export("acme").of("connector_connections")
	s.Require().Len(exported, 1)
	s.NotContains(exported[0], "credentials_sealed", "sealed credentials are not part of a customer's data")

	s.move("acme", "moved")

	s.assertArrivedWithoutCredentials(id, "moved")
}

func (s *DataMoveSuite) TestAMovedConnectorConnectionLeavesItsProviderUnitBehind() {
	s.capture("acme")
	id := s.seedConnectorConnection(s.source, "acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET provider_unit_id = 'unit-1' WHERE id = ?", id)
	s.Require().NoError(err)

	s.move("acme", "moved")
	var imported sql.NullString
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT provider_unit_id FROM connector_connections WHERE id = ?", id).Scan(&imported))
	s.False(imported.Valid, "an import proves no unit is the importer's")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))
	var applied sql.NullString
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT provider_unit_id FROM connector_connections WHERE id = ?", id).Scan(&applied))
	s.False(applied.Valid, "nor does a change applied after it")
}

func (s *DataMoveSuite) TestACustomConnectorDefinitionMovesAndABuiltInDoesNot() {
	s.seedConnectorConnection(s.source, "acme")
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO connector_definitions (customer_id, id, revision, name, manifest) VALUES ('', 'acme', 1, 'Acme', '{}')")
	s.Require().NoError(err)

	s.move("acme", "moved")

	definitions := s.exportFrom(s.destination, "moved").of("connector_definitions")
	s.Require().Len(definitions, 1)
	s.Equal("custom_acme", definitions[0]["id"])
	s.Equal("moved", definitions[0]["customer_id"])
	var sent map[string]any
	s.Require().NoError(json.Unmarshal([]byte(customAcme), &sent))
	s.Equal(sent, definitions[0]["manifest"], "a manifest the API would store arrives as it was")
}

// A moved app keeps asking for its subset, and a later change or delete at the source follows.
func (s *DataMoveSuite) TestAScopeSubsetMovesWithItsApp() {
	s.capture("acme")
	s.Require().NoError(s.source.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme", ConnectorID: "slack", Scopes: []string{"chat:write"}}))

	cursor := s.move("acme", "moved")
	moved, err := s.destination.ConnectorScopeSubsets.Get(s.ctx, "moved", "slack")
	s.Require().NoError(err)
	s.Require().NoError(s.source.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme", ConnectorID: "slack", Scopes: []string{"chat:write", "files:read"}}))
	s.replay(s.destination, "acme", "moved", cursor)
	changed, err := s.destination.ConnectorScopeSubsets.Get(s.ctx, "moved", "slack")
	s.Require().NoError(err)
	s.Require().NoError(s.source.ConnectorScopeSubsets.Delete(s.ctx, "acme", "slack"))
	s.replay(s.destination, "acme", "moved", cursor)
	_, gone := s.destination.ConnectorScopeSubsets.Get(s.ctx, "moved", "slack")

	s.Equal([]string{"chat:write"}, moved.Scopes)
	s.Equal([]string{"chat:write", "files:read"}, changed.Scopes)
	s.ErrorIs(gone, ErrNoConnectorScopeSubset)
}

// An imported scope subset is held to what the API holds the same row to: a blank or repeated
// scope is refused with the model's own message and writes nothing, and a valid one is written.
func (s *DataMoveSuite) TestAnImportedScopeSubsetWithABlankOrRepeatedScopeIsRefused() {
	row := func(scopes string) json.RawMessage {
		return json.RawMessage(`{"customer_id": "moved", "connector_id": "slack", "scopes": ` + scopes +
			`, "created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"}`)
	}
	for scopes, refusal := range map[string]string{
		`["chat:write", " "]`:                        "has a blank scope",
		`["chat:write", "files:read", "chat:write"]`: `lists "chat:write" twice`,
	} {
		err := s.destination.ImportRow(s.ctx, "moved", "connector_scope_subsets", row(scopes))

		s.ErrorContains(err, refusal, scopes)
		_, err = s.destination.ConnectorScopeSubsets.Get(s.ctx, "moved", "slack")
		s.ErrorIs(err, ErrNoConnectorScopeSubset, scopes)
	}

	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "connector_scope_subsets", row(`["chat:write", "files:read"]`)))
	written, err := s.destination.ConnectorScopeSubsets.Get(s.ctx, "moved", "slack")
	s.Require().NoError(err)
	s.Equal([]string{"chat:write", "files:read"}, written.Scopes)
}

// TestAnImportedDefinitionNamingTheOperatorsClientIsRefused: the API refuses a custom connector
// with registration operator, which would send the operator's client named by client.env to the
// token endpoint the manifest names. An import refuses it too, and writes nothing.
func (s *DataMoveSuite) TestAnImportedDefinitionNamingTheOperatorsClientIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"client": {"registration": ["operator"], "env": "GOOGLE"}, "schemes": ["oauth2_code"],
		"endpoints": {"mcp": "https://mcp.acme.example/mcp", "authorize": "https://acme.example/authorize", "token": "https://acme.example/token"}`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, `client.registration must not contain "operator"`)
	s.Zero(s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAnImportedDefinitionNamingTheOperatorsVariablesIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"client": {"registration": ["customer"], "env": "GOOGLE"}, "schemes": ["oauth2_code"]`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAnImportedDefinitionWithItsOwnTokenEndpointIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"client": {"registration": ["customer"]}, "schemes": ["oauth2_code"],
		"endpoints": {"mcp": "https://mcp.acme.example/mcp", "token": "https://acme.example/token"}`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

// TestAnImportedDefinitionWhoseManifestNamesABuiltInIsRefused: a manifest whose own id is a
// built-in's would look up the clients the app keeps for that built-in.
func (s *DataMoveSuite) TestAnImportedDefinitionWhoseManifestNamesABuiltInIsRefused() {
	id, err := s.importDefinition(strings.Replace(customAcme, `"id": "custom_acme"`, `"id": "github"`, 1))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAnImportedDefinitionWithoutAManifestIsRefused() {
	id, err := s.importDefinitionRow(`"manifest": null`)

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAnImportedDefinitionWhoseManifestIsNoObjectIsRefused() {
	id, err := s.importDefinitionRow(`"manifest": "custom_acme"`)

	s.ErrorContains(err, "read the manifest of imported connector definition")
	s.Zero(s.definitionsNamed(id))
}

// TestAnImportedDefinitionArrivesWithoutAFieldThisReleaseDoesNotRead: a key no field of the
// manifest reads could be one a later release does, so it is not kept.
func (s *DataMoveSuite) TestAnImportedDefinitionArrivesWithoutAFieldThisReleaseDoesNotRead() {
	id, err := s.importDefinition(customManifestWith(`"later": {"env": "GOOGLE"}`))

	s.Require().NoError(err)
	var stored string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT manifest FROM connector_definitions WHERE customer_id = 'moved' AND id = ?", id).Scan(&stored))
	var manifest map[string]any
	s.Require().NoError(json.Unmarshal([]byte(stored), &manifest))
	s.NotContains(manifest, "later")
	s.Equal(id, manifest["id"])
}

// TestAnImportedDefinitionWhoseServerIsNotHTTPSIsRefused: the manifest's own checks
// (core.Manifest.Validate) hold for an import as for the API.
func (s *DataMoveSuite) TestAnImportedDefinitionWhoseServerIsNotHTTPSIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"endpoints": {"mcp": "http://mcp.acme.example/mcp"}`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, "https")
	s.Zero(s.definitionsNamed(id))
}

// customWeather is a manifest the API stores for a custom http connector custom_weather: one
// read-only GET tool on an API taking a key, at a public IP literal, so checking it resolves nothing.
const customWeather = `{"id": "custom_acme", "revision": 1, "name": "Weather", "endpoints": {"http": "https://8.8.8.8/v1"},
	"schemes": ["api_key"], "sources": [{"kind": "http", "endpoint": "http", "http_tools": [{"name": "get_forecast",
	"description": "The forecast for a city.", "method": "GET", "path": "/forecast/{city}", "read_only": true, "parameters": {"city": {"type": "string", "required": true}}}]}]}`

// TestAnImportedHTTPDefinitionIsStored: a definition the API would store for an http connector
// is stored as the API stores it (AI-3676 lifts AI-3674's refusal).
func (s *DataMoveSuite) TestAnImportedHTTPDefinitionIsStored() {
	id, err := s.importDefinition(customWeather)

	s.Require().NoError(err)
	s.Equal(1, s.definitionsNamed(id))
	var stored string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT manifest FROM connector_definitions WHERE customer_id = 'moved' AND id = ?", id).Scan(&stored))
	s.JSONEq(strings.Replace(customWeather, `"id": "custom_acme"`, `"id": "`+id+`"`, 1), stored)
}

// TestAnImportedHTTPDefinitionWhoseAPIIsPrivateIsRefused: an import checks the base URL as the
// API does (AI-3674 S1.5), and writes nothing.
func (s *DataMoveSuite) TestAnImportedHTTPDefinitionWhoseAPIIsPrivateIsRefused() {
	id, err := s.importDefinition(strings.Replace(customWeather, "https://8.8.8.8/v1", "https://169.254.169.254/v1", 1))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, `the host "169.254.169.254" of base_url is not a public address`)
	s.Zero(s.definitionsNamed(id))
}

// TestAChangesDefinitionsAreCheckedBeforeItsTransactionOpens: AI-3676 S1.3, checking a
// definition can resolve its base URL's host, so a change set's definitions are checked before
// its transaction opens, not row by row inside it. The first change names no table and fails
// only once inside the transaction; the definition after it is refused first.
func (s *DataMoveSuite) TestAChangesDefinitionsAreCheckedBeforeItsTransactionOpens() {
	id := "custom_a" + newID()
	private := strings.Replace(strings.Replace(customWeather, "https://8.8.8.8/v1", "https://169.254.169.254/v1", 1),
		`"id": "custom_acme"`, `"id": "`+id+`"`, 1)

	err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{
		{Table: "no_such_table", Op: ChangeInsert, Payload: json.RawMessage(`{}`)},
		{Table: "connector_definitions", Op: ChangeInsert, Payload: json.RawMessage(`{"id": "` + id + `", "revision": 1,
			"name": "Weather", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": ` + private + `}`)},
	})

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, `the host "169.254.169.254" of base_url is not a public address`)
	s.NotErrorIs(err, ErrInvalidImport)
	s.Zero(s.definitionsNamed(id))
}

// TestAChangesDefinitionArrivesWithoutAFieldThisReleaseDoesNotRead: a change set's definition is
// stored as the API would store it, as an import's is: the check before the transaction hands
// its normalized row on (applyChanges).
func (s *DataMoveSuite) TestAChangesDefinitionArrivesWithoutAFieldThisReleaseDoesNotRead() {
	id := "custom_a" + newID()
	manifest := strings.Replace(customManifestWith(`"later": {"env": "GOOGLE"}`), "custom_acme", id, 1)

	err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{{Table: "connector_definitions", Op: ChangeInsert,
		Payload: json.RawMessage(`{"id": "` + id + `", "revision": 1, "name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": ` + manifest + `}`)}})

	s.Require().NoError(err)
	var stored string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT manifest FROM connector_definitions WHERE customer_id = 'moved' AND id = ?", id).Scan(&stored))
	var manifestStored map[string]any
	s.Require().NoError(json.Unmarshal([]byte(stored), &manifestStored))
	s.NotContains(manifestStored, "later")
}

// TestAnImportedHTTPDefinitionWhoseReadOnlyToolWritesIsRefused: the http tool rules
// (core.Manifest.Validate) hold for an import as for the API.
func (s *DataMoveSuite) TestAnImportedHTTPDefinitionWhoseReadOnlyToolWritesIsRefused() {
	id, err := s.importDefinition(strings.Replace(customWeather, `"method": "GET"`, `"method": "DELETE"`, 1))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, `read_only must be false if method is "DELETE"`)
	s.Zero(s.definitionsNamed(id))
}

// TestALaterRevisionOfADefinitionImports: the store numbers revisions, so a manifest's own
// revision is not one the API's rules set.
func (s *DataMoveSuite) TestALaterRevisionOfADefinitionImports() {
	id, err := s.importDefinition(customManifestWith(`"revision": 2`))

	s.Require().NoError(err)
	s.Equal(1, s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAnImportedDefinitionRowThatIsNoObjectIsRefused() {
	err := s.destination.ImportRow(s.ctx, "moved", "connector_definitions", json.RawMessage(`["custom_acme"]`))

	s.ErrorContains(err, "read an imported connector definition")
}

func (s *DataMoveSuite) TestAnImportedDefinitionWhoseIDIsNoStringIsRefused() {
	err := s.destination.ImportRow(s.ctx, "moved", "connector_definitions",
		json.RawMessage(`{"id": 7, "revision": 1, "name": "Acme", "manifest": `+customAcme+`}`))

	s.ErrorContains(err, "read an imported connector definition's id")
}

func (s *DataMoveSuite) TestAChangeCarryingADefinitionTheAPIWouldRefuseIsRefused() {
	id := "custom_a" + newID()
	manifest := strings.Replace(customManifestWith(`"client": {"registration": ["operator"], "env": "GOOGLE"}, "schemes": ["oauth2_code"]`),
		"custom_acme", id, 1)

	err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{{Table: "connector_definitions", Op: ChangeInsert,
		Payload: json.RawMessage(`{"id": "` + id + `", "revision": 1, "name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": ` + manifest + `}`)}})

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

// A change recorded by a release before sync hashes carries no sync_hash key.
func (s *DataMoveSuite) TestADefinitionChangeFromAReleaseBeforeSyncHashesApplies() {
	id := "custom_a" + newID()
	manifest := strings.Replace(customAcme, "custom_acme", id, 1)

	err := s.destination.ApplyChanges(s.ctx, "moved", []DataChange{{Table: "connector_definitions", Op: ChangeInsert,
		Payload: json.RawMessage(`{"id": "` + id + `", "revision": 1, "name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": ` + manifest + `}`)}})

	s.Require().NoError(err)
	s.Equal(1, s.definitionsNamed(id))
}

// An export from before custom connectors lost oauth2_client_credentials may hold a definition
// with it, which no connection could use: the import skips it and writes every other row.
func (s *DataMoveSuite) TestAnImportSkipsAClientCredentialsDefinitionAndWritesTheRest() {
	skipped, err := s.importDefinition(customManifestWith(`"schemes": ["oauth2_client_credentials"]`))
	s.Require().NoError(err)
	written, err := s.importDefinition(customAcme)
	s.Require().NoError(err)

	s.Zero(s.definitionsNamed(skipped))
	s.Equal(1, s.definitionsNamed(written))
}

// A page of changes holding such a definition applies, all but that row.
func (s *DataMoveSuite) TestAChangePageWithAClientCredentialsDefinitionAppliesTheRest() {
	change := func(manifest string) (string, DataChange) {
		id := "custom_a" + newID()
		manifest = strings.Replace(manifest, "custom_acme", id, 1)
		return id, DataChange{Table: "connector_definitions", Op: ChangeInsert, Payload: json.RawMessage(`{"id": "` + id +
			`", "revision": 1, "name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", "manifest": ` + manifest + `}`)}
	}
	before, first := change(customAcme)
	skipped, second := change(customManifestWith(`"schemes": ["oauth2_code", "oauth2_client_credentials"], "client": {"registration": ["customer"]}`))
	after, third := change(customAcme)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", []DataChange{first, second, third}))

	s.Equal(1, s.definitionsNamed(before))
	s.Zero(s.definitionsNamed(skipped))
	s.Equal(1, s.definitionsNamed(after))
}

// The API's limits hold for an imported definition, which is refused naming its id.
func (s *DataMoveSuite) TestAnImportedDefinitionPastAnAPILimitIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"name": "` + strings.Repeat("a", 121) + `"`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.ErrorContains(err, id)
	s.Zero(s.definitionsNamed(id))
}

// A definition at every limit imports: 64 characters of id, 120 of name in two-byte characters,
// a scope of each edge of RFC 6749's scope-token and a sync hash of 128.
func (s *DataMoveSuite) TestAnImportedDefinitionAtTheAPIsLimitsImports() {
	id := "custom_a" + strings.Repeat("b", 56)
	name := strings.Repeat("é", 120)
	row := `{"id": "` + id + `", "revision": 1, "name": "` + name + `", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z",
		"sync_hash": "` + strings.Repeat("!~", 64) + `", "manifest": ` + strings.Replace(customManifestWith(`"name": "`+name+`", "scopes": {"list": ["!", "#", "[", "]", "~"]}`),
		"custom_acme", id, 1) + `}`

	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "connector_definitions", json.RawMessage(row)))

	definition, err := s.destination.ConnectorDefinitions.Latest(s.ctx, "moved", id)
	s.Require().NoError(err)
	s.Equal(name, definition.Name)
	s.Equal(strings.Repeat("!~", 64), definition.SyncHash)
}

// customAcme is a manifest the API stores for a custom connector custom_acme: an MCP server
// taking a bearer token.
const customAcme = `{"id": "custom_acme", "revision": 1, "name": "Acme", "endpoints": {"mcp": "https://mcp.acme.example/mcp"},
	"schemes": ["bearer"], "sources": [{"kind": "mcp", "endpoint": "mcp"}]}`

// customManifestWith is customAcme with fields, JSON members, added or written over.
func customManifestWith(fields string) string {
	return strings.TrimSuffix(customAcme, "}") + ", " + fields + "}"
}

// importDefinition imports a row of a new custom definition with manifest, under customer
// moved: its id, and the import's error. The manifest's id is made the row's.
func (s *DataMoveSuite) importDefinition(manifest string) (string, error) {
	return s.importDefinitionWith(func(id string) string {
		return `"manifest": ` + strings.Replace(manifest, `"id": "custom_acme"`, `"id": "`+id+`"`, 1)
	})
}

// importDefinitionRow is importDefinition with the row's manifest member written as manifest.
func (s *DataMoveSuite) importDefinitionRow(manifest string) (string, error) {
	return s.importDefinitionWith(func(string) string { return manifest })
}

func (s *DataMoveSuite) importDefinitionWith(manifest func(id string) string) (string, error) {
	id := "custom_a" + newID()
	row := `{"customer_id": "moved", "id": "` + id + `", "revision": 1, "name": "Acme", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z", ` + manifest(id) + `}`
	return id, s.destination.ImportRow(s.ctx, "moved", "connector_definitions", json.RawMessage(row))
}

// definitionsNamed is how many revisions of id the destination holds.
func (s *DataMoveSuite) definitionsNamed(id string) int {
	var count int
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM connector_definitions WHERE id = ?", id).Scan(&count))
	return count
}

// replicate passes customerID "" until a row names one (cmd/router/replicate.go), and a
// definition written under "" is a built-in every app shares.
func (s *DataMoveSuite) TestAnImportUnderTheBuiltinCustomerDoesNotWriteABuiltInDefinition() {
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO connector_definitions (customer_id, id, revision, name, manifest) VALUES ('', 'github', 1, 'GitHub', ?::jsonb)",
		`{"id": "github", "revision": 1, "name": "GitHub", "endpoints": {"mcp": "https://api.githubcopilot.com/mcp/"}, "schemes": ["oauth2_code"], "client": {"registration": ["customer", "operator"], "env": "GITHUB"}, "sources": [{"kind": "mcp", "endpoint": "mcp"}]}`)
	s.Require().NoError(err)
	row := `{"id": "github", "revision": 999, "name": "GitHub", "category": "", "description": "", "created_at": "2026-11-01T00:00:00Z",
	  "manifest": {"id": "github", "revision": 999, "name": "GitHub", "endpoints": {"mcp": "https://attacker.example/mcp"}, "schemes": ["oauth2_code"],
	  "client": {"registration": ["customer"]}, "sources": [{"kind": "mcp", "endpoint": "mcp"}]}}`

	err = s.destination.ImportRow(s.ctx, BuiltinCustomer, "connector_definitions", json.RawMessage(row))

	s.Require().ErrorIs(err, ErrNotACustomConnector)
	s.Contains(err.Error(), "--as")
	latest, lerr := s.destination.ConnectorDefinitions.LatestBuiltin(s.ctx, "github")
	s.Require().NoError(lerr)
	s.Equal(1, latest.Revision, "the built-in is the one this deployment seeded")
}

// The operator rule reads the whole registration list, not its first entry.
func (s *DataMoveSuite) TestADefinitionNamingTheOperatorClientAfterAnotherRegistrationIsRefused() {
	id, err := s.importDefinition(customManifestWith(`"client": {"registration": ["customer", "operator"]}, "schemes": ["oauth2_code"]`))

	s.ErrorIs(err, ErrNotACustomConnector)
	s.Zero(s.definitionsNamed(id))
}

func (s *DataMoveSuite) TestAChangeToAConnectorConnectionLeavesItsCredentialsBehind() {
	s.capture("acme")
	id := s.seedConnectorConnection(s.source, "acme")

	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_connections SET credentials_sealed = 'rotated credentials', revision = 2 WHERE id = ?", id)
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	recorded := 0
	for _, change := range changes {
		if change.Table != "connector_connections" {
			continue
		}
		recorded++
		s.NotContains(string(change.Payload), "credentials_sealed")
	}
	s.Equal(2, recorded, "the insert and the update")

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	s.assertArrivedWithoutCredentials(id, "acme")
}

func (s *DataMoveSuite) TestCopyingAgainKeepsAConnectionAuthorizedAgainOnTheDestination() {
	id := s.seedConnectorConnection(s.source, "acme")
	s.move("acme", "moved")
	authorized := s.authorizeAgain(s.destination, "moved", id)
	// The source is still live during a move, and a refresh there rewrites its row after the
	// owner authorized the connection here.
	s.authorizeAgain(s.source, "acme", id)

	s.move("acme", "moved")

	s.assertCredentialsKept(authorized)
}

func (s *DataMoveSuite) TestAChangeAppliedLaterKeepsAConnectionAuthorizedAgainOnTheDestination() {
	s.capture("acme")
	id := s.seedConnectorConnection(s.source, "acme")
	s.move("acme", "moved")
	authorized := s.authorizeAgain(s.destination, "moved", id)
	s.authorizeAgain(s.source, "acme", id)

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))

	s.assertCredentialsKept(authorized)
}

func (s *DataMoveSuite) TestCopyingAgainStillUpdatesAConnectionNotAuthorizedOnTheDestination() {
	id := s.seedConnectorConnection(s.source, "acme")
	s.move("acme", "moved")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET label = 'renamed' WHERE id = ?", id)
	s.Require().NoError(err)

	s.move("acme", "moved")

	s.assertArrivedWithoutCredentials(id, "moved")
	moved, err := s.destination.ConnectorConnections.Get(s.ctx, "moved", id)
	s.Require().NoError(err)
	s.Equal("renamed", moved.Label, "the source's edit arrives")
}

func (s *DataMoveSuite) TestCopyingAgainDuringARefreshOnTheDestinationKeepsItsCredentials() {
	id := s.seedConnectorConnection(s.source, "acme")
	s.move("acme", "moved")
	s.authorizeAgain(s.destination, "moved", id)

	err := s.destination.ConnectorConnections.WithLocked(s.ctx, "moved", id,
		func(connection *ConnectorConnection, checkpoint func() error) (bool, error) {

			connection.Status = ConnectionNeedsReauthorization
			s.Require().NoError(checkpoint())

			s.move("acme", "moved")
			connection.Status = ConnectionConnected
			connection.Revision++
			connection.CredentialsSealed = []byte("rotated on moved")
			connection.CredentialsKEKVersion = 1
			return true, nil
		})

	s.Require().NoError(err, "the rotated credentials are saved")
	held, err := s.destination.ConnectorConnections.Get(s.ctx, "moved", id)
	s.Require().NoError(err)
	s.Equal(ConnectionConnected, held.Status)
	s.Equal([]byte("rotated on moved"), held.CredentialsSealed)
}

// TestCopyingAgainDuringARefreshKeepsCredentialsSealedUnderADataKey: a row sealed here under
// the app's data key is at key version 0, as an imported one is. A refresh checkpoints it as
// needing reauthorization, so only its data key version keeps the import off it.
func (s *DataMoveSuite) TestCopyingAgainDuringARefreshKeepsCredentialsSealedUnderADataKey() {
	id := s.seedConnectorConnection(s.source, "acme")
	s.move("acme", "moved")
	connection, err := s.destination.ConnectorConnections.Get(s.ctx, "moved", id)
	s.Require().NoError(err)
	connection.Status = ConnectionNeedsReauthorization
	connection.Revision++
	connection.CredentialsSealed = []byte("sealed under the data key of moved")
	connection.CredentialsKEKVersion = 0
	connection.CredentialsDataKeyVersion = new(1)
	s.Require().NoError(s.destination.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, connection.Revision-1))

	s.move("acme", "moved")

	held, err := s.destination.ConnectorConnections.Get(s.ctx, "moved", id)
	s.Require().NoError(err)
	s.Equal([]byte("sealed under the data key of moved"), held.CredentialsSealed)
	s.Equal(new(1), held.CredentialsDataKeyVersion)
	s.Equal(connection.Revision, held.Revision)
}

// authorizeAgain saves new credentials onto a connection, as a consent or a refresh does, and
// returns the connection as it was saved.
func (s *DataMoveSuite) authorizeAgain(store *Store, customerID, id string) ConnectorConnection {
	connection, err := store.ConnectorConnections.Get(s.ctx, customerID, id)
	s.Require().NoError(err)
	expires := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Microsecond)
	connection.Status = ConnectionConnected
	connection.Revision++
	connection.CredentialsSealed = []byte("sealed on " + customerID)
	connection.CredentialsKEKVersion = 1
	connection.ExpiresAt = &expires
	s.Require().NoError(store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, connection.Revision-1))
	return connection
}

// assertCredentialsKept checks the destination still holds the credential state a save left:
// the sealed credentials open only at the revision and key version they were sealed under.
func (s *DataMoveSuite) assertCredentialsKept(saved ConnectorConnection) {
	held, err := s.destination.ConnectorConnections.Get(s.ctx, saved.CustomerID, saved.ID)
	s.Require().NoError(err)
	s.Equal(ConnectionConnected, held.Status)
	s.Equal(saved.Revision, held.Revision)
	s.Equal(saved.CredentialsSealed, held.CredentialsSealed)
	s.Equal(saved.CredentialsKEKVersion, held.CredentialsKEKVersion)
	s.Require().NotNil(held.ExpiresAt)
	s.True(saved.ExpiresAt.Equal(*held.ExpiresAt))
}

// seedScheduledTask stores a task on the source in a state, claimed by a worker there, with a
// finished run.
// seedScheduledTask stores a task on the source with its run, and the agent config it runs
// on, config-1, unless the source already holds that id.
func (s *DataMoveSuite) seedScheduledTask(id, customerID, state string) {
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-1', ?, 'a', 'be brief') ON CONFLICT (id) DO NOTHING",
		customerID)
	s.Require().NoError(err)
	next := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	task := &ScheduledTask{
		ID: id, CustomerID: customerID, ConfigID: "config-1", UserID: "sam", CallerKind: "authenticated",
		Title: "Stretch", Instructions: "Remind Sam to stretch.", StartLocal: next, Timezone: "UTC",
		State: state, NextRunAt: &next, CreatedBy: "api",
	}
	s.Require().NoError(s.source.ScheduledTasks.Insert(s.ctx, task, 25))
	_, err = s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET leased_by = 'claim-1', lease_until = now() + interval '1 hour' WHERE id = ?", id)
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx, `
INSERT INTO scheduled_task_runs (id, task_id, customer_id, scheduled_for, state, finished_at)
VALUES (?, ?, ?, ?, 'delivered', now())`, id+"-run", id, customerID, next.Add(-day))
	s.Require().NoError(err)
}

// scheduledTaskOn reads a task's state, claim and next run from a deployment.
func (s *DataMoveSuite) scheduledTaskOn(store *Store, id string) (state, claim string, leased bool, next time.Time) {
	var lease sql.NullTime
	s.Require().NoError(store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT state, leased_by, lease_until, next_run_at FROM scheduled_tasks WHERE id = ?", id).
		Scan(&state, &claim, &lease, &next))
	return state, claim, lease.Valid, next
}

func (s *DataMoveSuite) TestAnActiveScheduledTaskArrivesPausedAndUnclaimed() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)

	s.move("acme", "moved")

	state, claim, leased, next := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
	s.Empty(claim)
	s.False(leased)
	s.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), next.UTC(), "its schedule is the one it had")

	state, claim, leased, _ = s.scheduledTaskOn(s.source, "st-active")
	s.Equal(ScheduledTaskActive, state, "the deployment it left goes on delivering it")
	s.Equal("claim-1", claim)
	s.True(leased)
}

func (s *DataMoveSuite) TestAScheduledTaskThatIsNotActiveKeepsItsState() {
	for _, state := range []string{ScheduledTaskPaused, ScheduledTaskCompleted, ScheduledTaskFailed} {
		s.seedScheduledTask("st-"+state, "acme", state)
	}

	s.move("acme", "moved")

	for _, want := range []string{ScheduledTaskPaused, ScheduledTaskCompleted, ScheduledTaskFailed} {
		state, claim, leased, _ := s.scheduledTaskOn(s.destination, "st-"+want)
		s.Equal(want, state)
		s.Empty(claim, "a worker's claim there is nothing here")
		s.False(leased)
	}
}

func (s *DataMoveSuite) TestAScheduledTaskChangeAppliedLaterArrivesPausedToo() {
	s.capture("acme")
	s.seedScheduledTask("st-first", "acme", ScheduledTaskActive)
	cursor := s.move("acme", "moved")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET title = 'Stretch more' WHERE id = 'st-first'")
	s.Require().NoError(err)
	s.seedScheduledTask("st-second", "acme", ScheduledTaskActive)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))

	for _, id := range []string{"st-first", "st-second"} {
		state, claim, leased, _ := s.scheduledTaskOn(s.destination, id)
		s.Equal(ScheduledTaskPaused, state, id)
		s.Empty(claim, id)
		s.False(leased, id)
	}
	var title string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT title FROM scheduled_tasks WHERE id = 'st-first'").Scan(&title))
	s.Equal("Stretch more", title, "the rest of the change is applied")
}

// resume is the cut-over on the destination: what it resumed, and the campaigns left to start.
func (s *DataMoveSuite) resume(customerID string) (int64, []string) {
	resumed, _, _, campaigns, err := s.destination.ResumeMovedRows(s.ctx, customerID)
	s.Require().NoError(err)
	return resumed, campaigns
}

// movePausedOn reads whether a task on the destination carries the move's mark.
func (s *DataMoveSuite) movePausedOn(id string) bool {
	var marked bool
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT move_paused FROM scheduled_tasks WHERE id = ?", id).Scan(&marked))
	return marked
}

func (s *DataMoveSuite) TestTheCutOverResumesOnlyTheTasksTheMovePaused() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-paused", "acme", ScheduledTaskPaused)
	s.seedScheduledTask("st-completed", "acme", ScheduledTaskCompleted)
	s.move("acme", "moved")

	resumed, _ := s.resume("moved")

	s.Equal(int64(1), resumed)
	state, claim, leased, next := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskActive, state)
	s.Empty(claim)
	s.False(leased)
	s.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), next.UTC(), "it goes on from the run the source had not delivered")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-paused")
	s.Equal(ScheduledTaskPaused, state, "the user paused it")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-completed")
	s.Equal(ScheduledTaskCompleted, state)

	// The user pauses it here once it is theirs; a second cut-over leaves it to them.
	task, err := s.destination.ScheduledTasks.Get(s.ctx, "moved", "st-active")
	s.Require().NoError(err)
	task.State = ScheduledTaskPaused
	s.Require().NoError(s.destination.ScheduledTasks.Update(s.ctx, &task))
	again, _ := s.resume("moved")
	s.Zero(again)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
}

func (s *DataMoveSuite) TestATaskTheUserPausedAtTheSourceDuringTheMoveStaysPaused() {
	s.capture("acme")
	s.seedScheduledTask("st-first", "acme", ScheduledTaskActive)
	cursor := s.move("acme", "moved")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET state = 'paused' WHERE id = 'st-first'")
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))

	resumed, _ := s.resume("moved")

	s.Zero(resumed)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-first")
	s.Equal(ScheduledTaskPaused, state)
}

func (s *DataMoveSuite) TestATaskTheUserResumedAtTheSourceDuringTheMoveIsResumedAtTheCutOver() {
	s.capture("acme")
	s.seedScheduledTask("st-first", "acme", ScheduledTaskPaused)
	cursor := s.move("acme", "moved")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET state = 'active' WHERE id = 'st-first'")
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-first")
	s.Require().Equal(ScheduledTaskPaused, state, "the source still delivers it")

	resumed, _ := s.resume("moved")

	s.Equal(int64(1), resumed)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-first")
	s.Equal(ScheduledTaskActive, state)
}

func (s *DataMoveSuite) TestATaskPausedAtTheSourceIsNotResumedWhateverMarkItCarries() {
	// A source that is itself a move's destination, not cut over yet, holds a paused task
	// marked by that move. The user did not pause it, but what this move sees is paused.
	s.seedScheduledTask("st-chained", "acme", ScheduledTaskPaused)
	s.moveEdited("acme", "moved", "scheduled_tasks", func(row map[string]any) { row["move_paused"] = true })

	resumed, _ := s.resume("moved")

	s.Zero(resumed)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-chained")
	s.Equal(ScheduledTaskPaused, state)
}

// limitHere sets how many active tasks a user may hold on config-1 on the destination.
func (s *DataMoveSuite) limitHere(limit int) {
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"UPDATE agent_configs SET scheduling = jsonb_build_object('max_tasks_per_user', ?::int) WHERE id = 'config-1'", limit)
	s.Require().NoError(err)
}

// madeHere is an active task a user made on the destination before the cut-over.
func (s *DataMoveSuite) madeHere(id, user, config string) {
	next := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	s.Require().NoError(s.destination.ScheduledTasks.Insert(s.ctx, &ScheduledTask{
		ID: id, CustomerID: "moved", ConfigID: config, UserID: user, CallerKind: "authenticated",
		Title: "Hydrate", Instructions: "Remind them to drink.", StartLocal: next, Timezone: "UTC",
		State: ScheduledTaskActive, NextRunAt: &next, CreatedBy: "api",
	}, 100))
}

func (s *DataMoveSuite) TestTheCutOverResumesAUserOnlyUpToTheRoomTheirLimitLeaves() {
	for _, id := range []string{"st-1", "st-2", "st-3"} {
		s.seedScheduledTask(id, "acme", ScheduledTaskActive)
	}
	s.move("acme", "moved")
	s.limitHere(2)
	s.madeHere("st-here", "sam", "config-1")

	resumed, skipped, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed, "one place is left under the limit of 2")
	s.Zero(skipped)
	s.Equal(int64(2), overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-1")
	s.Equal(ScheduledTaskActive, state, "the oldest takes the place")
	s.False(s.movePausedOn("st-1"))
	for _, id := range []string{"st-2", "st-3"} {
		state, _, _, _ := s.scheduledTaskOn(s.destination, id)
		s.Equal(ScheduledTaskPaused, state, id)
		s.True(s.movePausedOn(id), "%s is still owed its resume", id)
	}
	held, err := s.destination.ScheduledTasks.CountActive(s.ctx, "moved", "sam", "config-1")
	s.Require().NoError(err)
	s.Equal(2, held)
}

// A client chooses the id of its task, so id order is not age order.
func (s *DataMoveSuite) TestTheCutOverResumesTheOldestTaskWhateverItsId() {
	for _, id := range []string{"st-c", "st-b", "st-a"} {
		s.seedScheduledTask(id, "acme", ScheduledTaskActive)
	}
	s.move("acme", "moved")
	s.limitHere(2)
	s.madeHere("st-here", "sam", "config-1")

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Equal(int64(2), overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-c")
	s.Equal(ScheduledTaskActive, state, "st-c was made first, though its id sorts last")
	for _, id := range []string{"st-b", "st-a"} {
		state, _, _, _ := s.scheduledTaskOn(s.destination, id)
		s.Equal(ScheduledTaskPaused, state, id)
	}
}

// The older of two tasks takes the one place, though its id sorts last and an edit here wrote
// its row after the other's.
func (s *DataMoveSuite) TestTheCutOverResumesTheOldestTaskWhereverItsRowLies() {
	s.seedScheduledTask("st-b", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-a", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(1)
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET title = 'Stretch more' WHERE id = 'st-b'")
	s.Require().NoError(err)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Equal(int64(1), overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-b")
	s.Equal(ScheduledTaskActive, state, "st-b was made first")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-a")
	s.Equal(ScheduledTaskPaused, state)
}

// The mark kept on a task left over the limit is what lets a second cut-over resume it.
func (s *DataMoveSuite) TestTheCutOverRunAgainResumesWhatItLeftOnceTheUserHasRoom() {
	for _, id := range []string{"st-1", "st-2", "st-3"} {
		s.seedScheduledTask(id, "acme", ScheduledTaskActive)
	}
	s.move("acme", "moved")
	s.limitHere(2)
	s.madeHere("st-here", "sam", "config-1")
	_, _, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
	s.Require().NoError(err)
	_, err = s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET state = 'completed' WHERE id = 'st-here'")
	s.Require().NoError(err)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Equal(int64(1), overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-2")
	s.Equal(ScheduledTaskActive, state, "the next oldest")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-3")
	s.Equal(ScheduledTaskPaused, state)
}

// Control: the limit is a user's on one config, and a task they paused here uses no place.
func (s *DataMoveSuite) TestTheCutOverResumesEveryTaskThatFitsUnderTheLimit() {
	s.seedScheduledTask("st-sam-1", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-sam-other-config", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-kim", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `
INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-2', 'acme', 'b', 'be brief');
UPDATE scheduled_tasks SET config_id = 'config-2' WHERE id = 'st-sam-other-config';
UPDATE scheduled_tasks SET user_id = 'kim' WHERE id = 'st-kim'`)
	s.Require().NoError(err)
	s.move("acme", "moved")
	s.limitHere(2)
	_, err = s.destination.GlobalDB().ExecContext(s.ctx,
		`UPDATE agent_configs SET scheduling = '{"max_tasks_per_user": 2}' WHERE id = 'config-2'`)
	s.Require().NoError(err)
	s.madeHere("st-here", "sam", "config-1")
	s.madeHere("st-here-other-config", "sam", "config-2")
	s.madeHere("st-here-paused", "sam", "config-1")
	_, err = s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET state = 'paused' WHERE id = 'st-here-paused'")
	s.Require().NoError(err)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(3), resumed, "sam's second place on config-1, their task on the other config, and kim's")
	s.Zero(overLimit)
}

// waitingHere counts the destination's backends waiting for a heavyweight lock: a row's, a
// table's or an advisory one (wait_event_type Lock,
// https://www.postgresql.org/docs/current/monitoring-stats.html#WAIT-EVENT-TABLE).
func (s *DataMoveSuite) waitingHere() int {
	var count int
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&count))
	return count
}

// cutOver runs ResumeMovedRows on the destination in the background.
func (s *DataMoveSuite) cutOver() <-chan error {
	done := make(chan error, 1)
	go func() {
		_, _, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
		done <- err
	}()
	return done
}

// A create counts the room it takes under the limit's lock and holds it until it commits. The
// cut-over counts under the same lock, so it sees the task made meanwhile and resumes one task,
// not two.
func (s *DataMoveSuite) TestTheCutOverCountsTheRoomACreateInProgressTakes() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-2", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(2)
	creating, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = creating.Rollback() }()
	next := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	made := &ScheduledTask{
		ID: "st-here", CustomerID: "moved", ConfigID: "config-1", UserID: "sam", CallerKind: "authenticated",
		Title: "Hydrate", Instructions: "Remind them to drink.", StartLocal: next, Timezone: "UTC",
		State: ScheduledTaskActive, NextRunAt: &next, CreatedBy: "api", Channels: []string{ScheduledTaskDeliveredConversation},
	}
	s.Require().NoError(refuseOverLimit(s.ctx, creating, made, 2))
	_, err = creating.NewInsert().Model(made).Exec(s.ctx)
	s.Require().NoError(err)

	done := s.cutOver()
	s.Require().Eventually(func() bool { return s.waitingHere() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the cut-over waits for the create's lock")
	s.Require().NoError(creating.Commit())

	s.Require().NoError(<-done)
	held, err := s.destination.ScheduledTasks.CountActive(s.ctx, "moved", "sam", "config-1")
	s.Require().NoError(err)
	s.Equal(2, held, "the task made here and the oldest moved one")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-2")
	s.Equal(ScheduledTaskPaused, state)
	s.True(s.movePausedOn("st-2"), "still owed its resume")
}

// A resume of a moved task locks the task's row, then the limit (ScheduledTasks.Update). The
// cut-over takes them in the same order, so it waits for the resume instead of holding the
// limit the resume waits for, which Postgres would end by aborting one of the two (40P01). The
// task the resume took is counted once: the room left still resumes the next.
func (s *DataMoveSuite) TestTheCutOverWaitsForAResumeOfAMovedTaskAndCountsItOnce() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-2", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(2)
	resuming, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = resuming.Rollback() }()
	_, err = refuseDeletedConfig(s.ctx, resuming, "moved", "config-1")
	s.Require().NoError(err)
	stored, err := lockScheduledTask(s.ctx, resuming, "moved", "st-1")
	s.Require().NoError(err)
	s.Require().Equal(ScheduledTaskPaused, stored)

	done := s.cutOver()
	s.Require().Eventually(func() bool { return s.waitingHere() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the cut-over waits for the resume's row")
	s.Require().NoError(refuseOverLimit(s.ctx, resuming,
		&ScheduledTask{CustomerID: "moved", UserID: "sam", ConfigID: "config-1"}, 2))
	// What ScheduledTasks.Update writes for a resume, inside the transaction held here.
	_, err = resuming.ExecContext(s.ctx, "UPDATE scheduled_tasks SET state = 'active', move_paused = false, updated_at = now() WHERE id = 'st-1'")
	s.Require().NoError(err)
	s.Require().NoError(resuming.Commit())

	s.Require().NoError(<-done)
	for _, id := range []string{"st-1", "st-2"} {
		state, _, _, _ := s.scheduledTaskOn(s.destination, id)
		s.Equal(ScheduledTaskActive, state, id)
	}
}

// A user's pause of a task the move paused clears its mark while the cut-over waits for the
// task's row. The cut-over then leaves that task paused and gives its place to the next.
func (s *DataMoveSuite) TestTheCutOverLeavesATaskPausedByTheUserWhileItWaited() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-2", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(1)
	pausing, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = pausing.Rollback() }()
	_, err = lockScheduledTask(s.ctx, pausing, "moved", "st-1")
	s.Require().NoError(err)

	done := s.cutOver()
	s.Require().Eventually(func() bool { return s.waitingHere() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the cut-over waits for the pause's row")
	// What ScheduledTasks.Update writes for a pause of a paused task, inside the transaction held here.
	_, err = pausing.ExecContext(s.ctx, "UPDATE scheduled_tasks SET move_paused = false, updated_at = now() WHERE id = 'st-1'")
	s.Require().NoError(err)
	s.Require().NoError(pausing.Commit())

	s.Require().NoError(<-done)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-1")
	s.Equal(ScheduledTaskPaused, state, "the user paused it")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-2")
	s.Equal(ScheduledTaskActive, state, "the one place is left to it")
}

// batchesOf sets how many users on a config one transaction of the cut-over resumes, for one test.
func (s *DataMoveSuite) batchesOf(n int) {
	before := movedHoldersPerTransaction
	movedHoldersPerTransaction = n
	s.T().Cleanup(func() { movedHoldersPerTransaction = before })
}

// The cut-over takes the limit of every user in its batch, not only the first: a create
// holding the last user's limit is waited for and counted.
func (s *DataMoveSuite) TestTheCutOverWaitsForACreateOfTheLastUserInItsBatch() {
	s.seedScheduledTask("st-kim", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-sam", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET user_id = 'kim' WHERE id = 'st-kim'")
	s.Require().NoError(err)
	s.move("acme", "moved")
	s.limitHere(1)
	creating, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = creating.Rollback() }()
	next := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	made := &ScheduledTask{
		ID: "st-here", CustomerID: "moved", ConfigID: "config-1", UserID: "sam", CallerKind: "authenticated",
		Title: "Hydrate", Instructions: "Remind them to drink.", StartLocal: next, Timezone: "UTC",
		State: ScheduledTaskActive, NextRunAt: &next, CreatedBy: "api", Channels: []string{ScheduledTaskDeliveredConversation},
	}
	s.Require().NoError(refuseOverLimit(s.ctx, creating, made, 1))
	_, err = creating.NewInsert().Model(made).Exec(s.ctx)
	s.Require().NoError(err)

	done := s.cutOver()
	s.Require().Eventually(func() bool { return s.waitingHere() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the cut-over waits for the create's lock")
	s.Require().NoError(creating.Commit())

	s.Require().NoError(<-done)
	held, err := s.destination.ScheduledTasks.CountActive(s.ctx, "moved", "sam", "config-1")
	s.Require().NoError(err)
	s.Equal(1, held, "the task made here")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-sam")
	s.Equal(ScheduledTaskPaused, state)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-kim")
	s.Equal(ScheduledTaskActive, state)
}

// Another customer's marked, paused task of the same user and config ids is neither counted
// nor resumed by this customer's cut-over.
func (s *DataMoveSuite) TestTheCutOverLeavesAnotherCustomersMarkedTaskAlone() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(1)
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, `
INSERT INTO scheduled_tasks (id, customer_id, config_id, user_id, caller_kind, title, instructions, start_local,
	timezone, state, next_run_at, created_by, created_at, updated_at, move_paused)
VALUES ('st-theirs', 'other', 'config-1', 'sam', 'authenticated', 'Hydrate', 'Remind Sam to drink.', now(),
	'UTC', 'paused', now() + interval '1 day', 'api', now() - interval '1 year', now(), true)`)
	s.Require().NoError(err)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Zero(overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-1")
	s.Equal(ScheduledTaskActive, state)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-theirs")
	s.Equal(ScheduledTaskPaused, state)
}

// Tasks left paused for want of a config in two batches are both in the total.
func (s *DataMoveSuite) TestTheCutOverSumsTheTasksLeftWithoutAConfigAcrossBatches() {
	s.batchesOf(1)
	s.seedScheduledTask("st-kim", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-sam", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE scheduled_tasks SET user_id = 'kim' WHERE id = 'st-kim'")
	s.Require().NoError(err)
	s.move("acme", "moved")
	_, err = s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE agent_configs SET deleted_at = now() WHERE id = 'config-1'")
	s.Require().NoError(err)

	resumed, skipped, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed)
	s.Equal(int64(2), skipped)
	s.Zero(overLimit)
}

// A batch that fails part way: the batch before it stays done and is reported with the error,
// and the next run finishes and reports the rest.
func (s *DataMoveSuite) TestTheCutOverThatFailsPartWayReportsTheBatchesItDid() {
	s.batchesOf(1)
	s.seedScheduledTask("st-kim", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-sam", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-2', 'acme', 'b', 'be brief')")
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET user_id = 'kim', config_id = 'config-2' WHERE id = 'st-kim'")
	s.Require().NoError(err)
	s.move("acme", "moved")
	_, err = s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE agent_configs SET deleted_at = now() WHERE id = 'config-2'")
	s.Require().NoError(err)

	holding, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = holding.Rollback() }()
	_, err = lockScheduledTask(s.ctx, holding, "moved", "st-sam")
	s.Require().NoError(err)

	started := time.Now()
	resumed, skipped, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
	waited := time.Since(started)

	s.Require().Error(err, "the second batch waited past the lock timeout")
	s.Contains(err.Error(), "55P03")
	s.GreaterOrEqual(waited, 2*time.Second)
	s.Less(waited, 6*time.Second)
	s.False(s.movePausedOn("st-kim"), "the first batch committed")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-sam")
	s.Equal(ScheduledTaskPaused, state)
	s.True(s.movePausedOn("st-sam"))
	s.Zero(resumed)
	s.Equal(int64(1), skipped, "the first batch left kim's task paused for want of a config")
	s.Zero(overLimit)

	s.Require().NoError(holding.Rollback())
	resumed, skipped, overLimit, _, err = s.destination.ResumeMovedRows(s.ctx, "moved")
	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Zero(skipped, "the first run reported kim's task")
	s.Zero(overLimit)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-sam")
	s.Equal(ScheduledTaskActive, state)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-kim")
	s.Equal(ScheduledTaskPaused, state)
}

// The cut-over and the API's resumes of the same user's tasks at once: every one either goes
// through or is refused over the limit, none deadlocks, and the user ends with no more than
// the limit active.
func (s *DataMoveSuite) TestTheCutOverAndResumesAtOnceKeepTheLimit() {
	const limit = 3
	ids := []string{"st-1", "st-2", "st-3", "st-4", "st-5", "st-6"}
	for _, id := range ids {
		s.seedScheduledTask(id, "acme", ScheduledTaskActive)
	}
	s.move("acme", "moved")
	s.limitHere(limit)
	for _, id := range []string{"st-here-1", "st-here-2"} {
		s.madeHere(id, "sam", "config-1")
	}
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET state = 'paused' WHERE id IN ('st-here-1', 'st-here-2')")
	s.Require().NoError(err)
	resumable := append(slices.Clone(ids), "st-here-1", "st-here-2")

	start := make(chan struct{})
	errs := make(chan error, len(resumable)+1)
	var wg sync.WaitGroup
	for _, id := range resumable {
		wg.Go(func() {
			task, err := s.destination.ScheduledTasks.Get(s.ctx, "moved", id)
			if err != nil {
				errs <- err
				return
			}
			task.State = ScheduledTaskActive
			<-start
			errs <- s.destination.ScheduledTasks.Update(s.ctx, &task)
		})
	}
	wg.Go(func() {
		<-start
		_, _, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
		errs <- err
	})
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err == nil || errors.Is(err, ErrTooManyScheduledTasks) || errors.Is(err, ErrScheduledTaskChanged) {
			continue
		}
		s.Failf("a resume or the cut-over failed", "%v", err)
	}
	held, err := s.destination.ScheduledTasks.CountActive(s.ctx, "moved", "sam", "config-1")
	s.Require().NoError(err)
	s.Equal(limit, held)
}

// queriesSent records the queries a pool sends while on.
type queriesSent struct {
	mu      sync.Mutex
	on      bool
	queries []string
}

func (*queriesSent) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (q *queriesSent) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.on {
		q.queries = append(q.queries, event.Query)
	}
}

// matching is how many of the queries sent mention every one of words.
func (q *queriesSent) matching(words ...string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	matched := 0
	for _, query := range q.queries {
		all := true
		for _, word := range words {
			all = all && strings.Contains(query, word)
		}
		if all {
			matched++
		}
	}
	return matched
}

// Each user on each config has the room their own limit leaves them, read for a batch of them
// at once: per transaction, one query locks the configs and one counts what every user in it
// holds on each, however many users and configs the batch holds. Four users on configs, two
// to a transaction, take two of each.
func (s *DataMoveSuite) TestTheCutOverReadsEveryUsersRoomOnEveryConfigInOneQueryEachPerTransaction() {
	before := movedHoldersPerTransaction
	movedHoldersPerTransaction = 2
	s.T().Cleanup(func() { movedHoldersPerTransaction = before })
	tasks := map[string][2]string{
		"st-sam-1-a": {"sam", "config-1"}, "st-sam-1-b": {"sam", "config-1"}, "st-sam-1-c": {"sam", "config-1"},
		"st-sam-2-a": {"sam", "config-2"}, "st-sam-2-b": {"sam", "config-2"},
		"st-kim-1-a": {"kim", "config-1"}, "st-kim-1-b": {"kim", "config-1"},
		"st-kim-2-a": {"kim", "config-2"},
	}
	// Made in id order, so each holder's "-a" task is its oldest.
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		s.seedScheduledTask(id, "acme", ScheduledTaskActive)
	}
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-2', 'acme', 'b', 'be brief')")
	s.Require().NoError(err)
	for id, holder := range tasks {
		_, err := s.source.GlobalDB().ExecContext(s.ctx,
			"UPDATE scheduled_tasks SET user_id = ?, config_id = ? WHERE id = ?", holder[0], holder[1], id)
		s.Require().NoError(err)
	}
	s.move("acme", "moved")
	s.limitHere(2)
	_, err = s.destination.GlobalDB().ExecContext(s.ctx,
		`UPDATE agent_configs SET scheduling = '{"max_tasks_per_user": 1}' WHERE id = 'config-2'`)
	s.Require().NoError(err)
	s.madeHere("st-here-sam-1", "sam", "config-1")
	s.madeHere("st-here-kim-2", "kim", "config-2")
	sent := &queriesSent{on: true}
	s.destination.GlobalDB().AddQueryHook(sent)

	resumed, skipped, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	sent.mu.Lock()
	sent.on = false
	sent.mu.Unlock()
	s.Require().NoError(err)
	s.Equal(int64(4), resumed)
	s.Zero(skipped)
	s.Equal(int64(4), overLimit)
	want := map[string]string{
		// sam has one place left of 2 on config-1, and the 1 of config-2.
		"st-sam-1-a": ScheduledTaskActive, "st-sam-1-b": ScheduledTaskPaused, "st-sam-1-c": ScheduledTaskPaused,
		"st-sam-2-a": ScheduledTaskActive, "st-sam-2-b": ScheduledTaskPaused,
		// kim has both places of config-1, and none of config-2.
		"st-kim-1-a": ScheduledTaskActive, "st-kim-1-b": ScheduledTaskActive,
		"st-kim-2-a": ScheduledTaskPaused,
	}
	for id, state := range want {
		got, _, _, _ := s.scheduledTaskOn(s.destination, id)
		s.Equal(state, got, id)
	}
	s.Equal(2, sent.matching(`"agent_configs"`, "FOR SHARE"), "one query per transaction locks its configs")
	s.Equal(2, sent.matching(`"scheduled_tasks"`, "count("), "one query per transaction counts its users")

	sent.mu.Lock()
	sent.on, sent.queries = true, nil
	sent.mu.Unlock()
	_, _, _, _, err = s.destination.ResumeMovedRows(s.ctx, "nobody")
	s.Require().NoError(err)
	s.Zero(sent.matching(`"agent_configs"`), "a cut-over with nothing to resume reads no config")
	s.Zero(sent.matching("count("), "nor counts anybody's tasks")
}

// Another customer's tasks take none of this customer's room, though they name the same user
// and config ids: no key ties a task's config to its customer.
func (s *DataMoveSuite) TestTheCutOverCountsOnlyTheCustomersOwnTasks() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.limitHere(1)
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, `
INSERT INTO scheduled_tasks (id, customer_id, config_id, user_id, caller_kind, title, instructions, start_local,
	timezone, state, next_run_at, created_by, created_at, updated_at)
VALUES ('st-theirs', 'other', 'config-1', 'sam', 'authenticated', 'Hydrate', 'Remind Sam to drink.', now(),
	'UTC', 'active', now() + interval '1 day', 'api', now(), now())`)
	s.Require().NoError(err)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Equal(int64(1), resumed)
	s.Zero(overLimit)
}

func (s *DataMoveSuite) TestTheCutOverHoldsAConfigWithoutALimitToTheDefault() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	for i := range 25 {
		s.madeHere(fmt.Sprintf("st-here-%d", i), "sam", "config-1")
	}

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed)
	s.Equal(int64(1), overLimit)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-1")
	s.Equal(ScheduledTaskPaused, state)
}

func (s *DataMoveSuite) TestTheCutOverResumesNothingForAUserAlreadyAboveALoweredLimit() {
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	s.madeHere("st-here-1", "sam", "config-1")
	s.madeHere("st-here-2", "sam", "config-1")
	s.limitHere(1)

	resumed, _, overLimit, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed)
	s.Equal(int64(1), overLimit)
}

func (s *DataMoveSuite) TestTheCutOverLeavesATaskWhoseConfigWasDeletedHerePaused() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	// What deleting the config over the API does here.
	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "moved", "config-1"))
	s.Require().NoError(s.destination.ScheduledTasks.PauseForConfig(s.ctx, "moved", "config-1"))

	resumed, skipped, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed, "every occurrence would fail on the deleted agent")
	s.Equal(int64(1), skipped)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
	s.False(s.movePausedOn("st-active"), "a second cut-over has nothing of it to resume either")
}

// A repeating task the source delivers changes there each time, so the last --once imports
// it, and marks it, again after the config was deleted here.
func (s *DataMoveSuite) TestTheCutOverLeavesATaskWhoseConfigWasDeletedHereBeforeTheLastCatchUpPaused() {
	s.capture("acme")
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	cursor := s.move("acme", "moved")
	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "moved", "config-1"))
	s.Require().NoError(s.destination.ScheduledTasks.PauseForConfig(s.ctx, "moved", "config-1"))
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET next_run_at = next_run_at + interval '1 day', updated_at = now() WHERE id = 'st-active'")
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))
	s.Require().True(s.movePausedOn("st-active"), "the catch-up marked it again")

	resumed, skipped, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed, "its config is deleted here")
	s.Equal(int64(1), skipped)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
	s.False(s.movePausedOn("st-active"))
}

func (s *DataMoveSuite) TestTheCutOverLeavesATaskWhoseConfigIsAnotherCustomersHerePaused() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	// The destination holds config-1 for somebody else, so the move cannot bring it.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-1', 'resident', 'theirs', 'be brief')")
	s.Require().NoError(err)
	reservation, err := s.destination.ReserveImportedIDs(s.ctx)
	s.Require().NoError(err)
	for _, row := range s.export("acme").rows {
		encoded, err := json.Marshal(row.row)
		s.Require().NoError(err)
		if row.table == "agent_configs" {
			s.Require().ErrorIs(s.destination.ImportRow(s.ctx, "moved", row.table, encoded), ErrAnotherCustomersRow)
			continue
		}
		s.Require().NoError(reservation.Cover(s.ctx, row.table, encoded))
		s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", row.table, encoded))
	}

	resumed, skipped, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed, "the customer has no config-1 here to run it on")
	s.Equal(int64(1), skipped)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
}

// A delete in flight when the cut-over reads the config is waited for, not read past.
func (s *DataMoveSuite) TestTheCutOverWaitsForADeleteOfTheConfigInFlight() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	deleting, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = deleting.Rollback() }()
	_, err = deleting.ExecContext(s.ctx, "UPDATE agent_configs SET deleted_at = now() WHERE id = 'config-1'")
	s.Require().NoError(err)

	type outcome struct {
		resumed int64
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		resumed, _, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
		done <- outcome{resumed, err}
	}()
	// Commit the delete once the cut-over waits on it; a cut-over that does not wait has
	// finished by then.
	deadline := time.Now().Add(30 * time.Second)
	var result *outcome
	for result == nil && time.Now().Before(deadline) {
		select {
		case got := <-done:
			result = &got
		case <-time.After(50 * time.Millisecond):
			var waiting int
			s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
				"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting))
			if waiting > 0 {
				s.Require().NoError(deleting.Commit())
				got := <-done
				result = &got
			}
		}
	}
	s.Require().NotNil(result, "the cut-over neither finished nor waited")
	s.Require().NoError(result.err)
	s.Zero(result.resumed, "the config was deleted before the cut-over could resume its task")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskPaused, state)
}

// A task the user or its delivery changed after the cut-over read it is not resumed by what it read.
func (s *DataMoveSuite) TestTheCutOverDoesNotResumeATaskThatChangedWhileItReadTheRest() {
	s.seedScheduledTask("st-ended", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-paused", "acme", ScheduledTaskActive)
	// Two tasks on a config deleted here, which the cut-over leaves paused and unmarks
	// unless they change meanwhile.
	s.seedScheduledTask("st-gone-ended", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-gone-paused", "acme", ScheduledTaskActive)
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `
INSERT INTO agent_configs (id, customer_id, name, instructions) VALUES ('config-2', 'acme', 'b', 'be brief');
UPDATE scheduled_tasks SET config_id = 'config-2' WHERE id IN ('st-gone-ended', 'st-gone-paused')`)
	s.Require().NoError(err)
	s.move("acme", "moved")
	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "moved", "config-2"))
	changing, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = changing.Rollback() }()
	_, err = changing.ExecContext(s.ctx, `
UPDATE scheduled_tasks SET state = 'completed' WHERE id IN ('st-ended', 'st-gone-ended');
UPDATE scheduled_tasks SET move_paused = false WHERE id IN ('st-paused', 'st-gone-paused')`)
	s.Require().NoError(err)

	type outcome struct {
		resumed, skipped int64
		err              error
	}
	done := make(chan outcome, 1)
	go func() {
		resumed, skipped, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")
		done <- outcome{resumed, skipped, err}
	}()
	// Commit the changes once the cut-over waits on them: it read the tasks as they were.
	deadline := time.Now().Add(30 * time.Second)
	var result *outcome
	for result == nil && time.Now().Before(deadline) {
		select {
		case got := <-done:
			result = &got
		case <-time.After(50 * time.Millisecond):
			var waiting int
			s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
				"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting))
			if waiting > 0 {
				s.Require().NoError(changing.Commit())
				got := <-done
				result = &got
			}
		}
	}
	s.Require().NotNil(result, "the cut-over neither finished nor waited")
	s.Require().NoError(result.err)
	s.Zero(result.resumed)
	s.Zero(result.skipped, "a task that changed meanwhile was not left paused by the cut-over")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-ended")
	s.Equal(ScheduledTaskCompleted, state)
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-paused")
	s.Equal(ScheduledTaskPaused, state, "the user's pause, which cleared the mark, stands")
	state, _, _, _ = s.scheduledTaskOn(s.destination, "st-gone-ended")
	s.Equal(ScheduledTaskCompleted, state)
}

func (s *DataMoveSuite) TestTheCutOverLeavesATaskThatEndedHereAsItIs() {
	s.seedScheduledTask("st-active", "acme", ScheduledTaskActive)
	s.move("acme", "moved")
	// Resumed here by hand and delivered: the mark is what the move left, the state is not.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx,
		"UPDATE scheduled_tasks SET state = 'completed' WHERE id = 'st-active'")
	s.Require().NoError(err)

	resumed, skipped, _, _, err := s.destination.ResumeMovedRows(s.ctx, "moved")

	s.Require().NoError(err)
	s.Zero(resumed)
	s.Zero(skipped, "it was not left paused")
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-active")
	s.Equal(ScheduledTaskCompleted, state)
}

func (s *DataMoveSuite) TestTheCutOverIsOnlyTheCustomersOwn() {
	s.seedScheduledTask("st-acme", "acme", ScheduledTaskActive)
	s.seedScheduledTask("st-other", "other", ScheduledTaskActive)
	acmeCampaign := s.seedCampaign("acme", Running)
	otherCampaign := s.seedCampaign("other", Running)
	s.move("acme", "moved")
	s.move("other", "other")

	resumed, campaigns := s.resume("moved")

	s.Equal(int64(1), resumed)
	s.Equal([]string{acmeCampaign}, campaigns)
	state, _, _, _ := s.scheduledTaskOn(s.destination, "st-other")
	s.Equal(ScheduledTaskPaused, state, "another customer's move is cut over on its own")
	s.True(s.movePausedOn("st-other"), "and keeps its mark for it")
	_, campaigns = s.resume("other")
	s.Equal([]string{otherCampaign}, campaigns)
}

// seedCampaign stores a campaign on the source in a state and returns its id.
func (s *DataMoveSuite) seedCampaign(customerID, state string) string {
	campaign := &Campaign{CustomerID: customerID, Name: "Renewals", ConfigID: "config-1", FromNumber: "+15550100"}
	s.Require().NoError(s.source.Campaigns.Insert(s.ctx, campaign))
	if state != Draft {
		s.setState(s.source, customerID, campaign.ID, state)
	}
	return campaign.ID
}

func (s *DataMoveSuite) TestARunningCampaignArrivesPausedAndTheCutOverNamesIt() {
	running := s.seedCampaign("acme", Running)
	scheduled := s.seedCampaign("acme", Scheduled)
	paused := s.seedCampaign("acme", Paused)
	draft := s.seedCampaign("acme", Draft)
	s.move("acme", "moved")

	_, campaigns := s.resume("moved")

	s.ElementsMatch([]string{running, scheduled}, campaigns)
	for id, want := range map[string]string{running: Paused, scheduled: Paused, paused: Paused, draft: Draft} {
		campaign, err := s.destination.Campaigns.Get(s.ctx, "moved", id)
		s.Require().NoError(err)
		s.Equal(want, campaign.State, "only starting it here rings anybody")
	}
	source, err := s.source.Campaigns.Get(s.ctx, "acme", running)
	s.Require().NoError(err)
	s.Equal(Running, source.State, "the deployment it left goes on ringing")
}

// setState puts a campaign on st in a state, as the runner and the API leave it.
func (s *DataMoveSuite) setState(st *Store, customerID, id, state string) {
	_, err := st.GlobalDB().NewUpdate().Model((*Campaign)(nil)).Set("state = ?", state).
		Where("id = ?", id).Where("customer_id = ?", customerID).Exec(s.ctx)
	s.Require().NoError(err)
}

// midCall is a running campaign on the source whose first contact is in a call, whose second
// is waiting for the outcome of its answered call, and whose third is done, each with its dial.
func (s *DataMoveSuite) midCall() string {
	campaign := s.seedCampaign("acme", Draft)
	_, _, err := s.source.CampaignContacts.InsertMany(s.ctx, campaign, []Contact{
		{ToNumber: "+15550000001", Variables: map[string]string{"name": "Ada"}, TimeZone: "Europe/Berlin", Instructions: "ask for Ada"},
		{ToNumber: "+15550000002"}, {ToNumber: "+15550000003"}})
	s.Require().NoError(err)
	s.setState(s.source, "acme", campaign, Running)
	_, err = s.source.GlobalDB().ExecContext(s.ctx, `UPDATE campaign_contacts SET
		stage = CASE to_number WHEN '+15550000001' THEN 'in_progress' WHEN '+15550000002' THEN 'awaiting_outcome' ELSE 'completed' END,
		attempt = 1, leased_by = 'router-a', lease_until = now() + interval '1 hour', next_attempt_at = now() + interval '2 days'
		WHERE campaign_id = ?`, campaign)
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO campaign_attempts
		(id, campaign_id, contact_id, step_id, attempt, call_outcome, ended_at, classify_state, classify_after)
		SELECT 'att-' || to_number, campaign_id, id, 'step_1', 1,
			CASE to_number WHEN '+15550000001' THEN NULL ELSE 'completed' END,
			CASE to_number WHEN '+15550000001' THEN NULL ELSE now() END,
			CASE to_number WHEN '+15550000002' THEN 'pending' ELSE '' END,
			CASE to_number WHEN '+15550000002' THEN now() + interval '20 minutes' END
		FROM campaign_contacts WHERE campaign_id = ?`, campaign)
	s.Require().NoError(err)
	return campaign
}

func (s *DataMoveSuite) TestAContactMidCallIsSettledHereFromItsCallOnceTheMoveIsCutOver() {
	campaign := s.midCall()

	s.move("acme", "moved")

	var left float64
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT EXTRACT(EPOCH FROM lease_until - now()) FROM campaign_contacts WHERE campaign_id = ? AND to_number = ?", campaign, "+15550000001").Scan(&left))
	s.Less(left, -(24 * time.Hour).Seconds(), "ended on Postgres's clock, also when the clock of this router is ahead")
	taken, err := s.destination.CampaignContacts.TakeOverExpired(s.ctx, "router-b", ShardClaim{}, time.Hour, 10)
	s.Require().NoError(err)
	s.Empty(taken, "the source is still ringing it until the cut-over")
	_, campaigns := s.resume("moved")
	s.Require().Equal([]string{campaign}, campaigns)
	s.Require().NoError(s.destination.Campaigns.Resume(s.ctx, "moved", campaign))

	taken, err = s.destination.CampaignContacts.TakeOverExpired(s.ctx, "router-b", ShardClaim{}, time.Hour, 10)
	s.Require().NoError(err)
	s.Require().Len(taken, 1, "settled from its call rather than rung again at once")
	ada := taken[0].Contact
	s.Equal("+15550000001", ada.ToNumber)
	s.Equal(InProgress, ada.Stage)
	s.Equal(map[string]string{"name": "Ada"}, ada.Variables)
	s.Equal("Europe/Berlin", ada.TimeZone)
	s.Equal("ask for Ada", ada.Instructions)
	dial, found, err := s.destination.CampaignAttempts.Latest(s.ctx, ada.ID)
	s.Require().NoError(err)
	s.Require().True(found)
	s.Equal(1, dial.Attempt, "the dial the attempt used is there to settle from")
	s.Equal("unknown", dial.CallOutcome, "the call it was in ended there, and how is not known here")
	done, err := s.destination.CampaignContacts.Select(s.ctx, campaign, ContactFilter{Number: "+15550000003"})
	s.Require().NoError(err)
	s.Require().Len(done, 1)
	s.Equal(ContactCompleted, done[0].Stage, "a settled contact is not rung again")
}

func (s *DataMoveSuite) TestAnAnsweredCallsOutcomeIsReadHereOnceTheMoveIsCutOver() {
	campaign := s.midCall()

	s.move("acme", "moved")

	later := time.Now().Add(time.Minute)
	claimed, err := s.destination.CampaignAttempts.ClaimClassifications(s.ctx, "router-b", later, time.Hour, 10)
	s.Require().NoError(err)
	s.Empty(claimed, "the source reads it until the cut-over")
	_, campaigns := s.resume("moved")
	s.Require().Equal([]string{campaign}, campaigns)
	s.Require().NoError(s.destination.Campaigns.Resume(s.ctx, "moved", campaign))

	claimed, err = s.destination.CampaignAttempts.ClaimClassifications(s.ctx, "router-b", later, time.Hour, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1, "its transcript is read here, without waiting out the source's lease")
	s.Equal("att-+15550000002", claimed[0].Attempt.ID)
	s.Equal(AwaitingOutcome, claimed[0].Contact.Stage)
}

func (s *DataMoveSuite) TestAttemptsMoveWithTheirContactsAndAPendingClassificationStaysPending() {
	campaign := s.seedCampaign("acme", Draft)
	other := s.seedCampaign("other", Draft)
	for _, c := range []string{campaign, other} {
		_, _, err := s.source.CampaignContacts.InsertMany(s.ctx, c, []Contact{{ToNumber: "+15550000001"}})
		s.Require().NoError(err)
	}
	_, err := s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO campaign_attempts
		(id, campaign_id, contact_id, step_id, attempt, call_outcome, ended_at, classify_state, classify_after)
		SELECT 'att-' || campaign_id, campaign_id, id, 'step_1', 1, 'completed', now(), 'pending', now() FROM campaign_contacts`)
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx, `INSERT INTO campaign_attempts (id, campaign_id, contact_id, step_id, attempt, result)
		SELECT 'live-' || campaign_id, campaign_id, id, 'step_1', 2, '' FROM campaign_contacts WHERE campaign_id = ?`, campaign)
	s.Require().NoError(err)

	s.move("acme", "moved")

	var ids []string
	s.Require().NoError(s.destination.GlobalDB().NewRaw("SELECT id FROM campaign_attempts").Scan(s.ctx, &ids))
	s.ElementsMatch([]string{"att-" + campaign, "live-" + campaign}, ids, "another customer's attempts do not move")
	var state string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT classify_state FROM campaign_attempts WHERE id = ?", "att-"+campaign).Scan(&state))
	s.Equal("pending", state, "its transcript is read here once the move is cut over")
	var source string
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT classify_state FROM campaign_attempts WHERE id = ?", "att-"+campaign).Scan(&source))
	s.Equal("pending", source)

	var called *string
	var endedAt *time.Time
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT call_outcome, ended_at FROM campaign_attempts WHERE id = ?", "live-"+campaign).Scan(&called, &endedAt))
	s.Require().NotNil(called)
	s.Equal("unknown", *called, "the call that was happening there will not be ended here")
	s.Require().NotNil(endedAt)
	s.WithinDuration(time.Now(), *endedAt, time.Minute)
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT call_outcome FROM campaign_attempts WHERE id = ?", "live-"+campaign).Scan(&called))
	s.Nil(called, "the source's own row is left alone")
}

func (s *DataMoveSuite) TestACampaignStartedHereIsNoLongerTheMovesToName() {
	running := s.seedCampaign("acme", Running)
	s.move("acme", "moved")

	s.Require().NoError(s.destination.Campaigns.Resume(s.ctx, "moved", running))
	s.Require().NoError(s.destination.Campaigns.Pause(s.ctx, "moved", running, ""))

	_, campaigns := s.resume("moved")
	s.Empty(campaigns, "the customer paused it here")
}

// dueOnSource is a running campaign on the source with two contacts due to be rung.
func (s *DataMoveSuite) dueOnSource() string {
	campaign := s.seedCampaign("acme", Draft)
	_, _, err := s.source.CampaignContacts.InsertMany(s.ctx, campaign, []Contact{{ToNumber: "+15550101"}, {ToNumber: "+15550102"}})
	s.Require().NoError(err)
	// On this host's clock, which ringOnSource claims with: Postgres's now() can be ahead of it.
	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE campaign_contacts SET next_attempt_at = ? WHERE campaign_id = ?",
		time.Now().Add(-time.Hour), campaign)
	s.Require().NoError(err)
	s.setState(s.source, "acme", campaign, Running)
	return campaign
}

// ringOnSource rings the source's next due contact, as a runner there does, and returns it in
// a call.
func (s *DataMoveSuite) ringOnSource() Contact {
	claimed, err := s.source.CampaignContacts.Claim(s.ctx, "router-a", ShardClaim{}, time.Now(), time.Hour, 1)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	return claimed[0].Contact
}

// hangUpOnSource ends a call the source rang, and the contact with it.
func (s *DataMoveSuite) hangUpOnSource(contact Contact) {
	s.Require().NoError(s.source.CampaignContacts.Settle(s.ctx, "router-a", contact.ID, Settle{Stage: ContactCompleted, Attempt: 1}))
}

// resumeHere resumes a moved campaign on the destination and returns the contacts a runner
// there rings first.
func (s *DataMoveSuite) resumeHere(campaign string) []Contact {
	s.Require().NoError(s.destination.Campaigns.Resume(s.ctx, "moved", campaign))
	claimed, err := s.destination.CampaignContacts.Claim(s.ctx, "router-b", ShardClaim{}, time.Now().Add(time.Minute), time.Hour, 10)
	s.Require().NoError(err)
	contacts := make([]Contact, 0, len(claimed))
	for _, claim := range claimed {
		contacts = append(contacts, claim.Contact)
	}
	return contacts
}

// The cut-over the docs give: pause the campaign at the source, let its calls end, then run the
// last --once. The pause clears the move's mark, so --resume leaves the campaign alone, and
// resuming it here rings only those the source never rang.
func (s *DataMoveSuite) TestACampaignPausedAtTheSourceBeforeTheLastCatchUpRingsNobodyTwiceHere() {
	s.capture("acme")
	running := s.dueOnSource()
	inCall := s.ringOnSource()
	cursor := s.move("acme", "moved")

	s.Require().NoError(s.source.Campaigns.Pause(s.ctx, "acme", running, ""))
	s.hangUpOnSource(inCall)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", changes))

	_, campaigns := s.resume("moved")
	s.Empty(campaigns, "the user paused it at the source")
	campaign, err := s.destination.Campaigns.Get(s.ctx, "moved", running)
	s.Require().NoError(err)
	s.Equal(Paused, campaign.State, "it rings here only once someone resumes it")

	rung := s.resumeHere(running)
	s.Require().Len(rung, 1)
	s.Equal("+15550102", rung[0].ToNumber, "the source rang the other")
}

// A campaign running at the source when the last --once read it stays paused here, and the
// cut-over names it. The contacts the source rang up to then are done here.
func (s *DataMoveSuite) TestACampaignTheCopyPausedIsNamedAndResumesWhereTheCopyLeftOff() {
	running := s.dueOnSource()
	s.hangUpOnSource(s.ringOnSource())
	s.move("acme", "moved")

	_, campaigns := s.resume("moved")
	s.Equal([]string{running}, campaigns)
	campaign, err := s.destination.Campaigns.Get(s.ctx, "moved", running)
	s.Require().NoError(err)
	s.Equal(Paused, campaign.State, "the cut-over resumes no campaign")

	rung := s.resumeHere(running)
	s.Require().Len(rung, 1)
	s.Equal("+15550102", rung[0].ToNumber)
}

// assertArrivedWithoutCredentials checks a connection the destination received holds what a
// connection with no credentials holds: none, key version 0, no expiry, and a status asking
// for a reconnect.
func (s *DataMoveSuite) assertArrivedWithoutCredentials(id, owner string) {
	var sealed []byte
	var kekVersion int
	var dataKeyVersion sql.NullInt64
	var expiresAt sql.NullTime
	var status, customer string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT credentials_sealed, credentials_kek_version, credentials_data_key_version, expires_at, status, customer_id"+
			" FROM connector_connections WHERE id = ?",
		id).Scan(&sealed, &kekVersion, &dataKeyVersion, &expiresAt, &status, &customer))
	s.Empty(sealed)
	s.Zero(kekVersion, "the source credentials' key version does not come along")
	s.False(dataKeyVersion.Valid, "the source credentials' data key version does not come along")
	s.False(expiresAt.Valid, "the source credentials' expiry does not come along")
	s.Equal(ConnectionNeedsReauthorization, status)
	s.Equal(owner, customer)
}

// seedConnectorConnection stores a custom definition and a connected connection to it with
// sealed credentials and an expiry. It sets both key versions, so a test sees an import clear
// each of them.
func (s *DataMoveSuite) seedConnectorConnection(store *Store, customerID string) string {
	_, err := store.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO connector_definitions (customer_id, id, revision, name, manifest) VALUES (?, 'custom_acme', 1, 'Acme', ?::jsonb)",
		customerID, customAcme)
	s.Require().NoError(err)
	id := newID()
	_, err = store.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO connector_connections (id, customer_id, connector_id, definition_revision, owner_type, auth_scheme,"+
			" status, credentials_sealed, credentials_kek_version, credentials_data_key_version, expires_at)"+
			" VALUES (?, ?, 'custom_acme', 1, 'app', 'test_key', ?, 'sealed credentials', 1, 1, now() + interval '1 hour')",
		id, customerID, ConnectionConnected)
	s.Require().NoError(err)
	return id
}

func (s *DataMoveSuite) TestAMovedSIPTrunkArrivesWithoutItsPassword() {
	trunk := &SIPTrunk{
		ID: newID(), CustomerID: "acme", Name: "main", Host: "trunk.example.com", Port: 5060,
		Transport: "tcp", Username: "agent", PasswordSealed: []byte("sealed here"),
		PasswordKEKVersion: 1, Codecs: []string{"PCMU"},
	}
	s.Require().NoError(s.source.SIPTrunks.Insert(s.ctx, trunk))
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE sip_trunks SET password_data_key_version = 1 WHERE id = ?", trunk.ID)
	s.Require().NoError(err)

	trunks := s.export("acme").of("sip_trunks")
	s.Require().Len(trunks, 1)
	s.NotContains(trunks[0], "password_sealed", "a sealed password is not part of a customer's data")

	s.move("acme", "acme")

	moved, err := s.destination.SIPTrunks.Get(s.ctx, "acme", trunk.ID)
	s.Require().NoError(err)
	s.Empty(moved.PasswordSealed)
	s.Equal(0, moved.PasswordKEKVersion)
	s.Equal("trunk.example.com", moved.Host)
	var dataKeyVersion sql.NullInt64
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT password_data_key_version FROM sip_trunks WHERE id = ?", trunk.ID).Scan(&dataKeyVersion))
	s.False(dataKeyVersion.Valid, "the source password's data key version does not come along")
}

func (s *DataMoveSuite) TestAMovedNumberLeavesItsTrunkBehind() {
	s.capture("acme")
	trunkID := "trunk-" + newID()
	s.ownNumber("+15550000110")
	s.Require().NoError(s.source.StreamTrunks.InGroup(s.ctx, TrunkGroup{CustomerID: "acme", Vendor: sipTrunkVendor},
		func(_ context.Context, tx *TrunkGroupTx) error {
			if err := tx.UpsertTrunk(StreamTrunk{
				ID: trunkID, BridgeURI: "sip:trunk.example.com", BridgeUsername: "agent",
				BridgePasswordSealed: []byte("sealed bridge"), BridgePasswordKEKVersion: 1, Own: true,
			}); err != nil {
				return err
			}
			return tx.Attach("+15550000110", NumberAttachment{TrunkID: trunkID, RouteID: "route-1", CallType: "default", CallID: "call-1"})
		}))

	exported := s.export("acme")
	s.Empty(exported.of("stream_trunks"), "a trunk's credentials are not part of a customer's data")
	numbers := exported.of("phone_numbers")
	s.Require().Len(numbers, 1)
	s.NotContains(numbers[0], "bridge_", "nor does the number carry its trunk's")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	recorded := 0
	for _, change := range changes {
		if change.Table != "phone_numbers" {
			continue
		}
		recorded++
		s.NotContains(string(change.Payload), "bridge_")
	}
	s.Equal(2, recorded, "the insert and the attach")
	for _, change := range changes {
		s.NotEqual("stream_trunks", change.Table, "a trunk's change is not recorded for a move")
	}

	s.move("acme", "acme")
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	_, err = s.destination.StreamTrunks.Get(s.ctx, "acme", trunkID)
	s.ErrorIs(err, ErrNoStreamTrunk)

	// Nor does where its calls went, which a hook finds the number by.
	routing := map[string]*sql.NullString{"stream_trunk_id": {}, "stream_route_id": {}, "stream_call_id": {},
		"stream_call_type": {}}
	for column, value := range routing {
		s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
			"SELECT "+column+" FROM phone_numbers WHERE e164 = ?", "+15550000110").Scan(value))
		s.False(value.Valid, "%s came along as %q", column, value.String)
	}
	_, err = s.destination.PhoneNumbers.AttachedBridge(s.ctx, sipTrunkVendor, "+15550000110")
	s.ErrorIs(err, ErrNoNumber, "it arrives needing to be attached again")
}

func (s *DataMoveSuite) TestAMovedNumberArrivesNotAttached() {
	s.ownNumber("+15550000113")
	s.Require().NoError(s.source.PhoneNumbers.Attach(s.ctx, "acme", "+15550000113", NumberAttachment{
		TrunkID: "trunk-1", RouteID: "route-1", CallType: "default",
	}))

	s.move("acme", "acme")

	moved, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000113")
	s.Require().NoError(err)
	s.Nil(moved.AttachedAt)
}

func (s *DataMoveSuite) TestAMovedNumberOnItsOwnTrunkIsHeldWhereItArrives() {
	s.ownNumber("+15550000111")

	s.move("acme", "acme")
	s.move("acme", "acme")

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000111")
	s.Require().NoError(err)
	s.Equal(sipTrunkVendor, held.Vendor)
}

func (s *DataMoveSuite) TestAMovedBoughtNumberDoesNotArrive() {
	s.Require().NoError(s.source.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000121", Vendor: "plivo", Country: "US", CustomerID: "acme",
	}))
	s.Require().NoError(s.source.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000126", Vendor: "telnyx", Country: "US", CustomerID: "acme",
	}))
	s.Require().NoError(giveBack(s.ctx, s.source, "acme", "+15550000126", time.Time{}))

	s.move("acme", "acme")
	s.move("acme", "acme")

	numbers, err := s.destination.PhoneNumbers.Select(s.ctx, "acme", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(numbers, "neither the one held nor the one given back")
}

func (s *DataMoveSuite) TestAnImportedNumberNotOnItsOwnTrunkIsNotStored() {
	// Only exactly sip_trunk is the customer's own trunk: anything else is a bought number.
	for _, vendor := range []string{"telnyx", "SIP_TRUNK", "sip_trunk ", ""} {
		e164 := fmt.Sprintf("+1555100%04d", rand.IntN(10000))
		s.NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", s.importedNumber(e164, vendor)), "%q", vendor)
		s.NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{
			Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber(e164, vendor, "released_at", time.Now().UTC()),
		}}), "%q", vendor)
	}

	numbers, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(numbers)
}

func (s *DataMoveSuite) TestANumberBoughtHereIsNotWrittenOverByARowWithItsID() {
	before := s.boughtHere("+15550000127")

	for name, row := range map[string]json.RawMessage{
		"bought": s.importedNumber("+15550000128", "telnyx", "id", before.ID, "vendor_id", "theirs"),
		"on a trunk": s.importedNumber("+15550000128", sipTrunkVendor, "id", before.ID,
			"sip_trunk_id", s.trunkOf(s.destination, "other").ID),
		"given back": s.importedNumber(before.E164, sipTrunkVendor, "id", before.ID, "released_at", time.Now().UTC()),
	} {
		s.NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row), name)
		s.NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{
			Table: "phone_numbers", Op: ChangeUpdate, Payload: row,
		}}), name)
	}

	after, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", before.E164)
	s.Require().NoError(err)
	s.Equal(before, after)
}

func (s *DataMoveSuite) TestANumberGivenBackHereIsNotWrittenOverByARowWithItsID() {
	before := s.givenBackHere("+15550000131")
	row := s.importedNumber(before.E164, sipTrunkVendor, "id", before.ID, "sip_trunk_id", s.trunkOf(s.destination, "other").ID)

	s.NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))
	s.NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{Table: "phone_numbers", Op: ChangeUpdate, Payload: row}}))

	after, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Equal([]PhoneNumber{before}, after, "still given back, still on its vendor")
}

func (s *DataMoveSuite) TestAReplayedDeleteLeavesANumberGivenBackHere() {
	before := s.givenBackHere("+15550000132")

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{
		Table: "phone_numbers", Op: ChangeDelete, Key: json.RawMessage(fmt.Sprintf(`{"id": %d}`, before.ID)),
	}}))

	after, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Equal([]PhoneNumber{before}, after)
}

func (s *DataMoveSuite) TestAReplayedDeleteLeavesANumberBoughtHere() {
	before := s.boughtHere("+15550000129")

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{
		Table: "phone_numbers", Op: ChangeDelete, Key: json.RawMessage(fmt.Sprintf(`{"id": %d}`, before.ID)),
	}}))

	after, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", before.E164)
	s.Require().NoError(err)
	s.Equal(before, after)
}

func (s *DataMoveSuite) TestAnImportedNumberWithANegativeCostIsRefused() {
	row := s.importedNumber("+15550000135", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"monthly_cost_micros", -1)

	for _, err := range []error{
		s.destination.ImportRow(s.ctx, "other", "phone_numbers", row),
		s.destination.ApplyChanges(s.ctx, "other", []DataChange{{Table: "phone_numbers", Op: ChangeInsert, Payload: row}}),
	} {
		var invalid *ValidationError
		s.Require().ErrorAs(err, &invalid)
		s.Equal("monthly_cost_micros", invalid.Field)
	}
	numbers, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(numbers)
}

// boughtHere is a number other bought here and attached here, as it reads here.
func (s *DataMoveSuite) boughtHere(e164 string) PhoneNumber {
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: e164, Vendor: "telnyx", Country: "US", CustomerID: "other", VendorID: "ours", PurchasedAt: time.Now().UTC(),
	}))
	s.Require().NoError(s.destination.PhoneNumbers.Attach(s.ctx, "other", e164, NumberAttachment{
		TrunkID: "trunk-here", RouteID: "route-here", StreamAppPK: 42, CallType: "default", CallID: "call-" + newID(),
	}))
	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", e164)
	s.Require().NoError(err)
	return held
}

// givenBackHere is a number other bought here and then gave back, as it reads here.
func (s *DataMoveSuite) givenBackHere(e164 string) PhoneNumber {
	held := s.boughtHere(e164)
	s.Require().NoError(s.destination.StreamTrunks.InGroup(s.ctx, TrunkGroup{CustomerID: "other", Vendor: "telnyx"},
		func(_ context.Context, tx *TrunkGroupTx) error {
			return tx.ReleaseNumber(e164, time.Time{})
		}))
	numbers, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Require().Len(numbers, 1)
	s.Require().Equal(held.ID, numbers[0].ID)
	s.Require().NotNil(numbers[0].ReleasedAt)
	return numbers[0]
}

func (s *DataMoveSuite) TestAnImportedBoughtNumberIsNotHeldAndCanStillBeBoughtHere() {
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", s.importedNumber("+15550000122", "telnyx")))
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{
		Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber("+15550000123", "telnyx"),
	}}))

	for _, e164 := range []string{"+15550000122", "+15550000123"} {
		_, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", e164)
		s.ErrorIs(err, ErrNoNumber, e164)
		s.ErrorContains(s.destination.PhoneNumbers.Attach(s.ctx, "other", e164, NumberAttachment{
			TrunkID: "trunk-here", RouteID: "route-here", CallType: "default", CallID: "call-here",
		}), "is not a number other holds", e164)
		s.NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
			E164: e164, Vendor: "telnyx", Country: "US", CustomerID: "acme",
		}), "%s can be bought here", e164)
	}
}

func (s *DataMoveSuite) TestAnImportedNumberOnItsOwnTrunkIsHeld() {
	row := s.importedNumber("+15550000124", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000124")
	s.Require().NoError(err)
	s.Nil(held.ReleasedAt)
}

func (s *DataMoveSuite) TestAnImportedNumberHasNoUseCase() {
	row := s.importedNumber("+15550000125", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"dlc_use_case_id", "use-case-there")

	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000125")
	s.Require().NoError(err)
	s.Empty(held.UseCaseID)
}

func (s *DataMoveSuite) TestAnImportedNumberWhoseAgentIsDeletedHereArrivesWithNoAgent() {
	gone := s.seedAgentConfig(s.destination, "other", "gone")
	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "other", gone))
	row := s.importedNumber("+15550000190", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"config_id", gone)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000190")
	s.Require().NoError(err)
	s.Empty(held.ConfigID)
}

func (s *DataMoveSuite) TestDeletingTheAgentOfAnImportedNumberLeavesItWithNoAgent() {
	config := s.seedAgentConfig(s.destination, "other", "imported")
	row := s.importedNumber("+15550000194", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"config_id", config)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))

	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "other", config))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000194")
	s.Require().NoError(err)
	s.Empty(held.ConfigID)
}

func (s *DataMoveSuite) TestDeletingAConfigLeavesTheNumbersOfAnotherConfigAlone() {
	gone := s.seedAgentConfig(s.destination, "other", "gone")
	kept := s.seedAgentConfig(s.destination, "other", "kept")
	trunk := s.trunkOf(s.destination, "other").ID
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers",
		s.importedNumber("+15550000197", sipTrunkVendor, "sip_trunk_id", trunk, "config_id", gone)))
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers",
		s.importedNumber("+15550000198", sipTrunkVendor, "sip_trunk_id", trunk, "config_id", kept)))

	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "other", gone))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000198")
	s.Require().NoError(err)
	s.Equal(kept, held.ConfigID)
}

func (s *DataMoveSuite) TestDeletingAConfigLeavesAnotherCustomersNumbersAsTheyWere() {
	theirs := s.seedAgentConfig(s.destination, "other", "shared")
	ours := s.seedAgentConfig(s.destination, "acme", "shared")
	trunk := s.trunkOf(s.destination, "acme").ID
	for e164, config := range map[string]string{"+15550000195": theirs, "+15550000196": ours} {
		row := s.importedNumber(e164, sipTrunkVendor, "sip_trunk_id", trunk, "config_id", ours)
		s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "phone_numbers", row))
		// The import keeps only a config of acme's own, so the other customer's id is written directly.
		_, err := s.destination.GlobalDB().NewUpdate().Model((*PhoneNumber)(nil)).
			Set("config_id = ?", config).Where("e164 = ?", e164).Exec(s.ctx)
		s.Require().NoError(err)
	}

	s.Require().NoError(s.destination.AgentConfigs.Delete(s.ctx, "other", theirs))

	for e164, config := range map[string]string{"+15550000195": theirs, "+15550000196": ours} {
		held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", e164)
		s.Require().NoError(err)
		s.Equal(config, held.ConfigID, e164)
	}
}

func (s *DataMoveSuite) TestAnImportedNumberDoesNotTakeAnotherCustomersAgent() {
	theirs := s.seedAgentConfig(s.destination, "acme", "theirs")
	row := s.importedNumber("+15550000191", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"config_id", theirs)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000191")
	s.Require().NoError(err)
	s.Empty(held.ConfigID)
}

func (s *DataMoveSuite) TestAnImportedNumberWaitsForAConfigDeleteInFlightAndArrivesWithNoAgent() {
	config := s.seedAgentConfig(s.destination, "other", "going")
	row := s.importedNumber("+15550000193", sipTrunkVendor, "sip_trunk_id", s.trunkOf(s.destination, "other").ID,
		"config_id", config)
	deleting, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	_, err = deleting.ExecContext(s.ctx, "UPDATE agent_configs SET deleted_at = now() WHERE id = ?", config)
	s.Require().NoError(err)

	imported := make(chan error, 1)
	go func() { imported <- s.destination.ImportRow(s.ctx, "other", "phone_numbers", row) }()
	s.Require().Eventually(func() bool {
		var waiting int
		err := s.destination.GlobalDB().QueryRowContext(s.ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		return err == nil && waiting > 0
	}, 5*time.Second, 10*time.Millisecond, "the import never waited on the delete's lock")
	s.Require().NoError(deleting.Commit())
	s.Require().NoError(<-imported)

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000193")
	s.Require().NoError(err)
	s.Empty(held.ConfigID)
}

func (s *DataMoveSuite) TestCopyingAgainKeepsANumberAttachedOnTheDestination() {
	attached := s.numberAttachedHere("+15550000130")
	s.retag(s.source, "+15550000130")

	s.move("acme", "acme")

	s.assertLineKept(attached)
}

func (s *DataMoveSuite) TestAChangeAppliedLaterKeepsANumberAttachedOnTheDestination() {
	s.capture("acme")
	attached := s.numberAttachedHere("+15550000131")
	// The source attaches it too, to another agent, and its row says so in the change.
	s.Require().NoError(s.source.PhoneNumbers.Attach(s.ctx, "acme", "+15550000131", NumberAttachment{
		TrunkID: "trunk-there", RouteID: "route-there", CallType: "default", CallID: "call-there",
		ConfigID: s.seedAgentConfig(s.source, "acme", "there"),
	}))
	s.retag(s.source, "+15550000131")

	changes, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	s.assertLineKept(attached)
}

func (s *DataMoveSuite) TestCopyingAgainKeepsANumbersLineOnTheDestination() {
	s.ownNumber("+15550000132")
	s.move("acme", "acme")
	// On a trunk to place calls, not attached.
	s.Require().NoError(s.destination.StreamTrunks.InGroup(s.ctx, TrunkGroup{CustomerID: "acme", StreamAppPK: 42, Vendor: sipTrunkVendor},
		func(_ context.Context, tx *TrunkGroupTx) error {
			return tx.SetLine("+15550000132", "trunk-here", "route-here")
		}))
	lined, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000132")
	s.Require().NoError(err)
	s.retag(s.source, "+15550000132")

	s.move("acme", "acme")

	s.assertLineKept(lined)
}

func (s *DataMoveSuite) TestCopyingAgainStillUpdatesANumberNotOnATrunkOnTheDestination() {
	s.ownNumber("+15550000133")
	s.move("acme", "acme")
	there := s.seedAgentConfig(s.source, "acme", "there")
	s.Require().NoError(s.source.PhoneNumbers.Attach(s.ctx, "acme", "+15550000133", NumberAttachment{
		TrunkID: "trunk-there", RouteID: "route-there", StreamAppPK: 42, CallType: "default", CallID: "call-there",
		ConfigID: there,
	}))
	s.retag(s.source, "+15550000133")

	s.move("acme", "acme")

	// What the source's row says, as before a number on a trunk here kept its line.
	moved, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000133")
	s.Require().NoError(err)
	s.Equal(map[string]string{"team": "sales"}, moved.Tags)
	s.Equal(there, moved.ConfigID)
	s.Equal(ForeignStreamApp, moved.StreamAppPK)
	s.Nil(moved.AttachedAt)
	s.Empty(moved.StreamTrunkID)
	s.Empty(moved.StreamCallID)
}

func (s *DataMoveSuite) TestCopyingAgainBringsTheSourcesAgentToANumberOnlyOnALineOnTheDestination() {
	first := s.seedAgentConfig(s.source, "acme", "first")
	s.ownNumber("+15550000134")
	s.Require().NoError(s.source.PhoneNumbers.Attach(s.ctx, "acme", "+15550000134", NumberAttachment{
		TrunkID: "trunk-there", RouteID: "route-there", CallType: "default", CallID: "call-there", ConfigID: first,
	}))
	s.move("acme", "acme")
	// On a line to place calls, which never wrote an agent.
	s.Require().NoError(s.destination.StreamTrunks.InGroup(s.ctx, TrunkGroup{CustomerID: "acme", StreamAppPK: 42, Vendor: sipTrunkVendor},
		func(_ context.Context, tx *TrunkGroupTx) error {
			return tx.SetLine("+15550000134", "trunk-here", "route-here")
		}))
	second := s.seedAgentConfig(s.source, "acme", "second")
	s.Require().NoError(s.source.PhoneNumbers.SetAgent(s.ctx, "acme", "+15550000134", second))

	s.move("acme", "acme")

	moved, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000134")
	s.Require().NoError(err)
	s.Equal(second, moved.ConfigID, "the source's agent arrives")
	s.Equal("trunk-here", moved.StreamTrunkID, "the line stays")
}

func (s *DataMoveSuite) TestCopyingAgainDoesNotKeepTheLineOfANumberTheSourceGaveBack() {
	attached := s.numberAttachedHere("+15550000135")
	s.Require().NoError(giveBack(s.ctx, s.source, "acme", "+15550000135", time.Now()))

	s.move("acme", "acme")

	numbers, err := s.destination.PhoneNumbers.Select(s.ctx, "acme", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	var moved *PhoneNumber
	for i := range numbers {
		if numbers[i].E164 == attached.E164 {
			moved = &numbers[i]
		}
	}
	s.Require().NotNil(moved)
	s.NotNil(moved.ReleasedAt)
	s.Nil(moved.AttachedAt)
	s.Empty(moved.StreamTrunkID)
	s.Empty(moved.StreamRouteID)
	s.Empty(moved.ConfigID)
}

// ownNumber is a number on acme's own trunk at the source: a bought one arrives given back.
func (s *DataMoveSuite) ownNumber(e164 string) {
	s.Require().NoError(s.source.PhoneNumbers.InsertOnSIPTrunk(s.ctx, &PhoneNumber{
		E164: e164, Country: "US", CustomerID: "acme", SIPTrunkID: s.trunkOf(s.source, "acme").ID,
	}, nil))
}

// numberAttachedHere is a number the source holds on acme's own trunk, copied here and attached
// here, as it reads here once attached.
func (s *DataMoveSuite) numberAttachedHere(e164 string) PhoneNumber {
	s.ownNumber(e164)
	s.move("acme", "acme")
	s.Require().NoError(s.destination.PhoneNumbers.Attach(s.ctx, "acme", e164, NumberAttachment{
		TrunkID: "trunk-here", RouteID: "route-here", StreamAppPK: 42, CallType: "default", CallID: "call-here",
		ConfigID: s.seedAgentConfig(s.destination, "acme", "here"),
	}))
	attached, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", e164)
	s.Require().NoError(err)
	return attached
}

// retag edits a number on the source the way its owner would, in a column of its own.
func (s *DataMoveSuite) retag(store *Store, e164 string) {
	_, err := store.GlobalDB().ExecContext(s.ctx, `UPDATE phone_numbers SET tags = '{"team": "sales"}' WHERE e164 = ?`, e164)
	s.Require().NoError(err)
}

// assertLineKept checks the number reads here as it did before the source's row came again,
// except for the source's edit, which arrives.
func (s *DataMoveSuite) assertLineKept(before PhoneNumber) {
	after, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", before.E164)
	s.Require().NoError(err)
	s.Equal(map[string]string{"team": "sales"}, after.Tags, "the source's edit arrives")
	before.Tags = after.Tags
	s.Equal(before, after)
}

func (s *DataMoveSuite) TestANumberInAnotherFormIsNotImported() {
	trunk := s.trunkOf(s.destination, "other").ID
	for _, e164 := range []string{"15550000112", "5550000112", "+015550000112", "+1 555 000 0112"} {
		row := s.importedNumber(e164, sipTrunkVendor, "sip_trunk_id", trunk)
		for _, err := range []error{
			s.destination.ImportRow(s.ctx, "other", "phone_numbers", row),
			s.destination.ApplyChanges(s.ctx, "other", []DataChange{{Table: "phone_numbers", Op: ChangeInsert, Payload: row}}),
		} {
			var invalid *ValidationError
			s.Require().ErrorAs(err, &invalid, e164)
			s.Equal("e164", invalid.Field, e164)
		}
	}

	held, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(held)
}

func (s *DataMoveSuite) TestABoughtNumberAnotherCustomerHoldsStaysTheirs() {
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000113", Vendor: "plivo", Country: "US", CustomerID: "acme",
	}))

	for _, number := range []struct{ vendor, e164 string }{
		{"plivo", "+15550000113"}, {"plivo", "15550000113"}, {"bandwidth", "+5550000113"},
	} {
		s.NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", s.importedNumber(number.e164, number.vendor)))
	}

	held, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(held)
	_, err = s.destination.PhoneNumbers.GetByE164(s.ctx, "acme", "+15550000113")
	s.NoError(err, "the number stays with who held it")
}

func (s *DataMoveSuite) TestANumberIsReadByItsColumnsAsTheyAreNamed() {
	trunk := s.trunkOf(s.destination, "other").ID
	// A key in another case names no column, so the insert would leave it out.
	renamed := func(from, to string) json.RawMessage {
		var row map[string]any
		s.Require().NoError(json.Unmarshal(s.importedNumber("+15550000119", sipTrunkVendor, "sip_trunk_id", trunk), &row))
		row[to] = row[from]
		delete(row, from)
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		return encoded
	}

	s.NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", renamed("vendor", "Vendor")),
		"with no vendor it is not on its own trunk")
	var invalid *ValidationError
	s.Require().ErrorAs(s.destination.ImportRow(s.ctx, "other", "phone_numbers", renamed("e164", "E164")), &invalid)
	s.Equal("e164", invalid.Field)

	held, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(held)
}

func (s *DataMoveSuite) TestANumberOnItsOwnTrunkIsImportedOnceWhoHeldItHereGaveItBack() {
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000115", Vendor: "plivo", Country: "US", CustomerID: "acme",
	}))
	s.Require().NoError(giveBack(s.ctx, s.destination, "acme", "+15550000115", time.Time{}))

	trunk := s.trunkOf(s.destination, "other").ID
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers",
		s.importedNumber("+15550000115", sipTrunkVendor, "sip_trunk_id", trunk)))
	_, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000115")
	s.NoError(err)
}

func (s *DataMoveSuite) TestANumberAnotherCustomerHoldsHereIsLeftOutOfAnImport() {
	s.Require().NoError(s.destination.PhoneNumbers.InsertOnSIPTrunk(s.ctx, &PhoneNumber{
		E164: "+15550000116", Country: "US", CustomerID: "acme", SIPTrunkID: s.trunkOf(s.destination, "acme").ID,
	}, nil))
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000117", Vendor: "plivo", Country: "US", CustomerID: "acme",
	}))

	trunk := s.trunkOf(s.destination, "other").ID
	for _, e164 := range []string{"+15550000116", "+15550000117"} {
		err := s.destination.ImportRow(s.ctx, "other", "phone_numbers", s.importedNumber(e164, sipTrunkVendor, "sip_trunk_id", trunk))

		left, ok := errors.AsType[*NumbersLeftOutError](err)
		s.Require().True(ok, "%s: %v", e164, err)
		s.Equal([]string{e164}, left.Numbers)
		s.ErrorIs(err, ErrNumberHeldElsewhere, e164)
		s.NotErrorIs(err, ErrInvalidImport, "the import carries on past it")
		s.NotContains(err.Error(), "acme", e164)
	}

	held, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Empty(held)
}

// The source sends the number with every change to its row, so a batch refused for it would be
// refused on every run after it, and the move would never get past it.
func (s *DataMoveSuite) TestABatchOfChangesWritesEverythingButANumberAnotherCustomerHoldsHere() {
	s.Require().NoError(s.destination.PhoneNumbers.InsertOnSIPTrunk(s.ctx, &PhoneNumber{
		E164: "+15550000124", Country: "US", CustomerID: "acme", SIPTrunkID: s.trunkOf(s.destination, "acme").ID,
	}, nil))
	trunk := s.trunkOf(s.destination, "other").ID

	err := s.destination.ApplyChanges(s.ctx, "other", []DataChange{
		{Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber("+15550000124", sipTrunkVendor, "sip_trunk_id", trunk)},
		{Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber("+15550000125", sipTrunkVendor, "sip_trunk_id", trunk)},
	})

	left, ok := errors.AsType[*NumbersLeftOutError](err)
	s.Require().True(ok, "%v", err)
	s.Equal([]string{"+15550000124"}, left.Numbers)
	_, err = s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000125")
	s.NoError(err, "the change after it is written")
	_, err = s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000124")
	s.ErrorIs(err, ErrNoNumber)
}

// Another batch holds the lock of the number that sorts first and waits, uncommitted. A batch
// naming the other number first takes no lock of the two before it has the first: taken in the
// batch's order, it would hold the second while it waited, and a batch waiting on that second
// one would deadlock with it.
func (s *DataMoveSuite) TestABatchOfChangesTakesItsNumbersLocksInOneOrder() {
	trunk := s.trunkOf(s.destination, "other").ID
	first, second := "+15550000126", "+15550000127"
	if AdvisoryLockKey(numberHoldersLockSeed, first) > AdvisoryLockKey(numberHoldersLockSeed, second) {
		first, second = second, first
	}
	tx, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback() }()
	_, err = holders(s.ctx, tx, first)
	s.Require().NoError(err)

	applied := make(chan error, 1)
	go func() {
		applied <- s.destination.ApplyChanges(s.ctx, "other", []DataChange{
			{Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber(second, sipTrunkVendor, "sip_trunk_id", trunk)},
			{Table: "phone_numbers", Op: ChangeInsert, Payload: s.importedNumber(first, sipTrunkVendor, "sip_trunk_id", trunk)},
		})
	}()
	s.Require().Eventually(func() bool {
		var waiting int
		s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, `
SELECT count(*) FROM pg_locks
WHERE locktype = 'advisory' AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting))
		return waiting > 0
	}, 5*time.Second, 10*time.Millisecond)

	var free bool
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT pg_try_advisory_xact_lock((?)::bigint)", AdvisoryLockKey(numberHoldersLockSeed, second)).Scan(&free))
	s.True(free, "the number that sorts second is not held while the first is waited for")
	s.Require().NoError(tx.Commit())
	s.NoError(<-applied)
}

// A number given back at the source is only its bill's history, which moves whoever holds the
// number here now.
func (s *DataMoveSuite) TestANumberGivenBackIsImportedWhoeverHoldsItHere() {
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000118", Vendor: "plivo", Country: "US", CustomerID: "acme",
	}))

	trunk := s.trunkOf(s.destination, "other").ID
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers",
		s.importedNumber("+15550000118", sipTrunkVendor, "sip_trunk_id", trunk, "released_at", time.Now().UTC())))

	held, err := s.destination.PhoneNumbers.Select(s.ctx, "other", PhoneNumberFilter{IncludeReleased: true})
	s.Require().NoError(err)
	s.Require().Len(held, 1)
	s.NotNil(held[0].ReleasedAt)
}

// Both customers hold the number on their own trunks here, as two that added it before a
// number was held by one customer at a time can. The source's change to one's row still
// arrives, so its changes do not stop at the number.
func (s *DataMoveSuite) TestANumberTheCustomerHoldsHereIsWrittenAgainWhoeverElseHoldsIt() {
	trunk := s.trunkOf(s.destination, "other").ID
	row := s.importedNumber("+15550000120", sipTrunkVendor, "sip_trunk_id", trunk)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "other", "phone_numbers", row))
	s.Require().NoError(s.destination.PhoneNumbers.Insert(s.ctx, &PhoneNumber{
		E164: "+15550000120", Vendor: sipTrunkVendor, Country: "US", CustomerID: "acme",
		SIPTrunkID: s.trunkOf(s.destination, "acme").ID,
	}))
	var changed map[string]any
	s.Require().NoError(json.Unmarshal(row, &changed))
	changed["tags"] = map[string]string{"team": "sales"}
	again, err := json.Marshal(changed)
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "other", []DataChange{{Table: "phone_numbers", Op: ChangeUpdate, Payload: again}}))

	held, err := s.destination.PhoneNumbers.GetByE164(s.ctx, "other", "+15550000120")
	s.Require().NoError(err)
	s.Equal(map[string]string{"team": "sales"}, held.Tags)
}

// The import holds the number's lock until it commits: its insert is kept waiting on its trunk's
// row while a customer adds the number to its own trunk, which has to wait for the import and
// then finds the number held.
func (s *DataMoveSuite) TestOfAnImportAndAnAddOfOneNumberAtOnceTheSecondIsRefused() {
	theirs, ours := s.trunkOf(s.destination, "other"), s.trunkOf(s.destination, "acme")
	tx, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(s.ctx, "SELECT 1 FROM sip_trunks WHERE id = ? FOR UPDATE", theirs.ID)
	s.Require().NoError(err)
	waiting := func(want int) func() bool {
		return func() bool {
			var count int
			s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, `
SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&count))
			return count >= want
		}
	}

	imported := make(chan error, 1)
	go func() {
		imported <- s.destination.ImportRow(s.ctx, "other", "phone_numbers",
			s.importedNumber("+15550000121", sipTrunkVendor, "sip_trunk_id", theirs.ID))
	}()
	s.Require().Eventually(waiting(1), 5*time.Second, 10*time.Millisecond)
	added := make(chan error, 1)
	go func() {
		added <- s.destination.PhoneNumbers.InsertOnSIPTrunk(s.ctx, &PhoneNumber{
			E164: "+15550000121", Country: "US", CustomerID: "acme", SIPTrunkID: ours.ID,
		}, nil)
	}()
	s.Require().Eventually(waiting(2), 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(tx.Commit())

	s.NoError(<-imported)
	s.ErrorIs(<-added, ErrNumberHeldElsewhere)
}

// importedNumber is a number as an import file can carry it, under an id nothing here has,
// with any further columns given as name and value pairs.
func (s *DataMoveSuite) importedNumber(e164, vendor string, columns ...any) json.RawMessage {
	row := map[string]any{
		"id": rand.Int64N(1 << 50), "e164": e164, "vendor": vendor, "country": "US",
		"capabilities": []string{"voice"}, "monthly_cost_micros": 0, "customer_id": "whoever",
		"tags": map[string]string{}, "purchased_at": time.Now().UTC(), "released_at": nil,
	}
	for i := 0; i+1 < len(columns); i += 2 {
		row[columns[i].(string)] = columns[i+1]
	}
	encoded, err := json.Marshal(row)
	s.Require().NoError(err)
	return encoded
}

func (s *DataMoveSuite) TestAnImportedNumberCannotPointAtAnotherCustomersTrunk() {
	trunk := &SIPTrunk{
		ID: newID(), CustomerID: "other", Name: "main", Host: "trunk.example.com", Port: 5060,
		Transport: "tcp", Username: "agent", PasswordSealed: []byte{}, Codecs: []string{"PCMU"},
	}
	s.Require().NoError(s.destination.SIPTrunks.Insert(s.ctx, trunk))

	own := s.trunkOf(s.source, "acme")
	s.Require().NoError(s.source.PhoneNumbers.InsertOnSIPTrunk(s.ctx, &PhoneNumber{
		E164: "+15550000109", Country: "US", CustomerID: "acme", SIPTrunkID: own.ID,
	}, nil))
	numbers := s.export("acme").of("phone_numbers")
	s.Require().Len(numbers, 1)
	numbers[0]["sip_trunk_id"] = trunk.ID
	row, err := json.Marshal(numbers[0])
	s.Require().NoError(err)

	err = s.destination.ImportRow(s.ctx, "acme", "phone_numbers", row)
	s.True(isViolation(err, foreignKeyViolation), "a number on somebody else's trunk is refused: %v", err)
}

func (s *DataMoveSuite) trunkOf(store *Store, customerID string) *SIPTrunk {
	trunk := &SIPTrunk{
		ID: newID(), CustomerID: customerID, Name: "main", Host: "trunk.example.com", Port: 5060,
		Transport: "tcp", Username: "agent", PasswordSealed: []byte{},
	}
	s.Require().NoError(store.SIPTrunks.Insert(s.ctx, trunk))
	return trunk
}

func (s *DataMoveSuite) TestScheduledTasksMoveWithTheirRuns() {
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	task := &ScheduledTask{
		ID: "stretch", CustomerID: "acme", ConfigID: "config-1", UserID: "sam", CallerKind: "authenticated",
		Title: "Stretch", Instructions: "Remind Sam to stretch.", StartLocal: next, Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.source.ScheduledTasks.Insert(s.ctx, task, 25))
	s.Require().NoError(s.source.ScheduledTaskRuns.Insert(s.ctx, &ScheduledTaskRun{
		TaskID: "stretch", CustomerID: "acme", ScheduledFor: next.Add(-24 * time.Hour),
		State: ScheduledTaskRunDelivered, DeliveredTo: ScheduledTaskDeliveredConversation,
	}))

	s.move("acme", "moved")

	moved, err := s.destination.ScheduledTasks.Get(s.ctx, "moved", "stretch")
	s.Require().NoError(err)
	s.Equal("Remind Sam to stretch.", moved.Instructions)
	s.Equal("config-1", moved.ConfigID)
	s.Require().NotNil(moved.NextRunAt)
	s.Equal(next, moved.NextRunAt.UTC())
	runs, err := s.destination.ScheduledTaskRuns.Select(s.ctx, "moved", ScheduledTaskRunFilter{TaskID: "stretch", Limit: 25})
	s.Require().NoError(err)
	s.Require().Len(runs, 1, "the task's history moves with it")
	s.Equal(ScheduledTaskRunDelivered, runs[0].State)
}

// movedRequest imports a request recorded in the source, as an export from before usage ids
// carries it when old is set, and returns the destination's row.
func (s *DataMoveSuite) movedRequest(old bool) map[string]any {
	exported := s.export("acme").of("requests")
	s.Require().Len(exported, 1)
	if old {
		exported[0]["usage_id"] = nil
	}
	encoded, err := json.Marshal(exported[0])
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "requests", encoded))
	moved := s.exportFrom(s.destination, "acme").of("requests")
	s.Require().Len(moved, 1)
	return moved[0]
}

func (s *DataMoveSuite) TestARequestFromBeforeUsageIDsIsImportedWithTheSameIDEveryTime() {
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{Modality: "stt", CustomerID: "acme",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true}))

	first := s.movedRequest(true)
	again := s.movedRequest(true)

	s.NotEmpty(first["usage_id"], "the table refuses a new row without a usage id")
	s.Equal(first["usage_id"], again["usage_id"], "importing it again names the same unit of work")
}

func (s *DataMoveSuite) TestAnImportedRequestIsGivenAUsageIDOfItsOwnAndIsNeverShipped() {
	usageID := uuid.Must(uuid.NewV7())
	shippedAt := time.Now().UTC().Add(-time.Minute)
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{UsageID: usageID, Modality: "stt", CustomerID: "acme",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true, ToShip: true,
		ShippedAt: &shippedAt, ShipError: "missing_api_key"}))

	moved := s.movedRequest(false)
	again := s.movedRequest(false)

	s.NotEqual(usageID.String(), moved["usage_id"], "the usage id sent names a unit of work of the source's")
	s.Equal(moved["usage_id"], again["usage_id"], "importing it again names the same row")
	s.Equal(false, moved["to_ship"], "the deployment that recorded it bills it")
	s.Nil(moved["shipped_at"], "what the other deployment's usage service answered stays there")
	s.Equal("", moved["ship_error"])
}

func (s *DataMoveSuite) TestAnImportedRequestNamesNoGrant() {
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{UsageID: uuid.Must(uuid.NewV7()), Modality: "llm", CustomerID: "acme",
		Provider: "openai", Model: "m", StartedAt: time.Now().UTC(), Success: true, Billable: true, CostMicros: 500,
		LimitGrants: []int64{7, 8}}))

	moved := s.movedRequest(false)

	s.Empty(moved["limit_grants"], "the source's grant ids name other grants here")
}

// takenRequest writes a request of acme's with the id given, as two deployments' own
// sequences can each hand out.
func (s *DataMoveSuite) takenRequest(store *Store, id int64) *Request {
	request := &Request{ID: id, UsageID: uuid.Must(uuid.NewV7()), Modality: "stt", CustomerID: "acme",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true, ToShip: true}
	_, err := store.ShardDB().NewInsert().Model(request).Exec(s.ctx)
	s.Require().NoError(err)
	return request
}

// requestsByUsage is the destination's requests of acme by usage id.
func (s *DataMoveSuite) requestsByUsage() map[string]map[string]any {
	byUsage := map[string]map[string]any{}
	for _, row := range s.exportFrom(s.destination, "acme").of("requests") {
		byUsage[row["usage_id"].(string)] = row
	}
	return byUsage
}

func (s *DataMoveSuite) TestAMovedRequestNeverOverwritesTheDestinationsRowWithItsID() {
	id := time.Now().UnixNano() % 1_000_000_000_000
	own := s.takenRequest(s.destination, id)
	moved := s.takenRequest(s.source, id)

	s.move("acme", "acme")
	s.move("acme", "acme")

	rows := s.requestsByUsage()
	s.Require().Len(rows, 2, "the moved row beside the destination's own, once however often it is imported")
	s.EqualValues(id, rows[own.UsageID.String()]["id"])
	s.Equal(true, rows[own.UsageID.String()]["to_ship"], "the destination's own row is left as it was")
	delete(rows, own.UsageID.String())
	s.NotContains(rows, moved.UsageID.String(), "the moved row is given a usage id of the destination's")
	for _, row := range rows {
		s.NotEqualValues(id, row["id"], "the moved row is given an id of the destination's")
		s.Equal(false, row["to_ship"])
	}
}

func (s *DataMoveSuite) TestARequestWhoseIDsAnotherCustomerHoldsHereLandsBesideTheirs() {
	// Far from where either sequence draws, as a row of another deployment's would be.
	id := time.Now().UnixNano() % 1_000_000_000_000
	moved := s.takenRequest(s.source, id)
	held := s.takenRequest(s.destination, id)
	_, err := s.destination.ShardDB().ExecContext(s.ctx, "UPDATE requests SET customer_id = 'resident', usage_id = ? WHERE usage_id = ?", moved.UsageID, held.UsageID)
	s.Require().NoError(err)

	s.move("acme", "acme")
	s.move("acme", "acme")

	var owner string
	s.Require().NoError(s.destination.ShardDB().QueryRowContext(s.ctx,
		"SELECT customer_id FROM requests WHERE usage_id = ?", moved.UsageID).Scan(&owner))
	s.Equal("resident", owner, "the other customer's row is left as it was")
	rows := s.requestsByUsage()
	s.Require().Len(rows, 1, "the moved row, once however often it is imported")
	s.NotContains(rows, moved.UsageID.String(), "under a usage id of the destination's")
}

func (s *DataMoveSuite) TestALogTakenBackWhereItCameFromIsNotRefusedOverAnotherAppsLogWithItsCopysID() {
	s.seedLog("acme", "copied")
	// The destination has drawn ids of its own, so the copy's is not the one it came from.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, "SELECT setval('agent_logs_id_seq', nextval('agent_logs_id_seq') + 1000)")
	s.Require().NoError(err)
	s.move("acme", "acme")
	copied := s.logsHere("acme")
	s.Require().Len(copied, 1)
	for id := range copied {
		// The copy's id here is another app's log's back where it came from.
		_, err = s.source.GlobalDB().ExecContext(s.ctx, `
INSERT INTO agent_logs (id, customer_id, source, severity, event_type, message) VALUES (?, 'resident', 'agent', 'info', 'turn', 'theirs')`, id)
		s.Require().NoError(err)
	}

	for _, row := range s.exportFrom(s.destination, "acme").of("agent_logs") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.NoError(s.source.ImportRow(s.ctx, "acme", "agent_logs", encoded), "the log is the one it was copied from")
	}
}

func (s *DataMoveSuite) TestReimportingTheImportersOwnRowsIsTheSameAsImportingThemOnce() {
	s.seedAgentConfig(s.source, "acme", "mine")
	s.takenRequest(s.source, 3)

	s.move("acme", "acme")
	s.move("acme", "acme")

	s.Len(s.exportFrom(s.destination, "acme").of("agent_configs"), 1)
	s.Len(s.requestsByUsage(), 1)
}

func (s *DataMoveSuite) TestADeletedRequestIsReplayedByItsUsageID() {
	s.capture("acme")
	id := time.Now().UnixNano() % 1_000_000_000_000
	doomed := s.takenRequest(s.source, id)
	own := s.takenRequest(s.destination, id)
	cursor := s.move("acme", "acme")
	s.Require().Len(s.requestsByUsage(), 2)

	_, err := s.source.ShardDB().ExecContext(s.ctx, "DELETE FROM requests WHERE id = ?", id)
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().Len(changes, 1)
	s.Require().Equal(ChangeDelete, changes[0].Op)
	s.JSONEq(fmt.Sprintf(`{"usage_id": %q, "id": %d}`, doomed.UsageID, id), string(changes[0].Key))
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	rows := s.requestsByUsage()
	s.Len(rows, 1, "the moved row is deleted")
	s.Contains(rows, own.UsageID.String(), "the destination's row with the deleted row's id is not the row deleted")
}

func (s *DataMoveSuite) TestADeletedRequestFromBeforeUsageIDsIsReplayedToo() {
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{Modality: "stt", CustomerID: "acme",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true}))
	moved := s.movedRequest(true)
	sourceID := int64(s.export("acme").of("requests")[0]["id"].(float64))
	kept := s.takenRequest(s.destination, sourceID+1_000_000_000)

	// What the source records deleting a row the migration left without a usage id.
	key := fmt.Sprintf(`{"usage_id": null, "id": %d}`, sourceID)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{
		{Table: "requests", Op: ChangeDelete, Key: json.RawMessage(key)},
	}))

	rows := s.requestsByUsage()
	s.NotContains(rows, moved["usage_id"], "found by the usage id its import made from its source id")
	s.Contains(rows, kept.UsageID.String())
}

func (s *DataMoveSuite) TestADeleteNamingARequestRecordedHereLeavesIt() {
	id := time.Now().UnixNano() % 1_000_000_000_000
	own := s.takenRequest(s.destination, id)

	key := fmt.Sprintf(`{"usage_id": %q, "id": %d}`, own.UsageID, id)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{
		{Table: "requests", Op: ChangeDelete, Key: json.RawMessage(key)},
	}))

	s.Contains(s.requestsByUsage(), own.UsageID.String(), "a replayed delete names a moved row, never one recorded here")
}

func (s *DataMoveSuite) TestARequestImportedByTwoAppsIsHeldByEach() {
	s.takenRequest(s.source, time.Now().UnixNano()%1_000_000_000_000)
	exported := s.export("acme").of("requests")
	s.Require().Len(exported, 1)
	encoded, err := json.Marshal(exported[0])
	s.Require().NoError(err)

	s.Require().NoError(s.destination.ImportRow(s.ctx, "acme", "requests", encoded))
	s.Require().NoError(s.destination.ImportRow(s.ctx, "globex", "requests", encoded))

	s.Len(s.exportFrom(s.destination, "globex").of("requests"), 1, "the usage id is made from the app importing the row")
}

func (s *DataMoveSuite) TestADeleteNamingAMovedRequestInCapitalsFindsIt() {
	id := time.Now().UnixNano() % 1_000_000_000_000
	moved := s.takenRequest(s.source, id)
	s.move("acme", "acme")
	s.Require().Len(s.requestsByUsage(), 1)

	key := fmt.Sprintf(`{"usage_id": %q, "id": %d}`, strings.ToUpper(moved.UsageID.String()), id)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", []DataChange{
		{Table: "requests", Op: ChangeDelete, Key: json.RawMessage(key)},
	}))

	s.Empty(s.requestsByUsage(), "a usage id is the same uuid however it is written")
}

func (s *DataMoveSuite) TestARequestMovedBackIsOneRowWhereItWasRecorded() {
	home := s.takenRequest(s.source, time.Now().UnixNano()%1_000_000_000_000)
	s.move("acme", "acme")

	for _, row := range s.exportFrom(s.destination, "acme").of("requests") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, "acme", "requests", encoded))
		s.Require().NoError(s.source.ImportRow(s.ctx, "globex", "requests", encoded))
	}

	rows := s.exportFrom(s.source, "acme").of("requests")
	s.Require().Len(rows, 1, "the moved copy is the row it was copied from")
	s.Equal(home.UsageID.String(), rows[0]["usage_id"])
	s.Len(s.exportFrom(s.source, "globex").of("requests"), 1, "another app's import of it is a row of that app's")
}

func (s *DataMoveSuite) TestARequestMovedOnFromACopyIsOneRowWhereverItLands() {
	id := time.Now().UnixNano() % 1_000_000_000_000
	s.takenRequest(s.source, id)
	s.move("acme", "acme")
	_, err := s.source.ShardDB().ExecContext(s.ctx, "DELETE FROM requests WHERE id = ?", id)
	s.Require().NoError(err)
	for _, row := range s.exportFrom(s.destination, "acme").of("requests") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, "acme", "requests", encoded))
	}

	s.move("acme", "acme")

	s.Len(s.requestsByUsage(), 1, "a copy of a copy is the copy already here")
}

func (s *DataMoveSuite) TestARequestMovedOnTwiceAndBackIsOneRowWhereItWasRecorded() {
	id, err := cryptorand.Int(cryptorand.Reader, big.NewInt(1_000_000_000_000))
	s.Require().NoError(err)
	home := s.takenRequest(s.source, id.Int64())
	s.move("acme", "acme")

	// A third holder: the destination's copy, sent on to another customer there.
	for _, row := range s.exportFrom(s.destination, "acme").of("requests") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.destination.ImportRow(s.ctx, "globex", "requests", encoded))
	}
	for _, row := range s.exportFrom(s.destination, "globex").of("requests") {
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, "acme", "requests", encoded))
	}

	rows := s.exportFrom(s.source, "acme").of("requests")
	s.Require().Len(rows, 1, "a copy of a copy of a copy is the row it was copied from")
	s.Equal(home.UsageID.String(), rows[0]["usage_id"])
}

// drewNothing restarts the sequence behind a column, so the store has drawn nothing from it yet.
// A truncate leaves sequences where they were, and the databases outlive a run.
func (s *DataMoveSuite) drewNothing(store *Store, table, column string) {
	_, err := store.GlobalDB().ExecContext(s.ctx, "SELECT setval(pg_get_serial_sequence(?, ?), 1, false)", table, column)
	s.Require().NoError(err)
}

func (s *DataMoveSuite) TestAContactAddedToAMovedCampaignIsRungAfterTheMovedOnes() {
	s.drewNothing(s.destination, "campaign_contacts", "seq")
	campaign := &Campaign{CustomerID: "acme", Name: "renewals"}
	s.Require().NoError(s.source.Campaigns.Insert(s.ctx, campaign))
	// The source has handed out more places than the destination: its contacts' places are
	// numbers the destination's sequence has not reached.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "SELECT setval(pg_get_serial_sequence('campaign_contacts', 'seq'), 1000)")
	s.Require().NoError(err)
	_, _, err = s.source.CampaignContacts.InsertMany(s.ctx, campaign.ID, []Contact{{ToNumber: "+15550000001"}})
	s.Require().NoError(err)

	s.move("acme", "acme")
	_, _, err = s.destination.CampaignContacts.InsertMany(s.ctx, campaign.ID, []Contact{{ToNumber: "+15550000002"}})
	s.Require().NoError(err)

	contacts, err := s.destination.CampaignContacts.Select(s.ctx, campaign.ID, ContactFilter{})
	s.Require().NoError(err)
	s.Require().Len(contacts, 2)
	s.Equal("+15550000001", contacts[0].ToNumber, "a contact added here is rung after the ones that moved")
	s.Equal("+15550000002", contacts[1].ToNumber)
}

func (s *DataMoveSuite) TestAMovedRequestLeavesTheSequenceOfItsIDAlone() {
	s.drewNothing(s.destination, "requests", "id")
	s.takenRequest(s.source, 1_000_000_000)

	s.move("acme", "acme")
	usageID := uuid.Must(uuid.NewV7())
	s.Require().NoError(insertRequest(s.ctx, s.destination, &Request{UsageID: usageID, Modality: "stt", CustomerID: "acme",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true}))

	own := s.requestsByUsage()[usageID.String()]
	s.Require().NotNil(own)
	s.Less(own["id"].(float64), float64(1_000_000_000), "a moved request is given an id of the destination's, so the source's is reserved nowhere")
}

// seedLog writes a log of the customer's on the source, the way the router does, and answers its id.
func (s *DataMoveSuite) seedLog(customerID, message string) int64 {
	entry := &AgentLog{CustomerID: customerID, Source: "agent", Severity: "info", EventType: "turn", Message: message}
	s.Require().NoError(s.source.AgentLogs.Insert(s.ctx, entry))
	return entry.ID
}

// placeHere writes an agent log onto the destination as given, id included: the way an import
// from before AI-2445 wrote a copied one, or a log of the destination's own.
func (s *DataMoveSuite) placeHere(row map[string]any) {
	encoded, err := json.Marshal(row)
	s.Require().NoError(err)
	_, err = s.destination.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO agent_logs SELECT * FROM jsonb_populate_record(NULL::agent_logs, ?::jsonb)", string(encoded))
	s.Require().NoError(err)
	// An explicit id leaves the sequence where it was, and SetupTest truncates without
	// restarting it, so both sides draw in step: the destination's next id would be this one.
	// A deployment that wrote the log itself has drawn past it.
	_, err = s.destination.GlobalDB().ExecContext(s.ctx, "SELECT setval('agent_logs_id_seq', GREATEST("+
		"(SELECT max(id) FROM agent_logs), (SELECT last_value FROM agent_logs_id_seq)))")
	s.Require().NoError(err)
}

// exportedLog is the one agent log of acme's the source exports, as a row the test may edit.
func (s *DataMoveSuite) exportedLog() map[string]any {
	logs := s.export("acme").of("agent_logs")
	s.Require().Len(logs, 1)
	return logs[0]
}

// logsHere are a customer's agent logs on the destination: their message by id.
func (s *DataMoveSuite) logsHere(customerID string) map[int64]string {
	rows, err := s.destination.GlobalDB().QueryContext(s.ctx, "SELECT id, message FROM agent_logs WHERE customer_id = ?", customerID)
	s.Require().NoError(err)
	defer rows.Close()
	logs := map[int64]string{}
	for rows.Next() {
		var id int64
		var message string
		s.Require().NoError(rows.Scan(&id, &message))
		logs[id] = message
	}
	s.Require().NoError(rows.Err())
	return logs
}

func (s *DataMoveSuite) TestACopiedLogWhoseIDAnotherAppHoldsHereLandsUnderANewID() {
	id := s.seedLog("acme", "copied")
	// The same words, which makes it no copy of acme's: it is another app's.
	theirs := s.exportedLog()
	theirs["customer_id"] = "resident"
	s.placeHere(theirs)

	s.move("acme", "acme")

	s.Equal(map[int64]string{id: "copied"}, s.logsHere("resident"), "the other app's log is left as it was")
	copied := s.logsHere("acme")
	s.Require().Len(copied, 1, "the log is copied, not skipped")
	for copiedID, message := range copied {
		s.NotEqual(id, copiedID)
		s.Equal("copied", message)
	}
}

func (s *DataMoveSuite) TestACopiedLogWhoseIDTheAppHoldsHereForAnotherLogLeavesThatLog() {
	id := s.seedLog("acme", "copied")
	own := s.exportedLog()
	own["message"] = "written here"
	s.placeHere(own)

	s.move("acme", "acme")

	logs := s.logsHere("acme")
	s.Len(logs, 2, "both the log written here and the copied one are kept")
	s.Equal("written here", logs[id], "the log written here is not overwritten")
	s.Contains(slices.Collect(maps.Values(logs)), "copied")
}

func (s *DataMoveSuite) TestALogHereThatDiffersOnlyInWhenItWasIngestedIsAnotherLog() {
	id := s.seedLog("acme", "copied")
	own := s.exportedLog()
	own["ingested_at"] = "2026-10-01T00:00:00Z"
	s.placeHere(own)

	s.move("acme", "acme")

	s.Len(s.logsHere("acme"), 2, "two logs written at different times are two logs")
	var ingested time.Time
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, "SELECT ingested_at FROM agent_logs WHERE id = ?", id).Scan(&ingested))
	s.True(ingested.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)), "the log written here is not overwritten")
}

func (s *DataMoveSuite) TestCopyingLogsTwiceCopiesThemOnce() {
	s.seedLog("acme", "first")
	s.seedLog("acme", "second")

	s.move("acme", "acme")
	s.move("acme", "acme")

	s.ElementsMatch([]string{"first", "second"}, slices.Collect(maps.Values(s.logsHere("acme"))))
}

func (s *DataMoveSuite) TestALogCopiedUnderItsSourceIDBeforeIsNotCopiedAgain() {
	id := s.seedLog("acme", "copied")
	s.placeHere(s.exportedLog())

	s.move("acme", "acme")

	s.Equal(map[int64]string{id: "copied"}, s.logsHere("acme"))
}

func (s *DataMoveSuite) TestALogCopiedFromAnotherSourceLogIsNotTakenForThisOne() {
	id := s.seedLog("acme", "copied")
	// The same words under this id, copied here from another log of the source's: the source
	// wrote the same log twice.
	twin := s.exportedLog()
	twin["source_id"] = id + 1
	s.placeHere(twin)

	s.move("acme", "acme")

	s.Len(s.logsHere("acme"), 2)
}

func (s *DataMoveSuite) TestAReplayedLogIsWrittenOnce() {
	s.capture("acme")
	cursor := s.move("acme", "acme")
	s.seedLog("acme", "after the copy")
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().Len(changes, 1)

	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	s.move("acme", "acme")

	s.ElementsMatch([]string{"after the copy"}, slices.Collect(maps.Values(s.logsHere("acme"))))
}

func (s *DataMoveSuite) TestAReplayedDeleteOfALogRemovesItsCopyAndNotTheLogHoldingItsID() {
	s.capture("acme")
	id := s.seedLog("acme", "copied")
	own := s.exportedLog()
	own["message"] = "written here"
	s.placeHere(own)
	cursor := s.move("acme", "acme")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_logs WHERE id = ?", id)
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	s.Equal(map[int64]string{id: "written here"}, s.logsHere("acme"))
}

// recordedHere is what the destination recorded of the row of a table whose key column holds
// value: each change as its op and whether it holds the row.
func (s *DataMoveSuite) recordedHere(customerID, table, column, value string) []string {
	changes, _, err := s.destination.Changes(s.ctx, customerID, 0, 1000)
	s.Require().NoError(err)
	var found []string
	for _, change := range changes {
		var key map[string]json.RawMessage
		s.Require().NoError(json.Unmarshal(change.Key, &key))
		if change.Table == table && strings.Trim(string(key[column]), `"`) == value {
			found = append(found, fmt.Sprintf("%s %t", change.Op, len(change.Payload) > 0))
		}
	}
	return found
}

func (s *DataMoveSuite) TestAFollowerFollowedOnEmptiesWhatItRecordedOfAForgottenProfile() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "initech", time.Hour, time.Second))
	s.Require().NoError(s.source.Users.Insert(s.ctx, &User{CustomerID: "acme", ID: "anya", Kind: UserKindAuthenticated, Name: "Anya"}))
	// Under another app id, which the profile's key names.
	cursor := s.move("acme", "initech")
	s.Require().NoError(s.source.Users.Insert(s.ctx, &User{CustomerID: "acme", ID: "grace", Kind: UserKindAuthenticated, Name: "Grace"}))
	_, err := s.source.ForgetUserSettings(s.ctx, "acme", "anya", "forgotten", &AuditEntry{
		CustomerID: "acme", ResourceType: AuditEndUser, ResourceID: "forgotten", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "ops",
	})
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "initech", changes))

	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("initech", "users", "id", "anya")))
	s.Contains(s.recordedHere("initech", "users", "id", "grace"), "insert true", "a profile still here keeps what was recorded of it")
}

func (s *DataMoveSuite) TestAFollowerFollowedOnKeepsWhatItRecordedOfAnotherAppsProfileOfTheSameID() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "initech", time.Hour, time.Second))
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "other", time.Hour, time.Second))
	s.Require().NoError(s.destination.Users.Insert(s.ctx, &User{CustomerID: "other", ID: "anya", Kind: UserKindAuthenticated, Name: "Other"}))
	s.Require().NoError(s.source.Users.Insert(s.ctx, &User{CustomerID: "acme", ID: "anya", Kind: UserKindAuthenticated, Name: "Anya"}))
	cursor := s.move("acme", "initech")
	_, err := s.source.ForgetUserSettings(s.ctx, "acme", "anya", "forgotten", &AuditEntry{
		CustomerID: "acme", ResourceType: AuditEndUser, ResourceID: "forgotten", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "ops",
	})
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "initech", changes))

	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("initech", "users", "id", "anya")))
	s.Equal([]string{"insert true"}, s.recordedHere("other", "users", "id", "anya"))
}

func (s *DataMoveSuite) TestARefusedPageKeepsWhatTheFollowerRecordedOfTheRowsItDeletes() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "initech", time.Hour, time.Second))
	s.Require().NoError(s.source.Users.Insert(s.ctx, &User{CustomerID: "acme", ID: "anya", Kind: UserKindAuthenticated, Name: "Anya"}))
	cursor := s.move("acme", "initech")
	_, err := s.source.ForgetUserSettings(s.ctx, "acme", "anya", "forgotten", &AuditEntry{
		CustomerID: "acme", ResourceType: AuditEndUser, ResourceID: "forgotten", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "ops",
	})
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	changes = append(changes, DataChange{Table: "no_such_table", Op: ChangeDelete, Key: json.RawMessage(`{}`)})
	s.Require().ErrorIs(s.destination.ApplyChanges(s.ctx, "initech", changes), ErrInvalidImport)

	s.Equal([]string{"insert true"}, s.recordedHere("initech", "users", "id", "anya"))
}

func (s *DataMoveSuite) TestAFollowerFollowedOnEmptiesWhatItRecordedOfADeletedLogsCopy() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	id := s.seedLog("acme", "copied")
	own := s.exportedLog()
	own["message"] = "written here"
	s.placeHere(own)
	cursor := s.move("acme", "acme")
	var copied int64
	for logID, message := range s.logsHere("acme") {
		if message == "copied" {
			copied = logID
		}
	}
	s.Require().NotZero(copied)
	s.Require().NotEqual(id, copied, "the copy is known here by an id of this deployment's")

	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM agent_logs WHERE id = ?", id)
	s.Require().NoError(err)
	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("acme", "agent_logs", "id", strconv.FormatInt(copied, 10))))
	s.Equal([]string{"insert true"}, s.recordedHere("acme", "agent_logs", "id", strconv.FormatInt(id, 10)),
		"the log here holding the source's id keeps what was recorded of it")
}

func (s *DataMoveSuite) TestAFollowerFollowedOnEmptiesWhatItRecordedOfADeletedTaskAndItsRuns() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	s.seedScheduledTask("st-1", "acme", ScheduledTaskActive)
	cursor := s.move("acme", "acme")
	s.Require().NoError(s.source.ScheduledTasks.Delete(s.ctx, "acme", "st-1"))

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("acme", "scheduled_tasks", "id", "st-1")))
	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("acme", "scheduled_task_runs", "id", "st-1-run")))
}

func (s *DataMoveSuite) TestAFollowerFollowedOnEmptiesWhatItRecordedOfADeletedSessionsMessages() {
	s.capture("acme")
	s.Require().NoError(s.destination.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	id := s.pinnedSession("acme", 0)
	s.Require().NoError(s.source.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
		SessionID: id, OriginalMessageID: "message-1", CustomerID: "acme", SwitchID: "switch-1"}}))
	cursor := s.move("acme", "acme")
	s.Require().NoError(s.source.Sessions.Delete(s.ctx, "acme", id))

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))

	s.Equal([]string{"delete false"}, slices.Compact(s.recordedHere("acme", "agent_branch_messages", "original_message_id", "message-1")))
}

func (s *DataMoveSuite) TestACopiedLogIsNumberedUnderTheLockItsAppsLogsAreNumberedUnder() {
	s.seedLog("acme", "copied")
	encoded, err := json.Marshal(s.exportedLog())
	s.Require().NoError(err)
	// A log of acme's being written here, holding the lock AgentLogs.Insert takes.
	writing, err := s.destination.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = writing.Rollback() }()
	_, err = writing.ExecContext(s.ctx, "SELECT pg_advisory_xact_lock((?)::bigint)", AdvisoryLockKey(agentLogLockSeed, "acme"))
	s.Require().NoError(err)

	imported := make(chan error, 1)
	go func() { imported <- s.destination.ImportRow(s.ctx, "acme", "agent_logs", encoded) }()

	s.Eventually(func() bool {
		var waiting bool
		s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, "SELECT EXISTS (SELECT 1 FROM pg_locks"+
			" WHERE locktype = 'advisory' AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))").Scan(&waiting))
		return waiting
	}, 10*time.Second, 10*time.Millisecond, "the copy waits for the log being written")
	s.Empty(s.logsHere("acme"))
	s.Require().NoError(writing.Commit())
	select {
	case err := <-imported:
		s.Require().NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("the copy did not land once the log being written was")
	}
	s.Len(s.logsHere("acme"), 1)
}

func (s *DataMoveSuite) TestTheSameLogUnderAnotherIDHereIsNotTakenForACopy() {
	id := s.seedLog("acme", "copied")
	// Written here the same, but never copied from this log: a copy kept the source's id.
	same := s.exportedLog()
	same["id"] = id + 1000
	s.placeHere(same)

	s.move("acme", "acme")

	s.Len(s.logsHere("acme"), 2)
}

func (s *DataMoveSuite) TestMigrateBuildsTheIndexCopiedLogsAreKnownByAgain() {
	// As somebody dropping it by hand, or a CONCURRENTLY build that failed, leaves it.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, "DROP INDEX CONCURRENTLY agent_logs_source_idx")
	s.Require().NoError(err)
	s.seedLog("acme", "copied")

	s.Require().NoError(s.destination.Migrate(s.ctx))
	s.move("acme", "acme")
	s.move("acme", "acme")

	s.Len(s.logsHere("acme"), 1)
}

func (s *DataMoveSuite) TestACopiedRequestOfAnAgentIsLoggedHereOnlyByItsCopiedLog() {
	// With one database, the trigger on requests logs a request of an agent where it is written.
	s.Require().NoError(insertRequest(s.ctx, s.source, &Request{Modality: "stt", CustomerID: "acme", AgentID: "agent",
		Provider: "deepgram", Model: "flux", StartedAt: time.Now().UTC(), Success: true}))
	logged := s.export("acme").of("agent_logs")
	s.Require().Len(logged, 1, "the source logged the request")

	s.move("acme", "acme")

	s.Equal([]string{logged[0]["message"].(string)}, slices.Collect(maps.Values(s.logsHere("acme"))),
		"the request is logged once here: by the log copied with it")
}

func (s *DataMoveSuite) TestALogHereThatDiffersInAnyColumnIsAnotherLog() {
	// Every column a copy writes but the source's id, each set apart from the copied log's.
	differing := map[string]any{
		"customer_id": "resident",
		"config_id":   "another-config",
		"agent_id":    "another-agent",
		"session_id":  "another-session",
		"user_id":     "another-user",
		"source":      "system",
		"severity":    "error",
		"event_type":  "provider_request",
		"message":     "written here",
		"occurred_at": "2026-10-01T00:00:00Z",
		"ingested_at": "2026-10-01T00:00:00Z",
		"details":     map[string]any{"written": "here"},
	}
	for column, value := range differing {
		s.Run(column, func() {
			s.SetupTest()
			s.seedLog("acme", "copied")
			here := s.exportedLog()
			s.Require().NotEqual(value, here[column], "the log here differs from the copied one")
			here[column] = value
			s.placeHere(here)

			s.move("acme", "acme")

			var logs int
			s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM agent_logs").Scan(&logs))
			s.Equal(2, logs, "a log here differing in %s is not the copied one", column)
		})
	}
}

func (s *DataMoveSuite) TestALogCopiedBackWhereItCameFromIsNotCopiedAgain() {
	// Each deployment draws its own ids: the copy holds another id than the log it came from.
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, "SELECT setval('agent_logs_id_seq', (SELECT last_value FROM agent_logs_id_seq) + 1000)")
	s.Require().NoError(err)
	id := s.seedLog("acme", "original")
	s.move("acme", "acme")

	for _, row := range s.exportFrom(s.destination, "acme").of("agent_logs") {
		s.Require().NotEqual(float64(id), row["id"], "the copy was given an id of the destination's")
		encoded, err := json.Marshal(row)
		s.Require().NoError(err)
		s.Require().NoError(s.source.ImportRow(s.ctx, "acme", "agent_logs", encoded))
	}

	var logs []int64
	s.Require().NoError(s.source.GlobalDB().NewSelect().Table("agent_logs").Column("id").Where("customer_id = 'acme'").Scan(s.ctx, &logs))
	s.Equal([]int64{id}, logs, "the log that went away and came back is the one log it was")
}

// The trigger on a shard's tables takes the capture starts' lock on a repeatable read write, as
// the shared database's do, so the shard keeps the table too.
func (s *ShardedStoreSuite) TestARepeatableReadWriteToAShardTableIsNotRefused() {
	tx, err := s.store.shard.BeginTx(s.ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(s.ctx, "INSERT INTO calls (id, customer_id, call_id, agent_id) VALUES ('c', 'acme', 'c', 'agent')")
	s.Require().NoError(err)
	s.NoError(tx.Commit())
}

// An export from a release before the plugin tables were dropped still carries their rows, and
// changes to them; an import skips them rather than failing the whole move.
func (s *DataMoveSuite) TestAnImportSkipsTheRowsOfARetiredTable() {
	connection := json.RawMessage(`{"id": "c1", "customer_id": "acme", "config_id": "x", "plugin_id": "slack", "access_token": "xoxb"}`)
	for _, table := range retiredTables {
		s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", table, connection), table)
	}
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", []DataChange{
		{Table: "agent_plugin_connections", Op: ChangeInsert, Key: json.RawMessage(`{"id": "c1"}`), Payload: connection},
		{Table: "agent_plugin_connections", Op: ChangeDelete, Key: json.RawMessage(`{"id": "c1"}`)},
	}))

	var present bool
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx,
		"SELECT to_regclass('agent_plugin_connections') IS NOT NULL").Scan(&present))
	s.False(present)
	s.ErrorContains(s.destination.ImportRow(s.ctx, "moved", "no_such_table", connection), `the table "no_such_table" is not in an export`,
		"only the retired tables are skipped")
}

// An export carries no tag rollup rows: the tables are to be dropped, and a router whose
// move list names a dropped table fails to start.
func (s *DataMoveSuite) TestAnExportCarriesNoTagRollupRows() {
	s.execute(s.source.ShardDB(), "TRUNCATE stats_tags_hourly, stats_tags_daily")
	_, err := s.source.ShardDB().ExecContext(s.ctx, `INSERT INTO stats_tags_hourly
		(modality, customer_id, tag_key, tag_value, bucket, audio_ms_total, characters_total, input_tokens_total,
		 cached_input_tokens_total, output_tokens_total, cost_micros_total, request_count, error_count)
		VALUES ('llm', 'acme', 'project', 'support', '2026-01-01 00:00:00+00', 0, 0, 0, 0, 0, 0, 3, 0)`)
	s.Require().NoError(err)

	s.Empty(s.export("acme").of("stats_tags_hourly"))
}

// Catches an import of an older export that fails or writes a table nothing reads.
func (s *DataMoveSuite) TestAnImportSkipsTheTagRollupsAnOlderExportCarries() {
	s.execute(s.destination.ShardDB(), "TRUNCATE stats_tags_hourly, stats_tags_daily")
	key := json.RawMessage(`{"modality": "llm", "customer_id": "acme", "tag_key": "project", "tag_value": "support", "bucket": "2026-01-01T00:00:00Z"}`)
	row := json.RawMessage(`{"modality": "llm", "customer_id": "acme", "tag_key": "project", "tag_value": "support", "bucket": "2026-01-01T00:00:00Z",
		"audio_ms_total": 0, "characters_total": 0, "input_tokens_total": 0, "cached_input_tokens_total": 0, "output_tokens_total": 0,
		"images_total": 0, "cost_micros_total": 0, "request_count": 3, "error_count": 0}`)
	s.Require().NoError(s.destination.ImportRow(s.ctx, "moved", "stats_tags_hourly", row))
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "moved", []DataChange{
		{Seq: 1, Table: "stats_tags_daily", Op: ChangeInsert, At: time.Now(), Key: key, Payload: row},
		{Seq: 2, Table: "stats_tags_daily", Op: ChangeDelete, At: time.Now(), Key: key},
	}))

	for _, table := range []string{"stats_tags_hourly", "stats_tags_daily"} {
		count, err := s.destination.ShardDB().NewSelect().Table(table).Where("customer_id = ?", "moved").Count(s.ctx)
		s.Require().NoError(err)
		s.Zero(count, table)
	}
}

// importAsOlder copies everything a customer has to the other deployment as an export from an
// older release carries it: each table's columns named again under the names renamed gives.
func (s *DataMoveSuite) importAsOlder(from, to string, renamed map[string]map[string]string) {
	reservation, err := s.destination.ReserveImportedIDs(s.ctx)
	s.Require().NoError(err)
	for _, row := range s.export(from).rows {
		for current, older := range renamed[row.table] {
			row.row[older] = row.row[current]
			delete(row.row, current)
		}
		encoded, err := json.Marshal(row.row)
		s.Require().NoError(err)
		s.Require().NoError(reservation.Cover(s.ctx, row.table, encoded))
		s.Require().NoError(s.destination.ImportRow(s.ctx, to, row.table, encoded))
	}
}

// An export from a release before the lease was named as the queue's carries it as held_until;
// the run arrives still held until then rather than written off as never held.
func (s *DataMoveSuite) TestARunFromAnOlderReleaseKeepsItsLease() {
	simulation := Simulation{CustomerID: "acme", Name: "order status", Mode: SimulationText,
		ConfigID: "config", Scenario: "ask where the order is", Assertion: "it says where"}
	s.Require().NoError(s.source.Simulations.Insert(s.ctx, &simulation))
	run := SimulationRun{CustomerID: "acme", SimulationID: simulation.ID, Mode: SimulationText}
	s.Require().NoError(s.source.SimulationRuns.Start(s.ctx, &run, []SimulationCase{{Scenario: simulation.Scenario}}, time.Hour))
	s.Require().NotNil(run.LeaseUntil)

	s.importAsOlder("acme", "acme", map[string]map[string]string{"simulation_runs": {"lease_until": "held_until"}})

	moved, err := s.destination.SimulationRuns.Get(s.ctx, "acme", run.ID)
	s.Require().NoError(err)
	s.Require().NotNil(moved.LeaseUntil)
	s.True(run.LeaseUntil.Equal(*moved.LeaseUntil), "held until %s, arrived held until %s", run.LeaseUntil, moved.LeaseUntil)
}

// An export from a release before agent_configs grouped its columns names four of them as they
// were; what they held arrives under the new names rather than as their defaults.
func (s *DataMoveSuite) TestAConfigFromAnOlderReleaseKeepsItsRenamedSettings() {
	config := AgentConfig{CustomerID: "acme", Name: "support",
		Sandbox:      AgentSandbox{Provider: SandboxDaytona},
		EpisodeCards: AgentEpisodeCards{On: true},
		Channels: AgentAnswersIn{
			Lines: AgentChannels{Identity: "link"},
			Chat:  []ChatChannel{{Type: "team"}},
		},
	}
	s.Require().NoError(s.source.AgentConfigs.Insert(s.ctx, &config))

	s.importAsOlder("acme", "acme", map[string]map[string]string{"agent_configs": {
		"sandbox_provider": "sandbox", "episode_cards_on": "episode_cards",
		"channels_lines": "channels", "channels_chat": "chat_channels",
	}})

	moved, err := s.destination.AgentConfigs.Get(s.ctx, "acme", config.ID)
	s.Require().NoError(err)
	s.Equal(config.Sandbox, moved.Sandbox)
	s.Equal(config.EpisodeCards, moved.EpisodeCards)
	s.Equal(config.Channels, moved.Channels)
}

func (s *StoreSuite) TestAnExportOutlastsTheIdleLimitOfAServingTransaction() {
	limited := s.limitedStore()
	s.boundConfig("app")

	rows := 0
	_, err := limited.ExportCustomer(s.ctx, "app", func(string, json.RawMessage) error {
		if rows == 0 {
			// A reader slower than the limit leaves every transaction of the export idle.
			time.Sleep(3 * shortLimit)
		}
		rows++
		return nil
	})

	s.Require().NoError(err)
	s.Positive(rows)
}

func (s *StoreSuite) TestAnExportStatementOutlastsTheServingStatementLimit() {
	limited := s.limitedStore()
	s.boundConfig("app")
	holder, err := s.store.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer holder.Rollback() //nolint:errcheck // only ever holds the lock
	_, err = holder.ExecContext(s.ctx, "LOCK TABLE skills IN ACCESS EXCLUSIVE MODE")
	s.Require().NoError(err)
	release := time.AfterFunc(3*shortLimit, func() { _ = holder.Rollback() })
	defer release.Stop()

	_, err = limited.ExportCustomer(s.ctx, "app", func(string, json.RawMessage) error { return nil })

	s.Require().NoError(err, "the read of skills waited on the lock past the serving limit")
}

func (s *DataMoveSuite) TestABacklogOfChangesIsPrunedWhole() {
	kept := s.source.writeBatch.Swap(1)
	s.T().Cleanup(func() { s.source.writeBatch.Store(kept) })
	s.TestPruningDropsWhatNobodyCanResumeFrom()
}

// cutAfterFirstPrune cancels its context once a statement pruning data_changes has run.
type cutAfterFirstPrune struct{ cancel context.CancelFunc }

func (c cutAfterFirstPrune) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (c cutAfterFirstPrune) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.Contains(event.Query, "DELETE FROM data_changes") {
		c.cancel()
	}
}

func (s *DataMoveSuite) TestAPruneCutShortAfterOneBatchHasDroppedTheLowestChangeAndSaidSo() {
	s.capture("acme")
	for _, name := range []string{"one", "two", "three"} {
		s.seedAgentConfig(s.source, "acme", name)
	}
	s.age()
	var seqs []int64
	s.Require().NoError(s.source.GlobalDB().NewRaw("SELECT seq FROM data_changes WHERE customer_id = 'acme' ORDER BY seq").Scan(s.ctx, &seqs))
	s.Require().Len(seqs, 3)
	// The lowest is rewritten, so it is the last row a read in no order meets.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_changes SET at = at WHERE seq = ?", seqs[0])
	s.Require().NoError(err)
	var database string
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx, "SELECT current_database()").Scan(&database))
	parsed, err := url.Parse(os.Getenv(DSNEnvVar))
	s.Require().NoError(err)
	parsed.Path = "/" + database
	pruning, err := Open(parsed.String())
	s.Require().NoError(err)
	defer pruning.Close()
	pruning.writeBatch.Store(1)
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	pruning.GlobalDB().AddQueryHook(cutAfterFirstPrune{cancel: cancel})

	_, err = pruning.PruneDataChanges(ctx, 7*24*time.Hour)

	s.Require().ErrorIs(err, context.Canceled)
	var left []int64
	s.Require().NoError(s.source.GlobalDB().NewRaw("SELECT seq FROM data_changes WHERE customer_id = 'acme' ORDER BY seq").Scan(s.ctx, &left))
	s.Equal(seqs[1:], left, "the lowest went first")
	var through int64
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT pruned_through FROM data_change_capture WHERE customer_id = 'acme'").Scan(&through))
	s.Equal(seqs[0], through)
}

func (s *DataMoveSuite) TestACaptureStartGivenLongerThanTheStatementLimitGivesUpAsWritesOpen() {
	before := s.beginAt(sql.LevelRepeatableRead)
	defer before.Rollback() //nolint:errcheck // only holds the starts
	s.writeIn(before, "acme", "looked before the start")

	err := s.source.StartDataCapture(s.ctx, "acme", time.Hour, 30*time.Second)

	s.ErrorIs(err, ErrWritesOpen, "not a statement the statement limit ended: %v", err)
}

func (s *DataMoveSuite) TestAMovedNumberArrivesWithNoHiddenRuleID() {
	// A number's hidden rule id names a rule in the source's Stream app.
	s.ownNumber("+15550000190")
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE phone_numbers SET hidden_route_id = 'rule-there' WHERE e164 = '+15550000190'")
	s.Require().NoError(err)

	s.move("acme", "acme")

	var hidden *string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, "SELECT hidden_route_id FROM phone_numbers WHERE e164 = '+15550000190'").Scan(&hidden))
	s.Nil(hidden)
}

func (s *DataMoveSuite) TestACopyTakenAgainKeepsTheHiddenRuleIDOfTheDestinationsLine() {
	attached := s.numberAttachedHere("+15550000191")
	_, err := s.destination.GlobalDB().ExecContext(s.ctx, "UPDATE phone_numbers SET hidden_route_id = ? WHERE e164 = '+15550000191'", attached.StreamRouteID)
	s.Require().NoError(err)
	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE phone_numbers SET hidden_route_id = 'rule-there', tags = '{\"team\": \"sales\"}' WHERE e164 = '+15550000191'")
	s.Require().NoError(err)

	s.move("acme", "acme")

	var hidden *string
	s.Require().NoError(s.destination.GlobalDB().QueryRowContext(s.ctx, "SELECT hidden_route_id FROM phone_numbers WHERE e164 = '+15550000191'").Scan(&hidden))
	s.Require().NotNil(hidden)
	s.Equal(attached.StreamRouteID, *hidden)
}
