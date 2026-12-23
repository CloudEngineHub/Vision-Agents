//go:build integration

package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

type RunnerSuite struct {
	suite.Suite
	ctx   context.Context
	store *store.Store

	clock       *clock
	dialer      *stubDialer
	transcripts *stubTranscripts
	classifier  *stubClassifier
	runner      *Runner
	customerID  string
	// failing fails the next reads of the phone's call record.
	failing *failingCallReads
	unrang  *failingWrites
	// unrenewed fails renewals of a lease.
	unrenewed *failingWrites
	stalling  *stallingRangs
}

func TestRunnerSuite(t *testing.T) {
	suite.Run(t, new(RunnerSuite))
}

func (s *RunnerSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN not set")
	}
	s.ctx = context.Background()
	opened, err := store.Open(testenv.Database(dsn, "campaign_runner"))
	s.Require().NoError(err)
	s.Require().NoError(opened.Migrate(s.ctx))
	s.store = opened
	s.failing = &failingCallReads{}
	s.unrang = &failingWrites{match: isRang}
	s.unrenewed = &failingWrites{match: func(query string) bool {
		return strings.HasPrefix(query, `UPDATE "campaign_contacts"`) && strings.Contains(query, "lease_until = now() + make_interval")
	}}
	s.stalling = &stallingRangs{}
	opened.GlobalDB().AddQueryHook(s.unrang)
	opened.GlobalDB().AddQueryHook(s.unrenewed)
	opened.GlobalDB().AddQueryHook(s.stalling)
	opened.GlobalDB().AddQueryHook(s.failing)
	s.T().Cleanup(func() { s.Require().NoError(opened.Close()) })
}

func (s *RunnerSuite) SetupTest() {
	// A claim reaches every running campaign in the database, so each test starts with none,
	// and with none of the numbers they ring from.
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "TRUNCATE campaigns, campaign_contacts, campaign_attempts, opt_outs, call_legs, phone_numbers CASCADE")
	s.Require().NoError(err)

	// Tuesday 10:00 UTC, inside the default weekday hours.
	s.clock = &clock{at: time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)}
	s.dialer = &stubDialer{results: map[string][]Dialed{}}
	s.transcripts = &stubTranscripts{said: map[string][][]chatlog.Spoken{}}
	s.classifier = &stubClassifier{outcome: OutcomeSuccess}
	s.customerID = uuid.NewString()
	s.runner = s.newRunner("router-a")
	s.failing.left.Store(0)
	s.unrang.left.Store(0)
	s.unrenewed.left.Store(0)
	s.stalling.left.Store(0)
}

func (s *RunnerSuite) newRunner(owner string) *Runner {
	return s.newRunnerIn(owner, store.ShardClaim{})
}

// newRunnerIn is newRunner on a router that dials shard's contacts.
func (s *RunnerSuite) newRunnerIn(owner string, shard store.ShardClaim) *Runner {
	runner, err := New(Options{
		Store: s.store, Dialer: s.dialer, Transcripts: s.transcripts, Classifier: s.classifier,
		Owner: owner, Shard: shard, Now: s.clock.now, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	return runner
}

// launched is a running campaign of sequence, ringing each number in the zone given.
func (s *RunnerSuite) launched(sequence Sequence, concurrency int, zone string, numbers ...string) store.Campaign {
	rawSequence, err := json.Marshal(sequence)
	s.Require().NoError(err)
	rawHours, err := json.Marshal(DefaultCallingHours())
	s.Require().NoError(err)
	campaign := store.Campaign{CustomerID: s.customerID, Name: "renewals", ConfigID: "config-1",
		FromNumber: "+15550100000", Concurrency: concurrency, Sequence: rawSequence, CallingHours: rawHours}
	s.Require().NoError(s.store.Campaigns.Insert(s.ctx, &campaign))
	contacts := make([]store.Contact, len(numbers))
	for i, number := range numbers {
		contacts[i] = store.Contact{ToNumber: number, TimeZone: zone}
	}
	_, _, err = s.store.CampaignContacts.InsertMany(s.ctx, campaign.ID, contacts)
	s.Require().NoError(err)
	launched, err := s.store.Campaigns.Launch(s.ctx, s.customerID, campaign.ID, store.Launch{
		StartAt: s.clock.now(), Now: s.clock.now(), APIKey: "key-a", UserID: "user-1", UsageCategories: []string{"sales"},
	})
	s.Require().NoError(err)
	return launched
}

func (s *RunnerSuite) single() Sequence {
	sequence := DefaultSequence("config-1")
	sequence.DoubleDial = false
	return sequence
}

// tick runs one tick of runner and waits for the dials and readings it started.
func (s *RunnerSuite) tick(runner *Runner) {
	runner.tick(s.ctx)
	runner.dialing.Wait()
	runner.reading.Wait()
}

// leasesPass moves the lease of each contact back by d. For the runner, which compares leases
// with Postgres's clock, this is the same as when the time d passes.
func (s *RunnerSuite) leasesPass(d time.Duration) {
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE campaign_contacts SET lease_until = lease_until - make_interval(secs => ?)", d.Seconds())
	s.Require().NoError(err)
}

func (s *RunnerSuite) contact(campaign store.Campaign, number string) (store.Contact, []store.CampaignAttempt) {
	contacts, err := s.store.CampaignContacts.Select(s.ctx, campaign.ID, store.ContactFilter{Number: number, Limit: 10})
	s.Require().NoError(err)
	s.Require().Len(contacts, 1)
	contact, attempts, err := s.store.CampaignContacts.Get(s.ctx, campaign.ID, contacts[0].ID)
	s.Require().NoError(err)
	return contact, attempts
}

func (s *RunnerSuite) campaignNow(campaign store.Campaign) store.Campaign {
	found, err := s.store.Campaigns.Get(s.ctx, campaign.CustomerID, campaign.ID)
	s.Require().NoError(err)
	return found
}

// talked is a transcript where the person answered.
func talked() []chatlog.Spoken {
	return []chatlog.Spoken{{Agent: true, Text: "Hi, this is Acme about your renewal."}, {Text: "Yes, renew it please."}}
}

func (s *RunnerSuite) TestNobodyIsCalledOutsideTheirHours() {
	// 18:40 in New York on a Tuesday, which the default hours close at 18:00.
	s.clock.set(time.Date(2026, 3, 3, 23, 40, 0, 0, time.UTC))
	campaign := s.launched(s.single(), 1, "America/New_York", "+15550000001")

	s.tick(s.runner)

	s.Empty(s.dialer.dialed())
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt, "waiting for hours uses no attempt")
	s.Empty(attempts)
	s.Require().NotNil(contact.NextAttemptAt)
	newYork, err := time.LoadLocation("America/New_York")
	s.Require().NoError(err)
	s.Equal(time.Date(2026, 3, 4, 9, 0, 0, 0, newYork).UTC(), contact.NextAttemptAt.UTC())
}

func (s *RunnerSuite) TestTwoRunnersTogetherKeepToTheCampaignsConcurrency() {
	s.dialer.hold = make(chan struct{})
	other := s.newRunner("router-b")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001", "+15550000002", "+15550000003")

	s.runner.tick(s.ctx)
	other.tick(s.ctx)
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)
	s.runner.tick(s.ctx)
	other.tick(s.ctx)
	inProgress, err := s.store.CampaignContacts.Select(s.ctx, campaign.ID, store.ContactFilter{Stage: store.InProgress, Limit: 10})
	s.Require().NoError(err)

	s.Len(inProgress, 1)
	s.Equal(1, s.dialer.inFlight())
	close(s.dialer.hold)
	s.runner.dialing.Wait()
	other.dialing.Wait()
	s.Equal(1, s.dialer.most(), "never more than the campaign's one call at once")
}

func (s *RunnerSuite) TestAnUnansweredContactIsDialedTwiceThenRetriedLater() {
	// Wednesday, so three days on is a Saturday, outside the default hours.
	s.clock.set(time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 2, "a double dial rings again at once")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 2)
	// Both dials started at the test's one instant, so their order is not theirs to keep.
	s.ElementsMatch([]int{1, 2}, []int{attempts[0].Dial, attempts[1].Dial})
	s.Equal([]string{"no_answer", "no_answer"}, []string{attempts[0].CallOutcome, attempts[1].CallOutcome})
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC), contact.NextAttemptAt.UTC(), "start + 3 days, moved to Monday's opening")
}

func (s *RunnerSuite) TestAnAnsweredCallGetsItsOutcome() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.tick(s.runner)
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.AwaitingOutcome, contact.Stage)
	s.Require().Len(attempts, 1)
	s.transcripts.write(attempts[0].CallID, talked())
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)

	contact, attempts = s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(OutcomeSuccess, contact.Outcome)
	s.True(contact.Converted)
	s.Equal(OutcomeSuccess, attempts[0].Outcome)
	s.Equal("done", attempts[0].ClassifyState)
}

// A panic in one contact's dial stops that dial alone, not the router and its other calls.
func (s *RunnerSuite) TestAPanicInOneDialLeavesTheOtherContactsCall() {
	s.dialer.answer("+15550000002")
	s.dialer.onDial = func(dial Dial) {
		if dial.Contact.ToNumber == "+15550000001" {
			panic("a dial that panics")
		}
	}
	campaign := s.launched(s.single(), 2, "UTC", "+15550000001", "+15550000002")

	s.tick(s.runner)

	contact, attempts := s.contact(campaign, "+15550000002")
	s.Equal(store.AwaitingOutcome, contact.Stage)
	s.Len(attempts, 1)
	s.Zero(s.runner.Running(), "the panicked dial is no longer in flight")

	s.tick(s.runner)
	s.Len(s.dialer.dialed(), 2, "the contact whose dial panicked waits out its lease, not rung again at once")
}

// A panic in a tick itself, outside a dial or a reading, ends that tick alone: the router keeps
// running, and the next tick dials the due contact.
func (s *RunnerSuite) TestAPanicInATickLeavesTheNextTickDialing() {
	s.dialer.answer("+15550000001")
	s.launched(s.single(), 1, "UTC", "+15550000001")
	var calls atomic.Int64
	runner, err := New(Options{
		Store: s.store, Dialer: s.dialer, Transcripts: s.transcripts, Classifier: s.classifier,
		Owner: "router-b", Tick: 10 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time {
			if calls.Add(1) == 1 {
				panic("a clock that panics")
			}
			return s.clock.now()
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)

	s.Require().NoError(runner.Start(s.ctx))

	s.Eventually(func() bool { return len(s.dialer.dialed()) == 1 }, 5*time.Second, 10*time.Millisecond)
}

// A panic while an answered call is read stops that reading alone, not the router.
func (s *RunnerSuite) TestAPanicInAReadingLeavesTheRouterRunning() {
	s.dialer.answer("+15550000001")
	s.classifier.panics = true
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.transcripts.write(attempts[0].CallID, talked())
	s.clock.advance(11 * time.Second)

	s.tick(s.runner)

	s.EqualValues(1, s.classifier.asked.Load())
	_, attempts = s.contact(campaign, "+15550000001")
	s.NotEqual("done", attempts[0].ClassifyState)
}

func (s *RunnerSuite) TestAnAnsweredCallIsNotClassifiedBeforeItsTranscriptIsWritten() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, talked())
	s.tick(s.runner)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.AwaitingOutcome, contact.Stage, "read a few seconds after the call, not at once")
}

func (s *RunnerSuite) TestDoNotCallOptsTheNumberOut() {
	s.dialer.answer("+15550000001")
	s.classifier.outcome = OutcomeDoNotCall
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, talked())
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(OutcomeDoNotCall, contact.Outcome)
	s.False(contact.Converted)
	optOuts, err := s.store.OptOuts.Select(s.ctx, s.customerID, 10, nil)
	s.Require().NoError(err)
	s.Require().Len(optOuts, 1)
	s.Equal("+15550000001", optOuts[0].Recipient)
	s.Equal("voice", optOuts[0].Channel)
	s.Equal("campaign", optOuts[0].Source)
	next := s.launched(s.single(), 1, "UTC", "+15550000001")
	rejected, _ := s.contact(next, "+15550000001")
	s.Equal(store.Rejected, rejected.Stage, "another campaign never rings them")
}

func (s *RunnerSuite) TestAnOptOutAfterLaunchFailsTheContactBeforeItIsDialed() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.Require().NoError(s.store.OptOuts.Insert(s.ctx, &store.OptOut{CustomerID: s.customerID, Recipient: "+15550000001", Channel: "voice", Source: "api"}))

	s.tick(s.runner)

	s.Empty(s.dialer.dialed())
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Failed, contact.Stage)
	s.Equal("opted_out", contact.Reason)
	s.Empty(attempts)
}

func (s *RunnerSuite) TestARouterThatDiedMidCallIsTakenOver() {
	campaign := s.launched(s.single(), 2, "UTC", "+15550000001", "+15550000002")
	// A router claimed both and died with the calls in flight; its lease has run out since.
	died := s.clock.now()
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, died, lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 2)
	outcomes := map[string]string{"+15550000001": "completed", "+15550000002": "no_answer"}
	callIDs := map[string]string{}
	for _, one := range claimed {
		callID := uuid.NewString()
		callIDs[one.Contact.ToNumber] = callID
		s.Require().NoError(s.store.CampaignAttempts.Insert(s.ctx, &store.CampaignAttempt{CampaignID: campaign.ID, ContactID: one.Contact.ID,
			StepID: "step_1", Attempt: 1, Dial: 1, CallID: callID, StartedAt: died}))
		s.Require().NoError(s.store.CallLegs.Place(s.ctx, &store.CallLeg{Token: uuid.NewString(), CustomerID: s.customerID, Direction: store.Outbound,
			CallType: "default", CallID: callID, Vendor: "twilio", LocalNumber: campaign.FromNumber, RemoteNumber: one.Contact.ToNumber,
			PlacedAt: &died, Outcome: outcomes[one.Contact.ToNumber]}))
	}
	s.transcripts.write(callIDs["+15550000001"], talked())
	s.leasesPass(lease + time.Minute)

	s.tick(s.runner)

	s.Empty(s.dialer.dialed(), "a call another router placed is never placed again")
	answered, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, answered.Stage)
	s.Equal(OutcomeSuccess, answered.Outcome)
	s.Equal("completed", attempts[0].CallOutcome, "read from the call the dead router placed")
	unanswered, attempts := s.contact(campaign, "+15550000002")
	s.Equal(store.Enrolled, unanswered.Stage)
	s.Equal(2, unanswered.Attempt)
	s.Require().NotNil(unanswered.NextAttemptAt)
	s.Equal(died.Add(3*24*time.Hour), unanswered.NextAttemptAt.UTC())
	s.Equal("no_answer", attempts[0].CallOutcome)
}

// A double dial whose first call's outcome cannot be read, however often it is read again,
// does not ring again as if nobody answered: the person may just have hung up. The contact
// stays leased, and the router that takes it over reads the outcome and settles from it
// without dialing.
func (s *RunnerSuite) TestADialWhoseOutcomeCannotBeReadIsNotDialedAgainUntilItIsRead() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{}}
	s.failing.left.Store(int32(1 + len(outcomeRetries)))

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1)
	held, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.InProgress, held.Stage, "the contact keeps its lease")
	s.Require().Len(attempts, 1)
	s.Nil(attempts[0].EndedAt, "the dial is not ended with an outcome nobody read")

	placed := s.clock.now()
	s.Require().NoError(s.store.CallLegs.Place(s.ctx, &store.CallLeg{Token: uuid.NewString(), CustomerID: s.customerID, Direction: store.Outbound,
		CallType: "default", CallID: attempts[0].CallID, Vendor: "twilio", LocalNumber: campaign.FromNumber, RemoteNumber: "+15550000001",
		PlacedAt: &placed, Outcome: string(outcome.Busy)}))
	s.leasesPass(lease + time.Minute)

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "the outcome read is busy, which is not dialed again at once")
	settled, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, settled.Stage)
	s.Equal(2, settled.Attempt)
	s.Require().Len(attempts, 1)
	s.Equal(string(outcome.Busy), attempts[0].CallOutcome)
	s.Equal("vendor-"+attempts[0].CallID, attempts[0].VendorCallID, "the vendor call id survives the take-over")
}

// A dial whose call could not be recorded before its outcome is read is not ended from an
// outcome alone: the router that takes the contact over settles it from the dial as stored.
func (s *RunnerSuite) TestADialWhoseCallCannotBeRecordedIsLeftForTheTakeOver() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{}}
	s.unrang.left.Store(1)

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1)
	held, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.InProgress, held.Stage, "the contact keeps its lease")
	s.Require().Len(attempts, 1)
	s.Nil(attempts[0].EndedAt)
}

// An outcome read that fails once, as a database blip would, is read again at once and the
// contact settles in the same tick. Catches a single read that leaves the contact leased for
// the lease's twenty minutes.
func (s *RunnerSuite) TestAnOutcomeReadThatFailsOnceIsReadAgainAtOnce() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{}}
	s.dialer.onDial = func(dial Dial) {
		placed := s.clock.now()
		s.Require().NoError(s.store.CallLegs.Place(s.ctx, &store.CallLeg{Token: uuid.NewString(), CustomerID: s.customerID, Direction: store.Outbound,
			CallType: "default", CallID: dial.SessionID, Vendor: "twilio", LocalNumber: campaign.FromNumber, RemoteNumber: dial.Contact.ToNumber,
			PlacedAt: &placed, Outcome: string(outcome.Busy)}))
	}
	s.failing.left.Store(1)

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1)
	settled, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, settled.Stage)
	s.Equal(2, settled.Attempt)
	s.Require().Len(attempts, 1)
	s.Equal(string(outcome.Busy), attempts[0].CallOutcome)
}

// Two calls of a double dial, each near callTimeout, outlast a lease taken once at the claim.
// Another router must not take the contact over while the second call is still going and
// settle it from a call with no outcome yet.
func (s *RunnerSuite) TestADoubleDialLongerThanTheLeaseIsNotTakenOverMidCall() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	other := s.newRunner("router-b")
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, s.runner.owner, store.ShardClaim{}, s.clock.now(), lease, 1)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	// The first call takes most of callTimeout. leasesPass moves the lease itself rather than
	// Postgres's clock, so the runner is handed the lease as moved.
	s.leasesPass(callTimeout)
	claimed[0].Contact, _ = s.contact(campaign, "+15550000001")
	s.dialer.onDial = func(dial Dial) {
		s.clock.advance(callTimeout)
		if dial.Number == 2 {
			// Most of the second call has passed when another router looks. The lease is moved
			// back after, as the runner settles under the lease it holds.
			s.leasesPass(callTimeout)
			other.takeOver(s.ctx)
			s.leasesPass(-callTimeout)
		}
	}

	s.runner.attempt(s.ctx, claimed[0])

	s.Len(s.dialer.dialed(), 2)
	settled, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, settled.Stage)
	s.Equal(2, settled.Attempt)
	s.Require().Len(attempts, 2)
	s.Equal(string(outcome.NoAnswer), attempts[1].CallOutcome, "ended by the router whose call it was, not read mid-call")
	s.Equal("vendor-"+attempts[1].CallID, attempts[1].VendorCallID)
}

// A double dial whose lease another router took over during the first call is not dialed
// again by the router that lost it.
func (s *RunnerSuite) TestADoubleDialWhoseLeaseWasTakenOverDuringTheFirstCallIsNotDialedAgain() {
	s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	other := s.newRunner("router-b")
	s.dialer.onDial = func(dial Dial) {
		if dial.Number == 1 {
			s.leasesPass(lease + time.Minute)
			other.takeOver(s.ctx)
		}
	}

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "the router that lost the lease rings nobody again")
}

// A double dial whose lease could not be renewed, as when the database does not answer, is not
// dialed again on a lease that may run out during the second call.
func (s *RunnerSuite) TestADoubleDialWhoseLeaseCannotBeRenewedIsNotDialedAgain() {
	s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.onDial = func(dial Dial) {
		if dial.Number == 1 {
			s.unrenewed.left.Store(1)
		}
	}

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "no second call without a lease to cover it")
}

// A write of what a call ended as that hangs gives up after writeTimeout, rather than holding
// the slot, and leaves the dial for the take-over.
func (s *RunnerSuite) TestADialWhoseCallRecordHangsGivesUpAndIsLeftForTheTakeOver() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{}}
	s.stalling.left.Store(1)

	started := time.Now()
	s.tick(s.runner)

	s.Less(time.Since(started), writeTimeout+4*time.Second, "the write is cut off at writeTimeout")
	held, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.InProgress, held.Stage, "the contact keeps its lease")
	s.Require().Len(attempts, 1)
	s.Nil(attempts[0].EndedAt)
}

// A call cut off by a shutdown still records that a machine took it: the write is not on the
// call's own context.
func (s *RunnerSuite) TestAVoicemailCutOffByAShutdownIsStillRecorded() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{Result: Voicemail}}
	s.dialer.onDial = func(Dial) { s.runner.cancelCalls() }

	s.tick(s.runner)

	_, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal(string(Voicemail), attempts[0].Result)
	s.Equal("vendor-"+attempts[0].CallID, attempts[0].VendorCallID)
}

// A voicemail whose outcome cannot be read leaves the contact leased. The router that takes it
// over settles it as a voicemail: not read as a conversation, and not dialed again at once.
func (s *RunnerSuite) TestAVoicemailWhoseOutcomeCannotBeReadIsSettledAsAVoicemailOnTakeOver() {
	s.clock.set(time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.results["+15550000001"] = []Dialed{{Result: Voicemail}}
	s.failing.left.Store(int32(1 + len(outcomeRetries)))

	s.tick(s.runner)

	held, attempts := s.contact(campaign, "+15550000001")
	s.Require().Equal(store.InProgress, held.Stage, "the contact keeps its lease")
	s.Require().Len(attempts, 1)
	s.Nil(attempts[0].EndedAt)
	answeredAt := s.clock.now()
	s.Require().NoError(s.store.CallLegs.Place(s.ctx, &store.CallLeg{Token: uuid.NewString(), CustomerID: s.customerID, Direction: store.Outbound,
		CallType: "default", CallID: attempts[0].CallID, Vendor: "twilio", LocalNumber: campaign.FromNumber, RemoteNumber: "+15550000001",
		PlacedAt: &answeredAt, AnsweredAt: &answeredAt}))
	s.leasesPass(lease + time.Minute)

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "a double dial would ring the machine again")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal(string(Voicemail), attempts[0].Result)
	s.Equal("vendor-"+attempts[0].CallID, attempts[0].VendorCallID)
	s.Empty(attempts[0].ClassifyState, "no outcome is read from a machine's call")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC), contact.NextAttemptAt.UTC())
}

// A dial that keeps failing before anything rang is tried again five minutes later without
// using the attempt, but only so often: the maxDialFailures-th uses it, as a failure that
// never passes would otherwise retry for ever. Catches an uncapped retry.
func (s *RunnerSuite) TestADialThatKeepsFailingBeforeItRingsUsesTheAttemptInTheEnd() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	s.dialer.fails = errors.New("phone: stream api: connection reset")
	s.dialer.failWith = Dialed{Result: DialFailed, Reason: codeDialFailed}

	for range maxDialFailures - 1 {
		s.tick(s.runner)
		waiting, _ := s.contact(campaign, "+15550000001")
		s.Require().Equal(store.Enrolled, waiting.Stage)
		s.Require().LessOrEqual(waiting.Attempt, 1, "the attempt is not used yet")
		s.clock.advance(concurrentRetry)
	}
	s.tick(s.runner)

	s.Len(s.dialer.dialed(), maxDialFailures, "one dial a tick: a failure before ringing is not dialed twice")
	spent, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, spent.Stage)
	s.Equal(2, spent.Attempt, "the attempt is used")
	s.Len(attempts, maxDialFailures)
}

// A campaign on a router with no Stream credentials, which no later dial would have either,
// fails the contact at its first dial with the reason: no second dial, and no later attempt
// once the attempt's delay is past.
// Catches the failure taken as a call that may have rung, which dials again at once and leaves
// the contact enrolled for its next attempt.
func (s *RunnerSuite) TestADialThatCanNeverBePlacedEndsTheContactAtOnce() {
	var logged strings.Builder
	config, err := phone.DefaultConfig()
	s.Require().NoError(err)
	service, err := phone.NewService(phone.ServiceOptions{Registry: phone.NewRegistry(config), Store: s.store})
	s.Require().NoError(err)
	runner, err := New(Options{
		Store: s.store, Dialer: NewPhoneDialer(service, nil, s.store, slog.New(slog.DiscardHandler)),
		Transcripts: s.transcripts, Classifier: s.classifier, Owner: "router-n", Now: s.clock.now, Logger: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	agent := store.AgentConfig{CustomerID: s.customerID, Name: "agent-" + uuid.NewString(), Models: store.AgentModels{STS: "stub/stub-sts"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &agent))
	sequence := DefaultSequence(agent.ID)
	s.Require().True(sequence.DoubleDial)
	campaign := s.launched(sequence, 1, "UTC", "+15550000001")

	s.tick(runner)
	s.clock.advance(time.Duration(sequence.First().Attempts[1].DelayMinutes)*time.Minute + time.Hour)
	s.tick(runner)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Failed, contact.Stage)
	s.Equal(reasonCannotDial, contact.Reason)
	s.Nil(contact.NextAttemptAt)
	s.Require().Len(attempts, 1, "one dial, and no second dial or later attempt")
	s.Equal(string(Refused), attempts[0].Result)
	// The reason code says nothing of what the router lacks, so the failure is logged.
	s.Contains(logged.String(), "a campaign dial failed")
	s.Contains(logged.String(), "needs stream credentials")
}

func (s *RunnerSuite) TestAContactClaimedBeforeItWasEverDialedGoesBackUnused() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	_, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.leasesPass(lease + time.Minute)

	s.runner.takeOver(s.ctx)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt)
	s.Empty(attempts)
}

func (s *RunnerSuite) TestATakeOverReadsOnlyTheDialsOfTheContactsCampaign() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	other := store.Campaign{CustomerID: uuid.NewString(), Name: "other", ConfigID: "config-1", FromNumber: "+15550100000", Concurrency: 1}
	s.Require().NoError(s.store.Campaigns.Insert(s.ctx, &other))
	stray := store.CampaignAttempt{CampaignID: other.ID, ContactID: claimed[0].Contact.ID, StepID: "step_1", Attempt: 1, Dial: 1,
		CallID: "another-call", StartedAt: s.clock.now(), CallOutcome: "no_answer"}
	s.Require().NoError(s.store.CampaignAttempts.Insert(s.ctx, &stray))
	s.leasesPass(lease + time.Minute)

	s.runner.takeOver(s.ctx)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt)
	s.Empty(contact.CallID)
	s.Empty(attempts)
}

func (s *RunnerSuite) TestATakeOverOfAnAttemptNeverDialedLeavesItUnused() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	// Attempt 2 comes due, and a router claims it and dies before dialing it.
	s.clock.advance(3 * 24 * time.Hour)
	_, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.leasesPass(lease + time.Minute)

	s.runner.takeOver(s.ctx)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Len(attempts, 1, "only attempt 1 was ever dialed")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt, "attempt 2 was never dialed, so it is not used up")
}

func (s *RunnerSuite) TestAPauseDuringTheFirstOfADoubleDialStopsTheSecond() {
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.runner.tick(s.ctx)
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(s.store.Campaigns.Pause(s.ctx, s.customerID, campaign.ID, ""))
	close(s.dialer.hold)
	s.runner.dialing.Wait()

	s.Len(s.dialer.dialed(), 1, "nobody is rung once the campaign is paused")
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt, "the first dial rang them, so the attempt is used")
	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State)
	s.Empty(paused.PausedReason, "somebody paused it; the runner adds no reason of its own")
}

func (s *RunnerSuite) TestAContactOfACampaignThatCannotBeReadFails() {
	campaign := store.Campaign{CustomerID: s.customerID, Name: "broken", ConfigID: "config-1", FromNumber: "+15550100000",
		Sequence: json.RawMessage(`{"bogus": true}`), CallingHours: json.RawMessage(`{"windows": {}}`)}
	s.Require().NoError(s.store.Campaigns.Insert(s.ctx, &campaign))
	_, _, err := s.store.CampaignContacts.InsertMany(s.ctx, campaign.ID, []store.Contact{{ToNumber: "+15550000001"}})
	s.Require().NoError(err)
	_, err = s.store.Campaigns.Launch(s.ctx, s.customerID, campaign.ID, store.Launch{StartAt: s.clock.now(), Now: s.clock.now()})
	s.Require().NoError(err)

	s.tick(s.runner)

	s.Empty(s.dialer.dialed())
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Failed, contact.Stage, "not held until its lease runs out, only to fail the same way")
	s.Equal("invalid_plan", contact.Reason)
}

func (s *RunnerSuite) TestAContactClaimedJustBeforeAPauseIsNotDialed() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-a", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	s.Require().NoError(s.store.Campaigns.Pause(s.ctx, s.customerID, campaign.ID, ""))

	s.runner.attempt(s.ctx, claimed[0])

	s.Empty(s.dialer.dialed())
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt)
	s.Empty(attempts)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(s.clock.now(), contact.NextAttemptAt.UTC(), "rung as soon as the campaign resumes")
}

func (s *RunnerSuite) TestAContactStoppedJustAfterItWasClaimedIsNotDialed() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-a", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	s.Require().NoError(s.store.CampaignContacts.Stop(s.ctx, campaign.ID, claimed[0].Contact.ID))

	s.runner.attempt(s.ctx, claimed[0])

	s.Empty(s.dialer.dialed())
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactStopped, contact.Stage)
	s.Empty(attempts)
}

func (s *RunnerSuite) TestAContactStoppedDuringTheFirstOfADoubleDialIsNotDialedAgain() {
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.runner.tick(s.ctx)
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Require().NoError(s.store.CampaignContacts.Stop(s.ctx, campaign.ID, contact.ID))
	close(s.dialer.hold)
	s.runner.dialing.Wait()

	s.Len(s.dialer.dialed(), 1, "nobody is rung once they are stopped")
	contact, _ = s.contact(campaign, "+15550000001")
	s.Equal(store.ContactStopped, contact.Stage)
}

func (s *RunnerSuite) TestAPausedCampaignFinishesItsCallAndSchedulesTheNext() {
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.runner.tick(s.ctx)
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(s.store.Campaigns.Pause(s.ctx, s.customerID, campaign.ID, ""))
	close(s.dialer.hold)
	s.runner.dialing.Wait()

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Len(attempts, 1)
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(s.clock.now().Add(3*24*time.Hour), contact.NextAttemptAt.UTC())
	s.Equal(store.Paused, s.campaignNow(campaign).State)
}

func (s *RunnerSuite) TestAStoppedCampaignsContactInACallEndsStopped() {
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.runner.tick(s.ctx)
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(s.store.Campaigns.Stop(s.ctx, s.customerID, campaign.ID, s.clock.now()))
	close(s.dialer.hold)
	s.runner.dialing.Wait()

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Len(attempts, 1)
	s.Equal(store.ContactStopped, contact.Stage)
	s.Nil(contact.NextAttemptAt)
}

func (s *RunnerSuite) TestAnEmptyTranscriptIsReadAgainBeforeFallingBack() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	s.clock.advance(11 * time.Second)

	for read := 1; read < maxClassifyTries; read++ {
		s.tick(s.runner)
		contact, _ := s.contact(campaign, "+15550000001")
		s.Equal(store.AwaitingOutcome, contact.Stage, "read %d", read)
		s.Empty(contact.LeasedBy, "read %d leaves the contact free to be read again", read)
		s.clock.advance(classifyRetry)
	}
	s.tick(s.runner)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage, "nobody ever spoke, which is an unanswered call")
	s.Equal(2, contact.Attempt)
	s.Equal("completed", attempts[0].CallOutcome, "the phone joined, whatever was said")
	s.Equal(OutcomeNoResponse, attempts[0].Outcome)
	s.Equal(maxClassifyTries, attempts[0].ClassifyTries)
}

func (s *RunnerSuite) TestATranscriptWrittenLateIsReadSoonAfter() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, talked())

	s.clock.advance(classifyRetry)
	s.tick(s.runner)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(OutcomeSuccess, contact.Outcome)
}

func (s *RunnerSuite) TestACallWhereOnlyTheAgentSpokeIsUnanswered() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, []chatlog.Spoken{{Agent: true, Text: "Hello? Is anyone there?"}})

	s.clock.advance(11 * time.Second)
	s.tick(s.runner)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Empty(contact.Outcome)
	s.Equal(OutcomeNoResponse, attempts[0].Outcome, "nobody spoke on the call the phone says was answered")
}

// classifiedAs answers a call where somebody spoke, and has the classifier read it as outcome.
func (s *RunnerSuite) classifiedAs(outcome string) store.Campaign {
	s.classifier.outcome = outcome
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, []chatlog.Spoken{
		{Text: "Please leave a message."},
		{Text: "Your voice wasn't detected. Please record again."},
	})
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)
	return campaign
}

func (s *RunnerSuite) TestACallOnlyARecordingSpokeOnIsUnansweredAndCalledAgain() {
	campaign := s.classifiedAs(noPerson)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Empty(contact.Outcome)
	s.Equal(OutcomeNoResponse, attempts[0].Outcome, "nobody spoke on the call the phone says was answered")
}

func (s *RunnerSuite) TestNoPersonIsUnansweredWhenACampaignHasAnOutcomeNamedRecording() {
	sequence := s.single()
	sequence.Steps[0].Outcomes = append(sequence.Steps[0].Outcomes,
		Outcome{ID: "recording", Name: "Recording", Description: "The person asked for the call to be recorded", Next: Next{End: EndSuccessful}})
	s.classifier.outcome = noPerson
	s.dialer.answer("+15550000001")
	campaign := s.launched(sequence, 1, "UTC", "+15550000001")
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, []chatlog.Spoken{{Text: "Please leave a message."}})
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)

	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Equal(OutcomeNoResponse, attempts[0].Outcome, "nobody spoke on the call the phone says was answered")
}

func (s *RunnerSuite) TestACallWithNoOutcomeThatFitsIsOther() {
	campaign := s.classifiedAs(noFit)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(OutcomeOther, contact.Outcome)
}

func (s *RunnerSuite) TestARefusalOfMoneyPausesTheCampaign() {
	s.dialer.results["+15550000001"] = []Dialed{{Result: Paused, Reason: "insufficient_credits"}}
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.tick(s.runner)

	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State)
	s.Equal("insufficient_credits", paused.PausedReason)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt, "nobody was rung")
}

func (s *RunnerSuite) TestARefusalOfMoneyOnTheSecondDialStillPausesTheCampaign() {
	s.dialer.results["+15550000001"] = []Dialed{{Outcome: outcome.NoAnswer}, {Result: Paused, Reason: "insufficient_credits"}}
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.tick(s.runner)

	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State)
	s.Equal("insufficient_credits", paused.PausedReason)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(2, contact.Attempt, "the first dial rang them, so the attempt is used")
}

func (s *RunnerSuite) TestACampaignWhoseConfigIsGonePausesWithoutUsingAnAttempt() {
	// The phone dialer reads the config before it touches the phone, so it needs none here.
	runner, err := New(Options{
		Store: s.store, Dialer: NewPhoneDialer(nil, nil, s.store, slog.New(slog.DiscardHandler)),
		Transcripts: s.transcripts, Classifier: s.classifier, Owner: "router-p", Now: s.clock.now, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	campaign := s.launched(s.single(), 2, "UTC", "+15550000001", "+15550000002")

	s.tick(runner)

	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State, "every other contact would fail the same way")
	s.Equal("config_missing", paused.PausedReason)
	for _, number := range []string{"+15550000001", "+15550000002"} {
		contact, _ := s.contact(campaign, number)
		s.Equal(store.Enrolled, contact.Stage, number)
		s.Equal(0, contact.Attempt, number)
	}
}

func (s *RunnerSuite) leavingAMessageWith(config store.AgentConfig, action string) store.Campaign {
	config.CustomerID, config.Name = s.customerID, "agent-"+uuid.NewString()
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &config))
	sequence := s.single()
	sequence.Steps[0].ConfigID = config.ID
	sequence.Steps[0].Voicemail = VoicemailSetting{Action: action, Message: "Call us back."}
	return s.launched(sequence, 1, "UTC", "+15550000001")
}

func (s *RunnerSuite) TestACampaignLeavingAMessageWithAConfigThatBecameSpeechToSpeechPausesBeforeRinging() {
	// The phone is nil: a call placed would panic, so nobody is rung.
	runner, err := New(Options{
		Store: s.store, Dialer: NewPhoneDialer(nil, nil, s.store, slog.New(slog.DiscardHandler)),
		Transcripts: s.transcripts, Classifier: s.classifier, Owner: "router-p", Now: s.clock.now, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	campaign := s.leavingAMessageWith(store.AgentConfig{Models: store.AgentModels{STS: "stub/stub-sts"}}, VoicemailLeaveMessage)

	s.tick(runner)

	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State)
	s.Equal("voicemail_needs_exact_words", paused.PausedReason)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt, "the attempt is unused")
}

func (s *RunnerSuite) TestACampaignWhoseSessionCouldNotOpenPausesBeforeRinging() {
	// The phone is nil: a call placed would panic, so nobody is rung.
	runner, err := New(Options{
		Store: s.store, Dialer: NewPhoneDialer(nil, nil, s.store, slog.New(slog.DiscardHandler)),
		Transcripts: s.transcripts, Classifier: s.classifier, Owner: "router-p", Now: s.clock.now, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	campaign := s.leavingAMessageWith(store.AgentConfig{Video: store.AgentVideo{MaxFrames: 9}}, VoicemailHangUp)

	s.tick(runner)

	paused := s.campaignNow(campaign)
	s.Equal(store.Paused, paused.State, "every other contact would be refused the same session")
	s.Equal("session_refused", paused.PausedReason)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(0, contact.Attempt, "the attempt is unused")
}

// madeUpSTT is an stt that names no model or shortcut of the deployment.
const madeUpSTT = "live-chat-stt"

// recordingSTT is a model of the deployment that serves recordings only.
const (
	recordingModel = "recorded"
	recordingSTT   = "stub/" + recordingModel
)

// hearing is a session manager whose stt router routes one live model, a model of recordings only
// and the shortcut a session defaults to, for the dialer's check before it rings. It joins no call.
func (s *RunnerSuite) hearing() *session.Manager {
	hearing := liveModels()
	hearing.Providers = append(hearing.Providers,
		routing.ProviderConfig{Provider: "stub", Model: recordingModel, Languages: []string{"en"}})
	transcriber, err := sttrouter.New(sttrouter.Options{Config: hearing, Registry: sttrouter.NewRegistry(),
		Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)
	voice, err := ttsrouter.New(ttsrouter.Options{Config: liveModels(), Registry: ttsrouter.NewRegistry(),
		Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	s.T().Cleanup(voice.Close)
	return s.sessionsHearingWith(transcriber, voice)
}

// sessionsHearingWith is a session manager that hears through transcriber and speaks through voice,
// each nil for a deployment with no such router. It joins no call.
func (s *RunnerSuite) sessionsHearingWith(transcriber *sttrouter.Router, voice *ttsrouter.Router) *session.Manager {
	logger := slog.New(slog.DiscardHandler)
	reasoner, err := llmrouter.New(llmrouter.Options{Config: liveModels(), Registry: llmrouter.NewRegistry(), Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	manager, err := session.NewManager(session.ManagerOptions{Logger: logger, LLM: reasoner, STT: transcriber, TTS: voice,
		Permissions: permission.NewChecker(config.Permissions{Mode: config.PermissionsEnforce}, logger),
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return nil, errors.New("no call is joined here")
		}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(manager.Shutdown()) })
	return manager
}

// liveModels routes one live model and the shortcut a session defaults to.
func liveModels() routing.ModalityConfig {
	return routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "stub", Model: "live", Languages: []string{"en"}, Realtime: true}},
		Aliases:   map[string]routing.Alias{"en-low-latency": {Languages: []string{"en"}, RequireRealtime: true}},
	}
}

// ticksACampaignOn runs a campaign whose agent config is config, with no phone service, so a
// call placed would panic and nobody is rung. It answers the campaign after the tick and the
// attempts its first contact has used.
func (s *RunnerSuite) ticksACampaignOn(config store.AgentConfig) (store.Campaign, int) {
	runner, err := New(Options{
		Store: s.store, Dialer: NewPhoneDialer(nil, s.hearing(), s.store, slog.New(slog.DiscardHandler)),
		Transcripts: s.transcripts, Classifier: s.classifier, Owner: "router-p", Now: s.clock.now, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	campaign := s.leavingAMessageWith(config, VoicemailHangUp)

	s.tick(runner)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage)
	return s.campaignNow(campaign), contact.Attempt
}

func (s *RunnerSuite) TestACampaignWhoseConfigNamesAnSTTThatDoesNotExistPausesBeforeRinging() {
	paused, attempts := s.ticksACampaignOn(store.AgentConfig{Models: store.AgentModels{STT: madeUpSTT}})

	s.Equal(store.Paused, paused.State, "every other contact would be refused the same session")
	s.Equal("session_refused", paused.PausedReason)
	s.Zero(attempts, "the attempt is unused")
}

func (s *RunnerSuite) TestACampaignWhoseConfigNamesAnSTTOfRecordingsOnlyPausesBeforeRinging() {
	paused, attempts := s.ticksACampaignOn(store.AgentConfig{Models: store.AgentModels{STT: recordingSTT}})

	s.Equal(store.Paused, paused.State, "every other contact would be refused the same session")
	s.Equal("session_refused", paused.PausedReason)
	s.Zero(attempts, "the attempt is unused")
}

func (s *RunnerSuite) TestACampaignWhoseConfigLeavesTheSTTToTheRouterIsRung() {
	s.Equal(reachedThePhone, s.dialedOnSuspendedTelephony(s.hearing(), store.AgentConfig{}),
		"the call reached the phone service")
}

func (s *RunnerSuite) TestACampaignOnASpeechToSpeechModelIsRungWhateverItsSTT() {
	native := store.AgentConfig{Models: store.AgentModels{STS: "stub/stub-sts", STT: madeUpSTT}}

	s.Equal(reachedThePhone, s.dialedOnSuspendedTelephony(s.hearing(), native),
		"a speech-to-speech model hears for itself, so the call reached the phone service")
}

func (s *RunnerSuite) TestACampaignOnADeploymentWithNoTranscriberIsLeftToItsSession() {
	s.Equal(reachedThePhone, s.dialedOnSuspendedTelephony(s.sessionsHearingWith(nil, nil), store.AgentConfig{}),
		"the call reached the phone service")
}

// madeUpTTS is a tts that names no model or shortcut of the deployment.
const madeUpTTS = "cartesia/sonic-3"

func (s *RunnerSuite) TestACampaignWhoseConfigNamesATTSThatDoesNotExistPausesBeforeRinging() {
	paused, attempts := s.ticksACampaignOn(store.AgentConfig{Models: store.AgentModels{TTS: madeUpTTS}})

	s.Equal(store.Paused, paused.State, "every other contact would be refused the same session")
	s.Equal("session_refused", paused.PausedReason)
	s.Zero(attempts, "the attempt is unused")
}

func (s *RunnerSuite) TestACampaignWhoseConfigNamesATTSTheRouterHasIsRung() {
	s.Equal(reachedThePhone, s.dialedOnSuspendedTelephony(s.hearing(),
		store.AgentConfig{Models: store.AgentModels{TTS: "stub/live"}}), "the call reached the phone service")
}

func (s *RunnerSuite) TestACampaignOnASpeechToSpeechModelIsRungWhateverItsTTS() {
	native := store.AgentConfig{Models: store.AgentModels{STS: "stub/stub-sts", TTS: madeUpTTS}}

	s.Equal(reachedThePhone, s.dialedOnSuspendedTelephony(s.hearing(), native),
		"a speech-to-speech model speaks for itself, so the call reached the phone service")
}

// reachedThePhone is what dialedOnSuspendedTelephony answers for a call that reached the phone service.
var reachedThePhone = Dialed{Result: Paused, Reason: "telephony_suspended"}

// dialedOnSuspendedTelephony dials a campaign of config, with sessions from sessions. Telephony is
// suspended, so a call that reaches the phone service fails before any vendor.
func (s *RunnerSuite) dialedOnSuspendedTelephony(sessions *session.Manager, config store.AgentConfig) Dialed {
	s.Require().NoError(s.store.TelephonySuspensions.Upsert(s.ctx, &store.TelephonySuspension{
		CustomerID: s.customerID, Reason: "fraud", SuspendedBy: "ops@getstream.io",
	}))
	phones, err := phone.DefaultConfig()
	s.Require().NoError(err)
	service, err := phone.NewService(phone.ServiceOptions{Registry: phone.NewRegistry(phones), Store: s.store})
	s.Require().NoError(err)
	dialer := NewPhoneDialer(service, sessions, s.store, slog.New(slog.DiscardHandler))
	campaign := s.leavingAMessageWith(config, VoicemailHangUp)
	contacts, err := s.store.CampaignContacts.Select(s.ctx, campaign.ID, store.ContactFilter{Limit: 1})
	s.Require().NoError(err)
	sequence, err := ParseSequence(campaign.Sequence)
	s.Require().NoError(err)

	dialed, err := dialer.Dial(s.ctx, Dial{Campaign: campaign, Contact: contacts[0], Step: sequence.First()})

	s.Require().NoError(err)
	return dialed
}

func (s *RunnerSuite) TestASpeechToSpeechConfigIsOnlyRefusedAVoicemailMessage() {
	// Telephony is suspended, so a call that reaches the phone service fails before any vendor.
	s.Require().NoError(s.store.TelephonySuspensions.Upsert(s.ctx, &store.TelephonySuspension{
		CustomerID: s.customerID, Reason: "fraud", SuspendedBy: "ops@getstream.io",
	}))
	config, err := phone.DefaultConfig()
	s.Require().NoError(err)
	service, err := phone.NewService(phone.ServiceOptions{Registry: phone.NewRegistry(config), Store: s.store})
	s.Require().NoError(err)
	dialer := NewPhoneDialer(service, nil, s.store, slog.New(slog.DiscardHandler))

	for action, reason := range map[string]string{VoicemailHangUp: "telephony_suspended", VoicemailLeaveMessage: reasonVoicemailNeedsExactWords} {
		campaign := s.leavingAMessageWith(store.AgentConfig{Models: store.AgentModels{STS: "stub/stub-sts"}}, action)
		contacts, err := s.store.CampaignContacts.Select(s.ctx, campaign.ID, store.ContactFilter{Limit: 1})
		s.Require().NoError(err)
		sequence, err := ParseSequence(campaign.Sequence)
		s.Require().NoError(err)

		dialed, err := dialer.Dial(s.ctx, Dial{Campaign: campaign, Contact: contacts[0], Step: sequence.First()})

		s.Require().NoError(err, action)
		s.Equal(Dialed{Result: Paused, Reason: reason}, dialed, action)
	}
}

// answeredAndDue is a campaign whose one contact answered and whose transcript is due to be read.
func (s *RunnerSuite) answeredAndDue() store.Campaign {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	s.tick(s.runner)
	_, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.transcripts.write(attempts[0].CallID, talked())
	s.clock.advance(11 * time.Second)
	return campaign
}

func (s *RunnerSuite) TestASlowClassificationDoesNotHoldUpTheTick() {
	s.classifier.hold = make(chan struct{})
	campaign := s.answeredAndDue()

	ticked := make(chan struct{})
	go func() {
		s.runner.tick(s.ctx)
		close(ticked)
	}()

	s.Eventually(func() bool {
		select {
		case <-ticked:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, "the next calls are claimed while a model is still reading")
	s.Require().Eventually(func() bool { return s.classifier.asked.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	close(s.classifier.hold)
	s.tick(s.runner)
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(int32(1), s.classifier.asked.Load(), "a call being read is not claimed twice")
}

func (s *RunnerSuite) TestAClassificationCutOffByCloseIsFreeForAnotherRouterAtOnce() {
	s.classifier.hold = make(chan struct{})
	campaign := s.answeredAndDue()
	runner, err := New(Options{
		Store: s.store, Dialer: s.dialer, Transcripts: s.transcripts, Classifier: s.classifier,
		Owner: "router-r", Now: s.clock.now, Tick: 10 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.Require().NoError(runner.Start(s.ctx))
	s.Require().Eventually(func() bool { return s.classifier.asked.Load() == 1 }, 5*time.Second, 10*time.Millisecond)

	runner.Close()

	claimed, err := s.store.CampaignAttempts.ClaimClassifications(s.ctx, "router-b", s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1, "not left leased to a router that is gone")
	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(contact.ID, claimed[0].Contact.ID)
}

func (s *RunnerSuite) TestTheLastContactCompletesTheCampaign() {
	s.dialer.answer("+15550000001")
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")

	s.tick(s.runner)
	s.Equal(store.Running, s.campaignNow(campaign).State, "an outcome is still to be read")
	_, attempts := s.contact(campaign, "+15550000001")
	s.transcripts.write(attempts[0].CallID, talked())
	s.clock.advance(11 * time.Second)
	s.tick(s.runner)
	// The outcome is read beside the tick, so the tick after it finds nobody left.
	s.tick(s.runner)

	completed := s.campaignNow(campaign)
	s.Equal(store.Completed, completed.State)
	s.NotNil(completed.FinishedAt)
}

func (s *RunnerSuite) TestCloseWaitsForACallInFlight() {
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	runner, err := New(Options{
		Store: s.store, Dialer: s.dialer, Transcripts: s.transcripts, Classifier: s.classifier,
		Owner: "router-c", Now: s.clock.now, Tick: 10 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.Require().NoError(runner.Start(s.ctx))
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)

	closed := make(chan struct{})
	go func() {
		runner.Close()
		close(closed)
	}()
	s.Never(func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}, 200*time.Millisecond, 10*time.Millisecond, "a person on the phone is not hung up on")
	close(s.dialer.hold)
	s.Eventually(func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage, "the call that finished during Close is still written down")
	s.Equal(2, contact.Attempt)
}

func (s *RunnerSuite) TestAStoppingRouterDoesNotDialAgainAfterAnUnansweredFirstDial() {
	// Its session is ended at the stop, which is why dial 1 comes back unanswered.
	s.dialer.hold = make(chan struct{})
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	ctx, stop := context.WithCancel(s.ctx)
	defer stop()
	runner, err := New(Options{
		Store: s.store, Dialer: s.dialer, Transcripts: s.transcripts, Classifier: s.classifier,
		Owner: "router-d", Now: s.clock.now, Tick: 10 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	s.Require().NoError(runner.Start(ctx))
	s.Require().Eventually(func() bool { return s.dialer.inFlight() == 1 }, 5*time.Second, 10*time.Millisecond)

	stop()
	close(s.dialer.hold)
	s.Require().Eventually(func() bool { return runner.Running() == 0 }, 5*time.Second, 10*time.Millisecond)

	s.Len(s.dialer.dialed(), 1, "nobody is rung again by a router whose sessions are ending")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal(1, attempts[0].Dial)
	s.Equal(store.Enrolled, contact.Stage)
	s.Require().NotNil(contact.NextAttemptAt)
	s.True(contact.NextAttemptAt.After(s.clock.now()), "dial 1 rang them, so the attempt is used and the next one waits")
}

func (s *RunnerSuite) TestAStoppingRouterRingsNoContactItAlreadyClaimed() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	stopped, stop := context.WithCancel(s.ctx)
	stop()
	runner := s.newRunner("router-e")
	s.Require().NoError(runner.Start(stopped))
	s.Require().Eventually(runner.stopping, 5*time.Second, 10*time.Millisecond)
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-e", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)

	runner.attempt(s.ctx, claimed[0])

	s.Empty(s.dialer.dialed())
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Equal(store.Enrolled, contact.Stage, "given back, to be rung by a router that is not stopping")
	s.Equal(0, contact.Attempt)
	s.Empty(attempts)
}

func (s *RunnerSuite) TestADialRecordedAsTheRouterStopsIsNotPlaced() {
	campaign := s.launched(s.single(), 1, "UTC", "+15550000001")
	stopped, stop := context.WithCancel(s.ctx)
	stop()
	runner := s.newRunner("router-f")
	s.Require().NoError(runner.Start(stopped))
	s.Require().Eventually(runner.stopping, 5*time.Second, 10*time.Millisecond)
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-f", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)

	dialed, err := runner.ring(s.ctx, claimed[0].Campaign, claimed[0].Contact, s.single().First(), 1)
	s.Require().NoError(err)

	s.Equal(NotPlaced, dialed.Result)
	s.Empty(s.dialer.dialed(), "nobody is rung")
	_, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal(string(NotPlaced), attempts[0].Result, "the dial row is ended, not left open")
	s.Empty(attempts[0].CallOutcome, "no call was placed")
}

// clock is a time the test moves by hand.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func (c *clock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

// stubDialer ends each dial as results says for its number, in order, and as no_answer after
// them. While hold is open, every dial waits for it to close.
type stubDialer struct {
	mu      sync.Mutex
	results map[string][]Dialed
	// fails, set, fails every dial with failWith.
	fails    error
	failWith Dialed
	// onDial runs as each dial is placed.
	onDial  func(Dial)
	hold    chan struct{}
	dials   []Dial
	now     int
	highest int
}

func (d *stubDialer) answer(number string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.results[number] = []Dialed{{Outcome: outcome.Completed}}
}

func (d *stubDialer) Dial(ctx context.Context, dial Dial) (Dialed, error) {
	d.mu.Lock()
	d.dials = append(d.dials, dial)
	d.now++
	d.highest = max(d.highest, d.now)
	dialed := Dialed{Outcome: outcome.NoAnswer}
	if queued := d.results[dial.Contact.ToNumber]; len(queued) > 0 {
		dialed, d.results[dial.Contact.ToNumber] = queued[0], queued[1:]
	}
	hold, fails, failWith, onDial := d.hold, d.fails, d.failWith, d.onDial
	d.mu.Unlock()
	if fails != nil {
		d.mu.Lock()
		d.now--
		d.mu.Unlock()
		return failWith, fails
	}
	if onDial != nil {
		onDial(dial)
	}

	if hold != nil {
		<-hold
	}

	d.mu.Lock()
	d.now--
	d.mu.Unlock()
	if dialed.Result == "" || dialed.Result == Voicemail {
		dialed.CallID = dial.SessionID
		dialed.VendorCallID = "vendor-" + dial.SessionID
	}
	return dialed, nil
}

func (d *stubDialer) dialed() []Dial {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Dial(nil), d.dials...)
}

func (d *stubDialer) inFlight() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *stubDialer) most() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.highest
}

// stubTranscripts is what was said on each call, as written so far.
type stubTranscripts struct {
	mu   sync.Mutex
	said map[string][][]chatlog.Spoken
}

func (t *stubTranscripts) write(callID string, said []chatlog.Spoken) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.said[callID] = append(t.said[callID], said)
}

func (t *stubTranscripts) CallTranscript(_ context.Context, _, callID string) ([]chatlog.Spoken, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	written := t.said[callID]
	if len(written) == 0 {
		return nil, nil
	}
	return written[len(written)-1], nil
}

// stubClassifier picks outcome for every call it reads.
// stubClassifier answers outcome. While hold is open, every call waits for it to close or for
// its context to end.
type stubClassifier struct {
	outcome string
	hold    chan struct{}
	asked   atomic.Int32
	// panics, set, makes every reading panic.
	panics bool
}

func (c *stubClassifier) Classify(ctx context.Context, _ store.Campaign, _ string, _ Step, _ []chatlog.Spoken) (string, error) {
	c.asked.Add(1)
	if c.panics {
		panic("a reading that panics")
	}
	if c.hold != nil {
		select {
		case <-c.hold:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return c.outcome, nil
}

func (s *RunnerSuite) TestAVoicemailIsNotClassifiedNorDialedAgainAndTheNextAttemptIsOnSchedule() {
	// Wednesday, so three days on is a Saturday, outside the default hours.
	s.clock.set(time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	s.dialer.results["+15550000001"] = []Dialed{{Result: Voicemail, Outcome: outcome.Completed}}
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "a double dial would ring the machine again")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal(string(Voicemail), attempts[0].Result)
	s.Empty(attempts[0].ClassifyState, "no outcome is read from a machine's call")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC), contact.NextAttemptAt.UTC())
}

func (s *RunnerSuite) TestAVoicemailOnTheLastAttemptEndsAsNoResponse() {
	sequence := s.single()
	sequence.Steps[0].Attempts = []Attempt{{0}}
	s.dialer.results["+15550000001"] = []Dialed{{Result: Voicemail, Outcome: outcome.Completed}}
	campaign := s.launched(sequence, 1, "UTC", "+15550000001")

	s.tick(s.runner)

	contact, _ := s.contact(campaign, "+15550000001")
	s.Equal(store.ContactCompleted, contact.Stage)
	s.Equal(OutcomeNoResponse, contact.Outcome)
}

func (s *RunnerSuite) TestADialKeepsHowThePhoneSaysItsCallEnded() {
	// Wednesday, so three days on is a Saturday, outside the default hours.
	s.clock.set(time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC))
	s.dialer.results["+15550000001"] = []Dialed{{Outcome: outcome.Busy}}
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")

	s.tick(s.runner)

	s.Len(s.dialer.dialed(), 1, "a busy line is not rung again at once")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal("busy", attempts[0].CallOutcome)
	s.Empty(attempts[0].Result)
	s.Empty(attempts[0].ClassifyState, "nobody answered, so nothing is read")
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
	s.Require().NotNil(contact.NextAttemptAt)
	s.Equal(time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC), contact.NextAttemptAt.UTC())
}

func (s *RunnerSuite) TestATakeOverKeepsHowThePhoneSaysTheCallEnded() {
	campaign := s.launched(DefaultSequence("config-1"), 1, "UTC", "+15550000001")
	died := s.clock.now()
	claimed, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, died, lease, 10)
	s.Require().NoError(err)
	s.Require().Len(claimed, 1)
	callID := uuid.NewString()
	s.Require().NoError(s.store.CampaignAttempts.Insert(s.ctx, &store.CampaignAttempt{CampaignID: campaign.ID, ContactID: claimed[0].Contact.ID,
		StepID: "step_1", Attempt: 1, Dial: 1, CallID: callID, StartedAt: died}))
	s.Require().NoError(s.store.CallLegs.Place(s.ctx, &store.CallLeg{Token: uuid.NewString(), CustomerID: s.customerID, Direction: store.Outbound,
		CallType: "default", CallID: callID, Vendor: "twilio", LocalNumber: campaign.FromNumber, RemoteNumber: "+15550000001",
		PlacedAt: &died, Outcome: "busy"}))
	s.leasesPass(lease + time.Minute)

	s.tick(s.runner)

	s.Empty(s.dialer.dialed(), "a busy line is not rung again at once, and a call another router placed is never placed again")
	contact, attempts := s.contact(campaign, "+15550000001")
	s.Require().Len(attempts, 1)
	s.Equal("busy", attempts[0].CallOutcome)
	s.Require().NotNil(attempts[0].EndedAt)
	s.Equal(store.Enrolled, contact.Stage)
	s.Equal(2, contact.Attempt)
}

func (s *RunnerSuite) TestACallsOutcomeIsReadFromThePhone() {
	answeredAt := s.clock.now()
	calls := map[string]store.CallLeg{
		"joined":    {AnsweredAt: &answeredAt},
		"busy":      {Outcome: "busy"},
		"undecided": {},
	}
	ids := map[string]string{}
	for name, call := range calls {
		ids[name] = uuid.NewString()
		call.Token, call.CustomerID, call.CallType, call.CallID = uuid.NewString(), s.customerID, "default", ids[name]
		placed := s.clock.now()
		call.Vendor, call.LocalNumber, call.RemoteNumber, call.PlacedAt = "twilio", "+15550100000", "+15550000001", &placed
		call.Direction = store.Outbound
		s.Require().NoError(s.store.CallLegs.Place(s.ctx, &call))
	}

	for name, want := range map[string]outcome.Outcome{"joined": outcome.Completed, "busy": outcome.Busy, "undecided": outcome.Unknown} {
		got, err := callOutcome(s.ctx, s.store, s.customerID, ids[name])
		s.Require().NoError(err)
		s.Equal(want, got, name)
	}
	never, err := callOutcome(s.ctx, s.store, s.customerID, uuid.NewString())
	s.Require().NoError(err)
	s.Equal(outcome.Unknown, never, "a call the phone kept no row for")
}

// failingCallReads fails the next left reads of the phone's call record, as a database blip
// would, by handing them a context that has already ended.
type failingCallReads struct{ left atomic.Int32 }

func (f *failingCallReads) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if !strings.HasPrefix(event.Query, "SELECT") || !strings.Contains(event.Query, `FROM "call_legs"`) || f.left.Add(-1) < 0 {
		return ctx
	}
	ended, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return ended
}

func (*failingCallReads) AfterQuery(context.Context, *bun.QueryEvent) {}

// isRang reports whether query writes what a dial's call ended as, made before its outcome is
// read: an update of campaign_attempts that does not end the dial.
func isRang(query string) bool {
	return strings.HasPrefix(query, `UPDATE "campaign_attempts"`) && !strings.Contains(query, `ended_at = '`)
}

// failingWrites fails the next left queries match picks, as a database blip would, by handing
// them a context that has already ended.
type failingWrites struct {
	left  atomic.Int32
	match func(query string) bool
}

func (f *failingWrites) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if !f.match(event.Query) || f.left.Add(-1) < 0 {
		return ctx
	}
	ended, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return ended
}

func (*failingWrites) AfterQuery(context.Context, *bun.QueryEvent) {}

// stallingRangs holds the next left writes isRang picks until their context ends, or for
// longer than writeTimeout if it never does, as a database that stopped answering would.
type stallingRangs struct{ left atomic.Int32 }

func (f *stallingRangs) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if !isRang(event.Query) || f.left.Add(-1) < 0 {
		return ctx
	}
	select {
	case <-ctx.Done():
	case <-time.After(writeTimeout + 5*time.Second):
	}
	return ctx
}

func (*stallingRangs) AfterQuery(context.Context, *bun.QueryEvent) {}

// regional is the shard routing of a deployment that rings German numbers from europe-west4.
var regional = shardmap.Map{Default: "us-east4", Countries: map[string]string{"DE": "europe-west4"}}

// fromGermany is a running campaign ringing number from a German number of the customer's.
func (s *RunnerSuite) fromGermany(number string) store.Campaign {
	campaign := s.launched(s.single(), 1, "Europe/Berlin", number)
	s.Require().NoError(s.store.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{
		E164: campaign.FromNumber, Vendor: "telnyx", Country: "DE", CustomerID: s.customerID,
	}))
	return campaign
}

func (s *RunnerSuite) TestACampaignRingingFromAGermanNumberIsDialledInEuropeAndNotInTheUS() {
	s.fromGermany("+4930123456")

	s.tick(s.newRunnerIn("router-us", store.ShardClaim{Shard: "us-east4", Routing: regional}))
	s.Require().Empty(s.dialer.dialed())
	s.tick(s.newRunnerIn("router-eu", store.ShardClaim{Shard: "europe-west4", Routing: regional}))

	s.Len(s.dialer.dialed(), 1)
}

func (s *RunnerSuite) TestAGermanCampaignsRouterThatDiedIsTakenOverInEuropeAndNotInTheUS() {
	campaign := s.fromGermany("+4930123456")
	_, err := s.store.CampaignContacts.Claim(s.ctx, "router-dead", store.ShardClaim{}, s.clock.now(), lease, 10)
	s.Require().NoError(err)
	s.leasesPass(lease + time.Minute)

	s.newRunnerIn("router-us", store.ShardClaim{Shard: "us-east4", Routing: regional}).takeOver(s.ctx)
	contact, _ := s.contact(campaign, "+4930123456")
	s.Require().Equal(store.InProgress, contact.Stage)
	s.newRunnerIn("router-eu", store.ShardClaim{Shard: "europe-west4", Routing: regional}).takeOver(s.ctx)

	contact, _ = s.contact(campaign, "+4930123456")
	s.Equal(store.Enrolled, contact.Stage)
}
