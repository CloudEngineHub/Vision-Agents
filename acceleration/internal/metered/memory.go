package metered

import (
	"context"
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// The models a memory row is recorded as, each priced on its own.
const (
	// MemorySearch is a recall.
	MemorySearch = "search"
	// MemoryAdd is an exchange handed over to be learned from.
	MemoryAdd = "add"
	// MemoryForget is a session's, some of its turns' or a user's memories deleted.
	MemoryForget = "forget"
	// MemoryList is a page of a user's or a session's memories read.
	MemoryList = "list"
)

// memoryFailed is the error code of a memory call that failed.
const memoryFailed = "memory_failed"

// Memory holds the memory backend. A Store comes only from For, which needs an owner, so
// nothing is recalled or remembered that nobody is charged for.
type Memory struct {
	backend  memory.Backend
	recorder *routing.Recorder
	baas     BAAs
}

// NewMemory meters a backend, recording through recorder as memory rows. A nil recorder
// records nothing.
func NewMemory(backend memory.Backend, recorder *routing.Recorder) *Memory {
	if recorder != nil {
		recorder = recorder.For(routing.Memory)
	}
	return &Memory{backend: backend, recorder: recorder}
}

// WithBAAs keeps what needs a business associate agreement from being recalled or remembered
// under baas. It is set before the first call.
func (m *Memory) WithBAAs(baas BAAs) *Memory {
	m.baas = baas
	return m
}

// Covered refuses owner's work memory when it needs a business associate agreement the
// backend's vendor has not signed.
func (m *Memory) Covered(ctx context.Context, owner routing.Owner) error {
	return m.baas.refuse(ctx, owner, "memory", m.backend.Provider(), false)
}

// For is the memory store as owner uses it: every call is a row of owner's.
func (m *Memory) For(owner routing.Owner) OwnedMemory {
	return OwnedMemory{memory: m, owner: owner}
}

// Close closes the backend.
func (m *Memory) Close() error { return m.backend.Close() }

func (m *Memory) meter(owner routing.Owner, model string) routing.Meter {
	return routing.Meter{
		Recorder: m.recorder,
		Config:   routing.ProviderConfig{Provider: m.backend.Provider(), Model: model},
		Owner:    owner,
		Code:     func(error) string { return memoryFailed },
		Estimate: pricing.Quantities{pricing.Requests: 1},
	}
}

// OwnedMemory is a memory.Store for one owner. Each call is a routing.Call: one row, a search
// for a recall, an add for an exchange remembered, a forget for a deletion, with the requests
// the provider was asked.
type OwnedMemory struct {
	memory *Memory
	owner  routing.Owner
}

var _ memory.Store = OwnedMemory{}

// Recall asks what is known.
func (o OwnedMemory) Recall(ctx context.Context, query memory.Query) ([]memory.Memory, error) {
	if err := o.memory.Covered(ctx, o.owner); err != nil {
		return nil, err
	}
	recalled, err := routing.Call(ctx, o.memory.meter(o.owner, MemorySearch), func(ctx context.Context) (memory.Recalled, error) {
		return o.memory.backend.Recall(ctx, query)
	})
	return recalled.Memories, err
}

// Remember hands an exchange over. One with nothing said in it asks the provider nothing.
func (o OwnedMemory) Remember(ctx context.Context, scope memory.Scope, messages []llm.Message) error {
	if !slices.ContainsFunc(messages, func(said llm.Message) bool { return said.Content != "" }) {
		return nil
	}
	if err := o.memory.Covered(ctx, o.owner); err != nil {
		return err
	}
	_, err := routing.Call(ctx, o.memory.meter(o.owner, MemoryAdd), func(ctx context.Context) (memory.Billed, error) {
		return o.memory.backend.Remember(ctx, scope, messages)
	})
	return err
}

// List reads a page of a user's or a session's memories.
func (o OwnedMemory) List(ctx context.Context, appID string, of memory.Of, page memory.Page) (memory.Listed, error) {
	return routing.Call(ctx, o.memory.meter(o.owner, MemoryList), func(ctx context.Context) (memory.Listed, error) {
		return o.memory.backend.List(ctx, appID, of, page)
	})
}

// Truncate deletes everything known about one user of one app, and says how many memories it
// deleted.
func (o OwnedMemory) Truncate(ctx context.Context, appID, userID string) (int, error) {
	forgot, err := routing.Call(ctx, o.memory.meter(o.owner, MemoryForget), func(ctx context.Context) (memory.Forgot, error) {
		return o.memory.backend.Truncate(ctx, appID, userID)
	})
	return forgot.Deleted, err
}

// ForgetRun deletes what one session of one app learned, and says how many memories it deleted.
func (o OwnedMemory) ForgetRun(ctx context.Context, appID, runID string) (int, error) {
	forgot, err := routing.Call(ctx, o.memory.meter(o.owner, MemoryForget), func(ctx context.Context) (memory.Forgot, error) {
		return o.memory.backend.ForgetRun(ctx, appID, runID)
	})
	return forgot.Deleted, err
}

// ForgetTurns deletes what some turns of one session of one app taught the store.
func (o OwnedMemory) ForgetTurns(ctx context.Context, appID, runID string, turnIDs []string) error {
	if len(turnIDs) == 0 {
		return nil
	}
	_, err := routing.Call(ctx, o.memory.meter(o.owner, MemoryForget), func(ctx context.Context) (memory.Billed, error) {
		return o.memory.backend.ForgetTurns(ctx, appID, runID, turnIDs)
	})
	return err
}

// MoveUser runs a pass of filing what is known about one user of one app under another. It is
// recorded as an add, billed per memory copied; a pass that copied nothing records no row.
func (o OwnedMemory) MoveUser(ctx context.Context, appID, fromUserID, toUserID string, held func(context.Context) error) (memory.Moved, error) {
	meter := o.memory.meter(o.owner, MemoryAdd)
	meter.Omit = func(used pricing.Quantities) bool { return used[pricing.Requests] == 0 }
	return routing.Call(ctx, meter, func(ctx context.Context) (memory.Moved, error) {
		return o.memory.backend.MoveUser(ctx, appID, fromUserID, toUserID, held)
	})
}

// DeleteMemories deletes memories of one app by id.
func (o OwnedMemory) DeleteMemories(ctx context.Context, appID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := routing.Call(ctx, o.memory.meter(o.owner, MemoryForget), func(ctx context.Context) (memory.Billed, error) {
		return o.memory.backend.DeleteMemories(ctx, appID, ids)
	})
	return err
}

// Provider is the backend's name.
func (o OwnedMemory) Provider() string { return o.memory.backend.Provider() }

// Close releases nothing: the backend is the process's, and closes with it.
func (o OwnedMemory) Close() error { return nil }
