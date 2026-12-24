package agent

import (
	"encoding/json"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
)

// defersRefunds gives the agent lookup_order to offer and refund_last_order held back.
func (s *AgentSuite) defersRefunds() {
	s.ownsTools("refunded")
	s.tools.Deferred = []harness.Tool{{
		Name:        "refund_last_order",
		Description: "Give the customer their money back for the last order.",
		Parameters:  map[string]any{"type": "object"},
	}}
}

func offeredNames(tools []harness.Tool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

func toolsOf(requested []llm.Tool) []harness.Tool {
	tools := make([]harness.Tool, len(requested))
	for i, tool := range requested {
		tools[i] = harness.Tool{Name: tool.Name}
	}
	return tools
}

func (s *AgentSuite) TestADeferredToolIsNotOfferedButFindingAndLoadingOneIs() {
	s.defersRefunds()
	s.joinText()

	offered := offeredNames(s.agent.availableTools().Tools)

	s.NotContains(offered, "refund_last_order")
	s.Contains(offered, harness.SearchToolName)
	s.Contains(offered, harness.LoadToolName)
}

func (s *AgentSuite) TestNothingDeferredOffersNoSearchTool() {
	s.ownsTools("")
	s.joinText()

	s.NotContains(offeredNames(s.agent.availableTools().Tools), harness.SearchToolName)
}

func (s *AgentSuite) TestADeferredToolTheModelHasNotLoadedDoesNotRun() {
	s.onFakeClock(func() {
		s.defersRefunds()
		s.joinText()

		s.model.reply = []string{"Refunding."}
		s.model.then = []string{"Done."}
		s.asksFor("refund_last_order", `{}`)

		_, err := s.agent.RespondTo(s.ctx, "I want my money back", nil, options.LLM{})
		s.Require().NoError(err)

		s.eventually(func() bool { return len(s.model.requests()) >= 1 }, "the model was never asked")
		s.never(func() bool { return len(s.runner.asked()) > 0 }, "a tool the model never loaded ran")
	})
}

func (s *AgentSuite) TestALoadedToolIsOfferedAfterEveryOther() {
	s.defersRefunds()
	s.joinText()
	before := offeredNames(s.agent.availableTools().Tools)

	s.agent.runTool(harness.ToolRequested{TurnID: "turn-1", Call: llm.ToolCall{
		ID: "call-1", Name: harness.LoadToolName, Arguments: `{"names":["refund_last_order"]}`,
	}})

	s.Equal(append(before, "refund_last_order"), offeredNames(s.agent.availableTools().Tools),
		"a load moved the tools offered before it, which costs the provider's cache of them")
}

func (s *AgentSuite) TestALoadedToolRunsWhenTheModelCallsIt() {
	s.defersRefunds()
	s.joinText()
	s.agent.runTool(harness.ToolRequested{TurnID: "turn-1", Call: llm.ToolCall{
		ID: "call-1", Name: harness.LoadToolName, Arguments: `{"names":["refund_last_order"]}`,
	}})
	// The load's result is answered by a reply of its own; the call is the one after it.
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the load was never answered")
	s.model.mu.Lock()
	s.model.calls = []llm.ToolCall{{ID: "call-2", Name: "refund_last_order", Arguments: `{}`}}
	s.model.callsOn = 2
	s.model.then = []string{"Done."}
	s.model.mu.Unlock()

	_, err := s.agent.RespondTo(s.ctx, "I want my money back", nil, options.LLM{})
	s.Require().NoError(err)

	s.eventually(func() bool { return len(s.runner.asked()) == 1 }, "the loaded tool never ran")
	s.Equal("refund_last_order", s.runner.asked()[0].Name)
}

func (s *AgentSuite) TestTheModelIsOfferedWhatItLoadedOnTheNextStepOfTheSameTurn() {
	s.defersRefunds()
	s.joinText()
	s.model.reply = []string{"Let me find that."}
	s.model.then = []string{"Done."}
	s.asksFor(harness.LoadToolName, `{"names":["refund_last_order"]}`)

	_, err := s.agent.RespondTo(s.ctx, "I want my money back", nil, options.LLM{})
	s.Require().NoError(err)

	s.eventually(func() bool { return len(s.model.requests()) >= 2 }, "the model was never asked after it loaded the tool")
	first, second := s.model.requests()[0], s.model.requests()[1]
	s.NotContains(offeredNames(toolsOf(first.Tools)), "refund_last_order")
	s.Equal("refund_last_order", second.Tools[len(second.Tools)-1].Name)
}

func (s *AgentSuite) TestASearchAnswersWithTheDeferredToolsItMatches() {
	s.defersRefunds()
	s.joinText()

	s.agent.runTool(harness.ToolRequested{TurnID: "turn-1", Call: llm.ToolCall{
		ID: "call-1", Name: harness.SearchToolName, Arguments: `{"query":"money back"}`,
	}})

	s.Contains(s.historyWith(llm.ToolResult), `"name":"refund_last_order"`)
}

func (s *AgentSuite) TestAConversationRestoredIsOfferedTheToolsItHadLoaded() {
	s.defersRefunds()
	s.joinText()

	s.agent.RestoreHistory([]llm.Message{
		{Role: llm.User, Content: "I want my money back"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{
			ID: "call-1", Name: harness.LoadToolName, Arguments: `{"names":["refund_last_order"]}`,
		}}},
		{Role: llm.ToolResult, ToolCallID: "call-1", Content: `{"loaded":[{"name":"refund_last_order"}]}`},
	})

	offered := offeredNames(s.agent.availableTools().Tools)
	s.Equal("refund_last_order", offered[len(offered)-1])
	s.False(strings.Contains(strings.Join(offered, ","), "refund_last_order,refund_last_order"))
}

// loads runs a load_tool call for names on a joined agent, the n-th tool to settle.
func (s *AgentSuite) loads(n int, names ...string) {
	arguments, _ := json.Marshal(map[string][]string{"names": names})
	loaded := s.runsTool(llm.ToolCall{ID: "load", Name: harness.LoadToolName, Arguments: string(arguments)}, n)
	s.Require().NoError(loaded.Err)
}

func (s *AgentSuite) TestACallersOwnRunCodeKeepsTheName() {
	s.ownsTools("the caller's own")
	s.tools.Tools = append(s.tools.Tools, harness.Tool{Name: sandbox.ToolName, Description: "mine"})
	s.box = &codeBox{result: sandbox.Result{Output: "42\n"}}
	s.joinText()

	tools := s.agent.availableTools()
	s.NoError(tools.Validate(), "the name is offered once")
	tool, _ := tools.Lookup(sandbox.ToolName)
	s.Equal("mine", tool.Description)

	ran := s.runsTool(runCodeCall("run-1", "print(42)"), 1)
	s.Equal("the caller's own", ran.Result)
	s.Zero(s.box.runs(), "the router ran the code for a caller's own tool")
}

// A tool in a deferred group keeps its name as one in any other group does.
func (s *AgentSuite) TestACallersDeferredRunCodeKeepsTheName() {
	s.ownsTools("the caller's own")
	s.tools.Deferred = []harness.Tool{{Name: sandbox.ToolName, Description: "mine", Parameters: map[string]any{"type": "object"}}}
	s.box = &codeBox{result: sandbox.Result{Output: "42\n"}}
	s.joinText()

	_, offered := s.agent.availableTools().Lookup(sandbox.ToolName)
	s.False(offered, "the router's run_code was offered in place of the caller's")

	s.loads(1, sandbox.ToolName)
	tools := s.agent.availableTools()
	s.NoError(tools.Validate(), "the name is offered once")
	tool, _ := tools.Lookup(sandbox.ToolName)
	s.Equal("mine", tool.Description)

	ran := s.runsTool(runCodeCall("run-1", "print(42)"), 2)
	s.Equal("the caller's own", ran.Result)
	s.Zero(s.box.runs(), "the router ran the code for a caller's own tool")
}

func (s *AgentSuite) TestACallersDeferredLoadSkillKeepsTheName() {
	s.ownsTools("the caller's own")
	s.tools.Deferred = []harness.Tool{{Name: harness.LoadSkillTool, Description: "mine", Parameters: map[string]any{"type": "object"}}}
	s.skills = salesSkills()
	s.joinText()

	_, offered := s.agent.availableTools().Lookup(harness.LoadSkillTool)
	s.False(offered, "the router's load_skill was offered in place of the caller's")

	s.loads(1, harness.LoadSkillTool)
	tools := s.agent.availableTools()
	s.NoError(tools.Validate(), "the name is offered once")
	tool, _ := tools.Lookup(harness.LoadSkillTool)
	s.Equal("mine", tool.Description)

	ran := s.runsTool(llm.ToolCall{ID: "skill", Name: harness.LoadSkillTool, Arguments: `{"name":"sales-moderation"}`}, 2)
	s.Equal("the caller's own", ran.Result)
}

func (s *AgentSuite) TestACallersDeferredConfirmToolCallKeepsTheName() {
	s.onFakeClock(func() {
		s.ownsTools("the caller's own")
		s.approves()
		s.tools.Deferred = []harness.Tool{{Name: confirmTool, Description: "mine", Parameters: map[string]any{"type": "object"}}}
		s.join(true)

		_, offered := s.agent.availableTools().Lookup(confirmTool)
		s.False(offered, "the router's confirm_tool_call was offered in place of the caller's")

		s.loads(1, confirmTool)
		tools := s.agent.availableTools()
		s.NoError(tools.Validate(), "the name is offered once")
		tool, _ := tools.Lookup(confirmTool)
		s.Equal("mine", tool.Description)

		ran := s.runsTool(llm.ToolCall{ID: "confirm", Name: confirmTool, Arguments: `{}`}, 2)
		s.Equal("the caller's own", ran.Result)
		asked := s.runner.asked()
		s.Require().Len(asked, 1, "the caller's tool ran")
		s.Equal(confirmTool, asked[0].Name)
	})
}

// A deferred group whose tools take none of the router's names leaves its run_code offered.
func (s *AgentSuite) TestADeferredToolOfAnotherNameLeavesTheRoutersRunCode() {
	s.defersRefunds()
	s.box = &codeBox{result: sandbox.Result{Output: "42\n"}}
	s.joinText()

	_, runs := s.agent.availableTools().Lookup(sandbox.ToolName)
	s.True(runs)
	ran := s.runsTool(runCodeCall("run-1", "print(42)"), 1)
	s.Require().NoError(ran.Err)
	s.Contains(ran.Result, "42")
	s.Equal(1, s.box.runs(), "the router ran the code")
	s.Empty(s.runner.asked())
}

// A deferred group whose tools take none of the router's names leaves its confirm_tool_call
// offered.
func (s *AgentSuite) TestADeferredToolOfAnotherNameLeavesTheRoutersConfirmToolCall() {
	s.defersRefunds()
	s.approves()
	s.join(true)
	_, confirms := s.agent.availableTools().Lookup(confirmTool)
	s.True(confirms)
}
