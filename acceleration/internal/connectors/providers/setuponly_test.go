package providers_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// SetupOnlySuite checks the built-ins whose latest revision only changed the setup text.
type SetupOnlySuite struct {
	suite.Suite
}

func TestSetupOnlySuite(t *testing.T) {
	suite.Run(t, new(SetupOnlySuite))
}

// Each of these files is its previous revision (internal/store/testdata) with only the setup
// text and the revision changed, so a connection on the previous revision still reads as current.
// A change to a scope, a tool rule or an authorize parameter in one of them fails this test.
func (s *SetupOnlySuite) TestGoogleCalendarDriveAndBigQueryChangeOnlyTheirSetupText() {
	for _, c := range []struct {
		id       string
		previous int
	}{
		{"google_calendar", 4},
		{"google_drive", 7},
		{"bigquery", 5},
	} {
		s.Run(c.id, func() {
			raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", fmt.Sprintf("%s-revision-%d.yaml", c.id, c.previous)))
			s.Require().NoError(err)
			previous, err := core.ParseManifest(raw)
			s.Require().NoError(err)
			s.Require().Equal(c.previous, previous.Revision)
			file, err := fs.ReadFile(providers.FS, c.id+".yaml")
			s.Require().NoError(err)
			latest, err := core.ParseManifest(file)
			s.Require().NoError(err)
			s.Require().Equal(c.previous+1, latest.Revision)
			s.NotEqual(previous.Setup, latest.Setup)

			s.True(previous.ReadsAsConnection(latest))
			latest.Revision, latest.Setup = previous.Revision, previous.Setup
			s.Equal(previous, latest)
		})
	}
}
