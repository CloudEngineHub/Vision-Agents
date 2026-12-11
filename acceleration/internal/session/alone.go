package session

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

const (
	// defaultAloneTimeout is how long the agent may be the only participant connected to a
	// voice call before the router verifies via Stream's API and ends the call.
	defaultAloneTimeout = 2 * time.Minute
	// defaultAlonePollInterval is how often the router checks Stream's call state while it
	// believes at least one non-agent participant is connected, catching missed leave events.
	defaultAlonePollInterval = time.Minute
	// defaultAloneRetryInterval is how long the router waits before retrying Stream's call
	// state verification after a transient error.
	defaultAloneRetryInterval = 30 * time.Second
	// aloneQueryTimeout bounds a single QueryCallParticipants verification request.
	aloneQueryTimeout = 10 * time.Second
)

// armedTimer is a replaceable time.AfterFunc timer guarded by a caller-held mutex.
// Stopping or re-arming increments gen so a callback already firing ignores stale ticks.
type armedTimer struct {
	timer *time.Timer
	gen   uint64
}

func (t *armedTimer) arm(d time.Duration, fn func(gen uint64)) {
	t.stop()
	gen := t.gen
	t.timer = time.AfterFunc(d, func() { fn(gen) })
}

func (t *armedTimer) stop() {
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.gen++
}

func (t *armedTimer) current(gen uint64) bool {
	return gen == t.gen
}

type aloneTimings struct {
	timeout    time.Duration
	pollEvery  time.Duration
	retryAfter time.Duration
}

// voiceIdle tracks voice conversation inactivity and pauses while the agent is busy.
// All fields are guarded by Session.mu.
type voiceIdle struct {
	timeout    time.Duration
	active     bool
	responding bool
	tools      int
	tasks      map[string]struct{}
	anonTasks  int
	timer      armedTimer
}

func (i *voiceIdle) busy() bool {
	return i.responding || i.tools > 0 || len(i.tasks) > 0 || i.anonTasks > 0
}

func (i *voiceIdle) reset() {
	i.active = false
	i.responding = false
	i.tools = 0
	i.tasks = nil
	i.anonTasks = 0
	i.timer.stop()
}

func (i *voiceIdle) addTask(id string) {
	if id == "" {
		i.anonTasks++
		return
	}
	if i.tasks == nil {
		i.tasks = map[string]struct{}{}
	}
	i.tasks[id] = struct{}{}
}

func (i *voiceIdle) doneTask(id string) {
	if id != "" {
		delete(i.tasks, id)
	} else if i.anonTasks > 0 {
		i.anonTasks--
	}
}

// CallSnapshot is who Stream's Video API reports is connected to a call right now.
type CallSnapshot struct {
	// Ended is true when the call no longer exists (404) or its session has ended.
	Ended        bool
	Participants []stt.Participant
	Anonymous    int
}

// CallParticipants queries who is currently connected to a Stream call.
type CallParticipants func(ctx context.Context, callType, callID string) (CallSnapshot, error)

// streamCallParticipants queries Stream's Video QueryCallParticipants API for the connected
// participants of a call. A 404 or an ended call/session is reported as Ended rather than an
// error.
func streamCallParticipants(client *getstream.Stream) CallParticipants {
	return func(ctx context.Context, callType, callID string) (CallSnapshot, error) {
		got, err := client.Video().QueryCallParticipants(ctx, callID, callType, &getstream.QueryCallParticipantsRequest{})
		if err != nil {
			if refused, ok := errors.AsType[*getstream.StreamError](err); ok && refused.StatusCode == http.StatusNotFound {
				return CallSnapshot{Ended: true}, nil
			}
			return CallSnapshot{}, stack.Wrap(err)
		}
		if got == nil || got.Data.Call.EndedAt != nil || (got.Data.Call.Session != nil && got.Data.Call.Session.EndedAt != nil) {
			return CallSnapshot{Ended: true}, nil
		}
		participants := make([]stt.Participant, 0, len(got.Data.Participants))
		for _, p := range got.Data.Participants {
			participants = append(participants, stt.Participant{
				ID:     p.UserSessionID,
				UserID: p.User.ID,
			})
		}
		anonymous := 0
		if got.Data.Call.Session != nil && got.Data.Call.Session.AnonymousParticipantCount > 0 {
			anonymous = got.Data.Call.Session.AnonymousParticipantCount
		}
		if extra := got.Data.TotalParticipants - len(participants); extra > anonymous {
			anonymous = extra
		}
		return CallSnapshot{
			Participants: participants,
			Anonymous:    anonymous,
		}, nil
	}
}

type alonePhase int

const (
	// phaseAloneCheck waits for the alone timeout to elapse, then verifies via API before
	// ending the call.
	phaseAloneCheck alonePhase = iota
	// phasePoll periodically verifies via API while local state believes someone else is
	// connected, catching missed ParticipantLeft events.
	phasePoll
)

// aloneMonitor watches one active voice run and ends the call if only the agent is connected
// for timeout straight, always verifying against Stream's Video API before ending so a missed
// join event cannot end an active call and a missed leave event cannot leave the agent stuck.
type aloneMonitor struct {
	session     *Session
	run         *presence
	callType    string
	callID      string
	agentUserID string
	query       CallParticipants
	timings     aloneTimings

	mu         sync.Mutex
	stopped    bool
	generation uint64
	phase      alonePhase
	timer      armedTimer
	checking   bool
}

func newAloneMonitor(s *Session, run *presence, spec Spec) *aloneMonitor {
	if run == nil || s.callParticipants == nil || spec.CallID == "" || spec.Edge != nil || s.alone.timeout < 0 {
		return nil
	}
	timings := aloneTimings{
		timeout:    cmp.Or(s.alone.timeout, defaultAloneTimeout),
		pollEvery:  defaultAlonePollInterval,
		retryAfter: defaultAloneRetryInterval,
	}
	if s.alone.pollEvery > 0 {
		timings.pollEvery = s.alone.pollEvery
	}
	if s.alone.retryAfter > 0 {
		timings.retryAfter = s.alone.retryAfter
	}
	return &aloneMonitor{
		session:     s,
		run:         run,
		callType:    spec.CallType,
		callID:      spec.CallID,
		agentUserID: spec.UserID,
		query:       s.callParticipants,
		timings:     timings,
	}
}

// setOccupied transitions the monitor between periodic verification (hasPeople) and the alone
// countdown (!hasPeople), serializing setIdleActive under a.mu against verify. The initial
// startup call (bumpGen=false) is a no-op if a live join/leave event already won a.mu.
func (a *aloneMonitor) setOccupied(hasPeople, bumpGen bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped || (!bumpGen && a.generation > 0) {
		return
	}
	if bumpGen {
		a.generation++
	}
	a.armPhaseLocked(hasPeople)
}

func (a *aloneMonitor) armPhaseLocked(hasPeople bool) {
	if hasPeople {
		a.phase = phasePoll
		a.timer.arm(a.timings.pollEvery, a.onTimer)
	} else {
		a.phase = phaseAloneCheck
		a.timer.arm(a.timings.timeout, a.onTimer)
	}
	a.session.setIdleActive(hasPeople)
}

// stop cancels any pending timer and prevents any in-flight verification from acting.
func (a *aloneMonitor) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	a.timer.stop()
}

func (a *aloneMonitor) onTimer(gen uint64) {
	a.mu.Lock()
	if a.stopped || !a.timer.current(gen) || a.checking {
		a.mu.Unlock()
		return
	}
	a.checking = true
	runGen := a.generation
	phase := a.phase
	a.mu.Unlock()

	goroutine.Go(a.session.ctx, func() {
		a.verify(a.session.ctx, runGen, phase)
	})
}

func (a *aloneMonitor) verify(ctx context.Context, gen uint64, phase alonePhase) {
	queryCtx, cancel := context.WithTimeout(ctx, aloneQueryTimeout)
	snapshot, err := a.query(queryCtx, a.callType, a.callID)
	cancel()

	spec := a.session.Spec()
	var end func(EndReason)

	a.mu.Lock()
	a.checking = false
	if a.stopped || a.generation != gen {
		a.mu.Unlock()
		return
	}
	if err != nil {
		a.session.logger.Warn("could not verify call participants for alone check",
			"session", a.session.id, "call", a.callID, "error", err)
		delay := a.timings.pollEvery
		if phase == phaseAloneCheck {
			delay = a.timings.retryAfter
		}
		a.timer.arm(delay, a.onTimer)
		a.mu.Unlock()
		return
	}

	others := nonAgentParticipants(a.agentUserID, snapshot.Participants)
	if !snapshot.Ended && (len(others) > 0 || snapshot.Anonymous > 0) {
		a.run.reconcilePeople(a.session, spec, others)
		a.armPhaseLocked(true)
		a.mu.Unlock()
		return
	}

	// Nobody else is connected according to Stream's API.
	a.run.reconcilePeople(a.session, spec, nil)
	if !snapshot.Ended && phase != phaseAloneCheck {
		// Periodic poll caught a missed ParticipantLeft: start the full alone timeout now.
		a.armPhaseLocked(false)
		a.mu.Unlock()
		return
	}
	a.stopped = true
	a.timer.stop()
	end = a.session.end
	a.mu.Unlock()

	if end != nil {
		end(TimeoutAlone)
	}
}

func nonAgentParticipants(agentUserID string, participants []stt.Participant) []stt.Participant {
	var others []stt.Participant
	for _, p := range participants {
		if !isAgent(agentUserID, p) {
			others = append(others, p)
		}
	}
	return others
}

// startVoiceLimits begins the max-duration timer, alone-in-call monitor, and idle tracking
// for an active voice run after Join succeeds.
func (s *Session) startVoiceLimits(run *presence, spec Spec) {
	s.mu.Lock()
	if s.state != Closing && s.state != Ended {
		s.voiceStartedAt = time.Now()
		s.maxDurationTimer.stop()
		if s.maxDuration > 0 {
			s.maxDurationTimer.arm(s.maxDuration, s.maxDurationExpired)
		}
	}
	s.mu.Unlock()

	if spec.Edge != nil {
		s.setIdleActive(true)
		return
	}
	if run == nil {
		return
	}
	monitor := newAloneMonitor(s, run, spec)
	run.mu.Lock()
	if run.retired {
		run.mu.Unlock()
		return
	}
	run.alone = monitor
	hasPeople := len(run.people) > 0
	if monitor == nil && hasPeople {
		s.setIdleActive(true)
	}
	run.mu.Unlock()
	if monitor != nil {
		monitor.setOccupied(hasPeople, false)
	}
}

// stopVoiceLimits clears voice-only timers when a session moves back to text.
func (s *Session) stopVoiceLimits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.voiceStartedAt = time.Time{}
	s.maxDurationTimer.stop()
	s.idle.reset()
}

// SetMaxDuration updates the voice call's maximum duration limit. Zero means unlimited (cancels
// any active timer). When voice is running and the new limit is already exceeded, the session
// ends immediately.
func (s *Session) SetMaxDuration(d time.Duration) {
	s.setMaxDuration(d, true)
}

func (s *Session) setMaxDuration(d time.Duration, rearm bool) {
	if d < 0 {
		return
	}
	seconds := int(d / time.Second)

	s.labelMu.Lock()
	s.spec.Limits.MaxDurationSeconds = &seconds
	s.labelMu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == Closing || s.state == Ended {
		return
	}
	s.maxDuration = d
	if !rearm {
		return
	}
	s.maxDurationTimer.stop()
	if !s.voiceStartedAt.IsZero() && d > 0 {
		s.maxDurationTimer.arm(max(d-time.Since(s.voiceStartedAt), 0), s.maxDurationExpired)
	}
}

// MaxDurationSeconds reports the active voice duration limit in seconds (0 = unlimited), or nil
// for a text-only session when neither the session nor its agent config set one.
func (s *Session) MaxDurationSeconds() *int {
	s.labelMu.Lock()
	text := s.spec.Text
	explicit := s.spec.Limits.MaxDurationSeconds
	s.labelMu.Unlock()

	s.mu.Lock()
	d := s.maxDuration
	s.mu.Unlock()

	if text && explicit == nil {
		return nil
	}
	seconds := int(d / time.Second)
	return &seconds
}

func (s *Session) maxDurationExpired(gen uint64) {
	s.commandMu.Lock()
	s.mu.Lock()
	if s.state == Closing || s.state == Ended || !s.maxDurationTimer.current(gen) || s.voiceStartedAt.IsZero() {
		s.mu.Unlock()
		s.commandMu.Unlock()
		return
	}
	s.maxDurationTimer.timer = nil
	end := s.end
	s.mu.Unlock()
	s.commandMu.Unlock()
	if end != nil {
		end(TimeoutMaxDuration)
	}
}

// setIdleActive enables or disables the voice idle timer. Active when a non-agent participant
// is on the call (or on a direct audio socket) and stopped when nobody is present or voice stops.
// No-op when the active state has not changed so periodic aloneMonitor polls do not reset the timer.
func (s *Session) setIdleActive(active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == Closing || s.state == Ended || !s.inVoice || s.idle.timeout <= 0 {
		s.idle.active = false
		s.idle.timer.stop()
		return
	}
	if s.idle.active == active {
		return
	}
	s.idle.active = active
	if !active {
		s.idle.timer.stop()
		return
	}
	if !s.idle.busy() {
		s.idle.timer.arm(s.idle.timeout, s.idleExpired)
	}
}

func isIdleActivity(event Event) bool {
	switch event.(type) {
	case agent.Responding, agent.Responded, agent.Interrupted,
		agent.Delegated, agent.TaskSettled, agent.TaskCancelled,
		agent.ToolStarted, agent.ToolUpdated, agent.ToolApprovalDecided, agent.ToolRan,
		agent.SpeechStarted, agent.SpeechStopped,
		agent.Hearing, agent.Heard,
		agent.ResponseDelta, agent.Said, agent.Speaking, agent.Spoke:
		return true
	default:
		return false
	}
}

// observeIdle resets or pauses the voice idle timer on conversation activity.
func (s *Session) observeIdle(event Event) {
	if !isIdleActivity(event) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == Closing || s.state == Ended || !s.inVoice || s.idle.timeout <= 0 {
		return
	}
	switch e := event.(type) {
	case agent.Responding:
		s.idle.responding = true
	case agent.Responded, agent.Interrupted:
		s.idle.responding = false
	case agent.Delegated:
		s.idle.addTask(e.TaskID)
	case agent.TaskSettled:
		s.idle.doneTask(e.TaskID)
	case agent.TaskCancelled:
		s.idle.doneTask(e.TaskID)
	case agent.ToolStarted:
		s.idle.tools++
	case agent.ToolRan:
		if s.idle.tools > 0 {
			s.idle.tools--
		}
	}
	if s.idle.busy() {
		s.idle.timer.stop()
	} else if s.idle.active {
		s.idle.timer.arm(s.idle.timeout, s.idleExpired)
	}
}

func (s *Session) idleExpired(gen uint64) {
	s.commandMu.Lock()
	s.mu.Lock()
	if s.state == Closing || s.state == Ended || !s.idle.timer.current(gen) || !s.idle.active || s.idle.busy() {
		s.mu.Unlock()
		s.commandMu.Unlock()
		return
	}
	s.idle.timer.timer = nil
	end := s.end
	s.mu.Unlock()
	s.commandMu.Unlock()
	if end != nil {
		end(TimeoutIdle)
	}
}
