//go:build integration

package store

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
)

// claimQueries keeps the claim statements of scheduled tasks and campaigns that run.
type claimQueries struct{ sql []string }

func (*claimQueries) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (c *claimQueries) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.Contains(event.Query, "SKIP LOCKED") &&
		(strings.Contains(event.Query, `FROM "scheduled_tasks"`) || strings.Contains(event.Query, `FROM "campaigns"`)) {
		c.sql = append(c.sql, event.Query)
	}
}

var appReads = regexp.MustCompile(`(?:Scan|Scan using \w+) on apps\b`)

// Catches the planner pulling the app's policy lookup up into each place the claim reads the
// policy, which reads the app once per use instead of once per row.
func (s *StoreSuite) TestAClaimReadsTheAppOfEachRowOnce() {
	s.appUnder("acme", shardmap.PolicyEUOnly)
	s.dueTask("one", s.servedIn("us-east4"), time.Now().Add(-time.Minute))
	s.campaignFrom("+4930123456", "DE")
	queries := &claimQueries{}
	s.store.global.AddQueryHook(queries)

	s.claimedIn(placedIn("europe-west4"), 16)
	s.campaignsClaimed(placedIn("europe-west4"), s.base)

	s.Require().Len(queries.sql, 2, "a claim of tasks and one of campaigns")
	for _, query := range queries.sql {
		tx, err := s.store.global.BeginTx(s.ctx, nil)
		s.Require().NoError(err)
		// Rolled back: the plan is read from a statement that ran with the row locks.
		defer tx.Rollback()
		// Off, so the plan reads the app by its key as it does with many apps.
		_, err = tx.ExecContext(s.ctx, "SET LOCAL enable_seqscan = off")
		s.Require().NoError(err)
		var plan []string
		s.Require().NoError(tx.NewRaw("EXPLAIN (COSTS OFF) "+query).Scan(s.ctx, &plan))

		s.Len(appReads.FindAllString(strings.Join(plan, "\n"), -1), 1, strings.Join(plan, "\n"))
	}
}
