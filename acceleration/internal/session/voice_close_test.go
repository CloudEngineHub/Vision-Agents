package session

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

func (s *SessionSuite) TestClosingWhileVoiceStartsJoiningTakesTheNewAgentOffTheCall() {
	// Catches a voice start that finishes on a session closing meanwhile: the agent it built
	// for the call is left on it with nothing to close it, and Close waits on that agent's
	// events for ever.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)
	edge := newJoiningEdge()
	allow := sync.OnceFunc(func() { close(edge.allowed) })
	s.T().Cleanup(allow)
	s.opens = edge
	started := make(chan error, 1)
	go func() { started <- created.StartVoice(s.ctx, Call{}) }()
	select {
	case <-edge.entered:
	case <-time.After(settleFor):
		s.FailNow("voice never began to join the call")
	}

	closed := make(chan error, 1)
	go func() { closed <- created.Close() }()
	// The agent in writing leaving is Close past closing the agent that held the session.
	deadline := time.After(settleFor)
	for left := false; !left; {
		select {
		case event, open := <-events:
			s.Require().True(open, "the watcher was let go before the agent in writing left")
			_, left = event.(agent.Left)
		case <-deadline:
			s.FailNow("the agent in writing never left")
		}
	}
	allow()

	select {
	case err := <-closed:
		s.Require().NoError(err)
	case <-time.After(settleFor):
		// Let the stranded agent go, or the suite's cleanup waits on Close for ever too.
		_ = created.current().Close()
		s.FailNow("Close never returned")
	}
	select {
	case err := <-started:
		s.Error(err, "voice started on a session that closed while it joined")
	case <-time.After(settleFor):
		s.FailNow("voice never finished starting")
	}
	s.True(edge.gone(), "the agent built for the call is still on it")
	s.False(created.Voicing())
}

func (s *SessionSuite) TestAVoiceStartThatWaitedOutAClosePutsNoAgentOnTheCall() {
	// Catches a voice start that was under way when Close began, but had built nothing yet,
	// joining the call once the session has ended: nothing closes that agent.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	thinking, release := make(chan struct{}), make(chan struct{})
	created.think = func(context.Context, *Spec) {
		close(thinking)
		<-release
	}
	started := make(chan error, 1)
	go func() { started <- created.StartVoice(s.ctx, Call{}) }()
	select {
	case <-thinking:
	case <-time.After(settleFor):
		s.FailNow("voice never began to start")
	}

	s.Require().NoError(created.Close())
	close(release)

	select {
	case err := <-started:
		s.Error(err, "voice started on a session that had ended")
	case <-time.After(settleFor):
		s.FailNow("voice never finished starting")
	}
	s.Empty(s.edges, "the call was joined for a session that had ended")
	s.False(created.Voicing())
}

func (s *SessionSuite) TestClosingAfterAVoiceStartThatCouldNotBuildItsAgentReturns() {
	// Catches a voice start whose agent could not be built leaving its run counted: Close
	// then waits on a run that never started.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	created.build = func(context.Context, Spec) (*agent.Agent, error) {
		return nil, errors.New("no voice model could be opened")
	}
	s.Require().Error(created.StartVoice(s.ctx, Call{}))

	closed := make(chan error, 1)
	go func() { closed <- created.Close() }()
	select {
	case err := <-closed:
		s.Require().NoError(err)
	case <-time.After(settleFor):
		// Let the run go, or the suite's cleanup waits on Close for ever too.
		created.running.Done()
		s.FailNow("Close never returned")
	}
}
