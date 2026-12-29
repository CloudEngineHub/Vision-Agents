// Package mainttasks defines periodic maintenance tasks (pruning, redaction, telephony/DLC/sandbox sweepers).
package mainttasks

import (
	"context"
	"fmt"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

const (
	TypePruneDataChanges         tasks.TaskType = "maintenance:prune_data_changes"
	TypePruneScheduledTasks      tasks.TaskType = "maintenance:prune_scheduled_tasks"
	TypePruneConversationsShard  tasks.TaskType = "maintenance:prune_conversations_shard"
	TypePruneConversationsGlobal tasks.TaskType = "maintenance:prune_conversations_global"
	TypePrunePlaygroundSessions  tasks.TaskType = "maintenance:prune_playground_sessions"
	TypeSyncChatRetention        tasks.TaskType = "maintenance:sync_chat_retention"
	TypeRedactToolOutput         tasks.TaskType = "maintenance:redact_tool_output"
	TypeSweepPhone               tasks.TaskType = "maintenance:sweep_phone"
	TypeSweepPhoneOrders         tasks.TaskType = "maintenance:sweep_phone_orders"
	TypeSweepCallLegs            tasks.TaskType = "maintenance:sweep_call_legs"
	TypeHealOpenLegs             tasks.TaskType = "maintenance:heal_open_legs"
	TypePollDLC                  tasks.TaskType = "maintenance:poll_dlc"
	TypeSweepDaytonaSecrets      tasks.TaskType = "maintenance:sweep_daytona_secrets"
	TypeDrainLegacyChatInbound   tasks.TaskType = "maintenance:drain_legacy_chat_inbound"

	maintenanceTimeout = 5 * time.Minute
	maintenanceRetries = 1
)

// PruneDataChanges removes expired rows from the data-change log.
type PruneDataChanges struct{}

func (PruneDataChanges) TaskType() tasks.TaskType { return TypePruneDataChanges }
func (PruneDataChanges) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PruneDataChanges) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (PruneDataChanges) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// PruneScheduledTasks removes completed/expired scheduled tasks past retention.
type PruneScheduledTasks struct{}

func (PruneScheduledTasks) TaskType() tasks.TaskType { return TypePruneScheduledTasks }
func (PruneScheduledTasks) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PruneScheduledTasks) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (PruneScheduledTasks) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// PruneConversationsShard removes expired sessions, documents, calls, recordings, and requests
// past each app's effective conversation_retention on this shard.
type PruneConversationsShard struct{}

func (PruneConversationsShard) TaskType() tasks.TaskType { return TypePruneConversationsShard }
func (PruneConversationsShard) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PruneConversationsShard) Scope() tasks.Scope       { return tasks.ScopeShard }
func (PruneConversationsShard) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// PruneConversationsGlobal removes expired closed episodes and inactive channel threads past
// each app's effective conversation_retention in the global database.
type PruneConversationsGlobal struct{}

func (PruneConversationsGlobal) TaskType() tasks.TaskType { return TypePruneConversationsGlobal }
func (PruneConversationsGlobal) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PruneConversationsGlobal) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (PruneConversationsGlobal) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// PrunePlaygroundSessions removes unowned playground sessions and their router-created
// Stream Chat channels after 24 hours of inactivity.
type PrunePlaygroundSessions struct{}

func (PrunePlaygroundSessions) TaskType() tasks.TaskType { return TypePrunePlaygroundSessions }
func (PrunePlaygroundSessions) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PrunePlaygroundSessions) Scope() tasks.Scope       { return tasks.ScopeShard }
func (PrunePlaygroundSessions) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// SyncChatRetention reconciles Stream Chat's inactive-channels-by-type rule for channel type
// "agent" against each app's effective conversation_retention policy.
type SyncChatRetention struct{}

func (SyncChatRetention) TaskType() tasks.TaskType { return TypeSyncChatRetention }
func (SyncChatRetention) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SyncChatRetention) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (SyncChatRetention) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// RedactToolOutput redacts expired tool outputs on this shard according to retention rules.
// response_items is a shard table, so this task runs once per shard every 10 minutes.
type RedactToolOutput struct{}

func (RedactToolOutput) TaskType() tasks.TaskType { return TypeRedactToolOutput }
func (RedactToolOutput) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (RedactToolOutput) Scope() tasks.Scope       { return tasks.ScopeShard }
func (RedactToolOutput) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// SweepPhone sweeps stale call trunks, unanswered call bridges, and expired status URL tokens
// on this shard (all shard-scoped tables).
type SweepPhone struct{}

func (SweepPhone) TaskType() tasks.TaskType { return TypeSweepPhone }
func (SweepPhone) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SweepPhone) Scope() tasks.Scope       { return tasks.ScopeShard }
func (SweepPhone) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// SweepPhoneOrders settles unrecorded phone number purchase/release orders in the global DB.
type SweepPhoneOrders struct{}

func (SweepPhoneOrders) TaskType() tasks.TaskType { return TypeSweepPhoneOrders }
func (SweepPhoneOrders) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SweepPhoneOrders) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (SweepPhoneOrders) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// SweepCallLegs sweeps call legs that never reported their end on this shard.
type SweepCallLegs struct{}

func (SweepCallLegs) TaskType() tasks.TaskType { return TypeSweepCallLegs }
func (SweepCallLegs) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SweepCallLegs) Scope() tasks.Scope       { return tasks.ScopeShard }
func (SweepCallLegs) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// HealOpenLegs reconciles this shard's open call leg counts against active legs.
type HealOpenLegs struct{}

func (HealOpenLegs) TaskType() tasks.TaskType { return TypeHealOpenLegs }
func (HealOpenLegs) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (HealOpenLegs) Scope() tasks.Scope       { return tasks.ScopeShard }
func (HealOpenLegs) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(2 * time.Minute),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// PollDLC polls 10DLC vendors for campaign status updates whose webhook was missed.
type PollDLC struct{}

func (PollDLC) TaskType() tasks.TaskType { return TypePollDLC }
func (PollDLC) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (PollDLC) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (PollDLC) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(maintenanceTimeout),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// SweepDaytonaSecrets deletes orphaned Daytona sandbox secrets whose session has ended.
type SweepDaytonaSecrets struct{}

func (SweepDaytonaSecrets) TaskType() tasks.TaskType { return TypeSweepDaytonaSecrets }
func (SweepDaytonaSecrets) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SweepDaytonaSecrets) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (SweepDaytonaSecrets) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(10 * time.Minute),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// DrainLegacyChatInbound drains any rows left in the legacy chat_inbound Postgres table
// (written by older pods before a rolling deploy) into the shared async events queue.
type DrainLegacyChatInbound struct{}

func (DrainLegacyChatInbound) TaskType() tasks.TaskType { return TypeDrainLegacyChatInbound }
func (DrainLegacyChatInbound) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (DrainLegacyChatInbound) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (DrainLegacyChatInbound) TaskOptions() []tasks.Option {
	return []tasks.Option{
		tasks.WithTimeout(2 * time.Minute),
		tasks.WithMaxRetry(maintenanceRetries),
	}
}

// Deps supplies maintenance callbacks and optional periodic intervals wired from the router.
type Deps struct {
	PruneDataChanges              func(ctx context.Context) error
	PruneScheduledTasks           func(ctx context.Context) error
	PruneConversationsShard       func(ctx context.Context) error
	PruneConversationsShardEvery  time.Duration
	PruneConversationsGlobal      func(ctx context.Context) error
	PruneConversationsGlobalEvery time.Duration
	PrunePlaygroundSessions       func(ctx context.Context) error
	SyncChatRetention             func(ctx context.Context) error
	SyncChatRetentionEvery        time.Duration
	RedactToolOutput              func(ctx context.Context) error
	RedactToolEvery               time.Duration

	SweepPhone             func(ctx context.Context) error
	SweepPhoneEvery        time.Duration
	SweepPhoneOrders       func(ctx context.Context) error
	SweepCallLegs          func(ctx context.Context) error
	SweepCallLegsEvery     time.Duration
	HealOpenLegs           func(ctx context.Context) error
	HealOpenLegsEvery      time.Duration
	PollDLC                func(ctx context.Context) error
	PollDLCEvery           time.Duration
	SweepDaytona           func(ctx context.Context) error
	SweepDaytonaEvery      time.Duration
	DrainLegacyChatInbound func(ctx context.Context) error
}

func everySpec(d time.Duration, fallback string) string {
	if d > 0 {
		return fmt.Sprintf("@every %s", d)
	}
	return fallback
}

// Register binds maintenance tasks and their periodic schedules to reg.
func Register(reg *tasks.Registry, deps Deps) {
	if deps.PruneDataChanges != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PruneDataChanges) error {
			return deps.PruneDataChanges(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, "@hourly", PruneDataChanges{})
	}
	if deps.PruneScheduledTasks != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PruneScheduledTasks) error {
			return deps.PruneScheduledTasks(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, "@hourly", PruneScheduledTasks{})
	}
	if deps.PruneConversationsShard != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PruneConversationsShard) error {
			return deps.PruneConversationsShard(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.PruneConversationsShardEvery, "@hourly"), PruneConversationsShard{})
	}
	if deps.PruneConversationsGlobal != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PruneConversationsGlobal) error {
			return deps.PruneConversationsGlobal(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.PruneConversationsGlobalEvery, "@hourly"), PruneConversationsGlobal{})
	}
	if deps.PrunePlaygroundSessions != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PrunePlaygroundSessions) error {
			return deps.PrunePlaygroundSessions(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, "@hourly", PrunePlaygroundSessions{})
	}
	if deps.SyncChatRetention != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ SyncChatRetention) error {
			return deps.SyncChatRetention(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.SyncChatRetentionEvery, "@hourly"), SyncChatRetention{})
	}
	if deps.RedactToolOutput != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ RedactToolOutput) error {
			return deps.RedactToolOutput(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.RedactToolEvery, "@every 10m"), RedactToolOutput{})
	}
	if deps.SweepPhone != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ SweepPhone) error {
			return deps.SweepPhone(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.SweepPhoneEvery, "@every 10m"), SweepPhone{})
	}
	if deps.SweepPhoneOrders != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ SweepPhoneOrders) error {
			return deps.SweepPhoneOrders(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.SweepPhoneEvery, "@every 10m"), SweepPhoneOrders{})
	}
	if deps.SweepCallLegs != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ SweepCallLegs) error {
			return deps.SweepCallLegs(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.SweepCallLegsEvery, "@every 10m"), SweepCallLegs{})
	}
	if deps.HealOpenLegs != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ HealOpenLegs) error {
			return deps.HealOpenLegs(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.HealOpenLegsEvery, "@every 1m"), HealOpenLegs{})
	}
	if deps.PollDLC != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ PollDLC) error {
			return deps.PollDLC(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.PollDLCEvery, "@every 15m"), PollDLC{})
	}
	if deps.SweepDaytona != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ SweepDaytonaSecrets) error {
			return deps.SweepDaytona(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, everySpec(deps.SweepDaytonaEvery, "@hourly"), SweepDaytonaSecrets{})
	}
	if deps.DrainLegacyChatInbound != nil {
		tasks.RegisterFunc(reg, func(ctx context.Context, _ DrainLegacyChatInbound) error {
			return deps.DrainLegacyChatInbound(ctx)
		})
		_ = tasks.RegisterPeriodic(reg, "@every 1m", DrainLegacyChatInbound{})
	}
}
