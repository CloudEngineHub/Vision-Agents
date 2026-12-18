package api

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// OwnClientSuite covers usesOwnClient, which a sync reads to warn of a user connection whose
// users cannot sign in until the app puts its own OAuth client.
type OwnClientSuite struct {
	suite.Suite
}

func TestOwnClientSuite(t *testing.T) {
	suite.Run(t, new(OwnClientSuite))
}

// Every built-in is read, so a manifest that drops the operator's client or takes it back
// changes the warning with it. Defect caught: slack warned of nothing while it listed the
// operator, so an app with no Slack app of its own was never told that Connect would ask for one.
func (s *OwnClientSuite) TestOnlyTheBuiltInsWhoseConsentNeedsTheAppsOwnClient() {
	needing := map[string]bool{"bigquery": true, "gmail": true, "google_calendar": true, "google_docs": true,
		"google_drive": true, "hubspot": true, "linear_app": true, "salesforce": true, "slack": true, "slack_bot": true}
	files, err := fs.Glob(providers.FS, "*.yaml")
	s.Require().NoError(err)
	s.Require().NotEmpty(files)

	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file)
		s.Require().NoError(err, file)
		manifest, err := core.ParseManifest(raw)
		s.Require().NoError(err, file)

		s.Equal(needing[manifest.ID], usesOwnClient(manifest), manifest.ID)
	}
}
