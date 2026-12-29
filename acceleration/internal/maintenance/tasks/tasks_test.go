package mainttasks_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/maintenance/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

func TestMaintenanceTasksScopesAndSchedules(t *testing.T) {
	tr := taskstest.New(t)
	var ran []string
	record := func(name string) func(context.Context) error {
		return func(context.Context) error {
			ran = append(ran, name)
			return nil
		}
	}

	mainttasks.Register(tr.Registry(), mainttasks.Deps{
		PruneDataChanges:         record("prune_data"),
		PruneScheduledTasks:      record("prune_sched"),
		PruneConversationsShard:  record("prune_conv_shard"),
		PruneConversationsGlobal: record("prune_conv_global"),
		PrunePlaygroundSessions:  record("prune_playground"),
		SyncChatRetention:        record("sync_chat_retention"),
		RedactToolOutput:         record("redact"),
		SweepPhone:               record("phone"),
		SweepPhoneOrders:         record("phone_orders"),
		SweepCallLegs:            record("legs"),
		HealOpenLegs:             record("heal"),
		PollDLC:                  record("dlc"),
		SweepDaytona:             record("daytona"),
		DrainLegacyChatInbound:   record("legacy_chat"),
	})

	// Pin scopes and default schedules so shard tables are never swept globally.
	want := map[tasks.TaskType]struct {
		scope tasks.Scope
		spec  string
	}{
		mainttasks.TypePruneDataChanges:         {tasks.ScopeGlobal, "@hourly"},
		mainttasks.TypePruneScheduledTasks:      {tasks.ScopeGlobal, "@hourly"},
		mainttasks.TypePruneConversationsShard:  {tasks.ScopeShard, "@hourly"},
		mainttasks.TypePruneConversationsGlobal: {tasks.ScopeGlobal, "@hourly"},
		mainttasks.TypePrunePlaygroundSessions:  {tasks.ScopeShard, "@hourly"},
		mainttasks.TypeSyncChatRetention:        {tasks.ScopeGlobal, "@hourly"},
		mainttasks.TypeRedactToolOutput:         {tasks.ScopeShard, "@every 10m"},
		mainttasks.TypeSweepPhone:               {tasks.ScopeShard, "@every 10m"},
		mainttasks.TypeSweepPhoneOrders:         {tasks.ScopeGlobal, "@every 10m"},
		mainttasks.TypeSweepCallLegs:            {tasks.ScopeShard, "@every 10m"},
		mainttasks.TypeHealOpenLegs:             {tasks.ScopeShard, "@every 1m"},
		mainttasks.TypePollDLC:                  {tasks.ScopeGlobal, "@every 15m"},
		mainttasks.TypeSweepDaytonaSecrets:      {tasks.ScopeGlobal, "@hourly"},
		mainttasks.TypeDrainLegacyChatInbound:   {tasks.ScopeGlobal, "@every 1m"},
	}

	periodics := tr.Registry().Periodics("")
	require.Len(t, periodics, len(want))
	for _, p := range periodics {
		exp, ok := want[p.TaskType]
		require.True(t, ok, "unexpected periodic %s", p.TaskType)
		assert.Equal(t, exp.scope, p.Scope, "scope mismatch for %s", p.TaskType)
		assert.Equal(t, exp.spec, p.Spec, "schedule mismatch for %s", p.TaskType)
	}

	_, err := tasks.Enqueue(context.Background(), tr, mainttasks.RedactToolOutput{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.SweepPhone{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.SweepPhoneOrders{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.DrainLegacyChatInbound{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.PruneConversationsShard{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.PruneConversationsGlobal{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.PrunePlaygroundSessions{})
	require.NoError(t, err)
	_, err = tasks.Enqueue(context.Background(), tr, mainttasks.SyncChatRetention{})
	require.NoError(t, err)
	assert.Equal(t, []string{"redact", "phone", "phone_orders", "legacy_chat", "prune_conv_shard", "prune_conv_global", "prune_playground", "sync_chat_retention"}, ran)
}
