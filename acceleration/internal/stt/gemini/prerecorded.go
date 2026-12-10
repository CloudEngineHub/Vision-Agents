package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// PrerecordedModel is Google's batch transcription model for pre-recorded audio.
const PrerecordedModel = "gemini-transcribe-1"

// DefaultInteractionsURL is the Interactions API endpoint that serves Gemini Transcribe 1.
const DefaultInteractionsURL = "https://generativelanguage.googleapis.com/v1beta/interactions"

const (
	// prerecordedTimeout bounds one transcription. Gemini Transcribe 1 accepts up to 8 hours
	// of audio per request, so this matches Deepgram and Microsoft's batch timeout.
	prerecordedTimeout = 30 * time.Minute
	// audioTokenDurationMs converts audio input tokens to milliseconds: Gemini tokenizes audio
	// at 25 tokens per second (40 ms per token).
	audioTokenDurationMs = 40
)

// PrerecordedOptions configures the batch transcriber. APIKey falls back to GOOGLE_API_KEY.
type PrerecordedOptions struct {
	APIKey string
	Model  string
	// URL overrides DefaultInteractionsURL, for a proxy or a test server.
	URL    string
	Logger *slog.Logger
}

// Prerecorded transcribes whole recordings through Gemini's Interactions API using
// gemini-transcribe-1.
type Prerecorded struct {
	options PrerecordedOptions
	client  *http.Client
	logger  *slog.Logger
}

var _ stt.Transcriber = (*Prerecorded)(nil)

// NewPrerecorded validates the options and returns a batch transcriber.
func NewPrerecorded(options PrerecordedOptions) (*Prerecorded, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 {
		return nil, stack.Wrap(fmt.Errorf("gemini: api key is required (set %s)", apiKeyEnvVar))
	}
	options.APIKey = keys.Peek()
	if options.Model == "" {
		options.Model = PrerecordedModel
	}
	if options.URL == "" {
		options.URL = DefaultInteractionsURL
	}
	if !strings.HasPrefix(options.URL, "http://") && !strings.HasPrefix(options.URL, "https://") {
		return nil, stack.Wrap(fmt.Errorf("gemini: url must be http:// or https://, got %s", options.URL))
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Prerecorded{
		options: options,
		client:  keys.WrapClient(&http.Client{Timeout: prerecordedTimeout}, keypool.Header("x-goog-api-key", "")),
		logger:  logger.With("provider", ProviderName, "model", options.Model),
	}, nil
}

// Start is what routing.Provider asks for. There is no connection to open.
func (p *Prerecorded) Start(context.Context) error { return nil }

// Close is what routing.Provider asks for.
func (p *Prerecorded) Close() error { return nil }

// Provider is the stable provider name used in stats.
func (p *Prerecorded) Provider() string { return ProviderName }

// Model is the model identifier used in stats.
func (p *Prerecorded) Model() string { return p.options.Model }

// Transcribe sends the recording and reads back the whole transcript.
func (p *Prerecorded) Transcribe(ctx context.Context, recording stt.Recording) (stt.Transcription, error) {
	if err := recording.Validate(); err != nil {
		return stt.Transcription{}, stack.Wrap(err)
	}
	if recording.Smart && (recording.Diarize || recording.Words) {
		return stt.Transcription{}, stack.Wrap(errors.New("gemini: smart mode cannot be combined with diarization or word timestamps"))
	}

	request, err := p.request(ctx, recording)
	if err != nil {
		return stt.Transcription{}, stack.Wrap(err)
	}

	// A failure after the request is sent is Google's, unless the router cancelled the request
	// or its time ran out.
	response, err := p.client.Do(request)
	if err != nil {
		err = fmt.Errorf("gemini: transcribe: %w", err)
		if ctx.Err() == nil {
			err = providerfailure.Wrap(err)
		}
		return stt.Transcription{}, stack.Wrap(err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		err = fmt.Errorf("gemini: read transcript: %w", err)
		if ctx.Err() == nil {
			err = providerfailure.Wrap(err)
		}
		return stt.Transcription{}, stack.Wrap(err)
	}
	if response.StatusCode != http.StatusOK {
		return stt.Transcription{}, stack.Wrap(providerfailure.Wrap(fmt.Errorf("gemini: transcribe: %s: %s",
			response.Status, strings.TrimSpace(string(body)))))
	}

	var decoded interactionResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return stt.Transcription{}, stack.Wrap(providerfailure.Wrap(fmt.Errorf("gemini: decode transcript: %w", err)))
	}
	if decoded.Status != "" && decoded.Status != "completed" {
		return stt.Transcription{}, stack.Wrap(providerfailure.Wrap(fmt.Errorf("gemini: transcribe: interaction %s ended with status %s",
			decoded.ID, decoded.Status)))
	}
	return decoded.transcription(), nil
}

type interactionRequest struct {
	Model            string                       `json:"model"`
	Input            []interactionInput           `json:"input"`
	GenerationConfig *interactionGenerationConfig `json:"generation_config,omitempty"`
}

type interactionInput struct {
	Type     string `json:"type"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
	MimeType string `json:"mime_type"`
}

type interactionGenerationConfig struct {
	TranscriptionConfig *interactionTranscriptionConfig `json:"transcription_config,omitempty"`
}

type interactionTranscriptionConfig struct {
	LanguageCodes    []string `json:"language_codes,omitempty"`
	CustomVocabulary []string `json:"custom_vocabulary,omitempty"`
	Mode             any      `json:"mode,omitempty"`
}

type verbatimModeConfig struct {
	Type                   string   `json:"type"`
	DiarizationMode        string   `json:"diarization_mode,omitempty"`
	TimestampGranularities []string `json:"timestamp_granularities,omitempty"`
}

// payload maps a recording and its options into an Interactions API request body.
func (p *Prerecorded) payload(recording stt.Recording) interactionRequest {
	var input interactionInput
	if recording.URL != "" {
		input = interactionInput{
			Type:     "audio",
			URI:      recording.URL,
			MimeType: audioMimeTypeForURL(recording.URL),
		}
	} else {
		input = interactionInput{
			Type:     "audio",
			Data:     base64.StdEncoding.EncodeToString(recording.Audio),
			MimeType: audioMimeTypeForBytes(recording.Audio),
		}
	}

	req := interactionRequest{
		Model: p.options.Model,
		Input: []interactionInput{input},
	}

	cfg := &interactionTranscriptionConfig{
		LanguageCodes:    recording.Languages,
		CustomVocabulary: stt.CleanKeyterms(recording.Keyterms),
	}
	switch {
	case recording.Smart:
		cfg.Mode = "smart"
	case recording.Diarize || recording.Words:
		mode := verbatimModeConfig{Type: "verbatim"}
		if recording.Diarize {
			mode.DiarizationMode = "speaker"
		}
		if recording.Words {
			mode.TimestampGranularities = []string{"word"}
		}
		cfg.Mode = mode
	case recording.FillerWords:
		cfg.Mode = "verbatim"
	}

	if len(cfg.LanguageCodes) > 0 || len(cfg.CustomVocabulary) > 0 || cfg.Mode != nil {
		req.GenerationConfig = &interactionGenerationConfig{TranscriptionConfig: cfg}
	}
	return req
}

func (p *Prerecorded) request(ctx context.Context, recording stt.Recording) (*http.Request, error) {
	encoded, err := json.Marshal(p.payload(recording))
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("gemini: encode request: %w", err))
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.options.URL, bytes.NewReader(encoded))
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("gemini: build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-goog-api-key", p.options.APIKey)
	return request, nil
}

// audioMimeTypeForBytes sniffs the container header of inline bytes, since the Interactions
// API refuses an audio input without a mime_type.
func audioMimeTypeForBytes(audio []byte) string {
	switch {
	case len(audio) >= 12 && bytes.Equal(audio[:4], []byte("RIFF")) && bytes.Equal(audio[8:12], []byte("WAVE")):
		return "audio/wav"
	case len(audio) >= 12 && bytes.Equal(audio[:4], []byte("FORM")) &&
		(bytes.Equal(audio[8:12], []byte("AIFF")) || bytes.Equal(audio[8:12], []byte("AIFC"))):
		return "audio/aiff"
	case len(audio) >= 4 && bytes.Equal(audio[:4], []byte("fLaC")):
		return "audio/flac"
	case len(audio) >= 4 && bytes.Equal(audio[:4], []byte("OggS")):
		return "audio/ogg"
	case len(audio) >= 3 && bytes.Equal(audio[:3], []byte("ID3")):
		return "audio/mp3"
	case len(audio) >= 2 && audio[0] == 0xff && audio[1]&0xf6 == 0xf0:
		return "audio/aac"
	case len(audio) >= 2 && audio[0] == 0xff && audio[1]&0xe0 == 0xe0:
		return "audio/mp3"
	case len(audio) >= 4 && bytes.Equal(audio[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return "audio/webm"
	case len(audio) >= 8 && bytes.Equal(audio[4:8], []byte("ftyp")):
		return "audio/m4a"
	default:
		return "audio/wav"
	}
}

// audioMimeTypeForURL infers the audio MIME type from a URL's path extension.
func audioMimeTypeForURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "audio/mp3"
	}
	switch strings.ToLower(path.Ext(parsed.Path)) {
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mp3"
	case ".aiff", ".aif":
		return "audio/aiff"
	case ".aac":
		return "audio/aac"
	case ".ogg", ".oga":
		return "audio/ogg"
	case ".flac":
		return "audio/flac"
	case ".mpeg", ".mpg":
		return "audio/mpeg"
	case ".m4a", ".mp4":
		return "audio/m4a"
	case ".opus":
		return "audio/opus"
	case ".webm":
		return "audio/webm"
	default:
		return "audio/mp3"
	}
}

type interactionResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Usage  struct {
		InputTokensByModality []struct {
			Modality string `json:"modality"`
			Tokens   int64  `json:"tokens"`
		} `json:"input_tokens_by_modality"`
	} `json:"usage"`
	Steps []struct {
		Type    string `json:"type"`
		Content []struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Annotations []struct {
				Type         string `json:"type"`
				Text         string `json:"text"`
				Speaker      string `json:"speaker"`
				LanguageCode string `json:"language_code"`
				StartOffset  string `json:"start_offset"`
				EndOffset    string `json:"end_offset"`
			} `json:"annotations"`
		} `json:"content"`
	} `json:"steps"`
}

func (r interactionResponse) transcription() stt.Transcription {
	var transcription stt.Transcription
	for _, m := range r.Usage.InputTokensByModality {
		if m.Modality == "audio" && m.Tokens > 0 {
			transcription.AudioDurationMs = m.Tokens * audioTokenDurationMs
			break
		}
	}

	var parts []string
	seen := map[string]struct{}{}
	var maxEndMs int64

	for _, step := range r.Steps {
		if step.Type != "" && step.Type != "model_output" {
			continue
		}
		for _, content := range step.Content {
			if content.Type != "" && content.Type != "text" {
				continue
			}
			if text := strings.TrimSpace(content.Text); text != "" {
				parts = append(parts, text)
			}
			for _, ann := range content.Annotations {
				if ann.Type != "word_info" {
					continue
				}
				if transcription.Language == "" && ann.LanguageCode != "" {
					transcription.Language = ann.LanguageCode
				}
				speaker := normalizeSpeaker(ann.Speaker)
				if speaker != "" {
					if _, known := seen[speaker]; !known {
						seen[speaker] = struct{}{}
						transcription.Speakers = append(transcription.Speakers, speaker)
					}
				}
				// Without timestamp_granularities, word_info spans a whole segment with no offsets.
				if ann.StartOffset != "" || ann.EndOffset != "" {
					startMs := parseOffsetMs(ann.StartOffset)
					endMs := parseOffsetMs(ann.EndOffset)
					if endMs > maxEndMs {
						maxEndMs = endMs
					}
					transcription.Words = append(transcription.Words, stt.Word{
						Text:    ann.Text,
						StartMs: startMs,
						EndMs:   endMs,
						Speaker: speaker,
					})
				}
			}
		}
	}

	transcription.Text = strings.Join(parts, " ")
	if transcription.AudioDurationMs == 0 && maxEndMs > 0 {
		transcription.AudioDurationMs = maxEndMs
	}
	return transcription
}

// normalizeSpeaker maps Gemini's "spk:0" labels to the "speaker_0" form Deepgram and
// Microsoft already emit.
func normalizeSpeaker(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	if id, ok := strings.CutPrefix(label, "spk:"); ok {
		return "speaker_" + id
	}
	return label
}

func parseOffsetMs(offset string) int64 {
	if offset == "" {
		return 0
	}
	d, err := time.ParseDuration(offset)
	if err != nil {
		return 0
	}
	return d.Milliseconds()
}
