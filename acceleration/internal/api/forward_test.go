//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// ForwardedSessionSuite covers what is asked of a session over HTTP when the request does
// not land on the node running the conversation.
//
// Every session a test here opens is opened on the other node and then asked about on the
// suite's own, which is what a load balancer with no reason to prefer either produces
// about half the time.
type ForwardedSessionSuite struct {
	RouterSuite

	// other is the node running every session a test here opens.
	other *httptest.Server
	// logged is what the suite's own node logs.
	logged *lockedLog
}

func TestForwardedSessionSuite(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() { forgetCleanups(t) })
	testenv.RunParallelSuite(t, 4, func(int) *ForwardedSessionSuite {
		return new(ForwardedSessionSuite)
	})
}

func (s *ForwardedSessionSuite) SetupSuite() {
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
	s.other = s.otherNode()
}

func (s *ForwardedSessionSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ForwardedSessionSuite) TestASessionIsReadBackFromANodeThatIsNotRunningIt() {
	opened := s.onTheOtherNode(CreateSessionRequest{})

	read := s.serverClient.getSession(opened.Id)

	// The session keeps no row, so there is nothing here to answer from: this is the
	// running conversation or it is a 404.
	s.Equal(opened.Id, read.Id)
	s.Equal(opened.Llm, read.Llm)
}

func (s *ForwardedSessionSuite) TestASessionIsToldToAnswerFromANodeThatIsNotRunningIt() {
	answer := s.utils.uuid()
	opened := s.onTheOtherNode(CreateSessionRequest{
		Llm: pointerTo("echo/echo-model"), ConfigId: s.data.instructedAgent(answer),
	})
	// Watched from here too, which the relay serves. What is under test is that the
	// request to answer reached the conversation, and the answer is where that shows.
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "hello"}, nil))

	answered := s.await(watching, "responded")
	s.Contains(answered["text"], answer, "the conversation never heard what it was asked")
}

// Deleting is the operation that used to do damage from the wrong node: the row says the
// session is the caller's, so it was authorized here, and then the rows, the turns and
// what the session remembered were deleted while the node running it carried on against
// them. So this is recorded rather than incognito, which is what gives it rows to lose.
func (s *ForwardedSessionSuite) TestDeletingASessionFromAnotherNodeEndsItWhereItIsRunning() {
	opened := s.serverClient.on(s.other).createSession(CreateSessionRequest{
		Llm: pointerTo("llm-flow"),
	})

	s.serverClient.deleteSession(opened.Id)

	status, _ := s.serverClient.on(s.other).call(
		http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)
	s.Equal(http.StatusNotFound, status, "the conversation outlived the rows it was writing")
}

func (s *ForwardedSessionSuite) TestASessionNoNodeIsRunningIsAnsweredHere() {
	unknown := s.utils.uuid()
	status, message := s.serverClient.failure(
		http.MethodGet, "/v1/agents/sessions/"+unknown, nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the session with ID "`+unknown+`" does not exist`, message)
}

// Who may touch a session is decided by the node running it, so this is the test that the
// node taking the request is not the one trusted to have asked.
func (s *ForwardedSessionSuite) TestAnotherAppCannotReachASessionOnAnotherNode() {
	opened := s.onTheOtherNode(CreateSessionRequest{})

	status, _ := s.data.backendOfAnotherApp().call(
		http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)

	s.Equal(http.StatusNotFound, status, "a stranger is not told the id is real")
}

// A message arriving where the conversation is not used to find nothing running and be
// handed to a worker, which is a second agent writing into a conversation the first is
// already answering in.
func (s *ForwardedSessionSuite) TestAMessageArrivingOnTheWrongNodeIsAnsweredByTheOneRunningTheConversation() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there?"
	// A message in writing is answered off the call rather than through a turn, so where
	// it shows is the model being asked rather than anything a watcher is sent.
	s.onTheOtherNode(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"),
	})
	worker, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	defer release()

	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond,
		"the message never reached the conversation on the node running it")
	// Whether to hand this to a worker was settled before the delivery was answered, so
	// there is nothing left to wait for.
	select {
	case message := <-worker.Messages():
		s.Failf("a second agent was started", "%s was given to a worker as well", message.ChannelID)
	default:
	}
}

// A message on a channel stamped with its customer reaches the node running that customer's
// conversation, though another customer has since said it runs a session writing as the agent.
func (s *ForwardedSessionSuite) TestAMessageReachesTheNodeOfTheChannelsCustomerThoughAnotherWritesAsItsAgent() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	s.onTheOtherNode(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model")})
	s.heldWhereNothingAnswers("another-customer", s.utils.uuid(), channel, "")

	stamped := fmt.Sprintf(`{%q: %q}`, conversation.CustomerField, s.customerID())
	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, stamped, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond,
		"the message went to the node of the customer that wrote as the agent last")
}

// The same for a channel stamped with no customer, which the config it names says is whose.
func (s *ForwardedSessionSuite) TestAMessageReachesTheNodeOfTheCustomerWhoseConfigTheChannelNames() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	config := s.data.instructedAgent("answer whatever is asked")
	s.onTheOtherNode(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model")})
	s.heldWhereNothingAnswers("another-customer", s.utils.uuid(), channel, "")

	named := fmt.Sprintf(`{%q: %q}`, ConfigField, *config)
	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, named, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond,
		"the message went to the node of the customer that wrote as the agent last")
}

// A message on a channel that names no customer, which sessions of two customers write in on
// other nodes, is answered by neither: nothing says whose it is.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerOnAChannelTwoCustomersWriteInIsAnsweredByNeither() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	s.onTheOtherNode(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model")})
	s.data.backendOfAnotherApp().on(s.otherNode()).createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})

	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Never(func() bool { return s.wasAsked(written) }, time.Second, 10*time.Millisecond,
		"one of the customers' sessions answered a message nothing says is theirs")
}

// The same when the message lands on the node running one of the two: that session is no more
// the channel's than the other.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerLandingBesideOneOfTwoCustomersWritingInItIsAnsweredByNeither() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	s.onTheOtherNode(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model")})
	s.data.backendOfAnotherApp().createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})

	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Never(func() bool { return s.wasAsked(written) }, time.Second, 10*time.Millisecond,
		"the session where the message landed answered a message nothing says is its customer's")
}

// A session that ended here leaves its claim on the agent behind until it lapses, and is no
// second customer writing in the channel: the session still running here answers.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredHereThoughAnotherCustomersSessionEndedHere() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	another := s.data.backendOfAnotherApp()
	ended := another.createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})
	another.stopSession(ended.Id)
	s.serverClient.createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})

	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond, "the session running here was asked nothing")
}

// The customer of the session running here writing as the agent on another node too is no second
// customer writing in the channel: the session here answers.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredHereThoughItsCustomerWritesElsewhereToo() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	s.serverClient.createSession(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true)})
	// Second, so the claim by customer and app names the other node.
	s.onTheOtherNode(CreateSessionRequest{AgentId: &channel, Llm: pointerTo("vision/vision-model")})

	s.Require().Equal(http.StatusOK, s.signedly("/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond, "the customer's session here was asked nothing")
}

// A directory that cannot be read says nobody writes as the agent elsewhere, as forwardedMessage
// answers here when it cannot find the node: the session running where the message landed
// answers it.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredHereWhenTheDirectoryCannotBeRead() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = s.unreadableDirectory() })
	s.serverClient.on(unread).createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})

	s.Require().Equal(http.StatusOK, s.signedlyOn(unread, "/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond, "the session where the message landed was asked nothing")
}

// The same when Redis hangs rather than fails: the message is not held up by it.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredHereInTimeWhenTheDirectoryHangs() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	proxy, redis := newRedisProxy(s.T())
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = s.directoryOver(redis, "here") })
	unread.Client().Timeout = 10 * time.Second
	s.serverClient.on(unread).createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})
	proxy.hung.Store(true)

	started := time.Now()
	s.Require().Equal(http.StatusOK, s.signedlyOn(unread, "/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond, "the session where the message landed was asked nothing")
}

// The same while another read of the directory, which has no limit, dials the connection this one
// waits for, and what asked the directory ends with that dial.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredHereInTimeWhileAnotherReadDialsTheHungDirectory() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	proxy, redis := newRedisProxy(s.T())
	directory := s.directoryOver(redis, "here")
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = directory })
	unread.Client().Timeout = 10 * time.Second
	s.serverClient.on(unread).createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})
	proxy.hung.Store(true)
	proxy.stop()
	proxy.down.Store(false)
	reading, stop := context.WithCancel(s.T().Context())
	defer stop()
	var others sync.WaitGroup
	others.Go(func() { _, _ = directory.Node(reading, "another-customer", "no-session") })
	s.Require().Eventually(func() bool {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return len(proxy.conns) > 0
	}, settleFor, time.Millisecond, "nothing dials the directory")

	started := time.Now()
	s.Require().Equal(http.StatusOK, s.signedlyOn(unread, "/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Require().Eventually(func() bool { return s.wasAsked(written) },
		settleFor, 10*time.Millisecond, "the session where the message landed was asked nothing")
	stop()
	proxy.stop()
	s.Eventually(func() bool {
		var running bytes.Buffer
		s.NoError(pprof.Lookup("goroutine").WriteTo(&running, 2))
		return !strings.Contains(running.String(), "writesElsewhere.func")
	}, settleFor, 10*time.Millisecond, "what asked the directory is still running")
	others.Wait()
}

// A directory that is slow to answer is waited for: the other customer's session it names still
// keeps the one here from answering.
func (s *ForwardedSessionSuite) TestAMessageNamingNoCustomerIsAnsweredByNeitherThoughTheDirectoryIsSlow() {
	channel, written := "chat-"+s.utils.uuid(), "is anybody there? "+s.utils.uuid()
	proxy, redis := newRedisProxy(s.T())
	slow, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = s.directoryOver(redis, "here") })
	s.directoryOver(redis, "elsewhere").Hold(s.T().Context(), "another-customer", 0, s.utils.uuid(), channel, "")
	s.serverClient.on(slow).createSession(CreateSessionRequest{
		AgentId: &channel, Llm: pointerTo("vision/vision-model"), Incognito: pointerTo(true),
	})
	proxy.lag.Store(int64(700 * time.Millisecond))

	s.Require().Equal(http.StatusOK, s.signedlyOn(slow, "/v1/chat/hooks/stream", writtenTo(channel, `{}`, written)))

	s.Never(func() bool { return s.wasAsked(written) }, time.Second, 10*time.Millisecond,
		"the session where the message landed answered before the directory did")
}

// A request about a session that does not run here is refused in time while Redis hangs. If this
// node answered it instead, the caller would be told the session does not exist.
func (s *ForwardedSessionSuite) TestASessionRequestIsRefusedInTimeWhenTheDirectoryHangs() {
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)

	started := time.Now()
	status, answered := s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/sessions/"+s.utils.uuid(), nil)

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectorySlow.Message)
}

// The same while another read of the directory, which has no limit, dials the connection this one
// waits for: the Redis client has every caller wait for that dial, whatever their own context says.
func (s *ForwardedSessionSuite) TestASessionRequestIsRefusedInTimeWhileAnotherReadDialsTheHungDirectory() {
	proxy, hung, asOtherNode := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)
	proxy.stop()
	proxy.down.Store(false)
	reading, stop := context.WithCancel(s.T().Context())
	defer stop()
	var others sync.WaitGroup
	others.Go(func() { _, _ = asOtherNode.Node(reading, "another-customer", "no-session") })
	s.Require().Eventually(func() bool {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return len(proxy.conns) > 0
	}, settleFor, time.Millisecond, "nothing dials the directory")

	started := time.Now()
	status, answered := s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/sessions/"+s.utils.uuid(), nil)

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectorySlow.Message)
	stop()
	proxy.stop()
	others.Wait()
}

// The same for an answer to a call held for approval, which names a conversation.
func (s *ForwardedSessionSuite) TestAnApprovalIsRefusedInTimeWhenTheDirectoryHangs() {
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)
	body, err := json.Marshal(anApproval)
	s.Require().NoError(err)

	started := time.Now()
	status, answered := s.sent(s.serverClient.on(hung), http.MethodPost, approvalsIn("messaging:"+s.utils.uuid()), bytes.NewReader(body))

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectorySlow.Message)
}

// The same for a read of another region's rows, which asks the directory for a node of that region.
func (s *ForwardedSessionSuite) TestARegionsLogsAreRefusedInTimeWhenTheDirectoryHangs() {
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil, func(options *Options) { options.Shards = []string{"there"} })
	proxy.hung.Store(true)

	started := time.Now()
	status, answered := s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/logs?region=there", nil)

	s.Less(time.Since(started), 1500*time.Millisecond)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectorySlow.Message)
}

// A request refused because the directory hangs leaves a warning that names what it was about, as
// one the directory failed to answer does.
func (s *ForwardedSessionSuite) TestARefusalOnAHungDirectoryIsLoggedWithTheSessionItNames() {
	logged := &lockedLog{}
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil,
		func(options *Options) { options.Logger = slog.New(slog.NewTextHandler(logged, nil)) })
	proxy.hung.Store(true)
	id := s.utils.uuid()

	status, _ := s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/sessions/"+id, nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(logged.String(), logSessionNodeUnknown)
	s.Contains(logged.String(), id)
}

func (s *ForwardedSessionSuite) TestARefusalOnAHungDirectoryIsLoggedWithTheConversationItNames() {
	logged := &lockedLog{}
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil,
		func(options *Options) { options.Logger = slog.New(slog.NewTextHandler(logged, nil)) })
	proxy.hung.Store(true)
	body, err := json.Marshal(anApproval)
	s.Require().NoError(err)
	conversation := "messaging:" + s.utils.uuid()

	status, _ := s.sent(s.serverClient.on(hung), http.MethodPost, approvalsIn(conversation), bytes.NewReader(body))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(logged.String(), logApprovalNodeUnknown)
	s.Contains(logged.String(), conversation)
}

func (s *ForwardedSessionSuite) TestARefusalOnAHungDirectoryIsLoggedWithTheShardItNames() {
	logged := &lockedLog{}
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil, func(options *Options) {
		options.Shards = []string{"there"}
		options.Logger = slog.New(slog.NewTextHandler(logged, nil))
	})
	proxy.hung.Store(true)

	status, _ := s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/logs?region=there", nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(logged.String(), logShardNodeUnknown)
	s.Contains(logged.String(), "shard=there")
}

// A read of another region's rows is refused with the same 503 when the directory cannot be read.
func (s *ForwardedSessionSuite) TestARegionsLogsAreRefusedWhenTheDirectoryCannotBeRead() {
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(options *Options) {
		options.Directory = s.unreadableDirectory()
		options.Shards = []string{"there"}
	})

	status, answered := s.sent(s.serverClient.on(unread), http.MethodGet, "/v1/agents/logs?region=there", nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectoryUnread.Message)
}

// A request about a session another node runs is refused when the directory cannot be read. If this node answered
// it instead, the caller would be told the session does not exist.
func (s *ForwardedSessionSuite) TestASessionRequestIsRefusedWhenTheDirectoryCannotBeRead() {
	opened := s.onTheOtherNode(CreateSessionRequest{})
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = s.unreadableDirectory() })

	status, answered := s.sent(s.serverClient.on(unread), http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectoryUnread.Message)
}

// The same for an answer to a call held for approval, which names a conversation.
func (s *ForwardedSessionSuite) TestAnApprovalIsRefusedWhenTheDirectoryCannotBeRead() {
	unread, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(options *Options) { options.Directory = s.unreadableDirectory() })
	body, err := json.Marshal(anApproval)
	s.Require().NoError(err)

	status, answered := s.sent(s.serverClient.on(unread), http.MethodPost, approvalsIn("messaging:"+s.utils.uuid()), bytes.NewReader(body))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Contains(answered, errDirectoryUnread.Message)
}

// Many requests at once on a hung directory each get the refusal in time, and no read of the directory
// stays behind once its bound has passed. The test catches a read that no cancellation reaches, such as
// one given a context cut loose from the request's cancellation.
func (s *ForwardedSessionSuite) TestRequestsOnAHungDirectoryLeaveNoReadBehind() {
	proxy, hung, _ := s.nodeOverProxiedDirectory(s.other, nil)
	proxy.hung.Store(true)

	const callers = 40
	statuses := make([]int, callers)
	started := time.Now()
	var all sync.WaitGroup
	for i := range callers {
		all.Go(func() {
			statuses[i], _ = s.sent(s.serverClient.on(hung), http.MethodGet, "/v1/agents/sessions/"+s.utils.uuid(), nil)
		})
	}
	all.Wait()

	s.Less(time.Since(started), 2500*time.Millisecond)
	for _, status := range statuses {
		s.Equal(http.StatusServiceUnavailable, status)
	}
	s.Eventually(func() bool { return readsInFlight() == 0 }, 3*time.Second, 50*time.Millisecond,
		"reads of the directory still in flight after their bound")
}

// readsInFlight is how many goroutines are inside a bounded read of the directory.
func readsInFlight() int {
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	return strings.Count(stacks.String(), "api.inDirectoryTime[")
}

// A directory that is slow to answer is waited for: the request still reaches the node running the
// session.
func (s *ForwardedSessionSuite) TestASessionIsReadBackThroughANodeWhoseDirectoryIsSlow() {
	opened := s.onTheOtherNode(CreateSessionRequest{})
	proxy, slow, asOtherNode := s.nodeOverProxiedDirectory(s.other, nil)
	asOtherNode.Hold(s.T().Context(), s.customerID(), 0, opened.Id, "", "")
	proxy.lag.Store(int64(700 * time.Millisecond))

	read := s.serverClient.on(slow).getSession(opened.Id)

	s.Equal(opened.Id, read.Id)
}

// A channel stamped with its customer is answered in the hook's app: that customer's session
// writing as the agent in another app is not where the message goes, and with nothing of theirs
// running in this app, their worker here is handed it.
func (s *ForwardedSessionSuite) TestAMessageStampedWithItsCustomerIsNotCarriedToTheirSessionInAnotherApp() {
	channel := "chat-" + s.utils.uuid()
	config := s.data.instructedAgent("answer whatever is asked")
	// Another customer writing as the agent in this app is what has the stamp read at all.
	s.heldWhereNothingAnswers("another-customer", s.utils.uuid(), channel, "")
	s.heldInWhereNothingAnswers(streamAppID(), s.customerID(), s.utils.uuid(), channel, "")
	worker, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 1})
	defer release()

	stamped := fmt.Sprintf(`{%q: %q, %q: %q}`, conversation.CustomerField, s.customerID(), ConfigField, *config)
	s.Require().Equal(http.StatusOK,
		s.signedly("/v1/chat/hooks/stream", writtenTo(channel, stamped, "is anybody there?")))

	select {
	case message := <-worker.Messages():
		s.Equal(channel, message.ChannelID)
	case <-time.After(settleFor):
		s.Fail("the message was carried to the customer's session in another app")
	}
}

// Two customers in Stream apps of their own may each run a session of one id, each on a node of
// its own: a request reaches the session of the caller's own customer, wherever it lands.
func (s *ForwardedSessionSuite) TestARequestReachesTheSessionOfTheCallersCustomerOfAnIdTwoRun() {
	id := s.utils.uuid()
	other := s.backendInAppOfItsOwn()
	mine := s.serverClient.createSession(CreateSessionRequest{Id: &id, Incognito: pointerTo(true), Llm: pointerTo("llm-flow")})
	theirs := other.on(s.other).createSession(CreateSessionRequest{Id: &id, Incognito: pointerTo(true), Llm: pointerTo("echo/echo-model")})
	third := s.otherNode()

	s.Equal(theirs.Llm, other.getSession(id).Llm, "landing on the node running the other customer's")
	s.Equal(mine.Llm, s.serverClient.on(s.other).getSession(id).Llm, "landing on the node running the other customer's")
	s.Equal(theirs.Llm, other.on(third).getSession(id).Llm, "landing on a node running neither")
	s.Equal(mine.Llm, s.serverClient.on(third).getSession(id).Llm, "landing on a node running neither")
}

// A request with no credentials is answered here, with its 401, and not carried to the node
// running the session: from a node that cannot be reached it would be a 503, which tells a
// stranger the session is live.
func (s *ForwardedSessionSuite) TestARequestWithNoCredentialsIsRefusedHereRatherThanCarried() {
	id := s.utils.uuid()
	s.heldWhereNothingAnswers(s.customerID(), id, "", "")
	path := "/v1/agents/sessions/" + id

	s.Require().Equal(http.StatusServiceUnavailable, s.serverClient.do(http.MethodGet, path, nil, nil),
		"the customer's own request is carried to the node, which cannot be reached")
	s.Equal(http.StatusUnauthorized, s.unauthenticatedClient.do(http.MethodGet, path, nil, nil))
}

// The same for an answer to a call held for approval, which names a conversation, not a session.
func (s *ForwardedSessionSuite) TestAnApprovalWithNoCredentialsIsRefusedHereRatherThanCarried() {
	cid := "messaging:" + s.utils.uuid()
	s.heldWhereNothingAnswers(s.customerID(), s.utils.uuid(), "", cid)
	path := approvalsIn(cid)

	s.Require().Equal(http.StatusServiceUnavailable, s.serverClient.do(http.MethodPost, path, anApproval, nil),
		"the customer's own answer is carried to the node, which cannot be reached")
	s.Equal(http.StatusUnauthorized, s.unauthenticatedClient.do(http.MethodPost, path, anApproval, nil))
}

// Another customer saying since that it answers in a conversation of the same cid does not move
// where the caller's answer goes. Carried to the caller's node, which cannot be reached, it is a
// 503.
func (s *ForwardedSessionSuite) TestAnApprovalIsCarriedToTheCallersNodeThoughAnotherCustomerHoldsItsCid() {
	cid := "messaging:" + s.utils.uuid()
	s.heldWhereNothingAnswers(s.customerID(), s.utils.uuid(), "", cid)
	s.nodeDirectory(s.server, s.shard, slog.New(slog.DiscardHandler)).
		Hold(s.T().Context(), "another-customer", 0, s.utils.uuid(), "", cid)

	s.Equal(http.StatusServiceUnavailable, s.serverClient.do(http.MethodPost, approvalsIn(cid), anApproval, nil),
		"answered on the node of the customer that held the cid last")
}

// Another customer's session answering here in a conversation of the same cid is no reason to
// answer the caller here.
func (s *ForwardedSessionSuite) TestAnApprovalIsCarriedPastAnotherCustomersSessionInItsCid() {
	theirs := s.data.backendOfAnotherApp().createSession(CreateSessionRequest{Llm: pointerTo("llm-flow")})
	s.Require().NotNil(theirs.ConversationId)
	cid := *theirs.ConversationId
	s.heldWhereNothingAnswers(s.customerID(), s.utils.uuid(), "", cid)

	s.Equal(http.StatusServiceUnavailable, s.serverClient.do(http.MethodPost, approvalsIn(cid), anApproval, nil),
		"answered here, where only the other customer's session runs")
}

// A body is taken and refused by a node that forwards it as by the node running the session.
func (s *ForwardedSessionSuite) TestAQuestionOfTheMostItsOperationReadsIsCarried() {
	opened := s.onTheOtherNode(CreateSessionRequest{Llm: pointerTo("echo/echo-model")})

	status, answered := s.sentOfSize("/v1/agents/sessions/"+opened.Id+"/respond", 12<<20-1)

	s.Equal(http.StatusNoContent, status, answered)
}

func (s *ForwardedSessionSuite) TestAQuestionOverTheMostItsOperationReadsIsRefusedAsTheOwnerRefusesIt() {
	opened := s.onTheOtherNode(CreateSessionRequest{Llm: pointerTo("echo/echo-model")})

	s.refusedAsTooLarge("/v1/agents/sessions/"+opened.Id+"/respond", 12<<20)
	s.Regexp(`msg="served a request".* path=/v1/agents/sessions/`+opened.Id+`/respond status=413 .*code=payload_too_large`, s.logged.String())
}

func (s *ForwardedSessionSuite) TestALineToSpeakIsHeldToTheLimitOfItsOwnOperation() {
	opened := s.onTheOtherNode(CreateSessionRequest{Llm: pointerTo("echo/echo-model")})
	path := "/v1/agents/sessions/" + opened.Id + "/say"

	owner, _ := s.sentOfSizeTo(s.serverClient.on(s.other), path, 1<<20-1)
	status, answered := s.sentOfSize(path, 1<<20-1)

	s.Equal(owner, status, answered)
	s.NotEqual(http.StatusRequestEntityTooLarge, status)
	s.refusedAsTooLarge(path, 1<<20)
}

func (s *ForwardedSessionSuite) TestAnApprovalIsHeldToTheLimitOfItsOwnOperation() {
	cid := "messaging:" + s.utils.uuid()
	s.heldWhereNothingAnswers(s.customerID(), s.utils.uuid(), "", cid)

	carried, _ := s.sentOfSize(approvalsIn(cid), 1<<20-1)
	refused, _ := s.sentOfSize(approvalsIn(cid), 1<<20)

	s.Equal(http.StatusServiceUnavailable, carried, "carried to a node that cannot be reached")
	s.Equal(http.StatusRequestEntityTooLarge, refused)
}

// A caller that sends on without a length is answered once the limit is past, with the rest unread.
func (s *ForwardedSessionSuite) TestABodyOfNoStatedLengthIsReadNoFurtherThanItsOperationReadsIt() {
	opened := s.onTheOtherNode(CreateSessionRequest{Llm: pointerTo("echo/echo-model")})
	body := &spaces{}

	status, answered := s.sent(s.serverClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/say", body)

	s.Equal(http.StatusRequestEntityTooLarge, status, answered)
	s.Less(body.read.Load(), int64(16<<20), "the body was read past its limit and the sockets' buffers")
}

func (s *ForwardedSessionSuite) TestABodyNotSentInTimeIsRefusedAsTheOwnerRefusesIt() {
	opened := s.onTheOtherNode(CreateSessionRequest{Llm: pointerTo("echo/echo-model")})
	path := "/v1/agents/sessions/" + opened.Id + "/say"
	unfinished := func() io.Reader {
		reader, writer := io.Pipe()
		ended := time.AfterFunc(20*time.Second, func() { _ = writer.CloseWithError(io.ErrUnexpectedEOF) })
		s.T().Cleanup(func() { ended.Stop(); _ = writer.Close() })
		return reader
	}

	ownerStatus, owner := s.sent(s.serverClient.on(s.other), http.MethodPost, path, unfinished())
	status, answered := s.sent(s.serverClient, http.MethodPost, path, unfinished())

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ownerStatus, status)
	s.Equal(owner, answered)
}

func (s *ForwardedSessionSuite) TestABodySentToAReadDoesNotRefuseIt() {
	opened := s.onTheOtherNode(CreateSessionRequest{})
	path := "/v1/agents/sessions/" + opened.Id

	owner, _ := s.sent(s.serverClient.on(s.other), http.MethodGet, path, strings.NewReader(strings.Repeat(" ", 2<<20)))
	status, answered := s.sent(s.serverClient, http.MethodGet, path, strings.NewReader(strings.Repeat(" ", 2<<20)))

	s.Equal(http.StatusOK, owner)
	s.Equal(http.StatusOK, status, answered)
}

func (s *ForwardedSessionSuite) TestABodySentToAReadThatDoesNotArriveInTimeDoesNotRefuseIt() {
	id, carried := s.heldByANodeThatAnswers(0)

	status, _ := s.sent(s.serverClient, http.MethodGet, "/v1/agents/sessions/"+id, s.slowly(9*time.Second, false))

	s.Equal(http.StatusTeapot, status)
	s.Equal(arrived{}, s.carried(carried))
}

// A body over the default bound to an operation that takes none is left out whole, and so is its
// length.
func (s *ForwardedSessionSuite) TestABodyLeftOutIsNotSaidToBeThere() {
	id, carried := s.heldByANodeThatAnswers(0)

	s.sent(s.serverClient, http.MethodGet, "/v1/agents/sessions/"+id, strings.NewReader(strings.Repeat(" ", 2<<20)))

	s.Equal(arrived{declared: "0"}, s.carried(carried))
}

func (s *ForwardedSessionSuite) TestAnOperationThisNodeDoesNotHaveIsCarriedWithItsBody() {
	s.carriesItsBody(http.MethodPost, "/newop")
}

func (s *ForwardedSessionSuite) TestAMethodThisNodeDoesNotServeIsCarriedWithItsBody() {
	s.carriesItsBody(http.MethodPut, "/say")
}

func (s *ForwardedSessionSuite) TestATrailingSlashIsCarriedWithItsBody() {
	s.carriesItsBody(http.MethodPost, "/say/")
}

func (s *ForwardedSessionSuite) TestAnOperationThatTakesNoBodyHereIsCarriedWithTheOneSent() {
	s.carriesItsBody(http.MethodPost, "/interrupt")
}

func (s *ForwardedSessionSuite) TestAnOperationThisNodeDoesNotHaveIsHeldToTheDefaultLimit() {
	id, carried := s.heldByANodeThatAnswers(0)
	path := "/v1/agents/sessions/" + id + "/newop"

	most, _ := s.sentOfSize(path, 1<<20-1)
	over, _ := s.sentOfSize(path, 1<<20)

	s.Equal(http.StatusTeapot, most)
	s.Equal(http.StatusRequestEntityTooLarge, over)
	s.Equal(arrived{declared: "1048575", bytes: 1<<20 - 1}, s.carried(carried))
}

func (s *ForwardedSessionSuite) TestAnOperationThisNodeDoesNotHaveWaitsForItsBodyForTheDefaultTime() {
	id, _ := s.heldByANodeThatAnswers(0)

	status, _ := s.sent(s.serverClient, http.MethodPost, "/v1/agents/sessions/"+id+"/newop", s.slowly(9*time.Second, false))

	s.Equal(http.StatusBadRequest, status)
}

// carriesItsBody checks a request of 16 bytes to operation arrives whole at the other node.
func (s *ForwardedSessionSuite) carriesItsBody(method, operation string) {
	id, carried := s.heldByANodeThatAnswers(0)

	status, answered := s.sent(s.serverClient, method, "/v1/agents/sessions/"+id+operation, strings.NewReader(`{"text":"hello"}`))

	s.Equal(http.StatusTeapot, status, answered)
	s.Equal(arrived{declared: "16", bytes: 16}, s.carried(carried))
}

// A question is given its own operation's time to arrive, which is longer than the default.
func (s *ForwardedSessionSuite) TestAQuestionThatArrivesSlowlyIsCarried() {
	id, _ := s.heldByANodeThatAnswers(0)

	status, answered := s.sent(s.serverClient, http.MethodPost, "/v1/agents/sessions/"+id+"/respond", s.slowly(9*time.Second, true))

	s.Equal(http.StatusTeapot, status, answered)
}

// The other node is given its time from when the body is read.
func (s *ForwardedSessionSuite) TestABodySlowerThanTheOtherNodesTimeIsCarried() {
	s.router.forwardTimeout = 2 * time.Second
	s.T().Cleanup(func() { s.router.forwardTimeout = forwardTimeout })
	id, _ := s.heldByANodeThatAnswers(0)

	status, answered := s.sent(s.serverClient, http.MethodPost, "/v1/agents/sessions/"+id+"/respond", s.slowly(4*time.Second, true))

	s.Equal(http.StatusTeapot, status, answered)
}

// slowly is a body of 1 KiB a second for as long, that ends then or, when it does not, is cut off.
func (s *ForwardedSessionSuite) slowly(taking time.Duration, ends bool) io.Reader {
	reader, writer := io.Pipe()
	go func() {
		for until := time.Now().Add(taking); time.Now().Before(until); time.Sleep(time.Second) {
			if _, err := writer.Write(make([]byte, 1<<10)); err != nil {
				return
			}
		}
		if ends {
			_ = writer.Close()
			return
		}
		_ = writer.CloseWithError(io.ErrUnexpectedEOF)
	}()
	s.T().Cleanup(func() { _ = reader.Close() })
	return reader
}

func (s *ForwardedSessionSuite) TestAChangeToASessionIsCarriedWithItsBody() {
	opened := s.serverClient.on(s.other).createSession(CreateSessionRequest{Llm: pointerTo("llm-flow")})

	updated := s.serverClient.updateSession(opened.Id, UpdateSessionRequest{Title: pointerTo("renamed")})

	s.Equal(pointerTo("renamed"), updated.Title)
}

// A body cut short of its stated length is not carried, though what came of it would be read.
func (s *ForwardedSessionSuite) TestABodyCutShortIsNotCarried() {
	id, carried := s.heldByANodeThatAnswers(0)
	connection, err := net.Dial("tcp", s.server.Listener.Addr().String())
	s.Require().NoError(err)
	defer connection.Close()
	request, err := http.NewRequest(http.MethodPost, s.serverClient.requestURL(s.server.URL, "/v1/agents/sessions/"+id+"/say"), nil)
	s.Require().NoError(err)
	request.Header = s.serverClient.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	head := &bytes.Buffer{}
	s.Require().NoError(request.Header.Write(head))

	_, err = fmt.Fprintf(connection, "POST %s HTTP/1.1\r\nHost: router\r\nContent-Length: 100\r\n%s\r\n%s",
		request.URL.RequestURI(), head, `{"text":"hello"}`)
	s.Require().NoError(err)
	s.Require().NoError(connection.(*net.TCPConn).CloseWrite())
	s.Require().NoError(connection.SetReadDeadline(time.Now().Add(settleFor)))
	answered, err := io.ReadAll(connection)

	s.Require().NoError(err)
	s.Contains(string(answered), "500 Internal Server Error")
	s.Empty(carried)
}

// The time a body is given to arrive does not end a request the other node is longer about.
func (s *ForwardedSessionSuite) TestARequestTheOtherNodeIsLongAboutIsAnswered() {
	id, carried := s.heldByANodeThatAnswers(7 * time.Second)

	// net/http reads on for the caller's hanging up, at once when there is no body.
	status, _ := s.sent(s.serverClient, http.MethodPost, "/v1/agents/sessions/"+id+"/say", http.NoBody)

	s.Equal(http.StatusTeapot, status)
	s.Len(carried, 1)
}

func (s *ForwardedSessionSuite) TestACallerThatHangsUpEndsWhatItAsked() {
	for _, body := range []string{"", `{"text":"hello"}`} {
		began, ended := make(chan struct{}, 1), make(chan struct{}, 1)
		_, accepted := s.sealer.Derive(node.CredentialPurpose)
		owner := httptest.NewServer(node.Serve(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			began <- struct{}{}
			<-r.Context().Done()
			ended <- struct{}{}
		}), accepted))
		s.T().Cleanup(func() {
			owner.CloseClientConnections()
			owner.Close()
		})
		id := s.utils.uuid()
		s.nodeDirectory(owner, s.shard, slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, id, "", "")
		ctx, cancel := context.WithCancel(s.T().Context())
		s.T().Cleanup(cancel)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.serverClient.requestURL(s.serverClient.base(), "/v1/agents/sessions/"+id+"/say"), strings.NewReader(body))
		s.Require().NoError(err)
		request.Header = s.serverClient.header.Clone()
		go func() {
			if response, err := s.server.Client().Do(request); err == nil {
				_ = response.Body.Close()
			}
		}()
		select {
		case <-began:
		case <-time.After(settleFor):
			s.FailNow("nothing was carried", "body %q", body)
		}

		cancel()

		select {
		case <-ended:
		case <-time.After(settleFor):
			s.Fail("the other node went on", "body %q", body)
		}
	}
}

// arrived is the body a request was carried with: its stated length and what was read.
type arrived struct {
	declared string
	bytes    int
}

// heldByANodeThatAnswers has the directory say a node that answers 418 after taking runs a
// session, and tells of each request carried there.
func (s *ForwardedSessionSuite) heldByANodeThatAnswers(taking time.Duration) (string, <-chan arrived) {
	owner, carried := s.nodeThatAnswers(taking)
	id := s.utils.uuid()
	s.nodeDirectory(owner, s.shard, slog.New(slog.DiscardHandler)).Hold(s.T().Context(), s.customerID(), 0, id, "", "")
	return id, carried
}

// nodeThatAnswers is a node that answers 418 after taking, and tells of each request carried there.
func (s *RouterSuite) nodeThatAnswers(taking time.Duration) (*httptest.Server, <-chan arrived) {
	carried := make(chan arrived, 4)
	_, accepted := s.sealer.Derive(node.CredentialPurpose)
	owner := httptest.NewServer(node.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		carried <- arrived{declared: r.Header.Get("Content-Length"), bytes: len(body)}
		time.Sleep(taking)
		w.WriteHeader(http.StatusTeapot)
	}), accepted))
	s.T().Cleanup(owner.Close)
	return owner, carried
}

// Each operation a node carries to another, with the most headers net/http reads, fits in one
// call to a peer, which takes 14 MiB.
func (s *ForwardedSessionSuite) TestEveryCarriedOperationFitsInAPeerCall() {
	for key, operation := range s.router.operations {
		_, session := sessionInPath(operation.path)
		_, approval := approvalInPath(operation.path)
		_, call := callInPath(operation.path)
		request := httptest.NewRequest(operation.method, operation.path, nil)
		if !session && !approval && !call && !shardRowsInPath(operation.path) && !newWorkInPath(request) {
			continue
		}
		s.LessOrEqual(max(operation.maxBody, defaultMaxBody)+http.DefaultMaxHeaderBytes, int64(14<<20), key)
	}
}

// carried is the next request a node that answers was carried.
func (s *RouterSuite) carried(by <-chan arrived) arrived {
	select {
	case next := <-by:
		return next
	case <-time.After(settleFor):
		s.FailNow("nothing was carried")
		return arrived{}
	}
}

// refusedAsTooLarge checks a body of size sent to path is refused with the node running the
// session's own 413.
func (s *ForwardedSessionSuite) refusedAsTooLarge(path string, size int) {
	ownerStatus, owner := s.sentOfSizeTo(s.serverClient.on(s.other), path, size)
	status, answered := s.sentOfSize(path, size)

	s.Equal(http.StatusRequestEntityTooLarge, status, answered)
	s.Equal(ownerStatus, status)
	s.Equal(owner, answered)
	s.Contains(answered, `"payload_too_large"`)
}

// sentOfSize posts a question of exactly size bytes to the node not running the session.
func (s *ForwardedSessionSuite) sentOfSize(path string, size int) (int, string) {
	return s.sentOfSizeTo(s.serverClient, path, size)
}

func (s *ForwardedSessionSuite) sentOfSizeTo(client *testClient, path string, size int) (int, string) {
	question := `{"text":"hello"}`
	return s.sent(client, http.MethodPost, path, strings.NewReader(question+strings.Repeat(" ", size-len(question))))
}

// sent sends body as it is and returns what it was answered, without the duration and the
// request id, which are each answer's own.
func (s *ForwardedSessionSuite) sent(client *testClient, method, path string, body io.Reader) (int, string) {
	ctx, cancel := context.WithTimeout(s.T().Context(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, client.requestURL(client.base(), path), body)
	s.Require().NoError(err)
	request.Header = client.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	answered, err := readAll(response)
	s.Require().NoError(err)
	var envelope ErrorResponse
	if json.Unmarshal(answered, &envelope) == nil && envelope.Error.Code != "" {
		answered, err = json.Marshal(envelope)
		s.Require().NoError(err)
	}
	return response.StatusCode, string(answered)
}

// spaces is a body of 64 MiB that says how much of it was read.
type spaces struct{ read atomic.Int64 }

func (b *spaces) Read(into []byte) (int, error) {
	if b.read.Load() >= 64<<20 {
		return 0, io.EOF
	}
	for i := range into {
		into[i] = ' '
	}
	b.read.Add(int64(len(into)))
	return len(into), nil
}

// anApproval is an answer to a call held for approval.
var anApproval = map[string]any{"tool_call_id": "call", "request_id": "request", "allowed": true}

// approvalsIn is where an answer to a call held for approval in a conversation is posted.
func approvalsIn(cid string) string {
	return "/v1/agents/conversations/" + cid + "/tool_approvals"
}

// heldWhereNothingAnswers has the directory say a node that cannot be reached runs a customer's
// session id in the deployment's own app, writing as agent and answering in the conversation cid.
func (s *RouterSuite) heldWhereNothingAnswers(customer, id, agent, cid string) {
	s.heldInWhereNothingAnswers(0, customer, id, agent, cid)
}

// heldInWhereNothingAnswers is heldWhereNothingAnswers in a Stream app.
func (s *RouterSuite) heldInWhereNothingAnswers(app int64, customer, id, agent, cid string) {
	gone := httptest.NewUnstartedServer(nil)
	directory := s.nodeDirectory(gone, s.shard, slog.New(slog.DiscardHandler))
	gone.Close()
	directory.Hold(s.T().Context(), customer, app, id, agent, cid)
}

// unreadableDirectory is a node's directory over a Redis connection already closed, so every read
// of it fails, as one with Redis down does.
func (s *RouterSuite) unreadableDirectory() *node.Directory {
	redis, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{s.redisAddr}, DisableCache: true})
	s.Require().NoError(err)
	redis.Close()
	return s.directoryOver(redis, "unreadable")
}

// directoryOver is a node's directory over a Redis connection of the test's own, at address.
func (s *RouterSuite) directoryOver(redis rueidis.Client, address string) *node.Directory {
	directory, err := node.NewDirectory(node.DirectoryOptions{
		Redis: redis, Address: address, Prefix: s.relayPrefix, Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(directory.Close)
	return directory
}

// nodeOverProxiedDirectory starts another node, dispatching to workers, whose directory reaches Redis
// through a proxy the test can make hang or lag. Each of adjust changes the node's options.
//
// The proxy uses a different Redis database from the one the suite's nodes write their claims to,
// so asOtherNode is a directory that writes claims for the node other into the proxy's database.
func (s *RouterSuite) nodeOverProxiedDirectory(other *httptest.Server, workers *dispatch.Pool, adjust ...func(*Options)) (proxy *redisProxy, at *httptest.Server, asOtherNode *node.Directory) {
	proxy, redis := newRedisProxy(s.T())
	directory := s.directoryOver(redis, "proxied")
	adjust = append(adjust, func(options *Options) { options.Directory = directory })
	at, _, _ = s.otherNodeHolding(workers, s.sealer, slog.New(slog.DiscardHandler), adjust...)
	// A request that waits on a hung directory fails the test rather than holding it up.
	at.Client().Timeout = 10 * time.Second
	return proxy, at, s.directoryOver(redis, other.Listener.Addr().String())
}

// signedlyOn is signedly delivered to the node at rather than the suite's own.
func (s *RouterSuite) signedlyOn(at *httptest.Server, path, body string) int {
	request := s.request(path, body, sign(body, suiteStreamSecret))
	target, err := url.Parse(at.URL + path)
	s.Require().NoError(err)
	request.URL, request.Host = target, target.Host
	response, err := at.Client().Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

// wasAsked reports whether the model was given something to answer.
func (s *RouterSuite) wasAsked(text string) bool {
	for _, request := range s.vision.requests() {
		for _, message := range request.Input {
			if message.Content == text {
				return true
			}
		}
	}
	return false
}

// onTheOtherNode opens an incognito conversation in writing on the node the suite's
// clients do not send to.
//
// Incognito because a session with no row is one only the node running it can answer for,
// which is what makes a 200 here proof that the request was carried there.
func (s *ForwardedSessionSuite) onTheOtherNode(request CreateSessionRequest) Session {
	request.Incognito = pointerTo(true)
	if request.Llm == nil {
		request.Llm = pointerTo("llm-flow")
	}
	return s.serverClient.on(s.other).createSession(request)
}

// writtenTo is a message.new for a channel with custom, a JSON object, as Stream would deliver
// it.
func writtenTo(channel, custom, text string) string {
	return fmt.Sprintf(`{
  "type": "message.new",
  "cid": "agent:%s",
  "channel_id": "%s",
  "channel_type": "agent",
  "channel_custom": %s,
  "message": {
    "id": "message-%s",
    "text": "%s",
    "user": {"id": "sam", "name": "Sam"}
  }
}`, channel, channel, custom, channel, text)
}
