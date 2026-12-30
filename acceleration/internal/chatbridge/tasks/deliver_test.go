package chatbridgetasks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

type failing struct{ err error }

func (f failing) HandleChatBridgeDelivery(context.Context, bridgetasks.Deliver) error { return f.err }

func retryOf(t *testing.T, err error) time.Duration {
	t.Helper()
	got := (&bridgetasks.DeliverHandler{Handler: failing{err}}).Handle(t.Context(), bridgetasks.Deliver{})
	require.Error(t, got)
	delay, ok := tasks.RetryDelayOf(got)
	require.True(t, ok, "every failure is retried after a set delay")
	return delay
}

// A failure that names no delay, a Meta or database outage, is tried again 5 minutes later, so 12
// retries outlast Chat's 30 minutes.
func TestAFailureIsTriedAgainFiveMinutesLater(t *testing.T) {
	require.Equal(t, 5*time.Minute, retryOf(t, errors.New("meta is down")))
}

// Catches a retry that is too short: asynq counts every retry, so a busy channel's 5 seconds would
// use up the task's 12 retries in a minute, before store.ChatBridgeGiveUpAfter drops and announces
// its event.
func TestAFailureThatAsksForLessIsStillTriedFiveMinutesLater(t *testing.T) {
	require.Equal(t, 5*time.Minute, retryOf(t, tasks.RetryAfter(errors.New("channel busy"), 5*time.Second)))
}

func TestAFailureThatAsksForMoreIsTriedAgainThen(t *testing.T) {
	require.Equal(t, time.Hour, retryOf(t, tasks.RetryAfter(errors.New("later"), time.Hour)))
}

func TestAFailureForGoodIsNotRetried(t *testing.T) {
	err := tasks.SkipRetry(errors.New("bad request"))

	got := (&bridgetasks.DeliverHandler{Handler: failing{err}}).Handle(t.Context(), bridgetasks.Deliver{})

	require.True(t, tasks.IsSkipRetry(got))
}
