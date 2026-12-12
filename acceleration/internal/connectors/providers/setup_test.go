package providers_test

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// SetupStepsSuite reads the setup steps of the connectors whose client the app creates by hand
// at the provider. A dashboard shows them before the first consent.
type SetupStepsSuite struct {
	suite.Suite
}

func TestSetupStepsSuite(t *testing.T) {
	suite.Run(t, new(SetupStepsSuite))
}

// A person who reads only the steps must learn where the provider's client goes. Defects caught:
// a step list that leaves out the redirect URI, or the PUT that stores the client.
func (s *SetupStepsSuite) TestTheStepsOfGongAndLinearAppTellWhereTheClientGoes() {
	for id, page := range map[string]string{
		"gong":       "https://help.gong.io/docs/create-an-integration-to-connect-to-the-mcp-server",
		"linear_app": "https://linear.app/settings/api/applications/new",
	} {
		manifest := builtInManifest(s.T(), id)

		s.Equal(page, manifest.Setup.URL, id)
		var text string
		for _, step := range manifest.Setup.Steps {
			text += step.Description + "\n"
		}
		s.Contains(text, "redirect URI shown on this page", id)
		s.Contains(text, "PUT /v1/agents/connectors/"+id+"/oauth-client", id)
	}
}
