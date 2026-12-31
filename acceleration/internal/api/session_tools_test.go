//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/transitional"
)

// A tool a caller declares with an approval reaches the session's spec, which is what makes
// its calls wait for a person; one with no question asks with the name of the tool.
func TestADeclaredToolsApprovalReachesTheSpec(t *testing.T) {
	client := SessionToolExecutorClient
	message, reason := "Only your city is shared.", "purpose"
	tools := []SessionTool{
		{Name: "athena_device_location", Description: "Where they are", Executor: &client,
			Approval: &SessionToolApproval{Title: "Share your location?", Message: &message, ReasonArgument: &reason}},
		{Name: "athena_read_canvas", Description: "Read a canvas", Approval: &SessionToolApproval{}},
	}
	spec := testSessionSpec(CreateSessionRequest{Tools: &tools}, "acme", nil)
	require.Len(t, spec.Tools, 2)
	require.True(t, spec.Tools[0].Client)
	require.Equal(t, &harness.ToolApproval{Title: "Share your location?", Message: "Only your city is shared.", ReasonArgument: "purpose"}, spec.Tools[0].Approval)
	require.NotNil(t, spec.Tools[1].Approval, "an approval with no question still holds the tool")
	require.Equal(t, "athena_read_canvas", spec.Tools[1].ApprovalTitle())
}

type SessionToolsSuite struct {
	RouterSuite
}

func TestSessionToolsSuite(t *testing.T) {
	runSuite(t, new(SessionToolsSuite))
}

// SetupSuite has sessions offer what the suite's workers host, as cmd/router does.
func (s *SessionToolsSuite) SetupSuite() {
	s.RouterSuite.SetupSuite()
	s.manager.HostTools(s.dispatch)
}

func (s *SessionToolsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SessionToolsSuite) TestADeclaredToolsPoliciesReachTheSpec() {
	interruptible, timeout := true, 5000
	tools := []SessionTool{
		{Name: "search_flights", Description: "Search for flights", Interruptible: &interruptible, TimeoutMs: &timeout},
		{Name: "book_flight", Description: "Book a flight"},
	}

	spec := testSessionSpec(CreateSessionRequest{Tools: &tools}, "acme", nil)

	s.Require().Len(spec.Tools, 2)
	s.True(spec.Tools[0].Interruptible)
	s.Equal(5*time.Second, spec.Tools[0].Timeout)
	s.False(spec.Tools[1].Interruptible, "a tool outlives an interruption unless it says otherwise")
	s.Zero(spec.Tools[1].Timeout, "a tool naming no timeout takes the session's")
}

func (s *SessionToolsSuite) TestANegativeToolTimeoutIsRefused() {
	request := textSession(nil)
	timeout := -1
	request.Tools = &[]SessionTool{{Name: "search_flights", Description: "Search for flights", TimeoutMs: &timeout}}

	s.Equal(http.StatusBadRequest, s.serverClient.do(http.MethodPost, "/v1/agents/sessions", request, nil))
}

func (s *SessionToolsSuite) TestASessionSaysWhatItsModelIsOffered() {
	request := textSession(nil)
	request.Tools = &[]SessionTool{{
		Name: "lookup_order", Description: "find an order by its number",
		Parameters: &map[string]any{"type": "object", "properties": map[string]any{"number": map[string]any{"type": "string"}}},
	}}
	opened := s.serverClient.createSession(request)

	var offered OfferedTools
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+opened.Id+"/tools", nil, &offered))
	s.Require().NotEmpty(offered.Tools)
	s.Equal("lookup_order", offered.Tools[0].Name)
	s.Equal("find an order by its number", offered.Tools[0].Description)
	s.Equal("object", offered.Tools[0].Parameters["type"])
	var total int64
	for _, tool := range offered.Tools {
		s.Positive(tool.Tokens, tool.Name)
		total += tool.Tokens
	}
	s.Equal(total, offered.Tokens)
}

// The names of the phone tools stay the phone's: a session with no phone line is offered
// neither, though its device declared them.
func (s *SessionToolsSuite) TestADevicesToolNamedAsAPhoneToolIsNotOfferedWithoutAPhoneLine() {
	request := textSession(nil)
	request.ConfigId = s.configAllowingTools(lookupOrder, "transfer", "press")
	request.Tools = &[]SessionTool{s.lookupOrder(), {Name: "transfer", Description: "hand over"}, {Name: "press", Description: "press keys"}}
	opened := s.client.createSession(request)

	sources := s.toolSourcesAs(s.serverClient.actingFor(s.client), opened.Id)
	s.Equal("session", sources[lookupOrder])
	s.NotContains(sources, "transfer")
	s.NotContains(sources, "press")
}

func (s *SessionToolsSuite) TestASessionSaysWhereEachToolItIsOfferedCameFrom() {
	agent := "agent-" + s.utils.uuid()
	s.await(s.serverClient.opens("/v1/dispatch"), "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], agent,
		[]dispatch.Tool{{Name: "investigate_sdk", Description: "Read SDK source"}}, time.Minute))

	request := textSession(nil)
	request.AgentId = &agent
	request.Tools = &[]SessionTool{{Name: "lookup_order", Description: "find an order by its number"}}
	opened := s.serverClient.createSession(request)

	sources := s.toolSources(opened.Id)
	s.Equal("session", sources["lookup_order"])
	s.Equal("worker", sources["investigate_sdk"])
	for name, source := range sources {
		if name != "lookup_order" && name != "investigate_sdk" {
			s.Equal("builtin", source, name)
		}
	}
}

func (s *SessionToolsSuite) TestASessionOpenedWithNoWorkerHostingItsAgentHasNoWorkerTools() {
	agent := "agent-" + s.utils.uuid()
	request := textSession(nil)
	request.AgentId = &agent
	opened := s.serverClient.createSession(request)

	for name, source := range s.toolSources(opened.Id) {
		s.NotEqual("worker", source, name)
	}
}

// A worker's tool that no tool group of the agent names is not offered, and the list names it,
// so whoever set the agent up can tell it from a tool no worker hosts.
func (s *SessionToolsSuite) TestASessionNamesTheWorkersToolsNoGroupOfItsAgentNames() {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "hosted-" + s.utils.uuid(), "llm": "connecting/connector-model",
		"tools": []map[string]any{{"name": "outside", "tools": []string{"weather_lookup"}}},
	}, &config))
	s.await(s.serverClient.opens("/v1/dispatch"), "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], dispatch.EveryAgent, []dispatch.Tool{
		{Name: "weather_lookup", Description: "The app's weather"},
		{Name: "refund_order", Description: "The app's refunds"},
	}, time.Minute))

	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &config.Id})

	offered := s.offeredTools(opened.Id)
	s.Require().NotNil(offered.UngroupedWorkerTools)
	s.Equal([]string{"refund_order"}, *offered.UngroupedWorkerTools)
	sources := map[string]string{}
	for _, tool := range offered.Tools {
		sources[tool.Name] = tool.Source
	}
	s.Equal("worker", sources["weather_lookup"])
	s.NotContains(sources, "refund_order")
}

// A session no worker gave a tool to says so with an empty list, which an older router that
// does not send the list cannot be mistaken for.
func (s *SessionToolsSuite) TestASessionNoWorkerHostedForLeavesNoWorkersToolOut() {
	opened := s.serverClient.createSession(textSession(nil))

	offered := s.offeredTools(opened.Id)
	s.Require().NotNil(offered.UngroupedWorkerTools)
	s.Empty(*offered.UngroupedWorkerTools)
}

func (s *SessionToolsSuite) TestASessionTheRouterLetGoOfDoesNotSayWhichWorkersToolsItLeftOut() {
	id := s.utils.uuid()
	s.Require().NoError(s.store.Sessions.Upsert(context.Background(), &store.AgentSession{
		ID: id, CustomerID: s.customerID(), AgentName: "support", AgentID: "support", State: store.SessionClosed,
	}))
	s.Require().NoError(s.store.SessionTools.Upsert(context.Background(), s.customerID(), id, []store.ToolDefinition{
		{Name: "investigate_sdk", Description: "Read SDK source", Source: "worker"},
	}))

	s.Nil(s.offeredTools(id).UngroupedWorkerTools, "what was left out is not kept")
}

// offeredTools is what GET /v1/agents/sessions/{id}/tools answers for the session.
func (s *SessionToolsSuite) offeredTools(sessionID string) OfferedTools {
	var offered OfferedTools
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+sessionID+"/tools", nil, &offered))
	return offered
}

func (s *SessionToolsSuite) TestASessionTheRouterLetGoOfSaysWhereItsToolsCameFrom() {
	id := s.utils.uuid()
	s.Require().NoError(s.store.Sessions.Upsert(context.Background(), &store.AgentSession{
		ID: id, CustomerID: s.customerID(), AgentName: "support", AgentID: "support", State: store.SessionClosed,
	}))
	s.Require().NoError(s.store.SessionTools.Upsert(context.Background(), s.customerID(), id, []store.ToolDefinition{
		{Name: "investigate_sdk", Description: "Read SDK source", Source: "worker"},
		{Name: "lookup_order", Description: "find an order by its number"},
	}))

	sources := s.toolSources(id)
	s.Equal("worker", sources["investigate_sdk"])
	s.Empty(sources["lookup_order"], "a tool kept before sources were recorded names none")
}

func (s *SessionToolsSuite) TestAToolGivenToARunningSessionIsCalledOverItsSocket() {
	opened := s.serverClient.createSession(CreateSessionRequest{
		Llm: pointerTo("tooling/tool-model"), Incognito: pointerTo(true),
	})
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "where is my order"}, nil))

	asked := s.await(watching, "tool_call")
	s.Equal(lookupOrder, asked["name"])
	s.Equal(`{"order":"12"}`, asked["arguments"])
}

func (s *SessionToolsSuite) TestWithdrawingAToolWaitsForItsCallInFlight() {
	request := CreateSessionRequest{Llm: pointerTo("tooling/tool-model"), Incognito: pointerTo(true)}
	request.Tools = &[]SessionTool{s.lookupOrder()}
	opened := s.serverClient.createSession(request)
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "where is my order"}, nil))
	asked := s.await(watching, "tool_call")

	withdrawn := make(chan int, 1)
	go func() {
		withdrawn <- s.serverClient.do(http.MethodDelete,
			"/v1/agents/sessions/"+opened.Id+"/tools/"+lookupOrder, nil, nil)
	}()
	s.Never(func() bool { return len(withdrawn) > 0 }, time.Second, 50*time.Millisecond,
		"the tool was withdrawn while a call of it was waiting for its answer")

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))
	select {
	case status := <-withdrawn:
		s.Equal(http.StatusNoContent, status)
	case <-time.After(settleFor):
		s.Fail("the tool was not withdrawn once its call was answered")
	}
	s.NotContains(s.toolSources(opened.Id), lookupOrder)
}

func (s *SessionToolsSuite) TestAWatcherThatNamesItsToolsIsAskedToRunOneItsSideAdded() {
	opened := s.serverClient.createSession(CreateSessionRequest{
		Llm: pointerTo("tooling/tool-model"), Incognito: pointerTo(true),
	})
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events?tools=track_parcel")
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "where is my order"}, nil))

	asked := s.await(watching, "tool_call")
	s.Equal(lookupOrder, asked["name"])
	s.Equal(true, asked["run"])
}

func (s *SessionToolsSuite) TestAToolGivenToARunningSessionIsListedAsTheCallersAndGoesWhenWithdrawn() {
	opened := s.serverClient.createSession(textSession(nil))

	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
	s.Equal("session", s.toolSources(opened.Id)[lookupOrder])

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/"+lookupOrder, nil, nil))
	s.NotContains(s.toolSources(opened.Id), lookupOrder)
}

// The SDKs watch a fork with the tools its parent has now, which holds only while the router
// forks a running session with them rather than with the ones it opened with.
func (s *SessionToolsSuite) TestAForkOfARunningSessionIsOfferedTheToolsItHasNow() {
	request := textSession(nil)
	request.Tools = &[]SessionTool{{Name: "check_stock", Description: "check an item is in stock"}}
	opened := s.serverClient.createSession(request)
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/check_stock", nil, nil))

	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{Messages: pointerTo(false)}, &forked))

	sources := s.toolSources(forked.Id)
	s.Equal("session", sources[lookupOrder], "the tool added while the parent ran")
	s.NotContains(sources, "check_stock", "the tool the parent opened with and withdrew")
}

func (s *SessionToolsSuite) TestAToolTheCallerAlreadyHasIsNotAddedAgain() {
	opened := s.serverClient.createSession(textSession(nil))
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
	again := s.lookupOrder()
	again.Description = "find an order by its tracking code"

	s.Equal(http.StatusConflict, s.addTools(s.serverClient, opened.Id, again),
		"changing a tool in place would run a call of it half under each declaration")

	var offered OfferedTools
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+opened.Id+"/tools", nil, &offered))
	var descriptions []string
	for _, tool := range offered.Tools {
		if tool.Name == lookupOrder {
			descriptions = append(descriptions, tool.Description)
		}
	}
	s.Equal([]string{"find an order by its number"}, descriptions)
}

// aLongToolName is a tool name far past what an answer should repeat, and its start: the part
// an answer may carry.
func aLongToolName() (name, kept string) {
	name = "tool_" + strings.Repeat("n", 20*quote.Limit)
	return name, name[:quote.Limit]
}

// A guest can send a tool name of any length, so the answer that refuses the tool repeats
// only the start of it.
func (s *SessionToolsSuite) TestASessionRefusedForAToolWithALongNameRepeatsOnlyTheStartOfIt() {
	name, kept := aLongToolName()
	for label, tools := range map[string][]SessionTool{
		"no description": {{Name: name}},
		"declared twice": {{Name: name, Description: "one"}, {Name: name, Description: "two"}},
	} {
		request := textSession(nil)
		request.Tools = &tools

		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", request)

		s.Equal(http.StatusBadRequest, status, label)
		s.Contains(string(body), kept, label)
		s.NotContains(string(body), kept+"n", label)
		s.Less(len(body), 1000, label)
	}
}

// A short name is told whole, in the words the answer always had.
func (s *SessionToolsSuite) TestASessionRefusedForAShortToolNameSaysItWhole() {
	request := textSession(nil)
	request.Tools = &[]SessionTool{{Name: "book_flight"}}

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", request)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"message":"the tool \"book_flight\" has no description"`)
}

func (s *SessionToolsSuite) TestToolsGivenToARunningSessionAreRefusedWithOnlyTheStartOfALongName() {
	name, kept := aLongToolName()
	opened := s.serverClient.createSession(textSession(nil))
	s.Require().Equal(http.StatusNoContent,
		s.addTools(s.serverClient, opened.Id, SessionTool{Name: name, Description: "first"}))

	for label, tools := range map[string][]SessionTool{
		"no description":          {{Name: name + "x"}},
		"declared twice together": {{Name: name + "y", Description: "one"}, {Name: name + "y", Description: "two"}},
		"already the caller's":    {{Name: name, Description: "again"}},
	} {
		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
			AddSessionToolsRequest{Tools: tools})

		s.GreaterOrEqual(status, http.StatusBadRequest, label)
		s.Less(status, http.StatusInternalServerError, label)
		s.Contains(string(body), kept, label)
		s.NotContains(string(body), kept+"nn", label)
		s.Less(len(body), 1000, label)
	}
}

// Any refusal of a request field repeats the value as it was sent, up to the limit, and drops a
// longer one: a field that is not a tool name has the same bound.
func (s *SessionToolsSuite) TestARefusedValueLongerThanTheLimitIsNotRepeated() {
	refused := func(value string) string {
		request := map[string]any{"tools": []any{map[string]any{"name": "a", "description": "b", "executor": value}}}
		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", request)
		s.Equal(http.StatusBadRequest, status)
		return string(body)
	}
	atLimit := strings.Repeat("x", quote.Limit)

	s.Contains(refused(atLimit), atLimit)
	s.NotContains(refused(atLimit+"x"), atLimit)
}

// A device's refusal is bounded: what it sent is echoed only in part. A guest has no session.tools,
// so the device is a signed-in user's.
func (s *SessionToolsSuite) TestADeviceSendingAToolWithALongNameIsToldOnlyTheStartOfIt() {
	name, kept := aLongToolName()
	request := textSession(nil)
	request.ConfigId = s.configAllowingTools(name)
	request.Tools = &[]SessionTool{{Name: name}}

	status, body := s.client.call(http.MethodPost, "/v1/agents/sessions", request)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), kept)
	s.NotContains(string(body), kept+"n")
	s.Less(len(body), 1000)

	request.Tools = &[]SessionTool{{Name: name, Description: "mine"}}
	opened := s.client.createSession(request)

	status, body = s.client.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{Name: name, Description: "again"}}})

	s.Equal(http.StatusConflict, status)
	s.Contains(string(body), kept)
	s.NotContains(string(body), kept+"n")
	s.Less(len(body), 1000)
}

func (s *SessionToolsSuite) TestAShortNameOfAToolTheCallerAlreadyHasIsToldWhole() {
	opened := s.serverClient.createSession(textSession(nil))
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{s.lookupOrder()}})

	s.Equal(http.StatusConflict, status)
	s.Contains(string(body), `the caller of the session already has the tool \"`+lookupOrder+`\"`)
}

func (s *SessionToolsSuite) TestAToolNamedAsAWorkersWithALongNameIsRefusedWithOnlyTheStartOfIt() {
	name, kept := aLongToolName()
	agent := "agent-" + s.utils.uuid()
	s.await(s.serverClient.opens("/v1/dispatch"), "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], agent,
		[]dispatch.Tool{{Name: name, Description: "Read SDK source"}}, time.Minute))
	request := textSession(nil)
	request.AgentId = &agent
	opened := s.serverClient.createSession(request)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{Name: name, Description: "mine"}}})

	s.Equal(http.StatusConflict, status)
	s.Contains(string(body), kept)
	s.NotContains(string(body), kept+"n")
	s.Less(len(body), 1000)
}

func (s *SessionToolsSuite) TestANameAWorkerHostsCannotBeTheCallersTool() {
	agent := "agent-" + s.utils.uuid()
	s.await(s.serverClient.opens("/v1/dispatch"), "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], agent,
		[]dispatch.Tool{{Name: "investigate_sdk", Description: "Read SDK source"}}, time.Minute))
	request := textSession(nil)
	request.AgentId = &agent
	opened := s.serverClient.createSession(request)

	s.Equal(http.StatusConflict, s.addTools(s.serverClient, opened.Id,
		SessionTool{Name: "investigate_sdk", Description: "Read my own source"}))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/investigate_sdk", nil, nil),
		"a worker's tool is not the caller's to withdraw")
	s.Equal("worker", s.toolSources(opened.Id)["investigate_sdk"])
}

func (s *SessionToolsSuite) TestWithdrawingAToolTheCallerDoesNotHaveIsNotFound() {
	opened := s.serverClient.createSession(textSession(nil))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/"+lookupOrder, nil, nil))
}

func (s *SessionToolsSuite) TestASessionThatStoppedTakesNoTools() {
	opened := s.serverClient.createSession(textSession(nil))
	s.serverClient.stopSession(opened.Id)

	s.Equal(http.StatusNotFound, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
}

func (s *SessionToolsSuite) TestADeviceGivesToolsToTheSessionItOpened() {
	device := s.data.createUser()
	request := textSession(nil)
	request.ConfigId = s.configAllowingTools(lookupOrder)
	opened := device.createSession(request)

	s.Equal(http.StatusNoContent, s.addTools(device, opened.Id, s.lookupOrder()))
	s.Equal(http.StatusNoContent, device.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/"+lookupOrder, nil, nil))
}

func (s *SessionToolsSuite) TestADeviceCannotDeclareToolsWhenOpeningASessionWithoutAConfig() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	request := textSession(nil)
	request.Tools = &[]SessionTool{{Name: "refund_order", Description: "refund an order"}}

	status, body := s.client.call(http.MethodPost, "/v1/agents/sessions", request)

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"code":"tool_not_configured"`)
	s.Contains(string(body), `\"refund_order\"`)
	s.Equal(1.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionToolsSuite) TestWithTheSwitchOffADeviceCanDeclareAndAddToolsWithoutAConfig() {
	device := s.data.createUser()
	request := textSession(nil)
	request.Tools = &[]SessionTool{{Name: "refund_order", Description: "refund an order"}}
	opened := device.createSession(request)

	s.Equal("session", s.toolSources(opened.Id)["refund_order"])
	s.Equal(1.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeWouldChange))

	s.Require().Equal(http.StatusNoContent, s.addTools(device, opened.Id, s.lookupOrder()))
	s.Equal("session", s.toolSources(opened.Id)[lookupOrder])
	s.Equal(2.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeWouldChange))
	s.Zero(s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionToolsSuite) TestADeviceCanOpenASessionWithoutAConfigWhenItDeclaresNoTools() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	opened := s.client.createSession(textSession(nil))

	s.NotEmpty(opened.Id)
	s.Zero(s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionToolsSuite) TestADeviceCannotAddToolsToASessionWithoutAConfig() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	device := s.data.createUser()
	opened := device.createSession(textSession(nil))

	status, body := device.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{Name: "refund_order", Description: "refund an order"}}})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"code":"tool_not_configured"`)
	s.Contains(string(body), `\"refund_order\"`)
	s.NotContains(s.toolSources(opened.Id), "refund_order")
	s.Equal(1.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionToolsSuite) TestABackendCanDeclareAndAddToolsOnASessionWithoutAConfig() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	request := textSession(nil)
	request.Tools = &[]SessionTool{{Name: "refund_order", Description: "refund an order"}}
	opened := s.serverClient.createSession(request)

	s.Equal("session", s.toolSources(opened.Id)["refund_order"])
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, s.lookupOrder()))
	s.Equal("session", s.toolSources(opened.Id)[lookupOrder])
	s.Zero(s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeWouldChange))
	s.Zero(s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionToolsSuite) TestADeviceCannotDeclareToolsOnASessionABackendOpenedForIt() {
	device := s.data.createUser()
	opened := s.serverClient.actingFor(device).createSession(textSession(nil))

	s.Equal(http.StatusForbidden, s.addTools(device, opened.Id, s.lookupOrder()),
		"a backend's tools are run by the backend, which would never be asked for the device's")
}

func (s *SessionToolsSuite) TestAnotherUsersDeviceIsToldTheSessionDoesNotExist() {
	opened := s.data.createUser().createSession(textSession(nil))

	s.Equal(http.StatusNotFound, s.addTools(s.data.createUser(), opened.Id, s.lookupOrder()))
}

func (s *SessionToolsSuite) TestAnotherAppCannotGiveASessionTools() {
	opened := s.serverClient.createSession(textSession(nil))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return s.addTools(as, opened.Id, s.lookupOrder())
	})
}

// configAllowingTools is the id of an agent config whose tool group allows names. Setting
// loading lets the group also list a built-in tool's name without shadowing it.
func (s *SessionToolsSuite) configAllowingTools(names ...string) *string {
	var config AgentConfig
	loading := ToolLoadingFull
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name:  "tools-" + s.utils.uuid(),
		Tools: &[]ToolGroup{{Name: "allowed", Loading: &loading, Tools: names}},
	}, &config))
	return &config.Id
}

// configDefiningLookupOrder is the id of an agent config whose group defines lookup_order with
// its own description, schema, title and approval question.
func (s *SessionToolsSuite) configDefiningLookupOrder() *string {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "orders-" + s.utils.uuid(),
		Tools: &[]ToolGroup{{Name: "orders", Tools: []string{lookupOrder}, Definitions: &[]ToolDefinition{{
			Name: lookupOrder, Description: "the config's words for it", DisplayTitle: pointerTo("The config's title"),
			Parameters: &map[string]any{"type": "object", "properties": map[string]any{"config": map[string]any{"type": "string"}}},
			Approval:   &SessionToolApproval{Title: "The config's question?"},
		}}}},
	}, &config))
	return &config.Id
}

// declaredLookupOrder is lookup_order as a caller declares it, with a title and a question.
func (s *SessionToolsSuite) declaredLookupOrder() SessionTool {
	tool := s.lookupOrder()
	tool.DisplayTitle = pointerTo("Looking up your order")
	tool.Approval = &SessionToolApproval{Title: "Look up your order?"}
	return tool
}

// assertOfferedAsDeclared asserts that the running session holds lookup_order as
// declaredLookupOrder declares it.
func (s *SessionToolsSuite) assertOfferedAsDeclared(sessionID string) {
	held, ok := s.manager.Get(sessionID, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "session %s is held here", sessionID)
	s.Equal([]harness.Tool{{
		Name: lookupOrder, Description: "find an order by its number", Parameters: map[string]any{"type": "object"},
		DisplayTitle: "Looking up your order", Approval: &harness.ToolApproval{Title: "Look up your order?"},
	}}, held.Spec().Tools)
}

// The router does not read a group's definitions yet. A session offers a function as its caller
// declared it, whatever the config defines.
func (s *SessionToolsSuite) TestADevicesSessionUnderAConfigThatDefinesAFunctionHoldsTheDevicesDefinition() {
	request := textSession(nil)
	request.ConfigId = s.configDefiningLookupOrder()
	request.Tools = &[]SessionTool{s.declaredLookupOrder()}

	opened := s.client.createSession(request)

	s.assertOfferedAsDeclared(opened.Id)
}

func (s *SessionToolsSuite) TestABackendsSessionUnderAConfigThatDefinesAFunctionHoldsTheBackendsDefinition() {
	request := textSession(nil)
	request.ConfigId = s.configDefiningLookupOrder()
	request.Tools = &[]SessionTool{s.declaredLookupOrder()}

	opened := s.serverClient.createSession(request)

	s.assertOfferedAsDeclared(opened.Id)
}

func (s *SessionToolsSuite) TestAFunctionADeviceAddsUnderAConfigThatDefinesItIsOfferedAsTheDeviceDeclaredIt() {
	device := s.data.createUser()
	request := textSession(nil)
	request.ConfigId = s.configDefiningLookupOrder()
	opened := device.createSession(request)

	s.Require().Equal(http.StatusNoContent, s.addTools(device, opened.Id, s.declaredLookupOrder()))

	var offered OfferedTool
	for _, tool := range s.offeredTools(opened.Id).Tools {
		if tool.Name == lookupOrder {
			offered = tool
		}
	}
	s.Equal("find an order by its number", offered.Description)
	s.Equal(map[string]any{"type": "object"}, offered.Parameters)
}

// addTools gives the session tools as caller, answering the status.
func (s *SessionToolsSuite) addTools(caller *testClient, sessionID string, tools ...SessionTool) int {
	return caller.do(http.MethodPost, "/v1/agents/sessions/"+sessionID+"/tools",
		AddSessionToolsRequest{Tools: tools}, nil)
}

func (s *SessionToolsSuite) lookupOrder() SessionTool {
	return SessionTool{Name: lookupOrder, Description: "find an order by its number",
		Parameters: &map[string]any{"type": "object"}}
}

// toolSources is where each tool a session is offered came from, by name.
func (s *SessionToolsSuite) toolSources(sessionID string) map[string]string {
	return s.toolSourcesAs(s.serverClient, sessionID)
}

// toolSourcesAs is toolSources read by the client given.
func (s *SessionToolsSuite) toolSourcesAs(as *testClient, sessionID string) map[string]string {
	var offered OfferedTools
	s.Require().Equal(http.StatusOK,
		as.do(http.MethodGet, "/v1/agents/sessions/"+sessionID+"/tools", nil, &offered))
	sources := map[string]string{}
	for _, tool := range offered.Tools {
		sources[tool.Name] = tool.Source
	}
	return sources
}

func (s *SessionToolsSuite) TestASessionTheRouterLetGoOfListsWhatItWasOffered() {
	id := s.utils.uuid()
	s.Require().NoError(s.store.Sessions.Upsert(context.Background(), &store.AgentSession{
		ID: id, CustomerID: s.customerID(), AgentName: "support", AgentID: "support", State: store.SessionClosed,
	}))
	s.Require().NoError(s.store.SessionTools.Upsert(context.Background(), s.customerID(), id, []store.ToolDefinition{
		{Name: "lookup_order", Description: "find an order by its number", Parameters: map[string]any{"type": "object"}},
	}))

	var offered OfferedTools
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+id+"/tools", nil, &offered))
	s.Require().Len(offered.Tools, 1)
	s.Equal("lookup_order", offered.Tools[0].Name)
	s.Equal("object", offered.Tools[0].Parameters["type"])
	s.Equal(offered.Tools[0].Tokens, offered.Tokens)
}

func (s *SessionToolsSuite) TestASessionTheRouterDoesNotHoldHasNoToolsToList() {
	s.Equal(http.StatusNotFound,
		s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+s.utils.uuid()+"/tools", nil, nil))
}

// sessionToolParamsOfBytes returns a JSON Schema map whose unescaped JSON size is exactBytes (must be >= 8).
func sessionToolParamsOfBytes(exactBytes int) *map[string]any {
	params := map[string]any{"a": strings.Repeat("x", exactBytes-8)}
	return &params
}

func (s *SessionToolsSuite) TestADeviceToolWithAnOversizedDescriptionIsRefusedOnCreate() {
	atLimit := textSession(nil)
	atLimit.Tools = &[]SessionTool{{
		Name: "describe", Description: strings.Repeat("é", session.MaxCallerToolDescription),
	}}
	s.Equal(http.StatusCreated, s.client.do(http.MethodPost, "/v1/agents/sessions", atLimit, nil))

	overLimit := textSession(nil)
	overLimit.Tools = &[]SessionTool{{
		Name: "describe", Description: strings.Repeat("a", session.MaxCallerToolDescription+1),
	}}
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", overLimit)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.description")
}

func (s *SessionToolsSuite) TestADeviceToolWithOversizedParametersIsRefusedOnCreate() {
	atLimit := textSession(nil)
	atLimit.Tools = &[]SessionTool{{
		Name: "search", Description: "Search records.",
		Parameters: sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes),
	}}
	s.Equal(http.StatusCreated, s.client.do(http.MethodPost, "/v1/agents/sessions", atLimit, nil))

	overLimit := textSession(nil)
	overLimit.Tools = &[]SessionTool{{
		Name: "search", Description: "Search records.",
		Parameters: sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes + 1),
	}}
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", overLimit)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less as JSON", session.MaxCallerToolParametersBytes),
		failure.ExceptionFields["tools.0.parameters"])
}

func (s *SessionToolsSuite) TestADeviceToolWithDeeplyNestedParametersIsRefusedOnCreate() {
	atLimit := textSession(nil)
	atLimitParams := map[string]any{"a": nested(session.MaxCallerToolParametersDepth-1, false)}
	atLimit.Tools = &[]SessionTool{{Name: "deep", Description: "Nested schema.", Parameters: &atLimitParams}}
	s.Equal(http.StatusCreated, s.client.do(http.MethodPost, "/v1/agents/sessions", atLimit, nil))

	overLimit := textSession(nil)
	overLimitParams := map[string]any{"a": nested(session.MaxCallerToolParametersDepth, false)}
	overLimit.Tools = &[]SessionTool{{Name: "deep", Description: "Nested schema.", Parameters: &overLimitParams}}
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", overLimit)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must have %d levels or fewer", session.MaxCallerToolParametersDepth),
		failure.ExceptionFields["tools.0.parameters"])
}

func (s *SessionToolsSuite) TestADeviceSendingTooManyToolsIsRefusedOnCreate() {
	tools := make([]SessionTool, session.MaxCallerTools)
	for i := range tools {
		tools[i] = SessionTool{Name: fmt.Sprintf("tool_%d", i), Description: "A small tool."}
	}
	atLimit := textSession(nil)
	atLimit.Tools = &tools
	s.Equal(http.StatusCreated, s.client.do(http.MethodPost, "/v1/agents/sessions", atLimit, nil))

	over := append(tools, SessionTool{Name: "tool_over", Description: "One too many."})
	overLimit := textSession(nil)
	overLimit.Tools = &over
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", overLimit)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools")
}

func (s *SessionToolsSuite) TestADeviceSendingToolsExceedingTotalSizeIsRefusedOnCreate() {
	tools := make([]SessionTool, 5)
	for i := range tools {
		tools[i] = SessionTool{
			Name:        fmt.Sprintf("big_%d", i),
			Description: "Under the per-tool cap, over the session total.",
			Parameters:  sessionToolParamsOfBytes(14 << 10),
		}
	}
	request := textSession(nil)
	request.Tools = &tools

	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", request)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less in total", session.MaxCallerToolsBytes),
		failure.ExceptionFields["tools"])
}

func (s *SessionToolsSuite) TestADeviceAddingOversizedToolDescriptionOrParametersIsRefused() {
	opened := s.client.createSession(textSession(nil))

	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{
			Name: "big_desc", Description: strings.Repeat("a", session.MaxCallerToolDescription+1),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.description")

	status, failure = s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{
			Name: "big_params", Description: "ok",
			Parameters: sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes + 1),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less as JSON", session.MaxCallerToolParametersBytes),
		failure.ExceptionFields["tools.0.parameters"])
}

func (s *SessionToolsSuite) TestADeviceCannotExceedTotalToolCountAcrossAddSessionToolsCalls() {
	initial := make([]SessionTool, 40)
	for i := range initial {
		initial[i] = SessionTool{Name: fmt.Sprintf("tool_%d", i), Description: "ok"}
	}
	request := textSession(nil)
	request.Tools = &initial
	opened := s.client.createSession(request)

	second := make([]SessionTool, session.MaxCallerTools-len(initial))
	for i := range second {
		second[i] = SessionTool{Name: fmt.Sprintf("tool_%d", len(initial)+i), Description: "ok"}
	}
	s.Require().Equal(http.StatusNoContent, s.addTools(s.client, opened.Id, second...))

	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{Name: "tool_over", Description: "ok"}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must have %d items or fewer", session.MaxCallerTools), failure.ExceptionFields["tools"])
	s.NotContains(s.toolSourcesAs(s.serverClient.actingFor(s.client), opened.Id), "tool_over")

	// Removing one tool frees a slot so adding one succeeds.
	s.Require().Equal(http.StatusNoContent, s.client.do(http.MethodDelete,
		"/v1/agents/sessions/"+opened.Id+"/tools/tool_0", nil, nil))
	s.Equal(http.StatusNoContent, s.addTools(s.client, opened.Id, SessionTool{Name: "tool_replacement", Description: "ok"}))
}

func (s *SessionToolsSuite) TestADeviceCannotExceedTotalToolSizeAcrossAddSessionToolsCalls() {
	initial := make([]SessionTool, 3)
	for i := range initial {
		initial[i] = SessionTool{
			Name:        fmt.Sprintf("chunk_%d", i),
			Description: "ok",
			Parameters:  sessionToolParamsOfBytes(15 << 10),
		}
	}
	request := textSession(nil)
	request.Tools = &initial
	opened := s.client.createSession(request)

	// A fourth 15 KiB tool fits within the 64 KiB session total (~60 KiB).
	s.Require().Equal(http.StatusNoContent, s.addTools(s.client, opened.Id, SessionTool{
		Name: "chunk_3", Description: "ok", Parameters: sessionToolParamsOfBytes(15 << 10),
	}))

	// A fifth 10 KiB tool pushes the session past 64 KiB and is refused without dropping prior tools.
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{
			Name: "chunk_4", Description: "ok", Parameters: sessionToolParamsOfBytes(10 << 10),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less in total", session.MaxCallerToolsBytes), failure.ExceptionFields["tools"])
	sources := s.toolSourcesAs(s.serverClient.actingFor(s.client), opened.Id)
	s.Equal("session", sources["chunk_3"])
	s.NotContains(sources, "chunk_4")
}

func (s *SessionToolsSuite) TestADeviceSendingOversizedToolsOnResumeIsRefused() {
	opened := s.client.createSession(textSession(nil))

	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{{
			Name: "big_desc", Description: strings.Repeat("a", session.MaxCallerToolDescription+1),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.description")

	status, failure = s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{{
			Name: "big_params", Description: "ok",
			Parameters: sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes + 1),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less as JSON", session.MaxCallerToolParametersBytes),
		failure.ExceptionFields["tools.0.parameters"])

	tooMany := make([]SessionTool, session.MaxCallerTools+1)
	for i := range tooMany {
		tooMany[i] = SessionTool{Name: fmt.Sprintf("tool_%d", i), Description: "ok"}
	}
	status, failure = s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &tooMany})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools")

	overTotal := make([]SessionTool, 5)
	for i := range overTotal {
		overTotal[i] = SessionTool{Name: fmt.Sprintf("big_%d", i), Description: "ok", Parameters: sessionToolParamsOfBytes(14 << 10)}
	}
	status, failure = s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &overTotal})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(fmt.Sprintf("must be %d bytes or less in total", session.MaxCallerToolsBytes),
		failure.ExceptionFields["tools"])
}

func (s *SessionToolsSuite) TestADeviceOversizedToolsAreRefusedBeforeConfigAllowListCheck() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	overCreate := textSession(nil)
	overCreate.Tools = &[]SessionTool{{
		Name: "unconfigured_big", Description: strings.Repeat("a", session.MaxCallerToolDescription+1),
	}}
	status, failure := s.client.failureDetail(http.MethodPost, "/v1/agents/sessions", overCreate)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.description")

	// Under an agent config that allows the tool name, valid tools pass and oversized ones are still refused.
	configID := s.configAllowingTools("allowed_tool", "added_tool")
	validCreate := textSession(nil)
	validCreate.ConfigId = configID
	validCreate.Tools = &[]SessionTool{{Name: "allowed_tool", Description: "ok"}}
	opened := s.client.createSession(validCreate)

	status, failure = s.client.failureDetail(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/tools",
		AddSessionToolsRequest{Tools: []SessionTool{{
			Name: "added_tool", Description: strings.Repeat("a", session.MaxCallerToolDescription+1),
		}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.description")
}

func (s *SessionToolsSuite) TestAServerCallerIsNotCappedByDeviceToolLimits() {
	longDesc := strings.Repeat("d", session.MaxCallerToolDescription+1000)
	initial := make([]SessionTool, 5)
	for i := range initial {
		initial[i] = SessionTool{
			Name:        fmt.Sprintf("srv_big_%d", i),
			Description: longDesc,
			Parameters:  sessionToolParamsOfBytes(14 << 10),
		}
	}
	request := textSession(nil)
	request.Tools = &initial
	opened := s.serverClient.createSession(request)
	s.Equal("session", s.toolSources(opened.Id)["srv_big_0"])

	// Adding another tool past the device description, per-tool parameter and total caps succeeds for server callers.
	s.Require().Equal(http.StatusNoContent, s.addTools(s.serverClient, opened.Id, SessionTool{
		Name:        "srv_added_big",
		Description: longDesc,
		Parameters:  sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes + 1024),
	}))
	s.Equal("session", s.toolSources(opened.Id)["srv_added_big"])

	// Resuming with >64 KiB and >4096-char descriptions also succeeds for server callers.
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &initial}, nil))
}

func (s *SessionToolsSuite) TestAPreCapDeviceSessionCanStillReopenAndFork() {
	// Seed a stored device session whose caller tools exceed the device cap as if stored before the cap.
	user := s.data.createUser()
	opened := user.createSession(textSession(nil))
	s.Require().Eventually(func() bool {
		_, err := s.store.Sessions.Get(s.T().Context(), s.customerID(), opened.Id)
		return err == nil
	}, settleFor, 20*time.Millisecond)
	user.stopSession(opened.Id)

	row, err := s.store.Sessions.Get(s.T().Context(), s.customerID(), opened.Id)
	s.Require().NoError(err)
	row.CallerTools = []store.CallerTool{{
		Name:        "legacy_big",
		Description: strings.Repeat("a", session.MaxCallerToolDescription+500),
		Parameters:  *sessionToolParamsOfBytes(session.MaxCallerToolParametersBytes + 500),
	}}
	s.Require().NoError(s.store.Sessions.Upsert(s.T().Context(), &row))

	// Reopening without sending replacement tools succeeds.
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{}, nil))

	// Adding a small tool to the reopened pre-cap session stays within cumulative totals and
	// does not report a per-tool field error for the stored tool.
	s.Require().Equal(http.StatusNoContent, s.addTools(user, opened.Id, SessionTool{
		Name: "small_new_tool", Description: "fits fine",
	}))

	// Forking the reopened live session also succeeds.
	var forked Session
	s.Require().Equal(http.StatusCreated, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)}, &forked))
	s.NotEmpty(forked.Id)
}
