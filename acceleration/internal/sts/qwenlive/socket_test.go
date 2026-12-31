package qwenlive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// QwenLiveSocketSuite exercises the provider against a Live API that is answering, which is
// where the handshake, the audio encoding and the tool round trips live.
type QwenLiveSocketSuite struct {
	suite.Suite
}

func TestQwenLiveSocketSuite(t *testing.T) {
	suite.Run(t, new(QwenLiveSocketSuite))
}

// fakeLive is a Qwen-Audio-Live server that accepts one session: it greets the socket with
// session.created, keeps the session.update it reads and answers with session.updated, or
// refuses it with an error frame when told to.
type fakeLive struct {
	server  *httptest.Server
	conns   chan *websocket.Conn
	updates chan map[string]any
	auth    chan string
	path    chan string
	refuse  string
	greet   bool
	done    chan struct{}
}

func newFakeLive(refuse string) *fakeLive {
	return newFakeLiveGreeting(refuse, true)
}

// newFakeLiveGreeting is newFakeLive whose server sends session.created on connect only
// when greet is set; the documented flow has the client speak first.
func newFakeLiveGreeting(refuse string, greet bool) *fakeLive {
	fake := &fakeLive{
		conns:   make(chan *websocket.Conn, 1),
		updates: make(chan map[string]any, 1),
		auth:    make(chan string, 1),
		path:    make(chan string, 1),
		refuse:  refuse,
		greet:   greet,
		done:    make(chan struct{}),
	}

	upgrader := websocket.Upgrader{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.auth <- r.Header.Get("Authorization")
		fake.path <- r.URL.RequestURI()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		if fake.greet {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","event_id":"evt_created","session":{"id":"sess_1","object":"realtime.session","model":"beta"}}`)); err != nil {
				return
			}
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var update map[string]any
		if err := json.Unmarshal(raw, &update); err != nil {
			return
		}
		fake.updates <- update

		reply := `{"type":"session.updated","event_id":"evt_updated","session":{"id":"sess_1","model":"beta","voice":"zhixia"}}`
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

func (f *fakeLive) endpoint() string {
	return "ws://" + strings.TrimPrefix(f.server.URL, "http://") + "/api-ws/v1/live"
}

func (f *fakeLive) close() {
	close(f.done)
	f.server.Close()
}

// connect returns a started provider and the server side of its connection.
func (s *QwenLiveSocketSuite) connect(fake *fakeLive, settings Options) (*STS, *websocket.Conn) {
	settings.URL = fake.endpoint()
	settings.APIKey = "test-key"
	settings.HandshakeTimeout = 5 * time.Second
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

// nextFrame reads the next message the provider sent upstream.
func (s *QwenLiveSocketSuite) nextFrame(conn *websocket.Conn) map[string]any {
	s.Require().NoError(conn.SetReadDeadline(time.Now().Add(5 * time.Second)))
	_, raw, err := conn.ReadMessage()
	s.Require().NoError(err)

	var frame map[string]any
	s.Require().NoError(json.Unmarshal(raw, &frame))
	return frame
}

// spokenTo is the next frame that is not the silence filling the gap, which may arrive at
// any point once a typed turn or a prompt has started the clock.
func (s *QwenLiveSocketSuite) spokenTo(conn *websocket.Conn) map[string]any {
	for {
		frame := s.nextFrame(conn)
		if frame["type"] != eventAudioAppend {
			return frame
		}
	}
}

func (s *QwenLiveSocketSuite) hangUp(provider *STS, conn *websocket.Conn) {
	_ = conn.Close()
	_ = provider.Close()
}

func (s *QwenLiveSocketSuite) TestTheHandshakeUpdatesTheSessionWhenTheServerGreetsFirst() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{
		Voice:        "yunshu",
		Instructions: "Be brief.",
		Tools:        []llm.Tool{{Name: "get_weather", Description: "Weather.", Parameters: map[string]any{"type": "object"}}},
	})
	defer s.hangUp(provider, conn)

	s.Equal("Bearer test-key", <-fake.auth)
	s.Equal("/api-ws/v1/live?model=qwen-audio-4-live", <-fake.path, "the model goes on the query")

	update := <-fake.updates
	s.Equal("session.update", update["type"])
	s.NotEmpty(update["event_id"], "session.update requires an event id")
	session := update["session"].(map[string]any)
	s.Equal([]any{"text", "audio"}, session["modalities"])
	s.Equal("yunshu", session["voice"])
	s.Equal("Be brief.", session["instructions"])
	s.NotContains(session, "input_audio_format", "the documented defaults are pcm 16 kHz in and 24 kHz out")
	s.NotContains(session, "output_audio_format")
	s.Equal(map[string]any{"type": "none"}, session["delegation"], "delegation.type is required on the first update")
	tools := session["tools"].([]any)
	s.Require().Len(tools, 1)
	s.Equal("get_weather", tools[0].(map[string]any)["name"])
	s.Equal("function", tools[0].(map[string]any)["type"])
	s.NotContains(session, "model", "session.model is optional for qwen-audio-4-live and defaults to beta")
}

// TestTheHandshakeWorksWhenTheServerWaitsForTheClient: the documented flow is open,
// session.update, session.updated, with no session.created first.
func (s *QwenLiveSocketSuite) TestTheHandshakeWorksWhenTheServerWaitsForTheClient() {
	fake := newFakeLiveGreeting("", false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Voice: "yunshu"})
	defer s.hangUp(provider, conn)

	update := <-fake.updates
	s.Equal("session.update", update["type"])
	s.Equal("yunshu", update["session"].(map[string]any)["voice"])
}

func (s *QwenLiveSocketSuite) TestASessionUpdateRefusedByTheServerFailsStart() {
	fake := newFakeLive(`{"type":"error","event_id":"evt_e","error":{"type":"invalid_request_error","code":"invalid_session_configuration","message":"Invalid session configuration","param":"session.voice"}}`)
	defer fake.close()
	provider, err := New(Options{URL: fake.endpoint(), APIKey: "test-key", HandshakeTimeout: 5 * time.Second})
	s.Require().NoError(err)
	s.ErrorContains(provider.Start(context.Background()), "invalid_session_configuration")
}

func (s *QwenLiveSocketSuite) TestAudioGoesUpAsItArrivesAt16kHz() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{})
	defer s.hangUp(provider, conn)

	pcm := sts.PcmData{Samples: []int16{400, -401}, SampleRate: sts.InputSampleRate, Channels: 1}
	s.Require().NoError(provider.ProcessAudio(pcm, sts.Participant{ID: "alice"}))

	frame := s.nextFrame(conn)
	s.Equal("session.input_audio.append", frame["type"])
	decoded, err := base64.StdEncoding.DecodeString(frame["audio"].(string))
	s.Require().NoError(err)
	s.Equal(pcm.Bytes(), decoded)
}

func (s *QwenLiveSocketSuite) TestATypedTurnAndAPromptAreUserTextOnTheCommentaryChannel() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{})
	defer s.hangUp(provider, conn)

	s.Require().NoError(provider.SendText("My order number is A0042.", sts.Participant{ID: "alice"}))
	typed := s.nextFrame(conn)
	s.Equal("session.commentary.append", typed["type"])
	s.Equal("My order number is A0042.", typed["content"])
	s.NotContains(typed, "delegation_id", "plain user text carries no delegation")

	s.Require().NoError(provider.Prompt("Greet the caller."))
	prompt := s.spokenTo(conn)
	s.Equal("session.commentary.append", prompt["type"])
	s.True(strings.HasPrefix(prompt["content"].(string), "Greet the caller."))
	s.Contains(prompt["content"], "without waiting for the caller")

	silence := s.nextFrame(conn)
	s.Equal("session.input_audio.append", silence["type"], "silence carries the session after a prompt")
	decoded, err := base64.StdEncoding.DecodeString(silence["audio"].(string))
	s.Require().NoError(err)
	s.Len(decoded, sts.InputSampleRate/50*2, "20ms of silence at the input rate")
	for _, sample := range decoded {
		s.Zero(sample)
	}
}

// TestOnlyOneSilenceClockRunsAfterADropAndRecarry: a drop and a new carry inside one tick
// used to leave the old clock sending beside the new one.
func (s *QwenLiveSocketSuite) TestOnlyOneSilenceClockRunsAfterADropAndRecarry() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{})
	defer s.hangUp(provider, conn)

	provider.carryTheClock()
	first := s.nextFrame(conn)
	s.Equal("session.input_audio.append", first["type"])

	// Dropped and started again right away, as a fast sequence of typed turns would.
	provider.dropTheClock()
	provider.carryTheClock()

	// Ten frames from one 20 ms clock take about 180 ms after the first; two clocks would
	// send them in about half that. A slow runner only stretches the time, so it cannot
	// fail this.
	const frames = 10
	start := time.Time{}
	for i := 0; i < frames; i++ {
		frame := s.nextFrame(conn)
		s.Equal("session.input_audio.append", frame["type"])
		if i == 0 {
			start = time.Now()
		}
	}
	s.GreaterOrEqual(time.Since(start), 130*time.Millisecond, "a second silence clock is running")
}

func (s *QwenLiveSocketSuite) TestNewToolsReplaceTheToolsOnASessionUpdate() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{Instructions: "Be brief.", Voice: "yunshu"})
	defer s.hangUp(provider, conn)

	s.Require().NoError(provider.SetTools([]llm.Tool{{Name: "get_time"}}))
	update := s.nextFrame(conn)
	s.Equal("session.update", update["type"])
	s.NotEmpty(update["event_id"])
	session := update["session"].(map[string]any)
	s.NotContains(session, "instructions", "an update may leave the prompt as it was")
	s.Equal("yunshu", session["voice"], "the docs do not say an omitted voice is kept")
	s.Equal(map[string]any{"type": "none"}, session["delegation"])
	tools := session["tools"].([]any)
	s.Require().Len(tools, 1)
	s.Equal("get_time", tools[0].(map[string]any)["name"])
}

// TestSetToolsWithAnEmptyListWithdrawsThemAll: an omitted tools field on a later update keeps
// the tools the session already had, so an empty list has to go out as an empty array.
func (s *QwenLiveSocketSuite) TestSetToolsWithAnEmptyListWithdrawsThemAll() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{Tools: []llm.Tool{{Name: "get_weather"}}})
	defer s.hangUp(provider, conn)

	s.Require().NoError(provider.SetTools(nil))
	update := s.nextFrame(conn)
	s.Equal("session.update", update["type"])
	session := update["session"].(map[string]any)
	tools, present := session["tools"]
	s.Require().True(present, "tools must be sent as an empty array, not left out")
	s.Empty(tools.([]any))
}

func (s *QwenLiveSocketSuite) TestAToolAnswerGoesBackAsAFunctionCallOutput() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{})
	defer s.hangUp(provider, conn)

	s.Require().NoError(provider.Answer("call_1", `{"stock":7}`, nil))
	result := s.nextFrame(conn)
	s.Equal("session.item.create", result["type"])
	item := result["item"].(map[string]any)
	s.Equal("function_call_output", item["type"])
	s.Equal("call_1", item["call_id"])
	s.Equal(`{"stock":7}`, item["output"])
}

func (s *QwenLiveSocketSuite) TestCloseSendsSessionCloseAndReadsTheFinalUsage() {
	fake := newFakeLive("")
	defer fake.close()
	provider, conn := s.connect(fake, Options{})

	closed := make(chan error, 1)
	go func() { closed <- provider.Close() }()

	frame := s.nextFrame(conn)
	s.Equal("session.close", frame["type"])
	s.NotEmpty(frame["event_id"], "session.close requires an event id")
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage,
		[]byte(`{"type":"session.closed","event_id":"evt_c","reason":"close_requested","usage":{"seconds":29.6,"active_seconds":29.6,"paused_seconds":0}}`)))

	select {
	case err := <-closed:
		s.Require().NoError(err)
	case <-time.After(5 * time.Second):
		s.FailNow("Close kept waiting after session.closed arrived")
	}
	_ = conn.Close()

	var disconnected bool
	for {
		select {
		case event, ok := <-provider.Events():
			if !ok {
				s.True(disconnected, "session.closed reports the disconnect before the channel closes")
				return
			}
			switch typed := event.(type) {
			case sts.SessionUsage:
				s.True(typed.Final)
				s.Equal(int64(30), typed.Seconds)
			case sts.Disconnected:
				s.True(typed.Clean)
				disconnected = true
			}
		case <-time.After(5 * time.Second):
			s.FailNow("the events channel never closed")
			return
		}
	}
}
