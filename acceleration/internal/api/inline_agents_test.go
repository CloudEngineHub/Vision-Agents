//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// inline is a subagent written in its parent's agents, on model, with the parent's tools named.
func inline(tool, model string, tools ...string) ChildAgent {
	child := ChildAgent{Tool: tool, Instructions: pointerTo("be brief")}
	if model != "" {
		child.LLM = &model
	}
	if len(tools) > 0 {
		child.Tools = &tools
	}
	return child
}

func (s *ChildAgentsSuite) TestInlineSubagentsAnswerTogetherAndTheirCostIsTheSessions() {
	parent := s.parentWith([]ChildAgent{inline("ask_a", "gathered/gathered-model"),
		inline("ask_b", "gathered/gathered-model"), inline("ask_c", "gathered/gathered-model")})
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &parent})
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "review this"}))

	for range fanned {
		s.Contains(s.await(events, "tool_ran")["result"], "together: review ask_")
	}
	var rows []store.Request
	s.Require().Eventually(func() bool {
		rows = nil
		s.Require().NoError(s.store.ShardDB().NewSelect().Model(&rows).
			Where("session_id = ? AND modality = 'llm' AND tags ->> 'subagent' <> ''", opened.Id).Scan(context.Background()))
		return len(rows) == len(fanned)
	}, settleFor, 20*time.Millisecond, "each subagent's reply is counted to the session, under its name")

	var spent CallTokens
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/sessions/"+opened.Id+"/tokens", nil, &spent))
	for _, row := range rows {
		s.Equal(opened.AgentId, row.AgentID)
	}
	s.GreaterOrEqual(spent.Requests, int64(len(rows)+1), "the session's own reply and each subagent's")
}

func (s *ChildAgentsSuite) TestAnInlineSubagentUsesTheParentsModelAndCannotCallASubagent() {
	// On the parent's fanning model each subagent reaches for ask_a, ask_b and ask_c itself.
	parent := s.parentWith([]ChildAgent{inline("ask_a", ""), inline("ask_b", ""), inline("ask_c", "")})

	run := s.run(CreateRunRequest{ConfigId: parent, Input: "review this"})

	for _, tool := range fanned {
		s.Equal(int64(2), run.Children[tool].Requests, "a subagent's two replies on the parent's model")
	}
	s.Equal(int64(8), run.Usage.Requests, "the parent's two replies and theirs: no subagent ran another")
}

func (s *ChildAgentsSuite) TestAnInlineSubagentRunsOnlyTheToolsItNamesAsCallsOfItsParentsSession() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "orders-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models:     store.AgentModels{LLM: "fanning/fanning-model"},
		ToolGroups: []store.ToolGroup{{Name: "orders", Tools: []string{lookupOrder}}},
		Agents: []store.ChildAgent{
			{Tool: "ask_a", Instructions: "be brief", LLM: "calling/calling-model", Tools: []string{lookupOrder}},
			{Tool: "ask_b", Instructions: "be brief", LLM: "calling/calling-model", Tools: []string{lookupOrder}},
			{Tool: "ask_c", Instructions: "be brief", LLM: "calling/calling-model"},
		}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	worker := s.hostsLookupOrder(config.Name)
	device := s.data.createUser()
	opened := device.createSession(CreateSessionRequest{ConfigId: &config.ID})
	events := device.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(device).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", RespondRequest{Text: "where is my order", RequestId: pointerTo(s.utils.uuid())}, nil))

	calls := map[any]bool{}
	for range 2 {
		call := s.await(worker, "tool_call")
		calls[call["id"]] = true
		s.Equal(opened.Id, call["session_id"], "the worker sees the parent's session, and so its sandbox")
		s.Equal(map[string]any{"id": device.userID}, call["user"])
		held, running := s.manager.ByAgent(opened.AgentId)
		s.Require().True(running)
		s.Equal(opened.Id, held.ID(), "a message for the agent goes to the parent while its subagent runs")
		s.Require().NoError(worker.WriteJSON(map[string]any{"type": "tool_result", "id": call["id"], "output": "it ships tomorrow"}))
	}
	s.Len(calls, 2, "two subagents' calls stay apart though their models gave them one id")

	answers, parents := map[any]string{}, map[any]bool{}
	for len(answers) < len(fanned) {
		ran := s.await(events, "tool_ran")
		if ran["tool"] == lookupOrder {
			s.Equal("it ships tomorrow", ran["result"])
			parents[ran["parent_tool_call_id"]] = true
			continue
		}
		s.NotContains(ran, "parent_tool_call_id")
		answers[ran["tool"]], _ = ran["result"].(string)
	}
	s.Len(parents, 2, "each call is shown inside the subagent's that made it")
	s.Contains(answers["ask_a"], "tool: it ships tomorrow")
	s.Contains(answers["ask_b"], "tool: it ships tomorrow")
	s.NotContains(answers["ask_c"], "it ships tomorrow", "it named no tools, so it has none")
}

func (s *ChildAgentsSuite) TestAnInlineSubagentIsOfferedOnlyToolsItNamesThatItsParentHas() {
	lead := s.textConfig("fanning/fanning-model")
	s.hostsLookupOrder(lead.Name)
	offeredWith := func(groups []store.ToolGroup) map[string]bool {
		s.change(lead.Id, func(config *store.AgentConfig) {
			config.ToolGroups = groups
			config.Agents = []store.ChildAgent{
				// A save refuses the name of a subagent, and a row stored without that check has it left out.
				{Tool: "ask_a", Instructions: "be brief", LLM: "offering/offering-model", Tools: []string{lookupOrder, "ask_b"}},
				{Tool: "ask_b", Instructions: "be brief", LLM: "offering/offering-model"},
				{Tool: "ask_c", Instructions: "be brief", LLM: "offering/offering-model", Tools: []string{"search"}},
			}
		})
		s.run(CreateRunRequest{ConfigId: lead.Id, Input: "review this"})
		offered := map[string]bool{}
		for _, tools := range s.takeOffered() {
			offered[strings.Join(tools, " ")] = true
		}
		return offered
	}

	s.Equal(map[string]bool{lookupOrder: true, "": true, "search": true},
		offeredWith([]store.ToolGroup{{Name: "orders", Tools: []string{lookupOrder}}}))
	s.Equal(map[string]bool{"": true, "search": true}, offeredWith(nil), "a tool its parent is not given is not the subagent's")
}

func (s *ChildAgentsSuite) TestACallersToolRoundLimitHoldsForTheParentAndItsInlineSubagentsTogether() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "orders-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models:     store.AgentModels{LLM: "fanning/fanning-model"},
		ToolGroups: []store.ToolGroup{{Name: "orders", Tools: []string{lookupOrder}}}}
	for _, tool := range fanned {
		config.Agents = append(config.Agents, store.ChildAgent{Tool: tool, Instructions: "be brief",
			LLM: "chaining-orders/chaining-model", Tools: []string{lookupOrder}, MaxToolRounds: -1})
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	worker := s.hostsLookupOrder(config.Name)
	var ran atomic.Int32
	go func() {
		var call map[string]any
		for worker.ReadJSON(&call) == nil {
			if call["type"] == "tool_call" {
				ran.Add(1)
				_ = worker.WriteJSON(map[string]any{"type": "tool_result", "id": call["id"], "output": "it ships tomorrow"})
			}
		}
	}()
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &config.ID, MaxToolRounds: pointerTo(3)})
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "where is my order"}))

	for answered := 0; answered < len(fanned); {
		if frame := s.await(events, "tool_ran"); frame["tool"] != lookupOrder {
			answered++
			s.Contains(frame["result"], "offered no tools after 3 tool results", "a subagent with no limit of its own has the caller's")
		}
	}

	s.Equal(int32(2), ran.Load(), "the round that called the three subagents, and two of the nine they asked for")
}

func (s *ChildAgentsSuite) TestAnInlineSubagentThatFailsOrRunsOutOfTimeIsAFailedToolCall() {
	stuck := inline("ask_c", "stuck/stuck-model")
	stuck.TimeoutMs = pointerTo(1000)
	parent := s.parentWith([]ChildAgent{inline("ask_a", "echo/echo-model"), inline("ask_b", "failing/failing-model"), stuck})

	run := s.run(CreateRunRequest{ConfigId: parent, Input: "review this"})

	s.Contains(run.FinalText, "be brief", "the subagent that answered is read")
	s.Equal(2, strings.Count(run.FinalText, "tool: That did not work: the tool failed"))
}

func (s *ChildAgentsSuite) TestASubagentThatReachesItsCostLimitGetsNoOtherReply() {
	limited := ChildAgent{Config: s.chaining(), Tool: "ask_a", MaxCostMicros: pointerTo(int64(2000))}
	answered := inline("ask_b", "counted/counted-model")
	answered.MaxCostMicros = pointerTo(int64(1))
	parent := s.parentWith([]ChildAgent{limited, answered, {Config: s.chaining(), Tool: "ask_c"}})

	run := s.run(CreateRunRequest{ConfigId: parent, Input: "review this"})

	s.Equal(1, strings.Count(run.FinalText, "tool: That did not work: the tool failed"), "only the limited one that went on is ended")
	s.Contains(run.FinalText, "offered no tools after 8 tool results", "the one with no limit went on")
	s.Equal(int64(2000), run.Children["ask_a"].CostMicros, "two replies of 1000 each, and what they spent is still counted")
	s.Equal(int64(1), run.Children["ask_b"].Requests, "a reply that reaches the limit and answers is kept")
}

func (s *ChildAgentsSuite) TestAnInlineSubagentIsStoredAndReadBack() {
	one := inline("ask_a", "echo/echo-model", lookupOrder)
	one.MaxCostMicros = pointerTo(int64(50_000))
	created := s.saveParent(http.StatusCreated, []ChildAgent{one, inline("ask_b", "")})
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))

	s.Equal([]ChildAgent{one, inline("ask_b", "")}, value(read.Agents))
}

func (s *ChildAgentsSuite) TestAnEntryThatDoesNotSayInOneWayWhoGetsTheWorkIsRefused() {
	named := s.textNamed("echo/echo-model")
	both := inline("ask", "")
	both.Config = named

	s.refused([]ChildAgent{both}, "agents[0] must not have both config and instructions")
	s.refused([]ChildAgent{{Tool: "ask"}}, "agents[0] must have config or instructions")
	s.refused([]ChildAgent{{Config: named, Tool: "ask", LLM: pointerTo("echo/echo-model")}}, "agents[0].llm must be empty")
	s.refused([]ChildAgent{{Config: named, Tool: "ask", Tools: &[]string{lookupOrder}}}, "agents[0].tools must be empty")
	s.refused([]ChildAgent{inline("ask", "", "rank"), inline("rank", "")}, `agents[0].tools must not have "rank"`)
}

func (s *ChildAgentsSuite) TestTheToolsOfAnInlineSubagentAreNamedOnceAndCanBeShared() {
	s.refused([]ChildAgent{inline("ask", "", lookupOrder, lookupOrder)}, `agents[0].tools must be unique: "lookup_order" occurs more than once`)
	s.refused([]ChildAgent{inline("ask", "", lookupOrder, " ")}, "agents[0].tools must not have an empty name")
	for _, tool := range []string{"run_code", "generate_image", "forget_memories", "load_skill", "end_call"} {
		s.refused([]ChildAgent{inline("ask", "", tool)}, `agents[0].tools must not have "`+tool+`": an agent cannot share this tool`)
	}
	s.saveParent(http.StatusCreated, []ChildAgent{inline("ask", "", "search", "lookup", lookupOrder)})
}

func (s *ChildAgentsSuite) TestBlankInstructionsOrABlankModelAreRefused() {
	blankModel, blankInstructions := inline("ask", "  "), inline("ask", "")
	blankInstructions.Instructions = pointerTo(" \n")

	for _, one := range []ChildAgent{blankModel, blankInstructions} {
		status, failure := s.saveConfig(map[string]any{"name": "lead-" + s.utils.uuid(), "mode": "text", "llm": "echo/echo-model", "agents": []ChildAgent{one}})
		s.Equal(http.StatusBadRequest, status)
		s.Equal("validation_failed", failure.Code)
	}
}

func (s *ChildAgentsSuite) TestASubagentModelOnATextAgentPointsToAgents() {
	status, failure := s.saveConfig(map[string]any{"name": "lead-" + s.utils.uuid(), "mode": "text",
		"llm": "echo/echo-model", "subagent": "echo/echo-model"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure.Message, "give a text agent its subagents in agents")
}

func (s *SessionConnectorsSuite) TestAnInlineSubagentsConnectorCallWaitsForTheUsersApproval() {
	connector := s.connector()
	mine, echo := s.connection(s.client, connector)
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "connectors-" + s.utils.uuid(), "mode": "text", "llm": "delegating/delegating-model",
		"connectors": []map[string]any{approving(s.binding("crm", connector, "session", "", echo), "echo")},
		"agents":     []ChildAgent{inline("ask", "connecting/connector-model", connectorEcho)},
	}, &config))
	opened := s.client.createSession(s.session(config.Id, map[string]string{"crm": mine}))
	events, request := s.client.opens("/v1/agents/sessions/"+opened.Id+"/events"), s.utils.uuid()
	before := s.provider.Hits(fakeprovider.PathMCP)
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		RespondRequest{Text: "ask the crm", RequestId: &request}, nil))

	step := s.awaitingApprovalOn(events)
	s.Equal(s.client.userID, step["target_user_id"])
	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP), "nothing reached the provider before the answer")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": step["id"],
		"request_id": request, "allowed": true}))
	ran := s.awaitWithoutError(events, "tool_ran")

	s.Equal(connectorEcho, ran["tool"])
	s.Equal(connectorEchoText, ran["result"])
	s.Equal("ask-0", ran["parent_tool_call_id"])
	s.Greater(s.provider.Hits(fakeprovider.PathMCP), before)
}

func (s *QuotaSuite) TestAnInlineSubagentsRepliesAreHeldToTheUsersDayWithItsParents() {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "lead-" + s.utils.uuid(), "mode": "text", "llm": "delegating/delegating-model",
		"agents": []ChildAgent{inline("ask", "echo/echo-model")},
	}, &config))
	asks := func(client *testClient) map[string]any {
		opened := client.createSession(CreateSessionRequest{ConfigId: &config.Id})
		events := client.opens("/v1/agents/sessions/" + opened.Id + "/events")
		s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "review this", "command_id": s.utils.uuid()}))
		return s.await(events, "tool_ran")
	}

	s.putQuota(10)
	s.Contains(asks(s.client)["result"], "be brief")
	s.awaitLeft(s.client, 7)

	s.putQuota(1)
	s.NotEmpty(asks(s.data.createUser())["error"], "the parent's reply spent the day, so its subagent is refused")
}

func (s *ChildAgentsSuite) TestAnEntryWithAConfigReadsAsItDidAndAnInlineOneStillHasAConfig() {
	named := s.textNamed("echo/echo-model")
	created := s.saveParent(http.StatusCreated, []ChildAgent{{Config: named, Tool: "ask"}, inline("rank", "")})

	_, body := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+created.Id, nil)

	var read struct {
		Agents []json.RawMessage `json:"agents"`
	}
	s.Require().NoError(json.Unmarshal(body, &read))
	s.Require().Len(read.Agents, 2)
	s.Equal(`{"config":"`+named+`","tool":"ask"}`, string(read.Agents[0]))
	// A client that requires config, as every one did before instructions, still decodes the agent.
	s.JSONEq(`{"config":"","instructions":"be brief","tool":"rank"}`, string(read.Agents[1]))
}

func (s *ChildAgentsSuite) TestASubagentsSearchesSpendTheCallersToolRoundsToo() {
	lead := s.textConfig("fanning/fanning-model")
	s.change(lead.Id, func(config *store.AgentConfig) {
		for _, tool := range fanned {
			config.Agents = append(config.Agents, store.ChildAgent{Tool: tool, Instructions: "be brief",
				LLM: "chaining-searches/chaining-model", Tools: []string{"search"}})
		}
	})
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &lead.Id, MaxToolRounds: pointerTo(3)})
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "what does delivery cost"}))

	results, refused := 0, 0
	for range fanned {
		said, _ := s.await(events, "tool_ran")["result"].(string)
		var read, without int
		_, err := fmt.Sscanf(said, "offered no tools after %d tool results, %d refused", &read, &without)
		s.Require().NoError(err, said)
		results, refused = results+read, refused+without
	}

	s.Equal(9, results)
	s.Equal(2, results-refused, "the round that called the three subagents, and two of the nine they asked for")
}

func (s *ChildAgentsSuite) TestWhyASubagentsToolFailedIsOnlyInTheLog() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "orders-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models:     store.AgentModels{LLM: "delegating/delegating-model"},
		ToolGroups: []store.ToolGroup{{Name: "orders", Tools: []string{lookupOrder}}},
		Agents:     []store.ChildAgent{{Tool: "ask", Instructions: "be brief", LLM: "calling/calling-model", Tools: []string{lookupOrder}}}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	s.await(s.serverClient.opens("/v1/dispatch"), "ready")
	s.Require().NoError(s.dispatch.Host(s.dispatch.Workers(s.customerID())[0], config.Name,
		[]dispatch.Tool{{Name: lookupOrder, Description: "find an order by its number"}}, 50*time.Millisecond))
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &config.ID})
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "where is my order"}))

	ran := s.await(events, "tool_ran")
	s.Equal(lookupOrder, ran["tool"])
	s.Equal("That did not work: the tool failed. Tell the caller, in your own words.", ran["result"], "as a call of the agent's own")
	s.Equal("the tool failed", s.await(events, "tool_call.finished")["error"])

	s.Eventually(func() bool {
		return strings.Contains(s.logged.String(), "dispatch: lookup_order did not answer within 50ms")
	},
		5*time.Second, 10*time.Millisecond)
}

func (s *ChildAgentsSuite) TestAnInlineSubagentsCallIsRecordedInTheReplyItWasMadeFor() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "orders-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models:     store.AgentModels{LLM: "delegating/delegating-model"},
		ToolGroups: []store.ToolGroup{{Name: "orders", Tools: []string{lookupOrder}}},
		Agents:     []store.ChildAgent{{Tool: "ask", Instructions: "be brief", LLM: "calling/calling-model", Tools: []string{lookupOrder}}}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	worker := s.hostsLookupOrder(config.Name)
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &config.ID})
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "where is my order"}))
	outer := s.await(events, "tool_started")
	s.Equal("ask", outer["tool"])
	call := s.await(worker, "tool_call")
	s.Require().NoError(worker.WriteJSON(map[string]any{"type": "tool_result", "id": call["id"], "output": "it ships tomorrow"}))

	s.Eventually(func() bool {
		_, payload := s.serverClient.call(http.MethodGet, "/v1/agents/sessions/"+opened.Id+"/responses/items", nil)
		var page struct {
			Items []struct {
				Kind     string         `json:"kind"`
				ToolName string         `json:"tool_name"`
				Payload  map[string]any `json:"payload"`
			} `json:"items"`
		}
		if json.Unmarshal(payload, &page) != nil {
			return false
		}
		kinds := map[string]bool{}
		for _, item := range page.Items {
			if item.ToolName == lookupOrder && item.Payload["parent_call_id"] == outer["tool_call_id"] {
				kinds[item.Kind] = true
			}
		}
		return kinds[store.ItemToolCall] && kinds[store.ItemToolResult]
	}, 5*time.Second, 20*time.Millisecond)
}
