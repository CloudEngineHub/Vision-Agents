//go:build integration

package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The deployment of the wrong region suites: the suite's node in the US shard, and one EU shard.
// WrongRegionTwoUSShardsSuite adds a second US shard.
const (
	usShard     = "us-east4"
	usWestShard = "us-west1"
	euShard     = "europe-west4"
	asiaGateway = "asia-southeast1"
	regionURL   = "https://us.router.test"
)

// A gateway and the SDKs rely on these names. They are literals and not the router's constants,
// so a rename in the router fails a test.
const (
	wireEdgeRegionHeader = "X-Stream-Edge-Region"
	wireRegionURLHeader  = "Stream-Region-URL"
	wireWrongRegionCode  = "wrong_region"
)

var wrongRegionShards = shardmap.Map{Residency: map[string][]string{
	shardmap.GeographyUS: {usShard},
	shardmap.GeographyEU: {euShard},
}}

// wrongRegionHarness is a node of the US shard that serves an app's request reaching it through
// one gateway or another. It runs no test of its own.
type wrongRegionHarness struct {
	routingPolicyHarness

	logged *lockedLog
}

// start starts the node with shards as its shard routing and url as its region's address.
func (s *wrongRegionHarness) start(shards shardmap.Map, url string) {
	s.shard = usShard
	s.shardRouting = shards
	s.callbackURL = url
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
}

// through is the answer to a read of the app's configs by client, made through gateway, none for
// empty.
func (s *wrongRegionHarness) through(client *testClient, gateway string) *http.Response {
	return client.with(wireEdgeRegionHeader, gateway).raw(http.MethodGet, "/v1/agents/configs", nil)
}

// servedThrough asserts that the app's backend reads its configs through gateway.
func (s *wrongRegionHarness) servedThrough(gateway string) {
	config := s.agent("")

	answer := s.through(s.serverClient, gateway)

	s.Require().Equal(http.StatusOK, answer.StatusCode)
	var configs []AgentConfig
	s.Require().NoError(json.NewDecoder(answer.Body).Decode(&configs))
	s.Require().Len(configs, 1)
	s.Equal(config.ID, configs[0].Id)
	s.Empty(answer.Header.Get(wireRegionURLHeader))
}

// refusedThrough asserts that client is refused through gateway with wrong_region, and sent to
// the suite's region.
func (s *wrongRegionHarness) refusedThrough(client *testClient, gateway string) {
	s.requireWrongRegion(s.through(client, gateway))
}

// requireWrongRegion asserts that answer is the 403 wrong_region refusal, with this region's
// address in its message and in the Stream-Region-URL header.
func (s *wrongRegionHarness) requireWrongRegion(answer *http.Response) {
	s.Require().Equal(http.StatusForbidden, answer.StatusCode)
	var refused ErrorResponse
	s.Require().NoError(json.NewDecoder(answer.Body).Decode(&refused))
	s.Equal(wireWrongRegionCode, refused.Error.Code)
	s.Contains(refused.Error.Message, `"`+regionURL+`"`)
	s.Equal(regionURL, answer.Header.Get(wireRegionURLHeader))
}

// policyUnreadLines are the lines that say the app's policy could not be read.
func (s *wrongRegionHarness) policyUnreadLines() []string {
	return linesWith(s.logged, "could not read the routing policy of a request from a gateway", s.customerID())
}

// WrongRegionSuite is the node with its region's address set.
type WrongRegionSuite struct {
	wrongRegionHarness
}

func TestWrongRegionSuite(t *testing.T) {
	runSuite(t, new(WrongRegionSuite))
}

func (s *WrongRegionSuite) SetupSuite() {
	s.start(wrongRegionShards, regionURL)
}

func (s *WrongRegionSuite) TestAUSOnlyAppsRequestThroughAnEUGatewayIsRefusedWithThisRegionsAddress() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.refusedThrough(s.serverClient, euShard)
}

func (s *WrongRegionSuite) TestAUSOnlyAppsRequestThroughAGatewayWithNoShardIsRefused() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.refusedThrough(s.serverClient, asiaGateway)
}

func (s *WrongRegionSuite) TestAnEndUsersRequestThroughAForeignGatewayIsRefusedToo() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.refusedThrough(s.client, euShard)
}

// A new session through a foreign gateway is refused the same way a read is.
func (s *WrongRegionSuite) TestAUSOnlyAppsNewSessionThroughAnEUGatewayIsRefused() {
	s.appPolicy(shardmap.PolicyUSOnly)

	answer := s.serverClient.with(wireEdgeRegionHeader, euShard).raw(http.MethodPost, "/v1/agents/sessions", policySession(nil))

	s.requireWrongRegion(answer)
}

// A socket is refused at the handshake, before the upgrade.
func (s *WrongRegionSuite) TestAUSOnlyAppsSocketThroughAnEUGatewayIsRefusedAtTheHandshake() {
	s.appPolicy(shardmap.PolicyUSOnly)

	connection, response, err := s.serverClient.with(wireEdgeRegionHeader, euShard).dial("/v1/agents/socket")
	if err == nil {
		_ = connection.Close()
		s.Require().FailNow("the handshake was accepted")
	}
	s.Require().NotNil(response, "dialling the socket: %v", err)

	s.requireWrongRegion(response)
}

// The refusal gets an access log line with the request id the caller was sent, and a count.
func (s *WrongRegionSuite) TestTheRefusalOfAForeignGatewayHasItsAccessLine() {
	s.appPolicy(shardmap.PolicyUSOnly)

	answer := s.through(s.serverClient, euShard)

	s.Require().Equal(http.StatusForbidden, answer.StatusCode)
	id := answer.Header.Get(RequestIDHeader)
	s.Require().NotEmpty(id)
	served := linesWith(s.logged, "request_id="+id, `msg="served a request"`)
	s.Require().Len(served, 1, "the refusal has no access line of its own")
	s.Contains(served[0], "status=403")
	row := s.countedOnce(activity.AreaDashboardReads, store.AuditSourceAPI)
	s.Equal(int64(1), row.refused)
}

func (s *WrongRegionSuite) TestAUSOnlyAppsRequestThatNamesNoGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.servedThrough("")
}

func (s *WrongRegionSuite) TestAUSOnlyAppsRequestThroughAUSGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.servedThrough(usShard)
}

func (s *WrongRegionSuite) TestAClosestAppsRequestThroughAForeignGatewayIsServed() {
	s.appPolicy(shardmap.PolicyClosest)

	s.servedThrough(euShard)
}

func (s *WrongRegionSuite) TestAUSEastAppsRequestThroughAForeignGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSEast)

	s.servedThrough(euShard)
}

// This node is outside the EU, so naming its own address would send the caller to the wrong
// region again.
func (s *WrongRegionSuite) TestAnEUOnlyAppIsNotSentToARouterOutsideTheEU() {
	s.appPolicy(shardmap.PolicyEUOnly)

	s.servedThrough(asiaGateway)
}

// A strict app's request that came through a foreign gateway is not served on a guess.
func (s *WrongRegionSuite) TestARequestThroughAForeignGatewayWhosePolicyCannotBeReadIsUnavailable() {
	s.appPolicy(shardmap.PolicyUSOnly)
	s.failFirstQueries(`"settings"`, 1)

	answer := s.through(s.serverClient, euShard)

	s.Require().Equal(http.StatusServiceUnavailable, answer.StatusCode)
	var refused ErrorResponse
	s.Require().NoError(json.NewDecoder(answer.Body).Decode(&refused))
	s.Equal(errPolicyUnread.Code, refused.Error.Code)
	s.Equal(errPolicyUnread.Message, refused.Error.Message)
	s.Empty(answer.Header.Get(wireRegionURLHeader))
	s.NotEmpty(linesWith(s.logged, `msg="served a request"`, "status=503", "request_id="+answer.Header.Get(RequestIDHeader)),
		"the refusal has its access line")
}

// A store that is down fails every request of the app through a foreign gateway, and says so once.
func (s *WrongRegionSuite) TestAPolicyThatCannotBeReadIsLoggedOnceAMinute() {
	s.appPolicy(shardmap.PolicyUSOnly)
	s.failFirstQueries(`"settings"`, 2)

	for range 2 {
		answer := s.through(s.serverClient, euShard)
		s.Require().NoError(answer.Body.Close())
		s.Require().Equal(http.StatusServiceUnavailable, answer.StatusCode)
	}

	s.Len(s.policyUnreadLines(), 1)
}

// The line is throttled per app: one app's outage must not hide another app's.
func (s *WrongRegionSuite) TestTwoAppsWhosePoliciesCannotBeReadAreEachLogged() {
	var unread [][]string
	for range 2 {
		s.useApp(s.data.createApp())
		s.appPolicy(shardmap.PolicyUSOnly)
		s.failFirstQueries(`"settings"`, 1)

		answer := s.through(s.serverClient, euShard)
		s.Require().NoError(answer.Body.Close())
		s.Require().Equal(http.StatusServiceUnavailable, answer.StatusCode)
		unread = append(unread, s.policyUnreadLines())
	}

	s.Len(unread[0], 1)
	s.Len(unread[1], 1, "the second app's outage was hidden by the first's")
}

// A caller that hung up while its policy was read is no failure of the router's.
func (s *WrongRegionSuite) TestACallerThatHangsUpWhileItsPolicyIsReadIsNotLogged() {
	s.appPolicy(shardmap.PolicyUSOnly)
	ctx, hangUp := context.WithCancel(s.T().Context())
	s.hangUpOnQuery(`"settings"`, hangUp)
	through := s.serverClient.with(wireEdgeRegionHeader, euShard)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, through.requestURL("", "/v1/agents/configs"), nil)
	request.Header = through.header
	answer := httptest.NewRecorder()

	s.server.Config.Handler.ServeHTTP(answer, request)

	s.Equal(statusClientClosed, answer.Code)
	s.LessOrEqual(s.failing.left.Load(), int64(0), "the caller never hung up")
	s.Empty(s.policyUnreadLines())
	s.NotContains(s.logged.String(), "request_id="+answer.Header().Get(RequestIDHeader)+" ")
}

// A request through this node's own gateway reads no policy, so a store failure there does not
// stop it.
func (s *WrongRegionSuite) TestARequestThroughThisShardsGatewayIsServedWhenThePolicyCannotBeRead() {
	s.appPolicy(shardmap.PolicyUSOnly)
	config := s.agent("")
	s.failFirstQueries(`"settings"`, 1)

	answer := s.through(s.serverClient, usShard)

	s.Require().Equal(http.StatusOK, answer.StatusCode)
	var configs []AgentConfig
	s.Require().NoError(json.NewDecoder(answer.Body).Decode(&configs))
	s.Require().Len(configs, 1)
	s.Equal(config.ID, configs[0].Id)
}

// Stream cannot send a hook again somewhere else, so a hook through a foreign gateway is answered.
func (s *WrongRegionSuite) TestAHookThroughAForeignGatewayIsAnswered() {
	s.appPolicy(shardmap.PolicyUSOnly)
	body := arrivingMessage("chat-"+s.utils.uuid(), s.agent(""))
	request := s.request("/v1/chat/hooks/stream", body, sign(body, suiteStreamSecret))
	request.Header.Set(wireEdgeRegionHeader, euShard)

	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())

	s.Equal(http.StatusOK, response.StatusCode)
	s.NotContains(s.logged.String(), "could not read the routing policy")
	select {
	case <-s.here.Messages():
	case <-time.After(settleFor):
		s.Fail("the hook's message never reached the app's worker")
	}
}

// WrongRegionTwoUSShardsSuite is the node in a deployment with two shards in the US.
type WrongRegionTwoUSShardsSuite struct {
	wrongRegionHarness
}

func TestWrongRegionTwoUSShardsSuite(t *testing.T) {
	runSuite(t, new(WrongRegionTwoUSShardsSuite))
}

func (s *WrongRegionTwoUSShardsSuite) SetupSuite() {
	s.start(shardmap.Map{Residency: map[string][]string{
		shardmap.GeographyUS: {usShard, usWestShard},
		shardmap.GeographyEU: {euShard},
	}}, regionURL)
}

// The other US gateway is inside the geography, though it is not this node's shard.
func (s *WrongRegionTwoUSShardsSuite) TestAUSOnlyAppsRequestThroughTheOtherUSGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.servedThrough(usWestShard)
}

func (s *WrongRegionTwoUSShardsSuite) TestAUSOnlyAppsRequestThroughAnEUGatewayIsRefused() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.refusedThrough(s.serverClient, euShard)
}

// WrongRegionPeerSuite is the node with a peer in its shard. The peer has no region address, so
// it never refuses, and it carries a request about a session running here to this node.
type WrongRegionPeerSuite struct {
	wrongRegionHarness

	peer *httptest.Server
}

func TestWrongRegionPeerSuite(t *testing.T) {
	runSuite(t, new(WrongRegionPeerSuite))
}

func (s *WrongRegionPeerSuite) SetupSuite() {
	s.otherShard = usShard
	s.start(wrongRegionShards, regionURL)
	s.peer = s.otherNode()
}

// The node a request reached first decides on it. A peer that carried it here has passed it.
func (s *WrongRegionPeerSuite) TestARequestAPeerCarriedHereIsNotCheckedAgain() {
	s.appPolicy(shardmap.PolicyUSOnly)
	opened := s.serverClient.createSession(policySession(nil))
	s.Require().Equal(s.server.Listener.Addr().String(), s.runningOn(opened.Id))

	status, answer := s.serverClient.on(s.peer).with(wireEdgeRegionHeader, euShard).
		call(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)

	s.Require().Equal(http.StatusOK, status, string(answer))
	var session Session
	s.Require().NoError(json.Unmarshal(answer, &session))
	s.Equal(opened.Id, session.Id)
}

// The node that receives a request first decides on it, so a request about a session running on a peer
// is refused here and never carried there.
func (s *WrongRegionPeerSuite) TestARequestAboutAPeersSessionThroughAnEUGatewayIsRefusedHere() {
	s.appPolicy(shardmap.PolicyUSOnly)
	opened := s.serverClient.on(s.peer).createSession(policySession(nil))
	s.Require().Equal(s.peer.Listener.Addr().String(), s.runningOn(opened.Id))

	answer := s.serverClient.with(wireEdgeRegionHeader, euShard).raw(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)

	s.requireWrongRegion(answer)
}

// A node with no store cannot read the app's policy, so it serves the request as if no gateway sent it.
// Without that guard the read panics and the connection drops.
func (s *WrongRegionPeerSuite) TestANodeWithNoStoreServesARequestThroughAnEUGatewayWithoutPanicking() {
	s.appPolicy(shardmap.PolicyUSOnly)
	storeless, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(o *Options) {
			o.Store = nil
			o.CallbackURL = regionURL
		})
	own := s.serverClient.on(storeless).raw(http.MethodGet, "/v1/agents/configs", nil)
	s.Require().Equal(http.StatusBadRequest, own.StatusCode)

	answer := s.serverClient.on(storeless).with(wireEdgeRegionHeader, euShard).raw(http.MethodGet, "/v1/agents/configs", nil)

	s.Equal(own.StatusCode, answer.StatusCode, "a gateway changed the answer of a node with no store")
	var failed ErrorResponse
	s.Require().NoError(json.NewDecoder(answer.Body).Decode(&failed))
	s.Equal(codeNotConfigured, failed.Error.Code)
}

// WrongRegionWithoutAddressSuite is a node whose region has no address of its own.
type WrongRegionWithoutAddressSuite struct {
	wrongRegionHarness
}

func TestWrongRegionWithoutAddressSuite(t *testing.T) {
	runSuite(t, new(WrongRegionWithoutAddressSuite))
}

func (s *WrongRegionWithoutAddressSuite) SetupSuite() {
	s.start(wrongRegionShards, "")
}

func (s *WrongRegionWithoutAddressSuite) TestAUSOnlyAppsRequestThroughAnEUGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.servedThrough(euShard)
}

// WrongRegionUnshardedSuite is a node that routes no work by shard.
type WrongRegionUnshardedSuite struct {
	wrongRegionHarness
}

func TestWrongRegionUnshardedSuite(t *testing.T) {
	runSuite(t, new(WrongRegionUnshardedSuite))
}

func (s *WrongRegionUnshardedSuite) SetupSuite() {
	s.start(shardmap.Map{}, regionURL)
}

func (s *WrongRegionUnshardedSuite) TestAUSOnlyAppsRequestThroughAnEUGatewayIsServed() {
	s.appPolicy(shardmap.PolicyUSOnly)

	s.servedThrough(euShard)
}
