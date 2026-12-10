//go:build integration

package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/telnyxsig"
)

// TelnyxHookSuite is Telnyx asking the router where a call to one of the numbers on its
// TeXML application goes, signed with the account's key as Telnyx signs it.
type TelnyxHookSuite struct {
	RouterSuite
	private ed25519.PrivateKey
	logged  *lockedLog
	// since is how much of logged had been written when the current test started.
	since int
	e164  string
}

func TestTelnyxHookSuite(t *testing.T) {
	runSuite(t, new(TelnyxHookSuite))
}

func (s *TelnyxHookSuite) SetupSuite() {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	s.Require().NoError(err)
	s.private = private
	s.telnyxPublicKey = public
	s.telnyxConnectionID = "1234567890"
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
}

func (s *TelnyxHookSuite) SetupTest() {
	s.since = len(s.logged.String())
	s.useApp(s.data.createApp())
	s.e164 = s.utils.number()
}

func (s *TelnyxHookSuite) TestACallIsSentToTheNumbersOwnTrunk() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-pa$$<word>")

	status, contentType, body := s.deliver(s.call(s.e164), true)

	s.Require().Equal(http.StatusOK, status, body)
	s.Equal("application/xml", contentType)
	var parsed struct {
		Dial struct {
			Sip struct {
				URI      string `xml:",chardata"`
				Username string `xml:"username,attr"`
				Password string `xml:"password,attr"`
			} `xml:"Sip"`
		} `xml:"Dial"`
	}
	s.Require().NoError(xml.Unmarshal([]byte(body), &parsed))
	s.Equal("sip:"+s.e164+"@trunk.sip.example.test", parsed.Dial.Sip.URI)
	s.Equal("trunk-user", parsed.Dial.Sip.Username)
	s.Equal("trunk-pa$$<word>", parsed.Dial.Sip.Password)
	s.NotContains(s.logged.String(), "trunk-pa$$", "the password is never logged")
}

func (s *TelnyxHookSuite) TestAnUnsignedCallIsRefused() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")

	status, _, body := s.deliver(s.call(s.e164), false)

	s.Equal(http.StatusUnauthorized, status)
	s.NotContains(body, "trunk-password")
	s.NotContains(body, "signed")
}

func (s *TelnyxHookSuite) TestACallToANumberNobodyHoldsIsHungUp() {
	number := s.utils.number()
	status, contentType, body := s.deliver(s.call(number), true)

	s.Equal(http.StatusOK, status)
	s.Equal("application/xml", contentType)
	s.Contains(body, "<Response><Hangup/></Response>")
	s.True(s.loggedLine(masked(number), "unknown, released or not attached"))
	s.False(s.loggedLine(masked(number), "attach the number again"), "there is nothing to attach again")
}

func (s *TelnyxHookSuite) TestNoLogLineOfAHungUpCallHoldsTheNumber() {
	number := s.utils.number()
	form := s.call(number)
	form.Set("CallSid", "v3:ai1627-"+s.utils.uuid())

	status, _, body := s.deliver(form, true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Hangup/>")
	s.True(s.loggedLine("unknown, released or not attached", masked(number), "call_sid="+form.Get("CallSid")))
	s.NotContains(s.logged.String(), strings.TrimPrefix(number, "+"))
	s.NotContains(s.logged.String(), strings.TrimPrefix(form.Get("From"), "+"))
}

// masked is how the log names a +1 number: its country code and last 2 digits.
func masked(number string) string {
	return "+1•••" + number[len(number)-2:]
}

// Dev and hosted routers share one Telnyx account and so one signing key: a call for the
// other router's TeXML application is signed as well as one for this router's.
func (s *TelnyxHookSuite) TestACallOnAnotherTeXMLApplicationIsHungUp() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	form := s.call(s.e164)
	form.Set("ConnectionId", "9999999999")

	status, _, body := s.deliver(form, true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Response><Hangup/></Response>")
	s.NotContains(body, "trunk-password")
	s.True(s.loggedLine("another TeXML application", "9999999999"))
}

// With no application configured, a signed call that names none must not match "".
func (s *TelnyxHookSuite) TestWithoutAConfiguredTeXMLApplicationNoCallIsAnswered() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	configured := s.router.telnyxConnectionID
	s.router.telnyxConnectionID = ""
	defer func() { s.router.telnyxConnectionID = configured }()
	form := s.call(s.e164)
	form.Del("ConnectionId")

	status, _, body := s.deliver(form, true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Response><Hangup/></Response>")
	s.NotContains(body, "trunk-password")
	s.True(s.loggedLine("TELNYX_CONNECTION_ID is not set"))
}

func (s *TelnyxHookSuite) TestWithoutAKeyringACallSaysWhatToSet() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	sealed := s.router.phone
	s.router.phone = s.telephonySealedBy(nil, nil, slog.New(slog.NewTextHandler(s.logged, &slog.HandlerOptions{ReplaceAttr: store.RedactLogAttr})))
	defer func() { s.router.phone = sealed }()

	status, _, body := s.deliver(s.call(s.e164), true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Response><Hangup/></Response>")
	s.True(s.loggedLine(masked(s.e164), "no key to open trunk passwords", "set ROUTER_DEV_KEK (local), or ROUTER_AUTH_KEK_V1_WRAPPED with ROUTER_AUTH_KMS_KEY (hosted)"))
	s.False(s.loggedLine(masked(s.e164), "attached before its trunk was kept"), "the key is what is missing")
}

func (s *TelnyxHookSuite) TestANumberAttachedBeforeItsTrunkWasKeptIsHungUpAndSaysWhatToDo() {
	s.attach(s.e164, "", "", "")

	status, _, body := s.deliver(s.call(s.e164), true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Hangup/>")
	s.True(s.loggedLine(masked(s.e164), "attach the number again"), "the log says what to do about this number")
	// Defect: the line named no app, so nobody could tell whose number it was.
	s.Regexp(loggedOneLine("WARN", "hung up a telnyx call to a number attached before its trunk was kept: attach the number again",
		s.customerID()), s.thisTest())
}

// Defect (AI-3349): the access line of a call Telnyx signed naming no customer, as no
// credential names one, though its number says whose call it is; or an unsigned call naming
// the number's customer.
func (s *TelnyxHookSuite) TestTheAccessLineOfASignedCallNamesTheNumbersCustomer() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	served := func(parts ...string) bool {
		return s.loggedLine(append([]string{`msg="served a request"`, " path=" + telnyxCallHookPath + " "}, parts...)...)
	}

	unsigned, _, _ := s.deliver(s.call(s.e164), false)
	s.Require().Equal(http.StatusUnauthorized, unsigned)
	s.Require().Eventually(func() bool { return served(" status=401 ") }, settleFor, 10*time.Millisecond)
	s.True(served(" status=401 ", " error_code=unauthenticated "))
	s.False(served(" status=401 ", "app_id="), "a call nobody signed names no app")

	signed, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, signed, body)
	s.Require().Eventually(func() bool { return served(" status=200 ") }, settleFor, 10*time.Millisecond)
	s.True(served(" status=200 ", " app_id="+s.customerID()+" "))
}

// A copy of a signed call, Telnyx's own or a replay, gets no second Dial once the first was
// answered: the signature is good for five minutes, so the copy would get the password again.
func (s *TelnyxHookSuite) TestACallAnsweredOnceIsHungUpWithoutItsPasswordWhenSentAgain() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "replayed-password")
	form := s.call(s.e164)
	request := telnyxRinger{&s.RouterSuite, s.private}.signed(form)
	first := s.send(request())
	s.Require().Contains(first, "replayed-password")

	again := s.send(request())

	s.Contains(again, "<Response><Hangup/></Response>")
	s.NotContains(again, "replayed-password")
	s.NotContains(again, "trunk-user")
	s.True(s.loggedLine("hung up a telnyx call that was answered already", "call_sid="+form.Get("CallSid")))
	remembered, err := s.router.callSids.Do(context.Background(),
		s.router.callSids.B().Ttl().Key("phone:telnyx:call:"+form.Get("CallSid")).Build()).AsInt64()
	s.Require().NoError(err)
	s.InDelta(11*60, remembered, 30, "a copy is refused for 11 minutes, written out so a changed TTL cannot pass")
}

// Control: two different calls to one number are two calls, and each gets the dial plan.
func (s *TelnyxHookSuite) TestTwoDifferentCallsAreBothAnswered() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "shared-password")

	_, _, first := s.deliver(s.call(s.e164), true)
	_, _, second := s.deliver(s.call(s.e164), true)

	s.Contains(first, "shared-password")
	s.Contains(second, "shared-password")
}

// A Twilio call with the same id is another call, so it must not use up the Telnyx call's mark.
func (s *TelnyxHookSuite) TestACallIsMarkedApartFromATwilioCallWithTheSameId() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "own-password")
	form := s.call(s.e164)
	taken, err := s.router.callSids.Do(context.Background(),
		s.router.callSids.B().Set().Key("phone:twilio:call:"+form.Get("CallSid")).Value("1").Nx().Build()).ToString()
	s.Require().NoError(err)
	s.Require().Equal("OK", taken)

	_, _, body := s.deliver(form, true)

	s.Contains(body, "own-password")
}

// Telnyx sends a call again when its answer never reached it, and that copy is answered; the one
// after it is not.
func (s *TelnyxHookSuite) TestACallWhoseAnswerDidNotReachTelnyxIsAnsweredWhenSentAgain() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "retried-password")
	for name, lost := range map[string]func(cancel context.CancelFunc) *lostAnswer{
		"the answer could not be sent": func(context.CancelFunc) *lostAnswer {
			return &lostAnswer{ResponseRecorder: httptest.NewRecorder(), flush: errors.New("broken pipe")}
		},
		"Telnyx hung up while it was written": func(cancel context.CancelFunc) *lostAnswer {
			return &lostAnswer{ResponseRecorder: httptest.NewRecorder(), onWrite: cancel}
		},
	} {
		form := s.call(s.e164)
		request := telnyxRinger{&s.RouterSuite, s.private}.signed(form)
		ctx, cancel := context.WithCancel(context.Background())
		answer := lost(cancel)
		s.router.receiveTelnyxCall(answer, request().WithContext(ctx))
		cancel()
		s.Require().Contains(answer.Body.String(), "retried-password", name)

		retried := s.send(request())
		replayed := s.send(request())

		s.Contains(retried, "retried-password", name)
		s.Contains(replayed, "<Response><Hangup/></Response>", name)
		s.NotContains(replayed, "retried-password", name)
		s.True(s.loggedLine("level=WARN", "did not reach Telnyx; its retry is answered", "call_sid="+form.Get("CallSid")), name)
	}
}

// A Redis that fails to forget a lost answer leaves the call marked: its retry is hung up, and the
// failure says so.
func (s *TelnyxHookSuite) TestACallWhoseLostAnswerCannotBeForgottenIsHungUpWhenSentAgain() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "kept-password")
	marks, err := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{s.redisAddr}, DisableCache: true})
	s.Require().NoError(err)
	sids := s.router.callSids
	s.T().Cleanup(func() { s.router.callSids = sids })
	s.router.callSids = marks
	form := s.call(s.e164)
	request := telnyxRinger{&s.RouterSuite, s.private}.signed(form)
	answer := &lostAnswer{ResponseRecorder: httptest.NewRecorder(), flush: errors.New("broken pipe"), onFlush: marks.Close}

	s.router.receiveTelnyxCall(answer, request())
	s.router.callSids = sids
	retried := s.send(request())

	s.Require().Contains(answer.Body.String(), "kept-password")
	s.Contains(retried, "<Response><Hangup/></Response>")
	s.NotContains(retried, "kept-password")
	s.True(s.loggedLine("level=WARN", "could not forget a telnyx call", "call_sid="+form.Get("CallSid"), "error="))
}

// Without a place to mark a call answered, or with one that fails, no call is answered: each copy
// would get the password.
func (s *TelnyxHookSuite) TestWithoutAWorkingRedisNoCallIsAnswered() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "unmarked-password")
	closed, err := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{s.redisAddr}, DisableCache: true})
	s.Require().NoError(err)
	closed.Close()
	sids := s.router.callSids
	s.T().Cleanup(func() { s.router.callSids = sids })

	for logged, client := range map[string]rueidis.Client{
		"there is no Redis to answer each call once": nil,
		"could not mark it answered":                 closed,
	} {
		s.router.callSids = client

		status, _, body := s.deliver(s.call(s.e164), true)

		s.Equal(http.StatusOK, status, logged)
		s.Contains(body, "<Response><Hangup/></Response>", logged)
		s.NotContains(body, "unmarked-password", logged)
		s.True(s.loggedLine("level=WARN", "hung up a telnyx call", logged), logged)
	}
}

// A call is marked by its CallSid, so one without a CallSid that can be marked is not answered.
func (s *TelnyxHookSuite) TestACallWithNoCallSidOrOneTooLongIsHungUp() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	unique := s.utils.uuid()
	for name, sid := range map[string]string{
		"no CallSid": "",
		// 257 bytes, one past the 256 marked, written out so a changed limit cannot pass.
		"too long": "v3:" + unique + strings.Repeat("0", 254-len(unique)),
	} {
		form := s.call(s.e164)
		form.Set("CallSid", sid)

		status, _, body := s.deliver(form, true)

		s.Equal(http.StatusOK, status, name)
		s.Contains(body, "<Response><Hangup/></Response>", name)
		s.NotContains(body, "trunk-password", name)
		s.True(s.loggedLine("hung up a telnyx call that names no CallSid, or one too long to mark"), name)
	}

	longest := s.call(s.e164)
	longest.Set("CallSid", "v3:"+unique+strings.Repeat("0", 253-len(unique)))
	_, _, body := s.deliver(longest, true)
	s.Contains(body, "trunk-password", "a CallSid of 256 bytes is still answered")
}

// thisTest is what the current test logged, so a line another test logged for a number
// that masks the same way is not read as this test's.
func (s *TelnyxHookSuite) thisTest() string { return s.logged.String()[s.since:] }

// loggedLine reports whether one line of the log holds every part.
func (s *TelnyxHookSuite) loggedLine(parts ...string) bool {
	for _, line := range strings.Split(s.thisTest(), "\n") {
		found := true
		for _, part := range parts {
			found = found && strings.Contains(line, part)
		}
		if found {
			return true
		}
	}
	return false
}

func (s *TelnyxHookSuite) TestACallThatIsNotInboundIsHungUp() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	form := s.call(s.e164)
	form.Set("Direction", "outbound-api")

	status, _, body := s.deliver(form, true)

	s.Equal(http.StatusOK, status)
	s.Contains(body, "<Hangup/>")
	s.NotContains(body, "trunk-password")
}

func (s *TelnyxHookSuite) TestTheCallersNumberIsNotLogged() {
	s.deliver(s.call(s.utils.number()), true)

	s.NotContains(s.logged.String(), "+15550001111")
}

// A hook is not a customer. Credentials and a claimed tenant on a signed call are not
// read, so the call still reaches the number's own trunk and nobody is recorded under
// the app or joined to its organization.
func (s *TelnyxHookSuite) TestASignedCallCarryingCredentialsRecordsNoUserAndJoinsNoPolicy() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	userID := "user-" + s.utils.uuid()
	claimed := "claimed-" + s.utils.uuid()

	body := s.call(s.e164).Encode()
	request, err := http.NewRequest(http.MethodPost, s.server.URL+telnyxCallHookPath, strings.NewReader(body))
	s.Require().NoError(err)
	request.Header = s.serverClient.header.Clone()
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := ed25519.Sign(s.private, []byte(timestamp+"|"+body))
	request.Header.Set("Telnyx-Timestamp", timestamp)
	request.Header.Set("Telnyx-Signature-Ed25519", base64.StdEncoding.EncodeToString(signature))

	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	s.Require().NoError(err)

	s.Equal(http.StatusOK, response.StatusCode)
	s.Contains(string(answered), "sip:"+s.e164+"@trunk.sip.example.test")
	s.Contains(string(answered), "trunk-user")
	s.NotContains(string(answered), claimed)

	ctx := context.Background()
	recorded, err := s.store.GlobalDB().NewSelect().Model((*store.User)(nil)).
		Where("customer_id = ?", s.customerID()).
		Where("id = ?", userID).
		Count(ctx)
	s.Require().NoError(err)
	s.Zero(recorded)
}

func (s *TelnyxHookSuite) call(to string) url.Values {
	return telnyxRinger{&s.RouterSuite, s.private}.call(to)
}

func (s *TelnyxHookSuite) deliver(form url.Values, signed bool) (int, string, string) {
	return telnyxRinger{&s.RouterSuite, s.private}.deliver(form, signed)
}

// send posts the request and answers with the body that came back.
func (s *TelnyxHookSuite) send(request *http.Request) string {
	_, _, body := telnyxRinger{&s.RouterSuite, s.private}.do(request)
	return body
}

func (s *TelnyxHookSuite) attach(e164, uri, username, password string) {
	telnyxRinger{&s.RouterSuite, s.private}.attach(e164, uri, username, password)
}

// telnyxRinger is Telnyx calling the suite's router about a number on its TeXML application,
// signing what it posts with private.
type telnyxRinger struct {
	suite   *RouterSuite
	private ed25519.PrivateKey
}

// call is the form Telnyx posts when someone rings a number, as seen live on 2026-10-13.
func (l telnyxRinger) call(to string) url.Values {
	return url.Values{
		"AccountSid":       {"00000000-0000-4000-8000-000000000001"},
		"CallSid":          {"v3:call-" + l.suite.utils.uuid()},
		"CallSessionId":    {l.suite.utils.uuid()},
		"CallStatus":       {"in-progress"},
		"CallerId":         {"+15550001111"},
		"CallingPartyType": {"pstn"},
		"ConnectionId":     {"1234567890"},
		"Direction":        {"inbound"},
		"From":             {"+15550001111"},
		"To":               {to},
	}
}

// deliver posts the form as Telnyx does, signed or not, and answers with what came back.
func (l telnyxRinger) deliver(form url.Values, signed bool) (int, string, string) {
	body := form.Encode()
	request, err := http.NewRequest(http.MethodPost, l.suite.server.URL+"/v1/phone/hooks/telnyx", strings.NewReader(body))
	l.suite.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if signed {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		signature := ed25519.Sign(l.private, []byte(timestamp+"|"+body))
		request.Header.Set("Telnyx-Timestamp", timestamp)
		request.Header.Set("Telnyx-Signature-Ed25519", base64.StdEncoding.EncodeToString(signature))
	}
	return l.do(request)
}

// signed signs the form once, at the current time, and returns a function that builds a fresh
// request with that same body, timestamp and signature each time it is called: a copy of one
// signed call.
func (l telnyxRinger) signed(form url.Values) func() *http.Request {
	body := form.Encode()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(l.private, []byte(timestamp+"|"+body)))
	return func() *http.Request {
		request, err := http.NewRequest(http.MethodPost, l.suite.server.URL+telnyxCallHookPath, strings.NewReader(body))
		l.suite.Require().NoError(err)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set(telnyxsig.TimestampHeader, timestamp)
		request.Header.Set(telnyxsig.SignatureHeader, signature)
		return request
	}
}

// do sends the request and answers with what came back.
func (l telnyxRinger) do(request *http.Request) (int, string, string) {
	response, err := http.DefaultClient.Do(request)
	l.suite.Require().NoError(err)
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	l.suite.Require().NoError(err)
	return response.StatusCode, response.Header.Get("Content-Type"), string(answered)
}

// attach holds the number at Telnyx for the suite's app and attaches it on a trunk of its
// own, as attachOwnTrunk does.
func (l telnyxRinger) attach(e164, uri, username, password string) {
	attachOwnTrunk(l.suite, "telnyx", e164, uri, username, password)
}

// attachOwnTrunk holds the number at the vendor for the suite's app and attaches it on a trunk
// of its own, as the phone service does, its trunk password sealed under the service's key. An
// empty uri is a number attached before trunks were kept.
func attachOwnTrunk(s *RouterSuite, vendor, e164, uri, username, password string) {
	ctx := context.Background()
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: e164, Vendor: vendor, Country: "US", CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	attachment := store.NumberAttachment{TrunkID: "trunk-" + s.utils.uuid(), CallType: "default"}
	if uri == "" {
		s.Require().NoError(s.store.PhoneNumbers.Attach(ctx, s.customerID(), e164, attachment))
		return
	}
	sealer, err := auth.NewSealer(suiteTrunkKEK)
	s.Require().NoError(err)
	sealed, err := sealer.SealWithAAD(password, []byte("phone_numbers/"+s.customerID()+"/"+e164))
	s.Require().NoError(err)
	group := store.TrunkGroup{CustomerID: s.customerID(), Vendor: vendor}
	s.Require().NoError(s.store.StreamTrunks.InGroup(ctx, group, func(_ context.Context, tx *store.TrunkGroupTx) error {
		err := tx.UpsertTrunk(store.StreamTrunk{
			ID: attachment.TrunkID, BridgeURI: uri, BridgeUsername: username,
			BridgePasswordSealed: sealed, BridgePasswordKEKVersion: sealer.CurrentVersion(), Own: true,
		})
		if err != nil {
			return err
		}
		return tx.Attach(e164, attachment)
	}))
}

// TelnyxHookUnconfiguredSuite is a deployment with no Telnyx public key.
type TelnyxHookUnconfiguredSuite struct {
	RouterSuite
}

func TestTelnyxHookUnconfiguredSuite(t *testing.T) {
	runSuite(t, new(TelnyxHookUnconfiguredSuite))
}

func (s *TelnyxHookUnconfiguredSuite) TestWithoutAKeyNoCallIsAnswered() {
	request, err := http.NewRequest(http.MethodPost, s.server.URL+"/v1/phone/hooks/telnyx",
		strings.NewReader("Direction=inbound&To=%2B15125550100"))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)

	s.Equal(http.StatusBadRequest, response.StatusCode)
	s.Contains(string(body), `"code":"not_configured"`)
	s.Contains(string(body), "this deployment cannot receive Telnyx calls")
}
