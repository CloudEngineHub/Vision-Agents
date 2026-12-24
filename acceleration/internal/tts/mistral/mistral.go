// Package mistral implements the tts.TTS contract against Mistral's text-to-speech
// endpoint.
//
// POST /v1/audio/speech takes one whole utterance per request. With stream set it answers
// with server-sent events: speech.audio.delta events, each carrying a base64 piece of raw
// float32 PCM, then one speech.audio.done. The provider buffers partial text until the
// utterance is final, converts the audio to 16-bit PCM and emits it as it arrives.
package mistral

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// ProviderName is the stable name used in routing config and stats.
const ProviderName = "mistral"

// DefaultModel is the model id the router asks Mistral for.
const DefaultModel = "voxtral-mini-tts-3-1"

// DefaultVoice is James, a US English preset voice of this model that Mistral shares with
// every account (its voice listing marks it type preset, sharing scope global). The API
// answered a request with neither a voice nor reference audio with a 400 (2026-12-24).
const DefaultVoice = "01a14675-dc30-778a-8d01-b5dead5a522a"

// DefaultSampleRate is the one rate the model speaks at. The API takes no rate: its wav
// answer declares 24 kHz, and the pcm answer is the same samples as float32.
const DefaultSampleRate = 24_000

// apiKeyEnvVar holds the credentials when Options does not.
const apiKeyEnvVar = "MISTRAL_API_KEY"

// defaultBaseURL is Mistral's API, versioned like the other Mistral packages.
const defaultBaseURL = "https://api.mistral.ai/v1"

// responseFormat asks for raw little-endian float32 PCM rather than a container.
const responseFormat = "pcm"

// sampleBytes is the size of one float32 sample on the wire.
const sampleBytes = 4

// The events of a streamed answer.
const (
	eventDelta = "speech.audio.delta"
	eventDone  = "speech.audio.done"
)

// errorBodyLimit caps the provider's refusal text passed to the caller.
const errorBodyLimit = 2048

// Options configures the provider. APIKey falls back to MISTRAL_API_KEY.
type Options struct {
	APIKey string
	Model  string
	// Voice is a Mistral voice id. Empty uses DefaultVoice.
	Voice string
	// Language is the code to speak in, such as en. Empty lets the model infer it.
	Language string
	// BaseURL overrides the endpoint, for a proxy or a test server.
	BaseURL string
	// Timeout bounds one synthesis, including reading the audio back.
	Timeout time.Duration
	// HTTPClient overrides the client, for a custom transport.
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// speechRequest is the JSON body of POST /v1/audio/speech. Mistral refuses a field it does
// not know with a 422, so nothing is sent that it does not document.
type speechRequest struct {
	Model   string `json:"model"`
	Input   string `json:"input"`
	VoiceID string `json:"voice_id"`
	// Language is a base language code, such as en or yue, that forces the language spoken.
	// Empty lets the model infer it.
	Language       string `json:"language,omitempty"`
	ResponseFormat string `json:"response_format"`
	Stream         bool   `json:"stream"`
}

// streamEvent is one server-sent event of a streamed answer: a piece of the audio, the end
// of it, or the error that ended it.
type streamEvent struct {
	Type      string `json:"type"`
	AudioData string `json:"audio_data"`
	Message   string `json:"message"`
}

// pending is an utterance being assembled from deltas. The tracker is created on the
// first delta so the reported latency covers the wait the caller actually experienced,
// not just the request this provider eventually makes.
type pending struct {
	tracker *tts.Synthesis
	text    strings.Builder
}

// TTS is a Mistral text-to-speech session.
type TTS struct {
	options Options
	logger  *slog.Logger
	client  *http.Client
	emitter *tts.Emitter

	mu sync.Mutex
	// pending holds utterances still being assembled from deltas.
	pending map[string]*pending
	// inFlight cancels syntheses that are being generated, which is how barge-in works.
	inFlight map[string]*flight
	ctx      context.Context
	cancel   context.CancelFunc
	// running counts syntheses in flight so Close can wait for them.
	running  sync.WaitGroup
	started  bool
	shutdown bool
}

// New validates the options and returns an unstarted provider.
func New(options Options) (*TTS, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 {
		return nil, stack.Wrap(errors.New("mistral: api key is required (set " + apiKeyEnvVar + ")"))
	}
	options.APIKey = keys.Peek()
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.Voice == "" {
		options.Voice = DefaultVoice
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultBaseURL
	}
	if options.Timeout == 0 {
		options.Timeout = 60 * time.Second
	}
	client := options.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	client = keys.WrapClient(client, keypool.Bearer)
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &TTS{
		options:  options,
		logger:   logger.With("provider", ProviderName, "model", options.Model),
		client:   client,
		emitter:  tts.NewEmitter(64),
		pending:  map[string]*pending{},
		inFlight: map[string]*flight{},
	}, nil
}

// Start prepares the session. There is no connection to open, so this only fixes the
// lifetime that syntheses run within.
func (t *TTS) Start(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.started {
		return stack.Wrap(errors.New("mistral: already started"))
	}
	t.started = true
	t.ctx, t.cancel = context.WithCancel(context.WithoutCancel(ctx))

	t.emitter.Send(tts.Connected{Provider: ProviderName, Model: t.options.Model, At: time.Now()})
	return nil
}

// flight is one synthesis being generated. It is a pointer of its own so that a cancelled
// synthesis that finishes after a new one reused its id removes only itself.
type flight struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// Synthesize buffers text and, once the utterance is final, sends it to Mistral. Audio is
// emitted as the response arrives.
func (t *TTS) Synthesize(request tts.Request) error {
	synthesis, text, current, err := t.accumulate(request)
	if err != nil {
		return err
	}
	if current == nil {
		return nil
	}

	t.emitter.Send(tts.SynthesisStarted{
		SynthesisID: synthesis.ID,
		Provider:    ProviderName,
		Model:       t.options.Model,
		Voice:       t.voiceFor(request),
		At:          time.Now(),
	})

	goroutine.Go(current.ctx, func() {
		defer t.running.Done()
		defer current.cancel()
		t.synthesize(current, synthesis, text, request)
	})
	return nil
}

// Interrupt cancels every synthesis in flight, which drops the response mid-stream and
// stops any further audio reaching the caller.
func (t *TTS) Interrupt() error {
	t.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(t.inFlight))
	for _, current := range t.inFlight {
		cancels = append(cancels, current.cancel)
	}
	// Text buffered for utterances that were never finished is no longer wanted.
	clear(t.pending)
	t.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	return nil
}

// Events returns audio and synthesis boundaries.
func (t *TTS) Events() <-chan tts.Event { return t.emitter.Events() }

// Close cancels anything in flight and waits for it to report, so no synthesis goes
// unaccounted for.
func (t *TTS) Close() error {
	t.mu.Lock()
	if t.shutdown {
		t.mu.Unlock()
		return nil
	}
	t.shutdown = true
	cancel := t.cancel
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	t.running.Wait()

	t.emitter.Send(tts.Disconnected{
		Provider: ProviderName,
		Model:    t.options.Model,
		Clean:    true,
		At:       time.Now(),
	})
	t.emitter.Close()
	return nil
}

// Provider implements tts.TTS.
func (t *TTS) Provider() string { return ProviderName }

// Model implements tts.TTS.
func (t *TTS) Model() string { return t.options.Model }

// Voice is the session's voice.
func (t *TTS) Voice() string { return t.options.Voice }

// Streaming reports false: the model takes a whole utterance per request, so a caller
// must send complete sentences rather than deltas.
func (t *TTS) Streaming() bool { return false }

// Performs reports false: the voice reads bracketed directions out rather than acting them.
func (t *TTS) Performs() bool { return false }

// Prompt reports nothing: there is no direction this voice is asked to act.
func (t *TTS) Prompt() string { return "" }

// SampleRate is the rate the audio comes back at.
func (t *TTS) SampleRate() int { return DefaultSampleRate }

// Client exposes the HTTP client so callers can call endpoints this provider does not wrap.
func (t *TTS) Client() *http.Client { return t.client }

// accumulate adds a delta to its utterance and reports whether the utterance is ready to
// be synthesised.
//
// A final utterance is registered in flight under the same lock Close sets shutdown and
// Interrupt cancels under, before anything is emitted for it: a barge-in or a Close that
// races this call either sees it and cancels it, or happens first and refuses it.
func (t *TTS) accumulate(request tts.Request) (*tts.Synthesis, string, *flight, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.shutdown {
		return nil, "", nil, stack.Wrap(errors.New("mistral: session closed"))
	}
	if !t.started {
		return nil, "", nil, stack.Wrap(errors.New("mistral: not started"))
	}
	// A partial with no id could not be matched to its continuation, so it is a caller
	// error rather than something to silently drop.
	if !request.Final && request.ID == "" {
		return nil, "", nil, stack.Wrap(errors.New("mistral: a partial request needs an id"))
	}

	current := t.pending[request.ID]
	if current == nil {
		current = &pending{tracker: tts.NewSynthesis(request.ID)}
		t.pending[request.ID] = current
	}
	current.text.WriteString(request.Text)

	if !request.Final {
		return current.tracker, "", nil, nil
	}

	text := strings.TrimSpace(current.text.String())
	delete(t.pending, request.ID)
	if text == "" {
		return nil, "", nil, stack.Wrap(errors.New("mistral: nothing to say"))
	}

	current.tracker.AddText(text)
	ctx, cancel := context.WithTimeout(t.ctx, t.options.Timeout)
	registered := &flight{ctx: ctx, cancel: cancel}
	t.inFlight[current.tracker.ID] = registered
	t.running.Add(1)
	return current.tracker, text, registered, nil
}

// synthesize performs one request and streams its audio out.
func (t *TTS) synthesize(
	current *flight,
	synthesis *tts.Synthesis,
	text string,
	request tts.Request,
) {
	ctx := current.ctx
	defer func() {
		t.mu.Lock()
		if t.inFlight[synthesis.ID] == current {
			delete(t.inFlight, synthesis.ID)
		}
		t.mu.Unlock()
	}()

	response, err := t.post(ctx, text, request)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			t.emitter.Send(synthesis.Complete(ProviderName, t.options.Model, true))
			return
		}
		t.fail(synthesis, err, "request")
		return
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, errorBodyLimit))
		t.fail(synthesis, providerfailure.Wrap(fmt.Errorf("http %d: %s", response.StatusCode, strings.TrimSpace(string(body)))), "request")
		return
	}

	interrupted := t.stream(synthesis, response.Body)
	t.emitter.Send(synthesis.Complete(ProviderName, t.options.Model, interrupted))
}

// stream reads server-sent events from the response and emits their audio, reporting
// whether the utterance was cut short. An answer that ends before speech.audio.done was
// dropped mid-stream, and is a failure rather than a finished utterance.
func (t *TTS) stream(synthesis *tts.Synthesis, body io.Reader) bool {
	reader := bufio.NewReader(body)
	var carry []byte

	for {
		line, err := reader.ReadBytes('\n')
		if payload, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			var event streamEvent
			if decodeErr := json.Unmarshal(bytes.TrimSpace(payload), &event); decodeErr != nil {
				t.logger.Debug("undecodable event", "error", decodeErr)
			} else {
				done, failure := false, error(nil)
				if carry, done, failure = t.handleEvent(synthesis, event, carry); failure != nil {
					t.streamFailed(synthesis, failure)
					return true
				}
				if done {
					return false
				}
			}
		}

		if err != nil {
			// A cancelled context is barge-in or teardown, not a provider failure. A deadline
			// is the synthesis's Timeout running out on a provider that stopped sending.
			if errors.Is(err, context.Canceled) {
				return true
			}
			if errors.Is(err, io.EOF) {
				err = errors.New("the answer ended before " + eventDone)
			}
			t.streamFailed(synthesis, providerfailure.Wrap(fmt.Errorf("mistral: %w", err)))
			return true
		}
	}
}

// handleEvent emits the audio in one event and returns the bytes, if any, that have to wait
// for the next one: a delta is not promised to end on a whole sample. It reports done on
// speech.audio.done, and an error for an event that carries an error. Any other event is
// skipped: Mistral documents only these two, and a preview may add more without notice.
func (t *TTS) handleEvent(synthesis *tts.Synthesis, event streamEvent, carry []byte) ([]byte, bool, error) {
	switch event.Type {
	case eventDone:
		return carry, true, nil
	case eventDelta:
		raw, err := base64.StdEncoding.DecodeString(event.AudioData)
		if err != nil {
			return carry, false, providerfailure.Wrap(fmt.Errorf("mistral: undecodable audio: %w", err))
		}
		block := append(carry, raw...)
		whole := len(block) - len(block)%sampleBytes
		carry = append([]byte(nil), block[whole:]...)
		if whole > 0 {
			t.emitter.Send(synthesis.Chunk(fromFloat32(block[:whole])))
		}
		return carry, false, nil
	default:
		if event.Message != "" || strings.Contains(event.Type, "error") {
			return carry, false, providerfailure.Wrap(fmt.Errorf("mistral: event %q: %s", event.Type, event.Message))
		}
		t.logger.Debug("skipped an unknown event", "type", event.Type)
		return carry, false, nil
	}
}

// fromFloat32 turns little-endian float32 samples in [-1, 1] into 16-bit PCM, clipping
// anything outside that range and making a NaN silence.
func fromFloat32(raw []byte) audio.PcmData {
	samples := make([]int16, len(raw)/sampleBytes)
	for i := range samples {
		value := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[i*sampleBytes:])))
		if math.IsNaN(value) {
			continue
		}
		samples[i] = int16(math.Round(max(-1, min(1, value)) * math.MaxInt16))
	}
	return audio.PcmData{Samples: samples, SampleRate: DefaultSampleRate, Channels: 1}
}

func (t *TTS) streamFailed(synthesis *tts.Synthesis, err error) {
	t.emitter.Send(tts.Error{
		Provider:    ProviderName,
		Model:       t.options.Model,
		SynthesisID: synthesis.ID,
		Err:         err,
		Context:     "audio",
	})
}

func (t *TTS) post(ctx context.Context, text string, request tts.Request) (*http.Response, error) {
	payload, err := json.Marshal(speechRequest{
		Model:          t.options.Model,
		Input:          text,
		VoiceID:        t.voiceFor(request),
		Language:       t.languageFor(request),
		ResponseFormat: responseFormat,
		Stream:         true,
	})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpRequest.Header.Set("Authorization", "Bearer "+t.options.APIKey)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "text/event-stream")

	response, err := t.client.Do(httpRequest)
	// A request the router cancelled is barge-in or teardown, not Mistral's failure. One that
	// ran out of time is, as it is once the audio has started.
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		return nil, providerfailure.Wrap(err)
	}
	return response, err
}

// endpoint builds the speech path, leaving out a second /v1 when the base URL already ends
// with it.
func (t *TTS) endpoint() string {
	base := strings.TrimSuffix(t.options.BaseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/audio/speech"
	}
	return base + "/v1/audio/speech"
}

// voiceFor lets a request override the session's voice, which Mistral allows because each
// synthesis is its own request.
func (t *TTS) voiceFor(request tts.Request) string {
	if request.Voice != "" {
		return request.Voice
	}
	return t.options.Voice
}

// languageFor lets a request override the session's language, for the same reason.
func (t *TTS) languageFor(request tts.Request) string {
	if request.Language != "" {
		return request.Language
	}
	return t.options.Language
}

func (t *TTS) fail(synthesis *tts.Synthesis, err error, context string) {
	t.emitter.Send(tts.Error{
		Provider:    ProviderName,
		Model:       t.options.Model,
		SynthesisID: synthesis.ID,
		Err:         fmt.Errorf("mistral: %w", err),
		Context:     context,
	})
	t.emitter.Send(synthesis.Complete(ProviderName, t.options.Model, true))
}
