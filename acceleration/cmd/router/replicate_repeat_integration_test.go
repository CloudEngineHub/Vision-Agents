//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store/storetest"
)

// ReplicateRepeatSuite runs `router replicate` more than once between two real stores: a source
// served the way the router serves /v1/data/export and /v1/data/changes for the app acme, and a
// target.
type ReplicateRepeatSuite struct {
	suite.Suite
	ctx    context.Context
	source *store.Store
	target *store.Store
	server *httptest.Server
	// exports counts the exports the source was asked for.
	exports int
	// truncated makes the source's export stop before its cursor line, as a broken stream does.
	truncated bool
	// changesDown makes the source answer the changes 503.
	changesDown bool
	// pageSize is how many changes the source answers in a page.
	pageSize int
	// logged is what the runs logged.
	logged *bytes.Buffer
}

func TestReplicateRepeatSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReplicateRepeatSuite))
}

func (s *ReplicateRepeatSuite) SetupTest() {
	s.ctx = context.Background()
	s.exports, s.truncated, s.changesDown, s.pageSize = 0, false, false, 500
	s.logged = &bytes.Buffer{}
	s.source = s.emptyStore("repeat_source")
	s.target = s.emptyStore("repeat_target")
	s.server = httptest.NewServer(http.HandlerFunc(s.serveSource))
	s.T().Cleanup(s.server.Close)
}

// emptyStore is a migrated store on a database of this suite's own, freshly cloned from the
// pre-migrated template.
func (s *ReplicateRepeatSuite) emptyStore(name string) *store.Store {
	dsn := os.Getenv(dsnEnvVar)
	if dsn == "" {
		s.T().Skipf("%s not set", dsnEnvVar)
	}
	own, err := storetest.FreshDatabase(s.ctx, dsn, name)
	s.Require().NoError(err)
	opened, err := store.Open(own)
	s.Require().NoError(err)
	s.T().Cleanup(func() { opened.Close() })
	return opened
}

// serveSource answers the export and the changes from the source store, as internal/api/datamove.go
// does.
func (s *ReplicateRepeatSuite) serveSource(w http.ResponseWriter, r *http.Request) {
	if message := signedAsTheSourceServer(r); message != "" {
		http.Error(w, message, http.StatusUnauthorized)
		return
	}
	if err := s.source.StartDataCapture(r.Context(), "acme", time.Hour, time.Second); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	switch r.URL.Path {
	case "/v1/data/export":
		s.exports++
		encoder := json.NewEncoder(w)
		cursor, err := s.source.ExportCustomer(r.Context(), "acme", func(table string, row json.RawMessage) error {
			return encoder.Encode(map[string]any{"table": table, "row": row})
		})
		if err != nil || s.truncated {
			return
		}
		_ = encoder.Encode(map[string]any{"cursor": cursor, "customer": "acme"})
	case "/v1/data/changes":
		if s.changesDown {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		changes, cursor, err := s.source.Changes(r.Context(), "acme", after, s.pageSize)
		if errors.Is(err, store.ErrChangesExpired) {
			w.WriteHeader(http.StatusGone)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(changePage{Changes: changes, Cursor: cursor, CaughtUp: len(changes) < s.pageSize})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// signedAsTheSourceServer is what the router checks of a request to the source: the app's api_key
// in the query and a server token signed with the app's secret. It is empty when both hold.
func signedAsTheSourceServer(r *http.Request) string {
	if r.URL.Query().Get("api_key") != sourceKey {
		return "the api_key is not the source's"
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "no bearer token"
	}
	var claims jwt.MapClaims
	_, err := jwt.ParseWithClaims(bearer, &claims, func(*jwt.Token) (any, error) { return []byte(sourceSecret), nil },
		jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		return err.Error()
	}
	if claims["kind"] != "server" {
		return "the token is not a server token"
	}
	return ""
}

// once runs `router replicate --once` against the source, with --as when as is not empty and
// with --full when full is, on a deployment whose retention is retention.
func (s *ReplicateRepeatSuite) onceWithin(as string, full bool, retention time.Duration) error {
	args := []string{"--from", s.server.URL, "--api-key", sourceKey, "--api-secret", sourceSecret,
		"--once", "--poll", "1ms"}
	if as != "" {
		args = append(args, "--as", as)
	}
	if full {
		args = append(args, "--full")
	}
	options, err := parseReplicate(args)
	s.Require().NoError(err)
	reservation, err := s.target.ReserveImportedIDs(s.ctx)
	s.Require().NoError(err)
	settings := config.Config{DataMove: config.DataMove{Retention: retention}}
	return options.copyAndFollow(s.ctx, settings, s.target, reservation, slog.New(slog.NewTextHandler(s.logged, nil)))
}

func (s *ReplicateRepeatSuite) once(as string, full bool) error {
	return s.onceWithin(as, full, time.Hour)
}

// copiedBefore is a first copy of acme made by a run that saved no cursor, with numbers 1 and 2,
// number 2 then edited here.
func (s *ReplicateRepeatSuite) copiedBefore() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("", false))
	_, err := s.target.GlobalDB().ExecContext(s.ctx, "DELETE FROM data_move_cursors")
	s.Require().NoError(err)
	s.tagged(s.target, 2, "edited here")
}

// recorded records a number of acme's at the source, its digits the number given.
func (s *ReplicateRepeatSuite) recorded(digits int) {
	number := &store.PhoneNumber{E164: e164(digits), Vendor: "sip_trunk", Country: "US", CustomerID: "acme"}
	s.Require().NoError(s.source.PhoneNumbers.Insert(s.ctx, number))
}

// tagged sets the label tag of a number of acme's in a store.
func (s *ReplicateRepeatSuite) tagged(in *store.Store, digits int, label string) {
	_, err := in.GlobalDB().ExecContext(s.ctx, "UPDATE phone_numbers SET tags = jsonb_build_object('label', ?::text) WHERE e164 = ?",
		label, e164(digits))
	s.Require().NoError(err)
}

// label is a number's label tag on the target, empty when it has none and "missing" when the
// target lacks the number.
func (s *ReplicateRepeatSuite) label(digits int) string {
	var label *string
	var held bool
	s.Require().NoError(s.target.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) > 0, max(tags->>'label') FROM phone_numbers WHERE customer_id = 'acme' AND e164 = ?",
		e164(digits)).Scan(&held, &label))
	if !held {
		return "missing"
	}
	if label == nil {
		return ""
	}
	return *label
}

// saved is the cursor the target saved for acme's copy from the source.
func (s *ReplicateRepeatSuite) saved() *store.MoveCursor {
	saved, err := s.target.MoveCursors.Get(s.ctx, "acme", s.server.URL)
	s.Require().NoError(err)
	return saved
}

func e164(digits int) string {
	return fmt.Sprintf("+1555%07d", digits)
}

// The values a first copy lands are what one landed before runs saved a cursor (a probe on
// 60c9d2245: "source", "", one export).
func (s *ReplicateRepeatSuite) TestAFirstCopyBringsEverythingAndSavesTheCursor() {
	s.recorded(1)
	s.recorded(2)
	s.tagged(s.source, 1, "source")

	s.Require().NoError(s.once("", false))

	s.Equal("source", s.label(1))
	s.Equal("", s.label(2))
	s.Equal(1, s.exports)
	saved := s.saved()
	s.Require().NotNil(saved)
	s.NotNil(saved.Cursor, "a finished copy saves the cursor it carries on from")
	s.WithinDuration(time.Now(), saved.ReadAt, time.Minute)
}

// A page of changes and a full copy each stop at a row that names another app's row here.
func (s *ReplicateRepeatSuite) TestARunStopsAtARowThatNamesAnotherAppsRowNamingIt() {
	for _, in := range []*store.Store{s.source, s.target} {
		_, err := in.GlobalDB().ExecContext(s.ctx, "INSERT INTO agent_sessions (id, customer_id, state) VALUES ('theirs', 'resident', '')")
		s.Require().NoError(err)
	}
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "INSERT INTO agent_responses (id, session_id, customer_id) VALUES ('turn', 'theirs', 'acme')")
	s.Require().NoError(err)
	for _, full := range []bool{false, true} {
		err = s.once("acme", full)

		s.Require().ErrorIs(err, store.ErrInvalidImport)
		s.ErrorContains(err, `the row with the key {"id":"turn"} in the table "agent_responses"`)
		turns, err := s.target.Responses.Select(s.ctx, "acme", "theirs", store.ResponseFilter{})
		s.Require().NoError(err)
		s.Empty(turns)
	}
}

func (s *ReplicateRepeatSuite) TestARepeatOnceBringsOnlyTheChangesSinceItsCursor() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("", false))
	s.tagged(s.target, 2, "edited here")
	s.tagged(s.source, 1, "source again")
	s.recorded(3)

	s.Require().NoError(s.once("acme", false))

	s.Equal("source again", s.label(1), "a change at the source since the first copy arrives")
	s.Equal("", s.label(3), "a number recorded at the source since the first copy arrives")
	s.Equal("edited here", s.label(2), "a row the source left alone keeps what was done to it here")
	s.Equal(1, s.exports, "a repeat run with --as asks for no export")
}

// heldHere gives another app a number of acme's here, bought, as it holds it before acme moves.
func (s *ReplicateRepeatSuite) heldHere(digits int) {
	s.Require().NoError(s.target.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{
		E164: e164(digits), Vendor: "plivo", Country: "US", CustomerID: "globex",
	}))
}

func (s *ReplicateRepeatSuite) TestACopyLeavesOutANumberAnotherAppHoldsHereAndCarriesOn() {
	s.recorded(1)
	s.recorded(2)
	s.heldHere(1)

	s.Require().NoError(s.once("", false))

	s.Equal("missing", s.label(1))
	s.Equal("", s.label(2), "the rows after it are copied")
	s.NotNil(s.saved().Cursor, "the copy finished")
	s.Contains(s.logged.String(), "numbers=1", "the run says how many it left out")
}

// The source sends the number with every change to its row, so a follow stopped at it would stop
// at it again on every run after.
func (s *ReplicateRepeatSuite) TestAFollowLeavesOutANumberAnotherAppHoldsHereAndMovesItsCursor() {
	s.recorded(1)
	s.Require().NoError(s.once("", false))
	copied := *s.saved().Cursor
	s.heldHere(3)
	s.recorded(3)
	s.recorded(4)

	s.Require().NoError(s.once("acme", false))

	s.Equal("missing", s.label(3))
	s.Equal("", s.label(4), "the change after it arrives")
	s.Greater(*s.saved().Cursor, copied, "the cursor moved past it")
	s.Contains(s.logged.String(), "numbers=1", "the run says how many it left out")
}

func (s *ReplicateRepeatSuite) TestARepeatOnceWithoutAsWritesNoRowOfTheExport() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("", false))
	s.tagged(s.target, 1, "edited here")
	s.tagged(s.target, 2, "edited here")
	s.tagged(s.source, 2, "source again")

	s.Require().NoError(s.once("", false))

	s.Equal("edited here", s.label(1), "the export's first row, which names the app, is not written")
	s.Equal("source again", s.label(2), "the change since the cursor is")
}

func (s *ReplicateRepeatSuite) TestAThirdRunDoesNotReplayWhatTheSecondBrought() {
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	s.tagged(s.source, 1, "source again")
	s.Require().NoError(s.once("acme", false))
	s.tagged(s.target, 1, "edited here")

	s.Require().NoError(s.once("acme", false))

	s.Equal("edited here", s.label(1), "each page followed saves the cursor past it")
}

func (s *ReplicateRepeatSuite) TestARepeatOnceForAnAppTheSourceNowHoldsNothingOfAppliesItsDeletes() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("", false))
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM phone_numbers WHERE customer_id = 'acme'")
	s.Require().NoError(err)

	// The export is empty, so only its last line names the app.
	s.Require().NoError(s.once("", false))

	s.Equal("missing", s.label(1))
	s.Equal("missing", s.label(2))
}

func (s *ReplicateRepeatSuite) TestACopyWhoseChangesWereNotReadStillSavesTheExportsCursor() {
	s.recorded(1)
	s.changesDown = true
	s.Require().Error(s.once("acme", false))
	s.changesDown = false
	s.tagged(s.target, 1, "edited here")

	s.Require().NoError(s.once("acme", false))

	s.Equal("edited here", s.label(1), "the next run carries on from the export's cursor")
	s.Equal(1, s.exports)
}

func (s *ReplicateRepeatSuite) TestACopyThatStoppedPartwayIsCopiedAgainWithoutFull() {
	s.recorded(1)
	s.truncated = true
	s.Require().ErrorContains(s.once("", false), "the export stopped before it finished")
	s.truncated = false
	s.tagged(s.target, 1, "edited here")
	s.tagged(s.source, 1, "source")

	s.Require().NoError(s.once("", false), "a copy that never finished is not one to protect")

	s.Equal("source", s.label(1))
	s.Equal(2, s.exports)
}

func (s *ReplicateRepeatSuite) TestAnAppCopiedBeforeRunsSavedACursorIsRefused() {
	s.copiedBefore()

	err := s.once("", false)

	s.Require().ErrorContains(err, "acme already has data here (a row in phone_numbers)")
	s.ErrorContains(err, "--full")
	s.Equal("edited here", s.label(2), "nothing is written over it")
}

func (s *ReplicateRepeatSuite) TestAnAppCopiedBeforeRunsSavedACursorIsRefusedWithAsBeforeAnyExport() {
	s.copiedBefore()

	s.Require().ErrorContains(s.once("acme", false), "--full")

	s.Equal(1, s.exports, "the refusal asks the source for nothing")
	s.Equal("edited here", s.label(2))
}

func (s *ReplicateRepeatSuite) TestFullCopiesEverythingAgainAndSavesTheCursor() {
	s.copiedBefore()
	s.tagged(s.source, 1, "source again")

	s.Require().NoError(s.once("acme", true))

	s.Equal("", s.label(2), "the source's row is written over what was done here")
	s.Equal("source again", s.label(1))
	s.Equal(2, s.exports)
	s.tagged(s.target, 2, "edited here")
	s.Require().NoError(s.once("acme", false), "the run after --full carries on from its cursor")
	s.Equal("edited here", s.label(2))
	s.Equal(2, s.exports)
}

func (s *ReplicateRepeatSuite) TestACursorReadLongerAgoThanTheRetentionIsRefused() {
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	_, err := s.target.GlobalDB().ExecContext(s.ctx, "UPDATE data_move_cursors SET read_at = now() - interval '61 minutes'")
	s.Require().NoError(err)
	s.tagged(s.target, 1, "edited here")

	err = s.once("acme", false)

	s.Require().ErrorContains(err, "ROUTER_DATA_MOVE_RETENTION")
	s.ErrorContains(err, "--full")
	s.Equal("edited here", s.label(1))
	s.Equal(1, s.exports)
}

func (s *ReplicateRepeatSuite) TestACursorTheSourceNoLongerKeepsTheChangesOfNamesFull() {
	// A change before the first copy gives its cursor a number the source can lose.
	s.recorded(1)
	s.Require().NoError(s.source.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	s.tagged(s.source, 1, "before the copy")
	s.Require().NoError(s.once("acme", false))
	s.tagged(s.source, 1, "pruned")
	s.tagged(s.source, 1, "kept")
	// What pruning does to every change but the newest.
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "DELETE FROM data_changes WHERE seq < (SELECT max(seq) FROM data_changes)")
	s.Require().NoError(err)

	s.Require().ErrorContains(s.once("acme", false), "no longer keeps the changes since that cursor: run this again with --full")

	s.Equal("before the copy", s.label(1))
}

// A copy made right after the source's recording started again carries on from that start. A
// change there after it that aged out and was pruned names --full rather than being skipped.
func (s *ReplicateRepeatSuite) TestACursorAtTheSourcesRestartWhoseNextChangeWasPrunedNamesFull() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("acme", false))
	_, err := s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_change_capture SET expires_at = now() - interval '1 minute'")
	s.Require().NoError(err)
	s.Require().NoError(s.once("acme", true))
	s.tagged(s.source, 2, "pruned")
	_, err = s.source.GlobalDB().ExecContext(s.ctx, "UPDATE data_changes SET at = now() - interval '30 days'")
	s.Require().NoError(err)
	s.tagged(s.source, 1, "kept")
	removed, err := s.source.PruneDataChanges(s.ctx, 7*24*time.Hour)
	s.Require().NoError(err)
	s.Require().Positive(removed)

	s.Require().ErrorContains(s.once("acme", false), "no longer keeps the changes since that cursor: run this again with --full")

	s.Equal("", s.label(1), "nothing after the hole is applied")
}

func (s *ReplicateRepeatSuite) TestARunThatBringsNoChangesStillSavesWhenItReadTheSource() {
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	_, err := s.target.GlobalDB().ExecContext(s.ctx, "UPDATE data_move_cursors SET read_at = now() - interval '50 minutes'")
	s.Require().NoError(err)

	s.Require().NoError(s.once("acme", false))

	s.WithinDuration(time.Now(), s.saved().ReadAt, time.Minute, "the read kept the source recording, so the next run is not refused")
}

// The source leaves an organization's policy under the app's id out of the changes, and the
// cursor it answers past it is where the next run starts.
func (s *ReplicateRepeatSuite) TestARunWhosePageCarriesNoChangeStillMovesItsCursor() {
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	_, err := s.source.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, updated_at) VALUES ('organization', 'acme', now())")
	s.Require().NoError(err)
	var last int64
	s.Require().NoError(s.source.GlobalDB().QueryRowContext(s.ctx,
		"SELECT max(seq) FROM data_changes WHERE customer_id = 'acme'").Scan(&last))

	s.Require().NoError(s.once("acme", false))

	s.Require().NotNil(s.saved().Cursor)
	s.Equal(last, *s.saved().Cursor)
}

func (s *ReplicateRepeatSuite) TestAnOrganizationsPolicyUnderTheAppsIDIsNotTheAppsData() {
	// The export carries only app policies, so an organization's under the same id is not a copy.
	_, err := s.target.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO policies (scope, scope_id, updated_at) VALUES ('organization', 'acme', now())")
	s.Require().NoError(err)
	s.recorded(1)

	s.Require().NoError(s.once("acme", false))

	s.Equal("", s.label(1))
}

func (s *ReplicateRepeatSuite) TestTheRetentionOfTheDeploymentIsTheOneACursorIsCheckedAgainst() {
	s.recorded(1)
	s.Require().NoError(s.once("acme", false))
	_, err := s.target.GlobalDB().ExecContext(s.ctx, "UPDATE data_move_cursors SET read_at = now() - interval '5 minutes'")
	s.Require().NoError(err)
	s.tagged(s.source, 1, "source again")

	err = s.onceWithin("acme", false, time.Minute)

	s.Require().ErrorContains(err, "ROUTER_DATA_MOVE_RETENTION (1m0s)")
	s.ErrorContains(err, "takes to be the source's own")
	s.Equal("", s.label(1))
	s.Require().NoError(s.onceWithin("acme", false, time.Hour))
	s.Equal("source again", s.label(1))
}

func (s *ReplicateRepeatSuite) TestAPageThatFailedToApplyIsBroughtByTheNextRun() {
	s.recorded(1)
	s.recorded(2)
	s.Require().NoError(s.once("acme", false))
	// A page of one change, so the second change is a page of its own, which the target refuses.
	s.pageSize = 1
	_, err := s.target.GlobalDB().ExecContext(s.ctx, `
CREATE FUNCTION refuse_poison() RETURNS trigger AS $$
BEGIN
  IF NEW.tags->>'label' = 'poison' THEN RAISE EXCEPTION 'poison'; END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql;
CREATE TRIGGER refuse_poison BEFORE INSERT OR UPDATE ON phone_numbers FOR EACH ROW EXECUTE FUNCTION refuse_poison()`)
	s.Require().NoError(err)
	s.tagged(s.source, 1, "fine")
	s.tagged(s.source, 2, "poison")

	s.Require().Error(s.once("acme", false))

	s.Equal("fine", s.label(1), "the page before it landed")
	_, err = s.target.GlobalDB().ExecContext(s.ctx, "DROP TRIGGER refuse_poison ON phone_numbers")
	s.Require().NoError(err)
	s.Require().NoError(s.once("acme", false))
	s.Equal("poison", s.label(2), "the cursor is saved only after a page is applied, so the page that failed comes again")
}

func (s *ReplicateRepeatSuite) TestACursorNeverMovesBack() {
	five, three := int64(5), int64(3)
	earlier := time.Now().Add(-time.Hour)
	s.Require().NoError(s.target.MoveCursors.Upsert(s.ctx, &store.MoveCursor{CustomerID: "acme", Source: "src", Cursor: &five, ReadAt: time.Now()}))

	s.Require().NoError(s.target.MoveCursors.Upsert(s.ctx, &store.MoveCursor{CustomerID: "acme", Source: "src", Cursor: &three, ReadAt: earlier}))

	saved, err := s.target.MoveCursors.Get(s.ctx, "acme", "src")
	s.Require().NoError(err)
	s.Equal(int64(5), *saved.Cursor, "a run that read less cannot undo one that read more")
	s.WithinDuration(time.Now(), saved.ReadAt, time.Minute)

	s.Require().NoError(s.target.MoveCursors.Upsert(s.ctx, &store.MoveCursor{CustomerID: "acme", Source: "src", ReadAt: earlier}))
	saved, err = s.target.MoveCursors.Get(s.ctx, "acme", "src")
	s.Require().NoError(err)
	s.Nil(saved.Cursor, "a copy that starts again clears it")
}

func (s *ReplicateRepeatSuite) TestOnlyATableInTheSharedDatabaseMakesAnAppHeld() {
	// calls are kept in the shards, which a pod reads only its own of.
	_, err := s.target.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO calls (id, customer_id, call_id, agent_id) VALUES ('c', 'acme', 'c', 'agent')")
	s.Require().NoError(err)
	table, err := s.target.HoldingTable(s.ctx, "acme")
	s.Require().NoError(err)
	s.Equal("", table, "a row in a shard table does not count")

	s.Require().NoError(s.target.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{E164: e164(1), Vendor: "telnyx", Country: "US", CustomerID: "acme"}))
	table, err = s.target.HoldingTable(s.ctx, "acme")
	s.Require().NoError(err)
	s.Equal("phone_numbers", table)
}
