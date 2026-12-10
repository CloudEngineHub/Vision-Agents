package microsoft

import (
	_ "embed"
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

//go:embed testdata/transcribe_diarized.json
var diarizedResponse []byte

type capturedUpload struct {
	method        string
	path          string
	query         string
	apiKey        string
	audioFilename string
	audioBytes    []byte
	hasAudio      bool
	definition    string
}

type MicrosoftPrerecordedSuite struct {
	suite.Suite

	server *httptest.Server

	mu       sync.Mutex
	status   int
	response []byte
	last     *capturedUpload
}

func TestMicrosoftPrerecordedSuite(t *testing.T) {
	suite.Run(t, new(MicrosoftPrerecordedSuite))
}

func (s *MicrosoftPrerecordedSuite) SetupSuite() {
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture := &capturedUpload{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			apiKey: r.Header.Get("Ocp-Apim-Subscription-Key"),
		}
		reader, err := r.MultipartReader()
		if err == nil {
			for {
				part, err := reader.NextPart()
				if err != nil {
					break
				}
				data, _ := io.ReadAll(part)
				switch part.FormName() {
				case "audio":
					capture.hasAudio = true
					capture.audioFilename = part.FileName()
					capture.audioBytes = data
				case "definition":
					capture.definition = string(data)
				}
				_ = part.Close()
			}
		}

		s.mu.Lock()
		s.last = capture
		status := s.status
		body := s.response
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
}

func (s *MicrosoftPrerecordedSuite) SetupTest() {
	s.T().Setenv(apiKeyEnvVar, "")
	s.T().Setenv(endpointEnvVar, "")
	s.T().Setenv(speechEndpointEnvVar, "")

	s.mu.Lock()
	s.status = http.StatusOK
	s.response = diarizedResponse
	s.last = nil
	s.mu.Unlock()
}

func (s *MicrosoftPrerecordedSuite) newPrerecorded(options PrerecordedOptions) *Prerecorded {
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	if options.Endpoint == "" {
		options.Endpoint = s.server.URL
	}
	provider, err := NewPrerecorded(options)
	s.Require().NoError(err)
	return provider
}

func (s *MicrosoftPrerecordedSuite) TestNewPrerecordedRequiresAPIKey() {
	_, err := NewPrerecorded(PrerecordedOptions{Endpoint: "https://example.cognitiveservices.azure.com"})
	s.ErrorContains(err, "api key is required")
}

func (s *MicrosoftPrerecordedSuite) TestNewPrerecordedRequiresAnEndpoint() {
	_, err := NewPrerecorded(PrerecordedOptions{APIKey: "k"})
	s.ErrorContains(err, "endpoint is required")
}

func (s *MicrosoftPrerecordedSuite) TestNewPrerecordedFallsBackToTheEnvironment() {
	s.T().Setenv(apiKeyEnvVar, "env-key")
	s.T().Setenv(endpointEnvVar, "https://foundry.services.ai.azure.com")

	provider, err := NewPrerecorded(PrerecordedOptions{})
	s.Require().NoError(err)
	s.Equal("env-key", provider.options.APIKey)
	s.Equal("https://foundry.services.ai.azure.com", provider.options.Endpoint)
	s.Equal(PrerecordedModel, provider.Model())
	s.Equal(ProviderName, provider.Provider())

	s.T().Setenv(speechEndpointEnvVar, "https://speech.cognitiveservices.azure.com")
	override, err := NewPrerecorded(PrerecordedOptions{})
	s.Require().NoError(err)
	s.Equal("https://speech.cognitiveservices.azure.com", override.options.Endpoint)
}

func (s *MicrosoftPrerecordedSuite) TestNewPrerecordedRefusesAnEndpointWithAPathOrMissingScheme() {
	_, err := NewPrerecorded(PrerecordedOptions{APIKey: "k", Endpoint: "https://example.cognitiveservices.azure.com/speechtotext"})
	s.ErrorContains(err, "resource root")

	_, err = NewPrerecorded(PrerecordedOptions{APIKey: "k", Endpoint: "example.cognitiveservices.azure.com"})
	s.ErrorContains(err, "https://")
}

func (s *MicrosoftPrerecordedSuite) TestTranscribeURLUsesTheFastTranscriptionPath() {
	endpoint, err := transcribeURL("https://example.cognitiveservices.azure.com/")
	s.Require().NoError(err)
	s.Equal("https://example.cognitiveservices.azure.com/speechtotext/transcriptions:transcribe?api-version=2025-10-15", endpoint)
}

func (s *MicrosoftPrerecordedSuite) TestAudioUploadSendsMultipartAudioAndDefinition() {
	provider := s.newPrerecorded(PrerecordedOptions{})
	mp3 := []byte("ID3\x04\x00fake-mp3-audio")

	transcription, err := provider.Transcribe(s.T().Context(), stt.Recording{Audio: mp3})
	s.Require().NoError(err)

	s.Require().NotNil(s.last)
	s.Equal(http.MethodPost, s.last.method)
	s.Equal(prerecordedPath, s.last.path)
	s.Equal("api-version=2025-10-15", s.last.query)
	s.Equal("test-key", s.last.apiKey)
	s.True(s.last.hasAudio)
	s.Equal("audio.mp3", s.last.audioFilename)
	s.Equal(mp3, s.last.audioBytes)
	s.JSONEq(`{"enhancedMode":{"enabled":true,"model":"MAI-Transcribe-2.5"}}`, s.last.definition)

	s.Equal("Good afternoon. Hi there.", transcription.Text)
	s.Equal("en-US", transcription.Language)
	s.Equal(int64(4320), transcription.AudioDurationMs)
	s.Equal([]string{"speaker_1", "speaker_2"}, transcription.Speakers)
	s.Require().Len(transcription.Words, 4)
	s.Equal(stt.Word{Text: "Good", StartMs: 200, EndMs: 500, Confidence: 0.94, Speaker: "speaker_1"}, transcription.Words[0])
	s.Equal(stt.Word{Text: "there.", StartMs: 1650, EndMs: 2150, Confidence: 0.91, Speaker: "speaker_2"}, transcription.Words[3])
}

func (s *MicrosoftPrerecordedSuite) TestAudioURLSendsAudioURLInsideDefinitionWithoutAnAudioPart() {
	provider := s.newPrerecorded(PrerecordedOptions{})

	_, err := provider.Transcribe(s.T().Context(), stt.Recording{URL: "https://example.com/call.wav"})
	s.Require().NoError(err)

	s.Require().NotNil(s.last)
	s.False(s.last.hasAudio)
	s.JSONEq(`{
		"audioUrl": "https://example.com/call.wav",
		"enhancedMode": {"enabled": true, "model": "MAI-Transcribe-2.5"}
	}`, s.last.definition)
}

func (s *MicrosoftPrerecordedSuite) TestRecordingOptionsMapToFastTranscriptionDefinition() {
	provider := s.newPrerecorded(PrerecordedOptions{})
	encoded, err := json.Marshal(provider.definition(stt.Recording{
		Languages:   []string{"es"},
		Diarize:     true,
		Words:       true,
		FillerWords: true,
		Keyterms:    []string{"  Stream ", "", "MAI-Transcribe"},
	}))
	s.Require().NoError(err)

	s.JSONEq(`{
		"locales": ["es"],
		"enhancedMode": {
			"enabled": true,
			"model": "MAI-Transcribe-2.5",
			"modelOptions": {
				"timestamps": "word",
				"transcribeStyle": "verbatim"
			}
		},
		"diarization": {"enabled": true},
		"phraseList": {"phrases": ["Stream", "MAI-Transcribe"]}
	}`, string(encoded))
}

func (s *MicrosoftPrerecordedSuite) TestMultipleLanguageHintsLeaveDetectionToTheModel() {
	provider := s.newPrerecorded(PrerecordedOptions{})
	def := provider.definition(stt.Recording{Languages: []string{"en", "es"}})

	s.Empty(def.Locales)
}

func (s *MicrosoftPrerecordedSuite) TestResponseFallsBackToPhraseTextWhenCombinedPhrasesIsEmpty() {
	s.mu.Lock()
	s.response = []byte(`{
		"durationMilliseconds": 1500,
		"phrases": [
			{"offsetMilliseconds": 0, "durationMilliseconds": 700, "text": "First.", "locale": "fr"},
			{"offsetMilliseconds": 800, "durationMilliseconds": 600, "text": "Second.", "locale": "fr"}
		]
	}`)
	s.mu.Unlock()

	transcription, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{Audio: []byte("RIFF\x00\x00\x00\x00WAVE")})
	s.Require().NoError(err)
	s.Equal("First. Second.", transcription.Text)
	s.Equal("fr", transcription.Language)
	s.Equal(int64(1500), transcription.AudioDurationMs)
}

func (s *MicrosoftPrerecordedSuite) TestNon200ResponseReturnsAnErrorWithStatusAndBody() {
	s.mu.Lock()
	s.status = http.StatusBadRequest
	s.response = []byte(`{"code":"InvalidRequest","message":"unsupported model"}`)
	s.mu.Unlock()

	_, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{Audio: []byte("fLaCdata")})
	s.ErrorContains(err, "400 Bad Request")
	s.ErrorContains(err, "unsupported model")
	s.Equal("audio.flac", s.last.audioFilename)
}

// Defect: a failed transcription job says that the router failed when Azure refused the audio.
func (s *MicrosoftPrerecordedSuite) TestARefusalOfAzureIsAFailureOfTheVendor() {
	s.mu.Lock()
	s.status = http.StatusInternalServerError
	s.response = []byte(`{"code":"InternalServerError","message":"internal"}`)
	s.mu.Unlock()

	_, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{Audio: []byte("fLaCdata")})

	_, vendor := errors.AsType[*providerfailure.Error](err)
	s.True(vendor, "the error is %v", err)
}

func (s *MicrosoftPrerecordedSuite) TestInvalidRecordingIsRefusedBeforeDialing() {
	_, err := s.newPrerecorded(PrerecordedOptions{}).Transcribe(s.T().Context(), stt.Recording{})
	s.ErrorContains(err, "source must have url or audio")
	s.Nil(s.last)
}
