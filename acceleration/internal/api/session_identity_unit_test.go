package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/controller"
	sessionpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

// deviceAsking is an end user's device of the given kind, going by userID.
func deviceAsking(kind auth.Kind, userID string) context.Context {
	ctx := reqctx.WithKind(context.Background(), kind)
	return routing.WithCaller(ctx, routing.Caller{UserID: userID})
}

// refusedAlike asks for a session with body as ctx's caller over HTTP and on the socket's first frame, requires
// both to answer the same, and returns that answer. A request both let through is answered ErrNoSessions over
// HTTP, since the router has no sessions, and is returned as the zero APIError.
func refusedAlike(t *testing.T, ctx context.Context, body string) APIError {
	t.Helper()
	status, answered := sessionCreatedAs(t, ctx, body)
	_, failure, refused, malformed := decodeSocketSession(ctx, json.RawMessage(body))
	require.False(t, malformed, body)
	if !refused {
		require.Equal(t, apierr.ErrNoSessions.Code, answered.Error.Code, "only the socket let %s through", body)
		return APIError{}
	}
	require.Equal(t, failure.Status(), status, body)
	require.Equal(t, failure.Code, answered.Error.Code, body)
	require.Equal(t, failure.Message, answered.Error.Message, body)
	return failure
}

func TestADeviceMayNotNameWhoTheAgentIs(t *testing.T) {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		for field, body := range map[string]string{
			"user_id":   `{"user_id":"alice"}`,
			"user_name": `{"user_name":"Your Bank"}`,
			"agent_id":  `{"agent_id":"support"}`,
		} {
			require.Equal(t, deviceRefusal(field), refusedAlike(t, deviceAsking(kind, "alice"), body), "%s %s", kind, field)
		}
	}
}

// A device that names who the agent is in several fields is told of each of them.
func TestADeviceNamingTheAgentInSeveralFieldsIsToldOfEachField(t *testing.T) {
	failure := refusedAlike(t, deviceAsking(auth.KindAuthenticated, "alice"),
		`{"user_id":"alice","user_name":"Your Bank","agent_id":"support"}`)

	require.Equal(t, codeServerSideOnly, failure.Code)
	require.Equal(t, deviceRefusal("agent_id").Message+"; "+deviceRefusal("user_id").Message+"; "+
		deviceRefusal("user_name").Message, failure.Message)
}

// The Swift SDK v0.7.1 sends the default user_id and user_name on every new session. A device is refused for these
// values as for any other.
func TestADeviceSendingTheDefaultAgentIdentityIsRefused(t *testing.T) {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		ctx := deviceAsking(kind, "alice")
		require.Equal(t, deviceRefusal("user_id"), refusedAlike(t, ctx, `{"user_id":"`+session.DefaultUserID+`"}`), kind)
		require.Equal(t, deviceRefusal("user_name"),
			refusedAlike(t, ctx, `{"user_name":"`+session.DefaultUserName+`"}`), kind)

		failure := refusedAlike(t, ctx, `{"user_id":"`+session.DefaultUserID+`","user_name":"`+session.DefaultUserName+`"}`)
		require.Equal(t, codeServerSideOnly, failure.Code, kind)
		require.Equal(t, deviceRefusal("user_id").Message+"; "+deviceRefusal("user_name").Message, failure.Message, kind)
	}
}

func TestABackendSendingTheDefaultAgentIdentityIsLetThrough(t *testing.T) {
	require.Zero(t, refusedAlike(t, backendAsking(),
		`{"user_id":"`+session.DefaultUserID+`","user_name":"`+session.DefaultUserName+`"}`))
}

func TestABackendNamesAnyAgentIdentity(t *testing.T) {
	require.Zero(t, refusedAlike(t, backendAsking(), `{"user_id":"support-bot","user_name":"Support","agent_id":"support"}`))
}

// An anonymous caller goes by a name nobody checked, so a conversation it names could be anybody's.
func TestAnAnonymousCallerMayNotNameAConversation(t *testing.T) {
	require.Equal(t, sessionpayload.ErrAnonymousConversation,
		refusedAlike(t, deviceAsking(auth.KindAnonymous, "bob"), `{"conversation_id":"agent:held"}`))
}

func TestAVerifiedCallerMayNameAConversation(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"authenticated": deviceAsking(auth.KindAuthenticated, "alice"),
		"guest":         deviceAsking(auth.KindGuest, "alice"),
		"backend":       reqctx.WithKind(backendAsking(), auth.KindServer),
	} {
		require.Zero(t, refusedAlike(t, ctx, `{"conversation_id":"agent:held"}`), name)
	}
}

// Who the caller is decides first, so a caller who fixes the field is not then told it may not ask at all.
func TestAnAnonymousConversationIsRefusedBeforeAWrongField(t *testing.T) {
	require.Equal(t, sessionpayload.ErrAnonymousConversation, refusedAlike(t, deviceAsking(auth.KindAnonymous, "bob"),
		`{"conversation_id":"agent:held","return_url":"ftp://example.com"}`))
}

func TestABackendActingForAReservedUserIdIsRefusedBeforeAWrongField(t *testing.T) {
	t.Setenv(actingfor.Switch.Env, "true")

	failure := refusedAlike(t, actingFor("!anon"), `{"return_url":"ftp://example.com"}`)

	require.Equal(t, actingForRefusal,
		failure.Message)
}

// A device's memories are the user's in its token, so memory.user_id is server-side only, the device's own id
// included. It is refused before a wrong field and whether or not memory is on.
func TestADeviceMayNotSendMemoryUserId(t *testing.T) {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		for _, body := range []string{
			`{"memory":{"enabled":true,"user_id":"alice"}}`,
			`{"memory":{"enabled":true,"user_id":"bob"}}`,
			`{"memory":{"enabled":true,"user_id":""}}`,
			`{"memory":{"enabled":false,"user_id":"bob"}}`,
			`{"memory":{"enabled":true,"user_id":"bob"},"return_url":"ftp://example.com"}`,
		} {
			require.Equal(t, memoryUserRefusal, refusedAlike(t, deviceAsking(kind, "alice"), body), "%s %s", kind, body)
		}
	}
}

func TestADeviceSendingMemoryUserIdIsToldOfItsOtherServerSideFieldsToo(t *testing.T) {
	failure := refusedAlike(t, deviceAsking(auth.KindAuthenticated, "alice"),
		`{"llm":"llm-fast","memory":{"enabled":true,"user_id":"alice"}}`)

	require.Equal(t, codeServerSideOnly, failure.Code)
	require.Equal(t, deviceRefusal("llm").Message+"; "+memoryUserRefusal.Message, failure.Message)
}

// A device names no user, so it may turn memory on or off and send its app id and filter.
func TestADeviceSendingMemoryWithoutAUserIdIsLetThrough(t *testing.T) {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		for _, body := range []string{
			`{"memory":{"enabled":true}}`,
			`{"memory":{"enabled":true,"app_id":"web","filter":{"company":"acme"}}}`,
			`{"memory":{"enabled":false}}`,
		} {
			require.Zero(t, refusedAlike(t, deviceAsking(kind, "alice"), body), "%s %s", kind, body)
		}
	}
}

// Nothing in a memory object says "on" unless enabled is there, so a memory without it is refused for every caller.
func TestMemoryWithoutEnabledIsRefused(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"device":  deviceAsking(auth.KindAuthenticated, "alice"),
		"backend": backendAsking(),
	} {
		for _, body := range []string{`{"memory":{}}`, `{"memory":{"app_id":"web"}}`} {
			failure := refusedAlike(t, ctx, body)

			require.Equal(t, errcode.ValidationFailed, failure.Code, "%s %s", name, body)
			require.Contains(t, failure.Message, "expected required property enabled to be present (body.memory", "%s %s", name, body)
		}
	}
	failure := refusedAlike(t, backendAsking(), `{"memory":{"user_id":"bob"}}`)
	require.Equal(t, errcode.ValidationFailed, failure.Code)
	require.Contains(t, failure.Message, "expected required property enabled to be present (body.memory")
}

// A backend's session has no token user to remember for, so a backend that turns memory on names the user.
func TestABackendThatTurnsMemoryOnWithoutAUserIdIsRefused(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"for itself": backendAsking(),
		"for alice":  routing.WithCaller(backendAsking(), routing.Caller{UserID: "alice", ServerSide: true}),
	} {
		for _, body := range []string{`{"memory":{"enabled":true}}`, `{"memory":{"enabled":true,"user_id":""}}`} {
			failure := refusedAlike(t, ctx, body)

			require.Equal(t, errcode.ValidationFailed, failure.Code, "%s %s", name, body)
			require.Equal(t, "validation failed: must not be empty when enabled is true (body.memory.user_id)",
				failure.Message, "%s %s", name, body)
		}
	}
}

func TestABackendMayTurnMemoryOnForAUserOrLeaveItOff(t *testing.T) {
	for _, body := range []string{
		`{"memory":{"enabled":true,"user_id":"bob"}}`,
		`{"memory":{"enabled":false}}`,
		`{"memory":{"enabled":false,"user_id":"bob"}}`,
	} {
		require.Zero(t, refusedAlike(t, backendAsking(), body), body)
	}
}

// A device's voice session is keyed under its call id, which is the session id it chose, so it
// is given an agent id nobody chose instead.
func TestADevicesVoiceSessionIsNotKeyedUnderTheIdItChose(t *testing.T) {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		spec := controller.NewSessionSpec(
			CreateSessionRequest{Id: new("bob"), StartVoice: new(true)},
			reqctx.Identity{AppID: "app", Caller: routing.Caller{UserID: "alice"}, Kind: kind},
			nil,
		)

		require.NotEmpty(t, spec.AgentID, string(kind))
		require.NotEqual(t, "bob", spec.AgentID, string(kind))
	}
}

// Two sessions under one agent id would write to one Chat channel.
func TestADevicesVoiceSessionsAreEachGivenAnAgentIdOfTheirOwn(t *testing.T) {
	id := reqctx.Identity{AppID: "app", Caller: routing.Caller{UserID: "alice"}, Kind: auth.KindAuthenticated}
	first := controller.NewSessionSpec(CreateSessionRequest{Id: new("bob"), StartVoice: new(true)}, id, nil)
	second := controller.NewSessionSpec(CreateSessionRequest{Id: new("bob"), StartVoice: new(true)}, id, nil)

	require.NotEqual(t, first.AgentID, second.AgentID)
}

// A device that names no user is still a device, so the user id does not tell one from a backend.
func TestADeviceThatNamesNoUserIsGivenAnAgentIdToo(t *testing.T) {
	spec := controller.NewSessionSpec(
		CreateSessionRequest{Id: new("bob"), StartVoice: new(true)},
		reqctx.Identity{AppID: "app", Kind: auth.KindAnonymous},
		nil,
	)

	require.NotEmpty(t, spec.AgentID)
	require.NotEqual(t, "bob", spec.AgentID)
}

func TestABackendsVoiceSessionIsStillKeyedUnderItsCall(t *testing.T) {
	for name, id := range map[string]reqctx.Identity{
		"for itself": {AppID: "app", Kind: auth.KindServer, ServerSide: true},
		"for a user": {AppID: "app", Caller: routing.Caller{UserID: "alice"}, Kind: auth.KindServer, ServerSide: true},
	} {
		spec := controller.NewSessionSpec(CreateSessionRequest{Id: new("bob"), StartVoice: new(true)}, id, nil)

		require.Empty(t, spec.AgentID, name+": Normalize keys it under its call id")
	}
}

// A text session gets a fresh agent id from Normalize, and a resumed one its conversation's.
func TestADevicesTextOrResumedSessionKeepsItsAgentIDUnset(t *testing.T) {
	id := reqctx.Identity{AppID: "app", Caller: routing.Caller{UserID: "alice"}, Kind: auth.KindAuthenticated}
	for name, req := range map[string]CreateSessionRequest{
		"text":    {Id: new("bob")},
		"resumed": {Id: new("bob"), StartVoice: new(true), LegacyConversationId: new("agent:mine")},
	} {
		spec := controller.NewSessionSpec(req, id, nil)

		require.Empty(t, spec.AgentID, name)
	}
}
