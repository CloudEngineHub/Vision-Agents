package bridgetasks

import (
	"context"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

const (
	// TypeStatus is the stable wire name for a status Meta reported for a WhatsApp message.
	TypeStatus tasks.TaskType = "channelbridge:status"
	// TypeResend is the stable wire name for sending a staff message to WhatsApp again after
	// Meta reported a temporary failure.
	TypeResend tasks.TaskType = "channelbridge:resend"

	// statusRetries covers a status that arrives before the send that got its wamid recorded
	// it: three more tries, StatusPendingWait apart, then it is dropped.
	statusRetries = 3
	// StatusPendingWait is how long a status of a wamid not recorded yet waits before it is
	// looked up again.
	StatusPendingWait = 20 * time.Second
)

// Status is one entry of value.statuses[] of a WhatsApp webhook
// (https://developers.facebook.com/documentation/business-messaging/whatsapp/webhooks/reference/messages/status).
type Status struct {
	CustomerID string `json:"customer_id"`
	WAMID      string `json:"wamid"`
	// Status is sent, delivered, read or failed.
	Status string `json:"status"`
	// At is when Meta says it happened, in Unix seconds.
	At int64 `json:"at"`
	// ErrorCode and ErrorTitle are the first of errors[] of a failed status.
	ErrorCode  int    `json:"error_code,omitempty"`
	ErrorTitle string `json:"error_title,omitempty"`
	// CallbackData is the biz_opaque_callback_data Meta echoes from the send, for a resend to
	// carry again.
	CallbackData string `json:"callback_data,omitempty"`
}

func (Status) TaskType() tasks.TaskType { return TypeStatus }
func (Status) Queue() tasks.Queue       { return tasks.QueueWebhooks }
func (Status) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (Status) TaskOptions() []tasks.Option {
	return []tasks.Option{tasks.WithMaxRetry(statusRetries)}
}

// Resend sends a staff message of a thread channel to WhatsApp again, as its Send-th send again.
type Resend struct {
	CustomerID    string `json:"customer_id"`
	ChannelID     string `json:"channel_id"`
	ChatMessageID string `json:"chat_message_id"`
	Send          int    `json:"send"`
	// CallbackData is the first send's biz_opaque_callback_data, sent again with the resend.
	CallbackData string `json:"callback_data,omitempty"`
}

func (Resend) TaskType() tasks.TaskType { return TypeResend }
func (Resend) Queue() tasks.Queue       { return tasks.QueueWebhooks }
func (Resend) Scope() tasks.Scope       { return tasks.ScopeGlobal }

// StatusApplier writes a WhatsApp status onto its Chat message (channelbridge.Bridge).
type StatusApplier interface {
	ApplyStatus(ctx context.Context, status Status) error
	Resend(ctx context.Context, resend Resend) error
}

// StatusHandler adapts StatusApplier to async.Handler[Status].
type StatusHandler struct {
	Applier StatusApplier
}

func (h *StatusHandler) Handle(ctx context.Context, task Status) error {
	return h.Applier.ApplyStatus(ctx, task)
}

// ResendHandler adapts StatusApplier to async.Handler[Resend].
type ResendHandler struct {
	Applier StatusApplier
}

func (h *ResendHandler) Handle(ctx context.Context, task Resend) error {
	return h.Applier.Resend(ctx, task)
}
