// Package cartesia implements the tts.TTS contract against Cartesia's streaming WebSocket.
//
// Speech is generated on server-side contexts, which map directly onto tts.Request.ID: the
// first frame naming a context starts a synthesis, frames carrying continue keep it open,
// and the one without it ends it. Cancelling a context is barge-in. Audio arrives
// base64-encoded in JSON frames as it is generated, so the first sound reaches the listener
// long before the sentence is finished.
package cartesia

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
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
const ProviderName = "cartesia"

// DefaultModel is Sonic 3.6, which is only served under this name while it is in beta.
// Cartesia says it goes generally available later this month, at which point this becomes
// sonic-3.6 and sonic-preview goes back to meaning whatever is next.
const DefaultModel = "sonic-preview"

// DefaultVoiceID is Skylar, Cartesia's own default and one of the voices they recommend for
// agents, so the provider works without a voice having been picked.
const DefaultVoiceID = "db6b0ed5-d5d3-463d-ae85-518a07d3c2b4"

// DefaultSampleRate matches the other providers: the highest rate the raw PCM output offers
// without paying for bandwidth nobody hears.
const DefaultSampleRate = 24_000

// defaultBaseURL is the production endpoint.
const defaultBaseURL = "wss://api.cartesia.ai"

// apiVersion pins the request and response shapes. Cartesia dates its API rather than
// numbering it, and sends the version as a query parameter.
const apiVersion = "2026-08-14"

const (
	// reconnectDelay is how long to wait before replacing a socket that has closed.
	//
	// Cartesia hangs up on a TTS connection it has not been asked to say anything on for five
	// minutes, and a caller who spends that long listening or thinking is ordinary. Ping frames
	// do not count: they keep their Line sockets open but not these, so the only way to still
	// have a voice afterwards is to open another one.
	reconnectDelay = time.Second
	// maxCancelledIDs bounds recently interrupted context IDs remembered so late server
	// errors replying to cancel frames on already-finished contexts are ignored cleanly.
	maxCancelledIDs = 64
)

// supportedSampleRates are the rates the raw output format offers.
var supportedSampleRates = []int{8_000, 16_000, 22_050, 24_000, 44_100, 48_000}

// Options configures the provider. APIKey falls back to CARTESIA_API_KEY and VoiceID to
// CARTESIA_VOICE_ID.
type Options struct {
	APIKey string
	// VoiceID is the speaker used for utterances that do not name one of their own.
	VoiceID string
	Model   string
	// Language is a base ISO code such as "en". Empty lets the model infer it.
	Language string
	// SampleRate is the rate to synthesise at, one of supportedSampleRates.
	SampleRate int
	// BaseURL overrides the endpoint, for a proxy or a test server.
	BaseURL string
	// HandshakeTimeout bounds the initial connect.
	HandshakeTimeout time.Duration
	Logger           *slog.Logger

	// reconnect is how long to wait before replacing a socket that closed. Unexported
	// because it exists so a test need not wait out the real one.
	reconnect time.Duration
}

// generation asks for speech on a context. Model, voice and output format go on every
// frame because Cartesia requires them to agree across the whole context.
type generation struct {
	ContextID    string       `json:"context_id"`
	ModelID      string       `json:"model_id"`
	Transcript   string       `json:"transcript"`
	Voice        voice        `json:"voice"`
	OutputFormat outputFormat `json:"output_format"`
	Language     string       `json:"language,omitempty"`
	// Continue says more text is coming. The frame that leaves it out ends the context
	// and makes the server generate the tail immediately.
	Continue bool `json:"continue"`
	// MaxBufferDelayMs is how long the server may wait for more text before generating.
	// Zero means never: the agent already aggregates into sentences, and waiting again
	// on top of that is the mistake Cartesia's own buffering guide warns about.
	MaxBufferDelayMs int `json:"max_buffer_delay_ms"`
	// AddTimestamps asks Cartesia to emit word-level timing frames alongside audio.
	AddTimestamps bool `json:"add_timestamps,omitempty"`
}

type voice struct {
	ID string `json:"id"`
}

type outputFormat struct {
	Container  string `json:"container"`
	Encoding   string `json:"encoding"`
	SampleRate int    `json:"sample_rate"`
}

// cancellation stops a context generating anything further.
type cancellation struct {
	ContextID string `json:"context_id"`
	Cancel    bool   `json:"cancel"`
}

// serverMessage is a frame sent by Cartesia. One shape covers every type it sends, since
// only the type field decides which of the others carry anything.
type serverMessage struct {
	Type      string `json:"type"`
	ContextID string `json:"context_id"`
	// Data is base64-encoded PCM in the requested output format.
	Data           string          `json:"data"`
	Done           bool            `json:"done"`
	WordTimestamps *wordTimestamps `json:"word_timestamps"`
	// Title, Message and ErrorCode describe a failure.
	Title     string `json:"title"`
	Message   string `json:"message"`
	ErrorCode string `json:"error_code"`
}

// wordTimestamps is the word-level alignment Cartesia sends in timestamps frames, in seconds.
type wordTimestamps struct {
	Words []string  `json:"words"`
	Start []float64 `json:"start"`
	End   []float64 `json:"end"`
}

// The frame types Cartesia sends. Phoneme timestamps are not asked for and so are not listed.
const (
	typeChunk      = "chunk"
	typeTimestamps = "timestamps"
	typeDone       = "done"
	typeError      = "error"
	// typeFlushDone marks the end of one run of audio within a context. Nothing here asks
	// for a flush, but the server draws the boundary anyway at the end of an utterance.
	typeFlushDone = "flush_done"
)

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
	tracker *tts.Synthesis
	// voice is the speaker this context was opened with. Cartesia binds a context to one
	// voice, so it is remembered rather than read from the options on every frame.
	voice string
	conn  *websocket.Conn
	// announced closes once SynthesisStarted has been emitted so AudioChunk, WordTimings
	// and SynthesisComplete cannot overtake it on a concurrent response or disconnect.
	announced chan struct{}
	once      sync.Once
	state     utteranceState
}

func (u *utterance) announce() {
	if u.announced != nil {
		u.once.Do(func() { close(u.announced) })
	}
}

// waitAnnounced waits until SynthesisStarted has been emitted for this utterance.
func (u *utterance) waitAnnounced(done <-chan struct{}) {
	if u.announced == nil {
		return
	}
	select {
	case <-u.announced:
	case <-done:
	}
}

// waitAnnouncedWithin waits up to wait for SynthesisStarted to be emitted so Close does
// not deliver SynthesisComplete ahead of a racing Synthesize while remaining bounded when
// the consumer stopped draining Events.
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

// TTS is a streaming Cartesia text-to-speech session.
type TTS struct {
	// call is the context of the call that Start got. The goroutines of the session start
	// under it, also after a redial.
	call    context.Context
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *tts.Emitter

	conn     *websocket.Conn
	readDone chan struct{}
	// requestMu serialises Start, Synthesize, Interrupt and Close so barge-in cannot race
	// with a concurrent synthesis. Always acquired before writeMu and mu.
	requestMu sync.Mutex
	// writeMu serialises writes and dials: a websocket connection allows only one writer,
	// and serialising dials keeps background redial from racing with on-demand reconnect.
	// Always acquired before mu.
	writeMu sync.Mutex

	// done stops a reconnect that is waiting, so a socket is not reopened behind Close.
	done     chan struct{}
	doneOnce sync.Once
	// ctx is Start's, without its cancellation: a reconnect is traced under the session that
	// started the voice, and cancel aborts an in-flight dial when Close runs.
	ctx    context.Context
	cancel context.CancelFunc

	mu             sync.Mutex
	active         map[string]*utterance
	cancelled      map[string]struct{}
	cancelledOrder []string
	state          connState
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*TTS, error) {
	keys := keypool.FromEnv(options.APIKey, "CARTESIA_API_KEY").Pin()
	if keys.Len() == 0 {
		return nil, stack.Wrap(errors.New("cartesia: api key is required (set CARTESIA_API_KEY)"))
	}
	options.APIKey = keys.Peek()
	if options.VoiceID == "" {
		options.VoiceID = os.Getenv("CARTESIA_VOICE_ID")
	}
	if options.VoiceID == "" {
		options.VoiceID = DefaultVoiceID
	}
	voice, err := checkVoice(options.VoiceID)
	if err != nil {
		return nil, err
	}
	options.VoiceID = voice
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.SampleRate == 0 {
		options.SampleRate = DefaultSampleRate
	}
	if !slices.Contains(supportedSampleRates, options.SampleRate) {
		return nil, stack.Wrap(fmt.Errorf("cartesia: sample rate %d is not one of %v",
			options.SampleRate, supportedSampleRates))
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 15 * time.Second
	}
	if options.reconnect == 0 {
		options.reconnect = reconnectDelay
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &TTS{
		options:   options,
		keys:      keys,
		logger:    logger.With("provider", ProviderName, "model", options.Model),
		emitter:   tts.NewEmitter(64),
		active:    map[string]*utterance{},
		cancelled: map[string]struct{}{},
		done:      make(chan struct{}),
	}, nil
}

// Start dials the WebSocket. There is no handshake to wait for: the connection is ready
// for text as soon as it is open.
func (t *TTS) Start(ctx context.Context) error {
	t.requestMu.Lock()
	t.writeMu.Lock()

	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		t.writeMu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("cartesia: session closed"))
	}
	if t.state != connUnstarted {
		t.mu.Unlock()
		t.writeMu.Unlock()
		t.requestMu.Unlock()
		return stack.Wrap(errors.New("cartesia: already started"))
	}
	t.state = connConnecting
	session, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t.ctx = session
	t.cancel = cancel
	t.call = ctx
	t.mu.Unlock()

	dialCtx, cancelDial := context.WithCancel(ctx)
	stopSession := context.AfterFunc(session, cancelDial)
	err := t.dialLocked(dialCtx, connUnstarted)
	stopSession()
	cancelDial()
	if err != nil {
		t.mu.Lock()
		t.ctx = nil
		t.cancel = nil
		t.mu.Unlock()
		cancel()
		t.writeMu.Unlock()
		t.requestMu.Unlock()
		return err
	}

	t.mu.Lock()
	shutdown := t.state == connShutdown
	t.mu.Unlock()
	t.writeMu.Unlock()
	t.requestMu.Unlock()
	if shutdown {
		return stack.Wrap(errors.New("cartesia: session closed"))
	}

	t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
	return nil
}

// dialLocked opens a connection and starts reading it. Callers must hold writeMu so
// concurrent redials cannot race and leak a live socket.
//
// The read loop is handed the connection it owns rather than reading the field, so a loop
// left over from a socket that has been replaced cannot consume the new one's frames.
func (t *TTS) dialLocked(ctx context.Context, failState connState) error {
	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		return stack.Wrap(errors.New("cartesia: closed"))
	}
	if t.state == connConnected && t.conn != nil {
		t.mu.Unlock()
		return nil
	}
	t.state = connConnecting
	t.mu.Unlock()

	dialer := &websocket.Dialer{HandshakeTimeout: t.options.HandshakeTimeout}
	conn, response, _, err := t.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return t.url(), http.Header{"X-API-Key": []string{key}}
	})
	if err != nil {
		t.mu.Lock()
		if t.state == connConnecting {
			t.state = failState
		}
		t.mu.Unlock()
		if response != nil {
			return stack.Wrap(fmt.Errorf("cartesia: dial: %w (http %d)", err, response.StatusCode))
		}
		return stack.Wrap(fmt.Errorf("cartesia: dial: %w", err))
	}

	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		// Close arrived while dialing.
		_ = conn.Close()
		return stack.Wrap(errors.New("cartesia: closed"))
	}
	ended := make(chan struct{})
	t.conn = conn
	t.readDone = ended
	t.state = connConnected
	t.mu.Unlock()

	goroutine.Go(t.call, func() {
		defer close(ended)
		t.readLoop(conn)
	})
	return nil
}

// redial opens a replacement for a socket that has gone, so the next thing said does not
// wait on a handshake.
//
// One attempt is enough here. If it fails the connection is opened on demand by the next
// utterance instead, which costs that utterance a handshake but never leaves the agent
// mute, and retrying in here would be a second thing that has to know when to give up.
func (t *TTS) redial() {
	select {
	case <-t.done:
		return
	case <-time.After(t.options.reconnect):
	}

	t.writeMu.Lock()

	t.mu.Lock()
	if t.state != connDisconnected {
		t.mu.Unlock()
		t.writeMu.Unlock()
		return
	}
	t.mu.Unlock()

	if err := t.dialLocked(t.ctx, connDisconnected); err != nil {
		t.writeMu.Unlock()
		t.logger.Debug("could not reopen the voice, leaving it to the next utterance",
			"error", err)
		return
	}
	t.writeMu.Unlock()

	t.logger.Info("reopened the voice after an idle hang-up")
	t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
}

// Synthesize sends text upstream. Several requests sharing an ID stream one utterance, and
// the one with Final set ends the context so the tail of the audio is generated at once.
func (t *TTS) Synthesize(request tts.Request) error {
	t.requestMu.Lock()

	current, opened, err := t.utteranceFor(request)
	if err != nil {
		t.requestMu.Unlock()
		return err
	}

	// A final request with no text still has to go: an empty transcript that does not
	// continue is how a context is closed when the last words are already sent.
	var abandoned []*utterance
	var retErr error
	if request.Text != "" || request.Final {
		current.tracker.AddText(request.Text)
		message := generation{
			ContextID:  current.tracker.ID,
			ModelID:    t.options.Model,
			Transcript: request.Text,
			Voice:      voice{ID: current.voice},
			OutputFormat: outputFormat{
				Container:  "raw",
				Encoding:   "pcm_s16le",
				SampleRate: t.options.SampleRate,
			},
			Language:      language(request.Language, t.options.Language),
			Continue:      !request.Final,
			AddTimestamps: true,
		}
		abandoned, err = t.sendFor(current, opened, message)
		if err != nil {
			if opened {
				t.forget(current.tracker.ID, current)
				current.announce()
			}
			retErr = stack.Wrap(fmt.Errorf("cartesia: send text: %w", err))
		}
	}
	t.requestMu.Unlock()

	t.emitInterrupted(abandoned)
	if retErr != nil {
		return retErr
	}
	// Emit after releasing requestMu so Close cannot deadlock on requestMu if the
	// consumer stopped draining a full Events buffer.
	if opened {
		t.emitter.Send(tts.SynthesisStarted{
			SynthesisID: current.tracker.ID,
			Provider:    ProviderName,
			Model:       t.options.Model,
			Voice:       current.voice,
			At:          time.Now(),
		})
		current.announce()
	}
	return nil
}

// Interrupt cancels every context in flight, which stops the server generating and stops
// audio already on the wire from being forwarded.
func (t *TTS) Interrupt() error {
	t.requestMu.Lock()

	t.mu.Lock()
	interrupting := make([]*utterance, 0, len(t.active))
	for _, current := range t.active {
		if current.state != utteranceInterrupted {
			current.state = utteranceInterrupted
			t.markCancelledLocked(current.tracker.ID)
			interrupting = append(interrupting, current)
		}
	}
	t.mu.Unlock()

	var failures []error
	settled := make([]*utterance, 0, len(interrupting))
	for _, current := range interrupting {
		if err := t.cancelContext(current); err != nil {
			failures = append(failures, err)
		}
		t.mu.Lock()
		if t.active[current.tracker.ID] == current {
			delete(t.active, current.tracker.ID)
			settled = append(settled, current)
		}
		t.mu.Unlock()
	}
	t.requestMu.Unlock()

	for _, current := range settled {
		current.waitAnnounced(t.done)
		t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, true))
	}

	if len(failures) > 0 {
		return stack.Wrap(fmt.Errorf("cartesia: interrupt: %w", errors.Join(failures...)))
	}
	return nil
}

// Events returns audio and synthesis boundaries.
func (t *TTS) Events() <-chan tts.Event { return t.emitter.Events() }

// Close tears down the connection. Anything still in flight is reported as interrupted so
// no work goes unaccounted for.
func (t *TTS) Close() error {
	t.mu.Lock()
	if t.state == connShutdown {
		t.mu.Unlock()
		return nil
	}
	t.state = connShutdown
	cancel := t.cancel
	conn := t.conn
	t.conn = nil
	ended := t.readDone
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	// Stopped before the socket goes, so nothing reopens the connection behind this.
	t.doneOnce.Do(func() { close(t.done) })

	// Close the active socket before taking requestMu so any stuck WriteMessage under
	// requestMu unblocks immediately.
	if conn != nil {
		// Cartesia has no command for ending the session, so the close frame is the whole
		// goodbye. A server that does not answer it is not worth waiting on.
		deadline := time.Now().Add(closeSendWait)
		message := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
		if err := conn.WriteControl(websocket.CloseMessage, message, deadline); err != nil {
			t.logger.Debug("close frame not delivered", "error", err)
		}
		// Best effort during session teardown.
		_ = conn.Close()
	}

	// Cancellation and socket close above must happen before waiting on Start, Synthesize
	// or Interrupt that may be dialing or writing.
	t.requestMu.Lock()
	defer t.requestMu.Unlock()

	t.mu.Lock()
	if t.readDone != nil {
		ended = t.readDone
	}
	t.mu.Unlock()

	t.settleOutstandingWithin(closeSendWait)

	if ended != nil {
		select {
		case <-ended:
		case <-time.After(time.Second):
			t.logger.Debug("timed out waiting for reader to exit")
		}
	}

	t.emitter.Close()
	return nil
}

// Provider implements tts.TTS.
func (t *TTS) Provider() string { return ProviderName }

// Model implements tts.TTS.
func (t *TTS) Model() string { return t.options.Model }

// Voice is the voice id used for utterances that do not name one.
func (t *TTS) Voice() string { return t.options.VoiceID }

// Streaming reports true: the model generates from partial text.
func (t *TTS) Streaming() bool { return true }

// Performs reports false: Sonic reads a bracketed direction out as words.
func (t *TTS) Performs() bool { return false }

// Prompt reports nothing: there is no direction this voice would act.
func (t *TTS) Prompt() string { return "" }

// SampleRate is the rate the audio comes back at.
func (t *TTS) SampleRate() int { return t.options.SampleRate }

// Client exposes the underlying WebSocket so callers can use the API directly.
func (t *TTS) Client() *websocket.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conn
}

// url builds the endpoint. The API version is dated rather than numbered and is required.
func (t *TTS) url() string {
	return fmt.Sprintf("%s/tts/websocket?cartesia_version=%s",
		strings.TrimSuffix(t.options.BaseURL, "/"), apiVersion)
}

// utteranceFor returns the tracker for a request, reporting whether it had to be created.
func (t *TTS) utteranceFor(request tts.Request) (*utterance, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch t.state {
	case connShutdown:
		return nil, false, stack.Wrap(errors.New("cartesia: session closed"))
	case connUnstarted:
		return nil, false, stack.Wrap(errors.New("cartesia: not started"))
	}

	if request.ID != "" {
		if existing, ok := t.active[request.ID]; ok {
			// Cartesia binds a context to the voice it was opened with, so changing it
			// halfway would be one utterance said in two voices.
			if request.Voice != "" {
				voice, err := checkVoice(request.Voice)
				if err != nil {
					return nil, false, err
				}
				if voice != existing.voice {
					return nil, false, stack.Wrap(fmt.Errorf(
						"cartesia: utterance %s is being said in voice %s, not %s",
						request.ID, existing.voice, request.Voice))
				}
			}
			return existing, false, nil
		}
	}

	speaker := t.options.VoiceID
	if request.Voice != "" {
		var err error
		if speaker, err = checkVoice(request.Voice); err != nil {
			return nil, false, err
		}
	}
	current := &utterance{
		tracker:   tts.NewSynthesis(request.ID),
		voice:     speaker,
		announced: make(chan struct{}),
		state:     utteranceActive,
	}
	t.clearCancelledLocked(current.tracker.ID)
	t.active[current.tracker.ID] = current
	return current, true, nil
}

// ErrRefused marks a voice id that is not a Cartesia voice id: the caller's mistake, not the
// model's.
var ErrRefused = errors.New("cartesia: refused")

// marked marks err as mark and does not change its text. The caller receives the text with no
// prefix.
type marked struct{ err, mark error }

func (m marked) Error() string   { return m.err.Error() }
func (m marked) Unwrap() []error { return []error{m.err, m.mark} }

// checkVoice is the voice id in the spelling voiceid.Cartesia names, or a refusal when it is
// no Cartesia id. This body is no URL, but the id it names is the one voiceid.Cartesia has
// accepted, in its lower case form.
func checkVoice(voice string) (string, error) {
	canonical, err := voiceid.Cartesia(voice)
	if err != nil {
		return "", stack.Wrap(marked{err: err, mark: ErrRefused})
	}
	return canonical, nil
}

// sendFor writes a generation frame for current, redialing on a disconnected or broken
// socket. When a redial succeeds, sibling utterances bound to the failed socket are returned
// for the caller to settle after releasing writeMu and requestMu.
func (t *TTS) sendFor(current *utterance, opened bool, message any) ([]*utterance, error) {
	payload, err := json.Marshal(message)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	t.mu.Lock()
	conn, state := t.conn, t.state
	t.mu.Unlock()
	if state == connShutdown || state == connUnstarted {
		return nil, stack.Wrap(errors.New("not connected"))
	}
	var failedConn *websocket.Conn
	if state == connConnected && conn != nil {
		if err := conn.WriteMessage(websocket.TextMessage, payload); err == nil {
			t.mu.Lock()
			current.conn = conn
			t.mu.Unlock()
			return nil, nil
		}
		// Close the broken socket before replacing it so its read loop exits.
		_ = conn.Close()
		t.mu.Lock()
		if t.conn == conn && t.state != connShutdown {
			t.conn = nil
			t.state = connDisconnected
		}
		t.mu.Unlock()
		failedConn = conn
	}

	// The keepalive should mean the socket is still up, but a connection can be lost for
	// reasons no ping prevents, and the caller is mid-sentence. Redialling costs a
	// handshake once; not redialling costs the agent its voice for the rest of the call.
	t.logger.Debug("reconnecting to speak")
	if err := t.dialLocked(t.ctx, connDisconnected); err != nil {
		return nil, err
	}
	var abandoned []*utterance
	if failedConn != nil {
		abandoned = t.takeConn(failedConn, current)
	}

	t.mu.Lock()
	conn = t.conn
	t.mu.Unlock()
	if conn == nil {
		return abandoned, stack.Wrap(errors.New("not connected"))
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		// Rebind continuation onto the broken replacement socket (or forget an opening
		// utterance) before closing it so handleReadError settles a failed continuation
		// instead of leaving it orphaned with stale conn1.
		t.mu.Lock()
		if opened {
			if t.active[current.tracker.ID] == current {
				delete(t.active, current.tracker.ID)
			}
		} else {
			current.conn = conn
		}
		if t.conn == conn && t.state != connShutdown {
			t.conn = nil
			t.state = connDisconnected
		}
		t.mu.Unlock()
		_ = conn.Close()
		return abandoned, stack.Wrap(err)
	}
	t.mu.Lock()
	current.conn = conn
	t.mu.Unlock()
	return abandoned, nil
}

// cancelContext sends a cancel frame only if the socket owning current is still active.
// Never redials on barge-in: a context on a dead socket is already gone.
func (t *TTS) cancelContext(current *utterance) error {
	payload, err := json.Marshal(cancellation{ContextID: current.tracker.ID, Cancel: true})
	if err != nil {
		return stack.Wrap(err)
	}

	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	t.mu.Lock()
	target := current.conn
	conn, state := t.conn, t.state
	t.mu.Unlock()
	if state != connConnected || conn == nil || (target != nil && conn != target) {
		return nil
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		// Close the broken socket so its read loop reports the disconnect.
		_ = conn.Close()
		t.mu.Lock()
		if t.conn == conn && t.state != connShutdown {
			t.conn = nil
			t.state = connDisconnected
		}
		t.mu.Unlock()
		return stack.Wrap(err)
	}
	return nil
}

// readLoop translates server frames into events until the connection ends.
func (t *TTS) readLoop(conn *websocket.Conn) {
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.handleReadError(conn, err)
			return
		}

		var message serverMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			t.logger.Debug("undecodable frame", "error", err)
			continue
		}
		t.handleMessage(message)
	}
}

func (t *TTS) handleReadError(conn *websocket.Conn, err error) {
	// Serialize recovery with send so a failed write and its read loop cannot race on
	// connection state or utterance settlement. Release writeMu before emitting events so a
	// full Events buffer cannot block writers and deadlock Close.
	t.writeMu.Lock()

	t.mu.Lock()
	if t.state == connShutdown || (t.conn != nil && t.conn != conn) {
		t.mu.Unlock()
		t.writeMu.Unlock()
		// A socket that has already been replaced has nothing left to report: whatever
		// was in flight on it has moved to the connection that took its place.
		return
	}
	t.conn = nil
	t.state = connDisconnected
	t.mu.Unlock()

	// The connection is gone, so nothing in flight on it will ever finish on its own.
	abandoned := t.takeConn(conn, nil)
	// A socket that dropped without a close frame can still accept writes into nothing,
	// so it is closed to make the next send redial rather than speak to nobody. It is
	// closed before the loss is reported: the emitter is buffered, so a caller that
	// reacts to the report at once must not find the old socket still open.
	_ = conn.Close()
	t.writeMu.Unlock()

	t.emitInterrupted(abandoned)

	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		t.emitter.Send(tts.Disconnected{
			Provider: ProviderName,
			Model:    t.options.Model,
			Clean:    true,
			At:       time.Now(),
		})
		// A clean close mid-call is Cartesia's idle timeout, not the end of the
		// session: the agent still has a caller and will need a voice for them.
		goroutine.Go(t.call, t.redial)
		return
	}
	t.emitter.Send(tts.Error{
		Provider: ProviderName,
		Model:    t.options.Model,
		Err:      providerfailure.Wrap(err),
		Context:  "read",
		Fatal:    true,
	})
	goroutine.Go(t.call, t.redial)
}

func (t *TTS) handleMessage(message serverMessage) {
	switch message.Type {
	case typeChunk:
		t.handleAudio(message)

	case typeTimestamps:
		t.handleTimestamps(message)

	case typeDone:
		t.complete(message.ContextID)

	case typeError:
		if message.ContextID != "" && t.isCancelled(message.ContextID) {
			t.logger.Debug("ignoring server error for cancelled context",
				"context_id", message.ContextID, "error", failureOf(message))
			t.complete(message.ContextID)
			return
		}
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: message.ContextID,
			Err:         providerfailure.Wrap(errors.New(failureOf(message))),
			Context:     "server",
			Fatal:       false,
		})
		// An error ends the context, so the utterance it names will never finish on its
		// own and would otherwise be left in flight forever.
		t.complete(message.ContextID)

	case typeFlushDone:
		// The audio either side of a flush is one utterance here, and the done frame is
		// what settles it.

	default:
		t.logger.Debug("unhandled frame", "type", message.Type)
	}
}

func (t *TTS) handleAudio(message serverMessage) {
	raw, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: message.ContextID,
			Err:         providerfailure.Wrap(fmt.Errorf("decode audio: %w", err)),
			Context:     "audio",
		})
		return
	}

	current, ok := t.lookup(message.ContextID)
	if !ok {
		// The utterance was interrupted or already settled, so this audio is stale.
		return
	}
	current.waitAnnounced(t.done)
	t.emitter.Send(current.tracker.Chunk(audio.FromBytes(raw, t.options.SampleRate, 1)))
}

func (t *TTS) handleTimestamps(message serverMessage) {
	if message.WordTimestamps == nil {
		return
	}
	current, ok := t.lookup(message.ContextID)
	if !ok {
		return
	}
	ts := message.WordTimestamps
	n := min(len(ts.Words), len(ts.Start), len(ts.End))
	if n == 0 {
		return
	}
	words := make([]tts.WordTiming, 0, n)
	for i := range n {
		if w := strings.TrimSpace(ts.Words[i]); w != "" {
			words = append(words, tts.WordTiming{
				Word:    w,
				StartMs: ts.Start[i] * 1000,
				EndMs:   ts.End[i] * 1000,
			})
		}
	}
	if len(words) > 0 {
		current.waitAnnounced(t.done)
		t.emitter.Send(tts.WordTimings{SynthesisID: current.tracker.ID, Words: words})
	}
}

// complete settles an utterance and emits its summary. It is a no-op for one that has
// already been settled, so a late done frame after barge-in is harmless.
func (t *TTS) complete(id string) {
	t.mu.Lock()
	current, ok := t.active[id]
	delete(t.active, id)
	var interrupted bool
	if ok {
		interrupted = current.state == utteranceInterrupted
	}
	t.mu.Unlock()

	if !ok {
		return
	}
	current.waitAnnounced(t.done)
	t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, interrupted))
}

// forget removes an utterance from active when its initial send fails, only if the map
// still points at target.
func (t *TTS) forget(id string, target *utterance) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active[id] == target {
		delete(t.active, id)
	}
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

// takeConn removes utterances bound to conn (except exclude) without emitting events.
func (t *TTS) takeConn(conn *websocket.Conn, exclude *utterance) []*utterance {
	t.mu.Lock()
	defer t.mu.Unlock()

	var outstanding []*utterance
	for id, current := range t.active {
		if current == exclude || (conn != nil && current.conn != conn) {
			continue
		}
		delete(t.active, id)
		outstanding = append(outstanding, current)
	}
	return outstanding
}

func (t *TTS) emitInterrupted(outstanding []*utterance) {
	for _, current := range outstanding {
		current.waitAnnounced(t.done)
		t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, true))
	}
}

// lookup returns an utterance that is still accepting audio.
func (t *TTS) lookup(id string) (*utterance, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	current, ok := t.active[id]
	if !ok || current.state == utteranceInterrupted {
		return nil, false
	}
	return current, true
}

func (t *TTS) markCancelledLocked(id string) {
	if id == "" {
		return
	}
	if _, exists := t.cancelled[id]; exists {
		return
	}
	if len(t.cancelledOrder) >= maxCancelledIDs {
		delete(t.cancelled, t.cancelledOrder[0])
		copy(t.cancelledOrder, t.cancelledOrder[1:])
		t.cancelledOrder[len(t.cancelledOrder)-1] = id
	} else {
		t.cancelledOrder = append(t.cancelledOrder, id)
	}
	t.cancelled[id] = struct{}{}
}

func (t *TTS) clearCancelledLocked(id string) {
	if _, exists := t.cancelled[id]; !exists {
		return
	}
	delete(t.cancelled, id)
	t.cancelledOrder = slices.DeleteFunc(t.cancelledOrder, func(existing string) bool { return existing == id })
}

func (t *TTS) isCancelled(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if current, ok := t.active[id]; ok && current.state != utteranceInterrupted {
		return false
	}
	_, ok := t.cancelled[id]
	return ok
}

// language picks the code to synthesise in, preferring the one on the request.
func language(request, session string) string {
	if request != "" {
		return strings.ToLower(request)
	}
	return strings.ToLower(session)
}

// failureOf describes a failure frame in one line. Cartesia sends a short title and a
// longer message, and either may be missing.
func failureOf(message serverMessage) string {
	parts := make([]string, 0, 3)
	for _, part := range []string{message.Title, message.Message, message.ErrorCode} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "cartesia rejected the request"
	}
	return strings.Join(parts, ": ")
}
