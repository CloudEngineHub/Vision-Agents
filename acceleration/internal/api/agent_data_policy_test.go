//go:build integration

package api

import (
	"maps"
	"net/http"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// DataRulesSuite checks an agent's llm_data_policy and hipaa: a save is refused what does not
// meet them, and a session runs only on the models of a shortcut that do.
type DataRulesSuite struct {
	RouterSuite
}

func TestDataRulesSuite(t *testing.T) {
	runSuite(t, new(DataRulesSuite))
}

func (s *DataRulesSuite) SetupSuite() {
	discards := options.DataHandling{TrainsOnData: options.ClaimNo, Retention: options.RetentionNone}
	keeps := options.DataHandling{TrainsOnData: options.ClaimNo, Retention: "30d"}
	s.llmInstances = []routing.ProviderConfig{
		{Provider: "keeping", Model: "keeping-model", Languages: []string{"la"}, DataPolicy: keeps},
		{Provider: "keeping", Model: "keeping-model", Languages: []string{"la"}, DataPolicy: keeps, Region: pricing.RegionEU},
		{Provider: "discarding", Model: "discarding-model", Languages: []string{"la"}, DataPolicy: discards},
		{Provider: "asking", Model: "asking-model", Languages: []string{"en"}, DataPolicy: discards},
		{Provider: "undeclared", Model: "undeclared-model", Languages: []string{"la"}},
		{Provider: "asking", Model: "covered-model", Languages: []string{"en"}, DataPolicy: discards, BAA: true},
		{Provider: "signed", Model: "signed-model", Languages: []string{"la"}, DataPolicy: discards, BAA: true},
	}
	s.llmAliases = map[string]routing.Alias{
		"mixed":  {Languages: []string{"la"}, Only: []string{"keeping/keeping-model", "discarding/discarding-model"}, Prefer: "keeping/keeping-model"},
		"clinic": {Languages: []string{"la"}, Only: []string{"discarding/discarding-model", "signed/signed-model"}, Prefer: "discarding/discarding-model"},
		"stores": {Languages: []string{"la"}, Only: []string{"keeping/keeping-model"}},
	}
	s.llmFactories = func(registry *llmrouter.Registry) {
		for _, name := range []string{"keeping", "discarding", "undeclared", "signed"} {
			registry.Register(name, func(routing.Spec) (llmrouter.Provider, error) {
				return &scriptedLLM{reply: "answered by " + name}, nil
			}, routing.OverrideRegion)
		}
	}
	register := s.llmFactories
	s.llmFactories = func(registry *llmrouter.Registry) {
		register(registry)
		// Hands its first turn to the subagent ask, then recites what came back.
		registry.Register("asking", func(routing.Spec) (llmrouter.Provider, error) {
			return &scriptedLLM{recites: true, calls: []llm.ToolCall{{ID: "ask-0", Name: "ask", Arguments: `{"input":"hello"}`}}}, nil
		})
	}
	s.RouterSuite.SetupSuite()
}

func (s *DataRulesSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// zeroRetention is the policy of an agent that handles health data.
func zeroRetention() map[string]any {
	return map[string]any{"allow_training": false, "retention": "none"}
}

// refusedSync is the refusal of a sync of a text agent with settings.
func (s *DataRulesSuite) refusedSync(settings map[string]any) ErrorDetail {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync", s.agent(settings))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	return detail
}

func (s *DataRulesSuite) agent(settings map[string]any) map[string]any {
	body := map[string]any{"name": "nurse", "hash": s.utils.uuid(), "mode": "text"}
	for key, value := range settings {
		body[key] = value
	}
	return body
}

// synced is the config of a text agent synced with settings.
func (s *DataRulesSuite) synced(settings map[string]any) AgentConfig {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", s.agent(settings), &result))
	return s.read(result.Config.Id)
}

func (s *DataRulesSuite) read(id string) AgentConfig {
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+id, nil, &read))
	return read
}

// answer is what the agent says to a message.
func (s *DataRulesSuite) answer(id string) string {
	var run Run
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/runs",
		CreateRunRequest{ConfigId: id, Input: "hello"}, &run))
	return run.FinalText
}

func (s *DataRulesSuite) TestASyncWhoseLlmDoesNotExistIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "openai/gpt-typo"})

	s.Equal(`llm: the target "openai/gpt-typo" does not exist`, detail.Message)
	s.Contains(detail.ExceptionFields, "llm")
}

func (s *DataRulesSuite) TestASyncWhoseCustomLlmDoesNotExistIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "custom/nobodys"})

	s.Equal(`llm: the custom model "custom/nobodys" does not exist`, detail.Message)
}

func (s *DataRulesSuite) TestASyncWhoseLlmKeepsDataLongerThanThePolicyIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "keeping/keeping-model", "llm_data_policy": zeroRetention()})

	s.Equal(`llm: the model "keeping/keeping-model" does not meet llm_data_policy (allow_training false and retention "none") in the region "us"`,
		detail.Message)
	s.Contains(detail.ExceptionFields, "llm")
}

func (s *DataRulesSuite) TestASyncWhoseLlmDeclaresNoDataHandlingIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "undeclared/undeclared-model", "llm_data_policy": map[string]any{"allow_training": false}})

	s.Contains(detail.Message, `the model "undeclared/undeclared-model" does not meet`)
}

func (s *DataRulesSuite) TestASyncWhoseShortcutHasNoModelThatMeetsThePolicyIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "stores", "llm_data_policy": zeroRetention()})

	s.Contains(detail.Message, `no model of the shortcut "stores" meets`)
}

// The only instance of the shortcut in the eu keeps data, though one in the us does not.
func (s *DataRulesSuite) TestAModelInAnotherRegionDoesNotMeetThePolicy() {
	detail := s.refusedSync(map[string]any{"llm": "mixed", "region": "eu", "llm_data_policy": zeroRetention()})

	s.Contains(detail.Message, `in the region "eu"`)
}

func (s *DataRulesSuite) TestAShortcutAnswersWithItsModelThatMeetsThePolicy() {
	preferred := s.synced(map[string]any{"llm": "mixed"})
	s.Require().Equal("answered by keeping", s.answer(preferred.Id), "with no policy the preferred model answers")

	held := s.synced(map[string]any{"llm": "mixed", "llm_data_policy": zeroRetention()})

	s.Equal("answered by discarding", s.answer(held.Id))
}

func (s *DataRulesSuite) TestASyncOfASubagentThatDoesNotMeetThePolicyIsRefused() {
	detail := s.refusedSync(map[string]any{"mode": "voice", "llm": "mixed", "subagent": "keeping/keeping-model", "llm_data_policy": zeroRetention()})

	s.Contains(detail.ExceptionFields, "subagent")
}

func (s *DataRulesSuite) TestAnAgentThatGivesWorkToOneWhoseLlmDoesNotMeetThePolicyIsRefused() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "clerk", "mode": "text", "llm": "keeping/keeping-model"}, nil))

	detail := s.refusedSync(map[string]any{"llm": "mixed", "llm_data_policy": zeroRetention(),
		"agents": []any{map[string]any{"tool": "ask_clerk", "description": "Files papers.", "config": "clerk"}}})

	s.Contains(detail.ExceptionFields, "agents.0.config")
}

// The child's own config asks for nothing, and the model it prefers keeps data.
func (s *DataRulesSuite) TestAnAgentGivenWorkMeetsThePolicyOfTheAgentThatGaveIt() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "clerk", "mode": "text", "llm": "mixed"}, nil))
	parent := s.synced(map[string]any{"llm": "asking/asking-model", "llm_data_policy": zeroRetention(),
		"agents": []any{map[string]any{"tool": "ask", "description": "Files papers.", "config": "clerk"}}})

	s.Contains(s.answer(parent.Id), "answered by discarding")
}

// healthData are settings of an agent that is told health data, laid over settings.
func healthData(settings map[string]any) map[string]any {
	all := map[string]any{"hipaa": true, "llm": "clinic", "llm_data_policy": zeroRetention()}
	maps.Copy(all, settings)
	return all
}

func (s *DataRulesSuite) TestASyncWhoseLlmHasNoBAAIsRefused() {
	detail := s.refusedSync(healthData(map[string]any{"llm": "discarding/discarding-model"}))
	s.Equal(`llm: the model "discarding/discarding-model" does not meet llm_data_policy (allow_training false and retention "none") `+
		`and hipaa (a provider with a signed BAA) in the region "us"`, detail.Message)

	detail = s.refusedSync(map[string]any{"llm": "mixed", "hipaa": true})
	s.Contains(detail.Message, `no model of the shortcut "mixed" meets hipaa`)
}

// The shortcut prefers a model that keeps nothing, whose vendor has signed no BAA.
func (s *DataRulesSuite) TestAShortcutAnswersOnTheModelWithABAA() {
	held := s.synced(healthData(nil))

	s.True(held.Hipaa)
	s.Contains(s.answer(held.Id), "answered by signed")
}

// The agent is held to a BAA as a whole, so each thing it would hand a conversation to is asked.
func (s *DataRulesSuite) TestASyncIsRefusedEachSettingNoVendorWithABAAProvides() {
	for field, settings := range map[string]map[string]any{
		"stt":                 {"mode": "voice", "sts": ""},
		"sts":                 {"mode": "voice", "sts": "sts-fast", "llm": "", "llm_data_policy": map[string]any{}},
		"search":              {"search": "search-fast"},
		"image":               {"image": "quick/fast"},
		"guardrail":           {"guardrail": "Answer only about appointments."},
		"sandbox":             {"sandbox": "daytona"},
		"knowledge_namespace": {"knowledge": []any{map[string]any{"source": "faq.md", "text": "Open at nine."}}},
	} {
		detail := s.refusedSync(healthData(settings))

		s.Contains(detail.ExceptionFields, field, detail.Message)
		s.Contains(detail.Message, "hipaa", field)
	}
}

func (s *DataRulesSuite) TestAGuardrailOnAModelWithABAAIsAccepted() {
	held := s.synced(healthData(map[string]any{"guardrail": "---\ntarget: careful/judge\n---\nAnswer only about appointments."}))

	s.True(held.Hipaa)
}

// The rule is the whole agent's, so llm_data_policy, which is the models', does not take it.
func (s *DataRulesSuite) TestTheDataPolicyOfTheLlmTakesNoBAARule() {
	status, _ := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		s.agent(map[string]any{"llm": "clinic", "llm_data_policy": map[string]any{"hipaa": true}}))

	s.Equal(http.StatusBadRequest, status)
}

func (s *DataRulesSuite) TestAnAgentThatGivesWorkToOneWithAKnowledgeBaseIsRefused() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "clerk", "mode": "text", "llm": "clinic", "knowledge_namespace": "papers"}, nil))

	detail := s.refusedSync(healthData(map[string]any{
		"agents": []any{map[string]any{"tool": "ask_clerk", "description": "Files papers.", "config": "clerk"}}}))

	s.Contains(detail.ExceptionFields, "agents.0.config")
	s.Contains(detail.Message, "a knowledge base is not available with hipaa")
}

// The child's own config asks for no BAA, and the model it prefers is under none.
func (s *DataRulesSuite) TestAnAgentGivenWorkIsHeldToTheBAARuleOfTheAgentThatGaveIt() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "clerk", "mode": "text", "llm": "clinic"}, nil))
	child := map[string]any{"agents": []any{map[string]any{"tool": "ask", "description": "Files papers.", "config": "clerk"}}}
	free := s.synced(map[string]any{"llm": "asking/covered-model", "agents": child["agents"]})
	s.Require().Contains(s.answer(free.Id), "answered by discarding")

	held := s.synced(healthData(map[string]any{"llm": "asking/covered-model", "agents": child["agents"]}))

	s.Contains(s.answer(held.Id), "answered by signed")
}

func (s *DataRulesSuite) TestASessionOfAnAgentUnderABAAKeepsNoMemory() {
	held := s.synced(healthData(nil))

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sessions",
		map[string]any{"config_id": held.Id, "memory": map[string]any{"enabled": true, "user_id": "alice"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(detail.Message, "cannot use memory")
}

func (s *DataRulesSuite) TestTheBAARuleStaysUntilItIsTurnedOff() {
	held := s.synced(healthData(nil))
	s.True(s.synced(map[string]any{"llm": "clinic"}).Hipaa, "a sync that leaves it out")

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+held.Id,
		map[string]any{"name": "nurse", "mode": "text", "llm": "clinic"}, &updated))
	s.True(updated.Hipaa, "an update that leaves it out")

	status, detail := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+held.Id, map[string]any{"search": "search-fast"})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(detail.ExceptionFields, "search")

	s.False(s.synced(map[string]any{"llm": "clinic", "hipaa": false}).Hipaa)
}

// An app can ask it of everything it does, whatever its agents say.
func (s *DataRulesSuite) TestAnAppsPolicyRequiresABAAOfEveryAgent() {
	held := s.synced(map[string]any{"llm": "clinic"})
	s.Contains(s.answer(held.Id), "answered by discarding")

	var policy Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"data_policy": map[string]any{"hipaa": true}}, &policy))
	s.Require().NotNil(policy.DataPolicy)
	s.True(value(policy.DataPolicy.Hipaa))
	s.Contains(s.answer(held.Id), "answered by signed")
}

func (s *DataRulesSuite) TestARouterConfigKeepsItsBAARule() {
	var created RouterConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/router/configs",
		map[string]any{"name": "clinic", "llm": map[string]any{"target": "clinic", "data_policy": map[string]any{"hipaa": true}}}, &created))

	s.Require().NotNil(created.Llm.DataPolicy)
	s.True(value(created.Llm.DataPolicy.Hipaa))
}

func (s *DataRulesSuite) TestARetentionThatIsNoDurationIsRefused() {
	detail := s.refusedSync(map[string]any{"llm": "mixed", "llm_data_policy": map[string]any{"retention": "ages"}})

	s.Contains(detail.Message, `must be "none" or a duration`)
}

func (s *DataRulesSuite) TestAPolicyWithARegionIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		s.agent(map[string]any{"llm": "mixed", "llm_data_policy": map[string]any{"region": "eu"}}))

	s.Equal(http.StatusBadRequest, status)
}

func (s *DataRulesSuite) TestASyncThatLeavesOutThePolicyKeepsItAndAnEmptyOneRemovesIt() {
	s.synced(map[string]any{"llm": "mixed", "llm_data_policy": zeroRetention()})

	kept := s.synced(map[string]any{"llm": "mixed"})
	s.Require().NotNil(kept.LlmDataPolicy)
	s.Equal("none", value(kept.LlmDataPolicy.Retention))
	s.False(value(kept.LlmDataPolicy.AllowTraining))

	s.Nil(s.synced(map[string]any{"llm": "mixed", "llm_data_policy": map[string]any{}}).LlmDataPolicy)
}

func (s *DataRulesSuite) TestAnUpdateThatLeavesOutThePolicyKeepsIt() {
	held := s.synced(map[string]any{"llm": "mixed", "llm_data_policy": zeroRetention()})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+held.Id,
		map[string]any{"name": "nurse", "mode": "text", "llm": "mixed"}, &updated))

	s.Require().NotNil(updated.LlmDataPolicy)
	s.Equal("none", value(updated.LlmDataPolicy.Retention))
}

func (s *DataRulesSuite) TestAPatchToAModelThatDoesNotMeetThePolicyIsRefused() {
	held := s.synced(map[string]any{"llm": "mixed", "llm_data_policy": zeroRetention()})

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+held.Id, map[string]any{"llm": "keeping/keeping-model"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(message, `the model "keeping/keeping-model" does not meet`)
}

func (s *DataRulesSuite) TestACreateWithAPolicyItsLlmDoesNotMeetIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "nurse", "mode": "text", "llm": "stores", "llm_data_policy": zeroRetention()})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(message, `no model of the shortcut "stores" meets`)
}

func (s *DataRulesSuite) TestARouterConfigKeepsTheDataPolicyOfItsLlm() {
	var created RouterConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/router/configs",
		map[string]any{"name": "private", "llm": map[string]any{"target": "mixed", "data_policy": zeroRetention()}}, &created))

	s.Require().NotNil(created.Llm)
	s.Require().NotNil(created.Llm.DataPolicy)
	s.Equal("none", value(created.Llm.DataPolicy.Retention))
}
