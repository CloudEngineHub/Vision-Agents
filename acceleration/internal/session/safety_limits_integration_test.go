//go:build integration

package session

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/agent/streamedge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// The tests in this file add the agent and a person to a real Stream call. The models are
// stubs. The tests need STREAM_API_KEY and STREAM_API_SECRET. The tests skip if these variables
// are not set.

const realCallIdleTimeout = 6 * time.Second

// startOnARealCall creates a voice session whose agent joins a new Stream call. It returns
// the session and the ID of the call.
func (s *SafetyLimitsSuite) startOnARealCall() (*Session, string) {
	key, secret := os.Getenv("STREAM_API_KEY"), os.Getenv("STREAM_API_SECRET")
	if key == "" || secret == "" {
		s.T().Skip("STREAM_API_KEY and STREAM_API_SECRET must be set")
	}
	manager, _ := s.newManager(func(options *ManagerOptions) {
		options.Edge = func(_ context.Context, spec Spec, _ streamapp.Bound, logger *slog.Logger) (agent.Edge, error) {
			return streamedge.New(streamedge.Options{
				CallID:    spec.CallID,
				User:      streamedge.User{ID: spec.UserID, Name: spec.UserID},
				APIKey:    key,
				APISecret: secret,
				Logger:    logger,
			})
		}
	})
	spec := voiceSpec(store.AgentLimits{
		MaxDurationSeconds:    intPtr(0),
		MaxIdleTimeoutSeconds: intPtr(int(realCallIdleTimeout / time.Second)),
	})
	spec.CallID = uuid.NewString()
	spec.UserID = "agent-" + spec.CallID[:8]
	created, err := manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	return created, spec.CallID
}

// addPersonToCall adds a person who does not speak to the call. The person leaves the call when
// the test ends.
func (s *SafetyLimitsSuite) addPersonToCall(callID string) (*streamedge.Edge, string) {
	userID := "person-" + uuid.NewString()[:8]
	person, err := streamedge.New(streamedge.Options{
		CallID:    callID,
		User:      streamedge.User{ID: userID, Name: userID},
		APIKey:    os.Getenv("STREAM_API_KEY"),
		APISecret: os.Getenv("STREAM_API_SECRET"),
		Logger:    slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.Require().NoError(person.Join(s.ctx))
	s.T().Cleanup(func() { _ = person.Leave() })
	return person, userID
}

// waitForParticipant waits until the session reports that the user joined the call. If expectJoin
// is false, it waits until the session reports that the user left the call.
func (s *SafetyLimitsSuite) waitForParticipant(events <-chan Event, userID string, expectJoin bool) {
	deadline := time.After(15 * time.Second)
	for {
		select {
		case event := <-events:
			switch reported := event.(type) {
			case agent.ParticipantJoined:
				if expectJoin && reported.Participant.UserID == userID {
					return
				}
			case agent.ParticipantLeft:
				if !expectJoin && reported.Participant.UserID == userID {
					return
				}
			}
		case <-deadline:
			s.FailNow("the session did not report the participant", "user %s, expectJoin %t", userID, expectJoin)
		}
	}
}

func (s *SafetyLimitsSuite) TestOnARealCallAVoiceSessionThatNobodyJoinsEndsAsAloneAtTheIdleTimeout() {
	started := time.Now()
	created, _ := s.startOnARealCall()

	s.Require().Eventually(func() bool { return created.State() == Ended }, 15*time.Second, 20*time.Millisecond)
	s.GreaterOrEqual(time.Since(started), realCallIdleTimeout, "the session must not end before the idle timeout")
	s.Equal(TimeoutAlone, created.EndReason())
}

func (s *SafetyLimitsSuite) TestOnARealCallAVoiceSessionEndsAsAloneAFullIdleTimeoutAfterThePersonLeaves() {
	created, callID := s.startOnARealCall()
	events, stop := created.Watch()
	defer stop()

	person, userID := s.addPersonToCall(callID)
	s.waitForParticipant(events, userID, true)
	s.Never(func() bool { return created.State() == Ended }, time.Second, 50*time.Millisecond,
		"the session must not end while the person is in the call")

	leftAt := time.Now()
	s.Require().NoError(person.Leave())
	s.waitForParticipant(events, userID, false)
	s.Require().Eventually(func() bool { return created.State() == Ended }, 15*time.Second, 20*time.Millisecond)
	s.GreaterOrEqual(time.Since(leftAt), realCallIdleTimeout, "a full idle timeout must start when the person leaves")
	s.Equal(TimeoutAlone, created.EndReason())
}

func (s *SafetyLimitsSuite) TestOnARealCallAVoiceSessionEndsAsIdleWhileASilentPersonStaysInTheCall() {
	created, callID := s.startOnARealCall()
	events, stop := created.Watch()
	defer stop()

	_, userID := s.addPersonToCall(callID)
	s.waitForParticipant(events, userID, true)
	s.Require().Eventually(func() bool { return created.State() == Ended }, 15*time.Second, 20*time.Millisecond)
	s.Equal(TimeoutIdle, created.EndReason())
}
