// Package qwenlive implements the sts.STS contract over Alibaba's Qwen-Audio-Live API,
// the full-duplex model that follows the Qwen-Audio 3.1 realtime models, at
// wss://ap-southeast-1.maas.qwencloudapi.com/api-ws/v1/live?model=qwen-audio-4-live.
//
// It shares no code with openairealtime, which speaks Qwen's older Realtime dialect on
// dashscope and a different set of events. A Live session is configured with session.update
// as soon as the socket opens and confirmed with session.updated. From then on the model listens and speaks at the same time: the caller's
// audio goes up at 16 kHz in session.input_audio.append and the model's comes back at
// 24 kHz in session.output_audio.delta. There is no turn detector to tune and no
// response.create for a spoken reply; the model decides when to listen, answer and
// interrupt.
//
// Tools are frontend functions: the session runs with delegation type none and the
// functions in session.tools, the model calls one itself in a session.event, and the result
// goes back in session.item.create with no response.create after it.
//
// The bill is the session's own time, in seconds: session.usage.updated every few seconds
// and the final count on session.closed, with active seconds at the list rate and standby
// seconds at half of it.
//
// A reply is whatever the model says between two silences, assigned an ID here: one opens
// with the first words or audible audio after a quiet spell and settles once neither has
// come for ReplyGap. The caller is taken to have stopped at the last piece of transcript
// before the model began, since the API has no word for it. Only Interrupt settles a reply
// as cut off.
package qwenlive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName is the stable name used in routing config and stats. It is Alibaba's,
// shared with the Realtime models, because it is the same vendor on the same key.
const ProviderName = "qwen"

// DefaultModel is Alibaba's current Qwen-Audio-Live model.
const DefaultModel = "qwen-audio-4-live"

// DefaultURL is the Live socket in the Singapore region, without the model. The model takes
// the query's model parameter, and the key must be from the same region.
const DefaultURL = "wss://ap-southeast-1.maas.qwencloudapi.com/api-ws/v1/live"

// OutputSampleRate is the rate the model speaks at. The caller's audio goes up at
// sts.InputSampleRate, which is 16 kHz, the rate the model hears at too.
const OutputSampleRate = 24_000

// DefaultReplyGap is how long the model's audio has to fall silent before its reply is settled.
const DefaultReplyGap = 800 * time.Millisecond

// silenceFrame is how much silence goes up at a time while the caller is quiet, which is the
// frame a call carries anyway.
const silenceFrame = 20 * time.Millisecond

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "DASHSCOPE_API_KEY"

// baseURLEnvVar is the variable that moves the Qwen text models to another region's
// endpoint. Its host is where this socket is too, since QwenCloud keys belong to one region.
const baseURLEnvVar = "QWEN_BASE_URL"

// modelPrefix is what every Qwen-Audio-Live model is called, and what tells the qwen
// factory to build this package rather than openairealtime.
const modelPrefix = "qwen-audio-4-live"

// delegationNone runs the session with its own frontend tools and no backend reasoning
// model: the model calls a function itself in session.event and the answer goes back in
// session.item.create.
const delegationNone = "none"

// closeGrace is how long Close waits for session.closed, which carries the session's final
// billed seconds, before dropping the socket.
const closeGrace = 2 * time.Second

// closedByConnectionLoss is the one session.closed reason that is not somebody's decision.
const closedByConnectionLoss = "connection_lost"

// Client event types.
const (
	eventSessionUpdate     = "session.update"
	eventSessionClose      = "session.close"
	eventAudioAppend       = "session.input_audio.append"
	eventItemCreate        = "session.item.create"
	eventCommentaryAppend  = "session.commentary.append"
	eventInstructionAppend = "session.instruction.append"
	eventThinkingAppend    = "session.thinking.append"
)

// Server event types.
const (
	eventSessionCreated     = "session.created"
	eventSessionUpdated     = "session.updated"
	eventAudioDelta         = "session.output_audio.delta"
	eventInputTranscript    = "session.input_transcript.delta"
	eventOutputTranscript   = "session.output_transcript.delta"
	eventThinkingAppended   = "session.thinking.appended"
	eventCommentaryAppended = "session.commentary.appended"
	eventSessionEvent       = "session.event"
	eventUsageUpdated       = "session.usage.updated"
	eventSessionClosed      = "session.closed"
	eventError              = "error"
)

// nestedOutputItemDone is the one inner event of session.event this package reads: the
// model's finished function call.
const nestedOutputItemDone = "response.output_item.done"

// Options configures the provider. APIKey falls back to DASHSCOPE_API_KEY.
type Options struct {
	APIKey string
	Model  string
	// URL is the Live socket without the model, which is put on its query. Empty is
	// QWEN_BASE_URL's host when that is set, and DefaultURL otherwise.
	URL string
	// Voice is one of the Live voices, such as zhixia or yunshu. Empty leaves zhixia.
	Voice string
	// Instructions are the frontend model's prompt.
	Instructions string
	// Tools are the functions the model may call, declared as frontend functions.
	Tools []llm.Tool
	// ReplyGap is how long the model's audio has to fall silent before its reply is settled.
	ReplyGap time.Duration
	// HandshakeTimeout bounds the connect and the session.update exchange.
	HandshakeTimeout time.Duration
	Logger           *slog.Logger
}

// clientEvent is a frame sent to the Live API.
type clientEvent struct {
	Type    string         `json:"type"`
	EventID string         `json:"event_id,omitempty"`
	Session *sessionConfig `json:"session,omitempty"`
	Audio   string         `json:"audio,omitempty"`
	Item    *item          `json:"item,omitempty"`
	Content string         `json:"content,omitempty"`
}

// sessionConfig is the session.update configuration. A later session.update may carry only
// what changes: the fields left out keep their current setting.
type sessionConfig struct {
	Modalities   []string    `json:"modalities,omitempty"`
	Voice        string      `json:"voice,omitempty"`
	Instructions string      `json:"instructions,omitempty"`
	Tools        *[]tool     `json:"tools,omitempty"`
	Delegation   *delegation `json:"delegation,omitempty"`
}

// delegation says whose work the session hands off. qwen-audio-4-live requires it on the
// first session.update; this package always runs it with none, so tools are the model's own.
type delegation struct {
	Type string `json:"type"`
}

// tool is a function in the flat shape session.tools takes.
type tool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// item is what session.item.create or response.item.create carries: a function's result or
// a typed message.
type item struct {
	Type    string    `json:"type"`
	CallID  string    `json:"call_id,omitempty"`
	Output  string    `json:"output,omitempty"`
	Role    string    `json:"role,omitempty"`
	Content []content `json:"content,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// serverEvent is a frame sent by the Live API. Only the fields this package reads are here.
type serverEvent struct {
	Type         string          `json:"type"`
	EventID      string          `json:"event_id"`
	Delta        string          `json:"delta"`
	StartMs      *int64          `json:"start_ms"`
	EndMs        *int64          `json:"end_ms"`
	Reason       string          `json:"reason"`
	DelegationID string          `json:"delegation_id"`
	Event        json.RawMessage `json:"event"`
	Error        *apiError       `json:"error"`
	// Usage is the time the session has been open, on session.usage.updated and, finally,
	// session.closed. It is what the voice is billed by.
	Usage *sessionUsage `json:"usage"`
}

// sessionUsage is the session's time in seconds. active_seconds and paused_seconds are
// sent for qwen-audio-4-live; a frame that does not carry them falls back to seconds.
type sessionUsage struct {
	Seconds       float64 `json:"seconds"`
	ActiveSeconds float64 `json:"active_seconds"`
	PausedSeconds float64 `json:"paused_seconds"`
}

// nestedEvent is the event inside a session.event envelope: the frontend model's own
// function call.
type nestedEvent struct {
	Type string      `json:"type"`
	Item *outputItem `json:"item"`
}

type outputItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	ID        string `json:"id"`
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

// sessionState is the lifecycle of the session's WebSocket connection.
type sessionState uint8

const (
	sessionUnstarted sessionState = iota
	sessionDialing
	sessionRunning
	sessionClosingGrace
	sessionServerEnded
	sessionClosed
)

// replyState is the model's speaking and local-mute floor state.
type replyState uint8

const (
	replyIdle replyState = iota
	replySpeaking
	replyMutedDraining
)

// STS is a Qwen-Audio-Live conversation.
type STS struct {
	// call is the context of the call that Start got. The goroutines of the session start
	// under it.
	call    context.Context
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *sts.Emitter

	mu   sync.Mutex
	conn *websocket.Conn
	// writeMu serialises writes: a websocket connection allows only one writer.
	writeMu sync.Mutex
	// eventSeq numbers the client events that carry an event_id: session.update and
	// session.close, which the API requires one on. The other client events take one as
	// optional and go without.
	eventSeq int64

	// tools is what the session was last given, which a later session.update sends whole.
	tools []llm.Tool
	// called is every call_id already forwarded. The docs ask the client to deduplicate
	// function calls by call_id, and a call forwarded twice would run twice.
	called map[string]struct{}
	// participant is the speaker of the most recent audio.
	participant sts.Participant
	// hearing is what the model has written down of the caller since its last reply, and
	// lastHeardAt when the last piece arrived, which stands in for the moment the caller
	// stopped since this API never says.
	hearing     strings.Builder
	listening   bool
	lastHeardAt time.Time
	heardAt     time.Time
	// reply tracks whether the model is idle, speaking, or draining a cut-off reply;
	// turn is non-nil only in replySpeaking, generation counts replies, and quiet/quietGen
	// settle the reply or end the local mute once the model stops talking.
	reply      replyState
	turn       *sts.Turn
	generation int
	quiet      *time.Timer
	quietGen   uint64
	// carrying is whether silence is going up to move the session along while waiting for
	// something appended to be spoken, and clockGen numbers the clock that sends it: a clock
	// whose generation has moved on stops at its next tick rather than running beside the
	// new one.
	carrying bool
	clockGen uint64
	state    sessionState
	// finished is closed once session.closed has been read or the connection has ended,
	// which is what Close waits for.
	finished     chan struct{}
	finishedOnce sync.Once
}

// New validates the options and returns an unstarted provider.
func New(settings Options) (*STS, error) {
	keys := keypool.FromEnv(settings.APIKey, apiKeyEnvVar).Pin()
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("qwenlive: api key is required (set %s)", apiKeyEnvVar))
	}
	settings.APIKey = keys.Peek()
	if settings.Model == "" {
		settings.Model = DefaultModel
	}
	if !Serves(settings.Model) {
		return nil, stack.Wrap(fmt.Errorf("qwenlive: %s is not a Qwen-Audio-Live model", settings.Model))
	}
	if settings.URL == "" {
		settings.URL = liveURLFromEnv()
	}
	if !strings.HasPrefix(settings.URL, "ws://") && !strings.HasPrefix(settings.URL, "wss://") {
		return nil, stack.Wrap(fmt.Errorf("qwenlive: url must be ws:// or wss://, got %s", settings.URL))
	}
	if !strings.Contains(settings.URL, "model=") {
		separator := "?"
		if strings.Contains(settings.URL, "?") {
			separator = "&"
		}
		settings.URL += separator + "model=" + url.QueryEscape(settings.Model)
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
		options:  settings,
		keys:     keys,
		logger:   logger.With("provider", ProviderName, "model", settings.Model),
		emitter:  sts.NewEmitter(sts.EmitterBuffer),
		tools:    settings.Tools,
		finished: make(chan struct{}),
	}, nil
}

// liveURLFromEnv is the Live socket of the region QWEN_BASE_URL names, or the default one.
// The variable holds the text models' endpoint, such as
// https://cn-beijing.maas.qwencloudapi.com/compatible-mode/v1, and only its host is used.
func liveURLFromEnv() string {
	base := strings.TrimSpace(os.Getenv(baseURLEnvVar))
	if base == "" {
		return DefaultURL
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" {
		return DefaultURL
	}
	scheme := "wss"
	if parsed.Scheme == "http" || parsed.Scheme == "ws" {
		scheme = "ws"
	}
	return scheme + "://" + parsed.Host + "/api-ws/v1/live"
}

// Serves reports whether a model id is a Qwen-Audio-Live model, which is how the qwen
// provider decides between this package and the Realtime one.
func Serves(model string) bool { return strings.HasPrefix(model, modelPrefix) }

// CapabilitiesFor is what a Live model can be asked for.
//
// It hears no images and has no turn detector to tune: listening and speaking are the
// model's own business, so neither endpointing nor semantic_turns is anything this package
// could send. Its instructions are fixed at startup; its tools can be replaced. Usage is
// session seconds rather than tokens per reply, reported as SessionUsage. Alibaba publish
// no session length limit.
func CapabilitiesFor(string) sts.Capabilities {
	return sts.Capabilities{
		Text:             true,
		Tools:            true,
		FullDuplex:       true,
		InputTranscript:  true,
		OutputTranscript: true,
		ToolsMidSession:  true,
		SessionBilled:    true,
	}
}

// Start dials the Live API and sends session.update. It returns
// once the server confirms the configuration with session.updated, since audio sent before
// that is refused.
func (s *STS) Start(ctx context.Context) error {
	s.mu.Lock()
	switch s.state {
	case sessionUnstarted:
		s.state = sessionDialing
		s.call = ctx
	case sessionClosed:
		s.mu.Unlock()
		return stack.Wrap(errors.New("qwenlive: session closed"))
	default:
		s.mu.Unlock()
		return stack.Wrap(errors.New("qwenlive: already started"))
	}
	s.mu.Unlock()

	rollback := func() {
		s.mu.Lock()
		if s.state == sessionDialing {
			s.state = sessionUnstarted
			s.call = nil
		}
		s.mu.Unlock()
	}

	dialer := &websocket.Dialer{HandshakeTimeout: s.options.HandshakeTimeout}
	conn, response, _, err := s.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return s.options.URL, http.Header{"Authorization": []string{"Bearer " + key}}
	})
	if err != nil {
		rollback()
		if response != nil {
			return stack.Wrap(fmt.Errorf("qwenlive: dial: %w (http %d)", err, response.StatusCode))
		}
		return stack.Wrap(fmt.Errorf("qwenlive: dial: %w", err))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := s.handshake(conn); err != nil {
		conn.Close()
		rollback()
		return err
	}

	s.mu.Lock()
	if s.state != sessionDialing {
		s.mu.Unlock()
		conn.Close()
		return stack.Wrap(errors.New("qwenlive: session closed"))
	}
	s.conn = conn
	s.state = sessionRunning
	s.mu.Unlock()

	s.emitter.Send(sts.Connected{Provider: ProviderName, Model: s.options.Model, At: time.Now()})
	goroutine.Go(ctx, func() { s.readLoop(conn) })
	return nil
}

// carryTheClock sends silence until the model starts speaking or the caller does.
//
// A session is driven by the audio it is fed: nothing appended as text is reached or spoken
// while the input is silent, so the paths that append something and then wait to hear it
// send the silence a quiet call would send anyway.
func (s *STS) carryTheClock() {
	s.mu.Lock()
	if s.carrying || s.state != sessionRunning {
		s.mu.Unlock()
		return
	}
	s.carrying = true
	s.clockGen++
	gen := s.clockGen
	call := s.call
	s.mu.Unlock()

	goroutine.Go(call, func() {
		quiet := make([]byte, sts.InputSampleRate/int(time.Second/silenceFrame)*2)
		payload := base64.StdEncoding.EncodeToString(quiet)
		ticker := time.NewTicker(silenceFrame)
		defer ticker.Stop()

		for range ticker.C {
			s.mu.Lock()
			// A clock that was dropped and started again under a new generation stops
			// here rather than sending beside its replacement.
			if !s.carrying || s.clockGen != gen || s.state != sessionRunning {
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
			if err := s.send(clientEvent{Type: eventAudioAppend, Audio: payload}); err != nil {
				s.logger.Debug("could not keep the session moving", "error", err)
				s.dropTheClock()
				return
			}
		}
	})
}

// dropTheClock stops the silence, which the caller's own audio and the model's reply both
// do: filling in behind either would splice silence into the middle of speech.
func (s *STS) dropTheClock() {
	s.mu.Lock()
	s.stopTheClockLocked()
	s.mu.Unlock()
}

// stopTheClockLocked stops the silence and moves the generation on, so a tick already
// firing under the old generation exits at its check. Caller must hold s.mu.
func (s *STS) stopTheClockLocked() {
	s.carrying = false
	s.clockGen++
}

// ProcessAudio streams one chunk of the caller's speech.
func (s *STS) ProcessAudio(pcm sts.PcmData, participant sts.Participant) error {
	if err := pcm.Validate(sts.InputSampleRate); err != nil {
		return fmt.Errorf("qwenlive: %w", err)
	}

	s.dropTheClock()
	s.mu.Lock()
	s.participant = participant
	s.mu.Unlock()

	pcm = audio.Resample(pcm, sts.InputSampleRate, 1)
	return s.send(clientEvent{Type: eventAudioAppend, Audio: base64.StdEncoding.EncodeToString(pcm.Bytes())})
}

// SendText submits a typed turn as user text, which the model answers aloud.
func (s *STS) SendText(text string, participant sts.Participant) error {
	s.mu.Lock()
	s.participant = participant
	s.mu.Unlock()

	if err := s.send(clientEvent{Type: eventCommentaryAppend, Content: text}); err != nil {
		return err
	}
	s.carryTheClock()
	return nil
}

// SendFrame is refused: the live model hears and speaks only.
func (s *STS) SendFrame(llm.ImagePart) error { return sts.ErrNoImages }

// SetInstructions is refused. The frontend prompt is set when the session opens; the API's
// appends are for delegated work's follow-up questions, not a replacement of the prompt.
func (s *STS) SetInstructions(string) error { return stack.Wrap(sts.ErrInstructionsFixed) }

// SetTools replaces the tools the model may call, and an empty list withdraws them all: the
// update carries an explicit empty array, since a tools field left out would keep the old
// ones. The update leaves out the instructions, which the docs say an omitted field keeps,
// and resends the voice, since they promise nothing about an omitted one.
func (s *STS) SetTools(tools []llm.Tool) error {
	s.mu.Lock()
	s.tools = tools
	s.mu.Unlock()
	return s.send(clientEvent{
		Type:    eventSessionUpdate,
		EventID: s.newEventID(),
		// The voice goes again: the docs promise an omitted instructions keeps its setting,
		// but say nothing of voice, and the default they fall back to is zhixia.
		Session: &sessionConfig{Voice: s.options.Voice, Delegation: &delegation{Type: delegationNone}, Tools: toolsOf(tools)},
	})
}

// Answer returns a tool's result. The model carries on by itself after a function result,
// with no response.create to ask it to.
func (s *STS) Answer(callID string, output string, err error) error {
	if err != nil {
		output = "Error: " + err.Error()
	}
	if sendErr := s.send(clientEvent{
		Type: eventItemCreate,
		Item: &item{Type: "function_call_output", CallID: callID, Output: output},
	}); sendErr != nil {
		return sendErr
	}
	s.mu.Lock()
	speaking := s.reply == replySpeaking
	s.mu.Unlock()
	if !speaking {
		s.carryTheClock()
	}
	return nil
}

// Prompt asks the model to speak now, guided by the text. User text on the commentary
// channel is what starts the model talking when nobody has spoken, so the prompt is said to
// it as the caller's words with an instruction not to wait.
func (s *STS) Prompt(text string) error {
	if err := s.send(clientEvent{
		Type:    eventCommentaryAppend,
		Content: text + " Do this now, without waiting for the caller, then listen.",
	}); err != nil {
		return err
	}
	s.carryTheClock()
	return nil
}

// Interrupt stops forwarding the reply in flight and settles it as cut off. The API has no
// client-side interrupt, so the model is not told: it stops of its own accord when it hears
// the caller, which is what a barge-in sounds like to it anyway.
func (s *STS) Interrupt(int) error {
	s.mu.Lock()
	if s.reply != replySpeaking {
		s.mu.Unlock()
		return nil
	}
	turn, _ := s.claimTurnLocked(true)
	s.reply = replyMutedDraining
	s.armQuietLocked()
	s.mu.Unlock()
	s.finishTurn(turn, true)
	return nil
}

// Events returns what the model heard, said and asked for.
func (s *STS) Events() <-chan sts.Event { return s.emitter.Events() }

// Close ends the session, asking the server to finish it first so the seconds it bills
// stop there, and waiting up to closeGrace for session.closed so they are read. A reply
// still in flight is settled as interrupted, so it is billed once like every other.
func (s *STS) Close() error {
	s.mu.Lock()
	switch s.state {
	case sessionClosingGrace, sessionClosed:
		s.mu.Unlock()
		return nil
	case sessionRunning:
		s.state = sessionClosingGrace
		s.stopTheClockLocked()
		s.stopQuietLocked()
		conn := s.conn
		s.mu.Unlock()

		if conn != nil {
			if err := s.writeFrame(conn, clientEvent{Type: eventSessionClose, EventID: s.newEventID()}); err != nil {
				s.logger.Debug("could not close the session gracefully", "error", err)
			} else {
				s.awaitSessionClosed()
			}
		}

		s.mu.Lock()
		s.state = sessionClosed
		s.stopTheClockLocked()
		s.stopQuietLocked()
		turn, _ := s.claimTurnLocked(true)
		if s.reply == replyMutedDraining {
			s.reply = replyIdle
		}
		s.mu.Unlock()

		s.finishTurn(turn, true)
		s.flushIncompleteHearing(func(ev sts.Event) { _ = s.emitter.SendWithin(ev, closeGrace) })
		if conn != nil {
			conn.Close()
		}
		s.emitter.Close()
		return nil
	default:
		ended := s.state == sessionServerEnded
		s.state = sessionClosed
		s.stopTheClockLocked()
		s.stopQuietLocked()
		turn, _ := s.claimTurnLocked(true)
		if s.reply == replyMutedDraining {
			s.reply = replyIdle
		}
		conn := s.conn
		s.mu.Unlock()

		if ended {
			// The server ended the session: let its session.closed finish reporting first.
			s.awaitSessionClosed()
		}
		s.finishTurn(turn, true)
		s.flushIncompleteHearing(func(ev sts.Event) { _ = s.emitter.SendWithin(ev, closeGrace) })
		if conn != nil {
			conn.Close()
		}
		s.emitter.Close()
		return nil
	}
}

// awaitSessionClosed waits for the server to report the session closed, or the connection
// to end, for at most closeGrace.
func (s *STS) awaitSessionClosed() {
	timer := time.NewTimer(closeGrace)
	defer timer.Stop()
	select {
	case <-s.finished:
	case <-timer.C:
		s.logger.Debug("the session did not report closing in time", "waited", closeGrace)
	}
}

// finish releases Close from waiting for session.closed.
func (s *STS) finish() {
	s.finishedOnce.Do(func() { close(s.finished) })
}

// Provider implements sts.STS.
func (s *STS) Provider() string { return ProviderName }

// Model implements sts.STS.
func (s *STS) Model() string { return s.options.Model }

// Voice is the voice asked for, or empty when the vendor picks it.
func (s *STS) Voice() string { return s.options.Voice }

// SampleRate is the rate the model speaks at.
func (s *STS) SampleRate() int { return OutputSampleRate }

// Capabilities implements sts.STS.
func (s *STS) Capabilities() sts.Capabilities { return CapabilitiesFor(s.options.Model) }

// newEventID names a client event that carries an event_id (session.update and session.close):
// a non-empty id of at most 128 characters, as the API requires.
func (s *STS) newEventID() string {
	s.mu.Lock()
	s.eventSeq++
	seq := s.eventSeq
	s.mu.Unlock()
	return fmt.Sprintf("evt_%d", seq)
}

// handshake sends session.update as soon as the socket is open and waits for
// session.updated. The documented flow is open, session.update, session.updated; a server
// that greets with session.created first is read past, in either order. Anything the server
// rejects arrives as an error frame instead.
func (s *STS) handshake(conn *websocket.Conn) error {
	if err := conn.SetReadDeadline(time.Now().Add(s.options.HandshakeTimeout)); err != nil {
		return stack.Wrap(fmt.Errorf("qwenlive: set handshake deadline: %w", err))
	}
	defer conn.SetReadDeadline(time.Time{})

	update, err := json.Marshal(clientEvent{Type: eventSessionUpdate, EventID: s.newEventID(), Session: s.session()})
	if err != nil {
		return stack.Wrap(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, update); err != nil {
		return stack.Wrap(fmt.Errorf("qwenlive: send session.update: %w", err))
	}

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return stack.Wrap(fmt.Errorf("qwenlive: read session.updated: %w", err))
		}
		var event serverEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return stack.Wrap(fmt.Errorf("qwenlive: decode session.updated: %w", err))
		}
		switch event.Type {
		case eventSessionUpdated:
			return nil
		case eventError:
			return rejected(event, raw)
		}
	}
}

// rejected turns an error frame of the handshake into the error Start returns.
func rejected(event serverEvent, raw []byte) error {
	if event.Error == nil {
		return stack.Wrap(fmt.Errorf("qwenlive: session rejected: %s", strings.TrimSpace(string(raw))))
	}
	return stack.Wrap(fmt.Errorf("qwenlive: session rejected: %w", event.Error))
}

// session is the session.update configuration: text and audio out, the voice, the
// instructions, the tools as frontend functions, and delegation off so the model calls them
// itself. It names no audio format: the documented defaults are the raw PCM this package
// speaks, 16 kHz in and 24 kHz out.
func (s *STS) session() *sessionConfig {
	return &sessionConfig{
		Modalities:   []string{"text", "audio"},
		Voice:        s.options.Voice,
		Instructions: s.options.Instructions,
		Tools:        toolsOf(s.options.Tools),
		Delegation:   &delegation{Type: delegationNone},
	}
}

// toolsOf spells the tools the way session.tools takes them. An empty list is sent as an
// empty array, never left out: a field left out of a later session.update keeps its
// previous setting, so an omitted tools would leave the model calling the ones the agent
// has just withdrawn.
func toolsOf(offered []llm.Tool) *[]tool {
	tools := make([]tool, 0, len(offered))
	for _, one := range offered {
		tools = append(tools, tool{
			Type:        "function",
			Name:        one.Name,
			Description: one.Description,
			Parameters:  one.Parameters,
		})
	}
	return &tools
}

func (s *STS) send(frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return stack.Wrap(err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// Check state under writeMu so no client frame can be written after Close sends session.close.
	s.mu.Lock()
	state, conn := s.state, s.conn
	s.mu.Unlock()
	switch state {
	case sessionRunning:
		if conn == nil {
			return stack.Wrap(errors.New("qwenlive: not started"))
		}
	case sessionUnstarted, sessionDialing:
		return stack.Wrap(errors.New("qwenlive: not started"))
	default:
		return stack.Wrap(errors.New("qwenlive: session closed"))
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return stack.Wrap(fmt.Errorf("qwenlive: write: %w", err))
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
		return stack.Wrap(fmt.Errorf("qwenlive: write: %w", err))
	}
	return nil
}

// readLoop translates server frames into events until the connection ends.
func (s *STS) readLoop(conn *websocket.Conn) {
	defer s.Close()
	defer s.finish()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.handleReadError(err)
			return
		}

		var event serverEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			s.logger.Debug("undecodable frame", "error", err, "payload", string(raw))
			continue
		}
		s.handleMessage(event)
	}
}

// handleReadError reports the connection ending, unless this side or a session.closed
// already accounted for it. A reply cut off by it is settled, because the rest of its audio
// is not coming.
func (s *STS) handleReadError(err error) {
	s.mu.Lock()
	switch s.state {
	case sessionClosingGrace, sessionServerEnded, sessionClosed:
		s.mu.Unlock()
		return
	default:
		s.state = sessionServerEnded
		s.stopTheClockLocked()
		s.stopQuietLocked()
	}
	s.mu.Unlock()

	s.settleTurn(true)
	s.flushIncompleteHearing(s.emitter.Send)
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		s.emitter.Send(sts.Disconnected{Provider: ProviderName, Model: s.options.Model, Clean: true, At: time.Now()})
		return
	}
	s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: err, Context: "read", Fatal: true})
}

func (s *STS) handleMessage(event serverEvent) {
	switch event.Type {
	case eventAudioDelta:
		raw, err := base64.StdEncoding.DecodeString(event.Delta)
		if err != nil {
			s.logger.Debug("undecodable audio", "error", err)
			return
		}
		s.spoke(raw)
	case eventInputTranscript:
		if event.Delta != "" {
			s.heard(event)
		}
	case eventOutputTranscript:
		// The rest of a reply the caller cut off is dropped, as in spoke, before it can
		// end the caller's turn or open a reply.
		if event.Delta != "" {
			if turn := s.replying(); turn != nil {
				turn.Said(event.Delta)
				s.emitter.Send(sts.OutputTranscript{
					ResponseID:       turn.ID,
					Generation:       turn.Generation,
					Mode:             stt.ModeDelta,
					Text:             event.Delta,
					SegmentID:        turn.ID,
					EventID:          event.EventID,
					ProviderFinality: sts.FinalityUnspecified,
					StartMs:          event.StartMs,
					EndMs:            event.EndMs,
				})
			}
		}
	case eventThinkingAppended, eventCommentaryAppended:
		s.keepPendingReplyAlive()
	case eventSessionEvent:
		s.keepPendingReplyAlive()
		s.frontendCall(event)
	case eventUsageUpdated:
		s.billed(event.Usage, false)
	case eventSessionClosed:
		s.mu.Lock()
		if s.state == sessionServerEnded || s.state == sessionClosed {
			s.mu.Unlock()
			return
		}
		if s.state != sessionClosingGrace {
			s.state = sessionServerEnded
		}
		s.stopTheClockLocked()
		s.stopQuietLocked()
		s.mu.Unlock()
		s.settleTurn(true)
		s.flushIncompleteHearing(s.emitter.Send)
		s.billed(event.Usage, true)
		s.emitter.Send(sts.Disconnected{
			Provider: ProviderName,
			Model:    s.options.Model,
			Reason:   event.Reason,
			Clean:    event.Reason != closedByConnectionLoss,
			At:       time.Now(),
		})
		s.finish()
		_ = s.Close()
	case eventError:
		failure := errors.New("qwenlive: unknown error")
		if event.Error != nil {
			failure = event.Error
		}
		s.emitter.Send(sts.Error{Provider: ProviderName, Model: s.options.Model, Err: failure, Context: "session"})
	}
}

// frontendCall forwards the model's own function call, which session.event carries as a
// finished output item. The call belongs to the reply in flight, or opens one when the
// model asked for the tool before saying anything, as Gemini does. A call_id already
// forwarded is dropped.
func (s *STS) frontendCall(event serverEvent) {
	var nested nestedEvent
	if err := json.Unmarshal(event.Event, &nested); err != nil {
		s.logger.Debug("undecodable session event", "error", err)
		return
	}
	if nested.Type != nestedOutputItemDone || nested.Item == nil || nested.Item.Type != "function_call" {
		return
	}
	arguments := nested.Item.Arguments
	if arguments == "" {
		arguments = "{}"
	}
	s.mu.Lock()
	if _, seen := s.called[nested.Item.CallID]; seen {
		s.mu.Unlock()
		return
	}
	if s.called == nil {
		s.called = map[string]struct{}{}
	}
	s.called[nested.Item.CallID] = struct{}{}
	s.mu.Unlock()

	// A call made while a reply cut off from this side drains still has to run: there is no
	// reply to attach it to, so it goes with no response id, as geminilive and openailive do.
	var responseID string
	if turn := s.replying(); turn != nil {
		responseID = turn.ID
	}
	s.emitter.Send(sts.ToolCall{
		ResponseID: responseID,
		Round:      nested.Item.ID,
		CallID:     nested.Item.CallID,
		Name:       nested.Item.Name,
		Arguments:  arguments,
	})
}

// billableSeconds is the session time Alibaba bills at the active rate: active seconds at
// their full price, and standby seconds at half of it ($0.000325 a second against $0.00065
// active, docs.qwencloud.com, read 2026-12-31). With standby off paused_seconds is zero and
// this is the session's own seconds. A frame that carries neither falls back to seconds.
func billableSeconds(usage *sessionUsage) float64 {
	if usage.ActiveSeconds == 0 && usage.PausedSeconds == 0 {
		return usage.Seconds
	}
	return usage.ActiveSeconds + usage.PausedSeconds/2
}

// billed reports the seconds the session has been open, which the voice is billed by. The
// running total is rounded, so the rows its growth bills add up to the last one rounded.
// The one on session.closed is final.
func (s *STS) billed(usage *sessionUsage, final bool) {
	if usage == nil {
		return
	}
	s.emitter.Send(sts.SessionUsage{Seconds: int64(math.Round(billableSeconds(usage))), Final: final})
}

// heard is a piece of what the caller is saying. The first piece since the model last
// spoke is also the only word this API gives that the caller started talking.
func (s *STS) heard(event serverEvent) {
	s.mu.Lock()
	first := !s.listening
	s.listening = true
	s.lastHeardAt = time.Now()
	s.hearing.WriteString(event.Delta)
	participant := s.participant
	s.mu.Unlock()

	if first {
		s.emitter.Send(sts.SpeechStarted{Participant: participant, AudioStartMs: event.StartMs, At: time.Now()})
	}
	s.emitter.Send(sts.InputTranscript{
		Participant:      participant,
		Mode:             stt.ModeDelta,
		Text:             event.Delta,
		EventID:          event.EventID,
		ProviderFinality: sts.FinalityUnspecified,
		StartMs:          event.StartMs,
		EndMs:            event.EndMs,
	})
}

func (s *STS) drainHearingLocked() (text string, stoppedAt time.Time, participant sts.Participant, ok bool) {
	if !s.listening {
		return "", time.Time{}, sts.Participant{}, false
	}
	s.listening = false
	text = s.hearing.String()
	s.hearing.Reset()
	return text, s.lastHeardAt, s.participant, true
}

// finishHearing settles the caller's turn: the transcript so far becomes the final one, and
// the last piece of it is taken for the moment they stopped, since nothing else says.
func (s *STS) finishHearing() {
	s.mu.Lock()
	text, stoppedAt, participant, ok := s.drainHearingLocked()
	if ok {
		s.heardAt = stoppedAt
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	if text != "" {
		s.emitter.Send(sts.InputTranscript{
			Participant:      participant,
			Mode:             stt.ModeFinal,
			Text:             text,
			ProviderFinality: sts.FinalityUnspecified,
			GroupClosed:      true,
		})
	}
	s.emitter.Send(sts.SpeechStopped{Participant: participant, At: stoppedAt})
}

// flushIncompleteHearing drains any buffered caller transcript when the session ends
// before a reply settled it, marking capture incomplete so no caller words are lost.
func (s *STS) flushIncompleteHearing(send func(sts.Event)) {
	s.mu.Lock()
	text, _, participant, ok := s.drainHearingLocked()
	s.mu.Unlock()
	if ok && text != "" {
		send(sts.InputTranscript{
			Participant:      participant,
			Mode:             stt.ModeFinal,
			Text:             text,
			ProviderFinality: sts.FinalityUnspecified,
			GroupClosed:      true,
			CaptureStatus:    sts.CaptureIncomplete,
		})
	}
}

// spoke forwards a piece of the model's speech, opening a reply if none is in flight.
//
// Audio arrives with the timeline in start_ms and end_ms, and nothing marks where a reply
// ends: the model stops sending when it has finished. So only a piece with something to
// hear opens a reply or keeps one going; a silent piece inside a reply is a pause between
// its words and goes out with it.
func (s *STS) spoke(raw []byte) {
	pcm := audio.FromBytes(raw, OutputSampleRate, 1)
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
	// The rest of a reply the caller cut off from this side is not a new reply, so it is
	// dropped before it can open one. The quiet after it is what ends the mute.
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

// replying is the reply in flight. Whichever of its words or its audio comes first opens
// it, and opening it settles the caller's turn first: a reply opened while the caller is
// still heard would begin before their wait did and be timed from the turn before.
func (s *STS) replying() *sts.Turn {
	s.mu.Lock()
	if s.reply == replyMutedDraining {
		s.mu.Unlock()
		return nil
	}
	opening := s.reply == replyIdle
	s.mu.Unlock()
	if opening {
		s.finishHearing()
	}
	return s.currentTurn()
}

// currentTurn is the reply in flight, opened now if the model has begun one, which is how
// this API begins every reply. Anything that belongs to the reply keeps it open.
func (s *STS) currentTurn() *sts.Turn {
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
	turn := sts.NewTurn("", s.generation, s.heardAt)
	s.heardAt = time.Time{}
	s.turn = turn
	s.reply = replySpeaking
	s.mu.Unlock()

	s.emitter.Send(sts.ResponseStarted{ResponseID: turn.ID, Generation: turn.Generation, At: time.Now()})

	s.mu.Lock()
	if s.reply == replySpeaking && s.turn == turn {
		s.armQuietLocked()
	}
	s.mu.Unlock()
	return turn
}

// armQuietLocked restarts the quiet timer for the current speaking or muted-draining state.
// Caller must hold s.mu.
func (s *STS) armQuietLocked() {
	s.stopQuietLocked()
	if s.state == sessionClosingGrace || s.state == sessionServerEnded || s.state == sessionClosed {
		return
	}
	gen := s.quietGen
	s.quiet = time.AfterFunc(s.options.ReplyGap, func() { s.fellQuiet(gen) })
}

// keepPendingReplyAlive resets the quiet timer while a reply opened by a function call is
// still waiting for its first audible audio: the model can take a while between asking for
// the tool and speaking again.
func (s *STS) keepPendingReplyAlive() {
	s.mu.Lock()
	if s.reply == replySpeaking && s.turn != nil && s.turn.SentMs() == 0 {
		s.armQuietLocked()
	}
	s.mu.Unlock()
}

// stopQuietLocked stops any active quiet timer and advances quietGen so a callback that
// already fired and is waiting on s.mu becomes a no-op. Caller must hold s.mu.
func (s *STS) stopQuietLocked() {
	s.quietGen++
	if s.quiet != nil {
		s.quiet.Stop()
		s.quiet = nil
	}
}

// fellQuiet ends the reply the model stopped talking in, or ends the local mute on a reply
// cut off here once its trailing audio has drained.
//
// The reply is settled as finished, not cut off. Hearing the caller during it is no evidence
// either way: this API transcribes the caller asynchronously, so the deltas for the very
// utterance being answered usually arrive after the answer has begun.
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
		turn, _ := s.claimTurnLocked(false)
		s.mu.Unlock()
		s.finishTurn(turn, false)
		return
	default:
		s.mu.Unlock()
		return
	}
}

// settleTurn closes the reply in flight, if there is one.
func (s *STS) settleTurn(interrupted bool) {
	s.mu.Lock()
	turn, _ := s.claimTurnLocked(interrupted)
	s.mu.Unlock()
	s.finishTurn(turn, interrupted)
}

// claimTurnLocked atomically claims the active turn and returns the floor to idle. Caller
// must hold s.mu.
func (s *STS) claimTurnLocked(interrupted bool) (*sts.Turn, bool) {
	if s.reply != replySpeaking || s.turn == nil {
		return nil, false
	}
	turn := s.turn
	s.turn = nil
	s.reply = replyIdle
	s.stopQuietLocked()
	return turn, interrupted
}

func (s *STS) finishTurn(turn *sts.Turn, interrupted bool) {
	if turn == nil {
		return
	}
	s.emitter.Send(turn.Complete(ProviderName, s.options.Model, interrupted, sts.Usage{}))
}
