package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// TurnLogger is the name of the logger turns are logged on (ManagerOptions.TurnLogger), which a
// deployment gives its own level in ROUTER_LOG_LEVEL ({"turn": "off"} stops it).
const TurnLogger = "turn"

// TurnLine is the line the turn logger logs once for every turn a session takes: who asked,
// from where, what it cost and how it ended. What is done with it, such as placing the address
// and keeping it where abuse is looked for, is the deployment's.
//
// The session is under session_id and the turn under turn_id, not session and turn as on the
// router's other lines, so a pipeline that gathers a session's lines by those keys does not keep
// each turn's excerpts a second time.
const TurnLine = "agent turn"

// promptExcerpt and replyExcerpt are how much of each is kept, in characters: enough to read
// what was asked for and what came back, short of keeping the conversation.
const (
	promptExcerpt = 1000
	replyExcerpt  = 500
)

// TurnTools is how many distinct tool names a turn's line names. A turn that called more is
// counted in full (tool_calls); only the names stop.
const TurnTools = 16

const turnTools = TurnTools

// turnLogGrace is how long a finished turn waits before its line is written. A model call is
// reported when its response settles, which can be just after the reply it carried, and its
// tokens belong on the turn's line.
const turnLogGrace = 2 * time.Second

// earlyCallsKept bounds the model calls held for a turn that has not started responding
// yet, such as the flow controller's ruling on it. Past it they are dropped: a turn that
// never started is not logged.
const earlyCallsKept = 64

// turnScope is who a session's turns are for, fixed when it opens.
type turnScope struct {
	app, organization, tier, apiKey, callerKind, userID string
	origin                                              string
	agentID, configID, session, conversation            string
	incognito                                           bool
	// opener is the device the session was opened from, which a turn nobody typed (one that
	// was heard on a call) is put down to.
	opener routing.Client
}

func scopeOf(spec Spec) turnScope {
	attribution := spec.Attribution
	scope := turnScope{
		app: spec.CustomerID, organization: attribution.OrganizationID, tier: attribution.OrganizationTier,
		callerKind: attribution.CallerKind, userID: attribution.UserID,
		agentID: spec.AgentID, configID: spec.ConfigID, session: spec.ID, conversation: spec.ConversationID,
		incognito: spec.Incognito, opener: spec.opener,
	}
	// An origin (hook:chat, job:campaign) holds a ':', which no key does.
	if strings.Contains(attribution.APIKey, ":") {
		scope.origin = attribution.APIKey
	} else {
		scope.apiKey = attribution.APIKey
	}
	return scope
}

// turnLog follows one session's turns through its events and logs each once it is over.
type turnLog struct {
	logger *slog.Logger
	// grace is how long a finished turn waits for its last model call.
	grace time.Duration
	scope turnScope
	// voicing says whether the session is on a call now, read as each turn starts.
	voicing func() bool

	mu sync.Mutex
	// open holds each turn under the id of every reply that continued it, as Session.turns
	// does, until its line is written.
	open map[string]*loggedTurn
	// early is model calls made for a turn before it started responding.
	early   map[string]*turnUsage
	ordinal int
	closed  bool
}

// turnUsage is what the model calls made for a turn added up to.
type turnUsage struct {
	calls, errors                               int
	inputTokens, cachedTokens, cacheWriteTokens int64
	outputTokens, reasoningTokens, costMicros   int64
	// provider and model are the last reply's, which is what answered.
	provider, model string
	errorCode       string
}

func (u *turnUsage) add(call llm.CallTiming) {
	u.calls++
	u.inputTokens += call.InputTokens
	u.cachedTokens += call.CachedInputTokens
	u.cacheWriteTokens += call.CacheWriteTokens
	u.outputTokens += call.OutputTokens
	u.reasoningTokens += call.ReasoningTokens
	u.costMicros += call.CostMicros
	if !call.Success {
		u.errors++
		u.errorCode = call.ErrorCode
	}
	if call.Purpose == llm.PurposeReply || u.model == "" {
		u.provider, u.model = call.Provider, call.Model
	}
}

func (u *turnUsage) merge(other *turnUsage) {
	u.calls += other.calls
	u.errors += other.errors
	u.inputTokens += other.inputTokens
	u.cachedTokens += other.cachedTokens
	u.cacheWriteTokens += other.cacheWriteTokens
	u.outputTokens += other.outputTokens
	u.reasoningTokens += other.reasoningTokens
	u.costMicros += other.costMicros
	if other.errorCode != "" {
		u.errorCode = other.errorCode
	}
	if u.model == "" {
		u.provider, u.model = other.provider, other.model
	}
}

// loggedTurn is one turn being followed. Guarded by turnLog.mu.
type loggedTurn struct {
	id          string
	ids         []string
	ordinal     int
	modality    string
	participant string
	client      routing.Client
	scheduled   bool
	photos      int
	startedAt   time.Time
	endedAt     time.Time

	prompt, reply string
	steps         int
	ttftMs        float64
	usage         turnUsage

	toolCalls, toolErrors int
	tools                 []string
	lookups, searches     int
	delegations           int

	blocked          bool
	blockReason      string
	blockProbability float64
	guardrailFailed  bool

	outcome, failure string
	finished         bool
	written          bool
	timer            *time.Timer
}

func newTurnLog(logger *slog.Logger, grace time.Duration, scope turnScope, voicing func() bool) *turnLog {
	return &turnLog{logger: logger, grace: grace, scope: scope, voicing: voicing,
		open: map[string]*loggedTurn{}, early: map[string]*turnUsage{}}
}

// observe follows one event of the session's. A nil turnLog follows nothing.
func (l *turnLog) observe(event Event) {
	if l == nil {
		return
	}
	switch typed := event.(type) {
	case agent.Responding:
		l.responding(typed)
	case agent.ModelCall:
		l.modelCall(typed.CallTiming)
	case agent.ToolStarted:
		l.update(typed.TurnID, func(turn *loggedTurn) {
			turn.toolCalls++
			if !slices.Contains(turn.tools, typed.Tool) && len(turn.tools) < turnTools {
				turn.tools = append(turn.tools, typed.Tool)
			}
		})
	case agent.ToolRan:
		if typed.Err != nil {
			l.update(typed.TurnID, func(turn *loggedTurn) { turn.toolErrors++ })
		}
	case agent.LookedUp:
		l.update(typed.TurnID, func(turn *loggedTurn) { turn.lookups++ })
	case agent.Searched:
		l.update(typed.TurnID, func(turn *loggedTurn) { turn.searches++ })
	case agent.Delegated:
		l.update(typed.TurnID, func(turn *loggedTurn) { turn.delegations++ })
	case agent.Blocked:
		l.update(typed.TurnID, func(turn *loggedTurn) {
			turn.blocked = true
			turn.blockReason = typed.Reason
			turn.blockProbability = typed.Probability
		})
	case agent.GuardrailFailed:
		l.update(typed.TurnID, func(turn *loggedTurn) {
			turn.guardrailFailed = true
		})
	case agent.Responded:
		l.update(typed.TurnID, func(turn *loggedTurn) {
			turn.reply = typed.Text
			if turn.ttftMs == 0 {
				turn.ttftMs = typed.TimeToFirstTokenMs
			}
			if !typed.PendingWork {
				l.finishLocked(turn, "completed", "")
			}
		})
	case agent.Interrupted:
		l.update(typed.TurnID, func(turn *loggedTurn) { l.finishLocked(turn, "interrupted", "") })
	case agent.Error:
		l.failed(typed)
	}
}

// responding starts a turn, or counts another reply of one a tool or delegated work continues.
func (l *turnLog) responding(event agent.Responding) {
	// Read before taking mu: Voicing takes the session's labelMu.
	modality := "text"
	if l.voicing != nil && l.voicing() {
		modality = "voice"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	if held := l.open[event.Continues]; event.Continues != "" && held != nil {
		held.steps++
		if _, known := l.open[event.TurnID]; !known {
			held.ids = append(held.ids, event.TurnID)
			l.open[event.TurnID] = held
		}
		return
	}
	// Delegated work coming back speaks again under the turn's own id.
	if held := l.open[event.TurnID]; held != nil {
		held.steps++
		return
	}
	l.ordinal++
	participant := event.Participant.UserID
	if participant == "" {
		participant = event.Participant.ID
	}
	turn := &loggedTurn{
		id: event.TurnID, ids: []string{event.TurnID}, ordinal: l.ordinal, modality: modality,
		participant: participant, client: event.Client, scheduled: event.Scheduled, photos: event.Photos,
		startedAt: time.Now(), prompt: event.Prompt, steps: 1,
	}
	if turn.client == (routing.Client{}) {
		turn.client = l.scope.opener
	}
	if early := l.early[event.TurnID]; early != nil {
		turn.usage.merge(early)
		delete(l.early, event.TurnID)
	}
	l.open[event.TurnID] = turn
}

func (l *turnLog) modelCall(call llm.CallTiming) {
	if call.TurnID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if turn := l.open[call.TurnID]; turn != nil {
		turn.usage.add(call)
		return
	}
	if l.closed {
		return
	}
	held := l.early[call.TurnID]
	if held == nil {
		if len(l.early) >= earlyCallsKept {
			return
		}
		held = &turnUsage{}
		l.early[call.TurnID] = held
	}
	held.add(call)
}

// update changes the turn turnID is part of, if it is still being followed.
func (l *turnLog) update(turnID string, change func(*loggedTurn)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if turn := l.open[turnID]; turn != nil && !turn.written {
		change(turn)
	}
}

// failed ends every turn in flight, as Session.failTurns does: an error names the part that
// failed rather than the turn. The turn the prompt injection screen refused ends refused.
func (l *turnLog) failed(event agent.Error) {
	reason := ""
	if event.Err != nil {
		reason = event.Err.Error()
	}
	if event.Context != "" {
		reason = strings.TrimSuffix(event.Context+": "+reason, ": ")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	refused := l.open[event.TurnID]
	for _, turn := range l.open {
		outcome := "failed"
		if turn == refused && errors.Is(event.Err, policy.ErrPromptInjection) {
			outcome = "refused"
		}
		l.finishLocked(turn, outcome, reason)
	}
}

// finishLocked ends turn and writes its line after the grace. l.mu must be held.
func (l *turnLog) finishLocked(turn *loggedTurn, outcome, failure string) {
	if turn.finished {
		return
	}
	turn.finished = true
	turn.outcome, turn.failure = outcome, failure
	turn.endedAt = time.Now()
	if l.closed {
		return
	}
	turn.timer = time.AfterFunc(l.grace, func() { l.write(turn) })
}

// close ends what is still in flight as abandoned and writes every line not yet written. It is
// called once the session's events have all been observed.
func (l *turnLog) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.closed = true
	l.early = map[string]*turnUsage{}
	var pending []*loggedTurn
	for _, turn := range l.open {
		if slices.Contains(pending, turn) {
			continue
		}
		l.finishLocked(turn, "abandoned", "")
		if turn.timer != nil {
			turn.timer.Stop()
		}
		pending = append(pending, turn)
	}
	l.mu.Unlock()
	slices.SortFunc(pending, func(a, b *loggedTurn) int { return a.ordinal - b.ordinal })
	for _, turn := range pending {
		l.write(turn)
	}
}

// write logs turn's line, once.
func (l *turnLog) write(turn *loggedTurn) {
	l.mu.Lock()
	if turn.written {
		l.mu.Unlock()
		return
	}
	turn.written = true
	for _, id := range turn.ids {
		if l.open[id] == turn {
			delete(l.open, id)
		}
	}
	attrs := l.attrsLocked(turn)
	l.mu.Unlock()
	l.logger.Info(TurnLine, attrs...)
}

// TurnRecord is one completed turn as written on TurnLogger under TurnLine. Both managed
// sessions (turnLog) and direct modality sockets (streamLLM, streamSTS) write through LogTurn
// so every turn carries the same keys, excerpt caps, prompt hash and privacy rules.
type TurnRecord struct {
	AppID            string
	OrganizationID   string
	OrganizationTier string
	APIKey           string // API key, or an origin containing ':' (split into api_key / origin)
	Origin           string
	CallerKind       string
	UserID           string
	Participant      string
	AgentID          string
	ConfigID         string
	SessionID        string
	ConversationID   string
	TurnID           string
	Ordinal          int
	Modality         string
	Scheduled        bool
	Outcome          string
	Error            string
	DurationMs       int64
	TTFTMs           float64
	Steps            int

	ModelCalls       int
	ModelErrors      int
	ModelErrorCode   string
	Provider         string
	Model            string
	InputTokens      int64
	CachedTokens     int64
	CacheWriteTokens int64
	OutputTokens     int64
	ReasoningTokens  int64
	CostMicros       int64

	ToolCalls   int
	ToolErrors  int
	Tools       []string
	Lookups     int
	Searches    int
	Delegations int
	Photos      int

	Blocked          bool
	BlockReason      string
	BlockProbability float64
	GuardrailFailed  bool

	Prompt string
	// PromptChars overrides the rune count of Prompt when > 0, for multi-message inputs where
	// Prompt holds the latest user turn while total context size is larger.
	PromptChars int64
	Reply       string
	Incognito   bool

	Client routing.Client
}

// LogTurn writes one TurnLine to logger. A nil logger logs nothing.
func LogTurn(logger *slog.Logger, record TurnRecord) {
	if logger == nil {
		return
	}
	logger.Info(TurnLine, TurnAttrs(record)...)
}

// TurnAttrs is the line's keys for record, each left out when it is empty or zero, so a
// missing number reads as zero and a missing word as unknown.
func TurnAttrs(record TurnRecord) []any {
	var attrs []any
	str := func(key, value string) {
		if value != "" {
			attrs = append(attrs, slog.String(key, value))
		}
	}
	count := func(key string, value int64) {
		if value != 0 {
			attrs = append(attrs, slog.Int64(key, value))
		}
	}
	flag := func(key string, value bool) {
		if value {
			attrs = append(attrs, slog.Bool(key, true))
		}
	}

	apiKey, origin := record.APIKey, record.Origin
	if origin == "" && strings.Contains(apiKey, ":") {
		origin, apiKey = apiKey, ""
	}

	str("app_id", record.AppID)
	str("organization_id", record.OrganizationID)
	str("organization_tier", record.OrganizationTier)
	str("api_key", apiKey)
	str("origin", origin)
	str("caller_kind", record.CallerKind)
	str("user_id", record.UserID)
	str("participant", record.Participant)
	str("agent_id", record.AgentID)
	str("config_id", record.ConfigID)
	str("session_id", record.SessionID)
	str("conversation_id", record.ConversationID)
	str("turn_id", record.TurnID)
	count("ordinal", int64(record.Ordinal))
	str("modality", record.Modality)
	flag("scheduled", record.Scheduled)
	str("outcome", record.Outcome)
	str("error", store.SafeLogText(record.Error))
	durationMs := record.DurationMs
	if durationMs < 0 {
		durationMs = 0
	}
	attrs = append(attrs, slog.Int64("duration_ms", durationMs))
	if record.TTFTMs > 0 {
		attrs = append(attrs, slog.Float64("ttft_ms", record.TTFTMs))
	}
	count("steps", int64(record.Steps))

	count("model_calls", int64(record.ModelCalls))
	count("model_errors", int64(record.ModelErrors))
	str("model_error_code", record.ModelErrorCode)
	str("provider", record.Provider)
	str("model", record.Model)
	count("input_tokens", record.InputTokens)
	count("cached_tokens", record.CachedTokens)
	count("cache_write_tokens", record.CacheWriteTokens)
	count("output_tokens", record.OutputTokens)
	count("reasoning_tokens", record.ReasoningTokens)
	count("cost_micros", record.CostMicros)

	count("tool_calls", int64(record.ToolCalls))
	count("tool_errors", int64(record.ToolErrors))
	if len(record.Tools) > 0 {
		attrs = append(attrs, slog.Any("tools", slices.Clone(record.Tools)))
	}
	count("lookups", int64(record.Lookups))
	count("searches", int64(record.Searches))
	count("delegations", int64(record.Delegations))
	count("photos", int64(record.Photos))

	flag("blocked", record.Blocked)
	str("block_reason", store.SafeLogText(record.BlockReason))
	if record.Blocked && record.BlockProbability > 0 {
		attrs = append(attrs, slog.Float64("block_probability", record.BlockProbability))
	}
	flag("guardrail_failed", record.GuardrailFailed)

	promptChars := record.PromptChars
	if promptChars == 0 {
		promptChars = int64(len([]rune(record.Prompt)))
	}
	count("prompt_chars", promptChars)
	count("reply_chars", int64(len([]rune(record.Reply))))
	str("prompt_hash", promptHash(record.Prompt))
	// An incognito session promised to keep none of what was said.
	flag("incognito", record.Incognito)
	if !record.Incognito {
		str("prompt", excerpt(record.Prompt, promptExcerpt))
		str("reply", excerpt(record.Reply, replyExcerpt))
	}

	client := record.Client
	str("client_ip", client.Address)
	if client.Address != "" {
		source := "direct"
		if client.Forwarded {
			source = "forwarded"
		}
		attrs = append(attrs, slog.String("ip_source", source))
	}
	str("user_agent", client.UserAgent)
	str("x_stream_client", client.Name)
	return attrs
}

// attrsLocked is the line's keys, each left out when it is empty or zero, so a missing number
// reads as zero and a missing word as unknown. l.mu must be held.
func (l *turnLog) attrsLocked(turn *loggedTurn) []any {
	scope := l.scope
	usage := turn.usage
	return TurnAttrs(TurnRecord{
		AppID:            scope.app,
		OrganizationID:   scope.organization,
		OrganizationTier: scope.tier,
		APIKey:           scope.apiKey,
		Origin:           scope.origin,
		CallerKind:       scope.callerKind,
		UserID:           scope.userID,
		Participant:      turn.participant,
		AgentID:          scope.agentID,
		ConfigID:         scope.configID,
		SessionID:        scope.session,
		ConversationID:   scope.conversation,
		TurnID:           turn.id,
		Ordinal:          turn.ordinal,
		Modality:         turn.modality,
		Scheduled:        turn.scheduled,
		Outcome:          turn.outcome,
		Error:            turn.failure,
		DurationMs:       turn.endedAt.Sub(turn.startedAt).Milliseconds(),
		TTFTMs:           turn.ttftMs,
		Steps:            turn.steps,
		ModelCalls:       usage.calls,
		ModelErrors:      usage.errors,
		ModelErrorCode:   usage.errorCode,
		Provider:         usage.provider,
		Model:            usage.model,
		InputTokens:      usage.inputTokens,
		CachedTokens:     usage.cachedTokens,
		CacheWriteTokens: usage.cacheWriteTokens,
		OutputTokens:     usage.outputTokens,
		ReasoningTokens:  usage.reasoningTokens,
		CostMicros:       usage.costMicros,
		ToolCalls:        turn.toolCalls,
		ToolErrors:       turn.toolErrors,
		Tools:            turn.tools,
		Lookups:          turn.lookups,
		Searches:         turn.searches,
		Delegations:      turn.delegations,
		Photos:           turn.photos,
		Blocked:          turn.blocked,
		BlockReason:      turn.blockReason,
		BlockProbability: turn.blockProbability,
		GuardrailFailed:  turn.guardrailFailed,
		Prompt:           turn.prompt,
		Reply:            turn.reply,
		Incognito:        scope.incognito,
		Client:           turn.client,
	})
}

// promptHash names a prompt by its words, so the same prompt sent again, in any case and
// spacing, is found by one value without keeping it: 16 hex characters of its SHA-256.
func promptHash(prompt string) string {
	normalized := strings.Join(strings.Fields(strings.ToLower(prompt)), " ")
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:8])
}

// excerpt is the start of text, at most most characters, marked when it was cut.
func excerpt(text string, most int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= most {
		return string(runes)
	}
	return string(runes[:most]) + "…"
}
