//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// routingPolicies is the deployment the routing policy suites run: the suite's node in shard
// here, outside every geography; the home and the EU in shard there; Canada's first shard one
// no node is in, then there; and no shard in the US.
var routingPolicies = shardmap.Map{Home: "there", Residency: map[string][]string{
	shardmap.GeographyEU:     {"there"},
	shardmap.GeographyCanada: {nowhere, "there"},
}}

// routingPolicyHarness is what the routing policy suites share: an app of its own and a worker
// of it waiting on the suite's node, so a hook it reaches says it was answered here.
type routingPolicyHarness struct {
	RouterSuite

	here *dispatch.Worker
}

func (s *routingPolicyHarness) setUp() {
	s.shard, s.otherShard = "here", "there"
	s.shardRouting = routingPolicies
	s.RouterSuite.SetupSuite()
}

func (s *routingPolicyHarness) SetupTest() {
	s.useApp(s.data.createApp())
	var release func()
	s.here, release = s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
}

// appPolicy sets the test's app's routing policy.
func (s *routingPolicyHarness) appPolicy(policy shardmap.Policy) {
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(context.Background(), s.customerID(), policy))
}

// agent is a text agent of the test's app under policy, empty for its app's.
func (s *routingPolicyHarness) agent(policy shardmap.Policy) store.AgentConfig {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, RoutingPolicy: string(policy)}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	return config
}

// policySession is an incognito session of the agent config, none for nil.
func policySession(config *store.AgentConfig) CreateSessionRequest {
	request := CreateSessionRequest{Incognito: pointerTo(true)}
	if config != nil {
		request.ConfigId = &config.ID
	}
	return request
}

// refusedWith is the code a request of the app's backend was refused with, which must be a 503.
func (s *routingPolicyHarness) refusedWith(method, path string, body any) string {
	return s.refusedTo(s.serverClient, method, path, body)
}

// refusedTo is refusedWith for a request of client.
func (s *routingPolicyHarness) refusedTo(client *testClient, method, path string, body any) string {
	status, payload := client.call(method, path, body)
	s.Require().Equal(http.StatusServiceUnavailable, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return answered.Error.Code
}

// numberOf gives the test's app a number of no country attached to a call, answered by config,
// none for empty, and returns the call's Stream hook.
func (s *routingPolicyHarness) numberOf(configID string) string {
	ctx := context.Background()
	e164 := s.utils.number()
	callID := "phone-" + e164
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: e164, Vendor: "telnyx", CustomerID: s.customerID(), ConfigID: configID, PurchasedAt: time.Now().UTC(),
	}))
	s.Require().NoError(s.store.PhoneNumbers.Attach(ctx, s.customerID(), e164,
		store.NumberAttachment{TrunkID: "trunk-" + s.utils.uuid(), CallType: "default", CallID: callID}))
	return arrivingCall("default:" + callID)
}

// thread is a Slack thread of the test's app whose line an agent under policy answers on the
// held model, so the session a turn opens on the thread channel stays open while it is held.
func (s *routingPolicyHarness) thread(policy shardmap.Policy) store.ChannelThread {
	ctx := context.Background()
	connection := "connection-" + s.utils.uuid()
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "holding/holding-model"}, RoutingPolicy: string(policy)}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &config))
	// A save refuses a binding of a connection nobody made; the line needs only its id.
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set(`connectors = jsonb_build_array(jsonb_build_object('name', 'slack', 'connector_id', 'slack_bot',
			'connection', jsonb_build_object('type', 'fixed', 'connection_id', ?::text)))`, connection).
		Where("id = ?", config.ID).Exec(ctx)
	s.Require().NoError(err)
	thread := store.ChannelThread{ChannelID: conversation.ThreadChannelPrefix + s.utils.uuid(), CustomerID: s.customerID(),
		ConnectorID: "slack_bot", ProviderUnitID: "T0000TEAM", ThreadKey: "C0000CHAN:" + s.utils.uuid(),
		ConnectionID: connection, ThreadParts: map[string]string{"channel": "C0000CHAN"}}
	created, err := s.store.ChannelThreads.Link(ctx, &thread)
	s.Require().NoError(err)
	s.Require().True(created)
	// The bridge opens the thread channel before it writes into it (channelbridge openThread).
	_, err = s.chat.Client.Chat().GetOrCreateChannel(ctx, chatlog.ChannelType, thread.ChannelID,
		&getstream.GetOrCreateChannelRequest{Data: &getstream.ChannelInput{CreatedByID: pointerTo(thread.ChannelID),
			Custom: map[string]any{conversation.CustomerField: s.customerID(), "support_agent_id": thread.ChannelID}}})
	s.Require().NoError(err)
	s.holding.holds()
	s.T().Cleanup(s.holding.answers)
	return thread
}

// threadMessage is Stream's message.new for a person writing in a thread channel.
func threadMessage(thread store.ChannelThread) string {
	return fmt.Sprintf(`{"type": "message.new", "channel_id": %q, "channel_type": "agent",
  "message": {"id": %q, "text": "is anybody there?", "user": {"id": "sam", "name": "Sam"}}}`, thread.ChannelID, "message-"+thread.ChannelID)
}

// written is a message the channel bridge wrote into a thread channel.
func (s *routingPolicyHarness) written() channelbridge.Written {
	return channelbridge.Written{ID: "message-" + s.utils.uuid(), Text: "is anybody there?", Author: "sam"}
}

// answersIn waits for manager to run a session on a thread channel.
func (s *routingPolicyHarness) answersIn(manager *session.Manager, thread store.ChannelThread, where string) {
	s.Require().Eventually(func() bool {
		_, running := manager.ByConversationWhere(chatlog.ChannelType+":"+thread.ChannelID, nil)
		return running
	}, settleFor, 10*time.Millisecond, "the thread was never answered "+where)
}

// answersNothingIn checks that manager runs no session on a thread channel.
func (s *routingPolicyHarness) answersNothingIn(manager *session.Manager, thread store.ChannelThread, complaint string) {
	s.Never(func() bool {
		_, running := manager.ByConversationWhere(chatlog.ChannelType+":"+thread.ChannelID, nil)
		return running
	}, dropped, 10*time.Millisecond, complaint)
}

// runningOn is the address of the node the deployment's register says runs a session.
func (s *routingPolicyHarness) runningOn(id string) string {
	directory, err := node.NewDirectory(node.DirectoryOptions{Redis: s.live.Redis(), Address: "observer",
		Prefix: s.relayPrefix, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	defer directory.Close()
	address, err := directory.Node(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return address
}

// keptNowhere takes every agent config of the test's app out of its geography.
func (s *RouterSuite) keptNowhere() {
	ctx := context.Background()
	var configs []store.AgentConfig
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&configs).Where("customer_id = ?", s.customerID()).Scan(ctx))
	for _, config := range configs {
		config.RoutingPolicy = ""
		s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))
	}
}

// idle checks that nothing reaches worker.
func (s *routingPolicyHarness) idle(worker *dispatch.Worker, complaint string) {
	select {
	case call := <-worker.Calls():
		s.Failf(complaint, "it was handed call %s", call.CallID)
	case message := <-worker.Messages():
		s.Failf(complaint, "it was handed a message in %s", message.ChannelID)
	case <-time.After(dropped):
	}
}

// RoutingPolicySuite covers new work placed by its app's or its agent's routing policy, with a
// node up in shard there, which holds a worker of the test's app too. A router does not reach
// the nodes of another shard, so every test of RoutingPolicyShardDownSuite holds here as well.
type RoutingPolicySuite struct {
	RoutingPolicyShardDownSuite

	other         *httptest.Server
	otherWorkers  *dispatch.Pool
	otherSessions *session.Manager
	there         *dispatch.Worker
}

func TestRoutingPolicySuite(t *testing.T) {
	runSuite(t, new(RoutingPolicySuite))
}

func (s *RoutingPolicySuite) SetupSuite() {
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.setUp()
	s.otherWorkers = dispatch.NewPool()
	s.other, _, s.otherSessions = s.otherNodeHolding(s.otherWorkers, s.sealer, slog.New(slog.DiscardHandler))
}

func (s *RoutingPolicySuite) SetupTest() {
	s.routingPolicyHarness.SetupTest()
	var release func()
	s.there, release = s.otherWorkers.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
}

// reaches waits for a call or a message to arrive at worker.
func (s *RoutingPolicySuite) reaches(worker *dispatch.Worker, where string) {
	select {
	case <-worker.Calls():
	case <-worker.Messages():
	case <-time.After(settleFor):
		s.FailNow("the work never reached the worker " + where)
	}
}

func (s *RoutingPolicySuite) TestASessionOfAClosestAppIsOpenedWhereItLands() {
	opened := s.serverClient.createSession(policySession(nil))

	s.Equal(s.server.Listener.Addr().String(), s.runningOn(opened.Id))
}

func (s *RoutingPolicySuite) TestWorkKeptInAGeographyWithNoShardIsRefused() {
	config := s.agent(shardmap.PolicyUSOnly)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/sessions", policySession(&config)))
}

// Anyone can send the header a peer marks what it carries with: it does not take work out of
// its geography.
func (s *RoutingPolicySuite) TestARequestClaimingAPeerCarriedItIsStillKeptInItsGeography() {
	config := s.agent(shardmap.PolicyEUOnly)

	s.Equal(codeShardUnavailable, s.refusedTo(s.serverClient.with(node.ForwardedHeader, "1"),
		http.MethodPost, "/v1/agents/sessions", policySession(&config)))
}

// The socket is open before its agent is named, so it cannot be carried to the agent's shard.
func (s *RoutingPolicySuite) TestASocketForAnAgentKeptInAnotherGeographyIsRefused() {
	config := s.agent(shardmap.PolicyEUOnly)
	connection := s.serverClient.opens("/v1/agents/socket")

	s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start",
		"session": map[string]any{"incognito": true, "config_id": config.ID}}))

	s.Equal(codeShardUnavailable, s.await(connection, "error")["code"])
}

func (s *RoutingPolicySuite) TestAMessageToAClosestAgentIsAnsweredWhereItLands() {
	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", arrivingMessage("chat-"+s.utils.uuid(), s.agent(""))))

	s.reaches(s.here, "where it landed")
	s.idle(s.there, "a message to a closest agent was handed to another shard")
}

func (s *RoutingPolicySuite) TestAThreadMessageToAClosestAgentIsAnsweredWhereItLands() {
	thread := s.thread("")

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", threadMessage(thread)))

	s.answersIn(s.manager, thread, "where it landed")
	s.answersNothingIn(s.otherSessions, thread, "a thread of a closest agent was handed to another shard")
}

func (s *RoutingPolicySuite) TestACallToAClosestAppIsAnsweredWhereItLands() {
	s.Require().Equal(http.StatusOK, s.signedly("/v1/phone/hooks/stream", s.numberOf("")))

	s.reaches(s.here, "where it landed")
	s.idle(s.there, "a call of a closest app was handed to another shard")
}

// RoutingPolicyShardDownSuite is RoutingPolicySuite with no node up in shard there: work kept
// in a geography outside this shard is done nowhere, and other work is done where it landed.
type RoutingPolicyShardDownSuite struct {
	routingPolicyHarness

	logged *lockedLog
}

func TestRoutingPolicyShardDownSuite(t *testing.T) {
	runSuite(t, new(RoutingPolicyShardDownSuite))
}

func (s *RoutingPolicyShardDownSuite) SetupSuite() {
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.setUp()
}

// Refused work is logged as a warning at most once a minute, not as an error per request: the
// caller is told, and the app's region is where it should have gone.
func (s *RoutingPolicyShardDownSuite) TestWorkRefusedOutsideItsGeographyIsLoggedOnceAMinute() {
	s.appPolicy(shardmap.PolicyEUOnly)
	s.router.shardLogs = quota.Throttle{}
	from := len(s.logged.String())

	for range 2 {
		s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/sessions", policySession(nil)))
		s.Require().Equal(http.StatusServiceUnavailable, s.signedly("/v1/chat/hooks/stream",
			arrivingMessage("chat-"+s.utils.uuid(), s.agent(shardmap.PolicyEUOnly))))
	}

	written := s.logged.String()[from:]
	s.onceAsAWarning(written, "no shard of the geography new work is kept in could take it; refusing it")
	s.onceAsAWarning(written, "no shard of the geography work is kept in could take it; not doing it here")
}

func (s *RoutingPolicyShardDownSuite) TestASessionKeptInTheEUIsRefusedRatherThanOpenedHere() {
	s.appPolicy(shardmap.PolicyEUOnly)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/sessions", policySession(nil)))
}

// Catches an agent's own policy, stored before its app's was set, taking its work out of the
// geography the app keeps it in.
func (s *RoutingPolicyShardDownSuite) TestASessionOfAStoredAgentWhosePolicyLoosensItsStrictAppsIsKeptInTheAppsGeography() {
	config := s.agent(shardmap.PolicyClosest)
	s.appPolicy(shardmap.PolicyEUOnly)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/sessions", policySession(&config)))
}

// Catches an imported agent's policy, which no save checked, taking its work out of the
// geography the app keeps it in.
func (s *RoutingPolicyShardDownSuite) TestASessionOfAnImportedAgentWhosePolicyLoosensItsStrictAppsIsKeptInTheAppsGeography() {
	s.appPolicy(shardmap.PolicyEUOnly)
	id := s.importedAgent(shardmap.PolicyClosest)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{Incognito: pointerTo(true), ConfigId: &id}))
}

// importedAgent writes into the test's app, through an import, a text agent config under policy
// as another deployment's export carries it, and returns its id.
func (s *routingPolicyHarness) importedAgent(policy shardmap.Policy) string {
	ctx := context.Background()
	source := store.AgentConfig{CustomerID: s.data.createApp().app.ID, Name: "config-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "en-low-latency"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &source))
	var exported []byte
	s.Require().NoError(s.store.GlobalDB().NewRaw("SELECT to_jsonb(ac) FROM agent_configs AS ac WHERE id = ?", source.ID).
		Scan(ctx, &exported))
	row := map[string]any{}
	s.Require().NoError(json.Unmarshal(exported, &row))
	id := store.NewID()
	row["id"], row["name"], row["routing_policy"] = id, "config-"+s.utils.uuid(), string(policy)
	encoded, err := json.Marshal(row)
	s.Require().NoError(err)
	status, body := s.serverClient.call(http.MethodPost, "/v1/data/import",
		ndjson([]dataLine{{Table: "agent_configs", Row: encoded}}))
	s.Require().Equal(http.StatusOK, status, string(body))
	return id
}

// Availability wins for work kept in no geography.
func (s *RoutingPolicyShardDownSuite) TestASessionOfAnAppKeptInUSEastIsOpenedHereWithTheHomeDown() {
	s.appPolicy(shardmap.PolicyUSEast)

	opened := s.serverClient.createSession(policySession(nil))

	s.Equal(s.server.Listener.Addr().String(), s.runningOn(opened.Id))
}

func (s *RoutingPolicyShardDownSuite) TestASocketKeptInTheEUIsRefusedRatherThanOpenedHere() {
	s.appPolicy(shardmap.PolicyEUOnly)

	connection, status := s.serverClient.watch("/v1/agents/socket")

	s.Nil(connection)
	s.Equal(http.StatusServiceUnavailable, status)
}

func (s *RoutingPolicyShardDownSuite) TestARunKeptInTheEUIsRefusedRatherThanRunHere() {
	config := s.agent(shardmap.PolicyEUOnly)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/agents/runs",
		CreateRunRequest{ConfigId: config.ID, Input: "hello"}))
}

func (s *RoutingPolicyShardDownSuite) TestACallPlacedForAnAppKeptInTheEUIsRefusedRatherThanPlacedHere() {
	s.appPolicy(shardmap.PolicyEUOnly)

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/phone/calls",
		PlaceCallRequest{From: s.utils.number(), To: s.utils.number()}))
}

// Stream delivers a 503 again, by when the EU may be back.
// The agent answering the number a call is placed from is the one an inbound call to it
// reaches, so its policy places the call over its app's.
func (s *RoutingPolicyShardDownSuite) TestACallPlacedFromANumberWhoseAgentIsKeptInTheEUIsRefusedRatherThanPlacedHere() {
	config := s.agent(shardmap.PolicyEUOnly)
	from := s.utils.number()
	s.Require().NoError(s.store.PhoneNumbers.Insert(context.Background(), &store.PhoneNumber{
		E164: from, Vendor: "telnyx", CustomerID: s.customerID(), ConfigID: config.ID, PurchasedAt: time.Now().UTC(),
	}))

	s.Equal(codeShardUnavailable, s.refusedWith(http.MethodPost, "/v1/phone/calls",
		PlaceCallRequest{From: from, To: s.utils.number()}))
}

func (s *RoutingPolicyShardDownSuite) TestAMessageKeptInTheEUIsAnswered503AndNotAnsweredHere() {
	s.Require().Equal(http.StatusServiceUnavailable, s.signedly("/v1/chat/hooks/stream",
		arrivingMessage("chat-"+s.utils.uuid(), s.agent(shardmap.PolicyEUOnly))))

	s.idle(s.here, "a message kept in the EU was answered outside it")
}

// Stream delivers a 503 again, by when the EU may be back.
func (s *RoutingPolicyShardDownSuite) TestAThreadMessageKeptInTheEUIsAnswered503AndNotAnsweredHere() {
	thread := s.thread(shardmap.PolicyEUOnly)

	s.Require().Equal(http.StatusServiceUnavailable, s.signedly("/v1/chat/hooks/stream", threadMessage(thread)))

	s.answersNothingIn(s.manager, thread, "a thread kept in the EU was answered outside it")
}

// The bridge's worker tries a message again after an error. The first try took no turn, so the
// one made once the agent may answer here is answered.
func (s *RoutingPolicyShardDownSuite) TestAMessageTheBridgeWroteIntoAThreadKeptInTheEUIsTriedAgain() {
	thread := s.thread(shardmap.PolicyEUOnly)
	written := s.written()

	turn, err := s.router.AnswerQueued(context.Background(), thread, written)

	s.Require().Error(err, "nothing took the message, so the worker tries it again")
	s.Nil(turn)
	s.answersNothingIn(s.manager, thread, "a thread kept in the EU was answered outside it")

	s.keptNowhere()
	s.Require().Eventually(func() bool {
		turn, err = s.router.AnswerQueued(context.Background(), thread, written)
		return err == nil
	}, settleFor, 10*time.Millisecond, "the message tried again was refused: %v", err)
	s.Require().NotNil(turn, "the message tried again was not taken here")
	go turn()
	s.answersIn(s.manager, thread, "here once it could be")
}

// Stream delivers a 503 again, by when the EU may be back.
func (s *RoutingPolicyShardDownSuite) TestACallKeptInTheEUIsAnswered503AndNotAnsweredHere() {
	s.appPolicy(shardmap.PolicyEUOnly)

	s.Equal(http.StatusServiceUnavailable, s.signedly("/v1/phone/hooks/stream", s.numberOf("")))

	s.idle(s.here, "a call kept in the EU was answered outside it")
}

// RoutingPolicyAppSuite covers, in app mode, where Stream's deliveries are recorded so a delivery
// made again is not answered twice, a call of an app kept in the EU while no node of the EU is up.
type RoutingPolicyAppSuite struct {
	RouterSuite

	apiKey string
}

func TestRoutingPolicyAppSuite(t *testing.T) {
	runSuite(t, new(RoutingPolicyAppSuite))
}

func (s *RoutingPolicyAppSuite) SetupSuite() {
	s.appMode = true
	s.shard, s.otherShard = "here", "there"
	s.shardRouting = routingPolicies
	s.RouterSuite.SetupSuite()
}

func (s *RoutingPolicyAppSuite) SetupTest() {
	s.useApp(s.numberedApp(streamAppID()))
	s.apiKey = "own-key-" + s.utils.uuid()
	s.answerAs(s.apiKey, s.appID())
	s.forwarded(s.apiKey)
}

// rings delivers a call.session_started from the app, and answers with the status.
func (s *RoutingPolicyAppSuite) rings(body string) int {
	request := s.request("/v1/phone/hooks/stream/"+strconv.FormatInt(s.appID(), 10), body, sign(body, ownAppSecret))
	vouched(request, s.appID(), s.apiKey)
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

// Stream delivers a 503 again: had the refusal recorded the delivery, the one made once the app
// may be answered here would be dropped as a duplicate.
func (s *RoutingPolicyAppSuite) TestACallRefusedOutsideItsGeographyIsAnsweredWhenDeliveredAgain() {
	ctx := context.Background()
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(ctx, s.customerID(), shardmap.PolicyEUOnly))
	here, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	e164, call := s.utils.number(), "line-"+s.utils.uuid()
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		E164: e164, Vendor: "telnyx", CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	s.Require().NoError(s.store.PhoneNumbers.Attach(ctx, s.customerID(), e164, store.NumberAttachment{
		TrunkID: "trunk-" + s.utils.uuid(), StreamAppPK: s.appID(), CallType: "default", CallID: call,
	}))
	body := fmt.Sprintf(`{"type": "call.session_started", "call_cid": "default:%s", "session_id": %q,
  "created_at": %q, "call": {"id": %q, "type": "default", "custom": {}}}`,
		call, "session-"+s.utils.uuid(), time.Now().UTC().Format(time.RFC3339Nano), call)

	s.Require().Equal(http.StatusServiceUnavailable, s.rings(body))
	select {
	case answered := <-here.Calls():
		s.FailNowf("a call kept in the EU was answered outside it", "call %s", answered.CallID)
	case <-time.After(dropped):
	}

	s.Require().NoError(s.store.Apps.SetRoutingPolicy(ctx, s.customerID(), ""))
	s.Require().Eventually(func() bool { return s.rings(body) == http.StatusOK }, settleFor, 10*time.Millisecond)

	select {
	case <-here.Calls():
	case <-time.After(settleFor):
		s.FailNow("the call delivered again once it could be answered here never reached its worker")
	}
}

// writes delivers a message.new from the app, and answers with the status.
func (s *RoutingPolicyAppSuite) writes(body string) int {
	request := s.request("/v1/chat/hooks/stream/"+strconv.FormatInt(s.appID(), 10), body, sign(body, ownAppSecret))
	vouched(request, s.appID(), s.apiKey)
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

// As a call: had the refusal recorded the delivery, the one made once the agent may be answered
// here would be dropped as a duplicate.
func (s *RoutingPolicyAppSuite) TestAMessageRefusedOutsideItsGeographyIsAnsweredWhenDeliveredAgain() {
	ctx := context.Background()
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, RoutingPolicy: string(shardmap.PolicyEUOnly)}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &config))
	here, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	body := arrivingMessage("chat-"+s.utils.uuid(), config)

	s.Require().Equal(http.StatusServiceUnavailable, s.writes(body))
	select {
	case answered := <-here.Messages():
		s.FailNowf("a message kept in the EU was answered outside it", "channel %s", answered.ChannelID)
	case <-time.After(dropped):
	}

	s.keptNowhere()
	s.Require().Eventually(func() bool { return s.writes(body) == http.StatusOK }, settleFor, 10*time.Millisecond)

	select {
	case <-here.Messages():
	case <-time.After(settleFor):
		s.FailNow("the message delivered again once it could be answered here never reached its worker")
	}
}

// A message from the app's own Stream app, in a channel whose agent's session runs on a node of
// another shard, is answered by that session's node, not by a second agent here.
func (s *RoutingPolicyAppSuite) TestAMessageInAConversationRunningInAnotherRegionIsNotAnsweredHere() {
	ctx := context.Background()
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &config))
	here, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)
	channel := "chat-" + s.utils.uuid()
	there := httptest.NewServer(http.NotFoundHandler())
	s.T().Cleanup(there.Close)
	s.nodeDirectory(there, "there", slog.New(slog.DiscardHandler)).
		Hold(ctx, s.customerID(), s.appID(), s.utils.uuid(), channel, "")

	s.Require().Equal(http.StatusOK, s.writes(arrivingMessage(channel, config)))

	select {
	case answered := <-here.Messages():
		s.FailNowf("a message in a conversation running in another region was answered here", "channel %s", answered.ChannelID)
	case <-time.After(dropped):
	}
}

// Control: with no session anywhere, the same message reaches the worker here.
func (s *RoutingPolicyAppSuite) TestAMessageInAConversationRunningNowhereIsAnsweredHere() {
	ctx := context.Background()
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(ctx, &config))
	here, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	s.T().Cleanup(release)

	s.Require().Equal(http.StatusOK, s.writes(arrivingMessage("chat-"+s.utils.uuid(), config)))

	select {
	case <-here.Messages():
	case <-time.After(settleFor):
		s.FailNow("a message in a conversation running nowhere never reached its worker")
	}
}

func (s *RoutingPolicyShardDownSuite) TestACallToAnAppKeptInUSEastIsAnsweredHereWithTheHomeDown() {
	s.appPolicy(shardmap.PolicyUSEast)

	s.Require().Equal(http.StatusOK, s.signedly("/v1/phone/hooks/stream", s.numberOf("")))

	select {
	case <-s.here.Calls():
	case <-time.After(settleFor):
		s.FailNow("a call of an app kept in us-east was dropped with the home down")
	}
}
