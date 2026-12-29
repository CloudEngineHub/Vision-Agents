package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// Conversation retention defaults and bounds.
const (
	// DefaultConversationRetention is the uniform inactivity window (90 days / 2160h) applied
	// when neither the organization nor the app policy sets conversation_retention.
	DefaultConversationRetention = 90 * 24 * time.Hour
	// MinConversationRetention is the shortest duration a policy may set for conversation_retention.
	MinConversationRetention = 24 * time.Hour
	// MaxConversationRetention is the longest duration a standard organization or app policy may set (5 years).
	MaxConversationRetention = 1825 * 24 * time.Hour
	// MaxEnterpriseConversationRetention is the longest duration an enterprise organization policy may set (10 years).
	MaxEnterpriseConversationRetention = 3650 * 24 * time.Hour

	defaultConversationSessionBatch = 200
	defaultConversationBatch        = 1000
	defaultConversationMaxBatches   = 50

	// unhomedStatsHistoryWindow matches api.maxDailyStatsDays (400 days): when StatsShipped() is
	// false, stats endpoints query requests directly up to 400 days back, so requests inside this
	// window are preserved on unhomed deployments.
	unhomedStatsHistoryWindow = 400 * 24 * time.Hour

	// Cascading session and thread deletes touch several child tables in one transaction and
	// legitimately outlast the 8s serving statement limit.
	sessionPruneStatementTimeout = 30 * time.Second
	sessionPruneIdleTimeout      = 60 * time.Second

	// Bounded timeout for post-commit global index cleanup (session_index, session_homes,
	// call_index) after a shard batch delete commits, decoupled from the step deadline.
	postCommitCleanupTimeout = 10 * time.Second
)

// ResolveConversationRetention returns the effective inactivity window and whether pruning is
// enabled for an app given its organization and app conversation_retention settings.
//
// Empty means unset (no opinion) and "none" disables pruning. Between organization and app, the
// shorter window wins, with any finite duration beating "none" so an app cannot disable its
// organization's ceiling. When neither scope sets a value, the 90-day default applies.
func ResolveConversationRetention(org, app options.Retention) (window time.Duration, enabled bool) {
	orgWindow, orgNone, orgSet := parseConversationRetention(org)
	appWindow, appNone, appSet := parseConversationRetention(app)

	switch {
	case !orgSet && !appSet:
		return DefaultConversationRetention, true
	case orgSet && !orgNone && appSet && !appNone:
		return min(orgWindow, appWindow), true
	case orgSet && !orgNone:
		return orgWindow, true
	case appSet && !appNone:
		return appWindow, true
	default:
		return 0, false
	}
}

func parseConversationRetention(r options.Retention) (window time.Duration, isNone, isSet bool) {
	switch r {
	case "":
		return 0, false, false
	case options.RetentionNone:
		return 0, true, true
	}
	w, ok := r.Window()
	if !ok || w <= 0 {
		return 0, false, false
	}
	return w, false, true
}

// ConversationPruneOptions bounds the per-tick work of a conversation retention sweep.
// Zero fields use safe defaults designed to stay well inside Postgres statement timeouts.
type ConversationPruneOptions struct {
	// SessionBatchSize caps how many agent_sessions (and their cascading child rows) are
	// deleted in a single transaction. Defaults to 200.
	SessionBatchSize int
	// BatchSize caps how many rows of each non-cascading table are deleted per transaction.
	// Defaults to 1000.
	BatchSize int
	// MaxBatches caps how many non-empty delete batches each table may execute in one tick.
	// Defaults to 50.
	MaxBatches int
}

func (o ConversationPruneOptions) withDefaults() ConversationPruneOptions {
	if o.SessionBatchSize <= 0 {
		o.SessionBatchSize = defaultConversationSessionBatch
	}
	if o.BatchSize <= 0 {
		o.BatchSize = defaultConversationBatch
	}
	if o.MaxBatches <= 0 {
		o.MaxBatches = defaultConversationMaxBatches
	}
	return o
}

// ShardConversationPruneCounts reports how many rows a shard retention sweep deleted per table.
// Cascaded rows in agent_responses, agent_response_items, agent_branch_messages,
// agent_branch_switches, and agent_session_tools are removed with their parent agent_sessions.
type ShardConversationPruneCounts struct {
	Sessions              int64
	ConversationDocuments int64
	Calls                 int64
	CallBridges           int64
	CallLegs              int64
	CallParticipants      int64
	Recordings            int64
	Requests              int64
}

// Total returns the total number of top-level shard rows deleted.
func (c ShardConversationPruneCounts) Total() int64 {
	return c.Sessions + c.ConversationDocuments + c.Calls + c.CallBridges +
		c.CallLegs + c.CallParticipants + c.Recordings + c.Requests
}

// GlobalConversationPruneCounts reports how many rows a global retention sweep deleted per table.
type GlobalConversationPruneCounts struct {
	Episodes              int64
	ChannelThreads        int64
	ChannelThreadMessages int64
	ChannelTurns          int64
}

// Total returns the total number of global rows deleted.
func (c GlobalConversationPruneCounts) Total() int64 {
	return c.Episodes + c.ChannelThreads + c.ChannelThreadMessages + c.ChannelTurns
}

type retentionPlan struct {
	disabled map[string]bool
	custom   map[string]time.Duration
}

func (p retentionPlan) forCustomer(customerID string) (time.Duration, bool) {
	if p.disabled[customerID] {
		return 0, false
	}
	if d, ok := p.custom[customerID]; ok {
		return d, true
	}
	return DefaultConversationRetention, true
}

// loadConversationRetentionPlan reads every organization and app policy that explicitly sets
// conversation_retention and resolves each affected app's effective setting. Apps absent from
// the returned plan use DefaultConversationRetention.
func (s *Store) loadConversationRetentionPlan(ctx context.Context) (retentionPlan, error) {
	var rows []Policy
	err := s.global.NewSelect().Model(&rows).
		Where("scope IN (?)", bun.In([]PolicyScope{ScopeOrganization, ScopeApp})).
		Where("document ? 'conversation_retention'").
		Scan(ctx)
	if err != nil {
		return retentionPlan{}, stack.Wrap(fmt.Errorf("store: load conversation retention policies: %w", err))
	}

	orgRet := make(map[string]options.Retention)
	appRet := make(map[string]options.Retention)
	for _, row := range rows {
		if row.Document.ConversationRetention == "" {
			continue
		}
		switch row.Scope {
		case ScopeOrganization:
			orgRet[row.ScopeID] = row.Document.ConversationRetention
		case ScopeApp:
			appRet[row.ScopeID] = row.Document.ConversationRetention
		}
	}

	appOrg := make(map[string]string)
	if len(orgRet) > 0 {
		var apps []App
		err := s.global.NewSelect().Model(&apps).Column("id", "organization_id").
			Where("organization_id IN (?)", bun.In(slices.Collect(maps.Keys(orgRet)))).
			Scan(ctx)
		if err != nil {
			return retentionPlan{}, stack.Wrap(fmt.Errorf("store: load apps for conversation retention: %w", err))
		}
		for _, app := range apps {
			appOrg[app.ID] = app.OrganizationID
		}
	}

	affected := make(map[string]struct{}, len(appOrg)+len(appRet))
	for appID := range appOrg {
		affected[appID] = struct{}{}
	}
	for appID := range appRet {
		affected[appID] = struct{}{}
	}

	plan := retentionPlan{
		disabled: make(map[string]bool),
		custom:   make(map[string]time.Duration),
	}
	for appID := range affected {
		window, enabled := ResolveConversationRetention(orgRet[appOrg[appID]], appRet[appID])
		if !enabled {
			plan.disabled[appID] = true
			continue
		}
		if window != DefaultConversationRetention {
			plan.custom[appID] = window
		}
	}
	return plan, nil
}

func (s *Store) getPruneCursor(table string) string {
	s.pruneCursorMu.Lock()
	defer s.pruneCursorMu.Unlock()
	return s.pruneCursor[table]
}

func (s *Store) setPruneCursor(table, customerID string) {
	s.pruneCursorMu.Lock()
	defer s.pruneCursorMu.Unlock()
	if s.pruneCursor == nil {
		s.pruneCursor = make(map[string]string)
	}
	if customerID == "" {
		delete(s.pruneCursor, table)
		return
	}
	s.pruneCursor[table] = customerID
}

type pruneStep struct {
	run func(ctx context.Context) error
}

// stepDeadline gives a single table step an even share of the remaining parent context
// deadline so one large backlog cannot exhaust the whole sweep timeout and starve later tables.
func stepDeadline(ctx context.Context, remainingSteps int) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || remainingSteps <= 1 {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return ctx, func() {}
	}
	share := remaining / time.Duration(remainingSteps)
	if share <= 0 {
		share = remaining
	}
	return context.WithTimeout(ctx, share)
}

// postCommitCleanupError marks failures from post-commit global index cleanup so
// stripDeadlineExceeded never mistakes a cleanup timeout for a clean step-share handoff.
type postCommitCleanupError struct {
	err error
}

func (e *postCommitCleanupError) Error() string { return e.err.Error() }
func (e *postCommitCleanupError) Unwrap() error { return e.err }

// isDeadlineTimeout reports whether err is a context or socket deadline timeout. pgdriver sets
// socket deadlines from ctx, so a query cut by a step's deadline can surface os.ErrDeadlineExceeded
// or a net.Error timeout rather than context.DeadlineExceeded.
func isDeadlineTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// stripDeadlineExceeded removes context and socket deadline timeout leaves from an error tree
// (such as errors.Join or a wrapped join) while preserving post-commit cleanup failures and
// every other error alongside them.
func stripDeadlineExceeded(err error) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var kept []error
		for _, sub := range joined.Unwrap() {
			if rem := stripDeadlineExceeded(sub); rem != nil {
				kept = append(kept, rem)
			}
		}
		return errors.Join(kept...)
	}
	var cleanupErr *postCommitCleanupError
	if errors.As(err, &cleanupErr) {
		return err
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		inner := wrapped.Unwrap()
		if inner != nil {
			rem := stripDeadlineExceeded(inner)
			if rem == nil {
				return nil
			}
			if rem != inner {
				return rem
			}
			return err
		}
	}
	if isDeadlineTimeout(err) {
		return nil
	}
	return err
}

// runPruneSteps executes every table step independently, dividing remaining context time
// across steps and collecting errors via errors.Join so one failing or slow table never
// blocks later tables.
func runPruneSteps(ctx context.Context, steps []pruneStep) error {
	var errs []error
	for i, step := range steps {
		if err := ended(ctx); err != nil {
			errs = append(errs, stack.Wrap(err))
			break
		}
		stepCtx, cancel := stepDeadline(ctx, len(steps)-i)
		err := step.run(stepCtx)
		stepTimedOut := errors.Is(ended(stepCtx), context.DeadlineExceeded) && ended(ctx) == nil
		cancel()
		if err != nil {
			if ended(ctx) != nil {
				errs = append(errs, err)
				break
			}
			// Reaching this table's share of the sweep budget is a clean handoff to later
			// tables, not a fatal error; preserve any real errors joined alongside the timeout.
			if stepTimedOut {
				if rem := stripDeadlineExceeded(err); rem != nil {
					errs = append(errs, rem)
				}
				continue
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Store) pruneTableCustomers(
	ctx context.Context,
	table string,
	customers []string,
	plan retentionPlan,
	now time.Time,
	batchSize, maxBatches int,
	pruneOne func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error),
) (int64, error) {
	total, nextCursor, err := pruneCustomersInBatches(ctx, customers, s.getPruneCursor(table), plan, now, batchSize, maxBatches, pruneOne)
	s.setPruneCursor(table, nextCursor)
	return total, err
}

// PruneShardConversations deletes inactive conversation data past each app's effective
// conversation_retention from this shard's Postgres tables in bounded batches, leaving
// aggregated stats_* and turn_*_hourly tables untouched.
//
// call_resources is intentionally left to phone.Service.SweepCallResources so per-call Stream
// trunks are unwired before their tracking rows are forgotten.
func (s *Store) PruneShardConversations(ctx context.Context, now time.Time, opts ConversationPruneOptions) (ShardConversationPruneCounts, error) {
	opts = opts.withDefaults()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	plan, err := s.loadConversationRetentionPlan(ctx)
	if err != nil {
		return ShardConversationPruneCounts{}, err
	}

	var counts ShardConversationPruneCounts
	steps := []pruneStep{
		// 1. Sessions (cascades to agent_responses, agent_response_items, agent_branch_messages,
		// agent_branch_switches, agent_session_tools; sets calls.session_id = NULL; deletes
		// conversation_documents and session_heartbeats explicitly).
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "agent_sessions", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "agent_sessions", customers, plan, now, opts.SessionBatchSize, opts.MaxBatches,
				func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
					deleted, docs, err := s.pruneSessionBatch(ctx, customerID, cutoff, limit)
					counts.ConversationDocuments += docs
					return deleted, err
				})
			counts.Sessions += n
			return err
		}},
		// 2. Orphaned conversation_documents whose session is already gone.
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "conversation_documents", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "conversation_documents", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneOrphanDocumentBatch)
			counts.ConversationDocuments += n
			return err
		}},
		// 3. Calls whose session is gone (or was never kept) and whose activity is past retention.
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "calls", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "calls", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneCallBatch)
			counts.Calls += n
			return err
		}},
		// 4. Call bridges (DB-only parked tokens; no external Stream resources).
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "call_bridges", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "call_bridges", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneCallBridgeBatch)
			counts.CallBridges += n
			return err
		}},
		// 5. Call legs.
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "call_legs", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "call_legs", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneCallLegBatch)
			counts.CallLegs += n
			return err
		}},
		// 6. Call participants (ephemeral hook staging table with no customer_id and no external resources).
		{run: func(ctx context.Context) error {
			n, err := s.pruneCallParticipants(ctx, now.Add(-DefaultConversationRetention), opts.BatchSize, opts.MaxBatches)
			counts.CallParticipants += n
			return err
		}},
		// 7. Recordings.
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "recordings", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "recordings", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneRecordingBatch)
			counts.Recordings += n
			return err
		}},
		// 8. Requests (only shipped, non-rejected rows; unhomed deployments also preserve the 400d stats window).
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.shard, "requests", "")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "requests", customers, plan, now, opts.BatchSize, opts.MaxBatches,
				func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
					if !s.StatsShipped() {
						if statsFloor := now.Add(-unhomedStatsHistoryWindow); cutoff.After(statsFloor) {
							cutoff = statsFloor
						}
					}
					return s.pruneRequestBatch(ctx, customerID, cutoff, limit)
				})
			counts.Requests += n
			return err
		}},
	}

	return counts, runPruneSteps(ctx, steps)
}

// PruneGlobalConversations deletes closed episodes and inactive channel thread state past each
// app's effective conversation_retention from the global Postgres database in bounded batches.
func (s *Store) PruneGlobalConversations(ctx context.Context, now time.Time, opts ConversationPruneOptions) (GlobalConversationPruneCounts, error) {
	opts = opts.withDefaults()
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	plan, err := s.loadConversationRetentionPlan(ctx)
	if err != nil {
		return GlobalConversationPruneCounts{}, err
	}

	var (
		counts                GlobalConversationPruneCounts
		threadCustomers       []string
		threadCustomersLoaded bool
	)
	steps := []pruneStep{
		// 1. Closed episodes (never in_progress, and never actively leased for summarization).
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.global, "episodes", "status <> 'in_progress'")
			if err != nil {
				return err
			}
			n, err := s.pruneTableCustomers(ctx, "episodes", customers, plan, now, opts.BatchSize, opts.MaxBatches,
				func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
					return s.pruneEpisodeBatch(ctx, customerID, now, cutoff, limit)
				})
			counts.Episodes += n
			return err
		}},
		// 2. Inactive channel_threads (explicitly deleting non-cascading channel_thread_messages
		// and expired channel_turns in the same transaction first).
		{run: func(ctx context.Context) error {
			customers, err := distinctCustomers(ctx, s.global, "channel_threads", "")
			if err != nil {
				return err
			}
			threadCustomers = customers
			threadCustomersLoaded = true
			n, err := s.pruneTableCustomers(ctx, "channel_threads", customers, plan, now, opts.BatchSize, opts.MaxBatches,
				func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
					threads, msgs, turns, err := s.pruneChannelThreadBatch(ctx, customerID, now, cutoff, limit)
					counts.ChannelThreadMessages += msgs
					counts.ChannelTurns += turns
					return threads, err
				})
			counts.ChannelThreads += n
			return err
		}},
		// 3. Remaining expired channel_thread_messages on active threads (reuses threadCustomers).
		{run: func(ctx context.Context) error {
			customers := threadCustomers
			if !threadCustomersLoaded {
				var err error
				customers, err = distinctCustomers(ctx, s.global, "channel_threads", "")
				if err != nil {
					return err
				}
			}
			n, err := s.pruneTableCustomers(ctx, "channel_thread_messages", customers, plan, now, opts.BatchSize, opts.MaxBatches, s.pruneChannelThreadMessageBatch)
			counts.ChannelThreadMessages += n
			return err
		}},
		// 4. Expired standalone channel_turns (ephemeral turn locks with no customer_id).
		{run: func(ctx context.Context) error {
			n, err := s.pruneChannelTurns(ctx, now.Add(-DefaultConversationRetention), opts.BatchSize, opts.MaxBatches)
			counts.ChannelTurns += n
			return err
		}},
	}

	return counts, runPruneSteps(ctx, steps)
}

// distinctCustomers lists every distinct customer_id in table (optionally filtered by where)
// via a recursive loose index scan so large tables never suffer a sequential scan.
func distinctCustomers(ctx context.Context, db *bun.DB, table, where string) ([]string, error) {
	baseWhere := ""
	nextWhere := "t.customer_id > c.customer_id"
	if where != "" {
		baseWhere = "WHERE " + where
		nextWhere = "(" + where + ") AND t.customer_id > c.customer_id"
	}
	query := fmt.Sprintf(`WITH RECURSIVE customers AS (
		(SELECT customer_id FROM %[1]s %[2]s ORDER BY customer_id LIMIT 1)
		UNION ALL
		SELECT next_c.customer_id
		FROM customers AS c
		CROSS JOIN LATERAL (
			SELECT t.customer_id
			FROM %[1]s AS t
			WHERE %[3]s
			ORDER BY t.customer_id
			LIMIT 1
		) AS next_c
	)
	SELECT customer_id FROM customers`, table, baseWhere, nextWhere)

	var customers []string
	if err := db.NewRaw(query).Scan(ctx, &customers); err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: list %s customers: %w", table, err))
	}
	return customers, nil
}

// pruneCustomersInBatches walks customers starting strictly after cursor (wrapping around)
// and round-robins across them so one tenant's backlog cannot starve others, stopping once
// every customer is drained, maxBatches non-empty delete batches have executed, or ctx ends.
func pruneCustomersInBatches(
	ctx context.Context,
	customers []string,
	cursor string,
	plan retentionPlan,
	now time.Time,
	batchSize, maxBatches int,
	pruneOne func(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error),
) (total int64, nextCursor string, err error) {
	type target struct {
		customerID string
		cutoff     time.Time
	}
	active := make([]target, 0, len(customers))
	for _, customerID := range customers {
		window, enabled := plan.forCustomer(customerID)
		if !enabled {
			continue
		}
		active = append(active, target{customerID: customerID, cutoff: now.Add(-window)})
	}
	if len(active) == 0 {
		return 0, "", nil
	}

	// Rotate to start strictly after the previous tick's cursor, wrapping around to the start.
	if cursor != "" {
		start := len(active)
		for i, t := range active {
			if t.customerID > cursor {
				start = i
				break
			}
		}
		if start > 0 && start < len(active) {
			rotated := make([]target, 0, len(active))
			rotated = append(rotated, active[start:]...)
			rotated = append(rotated, active[:start]...)
			active = rotated
		}
	}

	var errs []error
	batchesUsed := 0
	lastProcessed := cursor
	stoppedEarly := false
	for len(active) > 0 && batchesUsed < maxBatches {
		next := active[:0]
		for _, t := range active {
			if batchesUsed >= maxBatches {
				stoppedEarly = true
				break
			}
			if err := ended(ctx); err != nil {
				stoppedEarly = true
				errs = append(errs, stack.Wrap(err))
				break
			}
			n, pruneErr := pruneOne(ctx, t.customerID, t.cutoff, batchSize)
			if pruneErr != nil {
				if ended(ctx) != nil {
					stoppedEarly = true
					errs = append(errs, pruneErr)
					break
				}
				errs = append(errs, pruneErr)
				lastProcessed = t.customerID
				continue
			}
			total += n
			lastProcessed = t.customerID
			if n > 0 {
				batchesUsed++
			}
			if n >= int64(batchSize) {
				next = append(next, t)
			}
		}
		active = next
		if stoppedEarly {
			break
		}
	}
	if stoppedEarly || batchesUsed >= maxBatches {
		nextCursor = lastProcessed
	}
	return total, nextCursor, errors.Join(errs...)
}

func (s *Store) pruneSessionBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (sessions, docs int64, err error) {
	var ids []string
	err = s.shard.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := boundTransaction(ctx, tx, sessionPruneStatementTimeout, lockTimeout, sessionPruneIdleTimeout); err != nil {
			return err
		}
		if err := tx.NewRaw(`SELECT id FROM agent_sessions
			WHERE customer_id = ?
			  AND pinned_at IS NULL
			  AND GREATEST(created_at, updated_at, last_response_at) < ?
			  AND NOT EXISTS (
			      SELECT 1 FROM session_heartbeats AS h
			      WHERE h.customer_id = agent_sessions.customer_id
			        AND h.session_id = agent_sessions.id
			        AND h.held_at >= ?
			  )
			ORDER BY GREATEST(created_at, updated_at, last_response_at), id
			LIMIT ?
			FOR UPDATE SKIP LOCKED`, customerID, cutoff, cutoff, limit).Scan(ctx, &ids); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		docRes, err := tx.NewDelete().Model((*ConversationDocument)(nil)).
			Where("customer_id = ?", customerID).
			Where("session_id = ANY(?)", pgdialect.Array(ids)).
			Exec(ctx)
		if err != nil {
			return err
		}
		if docs, err = docRes.RowsAffected(); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*SessionHeartbeat)(nil)).
			Where("customer_id = ?", customerID).
			Where("session_id = ANY(?)", pgdialect.Array(ids)).
			Exec(ctx); err != nil {
			return err
		}
		// Hidden branch message copies cascade with their session; empty their recorded
		// changes in the same statement so pruned words do not linger in data_changes.
		changes := forgottenChanges(tx, customerID, "agent_branch_messages").
			Where("payload->>'session_id' = ANY(?)", pgdialect.Array(ids))
		res, err := tx.NewDelete().With("changes", changes).Model((*AgentSession)(nil)).
			Where("customer_id = ?", customerID).
			Where("id = ANY(?)", pgdialect.Array(ids)).
			Exec(ctx)
		if err != nil {
			return err
		}
		sessions, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, 0, stack.Wrap(fmt.Errorf("store: prune sessions: %w", err))
	}
	if len(ids) == 0 {
		return 0, 0, nil
	}
	if s.Indexed() || s.homed {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postCommitCleanupTimeout)
		defer cancel()
		if s.Indexed() {
			if _, err := s.global.NewDelete().TableExpr(indexedSessions.index).
				Where("customer_id = ?", customerID).
				Where("id = ANY(?)", pgdialect.Array(ids)).
				Where("shard = ?", s.ShardName()).
				Exec(cleanupCtx); err != nil {
				return sessions, docs, stack.Wrap(&postCommitCleanupError{err: fmt.Errorf("store: prune session index: %w", err)})
			}
		}
		if s.homed {
			if _, err := s.global.NewDelete().Model((*SessionHome)(nil)).
				Where("customer_id = ?", customerID).
				Where("session_id = ANY(?)", pgdialect.Array(ids)).
				Where("shard = ?", s.ShardName()).
				Exec(cleanupCtx); err != nil {
				return sessions, docs, stack.Wrap(&postCommitCleanupError{err: fmt.Errorf("store: prune session homes: %w", err)})
			}
		}
	}
	return sessions, docs, nil
}

func (s *Store) pruneOrphanDocumentBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.shard.NewRaw(`WITH due AS (
		SELECT cd.id FROM conversation_documents AS cd
		WHERE cd.customer_id = ? AND cd.created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM agent_sessions AS s WHERE s.id = cd.session_id)
		ORDER BY cd.created_at, cd.id
		LIMIT ?
		FOR UPDATE OF cd SKIP LOCKED
	)
	DELETE FROM conversation_documents AS cd USING due WHERE cd.id = due.id`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune conversation documents: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune conversation documents: %w", err))
	}
	return n, nil
}

func (s *Store) pruneCallBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	var ids []string
	err := s.shard.NewRaw(`WITH due AS (
		SELECT id FROM calls
		WHERE customer_id = ? AND session_id IS NULL AND GREATEST(started_at, ended_at) < ?
		ORDER BY GREATEST(started_at, ended_at), id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM calls AS c USING due WHERE c.id = due.id
	RETURNING c.id`, customerID, cutoff, limit).Scan(ctx, &ids)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune calls: %w", err))
	}
	if len(ids) > 0 && s.Indexed() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postCommitCleanupTimeout)
		defer cancel()
		if _, err := s.global.NewDelete().TableExpr(indexedCalls.index).
			Where("customer_id = ?", customerID).
			Where("id = ANY(?)", pgdialect.Array(ids)).
			Where("shard = ?", s.ShardName()).
			Exec(cleanupCtx); err != nil {
			return int64(len(ids)), stack.Wrap(&postCommitCleanupError{err: fmt.Errorf("store: prune call index: %w", err)})
		}
	}
	return int64(len(ids)), nil
}

func (s *Store) pruneCallBridgeBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.shard.NewRaw(`WITH due AS (
		SELECT ctid FROM call_bridges
		WHERE customer_id = ? AND GREATEST(created_at, expires_at) < ?
		ORDER BY GREATEST(created_at, expires_at)
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM call_bridges AS cb USING due WHERE cb.ctid = due.ctid`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune call bridges: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune call bridges: %w", err))
	}
	return n, nil
}

func (s *Store) pruneCallLegBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.shard.NewRaw(`WITH due AS (
		SELECT id FROM call_legs
		WHERE customer_id = ?
		  AND GREATEST(dialed_at, placed_at, started_at, ended_at, decided_at, outcome_ended_at) < ?
		ORDER BY GREATEST(dialed_at, placed_at, started_at, ended_at, decided_at, outcome_ended_at), id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM call_legs AS cl USING due WHERE cl.id = due.id`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune call legs: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune call legs: %w", err))
	}
	return n, nil
}

func (s *Store) pruneCallParticipants(ctx context.Context, cutoff time.Time, batchSize, maxBatches int) (int64, error) {
	var total int64
	for range maxBatches {
		if err := ctx.Err(); err != nil {
			return total, stack.Wrap(err)
		}
		res, err := s.shard.NewRaw(`WITH due AS (
			SELECT id FROM call_participants
			WHERE recorded_at < ?
			ORDER BY recorded_at, id
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM call_participants AS cp USING due WHERE cp.id = due.id`, cutoff, batchSize).Exec(ctx)
		if err != nil {
			return total, stack.Wrap(fmt.Errorf("store: prune call participants: %w", err))
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, stack.Wrap(fmt.Errorf("store: prune call participants: %w", err))
		}
		total += n
		if n < int64(batchSize) {
			break
		}
	}
	return total, nil
}

func (s *Store) pruneRecordingBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.shard.NewRaw(`WITH due AS (
		SELECT id FROM recordings
		WHERE customer_id = ? AND GREATEST(created_at, updated_at, completed_at) < ?
		ORDER BY GREATEST(created_at, updated_at, completed_at), id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM recordings AS rec USING due WHERE rec.id = due.id`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune recordings: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune recordings: %w", err))
	}
	return n, nil
}

func (s *Store) pruneRequestBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.shard.NewRaw(`WITH due AS (
		SELECT id FROM requests
		WHERE customer_id = ? AND started_at < ? AND NOT to_ship AND ship_error = ''
		ORDER BY started_at, id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM requests AS r USING due WHERE r.id = due.id`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune requests: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune requests: %w", err))
	}
	return n, nil
}

func (s *Store) pruneEpisodeBatch(ctx context.Context, customerID string, now, cutoff time.Time, limit int) (int64, error) {
	res, err := s.global.NewRaw(`WITH due AS (
		SELECT id FROM episodes
		WHERE customer_id = ?
		  AND status <> 'in_progress'
		  AND (lease_until IS NULL OR lease_until < ?)
		  AND GREATEST(created_at, started_at, ended_at, last_message_at) < ?
		ORDER BY GREATEST(created_at, started_at, ended_at, last_message_at), id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	)
	DELETE FROM episodes AS ep USING due WHERE ep.id = due.id`, customerID, now, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune episodes: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune episodes: %w", err))
	}
	return n, nil
}

func (s *Store) pruneChannelThreadBatch(ctx context.Context, customerID string, now, cutoff time.Time, limit int) (threads, msgs, turns int64, err error) {
	type pickedThread struct {
		ChannelID   string `bun:"channel_id"`
		StreamAppPK int64  `bun:"stream_app_pk"`
	}
	err = s.global.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := boundTransaction(ctx, tx, sessionPruneStatementTimeout, lockTimeout, sessionPruneIdleTimeout); err != nil {
			return err
		}
		var picked []pickedThread
		if err := tx.NewRaw(`SELECT channel_id, COALESCE(stream_app_pk, 0) AS stream_app_pk
			FROM channel_threads
			WHERE customer_id = ?
			  AND GREATEST(created_at, last_inbound_at) < ?
			  AND NOT EXISTS (
			      SELECT 1 FROM scheduled_tasks AS st
			      WHERE st.customer_id = channel_threads.customer_id
			        AND st.channel_thread = channel_threads.channel_id
			        AND st.channel_thread <> ''
			        AND st.state IN ('active', 'paused')
			  )
			ORDER BY GREATEST(created_at, last_inbound_at), channel_id
			LIMIT ?
			FOR UPDATE SKIP LOCKED`, customerID, cutoff, limit).Scan(ctx, &picked); err != nil {
			return err
		}
		if len(picked) == 0 {
			return nil
		}
		channelIDs := make([]string, len(picked))
		appPKs := make([]int64, len(picked))
		cids := make([]string, len(picked))
		for i, p := range picked {
			channelIDs[i] = p.ChannelID
			appPKs[i] = p.StreamAppPK
			cids[i] = "agent:" + p.ChannelID
		}
		// channel_thread_messages references channel_threads without ON DELETE CASCADE, so its
		// rows must be removed first inside the same transaction.
		msgRes, err := tx.NewDelete().Model((*channelThreadMessage)(nil)).
			Where("channel_id = ANY(?)", pgdialect.Array(channelIDs)).
			Exec(ctx)
		if err != nil {
			return err
		}
		if msgs, err = msgRes.RowsAffected(); err != nil {
			return err
		}
		turnRes, err := tx.NewRaw(`DELETE FROM channel_turns AS cht
			USING unnest(?::bigint[], ?::text[]) AS target(stream_app_pk, cid)
			WHERE cht.stream_app_pk = target.stream_app_pk AND cht.cid = target.cid AND cht.lease_until < ?`,
			pgdialect.Array(appPKs), pgdialect.Array(cids), now).Exec(ctx)
		if err != nil {
			return err
		}
		if turns, err = turnRes.RowsAffected(); err != nil {
			return err
		}
		threadRes, err := tx.NewDelete().Model((*ChannelThread)(nil)).
			Where("channel_id = ANY(?)", pgdialect.Array(channelIDs)).
			Exec(ctx)
		if err != nil {
			return err
		}
		threads, err = threadRes.RowsAffected()
		return err
	})
	if err != nil {
		return 0, 0, 0, stack.Wrap(fmt.Errorf("store: prune channel threads: %w", err))
	}
	return threads, msgs, turns, nil
}

func (s *Store) pruneChannelThreadMessageBatch(ctx context.Context, customerID string, cutoff time.Time, limit int) (int64, error) {
	res, err := s.global.NewRaw(`WITH due AS (
		SELECT ctm.channel_id, ctm.kind, ctm.message_id
		FROM channel_thread_messages AS ctm
		JOIN channel_threads AS ct ON ct.channel_id = ctm.channel_id
		WHERE ct.customer_id = ? AND ctm.created_at < ?
		ORDER BY ctm.created_at
		LIMIT ?
		FOR UPDATE OF ctm SKIP LOCKED
	)
	DELETE FROM channel_thread_messages AS ctm
	USING due
	WHERE ctm.channel_id = due.channel_id AND ctm.kind = due.kind AND ctm.message_id = due.message_id`, customerID, cutoff, limit).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune channel thread messages: %w", err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune channel thread messages: %w", err))
	}
	return n, nil
}

func (s *Store) pruneChannelTurns(ctx context.Context, cutoff time.Time, batchSize, maxBatches int) (int64, error) {
	var total int64
	for range maxBatches {
		if err := ctx.Err(); err != nil {
			return total, stack.Wrap(err)
		}
		res, err := s.global.NewRaw(`WITH due AS (
			SELECT stream_app_pk, cid FROM channel_turns
			WHERE lease_until < ?
			ORDER BY lease_until
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM channel_turns AS cht
		USING due
		WHERE cht.stream_app_pk = due.stream_app_pk AND cht.cid = due.cid`, cutoff, batchSize).Exec(ctx)
		if err != nil {
			return total, stack.Wrap(fmt.Errorf("store: prune channel turns: %w", err))
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, stack.Wrap(fmt.Errorf("store: prune channel turns: %w", err))
		}
		total += n
		if n < int64(batchSize) {
			break
		}
	}
	return total, nil
}

// EffectiveConversationRetention returns customerID's effective conversation_retention window
// and whether retention pruning is enabled, combining its organization and app policies (with
// the 90-day default when neither sets a value).
func (s *Store) EffectiveConversationRetention(ctx context.Context, customerID string) (time.Duration, bool, error) {
	policies, err := s.Policies.OfApp(ctx, customerID)
	if err != nil {
		return 0, false, err
	}
	window, enabled := ResolveConversationRetention(policies.Organization.ConversationRetention, policies.App.ConversationRetention)
	return window, enabled, nil
}

// ListAppIDs returns up to limit app IDs strictly greater than after, ordered by ID ascending.
func (s *Store) ListAppIDs(ctx context.Context, after string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 500
	}
	var ids []string
	q := s.global.NewSelect().Model((*App)(nil)).
		Column("id").
		Order("id ASC").
		Limit(limit)
	if after != "" {
		q = q.Where("id > ?", after)
	}
	if err := q.Scan(ctx, &ids); err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: list app ids: %w", err))
	}
	return ids, nil
}
