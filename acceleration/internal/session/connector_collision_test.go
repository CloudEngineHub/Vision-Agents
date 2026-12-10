package session

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
)

// ConnectorCollisionSuite holds which tool-name clashes are the agent config's to fix: those the
// API hides from a device, since the name is a connector tool the device never sent.
type ConnectorCollisionSuite struct{ suite.Suite }

func TestConnectorCollisionSuite(t *testing.T) { suite.Run(t, new(ConnectorCollisionSuite)) }

func (s *ConnectorCollisionSuite) TestAClashWithAToolTheCallerDidNotSendIsTheConfigs() {
	connectors := []harness.Tool{{Name: "crm__lookup"}}
	others := []harness.Tool{{Name: "find_department"}, {Name: "crm__lookup"}}

	err := connectorCollision(connectors, others, []harness.Tool{{Name: "find_department"}})

	s.ErrorIs(err, ErrConnectorSetup)
	s.ErrorIs(err, ErrInvalid)
	s.EqualError(err, `the session has two tools with the name "crm__lookup", and one of them is from a connector`)
}

func (s *ConnectorCollisionSuite) TestAClashWithTheCallersOwnToolIsTheCallers() {
	connectors := []harness.Tool{{Name: "crm__lookup"}}
	own := []harness.Tool{{Name: "crm__lookup"}}

	err := connectorCollision(connectors, own, own)

	s.NotErrorIs(err, ErrConnectorSetup)
	s.ErrorIs(err, ErrInvalid)
	s.EqualError(err, `the session has two tools with the name "crm__lookup", and one of them is from a connector`)
}
