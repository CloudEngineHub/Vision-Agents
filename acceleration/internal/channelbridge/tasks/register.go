package bridgetasks

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// Deps supplies the handler dependencies for channelbridge tasks.
type Deps struct {
	Sender ReplySender
	// Statuses writes WhatsApp statuses onto their Chat messages (Status, Resend).
	Statuses StatusApplier
	// Windows announces a thread's closed reply window (WindowClose).
	Windows WindowCloser
}

// Register binds channelbridge tasks to reg.
func Register(reg *tasks.Registry, deps Deps) {
	if deps.Sender != nil {
		tasks.Register(reg, &SendReplyHandler{Sender: deps.Sender})
	}
	if deps.Statuses != nil {
		tasks.Register(reg, &StatusHandler{Applier: deps.Statuses})
		tasks.Register(reg, &ResendHandler{Applier: deps.Statuses})
	}
	if deps.Windows != nil {
		tasks.Register(reg, &WindowCloseHandler{Closer: deps.Windows})
	}
}
