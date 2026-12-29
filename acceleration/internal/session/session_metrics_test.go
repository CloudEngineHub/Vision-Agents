package session

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// Every reason router_session_ends_total documents, with its failed, fault and stage labels.
// Written out rather than read from EndReasons, so a reason added, dropped or reclassed there
// fails here.
var documentedEnds = map[EndReason][3]string{
	"agent_hangup":           {"false", "none", "conversation"},
	"transferred":            {"false", "none", "conversation"},
	"hangup":                 {"false", "caller", "conversation"},
	"alone":                  {"false", "caller", "conversation"},
	"max_duration":           {"false", "none", "conversation"},
	"idle":                   {"false", "caller", "conversation"},
	"start":                  {"true", "carrier", "ringing"},
	"unanswered":             {"false", "caller", "ringing"},
	"voicemail":              {"false", "none", "ringing"},
	"closed":                 {"false", "none", "conversation"},
	"shutdown":               {"false", "router", "conversation"},
	"create_failed":          {"true", "router", "starting"},
	"create_vendor_failed":   {"true", "vendor", "starting"},
	"create_config_refused":  {"true", "customer_config", "starting"},
	"create_no_credit":       {"true", "customer_credit", "starting"},
	"create_no_video":        {"true", "customer_config", "starting"},
	"create_no_call_type":    {"true", "customer_config", "starting"},
	"create_no_channel_type": {"true", "customer_config", "starting"},
	"agent_failed":           {"true", "router", "conversation"},
	"model_failed":           {"true", "vendor", "conversation"},
	"model_config_refused":   {"true", "customer_config", "conversation"},
	"model_no_credit":        {"true", "customer_credit", "conversation"},
}

// series is the value of the default registry's series name with labels, and whether it
// exists. Read from the registry /metrics serves, so a metric registered elsewhere, or not
// at all, is not read.
func (s *SessionSuite) series(name string, labels map[string]string) (float64, bool) {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			got := map[string]string{}
			for _, pair := range metric.GetLabel() {
				got[pair.GetName()] = pair.GetValue()
			}
			if len(got) != len(labels) {
				continue
			}
			matches := true
			for key, value := range labels {
				matches = matches && got[key] == value
			}
			if !matches {
				continue
			}
			if metric.GetGauge() != nil {
				return metric.GetGauge().GetValue(), true
			}
			return metric.GetCounter().GetValue(), true
		}
	}
	return 0, false
}

// active is router_sessions_active.
func (s *SessionSuite) active() float64 {
	value, ok := s.series("router_sessions_active", map[string]string{})
	s.Require().True(ok, "router_sessions_active is not served")
	return value
}

// ends is router_session_ends_total for reason, under the labels the documented set gives it.
func (s *SessionSuite) ends(reason EndReason) float64 {
	labels, documented := documentedEnds[reason]
	s.Require().True(documented, "%s is not a documented reason", reason)
	value, ok := s.series("router_session_ends_total", map[string]string{
		"reason": string(reason), "failed": labels[0], "fault": labels[1], "stage": labels[2],
	})
	s.Require().True(ok, "no series for %s with %v", reason, labels)
	return value
}

// allEnds is every documented reason's count.
func (s *SessionSuite) allEnds() map[EndReason]float64 {
	counts := map[EndReason]float64{}
	for reason := range documentedEnds {
		counts[reason] = s.ends(reason)
	}
	return counts
}

// endedOnce checks that, since before, the session ends counted are one under reason and
// none under any other.
func (s *SessionSuite) endedOnce(before map[EndReason]float64, reason EndReason) {
	s.eventually(func() bool { return s.ends(reason) == before[reason]+1 }, "the end was not counted under "+string(reason))
	after := s.allEnds()
	for other, count := range after {
		want := before[other]
		if other == reason {
			want++
		}
		s.Equal(want, count, "ends counted under %s", other)
	}
}

// endsAs checks that created's end is counted once under reason, and that its row keeps it.
func (s *SessionSuite) endsAs(created *Session, before map[EndReason]float64, reason EndReason) {
	s.endedOnce(before, reason)
	s.Equal(reason, created.kept(), "the reason the row keeps")
}

func (s *SessionSuite) TestASessionClosedByItsCallerIsActiveUntilThenAndEndsOnceAsClosed() {
	// Catches a session the gauge never counts, or a close that leaves it counted or counts
	// its end twice when it is closed again.
	s.manages()
	active, before := s.active(), s.allEnds()

	created := s.joins(Spec{Origin: OriginBackend})
	s.Equal(active+1, s.active(), "a held session is not counted")

	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.Require().NoError(created.Close())

	s.Equal(active, s.active(), "a closed session is still counted")
	s.endsAs(created, before, EndClosed)
}

func (s *SessionSuite) TestAPhoneSessionNobodyJoinedEndsAsAFailedStart() {
	// Catches a timeout's end left uncounted, or counted as a normal end.
	s.manages()
	active, before := s.active(), s.allEnds()

	created := s.rings(outbound())
	s.timedOut(created)

	s.Equal(active, s.active(), "a timed out session is still counted")
	s.endsAs(created, before, TimeoutStart)
}

func (s *SessionSuite) TestAPhoneSessionTheCallerLeftEndsAsAHangup() {
	s.manages()
	active, before := s.active(), s.allEnds()

	created := s.rings(inbound(), caller)
	s.settles(created)
	s.call().leaves(caller)
	s.timedOut(created)

	s.Equal(active, s.active())
	s.endsAs(created, before, TimeoutHangup)
}

func (s *SessionSuite) TestASessionItsAgentHungUpEndsAsTheAgentsHangup() {
	// Catches the hang-up path, which closes off the agent's goroutine, missing its decrement.
	s.hangingUp()
	active, before := s.active(), s.allEnds()

	created := s.joins(Spec{Origin: OriginBackend, ID: "session-1", CallID: "their-call", ConfigID: "cfg-1", Calls: endsCalls()})
	s.hangsUp(created)

	s.eventually(func() bool { return s.active() == active }, "a hung up session is still counted")
	s.endsAs(created, before, EndAgentHangup)
}

func (s *SessionSuite) TestASessionThatLeftAVoicemailEndsAsVoicemail() {
	s.manages()
	active, before := s.active(), s.allEnds()

	created := s.rings(leavesVoicemail("Hi Ali, this is Northwind Dental."), caller)
	s.settles(created)
	s.True(s.manager.Machine("acme", created.ID(), phone.MachineGreetingEnded))
	s.endedForVoicemail(created)

	s.eventually(func() bool { return s.active() == active }, "a session that left a voicemail is still counted")
	s.endsAs(created, before, EndVoicemail)
}

func (s *SessionSuite) TestAPlacedCallNobodyAnsweredEndsAsUnansweredAndNoFailure() {
	s.manages()
	active, before := s.active(), s.allEnds()

	created := s.rings(outbound())
	s.settles(created)
	s.True(s.manager.EndUnanswered("acme", created.ID()))

	s.Equal(Ended, created.State())
	s.Equal(active, s.active())
	s.endsAs(created, before, TimeoutUnanswered)
}

func (s *SessionSuite) TestTheSessionAnAgentLeftBehindEndsAsClosedAndItsSuccessorIsCounted() {
	// Catches a session taken off the map without closing (supersede) left counted, which a
	// restarted agent would leave behind on every restart.
	s.manages()
	active, before := s.active(), s.allEnds()

	left := s.joins(Spec{Origin: OriginBackend, CallID: "call-1"})
	s.joins(Spec{Origin: OriginBackend, CallID: "call-1"})

	s.Equal(Ended, left.State())
	s.Equal(active+1, s.active(), "both sessions are counted, or neither")
	s.endsAs(left, before, EndClosed)
}

func (s *SessionSuite) TestShutdownEndsEverySessionAsShutdown() {
	s.manages()
	active, before := s.active(), s.allEnds()
	first := s.joins(Spec{Origin: OriginBackend, CallID: "call-1"})
	s.joins(Spec{Origin: OriginBackend, CallID: "call-2", CustomerID: "other"})

	s.Require().NoError(s.manager.Shutdown())

	s.Equal(active, s.active(), "a session the shutdown ended is still counted")
	s.Equal(EndShutdown, first.kept(), "the reason the row keeps")
	s.Equal(before["shutdown"]+2, s.ends("shutdown"))
	s.Equal(before["closed"], s.ends("closed"), "a shutdown was counted as a caller's close")
}

func (s *SessionSuite) TestASessionWhoseCallRefusedTheAgentEndsOnceAsAFailedCreate() {
	// Catches a create that fails after the session existed going uncounted, or counted a
	// second time by its own close.
	s.manages()
	active, before := s.active(), s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CallID: "call-1", CustomerID: "acme", Edge: refusedEdge{newQuietEdge()},
		LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
	})
	s.Require().ErrorContains(err, "the call refused the agent")

	s.Equal(active, s.active(), "a session never held is counted")
	s.endedOnce(before, "create_failed")
}

func (s *SessionSuite) TestASessionWhoseCallRefusedTheAgentForNoVideoEndsAsACreateWithNoVideo() {
	// Catches a call the customer's app cannot hold, its server running no video, counted as a
	// failure of the router's own.
	s.manages()
	active, before := s.active(), s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CallID: "call-1", CustomerID: "acme", Edge: noVideoEdge{newQuietEdge()},
		LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
	})
	s.Require().ErrorIs(err, agent.ErrNoVideo)

	s.Equal(active, s.active(), "a session never held is counted")
	s.endedOnce(before, EndCreateNoVideo)
}

func (s *SessionSuite) TestARefusedSpecIsNoSessionEnd() {
	// Catches a request refused before any session existed counted as a session that failed.
	s.manages()
	before := s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency"})
	s.Require().Error(err)

	s.Equal(before, s.allEnds())
}

func (s *SessionSuite) TestMovingASessionOntoACallAndOffItEndsNothing() {
	// Catches the agent swap, which closes one agent and builds another, counted as a session
	// end, or as the agent dropping out.
	s.manages()
	active, before := s.active(), s.allEnds()
	created := s.writes(Spec{Origin: OriginBackend})

	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().NoError(created.StopVoice(s.ctx))

	s.Equal(active+1, s.active())
	s.Equal(before, s.allEnds(), "moving the session counted an end")
	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.endedOnce(before, "closed")
}

func (s *SessionSuite) TestASessionWhoseSpeechModelDroppedOutEndsAtTheHangupTimeoutAsAFailedModel() {
	// Catches a session that is not a phone session held open after its agent left the call
	// by itself, with nothing but its caller to end it, an end sooner than the hangup timeout
	// that leaves no time to start voice again, a row keeping a reason other than the
	// failure counted, and an end set by a start timeout in place of the hangup timeout.
	speech := s.dropsOut()
	s.manages()
	// The start timeouts are far past the hangup timeout, so only the hangup timeout can end it.
	inbound, outbound := inboundStartTimeout, outboundStartTimeout
	inboundStartTimeout, outboundStartTimeout = time.Hour, time.Hour
	s.T().Cleanup(func() { inboundStartTimeout, outboundStartTimeout = inbound, outbound })
	active, before := s.active(), s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")

	speech.fail()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")

	never(s.T(), func() bool { return created.State() == Ended }, hangupTimeout/2, 5*time.Millisecond,
		"the session ended with its agent, leaving no time to start voice again")
	s.timedOut(created)
	s.Equal(active, s.active())
	s.endsAs(created, before, EndModelFailed)
}

func (s *SessionSuite) TestRestartingVoiceAfterTheAgentLeftKeepsTheSession() {
	// Catches the timeout an agent that left by itself set still ending the session after
	// voice was stopped and started again on it, with another agent on the call.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	speech.fail()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")

	speech.gone.Store(false)
	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().Len(s.edges, 2, "voice did not start on a new agent")
	s.False(s.call().gone(), "the new agent left the call")

	s.outlivesPhoneTimeouts(created)
	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.endsAs(created, before, EndModelFailed)
}

func (s *SessionSuite) TestASessionWhoseSpeechModelClosedBeforeAnybodyJoinedEndsAsAlone() {
	// Catches two defects. The router counts a session whose caller never came as a router failure.
	// The session ends sooner than the hangup timeout, so there is no time to start voice again.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)

	speech.finish()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")

	never(s.T(), func() bool { return created.State() == Ended }, hangupTimeout/2, 5*time.Millisecond,
		"the session ended with its agent, so there was no time to start voice again")
	s.timedOut(created)
	s.endsAs(created, before, TimeoutAlone)
}

func (s *SessionSuite) TestASessionWhoseSpeechModelClosedAfterAVisitorLeftEndsAsAFailedAgent() {
	// Catches a defect: the router judges a session by who is in the call when its agent leaves.
	// The router must judge it by whether anybody ever came.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.rings(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"}, visitor)
	events := s.watches(created)
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)
	s.call().leaves(visitor)
	s.saw(events, visitor, false)

	speech.finish()

	s.timedOut(created)
	s.endsAs(created, before, EndAgentFailed)
}

func (s *SessionSuite) TestTheIdleTimerOfAnEmptyCallDoesNotEndAsAloneASessionWhoseAgentFailed() {
	// Catches a defect: the idle timer expires during the agent hangup timeout, so the session
	// ends as alone and the failure is not counted.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.rings(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"}, visitor)
	events := s.watches(created)
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)
	s.call().leaves(visitor)
	s.saw(events, visitor, false)

	speech.finish()
	// agentLeft is set after consume stops the idle timer, so the short timeout below cannot
	// expire before the stop.
	s.eventually(func() bool { return created.agentLeft.Load() }, "the session did not see the agent leave")
	setTestIdleTimeout(created, testTimeout)

	s.timedOut(created)
	s.Equal(EndAgentFailed, created.kept(), "the end reason in the row must be EndAgentFailed")
	s.eventually(func() bool { return s.ends(EndAgentFailed) == before[EndAgentFailed]+1 },
		"the end was not counted under "+string(EndAgentFailed))
	s.Equal(before[TimeoutAlone], s.ends(TimeoutAlone), "the end was counted under alone")
}

func (s *SessionSuite) TestASessionAVisitorLeftBeforeVoiceRestartedEndsAsAFailedAgent() {
	// Catches a defect: the router judges a session only by the voice run that is on when its
	// agent leaves. A visitor who was in the call in an earlier run must count.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.rings(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"}, visitor)
	events := s.watches(created)
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)
	s.call().leaves(visitor)
	s.saw(events, visitor, false)
	speech.mu.Lock()
	first := speech.current
	speech.mu.Unlock()

	s.present = nil
	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().Len(s.edges, 2, "voice did not start on a new agent")
	s.eventually(func() bool {
		speech.mu.Lock()
		defer speech.mu.Unlock()
		return speech.current != first
	}, "voice did not open a new speech-to-speech model")
	s.settles(created)
	speech.finish()

	s.timedOut(created)
	s.endsAs(created, before, EndAgentFailed)
}

func (s *SessionSuite) TestAPhoneSessionWhoseSpeechModelClosedBeforeAnybodyJoinedEndsAsAFailedAgent() {
	// Catches a defect: the router counts a phone session as a session whose caller never came.
	// The caller of a phone session can still ring.
	speech := s.dropsOut()
	s.manages()
	inbound, outbound := inboundStartTimeout, outboundStartTimeout
	inboundStartTimeout, outboundStartTimeout = time.Hour, time.Hour
	s.T().Cleanup(func() { inboundStartTimeout, outboundStartTimeout = inbound, outbound })
	before := s.allEnds()
	created := s.rings(Spec{Origin: OriginBackend, Phone: &PhoneSpec{}, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)

	speech.finish()

	s.timedOut(created)
	s.endsAs(created, before, EndAgentFailed)
}

func (s *SessionSuite) TestASessionOnACallWithNoReportOfWhoCameEndsAsAFailedAgentWhenItsSpeechModelCloses() {
	// Catches a defect: the router counts a call with no report of who came as a call that nobody
	// came to. The router must end the session as a failed agent.
	speech := s.dropsOut()
	s.unattended = true
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")

	speech.finish()

	s.timedOut(created)
	s.endsAs(created, before, EndAgentFailed)
}

func (s *SessionSuite) TestRestartingVoiceAfterAnAgentNobodyJoinedStoppedKeepsTheSession() {
	// Catches a defect: the alone timeout of an agent that left a call nobody came to ends the
	// session. This happens after voice was stopped and started again on the session.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	s.settles(created)
	speech.finish()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")

	speech.gone.Store(false)
	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().Len(s.edges, 2, "voice did not start on a new agent")
	s.False(s.call().gone(), "the new agent left the call")

	s.outlivesPhoneTimeouts(created)
	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.endsAs(created, before, EndClosed)
}

func (s *SessionSuite) TestARestartedAgentThatAnsweredEndsItsSessionAsClosedNotAsTheDropBefore() {
	// Catches a session still counted as a failed agent at its end because an agent left it by
	// itself before voice was started again, after the new agent answered.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	speech.fail()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")

	speech.gone.Store(false)
	s.Require().NoError(created.StopVoice(s.ctx))
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Require().Len(s.edges, 2, "voice did not start on a new agent")
	created.replied.Store(true)

	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.endedOnce(before, "closed")
}

func (s *SessionSuite) TestStoppingVoiceKeepsATimeoutSetOnTheSession() {
	// Catches a timeout set on the session dropped once voice moves to another agent: only
	// the one an agent that left by itself set is over then.
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend})

	set := time.Now()
	created.SetTimeout(2*hangupTimeout, TimeoutHangup)
	s.Require().NoError(created.StopVoice(s.ctx))

	s.timedOut(created)
	s.GreaterOrEqual(time.Since(set), 2*hangupTimeout, "the timeout set on the session was moved")
}

func (s *SessionSuite) TestASessionWhoseSpeechModelDroppedOutBeforeItTimedOutEndsAsAFailedModel() {
	// Catches the timeout that ends a session after its agent dropped out counted in place of
	// the agent's failure, and the failure written over the reason the row keeps.
	speech := s.dropsOut()
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend, STSTarget: "en-low-latency"})
	s.eventually(func() bool { return speech.opened() }, "the speech-to-speech model was never opened")
	speech.fail()
	s.eventually(func() bool { return s.call().gone() }, "the agent did not leave the call")
	// The timeout set below replaces the one the agent leaving sets, not the other way round.
	s.eventually(func() bool {
		created.mu.Lock()
		defer created.mu.Unlock()
		return created.timeout != nil
	}, "the agent leaving set no timeout")

	created.SetTimeout(testTimeout, TimeoutHangup)
	s.timedOut(created)

	s.endedOnce(before, EndModelFailed)
	s.Equal(TimeoutHangup, created.kept(), "the row's end reason changed")
}

func (s *SessionSuite) TestASessionWhoseModelRefusedEveryTurnEndsAsAFailedModel() {
	// Catches a cascade agent whose model refuses every request, which keeps the call going
	// with nothing said, counted as a normal close.
	s.manages()
	active, before := s.active(), s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend})
	s.model.mu.Lock()
	s.model.refuses = errors.New("401 Unauthorized: invalid api key")
	s.model.mu.Unlock()

	s.refusedTo(created, "Hi, is anyone there?")
	s.refusedTo(created, "I want to move my appointment.")
	s.Equal(Live, created.State(), "a failed turn ended the session")

	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)

	s.Equal(active, s.active())
	s.endsAs(created, before, EndModelFailed)
}

func (s *SessionSuite) TestASessionWhoseFlowControllerAnsweredAfterEveryReplyFailedEndsAsAFailedModel() {
	// Catches the flow controller's request in a turn, answered after the reply's failed,
	// taken for a second provider answering the reply, so the apology the agent says counts
	// as an answer and the session as closed.
	s.flowGated = newGatedLLM()
	s.speculates = true
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend})
	s.model.mu.Lock()
	s.model.refuses = errors.New("401 Unauthorized: invalid api key")
	s.model.mu.Unlock()
	s.eventually(func() bool { return len(s.edges) > 0 }, "the session never joined its call")

	alice := stt.Participant{ID: "alice", Name: "Alice"}
	pcm := audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}
	for _, text := range []string{"Hi, is anyone there?", "I want to move my appointment."} {
		asked := len(s.model.requests())
		s.edges[len(s.edges)-1].inbound <- agent.InboundAudio{Participant: alice, Audio: pcm}
		s.ears.emitter.Send(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: text, Language: "en", Confidence: 1})
		s.eventually(func() bool { return len(s.model.requests()) > asked }, "the reply was never asked")
		s.eventually(func() bool {
			select {
			case <-s.flowGated.entered:
				return true
			default:
				return false
			}
		}, "the flow controller was never asked")
		said := len(s.voice.spoken())
		s.flowGated.answers(1)
		s.eventually(func() bool { return len(s.voice.spoken()) > said }, "the lost reply was never said")
		s.eventually(func() bool { return !created.Busy() }, "the refused turn never settled")
	}

	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)
	s.endsAs(created, before, EndModelFailed)
}

func (s *SessionSuite) TestASessionThatLostOneTurnAfterAnsweringEndsAsClosed() {
	// Catches a long call counted as failed over one turn its model lost.
	s.manages()
	before := s.allEnds()
	created := s.joins(Spec{Origin: OriginBackend})
	s.hears(created)
	s.model.mu.Lock()
	s.model.refuses = errors.New("the provider is down")
	s.model.mu.Unlock()
	s.refusedTo(created, "And can you send me a reminder?")

	closed, err := s.manager.Close(created.ID(), backend("acme"))
	s.Require().NoError(err)
	s.Require().True(closed)

	s.endsAs(created, before, EndClosed)
}

func (s *SessionSuite) TestTheEndOfASessionWhoseModelAnsweredNothing() {
	// Catches the reason that ends a session after its model failed every turn counted in
	// place of the failure, the lost reply the agent says taken for an answer, a greeting
	// taken for one, and a turn the injection screen refused or a voice failing taken for
	// a failure of the model.
	observed := func(events ...Event) *Session {
		session := &Session{}
		lost := ""
		for _, event := range events {
			session.observeTurn(event, &lost)
		}
		return session
	}
	ended := func(events ...Event) EndReason { return observed(events...).endLabel() }
	call := func(turn string, success bool, code string) Event {
		return agent.ModelCall{CallTiming: llm.CallTiming{Purpose: "reply", TurnID: turn, Success: success, ErrorCode: code}}
	}
	refused := agent.Error{Context: "llm", Err: errors.New("401 Unauthorized")}
	lostTurn := func(turn string) []Event {
		return []Event{call(turn, false, "create_failed"), refused, agent.Responded{TurnID: turn, Text: "Sorry, could you ask me that again?"}}
	}

	s.Equal(EndModelFailed, ended(lostTurn("turn-1")...), "a lost reply")

	hungUp := observed(append([]Event{agent.Said{TurnID: "say-1", Text: "Hi, how can I help?"}}, lostTurn("turn-1")...)...)
	hungUp.noteEnd(TimeoutHangup)
	s.Equal(EndModelFailed, hungUp.endLabel(), "the caller hanging up on a silent agent")

	greeted := append([]Event{agent.Responded{TurnID: "say-1", Text: "Hi there.", Purpose: agent.PurposeGreeting}}, lostTurn("turn-1")...)
	s.Equal(EndModelFailed, ended(greeted...), "a greeting written in a text session")

	s.Equal(EndModelFailed, ended(agent.Error{Context: "sts", Err: errors.New("the model went away")}), "a speech-to-speech model failing its turn")

	answered := append([]Event{call("turn-1", true, ""), agent.Responded{TurnID: "turn-1", Text: "Friday at ten."}}, lostTurn("turn-2")...)
	s.Equal(EndClosed, ended(answered...), "a lost turn after an answered one")

	retried := append([]Event{
		call("turn-1", false, "upstream_error"), call("turn-1", true, ""),
		agent.Responded{TurnID: "turn-1", Text: "Friday at ten."},
	}, lostTurn("turn-2")...)
	s.Equal(EndClosed, ended(retried...), "a turn a second provider answered")

	interrupted := append([]Event{
		call("turn-1", false, string(llm.StatusCancelled)), agent.Responded{TurnID: "turn-1", Text: "Friday at"},
	}, lostTurn("turn-2")...)
	s.Equal(EndClosed, ended(interrupted...), "a reply the caller cut short")

	s.Equal(EndClosed, ended(agent.Error{Context: "llm", Err: policy.ErrPromptInjection, TurnID: "turn-1"}), "a turn the screen refused")
	s.Equal(EndClosed, ended(agent.Error{Context: "tts", Err: errors.New("the voice is down")}), "a voice failing, which is no model's turn")
}

func (s *SessionSuite) TestACreateTurnedAwayIsNoFailedCreate() {
	// Catches a redelivered hook that lost the race for its session's id, or a create a
	// router shutting down turned away, counted as a session that failed to open: an alert
	// on failed="true" would fire on every redelivery and deploy.
	s.manages()
	before := s.allEnds()

	first := newJoiningEdge()
	opened := make(chan *Session, 1)
	go func() {
		created, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

			ID: "session-dup", CallID: "call-1", CustomerID: "acme", Edge: first,
			LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
		})
		s.NoError(err)
		opened <- created
	}()
	<-first.entered
	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		ID: "session-dup", CallID: "call-2", CustomerID: "acme",
		LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
	})
	s.Require().ErrorIs(err, ErrSessionExists)
	close(first.allowed)
	held := <-opened
	s.Require().NotNil(held)
	s.Equal(before, s.allEnds(), "the create that lost the race was counted")

	lost := make(chan error, 1)
	late := newJoiningEdge()
	go func() {
		_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

			CallID: "call-3", CustomerID: "acme", Edge: late,
			LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
		})
		lost <- err
	}()
	<-late.entered
	s.Require().NoError(s.manager.Shutdown())
	close(late.allowed)
	s.Require().ErrorContains(<-lost, "the manager is shut down")
	s.Equal(before["create_failed"], s.ends("create_failed"), "the create the shutdown turned away was counted")
	s.Equal(before["shutdown"]+1, s.ends("shutdown"))
}

// attendedJoiningEdge is a joiningEdge whose call has a participant in it.
type attendedJoiningEdge struct{ joiningEdge }

func (e attendedJoiningEdge) Attendance() <-chan agent.Attendance { return e.attending }

func (s *SessionSuite) TestACreateTurnedAwayIsNotCountedSilent() {
	// Catches a create the shutdown turned away, whose agent had joined a call with a caller
	// in it, counted no_inbound_audio: the session was never held, so no call was judged.
	s.manages()
	before := s.silences()

	late := attendedJoiningEdge{joiningEdge{quietEdge: newQuietEdge(visitor), entered: make(chan struct{}, 1), allowed: make(chan struct{})}}
	late.attended = true
	lost := make(chan error, 1)
	go func() {
		_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

			CallID: "call-3", CustomerID: "acme", Edge: late,
			LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency",
		})
		lost <- err
	}()
	<-late.entered
	s.Require().NoError(s.manager.Shutdown())
	close(late.allowed)
	s.Require().ErrorContains(<-lost, "the manager is shut down")

	s.Equal(before, s.silences())
}

func (s *SessionSuite) TestEveryEndSeriesIsADocumentedReason() {
	// Catches a reason outside the documented set, or one whose failed value moved, which a
	// dashboard or an alert would miss.
	s.manages()
	s.joins(Spec{Origin: OriginBackend, CallID: "call-1"})
	s.Require().NoError(s.manager.Shutdown())

	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	seen := map[EndReason][3]string{}
	for _, family := range families {
		if family.GetName() != "router_session_ends_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			s.Len(labels, 4, "the labels are reason, failed, fault and stage")
			seen[EndReason(labels["reason"])] = [3]string{labels["failed"], labels["fault"], labels["stage"]}
		}
	}
	s.Equal(documentedEnds, seen)
}

func (s *SessionSuite) TestASpeechModelNoVendorWouldStartEndsAsAVendorFailedCreate() {
	// Catches a vendor failing every candidate at the start counted as the router's own failure.
	s.speech = func() (sts.STS, error) { return nil, errors.New("503 Service Unavailable") }
	s.manages()
	before := s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency"})
	s.Require().ErrorContains(err, "503 Service Unavailable")

	s.endedOnce(before, EndCreateVendorFailed)
}

func (s *SessionSuite) TestASettingTheSpeechModelRefusedEndsAsARefusedCreate() {
	// Catches a vendor refusing the customer's setting counted as the vendor failing.
	s.speech = func() (sts.STS, error) { return nil, routing.Refused(errors.New("unknown voice: nova-x")) }
	s.manages()
	before := s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency"})
	s.Require().ErrorIs(err, routing.ErrRequest)

	s.endedOnce(before, EndCreateConfigRefused)
}

func (s *SessionSuite) TestASessionItsCustomerCannotPayForEndsAsACreateWithNoCredit() {
	// Catches a customer out of credit counted as the router or a vendor failing.
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.speechGate = refusingGate{err: fmt.Errorf("policy: the organization has no credit left: %w", policy.ErrNoCredits)}
	s.manages()
	before := s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency"})
	s.Require().ErrorIs(err, policy.ErrNoCredits)

	s.endedOnce(before, EndCreateNoCredit)
}

func (s *SessionSuite) TestWhoseFaultAFailureIs() {
	// Catches a failure put down to the wrong party: money that could not be checked taken for
	// money that ran out, a refused setting or a disallowed model taken for a vendor, or an error
	// that says nothing taken for one that does.
	for _, tc := range []struct {
		name  string
		err   error
		fault Fault
		known bool
	}{
		{"no credit", fmt.Errorf("routing: %w", policy.ErrNoCredits), FaultCustomerCredit, true},
		{"a spend limit", policy.ErrBudgetSpent, FaultCustomerCredit, true},
		{"a suspension", policy.ErrSuspended, FaultCustomerCredit, true},
		{"a spent daily limit", quota.ErrExhausted, FaultCustomerCredit, true},
		{"spend not shared", fmt.Errorf("policy: %w", policy.ErrSpendCheckUnavailable), FaultRouter, true},
		{"the playback queue", agent.ErrPlaybackFull, FaultRouter, true},
		{"a refused setting", routing.Refused(errors.New("unknown voice")), FaultCustomerConfig, true},
		{"a disallowed model", fmt.Errorf("routing: %w", routing.ErrModelNotAllowed), FaultCustomerConfig, true},
		{"every vendor failing", fmt.Errorf("stsrouter: %w", routing.ErrVendorsFailed), FaultVendor, true},
		{"an error that says nothing", errors.New("connection reset by peer"), "", false},
		{"no error", nil, "", false},
	} {
		fault, known := faultOf(tc.err)
		s.Equal(tc.fault, fault, tc.name)
		s.Equal(tc.known, known, tc.name)
	}
}

func (s *SessionSuite) TestTheEndOfASessionByWhoseFaultItsModelFailed() {
	// Catches a customer's refused key, a custom model or an empty balance counted as the
	// vendor's failure, an earlier failure the agent recovered from blamed for a later drop,
	// and the router's own playback failure put down to the vendor.
	ended := func(left bool, events ...Event) EndReason {
		session := &Session{}
		lost := ""
		for _, event := range events {
			session.observeTurn(event, &lost)
		}
		session.agentLeft.Store(left)
		return session.endLabel()
	}
	failed := func(turn, provider, code string) Event {
		return agent.ModelCall{CallTiming: llm.CallTiming{Purpose: "reply", TurnID: turn, Provider: provider, ErrorCode: code}}
	}
	gaveUp := agent.Error{Context: "llm", Err: errors.New("llmrouter: no fallback provider available")}

	s.Equal(EndModelConfigRefused, ended(false, failed("turn-1", "openai", routing.ErrorKeyRefused), gaveUp),
		"the customer's key refused, the deployment's not asked")
	s.Equal(EndModelConfigRefused, ended(false, failed("turn-1", routing.CustomProvider, "create_failed"), gaveUp),
		"the customer's own model failing")
	s.Equal(EndModelFailed, ended(false, failed("turn-1", "openai", routing.ErrorKeyRefused),
		failed("turn-1", "openai", "create_failed"), gaveUp), "the deployment's key failing after the customer's")
	s.Equal(EndModelFailed, ended(false, failed("turn-1", "openai", "create_failed"), gaveUp), "the vendor failing")
	s.Equal(EndClosed, ended(false, failed("turn-1", "openai", routing.ErrorKeyRefused),
		agent.ModelCall{CallTiming: llm.CallTiming{Purpose: "reply", TurnID: "turn-1", Provider: "openai", Success: true}},
		agent.Responded{TurnID: "turn-1", Text: "Friday at ten."}), "the deployment's key answering after the customer's was refused")
	s.Equal(EndModelNoCredit, ended(false, agent.Error{Context: "llm", Err: fmt.Errorf("routing: %w", policy.ErrNoCredits)}),
		"the turn refused for credit")
	s.Equal(EndModelConfigRefused, ended(false, failed("turn-1", "openai", "create_failed"),
		agent.Error{Context: "llm", Err: routing.Refused(errors.New("unknown tool"))}), "the error saying it was a setting")
	s.Equal(EndAgentFailed, ended(true, agent.Error{Context: "sts", Err: agent.ErrPlaybackFull}), "the playback queue filling")
	s.Equal(EndModelFailed, ended(true, agent.Error{Context: "sts", Err: errors.New("the model went away")}),
		"the speech-to-speech vendor dropping")
	s.Equal(EndAgentFailed, ended(true), "an agent leaving with no model failure")
	s.Equal(EndAgentFailed, ended(true, failed("turn-1", "openai", "create_failed"), failed("turn-1", "openai", ""),
		agent.ModelCall{CallTiming: llm.CallTiming{Purpose: "reply", TurnID: "turn-1", Success: true}},
		agent.Responded{TurnID: "turn-1", Text: "Friday at ten."}), "an agent leaving after a failure it answered past")
}

// turnEnd is the reason a session whose agent reported events, and left the call by itself
// when left, is counted under.
func turnEnd(left bool, events ...Event) EndReason {
	session := &Session{}
	lost := ""
	for _, event := range events {
		session.observeTurn(event, &lost)
	}
	session.agentLeft.Store(left)
	return session.endLabel()
}

// modelCall is one model request of a turn, made for purpose (the harness's reply, flow or
// subagent).
func modelCall(purpose, turn, provider string, success bool, code string) Event {
	return agent.ModelCall{CallTiming: llm.CallTiming{
		Purpose: purpose, TurnID: turn, Provider: provider, Success: success, ErrorCode: code,
	}}
}

func (s *SessionSuite) TestTheEndOfASessionWhoseTurnsAlsoAskedOtherModels() {
	// Catches the flow controller's or a subagent's request in a turn taken for a provider
	// answering the reply that failed, so a session whose every reply was lost on a refused
	// key counts as closed, and a flow controller's failed request taken for a lost reply, so
	// an answered turn does not count.
	refused := agent.Error{Context: "llm", Err: errors.New("401 Unauthorized: Incorrect API key provided")}
	answer := func(turn string) Event { return agent.Responded{TurnID: turn, Text: "Friday at ten."} }
	apology := func(turn string) Event {
		return agent.Responded{TurnID: turn, Text: "Sorry, something went wrong on my side. Could you ask me that again?"}
	}
	lostTurn := func(turn string) []Event {
		return []Event{modelCall("reply", turn, "openai", false, "create_failed"), refused, apology(turn)}
	}

	s.Equal(EndModelConfigRefused, turnEnd(false,
		modelCall("reply", "turn-1", routing.CustomProvider, false, "create_failed"),
		modelCall("flow", "turn-1", "deepseek", true, ""), refused, apology("turn-1"),
		modelCall("reply", "turn-2", routing.CustomProvider, false, "create_failed"),
		modelCall("flow", "turn-2", "deepseek", true, ""), refused, apology("turn-2"),
	), "the customer's own model refused every turn, the flow controller answering after it")
	s.Equal(EndModelConfigRefused, turnEnd(false,
		modelCall("reply", "turn-1", "openai", false, routing.ErrorKeyRefused),
		modelCall("flow", "turn-1", "gemini", true, ""), refused, apology("turn-1"),
	), "the customer's key refused, the flow controller answering after it")
	s.Equal(EndModelFailed, turnEnd(false,
		modelCall("reply", "turn-1", "openai", false, "create_failed"),
		modelCall("subagent", "turn-1", "openai", true, ""), refused, apology("turn-1"),
	), "a subagent answering after the reply failed")

	s.Equal(EndClosed, turnEnd(false, append([]Event{
		modelCall("reply", "turn-1", "openai", true, ""),
		modelCall("flow", "turn-1", "deepseek", false, "create_failed"), answer("turn-1"),
	}, lostTurn("turn-2")...)...), "the flow controller failing after the reply was written")
	s.Equal(EndClosed, turnEnd(false, append([]Event{
		modelCall("reply", "turn-1", "openai", true, ""),
		modelCall("subagent", "turn-1", "openai", false, "create_failed"), answer("turn-1"),
	}, lostTurn("turn-2")...)...), "a subagent failing in an answered turn")
}

func (s *SessionSuite) TestTheEndOfASessionTheOtherModelsCannotChange() {
	// Catches a change to the end of a session the flow controller's request never stood in
	// for a reply in: a reply failover, a lost reply with the flow controller asked before it
	// or failing, another turn's reply, and an agent leaving after a failure. The reasons are
	// what the session counted before the reply alone decided a lost turn.
	refused := agent.Error{Context: "llm", Err: errors.New("401 Unauthorized")}
	answer := func(turn string) Event { return agent.Responded{TurnID: turn, Text: "Friday at ten."} }
	apology := func(turn string) Event {
		return agent.Responded{TurnID: turn, Text: "Sorry, could you ask me that again?"}
	}

	s.Equal(EndClosed, turnEnd(false,
		modelCall("flow", "turn-1", "deepseek", true, ""),
		modelCall("reply", "turn-1", "openai", false, "upstream_error"),
		modelCall("reply", "turn-1", "anthropic", true, ""), answer("turn-1"),
	), "a second provider answering the reply the first failed")
	s.Equal(EndClosed, turnEnd(false,
		modelCall("flow", "turn-1", "deepseek", false, "upstream_error"),
		modelCall("reply", "turn-1", "openai", true, ""), answer("turn-1"),
		modelCall("reply", "turn-2", "openai", false, "create_failed"), refused, apology("turn-2"),
	), "the flow controller failing before the reply was written")
	s.Equal(EndClosed, turnEnd(false,
		modelCall("reply", "turn-1", "openai", false, "upstream_error"),
		modelCall("reply", "turn-1", "anthropic", true, ""), answer("turn-1"),
		modelCall("reply", "turn-2", "openai", false, "create_failed"), refused, apology("turn-2"),
	), "a turn lost after a failover answered one")
	s.Equal(EndModelConfigRefused, turnEnd(false,
		modelCall("reply", "turn-1", routing.CustomProvider, false, "create_failed"), refused, apology("turn-1"),
	), "the customer's own model failing with no flow controller")
	s.Equal(EndModelConfigRefused, turnEnd(false,
		modelCall("flow", "turn-1", "deepseek", true, ""),
		modelCall("reply", "turn-1", routing.CustomProvider, false, "create_failed"), refused, apology("turn-1"),
	), "the flow controller answering before the customer's own model failed")
	s.Equal(EndModelConfigRefused, turnEnd(false,
		modelCall("flow", "turn-1", "deepseek", false, "create_failed"),
		modelCall("reply", "turn-1", routing.CustomProvider, false, "create_failed"), refused, apology("turn-1"),
	), "the flow controller failing before the customer's own model failed")
	s.Equal(EndModelFailed, turnEnd(false,
		modelCall("reply", "turn-1", "openai", false, "create_failed"),
		modelCall("reply", "turn-2", "openai", true, ""), refused, apology("turn-1"),
	), "the next turn's reply answering before the lost one was said")
	s.Equal(EndModelFailed, turnEnd(true, modelCall("flow", "turn-1", "deepseek", false, "create_failed")),
		"the agent leaving after the flow controller failed")
}

func (s *SessionSuite) TestEveryEndReasonDeclaredIsInTheList() {
	// Catches an EndReason declared in timeout.go and left out of EndReasons, which the metric
	// would count with no fault or stage, with no series until it happens, and the API would not
	// list.
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, "timeout.go", nil, 0)
	s.Require().NoError(err)
	var declared []EndReason
	for _, decl := range parsed.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if named, ok := value.Type.(*ast.Ident); ok && named.Name == "EndReason" {
				literal, err := strconv.Unquote(value.Values[0].(*ast.BasicLit).Value)
				s.Require().NoError(err)
				declared = append(declared, EndReason(literal))
			}
		}
	}
	listed := make([]EndReason, 0, len(EndReasons))
	for _, info := range EndReasons {
		listed = append(listed, info.Reason)
		_, known := info.Reason.Info()
		s.True(known, info.Reason)
	}
	s.ElementsMatch(declared, listed)
	s.Len(declared, len(documentedEnds))
	_, known := EndReason("dropped").Info()
	s.False(known, "a value outside the list")
}

// refusingGate refuses every request with err.
type refusingGate struct{ err error }

func (g refusingGate) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{}, g.err
}

// joiningEdge is a call that the agent joins only once allowed, saying on entered that it
// is joining.
type joiningEdge struct {
	*quietEdge
	entered chan struct{}
	allowed chan struct{}
}

func newJoiningEdge() joiningEdge {
	return joiningEdge{quietEdge: newQuietEdge(), entered: make(chan struct{}, 1), allowed: make(chan struct{})}
}

func (e joiningEdge) Join(ctx context.Context) error {
	e.entered <- struct{}{}
	<-e.allowed
	return e.quietEdge.Join(ctx)
}

// refusedTo has somebody say text to a session on a call whose model refuses them: the
// model is asked, maybe more than once, and the turn settles.
func (s *SessionSuite) refusedTo(created *Session, text string) {
	s.eventually(func() bool { return len(s.edges) > 0 }, "the session never joined its call")
	alice := stt.Participant{ID: "alice", Name: "Alice"}
	asked := len(s.model.requests())
	pcm := audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}
	s.edges[len(s.edges)-1].inbound <- agent.InboundAudio{Participant: alice, Audio: pcm}
	s.ears.emitter.Send(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: text, Language: "en", Confidence: 1})
	s.eventually(func() bool { return len(s.model.requests()) > asked }, "the model was never asked")
	s.eventually(func() bool { return !created.Busy() }, "the refused turn never settled")
}

// refusedEdge is a call that will not have the agent.
type refusedEdge struct{ *quietEdge }

func (refusedEdge) Join(context.Context) error { return errors.New("the call refused the agent") }

// noVideoEdge is a call on a Stream server that runs no video.
type noVideoEdge struct{ *quietEdge }

func (noVideoEdge) Join(context.Context) error {
	return fmt.Errorf("streamedge: join agent:call-1: %w", agent.ErrNoVideo)
}

// droppingSpeech is a speech-to-speech model that fails once told to (fail), after which it
// cannot be opened again, so the agent leaves the call.
type droppingSpeech struct {
	mu      sync.Mutex
	current *sts.Emitter
	gone    atomic.Bool
}

// dropsOut routes native sessions to a droppingSpeech.
func (s *SessionSuite) dropsOut() *droppingSpeech {
	speech := &droppingSpeech{}
	s.speech = func() (sts.STS, error) {
		if speech.gone.Load() {
			return nil, errors.New("the model is unavailable")
		}
		speech.mu.Lock()
		defer speech.mu.Unlock()
		speech.current = sts.NewEmitter(sts.EmitterBuffer)
		return &openSpeech{emitter: speech.current}, nil
	}
	return speech
}

func (d *droppingSpeech) opened() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.current != nil
}

func (d *droppingSpeech) fail() {
	d.gone.Store(true)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.current.Send(sts.Error{Provider: "stub", Model: "stub-sts", Err: errors.New("the model went away"), Fatal: true})
}

// finish closes the session of the model with no error. A vendor closes a session in this way
// when it ends the session. The session cannot be opened again.
func (d *droppingSpeech) finish() {
	d.gone.Store(true)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.current.Send(sts.Disconnected{Provider: "stub", Model: "stub-sts", Reason: "finished", Clean: true})
}

// openSpeech is one session of a droppingSpeech: it hears and says nothing.
type openSpeech struct{ emitter *sts.Emitter }

func (o *openSpeech) Start(context.Context) error                     { return nil }
func (o *openSpeech) ProcessAudio(sts.PcmData, sts.Participant) error { return nil }
func (o *openSpeech) SendText(string, sts.Participant) error          { return nil }
func (o *openSpeech) SendFrame(llm.ImagePart) error                   { return sts.ErrNoImages }
func (o *openSpeech) SetInstructions(string) error                    { return nil }
func (o *openSpeech) SetTools([]llm.Tool) error                       { return nil }
func (o *openSpeech) Answer(string, string, error) error              { return nil }
func (o *openSpeech) Prompt(string) error                             { return nil }
func (o *openSpeech) Interrupt(int) error                             { return nil }
func (o *openSpeech) Events() <-chan sts.Event                        { return o.emitter.Events() }
func (o *openSpeech) Close() error                                    { o.emitter.Close(); return nil }
func (o *openSpeech) Provider() string                                { return "stub" }
func (o *openSpeech) Model() string                                   { return "stub-sts" }
func (o *openSpeech) SampleRate() int                                 { return 24_000 }
func (o *openSpeech) Capabilities() sts.Capabilities {
	return sts.Capabilities{
		Text: true, InputTranscript: true, OutputTranscript: true,
	}
}

// leaseRefusingGate admits opening the speech-to-speech session and refuses every lease
// reservation with err, reproducing an organization whose remaining balance runs out as the
// first minute is reserved.
type leaseRefusingGate struct{ err error }

func (g leaseRefusingGate) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{}, nil
}

func (g leaseRefusingGate) Reserve(routing.Owner, uuid.UUID, int64, time.Duration) error {
	return g.err
}

func (g leaseRefusingGate) Release(uuid.UUID) {}

func (s *SessionSuite) TestANativeSessionWhoseGreetingIsRefusedForNoCreditEndsAsModelNoCredit() {
	// Catches a native voice session whose greeting is refused for insufficient credits being
	// miscounted as agent_failed (router fault) instead of model_no_credit (customer_credit):
	// stsrouter.Session.unpaid() closes the speech-to-speech session on the greeting Prompt,
	// so the agent leaves the call and the session must record the credit refusal.
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.speechGate = leaseRefusingGate{err: policy.ErrNoCredits}
	s.speechPrice = routing.Price{PerMillionInputTokens: 1}
	s.manages()
	before := s.allEnds()

	created := s.rings(Spec{
		Origin:    OriginBackend,
		STSTarget: "en-low-latency",
		Greeting:  "Hello, how can I help?",
	}, visitor)

	s.timedOut(created)
	s.endsAs(created, before, EndModelNoCredit)
}

func (s *SessionSuite) TestANativeSessionWhoseInboundAudioIsRefusedForNoCreditEndsAsModelNoCreditWithoutRetrying() {
	// Catches a non-resumable native session hitting policy.ErrNoCredits on ProcessAudio
	// triggering loseNativeWrite and pointless reconnect retries before ending.
	var opens atomic.Int32
	s.speech = func() (sts.STS, error) {
		opens.Add(1)
		return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil
	}
	s.speechGate = leaseRefusingGate{err: policy.ErrNoCredits}
	s.speechPrice = routing.Price{PerMillionInputTokens: 1}
	s.manages()
	before := s.allEnds()

	created := s.rings(Spec{
		Origin:    OriginBackend,
		STSTarget: "en-low-latency",
	}, visitor)
	s.eventually(func() bool { return opens.Load() == 1 }, "the speech-to-speech model was never opened")

	pcm := audio.PcmData{Samples: make([]int16, 320), SampleRate: sts.InputSampleRate, Channels: 1}
	s.call().inbound <- agent.InboundAudio{Participant: visitor, Audio: pcm}

	s.timedOut(created)
	s.endsAs(created, before, EndModelNoCredit)
	s.Equal(int32(1), opens.Load(), "a credit refusal must not trigger a reconnect retry")
}

func (s *SessionSuite) TestQuotaExhaustedFailureCodeAndText() {
	err := fmt.Errorf("quota: %w", quota.ErrExhausted)
	s.Equal(errcode.RateLimited, FailureCode(err))
	s.Contains(failureText(err), quota.ErrExhausted.Error())
}
