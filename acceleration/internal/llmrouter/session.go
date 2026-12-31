package llmrouter

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"
	"github.com/openai/openai-go/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/mock"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tracing"
)

var tracer = tracing.Tracer("llmrouter")

// statRecorder is where a session writes the stat row of each response, and what prices
// it. It is the router's recorder, and a test's stand-in where the row itself is under
// test.
type statRecorder interface {
	Record(routing.ProviderConfig, routing.Stat)
	QuoteStat(routing.ProviderConfig, routing.Stat) pricing.Quote
	Billable(routing.ProviderConfig) bool
	Reserve(routing.ProviderConfig, routing.Owner, uuid.UUID, pricing.Quantities, time.Duration) error
	Release(uuid.UUID)
}

// holdOutputTokens is what a response that sets no cap is reserved for generating.
const holdOutputTokens = 4_096

// billedAtMost is a provider that knows the most one response may bill, as it sends the request
// (anthropic.LLM, openai.LLM, gemini.LLM).
type billedAtMost interface {
	MostBilled(llm.ResponseParams) pricing.Quantities
}

// outputFloor is a provider whose API refuses an output cap below MinOutputTokens.
type outputFloor interface {
	MinOutputTokens() int
}

// reserveRenewEvery is how often the reservation of a response still streaming is renewed, for
// twice as long, so a long answer stays held until its row settles it; maxReserved is how long
// one is renewed at most, for a stream nobody drains.
var (
	reserveRenewEvery = routing.ReserveTTL / 2
	maxReserved       = time.Hour
)

// reservation is the money set aside for one response before it was asked for, under the
// usage id its row carries, and the estimate it was set aside for. Only the first attempt to
// record takes the id: a hedge or a fallback asked for the same response records under one of
// its own.
type reservation struct {
	id       uuid.UUID
	estimate pricing.Quantities
	claimed  atomic.Bool
}

type reservationKey struct{}

type quotaHoldKey struct{}

// admissionKey carries what the session's own admission allowed to the fallback and hedge
// children that answer the same response, so each fits the output cap to its own model.
type admissionKey struct{}

func admissionOf(ctx context.Context) routing.Admission {
	admission, _ := ctx.Value(admissionKey{}).(routing.Admission)
	return admission
}

// claim is the reservation for the response ctx asks for, the first time it is asked; nil after
// that, or when nothing was reserved.
func claim(ctx context.Context) *reservation {
	held, _ := ctx.Value(reservationKey{}).(*reservation)
	if held == nil || !held.claimed.CompareAndSwap(false, true) {
		return nil
	}
	return held
}

// idOf is the usage id reserved under, nil for none.
func (r *reservation) idOf() uuid.UUID {
	if r == nil {
		return uuid.Nil
	}
	return r.id
}

// keep renews the reservation while its response streams, until the returned func is called
// (it settled) or maxReserved has passed. A renewal refused keeps what was held until it
// expires.
func (s *Session) keep(ctx context.Context, held *reservation) func() {
	if held == nil {
		return func() {}
	}
	done := make(chan struct{})
	var once sync.Once
	goroutine.Go(ctx, func() {
		ticker := time.NewTicker(reserveRenewEvery)
		defer ticker.Stop()
		limit := time.NewTimer(maxReserved)
		defer limit.Stop()
		for {
			select {
			case <-done:
				return
			case <-s.closing:
				return
			case <-limit.C:
				return
			case <-ticker.C:
				_ = s.recorder.Reserve(s.config, s.owner, held.id, held.estimate, 2*reserveRenewEvery)
			}
		}
	})
	return func() { once.Do(func() { close(done) }) }
}

// estimate is what the response may cost, on its prompt and on the most it may generate. For an
// unfunded organization it is the most the provider may bill, when the provider knows it,
// because the reservation is what keeps such an organization within its balance.
func (s *Session) estimate(params llm.ResponseParams, unfunded bool) pricing.Quantities {
	estimate := pricing.Quantities{pricing.InputTokens: llm.Compose(params).Total(), pricing.OutputTokens: int64(params.MaxOutputTokens)}
	if bounded, ok := unwrapped(s.provider).(billedAtMost); ok && unfunded {
		estimate = bounded.MostBilled(params)
	}
	if estimate[pricing.OutputTokens] <= 0 {
		estimate[pricing.OutputTokens] = holdOutputTokens
	}
	return estimate
}

// fitted gives a response that set no output cap the most tokens the per-request cost limit pays
// for after the prompt, and the balance too for an unfunded organization. A long answer is then
// cut short instead of refused. A cap the caller set is never lowered, and a prompt that leaves
// nothing for output is left for the reservation to refuse.
func (s *Session) fitted(params llm.ResponseParams, admission routing.Admission) llm.ResponseParams {
	params, _ = s.fit(params, admission)
	return params
}

// fittedChild is fitted for a fallback or hedge model, and says whether the limit and the balance
// leave it any room to answer. A model with no room is skipped. The session's own model is
// refused by its reservation instead.
func (s *Session) fittedChild(params llm.ResponseParams, admission routing.Admission) (llm.ResponseParams, bool) {
	fitted, noRoom := s.fit(params, admission)
	if noRoom {
		return params, false
	}
	return fitted, true
}

// fit is fitted, and says whether the per-request limit or the balance leaves the model no room
// to answer.
func (s *Session) fit(params llm.ResponseParams, admission routing.Admission) (llm.ResponseParams, bool) {
	bounded, ok := unwrapped(s.provider).(billedAtMost)
	if !ok || params.MaxOutputTokens > 0 || admission.Limits == nil || !s.recorder.Billable(s.config) {
		return params, false
	}
	maxCost, capped := admission.Limits.MaxRequestCost()
	if !capped {
		return params, false
	}
	estimate := s.estimate(params, admission.Unfunded)
	most := int(bounded.MostBilled(params)[pricing.OutputTokens])
	least := 1
	if floor, ok := bounded.(outputFloor); ok {
		least = floor.MinOutputTokens()
	}
	// affordable is the most output tokens whose estimate costs no more than budget, or 0 when
	// that is fewer than the provider takes.
	affordable := func(budget int64) int {
		output := sort.Search(most, func(n int) bool {
			estimate[pricing.OutputTokens] = int64(n + 1)
			var entry routing.Stat
			entry.Use(estimate)
			return s.recorder.QuoteStat(s.config, entry).CostMicros > budget
		})
		if output < least {
			return 0
		}
		return output
	}
	output := affordable(maxCost)
	noRoom := output == 0
	// A balance that does not pay for the prompt keeps the cap the limit affords, so the
	// reservation refuses the response for the balance rather than for the limit.
	if admission.Unfunded && admission.Available < maxCost {
		if fits := affordable(admission.Available); fits > 0 {
			output = fits
		} else {
			noRoom = true
		}
	}
	params.MaxOutputTokens = output
	return params, noRoom
}

// reserve sets aside the response's estimate before the provider is asked; ctx carries what was
// reserved to the row.
func (s *Session) reserve(ctx context.Context, params llm.ResponseParams, unfunded bool) (context.Context, error) {
	estimate := s.estimate(params, unfunded)
	id := uuid.Must(uuid.NewV7())
	if err := s.recorder.Reserve(s.config, s.owner, id, estimate, 2*reserveRenewEvery); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, reservationKey{}, &reservation{id: id, estimate: estimate}), nil
}

// errClosed is what a session answers once it has been closed.
var errClosed = errors.New("llmrouter: session is closed")

// candidateKey identifies one provider binding instance tried for a response so multi-hop
// stream failover skips exact models, bindings and key types that already failed.
type candidateKey struct {
	name      string
	bindingID string
	byok      bool
}

func candidateKeyOf(cfg routing.ProviderConfig) candidateKey {
	return candidateKey{
		name:      cfg.Name(),
		bindingID: cfg.Binding.ID,
		byok:      cfg.BYOK,
	}
}

// Session is a live model attached to one customer. It hands out the provider's streams
// untouched apart from recording a stat row per response on the way past.
type Session struct {
	mu     sync.Mutex
	closed bool
	// closing closes with the session, which stops renewing its responses' reservations.
	closing   chan struct{}
	closeOnce sync.Once
	children  map[*Session]struct{}
	fallback  func(context.Context, llm.ResponseParams, map[candidateKey]struct{}) (*llm.Stream, error)
	// hedge opens a session on another candidate of the same target, and hedgeAfter is how
	// long a reply may say nothing before it is asked of that one as well, flowHedgeAfter the
	// same for a request to the flow controller's model. All are unset on a fallback child, which is only ever asked for
	// a response its parent has chosen it for.
	hedge          func(context.Context, llm.ResponseParams) (*Session, error)
	hedgeAfter     time.Duration
	flowHedgeAfter time.Duration
	provider       Provider
	// config is the routing identity of the provider. Stats and health are keyed by it,
	// so a provider registered under a different name still aggregates coherently.
	config   routing.ProviderConfig
	owner    routing.Owner
	recorder statRecorder
	// quota caps what the owner's end user may spend in a day. Nil caps nothing.
	quota *quota.Limiter
	// admit asks the owner's policies before each response, and screen judges what each
	// response is asked. Both are nil on a fallback child, which serves a response its
	// parent already admitted and screened.
	admit  func(context.Context, routing.Owner) (routing.Admission, error)
	screen Screen
}

func newSession(
	provider Provider,
	config routing.ProviderConfig,
	owner routing.Owner,
	recorder *routing.Recorder,
	limiter *quota.Limiter,
) *Session {
	return &Session{
		provider: provider,
		config:   config,
		owner:    owner,
		recorder: recorder,
		quota:    limiter,
		closing:  make(chan struct{}),
	}
}

// attempt asks the selected provider for a response for one attempt of a hedged or
// failover-eligible request. The stream it returns records what the response cost as it is
// drained, which is why a caller should drain it even after closing it: an abandoned response
// still generated tokens. One closed and left undrained drains itself after llm's drainGrace.
// When handedOver is set before settlement, this attempt leaves the daily-quota reservation
// open for the fallback that replaces it.
func (s *Session) attempt(ctx context.Context, params llm.ResponseParams, hedge *hedgeAttempt, handedOver *atomic.Bool) (*llm.Stream, error) {
	startedAt := time.Now().UTC()

	inference := startInference(ctx, s.config)
	ctx, span := tracer.Start(ctx, "llm.provider.create",
		trace.WithAttributes(
			attribute.String("llm.provider", s.config.Provider),
			attribute.String("llm.model", s.config.Model)))
	// Each attempt is traced on its own, so a hedge's stages are its own provider's.
	traced, stages := traceStages(ctx)
	stream, err := s.providerCreate(keypool.WithCaller(traced, string(routing.LLM), s.config.Model), params)
	tracing.Fail(span, err)
	span.End()
	passed := stages.observe(s.config)
	held := claim(ctx)
	reserved := held.idOf()
	owner := s.owner
	// A response asked for with a Spent of its own, as the LLM socket asks each one, adds its
	// cost up apart from the session's.
	if spent := routing.SpentFrom(ctx); spent != nil {
		owner.Spent = spent
	}
	if err != nil {
		// The provider took nothing on, so nothing it would bill is held.
		s.recorder.Release(reserved)
		durationMs := float64(time.Since(startedAt).Microseconds()) / 1000
		code, lost := outrun(createErrorCode(ctx), true, hedge)
		message := err.Error()
		if s.config.BYOK && code != routing.ErrorCancelled && keyRefused(err) {
			code = routing.ErrorKeyRefused
			message = fmt.Sprintf("%s refused the key this app keeps for it in %s, so the deployment's was asked next: %s",
				s.config.Provider, cmp.Or(s.config.Region, pricing.DefaultRegion), message)
		}
		stat := routing.Stat{
			Owner:        owner,
			StartedAt:    startedAt,
			OperationID:  params.ID,
			Purpose:      params.Purpose,
			TurnID:       params.TurnID,
			DurationMs:   durationMs,
			Success:      false,
			ErrorCode:    code,
			ErrorMessage: message,
			HedgeLost:    lost,
		}
		label(&stat, params, hedge)
		s.recorder.Record(s.config, stat)
		endInference(inference, nil, code)
		slog.Info("model call timing", append(s.loggedCall(stat), "operation", params.ID,
			"purpose", params.Purpose, "turn", params.TurnID,
			"duration_ms", durationMs, "success", false, "error_code", code,
			"error", store.SafeLogText(message), "transient", llm.Transient(err))...)
		if params.OnTiming != nil {
			params.OnTiming(llm.CallTiming{OperationID: params.ID, Purpose: params.Purpose,
				TurnID: params.TurnID, Provider: s.config.Provider, Model: s.config.Model,
				DurationMs: durationMs, Success: false, ErrorCode: code, ErrorMessage: store.SafeLogText(message)})
		}
		return nil, s.callFailure(err)
	}
	// The stream's clock starts where its provider says the request was sent, which for one
	// that waits on headers is before Create returned: what it measures from then is not
	// counted twice as a wait for headers.
	createdAt := time.Now()
	if at := stream.StartedAt(); !at.IsZero() && at.Before(createdAt) {
		createdAt = at
		if createdAt.Before(startedAt) {
			createdAt = startedAt
		}
	}
	charged := s.charged(ctx)
	settling := context.WithoutCancel(ctx)
	settled := s.keep(ctx, held)
	// The response settles with its status alone, so what its failure said is taken from the
	// event that reported it: the last one, as the stream's own Err keeps.
	var failure string
	var transient bool
	return stream.Observe(func(event llm.Event) {
		if failed, ok := event.(llm.ResponseFailed); ok {
			failure = failed.Error()
			transient = llm.Transient(failed.Err)
		}
		if completed, done := event.(llm.ResponseCompleted); done {
			settled()
			passed.observeStream(s.config, createdAt, completed.Response)
		}
		s.observe(settling, startedAt, createdAt, params, hedge, handedOver, event, owner, charged, reserved, failure, transient, inference)
	}), nil
}

// loggedCall is what every "model call timing" line says about whose call it was and what
// served it (routing.LoggedCall), and the host the provider sent it to. A hedged response names
// its hedge and whether it was kept, so the attempt that lost can be told apart from the one
// the caller got.
func (s *Session) loggedCall(stat routing.Stat) []any {
	var served []any
	if host := vendorHost(s.provider); host != "" {
		served = []any{"vendor_host", host}
	}
	fields := routing.LoggedCall(s.owner.CallID, stat.Owner, s.config, served...)
	if hedge, hedged := stat.Attributes[routing.AttributeHedge]; hedged {
		fields = append(fields, "hedge", hedge, "kept", stat.Attributes[routing.AttributeKept])
	}
	return fields
}

// vendorHost is the host a provider sends its requests to, for a provider that says
// (openaicompat.LLM.Host, and the native openai and anthropic Messages adapters). Each says
// its default endpoint's host too, so every call names where it ran. A provider that says
// nothing is one with no endpoint to name (mock).
func vendorHost(provider Provider) string {
	if hosted, ok := unwrapped(provider).(interface{ Host() string }); ok {
		return hosted.Host()
	}
	return ""
}

// unwrapped is the provider inside the router's Started wrapper. Only that provider has the
// optional methods, such as Host.
func unwrapped(provider Provider) any {
	if wrapped, ok := provider.(started); ok {
		return wrapped.LLM
	}
	return provider
}

// label puts on a response's row what its caller and its hedge say about it. The response
// is kept only if nothing that could throw it away did: a speculative reply that was dropped
// is not kept however its hedge ended, and neither is a hedge's losing attempt.
func label(stat *routing.Stat, params llm.ResponseParams, hedge *hedgeAttempt) {
	if params.Attributes != nil {
		for name, value := range params.Attributes() {
			stat.Attribute(name, value)
		}
	}
	id, kept, hedged := hedge.outcome()
	if !hedged {
		return
	}
	stat.Attribute(routing.AttributeHedge, id)
	kept = kept && stat.Attributes[routing.AttributeKept] != "false"
	stat.Attribute(routing.AttributeKept, strconv.FormatBool(kept))
	if stat.HedgeLost {
		stat.Attribute(routing.AttributeHedgeLost, "true")
	}
}

// Provider is the provider serving this session.
func (s *Session) Provider() string { return s.config.Provider }

// Model is the model serving this session.
func (s *Session) Model() string { return s.config.Model }

// Capabilities is what the model serving this session accepts.
func (s *Session) Capabilities() llm.Capabilities {
	capabilities := s.provider.Capabilities()
	// The route, not the model, says what such a model sees: nothing unless it was named.
	if s.config.SeesOnlyWhenNamed {
		capabilities.InputModalities = s.config.InputModalities
	}
	return capabilities
}

// providerCreate is the provider's Create, held to what this session's route lets it see.
func (s *Session) providerCreate(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if s.config.SeesOnlyWhenNamed {
		if err := s.Capabilities().Validate(params); err != nil {
			return nil, stack.Wrap(fmt.Errorf("%s: %w", s.config.Provider, err))
		}
	}
	return s.provider.Create(ctx, params)
}

// Quote is what that usage of this session's provider costs on its tokens alone, with no
// cache writes and at the default service tier. QuoteResponse prices a response as its
// row is.
func (s *Session) Quote(usage routing.Usage) pricing.Quote {
	return s.recorder.QuoteStat(s.config, routing.Stat{Usage: usage})
}

// QuoteResponse is what a response from this session's provider costs, priced as its row
// is, so a caller can report a cost without reaching for the router's prices.
func (s *Session) QuoteResponse(response llm.Response) pricing.Quote {
	return s.recorder.QuoteStat(s.config, reported(response))
}

// ContextWindow is how many tokens of prompt this session's model takes, or zero when
// its config does not say.
func (s *Session) ContextWindow() int64 { return s.config.ContextWindow }

// Wrote reports whether the session's own provider wrote the response, rather than a hedge or
// a failover behind the session. A response is stamped with the names its adapter gives, which
// need not be the ones the session is routed under.
func (s *Session) Wrote(response llm.Response) bool {
	return response.Provider == s.provider.Provider() && response.Model == s.provider.Model()
}

// Close ends the session, abandoning anything still in flight.
func (s *Session) Close() error {
	// No reservation is renewed past the session: a response still settling is held until
	// its last renewal expires.
	s.closeOnce.Do(func() {
		if s.closing != nil {
			close(s.closing)
		}
	})
	s.mu.Lock()
	s.closed = true
	children := make([]*Session, 0, len(s.children))
	for child := range s.children {
		children = append(children, child)
	}
	s.mu.Unlock()
	var failures []error
	for _, child := range children {
		failures = append(failures, child.Close())
	}
	return stack.Wrap(errors.Join(append(failures, s.provider.Close())...))
}

// observe records statistics as a response settles, and ends the model call's span then.
//
// One response is one unit of billable work, the way one synthesis is for text-to-speech,
// and it is recorded once: a failure is carried on the response that failed rather than
// written as a row of its own, so one turn stays one row.
func (s *Session) observe(ctx context.Context, startedAt, createdAt time.Time, params llm.ResponseParams, hedge *hedgeAttempt, handedOver *atomic.Bool, event llm.Event, owner routing.Owner, charged routing.Caller, reserved uuid.UUID, failure string, transient bool, inference trace.Span) {
	completed, settled := event.(llm.ResponseCompleted)
	if !settled {
		return
	}

	response := completed.Response
	// A provider may wait for response headers before returning its stream. Unless it said
	// when it sent the request (llm.StreamOptions.StartedAt), the stream's own clock starts
	// only then, but the caller has been waiting since Create began.
	headersMs := float64(createdAt.Sub(startedAt).Microseconds()) / 1000
	ttftMs := measuredLatency(response, routing.RoundMs(headersMs+response.TimeToFirstTokenMs))
	durationMs := routing.RoundMs(headersMs + response.DurationMs)
	code, lost := outrun(errorCode(response), response.TimeToFirstTokenMs <= 0, hedge)
	endInference(inference, &response, code)
	stat := reported(response)
	estimated := unreported(response)
	if estimated {
		// The provider never said what the response used: billed on the router's own count
		// and marked, so it is neither free nor silent.
		stat = routing.Stat{Attributes: stat.Attributes}
		stat.Use(llm.Estimate(params, response))
		stat.Estimated()
	} else if streamed := shortOutput(params, response); streamed > stat.OutputTokens {
		// The provider's count stopped before the response did: its prompt stands, and the
		// output is at least what streamed.
		stat.OutputTokens = streamed
		stat.Estimated()
		estimated = true
	}
	composed := llm.Compose(params).Scaled(stat.InputTokens)
	usage := stat.Usage
	stat.Owner = owner
	// Recorded under the id it was reserved under, which settles the reservation at the cost.
	stat.UsageID = reserved
	stat.StartedAt = startedAt
	stat.OperationID = response.ID
	stat.Purpose = params.Purpose
	stat.TurnID = params.TurnID
	stat.DurationMs = durationMs
	stat.InputParts = store.InputParts{
		InstructionTokens:    composed.Instructions,
		MessageTokens:        composed.Messages,
		ToolDefinitionTokens: composed.ToolDefinitions,
		ToolUseTokens:        composed.ToolUse,
		ImageTokens:          composed.Images,
		VideoTokens:          composed.Video,
	}
	// Time to first token is what the caller actually waited for; the rest of the answer
	// arrives while they are already reading or hearing it.
	stat.LatencyMs = measuredLatency(response, ttftMs)
	stat.Success = served(response)
	stat.ErrorCode = code
	stat.HedgeLost = lost
	// Only a response that did not run to its end says why, so a served one's row and timing
	// are the ones they always were.
	if code != "" {
		stat.ErrorMessage = failure
	}
	label(&stat, params, hedge)
	cost := s.recorder.QuoteStat(s.config, stat).CostMicros
	logged := append(s.loggedCall(stat), "operation", response.ID,
		"purpose", params.Purpose, "turn", params.TurnID,
		"ttft_ms", ttftMs, "duration_ms", durationMs,
		"input_tokens", stat.InputTokens,
		"cached_tokens", stat.CachedInputTokens,
		"cache_write_tokens", response.Usage.InputTokensDetails.CacheWriteTokens,
		"output_tokens", stat.OutputTokens,
		"reasoning_tokens", response.Usage.OutputTokensDetails.ReasoningTokens,
		"estimated", estimated, "cost_micros", cost,
		"status", string(response.Status), "success", served(response), "error_code", code)
	if response.IncompleteReason != "" {
		logged = append(logged, "incomplete_reason", response.IncompleteReason)
	}
	if response.ProviderResponseID != "" {
		logged = append(logged, "provider_response_id", response.ProviderResponseID)
	}
	if stat.ErrorMessage != "" {
		logged = append(logged, "error", store.SafeLogText(stat.ErrorMessage), "transient", transient)
	}
	slog.Info("model call timing", logged...)
	if params.OnTiming != nil {
		params.OnTiming(llm.CallTiming{OperationID: response.ID, Purpose: params.Purpose,
			TurnID: params.TurnID, Provider: s.config.Provider, Model: s.config.Model,
			TTFTMs: ttftMs, DurationMs: durationMs,
			Success: served(response), ErrorCode: code, ErrorMessage: store.SafeLogText(stat.ErrorMessage),
			InputTokens: usage.InputTokens, CachedInputTokens: usage.CachedInputTokens,
			CacheWriteTokens: response.Usage.InputTokensDetails.CacheWriteTokens,
			OutputTokens:     usage.OutputTokens,
			ReasoningTokens:  response.Usage.OutputTokensDetails.ReasoningTokens,
			CostMicros:       cost})
	}

	// One message and an estimated token hold were reserved in Create; reconcile the hold
	// here with the actual tokens once the response settles. A losing hedge attempt records
	// only its extra tokens so the winning attempt reconciles the reservation.
	//
	// Its context is the one the response was created with, without its cancellation: that
	// one is cancelled when the caller hangs up, and a response generated by somebody who hung
	// up before reading it cost exactly as much as one they read.
	_, kept, hedged := hedge.outcome()
	auxiliary := (hedged && !kept) || (handedOver != nil && handedOver.Load())
	s.debit(ctx, charged, stat.InputTokens+stat.OutputTokens, auxiliary)

	s.recorder.Record(s.config, stat)
}

// reported is what a response's row is priced by: its tokens, the provider's own total to
// check them against, and what the provider said beyond them.
func reported(response llm.Response) routing.Stat {
	stat := routing.Stat{VendorTotalTokens: response.Usage.TotalTokens, Attributes: reportedAttributes(response)}
	stat.Use(response.Used())
	stat.VendorCost(response)
	return stat
}

// unreported reports whether a response's row has to be estimated: its provider never said
// what it used, and it either produced something or was cut short, by its caller or by a
// deadline, which most providers then never report but bill all the same, the whole prompt
// included. A provider that failed after it produced output generated those tokens and bills
// them, so it is estimated too; one that failed before any is not taken to bill its own
// failure. One the screen refused is no failure of the vendor's, and is cut short as a
// cancelled one is.
func unreported(response llm.Response) bool {
	if response.UsageReported {
		return false
	}
	return produced(response) || response.Status == llm.StatusCancelled || response.TimedOut || response.Refused
}

// shortOutput is the router's count of the output a response streamed, for one whose
// provider's output count was taken before it ended. Zero for any other: a provider that
// counts as it goes, or that finished, has said what it generated.
func shortOutput(params llm.ResponseParams, response llm.Response) int64 {
	if !response.Usage.OutputUnfinished || !produced(response) {
		return 0
	}
	return llm.Estimate(params, response)[pricing.OutputTokens]
}

func produced(response llm.Response) bool {
	return response.OutputText != "" || response.ReasoningText != "" || len(response.ToolCalls) > 0
}

// reportedAttributes is what the provider said about how it served the response: the tier,
// which chooses the price, and the reasoning, which is shown and never priced, since the
// output tokens already include it.
func reportedAttributes(response llm.Response) map[string]string {
	attributes := map[string]string{}
	if response.ServiceTier != "" {
		attributes["service_tier"] = response.ServiceTier
	}
	if reasoning := response.Usage.OutputTokensDetails.ReasoningTokens; reasoning != 0 {
		attributes["reasoning_tokens"] = strconv.FormatInt(reasoning, 10)
	}
	if len(attributes) == 0 {
		return nil
	}
	return attributes
}

// served reports whether a response ran to its end as asked. One the caller closed first
// did not, and neither did one that failed.
func served(response llm.Response) bool {
	return response.Status != llm.StatusFailed && response.Status != llm.StatusCancelled
}

// errorCode says why a response did not run to its end: the screen refusing it, the provider
// failing it, a deadline running out, or its caller closing the stream first. Neither a refusal
// nor a close is the provider's fault. A response that ended as asked has none.
func errorCode(response llm.Response) string {
	if response.Refused {
		return routing.ErrorRefused
	}
	if response.TimedOut {
		return routing.ErrorTimeout
	}
	switch response.Status {
	case llm.StatusFailed:
		return "provider_error"
	case llm.StatusCancelled:
		return routing.ErrorCancelled
	}
	return ""
}

// outrun is code, unless the attempt was cancelled because it lost its hedge without having
// said anything: then it ran past the router's own limit on silence, a timeout, which counts
// against its provider's health where a cancellation would not. The bool says it was that.
func outrun(code string, silent bool, hedge *hedgeAttempt) (string, bool) {
	if code == routing.ErrorCancelled && silent && hedge.stalled() {
		return routing.ErrorTimeout, true
	}
	return code, false
}

// measuredLatency is the time the caller waited for the first token, or nothing when none
// ever came. A response that produced nothing reports no time to first token, and the wait
// for its headers alone is not one: counted as such, a stream closed the moment it opened
// would look like the fastest the provider ever answered.
func measuredLatency(response llm.Response, ttftMs float64) float64 {
	if response.TimeToFirstTokenMs <= 0 {
		return 0
	}
	return ttftMs
}

// Only requests that have not started streaming can be replayed safely. A partial
// answer or tool call is never retried, and provider-held history cannot transfer.
func (s *Session) Create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, stack.Wrap(errClosed)
	}
	enteredAt := time.Now()
	ctx, span := tracer.Start(ctx, "llm.create")
	defer span.End()
	caller := params
	// The limit is reserved here rather than only checked when the session was opened, because
	// a session answers many turns and concurrent turns share the same daily allowance.
	quotaHold, err := s.reserveQuota(ctx, params)
	if err != nil {
		return nil, err
	}
	handed := false
	defer func() {
		if !handed {
			quotaHold.Release(context.WithoutCancel(ctx))
		}
	}()
	ctx = context.WithValue(ctx, quotaHoldKey{}, quotaHold)
	if s.admit != nil {
		admission, err := s.admit(ctx, s.owner)
		if err != nil {
			return nil, stack.Wrap(err)
		}
		// Money runs out mid-session too. A model that costs nothing keeps answering, and a
		// fallback or a hedge is admitted again on its own model.
		if admission.Spend != nil && s.recorder.Billable(s.config) {
			return nil, stack.Wrap(admission.Spend)
		}
		// Admitted, the response's money is set aside before the provider is asked, so the
		// other routers count it while it is generated. The cap it is fitted to is this
		// model's: a fallback or a hedge child fits the caller's params to its own model.
		params = s.fitted(params, admission)
		ctx = context.WithValue(ctx, admissionKey{}, admission)
		if ctx, err = s.reserve(ctx, params, admission.Unfunded); err != nil {
			return nil, stack.Wrap(err)
		}
	}
	// The screen is started before the model is asked so the two overlap from the first
	// byte, rather than the screen waiting on however long the provider takes to accept.
	var verdict <-chan error
	if s.screen != nil {
		verdict = s.screen(ctx, s.owner, params.Input)
	}
	open := func(ctx context.Context, fitted llm.ResponseParams) (*llm.Stream, *atomic.Bool, []candidateKey, error) {
		var handedOver atomic.Bool
		stream, err := s.attempt(ctx, fitted, nil, &handedOver)
		return stream, &handedOver, nil, err
	}
	if s.hedges(params) {
		open = func(ctx context.Context, fitted llm.ResponseParams) (*llm.Stream, *atomic.Bool, []candidateKey, error) {
			return s.hedged(ctx, fitted, caller)
		}
	}
	// Measured once per request, up to its first attempt: a hedge or a fallback starts later by
	// design, which is not the router's own time.
	routing.ObserveLLMStage(s.config, routing.StageRouter, time.Since(enteredAt))
	tried := map[candidateKey]struct{}{
		candidateKeyOf(s.config): {},
	}
	passedOver := s.passesOver(params)
	if passedOver {
		if alternate, err := s.fallback(ctx, caller, maps.Clone(tried)); err == nil {
			handed = true
			return screened(ctx, alternate, verdict), nil
		}
	}
	stream, handedOver, hedgedTried, err := open(ctx, params)
	for _, key := range hedgedTried {
		tried[key] = struct{}{}
	}
	if err == nil {
		handed = true
		if !passedOver && s.fallback != nil && params.PreviousResponseID == "" && params.Conversation == "" {
			stream = s.withStreamFallback(ctx, stream, s.config, handedOver, caller, tried, s.fallback)
		}
		return screened(ctx, stream, verdict), nil
	}
	if passedOver || ctx.Err() != nil || s.fallback == nil || params.PreviousResponseID != "" || params.Conversation != "" {
		return nil, stack.Wrap(err)
	}
	var apiError *openai.Error
	// 402 is the provider's billing, not the request: Gemini answers it for every request
	// once prepaid credit runs out, and a call pinned to it would never be answered again.
	if errors.As(err, &apiError) && apiError.StatusCode < 500 && apiError.StatusCode != 401 && apiError.StatusCode != 402 && apiError.StatusCode != 403 && apiError.StatusCode != 404 && apiError.StatusCode != 408 && apiError.StatusCode != 429 && !llm.Failoverable(err) {
		return nil, stack.Wrap(err)
	}
	alternate, fallbackErr := s.fallback(ctx, caller, tried)
	if fallbackErr != nil {
		return nil, stack.Wrap(routing.Join(fmt.Errorf("for the model %q, %w", s.config.Name(), err), fallbackErr))
	}
	routing.CountHandover(routing.LLM, s.config, err)
	handed = true
	return screened(ctx, alternate, verdict), nil
}

// withStreamFallback attaches pre-output failover to stream so a provider that accepts the
// request and then sends a credit, quota, auth, or transient error before any output moves to
// the next candidate in the alias or priority list.
func (s *Session) withStreamFallback(
	ctx context.Context,
	stream *llm.Stream,
	current routing.ProviderConfig,
	handedOver *atomic.Bool,
	caller llm.ResponseParams,
	tried map[candidateKey]struct{},
	fallback func(context.Context, llm.ResponseParams, map[candidateKey]struct{}) (*llm.Stream, error),
) *llm.Stream {
	if stream == nil || fallback == nil || caller.PreviousResponseID != "" || caller.Conversation != "" {
		return stream
	}
	return stream.Fallback(ctx, llm.FallbackOptions{
		CanFailover: llm.Failoverable,
		BeforeSettle: func() {
			if handedOver != nil {
				handedOver.Store(true)
			}
		},
		Open: func(openCtx context.Context, err error) (*llm.Stream, error) {
			if openCtx.Err() != nil {
				if hold, ok := ctx.Value(quotaHoldKey{}).(*quota.Reservation); ok && hold != nil {
					hold.Release(context.WithoutCancel(ctx))
				}
				return nil, stack.Wrap(openCtx.Err())
			}
			alternate, fallbackErr := fallback(openCtx, caller, tried)
			if fallbackErr != nil {
				if hold, ok := ctx.Value(quotaHoldKey{}).(*quota.Reservation); ok && hold != nil {
					hold.Release(context.WithoutCancel(ctx))
				}
				if errors.Is(fallbackErr, llm.ErrNoOtherModel) {
					return nil, stack.Wrap(err)
				}
				return nil, stack.Wrap(routing.Join(fmt.Errorf("for the model %q, %w", current.Name(), err), fallbackErr))
			}
			routing.CountHandover(routing.LLM, current, err)
			return alternate, nil
		},
	})
}

// passesOver reports whether a response is asked of the other candidates before this
// session's own model, because that model would ignore the tools the response offers. It
// is asked of its own model still when none of them answers, which is all a target naming
// only such a model has. A response continuing from one the provider holds stays put.
func (s *Session) passesOver(params llm.ResponseParams) bool {
	return s.config.IgnoresTools && len(params.Tools) > 0 && s.fallback != nil &&
		params.PreviousResponseID == "" && params.Conversation == ""
}

// counted reports whether this session's answers count toward a daily limit. A mock
// answer costs nothing and is what a load test asks for by the thousand.
func (s *Session) counted() bool { return s.config.Provider != mock.ProviderName }

// charged is whose day the turn ctx asks for is counted on. In a session a backend opened,
// it is whoever sent the turn: the backend, which is never counted, or the user the session
// was opened for, with their own token. Any other session's turns are its opener's, as a
// session only its opener and their backend can reach.
func (s *Session) charged(ctx context.Context) routing.Caller {
	// A turn a scheduled task fired is the customer's spend, never the end
	// user's: they agreed to the task once, not to each time it runs.
	if routing.ScheduledTurn(ctx) {
		return routing.Caller{ServerSide: true}
	}
	if sender, ok := routing.CallerFrom(ctx); ok && s.owner.Caller.ServerSide {
		return sender
	}
	return s.owner.Caller
}

// reserveQuota atomically reserves one message and an estimated token hold against the daily
// limit before the provider is asked. A session that is not counted reserves nothing.
func (s *Session) reserveQuota(ctx context.Context, params llm.ResponseParams) (*quota.Reservation, error) {
	if s.quota == nil || !s.counted() {
		return nil, nil
	}
	output := int64(params.MaxOutputTokens)
	if output <= 0 {
		output = holdOutputTokens
	}
	estimated := llm.Compose(params).Total() + output
	hold, _, err := s.quota.Reserve(ctx, s.owner.CustomerID, s.charged(ctx), estimated)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return hold, nil
}

// debit charges the daily limit for the tokens a settled response used. A session that is
// not counted is never charged.
func (s *Session) debit(ctx context.Context, charged routing.Caller, tokens int64, losingHedge bool) {
	if !s.counted() {
		return
	}
	if hold, ok := ctx.Value(quotaHoldKey{}).(*quota.Reservation); ok && hold != nil {
		if losingHedge {
			hold.AddTokens(ctx, tokens)
			return
		}
		hold.Commit(ctx, tokens)
		return
	}
	s.quota.Debit(ctx, s.owner.CustomerID, charged, tokens)
}

// screened attaches a verdict to a stream, when there is both.
func screened(ctx context.Context, stream *llm.Stream, verdict <-chan error) *llm.Stream {
	if stream == nil || verdict == nil {
		return stream
	}
	return stream.Screen(ctx, verdict)
}

func (s *Session) addChild(child *Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.children == nil {
		s.children = map[*Session]struct{}{}
	}
	s.children[child] = struct{}{}
	return true
}
func (s *Session) releaseChild(child *Session) {
	_ = child.Close()
	s.mu.Lock()
	delete(s.children, child)
	s.mu.Unlock()
}

// callFailure is err as llm.CallFailure: the status and error code the provider answered a
// request that failed before its stream began, and whether the request ran on the customer's
// own account (their own key or their own model), which only this session knows. A caller is
// told an account is out of quota or its key refused only on that account (llm.FailureReason).
func (s *Session) callFailure(err error) error {
	failure := &llm.CallFailure{Err: err, CustomerAccount: s.config.BYOK || s.config.Provider == routing.CustomProvider}
	if refused, ok := errors.AsType[*openai.Error](err); ok {
		failure.Status, failure.Code = refused.StatusCode, cmp.Or(refused.Code, refused.Type)
	} else if refused, ok := errors.AsType[*anthropic.Error](err); ok {
		failure.Status, failure.Code = refused.StatusCode, string(refused.Type())
		// Anthropic answers an account with no credit left as a 400 invalid_request_error that
		// only its message tells from a bad request (keypool's creditTooLow).
		if failure.Status == http.StatusBadRequest && strings.HasPrefix(anthropicMessage(refused), "Your credit balance is too low") {
			failure.Code = llm.CreditTooLow
		}
	}
	return failure
}

// keyRefused reports whether the vendor refused the key a request was made with: 401 for a key
// it does not know, 403 for one it does not let at the model. Every vendor whose factory takes a
// key of the instance's own answers through OpenAI's client or Anthropic's.
func keyRefused(err error) bool {
	status := 0
	if refused, ok := errors.AsType[*openai.Error](err); ok {
		status = refused.StatusCode
	} else if refused, ok := errors.AsType[*anthropic.Error](err); ok {
		status = refused.StatusCode
	}
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// createErrorCode says why a request ended before the provider answered it: the caller
// cancelling it, which is no fault of the provider's, or the provider failing it.
func createErrorCode(ctx context.Context) string {
	if ctx.Err() != nil {
		return routing.ErrorCancelled
	}
	return "create_failed"
}

// anthropicMessage is the message of the error object in refused's body, or "".
func anthropicMessage(refused *anthropic.Error) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(refused.RawJSON()), &body) != nil {
		return ""
	}
	return body.Error.Message
}
