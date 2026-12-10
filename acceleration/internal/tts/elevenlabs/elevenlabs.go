// Package elevenlabs implements the tts.TTS contract against ElevenLabs' streaming
// WebSocket.
//
// It uses the multi-stream endpoint, where each utterance is a server-side "context". That
// maps directly onto tts.Request.ID: opening a context starts a synthesis, closing one
// ends it, and closing it early is barge-in. Audio arrives base64-encoded in JSON frames
// as it is generated, so the first sound reaches the listener long before the sentence is
// finished.
package elevenlabs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voiceid"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "elevenlabs"

// DefaultModel is the low-latency model, which is what a live conversation wants.
const DefaultModel = "eleven_flash_v2_5"

// quotaExceeded is the error a frame carries when the key the socket was opened on has no
// quota left. The key rests, so the sessions after this one are opened on another.
const quotaExceeded = "quota_exceeded"

// invalidAPIKey is the error a frame carries, right after the handshake was accepted, when the
// server does not take the key the socket was opened on.
const invalidAPIKey = "invalid_api_key"

// DefaultVoiceID is a voice from the public voice library, so the provider works without a
// voice having been picked. It is deliberately not one of the older premade voices: those
// are legacy, are absent from accounts made since, and the v3 models reject one with
// "Invalid argument received." at the point they try to generate rather than on connect.
const DefaultVoiceID = "NOpBlnGInO9m6vDvFkFC"

// DefaultSampleRate is the highest rate the PCM output format offers without paying for
// bandwidth nobody hears.
const DefaultSampleRate = 24_000

// defaultBaseURL is the production endpoint.
const defaultBaseURL = "wss://api.elevenlabs.io"

// defaultStability and defaultSimilarity open a context the caller asked neither for. They
// are what this provider always sent, not ElevenLabs' own defaults (0.5 and 0.75,
// https://elevenlabs.io/docs/api-reference/text-to-speech/v-1-text-to-speech-voice-id-stream-input, opened 2026-10-15).
const (
	defaultStability  = 0.5
	defaultSimilarity = 0.8
)

// ErrRefused marks a setting this provider will not take: a value out of range, or one the
// model has no place for. It is the caller's to fix, not a fault of the provider.
var ErrRefused = errors.New("elevenlabs: refused")

// ErrStyle marks a refused style: one outside 0 to 1, or one asked of a model that has no
// style. It is a refusal like any other (errors.Is ErrRefused holds), told apart because a
// style reaches this provider only in the caller's elevenlabs overwrite.
var ErrStyle = fmt.Errorf("%w: style", ErrRefused)

// marked marks err as mark and does not change its text. The caller receives the text with no
// prefix.
type marked struct{ err, mark error }

func (m marked) Error() string   { return m.err.Error() }
func (m marked) Unwrap() []error { return []error{m.err, m.mark} }

// refuse is a refusal marked as mark (ErrRefused or ErrStyle). Its text has no prefix, because
// the router sends it to the caller.
func refuse(mark error, format string, args ...any) error {
	return marked{err: fmt.Errorf(format, args...), mark: mark}
}

// minVoiceSetting and maxVoiceSetting bound stability, similarity_boost and style: 0 to 1 per
// https://elevenlabs.io/docs/api-reference/text-to-dialogue/ttd-websocket (opened 2026-10-15).
// Live, 1.5 or -0.2 on the text-to-speech socket closes it with an unexplained 1011. No doc
// gives style a range; live on 2026-10-16, a style of 1.5 or -0.2 on Flash v2.5 was refused
// with "expected to be greater or equal to 0.0 and less or equal to 1.0".
const (
	minVoiceSetting = 0
	maxVoiceSetting = 1
)

// minSpeed and maxSpeed bound voice_settings.speed. A speed outside them is refused rather
// than clamped, since a caller asking for 1.5 and hearing 1.2 cannot tell it was not honoured.
const (
	minSpeed = 0.7
	maxSpeed = 1.2
)

// supportedSampleRates are the rates the pcm_* output formats cover.
var supportedSampleRates = []int{8_000, 16_000, 22_050, 24_000, 32_000, 44_100, 48_000}

// multilingualModels accept a language_code. Passing one to another model is rejected
// upstream, so it is only sent when it applies.
var multilingualModels = []string{"eleven_flash_v2_5", "eleven_turbo_v2_5", "eleven_multilingual_v2"}

// dialogueModelPrefixes mark the v3 and v4 families, the only ones that act audio tags.
// Everything before them reads a bracket out as the word inside it.
var dialogueModelPrefixes = []string{"eleven_v3", "eleven_v4"}

// Performs reports whether a model acts audio tags rather than reading them out.
func Performs(model string) bool {
	for _, prefix := range dialogueModelPrefixes {
		if strings.HasPrefix(model, prefix) {
			return true
		}
	}
	return false
}

// AudioTagPrompt is what a model writing for a v3 voice is told about directing it. The
// tags named are examples rather than a closed set: the voice takes any bracketed
// direction, so listing a few is enough to show the shape of one.
const AudioTagPrompt = "Your words are spoken by a voice that acts stage directions. " +
	"Write a direction in square brackets just before the words it applies to, and it " +
	"will be performed rather than read out: [laughs], [sighs], [whispers], [excited], " +
	"[sarcastic], [short pause]. Any direction works, not only these. Use them where a " +
	"person would naturally have done that, and no more than once or twice a turn: a " +
	"reply full of directions sounds like a performance rather than a conversation."

// Options configures the provider. APIKey falls back to ELEVENLABS_API_KEY and VoiceID to
// ELEVENLABS_VOICE_ID.
type Options struct {
	APIKey string
	// VoiceID is the speaker. The connection is bound to it, so one session is one voice.
	VoiceID string
	Model   string
	// Language is an ISO code. It is only sent for models that accept one.
	Language string
	// Speed is the rate of delivery, 1 being the voice's own and zero leaving it there.
	// ElevenLabs accepts 0.7 to 1.2, and only on this socket: the dialogue models take none.
	Speed float64
	// Stability and Similarity are voice_settings, nil for the provider's own default. The
	// dialogue models take stability and no similarity.
	Stability  *float64
	Similarity *float64
	// Style is voice_settings.style, how far to exaggerate the speaker's own style, nil
	// for none. Only the models before v3 take it, see takesStyle.
	Style *float64
	// SampleRate is the rate to synthesise at, one of supportedSampleRates.
	SampleRate int
	// BaseURL overrides the endpoint, for a proxy or a test server.
	BaseURL string
	// HandshakeTimeout bounds the initial connect.
	HandshakeTimeout time.Duration
	// CloseTimeout bounds how long Close waits for the server's closing handshake.
	CloseTimeout time.Duration
	Logger       *slog.Logger
}

// clientMessage is a frame sent to ElevenLabs. Fields are omitted when unset because the
// server distinguishes an absent field from a zero one.
type clientMessage struct {
	Text          string          `json:"text,omitempty"`
	ContextID     string          `json:"context_id,omitempty"`
	VoiceSettings *voiceSettings  `json:"voice_settings,omitempty"`
	Flush         bool            `json:"flush,omitempty"`
	CloseContext  bool            `json:"close_context,omitempty"`
	CloseSocket   bool            `json:"close_socket,omitempty"`
	Generation    *generationConf `json:"generation_config,omitempty"`
}

type voiceSettings struct {
	Stability       float64 `json:"stability"`
	SimilarityBoost float64 `json:"similarity_boost"`
	Speed           float64 `json:"speed,omitempty"`
	// Style is a pointer because 0 is a style a caller can ask for, and nil sends nothing.
	Style *float64 `json:"style,omitempty"`
}

// generationConf controls how much text the model waits for before generating. The first
// threshold is deliberately small so the first chunk comes back fast.
type generationConf struct {
	ChunkLengthSchedule []int `json:"chunk_length_schedule"`
}

// serverMessage is a frame sent by ElevenLabs.
type serverMessage struct {
	// Audio is base64-encoded PCM in the requested output format.
	Audio               string     `json:"audio"`
	ContextID           string     `json:"contextId"`
	IsFinal             bool       `json:"isFinal"`
	Alignment           *alignment `json:"alignment"`
	NormalizedAlignment *alignment `json:"normalizedAlignment"`
	Error               string     `json:"error"`
	Message             string     `json:"message"`
}

// alignment is the per-character timing ElevenLabs sends alongside audio chunks.
type alignment struct {
	Chars            []string  `json:"chars"`
	CharStartTimes   []float64 `json:"charStartTimesMs"`
	CharsDurationsMs []float64 `json:"charsDurationsMs"`
	CharDurationsMs  []float64 `json:"charDurationsMs"`
}

// maxTerminalIDs bounds the set of recently interrupted or disconnected utterance IDs
// remembered to suppress delayed deltas, preventing unbounded growth in long sessions.
const maxTerminalIDs = 64

// closeSendWait bounds event delivery during Close so a consumer that stopped reading
// cannot deadlock teardown before emitter.Close cancels blocked sends.
const closeSendWait = 250 * time.Millisecond

// connState tracks the lifecycle of the provider's WebSocket session.
type connState uint8

const (
	connUnstarted connState = iota
	connConnecting
	connConnected
	connDisconnected
	connShutdown
)

// utteranceState tracks one synthesis from creation through barge-in.
type utteranceState uint8

const (
	utteranceActive utteranceState = iota
	utteranceInterrupted
)

// utterance is one synthesis in flight.
type utterance struct {
	tracker   *tts.Synthesis
	socket    *socket
	announced chan struct{}
	once      sync.Once
	state     utteranceState
	// audioMs and alignedEndMs are owned by the socket's readLoop goroutine to shift
	// chunk-relative charStartTimesMs onto the synthesis timeline when a model resets them.
	audioMs      float64
	alignedEndMs float64
}

func (u *utterance) announce() {
	if u.announced != nil {
		u.once.Do(func() { close(u.announced) })
	}
}

func (u *utterance) waitAnnounced(done <-chan struct{}) {
	if u.announced == nil {
		return
	}
	select {
	case <-u.announced:
	case <-done:
	}
}

func (u *utterance) waitAnnouncedWithin(wait time.Duration) bool {
	if u.announced == nil {
		return true
	}
	select {
	case <-u.announced:
		return true
	default:
	}
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-u.announced:
		return true
	case <-timer.C:
		return false
	}
}

// socket owns one physical WebSocket generation. A reader and every utterance stay
// attached to this value after a later connection replaces it.
type socket struct {
	conn *websocket.Conn
	key  string

	writeMu       sync.Mutex
	ended         chan struct{}
	once          sync.Once
	connected     chan struct{}
	connectedOnce sync.Once
}

func (s *socket) markConnected() {
	if s.connected != nil {
		s.connectedOnce.Do(func() { close(s.connected) })
	}
}

func (s *socket) waitConnected(done <-chan struct{}) {
	if s.connected == nil {
		return
	}
	select {
	case <-s.connected:
	case <-done:
	}
}

// TTS is a streaming ElevenLabs text-to-speech session.
type TTS struct {
	// call is the context of the call that Start got. The goroutines of the session start
	// under it, also after a reconnect.
	call    context.Context
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *tts.Emitter

	// requestMu keeps each context's open/text sequence together and makes concurrent
	// new requests share one replacement socket after a disconnect.
	requestMu sync.Mutex
	conn      *socket
	session   context.Context
	cancel    context.CancelFunc

	mu            sync.Mutex
	sockets       []*socket
	active        map[string]*utterance
	terminalIDs   map[string]struct{}
	terminalOrder []string
	state         connState
}

// normalize fills in the defaults and reports what cannot be defaulted. Both endpoints
// take the same options, so they settle them the same way and differ only in the model
// they fall back to.
func normalize(options Options, fallbackModel string) (Options, *keypool.Pool, *slog.Logger, error) {
	keys := keypool.FromEnv(options.APIKey, "ELEVENLABS_API_KEY").Pin()
	if keys.Len() == 0 {
		return options, nil, nil, stack.Wrap(errors.New("elevenlabs: api key is required (set ELEVENLABS_API_KEY)"))
	}
	options.APIKey = keys.Peek()
	if options.VoiceID == "" {
		options.VoiceID = os.Getenv("ELEVENLABS_VOICE_ID")
	}
	if options.VoiceID == "" {
		options.VoiceID = DefaultVoiceID
	}
	if err := checkVoice(options.VoiceID); err != nil {
		return options, nil, nil, err
	}
	if options.Model == "" {
		options.Model = fallbackModel
	}
	if options.SampleRate == 0 {
		options.SampleRate = DefaultSampleRate
	}
	if !slices.Contains(supportedSampleRates, options.SampleRate) {
		return options, nil, nil, stack.Wrap(fmt.Errorf("elevenlabs: sample rate %d is not one of %v",
			options.SampleRate, supportedSampleRates))
	}
	if err := inRange("stability", options.Stability); err != nil {
		return options, nil, nil, err
	}
	if err := inRange("similarity", options.Similarity); err != nil {
		return options, nil, nil, err
	}
	if err := styleFor(options.Model, options.Style); err != nil {
		return options, nil, nil, err
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 15 * time.Second
	}
	if options.CloseTimeout == 0 {
		options.CloseTimeout = 2 * time.Second
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return options, keys, logger, nil
}

// inRange refuses a voice setting ElevenLabs would not take rather than clamp it, since a
// caller asking for 1.5 and hearing 1 cannot tell it was not honoured.
func inRange(name string, value *float64) error {
	if !outside(value) {
		return nil
	}
	return stack.Wrap(refuse(ErrRefused, "%s must be %d or higher and %d or lower", name, minVoiceSetting, maxVoiceSetting))
}

// outside reports whether a voice setting was asked for and is not one ElevenLabs takes.
func outside(value *float64) bool {
	return value != nil && (*value < minVoiceSetting || *value > maxVoiceSetting)
}

// styleFor refuses a style the model would not honour, rather than send one it ignores.
func styleFor(model string, style *float64) error {
	if style == nil {
		return nil
	}
	if outside(style) {
		return stack.Wrap(refuse(ErrStyle, "overwrites.elevenlabs.voice_settings.style must be %d or higher and %d or lower",
			minVoiceSetting, maxVoiceSetting))
	}
	if !takesStyle(model) {
		return stack.Wrap(refuse(ErrStyle, "overwrites.elevenlabs.voice_settings.style is not available for this model"))
	}
	return nil
}

// takesStyle reports whether a model reads voice_settings.style. The stream-input socket
// says style "is available on V2+ models"
// (https://elevenlabs.io/docs/api-reference/text-to-speech/v-1-text-to-speech-voice-id-stream-input,
// opened 2026-10-16), and the v4 page says "Style and Speed sliders are not available in
// Eleven v4" (https://elevenlabs.io/docs/overview/capabilities/text-to-speech/eleven-v4,
// opened 2026-10-16). No doc says whether v3 reads it, and live on 2026-10-16 the file
// endpoint took a style of 1.5 on eleven_v3 and eleven_v4 without a word while it refused
// one on Flash v2.5, so the v3 and v4 families are taken to ignore it.
func takesStyle(model string) bool { return !Performs(model) }

// New validates the options and returns an unstarted provider.
func New(options Options) (*TTS, error) {
	options, keys, logger, err := normalize(options, DefaultModel)
	if err != nil {
		return nil, err
	}
	// The v3 family is not served here at all, so a caller that asked for one would get a
	// connection the server refuses rather than a voice.
	if Performs(options.Model) {
		return nil, stack.Wrap(fmt.Errorf(
			"elevenlabs: %s is a dialogue model, open it with NewDialogue", options.Model))
	}
	if options.Speed != 0 && (options.Speed < minSpeed || options.Speed > maxSpeed) {
		return nil, stack.Wrap(refuse(ErrRefused, "speed must be %g or higher and %g or lower", minSpeed, maxSpeed))
	}

	return &TTS{
		options:     options,
		keys:        keys,
		logger:      logger.With("provider", ProviderName, "model", options.Model),
		emitter:     tts.NewEmitter(64),
		active:      map[string]*utterance{},
		terminalIDs: map[string]struct{}{},
	}, nil
}

// Start dials the WebSocket. There is no handshake to wait for: the connection is ready
// for text as soon as it is open.
func (t *TTS) Start(ctx context.Context) error {
	t.requestMu.Lock()

	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: session closed"))
	}
	if t.state != connUnstarted {
		t.mu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: already started"))
	}
	t.state = connConnecting
	t.call = ctx
	t.session, t.cancel = context.WithCancel(context.WithoutCancel(ctx))
	session := t.session
	t.mu.Unlock()

	dialCtx, cancel := context.WithCancel(ctx)
	stopSession := context.AfterFunc(session, cancel)
	sock, response, connected, err := t.connect(dialCtx, connUnstarted)
	stopSession()
	cancel()
	if err != nil {
		t.mu.Lock()
		t.session = nil
		cancelSession := t.cancel
		t.cancel = nil
		t.mu.Unlock()
		if cancelSession != nil {
			cancelSession()
		}
		t.requestMu.Unlock()
		if response != nil {
			return stack.Wrap(fmt.Errorf("elevenlabs: dial: %w (http %d)", err, response.StatusCode))
		}
		return stack.Wrap(fmt.Errorf("elevenlabs: dial: %w", err))
	}
	t.mu.Lock()
	shutdown := t.state == connShutdown
	t.mu.Unlock()
	t.requestMu.Unlock()
	if shutdown {
		if connected {
			sock.markConnected()
		}
		return stack.Wrap(errors.New("elevenlabs: session closed"))
	}
	if connected {
		t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
		sock.markConnected()
	}
	return nil
}

// Synthesize sends text upstream. Several requests sharing an ID stream one sentence, and
// the one with Final set closes it so the tail of the audio is generated immediately.
func (t *TTS) Synthesize(request tts.Request) error {
	if request.Voice != "" && request.Voice != t.options.VoiceID {
		return stack.Wrap(fmt.Errorf(
			"elevenlabs: the connection is bound to voice %s, open a new session for %s",
			t.options.VoiceID, request.Voice))
	}

	t.requestMu.Lock()

	t.mu.Lock()
	switch t.state {
	case connShutdown:
		t.mu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: session closed"))
	case connUnstarted, connConnecting:
		t.mu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: not started"))
	}
	if request.ID != "" {
		if _, terminal := t.terminalIDs[request.ID]; terminal {
			t.mu.Unlock()
			t.requestMu.Unlock()
			return nil
		}
	}
	current := t.active[request.ID]
	t.mu.Unlock()

	opened := current == nil
	var reconnectedSock *socket
	if opened {
		sock, _, connected, err := t.connect(t.session, connDisconnected)
		if err != nil {
			t.requestMu.Unlock()
			return stack.Wrap(fmt.Errorf("elevenlabs: reconnect: %w", err))
		}
		if connected {
			reconnectedSock = sock
		}
		t.mu.Lock()
		if t.state == connShutdown {
			t.mu.Unlock()
			t.requestMu.Unlock()
			if reconnectedSock != nil {
				reconnectedSock.markConnected()
			}
			return stack.Wrap(errors.New("elevenlabs: session closed"))
		}
		if request.ID != "" {
			if _, terminal := t.terminalIDs[request.ID]; terminal {
				t.mu.Unlock()
				t.requestMu.Unlock()
				if reconnectedSock != nil {
					t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
					reconnectedSock.markConnected()
				}
				return nil
			}
		}
		// The reader may detach the socket between connect returning and registration.
		if t.conn != sock {
			t.mu.Unlock()
			t.requestMu.Unlock()
			if reconnectedSock != nil {
				t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
				reconnectedSock.markConnected()
			}
			return stack.Wrap(errors.New("elevenlabs: connection ended before synthesis"))
		}
		current = &utterance{
			tracker:   tts.NewSynthesis(request.ID),
			socket:    sock,
			announced: make(chan struct{}),
			state:     utteranceActive,
		}
		t.active[current.tracker.ID] = current
		t.mu.Unlock()
	}

	var writeErr, retErr error
	if opened {
		if err := t.writeOpenContext(current.socket, current.tracker.ID); err != nil {
			writeErr = err
			retErr = stack.Wrap(fmt.Errorf("elevenlabs: open context: %w", err))
		}
	}

	if retErr == nil && request.Text != "" {
		// The trailing space is what ElevenLabs uses to tell one word from the next
		// across deltas. Trim a single leading space on continuations so callers that
		// already separate chunks do not send or bill double spaces.
		text := request.Text
		if !opened {
			text = strings.TrimPrefix(text, " ")
		}
		current.tracker.AddText(text)
		if err := t.writeMessage(current.socket, clientMessage{Text: text + " ", ContextID: current.tracker.ID}); err != nil {
			writeErr = err
			retErr = stack.Wrap(fmt.Errorf("elevenlabs: send text: %w", err))
		}
	}

	if retErr == nil && request.Final {
		// Closing the context flushes the remaining audio and makes the server report
		// the synthesis as final straight after it.
		if err := t.writeMessage(current.socket, clientMessage{ContextID: current.tracker.ID, CloseContext: true}); err != nil {
			writeErr = err
			retErr = stack.Wrap(fmt.Errorf("elevenlabs: close context: %w", err))
		}
	}
	t.requestMu.Unlock()

	// Emit after releasing requestMu so Close cannot deadlock on requestMu if the
	// consumer stopped draining a full Events buffer.
	if reconnectedSock != nil {
		t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
		reconnectedSock.markConnected()
	}
	if opened {
		t.emitter.Send(tts.SynthesisStarted{
			SynthesisID: current.tracker.ID,
			Provider:    ProviderName,
			Model:       t.options.Model,
			Voice:       t.options.VoiceID,
			At:          time.Now(),
		})
		current.announce()
	}
	if writeErr != nil {
		t.connectionEnded(current.socket, writeErr)
	}
	return retErr
}

// Interrupt closes every context in flight, which stops the server generating and stops
// audio already on the wire from being forwarded.
func (t *TTS) Interrupt() error {
	t.mu.Lock()
	if len(t.active) == 0 {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()

	t.requestMu.Lock()

	t.mu.Lock()
	interrupting := make([]*utterance, 0, len(t.active))
	for _, current := range t.active {
		if current.state != utteranceInterrupted {
			current.state = utteranceInterrupted
			t.markTerminalLocked(current.tracker.ID)
			interrupting = append(interrupting, current)
		}
	}
	t.mu.Unlock()

	var failures []error
	type failedSock struct {
		sock *socket
		err  error
	}
	var endedSocks []failedSock
	settled := make([]*utterance, 0, len(interrupting))
	for _, current := range interrupting {
		if err := t.writeMessage(current.socket, clientMessage{ContextID: current.tracker.ID, CloseContext: true}); err != nil {
			failures = append(failures, err)
			endedSocks = append(endedSocks, failedSock{sock: current.socket, err: err})
		}
		t.mu.Lock()
		if active, ok := t.active[current.tracker.ID]; ok && active.socket == current.socket {
			delete(t.active, current.tracker.ID)
			settled = append(settled, active)
		}
		t.mu.Unlock()
	}
	t.requestMu.Unlock()

	for _, failed := range endedSocks {
		t.connectionEnded(failed.sock, failed.err)
	}
	for _, current := range settled {
		current.waitAnnounced(t.sessionDone())
		t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, true))
	}

	if len(failures) > 0 {
		return stack.Wrap(fmt.Errorf("elevenlabs: interrupt: %w", errors.Join(failures...)))
	}
	return nil
}

// Events returns audio and synthesis boundaries.
func (t *TTS) Events() <-chan tts.Event { return t.emitter.Events() }

// Close asks the server to close, then tears down the connection. Anything still in flight
// is reported as interrupted so no work goes unaccounted for.
func (t *TTS) Close() error {
	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		return nil
	}
	t.state = connShutdown
	cancel := t.cancel
	activeSock := t.conn
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Interrupt any socket write stuck under requestMu before waiting for requestMu.
	if activeSock != nil {
		if raw := activeSock.conn.UnderlyingConn(); raw != nil {
			_ = raw.SetWriteDeadline(time.Now())
		}
	}

	// Cancellation above must happen before waiting for a synthesis that may be in
	// the replacement handshake or a stuck socket write.
	t.requestMu.Lock()
	defer t.requestMu.Unlock()

	t.mu.Lock()
	sock := t.conn
	t.mu.Unlock()

	t.settleOutstandingWithin(min(t.options.CloseTimeout, closeSendWait))

	if sock != nil {
		// Restore a bounded write deadline for the polite close frame after interrupting any
		// stuck write above, without triggering connectionEnded (avoiding sock.once.Do deadlock).
		if raw := sock.conn.UnderlyingConn(); raw != nil {
			_ = raw.SetWriteDeadline(time.Now().Add(min(t.options.CloseTimeout, closeSendWait)))
		}
		if err := t.writeClose(sock); err != nil {
			t.logger.Debug("close_socket not delivered", "error", err)
		} else {
			select {
			case <-sock.ended:
			case <-time.After(t.options.CloseTimeout):
				t.logger.Debug("server did not close the socket in time")
			}
		}
		// Best effort during session teardown.
		_ = sock.conn.Close()
		t.mu.Lock()
		if t.conn == sock {
			t.conn = nil
		}
		t.mu.Unlock()
	}

	// Wait boundedly for any socket whose connectionEnded is still settling utterances so
	// Close does not close the emitter ahead of its SynthesisComplete events.
	t.mu.Lock()
	ending := append([]*socket(nil), t.sockets...)
	t.mu.Unlock()
	if len(ending) > 0 {
		timer := time.NewTimer(t.options.CloseTimeout)
		defer timer.Stop()
		for _, s := range ending {
			select {
			case <-s.ended:
			case <-timer.C:
				t.logger.Debug("timed out waiting for socket teardown")
				goto doneWaiting
			}
		}
	}
doneWaiting:

	t.emitter.Close()
	return nil
}

// Provider implements tts.TTS.
func (t *TTS) Provider() string { return ProviderName }

// Model implements tts.TTS.
func (t *TTS) Model() string { return t.options.Model }

// Voice is the voice id the connection is bound to.
func (t *TTS) Voice() string { return t.options.VoiceID }

// Streaming reports true: the model generates from partial text.
func (t *TTS) Streaming() bool { return true }

// Performs reports false: only the v3 family acts audio tags, and those are served by
// Dialogue rather than here.
func (t *TTS) Performs() bool { return false }

// Prompt reports nothing: asking this model for a direction would have it read the words
// inside the brackets out.
func (t *TTS) Prompt() string { return "" }

// SampleRate is the rate the audio comes back at.
func (t *TTS) SampleRate() int { return t.options.SampleRate }

// Client exposes the underlying WebSocket so callers can use the API directly.
func (t *TTS) Client() *websocket.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.conn == nil {
		return nil
	}
	return t.conn.conn
}

// url builds the multi-stream endpoint for the configured voice and model.
func (t *TTS) url() string {
	query := url.Values{}
	query.Set("model_id", t.options.Model)
	query.Set("output_format", "pcm_"+strconv.Itoa(t.options.SampleRate))
	// auto_mode lets the server decide when it has enough text, which is what keeps
	// time-to-first-audio low without the caller tuning anything.
	query.Set("auto_mode", "true")
	query.Set("sync_alignment", "true")
	if t.options.Language != "" && slices.Contains(multilingualModels, t.options.Model) {
		query.Set("language_code", strings.ToLower(t.options.Language))
	}

	return fmt.Sprintf("%s/v1/text-to-speech/%s/multi-stream-input?%s",
		strings.TrimSuffix(t.options.BaseURL, "/"), url.PathEscape(t.options.VoiceID), query.Encode())
}

// checkVoice refuses a voice id that is not ElevenLabs's, before it is put in a URL.
func checkVoice(id string) error {
	if err := voiceid.ElevenLabs(id); err != nil {
		return stack.Wrap(marked{err: err, mark: ErrRefused})
	}
	return nil
}

// writeOpenContext writes the opening frame for one utterance without triggering
// connectionEnded inline so Synthesize can announce SynthesisStarted before settling.
func (t *TTS) writeOpenContext(sock *socket, id string) error {
	// A single space is the documented way to open a context without saying anything yet.
	message := clientMessage{
		Text:      " ",
		ContextID: id,
		VoiceSettings: &voiceSettings{
			Stability:       valueOr(t.options.Stability, defaultStability),
			SimilarityBoost: valueOr(t.options.Similarity, defaultSimilarity),
			Speed:           t.options.Speed,
			Style:           t.options.Style,
		},
		// A short first threshold trades a little prosody for audio that starts sooner.
		Generation: &generationConf{ChunkLengthSchedule: []int{50, 120, 160, 290}},
	}
	return t.writeMessage(sock, message)
}

// valueOr is what was asked for, or the fallback when nothing was.
func valueOr(asked *float64, fallback float64) float64 {
	if asked == nil {
		return fallback
	}
	return *asked
}

func (t *TTS) writeClose(sock *socket) error {
	return t.writeMessage(sock, clientMessage{CloseSocket: true})
}

func (t *TTS) writeMessage(sock *socket, message clientMessage) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return stack.Wrap(err)
	}

	if sock == nil {
		return stack.Wrap(errors.New("not connected"))
	}
	sock.writeMu.Lock()
	err = sock.conn.WriteMessage(websocket.TextMessage, payload)
	sock.writeMu.Unlock()
	return stack.Wrap(err)
}

func (t *TTS) sessionDone() <-chan struct{} {
	t.mu.Lock()
	session := t.session
	t.mu.Unlock()
	if session == nil {
		return nil
	}
	return session.Done()
}

// connect returns the current socket or installs one replacement. Synthesis calls are
// serialized while connecting, so concurrent new requests share the same successful dial.
func (t *TTS) connect(ctx context.Context, failState connState) (*socket, *http.Response, bool, error) {
	t.mu.Lock()
	switch t.state {
	case connShutdown:
		t.mu.Unlock()
		return nil, nil, false, errors.New("session closed")
	case connUnstarted:
		t.mu.Unlock()
		return nil, nil, false, errors.New("not started")
	}
	if t.state == connConnected && t.conn != nil {
		sock := t.conn
		t.mu.Unlock()
		return sock, nil, false, nil
	}
	t.state = connConnecting
	t.mu.Unlock()

	dialer := &websocket.Dialer{HandshakeTimeout: t.options.HandshakeTimeout}
	conn, response, key, err := t.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return t.url(), http.Header{"xi-api-key": []string{key}}
	})
	if err != nil {
		t.mu.Lock()
		if t.state == connConnecting {
			t.state = failState
		}
		t.mu.Unlock()
		return nil, response, false, err
	}

	sock := &socket{conn: conn, key: key, ended: make(chan struct{}), connected: make(chan struct{})}
	t.mu.Lock()
	if t.state == connShutdown || t.conn != nil {
		shutdown := t.state == connShutdown
		current := t.conn
		t.mu.Unlock()
		// Close a duplicate or post-shutdown socket.
		_ = conn.Close()
		if shutdown {
			return nil, response, false, errors.New("session closed")
		}
		return current, response, false, nil
	}
	t.conn = sock
	t.sockets = append(t.sockets, sock)
	t.state = connConnected
	t.mu.Unlock()

	goroutine.Go(t.call, func() { t.readLoop(sock) })
	return sock, response, true, nil
}

// readLoop translates frames from one physical connection. A replaced reader cannot
// change the state of the newer socket.
func (t *TTS) readLoop(sock *socket) {
	// Wait until Connected has been emitted for this socket so an immediate read error
	// cannot emit Disconnected or Error ahead of Connected.
	sock.waitConnected(t.sessionDone())
	refused := false
	for {
		_, raw, err := sock.conn.ReadMessage()
		if err != nil {
			t.connectionEnded(sock, err)
			return
		}

		var message serverMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			t.logger.Debug("undecodable frame", "error", err)
			continue
		}
		if message.Error == quotaExceeded {
			t.keys.QuotaExceeded(t.call, sock.key)
		}
		if message.Error == invalidAPIKey && !refused {
			refused = true
			t.keys.InvalidKey(t.call)
		}
		t.handleMessage(sock, message)
	}
}

func (t *TTS) connectionEnded(sock *socket, err error) {
	sock.once.Do(func() {
		defer func() {
			t.mu.Lock()
			t.sockets = slices.DeleteFunc(t.sockets, func(s *socket) bool { return s == sock })
			t.mu.Unlock()
			close(sock.ended)
		}()
		t.mu.Lock()
		current := t.conn == sock
		if current {
			t.conn = nil
			if t.state != connShutdown {
				t.state = connDisconnected
			}
		}
		shutdown := t.state == connShutdown
		var outstanding []*utterance
		for id, active := range t.active {
			if active.socket == sock {
				delete(t.active, id)
				t.markTerminalLocked(id)
				outstanding = append(outstanding, active)
			}
		}
		t.mu.Unlock()

		_ = sock.conn.Close()
		if current && !shutdown {
			t.handleReadError(err)
		}
		for _, active := range outstanding {
			active.waitAnnounced(t.sessionDone())
			t.emitter.Send(active.tracker.Complete(ProviderName, t.options.Model, true))
		}
	})
}

func (t *TTS) handleReadError(err error) {
	t.mu.Lock()
	shutdown := t.state == connShutdown
	t.mu.Unlock()
	if shutdown {
		return
	}

	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		t.emitter.Send(tts.Disconnected{
			Provider: ProviderName,
			Model:    t.options.Model,
			Clean:    true,
			At:       time.Now(),
		})
		return
	}
	t.emitter.Send(tts.Error{
		Provider: ProviderName,
		Model:    t.options.Model,
		Err:      providerfailure.Wrap(err),
		Context:  "read",
		Fatal:    true,
	})
}

func (t *TTS) handleMessage(sock *socket, message serverMessage) {
	t.mu.Lock()
	currentSocket := t.conn == sock
	t.mu.Unlock()
	if !currentSocket {
		return
	}

	if failure := failureOf(message); failure != "" {
		if message.ContextID != "" && t.isTerminal(message.ContextID) {
			t.logger.Debug("ignoring server error for closed context",
				"context_id", message.ContextID, "error", failure)
			t.complete(sock, message.ContextID)
			return
		}
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: message.ContextID,
			Err:         providerfailure.Wrap(errors.New(failure)),
			Context:     "server",
			Fatal:       false,
		})
		if message.ContextID != "" {
			t.complete(sock, message.ContextID)
		}
		return
	}

	hasAudio := message.Audio != ""
	var beforeAudioMs float64
	if hasAudio {
		beforeAudioMs = t.handleAudio(sock, message)
	}
	if align := alignmentOf(message); align != nil {
		if current, ok := t.lookup(sock, message.ContextID); ok {
			if words := wordsFromAlignment(align); len(words) > 0 {
				base := current.audioMs
				if hasAudio {
					base = beforeAudioMs
				}
				// Shift chunk-relative timings into the utterance timeline. Cumulative
				// timings only look smaller than base after trailing silence, whereas
				// chunk-relative timings restart below the previous word's end.
				offset := max(base, current.alignedEndMs)
				chunkRelative := (current.alignedEndMs == 0 && base > 0 && words[0].StartMs < base) ||
					(current.alignedEndMs > 0 && words[0].StartMs < current.alignedEndMs)
				if chunkRelative {
					for i := range words {
						words[i].StartMs += offset
						words[i].EndMs += offset
					}
				}
				current.alignedEndMs = words[len(words)-1].EndMs
				current.waitAnnounced(t.sessionDone())
				t.emitter.Send(tts.WordTimings{SynthesisID: current.tracker.ID, Words: words})
			}
		}
	}
	if message.IsFinal {
		t.complete(sock, message.ContextID)
	}
}

func alignmentOf(message serverMessage) *alignment {
	if message.Alignment != nil && len(message.Alignment.Chars) > 0 {
		return message.Alignment
	}
	if message.NormalizedAlignment != nil && len(message.NormalizedAlignment.Chars) > 0 {
		return message.NormalizedAlignment
	}
	return nil
}

// wordsFromAlignment groups character timings into word timings delimited by whitespace.
func wordsFromAlignment(a *alignment) []tts.WordTiming {
	durations := a.CharsDurationsMs
	if len(durations) == 0 {
		durations = a.CharDurationsMs
	}
	n := min(len(a.Chars), len(a.CharStartTimes), len(durations))
	if n == 0 {
		return nil
	}
	var (
		words   []tts.WordTiming
		word    strings.Builder
		startMs float64
		endMs   float64
	)
	for i := range n {
		ch := a.Chars[i]
		if strings.TrimSpace(ch) == "" {
			if word.Len() > 0 {
				words = append(words, tts.WordTiming{Word: word.String(), StartMs: startMs, EndMs: endMs})
				word.Reset()
			}
			continue
		}
		if word.Len() == 0 {
			startMs = a.CharStartTimes[i]
		}
		word.WriteString(ch)
		endMs = a.CharStartTimes[i] + durations[i]
	}
	if word.Len() > 0 {
		words = append(words, tts.WordTiming{Word: word.String(), StartMs: startMs, EndMs: endMs})
	}
	return words
}

func (t *TTS) handleAudio(sock *socket, message serverMessage) float64 {
	raw, err := base64.StdEncoding.DecodeString(message.Audio)
	if err != nil {
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: message.ContextID,
			Err:         providerfailure.Wrap(fmt.Errorf("decode audio: %w", err)),
			Context:     "audio",
		})
		return 0
	}

	current, ok := t.lookup(sock, message.ContextID)
	if !ok {
		// The utterance was interrupted or already settled, so this audio is stale.
		return 0
	}
	pcm := audio.FromBytes(raw, t.options.SampleRate, 1)
	before := current.audioMs
	current.audioMs += pcm.DurationMs()
	current.waitAnnounced(t.sessionDone())
	t.emitter.Send(current.tracker.Chunk(pcm))
	return before
}

// complete settles an utterance and emits its summary. It is a no-op for one that has
// already been settled, so a late final frame after barge-in is harmless.
func (t *TTS) complete(sock *socket, id string) {
	t.mu.Lock()
	current, ok := t.active[id]
	var interrupted bool
	if ok && current.socket == sock {
		delete(t.active, id)
		interrupted = current.state == utteranceInterrupted
	} else {
		ok = false
	}
	t.mu.Unlock()

	if !ok {
		return
	}
	current.waitAnnounced(t.sessionDone())
	t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, interrupted))
}

// settleOutstandingWithin reports every utterance still in flight as interrupted, bounding
// each send so Close cannot deadlock on a consumer that stopped draining Events.
func (t *TTS) settleOutstandingWithin(wait time.Duration) {
	t.mu.Lock()
	outstanding := make([]*utterance, 0, len(t.active))
	for _, current := range t.active {
		outstanding = append(outstanding, current)
	}
	clear(t.active)
	t.mu.Unlock()

	deadline := time.Now().Add(wait)
	for _, current := range outstanding {
		if !current.waitAnnouncedWithin(time.Until(deadline)) {
			t.logger.Debug("skipped unannounced utterance on close", "synthesis_id", current.tracker.ID)
			continue
		}
		_ = t.emitter.SendWithin(current.tracker.Complete(ProviderName, t.options.Model, true), time.Until(deadline))
	}
}

// lookup returns an utterance that is still accepting audio.
func (t *TTS) lookup(sock *socket, id string) (*utterance, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	current, ok := t.active[id]
	if !ok || current.socket != sock || current.state == utteranceInterrupted {
		return nil, false
	}
	return current, true
}

// markTerminalLocked records an interrupted or disconnected utterance ID in a bounded
// FIFO ring so delayed deltas do not reopen it while keeping memory bounded.
// Callers must hold t.mu.
func (t *TTS) markTerminalLocked(id string) {
	if id == "" {
		return
	}
	if _, exists := t.terminalIDs[id]; exists {
		return
	}
	if len(t.terminalOrder) >= maxTerminalIDs {
		delete(t.terminalIDs, t.terminalOrder[0])
		copy(t.terminalOrder, t.terminalOrder[1:])
		t.terminalOrder[len(t.terminalOrder)-1] = id
	} else {
		t.terminalOrder = append(t.terminalOrder, id)
	}
	t.terminalIDs[id] = struct{}{}
}

func (t *TTS) isTerminal(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if current, ok := t.active[id]; ok && current.state != utteranceInterrupted {
		return false
	}
	_, ok := t.terminalIDs[id]
	return ok
}

// failureOf returns the error text of a frame, or empty when it is not a failure.
func failureOf(message serverMessage) string {
	if message.Error != "" {
		return message.Error
	}
	// A frame carrying only a message and no audio is how a rejection arrives.
	if message.Message != "" && message.Audio == "" {
		return message.Message
	}
	return ""
}
