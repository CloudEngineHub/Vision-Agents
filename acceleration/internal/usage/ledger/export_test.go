//go:build integration

package ledger

import (
	"context"
	"encoding/json"
	"math"

	"github.com/uptrace/bun"
)

// UsageDaysRowsRead is how many rows of usage_events a read of the usage days looks at, by the
// plan Postgres runs when it may not scan the whole table.
func (l *Ledger) UsageDaysRowsRead(ctx context.Context, filter UsageDayFilter) (int64, error) {
	return l.rowsRead(ctx, l.usageDaysQuery(filter), "usage_events")
}

// CreditDaysRowsRead is the same for the credit days and credit_entries.
func (l *Ledger) CreditDaysRowsRead(ctx context.Context, filter CreditDayFilter) (int64, error) {
	return l.rowsRead(ctx, l.creditDaysQuery(filter), "credit_entries")
}

type planNode struct {
	Relation string     `json:"Relation Name"`
	Rows     float64    `json:"Actual Rows"`
	Removed  float64    `json:"Rows Removed by Filter"`
	Loops    float64    `json:"Actual Loops"`
	Plans    []planNode `json:"Plans"`
}

// Postgres 19 writes the row counts as fractions such as 6.00; Postgres 16 writes whole numbers.
func (n planNode) read(table string) int64 {
	var total int64
	if n.Relation == table {
		total = int64(math.Round((n.Rows + n.Removed) * n.Loops))
	}
	for _, child := range n.Plans {
		total += child.read(table)
	}
	return total
}

func (l *Ledger) rowsRead(ctx context.Context, query *bun.SelectQuery, table string) (int64, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // a read-only transaction
	if _, err := tx.ExecContext(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		return 0, err
	}
	var plan []byte
	if err := tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+query.String()).Scan(&plan); err != nil {
		return 0, err
	}
	var explained []struct{ Plan planNode }
	if err := json.Unmarshal(plan, &explained); err != nil {
		return 0, err
	}
	return explained[0].Plan.read(table), nil
}

var (
	LockTiersKey      = lockTiersKey
	TryLockMigrations = tryLockMigrations
	UnlockMigrations  = unlockMigrations
)
