//go:build integration

package assemblyai

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/ttssuite"
)

type AssemblyAIIntegrationSuite struct {
	ttssuite.Suite
}

func TestAssemblyAIIntegrationSuite(t *testing.T) {
	suite.Run(t, &AssemblyAIIntegrationSuite{Suite: ttssuite.Suite{
		New: func() ttssuite.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires:           []string{apiKeyEnvVar},
		Interruptible:      true,
		MaxTimeToFirstByte: 2_000,
	}})
}

// loudness is the root mean square of 16-bit PCM, which is near zero for silence.
func loudness(chunks []tts.AudioChunk) float64 {
	var sum float64
	var count int
	for _, chunk := range chunks {
		for _, sample := range chunk.Audio.Samples {
			sum += float64(sample) * float64(sample)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(count))
}

// TestASentenceIsSpeechAtTheRateAskedFor checks the audio is speech rather than silence at
// a rate other than the native one, which the server resamples to.
func (s *AssemblyAIIntegrationSuite) TestASentenceIsSpeechAtTheRateAskedFor() {
	provider, err := New(Options{SampleRate: 16_000})
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)

	complete, chunks := s.Say(provider, tts.Request{ID: "u1", Text: "Hello there, this is a short test.", Final: true})

	s.Require().NotEmpty(chunks)
	samples := 0
	for _, chunk := range chunks {
		s.Equal(16_000, chunk.Audio.SampleRate)
		samples += len(chunk.Audio.Samples)
	}
	s.InDelta(complete.AudioDurationMs, float64(samples)/16, 1)
	s.Greater(loudness(chunks), 300.0, "the audio should be speech, not silence")
	s.T().Logf("time to first audio %.0f ms, %.0f ms of audio", complete.TimeToFirstByteMs, complete.AudioDurationMs)
}

// TestBeginSaysHowMuchTextTheServerHolds checks the limit is read where the server puts it,
// so the refusal of an over-long text follows the session rather than the default.
func (s *AssemblyAIIntegrationSuite) TestBeginSaysHowMuchTextTheServerHolds() {
	provider, err := New(Options{})
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)

	provider.mu.Lock()
	limit := provider.current.textLimit
	provider.mu.Unlock()
	s.Positive(limit, "Begin carried no text_max_buffer_chars where it is read")
	s.T().Logf("the server holds %d characters not yet synthesized", limit)
}

// TestTheUtteranceAfterABargeInIsHeardWhole is the Cancel frame live: what the server
// still sends of the cancelled request must not be taken for the next one.
func (s *AssemblyAIIntegrationSuite) TestTheUtteranceAfterABargeInIsHeardWhole() {
	provider := s.Started()
	defer s.Hangup(provider)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: ttssuite.Sentence + " " + ttssuite.Sentence, Final: true}))
	s.Collect(provider, func(event tts.Event) bool {
		_, ok := event.(tts.AudioChunk)
		return ok
	})
	s.Require().NoError(provider.Interrupt())
	interrupted, _ := s.Settled(provider)
	s.True(interrupted.Interrupted)

	complete, chunks := s.Say(provider, tts.Request{ID: "u2", Text: "And now something else.", Final: true})
	s.False(complete.Interrupted)
	s.Equal("u2", complete.SynthesisID)
	for _, chunk := range chunks {
		s.Equal("u2", chunk.SynthesisID)
	}
	s.Greater(complete.AudioDurationMs, 700.0)
	s.Less(complete.AudioDurationMs, 4_000.0, "the cancelled sentence's tail should not be counted")
}

// TestTheEUHostSpeaks is what lets router.yaml declare the EU instance.
func (s *AssemblyAIIntegrationSuite) TestTheEUHostSpeaks() {
	provider, err := New(Options{URL: "wss://tts.eu.assemblyai.com" + Path})
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)

	complete, chunks := s.Say(provider, tts.Request{ID: "u1", Text: ttssuite.Sentence, Final: true})
	s.Require().NotEmpty(chunks)
	s.Greater(loudness(chunks), 300.0)
	s.False(complete.Interrupted)
	s.T().Logf("EU time to first audio %.0f ms", complete.TimeToFirstByteMs)
}

// TestALanguageIsSpokenInItsDefaultVoice checks a language is sent as the name the socket
// takes, which closes the session on any other.
func (s *AssemblyAIIntegrationSuite) TestALanguageIsSpokenInItsDefaultVoice() {
	provider, err := New(Options{Language: "es"})
	s.Require().NoError(err)
	s.Start(provider)
	defer s.Hangup(provider)

	s.Equal("aai-antonioluis", provider.Voice())
	_, chunks := s.Say(provider, tts.Request{ID: "u1", Text: "Hola, ¿cómo estás hoy?", Final: true})
	s.NotEmpty(chunks)
}
