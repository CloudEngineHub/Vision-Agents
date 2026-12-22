package geminilive

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

const replyGap = 30 * time.Millisecond

type GeminiLiveSuite struct {
	suite.Suite
}

func TestGeminiLiveSuite(t *testing.T) {
	suite.Run(t, new(GeminiLiveSuite))
}

func (s *GeminiLiveSuite) newProvider() *STS {
	provider, err := New(Options{
		APIKey:   "test-key",
		ReplyGap: replyGap,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	return provider
}

func (s *GeminiLiveSuite) decode(raw string) []serverEvent {
	events, err := decodeFrame([]byte(raw))
	s.Require().NoError(err)
	return events
}

func (s *GeminiLiveSuite) deliver(provider *STS, raw string) {
	for _, ev := range s.decode(raw) {
		provider.handleEvent(ev)
	}
}

func (s *GeminiLiveSuite) drain(provider *STS) []sts.Event {
	var out []sts.Event
	for {
		select {
		case ev, ok := <-provider.Events():
			if !ok {
				return out
			}
			out = append(out, ev)
		default:
			return out
		}
	}
}

func (s *GeminiLiveSuite) waitSettled(provider *STS) []sts.Event {
	time.Sleep(5 * replyGap)
	return s.drain(provider)
}

func audibleAudio(samples int) string {
	raw := bytes.Repeat([]byte{0xe8, 0x03}, samples)
	return `{"event_type":"output.audio.append","stream_id":"out_0","data":"` + base64.StdEncoding.EncodeToString(raw) + `"}`
}

func silentAudio(samples int) string {
	pcm := audio.PcmData{Samples: make([]int16, samples)}
	pcm.Samples[0] = audio.AudibleSample - 1
	return `{"event_type":"output.audio.append","stream_id":"out_0","data":"` + base64.StdEncoding.EncodeToString(pcm.Bytes()) + `"}`
}

func (s *GeminiLiveSuite) TestNewRequiresAPIKey() {
	s.T().Setenv(apiKeyEnvVar, "")
	_, err := New(Options{})
	s.Require().Error(err)
	s.Contains(err.Error(), apiKeyEnvVar)
}

func (s *GeminiLiveSuite) TestNewDefaultsModelVoiceURLAndSampleRate() {
	provider, err := New(Options{APIKey: "test-key"})
	s.Require().NoError(err)
	s.Equal(ProviderName, provider.Provider())
	s.Equal(DefaultModel, provider.Model())
	s.Equal(DefaultVoice, provider.Voice())
	s.Equal(OutputSampleRate, provider.SampleRate())
	s.Equal(DefaultURL, provider.options.URL)
	s.Equal(DefaultReplyGap, provider.options.ReplyGap)

	raw, err := json.Marshal(provider.buildCreate())
	s.Require().NoError(err)

	var body map[string]any
	s.Require().NoError(json.Unmarshal(raw, &body))
	gen := body["generation_config"].(map[string]any)
	speakers := gen["speech_config"].(map[string]any)["speakers"].([]any)
	s.Require().Len(speakers, 1)
	s.Equal(DefaultVoice, speakers[0].(map[string]any)["voice"])
}

func (s *GeminiLiveSuite) TestNewRejectsUnsupportedModel() {
	_, err := New(Options{APIKey: "test-key", Model: "gemini-4-live"})
	s.Require().Error(err)
	s.Contains(err.Error(), "gemini-4-live")
}

func (s *GeminiLiveSuite) TestNewRejectsHTTPURL() {
	_, err := New(Options{APIKey: "test-key", URL: "https://generativelanguage.googleapis.com"})
	s.Require().Error(err)
	s.Contains(err.Error(), "ws://")
}

func (s *GeminiLiveSuite) TestServesMatchesGeminiLiveDuplexAndSnapshots() {
	s.True(Serves("gemini-live-duplex-1"))
	s.True(Serves("gemini-live-duplex-1-05-2026"))
	s.False(Serves("gemini-live-1"))
	s.False(Serves("gemini-4-live"))
	s.False(Serves("gemini-live-duplex-10"))
}

func (s *GeminiLiveSuite) TestCapabilitiesMatchVerifiedWireContract() {
	caps := CapabilitiesFor(DefaultModel)
	s.Equal([]string{options.ModalityImage}, caps.InputModalities)
	s.True(caps.Tools)
	s.True(caps.ToolsMidSession)
	s.True(caps.InputTranscript)
	s.True(caps.OutputTranscript)
	s.True(caps.FullDuplex)
	s.True(caps.SessionBilled)
	s.False(caps.Text)
	s.False(caps.InstructionsMidSession)
	s.False(caps.Usage)
}

func (s *GeminiLiveSuite) TestBuildCreateSerializesVoiceLanguageThinkingAndTools() {
	provider, err := New(Options{
		APIKey:        "test-key",
		Voice:         "Kore",
		Language:      "en-US",
		Instructions:  "Answer briefly.",
		ThinkingLevel: "LOW",
		Tools: []llm.Tool{{
			Name:        "get_weather",
			Description: "Look up weather.",
			Parameters:  map[string]any{"type": "object"},
		}},
	})
	s.Require().NoError(err)

	raw, err := json.Marshal(provider.buildCreate())
	s.Require().NoError(err)

	var body map[string]any
	s.Require().NoError(json.Unmarshal(raw, &body))
	s.Equal(eventInteractionCreate, body["event_type"])
	s.Equal(DefaultModel, body["model"])
	s.Equal(false, body["store"])
	s.Equal("Answer briefly.", body["system_instruction"])

	gen := body["generation_config"].(map[string]any)
	s.Equal("low", gen["thinking_level"])
	speakers := gen["speech_config"].(map[string]any)["speakers"].([]any)
	s.Require().Len(speakers, 1)
	first := speakers[0].(map[string]any)
	s.Equal("Kore", first["voice"])
	s.Equal("en-US", first["language"])

	tools := body["tools"].([]any)
	s.Require().Len(tools, 1)
	tool := tools[0].(map[string]any)
	s.Equal("function", tool["type"])
	s.Equal("get_weather", tool["name"])
}

func (s *GeminiLiveSuite) TestSendTextAndPromptReturnErrNoText() {
	provider := s.newProvider()
	s.ErrorIs(provider.SendText("hello", sts.Participant{ID: "u1"}), sts.ErrNoText)
	s.ErrorIs(provider.Prompt("greet"), sts.ErrNoText)
}

func (s *GeminiLiveSuite) TestSetInstructionsReturnsErrInstructionsFixed() {
	provider := s.newProvider()
	s.ErrorIs(provider.SetInstructions("new prompt"), sts.ErrInstructionsFixed)
}

func (s *GeminiLiveSuite) TestProcessAudioRejectsWrongSampleRate() {
	provider := s.newProvider()
	pcm := audio.PcmData{Samples: make([]int16, 480), SampleRate: 24_000, Channels: 1}
	s.Error(provider.ProcessAudio(pcm, sts.Participant{ID: "u1"}))
}

func (s *GeminiLiveSuite) TestSendFrameRejectsEmptyData() {
	provider := s.newProvider()
	s.Error(provider.SendFrame(llm.ImagePart{MIME: "image/jpeg"}))
}

func (s *GeminiLiveSuite) TestQuietBeforeSpeechOpensNoTurn() {
	provider := s.newProvider()
	s.deliver(provider, silentAudio(960))
	s.deliver(provider, silentAudio(960))
	s.Empty(s.drain(provider))
}

func (s *GeminiLiveSuite) TestAudibleOutputOpensTurnStreamsChunksAndSettlesAfterQuiet() {
	provider := s.newProvider()
	s.deliver(provider, audibleAudio(960))
	s.deliver(provider, silentAudio(960))

	events := s.waitSettled(provider)
	var started int
	var chunks int
	var complete *sts.ResponseComplete
	for _, ev := range events {
		switch typed := ev.(type) {
		case sts.ResponseStarted:
			started++
		case sts.AudioChunk:
			chunks++
			s.Equal(OutputSampleRate, typed.Audio.SampleRate)
		case sts.ResponseComplete:
			copy := typed
			complete = &copy
		}
	}
	s.Equal(1, started)
	s.Equal(2, chunks, "a brief silence inside an active reply should stay in the PCM stream")
	s.Require().NotNil(complete)
	s.False(complete.Interrupted)
	s.InDelta(80.0, complete.AudioDurationMs, 0.5)
}

func (s *GeminiLiveSuite) TestStatusIdleSettlesOpenTurnImmediately() {
	provider := s.newProvider()
	s.deliver(provider, audibleAudio(960))
	s.deliver(provider, `{"event_type":"interaction.status_update","status":"idle"}`)

	events := s.drain(provider)
	var complete *sts.ResponseComplete
	for _, ev := range events {
		if c, ok := ev.(sts.ResponseComplete); ok {
			copy := c
			complete = &copy
		}
	}
	s.Require().NotNil(complete)
	s.False(complete.Interrupted)
}

func (s *GeminiLiveSuite) TestConcurrentUserAndModelTranscriptsStaySeparated() {
	provider := s.newProvider()
	provider.participant = sts.Participant{ID: "caller-1", UserID: "user-1"}

	s.deliver(provider, `{"event_type":"output.transcript.start","source":"user","transcript_id":"tr_0"}`)
	s.deliver(provider, `{"event_type":"output.transcript.delta","transcript_id":"tr_0","text":"Hello ","transcription_type":"final"}`)
	s.deliver(provider, `{"event_type":"output.transcript.start","source":"model","transcript_id":"tr_1"}`)
	s.deliver(provider, `{"event_type":"output.transcript.delta","transcript_id":"tr_1","text":"Mm.","transcription_type":"final"}`)
	s.deliver(provider, `{"event_type":"output.transcript.delta","transcript_id":"tr_0","text":"there.","transcription_type":"final"}`)
	s.deliver(provider, `{"event_type":"output.transcript.stop","transcript_id":"tr_0"}`)
	s.deliver(provider, `{"event_type":"output.transcript.stop","transcript_id":"tr_1"}`)

	events := s.waitSettled(provider)
	var userFinal *sts.InputTranscript
	var speechStopped *sts.SpeechStopped
	var modelDeltas string
	var complete *sts.ResponseComplete
	for _, ev := range events {
		switch typed := ev.(type) {
		case sts.InputTranscript:
			if typed.Mode == stt.ModeFinal {
				copy := typed
				userFinal = &copy
			}
		case sts.SpeechStopped:
			copy := typed
			speechStopped = &copy
		case sts.OutputTranscript:
			modelDeltas += typed.Text
		case sts.ResponseComplete:
			copy := typed
			complete = &copy
		}
	}
	s.Require().NotNil(userFinal)
	s.Equal("Hello there.", userFinal.Text)
	s.Equal("tr_0", userFinal.SegmentID)
	s.True(userFinal.GroupClosed)
	s.Equal(sts.FinalityFinal, userFinal.ProviderFinality)
	s.Require().NotNil(speechStopped)
	s.Equal("tr_0", speechStopped.ItemID)
	s.Equal("Mm.", modelDeltas)
	s.Require().NotNil(complete)
	s.False(complete.Interrupted)
}

func (s *GeminiLiveSuite) TestModelTranscriptContinuesAcrossToolCallAfterQuietSettlement() {
	provider := s.newProvider()

	s.deliver(provider, `{"event_type":"output.transcript.start","source":"model","transcript_id":"tr_1"}`)
	s.deliver(provider, `{"event_type":"output.transcript.delta","transcript_id":"tr_1","text":"Checking Paris.","transcription_type":"final"}`)
	s.deliver(provider, `{"event_type":"function_call","call_id":"call_1","name":"get_weather","arguments":{"city":"Paris"}}`)

	first := s.waitSettled(provider)
	var firstComplete *sts.ResponseComplete
	var firstText string
	var called *sts.ToolCall
	for _, ev := range first {
		switch typed := ev.(type) {
		case sts.OutputTranscript:
			firstText += typed.Text
		case sts.ResponseComplete:
			copy := typed
			firstComplete = &copy
		case sts.ToolCall:
			copy := typed
			called = &copy
		}
	}
	s.Require().NotNil(called)
	s.Equal("call_1", called.CallID)
	s.Equal("get_weather", called.Name)
	s.Require().NotNil(firstComplete)
	s.Equal("Checking Paris.", firstText)

	// The same transcript_id remains open after the tool result arrives.
	s.deliver(provider, `{"event_type":"output.transcript.delta","transcript_id":"tr_1","text":"It is sunny.","transcription_type":"final"}`)
	s.deliver(provider, `{"event_type":"output.transcript.stop","transcript_id":"tr_1"}`)

	second := s.waitSettled(provider)
	var secondComplete *sts.ResponseComplete
	var secondText string
	for _, ev := range second {
		switch typed := ev.(type) {
		case sts.OutputTranscript:
			secondText += typed.Text
		case sts.ResponseComplete:
			copy := typed
			secondComplete = &copy
		}
	}
	s.Require().NotNil(secondComplete)
	s.Equal("It is sunny.", secondText)
	s.Equal(firstComplete.Generation+1, secondComplete.Generation)
}

func (s *GeminiLiveSuite) TestInterruptSettlesOnceAndMutesTrailingAudioUntilQuiet() {
	provider := s.newProvider()
	s.deliver(provider, audibleAudio(960))
	s.Require().NoError(provider.Interrupt(0))

	// Trailing audio during the muted drain must not open a reply or emit chunks.
	s.deliver(provider, audibleAudio(960))
	events := s.drain(provider)
	var interrupted bool
	var chunksAfter int
	for _, ev := range events {
		switch typed := ev.(type) {
		case sts.ResponseComplete:
			interrupted = typed.Interrupted
		case sts.AudioChunk:
			if interrupted {
				chunksAfter++
			}
		}
	}
	s.True(interrupted)
	s.Zero(chunksAfter)

	// After ReplyGap of quiet, fresh audible audio starts the next generation.
	time.Sleep(3 * replyGap)
	s.deliver(provider, audibleAudio(960))
	nextEvents := s.waitSettled(provider)
	var nextComplete *sts.ResponseComplete
	for _, ev := range nextEvents {
		if typed, ok := ev.(sts.ResponseComplete); ok {
			copy := typed
			nextComplete = &copy
		}
	}
	s.Require().NotNil(nextComplete)
	s.False(nextComplete.Interrupted)
	s.Equal(2, nextComplete.Generation)
}

func (s *GeminiLiveSuite) TestBatchedServerEventsDecodeInOrder() {
	provider := s.newProvider()
	s.deliver(provider, `{"events":[
		{"event_type":"output.transcript.start","source":"model","transcript_id":"tr_9"},
		{"event_type":"output.transcript.delta","transcript_id":"tr_9","text":"Batched reply.","transcription_type":"final"},
		{"event_type":"output.transcript.stop","transcript_id":"tr_9"}
	]}`)

	events := s.waitSettled(provider)
	var complete *sts.ResponseComplete
	var said string
	for _, ev := range events {
		switch typed := ev.(type) {
		case sts.OutputTranscript:
			said += typed.Text
		case sts.ResponseComplete:
			copy := typed
			complete = &copy
		}
	}
	s.Require().NotNil(complete)
	s.Equal("Batched reply.", said)
}

func (s *GeminiLiveSuite) TestUsageUpdatesComputeIncrementalDeltasAcrossTurns() {
	provider := s.newProvider()

	s.deliver(provider, audibleAudio(960))
	s.deliver(provider, `{"event_type":"usage_update","total_input_tokens":1000,"total_cached_tokens":200,"total_output_tokens":40,"total_thought_tokens":10,"input_tokens_by_modality":[{"modality":"text","tokens":600},{"modality":"audio","tokens":400}],"output_tokens_by_modality":[{"modality":"audio","tokens":40}]}`)
	firstEvents := s.waitSettled(provider)

	var firstComplete *sts.ResponseComplete
	var firstTokens *sts.TokenUsage
	for _, ev := range firstEvents {
		switch typed := ev.(type) {
		case sts.ResponseComplete:
			copy := typed
			firstComplete = &copy
		case sts.TokenUsage:
			copy := typed
			firstTokens = &copy
		}
	}
	s.Require().NotNil(firstComplete)
	s.Require().NotNil(firstTokens)
	s.Equal(int64(1), firstTokens.Sequence)
	s.Equal(firstComplete.Usage, firstTokens.Usage)
	s.Equal(int64(1000), firstComplete.Usage.InputTokens)
	s.Equal(int64(200), firstComplete.Usage.CachedInputTokens)
	s.Equal(int64(50), firstComplete.Usage.OutputTokens)
	s.Equal(int64(10), firstComplete.Usage.ReasoningTokens)
	s.Equal(int64(600), firstComplete.Usage.InputTextTokens)
	s.Equal(int64(400), firstComplete.Usage.InputAudioTokens)
	s.Equal(int64(40), firstComplete.Usage.OutputAudioTokens)
	s.Equal(int64(10), firstComplete.Usage.OutputTextTokens)

	// Second turn receives cumulative totals and must report only the delta.
	s.deliver(provider, audibleAudio(960))
	s.deliver(provider, `{"event_type":"usage_update","total_input_tokens":1500,"total_cached_tokens":300,"total_output_tokens":75,"total_thought_tokens":25,"input_tokens_by_modality":[{"modality":"text","tokens":900},{"modality":"audio","tokens":600}],"output_tokens_by_modality":[{"modality":"audio","tokens":75}]}`)
	secondEvents := s.waitSettled(provider)

	var secondComplete *sts.ResponseComplete
	var secondTokens *sts.TokenUsage
	for _, ev := range secondEvents {
		switch typed := ev.(type) {
		case sts.ResponseComplete:
			copy := typed
			secondComplete = &copy
		case sts.TokenUsage:
			copy := typed
			secondTokens = &copy
		}
	}
	s.Require().NotNil(secondComplete)
	s.Require().NotNil(secondTokens)
	s.Equal(int64(2), secondTokens.Sequence)
	s.Equal(secondComplete.Usage, secondTokens.Usage)
	s.Equal(int64(500), secondComplete.Usage.InputTokens)
	s.Equal(int64(100), secondComplete.Usage.CachedInputTokens)
	s.Equal(int64(50), secondComplete.Usage.OutputTokens)
	s.Equal(int64(15), secondComplete.Usage.ReasoningTokens)
	s.Equal(int64(300), secondComplete.Usage.InputTextTokens)
	s.Equal(int64(200), secondComplete.Usage.InputAudioTokens)
	s.Equal(int64(35), secondComplete.Usage.OutputAudioTokens)
	s.Equal(int64(15), secondComplete.Usage.OutputTextTokens)
}

func (s *GeminiLiveSuite) TestOutputAudioStartUpdatesSampleRate() {
	provider := s.newProvider()
	s.deliver(provider, `{"event_type":"output.audio.start","stream_id":"out_0","mime_type":"audio/pcm;rate=48000"}`)
	s.Equal(48_000, provider.SampleRate())
}
