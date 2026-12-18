//go:build integration

package session

import (
	"context"
	"strings"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// failingRead makes the next query that contains a value fail, as when the database does not
// answer in time, and lets every other query pass.
type failingRead struct {
	value atomic.Pointer[string]
}

func (f *failingRead) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	value := f.value.Load()
	if value == nil || !strings.Contains(event.Query, *value) || !f.value.CompareAndSwap(value, nil) {
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return expired
}

func (*failingRead) AfterQuery(context.Context, *bun.QueryEvent) {}

// failNextRead makes the next query that contains value fail, until the test ends.
func (s *ConnectorLoginSuite) failNextRead(value string) {
	failing := &failingRead{}
	s.store.GlobalDB().AddQueryHook(failing)
	failing.value.Store(&value)
	s.T().Cleanup(func() { failing.value.Store(nil) })
}

// TestALoginWhoseLatestDefinitionsCannotBeReadLogsWhy: the login reads the latest definitions
// again, and that read fails while every other read passes. The login stays waiting and logs why.
func (s *ConnectorLoginSuite) TestALoginWhoseLatestDefinitionsCannotBeReadLogsWhy() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	s.revision = 2
	d, logged := s.openBesideVault(nil)
	s.connection("alice", "primary")
	s.failNextRead(`FROM "connector_definitions" AS "cd"`)

	told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(told, `"status":"authorization_required"`)
	s.Contains(logged.String(), "context deadline exceeded")
}

// TestADelegationWhoseBrokenRevisionsCannotBeReadFails: the delegation weighs the child's crm on
// a connection the child's session could open, which reads whether its revision is marked broken.
// That read fails while every other read passes, and the delegation fails with it.
func (s *ConnectorLoginSuite) TestADelegationWhoseBrokenRevisionsCannotBeReadFails() {
	s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	app := s.connection("", "primary")
	s.revise(s.vaultManifest())
	approved := s.fixed("crm", app, "whoami")
	approved.RequireApproval = []string{"whoami"}
	child, parent := s.config(vaultBinding(), s.fixed("crm", app, "whoami")), s.config(approved)
	spec := s.spec(parent, "alice", nil)
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2))}}))
	runner := s.runnerOf(spec, d)
	s.failNextRead("connector_broken_revisions")

	_, _, err = runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Error(err)
}

// TestADelegationWhoseConnectionIsOnTheLatestRevisionReadsNoBrokenRevisions: the child's crm is on
// the only revision, which is the latest. The delegation asks no question about older revisions,
// so a failed read of the broken revisions does not fail it.
func (s *ConnectorLoginSuite) TestADelegationWhoseConnectionIsOnTheLatestRevisionReadsNoBrokenRevisions() {
	s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 1))}}))
	app := s.connection("", "primary")
	s.revise(s.vaultManifest())
	child, parent := s.config(vaultBinding(), s.fixed("crm", app, "whoami")), s.config(vaultBinding())
	spec := s.spec(parent, "alice", nil)
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	runner := s.runnerOf(spec, d)
	s.failNextRead("connector_broken_revisions")

	_, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Require().NoError(err)
	s.True(ok)
}

// TestADelegationWeighsAChildsBindingOnAUsersConnectionAtTheLatestRevision: the child binds crm
// on a connected connection of alice's, on revision 1, whose mcp source may send. A fixed binding
// opens no user's connection, so the child's session would not open it, and the delegation
// weighs crm at the latest revision, which sends nothing out.
func (s *ConnectorLoginSuite) TestADelegationWeighsAChildsBindingOnAUsersConnectionAtTheLatestRevision() {
	s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	users := s.connection("alice", "primary")
	s.revise(s.vaultManifest())
	child, parent := s.config(vaultBinding(), s.fixed("crm", users, "whoami")), s.config(vaultBinding())
	spec := s.spec(parent, "alice", nil)
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2))}}))
	runner := s.runnerOf(spec, d)

	message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Require().NoError(err)
	s.True(ok, message)
}
