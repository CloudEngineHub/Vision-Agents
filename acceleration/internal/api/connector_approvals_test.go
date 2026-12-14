//go:build integration

package api

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A binding's require_approval: what the configs endpoints accept (ConfigsSuite), and a
// session's call of such a tool held until its user answers on the call's step, end to end
// (SessionConnectorsSuite: the user's own bearer connection to the fake, bound as crm, granting
// echo, which the connecting model calls on its first turn).

func (s *ConfigsSuite) TestApprovalOnAGrantedToolIsStoredAndReadBack() {
	binding := sessionSlack("inbox")
	binding["require_approval"] = []string{slackReadTool}
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal([]string{slackReadTool}, value(s.read(created.Id).Connectors)[0].RequireApproval)

	patched := sessionSlack("inbox")
	patched["require_approval"] = []string{"slack_search_*"}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{patched}}, nil))
	s.Equal([]string{"slack_search_*"}, value(s.read(created.Id).Connectors)[0].RequireApproval)
}

// TestApprovalForAToolTheBindingDoesNotGrantIsRefused: a typo would leave the tool it meant
// ungated, so it is refused rather than stored.
func (s *ConfigsSuite) TestApprovalForAToolTheBindingDoesNotGrantIsRefused() {
	binding := sessionSlack("inbox")
	binding["require_approval"] = []string{"serach"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the require_approval entry "serach" of the connector binding "inbox" matches no tool of the binding`)
}

func (s *ConfigsSuite) TestAnApprovalPatternThatCannotBeReadIsRefused() {
	binding := sessionSlack("inbox")
	binding["require_approval"] = []string{"["}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector binding "inbox" has an incorrect tool name or pattern in require_approval`)
}

// TestApprovalWithSandboxIsRefused: sandbox code calls the connector's API without the
// dispatcher, so nobody would be asked.
func (s *ConfigsSuite) TestApprovalWithSandboxIsRefused() {
	binding := sessionSlack("inbox")
	binding["require_approval"] = []string{slackReadTool}
	binding["sandbox"] = true

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector binding "inbox" has require_approval and sandbox: set only one of them`)
}

// TestApprovalOnAPatternBindingMatchesItsPatterns: linear_create_issue is a tool linear_*
// grants, and * covers linear_* as written. search matches neither.
func (s *ConfigsSuite) TestApprovalOnAPatternBindingMatchesItsPatterns() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"linear_*"}
	binding["require_approval"] = []string{"linear_create_issue", "*"}

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal([]string{"linear_create_issue", "*"}, value(s.read(created.Id).Connectors)[0].RequireApproval)
	binding["require_approval"] = []string{"search"}
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "patterned", "connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the require_approval entry "search" of the connector binding`)
}

func (s *ConfigsSuite) TestMoreThan128ApprovalEntriesAreRefused() {
	entries := make([]string, 129)
	for index := range entries {
		entries[index] = "search"
	}
	binding := sessionSlack("inbox")
	binding["require_approval"] = entries

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "128")
}

// TestABindingWithoutApprovalIsAnsweredWithoutRequireApproval is the control for the answer:
// on 29091a59 a binding's GET body has no require_approval key.
func (s *ConfigsSuite) TestABindingWithoutApprovalIsAnsweredWithoutRequireApproval() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+created.Id, nil)

	s.Require().Equal(http.StatusOK, status)
	s.NotContains(string(raw), "require_approval")
}

// The step asks the user, nothing reaches the provider, and once they allow it on their socket
// the call runs in the same reply.
func (s *SessionConnectorsSuite) TestACallNeedingApprovalRunsOnceTheUserAllowsIt() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)

	approval, _ := step["approval"].(map[string]any)
	s.Equal("Allow crm to run echo?", approval["title"])
	s.Equal(s.client.userID, step["target_user_id"])
	s.Equal(map[string]any{"text": connectorEchoText}, step["arguments"], "the person sees what the call would send")
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": true}))
	ran := s.awaitWithoutError(held.events, "tool_ran")

	s.Equal(connectorEcho, ran["tool"])
	s.Equal(connectorEchoText, ran["result"])
	s.Greater(s.provider.Hits(fakeprovider.PathMCP), held.before)
}

// The SDKs send the turn's id with every tool_approval, as it was required before. Such an
// answer reaches the held call too, rather than the client tools' approvals, which would settle
// its step and leave the call refused as stopped.
func (s *SessionConnectorsSuite) TestAnAnswerWithTheTurnsIDRunsTheCall() {
	held := s.heldCall(s.client)
	step, turnID := s.awaitingApprovalWithTurnOn(held.events)

	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "turn_id": turnID, "allowed": true}))

	s.Equal(connectorEchoText, s.awaitWithoutError(held.events, "tool_ran")["result"])
	s.Greater(s.provider.Hits(fakeprovider.PathMCP), held.before)
}

func (s *SessionConnectorsSuite) TestADeclinedCallIsNotSentAndItsStepSaysSo() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)

	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": false, "summary": "Not now"}))
	ran, settled := s.settledOn(held.events, step["id"].(string))

	s.Contains(ran["result"], "The user declined crm__echo, so it was not run.")
	s.Equal("cancelled", settled["status"])
	s.Equal("Not now", settled["summary"])
	approval, _ := settled["approval"].(map[string]any)
	s.Equal("declined", approval["decision"])
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider")
}

// The user's backend, on its own socket acting for them, may answer too.
func (s *SessionConnectorsSuite) TestTheUsersBackendMayAllowTheCall() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)
	backend := s.serverClient.actingFor(s.client).opens("/v1/agents/sessions/" + held.id + "/events")

	s.Require().NoError(backend.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": true}))

	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// A guest has no tool.approve, so its answer leaves the call waiting, and the backend that opened
// the session still settles it. If the check ran after the answer was applied, the call would run.
func (s *SessionConnectorsSuite) TestAGuestsAnswerLeavesTheCallWaitingForTheBackend() {
	guest := s.data.createGuest()
	backend := s.serverClient.actingFor(guest)
	held := s.heldCallOpenedBy(backend, guest, nil)
	step := s.awaitingApprovalOn(held.events)

	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": true}))
	refused := s.await(held.events, "error")
	answering := backend.opens("/v1/agents/sessions/" + held.id + "/events")
	s.Require().NoError(answering.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": false, "summary": "Not now"}))
	ran, settled := s.settledOn(held.events, step["id"].(string))

	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Contains(ran["result"], "The user declined crm__echo, so it was not run.")
	approval, _ := settled["approval"].(map[string]any)
	s.Equal("declined", approval["decision"])
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider")
}

// Another user cannot reach the session's socket to answer, and the call goes on waiting for
// its own user.
func (s *SessionConnectorsSuite) TestAnotherUserCannotAnswerTheCall() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)

	_, status := s.data.createUser().watch("/v1/agents/sessions/" + held.id + "/events")

	s.Equal(http.StatusNotFound, status)
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP))
	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": true}))
	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// The session's user may answer through its conversation too (AI-3154), the step asking them
// as on base (probe on eee6d6665: target_user_id the user); another user, outside its
// channel, finds no call to answer.
func (s *SessionConnectorsSuite) TestTheUserMayAnswerThroughTheirConversation() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)
	path := "/v1/agents/conversations/agent:" + held.id + "/tool_approvals"
	answer := map[string]any{"tool_call_id": step["id"], "request_id": held.request, "allowed": true}

	s.Equal(s.client.userID, step["target_user_id"])
	s.Equal(http.StatusConflict, s.data.createUser().do(http.MethodPost, path, answer, nil))
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP))
	s.Equal(http.StatusNoContent, s.client.do(http.MethodPost, path, answer, nil))
	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// A guest going by the user's id is a member of their conversation's channel, which knows its
// members by id alone, but is not the person the call asks: refused, and the call goes on waiting
// for the user.
func (s *SessionConnectorsSuite) TestAGuestGoingByTheUsersIdCannotAnswerThroughTheirConversation() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)
	path := "/v1/agents/conversations/agent:" + held.id + "/tool_approvals"
	answer := map[string]any{"tool_call_id": step["id"], "request_id": held.request, "allowed": true}
	impostor := s.signedIn(auth.KindGuest, s.client.userID, guest)

	s.Equal(http.StatusForbidden, impostor.do(http.MethodPost, path, answer, nil))
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP))
	s.Equal(http.StatusNoContent, s.client.do(http.MethodPost, path, answer, nil))
	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// In an app that keeps each team's agents to its own users, the user still in the team of the
// session's config answers its held call through the conversation, as anywhere else.
func (s *SessionConnectorsSuite) TestAUserInTheConfigsTeamAllowsItsHeldCallThroughTheConversation() {
	chat := s.teamsApp()
	anya := s.inTeam(chat, "red")
	held := s.heldCallOn(anya, map[string]string{session.TeamTag: "red"})
	step := s.awaitingApprovalOn(held.events)
	s.teamsLapse(s.router)

	status := anya.do(http.MethodPost, "/v1/agents/conversations/agent:"+held.id+"/tool_approvals",
		map[string]any{"tool_call_id": step["id"], "request_id": held.request, "allowed": true}, nil)

	s.Equal(http.StatusNoContent, status)
	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// An answer lets the agent's connector call go, so a user who left the config's team has no call
// to answer there, as a message of theirs to the chat has no chat; the call goes on waiting.
func (s *SessionConnectorsSuite) TestAUserWhoLeftTheConfigsTeamCannotAllowItsHeldCall() {
	chat := s.teamsApp()
	anya := s.inTeam(chat, "red")
	held := s.heldCallOn(anya, map[string]string{session.TeamTag: "red"})
	step := s.awaitingApprovalOn(held.events)
	chat.PutUser(map[string]any{"id": anya.userID, "teams": []any{"blue"}})
	s.teamsLapse(s.router)

	status, message := anya.failure(http.MethodPost, "/v1/agents/conversations/agent:"+held.id+"/tool_approvals",
		map[string]any{"tool_call_id": step["id"], "request_id": held.request, "allowed": true})

	s.Equal(http.StatusConflict, status, message)
	s.Equal(errNoApprovalHeld.Message, message)
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider")
	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": false}))
	_, settled := s.settledOn(held.events, step["id"].(string))
	s.Equal("cancelled", settled["status"], "the call waited for an answer from the socket opened before")
}

// Teams Stream cannot tell let no answer through: the user is told to try again, and the call goes
// on waiting.
func (s *SessionConnectorsSuite) TestAnAnswerWhileTheUsersTeamsCannotBeReadIsRefused() {
	chat := s.teamsApp()
	anya := s.inTeam(chat, "red")
	held := s.heldCallOn(anya, map[string]string{session.TeamTag: "red"})
	step := s.awaitingApprovalOn(held.events)
	chat.Fail(http.MethodGet, "/users")
	s.T().Cleanup(func() { chat.Heal(http.MethodGet, "/users") })
	s.teamsLapse(s.router)

	status, message := anya.failure(http.MethodPost, "/v1/agents/conversations/agent:"+held.id+"/tool_approvals",
		map[string]any{"tool_call_id": step["id"], "request_id": held.request, "allowed": true})

	s.Equal(http.StatusServiceUnavailable, status, message)
	s.Equal(errTeamsUnreadable.Message, message)
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider")
	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": false}))
	_, settled := s.settledOn(held.events, step["id"].(string))
	s.Equal("cancelled", settled["status"], "the call waited for an answer from the socket opened before")
}

// A held call is answered once: a second answer reaches nothing, and its sender is told so.
func (s *SessionConnectorsSuite) TestASecondAnswerToAHeldCallIsAnswered() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)
	answer := map[string]any{"type": "tool_approval", "tool_call_id": step["id"], "request_id": held.request, "allowed": true}
	s.Require().NoError(held.events.WriteJSON(answer))
	s.await(held.events, "tool_ran")

	s.Require().NoError(held.events.WriteJSON(answer))

	s.Equal(frame{"type": "tool_approval_ignored", "tool_call_id": step["id"], "request_id": held.request,
		"reason": errNoApprovalWaits.Error()}, frame(s.await(held.events, "tool_approval_ignored")))
}

// The SDKs send the turn's id too: a second answer carrying it reaches nothing either, rather
// than being taken for a client call's approval on that turn.
func (s *SessionConnectorsSuite) TestASecondAnswerWithTheTurnsIDIsAnswered() {
	held := s.heldCall(s.client)
	step, turnID := s.awaitingApprovalWithTurnOn(held.events)
	answer := map[string]any{"type": "tool_approval", "tool_call_id": step["id"], "request_id": held.request,
		"turn_id": turnID, "allowed": true}
	s.Require().NoError(held.events.WriteJSON(answer))
	s.await(held.events, "tool_ran")

	answer["allowed"] = false
	s.Require().NoError(held.events.WriteJSON(answer))

	s.Equal(frame{"type": "tool_approval_ignored", "tool_call_id": step["id"], "request_id": held.request,
		"turn_id": turnID, "reason": errNoApprovalWaits.Error()}, frame(s.await(held.events, "tool_approval_ignored")))
}

// An answer naming another command reaches nothing and is answered; the call goes on waiting
// for the answer on its own command.
func (s *SessionConnectorsSuite) TestAnAnswerNamingAnotherRequestIsAnsweredAndTheCallGoesOnWaiting() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)

	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": s.utils.uuid(), "allowed": true}))

	refused := s.await(held.events, "tool_approval_ignored")
	s.Equal(step["id"], refused["tool_call_id"])
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider")
	s.Require().NoError(held.events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": held.request, "allowed": true}))
	s.Equal(connectorEchoText, s.await(held.events, "tool_ran")["result"])
}

// Nobody answers: the suite's wait is 5 s, ten minutes in production. The call is declined,
// its step says so, and nothing reaches the provider.
func (s *SessionConnectorsSuite) TestACallNobodyAllowsInTimeIsDeclined() {
	held := s.heldCall(s.client)
	step := s.awaitingApprovalOn(held.events)

	ran, settled := s.settledOn(held.events, step["id"].(string))

	s.Contains(ran["result"], "Nobody allowed crm__echo in time")
	s.Equal("cancelled", settled["status"])
	s.Equal("Not allowed in time", settled["summary"])
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP))
}

// An incognito session keeps no conversation, so nobody can be asked: the call is refused at
// once, and the model is told.
func (s *SessionConnectorsSuite) TestAnIncognitoSessionRefusesTheCallAtOnce() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	binding := s.binding("crm", connector, "session", "", echo)
	binding["require_approval"] = []string{"echo"}
	request := s.session(s.config(binding), map[string]string{"crm": mine})
	request.Incognito = pointerTo(true)
	opened := s.client.createSession(request)
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	before := s.provider.Hits(fakeprovider.PathMCP)

	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", RespondRequest{Text: "ask the crm"}, nil))
	ran := s.await(events, "tool_ran")

	s.Contains(ran["result"], "crm__echo runs only once the user allows it, and nobody can be asked here")
	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP))
}

// TestACallWithoutApprovalAsksNobody is the control: a binding without require_approval, its
// tool shown through visible_tools, runs its call as on 29091a59 (probe: the step of crm__echo
// showed running, then completed, and tool_ran said the echo).
func (s *SessionConnectorsSuite) TestACallWithoutApprovalAsksNobody() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "connectors-" + s.utils.uuid(), "llm": "connecting/connector-model", "visible_tools": []string{connectorEcho},
		"connectors": []map[string]any{s.binding("crm", connector, "session", "", echo)},
	}, &config))
	opened := s.client.createSession(s.session(config.Id, map[string]string{"crm": mine}))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		RespondRequest{Text: "ask the crm", RequestId: pointerTo(s.utils.uuid())}, nil))

	statuses, ran := s.stepStatusesOn(events)

	s.Equal(connectorEchoText, ran["result"])
	s.Equal([]string{"running", "completed"}, statuses)
}

// heldCall is a session of user's whose config binds crm with require_approval on echo, and
// beside, asked something by user's backend under request, so the model reaches for crm__echo,
// with user's socket and the provider's MCP hits before the call.
func (s *SessionConnectorsSuite) heldCall(user *testClient, beside ...map[string]any) heldConnectorCall {
	return s.heldCallOn(user, nil, beside...)
}

// heldCallOn is heldCall on a config with tags.
func (s *SessionConnectorsSuite) heldCallOn(user *testClient, tags map[string]string, beside ...map[string]any) heldConnectorCall {
	return s.heldCallOpenedBy(user, user, tags, beside...)
}

// heldCallOpenedBy is heldCallOn in a session that opener opened for user.
func (s *SessionConnectorsSuite) heldCallOpenedBy(
	opener, user *testClient, tags map[string]string, beside ...map[string]any,
) heldConnectorCall {
	connector := s.connector()
	mine, echo := s.connection(user, connector)
	binding := s.binding("crm", connector, "session", "", echo)
	binding["require_approval"] = []string{"echo"}
	opened := opener.createSession(s.session(s.configTagged(tags, append([]map[string]any{binding}, beside...)...),
		map[string]string{"crm": mine}))
	held := heldConnectorCall{id: opened.Id, events: user.opens("/v1/agents/sessions/" + opened.Id + "/events"),
		request: s.utils.uuid(), before: s.provider.Hits(fakeprovider.PathMCP)}
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		RespondRequest{Text: "ask the crm", RequestId: &held.request}, nil))
	return held
}

type heldConnectorCall struct {
	id      string
	events  *websocket.Conn
	request string
	before  int
}

// awaitingApprovalOn is the step of crm__echo once it waits for a person to allow it, from the
// conversation_updated frames on events. The call sends no tool_ran before.
func (s *SessionConnectorsSuite) awaitingApprovalOn(events *websocket.Conn) map[string]any {
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		switch frame["type"] {
		case "conversation_updated":
			if step := echoStepIn(frame); step != nil && step["status"] == "awaiting_approval" {
				return step
			}
		case "tool_ran":
			s.Require().NotEqual(connectorEcho, frame["tool"], "the call waits for the person")
		}
	}
}

// awaitingApprovalWithTurnOn is awaitingApprovalOn with the turn_id of the message the call is in.
// The call's tool_started can come after its approval is asked: the two are sent on separate
// goroutines.
func (s *SessionConnectorsSuite) awaitingApprovalWithTurnOn(events *websocket.Conn) (map[string]any, string) {
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		if found := echoStepIn(frame); frame["type"] == "conversation_updated" && found != nil && found["status"] == "awaiting_approval" {
			message, _ := frame["message"].(map[string]any)
			turnID, _ := message["turn_id"].(string)
			s.Require().NotEmpty(turnID)
			return found, turnID
		}
	}
}

// settledOn is the tool_ran frame of crm__echo and its step id once settled, from events.
func (s *SessionConnectorsSuite) settledOn(events *websocket.Conn, id string) (map[string]any, map[string]any) {
	var ran, settled map[string]any
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor + s.approvalWait)))
	for ran == nil || settled == nil {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		switch frame["type"] {
		case "tool_ran":
			if frame["tool"] == connectorEcho {
				ran = frame
			}
		case "conversation_updated":
			if step := stepIn(frame, id); step != nil && step["status"] == "cancelled" {
				settled = step
			}
		}
	}
	return ran, settled
}

// stepStatusesOn are the statuses the step of crm__echo showed, each once in order, up to its
// tool_ran frame, and that frame.
func (s *SessionConnectorsSuite) stepStatusesOn(events *websocket.Conn) ([]string, map[string]any) {
	var statuses []string
	s.Require().NoError(events.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var frame map[string]any
		s.Require().NoError(events.ReadJSON(&frame))
		if step := echoStepIn(frame); frame["type"] == "conversation_updated" && step != nil {
			if status, _ := step["status"].(string); len(statuses) == 0 || statuses[len(statuses)-1] != status {
				statuses = append(statuses, status)
			}
		}
		if frame["type"] == "tool_ran" && frame["tool"] == connectorEcho {
			return statuses, frame
		}
	}
}

// echoStepIn is the step of crm__echo in a conversation_updated frame, or nil.
func echoStepIn(frame map[string]any) map[string]any {
	message, _ := frame["message"].(map[string]any)
	parts, _ := message["parts"].([]any)
	for _, part := range parts {
		if found, _ := part.(map[string]any); found["name"] == connectorEcho {
			return found
		}
	}
	return nil
}

// Beside a sensitive connector, a write tool whose every call waits for a person is no path out
// with nobody asked, so the config check takes require_approval as it takes read_only_tools.

// approving is binding with require_approval set to entries.
func approving(binding map[string]any, entries ...string) map[string]any {
	binding["require_approval"] = entries
	return binding
}

// patterned is sessionGitHub granting patterns as tool_patterns.
func patterned(alias string, patterns ...string) map[string]any {
	binding := sessionGitHub(alias, false)
	binding["tool_patterns"] = patterns
	return binding
}

// sensitiveBeside answers a new config of the internal app that binds the internal connector and the connectors passed as beside.
func (s *ConfigsSuite) sensitiveBeside(beside ...map[string]any) (int, string) {
	s.useInternalApp()
	return s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "athena",
		"connectors": append([]map[string]any{sessionInternal("customers")}, beside...)})
}

// google_drive.yaml lists read_file_content in read_only_tools and not create_file.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAWriteToolThatRequiresApprovalIsAccepted() {
	status, failure := s.sensitiveBeside(approving(
		sessionGranting("google_drive", "files", "read_file_content", "create_file"), "create_file"))

	s.Equal(http.StatusCreated, status, failure)
}

func (s *ConfigsSuite) TestASensitiveConnectorBesideAWriteToolWithoutApprovalIsRefusedNamingIt() {
	status, failure := s.sensitiveBeside(sessionGranting("google_drive", "files", "read_file_content", "create_file"))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `and connector binding "files" can send data out with no person's approval: take them out of `+
		`this config, or add to each binding's require_approval its tools that do not only read: "files" create_file`)
	s.NotContains(failure, "read_file_content")
}

// Only the binding's own require_approval holds its calls (store.ConnectorBinding.RequiresApproval).
func (s *ConfigsSuite) TestApprovalOnAnotherBindingDoesNotHoldAWriteTool() {
	status, failure := s.sensitiveBeside(
		sessionGranting("google_drive", "files", "create_file"),
		approving(sessionGranting("google_drive", "drafts", "create_file"), "create_file"))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `require_approval its tools that do not only read: "files" create_file`)
	s.NotContains(failure, `"drafts" create_file`)
}

// A hold on a pattern as written holds every tool it matches, as * matches whatever the
// pattern's own * stands for.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAPatternBindingWhoseApprovalHoldsEveryPatternIsAccepted() {
	status, failure := s.sensitiveBeside(approving(patterned("code", "list_*", "create_*"), "*"))

	s.Equal(http.StatusCreated, status, failure)
}

func (s *ConfigsSuite) TestASensitiveConnectorBesideAPatternBindingHeldInPartIsRefusedNamingWhatIsNot() {
	status, failure := s.sensitiveBeside(approving(patterned("code", "list_*", "create_*"), "create_*"))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `require_approval its tools that do not only read: "code" list_*`)
	s.NotContains(failure, "create_*")
}

// path.Match takes each entry as matching its pattern, yet create_? and create_[^_] hold
// create_a and not create_issue, create_\* only a tool called create_*, and * no tool
// create_[/]* reaches with a /: none of them holds what its pattern grants.
func (s *ConfigsSuite) TestAnApprovalThatMayMissAToolItsPatternReachesDoesNotHoldIt() {
	status, failure := s.sensitiveBeside(
		approving(patterned("single", "create_*"), "create_?"),
		approving(patterned("negated", "create_*"), "create_[^_]"),
		approving(patterned("escaped", "create_*"), `create_\*`),
		approving(patterned("classed", "create_[a-z]*"), "*"))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `require_approval its tools that do not only read: "single" create_*; "negated" create_*; `+
		`"escaped" create_*; "classed" create_[a-z]*`)
}

// Code in the sandbox calls the connector's API, which no require_approval holds; a write tool
// beside it is named, the sandbox binding is not.
func (s *ConfigsSuite) TestASandboxBindingBesideASensitiveConnectorNamesNoToolToHold() {
	s.useInternalApp()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "sandbox": "daytona", "connectors": []map[string]any{sessionInternal("customers"),
			sessionGitHub("code", true), sessionGranting("google_drive", "files", "create_file")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `and connector binding "code", connector binding "files" can send data out`)
	s.Contains(failure, `require_approval its tools that do not only read: "files" create_file`)
	s.NotContains(failure, `"code" `)
}

// TestACallBesideASensitiveConnectorIsHeldForApproval: the config the check now accepts holds the write
// tool's call, as heldCall's does without the sensitive connector.
func (s *SessionConnectorsSuite) TestACallBesideASensitiveConnectorIsHeldForApproval() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	held := s.heldCall(s.client, sessionInternal("customers"))
	step := s.awaitingApprovalOn(held.events)

	s.Equal(s.client.userID, step["target_user_id"])
	s.Equal(held.before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
}

// TestAPatternCallBesideASensitiveConnectorIsHeldByAWildcardEntry: the session holds the call through
// store.ConnectorBinding.RequiresApproval, not the config check's sensitive.holdsPattern, so "*" must hold
// the ec* pattern's echo in the session too.
func (s *SessionConnectorsSuite) TestAPatternCallBesideASensitiveConnectorIsHeldByAWildcardEntry() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	binding := s.binding("crm", connector, "session", "", echo)
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"ec*"}
	binding["require_approval"] = []string{"*"}
	opened := s.client.createSession(s.session(s.config(binding, sessionInternal("customers")), map[string]string{"crm": mine}))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	request := s.utils.uuid()
	before := s.provider.Hits(fakeprovider.PathMCP)

	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", RespondRequest{Text: "ask the crm", RequestId: &request}, nil))
	step := s.awaitingApprovalOn(events)

	s.Equal(s.client.userID, step["target_user_id"])
	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
}

// TestAHoldAsOpenedOutlivesAnUpdateDroppingIt: a session opened on the internal connector and a
// held tool read the internal connector's data; a PUT that drops the internal connector and the
// hold is accepted, and the open session still holds the call (the opened binding's leg of
// checkedCall).
func (s *SessionConnectorsSuite) TestAHoldAsOpenedOutlivesAnUpdateDroppingIt() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	binding := s.binding("crm", connector, "session", "", echo)
	binding["require_approval"] = []string{"echo"}
	config := s.config(binding, sessionInternal("customers"))
	opened := s.client.createSession(s.session(config, map[string]string{"crm": mine}))
	delete(binding, "require_approval")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+config, map[string]any{
		"name": "connectors-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{binding}}, nil))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	request := s.utils.uuid()
	before := s.provider.Hits(fakeprovider.PathMCP)

	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", RespondRequest{Text: "ask the crm", RequestId: &request}, nil))
	s.awaitingApprovalOn(events)

	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
}

// TestAHoldAddedAfterTheSessionOpenedHoldsItsNextCall: the config's require_approval, read again
// at each call (the current config's leg of checkedCall), holds a tool the session opened without.
func (s *SessionConnectorsSuite) TestAHoldAddedAfterTheSessionOpenedHoldsItsNextCall() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	binding := s.binding("crm", connector, "session", "", echo)
	config := s.config(binding)
	opened := s.client.createSession(s.session(config, map[string]string{"crm": mine}))
	binding["require_approval"] = []string{"echo"}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+config, map[string]any{
		"name": "connectors-" + s.utils.uuid(), "llm": "connecting/connector-model", "connectors": []map[string]any{binding}}, nil))
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	request := s.utils.uuid()
	before := s.provider.Hits(fakeprovider.PathMCP)

	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", RespondRequest{Text: "ask the crm", RequestId: &request}, nil))
	s.awaitingApprovalOn(events)

	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
}

// A tool named create_file, held by the pattern create_*, is held as the session holds it.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAWriteToolHeldByAWildcardEntryIsAccepted() {
	status, failure := s.sensitiveBeside(approving(
		sessionGranting("google_drive", "files", "read_file_content", "create_file"), "create_*"))

	s.Equal(http.StatusCreated, status, failure)
}

// TestARefusalNamingNoConnectorToolSaysWhatItSaidBefore is a control: f38926d2 answered this
// 400 with the same message (ai-1847/author-1.md, «Base probe»), there beside an MCP server,
// and c467ee4d6 beside a networked sandbox (ai-2538/author-1.md, «Base probe»).
func (s *ConfigsSuite) TestARefusalNamingNoConnectorToolSaysWhatItSaidBefore() {
	s.useInternalApp()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{sessionInternal("customers")},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, and the sandbox's `+
		`network access can send data out with no person's approval: take them out of this config`, failure)
}

// TestAPatternBindingOfAConnectorThatOnlyReadsNeedsNoApproval is a control: the internal connector's source
// says outbound: false, and f38926d2 answered 201 (ai-1847/author-1.md, «Base probe»).
func (s *ConfigsSuite) TestAPatternBindingOfAConnectorThatOnlyReadsNeedsNoApproval() {
	more := sessionInternal("more")
	more["tools"] = []map[string]any{}
	more["tool_patterns"] = []string{"*"}

	status, failure := s.sensitiveBeside(more)

	s.Equal(http.StatusCreated, status, failure)
}
