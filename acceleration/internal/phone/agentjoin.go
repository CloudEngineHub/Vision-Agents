package phone

import (
	"context"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// agentCheckTimeout bounds each Stream request of the agent check: the read of who is in the
// call, and the end of the call.
const agentCheckTimeout = 10 * time.Second

// awaitAgent checks, agentJoinTimeout after the phone of an outbound leg joined, that someone
// besides that phone is in the call. Nothing else makes sure that an agent is in a call the
// router placed. Without this check, the person who answers hears silence until they hang up.
func (s *Service) awaitAgent(ctx context.Context, leg store.CallLeg) {
	if leg.Direction != store.Outbound || s.agentJoinTimeout <= 0 {
		return
	}
	goroutine.Go(ctx, func() {
		select {
		case <-s.agentWait(s.agentJoinTimeout):
		case <-s.closing:
		}
		ctx := context.WithoutCancel(ctx)
		if !s.stopping() && s.onlyPhone(ctx, leg) {
			s.endAlone(ctx, leg)
		}
	})
}

// stopping reports whether Close ran. Each wait asks it afterwards, because a select picks at
// random when the wait ends as Close runs.
func (s *Service) stopping() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}

// OtherLeft checks the call later when somebody who is not a phone leaves after a transfer, since
// nothing else ends a call whose agent leaves last. The wait gives the agent time to reconnect.
func (s *Service) OtherLeft(ctx context.Context, scope store.AppScope, callType, callID string) error {
	if s.store == nil || s.agentJoinTimeout <= 0 {
		return nil
	}
	leg, found, err := s.store.CallLegs.LeftBehind(ctx, scope, callType, callID)
	if err != nil || !found {
		return err
	}
	s.checkAfterLeave(ctx, scope, leg)
	return nil
}

// leaveChecks holds the calls with a check after a leave, so that one call never has two in this
// process. A leave that comes during the check sends its leg to the channel.
type leaveChecks struct {
	mu    sync.Mutex
	calls map[checkedCall]chan store.CallLeg
}

type checkedCall struct {
	scope            store.AppScope
	callType, callID string
}

// start returns the channel of a new check. If the call has a check already, start gives it leg,
// the phone that the newest leave left behind, and returns false.
func (c *leaveChecks) start(call checkedCall, leg store.CallLeg) (<-chan store.CallLeg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if left, found := c.calls[call]; found {
		select {
		case <-left:
		default:
		}
		left <- leg
		return nil, false
	}
	if c.calls == nil {
		c.calls = map[checkedCall]chan store.CallLeg{}
	}
	c.calls[call] = make(chan store.CallLeg, 1)
	return c.calls[call], true
}

// finish forgets the check of a call. It returns false, and keeps the check, when a leave came that
// the check has not seen.
func (c *leaveChecks) finish(call checkedCall) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.calls[call]) > 0 {
		return false
	}
	delete(c.calls, call)
	return true
}

// checkAfterLeave ends the call when two looks in a row, each after agentJoinTimeout, find only the
// phone of leg in it. One look could come too early for an agent whose own leave reached another
// router. It runs in the background, so the hook request does not wait.
func (s *Service) checkAfterLeave(ctx context.Context, scope store.AppScope, leg store.CallLeg) {
	if s.agentJoinTimeout <= 0 {
		return
	}
	call := checkedCall{scope: scope, callType: leg.CallType, callID: leg.CallID}
	left, started := s.leaves.start(call, leg)
	if !started {
		return
	}
	goroutine.Go(ctx, func() {
		ctx := context.WithoutCancel(ctx)
		for alone := false; ; {
			select {
			case leg = <-left:
				alone = false
				continue
			case <-s.agentWait(s.agentJoinTimeout):
			case <-s.closing:
			}
			if s.stopping() {
				s.leaves.finish(call)
				return
			}
			// Stream does not list a phone that rings, so the check waits until it can ring no longer.
			ringing, err := s.store.CallLegs.CanRing(ctx, scope, leg.CallType, leg.CallID, s.now().Add(-dlc.RingWindow))
			if err != nil {
				s.logger.WarnContext(ctx, "could not tell whether a phone still rings; the call continues",
					"call", leg.CallType+":"+leg.CallID, "app_id", leg.CustomerID, "error", err)
			}
			before := alone
			alone = err == nil && !ringing && s.onlyPhone(ctx, leg)
			if ringing || (alone && !before) || !s.leaves.finish(call) {
				continue
			}
			if alone {
				s.endAlone(ctx, leg)
			}
			return
		}
	})
}

// onlyPhone asks Stream who is in the call of a leg whose phone joined, and reports whether only that
// phone is. Stream lists a router agent, a self-hosted agent, an app user and another phone the same
// way, so any other user session keeps the call. A call whose phone is gone is left alone, because the
// person hung up. A call that Stream could not list is left alone too.
func (s *Service) onlyPhone(ctx context.Context, leg store.CallLeg) bool {
	attributes := s.checkAttributes(leg)
	reading, cancel := context.WithTimeout(ctx, agentCheckTimeout)
	defer cancel()
	participants, err := s.callParticipants(reading, leg.CustomerID, leg.StreamAppPK, leg.CallType, leg.CallID)
	if err != nil {
		s.logger.WarnContext(ctx, "could not ask Stream who is in the call; the call continues", append(attributes, "error", err)...)
		return false
	}
	phoneIn, others := false, false
	for _, participant := range participants {
		if participant == leg.ParticipantSession {
			phoneIn = true
		} else {
			others = true
		}
	}
	switch {
	case !phoneIn:
		s.logger.DebugContext(ctx, "the phone left the call before the agent check", attributes...)
	case others:
		s.logger.DebugContext(ctx, "someone besides the phone is in the call", attributes...)
	}
	return phoneIn && !others
}

// endAlone ends a call that onlyPhone found with one phone in it. An agent that joins between the
// two is ended with the call. The time between them is one Stream request.
func (s *Service) endAlone(ctx context.Context, leg store.CallLeg) {
	attributes := s.checkAttributes(leg)
	s.logger.InfoContext(ctx, "only one phone is in the call; ending it", attributes...)
	ending, cancel := context.WithTimeout(ctx, agentCheckTimeout)
	defer cancel()
	if err := s.EndCall(ending, leg.CustomerID, leg.StreamAppPK, leg.CallType, leg.CallID); err != nil {
		s.logger.WarnContext(ctx, "could not end a call with only one phone in it; it continues until the person hangs up",
			append(attributes, "error", err)...)
	}
}

func (s *Service) checkAttributes(leg store.CallLeg) []any {
	return []any{"call", leg.CallType + ":" + leg.CallID, "app_id", leg.CustomerID, "from", leg.LocalNumber,
		"to", leg.RemoteNumber, "vendor", leg.Vendor, "vendor_call_id", leg.VendorCallID, "waited", s.agentJoinTimeout}
}

// endIfOnlyPhones ends the call when a phone leaves and one phone is left, because after a
// transfer nothing else hangs up the other side (a SIP address can stay on for four hours).
// If somebody else is still listed with that phone, it checks again later, because Stream can still
// list an agent that left together with the caller. Nothing else checks the call again.
// Only a session with a leg of this call is a phone, since apps can give any user a phone's id.
// It ignores a cancelled hook request, because Stream delivers the leave again, finds the leg
// ended, and never calls this function a second time.
func (s *Service) endIfOnlyPhones(ctx context.Context, scope store.AppScope, leg store.CallLeg) {
	ctx = context.WithoutCancel(ctx)
	attributes := []any{"call", leg.CallType + ":" + leg.CallID, "app_id", leg.CustomerID, "vendor", leg.Vendor, "left", leg.ParticipantSession}
	reading, cancel := context.WithTimeout(ctx, agentCheckTimeout)
	defer cancel()
	participants, err := s.callParticipants(reading, leg.CustomerID, leg.StreamAppPK, leg.CallType, leg.CallID)
	if err != nil {
		s.logger.WarnContext(ctx, "could not ask Stream who is left in the call; the call continues", append(attributes, "error", err)...)
		return
	}
	legs, err := s.store.CallLegs.OfParticipants(ctx, scope, leg.CallType, leg.CallID, participants)
	if err != nil {
		s.logger.WarnContext(ctx, "could not tell who is left in the call; the call continues", append(attributes, "error", err)...)
		return
	}
	phones := make(map[string]store.CallLeg, len(legs))
	for _, known := range legs {
		phones[known.ParticipantSession] = known
	}
	var open []store.CallLeg
	others := false
	for _, participant := range participants {
		known, phone := phones[participant]
		if !phone {
			others = true
		} else if known.EndedAt == nil {
			// Stream can still list a phone that left, so only a phone with an open leg counts.
			open = append(open, known)
		}
	}
	if others {
		s.logger.DebugContext(ctx, "someone besides phones is left in the call", attributes...)
	}
	if len(open) != 1 {
		return
	}
	if others {
		s.checkAfterLeave(ctx, scope, open[0])
		return
	}
	s.logger.InfoContext(ctx, "one phone is left in the call; ending it", attributes...)
	ending, cancel := context.WithTimeout(ctx, agentCheckTimeout)
	defer cancel()
	if err := s.EndCall(ending, leg.CustomerID, leg.StreamAppPK, leg.CallType, leg.CallID); err != nil {
		s.logger.WarnContext(ctx, "could not end a call with one phone left; it continues until that phone hangs up",
			append(attributes, "error", err)...)
	}
}

// callParticipants are the user sessions in a call now, in the app the customer's line is in.
func (s *Service) callParticipants(ctx context.Context, customer string, app int64, callType, callID string) ([]string, error) {
	stream, err := s.streamForApp(ctx, customer, app)
	if err != nil {
		return nil, err
	}
	return stream.CallParticipants(ctx, callType, callID)
}
