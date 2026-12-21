// Package muse implements the sts.STS contract over Meta's Muse Realtime Voice, at
// wss://api.meta.ai/v1/voice/realtime.
//
// The events read like OpenAI's Realtime ones, but every one of them, both ways, is wrapped
// in an envelope that carries its fields in message, and the session is configured once, by
// the first frame, which also carries the API key. There is no session.update: instructions,
// voice and tools are fixed when the session opens.
//
// The voice model has no function tools of its own. It hands a request that needs one to a
// Muse text model on Meta's side (server-side delegation), which calls the functions: each
// call arrives as delegation.tool_call, its output goes back as delegation.item.create, and
// delegation.response.create lets the text model carry on once every call of its step has
// one. Meta bills that model's tokens apart from the session, at its own price, and reports
// them on each step's delegation.response.done.
//
// The session is billed by the second it is open, silence included, and the server drops a
// connection that sends nothing for about two minutes, so silence is filled in for the time
// the caller sends none.
package muse

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName is the stable name used in routing config and stats. It is the name Meta's
// transcriber is registered under, since both are Meta's voice API on the same key.
const ProviderName = "muse"

// DefaultModel is the only speech-to-speech model Meta serves.
const DefaultModel = "muse-realtime-voice-1.0"

// DefaultURL is the realtime voice socket.
const DefaultURL = "wss://api.meta.ai/v1/voice/realtime"

// DefaultBackend is the Muse text model the voice hands tool calls to when nobody named one.
// Meta's server-side delegation example names it, and leaving it unset lets Meta pick a
// default that can change, which a price could not follow.
const DefaultBackend = "muse-spark-1.3"

// BackendProvider is the provider the backend's work is priced under: Meta's text models are
// the meta provider's, whichever socket asked for them.
const BackendProvider = "meta"

// SampleRate is the rate of the audio both ways. The caller's audio is resampled up to it.
const SampleRate = 24_000

// MaxDuration is how long Meta lets one session run before closing it with 1008. There is no
// resume.
const MaxDuration = 60 * time.Minute

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "META_API_KEY"

// backendEffort is what the backend is asked to think at. Spark and Ember refuse none, as
// the meta LLM provider found, and low is what Meta's delegation example asks for.
const backendEffort = "low"

// Client event types.
const (
	eventAudioAppend             = "input_audio_buffer.append"
	eventItemCreate              = "conversation.item.create"
	eventResponseCreate          = "response.create"
	eventResponseCancel          = "response.cancel"
	eventDelegationItemCreate    = "delegation.item.create"
	eventDelegationResponseStart = "delegation.response.create"
)

// Server event types. Anything else is ignored, as Meta asks.
const (
	eventSessionCreated       = "session.created"
	eventError                = "error"
	eventSpeechStarted        = "input_audio_buffer.speech_started"
	eventSpeechStopped        = "input_audio_buffer.speech_stopped"
	eventInputDelta           = "conversation.item.input_audio_transcription.delta"
	eventInputCompleted       = "conversation.item.input_audio_transcription.completed"
	eventResponseCreated      = "response.created"
	eventAudioDelta           = "response.output_audio.delta"
	eventOutputDelta          = "response.output_audio_transcript.delta"
	eventOutputDone           = "response.output_audio_transcript.done"
	eventResponseDone         = "response.done"
	eventSafetyViolation      = "safety_violation"
	eventDelegationToolCall   = "delegation.tool_call"
	eventDelegationStepDone   = "delegation.response.done"
	responseStatusCancelled   = "cancelled"
	responseStatusFailed      = "failed"
	delegationStatusCompleted = "completed"
)

// The server drops a connection that sends nothing for about two minutes, without a close
// frame, and closes one whose audio runs faster than real time. A call carries audio only
// while someone speaks, so silence is filled in for the time nobody did, never ahead of the
// clock.
const (
	fillTick = 40 * time.Millisecond
	// fillAfter is how far the audio may fall behind the clock before silence makes up the
	// difference. It is twice the 100ms pieces a call is tested at, so audio late by one
	// piece is not padded out and then sent on top of the silence.
	fillAfter    = 200 * time.Millisecond
	samplePeriod = time.Second / SampleRate
)

// maxItemBytes bounds one developer instruction of a Prompt, cut marker included.
// Why: Meta refuses an instruction over 1,024 tokens with string_above_max_length and still
// runs the response.create after it, so the model speaks without the instruction. A token
// spans at least one byte, so 1,000 bytes stay under 1,024 tokens in any script with room
// for a prefix token: English measured about 4.4 bytes a token, and dense CJK with digits
// about 1.3 (probed 2026-12-21).
const maxItemBytes = 1000

// maxPromptItems bounds how many instructions one Prompt sends, so a runaway text does not
// fill the conversation. Eight is the most probed: Meta acted on a fact from the first of
// eight and one from the last (2026-12-21).
const maxPromptItems = 8

// cutMarker starts a prompt whose start was dropped to fit maxPromptItems, so the model can
// tell the text is not whole.
const cutMarker = "[cut] "

// secondsEvery is how often an open session reports its seconds so far, so a router that
// stops before the close has billed all but the last of them.
const secondsEvery = 30 * time.Second

// closeGrace bounds how long the final events of a closing session wait for a consumer.
const closeGrace = 2 * time.Second

// Options configures the provider. APIKey falls back to META_API_KEY.
type Options struct {
	APIKey string
	Model  string
	URL    string
	// Voice is the id of one of Meta's voices. Empty is Meta's default, jade.
	Voice        string
	Instructions string
	// Tools are handed to the backend model at the start of the session. None means no
	// delegation, and the model answers from what it knows.
	Tools []llm.Tool
	// Backend is the Muse text model the tools run on. Empty is DefaultBackend.
	Backend          string
	HandshakeTimeout time.Duration
	Logger           *slog.Logger
}

// envelope is every event, both ways: its fields are in message, whose own type repeats the
// event's. Error is an error sent outside the envelope, which is read rather than lost.
type envelope struct {
	EventID string          `json:"event_id,omitempty"`
	Type    string          `json:"type"`
	Message json.RawMessage `json:"message,omitempty"`
	Error   *apiError       `json:"error,omitempty"`
}

// decode reads a server frame: its type first, then the fields in its message. ok is false
// for a frame with no type, and for one whose message does not decode unless it is an
// error, which is still reported, with the error sent outside the message if there is one.
func decode(raw []byte) (event envelope, body message, ok bool) {
	if err := json.Unmarshal(raw, &event); err != nil || event.Type == "" {
		return event, body, false
	}
	decoded := len(event.Message) > 0 && json.Unmarshal(event.Message, &body) == nil
	if event.Type == eventError {
		if body.Error == nil {
			body.Error = event.Error
		}
		return event, body, true
	}
	return event, body, decoded
}

// handshake is the first frame, which authenticates and configures the session.
type handshake struct {
	Model         string        `json:"model"`
	Authorization authorization `json:"authorization"`
	Session       sessionConfig `json:"session"`
}

// authorization carries the key on its own, with no Bearer prefix.
type authorization struct {
	AccessToken string `json:"access_token"`
}

type sessionConfig struct {
	Instructions string       `json:"instructions,omitempty"`
	Audio        sessionAudio `json:"audio"`
	Delegation   *delegation  `json:"delegation,omitempty"`
}

type sessionAudio struct {
	Input  audioInput  `json:"input"`
	Output audioOutput `json:"output"`
}

type audioInput struct {
	Format        audioFormat    `json:"format"`
	TurnDetection *turnDetection `json:"turn_detection,omitempty"`
}

type audioOutput struct {
	Format audioFormat `json:"format"`
	Voice  string      `json:"voice,omitempty"`
}

type audioFormat struct {
	Type string `json:"type"`
	Rate int    `json:"rate"`
}

// turnDetection is Meta's own detector replying as soon as a turn ends. Its endpointing delay
// is left at Meta's default: 200 and 1000 ms ended the same clip within a few ms of each other
// (probed 2026-12-21), so it is not offered as a silence timer that can be set.
type turnDetection struct {
	CreateResponse bool        `json:"create_response"`
	VADSettings    vadSettings `json:"vad_settings"`
}

type vadSettings struct {
	Type string `json:"type"`
}

type delegation struct {
	Type      string             `json:"type"`
	Responses delegatedResponses `json:"responses"`
}

type delegatedResponses struct {
	Model     string           `json:"model"`
	Reasoning reasoning        `json:"reasoning"`
	Tools     []delegationTool `json:"tools"`
}

type reasoning struct {
	Effort string `json:"effort"`
}

type delegationTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// message is the fields of a server event this provider reads.
type message struct {
	Type         string    `json:"type"`
	ItemID       string    `json:"item_id"`
	ResponseID   string    `json:"response_id"`
	Delta        string    `json:"delta"`
	Transcript   string    `json:"transcript"`
	AudioStartMs *int64    `json:"audio_start_ms"`
	AudioEndMs   *int64    `json:"audio_end_ms"`
	Session      *session  `json:"session"`
	Response     *response `json:"response"`
	Error        *apiError `json:"error"`
	// ViolationType is PROMPT or RESPONSE on safety_violation.
	ViolationType string `json:"violation_type"`
	// The delegation fields.
	DelegationID string           `json:"delegation_id"`
	CallID       string           `json:"call_id"`
	Name         string           `json:"name"`
	Arguments    string           `json:"arguments"`
	Status       string           `json:"status"`
	Usage        *delegationUsage `json:"usage"`
}

type session struct {
	Audio struct {
		Output struct {
			Voice string `json:"voice"`
		} `json:"output"`
	} `json:"audio"`
}

type response struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	StatusDetails *struct {
		Reason string `json:"reason"`
	} `json:"status_details"`
}

// delegationUsage is the backend's tokens for one step, which Meta reports on
// delegation.response.done although its documentation does not list it (seen 2026-12-21).
type delegationUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens        int64 `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int64 `json:"total_tokens"`
}

type apiError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Param   string `json:"param"`
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// call is one function call of the backend's, and the output owed to it.
type call struct {
	id       string
	output   string
	answered bool
}

// step is one turn of the backend's: the calls it made before its delegation.response.done,
// which it carries on from only once every one has an output.
type step struct {
	round  string
	calls  []*call
	closed bool
}

// STS is one Muse Realtime Voice conversation.
type STS struct {
	options Options
	key     string
	logger  *slog.Logger
	emitter *sts.Emitter

	// writeMu serialises writes, since a websocket allows one writer, and guards the audio
	// clock, so silence is measured against the audio actually sent.
	writeMu    sync.Mutex
	clockStart time.Time
	audioSent  time.Duration

	mu   sync.Mutex
	conn *websocket.Conn
	call context.Context
	// cancelStart stops a Start still dialling or waiting for the handshake, for a Close
	// that comes first.
	cancelStart context.CancelFunc
	started     bool
	closed      bool
	openedAt    time.Time
	finalBilled bool
	// billMu orders the seconds reports, so none follows the final one or a larger count: the
	// router reads a count smaller than the last as a session started over and bills all of
	// it again.
	billMu       sync.Mutex
	secondsEvery time.Duration
	stopFill     chan struct{}
	participant  sts.Participant
	// heardAt is when the caller last stopped, for the reply that answers them.
	heardAt    time.Time
	turn       *sts.Turn
	generation int
	// steps are the backend's open steps by delegation, and stepCount how many steps each
	// delegation has had, which names each step's round and its billed row.
	steps     map[string]*step
	stepCount map[string]int
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*STS, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("muse: api key is required (set %s)", apiKeyEnvVar))
	}
	if options.URL == "" {
		options.URL = DefaultURL
	}
	if !strings.HasPrefix(options.URL, "ws://") && !strings.HasPrefix(options.URL, "wss://") {
		return nil, stack.Wrap(fmt.Errorf("muse: url must be ws:// or wss://, got %s", options.URL))
	}
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if len(options.Tools) > 0 && options.Backend == "" {
		options.Backend = DefaultBackend
	}
	if len(options.Tools) == 0 {
		options.Backend = ""
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 15 * time.Second
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &STS{
		options: options,
		// The key travels in the first frame rather than the handshake, so a refusal cannot
		// be told from one in a dial; sessions only take the keys in turn.
		key:          keys.Next(),
		logger:       logger.With("provider", ProviderName, "model", options.Model),
		emitter:      sts.NewEmitter(sts.EmitterBuffer),
		stopFill:     make(chan struct{}),
		secondsEvery: secondsEvery,
		steps:        map[string]*step{},
		stepCount:    map[string]int{},
	}, nil
}

// CapabilitiesFor is what a Muse Realtime Voice model can be asked for. It takes turns rather
// than listening while it speaks; it takes no typed caller turn, since Meta refuses a user
// message, and no image; its instructions and tools are fixed at the handshake; and Meta's
// own detector ends turns on a delay that did not move when it was set. The session is billed
// by the second.
func CapabilitiesFor(string) sts.Capabilities {
	return sts.Capabilities{
		Tools:            true,
		InputTranscript:  true,
		OutputTranscript: true,
		SessionBilled:    true,
		MaxDuration:      MaxDuration,
	}
}

// Start dials the socket, sends the handshake and returns once the server reports the session
// created, since audio sent before that is refused.
func (s *STS) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return stack.Wrap(errors.New("muse: session closed"))
	}
	if s.started {
		s.mu.Unlock()
		return stack.Wrap(errors.New("muse: already started"))
	}
	s.started = true
	s.call = ctx
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancelStart = cancel
	s.mu.Unlock()

	dialer := &websocket.Dialer{HandshakeTimeout: s.options.HandshakeTimeout}
	conn, dialed, err := dialer.DialContext(starting, s.endpoint(), nil)
	if err != nil {
		if s.isClosed() {
			return stack.Wrap(errors.New("muse: session closed"))
		}
		if dialed != nil {
			return stack.Wrap(fmt.Errorf("muse: dial: %w (http %d)", err, dialed.StatusCode))
		}
		return stack.Wrap(fmt.Errorf("muse: dial: %w", err))
	}
	stop := context.AfterFunc(starting, func() { _ = conn.Close() })
	defer stop()
	if err := s.handshake(conn); err != nil {
		_ = conn.Close()
		if s.isClosed() {
			return stack.Wrap(errors.New("muse: session closed"))
		}
		return err
	}
	if !stop() {
		// Start was canceled, by its caller or by Close, as the handshake finished, and the
		// AfterFunc closed the connection. starting is the context that ended, so its error is
		// never nil here, where the caller's is when Close did it.
		_ = conn.Close()
		if s.isClosed() {
			return stack.Wrap(errors.New("muse: session closed"))
		}
		return stack.Wrap(starting.Err())
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return stack.Wrap(errors.New("muse: session closed"))
	}
	s.conn = conn
	s.openedAt = time.Now()
	s.mu.Unlock()

	s.writeMu.Lock()
	s.clockStart = time.Now()
	s.writeMu.Unlock()

	s.emitter.Send(sts.Connected{Provider: ProviderName, Model: s.options.Model, At: time.Now()})
	goroutine.Go(ctx, func() { s.readLoop(conn) })
	goroutine.Go(ctx, func() { s.fillSilence(conn) })
	goroutine.Go(ctx, s.reportSeconds)
	return nil
}

// endpoint is the socket URL with a session id of this side's, which Meta logs with the
// session. It is random, so it says nothing about the caller.
func (s *STS) endpoint() string {
	separator := "?"
	if strings.Contains(s.options.URL, "?") {
		separator = "&"
	}
	return s.options.URL + separator + "session_id=" + url.QueryEscape(uuid.NewString())
}

// handshake sends the first frame and waits for session.created. A voice Meta does not have
// is not an error to Meta, which speaks in jade instead and says so in session.created, so
// the session is refused here rather than speaking in a voice nobody asked for.
func (s *STS) handshake(conn *websocket.Conn) error {
	frame := handshake{
		Model:         s.options.Model,
		Authorization: authorization{AccessToken: s.key},
		Session:       s.sessionConfig(),
	}
	if err := s.write(conn, frame); err != nil {
		return stack.Wrap(fmt.Errorf("muse: send handshake: %w", err))
	}

	_ = conn.SetReadDeadline(time.Now().Add(s.options.HandshakeTimeout))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return stack.Wrap(fmt.Errorf("muse: handshake: %w", err))
		}
		event, body, ok := decode(raw)
		if !ok {
			continue
		}
		switch event.Type {
		case eventError:
			if body.Error != nil {
				return stack.Wrap(fmt.Errorf("muse: handshake refused: %w", body.Error))
			}
			return stack.Wrap(errors.New("muse: handshake refused"))
		case eventSessionCreated:
			if s.options.Voice == "" {
				return nil
			}
			if body.Session == nil {
				// Meta names the voice it speaks in only here, so without it the voice asked for
				// cannot be told from the jade it falls back to.
				return stack.Wrap(fmt.Errorf("muse: session.created does not confirm the voice %q", quote.Value(s.options.Voice)))
			}
			if body.Session.Audio.Output.Voice != s.options.Voice {
				return stack.Wrap(fmt.Errorf("muse: Meta has no voice %q", quote.Value(s.options.Voice)))
			}
			return nil
		}
	}
}

func (s *STS) sessionConfig() sessionConfig {
	config := sessionConfig{
		Instructions: s.options.Instructions,
		Audio: sessionAudio{
			Input: audioInput{
				Format:        audioFormat{Type: "audio/pcm", Rate: SampleRate},
				TurnDetection: &turnDetection{CreateResponse: true, VADSettings: vadSettings{Type: "native_vad"}},
			},
			Output: audioOutput{Format: audioFormat{Type: "audio/pcm", Rate: SampleRate}, Voice: s.options.Voice},
		},
	}
	if len(s.options.Tools) > 0 {
		tools := make([]delegationTool, 0, len(s.options.Tools))
		for _, tool := range s.options.Tools {
			tools = append(tools, delegationTool{
				Type:        "function",
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.Parameters,
			})
		}
		config.Delegation = &delegation{Type: "RESPONSES", Responses: delegatedResponses{
			Model:     s.options.Backend,
			Reasoning: reasoning{Effort: backendEffort},
			Tools:     tools,
		}}
	}
	return config
}

// ProcessAudio streams one chunk of the caller's speech, resampled to the session's rate.
func (s *STS) ProcessAudio(pcm sts.PcmData, participant sts.Participant) error {
	if err := pcm.Validate(sts.InputSampleRate); err != nil {
		return stack.Wrap(fmt.Errorf("muse: %w", err))
	}
	conn, err := s.running()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.participant = participant
	s.mu.Unlock()

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.writeAudio(conn, audio.Resample(pcm, SampleRate, 1).Bytes())
}

// SendText refuses a typed turn: Meta's conversation.item.create takes no user message, only
// an instruction to the model, and passing the caller's words off as one would be a turn the
// caller never took.
func (s *STS) SendText(string, sts.Participant) error { return stack.Wrap(sts.ErrNoText) }

// SendFrame refuses images, which Meta's model does not take.
func (s *STS) SendFrame(llm.ImagePart) error { return stack.Wrap(sts.ErrNoImages) }

// SetInstructions refuses, since the instructions are fixed at the handshake.
func (s *STS) SetInstructions(string) error { return stack.Wrap(sts.ErrInstructionsFixed) }

// SetTools refuses, since the tools are fixed at the handshake.
func (s *STS) SetTools([]llm.Tool) error { return stack.Wrap(sts.ErrToolsFixed) }

// Prompt has the model speak now, guided by the text, which is what Meta's developer
// instructions followed by response.create are for. A text too long for one instruction goes
// up as several in a row, since Meta acts on every instruction before the response.create
// (probed 2026-12-21).
func (s *STS) Prompt(text string) error {
	if _, err := s.running(); err != nil {
		return err
	}
	items, shortened := split(text, maxItemBytes, maxPromptItems)
	if shortened {
		s.logger.Warn("a prompt was cut to the instructions Meta is sent for one reply", "bytes", len(text))
	}
	for _, item := range items {
		if err := s.send(eventItemCreate, map[string]any{"item": map[string]any{
			"type":    "instruction",
			"role":    "developer",
			"content": []map[string]string{{"type": "input_text", "text": item}},
		}}); err != nil {
			return err
		}
	}
	return s.send(eventResponseCreate, nil)
}

// Answer records a tool's output. The backend takes the outputs of one step in the order its
// calls came and carries on only once every call has one, so they go up together, followed by
// delegation.response.create, when the last of them is in and the step is over.
func (s *STS) Answer(callID string, output string, err error) error {
	if err != nil {
		output = "Error: " + err.Error()
	}
	s.mu.Lock()
	var owner *step
	var delegationID string
	for id, open := range s.steps {
		for _, c := range open.calls {
			if c.id == callID && !c.answered {
				c.output, c.answered = output, true
				owner, delegationID = open, id
			}
		}
	}
	s.mu.Unlock()
	if owner == nil {
		return stack.Wrap(fmt.Errorf("muse: no open tool call %q", quote.Value(callID)))
	}
	return s.carryOn(delegationID)
}

// carryOn sends a step's outputs and lets the backend continue, once the step is over and
// every call in it has an output. The outputs go up whole, since Meta's 1,024-token item limit
// does not hold for them: a 100 KB output went up in one item and the backend read it as about
// 24,000 input tokens (probed 2026-12-21).
func (s *STS) carryOn(delegationID string) error {
	s.mu.Lock()
	open := s.steps[delegationID]
	if open == nil || !open.closed {
		s.mu.Unlock()
		return nil
	}
	for _, c := range open.calls {
		if !c.answered {
			s.mu.Unlock()
			return nil
		}
	}
	delete(s.steps, delegationID)
	calls := open.calls
	s.mu.Unlock()

	for _, c := range calls {
		if err := s.send(eventDelegationItemCreate, map[string]any{"item": map[string]any{
			"type":    "function_call_output",
			"call_id": c.id,
			"output":  map[string]string{"type": "text", "value": c.output},
		}}); err != nil {
			return err
		}
	}
	return s.send(eventDelegationResponseStart, nil)
}

// split cuts text into at most count pieces of at most limit bytes each, which join back to
// the text. Pieces are taken from the end, each starting at the first whitespace that lets it
// fit while keeping it at least half full, or on a rune boundary where there is none. Text the first piece cannot hold is dropped
// from the start, behind the marker, and shortened says so.
// Why: callers append what is new to a prompt (agent.native sends its instructions, which the
// session already holds, then a background task's update; telephony and voicemail append a
// summary), so the end is what the reply must hear.
func split(text string, limit, count int) (pieces []string, shortened bool) {
	for len(text) > limit {
		if len(pieces) == count-1 {
			pieces, shortened = append(pieces, cutHead(text, limit)), true
			break
		}
		start := len(text) - limit
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		if start == len(text) {
			start = len(text) - limit // no rune starts here: the text is not UTF-8, cut by bytes
		}
		// A whitespace break may not leave the piece under half full: a text ending in a
		// newline would otherwise send it alone and spend an instruction on nothing.
		if space := strings.IndexFunc(text[start:], unicode.IsSpace); space > 0 && space <= limit/2 {
			start += space
		}
		pieces = append(pieces, text[start:])
		text = text[:start]
	}
	if !shortened {
		pieces = append(pieces, text)
	}
	slices.Reverse(pieces)
	return pieces, shortened
}

// cutHead shortens text to at most limit bytes, the marker included, by dropping its start on
// a rune boundary.
func cutHead(text string, limit int) string {
	start := len(text) - (limit - len(cutMarker))
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	if start == len(text) {
		start = len(text) - (limit - len(cutMarker)) // not UTF-8: cut by bytes
	}
	return cutMarker + text[start:]
}

// Interrupt cancels the reply in flight. Meta trims the reply in the conversation itself, so
// how much of it was heard is not needed.
func (s *STS) Interrupt(int) error {
	s.mu.Lock()
	open := s.turn != nil
	s.mu.Unlock()
	if !open {
		return nil
	}
	return s.send(eventResponseCancel, nil)
}

// Events carries what the session produces, until Close.
func (s *STS) Events() <-chan sts.Event { return s.emitter.Events() }

// Close ends the session. The reply still open is settled as cut off, and the seconds the
// session was open are reported last, rounded up, as Meta meters them per second.
func (s *STS) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conn := s.conn
	call := s.call
	cancelStart := s.cancelStart
	s.mu.Unlock()
	if cancelStart != nil {
		cancelStart()
	}
	if call == nil {
		// Close may run on a session that never started, so there is no call to start under.
		call = context.Background()
	}

	close(s.stopFill)
	if conn != nil {
		// The close frame goes through WriteControl, which may run beside another write, so a
		// write that the server stopped reading does not hold Close on writeMu: the frame gives
		// up at its deadline and closing the connection ends the stuck write. Both errors are
		// dropped, since the session is over whether the server hears of it or not.
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
			time.Now().Add(closeGrace))
		_ = conn.Close()
	}
	deadline := time.Now().Add(closeGrace)
	goroutine.Go(context.WithoutCancel(call), func() {
		defer s.emitter.Close()
		s.settle(true, deadline)
		s.billed(true, deadline)
	})
	return nil
}

// Provider implements sts.STS.
func (s *STS) Provider() string { return ProviderName }

// Model implements sts.STS.
func (s *STS) Model() string { return s.options.Model }

// Voice is the voice asked for, or empty for Meta's default.
func (s *STS) Voice() string { return s.options.Voice }

// SampleRate is the rate the model speaks at.
func (s *STS) SampleRate() int { return SampleRate }

// Capabilities implements sts.STS.
func (s *STS) Capabilities() sts.Capabilities { return CapabilitiesFor(s.options.Model) }

// BackendModel is the Muse text model tool calls are delegated to, and empty for a session
// with no tools, which delegates nothing.
func (s *STS) BackendModel() string { return s.options.Backend }

// BackendProvider is the provider that model is priced under.
func (s *STS) BackendProvider() string { return BackendProvider }

func (s *STS) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// running is the connection of a started session that is not closed.
func (s *STS) running() (*websocket.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, stack.Wrap(errors.New("muse: session closed"))
	}
	if s.conn == nil {
		return nil, stack.Wrap(errors.New("muse: not started"))
	}
	return s.conn, nil
}

// send writes one client event in Meta's envelope.
func (s *STS) send(eventType string, fields map[string]any) error {
	conn, err := s.running()
	if err != nil {
		return err
	}
	body := map[string]any{"type": eventType}
	for key, value := range fields {
		body[key] = value
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.write(conn, map[string]any{"event_id": "evt_" + uuid.NewString(), "type": eventType, "message": body})
}

// write encodes a frame. The caller holds writeMu once the session is running.
func (s *STS) write(conn *websocket.Conn, frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return stack.Wrap(err)
	}
	return stack.Wrap(conn.WriteMessage(websocket.TextMessage, payload))
}

// writeAudio sends PCM at the session's rate and moves the audio clock on by its length. The
// caller holds writeMu.
func (s *STS) writeAudio(conn *websocket.Conn, pcm []byte) error {
	body := map[string]any{"type": eventAudioAppend, "audio": base64.StdEncoding.EncodeToString(pcm)}
	if err := s.write(conn, map[string]any{"event_id": "evt_" + uuid.NewString(), "type": eventAudioAppend, "message": body}); err != nil {
		return err
	}
	s.audioSent += time.Duration(len(pcm)/2) * samplePeriod
	return nil
}

// fillSilence sends silence whenever the audio has fallen behind the clock by fillAfter, until
// Close stops it or the connection is gone.
func (s *STS) fillSilence(conn *websocket.Conn) {
	ticker := time.NewTicker(fillTick)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopFill:
			return
		case <-ticker.C:
			if err := s.fillGap(conn); err != nil {
				// The server hung up, which the read loop reports.
				return
			}
		}
	}
}

// fillGap writes the silence the audio is behind the clock by, if that is fillAfter or more.
func (s *STS) fillGap(conn *websocket.Conn) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	behind := time.Since(s.clockStart) - s.audioSent
	if behind < fillAfter {
		return nil
	}
	return s.writeAudio(conn, make([]byte, 2*int(behind/samplePeriod)))
}

// readLoop turns server frames into events until the connection ends.
func (s *STS) readLoop(conn *websocket.Conn) {
	// A connection the server ended ends the session, so Events closes and running refuses
	// what follows rather than writing to a dead connection.
	defer s.Close() //nolint:errcheck // Close reports no error
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.handleReadError(err)
			return
		}
		event, body, ok := decode(raw)
		if !ok {
			s.logger.Debug("undecodable frame", "type", event.Type)
			continue
		}
		s.handleMessage(event, body)
	}
}

// handleReadError reports the connection ending, unless this side closed it. A reply cut off
// by it is settled, because the rest of its audio is not coming.
func (s *STS) handleReadError(err error) {
	s.mu.Lock()
	closing := s.closed
	s.mu.Unlock()
	if closing {
		return
	}
	s.settle(true, time.Time{})
	s.billed(true, time.Time{})
	if websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		s.emitter.Send(sts.Disconnected{Provider: ProviderName, Model: s.options.Model, Clean: true, At: time.Now()})
		return
	}
	s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: err, Context: "read", Fatal: true})
}

func (s *STS) handleMessage(event envelope, body message) {
	switch event.Type {
	case eventSpeechStarted:
		s.mu.Lock()
		participant := s.participant
		s.mu.Unlock()
		s.emitter.Send(sts.SpeechStarted{Participant: participant, ItemID: body.ItemID, AudioStartMs: body.AudioStartMs, At: time.Now()})
	case eventSpeechStopped:
		s.mu.Lock()
		participant := s.participant
		s.heardAt = time.Now()
		s.mu.Unlock()
		s.emitter.Send(sts.SpeechStopped{Participant: participant, ItemID: body.ItemID, AudioEndMs: body.AudioEndMs, At: time.Now()})
	case eventInputDelta:
		if body.Delta != "" {
			s.heard(body, stt.ModeDelta, body.Delta, event.EventID)
		}
	case eventInputCompleted:
		s.heard(body, stt.ModeFinal, body.Transcript, event.EventID)
	case eventResponseCreated:
		if body.Response != nil {
			s.opened(body.Response.ID)
		}
	case eventAudioDelta:
		s.spoke(body)
	case eventOutputDelta:
		if body.Delta != "" {
			s.said(body, stt.ModeDelta, body.Delta, event.EventID)
		}
	case eventOutputDone:
		s.said(body, stt.ModeFinal, body.Transcript, event.EventID)
	case eventResponseDone:
		s.done(body.Response)
	case eventSafetyViolation:
		// A blocked turn gets no reply, so the next reply does not answer the stop it heard.
		s.mu.Lock()
		s.heardAt = time.Time{}
		s.mu.Unlock()
		s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, ResponseID: s.currentID(),
			Err: fmt.Errorf("muse: Meta's safety checks blocked the %s", strings.ToLower(body.ViolationType)), Context: "safety"})
	case eventDelegationToolCall:
		s.toolCall(body)
	case eventDelegationStepDone:
		s.stepDone(body)
	case eventError:
		failure := errors.New("muse: unknown error")
		if body.Error != nil {
			failure = body.Error
		}
		s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: failure, Context: "session"})
	}
}

// heard is what the caller said: pieces while they speak, then the whole turn.
func (s *STS) heard(body message, mode stt.Mode, text, eventID string) {
	s.mu.Lock()
	participant := s.participant
	s.mu.Unlock()
	finality := sts.FinalityUnspecified
	if mode == stt.ModeFinal {
		finality = sts.FinalityFinal
	}
	s.emitter.Send(sts.InputTranscript{
		Participant:      participant,
		Mode:             mode,
		Text:             text,
		SegmentID:        body.ItemID,
		EventID:          eventID,
		ProviderFinality: finality,
		GroupClosed:      mode == stt.ModeFinal,
		CaptureStatus:    sts.CaptureCompleteSoFar,
	})
}

// opened starts a reply. One still open is settled as cut off first, since Meta has moved on.
func (s *STS) opened(responseID string) {
	s.settle(true, time.Time{})
	s.mu.Lock()
	s.generation++
	turn := sts.NewTurn(responseID, s.generation, s.heardAt)
	s.heardAt = time.Time{}
	s.turn = turn
	s.mu.Unlock()
	s.emitter.Send(sts.ResponseStarted{ResponseID: turn.ID, Generation: turn.Generation, At: time.Now()})
}

// current is the reply open for this response id, or nil for a reply already settled, whose
// late audio and words are dropped.
func (s *STS) current(responseID string) *sts.Turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == nil || (responseID != "" && responseID != s.turn.ID) {
		return nil
	}
	return s.turn
}

func (s *STS) currentID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn == nil {
		return ""
	}
	return s.turn.ID
}

func (s *STS) spoke(body message) {
	turn := s.current(body.ResponseID)
	if turn == nil {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(body.Delta)
	if err != nil {
		s.logger.Debug("undecodable audio", "error", err)
		return
	}
	s.emitter.Send(turn.Chunk(audio.FromBytes(raw, SampleRate, 1)))
}

func (s *STS) said(body message, mode stt.Mode, text, eventID string) {
	turn := s.current(body.ResponseID)
	if turn == nil {
		return
	}
	finality := sts.FinalityUnspecified
	if mode == stt.ModeFinal {
		finality = sts.FinalityFinal
	} else {
		turn.Said(text)
	}
	s.emitter.Send(sts.OutputTranscript{
		ResponseID:       turn.ID,
		Generation:       turn.Generation,
		Mode:             mode,
		Text:             text,
		SegmentID:        turn.ID,
		EventID:          eventID,
		ProviderFinality: finality,
		GroupClosed:      mode == stt.ModeFinal,
		CaptureStatus:    sts.CaptureCompleteSoFar,
	})
}

// done settles a reply. Meta cancels a reply the caller talks over, with the reason
// turn_detected, before it says it heard them, so a cancelled reply is one cut off, whoever
// cut it. A failed one is reported as well.
func (s *STS) done(result *response) {
	if result == nil || s.current(result.ID) == nil {
		return
	}
	if result.Status == responseStatusFailed {
		s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, ResponseID: result.ID,
			Err: errors.New("muse: the reply failed"), Context: "response"})
	}
	s.settle(result.Status == responseStatusCancelled, time.Time{})
	s.billed(false, time.Time{})
}

// settle completes the open reply, if any. With a deadline, the event is given up on when
// nobody reads it by then, which is what a closing session can afford.
func (s *STS) settle(interrupted bool, deadline time.Time) {
	s.mu.Lock()
	turn := s.turn
	s.turn = nil
	s.mu.Unlock()
	if turn == nil {
		return
	}
	event := turn.Complete(ProviderName, s.options.Model, interrupted, sts.Usage{})
	if deadline.IsZero() {
		s.emitter.Send(event)
		return
	}
	if !s.emitter.SendWithin(event, time.Until(deadline)) {
		s.logger.Warn("a reply was not settled: the session's events were not read")
	}
}

// toolCall forwards one of the backend's function calls. The calls of one step share a round.
func (s *STS) toolCall(body message) {
	s.mu.Lock()
	open := s.steps[body.DelegationID]
	if open == nil {
		open = &step{round: fmt.Sprintf("%s/%d", body.DelegationID, s.stepCount[body.DelegationID])}
		s.steps[body.DelegationID] = open
	}
	open.calls = append(open.calls, &call{id: body.CallID})
	responseID := ""
	if s.turn != nil {
		responseID = s.turn.ID
	}
	s.mu.Unlock()
	s.emitter.Send(sts.ToolCall{
		ResponseID: responseID,
		Round:      open.round,
		CallID:     body.CallID,
		Name:       body.Name,
		Arguments:  body.Arguments,
	})
}

// stepDone ends a step of the backend's: its tokens are billed, the calls it made can now go
// up once answered, and a step that did not complete no longer wants its answers.
func (s *STS) stepDone(body message) {
	s.mu.Lock()
	index := s.stepCount[body.DelegationID]
	s.stepCount[body.DelegationID] = index + 1
	open := s.steps[body.DelegationID]
	var cancelled []string
	if open != nil {
		open.closed = true
		if body.Status != delegationStatusCompleted {
			delete(s.steps, body.DelegationID)
			for _, c := range open.calls {
				cancelled = append(cancelled, c.id)
			}
		}
	}
	s.mu.Unlock()

	stepID := fmt.Sprintf("%s/%d", body.DelegationID, index)
	if used := body.Usage; used == nil {
		// Meta's documentation does not list the usage, so a step without it is billed nothing
		// and only this line shows it.
		s.logger.Warn("a backend step reported no usage, so its tokens are not billed", "step", stepID, "status", body.Status)
	} else {
		s.emitter.Send(sts.BackendUsage{
			ResponseID: stepID,
			Provider:   BackendProvider,
			Model:      s.options.Backend,
			Usage: llm.Usage{
				InputTokens: used.InputTokens,
				InputTokensDetails: llm.InputTokensDetails{
					CachedTokens:     used.InputTokensDetails.CachedTokens,
					CacheWriteTokens: used.InputTokensDetails.CacheWriteTokens,
				},
				OutputTokens:        used.OutputTokens,
				OutputTokensDetails: llm.OutputTokensDetails{ReasoningTokens: used.OutputTokensDetails.ReasoningTokens},
				TotalTokens:         used.TotalTokens,
			},
		})
	}
	if len(cancelled) > 0 {
		s.emitter.Send(sts.ToolCancel{CallIDs: cancelled})
		return
	}
	if open != nil {
		if err := s.carryOn(body.DelegationID); err != nil {
			s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: err, Context: "delegation"})
		}
	}
}

// reportSeconds reports the seconds so far on a slow tick, for a session that may go a long
// time without a reply, until Close or the final report. On a server drop the final report
// comes before readLoop's Close, so the finalBilled check is what stops the ticker first.
func (s *STS) reportSeconds() {
	ticker := time.NewTicker(s.secondsEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopFill:
			return
		case <-ticker.C:
			s.mu.Lock()
			over := s.finalBilled
			s.mu.Unlock()
			if over {
				return
			}
			s.billed(false, time.Time{})
		}
	}
}

// billed reports the seconds the session has been open. Meta sends no count of its own: it
// bills the wall-clock time from the handshake until the socket closes, silence included,
// metered per second, so the count is that rule on this side's clock. A report before the
// end gives the whole seconds so far, and the final one, as the session ends, rounds the last
// second up; each is cumulative, so the router bills only what grew. Nothing follows the
// final report. A report before the end is given up on when nobody reads it within
// closeGrace, since the next one carries its seconds, and the final one with a deadline is
// given up on when nobody reads it by then.
func (s *STS) billed(final bool, deadline time.Time) {
	s.billMu.Lock()
	s.mu.Lock()
	opened, reported := s.openedAt, s.finalBilled
	s.finalBilled = reported || final
	s.mu.Unlock()
	if opened.IsZero() || reported {
		s.billMu.Unlock()
		return
	}
	seconds := time.Since(opened).Seconds()
	if !final {
		defer s.billMu.Unlock()
		if seconds < 1 {
			return
		}
		s.emitter.SendWithin(sts.SessionUsage{Seconds: int64(seconds)}, closeGrace)
		return
	}
	// The final report is sent with billMu released, since finalBilled already stops any
	// report after it, and a final one blocked on a consumer that stopped reading must not
	// keep Close from closing the emitter, which is what lets it go.
	s.billMu.Unlock()
	event := sts.SessionUsage{Seconds: int64(math.Ceil(seconds)), Final: true}
	if deadline.IsZero() {
		s.emitter.Send(event)
		return
	}
	if !s.emitter.SendWithin(event, time.Until(deadline)) {
		s.logger.Warn("the session's seconds were not reported: its events were not read")
	}
}
