package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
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

func (s *SafetyLimitsSuite) TestAVoiceSessionAloneEndsAfterAPIVerification() {
	var queries atomic.Int32
	manager, _ := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 60 * time.Millisecond
		o.AlonePollInterval = 40 * time.Millisecond
		o.AloneRetryInterval = 20 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			queries.Add(1)
			return CallSnapshot{
				Participants: []stt.Participant{{ID: "agent-sess", UserID: "vision-agent"}},
			}, nil
		}
	})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
	s.Require().NoError(err)

	var endCallCalled atomic.Bool
	created.endCall = func(_ context.Context, _ Spec) error {
		endCallCalled.Store(true)
		return nil
	}

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutAlone, created.EndReason())
	s.GreaterOrEqual(queries.Load(), int32(1), "the router must verify participants via API before ending")
	s.True(endCallCalled.Load(), "the router must end the Stream call when ending for alone")
}

func (s *SafetyLimitsSuite) TestAPIVerificationKeepsCallAliveForNamedOrAnonymousParticipants() {
	for name, snap := range map[string]CallSnapshot{
		"named": {
			Participants: []stt.Participant{
				{ID: "agent-sess", UserID: "vision-agent"},
				{ID: "human-sess", UserID: "alice"},
			},
		},
		"anonymous": {Anonymous: 1},
	} {
		s.Run(name, func() {
			var queries atomic.Int32
			manager, _ := s.newManager(func(o *ManagerOptions) {
				o.AloneTimeout = 40 * time.Millisecond
				o.AlonePollInterval = 40 * time.Millisecond
				o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
					queries.Add(1)
					return snap, nil
				}
			})

			created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
			s.Require().NoError(err)

			s.Require().Eventually(func() bool {
				return queries.Load() >= 2
			}, 2*time.Second, 10*time.Millisecond)
			s.Equal(Live, created.State(), "connected participant reported by API must keep call alive")
		})
	}
}

func (s *SafetyLimitsSuite) TestAMissedParticipantLeftEventIsCaughtByThePeriodicPollAndEndsTheCall() {
	var humanPresent atomic.Bool
	humanPresent.Store(true)

	manager, _ := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 60 * time.Millisecond
		o.AlonePollInterval = 40 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			if humanPresent.Load() {
				return CallSnapshot{
					Participants: []stt.Participant{
						{ID: "agent-sess", UserID: "vision-agent"},
						{ID: "human-sess", UserID: "alice"},
					},
				}, nil
			}
			return CallSnapshot{
				Participants: []stt.Participant{{ID: "agent-sess", UserID: "vision-agent"}},
			}, nil
		}
	}, stt.Participant{ID: "human-sess", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
	s.Require().NoError(err)

	time.Sleep(80 * time.Millisecond)
	s.Equal(Live, created.State(), "call stays live while API still reports the participant")

	// Simulate missed ParticipantLeft: API stops reporting alice, no edge event arrives.
	humanPresent.Store(false)

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutAlone, created.EndReason())
}

func (s *SafetyLimitsSuite) TestAParticipantRejoiningBeforeAloneTimeoutCancelsTheTimeout() {
	var humanPresent atomic.Bool
	manager, latestEdge := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 100 * time.Millisecond
		o.AlonePollInterval = 60 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			if humanPresent.Load() {
				return CallSnapshot{
					Participants: []stt.Participant{{ID: "human-2", UserID: "alice"}},
				}, nil
			}
			return CallSnapshot{}, nil
		}
	})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
	s.Require().NoError(err)

	time.Sleep(40 * time.Millisecond)
	humanPresent.Store(true)
	latestEdge().arrives(stt.Participant{ID: "human-2", UserID: "alice"})

	time.Sleep(150 * time.Millisecond)
	s.Equal(Live, created.State(), "a participant joining before the alone timeout cancels it")
}

func (s *SafetyLimitsSuite) TestAParticipantJoiningWhileAPIVerificationIsInFlightPreventsEnding() {
	started := make(chan struct{})
	release := make(chan struct{})
	var callNum atomic.Int32

	manager, latestEdge := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 40 * time.Millisecond
		o.AlonePollInterval = 100 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			if callNum.Add(1) == 1 {
				close(started)
				<-release
				// Return stale empty snapshot even though human joined while in flight.
				return CallSnapshot{}, nil
			}
			return CallSnapshot{
				Participants: []stt.Participant{{ID: "human-1", UserID: "alice"}},
			}, nil
		}
	})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
	s.Require().NoError(err)

	<-started
	latestEdge().arrives(stt.Participant{ID: "human-1", UserID: "alice"})
	time.Sleep(30 * time.Millisecond)
	close(release)

	time.Sleep(120 * time.Millisecond)
	s.Equal(Live, created.State(), "a stale empty API snapshot must not end the call after a participant joined")
}

func (s *SafetyLimitsSuite) TestATransientAPIErrorDoesNotEndTheCallAndRetries() {
	var attempts atomic.Int32
	manager, _ := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 40 * time.Millisecond
		o.AloneRetryInterval = 40 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			if attempts.Add(1) == 1 {
				return CallSnapshot{}, errors.New("stream 503")
			}
			return CallSnapshot{}, nil
		}
	})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{}))
	s.Require().NoError(err)

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond)
	s.Equal(TimeoutAlone, created.EndReason())
	s.GreaterOrEqual(attempts.Load(), int32(2), "must retry after a transient API failure instead of ending immediately")
}

func (s *SafetyLimitsSuite) TestStreamCallParticipantsQueriesCallParticipants() {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Equal(http.MethodPost, r.Method)
		s.Equal("/api/v2/video/call/agent/call-1/participants", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_participants": 3,
				"participants": []map[string]any{
					{"user_session_id": "u-sess-1", "user": map[string]any{"id": "alice"}},
				},
				"call": map[string]any{
					"type": "agent",
					"id":   "call-1",
					"session": map[string]any{
						"id":                          "sess-1",
						"anonymous_participant_count": 2,
					},
				},
			})
		case 1:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 16, "message": "not found"})
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_participants": 0,
				"participants":       []map[string]any{},
				"call": map[string]any{
					"type": "agent",
					"id":   "call-1",
					"session": map[string]any{
						"id":       "sess-1",
						"ended_at": time.Now().UnixNano(),
					},
				},
			})
		case 3:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_participants": 5,
				"participants": []map[string]any{
					{"user_session_id": "u-sess-2", "user": map[string]any{"id": "bob"}},
				},
				"call": map[string]any{
					"type": "agent",
					"id":   "call-1",
				},
			})
		}
	}))
	s.T().Cleanup(srv.Close)

	client, err := getstream.NewClient("test-key", "test-secret", getstream.WithBaseUrl(srv.URL))
	s.Require().NoError(err)
	query := streamCallParticipants(client)

	snap, err := query(s.ctx, "agent", "call-1")
	s.Require().NoError(err)
	s.False(snap.Ended)
	s.Equal(2, snap.Anonymous)
	s.Require().Len(snap.Participants, 1)
	s.Equal("u-sess-1", snap.Participants[0].ID)
	s.Equal("alice", snap.Participants[0].UserID)

	mode.Store(1)
	snap, err = query(s.ctx, "agent", "call-1")
	s.Require().NoError(err)
	s.True(snap.Ended, "404 must be treated as ended")

	mode.Store(2)
	snap, err = query(s.ctx, "agent", "call-1")
	s.Require().NoError(err)
	s.True(snap.Ended, "non-nil session ended_at must be treated as ended")

	mode.Store(3)
	snap, err = query(s.ctx, "agent", "call-1")
	s.Require().NoError(err)
	s.False(snap.Ended, "missing call.session must not be treated as ended")
	s.Equal(4, snap.Anonymous, "unenumerated total_participants must keep the call alive")
	s.Require().Len(snap.Participants, 1)
	s.Equal("u-sess-2", snap.Participants[0].ID)
	s.Equal("bob", snap.Participants[0].UserID)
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

func (s *SafetyLimitsSuite) TestLeavingTheCallStopsTheIdleTimerSoAloneCheckTakesOver() {
	manager, latestEdge := s.newManager(nil, stt.Participant{ID: "human-1", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)
	setTestIdleTimeout(created, 70*time.Millisecond)

	latestEdge().leaves(stt.Participant{ID: "human-1", UserID: "alice"})
	time.Sleep(130 * time.Millisecond)
	s.Equal(Live, created.State(), "idle timer must not fire when nobody is connected")
}

func (s *SafetyLimitsSuite) TestAloneMonitorPeriodicPollsDoNotResetIdleTimer() {
	var queries atomic.Int32
	manager, _ := s.newManager(func(o *ManagerOptions) {
		o.AloneTimeout = 10 * time.Second
		o.AlonePollInterval = 30 * time.Millisecond
		o.CallParticipants = func(_ context.Context, _, _ string) (CallSnapshot, error) {
			queries.Add(1)
			return CallSnapshot{
				Participants: []stt.Participant{{ID: "p-1", UserID: "alice"}},
			}, nil
		}
	}, stt.Participant{ID: "p-1", UserID: "alice"})

	created, err := manager.Create(s.ctx, voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(60),
	}))
	s.Require().NoError(err)
	setTestIdleTimeout(created, 130*time.Millisecond)

	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond, "idle timer must still fire despite repeated aloneMonitor polls")
	s.GreaterOrEqual(queries.Load(), int32(2), "several aloneMonitor polls should have run before idle fired")
	s.Equal(TimeoutIdle, created.EndReason())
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

func (s *SafetyLimitsSuite) TestReconcilePeopleTriggersHeldGreetingOnceAndKeepsTimeoutOnUnchangedPolls() {
	manager, _ := s.newManager(func(opts *ManagerOptions) {
		opts.AloneTimeout = 30 * time.Millisecond
		opts.AlonePollInterval = 40 * time.Millisecond
		opts.CallParticipants = func(context.Context, string, string) (CallSnapshot, error) {
			return CallSnapshot{Participants: []stt.Participant{{ID: "p-1", UserID: "sip-+15550002222"}}}, nil
		}
	})
	prev := greetingDelay
	greetingDelay = 0
	s.T().Cleanup(func() { greetingDelay = prev })

	sp := voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(0)})
	sp.Greeting = "Welcome aboard!"
	created, err := manager.Create(s.ctx, sp)
	s.Require().NoError(err)
	defer func() { _, _ = manager.Close(created.ID(), Owner{CustomerID: "app-1"}) }()

	events, detach := created.Watch()
	defer detach()

	greeted := make(chan struct{})
	go func() {
		for ev := range events {
			if _, ok := ev.(agent.Responded); ok {
				close(greeted)
				return
			}
			if _, ok := ev.(agent.Speaking); ok {
				close(greeted)
				return
			}
		}
	}()

	select {
	case <-greeted:
	case <-time.After(2 * time.Second):
		s.FailNow("reconcilePeople must release a held greeting when catching a missed join")
	}
	s.True(created.CallerJoined(), "reconcilePeople must record a missed SIP caller")

	// Once p-1 is already known in run.people, subsequent unchanged polls must not clear
	// an unrelated session timeout (such as hangupTimeout armed after the agent left).
	created.SetTimeout(120*time.Millisecond, EndAgentFailed)
	s.Require().Eventually(func() bool {
		return created.State() == Ended
	}, 2*time.Second, 10*time.Millisecond, "unchanged periodic poll must not clear session timeout")
	s.Equal(EndAgentFailed, created.EndReason())
}

func (s *SafetyLimitsSuite) TestInitialAloneStartDoesNotOverwriteLiveParticipantEvent() {
	sess := &Session{
		ctx:     s.ctx,
		inVoice: true,
		idle:    voiceIdle{timeout: time.Minute},
		callParticipants: func(context.Context, string, string) (CallSnapshot, error) {
			return CallSnapshot{}, nil
		},
		alone: aloneTimings{
			timeout:    time.Hour,
			pollEvery:  time.Hour,
			retryAfter: time.Hour,
		},
	}
	monitor := newAloneMonitor(sess, newPresence(), Spec{CallType: "default", CallID: "call-1", UserID: "agent"})
	defer monitor.stop()
	defer sess.stopVoiceLimits()

	// Live leave arrives and wins monitor.mu before startVoiceLimits's initial setOccupied(true, false).
	monitor.setOccupied(false, true)
	monitor.setOccupied(true, false)

	monitor.mu.Lock()
	phase := monitor.phase
	monitor.mu.Unlock()
	s.Equal(phaseAloneCheck, phase, "startup setOccupied must not clobber a live leave event")

	sess.mu.Lock()
	idleActive := sess.idle.active
	sess.mu.Unlock()
	s.False(idleActive, "idle timer must stay inactive after live leave")
}
