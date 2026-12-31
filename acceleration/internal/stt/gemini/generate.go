package gemini

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// generateRequest is the body of generateContent for a recording.
type generateRequest struct {
	Contents         []generateContent `json:"contents"`
	GenerationConfig generateConfig    `json:"generationConfig"`
}

type generateContent struct {
	Role  string         `json:"role"`
	Parts []generatePart `json:"parts"`
}

type generatePart struct {
	InlineData *blob     `json:"inlineData,omitempty"`
	FileData   *fileData `json:"fileData,omitempty"`
}

type fileData struct {
	FileURI  string `json:"fileUri"`
	MimeType string `json:"mimeType"`
}

type generateConfig struct {
	AudioTranscriptionConfig generateTranscription `json:"audioTranscriptionConfig"`
}

type generateTranscription struct {
	LanguageCodes    []string          `json:"languageCodes,omitempty"`
	CustomVocabulary []string          `json:"customVocabulary,omitempty"`
	Mode             TranscriptionMode `json:"mode,omitempty"`
	WordTimestamp    bool              `json:"wordTimestamp,omitempty"`
	Diarization      bool              `json:"diarization,omitempty"`
}

// generatePayload maps a recording and its options into a generateContent body.
func generatePayload(recording stt.Recording) generateRequest {
	var part generatePart
	if recording.URL != "" {
		part.FileData = &fileData{FileURI: recording.URL, MimeType: audioMimeTypeForURL(recording.URL)}
	} else {
		part.InlineData = &blob{
			Data:     base64.StdEncoding.EncodeToString(recording.Audio),
			MimeType: audioMimeTypeForBytes(recording.Audio),
		}
	}
	config := generateTranscription{
		LanguageCodes:    recording.Languages,
		CustomVocabulary: stt.CleanKeyterms(recording.Keyterms),
		WordTimestamp:    recording.Words,
		Diarization:      recording.Diarize,
	}
	switch {
	case recording.Smart:
		config.Mode = ModeSmart
	case recording.FillerWords:
		config.Mode = ModeVerbatim
	}
	return generateRequest{
		Contents:         []generateContent{{Role: "user", Parts: []generatePart{part}}},
		GenerationConfig: generateConfig{AudioTranscriptionConfig: config},
	}
}

// generateResponse is the answer of generateContent: one part per stretch of speech.
type generateResponse struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text               string `json:"text"`
				AudioTranscription struct {
					LanguageCode string `json:"languageCode"`
					SpeakerLabel string `json:"speakerLabel"`
					Words        []struct {
						Word        string `json:"word"`
						StartOffset string `json:"startOffset"`
						EndOffset   string `json:"endOffset"`
					} `json:"words"`
				} `json:"audioTranscription"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata struct {
		PromptTokensDetails []struct {
			Modality   string `json:"modality"`
			TokenCount int64  `json:"tokenCount"`
		} `json:"promptTokensDetails"`
	} `json:"usageMetadata"`
}

// transcription is the transcript of the whole recording. An answer that stopped before the end
// is a failure: a transcript with its tail missing reads like a complete one.
func (r generateResponse) transcription() (stt.Transcription, error) {
	if r.PromptFeedback.BlockReason != "" {
		return stt.Transcription{}, stack.Wrap(providerfailure.Wrap(fmt.Errorf("gemini: transcribe: blocked: %s", r.PromptFeedback.BlockReason)))
	}
	var transcription stt.Transcription
	for _, used := range r.UsageMetadata.PromptTokensDetails {
		if used.Modality == "AUDIO" {
			transcription.AudioDurationMs += used.TokenCount * audioTokenDurationMs
		}
	}

	var texts []string
	var maxEndMs int64
	for _, candidate := range r.Candidates {
		if candidate.FinishReason != "" && candidate.FinishReason != "STOP" {
			return stt.Transcription{}, stack.Wrap(providerfailure.Wrap(fmt.Errorf("gemini: transcribe: stopped: %s", candidate.FinishReason)))
		}
		for _, part := range candidate.Content.Parts {
			if text := strings.TrimSpace(part.Text); text != "" {
				texts = append(texts, text)
			}
			heard := part.AudioTranscription
			if transcription.Language == "" {
				transcription.Language = heard.LanguageCode
			}
			speaker := normalizeSpeaker(heard.SpeakerLabel)
			if speaker != "" && !slices.Contains(transcription.Speakers, speaker) {
				transcription.Speakers = append(transcription.Speakers, speaker)
			}
			for _, word := range heard.Words {
				endMs := parseOffsetMs(word.EndOffset)
				if endMs > maxEndMs {
					maxEndMs = endMs
				}
				transcription.Words = append(transcription.Words, stt.Word{
					Text:    word.Word,
					StartMs: parseOffsetMs(word.StartOffset),
					EndMs:   endMs,
					Speaker: speaker,
				})
			}
		}
	}
	if transcription.AudioDurationMs == 0 && maxEndMs > 0 {
		transcription.AudioDurationMs = maxEndMs
	}
	transcription.Text = strings.Join(texts, " ")
	return transcription, nil
}
