package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openailive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openairealtime"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// heldPlayback models a track whose queued speech cannot play until it is dropped.
type heldPlayback struct {
	*loopbackEdge
	released chan struct{}
	once     sync.Once
}

func (e *heldPlayback) PublishAudio(pcm audio.PcmData) error {
	if err := e.loopbackEdge.PublishAudio(pcm); err != nil {
		return err
	}
	<-e.released
	return nil
}

func (e *heldPlayback) DropSpeech() {
	e.loopbackEdge.DropSpeech()
	e.once.Do(func() { close(e.released) })
}

func (e *heldPlayback) Leave() error {
	e.DropSpeech()
	return e.loopbackEdge.Leave()
}

func (s *AgentSuite) TestNativeInterruptionStopsBlockedPlaybackAndKeepsTheNextReply() {
	edge := &heldPlayback{loopbackEdge: newLoopbackEdge(), released: make(chan struct{})}
	agent, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	seen := collect(agent)
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 8)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(2)
	go agent.receiveSTS(agent.pipe, source, ordered)
	go agent.consumeSTS(agent.pipe, nil, ordered)
	s.T().Cleanup(func() { close(source) })

	pcm := audio.PcmData{Samples: []int16{1, 2, 3}, SampleRate: 24000, Channels: 1}
	source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
	source <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: pcm}
	s.Eventually(func() bool {
		edge.mu.Lock()
		defer edge.mu.Unlock()
		return len(edge.published) == 1
	}, time.Second, time.Millisecond)
	source <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: pcm}
	source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true}
	source <- sts.ResponseStarted{ResponseID: "r2", Generation: 2, At: time.Now()}
	source <- sts.AudioChunk{ResponseID: "r2", Generation: 2, Audio: pcm}
	source <- sts.ResponseComplete{ResponseID: "r2", Generation: 2}

	s.Eventually(func() bool { return countOf[Spoke](seen.seen()) == 1 }, time.Second, time.Millisecond)
	s.Equal(1, countOf[Interrupted](seen.seen()))
	spoke, _ := firstOf[Spoke](seen.seen())
	s.Equal("r2", spoke.TurnID)
	edge.mu.Lock()
	defer edge.mu.Unlock()
	s.Equal([]audio.PcmData{pcm}, edge.published)
}

// A model whose audio outruns a held playback fills the ordered queue; the failure must be
// ErrPlaybackFull so the session ends it as the router's fault, not the model's.
func (s *AgentSuite) TestNativeAudioOutrunningPlaybackFailsAsPlaybackFull() {
	edge := &heldPlayback{loopbackEdge: newLoopbackEdge(), released: make(chan struct{})}
	agent, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	seen := collect(agent)
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 1)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(2)
	go agent.receiveSTS(agent.pipe, source, ordered)
	go agent.consumeSTS(agent.pipe, nil, ordered)

	pcm := audio.PcmData{Samples: []int16{1, 2, 3}, SampleRate: 24000, Channels: 1}
	// consumeSTS holds at most the first chunk, blocked in playback, and the queue one more:
	// the third chunk finds it full whichever way the two goroutines interleave.
	source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
	for range 3 {
		source <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: pcm}
	}

	s.Eventually(func() bool { return countOf[Error](seen.seen()) == 1 }, time.Second, time.Millisecond)
	failure, _ := firstOf[Error](seen.seen())
	s.Equal("sts", failure.Context)
	s.ErrorIs(failure.Err, ErrPlaybackFull)
}

// nativePeer exercises the real OpenAI adapter over a local WebSocket.
type nativePeer struct {
	conn   *websocket.Conn
	frames chan map[string]json.RawMessage
	setup  json.RawMessage
	// next is each connection the agent opens after the first, as it replaces a lost one.
	next chan *websocket.Conn
}

func (s *AgentSuite) joinNativeDelegating() *nativePeer { return s.joinNativeWith(nil) }

// joinNativeWith joins a native agent over the real OpenAI adapter, with configure changing
// its options first when given.
func (s *AgentSuite) joinNativeWith(configure func(*Options)) *nativePeer {
	return s.joinRealtimeWith(openairealtime.OpenAI, configure)
}

// joinRealtimeWith is joinNativeWith on vendor's realtime socket.
func (s *AgentSuite) joinRealtimeWith(vendor openairealtime.Vendor, configure func(*Options)) *nativePeer {
	handshake := func(conn *websocket.Conn, frames chan map[string]json.RawMessage) bool {
		if conn.WriteJSON(map[string]any{"type": "session.created", "session": map[string]any{}}) != nil {
			return false
		}
		var setup map[string]json.RawMessage
		if conn.ReadJSON(&setup) != nil {
			return false
		}
		frames <- setup
		return conn.WriteJSON(map[string]any{"type": "session.updated", "session": map[string]any{}}) == nil
	}
	adapter := func(url string, spec routing.Spec) (sts.STS, error) {
		return openairealtime.New(openairealtime.Options{
			Vendor: vendor, URL: url, APIKey: "test",
			Model: spec.Model, Tools: spec.Tools, Instructions: spec.STS.Instructions, InputTranscript: true,
		})
	}
	target := "openai/gpt-realtime-2"
	if vendor.Provider != openairealtime.OpenAI.Provider {
		target = vendor.Provider + "/" + vendor.Model
	}
	return s.joinNativeOver(handshake, adapter, target, configure)
}

// joinLiveDelegating joins a native agent over the real GPT-Live adapter, whose replies
// settle after replyGap of quiet.
func (s *AgentSuite) joinLiveDelegating(replyGap time.Duration) *nativePeer {
	handshake := func(conn *websocket.Conn, frames chan map[string]json.RawMessage) bool {
		var start map[string]json.RawMessage
		if conn.ReadJSON(&start) != nil {
			return false
		}
		frames <- start
		return conn.WriteJSON(map[string]any{"type": "session.started", "session": map[string]any{"id": "test-live", "model": "gpt-live-1"}}) == nil
	}
	adapter := func(url string, spec routing.Spec) (sts.STS, error) {
		return openailive.New(openailive.Options{
			APIKey: "test-key", URL: url, Model: spec.Model, Tools: spec.Tools,
			Instructions: spec.STS.Instructions, ReplyGap: replyGap, HandshakeTimeout: 5 * time.Second,
		})
	}
	return s.joinNativeOver(handshake, adapter, "openai/gpt-live-1", nil)
}

// joinNativeOver joins a native agent, delegating to a stub subagent, over the adapter that
// connects to a local server greeting each connection with handshake.
func (s *AgentSuite) joinNativeOver(
	handshake func(*websocket.Conn, chan map[string]json.RawMessage) bool,
	adapter func(url string, spec routing.Spec) (sts.STS, error),
	target string,
	configure func(*Options),
) *nativePeer {
	connections := make(chan *websocket.Conn, 4)
	frames := make(chan map[string]json.RawMessage, 32)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if !handshake(conn, frames) {
			return
		}
		connections <- conn
		for {
			var frame map[string]json.RawMessage
			if conn.ReadJSON(&frame) != nil {
				return
			}
			frames <- frame
		}
	}))
	s.T().Cleanup(server.Close)
	s.subagent = newStubLLM()
	registry := llmrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (llmrouter.Provider, error) { return s.subagent, nil })
	reasoner, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	speech := stsrouter.NewRegistry()
	for _, provider := range []string{"openai", "gemini", "xai", "qwen"} {
		speech.Register(provider, func(spec routing.Spec) (sts.STS, error) {
			return adapter("ws"+strings.TrimPrefix(server.URL, "http"), spec)
		}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	}
	router, err := stsrouter.New(stsrouter.Options{Config: config[routing.STS], Registry: speech})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	s.edge = newLoopbackEdge()
	options := Options{
		CustomerID: "acme", Edge: s.edge, STS: router, STSTarget: target,
		LLM: reasoner, SubagentTarget: "stub/stub-model",
		Skills: harness.Skills{Skills: []harness.Skill{{Name: "think", Description: "reason carefully", Instructions: "Solve it", Deadline: time.Minute}}},
	}
	if configure != nil {
		configure(&options)
	}
	s.agent, err = New(options)
	s.Require().NoError(err)
	s.events = collect(s.agent)
	s.T().Cleanup(func() { s.agent.Close() })
	s.Require().NoError(s.agent.Join(s.ctx))
	return &nativePeer{conn: <-connections, frames: frames, next: connections}
}

func (s *AgentSuite) nativeFrame(peer *nativePeer, kind string) map[string]json.RawMessage {
	for {
		select {
		case frame := <-peer.frames:
			if string(frame["type"]) == strconv.Quote(kind) {
				return frame
			}
		case <-time.After(settleFor):
			s.FailNow("missing native frame", kind)
			return nil
		}
	}
}

func (s *AgentSuite) nativeSend(peer *nativePeer, frame string) {
	s.Require().NoError(peer.conn.WriteMessage(websocket.TextMessage, []byte(frame)))
}

func (s *AgentSuite) TestNativeDelegationKeepsTalkingAndDeliversTheResultWhenIdle() {
	peer := s.joinNativeDelegating()
	setup := s.nativeFrame(peer, "session.update")
	s.Contains(string(setup["session"]), "delegate_skill")
	s.Contains(string(setup["session"]), "cancel_skill")
	s.Nil(s.agent.LLM(), "STS must not open a text conversation model")
	turnID, err := s.agent.RespondTo(s.ctx, "My booking is for six people", nil, options.LLM{})
	s.Require().NoError(err)
	s.Empty(turnID, "a native agent names its own turns")
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	ack := s.nativeFrame(peer, "conversation.item.create")
	s.Contains(string(ack["item"]), "task_id")
	s.Contains(string(ack["item"]), "running")
	s.nativeFrame(peer, "response.create")
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)
	request := s.subagent.requests()[0]
	s.Equal("My booking is for six people", harness.WithoutNotes(request.Input)[0].Content)
	s.True(s.agent.delegating())

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"chat"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"chat","delta":"AQACAA=="}`)
	s.Eventually(func() bool { return len(s.edge.heard()) == 1 }, time.Second, time.Millisecond)
	s.True(s.agent.delegating(), "speech must flow while the subagent is still working")
	s.Eventually(func() bool {
		response, ok := firstOf[Responded](s.reported())
		return ok && response.PendingWork
	}, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"conversation.item.input_audio_transcription.completed","transcript":"My booking is for six people"}`)
	s.subagent.writes(request.ID, "The total is 42 dollars.")
	s.subagent.finishes(request.ID)
	s.Eventually(func() bool { return s.agent.harness.Pending() }, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"chat","status":"completed"}}`)
	delivery := s.nativeFrame(peer, "response.create")
	s.Contains(string(delivery["response"]), "The total is 42 dollars.")
	s.False(s.agent.harness.Pending())
	s.Eventually(func() bool { return countOf[TaskSettled](s.reported()) == 1 }, time.Second, time.Millisecond)
	s.Equal(1, countOf[Delegated](s.reported()), "a duplicated tool call must not restart the task")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInATurnAScheduledTaskFiredIsAskedAsScheduled() {
	// A scheduled turn is the customer's spend, and so is the work the model hands over
	// for it, until the caller is next heard.
	peer := s.joinNativeDelegating()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.nativeSend(peer, `{"type":"conversation.item.input_audio_transcription.completed","transcript":"And for eight people?"}`)
	s.Eventually(func() bool { return countOf[Heard](s.reported()) == 1 }, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 2 }, time.Second, time.Millisecond)

	s.Equal([]bool{true, false}, s.subagent.askedScheduled(), "the work the caller's own turn hands over is theirs")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInATypedTurnIsNotAskedAsScheduled() {
	peer := s.joinNativeDelegating()
	_, err := s.agent.RespondTo(s.ctx, "What is my booking total?", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled())
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInATurnTheCallerSpokeIntoBeforeItsTranscriptIsNotAskedAsScheduled() {
	peer := s.joinNativeDelegating()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)

	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled(), "the caller's voice came before the transcript")
}

// heardSpeechStart waits until the agent has taken in the caller's speech starting.
func (s *AgentSuite) heardSpeechStart() {
	s.Eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.nativeListening
	}, time.Second, time.Millisecond)
}

// heldStart holds each tool call as it starts, between its arrival and its run, until let.
type heldStart struct {
	started chan struct{}
	release chan struct{}
	let     func()
}

func newHeldStart() *heldStart {
	held := &heldStart{started: make(chan struct{}, 4), release: make(chan struct{})}
	held.let = sync.OnceFunc(func() { close(held.release) })
	return held
}

func (h *heldStart) hold(ToolStarted) {
	h.started <- struct{}{}
	<-h.release
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAScheduledTurnIsAskedAsScheduledWhenTheCallerCutsInBeforeItRuns() {
	// The barge-in arrives after the model asked for the work and before the work runs: the
	// work is still the scheduled turn's.
	held := newHeldStart()
	s.T().Cleanup(held.let)
	peer := s.joinNativeWith(func(options *Options) { options.OnToolStarted = held.hold })
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	select {
	case <-held.started:
	case <-time.After(settleFor):
		s.FailNow("the tool call never started")
	}
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	held.let()
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "the caller cut in after the model asked")
	s.Eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return len(s.agent.toolScheduled) == 0
	}, time.Second, time.Millisecond, "a finished call's mark is kept")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAScheduledReplyIsAskedAsScheduledWhenTheCallerCutInBeforeTheCall() {
	// The model can finish asking for a tool in the reply the caller cut into: that call is
	// the reply's, and the reply is the scheduled turn's.
	peer := s.joinNativeDelegating()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"cancelled"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 2 }, time.Second, time.Millisecond)

	s.Equal([]bool{true, false}, s.subagent.askedScheduled(), "the reply that answers the caller is theirs")
}

// stoppedSpeaking sends the caller's stop and waits until the agent has taken it in.
func (s *AgentSuite) stoppedSpeaking(peer *nativePeer) {
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_stopped"}`)
	s.Eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return !s.agent.nativeListening
	}, time.Second, time.Millisecond)
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInTheReplyToTheCallersStopIsNotAskedAsScheduledWhenAScheduledTurnLandsFirst() {
	// The server opens a reply for the caller's speech when they stop. A scheduled turn typed
	// in before that reply begins is answered after it, so the reply is the caller's.
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.stoppedSpeaking(peer)
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r0"}}`)
	s.nativeSend(peer, `{"type":"conversation.item.input_audio_transcription.completed","transcript":"And for eight people?"}`)
	s.Eventually(func() bool { return countOf[Heard](s.reported()) == 1 }, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r0","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled(), "the caller's reply is theirs")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAScheduledTurnAfterTheCallerWasAnsweredIsAskedAsScheduled() {
	// Only the first reply after the caller's stop is theirs: a scheduled turn typed in once
	// it began keeps its reply's mark across a barge-in.
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.stoppedSpeaking(peer)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r0"}}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r0","status":"completed"}}`)
	s.Eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, time.Second, time.Millisecond)
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "the caller's answer came before the scheduled turn")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAScheduledTurnOnAReplacedSessionIsAskedAsScheduled() {
	// A session lost after the caller stopped never answers them, and its replacement heard
	// no stop: its first reply to a scheduled turn is the task's.
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.stoppedSpeaking(peer)
	old := s.agent.speech()
	_ = peer.conn.Close()
	var replaced *websocket.Conn
	select {
	case replaced = <-peer.next:
	case <-time.After(settleFor):
		s.FailNow("the lost session was never replaced")
	}
	s.Eventually(func() bool { return !s.agent.switching.Load() && s.agent.speech() != old }, settleFor, time.Millisecond)
	peer.conn = replaced
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "the old session's stop is not the new one's")
}

func (s *AgentSuite) TestWorkGPTLiveHandsOverInAScheduledTurnIsAskedAsScheduledWhenItsCallComesAfterTheCaller() {
	// GPT-Live's backend asks for the work on its own time: here after the reply that handed
	// it over ended and the caller spoke again, in the reply answering them.
	peer := s.joinLiveDelegating(50 * time.Millisecond)
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"session.delegation.created","delegation":{"id":"d1","type":"responses","target":"responses"}}`)
	s.Eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, settleFor, time.Millisecond, "the reply the work was handed over in never ended")
	s.nativeSend(peer, `{"type":"session.input_transcript.delta","delta":"And for eight people?"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"session.output_audio.delta","delta":"6APQBw=="}`)
	s.Eventually(func() bool { return countOf[Responding](s.reported()) == 2 }, settleFor, time.Millisecond, "the caller was never answered")
	s.nativeSend(peer, `{"type":"response.event","delegation_id":"d1","event":{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, settleFor, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "the work is the scheduled turn's")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInTheReplyToTheCallersStopIsNotAskedAsScheduledWhenItsCallComesBeforeTheirWords() {
	// The transcript of what the caller said runs alongside the reply, so a call of the reply
	// answering them can arrive while the scheduled turn typed in before it is the last thing.
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.stoppedSpeaking(peer)
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r0"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r0","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled(), "the caller's reply is theirs")
}

func (s *AgentSuite) TestWorkGPTLiveHandsOverInTheCallersReplyIsNotAskedAsScheduledWhenItsCallComesInAScheduledTurn() {
	// The backend asks for the work after a scheduled turn was typed in, but the work was
	// handed over in the reply answering the caller.
	peer := s.joinLiveDelegating(50 * time.Millisecond)
	s.nativeSend(peer, `{"type":"session.input_transcript.delta","delta":"Price eight seats"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"session.output_audio.delta","delta":"6APQBw=="}`)
	s.nativeSend(peer, `{"type":"session.delegation.created","delegation":{"id":"d0","type":"responses","target":"responses"}}`)
	s.Eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, settleFor, time.Millisecond, "the caller's reply never ended")
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeSend(peer, `{"type":"response.event","delegation_id":"d0","event":{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price eight seats\"}"}}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, settleFor, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled(), "the work is the caller's")
}

// geminiAudio is a server message with a tenth of a second of the model's speech.
func geminiAudio() string {
	return `{"serverContent":{"modelTurn":{"role":"model","parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` +
		base64.StdEncoding.EncodeToString(make([]byte, 4800)) + `"}}]}}}`
}

func (s *AgentSuite) TestWorkGeminiHandsOverInAScheduledTurnIsAskedAsScheduledAfterTheCallerWasHeardDuringAReply() {
	// On Gemini a reply still open takes the caller's stop and none follows for it, so the
	// next reply, a scheduled turn's, is the task's.
	handshake := func(conn *websocket.Conn, frames chan map[string]json.RawMessage) bool {
		var setup map[string]json.RawMessage
		if conn.ReadJSON(&setup) != nil {
			return false
		}
		frames <- setup
		return conn.WriteMessage(websocket.TextMessage, []byte(`{"setupComplete":{}}`)) == nil
	}
	adapter := func(url string, spec routing.Spec) (sts.STS, error) {
		return gemini.New(gemini.Options{APIKey: "test", URL: url, Model: spec.Model, Tools: spec.Tools, Instructions: spec.STS.Instructions})
	}
	peer := s.joinNativeOver(handshake, adapter, "gemini/gemini-3.8-live", nil)
	send := func(frame string) { s.Require().NoError(peer.conn.WriteMessage(websocket.TextMessage, []byte(frame))) }
	send(`{"serverContent":{"inputTranscription":{"text":"What time is my table?"}}}`)
	s.heardSpeechStart()
	send(geminiAudio())
	s.Eventually(func() bool { return countOf[Responding](s.reported()) == 1 }, settleFor, time.Millisecond)
	send(`{"serverContent":{"inputTranscription":{"text":"mhm"}}}`)
	s.heardSpeechStart()
	send(geminiAudio())
	send(`{"serverContent":{"turnComplete":true}}`)
	s.Eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, settleFor, time.Millisecond, "the caller's reply never ended")
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	send(geminiAudio())
	s.Eventually(func() bool { return countOf[Responding](s.reported()) == 2 }, settleFor, time.Millisecond, "the scheduled turn was never answered")
	send(`{"serverContent":{"inputTranscription":{"text":"wait"}}}`)
	s.heardSpeechStart()
	send(`{"toolCall":{"functionCalls":[{"id":"call1","name":"delegate_skill","args":{"skill":"think","prompt":"Work out the booking total"}}]}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, settleFor, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "the work is the scheduled turn's")
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAReplyWithNoIDIsNotAskedAsScheduled() {
	// A call the adapter can tie to no reply is not mistaken for the scheduled turn's.
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled())
}

func (s *AgentSuite) TestWorkANativeModelHandsOverInAReplyWithNoIDIsAskedAsScheduledDuringAScheduledTurn() {
	// A call tied to no reply is not taken for the reply that answered the caller, whose ID
	// is not known either: during a scheduled turn it is the task's.
	peer := s.joinNativeDelegating()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled())
}

// joinNativeReportingScheduledCalls joins a native model offered remind_later, whose runs
// say on the channel returned whether each was asked for in a turn a scheduled task fired.
func (s *AgentSuite) joinNativeReportingScheduledCalls() (*nativePeer, <-chan bool) {
	ran := make(chan bool, 1)
	peer := s.joinNativeWith(func(options *Options) {
		options.Tools = harness.Tools{Tools: []harness.Tool{{Name: "remind_later", Description: "remind the caller later"}}}
		options.ToolRunner = &stubToolRunner{run: func(ctx context.Context, _ llm.ToolCall) ([]llm.ContentPart, error) {
			ran <- ScheduledCall(ctx)
			return llm.TextParts("{}"), nil
		}}
	})
	return peer, ran
}

// ranScheduled is whether the one run on ran was a scheduled task's call.
func (s *AgentSuite) ranScheduled(ran <-chan bool) bool {
	select {
	case scheduled := <-ran:
		return scheduled
	case <-time.After(settleFor):
		s.FailNow("the tool never ran")
		return false
	}
}

func (s *AgentSuite) TestAToolAskedInAScheduledNativeTurnRunsAsTheTasksCall() {
	peer, ran := s.joinNativeReportingScheduledCalls()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"remind_later","arguments":"{}"}`)

	s.True(s.ranScheduled(ran), "the scheduled task's reply asked for it")
}

// The caller cutting in does not make a call the task's reply already asked for theirs.
func (s *AgentSuite) TestAToolTheTasksNativeReplyAsksForAfterTheCallerCutsInIsStillTheTasksCall() {
	peer, ran := s.joinNativeReportingScheduledCalls()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"remind_later","arguments":"{}"}`)

	s.True(s.ranScheduled(ran), "the scheduled task's reply asked for it")
}

func (s *AgentSuite) TestAToolAskedInTheCallersOwnNativeReplyIsNotTheTasksCall() {
	peer, ran := s.joinNativeReportingScheduledCalls()
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"remind_later","arguments":"{}"}`)

	s.False(s.ranScheduled(ran), "the caller asked for it")
}

func (s *AgentSuite) TestAToolsPictureInAScheduledNativeTurnIsLookedAtAsScheduledWhenTheCallerCutsInWhileItRuns() {
	running := make(chan struct{}, 1)
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	s.T().Cleanup(let)
	peer := s.joinNativeWith(func(options *Options) {
		options.Skills.Skills = append(options.Skills.Skills, harness.Skill{Name: "vision", Description: "look at pictures", Instructions: "describe them", Deadline: time.Minute})
		options.Tools = harness.Tools{Tools: []harness.Tool{{Name: "photograph_room", Description: "photograph the room"}}}
		options.ToolRunner = &stubToolRunner{run: func(context.Context, llm.ToolCall) ([]llm.ContentPart, error) {
			running <- struct{}{}
			<-release
			return []llm.ContentPart{{Text: "the room"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}}, nil
		}}
	})
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "what is in the room", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"photograph_room","arguments":"{}"}`)
	select {
	case <-running:
	case <-time.After(settleFor):
		s.FailNow("the tool never ran")
	}
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	let()
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{true}, s.subagent.askedScheduled(), "looking at the tool's picture is the scheduled turn's")
}

func (s *AgentSuite) TestAToolsPictureAskedInTheCallersOwnNativeReplyIsNotLookedAtAsScheduled() {
	// The scheduled turn is over when the caller speaks: a picture tool the model asks for in
	// the reply that answers the caller is the caller's spend, not the scheduled turn's.
	running := make(chan struct{}, 1)
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	s.T().Cleanup(let)
	peer := s.joinNativeWith(func(options *Options) {
		options.Skills.Skills = append(options.Skills.Skills, harness.Skill{Name: "vision", Description: "look at pictures", Instructions: "describe them", Deadline: time.Minute})
		options.Tools = harness.Tools{Tools: []harness.Tool{{Name: "photograph_room", Description: "photograph the room"}}}
		options.ToolRunner = &stubToolRunner{run: func(context.Context, llm.ToolCall) ([]llm.ContentPart, error) {
			running <- struct{}{}
			<-release
			return []llm.ContentPart{{Text: "the room"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}}, nil
		}}
	})
	_, err := s.agent.RespondTo(routing.WithScheduledTurn(s.ctx), "Remind me of my booking", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"photograph_room","arguments":"{}"}`)
	select {
	case <-running:
	case <-time.After(settleFor):
		s.FailNow("the tool never ran")
	}
	let()
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)

	s.Equal([]bool{false}, s.subagent.askedScheduled(), "the caller asked for this picture")
}

func (s *AgentSuite) TestNativeDelegationCancelsWorkWithoutEndingTheCall() {
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeFrame(peer, "conversation.item.create")
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"cancel_skill","arguments":"{\"skill\":\"think\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.Eventually(func() bool { return countOf[TaskCancelled](s.reported()) == 1 }, time.Second, time.Millisecond)
	cancelled, _ := firstOf[TaskCancelled](s.reported())
	s.Equal(harness.ReasonDropped, cancelled.Reason)
	s.False(s.agent.delegating())
	s.False(s.agent.harness.Pending())
	s.Zero(countOf[Left](s.reported()))
}

func (s *AgentSuite) TestANativeCancelOfAnUnknownSkillTellsTheModelWhichSkill() {
	peer := s.joinNativeDelegating()

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"cancel_skill","arguments":"{\"skill\":\"astrology\"}"}`)

	ran := s.awaitToolRan()
	s.Equal(`That did not work: harness: skill "astrology" is not available. Tell the caller, in your own words.`, ran.Result)
}

func (s *AgentSuite) TestNativeDelegationSupersedesOldWorkAndStopsOnClose() {
	peer := s.joinNativeDelegating()
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Price six seats\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeFrame(peer, "conversation.item.create")
	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Actually price eight seats instead\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.Eventually(func() bool { return len(s.subagent.requests()) == 2 && countOf[TaskCancelled](s.reported()) == 1 }, time.Second, time.Millisecond)
	cancelled, _ := firstOf[TaskCancelled](s.reported())
	s.Equal(harness.ReasonSuperseded, cancelled.Reason)
	s.True(s.agent.delegating())
	s.Require().NoError(s.agent.Close())
	s.Eventually(func() bool { return countOf[TaskCancelled](s.reported()) == 2 }, time.Second, time.Millisecond)
	s.False(s.agent.delegating())
	s.Zero(countOf[TaskSettled](s.reported()), "cancelled work must not be delivered as an answer")
}

func (s *AgentSuite) TestANativeCallMadeWhileTheToolsChangeIsRefused() {
	peer, runner := s.joinNativeWithALookup()
	s.agent.mu.Lock()
	s.agent.toolsChanging = true
	s.agent.mu.Unlock()

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"lookup_order","arguments":"{\"order\":\"12\"}"}`)

	ran := s.awaitToolRan()
	s.ErrorContains(ran.Err, "changing")
	s.Empty(runner.asked(), "a call that may be of either set of tools was run")
}

func (s *AgentSuite) TestANativeCallOfAnUnofferedToolWhileTheToolsChangeIsToldToCallAgain() {
	// The tool may be in the set that is coming, so the model is told to call again rather
	// than that the tool is not one of its own.
	peer, _ := s.joinNativeWithALookup()
	s.agent.mu.Lock()
	s.agent.toolsChanging = true
	s.agent.mu.Unlock()

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"refund_order","arguments":"{}"}`)

	s.ErrorContains(s.awaitToolRan().Err, "changing")
}

func (s *AgentSuite) TestANativeCallOfAReplyOpenedWhileTheToolsChangedIsRefusedAfter() {
	peer, runner := s.joinNativeWithALookup()
	s.agent.mu.Lock()
	s.agent.toolsChanging = true
	s.agent.mu.Unlock()
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		_, opened := s.agent.nativeResponses["r1"]
		return opened
	}, "the reply never opened")
	s.agent.mu.Lock()
	s.agent.toolsChanging = false
	s.agent.mu.Unlock()

	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"lookup_order","arguments":"{\"order\":\"12\"}"}`)

	ran := s.awaitToolRan()
	s.ErrorContains(ran.Err, "changing")
	s.Empty(runner.asked(), "a reply that opened while the tools changed may have been offered the old ones")
}

func (s *AgentSuite) TestANativeCallOfAToolTheModelIsNotOfferedIsNotRun() {
	peer, runner := s.joinNativeWithALookup()

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"refund_order","arguments":"{}"}`)

	ran := s.awaitToolRan()
	s.ErrorContains(ran.Err, "not one of your tools")
	s.Empty(runner.asked(), "a tool the model is not offered, and so asks no approval for, was run")
}

func (s *AgentSuite) TestAChangeOfToolsGivesWayWhenTheNativeSessionEndedMidReply() {
	// A session that drops without settling its open reply leaves it generating until
	// recoverNative replaces the session, which waits for the swap a change of tools holds.
	s.joinNativeWithALookup()
	s.agent.mu.Lock()
	s.agent.generating = true
	s.agent.nativeResponses = map[string]bool{"r1": true}
	s.agent.pipe.speechEnded.Store(true)
	s.agent.mu.Unlock()
	defer func() {
		s.agent.mu.Lock()
		s.agent.generating = false
		s.agent.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()

	err := s.agent.SetTools(ctx, harness.Tools{}, func() {})

	s.ErrorIs(err, ErrSpeechEnded, "the change held the swap the session's recovery waits for")
}

// joinNativeWithALookup joins a native agent offered the caller's lookup_order, run by the
// runner returned.
func (s *AgentSuite) joinNativeWithALookup() (*nativePeer, *stubToolRunner) {
	runner := &stubToolRunner{result: "it ships tomorrow"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{{
			Name: "lookup_order", Description: "find an order by its number",
			Parameters: map[string]any{"type": "object"},
		}}}
	})
	s.nativeFrame(peer, "session.update")
	return peer, runner
}

func (s *AgentSuite) TestNativeToolCancellationBeforeExecution() {
	s.joinNativeDelegating()
	requested := harness.ToolRequested{TurnID: "r1", Call: llm.ToolCall{ID: "cancel-before-run", Name: delegateSkill, Arguments: `{"skill":"think","prompt":"Work out the booking total"}`}}
	ctx, cancel := s.agent.prepareTool(requested)
	source := make(chan sts.Event, 1)
	source <- sts.ToolCancel{CallIDs: []string{requested.Call.ID}}
	close(source)
	stopped := newPipeline(s.ctx, true)
	stopped.running.Add(1)
	s.agent.receiveSTS(stopped, source, make(chan sts.Event, 1))
	s.agent.executeTool(ctx, cancel, requested, nil)
	s.Eventually(func() bool { return countOf[ToolRan](s.reported()) == 1 }, time.Second, time.Millisecond)
	result, _ := firstOf[ToolRan](s.reported())
	s.ErrorIs(result.Err, context.Canceled)
	s.False(s.agent.delegating())
	s.Zero(countOf[Delegated](s.reported()))
}

type liveRetryMode struct {
	rejectFrom     int
	withholdAt     int
	dropEvery      bool
	failFirstWrite bool
}

type failedAudioWriteSTS struct{ sts.STS }

func (failedAudioWriteSTS) ProcessAudio(sts.PcmData, sts.Participant) error {
	return errors.New("test audio write failure")
}

type liveRetryFixture struct {
	peers    chan *nativePeer
	attempts atomic.Int32
}

func (s *AgentSuite) joinNative(registry *stsrouter.Registry, opts Options) {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := stsrouter.New(stsrouter.Options{Config: config[routing.STS], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	s.edge = newLoopbackEdge()
	opts.Edge = s.edge
	opts.STS = router
	agent, err := New(opts)
	s.Require().NoError(err)
	s.agent = agent
	s.events = collect(agent)
	s.T().Cleanup(func() { _ = agent.Close() })
	s.Require().NoError(agent.Join(s.ctx))
}

func (s *AgentSuite) newLiveRetryFixture(mode liveRetryMode, tools harness.Tools, runner ToolRunner) *liveRetryFixture {
	fixture := &liveRetryFixture{peers: make(chan *nativePeer, 8)}
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var start struct {
			Session json.RawMessage `json:"session"`
		}
		if conn.ReadJSON(&start) != nil {
			return
		}
		attempt := int(fixture.attempts.Add(1))
		if mode.withholdAt == attempt {
			_, _, _ = conn.ReadMessage()
			return
		}
		if mode.rejectFrom > 0 && attempt >= mode.rejectFrom {
			_ = conn.WriteJSON(map[string]any{"type": "error", "error": map[string]any{"code": "rejected", "message": "setup rejected"}})
			return
		}
		if conn.WriteJSON(map[string]any{"type": "session.started", "session": map[string]any{"id": "test-live", "model": "gpt-live-1"}}) != nil {
			return
		}
		peer := &nativePeer{conn: conn, frames: make(chan map[string]json.RawMessage, 64), setup: start.Session}
		select {
		case fixture.peers <- peer:
		default:
		}
		if mode.dropEvery {
			return
		}
		for {
			var frame map[string]json.RawMessage
			if conn.ReadJSON(&frame) != nil {
				return
			}
			peer.frames <- frame
		}
	}))
	s.T().Cleanup(server.Close)
	registry := stsrouter.NewRegistry()
	registry.Register("openai", func(spec routing.Spec) (sts.STS, error) {
		session, err := openailive.New(openailive.Options{
			APIKey: "test-key", URL: "ws" + strings.TrimPrefix(server.URL, "http"),
			Model: spec.Model, Instructions: spec.STS.Instructions,
			ReplyGap: time.Minute, HandshakeTimeout: 5 * time.Second,
		})
		if err != nil {
			return nil, err
		}
		if mode.failFirstWrite && fixture.attempts.Load() == 0 {
			return failedAudioWriteSTS{STS: session}, nil
		}
		return session, nil
	}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	var ending Ender
	if s.ender != nil {
		ending = s.ender
	}
	s.joinNative(registry, Options{
		CustomerID: "acme", STSTarget: "openai/gpt-live-1",
		Tools: tools, ToolRunner: runner, Ender: ending,
	})
	return fixture
}

func (s *AgentSuite) nextNativePeer(peers <-chan *nativePeer) *nativePeer {
	select {
	case peer := <-peers:
		return peer
	case <-time.After(settleFor):
		s.FailNow("the live session did not connect")
		return nil
	}
}

func (s *AgentSuite) TestLosingTheLiveSocketRecoversTheConversationAndAudio() {
	fixture := s.newLiveRetryFixture(liveRetryMode{}, harness.Tools{}, nil)
	oldPeer := s.nextNativePeer(fixture.peers)
	oldSession := s.agent.speech()
	_, err := s.agent.RespondTo(s.ctx, "The delivery is for 12 Harbor Road", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeSend(oldPeer, `{"type":"session.output_audio.delta","delta":"6APQBw=="}`)
	s.nativeSend(oldPeer, `{"type":"session.output_transcript.delta","delta":"Your order is on its way."}`)
	s.eventuallyWithin(func() bool {
		return len(s.edge.heard()) == 1 && countOf[ResponseDelta](s.events.seen()) == 1
	}, settleFor, time.Millisecond)
	oldReply, _ := firstOf[Responding](s.events.seen())
	s.Equal([]int16{1000, 2000}, s.edge.heard()[0].Samples)
	s.nativeSend(oldPeer, `{"type":"session.input_transcript.delta","delta":"unfinished caller words"}`)
	s.Eventually(func() bool {
		for _, event := range s.events.seen() {
			if heard, ok := event.(Hearing); ok && strings.Contains(heard.Text, "unfinished caller words") {
				return true
			}
		}
		return false
	}, settleFor, time.Millisecond)
	_ = oldPeer.conn.Close()

	newPeer := s.nextNativePeer(fixture.peers)
	s.Equal(int32(2), fixture.attempts.Load())
	s.Eventually(func() bool {
		return !s.agent.switching.Load() && s.agent.speech() != oldSession
	}, settleFor, time.Millisecond)
	var setup struct {
		Instructions string `json:"instructions"`
	}
	s.Require().NoError(json.Unmarshal(newPeer.setup, &setup))
	s.Contains(setup.Instructions, "Caller: The delivery is for 12 Harbor Road")
	s.Contains(setup.Instructions, "You: Your order is on its way.")
	s.Contains(setup.Instructions, "Caller: unfinished caller words")
	s.Empty(s.edge.heard(), "recovery drops queued audio from the old reply")

	pcm := audio.PcmData{Samples: []int16{5, 6, 7}, SampleRate: sts.InputSampleRate, Channels: 1}
	s.edge.inbound <- InboundAudio{Audio: pcm, Participant: stt.Participant{ID: "caller"}}
	frame := s.nativeFrame(newPeer, "session.input_audio.append")
	encoded := strings.Trim(string(frame["audio"]), `"`)
	data, err := base64.StdEncoding.DecodeString(encoded)
	s.Require().NoError(err)
	s.Equal(audio.Resample(pcm, openailive.SampleRate, 1).Bytes(), data)

	before := len(s.events.seen())
	s.nativeSend(newPeer, `{"type":"session.output_audio.delta","delta":"uAugDw=="}`)
	s.eventuallyWithin(func() bool {
		return len(s.edge.heard()) == 1 && countOf[Responding](s.events.seen()[before:]) == 1
	}, settleFor, time.Millisecond)
	newReply, ok := firstOf[Responding](s.events.seen()[before:])
	s.Require().True(ok)
	s.NotEqual(oldReply.TurnID, newReply.TurnID)
	s.Equal([]int16{3000, 4000}, s.edge.heard()[0].Samples)
	s.Zero(countOf[Left](s.events.seen()))
	s.Zero(countOf[Error](s.events.seen()), "a recovered socket loss is not an agent error")
	s.Equal(int32(2), fixture.attempts.Load())
	_ = newPeer.conn.Close()
	thirdPeer := s.nextNativePeer(fixture.peers)
	s.Require().NoError(json.Unmarshal(thirdPeer.setup, &setup))
	s.Equal(1, strings.Count(setup.Instructions, "Caller: unfinished caller words"))
	s.Equal(int32(3), fixture.attempts.Load())
}

func (s *AgentSuite) TestFailedNativeReplacementSetupsExhaustTheCallBudget() {
	fixture := s.newLiveRetryFixture(liveRetryMode{rejectFrom: 2}, harness.Tools{}, nil)
	_ = s.nextNativePeer(fixture.peers).conn.Close()
	select {
	case <-s.events.done:
	case <-time.After(settleFor):
		s.FailNow("the agent did not leave after exhausting native retries")
	}
	events := s.events.seen()
	s.Equal(1, countOf[Left](events))
	s.Equal(1, countOf[Error](events))
	s.Equal(int32(4), fixture.attempts.Load())
}

func (s *AgentSuite) TestRepeatedNativeConnectAndDropUsesTheSameCallBudget() {
	fixture := s.newLiveRetryFixture(liveRetryMode{dropEvery: true}, harness.Tools{}, nil)
	select {
	case <-s.events.done:
	case <-time.After(settleFor):
		s.FailNow("the agent did not leave after repeated native drops")
	}
	s.Equal(int32(4), fixture.attempts.Load())
	s.Len(fixture.peers, 4)
	s.Equal(1, countOf[Left](s.events.seen()))
}

func (s *AgentSuite) TestCleanNativeCloseDoesNotRetry() {
	fixture := s.newLiveRetryFixture(liveRetryMode{}, harness.Tools{}, nil)
	peer := s.nextNativePeer(fixture.peers)
	s.nativeSend(peer, `{"type":"session.closed","reason":"finished"}`)
	select {
	case <-s.events.done:
	case <-time.After(settleFor):
		s.FailNow("the agent did not leave on a clean close")
	}
	s.Equal(int32(1), fixture.attempts.Load())
	s.Equal(1, countOf[Left](s.events.seen()))
}

func (s *AgentSuite) TestNonfatalNativeAPIErrorKeepsTheSession() {
	fixture := s.newLiveRetryFixture(liveRetryMode{}, harness.Tools{}, nil)
	peer := s.nextNativePeer(fixture.peers)
	s.nativeSend(peer, `{"type":"error","error":{"code":"transient","message":"request rejected"}}`)
	s.Eventually(func() bool { return countOf[Error](s.events.seen()) == 1 }, settleFor, time.Millisecond)
	s.nativeSend(peer, `{"type":"session.output_audio.delta","delta":"6APQBw=="}`)
	s.Eventually(func() bool { return len(s.edge.heard()) == 1 }, settleFor, time.Millisecond)
	s.Equal(1, int(fixture.attempts.Load()))
	s.Zero(countOf[Left](s.events.seen()))
}

func (s *AgentSuite) TestANativeWriteFailureRecoversWithoutAReadError() {
	fixture := s.newLiveRetryFixture(liveRetryMode{failFirstWrite: true}, harness.Tools{}, nil)
	_ = s.nextNativePeer(fixture.peers)
	pcm := audio.PcmData{Samples: []int16{5, 6, 7}, SampleRate: sts.InputSampleRate, Channels: 1}
	s.edge.inbound <- InboundAudio{Audio: pcm, Participant: stt.Participant{ID: "caller"}}

	peer := s.nextNativePeer(fixture.peers)
	s.Equal(int32(2), fixture.attempts.Load())
	s.eventuallyWithin(func() bool { return !s.agent.switching.Load() }, settleFor, time.Millisecond)
	s.edge.inbound <- InboundAudio{Audio: pcm, Participant: stt.Participant{ID: "caller"}}
	frame := s.nativeFrame(peer, "session.input_audio.append")
	encoded := strings.Trim(string(frame["audio"]), `"`)
	data, err := base64.StdEncoding.DecodeString(encoded)
	s.Require().NoError(err)
	s.Equal(audio.Resample(pcm, openailive.SampleRate, 1).Bytes(), data)
	s.Equal(int32(2), fixture.attempts.Load())
	s.Zero(countOf[Error](s.events.seen()))
	s.Zero(countOf[Left](s.events.seen()))
	_ = peer.conn.Close()
}

type heldNativeTool struct {
	started chan llm.ToolCall
	release chan struct{}
	runs    atomic.Int32
}

func (r *heldNativeTool) Run(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
	r.runs.Add(1)
	r.started <- call
	select {
	case <-r.release:
		return llm.TextParts("packed and ready"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *AgentSuite) TestNativeRetryWaitsForAndReplaysACompletedTool() {
	tools := harness.Tools{Tools: []harness.Tool{{
		Name: "lookup_order", Description: "find the order",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"order": map[string]any{"type": "string"}}},
	}}}
	runner := &heldNativeTool{started: make(chan llm.ToolCall, 1), release: make(chan struct{})}
	fixture := s.newLiveRetryFixture(liveRetryMode{}, tools, runner)
	oldPeer := s.nextNativePeer(fixture.peers)
	s.nativeSend(oldPeer, `{"type":"response.event","delegation_id":"reply","event":{"type":"response.output_item.done","item":{"type":"function_call","call_id":"old-call","name":"lookup_order","arguments":"{\"order\":\"A42\"}"}}}`)
	select {
	case call := <-runner.started:
		s.Equal("old-call", call.ID)
	case <-time.After(settleFor):
		s.FailNow("the registered tool did not start")
	}
	_ = oldPeer.conn.Close()
	s.Eventually(func() bool { return s.agent.switching.Load() }, settleFor, time.Millisecond)
	select {
	case peer := <-fixture.peers:
		s.Fail("replacement setup completed before the old tool finished", peer)
	case <-time.After(200 * time.Millisecond):
	}
	s.Equal(int32(1), fixture.attempts.Load(), "no replacement setup began while the old tool was running")
	close(runner.release)
	newPeer := s.nextNativePeer(fixture.peers)
	s.Equal(int32(2), fixture.attempts.Load())
	var setup struct {
		Instructions string `json:"instructions"`
	}
	s.Require().NoError(json.Unmarshal(newPeer.setup, &setup))
	s.Contains(setup.Instructions, `Completed tool lookup_order({"order":"A42"}): packed and ready`)
	s.NotContains(setup.Instructions, "old-call")
	s.Equal(int32(1), runner.runs.Load())
	s.Eventually(func() bool { return countOf[ToolRan](s.events.seen()) == 1 }, settleFor, time.Millisecond)
	result, ok := firstOf[ToolRan](s.events.seen())
	s.Require().True(ok)
	s.Equal("packed and ready", result.Result)
	s.Zero(countOf[Error](s.events.seen()))
	s.Zero(countOf[Left](s.events.seen()))
}

func (s *AgentSuite) TestCloseCancelsAWithheldNativeReplacementHandshake() {
	fixture := s.newLiveRetryFixture(liveRetryMode{withholdAt: 2}, harness.Tools{}, nil)
	_ = s.nextNativePeer(fixture.peers).conn.Close()
	s.eventuallyWithin(func() bool { return fixture.attempts.Load() == 2 }, settleFor, time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- s.agent.Close() }()
	select {
	case err := <-done:
		s.NoError(err)
	// Under nativeRetrySetupTimeout (5s, native.go:22): past it the setup times out on its
	// own and Close returns even when it did not cancel the handshake.
	case <-time.After(time.Second):
		s.FailNow("Close did not cancel the withheld native handshake")
	}
	select {
	case <-s.events.done:
	case <-time.After(settleFor):
		s.FailNow("the event stream did not close after Close")
	}
	s.Equal(int32(2), fixture.attempts.Load())
}

func (s *AgentSuite) TestGeminiResumesInsideItsAdapterWithoutLeavingTheCall() {
	peers := make(chan *nativePeer, 3)
	var attempts atomic.Int32
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		attempts.Add(1)
		var start map[string]json.RawMessage
		if conn.ReadJSON(&start) != nil || conn.WriteJSON(map[string]any{"setupComplete": map[string]any{}}) != nil {
			return
		}
		peer := &nativePeer{conn: conn, setup: start["setup"], frames: make(chan map[string]json.RawMessage, 32)}
		peers <- peer
		for {
			var frame map[string]json.RawMessage
			if conn.ReadJSON(&frame) != nil {
				return
			}
			peer.frames <- frame
		}
	}))
	s.T().Cleanup(server.Close)
	registry := stsrouter.NewRegistry()
	registry.Register("gemini", func(spec routing.Spec) (sts.STS, error) {
		return gemini.New(gemini.Options{
			APIKey: "test-key", URL: "ws" + strings.TrimPrefix(server.URL, "http"),
			Model: spec.Model, Instructions: spec.STS.Instructions,
			InputTranscript: true, OutputTranscript: true, HandshakeTimeout: time.Second,
		})
	})
	s.joinNative(registry, Options{
		CustomerID: "acme",
		STSTarget:  "gemini/" + gemini.DefaultModel,
	})
	first := s.nextNativePeer(peers)
	if len(first.setup) == 0 {
		s.FailNow("Gemini setup was missing")
	}
	s.nativeSend(first, `{"sessionResumptionUpdate":{"newHandle":"resume-handle","resumable":true}}`)
	s.Require().NoError(first.conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseGoingAway, "connection dropped"),
		time.Now().Add(time.Second),
	))
	second := s.nextNativePeer(peers)
	var setup struct {
		SessionResumption struct {
			Handle string `json:"handle"`
		} `json:"sessionResumption"`
	}
	s.Require().NoError(json.Unmarshal(second.setup, &setup))
	s.Equal("resume-handle", setup.SessionResumption.Handle)

	s.nativeSend(second, `{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AQACAA=="}}]}}}`)
	s.eventuallyWithin(func() bool { return len(s.edge.heard()) == 1 }, settleFor, time.Millisecond)
	s.Equal([]int16{1, 2}, s.edge.heard()[0].Samples)
	pcm := audio.PcmData{Samples: []int16{11, 12, 13}, SampleRate: sts.InputSampleRate, Channels: 1}
	s.edge.inbound <- InboundAudio{Audio: pcm, Participant: stt.Participant{ID: "caller"}}
	var frame map[string]json.RawMessage
	select {
	case frame = <-second.frames:
	case <-time.After(settleFor):
		s.FailNow("the resumed Gemini session did not receive caller audio")
	}
	var realtime struct {
		Audio struct {
			Data string `json:"data"`
		} `json:"audio"`
	}
	s.Require().NoError(json.Unmarshal(frame["realtimeInput"], &realtime))
	data, err := base64.StdEncoding.DecodeString(realtime.Audio.Data)
	s.Require().NoError(err)
	s.Equal(pcm.Bytes(), data)
	s.Equal(int32(2), attempts.Load(), "the adapter resumed instead of opening a replacement agent session")
	s.Zero(countOf[Left](s.events.seen()))
	s.Zero(countOf[Error](s.events.seen()))
}

// replayNative plays a speech-to-speech provider's events through the agent and returns
// what it reported once every reply has been spoken.
func (s *AgentSuite) replayNative(events ...sts.Event) []Event {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	seen := collect(agent)
	ordered := make(chan sts.Event, len(events))
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(1)
	go agent.consumeSTS(agent.pipe, nil, ordered)
	s.T().Cleanup(func() { close(ordered) })

	replies := 0
	for _, event := range events {
		if _, ok := event.(sts.ResponseComplete); ok {
			replies++
		}
		ordered <- event
	}
	s.eventually(func() bool { return countOf[Spoke](seen.seen()) == replies }, "the replies were never spoken")
	return seen.seen()
}

// turnFor is the measured turn of a reply, if it was measured.
func turnFor(events []Event, reply string) (Turn, bool) {
	for _, event := range events {
		if turn, ok := event.(Turn); ok && turn.TurnID == reply {
			return turn, true
		}
	}
	return Turn{}, false
}

var nativePCM = audio.PcmData{Samples: []int16{1, 2, 3}, SampleRate: 24000, Channels: 1}

// The order openairealtime reports a caller's turn in (TestTheReplyIsTimedFromWhenTheCallerStopped).
func (s *AgentSuite) TestAnOpenAIRealtimeReplyIsTimedFromTheStopBeforeIt() {
	stopped := time.Now().Add(-50 * time.Millisecond)
	events := s.replayNative(
		sts.SpeechStarted{At: stopped.Add(-time.Second)},
		sts.SpeechStopped{At: stopped},
		sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()},
		sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: nativePCM},
		sts.ResponseComplete{ResponseID: "r1", Generation: 1},
	)
	turn, ok := turnFor(events, "r1")
	s.Require().True(ok, "the caller was waiting on this reply")
	s.GreaterOrEqual(turn.RoundtripMs, 50.0)
}

// The order gemini and openailive report a caller's turn in: the transcript settles before
// the stop, and the stop before the reply (TestAReplyWhoseWordsComeFirstStillFollowsTheCallerStopping
// in both packages).
func (s *AgentSuite) TestAGeminiOrOpenAILiveReplyIsTimedFromTheStopBeforeIt() {
	stopped := time.Now().Add(-50 * time.Millisecond)
	events := s.replayNative(
		sts.SpeechStarted{At: stopped.Add(-time.Second)},
		sts.InputTranscript{Mode: stt.ModeDelta, Text: "hello"},
		sts.InputTranscript{Mode: stt.ModeFinal, Text: "hello"},
		sts.SpeechStopped{At: stopped},
		sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()},
		sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: "Hi."},
		sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: nativePCM},
		sts.ResponseComplete{ResponseID: "r1", Generation: 1},
	)
	turn, ok := turnFor(events, "r1")
	s.Require().True(ok, "the caller was waiting on this reply")
	s.GreaterOrEqual(turn.RoundtripMs, 50.0)
}

// A Prompt's reply can be playing when the caller stops. That stop is not what the next
// reply answers, so the next reply is not timed from it.
func (s *AgentSuite) TestAStopHeardDuringANativeReplyIsNotTheNextReplysWait() {
	events := s.replayNative(
		sts.ResponseStarted{ResponseID: "prompted", Generation: 1, At: time.Now()},
		sts.AudioChunk{ResponseID: "prompted", Generation: 1, Audio: nativePCM},
		sts.SpeechStarted{At: time.Now()},
		sts.SpeechStopped{At: time.Now()},
		sts.ResponseComplete{ResponseID: "prompted", Generation: 1},
		sts.ResponseStarted{ResponseID: "next", Generation: 2, At: time.Now()},
		sts.AudioChunk{ResponseID: "next", Generation: 2, Audio: nativePCM},
		sts.ResponseComplete{ResponseID: "next", Generation: 2},
	)
	_, measured := turnFor(events, "next")
	s.False(measured, "nobody was waiting on the next reply")
}

// A session that ends closes the agent once Finish returns, and a reply reported after that
// is dropped, so the turn it answered would be recorded as cancelled. A reader that is behind
// keeps the native reply's Responded waiting to be sent, and Finish waits for it.
func (s *AgentSuite) TestFinishWaitsForAFinishedNativeReplyToBeReported() {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	seen := collect(agent)
	ordered := make(chan sts.Event, 8)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(1)
	go agent.consumeSTS(agent.pipe, nil, ordered)
	ordered <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
	ordered <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: nativePCM}
	s.eventually(func() bool { return countOf[Speaking](seen.seen()) == 1 }, "the reply was never heard")

	// The reader stops, and the queue in front of it fills up.
	seen.mu.Lock()
	held := true
	defer func() {
		if held {
			seen.mu.Unlock()
		}
	}()
	for agent.emitter.SendWithin(Left{At: time.Now()}, 50*time.Millisecond) {
	}
	ordered <- sts.ResponseComplete{ResponseID: "r1", Generation: 1}
	s.eventually(func() bool { return !agent.Busy() }, "the reply never finished")

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	s.Error(agent.Finish(ctx), "the reply is not reported while the reader is behind, so finishing waits")

	seen.mu.Unlock()
	held = false
	s.NoError(agent.Finish(s.ctx))
	close(ordered)
	s.Require().NoError(agent.Close())
	<-seen.done
	s.Equal(1, countOf[Responded](seen.seen()), "the native reply was dropped when the agent closed")
}

func (s *AgentSuite) TestANativeAgentHangsUpAfterTheGoodbyeItSpeaksAfterTheTool() {
	// A speech-to-speech model may call end_call first and only say goodbye once it has the
	// result: ending the call when the tool runs would leave the caller with silence.
	ender := &stubEnder{}
	peer := s.joinNativeWith(func(options *Options) {
		tools, err := harness.DefaultTools()
		s.Require().NoError(err)
		options.Tools = tools
		options.Ender = ender
	})
	setup := s.nativeFrame(peer, "session.update")
	s.Contains(string(setup["session"]), "end_call")
	s.edge.holdSpeech(true)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"end_call","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeFrame(peer, "conversation.item.create")
	s.nativeFrame(peer, "response.create")
	s.never(func() bool { return ender.ends() > 0 }, "the call ended before the goodbye was said")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r2","delta":"AQACAA=="}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.eventually(func() bool {
		return slices.ContainsFunc(s.reported(), func(event Event) bool {
			spoke, ok := event.(Spoke)
			return ok && spoke.TurnID == "r2"
		})
	}, "the goodbye never finished")
	s.never(func() bool { return ender.ends() > 0 }, "the call ended while the goodbye was going out")

	s.edge.holdSpeech(false)
	s.eventually(func() bool { return ender.ends() == 1 }, "the call was never ended")
	s.eventually(s.left, "the agent stayed on a call it ended")
}

func (s *AgentSuite) TestANativeGoodbyeTheCallerTalksOverKeepsTheCall() {
	// A caller who cuts in on the goodbye has something more to say, and hanging up on them
	// mid-sentence is the agent ignoring them.
	ender := &stubEnder{}
	peer := s.joinNativeWith(func(options *Options) {
		tools, err := harness.DefaultTools()
		s.Require().NoError(err)
		options.Tools = tools
		options.Ender = ender
	})
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"end_call","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeFrame(peer, "response.create")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r2","delta":"AQACAA=="}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"cancelled","status_details":{"reason":"turn_detected"}}}`)
	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the goodbye was never cut")

	s.never(func() bool { return ender.ends() > 0 }, "the call ended on a caller still talking")
	s.False(s.left(), "the agent left a caller still talking")
}

func (s *AgentSuite) TestANativeCallerSpeakingOverTheGoodbyesTailKeepsTheCall() {
	// The model reports a reply done well before its last words are heard. A caller who
	// cuts in on that tail has something more to say, as one who cut in earlier has.
	ender := &stubEnder{}
	peer := s.joinNativeWith(func(options *Options) {
		tools, err := harness.DefaultTools()
		s.Require().NoError(err)
		options.Tools = tools
		options.Ender = ender
	})
	s.edge.holdSpeech(true)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"end_call","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	answer := s.nativeFrame(peer, "conversation.item.create")
	s.Contains(string(answer["item"]), "call end_call again", "the model is never told the call can stay open")
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r2","delta":"AQACAA=="}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.eventually(func() bool {
		return slices.ContainsFunc(s.reported(), func(event Event) bool {
			spoke, ok := event.(Spoke)
			return ok && spoke.TurnID == "r2"
		})
	}, "the goodbye never finished")

	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.nativeListening
	}, "the caller was never heard")
	s.edge.holdSpeech(false)

	s.never(func() bool { return ender.ends() > 0 }, "the call ended on a caller still talking")
	s.False(s.left(), "the agent left a caller still talking")
}

func (s *AgentSuite) TestANativeGoodbyeLostToASessionSwapStillEndsTheCall() {
	// A goodbye whose session dropped mid-reply never reports its end. Waiting for it would
	// hold the call open, and billed, which on an outbound call left in a voicemail box is
	// until the box hangs up.
	tools, err := harness.DefaultTools()
	s.Require().NoError(err)
	s.ender = &stubEnder{}
	fixture := s.newLiveRetryFixture(liveRetryMode{}, tools, nil)
	oldPeer := s.nextNativePeer(fixture.peers)
	s.nativeSend(oldPeer, `{"type":"response.event","delegation_id":"reply","event":{"type":"response.output_item.done","item":{"type":"function_call","call_id":"bye-call","name":"end_call","arguments":"{}"}}}`)
	s.Eventually(func() bool { return countOf[ToolRan](s.events.seen()) == 1 }, settleFor, time.Millisecond)
	s.nativeSend(oldPeer, `{"type":"session.output_audio.delta","delta":"6APQBw=="}`)
	s.eventuallyWithin(func() bool { return len(s.edge.heard()) == 1 }, settleFor, time.Millisecond)
	s.never(func() bool { return s.ender.ends() > 0 }, "the call ended before the goodbye was heard")

	_ = oldPeer.conn.Close()

	s.Eventually(func() bool { return s.ender.ends() == 1 }, settleFor, time.Millisecond, "the call was held open for a goodbye that was lost")
	s.Eventually(func() bool { return countOf[Left](s.events.seen()) == 1 }, settleFor, time.Millisecond)
}

// endsTwice has the native model call end_call twice in one reply, and returns the two
// answers it was given.
func (s *AgentSuite) endsTwice(ender *stubEnder) (*nativePeer, []string) {
	peer := s.joinNativeWith(func(options *Options) {
		tools, err := harness.DefaultTools()
		s.Require().NoError(err)
		options.Tools = tools
		options.Ender = ender
	})
	s.edge.holdSpeech(true)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"end_call","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call2","name":"end_call","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	answers := []string{
		string(s.nativeFrame(peer, "conversation.item.create")["item"]),
		string(s.nativeFrame(peer, "conversation.item.create")["item"]),
	}
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r2","delta":"AQACAA=="}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.eventually(func() bool {
		return slices.ContainsFunc(s.reported(), func(event Event) bool {
			spoke, ok := event.(Spoke)
			return ok && spoke.TurnID == "r2"
		})
	}, "the goodbye never finished")
	return peer, answers
}

func (s *AgentSuite) TestASecondNativeEndCallIsToldTheCallIsAlreadyEnding() {
	// Two hang-ups waiting on one goodbye means one of them is not the goodbye the caller's
	// voice cancels, and it ends the call on them later.
	ender := &stubEnder{}
	_, answers := s.endsTwice(ender)

	pending := 0
	for _, answer := range answers {
		if strings.Contains(answer, "already ending") {
			pending++
		}
	}
	s.Equal(1, pending, "exactly one end_call should wait on the goodbye: %v", answers)
	s.edge.holdSpeech(false)
	s.eventually(func() bool { return ender.ends() == 1 }, "the call was never ended")
	s.eventually(s.left, "the agent stayed on a call it ended")
	s.Equal(1, ender.ends())
}

func (s *AgentSuite) TestACallerSpeakingAfterTwoNativeEndCallsKeepsTheCall() {
	ender := &stubEnder{}
	peer, _ := s.endsTwice(ender)

	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.nativeListening
	}, "the caller was never heard")
	s.edge.holdSpeech(false)

	s.never(func() bool { return ender.ends() > 0 }, "the call ended on a caller still talking")
	s.False(s.left(), "the agent left a caller still talking")
}

func (s *AgentSuite) TestNativeSpeechAnchorsLineIDAndKeepsAsyncHeardChronological() {
	peer := s.joinNativeDelegating()

	// Caller starts and stops speaking; model starts AND finishes replying BEFORE OpenAI's
	// async input transcription arrives.
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started","item_id":"item-1"}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_stopped","item_id":"item-1"}`)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio_transcript.delta","response_id":"r1","delta":"Booked!"}`)
	s.nativeSend(peer, `{"type":"response.output_audio_transcript.done","response_id":"r1","transcript":"Booked!"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeSend(peer, `{"type":"conversation.item.input_audio_transcription.completed","item_id":"item-1","transcript":"Book a table for four."}`)

	s.eventually(func() bool { return countOf[Heard](s.reported()) == 1 && countOf[Responded](s.reported()) == 1 }, "async heard and responded never arrived")

	started, ok := firstOf[SpeechStarted](s.reported())
	s.Require().True(ok)
	s.Equal("line-item-1", started.LineID)

	responding, ok := firstOf[Responding](s.reported())
	s.Require().True(ok)
	s.Equal("line-item-1", responding.InReplyTo)
	s.Empty(responding.Prompt, "must not copy a stale prompt before async transcription finishes")

	heard, ok := firstOf[Heard](s.reported())
	s.Require().True(ok)
	s.Equal("line-item-1", heard.LineID)
	s.Equal("Book a table for four.", heard.Text)

	s.agent.mu.Lock()
	history := slices.Clone(s.agent.history)
	s.agent.mu.Unlock()
	s.Require().Len(history, 2)
	s.Equal(llm.User, history[0].Role, "late async user transcript must sit ahead of its assistant reply in history")
	s.Equal(llm.Assistant, history[1].Role)
}

func (s *AgentSuite) TestLateAsyncHeardForPriorTurnDoesNotClobberCurrentTurnAnchor() {
	peer := s.joinNativeDelegating()

	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started","item_id":"item-a"}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_stopped","item_id":"item-a"}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started","item_id":"item-b"}`)
	// Late async final for turn A arrives while turn B is active.
	s.nativeSend(peer, `{"type":"conversation.item.input_audio_transcription.completed","item_id":"item-a","transcript":"Turn A"}`)
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_stopped","item_id":"item-b"}`)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r-b"}}`)

	s.eventually(func() bool { return countOf[Heard](s.reported()) == 1 && countOf[Responding](s.reported()) == 1 }, "turn A heard and turn B responding never arrived")

	responding, ok := firstOf[Responding](s.reported())
	s.Require().True(ok)
	s.Equal("line-item-b", responding.InReplyTo, "late turn A final must not clobber turn B's InReplyTo")
	s.Empty(responding.Prompt, "late turn A final must not leak turn A's text into turn B's Prompt")
}

func (s *AgentSuite) TestANativeWarmTransferWaitsForTheHandoverIntroductionBeforeLeaving() {
	s.onACall()
	peer := s.joinNativeWith(func(options *Options) {
		tools, err := harness.DefaultTools()
		s.Require().NoError(err)
		options.Instructions = "Hand callers who want a person to " + salesNumber + "."
		options.Tools = tools
		options.Telephony = s.line
	})
	s.edge.holdSpeech(true)
	s.speak(stt.Participant{ID: "alice"})

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"transfer","arguments":"{\"to\":\"`+salesNumber+`\",\"summary\":\"`+aliceSummary+`\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.eventually(func() bool { return len(s.line.handedOver()) == 1 }, "nobody was dialled")

	// The human answering triggers the handover introduction prompt.
	s.speak(stt.Participant{ID: "human"})
	promptFrame := s.nativeFrame(peer, "response.create")
	s.Contains(string(promptFrame["response"]), aliceSummary)
	s.never(s.left, "the agent left before the native model started its handover introduction")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r2","delta":"AQACAA=="}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r2","status":"completed"}}`)
	s.eventually(func() bool {
		return slices.ContainsFunc(s.reported(), func(event Event) bool {
			spoke, ok := event.(Spoke)
			return ok && spoke.TurnID == "r2"
		})
	}, "the handover introduction never finished")
	s.never(s.left, "the agent left while the handover introduction was still playing")

	s.edge.holdSpeech(false)
	s.eventually(s.left, "the agent stayed after the handover introduction finished")
}

func (s *AgentSuite) TestANativeEndCallWithNoGoodbyeReplyStillHangsUpAfterGoodbyeWait() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := newLoopbackEdge()
		edge.holdSpeech(true)
		ender := &stubEnder{}
		a, err := New(Options{CustomerID: "acme", Edge: edge, Ender: ender, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
		require.NoError(t, err)
		a.ctx, a.cancel = context.WithCancel(t.Context())
		defer a.Close()

		bye := &goodbye{call: "call1", started: make(chan struct{}), done: make(chan struct{})}
		bye.ctx, bye.cancel = context.WithCancel(a.ctx)
		a.mu.Lock()
		a.nativeAwaiting = true
		a.goodbye = bye
		a.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.hangUpAfter(bye)
		}()

		time.Sleep(goodbyeWait + 100*time.Millisecond)
		synctest.Wait()
		require.Zero(t, ender.ends(), "pre-tool speech still held at the edge must finish before hanging up")

		edge.holdSpeech(false)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		<-done

		require.Equal(t, 1, ender.ends(), "the call never ended after goodbyeWait when the model said nothing more")
		edge.mu.Lock()
		left := edge.left
		edge.mu.Unlock()
		require.True(t, left, "the agent stayed on a call it ended")
	})
}

func (s *AgentSuite) TestASameTurnNativeEndCallStillHangsUpAfterGoodbyeCompletes() {
	// Providers like Gemini Live continue the same turn after end_call without emitting a
	// second ResponseStarted: AudioChunk opens the goodbye and ResponseComplete finishes it.
	synctest.Test(s.T(), func(t *testing.T) {
		edge := newLoopbackEdge()
		ender := &stubEnder{}
		a, err := New(Options{CustomerID: "acme", Edge: edge, Ender: ender, STS: &stsrouter.Router{}, STSTarget: "google/gemini-live"})
		require.NoError(t, err)
		a.ctx, a.cancel = context.WithCancel(t.Context())
		defer a.Close()

		a.replyStarted(sts.ResponseStarted{ResponseID: "r1", Generation: 1})
		bye := &goodbye{call: "call1", started: make(chan struct{}), done: make(chan struct{})}
		bye.ctx, bye.cancel = context.WithCancel(a.ctx)
		a.mu.Lock()
		a.nativeAwaiting = true
		a.goodbye = bye
		a.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.hangUpAfter(bye)
		}()

		a.goodbyeBegan("r1")
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1})
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		<-done

		require.Equal(t, 1, ender.ends(), "same-turn goodbye completion must clear nativeAwaiting and hang up")
		edge.mu.Lock()
		left := edge.left
		edge.mu.Unlock()
		require.True(t, left, "the agent stayed on a call it ended")
	})
}

func (s *AgentSuite) TestANativeEndCallWhoseGoodbyeStallsStillHangsUpAfterGoodbyeLength() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := newLoopbackEdge()
		ender := &stubEnder{}
		a, err := New(Options{CustomerID: "acme", Edge: edge, Ender: ender, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
		require.NoError(t, err)
		a.ctx, a.cancel = context.WithCancel(t.Context())
		defer a.Close()

		bye := &goodbye{call: "call1", started: make(chan struct{}), done: make(chan struct{})}
		bye.ctx, bye.cancel = context.WithCancel(a.ctx)
		a.mu.Lock()
		a.generating = true
		a.utterances = 1
		a.goodbye = bye
		a.mu.Unlock()
		a.goodbyeBegan("r2")

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.hangUpAfter(bye)
		}()

		time.Sleep(goodbyeLength / 2)
		synctest.Wait()
		require.Zero(t, ender.ends(), "the call ended before goodbyeLength elapsed")

		time.Sleep(goodbyeLength/2 + 100*time.Millisecond)
		synctest.Wait()
		<-done

		require.Equal(t, 1, ender.ends(), "the call never ended after goodbyeLength when the goodbye stalled")
		edge.mu.Lock()
		left := edge.left
		edge.mu.Unlock()
		require.True(t, left, "the agent stayed on a call it ended")
	})
}

func (s *AgentSuite) TestFollowNativeInterruptedBeforeResponseStartedDoesNotWedgeGenerating() {
	peer := s.joinNativeDelegating()

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"find total\"}"}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.nativeFrame(peer, "conversation.item.create")
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"ack"}}`)
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"ack","status":"completed"}}`)

	s.Eventually(func() bool { return len(s.subagent.requests()) == 1 }, time.Second, time.Millisecond)
	request := s.subagent.requests()[0]
	s.subagent.writes(request.ID, "The total is 42 dollars.")
	s.subagent.finishes(request.ID)

	// Wait for followNative to prompt the model with the background update.
	followFrame := s.nativeFrame(peer, "response.create")
	s.Contains(string(followFrame["response"]), "The total is 42 dollars.")

	// Caller starts talking before the provider opens a response for the follow-up.
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.nativeListening && !s.agent.nativeAwaiting && !s.agent.generating
	}, "caller SpeechStarted before ResponseStarted must clear awaiting state without wedging generating")
	s.False(s.agent.Busy())
}

// unmarkedPlayout records PublishAudioMarked without ever pulling a frame, modelling an
// edge whose track has not yet played the queued reply when an interruption arrives.
type unmarkedPlayout struct {
	*loopbackEdge
	pullAt time.Time
}

func (e *unmarkedPlayout) PublishAudioMarked(pcm audio.PcmData, marks PlayoutMarks) error {
	if err := e.loopbackEdge.PublishAudio(pcm); err != nil {
		return err
	}
	if marks != nil {
		marks.FirstFrameQueued(time.Now())
		if !e.pullAt.IsZero() {
			marks.FirstAudiblePulled(e.pullAt)
		}
	}
	return nil
}

// playingPlayout acts like the real speaker with a chunk longer than its queue. The track plays
// the chunk while the publish waits for room, and the publish returns when the speech is dropped.
type playingPlayout struct {
	*loopbackEdge
	dropped chan struct{}
	once    sync.Once
}

func (e *playingPlayout) PublishAudioMarked(pcm audio.PcmData, marks PlayoutMarks) error {
	if err := e.loopbackEdge.PublishAudio(pcm); err != nil {
		return err
	}
	if marks != nil {
		marks.FirstFrameQueued(time.Now())
		marks.FirstAudiblePulled(time.Now())
	}
	<-e.dropped
	return nil
}

func (e *playingPlayout) DropSpeech() {
	e.loopbackEdge.DropSpeech()
	e.once.Do(func() { close(e.dropped) })
}

func (e *playingPlayout) Leave() error {
	e.DropSpeech()
	return e.loopbackEdge.Leave()
}

// gatedPlayingPlayout is playingPlayout behind the real speaker's gate, which drops a chunk
// whose turn was abandoned before it was queued.
type gatedPlayingPlayout struct {
	*playingPlayout
}

func (e gatedPlayingPlayout) PublishAudioGated(pcm audio.PcmData, marks PlayoutMarks, abandoned func() bool) error {
	if abandoned != nil && abandoned() {
		return nil
	}
	return e.PublishAudioMarked(pcm, marks)
}

func (s *AgentSuite) TestANativeReplyCutWhileItsChunkPlaysKeepsWhatWasHeardInHistory() {
	s.onFakeClock(func() {
		played := &playingPlayout{loopbackEdge: newLoopbackEdge(), dropped: make(chan struct{})}
		s.cutOneSecondIntoAFourSecondChunk(played, played)
	})
}

// This is the path of the Stream speaker: its gate lets the chunk through, and then the publish
// waits for room.
func (s *AgentSuite) TestANativeReplyCutWhileItsGatedChunkPlaysKeepsWhatWasHeardInHistory() {
	s.onFakeClock(func() {
		played := &playingPlayout{loopbackEdge: newLoopbackEdge(), dropped: make(chan struct{})}
		s.cutOneSecondIntoAFourSecondChunk(gatedPlayingPlayout{played}, played)
	})
}

// cutOneSecondIntoAFourSecondChunk has the caller cut in one second into a four-second chunk,
// while the publish of that chunk still waits, and checks that history keeps the first quarter
// of the reply.
func (s *AgentSuite) cutOneSecondIntoAFourSecondChunk(edge Edge, played *playingPlayout) {
	a, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	a.ctx, a.cancel = context.WithCancel(s.T().Context())
	defer a.Close()
	source, p := runNative(a)

	source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
	source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: "One two three four five six seven eight nine ten"}
	source <- replySilence(4 * time.Second)
	s.eventually(func() bool { return len(played.heard()) == 1 }, "the chunk never reached the edge")
	time.Sleep(time.Second)
	source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
	close(source)
	p.running.Wait()

	s.Equal([]llm.Message{{Role: llm.Assistant, Content: "One two"}}, a.History())
}

// replySilence is d of silence from the model in reply r1, at the 24 kHz its audio comes in.
func replySilence(d time.Duration) sts.AudioChunk {
	return sts.AudioChunk{ResponseID: "r1", Audio: audio.PcmData{Samples: make([]int16, int(d/time.Millisecond)*24), SampleRate: 24_000, Channels: 1}}
}

// runNative starts the two loops a native session runs, and returns the channel the model's
// events go into. Closing it and waiting on the pipeline ends both loops.
func runNative(a *Agent) (chan<- sts.Event, *pipeline) {
	p := &pipeline{}
	p.ctx, p.cancel = context.WithCancel(a.ctx)
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 8)
	p.running.Add(2)
	go a.receiveSTS(p, source, ordered)
	go a.consumeSTS(p, nil, ordered)
	return source, p
}

// skippingPlayout gates like the real speaker: it drops a chunk whose turn was abandoned when
// the gate checks, and queues nothing. cutIn runs just before that check, as a caller who cuts
// in while the chunk is on its way. A set refuse fails the chunk before the gate, as the speaker
// does with audio it cannot play.
type skippingPlayout struct {
	*loopbackEdge
	cutIn  func()
	refuse error
}

func (e *skippingPlayout) PublishAudioMarked(pcm audio.PcmData, marks PlayoutMarks) error {
	return e.PublishAudioGated(pcm, marks, nil)
}

func (e *skippingPlayout) PublishAudioGated(pcm audio.PcmData, marks PlayoutMarks, abandoned func() bool) error {
	if e.cutIn != nil {
		e.cutIn()
	}
	if e.refuse != nil {
		return e.refuse
	}
	if abandoned != nil && abandoned() {
		return nil
	}
	if err := e.loopbackEdge.PublishAudio(pcm); err != nil {
		return err
	}
	if marks != nil {
		marks.FirstFrameQueued(time.Now())
		marks.FirstAudiblePulled(time.Now())
	}
	return nil
}

var errEncoderRefused = errors.New("the encoder refused the chunk")

// thirdOfTheLateReply is what history keeps of lateNativeReply's twelve words when only its
// first second of three was heard.
const thirdOfTheLateReply = "One two three four"

// The model's late audio reaches the gate just after the caller cut in, and the gate drops it.
// One second of three was heard, so history keeps a third of the words.
func (s *AgentSuite) TestANativeChunkTheGateDropsAfterACutIsNotCountedAsHeard() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn = a.Interrupt
		publishTheLateChunkAndCut(a)

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: thirdOfTheLateReply}}, a.History())
	})
}

func (s *AgentSuite) TestANativeChunkTheEdgeRefusesAfterACutIsNotCountedAsHeard() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn, edge.refuse = a.Interrupt, errEncoderRefused
		publishTheLateChunkAndCut(a)

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: thirdOfTheLateReply}}, a.History())
	})
}

// With no cut, a chunk the edge refuses still counts as published, so a cut after all three
// seconds could have played keeps the whole reply.
func (s *AgentSuite) TestANativeChunkTheEdgeRefusesWithNoCutStillCountsAsPublished() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, said := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.refuse = errEncoderRefused
		a.replyAudio(replySilence(2 * time.Second))
		a.Interrupt()
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 3000})

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: said}}, a.History())
	})
}

// cuttingEdge is an edge with no gate, on which the caller cuts in while a chunk is being
// published, so the chunk is queued after the cut.
type cuttingEdge struct {
	*loopbackEdge
	cutIn func()
}

func (e *cuttingEdge) PublishAudio(pcm audio.PcmData) error {
	if e.cutIn != nil {
		e.cutIn()
	}
	return e.loopbackEdge.PublishAudio(pcm)
}

func (s *AgentSuite) TestANativeChunkQueuedAfterACutIsDroppedBeforeItIsHeard() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn = a.Interrupt
		a.replyAudio(replySilence(2 * time.Second))

		s.Empty(edge.heard(), "a chunk queued after the cut must not stay in the edge's queue")
	})
}

// The cut instant the agent recorded is before this chunk was queued, so none of the chunk could
// have played before it. What was heard of the first second is still kept: two words of twelve.
func (s *AgentSuite) TestANativeChunkQueuedAfterTheRecordedCutInstantAddsNothingToWhatWasHeard() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		firstPlayed := time.Now().Add(-3 * time.Second)
		edge.cutIn = func() {
			a.mu.Lock()
			a.heard["r1"].cutAt = firstPlayed.Add(500 * time.Millisecond)
			a.mu.Unlock()
			a.Interrupt()
		}
		publishTheLateChunkAndCut(a)

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: "One two"}}, a.History())
	})
}

// shortReply is a reply whose audio is one chunk.
const shortReply = "Your table is booked for eight"

// The cut instant the agent recorded is before the reply's first chunk was queued, so none of
// it could have played and history keeps nothing.
func (s *AgentSuite) TestANativeFirstChunkQueuedAfterTheRecordedCutInstantLeavesNoHistory() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a := startNativeReply(s.T(), edge, shortReply)
		defer a.Close()

		edge.cutIn = func() {
			a.mu.Lock()
			a.heard["r1"].cutAt = time.Now().Add(-500 * time.Millisecond)
			a.mu.Unlock()
			a.Interrupt()
		}
		a.replyAudio(replySilence(2 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 2000})

		s.Empty(a.History())
	})
}

// The first chunk of a cut reply is still counted as heard from its queuing, but the caller cut
// the reply before that, so the agent never reports it as being spoken.
func (s *AgentSuite) TestANativeFirstChunkCutDuringItsPublishIsNotAnnouncedAsSpeaking() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a := startNativeReply(s.T(), edge, shortReply)
		defer a.Close()
		events := collect(a)
		edge.cutIn = func() {
			time.Sleep(time.Second)
			a.Interrupt()
		}
		a.replyAudio(replySilence(2 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 2000})
		time.Sleep(time.Second)

		s.Zero(countOf[Speaking](events.seen()))
	})
}

// Audio for a reply the agent has no record of is dropped from the edge when the caller cuts in
// during its publish, as any other cut chunk is.
func (s *AgentSuite) TestANativeChunkOfAnUnknownReplyCutDuringItsPublishIsDropped() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a := startNativeReply(s.T(), edge, shortReply)
		defer a.Close()

		unknown := "r2"
		edge.cutIn = func() {
			a.mu.Lock()
			a.markAbandonedLocked(unknown)
			a.mu.Unlock()
		}
		a.replyAudio(sts.AudioChunk{ResponseID: unknown, Audio: replySilence(2 * time.Second).Audio})

		s.Empty(edge.heard())
	})
}

// cuttingMarkedEdge is an edge with marks on which the caller cuts in while the first chunk is
// being published, before its track took any of it.
type cuttingMarkedEdge struct {
	*unmarkedPlayout
	cutIn func()
}

func (e *cuttingMarkedEdge) PublishAudioMarked(pcm audio.PcmData, marks PlayoutMarks) error {
	if e.cutIn != nil {
		e.cutIn()
	}
	return e.unmarkedPlayout.PublishAudioMarked(pcm, marks)
}

// An edge with marks says when its track takes the first chunk, so the agent does not count it
// as heard from its queuing: a cut 1 s into the publish, before the track said so, keeps nothing.
func (s *AgentSuite) TestANativeFirstChunkCutBeforeAnEdgeWithMarksPlayedItLeavesNoHistory() {
	s.onFakeClock(func() {
		edge := &cuttingMarkedEdge{unmarkedPlayout: &unmarkedPlayout{loopbackEdge: newLoopbackEdge()}}
		a := startNativeReply(s.T(), edge, shortReply)
		defer a.Close()

		edge.cutIn = func() {
			time.Sleep(time.Second)
			a.Interrupt()
		}
		a.replyAudio(replySilence(2 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 2000})

		s.Empty(a.History())
	})
}

// A chunk whose publish to an edge with marks took a second, with no cut during it, is not
// counted as heard from its queuing either: a cut right after the publish, before the track said
// it took the chunk, keeps nothing.
func (s *AgentSuite) TestANativeFirstChunkAnEdgeWithMarksTookLongToTakeIsNotCountedAsHeardFromItsQueuing() {
	s.onFakeClock(func() {
		edge := &cuttingMarkedEdge{unmarkedPlayout: &unmarkedPlayout{loopbackEdge: newLoopbackEdge()}}
		a := startNativeReply(s.T(), edge, shortReply)
		defer a.Close()

		edge.cutIn = func() { time.Sleep(time.Second) }
		a.replyAudio(replySilence(2 * time.Second))
		a.Interrupt()
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 2000})

		s.Empty(a.History())
	})
}

// The chunk waits half a second on its way to the gate and the caller cuts in during that
// wait. The gate drops it, so none of it counts as heard, however long it waited.
func (s *AgentSuite) TestANativeChunkTheGateDropsAfterACutDuringItsWaitIsNotCountedAsHeard() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn = func() {
			time.Sleep(500 * time.Millisecond)
			a.Interrupt()
		}
		publishTheLateChunkAndCut(a)

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: thirdOfTheLateReply}}, a.History())
	})
}

// The edge fails the chunk after the caller cut in during its wait, so none of it counts.
func (s *AgentSuite) TestANativeChunkTheEdgeRefusesAfterACutDuringItsWaitIsNotCountedAsHeard() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, _ := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.refuse = errEncoderRefused
		edge.cutIn = func() {
			time.Sleep(500 * time.Millisecond)
			a.Interrupt()
		}
		publishTheLateChunkAndCut(a)

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: thirdOfTheLateReply}}, a.History())
	})
}

// A publish that takes four seconds for a two-second chunk, cut at the four-second mark, counts
// the two seconds of the chunk and no more. Of six seconds, three were published, so half the
// words are kept.
func (s *AgentSuite) TestANativeChunkCutAfterItsOwnLengthCountsNoMoreThanItsLength() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a, said := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn = func() {
			time.Sleep(4 * time.Second)
			a.Interrupt()
		}
		a.replyAudio(replySilence(2 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 6000})

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: strings.Join(strings.Fields(said)[:6], " ")}}, a.History())
	})
}

// A turn abandoned with no cut instant recorded for it counts the chunk up to the moment the
// publish returned.
func (s *AgentSuite) TestANativeChunkOfATurnAbandonedWithNoRecordedCutCountsUpToTheReturn() {
	s.onFakeClock(func() {
		edge := &cuttingEdge{loopbackEdge: newLoopbackEdge()}
		a, said := startLateNativeReply(s.T(), edge)
		defer a.Close()

		edge.cutIn = func() {
			time.Sleep(time.Second)
			a.mu.Lock()
			a.markAbandonedLocked("r1")
			a.mu.Unlock()
		}
		a.replyAudio(replySilence(2 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000})

		s.Equal([]llm.Message{{Role: llm.Assistant, Content: strings.Join(strings.Fields(said)[:6], " ")}}, a.History())
	})
}

// Audio for a reply the agent has no record of (no replyStarted) still reaches the edge, and it
// adds nothing to history. The publish runs on its own goroutine, which hands a panic to the test,
// so the test fails at once. The 5 s deadline covers only a publish that never returns.
func (s *AgentSuite) TestANativeChunkOfAReplyTheAgentHasNoRecordOfIsPublishedAndLeavesNoHistory() {
	edge := newLoopbackEdge()
	a, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	a.ctx, a.cancel = context.WithCancel(s.ctx)

	published := make(chan any, 1)
	go func() {
		defer func() { published <- recover() }()
		a.replyAudio(replySilence(20 * time.Millisecond))
	}()
	select {
	case panicked := <-published:
		s.Require().Nil(panicked, "audio for an unknown reply must not panic")
	case <-time.After(5 * time.Second):
		s.Require().Fail("the chunk was not published within the deadline")
	}
	defer a.Close()

	s.Require().Len(edge.heard(), 1)
	s.InDelta(20, edge.heard()[0].DurationMs(), 0.5)
	s.Empty(a.History())
}

// startLateNativeReply starts a reply of twelve words on edge, whose first second of audio the
// track plays in full. The model's next audio is three seconds late, so the track runs dry.
func startLateNativeReply(t *testing.T, edge Edge) (*Agent, string) {
	said := "One two three four five six seven eight nine ten eleven twelve"
	a := startNativeReply(t, edge, said)
	a.replyAudio(replySilence(time.Second))
	time.Sleep(3 * time.Second)
	return a, said
}

// startNativeReply starts a native reply of said on edge, with no audio yet.
func startNativeReply(t *testing.T, edge Edge, said string) *Agent {
	a, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	require.NoError(t, err)
	a.ctx, a.cancel = context.WithCancel(t.Context())
	a.replyStarted(sts.ResponseStarted{ResponseID: "r1", Generation: 1})
	a.saidNative(sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said})
	return a
}

// publishTheLateChunkAndCut publishes the late two seconds of startLateNativeReply's reply, then
// settles the reply as cut by the caller.
func publishTheLateChunkAndCut(a *Agent) {
	a.replyAudio(replySilence(2 * time.Second))
	a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 3000})
}

// The cut comes two seconds after the publish, so the test fails if the agent counts audio as
// heard the moment it is published.
func (s *AgentSuite) TestAnInterruptedNativeReplyUnheardIsOmittedFromHistory() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := &unmarkedPlayout{loopbackEdge: newLoopbackEdge()}
		a := startNativeReply(t, edge, "First sentence heard. Second sentence never heard.")
		defer a.Close()

		a.replyAudio(replySilence(2 * time.Second))
		time.Sleep(2 * time.Second)
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 2000})

		require.Empty(t, a.History(), "an interrupted native reply whose audio was never played must not be written to history")
	})
}

func (s *AgentSuite) TestAnInterruptedNativeReplyWithNoAudioIsOmittedFromHistory() {
	edge := &unmarkedPlayout{loopbackEdge: newLoopbackEdge()}
	a, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	a.ctx, a.cancel = context.WithCancel(s.ctx)
	defer a.Close()

	a.replyStarted(sts.ResponseStarted{ResponseID: "r1", Generation: 1})
	a.saidNative(sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: "Transcript emitted before any audio."})
	a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 0})

	s.Empty(a.History(), "an interrupted native reply with zero audio duration must not be written to history")
}

func (s *AgentSuite) TestAnInterruptedNativeReplyPartiallyHeardIsTruncatedInHistory() {
	s.onFakeClock(func() {
		edge := &unmarkedPlayout{loopbackEdge: newLoopbackEdge(), pullAt: time.Now().Add(-1000 * time.Millisecond)}
		a, err := New(Options{CustomerID: "acme", Edge: edge, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
		s.Require().NoError(err)
		a.ctx, a.cancel = context.WithCancel(s.T().Context())
		defer a.Close()
		seen := collect(a)
		source, p := runNative(a)

		full := "One two three four five six seven eight nine ten"
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: full}
		source <- replySilence(4 * time.Second)
		// The chunk counts as published only once replyAudio has noted it, after the edge took
		// it. A cut before then would find a chunk that has not been queued for any time.
		s.eventually(func() bool {
			if len(edge.heard()) != 1 {
				return false
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.heard["r1"] != nil && a.heard["r1"].publishedUs.Load() > 0
		}, "audio chunk was never counted as published")

		// Deliver Interrupted completion through receiveSTS so receiveSTS records cutAt.
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
		s.eventually(func() bool { return countOf[Responded](seen.seen()) == 1 }, "interrupted response never settled")

		close(source)
		p.running.Wait()

		history := a.History()
		s.Require().Len(history, 1)
		s.Equal(llm.Assistant, history[0].Role)
		s.True(strings.HasPrefix(history[0].Content, "One two"), "got %q", history[0].Content)
		s.NotContains(history[0].Content, "nine ten", "unheard tail must not stay in history")
	})
}

// startNativeWithStubSTS wires an Agent to a real stsrouter.Session backed by a stubSTS so
// tests can verify the exact heard_ms sent to model.Interrupt alongside Interrupted events.
func (s *AgentSuite) startNativeWithStubSTS(edge Edge) (*Agent, *stubSTS, *collector) {
	cfg, err := routing.DefaultConfig()
	s.Require().NoError(err)
	model := newStubSTS("")
	registry := stsrouter.NewRegistry()
	registry.Register("openai", func(routing.Spec) (sts.STS, error) { return model, nil },
		routing.OverrideBaseURL, routing.OverrideAPIKey)
	router, err := stsrouter.New(stsrouter.Options{Config: cfg[routing.STS], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	a, err := New(Options{CustomerID: "acme", Edge: edge, STS: router, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	a.ctx, a.cancel = context.WithCancel(s.T().Context())
	sess, err := router.Start(a.ctx, stsrouter.Request{CustomerID: "acme", Target: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	a.mu.Lock()
	a.sts = sess
	a.mu.Unlock()
	events := collect(a)
	return a, model, events
}

// A provider-side cut during a long chunk on a marked edge must report the heard part of that
// chunk in Interrupted.HeardMs, matching what history keeps.
func (s *AgentSuite) TestANativeReplyCutWhileItsChunkPlaysReportsWhatWasHeard() {
	s.onFakeClock(func() {
		played := &playingPlayout{loopbackEdge: newLoopbackEdge(), dropped: make(chan struct{})}
		a, err := New(Options{CustomerID: "acme", Edge: played, STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
		s.Require().NoError(err)
		a.ctx, a.cancel = context.WithCancel(s.T().Context())
		defer a.Close()
		events := collect(a)
		source, p := runNative(a)

		said := "One two three four five six seven eight nine ten"
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said}
		source <- replySilence(4 * time.Second)
		synctest.Wait()
		s.Require().Len(played.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
		close(source)
		p.running.Wait()
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok, "no Interrupted event was emitted")
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: len(said)}, cut.Message)
	})
}

// A caller cut during a long chunk on a gated marked edge (Stream speaker shape) must report the
// heard part of that chunk both in Interrupted.HeardMs and in model.Interrupt(heardMs).
func (s *AgentSuite) TestANativeReplyCutWhileItsGatedChunkPlaysReportsWhatWasHeardAndTruncatesModel() {
	s.onFakeClock(func() {
		played := &playingPlayout{loopbackEdge: newLoopbackEdge(), dropped: make(chan struct{})}
		a, model, events := s.startNativeWithStubSTS(gatedPlayingPlayout{played})
		defer a.Close()
		source, p := runNative(a)

		said := "One two three four five six seven eight nine ten"
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said}
		source <- replySilence(4 * time.Second)
		synctest.Wait()
		s.Require().Len(played.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		a.Interrupt()
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
		close(source)
		p.running.Wait()
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok, "no Interrupted event was emitted")
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: len(said)}, cut.Message)
		s.Equal([]int{300}, model.interruptedMs())
		s.Equal([]llm.Message{{Role: llm.Assistant, Content: "One"}}, a.History())
	})
}

// On an edge without playout marks whose publish holds a 4 s chunk until DropSpeech, cutting
// 300 ms in must report ~300 ms in Interrupted.HeardMs, send 300 ms to model.Interrupt, keep
// history aligned, and not announce Speaking after the cut.
func (s *AgentSuite) TestANativeReplyCutWhileItsUnmarkedChunkPlaysReportsWhatWasHeardAndTruncatesModel() {
	s.onFakeClock(func() {
		edge := &heldPlayback{loopbackEdge: newLoopbackEdge(), released: make(chan struct{})}
		a, model, events := s.startNativeWithStubSTS(edge)
		defer a.Close()
		source, p := runNative(a)

		said := "One two three four five six seven eight nine ten"
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said}
		source <- replySilence(4 * time.Second)
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		a.Interrupt()
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
		close(source)
		p.running.Wait()
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok, "no Interrupted event was emitted")
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: len(said)}, cut.Message)
		s.Equal([]int{300}, model.interruptedMs())
		s.Equal([]llm.Message{{Role: llm.Assistant, Content: "One"}}, a.History())
		s.Zero(countOf[Speaking](events.seen()))
	})
}

// On a marked edge whose track has not pulled any frame yet, a cut 300 ms into the publish must
// still report 0 ms heard and send 0 to model.Interrupt, never falling back to queuing time.
func (s *AgentSuite) TestANativeReplyCutBeforeAMarkedEdgePlaysItsChunkReportsNothingHeard() {
	s.onFakeClock(func() {
		edge := &cuttingMarkedEdge{unmarkedPlayout: &unmarkedPlayout{loopbackEdge: newLoopbackEdge()}}
		a, model, events := s.startNativeWithStubSTS(edge)
		defer a.Close()
		a.replyStarted(sts.ResponseStarted{ResponseID: "r1", Generation: 1})
		a.saidNative(sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: shortReply})

		edge.cutIn = func() {
			time.Sleep(300 * time.Millisecond)
			a.Interrupt()
		}
		a.replyAudio(replySilence(4 * time.Second))
		a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000})
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok)
		s.Empty(cut.SynthesisID)
		s.Zero(cut.HeardMs)
		s.Equal([]int{0}, model.interruptedMs())
		s.Empty(a.History())
	})
}

// After a 400 ms chunk and a 3 s silence gap, cutting 1 s into a 9.6 s second chunk while its
// publish waits must report 1400 ms heard in Interrupted.HeardMs and model.Interrupt.
func (s *AgentSuite) TestANativeReplyCutWhileASecondLongChunkPlaysAfterAGapReportsTotalHeard() {
	s.onFakeClock(func() {
		edge := &heldPlayback{loopbackEdge: newLoopbackEdge(), released: make(chan struct{})}
		a, model, events := s.startNativeWithStubSTS(edge)
		defer a.Close()
		source, p := runNative(a)

		said := "One two three four five six seven eight nine ten"
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said}
		// Let the first 400 ms chunk complete immediately by releasing once, then hold the second.
		close(edge.released)
		source <- replySilence(400 * time.Millisecond)
		synctest.Wait()
		a.mu.Lock()
		firstPublished := a.heard["r1"] != nil && a.heard["r1"].publishedUs.Load() > 0
		a.mu.Unlock()
		s.Require().True(firstPublished, "first chunk was never published")
		edge.released = make(chan struct{})
		edge.once = sync.Once{}

		time.Sleep(3 * time.Second)
		source <- replySilence(9600 * time.Millisecond)
		synctest.Wait()
		s.Require().Len(edge.heard(), 2, "second chunk never reached the edge")
		time.Sleep(time.Second)
		a.Interrupt()
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 10000}
		close(source)
		p.running.Wait()
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok)
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(1400, cut.HeardMs, 1)
		s.Equal([]int{1400}, model.interruptedMs())
	})
}

// A late chunk that a gated edge drops after a cut during its wait before the gate must not
// inflate Interrupted.HeardMs beyond the earlier chunk that actually played.
func (s *AgentSuite) TestANativeChunkDroppedByGateAfterCutDoesNotInflateInterruptedHeardMs() {
	s.onFakeClock(func() {
		edge := &skippingPlayout{loopbackEdge: newLoopbackEdge()}
		a, model, events := s.startNativeWithStubSTS(edge)
		defer a.Close()
		said := "One two three four five six seven eight nine ten eleven twelve"
		a.replyStarted(sts.ResponseStarted{ResponseID: "r1", Generation: 1})
		a.saidNative(sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said})
		a.replyAudio(replySilence(time.Second))
		time.Sleep(3 * time.Second)

		edge.cutIn = func() {
			time.Sleep(500 * time.Millisecond)
			a.Interrupt()
		}
		publishTheLateChunkAndCut(a)
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok)
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(1000, cut.HeardMs, 1)
		s.Equal([]int{1000}, model.interruptedMs())
		s.Equal([]llm.Message{{Role: llm.Assistant, Content: thirdOfTheLateReply}}, a.History())
	})
}

// A native reply soft-paused 300 ms into a 4 s chunk and cut 500 ms later must exclude the
// muted pause consistently across Interrupted.HeardMs, model.Interrupt, and history truncation.
func (s *AgentSuite) TestANativeReplyPausedThenCutDuringLongChunkKeepsHeardMsModelAndHistoryAligned() {
	s.onFakeClock(func() {
		edge := &heldPlayback{loopbackEdge: newLoopbackEdge(), released: make(chan struct{})}
		a, model, events := s.startNativeWithStubSTS(edge)
		defer a.Close()
		source, p := runNative(a)

		words := make([]string, 40)
		for i := range words {
			words[i] = "w" + strconv.Itoa(10+i)
		}
		said := strings.Join(words, " ")
		source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1}
		source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: said}
		source <- replySilence(4 * time.Second)
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")

		time.Sleep(300 * time.Millisecond)
		a.mu.Lock()
		a.startPlayoutPauseLocked("r1", time.Now())
		a.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		a.Interrupt()
		source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: 4000}
		close(source)
		p.running.Wait()
		synctest.Wait()

		cut, ok := firstOf[Interrupted](events.seen())
		s.Require().True(ok, "no Interrupted event was emitted")
		s.Equal("r1", cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal([]int{300}, model.interruptedMs())
		s.Equal([]llm.Message{{Role: llm.Assistant, Content: strings.Join(words[:3], " ")}}, a.History())
	})
}
