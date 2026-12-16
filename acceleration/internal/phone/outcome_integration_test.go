//go:build integration

package phone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

// OutcomeSuite is what a placed call keeps for its outcome, in real Postgres: the row, the
// status URL its vendor is given, and what Stream says of its phone. The vendor is a stub named
// telnyx, and the service's clock is the suite's.
type OutcomeSuite struct {
	suite.Suite
	ctx   context.Context
	store *store.Store
	redis rueidis.Client
	// dsn is the suite's database.
	dsn string
	// redisAddress is where the suite's Redis listens.
	redisAddress string
	service      *Service
	vendor       *stub
	clock        *meteringClock
	customer     string
	e164         string
	// asked is every (customer, session) the service asked to end because nobody answered.
	asked [][2]string
	// blip fails as many reads of phone_numbers as a test sets. It is on the store from the
	// start, since bun adds a hook with no lock.
	blip *failingNumberRead
	// callbackURL is the region's own URL the next build gives the service, empty for none.
	callbackURL string
	// sealer seals the trunk password a vendor that fetches its call plan on answer is given.
	sealer *auth.Sealer
}

func TestOutcomeSuite(t *testing.T) { suite.Run(t, new(OutcomeSuite)) }

func (s *OutcomeSuite) SetupSuite() {
	dsn, address := os.Getenv("ROUTER_POSTGRES_DSN"), os.Getenv("ROUTER_REDIS_ADDR")
	if dsn == "" || address == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN and ROUTER_REDIS_ADDR must be set")
	}
	s.ctx = context.Background()
	s.redisAddress = address
	s.dsn = testenv.Database(dsn, "phone_outcome")
	opened, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.Require().NoError(opened.Migrate(s.ctx))
	s.blip = &failingNumberRead{}
	opened.GlobalDB().AddQueryHook(s.blip)
	s.store = opened
	s.T().Cleanup(func() { s.Require().NoError(opened.Close()) })
	s.redis, err = redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(s.redis.Close)
	s.sealer, err = auth.NewSealer("outcome suite")
	s.Require().NoError(err)
}

func (s *OutcomeSuite) SetupTest() {
	s.vendor = &stub{vendor: "telnyx"}
	s.clock = &meteringClock{at: time.Now().UTC().Truncate(time.Second)}
	s.callbackURL = ""
	s.build(s.vendor, "https://router.example")
}

// build builds the service over a fresh customer whose number is at vendor, reachable at
// publicURL.
func (s *OutcomeSuite) build(vendor Provider, publicURL string) {
	s.buildGated(vendor, publicURL, dlc.NewGate(s.store, s.redis, dlc.Sandbox{}, nil))
}

// buildGated is build with calls let through by gate.
func (s *OutcomeSuite) buildGated(vendor Provider, publicURL string, gate *dlc.Gate) {
	list, err := pricing.NewList("vendor", pricing.AllAtCost(prices.Vendor().Entries), slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	recorder := routing.NewRecorder(routing.Phone, s.store, nil, list, slog.New(slog.DiscardHandler))
	s.T().Cleanup(recorder.Close)
	s.customer = "customer-" + uuid.NewString()
	s.e164 = aNumber()
	config, err := DefaultConfig()
	s.Require().NoError(err)
	registry := NewRegistry(config)
	registry.Register("telnyx", func() (Provider, error) { return vendor, nil })
	declared, _ := config.Lookup("telnyx")
	for _, name := range declared.Credentials {
		s.T().Setenv(name, "set")
	}
	deployment := chattest.NewServer(s.T())
	s.service, err = NewService(ServiceOptions{
		Registry: registry, Store: s.store, Recorder: recorder, PublicURL: publicURL, CallbackURL: s.callbackURL,
		Now: s.clock.now, Sealer: s.sealer,
		Apps:   &testApps{deployment: deployment, own: map[string]*chattest.Server{}, pins: map[string]int64{}, blocked: map[string]bool{}},
		Gate:   gate,
		Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.asked = nil
	s.service.OnUnanswered(func(_ context.Context, customerID, sessionID string) {
		s.asked = append(s.asked, [2]string{customerID, sessionID})
	})
	s.Require().NoError(s.store.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{
		E164: s.e164, Vendor: "telnyx", Country: "US", CustomerID: s.customer, PurchasedAt: s.clock.now(),
	}))
}

// A call, a transfer or a press the caller asked for wrongly is ErrInvalid, which the router
// answers 400 in its own words rather than 500.
func (s *OutcomeSuite) TestACallTransferOrPressAskedWronglyIsTheCallersToChange() {
	owner := routing.Owner{CustomerID: s.customer}
	s.vendor.undialable = []CallFeature{FeatureRingTimeout}
	for name, request := range map[string]CallRequest{
		"nobody to call":                        {Owner: owner, From: s.e164},
		"a ring timeout the vendor cannot send": {Owner: owner, From: s.e164, To: "+15125550123", RingTimeout: time.Minute},
		"a session id no session can have":      {Owner: owner, From: s.e164, To: "+15125550123", SessionID: "not one!"},
		"no number to call from":                {Owner: owner, To: "+15125550123"},
	} {
		_, err := s.service.Call(s.ctx, request)
		s.ErrorIs(err, ErrInvalid, name)
	}
	s.vendor.undialable = nil
	app := s.place().StreamApp
	for name, request := range map[string]TransferRequest{
		"no call to transfer into": {Owner: owner, From: s.e164, To: "+15125550123", StreamApp: app},
		"nobody to transfer to":    {Owner: owner, From: s.e164, CallID: "call-" + uuid.NewString(), StreamApp: app},
		"no number to dial from":   {Owner: owner, To: "+15125550123", CallID: "call-" + uuid.NewString(), StreamApp: app},
	} {
		_, err := s.service.Transfer(s.ctx, request)
		s.ErrorIs(err, ErrInvalid, name)
	}
	s.ErrorIs(s.service.SendDigits(s.ctx, s.customer, "telnyx", "", "1"), ErrInvalid, "no call to press on")
}

// The SDK helpers name the call they placed by its vendor_call_id alone.
func (s *OutcomeSuite) TestALineNamingOnlyTheVendorCallIDPressesOnTheLegItsCustomerPlaced() {
	placed := s.place()
	line := s.service.Line(s.ctx, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: placed.VendorCallID,
	})

	s.True(line.Placed())
	s.Require().NoError(line.SendDigits(s.ctx, "12"))
	s.Equal([]string{placed.VendorCallID + ":12"}, s.vendor.pressed)
}

func (s *OutcomeSuite) TestALineOnALegNobodyPlacedHasNothingToPressOn() {
	line := s.service.Line(s.ctx, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, Vendor: "telnyx", VendorCallID: "call-" + uuid.NewString(),
	})

	s.False(line.Placed())
}

// A failed read of the legs keeps the press tool, because the leg is looked up again when the agent presses.
func (s *OutcomeSuite) TestALineWhoseLegCannotBeReadStillPressesOnTheLeg() {
	placed := s.place()
	late, cancel := context.WithDeadline(s.ctx, time.Now().Add(-time.Second))
	defer cancel()
	line := s.service.Line(late, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: placed.VendorCallID,
	})

	s.True(line.Placed())
	s.Require().NoError(line.SendDigits(s.ctx, "12"))
	s.Equal([]string{placed.VendorCallID + ":12"}, s.vendor.pressed)
}

func (s *OutcomeSuite) TestALineWhoseCreateWasCancelledLogsNothing() {
	var logged bytes.Buffer
	s.service.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	placed := s.place()
	logged.Reset()
	ended, cancel := context.WithCancel(s.ctx)
	cancel()
	line := s.service.Line(ended, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: placed.VendorCallID,
	})

	s.True(line.Placed())
	s.NotContains(logged.String(), "could not look up the leg")
}

func (s *OutcomeSuite) TestALineWhoseLegCannotBeReadIsLoggedAtWarn() {
	var logged bytes.Buffer
	s.service.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	placed := s.place()
	late, cancel := context.WithDeadline(s.ctx, time.Now().Add(-time.Second))
	defer cancel()
	line := s.service.Line(late, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: placed.VendorCallID,
	})

	s.True(line.Placed())
	s.Contains(logged.String(), `level=WARN msg="could not look up the leg of a placed call`)
}

func (s *OutcomeSuite) TestALineMadeBeforeItsLegDoesNotPressWhenTheLegArrives() {
	vendorCallID := "v-" + uuid.NewString()
	line := s.service.Line(s.ctx, LineOptions{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: vendorCallID})
	_, err := s.store.CallLegs.Open(s.ctx, &store.CallLeg{
		CustomerID: s.customer, CallType: "default", CallID: "call-" + uuid.NewString(),
		Vendor: "telnyx", VendorCallID: vendorCallID, Direction: store.Outbound, LocalNumber: s.e164, RemoteNumber: s.e164,
	})
	s.Require().NoError(err)

	s.False(line.Placed())
	s.Error(line.SendDigits(s.ctx, "1"))
	s.Empty(s.vendor.pressed)
}

func (s *OutcomeSuite) TestALineNamingAnotherVendorHasNothingToPressOn() {
	placed := s.place()

	line := s.service.Line(s.ctx, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, Vendor: "twilio", VendorCallID: placed.VendorCallID,
	})

	s.False(line.Placed())
	s.Empty(s.vendor.pressed)
}

// A leg of another vendor with the same id, opened after the line was made, is not pressed on.
func (s *OutcomeSuite) TestALinePressesOnTheVendorItFound() {
	placed := s.place()
	line := s.service.Line(s.ctx, LineOptions{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, VendorCallID: placed.VendorCallID,
	})
	_, err := s.store.CallLegs.Open(s.ctx, &store.CallLeg{
		CustomerID: s.customer, CallType: "default", CallID: "call-" + uuid.NewString(),
		Vendor: "twilio", VendorCallID: placed.VendorCallID, Direction: store.Outbound, LocalNumber: s.e164, RemoteNumber: s.e164,
	})
	s.Require().NoError(err)

	s.Require().NoError(line.SendDigits(s.ctx, "1"))
	s.Equal([]string{placed.VendorCallID + ":1"}, s.vendor.pressed)
}

// place places a call from the suite's number.
func (s *OutcomeSuite) place() Placed {
	placed, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123",
	})
	s.Require().NoError(err)
	return placed
}

func (s *OutcomeSuite) TestAPlacedCallIsGivenItsStatusURL() {
	placed := s.place()

	statusURL := s.vendor.dialed.StatusURL
	token, ok := strings.CutPrefix(statusURL, "https://router.example/v1/phone/status/")
	s.Require().True(ok, statusURL)
	call, err := s.service.Outcomes().Read(s.ctx, s.customer, placed.CallID)
	s.Require().NoError(err)
	s.Equal("telnyx", call.Vendor)
	s.Equal(s.e164, call.Local)
	s.Equal("+15125550123", call.Remote)
	s.Equal(placed.CallType, call.CallType)
	s.True(call.Reports)
	s.Equal(placed.VendorCallID, call.VendorCallID)
	byToken, err := s.service.Outcomes().ByToken(s.ctx, token)
	s.Require().NoError(err)
	s.Equal(call.Key, byToken.Key, "the url names this call")
}

// A vendor's callbacks about a placed call go to the region that placed it, when the region has
// its own URL, so they never land in a region that cannot reach the call.
func (s *OutcomeSuite) TestAPlacedCallsCallbacksGoToTheRegionsOwnURL() {
	plan := &planStub{stub: stub{vendor: "telnyx"}}
	s.vendor = &plan.stub
	s.callbackURL = "https://region-1.router.example"
	s.build(plan, "https://router.example")

	s.placeDetecting()

	s.True(strings.HasPrefix(s.vendor.dialed.StatusURL, "https://region-1.router.example/v1/phone/status/"),
		s.vendor.dialed.StatusURL)
	s.True(strings.HasPrefix(s.vendor.dialed.MachineURL, "https://region-1.router.example/v1/phone/machine/"),
		s.vendor.dialed.MachineURL)
	s.True(strings.HasPrefix(s.vendor.dialed.AnswerURL, "https://region-1.router.example/v1/phone/answer/"),
		s.vendor.dialed.AnswerURL)
}

// With no URL of the region's own, the callbacks go to the public URL, and the slash an operator
// typed at its end is not doubled in front of the path.
func (s *OutcomeSuite) TestThePublicURLsTrailingSlashIsNotDoubledInTheStatusURL() {
	s.build(s.vendor, "https://router.example/")

	s.place()

	s.True(strings.HasPrefix(s.vendor.dialed.StatusURL, "https://router.example/v1/phone/status/"),
		s.vendor.dialed.StatusURL)
}

func (s *OutcomeSuite) TestWithoutAPublicURLNoStatusURLIsSent() {
	s.build(s.vendor, "")

	placed := s.place()

	s.Empty(s.vendor.dialed.StatusURL)
	call, err := s.service.Outcomes().Read(s.ctx, s.customer, placed.CallID)
	s.Require().NoError(err)
	s.False(call.Reports, "nothing can post to a router nobody can reach")
}

func (s *OutcomeSuite) TestAVendorThatReportsNothingGetsNoStatusURL() {
	s.build(silent{s.vendor}, "https://router.example")

	placed := s.place()

	s.Empty(s.vendor.dialed.StatusURL)
	call, err := s.service.Outcomes().Read(s.ctx, s.customer, placed.CallID)
	s.Require().NoError(err)
	s.False(call.Reports)
}

// placeDetecting places a call that asks for answering machine detection.
func (s *OutcomeSuite) placeDetecting() Placed {
	placed, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123", DetectMachine: true,
	})
	s.Require().NoError(err)
	return placed
}

// machineToken is the token the placed call's machine URL carries.
func (s *OutcomeSuite) machineToken() string {
	return strings.TrimPrefix(s.vendor.dialed.MachineURL, "https://router.example/v1/phone/machine/")
}

// told records every report the service passes to its machine hook.
func (s *OutcomeSuite) told() *[]string {
	var got []string
	s.service.OnMachine(func(_ context.Context, customerID, sessionID string, machine Machine) {
		got = append(got, customerID+" "+sessionID+" "+string(machine))
	})
	return &got
}

func (s *OutcomeSuite) TestACallThatAsksForDetectionIsGivenAMachineURL() {
	placed := s.placeDetecting()

	token, ok := strings.CutPrefix(s.vendor.dialed.MachineURL, "https://router.example/v1/phone/machine/")
	s.Require().True(ok, s.vendor.dialed.MachineURL)
	byToken, err := s.service.Outcomes().ByToken(s.ctx, token)
	s.Require().NoError(err)
	s.Equal(placed.CallID, byToken.CallID, "the url names this call")
}

func (s *OutcomeSuite) TestACallThatDoesNotAskForDetectionIsGivenNoMachineURL() {
	s.place()

	s.Empty(s.vendor.dialed.MachineURL)
}

func (s *OutcomeSuite) TestAVendorThatCannotDetectIsGivenNoMachineURL() {
	s.build(silent{s.vendor}, "https://router.example")

	s.placeDetecting()

	s.Empty(s.vendor.dialed.MachineURL)
}

func (s *OutcomeSuite) TestWithoutAPublicURLNoMachineURLIsSent() {
	s.build(s.vendor, "")

	s.placeDetecting()

	s.Empty(s.vendor.dialed.MachineURL)
}

func (s *OutcomeSuite) TestAMachineReportTellsTheHookWhoPickedUpWhichCall() {
	told := s.told()
	placed := s.placeDetecting()

	s.Require().NoError(s.service.Machine(s.ctx, s.machineToken(), "application/x-www-form-urlencoded", []byte("machine=greeting_ended")))

	s.Equal([]string{s.customer + " " + placed.CallID + " greeting_ended"}, *told)
}

func (s *OutcomeSuite) TestAMachineReportForAnUnknownTokenIsRefused() {
	told := s.told()

	for _, token := range []string{uuid.NewString(), "not-a-token", ""} {
		err := s.service.Machine(s.ctx, token, "application/x-www-form-urlencoded", []byte("machine=human"))
		s.ErrorIs(err, ErrUnknownStatus, token)
	}
	s.Empty(*told)
}

func (s *OutcomeSuite) TestAMachineReportThatCannotBeReadIsRefusedAndTellsNobody() {
	told := s.told()
	s.placeDetecting()

	err := s.service.Machine(s.ctx, s.machineToken(), "application/x-www-form-urlencoded", []byte("nothing=here"))

	s.ErrorIs(err, ErrUnreadableStatus)
	s.Empty(*told)
}

func (s *OutcomeSuite) TestAMachineReportToACallOfAVendorThatCannotDetectIsRefused() {
	s.placeDetecting()
	token := s.machineToken()
	s.build(silent{s.vendor}, "https://router.example")

	err := s.service.Machine(s.ctx, token, "application/x-www-form-urlencoded", []byte("machine=human"))

	s.ErrorIs(err, ErrUnknownStatus)
}

func (s *OutcomeSuite) TestADialThatFailsLeavesNoOutcome() {
	s.vendor.err = errors.New("telnyx is having a day")
	sessionID := uuid.NewString()

	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123", SessionID: sessionID,
	})
	s.Require().Error(err)

	_, err = s.service.Outcomes().Read(s.ctx, s.customer, sessionID)
	s.ErrorIs(err, outcome.ErrUnknownCall)
}

func (s *OutcomeSuite) TestACallCancelledBeforeItWasSentWasNeverPlaced() {
	ctx, cancel := context.WithCancel(s.ctx)
	cancel()

	_, err := s.service.Call(ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})

	s.ErrorIs(err, ErrNotPlaced)
	s.Empty(s.vendor.dialed.To, "the vendor was never asked")
}

// A call that fails before the vendor is asked, on a database blip, rang nobody, which a
// campaign needs to know to try the person again without using an attempt.
func (s *OutcomeSuite) TestACallThatFailedBeforeItWasSentWasNeverDialed() {
	s.blip.left.Store(1)

	_, err := s.service.Call(s.ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})

	s.Require().Error(err)
	s.ErrorIs(err, ErrNotDialed)
	s.NotErrorIs(err, ErrCannotDial, "a second try may pass")
	s.NotErrorIs(err, ErrNotPlaced, "nothing was cancelled")
	s.Empty(s.vendor.dialed.To, "the vendor was never asked")
}

// A failure that placing the call again would meet again is marked cannot-dial, not never
// dialed: a campaign would otherwise try a number the app no longer holds for ever. Its own
// text is kept, as the API answers with it.
func (s *OutcomeSuite) TestACallFromANumberNotHeldIsNotMarkedNeverDialed() {
	_, err := s.service.Call(s.ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: "+15125550199", To: "+15125550123"})

	s.Require().Error(err)
	s.ErrorIs(err, store.ErrNoNumber)
	s.NotErrorIs(err, ErrNotDialed)
	s.ErrorIs(err, ErrCannotDial, "a campaign ends the contact instead")
	s.Equal(errors.Unwrap(err).Error(), err.Error(), "the marker adds no text")
}

// failingNumberRead fails the next left reads of phone_numbers, as a database blip would, by
// handing them a context that has already ended.
type failingNumberRead struct{ left atomic.Int32 }

func (f *failingNumberRead) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if !strings.HasPrefix(event.Query, "SELECT") || !strings.Contains(event.Query, `FROM "phone_numbers"`) || f.left.Add(-1) < 0 {
		return ctx
	}
	ended, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return ended
}

func (*failingNumberRead) AfterQuery(context.Context, *bun.QueryEvent) {}

// A vendor that fails the dial had the request, so the phone may be ringing.
func (s *OutcomeSuite) TestACallTheVendorFailedMayHaveRung() {
	s.vendor.err = errors.New("telnyx is having a day")

	_, err := s.service.Call(s.ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})

	s.Require().Error(err)
	s.NotErrorIs(err, ErrNotDialed)
	s.NotErrorIs(err, ErrCannotDial)
}

func (s *OutcomeSuite) TestACallCancelledWhileTheVendorWasDialingMayHaveRung() {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.build(&hangingUp{stub: s.vendor, cancel: cancel}, "https://router.example")

	_, err := s.service.Call(ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})

	s.Require().Error(err)
	s.NotErrorIs(err, ErrNotPlaced, "the vendor had the request, so the phone may be ringing")
}

// hangingUp is a vendor whose dial is cut off by its caller going away mid-request.
type hangingUp struct {
	*stub
	cancel context.CancelFunc
}

func (h *hangingUp) Dial(ctx context.Context, outbound Outbound) (Dialed, error) {
	h.stub.dialed = outbound
	h.cancel()
	return Dialed{}, ctx.Err()
}

// placeReported places a call and returns it with the token its status URL carries.
func (s *OutcomeSuite) placeReported() (Placed, string) {
	placed := s.place()
	return placed, strings.TrimPrefix(s.vendor.dialed.StatusURL, "https://router.example/v1/phone/status/")
}

// report posts result and word to the status URL of the call token names.
func (s *OutcomeSuite) report(token string, result CallResult, word string) error {
	body := url.Values{"result": {string(result)}, "word": {word}}.Encode()
	return s.service.ReportStatus(s.ctx, token, "application/x-www-form-urlencoded", []byte(body))
}

// answered is the placed call's phone joining its Stream call, as the participant event says.
func (s *OutcomeSuite) answered(placed Placed) {
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "phone-1",
		"+15125550123", time.Time{}))
}

// left is the placed call's phone leaving its Stream call, as the participant event says.
func (s *OutcomeSuite) left(placed Placed) {
	s.Require().NoError(s.service.Left(s.ctx, everyApp, placed.CallType, placed.CallID, "phone-1", time.Time{}))
}

// ended is the Stream call ending, as session_ended says.
func (s *OutcomeSuite) ended(callType, callID string) {
	s.Require().NoError(s.service.EndLegs(s.ctx, everyApp, callType, callID, time.Time{}))
}

// transfer rings human into the call, from the suite's number.
func (s *OutcomeSuite) transfer(callID, human string) {
	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: human, CallID: callID,
	})
	s.Require().NoError(err)
}

// arrived opens the inbound leg of a call to the suite's number, as a session_started that
// lists no caller does.
func (s *OutcomeSuite) arrived(callID string) {
	s.service.OpenLeg(s.ctx, routing.Owner{CustomerID: s.customer, Attribution: routing.Attribution{APIKey: routing.OriginPhoneInbound}},
		store.CallLeg{CallType: defaultCallType, CallID: callID, StreamSessionID: "session-1", Vendor: "telnyx",
			Direction: store.Inbound, LocalNumber: s.e164, Country: "US"}, true)
}

// read reads back how the placed call ended.
func (s *OutcomeSuite) read(callID string) outcome.Call {
	call, err := s.service.Outcomes().Read(s.ctx, s.customer, callID)
	s.Require().NoError(err)
	return call
}

// carrierSeries is what the telnyx series of the carrier metrics hold now, read off the
// registry /metrics serves: the refused and the failed dials, the calls whose final SIP response
// was 486, and the post-dial delays' count and sum. No other suite in this package runs while one
// does.
func carrierSeries() map[string]float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		panic(err)
	}
	held := map[string]float64{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			if labels["vendor"] != "telnyx" || labels["direction"] != "outbound" {
				continue
			}
			switch {
			case family.GetName() == "router_phone_call_outcomes_total" && labels["outcome"] == "refused":
				held["refused"] = metric.GetCounter().GetValue()
			case family.GetName() == "router_phone_call_outcomes_total" && labels["outcome"] == "failed":
				held["failed"] = metric.GetCounter().GetValue()
			case family.GetName() == "router_phone_call_sip_responses_total" && labels["code"] == "486":
				held["sip 486"] = metric.GetCounter().GetValue()
			case family.GetName() == "router_phone_post_dial_delay_seconds":
				held["delays"] = float64(metric.GetHistogram().GetSampleCount())
				held["delay seconds"] = metric.GetHistogram().GetSampleSum()
			}
		}
	}
	return held
}

// carrierGrowth is how much each carrier series grew since before.
func carrierGrowth(before map[string]float64) map[string]float64 {
	grew := map[string]float64{}
	for name, now := range carrierSeries() {
		if now != before[name] {
			grew[name] = now - before[name]
		}
	}
	return grew
}

// TestADialIsCountedRefusedOnlyWhenTheVendorAnswered catches a failed dial counted under the
// wrong outcome: refused is the vendor's API answering with an error status; every other dial
// failure, which the vendor never answered, is the router's own, counted failed. The errors are
// the shapes the vendors' clients return (twilio.Provider.do, siptrunk.Provider.Dial).
func (s *OutcomeSuite) TestADialIsCountedRefusedOnlyWhenTheVendorAnswered() {
	for _, edge := range []struct {
		name    string
		err     error
		counted string
	}{
		{"a 422 the vendor answered", &VendorError{Vendor: "telnyx", Path: "/calls", Status: 422, Message: "bad number"}, "refused"},
		{"a 503 the vendor answered", &VendorError{Vendor: "telnyx", Path: "/calls", Status: 503}, "refused"},
		{"a 300, the lowest status outside 2xx", &VendorError{Vendor: "telnyx", Path: "/calls", Status: 300}, "refused"},
		{"a refusal wrapped twice", stack.Wrap(fmt.Errorf("dial: %w", &VendorError{Vendor: "telnyx", Status: 429})), "refused"},
		{"no answer: a timeout", stack.Wrap(&VendorError{Vendor: "telnyx", Path: "/calls", Message: "no answer",
			Cause: context.DeadlineExceeded}), "failed"},
		{"a request that could not be built", &VendorError{Vendor: "telnyx", Path: "/calls", Message: "could not build the request",
			Cause: errors.New("bad url")}, "failed"},
		{"a 2xx answer that could not be read", &VendorError{Vendor: "telnyx", Path: "/calls", Status: 299,
			Message: "could not read the answer"}, "failed"},
		{"a 200 answer that could not be read", &VendorError{Vendor: "telnyx", Path: "/calls", Status: 200,
			Message: "could not read the answer"}, "failed"},
		{"a node shutting down", stack.Wrap(errors.New("phone: this node is shutting down and places no more calls")), "failed"},
		{"a ring timeout the vendor does not allow", stack.Wrap(Invalid(errors.New("twilio: 700s is too long"))), "failed"},
	} {
		s.Run(edge.name, func() {
			before := carrierSeries()
			s.vendor.err = edge.err

			_, err := s.service.Call(s.ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})
			s.Require().Error(err)

			s.Equal(map[string]float64{edge.counted: 1}, carrierGrowth(before))
		})
	}
}

func (s *OutcomeSuite) TestACallCancelledWhileTheVendorWasDialingIsNoRefusal() {
	before := carrierSeries()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.build(&hangingUp{stub: s.vendor, cancel: cancel}, "https://router.example")

	_, err := s.service.Call(ctx, CallRequest{Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123"})
	s.Require().Error(err)

	s.Empty(carrierGrowth(before), "the phone may be ringing")
}

func (s *OutcomeSuite) TestAVendorsReportOfTheCarrierIsCounted() {
	before := carrierSeries()
	_, token := s.placeReported()
	s.clock.advance(4 * time.Second)

	s.Require().NoError(s.service.ReportStatus(s.ctx, token, "application/x-www-form-urlencoded",
		[]byte("word=ringing&ringing=1")))
	s.Require().NoError(s.service.ReportStatus(s.ctx, token, "application/x-www-form-urlencoded",
		[]byte("result=busy&word=486&sip=486&pdd=2s")))

	s.Equal(map[string]float64{"sip 486": 1, "delays": 2, "delay seconds": 6}, carrierGrowth(before))
}

func (s *OutcomeSuite) TestAVendorsBusyIsTheCallsOutcome() {
	placed, token := s.placeReported()

	s.Require().NoError(s.report(token, CallBusy, "busy"))

	call := s.read(placed.CallID)
	s.Equal(outcome.Busy, call.Outcome)
	s.Equal("busy", call.VendorStatus)
	s.True(call.NobodyAnswered())
}

func (s *OutcomeSuite) TestASecondFinalReportDoesNotOverwriteTheFirst() {
	placed, token := s.placeReported()
	s.Require().NoError(s.report(token, CallBusy, "busy"))

	s.Require().NoError(s.report(token, CallNoAnswer, "no-answer"))

	call := s.read(placed.CallID)
	s.Equal(outcome.Busy, call.Outcome)
	s.Equal("busy", call.VendorStatus)
}

func (s *OutcomeSuite) TestANoAnswerAfterThePhoneJoinedIsCompleted() {
	placed, token := s.placeReported()
	s.answered(placed)

	s.Require().NoError(s.report(token, CallNoAnswer, "no-answer"))

	call := s.read(placed.CallID)
	s.Equal(outcome.Completed, call.Outcome)
	s.False(call.NobodyAnswered())
}

func (s *OutcomeSuite) TestAReportBeforeTheSessionOpensIsStored() {
	sessionID := uuid.NewString()
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123", SessionID: sessionID,
	})
	s.Require().NoError(err)
	token := strings.TrimPrefix(s.vendor.dialed.StatusURL, "https://router.example/v1/phone/status/")

	s.Require().NoError(s.report(token, CallFailed, "failed"))

	s.Equal(outcome.Failed, s.read(sessionID).Outcome)
}

func (s *OutcomeSuite) TestANonFinalReportDecidesNothing() {
	placed, token := s.placeReported()

	s.Require().NoError(s.report(token, "", "ringing"))

	call := s.read(placed.CallID)
	s.Empty(call.Outcome)
	s.Nil(call.DecidedAt)
	s.Nil(call.EndedAt)
	s.Equal("ringing", call.VendorStatus)
}

func (s *OutcomeSuite) TestABadTokenChangesNothing() {
	placed := s.place()

	err := s.report(uuid.NewString(), CallBusy, "busy")

	s.ErrorIs(err, ErrUnknownStatus)
	s.Empty(s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestATokenThatIsNotAUUIDChangesNothing() {
	placed := s.place()

	err := s.report("not-a-token", CallBusy, "busy")

	s.ErrorIs(err, ErrUnknownStatus)
	s.Empty(s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestACallAnsweredAndEndedIsCompleted() {
	placed := s.place()
	s.clock.advance(20 * time.Second)
	s.answered(placed)
	s.clock.advance(61 * time.Second)

	s.left(placed)

	call := s.read(placed.CallID)
	s.Equal(outcome.Completed, call.Outcome)
	s.Require().NotNil(call.AnsweredAt)
	duration, ok := call.Duration()
	s.True(ok)
	s.Equal(61*time.Second, duration, "from the join, not the dial")
}

func (s *OutcomeSuite) TestACallNeverAnsweredIsNoAnswerWhenItEnds() {
	placed := s.place()
	s.clock.advance(time.Minute)

	s.ended(placed.CallType, placed.CallID)

	call := s.read(placed.CallID)
	s.Equal(outcome.NoAnswer, call.Outcome)
	s.True(call.NobodyAnswered())
}

func (s *OutcomeSuite) TestARingingCallItsSessionLeftIsHungUpAndCanceled() {
	placed := s.place()

	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID))

	s.Equal([]string{placed.VendorCallID}, s.vendor.hungUp)
	call := s.read(placed.CallID)
	s.Equal(outcome.Canceled, call.Outcome)
	s.True(call.NobodyAnswered())
}

func (s *OutcomeSuite) TestAnAnsweredCallIsNotHungUp() {
	placed := s.place()
	s.answered(placed)

	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID))

	s.Empty(s.vendor.hungUp, "the person picked up")
	s.NotEqual(outcome.Canceled, s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestACallTheVendorAlreadyEndedIsNotHungUp() {
	placed, token := s.placeReported()
	s.Require().NoError(s.report(token, CallNoAnswer, "no-answer"))

	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID))

	s.Empty(s.vendor.hungUp, "nothing is ringing")
	s.Equal(outcome.NoAnswer, s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestAVendorThatCannotHangUpSaysSo() {
	s.build(plainVendor{s.vendor}, "https://router.example")
	placed := s.place()

	err := s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID)

	s.ErrorIs(err, ErrNotImplemented)
	s.ErrorContains(err, "telnyx")
	s.Empty(s.read(placed.CallID).Outcome, "the phone may still be ringing")
}

func (s *OutcomeSuite) TestARowNeverDialledIsNotHungUp() {
	callID := uuid.NewString()
	_, err := s.service.Outcomes().Placed(s.ctx, outcome.Call{
		Key:    outcome.Key{CustomerID: s.customer, CallType: "default", CallID: callID, Local: s.e164, Remote: "+15125550123"},
		Vendor: "telnyx",
	})
	s.Require().NoError(err)

	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, callID))

	s.Empty(s.vendor.hungUp, "the vendor has no call to hang up")
	s.Empty(s.read(callID).Outcome)
}

func (s *OutcomeSuite) TestAHangUpTheVendorRefusesKeepsNoOutcome() {
	placed := s.place()
	s.vendor.err = errors.New("vendor down")

	err := s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID)

	s.ErrorContains(err, "vendor down")
	s.Empty(s.read(placed.CallID).Outcome, "the phone may still be ringing")
}

func (s *OutcomeSuite) TestASessionWithNoPlacedCallHangsUpNothing() {
	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, "never-placed"))

	s.Empty(s.vendor.hungUp)
}

func (s *OutcomeSuite) TestAVendorReportAfterTheHangUpKeepsCanceled() {
	placed, token := s.placeReported()
	s.Require().NoError(s.service.HangUpUnanswered(s.ctx, s.customer, placed.CallID))

	s.Require().NoError(s.report(token, CallCompleted, "completed"))
	s.Require().NoError(s.report(token, CallNoAnswer, "no-answer"))

	s.Equal(outcome.Canceled, s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestACallAtAVendorThatReportsNothingIsUnknownWhenUnanswered() {
	s.build(silent{s.vendor}, "https://router.example")
	placed := s.place()
	s.clock.advance(time.Minute)

	s.ended(placed.CallType, placed.CallID)

	s.Equal(outcome.Unknown, s.read(placed.CallID).Outcome)
}

func (s *OutcomeSuite) TestAVendorsBusyStaysWhenTheUnansweredCallEnds() {
	placed, token := s.placeReported()
	s.Require().NoError(s.report(token, CallBusy, "busy"))

	s.ended(placed.CallType, placed.CallID)

	call := s.read(placed.CallID)
	s.Equal(outcome.Busy, call.Outcome)
	s.NotNil(call.EndedAt)
}

func (s *OutcomeSuite) TestAVendorsBusyBecomesCompletedWhenThePhoneJoins() {
	placed, token := s.placeReported()
	s.Require().NoError(s.report(token, CallBusy, "busy"))

	s.answered(placed)

	call := s.read(placed.CallID)
	s.Equal(outcome.Completed, call.Outcome)
	s.Equal("busy", call.VendorStatus)
}

func (s *OutcomeSuite) TestATransferLegDoesNotChangeThePlacedCall() {
	placed := s.place()
	s.transfer(placed.CallID, "+15125550124")
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "human-1",
		"+15125550124", time.Time{}))
	s.clock.advance(time.Minute)

	s.Require().NoError(s.service.Left(s.ctx, everyApp, placed.CallType, placed.CallID, "human-1", time.Time{}))

	call := s.read(placed.CallID)
	s.Nil(call.AnsweredAt, "the human the agent transferred to is not the person the call rang")
	s.Nil(call.EndedAt)
	s.Empty(call.Outcome)
}

// TestATransferLegNobodyAnsweredIsCountedUnknown catches an unanswered transfer's leg counted as
// answered, or not at all, when the Stream call ends: the leg sweep or session_ended (EndLegs)
// tells the keeper, as a phone leaving does.
func (s *OutcomeSuite) TestATransferLegNobodyAnsweredIsCountedUnknown() {
	placed := s.place()
	s.transfer(placed.CallID, "+15125550124")
	before := s.callsCounted()
	s.clock.advance(time.Minute)

	s.ended(placed.CallType, placed.CallID)

	s.Equal(map[[2]string]float64{{"outbound", "no_answer"}: 1, {"transfer", "unknown"}: 1}, s.countedSince(before))
}

// TestATransferLegRevivedByALateJoinIsCountedOnce catches a transfer's leg counted twice: once
// unknown at its first end, then again completed when the human's join, delivered again after
// the call ended, revives it (CallLegs.Connect). Its first end is what it is counted under.
func (s *OutcomeSuite) TestATransferLegRevivedByALateJoinIsCountedOnce() {
	placed := s.place()
	s.transfer(placed.CallID, "+15125550124")
	before := s.callsCounted()
	s.clock.advance(10 * time.Second)
	joined := s.clock.now()
	s.clock.advance(10 * time.Second)
	s.ended(placed.CallType, placed.CallID)

	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "human-1",
		"+15125550124", joined))

	s.Equal(map[[2]string]float64{{"outbound", "no_answer"}: 1, {"transfer", "unknown"}: 1}, s.countedSince(before))
}

// TestATransferLegWhosePhoneLeftBeforeItsJoinIsCounted catches a transfer's leg that ends inside
// Connect (its leave was kept before its join) being taken for a revived one and not counted:
// Revived is set only when the leg ended before the join came.
func (s *OutcomeSuite) TestATransferLegWhosePhoneLeftBeforeItsJoinIsCounted() {
	placed := s.place()
	s.transfer(placed.CallID, "+15125550124")
	before := s.callsCounted()
	s.clock.advance(10 * time.Second)
	joined := s.clock.now()
	s.clock.advance(10 * time.Second)
	s.Require().NoError(s.service.Left(s.ctx, everyApp, placed.CallType, placed.CallID, "human-1", s.clock.now()))

	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "human-1",
		"+15125550124", joined))

	s.Equal(map[[2]string]float64{{"transfer", "completed"}: 1}, s.countedSince(before))
}

func (s *OutcomeSuite) TestAnInboundCallHasNoRow() {
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, defaultCallType, callID, "session-1", "caller-1",
		"+15125550199", time.Time{}))
	s.clock.advance(time.Minute)

	s.ended(defaultCallType, callID)

	_, err := s.service.Outcomes().Read(s.ctx, s.customer, callID)
	s.ErrorIs(err, outcome.ErrUnknownCall)
}

func (s *OutcomeSuite) TestAStatusAfterTheTokenIsSweptIs404AndKeepsTheOutcome() {
	placed, token := s.placeReported()
	s.answered(placed)
	s.clock.advance(time.Minute)
	s.ended(placed.CallType, placed.CallID)
	s.clock.advance(statusTokenLifetime + time.Minute)

	swept, err := s.service.SweepStatusTokens(s.ctx)
	s.Require().NoError(err)
	s.Positive(swept)

	s.ErrorIs(s.report(token, CallBusy, "busy"), ErrUnknownStatus)
	call := s.read(placed.CallID)
	s.Equal(outcome.Completed, call.Outcome)
	s.NotNil(call.EndedAt)
}

// asksOnceToEnd checks a final result nobody answered asks once for the placed call's session
// to end.
func (s *OutcomeSuite) asksOnceToEnd(result CallResult, word string) {
	placed, token := s.placeReported()

	s.Require().NoError(s.report(token, result, word))

	s.Equal([][2]string{{s.customer, placed.SessionID}}, s.asked)
}

func (s *OutcomeSuite) TestABusyCallAsksForItsSessionToEnd() {
	s.asksOnceToEnd(CallBusy, "busy")
}

func (s *OutcomeSuite) TestANoAnswerCallAsksForItsSessionToEnd() {
	s.asksOnceToEnd(CallNoAnswer, "no-answer")
}

func (s *OutcomeSuite) TestAFailedCallAsksForItsSessionToEnd() {
	s.asksOnceToEnd(CallFailed, "failed")
}

func (s *OutcomeSuite) TestACanceledCallAsksForItsSessionToEnd() {
	s.asksOnceToEnd(CallCanceled, "canceled")
}

func (s *OutcomeSuite) TestACompletedCallAsksNothing() {
	_, token := s.placeReported()

	s.Require().NoError(s.report(token, CallCompleted, "completed"))

	s.Empty(s.asked)
}

func (s *OutcomeSuite) TestANonFinalReportAsksNothing() {
	_, token := s.placeReported()

	s.Require().NoError(s.report(token, "", "ringing"))

	s.Empty(s.asked)
}

func (s *OutcomeSuite) TestABusyAfterThePhoneJoinedAsksNothing() {
	placed, token := s.placeReported()
	s.answered(placed)

	s.Require().NoError(s.report(token, CallBusy, "busy"))

	s.Empty(s.asked)
}

func (s *OutcomeSuite) TestAnInboundCallAsksNothing() {
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, defaultCallType, callID, "session-1", "caller-1",
		"+15125550199", time.Time{}))
	s.clock.advance(time.Minute)

	s.ended(defaultCallType, callID)

	s.Empty(s.asked)
}

// callsCounted is what router_phone_call_outcomes_total holds for telnyx, by direction and
// outcome, read off the registry /metrics serves. No other test in this package counts calls
// while a suite runs, so a test reads a change from it.
func (s *OutcomeSuite) callsCounted() map[[2]string]float64 { return s.callsCountedAt("telnyx") }

// callsCountedAt is callsCounted for vendor.
func (s *OutcomeSuite) callsCountedAt(vendor string) map[[2]string]float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	counted := map[[2]string]float64{}
	for _, family := range families {
		if family.GetName() != "router_phone_call_outcomes_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["vendor"] == vendor {
				counted[[2]string{labels["direction"], labels["outcome"]}] = metric.GetCounter().GetValue()
			}
		}
	}
	return counted
}

// countedSince is what the calls counted for telnyx grew by since before.
func (s *OutcomeSuite) countedSince(before map[[2]string]float64) map[[2]string]float64 {
	return s.countedAtSince("telnyx", before)
}

// countedAtSince is countedSince for vendor.
func (s *OutcomeSuite) countedAtSince(vendor string, before map[[2]string]float64) map[[2]string]float64 {
	grew := map[[2]string]float64{}
	for series, now := range s.callsCountedAt(vendor) {
		if now != before[series] {
			grew[series] = now - before[series]
		}
	}
	return grew
}

func (s *OutcomeSuite) TestABusyPlacedCallIsCountedOnceWhenItsCallEnds() {
	before := s.callsCounted()
	placed, token := s.placeReported()
	s.Require().NoError(s.report(token, CallBusy, "busy"))

	s.ended(placed.CallType, placed.CallID)
	s.ended(placed.CallType, placed.CallID)

	s.Equal(map[[2]string]float64{{"outbound", "busy"}: 1}, s.countedSince(before))
}

func (s *OutcomeSuite) TestAnAnsweredPlacedCallIsCountedOnceWhenItsPhoneLeavesAndTheCallEnds() {
	before := s.callsCounted()
	placed, token := s.placeReported()
	s.answered(placed)
	s.Require().NoError(s.report(token, CallCompleted, "completed"))
	s.clock.advance(time.Minute)

	s.left(placed)
	s.ended(placed.CallType, placed.CallID)

	s.Equal(map[[2]string]float64{{"outbound", "completed"}: 1}, s.countedSince(before))
}

func (s *OutcomeSuite) TestAnArrivingCallIsCountedInboundWhenItEnds() {
	before := s.callsCounted()
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, defaultCallType, callID, "session-1", "caller-1",
		"+15125550199", time.Time{}))
	s.clock.advance(time.Minute)

	s.ended(defaultCallType, callID)
	s.ended(defaultCallType, callID)

	s.Equal(map[[2]string]float64{{"inbound", "completed"}: 1}, s.countedSince(before))
}

// TestATransferIsCountedUnderTransferBesideThePlacedCall catches a transfer's leg left uncounted
// when the human leaves (Service.tell), or counted under outbound, beside the placed call.
func (s *OutcomeSuite) TestATransferIsCountedUnderTransferBesideThePlacedCall() {
	placed := s.place()
	before := s.callsCounted()
	s.transfer(placed.CallID, "+15125550124")
	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "human-1",
		"+15125550124", time.Time{}))
	s.clock.advance(time.Minute)

	s.Require().NoError(s.service.Left(s.ctx, everyApp, placed.CallType, placed.CallID, "human-1", time.Time{}))

	s.Equal(map[[2]string]float64{{"transfer", "completed"}: 1}, s.countedSince(before))
}

// A join refused on its first delivery and delivered again after the call ended revives the leg,
// and the stored outcome becomes completed; the call was counted when its leg first ended, under
// what was known then, and is not counted again.
func (s *OutcomeSuite) TestAJoinDeliveredAgainAfterTheCallEndedDoesNotCountTheCallAgain() {
	before := s.callsCounted()
	placed := s.place()
	s.clock.advance(10 * time.Second)
	joined := s.clock.now()
	s.clock.advance(10 * time.Second)
	s.ended(placed.CallType, placed.CallID)

	s.Require().NoError(s.service.Connect(s.ctx, everyApp, placed.CallType, placed.CallID, "session-1", "phone-1",
		"+15125550123", joined))

	s.Equal(outcome.Completed, s.read(placed.CallID).Outcome)
	s.Equal(map[[2]string]float64{{"outbound", "no_answer"}: 1}, s.countedSince(before))
}

func (s *OutcomeSuite) TestAnArrivingCallItsAgentLeftOnTheLineIsCountedDropped() {
	before := s.callsCounted()
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.Require().NoError(s.store.Sessions.Upsert(s.ctx, &store.AgentSession{
		ID: callID, CustomerID: s.customer,
	}))
	s.Require().NoError(s.store.Sessions.Close(s.ctx, s.customer, callID, s.clock.now(), s.clock.now(), ""))
	s.clock.advance(time.Minute)

	s.ended(defaultCallType, callID)

	s.Equal(map[[2]string]float64{{"inbound", "dropped"}: 1}, s.countedSince(before))
}

func (s *OutcomeSuite) TestACallOnACustomersTrunkIsCountedUnderTheTrunk() {
	before := s.callsCountedAt(SIPTrunkVendor)
	callID := "call-" + uuid.NewString()
	s.service.OpenLeg(s.ctx, routing.Owner{CustomerID: s.customer, Attribution: routing.Attribution{APIKey: routing.OriginPhoneInbound}},
		store.CallLeg{CallType: defaultCallType, CallID: callID, StreamSessionID: "session-1", Vendor: SIPTrunkVendor,
			Direction: store.Inbound, LocalNumber: s.e164, Country: "US"}, true)
	s.clock.advance(time.Minute)

	s.ended(defaultCallType, callID)

	s.Equal(map[[2]string]float64{{"inbound", "completed"}: 1}, s.countedAtSince(SIPTrunkVendor, before))
}

// TestAnArrivingCallIsCountedCompletedWhenRedisHangs catches the read of a leg's refusal mark
// spending the whole budget of the leg's end: a Redis that answers nothing left the end no time
// to be kept, and the call was counted nowhere, where it is documented as completed.
func (s *OutcomeSuite) TestAnArrivingCallIsCountedCompletedWhenRedisHangs() {
	hang := &atomic.Bool{}
	hanging, err := store.OpenShards(store.Options{DSN: s.dsn, Redis: store.Redis{Address: s.redisThatHangs(hang)}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(hanging.Close()) })
	// Before the store closes: a close waits on the connection the proxy holds.
	s.T().Cleanup(func() { hang.Store(false) })
	s.service.store = hanging
	before := s.callsCounted()
	callID := "call-" + uuid.NewString()
	s.arrived(callID)
	s.clock.advance(time.Minute)

	hang.Store(true)
	started := time.Now()
	s.ended(defaultCallType, callID)

	s.Less(time.Since(started), outcomeTimeout, "the end waited out its whole budget")
	s.Equal(map[[2]string]float64{{"inbound", "completed"}: 1}, s.countedSince(before))
}

// redisThatHangs is the address of a proxy to the suite's Redis that, while hang is set,
// passes nothing on in either direction: a Redis that is up and answers nothing.
func (s *OutcomeSuite) redisThatHangs(hang *atomic.Bool) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.T().Cleanup(func() { listener.Close() })
	pass := func(to, from net.Conn) {
		defer to.Close()
		defer from.Close()
		buffer := make([]byte, 32*1024)
		for {
			n, err := from.Read(buffer)
			for hang.Load() {
				time.Sleep(10 * time.Millisecond)
			}
			if n > 0 {
				if _, err := to.Write(buffer[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", s.redisAddress)
			if err != nil {
				conn.Close()
				continue
			}
			go pass(upstream, conn)
			go pass(conn, upstream)
		}
	}()
	return listener.Addr().String()
}

// serviceOf is a service over the suite's store whose registry declares only vendor.
func (s *OutcomeSuite) serviceOf(vendor string) *Service {
	service, err := NewService(ServiceOptions{
		Registry: NewRegistry(Config{Vendors: []Vendor{{Vendor: vendor}}}), Store: s.store, Now: s.clock.now,
		Gate: dlc.NewGate(s.store, s.redis, dlc.Sandbox{}, nil), Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	return service
}

// transferLeg is the leg of a transfer that rings +15125550124 from the suite's number into callID.
func (s *OutcomeSuite) transferLeg(vendor, callID string) store.CallLeg {
	return store.CallLeg{CallType: defaultCallType, CallID: callID, Vendor: vendor, Direction: store.Outbound,
		LocalNumber: s.e164, RemoteNumber: "+15125550124", Country: "US"}
}

// TestAnArrivingCallSeedsItsVendorWhenItsLegOpens catches an inbound call that seeds its vendor
// only when it ends, so the series start at 1. The leg opens before the caller joins, so nothing
// else tells the keeper.
func (s *OutcomeSuite) TestAnArrivingCallSeedsItsVendorWhenItsLegOpens() {
	vendor := "seeded-" + uuid.NewString()

	s.serviceOf(vendor).OpenLeg(s.ctx, routing.Owner{CustomerID: s.customer}, store.CallLeg{
		CallType: defaultCallType, CallID: "call-" + uuid.NewString(), StreamSessionID: "session-1", Vendor: vendor,
		Direction: store.Inbound, LocalNumber: s.e164, Country: "US",
	}, false)

	s.Equal(phoneSeries{exposed: 80}, phoneSeriesOf(s.T(), vendor))
}

func (s *OutcomeSuite) TestATransfersLegSeedsItsVendorWhenItOpens() {
	vendor := "seeded-" + uuid.NewString()

	s.serviceOf(vendor).OpenLeg(s.ctx, routing.Owner{CustomerID: s.customer}, s.transferLeg(vendor, "call-"+uuid.NewString()), false)

	s.Equal(phoneSeries{exposed: 80}, phoneSeriesOf(s.T(), vendor))
}

// TestAJoinSeedsTheVendorOfALegAnotherNodeOpened catches a node that seeds nothing when the
// phone's join reaches it first. The node that opened the leg does not name the vendor, so it
// seeds only `other`.
func (s *OutcomeSuite) TestAJoinSeedsTheVendorOfALegAnotherNodeOpened() {
	vendor := "seeded-" + uuid.NewString()
	callID := "call-" + uuid.NewString()
	s.serviceOf("elsewhere-"+uuid.NewString()).OpenLeg(s.ctx, routing.Owner{CustomerID: s.customer}, s.transferLeg(vendor, callID), false)
	s.Require().Zero(phoneSeriesOf(s.T(), vendor).exposed)

	s.Require().NoError(s.serviceOf(vendor).Connect(s.ctx, everyApp, defaultCallType, callID, "session-1", "human-1",
		"+15125550124", time.Time{}))

	s.Equal(phoneSeries{exposed: 80}, phoneSeriesOf(s.T(), vendor))
}
