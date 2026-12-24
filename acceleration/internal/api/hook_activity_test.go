//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// A hook carries no credential, so it names no client: each is counted as the API's.

// Defect: a hook Stream signed, which no credential names, left out of the activity record, or
// counted with no organization, so the app's organization shows no hooks in its digest.
func (s *AppHooksSuite) TestAHookTheGatewayVouchedForIsCountedUnderItsAppAndOrganization() {
	s.Require().NoError(s.store.Organizations.Ensure(context.Background(), s.app.organization.ID))
	s.Require().NoError(s.store.Apps.Upsert(context.Background(), &store.App{ID: s.customerID(), OrganizationID: s.app.organization.ID, Name: s.customerID()}))

	s.Require().Equal(http.StatusOK, s.fromApp(s.appPath(chat.MessageHookPath), s.message(s.config(s.customerID()))))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(0), row.refused)
	s.Equal(s.app.organization.ID, row.org)
}

// Defect: a hook counted before its signature was checked, so anyone posting to the path
// writes rows under whichever app it names. The good hook after it is the latest a bad one's
// row could have been written beside.
func (s *AppHooksSuite) TestAHookWithABadSignatureIsNotCounted() {
	s.Require().Equal(http.StatusUnauthorized, s.hook(s.appPath(chat.MessageHookPath),
		s.message(s.config(s.customerID())), "not the app's secret", s.apiKey))
	s.Require().Equal(http.StatusOK, s.fromApp(s.appPath(chat.MessageHookPath), s.message(s.config(s.customerID()))))

	s.Equal(int64(0), s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI).refused)
}

// Defect: a hook carried to the node with the worker counted by both nodes, each having
// checked its signature.
func (s *AppHooksSuite) TestAHookCarriedToAnotherNodeIsCountedOnce() {
	other := s.otherNodeDispatching(dispatch.NewPool())
	worker := s.serverClient.on(other).opens("/v1/dispatch")
	s.await(worker, "ready")

	s.Require().Equal(http.StatusOK, s.fromApp(s.appPath(chat.MessageHookPath), s.message(s.config(s.customerID()))))
	s.await(worker, "message")

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Never(func() bool { return s.counted(activity.AreaHooksIn, store.AuditSourceAPI).requests > 1 },
		10*suiteActivityInterval, suiteActivityInterval, "the carried hook was counted again")
}

// Defect: a call event from the customer's own app, which may name no number, left uncounted.
func (s *AppHooksSuite) TestACallHookTheGatewayVouchedForIsCounted() {
	s.Require().Equal(http.StatusOK, s.fromApp(s.appPath(phone.CallHookPath), `{"type": "call.created"}`))

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: a Stream Chat delivery to a customer's own app left uncounted.
func (s *ChatInboundAppSuite) TestADeliveryIsCountedUnderItsApp() {
	s.Require().Equal(http.StatusOK, s.delivers(&s.RouterSuite, s.message(s.appID(), s.config(s.customerID()), ""), s.current))

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: in deployment mode, where every hook is the deployment's own app's, a call to a
// customer's number counted under nobody.
func (s *CallHooksSuite) TestACallToAHeldNumberIsCountedUnderTheNumbersApp() {
	s.hold("default", s.callID)

	s.Require().Equal(http.StatusOK, s.arrive("default:"+s.callID))

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: a call Telnyx signed counted as a hook in general rather than as the app's phone
// work, or an unsigned one counted at all.
func (s *TelnyxHookSuite) TestASignedCallIsCountedAsItsNumbersPhoneWork() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")

	unsigned, _, _ := s.deliver(s.call(s.e164), false)
	s.Require().Equal(http.StatusUnauthorized, unsigned)
	signed, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, signed, body)

	s.Equal(int64(0), s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI).refused)
	s.Equal(int64(0), s.counted(activity.AreaHooksIn, store.AuditSourceAPI).requests)
}

// Defect: a message a channel's provider delivered, signed with the line's secret, left out of
// the app's phone and SMS work, or one signed with another secret counted.
func (s *ChannelsSuite) TestAMessageOnALineIsCountedAsItsAppsPhoneWork() {
	number := s.number()
	line := s.connect(number)
	s.agentOn(number, "")
	body := s.delivery(s.writer(), "msg-"+s.utils.uuid(), "what is open?")
	forged := http.Header{}
	forged.Set("X-Hub-Signature-256", "sha256=00")

	unsigned, _ := s.post(line.WebhookUrl, forged, body)
	s.Require().Equal(http.StatusUnauthorized, unsigned)
	s.Require().Equal(http.StatusAccepted, s.deliver(line, s.writer(), "msg-"+s.utils.uuid(), "what is open?"))

	// Connecting the line is the app's phone work from the API too.
	s.Require().Eventually(func() bool { return s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI).requests >= 2 },
		settleFor, 10*time.Millisecond, "the delivery was not counted")
	s.Never(func() bool { return s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI).requests > 2 },
		10*suiteActivityInterval, suiteActivityInterval, "the forged delivery was counted")
	s.Equal(int64(0), s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI).refused)
}

// Defect: a vendor's status post for a placed call, which carries only the call's token, left
// out of the app's phone work.
func (s *CallStatusSuite) TestAStatusPostIsCountedAsItsCallsPhoneWork() {
	s.useApp(s.data.createApp())
	token, _ := s.placed("twilio")

	s.Require().Equal(http.StatusNoContent, s.postForm(token, url.Values{"CallStatus": {"completed"}}))

	s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI)
}

// Defect: a vendor fetching a placed call's plan, which carries only the call's token, left out
// of the app's phone work.
func (s *CallStatusSuite) TestAPlanFetchIsCountedAsItsCallsPhoneWork() {
	s.useApp(s.data.createApp())
	token := s.utils.uuid()
	s.Require().NoError(s.store.CallBridges.Insert(context.Background(), &store.CallBridge{
		Token: token, CustomerID: s.customerID(), Vendor: "twilio", TrunkURI: "sip:trunk@trunk.sip.example.test",
		CallID: s.utils.uuid(), ExpiresAt: time.Now().Add(time.Minute),
	}))

	// Twilio takes its plan on the request that places the call, so it has none to fetch: the
	// fetch is still the app's, refused.
	s.Require().Equal(http.StatusConflict, s.unauthenticatedClient.do(http.MethodGet, "/v1/phone/answer/"+token, nil, nil))

	s.Equal(int64(1), s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI).refused)
}

// Defect: an event the customer's own provider app delivered, checked with that app's signing
// secret, left uncounted, or one signed with another secret counted.
func (s *EventForwardingSuite) TestAProviderAppsEventIsCountedUnderItsCustomer() {
	body := s.interaction(`{"type":"block_actions","team":{"id":"` + s.workspace + `"},"user":{"id":"U0000ALICE"},` +
		`"trigger_id":"synthetic.trigger","actions":[]}`)

	forged, _, _ := s.slack.DeliverInteraction(s.slackBotEventsURL(), "not the app's secret", body)
	s.Require().Equal(http.StatusUnauthorized, forged)
	signed, _, _ := s.slack.DeliverInteraction(s.slackBotEventsURL(), s.secret, body)
	s.Require().Equal(http.StatusOK, signed)

	s.Equal(int64(0), s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI).refused)
}

// Defect: a call Telnyx signed to a number of an app whose telephony is suspended, refused in a
// 200 plan, counted as answered or with no code.
func (s *TelnyxHookSuite) TestACallToASuspendedAppIsCountedRefused() {
	s.attach(s.e164, "sip:"+s.e164+"@trunk.sip.example.test", "trunk-user", "trunk-password")
	s.Require().NoError(s.store.TelephonySuspensions.Upsert(context.Background(), &store.TelephonySuspension{
		CustomerID: s.customerID(), Reason: "fraud", SuspendedBy: "ops@example.test",
	}))

	status, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, status)
	s.Require().Contains(body, "<Reject")

	row := s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(codeTelephonySuspended, row.code)
}

// Defect: a call Stream signed to a number of an app whose telephony is suspended, refused and
// ended but answered 200, counted as answered or with no code.
func (s *CallHooksSuite) TestACallToASuspendedAppIsCountedRefused() {
	s.hold("default", s.callID)
	s.Require().NoError(s.store.TelephonySuspensions.Upsert(context.Background(), &store.TelephonySuspension{
		CustomerID: s.customerID(), Reason: "fraud", SuspendedBy: "ops@example.test",
	}))

	s.Require().Equal(http.StatusOK, s.arrive("default:"+s.callID))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(codeTelephonySuspended, row.code)
}

// Defect: a call no worker could take, refused and ended but answered 200, counted as answered
// or with no code.
func (s *CallHooksSuite) TestACallNoWorkerCanTakeIsCountedRefused() {
	s.hold("default", s.callID)

	s.Require().Equal(http.StatusOK, s.arrive("default:"+s.callID))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(unavailable("").Code, row.code)
}

// Defect: a call to a number with an agent on a router that runs no sessions, refused and
// ended but answered 200, counted as answered or with no code.
func (s *CallHooksSuite) TestACallToANumberWithAnAgentOnARouterWithNoSessionsIsCountedRefused() {
	s.answerable()
	s.hold("agent", s.callID)
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(context.Background(), s.customerID(), s.e164, s.config("echo/local-model")))
	sessions := s.router.sessions
	s.router.sessions = nil
	defer func() { s.router.sessions = sessions }()

	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(errNoSessions.Code, row.code)
}

// Defect (AI-2906): a call to a number with no agent on a router that runs no dispatch, refused
// and ended but answered 200, counted as answered or with no code.
func (s *CallHooksSuite) TestACallToANumberWithNoAgentOnARouterWithNoDispatchIsCountedRefused() {
	s.hold("default", s.callID)
	pool := s.router.dispatch
	s.router.dispatch = nil
	defer func() { s.router.dispatch = pool }()

	s.Require().Equal(http.StatusOK, s.arrive("default:"+s.callID))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(codeNotConfigured, row.code)
}

// Defect: a call Telnyx signed that the router hangs up on for its own failure past finding the
// number's app, a trunk password it cannot open, counted as answered.
func (s *TelnyxHookSuite) TestACallWhoseTrunkPasswordCannotBeOpenedIsCountedRefused() {
	ctx := context.Background()
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: s.e164, Vendor: "telnyx", Country: "US", CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	attachment := store.NumberAttachment{TrunkID: "trunk-" + s.utils.uuid(), CallType: "default"}
	group := store.TrunkGroup{CustomerID: s.customerID(), Vendor: "telnyx"}
	s.Require().NoError(s.store.StreamTrunks.InGroup(ctx, group, func(_ context.Context, tx *store.TrunkGroupTx) error {
		err := tx.UpsertTrunk(store.StreamTrunk{
			ID: attachment.TrunkID, BridgeURI: "sip:" + s.e164 + "@trunk.sip.example.test", BridgeUsername: "trunk-user",
			// Bytes no key sealed, so no version of the suite's key opens them.
			BridgePasswordSealed: []byte("not sealed by any key"), BridgePasswordKEKVersion: 1, Own: true,
		})
		if err != nil {
			return err
		}
		return tx.Attach(s.e164, attachment)
	}))

	status, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, status)
	s.Require().Contains(body, "<Hangup/>")
	s.Require().True(s.loggedLine("could not find its trunk", "app_id="+s.customerID()))

	row := s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(internalError().Code, row.code)
}

// Defect: a call Telnyx signed that the router hangs up on because the number's stored trunk is
// not one TeXML can dial, counted as answered. Reading the trunk refuses a URI that is not SIP
// (phone.Bridge.WithNumber), so the call is hung up as one whose trunk was not found.
func (s *TelnyxHookSuite) TestACallWhoseTrunkCannotBeRenderedIsCountedRefused() {
	s.attach(s.e164, "trunk.sip.example.test", "trunk-user", "trunk-password")

	status, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, status)
	s.Require().Contains(body, "<Hangup/>")
	s.Require().True(s.loggedLine("could not find its trunk", "is not a sip uri"))

	row := s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(internalError().Code, row.code)
}

// Defect: a call Telnyx signed to a number attached before its trunk was kept counted under no
// app, though the number says whose it is, and the caller was hung up on.
func (s *TelnyxHookSuite) TestACallToANumberAttachedBeforeItsTrunkWasKeptIsCountedRefused() {
	s.attach(s.e164, "", "", "")

	status, _, body := s.deliver(s.call(s.e164), true)
	s.Require().Equal(http.StatusOK, status)
	s.Require().Contains(body, "<Hangup/>")

	row := s.countedOnce(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(internalError().Code, row.code)
}

// activityWritten waits until what the suite's activity record holds now is written: a row
// recorded after it is written in the same write, one transaction, or a later one.
func (s *RouterSuite) activityWritten() {
	marker := "written-" + rand.Text()
	s.activity.Record(activity.Request{AppID: s.customerID(), Area: marker, Client: store.AuditSourceAPI, At: time.Now()})
	s.Require().Eventually(func() bool { return s.counted(marker, store.AuditSourceAPI).requests == 1 },
		settleFor, 10*time.Millisecond, "the activity record was not written")
}

// hooksAfter delivers, and returns the app's hooks_in row before and after it.
func (s *RouterSuite) hooksAfter(deliver func()) (before, after counted) {
	s.activityWritten()
	before = s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
	deliver()
	s.activityWritten()
	return before, s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: an event the app's MCP server signed with the subscription's secret left out of the
// app's hooks, or one signed with another subscription's secret counted under the app.
func (s *ConnectionEventsSuite) TestASignedMCPEventIsCountedAsTheAppsHookAndAForgedOneIsNot() {
	connection := s.connection()
	binding := s.binding(connection, issueCreated)
	binding["events"] = append(binding["events"].([]map[string]any), map[string]any{"event": "issue.closed"})
	s.subscribed(binding)
	subs := s.atTheFake(connection)
	s.Require().Len(subs, 2)

	before, after := s.hooksAfter(func() {
		s.Require().Equal(http.StatusUnauthorized, s.provider.DeliverEvent(subs[0].URL, subs[1].Secret, subs[0].ID,
			"evt_"+s.utils.uuid(), subs[0].Name, map[string]any{}))
		s.Require().Equal(http.StatusAccepted, s.provider.DeliverEvent(subs[0].URL, subs[0].Secret, subs[0].ID,
			"evt_"+s.utils.uuid(), subs[0].Name, map[string]any{}))
	})

	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused, after.refused)
}

// Defect: a signed delivery the router then turned down left out of the app's hooks, so the
// digest shows none of the app's failing MCP events.
func (s *ConnectionEventsSuite) TestASignedMCPEventTheRouterTurnsDownIsCountedRefused() {
	connection := s.subscribed(s.binding(s.connection(), issueCreated))
	sub := s.atTheFake(connection)[0]

	before, after := s.hooksAfter(func() {
		s.Require().Equal(http.StatusBadRequest, s.provider.DeliverEvent(sub.URL, sub.Secret, sub.ID,
			"evt_"+s.utils.uuid(), "issue.closed", map[string]any{}))
	})

	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused+1, after.refused)
}

// Defect: a report the registrar signed about an app's campaign left out of the app's phone
// work, or one signed with another key counted.
func (s *DLCSuite) TestASignedReportOnACampaignIsCountedAsItsAppsPhoneWork() {
	_, campaign := s.pendingWithTheVendor()
	_, stranger, err := ed25519.GenerateKey(rand.Reader)
	s.Require().NoError(err)
	s.activityWritten()
	before := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)

	s.Require().Equal(http.StatusUnauthorized, s.report(`{"campaignId":"`+campaign+`"}`, stranger))
	s.Require().Equal(http.StatusNoContent, s.report(`{"campaignId":"`+campaign+`"}`, s.signing))
	s.activityWritten()

	after := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused, after.refused)
	s.Equal(int64(0), s.counted(activity.AreaHooksIn, store.AuditSourceAPI).requests, "a report is phone work")
}

// Defect: a signed delivery that is not JSON, answered 400, left out of the app's hooks.
func (s *ConnectionEventsSuite) TestASignedDeliveryThatIsNotJSONIsCountedRefused() {
	connection := s.subscribed(s.binding(s.connection(), issueCreated))
	sub := s.atTheFake(connection)[0]

	before, after := s.hooksAfter(func() {
		s.Require().Equal(http.StatusBadRequest, s.signedRaw(sub.URL, sub.Secret, sub.ID, []byte("not json")))
	})

	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused+1, after.refused)
}

// signedRaw posts body signed with secret, as the MCP server signs a delivery, and returns the
// status the router answered.
func (s *ConnectionEventsSuite) signedRaw(url, secret, subscriptionID string, body []byte) int {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	s.Require().NoError(err)
	id := "msg_" + s.utils.uuid()
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + stamp + "."))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("webhook-id", id)
	request.Header.Set("webhook-timestamp", stamp)
	request.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-MCP-Subscription-Id", subscriptionID)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	_ = response.Body.Close()
	return response.StatusCode
}

// Defect: a signed report on an app's campaign the router failed to act on (5xx) left out of
// the app's phone work, so the digest shows none of its failing 10DLC reports.
func (s *DLCSuite) TestASignedReportTheRouterFailsOnIsCountedRefused() {
	_, campaign := s.pendingWithTheVendor()
	s.registry.set(campaign, campaignRegistryFails)
	s.activityWritten()
	before := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)

	s.Require().GreaterOrEqual(s.report(`{"campaignId":"`+campaign+`"}`, s.signing), http.StatusInternalServerError)
	s.activityWritten()

	after := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused+1, after.refused)
}

// Defect: a call answered 200 whose agent config was then found gone, so nobody answered it,
// counted as answered only, as two requests, or as refused with no code.
func (s *CallHooksSuite) TestACallWhoseAgentIsGoneIsCountedAsOneRefusedRequest() {
	s.answerable()
	s.hold("agent", s.callID)
	config := s.config("echo/local-model")
	ctx := context.Background()
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(ctx, s.customerID(), s.e164, config))
	// A delete refuses a config a number answers with, so the row is marked deleted as a
	// router from before that refusal left it.
	_, err := s.store.GlobalDB().NewUpdate().Table("agent_configs").Set("deleted_at = now()").
		Where("id = ?", config).Exec(ctx)
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))

	s.Equal(errUnknownConfig.Code, s.refusedAfterTheAnswer().code)
}

// Defect: a call answered 200 whose agent then could not open its session counted as answered
// only, as two requests, or as refused with no code.
func (s *CallHooksSuite) TestACallWhoseAgentCannotOpenASessionIsCountedAsOneRefusedRequest() {
	// The suite's own call name is no session id, so the agent's session fails to open.
	s.hold("agent", s.callID)
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(context.Background(), s.customerID(), s.e164, s.config("echo/local-model")))

	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))

	s.Equal(invalidRequest("").Code, s.refusedAfterTheAnswer().code)
}

// unreadMoney is the money of an organization whose spend could not be read, as when the
// database did not answer.
type unreadMoney struct{}

func (unreadMoney) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{}, errors.New("spend: connection refused")
}

func (unreadMoney) Attribute(context.Context, string) (routing.Admission, error) {
	return routing.Admission{}, errors.New("spend: connection refused")
}

// Defect: a call the money gate refused for a failure of our own, which is no refusal about
// money, counted as refused with no code.
func (s *CallHooksSuite) TestACallTheMoneyGateFailsOnIsCountedAsAnInternalError() {
	s.hold("default", s.callID)
	original := *s.gate
	*s.gate = *dlc.NewGate(s.store, s.live.Redis(), s.sandbox, nil).Charging(unreadMoney{})
	defer func() { *s.gate = original }()

	s.Require().Equal(http.StatusOK, s.arrive("default:"+s.callID))

	row := s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
	s.Equal(internalError().Code, row.code)
}

// refusedAfterTheAnswer waits for the refusal answerWithAgent counts after the hook was answered,
// and returns the app's hooks row, which holds the one hook, refused.
func (s *CallHooksSuite) refusedAfterTheAnswer() counted {
	s.Require().Eventually(func() bool {
		row := s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
		return row.refused >= 1
	}, settleFor, 10*time.Millisecond, "the refusal after the answer was not counted")
	s.activityWritten()
	row := s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(1), row.requests, "the refusal after the answer counted as another request")
	s.Equal(int64(1), row.refused)
	return row
}

// Defect: a report the registrar signed about an app's brand left out of the app's phone work,
// or one signed with another key counted.
func (s *DLCSuite) TestASignedReportOnABrandIsCountedAsItsAppsPhoneWork() {
	s.completeProfile()
	brand := "brand-" + rand.Text()
	s.Require().NoError(s.store.BusinessProfiles.SetBrand(context.Background(), s.customerID(), brand, "VERIFIED"))
	_, stranger, err := ed25519.GenerateKey(rand.Reader)
	s.Require().NoError(err)
	s.activityWritten()
	before := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)

	s.Require().Equal(http.StatusUnauthorized, s.report(`{"brandId":"`+brand+`"}`, stranger))
	s.Require().Equal(http.StatusNoContent, s.report(`{"brandId":"`+brand+`"}`, s.signing))
	s.activityWritten()

	after := s.counted(activity.AreaPhoneSMS, store.AuditSourceAPI)
	s.Equal(before.requests+1, after.requests)
	s.Equal(before.refused, after.refused)
}

// Defect: in deployment mode, where every message hook is the deployment's own app's, a message
// to the config its channel names counted under nobody.
func (s *MessageHooksSuite) TestAMessageToTheConfigItsChannelNamesIsCountedUnderTheConfigsApp() {
	worker := s.workerOf(s.customerID())

	s.Require().Equal(http.StatusOK, s.wrote(s.namesConfig()))
	s.handed(worker)

	s.Equal(int64(0), s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI).refused)
}

// Defect: in deployment mode, a message the session running on its channel answers counted
// under nobody.
func (s *MessageHooksSuite) TestAMessageToARunningSessionIsCountedUnderTheSessionsApp() {
	s.running("vision/vision-model")
	asked := len(s.vision.requests())

	s.Require().Equal(http.StatusOK, s.sentWithPhotos("", "is this fan broken?"))
	s.askedOf(s.vision, asked)

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: in deployment mode, a message in a channel linked to an external thread counted under
// nobody.
func (s *MessageHooksSuite) TestAMessageInALinkedThreadIsCountedUnderTheThreadsApp() {
	s.channelID = conversation.ThreadChannelPrefix + s.utils.uuid()
	_, err := s.store.ChannelThreads.Link(context.Background(), &store.ChannelThread{
		ChannelID: s.channelID, CustomerID: s.customerID(), ConnectorID: "slack", ProviderUnitID: "T1",
		ThreadKey: "C1:" + s.utils.uuid(), ConnectionID: "connection-" + s.utils.uuid(), ThreadParts: map[string]string{},
	})
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.wrote(""))

	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
}

// Defect: in per-app deployment mode, where a hook signed with the deployment's own secret is
// its app's customer's, a message in a thread written before rows named an app, which that hook
// owns, counted under the thread's customer instead.
func (s *MessageHooksSuite) TestAPerAppDeploymentHookInAnotherCustomersThreadKeepsItsAppsCustomer() {
	customer := streamapp.CustomerOf(suiteStreamApp)
	s.setApps(customer, func(apps *suiteApps) { apps.perApp = true })
	s.T().Cleanup(func() { s.setApps(customer, func(apps *suiteApps) { apps.perApp = false }) })
	s.channelID = conversation.ThreadChannelPrefix + s.utils.uuid()
	_, err := s.store.ChannelThreads.Link(context.Background(), &store.ChannelThread{
		ChannelID: s.channelID, CustomerID: s.customerID(), ConnectorID: "slack", ProviderUnitID: "T1",
		ThreadKey: "C1:" + s.utils.uuid(), ConnectionID: "connection-" + s.utils.uuid(), ThreadParts: map[string]string{},
	})
	s.Require().NoError(err)
	s.Require().NotEqual(customer, s.customerID())
	ctx, note := activity.WithNote(context.Background())
	origin := hookOrigin{app: suiteStreamApp, deployment: true}
	s.router.noteHook(ctx, origin)
	s.Require().Equal(customer, note.AppID)

	s.router.routeArrivingMessage(ctx, origin, messageEvent{ChannelType: chatlog.ChannelType, ChannelID: s.channelID})

	s.Equal(customer, note.AppID)
}

// Defect: a second delivery of a call its agent is answering counted as refused.
func (s *CallHooksSuite) TestACallDeliveredTwiceCountsNoRefusal() {
	s.answerable()
	s.hold("agent", s.callID)
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(context.Background(), s.customerID(), s.e164, s.config("echo/local-model")))
	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))
	s.answered()

	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))

	call := s.callID
	s.Never(func() bool { return s.refusedCall(call) }, dropped, 10*time.Millisecond)
	s.activityWritten()
	row := s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(2), row.requests)
	s.Equal(int64(0), row.refused, "a delivery of a call its agent answers counted refused")
}

// Defect: a delivery that could not open a session while the first delivery's agent was on the
// call counted as refused.
func (s *CallHooksSuite) TestADeliveryThatFailsBesideALiveAgentCountsNoRefusal() {
	s.answerable()
	s.hold("agent", s.callID)
	ctx := context.Background()
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(ctx, s.customerID(), s.e164, s.config("echo/local-model")))
	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))
	s.answered()
	// The number now answers with a config whose harness opens no session.
	broken := s.config("echo/local-model")
	_, err := s.store.GlobalDB().NewUpdate().Table("agent_configs").Set("harness = 'none-such'").
		Where("id = ?", broken).Exec(ctx)
	s.Require().NoError(err)
	s.Require().NoError(s.store.PhoneNumbers.SetAgent(ctx, s.customerID(), s.e164, broken))

	s.Require().Equal(http.StatusOK, s.arriveRingingNumberOn("agent"))

	call := s.callID
	s.Never(func() bool { return s.refusedCall(call) }, dropped, 10*time.Millisecond)
	s.activityWritten()
	row := s.counted(activity.AreaHooksIn, store.AuditSourceAPI)
	s.Equal(int64(2), row.requests)
	s.Equal(int64(0), row.refused, "a delivery beside a live agent counted refused")
}

// queuesMessages has the router queue message hooks, as it does when it runs the async worker,
// and answer each one before the hook is answered.
func (s *RouterSuite) queuesMessages() *taskstest.Runner {
	runner := taskstest.New(s.T())
	chatinboundtasks.Register(runner.Registry(), chatinboundtasks.Deps{Dispatcher: s.router})
	original := s.router.tasks
	s.router.setTasks(tasks.NewManager(runner))
	s.T().Cleanup(func() { s.router.tasks = original })
	return runner
}

// countedOnceInAll is countedOnce once everything the suite's record held is written, so a second
// count written late is seen too.
func (s *RouterSuite) countedOnceInAll() {
	s.countedOnce(activity.AreaHooksIn, store.AuditSourceAPI)
	s.activityWritten()
	s.Equal(int64(1), s.counted(activity.AreaHooksIn, store.AuditSourceAPI).requests)
}

// writesQueued delivers a message.new for the suite's channel that the router queues and answers.
// Its message has an id of its own, since a queued message is answered once by its id.
func (s *MessageHooksSuite) writesQueued(custom string) {
	runner := s.queuesMessages()
	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", s.writingOwnID(custom)))
	s.Require().Len(runner.RawRecords(), 1, "the message was not queued")
}

// writingOwnID is writing with a message id of the test's own.
func (s *MessageHooksSuite) writingOwnID(custom string) string {
	return strings.Replace(s.writing(custom), `"message-1"`, `"message-`+s.utils.uuid()+`"`, 1)
}

// Defect: in deployment mode, a queued message counted under nobody, since the worker that finds
// its customer runs after the hook's request is counted.
func (s *MessageHooksSuite) TestAQueuedMessageInALinkedThreadIsCountedUnderTheThreadsApp() {
	s.channelID = conversation.ThreadChannelPrefix + s.utils.uuid()
	_, err := s.store.ChannelThreads.Link(context.Background(), &store.ChannelThread{
		ChannelID: s.channelID, CustomerID: s.customerID(), ConnectorID: "slack", ProviderUnitID: "T1",
		ThreadKey: "C1:" + s.utils.uuid(), ConnectionID: "connection-" + s.utils.uuid(), ThreadParts: map[string]string{},
	})
	s.Require().NoError(err)

	s.writesQueued("")

	s.countedOnceInAll()
}

// Defect: a queued message counted each time its worker tries it, the tries that nothing took
// included.
func (s *MessageHooksSuite) TestAQueuedMessageTriedAgainIsCountedOnceWhenItIsTaken() {
	body := s.writingOwnID(s.namesConfig())
	task := chatinboundtasks.DispatchMessage{
		StreamAppPK: suiteStreamApp, MessageID: "message-" + s.utils.uuid(), Deployment: true, Body: []byte(body),
	}
	// No worker waits yet, so nothing takes the message.
	s.Require().ErrorIs(s.router.AnswerAsyncChatInbound(context.Background(), task), errChatInboundUnsettled)
	s.activityWritten()
	s.Require().Equal(int64(0), s.counted(activity.AreaHooksIn, store.AuditSourceAPI).requests)
	worker := s.workerOf(s.customerID())

	s.Require().NoError(s.router.AnswerAsyncChatInbound(context.Background(), task))
	s.handed(worker)

	s.countedOnceInAll()
}

// Defect: a queued message handed to the node with the customer's worker counted by both nodes,
// or by neither.
func (s *MessageHooksSuite) TestAQueuedMessageHandedToAnotherNodesWorkerIsCountedOnce() {
	worker := s.serverClient.on(s.otherNodeDispatching(dispatch.NewPool())).opens("/v1/dispatch")
	s.await(worker, "ready")

	s.writesQueued(s.namesConfig())
	s.await(worker, "message")

	s.countedOnceInAll()
}

// runsOnAnotherNode opens a session of the app on the suite's channel on another node.
func (s *MessageHooksSuite) runsOnAnotherNode() {
	model := "vision/vision-model"
	s.serverClient.on(s.otherNode()).createSession(CreateSessionRequest{
		AgentId: &s.channelID, Llm: &model, Incognito: pointerTo(true),
	})
	s.Require().Eventually(func() bool {
		nodes, err := s.router.directory.NodesByAgent(context.Background(), s.channelID, func(string, int64) bool { return true })
		return err == nil && nodes[s.customerID()] != ""
	}, settleFor, 10*time.Millisecond, "the directory never said which node runs the session")
}

// Defect: a queued message handed to the node running its session counted under nobody, in a
// channel only one customer's session runs on.
func (s *MessageHooksSuite) TestAQueuedMessageToASessionOnAnotherNodeIsCountedOnce() {
	s.runsOnAnotherNode()
	asked := len(s.vision.requests())

	s.writesQueued("")
	s.askedOf(s.vision, asked)

	s.countedOnceInAll()
}

// Defect: a queued message handed to the node running its session counted under nobody, in a
// channel that names its customer.
func (s *MessageHooksSuite) TestAQueuedMessageToTheSessionOfTheCustomerItsChannelNamesOnAnotherNodeIsCountedOnce() {
	s.runsOnAnotherNode()
	asked := len(s.vision.requests())

	s.writesQueued(s.ownedBy(s.customerID()))
	s.askedOf(s.vision, asked)

	s.countedOnceInAll()
}

// Defect: a queued message handed to the node running its session counted under nobody, in a
// channel whose customer the store names.
func (s *MessageHooksSuite) TestAQueuedMessageToTheSessionOfTheCustomerItsCallsAreOnAnotherNodeIsCountedOnce() {
	s.ran(s.holds())
	s.runsOnAnotherNode()
	asked := len(s.vision.requests())

	s.writesQueued("")
	s.askedOf(s.vision, asked)

	s.countedOnceInAll()
}

// Defect: a message hook that is not queued, carried to the node running its session, counted
// under nobody or by both nodes.
func (s *MessageHooksSuite) TestAMessageToASessionOnAnotherNodeIsCountedOnce() {
	s.runsOnAnotherNode()
	asked := len(s.vision.requests())

	s.Require().Equal(http.StatusOK, s.wrote(""))
	s.askedOf(s.vision, asked)

	s.countedOnceInAll()
}

// Defect: a message counted under the customer its channel names, who runs no session there.
func (s *MessageHooksSuite) TestAMessageIsNotCountedUnderACustomerItsChannelOnlyNames() {
	named := s.customerID()
	s.useApp(s.data.createApp())
	s.runsOnAnotherNode()
	ctx, note := activity.WithNote(context.Background())
	origin := hookOrigin{app: suiteStreamApp, deployment: true, handOver: func(context.Context, string) (*node.ForwardResponse, error) {
		return nil, errors.New("handed over")
	}}

	s.router.routeArrivingMessage(ctx, origin, messageEvent{ChannelType: chatlog.ChannelType, ChannelID: s.channelID,
		ChannelCustom: map[string]any{conversation.CustomerField: named}})

	s.Empty(note.AppID)
}

// Defect: a queued message from a customer's own app counted when it arrives and again when its
// worker answers it.
func (s *AppHooksSuite) TestAQueuedMessageFromACustomersOwnAppIsCountedOnce() {
	worker, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	defer release()
	runner := s.queuesMessages()

	s.Require().Equal(http.StatusOK, s.fromApp(s.appPath(chat.MessageHookPath), s.message(s.config(s.customerID()))))
	s.Require().Len(runner.RawRecords(), 1, "the message was not queued")
	s.True(s.reaches(worker.Messages()))

	s.countedOnceInAll()
}
