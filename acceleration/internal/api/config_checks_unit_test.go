package api

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// InlineSubagentToolWarningsSuite checks which tools listed on inline subagents produce a sync
// warning because the agent config does not provide them.
type InlineSubagentToolWarningsSuite struct {
	suite.Suite
}

func TestInlineSubagentToolWarningsSuite(t *testing.T) {
	suite.Run(t, new(InlineSubagentToolWarningsSuite))
}

func inlineChildConfig(tools ...string) store.AgentConfig {
	return store.AgentConfig{
		Mode: store.AgentModeText,
		Agents: []store.ChildAgent{
			{Tool: "ask_helper", Instructions: "Be brief.", Tools: tools},
		},
	}
}

func (s *InlineSubagentToolWarningsSuite) TestConfigWithoutAgentsProducesNoWarnings() {
	s.Nil(inlineSubagentToolWarnings(store.AgentConfig{Mode: store.AgentModeText}))
}

func (s *InlineSubagentToolWarningsSuite) TestStoredChildConfigEntryProducesNoWarnings() {
	config := store.AgentConfig{
		Mode:   store.AgentModeText,
		Agents: []store.ChildAgent{{Config: "billing", Tool: "ask_billing"}},
	}
	s.Nil(inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestToolListedInToolGroupProducesNoWarning() {
	config := inlineChildConfig("lookup_order")
	config.ToolGroups = []store.ToolGroup{{Name: "orders", Tools: []string{" lookup_order "}}}

	s.Nil(inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestUndeclaredToolWarnsNamingTheToolAndAgentYAML() {
	warnings := inlineSubagentToolWarnings(inlineChildConfig("lookup_order"))

	s.Equal([]string{
		`agents[0].tools names "lookup_order" for subagent "ask_helper", which no tool group of the agent declares: ` +
			`the subagent runs without it. Add "lookup_order" to a tool group under tools in agent.yaml, or remove it from agents[0].tools`,
	}, warnings)
}

func (s *InlineSubagentToolWarningsSuite) TestVideoFramesToolProducesNoWarningWithoutAToolGroup() {
	s.Nil(inlineSubagentToolWarnings(inlineChildConfig(agent.VideoFramesTool)))
}

func (s *InlineSubagentToolWarningsSuite) TestSearchProducesNoWarningByDefaultAndWarnsWhenDisabled() {
	s.Nil(inlineSubagentToolWarnings(inlineChildConfig("search")))

	disabled := inlineChildConfig("search")
	disabled.Models.Search = session.NoSearch
	s.Equal([]string{
		`agents[0].tools names "search" for subagent "ask_helper", which the agent does not have because search is set to "none": ` +
			`the subagent runs without it. Remove search: none (or set a search model) in agent.yaml, or remove "search" from agents[0].tools`,
	}, inlineSubagentToolWarnings(disabled))
}

func (s *InlineSubagentToolWarningsSuite) TestLookupWarnsWithoutKnowledgeAndClearsWhenKnowledgeNamespaceIsSet() {
	without := inlineChildConfig("lookup")
	s.Equal([]string{
		`agents[0].tools names "lookup" for subagent "ask_helper", which the agent does not have because it has no knowledge: ` +
			`the subagent runs without it. Add files or URLs under knowledge/, or remove "lookup" from agents[0].tools in agent.yaml`,
	}, inlineSubagentToolWarnings(without))

	with := inlineChildConfig("lookup")
	with.KnowledgeNamespace = "support"
	s.Nil(inlineSubagentToolWarnings(with))
}

func (s *InlineSubagentToolWarningsSuite) TestLookupInAToolGroupStillWarnsWithoutKnowledge() {
	config := inlineChildConfig("lookup")
	config.ToolGroups = []store.ToolGroup{{Name: "kb", OutputRetention: "1h", Tools: []string{"lookup"}}}

	s.Equal([]string{
		`agents[0].tools names "lookup" for subagent "ask_helper", which the agent does not have because it has no knowledge: ` +
			`the subagent runs without it. Add files or URLs under knowledge/, or remove "lookup" from agents[0].tools in agent.yaml`,
	}, inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestSearchInAToolGroupStillWarnsWhenSearchIsNone() {
	config := inlineChildConfig("search")
	config.Models.Search = session.NoSearch
	config.ToolGroups = []store.ToolGroup{{Name: "web", Loading: store.ToolLoadingDeferred, Tools: []string{"search"}}}

	s.Equal([]string{
		`agents[0].tools names "search" for subagent "ask_helper", which the agent does not have because search is set to "none": ` +
			`the subagent runs without it. Remove search: none (or set a search model) in agent.yaml, or remove "search" from agents[0].tools`,
	}, inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestSchedulingToolWarnsUnlessSchedulingIsEnabled() {
	without := inlineChildConfig("schedule_task")
	s.Equal([]string{
		`agents[0].tools names "schedule_task" for subagent "ask_helper", which the agent does not have because scheduling is not enabled: ` +
			`the subagent runs without it. Enable scheduling in agent.yaml (or list "schedule_task" in a tool group under tools), or remove it from agents[0].tools`,
	}, inlineSubagentToolWarnings(without))

	with := inlineChildConfig("schedule_task", "list_scheduled_tasks", "update_scheduled_task", "cancel_scheduled_task")
	with.Scheduling.Enabled = true
	s.Nil(inlineSubagentToolWarnings(with))
}

func (s *InlineSubagentToolWarningsSuite) TestModerationToolWarnsUnlessRoleIsAgentModerator() {
	without := inlineChildConfig(moderator.QueryReviewQueueTool)
	s.Equal([]string{
		`agents[0].tools names "query_review_queue" for subagent "ask_helper", which the agent does not have because role is not "agent_moderator": ` +
			`the subagent runs without it. Set role to "agent_moderator" in agent.yaml (or list "query_review_queue" in a tool group under tools), or remove it from agents[0].tools`,
	}, inlineSubagentToolWarnings(without))

	with := inlineChildConfig(moderator.QueryReviewQueueTool, moderator.ModerationSummaryTool)
	with.Role = store.RoleAgentModerator
	s.Nil(inlineSubagentToolWarnings(with))
}

func (s *InlineSubagentToolWarningsSuite) TestWhatsAppTemplateToolWarnsUnlessABindingListsTemplates() {
	without := inlineChildConfig(session.SendTemplateTool)
	s.Equal([]string{
		`agents[0].tools names "send_whatsapp_template" for subagent "ask_helper", which the agent does not have because no WhatsApp connector binding lists templates: ` +
			`the subagent runs without it. Add templates to a WhatsApp binding under connectors (or list "send_whatsapp_template" in a tool group under tools) in agent.yaml, or remove it from agents[0].tools`,
	}, inlineSubagentToolWarnings(without))

	with := inlineChildConfig(session.SendTemplateTool)
	with.Connectors = []store.ConnectorBinding{{
		Name:        "wa",
		ConnectorID: store.WhatsAppConnector,
		Templates:   []store.WhatsAppTemplate{{Name: "order_update", Language: "en_US"}},
	}}
	s.Nil(inlineSubagentToolWarnings(with))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolGrantedByNameOrPatternProducesNoWarning() {
	byName := inlineChildConfig("crm__get_ticket")
	byName.Connectors = []store.ConnectorBinding{{
		Name:        "crm",
		ConnectorID: "custom_crm",
		Tools:       []store.ToolGrant{{Name: "get_ticket"}},
	}}
	s.Nil(inlineSubagentToolWarnings(byName))

	patterns := []string{"get_*"}
	byPattern := inlineChildConfig("crm__get_ticket")
	byPattern.Connectors = []store.ConnectorBinding{{
		Name:         "crm",
		ConnectorID:  "custom_crm",
		ToolPatterns: &patterns,
	}}
	s.Nil(inlineSubagentToolWarnings(byPattern))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolNotGrantedByBindingWarnsNamingTheConnectorAndAgentYAML() {
	patterns := []string{"get_*"}
	config := inlineChildConfig("crm__delete_ticket")
	config.Connectors = []store.ConnectorBinding{{
		Name:         "crm",
		ConnectorID:  "custom_crm",
		ToolPatterns: &patterns,
	}}

	s.Equal([]string{
		`agents[0].tools names "crm__delete_ticket" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "delete_ticket" on connector "crm" under connectors in agent.yaml, or remove "crm__delete_ticket" from agents[0].tools`,
	}, inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolOnSandboxOnlyBindingWarns() {
	config := inlineChildConfig("crm__get_ticket")
	config.Connectors = []store.ConnectorBinding{{
		Name:        "crm",
		ConnectorID: "custom_crm",
		Sandbox:     true,
	}}

	s.Equal([]string{
		`agents[0].tools names "crm__get_ticket" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "get_ticket" on connector "crm" under connectors in agent.yaml, or remove "crm__get_ticket" from agents[0].tools`,
	}, inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolWithEmptyNonNilToolPatternsProducesNoWarning() {
	empty := []string{}
	config := inlineChildConfig("crm__any_tool")
	config.Connectors = []store.ConnectorBinding{{
		Name:         "crm",
		ConnectorID:  "custom_crm",
		ToolPatterns: &empty,
	}}
	s.Nil(inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolPatternsTakePrecedenceOverTools() {
	patterns := []string{"get_*"}
	matched := inlineChildConfig("crm__get_ticket")
	matched.Connectors = []store.ConnectorBinding{{
		Name:         "crm",
		ConnectorID:  "custom_crm",
		ToolPatterns: &patterns,
		Tools:        []store.ToolGrant{{Name: "delete_ticket"}},
	}}
	s.Nil(inlineSubagentToolWarnings(matched))

	unmatched := inlineChildConfig("crm__delete_ticket")
	unmatched.Connectors = matched.Connectors
	s.Equal([]string{
		`agents[0].tools names "crm__delete_ticket" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "delete_ticket" on connector "crm" under connectors in agent.yaml, or remove "crm__delete_ticket" from agents[0].tools`,
	}, inlineSubagentToolWarnings(unmatched))

	empty := []string{}
	openPatterns := inlineChildConfig("crm__delete_ticket")
	openPatterns.Connectors = []store.ConnectorBinding{{
		Name:         "crm",
		ConnectorID:  "custom_crm",
		ToolPatterns: &empty,
		Tools:        []store.ToolGrant{{Name: "get_ticket"}},
	}}
	s.Nil(inlineSubagentToolWarnings(openPatterns))
}

func (s *InlineSubagentToolWarningsSuite) TestOptionalSessionConnectorLoginToolsProduceNoWarningWhileRequiredAndFixedWarn() {
	optionalSession := inlineChildConfig("crm__list_tools", "crm__call_tool")
	optionalSession.Connectors = []store.ConnectorBinding{{
		Name:        "crm",
		ConnectorID: "custom_crm",
		Connection:  store.ConnectionBinding{Type: string(AgentConnectorSelectionTypeSession)},
		Tools:       []store.ToolGrant{{Name: "get_ticket"}},
	}}
	s.Nil(inlineSubagentToolWarnings(optionalSession))

	requiredSession := inlineChildConfig("crm__list_tools", "crm__call_tool")
	requiredSession.Connectors = []store.ConnectorBinding{{
		Name:        "crm",
		ConnectorID: "custom_crm",
		Connection:  store.ConnectionBinding{Type: string(AgentConnectorSelectionTypeSession)},
		Required:    true,
		Tools:       []store.ToolGrant{{Name: "get_ticket"}},
	}}
	s.Equal([]string{
		`agents[0].tools names "crm__list_tools" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "list_tools" on connector "crm" under connectors in agent.yaml, or remove "crm__list_tools" from agents[0].tools`,
		`agents[0].tools names "crm__call_tool" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "call_tool" on connector "crm" under connectors in agent.yaml, or remove "crm__call_tool" from agents[0].tools`,
	}, inlineSubagentToolWarnings(requiredSession))

	fixed := inlineChildConfig("crm__list_tools", "crm__call_tool")
	fixed.Connectors = []store.ConnectorBinding{{
		Name:        "crm",
		ConnectorID: "custom_crm",
		Connection:  store.ConnectionBinding{Type: string(AgentConnectorSelectionTypeFixed), ConnectionID: "conn_1"},
		Tools:       []store.ToolGrant{{Name: "get_ticket"}},
	}}
	s.Equal([]string{
		`agents[0].tools names "crm__list_tools" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "list_tools" on connector "crm" under connectors in agent.yaml, or remove "crm__list_tools" from agents[0].tools`,
		`agents[0].tools names "crm__call_tool" for subagent "ask_helper", which connector "crm" does not grant: ` +
			`the subagent runs without it. Grant "call_tool" on connector "crm" under connectors in agent.yaml, or remove "crm__call_tool" from agents[0].tools`,
	}, inlineSubagentToolWarnings(fixed))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorToolWhoseConnectorWasLeftOutWarns() {
	config := inlineChildConfig("crm__get_ticket")
	config.LeftOutConnectors = []store.LeftOutConnector{{Name: "crm", ConnectorID: "custom_crm", Connection: "prod"}}

	s.Equal([]string{
		`agents[0].tools names "crm__get_ticket" for subagent "ask_helper", whose connector "crm" was left out of the sync: ` +
			`the subagent runs without it. Create the connector or connection in the app and sync again, or remove "crm__get_ticket" from agents[0].tools`,
	}, inlineSubagentToolWarnings(config))
}

func (s *InlineSubagentToolWarningsSuite) TestConnectorShapedToolWithNoBindingOrGroupWarnsAndPassesWhenGrouped() {
	unbounded := inlineChildConfig("crm__get_ticket")
	s.Equal([]string{
		`agents[0].tools names "crm__get_ticket" for subagent "ask_helper", which no tool group or connector binding of the agent declares: ` +
			`the subagent runs without it. Add connector "crm" under connectors or "crm__get_ticket" to a tool group under tools in agent.yaml, or remove it from agents[0].tools`,
	}, inlineSubagentToolWarnings(unbounded))

	grouped := inlineChildConfig("crm__get_ticket")
	grouped.ToolGroups = []store.ToolGroup{{Name: "custom", Tools: []string{"crm__get_ticket"}}}
	s.Nil(inlineSubagentToolWarnings(grouped))
}
