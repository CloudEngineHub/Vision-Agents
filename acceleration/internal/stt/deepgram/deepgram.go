// Package deepgram implements the stt.STT contract on top of Deepgram Flux.
//
// Flux reports evolving transcripts through TurnInfo events. Interim transcripts arrive
// as full replacements rather than deltas, which is why Update maps to
// stt.ModeReplacement.
package deepgram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	msginterfaces "github.com/deepgram/deepgram-go-sdk/v3/pkg/api/listen/v2/websocket/interfaces"
	clientinterfaces "github.com/deepgram/deepgram-go-sdk/v3/pkg/client/interfaces"
	interfacesv2 "github.com/deepgram/deepgram-go-sdk/v3/pkg/client/interfaces/v2"
	listenv2 "github.com/deepgram/deepgram-go-sdk/v3/pkg/client/listen/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "deepgram"

// DefaultModel is the unversioned English Flux alias.
const DefaultModel = "flux-general-en"

// MultilingualModel is the unversioned multilingual Flux alias.
const MultilingualModel = "flux-general-multi"

// Versioned Flux model identifiers. Passing a versioned name pins the exact Flux release
// instead of following the unversioned alias.
const (
	EnglishV1_0Model      = "flux-general-en-v1.0"
	EnglishV1_5Model      = "flux-general-en-v1.5"
	MultilingualV1_0Model = "flux-general-multi-v1.0"
	MultilingualV1_5Model = "flux-general-multi-v1.5"
)

// IsMultilingualModel reports whether model is the multilingual Flux alias or one of its
// versioned releases (such as flux-general-multi-v1.0 or flux-general-multi-v1.5), which
// are the Flux models that accept language_hint.
func IsMultilingualModel(model string) bool {
	return model == MultilingualModel || strings.HasPrefix(model, MultilingualModel+"-")
}

// keepAlivePeriod is how often the session is pinged. Flux closes a connection it has not
// been pinged on for 60 seconds and audio does not count towards that, so a conversation
// with a pause in it loses its transcriber without this. The SDK's own keepalive pings
// exactly on the deadline, which is too late to rely on.
const keepAlivePeriod = 20 * time.Second

// Options configures the provider. Only APIKey is required, and it falls back to
// DEEPGRAM_API_KEY.
type Options struct {
	APIKey string
	Model  string
	// BaseURL overrides the host (e.g. https://api.eu.deepgram.com for EU residency).
	BaseURL string
	// LanguageHints is only valid with a multilingual Flux model (flux-general-multi or a
	// versioned release such as flux-general-multi-v1.5).
	LanguageHints     []string
	EagerEotThreshold float64
	EotThreshold      float64
	EotTimeoutMs      int
	Keyterms          []string
	// MipOptOut excludes the request from the Model Improvement Partnership Program,
	// which is Deepgram's only route from an API call into a training set. It is also
	// what makes their retention promise apply: an opted-out request is kept "only for
	// the duration necessary to process" it.
	MipOptOut bool
	Logger    *slog.Logger
}

const closeSendWait = 250 * time.Millisecond

// STT is a Deepgram Flux speech-to-text session.
type STT struct {
	options Options
	logger  *slog.Logger
	emitter *stt.Emitter

	client *listenv2.WSCallback

	// done stops the keepalive, and pinging is what Close waits for so no ping is
	// attempted on a socket that is being torn down.
	done    chan struct{}
	pinging sync.WaitGroup

	mu sync.Mutex
	// participant is the speaker of the most recent audio, used to label transcripts
	// that arrive asynchronously.
	participant stt.Participant
	// lastAudioAt is when audio was last handed to Deepgram, so latency can be
	// reported as the delay between sending audio and hearing about it.
	lastAudioAt time.Time
	// utterance counts the runs of speech seen so far, ended marks that the current one is
	// over so the next transcript starts a new one, and turnIndex/hasTurn track Flux's own
	// turn_index so an Update followed by StartOfTurn for the same turn stays one utterance.
	utterance int64
	ended     bool
	turnIndex int
	hasTurn   bool
	started   bool
	closed    bool
	cancel    context.CancelFunc
}

// deepgramHost extracts the host (and optional port) from a BaseURL such as
// "https://api.eu.deepgram.com" or "api.eu.deepgram.com" for Deepgram's ClientOptionsV2.Host.
func deepgramHost(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if strings.Contains(rawURL, "://") {
		if parsed, err := url.Parse(rawURL); err == nil && parsed.Host != "" {
			return parsed.Host
		}
	}
	return strings.Trim(rawURL, "/")
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*STT, error) {
	keys := keypool.FromEnv(options.APIKey, "DEEPGRAM_API_KEY")
	if keys.Len() == 0 {
		return nil, stack.Wrap(errors.New("deepgram: api key is required (set DEEPGRAM_API_KEY)"))
	}
	// The SDK dials the socket itself, so a refusal cannot be handed to another key;
	// sessions only take the keys in turn.
	options.APIKey = keys.Next()
	if options.Model == "" {
		options.Model = DefaultModel
	}
	options.LanguageHints = fluxLanguageHints(options.LanguageHints)
	if len(options.LanguageHints) > 0 && !IsMultilingualModel(options.Model) {
		return nil, stack.Wrap(fmt.Errorf("deepgram: language hints require model %s (or a versioned %s-* model), got %s",
			MultilingualModel, MultilingualModel, options.Model))
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &STT{
		options: options,
		logger:  logger.With("provider", ProviderName, "model", options.Model),
		emitter: stt.NewEmitter(64),
		done:    make(chan struct{}),
	}, nil
}

// Start opens the Flux WebSocket. It returns once the connection is established.
func (s *STT) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return stack.Wrap(errors.New("deepgram: session closed"))
	}
	if s.started {
		s.mu.Unlock()
		return stack.Wrap(errors.New("deepgram: already started"))
	}
	s.started = true
	clientCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	transcription := &interfacesv2.FluxTranscriptionOptions{
		Model:             s.options.Model,
		Encoding:          "linear16",
		SampleRate:        stt.SampleRate,
		EotThreshold:      s.options.EotThreshold,
		EagerEotThreshold: s.options.EagerEotThreshold,
		EotTimeoutMs:      s.options.EotTimeoutMs,
		Keyterm:           s.options.Keyterms,
		LanguageHint:      s.options.LanguageHints,
		MipOptOut:         s.options.MipOptOut,
	}

	clientOpts := &clientinterfaces.ClientOptionsV2{}
	if host := deepgramHost(s.options.BaseURL); host != "" {
		clientOpts.Host = host
	}

	client, err := listenv2.NewWSUsingCallback(
		clientCtx,
		s.options.APIKey,
		clientOpts,
		transcription,
		&callbacks{stt: s},
	)
	if err != nil {
		cancel()
		return stack.Wrap(fmt.Errorf("deepgram: create client: %w", err))
	}
	if !client.Connect() {
		cancel()
		return stack.Wrap(errors.New("deepgram: connect failed"))
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		client.Stop()
		return stack.Wrap(errors.New("deepgram: session closed"))
	}
	s.client = client
	// Add to pinging under s.mu before Close can observe s.closed so Add cannot race Wait.
	s.pinging.Add(1)
	s.mu.Unlock()
	goroutine.Go(ctx, func() { s.keepAlive(client) })
	return nil
}

// keepAlive pings the socket until the session is closed.
func (s *STT) keepAlive(client *listenv2.WSCallback) {
	defer s.pinging.Done()

	ticker := time.NewTicker(keepAlivePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if err := client.WritePing(); err != nil {
				s.logger.Debug("keepalive ping failed", "error", err)
			}
		}
	}
}

// ProcessAudio streams one chunk of audio. The participant labels any transcript that
// results from it.
func (s *STT) ProcessAudio(pcm stt.PcmData, participant stt.Participant) error {
	if err := pcm.Validate(stt.SampleRate); err != nil {
		return fmt.Errorf("deepgram: %w", err)
	}

	s.mu.Lock()
	client, closed := s.client, s.closed
	s.participant = participant
	s.lastAudioAt = time.Now()
	s.mu.Unlock()

	if closed {
		return errors.New("deepgram: session closed")
	}
	if client == nil {
		return errors.New("deepgram: not started")
	}

	if _, err := client.Write(pcm.Bytes()); err != nil {
		return fmt.Errorf("deepgram: write audio: %w", err)
	}
	return nil
}

// Events returns transcript revisions.
func (s *STT) Events() <-chan stt.Event { return s.emitter.Events() }

// Close tears down the session and closes the event channel.
func (s *STT) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	client := s.client
	cancel := s.cancel
	s.mu.Unlock()

	// Cancel clientCtx before waiting on keepAlive so any SDK redial inside WritePing aborts.
	if cancel != nil {
		cancel()
	}
	close(s.done)
	s.pinging.Wait()

	if client != nil {
		client.Stop()
	}
	s.emitter.Close()
	return nil
}

// SetKeyterms implements stt.Retuner: Flux takes a new list on the open stream, and it
// replaces the one the stream started with.
func (s *STT) SetKeyterms(terms []string) error {
	s.mu.Lock()
	client, closed := s.client, s.closed
	s.mu.Unlock()
	if closed {
		return stack.Wrap(errors.New("deepgram: session closed"))
	}
	if client == nil {
		return stack.Wrap(errors.New("deepgram: not started"))
	}
	if err := client.Configure(&interfacesv2.FluxConfigureOptions{Keyterms: terms}); err != nil {
		return stack.Wrap(fmt.Errorf("deepgram: configure keyterms: %w", err))
	}
	return nil
}

// Provider implements stt.STT.
func (s *STT) Provider() string { return ProviderName }

// Model implements stt.STT.
func (s *STT) Model() string { return s.options.Model }

// Metering is the router's count of the audio it streams: Deepgram bills every second of
// audio sent, silence included, where a turn reports only its own window of it.
func (s *STT) Metering() stt.Metering { return stt.MeteredByRouter }

// Client exposes the underlying Deepgram client so callers can use Flux features this
// abstraction deliberately does not cover, such as mid-session Configure.
func (s *STT) Client() *listenv2.WSCallback {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// isClosing reports whether Close has started, so teardown noise can be ignored.
func (s *STT) isClosing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// snapshot returns the current speaker and how long ago audio was last sent.
func (s *STT) snapshot() (stt.Participant, float64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var latencyMs float64
	if !s.lastAudioAt.IsZero() {
		latencyMs = float64(time.Since(s.lastAudioAt).Microseconds()) / 1000
	}
	return s.participant, latencyMs
}

func (s *STT) handleTurnInfo(turn *msginterfaces.TurnInfoResponse) {
	participant, latencyMs := s.snapshot()
	text := strings.TrimSpace(turn.Transcript)

	switch turn.EventType {
	case msginterfaces.TurnEventUpdate:
		s.sendTranscript(participant, turn, text, stt.ModeReplacement, latencyMs)
	case msginterfaces.TurnEventEagerEndOfTurn:
		s.sendTranscript(participant, turn, text, stt.ModeReplacement, latencyMs)
	case msginterfaces.TurnEventEndOfTurn:
		s.sendTranscript(participant, turn, text, stt.ModeFinal, latencyMs)
		s.endUtterance()
	case msginterfaces.TurnEventStartOfTurn:
		// Flux can emit Update before StartOfTurn with the same turn_index; utteranceID
		// advances only when EndOfTurn closed the previous turn or turn_index moved on.
		s.sendTranscript(participant, turn, text, stt.ModeReplacement, latencyMs)
	case msginterfaces.TurnEventTurnResumed:
		// A resumed turn is the same run of speech carrying on after Flux thought it had
		// ended, so it keeps the number it already had.
		return
	default:
		s.logger.Debug("unhandled turn event", "event", turn.EventType)
	}
}

func (s *STT) sendTranscript(
	participant stt.Participant,
	turn *msginterfaces.TurnInfoResponse,
	text string,
	mode stt.Mode,
	latencyMs float64,
) {
	if text == "" {
		return
	}

	s.emitter.Send(stt.Transcript{
		Participant:      participant,
		Mode:             mode,
		Utterance:        s.utteranceID(turn.TurnIndex),
		Text:             text,
		Confidence:       turn.EndOfTurnConfidence,
		Language:         turnLanguage(turn.Languages, turn.Words),
		Words:            turnWords(turn.Words),
		Provider:         ProviderName,
		Model:            s.options.Model,
		ProcessingTimeMs: latencyMs,
		AudioDurationMs:  audioWindowMs(turn),
	})
}

// turnWords maps Flux's word list (including per-word language on flux-general-multi-v1.5)
// onto the shared stt.Word shape.
func turnWords(raw []msginterfaces.TurnWord) []stt.Word {
	if len(raw) == 0 {
		return nil
	}
	words := make([]stt.Word, len(raw))
	for i, w := range raw {
		words[i] = stt.Word{
			Text:       w.Word,
			Confidence: w.Confidence,
			Language:   w.Language,
		}
	}
	return words
}

// fluxLanguageHints translates router-level ISO language codes into the codes Deepgram
// Flux accepts in language_hint. Flux rejects bare "zh" with HTTP 400 (requiring "zh-CN"
// for Simplified Mandarin), uses "zh-HK" for Cantonese ("yue"), and uses "tl" for Tagalog
// ("fil"). Explicit locale subtags (such as "zh-CN", "zh-TW", "nl-BE") pass through.
func fluxLanguageHints(hints []string) []string {
	if len(hints) == 0 {
		return nil
	}
	out := make([]string, 0, len(hints))
	for _, raw := range hints {
		hint := strings.TrimSpace(raw)
		if hint == "" {
			continue
		}
		switch strings.ToLower(hint) {
		case "zh":
			out = append(out, "zh-CN")
		case "yue":
			out = append(out, "zh-HK")
		case "fil":
			out = append(out, "tl")
		default:
			out = append(out, hint)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// turnLanguage picks the primary language of a turn. The first non-empty entry in Flux's
// top-level languages list wins when present; otherwise the most frequent per-word language
// (breaking ties by first appearance) is used so callers reading Transcript.Language still
// get an answer on code-switched Flux 1.5 turns.
func turnLanguage(languages []string, words []msginterfaces.TurnWord) string {
	for _, lang := range languages {
		if trimmed := strings.TrimSpace(lang); trimmed != "" {
			return trimmed
		}
	}
	counts := make(map[string]int)
	order := make([]string, 0, len(words))
	for _, w := range words {
		lang := strings.TrimSpace(w.Language)
		if lang == "" {
			continue
		}
		if counts[lang] == 0 {
			order = append(order, lang)
		}
		counts[lang]++
	}
	var best string
	var bestCount int
	for _, lang := range order {
		if counts[lang] > bestCount {
			best = lang
			bestCount = counts[lang]
		}
	}
	return best
}

// endUtterance marks the current run of speech as over.
//
// The count moves on the next transcript rather than here, so the end and the start Flux
// sends between two utterances are one boundary between them rather than two.
func (s *STT) endUtterance() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ended = true
}

// utteranceID numbers the run of speech the next transcript belongs to.
func (s *STT) utteranceID(turnIndex int) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.utterance == 0 || s.ended || (s.hasTurn && turnIndex != s.turnIndex) {
		s.utterance++
		s.ended = false
	}
	s.turnIndex = turnIndex
	s.hasTurn = true
	return s.utterance
}

// audioWindowMs converts the turn's audio window, reported in seconds, to milliseconds.
func audioWindowMs(turn *msginterfaces.TurnInfoResponse) float64 {
	window := turn.AudioWindowEnd - turn.AudioWindowStart
	if window <= 0 {
		return 0
	}
	return window * 1000
}

// callbacks adapts the SDK's FluxMessageCallback to STT. It is a separate type because
// the SDK requires a Close(*CloseResponse) method, which would collide with STT.Close.
type callbacks struct {
	stt *STT
}

func (c *callbacks) Open(*msginterfaces.OpenResponse) error { return nil }

func (c *callbacks) Connected(response *msginterfaces.ConnectedResponse) error {
	resolved := make([]string, 0, len(response.ModelInfo))
	for _, info := range response.ModelInfo {
		if info.Name != "" {
			resolved = append(resolved, info.Name)
		}
	}
	c.stt.logger.Debug("flux session ready", "request_id", response.RequestID, "resolved_models", resolved)
	c.stt.emitter.Send(stt.Connected{
		Provider: ProviderName,
		Model:    c.stt.options.Model,
		At:       time.Now(),
	})
	return nil
}

func (c *callbacks) TurnInfo(response *msginterfaces.TurnInfoResponse) error {
	c.stt.handleTurnInfo(response)
	return nil
}

func (c *callbacks) ConfigureSuccess(*msginterfaces.ConfigureSuccessResponse) error { return nil }

func (c *callbacks) ConfigureFailure(*msginterfaces.ConfigureFailureResponse) error {
	c.stt.emitter.Send(stt.Error{
		Provider: ProviderName,
		Model:    c.stt.options.Model,
		Err:      providerfailure.Wrap(errors.New("configure rejected")),
		Context:  "configure",
	})
	return nil
}

func (c *callbacks) FatalError(response *msginterfaces.FatalErrorResponse) error {
	c.stt.emitter.Send(stt.Error{
		Provider: ProviderName,
		Model:    c.stt.options.Model,
		Err:      providerfailure.Wrap(fmt.Errorf("%s: %s", response.Code, response.Description)),
		Context:  "fatal",
		Fatal:    true,
	})
	return nil
}

func (c *callbacks) Close(*msginterfaces.CloseResponse) error {
	clean := c.stt.isClosing()
	c.stt.mu.Lock()
	c.stt.ended = true
	c.stt.hasTurn = false
	c.stt.mu.Unlock()
	event := stt.Disconnected{
		Provider: ProviderName,
		Model:    c.stt.options.Model,
		Clean:    clean,
		At:       time.Now(),
	}
	if clean {
		// client.Stop invokes this callback before Close reaches emitter.Close, so bound the
		// send to avoid deadlocking Close on a full Events buffer.
		_ = c.stt.emitter.SendWithin(event, closeSendWait)
		return nil
	}
	c.stt.emitter.Send(event)
	return nil
}

func (c *callbacks) Error(response *msginterfaces.ErrorResponse) error {
	// Stopping the client makes its read loop report the socket we just closed. We asked
	// for that, so it is not a failure to bill or to hold against the provider's health.
	if c.stt.isClosing() {
		c.stt.logger.Debug("error during teardown", "code", response.ErrCode, "message", response.ErrMsg)
		return nil
	}

	detail := response.ErrMsg
	if detail == "" {
		detail = response.Description
	}
	c.stt.emitter.Send(stt.Error{
		Provider: ProviderName,
		Model:    c.stt.options.Model,
		Err:      providerfailure.Wrap(fmt.Errorf("%s: %s", response.ErrCode, detail)),
		Context:  "transport",
	})
	return nil
}

func (c *callbacks) UnhandledEvent(data []byte) error {
	c.stt.logger.Debug("unhandled flux message", "payload", string(data))
	return nil
}
