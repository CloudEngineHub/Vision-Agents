package mistral

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

type MistralSuite struct {
	suite.Suite
}

func TestMistralSuite(t *testing.T) {
	suite.Run(t, new(MistralSuite))
}

// newTTS returns a provider that is wired up but never started.
func (s *MistralSuite) newTTS(options Options) *TTS {
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	provider, err := New(options)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	return provider
}

// drain returns what the provider has emitted so far without waiting for more.
func (s *MistralSuite) drain(provider *TTS) []tts.Event {
	var events []tts.Event
	for {
		select {
		case event := <-provider.Events():
			events = append(events, event)
		default:
			return events
		}
	}
}

// float32Bytes is samples as Mistral's pcm answer carries them: little-endian float32.
func float32Bytes(samples ...float32) []byte {
	raw := make([]byte, len(samples)*sampleBytes)
	for i, sample := range samples {
		binary.LittleEndian.PutUint32(raw[i*sampleBytes:], math.Float32bits(sample))
	}
	return raw
}

// sse is a streamed answer: a delta event per piece of audio, then speech.audio.done when
// done is set.
func sse(done bool, pieces ...[]byte) string {
	var body strings.Builder
	for _, piece := range pieces {
		fmt.Fprintf(&body, "event: %s\ndata: {\"type\":%q,\"audio_data\":%q}\n\n",
			eventDelta, eventDelta, base64.StdEncoding.EncodeToString(piece))
	}
	if done {
		fmt.Fprintf(&body, "event: %s\ndata: {\"type\":%q,\"usage\":{\"prompt_tokens\":3}}\n\n", eventDone, eventDone)
	}
	return body.String()
}

// samplesOf is every sample the provider emitted, in order.
func (s *MistralSuite) samplesOf(events []tts.Event) []int16 {
	var samples []int16
	for _, event := range events {
		if chunk, ok := event.(tts.AudioChunk); ok {
			s.Equal(DefaultSampleRate, chunk.Audio.SampleRate)
			samples = append(samples, chunk.Audio.Samples...)
		}
	}
	return samples
}

// failingReader hands back its audio and then the error a transfer aborted mid-stream ends
// with.
type failingReader struct {
	audio []byte
	err   error
}

func (r *failingReader) Read(buffer []byte) (int, error) {
	if len(r.audio) == 0 {
		return 0, r.err
	}
	read := copy(buffer, r.audio)
	r.audio = r.audio[read:]
	return read, nil
}

func (s *MistralSuite) TestNewRequiresAPIKey() {
	s.T().Setenv("MISTRAL_API_KEY", "")

	_, err := New(Options{})
	s.ErrorContains(err, "api key is required")
	s.ErrorContains(err, "MISTRAL_API_KEY")
}

func (s *MistralSuite) TestNewFallsBackToEnv() {
	s.T().Setenv("MISTRAL_API_KEY", "from-env")

	provider, err := New(Options{})
	s.Require().NoError(err)
	s.Equal("from-env", provider.options.APIKey)
}

func (s *MistralSuite) TestNewDefaultsToTheModel() {
	provider := s.newTTS(Options{})
	s.Equal("voxtral-mini-tts-3-1", DefaultModel)
	s.Equal(DefaultModel, provider.Model())
	s.Equal(ProviderName, provider.Provider())
	s.Equal(DefaultSampleRate, provider.SampleRate())
	s.Equal(DefaultVoice, provider.Voice(), "Mistral refuses a request with no voice")
	s.False(provider.Streaming(), "one POST per utterance means whole sentences only")
	s.False(provider.Performs())
	s.Empty(provider.Prompt())
}

func (s *MistralSuite) TestSynthesizeFailsBeforeStart() {
	err := s.newTTS(Options{}).Synthesize(tts.Request{Text: "hello", Final: true})
	s.ErrorContains(err, "not started")
}

func (s *MistralSuite) TestSynthesizeFailsAfterClose() {
	provider := s.newTTS(Options{})
	s.Require().NoError(provider.Close())

	err := provider.Synthesize(tts.Request{Text: "hello", Final: true})
	s.ErrorContains(err, "session closed")
}

func (s *MistralSuite) TestAPartialWithoutAnIdIsRejected() {
	provider := s.newTTS(Options{})
	s.Require().NoError(provider.Start(context.Background()))

	err := provider.Synthesize(tts.Request{Text: "hello"})
	s.ErrorContains(err, "a partial request needs an id")
}

func (s *MistralSuite) TestAnEmptyUtteranceIsRejected() {
	provider := s.newTTS(Options{})
	s.Require().NoError(provider.Start(context.Background()))

	err := provider.Synthesize(tts.Request{Text: "   ", Final: true})
	s.ErrorContains(err, "nothing to say")
}

// Defect: float32 audio read as 16-bit PCM, which plays as noise at twice the length.
func (s *MistralSuite) TestFloatAudioBecomes16BitPCM() {
	provider := s.newTTS(Options{})

	interrupted := provider.stream(tts.NewSynthesis("u1"), strings.NewReader(sse(true, float32Bytes(0, 0.5, -0.5, 1, -1, 2))))

	s.False(interrupted)
	s.Equal([]int16{0, 16384, -16384, math.MaxInt16, -math.MaxInt16, math.MaxInt16}, s.samplesOf(s.drain(provider)),
		"one sample per four bytes, scaled to 16 bits and clipped")
}

// Defect: a sample split across two deltas is dropped or garbled.
func (s *MistralSuite) TestASampleSplitAcrossDeltasIsKept() {
	provider := s.newTTS(Options{})
	raw := float32Bytes(0.25, -0.25, 0.75)

	interrupted := provider.stream(tts.NewSynthesis("u1"), strings.NewReader(sse(true, raw[:5], raw[5:11], raw[11:])))

	s.False(interrupted)
	s.Equal([]int16{8192, -8192, 24575}, s.samplesOf(s.drain(provider)))
}

// Defect: an answer cut off before speech.audio.done is billed as a finished utterance.
func (s *MistralSuite) TestAnAnswerThatEndsBeforeDoneIsAProviderFailure() {
	provider := s.newTTS(Options{})

	interrupted := provider.stream(tts.NewSynthesis("u1"), strings.NewReader(sse(false, float32Bytes(0.5))))

	s.True(interrupted)
	events := s.drain(provider)
	s.Require().Len(events, 2)
	s.IsType(tts.AudioChunk{}, events[0])
	failure, ok := events[1].(tts.Error)
	s.Require().True(ok)
	_, vendor := errors.AsType[*providerfailure.Error](failure.Err)
	s.True(vendor, "the error is %v", failure.Err)
	s.ErrorContains(failure.Err, eventDone)
	s.Equal("audio", failure.Context)
}

// Defect: an error event in the stream is skipped and the utterance reported as spoken.
func (s *MistralSuite) TestAnErrorEventEndsTheUtterance() {
	provider := s.newTTS(Options{})
	body := sse(false, float32Bytes(0.5)) + "data: {\"type\":\"error\",\"message\":\"overloaded\"}\n\n" + sse(true)

	interrupted := provider.stream(tts.NewSynthesis("u1"), strings.NewReader(body))

	s.True(interrupted)
	events := s.drain(provider)
	s.Require().Len(events, 2)
	failure, ok := events[1].(tts.Error)
	s.Require().True(ok)
	s.ErrorContains(failure.Err, "overloaded")
}

// Mistral documents two events, and a preview may add one: an event that is neither audio,
// the end nor an error is skipped rather than failing every utterance.
func (s *MistralSuite) TestAnUnknownEventIsSkipped() {
	provider := s.newTTS(Options{})
	body := "data: {\"type\":\"speech.audio.usage\"}\n\n" + sse(false, float32Bytes(0.5)) + sse(true)

	interrupted := provider.stream(tts.NewSynthesis("u1"), strings.NewReader(body))

	s.False(interrupted)
	events := s.drain(provider)
	s.Require().Len(events, 1)
	s.IsType(tts.AudioChunk{}, events[0])
}

func (s *MistralSuite) TestANaNSampleIsSilence() {
	s.Equal([]int16{0, 16384}, fromFloat32(float32Bytes(float32(math.NaN()), 0.5)).Samples)
}

func (s *MistralSuite) TestAnAbortedTransferIsAnErrorAndCutsTheUtteranceShort() {
	provider := s.newTTS(Options{})
	synthesis := tts.NewSynthesis("u1")

	interrupted := provider.stream(synthesis, &failingReader{audio: []byte(sse(false, float32Bytes(0.5))), err: io.ErrUnexpectedEOF})

	s.True(interrupted)
	events := s.drain(provider)
	s.Require().Len(events, 2)
	s.IsType(tts.AudioChunk{}, events[0])
	failure, ok := events[1].(tts.Error)
	s.Require().True(ok)
	s.ErrorIs(failure.Err, io.ErrUnexpectedEOF)
	s.Equal("audio", failure.Context)
}

func (s *MistralSuite) TestACancelledReadIsBargeInNotAFailure() {
	provider := s.newTTS(Options{})

	interrupted := provider.stream(tts.NewSynthesis("u1"), &failingReader{err: context.Canceled})

	s.True(interrupted)
	s.Empty(s.drain(provider), "barge-in is not an error")
}

func (s *MistralSuite) TestCloseIsIdempotentAndClosesEvents() {
	provider := s.newTTS(Options{})

	s.Require().NoError(provider.Close())
	s.Require().NoError(provider.Close())

	for range provider.Events() {
	}
}

func (s *MistralSuite) TestSatisfiesTTSInterface() {
	var _ tts.TTS = s.newTTS(Options{})
	var _ tts.Voiced = s.newTTS(Options{})
}
