package api

import (
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/suite"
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
