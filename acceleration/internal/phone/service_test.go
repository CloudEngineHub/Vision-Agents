package phone

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

type ServiceSuite struct {
	suite.Suite
}

func TestService(t *testing.T) { suite.Run(t, new(ServiceSuite)) }

// A dashboard reads both series of Stream trunk passwords before the first fallback or open.
// Only a run without the integration tag proves it, since the integration suites count both
// series before this test runs.
func (s *ServiceSuite) TestTheCountersOfStreamTrunkPasswordsAreServedFromTheStart() {
	s.True(appkeystest.Served(s.T(), "stream_trunk"))
}

// The same holds for the trunk passwords of parked call bridges.
func (s *ServiceSuite) TestTheCountersOfCallBridgePasswordsAreServedFromTheStart() {
	s.True(appkeystest.Served(s.T(), "call_bridge"))
}

func (s *ServiceSuite) TestEachCallResultIsAnOutcome() {
	for result, want := range map[CallResult]outcome.Outcome{
		CallCompleted: outcome.Completed,
		CallBusy:      outcome.Busy,
		CallNoAnswer:  outcome.NoAnswer,
		CallFailed:    outcome.Failed,
		CallCanceled:  outcome.Canceled,
	} {
		got, err := outcomeOf(result)
		s.Require().NoError(err)
		s.Equal(want, got, string(result))
	}
}

func (s *ServiceSuite) TestANonFinalResultIsNoOutcome() {
	got, err := outcomeOf("")
	s.Require().NoError(err)

	s.Empty(got)
}

func (s *ServiceSuite) TestAnUnknownResultIsRefused() {
	_, err := outcomeOf(CallResult("voicemail"))

	s.ErrorContains(err, "voicemail")
}

// TestANewServiceMakesOnlyTheStartSeriesOfItsVendor catches a service that seeds every vendor of
// its registry when it starts, so a process that never has a call holds 80 series for each vendor.
// The start series are the 13 outcome and 3 short-call series (outcome/AGENTS.md).
func (s *ServiceSuite) TestANewServiceMakesOnlyTheStartSeriesOfItsVendor() {
	vendor := "vendor-" + rand.Text()

	_, err := NewService(ServiceOptions{Registry: NewRegistry(Config{Vendors: []Vendor{{Vendor: vendor}}}), Store: &store.Store{}})

	s.Require().NoError(err)
	s.Equal(phoneSeries{exposed: 16}, phoneSeriesOf(s.T(), vendor))
}

// TestTheServiceCountsCallsUnderItsRegistrysVendorsAndSIPTrunk catches a registry vendor or
// sip_trunk counted as `other`. Another test may already have made sip_trunk's series, so its
// check can only fail in a run where none did.
func (s *ServiceSuite) TestTheServiceCountsCallsUnderItsRegistrysVendorsAndSIPTrunk() {
	vendor := "vendor-" + rand.Text()
	service, err := NewService(ServiceOptions{Registry: NewRegistry(Config{Vendors: []Vendor{{Vendor: vendor}}}), Store: &store.Store{}})
	s.Require().NoError(err)

	service.Outcomes().Seed(vendor)
	service.Outcomes().Seed(SIPTrunkVendor)

	s.Equal(phoneSeries{exposed: 80}, phoneSeriesOf(s.T(), vendor))
	s.Equal(80, phoneSeriesOf(s.T(), SIPTrunkVendor).exposed)
}

// phoneSeries is what /metrics shows of one vendor's phone series.
type phoneSeries struct {
	// exposed is how many series it shows: one a counter, and one a bucket, +Inf, _sum and _count
	// of each histogram.
	exposed int
	// counted is every counter's value and every histogram's count, added up.
	counted float64
}

// phoneSeriesOf reads the phone series of vendor off the registry /metrics serves.
func phoneSeriesOf(t *testing.T, vendor string) phoneSeries {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var got phoneSeries
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "router_phone_") {
			continue
		}
		for _, metric := range family.GetMetric() {
			if !slices.ContainsFunc(metric.GetLabel(), func(pair *dto.LabelPair) bool {
				return pair.GetName() == "vendor" && pair.GetValue() == vendor
			}) {
				continue
			}
			got.exposed++
			got.counted += metric.GetCounter().GetValue()
			if histogram := metric.GetHistogram(); histogram != nil {
				got.exposed += len(histogram.GetBucket()) + 2
				got.counted += float64(histogram.GetSampleCount())
			}
		}
	}
	return got
}

func (s *ServiceSuite) TestAPlacingTheDatabaseFailedIsAPlacingFailure() {
	err := notPlaced(context.Background(), errors.New("lock timeout"))

	s.ErrorIs(err, ErrNotPlaced)
	s.ErrorIs(err, ErrPlacingFailed)
}

func (s *ServiceSuite) TestAPlacingCutOffByItsContextIsNoPlacingFailure() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := notPlaced(ctx, ctx.Err())

	s.ErrorIs(err, ErrNotPlaced)
	s.NotErrorIs(err, ErrPlacingFailed, "a shutdown rings the contact again at once")
}

// A failure a second try would meet again is lasting; a read that failed is not. Which of them
// a campaign ends the contact on is TestOnlyAFailureEveryLaterTryMeetsIsMarkedCannotDial.
func (s *ServiceSuite) TestOnlyAFailureASecondTryMeetsIsLasting() {
	for _, err := range []error{ErrInvalid, store.ErrNoNumber, store.ErrNoSIPTrunk, ErrNoStream, ErrNoSealerToCall, ErrNotConfigured,
		ErrSIPTrunksDisabled, streamapp.ErrNoIdentity, streamapp.ErrStreamAppMoved, streamapp.ErrStreamAppDisconnected,
		streamapp.ErrReadOnly, streamapp.ErrDeploymentAppMismatch, lastingError{errors.New("telnyx: no api key")}} {
		s.True(lasting(stack.Wrap(err)), err.Error())
	}
	s.False(lasting(errors.New("store: number: read tcp: i/o timeout")))
}

// A call that failed before it was sent is marked cannot-dial only for a failure every later
// try meets, so a campaign ends the contact; anything else is marked never dialed, so it is
// tried again. Catches ErrNoIdentity marked cannot-dial: in app mode a gateway mint or a
// database blip answers it too, and one blip would end every contact a campaign dialed.
func (s *ServiceSuite) TestOnlyAFailureEveryLaterTryMeetsIsMarkedCannotDial() {
	cases := []struct {
		err        error
		cannotDial bool
	}{
		{ErrInvalid, true},
		{store.ErrNoNumber, true},
		{store.ErrNoSIPTrunk, true},
		{store.ErrNumberHeldElsewhere, true},
		{store.ErrCallTaken, true},
		{ErrNoStream, true},
		{ErrNoSealerToCall, true},
		{ErrNotConfigured, true},
		{ErrSIPTrunksDisabled, true},
		{streamapp.ErrStreamAppMoved, true},
		{streamapp.ErrStreamAppDisconnected, true},
		{streamapp.ErrReadOnly, true},
		{streamapp.ErrDeploymentAppMismatch, true},
		{lastingError{errors.New("telnyx: no api key")}, true},
		{streamapp.ErrNoIdentity, false},
		{fmt.Errorf("%w: %w", streamapp.ErrNoIdentity, errors.New("gateway: mint: 503")), false},
		{errors.New("store: number: read tcp: i/o timeout"), false},
	}
	for _, c := range cases {
		marked := unsent(stack.Wrap(c.err))
		s.ErrorIs(marked, c.err, "the failure keeps its own kind")
		if c.cannotDial {
			s.ErrorIs(marked, ErrCannotDial, c.err.Error())
			s.NotErrorIs(marked, ErrNotDialed, c.err.Error())
		} else {
			s.ErrorIs(marked, ErrNotDialed, c.err.Error())
			s.NotErrorIs(marked, ErrCannotDial, c.err.Error())
		}
	}
}
