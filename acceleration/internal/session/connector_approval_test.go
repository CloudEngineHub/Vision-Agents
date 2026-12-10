//go:build integration

package session

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectorApprovalSuite is a call of a tool its binding's require_approval names: the
// dispatcher holds it until the session's user answers on its step, and sends it only once
// they allow it. The conversation and the socket are run end to end in the api package
// (connector_approvals_test.go); here the dispatcher is handed the conversation's hooks, which
// ask alice for the command "command-1".
type ConnectorApprovalSuite struct {
	connectorFixture
	mu sync.Mutex
	// asked are the questions shown on calls' steps, shown the arguments shown with them,
	// settled how each was settled, and stopped the calls whose reply was stopped, by call id.
	asked   map[string]persistent.ToolApproval
	shown   map[string]string
	settled map[string]agent.ToolApprovalDecided
	stopped map[string]bool
}

func TestConnectorApprovalSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ConnectorApprovalSuite))
}

func (s *ConnectorApprovalSuite) SetupTest() {
	s.connectorFixture.SetupTest()
	s.asked, s.shown, s.settled, s.stopped = map[string]persistent.ToolApproval{}, map[string]string{},
		map[string]agent.ToolApprovalDecided{}, map[string]bool{}
}

func (s *ConnectorApprovalSuite) TestACallIsSentOnlyOnceTheUserAllowsIt() {
	d, connection := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Never(func() bool { return len(answer) > 0 }, 200*time.Millisecond, 20*time.Millisecond, "it waits for the person")
	s.Zero(s.provider.calls("primary"), "nothing reached the provider before they answered")
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.Equal("primary", got.said)
	s.Equal(persistent.ToolApproval{Title: "Allow crm to run whoami?"}, *s.questionOf("call-1"))
	s.Equal(agent.ToolApprovalDecided{ID: "call-1", Allowed: true}, s.settledOf("call-1"))
	s.Equal(1, s.provider.calls("primary"))
	s.Empty(s.rows(connection)[0].ErrorType)
}

// TestACallStillWaitingWhenItsTestEndsIsJoined: a test that fails while its call waits for
// the person must not leave the call running, where its late invocation record would meet
// the closed queue of the fixture's cleanup.
func (s *ConnectorApprovalSuite) TestACallStillWaitingWhenItsTestEndsIsJoined() {
	d, _ := s.holding("whoami")
	var answer chan answered

	s.Run("the test that starts the call", func() {
		answer = s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
		s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	})

	s.Len(answer, 1, "the call was still running when its test ended")
}

func (s *ConnectorApprovalSuite) TestADeclinedCallIsNotSentAndTheModelIsTold() {
	d, connection := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, "Not now"))
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.JSONEq(`{"status":"declined","message":"The user declined crm__whoami, so it was not run. Do not call it again unless they ask."}`, got.said)
	s.Equal(agent.ToolApprovalDecided{ID: "call-1", Summary: "Not now"}, s.settledOf("call-1"))
	s.Zero(s.provider.calls("primary"))
	row := s.rows(connection)[0]
	s.Equal(store.InvocationDenied, row.ErrorType)
	s.Equal("the person declined the call", row.ErrorMessage)
}

// The line of a call the user declined names its connector and says it was refused: the report
// is kept on the call's own context.
func (s *ConnectorApprovalSuite) TestADeclinedCallIsReportedToTheAgent() {
	d, _ := s.holding("whoami")
	ctx, report := agent.WithToolReport(s.ctx)

	answer := s.callInBackground(ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, "Not now"))
	s.answerOf(answer)

	s.Equal(agent.ToolReport{Connector: s.connectorID, ErrorCode: store.InvocationDenied, Error: "the person declined the call", Refused: true}, *report)
}

// A call allowed after its connector was unbound is refused at the recheck, and its line
// says so under the connector it was meant for.
func (s *ConnectorApprovalSuite) TestACallUnboundWhileItWaitsIsReportedToTheAgent() {
	d, _ := s.holding("whoami")
	config, err := s.store.AgentConfigs.Get(s.ctx, s.customerID, d.spec.ConfigID)
	s.Require().NoError(err)
	ctx, report := agent.WithToolReport(s.ctx)

	answer := s.callInBackground(ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.rebind(config)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.answerOf(answer)

	s.Equal(s.connectorID, report.Connector)
	s.Equal(store.InvocationDenied, report.ErrorCode)
	s.Contains(report.Error, "the agent config no longer binds it")
}

// An answer is matched on the call and on the command its reply answers, so an answer for
// another command, or for a call that is not held, moves nothing; and a call is answered once.
func (s *ConnectorApprovalSuite) TestAnAnswerNamingAnotherCommandOrCallIsRefused() {
	d, _ := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)

	s.Error(d.answerApproval("call-1", "command-2", anyone, true, ""), "another command")
	s.Error(d.answerApproval("call-1", "", anyone, true, ""), "no command")
	s.Error(d.answerApproval("call-2", "command-1", anyone, true, ""), "a call that is not held")
	s.Never(func() bool { return len(answer) > 0 }, 200*time.Millisecond, 20*time.Millisecond, "still waiting")
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, ""))
	s.Error(d.answerApproval("call-1", "command-1", anyone, true, ""), "answered already")
	s.Contains(s.answerOf(answer).said, `"status":"declined"`)
	s.Zero(s.provider.calls("primary"))
}

// Nobody answered within the wait, ten minutes in production: the call is declined, its step
// says so, and the model is told.
func (s *ConnectorApprovalSuite) TestACallNobodyAllowsInTimeIsDeclined() {
	d, connection := s.holding("whoami")
	d.approvals.wait = 300 * time.Millisecond

	got := s.answerOf(s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}"))

	s.Require().NoError(got.err)
	s.JSONEq(`{"status":"declined","message":"Nobody allowed crm__whoami in time, so it was declined and not run. Tell the user, and that they can ask again."}`, got.said)
	s.Equal(agent.ToolApprovalDecided{ID: "call-1", Summary: "Not allowed in time"}, s.settledOf("call-1"))
	s.Zero(s.provider.calls("primary"))
	s.Equal("the person did not answer in time", s.rows(connection)[0].ErrorMessage)
}

// A session with no conversation, such as a headless run, has nobody to ask: the call is
// refused at once, recorded as declined.
func (s *ConnectorApprovalSuite) TestACallWithNobodyToAskIsRefusedAtOnce() {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	binding.RequireApproval = []string{"whoami"}
	d, _, _, err := s.attach(s.spec(s.config(binding), "alice", nil))
	s.Require().NoError(err)

	said, err := s.call(d, "crm__whoami", "{}")

	s.Require().NoError(err)
	s.JSONEq(`{"status":"unavailable","message":"crm__whoami runs only once the user allows it, and nobody can be asked here, so it was not run. Tell the user it needs their approval in a chat of their own."}`, said)
	s.Zero(s.provider.calls("primary"))
	row := s.rows(connection)[0]
	s.Equal(store.InvocationDenied, row.ErrorType)
	s.Equal("no person can approve the call in this session", row.ErrorMessage)
}

// The conversation cannot ask the session's user, as in a shared chat or a reply to an MCP
// event: refused at once too.
func (s *ConnectorApprovalSuite) TestACallTheConversationCannotAskAboutIsRefusedAtOnce() {
	binding := s.fixed("crm", s.connection("", "primary"), "whoami")
	binding.RequireApproval = []string{"whoami"}
	d := s.asking(s.config(binding), "bob")

	said, err := s.call(d, "crm__whoami", "{}")

	s.Require().NoError(err)
	s.Contains(said, `"status":"unavailable"`)
	s.Zero(s.provider.calls("primary"))
}

// An interruption ends the wait, whatever the binding's policy: the call was never sent.
func (s *ConnectorApprovalSuite) TestATurnThatEndsStopsTheWait() {
	d, connection := s.holdingWith(func(binding *store.ConnectorBinding) {
		binding.Policy = &store.BindingPolicy{OnInterrupt: store.InterruptWait}
	}, "whoami")
	turn, end := context.WithCancel(s.ctx)
	defer end()

	answer := s.callInBackground(turn, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	end()
	got := s.answerOf(answer)

	s.ErrorIs(got.err, context.Canceled)
	s.Zero(s.provider.calls("primary"))
	s.Equal(store.InvocationClientTimeout, s.rows(connection)[0].ErrorType)
	s.Error(d.answerApproval("call-1", "command-1", anyone, true, ""), "the call no longer waits")
}

// The reply ended and left the call running, as an interruption that lets tools finish does
// (agent.stopTools). The call stops waiting by itself, and is not run for nobody.
func (s *ConnectorApprovalSuite) TestAStoppedReplysCallStopsWaiting() {
	d, _ := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.stop("call-1")
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"stopped"`)
	s.Zero(s.provider.calls("primary"))
}

// An allow that comes after the reply was stopped runs nothing either.
func (s *ConnectorApprovalSuite) TestAnAllowAfterTheReplyStoppedRunsNothing() {
	d, connection := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.stop("call-1")
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	got := s.answerOf(answer)

	s.Contains(got.said, `"status":"stopped"`)
	s.Zero(s.provider.calls("primary"))
	s.Equal("the reply ended before the person answered", s.rows(connection)[0].ErrorMessage)
	s.Empty(s.settledOf("call-1").ID, "the ended reply settles its own step")
}

// A tool the binding grants and require_approval does not name is sent at once.
func (s *ConnectorApprovalSuite) TestAToolTheListDoesNotNameIsSentAtOnce() {
	d, _ := s.holding("echo")

	said, err := s.call(d, "crm__whoami", "{}")

	s.Require().NoError(err)
	s.Equal("primary", said)
	s.Nil(s.questionOfAny(), "nobody was asked")
}

func (s *ConnectorApprovalSuite) TestAPatternHoldsTheToolsItMatches() {
	d, _ := s.holding("who*")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)
}

// Approval written into the config while a session runs holds that session's next call, as
// the config is read again before every call (recheck).
func (s *ConnectorApprovalSuite) TestApprovalAddedToTheConfigHoldsTheNextCall() {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	config := s.config(binding)
	d := s.asking(config, "alice")
	binding.RequireApproval = []string{"whoami"}
	s.rebind(config, binding)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Zero(s.provider.calls("primary"))
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, ""))
	s.Contains(s.answerOf(answer).said, `"status":"declined"`)
}

// approvalAddedAfterOpen is alice's session of a config whose binding has no approval when it
// opens and gains it after, with the caller's kind set to kind and permissions to checker.
func (s *ConnectorApprovalSuite) approvalAddedAfterOpen(kind auth.Kind, checker *permission.Checker) (*dispatcher, string) {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	config := s.config(binding)
	d := s.asking(config, "alice")
	d.spec.CallerKind, d.approvals.permissions = kind, checker
	d.spec.Origin = OriginOf(d.spec.Caller.ServerSide, d.spec.CallerKind)
	binding.RequireApproval = []string{"whoami"}
	s.rebind(config, binding)
	return d, connection
}

// A guest cannot answer approvals, so a tool that gains approval after its session opened is answered at once
// and never waits out approvalWait. This holds for a guest the router minted, a scheduled run of a guest's task
// (its turn has a server-side sender), and the router's session for a person on a texting line.
func (s *ConnectorApprovalSuite) TestACallerThatMayNotApproveIsAnsweredAtOnce() {
	for name, caller := range map[string]struct {
		kind                      auth.Kind
		guest, serverSide, router bool
		sender                    *routing.Caller
	}{
		"guest": {kind: auth.KindGuest}, "anonymous": {kind: auth.KindAnonymous},
		"minted guest": {kind: auth.KindAuthenticated, guest: true}, "run of a guest's task": {kind: auth.KindGuest, serverSide: true},
		"turn of a run of a guest's task": {kind: auth.KindGuest, serverSide: true,
			sender: &routing.Caller{UserID: "alice", ServerSide: true, Guest: true}},
		"the router's session for a guest on a texting line": {kind: auth.KindGuest, router: true},
	} {
		s.Run(name, func() {
			d, connection := s.approvalAddedAfterOpen(caller.kind, testPermissions)
			d.spec.Caller.Guest, d.spec.Caller.ServerSide = caller.guest, caller.serverSide
			d.spec.Origin = OriginOf(caller.serverSide, caller.kind)
			if caller.router {
				d.spec.Origin = OriginRouter
			}
			d.approvals.wait = time.Minute
			ctx := s.ctx
			if caller.sender != nil {
				ctx = agent.WithSender(ctx, *caller.sender)
			}

			parts, err := d.Run(ctx, llm.ToolCall{ID: "call-" + name, Name: "crm__whoami", Arguments: "{}"})

			s.Require().NoError(err)
			s.JSONEq(`{"status":"unavailable","message":"crm__whoami runs only once the user allows it, and this user may not allow it, so it was not run. Do not call it again. Tell the user it cannot be used in this chat."}`, llm.TextOf(parts))
			s.Empty(s.questionOfAny(), "nobody was asked")
			s.Zero(s.provider.calls("primary"))
			row := s.rows(connection)[0]
			s.Equal(store.InvocationDenied, row.ErrorType)
			s.Equal("declined: the caller may not approve", row.ErrorMessage)
		})
	}
}

// These callers can answer, so their call waits: a signed-in user, the backend, a scheduled run of a signed-in
// user's task, a session the router opened (no caller kind), and the router's session for a signed-in person.
func (s *ConnectorApprovalSuite) TestACallerThatMayApproveStillWaits() {
	for name, caller := range map[string]struct {
		kind       auth.Kind
		serverSide bool
		origin     Origin
	}{
		"signed in": {auth.KindAuthenticated, false, OriginDevice}, "backend": {auth.KindServer, true, OriginBackend},
		"run of a signed-in user's task": {auth.KindAuthenticated, true, OriginScheduledRun}, "router": {"", false, OriginRouter},
		"the router's session for a signed-in person on a texting line": {auth.KindAuthenticated, false, OriginRouter},
	} {
		s.Run(name, func() {
			d, _ := s.approvalAddedAfterOpen(caller.kind, testPermissions)
			d.spec.Caller.ServerSide, d.spec.Origin = caller.serverSide, caller.origin
			callID := "call-" + name

			answer := s.callInBackground(s.ctx, d, callID, "crm__whoami", "{}")

			s.Require().Eventually(func() bool { return s.questionOf(callID) != nil }, 5*time.Second, 10*time.Millisecond)
			s.NoError(d.answerApproval(callID, "command-1", anyone, true, ""))
			s.Equal("primary", s.answerOf(answer).said)
		})
	}
}

// chatChannelSession is the router's session for a Chat channel. Its writer, bob, has the given kind, and a binding
// gained approval after the session opened. The session has no caller, so bob's kind comes only from ForPerson, and
// the approval asks bob.
func (s *ConnectorApprovalSuite) chatChannelSession(kind auth.Kind) *dispatcher {
	d, _ := s.approvalAddedAfterOpen("", testPermissions)
	d.spec.Caller, d.spec.CallerKind, d.spec.Origin = routing.Caller{}, "", OriginRouter
	d.spec.ForPerson(kind)
	asks := d.approvals.await
	d.approvals.await = func(_, callID, arguments string, approval persistent.ToolApproval) (string, string, bool) {
		command, _, asked := asks("alice", callID, arguments, approval)
		return command, "bob", asked
	}
	return d
}

// A Chat guest or anonymous writer cannot answer approvals, so their call is answered at once and nobody is asked.
func (s *ConnectorApprovalSuite) TestAChatWriterThatMayNotApproveIsAnsweredAtOnce() {
	for _, kind := range []auth.Kind{auth.KindGuest, auth.KindAnonymous} {
		s.Run(string(kind), func() {
			d := s.chatChannelSession(kind)
			d.approvals.wait = time.Minute

			parts, err := d.Run(s.ctx, llm.ToolCall{ID: "call-" + string(kind), Name: "crm__whoami", Arguments: "{}"})

			s.Require().NoError(err)
			s.Contains(llm.TextOf(parts), "this user may not allow it")
			s.Empty(s.questionOfAny(), "nobody was asked")
			s.Zero(s.provider.calls("primary"))
		})
	}
}

// A signed-in Chat writer can answer, so they are asked, and the call runs once they allow it.
func (s *ConnectorApprovalSuite) TestASignedInChatWriterIsAskedAndTheCallRunsOnceTheyAllowIt() {
	d := s.chatChannelSession(auth.KindAuthenticated)

	answer := s.callInBackground(s.ctx, d, "call-bob", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-bob") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-bob", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)
}

// backendsSession is the session alice's backend opened for her, whose binding needed approval
// when it opened, with its permissions checked by checker.
func (s *ConnectorApprovalSuite) backendsSession(checker *permission.Checker) *dispatcher {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	binding.RequireApproval = []string{"whoami"}
	d := s.asking(s.config(binding), "alice")
	d.spec.CallerKind, d.spec.Caller.ServerSide, d.approvals.permissions = auth.KindServer, true, checker
	d.spec.Origin = OriginOf(d.spec.Caller.ServerSide, d.spec.CallerKind)
	return d
}

// A guest can send a turn into a session its backend opened for its user id. The guest cannot
// answer approvals, so a call of that turn is answered at once, though the session's caller could
// answer.
func (s *ConnectorApprovalSuite) TestAGuestsTurnOnItsBackendsSessionIsAnsweredAtOnce() {
	for name, sender := range map[string]routing.Caller{
		"guest":     {UserID: "alice", Verified: true, Guest: true},
		"anonymous": {UserID: "alice"},
	} {
		s.Run(name, func() {
			d := s.backendsSession(testPermissions)
			d.approvals.wait = time.Minute

			parts, err := d.Run(agent.WithSender(s.ctx, sender), llm.ToolCall{ID: "call-" + name, Name: "crm__whoami", Arguments: "{}"})

			s.Require().NoError(err)
			s.Contains(llm.TextOf(parts), "this user may not allow it")
			s.Empty(s.questionOfAny(), "nobody was asked")
			s.Zero(s.provider.calls("primary"))
		})
	}
}

// The control: on the same session the backend's own turn, a scheduled turn and a signed-in
// user's turn still wait, since each of them can answer. The backend's turn waits on a session its
// guest opened too: the backend sends for the guest's user id, but it can answer.
func (s *ConnectorApprovalSuite) TestOtherTurnsOnTheBackendsSessionStillWait() {
	for name, turn := range map[string]struct {
		sender      routing.Caller
		guestOpened bool
	}{
		"backend":                        {sender: routing.Caller{UserID: "alice", ServerSide: true, Verified: true}},
		"scheduled":                      {sender: routing.Caller{UserID: "alice", ServerSide: true, Guest: true}},
		"signed in":                      {sender: routing.Caller{UserID: "alice", Verified: true}},
		"backend on its guest's session": {sender: routing.Caller{UserID: "alice", ServerSide: true, Verified: true}, guestOpened: true},
	} {
		s.Run(name, func() {
			d := s.backendsSession(testPermissions)
			if turn.guestOpened {
				d, _ = s.approvalAddedAfterOpen(auth.KindGuest, testPermissions)
			}
			callID := "call-" + name

			answer := s.callInBackground(agent.WithSender(s.ctx, turn.sender), d, callID, "crm__whoami", "{}")

			s.Require().Eventually(func() bool { return s.questionOf(callID) != nil }, 5*time.Second, 10*time.Millisecond)
			s.NoError(d.answerApproval(callID, "command-1", anyone, true, ""))
			s.Equal("primary", s.answerOf(answer).said)
		})
	}
}

// When a guest's session opened, the check already counted the binding that needs approval. Its
// calls are not counted again, so shadow does not overstate what enforce would take out.
func (s *ConnectorApprovalSuite) TestShadowDoesNotCountABindingCheckedWhenTheSessionOpenedAgain() {
	var logged bytes.Buffer
	checker := permission.NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&logged, nil)))
	logged.Reset()
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	binding.RequireApproval = []string{"whoami"}
	d := s.asking(s.config(binding), "alice")
	d.spec.CallerKind, d.approvals.permissions = auth.KindGuest, checker
	d.spec.Origin = OriginOf(d.spec.Caller.ServerSide, d.spec.CallerKind)
	turn := agent.WithSender(s.ctx, routing.Caller{UserID: "alice", Verified: true, Guest: true})

	answer := s.callInBackground(turn, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)
	s.Empty(logged.String())
}

// An incognito session's id is never written down, so the shadow log line about its call leaves
// the id out.
func (s *ConnectorApprovalSuite) TestShadowLogsNoIdForAnIncognitoSession() {
	var logged bytes.Buffer
	checker := permission.NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&logged, nil)))
	d, _ := s.approvalAddedAfterOpen(auth.KindGuest, checker)
	d.spec.ID, d.spec.Incognito = "incognito-session", true
	logged.Reset()

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)
	s.Contains(logged.String(), "would take a feature out of a device's session")
	s.NotContains(logged.String(), "incognito-session")
}

// The manager hands its permission checker to the dispatchers it opens, so a guest's session
// opened through it, whose binding gained approval since, is answered at once with no test
// setting the checker by hand.
func (s *ConnectorApprovalSuite) TestAManagersDispatcherAnswersAGuestsCallAtOnce() {
	s.manager.options.Permissions = testPermissions
	s.T().Cleanup(func() { s.manager.options.Permissions = nil })
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	config := s.config(binding)
	spec := s.spec(config, "alice", nil)
	spec.CallerKind = auth.KindGuest
	spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	d, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	binding.RequireApproval = []string{"whoami"}
	s.rebind(config, binding)

	said, err := s.call(d, "crm__whoami", "{}")

	s.Require().NoError(err)
	s.Contains(said, "this user may not allow it")
	s.Zero(s.provider.calls("primary"))
}

// Shadow lets the guest's call wait for an answer, and counts the refusal that enforce would have made.
func (s *ConnectorApprovalSuite) TestShadowHoldsAGuestsCallAndCountsIt() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.ToolApprove))
	before := testutil.ToFloat64(counted)
	d, _ := s.approvalAddedAfterOpen(auth.KindGuest, shadowPermissions)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)
	s.GreaterOrEqual(testutil.ToFloat64(counted)-before, 1.0)
}

// Approval taken off the config does not free the calls of a session opened with it.
func (s *ConnectorApprovalSuite) TestApprovalTakenOffTheConfigStillHoldsTheSessionsCalls() {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami")
	binding.RequireApproval = []string{"whoami"}
	config := s.config(binding)
	d := s.asking(config, "alice")
	binding.RequireApproval = nil
	s.rebind(config, binding)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, ""))
	s.Contains(s.answerOf(answer).said, `"status":"declined"`)
	s.Zero(s.provider.calls("primary"))
}

// Only the session's own user, or its customer's backend, answers its held call.
func (s *ConnectorApprovalSuite) TestOnlyTheSessionsUserOrItsBackendMayAnswer() {
	d, _ := s.holding("whoami")
	session := &Session{spec: d.spec, connectors: d}

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)

	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "bob", Kind: auth.KindAuthenticated}), ErrApprovalAskedOfAnother, "another user")
	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, Kind: auth.KindAuthenticated}), ErrApprovalAskedOfAnother, "a user naming nobody")
	s.ErrorIs((&Session{spec: d.spec}).AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, Kind: auth.KindServer}), ErrNoApprovalHeld, "a session with no connectors")
	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: "another-customer", UserID: "alice", Kind: auth.KindServer}), ErrNoApprovalHeld, "another customer's backend")
	s.Never(func() bool { return len(answer) > 0 }, 200*time.Millisecond, 20*time.Millisecond, "still waiting")
	s.NoError(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, Kind: auth.KindServer}), "the backend")
	s.Equal("primary", s.answerOf(answer).said)

	again := s.callInBackground(s.ctx, d, "call-2", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-2") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(session.AnswerConnectorApproval("call-2", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAuthenticated}), "the user")
	s.Equal("primary", s.answerOf(again).said)
}

// The session's user is asked as the kind of caller that opened it: a guest or an anonymous
// caller going by alice's id is not her.
func (s *ConnectorApprovalSuite) TestACallerOfAnotherKindGoingByTheUsersIdMayNotAnswer() {
	session := s.holdingAs(auth.KindAuthenticated)

	answer := s.callInBackground(s.ctx, session.connectors, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)

	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindGuest}), ErrApprovalAskedOfAnother, "a guest")
	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAnonymous}), ErrApprovalAskedOfAnother, "an anonymous caller")
	s.NoError(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAuthenticated}), "alice")
	s.Equal("primary", s.answerOf(answer).said)
}

// A guest's own session asks them as a guest: a signed-in user of the same id is not them.
func (s *ConnectorApprovalSuite) TestAGuestAnswersTheCallOfTheirSessionAndAUserOfTheirIdDoesNot() {
	session := s.holdingAs(auth.KindGuest)

	answer := s.callInBackground(s.ctx, session.connectors, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)

	s.ErrorIs(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAuthenticated}), ErrApprovalAskedOfAnother, "a user")
	s.NoError(session.AnswerConnectorApproval("call-1", "command-1", true, "",
		Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindGuest}), "the guest")
	s.Equal("primary", s.answerOf(answer).said)
}

// A session the backend opened in alice's name asks alice, who answers from her own device as
// she reaches the session itself, signed in or as a guest; an anonymous caller naming her does
// not.
func (s *ConnectorApprovalSuite) TestAUserAnswersTheCallOfTheSessionTheirBackendOpenedForThem() {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest} {
		session := s.holdingAs(auth.KindServer)
		id := "call-" + string(kind)

		answer := s.callInBackground(s.ctx, session.connectors, id, "crm__whoami", "{}")
		s.Require().Eventually(func() bool { return s.questionOf(id) != nil }, 5*time.Second, 10*time.Millisecond)

		s.ErrorIs(session.AnswerConnectorApproval(id, "command-1", true, "",
			Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAnonymous}), ErrApprovalAskedOfAnother, "an anonymous caller")
		s.NoError(session.AnswerConnectorApproval(id, "command-1", true, "",
			Owner{CustomerID: s.customerID, UserID: "alice", Kind: kind}), "alice, %s", kind)
		s.Equal("primary", s.answerOf(answer).said)
	}
}

// The writer of the message a reply answers is named by the hook by id alone, which says nothing
// of what kind of caller they are: any verified caller of that id answers for them, and an
// anonymous one naming them does not.
func (s *ConnectorApprovalSuite) TestAVerifiedCallerOfTheWritersIdAnswersTheCallTheirMessageAsked() {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest} {
		session := s.holdingAs(auth.KindAuthenticated)
		asks := session.connectors.approvals.await
		session.connectors.approvals.await = func(owner, callID, arguments string, approval persistent.ToolApproval) (string, string, bool) {
			command, _, asked := asks(owner, callID, arguments, approval)
			return command, "bob", asked
		}
		id := "call-" + string(kind)

		answer := s.callInBackground(s.ctx, session.connectors, id, "crm__whoami", "{}")
		s.Require().Eventually(func() bool { return s.questionOf(id) != nil }, 5*time.Second, 10*time.Millisecond)

		s.ErrorIs(session.AnswerConnectorApproval(id, "command-1", true, "",
			Owner{CustomerID: s.customerID, UserID: "alice", Kind: auth.KindAuthenticated}), ErrApprovalAskedOfAnother, "the session's user")
		s.ErrorIs(session.AnswerConnectorApproval(id, "command-1", true, "",
			Owner{CustomerID: s.customerID, UserID: "bob", Kind: auth.KindAnonymous}), ErrApprovalAskedOfAnother, "an anonymous caller")
		s.NoError(session.AnswerConnectorApproval(id, "command-1", true, "",
			Owner{CustomerID: s.customerID, UserID: "bob", Kind: kind}), "bob, %s", kind)
		s.Equal("primary", s.answerOf(answer).said)
	}
}

// A binding without require_approval sends its call as on base (probe on 29091a59: the
// call answered "primary", reached the provider once, and its row has no error_type).
func (s *ConnectorApprovalSuite) TestABindingWithoutApprovalSendsTheCallAsBefore() {
	connection := s.connection("", "primary")
	d, _, _, err := s.attach(s.spec(s.config(s.fixed("crm", connection, "whoami")), "alice", nil))
	s.Require().NoError(err)

	said, err := s.call(d, "crm__whoami", "{}")

	s.Require().NoError(err)
	s.Equal("primary", said)
	s.Equal(1, s.provider.calls("primary"))
	s.Empty(s.rows(connection)[0].ErrorType)
}

// The step shows the arguments the call would send, so the person sees what they allow.
func (s *ConnectorApprovalSuite) TestTheQuestionCarriesTheCallsArguments() {
	d, _ := s.holding("echo")

	answer := make(chan answered, 1)
	go func() {
		parts, err := d.Run(s.ctx, llm.ToolCall{ID: "call-1", Name: "crm__echo", Arguments: `{"text":"secret plan"}`})
		answer <- answered{said: llm.TextOf(parts), err: err}
	}()
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, false, ""))
	s.answerOf(answer)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.JSONEq(`{"text":"secret plan"}`, s.shown["call-1"])
}

// A person can answer minutes later. The binding taken off the config meanwhile, the allowed
// call is not sent (probe on fe5ed52d: it reached the provider).
func (s *ConnectorApprovalSuite) TestABindingRemovedWhileTheCallWaitsIsNotSent() {
	d, connection := s.holding("whoami")
	config, err := s.store.AgentConfigs.Get(s.ctx, s.customerID, d.spec.ConfigID)
	s.Require().NoError(err)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.rebind(config)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	got := s.answerOf(answer)

	s.Require().Error(got.err)
	s.Contains(got.err.Error(), "the agent config no longer binds it")
	s.Zero(s.provider.calls("primary"))
	s.Equal(store.InvocationDenied, s.rows(connection)[0].ErrorType)
}

// The config deleted while the call waits: the allowed call is not sent either.
func (s *ConnectorApprovalSuite) TestAConfigDeletedWhileTheCallWaitsIsNotSent() {
	d, connection := s.holding("whoami")

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Require().NoError(s.store.AgentConfigs.Delete(s.ctx, s.customerID, d.spec.ConfigID))
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	got := s.answerOf(answer)

	s.Require().Error(got.err)
	s.Contains(got.err.Error(), "the agent config could not be read")
	s.Zero(s.provider.calls("primary"))
	s.Equal(store.InvocationDenied, s.rows(connection)[0].ErrorType)
}

// The person's wait is not the provider's: an allowed call's row counts its latency from the
// answer.
func (s *ConnectorApprovalSuite) TestAnAllowedCallsLatencyLeavesOutTheWait() {
	d, connection := s.holding("whoami")
	const wait = 500 * time.Millisecond

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Never(func() bool { return len(answer) > 0 }, wait, 20*time.Millisecond)
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))
	s.Equal("primary", s.answerOf(answer).said)

	s.Less(s.rows(connection)[0].LatencyMs, wait.Milliseconds())
}

// The reply ends as the answer comes, after the last poll saw the step waiting: the step is
// checked and settled at once, so the allowed call is not sent.
func (s *ConnectorApprovalSuite) TestAReplyThatEndsAsTheAnswerComesRunsNothing() {
	d, _ := s.holding("whoami")
	d.approvals.waits = func(string) bool { return true }

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")
	s.Require().Eventually(func() bool { return s.questionOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.stop("call-1")
	s.NoError(d.answerApproval("call-1", "command-1", anyone, true, ""))

	s.Contains(s.answerOf(answer).said, `"status":"stopped"`)
	s.Zero(s.provider.calls("primary"))
}

// An answer that comes as soon as the question is shown finds the call held.
func (s *ConnectorApprovalSuite) TestAnAnswerAsTheQuestionIsShownFindsTheCall() {
	d, _ := s.holding("whoami")
	shows := d.approvals.await
	taken := make(chan bool, 1)
	d.approvals.await = func(owner, callID, arguments string, approval persistent.ToolApproval) (string, string, bool) {
		commandID, person, asked := shows(owner, callID, arguments, approval)
		go func() { taken <- d.answerApproval(callID, commandID, anyone, true, "") == nil }()
		// Time for the answer to arrive before await returns.
		time.Sleep(100 * time.Millisecond)
		return commandID, person, asked
	}

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__whoami", "{}")

	s.True(<-taken, "the answer found the call")
	s.Equal("primary", s.answerOf(answer).said)
}

// holding is a dispatcher for alice's session of a config binding the app's primary account
// as crm, granting whoami and echo, with require_approval approval, whose conversation asks
// alice on the call's step for command-1, and its connection.
func (s *ConnectorApprovalSuite) holding(approval ...string) (*dispatcher, string) {
	return s.holdingWith(func(*store.ConnectorBinding) {}, approval...)
}

// holdingWith is holding with the binding changed by change.
func (s *ConnectorApprovalSuite) holdingWith(change func(*store.ConnectorBinding), approval ...string) (*dispatcher, string) {
	connection := s.connection("", "primary")
	binding := s.fixed("crm", connection, "whoami", "echo")
	binding.RequireApproval = approval
	change(&binding)
	return s.asking(s.config(binding), "alice"), connection
}

// holdingAs is holding("whoami") as alice's session, opened by a caller of kind.
func (s *ConnectorApprovalSuite) holdingAs(kind auth.Kind) *Session {
	d, _ := s.holding("whoami")
	d.spec.CallerKind = kind
	d.spec.Origin = OriginOf(d.spec.Caller.ServerSide, d.spec.CallerKind)
	return &Session{spec: d.spec, connectors: d}
}

// asking is a dispatcher for user's session of config whose conversation asks only alice, as
// holding's does.
func (s *ConnectorApprovalSuite) asking(config store.AgentConfig, user string) *dispatcher {
	d, _, _, err := s.attach(s.spec(config, user, nil))
	s.Require().NoError(err)
	d.approvals.await = func(owner, callID, arguments string, approval persistent.ToolApproval) (string, string, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if owner != "alice" {
			return "", "", false
		}
		s.asked[callID], s.shown[callID] = approval, arguments
		return "command-1", owner, true
	}
	d.approvals.waits = func(callID string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.waiting(callID)
	}
	d.approvals.decide = func(event agent.ToolApprovalDecided) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.waiting(event.ID) {
			return false
		}
		s.settled[event.ID] = event
		return true
	}
	return d
}

// waiting reports whether the step of callID still waits, as conversation.AwaitsApproval does.
// The caller holds s.mu.
func (s *ConnectorApprovalSuite) waiting(callID string) bool {
	_, asked := s.asked[callID]
	_, over := s.settled[callID]
	return asked && !over && !s.stopped[callID]
}

func (s *ConnectorApprovalSuite) questionOf(callID string) *persistent.ToolApproval {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ok := s.asked[callID]
	if !ok {
		return nil
	}
	return &found
}

func (s *ConnectorApprovalSuite) questionOfAny() map[string]persistent.ToolApproval {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.asked) == 0 {
		return nil
	}
	return s.asked
}

func (s *ConnectorApprovalSuite) settledOf(callID string) agent.ToolApprovalDecided {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settled[callID]
}

func (s *ConnectorApprovalSuite) stop(callID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped[callID] = true
}

// rows are the connection's invocation rows, once the first is written.
func (s *ConnectorApprovalSuite) rows(connection string) []store.ConnectorInvocation {
	var rows []store.ConnectorInvocation
	s.Require().Eventually(func() bool {
		var err error
		rows, err = s.store.ConnectorInvocations.Select(s.ctx, s.customerID, store.InvocationFilter{ConnectionID: connection, Limit: 0, After: nil})
		return err == nil && len(rows) > 0
	}, 5*time.Second, 20*time.Millisecond)
	return rows
}

// anyone lets whoever answers a held call answer it, for a test of the hold rather than of who
// may answer (Session.AnswerConnectorApproval).
func anyone(Owner) bool { return true }
