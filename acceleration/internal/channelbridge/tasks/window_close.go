package bridgetasks

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// TypeWindowClose is the stable wire name for the end of a thread's reply window.
const TypeWindowClose tasks.TaskType = "channelbridge:window_close"

// WindowClose runs when a thread channel's reply window, such as WhatsApp's 24 hours, ends, so
// the bridge announces it in the channel. It is scheduled after each message the person writes;
// the handler checks the window again, so one a later message moved is harmless.
type WindowClose struct {
	ChannelID string `json:"channel_id"`
}

func (WindowClose) TaskType() tasks.TaskType { return TypeWindowClose }
func (WindowClose) Queue() tasks.Queue       { return tasks.QueueWebhooks }
func (WindowClose) Scope() tasks.Scope       { return tasks.ScopeGlobal }

// WindowCloser announces a thread channel's closed window (channelbridge.Bridge.CloseWindow).
type WindowCloser interface {
	CloseWindow(ctx context.Context, channelID string) error
}

// WindowCloseHandler adapts WindowCloser to async.Handler[WindowClose].
type WindowCloseHandler struct {
	Closer WindowCloser
}

func (h *WindowCloseHandler) Handle(ctx context.Context, task WindowClose) error {
	return h.Closer.CloseWindow(ctx, task.ChannelID)
}
