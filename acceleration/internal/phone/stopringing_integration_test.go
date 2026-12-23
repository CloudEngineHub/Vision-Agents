//go:build integration

package phone

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	notHungUp = "could not hang up a transfer that nobody answered"
	// gaveUp is logged when a router stops before a hang-up is over.
	gaveUp = "stopped waiting for a hang-up that was still running"
	// onTheCall is why a phone must not be hung up.
	onTheCall = "the person is on the call"
)

// line returns an agent's Line for an inbound call that the caller has already joined.
func (s *MeteringSuite) line() *Line {
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)
	return s.service.Line(s.ctx, LineOptions{Owner: s.owner(), From: s.e164, CallID: callID})
}

// rings has line transfer to the transferredNumber, and returns the id of the ringing leg.
func (s *MeteringSuite) rings(line *Line) string {
	leg, err := line.Transfer(s.ctx, transferredNumber, 0)
	s.Require().NoError(err)
	s.Require().Equal(s.vendor.called, leg)
	return leg
}

// stopped stops leg and waits until the hang-up is over.
func (s *MeteringSuite) stopped(line *Line, leg string) {
	line.StopRinging(s.ctx, leg)
	s.service.hangingUp.Wait()
}

// legCalled returns the leg with a vendor's call id.
func (s *MeteringSuite) legCalled(vendorCallID string) store.CallLeg {
	leg, err := s.store.CallLegs.PlacedLeg(s.ctx, s.customer, "", vendorCallID)
	s.Require().NoError(err)
	return leg
}

func (s *MeteringSuite) TestOnlyTheTransferNobodyWaitsForIsHungUp() {
	s.withVendor("hangs-up-"+uuid.NewString(), dlc.Sandbox{})
	placed := s.place()
	line := s.service.Line(s.ctx, LineOptions{Owner: s.owner(), From: s.e164, CallID: placed.CallID})
	s.transfer(placed.CallID, transferredNumber)
	before := s.vendor.called
	leg := s.rings(line)
	s.transfer(placed.CallID, transferredNumber)
	after := s.vendor.called
	s.clock.advance(20 * time.Second)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
	ended := s.legCalled(leg)
	s.Require().NotNil(ended.EndedAt)
	s.True(ended.EndedAt.Equal(s.clock.now()))
	s.Equal(store.LegUnanswered, ended.EndReason)
	for _, ringing := range []string{placed.VendorCallID, before, after} {
		s.Nil(s.legCalled(ringing).EndedAt, "another phone of the call still rings")
	}
	s.Zero(s.logs.count("WARN", notHungUp))
	s.EqualValues(1, s.startSeries()["router_phone_call_outcomes_total transfer unknown"])
}

func (s *MeteringSuite) TestAPersonOnTheCallIsNotHungUp() {
	line := s.line()
	leg := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)
	s.clock.advance(time.Second)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp)
	s.Nil(s.legCalled(leg).EndedAt)
}

func (s *MeteringSuite) TestAPersonOnACallInAnotherAppIsNotHungUp() {
	line := s.line()
	leg := "leg-" + uuid.NewString()
	s.service.OpenLeg(s.ctx, s.owner(), store.CallLeg{StreamAppPK: 7, CallType: defaultCallType, CallID: line.options.CallID,
		Vendor: s.vendor.vendor, VendorCallID: leg, Direction: store.Outbound, LocalNumber: s.e164, RemoteNumber: secondNumber}, false)
	s.connected(store.AppScope{App: 7}, line.options.CallID)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp, onTheCall)
}

// The Stream event that ends the call can arrive before the session's hang-up runs. The leg has then
// ended, but the phone still rings at the vendor.
func (s *MeteringSuite) TestAPhoneThatRingsAfterItsCallEndedIsHungUp() {
	line := s.line()
	leg := s.rings(line)
	s.ended(defaultCallType, line.options.CallID)
	endedAt := s.legCalled(leg).EndedAt
	s.clock.advance(10 * time.Second)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
	s.Equal(endedAt, s.legCalled(leg).EndedAt)
}

func (s *MeteringSuite) TestAHangUpTheVendorRefusesLeavesTheLegOpenAndIsLoggedOnce() {
	line := s.line()
	leg := s.rings(line)
	s.vendor.err = errors.New("vendor down")

	s.stopped(line, leg)

	s.Nil(s.legCalled(leg).EndedAt, "the phone may still ring")
	s.Equal(1, s.logs.count("WARN", notHungUp))
	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)
	s.True(s.legCalled(leg).Connected(), "the person could still answer")
}

func (s *MeteringSuite) TestAVendorThatCannotHangUpLetsThePhoneRing() {
	line := s.line()
	leg := s.rings(line)
	registry := NewRegistry(s.registry.config)
	registry.Register(s.vendor.vendor, func() (Provider, error) { return plainVendor{s.vendor}, nil })
	s.service.registry = registry

	s.stopped(line, leg)

	s.Zero(s.logs.count("WARN", notHungUp), "every unanswered transfer at this vendor would log it")
	s.Nil(s.legCalled(leg).EndedAt)
	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)
	s.True(s.legCalled(leg).Connected(), "the person could still answer")
}

func (s *MeteringSuite) TestADialCutOffHalfWayHangsNothingUp() {
	line := s.line()
	s.rings(line)

	s.stopped(line, "")

	s.Empty(s.vendor.hungUp)
	s.Zero(s.logs.count("WARN", notHungUp))
}

// The session is over when the hang-up runs, so its context is cancelled.
func (s *MeteringSuite) TestAHangUpOutlivesItsSessionButNotForLong() {
	line := s.line()
	leg := s.rings(line)
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()
	var deadline time.Time
	s.vendor.onHangUp = func(ctx context.Context) {
		s.NoError(ctx.Err())
		deadline, _ = ctx.Deadline()
	}

	before := time.Now()
	line.StopRinging(ctx, leg)
	s.service.hangingUp.Wait()
	after := time.Now()

	s.NotNil(s.legCalled(leg).EndedAt)
	s.GreaterOrEqual(deadline.Sub(before), 5*time.Second, "Twilio can need two requests")
	s.LessOrEqual(deadline.Sub(after), 5*time.Second)
}

func (s *MeteringSuite) TestAStoppingRouterWaitsForAHangUpAndTheSessionDoesNot() {
	line := s.line()
	leg := s.rings(line)
	answer := make(chan struct{})
	s.vendor.onHangUp = func(context.Context) { <-answer }

	line.StopRinging(s.ctx, leg)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.service.StopLegSweep(s.ctx)
	}()

	s.Never(func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	}, 300*time.Millisecond, 10*time.Millisecond, "the router stopped with a phone still to hang up")
	close(answer)
	<-stopped
	s.NotNil(s.legCalled(leg).EndedAt)
}

// A router's shutdown is bounded, so a slow vendor cannot hold it. The hang-up goes on meanwhile.
func (s *MeteringSuite) TestAStoppingRouterGivesUpOnAHangUpWhenItsTimeIsOver() {
	line := s.line()
	leg := s.rings(line)
	answer := make(chan struct{})
	answered := sync.OnceFunc(func() { close(answer) })
	defer answered()
	s.vendor.onHangUp = func(context.Context) { <-answer }
	ctx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel()

	line.StopRinging(s.ctx, leg)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.service.StopLegSweep(ctx)
	}()

	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		s.FailNow("the router waited past its time")
	}
	s.Equal(1, s.logs.count("WARN", gaveUp+`" hang_ups=1 `))
	answered()
	s.service.hangingUp.Wait()
	s.NotNil(s.legCalled(leg).EndedAt)
}

func (s *MeteringSuite) TestARouterOutOfTimeWithNoHangUpLeftLogsNone() {
	line := s.line()
	s.stopped(line, s.rings(line))
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()

	s.service.StopLegSweep(ctx)

	s.Zero(s.logs.count("WARN", gaveUp))
}

// A person who answers during the hang-up has joined the call, so the leg ends only when they leave.
func (s *MeteringSuite) TestAPersonWhoJoinsDuringTheHangUpIsBilledUntilTheyLeave() {
	line := s.line()
	leg := s.rings(line)
	s.vendor.onHangUp = func(context.Context) {
		s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)
		s.clock.advance(2 * time.Second)
	}

	s.stopped(line, leg)

	s.Nil(s.legCalled(leg).EndedAt)
	s.clock.advance(time.Second)
	s.left(defaultCallType, line.options.CallID, transferredSession)
	s.Equal(store.LegLeft, s.legCalled(leg).EndReason)
	s.Equal(pricing.Quantities{pricing.CallSeconds: 3}, s.row(ModelCallMinutes).Meters)
}

func (s *MeteringSuite) TestAJoinDeliveredAfterTheHangUpIsBilledUntilTheHangUp() {
	line := s.line()
	leg := s.rings(line)
	joinedAt := s.clock.now()
	s.clock.advance(2 * time.Second)
	s.stopped(line, leg)
	s.clock.advance(time.Second)

	s.Require().NoError(s.service.Connect(s.ctx, everyApp, defaultCallType, line.options.CallID, "session-1", transferredSession, transferredNumber, joinedAt))

	s.True(s.legCalled(leg).Connected())
	s.NotNil(s.legCalled(leg).EndedAt)
	s.Equal(pricing.Quantities{pricing.CallSeconds: 2}, s.row(ModelCallMinutes).Meters)
}

func (s *MeteringSuite) TestALegThatCouldNotBeEndedAfterTheHangUpEndsWithTheCall() {
	line := s.line()
	leg := s.rings(line)
	s.failing.fail(`UPDATE "call_legs"`, 1)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
	s.Nil(s.legCalled(leg).EndedAt)
	s.Equal(1, s.logs.count("WARN", notHungUp))
	s.ended(defaultCallType, line.options.CallID)
	s.Equal(store.LegUnanswered, s.legCalled(leg).EndReason)
}

func (s *MeteringSuite) TestAPersonWhoAnswersTheSecondTryIsGivenTheSecondLeg() {
	line := s.line()
	first := s.rings(line)
	s.stopped(line, first)
	s.clock.advance(time.Minute)
	second := s.rings(line)

	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)

	s.False(s.legCalled(first).Connected())
	s.True(s.legCalled(second).Connected())
	s.stopped(line, second)
	s.Equal([]string{first}, s.vendor.hungUp, onTheCall)
}

func (s *MeteringSuite) TestAPersonOfASecondTryIsNotHungUpWhenTheFirstLegIsStillOpen() {
	line := s.line()
	first := s.rings(line)
	s.vendor.err = errors.New("vendor down")
	s.stopped(line, first)
	s.vendor.err, s.vendor.hungUp = nil, nil
	s.clock.advance(time.Minute)
	second := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)

	s.stopped(line, second)

	s.Empty(s.vendor.hungUp, onTheCall)
}

func (s *MeteringSuite) TestAPersonIsNotHungUpAfterAnUnansweredAPITransferToTheSameNumber() {
	line := s.line()
	s.transfer(line.options.CallID, transferredNumber)
	s.clock.advance(2 * time.Minute)
	leg := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, transferredNumber)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp, onTheCall)
}

func (s *MeteringSuite) TestAPersonWhoJoinsAsTheNumberThatCalledIsNotHungUp() {
	line := s.line()
	s.transfer(line.options.CallID, secondNumber)
	s.clock.advance(time.Second)
	leg := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, s.e164)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp, onTheCall)
}

func (s *MeteringSuite) TestAPersonWithNoNumberIsNotHungUpWhenTheFirstLegWasPlacedFromAnotherOne() {
	line := s.line()
	s.otherLeg(line, 0, "+15125550999")
	s.clock.advance(time.Second)
	leg := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, "")

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp, onTheCall)
}

func (s *MeteringSuite) TestAPhoneRingsOnWhenAnotherJoinedAfterItsDialAndLeft() {
	line := s.line()
	s.transfer(line.options.CallID, secondNumber)
	s.clock.advance(time.Second)
	leg := s.rings(line)
	s.joined(defaultCallType, line.options.CallID, transferredSession, secondNumber)
	s.left(defaultCallType, line.options.CallID, transferredSession)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp)
}

func (s *MeteringSuite) TestAPhoneIsHungUpWhenAnEarlierTransfersPersonIsOnTheCall() {
	line := s.line()
	s.transfer(line.options.CallID, secondNumber)
	s.joined(defaultCallType, line.options.CallID, transferredSession, secondNumber)
	s.clock.advance(time.Second)
	leg := s.rings(line)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
}

func (s *MeteringSuite) TestAPhoneIsHungUpWhenThePlacedCallsPersonIsOnTheCall() {
	placed := s.place()
	s.joined(defaultCallType, placed.CallID, transferredSession, "+15125550123")
	s.clock.advance(time.Second)
	line := s.service.Line(s.ctx, LineOptions{Owner: s.owner(), From: s.e164, CallID: placed.CallID})
	leg := s.rings(line)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
}

func (s *MeteringSuite) TestAPhoneIsHungUpWhenOnlyTheCallerJoinedAfterItsDial() {
	callID := "call-" + uuid.NewString()
	line := s.service.Line(s.ctx, LineOptions{Owner: s.owner(), From: s.e164, CallID: callID})
	leg := s.rings(line)
	s.clock.advance(time.Second)
	s.arrived(callID)
	s.joined(defaultCallType, callID, callerSession, callerNumber)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
}

func (s *MeteringSuite) TestAPhoneIsHungUpWhenAnotherAppsCallWithTheSameIDWasJoined() {
	line := s.line()
	leg := s.rings(line)
	s.otherLeg(line, 7, s.e164)
	s.connected(store.AppScope{App: 7}, line.options.CallID)

	s.stopped(line, leg)

	s.Equal([]string{leg}, s.vendor.hungUp)
}

// A leg pinned to the deployment's own app is of the same call as one with no pin.
func (s *MeteringSuite) TestAPhoneRingsOnWhenAPhonePinnedToTheDeploymentsAppJoined() {
	line := s.line()
	leg := s.rings(line)
	app := s.service.apps.DeploymentApp()
	s.otherLeg(line, app, s.e164)
	s.connected(store.AppScope{App: app}, line.options.CallID)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp)
}

func (s *MeteringSuite) TestAPhoneRingsOnWhenWhoJoinedCannotBeRead() {
	line := s.line()
	leg := s.rings(line)
	s.failing.fail(`started_at >= `, 1)

	s.stopped(line, leg)

	s.Empty(s.vendor.hungUp)
	s.Equal(1, s.logs.count("WARN", notHungUp))
	s.Nil(s.legCalled(leg).EndedAt)
}

// otherLeg opens a second ringing phone in the call of line, in app, placed from local.
func (s *MeteringSuite) otherLeg(line *Line, app int64, local string) {
	s.service.OpenLeg(s.ctx, s.owner(), store.CallLeg{StreamAppPK: app, CallType: defaultCallType, CallID: line.options.CallID,
		Vendor: s.vendor.vendor, Direction: store.Outbound, LocalNumber: local, RemoteNumber: secondNumber}, false)
}

// connected is a phone joining the call, as a participant event of scope's app says.
func (s *MeteringSuite) connected(scope store.AppScope, callID string) {
	s.Require().NoError(s.service.Connect(s.ctx, scope, defaultCallType, callID, "session-1", transferredSession, secondNumber, time.Time{}))
}
