//go:build integration

package api

import (
	"bytes"
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// panickingBridge panics where a delivery to a thread first asks the bridge anything, as a nil
// dereference anywhere in a delivery would.
type panickingBridge struct{ ChannelBridge }

func (panickingBridge) Reachable(context.Context, store.ChannelThread, func(context.Context) ([]store.ConnectorBinding, error)) (bool, error) {
	panic("a delivery that could not go on")
}

// Unrecovered, the panic would end the test binary as it ends the router, and the run would be
// left running until Prune wrote it missed a day later.
func (s *ScheduledTasksSuite) TestARunByHandThatPanicsIsRecordedFailed() {
	ctx := context.Background()
	config := s.agentWithScheduling(nil)
	created := s.createTask(s.data.createUser(), taskRequest(config))
	task, err := s.store.ScheduledTasks.Get(ctx, s.customerID(), created.Id)
	s.Require().NoError(err)
	thread := store.ChannelThread{
		ChannelID: "thread-" + uuid.NewString(), CustomerID: task.CustomerID, ConnectorID: "telnyx",
		ProviderUnitID: "unit-1", ThreadKey: "+15550100", ConnectionID: "connection-1",
	}
	_, err = s.store.ChannelThreads.Link(ctx, &thread)
	s.Require().NoError(err)
	// The task's thread is its user's, so the delivery goes as far as the bridge, which it asks
	// before it reads the task's config.
	task.ChannelThread, task.ConfigID = thread.ChannelID, ""
	task.UserID = store.ChannelAuthorUserID(thread.CustomerID, thread.ConnectorID, thread.ProviderUnitID, thread.ThreadKey)
	now := time.Now().UTC()
	run := store.ScheduledTaskRun{
		TaskID: task.ID, CustomerID: task.CustomerID, ScheduledFor: now, Trigger: store.ScheduledTaskTriggerManual,
		Prompt: task.Instructions, State: store.ScheduledTaskRunRunning, Attempts: 1, StartedAt: &now,
	}
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(ctx, &run))
	var logged bytes.Buffer
	server := &Server{
		store: s.store, logger: slog.New(slog.NewJSONHandler(&logged, nil)),
		sessions: &session.Manager{}, channelBridge: panickingBridge{},
	}

	s.NotPanics(func() { server.deliverManualRun(ctx, task, run) })

	s.Contains(logged.String(), `"msg":"a scheduled task run by hand panicked"`)
	read, err := s.store.ScheduledTaskRuns.Get(ctx, task.CustomerID, task.ID, run.ID)
	s.Require().NoError(err)
	s.Equal(store.ScheduledTaskRunFailed, read.State)
	s.Require().NotNil(read.Error)
	s.Equal(scheduling.ReasonFailed, *read.Error)
}
