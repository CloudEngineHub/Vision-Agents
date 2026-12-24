package conversation

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
)

func TestAFailedTurnOwesItsPersonANotice(t *testing.T) {
	require.True(t, NoticeOwed("failed", errors.New("the provider is down")))
	require.True(t, NoticeOwed("failed", nil), "a failure read back from Stream keeps no error")
}

func TestOnlyAFailedTurnOwesANotice(t *testing.T) {
	for _, state := range []string{"completed", "cancelled", "interrupted", "thinking", ""} {
		require.False(t, NoticeOwed(state, errors.New("the provider is down")), state)
	}
}

// Asking again does not get past a refusal for money or of the prompt injection screen.
func TestARefusalAskingAgainDoesNotGetPastOwesNoNotice(t *testing.T) {
	require.False(t, NoticeOwed("failed", policy.Refusal(errcode.InsufficientCredits, false)))
	require.False(t, NoticeOwed("failed", fmt.Errorf("agent: %w", policy.Refusal(errcode.SpendLimitReached, false))))
	require.False(t, NoticeOwed("failed", fmt.Errorf("%w: instruction_override", policy.ErrPromptInjection)))
}

// A spend that could not be checked passes on its own, so asking again can work.
func TestASpendThatCouldNotBeCheckedOwesANotice(t *testing.T) {
	require.True(t, NoticeOwed("failed", policy.Refusal(errcode.SpendCheckUnavailable, false)))
	require.True(t, NoticeOwed("failed", policy.Refusal(errcode.InsufficientCredits, true)), "unchecked")
	require.True(t, NoticeOwed("failed", policy.ErrSpendCheckUnavailable))
}
