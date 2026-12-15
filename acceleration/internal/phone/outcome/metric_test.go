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

// SeriesSuite checks one vendor's start series before its first call, and all its series at 0 after it.
// Each test uses its own vendor, to read only series that test made.
type SeriesSuite struct {
	suite.Suite
	vendor string
	// second is another vendor the keeper names. Most tests never call it, to check that one vendor's call
	// leaves the other's lazy series unmade.
	second string
	keeper *Keeper
}

func TestSeriesSuite(t *testing.T) { suite.Run(t, new(SeriesSuite)) }

func (s *SeriesSuite) SetupTest() {
	s.vendor, s.second = "vendor-"+rand.Text(), "vendor-"+rand.Text()
	s.keeper = NewKeeper(nil, time.Now, []string{s.vendor, s.second}, slog.New(slog.DiscardHandler))
}

func (s *SeriesSuite) series(vendor string) map[string]float64 { return seriesOf(s.T(), vendor) }

// seriesOf returns the phone series of vendor that /metrics shows, keyed by metric, direction and outcome or code.
// A counter gives its value and a histogram gives its sample count.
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

// exposedOf returns how many series /metrics shows for vendor. A histogram shows one series for each bucket
// and one each for +Inf, _sum and _count.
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

// phoneMetricsOf returns the router_phone_ metrics of vendor that /metrics shows.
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

// zeroSet returns every series a vendor has at 0 after its first call, as AGENTS.md lists them.
// The post-dial histogram is one key here, so it has 67 keys where /metrics shows 80.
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

// startSet returns the 16 series a keeper makes at 0 at start for each vendor it names: 13 outcomes and 3 short calls.
// AGENTS.md lists them.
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

// zeroSetAnd returns zeroSet with the outcome series of the given direction and outcome set to 1.
func zeroSetAnd(direction, outcome string) map[string]float64 {
	want := zeroSet()
	want["router_phone_call_outcomes_total "+direction+" "+outcome] = 1
	return want
}

// TestAKeeperThatHeardOfNoCallMakesOnlyTheStartSeriesOfItsVendors fails if the keeper makes every series of
// its vendors at start. It also fails if an outcome or short-call series is left for the first call.
func (s *SeriesSuite) TestAKeeperThatHeardOfNoCallMakesOnlyTheStartSeriesOfItsVendors() {
	s.Equal(startSet(), s.series(s.vendor))
	s.Equal(startSet(), s.series(s.second))
	s.Equal(16, exposedOf(s.T(), s.vendor), "13 outcomes and 3 short-call series")
}

// TestAnArrivingCallTheRouterRefusedIsCountedFromZero fails if a refused arriving call creates its own series
// when it is counted. increase() reads a series that first appears with a value as no change, so it would miss
// that count.
func (s *SeriesSuite) TestAnArrivingCallTheRouterRefusedIsCountedFromZero() {
	s.Require().Equal(startSet(), s.series(s.vendor))

	s.keeper.count(context.Background(), Key{}, s.vendor, inbound, Failed, nil, time.Now())

	s.Equal(zeroSetAnd(inbound, string(Failed)), s.series(s.vendor))
}

// TestTheFirstCallOfAVendorMakesEveryOneOfItsSeriesAtZeroAndNoOtherVendors fails if the seed misses a series,
// or seeds a vendor that has no call. /metrics shows 80 series for a vendor (see AGENTS.md): 16 at start and 64
// at its first call.
func (s *SeriesSuite) TestTheFirstCallOfAVendorMakesEveryOneOfItsSeriesAtZeroAndNoOtherVendors() {
	s.keeper.Seed(s.vendor)

	s.Equal(zeroSet(), s.series(s.vendor))
	s.Equal(80, exposedOf(s.T(), s.vendor))
	s.Equal(startSet(), s.series(s.second))
}

// TestEachVendorIsSeededOnItsOwnFirstCall catches a keeper that seeds the first vendor it hears of
// and then treats every later vendor as already seeded.
func (s *SeriesSuite) TestEachVendorIsSeededOnItsOwnFirstCall() {
	s.keeper.Seed(s.vendor)

	s.keeper.Seed(s.second)

	s.Equal(zeroSet(), s.series(s.vendor))
	s.Equal(zeroSet(), s.series(s.second))
}

// TestACountWithNoEarlierCallOfItsVendorSeedsTheVendorToo catches a count that makes only its own series.
// A node that first hears of a call when it counts that call must seed the vendor's other series too.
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

// TestASecondSeedLeavesTheCounts catches a seed that sets a counted series back to 0.
// A second seed of the same vendor, from this keeper or another, must keep the counts.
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

// TestACallOfAVendorTheKeeperDoesNotNameSeedsOther fails if a call of a vendor the keeper does not name does not
// seed `other`, which holds the counts of all unnamed vendors. It only checks that each series exists, because
// an earlier test may already have counted under `other`.
func (s *SeriesSuite) TestACallOfAVendorTheKeeperDoesNotNameSeedsOther() {
	s.keeper.Seed("raw-" + rand.Text())

	got := s.series(otherVendor)
	for series := range zeroSet() {
		s.Contains(got, series)
	}
}

// TestCallsOfManyUnnamedVendorsKeepOneSeedEntry fails if the seed is keyed by the raw vendor name. Every new
// name would then add an entry to the keeper's seeds, but all those calls count under `other`.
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

// TestFirstCallsOfOneVendorAtOnceAreEachCountedOnItsSeededSeries fails if first calls of one vendor at the same
// time race on the keeper's seeds or lose a count. Run it with -race.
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

// TestANewKeeperMakesTheStartSeriesOfEachVendorItNamesAndOfOther fails if the keeper makes more than the start
// series, or leaves out a vendor or `other`. It drops every phone series first, since other tests made some.
func (s *SeriesSuite) TestANewKeeperMakesTheStartSeriesOfEachVendorItNamesAndOfOther() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, []string{s.vendor, s.second}, slog.New(slog.DiscardHandler))

	s.Equal(map[string]map[string]float64{s.vendor: startSet(), s.second: startSet(), otherVendor: startSet()},
		PhoneSeries(s.T()))
}

// TestAKeeperThatNamesOneVendorMakesOthersStartSeriesToo catches a keeper that makes the start series of `other`
// only when it names several vendors.
func (s *SeriesSuite) TestAKeeperThatNamesOneVendorMakesOthersStartSeriesToo() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, []string{s.vendor}, slog.New(slog.DiscardHandler))

	s.Equal(map[string]map[string]float64{s.vendor: startSet(), otherVendor: startSet()}, PhoneSeries(s.T()))
}

// TestAKeeperThatNamesNoVendorMakesNoSeries catches the session manager's keeper making the start series of
// `other` in every process, although it counts no call.
func (s *SeriesSuite) TestAKeeperThatNamesNoVendorMakesNoSeries() {
	s.Require().NoError(DropPhoneSeries())

	NewKeeper(nil, time.Now, nil, slog.New(slog.DiscardHandler))

	s.Empty(PhoneSeries(s.T()))
}
