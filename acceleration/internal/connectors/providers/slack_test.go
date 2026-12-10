package providers_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// SlackSuite reads the built-in slack manifest beside the revision main shipped before it.
type SlackSuite struct {
	suite.Suite
	manifest core.Manifest
}

func TestSlackSuite(t *testing.T) {
	suite.Run(t, new(SlackSuite))
}

func (s *SlackSuite) SetupSuite() {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	s.manifest, err = core.ParseManifest(raw)
	s.Require().NoError(err)
}

// Revision 8 only adds the customer's own client to revision 7 as main shipped it
// (internal/store/testdata/slack-revision-7.yaml), so a connection pinned to 7 stays current.
func (s *SlackSuite) TestARevision7ConnectionReadsAsRevision8() {
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", "slack-revision-7.yaml"))
	s.Require().NoError(err)
	seven, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Require().Equal(7, seven.Revision)
	s.Require().Equal(8, s.manifest.Revision)

	s.True(seven.ReadsAsConnection(s.manifest))
	s.Equal([]core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}, s.manifest.Client.Registration)
}
