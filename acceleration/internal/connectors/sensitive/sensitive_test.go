package sensitive

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type SensitiveSuite struct {
	suite.Suite
	slack      core.Manifest
	salesforce core.Manifest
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
	raw, err = fs.ReadFile(providers.FS, "salesforce.yaml")
	s.Require().NoError(err)
	s.salesforce, err = core.ParseManifest(raw)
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

// manifests is the store's connector definitions with only the manifests a test names, each at
// latestRevision, and no connections.
type manifests map[string]core.Manifest

const latestRevision = 2

func (m manifests) Latest(_ context.Context, _, id string) (store.ConnectorDefinition, error) {
	manifest, ok := m[id]
	if !ok {
		return store.ConnectorDefinition{}, store.ErrNoConnectorDefinition
	}
	return store.ConnectorDefinition{ID: id, Revision: latestRevision, Manifest: manifest}, nil
}

func (m manifests) Get(context.Context, string, string, int) (store.ConnectorDefinition, error) {
	return store.ConnectorDefinition{}, store.ErrNoConnectorDefinition
}

func (m manifests) Opens(context.Context, store.AgentConfig, store.ConnectorBinding, store.ConnectorConnection, store.ConnectorDefinition) (bool, error) {
	return true, nil
}

func (m manifests) BindingConnection(context.Context, string, store.AgentConfig, store.ConnectorBinding) (store.ConnectorConnection, bool, error) {
	return store.ConnectorConnection{}, false, nil
}

func (s *SensitiveSuite) complaint(config store.AgentConfig, definitions manifests) (string, bool) {
	message, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer", config)
	s.Require().NoError(err)
	return message, ok
}

const (
	salesforceReads = "find, getObjectSchema, getRelatedRecords, getUserInfo, listRecentSobjectRecords, soqlQuery"
	// salesforceHint is the same tools as the refusal names them.
	salesforceHint = `"find", "getObjectSchema", "getRelatedRecords", "getUserInfo", "listRecentSobjectRecords", "soqlQuery"`
	// salesforceRefusal is what the refusal of binding "salesforce" starts with, up to the tools it names.
	salesforceRefusal = `connector binding "salesforce" binds "salesforce", whose tools read private data, ` +
		`and connector binding "salesforce" can send data out with no person's approval: take them out of this config`
)

func salesforceBinding(patterns ...string) store.ConnectorBinding {
	return store.ConnectorBinding{Name: "salesforce", ConnectorID: "salesforce", ToolPatterns: &patterns}
}

func configOf(name string, bindings ...store.ConnectorBinding) store.AgentConfig {
	return store.AgentConfig{Name: name, Connectors: bindings}
}

// A binding with no tools list is stored as "*", which the CLI sends for an agent.yaml entry with no tools.
func (s *SensitiveSuite) TestAWildcardBindingIsToldItCanGrantTheReadOnlyToolsByName() {
	message, ok := s.complaint(configOf("support", salesforceBinding("*")), manifests{"salesforce": s.salesforce})

	s.False(ok)
	s.Equal(salesforceRefusal+`, or add to each binding's require_approval its tools that do not only read: "salesforce" *`+
		`, or grant "salesforce" only its read-only tools, by name: `+salesforceHint, message)
}

// A pattern is a wildcard if it has *, ?, [ or \ anywhere, including in the middle of a name.
func (s *SensitiveSuite) TestEveryKindOfWildcardIsToldTheSame() {
	for _, pattern := range []string{"so*", "soqlQuer?", "[s]oqlQuery", `soql\Query`} {
		s.Run(pattern, func() {
			message, ok := s.complaint(configOf("support", salesforceBinding("find", pattern)),
				manifests{"salesforce": s.salesforce})

			s.False(ok)
			s.Equal(salesforceRefusal+`, or add to each binding's require_approval its tools that do not only read: `+
				`"salesforce" `+pattern+`, or grant "salesforce" only its read-only tools, by name: `+salesforceHint, message)
		})
	}
}

// Control: a refusal that no wildcard causes names no way out.
func (s *SensitiveSuite) TestARefusalThatNoWildcardCausesReadsAsBefore() {
	salesforce := manifests{"salesforce": s.salesforce}
	byName := configOf("support", store.ConnectorBinding{Name: "salesforce", ConnectorID: "salesforce",
		Tools: []store.ToolGrant{{Name: "find"}, {Name: "createRecord"}}})
	asPatterns := configOf("support", salesforceBinding("find", "createRecord"))
	sandboxed := configOf("support", store.ConnectorBinding{Name: "salesforce", ConnectorID: "salesforce", Sandbox: true})
	networked := configOf("support", salesforceBinding("find"))
	networked.Sandbox = store.AgentSandbox{Provider: "daytona", Options: sandbox.Config{Network: true}}

	for name, c := range map[string]struct {
		config store.AgentConfig
		want   string
	}{
		"a tool named in tools": {byName, salesforceRefusal +
			`, or add to each binding's require_approval its tools that do not only read: "salesforce" createRecord`},
		"a tool named in tool_patterns": {asPatterns, salesforceRefusal +
			`, or add to each binding's require_approval its tools that do not only read: "salesforce" createRecord`},
		"a tool named in tools with a wildcard character in its name": {configOf("support", store.ConnectorBinding{
			Name: "salesforce", ConnectorID: "salesforce", Tools: []store.ToolGrant{{Name: "createRecord?"}}}),
			salesforceRefusal + `, or add to each binding's require_approval its tools that do not only read: "salesforce" createRecord?`},
		"sandbox": {sandboxed, salesforceRefusal},
		"a sandbox on the network": {networked, `connector binding "salesforce" binds "salesforce", whose tools read ` +
			`private data, and the sandbox's network access can send data out with no person's approval: take them out of this config`},
	} {
		s.Run(name, func() {
			message, ok := s.complaint(c.config, salesforce)

			s.False(ok)
			s.Equal(c.want, message)
		})
	}
}

// Control: a connector with no read_only_tools has no tools to name, so its refusal stays as it was.
func (s *SensitiveSuite) TestAWildcardOnAConnectorWithNoReadOnlyToolsReadsAsBefore() {
	opaque := core.Manifest{ID: "vault", Sensitive: true, ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP}}}
	binding := salesforceBinding("*")
	binding.Name, binding.ConnectorID = "vault", "vault"

	message, ok := s.complaint(configOf("support", binding), manifests{"vault": opaque})

	s.False(ok)
	s.Equal(`connector binding "vault" binds "vault", whose tools read private data, and connector binding "vault" `+
		`can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "vault" *`, message)
}

// Control: a wildcard that require_approval holds is accepted as before, and so are the read-only tools by name.
func (s *SensitiveSuite) TestTheWayOutItNamesIsAccepted() {
	held := salesforceBinding("*")
	held.RequireApproval = []string{"*"}
	reads := salesforceBinding(strings.Split(salesforceReads, ", ")...)

	for name, binding := range map[string]store.ConnectorBinding{"held": held, "reads": reads} {
		s.Run(name, func() {
			message, ok := s.complaint(configOf("support", binding), manifests{"salesforce": s.salesforce})

			s.True(ok)
			s.Empty(message)
		})
	}
}

// A tool that one source lists as read-only and another may send is not offered.
// A tool that two sources list is named once.
func (s *SensitiveSuite) TestOnlyAToolNoSourceMaySendIsNamedOnce() {
	manifest := core.Manifest{ID: "three", Sensitive: true, ToolSources: []core.SourceRule{
		{Kind: core.SourceKindMCP, Outbound: new(false)},
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"list", "peek"}},
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"lookup", "list"}}}}
	binding := salesforceBinding("*")
	binding.Name, binding.ConnectorID = "three", "three"

	message, _ := s.complaint(configOf("support", binding), manifests{"three": manifest})

	s.True(strings.HasSuffix(message, `, or grant "three" only its read-only tools, by name: "list"`), message)
}

// Each wildcard binding gets its own way out, named by the binding.
func (s *SensitiveSuite) TestEachWildcardBindingNamesItsOwnWayOut() {
	first, second := salesforceBinding("*"), salesforceBinding("so*")
	first.Name, second.Name = "crm", "reports"

	message, ok := s.complaint(configOf("support", first, second), manifests{"salesforce": s.salesforce})

	s.False(ok)
	s.Equal(`connector binding "reports" binds "salesforce", whose tools read private data, and connector binding "crm", `+
		`connector binding "reports" can send data out with no person's approval: take them out of this config, or add `+
		`to each binding's require_approval its tools that do not only read: "crm" *; "reports" so*`+
		`, or grant "crm" only its read-only tools, by name: `+salesforceHint+
		`, or grant "reports" only its read-only tools, by name: `+salesforceHint, message)
}

// A parent and its child agents are weighed as one config, and each message names its agent.
func (s *SensitiveSuite) TestAWildcardInAParentAndItsChildNamesTheAgentsWayOut() {
	message, ok, err := GraphComplaint(s.T().Context(), manifests{"salesforce": s.salesforce}, "customer", []store.AgentConfig{
		configOf("parent", salesforceBinding("*")), configOf("child", salesforceBinding("find"))})
	s.Require().NoError(err)

	s.False(ok)
	s.Equal(`the agent "child"'s connector binding "salesforce" binds "salesforce", whose tools read private data, and `+
		`connector binding "salesforce" of the agent "parent" can send data out with no person's approval, and a parent `+
		`and its child agents pass on to each other what they read: take them out of these agents, or add to each `+
		`binding's require_approval its tools that do not only read: the agent "parent"'s "salesforce" *`+
		`, or grant the agent "parent"'s "salesforce" only its read-only tools, by name: `+salesforceHint, message)
}

// Control: a parent and child whose refusal no wildcard causes read as before.
func (s *SensitiveSuite) TestAChildRefusalThatNoWildcardCausesReadsAsBefore() {
	message, ok, err := GraphComplaint(s.T().Context(), manifests{"salesforce": s.salesforce}, "customer", []store.AgentConfig{
		configOf("parent", salesforceBinding("find", "createRecord")), configOf("child", salesforceBinding("find"))})
	s.Require().NoError(err)

	s.False(ok)
	s.Equal(`the agent "child"'s connector binding "salesforce" binds "salesforce", whose tools read private data, and `+
		`connector binding "salesforce" of the agent "parent" can send data out with no person's approval, and a parent `+
		`and its child agents pass on to each other what they read: take them out of these agents, or add to each `+
		`binding's require_approval its tools that do not only read: the agent "parent"'s "salesforce" createRecord`, message)
}

// A read_only_tools entry that is a wildcard is no tool name to grant, and a name with a comma
// in it stays one name.
func (s *SensitiveSuite) TestAReadOnlyEntryWithAWildcardIsNotOfferedAndACommaStaysInItsName() {
	for _, wildcard := range []string{"get_*", "get_?", "[g]et", `get\_it`} {
		s.Run(wildcard, func() {
			manifest := core.Manifest{ID: "crm", Sensitive: true, ToolSources: []core.SourceRule{
				{Kind: core.SourceKindMCP, ReadOnlyTools: []string{wildcard, "a, b", "peek"}}}}
			binding := salesforceBinding("*")
			binding.Name, binding.ConnectorID = "crm", "crm"

			message, ok := s.complaint(configOf("support", binding), manifests{"crm": manifest})

			s.False(ok)
			s.True(strings.HasSuffix(message, `, or grant "crm" only its read-only tools, by name: "a, b", "peek"`), message)
			followed := salesforceBinding("a, b", "peek")
			followed.Name, followed.ConnectorID = "crm", "crm"
			_, ok = s.complaint(configOf("support", followed), manifests{"crm": manifest})
			s.True(ok)
		})
	}
}

// A wildcard after, or before, a tool that writes still gets the way out.
func (s *SensitiveSuite) TestAWildcardBesideAWriteToolStillNamesTheWayOut() {
	for _, list := range [][]string{{"createRecord", "so*"}, {"so*", "createRecord"}} {
		message, ok := s.complaint(configOf("support", salesforceBinding(list...)), manifests{"salesforce": s.salesforce})

		s.False(ok)
		s.Equal(salesforceRefusal+`, or add to each binding's require_approval its tools that do not only read: "salesforce" `+
			list[0]+", "+list[1]+`, or grant "salesforce" only its read-only tools, by name: `+salesforceHint, message)
	}
}

// Sources that send nothing sit first and last. Of the two between them, each may send what the other lists
// alone, so only the tool both list is offered.
func (s *SensitiveSuite) TestASourceThatSendsNothingAtEachEndNamesNoTool() {
	manifest := core.Manifest{ID: "three", Sensitive: true, ToolSources: []core.SourceRule{
		{Kind: core.SourceKindMCP, Outbound: new(false)},
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"list", "peek"}},
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"lookup", "list"}},
		{Kind: core.SourceKindMCP, Outbound: new(false)}}}
	binding := salesforceBinding("*")
	binding.Name, binding.ConnectorID = "three", "three"

	message, _ := s.complaint(configOf("support", binding), manifests{"three": manifest})

	s.True(strings.HasSuffix(message, `, or grant "three" only its read-only tools, by name: "list"`), message)
}

// An http tool with the name of an mcp read-only tool is no way out: a grant by name pins no
// digest, so the http tool may send, and so may every other tool of that source.
func (s *SensitiveSuite) TestAnHTTPToolWithTheNameOfAReadOnlyToolIsNoWayOut() {
	manifest := core.Manifest{ID: "mixed", Sensitive: true, ToolSources: []core.SourceRule{
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"peek", "list"}},
		{Kind: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{{Name: "peek", Description: "Peek.", Method: "GET", Path: "/peek", ReadOnly: true}}}}}
	binding := salesforceBinding("*")
	binding.Name, binding.ConnectorID = "mixed", "mixed"

	message, ok := s.complaint(configOf("support", binding), manifests{"mixed": manifest})

	s.False(ok)
	s.NotContains(message, "or grant")
}

// The agent named is the one whose binding has the wildcard, not the one with the sensitive binding.
func (s *SensitiveSuite) TestTheAgentWithTheWildcardIsTheOneNamed() {
	docs := core.Manifest{ID: "docs", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"read_doc"}}}}
	star := []string{"*"}

	message, ok, err := GraphComplaint(s.T().Context(), manifests{"salesforce": s.salesforce, "docs": docs}, "customer", []store.AgentConfig{
		configOf("parent", salesforceBinding("find")), configOf("child", store.ConnectorBinding{Name: "notes", ConnectorID: "docs", ToolPatterns: &star})})

	s.Require().NoError(err)
	s.False(ok)
	s.True(strings.HasSuffix(message, `, or grant the agent "child"'s "notes" only its read-only tools, by name: "read_doc"`), message)
}

// An agent with two wildcard bindings in a parent and child set gets one way out for each.
func (s *SensitiveSuite) TestEachWildcardBindingOfOneAgentInASetNamesItsOwnWayOut() {
	crm, reports := salesforceBinding("*"), salesforceBinding("so*")
	crm.Name, reports.Name = "crm", "reports"

	message, ok, err := GraphComplaint(s.T().Context(), manifests{"salesforce": s.salesforce}, "customer", []store.AgentConfig{
		configOf("parent", crm, reports), configOf("child", salesforceBinding("find"))})
	s.Require().NoError(err)

	s.False(ok)
	s.True(strings.HasSuffix(message, `, or grant the agent "parent"'s "crm" only its read-only tools, by name: `+salesforceHint+
		`, or grant the agent "parent"'s "reports" only its read-only tools, by name: `+salesforceHint), message)
}

// Each source of a connector can list read-only tools, and a later one can add a tool an earlier one lacks.
func (s *SensitiveSuite) TestAReadOnlyToolOfALaterSourceIsNamedToo() {
	manifest := core.Manifest{ID: "two", Sensitive: true, ToolSources: []core.SourceRule{
		{Kind: core.SourceKindMCP, Outbound: new(false), ReadOnlyTools: []string{"list"}},
		{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"list", "peek"}}}}
	binding := salesforceBinding("*")
	binding.Name, binding.ConnectorID = "two", "two"

	message, _ := s.complaint(configOf("support", binding), manifests{"two": manifest})

	s.True(strings.HasSuffix(message, `, or grant "two" only its read-only tools, by name: "list", "peek"`), message)
}
