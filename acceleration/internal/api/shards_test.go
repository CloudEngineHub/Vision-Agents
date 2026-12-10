//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// CrossShardSessionSuite covers a session watched from a node in another shard, whose relay
// the session's events never cross.
type CrossShardSessionSuite struct {
	RouterSuite

	// other is the node in the other shard, running every session a test here opens.
	other *httptest.Server
}

func TestCrossShardSessionSuite(t *testing.T) {
	runSuite(t, new(CrossShardSessionSuite))
}

func (s *CrossShardSessionSuite) SetupSuite() {
	s.shard, s.otherShard = "here", "there"
	s.RouterSuite.SetupSuite()
	s.other = s.otherNode()
}

func (s *CrossShardSessionSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// A router cannot reach a node of another region: a request about a session running there is
// refused at once, where carrying it would have answered it.
func (s *CrossShardSessionSuite) TestARequestAboutASessionRunningInAnotherShardIsRefusedAtOnce() {
	opened := s.serverClient.on(s.other).createSession(CreateSessionRequest{Incognito: pointerTo(true)})

	for _, path := range []string{"/v1/agents/sessions/" + opened.Id, "/v1/agents/sessions/" + opened.Id + "/events"} {
		started := time.Now()
		status, payload := s.serverClient.call(http.MethodGet, path, nil)

		s.Less(time.Since(started), 2*time.Second, path)
		s.Equal(http.StatusServiceUnavailable, status, path)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(payload, &answered), path)
		s.Equal(codeShardUnavailable, answered.Error.Code, path)
		s.Equal("the session runs in a different region", answered.Error.Message, path)
	}
	s.Equal(http.StatusOK, s.serverClient.on(s.other).do(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil, nil),
		"the session is not running in the other shard")
}

// An answer to a call held for approval in a conversation a node of another shard runs is refused
// at once, and nothing is carried to that node.
func (s *CrossShardSessionSuite) TestAnApprovalInAConversationRunningInAnotherShardIsRefusedAtOnce() {
	owner, carried := s.nodeThatAnswers(0)
	cid := "messaging:" + s.utils.uuid()
	s.nodeDirectory(owner, "there", slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, s.utils.uuid(), "", cid)

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/conversations/"+cid+"/tool_approvals",
		map[string]any{"tool_call_id": "call-1", "request_id": "request-1", "allowed": true})

	s.Equal(http.StatusServiceUnavailable, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered))
	s.Equal(codeShardUnavailable, answered.Error.Code)
	s.Equal("the conversation runs in a different region", answered.Error.Message)
	s.Empty(carried)
}

// Another app's session running in another shard is answered as an id nothing runs: the answer
// does not say that it runs, nor where.
func (s *CrossShardSessionSuite) TestAnotherAppsSessionRunningInAnotherShardIsAnsweredAsNone() {
	opened := s.serverClient.on(s.other).createSession(CreateSessionRequest{Incognito: pointerTo(true)})
	s.useApp(s.data.createApp())
	unknown := s.utils.uuid()
	wantStatus, wantMessage := s.serverClient.failure(http.MethodGet, "/v1/agents/sessions/"+unknown, nil)

	status, message := s.serverClient.failure(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)

	s.Require().Equal(http.StatusNotFound, wantStatus)
	s.Equal(wantStatus, status, "the answer tells another app's session from none")
	s.Equal(strings.ReplaceAll(wantMessage, unknown, opened.Id), message)
}

// The same for a session id only another customer's session has, on a node of another shard.
func (s *CrossShardSessionSuite) TestASessionIdOnlyAnotherCustomerRunsInAnotherShardIsAnsweredAsNone() {
	owner, carried := s.nodeThatAnswers(0)
	id := s.utils.uuid()
	wantStatus, wantMessage := s.serverClient.failure(http.MethodGet, "/v1/agents/sessions/"+id, nil)

	s.nodeDirectory(owner, "there", slog.New(slog.DiscardHandler)).
		Hold(s.T().Context(), "another-customer", 0, id, "", "")
	status, message := s.serverClient.failure(http.MethodGet, "/v1/agents/sessions/"+id, nil)

	s.Require().Equal(http.StatusNotFound, wantStatus)
	s.Equal(wantStatus, status, "the answer tells another customer's session from none")
	s.Equal(wantMessage, message)
	s.Empty(carried)
}

// An approval in a conversation only another customer's session answers in, on a node of another
// shard, is answered as one in a conversation nothing answers in. Refused, another customer's
// session would hold up this customer's approvals in a conversation of the same cid.
func (s *CrossShardSessionSuite) TestAnApprovalInAConversationOnlyAnotherCustomerRunsInAnotherShardIsAnsweredAsNone() {
	owner, carried := s.nodeThatAnswers(0)
	body := map[string]any{"tool_call_id": "call-1", "request_id": "request-1", "allowed": true}
	cid := "messaging:" + s.utils.uuid()
	wantStatus, wantMessage := s.serverClient.failure(http.MethodPost, "/v1/agents/conversations/"+cid+"/tool_approvals", body)

	s.nodeDirectory(owner, "there", slog.New(slog.DiscardHandler)).
		Hold(s.T().Context(), "another-customer", 0, s.utils.uuid(), "", cid)
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/conversations/"+cid+"/tool_approvals", body)

	s.Require().Equal(http.StatusConflict, wantStatus)
	s.Equal(wantStatus, status, "the answer tells another customer's conversation from none")
	s.Equal(wantMessage, message)
	s.Empty(carried)
}

// A message naming no customer, in a channel this customer's session here and another customer's
// session in another shard both write as the agent on, is answered by neither: it may be the
// other customer's.
func (s *CrossShardSessionSuite) TestAMessageNamingNoCustomerIsAnsweredByNeitherWhileTheOtherRunsInAnotherShard() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	s.nodeDirectory(s.other, "there", slog.New(slog.DiscardHandler)).
		Hold(s.T().Context(), "another-customer", 0, s.utils.uuid(), channel, "")
	s.serverClient.createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Never(func() bool { return s.wasAsked(written) }, 2*time.Second, 10*time.Millisecond,
		"a channel two customers' sessions write on was answered by one of them")
}

// A scheduled task of a session a node of another shard runs is not delivered here, where the
// session reopened would be a second one writing in its conversation: the delivery fails, and the
// scheduler tries it again later.
func (s *CrossShardSessionSuite) TestAScheduledTaskOfASessionRunningInAnotherShardIsTriedAgainLater() {
	owner, carried := s.nodeThatAnswers(0)
	id := s.utils.uuid()
	s.nodeDirectory(owner, "there", slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, id, "", "")

	_, handed, err := s.router.handDeliveryToPeer(s.T().Context(),
		scheduledDelivery{CustomerID: s.customerID(), SessionID: id, TaskID: s.utils.uuid()})

	s.False(handed)
	s.ErrorIs(err, node.ErrInAnotherShard)
	s.Empty(carried)
}

// The same for a session that a node of another shard runs by the time a delivery waiting on a
// node of this shard looks again.
func (s *CrossShardSessionSuite) TestAScheduledTaskOfASessionThatMovedToAnotherShardIsTriedAgainLater() {
	poll, wait := s.router.scheduledPoll, s.router.scheduledPeerWait
	s.router.scheduledPoll, s.router.scheduledPeerWait = 10*time.Millisecond, 10*time.Second
	s.T().Cleanup(func() { s.router.scheduledPoll, s.router.scheduledPeerWait = poll, wait })
	refusing, asked := s.nodeThatAnswers(0)
	id := s.utils.uuid()
	s.nodeDirectory(refusing, "here", slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, id, "", "")
	done := make(chan error, 1)
	go func() {
		_, handed, err := s.router.handDeliveryToPeer(s.T().Context(),
			scheduledDelivery{CustomerID: s.customerID(), SessionID: id, TaskID: s.utils.uuid()})
		if handed {
			err = fmt.Errorf("handed over: %w", err)
		}
		done <- err
	}()
	select {
	case <-asked:
	case <-time.After(settleFor):
		s.FailNow("the node of this shard was never asked")
	}

	there, _ := s.nodeThatAnswers(0)
	s.nodeDirectory(there, "there", slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, id, "", "")

	select {
	case err := <-done:
		s.ErrorIs(err, node.ErrInAnotherShard)
	case <-time.After(5 * time.Second):
		s.FailNow("the delivery waited out a session that moved to another shard")
	}
}

// endedThere is a chat the node in the other shard opened and ended, whose rows are there.
func (s *CrossShardSessionSuite) endedThere() string {
	opened := s.serverClient.on(s.other).createSession(textSession(nil))
	s.serverClient.on(s.other).stopSession(opened.Id)
	ctx := context.Background()
	s.Require().Eventually(func() bool {
		row, err := s.store.Sessions.Get(ctx, s.customerID(), opened.Id)
		home, homeErr := s.store.SessionHomes.Of(ctx, s.customerID(), opened.Id)
		return err == nil && row.State == store.SessionClosed && homeErr == nil && home == "there"
	}, settleFor, 10*time.Millisecond, "the session ended in the shard it lives in")
	return opened.Id
}

// runningOn is the address of the node the deployment's register says runs a session.
func (s *CrossShardSessionSuite) runningOn(id string) string {
	directory, err := node.NewDirectory(node.DirectoryOptions{Redis: s.live.Redis(), Address: "observer",
		Prefix: s.relayPrefix, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	defer directory.Close()
	address, err := directory.Node(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return address
}

func (s *CrossShardSessionSuite) TestAChatLivingInAnotherShardIsNotCarriedOnHere() {
	id := s.endedThere()

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", ResumeSessionRequest{})

	s.Equal(http.StatusServiceUnavailable, status, string(payload))
	s.Empty(s.runningOn(id), "carried on in a shard that does not have its rows")
}

func (s *CrossShardSessionSuite) TestASessionLivingInAShardNoNodeAnswersIsUnavailable() {
	id := s.endedThere()
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.SessionHome)(nil)).Set("shard = ?", "gone").
		Where("customer_id = ?", s.customerID()).Where("session_id = ?", id).Exec(context.Background())
	s.Require().NoError(err)

	status, payload := s.serverClient.call(http.MethodGet, "/v1/agents/sessions/"+id, nil)

	s.Equal(http.StatusServiceUnavailable, status, "read from a shard that does not have its rows")
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered))
	s.Equal(codeShardUnavailable, answered.Error.Code)
	s.Equal("the region of the session is not available now", answered.Error.Message)
}

// Defect: the logs of a session stored in another shard are read here, from rows this shard does
// not have, when the directory that says which node serves that shard cannot be read.
func (s *CrossShardSessionSuite) TestASessionsLogsInAnotherShardAreRefusedWhenTheDirectoryCannotBeRead() {
	id := s.endedThere()
	client, _ := s.onAShardDown(func(options *Options) { options.Directory = s.unreadableDirectory() })

	status, payload := client.call(http.MethodGet, "/v1/agents/logs?session_id="+id, nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(string(payload), errDirectoryUnread.Message)
}

// CallShardSuite covers what a vendor or Stream says about a call, delivered to a node in a
// shard other than the one the call lives in, and what two shards apart share: the lists and
// stats once shipped, and an organization's calls at once.
type CallShardSuite struct {
	RouterSuite

	// otherPhone is the phone service of the node in the other shard, over its own store.
	otherPhone *phone.Service
}

func TestCallShardSuite(t *testing.T) {
	runSuite(t, new(CallShardSuite))
}

func (s *CallShardSuite) SetupSuite() {
	// ShipStats ships every session in its database, other suites' too: the suite has its own.
	s.database = "call_shard"
	s.shard, s.otherShard = "here", "there"
	s.otherShardApart = true
	s.phoneVendors = s.unreachableVendors()
	s.phoneOnChat = true
	s.RouterSuite.SetupSuite()
	service, err := phone.NewService(phone.ServiceOptions{
		Registry: s.phoneVendors,
		Stream:   phone.NewStreamFromClient(s.chat.Client),
		Store:    s.otherStore,
		Now:      s.phoneNow,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.otherPhone = service
	s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(options *Options) {
		options.Phone = s.otherPhone
	})
}

func (s *CallShardSuite) SetupTest() {
	// The fixtures are written once for the run, in the shared database, not this suite's.
	s.useApp(s.data.createApp())
}

func (s *CallShardSuite) TestAStatusForACallAnotherShardPlacedIsLeftForTheVendorToRetry() {
	ctx := context.Background()
	callID := s.utils.uuid()
	token, err := s.otherPhone.Outcomes().Placed(ctx, outcome.Call{
		Key: outcome.Key{
			CustomerID: s.customerID(), CallType: "default", CallID: callID,
			Local: s.utils.number(), Remote: s.utils.number(),
		},
		Vendor:  "telnyx",
		Reports: true,
	})
	s.Require().NoError(err)

	request, err := http.NewRequest(http.MethodPost, s.server.URL+"/v1/phone/status/"+token,
		strings.NewReader(url.Values{"CallStatus": {"busy"}}.Encode()))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())

	s.Equal(http.StatusServiceUnavailable, response.StatusCode)
	call, err := s.otherPhone.Outcomes().Read(ctx, s.customerID(), callID)
	s.Require().NoError(err)
	s.NotEqual(outcome.Busy, call.Outcome, "a status was taken in a shard that does not have the call")
}

// What a vendor posts about a call another shard placed is refused at once, before its body is
// read, though a node of that shard is up.
func (s *CallShardSuite) TestAVendorsPostForAnotherShardIsRefusedAtOnce() {
	token, carried := s.tokenOfAShardThatAnswers()

	for _, path := range []string{"/v1/phone/status/", "/v1/phone/machine/", "/v1/phone/answer/"} {
		started := time.Now()
		status, answered := s.posted(path+token, 64<<10+1)

		s.Less(time.Since(started), 2*time.Second, path)
		s.Equal(http.StatusServiceUnavailable, status, path)
		s.Contains(answered, errCallShardDown.Message, path)
	}
	s.Empty(carried)
}

// tokenOfAShardThatAnswers is a token minted in a shard of one node, which answers 418, and what
// is carried there.
func (s *CallShardSuite) tokenOfAShardThatAnswers() (string, <-chan arrived) {
	owner, carried := s.nodeThatAnswers(0)
	shard := "vendor" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.nodeDirectory(owner, shard, slog.New(slog.DiscardHandler))
	return shard + "." + s.utils.uuid(), carried
}

// posted is the answer to a form of size bytes a vendor posts.
func (s *CallShardSuite) posted(path string, size int) (int, string) {
	response, err := s.server.Client().Post(s.server.URL+path, "application/x-www-form-urlencoded",
		strings.NewReader(strings.Repeat("a", size)))
	s.Require().NoError(err)
	defer response.Body.Close()
	answered, err := readAll(response)
	s.Require().NoError(err)
	return response.StatusCode, string(answered)
}

func (s *CallShardSuite) TestAPlanFetchForAShardNoNodeAnswersIsAnsweredForTheVendorToRetry() {
	status, failure := s.unauthenticatedClient.failure(http.MethodGet, "/v1/phone/answer/gone."+s.utils.uuid(), nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(failure, errCallShardDown.Message)
}

func (s *CallShardSuite) TestAnArrivingCallPlacedInAShardNoNodeAnswersIsDeliveredAgain() {
	ctx := context.Background()
	options := s.storeOptions
	options.Shard = "gone"
	gone, err := store.OpenShards(options)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(gone.Close()) })
	callID := s.utils.uuid()
	s.Require().NoError(gone.CallResources.Insert(ctx, &store.CallResource{
		TrunkID: "trunk-" + callID, RouteID: "route-" + callID, CallType: "default", CallID: callID,
		CustomerID: s.customerID(), Shared: true,
	}))

	body := arrivingCallAt("default:"+callID, time.Now().UTC())
	status, failure := s.deliver("/v1/phone/hooks/stream", body, sign(body, suiteStreamSecret))

	s.Equal(http.StatusServiceUnavailable, status, "a call another shard placed was taken where it landed")
	s.Contains(failure, errCallShardDown.Message)
}

func (s *CallShardSuite) TestTheEndOfACallAnotherShardMadeIsDeliveredAgain() {
	ctx := context.Background()
	callID := s.utils.uuid()
	s.Require().NoError(s.otherStore.CallResources.Insert(ctx, &store.CallResource{
		TrunkID: "trunk-" + callID, RouteID: "route-" + callID, CallType: "default", CallID: callID,
		CustomerID: s.customerID(), Shared: true,
	}))

	s.Require().Equal(http.StatusServiceUnavailable, s.signedly("/v1/phone/hooks/stream", fmt.Sprintf(
		`{"type":"call.session_ended","call_cid":"default:%s","session_id":"session-1","created_at":%q,`+
			`"call":{"cid":"default:%s","id":"%s","type":"default","custom":{}}}`,
		callID, time.Now().UTC().Format(time.RFC3339), callID, callID)))

	left, err := s.otherStore.CallResources.Select(ctx, store.AppScope{Unpinned: true}, "default", callID)
	s.Require().NoError(err)
	s.Len(left, 1, "the call's end was taken in a shard that does not have the call")
}

// A call another shard keeps is not read here, where it is missing.
func (s *CallShardSuite) TestACallAnotherShardKeepsIsRefused() {
	ctx := context.Background()
	call := store.Call{ID: s.utils.uuid(), CustomerID: s.customerID(), AgentID: "agent", CallType: "default",
		CallID: s.utils.uuid(), Direction: "inbound", StartedAt: time.Now().UTC().Truncate(time.Millisecond)}
	s.Require().NoError(s.otherStore.Calls.Start(ctx, &call))
	s.Require().NoError(s.otherStore.ShipIndex(ctx, time.Now()))

	status, message := s.serverClient.failure(http.MethodGet, "/v1/agents/calls/"+call.ID, nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(errCallShardDown.Message, message)
}

// Defect: a call list reads this shard alone, or lists another shard's call twice or without
// the shard it is kept in.
func (s *CallShardSuite) TestACallListHoldsEveryShardsCalls() {
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	agent := s.utils.uuid()
	here := store.Call{ID: s.utils.uuid(), CustomerID: s.customerID(), AgentID: agent, CallType: "default",
		CallID: s.utils.uuid(), Direction: "inbound", StartedAt: at}
	there := store.Call{ID: s.utils.uuid(), CustomerID: s.customerID(), AgentID: agent, CallType: "default",
		CallID: s.utils.uuid(), Direction: "inbound", StartedAt: at.Add(time.Second)}
	s.Require().NoError(s.store.Calls.Start(ctx, &here))
	s.Require().NoError(s.otherStore.Calls.Start(ctx, &there))
	s.Require().NoError(s.otherStore.ShipIndex(ctx, time.Now()))

	var listed []Call
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/calls?agent_id="+agent, nil, &listed))

	regions := map[string]string{}
	for _, each := range listed {
		regions[each.Id] = value(each.Region)
	}
	s.Equal(map[string]string{here.ID: "here", there.ID: "there"}, regions)
	s.Len(listed, 2)
}

// A plan fetch for a bridge another shard parked is not answered here, where the bridge is not.
func (s *CallShardSuite) TestAPlanFetchForABridgeAnotherShardParkedIsLeftForTheVendorToRetry() {
	ctx := context.Background()
	token := s.otherStore.MintToken()
	s.Require().NoError(s.otherStore.CallBridges.Insert(ctx, &store.CallBridge{
		Token: token, CustomerID: s.customerID(), Vendor: "plivo", TrunkURI: "sip:agent@bridge.example.com",
		CallID: s.utils.uuid(), ExpiresAt: time.Now().UTC().Add(time.Minute),
	}))

	status, _ := s.unauthenticatedClient.call(http.MethodGet, "/v1/phone/answer/"+token, nil)

	s.Equal(http.StatusServiceUnavailable, status)
	_, err := s.otherStore.CallBridges.Claim(ctx, token)
	s.NoError(err, "the bridge was spent outside the shard that parked it")
}

// Defect: each shard counts only the calls it placed, so two shards together ring past the
// organization's calls at once.
func (s *CallShardSuite) TestTwoShardsPlacingAtOnceCannotRingPastTheOrganizationsCap() {
	organization := s.utils.uuid()
	atOnce := store.CallsAtOnce{Limit: 3, Ringing: time.Minute}
	var placed atomic.Int64
	var wg sync.WaitGroup
	for _, keeper := range []*outcome.Keeper{s.router.phone.Outcomes(), s.otherPhone.Outcomes()} {
		for range 6 {
			wg.Go(func() {
				_, err := keeper.PlacedWithin(context.Background(), outcome.Call{
					Key: outcome.Key{CustomerID: s.customerID(), CallType: "default", CallID: s.utils.uuid(),
						Local: s.utils.number(), Remote: s.utils.number()},
					Vendor: "telnyx",
				}, organization, &atOnce, nil)
				if err == nil {
					placed.Add(1)
					return
				}
				s.ErrorIs(err, store.ErrCallsAtOnce)
			})
		}
	}
	wg.Wait()

	s.EqualValues(3, placed.Load())
}

// Defect: once both shards shipped, the session list and the agent stats disagree on how many
// sessions there were: one reads this shard alone, or counts the other's twice.
func (s *CallShardSuite) TestTheSessionListAndStatsAgreeOnBothShardsSessionsOnceShipped() {
	s.useApp(s.data.createApp())
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	ids := map[string]bool{}
	for _, into := range []*store.Store{s.store, s.otherStore} {
		session := &store.AgentSession{ID: s.utils.uuid(), CustomerID: s.customerID(), AgentName: "docs",
			State: store.SessionRunning, CreatedAt: at}
		s.Require().NoError(into.Sessions.Upsert(ctx, session))
		s.Require().NoError(into.Responses.Insert(ctx, &store.AgentResponse{ID: s.utils.uuid(), SessionID: session.ID,
			CustomerID: s.customerID(), CreatedAt: at}))
		s.Require().NoError(into.ShipIndex(ctx, at))
		s.Require().NoError(into.ShipStats(ctx, at))
		ids[session.ID] = true
	}

	var page SessionPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/query", SessionQuery{}, &page))
	var stats AgentStats
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/stats/agents?from="+
		url.QueryEscape(at.Add(-time.Hour).Format(time.RFC3339))+"&to="+url.QueryEscape(at.Add(time.Hour).Format(time.RFC3339)), nil, &stats))

	listed := map[string]bool{}
	for _, item := range page.Items {
		listed[item.Id] = true
	}
	s.Equal(ids, listed)
	s.EqualValues(len(ids), stats.Sessions)
}

func (s *CallShardSuite) TestStatsAreShippedFromTheSuitesOwnDatabaseAlone() {
	ctx := context.Background()
	shared, err := store.Open(testDatabase(s.T(), os.Getenv("ROUTER_POSTGRES_DSN")))
	s.Require().NoError(err)
	defer shared.Close() //nolint:errcheck // the error on the way out says nothing
	elsewhere := s.utils.uuid()
	s.Require().NoError(shared.Sessions.Upsert(ctx, &store.AgentSession{ID: s.utils.uuid(), CustomerID: elsewhere,
		AgentName: "docs", State: store.SessionRunning, CreatedAt: time.Now().Add(-30 * time.Minute)}))

	s.Require().NoError(s.store.ShipStats(ctx, time.Now()))

	var shipped int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(ctx,
		"SELECT count(*) FROM shard_concurrency_minute WHERE customer_id = ?", elsewhere).Scan(&shipped))
	s.Zero(shipped, "a session of the shared database was shipped")
}

// ShardRowsSuite covers the rows each shard keeps of its own and ships nowhere, the agent logs
// and a connection's invocations, read through a node of a shard that does not hold them.
type ShardRowsSuite struct {
	RouterSuite

	// other is the node in the other shard, running every session a test here opens.
	other *httptest.Server
}

func TestShardRowsSuite(t *testing.T) {
	runSuite(t, new(ShardRowsSuite))
}

func (s *ShardRowsSuite) SetupSuite() {
	s.shard, s.otherShard = "here", "there"
	s.shards = []string{"here", "there", "gone"}
	s.otherShardApart = true
	s.RouterSuite.SetupSuite()
	s.other = s.otherNode()
}

func (s *ShardRowsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// logged writes a log row of the app's in into's shard, and returns it.
func (s *ShardRowsSuite) logged(into *store.Store, session string) store.AgentLog {
	entry := store.AgentLog{CustomerID: s.customerID(), SessionID: session, Source: "agent", Severity: "info",
		EventType: "turn", Message: s.utils.uuid()}
	s.Require().NoError(into.AgentLogs.Insert(context.Background(), &entry))
	return entry
}

// logs is the page this node answers path with, and the shard it says answered.
func (s *ShardRowsSuite) logs(path string) (AgentLogPage, string) {
	response := s.serverClient.raw(http.MethodGet, path, nil)
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var page AgentLogPage
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&page))
	return page, response.Header.Get(shardHeader)
}

func logMessages(page AgentLogPage) []string {
	messages := make([]string, len(page.Items))
	for i, item := range page.Items {
		messages[i] = item.Message
	}
	return messages
}

// openedThere is a session the node in the other shard opened, once its home is recorded.
func (s *ShardRowsSuite) openedThere() string {
	opened := s.serverClient.on(s.other).createSession(textSession(nil))
	s.Require().Eventually(func() bool {
		home, err := s.store.SessionHomes.Of(context.Background(), s.customerID(), opened.Id)
		return err == nil && home == "there"
	}, settleFor, 10*time.Millisecond, "the session's home was recorded")
	return opened.Id
}

// The rows another shard keeps are not read from here, even with a node of that shard up: the
// caller reads them in that shard's region.
func (s *ShardRowsSuite) TestAnotherShardsRowsAreRefused() {
	id := s.openedThere()
	there := s.logged(s.otherStore, "")
	for _, path := range []string{
		"/v1/agents/logs?session_id=" + id,
		"/v1/agents/logs/stream?session_id=" + id,
		"/v1/agents/logs?region=there",
		"/v1/agents/logs/" + strconv.FormatInt(there.ID, 10) + "?region=there",
		"/v1/agents/connections/" + s.utils.uuid() + "/invocations?region=there",
	} {
		status, payload := s.serverClient.call(http.MethodGet, path, nil)

		s.Equal(http.StatusServiceUnavailable, status, path)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(payload, &answered), path)
		s.Equal(codeShardUnavailable, answered.Error.Code, path)
	}
}

// Defect: the logs read here include another shard's, or X-Shard names a shard that did not answer.
func (s *ShardRowsSuite) TestAnotherShardsLogsAreNotReadHere() {
	there := s.logged(s.otherStore, "")

	local, shard := s.logs("/v1/agents/logs")
	s.NotContains(logMessages(local), there.Message, "another shard's log was read here")
	s.Equal("here", shard)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/logs/"+strconv.FormatInt(there.ID, 10), nil, nil))
}

func (s *ShardRowsSuite) TestARegionNoShardIsNamedIsRefused() {
	for _, path := range []string{"/v1/agents/logs?region=nowhere", "/v1/agents/connections/" + s.utils.uuid() + "/invocations?region=nowhere"} {
		status, message := s.serverClient.failure(http.MethodGet, path, nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Equal(`the region "nowhere" does not exist in this deployment`, message, path)
	}
}

func (s *ShardRowsSuite) TestARegionNoNodeAnswersIsUnavailable() {
	status, payload := s.serverClient.call(http.MethodGet, "/v1/agents/logs?region=gone", nil)

	s.Equal(http.StatusServiceUnavailable, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered))
	s.Equal(codeShardUnavailable, answered.Error.Code)
}

// The logs of a session another shard holds are refused in time while Redis hangs, rather than
// waiting on the directory for a node of that shard.
func (s *ShardRowsSuite) TestASessionsLogsAreRefusedInTimeWhenTheDirectoryHangs() {
	opened := s.serverClient.createSession(textSession(nil))
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)

	started := time.Now()
	status, message := s.serverClient.on(hung).failure(http.MethodGet, "/v1/agents/logs?session_id="+opened.Id, nil)

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(errDirectorySlow.Message, message)
}

// The same for a call another shard holds.
func (s *ShardRowsSuite) TestACallIsRefusedInTimeWhenTheDirectoryHangs() {
	call := s.utils.uuid()
	_, err := s.store.GlobalDB().ExecContext(context.Background(), `
INSERT INTO call_index (shard, id, customer_id, call_type, call_id, agent_id, direction, started_at, changed_at)
VALUES ('here', ?, ?, 'default', ?, 'agent', 'inbound', ?, now())`, call, s.customerID(), s.utils.uuid(), time.Now().UTC())
	s.Require().NoError(err)
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)

	started := time.Now()
	status, message := s.serverClient.on(hung).failure(http.MethodGet, "/v1/agents/calls/"+call, nil)

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(errDirectorySlow.Message, message)
}

// invocations is the ids of the calls this node lists of a connection, and the shard it says
// answered.
func (s *ShardRowsSuite) invocations(path string) ([]string, string) {
	response := s.serverClient.raw(http.MethodGet, path, nil)
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var page ConnectionInvocationPage
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&page))
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		ids[i] = item.ID
	}
	return ids, response.Header.Get(shardHeader)
}

// Defect: a connection's calls read here include another shard's, or X-Shard names a shard that
// did not answer.
func (s *ShardRowsSuite) TestAnotherShardsInvocationsAreNotListedHere() {
	ctx := context.Background()
	connectorID := "custom_sharded" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte("id: " + connectorID + "\nrevision: 1\nname: Sharded\n" +
		"endpoints:\n  api_base: https://api.example.com\nschemes: [bearer]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	connection := &store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: connectorID,
		OwnerType: store.OwnerApp, AuthScheme: bearer.Name, DefinitionRevision: 1}
	s.Require().NoError(s.store.ConnectorConnections.Insert(ctx,
		core.Registry{Schemes: map[string]core.Scheme{bearer.Name: bearer.New()}}, connection))
	there := store.ConnectorInvocation{CustomerID: s.customerID(), ConnectionID: connection.ID, ConnectorID: connectorID,
		Tool: "search", StartedAt: time.Now()}
	s.Require().NoError(s.otherStore.ConnectorInvocations.Insert(ctx, &there))
	path := "/v1/agents/connections/" + connection.ID + "/invocations"

	local, shard := s.invocations(path)
	s.NotContains(local, there.ID, "another shard's call was read here")
	s.Equal("here", shard)
}

// A call another shard answered is its customer's here too: another customer's call is not routed
// into it, nor a session opened under its id, and its own customer's are.
func (s *CallShardSuite) TestACallAnotherShardAnsweredIsItsCustomersHereToo() {
	arrived := func(customer string) string {
		call := s.utils.uuid()
		s.otherPhone.OpenLeg(context.Background(), routing.Owner{CustomerID: customer}, store.CallLeg{
			CallType: "agent", CallID: call, StreamSessionID: "stream-" + call, Vendor: "twilio", Direction: store.Inbound,
			LocalNumber: s.utils.number(), RemoteNumber: s.utils.number(), DialedAt: time.Now().Add(-time.Minute),
		}, true)
		return call
	}
	e164 := s.utils.number()
	s.Require().NoError(s.store.PhoneNumbers.Insert(context.Background(), &store.PhoneNumber{
		E164: e164, Vendor: "twilio", Country: "US", CustomerID: s.customerID(), PurchasedAt: time.Now().UTC(),
	}))
	callInto := func(session string) (int, string) {
		status, payload := s.serverClient.call(http.MethodPost, "/v1/phone/calls", PlaceCallRequest{
			From: e164, To: "+15550001111", SessionId: &session,
		})
		return status, string(payload)
	}
	theirs, mine := arrived("customer-"+s.utils.uuid()), arrived(s.customerID())

	status, payload := callInto(theirs)
	s.Equal(http.StatusConflict, status, payload)
	s.Contains(payload, "the session_id is already in use")
	s.Equal(http.StatusConflict, s.serverClient.do(http.MethodPost, "/v1/agents/sessions", textSession(&theirs), nil))
	status, payload = callInto(mine)
	s.Equal(http.StatusServiceUnavailable, status, payload)
	s.Contains(payload, "call_not_confirmed")
	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/sessions", textSession(&mine), nil))
}
