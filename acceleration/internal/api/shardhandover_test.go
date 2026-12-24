//go:build integration

package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// nowhere is a shard no node of the suite is in.
const nowhere = "nowhere"

// ShardHandoverSuite covers hooks handed to the shard nearest the person they are for: the
// suite's node is in shard here, the other node in shard there, and each has a worker of the
// test's app waiting, so the worker a hook reaches says which node did its work.
type ShardHandoverSuite struct {
	RouterSuite

	other        *httptest.Server
	otherWorkers *dispatch.Pool
	// here and there are the workers waiting on the suite's node and on the other node.
	here, there *dispatch.Worker
	// releaseHere and releaseThere let go of here and there.
	releaseHere, releaseThere func()
	logged                    *lockedLog
}

func TestShardHandoverSuite(t *testing.T) {
	runSuite(t, new(ShardHandoverSuite))
}

func (s *ShardHandoverSuite) SetupSuite() {
	s.shard, s.otherShard = "here", "there"
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.shardRouting = shardmap.Map{
		Countries: map[string]string{"DE": "there", "US": "here", "JP": nowhere},
		Regions:   map[string]string{"eu": "there"},
	}
	s.RouterSuite.SetupSuite()
	s.otherWorkers = dispatch.NewPool()
	s.other = s.otherNodeDispatching(s.otherWorkers)
}

func (s *ShardHandoverSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.here, s.releaseHere = s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(s.releaseHere)
	s.there, s.releaseThere = s.otherWorkers.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(s.releaseThere)
}

// numberIn gives the test's app a number of country attached to a call, and returns the
// call's Stream hook and the call's id.
func (s *ShardHandoverSuite) numberIn(country string) (string, string) {
	ctx := context.Background()
	e164 := s.utils.number()
	callID := "phone-" + e164
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: e164, Vendor: "telnyx", Country: country, CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	s.Require().NoError(s.store.PhoneNumbers.Attach(ctx, s.customerID(), e164,
		store.NumberAttachment{TrunkID: "trunk-" + s.utils.uuid(), CallType: "default", CallID: callID}))
	return arrivingCall("default:" + callID), callID
}

// channelTo is a channel written to an agent of region, and the hook for a message sam writes
// there.
func (s *ShardHandoverSuite) channelTo(region string) (string, string) {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: "text", Region: region}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	channel := "chat-" + s.utils.uuid()
	return channel, arrivingMessage(channel, config)
}

// samServedBy has the shard given be the one that last served sam, who writes every message.
func (s *ShardHandoverSuite) samServedBy(shard string) {
	ctx := context.Background()
	s.Require().NoError(s.store.Users.Seen(ctx, s.customerID(), "sam", store.UserKindAuthenticated))
	s.Require().NoError(s.store.Users.Served(ctx, s.customerID(), "sam", shard))
}

// reaches waits for a call to arrive at worker.
func (s *ShardHandoverSuite) reaches(worker *dispatch.Worker, where string) dispatch.Call {
	select {
	case call := <-worker.Calls():
		return call
	case <-time.After(settleFor):
		s.FailNow("the call never reached the worker " + where)
		return dispatch.Call{}
	}
}

// messaged waits for a message to arrive at worker.
func (s *ShardHandoverSuite) messaged(worker *dispatch.Worker, where string) dispatch.Message {
	select {
	case message := <-worker.Messages():
		return message
	case <-time.After(settleFor):
		s.FailNow("the message never reached the worker " + where)
		return dispatch.Message{}
	}
}

// idle checks that nothing reaches worker.
func (s *ShardHandoverSuite) idle(worker *dispatch.Worker, complaint string) {
	select {
	case call := <-worker.Calls():
		s.Failf(complaint, "it was handed call %s", call.CallID)
	case message := <-worker.Messages():
		s.Failf(complaint, "it was handed a message in %s", message.ChannelID)
	case <-time.After(dropped):
	}
}

// A router does not reach the nodes of another shard, so the call is answered where it landed,
// though a node of the number's shard is up, and counted.
func (s *ShardHandoverSuite) TestACallToANumberInACountryOfAnotherShardIsAnsweredHereAndCounted() {
	before := testutil.ToFloat64(shardFallbacks.WithLabelValues("there", shardWorkCall))
	hook, callID := s.numberIn("DE")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/phone/hooks/stream", hook))

	s.reaches(s.here, "where it landed")
	s.idle(s.there, "the call was handed to another shard")
	// Other suites running beside this one count calls for shard there too.
	s.GreaterOrEqual(testutil.ToFloat64(shardFallbacks.WithLabelValues("there", shardWorkCall)), before+1)
	var legs []store.CallLeg
	s.Require().NoError(s.store.ShardDB().NewSelect().Model(&legs).Where("call_id = ?", callID).Scan(context.Background()))
	s.Require().Len(legs, 1, "the caller's minutes are billed once, by the node answering")
	s.Equal("DE", legs[0].Country)
}

func (s *ShardHandoverSuite) TestACallToANumberOfThisShardsCountryIsAnsweredHere() {
	hook, _ := s.numberIn("US")
	s.Require().Equal(http.StatusOK, s.signedly("/v1/phone/hooks/stream", hook))

	s.reaches(s.here, "where it landed")
	s.idle(s.there, "a call of this shard was handed to another")
}

// A shard with no node up is never waited for: the caller is on the line.
func (s *ShardHandoverSuite) TestACallForAShardWithNoNodeUpIsAnsweredHereAndCounted() {
	before := testutil.ToFloat64(shardFallbacks.WithLabelValues(nowhere, shardWorkCall))

	hook, _ := s.numberIn("JP")
	s.Require().Equal(http.StatusOK, s.signedly("/v1/phone/hooks/stream", hook))

	s.reaches(s.here, "where it landed")
	s.Equal(before+1, testutil.ToFloat64(shardFallbacks.WithLabelValues(nowhere, shardWorkCall)))
}

// A request a peer handed over stays where it was handed, even to a node that would send it
// to another shard: two routers disagreeing on where it belongs would pass it back and forth.
func (s *ShardHandoverSuite) TestACallHandedToThisShardIsNeverHandedToAnother() {
	body, _ := s.numberIn("DE")
	request, err := http.NewRequest(http.MethodPost, "/v1/phone/hooks/stream", strings.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(signatureHeader, sign(body, suiteStreamSecret))
	credential, _ := s.sealer.Derive(node.CredentialPurpose)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	answer, err := node.NewForwarder(nil, credential).Ask(node.ToShard(ctx, "here"),
		s.server.Listener.Addr().String(), request, []byte(body))

	s.Require().NoError(err)
	s.Equal(int32(http.StatusOK), answer.GetStatus(), "body: %s", answer.GetBody())
	s.reaches(s.here, "it was handed to")
	s.idle(s.there, "a request handed to one shard was handed on to another")
}

func (s *ShardHandoverSuite) TestAMessageFromAUserLastServedByAnotherShardIsAnsweredHere() {
	channel, hook := s.channelTo("us")
	s.samServedBy("there")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", hook))

	s.Equal(channel, s.messaged(s.here, "where it landed").ChannelID)
	s.idle(s.there, "the message was handed to another shard")
}

// Placed in another shard, every message from such a user is done here: that is logged as a
// warning at most once a minute, not as an error per message.
func (s *ShardHandoverSuite) TestMessagesDoneHereForAnotherShardAreLoggedOnceAMinute() {
	s.samServedBy("there")
	s.router.shardLogs = quota.Throttle{}
	from := len(s.logged.String())

	for range 2 {
		channel, hook := s.channelTo("us")
		s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", hook))
		s.Equal(channel, s.messaged(s.here, "where it landed").ChannelID)
	}

	s.onceAsAWarning(s.logged.String()[from:], "no node of the shard work is meant for could take it; doing it here")
}

// onceAsAWarning checks that written holds the line message once, as a warning.
func (s *RouterSuite) onceAsAWarning(written, message string) {
	var lines []string
	for line := range strings.Lines(written) {
		if strings.Contains(line, `msg="`+message+`"`) {
			lines = append(lines, line)
		}
	}
	if s.Len(lines, 1, "not logged once: %v", lines) {
		s.Contains(lines[0], "level=WARN")
	}
}

func (s *ShardHandoverSuite) TestAMessageFromAUserNoShardServedYetIsAnsweredHere() {
	channel, hook := s.channelTo("us")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", hook))

	s.Equal(channel, s.messaged(s.here, "where it landed").ChannelID)
	s.idle(s.there, "a message from a user no shard served was handed over")
}

// An agent of another region that keeps no strict policy is answered where its message landed.
func (s *ShardHandoverSuite) TestAMessageToAnAgentOfAnotherRegionIsAnsweredHere() {
	channel, hook := s.channelTo("eu")
	s.samServedBy("here")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", hook))

	s.Equal(channel, s.messaged(s.here, "where it landed").ChannelID)
	s.idle(s.there, "a message was handed to another shard")
}

// A conversation a session in another region answers in is not answered here: a router cannot
// reach that session's node, and an agent here would be a second one writing in the conversation.
func (s *ShardHandoverSuite) TestAMessageInAConversationRunningInAnotherRegionIsNotAnsweredHere() {
	channel, hook := s.channelTo("us")
	s.nodeDirectory(s.other, "there", slog.New(slog.DiscardHandler)).
		Hold(s.T().Context(), s.customerID(), 0, s.utils.uuid(), channel, "")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", hook))

	s.idle(s.here, "a message in a conversation running in another region was answered here")
	s.idle(s.there, "a message was handed to another shard")
}

// A conversation already running stays on its node: moving it would leave two agents answering.
func (s *ShardHandoverSuite) TestAMessageInAConversationRunningHereStaysHere() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "en-low-latency"}, Dispatch: store.AgentDispatch{Text: true}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	channel := "chat-" + s.utils.uuid()
	opened := s.serverClient.createSession(CreateSessionRequest{AgentId: &channel, Agent: &config.Name, Incognito: pointerTo(true)})
	s.samServedBy("there")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", arrivingMessage(channel, config)))

	s.Equal(opened.Id, s.messaged(s.here, "running the conversation").SessionID)
	s.idle(s.there, "a message in a running conversation was handed to the user's shard")
}

func (s *ShardHandoverSuite) TestTheShardServingAUsersOwnClientIsKept() {
	user := s.data.createUser()
	s.Require().Less(user.on(s.other).do(http.MethodGet, "/v1/agents/configs", nil, nil), http.StatusInternalServerError)

	s.Equal("there", s.shardOf(user))

	s.Require().Less(user.do(http.MethodGet, "/v1/agents/configs", nil, nil), http.StatusInternalServerError)

	s.Equal("here", s.shardOf(user))
}

// A backend's request says nothing of where its user is.
func (s *ShardHandoverSuite) TestABackendActingForAUserKeepsNoShardForThem() {
	user := s.data.createUser()
	s.Require().Less(user.do(http.MethodGet, "/v1/agents/configs", nil, nil), http.StatusInternalServerError)

	s.Require().Less(s.serverClient.actingFor(user).on(s.other).do(http.MethodGet, "/v1/agents/configs", nil, nil),
		http.StatusInternalServerError)

	s.Equal("here", s.shardOf(user))
}

// shardOf is the shard kept for user.
func (s *ShardHandoverSuite) shardOf(user *testClient) string {
	shard, err := s.store.Users.Shard(context.Background(), s.customerID(), user.userID)
	s.Require().NoError(err)
	return shard
}

// ShardHandoverAppSuite is ShardHandoverSuite in app mode, the one where Stream's deliveries
// are recorded so a delivery made again is not answered twice.
type ShardHandoverAppSuite struct {
	RouterSuite

	here, there *dispatch.Worker
	// other is the node the suite hands calls to, in shard there.
	other  *httptest.Server
	apiKey string
}

func TestShardHandoverAppSuite(t *testing.T) {
	runSuite(t, new(ShardHandoverAppSuite))
}

func (s *ShardHandoverAppSuite) SetupSuite() {
	s.appMode = true
	s.shard, s.otherShard = "here", "there"
	s.shardRouting = shardmap.Map{Countries: map[string]string{"DE": "there"}}
	s.RouterSuite.SetupSuite()
	workers := dispatch.NewPool()
	s.other = s.otherNodeDispatching(workers)
	var release func()
	s.useApp(s.numberedApp(streamAppID()))
	s.here, release = s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	s.there, release = workers.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	s.apiKey = "own-key-" + s.utils.uuid()
	s.answerAs(s.apiKey, s.appID())
	s.forwarded(s.apiKey)
}

// rings delivers a call.session_started from the app for a call on its DE number.
func (s *ShardHandoverAppSuite) rings(body string) {
	request := s.request("/v1/phone/hooks/stream/"+strconv.FormatInt(s.appID(), 10), body, sign(body, ownAppSecret))
	vouched(request, s.appID(), s.apiKey)
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Require().Equal(http.StatusOK, response.StatusCode)
}

// ringsOnADENumber is the call.session_started of a new call on a DE number of the suite's app.
func (s *ShardHandoverAppSuite) ringsOnADENumber() string {
	ctx := context.Background()
	e164, call := s.utils.number(), "line-"+s.utils.uuid()
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: e164, Vendor: "telnyx", Country: "DE", CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	s.Require().NoError(s.store.PhoneNumbers.Attach(ctx, s.customerID(), e164, store.NumberAttachment{
		TrunkID: "trunk-" + s.utils.uuid(), StreamAppPK: s.appID(), CallType: "default", CallID: call,
	}))
	return fmt.Sprintf(`{"type": "call.session_started", "call_cid": "default:%s", "session_id": %q,
  "created_at": %q, "call": {"id": %q, "type": "default", "custom": {}}}`,
		call, "session-"+s.utils.uuid(), time.Now().UTC().Format(time.RFC3339Nano), call)
}

// handedOver is what node at answers a vouched call hook with no Stream signature, handed to it
// as the node that got the hook first hands it, with the hook token it came with.
func (s *ShardHandoverAppSuite) handedOver(body string, at *httptest.Server) *node.ForwardResponse {
	request := s.request("/v1/phone/hooks/stream/"+strconv.FormatInt(s.appID(), 10), body, "")
	vouched(request, s.appID(), s.apiKey)
	credential, _ := s.sealer.Derive(node.CredentialPurpose)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	answer, err := node.NewForwarder(nil, credential).Ask(node.ToShard(ctx, "there"), at.Listener.Addr().String(), request, []byte(body))
	s.Require().NoError(err)
	return answer
}

// A call answered where it landed, though its number's shard has a node up, has its delivery
// recorded, so Stream delivering it again is not answered a second time.
func (s *ShardHandoverAppSuite) TestACallDeliveredAgainIsAnsweredOnce() {
	body := s.ringsOnADENumber()

	s.rings(body)
	select {
	case <-s.here.Calls():
	case <-time.After(settleFor):
		s.FailNow("the call never reached the worker where it landed")
	}
	s.rings(body)

	select {
	case again := <-s.here.Calls():
		s.Failf("the same delivery was answered twice", "call %s", again.CallID)
	case again := <-s.there.Calls():
		s.Failf("the same delivery was handed to another shard", "call %s", again.CallID)
	case <-time.After(dropped):
	}
}

// A hook handed to another node is checked again there, so that node vouches for it only when
// its router holds the key id the gateway signed the token under.
func (s *ShardHandoverAppSuite) TestAVouchedCallHandedToANodeHoldingTheKeyIsTakenThere() {
	answer := s.handedOver(s.ringsOnADENumber(), s.other)

	s.Equal(int32(http.StatusOK), answer.GetStatus(), "body: %s", answer.GetBody())
	select {
	case <-s.there.Calls():
	case <-time.After(settleFor):
		s.FailNow("the call never reached the worker of the node it was handed to")
	}
}

func (s *ShardHandoverAppSuite) TestAVouchedCallHandedToANodeWithoutTheKeyIsRefusedThere() {
	pool := dispatch.NewPool()
	worker, release := pool.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	keys, err := auth.ParseKeySet("another-gateway:" + suiteProxySigningKey)
	s.Require().NoError(err)
	lacking, _, _ := s.otherNodeHolding(pool, s.sealer, slog.New(slog.DiscardHandler),
		func(o *Options) { o.SigningKeys = keys })

	answer := s.handedOver(s.ringsOnADENumber(), lacking)

	s.Equal(int32(http.StatusUnauthorized), answer.GetStatus(), "body: %s", answer.GetBody())
	select {
	case call := <-worker.Calls():
		s.Failf("a hook the node could not vouch for was answered", "call %s", call.CallID)
	case <-time.After(dropped):
	}
}
