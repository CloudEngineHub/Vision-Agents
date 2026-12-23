//go:build integration

package phone

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	onlyPhones     = "one phone is left in the call; ending it"
	someoneLeft    = "someone besides phones is left in the call"
	notListedAfter = "could not ask Stream who is left in the call; the call continues"
)

// The person of a transfer, as Stream names their phone, and the user session it joins with.
const (
	transferredNumber  = "+15125550124"
	transferred        = "sip-" + transferredNumber
	transferredSession = "human-1"
	// The person whom a second transfer calls.
	secondNumber  = "+15125550126"
	secondSession = "human-2"
	// The caller of a call that arrived.
	callerNumber  = "+15125550125"
	callerSession = "caller-1"
)

// The transferred person, the agent, the caller and the person whom a second transfer calls, as Stream
// lists them in a call.
var (
	transferredIn = chattest.Participant{UserID: transferred, UserSessionID: transferredSession}
	callerIn      = chattest.Participant{UserID: "sip-" + callerNumber, UserSessionID: callerSession}
	agentIn       = chattest.Participant{UserID: "agent-1", UserSessionID: "agent-session"}
	secondIn      = chattest.Participant{UserID: "sip-" + secondNumber, UserSessionID: secondSession}
)

// cold returns a placed call after a cold transfer: the agent has left, and the person who
// answered and the person of the transfer are in it. The agent check is off, so only a leave
// can end the call.
func (s *MeteringSuite) cold() Placed {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.joined(placed.CallType, placed.CallID, transferredSession, transferredNumber)
	return placed
}

// notEnded checks, over a bounded time, that the call is not ended.
func (s *MeteringSuite) notEnded(callType, callID string) {
	s.Never(func() bool { return s.endedAtStream(callType, callID) }, 300*time.Millisecond, 10*time.Millisecond)
	s.Zero(s.logs.count("INFO", onlyPhones))
}

func (s *MeteringSuite) TestTheCallEndsWhenTheCallerHangsUpAfterAColdTransfer() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession})

	s.left(placed.CallType, placed.CallID, personSession)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
	s.Equal(1, s.logs.count("INFO", onlyPhones))
}

func (s *MeteringSuite) TestTheCallEndsWhenThePersonOfATransferHangsUpFirst() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession})

	s.left(placed.CallType, placed.CallID, transferredSession)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

// The caller of an arrived call is a phone too. When the person of the transfer hangs up,
// only the caller is left, so the call ends.
func (s *MeteringSuite) TestAnArrivedCallEndsWhenThePersonOfItsTransferHangsUp() {
	s.service.agentJoinTimeout = 0
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.transfer(callID, transferredNumber)
	s.joined(defaultCallType, callID, transferredSession, transferredNumber)
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)

	s.left(defaultCallType, callID, transferredSession)

	s.True(s.endedAtStream(defaultCallType, callID))
}

// Stream does not order its events: the phone that left can still be listed.
func (s *MeteringSuite) TestAPhoneStreamStillListsAfterItLeftDoesNotKeepTheCall() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession},
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession})

	s.left(placed.CallType, placed.CallID, personSession)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

func (s *MeteringSuite) TestACallWithAnAppUserLeftInItIsNotEnded() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession},
		chattest.Participant{UserID: "user-42", UserSessionID: "user-session"})

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
	s.Equal(1, s.logs.count("DEBUG", someoneLeft))
}

// A warm transfer keeps the agent in the call until the person answers.
func (s *MeteringSuite) TestACallWithItsAgentLeftInItIsNotEnded() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession},
		agentIn)

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// A phone that still rings is not in the call yet. When the caller hangs up during the ring,
// nobody is left, so the router does not end the call.
func (s *MeteringSuite) TestACallWhoseTransferStillRingsIsNotEnded() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID)

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// The router does not end a call it could not check.
func (s *MeteringSuite) TestACallStreamCouldNotListAfterALeaveIsNotEnded() {
	placed := s.cold()
	s.deployment.Fail(http.MethodGet, "/video/call/"+placed.CallType+"/"+placed.CallID)

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
	s.Equal(1, s.logs.count("WARN", notListedAfter))
}

// A leave from a phone that has no leg in the router ends no call and asks Stream nothing.
func (s *MeteringSuite) TestALeaveOfAnUnknownPhoneEndsNoCall() {
	s.service.agentJoinTimeout = 0
	callID := "call-" + uuid.NewString()
	s.deployment.PutCallParticipants(defaultCallType, callID, chattest.Participant{UserID: transferred, UserSessionID: transferredSession})

	s.left(defaultCallType, callID, "stranger-1")

	s.notEnded(defaultCallType, callID)
}

// Apps can give any user a phone's id: a user the router has no leg for keeps the call, even
// when that user is the only one left.
func (s *MeteringSuite) TestAUserWithAPhonesIDButNoLegKeepsTheCall() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: "sip-+15125550199", UserSessionID: "lookalike-1"})

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// Two people of two transfers are still talking when the caller hangs up.
func (s *MeteringSuite) TestACallWithTwoPhonesLeftIsNotEnded() {
	placed := s.cold()
	s.transfer(placed.CallID, secondNumber)
	s.joined(placed.CallType, placed.CallID, secondSession, secondNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession},
		secondIn)

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// Stream stops waiting for the hook and cancels the hook request while the router asks who is
// left. Stream then delivers the leave again and finds the leg ended, so the first try must end the call.
func (s *MeteringSuite) TestACancelledHookRequestStillEndsTheCall() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession})
	waiting, release := s.deployment.Hold("/video/call/" + placed.CallType + "/" + placed.CallID)
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan error, 1)
	go func() {
		done <- s.service.Left(ctx, everyApp, placed.CallType, placed.CallID, personSession, time.Time{})
	}()

	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		s.FailNow("the router did not ask Stream who is left")
	}
	cancel()
	release()

	s.Require().NoError(<-done)
	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

// Stream can still list the caller who left while the transfer rings. That caller does not
// count as a phone that is left, so the call is not ended.
func (s *MeteringSuite) TestTheCallerWhoLeftIsNotCountedAsAPhoneThatIsLeft() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID, chattest.Participant{UserID: person, UserSessionID: personSession})

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// Stream does not order its events: the leave of the person of a transfer can come before their
// join. The leg ends when the join arrives, and the caller who is left alone must not stay on.
func (s *MeteringSuite) TestACallEndsWhenThePersonOfATransfersLeaveComesBeforeTheirJoin() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession})

	s.left(placed.CallType, placed.CallID, transferredSession)
	s.joined(placed.CallType, placed.CallID, transferredSession, transferredNumber)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

// otherLeft reports that somebody who is not a phone left the call, as the participant hook does.
func (s *MeteringSuite) otherLeft(callType, callID string) {
	s.Require().NoError(s.service.OtherLeft(s.ctx, everyApp, callType, callID))
}

// waitsInOrder turns the agent check on and gives each wait of service a timer of its own, in the order
// the waits start. A wait that starts shows that the look before it is over.
func (s *MeteringSuite) waitsInOrder(service *Service) <-chan chan time.Time {
	waits := make(chan chan time.Time, 300)
	service.agentJoinTimeout = 10 * time.Second
	service.agentWait = func(time.Duration) <-chan time.Time {
		wait := make(chan time.Time, 1)
		waits <- wait
		return wait
	}
	return waits
}

// nextWait returns the next wait that starts, and fails when none does.
func (s *MeteringSuite) nextWait(waits <-chan chan time.Time) chan<- time.Time {
	select {
	case wait := <-waits:
		return wait
	case <-time.After(5 * time.Second):
		s.FailNow("no agent check is waiting")
		return nil
	}
}

// looks ends the next wait of a check, and returns when the look after it is over and the check waits
// again. The call has not ended then.
func (s *MeteringSuite) looks(placed Placed, wait chan<- time.Time, waits <-chan chan time.Time) chan<- time.Time {
	wait <- time.Now()
	next := s.nextWait(waits)
	s.False(s.endedAtStream(placed.CallType, placed.CallID))
	return next
}

// endsAfter checks that the call ends when wait does.
func (s *MeteringSuite) endsAfter(placed Placed, wait chan<- time.Time) {
	s.False(s.endedAtStream(placed.CallType, placed.CallID))
	wait <- time.Now()
	s.Eventually(func() bool { return s.endedAtStream(placed.CallType, placed.CallID) }, 5*time.Second, 10*time.Millisecond)
}

// listed sets who is in the call at Stream.
func (s *MeteringSuite) listed(placed Placed, participants ...chattest.Participant) {
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID, participants...)
}

// afterTransfer makes a transferred call that the caller left. The transferred person and the agent
// are in it, and no check has started.
func (s *MeteringSuite) afterTransfer() Placed {
	placed := s.cold()
	s.listed(placed, transferredIn, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	return placed
}

// agentLeavesLast is afterTransfer whose agent leaves next. Only the transferred person remains, and
// the returned wait is the first one of the check for the agent's leave.
func (s *MeteringSuite) agentLeavesLast() (Placed, chan<- time.Time, <-chan chan time.Time) {
	placed := s.afterTransfer()
	waits := s.waitsInOrder(s.service)
	s.listed(placed, transferredIn)
	s.otherLeft(placed.CallType, placed.CallID)
	return placed, s.nextWait(waits), waits
}

func (s *MeteringSuite) TestTheCallEndsWhenItsAgentLeavesLastAfterATransfer() {
	placed, wait, waits := s.agentLeavesLast()

	s.endsAfter(placed, s.looks(placed, wait, waits))

	s.Equal(1, s.logs.count("INFO", noAgent))
}

// An agent that reconnects joins with a new user session, after Stream said the old one left.
func (s *MeteringSuite) TestAnAgentThatReconnectsWithinTheWaitKeepsTheCall() {
	placed, wait, _ := s.agentLeavesLast()
	s.listed(placed, transferredIn, chattest.Participant{UserID: "agent-1", UserSessionID: "agent-session-2"})
	wait <- time.Now()

	s.checked("DEBUG", someoneElse)
	s.False(s.endedAtStream(placed.CallType, placed.CallID))
}

func (s *MeteringSuite) TestAnAgentThatReconnectsAfterTheFirstLookKeepsTheCall() {
	placed, wait, waits := s.agentLeavesLast()
	wait = s.looks(placed, wait, waits)
	s.listed(placed, transferredIn, agentIn)
	wait <- time.Now()

	s.checked("DEBUG", someoneElse)
	s.False(s.endedAtStream(placed.CallType, placed.CallID))
}

// The agent came back after the first look and left again, so it gets a whole wait again.
func (s *MeteringSuite) TestAnAgentThatLeavesAgainStartsTheCheckOver() {
	placed, wait, waits := s.agentLeavesLast()
	s.looks(placed, wait, waits)

	s.otherLeft(placed.CallType, placed.CallID)

	s.endsAfter(placed, s.looks(placed, s.nextWait(waits), waits))
}

// The caller leaves first, and its check waits already when the agent leaves.
func (s *MeteringSuite) TestTheCheckOfAnEarlierLeaveDoesNotShortenTheAgentsWait() {
	placed := s.cold()
	waits := s.waitsInOrder(s.service)
	s.listed(placed, transferredIn, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	callers := s.nextWait(waits)
	s.listed(placed, transferredIn)
	s.otherLeft(placed.CallType, placed.CallID)
	agents := s.nextWait(waits)

	callers <- time.Now()
	s.notEnded(placed.CallType, placed.CallID)

	s.endsAfter(placed, s.looks(placed, agents, waits))
}

// anotherRouter is a phone service of another process, on the same database and Stream app.
func (s *MeteringSuite) anotherRouter(wait time.Duration) *Service {
	service, err := NewService(ServiceOptions{
		Registry: s.service.registry, Store: s.store, Recorder: s.recorder, Now: s.clock.now,
		Apps: s.service.apps, Gate: s.service.gate, Logger: s.service.logger, AgentJoinTimeout: wait,
	})
	s.Require().NoError(err)
	return service
}

// The caller's leave reaches one router and the agent's leave another. The first look of the caller's
// router comes right after the agent left, so it must not end the call.
func (s *MeteringSuite) TestTheAgentHasItsWaitWhenAnotherRouterSawTheCallerLeave() {
	placed := s.cold()
	other := s.anotherRouter(0)
	callersWaits, agentsWaits := s.waitsInOrder(s.service), s.waitsInOrder(other)
	s.listed(placed, transferredIn, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	s.listed(placed, transferredIn)
	s.Require().NoError(other.OtherLeft(s.ctx, everyApp, placed.CallType, placed.CallID))

	callers := s.looks(placed, s.nextWait(callersWaits), callersWaits)
	agents := s.looks(placed, s.nextWait(agentsWaits), agentsWaits)
	s.endsAfter(placed, callers)
	agents <- time.Now()

	s.Eventually(func() bool { return s.logs.count("INFO", noAgent) == 2 }, 5*time.Second, 10*time.Millisecond)
	s.Zero(s.logs.count("WARN", ""), "the second end of a call is no failure")
}

// ringsAndEnds checks that a check goes on while a phone dialled now can ring, asks Stream nothing in
// that time, and ends the call after two looks once the phone cannot ring any more.
func (s *MeteringSuite) ringsAndEnds(placed Placed, wait chan<- time.Time, waits <-chan chan time.Time) {
	asked := s.asked(placed.CallID)
	wait = s.looks(placed, wait, waits)
	wait = s.looks(placed, wait, waits)
	s.clock.advance(2*time.Minute - time.Second)
	wait = s.looks(placed, wait, waits)
	s.Equal(asked, s.asked(placed.CallID))

	s.clock.advance(time.Second)
	s.endsAfter(placed, s.looks(placed, wait, waits))
}

func (s *MeteringSuite) TestAPhoneDialledAfterTheFirstLookKeepsTheCallWhileItRings() {
	placed, wait, waits := s.agentLeavesLast()
	wait = s.looks(placed, wait, waits)
	s.transfer(placed.CallID, secondNumber)

	s.ringsAndEnds(placed, wait, waits)
}

func (s *MeteringSuite) TestAPersonWhoAnswersDuringTheCheckKeepsTheCall() {
	placed, wait, waits := s.agentLeavesLast()
	s.transfer(placed.CallID, secondNumber)
	wait = s.looks(placed, wait, waits)
	// The check of an answered call is off, so only the check of the leave asks Stream.
	s.service.agentJoinTimeout = 0
	s.listed(placed, transferredIn, secondIn)
	s.joined(placed.CallType, placed.CallID, secondSession, secondNumber)
	asked := s.asked(placed.CallID)

	wait <- time.Now()

	s.checked("DEBUG", someoneElse)
	s.asksNoMore(placed.CallID, asked+1)
	s.notEnded(placed.CallType, placed.CallID)
}

// A check that found the agent in the call is over, so the agent's later leave needs a new one.
func (s *MeteringSuite) TestALeaveAfterACheckIsOverStartsAnother() {
	placed := s.afterTransfer()
	waits := s.waitsInOrder(s.service)
	s.otherLeft(placed.CallType, placed.CallID)
	s.nextWait(waits) <- time.Now()
	s.checked("DEBUG", someoneElse)
	s.Eventually(func() bool { return s.checking() == 0 }, 5*time.Second, 10*time.Millisecond)

	s.listed(placed, transferredIn)
	s.otherLeft(placed.CallType, placed.CallID)

	s.endsAfter(placed, s.looks(placed, s.nextWait(waits), waits))
	s.Zero(s.checking())
}

// checking is how many calls have a check after a leave.
func (s *MeteringSuite) checking() int {
	s.service.leaves.mu.Lock()
	defer s.service.leaves.mu.Unlock()
	return len(s.service.leaves.calls)
}

func (s *MeteringSuite) TestManyLeavesOfOneCallHaveOneCheck() {
	placed := s.afterTransfer()
	waits := s.agentWaits()
	asked := s.asked(placed.CallID)
	for range 200 {
		s.otherLeft(placed.CallType, placed.CallID)
	}

	s.waitEnds(waits)

	select {
	case waits <- time.Now():
		s.Fail("a second check is waiting")
	case <-time.After(500 * time.Millisecond):
	}
	s.asksNoMore(placed.CallID, asked+1)
}

// leavesDuringALook has the agent come back and leave while a look asks Stream who is in the call, and
// checks that the agent gets a whole wait after that leave.
func (s *MeteringSuite) leavesDuringALook(placed Placed, wait chan<- time.Time, waits <-chan chan time.Time) {
	asking, release := s.deployment.Hold("/video/call/" + placed.CallType + "/" + placed.CallID)
	defer release()
	wait <- time.Now()
	select {
	case <-asking:
	case <-time.After(5 * time.Second):
		s.FailNow("the check did not ask Stream who is in the call")
	}

	s.otherLeft(placed.CallType, placed.CallID)
	release()

	// The look can start one more wait before the check takes the new leave.
	s.Eventually(func() bool { return s.unseen() == 0 }, 5*time.Second, time.Millisecond)
	next := s.nextWait(waits)
	for waiting := true; waiting; {
		select {
		case next = <-waits:
		case <-time.After(200 * time.Millisecond):
			waiting = false
		}
	}
	s.endsAfter(placed, s.looks(placed, next, waits))
}

// unseen is how many leaves the checks have not taken yet.
func (s *MeteringSuite) unseen() int {
	s.service.leaves.mu.Lock()
	defer s.service.leaves.mu.Unlock()
	unseen := 0
	for _, left := range s.service.leaves.calls {
		unseen += len(left)
	}
	return unseen
}

func (s *MeteringSuite) TestALeaveDuringTheLastLookStartsTheCheckOver() {
	placed, wait, waits := s.agentLeavesLast()

	s.leavesDuringALook(placed, s.looks(placed, wait, waits), waits)
}

// The transferred person hangs up while their check waits, and the person of the next transfer is left.
func (s *MeteringSuite) TestTheCheckFollowsThePhoneThatTheNewestLeaveLeftBehind() {
	placed := s.cold()
	waits := s.waitsInOrder(s.service)
	s.listed(placed, transferredIn, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	s.nextWait(waits)
	s.service.agentJoinTimeout = 0
	s.transfer(placed.CallID, secondNumber)
	s.joined(placed.CallType, placed.CallID, secondSession, secondNumber)
	s.service.agentJoinTimeout = 10 * time.Second
	s.listed(placed, secondIn, agentIn)
	s.left(placed.CallType, placed.CallID, transferredSession)
	wait := s.nextWait(waits)
	s.listed(placed, secondIn)

	s.endsAfter(placed, s.looks(placed, wait, waits))
}

func (s *MeteringSuite) TestTwoLeavesDuringALookKeepOnlyTheNewestPhone() {
	call := checkedCall{scope: everyApp, callType: defaultCallType, callID: "call-1"}
	left, started := s.service.leaves.start(call, store.CallLeg{ID: 1})
	s.Require().True(started)

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.service.leaves.start(call, store.CallLeg{ID: 2})
		s.service.leaves.start(call, store.CallLeg{ID: 3})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("a leave waits for the check to take the one before it")
	}

	s.False(s.service.leaves.finish(call), "a leave is waiting")
	s.Equal(int64(3), (<-left).ID)
	s.True(s.service.leaves.finish(call))
}

func (s *MeteringSuite) TestCallsWithTheSameIDInAnotherAppOrOfAnotherTypeHaveTheirOwnCheck() {
	s.waitsInOrder(s.service)
	leg := store.CallLeg{CallType: defaultCallType, CallID: "call-1"}
	livestream, second := leg, leg
	livestream.CallType, second.CallID = "livestream", "call-2"

	s.service.checkAfterLeave(s.ctx, everyApp, leg)
	s.service.checkAfterLeave(s.ctx, store.AppScope{App: 4242}, leg)
	s.service.checkAfterLeave(s.ctx, everyApp, livestream)
	s.service.checkAfterLeave(s.ctx, everyApp, second)

	s.Equal(4, s.checking())
}

// The router does not end a call when it cannot tell whether a phone rings.
func (s *MeteringSuite) TestACallWhoseRingingPhonesCouldNotBeReadIsNotEnded() {
	placed, wait, _ := s.agentLeavesLast()
	asked := s.asked(placed.CallID)
	s.failing.fail("started_at IS NULL", 1)

	wait <- time.Now()

	s.checked("WARN", "could not tell whether a phone still rings; the call continues")
	s.Eventually(func() bool { return s.checking() == 0 }, 5*time.Second, 10*time.Millisecond)
	s.asksNoMore(placed.CallID, asked)
}

func (s *MeteringSuite) TestARouterThatStopsEndsNoCallAfterALeave() {
	placed, wait, _ := s.agentLeavesLast()

	s.Require().NoError(s.service.Close(s.ctx))
	wait <- time.Now()

	s.Eventually(func() bool { return s.checking() == 0 }, 5*time.Second, 10*time.Millisecond)
	s.notEnded(placed.CallType, placed.CallID)
}

func (s *MeteringSuite) TestAWaitOfZeroReadsNothingWhenSomebodyLeaves() {
	placed := s.afterTransfer()
	s.failing.fail("started_at IS NOT NULL", 1)

	s.NoError(s.service.OtherLeft(s.ctx, everyApp, placed.CallType, placed.CallID))
}

// The person of the transfer hung up first, so the leg that is left is the caller's.
func (s *MeteringSuite) TestAnArrivedCallEndsWhenItsAgentLeavesLastAfterATransfer() {
	s.service.agentJoinTimeout = 0
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.transfer(callID, transferredNumber)
	s.joined(defaultCallType, callID, transferredSession, transferredNumber)
	s.left(defaultCallType, callID, transferredSession)
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)
	s.noWait()

	s.otherLeft(defaultCallType, callID)

	s.Eventually(func() bool { return s.endedAtStream(defaultCallType, callID) }, 5*time.Second, 10*time.Millisecond)
}

func (s *MeteringSuite) TestACallWithNoTransferIsNotEndedWhenItsAgentLeaves() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID, chattest.Participant{UserID: person, UserSessionID: personSession})
	s.noWait()

	s.otherLeft(placed.CallType, placed.CallID)

	s.neverEnded(placed.CallType, placed.CallID)
}

func (s *MeteringSuite) TestALeaveFromAVideoCallAsksStreamNothing() {
	s.noWait()
	callID := "call-" + uuid.NewString()

	s.otherLeft(defaultCallType, callID)

	s.asksNoMore(callID, 0)
}

// asked is how many requests about a call Stream got.
func (s *MeteringSuite) asked(callID string) int {
	asked := 0
	for _, request := range s.deployment.Requests(s.deployment.Key) {
		if strings.Contains(request.Path, callID) {
			asked++
		}
	}
	return asked
}

// asksNoMore checks, over a bounded time, that Stream got exactly want requests about a call.
func (s *MeteringSuite) asksNoMore(callID string, want int) {
	s.Never(func() bool { return s.asked(callID) != want }, 300*time.Millisecond, 10*time.Millisecond)
}

func (s *MeteringSuite) TestALeaveInARouterWithNoDatabaseStartsNoCheck() {
	s.noWait()
	s.service.store = nil

	s.otherLeft(defaultCallType, "call-"+uuid.NewString())
}

// The caller left first, but Stream still lists them when the second phone leaves.
func (s *MeteringSuite) TestAPhoneThatLeftEarlierDoesNotKeepTheCall() {
	placed := s.cold()
	s.transfer(placed.CallID, secondNumber)
	s.joined(placed.CallType, placed.CallID, secondSession, secondNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		transferredIn, secondIn)
	s.left(placed.CallType, placed.CallID, personSession)
	s.notEnded(placed.CallType, placed.CallID)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession}, secondIn)

	s.left(placed.CallType, placed.CallID, transferredSession)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

// Both phones hang up at once, and Stream still lists both at each leave.
func (s *MeteringSuite) TestTwoPhonesThatLeaveTogetherEndTheCallOnce() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession},
		transferredIn)

	s.left(placed.CallType, placed.CallID, personSession)
	s.left(placed.CallType, placed.CallID, transferredSession)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
	s.Equal(1, s.logs.count("INFO", onlyPhones))
}

// The router does not end a call when it cannot tell who is a phone.
func (s *MeteringSuite) TestACallWhoseLegsCouldNotBeReadIsNotEnded() {
	placed := s.cold()
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		transferredIn)
	s.failing.fail("participant_session IN ('"+transferredSession+"')", 1)

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
	s.Equal(1, s.logs.count("WARN", "could not tell who is left in the call; the call continues"))
}

// The transferred person's leave arrives while the router is still handling their join.
func (s *MeteringSuite) TestTheCallEndsWhenTheLeaveOfATransferRacesItsJoin() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID, chattest.Participant{UserID: person, UserSessionID: personSession})
	s.service.connecting = func() {
		s.service.connecting = nil
		s.left(placed.CallType, placed.CallID, transferredSession)
	}

	s.joined(placed.CallType, placed.CallID, transferredSession, transferredNumber)

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}

// Stream cancels the join request while the router asks who is left. The router has already applied
// the stored leave, so it must still delete that leave, and the join must not fail.
func (s *MeteringSuite) TestACancelledJoinForgetsTheLeaveItUsed() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, transferredNumber)
	s.left(placed.CallType, placed.CallID, transferredSession)
	waiting, release := s.deployment.Hold("/video/call/" + placed.CallType + "/" + placed.CallID)
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan error, 1)
	go func() {
		done <- s.service.Connect(ctx, everyApp, placed.CallType, placed.CallID, "session-1", transferredSession, transferredNumber, time.Time{})
	}()

	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		s.FailNow("the router did not ask Stream who is left")
	}
	cancel()
	release()

	s.Require().NoError(<-done)
	s.Zero(s.kept(placed.CallID))
}

// ownAppCall is a call that the router placed in the customer's own Stream app, and whose transfer
// is still ringing.
type ownAppCall struct {
	Placed
	app   *chattest.Server
	scope store.AppScope
}

func (s *MeteringSuite) inAnAppOfItsOwn() ownAppCall {
	call := ownAppCall{app: chattest.NewServer(s.T()), scope: store.AppScope{App: 4242}}
	s.service.apps.(*testApps).give(s.customer, 4242, call.app)
	s.service.agentJoinTimeout = 0
	call.Placed = s.place()
	s.joins(call, personSession, "")
	s.transfers(call, transferredNumber)
	return call
}

func (s *MeteringSuite) transfers(call ownAppCall, human string) {
	_, err := s.service.Transfer(s.ctx, TransferRequest{Owner: s.owner(), From: s.e164, To: human, CallID: call.CallID, StreamApp: 4242})
	s.Require().NoError(err)
}

func (s *MeteringSuite) joins(call ownAppCall, participant, number string) {
	s.Require().NoError(s.service.Connect(s.ctx, call.scope, call.CallType, call.CallID, "session-1", participant, number, time.Time{}))
}

func (s *MeteringSuite) leaves(call ownAppCall, participant string) {
	s.Require().NoError(s.service.Left(s.ctx, call.scope, call.CallType, call.CallID, participant, time.Time{}))
}

// endedIn reports whether app was asked to end a call.
func (s *MeteringSuite) endedIn(app *chattest.Server) bool {
	for _, request := range app.Requests(app.Key) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/mark_ended") {
			return true
		}
	}
	return false
}

func (s *MeteringSuite) TestACallInAnAppOfItsOwnIsEndedThere() {
	call := s.inAnAppOfItsOwn()
	s.joins(call, transferredSession, transferredNumber)
	call.app.PutCallParticipants(call.CallType, call.CallID, transferredIn)

	s.leaves(call, personSession)

	s.True(s.endedIn(call.app))
	s.False(s.endedIn(s.deployment))
}

// withALookalike is inAnAppOfItsOwn with one user left in the call. A call with the same id in the
// deployment's app has a phone with the same session id as that user.
func (s *MeteringSuite) withALookalike() ownAppCall {
	call := s.inAnAppOfItsOwn()
	now := s.clock.now()
	opened, err := s.store.CallLegs.Open(s.ctx, &store.CallLeg{
		CustomerID: s.customer, CallType: call.CallType, CallID: call.CallID, StreamSessionID: "other-app-session",
		ParticipantSession: "lookalike-1", Vendor: s.vendor.vendor, Direction: store.Inbound, DialedAt: now, StartedAt: &now,
	})
	s.Require().NoError(err)
	s.Require().True(opened)
	call.app.PutCallParticipants(call.CallType, call.CallID, chattest.Participant{UserID: "sip-+15125550199", UserSessionID: "lookalike-1"})
	return call
}

func (s *MeteringSuite) TestAPhoneOfAnotherAppsCallIsNoPhoneWhenAPhoneLeaves() {
	call := s.withALookalike()

	s.leaves(call, personSession)

	s.False(s.endedIn(call.app))
}

func (s *MeteringSuite) TestAPhoneOfAnotherAppsCallIsNoPhoneWhenALeaveCameBeforeItsJoin() {
	call := s.withALookalike()
	s.leaves(call, transferredSession)

	s.joins(call, transferredSession, transferredNumber)

	s.False(s.endedIn(call.app))
}

func (s *MeteringSuite) TestAPhoneOfAnotherAppsCallIsNoPhoneWhenALeaveRacesItsJoin() {
	call := s.withALookalike()
	s.service.connecting = func() {
		s.service.connecting = nil
		s.leaves(call, transferredSession)
	}

	s.joins(call, transferredSession, transferredNumber)

	s.False(s.endedIn(call.app))
}

// The person of a second transfer joined and left before the transfer's leg was written.
func (s *MeteringSuite) TestTheCallEndsWhenATransfersLegOpensAlreadyEnded() {
	call := s.inAnAppOfItsOwn()
	s.joins(call, transferredSession, transferredNumber)
	s.leaves(call, transferredSession)
	s.joins(call, secondSession, secondNumber)
	s.leaves(call, secondSession)
	call.app.PutCallParticipants(call.CallType, call.CallID, chattest.Participant{UserID: person, UserSessionID: personSession})

	s.transfers(call, secondNumber)

	s.True(s.endedIn(call.app))
}

// A user of the app has the session id of a phone in the deployment's call, and a leg opens already ended.
func (s *MeteringSuite) TestAPhoneOfAnotherAppsCallIsNoPhoneWhenALegOpensAlreadyEnded() {
	call := s.withALookalike()
	s.joins(call, transferredSession, transferredNumber)
	s.joins(call, secondSession, secondNumber)
	s.leaves(call, secondSession)

	s.transfers(call, secondNumber)

	s.False(s.endedIn(call.app))
}

func (s *MeteringSuite) TestACallInTheDeploymentsAppEndsWhenATransfersLegOpensAlreadyEnded() {
	callID := s.transferredBeforeItsLeg()

	s.transfer(callID, transferredNumber)

	s.True(s.endedAtStream(defaultCallType, callID))
}

// deploymentPinned is an arrived call whose caller has an unpinned leg, and whose transferred person
// joined and left before the router wrote their leg, which is pinned to the deployment's app. It
// returns the call, the scope of that app's hooks, and what writes the leg.
func (s *MeteringSuite) deploymentPinned() (string, store.AppScope, func()) {
	s.service.agentJoinTimeout = 0
	pin := s.service.apps.DeploymentApp()
	hook := store.AppScope{App: pin, Unpinned: true}
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.Require().NoError(s.service.Connect(s.ctx, hook, defaultCallType, callID, "session-1", transferredSession, transferredNumber, time.Time{}))
	s.Require().NoError(s.service.Left(s.ctx, hook, defaultCallType, callID, transferredSession, time.Time{}))
	return callID, hook, func() {
		s.service.OpenLeg(s.ctx, s.owner(), store.CallLeg{CallType: defaultCallType, CallID: callID, StreamSessionID: "session-1",
			StreamAppPK: pin, Vendor: s.vendor.vendor, Direction: store.Outbound, LocalNumber: s.e164, RemoteNumber: transferredNumber}, false)
	}
}

func (s *MeteringSuite) TestALegPinnedToTheDeploymentsAppFindsTheUnpinnedPhoneOfItsCall() {
	callID, _, open := s.deploymentPinned()
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)

	open()

	s.True(s.endedAtStream(defaultCallType, callID))
}

// The caller's leg names the deployment's app by id, and the transfer's leg, written after its
// phone left, has no pin.
func (s *MeteringSuite) TestAnUnpinnedLegFindsThePhoneOfItsCallPinnedToTheDeploymentsApp() {
	s.service.agentJoinTimeout = 0
	hook := store.AppScope{App: s.service.apps.DeploymentApp(), Unpinned: true}
	callID := "call-" + uuid.NewString()
	s.service.OpenLeg(s.ctx, s.owner(), store.CallLeg{CallType: defaultCallType, CallID: callID, StreamSessionID: "session-1",
		StreamAppPK: hook.App, Vendor: s.vendor.vendor, Direction: store.Inbound, LocalNumber: s.e164, Country: "US"}, true)
	s.Require().NoError(s.service.Connect(s.ctx, hook, defaultCallType, callID, "session-1", callerSession, callerNumber, time.Time{}))
	s.Require().NoError(s.service.Connect(s.ctx, hook, defaultCallType, callID, "session-1", transferredSession, transferredNumber, time.Time{}))
	s.Require().NoError(s.service.Left(s.ctx, hook, defaultCallType, callID, transferredSession, time.Time{}))
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)

	s.service.OpenLeg(s.ctx, s.owner(), store.CallLeg{CallType: defaultCallType, CallID: callID, StreamSessionID: "session-1",
		Vendor: s.vendor.vendor, Direction: store.Outbound, LocalNumber: s.e164, RemoteNumber: transferredNumber}, false)

	s.True(s.endedAtStream(defaultCallType, callID))
}

func (s *MeteringSuite) TestALegPinnedToTheDeploymentsAppSharesTheCheckOfTheHooks() {
	callID, hook, open := s.deploymentPinned()
	waits := s.waitsInOrder(s.service)
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn, agentIn)
	open()
	s.nextWait(waits)

	s.Require().NoError(s.service.OtherLeft(s.ctx, hook, defaultCallType, callID))

	s.Equal(1, s.checking())
}

// A router with no apps has one Stream app, and its legs have no pin.
func (s *MeteringSuite) TestACallOfARouterWithOneStreamAppEndsWhenATransfersLegOpensAlreadyEnded() {
	s.service.apps, s.service.stream = nil, NewStreamFromClient(s.deployment.Client)
	callID := s.transferredBeforeItsLeg()

	s.transfer(callID, transferredNumber)

	s.True(s.endedAtStream(defaultCallType, callID))
}

// transferredBeforeItsLeg is an arrived call whose transferred person joined and left before the
// router wrote their leg. Only the caller is in it.
func (s *MeteringSuite) transferredBeforeItsLeg() string {
	s.service.agentJoinTimeout = 0
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.joined(defaultCallType, callID, transferredSession, transferredNumber)
	s.left(defaultCallType, callID, transferredSession)
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)
	return callID
}

// A router that stops has seconds to write the legs it still holds, so it must not wait for Stream.
func (s *MeteringSuite) TestARouterThatStopsAsksStreamNothingAboutALegThatOpensAlreadyEnded() {
	callID := s.transferredBeforeItsLeg()
	s.Require().NoError(s.service.Close(s.ctx))

	s.transfer(callID, transferredNumber)

	s.Zero(s.asked(callID))
}

// A caller who hangs up before the router writes their leg was in a call with no transfer.
func (s *MeteringSuite) TestAnArrivedCallWhoseLegOpensAlreadyEndedAsksStreamNothing() {
	callID := "call-" + uuid.NewString()
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.left(defaultCallType, callID, callerSession)

	s.arrived(callID)

	s.Zero(s.asked(callID))
}

// The deployment's app has a call with the same id, with a phone in it and a phone that rings.
func (s *MeteringSuite) TestAnAgentLeavingLastEndsTheCallInItsOwnApp() {
	call := s.inAnAppOfItsOwn()
	s.joins(call, transferredSession, transferredNumber)
	s.leaves(call, personSession)
	now := s.clock.now()
	for session, started := range map[string]*time.Time{"lookalike-1": &now, "": nil} {
		_, err := s.store.CallLegs.Open(s.ctx, &store.CallLeg{CustomerID: s.customer, CallType: call.CallType, CallID: call.CallID,
			StreamSessionID: "other-app-session", ParticipantSession: session, Vendor: s.vendor.vendor, Direction: store.Outbound,
			DialedAt: now, StartedAt: started})
		s.Require().NoError(err)
	}
	call.app.PutCallParticipants(call.CallType, call.CallID, transferredIn)
	waits := s.waitsInOrder(s.service)

	s.Require().NoError(s.service.OtherLeft(s.ctx, call.scope, call.CallType, call.CallID))

	wait := s.nextWait(waits)
	wait <- now
	s.nextWait(waits) <- now
	s.Eventually(func() bool { return s.endedIn(call.app) }, 5*time.Second, 10*time.Millisecond)
	s.False(s.endedIn(s.deployment))
}

// leaveTogether is a call after a transfer whose caller and agent leave at the same moment. The
// agent's leave is handled first, and Stream still lists the agent when the caller's is handled.
func (s *MeteringSuite) leaveTogether() (Placed, chan<- time.Time, <-chan chan time.Time) {
	placed := s.cold()
	waits := s.waitsInOrder(s.service)
	s.listed(placed, transferredIn, agentIn)
	s.otherLeft(placed.CallType, placed.CallID)
	s.left(placed.CallType, placed.CallID, personSession)
	return placed, s.nextWait(waits), waits
}

func (s *MeteringSuite) TestTheCallEndsWhenTheCallerAndTheAgentLeaveTogether() {
	placed, wait, waits := s.leaveTogether()
	s.listed(placed, transferredIn)

	s.endsAfter(placed, s.looks(placed, wait, waits))
}

func (s *MeteringSuite) TestAPhoneThatRingsKeepsACallThatTheCallerAndTheAgentLeftTogether() {
	placed, wait, waits := s.leaveTogether()
	s.transfer(placed.CallID, secondNumber)
	s.listed(placed, transferredIn)

	s.ringsAndEnds(placed, wait, waits)
}

// The person of the transfer and the agent leave together, so the leg that is left is the caller's.
func (s *MeteringSuite) TestAnArrivedCallEndsWhenThePersonOfItsTransferAndTheAgentLeaveTogether() {
	s.service.agentJoinTimeout = 0
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.transfer(callID, transferredNumber)
	s.joined(defaultCallType, callID, transferredSession, transferredNumber)
	waits := s.agentWaits()
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn, agentIn)
	s.left(defaultCallType, callID, transferredSession)
	s.deployment.PutCallParticipants(defaultCallType, callID, callerIn)

	s.waitEnds(waits)
	s.waitEnds(waits)

	s.Eventually(func() bool { return s.endedAtStream(defaultCallType, callID) }, 5*time.Second, 10*time.Millisecond)
}

func (s *MeteringSuite) TestAnAgentThatStaysAfterTheCallerLeftKeepsTheCall() {
	placed, wait, _ := s.leaveTogether()

	wait <- time.Now()

	s.checked("DEBUG", someoneElse)
	s.notEnded(placed.CallType, placed.CallID)
}

func (s *MeteringSuite) TestTwoPhonesAndAnAgentLeftStartNoCheck() {
	placed := s.cold()
	s.transfer(placed.CallID, secondNumber)
	s.joined(placed.CallType, placed.CallID, secondSession, secondNumber)
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		transferredIn,
		secondIn,
		agentIn)
	s.noWait()
	before := s.asked(placed.CallID)

	s.left(placed.CallType, placed.CallID, personSession)

	s.asksNoMore(placed.CallID, before+1)
	s.notEnded(placed.CallType, placed.CallID)
}

// The caller of a call with no transfer hangs up, and the agent is still in it.
func (s *MeteringSuite) TestACallerWhoLeavesOnlyTheAgentStartsNoCheck() {
	s.noWait()
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	s.deployment.PutCallParticipants(defaultCallType, callID, agentIn)
	before := s.asked(callID)

	s.left(defaultCallType, callID, callerSession)

	s.asksNoMore(callID, before+1)
	s.notEnded(defaultCallType, callID)
}

// Nobody answered the first transfer. The second one was answered 45 seconds later, and the agent
// leaves last while the first phone can still ring.
func (s *MeteringSuite) TestAnUnansweredTransferKeepsTheCallOnlyWhileItCanRing() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, secondNumber)
	s.clock.advance(45 * time.Second)
	s.transfer(placed.CallID, transferredNumber)
	s.joined(placed.CallType, placed.CallID, transferredSession, transferredNumber)
	s.listed(placed, transferredIn, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	s.clock.advance(30 * time.Second)
	s.listed(placed, transferredIn)
	waits := s.waitsInOrder(s.service)

	s.otherLeft(placed.CallType, placed.CallID)

	wait := s.looks(placed, s.nextWait(waits), waits)
	wait = s.looks(placed, wait, waits)
	s.clock.advance(45 * time.Second)
	s.endsAfter(placed, s.looks(placed, wait, waits))
}

// The caller hangs up before the leg of the transfer is dialled, as when they hang up while the
// vendor still takes the dial.
func (s *MeteringSuite) TestTheCallEndsWhenTheCallerHungUpBeforeTheTransferWasDialled() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.listed(placed, agentIn)
	s.left(placed.CallType, placed.CallID, personSession)
	s.clock.advance(time.Second)
	s.transfer(placed.CallID, transferredNumber)
	s.joined(placed.CallType, placed.CallID, transferredSession, transferredNumber)
	waits := s.waitsInOrder(s.service)
	s.listed(placed, transferredIn)

	s.otherLeft(placed.CallType, placed.CallID)

	s.endsAfter(placed, s.looks(placed, s.nextWait(waits), waits))
}
