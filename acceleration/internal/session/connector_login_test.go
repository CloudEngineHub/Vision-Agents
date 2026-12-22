//go:build integration

package session

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectorLoginSuite is which session bindings wait for their person to log in in the
// conversation, and what the dispatcher does with one before and after. The consent itself
// is the router's (api.ConnectorConsents), run end to end in the api package's
// ChatLoginsSuite; here a session is handed the consent its router would have begun.
type ConnectorLoginSuite struct {
	connectorFixture
	// begun is the consent the router hands a login, and shown who the conversation showed
	// it to.
	begun Consent
	shown []string
	// begins is how many consents the router began, and requested what each was asked for.
	begins    int
	requested []ConsentRequest
	// steps are the sign-ins the conversation showed on calls' steps, ended how each one's
	// ended, and stopped the calls whose reply was stopped, by call id (held).
	mu      sync.Mutex
	steps   map[string]persistent.Authorization
	ended   map[string]string
	stopped map[string]bool
}

func TestConnectorLoginSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ConnectorLoginSuite))
}

func (s *ConnectorLoginSuite) SetupTest() {
	s.connectorFixture.SetupTest()
	s.begun, s.shown, s.begins, s.requested = Consent{}, nil, 0, nil
	s.steps, s.ended, s.stopped = map[string]persistent.Authorization{}, map[string]string{}, map[string]bool{}
}

// TestWithoutConsentsABindingWithNoSelectionIsLeftOutAsBefore: a deployment with connectors
// off, or a router that has no consents to begin, opens the session as it did before.
func (s *ConnectorLoginSuite) TestWithoutConsentsABindingWithNoSelectionIsLeftOutAsBefore() {
	spec := s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil))

	d, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Empty(tools)
	s.Nil(d.logins)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableNoSelection}}, unavailable)
}

// TestAConfigWithNoBindingsOpensNoDispatcher: consents change nothing for a config that binds
// no connector.
func (s *ConnectorLoginSuite) TestAConfigWithNoBindingsOpensNoDispatcher() {
	d, tools, unavailable, err := s.attachWithConsents(s.persisted(s.spec(s.config(), "alice", nil)))

	s.Require().NoError(err)
	s.Nil(d)
	s.Empty(tools)
	s.Empty(unavailable)
}

// TestOnlyAnOptionalBindingOfTheCallersOwnWaitsForALogin: none chosen or one that needs
// reauthorization waits; every other reason, a required binding, the app's connection and a
// session with no conversation to ask in stay as they were.
func (s *ConnectorLoginSuite) TestOnlyAnOptionalBindingOfTheCallersOwnWaitsForALogin() {
	waits := []string{"crm__list_tools", "crm__call_tool"}
	stale := s.connection("alice", "primary")
	s.setState(stale, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	staleApp := s.connection("", "secondary")
	s.setState(staleApp, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	optional := s.config(s.chosen("crm", "whoami"))
	shared := s.persisted(s.spec(optional, "alice", nil))
	shared.ConversationID = "agent:" + persistent.ThreadChannelPrefix + "0199"
	shared.Thread = true
	unverified := s.persisted(s.spec(optional, "", nil))
	unverified.Caller, unverified.CallerKind = routing.Caller{}, auth.KindServer

	cases := map[string]struct {
		spec   Spec
		offers []string
		reason string
	}{
		"none chosen":           {s.persisted(s.spec(optional, "alice", nil)), waits, unavailableNoSelection},
		"needs reauthorization": {s.persisted(s.spec(optional, "alice", map[string]string{"crm": stale})), waits, unavailableReauthorize},
		"the app's connection":  {s.persisted(s.spec(s.config(s.fixed("crm", staleApp, "whoami")), "alice", nil)), nil, unavailableReauthorize},
		"a shared conversation": {shared, nil, unavailableShared},
		"an unverified caller":  {unverified, nil, unavailableUnverified},
		"no conversation":       {s.spec(optional, "alice", nil), nil, unavailableNoSelection},
	}
	for name, c := range cases {
		_, tools, unavailable, err := s.attachWithConsents(c.spec)

		s.Require().NoError(err, name)
		s.Equal(c.offers, names(tools), name)
		s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: c.reason}}, unavailable, name)
	}
	_, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(required(s.chosen("crm", "whoami"))), "alice", nil)))
	s.ErrorContains(err, `required connector binding "crm" cannot be used (reason "no_selection")`, "a required binding still fails the session")
}

// TestABindingWaitingForALoginKeepsItsPolicy: the two tools a binding offers until its person
// logs in are its own, so its pre_speech and on_interrupt apply to them as to the tools the
// login opens.
func (s *ConnectorLoginSuite) TestABindingWaitingForALoginKeepsItsPolicy() {
	binding := s.chosen("crm", "whoami")
	binding.Policy = &store.BindingPolicy{PreSpeech: "Let me open the CRM.", OnInterrupt: store.InterruptWait}

	d, tools, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(binding), "alice", nil)))

	s.Require().NoError(err)
	s.Equal([]string{"crm__list_tools", "crm__call_tool"}, names(tools))
	for _, name := range names(tools) {
		s.Equal(agent.ToolPolicy{PreSpeech: "Let me open the CRM.", Waits: true}, d.toolPolicy(name), name)
	}
}

// TestALoginOpensTheBindingOnlyForTheConsentItBegan: before the login the tools ask for it;
// a consent the login did not begin, or one for another connection, opens nothing; the one
// it began opens the binding, and its granted tools reach the account through call_tool.
func (s *ConnectorLoginSuite) TestALoginOpensTheBindingOnlyForTheConsentItBegan() {
	mine, other := s.pending("alice", "primary"), s.pending("alice", "secondary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", LaunchURL: "https://router.example/launch", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)
	s.NotContains(asked, s.begun.LaunchURL)
	s.Equal([]string{"alice"}, s.shown, "asked of the caller")

	_, unknown, _ := d.loginFinished(s.ctx, "attempt-bob", mine)
	_, elsewhere, _ := d.loginFinished(s.ctx, "attempt-alice", other)
	still, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.connect(mine, "primary")
	name, finished, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	listed, err := s.call(d, "crm__list_tools", `{}`)
	s.Require().NoError(err)
	_, ungranted := s.call(d, "crm__call_tool", `{"tool":"secret"}`)

	s.False(unknown, "an attempt the login did not begin")
	s.False(elsewhere, "a consent for another connection")
	s.Contains(still, `"status":"authorization_required"`)
	s.True(finished)
	s.Equal("CRM", name)
	s.Equal("primary", said, "the account the login connected")
	s.JSONEq(`{"tools":[{"name":"whoami","description":"Says which account this is.","input_schema":{"type":"object","properties":{}}}]}`, listed)
	s.Error(ungranted, "a tool the grant does not name")
}

// TestACallWaitingForALoginIsReportedAsRefused: until the person logs in, the router answers the
// call with the login and sends nothing. The agent's line must log it as refused, not as a call
// that worked, and with the answer's status only, since its message is for the model.
func (s *ConnectorLoginSuite) TestACallWaitingForALoginIsReportedAsRefused() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	said, report, err := s.reported(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(said, `"status":"authorization_required"`)
	s.Equal(agent.ToolReport{Connector: s.connectorID, ErrorCode: store.InvocationCustomerAuth, Error: authorizationRequired, Refused: true}, report)
}

// TestALoginTheConversationCannotShowIsNotAskedFor: with no reply to show it on, the model is
// told the binding is not available rather than that a button was shown.
func (s *ConnectorLoginSuite) TestALoginTheConversationCannotShowIsNotAskedFor() {
	s.begun = Consent{ConnectionID: "unused", AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "bob", nil)))
	s.Require().NoError(err)
	d.logins.canAsk = func(string) bool { return false }

	said, err := s.call(d, "crm__list_tools", `{}`)

	s.Require().NoError(err)
	s.Contains(said, `"status":"unavailable"`)
	s.Zero(s.begins, "no consent is begun that nobody would see")
	_, finished, _ := d.loginFinished(s.ctx, "attempt-alice", "unused")
	s.False(finished, "nothing was asked, so nothing carries on")
}

// TestALoginFinishedWithoutAHandBackIsPickedUpOnTheNextCall: the consent finished on another
// router, or its hand-back failed, so this session was never told. The next call reads the
// connection, finds it connected, and runs, with no second consent.
func (s *ConnectorLoginSuite) TestALoginFinishedWithoutAHandBackIsPickedUpOnTheNextCall() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)

	s.connect(mine, "primary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
	s.Equal(1, s.begins, "no second consent")
	s.Equal([]string{"alice"}, s.shown, "no second button")
	_, handedBack, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.False(handedBack, "a hand-back that arrives after is not run again")
}

// TestALoginWithNoneChosenOpensOnAnAccountConnectedOutsideTheChat: the session opened before
// the caller had any connection, and they then connected one from their app, with a consent
// their backend began. The next call opens on it, as the session would have had it been
// connected then, and nobody is asked to log in again.
func (s *ConnectorLoginSuite) TestALoginWithNoneChosenOpensOnAnAccountConnectedOutsideTheChat() {
	s.begun = Consent{ConnectionID: "unused", AuthorizationID: "attempt-alice", Name: "CRM"}
	d, tools, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	s.connection("alice", "primary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal([]string{"crm__list_tools", "crm__call_tool"}, names(tools), "it opened waiting for a login")
	s.Equal("primary", said)
	s.Zero(s.begins, "no consent begun")
	s.Empty(s.shown, "no button shown")
}

func (s *ConnectorLoginSuite) TestACallToolWithoutAToolsNameIsToldToTheModelInItsWords() {
	s.begun = Consent{ConnectionID: "unused", AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	s.connection("alice", "primary")

	_, err = s.call(d, "crm__call_tool", `{"arguments":{}}`)

	s.Equal("session: crm__call_tool needs the name of the tool to run", harness.ToolFailure(err))
}

func (s *ConnectorLoginSuite) TestALoginWhoseEndpointIsRefusedLogsWhy() {
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, nil))
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	d.logins.consents = func(context.Context, ConsentRequest) (Consent, error) {
		return Consent{}, &core.EndpointError{Endpoint: "https://crm.example/token", Err: errors.New("the test's reason")}
	}

	said, _ := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.NotContains(said, "the test's reason")
	s.Contains(logged.String(), "that has a DNS record: the test's reason")
}

// refusedWithReason is an error whose message quotes the provider and whose log text is the
// router's own, as an api.APIError with a reason is.
type refusedWithReason struct{}

func (refusedWithReason) Error() string      { return "the provider said: secret-from-the-provider" }
func (refusedWithReason) LoggedText() string { return "the router's own reason" }

func (s *ConnectorLoginSuite) TestAChatConsentRefusedWithAReasonLogsTheReasonNotTheMessage() {
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, nil))
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	d.logins.consents = func(context.Context, ConsentRequest) (Consent, error) {
		return Consent{}, refusedWithReason{}
	}

	s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Contains(logged.String(), "could not begin a consent in the conversation")
	s.Contains(logged.String(), "connector=crm")
	s.Contains(logged.String(), "the router's own reason")
	s.NotContains(logged.String(), "secret-from-the-provider")
}

// TestABeginConsentRetriesWithoutConnectionIDWhenSchemeWasDropped checks that beginConsent retries
// once with no connection ID, keeps ReturnURL, and refreshes connectedBefore from the replacement connection.
func (s *ConnectorLoginSuite) TestABeginConsentRetriesWithoutConnectionIDWhenSchemeWasDropped() {
	old := s.pending("alice", "primary")
	other := s.connection("alice", "secondary")
	// Set ConnectedAt on other so refreshing connectedBefore when switching from old is tested.
	s.setState(other, func(state *core.CredentialState) { state.ConnectedAt = time.Now().UTC() })
	// A second connected account keeps impliedSelection from opening crm before the login runs.
	s.connection("alice", "third")
	const returnTo, sessionID = "https://session.example/done", "session-retry"
	var requested []ConsentRequest
	dropOld := false
	spec := s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil))
	spec.ReturnURL, spec.ID = returnTo, sessionID
	d, _, _, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		requested = append(requested, req)
		if !dropOld {
			return Consent{ConnectionID: old, AuthorizationID: "attempt-old", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		}
		if req.ConnectionID == old {
			return Consent{}, ErrAuthSchemeRemoved
		}
		return Consent{ConnectionID: other, AuthorizationID: "attempt-other", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
	}

	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	d.loginEndedWithout("attempt-old", old, persistent.AuthorizationFailed)
	dropOld = true

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	still, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.setState(other, func(state *core.CredentialState) { state.ConnectedAt = time.Now().UTC().Add(time.Second) })
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal([]ConsentRequest{
		{CustomerID: s.customerID, ConnectorID: s.connectorID, UserID: "alice", UserKind: auth.KindAuthenticated, SessionID: sessionID, ConnectionID: "", ReturnURL: returnTo},
		{CustomerID: s.customerID, ConnectorID: s.connectorID, UserID: "alice", UserKind: auth.KindAuthenticated, SessionID: sessionID, ConnectionID: old, ReturnURL: returnTo},
		{CustomerID: s.customerID, ConnectorID: s.connectorID, UserID: "alice", UserKind: auth.KindAuthenticated, SessionID: sessionID, ConnectionID: "", ReturnURL: returnTo},
		{CustomerID: s.customerID, ConnectorID: s.connectorID, UserID: "alice", UserKind: auth.KindAuthenticated, SessionID: sessionID, ConnectionID: other, ReturnURL: returnTo},
	}, requested)
	s.Contains(asked, `"status":"authorization_required"`)
	s.Contains(still, `"status":"authorization_required"`, "a replacement connected earlier must still be reconnected")
	s.Equal("secondary", said)
	s.Equal(other, d.logins.byAlias["crm"].connectionID)
}

// TestABeginConsentDoesNotRetryOtherErrorsOrEmptyConnectionID checks that only ErrAuthSchemeRemoved
// on a saved connection ID triggers a retry.
func (s *ConnectorLoginSuite) TestABeginConsentDoesNotRetryOtherErrorsOrEmptyConnectionID() {
	old := s.connection("alice", "primary")
	s.setState(old, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	var requested []string
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": old})))
	s.Require().NoError(err)
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		requested = append(requested, req.ConnectionID)
		return Consent{}, errors.New("other failure")
	}

	told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(told, `"status":"unavailable"`)
	s.Equal([]string{old}, requested)

	requested = nil
	d, _, _, err = s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		requested = append(requested, req.ConnectionID)
		return Consent{}, ErrAuthSchemeRemoved
	}

	told, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(told, `"status":"unavailable"`)
	s.Equal([]string{""}, requested)
}

// failFirstQueryHook fails the first left queries whose SQL contains needle with context.DeadlineExceeded.
type failFirstQueryHook struct {
	needle atomic.Pointer[string]
	left   atomic.Int64
}

func (h *failFirstQueryHook) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	needle := h.needle.Load()
	if needle == nil || !strings.Contains(event.Query, *needle) || h.left.Add(-1) < 0 {
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return expired
}

func (*failFirstQueryHook) AfterQuery(context.Context, *bun.QueryEvent) {}

// TestABeginConsentDoesNotSwitchWhenReadingReplacementConnectionFails checks that a failed Get
// leaves l unchanged and prevents openConnected from opening an already-connected replacement.
func (s *ConnectorLoginSuite) TestABeginConsentDoesNotSwitchWhenReadingReplacementConnectionFails() {
	own, err := store.Open(os.Getenv("ROUTER_POSTGRES_DSN"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	hook := &failFirstQueryHook{}
	own.GlobalDB().AddQueryHook(hook)

	old := s.pending("alice", "primary")
	other := s.connection("alice", "secondary")
	s.setState(other, func(state *core.CredentialState) { state.ConnectedAt = time.Now().UTC() })
	s.connection("alice", "third")

	manager := s.managerWith(fixtureRequestTimeout)
	manager.options.Store = own
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	phase := "first"
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		switch phase {
		case "first":
			return Consent{ConnectionID: old, AuthorizationID: "attempt-old", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		case "switch":
			if req.ConnectionID == old {
				return Consent{}, ErrAuthSchemeRemoved
			}
			return Consent{ConnectionID: other, AuthorizationID: "attempt-other", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		default:
			return Consent{}, ErrAuthSchemeRemoved
		}
	}

	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	d.loginEndedWithout("attempt-old", old, persistent.AuthorizationFailed)

	phase = "switch"
	hook.left.Store(1)
	hook.needle.Store(&other)
	told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(told, `"status":"unavailable"`)
	s.Contains(logged.String(), "could not read the connection for a consent in the conversation")
	s.Len(s.shown, 1, "ask is not called when reading the replacement fails")

	l := d.logins.byAlias["crm"]
	l.mu.Lock()
	s.Equal(old, l.connectionID)
	s.True(l.asked)
	s.Equal([]string{"attempt-old"}, l.begun)
	s.Nil(l.connectedBefore)
	l.mu.Unlock()

	phase = "blocked"
	hook.needle.Store(nil)
	stillUnavailable, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(stillUnavailable, `"status":"unavailable"`, "failed switch must not open replacement without consent")
}

// TestABeginConsentReaskingSameConnectionKeepsConnectedBefore checks that re-asking the same
// connection keeps the original connectedBefore timestamp instead of overwriting it.
func (s *ConnectorLoginSuite) TestABeginConsentReaskingSameConnectionKeepsConnectedBefore() {
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	t1 := t0.Add(time.Second)
	mine := s.connection("alice", "primary")
	s.setState(mine, func(state *core.CredentialState) {
		state.Status = store.ConnectionNeedsReauthorization
		state.ConnectedAt = t0
	})
	s.connection("alice", "secondary")
	s.connection("alice", "third")
	showing := true
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-1", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	d.logins.shows = func(id string) bool { return showing && id == "attempt-1" }

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)

	showing = false
	s.begun.AuthorizationID = "attempt-2"
	again, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(again, `"status":"authorization_required"`)

	s.setState(mine, func(state *core.CredentialState) { state.Status = store.ConnectionConnected })
	still, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(still, `"status":"authorization_required"`, "re-asking must not clear connectedBefore to nil")

	s.setState(mine, func(state *core.CredentialState) {
		state.Status = store.ConnectionNeedsReauthorization
		state.ConnectedAt = t1
	})
	s.begun.AuthorizationID = "attempt-3"
	reasked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(reasked, `"status":"authorization_required"`)

	s.setState(mine, func(state *core.CredentialState) { state.Status = store.ConnectionConnected })
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Equal("primary", said)
}

// TestABeginConsentPreselectedConnectionCapturesConnectedBefore checks that the first ask for a
// pre-selected connection records connectedBefore even though l.connectionID does not change.
func (s *ConnectorLoginSuite) TestABeginConsentPreselectedConnectionCapturesConnectedBefore() {
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	stale := s.connection("alice", "primary")
	s.setState(stale, func(state *core.CredentialState) {
		state.Status = store.ConnectionNeedsReauthorization
		state.ConnectedAt = t0
	})
	s.begun = Consent{ConnectionID: stale, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": stale})))
	s.Require().NoError(err)

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)

	s.setState(stale, func(state *core.CredentialState) { state.Status = store.ConnectionConnected })
	still, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(still, `"status":"authorization_required"`, "a pre-selected connection connected before must wait for a newer timestamp")

	s.setState(stale, func(state *core.CredentialState) { state.ConnectedAt = t0.Add(time.Second) })
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Equal("primary", said)
}

// TestABeginConsentSwitchClearsEarlierAttempts checks that switching to a replacement connection
// clears earlier attempts so unconnected old cards are not marked connected when the replacement connects.
func (s *ConnectorLoginSuite) TestABeginConsentSwitchClearsEarlierAttempts() {
	old := s.pending("alice", "primary")
	other := s.pending("alice", "secondary")
	var marked []string
	dropOld := false
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	d.logins.connected = func(id string) bool {
		marked = append(marked, id)
		return true
	}
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		if !dropOld {
			return Consent{ConnectionID: old, AuthorizationID: "attempt-old", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		}
		if req.ConnectionID == old {
			return Consent{}, ErrAuthSchemeRemoved
		}
		return Consent{ConnectionID: other, AuthorizationID: "attempt-other", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
	}

	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	d.loginEndedWithout("attempt-old", old, persistent.AuthorizationFailed)
	dropOld = true

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)

	s.connect(other, "secondary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Equal("secondary", said)
	s.Equal([]string{"attempt-other"}, marked)
}

// watchAttemptPollHook signals done after two authorization-attempt reads complete once armed.
type watchAttemptPollHook struct {
	armed atomic.Bool
	count atomic.Int64
	once  sync.Once
	done  chan struct{}
}

func (*watchAttemptPollHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (h *watchAttemptPollHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if !h.armed.Load() || !strings.Contains(event.Query, "connector_authorization_attempts") || !strings.Contains(event.Query, "SELECT") {
		return
	}
	if h.count.Add(1) >= 2 {
		h.once.Do(func() { close(h.done) })
	}
}

// TestAWatchConsentDoesNotFlipEndedWithoutAfterSwitchingConnections checks that a stale
// watchConsent poll for an abandoned connection does not set endedWithout after a switch.
func (s *ConnectorLoginSuite) TestAWatchConsentDoesNotFlipEndedWithoutAfterSwitchingConnections() {
	own, err := store.Open(os.Getenv("ROUTER_POSTGRES_DSN"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	hook := &watchAttemptPollHook{done: make(chan struct{})}
	own.GlobalDB().AddQueryHook(hook)

	old := s.pending("alice", "primary")
	other := s.pending("alice", "secondary")
	attemptOld := "attempt-old-" + uuid.NewString()
	s.Require().NoError(own.ConnectorAuthorizationAttempts.Insert(s.ctx, &store.ConnectorAuthorizationAttempt{
		ID: attemptOld, CustomerID: s.customerID, ConnectionID: old, Kind: store.AttemptConsent,
		StateHash: store.AuthorizationStateHash(attemptOld), AttemptSealed: []byte("sealed"), KEKVersion: 1,
		ExpiresAt: time.Now().Add(time.Minute),
	}))

	manager := s.managerWith(fixtureRequestTimeout)
	manager.options.Store = own
	manager.options.Connectors.LoginPoll = 10 * time.Millisecond
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	oldExited := make(chan struct{})
	var closeExit sync.Once
	d.logins.finished = func(_ context.Context, _, connectionID, _ string) {
		if connectionID == old {
			closeExit.Do(func() { close(oldExited) })
		}
	}
	phase := "old"
	var againBegun atomic.Int64
	d.logins.consents = func(_ context.Context, req ConsentRequest) (Consent, error) {
		switch phase {
		case "old":
			return Consent{ConnectionID: old, AuthorizationID: attemptOld, ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		case "switch":
			if req.ConnectionID == old {
				return Consent{}, ErrAuthSchemeRemoved
			}
			return Consent{ConnectionID: other, AuthorizationID: "attempt-other", ExpiresAt: time.Now().Add(-time.Second), Name: "CRM"}, nil
		default:
			againBegun.Add(1)
			return Consent{ConnectionID: other, AuthorizationID: "attempt-other-2", ExpiresAt: time.Now().Add(time.Minute), Name: "CRM"}, nil
		}
	}

	l := d.logins.byAlias["crm"]
	d.offerConsent(s.ctx, l)

	phase = "switch"
	d.logins.shows = func(string) bool { return false }
	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)

	_, err = own.ConnectorAuthorizationAttempts.Consume(s.ctx, attemptOld)
	s.Require().NoError(err)
	hook.armed.Store(true)
	select {
	case <-hook.done:
	case <-time.After(5 * time.Second):
		s.Require().FailNow("timed out waiting for stale watchConsent poll")
	}

	l.mu.Lock()
	ended := l.endedWithout
	l.mu.Unlock()
	s.False(ended)

	phase = "again"
	d.logins.ask = func(string, persistent.ConnectorAuthorization) bool { return false }
	d.offerConsent(s.ctx, l)
	s.Equal(int64(1), againBegun.Load(), "stale watchConsent must not block offering consent for replacement")

	s.connect(old, "primary")
	select {
	case <-oldExited:
	case <-time.After(5 * time.Second):
		s.Require().FailNow("timed out waiting for watchConsent exit")
	}
}

// TestALoginWithNoneChosenStillAsksWhenTheCallerHasTwoAccounts: with two connected, which one
// the session uses is the person's to say, so the login asks rather than picks.
func (s *ConnectorLoginSuite) TestALoginWithNoneChosenStillAsksWhenTheCallerHasTwoAccounts() {
	first := s.connection("alice", "primary")
	s.connection("alice", "secondary")
	s.begun = Consent{ConnectionID: first, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)
	s.Equal(1, s.begins)
}

// TestAReconnectFinishedWithoutAHandBackIsPickedUpOnTheNextCall: the same for a connection
// the caller chose that needed reauthorization.
func (s *ConnectorLoginSuite) TestAReconnectFinishedWithoutAHandBackIsPickedUpOnTheNextCall() {
	stale := s.connection("alice", "primary")
	s.setState(stale, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	s.begun = Consent{ConnectionID: stale, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": stale})))
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)

	s.setState(stale, func(state *core.CredentialState) {
		state.Status, state.ConnectedAt = store.ConnectionConnected, time.Now().UTC()
	})
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
	s.Equal(1, s.begins)
}

// TestASecondCallInTheReplyShowingTheConsentReusesIt: list_tools then call_tool in one reply
// begin one consent; a later reply that no longer shows it begins a fresh one.
func (s *ConnectorLoginSuite) TestASecondCallInTheReplyShowingTheConsentReusesIt() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM",
		ExpiresAt: time.Now().Add(10 * time.Minute)}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	showing := true
	d.logins.shows = func(id string) bool { return showing && id == "attempt-alice" }

	_, err = s.call(d, "crm__list_tools", `{}`)
	s.Require().NoError(err)
	reused, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Equal(1, s.begins)
	s.Contains(reused, `"status":"authorization_required"`)

	showing = false
	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Equal(2, s.begins, "a later reply is shown a consent of its own")
}

// TestAConfigThatDroppedTheBindingBeginsNoConsent: the config is read before a consent begins,
// as before every call.
func (s *ConnectorLoginSuite) TestAConfigThatDroppedTheBindingBeginsNoConsent() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM"}
	config := s.config(s.chosen("crm", "whoami"))
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(config, "alice", nil)))
	s.Require().NoError(err)
	s.rebind(config)

	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(said, `"status":"unavailable"`)
	s.Zero(s.begins)
	s.Empty(s.shown)
}

// TestAConnectionConnectedBeforeOpensOnlyOnceTheChatsConsentConnectsItAnew: the router asks
// on the caller's connection that is connected already (a new chat with no selection, and two
// connected, so none is implied). The session does not use it on its own: only a consent
// since then, a later connected_at, opens it.
func (s *ConnectorLoginSuite) TestAConnectionConnectedBeforeOpensOnlyOnceTheChatsConsentConnectsItAnew() {
	mine := s.connection("alice", "primary")
	s.connection("alice", "secondary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	still, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.setState(mine, func(state *core.CredentialState) { state.ConnectedAt = time.Now().UTC() })
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(asked, `"status":"authorization_required"`)
	s.Contains(still, `"status":"authorization_required"`, "connected before the chat asked is not a consent in it")
	s.Equal("primary", said)
}

// TestAConnectionOnARevisionMarkedBrokenWaitsForALogin: the caller's connection opens while
// its revision is unmarked. Once a later revision of the built-in marks it broken, the binding
// waits for a login as one that needs reauthorization does, and the consent that connects it
// on the latest revision opens it.
func (s *ConnectorLoginSuite) TestAConnectionOnARevisionMarkedBrokenWaitsForALogin() {
	s.connectorID, s.revision = "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	mine := s.connection("alice", "primary")
	spec := s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": mine}))
	_, before, unmarked, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	s.Equal([]string{"crm__whoami"}, names(before), "unmarked, it opens")
	s.Empty(unmarked)

	s.seedCRM(2, brokenRevision1)
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, tools, unavailable, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.setState(mine, func(state *core.CredentialState) { state.DefinitionRevision, state.ConnectedAt = 2, time.Now().UTC() })
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Equal([]string{"crm__list_tools", "crm__call_tool"}, names(tools))
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableReauthorize}}, unavailable)
	s.Contains(asked, `"status":"authorization_required"`)
	s.Require().NoError(err)
	s.Equal("primary", said, "the login's consent moved it to the latest revision")
}

// TestAnImpliedConnectionOnARevisionMarkedBrokenIsTheOneTheLoginReconnects: the caller's one
// connected connection, implied, needs a reconnect. The login asks for that one, not for the
// newest of the caller's connections, which a consent with none named would take.
func (s *ConnectorLoginSuite) TestAnImpliedConnectionOnARevisionMarkedBrokenIsTheOneTheLoginReconnects() {
	s.connectorID, s.revision = "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	mine := s.connection("alice", "primary")
	s.pending("alice", "secondary")
	s.seedCRM(2, brokenRevision1)
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, tools, unavailable, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)

	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal([]string{"crm__list_tools", "crm__call_tool"}, names(tools))
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableReauthorize}}, unavailable)
	s.Contains(asked, `"status":"authorization_required"`)
	s.Require().Len(s.requested, 1)
	s.Equal(mine, s.requested[0].ConnectionID)
}

// TestANoneConnectionThatCannotBeUsedIsRejectedNotAskedToLogIn: a none connection takes no
// consent (begin refuses it), so one on a revision marked broken, or one the resolver
// invalidated, is unavailable as credential_rejected, and the login that waits for it begins no
// consent.
func (s *ConnectorLoginSuite) TestANoneConnectionThatCannotBeUsedIsRejectedNotAskedToLogIn() {
	broken := func(mine string) {
		s.seedCRM(2, brokenRevision1)
	}
	invalidated := func(mine string) {
		s.setState(mine, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	}
	for name, spoil := range map[string]func(string){"a broken revision": broken, "needs reauthorization": invalidated} {
		s.connectorID, s.revision = "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
		s.seedCRM(1, "")
		mine := s.noneConnection("alice", "primary")
		spoil(mine)
		s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
		d, _, unavailable, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": mine})))
		s.Require().NoError(err, name)

		told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

		s.Require().NoError(err, name)
		s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableCredentialRejected}}, unavailable, name)
		s.Contains(told, `"status":"credential_rejected"`, name)
		s.Zero(s.begins, name)
	}
}

// TestAConnectionOnAnOutdatedRevisionStillOpens: a later revision that marks nothing broken
// leaves the connection's binding open.
func (s *ConnectorLoginSuite) TestAConnectionOnAnOutdatedRevisionStillOpens() {
	s.connectorID, s.revision = "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	mine := s.connection("alice", "primary")
	s.seedCRM(2, "")

	_, tools, unavailable, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", map[string]string{"crm": mine})))

	s.Require().NoError(err)
	s.Equal([]string{"crm__whoami"}, names(tools))
	s.Empty(unavailable)
}

// TestALoginIsJudgedAtTheRevisionOfTheConnectionItOpens: the session opened before alice had a
// crm connection, so the rule weighed crm at its latest revision, which sends nothing out. She
// then connects one on revision 1, whose mcp source may send. The login does not open crm on that
// connection, as for any connection the session cannot use, and the call does not run.
func (s *ConnectorLoginSuite) TestALoginIsJudgedAtTheRevisionOfTheConnectionItOpens() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	d, logged := s.openBesideVault(nil)

	s.revision = 1
	s.connection("alice", "primary")
	told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(told, `"status":"authorization_required"`)
	s.Contains(logged.String(), `connector binding \"crm\" (its connection uses revision 1 of \"custom_crm\")`)
}

// TestALoginIsJudgedAgainstTheLatestRevisionNow: the session opened when crm's latest revision 2
// sent nothing out. Revision 3 then says its mcp source may send, and differs from revision 2 in
// nothing else a connection reads. Alice connects on revision 3. The login weighs crm at revision
// 3, which sends out, and does not open it.
func (s *ConnectorLoginSuite) TestALoginIsJudgedAgainstTheLatestRevisionNow() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	d, logged := s.openBesideVault(nil)
	s.revise(strings.Replace(s.quietCRM(s.connectorID, 3), "    outbound: false\n", "", 1))

	s.revision = 3
	s.connection("alice", "primary")
	told, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(told, `"status":"authorization_required"`)
	s.Contains(logged.String(), `connector binding \"crm\"`)
}

// TestAConsentOnAConnectionWhoseRevisionSendsOutDoesNotOpenTheLogin: alice has two connected
// crm connections, so the session implied neither. She consents on a third, on revision 1. The
// login judges that third connection, not one the session would imply.
func (s *ConnectorLoginSuite) TestAConsentOnAConnectionWhoseRevisionSendsOutDoesNotOpenTheLogin() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	s.connection("alice", "primary")
	s.connection("alice", "secondary")
	s.revision = 1
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _ := s.openBesideVault(nil)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)

	s.connect(mine, "primary")
	_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)

	s.False(opened)
}

// TestALoginWhoseConnectionCannotBeReadLogsWhy: the check's read of the consented connection
// fails, here on a cancelled context. The login stays waiting and logs that failure.
func (s *ConnectorLoginSuite) TestALoginWhoseConnectionCannotBeReadLogsWhy() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	s.revision = 1
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, logged := s.openBesideVault(nil)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	cancelled, cancel := context.WithCancel(s.ctx)
	cancel()

	_, opened, _ := d.loginFinished(cancelled, "attempt-alice", mine)

	s.False(opened)
	var lines []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, `msg="a login in the conversation is on a connection the session cannot use"`) {
			lines = append(lines, line)
		}
	}
	s.Require().Len(lines, 1, logged.String())
	s.Contains(lines[0], "context canceled")
}

// TestALoginOnTheLatestRevisionBesideASensitiveConnectorOpens: a connection on the latest
// revision sends nothing out, so the login opens.
func (s *ConnectorLoginSuite) TestALoginOnTheLatestRevisionBesideASensitiveConnectorOpens() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	d, _ := s.openBesideVault(nil)

	s.revision = 2
	s.connection("alice", "primary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
}

// TestALoginOnAnOlderRevisionThatOnlyReadsOpens: revision 1 lists whoami in read_only_tools, so
// a connection on it sends nothing out either, and the login opens.
func (s *ConnectorLoginSuite) TestALoginOnAnOlderRevisionThatOnlyReadsOpens() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1) + "    read_only_tools: [whoami]\n")
	d, _ := s.openBesideVault(nil)

	s.revision = 1
	s.connection("alice", "primary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
}

// TestALoginWeighsTheOtherBindingsOnTheConnectionsTheSessionNamed: notes is on the connection the
// session named, on its latest revision. That connection then needs reauthorization, so alice's
// only connected notes connection is on revision 1, which may send. The login weighs notes on the
// named connection, as the session did, and opens crm.
func (s *ConnectorLoginSuite) TestALoginWeighsTheOtherBindingsOnTheConnectionsTheSessionNamed() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	crm := s.connectorID
	s.connectorID = "custom_notes"
	for _, yaml := range []string{s.crmManifest(s.connectorID, 1), s.quietCRM(s.connectorID, 2)} {
		s.revise(yaml)
	}
	s.revision = 1
	s.connection("alice", "secondary")
	s.revision = 2
	named := s.connection("alice", "primary")
	notes := s.chosen("notes", "whoami")
	s.connectorID = crm
	d, _ := s.openBesideVault(map[string]string{"notes": named}, notes)
	s.setState(named, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })

	s.connection("alice", "primary")
	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
}

// TestADelegationWeighsTheConnectionALoginOpened: alice has two connected crm connections, so the
// parent's session implies neither and crm waits for her login. She consents on a third, on
// revision 1, whose mcp source may send, and the login opens crm there. A delegation to a child
// that binds a sensitive connector is refused.
func (s *ConnectorLoginSuite) TestADelegationWeighsTheConnectionALoginOpened() {
	s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
	s.connection("alice", "primary")
	s.connection("alice", "secondary")
	s.revision = 1
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	child, parent := s.config(vaultBinding()), s.config(s.chosen("crm", "whoami"))
	spec := s.persisted(s.spec(parent, "alice", nil))
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.Require().True(opened)
	runner := s.runnerOf(spec, d)

	message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Require().NoError(err)
	s.False(ok)
	s.Contains(message, `connector binding "crm" (its connection uses revision 1 of "`+s.connectorID+`") of the agent "`+parent.Name+`"`)
}

// TestADelegationWeighsALoginsConnectionOnlyOnceTheLoginOffersOneOfItsTools: as in
// TestADelegationWeighsTheConnectionALoginOpened, alice logs in on a connection on revision 1,
// whose mcp source may send. Her login offers the model none of crm's tools: its open fails at a
// second source the router does not have, or crm grants whoami at a schema the server no longer has. A
// delegation then weighs crm at the latest revision, as before the rule read revisions.
func (s *ConnectorLoginSuite) TestADelegationWeighsALoginsConnectionOnlyOnceTheLoginOffersOneOfItsTools() {
	withHTTP := withPostingHTTP(s.crmManifest(s.connectorID, 1))
	for name, c := range map[string]struct {
		first, digest string
		opened        bool
	}{
		"a login whose open fails":            {first: withHTTP},
		"a login that offers no granted tool": {first: s.crmManifest(s.connectorID, 1), digest: strings.Repeat("0", 64), opened: true},
	} {
		s.Run(name, func() {
			s.sensitiveTenant(c.first)
			s.connection("alice", "primary")
			s.connection("alice", "secondary")
			s.revision = 1
			mine := s.pending("alice", "primary")
			s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
			crm := s.chosen("crm", "whoami")
			crm.Tools[0].SchemaDigest = cmp.Or(c.digest, crm.Tools[0].SchemaDigest)
			child, parent := s.config(vaultBinding()), s.config(crm)
			spec := s.persisted(s.spec(parent, "alice", nil))
			spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
			d, _, _, err := s.attachWithConsents(spec)
			s.Require().NoError(err)
			asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
			s.Require().NoError(err)
			s.Require().Contains(asked, `"status":"authorization_required"`)
			s.connect(mine, "primary")
			_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
			s.Require().Equal(c.opened, opened)
			runner := s.runnerOf(spec, d)

			message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

			s.Require().NoError(err)
			s.True(ok, message)
		})
	}
}

// TestADelegationWeighsAHeldConnectionWhateverItsStatusNow: the parent's session opens crm on
// a connection on revision 1, whose mcp source may send. Then that connection needs
// reauthorization, or revision 1 is marked broken, or the latest revision takes only the other
// owner, and the latest revision sends nothing out. The session keeps crm's tools and calls them
// again once the connection is usable, so a delegation to a child that binds a sensitive
// connector is still refused.
func (s *ConnectorLoginSuite) TestADelegationWeighsAHeldConnectionWhateverItsStatusNow() {
	for name, c := range map[string]struct {
		status, broken, owners string
		app                    bool
	}{
		"needs reauthorization":       {status: store.ConnectionNeedsReauthorization},
		"on a revision marked broken": {status: store.ConnectionConnected, broken: brokenRevision1},
		"a user's connection, and a latest revision that takes only apps": {status: store.ConnectionConnected, owners: "owners: [app]\n"},
		"an app's connection, and a latest revision that takes only users": {status: store.ConnectionConnected, owners: "owners: [user]\n",
			app: true},
	} {
		s.Run(name, func() {
			s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
			s.seedCRM(1, "")
			held, binding := s.connection("alice", "primary"), s.chosen("crm", "whoami")
			if c.app {
				held = s.connection("", "primary")
				binding = s.fixed("crm", held, "whoami")
			}
			s.revise(s.vaultManifest())
			child, parent := s.config(vaultBinding()), s.config(binding)
			spec := s.spec(parent, "alice", nil)
			spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
			d, tools, _, err := s.attach(spec)
			s.Require().NoError(err)
			s.Require().Contains(names(tools), "crm__whoami")
			s.setState(held, func(state *core.CredentialState) { state.Status = c.status })
			s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
				fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2) + c.owners + c.broken)}}))
			runner := s.runnerOf(spec, d)

			message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

			s.Require().NoError(err)
			s.False(ok)
			s.Contains(message, `connector binding "crm" (its connection uses revision 1 of "`+s.connectorID+`") of the agent "`+parent.Name+`"`)
		})
	}
}

// TestADelegationWeighsAChildsBindingOnAHeldConnectionAsTheChildWouldOpenIt: the parent and the
// child both bind crm on the app's connection on revision 1, whose mcp source may send. The parent
// holds every call of whoami for a person's approval, and the child does not. The connection then
// needs reauthorization, so the child's session would not open it, and the delegation weighs the
// child's crm at the latest revision, which sends nothing out.
func (s *ConnectorLoginSuite) TestADelegationWeighsAChildsBindingOnAHeldConnectionAsTheChildWouldOpenIt() {
	s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	app := s.connection("", "primary")
	s.revise(s.vaultManifest())
	approved := s.fixed("crm", app, "whoami")
	approved.RequireApproval = []string{"whoami"}
	child, parent := s.config(vaultBinding(), s.fixed("crm", app, "whoami")), s.config(approved)
	spec := s.spec(parent, "alice", nil)
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, tools, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.Require().Contains(names(tools), "crm__whoami")
	s.setState(app, func(state *core.CredentialState) { state.Status = store.ConnectionNeedsReauthorization })
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2))}}))
	runner := s.runnerOf(spec, d)

	message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Require().NoError(err)
	s.True(ok, message)
}

// TestADelegationWeighsAChildsBindingOnARevisionMarkedBrokenAsTheChildWouldOpenIt: as above, but
// the connection stays connected and revision 1 is marked broken. The parent keeps its tools on
// that revision, and the child's session would not open its binding on it, so the delegation
// weighs the child's crm at the latest revision, which sends nothing out.
func (s *ConnectorLoginSuite) TestADelegationWeighsAChildsBindingOnARevisionMarkedBrokenAsTheChildWouldOpenIt() {
	s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
	s.seedCRM(1, "")
	app := s.connection("", "primary")
	s.revise(s.vaultManifest())
	approved := s.fixed("crm", app, "whoami")
	approved.RequireApproval = []string{"whoami"}
	child, parent := s.config(vaultBinding(), s.fixed("crm", app, "whoami")), s.config(approved)
	spec := s.spec(parent, "alice", nil)
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, tools, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.Require().Contains(names(tools), "crm__whoami")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2) + brokenRevision1)}}))
	runner := s.runnerOf(spec, d)

	message, ok, err := runner.sensitiveComplaint(s.ctx, child, &Spec{})

	s.Require().NoError(err)
	s.True(ok, message)
}

// loginChildCases names the two sessions the login tests run: one offers a child agent, one none.
var loginChildCases = map[string]bool{"a child that binds a sensitive connector": true, "no child agents": false}

// TestALoginWeighsTheChildAgentsTheSessionOffers: alice has two connected crm connections, so the
// parent's session implies neither and crm waits for her login. She consents on a third, on
// revision 1, whose mcp source may send. When the session offers a child that binds a sensitive
// connector, the login does not open crm, since the child's answer may already be in the
// conversation. With no child agents, the login opens crm as before.
func (s *ConnectorLoginSuite) TestALoginWeighsTheChildAgentsTheSessionOffers() {
	for name, offersChild := range loginChildCases {
		s.Run(name, func() {
			s.sensitiveTenant(s.crmManifest(s.connectorID, 1))
			s.connection("alice", "primary")
			s.connection("alice", "secondary")
			s.revision = 1
			mine := s.pending("alice", "primary")
			s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
			child, parent := s.config(vaultBinding()), s.config(s.chosen("crm", "whoami"))
			spec := s.persisted(s.spec(parent, "alice", nil))
			if offersChild {
				spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
			}
			d, _, _, err := s.attachWithConsents(spec)
			s.Require().NoError(err)
			if offersChild {
				_, ok, err := s.runnerOf(spec, d).sensitiveComplaint(s.ctx, child, &Spec{})
				s.Require().NoError(err)
				s.Require().True(ok)
			}
			asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
			s.Require().NoError(err)
			s.Require().Contains(asked, `"status":"authorization_required"`)
			s.connect(mine, "primary")

			_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)

			s.Equal(!offersChild, opened)
		})
	}
}

// TestALoginBesideAGraphThatBreaksTheRuleAtTheLatestRevisionOpens: crm has one revision, whose
// mcp source may send, and the session offers a child that binds a sensitive connector. The
// graph breaks the rule with crm at the latest revision, and each delegation is refused there.
// The login on that revision changes nothing, so it opens crm, with or without the child.
func (s *ConnectorLoginSuite) TestALoginBesideAGraphThatBreaksTheRuleAtTheLatestRevisionOpens() {
	for name, offersChild := range loginChildCases {
		s.Run(name, func() {
			s.customerID = "connectors-" + uuid.NewString()
			for _, yaml := range []string{s.crmManifest(s.connectorID, 1), s.vaultManifest()} {
				s.revise(yaml)
			}
			s.connection("alice", "primary")
			s.connection("alice", "secondary")
			s.revision = 1
			mine := s.pending("alice", "primary")
			s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
			child, parent := s.config(vaultBinding()), s.config(s.chosen("crm", "whoami"))
			spec := s.persisted(s.spec(parent, "alice", nil))
			if offersChild {
				spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
			}
			d, _, _, err := s.attachWithConsents(spec)
			s.Require().NoError(err)
			if offersChild {
				_, ok, err := s.runnerOf(spec, d).sensitiveComplaint(s.ctx, child, &Spec{})
				s.Require().NoError(err)
				s.Require().False(ok, "the graph breaks the rule at the latest revision")
			}
			asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
			s.Require().NoError(err)
			s.Require().Contains(asked, `"status":"authorization_required"`)
			s.connect(mine, "primary")

			_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)

			s.True(opened)
		})
	}
}

// TestALoginWhoseChildConfigCannotBeReadDoesNotOpen: the child agent's stored connectors no longer
// decode when the login finishes, so the graph cannot be read. The login does not open crm, since
// it cannot be judged.
func (s *ConnectorLoginSuite) TestALoginWhoseChildConfigCannotBeReadDoesNotOpen() {
	s.customerID = "connectors-" + uuid.NewString()
	for _, yaml := range []string{s.crmManifest(s.connectorID, 1), s.vaultManifest()} {
		s.revise(yaml)
	}
	s.connection("alice", "primary")
	s.connection("alice", "secondary")
	s.revision = 1
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	child, parent := s.config(vaultBinding()), s.config(s.chosen("crm", "whoami"))
	spec := s.persisted(s.spec(parent, "alice", nil))
	spec.AgentName, spec.Agents = parent.Name, []store.ChildAgent{{Config: child.Name, Tool: "ask"}}
	d, _, _, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	s.runnerOf(spec, d)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	_, err = s.store.GlobalDB().ExecContext(s.ctx, `UPDATE agent_configs SET connectors = '{"x":1}'::jsonb WHERE customer_id = ? AND name = ?`, s.customerID, child.Name)
	s.Require().NoError(err)

	_, opened, _ := d.loginFinished(s.ctx, "attempt-alice", mine)

	s.False(opened)
}

// TestANamedConnectionTheSessionCannotOpenIsNotWeighed: crm is named on alice's connection on
// revision 1, whose mcp source may send, and the latest revision sends nothing out. The session
// cannot open that connection, so it opens without crm, as it did before the rule read
// revisions. A login weighs the connection it opens (TestALoginIsJudgedAtTheRevisionOfTheConnectionItOpens).
func (s *ConnectorLoginSuite) TestANamedConnectionTheSessionCannotOpenIsNotWeighed() {
	for name, c := range map[string]struct {
		status, broken, reason string
	}{
		"needs reauthorization": {status: store.ConnectionNeedsReauthorization, reason: unavailableReauthorize},
		"pending":               {status: store.ConnectionPending, reason: unavailableNotConnected},
		"on a revision marked broken": {status: store.ConnectionConnected, reason: unavailableReauthorize,
			broken: brokenRevision1},
	} {
		s.Run(name, func() {
			s.customerID, s.connectorID, s.revision = "connectors-"+uuid.NewString(), "crm"+strings.ReplaceAll(uuid.NewString(), "-", ""), 1
			s.seedCRM(1, "")
			named := s.connection("alice", "primary")
			s.setState(named, func(state *core.CredentialState) { state.Status = c.status })
			s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
				fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.quietCRM(s.connectorID, 2) + c.broken)}}))
			s.revise(s.vaultManifest())

			_, tools, unavailable, err := s.attach(s.spec(s.config(vaultBinding(), s.chosen("crm", "whoami")), "alice", map[string]string{"crm": named}))

			s.Require().NoError(err)
			s.Empty(tools)
			s.Equal([]ConnectorUnavailable{{Name: "customers", ConnectorID: vaultConnector, Reason: unavailableNoSelection},
				{Name: "crm", ConnectorID: s.connectorID, Reason: c.reason}}, unavailable)
		})
	}
}

// sensitiveTenant moves the test to a new tenant. There crm has first as revision 1, and its
// latest revision 2 has an mcp source that sends nothing out. vaultConnector sits beside it.
func (s *ConnectorLoginSuite) sensitiveTenant(first string) {
	s.customerID = "connectors-" + uuid.NewString()
	for _, yaml := range []string{first, s.quietCRM(s.connectorID, 2), s.vaultManifest()} {
		s.revise(yaml)
	}
}

// openBesideVault opens alice's session of crm, which waits for her login, beside a binding of the
// vault and the bindings in more. chosen are the connections the session names, by alias. It
// returns the session and its log.
func (s *ConnectorLoginSuite) openBesideVault(chosen map[string]string, more ...store.ConnectorBinding) (*dispatcher, *bytes.Buffer) {
	if s.begun.AuthorizationID == "" {
		// The chat reads the connection a consent is for before it shows the consent, so it must exist.
		s.begun = Consent{ConnectionID: s.pending("alice", "consenting"), AuthorizationID: "attempt-alice", Name: "CRM"}
	}
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	config := s.config(append([]store.ConnectorBinding{s.chosen("crm", "whoami"), vaultBinding()}, more...)...)
	d, tools, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(config, "alice", chosen)))
	s.Require().NoError(err)
	s.Require().Contains(names(tools), "crm__call_tool", "crm waits for a login")
	return d, &logged
}

// brokenRevision1 is manifest YAML that marks revision 1 broken.
const brokenRevision1 = "broken_revisions:\n  - revisions: [1]\n    reason: reads the wrong path\n"

// seedCRM seeds the test's connector as a built-in at revision, with more manifest YAML in
// extra, as a router start with that file does.
func (s *ConnectorLoginSuite) seedCRM(revision int, extra string) {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx,
		fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(s.crmManifest(s.connectorID, revision) + extra)}}))
}

// TestACallThroughALoginLeavesOneInvocationRow: call_tool on a binding a login opened is a
// connector call like any other, and leaves one row. Asking for the login leaves none: no
// connection was called.
func (s *ConnectorLoginSuite) TestACallThroughALoginLeavesOneInvocationRow() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil)))
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	_, finished, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.Require().True(finished)

	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Equal("primary", said)
	rows := s.invocations(mine, 1)
	s.Equal("whoami", rows[0].Tool)
	s.Equal("crm", rows[0].Binding)
	s.Empty(rows[0].ErrorType)
}

// TestACallThroughALoginIsHeldForApprovalAsAnyOther: call_tool on a binding a login opened
// reaches the tool through the same envelope, so a tool its require_approval names is not sent
// unasked. This session has nobody to ask, so the call is refused at once.
func (s *ConnectorLoginSuite) TestACallThroughALoginIsHeldForApprovalAsAnyOther() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	binding := s.chosen("crm", "whoami")
	binding.RequireApproval = []string{"whoami"}
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(s.config(binding), "alice", nil)))
	s.Require().NoError(err)
	s.connect(mine, "primary")

	said, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().NoError(err)
	s.Contains(said, "crm__whoami runs only once the user allows it")
	s.Zero(s.provider.calls("primary"))
	s.Equal("no person can approve the call in this session", s.invocations(mine, 1)[0].ErrorMessage)
}

// TestACallThroughALoginRecordsTheShapeOfTheToolsArguments: the row is the inner tool's
// arguments, not the {tool, arguments} of the login's call_tool verb; so is a refused one's.
func (s *ConnectorLoginSuite) TestACallThroughALoginRecordsTheShapeOfTheToolsArguments() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	config := s.config(s.chosen("crm", "echo"))
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(config, "alice", nil)))
	s.Require().NoError(err)
	_, err = s.call(d, "crm__call_tool", `{"tool":"echo"}`)
	s.Require().NoError(err)
	s.connect(mine, "primary")
	_, finished, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.Require().True(finished)
	length := 2
	inner := []store.ArgumentShape{{Name: "note", Type: "string", Length: &length}}

	_, err = s.call(d, "crm__call_tool", `{"tool":"echo","arguments":{"note":"hi"}}`)
	s.Require().NoError(err)
	s.rebind(config, s.chosen("crm"))
	_, err = s.call(d, "crm__call_tool", `{"tool":"echo","arguments":{"note":"hi"}}`)

	s.Require().Error(err)
	rows := s.invocations(mine, 2)
	sort.Slice(rows, func(i, j int) bool { return rows[i].ErrorType < rows[j].ErrorType })
	s.Empty(rows[0].ErrorType)
	s.Equal(inner, rows[0].Arguments)
	s.Equal(store.InvocationDenied, rows[1].ErrorType)
	s.Equal(inner, rows[1].Arguments)
}

// TestARefusedCallThroughALoginLeavesADeniedRow: the config stopped granting the tool after
// the login opened the binding.
func (s *ConnectorLoginSuite) TestARefusedCallThroughALoginLeavesADeniedRow() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	config := s.config(s.chosen("crm", "whoami"))
	d, _, _, err := s.attachWithConsents(s.persisted(s.spec(config, "alice", nil)))
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	_, finished, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.Require().True(finished)
	s.rebind(config, s.chosen("crm"))

	_, err = s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().ErrorContains(err, "the tool is no longer granted")
	s.Equal(store.InvocationDenied, s.invocations(mine, 1)[0].ErrorType)
	s.Zero(s.provider.calls("primary"))
}

// TestAFailedCallThroughALoginLogsTheToolsWords and TestARefusedCallThroughALoginLogsTheReason:
// call_tool on a binding a login opened leaves the "connector call failed" line of the inner
// tool (AI-1242), as a call that bypassed the login does.
func (s *ConnectorLoginSuite) TestAFailedCallThroughALoginLogsTheToolsWords() {
	d, logged, mine := s.openedLoginLogging(s.chosen("crm", "fails"))

	_, err := s.call(d, "crm__call_tool", `{"tool":"fails"}`)

	s.Require().Error(err)
	line := s.onlyFailedLine(logged)
	s.Contains(line, "binding=crm")
	s.Contains(line, "connection="+mine)
	s.Contains(line, "tool=fails")
	s.Contains(line, "error_type=external_server")
	s.Contains(line, "provider_status=200")
	s.Contains(line, `provider_message="the record is locked"`)
}

func (s *ConnectorLoginSuite) TestARefusedCallThroughALoginLogsTheReason() {
	config := s.config(s.chosen("crm", "whoami"))
	d, logged, mine := s.openedLoginLoggingOf(config)
	s.rebind(config, s.chosen("crm"))

	_, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)

	s.Require().Error(err)
	line := s.onlyFailedLine(logged)
	s.Contains(line, "connection="+mine)
	s.Contains(line, "tool=whoami")
	s.Contains(line, "error_type=denied")
	s.Contains(line, `provider_message="session: connector \"crm\": the tool is no longer granted, so crm__whoami was not called"`)
}

// openedLoginLogging is a session of one binding, chosen, whose login alice's consent opened,
// with the session's log.
func (s *ConnectorLoginSuite) openedLoginLogging(binding store.ConnectorBinding) (*dispatcher, *bytes.Buffer, string) {
	return s.openedLoginLoggingOf(s.config(binding))
}

func (s *ConnectorLoginSuite) openedLoginLoggingOf(config store.AgentConfig) (*dispatcher, *bytes.Buffer, string) {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(config, "alice", nil)))
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	s.connect(mine, "primary")
	_, finished, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.Require().True(finished)
	return d, &logged, mine
}

// onlyFailedLine is the one "connector call failed" line in logged.
func (s *ConnectorLoginSuite) onlyFailedLine(logged *bytes.Buffer) string {
	var lines []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, `msg="connector call failed"`) {
			lines = append(lines, line)
		}
	}
	s.Require().Len(lines, 1, logged.String())
	return lines[0]
}

// TestABindingALoginOpensAuditsWithTheSession: the consent's callback hands the login back on
// its own request's context; the provider refuses the token while the tools are listed, and
// the revocation names the session, as one during a call does.
func (s *ConnectorLoginSuite) TestABindingALoginOpensAuditsWithTheSession() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM"}
	spec := s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil))
	spec.ID = uuid.NewString()
	d, _, _, err := s.attachWithConsents(spec)
	s.Require().NoError(err)
	asked, err := s.call(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	s.Require().Contains(asked, `"status":"authorization_required"`)
	// Connected with another account's token, which the provider refuses.
	s.connect(mine, "secondary")
	callback := core.WithCorrelation(s.ctx, core.Correlation{RequestID: "callback-request"})

	_, opened, _ := d.loginFinished(callback, "attempt-alice", mine)

	s.False(opened, "the provider refused the token")
	var rows []store.ConnectorAuditEvent
	s.Require().Eventually(func() bool {
		rows, err = s.store.ConnectorAuditEvents.Select(s.ctx, s.customerID, store.AuditFilter{ConnectionID: mine})
		return err == nil && len(rows) == 1
	}, 5*time.Second, 20*time.Millisecond)
	s.Equal(store.AuditGrantRevoked, rows[0].Action)
	s.Equal(spec.ID, rows[0].SessionID)
	s.Equal("callback-request", rows[0].RequestID)
}

// TestAnIncognitoSessionIsOfferedNoLogin: an incognito session keeps no conversation
// (Spec.Normalize), and a login is asked only in one, so no consent is begun and no binding
// is opened by one.
func (s *ConnectorLoginSuite) TestAnIncognitoSessionIsOfferedNoLogin() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM"}
	spec := s.persisted(s.spec(s.config(s.chosen("crm", "whoami")), "alice", nil))
	spec.Incognito = true
	s.Require().NoError(spec.Normalize())

	d, tools, unavailable, err := s.attachWithConsents(spec)

	s.Require().NoError(err)
	s.Nil(d.logins)
	s.Empty(tools)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableNoSelection}}, unavailable)
	s.Zero(s.begins)
}

// invocations is connection's call log, once it holds count rows and a moment more.
func (s *ConnectorLoginSuite) invocations(connection string, count int) []store.ConnectorInvocation {
	fetch := func() ([]store.ConnectorInvocation, error) {
		return s.store.ConnectorInvocations.Select(s.ctx, s.customerID, store.InvocationFilter{ConnectionID: connection, Limit: 0, After: nil})
	}
	read := func() []store.ConnectorInvocation {
		rows, err := fetch()
		s.Require().NoError(err)
		return rows
	}
	// Eventually runs its condition off the test goroutine, where a failed Require cannot stop the test.
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		rows, err := fetch()
		require.NoError(c, err)
		require.GreaterOrEqual(c, len(rows), count)
	}, 5*time.Second, 20*time.Millisecond)
	// An error counts as a change: never's check runs off the test goroutine, so it only returns.
	never(s.T(), func() bool {
		rows, err := fetch()
		return err != nil || len(rows) > count
	}, 300*time.Millisecond, 50*time.Millisecond)
	return read()
}

// pending is a connection of user's to account that was never connected.
func (s *connectorFixture) pending(user, account string) string {
	connection := &store.ConnectorConnection{
		CustomerID: s.customerID, ConnectorID: s.connectorID, DefinitionRevision: s.revision,
		OwnerType: store.OwnerUser, OwnerID: user, AuthScheme: bearer.Name, Inputs: map[string]string{"account": account},
	}
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, s.registry, connection))
	return connection.ID
}

// noneConnection is a connected none connection of user's to account, which holds no secret.
func (s *ConnectorLoginSuite) noneConnection(user, account string) string {
	connection := &store.ConnectorConnection{
		CustomerID: s.customerID, ConnectorID: s.connectorID, DefinitionRevision: s.revision,
		OwnerType: store.OwnerUser, OwnerID: user, AuthScheme: none.Name, Inputs: map[string]string{"account": account},
	}
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, s.registry, connection))
	stored, _, err := none.New().Complete(s.ctx, core.CompleteInput{})
	s.Require().NoError(err)
	s.setState(connection.ID, func(state *core.CredentialState) {
		state.Credentials, state.Status = stored, store.ConnectionConnected
	})
	return connection.ID
}

// connect is a consent finishing on id: account's token stored, the connection connected, the
// grant begun now (api/authorizations.go names it; the credential store stamps nothing).
func (s *connectorFixture) connect(id, account string) {
	stored, _, err := bearer.New().Complete(s.ctx, core.CompleteInput{Supplied: map[string]string{bearer.SuppliedToken: tokenOf(account)}})
	s.Require().NoError(err)
	s.setState(id, func(state *core.CredentialState) {
		state.Credentials, state.Status, state.ConnectedAt = stored, store.ConnectionConnected, time.Now().UTC()
	})
}

// attachWithConsents is attach on a router that begins consents: s.begun, which the session's
// conversation shows to whoever it is asked for.
func (s *ConnectorLoginSuite) attachWithConsents(spec Spec) (*dispatcher, []harness.Tool, []ConnectorUnavailable, error) {
	return s.attachWithConsentsOn(s.managerWith(fixtureRequestTimeout), spec)
}

// attachWithConsentsOn is attachWithConsents on manager.
func (s *ConnectorLoginSuite) attachWithConsentsOn(manager *Manager, spec Spec) (*dispatcher, []harness.Tool, []ConnectorUnavailable, error) {
	manager.options.Connectors.Consents = func(_ context.Context, request ConsentRequest) (Consent, error) {
		if s.begun.AuthorizationID == "" || request.UserID == "" {
			return Consent{}, errors.New("no consent to begin")
		}
		s.begins++
		s.requested = append(s.requested, request)
		return s.begun, nil
	}
	d, tools, unavailable, err := manager.attachConnectors(s.ctx, &spec)
	if d != nil {
		s.T().Cleanup(d.Close)
		s.T().Cleanup(d.closeLogins)
		if d.logins != nil {
			d.logins.canAsk = func(string) bool { return true }
			d.logins.ask = func(owner string, _ persistent.ConnectorAuthorization) bool {
				s.shown = append(s.shown, owner)
				return true
			}
		}
	}
	return d, tools, unavailable, err
}

// persisted is spec kept in a conversation, which a login is asked in.
func (s *ConnectorLoginSuite) persisted(spec Spec) Spec {
	spec.PersistConversation, spec.Text = true, true
	return spec
}

// The consent is shown on the call's own step and the call waits. Once the person connects, it
// runs on their account and answers as though they had been connected all along.
//
// This is the hand-back of a consent finished on this router. The waiting call also reads its
// connection every LoginPoll, and a read between connect and loginFinished would open the
// binding first and leave loginFinished nothing to hand, so the poll is set past the test. The
// poll's own path is TestALoginFinishedOnAnotherRouterIsPickedUpWhileTheCallWaits.
func (s *ConnectorLoginSuite) TestACallWaitsForTheLoginOnItsStepAndRunsOnceConnected() {
	mine := s.pending("alice", "primary")
	expires := time.Now().Add(10 * time.Minute).UTC()
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", LaunchURL: "https://router.example/launch/attempt-alice",
		HandoffToken: "handoff-alice", Name: "CRM", ExpiresAt: expires}
	manager := s.managerWith(fixtureRequestTimeout)
	manager.options.Connectors.LoginPoll = time.Hour
	d := s.heldOn(manager, s.config(s.chosen("crm", "whoami")))

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Never(func() bool { return len(answer) > 0 }, 200*time.Millisecond, 20*time.Millisecond, "it waits for the person")
	s.connect(mine, "primary")
	_, finished, handed := d.loginFinished(s.ctx, "attempt-alice", mine)
	got := s.answerOf(answer)

	s.True(finished)
	s.Equal(1, handed, "handed to the call waiting")
	s.Require().NoError(got.err)
	s.Equal("primary", got.said)
	s.Equal(persistent.Authorization{
		Type: "oauth", Provider: s.connectorID, ProviderName: "CRM", Title: "Connect CRM",
		Message: "You sign in at CRM, and the agent never sees your password.",
		URL:     "https://router.example/launch/attempt-alice", HandoffToken: "handoff-alice", ExpiresAt: &expires,
	}, *s.stepOf("call-1"))
	s.Equal(persistent.AuthorizationConnected, s.endedOf("call-1"))
}

// "Not now" answers the call at once, with words for the model and nothing sent to the
// provider.
func (s *ConnectorLoginSuite) TestADeclinedLoginEndsTheCallWithoutRunningIt() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.False(d.declineLogin("call-2"), "a call that is not waiting")
	s.True(d.declineLogin("call-1"))
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"declined"`)
	s.Equal(persistent.AuthorizationDeclined, s.endedOf("call-1"))
	never(s.T(), func() bool {
		rows, err := s.store.ConnectorInvocations.Select(s.ctx, s.customerID, store.InvocationFilter{ConnectionID: mine, Limit: 0, After: nil})
		return err != nil || len(rows) > 0
	}, 300*time.Millisecond, 50*time.Millisecond, "nothing reached the provider")
}

// TestADeclinedLoginIsReportedWithItsStatusOnly: the line of a call the person declined says
// "declined", not the message the model reads.
func (s *ConnectorLoginSuite) TestADeclinedLoginIsReportedWithItsStatusOnly() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()
	ctx, report := agent.WithToolReport(s.ctx)

	answer := s.callInBackground(ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.True(d.declineLogin("call-1"))
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.Equal(agent.ToolReport{Connector: s.connectorID, ErrorCode: store.InvocationCustomerAuth, Error: persistent.AuthorizationDeclined, Refused: true}, *report)
}

// The provider refused, or the person came back as another account. The attempt is spent, so
// the call stops waiting, and the next call begins another consent rather than wait on that one.
// The old consent failing again later leaves the call waiting on the new one alone.
func (s *ConnectorLoginSuite) TestAConsentThatEndsWithoutConnectingEndsTheCall() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()
	d.logins.shows = func(id string) bool { return id == "attempt-alice" }

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.False(d.loginEndedWithout("attempt-bob", mine, persistent.AuthorizationFailed), "an attempt the login did not begin")
	s.True(d.loginEndedWithout("attempt-alice", mine, persistent.AuthorizationFailed))
	got := s.answerOf(answer)
	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"failed"`)
	s.Equal(persistent.AuthorizationFailed, s.endedOf("call-1"))

	s.begun.AuthorizationID = "attempt-alice-2"
	again := s.callInBackground(s.ctx, d, "call-2", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-2") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Equal(2, s.begins, "a spent attempt is not shown again")
	s.True(d.loginEndedWithout("attempt-alice", mine, persistent.AuthorizationFailed))
	s.Never(func() bool { return len(again) > 0 }, 200*time.Millisecond, 20*time.Millisecond, "the new consent is still open")
	s.True(d.declineLogin("call-2"))
	s.Contains(s.answerOf(again).said, `"status":"declined"`)
}

// A consent lives ten minutes in production, and once that is spent the call stops waiting.
func (s *ConnectorLoginSuite) TestALoginNotFinishedInTimeEndsTheCall() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM",
		ExpiresAt: time.Now().Add(300 * time.Millisecond)}
	d := s.held()

	got := s.answerOf(s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`))

	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"expired"`)
	s.Equal(persistent.AuthorizationExpired, s.endedOf("call-1"))
}

// A consent whose grant waits for alice to confirm it, which nobody confirms in time, ends the call as an unfinished
// consent does, and the next call asks again with a new consent.
func (s *ConnectorLoginSuite) TestAHeldLoginNobodyConfirmedEndsTheCallAndTheNextCallAsksAgain() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM",
		ExpiresAt: time.Now().Add(300 * time.Millisecond), Held: true}
	d := s.held()

	got := s.answerOf(s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`))

	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"expired"`)
	s.Equal(persistent.AuthorizationExpired, s.endedOf("call-1"))
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice-2", Name: "CRM",
		ExpiresAt: time.Now().Add(10 * time.Minute), Held: true}
	s.callInBackground(s.ctx, d, "call-2", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-2") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Equal(2, s.begins, "the next call begins a new consent")
}

// The callback ran on another router, so nothing is handed back here. The waiting call reads
// the connection again and carries on.
func (s *ConnectorLoginSuite) TestALoginFinishedOnAnotherRouterIsPickedUpWhileTheCallWaits() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.connect(mine, "primary")
	got := s.answerOf(answer)

	s.Require().NoError(got.err)
	s.Equal("primary", got.said)
	s.Equal(persistent.AuthorizationConnected, s.endedOf("call-1"))
	_, handedBack, _ := d.loginFinished(s.ctx, "attempt-alice", mine)
	s.False(handedBack, "a hand-back that arrives after is not run again")
}

// driftedWhy is what the model is told of crm's whoami once the provider changed the schema it
// was pinned at, and driftedWhoami the answer to a call of it; configWhy and configWhoami the
// same for a schema the agent config names. staleDigest is a digest no tool has.
const (
	driftedWhy    = "crm's whoami cannot be used: the provider changed its schema since it was approved, so an admin must approve the new schema first. Tell the user that; do not offer to connect it."
	driftedWhoami = `{"status":"tool_unavailable","message":"` + driftedWhy + `"}`
	configWhy     = "crm's whoami cannot be used: the provider changed its schema since the agent config granted it, so an admin must save the agent config again with the new schema first. Tell the user that; do not offer to connect it."
	configWhoami  = `{"status":"tool_unavailable","message":"` + configWhy + `"}`
	staleDigest   = "0000000000000000000000000000000000000000000000000000000000000000"
)

// TestALoginOnADriftedToolOpensWithTheOtherTools: the config granted whoami at a schema the
// provider has since changed. Once the person connects, the login opens with echo, whose
// waiting call runs; whoami is left out, and a call of it says why rather than ask for a login.
// The binding is warned about once, not on every poll.
func (s *ConnectorLoginSuite) TestALoginOnADriftedToolOpensWithTheOtherTools() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d := s.heldOn(manager, s.config(s.chosen("crm", "whoami", "echo")))
	s.provider.redescribe("primary", changedWhoami)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"echo","arguments":{"note":"hi"}}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.connect(mine, "primary")
	_, finished, handed := d.loginFinished(s.ctx, "attempt-alice", mine)
	got := s.answerOf(answer)
	drifted, report, err := s.reported(d, "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().NoError(err)
	listed, err := s.call(d, "crm__list_tools", `{}`)
	s.Require().NoError(err)
	_, ungranted := s.call(d, "crm__call_tool", `{"tool":"secret"}`)

	s.True(finished)
	s.Equal(1, handed)
	s.Require().NoError(got.err)
	s.Equal("you said hi", got.said)
	s.Equal(persistent.AuthorizationConnected, s.endedOf("call-1"))
	s.JSONEq(configWhoami, drifted)
	s.Equal(agent.ToolReport{Connector: s.connectorID, ErrorCode: store.InvocationDenied, Error: configWhy, Refused: true}, report,
		"the left-out tool's call is logged as refused")
	s.JSONEq(`{"tools":[{"name":"echo","description":"Answers with the note it was sent.",`+
		`"input_schema":{"type":"object","properties":{"note":{"type":"string"}}}}],`+
		`"left_out":[{"name":"whoami","message":"`+configWhy+`"}]}`, listed)
	s.Error(ungranted, "a tool the grant does not name is still unknown")
	s.Equal(1, strings.Count(logged.String(), "a granted tool is not offered"), logged.String())
	s.NotContains(logged.String(), "a login in the conversation is on a connection the session cannot use")
}

// TestALoginOnADriftedToolPickedUpWhileTheCallWaitsStopsPolling: the consent finished on
// another router, so the waiting call's poll is what opens the login. It opens once, with the
// tools that still match, and the call carries on rather than poll until the consent expires.
func (s *ConnectorLoginSuite) TestALoginOnADriftedToolPickedUpWhileTheCallWaitsStopsPolling() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	manager := s.managerWith(fixtureRequestTimeout)
	var logged bytes.Buffer
	manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	d := s.heldOn(manager, s.config(s.chosen("crm", "whoami", "echo")))
	s.provider.redescribe("primary", changedWhoami)

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.Require().Equal(3*time.Second, loginPoll)
	s.connect(mine, "primary")
	got := s.answerOf(answer)
	time.Sleep(testLoginPoll + 150*time.Millisecond)

	s.Require().NoError(got.err)
	s.JSONEq(configWhoami, got.said)
	s.Equal(persistent.AuthorizationConnected, s.endedOf("call-1"))
	s.Equal(1, strings.Count(logged.String(), "a granted tool is not offered"), logged.String())
	s.NotContains(logged.String(), "a login in the conversation is on a connection the session cannot use")
}

// An interruption, or the session closing, ends the turn's context, and the call with it rather
// than leave it waiting out the consent.
func (s *ConnectorLoginSuite) TestATurnThatEndsStopsTheWait() {
	s.begun = Consent{ConnectionID: s.pending("alice", "primary"), AuthorizationID: "attempt-alice", Name: "CRM",
		ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()
	turn, end := context.WithCancel(s.ctx)
	defer end()

	answer := s.callInBackground(turn, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	end()
	got := s.answerOf(answer)

	s.ErrorIs(got.err, context.Canceled)
	s.Empty(s.endedOf("call-1"), "the reply that ended settles its own steps")
}

// The reply ended before the person connected, but its call kept running, as an interruption
// that lets tools finish leaves them (agent.stopTools). The call stops waiting with nothing
// run, and connecting later for another request does not run this one: it is not handed the
// login, so the chat carries on as after any login.
func (s *ConnectorLoginSuite) TestAStoppedReplysCallNeverRunsOnALaterLogin() {
	mine := s.pending("alice", "primary")
	s.begun = Consent{ConnectionID: mine, AuthorizationID: "attempt-alice", Name: "CRM", ExpiresAt: time.Now().Add(10 * time.Minute)}
	d := s.held()

	answer := s.callInBackground(s.ctx, d, "call-1", "crm__call_tool", `{"tool":"whoami"}`)
	s.Require().Eventually(func() bool { return s.stepOf("call-1") != nil }, 5*time.Second, 10*time.Millisecond)
	s.mu.Lock()
	s.stopped["call-1"] = true
	s.mu.Unlock()
	s.connect(mine, "primary")
	_, finished, handed := d.loginFinished(s.ctx, "attempt-alice", mine)
	got := s.answerOf(answer)

	s.True(finished, "the binding opens for the calls that come next")
	s.Zero(handed)
	s.Require().NoError(got.err)
	s.Contains(got.said, `"status":"stopped"`)
	never(s.T(), func() bool {
		rows, err := s.store.ConnectorInvocations.Select(s.ctx, s.customerID, store.InvocationFilter{ConnectionID: mine, Limit: 0, After: nil})
		return err != nil || len(rows) > 0
	}, 300*time.Millisecond, 50*time.Millisecond, "the stopped request never reached the provider")
}

// held is a dispatcher for alice's crm binding whose conversation shows the consent on the
// steps of its calls, which then wait for her. s.steps records what each step was shown, and
// s.ended how each one's sign-in ended. A step waits until it ends, or s.stopped marks its
// reply stopped.
func (s *ConnectorLoginSuite) held() *dispatcher {
	return s.heldOn(s.managerWith(fixtureRequestTimeout), s.config(s.chosen("crm", "whoami")))
}

// heldOn is held for config's bindings, on manager.
func (s *ConnectorLoginSuite) heldOn(manager *Manager, config store.AgentConfig) *dispatcher {
	d, _, _, err := s.attachWithConsentsOn(manager, s.persisted(s.spec(config, "alice", nil)))
	s.Require().NoError(err)
	d.logins.await = func(owner, callID string, found persistent.Authorization) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.steps[callID] = found
		return owner == "alice"
	}
	d.logins.ended = func(callID, status string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.ended[callID] = status
		return true
	}
	d.logins.waits = func(callID string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, shown := s.steps[callID]
		_, over := s.ended[callID]
		return shown && !over && !s.stopped[callID]
	}
	return d
}

func (s *ConnectorLoginSuite) stepOf(callID string) *persistent.Authorization {
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ok := s.steps[callID]
	if !ok {
		return nil
	}
	return &found
}

func (s *ConnectorLoginSuite) endedOf(callID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended[callID]
}
