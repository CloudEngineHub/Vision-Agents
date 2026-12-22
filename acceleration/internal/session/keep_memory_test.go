package session

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
)

func TestKeepMemoryGivesASpecTheMemoryItsConversationIsKeptUnder(t *testing.T) {
	var spec Spec
	spec.KeepMemory(MemorySpec{UserID: "alice", AppID: "shop", Filter: map[string]string{"company": "acme"}})

	require.Equal(t, MemorySpec{UserID: "alice", AppID: "shop", Filter: map[string]string{"company": "acme"}}, spec.Memory)
	require.Equal(t, memory.Scope{UserID: "alice", AppID: "shop", Extra: map[string]string{"company": "acme"}}, spec.conversationScope())
}

// One whose user id holds "*" goes on without memory, so Create neither checks nor opens it,
// and its conversation is still opened under the scope it was asked for.
func TestKeepMemoryLeavesAWildcardUserOutOfTheMemoryItRunsWith(t *testing.T) {
	var spec Spec
	spec.KeepMemory(MemorySpec{UserID: "ali*ce", AppID: "shop"})

	require.Empty(t, spec.Memory.UserID)
	require.Equal(t, memory.Scope{UserID: "ali*ce", AppID: "shop"}, spec.conversationScope())
}
