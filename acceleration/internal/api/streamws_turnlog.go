package api

import (
	"cmp"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

const (
	// modalityLLMStream and modalitySTSStream distinguish direct modality proxy turns from
	// managed agent turns ("text", "voice") on TurnLogger's stdout log stream.
	modalityLLMStream = "llm_stream"
	modalitySTSStream = "sts_stream"
)

// streamTurnLogger writes one session.TurnLine for each turn on a direct modality socket
// (/v1/llm/stream, /v1/sts/stream) so direct proxy usage carries the same attribution,
// GeoLite2 client IP enrichment and prompt/cost telemetry as managed sessions.
type streamTurnLogger struct {
	logger         *slog.Logger
	appID          string
	attribution    routing.Attribution
	client         routing.Client
	agentID        string
	configID       string
	sessionID      string
	conversationID string
	ordinal        atomic.Int64
}

func (s *Server) newStreamTurnLogger(r *http.Request, customerID string, opening start) *streamTurnLogger {
	if s.turnLogger == nil {
		return nil
	}
	sessionID := cmp.Or(RequestIDFrom(r.Context()), uuid.NewString())
	return &streamTurnLogger{
		logger:         s.turnLogger,
		appID:          customerID,
		attribution:    routing.AttributionFrom(r.Context()),
		client:         s.clientOf(r),
		agentID:        opening.AgentID,
		configID:       opening.ConfigID,
		sessionID:      sessionID,
		conversationID: opening.CallID,
	}
}

func (l *streamTurnLogger) nextOrdinal() int {
	if l == nil {
		return 0
	}
	return int(l.ordinal.Add(1))
}

func (l *streamTurnLogger) base(modality, turnID string, ordinal int) session.TurnRecord {
	return session.TurnRecord{
		AppID:            l.appID,
		OrganizationID:   l.attribution.OrganizationID,
		OrganizationTier: l.attribution.OrganizationTier,
		APIKey:           l.attribution.APIKey,
		CallerKind:       l.attribution.CallerKind,
		UserID:           l.attribution.UserID,
		Participant:      l.attribution.UserID,
		AgentID:          l.agentID,
		ConfigID:         l.configID,
		SessionID:        l.sessionID,
		ConversationID:   l.conversationID,
		TurnID:           turnID,
		Ordinal:          ordinal,
		Modality:         modality,
		Steps:            1,
		Client:           l.client,
	}
}

// summarizeLLMInput extracts the prompt used for prompt_hash/excerpt (the latest user message,
// or the latest non-empty message when none has role user), the total rune count across all
// instructions and input messages, and the total image part count.
func summarizeLLMInput(params llm.ResponseParams) (prompt string, totalChars int64, photos int) {
	if params.Instructions != "" {
		totalChars += int64(len([]rune(params.Instructions)))
	}
	var lastUser, lastAny string
	for _, msg := range params.Input {
		text := msg.Content
		if len(msg.Parts) > 0 {
			text = llm.TextOf(msg.Parts)
			for _, part := range msg.Parts {
				if part.Image != nil {
					photos++
				}
			}
		}
		if text != "" {
			totalChars += int64(len([]rune(text)))
			lastAny = text
			if msg.Role == llm.User {
				lastUser = text
			}
		}
	}
	prompt = cmp.Or(lastUser, lastAny)
	return prompt, totalChars, photos
}

func llmTurnTools(calls []llm.ToolCall) (int, []string) {
	if len(calls) == 0 {
		return 0, nil
	}
	names := make([]string, 0, min(len(calls), session.TurnTools))
	for _, call := range calls {
		if call.Name != "" && !slices.Contains(names, call.Name) && len(names) < session.TurnTools {
			names = append(names, call.Name)
		}
	}
	return len(calls), names
}

func (l *streamTurnLogger) logLLMCreateFailure(
	turnID string,
	ordinal int,
	startedAt time.Time,
	params llm.ResponseParams,
	provider, model string,
	timing *llm.CallTiming,
	err error,
) {
	if l == nil {
		return
	}
	prompt, totalChars, photos := summarizeLLMInput(params)
	record := l.base(modalityLLMStream, turnID, ordinal)
	record.Outcome = "failed"
	if errors.Is(err, policy.ErrPromptInjection) {
		record.Outcome = "refused"
	}
	if err != nil {
		record.Error = err.Error()
	}
	record.DurationMs = time.Since(startedAt).Milliseconds()
	record.Provider = provider
	record.Model = model
	record.Photos = photos
	record.Prompt = prompt
	record.PromptChars = totalChars
	if timing != nil {
		record.ModelCalls = 1
		if !timing.Success {
			record.ModelErrors = 1
			record.ModelErrorCode = timing.ErrorCode
		}
		record.Provider = cmp.Or(timing.Provider, provider)
		record.Model = cmp.Or(timing.Model, model)
		if timing.ErrorMessage != "" {
			record.Error = timing.ErrorMessage
		}
	}
	session.LogTurn(l.logger, record)
}

func (l *streamTurnLogger) logLLMResponse(
	turnID string,
	ordinal int,
	startedAt time.Time,
	params llm.ResponseParams,
	provider, model string,
	completed *llm.Response,
	timing *llm.CallTiming,
	failureErr error,
	interrupted bool,
) {
	if l == nil {
		return
	}
	prompt, totalChars, photos := summarizeLLMInput(params)
	record := l.base(modalityLLMStream, turnID, ordinal)
	record.DurationMs = time.Since(startedAt).Milliseconds()
	record.Provider = provider
	record.Model = model
	record.Photos = photos
	record.Prompt = prompt
	record.PromptChars = totalChars

	switch {
	case completed == nil:
		if interrupted {
			record.Outcome = "interrupted"
		} else {
			record.Outcome = "abandoned"
		}
	case completed.Refused || errors.Is(failureErr, policy.ErrPromptInjection):
		record.Outcome = "refused"
	case completed.Status == llm.StatusFailed || completed.TimedOut:
		record.Outcome = "failed"
	case completed.Status == llm.StatusCancelled:
		if interrupted {
			record.Outcome = "interrupted"
		} else {
			record.Outcome = "abandoned"
		}
	default:
		record.Outcome = "completed"
	}

	if completed != nil {
		record.TurnID = cmp.Or(completed.ID, turnID)
		record.Provider = cmp.Or(completed.Provider, record.Provider)
		record.Model = cmp.Or(completed.Model, record.Model)
		record.Reply = completed.OutputText
		record.TTFTMs = completed.TimeToFirstTokenMs
		record.ToolCalls, record.Tools = llmTurnTools(completed.ToolCalls)
		record.InputTokens = completed.Usage.InputTokens
		record.CachedTokens = completed.Usage.InputTokensDetails.CachedTokens
		record.CacheWriteTokens = completed.Usage.InputTokensDetails.CacheWriteTokens
		record.OutputTokens = completed.Usage.OutputTokens
		record.ReasoningTokens = completed.Usage.OutputTokensDetails.ReasoningTokens
	}
	if timing != nil {
		record.ModelCalls = 1
		if !timing.Success {
			record.ModelErrors = 1
			record.ModelErrorCode = timing.ErrorCode
		}
		record.Provider = cmp.Or(timing.Provider, record.Provider)
		record.Model = cmp.Or(timing.Model, record.Model)
		if timing.TTFTMs > 0 {
			record.TTFTMs = timing.TTFTMs
		}
		if timing.DurationMs > 0 {
			record.DurationMs = int64(timing.DurationMs)
		}
		record.InputTokens = timing.InputTokens
		record.CachedTokens = timing.CachedInputTokens
		record.CacheWriteTokens = timing.CacheWriteTokens
		record.OutputTokens = timing.OutputTokens
		record.ReasoningTokens = timing.ReasoningTokens
		record.CostMicros = timing.CostMicros
		if timing.ErrorMessage != "" {
			record.Error = timing.ErrorMessage
		}
	}
	if record.Error == "" && failureErr != nil {
		record.Error = failureErr.Error()
	}
	session.LogTurn(l.logger, record)
}

// stsTurnTracker follows one /v1/sts/stream socket and writes one session.TurnLine per
// completed, interrupted, failed, refused or abandoned speech-to-speech turn.
type stsTurnTracker struct {
	turns    *streamTurnLogger
	spent    *routing.Spent
	provider string
	model    string

	mu            sync.Mutex
	pendingPrompt []string
	pendingPhotos int
	active        *stsActiveTurn
	lastCost      int64
}

type stsActiveTurn struct {
	id        string
	ordinal   int
	startedAt time.Time
	prompt    string
	photos    int
	toolCalls int
	tools     []string
}

func newSTSTurnTracker(turns *streamTurnLogger, spent *routing.Spent, provider, model string) *stsTurnTracker {
	if turns == nil {
		return nil
	}
	return &stsTurnTracker{
		turns:    turns,
		spent:    spent,
		provider: provider,
		model:    model,
	}
}

func (t *stsTurnTracker) typed(text string) {
	if t == nil {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pendingPrompt = append(t.pendingPrompt, text)
}

func (t *stsTurnTracker) framed() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active != nil {
		t.active.photos++
	} else {
		t.pendingPhotos++
	}
}

func (t *stsTurnTracker) takePendingLocked() (string, int) {
	prompt := strings.Join(t.pendingPrompt, "\n")
	photos := t.pendingPhotos
	t.pendingPrompt = nil
	t.pendingPhotos = 0
	return prompt, photos
}

func (t *stsTurnTracker) takeCostLocked() int64 {
	if t.spent == nil {
		return 0
	}
	total, _, _ := t.spent.Total()
	delta := total - t.lastCost
	t.lastCost = total
	if delta < 0 {
		return 0
	}
	return delta
}

func (t *stsTurnTracker) ensureActiveLocked(id string) *stsActiveTurn {
	if t.active != nil {
		if t.active.id == "" && id != "" {
			t.active.id = id
		}
		return t.active
	}
	prompt, photos := t.takePendingLocked()
	t.active = &stsActiveTurn{
		id:        id,
		ordinal:   t.turns.nextOrdinal(),
		startedAt: time.Now(),
		prompt:    prompt,
		photos:    photos,
	}
	return t.active
}

func (t *stsTurnTracker) observe(event sts.Event) {
	if t == nil {
		return
	}
	t.mu.Lock()
	var toWrite *session.TurnRecord
	switch typed := event.(type) {
	case sts.InputTranscript:
		if typed.Mode == stt.ModeFinal {
			if text := strings.TrimSpace(typed.Text); text != "" {
				if t.active != nil && t.active.prompt == "" {
					t.active.prompt = text
				} else {
					t.pendingPrompt = append(t.pendingPrompt, text)
				}
			}
		}
	case sts.ResponseStarted:
		if t.active != nil && t.active.id != "" && typed.ResponseID != "" && t.active.id != typed.ResponseID {
			rec := t.finishLocked("abandoned", "", nil)
			toWrite = &rec
		}
		t.ensureActiveLocked(typed.ResponseID)
	case sts.ToolCall:
		active := t.ensureActiveLocked(typed.ResponseID)
		active.toolCalls++
		if typed.Name != "" && !slices.Contains(active.tools, typed.Name) && len(active.tools) < session.TurnTools {
			active.tools = append(active.tools, typed.Name)
		}
	case sts.ResponseComplete:
		t.ensureActiveLocked(typed.ResponseID)
		outcome := "completed"
		if typed.Interrupted {
			outcome = "interrupted"
		}
		rec := t.finishLocked(outcome, "", &typed)
		toWrite = &rec
	case sts.Error:
		if t.active != nil || len(t.pendingPrompt) > 0 || typed.ResponseID != "" {
			t.ensureActiveLocked(typed.ResponseID)
			outcome := "failed"
			if errors.Is(typed.Err, policy.ErrPromptInjection) {
				outcome = "refused"
			}
			errText := ""
			if typed.Err != nil {
				errText = typed.Err.Error()
			}
			if typed.Context != "" {
				errText = strings.TrimSuffix(typed.Context+": "+errText, ": ")
			}
			rec := t.finishLocked(outcome, errText, nil)
			toWrite = &rec
		}
	}
	t.mu.Unlock()
	if toWrite != nil {
		session.LogTurn(t.turns.logger, *toWrite)
	}
}

func (t *stsTurnTracker) finishLocked(outcome, failure string, complete *sts.ResponseComplete) session.TurnRecord {
	active := t.active
	t.active = nil
	record := t.turns.base(modalitySTSStream, active.id, active.ordinal)
	record.Outcome = outcome
	record.Error = failure
	record.DurationMs = time.Since(active.startedAt).Milliseconds()
	record.Provider = t.provider
	record.Model = t.model
	record.Prompt = active.prompt
	record.Photos = active.photos
	record.ToolCalls = active.toolCalls
	record.Tools = active.tools
	record.ModelCalls = 1
	record.CostMicros = t.takeCostLocked()
	if outcome == "failed" || outcome == "refused" {
		record.ModelErrors = 1
	}
	if complete != nil {
		record.TurnID = cmp.Or(complete.ResponseID, active.id)
		record.Provider = cmp.Or(complete.Provider, t.provider)
		record.Model = cmp.Or(complete.Model, t.model)
		record.Reply = complete.Text
		record.TTFTMs = complete.TimeToFirstByteMs
		if complete.ResponseTimeMs > 0 {
			record.DurationMs = int64(complete.ResponseTimeMs)
		}
		record.InputTokens = complete.Usage.InputTokens
		record.CachedTokens = complete.Usage.CachedInputTokens
		record.OutputTokens = complete.Usage.OutputTokens
		record.ReasoningTokens = complete.Usage.ReasoningTokens
	}
	return record
}

func (t *stsTurnTracker) close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	var toWrite *session.TurnRecord
	if t.active != nil {
		rec := t.finishLocked("abandoned", "", nil)
		toWrite = &rec
	}
	t.mu.Unlock()
	if toWrite != nil {
		session.LogTurn(t.turns.logger, *toWrite)
	}
}
