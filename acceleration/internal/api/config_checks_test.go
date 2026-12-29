//go:build integration

package api

import (
	"net/http"
	"testing"
)

// ConfigChecksSuite checks the rules every write of an agent config holds a config to, for what
// a session cannot use as written: a tool named as a built-in tool, a model field naming a
// router config, and a duration limit of 0. A new or changed value is refused; one the config
// already held is let through, and a sync warns about it.
type ConfigChecksSuite struct {
	RouterSuite
}

func TestConfigChecksSuite(t *testing.T) {
	runSuite(t, new(ConfigChecksSuite))
}

func (s *ConfigChecksSuite) SetupSuite() {
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

func (s *ConfigChecksSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

const endCallRefusal = `tools[0].tools has "end_call", the name of the router's built-in tool that ends the call: ` +
	`in most sessions the built-in tool takes the calls by that name, so a function of yours by it does not run. ` +
	`To fix it, give your function another name, or set loading or output_retention on the group to configure the built-in tool`

const endCallWarning = `tools[0].tools has "end_call", the name of the router's built-in tool that ends the call: ` +
	`in most sessions the built-in tool takes the calls by that name, so a function of yours by it does not run. ` +
	`To fix it, give your function another name in agent.yaml, or set loading or output_retention on the group to ` +
	`configure the built-in tool`

// pageTools is a group of functions a page runs, named names.
func pageTools(names ...string) []any {
	tools := make([]any, len(names))
	for i, name := range names {
		tools[i] = name
	}
	return []any{map[string]any{"name": "page", "tools": tools}}
}

func (s *ConfigChecksSuite) TestASyncWithAToolNamedAsABuiltInToolIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "tools": pageTools("get_ticket", "end_call")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(endCallRefusal, detail.Message)
	s.Equal(map[string]string{"tools.0.tools.1": "is the name of a built-in tool"}, detail.ExceptionFields)
}

func (s *ConfigChecksSuite) TestACreateWithAToolNamedAsABuiltInToolIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "tools": pageTools("transfer")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `tools[0].tools has "transfer", the name of the router's built-in tool that transfers the call to a person`)
}

func (s *ConfigChecksSuite) TestAnUpdateThatAddsAToolNamedAsABuiltInToolIsRefused() {
	id := s.createdWithTools(pageTools("get_ticket"))

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "tools": pageTools("get_ticket", "end_call")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, endCallRefusal)
}

func (s *ConfigChecksSuite) TestAPatchThatAddsAToolNamedAsABuiltInToolIsRefused() {
	id := s.createdWithTools(pageTools("get_ticket"))

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"tools": pageTools("end_call")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, endCallRefusal)
}

// A group that lists a built-in tool and sets how it is offered or kept configures the built-in
// tool, in a config that defines none of its functions.
func (s *ConfigChecksSuite) TestAGroupThatConfiguresABuiltInToolIsStored() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text", "tools": []any{
			map[string]any{"name": "knowledge", "tools": []any{"lookup"}, "output_retention": "1h"},
			map[string]any{"name": "web", "tools": []any{"search"}, "loading": "deferred"},
		},
	}, &result))
	s.Empty(result.Warnings)
}

// In a config that defines its functions, a built-in tool the config lists without defining
// is the built-in one, configured by its group.
func (s *ConfigChecksSuite) TestAnUndefinedBuiltInToolInAConfigWithDefinitionsIsStored() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text", "tools": []any{map[string]any{
			"name": "page", "tools": []any{"get_ticket", "lookup"},
			"definitions": []any{map[string]any{"name": "get_ticket", "description": "Reads a ticket."}},
		}},
	}, &result))
	s.Empty(result.Warnings)
}

func (s *ConfigChecksSuite) TestADefinitionNamedAsABuiltInToolIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text", "tools": []any{map[string]any{
			"name": "page", "loading": "full", "tools": []any{"get_ticket", "end_call"},
			"definitions": []any{
				map[string]any{"name": "get_ticket", "description": "Reads a ticket."},
				map[string]any{"name": "end_call", "description": "Closes the page."},
			},
		}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(`tools[0].definitions[1] defines "end_call", the name of the router's built-in tool that ends the call: `+
		`in most sessions the built-in tool takes the calls by that name, so a function of yours by it does not run. `+
		`To fix it, give your function another name, or remove its definition to have the group configure the built-in tool`,
		detail.Message)
	s.Equal(map[string]string{"tools.0.definitions.1.name": "is the name of a built-in tool"}, detail.ExceptionFields)
}

// A config stored with the name before the rule is still saved, so an unrelated change is not
// refused for it, and each sync says what is wrong.
func (s *ConfigChecksSuite) TestASyncOfAnotherFieldKeepsAStoredToolNamedAsABuiltInToolAndWarnsAboutIt() {
	s.storedWithTools("end_call")

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief.", "tools": pageTools("end_call")}, &result))
	s.Contains(result.Warnings, endCallWarning)

	var again SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief.", "tools": pageTools("end_call")}, &again))
	s.True(again.Unchanged)
	s.Contains(again.Warnings, endCallWarning)
}

func (s *ConfigChecksSuite) TestAPatchOfAnotherFieldKeepsAStoredToolNamedAsABuiltInTool() {
	id := s.storedWithTools("end_call")

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief."}, nil))
}

// A caller's load_skill wins over the router's, and get_video_frames is the caller's own tool,
// so their names stay free.
func (s *ConfigChecksSuite) TestAToolTheCallerMayNameIsStored() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "tools": pageTools("load_skill", "get_video_frames")}, &result))
	s.Empty(result.Warnings)
}

const routerConfigRefusal = `llm names the router config "support_llm", which an agent cannot use: a session of the agent ` +
	`routes each of its models by a shortcut or a provider/model and does not read router configs. Set a shortcut or a provider/model`

func (s *ConfigChecksSuite) TestASyncWhoseLlmNamesARouterConfigIsRefused() {
	s.routerConfig("support_llm")

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "llm": "support_llm"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(routerConfigRefusal, detail.Message)
	s.Equal(map[string]string{"llm": "names a router config, which an agent cannot use"}, detail.ExceptionFields)
}

func (s *ConfigChecksSuite) TestASyncWhoseSubagentNamesARouterConfigByIdIsRefused() {
	id := s.routerConfig("support_llm")

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "subagent": id})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, "subagent names the router config")
}

func (s *ConfigChecksSuite) TestACreateWhoseLlmNamesARouterConfigIsRefused() {
	s.routerConfig("support_llm")

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "mode": "text", "llm": "support_llm"})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, routerConfigRefusal)
}

func (s *ConfigChecksSuite) TestAPatchWhoseLlmNamesARouterConfigIsRefused() {
	s.routerConfig("support_llm")
	id := s.createdWithTools(nil)

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"llm": "support_llm"})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, routerConfigRefusal)
}

func (s *ConfigChecksSuite) TestAnUpdateWhoseLlmNamesARouterConfigIsRefused() {
	s.routerConfig("support_llm")
	id := s.createdWithTools(nil)

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "mode": "text", "llm": "support_llm"})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, routerConfigRefusal)
}

func (s *ConfigChecksSuite) TestASyncWhoseSttNamesARouterConfigIsRefused() {
	s.routerConfig("support_voice")

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "sts": "", "stt": "support_voice"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(map[string]string{"stt": "names a router config, which an agent cannot use"}, detail.ExceptionFields)
}

// A sync does not send llm_fallbacks, so a create stands in for every other write.
func (s *ConfigChecksSuite) TestACreateWhoseFallbackNamesARouterConfigIsRefused() {
	s.routerConfig("support_llm")

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "mode": "text", "llm_fallbacks": []any{"stub/stub-model", "support_llm"}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(map[string]string{"llm_fallbacks.1": "names a router config, which an agent cannot use"}, detail.ExceptionFields)
}

// none turns the subagent and the search tool off, whatever the app named a router config.
func (s *ConfigChecksSuite) TestNoneIsNotARouterConfigForTheSubagentOrTheSearch() {
	s.routerConfig("none")

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "subagent": "none", "search": "none"}, &result))
	s.Empty(result.Warnings)
}

// A bare vendor routes only as an entry of a priority list, so as a single llm it is the
// router config of that name.
func (s *ConfigChecksSuite) TestALlmNamingAVendorAndARouterConfigIsRefused() {
	s.routerConfig("stub")

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "llm": "stub"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"llm": "names a router config, which an agent cannot use"}, detail.ExceptionFields)
}

// As the head of a priority list, or an entry of it, a bare vendor is routed, so it is not the
// router config of that name.
func (s *ConfigChecksSuite) TestAVendorInAPriorityListIsStored() {
	s.routerConfig("stub")

	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "mode": "text", "llm": "stub", "llm_fallbacks": []any{"stub/stub-model", "stub"}}, nil))
}

// A provider/model the router routes is stored without a router config lookup or a warning.
func (s *ConfigChecksSuite) TestALlmTheRouterRoutesIsStored() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "llm": "stub/stub-model"}, &result))
	s.Empty(result.Warnings)
}

func (s *ConfigChecksSuite) TestASyncOfAnotherFieldKeepsAStoredLlmNamingARouterConfigAndWarnsAboutIt() {
	s.routerConfig("support_llm")
	id := s.createdWithTools(nil)
	ctx := s.T().Context()
	config, err := s.store.AgentConfigs.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	config.Models.LLM = "support_llm"
	s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief."}, &result))
	s.Contains(result.Warnings, `llm names the router config "support_llm", which an agent cannot use: a session of the agent `+
		`routes each of its models by a shortcut or a provider/model and does not read router configs, so its sessions cannot route it. `+
		`Set a shortcut or a provider/model in agent.yaml`)

	var again SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief."}, &again))
	s.True(again.Unchanged)
	s.Equal(result.Warnings, again.Warnings)
}

const durationWarning = "limits.max_duration_seconds is 0, so a voice call of this agent has no time limit: while " +
	"someone keeps talking, the call runs and is billed until it is hung up, and only max_idle_timeout_seconds " +
	"(60 seconds) ends a quiet one. For the default of 1800 seconds, leave it out of limits or send an empty limits object; or set the longest call you accept"

func (s *ConfigChecksSuite) TestASyncWithADurationLimitOfZeroWarnsWhatItLets() {
	body := map[string]any{"name": "assistant", "hash": "v1", "limits": map[string]any{"max_duration_seconds": 0}}

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &result))
	s.Contains(result.Warnings, durationWarning)

	var again SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &again))
	s.True(again.Unchanged)
	s.Contains(again.Warnings, durationWarning)
}

func (s *ConfigChecksSuite) TestADurationLimitOfZeroNamesTheIdleTimeoutItKeeps() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "limits": map[string]any{"max_duration_seconds": 0, "max_idle_timeout_seconds": 300},
	}, &result))
	s.Contains(result.Warnings, "limits.max_duration_seconds is 0, so a voice call of this agent has no time limit: while "+
		"someone keeps talking, the call runs and is billed until it is hung up, and only max_idle_timeout_seconds "+
		"(300 seconds) ends a quiet one. For the default of 1800 seconds, leave it out of limits or send an empty limits object; or set the longest call you accept")
}

// A session of a text agent can still become a voice call, which keeps the config's limits.
func (s *ConfigChecksSuite) TestATextAgentWithADurationLimitOfZeroIsWarnedAbout() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "mode": "text", "limits": map[string]any{"max_duration_seconds": 0}}, &result))
	s.Contains(result.Warnings, durationWarning)
}

func (s *ConfigChecksSuite) TestASyncWithADurationLimitIsNotWarnedAbout() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "limits": map[string]any{"max_duration_seconds": 600}}, &result))
	s.Empty(result.Warnings)
}

// createdWithTools is the id of a new text config named assistant with tools.
func (s *ConfigChecksSuite) createdWithTools(tools []any) string {
	body := map[string]any{"name": "assistant", "mode": "text"}
	if tools != nil {
		body["tools"] = tools
	}
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", body, &config))
	return config.Id
}

// storedWithTools is the id of a config named assistant whose one tool group names tools,
// written through the store, past the API, as a config written before the rule holds it.
func (s *ConfigChecksSuite) storedWithTools(tools ...string) string {
	id := s.createdWithTools(pageTools("get_ticket"))
	ctx := s.T().Context()
	config, err := s.store.AgentConfigs.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	config.ToolGroups[0].Tools = tools
	s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))
	return id
}

// routerConfig is the id of a new router config of the app named name.
func (s *ConfigChecksSuite) routerConfig(name string) string {
	var created RouterConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/router/configs",
		map[string]any{"name": name, "llm": map[string]any{"providers": []string{"stub/stub-model"}}}, &created))
	return created.Id
}

// inlineSubagent is an inline subagent entry named tool that asks to use tools.
func inlineSubagent(tool string, tools ...string) map[string]any {
	return map[string]any{
		"tool":         tool,
		"instructions": "Be brief.",
		"tools":        tools,
	}
}

func (s *ConfigChecksSuite) TestASyncWithAnInlineSubagentReferencingAnUndeclaredToolWarnsOnWriteAndUnchangedSync() {
	body := map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text",
		"agents": []any{inlineSubagent("ask_orders", "lookup_order")},
	}
	want := `agents[0].tools names "lookup_order" for subagent "ask_orders", which no tool group of the agent declares: ` +
		`the subagent runs without it. Add "lookup_order" to a tool group under tools in agent.yaml, or remove it from agents[0].tools`

	var first SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &first))
	s.False(first.Unchanged)
	s.Contains(first.Warnings, want)

	var second SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &second))
	s.True(second.Unchanged)
	s.Contains(second.Warnings, want)
}

func (s *ConfigChecksSuite) TestASyncWithAnInlineSubagentReferencingADeclaredToolGroupToolHasNoWarning() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text",
		"tools":  pageTools("lookup_order"),
		"agents": []any{inlineSubagent("ask_orders", "lookup_order")},
	}, &result))
	s.Empty(result.Warnings)
}

func (s *ConfigChecksSuite) TestASyncWithAnInlineSubagentReferencingLookupWarnsWithoutKnowledgeAndClearsOnceKnowledgeIsSynced() {
	withoutKnowledge := map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text",
		"agents": []any{inlineSubagent("ask_docs", "lookup")},
	}
	want := `agents[0].tools names "lookup" for subagent "ask_docs", which the agent does not have because it has no knowledge: ` +
		`the subagent runs without it. Add files or URLs under knowledge/, or remove "lookup" from agents[0].tools in agent.yaml`

	var first SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", withoutKnowledge, &first))
	s.Contains(first.Warnings, want)

	withKnowledge := map[string]any{
		"name": "assistant", "hash": "v2", "mode": "text",
		"knowledge": []map[string]any{{"source": "faq.md", "text": "Returns take 30 days."}},
		"agents":    []any{inlineSubagent("ask_docs", "lookup")},
	}
	var second SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", withKnowledge, &second))
	s.Empty(second.Warnings)

	var third SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v3", "mode": "text",
		"agents": []any{inlineSubagent("ask_docs", "lookup")},
	}, &third))
	s.Contains(third.Warnings, want)
}

func (s *ConfigChecksSuite) TestASyncWithAnInlineSubagentReferencingSearchWarnsWhenSearchIsNone() {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text", "search": "none",
		"agents": []any{inlineSubagent("ask_web", "search")},
	}, &result))
	s.Contains(result.Warnings, `agents[0].tools names "search" for subagent "ask_web", which the agent does not have because search is set to "none": `+
		`the subagent runs without it. Remove search: none (or set a search model) in agent.yaml, or remove "search" from agents[0].tools`)
}

func (s *ConfigChecksSuite) TestASyncWithAnInlineSubagentReferencingAConnectorToolWarnsOnlyWhenUngranted() {
	var granted SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "mode": "text",
		"connectors": []map[string]any{sessionSlack("team")},
		"agents":     []any{inlineSubagent("ask_slack", "team__"+slackReadTool)},
	}, &granted))
	for _, warning := range granted.Warnings {
		s.NotContains(warning, "agents[0].tools")
	}

	var ungranted SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v2", "mode": "text",
		"connectors": []map[string]any{sessionSlack("team")},
		"agents":     []any{inlineSubagent("ask_slack", "team__post_message")},
	}, &ungranted))
	s.Contains(ungranted.Warnings, `agents[0].tools names "team__post_message" for subagent "ask_slack", which connector "team" does not grant: `+
		`the subagent runs without it. Grant "post_message" on connector "team" under connectors in agent.yaml, or remove "team__post_message" from agents[0].tools`)
}
