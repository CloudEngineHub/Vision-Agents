package gemini

import (
	"encoding/json"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

var sampleGenerated = []byte(`{
	"candidates": [{
		"content": {"role": "model", "parts": [
			{"text": "Good afternoon.", "audioTranscription": {"text": "Good afternoon.", "languageCode": "en", "speakerLabel": "spk:0", "words": [
				{"word": "Good", "startOffset": "0.200s", "endOffset": "0.500s"},
				{"word": "afternoon.", "startOffset": "0.500s", "endOffset": "1s"}
			]}},
			{"text": "Hi.", "audioTranscription": {"text": "Hi.", "languageCode": "en", "speakerLabel": "spk:1", "words": [
				{"word": "Hi.", "startOffset": "1.200s", "endOffset": "1.500s"}
			]}}
		]},
		"finishReason": "STOP"
	}],
	"usageMetadata": {"promptTokensDetails": [{"modality": "TEXT", "tokenCount": 152}, {"modality": "AUDIO", "tokenCount": 250}]}
}`)

// generated sends recording to a Google Cloud that answers with body.
func (s *GeminiPrerecordedSuite) generated(recording stt.Recording, body []byte) (stt.Transcription, generateRequest, error) {
	s.T().Setenv(apiKeyEnvVar, "")
	s.mu.Lock()
	s.status, s.response = http.StatusOK, body
	s.mu.Unlock()
	provider, err := NewPrerecorded(PrerecordedOptions{Vertex: onVertex(s.server.URL)})
	s.Require().NoError(err)
	s.Equal("vertex", provider.Provider())

	transcription, err := provider.Transcribe(s.T().Context(), recording)

	s.mu.Lock()
	defer s.mu.Unlock()
	var sent generateRequest
	s.Require().NoError(json.Unmarshal(s.last.body, &sent))
	return transcription, sent, err
}

func (s *GeminiPrerecordedSuite) TestARecordingOnGoogleCloudGoesToGenerateContentWithAToken() {
	_, sent, err := s.generated(stt.Recording{
		URL: "https://example.invalid/call.wav", Diarize: true, Words: true, Languages: []string{"en"}, Keyterms: []string{"Mia"},
	}, sampleGenerated)

	s.Require().NoError(err)
	s.Equal("/v1/projects/acme-project/locations/eu/publishers/google/models/gemini-transcribe-1:generateContent", s.last.path)
	s.Equal("Bearer a-token", s.last.authorization)
	s.Empty(s.last.apiKey)
	s.Equal(&fileData{FileURI: "https://example.invalid/call.wav", MimeType: "audio/wav"}, sent.Contents[0].Parts[0].FileData)
	s.Equal(generateTranscription{LanguageCodes: []string{"en"}, CustomVocabulary: []string{"Mia"}, WordTimestamp: true, Diarization: true},
		sent.GenerationConfig.AudioTranscriptionConfig)
}

func (s *GeminiPrerecordedSuite) TestATranscriptFromGoogleCloudHasItsSpeakersWordsAndDuration() {
	transcription, _, err := s.generated(stt.Recording{Audio: []byte("RIFF")}, sampleGenerated)

	s.Require().NoError(err)
	s.Equal("Good afternoon. Hi.", transcription.Text)
	s.Equal("en", transcription.Language)
	s.Equal([]string{"speaker_0", "speaker_1"}, transcription.Speakers)
	s.EqualValues(10_000, transcription.AudioDurationMs, "the audio tokens, and not the text ones")
	s.Require().Len(transcription.Words, 3)
	s.Equal(stt.Word{Text: "Hi.", StartMs: 1200, EndMs: 1500, Speaker: "speaker_1"}, transcription.Words[2])
}

func (s *GeminiPrerecordedSuite) TestSmartAndVerbatimAreModesOnGoogleCloudToo() {
	_, smart, err := s.generated(stt.Recording{Audio: []byte("RIFF"), Smart: true}, sampleGenerated)
	s.Require().NoError(err)
	s.Equal(ModeSmart, smart.GenerationConfig.AudioTranscriptionConfig.Mode)

	_, verbatim, err := s.generated(stt.Recording{Audio: []byte("RIFF"), FillerWords: true}, sampleGenerated)
	s.Require().NoError(err)
	s.Equal(ModeVerbatim, verbatim.GenerationConfig.AudioTranscriptionConfig.Mode)
}

func (s *GeminiPrerecordedSuite) TestATranscriptGoogleCloudCutShortIsAFailure() {
	_, _, err := s.generated(stt.Recording{Audio: []byte("RIFF")},
		[]byte(`{"candidates":[{"content":{"parts":[{"text":"Good"}]},"finishReason":"MAX_TOKENS"}]}`))

	s.ErrorContains(err, "stopped: MAX_TOKENS")
	var failure *providerfailure.Error
	s.ErrorAs(err, &failure, "another model is asked next")
}

func (s *GeminiPrerecordedSuite) TestARecordingGoogleCloudBlockedIsAFailure() {
	_, _, err := s.generated(stt.Recording{Audio: []byte("RIFF")}, []byte(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`))

	s.ErrorContains(err, "blocked: PROHIBITED_CONTENT")
}

func (s *GeminiPrerecordedSuite) TestATranscriptWithoutAudioUsageFallsBackToLastWordEnd() {
	transcription, _, err := s.generated(stt.Recording{Audio: []byte("RIFF")}, []byte(`{
		"candidates": [{
			"content": {"role": "model", "parts": [
				{"text": "Hi.", "audioTranscription": {"text": "Hi.", "languageCode": "en", "words": [
					{"word": "Hi.", "startOffset": "1.200s", "endOffset": "1.500s"}
				]}}
			]},
			"finishReason": "STOP"
		}]
	}`))

	s.Require().NoError(err)
	s.EqualValues(1500, transcription.AudioDurationMs)
}
