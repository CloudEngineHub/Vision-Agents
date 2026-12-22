package api

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// SubsetCutGrantSuite checks which tools a config save refuses when the app asks a narrowable
// connector for a subset of its scopes (subsetCutGrant).
type SubsetCutGrantSuite struct {
	suite.Suite
	manifest core.Manifest
}

func TestSubsetCutGrantSuite(t *testing.T) {
	suite.Run(t, new(SubsetCutGrantSuite))
}

// SetupTest builds a narrowable manifest. upload needs files:read, and files:write covers it.
func (s *SubsetCutGrantSuite) SetupTest() {
	s.manifest = core.Manifest{
		Scopes: core.ScopePolicy{
			List:       []string{"chat:write", "channels:read", "groups:read", "files:read", "files:write"},
			CoveredBy:  map[string][]string{"files:read": {"files:write"}},
			Narrowable: true,
		},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Tools: []core.ToolRule{
			{Name: "echo", NeedsScopes: []string{"chat:write"}},
			{Name: "fail", NeedsScopes: []string{"channels:read"}},
			{Name: "wide", NeedsScopes: []string{"groups:read", "channels:read"}},
			{Name: "upload", NeedsScopes: []string{"files:read"}},
		}}},
	}
}

// granting is a binding named crm to custom_crm that grants tools by name.
func granting(tools ...string) AgentConnectorBinding {
	binding := AgentConnectorBinding{Name: "crm", ConnectorId: "custom_crm"}
	for _, tool := range tools {
		binding.Tools = append(binding.Tools, ConnectorToolGrant{Name: tool})
	}
	return binding
}

func (s *SubsetCutGrantSuite) TestWithNoSubsetNoToolIsCut() {
	refusal, ok := subsetCutGrant(0, granting("echo", "fail", "wide", "upload"), s.manifest, nil)

	s.True(ok, refusal.Message)
}

func (s *SubsetCutGrantSuite) TestAToolWhoseScopesTheSubsetHoldsIsKept() {
	refusal, ok := subsetCutGrant(0, granting("echo"), s.manifest, []string{"chat:write"})

	s.True(ok, refusal.Message)
}

// TestEveryToolTheSubsetCutsIsNamedWithTheScopesItLacks: wide and fail both need channels:read.
// The refusal sorts the scopes and names channels:read once.
func (s *SubsetCutGrantSuite) TestEveryToolTheSubsetCutsIsNamedWithTheScopesItLacks() {
	refusal, ok := subsetCutGrant(2, granting("fail", "echo", "wide"), s.manifest, []string{"chat:write"})

	s.Require().False(ok)
	message := `the connector binding "crm" grants tools that need scopes the app does not ask for at the connector "custom_crm": ` +
		`remove "fail", "wide" from tools, or add "channels:read", "groups:read" with PUT /v1/agents/connectors/custom_crm/scopes`
	s.Equal(ErrorTypeInvalidRequest, refusal.Type)
	s.Equal("invalid_request", refusal.Code)
	s.Equal(message, refusal.Message)
	s.Equal(map[string]string{"connectors.2.tools": message}, refusal.ExceptionFields())
}

func (s *SubsetCutGrantSuite) TestTheScopesOfEveryCutToolAreNamed() {
	refusal, ok := subsetCutGrant(0, granting("fail", "echo"), s.manifest, []string{"groups:read"})

	s.False(ok)
	s.Contains(refusal.Message, `remove "fail", "echo" from tools, or add "channels:read", "chat:write" with`)
}

func (s *SubsetCutGrantSuite) TestAToolTheManifestDoesNotNameIsKept() {
	refusal, ok := subsetCutGrant(0, granting("open"), s.manifest, []string{"chat:write"})

	s.True(ok, refusal.Message)
}

// TestAToolTheSubsetMeetsOnlyThroughCoveredByIsKept: upload needs files:read, and the subset holds files:write,
// which covered_by lists for files:read.
func (s *SubsetCutGrantSuite) TestAToolTheSubsetMeetsOnlyThroughCoveredByIsKept() {
	refusal, ok := subsetCutGrant(0, granting("upload"), s.manifest, []string{"files:write"})

	s.True(ok, refusal.Message)
}

func (s *SubsetCutGrantSuite) TestWithoutCoveredByTheSameSubsetCutsTheTool() {
	s.manifest.Scopes.CoveredBy = nil

	refusal, ok := subsetCutGrant(0, granting("upload"), s.manifest, []string{"files:write"})

	s.False(ok)
	s.Contains(refusal.Message, `remove "upload" from tools, or add "files:read" with`)
}

func (s *SubsetCutGrantSuite) TestASubsetCutsNothingOnAManifestThatIsNotNarrowable() {
	s.manifest.Scopes.Narrowable = false

	refusal, ok := subsetCutGrant(0, granting("fail"), s.manifest, []string{"chat:write"})

	s.True(ok, refusal.Message)
}

// TestOnlyTheMCPSourceCuts: a session lists a connector's tools through its mcp source, so a rule on
// another kind of source cuts nothing.
func (s *SubsetCutGrantSuite) TestOnlyTheMCPSourceCuts() {
	s.manifest.ToolSources[0].Kind = "rest"

	refusal, ok := subsetCutGrant(0, granting("fail"), s.manifest, []string{"chat:write"})

	s.True(ok, refusal.Message)
}
