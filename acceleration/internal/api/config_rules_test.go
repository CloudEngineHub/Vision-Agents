//go:build integration

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Rules that every write of an agent config (create, update, patch and sync) holds a new or
// changed value to, and that let through a value the config already held: the tags a session
// takes, and a connector binding that grants something.

// badTag is a tag whose key a session refuses as it starts (routing.Tags.Validate).
var badTag = map[string]any{"cost center": "finance"}

const badTagRefusal = `tags: the tag key "cost center" must have 1 to 64 characters`

func (s *ConfigsSuite) TestACreateWithAnIncorrectTagIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "tags": badTag})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Contains(detail.Message, badTagRefusal)
}

func (s *ConfigsSuite) TestACreateWithMoreThan16TagsIsRefused() {
	tags := map[string]any{}
	for i := range 17 {
		tags[fmt.Sprintf("label%d", i)] = "x"
	}

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "assistant", "tags": tags})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, "the number of tags must be 16 or fewer")
}

func (s *ConfigsSuite) TestAnUpdateWithAnIncorrectTagIsRefused() {
	id := s.createConfig(map[string]any{"name": "assistant"}).Id

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id, map[string]any{"name": "assistant", "tags": badTag})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, badTagRefusal)
}

func (s *ConfigsSuite) TestAPatchWithAnIncorrectTagIsRefused() {
	id := s.createConfig(map[string]any{"name": "assistant"}).Id

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id, map[string]any{"tags": badTag})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, badTagRefusal)
}

func (s *ConfigsSuite) TestASyncWithAnIncorrectTagIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{"name": "assistant", "hash": "v1", "tags": badTag})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, badTagRefusal)
}

func (s *ConfigsSuite) TestAnUpdateOfAnotherFieldKeepsAStoredIncorrectTag() {
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "instructions": "Be brief.", "tags": badTag}, nil))
}

func (s *ConfigsSuite) TestAPatchOfAnotherFieldKeepsAStoredIncorrectTag() {
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief.", "tags": map[string]any{"cost center": "finance", "team_lead": "ana"}}, nil))
}

func (s *ConfigsSuite) TestASyncOfAnotherFieldKeepsAStoredIncorrectTagAndWarnsAboutIt() {
	s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief.", "tags": badTag}, &result))

	s.Require().Len(result.Warnings, 1)
	s.True(strings.HasPrefix(result.Warnings[0], badTagRefusal), result.Warnings[0])
	s.True(strings.HasSuffix(result.Warnings[0], ": a session of the agent cannot start until you change the tags"), result.Warnings[0])
}

// A stored tag whose value changes is a new tag.
func (s *ConfigsSuite) TestAPatchThatChangesTheValueOfAStoredIncorrectTagIsRefused() {
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"tags": map[string]any{"cost center": "sales"}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, badTagRefusal)
}

func (s *ConfigsSuite) TestAPatchThatAddsATagToAConfigWith16IsRefused() {
	tags := map[string]string{}
	for i := range 16 {
		tags[fmt.Sprintf("label%d", i)] = "x"
	}
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) { config.Tags = tags })
	sent := map[string]any{"label16": "x"}
	for key, value := range tags {
		sent[key] = value
	}

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id, map[string]any{"tags": sent})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, "the number of tags must be 16 or fewer")
}

func (s *ConfigsSuite) TestAPatchThatChangesEveryValueOfMoreThan16StoredTagsIsSaved() {
	tags, sent := map[string]string{}, map[string]any{}
	for i := range 17 {
		tags[fmt.Sprintf("label%d", i)] = "x"
		sent[fmt.Sprintf("label%d", i)] = "y"
	}
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) { config.Tags = tags })

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id, map[string]any{"tags": sent}, nil))
}

func (s *ConfigsSuite) TestAPatchOfAnotherFieldKeepsMoreThan16StoredTags() {
	tags := map[string]string{}
	for i := range 17 {
		tags[fmt.Sprintf("label%d", i)] = "x"
	}
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) { config.Tags = tags })

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief."}, nil))
}

// The warning is said on every sync until the tags are fixed, also on one that writes nothing.
func (s *ConfigsSuite) TestAnUnchangedSyncStillWarnsAboutAStoredIncorrectTag() {
	declaration := map[string]any{"name": "assistant", "hash": "v1"}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", declaration, nil))
	config, err := s.store.AgentConfigs.GetByName(s.T().Context(), s.customerID(), "assistant")
	s.Require().NoError(err)
	config.Tags = map[string]string{"cost center": "finance"}
	s.Require().NoError(s.store.AgentConfigs.Update(s.T().Context(), &config))

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", declaration, &result))

	s.True(result.Unchanged)
	s.Require().Len(result.Warnings, 1)
	s.True(strings.HasPrefix(result.Warnings[0], badTagRefusal), result.Warnings[0])
}

// What the sync's warning says: a session of an agent with an incorrect tag does not start.
func (s *ConfigsSuite) TestASessionOfAnAgentWithAStoredIncorrectTagIsRefused() {
	id := s.storedWith(map[string]any{"name": "assistant", "mode": "text"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})
	request := textSession(nil)
	request.ConfigId = &id

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", request)

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `the tag key "cost center" must have 1 to 64 characters`)
}

// The dashboard tests an agent's unsaved changes on a copy it creates from the stored config.
func (s *ConfigsSuite) TestATestCopyOfAConfigWithAStoredIncorrectTagIsCreated() {
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"cost center": "finance"}
	})

	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-a1b2c3", "tags": map[string]any{"cost center": "finance", "agent": "assistant", store.DraftOfTag: id},
	}, nil))
}

// A team tag stored before the team rule is kept on a test copy, as on an update.
func (s *ConfigsSuite) TestATestCopyOfAConfigWithAStoredIncorrectTeamTagIsCreated() {
	id := s.storedWith(map[string]any{"name": "assistant"}, func(config *store.AgentConfig) {
		config.Tags = map[string]string{"team": "customer support"}
	})

	created := s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-a1b2c3", "tags": map[string]any{"team": "customer support", store.DraftOfTag: id},
	}, nil)
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-d4e5f6", "tags": map[string]any{"team": "sales team", store.DraftOfTag: id},
	})

	s.Equal(http.StatusCreated, created)
	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `tags.team "sales team" is not a correct team name`)
}

// toollessLinear binds Linear per session with no tools, no tool_patterns, no events and no
// sandbox: a binding that gives the agent nothing.
func toollessLinear() map[string]any {
	return map[string]any{"name": "issues", "connector_id": "linear", "connection": map[string]any{"type": "session"},
		"tools": []map[string]any{}}
}

const toollessRefusal = `the connector binding "issues" allows no tools: set tools or tool_patterns`

func (s *ConfigsSuite) TestACreateWithABindingThatAllowsNoToolsIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{toollessLinear()}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(toollessRefusal, detail.Message)
}

func (s *ConfigsSuite) TestAnUpdateWithABindingThatAllowsNoToolsIsRefused() {
	id := s.createConfig(map[string]any{"name": "assistant"}).Id

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "connectors": []map[string]any{toollessLinear()}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(toollessRefusal, message)
}

func (s *ConfigsSuite) TestAPatchWithABindingThatAllowsNoToolsIsRefused() {
	id := s.createConfig(map[string]any{"name": "assistant"}).Id

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"connectors": []map[string]any{toollessLinear()}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(toollessRefusal, message)
}

func (s *ConfigsSuite) TestASyncWithABindingThatAllowsNoToolsIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "connectors": []map[string]any{toollessLinear()}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(toollessRefusal, message)
}

// TestABindingThatAllowsNoToolsAfterAnotherIsRefusedAtItsOwnIndex: exception_fields names the
// second binding, since the first grants tools.
func (s *ConfigsSuite) TestABindingThatAllowsNoToolsAfterAnotherIsRefusedAtItsOwnIndex() {
	granting := toollessLinear()
	granting["name"], granting["tool_patterns"] = "tracker", []string{"*"}

	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{granting, toollessLinear()}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(toollessRefusal, detail.Message)
	s.Equal(map[string]string{"connectors.1.tools": "must not be empty: set tools or tool_patterns"}, detail.ExceptionFields)
}

// A binding that changes from granting tools to granting none is a new grant of nothing.
func (s *ConfigsSuite) TestAnUpdateThatTakesEveryToolFromABindingIsRefused() {
	granting := toollessLinear()
	granting["tool_patterns"] = []string{"*"}
	id := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{granting}}).Id

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "connectors": []map[string]any{toollessLinear()}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(toollessRefusal, message)
}

// A fixed binding of a channel is how the agent answers on its line, and grants no tools.
func (s *ConfigsSuite) TestAChannelBindingThatAllowsNoToolsIsSaved() {
	s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{{
		"name": "bot", "connector_id": "slack_bot", "tools": []map[string]any{},
		"connection": map[string]any{"type": "fixed", "connection_id": s.connectionTo("slack_bot", "")},
	}}})
}

// slack.yaml has a channel block that reads no messages: an agent does not answer on it, so a
// binding of it that allows no tools gives the agent nothing.
func (s *ConfigsSuite) TestABindingOfAConnectorWhoseChannelReadsNoMessagesThatAllowsNoToolsIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "assistant",
		"connectors": []map[string]any{{"name": "issues", "connector_id": "slack", "tools": []map[string]any{},
			"connection": map[string]any{"type": "session"}}}})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(toollessRefusal, message)
}

// A sandbox binding gives code in the sandbox the connector's API, with no tools.
func (s *ConfigsSuite) TestASandboxBindingThatAllowsNoToolsIsSaved() {
	s.createConfig(map[string]any{"name": "assistant", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true)}})
}

func (s *ConfigsSuite) TestAnUpdateOfAnotherFieldKeepsAStoredBindingThatAllowsNoTools() {
	id := s.storedWithToollessBinding()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "instructions": "Be brief.", "connectors": []map[string]any{toollessLinear()}}, nil))
}

func (s *ConfigsSuite) TestAPatchOfAnotherFieldKeepsAStoredBindingThatAllowsNoTools() {
	id := s.storedWithToollessBinding()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief.", "connectors": []map[string]any{toollessLinear()}}, nil))
}

func (s *ConfigsSuite) TestASyncOfAnotherFieldKeepsAStoredBindingThatAllowsNoTools() {
	s.storedWithToollessBinding()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v2", "instructions": "Be brief.", "connectors": []map[string]any{toollessLinear()},
	}, nil))
}

func (s *ConfigsSuite) TestATestCopyOfAConfigWithAStoredBindingThatAllowsNoToolsIsCreated() {
	id := s.storedWithToollessBinding()

	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-a1b2c3", "connectors": []map[string]any{toollessLinear()},
		"tags": map[string]any{store.DraftOfTag: id},
	}, nil))
}

// storedWith is the id of a config created with body and then changed by edit through the store,
// past the API, as a config written before a rule holds it.
func (s *ConfigsSuite) storedWith(body map[string]any, edit func(*store.AgentConfig)) string {
	id := s.createConfig(body).Id
	ctx := s.T().Context()
	config, err := s.store.AgentConfigs.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	edit(&config)
	s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))
	return id
}

// storedWithToollessBinding is the id of a config named assistant that holds toollessLinear.
func (s *ConfigsSuite) storedWithToollessBinding() string {
	granting := toollessLinear()
	granting["tool_patterns"] = []string{"*"}
	return s.storedWith(map[string]any{"name": "assistant", "connectors": []map[string]any{granting}}, func(config *store.AgentConfig) {
		config.Connectors[0].ToolPatterns = nil
	})
}
