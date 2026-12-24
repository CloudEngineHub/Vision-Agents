package mistral

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// fakeMistral is an HTTP server that answers /v1/audio/speech the way Mistral does, so the
// provider can be driven over a real request without an API key.
type fakeMistral struct {
	server *httptest.Server

	mu sync.Mutex
	// requests is every body the provider posted, and raw the same bodies undecoded.
	requests []speechRequest
	raw      []map[string]any
	headers  []http.Header
	paths    []string

	// samples is how much audio to answer with, split into writes of samplesPerWrite.
	samples         int
	samplesPerWrite int
	// status, when set, is answered instead of audio.
	status int
	body   string
	// pause is held between writes, so a test can interrupt mid-response.
	pause time.Duration
	// stall is held before the answer's headers.
	stall time.Duration
}

func newFakeMistral() *fakeMistral {
	fake := &fakeMistral{samples: 2400, samplesPerWrite: 2400}

	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var request speechRequest
		_ = json.Unmarshal(body, &request)
		var raw map[string]any
		_ = json.Unmarshal(body, &raw)

		fake.mu.Lock()
		fake.requests = append(fake.requests, request)
		fake.raw = append(fake.raw, raw)
		fake.headers = append(fake.headers, r.Header.Clone())
		fake.paths = append(fake.paths, r.URL.Path)
		status, failure := fake.status, fake.body
		samples, perWrite, pause, stall := fake.samples, fake.samplesPerWrite, fake.pause, fake.stall
		fake.mu.Unlock()

		if stall > 0 {
			select {
			case <-time.After(stall):
			case <-r.Context().Done():
				return
			}
		}

		if status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(failure))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher, _ := w.(http.Flusher)
		for written := 0; written < samples; written += perWrite {
			block := min(perWrite, samples-written)
			if _, err := io.WriteString(w, sse(false, make([]byte, block*sampleBytes))); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			if pause > 0 {
				select {
				case <-time.After(pause):
				case <-r.Context().Done():
					return
				}
			}
		}
		_, _ = io.WriteString(w, sse(true))
	}))
	return fake
}

func (f *fakeMistral) posted() []speechRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]speechRequest(nil), f.requests...)
}

func (f *fakeMistral) postedRaw() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.raw...)
}

func (f *fakeMistral) sentHeaders() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header(nil), f.headers...)
}

func (f *fakeMistral) seenPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

type MistralSocketSuite struct {
	suite.Suite
}

func TestMistralSocketSuite(t *testing.T) {
	suite.Run(t, new(MistralSocketSuite))
}

// start returns a started provider pointed at the fake.
func (s *MistralSocketSuite) start(fake *fakeMistral, options Options) *TTS {
	options.BaseURL = fake.server.URL
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	provider, err := New(options)
	s.Require().NoError(err)
	s.Require().NoError(provider.Start(context.Background()))
	s.T().Cleanup(func() { _ = provider.Close() })
	return provider
}

// collect reads events until the predicate is satisfied or the wait runs out.
func (s *MistralSocketSuite) collect(provider *TTS, until func(tts.Event) bool) []tts.Event {
	var events []tts.Event
	deadline := time.After(5 * time.Second)

	for {
		select {
		case event, open := <-provider.Events():
			if !open {
				return events
			}
			events = append(events, event)
			if until(event) {
				return events
			}
		case <-deadline:
			s.FailNow("timed out waiting for events")
			return events
		}
	}
}

// settle reads events until the utterance in flight completes.
func (s *MistralSocketSuite) settle(provider *TTS) []tts.Event {
	return s.collect(provider, func(event tts.Event) bool {
		_, done := event.(tts.SynthesisComplete)
		return done
	})
}

// first returns the earliest event of type T.
func first[T tts.Event](s *MistralSocketSuite, events []tts.Event) T {
	for _, event := range events {
		if typed, ok := event.(T); ok {
			return typed
		}
	}
	var zero T
	s.FailNowf("event not emitted", "no %T among %d events", zero, len(events))
	return zero
}

func (s *MistralSocketSuite) TestOneUtteranceIsOnePostAndStreamsItsAudioBack() {
	fake := newFakeMistral()
	defer fake.server.Close()
	// 4800 samples at 24 kHz is 200 ms, arriving in two writes.
	fake.samples, fake.samplesPerWrite = 4800, 2400
	provider := s.start(fake, Options{Voice: "voice-1", Language: "en"})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "hello there", Final: true}))

	events := s.settle(provider)
	started := first[tts.SynthesisStarted](s, events)
	s.Equal("u1", started.SynthesisID)
	s.Equal("voice-1", started.Voice)

	var chunks []tts.AudioChunk
	for _, event := range events {
		if chunk, ok := event.(tts.AudioChunk); ok {
			chunks = append(chunks, chunk)
		}
	}
	s.NotEmpty(chunks, "audio is emitted as it arrives rather than held until the end")
	for index, chunk := range chunks {
		s.Equal(index, chunk.Index)
		s.Equal(DefaultSampleRate, chunk.Audio.SampleRate)
		s.Equal(1, chunk.Audio.Channels)
	}
	var samples int
	for _, chunk := range chunks {
		samples += len(chunk.Audio.Samples)
	}
	s.Equal(4800, samples, "every sample of the response reaches the caller")

	complete := events[len(events)-1].(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID)
	s.EqualValues(len("hello there"), complete.Characters)
	s.InDelta(200.0, complete.AudioDurationMs, 1.0)
	s.Positive(complete.TimeToFirstByteMs)
	s.False(complete.Interrupted)

	posted := fake.posted()
	s.Require().Len(posted, 1, "a whole utterance is a single request")
	s.Equal(speechRequest{
		Model:          DefaultModel,
		Input:          "hello there",
		VoiceID:        "voice-1",
		Language:       "en",
		ResponseFormat: "pcm",
		Stream:         true,
	}, posted[0])

	s.Equal("/v1/audio/speech", fake.seenPaths()[0])
	headers := fake.sentHeaders()
	s.Equal("Bearer test-key", headers[0].Get("Authorization"))
	s.Equal("application/json", headers[0].Get("Content-Type"))
	s.Equal("text/event-stream", headers[0].Get("Accept"))
}

// Defect: a request with no voice, which Mistral refuses with a 400, or with a field it does
// not document, which it refuses with a 422.
func (s *MistralSocketSuite) TestASessionWithNoVoiceSendsTheDefaultAndOnlyDocumentedFields() {
	fake := newFakeMistral()
	defer fake.server.Close()
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))
	s.settle(provider)

	s.Equal(map[string]any{
		"model":           DefaultModel,
		"input":           "hello",
		"voice_id":        DefaultVoice,
		"response_format": "pcm",
		"stream":          true,
	}, fake.postedRaw()[0])
}

func (s *MistralSocketSuite) TestABaseURLEndingInV1DoesNotDoubleTheVersion() {
	fake := newFakeMistral()
	defer fake.server.Close()
	provider, err := New(Options{APIKey: "test-key", BaseURL: fake.server.URL + "/v1"})
	s.Require().NoError(err)
	s.Require().NoError(provider.Start(context.Background()))
	s.T().Cleanup(func() { _ = provider.Close() })

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))
	s.settle(provider)

	s.Equal("/v1/audio/speech", fake.seenPaths()[0])
}

func (s *MistralSocketSuite) TestARequestVoiceOverridesTheSession() {
	fake := newFakeMistral()
	defer fake.server.Close()
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Voice: "imogen", Final: true}))
	events := s.settle(provider)

	started := first[tts.SynthesisStarted](s, events)
	s.Equal("imogen", started.Voice)
	s.Equal("imogen", fake.posted()[0].VoiceID)
}

func (s *MistralSocketSuite) TestDeltasAreBufferedIntoOneRequest() {
	fake := newFakeMistral()
	defer fake.server.Close()
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "hello "}))
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "there"}))
	s.Empty(fake.posted(), "a partial utterance should not be sent")

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Final: true}))
	events := s.settle(provider)

	s.Equal("u1", events[len(events)-1].(tts.SynthesisComplete).SynthesisID)
	posted := fake.posted()
	s.Require().Len(posted, 1)
	s.Equal("hello there", posted[0].Input)
}

func (s *MistralSocketSuite) TestARequestLanguageOverridesTheSession() {
	fake := newFakeMistral()
	defer fake.server.Close()
	provider := s.start(fake, Options{Language: "en"})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "bonjour", Language: "fr", Final: true}))
	s.settle(provider)

	s.Equal("fr", fake.posted()[0].Language)
}

func (s *MistralSocketSuite) TestARefusedRequestIsReportedAndStillSettles() {
	fake := newFakeMistral()
	defer fake.server.Close()
	fake.status = http.StatusBadRequest
	fake.body = `{"message":"unknown voice"}`
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))
	events := s.settle(provider)

	var failure tts.Error
	var sawFailure bool
	for _, event := range events {
		if typed, ok := event.(tts.Error); ok {
			failure, sawFailure = typed, true
		}
	}
	s.Require().True(sawFailure, "a rejected request should reach the caller")
	s.ErrorContains(failure.Err, "http 400")
	s.ErrorContains(failure.Err, "unknown voice")

	complete := events[len(events)-1].(tts.SynthesisComplete)
	s.True(complete.Interrupted, "a failed synthesis produced no speech")
	s.Zero(complete.AudioDurationMs)
}

// Defect: a connection that Mistral drops is reported as a failure of the router.
func (s *MistralSocketSuite) TestAConnectionMistralDropsIsAProviderFailure() {
	fake := &fakeMistral{server: httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = connection.Close()
		}
	}))}
	defer fake.server.Close()
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))

	failure := first[tts.Error](s, s.settle(provider))
	_, vendor := errors.AsType[*providerfailure.Error](failure.Err)
	s.True(vendor, "the error is %v", failure.Err)
}

// Defect: a barge-in before Mistral answers is reported as a failure.
func (s *MistralSocketSuite) TestAnInterruptBeforeTheAnswerIsABargeInNotAFailure() {
	arrived := make(chan struct{})
	fake := &fakeMistral{server: httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The server sees the client go only after the body is read.
		_, _ = io.ReadAll(r.Body)
		close(arrived)
		<-r.Context().Done()
	}))}
	defer fake.server.Close()
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))
	<-arrived
	s.Require().NoError(provider.Interrupt())

	events := s.settle(provider)
	for _, event := range events {
		_, failed := event.(tts.Error)
		s.False(failed, "the event is %#v", event)
	}
	s.True(events[len(events)-1].(tts.SynthesisComplete).Interrupted)
}

func (s *MistralSocketSuite) TestInterruptStopsTheAudioMidResponse() {
	fake := newFakeMistral()
	defer fake.server.Close()
	// A long response delivered slowly, so the interrupt lands while it is streaming.
	fake.samples, fake.samplesPerWrite = 240_000, 2400
	fake.pause = 20 * time.Millisecond
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "a very long sentence", Final: true}))
	s.collect(provider, func(event tts.Event) bool {
		_, ok := event.(tts.AudioChunk)
		return ok
	})
	s.Require().NoError(provider.Interrupt())

	events := s.settle(provider)
	complete := events[len(events)-1].(tts.SynthesisComplete)
	s.True(complete.Interrupted)
	s.Less(complete.AudioDurationMs, 10_000.0, "barge-in should not bill the whole utterance")
	for _, event := range events {
		_, failed := event.(tts.Error)
		s.False(failed, "barge-in is not a provider failure")
	}
}

func (s *MistralSocketSuite) TestAResponseThatOutlivesTheTimeoutIsAFailureNotABargeIn() {
	fake := newFakeMistral()
	defer fake.server.Close()
	fake.samples, fake.samplesPerWrite = 240_000, 2400
	fake.pause = 20 * time.Millisecond
	provider := s.start(fake, Options{Timeout: 500 * time.Millisecond})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "a very long sentence", Final: true}))

	var failures []tts.Error
	for _, event := range s.settle(provider) {
		if failure, ok := event.(tts.Error); ok {
			failures = append(failures, failure)
		}
	}
	s.Require().Len(failures, 1, "nobody cut in: the provider ran out of time")
	s.ErrorIs(failures[0].Err, context.DeadlineExceeded)
	s.Equal("audio", failures[0].Context)
}

// A Mistral that runs out the timeout before answering failed as much as one that stops
// mid-answer: it counts against the model, not as an internal error.
func (s *MistralSocketSuite) TestATimeoutBeforeTheAnswerIsAProviderFailure() {
	fake := newFakeMistral()
	defer fake.server.Close()
	fake.stall = 5 * time.Second
	provider := s.start(fake, Options{Timeout: 100 * time.Millisecond})

	s.Require().NoError(provider.Synthesize(tts.Request{Text: "hello", Final: true}))

	var failures []tts.Error
	for _, event := range s.settle(provider) {
		if failure, ok := event.(tts.Error); ok {
			failures = append(failures, failure)
		}
	}
	s.Require().Len(failures, 1)
	s.ErrorIs(failures[0].Err, context.DeadlineExceeded)
	_, vendor := errors.AsType[*providerfailure.Error](failures[0].Err)
	s.True(vendor, "the error is %v", failures[0].Err)
	s.Equal("request", failures[0].Context)
}

func (s *MistralSocketSuite) TestCloseSettlesAResponseStillStreaming() {
	fake := newFakeMistral()
	defer fake.server.Close()
	fake.samples, fake.samplesPerWrite = 240_000, 2400
	fake.pause = 20 * time.Millisecond
	provider := s.start(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "a long answer", Final: true}))
	s.collect(provider, func(event tts.Event) bool {
		_, ok := event.(tts.AudioChunk)
		return ok
	})

	s.Require().NoError(provider.Close())

	var completes []tts.SynthesisComplete
	for event := range provider.Events() {
		if complete, ok := event.(tts.SynthesisComplete); ok {
			completes = append(completes, complete)
		}
	}
	s.Require().Len(completes, 1, "a response cut off by the hang-up is still billed")
	s.Equal("u1", completes[0].SynthesisID)
	s.EqualValues(len("a long answer"), completes[0].Characters, "the text Mistral was sent")
	s.True(completes[0].Interrupted)
}
