//go:build integration

package session

import (
	"cmp"
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// TestTheSensitiveCheckReadsTheConnectionEachBindingOpens: the check is given the connection
// openBinding would open now. The parent's own session binding uses the connection the session
// named. A child's uses the caller's only connected one, since the child's session implies it.
func (s *AttachConnectorsSuite) TestTheSensitiveCheckReadsTheConnectionEachBindingOpens() {
	only, named := s.connection("alice", "primary"), s.connection("alice", "secondary")
	s.setState(named, func(state *core.CredentialState) { state.Status = store.ConnectionPending })
	bobs, app := s.connection("bob", "primary"), s.connection("", "primary")
	parent := s.config(s.chosen("crm", "whoami"))
	child := store.AgentConfig{ID: uuid.NewString(), Connectors: []store.ConnectorBinding{s.chosen("crm", "whoami")}}
	spec := s.spec(parent, "alice", map[string]string{"crm": named})
	shared := s.spec(parent, "alice", map[string]string{"crm": only})
	shared.Thread = true
	membersShared := s.spec(parent, "alice", map[string]string{"crm": only})
	membersShared.MembersShared = true
	unverified := spec
	unverified.Caller.UserID = ""

	for name, c := range map[string]struct {
		spec    Spec
		config  store.AgentConfig
		binding store.ConnectorBinding
		want    string
	}{
		"the parent's named connection":        {s.spec(parent, "alice", map[string]string{"crm": only}), parent, s.chosen("crm"), only},
		"a named connection, not connected":    {spec, parent, s.chosen("crm"), ""},
		"a child's implied connection":         {spec, child, s.chosen("crm"), only},
		"the parent's implied connection":      {s.spec(parent, "alice", nil), parent, s.chosen("crm"), only},
		"a fixed binding's connection":         {spec, parent, s.fixed("crm", app), app},
		"a fixed binding's missing connection": {spec, parent, s.fixed("crm", uuid.NewString()), ""},
		"another user's connection, named":     {s.spec(parent, "alice", map[string]string{"crm": bobs}), parent, s.chosen("crm"), ""},
		"a shared conversation":                {shared, parent, s.chosen("crm"), ""},
		"a conversation open to its members":   {membersShared, parent, s.chosen("crm"), ""},
		"an unverified caller":                 {unverified, parent, s.chosen("crm"), ""},
	} {
		s.Run(name, func() {
			selected, _, err := selections(c.spec)
			s.Require().NoError(err)
			reads := s.manager.connectorReads(c.spec, s.store.ConnectorDefinitions, nil, selected)

			connection, found, err := reads.BindingConnection(s.ctx, s.customerID, c.config, c.binding)

			s.Require().NoError(err)
			s.Equal(c.want != "", found)
			if found {
				s.Equal(c.want, connection.ID)
			}
		})
	}
}

// TestASharedConversationOpensNoSessionBindingBesideASensitiveConnector: a thread, or a
// conversation open to its members, names alice's connection on revision 1, whose mcp source may
// send. The session opens no session binding there, so the check does not weigh that connection.
func (s *AttachConnectorsSuite) TestASharedConversationOpensNoSessionBindingBesideASensitiveConnector() {
	named := s.connection("alice", "primary")
	for _, yaml := range []string{s.quietCRM(s.connectorID, 2), s.vaultManifest()} {
		s.revise(yaml)
	}
	for name, share := range map[string]func(*Spec){
		"a thread":                           func(spec *Spec) { spec.Thread = true },
		"a conversation open to its members": func(spec *Spec) { spec.MembersShared = true },
	} {
		s.Run(name, func() {
			spec := s.spec(s.config(vaultBinding(), s.chosen("crm", "whoami")), "alice", map[string]string{"crm": named})
			share(&spec)

			_, tools, unavailable, err := s.attach(spec)

			s.Require().NoError(err)
			s.Empty(tools)
			const shared = "shared_session"
			s.Equal([]ConnectorUnavailable{{Name: "customers", ConnectorID: vaultConnector, Reason: shared},
				{Name: "crm", ConnectorID: s.connectorID, Reason: shared}}, unavailable)
		})
	}
}

// TestTheSensitiveCheckReadsNoConnectionForAGuest: a guest names alice's connected connection.
// The session opens no session binding for a guest, so the check reads nothing, and a read made on
// a context that has ended would fail.
func (s *AttachConnectorsSuite) TestTheSensitiveCheckReadsNoConnectionForAGuest() {
	spec := s.spec(s.config(s.chosen("crm")), "alice", map[string]string{"crm": s.connection("alice", "primary")})
	spec.Caller.Guest = true
	selected, _, err := selections(spec)
	s.Require().NoError(err)
	ended, end := context.WithCancel(s.ctx)
	end()

	_, found, err := s.manager.connectorReads(spec, s.store.ConnectorDefinitions, nil, selected).
		BindingConnection(ended, s.customerID, store.AgentConfig{ID: spec.ConfigID}, s.chosen("crm"))

	s.Require().NoError(err)
	s.False(found)
}

// TestADelegationWeighsTheConnectionsTheParentsSessionIsOpenOn: the parent's session opens crm
// on alice's connection on revision 1, whose mcp source may send: the one it named, or her only
// connected one. She then connects a second account, so the session would imply none now. A
// delegation to a child that binds a sensitive connector is still refused.
func (s *AttachConnectorsSuite) TestADelegationWeighsTheConnectionsTheParentsSessionIsOpenOn() {
	for name, named := range map[string]bool{"named": true, "implied": false} {
		s.Run(name, func() {
			s.SetupTest()
			primary := s.connection("alice", "primary")
			for _, yaml := range []string{s.quietCRM(s.connectorID, 2), s.vaultManifest()} {
				s.revise(yaml)
			}
			child := s.config(vaultBinding())
			parent := s.config(s.chosen("crm", "whoami"))
			var chosen map[string]string
			if named {
				chosen = map[string]string{"crm": primary}
			}
			runner := s.delegating(s.spec(parent, "alice", chosen), parent, child)
			s.connection("alice", "secondary")

			message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

			s.Require().NoError(err)
			s.False(ok)
			s.Equal(`the agent "`+child.Name+`"'s connector binding "customers" binds "`+vaultConnector+`", whose tools read private data, `+
				`and connector binding "crm" (its connection uses revision 1 of "`+s.connectorID+`") of the agent "`+parent.Name+
				`" can send data out with no person's approval, and a parent and its child agents pass on to each other what `+
				`they read: take them out of these agents, or add to each binding's require_approval its tools that do not `+
				`only read: the agent "`+parent.Name+`"'s "crm" whoami`, message)
		})
	}
}

// TestADelegationWeighsAConnectionOnceTheSessionOffersOneOfItsTools: the parent's session opens
// crm on alice's connection on an older revision, whose mcp source may send. A delegation to a child that
// binds a sensitive connector weighs crm there once the session offers the model one of crm's
// tools, even when a later source of the revision fails to open. When the session offers none,
// as for a grant at a schema the server no longer has, the delegation weighs crm at the latest
// revision, as before the rule read revisions.
func (s *AttachConnectorsSuite) TestADelegationWeighsAConnectionOnceTheSessionOffersOneOfItsTools() {
	withHTTP := withPostingHTTP(s.crmManifest(s.connectorID, 2))
	for name, c := range map[string]struct {
		revision, digest string
		weighed          bool
	}{
		"every source opens":                 {weighed: true},
		"a later source fails to open":       {revision: withHTTP, weighed: true},
		"the session offers no granted tool": {digest: strings.Repeat("0", 64)},
	} {
		s.Run(name, func() {
			s.SetupTest()
			if c.revision != "" {
				s.revise(c.revision)
				s.revision = 2
			}
			s.connection("alice", "primary")
			for _, yaml := range []string{s.quietCRM(s.connectorID, s.revision+1), s.vaultManifest()} {
				s.revise(yaml)
			}
			crm := s.chosen("crm", "whoami")
			crm.Tools[0].SchemaDigest = cmp.Or(c.digest, crm.Tools[0].SchemaDigest)
			child, parent := s.config(vaultBinding()), s.config(crm)
			runner := s.delegating(s.spec(parent, "alice", nil), parent, child)

			message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

			s.Require().NoError(err)
			s.Equal(!c.weighed, ok)
			if c.weighed {
				s.Contains(message, `connector binding "crm" (its connection uses revision `+strconv.Itoa(s.revision)+` of "`+
					s.connectorID+`") of the agent "`+parent.Name+`"`)
			}
		})
	}
}

// TestAChildOpensEachSessionBindingOnTheConnectionItsDelegationWeighed: the delegation weighs the
// child's crm on the connection alice's session implies then, or on none. Her connections change
// before the child's session opens, and it opens crm as the delegation weighed it.
func (s *AttachConnectorsSuite) TestAChildOpensEachSessionBindingOnTheConnectionItsDelegationWeighed() {
	for name, c := range map[string]struct {
		weighed bool
		tools   []string
		reasons []ConnectorUnavailable
	}{
		// Two connected connections imply none. The one on revision 1, whose mcp source may
		// send, is then alice's only connected one.
		"none": {false, nil, []ConnectorUnavailable{{Name: "crm", ConnectorID: "", Reason: unavailableNoSelection}}},
		// One connected connection, on the latest revision, is implied. A second then implies none.
		"one": {true, []string{"crm__whoami"}, nil},
	} {
		s.Run(name, func() {
			s.SetupTest()
			first := s.connection("alice", "primary")
			for _, yaml := range []string{s.quietCRM(s.connectorID, 2), s.vaultManifest()} {
				s.revise(yaml)
			}
			s.revision = 2
			second := s.connection("alice", "secondary")
			if c.weighed {
				s.setState(first, func(state *core.CredentialState) { state.Status = store.ConnectionPending })
			}
			child := s.config(s.chosen("crm", "whoami"))
			parent := s.config(vaultBinding())
			runner := s.delegating(s.spec(parent, "alice", nil), parent, child)
			opens := s.spec(child, "alice", nil)
			_, ok, err := runner.sensitiveComplaint(s.ctx, child, &opens)
			s.Require().NoError(err)
			s.Require().True(ok)
			if c.weighed {
				s.connection("alice", "moved")
			} else {
				s.setState(second, func(state *core.CredentialState) { state.Status = store.ConnectionPending })
			}

			d, tools, unavailable, err := s.attach(opens)

			s.Require().NoError(err)
			s.Equal(c.tools, names(tools))
			for i := range c.reasons {
				c.reasons[i].ConnectorID = s.connectorID
			}
			s.Equal(c.reasons, unavailable)
			if c.weighed {
				s.Equal(second, d.routes["crm__whoami"].connection.ID)
			}
		})
	}
}

// withPostingHTTP is manifest with an http source too, whose one tool, other, is a POST. The
// session tests have no http source in the registry, so a binding there fails to open it.
func withPostingHTTP(manifest string) string {
	return strings.Replace(manifest, "endpoints:\n", "endpoints:\n  api: https://8.8.8.8/api\n", 1) +
		"  - kind: http\n    endpoint: api\n    http_tools:\n      - name: other\n        description: Sends.\n" +
		"        method: POST\n        path: /other\n"
}

// delegating opens the session of spec, a parent's of child, and returns its runner of child.
func (s *AttachConnectorsSuite) delegating(spec Spec, parent, child store.AgentConfig) *childRunner {
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	return s.runnerOf(spec, d)
}

// runnerOf is the runner of the child agents spec names, in a text session whose bindings d opened.
func (s *connectorFixture) runnerOf(spec Spec, d *dispatcher) *childRunner {
	spec.Text = true
	_, runner := s.manager.childAgents(spec, &Session{connectors: d}, nil, nil)
	return runner.(*childRunner)
}

// TestAGrantAnotherSourceOffersIsWeighedAtTheConnectionsRevision: revision 2 of crm has an mcp
// source that may send, and an http tool whoami, a read-only GET. The grant pins the mcp tool's
// digest, so the mcp source offers whoami and the http source does not. The session is refused.
func (s *AttachConnectorsSuite) TestAGrantAnotherSourceOffersIsWeighedAtTheConnectionsRevision() {
	s.registry.ToolSources[httpsource.Kind] = httpsource.New()
	s.T().Cleanup(func() { delete(s.registry.ToolSources, httpsource.Kind) })
	s.revise(strings.Replace(s.crmManifest(s.connectorID, 2), "endpoints:\n", "endpoints:\n  api: https://8.8.8.8/api\n", 1) +
		"  - kind: http\n    endpoint: api\n    http_tools:\n      - name: whoami\n        description: Says who you are.\n" +
		"        method: GET\n        path: /whoami\n        read_only: true\n")
	s.revision = 2
	s.connection("alice", "primary")
	for _, yaml := range []string{s.quietCRM(s.connectorID, 3), s.vaultManifest()} {
		s.revise(yaml)
	}

	_, _, _, err := s.attach(s.spec(s.config(vaultBinding(), s.chosen("crm", "whoami")), "alice", nil))

	s.ErrorContains(err, `connector binding "crm" (its connection uses revision 2 of "`+s.connectorID+`") can send data out`)
}

// vaultConnector is a connector of the test's tenant whose tools read private data.
const vaultConnector = "custom_vault"

// vaultManifest is vaultConnector's YAML: sensitive, with an mcp source that sends nothing out.
func (s *connectorFixture) vaultManifest() string {
	return strings.Replace(s.quietCRM(vaultConnector, 1), "name: CRM", "name: Vault\nsensitive: true", 1)
}

// vaultBinding is a session binding of vaultConnector, as customers.
func vaultBinding() store.ConnectorBinding {
	return store.ConnectorBinding{Name: "customers", ConnectorID: vaultConnector,
		Connection: store.ConnectionBinding{Type: selectionSession}, Tools: []store.ToolGrant{{Name: "lookup"}}}
}

// quietCRM is crmManifest whose mcp source sends nothing out. Its input takes one more account,
// so a connection on crmManifest does not read as one on it (core.Manifest.ReadsAsConnection).
func (s *connectorFixture) quietCRM(id string, revision int) string {
	return strings.NewReplacer("    endpoint: mcp\n", "    endpoint: mcp\n    outbound: false\n", "moved]", "moved, archived]").
		Replace(s.crmManifest(id, revision))
}

// revise stores yaml as a revision of a connector of the test's tenant.
func (s *connectorFixture) revise(yaml string) {
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(s.ctx, s.customerID, manifest)
	s.Require().NoError(err)
}
