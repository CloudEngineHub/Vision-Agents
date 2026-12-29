package conversation

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// MarshalJSON writes a message's connector authorizations as connector_authorization
// attachments after its tool_calling ones, the same attachment a Chat channel's copy of the
// message carries.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	attachments := make([]any, 0, len(m.Tools)+len(m.ConnectorAuthorizations))
	for _, tool := range m.Tools {
		attachments = append(attachments, tool)
	}
	for _, authorization := range m.ConnectorAuthorizations {
		attachments = append(attachments, authorization)
	}
	return json.Marshal(struct {
		plain
		Attachments []any `json:"attachments"`
	}{plain(m), attachments})
}

// BeginFollowUp records a reply nobody wrote a message for, such as the one that carries on
// once the login a reply asked for is made. text is what the model is told instead, which
// the conversation never shows. The id is the caller's own, chosen so that a follow-up
// delivered twice (a worker that died mid-delivery and was replaced) is answered Duplicate
// and started once: the ledger holds it in this process, and after a restart commandsIn
// rebuilds it from the reply Stream holds. writer is the Stream user whose message it answers
// in a channel of a type an agent config answers in (agent.WriterOf), empty otherwise.
func (c *Conversation) BeginFollowUp(id, text, writer string) (CommandReceipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active {
		return CommandReceipt{}, stack.Wrap(errors.New("conversation is not open"))
	}
	if !validCommandID.MatchString(id) {
		return CommandReceipt{}, stack.Wrap(errors.New("invalid follow-up ID"))
	}
	if previous, ok := c.data.Commands[id]; ok {
		receipt := previous.CommandReceipt
		receipt.Duplicate = true
		return receipt, nil
	}
	if c.data.Current != nil && c.data.Current.FinishedAt == nil {
		return CommandReceipt{}, stack.Wrap(ErrResponseRunning)
	}
	now := time.Now().UTC()
	question := ""
	if c.data.Current != nil {
		question = c.data.Current.QuestionID
	}
	a := Message{ID: uuid.NewString(), CommandID: id, Role: "assistant", TextLayout: 1, QuestionID: question, State: "thinking", StartedAt: now, StateStartedAt: now, Tools: []Tool{}}
	receipt := CommandReceipt{CommandID: id, AssistantMessageID: a.ID, State: a.State}
	if c.data.Commands == nil {
		c.data.Commands = map[string]commandRecord{}
	}
	c.data.Commands[id] = commandRecord{CommandReceipt: receipt, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(text))), Initiator: c.data.Owner, Writer: writer}
	c.data.Current = &a
	c.reasoning = liveReasoning{}
	c.data.Pending = append(c.data.Pending, operation{Message: a, Create: true})
	c.publish(a)
	return receipt, nil
}

// AbandonFollowUp cancels a follow-up whose turn never started and forgets its id, so the
// same follow-up delivered again starts rather than being answered Duplicate with nothing
// run for it.
func (c *Conversation) AbandonFollowUp(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.data.Current; m != nil && m.CommandID == id {
		c.finish("cancelled")
	}
	delete(c.data.Commands, id)
}

// FollowUpReply is how the reply to the follow-up under id stands: its state and, once it
// has finished, what it said. known is false for an id the conversation does not hold.
func (c *Conversation) FollowUpReply(id string) (state, text string, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, known := c.data.Commands[id]
	return record.State, record.Reply, known
}

// FollowUpFailure is the error the reply to the follow-up under id failed on, as the
// agent.Error that ended it carried. It is nil for a reply that has not failed. Of one that failed
// before the conversation was opened again, only a refusal for money is read back (commandsIn), as
// its kind alone.
func (c *Conversation) FollowUpFailure(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Commands[id].Failure
}

// FollowUpFinished is the reply to the follow-up under id as OnFinishedReply tells it, with
// its files, for a follow-up delivered again to send rather than run twice. One the
// conversation does not hold has no message id, text or files.
func (c *Conversation) FollowUpFinished(id string) FinishedReply {
	c.mu.Lock()
	defer c.mu.Unlock()
	record := c.data.Commands[id]
	return FinishedReply{Customer: c.data.Customer, CID: c.data.CID, MessageID: record.AssistantMessageID, CommandID: id,
		Text: record.Reply, Files: append([]sandbox.Attachment(nil), record.Files...)}
}

// TemplateReply is the reply a WhatsApp template is sent for, as MaySendTemplate let it send one.
type TemplateReply struct {
	message, command string
}

// MarkTemplateSent records that reply sent its person a WhatsApp template, so a scheduled delivery
// can tell that its turn reached them (FollowUpSentTemplate). The mark goes on the reply's command
// even when an error has ended the reply, because the template can still be on its way and Meta
// may take it. The reply's message is marked too while it is the one in memory, and written to
// Stream before this returns, so a retry after the router stopped mid-turn reads it back.
func (c *Conversation) MarkTemplateSent(reply TemplateReply) {
	c.mu.Lock()
	written := false
	if m := c.data.Current; m != nil && m.ID == reply.message {
		m.templateSent = true
		c.save()
		written = true
	}
	if record, ok := c.data.Commands[reply.command]; ok {
		record.TemplateSent = true
		c.data.Commands[reply.command] = record
	}
	c.mu.Unlock()
	// A write that fails stays queued for the next flush. Until it lands, Stream holds the mark of
	// MarkTemplateUnconfirmed, so a retry sends no second template either way.
	if written {
		c.flush()
	}
}

// MarkTemplateUnconfirmed records that reply is about to send its person a WhatsApp template, and
// returns once the reply's message in Stream holds the mark. Meta bills a template even when its
// answer never reaches the router, so the mark has to survive a router that stops mid-send. A
// scheduled delivery that is tried again reads it back (FollowUpTemplateUnconfirmed) and runs no
// second turn. If Stream does not take the write, the mark is removed and an error returned, and
// the caller must not send the template. While the mark stands the reply sends no other template.
func (c *Conversation) MarkTemplateUnconfirmed(reply TemplateReply) error {
	c.mu.Lock()
	m := c.data.Current
	if c.stopping || m == nil || m.ID != reply.message {
		c.mu.Unlock()
		return stack.Wrap(errors.New("conversation: the template send was not marked, because the reply it belongs to has ended or the conversation is stopping"))
	}
	m.templateTried, m.templateUnconfirmed = true, true
	if record, ok := c.data.Commands[reply.command]; ok {
		record.TemplateUnconfirmed = true
		c.data.Commands[reply.command] = record
	}
	c.save()
	c.mu.Unlock()
	stored := c.flush()
	c.mu.Lock()
	stored = stored && !c.lost[reply.message]
	c.mu.Unlock()
	if !stored {
		c.MarkTemplateNotSent(reply)
		return stack.Wrap(errors.New("conversation: Stream did not save the mark, so the template was not sent"))
	}
	return nil
}

// MarkTemplateNotSent takes back the mark of MarkTemplateUnconfirmed when the template did not go
// out, because Meta refused it or the send stopped before its request, so the reply may send another.
func (c *Conversation) MarkTemplateNotSent(reply TemplateReply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.data.Current; m != nil && m.ID == reply.message {
		m.templateUnconfirmed = false
		c.save()
	}
	if record, ok := c.data.Commands[reply.command]; ok {
		record.TemplateUnconfirmed = false
		c.data.Commands[reply.command] = record
	}
}

// MaySendTemplate returns the reply being written when it may send its person a WhatsApp template.
// It may when it has sent none (MarkTemplateSent) and none may have gone out
// (MarkTemplateUnconfirmed). A reply that has ended may not, because its turn can still run tools
// after an error ended it. A new turn starts a new reply, which may send one again.
func (c *Conversation) MaySendTemplate() (TemplateReply, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.data.Current
	if m == nil || m.FinishedAt != nil || m.templateSent || m.templateUnconfirmed {
		return TemplateReply{}, false
	}
	return TemplateReply{message: m.ID, command: m.CommandID}, true
}

// FollowUpSentTemplate is whether the turn of the follow-up under id sent its person a WhatsApp
// template (MarkTemplateSent). A conversation opened again reads it back from the reply's message.
// The mark can be missing after a reopen when its write to Stream failed, or when it was made after
// the next reply began. FollowUpTemplateUnconfirmed still reports the send then.
func (c *Conversation) FollowUpSentTemplate(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Commands[id].TemplateSent
}

// FollowUpTemplateUnconfirmed is whether the turn of the follow-up under id started a WhatsApp
// template send that Meta did not refuse (MarkTemplateUnconfirmed). Meta may have sent and billed
// that template, so the follow-up's turn must not run again. A conversation opened again reads it
// back from the reply's message.
func (c *Conversation) FollowUpTemplateUnconfirmed(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Commands[id].TemplateUnconfirmed
}

// rememberAsked keeps a finished reply that asked for a login, to mark it once the login is
// made. Only the latest few are kept: an older button is one nobody is waiting on.
func (c *Conversation) rememberAsked(m Message) {
	if len(m.ConnectorAuthorizations) == 0 {
		return
	}
	m.ConnectorAuthorizations = append([]ConnectorAuthorization{}, m.ConnectorAuthorizations...)
	c.asked = append(c.asked, m)
	if len(c.asked) > maxAsked {
		c.asked = c.asked[len(c.asked)-maxAsked:]
	}
}

const maxAsked = 10
