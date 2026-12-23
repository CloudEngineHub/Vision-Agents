package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentconfig"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/callapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/refusal"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// CreateSession joins a call and returns the session running it.
type CreateSession struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.CreateSessionInput, *payload.CreateSessionOutput] = CreateSession{}

func (CreateSession) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "createSession",
		Summary: "Create a session",
		Description: "Creates a session of an agent. If start_voice is true, the operation returns when the agent is on the call.\n\n" +
			"The router sends each call of a tool that you declare in the request to the events socket. The caller answers each call.\n\n" +
			"If the Stream call in call does not exist, the agent creates it when it joins. " +
			"If that call is in a different Stream app from the session, the response is a 400 invalid_request. " +
			"If the Stream app of the session is shared with other customers, the request cannot set call. " +
			"Then the response is a 403 forbidden.\n\n" +
			"For a server-side caller, each connection in connector_bindings must be a connection of the user_id of the token. " +
			"You cannot set a connection for a binding that has a fixed connection. " +
			"If the caller has no connection or more than one for a required binding, the session fails. " +
			"For an optional binding, the router leaves the binding out. The router sends a connector_unavailable event (no_selection).\n\n" +
			"The router stores instructions only for the running session. " +
			"A fork that sets config_id uses the instructions of the agent config. " +
			"A fork of a session that does not run now also uses them. " +
			"A text session that continues in another router process also uses them.\n\n" +
			"If the session starts with a floor_control model, it uses that model when it opens again. " +
			"Otherwise, it uses the floor_control that the agent config has when the session opens again.\n\n" +
			"The router stores return_url for a new session, a continued session and a fork. " +
			"A return_url from a client device must match an entry in allowed_return_urls of the app policy. " +
			"Otherwise, the response is a 400 validation_failed. " +
			"When you continue or fork a session that a client device opened, the new session keeps the return_url only while an entry still matches it. " +
			"Otherwise the return_url is dropped, and the continue or fork still succeeds. " +
			"A fork that a client device makes is checked the same way, whoever opened the session it forks. " +
			"A session that your backend opened keeps its return_url when it is continued, and when your backend forks it.\n\n" +
			"With the prefix \"custom:\" in voice, the router refuses a name that is not one of your voices. " +
			"Without the prefix, the router passes such a name to the voice library of the provider.\n\n" +
			"With phone.voicemail, the vendor can give no verdict for a call. " +
			"Then the router treats the call as a machine if nobody speaks to the agent in the 40 seconds after the answer. " +
			"The agent ends a call to a fax. A speech-to-speech session must not set the action leave_message.\n\n" +
			"A client device can call it.",
		Status:            http.StatusCreated,
		StatusDescription: "The new session",
		Access:            endpoint.AccessClientAccessible,
		Errors: map[int]string{
			http.StatusBadRequest:      "",
			http.StatusUnauthorized:    "",
			http.StatusForbidden:       "",
			http.StatusNotFound:        "",
			http.StatusConflict:        "A session with this ID already exists, another session has the conversation open, or the call of the phone session ended with no answer (call_unanswered)",
			http.StatusTooManyRequests: "The agent config has reached its maximum concurrent sessions limit (concurrency_limited)",
		},
	}
}

func (c CreateSession) Handle(ctx context.Context, in *payload.CreateSessionInput) (*payload.CreateSessionOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := RefuseReturnURL(ctx, c.Deps.Store(), identity, in.Body.ReturnUrl); err != nil {
		return nil, err
	}
	if err := c.refuseCall(ctx, identity.AppID, in.Body); err != nil {
		return nil, err
	}

	// A config is read before the session is created rather than inside it, so a caller
	// naming one that is not theirs is told so instead of getting a session that quietly
	// ignored it.
	config, err := c.Deps.ConfigFor(ctx, identity.AppID, in.Body.ConfigId, in.Body.Agent)
	if err != nil {
		return nil, err
	}
	if err := c.refuseFloorControl(ctx, in.Body); err != nil {
		return nil, err
	}

	spec := NewSessionSpec(in.Body, identity, config)
	created, err := c.Deps.Sessions().Create(ctx, spec)
	if err != nil {
		return nil, c.createFailure(ctx, identity, in.Body, config, spec.ID, err)
	}
	RememberTimezone(ctx, c.Deps.Store(), c.Deps.Logger(), identity, spec)
	return &payload.CreateSessionOutput{Body: RenderSession(identity.ServerSide, created)}, nil
}

// refuseCall is the failure a new session naming a call is refused with, or nil. The session
// acts in the app the call is pinned to (callapp.PinApp, as the manager resolves it), so the call
// is refused only when another session runs it in a different app.
func (c CreateSession) refuseCall(ctx context.Context, appID string, request payload.CreateSessionRequest) error {
	if request.Call == nil {
		return nil
	}
	acting, err := callapp.PinApp(ctx, c.Deps.Store(), c.Deps.Stream(), appID, request.Call.Type, request.Call.Id)
	if err != nil {
		return err
	}
	return callapp.RefuseOutside(ctx, c.Deps.Sessions(), c.Deps.Store(), c.Deps.Stream(), appID, request.Call.Type, request.Call.Id, acting)
}

// refuseFloorControl checks what only this deployment and its chorus-asr server can decide
// about floor_control; pure input rules ran in CreateSessionRequest.Validate.
func (c CreateSession) refuseFloorControl(ctx context.Context, request payload.CreateSessionRequest) error {
	failure, refused := agentconfig.SessionFloorRuntimeRefusal(
		ctx, c.Deps.AudioFloor(), c.Deps.Logger(), request.FloorControl,
	)
	if refused {
		return failure
	}
	return nil
}

// createFailure turns an error from creating the session with id into the answer createSession gives.
func (c CreateSession) createFailure(ctx context.Context, identity reqctx.Identity, request payload.CreateSessionRequest, config *store.AgentConfig, id string, err error) error {
	if answer, refused := UnknownModel(request, config, err); refused {
		return answer
	}
	if errors.Is(err, session.ErrSessionExists) {
		return apierr.SessionExists(quote.Value(id))
	}
	if errors.Is(err, session.ErrNoAgentCallType) {
		return refusal.ErrNoAgentCallType
	}
	if unanswered, ok := errors.AsType[*session.CallUnansweredError](err); ok {
		return callUnanswered(unanswered.Outcome)
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return err
	}
	LogNotConfigured(ctx, c.Deps.Logger(), identity.AppID, err)
	// Everything that can go wrong here is the caller's spec, a provider that would not
	// start, or a refusal about money, and each is worth reading rather than a 500 with
	// the detail in a log the caller cannot see.
	answer := refusal.RefusedRequest(refusal.RefusalFor(identity.ServerSide, err))
	logCallerMistake(ctx, c.Deps.Logger(), err, answer)
	return answer
}

// UnknownModel returns the 400 for a session whose stt or tts names no model or shortcut of this
// deployment, and false for any other error. It names the field that set the refused model:
// `model_overwrites.<model>`, then `<model>`, then the agent config. When the router's default was
// refused, no field can fix it, so the error stays as it was.
func UnknownModel(request payload.CreateSessionRequest, config *store.AgentConfig, err error) (apierr.APIError, bool) {
	refused, ok := errors.AsType[*agent.UnknownModelError](err)
	unknown, named := errors.AsType[*routing.UnknownTargetError](err)
	if !ok || !named {
		return apierr.APIError{}, false
	}
	overwrite, sent, stored := sessionTargets(request, config, refused.Model)
	fromConfig := stored == unknown.Target
	switch {
	case overwrite == unknown.Target:
		return agentconfig.ModelRefusal(err, "model_overwrites."+refused.Model, agentconfig.ModelOfRequest)
	case sent == unknown.Target:
		return agentconfig.ModelRefusal(err, refused.Model, agentconfig.ModelOfRequest)
	case fromConfig && request.ConfigId != nil:
		return agentconfig.ModelRefusal(err, "config_id", agentconfig.ModelOfConfig)
	case fromConfig && request.Agent != nil:
		return agentconfig.ModelRefusal(err, "agent", agentconfig.ModelOfConfig)
	}
	return apierr.APIError{}, false
}

// sessionTargets returns the targets of model (agent.ModelSTT or agent.ModelTTS) that the
// request's model_overwrites, the request and the agent config hold. Each is empty when unset.
func sessionTargets(request payload.CreateSessionRequest, config *store.AgentConfig, model string) (overwrite, sent, stored string) {
	var overwrites schema.ModelOverwrites
	if request.ModelOverwrites != nil {
		overwrites = *request.ModelOverwrites
	}
	var models store.AgentModels
	if config != nil {
		models = config.Models
	}
	if model == agent.ModelTTS {
		return schema.Value(overwrites.Tts), schema.Value(request.Tts), models.TTS
	}
	return schema.Value(overwrites.Stt), schema.Value(request.Stt), models.STT
}

// callUnanswered refuses a phone session whose placed call already ended, nobody having
// answered; ended is how.
func callUnanswered(ended outcome.Outcome) apierr.APIError {
	return apierr.APIError{Type: apierr.ErrorTypeConflict, Code: errcode.CallUnanswered,
		Message: fmt.Sprintf("the call ended with no answer: the outcome is %q", ended)}
}

// RememberTimezone stores the zone a session was opened in as its user's zone, so what a
// task scheduled later runs at is the hour this user means. The latest explicit zone wins,
// a session that names none says nothing, and an incognito session speaks for nobody. Nor
// does an unverified/anonymous caller: identity.VerifiedUser enforces that in the auth layer.
func RememberTimezone(ctx context.Context, st *store.Store, logger *slog.Logger, identity reqctx.Identity, spec session.Spec) {
	if st == nil || spec.Timezone == "" || spec.Incognito {
		return
	}
	userID, userKind, ok := identity.VerifiedUser()
	if !ok {
		return
	}
	if err := st.Users.SetTimezone(ctx, identity.AppID, userID, userKind, spec.Timezone); err != nil {
		logger.Error("could not store the user's timezone", "user", userID, "error", err)
	}
}
