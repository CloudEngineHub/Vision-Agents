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
	fifteen := s.stored(15)
	s.True(fifteen.RevokeOnDelete)
	s.Equal(core.RevokeTokenAccess, fifteen.RevokeToken)
	broken := fifteen.Broken()
	for _, revision := range []int{10, 11, 12, 13, 14} {
		old := s.stored(revision)
		s.False(old.RevokeOnDelete, revision)
		s.Empty(old.RevokeToken, revision)
		s.False(old.ReadsAsConnection(fifteen), revision)
		s.NotContains(broken, revision)
	}

	without := fifteen
	without.Revision, without.RevokeOnDelete, without.RevokeToken = 14, false, ""
	s.Equal(s.stored(14), without)
}

// Revision 16 only gives needs_scopes to the ten tools that Slack's scope table has a row for, so
// connections on 10 to 15 show as outdated and none is marked broken. Defects caught: a change a
// connection reads slipped into 16 beside the tools, or a revision marked broken.
func (s *SlackSuite) TestRevision16OnlyAddsTheScopesOfTenToolsToRevision15() {
	sixteen := s.stored(16)
	broken := sixteen.Broken()
	for _, revision := range []int{10, 11, 12, 13, 14, 15} {
		s.False(s.stored(revision).ReadsAsConnection(sixteen), revision)
		s.NotContains(broken, revision)
	}
	added := []string{"slack_add_list_comment", "slack_add_list_record", "slack_add_reaction", "slack_create_conversation",
		"slack_create_list", "slack_read_list_comments", "slack_schedule_message", "slack_update_list",
		"slack_update_list_comment", "slack_update_list_record"}

	without := sixteen
	without.Revision = 15
	without.ToolSources = slices.Clone(without.ToolSources)
	without.ToolSources[0].Tools = slices.DeleteFunc(slices.Clone(without.ToolSources[0].Tools), func(tool core.ToolRule) bool {
		return slices.Contains(added, tool.Name)
	})
	s.Equal(s.stored(15), without)
}

// Revision 17 only masks the signed-in user's id, which a session and a validate read from the
// latest revision, so a connection on 16 stays current. Defects caught: another change slipped
// into 17, the mask left out, or a revision marked broken.
func (s *SlackSuite) TestRevision17OnlyMasksTheUsersIDAndKeepsRevision16Current() {
	seventeen := s.stored(17)
	s.Equal([]string{"user_id"}, seventeen.ToolSources[0].MaskedCaptures)
	s.True(s.stored(16).ReadsAsConnection(seventeen))
	s.NotContains(seventeen.Broken(), 16)

	without := seventeen
	without.Revision = 16
	without.ToolSources = slices.Clone(without.ToolSources)
	without.ToolSources[0].MaskedCaptures = nil
	s.Equal(s.stored(16), without)
}

// Revision 18 only says where the Request URL comes from now that a new record's URL does not end
// with the app ID. Only the catalog shows that text, so a connection on 17 stays current.
// Defects caught: another change slipped into 18, the old sentence kept, or a revision marked broken.
func (s *SlackSuite) TestRevision18OnlyRewordsTheAppIDDescriptionAndKeepsRevision17Current() {
	s.Require().Equal(18, s.manifest.Revision)
	seventeen := s.stored(17)
	s.True(seventeen.ReadsAsConnection(s.manifest))
	s.NotContains(s.manifest.Broken(), 17)
	s.Contains(s.manifest.ProviderApp.IDDescription, "set the Request URL to the Events URL shown here once the ID is saved")
	s.NotContains(s.manifest.ProviderApp.IDDescription, "ends with")

	without := s.manifest
	without.Revision = 17
	without.ProviderApp = seventeen.ProviderApp
	s.Equal(seventeen, without)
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

// slackServerTools are the tools Slack's MCP server listed in a live tools/list on 2026-12-11, in
// name order.
var slackServerTools = []string{
	"slack_add_list_comment", "slack_add_list_record", "slack_add_reaction", "slack_complete_file_upload",
	"slack_create_canvas", "slack_create_conversation", "slack_create_list", "slack_get_file_upload_url",
	"slack_list_channel_members", "slack_list_user_channels", "slack_read_canvas", "slack_read_channel",
	"slack_read_file", "slack_read_list", "slack_read_list_comments", "slack_read_thread",
	"slack_read_user_profile", "slack_schedule_message", "slack_search_channels", "slack_search_emojis",
	"slack_search_public", "slack_search_public_and_private", "slack_search_users", "slack_send_message",
	"slack_send_message_draft", "slack_update_canvas", "slack_update_list", "slack_update_list_comment",
	"slack_update_list_record",
}

// An app that asks for chat:write alone is offered the send, schedule and draft tools, since
// Slack's table gives the draft tool no scopes. This holds even on a connection whose grant holds
// every scope, as one on Stream's shared Slack app can.
func (s *SlackSuite) TestASubsetOfChatWriteKeepsTheSendScheduleAndDraftTools() {
	want := []string{"slack_schedule_message", "slack_send_message", "slack_send_message_draft"}
	s.Equal(want, s.offered([]string{"chat:write"}, s.manifest.Scopes.List))
	s.Equal(want, s.offered([]string{"chat:write"}, nil))
}

// A subset of chat:write, users:read and users:read.email keeps the send, schedule, draft and
// profile tools. It cuts the reaction tool until the subset holds reactions:write.
func (s *SlackSuite) TestASubsetWithoutReactionsWriteCutsTheReactionTool() {
	subset := []string{"chat:write", "users:read", "users:read.email"}
	s.Equal([]string{"slack_read_user_profile", "slack_schedule_message", "slack_send_message", "slack_send_message_draft"},
		s.offered(subset, nil))

	s.Equal([]string{"slack_add_reaction", "slack_read_user_profile", "slack_schedule_message", "slack_send_message",
		"slack_send_message_draft"}, s.offered(append(subset, "reactions:write"), s.manifest.Scopes.List))
}

// A subset of reactions:write alone keeps the reaction tool: it needs no other scope.
func (s *SlackSuite) TestASubsetOfReactionsWriteAloneKeepsTheReactionTool() {
	s.Equal([]string{"slack_add_reaction", "slack_send_message_draft"}, s.offered([]string{"reactions:write"}, nil))
}

// The profile tool needs both users:read and users:read.email, so users:read alone cuts it.
func (s *SlackSuite) TestASubsetOfUsersReadAloneCutsTheProfileTool() {
	s.Equal([]string{"slack_send_message_draft"}, s.offered([]string{"users:read"}, nil))
}

// A grant that lacks reactions:write cuts the reaction tool even when the app's subset asks for it.
func (s *SlackSuite) TestAGrantWithoutReactionsWriteCutsTheReactionTool() {
	subset := []string{"chat:write", "reactions:write"}
	s.Equal([]string{"slack_schedule_message", "slack_send_message", "slack_send_message_draft"},
		s.offered(subset, []string{"chat:write"}))
	s.Equal([]string{"slack_add_reaction", "slack_schedule_message", "slack_send_message", "slack_send_message_draft"},
		s.offered(subset, subset))
}

// Every list tool needs both lists:read and lists:write, so either scope alone cuts them all.
func (s *SlackSuite) TestASubsetWithOneOfTheListsScopesCutsEveryListTool() {
	s.Equal([]string{"slack_send_message_draft"}, s.offered([]string{"lists:read"}, nil))
	s.Equal([]string{"slack_send_message_draft"}, s.offered([]string{"lists:write"}, nil))

	s.Equal([]string{"slack_add_list_comment", "slack_add_list_record", "slack_create_list", "slack_read_list",
		"slack_read_list_comments", "slack_send_message_draft", "slack_update_list", "slack_update_list_comment",
		"slack_update_list_record"}, s.offered([]string{"lists:read", "lists:write"}, nil))
}

// Creating a conversation needs a write scope for each kind of conversation, so a subset that
// lacks any one of them cuts the tool.
func (s *SlackSuite) TestASubsetWithoutOneKindOfConversationCutsTheCreateConversationTool() {
	every := []string{"channels:write", "groups:write", "im:write", "mpim:write"}
	for _, missing := range every {
		subset := slices.DeleteFunc(slices.Clone(every), func(scope string) bool { return scope == missing })
		s.Equal([]string{"slack_send_message_draft"}, s.offered(subset, nil), missing)
	}

	s.Equal([]string{"slack_create_conversation", "slack_send_message_draft"}, s.offered(every, nil))
}

// Slack's table has no row for drafts, so even a subset of no scopes keeps the draft tool.
func (s *SlackSuite) TestASubsetNeverCutsTheDraftTool() {
	s.Equal([]string{"slack_send_message_draft"}, s.offered([]string{}, nil))
}

// An app that asks for no subset keeps every tool the server lists, whatever the connection was
// granted.
func (s *SlackSuite) TestWithoutASubsetAGrantOfChatWriteKeepsEveryTool() {
	s.Equal(slackServerTools, s.offered(nil, []string{"chat:write"}))
}

// offered is the tools of slackServerTools that a connection is offered when the app asks for
// subset and the connection holds granted.
func (s *SlackSuite) offered(subset, granted []string) []string {
	source := s.manifest.ToolSources[0]
	scopes := s.manifest.Scopes.Offered(subset, granted)
	var kept []string
	for _, tool := range slackServerTools {
		if len(source.UnaskedScopes(scopes, tool)) == 0 {
			kept = append(kept, tool)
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
