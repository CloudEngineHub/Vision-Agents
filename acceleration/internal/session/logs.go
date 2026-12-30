package session

import (
	"context"
	"errors"
	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"log/slog"
	"strings"
	"sync"
	"time"
)

type logRecorder struct {
	queue     chan store.AgentLog
	done      chan struct{}
	started   sync.Once
	once      sync.Once
	mu        sync.RWMutex
	closed    bool
	writerCtx context.Context
	cancel    context.CancelFunc
	store     *store.Store
	logger    *slog.Logger
}

func newLogRecorder(db *store.Store, logger *slog.Logger) *logRecorder {
	writerCtx, cancelWriter := context.WithCancel(context.Background())
	return &logRecorder{writerCtx: writerCtx, cancel: cancelWriter, queue: make(chan store.AgentLog, 1024), done: make(chan struct{}), store: db, logger: logger}
}

// start runs the writer that drains the queue into Postgres until close. It runs once however
// often it is called, so a second Start does not close done twice.
func (r *logRecorder) start() {
	r.started.Do(r.write)
}

func (r *logRecorder) write() {
	go func() {
		defer close(r.done)
		for entry := range r.queue {
			if r.writerCtx.Err() != nil {
				r.store.LogDrops.Add(1)
				continue
			}
			ctx, cancel := context.WithTimeout(r.writerCtx, 3*time.Second)
			err := r.store.AgentLogs.Insert(ctx, &entry)
			cancel()
			if err != nil {
				r.store.LogDrops.Add(1)
				r.logger.Error("agent log persistence failed")
			}
		}
	}()
}
func (r *logRecorder) close() {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		close(r.queue)
		r.mu.Unlock()
		// Without a writer nothing closes done, and Close would wait for it forever.
		r.start()
		deadline := time.AfterFunc(10*time.Second, r.cancel)
		defer deadline.Stop()
		defer r.cancel()
		<-r.done
	})
}

// AgentLog writes what sessions did as agent-log rows. It keeps one bounded queue per process,
// and its own goroutine writes the queue to Postgres. The SSE logs stream reads the rows back.
type AgentLog struct{ recorder *logRecorder }

// NewAgentLog makes the queue. Start runs its writer; Close it after the sessions that publish
// to it end. Rows published before Start wait in the queue.
func NewAgentLog(db *store.Store, logger *slog.Logger) *AgentLog {
	return &AgentLog{recorder: newLogRecorder(db, logger)}
}

// Start runs the writer that drains the queue into Postgres. A second Start does nothing, and
// Close without Start still writes the queue.
func (l *AgentLog) Start() { l.recorder.start() }

// For is the publisher of one session's agent-log rows (ManagerOptions.AgentLog).
func (l *AgentLog) For(s *Session) publish.Publisher[Event] {
	return logPublisher{s: s, logs: l.recorder}
}

// Close writes what is queued, waiting up to 10 s, and stops the writer.
func (l *AgentLog) Close() { l.recorder.close() }

// logPublisher writes the events the agent log keeps as rows on the process's recorder.
type logPublisher struct {
	s    *Session
	logs *logRecorder
}

// noLog is the agent log of a session whose manager has none (ManagerOptions.AgentLog nil).
type noLog struct{}

func (noLog) Publish(Event) {}

func (p logPublisher) Publish(event Event) {
	s := p.s
	row := store.AgentLog{CustomerID: s.spec.CustomerID, ConfigID: s.spec.ConfigID, AgentID: s.spec.AgentID, SessionID: s.id, Source: "agent", Severity: "info", Details: map[string]any{}}
	switch e := event.(type) {
	case agent.Joined:
		row.EventType = "joined"
		row.Message = "Agent joined"
		row.OccurredAt = e.At
		if e.SFU.Edge != "" {
			row.Details["sfu_edge"] = e.SFU.Edge
		}
		if e.SFU.Host != "" {
			row.Details["sfu_host"] = e.SFU.Host
		}
	case agent.Left:
		row.EventType = "left"
		row.Message = "Agent left"
		row.OccurredAt = e.At
	case agent.ModelsChanged:
		row.EventType = "models_changed"
		row.Message = "Models changed for this session"
		row.OccurredAt = e.At
		row.Details = map[string]any{
			"native": e.Native, "llm": e.LLM, "stt": e.STT, "tts": e.TTS,
			"sts": e.STS, "subagent": e.Subagent, "voice": e.Voice,
		}
	case agent.ParticipantJoined:
		row.EventType = "participant_joined"
		row.Source = "user"
		row.UserID = e.Participant.UserID
		row.Message = "Participant joined"
	case agent.ParticipantLeft:
		row.EventType = "participant_left"
		row.Source = "user"
		row.UserID = e.Participant.UserID
		row.Message = "Participant left"
	case agent.Heard:
		row.EventType = "user_message"
		row.Source = "user"
		row.UserID = e.Participant.UserID
		row.Message = e.Text
	case agent.Responding:
		if s.Voicing() {
			return
		}
		row.EventType = "user_message"
		row.Source = "user"
		row.UserID = e.Participant.UserID
		row.Message = e.Prompt
		row.Details["turn_id"] = e.TurnID
	case agent.Responded:
		row.EventType = "agent_message"
		row.Message = e.Text
		row.Details["turn_id"] = e.TurnID
	case agent.Blocked:
		// The agent_message row beside this one holds the refusal the caller was given,
		// which says nothing about why. This is the half an operator needs.
		row.EventType = "blocked"
		row.Message = e.Reason
		row.Details["turn_id"] = e.TurnID
		row.Details["probability"] = e.Probability
		row.Details["held_ms"] = e.HeldMs
	case persistent.ModerationBlocked:
		row.EventType = "moderation_blocked"
		row.Severity = "warn"
		row.Source = "system"
		if e.Role == "user" {
			row.Message = "Stream Moderation blocked the user message; the turn was skipped"
		} else {
			row.Message = "Stream Moderation blocked the agent reply"
		}
		row.Details["conversation_id"] = e.CID
		row.Details["message_id"] = e.MessageID
		row.Details["role"] = e.Role
		if e.CommandID != "" {
			row.Details["request_id"] = e.CommandID
		}
		if e.Action != "" {
			row.Details["action"] = e.Action
		}
		if len(e.Labels) > 0 {
			// Stored as text (safeLogDetails), so joined here rather than printed as [a b].
			row.Details["labels"] = strings.Join(e.Labels, ", ")
		}
	case agent.GuardrailFailed:
		// A failed check lets the turn through, so logging it at warn surfaces an
		// unchecked turn to a developer filtering for warnings.
		row.EventType = "guardrail_failed"
		row.Severity = "warn"
		row.Source = "system"
		if e.TimedOut {
			row.Message = "Guardrail check timed out; the turn was answered without screening"
		} else {
			row.Message = "Guardrail check failed; the turn was answered without screening"
		}
		row.Details["turn_id"] = e.TurnID
		row.Details["kind"] = e.Kind
		row.Details["mode"] = e.Mode
		row.Details["latency_ms"] = e.LatencyMs
		row.Details["timed_out"] = e.TimedOut
	case agent.ToolStarted:
		row.EventType = "tool_started"
		row.Source = "tool"
		row.Message = e.Tool + " started"
		row.Details["tool_call_id"] = e.ID
		row.Details["tool"] = e.Tool
		row.Details["turn_id"] = e.TurnID
	case agent.ToolRan:
		row.EventType = "tool_finished"
		row.Source = "tool"
		row.Message = e.Tool + " completed"
		if e.Err != nil {
			row.Severity = "error"
			row.Details["error_message"] = e.Err.Error()
			// The model is told the limit alone; the developer also reads who set it and how many
			// sandboxes run.
			if busy, refused := errors.AsType[*policy.SandboxesBusy](e.Err); refused {
				row.Details["error_message"] = busy.Error()
			}
			row.Message = e.Tool + " failed"
		} else if e.Tool == sandbox.ToolName && e.Refused != nil {
			// The code ran, so the call succeeded, but a connection it opened was likely
			// refused: a developer filtering for warnings finds what the sandbox may reach.
			row.Severity = "warn"
			row.Message = e.Tool + " completed, but its output suggests the sandbox refused a connection"
			row.Details["egress_refused"] = true
			// Stored as text (safeLogDetails), so joined here rather than printed as [a b].
			row.Details["reachable_hosts"] = strings.Join(e.Refused.Reachable, ", ")
			row.Details["hint"] = refusalHint(*e.Refused)
		}
		row.Details["tool_call_id"] = e.ID
		row.Details["turn_id"] = e.TurnID
		row.Details["tool"] = e.Tool
	case ToolCallChanged:
		// Only a call's end: its start and its result have rows of their own.
		if e.Phase != ToolCallFinished {
			return
		}
		row.EventType = "tool_call_finished"
		row.Source = "tool"
		row.Message = e.State.Tool + " " + string(e.State.Status)
		if e.State.Status == ToolCallFailed {
			row.Severity = "error"
		} else if e.State.EgressRefused {
			// The call succeeded, as the tool_finished row beside it says, so this row does not
			// read as a plain success next to that row's warning.
			row.Severity = "warn"
			row.Message += ", but its output suggests the sandbox refused a connection"
			row.Details["egress_refused"] = true
		}
		row.Details["tool_call_id"] = e.State.ID
		row.Details["turn_id"] = e.State.TurnID
		row.Details["tool"] = e.State.Tool
		row.Details["status"] = string(e.State.Status)
		row.Details["duration_ms"] = e.State.Duration.Milliseconds()
		if !e.State.ApprovedAt.IsZero() {
			row.Details["approved_at"] = e.State.ApprovedAt
		}
		if !e.State.RejectedAt.IsZero() {
			row.Details["rejected_at"] = e.State.RejectedAt
		}
	case agent.Delegated:
		row.EventType = "delegated"
		row.Message = "Delegated to " + e.Skill
		row.Details["turn_id"] = e.TurnID
		row.Details["tool_call_id"] = e.TaskID
	case agent.TaskSettled:
		row.EventType = "task_settled"
		row.Message = e.Skill + " completed"
		if e.Err != nil {
			row.Severity = "error"
			row.Details["error_message"] = harness.ToolFailure(e.Err)
			row.Message = e.Skill + " failed"
		}
		row.Details["duration_ms"] = e.ElapsedMs
		row.Details["tool_call_id"] = e.TaskID
	case agent.TaskCancelled:
		row.EventType = "task_cancelled"
		row.Message = e.Skill + " cancelled"
		row.Details["tool_call_id"] = e.TaskID
	case SandboxWithheld:
		row.EventType = "sandbox_withheld"
		row.Severity = "warn"
		row.Source = "system"
		row.Message = "The session runs without its sandbox: " + e.Reason
	case agent.Error:
		row.EventType = "runtime_error"
		row.Severity = "error"
		if e.Err != nil {
			row.Details["error_message"] = failureText(e.Err)
		}
		row.Source = "system"
		row.Message = "Agent runtime failed: " + store.SafeLogText(e.Context)
		// A model provider's failure says which kind it was in the row's message too, which a
		// page of logs shows without the details.
		if reason := vendorReason(e.Err); reason != "" {
			row.Details["error_code"] = reason
			row.Message += ": " + llm.FailureReasonText(reason)
		}
		row.Details["context"] = e.Context
	default:
		return
	}
	row.Message = store.SafeLogText(row.Message)
	if message, ok := row.Details["error_message"].(string); ok {
		row.Details["error_message"] = store.SafeLogText(message)
	}
	p.logs.mu.RLock()
	defer p.logs.mu.RUnlock()
	if p.logs.closed {
		return
	}
	select {
	case p.logs.queue <- row:
	default:
		p.logs.store.LogDrops.Add(1)
		s.logger.Warn("agent log buffer full")
	}
}

// refusalHint tells the developer what the sandbox's proxy lets code reach, and how to allow a
// host.
func refusalHint(refused sandbox.Refusal) string {
	if len(refused.Reachable) == 0 && !refused.Router {
		return "Code in this sandbox reaches no network. To allow a host, add it to sandbox_options.allowed_domains " +
			"and run `getstream agents sync`."
	}
	reaches := "only the hosts in sandbox_options.allowed_domains and its connectors' hosts"
	if refused.Router {
		reaches += ", by name (no IP address), on port 443"
	}
	return "Code in this sandbox reaches " + reaches + ". To allow a host, add it to sandbox_options.allowed_domains " +
		"and run `getstream agents sync`."
}

// failureText is what an agent log row says of err for the customer's backend that reads it:
// the message of an error that carries the HTTP status a caller is answered with (the API's
// refusals, which the socket frame shows too), the code of a refusal about money, the error's
// own words when it is a refusal the caller can correct, the prompt injection screen's fixed
// words for a turn it refused, a model provider's own words for a failure on the customer's own
// account, and otherwise only that something went wrong.
// The agent and the session log err itself where it happened.
func failureText(err error) string {
	if errors.Is(err, policy.ErrScreenUnchecked) {
		return policy.ErrScreenUnchecked.Error()
	}
	if errors.Is(err, policy.ErrScreenImages) {
		return policy.ErrScreenImages.Error()
	}
	if refusal, answered := errors.AsType[interface {
		error
		GetStatus() int
	}](err); answered {
		return refusal.Error()
	}
	if code := policy.Code(err); code != "" {
		return code
	}
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, persistent.ErrInvalid), errors.Is(err, agent.ErrInvalid),
		errors.Is(err, harness.ErrInvalid), errors.Is(err, harness.ErrCorrectable),
		errors.Is(err, routing.ErrRequest), errors.Is(err, routing.ErrModelNotAllowed),
		errors.Is(err, quota.ErrExhausted):
		return err.Error()
	case errors.Is(err, policy.ErrPromptInjection):
		return policy.ErrPromptInjection.Error()
	case ProviderFailed(err):
		// The failed requests' own words when every one ran on the customer's own account,
		// redacted as every row's are (SafeLogText): the customer reads here why its model
		// failed. What a provider said of the deployment's own account, or what the router says
		// of its own settings around them, is not theirs to read.
		if said, own := llm.OnCustomerAccount(err); own {
			return said
		}
	}
	return "something went wrong"
}

// vendorReason is the kind of a model provider's failure in err (llm.FailureReason), or "" when
// err is not a provider's failure.
func vendorReason(err error) string {
	if err == nil || !ProviderFailed(err) {
		return ""
	}
	return llm.FailureReason(err)
}
