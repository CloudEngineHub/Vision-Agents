package sensitive

import (
	"context"
	"errors"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// opened is manifests plus the connections of fixed bindings and the definitions at older
// revisions. A test sets a failure for each read that should fail. Only a read of a fixed
// binding's connection fails.
type opened struct {
	manifests
	// older maps a revision to its definition, whatever the connector id.
	older                        map[int]core.Manifest
	connections                  map[string]store.ConnectorConnection
	connectionErr, definitionErr error
	// opensErr fails the read that tells whether a session opens a connection. closed says it does not.
	opensErr error
	closed   bool
}

func (o opened) Get(_ context.Context, _, id string, revision int) (store.ConnectorDefinition, error) {
	if o.definitionErr != nil {
		return store.ConnectorDefinition{}, o.definitionErr
	}
	manifest, ok := o.older[revision]
	if !ok || manifest.ID != id {
		return store.ConnectorDefinition{}, store.ErrNoConnectorDefinition
	}
	return store.ConnectorDefinition{ID: id, Revision: revision, Manifest: manifest}, nil
}

func (o opened) BindingConnection(_ context.Context, _ string, _ store.AgentConfig, binding store.ConnectorBinding) (store.ConnectorConnection, bool, error) {
	if o.connectionErr != nil && binding.Connection.ConnectionID != "" {
		return store.ConnectorConnection{}, false, o.connectionErr
	}
	connection, ok := o.connections[binding.Connection.ConnectionID]
	return connection, ok, nil
}

func (o opened) Opens(context.Context, store.AgentConfig, store.ConnectorBinding, store.ConnectorConnection, store.ConnectorDefinition) (bool, error) {
	return !o.closed, o.opensErr
}

var (
	// vault is a sensitive connector whose one source only reads.
	vault = core.Manifest{ID: "vault", Sensitive: true, ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Outbound: new(false)}}}
	// quiet is crm with an mcp source that only reads.
	quiet = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Outbound: new(false)}}}
	// posting is crm with one http tool, a POST.
	posting = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP,
		HTTPTools: []core.HTTPTool{{Name: "echo", Description: "Says the text back.", Method: http.MethodPost, Path: "/echo"}}}}}
	// other is crm with one http tool, a POST of another name than echo.
	other = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP,
		HTTPTools: []core.HTTPTool{{Name: "other", Description: "Sends the text.", Method: http.MethodPost, Path: "/other"}}}}}
	// sending is crm with an mcp source that may send, and listing is sending with echo in its
	// read_only_tools. Each reads as quiet does (core.Manifest.ReadsAsConnection), and renamed,
	// sending under another name, does not.
	sending = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP}}}
	listing = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"echo"}}}}
	renamed = core.Manifest{ID: "crm", Name: "Old CRM", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP}}}
	// postingBesideMCP is posting with an mcp source that may send too, and postingBesideQuiet
	// with one that sends nothing out.
	postingBesideMCP   = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{posting.ToolSources[0], {Kind: core.SourceKindMCP}}}
	postingBesideQuiet = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{posting.ToolSources[0], quiet.ToolSources[0]}}
	// reading is crm with one http tool, a read-only GET.
	reading = core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP,
		HTTPTools: []core.HTTPTool{{Name: "echo", Description: "Says the text back.", Method: http.MethodGet, Path: "/echo", ReadOnly: true}}}}}
)

func customers() store.ConnectorBinding {
	return store.ConnectorBinding{Name: "customers", ConnectorID: "vault", Tools: []store.ToolGrant{{Name: "lookup"}}}
}

// crmOn is a fixed binding of crm to the connection with id. It grants echo at the digest that
// posting lists for echo.
func crmOn(id string) store.ConnectorBinding {
	return crmPinned(id, posting)
}

// crmPinned is crmOn with echo granted at the digest manifest lists for it. When manifest has no
// source, it grants echo by name.
func crmPinned(id string, manifest core.Manifest) store.ConnectorBinding {
	var digest string
	if len(manifest.ToolSources) > 0 {
		var err error
		if digest, err = httpsource.ToolSchemaDigest(manifest.ToolSources[0].HTTPTools[0]); err != nil {
			panic(err)
		}
	}
	return store.ConnectorBinding{Name: "crm", ConnectorID: "crm", Tools: []store.ToolGrant{{Name: "echo", SchemaDigest: digest}},
		Connection: store.ConnectionBinding{Type: store.ConnectionFixed, ConnectionID: id}}
}

func onRevision(connector string, revision int) store.ConnectorConnection {
	return store.ConnectorConnection{ID: "c1", ConnectorID: connector, DefinitionRevision: revision}
}

// crmRefusal is the message that refuses customers beside a crm that sends out. named is how the
// message names crm.
func crmRefusal(named string) string {
	return `connector binding "customers" binds "vault", whose tools read private data, and ` + named +
		` can send data out with no person's approval: take them out of this config, or add to each binding's ` +
		`require_approval its tools that do not only read: "crm" echo`
}

func (s *SensitiveSuite) TestABindingIsWeighedAtTheRevisionItsConnectionIsOn() {
	atRevision1 := crmRefusal(`connector binding "crm" (its connection uses revision 1 of "crm")`)
	for name, c := range map[string]struct {
		latest     core.Manifest
		older      core.Manifest
		pinned     core.Manifest
		connection store.ConnectorConnection
		ok         bool
		want       string
	}{
		"a POST at revision 1 beside a latest mcp source that only reads": {quiet, posting, posting, onRevision("crm", 1), false, atRevision1},
		"a read-only GET at revision 1 at the digest the grant pins":      {quiet, reading, reading, onRevision("crm", 1), true, ""},
		"a POST at revision 1 at another digest than the grant pins":      {quiet, posting, reading, onRevision("crm", 1), true, ""},
		"a POST at revision 1 granted by name":                            {quiet, posting, core.Manifest{}, onRevision("crm", 1), false, atRevision1},
		"a POST at another digest beside an mcp source that may send":     {quiet, postingBesideMCP, reading, onRevision("crm", 1), false, atRevision1},
		"a POST at another digest beside an mcp source that only reads":   {quiet, postingBesideQuiet, reading, onRevision("crm", 1), true, ""},
		"a tool revision 1 does not list beside a POST":                   {quiet, other, posting, onRevision("crm", 1), false, atRevision1},
		"an mcp source that only reads at revision 1 and a latest POST": {posting, quiet, posting, onRevision("crm", 1), false,
			crmRefusal(`connector binding "crm"`)},
		"an older revision that differs only in outbound":        {quiet, sending, core.Manifest{}, onRevision("crm", 1), true, ""},
		"an older revision that differs only in read_only_tools": {listing, sending, core.Manifest{}, onRevision("crm", 1), true, ""},
		"an older revision that differs in its name too":         {quiet, renamed, core.Manifest{}, onRevision("crm", 1), false, atRevision1},
		"a connection of another connector":                      {quiet, posting, posting, onRevision("other", 1), true, ""},
		"a revision with no definition":                          {quiet, posting, posting, onRevision("crm", 3), true, ""},
		"a connection on the latest revision":                    {quiet, posting, posting, onRevision("crm", latestRevision), true, ""},
		"a connection on the latest revision, which sends out": {posting, quiet, posting, onRevision("crm", latestRevision), false,
			crmRefusal(`connector binding "crm"`)},
	} {
		s.Run(name, func() {
			definitions := opened{manifests: manifests{"vault": vault, "crm": c.latest}, older: map[int]core.Manifest{1: c.older},
				connections: map[string]store.ConnectorConnection{"c1": c.connection}}

			message, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer",
				configOf("support", customers(), crmPinned("c1", c.pinned)))

			s.Require().NoError(err)
			s.Equal(c.ok, ok)
			s.Equal(c.want, message)
		})
	}
}

// A connection the session does not open on its older revision (the session reader says so for a
// revision marked broken) is weighed at the latest revision only.
func (s *SensitiveSuite) TestAConnectionASessionDoesNotOpenIsWeighedAtTheLatestRevision() {
	for name, closed := range map[string]bool{"opened": false, "not opened": true} {
		s.Run(name, func() {
			definitions := opened{manifests: manifests{"vault": vault, "crm": quiet}, older: map[int]core.Manifest{1: posting}, closed: closed,
				connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", 1)}}

			_, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer", configOf("support", customers(), crmOn("c1")))

			s.Require().NoError(err)
			s.Equal(closed, ok)
		})
	}
}

// Control: a binding whose connection is gone is weighed at the latest revision only. So is a
// session binding, which has no connection before a session picks one.
func (s *SensitiveSuite) TestABindingWithNoKnownConnectionIsWeighedAtTheLatestRevision() {
	session := crmOn("")
	session.Connection = store.ConnectionBinding{Type: "session"}
	definitions := opened{manifests: manifests{"vault": vault, "crm": quiet}, older: map[int]core.Manifest{1: posting},
		connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", 1)}}

	for name, binding := range map[string]store.ConnectorBinding{"gone": crmOn("c2"), "session": session} {
		s.Run(name, func() {
			message, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer", configOf("support", customers(), binding))

			s.Require().NoError(err)
			s.True(ok)
			s.Empty(message)
		})
	}
}

// A sensitive connector in one agent makes the rule weigh every binding of every other agent at
// its connection's revision too.
func (s *SensitiveSuite) TestAGraphWeighsEachAgentsBindingAtItsConnectionsRevision() {
	reads := crmOn("c0")
	reads.Name = "reads"
	definitions := opened{manifests: manifests{"vault": vault, "crm": quiet}, older: map[int]core.Manifest{1: posting},
		connections: map[string]store.ConnectorConnection{"c0": onRevision("crm", latestRevision), "c1": onRevision("crm", 1)}}

	message, ok, err := GraphComplaint(s.T().Context(), definitions, "customer", []store.AgentConfig{
		configOf("parent", customers()), configOf("first"), configOf("second", reads, crmOn("c1"))})

	s.Require().NoError(err)
	s.False(ok)
	s.Equal(`the agent "parent"'s connector binding "customers" binds "vault", whose tools read private data, and `+
		`connector binding "crm" (its connection uses revision 1 of "crm") of the agent "second" can send data out with `+
		`no person's approval, and a parent and its child agents pass on to each other what they read: take them out `+
		`of these agents, or add to each binding's require_approval its tools that do not only read: the agent `+
		`"second"'s "crm" echo`, message)
}

// A refusal of a wildcard at its connection's revision offers only the tools that read at that
// revision and at the latest one. At the latest revision, an http tool granted by name pins no
// digest, so peek may send there.
func (s *SensitiveSuite) TestAWildcardRefusedAtAnOlderRevisionIsOfferedToolsThatReadAtBoth() {
	latest := core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindHTTP, Outbound: new(false),
		HTTPTools: []core.HTTPTool{{Name: "peek", Description: "Peek.", Method: http.MethodGet, Path: "/peek", ReadOnly: true}}}}}
	older := core.Manifest{ID: "crm", ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, ReadOnlyTools: []string{"peek", "list"}}}}
	star := crmOn("c1")
	star.Tools, star.ToolPatterns = nil, &[]string{"*"}
	definitions := opened{manifests: manifests{"vault": vault, "crm": latest}, older: map[int]core.Manifest{1: older},
		connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", 1)}}

	message, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer", configOf("support", customers(), star))

	s.Require().NoError(err)
	s.False(ok)
	s.Equal(`connector binding "customers" binds "vault", whose tools read private data, and connector binding "crm" `+
		`(its connection uses revision 1 of "crm") can send data out with no person's approval: take them out of this `+
		`config, or add to each binding's require_approval its tools that do not only read: "crm" *, or grant "crm" `+
		`only its read-only tools, by name: "list"`, message)
}

// A failed read of a binding's connection or of its revision's definition is returned, as a
// failed read of the latest definition is.
func (s *SensitiveSuite) TestAFailedReadOfAnOpenedRevisionIsReturned() {
	failed := errors.New("store: connector connection: connection refused")
	for name, definitions := range map[string]opened{
		"connection": {connectionErr: failed},
		"definition": {definitionErr: failed, connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", 1)}},
		"opens":      {opensErr: failed, connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", 1)}},
	} {
		s.Run(name, func() {
			definitions.manifests = manifests{"vault": vault, "crm": quiet}

			_, ok, err := ConfigComplaint(s.T().Context(), definitions, "customer", configOf("support", customers(), crmOn("c1")))

			s.ErrorIs(err, failed)
			s.False(ok)
		})
	}
}

// A config with no sensitive connector reads nothing more, and a connection on the latest
// revision needs no extra definition, so the failures set below never happen.
func (s *SensitiveSuite) TestNothingMoreIsReadWithoutASensitiveConnectorOrAnOlderRevision() {
	failed := errors.New("store: connector connection: connection refused")
	for name, c := range map[string]struct {
		definitions opened
		config      store.AgentConfig
	}{
		"no sensitive connector": {opened{manifests: manifests{"crm": quiet}, connectionErr: failed},
			configOf("support", crmOn("c1"))},
		"a connection on the latest revision": {opened{manifests: manifests{"vault": vault, "crm": quiet}, definitionErr: failed,
			connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", latestRevision)}},
			configOf("support", customers(), crmOn("c1"))},
		"a connection on the latest revision, whose opening cannot be read": {opened{manifests: manifests{"vault": vault, "crm": quiet},
			opensErr: failed, connections: map[string]store.ConnectorConnection{"c1": onRevision("crm", latestRevision)}},
			configOf("support", customers(), crmOn("c1"))},
		"a binding that sends out at the latest revision": {opened{manifests: manifests{"vault": vault, "crm": posting},
			connectionErr: failed}, configOf("support", customers(), crmOn("c1"))},
	} {
		s.Run(name, func() {
			_, _, err := ConfigComplaint(s.T().Context(), c.definitions, "customer", c.config)

			s.NoError(err)
		})
	}
}

// A session offers every tool of a binding whose tool_patterns is an empty list (core.Offered),
// so the rule weighs it as "*".
func (s *SensitiveSuite) TestAnEmptyToolPatternsListIsWeighedAsEveryTool() {
	empty := func(manifest core.Manifest, held ...string) store.ConnectorBinding {
		return store.ConnectorBinding{Name: "crm", ConnectorID: manifest.ID, ToolPatterns: &[]string{}, RequireApproval: held}
	}
	for name, c := range map[string]struct {
		binding store.ConnectorBinding
		latest  core.Manifest
		ok      bool
		want    string
	}{
		"beside a sensitive connector": {empty(posting), posting, false, `connector binding "customers" binds "vault", whose ` +
			`tools read private data, and connector binding "crm" can send data out with no person's approval: take them ` +
			`out of this config, or add to each binding's require_approval its tools that do not only read: "crm" *`},
		"held by require_approval":       {empty(posting, "*"), posting, true, ""},
		"of a source that sends nothing": {empty(quiet), quiet, true, ""},
	} {
		s.Run(name, func() {
			message, ok := s.complaint(configOf("support", customers(), c.binding), manifests{"vault": vault, "crm": c.latest})

			s.Equal(c.ok, ok)
			s.Equal(c.want, message)
		})
	}
	s.True(core.Offered([]string{}, "any_tool"), "a session offers every tool for an empty list")
}
