package api

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// ToolOutsideSubsetSuite is the refusal of a validate that names a tool the app's scopes leave
// out (toolOutsideSubset).
type ToolOutsideSubsetSuite struct {
	suite.Suite
}

func TestToolOutsideSubsetSuite(t *testing.T) {
	suite.Run(t, new(ToolOutsideSubsetSuite))
}

// A connector whose tools come only from an http source has no needs_scopes to check, so a
// named tool is never refused for the subset.
func (s *ToolOutsideSubsetSuite) TestAConnectorWithoutAnMCPSourceRefusesNoTool() {
	manifest := core.ResolvedManifest{
		Scopes:      core.ScopePolicy{List: []string{"read", "write"}, Narrowable: true},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP}},
	}

	s.NoError(toolOutsideSubset(manifest, "custom_weather", []string{"read"}, []string{"get_forecast"}))
}

// A validate that names two tools is refused for the second one when only that one is outside
// the subset. A check that stops after the first name would let it through.
func (s *ToolOutsideSubsetSuite) TestAToolOutsideTheSubsetIsRefusedAfterAToolInsideIt() {
	manifest := core.ResolvedManifest{
		Scopes: core.ScopePolicy{List: []string{"chat:write", "channels:read"}, Narrowable: true},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Tools: []core.ToolRule{
			{Name: "echo", NeedsScopes: []string{"chat:write"}},
			{Name: "fail", NeedsScopes: []string{"channels:read"}},
		}}},
	}

	err := toolOutsideSubset(manifest, "slack", []string{"chat:write"}, []string{"echo", "fail"})

	var refused APIError
	s.Require().True(errors.As(err, &refused), "got %v", err)
	s.Equal(codeScopeSubsetOutdated, refused.Code)
	s.Contains(refused.Message, `"fail"`)
}

// StepUpToolsSuite is the tools a validate checks although the provider did not list them
// (stepUpTools).
type StepUpToolsSuite struct {
	suite.Suite
}

func TestStepUpToolsSuite(t *testing.T) {
	suite.Run(t, new(StepUpToolsSuite))
}

// A connector whose tools come only from an http source declares no tool for a consent to bring.
func (s *StepUpToolsSuite) TestAConnectorWithoutAnMCPSourceHasNone() {
	manifest := core.ResolvedManifest{
		Scopes:      core.ScopePolicy{List: []string{"read", "write"}, Narrowable: true},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP}},
	}

	s.Empty(stepUpTools(manifest, []string{"read"}, nil))
}

// A grant of drive already covers drive.file, so create_file is no hidden tool that a consent could
// bring. Naming it is refused as a tool the connection does not offer.
func (s *StepUpToolsSuite) TestAToolWhoseScopeACoveringGrantMeetsIsNotATool() {
	manifest := core.ResolvedManifest{
		Scopes: core.ScopePolicy{List: []string{"drive", "drive.file"},
			CoveredBy: map[string][]string{"drive.file": {"drive"}}},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Tools: []core.ToolRule{
			{Name: "create_file", NeedsScopes: []string{"drive.file"}},
		}}},
	}

	_, err := missingScopes(nil, []string{"create_file"}, []string{"drive"}, manifest, nil)

	s.EqualError(err, `the connection has no tool with the name "create_file"`)
}
