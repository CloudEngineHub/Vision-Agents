//go:build integration

package api

import (
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Every config write refuses a binding that grants a tool by name when the app's scope subset for the
// connector cuts that tool, since a session would not offer it.

// narrowableConnector defines a custom connector of the app whose scopes it may narrow, and returns its id.
// echo needs chat:write, fail needs channels:read, and wide needs groups:read and channels:read.
// admin needs a scope that scopes.list does not hold.
func (s *ConfigsSuite) narrowableConnector() string {
	id := "custom_n" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(`
id: ` + id + `
revision: 1
name: Narrowable
endpoints:
  authorize: https://8.8.8.8/authorize
  token: https://8.8.8.8/token
  mcp: https://8.8.8.8/mcp
schemes: [oauth2_code]
client:
  registration: [customer]
scopes:
  list: [chat:write, channels:read, groups:read]
  narrowable: true
tool_sources:
  - kind: mcp
    endpoint: mcp
    tools:
      - name: echo
        needs_scopes: [chat:write]
      - name: fail
        needs_scopes: [channels:read]
      - name: wide
        needs_scopes: [groups:read, channels:read]
      - name: admin
        needs_scopes: [admin]
`))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// cutRefusal is the refusal of the binding named crm to connector, granting fail and wide under a
// subset of chat:write.
func cutRefusal(connector string) string {
	return `the connector binding "crm" grants tools that need scopes the app does not ask for at the connector "` + connector +
		`": remove "fail", "wide" from tools, or add "channels:read", "groups:read" with PUT /v1/agents/connectors/` + connector + `/scopes`
}

// TestACreateRefusesABindingToToolsTheScopeSubsetCuts: the refusal is about the second binding,
// so exception_fields names that one.
func (s *ConfigsSuite) TestACreateRefusesABindingToToolsTheScopeSubsetCuts() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "support",
		"connectors": []map[string]any{sessionGranting(connector, "inbox", "echo"), sessionGranting(connector, "crm", "fail", "echo", "wide")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorTypeInvalidRequest, failure.Type)
	s.Equal("invalid_request", failure.Code)
	s.Equal(cutRefusal(connector), failure.Message)
	s.Equal(map[string]string{"connectors.1.tools": cutRefusal(connector)}, failure.ExceptionFields)
}

// TestACreateRefusesACutBindingThatComesBeforeOneTheScopeSubsetKeeps: the refusal is about the first
// binding, so exception_fields names that one.
func (s *ConfigsSuite) TestACreateRefusesACutBindingThatComesBeforeOneTheScopeSubsetKeeps() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "support",
		"connectors": []map[string]any{sessionGranting(connector, "crm", "fail", "echo", "wide"), sessionGranting(connector, "inbox", "echo")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure.Message)
	s.Equal(map[string]string{"connectors.0.tools": cutRefusal(connector)}, failure.ExceptionFields)
}

func (s *ConfigsSuite) TestAFixedBindingToToolsTheScopeSubsetCutsIsRefused() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")
	fixed := fixedLinear("crm", s.connectionTo(connector, ""))
	fixed["connector_id"] = connector
	fixed["tools"] = []map[string]any{{"name": "fail", "schema_digest": toolDigest}, {"name": "wide", "schema_digest": toolDigest}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{fixed}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure)
}

// TestAScopeSubsetKeepsAToolItHolds: echo needs chat:write, which the subset holds.
func (s *ConfigsSuite) TestAScopeSubsetKeepsAToolItHolds() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "inbox", "echo")}})

	s.Equal([]ConnectorToolGrant{{Name: "echo"}}, value(s.read(created.Id).Connectors)[0].Tools)
}

// TestAScopeSubsetKeepsAToolTheManifestDoesNotName: open is not one of the tools the manifest lists, so no scope cuts it.
func (s *ConfigsSuite) TestAScopeSubsetKeepsAToolTheManifestDoesNotName() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "inbox", "open")}})

	s.Equal([]ConnectorToolGrant{{Name: "open"}}, value(s.read(created.Id).Connectors)[0].Tools)
}

// TestAScopeSubsetKeepsABindingThatGrantsByPattern: a pattern names no tool, so the subset cuts none.
func (s *ConfigsSuite) TestAScopeSubsetKeepsABindingThatGrantsByPattern() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionBinding("every", connector)}})

	s.Equal(&[]string{"*"}, value(s.read(created.Id).Connectors)[0].ToolPatterns)
}

func (s *ConfigsSuite) TestAScopeSubsetForAnotherConnectorCutsNothing() {
	connector, other := s.narrowableConnector(), s.narrowableConnector()
	s.askFor(other, "chat:write")

	s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "crm", "fail", "wide")}})
}

// TestWithNoScopeSubsetEveryToolScopesListHoldsIsSaved is the control: with no subset, a save
// checks scopes.list only, as it did before.
func (s *ConfigsSuite) TestWithNoScopeSubsetEveryToolScopesListHoldsIsSaved() {
	connector := s.narrowableConnector()

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "crm", "echo", "fail", "wide")}})

	s.Equal([]ConnectorToolGrant{{Name: "echo"}, {Name: "fail"}, {Name: "wide"}}, value(s.read(created.Id).Connectors)[0].Tools)
}

// TestAToolOutsideScopesListKeepsItsRefusalUnderAScopeSubset: a tool that needs a scope outside scopes.list
// is refused before the subset is checked, with the same text as without a subset.
func (s *ConfigsSuite) TestAToolOutsideScopesListKeepsItsRefusalUnderAScopeSubset() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "crm", "fail", "admin")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector "`+connector+`" does not request the scopes "admin" that the tool "admin" of the connector binding "crm" needs`, failure)
}

// savedBeforeTheScopeSubset saves a config named support that grants fail and wide by name, then
// has the app ask for chat:write only. It returns the config, the connector and the binding.
func (s *ConfigsSuite) savedBeforeTheScopeSubset() (AgentConfig, string, map[string]any) {
	connector := s.narrowableConnector()
	binding := sessionGranting(connector, "crm", "fail", "wide")
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})
	s.askFor(connector, "chat:write")
	return created, connector, binding
}

// TestReplacingAConfigInAToolTheScopeSubsetCutsIsRefused: a config saved before the subset keeps
// its binding, and a replace that sends the binding again is refused.
func (s *ConfigsSuite) TestReplacingAConfigInAToolTheScopeSubsetCutsIsRefused() {
	created, connector, binding := s.savedBeforeTheScopeSubset()

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestPatchingAConfigInAToolTheScopeSubsetCutsIsRefused() {
	created, connector, binding := s.savedBeforeTheScopeSubset()

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

// TestPatchingAConfigWithoutItsConnectorsAfterAScopeSubsetSavesItAsBefore is the control: a patch that leaves connectors out
// does not read the subset, so the binding the subset cuts stays in the config saved before it.
func (s *ConfigsSuite) TestPatchingAConfigWithoutItsConnectorsAfterAScopeSubsetSavesItAsBefore() {
	created, _, _ := s.savedBeforeTheScopeSubset()

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support-renamed"}, &patched))

	s.Equal(created.Connectors, patched.Connectors)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

// TestSyncingTheStoredHashAfterAScopeSubsetAnswersUnchanged is the control: a sync that sends the hash of the stored config
// writes nothing, so it does not check the binding the subset now cuts.
func (s *ConfigsSuite) TestSyncingTheStoredHashAfterAScopeSubsetAnswersUnchanged() {
	connector := s.narrowableConnector()
	body := map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionGranting(connector, "crm", "fail", "wide")}}
	var first SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &first))
	s.Require().False(first.Unchanged)
	s.askFor(connector, "chat:write")

	var again SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", body, &again))

	s.True(again.Unchanged)
	s.Equal(first.Config.Connectors, again.Config.Connectors)
}

// TestSyncingAConfigInAToolTheScopeSubsetCutsIsRefused: the sync sends the stored config support
// again with a new hash, so it writes.
func (s *ConfigsSuite) TestSyncingAConfigInAToolTheScopeSubsetCutsIsRefused() {
	created, connector, binding := s.savedBeforeTheScopeSubset()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

// TestATestCopyOfAConfigHoldingAToolTheScopeSubsetCutsIsRefused: a test copy made with draft_of keeps no
// binding the subset cuts, since its session would leave the tool out as the original's does.
func (s *ConfigsSuite) TestATestCopyOfAConfigHoldingAToolTheScopeSubsetCutsIsRefused() {
	created, connector, binding := s.savedBeforeTheScopeSubset()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support-test-a1b2c3", "connectors": []map[string]any{binding}, "tags": map[string]any{store.DraftOfTag: created.Id},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(cutRefusal(connector), failure)
}

// TestAToolNamedOnlyInRequireApprovalGetsTheSameAnswerUnderAScopeSubset: require_approval grants nothing,
// so the subset does not check it. The save answers as for an entry that matches no tool.
func (s *ConfigsSuite) TestAToolNamedOnlyInRequireApprovalGetsTheSameAnswerUnderAScopeSubset() {
	connector := s.narrowableConnector()
	s.askFor(connector, "chat:write")
	binding := sessionGranting(connector, "crm", "echo")
	binding["require_approval"] = []string{"fail"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`validation failed: the require_approval entry "fail" of the connector binding "crm" matches no tool of the binding (body)`, failure)
}

// TestAScopeSubsetThatCannotBeReadFailsTheSave: a save that cannot tell whether the subset cuts a
// tool stores nothing.
func (s *ConfigsSuite) TestAScopeSubsetThatCannotBeReadFailsTheSave() {
	connector := s.narrowableConnector()
	s.failQueries(subsetTable)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{sessionGranting(connector, "crm", "fail")}})

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), subsetTable)
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs", nil, &listed))
	s.Empty(listed, "nothing was stored")
}

// TestABindingThatNamesNoToolsIsSavedWhenTheScopeSubsetCannotBeRead is the control: only tools
// granted by name can be cut, so such a binding never reads the subset, as before.
func (s *ConfigsSuite) TestABindingThatNamesNoToolsIsSavedWhenTheScopeSubsetCannotBeRead() {
	connector := s.narrowableConnector()
	s.failQueries(subsetTable)

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionBinding("every", connector)}})

	s.Equal(&[]string{"*"}, value(s.read(created.Id).Connectors)[0].ToolPatterns)
}
