//go:build integration

package phone

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
)

const (
	onlyPhones     = "one phone is left in the call; ending it"
	someoneLeft    = "someone besides phones is left in the call"
	notListedAfter = "could not ask Stream who is left in the call; the call continues"
)

// The person of a transfer, as Stream names their phone, and the user session it joins with.
const (
	transferred        = "sip-+15125550124"
	transferredSession = "human-1"
)

// cold returns a placed call after a cold transfer: the agent has left, and the person who
// answered and the person of the transfer are in it. The agent check is off, so only a leave
// can end the call.
func (s *MeteringSuite) cold() Placed {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, "+15125550124")
	s.joined(placed.CallType, placed.CallID, transferredSession, "+15125550124")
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
	s.joined(defaultCallType, callID, "caller-1", "+15125550125")
	s.transfer(callID, "+15125550124")
	s.joined(defaultCallType, callID, transferredSession, "+15125550124")
	s.deployment.PutCallParticipants(defaultCallType, callID, chattest.Participant{UserID: "sip-+15125550125", UserSessionID: "caller-1"})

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
		chattest.Participant{UserID: "agent-1", UserSessionID: "agent-session"})

	s.left(placed.CallType, placed.CallID, personSession)

	s.notEnded(placed.CallType, placed.CallID)
}

// A phone that still rings is not in the call yet. When the caller hangs up during the ring,
// nobody is left, so the router does not end the call.
func (s *MeteringSuite) TestACallWhoseTransferStillRingsIsNotEnded() {
	s.service.agentJoinTimeout = 0
	placed := s.place()
	s.answered(placed.CallType, placed.CallID, personSession)
	s.transfer(placed.CallID, "+15125550124")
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
	s.transfer(placed.CallID, "+15125550126")
	s.joined(placed.CallType, placed.CallID, "human-2", "+15125550126")
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: transferred, UserSessionID: transferredSession},
		chattest.Participant{UserID: "sip-+15125550126", UserSessionID: "human-2"})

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
	s.transfer(placed.CallID, "+15125550124")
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
	s.transfer(placed.CallID, "+15125550124")
	s.deployment.PutCallParticipants(placed.CallType, placed.CallID,
		chattest.Participant{UserID: person, UserSessionID: personSession})

	s.left(placed.CallType, placed.CallID, transferredSession)
	s.joined(placed.CallType, placed.CallID, transferredSession, "+15125550124")

	s.True(s.endedAtStream(placed.CallType, placed.CallID))
}
