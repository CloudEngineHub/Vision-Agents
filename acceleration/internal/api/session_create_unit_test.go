package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

// A device opens a session on the models, limits, greeting, cost labels and phone line its
// app's backend chose; only the backend may name them.
func TestADeviceMayNotChooseASessionsPhoneModelsOrLabels(t *testing.T) {
	fields := map[string]struct {
		sent    CreateSessionRequest
		refusal string
	}{
		"phone":                {CreateSessionRequest{Phone: &SessionPhone{Number: "+15550100"}}, "field phone can only be sent using server-side authentication"},
		"vendor call":          {CreateSessionRequest{Phone: &SessionPhone{VendorCallId: new("v3:call")}}, "field phone can only be sent using server-side authentication"},
		"llm":                  {CreateSessionRequest{Llm: new("openai/gpt-5")}, "field llm can only be sent using server-side authentication"},
		"stt":                  {CreateSessionRequest{Stt: new("deepgram/nova-3")}, "field stt can only be sent using server-side authentication"},
		"tts":                  {CreateSessionRequest{Tts: new("cartesia/sonic-3")}, "field tts can only be sent using server-side authentication"},
		"sts":                  {CreateSessionRequest{Sts: new("openai/gpt-realtime")}, "field sts can only be sent using server-side authentication"},
		"search":               {CreateSessionRequest{Search: new("exa/search")}, "field search can only be sent using server-side authentication"},
		"voice":                {CreateSessionRequest{Voice: new("marin")}, "field voice can only be sent using server-side authentication"},
		"max_tokens":           {CreateSessionRequest{MaxTokens: new(64000)}, "field max_tokens can only be sent using server-side authentication"},
		"max_duration_seconds": {CreateSessionRequest{MaxDurationSeconds: new(600)}, "field max_duration_seconds can only be sent using server-side authentication"},
		"max_tool_rounds":      {CreateSessionRequest{MaxToolRounds: new(-1)}, "field max_tool_rounds can only be sent using server-side authentication"},
		"model_overwrites":     {CreateSessionRequest{ModelOverwrites: &ModelOverwrites{Thinking: new(ModelOverwritesThinking("high"))}}, "field model_overwrites can only be sent using server-side authentication"},
		"greeting":             {CreateSessionRequest{Greeting: &Greeting{Text: "Your refund is approved."}}, "field greeting can only be sent using server-side authentication"},
		"tags":                 {CreateSessionRequest{Tags: &map[string]string{"project": "another"}}, "field tags can only be sent using server-side authentication"},
		"empty phone":          {CreateSessionRequest{Phone: &SessionPhone{}}, "field phone can only be sent using server-side authentication"},
		"empty llm":            {CreateSessionRequest{Llm: new("")}, "field llm can only be sent using server-side authentication"},
		"empty stt":            {CreateSessionRequest{Stt: new("")}, "field stt can only be sent using server-side authentication"},
		"empty tts":            {CreateSessionRequest{Tts: new("")}, "field tts can only be sent using server-side authentication"},
		"empty sts":            {CreateSessionRequest{Sts: new("")}, "field sts can only be sent using server-side authentication"},
		"empty search":         {CreateSessionRequest{Search: new("")}, "field search can only be sent using server-side authentication"},
		"empty voice":          {CreateSessionRequest{Voice: new("")}, "field voice can only be sent using server-side authentication"},
		"zero max_tokens":      {CreateSessionRequest{MaxTokens: new(0)}, "field max_tokens can only be sent using server-side authentication"},
		"zero tool rounds":     {CreateSessionRequest{MaxToolRounds: new(0)}, "field max_tool_rounds can only be sent using server-side authentication"},
		"empty overwrites":     {CreateSessionRequest{ModelOverwrites: &ModelOverwrites{}}, "field model_overwrites can only be sent using server-side authentication"},
		"empty greeting":       {CreateSessionRequest{Greeting: &Greeting{}}, "field greeting can only be sent using server-side authentication"},
		"empty tags":           {CreateSessionRequest{Tags: &map[string]string{}}, "field tags can only be sent using server-side authentication"},
	}
	backend := reqctx.WithServerSide(context.Background(), true)
	for field, refused := range fields {
		t.Run(field, func(t *testing.T) {
			failure, ok := refuseSessionRequest(context.Background(), refused.sent)
			require.True(t, ok, "a device is refused")
			require.Equal(t, ErrorTypePermission, failure.Type)
			require.Contains(t, failure.Message, refused.refusal)

			_, ok = refuseSessionRequest(backend, refused.sent)
			require.False(t, ok, "the backend names it")
		})
	}
}

// What a device may still say about its own session is let through.
func TestADeviceStillLabelsAndShapesItsOwnSession(t *testing.T) {
	sent := CreateSessionRequest{
		ConfigId: new("c"), Title: new("Trip"), Description: new("Lisbon"), ProjectId: new("p"),
		Custom: &map[string]any{"pinned": true}, Incognito: new(true), Ui: new(false),
		Timezone: new("Europe/Lisbon"), Languages: &[]string{"pt"}, Keyterms: &[]string{"Alfama"},
		Tools: &[]SessionTool{{Name: "get_location"}}, StartVoice: new(true),
	}

	_, refused := refuseSessionRequest(context.Background(), sent)

	require.False(t, refused)
}

// createSession is a controller, so its request is refused through humabind rather than
// through register.
func TestCreateSessionRefusesItsRequestOverHTTP(t *testing.T) {
	router := chi.NewRouter()
	(&Server{permissions: testPermissions}).newAPI(router)

	for body, refusal := range map[string]struct {
		status int
		code   string
	}{
		`{"llm":"openai/gpt-5"}`:                           {http.StatusForbidden, codeServerSideOnly},
		`{"timezone":"Mars/Olympus"}`:                      {http.StatusBadRequest, codeInvalidTimezone},
		`{"llm":"openai/gpt-5","timezone":"Mars/Olympus"}`: {http.StatusForbidden, codeServerSideOnly},
		`{"team":""}`: {http.StatusBadRequest, codeValidationFailed},
	} {
		request := httptest.NewRequest(http.MethodPost, "/v1/agents/sessions", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorded := httptest.NewRecorder()
		router.ServeHTTP(recorded, request.WithContext(reqctx.WithCustomer(
			reqctx.WithKind(request.Context(), auth.KindAuthenticated), "acme")))

		require.Equal(t, refusal.status, recorded.Code, body)
		require.Contains(t, recorded.Body.String(), `"code":"`+refusal.code+`"`, body)
	}
}

// sessionCreatedAs posts body to createSession on a router that runs no sessions, with ctx's caller, and returns
// the status and the error it answered. A request that passes Resolve is answered ErrNoSessions.
func sessionCreatedAs(t *testing.T, ctx context.Context, body string) (int, ErrorResponse) {
	t.Helper()
	router := chi.NewRouter()
	(&Server{permissions: testPermissions}).newAPI(router)
	request := httptest.NewRequestWithContext(reqctx.WithCustomer(ctx, "acme"), http.MethodPost, "/v1/agents/sessions",
		strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorded := httptest.NewRecorder()
	router.ServeHTTP(recorded, request)
	var answered ErrorResponse
	require.NoError(t, json.Unmarshal(recorded.Body.Bytes(), &answered), recorded.Body.String())
	return recorded.Code, answered
}

// A call on a phone session would be dropped without a word, since a phone session is on the call it places.
func TestABackendNamingACallForAPhoneSessionIsToldTheCallIsWrong(t *testing.T) {
	backend := reqctx.WithServerSide(t.Context(), true)

	status, answered := sessionCreatedAs(t, backend,
		`{"call":{"type":"default","id":"c1"},"start_voice":true,"phone":{"number":"+15550100"}}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, codeValidationFailed, answered.Error.Code)
	require.Equal(t, "validation failed: must not be set when phone is set (body.call)",
		answered.Error.Message)
}

// A call that is wrong in both ways is told of the phone first, as it is for the rule the controller applied before.
func TestABackendNamingACallWithAPhoneAndNoVoiceIsToldOfThePhoneFirst(t *testing.T) {
	backend := reqctx.WithServerSide(t.Context(), true)

	status, answered := sessionCreatedAs(t, backend, `{"call":{"type":"default","id":"c1"},"phone":{"number":"+15550100"}}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "validation failed: must not be set when phone is set (body.call)",
		answered.Error.Message)
}

// The call problem comes before the return_url problem, since call is checked first.
func TestABackendNamingAWrongCallAndAWrongReturnURLIsToldOfTheCallFirst(t *testing.T) {
	backend := reqctx.WithServerSide(t.Context(), true)

	status, answered := sessionCreatedAs(t, backend, `{"call":{"type":"default","id":"c1"},"return_url":"x"}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "validation failed: must not be set unless start_voice is true (body.call); must be an absolute URL with a host (body.return_url)",
		answered.Error.Message)
}

// A call on a session held in writing would be dropped without a word, since such a session is on no call.
func TestABackendNamingACallWithoutStartingVoiceIsToldTheCallIsWrong(t *testing.T) {
	backend := reqctx.WithServerSide(t.Context(), true)
	for _, body := range []string{
		`{"call":{"type":"default","id":"c1"}}`,
		`{"call":{"type":"default","id":"c1"},"start_voice":false}`,
	} {
		status, answered := sessionCreatedAs(t, backend, body)

		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, codeValidationFailed, answered.Error.Code, body)
		require.Equal(t, "validation failed: must not be set unless start_voice is true (body.call)", answered.Error.Message, body)
	}
}

// A call that starts voice, and a phone session that names no call, are what a backend sends to open a voice
// session, so neither is refused for its call.
func TestABackendStartingVoiceOnACallOrAPhoneSessionPassesTheCallRules(t *testing.T) {
	backend := reqctx.WithServerSide(t.Context(), true)
	for _, body := range []string{
		`{"call":{"type":"default","id":"c1"},"start_voice":true}`,
		`{"phone":{"number":"+15550100"}}`,
		`{"phone":{"number":"+15550100"},"start_voice":true}`,
	} {
		status, answered := sessionCreatedAs(t, backend, body)

		require.Equal(t, apierr.ErrNoSessions.GetStatus(), status, body)
		require.Equal(t, apierr.ErrNoSessions.Code, answered.Error.Code, body)
	}
}

// A device may not send call at all, so it is told that rather than how to fix the call.
func TestADeviceNamingACallIsRefusedTheFieldItMayNotSend(t *testing.T) {
	for _, body := range []string{
		`{"call":{"type":"default","id":"c1"}}`,
		`{"call":{"type":"default","id":"c1"},"start_voice":true,"phone":{"number":"+15550100"}}`,
	} {
		status, answered := sessionCreatedAs(t, deviceAsking(auth.KindAuthenticated, "alice"), body)

		require.Equal(t, http.StatusForbidden, status, body)
		require.Equal(t, codeServerSideOnly, answered.Error.Code, body)
	}
}

// A call that is not an object is refused at body.call, as the rules on a call are.
func TestACallThatIsNotAnObjectIsRefusedAtBodyCall(t *testing.T) {
	status, answered := sessionCreatedAs(t, reqctx.WithServerSide(t.Context(), true), `{"call":5,"start_voice":true}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, codeValidationFailed, answered.Error.Code)
	require.Contains(t, answered.Error.Message, "body.call")
}

// The session socket reads the same request as POST /v1/agents/sessions, so a device that sends a field only a
// backend may send, or names an agent it may not, is told the same over both.
func TestHTTPAndTheSocketRefuseADevicesRequestAlike(t *testing.T) {
	device := deviceAsking(auth.KindAuthenticated, "alice")
	for body, request := range map[string]CreateSessionRequest{
		`{"team":"finance","agent_id":"support"}`: {Team: new("finance"), AgentId: new("support")},
		`{"agent_id":"support"}`:                  {AgentId: new("support")},
	} {
		status, answered := sessionCreatedAs(t, device, body)
		failure, refused := refuseSessionRequest(device, request)

		require.True(t, refused, body)
		require.Equal(t, http.StatusForbidden, status, body)
		require.Equal(t, answered.Error.Code, failure.Code, body)
		require.Equal(t, answered.Error.Message, failure.Message, body)
	}
}

// An unknown timezone has a code of its own, but it does not hide the other fields that are wrong: the caller
// would fix the timezone and only then learn of them.
func TestAnUnknownTimezoneDoesNotHideTheFieldsThatAreWrong(t *testing.T) {
	status, answered := sessionCreatedAs(t, backendAsking(),
		`{"return_url":"http://example.com/done","timezone":"Mars/Olympus"}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, codeValidationFailed, answered.Error.Code)
	require.Contains(t, answered.Error.Message, "body.return_url")
}

// A device sending a server-side field whose value breaks a field rule is told it may not send
// the field (403 server_side_only), not how to fix a field it cannot use.
func TestADeviceSendingAnInvalidServerSideFieldIsRefusedServerSideOnly(t *testing.T) {
	for name, body := range map[string]string{
		"phone voicemail": `{"phone":{"number":"+15550100","voicemail":{"action":"leave_message"}}}`,
		"malformed team":  `{"team":"fin:ance"}`,
		"reserved call":   `{"call":{"type":"default","id":"!anon"},"start_voice":true}`,
	} {
		status, answered := sessionCreatedAs(t, deviceAsking(auth.KindAuthenticated, "alice"), body)

		require.Equal(t, http.StatusForbidden, status, name)
		require.Equal(t, codeServerSideOnly, answered.Error.Code, name)
	}
}

// A long unknown timezone is cut to quote.Limit rather than echoed back whole.
func TestALongUnknownTimezoneIsTruncatedInTheRefusal(t *testing.T) {
	long := strings.Repeat("Z", quote.Limit*3)
	status, answered := sessionCreatedAs(t, backendAsking(), `{"timezone":"`+long+`"}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, codeInvalidTimezone, answered.Error.Code)
	require.NotContains(t, answered.Error.Message, long)
	require.Less(t, len(answered.Error.Message), quote.Limit+128)
}

// The session socket validates start.session against the same OpenAPI schema tags as
// POST /v1/agents/sessions, so tag violations are refused on the socket too.
func TestDecodeSocketSessionEnforcesSchemaTags(t *testing.T) {
	ctx := backendAsking()

	for name, raw := range map[string]string{
		"negative tool timeout": `{"tools":[{"name":"lookup","timeout_ms":-5}]}`,
		"bad connector alias":   `{"connector_bindings":[{"name":"INVALID!","connection_id":"c1"}]}`,
		"too many video frames": `{"video":{"max_frames":99}}`,
	} {
		_, failure, refused, malformed := decodeSocketSession(ctx, json.RawMessage(raw))

		require.False(t, malformed, name)
		require.True(t, refused, name)
		require.Equal(t, codeValidationFailed, failure.Code, name)
	}

	_, _, refused, malformed := decodeSocketSession(ctx, nil)
	require.False(t, malformed)
	require.False(t, refused, "omitted session defaults to empty")

	_, _, refused, malformed = decodeSocketSession(ctx, json.RawMessage(`123`))
	require.True(t, malformed, "non-object session is a malformed start frame")
	require.False(t, refused)
}

// Tool size and count limits apply only to device callers and are enforced in session.Spec.Normalize
// rather than in the caller-agnostic Huma schema, so a backend's large tool definitions pass decoding.
func TestDecodeSocketSessionAllowsLargeServerToolsThroughSchemaValidation(t *testing.T) {
	backend := backendAsking()
	chunk := map[string]any{"a": strings.Repeat("x", 14<<10)}
	tools := make([]SessionTool, 5)
	for i := range tools {
		tools[i] = SessionTool{
			Name:        "srv_tool",
			Description: strings.Repeat("d", session.MaxCallerToolDescription+500),
			Parameters:  &chunk,
		}
	}
	raw, err := json.Marshal(map[string]any{"tools": tools})
	require.NoError(t, err)

	_, _, refused, malformed := decodeSocketSession(backend, raw)
	require.False(t, malformed)
	require.False(t, refused)
}

// Pure floor_control and retired end_of_turn rules run in Validate before Handle (and before
// route-level ErrNoSessions), while a device sending floor_control is still refused 403 first.
func TestCreateSessionValidatesFloorControlAndEndOfTurnBeforeHandle(t *testing.T) {
	backend := backendAsking()
	for body, wants := range map[string]string{
		`{"floor_control":{"max_wait_ms":1100}}`:                          "floor_control.model is required",
		`{"floor_control":{"model":"flow-controller","max_wait_ms":800}}`: "floor_control.max_wait_ms must not be set when floor_control.model is",
		`{"end_of_turn":{"max_wait_ms":1100}}`:                            apierr.ErrEndOfTurn.Message,
	} {
		status, answered := sessionCreatedAs(t, backend, body)
		require.Equal(t, http.StatusBadRequest, status, body)
		require.Equal(t, string(ErrorTypeInvalidRequest), answered.Error.Code, body)
		require.Contains(t, answered.Error.Message, wants, body)
	}

	status, answered := sessionCreatedAs(t, deviceAsking(auth.KindAuthenticated, "alice"), `{"floor_control":{"max_wait_ms":1100}}`)
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, codeServerSideOnly, answered.Error.Code)

	status, answered = sessionCreatedAs(t, backend, `{"floor_control":{"model":"stream/chorus-asr","max_wait_ms":1100}}`)
	require.Equal(t, apierr.ErrNoSessions.GetStatus(), status, "valid floor_control reaches deployment checks")
	require.Equal(t, apierr.ErrNoSessions.Code, answered.Error.Code)
}

// testPermissions is the Checker of a Server or Manager a test builds, in enforce as the tests run.
var testPermissions = permission.NewChecker(config.Permissions{Mode: config.PermissionsEnforce}, slog.New(slog.DiscardHandler))

// Without a Checker the first request of a device would panic, so the router refuses to start.
func TestAServerNeedsAPermissionChecker(t *testing.T) {
	_, err := NewServer(Options{})

	require.ErrorContains(t, err, "api: a permission checker is required")
}
