package session

import (
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

// joinedSince waits for a watcher to be sent the Joined of an agent that joined at or after
// since, so a Joined of an earlier agent still on its way is not taken for it.
func (s *SessionSuite) joinedSince(events <-chan Event, since time.Time) agent.Joined {
	deadline := time.After(settleFor)
	for {
		select {
		case event, open := <-events:
			s.Require().True(open, "the watcher was let go before it was told an agent joined")
			if joined, ok := event.(agent.Joined); ok && !joined.At.Before(since) {
				return joined
			}
		case <-deadline:
			s.FailNow("the watcher was never told an agent joined")
		}
	}
}

func (s *SessionSuite) TestAWatcherIsToldTheAgentVoiceStartedOnIsOnTheCall() {
	// Catches the agent voice started on being announced as holding the conversation in
	// writing: a client would show the call as over while the agent talks on it.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)

	started := time.Now()
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))

	s.False(s.joinedSince(events, started).Text, "the agent on the call was announced as in writing")
}

func (s *SessionSuite) TestAWatcherIsToldTheAgentVoiceStoppedOnHoldsTheConversationInWriting() {
	// Catches the agent voice stopped on being announced as on the call. The agent voice
	// moved off sends no Left, so this Joined is all that tells a watcher voice stopped: a
	// client reading it as on the call holds every written reply waiting for a voice.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)
	started := time.Now()
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().False(s.joinedSince(events, started).Text)

	stopped := time.Now()
	s.Require().NoError(created.StopVoice(s.ctx))

	s.True(s.joinedSince(events, stopped).Text, "the agent in writing was announced as on the call")
}
