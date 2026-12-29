package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/refusal"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/socketedge"
	"github.com/danielgtaylor/huma/v2"
)

type sessionVoiceRequest struct {
	ID string `path:"id" doc:"The ID of the session."`
}

type startSessionVoiceRequest struct {
	ID   string `path:"id" doc:"The ID of the session."`
	Body *StartSessionVoiceRequest
}

// StartSessionVoiceRequest is what voice is started with.
type StartSessionVoiceRequest struct {
	Call               *SessionCall `json:"call,omitempty" serverside:"true" doc:"An existing Stream call for the agent to join, in the Stream app of the session. Only a server-side caller can set it. By default, the agent joins the call that voice used last. If voice used no call, the agent joins the call agent:<session id>. You cannot set it for a phone session or a socket session."`
	MaxDurationSeconds *int         `json:"max_duration_seconds,omitempty" minimum:"0" serverside:"true" doc:"The maximum duration of this voice call in seconds before the router ends it automatically. Only a server-side caller can set it. By default, the call keeps the limit of the session or agent config (1800 seconds). The value 0 means unlimited."`
}

func (*StartSessionVoiceRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_duration_seconds"].Format = ""
	return schema
}

// Validate refuses a call ID that cannot be recorded on usage rows and metering events.
func (r *StartSessionVoiceRequest) Validate(context.Context) error {
	if r.Call == nil {
		return nil
	}
	return field.List(validation.RequestID("call.id", r.Call.Id)).Err()
}

type sessionVoiceResponse struct {
	Body Session
}

func (s *Server) registerSessionVoice(route *apirouting.Router) {
	route.Post("/agents/sessions/{id}/voice", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "startSessionVoice",
		Summary:     "Start voice on a session",
		Description: "Makes the agent join the call with the conversation so far. The operation returns when " +
			"the agent is on the call. Speech on the call and text in the session are one conversation. " +
			"If you set call and voice is on another call, the response is a 409. " +
			"On a socket session, voice cannot start again after it stops. The response is a 400. " +
			"A client device can call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The agent is on the call"},
			"409": errorResponse("Voice is on another call"),
		},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.startSessionVoice))
	route.Delete("/agents/sessions/{id}/voice", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "stopSessionVoice",
		Summary:     "Stop voice on a session",
		Description: "Makes the agent finish its speech and leave the call. The conversation continues " +
			"in text. On a session with no voice, nothing changes. A client device can call it.",
		Responses:  map[string]*huma.Response{"200": {Description: "The agent has left the call"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.stopSessionVoice))
}

// startSessionVoice puts the agent on the session's call.
func (s *Server) startSessionVoice(ctx context.Context, request *startSessionVoiceRequest) (*sessionVoiceResponse, error) {
	var named *SessionCall
	if request.Body != nil {
		named = request.Body.Call
	}
	found, sent, err := s.sessionToAnswer(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	defer sent()
	if edge, ok := found.Spec().Edge.(*socketedge.Edge); ok && edge.Left() {
		return nil, errSocketVoiceEnded
	}
	var call session.Call
	if named != nil {
		if found.Spec().Phone != nil {
			return nil, apierr.ErrCallWithPhone
		}
		if found.Spec().Edge != nil {
			return nil, errSocketCall
		}
		customerID, _ := CustomerFrom(ctx)
		if err := s.refuseCallOutside(ctx, customerID, *named, found.Spec().StreamApp); err != nil {
			return nil, err
		}
		call = session.Call{Type: named.Type, ID: named.Id}
	}
	var startErr error
	if request.Body != nil && request.Body.MaxDurationSeconds != nil {
		startErr = found.StartVoiceWithMaxDuration(ctx, call, time.Duration(*request.Body.MaxDurationSeconds)*time.Second)
	} else {
		startErr = found.StartVoice(ctx, call)
	}
	if startErr != nil {
		if errors.Is(startErr, session.ErrOnAnotherCall) {
			return nil, errVoiceOnAnotherCall
		}
		if errors.Is(startErr, session.ErrVoiceUnavailable) {
			return nil, errVoiceUnavailable
		}
		if errors.Is(startErr, session.ErrNoAgentCallType) {
			return nil, errNoAgentCallType
		}
		if errors.Is(startErr, socketedge.ErrLeft) {
			return nil, errSocketVoiceEnded
		}
		customerID, _ := CustomerFrom(ctx)
		s.logNotConfigured(ctx, customerID, startErr)
		return nil, refusedRequest(startErr)
	}
	return &sessionVoiceResponse{Body: renderSession(ctx, found)}, nil
}

// stopSessionVoice takes the agent off the session's call.
func (s *Server) stopSessionVoice(ctx context.Context, request *sessionVoiceRequest) (*sessionVoiceResponse, error) {
	found, failure := s.session(ctx, request.ID)
	if failure != nil {
		return nil, failure
	}
	// Nothing the caller asked for can be refused here: what fails is opening the agent in
	// writing, whose model is read from the database and opened at its vendor.
	if err := found.StopVoice(ctx); err != nil {
		return nil, err
	}
	return &sessionVoiceResponse{Body: renderSession(ctx, found)}, nil
}

// errVoiceOnAnotherCall refuses naming a call while voice is on a different one.
var errVoiceOnAnotherCall = conflict("voice is on another call: stop voice first")

// errVoiceUnavailable refuses voice on a session that cannot hold a call.
var errVoiceUnavailable = notConfigured("voice", "voice is not available in this session")

var errNoAgentCallType = refusal.ErrNoAgentCallType
