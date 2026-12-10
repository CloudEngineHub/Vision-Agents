//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

// RelayedSessionSuite covers the events socket when it does not land on the node running
// the conversation, which is every socket of a deployment with more than one node.
type RelayedSessionSuite struct {
	RouterSuite

	// other is the node that is running nothing: every session a test here opens is
	// opened on the suite's own node and watched from this one.
	other *httptest.Server
}

func TestRelayedSessionSuite(t *testing.T) {
	runSuite(t, new(RelayedSessionSuite))
}

func (s *RelayedSessionSuite) SetupSuite() {
	s.RouterSuite.SetupSuite()
	s.other = s.otherNode()
}

func (s *RelayedSessionSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *RelayedSessionSuite) TestASessionIsWatchedFromANodeThatIsNotRunningIt() {
	answer := s.utils.uuid()
	opened := s.inWriting(CreateSessionRequest{
		Llm: pointerTo("echo/echo-model"), ConfigId: s.data.instructedAgent(answer),
	})
	watching := s.watchFromTheOtherNode(opened.Id)

	s.respond(opened.Id, "hello")

	answered := s.await(watching, "responded")
	s.Contains(answered["text"], answer, "the conversation's own answer did not cross the relay")
	s.NotEmpty(answered["turn_id"])
}

func (s *RelayedSessionSuite) TestAToolResultSentToTheOtherNodeReachesTheModel() {
	opened := s.inWriting(CreateSessionRequest{
		Llm: pointerTo("tooling/tool-model"),
		Tools: &[]SessionTool{{
			Name: lookupOrder, Description: "find an order by its number",
			Parameters: &map[string]any{"type": "object"},
		}},
	})
	watching := s.watchFromTheOtherNode(opened.Id)
	s.respond(opened.Id, "where is my order")

	asked := s.await(watching, "tool_call")
	s.Equal(lookupOrder, asked["name"])
	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))

	ran := s.await(watching, "tool_ran")
	s.Equal("it ships tomorrow", ran["result"],
		"the answer did not get back to the node holding the conversation")
	s.Empty(ran["error"])
}

func (s *RelayedSessionSuite) TestADeviceOnTheOtherNodeCannotMakeTheAgentSpeak() {
	opened := s.client.createSession(CreateSessionRequest{StartVoice: pointerTo(true)})
	watching := s.client.on(s.other).opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "say", "text": "one moment"}))

	refused := s.await(watching, "error")
	s.Equal("command", refused["context"])
	s.Contains(refused["error"], "a client device cannot send say")
}

// A guest the router minted holds a token of kind authenticated. The node running the session must
// find out itself that the caller is a guest, or it lets the guest answer approvals.
func (s *RelayedSessionSuite) TestAMintedGuestOnTheOtherNodeIsRefusedAToolApproval() {
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	guest := s.signedIn(auth.KindAuthenticated, minted.Id, user)
	watching := guest.on(s.other).opens("/v1/agents/sessions/" + guest.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	refused := s.await(watching, "error")
	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Contains(refused["error"], `"tool.approve"`)
}

// The control: a signed-in user's tool_approval from the other node is not refused, so the guest check
// does not treat every socket from the other node as a guest's.
func (s *RelayedSessionSuite) TestASignedInUsersToolApprovalFromTheOtherNodeIsAnswered() {
	watching := s.client.on(s.other).opens("/v1/agents/sessions/" + s.client.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	s.Equal("call-1", s.await(watching, "tool_approval_ignored")["tool_call_id"])
}

// A refused frame's error goes to the socket that sent it and to no other socket. This holds for a socket
// on another node as for one on the node that runs the session.
func (s *RelayedSessionSuite) TestARefusedFrameFromTheOtherNodeIsAnsweredOnlyToTheSocketThatSentIt() {
	s.refusedOnlyToTheSender(s.guestClient.on(s.other))
}

func (s *RelayedSessionSuite) TestAVerbatimUpdateFromADeviceOnTheOtherNodeIsTakenAsNotVerbatim() {
	opened := s.client.createSession(CreateSessionRequest{
		Incognito: pointerTo(true), ConfigId: pointerTo(s.orderConfig(s.serverClient)),
		Tools: &[]SessionTool{{
			Name: lookupOrder, Description: "find an order by its number",
			Parameters: &map[string]any{"type": "object"},
		}},
	})
	watching := s.client.on(s.other).opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "respond", "text": "where is my order"}))
	asked := s.await(watching, "tool_call")

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_update", "tool_call_id": asked["id"], "text": "as written", "verbatim": true,
	}))

	s.Equal(false, s.await(watching, "tool_updated")["verbatim"])
}

func (s *RelayedSessionSuite) TestAWatcherOnTheOtherNodeRunsOnlyWhatItSaidItRuns() {
	opened := s.inWriting(CreateSessionRequest{
		Llm: pointerTo("tooling/tool-model"),
		Tools: &[]SessionTool{{
			Name: lookupOrder, Description: "find an order by its number",
			Parameters: &map[string]any{"type": "object"},
		}},
	})
	elsewhere := s.serverClient.on(s.other).opens("/v1/agents/sessions/" + opened.Id + "/events?tools=")
	holder := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.respond(opened.Id, "where is my order")

	asked := s.await(elsewhere, "tool_call")
	s.Equal(false, asked["run"], "what it said it runs did not cross the relay")
	s.Require().NoError(elsewhere.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "error": "nothing is registered as lookup_order",
	}))
	s.Equal(true, s.await(holder, "tool_call")["run"])
	s.Require().NoError(holder.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))
	s.Equal("it ships tomorrow", s.await(holder, "tool_ran")["result"])
}

func (s *RelayedSessionSuite) TestClosingTheSocketOnTheOtherNodeEndsTheConversation() {
	opened := s.inWriting(CreateSessionRequest{})
	watching := s.watchFromTheOtherNode(opened.Id)

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "close"}))

	s.Require().Eventually(func() bool {
		status, _ := s.serverClient.call(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil)
		return status == http.StatusNotFound
	}, settleFor, 10*time.Millisecond, "the conversation outlived the socket that closed it")
}

func (s *RelayedSessionSuite) TestTheSocketClosesWhenTheSessionEndsOnTheOtherNode() {
	opened := s.inWriting(CreateSessionRequest{})
	watching := s.watchFromTheOtherNode(opened.Id)

	s.serverClient.stopSession(opened.Id)

	s.Require().NoError(watching.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		if _, _, err := watching.ReadMessage(); err != nil {
			s.True(websocket.IsCloseError(err, websocket.CloseNormalClosure),
				"a watcher is told the session ended rather than left on a dead socket: %v", err)
			return
		}
	}
}

func (s *RelayedSessionSuite) TestTheOtherNodeWaitsForTheAnswerToItsClose() {
	opened := s.inWriting(CreateSessionRequest{})
	watching := s.watchFromTheOtherNode(opened.Id)

	s.serverClient.stopSession(opened.Id)

	closed, held := s.unanswered(watching)
	s.Equal(websocket.CloseNormalClosure, closed.Code)
	s.Equal("the session ended", closed.Text)
	s.heldUntilAnswered(held)
}

// A frame the socket cannot read ends it on either node, whichever is running the session.
func (s *RelayedSessionSuite) TestAFrameThatIsNotJSONIsRefusedWithPolicyViolation() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)
	s.Require().NoError(watching.WriteMessage(websocket.TextMessage, []byte("not json")))

	s.refusedAsUnreadable(watching)
}

func (s *RelayedSessionSuite) TestJSONThatIsNotACommandIsRefusedWithPolicyViolation() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)
	s.Require().NoError(watching.WriteMessage(websocket.TextMessage, []byte("[1]")))

	s.refusedAsUnreadable(watching)
}

func (s *RelayedSessionSuite) TestABinaryFrameThatIsNotJSONIsRefusedWithPolicyViolation() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)
	s.Require().NoError(watching.WriteMessage(websocket.BinaryMessage, []byte("not json")))

	s.refusedAsUnreadable(watching)
}

// The control: a command of a type the router does not know is reported and the socket
// stays open, as on base 8705bbaf9.
func (s *RelayedSessionSuite) TestACommandOfAnUnknownTypeIsReportedAndTheSocketStaysOpen() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)

	s.unknownCommandLeavesTheSocketOpen(watching, websocket.TextMessage, `{"type":"nope"}`, `the command "nope" does not exist`)
}

// A command in a binary frame is read as one in a text frame.
func (s *RelayedSessionSuite) TestACommandInABinaryFrameIsReportedAndTheSocketStaysOpen() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)

	s.unknownCommandLeavesTheSocketOpen(watching, websocket.BinaryMessage, `{"type":"nope"}`, `the command "nope" does not exist`)
}

// An object with no type is a command of no type: reported, not refused.
func (s *RelayedSessionSuite) TestAnObjectWithNoTypeIsReportedAndTheSocketStaysOpen() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)

	s.unknownCommandLeavesTheSocketOpen(watching, websocket.TextMessage, `{}`, `the command "" does not exist`)
}

// An object whose type is not a string cannot be read as a command and is refused.
func (s *RelayedSessionSuite) TestACommandWhoseTypeIsNotAStringIsRefusedWithPolicyViolation() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)
	s.Require().NoError(watching.WriteMessage(websocket.TextMessage, []byte(`{"type":1}`)))

	s.refusedAsUnreadable(watching)
}

// The control: a caller that closes first is answered with its own close, as on base
// 8705bbaf9.
func (s *RelayedSessionSuite) TestACallerThatClosesTheSocketIsAnsweredWithItsOwnClose() {
	watching := s.watchFromTheOtherNode(s.inWriting(CreateSessionRequest{}).Id)
	s.Require().NoError(watching.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseGoingAway, "")))

	read, ended := s.socketEnd(watching)

	s.Empty(afterJoined(read))
	s.closedWith(ended, websocket.CloseGoingAway)
}

func (s *RelayedSessionSuite) TestASessionNoNodeIsRunningIsNotFound() {
	_, status := s.serverClient.on(s.other).watch(
		"/v1/agents/sessions/" + s.utils.uuid() + "/events")

	s.Equal(http.StatusNotFound, status)
}

// Who may watch is decided by the node holding the session, so this is the test that the
// node holding the socket is not the one trusted to have asked.
func (s *RelayedSessionSuite) TestAnotherAppCannotWatchASessionFromAnotherNode() {
	opened := s.inWriting(CreateSessionRequest{})

	_, status := s.data.backendOfAnotherApp().on(s.other).watch(
		"/v1/agents/sessions/" + opened.Id + "/events")

	s.Equal(http.StatusNotFound, status, "a stranger is not told the id is real")
}

func (s *RelayedSessionSuite) TestASocketOnTheOtherNodeResumesWhereItLeftOff() {
	opened := s.inWriting(CreateSessionRequest{})
	path := "/v1/agents/sessions/" + opened.Id + "/events"
	watching := s.serverClient.on(s.other).opens(path + "?resumable=true")
	last := s.await(watching, "resumed")["cursor"].(string)
	s.Require().NoError(watching.Close())
	bystander := s.serverClient.opens(path)
	s.respond(opened.Id, "hello")
	s.await(bystander, "responded")

	again := s.serverClient.on(s.other).opens(path + "?cursor=" + url.QueryEscape(last))

	s.Equal(true, s.await(again, "resumed")["complete"])
	s.NotEmpty(s.await(again, "responded")["cursor"], "what was said while it was gone crossed the proxy again")
}

// Defect (AI-4896): previously cross-pod session WebSockets relayed every frame through
// Valkey/Redis Pub/Sub (PUBLISH/SUBSCRIBE). On a clustered Valkey deployment, slotless
// PUBLISH routed chunks across random cluster nodes so streamed response_delta and
// responded frames could arrive out of order. Direct WS-to-WS proxying guarantees strict
// TCP FIFO ordering end to end.
func (s *RelayedSessionSuite) TestStreamedDeltasArriveInOrderAcrossNodes() {
	opened := s.inWriting(CreateSessionRequest{Llm: pointerTo("streamed/streamed-model")})
	watching := s.watchFromTheOtherNode(opened.Id)

	s.respond(opened.Id, "count")

	var deltas []string
	var full string
	s.Require().NoError(watching.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var received map[string]any
		s.Require().NoError(watching.ReadJSON(&received))
		switch received["type"] {
		case "response_delta":
			deltas = append(deltas, received["text"].(string))
		case "responded":
			full = received["text"].(string)
			goto done
		}
	}
done:
	expected := make([]string, 100)
	for i := range expected {
		expected[i] = fmt.Sprintf("[%03d]", i)
	}
	s.Equal(expected, deltas, "streamed response_delta frames arrived out of order across nodes")
	s.Equal(strings.Join(expected, ""), full)
}

func (s *RelayedSessionSuite) TestAProxiedSocketDoesNotDuplicateResponseHeaders() {
	opened := s.inWriting(CreateSessionRequest{})
	origin := "https://app.example.com"
	withOrigin := func(c *testClient) *testClient {
		copy := *c
		copy.header = c.header.Clone()
		copy.header.Set("Origin", origin)
		return &copy
	}

	path := "/v1/agents/sessions/" + opened.Id + "/events"
	conn, resp, err := withOrigin(s.serverClient.on(s.other)).dial(path)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = conn.Close() })
	s.Require().Equal(http.StatusSwitchingProtocols, resp.StatusCode)
	s.Equal([]string{origin}, resp.Header.Values("Access-Control-Allow-Origin"))
	s.Len(resp.Header.Values(RequestIDHeader), 1)
	s.LessOrEqual(len(resp.Header.Values("Server-Timing")), 1)

	// A proxied HTTP refusal (stranger asking for a running session) must also not
	// duplicate CORS, request-id, or timing headers.
	_, refused, err := withOrigin(s.data.backendOfAnotherApp().on(s.other)).dial(path)
	s.Require().Error(err)
	s.Require().NotNil(refused)
	s.Equal(http.StatusNotFound, refused.StatusCode)
	s.Equal([]string{origin}, refused.Header.Values("Access-Control-Allow-Origin"))
	s.Len(refused.Header.Values(RequestIDHeader), 1)
	s.LessOrEqual(len(refused.Header.Values("Server-Timing")), 1)
}

func (s *RelayedSessionSuite) TestAnUnreachableOwningNodeIsAnsweredUnavailable() {
	// Start a peer node, open a session on it, then shut down its listener without releasing
	// its directory claim (simulating a crashed pod). Watching from s.other must return 503.
	peer := s.otherNode()
	opened := s.serverClient.on(peer).createSession(CreateSessionRequest{
		Incognito: pointerTo(true), Llm: pointerTo("llm-flow"),
	})
	peer.Close()

	_, resp, err := s.serverClient.on(s.other).dial("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Error(err)
	s.Require().NotNil(resp)
	s.Equal(http.StatusServiceUnavailable, resp.StatusCode)
	body, err := readAll(resp)
	s.Require().NoError(err)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(unreachableNode, answered.Error.Message)
}

// inWriting opens a conversation on the suite's own node that keeps no transcript, which
// is the cheapest session with an events socket.
func (s *RelayedSessionSuite) inWriting(request CreateSessionRequest) Session {
	request.Incognito = pointerTo(true)
	if request.Llm == nil {
		request.Llm = pointerTo("llm-flow")
	}
	return s.serverClient.createSession(request)
}

// watchFromTheOtherNode opens the events socket on the node that is running nothing.
func (s *RelayedSessionSuite) watchFromTheOtherNode(id string) *websocket.Conn {
	return s.serverClient.on(s.other).opens("/v1/agents/sessions/" + id + "/events")
}

func (s *RelayedSessionSuite) respond(id, text string) {
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+id+"/respond", SayRequest{Text: text}, nil))
}
