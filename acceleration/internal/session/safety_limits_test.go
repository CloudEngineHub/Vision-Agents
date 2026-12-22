package session

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

type SafetyLimitsSuite struct {
	suite.Suite
	ctx context.Context
}

func TestSafetyLimitsSuite(t *testing.T) {
	suite.Run(t, new(SafetyLimitsSuite))
}

func (s *SafetyLimitsSuite) SetupTest() {
	s.ctx = context.Background()
}

func intPtr(v int) *int { return &v }

func voiceSpec(limits store.AgentLimits) Spec {
	return Spec{
		Origin:     OriginBackend,
		CustomerID: "app-1",
		LLMTarget:  "llm-flow",
		STTTarget:  "en-low-latency",
		TTSTarget:  "en-low-latency",
		Limits:     limits,
	}
}

// setTestIdleTimeout shortens a live session's idle timeout so idle tests run in milliseconds
// rather than waiting out the 1-second minimum integer wire limit.
func setTestIdleTimeout(created *Session, d time.Duration) {
	created.mu.Lock()
	defer created.mu.Unlock()
	created.idle.timeout = d
	if created.idle.active && !created.idle.busy() {
		created.idle.timer.arm(d, created.idleExpired)
	}
}

func (s *SafetyLimitsSuite) newManager(
	configure func(*ManagerOptions),
	present ...stt.Participant,
) (*Manager, func() *quietEdge) {
	logger := slog.New(slog.DiscardHandler)

	ears := &stubSTT{emitter: stt.NewEmitter(64)}
	transcription := sttrouter.NewRegistry()
	transcription.Register("stub", func(routing.Spec) (stt.STT, error) { return ears, nil })
	transcriber, err := sttrouter.New(sttrouter.Options{Config: stubConfig(), Registry: transcription, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)

	reasoning := llmrouter.NewRegistry()
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) {
		return &stubLLM{reply: "Hello."}, nil
	})
	reasoner, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: reasoning, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)

	voice := &stubTTS{emitter: tts.NewEmitter(64)}
	speech := ttsrouter.NewRegistry()
	speech.Register("stub", func(routing.Spec) (tts.TTS, error) { return voice, nil })
	speaker, err := ttsrouter.New(ttsrouter.Options{Config: stubConfig(), Registry: speech, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	var edgesMu sync.Mutex
	var edges []*quietEdge

	opts := ManagerOptions{
		Permissions: shadowPermissions,
		LLM:         reasoner,
		STT:         transcriber,
		TTS:         speaker,
		Logger:      logger,
		Edge: func(_ context.Context, _ Spec, _ streamapp.Bound, _ *slog.Logger) (agent.Edge, error) {
			edge := newQuietEdge(present...)
			edgesMu.Lock()
			edges = append(edges, edge)
			edgesMu.Unlock()
			return attendedEdge{edge}, nil
		},
	}
	if configure != nil {
		configure(&opts)
	}
	manager, err := NewManager(opts)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = manager.Shutdown() })

	latestEdge := func() *quietEdge {
		edgesMu.Lock()
		defer edgesMu.Unlock()
		s.Require().NotEmpty(edges)
		return edges[len(edges)-1]
	}
	return manager, latestEdge
}

func (s *SafetyLimitsSuite) TestAVoiceSessionEndsAtItsMaxDuration() {
	manager, _ := s.newManager(nil)

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(1)}))
	s.Require().NoError(err)

	var endCallCalled atomic.Bool
	created.endCall = func(_ context.Context, _ Spec) error {
		endCallCalled.Store(true)
		return nil
	}

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 3*time.Second, 20*time.Millisecond)
	s.Equal(TimeoutMaxDuration, created.EndReason())
	s.True(endCallCalled.Load())
}

func (s *SafetyLimitsSuite) TestSetMaxDurationCanCancelAndShortenALiveVoiceSession() {
	manager, _ := s.newManager(nil)

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(60)}))
	s.Require().NoError(err)

	// Arm a short timer, then cancel it with 0 (unlimited) and outlive it.
	created.SetMaxDuration(60 * time.Millisecond)
	created.SetMaxDuration(0)
	s.Equal(0, *created.MaxDurationSeconds())

	time.Sleep(110 * time.Millisecond)
	s.Equal(Live, created.State(), "setting max duration to 0 must cancel the active timer")

	// Shorten below elapsed time (50ms < 110ms elapsed) -> ends immediately.
	created.SetMaxDuration(50 * time.Millisecond)
	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutMaxDuration, created.EndReason())
}

func (s *SafetyLimitsSuite) TestATextSessionDoesNotArmVoiceSafetyTimers() {
	manager, _ := s.newManager(nil)

	textSpec := voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(1),
		MaxIdleTimeoutSeconds: intPtr(1),
	})
	textSpec.Text = true
	created, err := manager.Create(s.ctx, textSpec)
	s.Require().NoError(err)

	created.mu.Lock()
	s.False(created.inVoice)
	s.True(created.voiceStartedAt.IsZero())
	s.Nil(created.maxDurationTimer.timer)
	s.Nil(created.idle.timer.timer)
	created.mu.Unlock()
}

// After 30 s of silence, the agent asks if the person is still there. The test runs in a
// synctest bubble, so the 60 s idle timeout passes at once.
func (s *SafetyLimitsSuite) TestASilentPersonsCallEndsAtTheIdleTimeoutAlthoughTheAgentAsksIfTheyAreThere() {
	outer := s.T()
	synctest.Test(outer, func(t *testing.T) {
		s.SetT(t)
		defer s.SetT(outer)
		manager, _ := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

		created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
			MaxDurationSeconds:    intPtr(0),
			MaxIdleTimeoutSeconds: intPtr(60),
		}))
		s.Require().NoError(err)
		events, stop := created.Watch()
		defer stop()

		time.Sleep(59 * time.Second)
		synctest.Wait()
		s.Equal(Live, created.State())
		var checkedIn bool
		for len(events) > 0 {
			if responded, ok := (<-events).(agent.Responded); ok && responded.Purpose == agent.PurposeCheckIn {
				checkedIn = true
			}
		}
		s.Require().True(checkedIn, "the agent must ask if the person is still there before the timeout")

		time.Sleep(2 * time.Second)
		synctest.Wait()
		s.Equal(Ended, created.State(), "a question from the agent that nobody answers must not reset the idle timer")
		s.Equal(TimeoutIdle, created.EndReason())
	})
}

// The voice can play a line for a long time after the line starts, so the idle timeout starts
// again at Spoke. The agent sends Spoke when all audio of the line is queued. The test runs in a
// synctest bubble, so the 10 s timeout passes at once.
func (s *SafetyLimitsSuite) TestTheSpeechOfAReplyOrOfAScriptedLineResetsTheIdleTimer() {
	cases := []struct {
		name   string
		starts []Event
	}{
		{name: "reply", starts: []Event{agent.Responding{TurnID: "turn-1"}, agent.Responded{TurnID: "turn-1"}}},
		{name: "scripted line", starts: []Event{agent.Said{TurnID: "turn-1", Purpose: agent.PurposeGreeting}}},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			outer := s.T()
			synctest.Test(outer, func(t *testing.T) {
				s.SetT(t)
				defer s.SetT(outer)
				manager, _ := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

				created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
					MaxDurationSeconds:    intPtr(0),
					MaxIdleTimeoutSeconds: intPtr(10),
				}))
				s.Require().NoError(err)

				for _, event := range tc.starts {
					created.observeIdle(event)
				}
				time.Sleep(8 * time.Second)
				created.observeIdle(agent.Spoke{TurnID: "turn-1"})

				time.Sleep(9 * time.Second)
				synctest.Wait()
				s.Equal(Live, created.State(), "a full idle timeout must start when the line ends")
				time.Sleep(2 * time.Second)
				synctest.Wait()
				s.Equal(Ended, created.State())
				s.Equal(TimeoutIdle, created.EndReason())
			})
		})
	}
}

func (s *SafetyLimitsSuite) TestAVoiceSessionWithAConnectedParticipantEndsWhenIdle() {
	manager, _ := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)

	var endCallCalled atomic.Bool
	created.endCall = func(_ context.Context, _ Spec) error {
		endCallCalled.Store(true)
		return nil
	}
	setTestIdleTimeout(created, 80*time.Millisecond)

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutIdle, created.EndReason())
	s.True(endCallCalled.Load())
}

func (s *SafetyLimitsSuite) TestConversationActivityResetsTheIdleTimer() {
	manager, _ := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)
	setTestIdleTimeout(created, 90*time.Millisecond)

	for range 4 {
		time.Sleep(40 * time.Millisecond)
		created.observeIdle(agent.SpeechStarted{Participant: stt.Participant{ID: "human-1", UserID: "alice"}})
		s.Equal(Live, created.State())
	}

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutIdle, created.EndReason())
}

func (s *SafetyLimitsSuite) TestBusyWorkPausesIdleTimerUntilFinished() {
	cases := []struct {
		name   string
		start  []Event
		finish Event
	}{
		{
			name:   "tool call",
			start:  []Event{agent.ToolStarted{}},
			finish: agent.ToolRan{},
		},
		{
			name:   "interrupted reply",
			start:  []Event{agent.Responding{}},
			finish: agent.Interrupted{TurnID: "turn-1"},
		},
		{
			name:   "delegated task settled",
			start:  []Event{agent.Responding{}, agent.Delegated{TaskID: "task-1"}, agent.Responded{PendingWork: true}},
			finish: agent.TaskSettled{TaskID: "task-1"},
		},
		{
			name:   "delegated task cancelled",
			start:  []Event{agent.Responding{}, agent.Delegated{TaskID: "task-1"}, agent.Responded{PendingWork: true}},
			finish: agent.TaskCancelled{TaskID: "task-1"},
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			manager, _ := s.newManager(nil, stt.Participant{ID: "p-1", UserID: "alice"})

			created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
				MaxDurationSeconds:    intPtr(0),
				MaxIdleTimeoutSeconds: intPtr(60),
			}))
			s.Require().NoError(err)
			setTestIdleTimeout(created, 70*time.Millisecond)

			for _, ev := range tc.start {
				created.observeIdle(ev)
			}
			time.Sleep(130 * time.Millisecond)
			s.Equal(Live, created.State(), "idle timer must stay paused while busy")

			created.observeIdle(tc.finish)
			s.Require().Eventually(func() bool {
				return created.State() == Ended
			}, 2*time.Second, 10*time.Millisecond)
			s.Equal(TimeoutIdle, created.EndReason())
		})
	}
}

func (s *SafetyLimitsSuite) TestAVoiceCallNobodyJoinsEndsAsAloneAtTheIdleTimeout() {
	manager, _ := s.newManager(nil)

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)

	var endCallCalled atomic.Bool
	created.endCall = func(_ context.Context, _ Spec) error {
		endCallCalled.Store(true)
		return nil
	}
	setTestIdleTimeout(created, 80*time.Millisecond)

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutAlone, created.EndReason())
	s.True(endCallCalled.Load(), "the Stream call must end too")
}

// The test runs in a synctest bubble, so the 10 s idle timeout passes at once.
func (s *SafetyLimitsSuite) TestAVoiceCallEndsAsAloneAFullIdleTimeoutAfterTheLastPersonLeaves() {
	outer := s.T()
	synctest.Test(outer, func(t *testing.T) {
		s.SetT(t)
		defer s.SetT(outer)
		manager, latestEdge := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

		created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
			MaxDurationSeconds:    intPtr(0),
			MaxIdleTimeoutSeconds: intPtr(10),
		}))
		s.Require().NoError(err)

		time.Sleep(5 * time.Second)
		latestEdge().leaves(stt.Participant{ID: "human-1", UserID: "alice"})
		synctest.Wait()

		time.Sleep(9 * time.Second)
		synctest.Wait()
		s.Equal(Live, created.State(), "a full idle timeout must start when the last person leaves")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		s.Equal(Ended, created.State())
		s.Equal(TimeoutAlone, created.EndReason())
	})
}

// The test runs in a synctest bubble, so the 10 s idle timeout passes at once.
func (s *SafetyLimitsSuite) TestAnEmptyVoiceCallEndsAsIdleAFullIdleTimeoutAfterAPersonJoins() {
	outer := s.T()
	synctest.Test(outer, func(t *testing.T) {
		s.SetT(t)
		defer s.SetT(outer)
		manager, latestEdge := s.newManager(nil)

		created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
			MaxDurationSeconds:    intPtr(0),
			MaxIdleTimeoutSeconds: intPtr(10),
		}))
		s.Require().NoError(err)

		time.Sleep(5 * time.Second)
		latestEdge().arrives(stt.Participant{ID: "human-1", UserID: "alice"})
		synctest.Wait()

		time.Sleep(9 * time.Second)
		synctest.Wait()
		s.Equal(Live, created.State(), "a full idle timeout must start when a person joins")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		s.Equal(Ended, created.State())
		s.Equal(TimeoutIdle, created.EndReason())
	})
}

// Regression: observeIdle must not drop early voice events while voiceStartedAt is still zero
// (during Join before startVoiceLimits runs).
func (s *SafetyLimitsSuite) TestObserveIdleHandlesEventsBeforeMaxDurationStarts() {
	manager, _ := s.newManager(nil, stt.Participant{ID: "p-1", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)

	created.mu.Lock()
	created.voiceStartedAt = time.Time{}
	created.mu.Unlock()
	setTestIdleTimeout(created, 70*time.Millisecond)

	created.observeIdle(agent.Responding{})
	time.Sleep(130 * time.Millisecond)
	s.Equal(Live, created.State(), "Responding before voiceStartedAt is set must still pause idle")
}

func (s *SafetyLimitsSuite) TestSessionsBeyondMaxConcurrentAreRefusedBeforeOpeningEdge() {
	var edgeCalls atomic.Int32
	manager, _ := s.newManager(func(o *ManagerOptions) {
		orig := o.Edge
		o.Edge = func(ctx context.Context, spec Spec, b streamapp.Bound, l *slog.Logger) (agent.Edge, error) {
			edgeCalls.Add(1)
			return orig(ctx, spec, b, l)
		}
	})

	spec := func(configID string, maxConcurrent int, callID string) Spec {
		sp := voiceSpec(store.AgentLimits{MaxConcurrent: intPtr(maxConcurrent), MaxDurationSeconds: intPtr(0)})
		sp.ConfigID = configID
		sp.CallID = callID
		return sp
	}

	first, err := manager.Create(s.ctx, spec("cfg-a", 1, "room-1"))
	s.Require().NoError(err)
	s.Equal(int32(1), edgeCalls.Load())

	// A fresh session on a different call must be refused before opening an edge.
	_, err = manager.Create(s.ctx, spec("cfg-a", 1, "room-2"))
	s.Require().ErrorIs(err, ErrConcurrencyLimited)
	s.Equal(int32(1), edgeCalls.Load(), "rejected session must fail fast before opening resources")

	// Superseding the live session on the same call frees its slot and succeeds at max_concurrent=1.
	replaced, err := manager.Create(s.ctx, spec("cfg-a", 1, "room-1"))
	s.Require().NoError(err, "superseding the stale session on room-1 must not hit concurrency_limited")
	s.Equal(Ended, first.State())
	s.Equal(Live, replaced.State())

	// Different config is independent, and max_concurrent=0 takes no slot at all.
	other, err := manager.Create(s.ctx, spec("cfg-b", 0, "room-3"))
	s.Require().NoError(err)
	manager.mu.Lock()
	_, trackedUnlimited := manager.localSlots["agent:sessions:app-1:cfg-b"]
	manager.mu.Unlock()
	s.False(trackedUnlimited, "max_concurrent=0 must not hold a concurrency slot")

	owner := Owner{CustomerID: "app-1"}
	_, _ = manager.Close(other.ID(), owner)
	closed, err := manager.Close(replaced.ID(), owner)
	s.Require().NoError(err)
	s.True(closed)

	afterClose, err := manager.Create(s.ctx, spec("cfg-a", 1, "room-4"))
	s.Require().NoError(err)
	_, _ = manager.Close(afterClose.ID(), owner)
}

func (s *SafetyLimitsSuite) TestUnsetLimitsUseDefaults() {
	manager, _ := s.newManager(nil)
	spec := FromConfig(store.AgentConfig{
		ID:         "cfg-default-limits",
		CustomerID: "app-1",
		Name:       "voice-support",
		Mode:       "voice",
	})
	spec.CustomerID = "app-1"
	spec.Origin = OriginBackend
	spec.CallType = "default"
	spec.CallID = "call-default-limits"
	spec.LLMTarget = "llm-flow"
	spec.STTTarget = "en-low-latency"
	spec.TTSTarget = "en-low-latency"

	created, err := manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	defer func() { _, _ = manager.Close(created.ID(), Owner{CustomerID: "app-1"}) }()

	s.Equal(store.DefaultMaxConcurrent, spec.Limits.EffectiveMaxConcurrent())
	s.Equal(30*time.Minute, created.maxDuration)
	s.Equal(60*time.Second, created.idle.timeout)
	s.Require().NotNil(created.MaxDurationSeconds())
	s.Equal(1800, *created.MaxDurationSeconds())
}

func (s *SafetyLimitsSuite) TestSwapUpdatesOwnCallOnStartVoiceAndStopVoice() {
	manager, _ := s.newManager(nil)

	sp := voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(0)})
	sp.Text = true
	created, err := manager.Create(s.ctx, sp)
	s.Require().NoError(err)
	defer func() { _, _ = manager.Close(created.ID(), Owner{CustomerID: "app-1"}) }()
	s.False(created.Spec().ownCall, "text session starts with ownCall=false")

	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.True(created.Spec().ownCall, "StartVoice on own call must set ownCall=true")

	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.True(created.Spec().ownCall, "rejoining held own call must keep ownCall=true")

	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{Type: "default", ID: "shared-room"}))
	s.False(created.Spec().ownCall, "StartVoice on caller-named call must set ownCall=false")

	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.False(created.Spec().ownCall, "rejoining held shared call must keep ownCall=false")
	s.Equal("shared-room", created.Spec().CallID)
}

func (s *SafetyLimitsSuite) TestStartVoiceWithMaxDurationIsAtomic() {
	manager, _ := s.newManager(nil)

	sp := voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(60)})
	sp.Text = true
	created, err := manager.Create(s.ctx, sp)
	s.Require().NoError(err)
	defer func() { _, _ = manager.Close(created.ID(), Owner{CustomerID: "app-1"}) }()

	// Arm a short limit on the text session, then override to 0 on StartVoice atomically.
	created.SetMaxDuration(60 * time.Millisecond)
	s.Require().NoError(created.StartVoiceWithMaxDuration(s.ctx, Call{}, 0))
	s.Require().NotNil(created.MaxDurationSeconds())
	s.Equal(0, *created.MaxDurationSeconds())

	// Asking for another call while voice is running must fail without mutating maxDuration.
	s.ErrorIs(created.StartVoiceWithMaxDuration(s.ctx, Call{Type: "default", ID: "other-call"}, 5*time.Second), ErrOnAnotherCall)
	s.Equal(0, *created.MaxDurationSeconds())

	time.Sleep(110 * time.Millisecond)
	s.Equal(Live, created.State(), "atomic unlimited override must prevent the old limit from firing")
}
