package geminilive

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type GeminiLiveSocketSuite struct {
	suite.Suite
}

func TestGeminiLiveSocketSuite(t *testing.T) {
	suite.Run(t, new(GeminiLiveSocketSuite))
}

type fakeInteractions struct {
	server  *httptest.Server
	conns   chan *websocket.Conn
	creates chan map[string]any
	headers chan http.Header
	refuse  string
	done    chan struct{}
}

func newFakeInteractions(refuse string) *fakeInteractions {
	fake := &fakeInteractions{
		conns:   make(chan *websocket.Conn, 1),
		creates: make(chan map[string]any, 1),
		headers: make(chan http.Header, 1),
		refuse:  refuse,
		done:    make(chan struct{}),
	}
	upgrader := websocket.Upgrader{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.headers <- r.Header.Clone()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			return
		}
		fake.creates <- frame

		reply := `{"event_type":"interaction.created","interaction_id":"v1_test_123"}`
		if fake.refuse != "" {
			reply = fake.refuse
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
			return
		}
		fake.conns <- conn
		<-fake.done
	}))
	return fake
}

func (f *fakeInteractions) endpoint() string {
	return "ws://" + strings.TrimPrefix(f.server.URL, "http://")
}

func (f *fakeInteractions) close() {
	close(f.done)
	f.server.Close()
}

func (s *GeminiLiveSocketSuite) connect(fake *fakeInteractions, settings Options) (*STS, *websocket.Conn) {
	settings.URL = fake.endpoint()
	settings.APIKey = "test-key"
	settings.HandshakeTimeout = 5 * time.Second
	if settings.ReplyGap == 0 {
		settings.ReplyGap = replyGap
	}
	settings.Logger = slog.New(slog.DiscardHandler)
	provider, err := New(settings)
	s.Require().NoError(err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	s.T().Cleanup(cancel)
	s.Require().NoError(provider.Start(ctx))

	select {
	case conn := <-fake.conns:
		return provider, conn
	case <-time.After(5 * time.Second):
		s.FailNow("the provider never connected")
		return nil, nil
	}
}

func (s *GeminiLiveSocketSuite) nextFrame(conn *websocket.Conn) map[string]any {
	s.Require().NoError(conn.SetReadDeadline(time.Now().Add(5 * time.Second)))
	_, raw, err := conn.ReadMessage()
	s.Require().NoError(err)

	var frame map[string]any
	s.Require().NoError(json.Unmarshal(raw, &frame))
	return frame
}

func (s *GeminiLiveSocketSuite) TestStartAuthenticatesAndCreatesInteraction() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, _ := s.connect(fake, Options{
		Voice:         "Kore",
		Language:      "en-US",
		Instructions:  "Be brief.",
		ThinkingLevel: "low",
	})
	defer provider.Close()

	headers := <-fake.headers
	s.Equal("test-key", headers.Get("x-goog-api-key"))
	s.Equal(apiRevision, headers.Get("api-revision"))

	created := <-fake.creates
	s.Equal(eventInteractionCreate, created["event_type"])
	s.Equal(DefaultModel, created["model"])
	s.Equal(false, created["store"])
	s.Equal("Be brief.", created["system_instruction"])

	select {
	case ev := <-provider.Events():
		connected, ok := ev.(sts.Connected)
		s.Require().True(ok, "expected Connected event, got %T", ev)
		s.Equal(ProviderName, connected.Provider)
		s.Equal(DefaultModel, connected.Model)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for Connected event")
	}
}

func (s *GeminiLiveSocketSuite) TestStartSendsDefaultVoiceWhenNoneRequested() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, _ := s.connect(fake, Options{Instructions: "Be brief."})
	defer provider.Close()

	created := <-fake.creates
	gen := created["generation_config"].(map[string]any)
	speakers := gen["speech_config"].(map[string]any)["speakers"].([]any)
	s.Require().Len(speakers, 1)
	s.Equal(DefaultVoice, speakers[0].(map[string]any)["voice"])
	s.Equal(DefaultVoice, provider.Voice())
}

func (s *GeminiLiveSocketSuite) TestStartRefusesSessionOnServerError() {
	fake := newFakeInteractions(`{"event_type":"error","error":{"code":"invalid_argument","message":"unsupported thinking_level"}}`)
	defer fake.close()

	provider, err := New(Options{
		URL:              fake.endpoint(),
		APIKey:           "test-key",
		HandshakeTimeout: 5 * time.Second,
		Logger:           slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	defer provider.Close()

	err = provider.Start(context.Background())
	s.Require().Error(err)
	s.Contains(err.Error(), "unsupported thinking_level")
}

func (s *GeminiLiveSocketSuite) TestProcessAudioAndSendFrameReachWire() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	pcm := audio.PcmData{Samples: []int16{100, -200, 300, -400}, SampleRate: sts.InputSampleRate, Channels: 1}
	s.Require().NoError(provider.ProcessAudio(pcm, sts.Participant{ID: "p1"}))

	audioFrame := s.nextFrame(conn)
	s.Equal(eventInputAudioAppend, audioFrame["event_type"])
	decoded, err := base64.StdEncoding.DecodeString(audioFrame["data"].(string))
	s.Require().NoError(err)
	s.Equal(pcm.Bytes(), decoded)

	jpegBytes := []byte{0xff, 0xd8, 0xff, 0xd9}
	s.Require().NoError(provider.SendFrame(llm.ImagePart{Data: jpegBytes, MIME: "image/jpeg"}))

	videoFrame := s.nextFrame(conn)
	s.Equal(eventInputVideoAppend, videoFrame["event_type"])
	s.Equal("image/jpeg", videoFrame["mime_type"])
	videoDecoded, err := base64.StdEncoding.DecodeString(videoFrame["data"].(string))
	s.Require().NoError(err)
	s.Equal(jpegBytes, videoDecoded)
}

func (s *GeminiLiveSocketSuite) TestToolCallAndAnswerRoundTripAndCarriesTheClock() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	// Drain Connected.
	<-provider.Events()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"event_type":"function_call","call_id":"orch_1","name":"get_weather","arguments":{"city":"Paris"}}`,
	)))

	var called sts.ToolCall
	deadline := time.After(2 * time.Second)
	for called.CallID == "" {
		select {
		case ev := <-provider.Events():
			if tc, ok := ev.(sts.ToolCall); ok {
				called = tc
			}
		case <-deadline:
			s.FailNow("timed out waiting for ToolCall")
		}
	}
	s.Equal("orch_1", called.CallID)
	s.Equal("get_weather", called.Name)
	s.JSONEq(`{"city":"Paris"}`, called.Arguments)

	s.Require().NoError(provider.Answer("orch_1", `{"temp_c":21}`, nil))

	answerFrame := s.nextFrame(conn)
	s.Equal(eventFunctionResult, answerFrame["event_type"])
	s.Equal("orch_1", answerFrame["call_id"])
	s.Equal("get_weather", answerFrame["name"])
	s.Equal(`{"temp_c":21}`, answerFrame["result"])
	s.Nil(answerFrame["is_error"])

	// After answering, carryTheClock must keep streaming silent 16 kHz audio until speech resumes.
	clockFrame := s.nextFrame(conn)
	s.Equal(eventInputAudioAppend, clockFrame["event_type"])
	rawClock, err := base64.StdEncoding.DecodeString(clockFrame["data"].(string))
	s.Require().NoError(err)
	s.Equal(sts.InputSampleRate/int(time.Second/silenceFrame)*2, len(rawClock))
	s.True(bytes.Equal(rawClock, make([]byte, len(rawClock))))
}

func (s *GeminiLiveSocketSuite) TestAnswerPropagatesToolErrorFlag() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer provider.Close()
	<-provider.Events()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"event_type":"function_call","call_id":"orch_2","name":"get_weather","arguments":{}}`,
	)))
	for {
		ev := <-provider.Events()
		if _, ok := ev.(sts.ToolCall); ok {
			break
		}
	}

	s.Require().NoError(provider.Answer("orch_2", "", errors.New("upstream unavailable")))
	frame := s.nextFrame(conn)
	s.Equal(eventFunctionResult, frame["event_type"])
	s.Equal("orch_2", frame["call_id"])
	s.Equal("upstream unavailable", frame["result"])
	s.Equal(true, frame["is_error"])
}

func (s *GeminiLiveSocketSuite) TestSetToolsSendsInteractionUpdateMidSession() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(provider.SetTools([]llm.Tool{{
		Name:        "lookup_code",
		Description: "Look up a secret code.",
		Parameters:  map[string]any{"type": "object"},
	}}))
	frame := s.nextFrame(conn)
	s.Equal(eventInteractionUpdate, frame["event_type"])
	tools := frame["tools"].([]any)
	s.Require().Len(tools, 1)
	s.Equal("lookup_code", tools[0].(map[string]any)["name"])

	// Clearing tools sends an empty array so the server removes previously registered tools.
	s.Require().NoError(provider.SetTools(nil))
	cleared := s.nextFrame(conn)
	s.Equal(eventInteractionUpdate, cleared["event_type"])
	s.Empty(cleared["tools"].([]any))
}

func (s *GeminiLiveSocketSuite) TestCloseStopsAudioCompletesInteractionAndFlushesIncompleteUserTranscript() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	<-provider.Events()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"event_type":"output.transcript.start","source":"user","transcript_id":"tr_0"}`,
	)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"event_type":"output.transcript.delta","transcript_id":"tr_0","text":"Halfway through","transcription_type":"interim"}`,
	)))

	// Wait for the delta to reach the event channel before closing.
	for {
		ev := <-provider.Events()
		if tr, ok := ev.(sts.InputTranscript); ok && tr.Mode == stt.ModeDelta {
			break
		}
	}

	// Simulate the server acknowledging interaction.complete with interaction.completed.
	closedWire := make(chan []string, 1)
	go func() {
		var seen []string
		for range 2 {
			frame := s.nextFrame(conn)
			seen = append(seen, frame["event_type"].(string))
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"event_type":"interaction.completed"}`))
		closedWire <- seen
	}()

	s.Require().NoError(provider.Close())
	s.Equal([]string{eventInputAudioStop, eventInteractionComplete}, <-closedWire)

	var incomplete *sts.InputTranscript
	var disconnected *sts.Disconnected
	for ev := range provider.Events() {
		switch typed := ev.(type) {
		case sts.InputTranscript:
			if typed.Mode == stt.ModeFinal {
				copy := typed
				incomplete = &copy
			}
		case sts.Disconnected:
			copy := typed
			disconnected = &copy
		}
	}
	s.Require().NotNil(incomplete)
	s.Equal("Halfway through", incomplete.Text)
	s.Equal(sts.CaptureIncomplete, incomplete.CaptureStatus)
	s.True(incomplete.GroupClosed)
	s.Require().NotNil(disconnected)
	s.True(disconnected.Clean)
}

func (s *GeminiLiveSocketSuite) TestUnexpectedSocketDropEmitsFatalError() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer provider.Close()
	<-provider.Events()

	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "boom"),
		time.Now().Add(time.Second),
	)
	_ = conn.Close()

	var fatalErr *sts.Error
	for ev := range provider.Events() {
		if typed, ok := ev.(sts.Error); ok && typed.Fatal {
			copy := typed
			fatalErr = &copy
		}
	}
	s.Require().NotNil(fatalErr)
	s.Equal("read", fatalErr.Context)
}

func (s *GeminiLiveSocketSuite) TestCloseWithFullEmitterBufferDoesNotDeadlock() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	defer conn.Close()

	// Saturate the emitter buffer without draining provider.Events().
	for range sts.EmitterBuffer + 10 {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(audibleAudio(960))); err != nil {
			break
		}
	}
	s.Eventually(func() bool { return len(provider.Events()) == sts.EmitterBuffer }, 5*time.Second, 5*time.Millisecond)

	done := make(chan error, 1)
	go func() { done <- provider.Close() }()

	select {
	case err := <-done:
		s.NoError(err)
	case <-time.After(5 * time.Second):
		s.FailNow("Close deadlocked when the event channel was full")
	}
}

func (s *GeminiLiveSocketSuite) TestCloseEmitsFinalSessionUsageVideoFlagAndIdleTokenUsage() {
	fake := newFakeInteractions("")
	defer fake.close()

	provider, conn := s.connect(fake, Options{})
	<-provider.Events()

	// Send one video frame so the session bills at the audio+video rate, then close with
	// thinking token usage reported on interaction.completed while idle.
	s.Require().NoError(provider.SendFrame(llm.ImagePart{Data: []byte{0xff, 0xd8, 0xff}, MIME: "image/jpeg"}))
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if json.Unmarshal(raw, &frame) == nil && frame["event_type"] == eventInteractionComplete {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"event_type":"interaction.completed","usage":{"total_input_tokens":1200,"total_cached_tokens":400,"total_output_tokens":80,"total_thought_tokens":20}}`))
				return
			}
		}
	}()

	s.Require().NoError(provider.Close())

	var finals []sts.SessionUsage
	var tokens []sts.TokenUsage
	for ev := range provider.Events() {
		switch typed := ev.(type) {
		case sts.SessionUsage:
			if typed.Final {
				finals = append(finals, typed)
			}
		case sts.TokenUsage:
			tokens = append(tokens, typed)
		}
	}
	s.Require().Len(finals, 1, "final session usage must be emitted once")
	s.GreaterOrEqual(finals[0].Seconds, int64(1), "a session opened and closed bills its first second")
	s.True(finals[0].Video, "sending a video frame marks final session usage as video")

	s.Require().Len(tokens, 1, "interaction.completed thinking tokens must be emitted even when idle")
	s.Equal(int64(1), tokens[0].Sequence)
	s.Equal(int64(1200), tokens[0].Usage.InputTokens)
	s.Equal(int64(400), tokens[0].Usage.CachedInputTokens)
	s.Equal(int64(100), tokens[0].Usage.OutputTokens)
	s.Equal(int64(20), tokens[0].Usage.ReasoningTokens)
}
