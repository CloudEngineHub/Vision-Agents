package session

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
)

type ConnectorLoginToolsSuite struct {
	suite.Suite
}

func TestConnectorLoginToolsSuite(t *testing.T) {
	suite.Run(t, new(ConnectorLoginToolsSuite))
}

func (s *ConnectorLoginToolsSuite) TestIsConnectorLoginToolMatchesEveryLoginTool() {
	const alias = "crm"
	for _, tool := range loginTools(alias) {
		verb, ok := strings.CutPrefix(tool.Name, alias+mcp.Separator)
		s.Require().True(ok, tool.Name)
		s.True(IsConnectorLoginTool(verb), verb)
	}
	s.False(IsConnectorLoginTool("get_ticket"))
	s.False(IsConnectorLoginTool(alias + mcp.Separator + loginListTools))
}
