// Package assemblyai implements the tts.TTS contract against AssemblyAI's streaming
// text-to-speech socket (assemblyai.com/docs/tts/api-reference/websocket-api).
//
// The session is configured by the query string and opened by a Begin frame, which Start
// waits for. Begin echoes the configuration the server applied, and that echo is checked
// rather than trusted, as the speech-to-text package does: a misspelt model would otherwise
// speak on whatever the default happens to be.
//
// There are no server-side contexts: one socket speaks one request at a time, in the order
// they were flushed. A Generate frame adds text and a Flush frame asks for everything given
// so far to be spoken, so an utterance is sent whole, as Generate frames then a Flush, and
// the oldest utterance still waiting for its FlushDone owns every Audio frame. The server
// numbers requests with a flush_id, but the number after a Cancel can skip, and their
// message-frames page says to read it from the next frame rather than compute it, so the
// order is trusted and the number is not.
//
// Without a Flush the server waits until it holds enough complete sentences, so the text of
// an utterance is gathered here and the voice reports itself as not streaming: the router
// then hands it a sentence at a time. Their limits page advises the same when text arrives
// over time: flush each sentence as it completes rather than wait for the whole reply.
//
// Barge-in is a Cancel frame. Audio and a FlushDone for what was cancelled can still arrive
// after it, up to the Cancelled frame that answers it, so everything between the two is
// dropped. The number on the frames cannot tell the two apart, so a Cancel left unanswered
// would drop everything after it too: one not answered within cancelWait ends the session
// as a provider failure.
//
// The server ends every session at Begin's expires_at with 3008, and closes one that heard
// nothing for a while with inactivity_timeout. Their error-handling page calls the first
// routine, and its example handler treats the second as nothing wrong, so neither is
// reported as a failure: what was in flight ends interrupted and the next utterance opens a
// new session. A new session the server then refuses is a failure. Text sent after
// expires_at is dropped in silence, so a socket is retired retireBefore ahead of it: the next
// utterance closes it, what it was still saying ends interrupted, and a new session opens at
// once. An idle session is renewed well before then, so one busy at its retirement is rare.
package assemblyai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "assemblyai"

// DefaultModel is AssemblyAI-TTS-1.1, the model that speaks all 25 languages.
const DefaultModel = "assemblyai-tts-1-1"

// DefaultURL is the US socket. There is no global host: the EU one is
// wss://tts.eu.assemblyai.com/v1/ws.
const DefaultURL = "wss://tts.us.assemblyai.com/v1/ws"

// Path is where the socket is served on either regional host.
const Path = "/v1/ws"

// DefaultSampleRate is the rate the model generates at. Any other rate is resampled on
// their side.
const DefaultSampleRate = 24_000

// apiKeyEnvVar holds the credentials when Options does not. It is the one the
// speech-to-text package reads, since it is the same account.
const apiKeyEnvVar = "ASSEMBLYAI_API_KEY"

// apiKeyHeader carries the key as it is, with no Bearer in front, as the speech-to-text
// socket takes it.
const apiKeyHeader = "Authorization"

// encoding is the only one a call can play: raw 16-bit little-endian PCM.
const encoding = "pcm_s16le"

// maxGenerateUnits is the most text one Generate frame may carry. A frame over it closes
// the session with 3006. The server counts Unicode code points, and UTF-16 code units are
// counted here, which is never fewer, so a piece is never over the server's count.
const maxGenerateUnits = 2_000

// defaultTextBuffer is how much text the server holds sent but not yet synthesized when
// Begin does not say: more closes the session with 3010 (assemblyai.com/docs/tts/limits,
// read 2026-12-24). A single utterance over it is refused before anything is sent. Sentences
// queued back to back are not added up here, so a burst of them is still bounded only by the
// server.
const defaultTextBuffer = 8_000

// keepAliveEvery reminds the server the session is still wanted. It hangs up after two
// minutes in which neither side sent a frame, and a caller who listens that long to a
// reply is ordinary.
const keepAliveEvery = 45 * time.Second

// reopenBefore is how long before Begin's expires_at an idle session is replaced. The server
// ends every session an hour after it opened, and their error-handling page says to open a
// replacement a little before expires_at so the next request has somewhere to go. A session
// is replaced only while nothing is being said on it, so the window is wide: one busy at
// every sentence boundary and keepalive tick for ten minutes is rare.
const reopenBefore = 10 * time.Minute

// retireBefore is how long before Begin's expires_at a socket takes no more text. expires_at
// is named to the second, and by a clock that is not this one, so a socket is not trusted up
// to it. A Final that finds the socket past this point closes it and opens a new one rather
// than wait for what it was still saying.
const retireBefore = 10 * time.Second

// renewBackoffFirst is how long a failed renewal holds off the next one. It doubles with each
// failure in a row, and a refusal that asks for a longer wait gets it.
const renewBackoffFirst = 15 * time.Second

// renewalHandshakeTimeout bounds the connect and the wait for Begin of a renewal, which runs
// while the socket it replaces is still healthy. A Final may be waiting on the turn behind it,
// so a slow dial gives up early and the Final goes out on the current socket. A reopen, which
// has no socket to fall back on, keeps HandshakeTimeout.
const renewalHandshakeTimeout = 2 * time.Second

// cancelWait is how long a Cancel may go unanswered. The server answers each one with a
// Cancelled frame, in the order they were sent, and until it does every frame is taken for
// the cancelled request's and dropped.
const cancelWait = 5 * time.Second

// closeSendWait bounds the write of the Terminate frame when Close runs.
const closeSendWait = 2 * time.Second

// Client frame types.
const (
	clientGenerate  = "Generate"
	clientFlush     = "Flush"
	clientCancel    = "Cancel"
	clientKeepAlive = "KeepAlive"
	clientTerminate = "Terminate"
)

// Server frame types.
const (
	eventBegin     = "Begin"
	eventAudio     = "Audio"
	eventFlushDone = "FlushDone"
	eventCancelled = "Cancelled"
	eventError     = "Error"
)

// The error_type values an Error frame says something about the key with. The text of
// the frame may change, so it is never matched.
const (
	errorUnauthorized      = "unauthorized"
	errorInsufficientFunds = "insufficient_funds"
	errorRateLimited       = "rate_limited"
)

// The error_type values of a routine end of session, which are not failures. They are
// matched on the type, since inactivity_timeout shares its close code 3006 with refused
// parameters.
const (
	errorSessionExpired = "session_expired"
	errorInactivity     = "inactivity_timeout"
)

// closeSessionExpired is the code the server closes with at expires_at, and only then.
const closeSessionExpired = 3008

// ErrRefused marks a setting or a request this model cannot take: a language it does not
// speak, a voice that is not shaped like one of AssemblyAI's, a sample rate the socket does
// not offer, or a text longer than the server holds. It is the caller's to change and says
// nothing about the model's health.
var ErrRefused = errors.New("assemblyai: refused")

// errReopen marks a new session the server would not open after the last one ended
// routinely, which Synthesize reports as a provider failure.
var errReopen = errors.New("assemblyai: could not reopen the session")

// ErrNothingToSay refuses an utterance whose text is empty or only spaces.
var ErrNothingToSay = errors.New("assemblyai: nothing to say")

// ErrInterrupted answers a Final a barge-in dropped before any of it was sent, while it waited
// for a socket to open or for the Final before it.
var ErrInterrupted = errors.New("assemblyai: interrupted before it was sent")

// languages maps the ISO codes the router speaks to the names the socket takes. A name it
// does not know closes the session with 3006, so nothing outside this map is ever sent
// (assemblyai.com/docs/tts/api-reference/websocket-api, read 2026-12-24).
var languages = map[string]string{
	"af":  "afrikaans",
	"ar":  "arabic",
	"ca":  "catalan",
	"da":  "danish",
	"de":  "german",
	"en":  "english",
	"es":  "spanish",
	"fi":  "finnish",
	"fr":  "french",
	"he":  "hebrew",
	"hi":  "hindi",
	"it":  "italian",
	"ja":  "japanese",
	"ko":  "korean",
	"nl":  "dutch",
	"no":  "norwegian",
	"nb":  "norwegian",
	"pt":  "portuguese",
	"ro":  "romanian",
	"ru":  "russian",
	"sv":  "swedish",
	"tr":  "turkish",
	"ur":  "urdu",
	"vi":  "vietnamese",
	"yue": "cantonese",
	"zh":  "chinese",
}

// sampleRates are the rates the socket offers.
var sampleRates = map[int]bool{8_000: true, 16_000: true, 22_050: true, 24_000: true, 44_100: true, 48_000: true}

// Options configures the provider. APIKey falls back to ASSEMBLYAI_API_KEY.
type Options struct {
	APIKey string
	Model  string
	// URL is the socket, DefaultURL unless an instance in another region names its own.
	URL string
	// VoiceID is a library slug such as aai-montgomery, or a voice of the account. Empty
	// speaks in the language's default voice.
	VoiceID string
	// Language is an ISO code such as "en" or "pt-BR". Empty speaks the voice's language,
	// or English without a voice, since the model does not detect it.
	Language string
	// SampleRate is one the socket offers. Zero means DefaultSampleRate.
	SampleRate int
	// HandshakeTimeout bounds the connect and the wait for the session to open.
	HandshakeTimeout time.Duration
	// CloseTimeout bounds how long Close waits for audio already asked for.
	CloseTimeout time.Duration
	Logger       *slog.Logger
}

// clientMessage is a frame sent upstream.
type clientMessage struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// serverMessage is a frame sent back. Every kind has a type and few share any other field,
// so one struct reads all of them.
type serverMessage struct {
	Type string `json:"type"`
	// ExpiresAt, Configuration and Limits are what Begin says about the session.
	ExpiresAt     int64                `json:"expires_at"`
	Configuration sessionConfiguration `json:"configuration"`
	Limits        sessionLimits        `json:"limits"`
	// Audio is base64 PCM in the encoding the session was opened with.
	Audio string `json:"audio"`
	// ErrorCode is also the code the socket closes with, Error the reason and ErrorType
	// what kind of failure it is.
	ErrorCode         int     `json:"error_code"`
	Error             string  `json:"error"`
	ErrorType         string  `json:"error_type"`
	RetryAfterSeconds float64 `json:"retry_after_seconds"`
}

// sessionConfiguration is the part of Begin's echo this package reads.
type sessionConfiguration struct {
	Model         string        `json:"model"`
	SampleRate    int           `json:"sample_rate"`
	Encoding      string        `json:"encoding"`
	VoiceID       string        `json:"voice_id"`
	UnknownParams []string      `json:"unknown_params"`
	Limits        sessionLimits `json:"limits"`
}

// sessionLimits is the part of Begin's limits this package reads. The docs show them under
// configuration and also name a limits object of Begin, so both are read.
type sessionLimits struct {
	TextMaxBufferChars int `json:"text_max_buffer_chars"`
}

// utterance is one synthesis, from its first text to its FlushDone.
type utterance struct {
	tracker *tts.Synthesis
	// text is what the caller has sent of it before the request with Final.
	text strings.Builder
	// announced closes once SynthesisStarted has been emitted, so neither its audio nor its
	// completion can overtake it.
	announced chan struct{}
}

func newUtterance(id string) *utterance {
	return &utterance{tracker: tts.NewSynthesis(id), announced: make(chan struct{})}
}

// waitAnnounced waits until SynthesisStarted has gone out or stop closes, and reports which.
func (u *utterance) waitAnnounced(stop <-chan struct{}) bool {
	select {
	case <-u.announced:
		return true
	default:
	}
	select {
	case <-u.announced:
		return true
	case <-stop:
		return false
	}
}

// connection is one socket and what the server told it.
type connection struct {
	conn *websocket.Conn
	key  string
	// expiresAt is when the server ends the session whatever is being said. It is zero when
	// Begin named no time, and such a session is never renewed ahead of time.
	expiresAt time.Time
	// voice is the voice the server speaks in, its language's default included.
	voice string
	// textLimit is the most text the server holds not yet synthesized, as Begin said it, or
	// zero when Begin did not say.
	textLimit int
	// readDone closes when the reader of this socket has stopped.
	readDone chan struct{}
	// cancels counts the Cancel frames sent and answered those the server has answered. Until
	// they match, every frame belongs to a cancelled request. Guarded by TTS.mu.
	cancels  int
	answered int
	// failed says the server sent an Error frame, so the close after it is not reported
	// again. Guarded by TTS.mu.
	failed bool
	// routine says the server ended the session for a reason that is not a failure, so the
	// close after it is not reported at all. Guarded by TTS.mu.
	routine bool
}

// cancelling reports whether a Cancel is still unanswered. The caller holds TTS.mu.
func (c *connection) cancelling() bool { return c.answered < c.cancels }

// TTS is one AssemblyAI streaming session.
type TTS struct {
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *tts.Emitter
	// keepAliveEvery is how often the keepalive runs, keepAliveEvery unless a test shortens it.
	keepAliveEvery time.Duration
	// cancelWait is how long a Cancel may go unanswered, cancelWait unless a test shortens it.
	cancelWait time.Duration
	// turnWaiting counts the callers waiting in takeTurn, so a test can tell when a Final is
	// queued behind the turn.
	turnWaiting atomic.Int32

	// call is the context Start got: the goroutines of the session run under it, also
	// after the session is replaced.
	call context.Context
	// ctx is Start's without its cancellation, so a replacement socket is dialed under the
	// session that opened the voice, and cancel aborts that dial when Close runs.
	ctx    context.Context
	cancel context.CancelFunc

	// done stops the keepalive and every wait when the session ends.
	done     chan struct{}
	doneOnce sync.Once

	// turn is held by Start, by each Final and by each renewal, so utterances are sent in the
	// order they were finished, also while one waits for a socket, and one socket is opened at
	// a time. It is a one-slot channel rather than a mutex so a Final waiting for it gives up
	// when a barge-in drops it. Interrupt and Close never take it, so neither waits on a dial.
	turn chan struct{}
	// sendMu serialises writes, since a websocket connection allows one writer, together with
	// what each write goes with: an utterance is queued and its frames written, or a Cancel
	// counted and written, with nothing in between, so the queue always matches what the
	// server was sent. It is never held across a dial. Always acquired before mu.
	sendMu sync.Mutex

	mu      sync.Mutex
	current *connection
	// gathering holds the utterances whose Final has not come yet.
	gathering map[string]*utterance
	// queue holds the flushed utterances in the order they were flushed. The head owns
	// every Audio frame until its FlushDone.
	queue []*utterance
	// unsettled holds the utterances that emitted SynthesisStarted, or are committed to, and
	// have not been settled, in the order they started. Whoever takes one out settles it, so
	// each is settled once, and one that never started is owed nothing.
	unsettled []*utterance
	// epoch closes when Interrupt runs, and a new one takes its place. A Final that finds the
	// epoch it came in under closed was dropped by a barge-in.
	epoch    chan struct{}
	started  bool
	shutdown bool
	// expired says the last socket ended routinely, so the next utterance opens a new one.
	expired bool
	// voice is the voice the last socket spoke in, kept while no socket is open.
	voice string
	// textLimit is the most text the last socket's Begin said the server holds, kept while no
	// socket is open, or zero when no Begin said.
	textLimit int

	// renewNotBefore is when the next renewal may be tried after one failed, and renewBackoff
	// how long the last failure held it off. Guarded by the turn.
	renewNotBefore time.Time
	renewBackoff   time.Duration
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*TTS, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar).Pin()
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: api key is required (set %s)", apiKeyEnvVar))
	}
	options.APIKey = keys.Peek()
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.URL == "" {
		options.URL = DefaultURL
	}
	if !strings.HasPrefix(options.URL, "ws://") && !strings.HasPrefix(options.URL, "wss://") {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: url must be ws:// or wss://, got %s", options.URL))
	}
	if options.SampleRate == 0 {
		options.SampleRate = DefaultSampleRate
	}
	if !sampleRates[options.SampleRate] {
		return nil, stack.Wrap(fmt.Errorf("%w: sample rate %d is not offered", ErrRefused, options.SampleRate))
	}
	if !voiceShaped(options.VoiceID) {
		return nil, stack.Wrap(fmt.Errorf("%w: voice %q is not an AssemblyAI voice id", ErrRefused, options.VoiceID))
	}
	if options.Language != "" {
		if _, ok := languageName(options.Language); !ok {
			return nil, stack.Wrap(fmt.Errorf("%w: language %q is not spoken by %s",
				ErrRefused, options.Language, options.Model))
		}
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 10 * time.Second
	}
	if options.CloseTimeout == 0 {
		options.CloseTimeout = 5 * time.Second
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &TTS{
		options:        options,
		keys:           keys,
		logger:         logger.With("provider", ProviderName, "model", options.Model),
		emitter:        tts.NewEmitter(64),
		keepAliveEvery: keepAliveEvery,
		cancelWait:     cancelWait,
		done:           make(chan struct{}),
		turn:           make(chan struct{}, 1),
		epoch:          make(chan struct{}),
		gathering:      map[string]*utterance{},
	}, nil
}

// voiceUUID is a voice id in UUID form, which the socket takes in any case.
var voiceUUID = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

// voiceShaped reports whether a voice could be one of AssemblyAI's. A slug is lowercase: the
// live socket refused a mixed-case id with 3006 "voice slugs use lowercase letters only" on
// 2026-12-24. Refusing it here keeps an ElevenLabs- or Inworld-style id, which has capitals,
// from counting as this model failing to start. Another vendor's voice that is all lowercase
// or a UUID, such as Cartesia's, passes this check and still fails at Start.
func voiceShaped(voice string) bool {
	return voice == strings.ToLower(voice) || voiceUUID.MatchString(voice)
}

// languageName is the socket's name for an ISO code, its region ignored.
func languageName(code string) (string, bool) {
	base, _, _ := strings.Cut(strings.ToLower(code), "-")
	base, _, _ = strings.Cut(base, "_")
	name, ok := languages[base]
	return name, ok
}

// Start dials the socket and waits for the server to open the session.
func (t *TTS) Start(ctx context.Context) error {
	// The turn is held across the dial, so a Final waits for the session to open rather than
	// finding it unopened. sendMu is not, so an Interrupt or a Close does not wait on it.
	t.turn <- struct{}{}

	t.mu.Lock()
	if t.shutdown {
		t.mu.Unlock()
		<-t.turn
		return stack.Wrap(errors.New("assemblyai: session closed"))
	}
	if t.started {
		t.mu.Unlock()
		<-t.turn
		return stack.Wrap(errors.New("assemblyai: already started"))
	}
	t.started = true
	session, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t.call = ctx
	t.ctx = session
	t.cancel = cancel
	t.mu.Unlock()

	// Close cancels session, which has to abort a dial still in progress as well.
	dialCtx, cancelDial := context.WithCancel(ctx)
	stopSession := context.AfterFunc(session, cancelDial)
	opened, err := t.dial(dialCtx, t.options.HandshakeTimeout)
	stopSession()
	cancelDial()
	if err != nil {
		t.mu.Lock()
		if !t.shutdown {
			t.started = false
		}
		t.mu.Unlock()
		cancel()
		<-t.turn
		return err
	}

	published := t.publish(opened, nil)
	// Given back before the event goes out, so a Final does not wait behind a consumer that
	// stopped draining.
	<-t.turn
	if !published {
		return stack.Wrap(errors.New("assemblyai: session closed"))
	}
	t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
	goroutine.Go(ctx, t.keepAlive)
	return nil
}

// publish makes a socket the session's own and starts reading it, unless Close ran first or
// needed, checked under mu, says it is no longer wanted. The caller holds the turn.
func (t *TTS) publish(opened *connection, needed func() bool) bool {
	t.mu.Lock()
	if t.shutdown || (needed != nil && !needed()) {
		t.mu.Unlock()
		// Best effort: Close ran, or the session changed, while the socket was being opened.
		_ = opened.conn.Close()
		return false
	}
	previous := t.current
	t.current = opened
	t.expired = false
	// A new socket starts its renewals afresh.
	t.renewNotBefore, t.renewBackoff = time.Time{}, 0
	if opened.voice != "" {
		t.voice = opened.voice
	}
	t.textLimit = opened.textLimit
	t.mu.Unlock()

	if previous != nil {
		// Best effort: the socket is being replaced while nothing is in flight on it.
		_ = previous.conn.Close()
	}
	goroutine.Go(t.call, func() {
		defer close(opened.readDone)
		t.readLoop(opened)
	})
	return true
}

// Synthesize gathers an utterance's text and, on the request with Final, sends it and asks
// for it to be spoken.
func (t *TTS) Synthesize(request tts.Request) error {
	if request.Voice != "" && request.Voice != t.options.VoiceID {
		return stack.Wrap(fmt.Errorf(
			"assemblyai: the connection is bound to voice %q, open a new session for %q",
			t.options.VoiceID, request.Voice))
	}
	if !request.Final {
		current, opened, err := t.gather(request)
		if err == nil && opened {
			t.announce(current)
		}
		return err
	}

	// The epoch is taken before the turn, so a barge-in while this Final waits for the one
	// before it drops this one too.
	t.mu.Lock()
	epoch := t.epoch
	t.mu.Unlock()
	if err := t.takeTurn(epoch); err != nil {
		return err
	}
	current, opened, err := t.gather(request)
	if err != nil {
		<-t.turn
		return err
	}
	// The text goes out as the caller gave it, the spaces around it included, so what is
	// counted is what the caller was billed for and what the server was sent.
	text := current.text.String()
	blank := strings.TrimSpace(text) == ""
	var abandoned []*utterance
	switch {
	case !blank:
		abandoned, err = t.speak(epoch, current, text, opened)
	case opened:
		err = stack.Wrap(ErrNothingToSay)
	}
	// Every event goes out after the turn is given back, so a consumer that stopped draining
	// holds up no other Final.
	<-t.turn

	for _, left := range abandoned {
		t.settle(left, true)
	}
	if err != nil {
		if errors.Is(err, errReopen) {
			t.emitter.Send(tts.Error{
				Provider:    ProviderName,
				Model:       t.options.Model,
				SynthesisID: current.tracker.ID,
				Err:         providerfailure.Wrap(err),
				Context:     "reconnect",
				Fatal:       true,
			})
		}
		// Owed a completion only if its deltas announced it.
		t.settle(current, true)
		return err
	}
	if blank {
		// The deltas before announced the utterance, so it is owed its completion.
		t.settle(current, false)
	} else if opened {
		t.announce(current)
	}
	return nil
}

// takeTurn waits for the turn, unless the epoch closes or the session ends first. A nil epoch
// is never interrupted.
func (t *TTS) takeTurn(epoch <-chan struct{}) error {
	t.turnWaiting.Add(1)
	defer t.turnWaiting.Add(-1)
	select {
	case t.turn <- struct{}{}:
		// Why: select picks at random among ready cases, so the turn can be won after the
		// barge-in that dropped this Final, and nothing may be dialed or retired for it.
		if interrupted(epoch) {
			<-t.turn
			return stack.Wrap(ErrInterrupted)
		}
		return nil
	case <-epoch:
		return stack.Wrap(ErrInterrupted)
	case <-t.done:
		return stack.Wrap(errors.New("assemblyai: session closed"))
	}
}

// interrupted reports whether a barge-in ended the epoch.
func interrupted(epoch <-chan struct{}) bool {
	select {
	case <-epoch:
		return true
	default:
		return false
	}
}

// gather finds or opens the utterance a request belongs to and adds its text. One opened by a
// delta is announced on its way out, so it is owed a completion from here on.
func (t *TTS) gather(request tts.Request) (*utterance, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.shutdown {
		return nil, false, stack.Wrap(errors.New("assemblyai: session closed"))
	}
	if !t.started {
		return nil, false, stack.Wrap(errors.New("assemblyai: not started"))
	}
	if t.current == nil && !t.expired {
		return nil, false, stack.Wrap(errors.New("assemblyai: not connected"))
	}
	// A partial with no id could not be matched to its continuation, so it is a caller
	// error rather than something to drop in silence.
	if !request.Final && request.ID == "" {
		return nil, false, stack.Wrap(errors.New("assemblyai: a partial request needs an id"))
	}

	current, ok := t.gathering[request.ID]
	opened := !ok || request.ID == ""
	if opened {
		current = newUtterance(request.ID)
		if !request.Final {
			t.unsettled = append(t.unsettled, current)
		}
	}
	current.text.WriteString(request.Text)
	if request.Final {
		delete(t.gathering, request.ID)
	} else {
		t.gathering[current.tracker.ID] = current
	}
	return current, opened, nil
}

// speak sends an utterance's text and the Flush that has it spoken, on a new socket when the
// last one ended or is due to. The caller holds the turn. What a retired socket was still
// saying is returned, for the caller to settle once it has given the turn back.
func (t *TTS) speak(epoch <-chan struct{}, current *utterance, text string, opened bool) ([]*utterance, error) {
	if err := t.admit(text); err != nil {
		return nil, err
	}
	abandoned := t.retireIfDue()
	if err := t.replace(epoch, true); err != nil {
		return abandoned, err
	}

	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	t.mu.Lock()
	// Checked under the lock Interrupt bumps the epoch under, with sendMu held as Interrupt
	// holds it, so a barge-in lands either before this check or after the Flush.
	if interrupted(epoch) {
		t.mu.Unlock()
		return abandoned, stack.Wrap(ErrInterrupted)
	}
	// Close sets shutdown under mu before it waits for sendMu, so an utterance committed past
	// this point is one Close sees in the queue.
	if t.shutdown {
		t.mu.Unlock()
		return abandoned, stack.Wrap(errors.New("assemblyai: session closed"))
	}
	target := t.current
	if target == nil {
		t.mu.Unlock()
		return abandoned, stack.Wrap(errors.New("assemblyai: not connected"))
	}
	// Queued before the frames go, since its first audio can come back before the write
	// returns, and committed to start, since whoever settles it from here waits for that.
	t.queue = append(t.queue, current)
	if opened {
		t.unsettled = append(t.unsettled, current)
	}
	t.mu.Unlock()
	current.tracker.AddText(text)

	frames := make([]clientMessage, 0, 2)
	for _, piece := range split(text, maxGenerateUnits) {
		frames = append(frames, clientMessage{Type: clientGenerate, Text: piece})
	}
	frames = append(frames, clientMessage{Type: clientFlush})
	if err := t.write(target, frames...); err != nil {
		// A reader that saw the socket die has settled the utterance already, and it is then
		// announced as sent. Otherwise it is taken back, since the server will never speak it.
		t.mu.Lock()
		queued := remove(&t.queue, current)
		if queued && opened {
			remove(&t.unsettled, current)
		}
		t.mu.Unlock()
		if queued {
			return abandoned, stack.Wrap(fmt.Errorf("assemblyai: send text: %w", err))
		}
	}
	return abandoned, nil
}

// remove takes an utterance out of a list, reporting whether it was there.
func remove(list *[]*utterance, target *utterance) bool {
	i := slices.Index(*list, target)
	if i < 0 {
		return false
	}
	*list = slices.Delete(*list, i, i+1)
	return true
}

// admit refuses a text longer than the server holds not yet synthesized, which would close
// the session with 3010 for every utterance on it. It is the caller's to split. While no
// socket is open, the limit is the last Begin's, as the next session is opened the same way.
func (t *TTS) admit(text string) error {
	t.mu.Lock()
	limit := defaultTextBuffer
	if t.textLimit > 0 {
		limit = t.textLimit
	}
	t.mu.Unlock()
	if characters := utf8.RuneCountInString(text); characters > limit {
		return stack.Wrap(fmt.Errorf("%w: a text of %d characters is over the %d the server holds",
			ErrRefused, characters, limit))
	}
	return nil
}

// closed reports whether Close has run.
func (t *TTS) closed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.shutdown
}

// idleLocked reports whether nothing is being said on a socket. The caller holds mu.
func (t *TTS) idleLocked(target *connection) bool {
	return len(t.queue) == 0 && !target.cancelling()
}

// retireIfDue closes a socket past its retirement, since the server drops in silence whatever
// text it is sent after expires_at. The end is routine: what the socket was still saying is
// returned, to be settled as interrupted, and replace opens the next session at once. The
// caller holds the turn.
func (t *TTS) retireIfDue() []*utterance {
	t.mu.Lock()
	target := t.current
	if target == nil || !due(target, retireBefore) {
		t.mu.Unlock()
		return nil
	}
	// Detached before the close, so its reader leaves the session alone.
	t.current = nil
	t.expired = true
	abandoned := t.queue
	t.queue = nil
	t.mu.Unlock()
	// Best effort: the server is about to take nothing more on it.
	_ = target.conn.Close()
	t.logger.Info("retired the voice's session before it expired")
	return abandoned
}

// replace opens a new session when the last one ended routinely and mayReopen, or when the
// socket is idle and due a renewal. A renewal that fails keeps the socket, which takes text
// until its retirement, and is not tried again until its backoff runs out. A reopen that fails
// is reported once, as fatal. A dial a barge-in made moot is abandoned and answers
// ErrInterrupted. The caller holds the turn.
func (t *TTS) replace(epoch <-chan struct{}, mayReopen bool) error {
	t.mu.Lock()
	current := t.current
	reopen := mayReopen && current == nil && t.expired && !t.shutdown
	renew := current != nil && t.idleLocked(current) && due(current, reopenBefore) &&
		!time.Now().Before(t.renewNotBefore)
	session := t.ctx
	t.mu.Unlock()
	if !reopen && !renew {
		return nil
	}

	timeout := t.options.HandshakeTimeout
	if !reopen {
		timeout = min(timeout, renewalHandshakeTimeout)
	}
	opened, err := t.dialUnless(session, epoch, timeout)
	switch {
	case err == nil:
	case interrupted(epoch):
		return stack.Wrap(ErrInterrupted)
	case session.Err() != nil:
		return stack.Wrap(errors.New("assemblyai: session closed"))
	case reopen:
		// Reported once, as fatal: the session is no longer one to reopen, so a later
		// utterance is refused as not connected rather than dialed and reported again.
		t.mu.Lock()
		if t.current == nil {
			t.expired = false
		}
		t.mu.Unlock()
		return stack.Wrap(fmt.Errorf("%w: %w", errReopen, err))
	default:
		wait, backoff := renewalWait(t.renewBackoff, retryAfter(err))
		t.renewNotBefore, t.renewBackoff = time.Now().Add(wait), backoff
		t.logger.Warn("could not renew the expiring voice, speaking on the current session",
			"error", err, "retry_in", wait)
		return nil
	}
	published := t.publish(opened, func() bool {
		return (t.current == nil && t.expired) || (renew && t.current == current && t.idleLocked(current))
	})
	if !published {
		if t.closed() {
			return stack.Wrap(errors.New("assemblyai: session closed"))
		}
		return nil
	}
	t.logger.Info("opened a new session for the voice", "renewal", renew)
	return nil
}

// dialUnless dials under the session within timeout, and gives up when the epoch closes.
func (t *TTS) dialUnless(session context.Context, epoch <-chan struct{}, timeout time.Duration) (*connection, error) {
	ctx, cancel := context.WithCancel(session)
	defer cancel()
	goroutine.Go(ctx, func() {
		select {
		case <-epoch:
			cancel()
		case <-ctx.Done():
		}
	})
	return t.dial(ctx, timeout)
}

// renewalWait is how long a failed renewal holds off the next one: a backoff that starts at
// renewBackoffFirst and doubles from previous, or what the refusal asked for when that is
// longer, since their docs say to wait at least retry_after_seconds. It also returns the
// backoff the next failure doubles.
func renewalWait(previous, retryAfter time.Duration) (wait, backoff time.Duration) {
	backoff = renewBackoffFirst
	if previous > 0 {
		backoff = previous * 2
	}
	return max(backoff, retryAfter), backoff
}

// retryAfter is the wait a refusal asked for, or zero.
func retryAfter(err error) time.Duration {
	var refused refusal
	if errors.As(err, &refused) && refused.message.RetryAfterSeconds > 0 {
		return time.Duration(refused.message.RetryAfterSeconds * float64(time.Second))
	}
	return 0
}

// due reports whether a socket is within before of its expires_at. One whose Begin named no
// expires_at is never due.
func due(target *connection, before time.Duration) bool {
	return !target.expiresAt.IsZero() && time.Until(target.expiresAt) <= before
}

// announce emits SynthesisStarted, outside every lock, so Close cannot deadlock on a consumer
// that stopped draining.
func (t *TTS) announce(current *utterance) {
	t.emitter.Send(tts.SynthesisStarted{
		SynthesisID: current.tracker.ID,
		Provider:    ProviderName,
		Model:       t.options.Model,
		Voice:       t.Voice(),
		At:          time.Now(),
	})
	close(current.announced)
}

// settle emits an utterance's SynthesisComplete, after its SynthesisStarted, if it started
// and nobody has settled it yet.
func (t *TTS) settle(current *utterance, interrupted bool) {
	t.mu.Lock()
	// Why: a Final that Close cut short would otherwise race Close's sweep, and its completion
	// could land after Disconnected or be dropped. Close settles it as interrupted, in order.
	if interrupted && t.shutdown {
		t.mu.Unlock()
		return
	}
	owed := remove(&t.unsettled, current)
	t.mu.Unlock()
	if owed {
		current.waitAnnounced(t.done)
		t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, interrupted))
	}
}

// Interrupt drops what is being said, and every Final not yet sent. The server is asked to
// Cancel only when it was given something to say, since every Cancel is answered and the
// answer is waited for.
func (t *TTS) Interrupt() error {
	t.sendMu.Lock()

	t.mu.Lock()
	if t.shutdown || !t.started {
		t.mu.Unlock()
		t.sendMu.Unlock()
		return nil
	}
	close(t.epoch)
	t.epoch = make(chan struct{})
	target := t.current
	cancel := target != nil && len(t.queue) > 0
	sent := 0
	if cancel {
		target.cancels++
		sent = target.cancels
	}
	t.queue = nil
	clear(t.gathering)
	abandoned := t.unsettled
	t.unsettled = nil
	t.mu.Unlock()

	var err error
	if cancel {
		err = t.write(target, clientMessage{Type: clientCancel})
		if err == nil {
			time.AfterFunc(t.cancelWait, func() { t.cancelUnanswered(target, sent) })
		} else {
			// A socket the server is ending, or that was retired, has nothing left to cancel.
			t.mu.Lock()
			ending := target.routine || t.current != target
			t.mu.Unlock()
			// Why: the server never heard the Cancel, so it goes on speaking what was
			// cancelled and every frame is dropped waiting for a Cancelled that never comes.
			// Closed, the reader ends the session and reports it unless it was ending anyway.
			_ = target.conn.Close()
			if ending {
				err = nil
			}
		}
	}
	t.sendMu.Unlock()

	for _, current := range abandoned {
		current.waitAnnounced(t.done)
		t.emitter.Send(current.tracker.Complete(ProviderName, t.options.Model, true))
	}
	if err != nil {
		return stack.Wrap(fmt.Errorf("assemblyai: cancel: %w", err))
	}
	return nil
}

// cancelUnanswered ends a session whose server has not answered the sent-th Cancel, since
// until it does every frame is dropped and the voice would be mute for the rest of the call.
func (t *TTS) cancelUnanswered(source *connection, sent int) {
	t.mu.Lock()
	if t.shutdown || t.current != source || source.failed || source.routine || source.answered >= sent {
		t.mu.Unlock()
		return
	}
	// Set before the close, so the reader that sees it does not report it again.
	source.failed = true
	t.mu.Unlock()

	// Closed before the report, so nothing more is heard on it while a consumer that stopped
	// draining holds the report up. Best effort: the reader settles what was in flight when
	// it sees the socket close.
	_ = source.conn.Close()
	t.emitter.Send(tts.Error{
		Provider: ProviderName,
		Model:    t.options.Model,
		Err:      providerfailure.Wrap(fmt.Errorf("assemblyai: a Cancel went unanswered for %s", t.cancelWait)),
		Context:  "cancel",
		Fatal:    true,
	})
}

// Events returns audio and synthesis boundaries.
func (t *TTS) Events() <-chan tts.Event { return t.emitter.Events() }

// Close asks the server to finish what it was given, then tears down the connection.
func (t *TTS) Close() error {
	t.mu.Lock()
	if t.shutdown {
		t.mu.Unlock()
		return nil
	}
	t.shutdown = true
	cancel := t.cancel
	active := t.current
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	t.doneOnce.Do(func() { close(t.done) })
	// A write stuck under sendMu is unblocked before sendMu is waited for. Only the raw
	// connection's deadline reaches a write already in progress.
	if active != nil {
		if raw := active.conn.UnderlyingConn(); raw != nil {
			_ = raw.SetWriteDeadline(time.Now())
		}
	}

	t.sendMu.Lock()
	defer t.sendMu.Unlock()

	t.mu.Lock()
	target := t.current
	pending := len(t.queue)
	t.mu.Unlock()

	sendWait := min(t.options.CloseTimeout, closeSendWait)
	if target != nil {
		// The websocket sets the raw deadline from its own on every write, so its own is the
		// one that bounds the Terminate. Set under sendMu, as every write is made.
		_ = target.conn.SetWriteDeadline(time.Now().Add(sendWait))
		// A dead connection must not stop teardown, so this is best effort.
		if err := t.write(target, clientMessage{Type: clientTerminate}); err != nil {
			t.logger.Debug("terminate frame not delivered", "error", err)
		} else if pending > 0 {
			// The server speaks what it was given, answers with Termination, then closes.
			select {
			case <-target.readDone:
			case <-time.After(t.options.CloseTimeout):
				t.logger.Debug("timed out waiting for audio in flight")
			}
		}
		t.mu.Lock()
		if t.current == target {
			t.current = nil
		}
		t.mu.Unlock()
		// Best effort during session teardown.
		_ = target.conn.Close()

		select {
		case <-target.readDone:
		case <-time.After(t.options.CloseTimeout):
			t.logger.Debug("timed out waiting for reader to exit")
		}
	}

	// Whatever started and was never finished is still work the caller asked for, so it is
	// settled as interrupted rather than left unaccounted for. That includes one whose deltas
	// started it and whose Final still waits for a socket, since the events end before its
	// Synthesize returns. One that never started is owed nothing.
	ctx, stop := context.WithTimeout(context.Background(), sendWait)
	defer stop()
	t.mu.Lock()
	unsettled := t.unsettled
	t.unsettled, t.queue = nil, nil
	clear(t.gathering)
	t.mu.Unlock()
	for _, current := range unsettled {
		if !current.waitAnnounced(ctx.Done()) {
			t.logger.Debug("skipped unannounced utterance on close", "synthesis_id", current.tracker.ID)
			continue
		}
		deadline, _ := ctx.Deadline()
		_ = t.emitter.SendWithin(current.tracker.Complete(ProviderName, t.options.Model, true), time.Until(deadline))
	}

	_ = t.emitter.SendWithin(tts.Disconnected{
		Provider: ProviderName,
		Model:    t.options.Model,
		Clean:    true,
		At:       time.Now(),
	}, sendWait)
	t.emitter.Close()
	return nil
}

// Provider implements tts.TTS.
func (t *TTS) Provider() string { return ProviderName }

// Model implements tts.TTS.
func (t *TTS) Model() string { return t.options.Model }

// Voice is the voice the server speaks in, which Begin names even when none was asked
// for. Before the session opens it is the voice asked for.
func (t *TTS) Voice() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current != nil && t.current.voice != "" {
		return t.current.voice
	}
	if t.voice != "" {
		return t.voice
	}
	return t.options.VoiceID
}

// Streaming reports false: the server waits for a Flush before it speaks a short sentence,
// so the router hands it one sentence at a time rather than a whole reply, which is how
// their limits page advises flushing text that arrives over time.
func (t *TTS) Streaming() bool { return false }

// Performs reports false: a bracketed direction would be read out.
func (t *TTS) Performs() bool { return false }

// Prompt is empty: the voice needs nothing said about it.
func (t *TTS) Prompt() string { return "" }

// SampleRate is the rate the audio comes back at.
func (t *TTS) SampleRate() int { return t.options.SampleRate }

// Client exposes the underlying WebSocket so callers can use the socket directly.
func (t *TTS) Client() *websocket.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil {
		return nil
	}
	return t.current.conn
}

// endpoint is the socket with the session's configuration in its query string.
func (t *TTS) endpoint() string {
	query := url.Values{}
	query.Set("model_id", t.options.Model)
	query.Set("sample_rate", strconv.Itoa(t.options.SampleRate))
	query.Set("encoding", encoding)
	// Word timings arrive after the utterance has settled and nothing here reads them.
	query.Set("word_boundaries", "false")
	if t.options.VoiceID != "" {
		query.Set("voice_id", t.options.VoiceID)
	}
	if name, ok := languageName(t.options.Language); ok {
		query.Set("language", name)
	}
	separator := "?"
	if strings.Contains(t.options.URL, "?") {
		separator = "&"
	}
	return t.options.URL + separator + query.Encode()
}

// dial opens a socket and waits for the server to open the session on it, each within timeout.
func (t *TTS) dial(ctx context.Context, timeout time.Duration) (*connection, error) {
	dialer := &websocket.Dialer{HandshakeTimeout: timeout}
	conn, response, key, err := t.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return t.endpoint(), http.Header{apiKeyHeader: []string{key}}
	})
	if err != nil {
		if response != nil {
			return nil, stack.Wrap(fmt.Errorf("assemblyai: dial: %w (http %d)", err, response.StatusCode))
		}
		return nil, stack.Wrap(fmt.Errorf("assemblyai: dial: %w", err))
	}

	opened, err := t.handshake(ctx, conn, key, timeout)
	if err != nil {
		// Best effort: the session never opened.
		_ = conn.Close()
		return nil, err
	}
	return opened, nil
}

// handshake waits for Begin and checks the session is the one asked for. A refused key or
// an invalid parameter arrives here as an Error frame rather than as a refused upgrade.
func (t *TTS) handshake(ctx context.Context, conn *websocket.Conn, key string, timeout time.Duration) (*connection, error) {
	// Close unblocks ReadMessage at once if ctx is cancelled mid-handshake.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: read handshake: %w", err))
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		if ctx.Err() != nil {
			return nil, stack.Wrap(fmt.Errorf("assemblyai: read handshake: %w", ctx.Err()))
		}
		return nil, stack.Wrap(fmt.Errorf("assemblyai: read handshake: %w", err))
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: read handshake: %w", err))
	}

	var message serverMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: decode handshake: %w", err))
	}
	switch message.Type {
	case eventBegin:
	case eventError:
		t.judgeKey(ctx, key, message)
		return nil, stack.Wrap(refusal{message: message})
	default:
		return nil, stack.Wrap(fmt.Errorf("assemblyai: expected %q, got %q", eventBegin, message.Type))
	}

	applied := message.Configuration
	if applied.Model != t.options.Model {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: asked for model %s and the server opened %s",
			t.options.Model, applied.Model))
	}
	if applied.SampleRate != t.options.SampleRate || applied.Encoding != encoding {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: asked for %s at %d Hz and the server opened %s at %d Hz",
			encoding, t.options.SampleRate, applied.Encoding, applied.SampleRate))
	}
	if len(applied.UnknownParams) > 0 {
		return nil, stack.Wrap(fmt.Errorf("assemblyai: the server ignored %s", strings.Join(applied.UnknownParams, ", ")))
	}
	if !stop() || ctx.Err() != nil {
		err := ctx.Err()
		if err == nil {
			err = context.Canceled
		}
		return nil, stack.Wrap(fmt.Errorf("assemblyai: read handshake: %w", err))
	}

	var expiresAt time.Time
	if message.ExpiresAt > 0 {
		expiresAt = time.Unix(message.ExpiresAt, 0)
	} else {
		t.logger.Warn("the session opened without an expiry, so it is not renewed ahead of time")
	}
	textLimit := applied.Limits.TextMaxBufferChars
	if textLimit <= 0 {
		textLimit = message.Limits.TextMaxBufferChars
	}
	return &connection{
		conn:      conn,
		key:       key,
		expiresAt: expiresAt,
		voice:     applied.VoiceID,
		textLimit: textLimit,
		readDone:  make(chan struct{}),
	}, nil
}

// refusal is the Error frame a server sent instead of Begin.
type refusal struct{ message serverMessage }

func (r refusal) Error() string { return "assemblyai: session refused: " + r.message.failure() }

// judgeKey tells the key pool what an Error frame said about the key.
func (t *TTS) judgeKey(ctx context.Context, key string, message serverMessage) {
	switch message.ErrorType {
	case errorUnauthorized:
		t.keys.InvalidKey(ctx)
	case errorInsufficientFunds:
		t.keys.OutOfFunds(ctx)
	case errorRateLimited:
		if message.RetryAfterSeconds > 0 {
			t.keys.Cooldown(key, time.Duration(message.RetryAfterSeconds*float64(time.Second)))
		}
	}
}

// keepAlive stops the server hanging up on a caller who has not been spoken to for a while,
// and replaces a session about to expire while nobody is speaking on it, since a call can
// stay quiet past the hour.
func (t *TTS) keepAlive() {
	ticker := time.NewTicker(t.keepAliveEvery)
	defer ticker.Stop()

	for {
		select {
		case <-t.done:
			return
		case <-ticker.C:
			t.mu.Lock()
			target := t.current
			renewDue := target != nil && due(target, reopenBefore)
			t.mu.Unlock()
			if target == nil {
				continue
			}
			if renewDue {
				if t.takeTurn(nil) != nil {
					return
				}
				err := t.replace(nil, false)
				<-t.turn
				if err != nil {
					t.logger.Debug("could not renew the expiring voice", "error", err)
					continue
				}
				t.mu.Lock()
				replaced := t.current != target
				t.mu.Unlock()
				if replaced {
					continue
				}
				// Not replaced, so the old socket still has to be kept from idling out
				// before expires_at.
			}
			t.keepIdleAlive(target)
		}
	}
}

// keepIdleAlive sends a KeepAlive on a socket nothing is being said on. Their limits page
// says not to send one while the session is busy, and the frames of a request in flight keep
// it from idling out anyway. The check and the send are under sendMu, as an utterance's
// queueing and frames are, so a request cannot start between them.
func (t *TTS) keepIdleAlive(target *connection) {
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	t.mu.Lock()
	busy := t.current != target || !t.idleLocked(target)
	t.mu.Unlock()
	if busy {
		return
	}
	if err := t.write(target, clientMessage{Type: clientKeepAlive}); err != nil {
		t.logger.Debug("keepalive not delivered", "error", err)
	}
}

// write sends frames to one socket, back to back. The caller holds sendMu.
func (t *TTS) write(target *connection, messages ...clientMessage) error {
	for _, message := range messages {
		payload, err := json.Marshal(message)
		if err != nil {
			return stack.Wrap(err)
		}
		if err := target.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
			return stack.Wrap(err)
		}
	}
	return nil
}

// readLoop turns server frames into events until this socket ends. It takes the socket
// rather than reading the field, so the reader of a replaced socket cannot report on the
// new one.
func (t *TTS) readLoop(source *connection) {
	for {
		_, raw, err := source.conn.ReadMessage()
		if err != nil {
			t.lost(source, err)
			return
		}

		var message serverMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			t.logger.Debug("undecodable frame", "error", err)
			continue
		}
		t.handleMessage(source, message)
	}
}

// lost settles everything in flight on a socket that ended.
func (t *TTS) lost(source *connection, err error) {
	t.mu.Lock()
	if t.current != source {
		t.mu.Unlock()
		return
	}
	t.current = nil
	shutdown := t.shutdown
	failed := source.failed
	routine := source.routine || websocket.IsCloseError(err, closeSessionExpired)
	if routine && !shutdown {
		t.expired = true
	}
	abandoned := t.queue
	t.queue = nil
	if !routine && !shutdown {
		// The session is not reopened, so a partial gathered on it can never be spoken.
		for _, gathered := range t.gathering {
			abandoned = append(abandoned, gathered)
		}
		clear(t.gathering)
	}
	t.mu.Unlock()

	switch {
	case shutdown || failed:
	case routine:
		t.logger.Info("the session ended, the next utterance opens a new one", "error", err)
	default:
		t.reportLost(err)
	}
	// The socket is gone, so nothing it was asked to say will finish on its own.
	for _, current := range abandoned {
		t.settle(current, true)
	}
}

func (t *TTS) reportLost(err error) {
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

func (t *TTS) handleMessage(source *connection, message serverMessage) {
	switch message.Type {
	case eventAudio:
		t.handleAudio(source, message.Audio)
	case eventFlushDone:
		t.completeOldest(source)
	case eventCancelled:
		t.mu.Lock()
		if source.cancelling() {
			source.answered++
		}
		t.mu.Unlock()
	case eventError:
		if message.ErrorType == errorSessionExpired || message.ErrorType == errorInactivity {
			t.mu.Lock()
			source.routine = true
			t.mu.Unlock()
			return
		}
		t.mu.Lock()
		// Already reported, by an earlier Error frame or by the watchdog.
		if source.failed {
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		t.judgeKey(t.call, source.key, message)
		t.mu.Lock()
		owned := t.current == source
		if owned {
			source.failed = true
		}
		head := ""
		if owned && len(t.queue) > 0 {
			head = t.queue[0].tracker.ID
		}
		shutdown := t.shutdown
		t.mu.Unlock()
		if !owned || shutdown {
			return
		}
		// The server sends an Error frame only right before it closes the socket, so it is
		// the end of the session rather than of one utterance.
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: head,
			Err:         providerfailure.Wrap(errors.New(message.failure())),
			Context:     "server",
			Fatal:       true,
		})
	}
}

// handleAudio hands a frame to the oldest utterance in flight, unless it belongs to one a
// Cancel is still dropping.
func (t *TTS) handleAudio(source *connection, encoded string) {
	t.mu.Lock()
	var current *utterance
	if t.current == source && !source.cancelling() && len(t.queue) > 0 {
		current = t.queue[0]
	}
	t.mu.Unlock()
	if current == nil {
		return
	}

	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.emitter.Send(tts.Error{
			Provider:    ProviderName,
			Model:       t.options.Model,
			SynthesisID: current.tracker.ID,
			Err:         providerfailure.Wrap(fmt.Errorf("decode audio: %w", err)),
			Context:     "audio",
		})
		return
	}
	current.waitAnnounced(t.done)
	t.emitter.Send(current.tracker.Chunk(audio.FromBytes(raw, t.options.SampleRate, 1)))
}

// completeOldest settles the utterance the server has finished.
func (t *TTS) completeOldest(source *connection) {
	t.mu.Lock()
	if t.current != source || source.cancelling() || len(t.queue) == 0 {
		t.mu.Unlock()
		return
	}
	current := t.queue[0]
	t.queue = t.queue[1:]
	t.mu.Unlock()
	t.settle(current, false)
}

// failure is what the server said went wrong, with the code it closes the socket with.
func (m serverMessage) failure() string {
	if m.Error == "" {
		return fmt.Sprintf("%s (code %d)", m.ErrorType, m.ErrorCode)
	}
	return fmt.Sprintf("%s (code %d)", m.Error, m.ErrorCode)
}

// split cuts text into pieces of at most limit UTF-16 code units, never inside a
// character. The server joins the pieces of one request with no separator.
func split(text string, limit int) []string {
	var pieces []string
	start, units := 0, 0
	for i, r := range text {
		width := utf16.RuneLen(r)
		if width < 0 {
			width = 1
		}
		if units+width > limit {
			pieces = append(pieces, text[start:i])
			start, units = i, 0
		}
		units += width
	}
	return append(pieces, text[start:])
}
