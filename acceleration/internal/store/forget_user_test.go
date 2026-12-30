//go:build integration

package store

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/uptrace/bun"
)

// forgetSam forgets the tasks of acme's user sam.
func (s *StoreSuite) forgetSam() UserTasks {
	counts, err := s.store.ForgetUserTasks(s.ctx, "acme", "sam")
	s.Require().NoError(err)
	return counts
}

// taskChanges are the changes recorded for a customer of scheduled tasks and their runs, each as
// its table, op and the task it is of: the task's id, or the run's task_id. A delete holds no
// payload, so its task is read from the key, and a run's delete names no task.
func (s *StoreSuite) taskChanges(customerID string) []string {
	changes, _, err := s.store.Changes(s.ctx, customerID, 0, 1000)
	s.Require().NoError(err)
	var found []string
	for _, change := range changes {
		var row struct {
			ID     string `json:"id"`
			TaskID string `json:"task_id"`
		}
		if change.Op == ChangeDelete {
			s.Empty(change.Payload, "a delete holds no row")
		}
		switch change.Table {
		case "scheduled_tasks":
			body := change.Payload
			if change.Op == ChangeDelete {
				body = change.Key
			}
			s.Require().NoError(json.Unmarshal(body, &row))
			found = append(found, change.Table+" "+change.Op+" "+row.ID)
		case "scheduled_task_runs":
			if change.Op != ChangeDelete {
				s.Require().NoError(json.Unmarshal(change.Payload, &row))
			}
			found = append(found, change.Table+" "+change.Op+" "+row.TaskID)
		}
	}
	return found
}

func (s *StoreSuite) TestForgettingAUserDeletesTheirTasksAndRuns() {
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	s.task("later", func(task *ScheduledTask) { task.NextRunAt = &due })
	s.task("graces", func(task *ScheduledTask) { task.UserID = "grace"; task.NextRunAt = nil })
	s.task("reminder", func(task *ScheduledTask) { task.CustomerID = "globex"; task.NextRunAt = nil })

	counts := s.forgetSam()

	s.Equal(int64(2), counts.Tasks)
	for _, id := range []string{"reminder", "later"} {
		_, err := s.store.ScheduledTasks.Get(s.ctx, "acme", id)
		s.ErrorIs(err, ErrNoScheduledTask, id)
	}
	runs, err := s.store.ScheduledTaskRuns.Select(s.ctx, "acme", ScheduledTaskRunFilter{TaskID: "reminder", Limit: 25})
	s.Require().NoError(err)
	s.Empty(runs)
	claimed, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	s.Empty(claimed, "no task of theirs is due any more")
	_, err = s.store.ScheduledTasks.Get(s.ctx, "acme", "graces")
	s.Require().NoError(err, "another user's task stays")
	_, err = s.store.ScheduledTasks.Get(s.ctx, "globex", "reminder")
	s.Require().NoError(err, "a user of another app by the same id keeps theirs")
	left, err := s.store.CountUserTasks(s.ctx, "acme", "sam")
	s.Require().NoError(err)
	s.Equal(UserTasks{}, left)
}

func (s *StoreSuite) TestADryRunCountsTheUsersTasks() {
	s.task("reminder", nil)
	s.task("later", nil)
	s.task("graces", func(task *ScheduledTask) { task.UserID = "grace" })
	s.task("reminder", func(task *ScheduledTask) { task.CustomerID = "globex" })

	counts, err := s.store.CountUserTasks(s.ctx, "acme", "sam")

	s.Require().NoError(err)
	s.Equal(int64(2), counts.Tasks)
}

func (s *StoreSuite) TestForgettingAUserRedactsTheChangesRecordedOfTheirTasks() {
	for _, customer := range []string{"acme", "globex"} {
		s.Require().NoError(s.store.StartDataCapture(s.ctx, customer, time.Hour, time.Second))
	}
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	s.task("graces", func(task *ScheduledTask) { task.UserID = "grace"; task.NextRunAt = &due })
	// Another app's task of a user by the same id, under the id of another user's task here.
	s.task("graces", func(task *ScheduledTask) { task.CustomerID = "globex"; task.NextRunAt = nil })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	s.Require().Contains(s.taskChanges("acme"), "scheduled_task_runs insert reminder", "the run's insert was recorded")
	counted, err := s.store.CountUserTasks(s.ctx, "acme", "sam")
	s.Require().NoError(err)

	counts := s.forgetSam()

	s.Equal(UserTasks{Tasks: 1, Changes: 3}, counts, "their insert, the claim's update and the run's insert")
	s.Equal(counts, counted)
	s.ElementsMatch([]string{
		"scheduled_tasks insert graces", "scheduled_tasks update graces", "scheduled_task_runs insert graces",
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_task_runs delete ",
		"scheduled_tasks delete reminder", "scheduled_task_runs delete ",
	}, s.taskChanges("acme"), "each change of theirs is a delete under its own number, and the deletes are recorded after them")
	s.Equal([]string{"scheduled_tasks insert graces"}, s.taskChanges("globex"))
}

func (s *StoreSuite) TestForgettingAUserRedactsTheChangesOfTheRunsOfATaskTheyDeletedBefore() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	// As a release before Delete redacted, or a follower's replay of a delete, leaves the changes.
	_, err = s.store.global.ExecContext(s.ctx, "DELETE FROM scheduled_tasks WHERE customer_id = 'acme' AND id = 'reminder'")
	s.Require().NoError(err)

	counts := s.forgetSam()

	s.ElementsMatch([]string{
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_task_runs delete ",
		"scheduled_tasks delete reminder", "scheduled_task_runs delete ",
	}, s.taskChanges("acme"))
	s.Equal(UserTasks{Changes: 3}, counts, "the deletes already recorded are not counted")
}

func (s *StoreSuite) TestForgettingAUserRedactsTheChangesOfTheirRunsWhenThoseOfTheTaskWerePruned() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	_, err = s.store.global.NewDelete().TableExpr("data_changes").Where("table_name = 'scheduled_tasks'").Exec(s.ctx)
	s.Require().NoError(err)
	s.Require().Equal([]string{"scheduled_task_runs insert reminder"}, s.taskChanges("acme"))

	s.forgetSam()

	s.ElementsMatch([]string{"scheduled_task_runs delete ", "scheduled_task_runs delete ", "scheduled_tasks delete reminder"}, s.taskChanges("acme"))
}

func (s *StoreSuite) TestForgettingAUserKeepsTheRunsOfAnotherUsersTaskUnderAnIDTheyUsedBefore() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	// As a release before Delete redacted, or a follower's replay of a delete, leaves the changes.
	_, err = s.store.global.ExecContext(s.ctx, "DELETE FROM scheduled_tasks WHERE customer_id = 'acme' AND id = 'reminder'")
	s.Require().NoError(err)
	s.task("reminder", func(task *ScheduledTask) { task.UserID = "grace"; task.NextRunAt = &due })
	_, err = s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)

	s.forgetSam()

	s.ElementsMatch([]string{
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_task_runs delete ",
		"scheduled_tasks delete reminder", "scheduled_task_runs delete ",
		"scheduled_tasks insert reminder", "scheduled_tasks update reminder", "scheduled_task_runs insert reminder",
	}, s.taskChanges("acme"), "sam's run goes by the task it was a run of, and grace's task and run keep their changes")
	_, err = s.store.ScheduledTasks.Get(s.ctx, "acme", "reminder")
	s.Require().NoError(err)
}

func (s *StoreSuite) TestForgettingAUserKeepsTheRunsOfAnotherUsersTaskWhoseChangesWerePruned() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("x", func(task *ScheduledTask) { task.UserID = "grace"; task.NextRunAt = &due })
	s.task("x", func(task *ScheduledTask) { task.CustomerID = "globex"; task.NextRunAt = nil })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	_, err = s.store.global.NewDelete().TableExpr("data_changes").Where("table_name = 'scheduled_tasks'").Exec(s.ctx)
	s.Require().NoError(err)

	s.forgetSam()

	s.Equal([]string{"scheduled_task_runs insert x"}, s.taskChanges("acme"), "a task by the same id in another app is not this one")
}

func (s *StoreSuite) TestForgettingAUserKeepsTheRunsOfAnotherUsersTaskNamedLikeTheirSession() {
	if s.store.Sharded() {
		s.T().Skip("a shard's own tables record no changes (watchDataChanges)")
	}
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("x", func(task *ScheduledTask) { task.UserID = "grace"; task.NextRunAt = &due })
	// Opened after the task, so the session's change is the latest one by that id before the run's.
	s.opened("x", "acme", s.base, func(session *AgentSession) { session.UserID = "sam" })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)

	s.forgetSam()

	s.ElementsMatch([]string{"scheduled_tasks insert x", "scheduled_tasks update x", "scheduled_task_runs insert x"}, s.taskChanges("acme"))
}

func (s *StoreSuite) TestATaskWriteTheForgetWaitsOnIsRedactedToo() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = nil })
	writing, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer writing.Rollback() //nolint:errcheck // committed below; this only ends a failed test's transaction
	_, err = writing.ExecContext(s.ctx, "UPDATE scheduled_tasks SET title = 'Stretch twice' WHERE customer_id = 'acme' AND id = 'reminder'")
	s.Require().NoError(err)

	forgotten := make(chan error, 1)
	go func() {
		_, err := s.store.ForgetUserTasks(s.ctx, "acme", "sam")
		forgotten <- err
	}()
	s.Require().Eventually(func() bool {
		var waiting bool
		s.Require().NoError(s.store.global.NewRaw(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%scheduled_tasks%')`).Scan(s.ctx, &waiting))
		return waiting
	}, 10*time.Second, 10*time.Millisecond, "the forget waits on the task's row")
	s.Require().NoError(writing.Commit())
	s.Require().NoError(<-forgotten)

	s.Equal([]string{"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_tasks delete reminder"},
		s.taskChanges("acme"), "the write's change names them no more")
}

// forgetWaiting reports whether a ForgetUserTasks or a DeleteForSession is waiting on a lock: a
// row, or an advisory one a test holds.
func (s *StoreSuite) forgetWaiting() bool {
	var waiting bool
	s.Require().NoError(s.store.global.NewRaw(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE datname = current_database() AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'
	AND (query LIKE '%scheduled_task%' OR query LIKE '%data_changes%'))`).Scan(s.ctx, &waiting))
	return waiting
}

func (s *StoreSuite) TestARunWriteTheForgetWaitsOnIsRedactedToo() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	// As TakeCall writes it: the run's row alone, not its task's.
	writing, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer writing.Rollback() //nolint:errcheck // committed below; this only ends a failed test's transaction
	_, err = writing.ExecContext(s.ctx, "UPDATE scheduled_task_runs SET session_id = 'call' WHERE customer_id = 'acme' AND task_id = 'reminder'")
	s.Require().NoError(err)

	forgotten := make(chan error, 1)
	go func() {
		_, err := s.store.ForgetUserTasks(s.ctx, "acme", "sam")
		forgotten <- err
	}()
	s.Require().Eventually(s.forgetWaiting, 10*time.Second, 10*time.Millisecond, "the forget waits on the run's row")
	s.Require().NoError(writing.Commit())
	s.Require().NoError(<-forgotten)

	s.ElementsMatch([]string{
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_tasks delete reminder",
		"scheduled_task_runs delete ", "scheduled_task_runs delete ", "scheduled_task_runs delete ",
	}, s.taskChanges("acme"), "the run write's change, which holds the task's instructions, names them no more")
}

func (s *StoreSuite) TestDeletingASessionRedactsTheChangesRecordedOfItsTasks() {
	for _, customer := range []string{"acme", "globex"} {
		s.Require().NoError(s.store.StartDataCapture(s.ctx, customer, time.Hour, time.Second))
	}
	due := s.base.Add(-time.Minute)
	// Followed up in the session only once its first occurrence opened it, so its earlier
	// changes do not name the session.
	s.task("followup", func(task *ScheduledTask) { task.NextRunAt = &due })
	// Made in the session, following up in another.
	s.task("origin", func(task *ScheduledTask) { task.OriginSessionID = "session-1"; task.NextRunAt = &due })
	s.task("other", func(task *ScheduledTask) { task.SessionID = "session-2"; task.NextRunAt = &due })
	s.task("followup", func(task *ScheduledTask) {
		task.CustomerID = "globex"
		task.SessionID = "session-1"
		task.NextRunAt = nil
	})
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	s.Require().NoError(s.store.ScheduledTasks.SetSession(s.ctx, "acme", "followup", "session-1"))
	s.Require().NoError(s.store.ScheduledTasks.SetSession(s.ctx, "acme", "origin", "session-9"))

	s.Require().NoError(s.store.ScheduledTasks.DeleteForSession(s.ctx, "acme", "session-1"))

	_, err = s.store.ScheduledTasks.Get(s.ctx, "acme", "other")
	s.Require().NoError(err, "another session's task stays")
	s.ElementsMatch([]string{
		"scheduled_tasks insert other", "scheduled_tasks update other", "scheduled_task_runs insert other",
		"scheduled_tasks delete followup", "scheduled_tasks delete followup", "scheduled_tasks delete followup",
		"scheduled_tasks delete followup", "scheduled_task_runs delete ", "scheduled_task_runs delete ",
		"scheduled_tasks delete origin", "scheduled_tasks delete origin", "scheduled_tasks delete origin",
		"scheduled_tasks delete origin", "scheduled_task_runs delete ", "scheduled_task_runs delete ",
	}, s.taskChanges("acme"), "each change of the session's tasks and their runs is a delete, and another session's keep theirs")
	s.Equal([]string{"scheduled_tasks insert followup"}, s.taskChanges("globex"), "another app's session by the same id keeps its task's")
}

func (s *StoreSuite) TestARunWriteTheSessionDeleteWaitsOnIsRedactedToo() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.SessionID = "session-1"; task.NextRunAt = &due })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	// As TakeCall writes it: the run's row alone, not its task's.
	writing, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer writing.Rollback() //nolint:errcheck // committed below; this only ends a failed test's transaction
	_, err = writing.ExecContext(s.ctx, "UPDATE scheduled_task_runs SET session_id = 'call' WHERE customer_id = 'acme' AND task_id = 'reminder'")
	s.Require().NoError(err)

	deleted := make(chan error, 1)
	go func() { deleted <- s.store.ScheduledTasks.DeleteForSession(s.ctx, "acme", "session-1") }()
	s.Require().Eventually(s.forgetWaiting, 10*time.Second, 10*time.Millisecond, "the delete waits on the run's row")
	s.Require().NoError(writing.Commit())
	s.Require().NoError(<-deleted)

	s.ElementsMatch([]string{
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_tasks delete reminder",
		"scheduled_task_runs delete ", "scheduled_task_runs delete ", "scheduled_task_runs delete ",
	}, s.taskChanges("acme"), "the run write's change, which holds the task's instructions, is emptied too")
}

func (s *StoreSuite) TestATaskMovedIntoTheSessionWhileItsDeleteWaitsIsKept() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	due := s.base.Add(-time.Minute)
	s.task("reminder", func(task *ScheduledTask) { task.SessionID = "session-1"; task.NextRunAt = &due })
	s.task("later", func(task *ScheduledTask) { task.NextRunAt = nil })
	_, err := s.store.ScheduledTasks.Claim(s.ctx, 16, time.Minute, ShardClaim{})
	s.Require().NoError(err)
	// The delete waits on the session's run once it has locked the session's tasks.
	writing, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer writing.Rollback() //nolint:errcheck // committed below; this only ends a failed test's transaction
	_, err = writing.ExecContext(s.ctx, "UPDATE scheduled_task_runs SET session_id = 'call' WHERE customer_id = 'acme' AND task_id = 'reminder'")
	s.Require().NoError(err)

	deleted := make(chan error, 1)
	go func() { deleted <- s.store.ScheduledTasks.DeleteForSession(s.ctx, "acme", "session-1") }()
	s.Require().Eventually(s.forgetWaiting, 10*time.Second, 10*time.Millisecond, "the delete waits on the run's row")
	s.Require().NoError(s.store.ScheduledTasks.SetSession(s.ctx, "acme", "later", "session-1"))
	s.Require().NoError(writing.Commit())
	s.Require().NoError(<-deleted)

	_, err = s.store.ScheduledTasks.Get(s.ctx, "acme", "later")
	s.Require().NoError(err, "a task the delete did not lock is not deleted")
	s.Contains(s.taskChanges("acme"), "scheduled_tasks insert later", "and keeps its changes")
}

func (s *StoreSuite) TestDeletingTheTasksOfNoSessionDeletesNone() {
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = nil })

	s.Require().NoError(s.store.ScheduledTasks.DeleteForSession(s.ctx, "acme", ""))

	_, err := s.store.ScheduledTasks.Get(s.ctx, "acme", "reminder")
	s.Require().NoError(err, "a task that follows up in no session is not one of an empty session id's")
}

func (s *StoreSuite) TestATaskOfTheUsersMadeWhileTheForgetRedactsIsKeptWithItsChanges() {
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = nil })
	// The forget stops once it has redacted, until this connection lets it go on.
	_, err := s.store.global.ExecContext(s.ctx, `CREATE FUNCTION forget_paused() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN PERFORM pg_advisory_xact_lock(hashtextextended('forget_paused', 0)); RETURN NULL; END $$`)
	s.Require().NoError(err)
	defer func() {
		_, err := s.store.global.ExecContext(s.ctx, "DROP FUNCTION forget_paused() CASCADE")
		s.Require().NoError(err)
	}()
	_, err = s.store.global.ExecContext(s.ctx,
		"CREATE TRIGGER forget_paused AFTER UPDATE ON data_changes FOR EACH STATEMENT EXECUTE FUNCTION forget_paused()")
	s.Require().NoError(err)
	holding, err := s.store.global.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer holding.Rollback() //nolint:errcheck // rolled back below; this only ends a failed test's transaction
	_, err = holding.ExecContext(s.ctx, "SELECT pg_advisory_xact_lock(hashtextextended('forget_paused', 0))")
	s.Require().NoError(err)

	forgotten := make(chan error, 1)
	go func() {
		_, err := s.store.ForgetUserTasks(s.ctx, "acme", "sam")
		forgotten <- err
	}()
	s.Require().Eventually(s.forgetWaiting, 10*time.Second, 10*time.Millisecond, "the forget waits once it has redacted")
	s.task("late", func(task *ScheduledTask) { task.NextRunAt = nil })
	s.Require().NoError(holding.Rollback())
	s.Require().NoError(<-forgotten)

	_, err = s.store.ScheduledTasks.Get(s.ctx, "acme", "late")
	s.Require().NoError(err, "a task the forget's snapshot did not see is not deleted")
	s.ElementsMatch([]string{
		"scheduled_tasks delete reminder", "scheduled_tasks delete reminder", "scheduled_tasks insert late",
	}, s.taskChanges("acme"), "no task is deleted with a change naming them kept")
}

func (s *StoreSuite) TestAFollowerOfAnotherAppReadsOnFromItsCursorAfterAUserIsForgotten() {
	for _, customer := range []string{"acme", "globex"} {
		s.Require().NoError(s.store.StartDataCapture(s.ctx, customer, time.Hour, time.Second))
	}
	s.task("first", func(task *ScheduledTask) { task.CustomerID = "globex"; task.UserID = "kim"; task.NextRunAt = nil })
	_, cursor, err := s.store.Changes(s.ctx, "globex", 0, 1000)
	s.Require().NoError(err)
	s.task("reminder", func(task *ScheduledTask) { task.NextRunAt = nil })
	s.task("second", func(task *ScheduledTask) { task.CustomerID = "globex"; task.UserID = "kim"; task.NextRunAt = nil })
	// The follower's own change has aged out, as the prune drops the oldest changes kept.
	_, err = s.store.global.NewDelete().TableExpr("data_changes").Where("seq <= ?", cursor).Exec(s.ctx)
	s.Require().NoError(err)

	s.forgetSam()

	changes, _, err := s.store.Changes(s.ctx, "globex", cursor, 1000)
	s.Require().NoError(err, "the follower's cursor has not expired")
	s.Require().Len(changes, 1)
	s.Equal(ChangeInsert, changes[0].Op)
	s.JSONEq(`{"customer_id": "globex", "id": "second"}`, string(changes[0].Key))
}

func (s *StoreSuite) TestForgettingAUserKeepsTheChangesOfOtherTablesThatNameThem() {
	if s.store.Sharded() {
		s.T().Skip("a shard's own tables record no changes (watchDataChanges)")
	}
	s.Require().NoError(s.store.StartDataCapture(s.ctx, "acme", time.Hour, time.Second))
	s.opened("one", "acme", s.base, func(session *AgentSession) { session.UserID = "sam" })

	s.forgetSam()

	changes, _, err := s.store.Changes(s.ctx, "acme", 0, 1000)
	s.Require().NoError(err)
	s.True(slices.ContainsFunc(changes, func(change DataChange) bool {
		return change.Table == "agent_sessions" && change.Op == ChangeInsert
	}), "the session stays, and so does its change")
}

// forgottenUserColumns are the columns naming an end user, or the number or chat that is them,
// that forgetting a user reaches: the
// requests and call legs of every shard (Requests.RenameUser, CallLegs.RenameUser), the tasks
// ForgetUserTasks deletes, the logs AgentLogs.DeleteUser deletes and the rows ForgetUserSettings
// deletes or rewrites, the hourly spend and people the shards shipped among them.
var forgottenUserColumns = []string{
	"requests.user_id", "call_legs.user_id", "scheduled_tasks.user_id", "agent_logs.user_id",
	"limits.user_id", "usage_resets.user_id", "limit_grants.user_id", "campaigns.user_id",
	"user_phones.user_id", "user_phone_history.user_id", "contact_map.user_id", "channel_links.user_id",
	"users.id", "users.claimed_by", "shard_spend_hourly.user_id", "shard_people_hourly.user_id",
	"guest_memory_moves.user_id",
	// The channel bridge's and the lines' rows of the user's numbers and chats (forgetUserBridge);
	// a thread's queued messages go with it by cascade.
	"channel_threads.chat_person", "channel_threads.starter", "channel_threads.thread_key",
	"channel_thread_inbound.thread_key", "channel_thread_members.member",
	"channel_deliveries.from_address", "channel_link_failures.from_address", "bridge_messages.recipient",
}

// keptUserColumns are the columns naming an end user that forgetting a user leaves as they are,
// each with why.
var keptUserColumns = map[string]string{
	"agent_sessions.user_id": "the user's conversations, which the app deletes one by one (DELETE /v1/agents/sessions/{id}), " +
		"their tasks with them and the changes recorded of those tasks and their runs emptied (DeleteForSession)",
	"session_index.user_id": "the shared copy of agent_sessions.user_id, which a ship writes again while the session is kept, " +
		"deleted with it (Sessions.Delete)",
	"conversation_documents.owner_user_id": "the files read into one of the user's conversations, deleted with it (Sessions.Delete)",
	"agent_branch_messages.author_id": "copies of messages a rewind hid, deleted with their session: those of the user's sessions " +
		"by forget (BranchMessages.DeleteUser), one they wrote in another user's session with that session",
	"connector_connections.owner_id": "the user's own connections to a provider, which the app deletes (ConnectorConnections.DeleteUser)",
	"channel_thread_inbound.author_id": "the provider's sender of a message queued for a thread channel, not an end user id, " +
		"kept until written or for channelInboundFailedKeep",
	"channel_thread_waiting.author_id": "the provider's sender of a message waiting for its thread to link, not an end user id, " +
		"kept for channelWaitingKeep",
	"channel_thread_waiting.thread_key": "the thread of a message waiting for it to link, kept for channelWaitingKeep",
	"contact_map.address": "a number's or a handle's row, which the forget unlinks from the user and which episodes keep " +
		"their key to with no cascade; a Stream user's row takes the replacement's id",
	"opt_outs.recipient": "a number that said STOP, which names no user; kept so no one who opted out is messaged again " +
		"(forgetKeepsOptOuts, a decision still open)",
	"sandbox_recipients.recipient": "a number the app itself lists as reachable before approval, the app's setting, not the user's",
}

func (s *StoreSuite) TestEveryColumnNamingAUserIsForgottenOrKeptForAReason() {
	var found []string
	for _, db := range []*bun.DB{s.store.global, s.store.shard} {
		var columns []string
		s.Require().NoError(db.NewRaw(`SELECT c.relname || '.' || a.attname FROM pg_attribute AS a
JOIN pg_class AS c ON c.oid = a.attrelid
WHERE (a.attname IN ('user_id', 'owner_user_id', 'owner_id', 'claimed_by', 'author_id', 'chat_person', 'member', 'starter', 'thread_key', 'from_address', 'address', 'recipient') OR c.relname = 'users' AND a.attname = 'id')
	AND NOT a.attisdropped AND c.relkind IN ('r', 'p') AND NOT c.relispartition
	AND c.relnamespace = current_schema()::regnamespace`).Scan(s.ctx, &columns))
		found = append(found, columns...)
	}
	slices.Sort(found)
	found = slices.Compact(found)

	for column, reason := range keptUserColumns {
		s.NotEmpty(reason, column)
		s.NotContains(forgottenUserColumns, column, "a column is forgotten or kept, not both")
	}
	listed := slices.Sorted(slices.Values(append(slices.Clone(forgottenUserColumns), slices.Collect(maps.Keys(keptUserColumns))...)))
	s.Equal(found, listed, "a column naming an end user goes in forgottenUserColumns or keptUserColumns")
}

// tasksOn counts a customer's scheduled tasks and runs on a deployment.
func (s *DataMoveSuite) tasksOn(store *Store, customerID string) (tasks, runs int) {
	s.Require().NoError(store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT (SELECT count(*) FROM scheduled_tasks WHERE customer_id = ?), (SELECT count(*) FROM scheduled_task_runs WHERE customer_id = ?)",
		customerID, customerID).Scan(&tasks, &runs))
	return tasks, runs
}

func (s *DataMoveSuite) TestAMoveFollowingAForgottenUserEndsWithNoneOfTheirTasks() {
	s.capture("acme")
	s.seedScheduledTask("st-before", "acme", ScheduledTaskActive)
	// Into the same app id, as a move between deployments is: a task's key names its customer.
	cursor := s.move("acme", "acme")
	s.seedScheduledTask("st-after", "acme", ScheduledTaskActive)
	_, err := s.source.ForgetUserTasks(s.ctx, "acme", "sam")
	s.Require().NoError(err)

	changes, _, err := s.source.Changes(s.ctx, "acme", cursor, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", changes))
	tasks, runs := s.tasksOn(s.destination, "acme")
	s.Zero(tasks)
	s.Zero(runs)

	every, _, err := s.source.Changes(s.ctx, "acme", 0, 100)
	s.Require().NoError(err)
	s.Require().NoError(s.destination.ApplyChanges(s.ctx, "acme", every), "a follower starting over replays the redacted changes")
	tasks, runs = s.tasksOn(s.destination, "acme")
	s.Zero(tasks)
	s.Zero(runs)
}

func (s *StoreSuite) TestForgettingAUserDropsTheMovesOfTheirMemories() {
	for _, move := range []GuestMemoryMove{
		{CustomerID: "acme", GuestID: "sam", UserID: "account"},
		{CustomerID: "acme", GuestID: "guest-2", UserID: "sam"},
		{CustomerID: "acme", GuestID: "guest-3", UserID: "someone-else"},
		{CustomerID: "other", GuestID: "sam", UserID: "account"},
	} {
		s.Require().NoError(s.store.GuestMemoryMoves.Queue(s.ctx, move))
	}

	_, err := s.store.ForgetUserSettings(s.ctx, "acme", "sam", "forgotten-sam", &AuditEntry{
		CustomerID: "acme", ResourceType: AuditEndUser, ResourceID: "forgotten-sam", Action: AuditUpdated, Source: AuditSourceCLI, ActorID: "ops",
	})
	s.Require().NoError(err)

	for _, kept := range []struct {
		customer, guest string
		pending         bool
	}{{"acme", "sam", false}, {"acme", "guest-2", false}, {"acme", "guest-3", true}, {"other", "sam", true}} {
		_, pending, err := s.store.GuestMemoryMoves.Pending(s.ctx, kept.customer, kept.guest)
		s.Require().NoError(err)
		s.Equal(kept.pending, pending, "%s/%s", kept.customer, kept.guest)
	}
}
