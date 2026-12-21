package muse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// MuseSocketSuite runs the provider against a fake of Meta's socket, which is where the
// handshake, the audio on the wire and the order of tool outputs live.
type MuseSocketSuite struct {
	suite.Suite
}

func TestMuseSocketSuite(t *testing.T) {
	suite.Run(t, new(MuseSocketSuite))
}

const sessionCreated = `{"type":"session.created","event_id":"evt-0","message":{"type":"session.created",` +
	`"session":{"model":"muse-realtime-voice-1.0","audio":{"output":{"voice":"jade"}}}}}`

// fakeMeta accepts one session, keeps its handshake and answers it with reply.
type fakeMeta struct {
	server     *httptest.Server
	handshakes chan map[string]any
	query      chan string
	conns      chan *websocket.Conn
}

func newFakeMeta(reply string) *fakeMeta {
	fake := &fakeMeta{
		handshakes: make(chan map[string]any, 1),
		query:      make(chan string, 1),
		conns:      make(chan *websocket.Conn, 1),
	}
	upgrader := websocket.Upgrader{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.query <- r.URL.RawQuery
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var handshake map[string]any
		if err := json.Unmarshal(raw, &handshake); err != nil {
			return
		}
		fake.handshakes <- handshake
		if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
			return
		}
		if strings.Contains(reply, `"type":"error"`) {
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "Unauthorized"))
			return
		}
		fake.conns <- conn
		// The handler returning would close the connection the test still talks to.
		select {}
	}))
	return fake
}

func (f *fakeMeta) endpoint() string {
	return "ws://" + strings.TrimPrefix(f.server.URL, "http://")
}

// start opens a session against the fake, after prepare has set what a test needs on the
// provider before it starts.
func (s *MuseSocketSuite) start(fake *fakeMeta, options Options, prepare ...func(*STS)) (*STS, error) {
	options.URL = fake.endpoint()
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	options.HandshakeTimeout = 5 * time.Second
	provider, err := New(options)
	s.Require().NoError(err)
	for _, set := range prepare {
		set(provider)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	s.T().Cleanup(cancel)
	return provider, provider.Start(ctx)
}

// peer is the server side of a session: frames are what the provider sent, read as they come
// so a test can wait for one without a read deadline, which would end the connection.
type peer struct {
	conn   *websocket.Conn
	frames chan map[string]any
}

func (p *peer) WriteMessage(messageType int, data []byte) error {
	return p.conn.WriteMessage(messageType, data)
}

func (s *MuseSocketSuite) connect(fake *fakeMeta, options Options, prepare ...func(*STS)) (*STS, *peer) {
	provider, err := s.start(fake, options, prepare...)
	s.Require().NoError(err)
	select {
	case conn := <-fake.conns:
		server := &peer{conn: conn, frames: make(chan map[string]any, 1024)}
		go func() {
			for {
				_, raw, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var frame map[string]any
				if json.Unmarshal(raw, &frame) == nil {
					server.frames <- frame
				}
			}
		}()
		return provider, server
	case <-time.After(5 * time.Second):
		s.FailNow("the provider never connected")
		return nil, nil
	}
}

// next is the next client event, skipping the audio the silence filler sends when asked to.
func (s *MuseSocketSuite) next(conn *peer, skipAudio bool) map[string]any {
	timeout := time.After(5 * time.Second)
	for {
		select {
		case frame := <-conn.frames:
			if skipAudio && frame["type"] == eventAudioAppend {
				continue
			}
			return frame
		case <-timeout:
			s.FailNow("the provider sent nothing")
			return nil
		}
	}
}

// quiet checks the provider sends nothing but audio for a while, since a step may still have
// calls to come until Meta says it is over.
func (s *MuseSocketSuite) quiet(conn *peer, wait time.Duration) {
	deadline := time.After(wait)
	for {
		select {
		case frame := <-conn.frames:
			s.Require().Equal(eventAudioAppend, frame["type"], "nothing but audio goes up before the step is over")
		case <-deadline:
			return
		}
	}
}

func (s *MuseSocketSuite) TestTheHandshakeCarriesTheBareKeyTheAudioTheVoiceAndTheBackend() {
	fake := newFakeMeta(strings.Replace(sessionCreated, `"jade"`, `"rain"`, 1))
	provider, _ := s.connect(fake, Options{
		APIKey:       "secret-key",
		Voice:        "rain",
		Instructions: "Be brief.",
		Tools:        []llm.Tool{{Name: "get_weather", Description: "Weather.", Parameters: map[string]any{"type": "object"}}},
		Backend:      "muse-ember-1.0",
	})
	defer provider.Close()

	s.Contains(<-fake.query, "session_id=")
	handshake := <-fake.handshakes
	s.Equal(DefaultModel, handshake["model"])
	s.Equal(map[string]any{"access_token": "secret-key"}, handshake["authorization"], "the key goes on its own, with no Bearer")
	session := handshake["session"].(map[string]any)
	s.Equal("Be brief.", session["instructions"])
	audioConfig := session["audio"].(map[string]any)
	input := audioConfig["input"].(map[string]any)
	output := audioConfig["output"].(map[string]any)
	s.Equal(map[string]any{"type": "audio/pcm", "rate": float64(SampleRate)}, input["format"])
	s.Equal(map[string]any{"type": "audio/pcm", "rate": float64(SampleRate)}, output["format"])
	s.Equal("rain", output["voice"])
	s.Equal(map[string]any{"create_response": true, "vad_settings": map[string]any{"type": "native_vad"}}, input["turn_detection"])

	delegated := session["delegation"].(map[string]any)
	s.Equal("RESPONSES", delegated["type"])
	responses := delegated["responses"].(map[string]any)
	s.Equal("muse-ember-1.0", responses["model"])
	s.Equal(map[string]any{"effort": "low"}, responses["reasoning"])
	s.Equal([]any{map[string]any{
		"type": "function", "name": "get_weather", "description": "Weather.", "parameters": map[string]any{"type": "object"},
	}}, responses["tools"])
}

func (s *MuseSocketSuite) TestASessionWithNoToolsDelegatesNothing() {
	fake := newFakeMeta(sessionCreated)
	provider, _ := s.connect(fake, Options{})
	defer provider.Close()

	session := (<-fake.handshakes)["session"].(map[string]any)
	s.NotContains(session, "delegation")
	s.NotContains(session["audio"].(map[string]any)["output"].(map[string]any), "voice", "no voice asked for is Meta's default")
}

func (s *MuseSocketSuite) TestARefusedKeyFailsTheStartWithMetasReason() {
	fake := newFakeMeta(`{"type":"error","event_id":"","message":{"type":"error","error":{"param":"authorization.access_token",` +
		`"code":"invalid_api_key","message":"Missing or invalid API key","type":"invalid_request_error"}}}`)

	_, err := s.start(fake, Options{APIKey: "nope"})
	s.Require().Error(err)
	s.Contains(err.Error(), "invalid_api_key")
}

func (s *MuseSocketSuite) TestAVoiceMetaFellBackFromFailsTheStart() {
	fake := newFakeMeta(sessionCreated)
	_, err := s.start(fake, Options{Voice: "no-such-voice"})
	s.Require().Error(err)
	s.Contains(err.Error(), `no voice "no-such-voice"`)
}

// TestASessionCreatedWithoutTheSessionFailsAStartThatAskedForAVoice: Meta says which voice it
// speaks in only in session.created, so one that does not say cannot be trusted with a voice.
func (s *MuseSocketSuite) TestASessionCreatedWithoutTheSessionFailsAStartThatAskedForAVoice() {
	fake := newFakeMeta(`{"type":"session.created","event_id":"evt-0","message":{"type":"session.created"}}`)
	_, err := s.start(fake, Options{Voice: "rain"})
	s.Require().Error(err)
	s.Contains(err.Error(), `does not confirm the voice "rain"`)
}

func (s *MuseSocketSuite) TestTheCallersAudioGoesUpAt24kHz() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	samples := make([]int16, sts.InputSampleRate/10)
	for i := range samples {
		samples[i] = 1000
	}
	s.Require().NoError(provider.ProcessAudio(audio.PcmData{Samples: samples, SampleRate: sts.InputSampleRate, Channels: 1}, sts.Participant{}))

	// The silence filler may have sent zeros first; the caller's audio is the first that is not.
	for {
		frame := s.next(conn, false)
		s.Require().Equal(eventAudioAppend, frame["type"])
		message := frame["message"].(map[string]any)
		s.Equal(eventAudioAppend, message["type"])
		raw, err := base64.StdEncoding.DecodeString(message["audio"].(string))
		s.Require().NoError(err)
		if strings.Trim(string(raw), "\x00") == "" {
			continue
		}
		s.Len(raw, SampleRate/10*2, "100 ms at 24 kHz")
		return
	}
}

// TestSilenceFillsTheTimeTheCallerSendsNothing: Meta drops a connection that sends nothing for
// about two minutes, so the clock is kept with silence.
func (s *MuseSocketSuite) TestSilenceFillsTheTimeTheCallerSendsNothing() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	var silentMs float64
	for silentMs < 500 {
		frame := s.next(conn, false)
		s.Require().Equal(eventAudioAppend, frame["type"])
		raw, err := base64.StdEncoding.DecodeString(frame["message"].(map[string]any)["audio"].(string))
		s.Require().NoError(err)
		s.Empty(strings.Trim(string(raw), "\x00"))
		silentMs += float64(len(raw)/2) * 1000 / SampleRate
	}
}

func (s *MuseSocketSuite) TestInterruptCancelsTheReplyInFlightAndNothingWhenSilent() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(provider.Interrupt(0))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"response.created","event_id":"evt-1","message":{"type":"response.created","response":{"id":"resp-1","status":"incomplete"}}}`)))
	s.Eventually(func() bool { return provider.currentID() == "resp-1" }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(provider.Interrupt(1200))

	frame := s.next(conn, true)
	s.Equal(eventResponseCancel, frame["type"], "the silent interrupt sent nothing, so the cancel is the first event")
	s.Equal(map[string]any{"type": eventResponseCancel}, frame["message"])
}

func (s *MuseSocketSuite) TestAPromptIsADeveloperInstructionAndAReply() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(provider.Prompt("Greet the caller."))
	item := s.next(conn, true)
	s.Equal(eventItemCreate, item["type"])
	s.Equal(map[string]any{
		"type": "instruction", "role": "developer",
		"content": []any{map[string]any{"type": "input_text", "text": "Greet the caller."}},
	}, item["message"].(map[string]any)["item"])
	s.Equal(eventResponseCreate, s.next(conn, true)["type"])
}

// instructions reads the instructions of one Prompt, up to the reply it asks for.
func (s *MuseSocketSuite) instructions(conn *peer) []string {
	var texts []string
	for {
		frame := s.next(conn, true)
		if frame["type"] == eventResponseCreate {
			return texts
		}
		s.Require().Equal(eventItemCreate, frame["type"])
		item := frame["message"].(map[string]any)["item"].(map[string]any)
		s.Equal("instruction", item["type"])
		s.Equal("developer", item["role"])
		texts = append(texts, item["content"].([]any)[0].(map[string]any)["text"].(string))
	}
}

// lockedLog keeps what a provider logs, for a test to read while the session's goroutines may
// still be writing to it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

const promptCutWarning = "a prompt was cut to the instructions Meta is sent for one reply"

// TestALongPromptGoesUpAsInstructionsCutAtWhitespace: Meta refuses an instruction over 1,024
// tokens and still runs the reply asked for after it, so a long text goes up as several
// instructions under 1,000 bytes, which Meta acts on together, split between words.
func (s *MuseSocketSuite) TestALongPromptGoesUpAsInstructionsCutAtWhitespace() {
	fake := newFakeMeta(sessionCreated)
	logged := &lockedLog{}
	provider, conn := s.connect(fake, Options{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	defer provider.Close()

	text := strings.Repeat("The clinic is open on weekdays and the parking lot is behind the building. ", 33)
	s.Require().NoError(provider.Prompt(text))
	items := s.instructions(conn)
	s.Require().Len(items, 3)
	s.Equal(text, strings.Join(items, ""), "the instructions together are the whole text")
	for i, item := range items {
		s.LessOrEqual(len(item), 1000)
		if i > 0 {
			s.True(strings.HasPrefix(item, " "), "the text is split between words")
		}
	}
	s.NotContains(logged.String(), promptCutWarning, "nothing was cut")
}

// TestAPromptWithNoWhitespaceIsSplitBetweenCharacters: a script written without spaces is
// split on a rune boundary, so no instruction carries half a character.
func (s *MuseSocketSuite) TestAPromptWithNoWhitespaceIsSplitBetweenCharacters() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	text := strings.Repeat("天気は晴れ。", 150)
	s.Require().NoError(provider.Prompt(text))
	items := s.instructions(conn)
	s.Require().Len(items, 3)
	s.Equal(text, strings.Join(items, ""))
	for _, item := range items {
		s.LessOrEqual(len(item), 1000)
		s.True(utf8.ValidString(item), "the split falls between characters")
	}
}

// TestAPromptOfAThousandBytesIsOneInstruction: the limit is on the bytes of an instruction,
// so a text of exactly that many goes up whole and one byte more is split.
func (s *MuseSocketSuite) TestAPromptOfAThousandBytesIsOneInstruction() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	text := strings.Repeat("word ", 200)
	s.Require().NoError(provider.Prompt(text))
	s.Equal([]string{text}, s.instructions(conn))

	s.Require().NoError(provider.Prompt(text + "s"))
	s.Equal([]string{"word", strings.TrimPrefix(text, "word") + "s"}, s.instructions(conn))
}

// TestAPromptThatFitsIsNotCutForATrailingNewline: a break at whitespace may not spend an
// instruction on the text's last newline alone, which would leave too few for the rest.
func (s *MuseSocketSuite) TestAPromptThatFitsIsNotCutForATrailingNewline() {
	fake := newFakeMeta(sessionCreated)
	logged := &lockedLog{}
	provider, conn := s.connect(fake, Options{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	defer provider.Close()

	text := strings.Repeat("天気は晴れ。", 444) + "\n"
	s.Require().NoError(provider.Prompt(text))
	items := s.instructions(conn)
	s.Equal(text, strings.Join(items, ""), "the whole text goes up")
	s.LessOrEqual(len(items), 8)
	s.NotContains(logged.String(), promptCutWarning)
}

// TestAPromptPastEightInstructionsIsCutWithAMarker: eight instructions is the most one Prompt
// sends, so a text that needs more loses its start, where an app's instructions are, and keeps
// its end, where an app appends what is new; the first instruction says it is not whole.
func (s *MuseSocketSuite) TestAPromptPastEightInstructionsIsCutWithAMarker() {
	fake := newFakeMeta(sessionCreated)
	logged := &lockedLog{}
	provider, conn := s.connect(fake, Options{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	defer provider.Close()

	text := strings.Repeat("天気は晴れ。", 1000) + "The task finished: the order shipped."
	s.Require().NoError(provider.Prompt(text))
	items := s.instructions(conn)
	s.Require().Len(items, 8)
	for _, item := range items {
		s.LessOrEqual(len(item), 1000)
		s.True(utf8.ValidString(item))
	}
	first := items[0]
	s.True(strings.HasPrefix(first, cutMarker))
	s.Greater(len(first), len(cutMarker)+500, "the first instruction carries text past its marker")
	s.True(strings.HasSuffix(text, strings.TrimPrefix(first, cutMarker)+strings.Join(items[1:], "")))
	s.True(strings.HasSuffix(strings.Join(items[1:], ""), "The task finished: the order shipped."), "the appended update is kept whole")
	s.Contains(logged.String(), promptCutWarning)
}

// TestAPromptKeepsTheCallersStopForTheReplyThatAnswersThem: an app may prompt between the
// caller's stop and the reply Meta gives them, and that reply still times the caller's wait.
func (s *MuseSocketSuite) TestAPromptKeepsTheCallersStopForTheReplyThatAnswersThem() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"input_audio_buffer.speech_stopped","event_id":"e1","message":{"type":"input_audio_buffer.speech_stopped","item_id":"i1"}}`)))
	for event := range provider.Events() {
		if _, ok := event.(sts.SpeechStopped); ok {
			break
		}
	}
	// The wait is at least this long, where a stop the Prompt cleared reports 0.
	time.Sleep(2 * time.Millisecond)
	s.Require().NoError(provider.Prompt("Tell the caller you are checking."))
	for _, frame := range []string{
		`{"type":"response.created","event_id":"e2","message":{"type":"response.created","response":{"id":"r1"}}}`,
		`{"type":"response.output_audio.delta","event_id":"e3","message":{"type":"response.output_audio.delta","response_id":"r1","delta":"AAAAAA=="}}`,
		`{"type":"response.done","event_id":"e4","message":{"type":"response.done","response":{"id":"r1","status":"completed"}}}`,
	} {
		s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(frame)))
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-provider.Events():
			if complete, ok := event.(sts.ResponseComplete); ok {
				s.GreaterOrEqual(complete.TimeToFirstByteMs, 2.0)
				return
			}
		case <-deadline:
			s.FailNow("the reply was never settled")
		}
	}
}

// TestARefusedEventReachesTheCallerWithMetasCode: Meta refuses an event with an error frame
// that names no event of ours and keeps the session open, so the refusal is reported as it
// comes rather than dropped.
func (s *MuseSocketSuite) TestARefusedEventReachesTheCallerWithMetasCode() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"message":{"error":{"param":"item.content[0].text","code":"string_above_max_length",`+
			`"message":"Invalid 'item.content[0].text': string too long.","type":"invalid_request_error"},"type":"error"},`+
			`"type":"error","event_id":"evt-1"}`)))
	for event := range provider.Events() {
		if failed, ok := event.(sts.Error); ok {
			s.Contains(failed.Err.Error(), "string_above_max_length")
			s.False(failed.Fatal, "Meta keeps the session open after a refused event")
			return
		}
	}
	s.FailNow("the events ended before the error")
}

// TestOutputsGoUpInTheOrderTheCallsCameOnceTheStepIsOver: Meta takes a step's outputs in the
// order of its calls and carries on only on delegation.response.create, so answers that come
// back out of order, and before the step has ended, are held until both are true.
func (s *MuseSocketSuite) TestOutputsGoUpInTheOrderTheCallsCameOnceTheStepIsOver() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{Tools: []llm.Tool{{Name: "get_weather"}}})
	defer provider.Close()

	for _, call := range []string{"call_a", "call_b"} {
		s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"delegation.tool_call","event_id":"e","message":{"type":"delegation.tool_call","delegation_id":"dlg_1",`+
				`"call_id":"`+call+`","name":"get_weather","arguments":"{}"}}`)))
	}
	calls := 0
	for calls < 2 {
		if _, ok := (<-provider.Events()).(sts.ToolCall); ok {
			calls++
		}
	}
	s.Require().NoError(provider.Answer("call_b", "rain", nil))
	s.Require().NoError(provider.Answer("call_a", "sun", nil))
	s.quiet(conn, 300*time.Millisecond)
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"delegation.response.done","event_id":"e","message":{"type":"delegation.response.done","delegation_id":"dlg_1","status":"completed"}}`)))

	first, second := s.next(conn, true), s.next(conn, true)
	s.Equal(eventDelegationItemCreate, first["type"])
	s.Equal(map[string]any{"type": "function_call_output", "call_id": "call_a", "output": map[string]any{"type": "text", "value": "sun"}},
		first["message"].(map[string]any)["item"])
	s.Equal("call_b", second["message"].(map[string]any)["item"].(map[string]any)["call_id"])
	s.Equal(eventDelegationResponseStart, s.next(conn, true)["type"])
	s.Error(provider.Answer("call_a", "again", nil), "an answered call takes no second answer")
}

// TestASecondStepOfTheBackendIsARoundOfItsOwn: once a step's outputs have gone up, the
// backend may call again in the same delegation, and that call is answered on its own rather
// than held with the step that is over.
func (s *MuseSocketSuite) TestASecondStepOfTheBackendIsARoundOfItsOwn() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{Tools: []llm.Tool{{Name: "get_weather"}}})
	defer provider.Close()

	ask := func(call string) sts.ToolCall {
		s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"delegation.tool_call","event_id":"e","message":{"type":"delegation.tool_call","delegation_id":"dlg_1",`+
				`"call_id":"`+call+`","name":"get_weather","arguments":"{}"}}`)))
		for event := range provider.Events() {
			if asked, ok := event.(sts.ToolCall); ok {
				return asked
			}
		}
		s.FailNow("the events ended before the call")
		return sts.ToolCall{}
	}
	done := func() {
		s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"delegation.response.done","event_id":"e","message":{"type":"delegation.response.done","delegation_id":"dlg_1","status":"completed"}}`)))
	}

	first := ask("call_a")
	done()
	s.Require().NoError(provider.Answer("call_a", "sun", nil))
	s.Equal("call_a", s.next(conn, true)["message"].(map[string]any)["item"].(map[string]any)["call_id"])
	s.Equal(eventDelegationResponseStart, s.next(conn, true)["type"])

	second := ask("call_b")
	s.NotEqual(first.Round, second.Round)
	done()
	s.Require().NoError(provider.Answer("call_b", "rain", nil))
	item := s.next(conn, true)
	s.Equal(eventDelegationItemCreate, item["type"])
	s.Equal("call_b", item["message"].(map[string]any)["item"].(map[string]any)["call_id"])
	s.Equal(eventDelegationResponseStart, s.next(conn, true)["type"])
}

// openFor makes the session one the server opened that long ago.
func openFor(provider *STS, open time.Duration) {
	provider.mu.Lock()
	provider.openedAt = time.Now().Add(-open)
	provider.mu.Unlock()
}

// secondsUntilTheEnd closes the session and returns the seconds it reported on the way out.
func (s *MuseSocketSuite) secondsUntilTheEnd(provider *STS) []sts.SessionUsage {
	s.Require().NoError(provider.Close())
	var reports []sts.SessionUsage
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event, open := <-provider.Events():
			if !open {
				return reports
			}
			if usage, ok := event.(sts.SessionUsage); ok {
				reports = append(reports, usage)
			}
		case <-deadline:
			s.FailNow("the events never ended")
			return nil
		}
	}
}

// untilSeconds reads the events until a seconds report, and returns it.
func (s *MuseSocketSuite) untilSeconds(provider *STS) sts.SessionUsage {
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-provider.Events():
			if usage, ok := event.(sts.SessionUsage); ok {
				return usage
			}
		case <-deadline:
			s.FailNow("no seconds were reported")
			return sts.SessionUsage{}
		}
	}
}

// TestClosingReportsTheSecondsTheSessionWasOpen: Meta bills every second from the handshake
// to the close and reports none, so the session reports them on its own clock, rounded up.
func (s *MuseSocketSuite) TestClosingReportsTheSecondsTheSessionWasOpen() {
	fake := newFakeMeta(sessionCreated)
	provider, _ := s.connect(fake, Options{})
	openFor(provider, 30*time.Second+100*time.Millisecond)

	s.Equal([]sts.SessionUsage{{Seconds: 31, Final: true}}, s.secondsUntilTheEnd(provider))
}

// TestASettledReplyReportsTheSecondsSoFarAndTheCloseOnlyTheRest: a router that stops before
// the close has then billed the seconds up to the last reply, and since each report counts
// from the start, the final one adds only the seconds after it.
func (s *MuseSocketSuite) TestASettledReplyReportsTheSecondsSoFarAndTheCloseOnlyTheRest() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	openFor(provider, 90*time.Second+100*time.Millisecond)

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"response.created","event_id":"e","message":{"type":"response.created","response":{"id":"resp-1"}}}`)))
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"response.done","event_id":"e","message":{"type":"response.done","response":{"id":"resp-1","status":"completed"}}}`)))
	s.Equal(sts.SessionUsage{Seconds: 90}, s.untilSeconds(provider), "the whole seconds so far")

	s.Equal([]sts.SessionUsage{{Seconds: 91, Final: true}}, s.secondsUntilTheEnd(provider),
		"the final count includes the 90 seconds already reported, so they are billed once")
}

// TestAnIdleSessionReportsItsSecondsOnATick: a session with no reply for a long time still
// reports its seconds before the close.
func (s *MuseSocketSuite) TestAnIdleSessionReportsItsSecondsOnATick() {
	fake := newFakeMeta(sessionCreated)
	provider, _ := s.connect(fake, Options{}, func(provider *STS) { provider.secondsEvery = 20 * time.Millisecond })
	openFor(provider, 45*time.Second+100*time.Millisecond)

	s.Equal(sts.SessionUsage{Seconds: 45}, s.untilSeconds(provider))
	reports := s.secondsUntilTheEnd(provider)
	s.Require().NotEmpty(reports)
	s.Equal(sts.SessionUsage{Seconds: 46, Final: true}, reports[len(reports)-1], "the final report comes last")
	for _, report := range reports[:len(reports)-1] {
		s.False(report.Final)
		s.LessOrEqual(report.Seconds, int64(46))
	}
}

// TestAServerDropMidReplySettlesItBillsTheSecondsAndFails: Meta closes a session with 1008,
// at its 60-minute limit among other times, and there is no resume, so the reply it cut off
// is settled, the seconds up to the drop are billed, and the session is reported over.
func (s *MuseSocketSuite) TestAServerDropMidReplySettlesItBillsTheSecondsAndFails() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()
	openFor(provider, 60*time.Minute-900*time.Millisecond)

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"response.created","event_id":"e","message":{"type":"response.created","response":{"id":"resp-1"}}}`)))
	s.Eventually(func() bool { return provider.currentID() == "resp-1" }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(conn.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "session limit reached")))

	var complete *sts.ResponseComplete
	var seconds *sts.SessionUsage
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-provider.Events():
			switch typed := event.(type) {
			case sts.ResponseComplete:
				complete = &typed
			case sts.SessionUsage:
				seconds = &typed
			case sts.Error:
				s.Require().NotNil(complete, "the reply is settled before the session is reported over")
				s.Equal("resp-1", complete.ResponseID)
				s.True(complete.Interrupted, "the rest of the reply is not coming")
				s.Require().NotNil(seconds, "the seconds are billed before the session is reported over")
				s.Equal(sts.SessionUsage{Seconds: 3600, Final: true}, *seconds)
				s.True(typed.Fatal)
				s.True(websocket.IsCloseError(typed.Err, websocket.ClosePolicyViolation))
				return
			}
		case <-deadline:
			s.FailNow("the drop was never reported")
		}
	}
}

// TestAServerDropEndsTheSessionWithoutAClose: a connection Meta ended carries nothing more,
// so the events end and what the app sends next is refused, rather than written to a dead
// connection until the app hangs up.
func (s *MuseSocketSuite) TestAServerDropEndsTheSessionWithoutAClose() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	s.Require().NoError(conn.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "session limit reached")))

	deadline := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-provider.Events():
		case <-deadline:
			s.FailNow("the events never ended")
		}
	}
	s.Error(provider.Prompt("are you still there?"))
}

// TestAPromptThatIsNotUTF8IsCutByBytes: with no rune start to cut at, the pieces are cut by
// bytes rather than left empty.
func (s *MuseSocketSuite) TestAPromptThatIsNotUTF8IsCutByBytes() {
	text := strings.Repeat("\x80", 2000)
	pieces, shortened := split(text, 1000, 8)
	s.False(shortened)
	s.Equal([]string{text[:1000], text[1000:]}, pieces)

	pieces, shortened = split(strings.Repeat("\x80", 9000), 1000, 8)
	s.True(shortened)
	s.Len(pieces, 8)
	for _, piece := range pieces {
		s.Len(piece, 1000)
	}
}

// TestCloseReturnsWhileAWriteIsStuckOnAServerThatStoppedReading: a write to a server that
// reads nothing blocks once the socket's buffers fill, and Close must not wait behind it.
func (s *MuseSocketSuite) TestCloseReturnsWhileAWriteIsStuckOnAServerThatStoppedReading() {
	fake := newFakeMeta(sessionCreated)
	provider, err := s.start(fake, Options{})
	s.Require().NoError(err)
	<-fake.conns // the server reads nothing from here on

	var written atomic.Int64
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		second := audio.PcmData{Samples: make([]int16, sts.InputSampleRate), SampleRate: sts.InputSampleRate, Channels: 1}
		for provider.ProcessAudio(second, sts.Participant{}) == nil {
			written.Add(1)
		}
	}()
	s.Eventually(func() bool {
		before := written.Load()
		time.Sleep(200 * time.Millisecond)
		return written.Load() == before
	}, 10*time.Second, time.Millisecond, "the writes never filled the socket")

	closed := make(chan struct{})
	go func() {
		_ = provider.Close()
		close(closed)
	}()
	// Close spends up to closeGrace on the close frame, which the full socket does not take,
	// so the margin is over that.
	select {
	case <-closed:
	case <-time.After(closeGrace + 2*time.Second):
		s.FailNow("Close waited behind the stuck write")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		s.FailNow("the stuck write never ended")
	}
}

// TestCloseStopsAStartStillWaitingForTheSession: a call that hangs up while Meta has not yet
// opened the session ends the Start then, not at the handshake timeout.
func (s *MuseSocketSuite) TestCloseStopsAStartStillWaitingForTheSession() {
	fake := newFakeMeta(`{"type":"rate_limits.updated","event_id":"e","message":{"type":"rate_limits.updated"}}`)
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint(), HandshakeTimeout: 30 * time.Second})
	s.Require().NoError(err)
	started := make(chan error, 1)
	go func() { started <- provider.Start(s.T().Context()) }()
	<-fake.handshakes

	s.Require().NoError(provider.Close())
	select {
	case err := <-started:
		s.Require().Error(err)
		s.Contains(err.Error(), "session closed")
	case <-time.After(5 * time.Second):
		s.FailNow("the Start went on waiting after Close")
	}
}

// TestAnErrorOutsideTheEnvelopeFailsTheStartWithItsReason: a frame is read by its type first,
// so an error that comes without a message still says why the session was refused.
func (s *MuseSocketSuite) TestAnErrorOutsideTheEnvelopeFailsTheStartWithItsReason() {
	fake := newFakeMeta(`{"type":"error","error":{"code":"invalid_api_key","message":"Missing or invalid API key",` +
		`"type":"invalid_request_error"}}`)

	_, err := s.start(fake, Options{APIKey: "nope"})
	s.Require().Error(err)
	s.Contains(err.Error(), "invalid_api_key")
}

// TestAnErrorOutsideTheEnvelopeMidSessionReachesTheCaller: the same holds once the session is
// open.
func (s *MuseSocketSuite) TestAnErrorOutsideTheEnvelopeMidSessionReachesTheCaller() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	defer provider.Close()

	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"error","error":{"code":"rate_limit_exceeded","message":"Too many requests","type":"rate_limit_error"}}`)))
	for event := range provider.Events() {
		if failed, ok := event.(sts.Error); ok {
			s.Contains(failed.Err.Error(), "rate_limit_exceeded")
			return
		}
	}
	s.FailNow("the events ended before the error")
}

// TestADropWithNobodyReadingStillLetsCloseEndTheEvents: when the server drops a session whose
// events nobody reads, its final seconds wait on the consumer, and Close must still close the
// events rather than wait behind that report.
func (s *MuseSocketSuite) TestADropWithNobodyReadingStillLetsCloseEndTheEvents() {
	fake := newFakeMeta(sessionCreated)
	provider, conn := s.connect(fake, Options{})
	openFor(provider, 10*time.Second)

	// Connected and ResponseStarted, then errors, leave one free slot, which the settled
	// reply takes, so the final seconds of the drop wait on the consumer.
	s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
		`{"type":"response.created","event_id":"e","message":{"type":"response.created","response":{"id":"resp-1"}}}`)))
	for range sts.EmitterBuffer - 3 {
		s.Require().NoError(conn.WriteMessage(websocket.TextMessage, []byte(
			`{"type":"error","event_id":"e","message":{"type":"error","error":{"code":"c","message":"m"}}}`)))
	}
	s.Require().NoError(conn.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "")))
	s.Eventually(func() bool {
		blocked, _ := provider.emitter.Blocked()
		return blocked
	}, 5*time.Second, 10*time.Millisecond, "the final seconds of the drop never waited on the consumer")

	s.Require().NoError(provider.Close())
	s.Eventually(func() bool {
		blocked, _ := provider.emitter.Blocked()
		return !blocked
	}, closeGrace+time.Second, 10*time.Millisecond, "Close left the report waiting")

	// The events are read only now, once Close has let go of the report, so reading them
	// cannot be what delivered it.
	var complete []sts.ResponseComplete
	var seconds []sts.SessionUsage
	deadline := time.After(5 * time.Second)
	for drained := false; !drained; {
		select {
		case event, open := <-provider.Events():
			switch typed := event.(type) {
			case sts.ResponseComplete:
				complete = append(complete, typed)
			case sts.SessionUsage:
				seconds = append(seconds, typed)
			}
			drained = !open
		case <-deadline:
			s.FailNow("the events never ended")
		}
	}
	s.Require().Len(complete, 1, "the settled reply took the last free slot")
	s.Equal("resp-1", complete[0].ResponseID)
	s.True(complete[0].Interrupted)
	s.Empty(seconds, "the final seconds were the report left waiting, and Close let it go")
}
