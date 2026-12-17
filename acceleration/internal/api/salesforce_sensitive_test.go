//go:build integration

package api

import "net/http"

// salesforceReads are the tools salesforce.yaml lists in read_only_tools: the six tools of
// Salesforce's SObject Reads server.
var salesforceReads = []string{"find", "getObjectSchema", "getRelatedRecords", "getUserInfo",
	"listRecentSobjectRecords", "soqlQuery"}

// A config that binds salesforce for its read tools alone is saved, whether it grants them by
// name or as tool_patterns with no wildcard.
func (s *ConfigsSuite) TestSalesforceWithOnlyItsReadToolsIsAccepted() {
	byName := s.createConfig(map[string]any{"name": "by-name",
		"connectors": []map[string]any{sessionGranting("salesforce", "crm", salesforceReads...)}})
	patterns := sessionGranting("salesforce", "crm")
	patterns["tool_patterns"] = salesforceReads
	byPattern := s.createConfig(map[string]any{"name": "by-pattern", "connectors": []map[string]any{patterns}})

	s.Len(value(byName.Connectors), 1)
	s.Equal(salesforceReads, *value(byPattern.Connectors)[0].ToolPatterns)
}

// A synced agent.yaml entry with no tools list reaches the router as the pattern "*". The refusal names the
// read tools, and a sync that grants exactly them is stored.
func (s *SyncSuite) TestASyncedSalesforceWithNoToolsListIsRefusedWithTheReadToolsAndGrantingThemIsStored() {
	everything := sessionGranting("salesforce", "crm")
	everything["tool_patterns"] = []string{"*"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "connectors": []map[string]any{everything}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(sendsOut("salesforce", "crm", "*")+grantingOnlyReads("crm", salesforceReads), failure)
	s.Empty(s.configsNamed("assistant"))
	reads := sessionGranting("salesforce", "crm")
	reads["tool_patterns"] = salesforceReads
	synced := s.sync(map[string]any{"name": "assistant", "hash": "v2", "connectors": []map[string]any{reads}})
	s.Equal(salesforceReads, *value(synced.Config.Connectors)[0].ToolPatterns)
}

// Salesforce's tools read an org's CRM records, so a binding that grants a tool that updates a
// record needs it in require_approval. The message names that tool and not the read beside it.
func (s *ConfigsSuite) TestSalesforceGrantingAWriteToolWithoutApprovalIsRefusedAndHeldIsAccepted() {
	crm := sessionGranting("salesforce", "crm", "soqlQuery", "updateSobjectRecord")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{crm}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(sendsOut("salesforce", "crm", "updateSobjectRecord"), failure)
	created := s.createConfig(map[string]any{"name": "assistant",
		"connectors": []map[string]any{approving(crm, "updateSobjectRecord")}})
	s.Equal([]string{"updateSobjectRecord"}, value(created.Connectors)[0].RequireApproval)
}

// A wildcard may match a tool that writes, so it is refused until require_approval holds it.
// The message names the read tools to grant by name instead.
func (s *ConfigsSuite) TestSalesforceGrantedByAWildcardIsRefusedUntilApprovalHoldsIt() {
	every := sessionGranting("salesforce", "crm")
	every["tool_patterns"] = []string{"*"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{every}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(sendsOut("salesforce", "crm", "*")+grantingOnlyReads("crm", salesforceReads), failure)
	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{approving(every, "*")}})
	s.Len(value(created.Connectors), 1)
}
