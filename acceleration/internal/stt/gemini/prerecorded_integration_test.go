//go:build integration

package gemini

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testaudio"
	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

// PrerecordedIntegrationSuite exercises gemini-transcribe-1 against Google's Interactions
// API, and against generateContent on Google Cloud when host is set.
type PrerecordedIntegrationSuite struct {
	suite.Suite

	host     string
	audio    []byte
	expected string
}

func TestPrerecordedIntegrationSuite(t *testing.T) {
	suite.Run(t, new(PrerecordedIntegrationSuite))
}

func TestPrerecordedOnVertexIntegrationSuite(t *testing.T) {
	for location, host := range vertexHosts {
		t.Run(location, func(t *testing.T) { suite.Run(t, &PrerecordedIntegrationSuite{host: host}) })
	}
}

func (s *PrerecordedIntegrationSuite) SetupSuite() {
	required := apiKeyEnvVar
	if s.host != "" {
		required = "VERTEX_PROJECT_ID"
	}
	if os.Getenv(required) == "" {
		s.T().Skipf("%s not set", required)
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
	var options PrerecordedOptions
	if s.host != "" {
		endpoint, err := vertex.New(s.host)
		s.Require().NoError(err)
		options.Vertex = endpoint
	}
	transcriber, err := NewPrerecorded(options)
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
