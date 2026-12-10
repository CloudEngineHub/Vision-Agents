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

	failure, ok := missingOAuthClient(oauth2code.ErrNoClient, resolved, "slack", "https://router.example/callback", false)

	s.Require().True(ok)
	s.Equal("the provider's consent could not be started: "+oauth2code.ErrNoClient.Error()+"; "+
		"put the app's own OAuth client with PUT /v1/agents/connectors/slack/oauth-client, giving its client_id and "+
		"client_secret, and the app's provider_app_id and signing_secret, which its events are verified with; "+
		"the client must list the redirect URI https://router.example/callback", failure.Message)
}
