package typesafe

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type TypeSafeSuite struct {
	suite.Suite
}

func TestTypeSafeSuite(t *testing.T) {
	suite.Run(t, new(TypeSafeSuite))
}

func (s *TypeSafeSuite) TestEndpointUsesTheUSRegionalHost() {
	s.Equal("https://api.us.typesafe.ai", Endpoint.BaseURL)
}
