package api

import (
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/suite"
	"gopkg.in/yaml.v3"
)

// ToolChangeSchemasSuite pins the description of each type that a validate uses to show what
// changed in a tool or in the server instructions.
type ToolChangeSchemasSuite struct {
	suite.Suite
}

func TestToolChangeSchemasSuite(t *testing.T) {
	suite.Run(t, new(ToolChangeSchemasSuite))
}

// description is the description of the named type in the rendered spec.
func (s *ToolChangeSchemasSuite) description(name string) string {
	schema := (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Components.Schemas.Map()[name]
	s.Require().NotNil(schema, name)
	return schema.Description
}

func (s *ToolChangeSchemasSuite) TestAToolChangeHasADescription() {
	s.Equal("A tool that the provider changed: the version that is pinned and the version that the provider lists now.",
		s.description("ConnectionToolChange"))
}

func (s *ToolChangeSchemasSuite) TestAToolVersionHasADescription() {
	s.Equal("One version of a tool: its description, its input schema and the digest of its definition.",
		s.description("ConnectionToolVersion"))
}

func (s *ToolChangeSchemasSuite) TestAnInstructionsChangeHasADescription() {
	s.Equal("The instructions of an MCP server after the server changed them: the version that is pinned and the version that the server sends now.",
		s.description("ConnectionInstructionsChange"))
}

func (s *ToolChangeSchemasSuite) TestAnInstructionsVersionHasADescription() {
	s.Equal("One version of the instructions of an MCP server: its text and its digest.",
		s.description("ConnectionInstructionsVersion"))
}

// An audit row that an earlier release wrote has no taken text, so the field says it can be absent.
func (s *ToolChangeSchemasSuite) TestTheTakenTextOfAnEarlierReleaseIsAbsent() {
	properties := (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Components.Schemas.Map()["ApprovedConnectionTool"].Properties

	s.Contains(properties["taken"].Description,
		"It is absent in a row that an earlier release of the router wrote without this text.")
}

// The validate takes an edit only for a custom connector with the setting on. It takes a tool whose
// digest an agent config sets, and a session does not use that tool.
func (s *ToolChangeSchemasSuite) TestTheValidateSaysWhichEditsItTakes() {
	rendered, err := Spec()
	s.Require().NoError(err)
	var spec struct {
		Paths map[string]map[string]struct {
			Description string `yaml:"description"`
		} `yaml:"paths"`
	}
	s.Require().NoError(yaml.Unmarshal(rendered, &spec))

	description := spec.Paths["/v1/agents/connections/{id}/validate"]["post"].Description

	s.Contains(description, "If the connection is of a custom connector and its take_tool_edits is true, the validate pins the changed "+
		"tools and instructions at the version listed now.")
	s.Contains(description, "With take_tool_edits on, the validate takes each changed tool it can.")
	s.NotContains(description, "It answers needs_reapproval for each tool that still differs from the listed version.")
	s.Contains(description, "A validate takes a changed tool that the connection pinned even when an agent config sets its schema_digest. "+
		"A session does not use a tool whose schema_digest an agent config sets until the config is saved with the new digest.")
}

// Each text about a digest that an agent config sets says what a validate does and what a session does.
func (s *ToolChangeSchemasSuite) TestTheTextsAboutAConfigDigestSayWhatAValidateAndASessionDo() {
	rendered, err := Spec()
	s.Require().NoError(err)
	var spec struct {
		Paths map[string]map[string]struct {
			Description string `yaml:"description"`
		} `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Description string `yaml:"description"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	s.Require().NoError(yaml.Unmarshal(rendered, &spec))
	const clause = "A validate takes a changed tool that the connection pinned even if an agent config sets its schema_digest, " +
		"but a session does not use that tool until you save the config with the new digest."

	s.Contains(spec.Components.Schemas["Connection"].Properties["take_tool_edits"].Description, clause)
	s.Contains(spec.Components.Schemas["ConnectionTakeToolEditsRequest"].Properties["take_tool_edits"].Description, clause)
	s.Contains(spec.Paths["/v1/agents/connections/{id}/take-tool-edits"]["put"].Description, clause)
	s.Contains(spec.Paths["/v1/agents/connections/{id}/tools/approve"]["post"].Description,
		"Neither Stream's approval nor take_tool_edits makes a session use a tool whose schema_digest an agent config grants.")
	s.NotContains(string(rendered), "is not taken")
}

// The router always sends take_tool_edits, but an older router does not: a client generated from
// the spec must read a missing field as false, so the field is not in the required list.
func (s *ToolChangeSchemasSuite) TestTheTakeToolEditsOfAConnectionIsNotRequired() {
	rendered, err := Spec()
	s.Require().NoError(err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	s.Require().NoError(yaml.Unmarshal(rendered, &spec))

	connection := spec.Components.Schemas["Connection"]

	s.Contains(connection.Properties, "take_tool_edits")
	s.NotContains(connection.Required, "take_tool_edits")
	s.Contains(connection.Required, "id", "the other fields of a connection stay required")
	s.Contains(spec.Components.Schemas["ConnectionTakeToolEditsRequest"].Required, "take_tool_edits")
}

// A take that another request moves twice leaves the tool changed, so the status says so.
func (s *ToolChangeSchemasSuite) TestTheValidationStatusSaysATakeThatLosesTwiceNeedsReapproval() {
	rendered, err := Spec()
	s.Require().NoError(err)
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Description string `yaml:"description"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	s.Require().NoError(yaml.Unmarshal(rendered, &spec))

	status := spec.Components.Schemas["ConnectionValidationStatus"].Description
	s.Contains(status, "With take_tool_edits on, the validate takes each changed tool it can.")
	s.NotContains(status, "It answers needs_reapproval for each tool that still differs from the listed version.")
}
