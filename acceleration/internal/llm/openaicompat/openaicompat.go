// Package openaicompat implements the llm contract over an OpenAI-compatible chat
// completions endpoint.
//
// Baseten's Model APIs, a vLLM deployment and Google's compatibility shim all speak the
// same protocol, so they share one implementation and differ only in base URL, credentials
// and whatever extra request fields they understand. Each provider package wraps this one
// with its own name, defaults and environment variables.
//
// The contract above this is shaped like the Responses API, and chat completions is the
// older and smaller of the two. What it cannot express -- a stored response to continue
// from, a cache key the provider has no field for, a conversation held by the provider --
// is dropped rather than approximated, and the capabilities this reports say so.
package openaicompat

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/openai/openai-go/v3/shared"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// defaultTimeout bounds one response. A conversational turn that takes this long has
// already failed as far as the listener is concerned.
const defaultTimeout = 2 * time.Minute

// defaultFirstTokenTimeout ends a request to a server that hangs, when the request may take
// longer than defaultTimeout. It is longer than that, for a model that thinks without showing it.
const defaultFirstTokenTimeout = 3 * time.Minute

// replyTokens is the longest reply any model is documented to write: OpenAI's GPT-5 has
// "128,000 max output tokens" (https://developers.openai.com/api/docs/models/gpt-5). The router
// puts no maximum on max_output_tokens, and an endpoint may ignore the one it is sent, so the
// bound on what one response streams is taken from the models instead.
const replyTokens = 128_000

// maxAnswerBytes is the most answer, thinking and tool call text one response may stream.
// English takes about four bytes a token. 32 bytes a token also covers scripts of three or four
// bytes a character and tokens of long whitespace or code runs. A response past the limit is cut
// short, as a token cap would have cut it.
const maxAnswerBytes = replyTokens * 32

// maxStreamBytes is the most bytes the response body may hold. It is maxAnswerBytes plus 512
// bytes a token for the JSON around each piece of text; one token a chunk takes about 200 of
// them. It also stops what Advance never sees, such as blank lines that never make an event.
// An event whose data lines never end is cut sooner, by eventLimit.
const maxStreamBytes = maxAnswerBytes + replyTokens*512

// chunkBytes is the least that each choice in a chunk and each tool call fragment counts toward
// the limit, whatever they carry. A provider can send one byte at a time, and the response holds
// every piece it sends. At 24, the longest reply sent one token a chunk still fits, with a
// quarter of the limit to spare.
const chunkBytes = 24

// maxEventBytes is the most one event of the stream may hold. The SDK keeps a whole event in
// memory before it decodes it, and data lines with no blank line between them join into one
// event. An event never needs more than the answer limit: a real reply sent in one event stays
// well under maxAnswerBytes, even once escaped in JSON.
const maxEventBytes = maxAnswerBytes

// maxEventValues is the most JSON values one event may hold. It counts each '{', '[' and ','
// outside strings. The SDK decodes every value into a struct that takes far more memory than the
// bytes it arrived in, so an event under maxEventBytes could still use far more memory than the
// answer limit. params asks for one choice and no logprobs, so a real chunk holds about 20
// values, and one that opens 200 tool calls at once about 1,400. Braces and quotes inside a
// string, such as a tool call's arguments, are not counted.
const maxEventValues = 4096

// callBytes is what each new tool call counts toward the limit on top of its text. A provider can
// open a call with a fragment of a few bytes, and the response holds a record for each call, with
// a generated id. 256 bytes is about the size of that record. That keeps the memory of the calls
// near the limit, and no real reply opens enough calls to reach it.
const callBytes = 256

// errorBytes is how much of an error's body is read. The SDK reads all of it to find the
// message, which is a short JSON object, and withBody shows its first 2048 bytes; a body
// longer than this is not a message anyone reads.
const errorBytes = 16 << 10

// rawBytes is how much of the stream the debug log line shows.
const rawBytes = 64 << 10

// reasoningField is where models that think stream it. It is not part of the OpenAI
// schema, so it arrives as an extra field rather than on the delta struct.
const reasoningField = "reasoning_content"

// replayedReasoningField is where vLLM's chat templates read an earlier turn's thinking.
const replayedReasoningField = "reasoning"

// costTicksField is where xAI puts what a completion cost it, beside the token counts, in
// ticks of which ticksPerMicro make a millionth of a dollar.
const (
	costTicksField = "cost_in_usd_ticks"
	ticksPerMicro  = 10_000
)

// A signing provider nests its signature under extra_content, keyed by vendor. Gemini is
// the one that does, and it refuses a replayed call that comes back without it.
const (
	signatureField  = "extra_content"
	signatureVendor = "google"
	signatureName   = "thought_signature"
)

// Options configures a provider served over an OpenAI-compatible endpoint.
type Options struct {
	// Provider is the stable name used in stats, e.g. "deepseek".
	Provider string
	// Model is the identifier sent upstream, e.g. "deepseek-ai/DeepSeek-V4-Flash-0731".
	Model string
	// StatsModel is the shorter name recorded in stats. It defaults to Model, which is
	// what a provider serving one model per name wants.
	StatsModel string
	APIKey     string
	// KeyVar is the variable the provider reads its keys from, under which a refusal of a key
	// passed in that was never read from a variable, such as a customer's own, is counted. Keys
	// read from a variable are counted under that one.
	KeyVar string
	// BaseURL is the endpoint root, up to and including /v1.
	BaseURL string
	// Capabilities is what this model accepts. Store and Conversations are forced off,
	// because chat completions has nowhere to put them, and so is PromptCacheKey unless
	// CacheKeyField or CacheKeyHeader says where this provider takes it.
	Capabilities llm.Capabilities
	// CacheKeyField is the body field a request's PromptCacheKey is sent in, for a provider
	// that caches by a key outside the chat completions schema, such as xAI's
	// prompt_cache_key.
	CacheKeyField string
	// CacheKeyHeader is the header a request's PromptCacheKey is sent in, for a provider
	// that routes by it, such as Baseten's x-session-affinity. Such a header pins every
	// request sharing the key to one replica, so the key has to name one conversation.
	CacheKeyHeader string
	// RequestFields builds the request fields outside the OpenAI schema, such as a vLLM
	// chat template's arguments or a reasoning effort the endpoint spells its own way.
	// It is given the effort already resolved against the model's capabilities.
	RequestFields func(params llm.ResponseParams, effort string) map[string]any
	// UnsignedCall is the signature sent with a replayed turn of calls the provider never
	// signed, such as calls another model made before a fallback, for a provider that
	// refuses them unsigned.
	UnsignedCall string
	// ThoughtChannel is set for a model that writes its thinking into the answer as
	// Gemma's thought channel, so it is reported as thinking and never spoken.
	ThoughtChannel bool
	// ToolCallText is set for a model whose server can hand its native tool-call syntax back
	// as text, as vLLM does with Gemma 4, so a call written as text is still made and never
	// spoken.
	ToolCallText bool
	// ReplayReasoning sends each earlier assistant turn's thinking back with it, for a model
	// trained on conversations that kept it.
	ReplayReasoning bool
	// ReasoningBlocks reports whether a request thinks in plain text the model reads back: its
	// thinking before the answer is then reported as one PlainSignature block, and such blocks
	// on earlier turns are sent back in reasoning_content. It is given the effort already
	// resolved against the model's capabilities. Nil means never.
	ReasoningBlocks func(params llm.ResponseParams, effort string) bool
	// SystemTurnsAsUser sends a system message that comes after the conversation has started
	// as a user message, for a server whose chat template refuses a system turn anywhere but
	// first, or lifts it into the system prompt, which would change the prefix every turn.
	SystemTurnsAsUser bool
	// StrictRoles shapes the conversation for a server that renders the weights' own chat
	// template as it stands, such as vLLM or llama.cpp serving whatever a customer trained:
	// there is one system message, first, with any others before the conversation joined into
	// it and any after it sent as the user's (SystemTurnsAsUser); user turns that would follow
	// one another are joined into one; and a turn that called tools always carries content,
	// empty when the model said nothing. Mistral's templates refuse the conversation otherwise:
	// Mistral 7B v0.3's raises on a system message after the first and on two user turns in a
	// row, and Mistral Small 3.2's reads the content of every assistant turn.
	StrictRoles bool
	// Keyless lets APIKey be empty, for an endpoint that takes no key. Nothing is sent in the
	// Authorization header then, not even the OPENAI_API_KEY the SDK would otherwise read from
	// the router's own environment.
	Keyless bool
	// DefaultMaxTokens is the cap sent as max_tokens on a request whose caller set none, zero
	// for none, for a server that otherwise generates until its context is full. A server that
	// refuses it as too long for the context is asked again, once, without it: a cap the caller
	// never asked for must not fail a turn that would have been answered without one.
	DefaultMaxTokens func(llm.ResponseParams) int
	// FirstTokenTimeout bounds the wait for the first token, from the moment the request is
	// sent: headers, prompt processing and all. Thinking counts as a token. A server that hangs
	// then fails the turn there, rather than after the whole timeout of the request in silence.
	// Zero is defaultFirstTokenTimeout.
	FirstTokenTimeout time.Duration
	// ResultsFollowCalls is set for a server that refuses a conversation in which anything
	// comes between a tool call and its results, as MiniMax's does with a 400: what the
	// caller said while a tool ran is moved after the results (StrictToolOrder).
	ResultsFollowCalls bool
	// Prefill opens every reply with these words, which the model continues rather than
	// repeats, such as an empty thinking block for a model that cannot be told not to
	// think. It needs a vLLM-style server that takes continue_final_message. It is asked
	// per request, and empty is none.
	Prefill func(llm.ResponseParams) string
	// Headers are sent with every request, for an endpoint that needs more than the key.
	Headers map[string]string
	// Timeout bounds one response.
	Timeout time.Duration
	// HTTPClient replaces the default transport.
	HTTPClient option.HTTPClient
	Logger     *slog.Logger
}

// LLM is a provider reached over an OpenAI-compatible endpoint.
type LLM struct {
	options Options
	client  openai.Client
	logger  *slog.Logger

	mu sync.Mutex
	// inFlight cancels the responses that have not settled, so closing the provider
	// abandons them rather than leaving them to their own timeouts.
	inFlight map[uint64]context.CancelFunc
	nextID   atomic.Uint64
	closed   bool
}

// New builds a provider. It performs no network access.
func New(options Options) (*LLM, error) {
	if options.Provider == "" {
		return nil, stack.Wrap(errors.New("openaicompat: provider name is required"))
	}
	if options.Model == "" {
		return nil, stack.Wrap(errors.New("openaicompat: model is required"))
	}
	keys := keypool.FromEnv(options.APIKey, options.KeyVar)
	if keys.Len() == 0 && !options.Keyless {
		return nil, stack.Wrap(fmt.Errorf("openaicompat: %s: api key is required", options.Provider))
	}
	options.APIKey = keys.Peek()
	if options.BaseURL == "" {
		return nil, stack.Wrap(fmt.Errorf("openaicompat: %s: base url is required", options.Provider))
	}
	if options.StatsModel == "" {
		options.StatsModel = options.Model
	}
	if options.Timeout == 0 {
		options.Timeout = defaultTimeout
	}
	if options.FirstTokenTimeout == 0 {
		options.FirstTokenTimeout = defaultFirstTokenTimeout
	}
	if options.StrictRoles {
		options.SystemTurnsAsUser = true
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	options.Capabilities.Store = false
	options.Capabilities.Conversations = false
	options.Capabilities.PromptCacheKey = options.CacheKeyField != "" || options.CacheKeyHeader != ""
	options.Capabilities.CacheTTLs = nil

	clientOptions := []option.RequestOption{
		option.WithAPIKey(options.APIKey),
		option.WithBaseURL(options.BaseURL),
		option.WithHTTPClient(keys.WrapDoer(options.HTTPClient, keypool.Bearer)),
	}
	for name, value := range options.Headers {
		clientOptions = append(clientOptions, option.WithHeader(name, value))
	}

	return &LLM{
		options:  options,
		client:   openai.NewClient(clientOptions...),
		logger:   options.Logger.With("provider", options.Provider, "model", options.StatsModel),
		inFlight: map[uint64]context.CancelFunc{},
	}, nil
}

// Host is the host requests go to, without the scheme, path or any credentials, so a log
// line can name where a model is served: Gemma's host is GEMMA_BASE_URL, which says whether
// it runs on Baseten or Nebius. Empty when the base URL does not parse.
func (l *LLM) Host() string { return llm.HostOf(l.options.BaseURL) }

// Client exposes the underlying SDK client, so anything this package does not standardise
// -- embeddings, moderation, the responses endpoint itself -- is still one call away.
func (l *LLM) Client() *openai.Client { return &l.client }

// Create asks for one response and returns the stream it arrives on.
func (l *LLM) Create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if len(params.Input) == 0 {
		return nil, stack.Wrap(fmt.Errorf("openaicompat: %s: a request needs at least one input message", l.options.Provider))
	}
	if err := l.options.Capabilities.Validate(params); err != nil {
		return nil, stack.Wrap(fmt.Errorf("openaicompat: %s: %w", l.options.Provider, err))
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, stack.Wrap(fmt.Errorf("openaicompat: %s: provider is closed", l.options.Provider))
	}
	requestCtx, cancel := context.WithTimeout(keypool.Sending(ctx), cmp.Or(params.Timeout, l.options.Timeout))
	requestCtx, firstToken, cancel := l.firstTokenDeadline(requestCtx, cancel)
	id := l.nextID.Add(1)
	l.inFlight[id] = cancel
	l.mu.Unlock()

	// The caller has been waiting since the request was sent, not since its headers came
	// back: llama.cpp and Ollama send none before the first token.
	sentAt := time.Now()
	capped := l.defaultCap(params) > 0
	upstream, err := l.open(requestCtx, params, capped)
	if err != nil && capped && lengthRefused(err) {
		l.logger.Warn("the endpoint refused the default reply cap as too long for its context, asking again without it",
			"turn", params.ID, "error", err)
		upstream, err = l.open(requestCtx, params, false)
	}
	if err != nil {
		cancel()
		l.forget(id)
		if late := context.Cause(requestCtx); errors.Is(late, errNoFirstToken) {
			err = late
		}
		return nil, stack.Wrap(err)
	}
	return llm.NewStream(
		llm.StreamOptions{
			ResponseID: params.ID,
			Provider:   l.options.Provider,
			Model:      l.options.StatsModel,
			StartedAt:  sentAt,
		},
		&puller{
			llm: l, id: id, turn: params.ID, upstream: upstream, cancel: cancel, ctx: requestCtx,
			firstToken: firstToken, debug: l.logger.Enabled(ctx, slog.LevelDebug),
			channel: l.channelSplitter(), toolText: l.toolCallSplitter(params),
			plain: l.plainBlock(params),
		},
	), nil
}

// imagesFrom labels the images a tool result returned, which follow the results as a user turn
// of their own, with the id of the call they answer.
const imagesFrom = "Images from tool result "

// errNoFirstToken is the cause a request is cancelled with when FirstTokenTimeout passes
// before its first token. It is a deadline, so it reads as a timeout and as transient.
var errNoFirstToken = fmt.Errorf("openaicompat: no first token in time: %w", context.DeadlineExceeded)

// firstTokenDeadline arms FirstTokenTimeout on a request's context. The timer it returns is
// stopped once the first token arrives, and the cancel it returns releases everything.
func (l *LLM) firstTokenDeadline(ctx context.Context, cancel context.CancelFunc) (context.Context, *time.Timer, context.CancelFunc) {
	ctx, cancelCause := context.WithCancelCause(ctx)
	timer := time.AfterFunc(l.options.FirstTokenTimeout, func() { cancelCause(errNoFirstToken) })
	return ctx, timer, func() {
		timer.Stop()
		cancelCause(context.Canceled)
		cancel()
	}
}

// open sends the request, with the default reply cap or without it, and returns its stream
// once the headers are in.
func (l *LLM) open(ctx context.Context, params llm.ResponseParams, capped bool) (*ssestream.Stream[openai.ChatCompletionChunk], error) {
	var refused error
	options := append(l.requestOptions(params, capped), option.WithMiddleware(l.sniff(&refused)))
	upstream := l.client.Chat.Completions.NewStreaming(ctx, l.params(params), options...)
	err := upstream.Err()
	if err == nil {
		err = refused
	}
	if err != nil {
		_ = upstream.Close()
		return nil, rateLimited(withBody(err))
	}
	return upstream, nil
}

// rateLimited names a 429 that refused the request before its stream began as transient, as
// named does one sent inside the stream. The client already asked again as Retry-After said,
// so a 429 here is one that outlasted that. Every other status is left as the client gave it.
func rateLimited(err error) error {
	if refused, ok := errors.AsType[*openai.Error](err); ok && refused.StatusCode == http.StatusTooManyRequests {
		return &llm.ProviderFailure{Err: err, Transient: true, Status: http.StatusTooManyRequests, Code: refused.Code}
	}
	return err
}

// defaultCap is the cap DefaultMaxTokens puts on a request the caller left uncapped, zero
// for none.
func (l *LLM) defaultCap(params llm.ResponseParams) int {
	if params.MaxOutputTokens > 0 || l.options.DefaultMaxTokens == nil {
		return 0
	}
	return max(0, l.options.DefaultMaxTokens(params))
}

// lengthRefused reports whether a server refused a request because the reply it may write
// does not fit beside the prompt, which vLLM answers with a 400 when the prompt and max_tokens
// together exceed the model's length. Only that refusal goes away without the cap: one about
// the prompt alone, such as llama.cpp's "exceeds the available context size", is the same
// without it. Servers share no code that tells the two apart (OpenAI's context_length_exceeded
// covers both), so the message is read for the reply's budget: vLLM names max_tokens or "in
// the completion", as OpenAI's own message does.
func lengthRefused(err error) bool {
	apiError, ok := errors.AsType[*openai.Error](err)
	if !ok || apiError.StatusCode != http.StatusBadRequest {
		return false
	}
	said := strings.ToLower(err.Error())
	for _, words := range []string{"max_tokens", "max_completion_tokens", "in the completion"} {
		if strings.Contains(said, words) {
			return true
		}
	}
	return false
}

// sniff refuses a 2xx whose body is not an event stream, such as a proxy's HTML page or a
// server that ignored stream:true and answered with JSON. The SDK finds no events in either
// and ends the stream cleanly, which would settle the turn as an empty answer. The type is
// trusted when it says text/event-stream. Any other type, or none, is not proof either way:
// some servers send a stream as text/plain, application/octet-stream or application/x-ndjson,
// so the body's first bytes decide. They are put back for the stream to read.
func (l *LLM) sniff(refused *error) option.Middleware {
	return func(request *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		response, err := next(request)
		if err != nil || response.Body == nil {
			return response, err
		}
		if response.StatusCode/100 != 2 {
			response.Body = struct {
				io.Reader
				io.Closer
			}{io.LimitReader(response.Body, errorBytes), response.Body}
			return response, nil
		}
		response.Body = &eventLimit{body: http.MaxBytesReader(nil, response.Body, maxStreamBytes)}
		contentType := response.Header.Get("Content-Type")
		if eventStream(contentType) {
			return response, nil
		}
		body := bufio.NewReader(response.Body)
		stream, head := opensLikeEvents(body)
		response.Body = struct {
			io.Reader
			io.Closer
		}{body, response.Body}
		// A body with nothing in it is a stream that ended before anything was sent, which the
		// stream reports as such, as it does under text/event-stream.
		if !stream && len(bytes.TrimSpace(head)) > 0 {
			*refused = &llm.ProviderFailure{Err: fmt.Errorf("openaicompat: %s: answered a streaming request with %q rather than an event stream: %s",
				l.options.Provider, contentType, bytes.TrimSpace(head[:min(len(head), 256)]))}
		}
		return response, nil
	}
}

// eventLimit fails a body once one event in it passes maxEventBytes or maxEventValues. It fails
// the way http.MaxBytesReader does, so the response ends the same way. An event ends at an empty
// line, as the SDK splits them; a line holding only a carriage return counts as empty.
type eventLimit struct {
	body io.ReadCloser
	// line and event count the bytes since the last line and event ended, and cr is whether
	// the last of them was a carriage return. values counts the event's JSON values; quoted
	// and escaped are whether a string, and an escape in it, is open. A string cannot hold a
	// line feed, so a line ends any string.
	line, event, values int
	cr, quoted, escaped bool
}

func (e *eventLimit) Read(b []byte) (int, error) {
	n, err := e.body.Read(b)
	for i, c := range b[:n] {
		if c != '\n' {
			e.line, e.event, e.cr = e.line+1, e.event+1, c == '\r'
			switch {
			case e.escaped:
				e.escaped = false
			case e.quoted:
				e.quoted, e.escaped = c != '"', c == '\\'
			case c == '"':
				e.quoted = true
			case c == '{' || c == '[' || c == ',':
				e.values++
			}
			continue
		}
		// A line feed ends the event, and the event may have passed the limit in this read. Check it
		// before the reset and stop before the line feed, so the SDK never sees the event end and
		// never decodes it.
		if e.event > maxEventBytes || e.values > maxEventValues {
			return i, &http.MaxBytesError{Limit: maxEventBytes}
		}
		if e.line == 0 || (e.line == 1 && e.cr) {
			e.event, e.values = 0, 0
		}
		e.line, e.quoted, e.escaped = 0, false, false
	}
	if e.event > maxEventBytes || e.values > maxEventValues {
		return n, &http.MaxBytesError{Limit: maxEventBytes}
	}
	return n, err
}

func (e *eventLimit) Close() error { return e.body.Close() }

// eventStream reports whether a Content-Type names an event stream. A parameter Go cannot
// parse, as in "text/event-stream; charset", does not make it something else.
func eventStream(contentType string) bool {
	media, _, err := mime.ParseMediaType(contentType)
	return media == "text/event-stream" && (err == nil || errors.Is(err, mime.ErrInvalidMediaParameter))
}

// sseFields are what a line of an event stream opens with, the comment's bare colon included.
var sseFields = []string{"data:", "event:", "id:", "retry:", ":"}

// opensLikeEvents reads as little of a body as decides whether it opens as an event stream,
// without consuming it: what has already arrived, and more only while that is not enough. It
// returns what it read.
func opensLikeEvents(body *bufio.Reader) (bool, []byte) {
	const most = 512
	n := 1
	for {
		head, err := body.Peek(n)
		if arrived, _ := body.Peek(min(body.Buffered(), most)); len(arrived) > len(head) {
			head = arrived
		}
		decided, stream := sseOpening(bytes.TrimLeft(head, " \t\r\n\ufeff"))
		if decided || err != nil || len(head) >= most {
			return decided && stream, head
		}
		n = len(head) + 1
	}
}

// sseOpening says whether start opens an event stream, and whether that is decided yet: a
// start that could still grow into a field name is not.
func sseOpening(start []byte) (decided, stream bool) {
	undecided := len(start) == 0
	for _, field := range sseFields {
		if bytes.HasPrefix(start, []byte(field)) {
			return true, true
		}
		if bytes.HasPrefix([]byte(field), start) {
			undecided = true
		}
	}
	return !undecided, false
}

// named keeps what a provider said about a failure it sent inside a stream, as an `error`
// object in an event. Providers on this API fill it in differently, so only two readings are
// trusted: an HTTP status given as its code, and the names OpenAI's own API gives its side's
// failures. A number outside the status range is the provider's own code, which TransientStatus
// does not count. A rate limit, by either reading, is counted on the key the request under ctx
// went out on, as a 429 before the stream began is.
func named(ctx context.Context, err error) error {
	sent, ok := errors.AsType[*ssestream.StreamError](err)
	if !ok {
		return err
	}
	var event struct {
		Error struct {
			Code json.RawMessage `json:"code"`
			Type string          `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(sent.Event.Data, &event) != nil {
		return err
	}
	var number int
	var code string
	if json.Unmarshal(event.Error.Code, &number) != nil {
		_ = json.Unmarshal(event.Error.Code, &code)
	}
	if number == http.StatusTooManyRequests || code == "rate_limit_exceeded" {
		keypool.RateLimitedInStream(ctx)
	}
	named := cmp.Or(code, event.Error.Type)
	switch {
	case number != 0:
		return &llm.ProviderFailure{Err: err, Transient: llm.TransientStatus(number), Status: number, Code: event.Error.Type}
	case code == "server_error" || code == "rate_limit_exceeded" || event.Error.Type == "server_error":
		return &llm.ProviderFailure{Err: err, Transient: true, Code: named}
	case code != "" || event.Error.Type != "":
		return &llm.ProviderFailure{Err: err, Code: named}
	}
	return err
}

// withBody adds the provider's own words to an API error the client could not read them
// from. Gemini answers a streaming request's error as a list, `[{"error": ...}]`, and the
// client only looks for an `error` at the top, so all it would say is the status.
func withBody(err error) error {
	var apiError *openai.Error
	if !errors.As(err, &apiError) || apiError.RawJSON() != "" || apiError.Response == nil ||
		apiError.Response.Body == nil {
		return err
	}
	body, readErr := io.ReadAll(io.LimitReader(apiError.Response.Body, 2048))
	if readErr != nil || len(bytes.TrimSpace(body)) == 0 {
		return err
	}
	return fmt.Errorf("%w: %s", err, bytes.TrimSpace(body))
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

// Provider is the stable provider name used in stats.
func (l *LLM) Provider() string { return l.options.Provider }

// Model is the model identifier used in stats.
func (l *LLM) Model() string { return l.options.StatsModel }

// Capabilities is what this model accepts.
func (l *LLM) Capabilities() llm.Capabilities { return l.options.Capabilities }

// channelSplitter is what separates the thought channel from one reply, or nil for a model
// that keeps its thinking out of the answer.
func (l *LLM) channelSplitter() *channelSplitter {
	if !l.options.ThoughtChannel {
		return nil
	}
	return &channelSplitter{}
}

// toolCallSplitter is what takes tool calls written as text out of one reply, or nil for a
// model that never writes them or a request that offers no tools.
func (l *LLM) toolCallSplitter(params llm.ResponseParams) *toolCallSplitter {
	if !l.options.ToolCallText || len(params.Tools) == 0 {
		return nil
	}
	names := make([]string, 0, len(params.Tools))
	for _, tool := range params.Tools {
		names = append(names, tool.Name)
	}
	return newToolCallSplitter(names)
}

// forget releases a response that has settled.
func (l *LLM) forget(id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inFlight, id)
}

// puller turns the chat completion chunks into what a Stream reports.
type puller struct {
	llm      *LLM
	id       uint64
	turn     string
	upstream *ssestream.Stream[openai.ChatCompletionChunk]
	cancel   context.CancelFunc
	// ctx is the request's, whose cause says whether FirstTokenTimeout ended it, and
	// firstToken the timer that would.
	ctx        context.Context
	firstToken *time.Timer
	// chunks counts what the upstream streamed, so a stream that ended without a single chunk
	// is a failure rather than an empty answer.
	chunks int
	// channel takes the thought channel out of the answer, when the model writes one.
	channel *channelSplitter
	// toolText takes tool calls written as text out of the answer, and textCalls counts them.
	toolText  *toolCallSplitter
	textCalls int

	err  error
	done bool
	// streamed counts the bytes of answer, thinking and tool calls, and tooLong is set once
	// they pass maxAnswerBytes, which ends the response: finish closes the request.
	streamed int
	tooLong  bool
	// raw is the start of what the model streamed, for the debug log. It is kept only when debug
	// is on. It has the name of each tool call, but not its arguments: they can hold what the
	// caller said, such as a PIN or a card number. argumentBytes is only how long they were.
	debug         bool
	raw           strings.Builder
	argumentBytes int

	// plain gathers the thinking before the answer, to report as one block once the answer
	// starts. It is nil when no block is wanted, or once it has been reported.
	plain *strings.Builder

	// slots maps the index a provider streamed a call under to where it is recorded, and
	// ids the call recorded at each slot.
	slots map[int64]int64
	ids   map[int64]string
}

// Advance reads one chunk and records what it carried.
func (p *puller) Advance(w *llm.ResponseWriter) bool {
	if p.done {
		return false
	}
	if !p.upstream.Next() {
		p.finish(w)
		return false
	}

	chunk := p.upstream.Current()
	p.chunks++
	parts := p.contents(chunk)
	if said(chunk, parts) {
		p.firstToken.Stop()
	}
	if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 {
		// Some providers repeat a cumulative usage frame on every chunk rather than
		// sending one at the end, so the writer keeps the last one it is told.
		w.Usage(usageOf(chunk.Usage))
	}

	if p.streamed += p.size(chunk, parts); p.streamed > maxAnswerBytes {
		// The chunk that passes the limit is dropped, so what the response holds stays under it.
		p.tooLong = true
		p.finish(w)
		return false
	}
	for i, choice := range chunk.Choices {
		text, thought := parts[i].text, parts[i].thought
		for _, call := range choice.Delta.ToolCalls {
			p.keep(call.Function.Name)
			p.argumentBytes += len(call.Function.Arguments)
		}
		if p.plain != nil {
			p.think(w, thought, text != "" || len(choice.Delta.ToolCalls) > 0)
			thought = ""
		}
		// Thinking goes first: a chunk that carries both, as Mistral's last thinking chunk does,
		// ends the thinking before it starts the answer.
		w.ReasoningText(thought)
		// The SDK's strings point into the JSON object around them, which holds fields we do not
		// count. Copy the text the response keeps so it does not hold that whole object.
		p.text(w, strings.Clone(text))
		for _, call := range choice.Delta.ToolCalls {
			id := strings.Clone(call.ID)
			w.FunctionCall(
				p.slot(call.Index, id),
				id,
				strings.Clone(call.Function.Name),
				strings.Clone(call.Function.Arguments),
				signature(call.JSON.ExtraFields),
			)
		}
		if reason := incomplete(choice.FinishReason); reason != "" {
			w.Incomplete(reason)
		}
	}
	return true
}

// size is how many bytes of answer, thinking and tool calls a chunk carries, with callBytes
// for each call it opens and at least chunkBytes for each choice and each fragment.
func (p *puller) size(chunk openai.ChatCompletionChunk, parts []part) int {
	n := 0
	for i, choice := range chunk.Choices {
		m := len(parts[i].text) + len(parts[i].thought)
		for _, call := range choice.Delta.ToolCalls {
			c := len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments) + len(signature(call.JSON.ExtraFields))
			if p.opens(call.Index, call.ID) {
				c += callBytes
			}
			m += max(chunkBytes, c)
		}
		n += max(chunkBytes, m)
	}
	return n
}

// keep adds text to the debug log's copy of the stream, up to rawBytes and the last whole
// character before it.
func (p *puller) keep(text string) {
	if !p.debug {
		return
	}
	p.raw.WriteString(quote.CutAtRune(text, max(0, rawBytes-p.raw.Len())))
}

// text records a piece of the answer, as thinking when it is inside the thought channel.
func (p *puller) text(w *llm.ResponseWriter, delta string) {
	if p.channel == nil {
		p.answer(w, delta)
		return
	}
	answer, thought := p.channel.Write(delta)
	p.keep(thought)
	w.ReasoningText(thought)
	p.answer(w, answer)
}

// answer records a piece of what the model said, making any tool call written in it.
func (p *puller) answer(w *llm.ResponseWriter, text string) {
	if p.toolText == nil {
		p.keep(text)
		w.OutputText(p.speakable(text))
		return
	}
	text, calls := p.toolText.Write(text)
	p.keep(text)
	w.OutputText(p.speakable(text))
	for _, call := range calls {
		p.textCall(w, call)
	}
}

// speakable drops what a model that writes tool calls as text leaves of its control syntax
// outside a call. Gemma 4 sent a lone `<|"|>` beside a real call, and a lone U+FFFD where
// a character was cut between tokens, and both reached the caller as a turn of their own.
// Each control token is one token, so it never arrives split across deltas.
// A closing channel marker with no opening one, "<channel|> I found your appointment", got past
// the channel splitter the same way.
func (p *puller) speakable(text string) string {
	if !p.llm.options.ToolCallText && !p.llm.options.ThoughtChannel {
		return text
	}
	return gemmaControl.Replace(text)
}

var gemmaControl = strings.NewReplacer(
	toolCallOpen, "", toolCallClose, "", gemmaQuote, "",
	"<|tool_response>", "", "<tool_response|>", "", channelOpen, "", channelClose, "", "\ufffd", "",
)

// textCall makes a tool call the model wrote as text. One that does not read whole is kept
// as thinking: it is not something to say to the caller either.
func (p *puller) textCall(w *llm.ResponseWriter, call string) {
	name, arguments, ok := parseGemmaCall(call)
	if !ok {
		p.llm.logger.Warn("a tool call written as text could not be read", "turn", p.turn, "call_bytes", len(call))
		w.ReasoningText(call)
		return
	}
	p.keep(name)
	p.argumentBytes += len(arguments)
	// A random id: a provider can be built per request, so nothing it counts is unique across
	// the conversation the call is replayed in.
	id := "call_" + strings.ToLower(rand.Text())
	// Real calls stream under indexes from 0, so these take negative ones.
	index := -1 - int64(p.textCalls)
	p.textCalls++
	w.FunctionCall(p.slot(index, id), id, name, arguments, "")
}

// slot is where a tool call fragment is recorded. Gemini streams every parallel call under
// index 0 and tells them apart only by id, so a new id under a known index is a new call.
func (p *puller) slot(index int64, id string) int64 {
	if p.slots == nil {
		p.slots, p.ids = map[int64]int64{}, map[int64]string{}
	}
	slot := p.slots[index]
	if p.opens(index, id) {
		slot = int64(len(p.ids))
		p.slots[index] = slot
		p.ids[slot] = ""
	}
	if id != "" {
		p.ids[slot] = id
	}
	return slot
}

// opens reports whether a tool call fragment starts a call of its own rather than adding to
// one already recorded.
func (p *puller) opens(index int64, id string) bool {
	slot, known := p.slots[index]
	return !known || (id != "" && p.ids[slot] != "" && p.ids[slot] != id)
}

// said reports whether a chunk carries any of the answer: text, thinking or a tool call. A
// chunk with only the assistant role, which vLLM sends before the prompt is processed, does
// not.
func said(chunk openai.ChatCompletionChunk, parts []part) bool {
	for i, choice := range chunk.Choices {
		if parts[i].text != "" || len(choice.Delta.ToolCalls) > 0 || parts[i].thought != "" {
			return true
		}
	}
	return false
}

// plainBlocks reports whether a request's thinking goes out and comes back as plain blocks.
func (l *LLM) plainBlocks(params llm.ResponseParams) bool {
	return l.options.ReasoningBlocks != nil && l.options.ReasoningBlocks(params, l.options.Capabilities.Effort(params))
}

// plainBlock is where a response's thinking is gathered into a block, or nil when it is not
// reported as one.
func (l *LLM) plainBlock(params llm.ResponseParams) *strings.Builder {
	if !l.plainBlocks(params) {
		return nil
	}
	return &strings.Builder{}
}

// plainThought is the thinking an earlier assistant turn is sent back with: the plain blocks
// it was reported in. Another provider's signed thinking is not this model's to read.
func (l *LLM) plainThought(request llm.ResponseParams, message llm.Message) string {
	if !l.plainBlocks(request) {
		return ""
	}
	var thought strings.Builder
	for _, block := range message.ReasoningBlocks {
		if block.Signature == llm.PlainSignature {
			thought.WriteString(block.Text)
		}
	}
	return thought.String()
}

// think streams a piece of thinking and gathers it into the block, which is reported as soon
// as the answer starts so it stands before all of it.
//
// shortcut: thinking after the answer has started streams but stays out of the block, which
// is all a model that thinks once, first, writes; give it a block of its own if one
// interleaves.
func (p *puller) think(w *llm.ResponseWriter, thought string, answering bool) {
	w.ReasoningText(thought)
	p.plain.WriteString(thought)
	if answering {
		p.endThought(w)
	}
}

// endThought reports the thinking gathered so far as the response's block, once.
func (p *puller) endThought(w *llm.ResponseWriter) {
	if p.plain == nil {
		return
	}
	if p.plain.Len() > 0 {
		w.ReasoningBlock(llm.ReasoningBlock{Text: p.plain.String(), Signature: llm.PlainSignature})
	}
	p.plain = nil
}

// Err is the provider failure that ended the stream, if there was one.
func (p *puller) Err() error { return stack.Wrap(p.err) }

// Close abandons the response. It only cancels: the upstream is released by the goroutine
// reading it, once the cancellation has unblocked it.
func (p *puller) Close() error {
	p.cancel()
	return nil
}

// finish releases the upstream and works out what ended it.
func (p *puller) finish(w *llm.ResponseWriter) {
	p.done = true
	p.endThought(w)
	if p.channel != nil {
		answer, thought := p.channel.Flush()
		p.keep(thought)
		w.ReasoningText(thought)
		p.answer(w, answer)
	}
	if p.toolText != nil {
		answer, calls, unfinished := p.toolText.Flush()
		p.keep(answer)
		w.OutputText(p.speakable(answer))
		for _, call := range calls {
			p.textCall(w, call)
		}
		if unfinished != "" {
			p.textCall(w, unfinished)
		}
	}
	p.llm.logger.Debug("the model streamed", "turn", p.turn, "raw", p.raw.String(), "tool_argument_bytes", p.argumentBytes)

	err := p.upstream.Err()
	if late := context.Cause(p.ctx); err != nil && errors.Is(late, errNoFirstToken) {
		err = late
	}
	_, overBody := errors.AsType[*http.MaxBytesError](err)
	switch {
	case p.tooLong || overBody:
		// The endpoint streamed more than any model writes in one reply.
		w.Incomplete(llm.ReasonMaxOutputTokens)
	case err == nil && p.chunks == 0:
		// The server closed the stream without a single chunk. A real answer of nothing still
		// sends one, with its finish reason or its usage, so a stream of none, or of comments
		// and a bare [DONE], is a dropped connection or a broken server rather than a reply.
		p.err = &llm.ProviderFailure{
			Err:       fmt.Errorf("openaicompat: %s: the stream ended before anything was sent", p.llm.options.Provider),
			Transient: true,
		}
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

// params builds the upstream request from what the Responses-shaped one asked for.
func (l *LLM) params(request llm.ResponseParams) openai.ChatCompletionNewParams {
	messages := make([]openai.ChatCompletionMessageParamUnion, 0, len(request.Input)+1)
	if request.Instructions != "" {
		messages = append(messages, openai.SystemMessage(request.Instructions))
	}
	input := request.Input
	if l.options.ResultsFollowCalls {
		input = StrictToolOrder(input)
	}
	var pendingImages []openai.ChatCompletionContentPartUnionParam
	started := false
	for _, message := range input {
		if message.Role != llm.ToolResult && len(pendingImages) > 0 {
			messages = append(messages, openai.UserMessage(pendingImages))
			pendingImages = nil
		}
		if message.Role != llm.System {
			started = true
		}
		switch message.Role {
		case llm.System:
			if started && l.options.SystemTurnsAsUser {
				messages = append(messages, openai.UserMessage(messageText(message)))
				continue
			}
			messages = append(messages, openai.SystemMessage(messageText(message)))
		case llm.Assistant:
			assistant := assistantMessage(message, l.options.UnsignedCall)
			// SetExtraFields replaces the whole map, so both replay fields go in one call.
			extra := map[string]any{}
			if l.options.ReplayReasoning && message.Reasoning != "" {
				extra[replayedReasoningField] = message.Reasoning
			}
			if thought := l.plainThought(request, message); thought != "" {
				extra[reasoningField] = thought
			}
			if len(extra) > 0 && assistant.OfAssistant != nil {
				assistant.OfAssistant.SetExtraFields(extra)
			}
			messages = append(messages, assistant)
		case llm.ToolResult:
			messages = append(messages, openai.ToolMessage(messageText(message), message.ToolCallID))
			if message.HasImage() {
				pendingImages = append(pendingImages, openai.TextContentPart(imagesFrom+message.ToolCallID))
				pendingImages = append(pendingImages, chatImages(message.Parts)...)
			}
		default:
			messages = append(messages, userMessage(message))
		}
	}

	if len(pendingImages) > 0 {
		messages = append(messages, openai.UserMessage(pendingImages))
	}
	if l.options.StrictRoles {
		messages = strictRoles(messages)
		shortCallIDs(messages)
	}
	if prefill := l.prefill(request); prefill != "" {
		messages = append(messages, openai.AssistantMessage(prefill))
	}
	params := openai.ChatCompletionNewParams{
		Model:    l.options.Model,
		Messages: messages,
		// Usage is asked for explicitly, because without it there is nothing to bill.
		StreamOptions: openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: param.NewOpt(true),
		},
	}
	if len(request.Tools) > 0 {
		params.Tools = tools(request.Tools)
	}
	if request.ToolChoice != "" {
		params.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{
			OfAuto: param.NewOpt(request.ToolChoice),
		}
	}
	if schema := l.options.Capabilities.Schema(request.Text); schema != nil {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
				JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   schema.Name,
					Schema: schema.Schema,
					Strict: param.NewOpt(true),
				},
			},
		}
	} else if request.Text.Format.JSON() {
		params.ResponseFormat = openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONObject: &shared.ResponseFormatJSONObjectParam{},
		}
	}
	if request.MaxOutputTokens > 0 {
		params.MaxCompletionTokens = param.NewOpt(int64(request.MaxOutputTokens))
	}
	if request.Temperature != nil {
		params.Temperature = param.NewOpt(*request.Temperature)
	}
	return params
}

// tools renders the tools a request offers. A tool with no parameters is sent without a
// schema, which is how the protocol spells "this one takes no arguments".
func tools(offered []llm.Tool) []openai.ChatCompletionToolUnionParam {
	rendered := make([]openai.ChatCompletionToolUnionParam, 0, len(offered))
	for _, tool := range offered {
		definition := shared.FunctionDefinitionParam{Name: tool.Name}
		if tool.Description != "" {
			definition.Description = param.NewOpt(tool.Description)
		}
		if len(tool.Parameters) > 0 {
			definition.Parameters = shared.FunctionParameters(tool.Parameters)
		}
		rendered = append(rendered, openai.ChatCompletionFunctionTool(definition))
	}
	return rendered
}

// assistantMessage replays a turn the model took.
//
// A turn that called a tool has to carry the calls it made, because the provider matches
// each tool result against one and rejects a conversation where a result answers nothing.
// A signing provider signs only the first of the calls in a turn, so a turn with no
// signature at all carries unsigned on its first call.
func assistantMessage(message llm.Message, unsigned string) openai.ChatCompletionMessageParamUnion {
	if len(message.ToolCalls) == 0 {
		return openai.AssistantMessage(message.Content)
	}

	signed := slices.ContainsFunc(message.ToolCalls, func(call llm.ToolCall) bool { return call.Signature != "" })
	calls := make([]openai.ChatCompletionMessageToolCallUnionParam, 0, len(message.ToolCalls))
	for i, call := range message.ToolCalls {
		function := &openai.ChatCompletionMessageFunctionToolCallParam{
			ID: call.ID,
			Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
				Name:      call.Name,
				Arguments: call.Arguments,
			},
		}
		signature := call.Signature
		if i == 0 && !signed {
			signature = unsigned
		}
		if signature != "" {
			function.SetExtraFields(map[string]any{
				signatureField: map[string]any{
					signatureVendor: map[string]any{
						signatureName: signature,
					},
				},
			})
		}
		calls = append(calls, openai.ChatCompletionMessageToolCallUnionParam{OfFunction: function})
	}

	assistant := openai.ChatCompletionAssistantMessageParam{ToolCalls: calls}
	if text := messageText(message); text != "" {
		assistant.Content = openai.ChatCompletionAssistantMessageParamContentUnion{
			OfString: param.NewOpt(text),
		}
	}
	return openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant}
}

func userMessage(message llm.Message) openai.ChatCompletionMessageParamUnion {
	if len(message.Parts) == 0 {
		return openai.UserMessage(message.Content)
	}
	return openai.UserMessage(chatParts(message.Parts))
}

func chatParts(parts []llm.ContentPart) []openai.ChatCompletionContentPartUnionParam {
	rendered := make([]openai.ChatCompletionContentPartUnionParam, 0, len(parts))
	for _, part := range parts {
		if part.Image != nil {
			rendered = append(rendered, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
				URL:    part.Image.DataURI(),
				Detail: part.Image.Detail,
			}))
			continue
		}
		if part.Text != "" {
			rendered = append(rendered, openai.TextContentPart(part.Text))
		}
	}
	return rendered
}

func chatImages(parts []llm.ContentPart) []openai.ChatCompletionContentPartUnionParam {
	var images []openai.ChatCompletionContentPartUnionParam
	for _, part := range parts {
		if part.Image == nil {
			continue
		}
		images = append(images, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
			URL:    part.Image.DataURI(),
			Detail: part.Image.Detail,
		}))
	}
	return images
}

func messageText(message llm.Message) string {
	if message.Content != "" {
		return message.Content
	}
	return llm.TextOf(message.Parts)
}

// prefill is what this request's reply opens with, or empty for none.
func (l *LLM) prefill(request llm.ResponseParams) string {
	if l.options.Prefill == nil {
		return ""
	}
	return l.options.Prefill(request)
}

// requestOptions applies the request fields outside the OpenAI schema, with the default reply
// cap when capped.
func (l *LLM) requestOptions(request llm.ResponseParams, capped bool) []option.RequestOption {
	fields := map[string]any{}
	if l.options.RequestFields != nil {
		fields = l.options.RequestFields(request, l.options.Capabilities.Effort(request))
	}
	if fields == nil {
		fields = map[string]any{}
	}
	if capped {
		if limit := l.defaultCap(request); limit > 0 {
			fields["max_tokens"] = limit
		}
	}
	if l.prefill(request) != "" {
		fields["continue_final_message"] = true
		fields["add_generation_prompt"] = false
	}
	if request.PromptCacheKey != "" && l.options.CacheKeyField != "" {
		fields[l.options.CacheKeyField] = request.PromptCacheKey
	}
	options := make([]option.RequestOption, 0, len(fields)+1)
	for key, value := range fields {
		options = append(options, option.WithJSONSet(key, value))
	}
	if request.PromptCacheKey != "" && l.options.CacheKeyHeader != "" {
		options = append(options, option.WithHeader(l.options.CacheKeyHeader, request.PromptCacheKey))
	}
	return options
}

// incomplete translates a finish reason into why a response stopped early, returning empty
// for the model simply having finished.
func incomplete(reason string) string {
	switch reason {
	case "length":
		return llm.ReasonMaxOutputTokens
	case "content_filter":
		return llm.ReasonContentFilter
	default:
		return ""
	}
}

// usageOf is what a usage frame says the completion consumed.
//
// xAI and Gemini count their thinking in total_tokens and not in completion_tokens, so the
// output is what the total holds beyond the prompt whenever that is more. xAI also reports the
// thinking as reasoning_tokens and Gemini does not, so the reasoning is the larger of the two
// rather than their sum, which would count xAI's twice. Baseten's rejected_prediction_tokens
// are never added: its bill is completion_tokens alone.
func usageOf(usage openai.CompletionUsage) llm.Usage {
	return llm.Usage{
		InputTokens: usage.PromptTokens,
		InputTokensDetails: llm.InputTokensDetails{
			CachedTokens: usage.PromptTokensDetails.CachedTokens,
		},
		OutputTokens: max(usage.CompletionTokens, usage.TotalTokens-usage.PromptTokens),
		OutputTokensDetails: llm.OutputTokensDetails{
			ReasoningTokens: max(usage.CompletionTokensDetails.ReasoningTokens,
				usage.TotalTokens-usage.PromptTokens-usage.CompletionTokens),
		},
		TotalTokens:      usage.TotalTokens,
		VendorCostMicros: costTicksMicros(usage.JSON.ExtraFields),
	}
}

// costTicksMicros reads xAI's own cost off a usage frame, in ticks of a ten-billionth of a
// dollar, as millionths rounded half up. Zero for the providers that send none.
func costTicksMicros(extra map[string]respjson.Field) int64 {
	field, ok := extra[costTicksField]
	if !ok {
		return 0
	}
	var ticks int64
	if err := json.Unmarshal([]byte(field.Raw()), &ticks); err != nil || ticks <= 0 {
		return 0
	}
	return (ticks + ticksPerMicro/2) / ticksPerMicro
}

// part is what one choice of a chunk says and thinks.
type part struct {
	text, thought string
}

// contents reads what each choice of a chunk says and thinks, in the order of the choices.
func (p *puller) contents(chunk openai.ChatCompletionChunk) []part {
	parts := make([]part, len(chunk.Choices))
	for i, choice := range chunk.Choices {
		parts[i].text, parts[i].thought = p.content(choice.Delta)
	}
	return parts
}

// content reads a delta's answer and its thinking. Mistral sends a reasoning model's content
// as a list of chunks rather than a string, thinking as {"type":"thinking","thinking":[{"type":
// "text","text":...}]} and the answer as {"type":"text","text":...}, sometimes both in one
// list where the thinking ends. The SDK hands that list over as the string itself, which
// would otherwise be spoken as the answer.
//
// Each chunk of the list is read on its own, so one that a compatible endpoint shapes
// differently, such as its thinking as a plain string, loses only itself and not the text
// beside it.
func (p *puller) content(delta openai.ChatCompletionChunkChoiceDelta) (text, thought string) {
	thought = reasoning(delta.JSON.ExtraFields)
	raw := delta.JSON.Content.Raw()
	if !strings.HasPrefix(raw, "[") {
		return delta.Content, thought
	}
	var elements []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &elements); err != nil {
		p.llm.logger.Debug("undecodable content", "turn", p.turn, "error", err)
		return "", thought
	}
	var answer, thinking strings.Builder
	thinking.WriteString(thought)
	for _, element := range elements {
		var chunk struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking []struct {
				Text string `json:"text"`
			} `json:"thinking"`
		}
		if err := json.Unmarshal(element, &chunk); err != nil {
			p.llm.logger.Debug("undecodable content chunk", "turn", p.turn, "error", err)
			continue
		}
		switch chunk.Type {
		case "text":
			answer.WriteString(chunk.Text)
		case "thinking":
			for _, part := range chunk.Thinking {
				thinking.WriteString(part.Text)
			}
		}
	}
	return answer.String(), thinking.String()
}

// reasoning reads the non-standard thinking field off a delta, returning empty when the
// provider did not send one.
//
// Valid is deliberately not consulted: it tracks the presence of fields the SDK declares,
// and an extra field is by definition not one of those, so it always reports false here.
func reasoning(extra map[string]respjson.Field) string {
	field, ok := extra[reasoningField]
	if !ok {
		// vLLM 0.31 streams it as "reasoning", a thought only a sentence long included.
		field, ok = extra[replayedReasoningField]
	}
	if !ok {
		return ""
	}

	var text string
	if err := json.Unmarshal([]byte(field.Raw()), &text); err != nil {
		return ""
	}
	return text
}

// signature reads the state a signing provider attached to a tool call, returning empty
// for the providers that do not sign.
func signature(extra map[string]respjson.Field) string {
	field, ok := extra[signatureField]
	if !ok {
		return ""
	}

	var content struct {
		Google struct {
			ThoughtSignature string `json:"thought_signature"`
		} `json:"google"`
	}
	if err := json.Unmarshal([]byte(field.Raw()), &content); err != nil {
		return ""
	}
	return content.Google.ThoughtSignature
}
