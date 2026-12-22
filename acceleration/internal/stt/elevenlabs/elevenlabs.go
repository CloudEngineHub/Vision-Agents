// Package elevenlabs implements the stt.STT contract on top of ElevenLabs' realtime Scribe:
// Scribe v2 Realtime and Scribe v3 Live, which share one socket and one protocol and differ
// only in the model_id the session is opened with.
//
// ElevenLabs serve Scribe twice over. This is the streaming half, which is the one a call
// needs; the batch model is more accurate and has features this one does not, diarization
// among them, and it belongs to the recorded path rather than here. A request that asks to
// be told who spoke is therefore routed away from this model rather than served by it, and
// that is deliberate: ElevenLabs say plainly that the realtime model does not diarize.
//
// The session is configured by the query string and acknowledged by a session_started
// frame, which Start waits for. Audio sent before that is audio nobody is listening to.
//
// Audio goes up base64-encoded inside a JSON frame, each of which says whether it also
// commits what has been heard so far. Partials arrive as partial_transcript and restate
// the segment rather than appending to it; the segment settles on committed_transcript,
// which is also what the timestamped and entity frames annotate, so a turn that arrives
// twice is reported once.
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "elevenlabs"

// DefaultModel is Scribe v2 Realtime, the streaming model.
const DefaultModel = "scribe_v2_realtime"

// LiveModel is Scribe v3 Live, the successor to DefaultModel on the same socket.
const LiveModel = "scribe_v3_live"

// DefaultURL is the realtime transcription socket.
const DefaultURL = "wss://api.elevenlabs.io/v1/speech-to-text/realtime"

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "ELEVENLABS_API_KEY"

// apiKeyHeader carries the credentials. The query string takes a single-use token
// instead, which is for a browser rather than for the router.
const apiKeyHeader = "xi-api-key"

// audioFormat16k matches stt.SampleRate and the samples stt.PcmData holds.
const audioFormat16k = "pcm_16000"

// The strategies for deciding when a segment is settled. CommitOnVAD leaves the boundary
// to the server's voice activity detection, which is what a call wants by default;
// CommitOnTurnPrediction uses Scribe v3 Live's semantic turn-prediction model (with
// optional eager end-of-turn); CommitManually settles only what the client asks it to,
// chunk by chunk.
const (
	CommitOnVAD            = "vad"
	CommitOnTurnPrediction = "turn_prediction"
	CommitManually         = "manual"
)

// Turn-prediction threshold bounds accepted by Scribe v3 Live.
const (
	minEndOfTurnThreshold      = 0.7
	maxEndOfTurnThreshold      = 0.95
	defaultEndOfTurnThreshold  = 0.9
	minEagerEndOfTurnThreshold = 0.3
	maxEagerEndOfTurnThreshold = 0.95
)

// Client frame types.
const clientTypeAudioChunk = "input_audio_chunk"

// Server frame types.
const (
	eventSessionStarted                 = "session_started"
	eventPartialTranscript              = "partial_transcript"
	eventEagerEndOfTurn                 = "eager_end_of_turn"
	eventTurnResumed                    = "turn_resumed"
	eventCommittedTranscript            = "committed_transcript"
	eventCommittedTranscriptWithTimings = "committed_transcript_with_timestamps"
	eventCommittedTranscriptEntities    = "committed_transcript_entities"
	eventWarning                        = "warning"
	eventCommitThrottled                = "commit_throttled"
	eventInsufficientAudioActivity      = "insufficient_audio_activity"
	// eventAuthError is what the server sends, right after accepting the handshake, on a
	// key it does not take.
	eventAuthError = "auth_error"
)

// The realtime model takes far fewer keyterms than the batch one, and shorter ones: fifty
// of up to twenty characters against a thousand of up to fifty. Both are below what
// stt.MaxKeyterms allows, so they are enforced here.
const (
	maxKeyterms     = 50
	maxKeytermRunes = 20
)

// flushSilenceMs is the silence sent alongside the commit that ends a session.
//
// The only frame this protocol lets a client send is a chunk of audio, and committing the
// tail of a call means sending one with the commit flag set. The field is required, so
// there has to be something in it, and a fiftieth of a second of quiet at the point the
// caller has already hung up changes nothing about what they said.
const flushSilenceMs = 20

// Options configures the provider. APIKey falls back to ELEVENLABS_API_KEY.
type Options struct {
	APIKey string
	Model  string
	URL    string
	// Keyterms are the words the model would otherwise get wrong, sent as the terms to
	// bias recognition toward.
	Keyterms []string
	// LanguageHints are the languages to expect, as ISO codes. The first is the language
	// the session is for and the rest are the ones it may switch into.
	LanguageHints []string
	// CommitStrategy is CommitOnVAD, CommitOnTurnPrediction (scribe_v3_live only), or
	// CommitManually. Empty means CommitOnVAD, since a call has no other way of finding
	// where a turn ended.
	CommitStrategy string
	// EndOfTurnThreshold is the probability threshold [0.7, 0.95] at which Scribe v3 Live
	// commits a turn when CommitStrategy is CommitOnTurnPrediction. Zero leaves the
	// server's default (0.9).
	EndOfTurnThreshold float64
	// EagerEndOfTurnThreshold is the probability threshold [0.3, 0.95] at which Scribe v3
	// Live emits eager_end_of_turn before the turn is final. Zero leaves eager end-of-turn
	// off. Requires CommitOnTurnPrediction and must not exceed EndOfTurnThreshold (or 0.9
	// when EndOfTurnThreshold is zero).
	EagerEndOfTurnThreshold float64
	// VadSilenceThresholdSecs is how much silence ends a segment. Zero leaves the
	// server's own default.
	VadSilenceThresholdSecs float64
	// VadThreshold is how loud speech has to be to count as speech. Zero leaves the
	// server's own default.
	VadThreshold float64
	// MinSpeechDurationMs and MinSilenceDurationMs are the shortest run of either the
	// detector will act on. Zero leaves the server's own defaults.
	MinSpeechDurationMs  int
	MinSilenceDurationMs int
	// HandshakeTimeout bounds the initial connect and the wait for the session to open.
	HandshakeTimeout time.Duration
	// FlushTimeout bounds how long Close waits for the transcript of whatever audio the
	// server is still holding.
	FlushTimeout time.Duration
	Logger       *slog.Logger
}

// clientMessage is a frame sent to the server. Audio is the only kind there is: the
// commit flag on one of these is what this protocol has instead of a control frame.
type clientMessage struct {
	MessageType string `json:"message_type"`
	AudioBase64 string `json:"audio_base_64"`
	Commit      bool   `json:"commit"`
	SampleRate  int    `json:"sample_rate"`
}

// serverMessage is a frame sent by the server. The transcript frames and the whole family
// of failures share a shape, so one struct reads all of them.
type serverMessage struct {
	MessageType string `json:"message_type"`
	SessionID   string `json:"session_id"`
	// Text is the transcript, on the partial, eager_end_of_turn, and committed frames. It
	// restates the segment rather than carrying only what is new.
	Text string `json:"text"`
	// TurnProbability is Scribe v3 Live's end-of-turn probability on partial_transcript
	// and eager_end_of_turn frames when turn_prediction is enabled.
	TurnProbability float64 `json:"turn_probability"`
	// LanguageCode is the language the server detected, on the timestamped frame.
	LanguageCode string `json:"language_code"`
	// Error is why a failure frame was sent, and Warning why a warning was.
	Error   string `json:"error"`
	Warning string `json:"warning"`
}

// STT is one realtime Scribe session.
type STT struct {
	options Options
	keys    *keypool.Pool
	logger  *slog.Logger
	emitter *stt.Emitter

	conn *websocket.Conn
	// writeMu serialises writes: a websocket connection allows only one writer.
	writeMu sync.Mutex

	// settled receives when a segment is committed, so Close can wait for the tail of the
	// last one rather than cutting it off. Buffered and never blocked on, so the segments
	// nobody is waiting for during the call cost nothing.
	settled chan struct{}

	mu sync.Mutex
	// participant is the speaker of the most recent audio, used to label transcripts
	// that arrive asynchronously.
	participant stt.Participant
	// lastAudioAt is when audio was last sent, so latency can be reported as the delay
	// between sending audio and hearing about it.
	lastAudioAt time.Time
	// utterance counts the runs of speech so far, and committed marks that the current
	// one has settled so the next partial starts a new one.
	utterance int64
	committed bool
	// settledText and settledMask track which committed frame types already reported the
	// current run of speech, so timestamp/entity annotations are not reported twice while
	// back-to-back identical short turns without an intervening partial still advance.
	settledText string
	settledMask uint8
	readDone    chan struct{}
	started     bool
	closed      bool
}

const (
	settledBitCommitted uint8 = 1 << iota
	settledBitTimings
)

func settledBit(kind string) uint8 {
	switch kind {
	case eventCommittedTranscript:
		return settledBitCommitted
	case eventCommittedTranscriptWithTimings:
		return settledBitTimings
	default:
		return 0
	}
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*STT, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar).Pin()
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("elevenlabs: api key is required (set %s)", apiKeyEnvVar))
	}
	options.APIKey = keys.Peek()
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.URL == "" {
		options.URL = DefaultURL
	}
	if !strings.HasPrefix(options.URL, "ws://") && !strings.HasPrefix(options.URL, "wss://") {
		return nil, stack.Wrap(fmt.Errorf("elevenlabs: url must be ws:// or wss://, got %s", options.URL))
	}
	if options.CommitStrategy == "" {
		options.CommitStrategy = CommitOnVAD
	}
	switch options.CommitStrategy {
	case CommitOnVAD, CommitOnTurnPrediction, CommitManually:
	default:
		return nil, stack.Wrap(fmt.Errorf("elevenlabs: commit strategy must be %s, %s or %s, got %s",
			CommitOnVAD, CommitOnTurnPrediction, CommitManually, options.CommitStrategy))
	}
	if options.CommitStrategy == CommitOnTurnPrediction && options.Model != LiveModel {
		return nil, stack.Wrap(fmt.Errorf("elevenlabs: commit strategy %s requires model %s, got %s",
			CommitOnTurnPrediction, LiveModel, options.Model))
	}
	if options.EndOfTurnThreshold != 0 {
		if options.CommitStrategy != CommitOnTurnPrediction {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: end_of_turn_threshold requires commit strategy %s",
				CommitOnTurnPrediction))
		}
		if options.EndOfTurnThreshold < minEndOfTurnThreshold || options.EndOfTurnThreshold > maxEndOfTurnThreshold {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: end_of_turn_threshold must be between %.2f and %.2f, got %v",
				minEndOfTurnThreshold, maxEndOfTurnThreshold, options.EndOfTurnThreshold))
		}
	}
	if options.EagerEndOfTurnThreshold != 0 {
		if options.CommitStrategy != CommitOnTurnPrediction {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: eager_end_of_turn_threshold requires commit strategy %s",
				CommitOnTurnPrediction))
		}
		if options.EagerEndOfTurnThreshold < minEagerEndOfTurnThreshold || options.EagerEndOfTurnThreshold > maxEagerEndOfTurnThreshold {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: eager_end_of_turn_threshold must be between %.2f and %.2f, got %v",
				minEagerEndOfTurnThreshold, maxEagerEndOfTurnThreshold, options.EagerEndOfTurnThreshold))
		}
		effectiveEot := options.EndOfTurnThreshold
		if effectiveEot == 0 {
			effectiveEot = defaultEndOfTurnThreshold
		}
		if options.EagerEndOfTurnThreshold > effectiveEot {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: eager_end_of_turn_threshold (%v) must not exceed end_of_turn_threshold (%v)",
				options.EagerEndOfTurnThreshold, effectiveEot))
		}
	}
	options.Keyterms = stt.CleanKeyterms(options.Keyterms)
	if len(options.Keyterms) > maxKeyterms {
		return nil, stack.Wrap(fmt.Errorf("elevenlabs: at most %d keyterms, got %d",
			maxKeyterms, len(options.Keyterms)))
	}
	for _, term := range options.Keyterms {
		if len([]rune(term)) > maxKeytermRunes {
			return nil, stack.Wrap(fmt.Errorf("elevenlabs: keyterms are at most %d characters, got %q",
				maxKeytermRunes, term))
		}
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 30 * time.Second
	}
	if options.FlushTimeout == 0 {
		options.FlushTimeout = 10 * time.Second
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &STT{
		options: options,
		keys:    keys,
		logger:  logger.With("provider", ProviderName, "model", options.Model),
		emitter: stt.NewEmitter(64),
		settled: make(chan struct{}, 1),
	}, nil
}

// Start dials the socket and waits for the server to open the session.
func (s *STT) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: session closed"))
	}
	if s.started {
		s.mu.Unlock()
		return stack.Wrap(errors.New("elevenlabs: already started"))
	}
	s.started = true
	s.mu.Unlock()

	dialer := &websocket.Dialer{HandshakeTimeout: s.options.HandshakeTimeout}
	conn, response, _, err := s.keys.Dial(ctx, dialer, func(key string) (string, http.Header) {
		return s.endpoint(), http.Header{apiKeyHeader: []string{key}}
	})
	if err != nil {
		if response != nil {
			return stack.Wrap(fmt.Errorf("elevenlabs: dial: %w (http %d)", err, response.StatusCode))
		}
		return stack.Wrap(fmt.Errorf("elevenlabs: dial: %w", err))
	}

	if err := s.handshake(ctx, conn); err != nil {
		_ = conn.Close()
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return stack.Wrap(errors.New("elevenlabs: session closed"))
	}
	readDone := make(chan struct{})
	s.conn = conn
	s.readDone = readDone
	s.mu.Unlock()

	s.emitter.Send(stt.Connected{Provider: ProviderName, Model: s.options.Model, At: time.Now()})
	goroutine.Go(ctx, func() { s.readLoop(conn, readDone) })
	return nil
}

// ProcessAudio streams one chunk of audio. The participant labels any transcript that
// results from it.
func (s *STT) ProcessAudio(pcm stt.PcmData, participant stt.Participant) error {
	if err := pcm.Validate(stt.SampleRate); err != nil {
		return fmt.Errorf("elevenlabs: %w", err)
	}

	s.mu.Lock()
	closed, started, conn := s.closed, s.started, s.conn
	if !closed {
		s.participant = participant
		s.lastAudioAt = time.Now()
	}
	s.mu.Unlock()

	if closed {
		return errors.New("elevenlabs: session closed")
	}
	if !started || conn == nil {
		return errors.New("elevenlabs: not started")
	}

	if err := s.sendAudio(conn, pcm.Bytes(), false); err != nil {
		return fmt.Errorf("elevenlabs: write audio: %w", err)
	}
	return nil
}

// Events returns transcript revisions.
func (s *STT) Events() <-chan stt.Event { return s.emitter.Events() }

// Close commits whatever the server is still holding, waits for it, then tears the
// connection down.
func (s *STT) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conn := s.conn
	readDone := s.readDone
	heard := !s.lastAudioAt.IsZero()
	s.mu.Unlock()

	if conn != nil {
		if heard {
			s.flush(conn, readDone)
		}
		_ = conn.Close()
	}
	s.emitter.Close()
	return nil
}

// Provider implements stt.STT.
func (s *STT) Provider() string { return ProviderName }

// Model implements stt.STT.
func (s *STT) Model() string { return s.options.Model }

// Metering is the router's count of the audio it streams: ElevenLabs bills realtime Scribe by
// the hour of audio, and a turn says nothing of how long it was.
func (s *STT) Metering() stt.Metering { return stt.MeteredByRouter }

// Client exposes the underlying WebSocket so callers can use the session directly.
func (s *STT) Client() *websocket.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// endpoint is the socket with the session's configuration attached, which is the only
// place this API takes it.
func (s *STT) endpoint() string {
	query := url.Values{}
	query.Set("model_id", s.options.Model)
	query.Set("audio_format", audioFormat16k)
	query.Set("commit_strategy", s.options.CommitStrategy)
	if language := s.options.LanguageHints; len(language) > 0 {
		query.Set("language_code", language[0])
		// The rest are the languages the call may switch into, which is a different
		// question from the one it is in.
		for _, secondary := range language[1:] {
			query.Add("secondary_languages", secondary)
		}
	}
	if s.options.EndOfTurnThreshold > 0 {
		query.Set("end_of_turn_threshold", seconds(s.options.EndOfTurnThreshold))
	}
	if s.options.EagerEndOfTurnThreshold > 0 {
		query.Set("eager_end_of_turn_threshold", seconds(s.options.EagerEndOfTurnThreshold))
	}
	if s.options.VadSilenceThresholdSecs > 0 {
		query.Set("vad_silence_threshold_secs", seconds(s.options.VadSilenceThresholdSecs))
	}
	if s.options.VadThreshold > 0 {
		query.Set("vad_threshold", seconds(s.options.VadThreshold))
	}
	if s.options.MinSpeechDurationMs > 0 {
		query.Set("min_speech_duration_ms", strconv.Itoa(s.options.MinSpeechDurationMs))
	}
	if s.options.MinSilenceDurationMs > 0 {
		query.Set("min_silence_duration_ms", strconv.Itoa(s.options.MinSilenceDurationMs))
	}
	// Repeated rather than joined: one term per copy is how this endpoint reads a list.
	for _, term := range s.options.Keyterms {
		query.Add("keyterms", term)
	}

	separator := "?"
	if strings.Contains(s.options.URL, "?") {
		separator = "&"
	}
	return s.options.URL + separator + query.Encode()
}

// handshake waits for the server to open the session. Audio sent before that is audio the
// server is not yet listening to, and a rejected key arrives here rather than as silence.
func (s *STT) handshake(ctx context.Context, conn *websocket.Conn) error {
	// Close unblocks ReadMessage immediately if ctx is cancelled mid-handshake.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := conn.SetReadDeadline(time.Now().Add(s.options.HandshakeTimeout)); err != nil {
		return stack.Wrap(fmt.Errorf("elevenlabs: read handshake: %w", err))
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return stack.Wrap(fmt.Errorf("elevenlabs: read handshake: %w", err))
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return stack.Wrap(fmt.Errorf("elevenlabs: read handshake: %w", err))
	}

	var message serverMessage
	if err := json.Unmarshal(raw, &message); err != nil {
		return stack.Wrap(fmt.Errorf("elevenlabs: decode handshake: %w", err))
	}
	if message.MessageType != eventSessionStarted {
		if message.MessageType == eventAuthError {
			s.keys.InvalidKey(ctx)
		}
		if message.Error != "" {
			return stack.Wrap(fmt.Errorf("elevenlabs: session refused: %s", message.Error))
		}
		return stack.Wrap(fmt.Errorf("elevenlabs: expected %q, got %q", eventSessionStarted, message.MessageType))
	}
	if !stop() || ctx.Err() != nil {
		err := ctx.Err()
		if err == nil {
			err = context.Canceled
		}
		return stack.Wrap(fmt.Errorf("elevenlabs: read handshake: %w", err))
	}
	return nil
}

// flush commits the audio the server is still holding and waits for the transcript of it,
// so the tail of a call that was cut off is not lost. A dead connection must not stop
// teardown.
func (s *STT) flush(conn *websocket.Conn, readDone <-chan struct{}) {
	// Forget the segments that are already settled, so the wait below is for one that
	// comes after the audio stopped.
	select {
	case <-s.settled:
	default:
	}

	if err := s.sendAudio(conn, silence(flushSilenceMs), true); err != nil {
		s.logger.Debug("commit not delivered", "error", err)
		return
	}

	timer := time.NewTimer(s.options.FlushTimeout)
	defer timer.Stop()
	select {
	case <-s.settled:
	case <-readDone:
	case <-timer.C:
		s.logger.Debug("timed out waiting for the last words")
	}
}

// sendAudio writes one chunk, saying whether it also settles what has been heard so far.
func (s *STT) sendAudio(conn *websocket.Conn, samples []byte, commit bool) error {
	payload, err := json.Marshal(clientMessage{
		MessageType: clientTypeAudioChunk,
		AudioBase64: base64.StdEncoding.EncodeToString(samples),
		Commit:      commit,
		SampleRate:  stt.SampleRate,
	})
	if err != nil {
		return stack.Wrap(err)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return stack.Wrap(conn.WriteMessage(websocket.TextMessage, payload))
}

// readLoop translates server frames into events until the connection ends.
func (s *STT) readLoop(conn *websocket.Conn, readDone chan struct{}) {
	defer close(readDone)
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			s.handleReadError(err)
			return
		}

		var message serverMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			s.logger.Debug("undecodable frame", "error", err, "payload", string(raw))
			continue
		}
		if s.handleMessage(message) {
			return
		}
	}
}

func (s *STT) handleReadError(err error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}

	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		s.emitter.Send(stt.Disconnected{
			Provider: ProviderName,
			Model:    s.options.Model,
			Clean:    true,
			At:       time.Now(),
		})
		return
	}
	s.emitter.Send(stt.Error{
		Provider: ProviderName,
		Model:    s.options.Model,
		Err:      providerfailure.Wrap(err),
		Context:  "read",
		Fatal:    true,
	})
}

func (s *STT) handleMessage(message serverMessage) (fatal bool) {
	switch message.MessageType {
	case eventPartialTranscript, eventEagerEndOfTurn:
		// Both partials and eager_end_of_turn restate the current utterance without
		// settling it; an eager end-of-turn may still be revoked by turn_resumed.
		s.heard(message.Text, message.TurnProbability)
	case eventTurnResumed:
		// Scribe v3 Live sends turn_resumed when the speaker kept talking after an
		// eager_end_of_turn; the utterance is still open under the same number.
	case eventCommittedTranscript, eventCommittedTranscriptWithTimings:
		s.settle(message.MessageType, message.Text, message.LanguageCode)
	case eventCommittedTranscriptEntities:
		// The entities found in a segment that has already been reported. Nothing in the
		// shared contract carries them, and the text is the same text.
	case eventSessionStarted:
		// The handshake already waited for this one, and the server sends it once.
	case eventWarning:
		s.logger.Debug("the server warned about this session", "warning", message.Warning)
	case eventCommitThrottled, eventInsufficientAudioActivity:
		// The session carries on: one commit was refused or one segment had nothing in
		// it, which is not the same as the call being over. Wake any Close flush waiting
		// for this commit, and suppress teardown noise once Close has started.
		s.reachedABoundary()
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return false
		}
		s.emitter.Send(stt.Error{
			Provider: ProviderName,
			Model:    s.options.Model,
			Err:      errors.New(message.failure()),
			Context:  message.MessageType,
		})
	default:
		// Scribe has a failure frame per reason, from an expired quota to unaccepted
		// terms, and they all carry the reason in the same field. Reading them by that
		// rather than by name means a reason added later is still reported.
		if message.Error == "" {
			s.logger.Debug("unhandled frame", "type", message.MessageType)
			return false
		}
		s.emitter.Send(stt.Error{
			Provider: ProviderName,
			Model:    s.options.Model,
			Err:      providerfailure.Wrap(errors.New(message.failure())),
			Context:  message.MessageType,
			Fatal:    true,
		})
		s.reachedABoundary()
		return true
	}
	return false
}

// heard reports what the caller seems to be saying. A partial or eager_end_of_turn
// restates the segment, so it is a replacement, and it is the frame that tells a settled
// segment from the next one beginning.
func (s *STT) heard(text string, confidence float64) {
	if strings.TrimSpace(text) == "" {
		return
	}
	s.sendTranscript("", text, "", confidence, stt.ModeReplacement)
}

// settle reports the segment the server has committed.
//
// The same text arrives more than once when the session was asked for timestamps or
// entities: those frames annotate a committed segment rather than replacing it. Reporting
// each would tell the rest of the call the caller said it twice, so a different committed
// frame kind restating the same text is only acknowledged, while a second frame of the same
// kind starts a new turn.
func (s *STT) settle(kind, text, language string) {
	settled := strings.TrimSpace(text)
	if settled == "" {
		// Nothing was said in the audio that was committed, but a Close waiting on it has
		// its answer all the same.
		s.reachedABoundary()
		return
	}

	if s.alreadySettled(kind, settled) {
		s.reachedABoundary()
		return
	}
	s.sendTranscript(kind, text, language, 0, stt.ModeFinal)
	s.reachedABoundary()
}

func (s *STT) sendTranscript(kind, text, language string, confidence float64, mode stt.Mode) {
	participant, utterance, latencyMs := s.snapshot(kind, text, mode)
	s.emitter.Send(stt.Transcript{
		Participant:      participant,
		Mode:             mode,
		Utterance:        utterance,
		Text:             strings.TrimSpace(text),
		Confidence:       confidence,
		Language:         language,
		Provider:         ProviderName,
		Model:            s.options.Model,
		ProcessingTimeMs: latencyMs,
	})
}

// alreadySettled reports whether kind is an annotation frame restating the segment just settled.
func (s *STT) alreadySettled(kind, text string) bool {
	bit := settledBit(kind)
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.committed || s.settledText != text || bit == 0 || (s.settledMask&bit) != 0 {
		return false
	}
	s.settledMask |= bit
	return true
}

// snapshot returns the current speaker, the run of speech this text belongs to, and how
// long ago audio was last sent.
//
// A partial after a commit is the next run of speech beginning, which is the only thing
// this protocol says about where one ends: the segments are the server's and it never
// numbers them.
func (s *STT) snapshot(kind, text string, mode stt.Mode) (stt.Participant, int64, float64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.utterance == 0 || s.committed {
		s.utterance++
		s.committed = false
		s.settledText = ""
		s.settledMask = 0
	}
	if mode == stt.ModeFinal {
		s.committed = true
		s.settledText = strings.TrimSpace(text)
		s.settledMask = settledBit(kind)
	}

	var latencyMs float64
	if !s.lastAudioAt.IsZero() {
		latencyMs = float64(time.Since(s.lastAudioAt).Microseconds()) / 1000
	}
	return s.participant, s.utterance, latencyMs
}

// reachedABoundary tells a waiting Close that the server has finished a segment.
func (s *STT) reachedABoundary() {
	select {
	case s.settled <- struct{}{}:
	default:
	}
}

// failure is what the server said went wrong, from whichever of the two fields it used.
func (m serverMessage) failure() string {
	switch {
	case m.Error != "":
		return m.Error
	case m.Warning != "":
		return m.Warning
	default:
		return "unknown error"
	}
}

// silence is a run of quiet of the given length, as the samples go on the wire.
func silence(ms int) []byte {
	// Two bytes per sample, and the quiet is the zero value of both of them.
	return make([]byte, 2*stt.SampleRate*ms/1000)
}

// seconds renders a threshold without the exponent or the trailing zeroes a default
// format would add.
func seconds(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
