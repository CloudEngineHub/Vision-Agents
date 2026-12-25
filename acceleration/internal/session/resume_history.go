package session

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ResumeHistories reads the resume_history a customer's app and organization policies set.
type ResumeHistories interface {
	ResumeHistory(ctx context.Context, customerID string) store.ResumeHistory
}

// restoring is ctx with the session's resume_history applied to every conversation it
// reads back, and a thread channel's history cut at the boundary of its number's link
// (store.UserPhones.ThreadHistorySince). A session asking for nothing, on no thread, gets
// ctx as it was, and the default with it. The boundary that cannot be read refuses the session:
// it is the linked user's word on what they may be told.
//
// A thread session gets its replies back with their tool calls unless include_tools is set
// at some level or the session offers no tools (Manager.Create). Each message in a thread
// opens a new session, so without the calls the model reads its own earlier "I have
// scheduled your reminder" with no tool call before it, and copies that answer instead of
// calling the tool again.
func (m *Manager) restoring(ctx context.Context, spec Spec) (context.Context, error) {
	asked := spec.ResumeHistory
	tools := asked.Tools() || spec.Thread && asked.IncludeTools == nil
	var since time.Time
	if spec.Thread && m.options.Store != nil {
		var err error
		if since, _, err = m.options.Store.UserPhones.ThreadHistorySince(ctx, spec.CustomerID, spec.ConversationID); err != nil {
			return nil, err
		}
	}
	if asked == (store.ResumeHistory{}) && since.IsZero() && !tools {
		return ctx, nil
	}
	restore := persistent.Restore{MaxMessages: asked.MaxMessages, MaxRunes: asked.MaxCharacters, Since: since}
	if tools && m.options.Store != nil {
		restore.Recorded = recordedConversation{store: m.options.Store, customerID: spec.CustomerID, logger: m.logger,
			reader: store.SessionOwner{UserID: spec.Caller.UserID, CallerKind: string(spec.CallerKind)}, ownOnly: spec.Thread}
	}
	return persistent.WithRestore(ctx, restore), nil
}

// textOnly is history without the tool calls and results a restore replayed into it (roundsOf).
func textOnly(history []llm.Message) []llm.Message {
	return slices.DeleteFunc(slices.Clone(history), func(m llm.Message) bool {
		return m.Role == llm.ToolResult || len(m.ToolCalls) > 0 && m.Content == ""
	})
}

// recordedConversation is what a customer's sessions recorded about a conversation.
//
// A read that fails is logged and taken as nothing recorded: the transcript in Chat is
// still whole, so Postgres being unreachable costs the tool calls, not the conversation.
type recordedConversation struct {
	store      *store.Store
	customerID string
	logger     *slog.Logger
	// reader is the owner of the session this conversation is read for. A read for its own
	// sessions finds only the replies those sessions wrote.
	reader store.SessionOwner
	// ownOnly reads only the reader's own sessions, on any page. A thread is answered by the
	// router's own sessions, and a backend may open a session on it for one of its users, whose
	// tools run with that user's connections. Their results are not for the thread's next session.
	ownOnly bool
}

func (r recordedConversation) Rounds(ctx context.Context, cid string, turns []string, own bool) map[string][]llm.Message {
	var owner *store.SessionOwner
	if own || r.ownOnly {
		owner = &r.reader
	}
	replies, err := r.store.Responses.Replies(ctx, r.customerID, cid, turns, owner)
	if err != nil {
		r.logger.Warn("resuming a conversation without its tool calls", "conversation", cid, "error", err)
		return nil
	}
	rounds := make(map[string][]llm.Message, len(replies))
	for turn, reply := range replies {
		items := reply.Items
		if reply.Refused {
			items = withheldResults(items)
		}
		if replayed := roundsOf(items); len(replayed) > 0 {
			rounds[turn] = replayed
		}
	}
	return rounds
}

func (r recordedConversation) Opening(ctx context.Context, cid string) (string, time.Time) {
	var owner *store.SessionOwner
	if r.ownOnly {
		owner = &r.reader
	}
	opening, err := r.store.Responses.Opening(ctx, r.customerID, cid, owner)
	if err != nil {
		r.logger.Warn("resuming a conversation without its first message", "conversation", cid, "error", err)
		return "", time.Time{}
	}
	if opening.Refused {
		return agent.WithheldInput, opening.At
	}
	return opening.Said, opening.At
}

// withheldResults is a refused response's items with the tool results the prompt injection
// screen judged, those since its last answer, withheld as the live agent withheld them. A
// result keeps its place, because its call still needs an answer.
func withheldResults(items []store.AgentResponseItem) []store.AgentResponseItem {
	out := slices.Clone(items)
	for i := len(out) - 1; i >= 0 && out[i].Kind != store.ItemAnswer; i-- {
		if out[i].Kind == store.ItemToolResult {
			out[i].Text = agent.WithheldInput
		}
	}
	return out
}

// roundsOf are one response's tool calls as the model was given them: for each step it
// took, an assistant message asking for its calls, then each call's result. A step ends
// where the model spoke again, at an answer item.
//
// Only results are read, since a result names its call, tool and arguments: a call that
// never answered has nothing to pair with and is left out. A response with any result
// redacted under a retention setting is handed back as text alone, as it would be with its
// items gone, rather than as calls whose arguments and output were taken out. The model never
// saw the calls its inline subagents made, so they are left out.
func roundsOf(items []store.AgentResponseItem) []llm.Message {
	var out []llm.Message
	step := llm.Message{Role: llm.Assistant}
	var results []llm.Message
	finish := func() {
		if len(step.ToolCalls) > 0 {
			out = append(out, step)
			out = append(out, results...)
		}
		step, results = llm.Message{Role: llm.Assistant}, nil
	}
	for _, item := range items {
		switch item.Kind {
		case store.ItemAnswer:
			finish()
		case store.ItemToolResult:
			if inner, _ := item.Payload["parent_call_id"].(string); inner != "" {
				continue
			}
			if redacted, _ := item.Payload["redacted"].(bool); redacted {
				return nil
			}
			id, _ := item.Payload["call_id"].(string)
			if id == "" || item.ToolName == "" {
				continue
			}
			step.ToolCalls = append(step.ToolCalls, llm.ToolCall{ID: id, Name: item.ToolName, Arguments: argumentsOf(item.Payload["arguments"])})
			results = append(results, llm.Message{Role: llm.ToolResult, ToolCallID: id, Content: item.Text})
		}
	}
	finish()
	return out
}

// argumentsOf is a call's arguments as the model wrote them. They are recorded as the JSON
// text the model sent, which reads back as a string.
func argumentsOf(recorded any) string {
	switch arguments := recorded.(type) {
	case string:
		if arguments != "" {
			return arguments
		}
	case nil:
	default:
		if b, err := json.Marshal(arguments); err == nil {
			return string(b)
		}
	}
	return "{}"
}
