package qwenlive

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// replyGap is short so a test can wait out the quiet that settles a reply.
const replyGap = 30 * time.Millisecond

type QwenLiveSuite struct {
	suite.Suite
}

func TestQwenLiveSuite(t *testing.T) {
	suite.Run(t, new(QwenLiveSuite))
}

// newProvider returns a provider that is wired up but never connected, so the event
// mapping can be exercised without touching the network.
func (s *QwenLiveSuite) newProvider() *STS {
	provider, err := New(Options{APIKey: "test-key", ReplyGap: replyGap, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	return provider
}

// frame decodes a server frame the way it arrives on the wire.
func (s *QwenLiveSuite) frame(raw string) serverEvent {
	var event serverEvent
	s.Require().NoError(json.Unmarshal([]byte(raw), &event))
	return event
}

func heard(text string) string {
	return `{"type":"session.input_transcript.delta","delta":"` + text + `","start_ms":600,"end_ms":800}`
}

func said(text string) string {
	return `{"type":"session.output_transcript.delta","delta":"` + text + `","start_ms":900,"end_ms":1100}`
}

// spoke is a piece of the model's speech: every sample at 1000, well above audio.AudibleSample.
func spoke(samples int) string {
	return `{"type":"session.output_audio.delta","delta":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xe8, 0x03}, samples)) + `","start_ms":900,"end_ms":1000}`
}

// drain collects the events emitted so far without blocking on an empty channel.
func (s *QwenLiveSuite) drain(provider *STS) []sts.Event {
	var events []sts.Event
	for {
		select {
		case event, ok := <-provider.Events():
			if !ok {
				return events
			}
			events = append(events, event)
		default:
			return events
		}
	}
}

// settled waits out the quiet that ends a reply, then collects what was emitted.
func (s *QwenLiveSuite) settled(provider *STS) []sts.Event {
	time.Sleep(5 * replyGap)
	return s.drain(provider)
}

func (s *QwenLiveSuite) TestNewRequiresAnAPIKey() {
	s.T().Setenv("DASHSCOPE_API_KEY", "")
	_, err := New(Options{})
	s.ErrorContains(err, "api key is required")
}

func (s *QwenLiveSuite) TestNewRejectsAModelThatIsNotLive() {
	_, err := New(Options{APIKey: "test-key", Model: "qwen-audio-3.1-realtime-plus"})
	s.ErrorContains(err, "is not a Qwen-Audio-Live model")
}

func (s *QwenLiveSuite) TestServesOnlyTheLiveModels() {
	s.True(Serves("qwen-audio-4-live"))
	s.False(Serves("qwen-audio-3.1-realtime-plus"))
	s.False(Serves("qwen3.5-omni-plus-realtime"))
}

func (s *QwenLiveSuite) TestCapabilitiesPromiseWhatTheLiveSocketSpeaks() {
	capabilities := CapabilitiesFor("qwen-audio-4-live")
	s.True(capabilities.FullDuplex)
	s.True(capabilities.SessionBilled)
	s.True(capabilities.Tools)
	s.True(capabilities.ToolsMidSession)
	s.True(capabilities.Text)
	s.True(capabilities.InputTranscript)
	s.True(capabilities.OutputTranscript)
	s.False(capabilities.Endpointing, "the model decides when to listen and speak itself")
	s.False(capabilities.SemanticTurns)
}

// TestTheSessionIsConfiguredWithDelegationOffAndFrontendTools: qwen-audio-4-live requires a
// delegation type on the first session.update, and with none the model calls the tools in
// session.tools itself rather than handing work to a backend model.
func (s *QwenLiveSuite) TestTheSessionIsConfiguredWithDelegationOffAndFrontendTools() {
	provider, err := New(Options{
		APIKey:       "test-key",
		Voice:        "yunshu",
		Instructions: "Be brief.",
		Tools: []llm.Tool{{
			Name:        "get_weather",
			Description: "Weather.",
			Parameters:  map[string]any{"type": "object"},
		}},
		Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })

	s.Equal("wss://ap-southeast-1.maas.qwencloudapi.com/api-ws/v1/live?model=qwen-audio-4-live", provider.options.URL)

	raw, err := json.Marshal(provider.session())
	s.Require().NoError(err)
	var session map[string]any
	s.Require().NoError(json.Unmarshal(raw, &session))

	s.Equal([]any{"text", "audio"}, session["modalities"])
	s.Equal("yunshu", session["voice"])
	s.Equal("Be brief.", session["instructions"])
	s.NotContains(session, "input_audio_format", "the documented defaults are pcm 16 kHz in and 24 kHz out")
	s.NotContains(session, "output_audio_format")
	s.Equal(map[string]any{"type": "none"}, session["delegation"])
	tools := session["tools"].([]any)
	s.Require().Len(tools, 1)
	s.Equal(map[string]any{
		"type":        "function",
		"name":        "get_weather",
		"description": "Weather.",
		"parameters":  map[string]any{"type": "object"},
	}, tools[0])
}

// TestTheSocketFollowsTheRegionOfQWEN_BASE_URL: QwenCloud keys belong to one region, and
// the variable that moves the text models to another region's endpoint moves this socket's
// host too, keeping the Live path.
func (s *QwenLiveSuite) TestTheSocketFollowsTheRegionOfQWEN_BASE_URL() {
	s.T().Setenv("QWEN_BASE_URL", "https://cn-beijing.maas.qwencloudapi.com/compatible-mode/v1")
	provider, err := New(Options{APIKey: "test-key", Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Equal("wss://cn-beijing.maas.qwencloudapi.com/api-ws/v1/live?model=qwen-audio-4-live", provider.options.URL)
}

func (s *QwenLiveSuite) TestASpokenReplyOpensAndSettlesAfterTheQuiet() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(spoke(2400)))

	events := s.drain(provider)
	s.Require().Len(events, 2)
	started, ok := events[0].(sts.ResponseStarted)
	s.Require().True(ok)
	s.Equal(1, started.Generation)
	chunk, ok := events[1].(sts.AudioChunk)
	s.Require().True(ok)
	s.Equal(started.ResponseID, chunk.ResponseID)
	s.Equal(2400, len(chunk.Audio.Samples))

	events = s.settled(provider)
	s.Require().Len(events, 1)
	complete, ok := events[0].(sts.ResponseComplete)
	s.Require().True(ok)
	s.Equal(started.ResponseID, complete.ResponseID)
	s.False(complete.Interrupted)
}

func (s *QwenLiveSuite) TestCallerTranscriptOpensAtSpeechAndSettlesWhenTheReplyStarts() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(heard("hello")))
	provider.handleMessage(s.frame(heard(" there")))
	events := s.drain(provider)
	s.Require().Len(events, 3)
	_, ok := events[0].(sts.SpeechStarted)
	s.Require().True(ok)

	provider.handleMessage(s.frame(said("Hi.")))
	events = s.drain(provider)
	var finalInput bool
	var stopped bool
	for _, event := range events {
		switch typed := event.(type) {
		case sts.InputTranscript:
			if typed.Mode == stt.ModeFinal {
				finalInput = true
				s.Equal("hello there", typed.Text)
			}
		case sts.SpeechStopped:
			stopped = true
		}
	}
	s.True(finalInput, "the caller's transcript is settled before the reply opens")
	s.True(stopped)
}

func (s *QwenLiveSuite) TestAFrontendFunctionCallIsForwardedAsAToolCall() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(`{"type":"session.event","event_id":"evt_1","event":{"type":"response.output_item.done","item":{"type":"function_call","name":"get_weather","call_id":"call_1","arguments":"{\"city\":\"Paris\"}","id":"item_1","status":"completed"}}}`))

	events := s.drain(provider)
	s.Require().Len(events, 2)
	s.Equal("call_1", events[1].(sts.ToolCall).CallID)
	call := events[1].(sts.ToolCall)
	s.Equal("get_weather", call.Name)
	s.Equal(`{"city":"Paris"}`, call.Arguments)
	s.Equal("item_1", call.Round)
}

// TestAFunctionCallIsForwardedOnceByCallID: the docs ask the client to deduplicate by
// call_id, so a redelivered call does not run twice.
func (s *QwenLiveSuite) TestAFunctionCallIsForwardedOnceByCallID() {
	provider := s.newProvider()
	call := `{"type":"session.event","event":{"type":"response.output_item.done","item":{"type":"function_call","name":"get_weather","call_id":"call_1","arguments":"{}","id":"item_1"}}}`
	provider.handleMessage(s.frame(call))
	provider.handleMessage(s.frame(call))

	var calls int
	for _, event := range s.drain(provider) {
		if _, ok := event.(sts.ToolCall); ok {
			calls++
		}
	}
	s.Equal(1, calls)
}

// TestAFunctionCallWhileACutOffReplyDrainsIsStillForwarded: the model keeps streaming after
// an interrupt from this side, and a tool it calls then must still run.
func (s *QwenLiveSuite) TestAFunctionCallWhileACutOffReplyDrainsIsStillForwarded() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(spoke(2400)))
	_ = s.drain(provider)
	s.Require().NoError(provider.Interrupt(0))

	provider.handleMessage(s.frame(`{"type":"session.event","event":{"type":"response.output_item.done","item":{"type":"function_call","name":"get_weather","call_id":"call_2","arguments":"{}","id":"item_2"}}}`))

	var calls []sts.ToolCall
	for _, event := range s.drain(provider) {
		if typed, ok := event.(sts.ToolCall); ok {
			calls = append(calls, typed)
		}
	}
	s.Require().Len(calls, 1)
	s.Equal("call_2", calls[0].CallID)
	s.Empty(calls[0].ResponseID, "no reply is in flight to attach it to")
}

func (s *QwenLiveSuite) TestSessionUsageCountsStandbyAtHalfTheActiveRate() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(`{"type":"session.usage.updated","usage":{"seconds":13.2,"active_seconds":9.2,"paused_seconds":4}}`))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	usage, ok := events[0].(sts.SessionUsage)
	s.Require().True(ok)
	s.Equal(int64(11), usage.Seconds, "9.2 active + 2.0 for 4 paused seconds")
	s.False(usage.Final)
}

func (s *QwenLiveSuite) TestUsageWithoutTheStandbySplitFallsBackToSeconds() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(`{"type":"session.usage.updated","usage":{"seconds":29.6}}`))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	s.Equal(int64(30), events[0].(sts.SessionUsage).Seconds)
}

func (s *QwenLiveSuite) TestSessionClosedReportsTheFinalSecondsAndDisconnectsCleanly() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(`{"type":"session.closed","event_id":"evt_c","reason":"close_requested","usage":{"seconds":45.8,"active_seconds":41.8,"paused_seconds":4}}`))

	events := s.drain(provider)
	var final bool
	var disconnected bool
	for _, event := range events {
		switch typed := event.(type) {
		case sts.SessionUsage:
			s.True(typed.Final)
			s.Equal(int64(44), typed.Seconds, "41.8 active + 2.0 for 4 paused seconds")
			final = true
		case sts.Disconnected:
			s.True(typed.Clean)
			s.Equal("close_requested", typed.Reason)
			disconnected = true
		}
	}
	s.True(final)
	s.True(disconnected)
}

func (s *QwenLiveSuite) TestAnErrorFrameBecomesAnErrorEvent() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(`{"type":"error","event_id":"evt_e","error":{"type":"invalid_request_error","code":"invalid_session_configuration","message":"Invalid session configuration","param":"session.voice"}}`))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	failure, ok := events[0].(sts.Error)
	s.Require().True(ok)
	s.ErrorContains(failure.Err, "invalid_session_configuration")
}

func (s *QwenLiveSuite) TestInterruptSettlesTheReplyAsCutOff() {
	provider := s.newProvider()
	provider.handleMessage(s.frame(spoke(2400)))
	_ = s.drain(provider)

	s.Require().NoError(provider.Interrupt(0))
	events := s.settled(provider)
	var completes []sts.ResponseComplete
	for _, event := range events {
		if typed, ok := event.(sts.ResponseComplete); ok {
			completes = append(completes, typed)
		}
	}
	s.Require().Len(completes, 1)
	s.True(completes[0].Interrupted)
}

// TestSpokeReadsAudioAtTheOutputRate is a guard on the two rates: the caller's audio goes up
// at 16 kHz as it arrives, and the model's comes back at 24 kHz.
func (s *QwenLiveSuite) TestSpokeReadsAudioAtTheOutputRate() {
	provider := s.newProvider()
	s.Equal(OutputSampleRate, provider.SampleRate())
	provider.handleMessage(s.frame(spoke(480)))
	events := s.drain(provider)
	s.Require().Len(events, 2)
	chunk := events[1].(sts.AudioChunk)
	s.Equal(OutputSampleRate, chunk.Audio.SampleRate)
	s.InDelta(20.0, chunk.Audio.DurationMs(), 0.001)
}
