package session

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// A phone session ends hangupTimeout after a phone caller has been and the call is left
// empty, any session hangupTimeout after its agent left by itself (consume), and a phone
// session at a start timeout when the agent joins a call nobody is in yet: the outbound
// one counts from about when the call was placed, so it allows for the ringing. Variables so
// tests can shorten them.
var (
	hangupTimeout        = 10 * time.Second
	outboundStartTimeout = 90 * time.Second
	inboundStartTimeout  = 30 * time.Second
)

// greetingDelay is the time from when the first participant joins to when the greeting
// starts. The SFU reports a participant before their client plays audio from the agent.
// Without this delay, the participant does not hear the start of the greeting. Tests change
// this value.
var greetingDelay = 100 * time.Millisecond

// presence is who is in the call one agent run is on. Its lock is taken before s.mu, which
// the timeout calls take, and never while holding s.mu.
type presence struct {
	mu sync.Mutex
	// people are keyed by connection id: two phone legs can share a user id, and a leg that
	// drops comes back with a new id.
	people map[string]struct{}
	// settled is set at Joined, once everyone already in the call has been reported: an
	// empty call before then means nothing.
	settled bool
	// retired is set once the session moved off this run, whose late leaves are stale.
	retired bool
	// pendingGreeting says the greeting when the first participant joins. It is nil after
	// the agent says the greeting, or when there is no greeting.
	pendingGreeting func()
	// alone watches this voice run and ends the call if only the agent is connected for
	// aloneTimeout straight, verified via Stream's API. Nil when no participant API exists.
	alone *aloneMonitor
}

// reconcilePeople updates run's known non-agent participants from an authoritative Stream API
// snapshot so missed join or leave events stay in sync with reality. Only newly discovered
// participants trigger held greetings and phone caller tracking so unchanged periodic polls
// never clear unrelated session timeouts (such as hangupTimeout after the agent left).
func (run *presence) reconcilePeople(s *Session, spec Spec, others []stt.Participant) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.retired {
		return
	}
	next := make(map[string]struct{}, len(others))
	var added []stt.Participant
	for _, p := range others {
		if p.ID == "" {
			continue
		}
		next[p.ID] = struct{}{}
		if _, known := run.people[p.ID]; !known {
			added = append(added, p)
		}
	}
	run.people = next
	if len(added) > 0 {
		run.noteParticipantsLocked(s, spec, added)
	}
}

// noteParticipantsLocked triggers a held greeting and phone caller tracking for non-agent
// participants in the call. Called holding run.mu.
func (run *presence) noteParticipantsLocked(s *Session, spec Spec, others []stt.Participant) {
	// Say the greeting in a different goroutine, because the events of the greeting come
	// back through this event loop.
	if greet := run.pendingGreeting; greet != nil {
		run.pendingGreeting = nil
		delay := greetingDelay
		s.running.Go(func() {
			time.Sleep(delay)
			greet()
		})
	}
	for _, p := range others {
		if number, ok := phone.CallerNumber(p.UserID); ok {
			s.callerSeen.Store(true)
			// The line's own number is the vendor's leg of a call the agent placed.
			if !ownLine(spec, number) {
				s.hearCaller(number)
			}
			if spec.Voicemail != nil {
				s.answered()
			}
		}
	}
	if run.settled && s.phoneSession(spec) {
		s.ClearTimeout()
	}
}

// holdGreeting keeps the greeting until the first participant joins. Call it before the
// agent joins the call, so that the agent also greets a participant who is already in the
// call.
func (run *presence) holdGreeting(greet func()) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.pendingGreeting = greet
}

// sayGreeting returns a function that says the greeting in spec. The function logs an error
// and does not return it, because no caller waits for it.
func (s *Session) sayGreeting(ctx context.Context, held *agent.Agent, spec Spec) func() {
	return func() {
		if err := held.Greet(context.WithoutCancel(ctx), spec.Greeting, spec.VaryGreeting); err != nil {
			s.logger.Warn("could not greet the call", "session", s.id, "error", err)
		}
	}
}

func newPresence() *presence {
	return &presence{people: map[string]struct{}{}}
}

// track starts keeping who is in held's call. Nil for a run that cannot tell: one in
// writing, or on an edge that does not say who comes and goes.
func (s *Session) track(held *agent.Agent) *presence {
	if !held.Attends() {
		return nil
	}
	run := newPresence()
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	if s.runs == nil {
		s.runs = map[*agent.Agent]*presence{}
	}
	s.runs[held] = run
	return run
}

// untrack removes held's run from the session and retires it. This stops the alone check of the
// run. After this, the session close cannot stop the run, because the run is no longer in the
// session.
func (s *Session) untrack(held *agent.Agent) {
	s.presenceMu.Lock()
	run := s.runs[held]
	delete(s.runs, held)
	s.presenceMu.Unlock()
	if run != nil {
		run.retire()
	}
}

func (run *presence) retire() {
	run.mu.Lock()
	run.retired = true
	alone := run.alone
	run.alone = nil
	run.mu.Unlock()
	if alone != nil {
		alone.stop()
	}
}

// retire stops held's run from deciding the session's timeout. Called holding commandMu
// once the session has moved off it.
func (s *Session) retire(held *agent.Agent) {
	s.presenceMu.Lock()
	run := s.runs[held]
	s.presenceMu.Unlock()
	if run != nil {
		run.retire()
	}
}

// stopAllAlone stops every active voice run's alone monitor when the session closes.
func (s *Session) stopAllAlone() {
	s.presenceMu.Lock()
	runs := make([]*presence, 0, len(s.runs))
	for _, run := range s.runs {
		runs = append(runs, run)
	}
	s.presenceMu.Unlock()
	for _, run := range runs {
		run.retire()
	}
}

// aloneAtLeave returns true when the agent of run left with no hang-up, transfer or timeout, and
// nobody but the agent was ever in the call of the session. The check reads all the runs of the
// session, so it must come after heard. The run must be settled. A settled run has a report of
// each person who was in the call before the agent. It returns false when a model failed. It
// also returns false for a phone session, because the caller of a phone session can still ring.
func (s *Session) aloneAtLeave(run *presence) bool {
	if run == nil {
		return false
	}
	run.mu.Lock()
	settled := run.settled
	run.mu.Unlock()
	s.carriedMu.Lock()
	judged := s.carried.Judged()
	s.carriedMu.Unlock()
	return settled && !judged && s.fault() == "" && !s.phoneSession(s.Spec())
}

// phoneSession is whether the router keeps the session's timeout: it was created with a
// phone, or a phone caller has been in its call.
func (s *Session) phoneSession(spec Spec) bool {
	return spec.Phone != nil || s.callerSeen.Load()
}

// observe sets or clears the session's timeout from who comes and goes on one run's call.
func (s *Session) observe(run *presence, event Event) {
	if run == nil {
		return
	}
	switch event.(type) {
	case agent.ParticipantJoined, agent.ParticipantLeft, agent.Joined:
	default:
		return
	}
	spec := s.Spec()

	// Held through the timeout call, so a retire either comes first and drops this, or
	// comes after and the ClearTimeout that follows it wins.
	var notifyAlone func()
	run.mu.Lock()
	if run.retired {
		run.mu.Unlock()
		return
	}
	switch reported := event.(type) {
	case agent.ParticipantJoined:
		if isAgent(spec.UserID, reported.Participant) {
			run.mu.Unlock()
			return
		}
		run.people[reported.Participant.ID] = struct{}{}
		run.noteParticipantsLocked(s, spec, []stt.Participant{reported.Participant})
		if alone := run.alone; alone != nil {
			notifyAlone = func() { alone.setOccupied(true, true) }
		} else {
			s.setIdleActive(true)
		}
	case agent.ParticipantLeft:
		if _, ok := run.people[reported.Participant.ID]; !ok {
			run.mu.Unlock()
			return
		}
		delete(run.people, reported.Participant.ID)
		if run.settled && len(run.people) == 0 && s.callerSeen.Load() {
			s.SetTimeout(hangupTimeout, TimeoutHangup)
		}
		hasPeople := len(run.people) > 0
		if alone := run.alone; alone != nil {
			notifyAlone = func() { alone.setOccupied(hasPeople, true) }
		} else if !hasPeople {
			s.setIdleActive(false)
		}
	case agent.Joined:
		run.settled = true
		first := !s.settledOnce.Swap(true)
		if !s.phoneSession(spec) {
			run.mu.Unlock()
			return
		}
		switch {
		case len(run.people) > 0:
			s.ClearTimeout()
		case s.callerSeen.Load():
			// Voice was stopped and started again after the caller hung up.
			s.SetTimeout(hangupTimeout, TimeoutHangup)
		case first && spec.Phone != nil:
			s.SetTimeout(startTimeout(spec.Phone), TimeoutStart)
		}
	}
	run.mu.Unlock()
	if notifyAlone != nil {
		notifyAlone()
	}
}

// startTimeout is how long a phone session waits for anybody to join its call before it ends.
func startTimeout(phone *PhoneSpec) time.Duration {
	if phone.VendorCallID != "" {
		return outboundStartTimeout
	}
	return inboundStartTimeout
}

// hearCaller keeps the number of the first phone caller to join the session's call, the line
// itself aside, for a card that waits for them (awaitCaller). An empty number is nobody: the
// session closed before a caller joined (Session.close).
func (s *Session) hearCaller(number string) {
	s.callerMu.Lock()
	defer s.callerMu.Unlock()
	if s.callerHeard == nil {
		s.callerHeard = make(chan struct{})
	}
	select {
	case <-s.callerHeard:
	default:
		s.caller = number
		close(s.callerHeard)
	}
}

// awaitCaller is the number of the first phone caller to join the session's call, waiting
// for one until ctx is done. Empty when none joined by then.
func (s *Session) awaitCaller(ctx context.Context) string {
	s.callerMu.Lock()
	if s.callerHeard == nil {
		s.callerHeard = make(chan struct{})
	}
	heard := s.callerHeard
	s.callerMu.Unlock()
	select {
	case <-heard:
	case <-ctx.Done():
		return ""
	}
	s.callerMu.Lock()
	defer s.callerMu.Unlock()
	return s.caller
}

// isAgent reports whether a participant is the agent itself under another user, such as
// the "-video" one a Python agent with video processors joins: they are nobody to talk to.
func isAgent(agentUserID string, p stt.Participant) bool {
	return p.UserID == agentUserID || strings.HasPrefix(p.UserID, agentUserID+"-")
}

// CallerJoined reports whether a phone caller has been in the session's call: on a call the
// router placed, the person rung has picked up.
func (s *Session) CallerJoined() bool {
	return s.callerSeen.Load()
}
