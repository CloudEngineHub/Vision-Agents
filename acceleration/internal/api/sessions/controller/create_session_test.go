package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

type CreateSessionControllerSuite struct {
	suite.Suite

	logged strings.Builder
	logger *slog.Logger
	device context.Context
	server context.Context
}

func TestCreateSessionControllerSuite(t *testing.T) {
	suite.Run(t, new(CreateSessionControllerSuite))
}

func (s *CreateSessionControllerSuite) SetupTest() {
	s.logged.Reset()
	s.logger = slog.New(slog.NewTextHandler(&s.logged, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	s.device = reqctx.WithRequestID(s.T().Context(), "request-1")
	s.server = reqctx.WithServerSide(s.device, true)
}

// controllerDeps carries the real layers a session controller reads without importing the parent sessions package.
type controllerDeps struct {
	deps.Container
	audioFloor *audiofloor.Client
}

func (d controllerDeps) AudioFloor() *audiofloor.Client {
	return d.audioFloor
}

// controller runs on a deployment that has only a logger.
func (s *CreateSessionControllerSuite) controller() CreateSession {
	return CreateSession{Deps: controllerDeps{Container: deps.New(deps.Options{Logger: s.logger})}}
}

// A request without a customer would open a session that nobody pays for and nobody owns.
func (s *CreateSessionControllerSuite) TestARequestWithNoCustomerIsRefused() {
	created, err := s.controller().Handle(s.server, &payload.CreateSessionInput{})

	s.Equal(apierr.ErrMissingCustomer, err)
	s.Nil(created)
}

// Without this a session that names no call would be refused for one, or look for one in the database.
func (s *CreateSessionControllerSuite) TestASessionThatNamesNoCallIsNotRefusedForOne() {
	s.NoError(s.refuses(payload.CreateSessionRequest{}))
	s.NoError(s.refuses(payload.CreateSessionRequest{Phone: &payload.SessionPhone{}}))
}

// A failed read taken for no pin would let a session join a call that is in another app.
func (s *CreateSessionControllerSuite) TestACallWhoseAppCannotBeReadIsAFailure() {
	call := payload.CreateSessionRequest{Call: &payload.SessionCall{Type: "default", Id: "call-1"}, StartVoice: new(true)}

	err := CreateSession{Deps: controllerDeps{Container: deps.New(deps.Options{Store: s.closedStore()})}}.refuseCall(s.server, "app-1", call)

	s.Error(err)
	_, answered := apierr.Of(err)
	s.False(answered, "%v", err)
}

func (s *CreateSessionControllerSuite) refuses(request payload.CreateSessionRequest) error {
	return s.controller().refuseCall(s.server, "app-1", request)
}

// answers checks what a caller reads when creating a session failed with err, the error wrapped as a layer above
// its own would.
func (s *CreateSessionControllerSuite) answers(ctx context.Context, err error, status int, errorType, code, message string) {
	s.T().Helper()
	answer, refused := apierr.Of(s.controller().createFailure(ctx, reqctx.Identity{AppID: "app-1", ServerSide: reqctx.ServerSideFrom(ctx)}, payload.CreateSessionRequest{}, nil, "s-1", fmt.Errorf("outer: %w", err)))
	s.Require().True(refused, "%v", err)
	s.Equal(status, answer.GetStatus())
	s.EqualValues(errorType, answer.Type)
	s.Equal(code, answer.Code)
	s.Equal(message, answer.Message)
}

// An answer of another status would have a client retry under the same id instead of choosing a new one.
func (s *CreateSessionControllerSuite) TestAnIDAnotherSessionHasIsAConflict() {
	s.answers(s.device, session.ErrSessionExists, 409, "conflict", "conflict", `the session with ID "s-1" already exists`)
}

// The session's own text is for the log. A caller is told how to make the call type that is missing.
func (s *CreateSessionControllerSuite) TestAnAppWithoutTheAgentCallTypeIsNotConfigured() {
	s.answers(s.device, session.ErrNoAgentCallType, 400, "invalid_request", "not_configured",
		`the Stream app has no "agent" call type: create it with `+
			`getstream api CreateCallType --request '{"name":"agent"}'`)
}

// A client tells a call nobody answered from a taken id by the code, and reads from the message how it ended.
func (s *CreateSessionControllerSuite) TestACallNobodyAnsweredIsAConflictNamingHowItEnded() {
	s.answers(s.device, &session.CallUnansweredError{Outcome: outcome.Busy}, 409, "conflict", "call_unanswered",
		`the call ended with no answer: the outcome is "busy"`)
	s.answers(s.device, &session.CallUnansweredError{Outcome: outcome.NoAnswer}, 409, "conflict", "call_unanswered",
		`the call ended with no answer: the outcome is "no_answer"`)
}

// The error goes on as it is, because newAPI's error handling knows it and answers it.
func (s *CreateSessionControllerSuite) TestAnUnknownDeploymentAppGoesOnUnchanged() {
	err := fmt.Errorf("outer: %w: %w", streamapp.ErrDeploymentAppUnknown, session.ErrNotConfigured)

	s.Same(err, s.controller().createFailure(s.server, reqctx.Identity{AppID: "app-1", ServerSide: true}, payload.CreateSessionRequest{}, nil, "s-1", err))

	s.Empty(s.logged.String())
}

// A device that read the reason would learn the names of the app's bindings. A backend needs them to fix the config.
func (s *CreateSessionControllerSuite) TestOnlyAServerIsToldWhatAConnectorBindingRefused() {
	refused := fmt.Errorf("binding crm is not connected: %w: %w", session.ErrInvalid, session.ErrConnectorSetup)

	s.answers(s.device, refused, 400, "invalid_request", "invalid_request",
		"the setup of the agent does not allow this session: create the session from your backend to see the reason")
	s.answers(s.server, refused, 400, "invalid_request", "invalid_request", refused.Error())
}

func (s *CreateSessionControllerSuite) TestARefusedDefaultSTTIsAnInvalidRequestThatNamesNoField() {
	refused := agent.CheckSTT(liveOnly(s.T()), "en-low-latency")

	failure := s.controller().createFailure(s.server, reqctx.Identity{AppID: "app-1", ServerSide: true},
		payload.CreateSessionRequest{Agent: new("support")}, &store.AgentConfig{}, "s-1", refused)

	answer, ok := apierr.Of(failure)
	s.Require().True(ok, "%v", failure)
	s.Equal(errcode.InvalidRequest, answer.Code, "no field the caller sent can fix the deployment's default")
	s.Equal(`the stt model of the session cannot start: the target "en-low-latency" does not exist`, answer.Message)
	s.Empty(answer.ExceptionFields())
}

func (s *CreateSessionControllerSuite) TestARefusedDefaultTTSIsAnInvalidRequestThatNamesNoField() {
	refused := agent.CheckTTS(voiceOnly(s.T()), "en-low-latency")

	failure := s.controller().createFailure(s.server, reqctx.Identity{AppID: "app-1", ServerSide: true},
		payload.CreateSessionRequest{ConfigId: new("cfg_1")}, &store.AgentConfig{}, "s-1", refused)

	answer, ok := apierr.Of(failure)
	s.Require().True(ok, "%v", failure)
	s.Equal(errcode.InvalidRequest, answer.Code, "no field the caller sent can fix the deployment's default")
	s.Equal(`the tts model of the session cannot start: the target "en-low-latency" does not exist`, answer.Message)
	s.Empty(answer.ExceptionFields())
}

// The text of an error nobody mapped can name the database, so it must not become an answer.
func (s *CreateSessionControllerSuite) TestAnyOtherErrorGoesOnUnchanged() {
	err := errors.New("dial tcp 10.0.0.7")

	s.Same(err, s.controller().createFailure(s.server, reqctx.Identity{AppID: "app-1", ServerSide: true}, payload.CreateSessionRequest{}, nil, "s-1", err))

	s.Empty(s.logged.String())
}

// Without the log line nobody could tell which setting is missing, since the answer does not say.
func (s *CreateSessionControllerSuite) TestAMissingSettingIsLoggedAndNotTold() {
	s.answers(s.device, session.ErrNotConfigured, 400, "invalid_request", "not_configured",
		"this deployment cannot run this session")

	s.Equal(`level=WARN msg="a session lacks a setting of this deployment" app_id=app-1 request_id=request-1 `+
		`error="outer: session: not configured"`+"\n", s.logged.String())
}

// What Stream answered is in the cause alone, and the log is the one place it is told.
func (s *CreateSessionControllerSuite) TestAnUnkeptSessionIsLoggedWithWhatStreamAnswered() {
	unkept := &session.UnkeptError{Refusal: session.ErrNoStreamKeys, Cause: fmt.Errorf("no such key: %w", session.ErrNotConfigured)}

	s.answers(s.device, unkept, 400, "invalid_request", "not_configured",
		"this deployment cannot store a session: set incognito to true")

	s.Contains(s.logged.String(), `level=WARN msg="a session that is not incognito has no Stream app to be kept in" `+
		`app_id=app-1 request_id=request-1`)
	s.Contains(s.logged.String(), `cause="no such key: session: not configured"`)
	s.Equal(1, strings.Count(s.logged.String(), "\n"), "an unkept session is logged once")
}

// Without the line nobody can tell which part of a refused request was wrong, since the access line names only the code.
func (s *CreateSessionControllerSuite) TestACallersMistakeIsAnsweredAsBeforeAndLoggedOnce() {
	s.answers(s.server, session.ErrInvalid, 400, "invalid_request", "invalid_request", "outer: session: invalid request")

	s.Equal(`level=INFO msg="a session create was refused for a mistake in the request" request_id=request-1 `+
		`code=invalid_request error="outer: session: invalid request"`+"\n", s.logged.String())
}

// A device is told fixed words about the app's bindings, and the log is where the app's developer reads the reason.
func (s *CreateSessionControllerSuite) TestADeviceRefusedOverAConnectorBindingHasTheFullReasonLogged() {
	refused := fmt.Errorf("binding crm is not connected: %w: %w", session.ErrInvalid, session.ErrConnectorSetup)

	s.answers(s.device, refused, 400, "invalid_request", "invalid_request",
		"the setup of the agent does not allow this session: create the session from your backend to see the reason")

	s.Contains(s.logged.String(), `code=invalid_request error="outer: binding crm is not connected: session: invalid request`)
	s.Equal(1, strings.Count(s.logged.String(), "\n"))
}

// Only a mistake of the caller's is logged this way: a refusal about money, a taken id and a setting the
// deployment lacks each have their own answer, and the last has its own line.
func (s *CreateSessionControllerSuite) TestARefusalThatIsNotTheCallersMistakeIsNotLoggedAsOne() {
	s.answers(s.server, policy.ErrNoCredits, 402, "payment_required", "insufficient_credits", "outer: "+policy.ErrNoCredits.Error())
	s.answers(s.server, session.ErrSessionExists, 409, "conflict", "conflict", `the session with ID "s-1" already exists`)
	// A router failure that also wraps a caller's mistake is answered as the failure, not as the mistake.
	s.answers(s.server, errors.Join(session.ErrInvalid, policy.ErrSpendCheckUnavailable), 503, "unavailable", "spend_check_unavailable",
		"the router cannot check the spend now: try again later")

	s.Empty(s.logged.String())
}

// A client-side caller sets how long the refused text is, so the line holds a cut of it and not the whole.
func (s *CreateSessionControllerSuite) TestALongRefusalIsCutInTheLog() {
	long := strings.Repeat("a", 512*1024)
	s.answers(s.server, fmt.Errorf("tool %s: %w", long, session.ErrInvalid), 400, "invalid_request", "invalid_request",
		"tool "+long+": session: invalid request")

	s.Contains(s.logged.String(), `msg="a session create was refused for a mistake in the request"`)
	s.Less(len(s.logged.String()), 4096)
}

// spoke is a session whose zone is remembered, opened by a signed-in user.
func (s *CreateSessionControllerSuite) spoke() (reqctx.Identity, session.Spec) {
	id := reqctx.Identity{
		AppID:  "app-1",
		Caller: routing.Caller{UserID: "user-1"},
		Kind:   auth.KindAuthenticated,
	}
	return id, session.Spec{Origin: session.OriginBackend, Timezone: "Europe/Amsterdam"}
}

// closedStore is a store whose database is gone, so each query it is asked fails and is logged.
func (s *CreateSessionControllerSuite) closedStore() *store.Store {
	closed, err := store.Open("postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	return closed
}

// The session is open by then, so a zone that cannot be stored is logged and refuses nothing.
func (s *CreateSessionControllerSuite) TestAZoneThatCannotBeStoredIsLogged() {
	id, spec := s.spoke()

	RememberTimezone(s.device, s.closedStore(), s.logger, id, spec)

	s.Contains(s.logged.String(), `level=ERROR msg="could not store the user's timezone" user=user-1`)
}

// A router without a database opens sessions too. It must not panic on the zone.
func (s *CreateSessionControllerSuite) TestARouterWithoutAStoreRemembersNoZone() {
	id, spec := s.spoke()

	RememberTimezone(s.device, nil, s.logger, id, spec)

	s.Empty(s.logged.String())
}

// Each of these would store a zone under a user who did not name it.
func (s *CreateSessionControllerSuite) TestAZoneNobodyCheckedNamedIsNotStored() {
	id, spec := s.spoke()
	incognito := spec
	incognito.Incognito = true
	anon := id
	anon.Kind = auth.KindAnonymous
	unverified := id
	unverified.Kind = ""

	RememberTimezone(s.device, s.closedStore(), s.logger, id, incognito)
	RememberTimezone(s.device, s.closedStore(), s.logger, anon, spec)
	RememberTimezone(s.device, s.closedStore(), s.logger, unverified, spec)

	s.Empty(s.logged.String())
}

// A deployment with no store begins no consent, so a device's return_url is not checked.
func (s *CreateSessionControllerSuite) TestADeploymentWithNoStoreDoesNotCheckADevicesReturnURL() {
	s.NoError(RefuseReturnURL(s.device, nil, reqctx.Identity{AppID: "acme"}, new("https://app.example/connected")))
}

// A deployment with no store has no app policy, so a carried-on session keeps a device's return_url.
func (s *CreateSessionControllerSuite) TestADeploymentWithNoStoreCarriesADevicesReturnURLOn() {
	carried, err := CarriedReturnURL(s.device, nil, "acme", false, "https://app.example/connected")

	s.NoError(err)
	s.Equal("https://app.example/connected", carried)
}

// The closed store fails every read, so these show that the app policy is not read.
func (s *CreateSessionControllerSuite) TestABackendsReturnURLIsCarriedOnWithoutAReadOfTheAppPolicy() {
	carried, err := CarriedReturnURL(s.device, s.closedStore(), "acme", true, "https://unlisted.example/connected")

	s.NoError(err)
	s.Equal("https://unlisted.example/connected", carried)
}

func (s *CreateSessionControllerSuite) TestASessionWithNoReturnURLIsCarriedOnWithoutAReadOfTheAppPolicy() {
	carried, err := CarriedReturnURL(s.device, s.closedStore(), "acme", false, "")

	s.NoError(err)
	s.Empty(carried)
}

func (s *CreateSessionControllerSuite) TestAFailedReadOfTheAppPolicyFailsTheCarryOn() {
	_, err := CarriedReturnURL(s.device, s.closedStore(), "acme", false, "https://app.example/connected")

	s.Error(err)
}
