//go:build integration

package ledger_test

import (
	"context"
	"net/url"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// dayIndexes are the indexes the day reads use.
var dayIndexes = []string{"usage_events_occurred_idx", "credit_entries_created_idx"}

// validIndexes are those of names that exist and are valid in the database of opened.
func (s *LedgerSuite) validIndexes(opened *ledger.Ledger, names []string) []string {
	var valid []string
	s.Require().NoError(opened.DB().NewSelect().TableExpr("pg_index").ColumnExpr("indexrelid::regclass::text").
		Where("indexrelid::regclass::text IN (?)", bun.In(names)).Where("indisvalid").OrderExpr("1").Scan(s.ctx, &valid))
	return valid
}

// TestTheDayIndexesStartWithTheTime checks the column of each index: another index on the same table
// starts with the organization, so a day read that could use only that one scans every organization's rows.
func (s *LedgerSuite) TestTheDayIndexesStartWithTheTime() {
	var definitions []string
	s.Require().NoError(s.ledger.DB().NewSelect().TableExpr("pg_indexes").ColumnExpr("indexdef").
		Where("indexname IN (?)", bun.In(dayIndexes)).OrderExpr("indexname").Scan(s.ctx, &definitions))

	s.Equal([]string{
		"CREATE INDEX credit_entries_created_idx ON public.credit_entries USING btree (created_at)",
		"CREATE INDEX usage_events_occurred_idx ON public.usage_events USING btree (occurred_at)",
	}, definitions)
}

// TestTwoReplicasStartingAtOnceBothMigrate checks that a replica waiting for the migrate lock holds no
// snapshot, because CREATE INDEX CONCURRENTLY waits for every older snapshot to end.
func (s *LedgerSuite) TestTwoReplicasStartingAtOnceBothMigrate() {
	fresh := usagetest.EmptyDatabase(s.T(), "usage_ledger_replicas")
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			opened, err := ledger.Open(ledger.Options{DSN: fresh})
			if err != nil {
				done <- err
				return
			}
			defer opened.Close() //nolint:errcheck // a pool the test is done with
			done <- opened.Migrate(ctx)
		}()
	}

	s.NoError(<-done)
	s.NoError(<-done)
	opened, err := ledger.Open(ledger.Options{DSN: fresh})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	s.Equal([]string{"credit_entries_created_idx", "usage_events_occurred_idx"}, s.validIndexes(opened, dayIndexes))
}

// TestAnIndexAFailedBuildLeftIsBuiltAgain: a concurrent build that fails leaves an invalid
// index behind, and the migration runs again on the next start.
func (s *LedgerSuite) TestAnIndexAFailedBuildLeftIsBuiltAgain() {
	fresh := usagetest.Database(s.T(), "usage_ledger_rebuild")
	opened, err := ledger.Open(ledger.Options{DSN: fresh})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	_, err = opened.Ingest(s.ctx, []usage.Event{
		usagetest.Event("o1", func(e *usage.Event) { e.OccurredAt = at }),
		usagetest.Event("o1", func(e *usage.Event) { e.OccurredAt = at }),
	})
	s.Require().NoError(err)
	for _, statement := range []string{
		"DROP INDEX usage_events_occurred_idx",
		"DELETE FROM goose_db_version WHERE version_id >= 8",
	} {
		_, err = opened.DB().ExecContext(s.ctx, statement)
		s.Require().NoError(err)
	}
	// Two events at one instant make a unique build fail, which leaves the index invalid.
	_, err = opened.DB().ExecContext(s.ctx, "CREATE UNIQUE INDEX CONCURRENTLY usage_events_occurred_idx ON usage_events (occurred_at)")
	s.Require().Error(err)
	s.Equal([]string{"credit_entries_created_idx"}, s.validIndexes(opened, dayIndexes))

	s.Require().NoError(opened.Migrate(s.ctx))

	s.Equal([]string{"credit_entries_created_idx", "usage_events_occurred_idx"}, s.validIndexes(opened, dayIndexes))
}

func (s *LedgerSuite) TestAReplicaThatStopsWaitingForTheMigrateLockGivesUp() {
	usagetest.HoldMigrateLock(s.T(), s.ledger.DB())
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()

	err := s.ledger.Migrate(ctx)

	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, "wait for lock")
}

func (s *LedgerSuite) TestAReplicaTakesTheMigrateLockSoonAfterItIsFree() {
	release := usagetest.HoldMigrateLock(s.T(), s.ledger.DB())
	done := make(chan error, 1)
	go func() { done <- s.ledger.Migrate(s.ctx) }()
	time.Sleep(300 * time.Millisecond)
	release()

	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(3 * time.Second):
		s.Fail("the replica did not take the migrate lock within 3 s of its release")
	}
}

// atVersionSeven is a migrated database of its own, with one event and one credit in it and
// migration 8 undone, as the database of a service about to run it.
func (s *LedgerSuite) atVersionSeven(name string) (*ledger.Ledger, string) {
	dsn := usagetest.Database(s.T(), name)
	opened, err := ledger.Open(ledger.Options{DSN: dsn})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })
	_, err = opened.Ingest(s.ctx, []usage.Event{usagetest.Event("o1", func(e *usage.Event) { e.OccurredAt = time.Now().UTC() })})
	s.Require().NoError(err)
	_, _, err = opened.AddCredit(s.ctx, ledger.CreditEntry{OrganizationID: "o1", Kind: usage.CreditGrant, AmountMicros: 5, IdempotencyKey: "k1", Actor: "t"})
	s.Require().NoError(err)
	for _, statement := range []string{
		"DROP INDEX usage_events_occurred_idx",
		"DROP INDEX credit_entries_created_idx",
		"DELETE FROM goose_db_version WHERE version_id >= 8",
	} {
		_, err = opened.DB().ExecContext(s.ctx, statement)
		s.Require().NoError(err)
	}
	return opened, dsn
}

// writesGoOn runs setup on a database with migration 8 undone, holds a transaction that wrote to
// table, starts the migration, waits until the migration waits for that transaction on index, and
// then runs write with a deadline. A rebuilt case needs setup to leave index invalid.
func (s *LedgerSuite) writesGoOn(name, table, index, update string, rebuilt bool, setup func(opened *ledger.Ledger), write func(ctx context.Context, opened *ledger.Ledger) error) {
	opened, dsn := s.atVersionSeven(name)
	setup(opened)
	if rebuilt {
		var valid bool
		s.Require().NoError(opened.DB().QueryRowContext(s.ctx,
			"SELECT indisvalid FROM pg_index WHERE indexrelid = ?::regclass", index).Scan(&valid))
		s.Require().False(valid, "the setup left no invalid index %s", index)
	}
	holder, err := opened.DB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	_, err = holder.ExecContext(s.ctx, update)
	s.Require().NoError(err)
	migrating, err := ledger.Open(ledger.Options{DSN: dsn})
	s.Require().NoError(err)
	defer migrating.Close() //nolint:errcheck // a pool the test is done with
	done := make(chan error, 1)
	go func() { done <- migrating.Migrate(s.ctx) }()
	s.Require().Eventually(func() bool {
		var waiting int
		s.Require().NoError(opened.DB().QueryRowContext(s.ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND query LIKE ? AND wait_event_type = 'Lock'", "%"+index+"%").Scan(&waiting))
		return waiting > 0
	}, 10*time.Second, 50*time.Millisecond, "the migration never waited on "+index)
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()

	writeErr := write(ctx, opened)

	s.Require().NoError(holder.Commit())
	s.Require().NoError(<-done)
	s.NoError(writeErr, "a write while the index of %s is built", table)
}

func (s *LedgerSuite) noSetup(*ledger.Ledger) {}

// invalidIndex is a setup that leaves the index invalid, as a failed build does: two events and two
// credits share one time, so a unique build on that column fails after it made the index.
func (s *LedgerSuite) invalidIndex(table, index, column string) func(*ledger.Ledger) {
	return func(opened *ledger.Ledger) {
		at := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
		_, err := opened.Ingest(s.ctx, []usage.Event{
			usagetest.Event("o1", func(e *usage.Event) { e.OccurredAt = at }),
			usagetest.Event("o1", func(e *usage.Event) { e.OccurredAt = at }),
		})
		s.Require().NoError(err)
		_, _, err = opened.AddCredit(s.ctx, ledger.CreditEntry{OrganizationID: "o1", Kind: usage.CreditGrant, AmountMicros: 5, IdempotencyKey: "k9", Actor: "t"})
		s.Require().NoError(err)
		_, err = opened.DB().ExecContext(s.ctx, "UPDATE credit_entries SET created_at = ?", at)
		s.Require().NoError(err)
		_, err = opened.DB().ExecContext(s.ctx, "CREATE UNIQUE INDEX CONCURRENTLY "+index+" ON "+table+" ("+column+")")
		s.Require().Error(err)
	}
}

func (s *LedgerSuite) ingestWrite(ctx context.Context, opened *ledger.Ledger) error {
	_, err := opened.Ingest(ctx, []usage.Event{usagetest.Event("o2", func(e *usage.Event) { e.OccurredAt = time.Now().UTC() })})
	return err
}

func (s *LedgerSuite) creditWrite(ctx context.Context, opened *ledger.Ledger) error {
	_, _, err := opened.AddCredit(ctx, ledger.CreditEntry{OrganizationID: "o1", Kind: usage.CreditGrant, AmountMicros: 5, IdempotencyKey: "k2", Actor: "t"})
	return err
}

func (s *LedgerSuite) TestEventsAreRecordedWhileTheUsageIndexIsBuilt() {
	s.writesGoOn("usage_ledger_usage_events", "usage_events", "usage_events_occurred_idx", "UPDATE usage_events SET source = source", false, s.noSetup, s.ingestWrite)
}

func (s *LedgerSuite) TestCreditsAreAddedWhileTheCreditIndexIsBuilt() {
	s.writesGoOn("usage_ledger_credit_entries", "credit_entries", "credit_entries_created_idx", "UPDATE credit_entries SET note = note", false, s.noSetup, s.creditWrite)
}

func (s *LedgerSuite) TestEventsAreRecordedWhileTheUsageIndexIsRebuilt() {
	s.writesGoOn("rebuild_usage_events", "usage_events", "usage_events_occurred_idx", "UPDATE usage_events SET source = source", true,
		s.invalidIndex("usage_events", "usage_events_occurred_idx", "occurred_at"), s.ingestWrite)
}

func (s *LedgerSuite) TestCreditsAreAddedWhileTheCreditIndexIsRebuilt() {
	s.writesGoOn("rebuild_credit_entries", "credit_entries", "credit_entries_created_idx", "UPDATE credit_entries SET note = note", true,
		s.invalidIndex("credit_entries", "credit_entries_created_idx", "created_at"), s.creditWrite)
}

// day is midnight UTC of the date in text, such as 2026-11-02.
func day(text string) time.Time {
	parsed, err := time.Parse(time.DateOnly, text)
	if err != nil {
		panic(err)
	}
	return parsed
}

// inZone is a ledger on the suite's database whose sessions run in the time zone, closed when
// the test ends.
func (s *LedgerSuite) inZone(zone string) *ledger.Ledger {
	dsn, err := url.Parse(s.dsn)
	s.Require().NoError(err)
	query := dsn.Query()
	query.Set("timezone", zone)
	dsn.RawQuery = query.Encode()
	opened, err := ledger.Open(ledger.Options{DSN: dsn.String()})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })
	var set string
	s.Require().NoError(opened.DB().QueryRowContext(s.ctx, "SHOW timezone").Scan(&set))
	s.Require().Equal(zone, set)
	return opened
}

// maxPages bounds a read of every page, so a cursor that does not move fails the test.
const maxPages = 50

// usageDays is every usage day the filter picks, read one page of limit at a time.
func (s *LedgerSuite) usageDays(filter ledger.UsageDayFilter, limit int) []ledger.UsageDay {
	var all []ledger.UsageDay
	filter.Limit = limit
	for range maxPages {
		page, more, err := s.ledger.UsageDays(s.ctx, filter)
		s.Require().NoError(err)
		s.Require().LessOrEqual(len(page), limit)
		all = append(all, page...)
		if !more {
			return all
		}
		s.Require().Len(page, limit)
		filter.After = &page[len(page)-1].UsageDayKey
	}
	s.FailNow("the pages did not end")
	return nil
}

// usageEvent is a billable event of o1 on 2026-11-02 at noon UTC, with change applied.
func usageEvent(change func(*usage.Event)) usage.Event {
	return usagetest.Event("o1", func(e *usage.Event) {
		e.OccurredAt = day("2026-11-02").Add(12 * time.Hour)
		e.AppID, e.Meter, e.Provider, e.Model, e.OrganizationTier = "a1", "llm", "openai", "m1", "verified"
		e.Quantities = map[string]int64{
			"input_tokens": 100, "cached_input_tokens": 7, "cache_write_input_tokens": 3, "cache_write_1h_input_tokens": 2,
			"output_tokens": 20, "audio_ms": 500, "characters": 12,
		}
		e.CostMicros, e.BaseCostMicros = 1000, 800
		change(e)
	})
}

// usageDay is the usage day of one usageEvent with change applied, its events counted requests times.
func usageDay(requests int64, change func(*ledger.UsageDay)) ledger.UsageDay {
	row := ledger.UsageDay{
		UsageDayKey: ledger.UsageDayKey{
			Day: day("2026-11-02"), OrganizationID: "o1", AppID: "a1", Meter: "llm", Provider: "openai", Model: "m1", OrganizationTier: "verified",
		},
		ChargedMicros: 1000 * requests, VendorCostMicros: 800 * requests,
		InputTokens: 100 * requests, CachedInputTokens: 7 * requests, CacheWriteInputTokens: 5 * requests,
		OutputTokens: 20 * requests, AudioMs: 500 * requests, Characters: 12 * requests, Requests: requests,
	}
	change(&row)
	return row
}

func keep[T any](*T) {}

// ingestKeyed records one event for each key a usage day splits by, and two for the first key.
// Each key differs from the one before it in one column, starting with the last column of the key.
func (s *LedgerSuite) ingestKeyed() []ledger.UsageDay {
	s.ingest(
		usageEvent(keep),
		usageEvent(func(e *usage.Event) { e.OccurredAt = e.OccurredAt.Add(time.Hour) }),
		usageEvent(func(e *usage.Event) { e.OrganizationTier = "verified-x" }),
		usageEvent(func(e *usage.Event) { e.BYOK = true }),
		usageEvent(func(e *usage.Event) { e.Model = "m2" }),
		usageEvent(func(e *usage.Event) { e.Provider = "xai" }),
		usageEvent(func(e *usage.Event) { e.Meter = "stt" }),
		usageEvent(func(e *usage.Event) { e.AppID = "a2" }),
		usageEvent(func(e *usage.Event) { e.OrganizationID = "o2" }),
		usageEvent(func(e *usage.Event) { e.OccurredAt = day("2026-11-03") }),
	)
	return []ledger.UsageDay{
		usageDay(2, keep),
		usageDay(1, func(r *ledger.UsageDay) { r.OrganizationTier = "verified-x" }),
		usageDay(1, func(r *ledger.UsageDay) { r.BYOK = true }),
		usageDay(1, func(r *ledger.UsageDay) { r.Model = "m2" }),
		usageDay(1, func(r *ledger.UsageDay) { r.Provider = "xai" }),
		usageDay(1, func(r *ledger.UsageDay) { r.Meter = "stt" }),
		usageDay(1, func(r *ledger.UsageDay) { r.AppID = "a2" }),
		usageDay(1, func(r *ledger.UsageDay) { r.OrganizationID = "o2" }),
		usageDay(1, func(r *ledger.UsageDay) { r.Day = day("2026-11-03") }),
	}
}

func (s *LedgerSuite) TestUsageDaysSumTheEventsOfEachKey() {
	want := s.ingestKeyed()

	s.Equal(want, s.usageDays(ledger.UsageDayFilter{From: day("2026-11-01"), To: day("2026-11-04")}, 100))
}

func (s *LedgerSuite) TestUsageDaysPageInKeyOrder() {
	want := s.ingestKeyed()

	page, more, err := s.ledger.UsageDays(s.ctx, ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-03"), Limit: 3})
	s.Require().NoError(err)
	s.True(more)
	s.Equal(want[:3], page)
	for _, limit := range []int{1, 3, len(want)} {
		s.Equal(want, s.usageDays(ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-03")}, limit), "limit %d", limit)
	}
}

func (s *LedgerSuite) TestUsageDaysReadBothEndsOfTheRangeAndNothingOutside() {
	for _, date := range []string{"2026-11-01", "2026-11-02", "2026-11-03", "2026-11-04"} {
		s.ingest(usageEvent(func(e *usage.Event) { e.OccurredAt = day(date) }))
	}

	read := s.usageDays(ledger.UsageDayFilter{From: day("2026-11-02").Add(20 * time.Hour), To: day("2026-11-03")}, 10)

	s.Equal([]ledger.UsageDay{
		usageDay(1, keep),
		usageDay(1, func(r *ledger.UsageDay) { r.Day = day("2026-11-03") }),
	}, read)
}

func (s *LedgerSuite) TestADayWithNoUsageHasNoRows() {
	s.ingest(usageEvent(keep), usageEvent(func(e *usage.Event) { e.OccurredAt = day("2026-11-04") }))

	page, more, err := s.ledger.UsageDays(s.ctx, ledger.UsageDayFilter{From: day("2026-11-03"), To: day("2026-11-03"), Limit: 10})

	s.Require().NoError(err)
	s.Empty(page)
	s.False(more)
}

func (s *LedgerSuite) TestAnEventCountsForItsUTCDayWhateverTheSessionsTimeZone() {
	s.ingest(
		usageEvent(func(e *usage.Event) { e.OccurredAt = day("2026-11-03").Add(-time.Microsecond) }),
		usageEvent(func(e *usage.Event) { e.OccurredAt = day("2026-11-03") }),
	)
	// Pacific/Kiritimati is UTC+14, so both events fall on 2026-11-03 in its local time.
	kiritimati := s.inZone("Pacific/Kiritimati")

	first, _, err := kiritimati.UsageDays(s.ctx, ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-03"), Limit: 1})
	s.Require().NoError(err)
	rest, more, err := kiritimati.UsageDays(s.ctx, ledger.UsageDayFilter{
		From: day("2026-11-02"), To: day("2026-11-03"), Limit: 1, After: &first[0].UsageDayKey,
	})

	s.Require().NoError(err)
	s.False(more)
	s.Equal([]ledger.UsageDay{
		usageDay(1, keep),
		usageDay(1, func(r *ledger.UsageDay) { r.Day = day("2026-11-03") }),
	}, append(first, rest...))
}

func (s *LedgerSuite) TestANonBillableEventIsARequestThatChargesNothing() {
	s.ingest(
		usageEvent(keep),
		usageEvent(func(e *usage.Event) { e.Billable, e.CostMicros, e.BaseCostMicros = false, 500, 300 }),
		usageEvent(func(e *usage.Event) { e.Model, e.Billable, e.CostMicros, e.BaseCostMicros = "m2", false, 500, 300 }),
	)

	s.Equal([]ledger.UsageDay{
		usageDay(2, func(r *ledger.UsageDay) { r.ChargedMicros, r.VendorCostMicros = 1000, 1100 }),
		usageDay(1, func(r *ledger.UsageDay) { r.Model, r.ChargedMicros, r.VendorCostMicros = "m2", 0, 300 }),
	}, s.usageDays(ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-02")}, 10))
}

func (s *LedgerSuite) TestTokensAnEventDoesNotNameCountAsZero() {
	s.ingest(
		usageEvent(func(e *usage.Event) {
			e.Quantities = map[string]int64{"input_tokens": 5, "cached_input_tokens": 4, "cache_write_input_tokens": 2}
		}),
		usageEvent(func(e *usage.Event) {
			e.Quantities = map[string]int64{"output_tokens": 3, "cache_write_1h_input_tokens": 6}
		}),
		usageEvent(func(e *usage.Event) {
			e.Meter, e.Model, e.Quantities = "tts", "tts-1", map[string]int64{"audio_ms": 1500, "characters": 40}
		}),
		usageEvent(func(e *usage.Event) { e.Model, e.Quantities = "m2", nil }),
	)

	s.Equal([]ledger.UsageDay{
		usageDay(2, func(r *ledger.UsageDay) {
			r.InputTokens, r.CachedInputTokens, r.CacheWriteInputTokens, r.OutputTokens = 5, 4, 8, 3
			r.AudioMs, r.Characters = 0, 0
		}),
		usageDay(1, func(r *ledger.UsageDay) {
			r.Model = "m2"
			r.InputTokens, r.CachedInputTokens, r.CacheWriteInputTokens, r.OutputTokens, r.AudioMs, r.Characters = 0, 0, 0, 0, 0, 0
		}),
		usageDay(1, func(r *ledger.UsageDay) {
			r.Meter, r.Model = "tts", "tts-1"
			r.InputTokens, r.CachedInputTokens, r.CacheWriteInputTokens, r.OutputTokens = 0, 0, 0, 0
			r.AudioMs, r.Characters = 1500, 40
		}),
	}, s.usageDays(ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-02")}, 10))
}

func (s *LedgerSuite) TestTheTierFilterKeepsOneTiersUsage() {
	s.ingest(usageEvent(keep), usageEvent(func(e *usage.Event) { e.OrganizationTier = "not-verified" }))
	verified := usageDay(1, keep)
	unverified := usageDay(1, func(r *ledger.UsageDay) { r.OrganizationTier = "not-verified" })
	every := ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-02")}
	one := every
	one.OrganizationTier = "not-verified"

	s.Equal([]ledger.UsageDay{unverified, verified}, s.usageDays(every, 10))
	s.Equal([]ledger.UsageDay{unverified}, s.usageDays(one, 10))
}

// addCredit adds a credit entry of organization, made at the instant.
func (s *LedgerSuite) addCredit(organization string, kind usage.CreditKind, amount int64, at time.Time) {
	entry, _, err := s.credit(organization, kind, amount, newKey())
	s.Require().NoError(err)
	_, err = s.ledger.DB().NewUpdate().Model((*ledger.CreditEntry)(nil)).Set("created_at = ?", at).Where("id = ?", entry.ID).Exec(s.ctx)
	s.Require().NoError(err)
}

// creditDays is every credit day the filter picks, read one page of limit at a time.
func (s *LedgerSuite) creditDays(reader *ledger.Ledger, filter ledger.CreditDayFilter, limit int) []ledger.CreditDay {
	var all []ledger.CreditDay
	filter.Limit = limit
	for range maxPages {
		page, more, err := reader.CreditDays(s.ctx, filter)
		s.Require().NoError(err)
		s.Require().LessOrEqual(len(page), limit)
		all = append(all, page...)
		if !more {
			return all
		}
		s.Require().Len(page, limit)
		filter.After = &page[len(page)-1].CreditDayKey
	}
	s.FailNow("the pages did not end")
	return nil
}

func creditDay(date, organization string, kind usage.CreditKind, amount, entries int64) ledger.CreditDay {
	return ledger.CreditDay{
		CreditDayKey: ledger.CreditDayKey{Day: day(date), OrganizationID: organization, Kind: kind},
		AmountMicros: amount, Entries: entries,
	}
}

func (s *LedgerSuite) TestCreditDaysSumEveryKindOfEachOrganizationAndDay() {
	noon := day("2026-11-02").Add(12 * time.Hour)
	s.addCredit("o1", usage.CreditTopUp, 5000, noon)
	s.addCredit("o1", usage.CreditTopUp, 2000, noon.Add(time.Hour))
	s.addCredit("o1", usage.CreditGrant, 300, noon)
	s.addCredit("o1", usage.CreditTrial, 100, noon)
	s.addCredit("o1", usage.CreditRefund, -2000, noon)
	s.addCredit("o1", usage.CreditDispute, -500, noon)
	s.addCredit("o1", usage.CreditDisputeReversal, 500, noon)
	s.addCredit("o1", usage.CreditAdjustment, -40, noon)
	s.addCredit("o2", usage.CreditGrant, 700, noon)
	s.addCredit("o1", usage.CreditGrant, 900, day("2026-11-03"))
	s.addCredit("o1", usage.CreditGrant, 1, day("2026-11-01"))
	s.addCredit("o1", usage.CreditGrant, 1, day("2026-11-04"))
	want := []ledger.CreditDay{
		creditDay("2026-11-02", "o1", usage.CreditAdjustment, -40, 1),
		creditDay("2026-11-02", "o1", usage.CreditDispute, -500, 1),
		creditDay("2026-11-02", "o1", usage.CreditDisputeReversal, 500, 1),
		creditDay("2026-11-02", "o1", usage.CreditGrant, 300, 1),
		creditDay("2026-11-02", "o1", usage.CreditRefund, -2000, 1),
		creditDay("2026-11-02", "o1", usage.CreditTopUp, 7000, 2),
		creditDay("2026-11-02", "o1", usage.CreditTrial, 100, 1),
		creditDay("2026-11-02", "o2", usage.CreditGrant, 700, 1),
		creditDay("2026-11-03", "o1", usage.CreditGrant, 900, 1),
	}

	for _, limit := range []int{1, 4, 100} {
		s.Equal(want, s.creditDays(s.ledger, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-03").Add(23 * time.Hour)}, limit), "limit %d", limit)
	}
	page, more, err := s.ledger.CreditDays(s.ctx, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-03"), Limit: 4})
	s.Require().NoError(err)
	s.True(more)
	s.Equal(want[:4], page)
	all, more, err := s.ledger.CreditDays(s.ctx, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-03"), Limit: len(want)})
	s.Require().NoError(err)
	s.False(more)
	s.Equal(want, all)
	empty, more, err := s.ledger.CreditDays(s.ctx, ledger.CreditDayFilter{From: day("2026-11-05"), To: day("2026-11-05"), Limit: 4})
	s.Require().NoError(err)
	s.False(more)
	s.Empty(empty)
}

func (s *LedgerSuite) TestACreditCountsForItsUTCDayWhateverTheSessionsTimeZone() {
	s.addCredit("o1", usage.CreditGrant, 10, day("2026-11-03").Add(-time.Microsecond))
	s.addCredit("o1", usage.CreditGrant, 20, day("2026-11-03"))
	kiritimati := s.inZone("Pacific/Kiritimati")

	s.Equal([]ledger.CreditDay{
		creditDay("2026-11-02", "o1", usage.CreditGrant, 10, 1),
		creditDay("2026-11-03", "o1", usage.CreditGrant, 20, 1),
	}, s.creditDays(kiritimati, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-03")}, 1))
	s.Equal([]ledger.CreditDay{creditDay("2026-11-03", "o1", usage.CreditGrant, 20, 1)},
		s.creditDays(kiritimati, ledger.CreditDayFilter{From: day("2026-11-03"), To: day("2026-11-03")}, 1))
}

func (s *LedgerSuite) TestUsageDaysAfterACursorLookAtNoEventBeforeItsDay() {
	for _, date := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		s.ingest(usageEvent(func(e *usage.Event) { e.OccurredAt = day(date) }), usageEvent(func(e *usage.Event) { e.OccurredAt, e.Model = day(date), "m2" }))
	}
	filter := ledger.UsageDayFilter{From: day("2026-11-01"), To: day("2026-11-03"), Limit: 10}
	first, err := s.ledger.UsageDaysRowsRead(s.ctx, filter)
	s.Require().NoError(err)
	s.Equal(int64(6), first, "a read from the start looks at the whole range")
	filter.After = &ledger.UsageDayKey{Day: day("2026-11-02"), OrganizationID: "o1", AppID: "a1", Meter: "llm", Provider: "openai", Model: "m2", OrganizationTier: "verified"}

	read, err := s.ledger.UsageDaysRowsRead(s.ctx, filter)

	s.Require().NoError(err)
	s.Equal(int64(4), read, "a page after a day-two cursor looks at days two and three only")
}

func (s *LedgerSuite) TestCreditDaysAfterACursorLookAtNoEntryBeforeItsDay() {
	for _, date := range []string{"2026-11-01", "2026-11-02", "2026-11-03"} {
		s.addCredit("o1", usage.CreditTopUp, 5, day(date))
		s.addCredit("o1", usage.CreditGrant, 5, day(date))
	}
	filter := ledger.CreditDayFilter{From: day("2026-11-01"), To: day("2026-11-03"), Limit: 10}
	first, err := s.ledger.CreditDaysRowsRead(s.ctx, filter)
	s.Require().NoError(err)
	s.Equal(int64(6), first, "a read from the start looks at the whole range")
	filter.After = &ledger.CreditDayKey{Day: day("2026-11-02"), OrganizationID: "o1", Kind: usage.CreditTopUp}

	read, err := s.ledger.CreditDaysRowsRead(s.ctx, filter)

	s.Require().NoError(err)
	s.Equal(int64(4), read, "a page after a day-two cursor looks at days two and three only")
}

func (s *LedgerSuite) TestAFailedEventIsARequestToo() {
	s.ingest(usageEvent(keep), usageEvent(func(e *usage.Event) { e.Success = false }))

	s.Equal([]ledger.UsageDay{usageDay(2, keep)}, s.usageDays(ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-02")}, 10))
}

func (s *LedgerSuite) TestACursorDayInAnotherZoneIsTheSameDay() {
	want := s.ingestKeyed()
	east := time.FixedZone("UTC-5", -5*3600)
	after := want[0].UsageDayKey
	after.Day = after.Day.In(east)

	page, _, err := s.ledger.UsageDays(s.ctx, ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-03"), Limit: 100, After: &after})

	s.Require().NoError(err)
	s.Equal(want[1:], page)
	s.addCredit("o1", usage.CreditGrant, 5, day("2026-11-02"))
	s.addCredit("o1", usage.CreditTopUp, 5, day("2026-11-02"))
	credits, _, err := s.ledger.CreditDays(s.ctx, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-02"), Limit: 100,
		After: &ledger.CreditDayKey{Day: day("2026-11-02").In(east), OrganizationID: "o1", Kind: usage.CreditGrant}})
	s.Require().NoError(err)
	s.Equal([]ledger.CreditDay{creditDay("2026-11-02", "o1", usage.CreditTopUp, 5, 1)}, credits)
}

func (s *LedgerSuite) TestFilterAndCursorValuesAreBoundNeverPartOfTheSQL() {
	s.ingest(usageEvent(keep), usageEvent(func(e *usage.Event) { e.OrganizationID = "o2" }))
	filter := ledger.UsageDayFilter{From: day("2026-11-02"), To: day("2026-11-02"), Limit: 10}
	for _, tier := range []string{"verified' OR '1'='1", "?", "x') OR true --", `\`, "$1"} {
		filter.OrganizationTier = tier
		rows, more, err := s.ledger.UsageDays(s.ctx, filter)
		s.NoError(err, tier)
		s.Empty(rows, tier)
		s.False(more, tier)
	}
	filter.OrganizationTier = ""
	for _, org := range []string{"o1') OR (true", "o1' OR '1'='1", "o1?", `o1\`, "o1$1"} {
		filter.After = &ledger.UsageDayKey{Day: day("2026-11-02"), OrganizationID: org, AppID: "?", Meter: "?", Provider: "'", Model: "?", OrganizationTier: "?"}
		rows, _, err := s.ledger.UsageDays(s.ctx, filter)
		s.NoError(err, org)
		s.Equal([]ledger.UsageDay{usageDay(1, func(r *ledger.UsageDay) { r.OrganizationID = "o2" })}, rows, org)
	}
	s.addCredit("o1", usage.CreditGrant, 5, day("2026-11-02"))
	credits, _, err := s.ledger.CreditDays(s.ctx, ledger.CreditDayFilter{From: day("2026-11-02"), To: day("2026-11-02"), Limit: 10,
		After: &ledger.CreditDayKey{Day: day("2026-11-01"), OrganizationID: "o1", Kind: "x'); DROP TABLE credit_entries; --"}})
	s.NoError(err)
	s.Equal([]ledger.CreditDay{creditDay("2026-11-02", "o1", usage.CreditGrant, 5, 1)}, credits)
}
