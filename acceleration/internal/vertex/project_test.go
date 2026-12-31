package vertex

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type VertexProjectSuite struct {
	suite.Suite
}

func TestVertexProjectSuite(t *testing.T) {
	suite.Run(t, new(VertexProjectSuite))
}

func (s *VertexProjectSuite) TestNewWithProjectUsesExplicitProjectOverAmbientEnv() {
	s.T().Setenv("VERTEX_PROJECT_ID", "ambient-general-project")
	s.T().Setenv("GOOGLE_CLOUD_PROJECT", "ambient-gcp-project")

	ep, err := NewWithProject("https://aiplatform.eu.rep.googleapis.com", "hipaa-eu-project")
	s.Require().NoError(err)
	s.Equal("hipaa-eu-project", ep.ProjectID)
	s.Contains(ep.ChatURL(), "projects/hipaa-eu-project/locations/eu")
}
