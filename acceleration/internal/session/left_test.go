package session

import (
	"context"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// leaves closes created and counts each Left its watcher was sent: before the close, and from
// it. Closing waits for every agent's events to reach the watchers before it lets them go, so
// a Left still on its way when the close began is counted too.
func (s *SessionSuite) leaves(created *Session, events <-chan Event) (before, closing int) {
	closed := time.Now()
	s.Require().NoError(created.Close())
	for event := range events {
		left, ok := event.(agent.Left)
		switch {
		case !ok:
		case left.At.Before(closed):
			before++
		default:
			closing++
		}
	}
	return before, closing
}

// heldTranscript is a call's transcript that stops the session reading the agent's events at
// its Left, so a test chooses when the session sees it.
type heldTranscript struct {
	reached chan struct{}
	release chan struct{}
}

func (heldTranscript) Start(context.Context) error { return nil }
func (heldTranscript) Reply(string)                {}
func (heldTranscript) Close()                      {}

func (t heldTranscript) Publish(event agent.Event) {
	if _, ok := event.(agent.Left); ok {
		close(t.reached)
		<-t.release
	}
}

// toldLeft waits for a watcher to be sent a Left from an agent that left at or after since.
func (s *SessionSuite) toldLeft(events <-chan Event, since time.Time) {
	deadline := time.After(settleFor)
	for {
		select {
		case event, open := <-events:
			s.Require().True(open, "the watcher was let go before it was told the agent left")
			if left, ok := event.(agent.Left); ok && !left.At.Before(since) {
				return
			}
		case <-deadline:
			s.FailNow("the watcher was never told the agent left")
		}
	}
}

func (s *SessionSuite) TestStartingVoiceDoesNotTellAWatcherTheAgentLeft() {
	// Catches the agent that held the conversation in writing, closed once voice started,
	// reaching a watcher as the agent leaving: every client reads that as the conversation
	// over, though it carries on on the call.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)

	s.Require().NoError(created.StartVoice(s.ctx, Call{}))

	before, _ := s.leaves(created, events)
	s.Zero(before, "a watcher was told the agent left when voice started")
}

func (s *SessionSuite) TestStoppingVoiceDoesNotTellAWatcherTheAgentLeft() {
	// Catches the agent that was on the call, closed once voice stopped, reaching a watcher as
	// the agent leaving, though the conversation carries on in writing.
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend})
	events := s.watches(created)

	s.Require().NoError(created.StopVoice(s.ctx))

	before, _ := s.leaves(created, events)
	s.Zero(before, "a watcher was told the agent left when voice stopped")
}

func (s *SessionSuite) TestAVoiceStartTheCallRefusesDoesNotTellAWatcherTheAgentLeft() {
	// Catches the agent built for a call that would not have it, closed again, reaching a
	// watcher as the agent leaving, though the conversation carries on in writing as before.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)
	s.opens = refusedEdge{newQuietEdge()}

	s.Require().Error(created.StartVoice(s.ctx, Call{}))

	s.Equal(Live, created.State())
	before, _ := s.leaves(created, events)
	s.Zero(before, "a watcher was told the agent left when the call refused it")
}

func (s *SessionSuite) TestALateLeftOfTheAgentACallRefusedIsNotToldToAWatcherOnceTheSessionCloses() {
	// Catches the Left of the agent a refused voice start closed reaching a watcher when the
	// session read it after Close began: the watcher is told the agent left twice, and the
	// first one reads as the conversation over, though it was still going.
	s.manages()
	logs := make(chan store.AgentLog, 64)
	s.manager.options.AgentLog = queuedLog(logs)
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)
	s.opens = refusedEdge{newQuietEdge()}
	held := heldTranscript{reached: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(held.release) })
	s.T().Cleanup(release)
	created.transcribe = func(context.Context, Spec) Transcript { return held }
	s.Require().Error(created.StartVoice(s.ctx, Call{}))
	select {
	case <-held.reached:
	case <-time.After(settleFor):
		s.FailNow("the session never read the Left of the agent the call refused")
	}

	closed := make(chan error, 1)
	go func() { closed <- created.Close() }()
	s.Require().Eventually(created.closingNow, settleFor, time.Millisecond, "the session never began to close")
	release()
	select {
	case err := <-closed:
		s.Require().NoError(err)
	case <-time.After(settleFor):
		s.FailNow("the session never closed")
	}

	lefts := 0
	for event := range events {
		if _, ok := event.(agent.Left); ok {
			lefts++
		}
	}
	s.Equal(1, lefts, "a watcher was not told the agent left exactly once")
	logged := 0
	for len(logs) > 0 {
		if row := <-logs; row.EventType == "left" {
			logged++
		}
	}
	s.Equal(2, logged, "the Left of the agent the call refused was not logged")
}

func (s *SessionSuite) TestAWatcherIsToldTheAgentLeftOnceWhenTheSessionClosesWhileVoiceStartsJoining() {
	// Catches the Left of the agent a closing session took off the call it was joining being
	// told to a watcher as well as the Left of the agent in writing: the watcher is told the
	// agent left twice.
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
	s.Require().Eventually(created.closingNow, settleFor, time.Millisecond, "the session never began to close")
	allow()
	select {
	case err := <-closed:
		s.Require().NoError(err)
	case <-time.After(settleFor):
		s.FailNow("the session never closed")
	}
	s.Require().Error(<-started)

	lefts := 0
	for event := range events {
		if _, ok := event.(agent.Left); ok {
			lefts++
		}
	}
	s.Equal(1, lefts, "a watcher was not told the agent left exactly once")
}

func (s *SessionSuite) TestAWatcherIsToldTheAgentLeftWhenTheSessionClosesAfterVoiceStarted() {
	// Catches a session that ends on the agent voice started on with no Left sent: every Left
	// dropped, or the one of an agent taken for one voice moved off.
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend})
	events := s.watches(created)
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))

	_, closing := s.leaves(created, events)
	s.Equal(1, closing, "a watcher was not told the agent left when the session closed")
}

func (s *SessionSuite) TestAWatcherIsToldTheAgentLeftWhenItLeavesTheCallByItselfAfterVoiceStartedAgain() {
	// Catches the agent the session is on leaving by itself with no Left sent, once voice
	// stopped and started again: every Left dropped, or every one after the session moved.
	speech := s.dropsOut()
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	events := s.watches(created)
	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))

	failed := time.Now()
	speech.fail()

	s.toldLeft(events, failed)
}
