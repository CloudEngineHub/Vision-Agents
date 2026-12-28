package assemblyai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool/keypooltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// AssemblyAISocketSuite runs the provider against a fake socket, which is where the query
// string, the credentials, the handshake, the frames of an utterance, barge-in, a server
// that fails mid-call and the wait for the tail of a call live.
type AssemblyAISocketSuite struct {
	suite.Suite
}

func TestAssemblyAISocketSuite(t *testing.T) {
	suite.Run(t, new(AssemblyAISocketSuite))
}

// fakeTTS is a streaming socket that opens each session the way the real one does, since
// the provider says nothing until it has been opened.
type fakeTTS struct {
	server   *httptest.Server
	conns    chan *websocket.Conn
	requests chan *http.Request
	// greeting is what the server says first on each connection. Nil means a Begin for the
	// default model that expires in an hour.
	greeting func() []byte
}

func newFakeTTS(s *AssemblyAISocketSuite) *fakeTTS {
	fake := &fakeTTS{
		conns:    make(chan *websocket.Conn, 4),
		requests: make(chan *http.Request, 4),
	}
	upgrader := websocket.Upgrader{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.requests <- r
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		greeting := beginFrame(DefaultModel, time.Now().Add(time.Hour))
		if fake.greeting != nil {
			greeting = fake.greeting()
		}
		if greeting != nil {
			_ = conn.WriteMessage(websocket.TextMessage, greeting)
		}
		fake.conns <- conn
	}))
	s.T().Cleanup(fake.server.Close)
	return fake
}

func (f *fakeTTS) endpoint() string {
	return "ws" + strings.TrimPrefix(f.server.URL, "http") + Path
}

// beginFrame is the Begin the live socket sent on 2026-12-24, cut to the fields read here.
func beginFrame(model string, expires time.Time) []byte {
	return fmt.Appendf(nil, `{"type":"Begin","id":"session","expires_at":%d,"configuration":{`+
		`"language":"english","sample_rate":24000,"encoding":"pcm_s16le","voice_id":"aai-montgomery",`+
		`"model":%q,"unknown_params":[]}}`, expires.Unix(), model)
}

func pcmBase64(samples int) string {
	return base64.StdEncoding.EncodeToString(make([]byte, samples*2))
}

// started opens a provider against the fake and returns the server's half of the socket.
func (s *AssemblyAISocketSuite) started(fake *fakeTTS, options Options) (*TTS, *peer) {
	options.APIKey = "test-key"
	options.URL = fake.endpoint()
	provider, err := New(options)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Require().NoError(provider.Start(s.T().Context()))
	s.IsType(tts.Connected{}, s.next(provider))
	return provider, s.accepted(fake)
}

func (s *AssemblyAISocketSuite) accepted(fake *fakeTTS) *peer {
	select {
	case conn := <-fake.conns:
		s.T().Cleanup(func() { _ = conn.Close() })
		return newPeer(conn)
	case <-time.After(2 * time.Second):
		s.FailNow("no connection")
		return nil
	}
}

// peer is the server's half of a socket. Its frames are read by one goroutine, since a
// websocket read that timed out cannot be resumed.
type peer struct {
	conn   *websocket.Conn
	frames chan clientMessage
	ended  chan struct{}
}

func newPeer(conn *websocket.Conn) *peer {
	p := &peer{conn: conn, frames: make(chan clientMessage, 16), ended: make(chan struct{})}
	go func() {
		defer close(p.ended)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var message clientMessage
			if json.Unmarshal(raw, &message) == nil {
				p.frames <- message
			}
		}
	}()
	return p
}

// read is the next frame the provider sent.
func (s *AssemblyAISocketSuite) read(p *peer) clientMessage {
	select {
	case message := <-p.frames:
		return message
	case <-time.After(2 * time.Second):
		s.FailNow("no frame")
		return clientMessage{}
	}
}

// silent asserts the provider sends nothing for a moment.
func (s *AssemblyAISocketSuite) silent(p *peer) {
	select {
	case message := <-p.frames:
		s.FailNowf("unexpected frame", "%#v", message)
	case <-time.After(100 * time.Millisecond):
	}
}

func (s *AssemblyAISocketSuite) say(p *peer, frame string) {
	s.Require().NoError(p.conn.WriteMessage(websocket.TextMessage, []byte(frame)))
}

func (s *AssemblyAISocketSuite) audio(conn *peer) {
	s.say(conn, `{"type":"Audio","audio":"`+pcmBase64(1_920)+`","flush_id":0}`)
}

func (s *AssemblyAISocketSuite) next(provider *TTS) tts.Event {
	select {
	case event := <-provider.Events():
		return event
	case <-time.After(3 * time.Second):
		s.FailNow("no event")
		return nil
	}
}

// until reads events up to and including the first that satisfies done.
func (s *AssemblyAISocketSuite) until(provider *TTS, done func(tts.Event) bool) []tts.Event {
	var events []tts.Event
	for {
		event := s.next(provider)
		events = append(events, event)
		if done(event) {
			return events
		}
	}
}

func completed(event tts.Event) bool {
	_, ok := event.(tts.SynthesisComplete)
	return ok
}

func (s *AssemblyAISocketSuite) TestTheQueryCarriesTheSessionAndTheKeyGoesBareInTheHeader() {
	fake := newFakeTTS(s)
	s.started(fake, Options{VoiceID: "aai-selena", Language: "en", SampleRate: 24_000})

	request := <-fake.requests
	s.Equal(Path, request.URL.Path)
	query := request.URL.Query()
	s.Equal(DefaultModel, query.Get("model_id"))
	s.Equal("aai-selena", query.Get("voice_id"))
	s.Equal("english", query.Get("language"))
	s.Equal("24000", query.Get("sample_rate"))
	s.Equal("pcm_s16le", query.Get("encoding"))
	s.Equal("false", query.Get("word_boundaries"))
	s.Empty(query.Get("token"), "the key never goes in the URL")
	s.Equal("test-key", request.Header.Get("Authorization"))
}

func (s *AssemblyAISocketSuite) TestTheVoiceIsTheOneTheServerOpenedWhenNoneWasAsked() {
	fake := newFakeTTS(s)
	provider, _ := s.started(fake, Options{})
	s.Equal("aai-montgomery", provider.Voice())
}

func (s *AssemblyAISocketSuite) TestStartFailsWithWhatTheServerSaidWhenItRefusesTheSession() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte {
		return []byte(`{"type":"Error","error_code":3006,"error":"Bad connection parameters: model_id","error_type":"invalid_parameter","retryable":false}`)
	}
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)

	err = provider.Start(s.T().Context())
	s.Require().Error(err)
	s.Contains(err.Error(), "Bad connection parameters")
	s.Contains(err.Error(), "3006")
}

func (s *AssemblyAISocketSuite) TestStartRefusesASessionOpenedOnAnotherModel() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte { return beginFrame("assemblyai-tts-1", time.Now().Add(time.Hour)) }
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)

	err = provider.Start(s.T().Context())
	s.Require().Error(err)
	s.Contains(err.Error(), "assemblyai-tts-1")
}

func (s *AssemblyAISocketSuite) TestAnInvalidKeyFrameIsCountedAsAnInvalidKey() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte {
		return []byte(`{"type":"Error","error_code":1008,"error":"Unauthorized: Invalid API key","error_type":"unauthorized","retryable":false}`)
	}
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)
	counted := func() float64 {
		return keypooltest.Series(s.T(), "router_keypool_refused_attempts_total", apiKeyEnvVar)["/customer/tts/invalid_key"]
	}
	before := counted()

	ctx := keypool.WithCaller(s.T().Context(), "tts", DefaultModel)
	s.Require().Error(provider.Start(ctx))
	s.Equal(before+1, counted())
}

func (s *AssemblyAISocketSuite) TestStartGivesUpWhenItsContextEndsDuringTheHandshake() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte { return nil }
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)

	ctx, cancel := context.WithTimeout(s.T().Context(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	err = provider.Start(ctx)
	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Less(time.Since(began), 2*time.Second)
}

func (s *AssemblyAISocketSuite) TestAnUtteranceIsSentWholeOnItsFinalAndFlushed() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello there, "}))
	started := s.next(provider).(tts.SynthesisStarted)
	s.Equal("u1", started.SynthesisID)
	s.Equal("aai-montgomery", started.Voice)
	s.silent(conn)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "how are you?", Final: true}))
	s.Equal(clientMessage{Type: clientGenerate, Text: "Hello there, how are you?"}, s.read(conn))
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))

	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	events := s.until(provider, completed)
	s.IsType(tts.AudioChunk{}, events[0])
	complete := events[len(events)-1].(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID)
	s.EqualValues(len("Hello there, how are you?"), complete.Characters)
	s.False(complete.Interrupted)
}

func (s *AssemblyAISocketSuite) TestTextOverTheLimitGoesInSeveralGenerateFrames() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	text := strings.Repeat("a", maxGenerateUnits+10)
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: text, Final: true}))
	first, second := s.read(conn), s.read(conn)
	s.Equal(clientGenerate, first.Type)
	s.Len(first.Text, maxGenerateUnits)
	s.Equal(clientGenerate, second.Type)
	s.Len(second.Text, 10)
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))
}

func (s *AssemblyAISocketSuite) TestEmptyTextIsRefusedAndNothingIsSent() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.ErrorIs(provider.Synthesize(tts.Request{ID: "u1", Text: "  ", Final: true}), ErrNothingToSay)
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestAnUtteranceThatEndsWithNothingSaidIsSettledWithoutAFrame() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: " "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Final: true}))
	complete := s.next(provider).(tts.SynthesisComplete)
	s.Zero(complete.Characters)
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestBargeInCancelsAndDropsTheTailUntilTheServerAnswers() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "A long sentence.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.audio(conn)
	s.IsType(tts.AudioChunk{}, s.next(provider))

	s.Require().NoError(provider.Interrupt())
	s.Equal(clientMessage{Type: clientCancel}, s.read(conn))
	interrupted := s.next(provider).(tts.SynthesisComplete)
	s.Equal("u1", interrupted.SynthesisID)
	s.True(interrupted.Interrupted)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Right after.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))

	// The live server went on with the cancelled request until it said Cancelled.
	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":5760}`)
	s.say(conn, `{"type":"Cancelled","audio_duration_seconds":0.0,"total_input_char_length":16}`)
	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":2,"audio_duration_ms":80}`)

	events := s.until(provider, completed)
	s.Len(events, 2, "only the audio after Cancelled belongs to u2")
	s.Equal("u2", events[0].(tts.AudioChunk).SynthesisID)
	complete := events[1].(tts.SynthesisComplete)
	s.Equal("u2", complete.SynthesisID)
	s.False(complete.Interrupted)
	s.InDelta(80.0, complete.AudioDurationMs, 0.01)
}

func (s *AssemblyAISocketSuite) TestBargeInWithNothingFlushedSendsNoCancel() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Interrupt())
	s.silent(conn)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Half a "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(provider.Interrupt())
	s.True(s.next(provider).(tts.SynthesisComplete).Interrupted)
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestAServerErrorMidUtteranceEndsTheSessionAndSettlesIt() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.audio(conn)
	s.say(conn, `{"type":"Error","error_code":3011,"error":"Audio backlog","error_type":"audio_backlog","retryable":true}`)
	s.Require().NoError(conn.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(3011, "See Error message for details")))

	events := s.until(provider, completed)
	var failures []tts.Error
	for _, event := range events {
		if failure, ok := event.(tts.Error); ok {
			failures = append(failures, failure)
		}
	}
	s.Require().Len(failures, 1, "the close after the Error frame is not reported again")
	s.True(failures[0].Fatal)
	s.Equal("u1", failures[0].SynthesisID)
	s.True(events[len(events)-1].(tts.SynthesisComplete).Interrupted)

	s.Error(provider.Synthesize(tts.Request{ID: "u2", Text: "Again.", Final: true}))
}

func (s *AssemblyAISocketSuite) TestADroppedSocketSettlesWhatWasInFlightAndIsReported() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(conn.conn.UnderlyingConn().Close())

	failure := s.next(provider).(tts.Error)
	s.True(failure.Fatal)
	complete := s.next(provider).(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID)
	s.True(complete.Interrupted)
}

func (s *AssemblyAISocketSuite) TestCloseTerminatesAndWaitsForTheTail() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))

	closed := make(chan error, 1)
	go func() { closed <- provider.Close() }()
	s.Equal(clientMessage{Type: clientTerminate}, s.read(conn))
	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	s.say(conn, `{"type":"Termination","session_duration_seconds":1,"total_input_char_length":6,"audio_duration_seconds":0.08}`)
	_ = conn.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "Session ended"))

	var events []tts.Event
	for event := range provider.Events() {
		events = append(events, event)
	}
	s.Require().NoError(<-closed)
	s.Require().Len(events, 3)
	s.IsType(tts.AudioChunk{}, events[0])
	s.False(events[1].(tts.SynthesisComplete).Interrupted, "the tail was spoken, not cut off")
	s.True(events[2].(tts.Disconnected).Clean)
}

func (s *AssemblyAISocketSuite) TestCloseSettlesWhatTheServerNeverFinished() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{CloseTimeout: 200 * time.Millisecond})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))

	s.Require().NoError(provider.Close())
	var events []tts.Event
	for event := range provider.Events() {
		events = append(events, event)
	}
	s.Require().Len(events, 2)
	s.True(events[0].(tts.SynthesisComplete).Interrupted)
	s.IsType(tts.Disconnected{}, events[1])
}

func (s *AssemblyAISocketSuite) TestAnIdleSessionAboutToExpireIsReplacedBeforeTheNextUtterance() {
	fake := newFakeTTS(s)
	var greetings atomic.Int32
	fake.greeting = func() []byte {
		if greetings.Add(1) == 1 {
			// Well inside the renewal window, so a session busy at expiry is rare.
			return beginFrame(DefaultModel, time.Now().Add(5*time.Minute))
		}
		return beginFrame(DefaultModel, time.Now().Add(time.Hour))
	}
	provider, first := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	second := s.accepted(fake)
	s.Equal(clientMessage{Type: clientGenerate, Text: "Hello."}, s.read(second))
	s.Equal(clientMessage{Type: clientFlush}, s.read(second))

	// The old socket is closed rather than left open beside the new one.
	select {
	case <-first.ended:
	case <-time.After(2 * time.Second):
		s.Fail("the expiring socket was left open")
	}

	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.audio(second)
	s.say(second, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	events := s.until(provider, completed)
	s.False(events[len(events)-1].(tts.SynthesisComplete).Interrupted)
}

func (s *AssemblyAISocketSuite) TestAQuietSessionAboutToExpireIsReplacedWithoutAFailure() {
	fake := newFakeTTS(s)
	var greetings atomic.Int32
	fake.greeting = func() []byte {
		if greetings.Add(1) == 1 {
			return beginFrame(DefaultModel, time.Now().Add(time.Minute))
		}
		return beginFrame(DefaultModel, time.Now().Add(time.Hour))
	}
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)
	provider.keepAliveEvery = 20 * time.Millisecond
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Require().NoError(provider.Start(s.T().Context()))
	s.IsType(tts.Connected{}, s.next(provider))
	first := s.accepted(fake)

	second := s.accepted(fake)
	select {
	case <-first.ended:
	case <-time.After(2 * time.Second):
		s.Fail("the expiring socket was left open")
	}
	s.Equal(clientMessage{Type: clientKeepAlive}, s.read(second), "the new session is kept alive")
	select {
	case event := <-provider.Events():
		s.Failf("unexpected event", "%#v", event)
	default:
	}

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Still here.", Final: true}))
	// Keepalives already on the wire before the utterance are read past.
	frame := s.read(second)
	for frame.Type == clientKeepAlive {
		frame = s.read(second)
	}
	s.Equal(clientMessage{Type: clientGenerate, Text: "Still here."}, frame)
}

func (s *AssemblyAISocketSuite) TestARenewalLeavesABusySocketAlone() {
	fake := newFakeTTS(s)
	// Run after Close: a renewal that went wrong dials on every tick, and the fake's handlers
	// would block on its full channels until the test times out.
	s.T().Cleanup(func() {
		for {
			select {
			case conn := <-fake.conns:
				_ = conn.Close()
			case <-fake.requests:
			case <-time.After(100 * time.Millisecond):
				return
			}
		}
	})
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)
	provider.keepAliveEvery = 20 * time.Millisecond
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Require().NoError(provider.Start(s.T().Context()))
	s.IsType(tts.Connected{}, s.next(provider))
	conn := s.accepted(fake)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	// Keepalives already on the wire before the utterance are read past.
	for s.read(conn).Type != clientFlush {
	}
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	// Within the renewal window, short of retirement, with u1 still waiting for FlushDone.
	s.expireAt(provider, time.Now().Add(time.Minute))

	// The keepalive ticks, and a Final comes, while u1 is in flight: neither renews.
	time.Sleep(100 * time.Millisecond)
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Again.", Final: true}))
	s.Equal(clientMessage{Type: clientGenerate, Text: "Again."}, s.read(conn))
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))
	select {
	case <-fake.conns:
		s.FailNow("a busy socket was renewed")
	case <-time.After(100 * time.Millisecond):
	}

	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	complete := s.until(provider, completed)
	last := complete[len(complete)-1].(tts.SynthesisComplete)
	s.Equal("u1", last.SynthesisID)
	s.False(last.Interrupted, "u1 finishes on the socket it was sent on")
}

func (s *AssemblyAISocketSuite) TestAPartialIsSettledWhenTheSocketFails() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Half a "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	_ = conn.conn.Close()

	events := s.until(provider, completed)
	complete := events[len(events)-1].(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID)
	s.True(complete.Interrupted, "a partial the failed socket can never speak ends interrupted")
}

func (s *AssemblyAISocketSuite) TestAVoiceOtherThanTheSessionsIsRefused() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{VoiceID: "aai-selena"})

	s.Error(provider.Synthesize(tts.Request{ID: "u1", Text: "Hi.", Voice: "aai-arno", Final: true}))
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestSynthesizeBeforeStartFails() {
	provider, err := New(Options{APIKey: "test-key"})
	s.Require().NoError(err)
	s.Error(provider.Synthesize(tts.Request{ID: "u1", Text: "Hi.", Final: true}))
}

func (s *AssemblyAISocketSuite) TestAFailedRenewalKeepsTheSentenceOnTheCurrentSocket() {
	fake := newFakeTTS(s)
	var greetings atomic.Int32
	fake.greeting = func() []byte {
		if greetings.Add(1) == 1 {
			return beginFrame(DefaultModel, time.Now().Add(time.Minute))
		}
		return []byte(`{"type":"Error","error_code":3005,"error":"At capacity","error_type":"at_capacity","retryable":true}`)
	}
	provider, first := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.accepted(fake)
	s.Equal(clientMessage{Type: clientGenerate, Text: "Hello."}, s.read(first),
		"the socket that could not be replaced still takes input until it expires")
	s.Equal(clientMessage{Type: clientFlush}, s.read(first))

	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.audio(first)
	s.say(first, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	events := s.until(provider, completed)
	s.False(events[len(events)-1].(tts.SynthesisComplete).Interrupted)
}

func (s *AssemblyAISocketSuite) TestASessionWithoutAnExpiryIsNotRedialedPerUtterance() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte {
		return []byte(`{"type":"Begin","id":"session","configuration":{"language":"english","sample_rate":24000,` +
			`"encoding":"pcm_s16le","voice_id":"aai-montgomery","model":"` + DefaultModel + `","unknown_params":[]}}`)
	}
	provider, conn := s.started(fake, Options{})

	for _, id := range []string{"u1", "u2"} {
		s.Require().NoError(provider.Synthesize(tts.Request{ID: id, Text: "Hello.", Final: true}))
		s.Equal(clientMessage{Type: clientGenerate, Text: "Hello."}, s.read(conn))
		s.Equal(clientMessage{Type: clientFlush}, s.read(conn))
		s.IsType(tts.SynthesisStarted{}, s.next(provider))
		s.audio(conn)
		s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
		s.until(provider, completed)
	}
	select {
	case <-fake.conns:
		s.Fail("a session without an expiry was dialed again")
	case <-time.After(100 * time.Millisecond):
	}
}

// routineEnd ends the session the way the server does at expires_at, or after a silence.
func (s *AssemblyAISocketSuite) routineEnd(conn *peer, code int, errorType string) {
	s.say(conn, fmt.Sprintf(`{"type":"Error","error_code":%d,"error":"Session ended","error_type":%q,"retryable":true}`, code, errorType))
	s.Require().NoError(conn.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, "See Error message for details")))
}

func (s *AssemblyAISocketSuite) TestAnExpiredSessionIsNotAFailureAndTheNextUtteranceRedials() {
	for _, end := range []struct {
		code      int
		errorType string
	}{{3008, "session_expired"}, {3006, "inactivity_timeout"}} {
		s.Run(end.errorType, func() {
			fake := newFakeTTS(s)
			provider, first := s.started(fake, Options{})

			s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
			s.read(first)
			s.read(first)
			s.IsType(tts.SynthesisStarted{}, s.next(provider))
			s.routineEnd(first, end.code, end.errorType)

			events := s.until(provider, completed)
			for _, event := range events {
				_, failed := event.(tts.Error)
				s.False(failed, "a routine end of session is not a provider failure: %#v", event)
			}
			s.True(events[len(events)-1].(tts.SynthesisComplete).Interrupted, "what was in flight ends interrupted")

			s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Again.", Final: true}))
			second := s.accepted(fake)
			s.Equal(clientMessage{Type: clientGenerate, Text: "Again."}, s.read(second))
			s.Equal(clientMessage{Type: clientFlush}, s.read(second))
			s.IsType(tts.SynthesisStarted{}, s.next(provider))
			s.audio(second)
			s.say(second, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
			events = s.until(provider, completed)
			s.Equal("u2", events[len(events)-1].(tts.SynthesisComplete).SynthesisID)
			s.False(events[len(events)-1].(tts.SynthesisComplete).Interrupted)
		})
	}
}

func (s *AssemblyAISocketSuite) TestARefusedParameterOnTheSameCodeAsInactivityIsStillAFailure() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.routineEnd(conn, 3006, "invalid_message")

	failure := s.next(provider).(tts.Error)
	s.True(failure.Fatal)
	s.Contains(failure.Err.Error(), "3006")
}

func (s *AssemblyAISocketSuite) TestTwoSentencesInFlightEachGetTheirOwnAudio() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "First sentence.", Final: true}))
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Second one.", Final: true}))
	s.Equal(clientMessage{Type: clientGenerate, Text: "First sentence."}, s.read(conn))
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))
	s.Equal(clientMessage{Type: clientGenerate, Text: "Second one."}, s.read(conn))
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))
	s.Equal("u1", s.next(provider).(tts.SynthesisStarted).SynthesisID)
	s.Equal("u2", s.next(provider).(tts.SynthesisStarted).SynthesisID)

	s.say(conn, `{"type":"Audio","audio":"`+pcmBase64(1_920)+`","flush_id":0}`)
	s.say(conn, `{"type":"Audio","audio":"`+pcmBase64(1_920)+`","flush_id":0}`)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":160}`)
	s.say(conn, `{"type":"Audio","audio":"`+pcmBase64(1_920)+`","flush_id":1}`)
	s.say(conn, `{"type":"FlushDone","flush_id":1,"audio_duration_ms":80}`)

	first := s.until(provider, completed)
	s.Require().Len(first, 3)
	s.Equal("u1", first[0].(tts.AudioChunk).SynthesisID)
	s.Equal("u1", first[1].(tts.AudioChunk).SynthesisID)
	s.Equal("u1", first[2].(tts.SynthesisComplete).SynthesisID)
	s.InDelta(160.0, first[2].(tts.SynthesisComplete).AudioDurationMs, 0.01)

	second := s.until(provider, completed)
	s.Require().Len(second, 2)
	s.Equal("u2", second[0].(tts.AudioChunk).SynthesisID)
	complete := second[1].(tts.SynthesisComplete)
	s.Equal("u2", complete.SynthesisID)
	s.False(complete.Interrupted)
	s.EqualValues(len("Second one."), complete.Characters)
}

func (s *AssemblyAISocketSuite) TestACancelLeftUnansweredEndsTheSessionInsteadOfMutingIt() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})
	provider.cancelWait = 100 * time.Millisecond

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "A long sentence.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(provider.Interrupt())
	s.Equal(clientMessage{Type: clientCancel}, s.read(conn))
	s.True(s.next(provider).(tts.SynthesisComplete).Interrupted)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Right after.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))

	// The Cancelled frame never comes. The socket is closed before the failure is reported,
	// so the reader's settling of u2 can come first.
	var failure tts.Error
	var complete tts.SynthesisComplete
	for range 2 {
		switch event := s.next(provider).(type) {
		case tts.Error:
			failure = event
		case tts.SynthesisComplete:
			complete = event
		default:
			s.FailNowf("unexpected event", "%#v", event)
		}
	}
	s.True(failure.Fatal)
	s.Equal("cancel", failure.Context)
	s.Equal("u2", complete.SynthesisID)
	s.True(complete.Interrupted)
	select {
	case event := <-provider.Events():
		s.Failf("the failure was reported twice", "%#v", event)
	case <-time.After(100 * time.Millisecond):
	}
}

func (s *AssemblyAISocketSuite) TestAnAnsweredCancelLeavesTheSessionOpen() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})
	provider.cancelWait = 100 * time.Millisecond

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "A long sentence.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(provider.Interrupt())
	s.Equal(clientMessage{Type: clientCancel}, s.read(conn))
	s.True(s.next(provider).(tts.SynthesisComplete).Interrupted)
	s.say(conn, `{"type":"Cancelled","audio_duration_seconds":0.0,"total_input_char_length":16}`)

	select {
	case event := <-provider.Events():
		s.Failf("unexpected event", "%#v", event)
	case <-time.After(300 * time.Millisecond):
	}
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Still here.", Final: true}))
	s.Equal(clientMessage{Type: clientGenerate, Text: "Still here."}, s.read(conn))
}

// beginWithLimit is a Begin that says how much text the server holds.
func beginWithLimit(limit int) []byte {
	return fmt.Appendf(nil, `{"type":"Begin","id":"session","expires_at":%d,"configuration":{`+
		`"language":"english","sample_rate":24000,"encoding":"pcm_s16le","voice_id":"aai-montgomery",`+
		`"model":%q,"unknown_params":[],"limits":{"text_max_buffer_chars":%d}}}`,
		time.Now().Add(time.Hour).Unix(), DefaultModel, limit)
}

func (s *AssemblyAISocketSuite) TestATextOverWhatTheServerHoldsIsRefusedAndNothingIsSent() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	err := provider.Synthesize(tts.Request{ID: "u1", Text: strings.Repeat("a", defaultTextBuffer+1), Final: true})
	s.Require().ErrorIs(err, ErrRefused)
	s.silent(conn)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: strings.Repeat("a", defaultTextBuffer), Final: true}))
	s.Equal(clientGenerate, s.read(conn).Type)
}

func (s *AssemblyAISocketSuite) TestTheLimitBeginNamesIsTheOneApplied() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte { return beginWithLimit(10) }
	provider, conn := s.started(fake, Options{})

	s.ErrorIs(provider.Synthesize(tts.Request{ID: "u1", Text: "Eleven char", Final: true}), ErrRefused)
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestTheLimitBeginNamedHoldsWhileNoSocketIsOpen() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte { return beginWithLimit(10) }
	provider, first := s.started(fake, Options{})
	s.endRoutinely(provider, first)

	s.ErrorIs(provider.Synthesize(tts.Request{ID: "u1", Text: "Eleven char", Final: true}), ErrRefused)
	select {
	case <-fake.conns:
		s.Fail("a text the next session cannot hold opened one")
	case <-time.After(100 * time.Millisecond):
	}
}

func (s *AssemblyAISocketSuite) TestARefusedTextAfterPartialsSettlesTheUtterance() {
	fake := newFakeTTS(s)
	fake.greeting = func() []byte { return beginWithLimit(10) }
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.ErrorIs(provider.Synthesize(tts.Request{ID: "u1", Text: "there, friend.", Final: true}), ErrRefused)
	complete := s.next(provider).(tts.SynthesisComplete)
	s.True(complete.Interrupted)
	s.Zero(complete.Characters, "nothing was sent")
	s.silent(conn)
}

func (s *AssemblyAISocketSuite) TestTheCharactersCountedAreTheOnesSent() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "  Héllo, "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "wörld.  ", Final: true}))
	s.Equal(clientMessage{Type: clientGenerate, Text: "  Héllo, wörld.  "}, s.read(conn))
	s.Equal(clientMessage{Type: clientFlush}, s.read(conn))

	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	events := s.until(provider, completed)
	// The router bills the characters it handed the voice and warns when the voice counted
	// others, so the count is of the text as given.
	s.EqualValues(len([]rune("  Héllo, wörld.  ")), events[len(events)-1].(tts.SynthesisComplete).Characters)
}

func (s *AssemblyAISocketSuite) TestASessionRefusedAfterARoutineEndIsAProviderFailure() {
	fake := newFakeTTS(s)
	var greetings atomic.Int32
	fake.greeting = func() []byte {
		if greetings.Add(1) == 1 {
			return beginFrame(DefaultModel, time.Now().Add(time.Hour))
		}
		return []byte(`{"type":"Error","error_code":3005,"error":"At capacity","error_type":"at_capacity","retryable":true}`)
	}
	provider, first := s.started(fake, Options{})
	s.routineEnd(first, 3008, "session_expired")
	s.Require().Eventually(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.expired
	}, 2*time.Second, 5*time.Millisecond, "the reader has seen the session end")

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello "}))
	started := s.next(provider).(tts.SynthesisStarted)
	s.Equal("aai-montgomery", started.Voice, "the voice of the session that ended")
	s.Require().Error(provider.Synthesize(tts.Request{ID: "u1", Text: "again.", Final: true}))
	failure := s.next(provider).(tts.Error)
	s.True(failure.Fatal)
	s.Equal("reconnect", failure.Context)
	s.True(s.next(provider).(tts.SynthesisComplete).Interrupted)
}

// endRoutinely ends a session the way the server does at expires_at and waits for the reader
// to have seen it, so the next Final opens a new session.
func (s *AssemblyAISocketSuite) endRoutinely(provider *TTS, conn *peer) {
	s.routineEnd(conn, 3008, "session_expired")
	s.Require().Eventually(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.expired
	}, 2*time.Second, 5*time.Millisecond, "the reader has seen the session end")
}

// stallingTheSecond is a greeting that opens every session but the second, on which it says
// nothing, so that handshake waits until the test speaks for the server.
func stallingTheSecond() func() []byte {
	var greetings atomic.Int32
	return func() []byte {
		if greetings.Add(1) == 2 {
			return nil
		}
		return beginFrame(DefaultModel, time.Now().Add(time.Hour))
	}
}

func (s *AssemblyAISocketSuite) TestAnInterruptDoesNotWaitOnASocketBeingOpened() {
	fake := newFakeTTS(s)
	fake.greeting = stallingTheSecond()
	provider, first := s.started(fake, Options{HandshakeTimeout: 2 * time.Second})
	s.endRoutinely(provider, first)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Half a "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	spoken := make(chan error, 1)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u2", Text: "Hello.", Final: true}) }()
	second := s.accepted(fake)

	interrupted := make(chan error, 1)
	go func() { interrupted <- provider.Interrupt() }()
	select {
	case err := <-interrupted:
		s.Require().NoError(err)
	case <-time.After(500 * time.Millisecond):
		s.FailNow("Interrupt waited on the socket being opened")
	}
	complete := s.next(provider).(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID, "the utterance still gathering is settled at once")
	s.True(complete.Interrupted)

	// The server never opens the session, and the caller is not kept waiting for it.
	select {
	case err := <-spoken:
		s.ErrorIs(err, ErrInterrupted, "the Final waiting for the socket is dropped, not spoken after the barge-in")
	case <-time.After(500 * time.Millisecond):
		s.FailNow("the Final waited on the handshake after the barge-in")
	}
	s.silent(second)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u3", Text: "After.", Final: true}))
	third := s.accepted(fake)
	s.Equal(clientMessage{Type: clientGenerate, Text: "After."}, s.read(third))
}

// expireAt moves the open session's expires_at, which Begin can only name to the second.
func (s *AssemblyAISocketSuite) expireAt(provider *TTS, at time.Time) {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	s.Require().NotNil(provider.current)
	provider.current.expiresAt = at
}

// pastExpiry moves the open session's expires_at into the past.
func (s *AssemblyAISocketSuite) pastExpiry(provider *TTS) {
	s.expireAt(provider, time.Now().Add(-time.Second))
}

// refusingAfterFirst is a greeting that opens the first session and refuses every later one.
func refusingAfterFirst() func() []byte {
	var greetings atomic.Int32
	return func() []byte {
		if greetings.Add(1) == 1 {
			return beginFrame(DefaultModel, time.Now().Add(time.Hour))
		}
		return []byte(`{"type":"Error","error_code":3005,"error":"At capacity","error_type":"at_capacity","retryable":true}`)
	}
}

func (s *AssemblyAISocketSuite) TestTextIsNotSentOnASocketPastItsExpiryAndARefusedReopenIsAFailure() {
	fake := newFakeTTS(s)
	fake.greeting = refusingAfterFirst()
	provider, first := s.started(fake, Options{})
	s.pastExpiry(provider)

	s.Require().Error(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.accepted(fake)
	failure := s.next(provider).(tts.Error)
	s.True(failure.Fatal)
	s.Equal("reconnect", failure.Context)
	s.silent(first)
}

func (s *AssemblyAISocketSuite) TestAFailedRenewalIsNotRetriedOnEverySentence() {
	fake := newFakeTTS(s)
	var greetings atomic.Int32
	fake.greeting = func() []byte {
		if greetings.Add(1) == 1 {
			return beginFrame(DefaultModel, time.Now().Add(time.Minute))
		}
		return []byte(`{"type":"Error","error_code":3005,"error":"At capacity","error_type":"at_capacity","retryable":true}`)
	}
	provider, first := s.started(fake, Options{})

	for i, id := range []string{"u1", "u2", "u3"} {
		s.Require().NoError(provider.Synthesize(tts.Request{ID: id, Text: "Hello.", Final: true}))
		if i == 0 {
			s.accepted(fake)
		}
		s.Equal(clientMessage{Type: clientGenerate, Text: "Hello."}, s.read(first))
		s.Equal(clientMessage{Type: clientFlush}, s.read(first))
		s.IsType(tts.SynthesisStarted{}, s.next(provider))
		// Spoken through, so the socket is idle again and due a renewal when the next comes.
		s.audio(first)
		s.say(first, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
		s.until(provider, completed)
	}
	select {
	case <-fake.conns:
		s.Fail("the renewal was retried within its backoff")
	case <-time.After(100 * time.Millisecond):
	}
	s.EqualValues(2, greetings.Load(), "one renewal was tried")
}

func (s *AssemblyAISocketSuite) TestARefusedReopenIsReportedOnceAndNotRedialedPerSentence() {
	fake := newFakeTTS(s)
	fake.greeting = refusingAfterFirst()
	provider, first := s.started(fake, Options{})
	s.endRoutinely(provider, first)

	s.Require().Error(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.accepted(fake)
	s.Equal("reconnect", s.next(provider).(tts.Error).Context)

	s.Require().Error(provider.Synthesize(tts.Request{ID: "u2", Text: "Again.", Final: true}))
	select {
	case <-fake.conns:
		s.Fail("the refused session was dialed again")
	case event := <-provider.Events():
		s.Failf("the failure was reported again", "%#v", event)
	case <-time.After(100 * time.Millisecond):
	}
}

func (s *AssemblyAISocketSuite) TestNoKeepAliveIsSentWhileTheSessionIsBusy() {
	fake := newFakeTTS(s)
	provider, err := New(Options{APIKey: "test-key", URL: fake.endpoint()})
	s.Require().NoError(err)
	provider.keepAliveEvery = 20 * time.Millisecond
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Require().NoError(provider.Start(s.T().Context()))
	s.IsType(tts.Connected{}, s.next(provider))
	conn := s.accepted(fake)
	s.Equal(clientMessage{Type: clientKeepAlive}, s.read(conn), "an idle session is kept alive")

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	// Keepalives already on the wire before the utterance are read past.
	for {
		frame := s.read(conn)
		if frame.Type == clientFlush {
			break
		}
	}
	s.silent(conn)

	s.audio(conn)
	s.say(conn, `{"type":"FlushDone","flush_id":0,"audio_duration_ms":80}`)
	s.until(provider, completed)
	s.Equal(clientMessage{Type: clientKeepAlive}, s.read(conn), "idle again, it is kept alive again")
}

func (s *AssemblyAISocketSuite) TestACancelThatCouldNotBeSentEndsTheSession() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "A long sentence.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	// The next write fails, and reads go on.
	provider.mu.Lock()
	s.Require().NoError(provider.current.conn.SetWriteDeadline(time.Now().Add(-time.Second)))
	provider.mu.Unlock()

	s.Require().Error(provider.Interrupt())
	// The reader's report and the barge-in's settling of u1 race.
	var failure tts.Error
	var complete tts.SynthesisComplete
	for range 2 {
		switch event := s.next(provider).(type) {
		case tts.Error:
			failure = event
		case tts.SynthesisComplete:
			complete = event
		default:
			s.FailNowf("unexpected event", "%#v", event)
		}
	}
	s.True(complete.Interrupted)
	s.True(failure.Fatal, "a session that never heard the Cancel would drop every frame after it")
	select {
	case <-conn.ended:
	case <-time.After(2 * time.Second):
		s.Fail("the socket was left open")
	}
}

func (s *AssemblyAISocketSuite) TestASessionClosedWith3008AndNoErrorFrameIsARoutineEnd() {
	fake := newFakeTTS(s)
	provider, first := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
	s.read(first)
	s.read(first)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.Require().NoError(first.conn.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(closeSessionExpired, "Session expired")))

	complete := s.next(provider).(tts.SynthesisComplete)
	s.True(complete.Interrupted, "what was in flight ends interrupted, and nothing is reported")

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u2", Text: "Again.", Final: true}))
	second := s.accepted(fake)
	s.Equal(clientMessage{Type: clientGenerate, Text: "Again."}, s.read(second))
}

func (s *AssemblyAISocketSuite) TestCloseDuringAReopenEndsTheDialAndTheFinal() {
	fake := newFakeTTS(s)
	fake.greeting = stallingTheSecond()
	provider, first := s.started(fake, Options{HandshakeTimeout: 5 * time.Second})
	s.endRoutinely(provider, first)

	spoken := make(chan error, 1)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}) }()
	second := s.accepted(fake)

	closed := make(chan error, 1)
	go func() { closed <- provider.Close() }()
	for _, result := range []struct {
		name string
		done chan error
		fail bool
	}{{"Close", closed, false}, {"the Final", spoken, true}} {
		select {
		case err := <-result.done:
			if result.fail {
				s.Error(err, result.name)
			} else {
				s.NoError(err, result.name)
			}
		case <-time.After(time.Second):
			s.FailNow(result.name + " waited on the handshake")
		}
	}
	select {
	case <-second.ended:
	case <-time.After(2 * time.Second):
		s.Fail("the socket being opened was left open")
	}
	for event := range provider.Events() {
		_, failed := event.(tts.Error)
		s.False(failed, "a reopen cut short by Close is not a provider failure: %#v", event)
	}
}

func (s *AssemblyAISocketSuite) TestCloseDuringAReopenSettlesAnAnnouncedUtteranceBeforeItDisconnects() {
	fake := newFakeTTS(s)
	fake.greeting = stallingTheSecond()
	provider, first := s.started(fake, Options{HandshakeTimeout: 5 * time.Second})
	s.endRoutinely(provider, first)

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Half a "}))
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	spoken := make(chan error, 1)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u1", Text: "sentence.", Final: true}) }()
	s.accepted(fake)

	s.Require().NoError(provider.Close())
	var events []tts.Event
	for event := range provider.Events() {
		events = append(events, event)
	}
	s.Require().Len(events, 2, "%#v", events)
	complete := events[0].(tts.SynthesisComplete)
	s.Equal("u1", complete.SynthesisID)
	s.True(complete.Interrupted)
	s.IsType(tts.Disconnected{}, events[1])
	select {
	case err := <-spoken:
		s.Error(err)
	case <-time.After(time.Second):
		s.FailNow("the Final never returned")
	}
}

func (s *AssemblyAISocketSuite) TestAFinalAtTheEndOfASessionGoesOutOnANewSocketAtOnce() {
	for name, at := range map[string]time.Duration{"past expires_at": -time.Second, "a moment before it": 2 * time.Second} {
		s.Run(name, func() {
			fake := newFakeTTS(s)
			provider, first := s.started(fake, Options{})
			s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}))
			s.read(first)
			s.read(first)
			s.IsType(tts.SynthesisStarted{}, s.next(provider))
			s.expireAt(provider, time.Now().Add(at))

			spoken := make(chan error, 1)
			go func() { spoken <- provider.Synthesize(tts.Request{ID: "u2", Text: "Right after.", Final: true}) }()
			select {
			case err := <-spoken:
				s.Require().NoError(err)
			case <-time.After(time.Second):
				s.FailNow("the Final waited on the expiring socket")
			}
			second := s.accepted(fake)
			s.Equal(clientMessage{Type: clientGenerate, Text: "Right after."}, s.read(second))
			s.Equal(clientMessage{Type: clientFlush}, s.read(second))

			complete := s.next(provider).(tts.SynthesisComplete)
			s.Equal("u1", complete.SynthesisID)
			s.True(complete.Interrupted, "what the retired socket was still saying ends interrupted")
			s.Equal("u2", s.next(provider).(tts.SynthesisStarted).SynthesisID, "and nothing is reported as a failure")
			select {
			case <-first.ended:
			case <-time.After(2 * time.Second):
				s.Fail("the retired socket was left open")
			}
		})
	}
}

func (s *AssemblyAISocketSuite) TestAnInterruptDropsAFinalWaitingBehindOneBeingOpened() {
	fake := newFakeTTS(s)
	fake.greeting = stallingTheSecond()
	provider, first := s.started(fake, Options{HandshakeTimeout: 2 * time.Second})
	s.endRoutinely(provider, first)

	spoken := make(chan error, 2)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u1", Text: "First.", Final: true}) }()
	second := s.accepted(fake)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u2", Text: "Second.", Final: true}) }()
	s.Require().Eventually(func() bool { return provider.turnWaiting.Load() == 1 },
		2*time.Second, time.Millisecond, "u2 waits behind u1, which waits for the session to open")

	s.Require().NoError(provider.Interrupt())
	// Whatever the server opens after the barge-in, neither Final is spoken on it. The socket
	// may already be closed, so the write is best effort.
	_ = second.conn.WriteMessage(websocket.TextMessage, beginFrame(DefaultModel, time.Now().Add(time.Hour)))
	for range 2 {
		select {
		case err := <-spoken:
			s.ErrorIs(err, ErrInterrupted)
		case <-time.After(time.Second):
			s.FailNow("a Final was not dropped by the barge-in")
		}
	}
	s.silent(second)
	select {
	case event := <-provider.Events():
		s.Failf("a dropped Final that never started emitted an event", "%#v", event)
	default:
	}

	// The late Begin may have opened the second socket before the cancelled dial gave up, so
	// the next Final goes out on it or on a third.
	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u3", Text: "After.", Final: true}))
	var frame clientMessage
	select {
	case frame = <-second.frames:
	case conn := <-fake.conns:
		s.T().Cleanup(func() { _ = conn.Close() })
		frame = s.read(newPeer(conn))
	case <-time.After(2 * time.Second):
		s.FailNow("the Final after the barge-in was not sent")
	}
	s.Equal(clientMessage{Type: clientGenerate, Text: "After."}, frame)
}

func (s *AssemblyAISocketSuite) TestCloseDuringAReopenEmitsNothingForAnUtteranceThatNeverStarted() {
	fake := newFakeTTS(s)
	fake.greeting = stallingTheSecond()
	provider, first := s.started(fake, Options{HandshakeTimeout: 5 * time.Second})
	s.endRoutinely(provider, first)

	spoken := make(chan error, 1)
	go func() { spoken <- provider.Synthesize(tts.Request{ID: "u1", Text: "Hello.", Final: true}) }()
	s.accepted(fake)

	s.Require().NoError(provider.Close())
	var events []tts.Event
	for event := range provider.Events() {
		events = append(events, event)
	}
	s.Require().Len(events, 1, "%#v", events)
	s.IsType(tts.Disconnected{}, events[0])
	select {
	case err := <-spoken:
		s.Error(err)
	case <-time.After(time.Second):
		s.FailNow("the Final never returned")
	}
}

func (s *AssemblyAISocketSuite) TestABargeInOnASessionTheServerIsEndingIsNotAnError() {
	fake := newFakeTTS(s)
	provider, conn := s.started(fake, Options{})

	s.Require().NoError(provider.Synthesize(tts.Request{ID: "u1", Text: "A long sentence.", Final: true}))
	s.read(conn)
	s.read(conn)
	s.IsType(tts.SynthesisStarted{}, s.next(provider))
	s.say(conn, `{"type":"Error","error_code":3008,"error":"Session expired","error_type":"session_expired","retryable":true}`)
	s.Require().Eventually(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.current != nil && provider.current.routine
	}, 2*time.Second, 5*time.Millisecond, "the reader has seen the session is ending")
	// The Cancel cannot be written.
	provider.mu.Lock()
	s.Require().NoError(provider.current.conn.SetWriteDeadline(time.Now().Add(-time.Second)))
	provider.mu.Unlock()

	s.Require().NoError(provider.Interrupt(), "a session ending routinely has nothing left to cancel")
	s.True(s.next(provider).(tts.SynthesisComplete).Interrupted)
	select {
	case event := <-provider.Events():
		s.Failf("a routine end was reported", "%#v", event)
	case <-time.After(200 * time.Millisecond):
	}
}
