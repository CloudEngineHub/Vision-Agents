package stsrouter

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// Session is a live conversation attached to one customer. It forwards the provider's
// events and records a stat row per completed reply on the way past.
//
// It also keeps the one promise the contract makes about barge-in: once a reply has been
// reported interrupted, or the caller has asked for it to be, no more of its audio gets
// through. A provider learns of an interrupt one round trip after the caller, and the
// chunks in that gap would otherwise play as a tail on the words the caller cut off.
type Session struct {
	provider sts.STS
	// config is the routing identity of the provider. Stats and health are keyed by it,
	// so a provider registered under a different name still aggregates coherently.
	config   routing.ProviderConfig
	owner    routing.Owner
	recorder *routing.Recorder
	// backend records the text model a voice hands its reasoning to, which is billed as
	// that model.
	backend *routing.Recorder
	// id names the session on its own rows, as their operation, and on the rows of work it
	// set going, as their parent_session.
	id string
	// quota counts each reply on the caller's day, and ctx is what it is asked on: the
	// context the session was opened with, without its cancellation, since a reply the caller
	// hung up on cost as much as one they heard.
	quota *quota.Limiter
	ctx   context.Context

	events         chan sts.Event
	assembler      *sts.TranscriptAssembler
	suppressInput  bool
	suppressOutput bool

	mu sync.Mutex
	// inFlight tracks replies that have not been settled into a stat row yet.
	inFlight map[string]*reply
	settled  map[string]struct{}
	// billed is the backend responses and transcribed turns already recorded, so one reported
	// twice is a row once: the usage id keeps it out of the table, and this out of the live
	// spend, which adds every row it is handed.
	billed map[string]struct{}
	// heardMs is the caller's audio forwarded since the last reply settled, which is the
	// audio the next reply is billed against, and typed the typed turns sent since.
	heardMs float64
	typed   int64
	// countedGeneration is the latest reply the vendor counted the billed audio of, whose
	// running total takes in all the audio of the replies before it.
	countedGeneration int
	// reportedSeconds is the vendor's last running total of the seconds the session has been
	// open, and billedSeconds what the session's rows have billed of them. finalSeconds is
	// whether the vendor sent the report it sends as the session closes, and openedAt is when
	// the session was opened, which the seconds are counted from without one.
	reportedSeconds, billedSeconds int64
	finalSeconds                   bool
	sawVideo                       bool
	openedAt                       time.Time
	// current is the generation of the reply in flight, and staleBelow the highest one
	// whose audio is no longer wanted.
	current    int
	staleBelow int
	// lease holds a minute of the conversation while it runs, so the other routers count it
	// before its replies are recorded.
	lease *routing.Lease
	// spent is the refusal of the caller's day, once a reply has spent it.
	spent error
	// closedErr is the non-transient policy or quota refusal that made unpaid close the
	// session. forward emits it as one non-fatal sts.Error before closing events so the
	// caller knows why the session ended rather than seeing a silent close. eventsClosed
	// records that forward already exited without emitting a refusal, so a late unpaid
	// close cannot claim ClosedUnpaid when nothing will deliver the event.
	closedErr    error
	eventsClosed bool
	// timing is what the session's "speech-to-speech timing" line says of it.
	timing timing

	closeOnce sync.Once
}

// leaseRenew is how often a conversation's lease is renewed, for three times as long.
var leaseRenew = routing.LeaseRenew

// stsTokensPerMinute is what a minute of conversation is held at in tokens, half heard and
// half spoken, beside its seconds and audio.
const stsTokensPerMinute = 2_000

var leaseMinute = pricing.Quantities{
	pricing.SessionSeconds: 60, pricing.AudioMs: 60_000,
	pricing.InputTokens: stsTokensPerMinute / 2, pricing.OutputTokens: stsTokensPerMinute / 2,
}

// leaseFor returns one minute's reservation for a session. Session-billed models (such as
// GPT-Live) bill only SessionSeconds, so an AudioMs rate a price list still carries for one
// must not be reserved beside them: that would hold twice the real cost.
func leaseFor(capabilities sts.Capabilities) pricing.Quantities {
	if capabilities.SessionBilled {
		return pricing.Quantities{pricing.SessionSeconds: 60}
	}
	return leaseMinute
}

// timing is what a session has taken and answered so far, for its timing line.
type timing struct {
	// tookMs is all the caller's audio the provider took, which heardMs only holds since the
	// last reply.
	tookMs                    float64
	inputTokens, outputTokens int64
	replies                   int
	// firstByteMs is how long the caller waited for the first reply that answered a wait, and
	// zero while none has: a reply nobody waited for, such as the greeting, reports no wait.
	firstByteMs float64
	// errorCode and errorMessage are the session's first failure, of a reply or of its own.
	errorCode, errorMessage string
}

// reply is what the session remembers about one response until it completes.
type reply struct {
	// startedAt is when the model began, so the stat row is stamped with when the customer
	// was answered rather than when the audio finished.
	startedAt time.Time
	// errorCode is set when the provider reported a failure for this reply. It turns the
	// completion into a failed row rather than adding a second one.
	errorCode string
}

func newSession(
	ctx context.Context,
	provider sts.STS,
	config routing.ProviderConfig,
	owner routing.Owner,
	recorder, backend *routing.Recorder,
	limiter *quota.Limiter,
) *Session {
	return newSessionWithSuppression(ctx, provider, config, owner, recorder, backend, limiter, false, false)
}

func newSessionWithSuppression(
	ctx context.Context,
	provider sts.STS,
	config routing.ProviderConfig,
	owner routing.Owner,
	recorder, backend *routing.Recorder,
	limiter *quota.Limiter,
	suppressInput, suppressOutput bool,
) *Session {
	// The session's rows, its side rows included, add up on a Spent of its own for its timing
	// line, and still to what the socket that opened it spent.
	owner.Spent = owner.Spent.Part()
	session := &Session{
		provider:       provider,
		config:         config,
		owner:          owner,
		recorder:       recorder,
		backend:        backend,
		id:             uuid.NewString(),
		quota:          limiter,
		ctx:            context.WithoutCancel(ctx),
		events:         make(chan sts.Event, sts.EmitterBuffer),
		assembler:      sts.NewTranscriptAssembler(),
		suppressInput:  suppressInput,
		suppressOutput: suppressOutput,
		inFlight:       map[string]*reply{},
		settled:        map[string]struct{}{},
		billed:         map[string]struct{}{},
		openedAt:       time.Now(),
	}
	session.lease = routing.StartLeaseEvery(recorder, config, owner, "sts", session.id, leaseFor(provider.Capabilities()), leaseRenew, 3*leaseRenew, nil)
	goroutine.Go(ctx, session.forward)
	return session
}

// ProcessAudio streams the caller's speech to the selected provider. Only audio the provider
// took is counted toward the next reply.
func (s *Session) ProcessAudio(pcm sts.PcmData, participant sts.Participant) error {
	if err := s.unpaid(); err != nil {
		return err
	}
	if err := s.provider.ProcessAudio(pcm, participant); err != nil {
		return err
	}
	s.mu.Lock()
	s.heardMs += pcm.DurationMs()
	s.timing.tookMs += pcm.DurationMs()
	s.mu.Unlock()
	return nil
}

// SendText injects a typed turn, which the next row carries as a message: some vendors bill
// each one.
func (s *Session) SendText(text string, participant sts.Participant) error {
	if err := s.unpaid(); err != nil {
		return err
	}
	if err := s.provider.SendText(text, participant); err != nil {
		return err
	}
	s.mu.Lock()
	s.typed++
	s.mu.Unlock()
	return nil
}

// SendFrame offers the model a still image.
func (s *Session) SendFrame(frame llm.ImagePart) error {
	if err := s.provider.SendFrame(frame); err != nil {
		return err
	}
	s.mu.Lock()
	s.sawVideo = true
	s.mu.Unlock()
	return nil
}

// SetInstructions changes the system prompt, where the model allows it.
func (s *Session) SetInstructions(text string) error { return s.provider.SetInstructions(text) }

// SetTools replaces what the model may call, where the model allows it.
func (s *Session) SetTools(tools []llm.Tool) error { return s.provider.SetTools(tools) }

// Answer returns what a tool produced.
func (s *Session) Answer(callID string, output string, err error) error {
	if refused := s.unpaid(); refused != nil {
		return refused
	}
	return s.provider.Answer(callID, output, err)
}

// AnswersWithoutTools reports whether the model's reply to a tool result can be asked to call
// no tool.
func (s *Session) AnswersWithoutTools() bool {
	answerer, ok := s.provider.(sts.ToolFreeAnswerer)
	return ok && answerer.AnswersWithoutTools()
}

// AnswerWithoutTools returns what a tool produced and asks for a reply that calls no tool,
// where the model can be asked that (AnswersWithoutTools).
func (s *Session) AnswerWithoutTools(callID string, output string, err error) error {
	answerer, ok := s.provider.(sts.ToolFreeAnswerer)
	if !ok {
		return stack.Wrap(sts.ErrNoToolChoice)
	}
	if refused := s.unpaid(); refused != nil {
		return refused
	}
	return answerer.AnswerWithoutTools(callID, output, err)
}

// Prompt asks the model to speak, guided by the text.
func (s *Session) Prompt(text string) error {
	if err := s.unpaid(); err != nil {
		return err
	}
	return s.provider.Prompt(text)
}

// unpaid is why the conversation may not take its next turn: its lease was refused, or its
// replies spent the caller's day, and a voice model replies to every turn with nothing else to
// stop it. Money that ran out, or a day spent, closes the session, and every turn after answers
// the same refusal. Money that could not be checked (holds not shared, a balance unread) refuses
// the turn and keeps the session, which takes turns again once a renewal lands.
func (s *Session) unpaid() error {
	err := s.lease.Err()
	if err == nil {
		s.mu.Lock()
		err = s.spent
		s.mu.Unlock()
	}
	if err == nil {
		return nil
	}
	if !policy.Transient(err) {
		_ = s.closeFor(err)
	}
	return stack.Wrap(err)
}

// UpdatesCalls reports whether the model can be told how an open tool call is going.
func (s *Session) UpdatesCalls() bool {
	updater, ok := s.provider.(sts.CallUpdater)
	return ok && updater.UpdatesCalls()
}

// UpdateCall has the model speak about an open call, where it can (UpdatesCalls).
func (s *Session) UpdateCall(update sts.CallUpdate) error {
	updater, ok := s.provider.(sts.CallUpdater)
	if !ok {
		return sts.ErrNoCallUpdates
	}
	return updater.UpdateCall(update)
}

// Interrupt stops the reply in flight. Its audio stops being forwarded at once, before the
// provider has heard about it, since the caller has already stopped listening.
func (s *Session) Interrupt(playedMs int) error {
	s.mu.Lock()
	if s.current > s.staleBelow {
		s.staleBelow = s.current
	}
	s.mu.Unlock()
	return s.provider.Interrupt(playedMs)
}

// Events returns the provider's events. The channel closes when the session closes.
func (s *Session) Events() <-chan sts.Event { return s.events }

// Provider is the provider serving this session.
func (s *Session) Provider() string { return s.config.Provider }

// Model is the model serving this session.
func (s *Session) Model() string { return s.config.Model }

// Voice is the voice speaking. Empty when the vendor picked it and cannot say which.
func (s *Session) Voice() string {
	if voiced, ok := s.provider.(sts.Voiced); ok {
		return voiced.Voice()
	}
	return ""
}

// SampleRate is the rate the model speaks at.
func (s *Session) SampleRate() int { return s.provider.SampleRate() }

// Capabilities is what the model serving this session can be asked for.
func (s *Session) Capabilities() sts.Capabilities { return s.provider.Capabilities() }

// Quote is what that usage of this session's provider costs on its totals, as a reply whose
// vendor reports no split by modality is priced, so a caller can report a cost without
// reaching for the router's prices. A row with a split is priced by the split instead.
//
// A vendor that bills the session's seconds rather than its replies (SessionBilled) has its
// replies recorded free, so a reply quotes nothing: what such a session costs is its seconds,
// which only the vendor's reports say, as they arrive, and its rows bill.
func (s *Session) Quote(usage routing.Usage) pricing.Quote {
	if s.provider.Capabilities().SessionBilled {
		return pricing.Quote{}
	}
	return s.recorder.Quote(s.config, usage)
}

// Close ends the session. The event channel closes once the provider's events are drained.
func (s *Session) Close() error { return s.closeFor(nil) }

// ClosedUnpaid reports whether unpaid initiated closing this session and will deliver (or
// has delivered) the refusal on Events(). Callers that also receive the error synchronously
// can use this to avoid emitting a duplicate error without hiding refusals after Close().
func (s *Session) ClosedUnpaid() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closedErr != nil
}

// closeFor ends the session once, recording cause when unpaid initiated the close so a
// later unpaid call cannot inject a refusal onto a session closed for another reason, and
// only while forward has not already exited without emitting a refusal.
func (s *Session) closeFor(cause error) error {
	var err error
	s.closeOnce.Do(func() {
		if cause != nil {
			s.mu.Lock()
			if !s.eventsClosed {
				s.closedErr = cause
			}
			s.mu.Unlock()
		}
		err = s.provider.Close()
		s.lease.Stop()
	})
	return err
}

// forward relays provider events, recording statistics, assembling standardized transcripts,
// and dropping stale audio and output transcripts as they pass.
func (s *Session) forward() {
	defer close(s.events)

	for event := range s.provider.Events() {
		s.relay(event)
	}
	s.mu.Lock()
	closedErr := s.closedErr
	if closedErr == nil {
		s.eventsClosed = true
	}
	s.mu.Unlock()
	if closedErr != nil {
		// Sent directly rather than through relay/observe: a customer credit or daily-limit
		// refusal is not a vendor failure and must not record a failed vendor request stat.
		// Record on s.timing so logTiming reports success=false and the refusal code.
		refusal := sts.Error{
			Provider: s.config.Provider,
			Model:    s.config.Model,
			Context:  refusalContext(closedErr),
			Err:      closedErr,
		}
		s.failed(refusal)
		s.events <- refusal
	}
	s.recordTrailing()
	s.logTiming()
}

func refusalContext(err error) string {
	if code := policy.Code(err); code != "" {
		return code
	}
	if errors.Is(err, quota.ErrExhausted) {
		return "quota_exhausted"
	}
	return ""
}

// relay enriches, filters, meters, and emits one provider event without slice allocations
// on the hot audio path.
func (s *Session) relay(event sts.Event) {
	switch typed := event.(type) {
	case sts.Disconnected:
		if typed.Reason == "resuming" || !typed.Clean {
			s.assembler.MarkGap()
		}
		s.events <- typed

	case sts.SpeechStarted:
		s.events <- s.assembler.ObserveSpeechStarted(typed)

	case sts.SpeechStopped:
		s.events <- s.assembler.ObserveSpeechStopped(typed)

	case sts.InputTranscript:
		if s.suppressInput {
			return
		}
		if enriched, ok := s.assembler.ObserveInput(typed); ok {
			s.events <- enriched
		}

	case sts.OutputTranscript:
		if s.suppressOutput {
			return
		}
		s.mu.Lock()
		stale := typed.Generation > 0 && typed.Generation <= s.staleBelow
		s.mu.Unlock()
		if stale {
			return
		}
		if enriched, ok := s.assembler.ObserveOutput(typed); ok {
			s.events <- enriched
		}

	case sts.ResponseComplete:
		if !s.observe(typed) {
			return
		}
		closing, updated := s.assembler.CompleteResponse(typed)
		if closing != nil && !s.suppressOutput {
			s.events <- *closing
		}
		s.events <- updated

	default:
		if s.observe(event) {
			s.events <- event
		}
	}
}

// logTiming writes the session's one "speech-to-speech timing" line once its last row is
// recorded: what the caller said and the replies, how long the first reply a caller waited for
// kept them waiting, and what every row the session recorded cost, the rows of the models it
// handed work to included. Its operation is the session's id, which its rows carry too. With
// no reply that answered a wait, nothing was waited for, so the wait is left out rather than
// logged as zero.
func (s *Session) logTiming() {
	costMicros, _, _ := s.owner.Spent.Total()
	s.mu.Lock()
	timed := s.timing
	s.mu.Unlock()
	logged := append(routing.LoggedCall(s.owner.CallID, s.owner, s.config), "operation", s.id,
		"audio_ms", int64(timed.tookMs), "input_tokens", timed.inputTokens, "output_tokens", timed.outputTokens,
		"replies", timed.replies)
	if timed.firstByteMs > 0 {
		logged = append(logged, "ttfb_ms", timed.firstByteMs)
	}
	logged = append(logged, "duration_ms", milliseconds(time.Since(s.openedAt)), "cost_micros", costMicros,
		"success", timed.errorCode == "", "error_code", timed.errorCode)
	if timed.errorMessage != "" {
		logged = append(logged, "error", store.SafeLogText(timed.errorMessage))
	}
	slog.Info("speech-to-speech timing", logged...)
}

func milliseconds(elapsed time.Duration) float64 { return float64(elapsed.Microseconds()) / 1000 }

// answered counts a reply on the session's timing line, which waits for the first one a caller
// waited for.
func (s *Session) answered(complete sts.ResponseComplete) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timing.replies++
	s.timing.inputTokens += complete.Usage.InputTokens
	s.timing.outputTokens += complete.Usage.OutputTokens
	if s.timing.firstByteMs == 0 {
		s.timing.firstByteMs = complete.TimeToFirstByteMs
	}
}

// failed keeps the session's first failure for its timing line.
func (s *Session) failed(failure sts.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timing.errorCode != "" {
		return
	}
	s.timing.errorCode, s.timing.errorMessage = errorCode(failure), failure.Error()
}

// recordTrailing records what the session streamed after its last reply settled, which no
// event reports: the caller's audio and the typed turns since. It is recorded only where the
// price list bills it, the vendors priced on the caller's audio or on each message, and is
// marked as the router's own count. A vendor that bills the session's seconds has none: the
// seconds are the whole bill, the time after the last reply included, and billUnreported bills
// those the vendor never got to report.
func (s *Session) recordTrailing() {
	s.mu.Lock()
	heardMs, typed := s.heardMs, s.typed
	s.heardMs, s.typed = 0, 0
	s.mu.Unlock()
	if s.provider.Capabilities().SessionBilled {
		s.billUnreported()
		return
	}

	stat := routing.Stat{
		Owner:       s.owner,
		StartedAt:   time.Now().UTC(),
		OperationID: s.id,
		Usage:       routing.Usage{AudioMs: int64(heardMs)},
		Success:     true,
		Unmeasured:  true,
	}
	stat.Use(pricing.Quantities{pricing.Messages: typed})
	if stat.AudioMs == 0 && typed == 0 || !s.recorder.QuoteStat(s.config, stat).Rated {
		return
	}
	stat.MeasuredByRouter()
	s.recorder.Record(s.config, stat)
}

// parentSession is the attribute naming the session whose rows a row of delegated or added
// work belongs with.
const parentSession = "parent_session"

// observe records what an event means for the books and reports whether it is forwarded.
func (s *Session) observe(event sts.Event) bool {
	switch typed := event.(type) {
	case sts.ResponseStarted:
		s.mu.Lock()
		if _, done := s.settled[typed.ResponseID]; done {
			s.mu.Unlock()
			return false
		}
		s.inFlight[typed.ResponseID] = &reply{startedAt: typed.At}
		s.current = typed.Generation
		s.mu.Unlock()

	case sts.AudioChunk:
		s.mu.Lock()
		stale := typed.Generation <= s.staleBelow
		s.mu.Unlock()
		return !stale

	case sts.ResponseComplete:
		// One reply is one unit of billable work, the way one utterance is for a voice.
		// An interrupted one still cost the model's time and still cost money.
		settled, heardMs, typedTurns, fresh := s.settle(typed)
		if !fresh {
			return false
		}
		s.answered(typed)
		audioMs := int64(heardMs)
		carried := false
		switch {
		case typed.Usage.AudioBilled:
			// The vendor counts the audio it bills, replies heard over a gap in the caller's
			// stream included, so its count replaces the caller's audio.
			audioMs = typed.Usage.BilledAudioMs
			s.mu.Lock()
			s.countedGeneration = max(s.countedGeneration, typed.Generation)
			s.mu.Unlock()
		case s.provider.Capabilities().BilledAudio:
			// A reply cut off before the vendor counted it: the vendor's next count includes
			// what the caller said meanwhile, and if none comes the session's last row bills
			// it, so it is carried rather than billed here. The vendor bills the audio it sent
			// too, so a reply settled without a count carries its own speech, unless a count
			// since, of a later reply, already took it in.
			audioMs, carried = 0, true
			s.mu.Lock()
			s.heardMs += heardMs
			if typed.Generation > s.countedGeneration {
				s.heardMs += typed.AudioDurationMs
			}
			s.mu.Unlock()
		}
		stat := routing.Stat{
			Owner:       s.owner,
			StartedAt:   settled.startedAt,
			OperationID: s.id,
			Usage: routing.Usage{
				AudioMs:           audioMs,
				InputTokens:       typed.Usage.InputTokens,
				CachedInputTokens: typed.Usage.CachedInputTokens,
				OutputTokens:      typed.Usage.OutputTokens,
			},
			Meters:     modalityMeters(typed.Usage),
			Attributes: usageAttributes(typed.Usage),
			// Time to first byte is what the caller actually waited for; the rest of the
			// reply arrives while they are already hearing it.
			LatencyMs:   typed.TimeToFirstByteMs,
			Success:     settled.errorCode == "",
			Interrupted: typed.Interrupted,
			ErrorCode:   settled.errorCode,
			// A vendor that bills the session's seconds bills them in SessionUsage, so the
			// reply is kept for its timing and not billed again. Any tokens it charges beside them
			// are in TokenUsage, so the vendor's cost is not on the reply either.
			Free:          s.provider.Capabilities().SessionBilled,
			CostElsewhere: s.provider.Capabilities().SessionBilled,
		}
		stat.Use(pricing.Quantities{pricing.Messages: typedTurns})
		if carried {
			// Its zero is the router's to give, not a vendor that said nothing.
			stat.MeasuredByRouter()
		}
		if typed.Usage.Estimated {
			// Cut off before the vendor said what it used: the adapter's count of what it
			// streamed stands in.
			stat.Estimated()
		}
		s.recorder.Record(s.config, stat)
		if stat.Free {
			// A session-billed model settles its tokens separately via TokenUsage or
			// BackendUsage, so the reply counts the turn itself without double-counting tokens.
			s.debit(0)
		} else {
			s.count(typed.Usage)
		}

	case sts.Error:
		s.failed(typed)
		// A failure that names a reply is settled by that reply's completion, so one
		// reply is still one row. Anything else is a session-level failure.
		if typed.ResponseID != "" && s.fail(typed.ResponseID, errorCode(typed)) {
			return true
		}
		s.recorder.Record(s.config, routing.Stat{
			Owner:       s.owner,
			StartedAt:   time.Now().UTC(),
			OperationID: s.id,
			Success:     false,
			Fatal:       typed.Fatal && !transportDrop(typed),
			ErrorCode:   errorCode(typed),
		})

	case sts.SessionUsage:
		s.billSeconds(typed.Seconds, typed.Video, typed.Final)
		return false

	case sts.TokenUsage:
		s.billTokens(typed)
		return false

	case sts.BackendUsage:
		s.billBackend(typed)
		return false

	case sts.TranscriptionUsage:
		s.billTranscription(typed)
		return false
	}
	return true
}

// count charges a reply to the caller's day, the way a text model's response is, and asks
// whether the day is spent now, so the session takes no turn the day has nothing left for.
func (s *Session) count(usage sts.Usage) {
	s.debit(usage.InputTokens + usage.OutputTokens)
}

func (s *Session) debit(tokens int64) {
	s.quota.Debit(s.ctx, s.owner.CustomerID, s.owner.Caller, tokens)
	if _, err := s.quota.Allow(s.ctx, s.owner.CustomerID, s.owner.Caller); err != nil {
		s.mu.Lock()
		s.spent = stack.Wrap(err)
		s.mu.Unlock()
	}
}

// billSeconds records the seconds the vendor says the session has been open since its last
// report, so a session that ends without a last word loses at most the time since. Each row's
// usage id is the session and the seconds billed by the end of it, so a report repeated bills
// nothing more. A total lower than the last is a vendor session started over, counted from
// zero.
func (s *Session) billSeconds(reported int64, video, final bool) {
	s.mu.Lock()
	grown := reported - s.reportedSeconds
	if grown < 0 {
		grown = reported
	}
	s.reportedSeconds = reported
	s.finalSeconds = s.finalSeconds || final
	s.sawVideo = s.sawVideo || video
	s.billedSeconds += max(grown, 0)
	billed := s.billedSeconds
	s.mu.Unlock()
	if grown <= 0 {
		return
	}
	var attributes map[string]string
	if video {
		attributes = map[string]string{"video": "true"}
	}
	// Settle refuses only work with no usage id, and every row here has one.
	_ = routing.Settle(routing.Meter{
		Recorder:    s.recorder,
		Config:      s.config,
		Owner:       s.owner,
		UsageID:     routing.UsageID("sts_session_seconds", s.id, strconv.FormatInt(billed, 10)),
		OperationID: s.id,
		Attributes:  attributes,
		Unmeasured:  true,
	}, pricing.Quantities{pricing.SessionSeconds: grown})
}

// billUnreported bills the seconds a session billed by its time was open beyond what its rows
// billed, when it ended with no final report: a caller who hung up before the vendor answered
// the close, or before its first report. The seconds are the router's clock from when the
// session opened, marked estimated and interrupted, as a reply cut off before its count is.
func (s *Session) billUnreported() {
	s.mu.Lock()
	open := int64(math.Round(time.Since(s.openedAt).Seconds()))
	grown := open - s.billedSeconds
	unreported := !s.finalSeconds && grown > 0
	video := s.sawVideo
	if unreported {
		s.billedSeconds = open
	}
	s.mu.Unlock()
	if !unreported {
		return
	}
	var attributes map[string]string
	if video {
		attributes = map[string]string{"video": "true"}
	}
	stat := routing.Stat{
		Owner:       s.owner,
		StartedAt:   time.Now().UTC(),
		UsageID:     routing.UsageID("sts_session_seconds", s.id, strconv.FormatInt(open, 10)),
		OperationID: s.id,
		Attributes:  attributes,
		Success:     true,
		Interrupted: true,
		Unmeasured:  true,
	}
	stat.Use(pricing.Quantities{pricing.SessionSeconds: grown})
	stat.Estimated()
	s.recorder.Record(s.config, stat)
}

// billTokens records token usage a session-billed vendor charges on top of its session time
// (such as Gemini Live Duplex 1's thinking tokens), billed once per sequence on this model.
func (s *Session) billTokens(used sts.TokenUsage) {
	if !used.Usage.Counted() || !s.first("tokens:"+strconv.FormatInt(used.Sequence, 10)) {
		return
	}
	fresh := max(used.Usage.InputTokens-used.Usage.CachedInputTokens, 0)
	quantities := pricing.Quantities{
		pricing.InputTokens:       fresh,
		pricing.CachedInputTokens: used.Usage.CachedInputTokens,
		pricing.OutputTokens:      used.Usage.OutputTokens,
	}
	attributes := map[string]string{parentSession: s.id}
	if used.Usage.ReasoningTokens > 0 {
		attributes["reasoning_tokens"] = strconv.FormatInt(used.Usage.ReasoningTokens, 10)
	}
	_ = routing.Settle(routing.Meter{
		Recorder:    s.recorder,
		Config:      s.config,
		Owner:       s.owner,
		UsageID:     routing.UsageID("sts_tokens", s.id, strconv.FormatInt(used.Sequence, 10)),
		OperationID: s.id,
		Attributes:  attributes,
		Unmeasured:  true,
	}, quantities)
	s.countTokens(used.Usage.InputTokens + used.Usage.OutputTokens)
}

// billBackend records a response of the text model the voice handed its reasoning to, as an
// LLM row of that model, priced as that model is, and billed once by the session and its
// response id.
func (s *Session) billBackend(used sts.BackendUsage) {
	if !s.first("backend:" + used.ResponseID) {
		return
	}
	attributes := map[string]string{parentSession: s.id}
	if used.ServiceTier != "" {
		attributes["service_tier"] = used.ServiceTier
	}
	if reasoning := used.Usage.OutputTokensDetails.ReasoningTokens; reasoning > 0 {
		attributes["reasoning_tokens"] = strconv.FormatInt(reasoning, 10)
	}
	provider := s.config.Provider
	if used.Provider != "" {
		provider = used.Provider
	}
	_ = routing.Settle(routing.Meter{
		Recorder:   s.backend,
		Config:     routing.ProviderConfig{Provider: provider, Model: used.Model, Region: s.config.Region, BYOK: s.config.BYOK},
		Owner:      s.owner,
		UsageID:    routing.UsageID("sts_backend", s.id, used.ResponseID),
		Attributes: attributes,
		// The voice relays the backend's responses without timing them.
		Unmeasured: true,
	}, llm.Response{ID: used.ResponseID, Usage: used.Usage, UsageReported: true})
	s.countTokens(used.Usage.InputTokens + used.Usage.OutputTokens)
}

// billTranscription records writing down a caller turn as a row of the transcriber, on this
// modality's price list, billed once by the turn's item id: by its tokens, or by the audio it
// heard for a transcriber billed by the second. A transcriber the price list does not rate
// for what it reported is still a row, counted unpriced or missing and alarmed, not dropped.
func (s *Session) billTranscription(used sts.TranscriptionUsage) {
	if !s.first("transcription:" + used.ItemID) {
		return
	}
	quantities := pricing.Quantities{
		pricing.InputTokens:  used.Usage.InputTokens,
		pricing.OutputTokens: used.Usage.OutputTokens,
		pricing.AudioMs:      used.AudioMs,
	}
	for meter, quantity := range modalityMeters(used.Usage) {
		quantities[meter] = quantity
	}
	_ = routing.Settle(routing.Meter{
		Recorder:   s.recorder,
		Config:     routing.ProviderConfig{Provider: s.config.Provider, Model: used.Model, Region: s.config.Region, BYOK: s.config.BYOK},
		Owner:      s.owner,
		UsageID:    routing.UsageID("sts_transcription", s.id, used.ItemID),
		Attributes: map[string]string{parentSession: s.id},
		Unmeasured: true,
	}, quantities)
	s.countTokens(used.Usage.InputTokens + used.Usage.OutputTokens)
}

func (s *Session) countTokens(tokens int64) {
	if tokens <= 0 {
		return
	}
	s.debit(tokens)
}

// first reports whether this is the first time the session bills the work key names.
func (s *Session) first(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, done := s.billed[key]; done {
		return false
	}
	s.billed[key] = struct{}{}
	return true
}

// fail marks a reply as failed, reporting whether it was still in flight.
func (s *Session) fail(responseID, code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	current, ok := s.inFlight[responseID]
	if !ok {
		return false
	}
	// The first failure is the one that explains the reply.
	if current.errorCode == "" {
		current.errorCode = code
	}
	return true
}

// settle takes a reply out of flight, so a late duplicate completion cannot bill twice, and
// claims the caller's audio heard and the turns typed since the last one. An interrupted reply
// also marks its generation stale, so audio still arriving for it is dropped. A reply the
// session never saw start is stamped with now.
func (s *Session) settle(complete sts.ResponseComplete) (reply, float64, int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, done := s.settled[complete.ResponseID]; done {
		return reply{}, 0, 0, false
	}
	s.settled[complete.ResponseID] = struct{}{}
	heardMs, typed := s.heardMs, s.typed
	s.heardMs, s.typed = 0, 0
	if complete.Interrupted && complete.Generation > s.staleBelow {
		s.staleBelow = complete.Generation
	}

	current, ok := s.inFlight[complete.ResponseID]
	if !ok {
		return reply{startedAt: time.Now().UTC()}, heardMs, typed, true
	}
	delete(s.inFlight, complete.ResponseID)
	return reply{startedAt: current.startedAt.UTC(), errorCode: current.errorCode}, heardMs, typed, true
}

// modalityMeters is the reply's tokens by modality, which a vendor that bills each at its
// own rate reports and the price list prices in place of the totals. Each input modality is
// fresh, its cached part taken out, as the totals' input tokens are. Nil for a vendor that
// reports no split, which is priced on its totals.
func modalityMeters(usage sts.Usage) pricing.Quantities {
	meters := pricing.Quantities{}
	add := func(meter pricing.Meter, quantity int64) {
		if quantity > 0 {
			meters[meter] = quantity
		}
	}
	add(pricing.InputTextTokens, usage.InputTextTokens-usage.CachedInputTextTokens)
	add(pricing.InputAudioTokens, usage.InputAudioTokens-usage.CachedInputAudioTokens)
	add(pricing.InputImageTokens, usage.InputImageTokens-usage.CachedInputImageTokens)
	add(pricing.CachedInputTextTokens, usage.CachedInputTextTokens)
	add(pricing.CachedInputAudioTokens, usage.CachedInputAudioTokens)
	add(pricing.CachedInputImageTokens, usage.CachedInputImageTokens)
	add(pricing.OutputTextTokens, usage.OutputTextTokens)
	add(pricing.OutputAudioTokens, usage.OutputAudioTokens)
	if len(meters) == 0 {
		return nil
	}
	return meters
}

// usageAttributes explains the reply's tokens without pricing them: the thinking, which the
// output already includes, and the part of the prompt the vendor's split leaves out, which
// Gemini Live does not bill.
func usageAttributes(usage sts.Usage) map[string]string {
	attributes := map[string]string{}
	if usage.ReasoningTokens > 0 {
		attributes["reasoning_tokens"] = strconv.FormatInt(usage.ReasoningTokens, 10)
	}
	split := usage.InputTextTokens + usage.InputAudioTokens + usage.InputImageTokens
	if missing := usage.InputTokens - split; split > 0 && missing > 0 {
		attributes["prompt_tokens_not_in_details"] = strconv.FormatInt(missing, 10)
	}
	if len(attributes) == 0 {
		return nil
	}
	return attributes
}

// transportDrop reports a read or write failure without a vendor refusal close code,
// matching sttrouter's policy so one dropped socket does not mark a model unavailable
// globally for the whole health window.
func transportDrop(failure sts.Error) bool {
	if failure.Context != "read" && failure.Context != "write" {
		return false
	}
	var closed *websocket.CloseError
	if !errors.As(failure.Err, &closed) {
		return true
	}
	switch code := closed.Code; {
	case code == websocket.CloseProtocolError, code == websocket.CloseUnsupportedData,
		code >= websocket.CloseInvalidFramePayloadData && code <= websocket.CloseMandatoryExtension,
		code >= 4000 && code <= 4999:
		return false
	}
	return true
}

func errorCode(failure sts.Error) string {
	if failure.Fatal {
		return "provider_fatal"
	}
	if failure.Context != "" {
		return failure.Context
	}
	return "provider_error"
}
