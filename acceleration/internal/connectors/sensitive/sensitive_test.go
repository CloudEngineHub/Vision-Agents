package sensitive

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type SensitiveSuite struct {
	suite.Suite
	slack core.Manifest
}

func TestSensitiveSuite(t *testing.T) {
	suite.Run(t, new(SensitiveSuite))
}

// SetupTest reads the shipped slack.yaml, which lists the read tools of its MCP server in
// read_only_tools.
func (s *SensitiveSuite) SetupTest() {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	s.slack, err = core.ParseManifest(raw)
	s.Require().NoError(err)
}

func patterns(list ...string) store.ConnectorBinding {
	return store.ConnectorBinding{Name: "chat", ConnectorID: "slack", ToolPatterns: &list}
}

// An agent.yaml synced by the CLI sends its tools: list as tool_patterns, so names of read
// tools arrive as patterns with no wildcard.
func (s *SensitiveSuite) TestPatternsThatNameOnlyReadOnlyToolsSendNothingOut() {
	unheld, sends := bindingSendsOut(patterns("slack_read_channel", "slack_search_public"), s.slack)

	s.False(sends)
	s.Empty(unheld)
}

func (s *SensitiveSuite) TestOfPatternsThatNameToolsOnlyTheWriteToolSendsOut() {
	unheld, sends := bindingSendsOut(patterns("slack_read_channel", "slack_send_message"), s.slack)

	s.True(sends)
	s.Equal([]string{"slack_send_message"}, unheld)
}

// A pattern with no wildcard is held by any require_approval entry that matches its name, a ?
// entry included.
func (s *SensitiveSuite) TestAPatternThatNamesAWriteToolIsHeldByAnEntryThatMatchesTheName() {
	binding := patterns("slack_read_channel", "slack_send_message")
	binding.RequireApproval = []string{"slack_send_messag?"}

	unheld, sends := bindingSendsOut(binding, s.slack)

	s.False(sends)
	s.Empty(unheld)
}

// Control: a pattern with a wildcard is refused, as it was before this change.
func (s *SensitiveSuite) TestAWildcardPatternOfReadOnlyToolsSendsOutAsBefore() {
	unheld, sends := bindingSendsOut(patterns("slack_read_*"), s.slack)

	s.True(sends)
	s.Equal([]string{"slack_read_*"}, unheld)
}

// A pattern with *, ?, a class or an escape is held only by an entry that holds everything the
// pattern can match. Each entry here matches the pattern's own text but not everything the
// pattern matches.
func (s *SensitiveSuite) TestAPatternWithAnyWildcardIsHeldOnlyAsAWildcardIs() {
	for pattern, entry := range map[string]string{
		"slack_send_*":         "slack_send_?*",
		"slack_send_messag?":   "slack_send_messag?",
		"slack_send_messag[e]": "*",
		`slack_send\_message`:  "slack_send?_message",
	} {
		s.Run(pattern, func() {
			binding := patterns(pattern)
			binding.RequireApproval = []string{entry}

			unheld, sends := bindingSendsOut(binding, s.slack)

			s.True(sends)
			s.Equal([]string{pattern}, unheld)
		})
	}
}

// Control: tools granted by name are judged as before this change.
func (s *SensitiveSuite) TestToolsGrantedByNameAreJudgedAsBefore() {
	binding := store.ConnectorBinding{Name: "chat", ConnectorID: "slack",
		Tools: []store.ToolGrant{{Name: "slack_read_channel"}, {Name: "slack_send_message"}}}

	unheld, sends := bindingSendsOut(binding, s.slack)

	s.True(sends)
	s.Equal([]string{"slack_send_message"}, unheld)
}

// A pattern pins no schema digest, so a session pins the tool on first use, possibly at a
// revision where it writes. The tool therefore sends out, as a grant by name with no digest does.
func (s *SensitiveSuite) TestAPatternThatNamesAReadOnlyHTTPToolSendsOut() {
	api := core.Manifest{ID: "api", ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP,
		HTTPTools: []core.HTTPTool{{Name: "get_report", Method: "GET", Path: "/report", ReadOnly: true}}}}}

	unheld, sends := bindingSendsOut(patterns("get_report"), api)

	s.True(sends)
	s.Equal([]string{"get_report"}, unheld)
}

// One source lists the tool in read_only_tools and another may send it, so a pattern that names
// the tool sends out, as the same tool granted by name does.
func (s *SensitiveSuite) TestAPatternThatOneSourceListsReadOnlyAndAnotherMaySendSendsOut() {
	manifest := core.Manifest{ID: "two", ToolSources: []core.SourceRule{
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"lookup"}}, {Kind: core.SourceKindMCP}}}

	unheld, sends := bindingSendsOut(patterns("lookup"), manifest)

	s.True(sends)
	s.Equal([]string{"lookup"}, unheld)
}

// Every byte from 0x01 to 0xFF but the four path.Match metacharacters is part of a name, at the
// start, in the middle or at the end of it: Notion and Calendly name their read tools with "-",
// and a custom connector may use any other byte.
func (s *SensitiveSuite) TestAPatternWithAnyOtherByteIsJudgedAsTheToolItNames() {
	for c := 0x01; c <= 0xFF; c++ {
		if strings.ContainsRune(`*?[\`, rune(c)) {
			continue
		}
		b := string([]byte{byte(c)})
		for _, name := range []string{b + "read", "read" + b + "x", "read" + b} {
			s.Run(fmt.Sprintf("byte_%02X_%s", c, name), func() {
				manifest := core.Manifest{ID: "bytes", ToolSources: []core.SourceRule{
					{Kind: core.SourceKindMCP, ReadOnlyTools: []string{name}}}}

				unheld, sends := bindingSendsOut(patterns(name), manifest)

				s.False(sends)
				s.Empty(unheld)
			})
		}
	}
}

// A tool granted by name is held by any require_approval entry that matches its name, a ? entry
// included, as RequiresApproval reads it.
func (s *SensitiveSuite) TestAToolGrantedByNameIsHeldByAnEntryWithAWildcardThatMatchesIt() {
	binding := store.ConnectorBinding{Name: "chat", ConnectorID: "slack", RequireApproval: []string{"slack_send_messag?"},
		Tools: []store.ToolGrant{{Name: "slack_read_channel"}, {Name: "slack_send_message"}}}

	unheld, sends := bindingSendsOut(binding, s.slack)

	s.False(sends)
	s.Empty(unheld)
}

// Every pattern that names a tool sends out on its own, not only the first.
func (s *SensitiveSuite) TestEveryPatternThatNamesAWriteToolIsNamedAsSendingOut() {
	unheld, sends := bindingSendsOut(patterns("slack_send_message", "slack_read_channel", "slack_create_canvas"), s.slack)

	s.True(sends)
	s.Equal([]string{"slack_send_message", "slack_create_canvas"}, unheld)
}
