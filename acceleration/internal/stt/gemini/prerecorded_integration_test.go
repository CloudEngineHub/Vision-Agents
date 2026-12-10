//go:build integration

package gemini

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testaudio"
	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// PrerecordedIntegrationSuite exercises gemini-transcribe-1 against Google's Interactions
// API.
type PrerecordedIntegrationSuite struct {
	suite.Suite

	audio    []byte
	expected string
}

func TestPrerecordedIntegrationSuite(t *testing.T) {
	suite.Run(t, new(PrerecordedIntegrationSuite))
}

func (s *PrerecordedIntegrationSuite) SetupSuite() {
	if os.Getenv(apiKeyEnvVar) == "" {
		s.T().Skipf("%s not set", apiKeyEnvVar)
	}

	path, err := testaudio.Asset("mia.mp3")
	s.Require().NoError(err)
	audio, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.audio = audio

	expected, err := testaudio.Reference("mia.mp3")
	s.Require().NoError(err)
	s.expected = expected
}

func (s *PrerecordedIntegrationSuite) transcribe(recording stt.Recording) stt.Transcription {
	transcriber, err := NewPrerecorded(PrerecordedOptions{})
	s.Require().NoError(err)

	recording.Audio = s.audio
	transcription, err := transcriber.Transcribe(s.T().Context(), recording)
	s.Require().NoError(err)
	return transcription
}

func (s *PrerecordedIntegrationSuite) TestTranscribesARecordingAccuratelyAndReportsDuration() {
	transcription := s.transcribe(stt.Recording{})

	s.GreaterOrEqual(testaudio.Accuracy(s.expected, transcription.Text), 0.9)
	s.Positive(transcription.AudioDurationMs, "billing depends on the reported audio duration")
	s.NotEmpty(transcription.Language)
}

func (s *PrerecordedIntegrationSuite) TestReturnsWordTimingsWhenRequested() {
	transcription := s.transcribe(stt.Recording{Words: true})

	s.GreaterOrEqual(testaudio.Accuracy(s.expected, transcription.Text), 0.9)
	s.Require().NotEmpty(transcription.Words)
	var prev int64
	for _, word := range transcription.Words {
		s.NotEmpty(word.Text)
		s.LessOrEqual(prev, word.StartMs)
		s.LessOrEqual(word.StartMs, word.EndMs)
		prev = word.StartMs
	}
}

func (s *PrerecordedIntegrationSuite) TestAcceptsDiarizationKeytermsAndVerbatimMode() {
	transcription := s.transcribe(stt.Recording{
		Diarize:     true,
		Words:       true,
		FillerWords: true,
		Keyterms:    []string{"Mia"},
	})

	s.GreaterOrEqual(testaudio.Accuracy(s.expected, transcription.Text), 0.9)
	s.Contains(transcription.Text, "Mia")
	s.NotEmpty(transcription.Speakers)
}

func (s *PrerecordedIntegrationSuite) TestAcceptsSmartMode() {
	transcription := s.transcribe(stt.Recording{Smart: true})

	s.GreaterOrEqual(testaudio.Accuracy(s.expected, transcription.Text), 0.9)
	s.Positive(transcription.AudioDurationMs)
}
