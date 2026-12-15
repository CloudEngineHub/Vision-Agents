package outcome

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// DroppedSuite is the rule that tells a dropped call from a completed one: the session of an
// answered call, as it was when the call's leg ended.
type DroppedSuite struct {
	suite.Suite
	ended time.Time
}

func TestDroppedSuite(t *testing.T) { suite.Run(t, new(DroppedSuite)) }

func (s *DroppedSuite) SetupTest() { s.ended = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC) }

// closed is a session that closed d after the leg ended (before it, when d is negative).
func (s *DroppedSuite) closed(d time.Duration, reason string) store.AgentSession {
	return store.AgentSession{ClosedAt: new(s.ended.Add(d)), EndReason: reason}
}

func (s *DroppedSuite) TestASessionStillOpenWhenThePhoneLeftDidNotDropTheCall() {
	s.False(leftOnTheLine(store.AgentSession{}, s.ended), "the caller or the network hung up first")
}

func (s *DroppedSuite) TestASessionStoppedBeforeThePhoneLeftDroppedTheCall() {
	s.True(leftOnTheLine(s.closed(-time.Second, ""), s.ended))
}

func (s *DroppedSuite) TestASessionStoppedAsThePhoneLeftDroppedTheCall() {
	s.True(leftOnTheLine(s.closed(0, ""), s.ended))
}

func (s *DroppedSuite) TestASessionThatClosedAfterThePhoneLeftDidNotDropTheCall() {
	s.False(leftOnTheLine(s.closed(time.Millisecond, ""), s.ended))
}

func (s *DroppedSuite) TestAnAgentThatHungUpDidNotDropTheCall() {
	s.False(leftOnTheLine(s.closed(-time.Second, "agent_hangup"), s.ended))
}

func (s *DroppedSuite) TestAnAgentThatTransferredDidNotDropTheCall() {
	s.False(leftOnTheLine(s.closed(-time.Second, "transferred"), s.ended))
}

func (s *DroppedSuite) TestAnAgentThatLeftAVoicemailDidNotDropTheCall() {
	s.False(leftOnTheLine(s.closed(-time.Second, "voicemail"), s.ended))
}

func (s *DroppedSuite) TestASessionThatFollowedTheCallersHangUpDidNotDropTheCall() {
	s.False(leftOnTheLine(s.closed(-time.Second, "hangup"), s.ended))
}

func (s *DroppedSuite) TestASessionThatGaveUpWaitingBeforeThePhoneJoinedDroppedTheCall() {
	s.True(leftOnTheLine(s.closed(-time.Second, "start"), s.ended), "the caller answered an agent already gone")
	s.True(leftOnTheLine(s.closed(-time.Second, "unanswered"), s.ended))
}

// CarrierSuite is how a vendor's report of a call's carrier is labelled and when it counts.
type CarrierSuite struct {
	suite.Suite
	ended time.Time
}

func TestCarrierSuite(t *testing.T) { suite.Run(t, new(CarrierSuite)) }

func (s *CarrierSuite) SetupTest() { s.ended = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC) }

func (s *CarrierSuite) TestAResponseCodeOfRFC3261IsItsOwnLabel() {
	for code, label := range map[int]string{200: "200", 404: "404", 486: "486", 487: "487", 503: "503", 603: "603"} {
		got, ok := sipCodeLabel(code)
		s.True(ok, code)
		s.Equal(label, got)
	}
}

func (s *CarrierSuite) TestAnyOtherFinalCodeIsCountedAsItsClass() {
	for code, label := range map[int]string{299: "2xx", 399: "3xx", 429: "4xx", 599: "5xx", 607: "6xx", 699: "6xx"} {
		got, ok := sipCodeLabel(code)
		s.True(ok, code)
		s.Equal(label, got)
	}
}

func (s *CarrierSuite) TestACodeThatIsNoFinalResponseIsNotCounted() {
	for _, code := range []int{0, -486, 100, 180, 199, 700, 4860} {
		_, ok := sipCodeLabel(code)
		s.False(ok, code)
	}
}

func (s *CarrierSuite) TestACallAnsweredForUnderSixSecondsIsShort() {
	s.True(isShort(0))
	s.True(isShort(5999 * time.Millisecond))
	s.False(isShort(6 * time.Second))
	s.False(isShort(-time.Second), "a join dated after the end")
}

func (s *CarrierSuite) TestAnUndecidedCallHasNoFinalReport() {
	s.False(finalReportKept(Call{}))
}

func (s *CarrierSuite) TestAnOutcomeDecidedWhileTheLegIsUpCameFromAReport() {
	s.True(finalReportKept(Call{Outcome: Busy, DecidedAt: new(s.ended)}))
}

func (s *CarrierSuite) TestAnOutcomeDecidedBeforeTheEndCameFromAReport() {
	s.True(finalReportKept(Call{Outcome: Busy, DecidedAt: new(s.ended.Add(-time.Second)), EndedAt: new(s.ended)}))
}

func (s *CarrierSuite) TestAnOutcomeDecidedAtTheEndCameFromTheEnd() {
	s.False(finalReportKept(Call{Outcome: NoAnswer, DecidedAt: new(s.ended), EndedAt: new(s.ended)}))
	s.False(finalReportKept(Call{Outcome: Completed, DecidedAt: new(s.ended.Add(time.Second)), EndedAt: new(s.ended)}),
		"a join after the end")
}

// SeriesSuite checks the series of one vendor: its start series before its first call, all at 0 after it.
// Each test uses its own vendor, so it reads only series it made.
type SeriesSuite struct {
	suite.Suite
	vendor string
	// second is another vendor the keeper names, which no test calls.
	second string
	keeper *Keeper
}

func TestSeriesSuite(t *testing.T) { suite.Run(t, new(SeriesSuite)) }

func (s *SeriesSuite) SetupTest() {
	s.vendor, s.second = "vendor-"+rand.Text(), "vendor-"+rand.Text()
	s.keeper = NewKeeper(nil, time.Now, []string{s.vendor, s.second}, slog.New(slog.DiscardHandler))
}

func (s *SeriesSuite) series(vendor string) map[string]float64 { return seriesOf(s.T(), vendor) }

// seriesOf is every phone series of vendor in the registry /metrics serves, by metric, direction
// and the label that tells them apart (outcome or code): a counter's value, a histogram's count.
func seriesOf(t *testing.T, vendor string) map[string]float64 {
	got := map[string]float64{}
	for _, metric := range phoneMetricsOf(t, vendor) {
		key := metric.family + " " + metric.labels["direction"] + " " + metric.labels["outcome"] + metric.labels["code"]
		if histogram := metric.GetHistogram(); histogram != nil {
			got[key] = float64(histogram.GetSampleCount())
		} else {
			got[key] = metric.GetCounter().GetValue()
		}
	}
	return got
}

// exposedOf is how many series /metrics shows for vendor: one for each counter, and for each
// histogram one a bucket, one for +Inf, one for _sum and one for _count.
func exposedOf(t *testing.T, vendor string) int {
	exposed := 0
	for _, metric := range phoneMetricsOf(t, vendor) {
		exposed++
		if histogram := metric.GetHistogram(); histogram != nil {
			exposed += len(histogram.GetBucket()) + 2
		}
	}
	return exposed
}

type phoneMetric struct {
	*dto.Metric
	family string
	labels map[string]string
}

// phoneMetricsOf is every router_phone_ metric of vendor that the registry /metrics serves holds.
func phoneMetricsOf(t *testing.T, vendor string) []phoneMetric {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var metrics []phoneMetric
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "router_phone_") {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			if labels["vendor"] == vendor {
				metrics = append(metrics, phoneMetric{Metric: metric, family: family.GetName(), labels: labels})
			}
		}
	}
	return metrics
}

// zeroSet is every series a vendor has once the keeper heard of its first call, at 0, as the
// package's AGENTS.md lists them: the start series, and the SIP response and post-dial delay series.
func zeroSet() map[string]float64 {
	want := startSet()
	want["router_phone_post_dial_delay_seconds outbound "] = 0
	for _, code := range sipCodes {
		want["router_phone_call_sip_responses_total outbound "+strconv.Itoa(code)] = 0
	}
	for _, class := range []string{"2xx", "3xx", "4xx", "5xx", "6xx"} {
		want["router_phone_call_sip_responses_total outbound "+class] = 0
	}
	return want
}

// startSet is the series a keeper makes at start for each vendor it names, at 0, as the package's
// AGENTS.md lists them: every outcome and every short-call series, which the alerts read. It has 16
// series: 13 outcomes and 3 short calls.
func startSet() map[string]float64 {
	want := map[string]float64{
		"router_phone_short_calls_total inbound ":  0,
		"router_phone_short_calls_total outbound ": 0,
		"router_phone_short_calls_total transfer ": 0,
	}
	for _, outcome := range []string{"completed", "busy", "no_answer", "failed", "canceled", "unknown", "dropped", "refused"} {
		want["router_phone_call_outcomes_total outbound "+outcome] = 0
	}
	for _, outcome := range []string{"completed", "failed", "dropped"} {
		want["router_phone_call_outcomes_total inbound "+outcome] = 0
	}
	for _, outcome := range []string{"completed", "unknown"} {
		want["router_phone_call_outcomes_total transfer "+outcome] = 0
	}
	return want
}

// zeroSetAnd is zeroSet with the outcome series of direction at 1.
func zeroSetAnd(direction, outcome string) map[string]float64 {
	want := zeroSet()
	want["router_phone_call_outcomes_total "+direction+" "+outcome] = 1
	return want
}

// TestAKeeperThatHeardOfNoCallMakesOnlyTheStartSeriesOfItsVendors catches a keeper that seeds
// every series of the vendors it names when it is made, as every router and worker process did,
// or one that leaves an outcome or a short-call series for the first call.
func (s *SeriesSuite) TestAKeeperThatHeardOfNoCallMakesOnlyTheStartSeriesOfItsVendors() {
	s.Equal(startSet(), s.series(s.vendor))
	s.Equal(startSet(), s.series(s.second))
	s.Equal(16, exposedOf(s.T(), s.vendor), "13 outcomes and 3 short-call series")
}

// TestAnArrivingCallTheRouterRefusedIsCountedFromZero catches a refused arriving call whose series
// is made by its own count, which increase() reads as no change.
func (s *SeriesSuite) TestAnArrivingCallTheRouterRefusedIsCountedFromZero() {
	s.Require().Equal(startSet(), s.series(s.vendor))

	s.keeper.count(context.Background(), Key{}, s.vendor, inbound, Failed, nil, time.Now())

	s.Equal(zeroSetAnd(inbound, string(Failed)), s.series(s.vendor))
}

// TestTheFirstCallOfAVendorMakesEveryOneOfItsSeriesAtZeroAndNoOtherVendors catches a seed that
// misses a series or seeds a vendor with no call. One vendor has 80 series (see AGENTS.md): 16
// at start and 64 at its first call.
func (s *SeriesSuite) TestTheFirstCallOfAVendorMakesEveryOneOfItsSeriesAtZeroAndNoOtherVendors() {
	s.keeper.Seed(s.vendor)

	s.Equal(zeroSet(), s.series(s.vendor))
	s.Equal(80, exposedOf(s.T(), s.vendor))
	s.Equal(startSet(), s.series(s.second))
}

// TestEachVendorIsSeededOnItsOwnFirstCall catches a keeper that seeds only the first vendor it
// hears of and takes the next one as seeded.
func (s *SeriesSuite) TestEachVendorIsSeededOnItsOwnFirstCall() {
	s.keeper.Seed(s.vendor)

	s.keeper.Seed(s.second)

	s.Equal(zeroSet(), s.series(s.vendor))
	s.Equal(zeroSet(), s.series(s.second))
}

// TestACountWithNoEarlierCallOfItsVendorSeedsTheVendorToo catches a count that only makes its own
// series, as it does on a node that hears of a call first when it counts it.
func (s *SeriesSuite) TestACountWithNoEarlierCallOfItsVendorSeedsTheVendorToo() {
	want := zeroSet()
	want["router_phone_call_outcomes_total outbound busy"] = 1
	want["router_phone_call_sip_responses_total outbound 486"] = 1
	want["router_phone_post_dial_delay_seconds outbound "] = 1

	s.keeper.count(context.Background(), Key{}, s.vendor, outbound, Busy, nil, time.Now())
	s.keeper.countReport(Call{Vendor: s.vendor}, Report{Outcome: Busy, SIPCode: 486, PostDialDelay: 2 * time.Second}, time.Now())

	s.Equal(want, s.series(s.vendor))
	s.Equal(startSet(), s.series(s.second))
}

func (s *SeriesSuite) TestAnInboundCallMovesItsOwnSeries() {
	want := zeroSet()
	want["router_phone_call_outcomes_total inbound failed"] = 1

	s.keeper.Seed(s.vendor)
	s.keeper.count(context.Background(), Key{}, s.vendor, inbound, Failed, nil, time.Now())

	s.Equal(want, s.series(s.vendor))
}

// TestATransfersLegMovesItsOwnSeries catches a transfer's leg counted under a series seed did not
// set to 0, or under outbound.
func (s *SeriesSuite) TestATransfersLegMovesItsOwnSeries() {
	want := zeroSet()
	want["router_phone_call_outcomes_total transfer completed"] = 1
	want["router_phone_short_calls_total transfer "] = 1
	answered := time.Now()

	s.keeper.Seed(s.vendor)
	s.keeper.countTransfer(Leg{Vendor: s.vendor, AnsweredAt: &answered}, answered.Add(time.Second))

	s.Equal(want, s.series(s.vendor))
}

// TestASecondSeedLeavesTheCounts catches a seed that sets a series back to 0: another keeper, or
// the same one, hearing of a vendor again must leave what was counted.
func (s *SeriesSuite) TestASecondSeedLeavesTheCounts() {
	raw := "raw-" + rand.Text()
	s.keeper.count(context.Background(), Key{}, s.vendor, outbound, Failed, nil, time.Now())
	s.keeper.count(context.Background(), Key{}, raw, outbound, Failed, nil, time.Now())
	before := s.series(otherVendor)["router_phone_call_outcomes_total outbound failed"]

	s.keeper.Seed(s.vendor)
	NewKeeper(nil, time.Now, []string{s.vendor}, slog.New(slog.DiscardHandler)).Seed(s.vendor)
	NewKeeper(nil, time.Now, nil, slog.New(slog.DiscardHandler)).Seed(raw)

	s.Equal(1.0, s.series(s.vendor)["router_phone_call_outcomes_total outbound failed"])
	s.Equal(before, s.series(otherVendor)["router_phone_call_outcomes_total outbound failed"])
}

func (s *SeriesSuite) TestAVendorTheKeeperDoesNotNameIsCountedAsOtherAndMakesNoSeries() {
	raw := "raw-" + rand.Text()
	before := s.series(otherVendor)["router_phone_call_outcomes_total outbound failed"]

	s.keeper.count(context.Background(), Key{}, raw, outbound, Failed, nil, time.Now())

	s.Empty(s.series(raw))
	s.Equal(before+1, s.series(otherVendor)["router_phone_call_outcomes_total outbound failed"])
}

// TestACallOfAVendorTheKeeperDoesNotNameSeedsOther catches a seed that leaves out `other`. An
// earlier test may have made other's series, so this test only checks that each one exists.
func (s *SeriesSuite) TestACallOfAVendorTheKeeperDoesNotNameSeedsOther() {
	s.keeper.Seed("raw-" + rand.Text())

	got := s.series(otherVendor)
	for series := range zeroSet() {
		s.Contains(got, series)
	}
}

// TestCallsOfManyUnnamedVendorsKeepOneSeedEntry catches a seed keyed by the raw vendor string:
// a caller with many vendor names would grow the keeper's seeds with each one, though the series
// stay under `other`.
func (s *SeriesSuite) TestCallsOfManyUnnamedVendorsKeepOneSeedEntry() {
	for range 20 {
		raw := "raw-" + rand.Text()
		s.keeper.Seed(raw)
		s.keeper.count(context.Background(), Key{}, raw, inbound, Failed, nil, time.Now())
		s.keeper.countTransfer(Leg{Vendor: raw}, time.Now())
		s.keeper.countReport(Call{Vendor: raw}, Report{Ringing: true, Word: "ringing"}, time.Now())
	}

	var keys []any
	s.keeper.seeds.Range(func(key, _ any) bool {
		keys = append(keys, key)
		return true
	})
	s.Equal([]any{otherVendor}, keys)
}

// TestFirstCallsOfOneVendorAtOnceAreEachCountedOnItsSeededSeries catches a seed that is not safe
// for calls that arrive at the same time: a race on what the keeper seeded, or a count lost.
// Run it with -race.
func (s *SeriesSuite) TestFirstCallsOfOneVendorAtOnceAreEachCountedOnItsSeededSeries() {
	const calls = 16
	want := zeroSet()
	want["router_phone_call_outcomes_total inbound failed"] = calls
	start := make(chan struct{})
	var counting sync.WaitGroup
	for i := range calls {
		counting.Go(func() {
			<-start
			if i%2 == 0 {
				s.keeper.Seed(s.vendor)
			}
			s.keeper.count(context.Background(), Key{}, s.vendor, inbound, Failed, nil, time.Now())
		})
	}

	close(start)
	counting.Wait()

	s.Equal(want, s.series(s.vendor))
	s.Equal(startSet(), s.series(s.second))
}

// TestANewKeeperMakesTheStartSeriesOfEachVendorItNamesAndOfOther catches a keeper that makes
// more than the start series when it is made, or leaves out a vendor or `other`. It drops every
// phone series first, since other tests made some; the tests of this package run one at a time.
func (s *SeriesSuite) TestANewKeeperMakesTheStartSeriesOfEachVendorItNamesAndOfOther() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, []string{s.vendor, s.second}, slog.New(slog.DiscardHandler))

	s.Equal(map[string]map[string]float64{s.vendor: startSet(), s.second: startSet(), otherVendor: startSet()},
		PhoneSeries(s.T()))
}

// TestAKeeperThatNamesOneVendorMakesOthersStartSeriesToo catches `other` made only when a keeper
// names several vendors.
func (s *SeriesSuite) TestAKeeperThatNamesOneVendorMakesOthersStartSeriesToo() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, []string{s.vendor}, slog.New(slog.DiscardHandler))

	s.Equal(map[string]map[string]float64{s.vendor: startSet(), otherVendor: startSet()}, PhoneSeries(s.T()))
}

// TestAKeeperThatNamesNoVendorMakesNoSeries catches the session manager's keeper, which counts no
// call, making `other`'s start series in every process.
func (s *SeriesSuite) TestAKeeperThatNamesNoVendorMakesNoSeries() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, nil, slog.New(slog.DiscardHandler))

	s.Empty(PhoneSeries(s.T()))
}
