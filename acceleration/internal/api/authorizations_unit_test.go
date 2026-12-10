package api

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
)

// MissingOAuthClientSuite covers missingOAuthClient, the answer to a consent that finds no
// OAuth client to start with.
type MissingOAuthClientSuite struct {
	suite.Suite
}

func TestMissingOAuthClientSuite(t *testing.T) {
	suite.Run(t, new(MissingOAuthClientSuite))
}

// A slack consent with no client tells the app to put its own Slack app with its signing
// secret, since that app's events reach the router only on the app's own route.
func (s *MissingOAuthClientSuite) TestASlackConsentWithoutAClientAsksForTheAppsSigningSecret() {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	resolved, err := manifest.Resolve(oauth2code.Name, nil, nil)
	s.Require().NoError(err)

	failure, ok := missingOAuthClient(`the connector with ID "slack" has no OAuth client`, resolved, "slack",
		"https://router.example/callback", false)

	s.Require().True(ok)
	s.Equal(`the connector with ID "slack" has no OAuth client: set your own OAuth client with `+
		"PUT /v1/agents/connectors/slack/oauth-client (client_id, client_secret, provider_app_id, signing_secret), "+
		`and add the redirect URI "https://router.example/callback" to the client`, failure.Message)
}
