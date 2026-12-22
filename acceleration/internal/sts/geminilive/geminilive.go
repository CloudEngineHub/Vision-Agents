// Package geminilive implements the sts.STS contract over Google's Live Interactions API
// WebSocket at wss://generativelanguage.googleapis.com/v1beta/interactions/live.
//
// The package shares no code with internal/sts/gemini because the Live Interactions API
// speaks a different wire protocol from BidiGenerateContent. A session opens with
// interaction.create, streams 16 kHz caller audio up in input.audio.append and video frames
// in input.video.append, and receives a continuous 24 kHz audio stream in output.audio.append
// alongside concurrent user and model transcripts in output.transcript.* events.
//
// The model listens and speaks at the same time and decides on its own when to speak. A
// reply opens with the first audible audio or model transcript after quiet and settles
// either when the server reports interaction.status_update with status idle or when neither
// audible audio nor model transcript has arrived for ReplyGap.
package geminilive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName is the stable provider name used in routing config and stats because these
// models share Google's vendor identity and GOOGLE_API_KEY with BidiGenerateContent models.
const ProviderName = "gemini"

// DefaultModel is the full-duplex Interactions Live model served by this package.
const DefaultModel = "gemini-live-duplex-1"

// DefaultVoice is Fola, Google's clear, friendly female preset voice for Gemini Live Duplex 1.
const DefaultVoice = "Fola"

// DefaultURL is the Gemini Live Interactions WebSocket endpoint.
const DefaultURL = "wss://generativelanguage.googleapis.com/v1beta/interactions/live"

// apiRevision pins the Live Interactions wire schema sent in the api-revision header.
const apiRevision = "2026-05-20"

// OutputSampleRate is the default output sample rate the model speaks at before
// output.audio.start confirms it.
const OutputSampleRate = 24_000

// DefaultReplyGap is how long the model must stay quiet before an open reply settles.
const DefaultReplyGap = 800 * time.Millisecond

// silenceFrame is the duration of each silence chunk sent while carrying the media clock
// after a tool answer so the model responds even when caller audio is paused.
const silenceFrame = 100 * time.Millisecond

// apiKeyEnvVar holds the Google API key when Options.APIKey is empty.
const apiKeyEnvVar = "GOOGLE_API_KEY"

// closeGrace bounds how long Close waits for interaction.completed after requesting
// completion before dropping the WebSocket.
const closeGrace = 2 * time.Second

// Client event types accepted by the Live Interactions WebSocket.
const (
	eventInteractionCreate   = "interaction.create"
	eventInteractionUpdate   = "interaction.update"
	eventInteractionComplete = "interaction.complete"
	eventInputAudioAppend    = "input.audio.append"
	eventInputAudioStop      = "input.audio.stop"
	eventInputVideoAppend    = "input.video.append"
	eventFunctionResult      = "function_result"
)

// Server event types emitted by the Live Interactions WebSocket.
const (
	eventInteractionCreated   = "interaction.created"
	eventInteractionCompleted = "interaction.completed"
	eventInteractionCancelled = "interaction.cancelled"
	eventInteractionCanceled  = "interaction.canceled"
	eventStatusUpdate         = "interaction.status_update"
	eventOutputAudioStart     = "output.audio.start"
	eventOutputAudioAppend    = "output.audio.append"
	eventOutputAudioStop      = "output.audio.stop"
	eventTranscriptStart      = "output.transcript.start"
	eventTranscriptDelta      = "output.transcript.delta"
	eventTranscriptStop       = "output.transcript.stop"
	eventFunctionCall         = "function_call"
	eventUsageUpdate          = "usage_update"
	eventError                = "error"
)

const (
	transcriptSourceUser  = "user"
	transcriptSourceModel = "model"
	statusIdle            = "idle"
)

// Options configures a Gemini Live Interactions session because callers supply credentials,
// voice, prompt, tools, and optional thinking level at startup.
type Options struct {
	APIKey string
	Model  string
	URL    string
	// Voice names a prebuilt Gemini voice such as Fola or Kore, defaulting to DefaultVoice when empty.
	Voice string
	// Language sets the BCP-47 speech language such as en-US, leaving the model to follow the caller when empty.
	Language string
	// Instructions supplies the system instruction fixed at session creation because the model rejects mid-session updates.
	Instructions string
	// Tools lists the functions the model may invoke, which SetTools can replace mid-session.
	Tools []llm.Tool
	// ThinkingLevel selects low, medium, or high thinking because minimal is rejected by this model.
	ThinkingLevel string
	// ReplyGap is how long the model's audio and transcript must stay quiet before an open reply settles.
	ReplyGap time.Duration
	// HandshakeTimeout bounds WebSocket dialing and the interaction.created exchange.
	HandshakeTimeout time.Duration
	Logger           *slog.Logger
}

type createEvent struct {
	EventType         string            `json:"event_type"`
	Model             string            `json:"model"`
	Store             bool              `json:"store"`
	SystemInstruction string            `json:"system_instruction,omitempty"`
	GenerationConfig  *generationConfig `json:"generation_config,omitempty"`
	Tools             []functionTool    `json:"tools,omitempty"`
}

type updateToolsEvent struct {
	EventType string         `json:"event_type"`
	Tools     []functionTool `json:"tools"`
}

type generationConfig struct {
	SpeechConfig  *speakerConfig `json:"speech_config,omitempty"`
	ThinkingLevel string         `json:"thinking_level,omitempty"`
}

type speakerConfig struct {
	Speakers []speechConfig `json:"speakers"`
}

type speechConfig struct {
	Voice    string `json:"voice,omitempty"`
	Language string `json:"language,omitempty"`
}

type functionTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type audioAppendEvent struct {
	EventType string `json:"event_type"`
	Data      string `json:"data"`
}

type videoAppendEvent struct {
	EventType string `json:"event_type"`
	Data      string `json:"data"`
	MimeType  string `json:"mime_type"`
}

type functionResultEvent struct {
	EventType string `json:"event_type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name,omitempty"`
	Result    string `json:"result"`
	IsError   bool   `json:"is_error,omitempty"`
}

type controlEvent struct {
	EventType string `json:"event_type"`
}

type serverEnvelope struct {
	Events []json.RawMessage `json:"events"`
}

type serverEvent struct {
	EventType         string          `json:"event_type"`
	InteractionID     string          `json:"interaction_id"`
	Status            string          `json:"status"`
	StreamID          string          `json:"stream_id"`
	MimeType          string          `json:"mime_type"`
	Data              string          `json:"data"`
	TranscriptID      string          `json:"transcript_id"`
	Source            string          `json:"source"`
	Text              string          `json:"text"`
	TranscriptionType string          `json:"transcription_type"`
	CallID            string          `json:"call_id"`
	Name              string          `json:"name"`
	Arguments         json.RawMessage `json:"arguments"`
	Error             *apiError       `json:"error"`
	Usage             *wireUsage      `json:"usage"`
	// Inline usage fields appear directly on usage_update events rather than nested under usage.
	TotalInputTokens       int64            `json:"total_input_tokens"`
	TotalCachedTokens      int64            `json:"total_cached_tokens"`
	TotalOutputTokens      int64            `json:"total_output_tokens"`
	TotalThoughtTokens     int64            `json:"total_thought_tokens"`
	InputTokensByModality  []modalityTokens `json:"input_tokens_by_modality"`
	OutputTokensByModality []modalityTokens `json:"output_tokens_by_modality"`
}

type wireUsage struct {
	TotalInputTokens       int64            `json:"total_input_tokens"`
	TotalCachedTokens      int64            `json:"total_cached_tokens"`
	TotalOutputTokens      int64            `json:"total_output_tokens"`
	TotalThoughtTokens     int64            `json:"total_thought_tokens"`
	InputTokensByModality  []modalityTokens `json:"input_tokens_by_modality"`
	OutputTokensByModality []modalityTokens `json:"output_tokens_by_modality"`
}

type modalityTokens struct {
	Modality string `json:"modality"`
	Tokens   int64  `json:"tokens"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

type sessionState uint8

const (
	sessionUnstarted sessionState = iota
	sessionDialing
	sessionRunning
	sessionClosingGrace
	sessionServerEnded
	sessionClosed
)

type replyState uint8

const (
	replyIdle replyState = iota
	replySpeaking
	replyMutedDraining
)

type userTurn struct {
	id          string
	participant sts.Participant
	text        strings.Builder
	lastAt      time.Time
	finality    sts.Finality
}

// STS represents a single live Gemini Interactions full-duplex conversation.
type STS struct {
	call    context.Context
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *sts.Emitter

	mu            sync.Mutex
	state         sessionState
	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	conn          *websocket.Conn
	writeMu       sync.Mutex
	interactionID string
	sampleRate    int

	participant sts.Participant
	lastHeardAt time.Time
	heardAt     time.Time

	transcriptSources map[string]string
	userTurns         map[string]*userTurn
	userTurnOrder     []string

	reply      replyState
	turn       *sts.Turn
	generation int
	quiet      *time.Timer
	quietGen   uint64

	calls        map[string]string
	lastUsage    sts.Usage
	pendingUsage sts.Usage
	tokenSeq     int64

	openedAt     time.Time
	sawVideo     bool
	finalSeconds bool

	carrying     bool
	finished     chan struct{}
	finishedOnce sync.Once
}

// New validates settings and returns an unstarted provider.
func New(settings Options) (*STS, error) {
	keys := keypool.FromEnv(settings.APIKey, apiKeyEnvVar).Pin()
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("geminilive: api key is required (set %s)", apiKeyEnvVar))
	}
	settings.APIKey = keys.Peek()
	if settings.Model == "" {
		settings.Model = DefaultModel
	}
	if !Serves(settings.Model) {
		return nil, stack.Wrap(fmt.Errorf("geminilive: %s is not a Gemini Live Interactions model", settings.Model))
	}
	if settings.Voice == "" {
		settings.Voice = DefaultVoice
	}
	if settings.URL == "" {
		settings.URL = DefaultURL
	}
	if !strings.HasPrefix(settings.URL, "ws://") && !strings.HasPrefix(settings.URL, "wss://") {
		return nil, stack.Wrap(fmt.Errorf("geminilive: url must be ws:// or wss://, got %s", settings.URL))
	}
	if settings.ReplyGap == 0 {
		settings.ReplyGap = DefaultReplyGap
	}
	if settings.HandshakeTimeout == 0 {
		settings.HandshakeTimeout = 30 * time.Second
	}
	logger := settings.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &STS{
		options:           settings,
		keys:              keys,
		logger:            logger.With("provider", ProviderName, "model", settings.Model),
		emitter:           sts.NewEmitter(sts.EmitterBuffer),
		sampleRate:        OutputSampleRate,
		transcriptSources: map[string]string{},
		userTurns:         map[string]*userTurn{},
		calls:             map[string]string{},
		finished:          make(chan struct{}),
	}, nil
}

// Serves reports whether a Gemini model ID uses the Live Interactions WebSocket instead of
// BidiGenerateContent, so the STS registry can route both behind the gemini provider name.
func Serves(model string) bool {
	return model == DefaultModel || strings.HasPrefix(model, DefaultModel+"-")
}

// CapabilitiesFor returns the verified static capabilities of a Live Interactions model.
//
// This model rejects text and discrete content inputs, rejects mid-session system
// instruction updates, bills by open session seconds (with thinking tokens settled separately
// via TokenUsage), and emits token usage only on orchestrated turns rather than every spoken
// reply, so Text, InstructionsMidSession, and Usage stay false.
func CapabilitiesFor(string) sts.Capabilities {
	return sts.Capabilities{
		InputModalities:  []string{options.ModalityImage},
		Tools:            true,
		InputTranscript:  true,
		OutputTranscript: true,
		FullDuplex:       true,
		ToolsMidSession:  true,
		SessionBilled:    true,
	}
}

// Start dials the Live Interactions WebSocket and creates the interaction before returning
// so ProcessAudio can stream immediately.
func (s *STS) Start(ctx context.Context) error {
	s.mu.Lock()
	switch s.state {
	case sessionUnstarted:
		sessionCtx, sessionCancel := context.WithCancel(context.WithoutCancel(ctx))
		s.state = sessionDialing
		s.call = ctx
		s.sessionCtx = sessionCtx
		s.sessionCancel = sessionCancel
	case sessionClosingGrace, sessionClosed:
		s.mu.Unlock()
		return stack.Wrap(errors.New("geminilive: session closed"))
	default:
		s.mu.Unlock()
		return stack.Wrap(errors.New("geminilive: already started"))
	}
	sessionCtx := s.sessionCtx
	sessionCancel := s.sessionCancel
	s.mu.Unlock()

	rollback := func() {
		sessionCancel()
		s.mu.Lock()
		if s.state == sessionDialing {
			s.state = sessionUnstarted
			s.call = nil
			s.sessionCtx = nil
			s.sessionCancel = nil
		}
		s.mu.Unlock()
	}

	dialCtx, cancelDial := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(sessionCtx, cancelDial)
	conn, interactionID, err := s.dialAndCreate(dialCtx)
	stopCancel()
	cancelDial()
	if err != nil {
		rollback()
		return err
	}

	s.mu.Lock()
	if s.state != sessionDialing {
		s.mu.Unlock()
		conn.Close()
		sessionCancel()
		return stack.Wrap(errors.New("geminilive: session closed"))
	}
	s.conn = conn
	s.interactionID = interactionID
	s.openedAt = time.Now()
	s.state = sessionRunning
	s.mu.Unlock()

	s.emitter.Send(sts.Connected{Provider: ProviderName, Model: s.options.Model, At: time.Now()})
	goroutine.Go(sessionCtx, func() { s.readLoop(conn) })
	return nil
}

func (s *STS) dialAndCreate(ctx context.Context) (*websocket.Conn, string, error) {
	// Closing the underlying net.Conn on ctx cancellation aborts an in-flight WebSocket
	// upgrade or handshake because gorilla/websocket does not cancel blocked reads on its own.
	var baseDialer net.Dialer
	var stopDial func() bool
	defer func() {
		if stopDial != nil {
			stopDial()
		}
	}()
	dialer := &websocket.Dialer{
		HandshakeTimeout: s.options.HandshakeTimeout,
		NetDialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			if stopDial != nil {
				stopDial()
				stopDial = nil
			}
			nc, err := baseDialer.DialContext(dialCtx, network, addr)
			if err != nil {
				return nil, err
			}
			stopDial = context.AfterFunc(ctx, func() { _ = nc.Close() })
			return nc, nil
		},
	}

	conn, response, _, err := s.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return s.options.URL, http.Header{
			"x-goog-api-key": []string{key},
			"api-revision":   []string{apiRevision},
		}
	})
	if err != nil {
		if response != nil {
			return nil, "", stack.Wrap(fmt.Errorf("geminilive: dial: %w (http %d)", err, response.StatusCode))
		}
		return nil, "", stack.Wrap(fmt.Errorf("geminilive: dial: %w", err))
	}

	interactionID, err := s.handshake(conn)
	if err != nil {
		conn.Close()
		return nil, "", err
	}
	return conn, interactionID, nil
}

func (s *STS) handshake(conn *websocket.Conn) (string, error) {
	payload, err := json.Marshal(s.buildCreate())
	if err != nil {
		return "", stack.Wrap(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return "", stack.Wrap(fmt.Errorf("geminilive: send interaction.create: %w", err))
	}

	if err := conn.SetReadDeadline(time.Now().Add(s.options.HandshakeTimeout)); err != nil {
		return "", stack.Wrap(fmt.Errorf("geminilive: set handshake deadline: %w", err))
	}
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return "", stack.Wrap(fmt.Errorf("geminilive: read interaction.created: %w", err))
		}
		events, err := decodeFrame(raw)
		if err != nil {
			return "", stack.Wrap(fmt.Errorf("geminilive: decode interaction.created: %w", err))
		}
		for _, event := range events {
			switch event.EventType {
			case eventInteractionCreated:
				return event.InteractionID, nil
			case eventError:
				if event.Error == nil {
					return "", stack.Wrap(fmt.Errorf("geminilive: session rejected: %s", strings.TrimSpace(string(raw))))
				}
				return "", stack.Wrap(fmt.Errorf("geminilive: session rejected: %w", event.Error))
			}
		}
	}
}

func (s *STS) buildCreate() createEvent {
	frame := createEvent{
		EventType:         eventInteractionCreate,
		Model:             s.options.Model,
		Store:             false,
		SystemInstruction: s.options.Instructions,
		Tools:             buildTools(s.options.Tools),
	}
	var gen generationConfig
	var hasGen bool
	if s.options.Voice != "" || s.options.Language != "" {
		gen.SpeechConfig = &speakerConfig{
			Speakers: []speechConfig{{Voice: s.options.Voice, Language: s.options.Language}},
		}
		hasGen = true
	}
	if s.options.ThinkingLevel != "" {
		gen.ThinkingLevel = strings.ToLower(s.options.ThinkingLevel)
		hasGen = true
	}
	if hasGen {
		frame.GenerationConfig = &gen
	}
	return frame
}

func buildTools(tools []llm.Tool) []functionTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]functionTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, functionTool{
			Type:        "function",
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Parameters,
		})
	}
	return out
}

// ProcessAudio streams one chunk of 16 kHz mono PCM16 caller speech to the model.
func (s *STS) ProcessAudio(pcm sts.PcmData, participant sts.Participant) error {
	if err := pcm.Validate(sts.InputSampleRate); err != nil {
		return fmt.Errorf("geminilive: %w", err)
	}
	s.dropTheClock()
	s.mu.Lock()
	s.participant = participant
	s.mu.Unlock()

	return s.send(audioAppendEvent{
		EventType: eventInputAudioAppend,
		Data:      base64.StdEncoding.EncodeToString(pcm.Bytes()),
	})
}

// SendText returns sts.ErrNoText because gemini-live-duplex-1 rejects text and discrete content inputs.
func (s *STS) SendText(string, sts.Participant) error { return stack.Wrap(sts.ErrNoText) }

// Prompt returns sts.ErrNoText because gemini-live-duplex-1 rejects text and discrete content inputs.
func (s *STS) Prompt(string) error { return stack.Wrap(sts.ErrNoText) }

// SendFrame forwards one still image frame via input.video.append.
func (s *STS) SendFrame(frame llm.ImagePart) error {
	if len(frame.Data) == 0 {
		return stack.Wrap(errors.New("geminilive: empty image frame"))
	}
	mimeType := frame.MIME
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	if err := s.send(videoAppendEvent{
		EventType: eventInputVideoAppend,
		Data:      base64.StdEncoding.EncodeToString(frame.Data),
		MimeType:  mimeType,
	}); err != nil {
		return err
	}
	// Settle any whole audio-only seconds before switching the session to the audio+video rate.
	s.mu.Lock()
	if !s.sawVideo {
		opened, reported := s.openedAt, s.finalSeconds
		s.mu.Unlock()
		if !opened.IsZero() && !reported {
			if secs := int64(time.Since(opened).Seconds()); secs > 0 {
				s.emitter.Send(sts.SessionUsage{Seconds: secs})
			}
		}
		s.mu.Lock()
		s.sawVideo = true
	}
	s.mu.Unlock()
	return nil
}

// SetInstructions returns sts.ErrInstructionsFixed because the API rejects mid-session
// system_instruction updates.
func (s *STS) SetInstructions(string) error { return stack.Wrap(sts.ErrInstructionsFixed) }

// SetTools replaces the functions the model may invoke for the remainder of the session.
func (s *STS) SetTools(tools []llm.Tool) error {
	wire := buildTools(tools)
	if wire == nil {
		wire = []functionTool{}
	}
	return s.send(updateToolsEvent{
		EventType: eventInteractionUpdate,
		Tools:     wire,
	})
}

// Answer returns a tool result to the model and keeps the media clock advancing with
// silence until caller audio or model speech arrives.
func (s *STS) Answer(callID string, output string, err error) error {
	isErr := err != nil
	if isErr {
		output = err.Error()
	}
	s.mu.Lock()
	name := s.calls[callID]
	delete(s.calls, callID)
	s.mu.Unlock()

	if sendErr := s.send(functionResultEvent{
		EventType: eventFunctionResult,
		CallID:    callID,
		Name:      name,
		Result:    output,
		IsError:   isErr,
	}); sendErr != nil {
		return sendErr
	}
	s.carryTheClock()
	return nil
}

// Interrupt stops forwarding the active reply and settles it as interrupted while draining
// any trailing in-flight audio until ReplyGap of quiet passes.
func (s *STS) Interrupt(int) error {
	s.mu.Lock()
	if s.reply != replySpeaking {
		s.mu.Unlock()
		return nil
	}
	turn, usage := s.claimTurnLocked()
	s.reply = replyMutedDraining
	s.armQuietLocked()
	s.mu.Unlock()

	s.finishTurn(turn, true, usage)
	return nil
}

// Events returns the channel carrying audio chunks, transcripts, tool calls, and lifecycle events.
func (s *STS) Events() <-chan sts.Event { return s.emitter.Events() }

// Close ends the interaction gracefully so the server stops inference before closing the
// socket, settling any active reply and flushing incomplete caller transcripts.
func (s *STS) Close() error {
	s.mu.Lock()
	switch s.state {
	case sessionClosingGrace, sessionClosed:
		s.mu.Unlock()
		return nil
	case sessionRunning:
		s.state = sessionClosingGrace
		s.carrying = false
		s.stopQuietLocked()
		conn := s.conn
		cancel := s.sessionCancel
		s.mu.Unlock()

		if conn != nil {
			if err := s.writeFrame(conn, controlEvent{EventType: eventInputAudioStop}); err != nil {
				s.logger.Debug("could not stop audio stream during close", "error", err)
			}
			if err := s.writeFrame(conn, controlEvent{EventType: eventInteractionComplete}); err != nil {
				s.logger.Debug("could not request interaction completion", "error", err)
			} else {
				s.awaitCompleted()
			}
		}

		s.mu.Lock()
		s.state = sessionClosed
		s.carrying = false
		s.stopQuietLocked()
		turn, usage := s.claimTurnLocked()
		if s.reply == replyMutedDraining {
			s.reply = replyIdle
		}
		s.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		sendClose := func(ev sts.Event) { _ = s.emitter.SendWithin(ev, closeGrace/4) }
		s.finishTurnWith(turn, true, usage, sendClose)
		s.flushIncompleteUserTurns(sendClose)
		s.billed(true, time.Now().Add(closeGrace/4))
		if conn != nil {
			conn.Close()
		}
		s.emitter.Close()
		return nil
	default:
		ended := s.state == sessionServerEnded
		s.state = sessionClosed
		s.carrying = false
		s.stopQuietLocked()
		conn := s.conn
		cancel := s.sessionCancel
		s.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if ended {
			// Wait for readLoop to settle the turn and emit Disconnected or Error before
			// claiming anything here, so ResponseComplete never trails Disconnected.
			s.awaitCompleted()
		}
		s.mu.Lock()
		turn, usage := s.claimTurnLocked()
		if s.reply == replyMutedDraining {
			s.reply = replyIdle
		}
		s.mu.Unlock()
		sendClose := func(ev sts.Event) { _ = s.emitter.SendWithin(ev, closeGrace/4) }
		s.finishTurnWith(turn, true, usage, sendClose)
		s.flushIncompleteUserTurns(sendClose)
		s.billed(true, time.Now().Add(closeGrace/4))
		if conn != nil {
			conn.Close()
		}
		s.emitter.Close()
		return nil
	}
}

func (s *STS) awaitCompleted() {
	timer := time.NewTimer(closeGrace)
	defer timer.Stop()
	select {
	case <-s.finished:
	case <-timer.C:
		s.logger.Debug("interaction did not report completion in time", "waited", closeGrace)
	}
}

func (s *STS) finish() {
	s.finishedOnce.Do(func() { close(s.finished) })
}

// Provider returns the stable routing provider name.
func (s *STS) Provider() string { return ProviderName }

// Model returns the configured Gemini Live Interactions model identifier.
func (s *STS) Model() string { return s.options.Model }

// Voice returns the configured prebuilt voice, defaulting to DefaultVoice when none was requested.
func (s *STS) Voice() string { return s.options.Voice }

// SampleRate returns the output PCM sample rate reported by the session.
func (s *STS) SampleRate() int {
	s.mu.Lock()
	rate := s.sampleRate
	s.mu.Unlock()
	return rate
}

// Capabilities returns the capabilities supported by the configured model.
func (s *STS) Capabilities() sts.Capabilities { return CapabilitiesFor(s.options.Model) }

func (s *STS) carryTheClock() {
	s.mu.Lock()
	if s.carrying || s.state != sessionRunning || s.sessionCtx == nil {
		s.mu.Unlock()
		return
	}
	s.carrying = true
	sessionCtx := s.sessionCtx
	s.mu.Unlock()

	goroutine.Go(sessionCtx, func() {
		quiet := make([]byte, sts.InputSampleRate/int(time.Second/silenceFrame)*2)
		payload := base64.StdEncoding.EncodeToString(quiet)
		ticker := time.NewTicker(silenceFrame)
		defer ticker.Stop()

		for {
			select {
			case <-sessionCtx.Done():
				s.dropTheClock()
				return
			case <-ticker.C:
				s.mu.Lock()
				active := s.carrying && s.state == sessionRunning
				if !active {
					s.carrying = false
				}
				s.mu.Unlock()
				if !active {
					return
				}
				if err := s.send(audioAppendEvent{EventType: eventInputAudioAppend, Data: payload}); err != nil {
					s.logger.Debug("could not keep session clock advancing", "error", err)
					s.dropTheClock()
					return
				}
			}
		}
	})
}

func (s *STS) dropTheClock() {
	s.mu.Lock()
	s.carrying = false
	s.mu.Unlock()
}

func (s *STS) send(frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return stack.Wrap(err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// Check state under writeMu so no client frame is written after Close sends interaction.complete.
	s.mu.Lock()
	state, conn := s.state, s.conn
	s.mu.Unlock()
	switch state {
	case sessionRunning:
		if conn == nil {
			return stack.Wrap(errors.New("geminilive: not started"))
		}
	case sessionUnstarted, sessionDialing:
		return stack.Wrap(errors.New("geminilive: not started"))
	default:
		return stack.Wrap(errors.New("geminilive: session closed"))
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return stack.Wrap(fmt.Errorf("geminilive: write: %w", err))
	}
	return nil
}

func (s *STS) writeFrame(conn *websocket.Conn, frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return stack.Wrap(err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return stack.Wrap(fmt.Errorf("geminilive: write: %w", err))
	}
	return nil
}

func (s *STS) readLoop(conn *websocket.Conn) {
	defer s.Close()
	defer s.finish()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.handleReadError(err)
			return
		}
		events, err := decodeFrame(raw)
		if err != nil {
			s.logger.Debug("undecodable frame", "error", err, "payload", string(raw))
			continue
		}
		for _, event := range events {
			if s.handleEvent(event) {
				return
			}
		}
	}
}

func decodeFrame(raw []byte) ([]serverEvent, error) {
	var batch serverEnvelope
	if err := json.Unmarshal(raw, &batch); err == nil && len(batch.Events) > 0 {
		events := make([]serverEvent, 0, len(batch.Events))
		for _, item := range batch.Events {
			var ev serverEvent
			if err := json.Unmarshal(item, &ev); err != nil {
				return nil, err
			}
			events = append(events, ev)
		}
		return events, nil
	}
	var single serverEvent
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, err
	}
	return []serverEvent{single}, nil
}

func (s *STS) handleReadError(err error) {
	s.mu.Lock()
	switch s.state {
	case sessionClosingGrace, sessionServerEnded, sessionClosed:
		s.mu.Unlock()
		return
	default:
		s.state = sessionServerEnded
		s.carrying = false
		s.stopQuietLocked()
	}
	s.mu.Unlock()

	s.settleTurn(true)
	s.flushIncompleteUserTurns(s.emitter.Send)
	s.billed(true, time.Now().Add(closeGrace/4))
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		s.emitter.Send(sts.Disconnected{Provider: ProviderName, Model: s.options.Model, Clean: true, At: time.Now()})
		return
	}
	s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: err, Context: "read", Fatal: true})
}

// handleEvent translates one decoded server event and returns true once the interaction
// reaches a terminal state.
func (s *STS) handleEvent(event serverEvent) bool {
	switch event.EventType {
	case eventOutputAudioStart:
		if rate := parseSampleRate(event.MimeType); rate > 0 {
			s.mu.Lock()
			s.sampleRate = rate
			s.mu.Unlock()
		}

	case eventOutputAudioAppend:
		raw, err := base64.StdEncoding.DecodeString(event.Data)
		if err != nil {
			s.logger.Debug("undecodable output audio", "error", err)
			return false
		}
		s.spoke(raw)

	case eventTranscriptStart:
		s.transcriptStarted(event)

	case eventTranscriptDelta:
		s.transcriptDelta(event)

	case eventTranscriptStop:
		s.transcriptStopped(event)

	case eventFunctionCall:
		s.toolCalled(event)

	case eventUsageUpdate:
		s.recordUsage(usageFromEvent(event), s.emitter.Send)

	case eventStatusUpdate:
		if event.Status == statusIdle {
			s.settleTurn(false)
		}

	case eventInteractionCompleted, eventInteractionCancelled, eventInteractionCanceled:
		sendEnd := func(ev sts.Event) { _ = s.emitter.SendWithin(ev, closeGrace/4) }
		if event.Usage != nil {
			s.recordUsage(usageFromWire(*event.Usage), sendEnd)
		}
		s.mu.Lock()
		if s.state == sessionServerEnded || s.state == sessionClosed {
			s.mu.Unlock()
			return true
		}
		if s.state != sessionClosingGrace {
			s.state = sessionServerEnded
		}
		s.carrying = false
		s.stopQuietLocked()
		turn, usage := s.claimTurnLocked()
		s.mu.Unlock()

		s.finishTurnWith(turn, event.EventType != eventInteractionCompleted, usage, sendEnd)
		s.flushIncompleteUserTurns(sendEnd)
		s.billed(true, time.Now().Add(closeGrace/4))
		sendEnd(sts.Disconnected{
			Provider: ProviderName,
			Model:    s.options.Model,
			Reason:   event.EventType,
			Clean:    event.EventType == eventInteractionCompleted,
			At:       time.Now(),
		})
		s.finish()
		_ = s.Close()
		return true

	case eventError:
		failure := errors.New("geminilive: unknown error")
		if event.Error != nil {
			failure = event.Error
		}
		s.emitter.Send(sts.Error{
			Provider: ProviderName,
			Model:    s.options.Model,
			Err:      failure,
			Context:  "session",
		})
	}
	return false
}

func (s *STS) transcriptStarted(event serverEvent) {
	if event.TranscriptID == "" {
		return
	}
	now := time.Now()
	s.mu.Lock()
	s.transcriptSources[event.TranscriptID] = event.Source
	if event.Source != transcriptSourceUser {
		s.mu.Unlock()
		return
	}
	participant := s.participant
	if _, exists := s.userTurns[event.TranscriptID]; !exists {
		s.userTurns[event.TranscriptID] = &userTurn{
			id:          event.TranscriptID,
			participant: participant,
			lastAt:      now,
			finality:    sts.FinalityUnspecified,
		}
		s.userTurnOrder = append(s.userTurnOrder, event.TranscriptID)
	}
	s.mu.Unlock()

	s.emitter.Send(sts.SpeechStarted{
		Participant: participant,
		ItemID:      event.TranscriptID,
		At:          now,
	})
}

func (s *STS) transcriptDelta(event serverEvent) {
	if event.Text == "" {
		return
	}
	finality := parseFinality(event.TranscriptionType)
	s.mu.Lock()
	source := s.transcriptSources[event.TranscriptID]
	s.mu.Unlock()

	switch source {
	case transcriptSourceUser:
		now := time.Now()
		s.mu.Lock()
		ut := s.userTurns[event.TranscriptID]
		if ut == nil {
			ut = &userTurn{
				id:          event.TranscriptID,
				participant: s.participant,
				finality:    finality,
			}
			s.userTurns[event.TranscriptID] = ut
			s.userTurnOrder = append(s.userTurnOrder, event.TranscriptID)
		}
		ut.text.WriteString(event.Text)
		ut.lastAt = now
		if finality != sts.FinalityUnspecified {
			ut.finality = finality
		}
		s.lastHeardAt = now
		participant := ut.participant
		s.mu.Unlock()

		s.emitter.Send(sts.InputTranscript{
			Participant:      participant,
			Mode:             stt.ModeDelta,
			Text:             event.Text,
			SegmentID:        event.TranscriptID,
			ProviderFinality: finality,
		})

	case transcriptSourceModel:
		turn := s.replying()
		if turn == nil {
			return
		}
		turn.Said(event.Text)
		s.emitter.Send(sts.OutputTranscript{
			ResponseID:       turn.ID,
			Generation:       turn.Generation,
			Mode:             stt.ModeDelta,
			Text:             event.Text,
			SegmentID:        turn.ID,
			ProviderFinality: finality,
		})
	}
}

func (s *STS) transcriptStopped(event serverEvent) {
	if event.TranscriptID == "" {
		return
	}
	s.mu.Lock()
	source := s.transcriptSources[event.TranscriptID]
	delete(s.transcriptSources, event.TranscriptID)
	if source != transcriptSourceUser {
		s.mu.Unlock()
		return
	}
	ut := s.userTurns[event.TranscriptID]
	delete(s.userTurns, event.TranscriptID)
	s.removeUserTurnOrderLocked(event.TranscriptID)
	if ut == nil {
		s.mu.Unlock()
		return
	}
	text := ut.text.String()
	stoppedAt := ut.lastAt
	participant := ut.participant
	finality := ut.finality
	s.heardAt = stoppedAt
	s.mu.Unlock()

	if text != "" {
		s.emitter.Send(sts.InputTranscript{
			Participant:      participant,
			Mode:             stt.ModeFinal,
			Text:             text,
			SegmentID:        ut.id,
			ProviderFinality: finality,
			GroupClosed:      true,
		})
	}
	s.emitter.Send(sts.SpeechStopped{
		Participant: participant,
		ItemID:      ut.id,
		At:          stoppedAt,
	})
}

func (s *STS) flushIncompleteUserTurns(send func(sts.Event)) {
	s.mu.Lock()
	if len(s.userTurnOrder) == 0 {
		s.mu.Unlock()
		return
	}
	pending := make([]*userTurn, 0, len(s.userTurnOrder))
	for _, id := range s.userTurnOrder {
		if ut := s.userTurns[id]; ut != nil {
			pending = append(pending, ut)
			delete(s.userTurns, id)
		}
		delete(s.transcriptSources, id)
	}
	s.userTurnOrder = nil
	s.mu.Unlock()

	for _, ut := range pending {
		if text := ut.text.String(); text != "" {
			send(sts.InputTranscript{
				Participant:      ut.participant,
				Mode:             stt.ModeFinal,
				Text:             text,
				SegmentID:        ut.id,
				ProviderFinality: ut.finality,
				GroupClosed:      true,
				CaptureStatus:    sts.CaptureIncomplete,
			})
		}
	}
}

func (s *STS) removeUserTurnOrderLocked(id string) {
	for i, existing := range s.userTurnOrder {
		if existing == id {
			s.userTurnOrder = append(s.userTurnOrder[:i], s.userTurnOrder[i+1:]...)
			return
		}
	}
}

func (s *STS) toolCalled(event serverEvent) {
	if event.CallID == "" || event.Name == "" {
		return
	}
	args := strings.TrimSpace(string(event.Arguments))
	if args == "" || args == "null" {
		args = "{}"
	}
	s.mu.Lock()
	s.calls[event.CallID] = event.Name
	s.mu.Unlock()

	var responseID string
	if turn := s.replying(); turn != nil {
		responseID = turn.ID
	}
	s.emitter.Send(sts.ToolCall{
		ResponseID: responseID,
		CallID:     event.CallID,
		Name:       event.Name,
		Arguments:  args,
	})
}

func (s *STS) spoke(raw []byte) {
	rate := s.SampleRate()
	pcm := audio.FromBytes(raw, rate, 1)
	if !audio.Audible(pcm.Samples) {
		s.mu.Lock()
		turn := s.turn
		s.mu.Unlock()
		if turn != nil && turn.SentMs() > 0 {
			s.emitter.Send(turn.Chunk(pcm))
		}
		return
	}

	s.dropTheClock()
	s.mu.Lock()
	if s.reply == replyMutedDraining {
		s.armQuietLocked()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	turn := s.replying()
	if turn == nil {
		return
	}
	s.emitter.Send(turn.Chunk(pcm))
}

func (s *STS) replying() *sts.Turn {
	s.mu.Lock()
	if s.reply == replyMutedDraining {
		s.mu.Unlock()
		return nil
	}
	if s.reply == replySpeaking && s.turn != nil {
		turn := s.turn
		s.armQuietLocked()
		s.mu.Unlock()
		return turn
	}
	s.generation++
	heardAt := s.heardAt
	if heardAt.IsZero() {
		heardAt = s.lastHeardAt
	}
	s.heardAt = time.Time{}
	turn := sts.NewTurn("", s.generation, heardAt)
	s.turn = turn
	s.reply = replySpeaking
	s.mu.Unlock()

	s.emitter.Send(sts.ResponseStarted{
		ResponseID: turn.ID,
		Generation: turn.Generation,
		At:         time.Now(),
	})

	s.mu.Lock()
	if s.reply == replySpeaking && s.turn == turn {
		s.armQuietLocked()
	}
	s.mu.Unlock()
	return turn
}

func (s *STS) armQuietLocked() {
	s.stopQuietLocked()
	if s.state == sessionClosingGrace || s.state == sessionServerEnded || s.state == sessionClosed {
		return
	}
	gen := s.quietGen
	s.quiet = time.AfterFunc(s.options.ReplyGap, func() { s.fellQuiet(gen) })
}

func (s *STS) stopQuietLocked() {
	s.quietGen++
	if s.quiet != nil {
		s.quiet.Stop()
		s.quiet = nil
	}
}

func (s *STS) fellQuiet(quietGen uint64) {
	s.mu.Lock()
	if quietGen != s.quietGen {
		s.mu.Unlock()
		return
	}
	s.quiet = nil
	switch s.reply {
	case replyMutedDraining:
		s.reply = replyIdle
		s.mu.Unlock()
		return
	case replySpeaking:
		turn, usage := s.claimTurnLocked()
		s.mu.Unlock()
		s.finishTurn(turn, false, usage)
		return
	default:
		s.mu.Unlock()
		return
	}
}

func (s *STS) settleTurn(interrupted bool) {
	s.mu.Lock()
	turn, usage := s.claimTurnLocked()
	s.mu.Unlock()
	s.finishTurn(turn, interrupted, usage)
}

func (s *STS) claimTurnLocked() (*sts.Turn, sts.Usage) {
	if s.reply != replySpeaking || s.turn == nil {
		return nil, sts.Usage{}
	}
	turn := s.turn
	usage := s.pendingUsage
	s.turn = nil
	s.pendingUsage = sts.Usage{}
	s.reply = replyIdle
	s.stopQuietLocked()
	return turn, usage
}

func (s *STS) finishTurn(turn *sts.Turn, interrupted bool, usage sts.Usage) {
	s.finishTurnWith(turn, interrupted, usage, s.emitter.Send)
	if turn != nil {
		s.billed(false, time.Time{})
	}
}

func (s *STS) finishTurnWith(turn *sts.Turn, interrupted bool, usage sts.Usage, send func(sts.Event)) {
	if turn == nil {
		return
	}
	send(turn.Complete(ProviderName, s.options.Model, interrupted, usage))
}

// billed reports the seconds the session has been open, because the Live Interactions API
// sends no session duration on the wire and bills per second from interaction.created until
// close (rounded up on final close). Nothing follows the final report.
func (s *STS) billed(final bool, deadline time.Time) {
	s.mu.Lock()
	opened, video, reported := s.openedAt, s.sawVideo, s.finalSeconds
	s.finalSeconds = reported || final
	s.mu.Unlock()
	if opened.IsZero() || reported {
		return
	}
	seconds := time.Since(opened).Seconds()
	if final {
		seconds = math.Ceil(seconds)
	}
	event := sts.SessionUsage{Seconds: int64(seconds), Video: video, Final: final}
	if !deadline.IsZero() {
		_ = s.emitter.SendWithin(event, time.Until(deadline))
		return
	}
	s.emitter.Send(event)
}

// recordUsage converts cumulative interaction totals from usage_update or
// interaction.completed into incremental deltas, emitting TokenUsage so thinking tokens are
// billed on top of session seconds even when no spoken reply is open.
func (s *STS) recordUsage(total sts.Usage, send func(sts.Event)) {
	s.mu.Lock()
	delta := usageDelta(total, s.lastUsage)
	s.lastUsage = total
	var seq int64
	if delta.Counted() {
		s.pendingUsage = addUsage(s.pendingUsage, delta)
		s.tokenSeq++
		seq = s.tokenSeq
	}
	s.mu.Unlock()
	if seq > 0 {
		send(sts.TokenUsage{Sequence: seq, Usage: delta})
	}
}

func usageFromEvent(event serverEvent) sts.Usage {
	return usageFromWire(wireUsage{
		TotalInputTokens:       event.TotalInputTokens,
		TotalCachedTokens:      event.TotalCachedTokens,
		TotalOutputTokens:      event.TotalOutputTokens,
		TotalThoughtTokens:     event.TotalThoughtTokens,
		InputTokensByModality:  event.InputTokensByModality,
		OutputTokensByModality: event.OutputTokensByModality,
	})
}

func usageFromWire(wire wireUsage) sts.Usage {
	usage := sts.Usage{
		InputTokens:       wire.TotalInputTokens,
		CachedInputTokens: wire.TotalCachedTokens,
		OutputTokens:      wire.TotalOutputTokens + wire.TotalThoughtTokens,
		ReasoningTokens:   wire.TotalThoughtTokens,
	}
	for _, m := range wire.InputTokensByModality {
		switch strings.ToLower(m.Modality) {
		case "text":
			usage.InputTextTokens += m.Tokens
		case "audio":
			usage.InputAudioTokens += m.Tokens
		case "image", "video":
			usage.InputImageTokens += m.Tokens
		}
	}
	for _, m := range wire.OutputTokensByModality {
		switch strings.ToLower(m.Modality) {
		case "text":
			usage.OutputTextTokens += m.Tokens
		case "audio":
			usage.OutputAudioTokens += m.Tokens
		}
	}
	usage.OutputTextTokens += wire.TotalThoughtTokens
	return usage
}

func usageDelta(current, previous sts.Usage) sts.Usage {
	sub := func(a, b int64) int64 {
		if a <= b {
			return 0
		}
		return a - b
	}
	return sts.Usage{
		InputTokens:       sub(current.InputTokens, previous.InputTokens),
		CachedInputTokens: sub(current.CachedInputTokens, previous.CachedInputTokens),
		OutputTokens:      sub(current.OutputTokens, previous.OutputTokens),
		ReasoningTokens:   sub(current.ReasoningTokens, previous.ReasoningTokens),
		InputTextTokens:   sub(current.InputTextTokens, previous.InputTextTokens),
		InputAudioTokens:  sub(current.InputAudioTokens, previous.InputAudioTokens),
		InputImageTokens:  sub(current.InputImageTokens, previous.InputImageTokens),
		OutputTextTokens:  sub(current.OutputTextTokens, previous.OutputTextTokens),
		OutputAudioTokens: sub(current.OutputAudioTokens, previous.OutputAudioTokens),
	}
}

func addUsage(a, b sts.Usage) sts.Usage {
	return sts.Usage{
		InputTokens:       a.InputTokens + b.InputTokens,
		CachedInputTokens: a.CachedInputTokens + b.CachedInputTokens,
		OutputTokens:      a.OutputTokens + b.OutputTokens,
		ReasoningTokens:   a.ReasoningTokens + b.ReasoningTokens,
		InputTextTokens:   a.InputTextTokens + b.InputTextTokens,
		InputAudioTokens:  a.InputAudioTokens + b.InputAudioTokens,
		InputImageTokens:  a.InputImageTokens + b.InputImageTokens,
		OutputTextTokens:  a.OutputTextTokens + b.OutputTextTokens,
		OutputAudioTokens: a.OutputAudioTokens + b.OutputAudioTokens,
	}
}

func parseSampleRate(mimeType string) int {
	for _, part := range strings.Split(mimeType, ";") {
		part = strings.TrimSpace(part)
		if len(part) > 5 && strings.EqualFold(part[:5], "rate=") {
			if rate, err := strconv.Atoi(strings.TrimSpace(part[5:])); err == nil && rate > 0 {
				return rate
			}
		}
	}
	return 0
}

func parseFinality(kind string) sts.Finality {
	switch strings.ToLower(kind) {
	case "final":
		return sts.FinalityFinal
	case "interim", "partial":
		return sts.FinalityProvisional
	default:
		return sts.FinalityUnspecified
	}
}
