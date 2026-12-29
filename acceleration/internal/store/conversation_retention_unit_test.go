package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

func TestConversationRetentionDefaultsToNinetyDaysWhenUnset(t *testing.T) {
	window, enabled := ResolveConversationRetention("", "")

	require.True(t, enabled)
	require.Equal(t, 90*24*time.Hour, window)
	require.Equal(t, 2160*time.Hour, window)
}

func TestConversationRetentionAppSettingAppliesWhenOrgIsUnset(t *testing.T) {
	window, enabled := ResolveConversationRetention("", "30d")
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)

	window, enabled = ResolveConversationRetention("", "365d")
	require.True(t, enabled)
	require.Equal(t, 365*24*time.Hour, window)

	window, enabled = ResolveConversationRetention("", "24h")
	require.True(t, enabled)
	require.Equal(t, 24*time.Hour, window)
}

func TestConversationRetentionOrgSettingAppliesWhenAppIsUnset(t *testing.T) {
	window, enabled := ResolveConversationRetention("30d", "")
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)

	window, enabled = ResolveConversationRetention("3650d", "")
	require.True(t, enabled)
	require.Equal(t, 3650*24*time.Hour, window)
}

func TestConversationRetentionShorterFiniteDurationWinsBetweenOrgAndApp(t *testing.T) {
	window, enabled := ResolveConversationRetention("30d", "180d")
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)

	window, enabled = ResolveConversationRetention("180d", "30d")
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)

	window, enabled = ResolveConversationRetention("365d", "730d")
	require.True(t, enabled)
	require.Equal(t, 365*24*time.Hour, window)
}

func TestConversationRetentionNoneDisablesPruningUnlessAnotherScopeSetsAFiniteFloor(t *testing.T) {
	_, enabled := ResolveConversationRetention("", options.RetentionNone)
	require.False(t, enabled)

	_, enabled = ResolveConversationRetention(options.RetentionNone, "")
	require.False(t, enabled)

	_, enabled = ResolveConversationRetention(options.RetentionNone, options.RetentionNone)
	require.False(t, enabled)

	// An app can tighten an organization that disabled pruning.
	window, enabled := ResolveConversationRetention(options.RetentionNone, "30d")
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)

	// An app cannot weaken its organization's finite ceiling with "none".
	window, enabled = ResolveConversationRetention("30d", options.RetentionNone)
	require.True(t, enabled)
	require.Equal(t, 30*24*time.Hour, window)
}

func TestConversationPruneOptionsFillSafeDefaults(t *testing.T) {
	opts := (ConversationPruneOptions{}).withDefaults()

	require.Equal(t, defaultConversationSessionBatch, opts.SessionBatchSize)
	require.Equal(t, defaultConversationBatch, opts.BatchSize)
	require.Equal(t, defaultConversationMaxBatches, opts.MaxBatches)
}

func TestPruneCustomersInBatchesRotatesCursorSkipsEmptyAndIsolatesErrors(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	customers := []string{"app-1", "app-2", "app-3", "app-4", "app-5"}
	remaining := map[string]int64{
		"app-1": 0, // empty customer must not burn budget
		"app-2": 2,
		"app-3": 2,
		"app-4": 2,
		"app-5": 2,
	}
	errBoom := errors.New("boom")

	// Tick 1: app-1 (empty) skipped without burning budget, app-2 & app-3 consume MaxBatches=2.
	var visited1 []string
	n1, cursor1, err := pruneCustomersInBatches(context.Background(), customers, "", retentionPlan{}, now, 1, 2,
		func(_ context.Context, customerID string, _ time.Time, limit int) (int64, error) {
			visited1 = append(visited1, customerID)
			if remaining[customerID] == 0 {
				return 0, nil
			}
			del := min(remaining[customerID], int64(limit))
			remaining[customerID] -= del
			return del, nil
		})
	require.NoError(t, err)
	require.EqualValues(t, 2, n1)
	require.Equal(t, []string{"app-1", "app-2", "app-3"}, visited1)
	require.Equal(t, "app-3", cursor1)

	// Tick 2: starts after app-3 -> visits app-4 (errors, isolated!) and app-5 & wraps to app-2.
	var visited2 []string
	n2, cursor2, err := pruneCustomersInBatches(context.Background(), customers, cursor1, retentionPlan{}, now, 1, 2,
		func(_ context.Context, customerID string, _ time.Time, limit int) (int64, error) {
			visited2 = append(visited2, customerID)
			if customerID == "app-4" {
				return 0, errBoom
			}
			if remaining[customerID] == 0 {
				return 0, nil
			}
			del := min(remaining[customerID], int64(limit))
			remaining[customerID] -= del
			return del, nil
		})
	require.ErrorIs(t, err, errBoom)
	require.EqualValues(t, 2, n2)
	require.Equal(t, []string{"app-4", "app-5", "app-1", "app-2"}, visited2)
	require.Equal(t, "app-2", cursor2)
}

func TestRunPruneStepsIsolatesErrorsAndSharesDeadlineAcrossTables(t *testing.T) {
	errTable1 := errors.New("table-1 failed")
	var ran []string

	err := runPruneSteps(context.Background(), []pruneStep{
		{run: func(_ context.Context) error {
			ran = append(ran, "t1")
			return errTable1
		}},
		{run: func(_ context.Context) error {
			ran = append(ran, "t2")
			return nil
		}},
	})
	require.ErrorIs(t, err, errTable1)
	require.Equal(t, []string{"t1", "t2"}, ran, "later tables still run after an earlier table fails")

	// When step 1 blocks until its share of the parent deadline expires, step 2 still executes.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	ran = nil
	err = runPruneSteps(ctx, []pruneStep{
		{run: func(stepCtx context.Context) error {
			ran = append(ran, "slow-t1")
			<-stepCtx.Done()
			return stepCtx.Err()
		}},
		{run: func(stepCtx context.Context) error {
			ran = append(ran, "t2")
			return stepCtx.Err()
		}},
	})
	require.NoError(t, err, "hitting one table's time share hands off cleanly without failing the sweep")
	require.Equal(t, []string{"slow-t1", "t2"}, ran)

	// A canceled parent context is surfaced immediately and not silently dropped.
	canceled, stop := context.WithCancel(context.Background())
	stop()
	err = runPruneSteps(canceled, []pruneStep{
		{run: func(_ context.Context) error {
			t.Fatal("should not run after parent cancellation")
			return nil
		}},
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestRunPruneStepsPreservesRealErrorsJoinedWithStepTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
		errDB := errors.New("db constraint failure")
		var ran []string

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := runPruneSteps(ctx, []pruneStep{
			{run: func(stepCtx context.Context) error {
				ran = append(ran, "t1")
				_, _, batchErr := pruneCustomersInBatches(stepCtx, []string{"app-a", "app-b"}, "", retentionPlan{}, now, 10, 10,
					func(callCtx context.Context, customerID string, _ time.Time, _ int) (int64, error) {
						if customerID == "app-a" {
							return 0, errDB
						}
						<-callCtx.Done()
						return 0, callCtx.Err()
					})
				return batchErr
			}},
			{run: func(stepCtx context.Context) error {
				ran = append(ran, "t2")
				return stepCtx.Err()
			}},
		})
		require.ErrorIs(t, err, errDB, "real DB error from customer A must survive customer B's step timeout")
		require.NotErrorIs(t, err, context.DeadlineExceeded, "step share timeout itself is stripped")
		require.Equal(t, []string{"t1", "t2"}, ran, "later table steps still run after step 1 hits its share")
	})
}

func TestRunPruneStepsTreatsPgdriverSocketTimeoutAsCleanStepHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
		netTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
		var ran []string

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := runPruneSteps(ctx, []pruneStep{
			{run: func(stepCtx context.Context) error {
				ran = append(ran, "t1")
				_, _, batchErr := pruneCustomersInBatches(stepCtx, []string{"app-a"}, "", retentionPlan{}, now, 10, 10,
					func(callCtx context.Context, _ string, _ time.Time, _ int) (int64, error) {
						<-callCtx.Done()
						return 0, fmt.Errorf("store: prune sessions: %w", netTimeout)
					})
				return batchErr
			}},
			{run: func(_ context.Context) error {
				ran = append(ran, "t2")
				return nil
			}},
		})
		require.NoError(t, err, "a pgdriver socket timeout at the step deadline hands off cleanly without failing the sweep")
		require.Equal(t, []string{"t1", "t2"}, ran)
	})
}

type pastDeadlineNotYetDoneCtx struct {
	context.Context
	deadline time.Time
}

func (c pastDeadlineNotYetDoneCtx) Deadline() (time.Time, bool) { return c.deadline, true }
func (pastDeadlineNotYetDoneCtx) Err() error                    { return nil }

func TestStripDeadlineExceededPreservesCleanupTimeoutAndWrappedJoins(t *testing.T) {
	netTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	cleanupTimeout := stack.Wrap(&postCommitCleanupError{err: fmt.Errorf("store: prune session index: %w", netTimeout)})

	// Post-commit cleanup timeout survives even when joined with a step-share timeout.
	rem := stripDeadlineExceeded(errors.Join(context.DeadlineExceeded, cleanupTimeout))
	require.ErrorIs(t, rem, os.ErrDeadlineExceeded)
	require.NotErrorIs(t, rem, context.DeadlineExceeded)

	// A wrapped join still preserves real errors alongside a timeout leaf.
	errDB := errors.New("db error")
	wrappedJoin := stack.Wrap(errors.Join(context.DeadlineExceeded, errDB))
	rem = stripDeadlineExceeded(wrappedJoin)
	require.ErrorIs(t, rem, errDB)
	require.NotErrorIs(t, rem, context.DeadlineExceeded)

	// ended recognizes a past deadline before Go's timer updates ctx.Err().
	laggingCtx := pastDeadlineNotYetDoneCtx{Context: context.Background(), deadline: time.Now().Add(-time.Second)}
	require.ErrorIs(t, ended(laggingCtx), context.DeadlineExceeded)

	// Inside runPruneSteps, a post-commit cleanup timeout is NOT swallowed when stepCtx expires.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		err := runPruneSteps(ctx, []pruneStep{
			{run: func(stepCtx context.Context) error {
				<-stepCtx.Done()
				return cleanupTimeout
			}},
			{run: func(_ context.Context) error { return nil }},
		})
		require.ErrorIs(t, err, os.ErrDeadlineExceeded, "post-commit cleanup timeout must be reported even if stepCtx also expired")
	})
}
