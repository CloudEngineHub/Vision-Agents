package gemini

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type capturedInteraction struct {
	method        string
	path          string
	apiKey        string
	authorization string
	contentType   string
	body          []byte
}

type GeminiPrerecordedSuite struct {
	suite.Suite

	server *httptest.Server

	mu       sync.Mutex
	status   int
	response []byte
	last     *capturedInteraction
}

func TestGeminiPrerecordedSuite(t *testing.T) {
	suite.Run(t, new(GeminiPrerecordedSuite))
}

func (s *GeminiPrerecordedSuite) SetupSuite() {
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capture := &capturedInteraction{
			method:        r.Method,
			path:          r.URL.Path,
			apiKey:        r.Header.Get("x-goog-api-key"),
			authorization: r.Header.Get("Authorization"),
			contentType:   r.Header.Get("Content-Type"),
			body:          body,
		}

		s.mu.Lock()
		s.last = capture
		status := s.status
		resp := s.response
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(resp)
	}))
}

func (s *GeminiPrerecordedSuite) TearDownSuite() {
	s.server.Close()
}

var sampleDiarizedInteraction = []byte(`{
	"id": "v1_interaction_1",
	"status": "completed",
	"usage": {
		"input_tokens_by_modality": [
			{"modality": "audio", "tokens": 250},
			{"modality": "text", "tokens": 1}
		]
	},
	"steps": [
		{
			"type": "model_output",
			"content": [
				{
					"type": "text",
					"text": "Good afternoon. Hi there.",
					"annotations": [
						{"type": "word_info", "text": "Good", "start_offset": "0.200s", "end_offset": "0.500s", "speaker": "spk:0", "language_code": "en"},
						{"type": "word_info", "text": "afternoon.", "start_offset": "0.500s", "end_offset": "1s", "speaker": "spk:0", "language_code": "en"},
						{"type": "word_info", "text": "Hi", "start_offset": "1.200s", "end_offset": "1.500s", "speaker": "spk:1", "language_code": "en"},
						{"type": "word_info", "text": "there.", "start_offset": "1.650s", "end_offset": "2.150s", "speaker": "spk:1", "language_code": "en"}
					]
				}
			]
		}
	]
}`)

func (s *GeminiPrerecordedSuite) SetupTest() {
	s.T().Setenv(apiKeyEnvVar, "")

	s.mu.Lock()
	s.status = http.StatusOK
	s.response = sampleDiarizedInteraction
	s.last = nil
	s.mu.Unlock()
}

func (s *GeminiPrerecordedSuite) newPrerecorded(options PrerecordedOptions) *Prerecorded {
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	if options.URL == "" {
		options.URL = s.server.URL + "/v1beta/interactions"
	}
	provider, err := NewPrerecorded(options)
	s.Require().NoError(err)
	return provider
}

func (s *GeminiPrerecordedSuite) TestNewPrerecordedRequiresAPIKey() {
	_, err := NewPrerecorded(PrerecordedOptions{})
	s.ErrorContains(err, "api key is required")
}

func (s *GeminiPrerecordedSuite) TestNewPrerecordedFallsBackToEnv() {
	s.T().Setenv(apiKeyEnvVar, "env-key")

	provider, err := NewPrerecorded(PrerecordedOptions{})
	s.Require().NoError(err)
	s.Equal("env-key", provider.options.APIKey)
	s.Equal(ProviderName, provider.Provider())
	s.Equal(PrerecordedModel, provider.Model())
}

func (s *GeminiPrerecordedSuite) TestNewPrerecordedRejectsNonHTTPURL() {
	_, err := NewPrerecorded(PrerecordedOptions{APIKey: "k", URL: "wss://example.invalid/interactions"})
	s.ErrorContains(err, "url must be http:// or https://")
}

func (s *GeminiPrerecordedSuite) TestInlineAudioSendsBase64AndDecodesWordsSpeakersAndDuration() {
	provider := s.newPrerecorded(PrerecordedOptions{})
	mp3 := []byte("ID3\x04\x00fake-mp3-audio")

	transcription, err := provider.Transcribe(s.T().Context(), stt.Recording{Audio: mp3})
	s.Require().NoError(err)

	s.Require().NotNil(s.last)
	s.Equal(http.MethodPost, s.last.method)
	s.Equal("/v1beta/interactions", s.last.path)
	s.Equal("test-key", s.last.apiKey)
	s.Equal("application/json", s.last.contentType)

	expectedPayload, err := json.Marshal(map[string]any{
		"model": PrerecordedModel,
		"input": []map[string]string{{
			"type":      "audio",
			"data":      base64.StdEncoding.EncodeToString(mp3),
			"mime_type": "audio/mp3",
		}},
	})
	s.Require().NoError(err)
	s.JSONEq(string(expectedPayload), string(s.last.body))

	s.Equal("Good afternoon. Hi there.", transcription.Text)
	s.Equal("en", transcription.Language)
	s.Equal(int64(10000), transcription.AudioDurationMs, "250 audio tokens at 25 tok/s = 10,000 ms")
	s.Equal([]string{"speaker_0", "speaker_1"}, transcription.Speakers)
	s.Require().Len(transcription.Words, 4)
	s.Equal(stt.Word{Text: "Good", StartMs: 200, EndMs: 500, Speaker: "speaker_0"}, transcription.Words[0])
	s.Equal(stt.Word{Text: "afternoon.", StartMs: 500, EndMs: 1000, Speaker: "speaker_0"}, transcription.Words[1])
	s.Equal(stt.Word{Text: "there.", StartMs: 1650, EndMs: 2150, Speaker: "speaker_1"}, transcription.Words[3])
}

func (s *GeminiPrerecordedSuite) TestAudioURLSendsURIWithInferredMimeType() {
	provider := s.newPrerecorded(PrerecordedOptions{})

	_, err := provider.Transcribe(s.T().Context(), stt.Recording{URL: "https://example.com/recordings/call.wav?sig=1"})
	s.Require().NoError(err)

	s.Require().NotNil(s.last)
	s.JSONEq(`{
		"model": "gemini-transcribe-1",
		"input": [{
			"type": "audio",
			"uri": "https://example.com/recordings/call.wav?sig=1",
			"mime_type": "audio/wav"
		}]
	}`, string(s.last.body))
}

func (s *GeminiPrerecordedSuite) TestRecordingOptionsMapToTranscriptionConfig() {
	provider := s.newPrerecorded(PrerecordedOptions{})

	encoded, err := json.Marshal(provider.payload(stt.Recording{
		URL:         "https://example.com/clip.flac",
		Languages:   []string{"es", "en"},
		Diarize:     true,
		Words:       true,
		FillerWords: true,
		Keyterms:    []string{"  Stream ", "", "Gemini"},
	}))
	s.Require().NoError(err)

	s.JSONEq(`{
		"model": "gemini-transcribe-1",
		"input": [{
			"type": "audio",
			"uri": "https://example.com/clip.flac",
			"mime_type": "audio/flac"
		}],
		"generation_config": {
			"transcription_config": {
				"language_codes": ["es", "en"],
				"custom_vocabulary": ["Stream", "Gemini"],
				"mode": {
					"type": "verbatim",
					"diarization_mode": "speaker",
					"timestamp_granularities": ["word"]
				}
			}
		}
	}`, string(encoded))
}

func (s *GeminiPrerecordedSuite) TestSmartModeEncodesSmartAndRefusesDiarizeOrWords() {
	provider := s.newPrerecorded(PrerecordedOptions{})

	encoded, err := json.Marshal(provider.payload(stt.Recording{
		URL:   "https://example.com/clip.mp3",
		Smart: true,
	}))
	s.Require().NoError(err)
	s.JSONEq(`{
		"model": "gemini-transcribe-1",
		"input": [{"type": "audio", "uri": "https://example.com/clip.mp3", "mime_type": "audio/mp3"}],
		"generation_config": {"transcription_config": {"mode": "smart"}}
	}`, string(encoded))

	_, err = provider.Transcribe(s.T().Context(), stt.Recording{URL: "https://example.com/clip.mp3", Smart: true, Diarize: true})
	s.ErrorContains(err, "smart mode")
	s.Nil(s.last)

	_, err = provider.Transcribe(s.T().Context(), stt.Recording{URL: "https://example.com/clip.mp3", Smart: true, Words: true})
	s.ErrorContains(err, "smart mode")
	s.Nil(s.last)
}

func (s *GeminiPrerecordedSuite) TestSegmentAnnotationsWithoutOffsetsPopulateSpeakersAndLanguageButNotWords() {
	s.mu.Lock()
	s.response = []byte(`{
		"id": "v1_segment_only",
		"status": "completed",
		"usage": {"input_tokens_by_modality": [{"modality": "audio", "tokens": 100}]},
		"steps": [{
			"type": "model_output",
			"content": [{
				"type": "text",
				"text": "Hello world.",
				"annotations": [
					{"type": "word_info", "text": "Hello world.", "speaker": "spk:0", "language_code": "en"}
				]
			}]
		}]
	}`)
	s.mu.Unlock()

	transcription, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{
		Audio:   []byte("RIFF\x00\x00\x00\x00WAVE"),
		Diarize: true,
	})
	s.Require().NoError(err)
	s.Equal("Hello world.", transcription.Text)
	s.Equal("en", transcription.Language)
	s.Equal([]string{"speaker_0"}, transcription.Speakers)
	s.Empty(transcription.Words, "segment-level word_info without offsets is not word timings")
	s.Equal(int64(4000), transcription.AudioDurationMs)
}

func (s *GeminiPrerecordedSuite) TestDurationFallsBackToMaxWordEndOffsetWhenUsageOmitsAudioTokens() {
	s.mu.Lock()
	s.response = []byte(`{
		"id": "v1_no_usage",
		"status": "completed",
		"steps": [{
			"type": "model_output",
			"content": [{
				"type": "text",
				"text": "Hello",
				"annotations": [
					{"type": "word_info", "text": "Hello", "start_offset": "0.100s", "end_offset": "1.250s"}
				]
			}]
		}]
	}`)
	s.mu.Unlock()

	transcription, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{
		Audio: []byte("fLaCdata"),
	})
	s.Require().NoError(err)
	s.Equal(int64(1250), transcription.AudioDurationMs)
}

func (s *GeminiPrerecordedSuite) TestNon200AndFailedStatusAreVendorFailures() {
	s.mu.Lock()
	s.status = http.StatusBadRequest
	s.response = []byte(`{"error":{"message":"invalid audio","code":"invalid_request"}}`)
	s.mu.Unlock()

	_, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{Audio: []byte("OggSdata")})
	s.ErrorContains(err, "400 Bad Request")
	s.ErrorContains(err, "invalid audio")
	_, vendor := errors.AsType[*providerfailure.Error](err)
	s.True(vendor)

	s.mu.Lock()
	s.status = http.StatusOK
	s.response = []byte(`{"id":"v1_bad","status":"failed"}`)
	s.mu.Unlock()

	_, err = s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{Audio: []byte("OggSdata")})
	s.ErrorContains(err, "ended with status failed")
	_, vendor = errors.AsType[*providerfailure.Error](err)
	s.True(vendor)
}

func (s *GeminiPrerecordedSuite) TestInvalidRecordingIsRefusedBeforeDialing() {
	_, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{})
	s.ErrorContains(err, "source must have url or audio")
	s.Nil(s.last)
}
