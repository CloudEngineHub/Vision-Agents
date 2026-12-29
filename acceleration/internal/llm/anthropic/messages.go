package anthropic

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/anthropics/anthropic-sdk-go/packages/ssestream"
	"github.com/anthropics/anthropic-sdk-go/vertex"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// defaultTimeout bounds one response, as it does on the compatibility path.
const defaultTimeout = 2 * time.Minute

// defaultMaxTokens is what a request that names no cap may write, thinking included. The
// Messages API requires one, and every current Claude model writes up to 128k.
const defaultMaxTokens = 64000

// LLM is Claude over the Messages API.
//
// Every request caches its prefix: the tools, the system prompt, and the conversation up to
// the turn being answered each end on a cache_control breakpoint (see breakpoints), so a
// tool loop reads each earlier round from the cache instead of paying for it again. A request
// whose PromptCacheOptions.TTL is an hour keeps the tools and system prompt for an hour; its
// writes are metered apart (pricing.CacheWrite1hInputTokens), since they bill at twice the
// input rate.
//
// A reasoning effort goes out as output_config.effort on the models that take one
// (efforts), and a replayed turn's thinking as the signed blocks it came as (withThinking).
// A JSON Schema answer goes out as output_config.format on the models that hold to one
// (schemaModels). Not carried over from the compatibility endpoint: temperature (Claude 4.7
// and later refuse any but the default) and a bare JSON object, which the Messages API has no
// mode for: without a schema, Claude is only told in the prompt, and Sonnet 5.5 answered
// in prose first when it did not think.
type LLM struct {
	model        string
	baseURL      string
	client       anthropic.Client
	capabilities llm.Capabilities
	// systemTurns is whether this model takes a system message in the middle of the
	// conversation (systemTurnModels), and relayedSystemTurns whether it takes one the
	// caller sent as one (relayedSystemTurnModels).
	systemTurns, relayedSystemTurns bool

	mu sync.Mutex
	// inFlight cancels the responses that have not settled, so closing the provider
	// abandons them rather than leaving them to their own timeouts.
	inFlight map[uint64]context.CancelFunc
	nextID   atomic.Uint64
	closed   bool
}

// defaultMessagesBaseURL is Anthropic's endpoint, the one the SDK itself defaults to.
const defaultMessagesBaseURL = "https://api.anthropic.com/"

const vertexScope = "https://www.googleapis.com/auth/cloud-platform"

// vertexLocation reports whether rawURL points at a Google Cloud Vertex AI regional host
// (such as https://europe-west4-aiplatform.googleapis.com or https://aiplatform.eu.rep.googleapis.com)
// and returns its location.
func vertexLocation(rawURL string) (string, bool) {
	if rawURL == "" {
		return "", false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "aiplatform.eu.rep.googleapis.com" {
		return "eu", true
	}
	if location, ok := strings.CutSuffix(host, "-aiplatform.googleapis.com"); ok && location != "" {
		return location, true
	}
	return "", false
}

func newMessages(options Options) (*LLM, error) {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}

	var clientOptions []option.RequestOption
	baseURL := options.BaseURL

	if location, ok := vertexLocation(options.BaseURL); ok {
		if options.CustomerKey {
			return nil, stack.Wrap(errors.New("anthropic: customer API keys are not supported on Vertex AI endpoints"))
		}
		projectID := cmp.Or(options.ProjectID, os.Getenv("VERTEX_PROJECT_ID"), os.Getenv("GOOGLE_CLOUD_PROJECT"))
		if projectID == "" {
			return nil, stack.Wrap(errors.New("anthropic: VERTEX_PROJECT_ID is required for Vertex AI endpoints"))
		}
		creds := options.VertexCredentials
		if creds == nil {
			creds = &google.Credentials{
				ProjectID:   projectID,
				TokenSource: &lazyVertexTokenSource{},
			}
		}
		clientOptions = []option.RequestOption{
			option.WithoutEnvironmentDefaults(),
			vertex.WithCredentials(context.Background(), location, projectID, creds),
		}
	} else {
		keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
		if keys.Len() == 0 {
			return nil, stack.Wrap(errors.New("anthropic: api key is required"))
		}
		keys.RestOnAnthropicCredit()
		clientOptions = []option.RequestOption{
			// The client reads ANTHROPIC_* itself unless told not to, which would let a stray
			// ANTHROPIC_AUTH_TOKEN or ANTHROPIC_BASE_URL override what was configured here.
			option.WithoutEnvironmentDefaults(),
			option.WithAPIKey(keys.Peek()),
			option.WithHTTPClient(keys.WrapDoer(nil, keypool.Header("X-Api-Key", ""))),
		}
		// The SDK's own default, named so the host a call went to can be logged.
		if baseURL == "" {
			baseURL = defaultMessagesBaseURL
		}
		clientOptions = append(clientOptions, option.WithBaseURL(baseURL))
		if options.WorkspaceID != "" {
			clientOptions = append(clientOptions, option.WithHeader(workspaceHeader, options.WorkspaceID))
		}
	}

	return &LLM{
		model:   options.Model,
		baseURL: baseURL,
		client:  anthropic.NewClient(clientOptions...),
		// Every current Claude model reads images. High is the API's own default effort,
		// so naming it changes nothing for a request that names none.
		capabilities:       llm.Capabilities{InputModalities: []string{llm.ModalityImage}, CacheTTLs: []time.Duration{5 * time.Minute, time.Hour}, ReasoningEfforts: efforts(options.Model), DefaultEffort: defaultEffort(options.Model), ToolChoices: toolChoices(options.Model), JSONSchema: holdsToSchema(options.Model)},
		systemTurns:        takesSystemTurns(systemTurnModels, options.Model),
		relayedSystemTurns: takesSystemTurns(relayedSystemTurnModels, options.Model),
		inFlight:           map[uint64]context.CancelFunc{},
	}, nil
}

// unforcedToolModels answer tool_choice any or tool with a 400, so a request that needs a
// tool called is refused before it goes out rather than halfway through a call. Checked live
// on 19 November 2026; Haiku 5.5 still takes both. Opus 5.6 and Sonnet 5.6 refuse both by
// their migration guides.
var unforcedToolModels = []string{"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6"}

// toolChoices are the tool choices a model honours, or nil for all of them.
func toolChoices(model string) []string {
	if slices.Contains(unforcedToolModels, datedModel.ReplaceAllString(model, "")) {
		return []string{"auto", "none"}
	}
	return nil
}

// schemaModels hold an answer to a JSON Schema sent as output_config.format, by the API's
// structured outputs page (platform.claude.com/docs/en/build-with-claude/structured-outputs),
// checked on 7 December 2026. That is every model the API still serves; Sonnet 4.5, Opus 4.1
// and older are retired and not on it.
//
// The page has one exception it cannot see from here: an organization that encrypts with its
// own key (CMEK) has structured outputs turned off on Fable and Mythos. Nothing in a request
// says whether the organization behind its key does, so the schema goes out regardless.
var schemaModels = []string{
	"claude-fable-5", "claude-mythos-5", "claude-mythos-preview", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5",
	"claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6", "claude-sonnet-4-6", "claude-opus-4-5", "claude-haiku-4-5",
}

func holdsToSchema(model string) bool {
	family := datedModel.ReplaceAllString(model, "")
	return slices.ContainsFunc(schemaModels, func(prefix string) bool { return strings.HasPrefix(family, prefix) })
}

// systemTurnModels take a system message after a user turn mid-conversation and follow it,
// without disturbing the cached prefix before it. The API takes one from more models than
// these, but Sonnet 5.5 followed one in 6 of 9 tries and Haiku 5.5 in 1 of 8, against every
// try when it was told on the user's side; the Opus models followed every one, and Opus 5.6
// and Sonnet 5.6 followed 9 of 9 on 22 December 2026. Any other model, measured or not, is
// told on the user's side, as it always was.
var systemTurnModels = []string{"claude-opus-5-5", "claude-opus-5", "claude-opus-5-6", "claude-sonnet-5-6"}

// relayedSystemTurnModels also keep a system turn the caller sent as one (llm.Message.Relayed)
// a system message: that caller wrote its prompt for the turn, as Claude Code does.
var relayedSystemTurnModels = append([]string{"claude-sonnet-5-5"}, systemTurnModels...)

// betas are the anthropic-beta values a caller may pass on. Any other is dropped: one may
// change the stream this package reads (thinking-display-updates does) or how a request is
// billed (context-1m).
var betas = []string{
	"claude-code-20250219", "interleaved-thinking-2025-05-14", "context-management-2025-06-27",
	llm.PerTurnControlBeta, "mid-conversation-tool-changes-2026-07-01",
	"thinking-token-count-2026-05-13", "effort-2025-11-24",
}

// xhighModels and maxModels take the efforts above high, by the API's effort page
// (platform.claude.com/docs/en/build-with-claude/effort): xhigh and max on the first, max
// alone on the second. Any other Claude model gets low, medium and high.
var (
	xhighModels = []string{
		"claude-fable-5", "claude-mythos-5", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5",
		"claude-opus-4-8", "claude-opus-4-7",
	}
	maxModels = []string{"claude-mythos-preview", "claude-opus-4-6", "claude-sonnet-4-6"}
)

// efforts are the output_config efforts a model takes.
func efforts(model string) []string {
	if !strings.HasPrefix(model, "claude-") {
		return nil
	}
	family := datedModel.ReplaceAllString(model, "")
	isFamily := func(prefix string) bool { return strings.HasPrefix(family, prefix) }
	switch {
	case slices.ContainsFunc(xhighModels, isFamily):
		return []string{"low", "medium", "high", "xhigh", "max"}
	case slices.ContainsFunc(maxModels, isFamily):
		return []string{"low", "medium", "high", "max"}
	}
	return []string{"low", "medium", "high"}
}

// defaultEffort is the API's own default for a model that takes an effort.
func defaultEffort(model string) string {
	if efforts(model) == nil {
		return ""
	}
	return "high"
}

// datedModel is a model name pinned to a snapshot date, which is the same model.
var datedModel = regexp.MustCompile(`-\d{8}$`)

func takesSystemTurns(models []string, model string) bool {
	return slices.Contains(models, datedModel.ReplaceAllString(model, ""))
}

// Client exposes the underlying SDK client.
func (l *LLM) Client() *anthropic.Client { return &l.client }

// Host is the host requests go to, the default endpoint's included, as openaicompat.LLM.Host
// says it, so a log line names where a call was served.
func (l *LLM) Host() string { return llm.HostOf(l.baseURL) }

// Provider is the stable provider name used in stats.
func (l *LLM) Provider() string { return ProviderName }

// Model is the model identifier used in stats.
func (l *LLM) Model() string { return l.model }

// Capabilities is what this model accepts.
func (l *LLM) Capabilities() llm.Capabilities { return l.capabilities }

// Create asks for one response and returns the stream it arrives on.
func (l *LLM) Create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if len(params.Input) == 0 {
		return nil, stack.Wrap(errors.New("anthropic: a request needs at least one input message"))
	}
	if err := l.capabilities.Validate(params); err != nil {
		return nil, stack.Wrap(fmt.Errorf("anthropic: %w", err))
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, stack.Wrap(errors.New("anthropic: provider is closed"))
	}
	requestCtx, cancel := context.WithTimeout(keypool.Sending(ctx), cmp.Or(params.Timeout, defaultTimeout))
	id := l.nextID.Add(1)
	l.inFlight[id] = cancel
	l.mu.Unlock()

	upstream := l.client.Messages.NewStreaming(requestCtx, l.params(params), passedOn(params.Anthropic)...)
	if err := upstream.Err(); err != nil {
		_ = upstream.Close()
		cancel()
		l.forget(id)
		return nil, stack.Wrap(err)
	}
	return llm.NewStream(
		llm.StreamOptions{ResponseID: params.ID, Provider: ProviderName, Model: l.model},
		&puller{llm: l, id: id, upstream: upstream, cancel: cancel, ctx: requestCtx},
	), nil
}

// Close abandons everything in flight.
func (l *LLM) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	cancels := make([]context.CancelFunc, 0, len(l.inFlight))
	for _, cancel := range l.inFlight {
		cancels = append(cancels, cancel)
	}
	l.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	return nil
}

func (l *LLM) forget(id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inFlight, id)
}

// puller turns the Messages stream into what a Stream reports.
type puller struct {
	llm      *LLM
	id       uint64
	upstream *ssestream.Stream[anthropic.MessageStreamEventUnion]
	cancel   context.CancelFunc
	// ctx is the request's, which names the key it went out on (keypool.Sending).
	ctx context.Context

	// usage is what the stream has reported so far. message_start carries the prompt and
	// message_delta the running totals, so each frame only overwrites what it states.
	usage anthropic.MessageDeltaUsage
	// written1h is the part of the cache write kept for an hour, which only message_start
	// breaks out.
	written1h int64
	// counted is a message_delta read: message_start's output count is about 1, and only a
	// delta's is what the response generated.
	counted bool
	err     error
	done    bool

	// thinking is the thinking block being streamed, recorded when it stops: a block cut
	// off before its signature cannot be sent back.
	thinking     *llm.ReasoningBlock
	thinkingText strings.Builder
	// calls, text and last are where the response stands: the tool calls begun, the bytes
	// of text written and the type of the latest block. A block is recorded at that place.
	calls int
	text  int
	last  string
	// textAt is where the latest text block began, so one that ends empty is noticed: a
	// replay has no block to put back for it.
	textAt int
	// unreplayable is a response laid out as a replay cannot rebuild it from one text and
	// its calls (replayable); no block from that point on is recorded.
	unreplayable bool
	// held are the blocks after a tool call, recorded only once the response ends: text
	// arriving after a call is put back before the calls, inside the prefix they were signed
	// with, so it withholds them all.
	held []llm.ReasoningBlock
	// argued is whether the tool call being streamed has had arguments.
	argued bool
}

// keep records a finished block, or holds it until the end when it follows a tool call.
func (p *puller) keep(w *llm.ResponseWriter, block llm.ReasoningBlock) {
	if block.AfterToolCalls > 0 {
		p.held = append(p.held, block)
		return
	}
	w.ReasoningBlock(block)
}

// place marks where a block of thinking starting now stands: after the text written so far
// while no tool call has started, after the calls otherwise (a replay puts all the text
// before the calls).
func (p *puller) place() llm.ReasoningBlock {
	if p.calls > 0 {
		return llm.ReasoningBlock{AfterToolCalls: p.calls}
	}
	return llm.ReasoningBlock{AfterText: p.text}
}

// replayable reports whether a text block starting now still leaves the response one a
// replay rebuilds exactly. The socket carries a turn's text as one string ahead of its calls,
// so text after a call, or two text blocks with no thinking between them to split them, would
// come back moved or merged, and thinking after them would be sent with a prefix Claude never
// wrote.
func (p *puller) replayable() bool {
	return p.calls == 0 && p.last != "text"
}

// Advance reads one event and records what it carried.
func (p *puller) Advance(w *llm.ResponseWriter) bool {
	if p.done {
		return false
	}
	if !p.upstream.Next() {
		p.finish(w)
		return false
	}

	event := p.upstream.Current()
	switch event.Type {
	case "message_start":
		usage := event.Message.Usage
		p.written1h = usage.CacheCreation.Ephemeral1hInputTokens
		p.record(w, anthropic.MessageDeltaUsage{
			InputTokens:              usage.InputTokens,
			CacheCreationInputTokens: usage.CacheCreationInputTokens,
			CacheReadInputTokens:     usage.CacheReadInputTokens,
			OutputTokens:             usage.OutputTokens,
			OutputTokensDetails:      usage.OutputTokensDetails,
		})
	case "content_block_start":
		switch block := event.ContentBlock; block.Type {
		case "text":
			p.unreplayable = p.unreplayable || !p.replayable()
			p.textAt = p.text
			if p.calls > 0 {
				p.held = nil
			}
		case "tool_use":
			w.FunctionCall(event.Index, block.ID, block.Name, "", "")
			p.calls++
			p.argued = false
		case "thinking":
			if !p.unreplayable {
				placed := p.place()
				p.thinking = &placed
				p.thinkingText.Reset()
			}
		case "redacted_thinking":
			p.unreplayable = p.unreplayable || block.Data == ""
			if !p.unreplayable {
				placed := p.place()
				placed.Redacted = block.Data
				p.keep(w, placed)
			}
		}
		p.last = string(event.ContentBlock.Type)
	case "content_block_stop":
		switch {
		case p.last == "text" && p.text == p.textAt:
			p.unreplayable = true
		case p.last == "tool_use" && !p.argued:
			// A call that takes nothing streams no arguments; replayed, it needs an object.
			w.FunctionCall(event.Index, "", "", "{}", "")
		}
		// A block that cannot be sent back leaves a gap, and the thinking sent back has to
		// be an unbroken run: none after it is kept.
		if p.thinking != nil {
			if p.thinking.Signature == "" {
				p.unreplayable = true
			} else {
				p.thinking.Text = p.thinkingText.String()
				p.keep(w, *p.thinking)
			}
		}
		p.thinking = nil
	case "content_block_delta":
		switch delta := event.Delta; delta.Type {
		case "text_delta":
			w.OutputText(delta.Text)
			p.text += len(delta.Text)
		case "thinking_delta":
			w.ReasoningText(delta.Thinking)
			if p.thinking != nil {
				p.thinkingText.WriteString(delta.Thinking)
			}
		case "signature_delta":
			if p.thinking != nil {
				p.thinking.Signature = delta.Signature
			}
		case "input_json_delta":
			w.FunctionCall(event.Index, "", "", delta.PartialJSON, "")
			p.argued = p.argued || delta.PartialJSON != ""
		}
	case "message_delta":
		p.counted = true
		p.record(w, event.Usage)
		if reason := incomplete(event.Delta.StopReason); reason != "" {
			w.Incomplete(reason)
		}
	}
	return true
}

// record folds a usage frame into what the response has used. Anthropic counts the cached
// and the written parts of the prompt apart from input_tokens; the router counts the whole
// prompt, with those parts as details of it.
func (p *puller) record(w *llm.ResponseWriter, frame anthropic.MessageDeltaUsage) {
	if frame.InputTokens > 0 {
		p.usage.InputTokens = frame.InputTokens
	}
	if frame.CacheCreationInputTokens > 0 {
		p.usage.CacheCreationInputTokens = frame.CacheCreationInputTokens
	}
	if frame.CacheReadInputTokens > 0 {
		p.usage.CacheReadInputTokens = frame.CacheReadInputTokens
	}
	if frame.OutputTokens > 0 {
		p.usage.OutputTokens = frame.OutputTokens
	}
	if frame.OutputTokensDetails.ThinkingTokens > 0 {
		p.usage.OutputTokensDetails = frame.OutputTokensDetails
	}
	w.Usage(llm.Usage{
		InputTokens: p.usage.InputTokens + p.usage.CacheCreationInputTokens + p.usage.CacheReadInputTokens,
		InputTokensDetails: llm.InputTokensDetails{
			CachedTokens:       p.usage.CacheReadInputTokens,
			CacheWriteTokens:   p.usage.CacheCreationInputTokens,
			CacheWrite1hTokens: p.written1h,
		},
		OutputTokens:        p.usage.OutputTokens,
		OutputTokensDetails: llm.OutputTokensDetails{ReasoningTokens: p.usage.OutputTokensDetails.ThinkingTokens},
		OutputUnfinished:    !p.counted,
	})
}

// Err is the provider failure that ended the stream, if there was one.
func (p *puller) Err() error { return stack.Wrap(p.err) }

// Close abandons the response. The upstream is released by the goroutine reading it.
func (p *puller) Close() error {
	p.cancel()
	return nil
}

// finish releases the upstream and works out what ended it.
func (p *puller) finish(w *llm.ResponseWriter) {
	p.done = true
	for _, block := range p.held {
		w.ReasoningBlock(block)
	}
	switch err := p.upstream.Err(); {
	case err == nil:
	case errors.Is(err, context.Canceled):
		// A cancelled stream is barge-in or shutdown, not a provider failure.
		w.Cancelled()
	case errors.Is(err, context.DeadlineExceeded):
		// Ours or the caller's: the provider billed what it generated until then.
		w.TimedOut()
		p.err = err
	default:
		p.err = named(p.ctx, err)
	}
	p.upstream.Close()
	p.cancel()
	p.llm.forget(p.id)
}

// named keeps the error type Anthropic gave a failure inside a stream. The types that name its
// own side are transient: overloaded, rate limited, timed out or failed on its side. Every
// other type (an invalid request, credentials, permission, billing) is the request's own. A rate
// limit is counted on the key the request under ctx went out on, as a 429 before the stream
// began is.
func named(ctx context.Context, err error) error {
	refused, ok := errors.AsType[*anthropic.Error](err)
	if !ok || refused.Type() == "" {
		return err
	}
	transient := false
	switch refused.Type() {
	case anthropic.ErrorTypeRateLimitError:
		keypool.RateLimitedInStream(ctx)
		transient = true
	case anthropic.ErrorTypeOverloadedError, anthropic.ErrorTypeTimeoutError, anthropic.ErrorTypeAPIError:
		transient = true
	}
	// An error event arrives on a stream that opened with a 200, which says nothing of why it
	// failed: only a refusal's own status does.
	failure := &llm.ProviderFailure{Err: err, Transient: transient, Code: string(refused.Type())}
	if refused.StatusCode >= http.StatusBadRequest {
		failure.Status = refused.StatusCode
	}
	return failure
}

// incomplete translates a stop reason into why a response stopped early, returning empty
// for the model having finished or stopped to call a tool.
func incomplete(reason anthropic.StopReason) string {
	switch reason {
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		return llm.ReasonMaxOutputTokens
	case anthropic.StopReasonRefusal:
		return llm.ReasonContentFilter
	// The models after Claude 5.5 stop with this reason when their answer could not be held to
	// a structured output schema or a strict tool's input schema.
	case "schema_enforcement_failed":
		return llm.ReasonSchemaFailed
	default:
		return ""
	}
}

// passedOn sends the caller's betas this package supports, and its thinking and
// context_management objects as given. The driver never sets either itself, and the SDK's
// Messages params have no field for context_management.
func passedOn(asked llm.AnthropicParams) []option.RequestOption {
	var options []option.RequestOption
	var kept []string
	for _, beta := range asked.Betas {
		if slices.Contains(betas, beta) {
			kept = append(kept, beta)
		}
	}
	if len(kept) > 0 {
		options = append(options, option.WithHeader("anthropic-beta", strings.Join(kept, ",")))
	}
	if asked.Thinking != nil {
		thinking := maps.Clone(asked.Thinking)
		if thinking["display"] == "updates" { // needs thinking-display-updates, never passed on
			delete(thinking, "display")
		}
		options = append(options, option.WithJSONSet("thinking", thinking))
	}
	if asked.ContextManagement != nil {
		options = append(options, option.WithJSONSet("context_management", asked.ContextManagement))
	}
	return options
}

// maxTokens is the output cap a request goes out with.
func maxTokens(request llm.ResponseParams) int64 {
	if request.MaxOutputTokens > 0 {
		return int64(request.MaxOutputTokens)
	}
	return defaultMaxTokens
}

// maxImageTokens is the most one image costs on the high-resolution tier of Claude 4.7 and later:
// https://platform.claude.com/docs/en/build-with-claude/vision
const maxImageTokens = 4_784

// mostImageTokens counts every image at that figure, since Claude has no detail setting that costs less.
func mostImageTokens(llm.ImagePart) int64 { return maxImageTokens }

// MostBilled is the most Anthropic may bill for one response to request. It assumes the whole
// output cap is written and every prompt token is a cache write, which costs more than a plain
// input token. When the request asks for a one hour TTL, the tools and the system prompt are
// written at the hour rate. In explicit mode the conversation is not cached and bills as plain
// input.
func (l *LLM) MostBilled(request llm.ResponseParams) pricing.Quantities {
	input := openaicompat.StrictToolOrder(request.Input)
	leading := 0
	for leading < len(input) && input[leading].Role == llm.System {
		leading++
	}
	prefix := llm.ComposeWith(llm.ResponseParams{Instructions: request.Instructions, Tools: request.Tools, Input: input[:leading]}, mostImageTokens).Total()
	conversation := llm.ComposeWith(request, mostImageTokens).Total() - prefix
	most := pricing.Quantities{pricing.OutputTokens: maxTokens(request)}
	prefixMeter, conversationMeter := pricing.CacheWriteInputTokens, pricing.CacheWriteInputTokens
	if request.PromptCacheOptions.TTL == time.Hour {
		prefixMeter = pricing.CacheWrite1hInputTokens
	}
	if request.PromptCacheOptions.Mode == llm.CacheExplicit {
		conversationMeter = pricing.InputTokens
	}
	if prefix > 0 {
		most[prefixMeter] += prefix
	}
	if conversation > 0 {
		most[conversationMeter] += conversation
	}
	return most
}

// params builds the Messages request from the Responses-shaped one.
func (l *LLM) params(request llm.ResponseParams) anthropic.MessageNewParams {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(l.model),
		MaxTokens: maxTokens(request),
	}
	if request.Instructions != "" {
		params.System = append(params.System, anthropic.TextBlockParam{Text: request.Instructions})
	}
	// Only a named effort goes out: unnamed, the API applies its own (DefaultEffort).
	if effort := request.Reasoning.Effort; effort != "" {
		params.OutputConfig.Effort = anthropic.OutputConfigEffort(effort)
	}
	if schema := l.capabilities.Schema(request.Text); schema != nil {
		params.OutputConfig.Format = anthropic.JSONOutputFormatParam{Schema: schema.Schema}
	}

	input := openaicompat.StrictToolOrder(request.Input)
	// System turns that open the input join the system prompt.
	for len(input) > 0 && input[0].Role == llm.System {
		if text := messageText(input[0]); text != "" {
			params.System = append(params.System, anthropic.TextBlockParam{Text: text})
		}
		input = input[1:]
	}
	for i, message := range input {
		if message.Role == llm.System && (l.systemTurns || message.Relayed && l.relayedSystemTurns) && systemTurnFits(params.Messages, input[i+1:]) {
			params.Messages = appendSystem(params.Messages, message)
			continue
		}
		params.Messages = appendMessage(params.Messages, message)
	}

	for _, tool := range request.Tools {
		definition := anthropic.ToolParam{
			Name:        tool.Name,
			InputSchema: inputSchema(tool.Parameters),
		}
		if tool.Description != "" {
			definition.Description = param.NewOpt(tool.Description)
		}
		if tool.DeferLoading {
			definition.DeferLoading = param.NewOpt(true)
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &definition})
	}
	switch request.ToolChoice {
	case "auto":
		params.ToolChoice = anthropic.ToolChoiceUnionParam{OfAuto: &anthropic.ToolChoiceAutoParam{}}
	case "none":
		params.ToolChoice = anthropic.ToolChoiceUnionParam{OfNone: &anthropic.ToolChoiceNoneParam{}}
	case "required":
		// The unforcedToolModels never get here: Validate refuses required for them, which is
		// still better than answering it as auto.
		params.ToolChoice = anthropic.ToolChoiceUnionParam{OfAny: &anthropic.ToolChoiceAnyParam{}}
	}

	breakpoints(&params, request.PromptCacheOptions)
	return params
}

// maxBreakpoints is how many cache_control markers Anthropic accepts in one request.
const maxBreakpoints = 4

// breakpoints marks where the prefix of this request is cached: after the tools, after the
// system prompt, at the end of the previous request, and at the end of this one.
//
// The last is what the next round of a tool loop reads; the previous one is where the last
// request wrote, which a read finds even when this round added more blocks than the
// API looks back over for an earlier entry. Explicit mode marks only the tools and the
// system prompt. A prefix shorter than the model's minimum is not cached, without error.
//
// An hour-long TTL applies to the tools and the system prompt only: the conversation changes
// every turn, and Anthropic refuses a longer-lived breakpoint after a shorter one.
func breakpoints(params *anthropic.MessageNewParams, policy llm.PromptCacheOptions) {
	marks := 0
	mark := func(control *anthropic.CacheControlEphemeralParam, ttl anthropic.CacheControlEphemeralTTL) {
		if control == nil || marks == maxBreakpoints {
			return
		}
		*control = anthropic.NewCacheControlEphemeralParam()
		control.TTL = ttl
		marks++
	}
	var prefixTTL anthropic.CacheControlEphemeralTTL
	if policy.TTL == time.Hour {
		prefixTTL = anthropic.CacheControlEphemeralTTLTTL1h
	}
	if n := len(params.Tools); n > 0 {
		mark(params.Tools[n-1].GetCacheControl(), prefixTTL)
	}
	if n := len(params.System); n > 0 {
		mark(&params.System[n-1].CacheControl, prefixTTL)
	}
	if policy.Mode == llm.CacheExplicit {
		return
	}
	last := lastMarkable(params.Messages)
	if previous := previousTurn(params.Messages); previous >= 0 && previous != last {
		mark(lastBlock(params.Messages[previous]), "")
	}
	if last >= 0 {
		mark(lastBlock(params.Messages[last]), "")
	}
}

// previousTurn is the index of the last user turn before the latest assistant turn, which is
// where the request that turn answered ended, or -1 when there was none. A system message
// between them is passed over: it is never marked (lastMarkable).
func previousTurn(messages []anthropic.MessageParam) int {
	assistant := false
	for i := len(messages) - 1; i >= 0; i-- {
		switch {
		case messages[i].Role == anthropic.MessageParamRoleAssistant:
			assistant = true
		case messages[i].Role == anthropic.MessageParamRoleSystem:
		case assistant:
			return i
		}
	}
	return -1
}

// lastMarkable is the index of the last message a breakpoint may go on, or -1. A system
// message in the conversation is not one: what it says is for this turn of the reply, and
// the cached prefix is what comes before it.
func lastMarkable(messages []anthropic.MessageParam) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != anthropic.MessageParamRoleSystem {
			return i
		}
	}
	return -1
}

func lastBlock(message anthropic.MessageParam) *anthropic.CacheControlEphemeralParam {
	if len(message.Content) == 0 {
		return nil
	}
	return message.Content[len(message.Content)-1].GetCacheControl()
}

// systemTurnFits reports whether a system message can go here as one: the API takes it only
// straight after a user turn, and only last or before the assistant's turn. Anywhere else it
// is told on the user's side.
func systemTurnFits(before []anthropic.MessageParam, after []llm.Message) bool {
	n := len(before)
	if n == 0 || before[n-1].Role != anthropic.MessageParamRoleUser && before[n-1].Role != anthropic.MessageParamRoleSystem {
		return false
	}
	if before[n-1].Role == anthropic.MessageParamRoleSystem && (n < 2 || before[n-2].Role != anthropic.MessageParamRoleUser) {
		return false
	}
	for _, next := range after {
		// A turn sent as nothing is not there to follow the system message.
		if next.Role == llm.System || rendersEmpty(next) {
			continue
		}
		return next.Role == llm.Assistant
	}
	return true
}

// rendersEmpty reports whether appendMessage sends nothing for a message, as it does for one
// with no text, image or tool call: an empty turn is a 400.
func rendersEmpty(message llm.Message) bool {
	if message.Role == llm.ToolResult || len(message.ToolCalls) > 0 || message.HasImage() {
		return false
	}
	return messageText(message) == ""
}

// appendSystem adds a system message, joined to one just before it.
func appendSystem(messages []anthropic.MessageParam, message llm.Message) []anthropic.MessageParam {
	text := messageText(message)
	if text == "" {
		return messages
	}
	block := anthropic.NewTextBlock(text)
	if n := len(messages); n > 0 && messages[n-1].Role == anthropic.MessageParamRoleSystem {
		messages[n-1].Content = append(messages[n-1].Content, block)
		return messages
	}
	return append(messages, anthropic.MessageParam{Role: anthropic.MessageParamRoleSystem, Content: []anthropic.ContentBlockParamUnion{block}})
}

// appendMessage adds one turn, merging it into the turn before when both are the same
// side's, since a tool call's results and what the caller said after them are one user
// turn to the API.
func appendMessage(messages []anthropic.MessageParam, message llm.Message) []anthropic.MessageParam {
	role := anthropic.MessageParamRoleUser
	var blocks []anthropic.ContentBlockParamUnion
	switch message.Role {
	case llm.Assistant:
		role = anthropic.MessageParamRoleAssistant
		text := messageText(message)
		var calls []anthropic.ContentBlockParamUnion
		for _, call := range message.ToolCalls {
			arguments := json.RawMessage(call.Arguments)
			if !json.Valid(arguments) {
				arguments = json.RawMessage("{}")
			}
			calls = append(calls, anthropic.NewToolUseBlock(call.ID, arguments, call.Name))
		}
		if text != "" || len(calls) > 0 {
			blocks = withThinking(text, calls, message.ReasoningBlocks)
		}
	case llm.ToolResult:
		result := anthropic.ToolResultBlockParam{ToolUseID: message.ToolCallID}
		if text := messageText(message); text != "" {
			result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{OfText: &anthropic.TextBlockParam{Text: text}})
		}
		for _, part := range message.Parts {
			if part.Image != nil {
				result.Content = append(result.Content, anthropic.ToolResultBlockParamContentUnion{OfImage: image(*part.Image)})
			}
		}
		blocks = append(blocks, anthropic.ContentBlockParamUnion{OfToolResult: &result})
	default:
		if len(message.Parts) == 0 {
			if message.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(message.Content))
			}
			break
		}
		for _, part := range message.Parts {
			switch {
			case part.Image != nil:
				blocks = append(blocks, anthropic.ContentBlockParamUnion{OfImage: image(*part.Image)})
			case part.Text != "":
				blocks = append(blocks, anthropic.NewTextBlock(part.Text))
			}
		}
	}
	// An empty turn is a 400, and says nothing anyway.
	if len(blocks) == 0 {
		return messages
	}
	if n := len(messages); n > 0 && messages[n-1].Role == role {
		messages[n-1].Content = append(messages[n-1].Content, blocks...)
		return messages
	}
	return append(messages, anthropic.MessageParam{Role: role, Content: blocks})
}

// withThinking lays out an assistant turn with its thinking back where the model wrote it:
// a block before any call goes after the bytes of text that preceded it (AfterText), which
// splits the text into the blocks it came as, and a block after a call goes straight after
// that call. The API refuses a turn whose thinking was moved, edited or left out between two
// kept blocks, so an unsigned block or another provider's (which it refuses too) is all it drops. Positions
// are checked where they arrive (the socket's respond frame); the bounds here only keep a
// slice in range.
func withThinking(text string, calls []anthropic.ContentBlockParamUnion, thinking []llm.ReasoningBlock) []anthropic.ContentBlockParamUnion {
	out := make([]anthropic.ContentBlockParamUnion, 0, 1+len(calls)+len(thinking))
	written, next := 0, 0
	writeText := func(upTo int) {
		if upTo = min(upTo, len(text)); upTo > written {
			out = append(out, anthropic.NewTextBlock(text[written:upTo]))
			written = upTo
		}
	}
	think := func(after int) {
		for ; next < len(thinking) && min(thinking[next].AfterToolCalls, len(calls)) <= after; next++ {
			block := thinking[next]
			if block.Redacted == "" && (block.Signature == "" || block.Signature == llm.PlainSignature ||
				strings.HasPrefix(block.Signature, llm.OpenAISignaturePrefix)) {
				continue
			}
			if after == 0 {
				writeText(block.AfterText)
			}
			if block.Redacted != "" {
				out = append(out, anthropic.NewRedactedThinkingBlock(block.Redacted))
			} else {
				out = append(out, anthropic.NewThinkingBlock(block.Signature, block.Text))
			}
		}
	}
	think(0)
	writeText(len(text))
	for i, call := range calls {
		out = append(out, call)
		think(i + 1)
	}
	return out
}

func image(part llm.ImagePart) *anthropic.ImageBlockParam {
	if part.URL != "" {
		return &anthropic.ImageBlockParam{Source: anthropic.ImageBlockParamSourceUnion{OfURL: &anthropic.URLImageSourceParam{URL: part.URL}}}
	}
	mime := part.MIME
	if mime == "" {
		mime = "image/jpeg"
	}
	return &anthropic.ImageBlockParam{Source: anthropic.ImageBlockParamSourceUnion{OfBase64: &anthropic.Base64ImageSourceParam{
		Data:      base64.StdEncoding.EncodeToString(part.Data),
		MediaType: anthropic.Base64ImageSourceMediaType(mime),
	}}}
}

// inputSchema carries a tool's JSON Schema whole. Only properties and required have fields
// of their own; the rest of the schema rides along as extra fields.
func inputSchema(schema map[string]any) anthropic.ToolInputSchemaParam {
	rendered := anthropic.ToolInputSchemaParam{ExtraFields: map[string]any{}}
	for key, value := range schema {
		switch key {
		case "type":
		case "properties":
			rendered.Properties = value
		case "required":
			if names, ok := value.([]string); ok {
				rendered.Required = names
				continue
			}
			rendered.ExtraFields[key] = value
		default:
			rendered.ExtraFields[key] = value
		}
	}
	return rendered
}

func messageText(message llm.Message) string {
	if message.Content != "" {
		return message.Content
	}
	return llm.TextOf(message.Parts)
}

// lazyVertexTokenSource resolves Google Application Default Credentials on first Token()
// call rather than inside newMessages(), so registry readiness probes never block on the GCE
// metadata server and never cache an ADC discovery failure in Registry.ReadyAs.
type lazyVertexTokenSource struct {
	mu     sync.Mutex
	source oauth2.TokenSource
}

func (l *lazyVertexTokenSource) Token() (*oauth2.Token, error) {
	l.mu.Lock()
	ts := l.source
	l.mu.Unlock()
	if ts == nil {
		creds, err := google.FindDefaultCredentials(context.Background(), vertexScope)
		if err != nil {
			l.mu.Lock()
			ts = l.source
			l.mu.Unlock()
			if ts == nil {
				return nil, stack.Wrap(fmt.Errorf("anthropic: vertex credentials: %w", err))
			}
		} else {
			ts = creds.TokenSource
			l.mu.Lock()
			if l.source == nil {
				l.source = ts
			} else {
				ts = l.source
			}
			l.mu.Unlock()
		}
	}
	return ts.Token()
}
