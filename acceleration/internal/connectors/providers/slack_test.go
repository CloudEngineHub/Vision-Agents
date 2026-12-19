package providers_test

import (
	"encoding/json"
	"fmt"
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
	eight := s.stored(8)

	s.True(seven.ReadsAsConnection(eight))
	s.Equal([]core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}, eight.Client.Registration)
}

// Revision 9 added scopes.narrowable and the tools' needs_scopes to revision 8, whose stored
// copy is internal/store/testdata/slack-revision-8.json. Revision 10 only drops the operator
// from client.registration.
func (s *SlackSuite) TestRevision10OnlyDropsTheOperatorFromRevision9() {
	ten := s.stored(10)
	s.Equal([]core.ClientRegistrationMethod{core.ClientCustomer}, ten.Client.Registration)
	s.True(ten.Scopes.Narrowable)
	s.NotEmpty(ten.ToolSources[0].Tools)

	without := ten
	without.Revision, without.Scopes.Narrowable = 8, false
	without.Client.Registration = []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}
	without.ToolSources = slices.Clone(without.ToolSources)
	without.ToolSources[0].Tools = nil

	s.Equal(s.stored(8), without)
}

// Revision 11 only adds the text a dashboard shows for the app's own Slack app, so a connection
// on revision 10 stays current. Defects caught: a change a connection reads slipped into 11, or
// a label or a step the dashboard needs left out.
func (s *SlackSuite) TestRevision11OnlyAddsTheProviderAppTextToRevision10() {
	ten, eleven := s.stored(10), s.stored(11)
	s.Equal("Slack App ID", eleven.ProviderApp.IDLabel)
	s.Equal("Slack Signing Secret", eleven.ProviderApp.SecretLabel)
	for _, step := range []string{"Basic Information", "App ID", "Event Subscriptions", "Request URL", "app_uninstalled", "tokens_revoked"} {
		s.Contains(eleven.ProviderApp.IDDescription, step)
	}
	s.Contains(eleven.ProviderApp.SecretDescription, "Basic Information")
	s.Contains(eleven.ProviderApp.SecretDescription, "Signing Secret")
	s.True(eleven.ReadsProviderAppEvents())
	s.True(ten.ReadsAsConnection(eleven))

	without := eleven
	without.Revision, without.ProviderApp = 10, core.ProviderAppText{}
	s.Equal(ten, without)
}

// Revision 12 only adds owners to revision 11, so connections on 10 and 11 stay current and the
// provider app's text stays. Defects caught: a change a connection reads, or the text dropped.
func (s *SlackSuite) TestRevision12OnlyAddsOwnersToRevision11() {
	ten, eleven, twelve := s.stored(10), s.stored(11), s.stored(12)
	s.Equal([]string{core.OwnerUser}, twelve.Owners)
	s.True(ten.ReadsAsConnection(twelve))
	s.True(eleven.ReadsAsConnection(twelve))

	without := twelve
	without.Revision, without.Owners = 11, nil
	s.Equal(eleven, without)
}

// Revision 13 only marks slack sensitive and rewords its description, so connections on 10 to 12
// stay current. Defects caught: a change a connection reads, or the mark left off.
func (s *SlackSuite) TestRevision13OnlyMarksRevision12Sensitive() {
	thirteen := s.stored(13)
	s.True(thirteen.Sensitive)
	for _, revision := range []int{10, 11, 12} {
		old := s.stored(revision)
		s.False(old.Sensitive, revision)
		s.True(old.ReadsAsConnection(thirteen), revision)
	}

	without := thirteen
	without.Revision, without.Sensitive = 12, false
	s.Equal("Search the workspace, read messages, send them with a person's approval, and look people up.",
		without.Description)
	without.Description = s.stored(12).Description
	s.Equal(s.stored(12), without)
}

// streamsSlackAppReason is why revision 14 marks revisions 5 to 7 broken.
const streamsSlackAppReason = "logged in through Stream's own Slack app, which installs only in Stream's Slack workspace"

// Revision 14 only marks 5 to 7 broken, the revisions that took only Stream's own Slack app, so
// connections on 10 to 13 stay current. Defects caught: a revision missed, or one from 8 on marked,
// the reason of 1 to 4 changed, or a change a connection reads slipped into 14.
func (s *SlackSuite) TestRevision14OnlyMarksRevisions5To7Broken() {
	fourteen := s.stored(14)
	authedUser := "user_id read from $.authed_user.id; live Slack sends top-level user_id"
	s.Equal(map[int]string{1: authedUser, 2: authedUser, 3: authedUser, 4: authedUser,
		5: streamsSlackAppReason, 6: streamsSlackAppReason, 7: streamsSlackAppReason}, fourteen.Broken())
	for _, revision := range []int{10, 11, 12, 13} {
		s.True(s.stored(revision).ReadsAsConnection(fourteen), revision)
	}

	without := fourteen
	without.Revision, without.BrokenRevisions = 13, without.BrokenRevisions[:1]
	s.Equal(s.stored(13), without)
}

// Revision 15 only enables revoke_on_delete and sets revoke_token to access, while leaving
// revisions 10 to 14 unmarked in broken_revisions.
func (s *SlackSuite) TestRevision15OnlyEnablesRevokeOnDeleteWithAccessToken() {
	s.Require().Equal(15, s.manifest.Revision)
	s.True(s.manifest.RevokeOnDelete)
	s.Equal(core.RevokeTokenAccess, s.manifest.RevokeToken)
	broken := s.manifest.Broken()
	for _, revision := range []int{10, 11, 12, 13, 14} {
		old := s.stored(revision)
		s.False(old.RevokeOnDelete, revision)
		s.Empty(old.RevokeToken, revision)
		s.False(old.ReadsAsConnection(s.manifest), revision)
		s.NotContains(broken, revision)
	}

	without := s.manifest
	without.Revision, without.RevokeOnDelete, without.RevokeToken = 14, false, ""
	s.Equal(s.stored(14), without)
}

// A connection on revision 8 reads its tools without needs_scopes, so it keeps every tool.
// The latest revision's tools differ, so the connection shows as outdated.
func (s *SlackSuite) TestARevision8ConnectionIsOutdatedOnTheLatestRevision() {
	eight := s.stored(8)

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

// stored is slack.yaml at revision, read from its stored copy in internal/store/testdata.
func (s *SlackSuite) stored(revision int) core.Manifest {
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", fmt.Sprintf("slack-revision-%d.json", revision)))
	s.Require().NoError(err)
	var manifest core.Manifest
	s.Require().NoError(json.Unmarshal(raw, &manifest))
	s.Require().Equal(revision, manifest.Revision)
	return manifest
}
