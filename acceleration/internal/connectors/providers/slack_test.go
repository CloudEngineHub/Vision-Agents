package providers_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
	eight := s.revision8()

	s.True(seven.ReadsAsConnection(eight))
	s.Equal([]core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}, eight.Client.Registration)
}

// Revision 9 added scopes.narrowable and the tools' needs_scopes to revision 8, whose stored
// copy is internal/store/testdata/slack-revision-8.json. Revision 10 only drops the operator
// from client.registration.
func (s *SlackSuite) TestRevision10OnlyDropsTheOperatorFromRevision9() {
	s.Require().Equal(10, s.manifest.Revision)
	s.Equal([]core.ClientRegistrationMethod{core.ClientCustomer}, s.manifest.Client.Registration)
	s.True(s.manifest.Scopes.Narrowable)
	s.NotEmpty(s.manifest.ToolSources[0].Tools)

	without := s.manifest
	without.Revision, without.Scopes.Narrowable = 8, false
	without.Client.Registration = []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}
	without.ToolSources = slices.Clone(without.ToolSources)
	without.ToolSources[0].Tools = nil

	s.Equal(s.revision8(), without)
}

// A connection on revision 8 reads its tools without needs_scopes, so it keeps every tool.
// The latest revision's tools differ, so the connection shows as outdated.
func (s *SlackSuite) TestARevision8ConnectionIsOutdatedOnTheLatestRevision() {
	eight := s.revision8()

	s.False(eight.ReadsAsConnection(s.manifest))
	s.False(eight.Scopes.Narrowable)
	s.Empty(eight.ToolSources[0].Tools)
}

// An app with no subset asks for scopes.list, which holds every scope a tool needs, so no
// tool is left out, as on revision 8. reactions:read and todos:* are not in the list, so no
// tool may need them.
func (s *SlackSuite) TestEveryScopeAToolNeedsIsOneTheFullListAsksFor() {
	source := s.manifest.ToolSources[0]
	for _, tool := range source.Tools {
		s.Empty(source.UnaskedScopes(s.manifest.Scopes, tool.Name), tool.Name)
	}
}

// An app that asks for chat:write alone is offered only the send tool, even on a connection
// whose grant holds every scope, as one on Stream's shared Slack app can.
func (s *SlackSuite) TestASubsetOfChatWriteKeepsOnlyTheSendTool() {
	s.Equal([]string{"slack_send_message"}, s.offered([]string{"chat:write"}, s.manifest.Scopes.List))
	s.Equal([]string{"slack_send_message"}, s.offered([]string{"chat:write"}, nil))
}

// An app that asks for no subset keeps every tool, whatever the connection was granted.
func (s *SlackSuite) TestWithoutASubsetAGrantOfChatWriteKeepsEveryTool() {
	var every []string
	for _, tool := range s.manifest.ToolSources[0].Tools {
		every = append(every, tool.Name)
	}

	s.Equal(every, s.offered(nil, []string{"chat:write"}))
}

// offered is the tools slack.yaml names that a connection is offered when the app asks for
// subset and the connection was granted granted.
func (s *SlackSuite) offered(subset, granted []string) []string {
	source := s.manifest.ToolSources[0]
	scopes := s.manifest.Scopes.Offered(subset, granted)
	var kept []string
	for _, tool := range source.Tools {
		if len(source.UnaskedScopes(scopes, tool.Name)) == 0 {
			kept = append(kept, tool.Name)
		}
	}
	return kept
}

// revision8 is slack.yaml at revision 8, read from its stored copy.
func (s *SlackSuite) revision8() core.Manifest {
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", "slack-revision-8.json"))
	s.Require().NoError(err)
	var eight core.Manifest
	s.Require().NoError(json.Unmarshal(raw, &eight))
	s.Require().Equal(8, eight.Revision)
	return eight
}
