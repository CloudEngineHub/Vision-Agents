package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
)

func requestValidatedAs(t *testing.T, method, path, body string, serverSide bool) (int, ErrorResponse) {
	t.Helper()
	router := chi.NewRouter()
	(&Server{permissions: testPermissions}).newAPI(router)
	ctx := reqctx.WithCustomer(t.Context(), "acme")
	if serverSide {
		ctx = reqctx.WithServerSide(ctx, true)
	} else {
		ctx = deviceAsking(auth.KindAuthenticated, "alice")
		ctx = reqctx.WithCustomer(ctx, "acme")
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var answered ErrorResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answered), rec.Body.String())
	return rec.Code, answered
}

func TestCreateSessionRefusesInvalidRequestIDsTagsAndProject(t *testing.T) {
	tooLongID := strings.Repeat("a", validation.MaxIDBytes+1)
	tooLongProject := strings.Repeat("p", 257)

	cases := map[string]struct {
		body string
		want string
	}{
		"overlong agent_id": {
			body: `{"agent_id":"` + tooLongID + `"}`,
			want: "must have 255 bytes or fewer (body.agent_id)",
		},
		"NUL agent_id": {
			body: `{"agent_id":"agent\u00001"}`,
			want: "cannot contain a NUL character (body.agent_id)",
		},
		"overlong call.id": {
			body: `{"call":{"type":"default","id":"` + tooLongID + `"},"start_voice":true}`,
			want: "must have 255 bytes or fewer (body.call.id)",
		},
		"NUL call.id": {
			body: `{"call":{"type":"default","id":"call\u00001"},"start_voice":true}`,
			want: "cannot contain a NUL character (body.call.id)",
		},
		"NUL tag value": {
			body: `{"tags":{"env":"prod\u0000drop"}}`,
			want: `the value of the tag "env" cannot contain a NUL character (body.tags)`,
		},
		"NUL project_id": {
			body: `{"project_id":"alpha\u0000beta"}`,
			want: `the value of the tag "project" cannot contain a NUL character (body.project_id)`,
		},
		"overlong project_id": {
			body: `{"project_id":"` + tooLongProject + `"}`,
			want: `the value of the tag "project" must have 256 bytes or fewer (body.project_id)`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			status, answered := requestValidatedAs(t, http.MethodPost, "/v1/agents/sessions", tc.body, true)
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, codeValidationFailed, answered.Error.Code)
			require.Contains(t, answered.Error.Message, tc.want)
		})
	}

	// A device sending a server-side field that also fails request-ID or tag validation still gets
	// 403 server_side_only first.
	for name, body := range map[string]string{
		"overlong agent_id": `{"agent_id":"` + tooLongID + `"}`,
		"NUL call.id":       `{"call":{"type":"default","id":"call\u00001"},"start_voice":true}`,
		"NUL tag":           `{"tags":{"env":"prod\u0000drop"}}`,
	} {
		t.Run("device "+name, func(t *testing.T) {
			status, answered := requestValidatedAs(t, http.MethodPost, "/v1/agents/sessions", body, false)
			require.Equal(t, http.StatusForbidden, status)
			require.Equal(t, codeServerSideOnly, answered.Error.Code)
		})
	}
}

func TestStartSessionVoiceRefusesInvalidCallID(t *testing.T) {
	tooLongID := strings.Repeat("c", validation.MaxIDBytes+1)
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"overlong call.id": {
			body: `{"call":{"type":"default","id":"` + tooLongID + `"}}`,
			want: "must have 255 bytes or fewer (body.call.id)",
		},
		"NUL call.id": {
			body: `{"call":{"type":"default","id":"call\u00001"}}`,
			want: "cannot contain a NUL character (body.call.id)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			status, answered := requestValidatedAs(t, http.MethodPost, "/v1/agents/sessions/sess-1/voice", tc.body, true)
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, codeValidationFailed, answered.Error.Code)
			require.Contains(t, answered.Error.Message, tc.want)
		})
	}
}

func TestForkSessionRefusesInvalidProjectID(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"NUL project_id": {
			body: `{"project_id":"alpha\u0000beta"}`,
			want: `the value of the tag "project" cannot contain a NUL character (body.project_id)`,
		},
		"overlong project_id": {
			body: `{"project_id":"` + strings.Repeat("p", 257) + `"}`,
			want: `the value of the tag "project" must have 256 bytes or fewer (body.project_id)`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			status, answered := requestValidatedAs(t, http.MethodPost, "/v1/agents/sessions/sess-1/fork", tc.body, true)
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, codeValidationFailed, answered.Error.Code)
			require.Contains(t, answered.Error.Message, tc.want)
		})
	}
}

func TestAgentConfigAndSyncRefuseInvalidIdentityAgentIDAndTags(t *testing.T) {
	tooLongID := strings.Repeat("a", validation.MaxIDBytes+1)

	for name, tc := range map[string]struct {
		method string
		path   string
		body   string
		want   string
	}{
		"create overlong identity.agent_id": {
			method: http.MethodPost,
			path:   "/v1/agents/configs",
			body:   `{"name":"support","identity":{"agent_id":"` + tooLongID + `"}}`,
			want:   "identity.agent_id must have 255 bytes or fewer",
		},
		"create NUL identity.agent_id": {
			method: http.MethodPost,
			path:   "/v1/agents/configs",
			body:   `{"name":"support","identity":{"agent_id":"agent\u00001"}}`,
			want:   "identity.agent_id cannot contain a NUL character",
		},
		"patch overlong identity.agent_id": {
			method: http.MethodPatch,
			path:   "/v1/agents/configs/cfg-1",
			body:   `{"identity":{"agent_id":"` + tooLongID + `"}}`,
			want:   "identity.agent_id must have 255 bytes or fewer",
		},
		"search NUL tag value": {
			method: http.MethodPost,
			path:   "/v1/search",
			body:   `{"query":"hello","tags":{"env":"prod\u0000drop"}}`,
			want:   `the value of the tag "env" cannot contain a NUL character (body.tags)`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			status, answered := requestValidatedAs(t, tc.method, tc.path, tc.body, true)
			require.Equal(t, http.StatusBadRequest, status)
			require.Equal(t, codeValidationFailed, answered.Error.Code)
			require.Contains(t, answered.Error.Message, tc.want)
		})
	}

	// Agent config tag writes run through tagsRefusal (which grandfathers previously stored tags).
	refusal, refused := tagsRefusal(map[string]string{"env": "prod\x00drop"}, nil)
	require.True(t, refused)
	require.Equal(t, codeValidationFailed, refusal.Code)
	require.Contains(t, refusal.Message, `tags: the value of the tag "env" cannot contain a NUL character`)
}

func TestStreamStartValidate(t *testing.T) {
	require.NoError(t, (start{
		AgentID: strings.Repeat("a", validation.MaxIDBytes),
		CallID:  strings.Repeat("c", validation.MaxIDBytes),
		Tags:    map[string]string{"env": "prod"},
	}).Validate())

	require.ErrorContains(t, (start{
		AgentID: strings.Repeat("a", validation.MaxIDBytes+1),
	}).Validate(), "agent_id must have 255 bytes or fewer")

	require.ErrorContains(t, (start{
		AgentID: "agent\x001",
	}).Validate(), "agent_id cannot contain a NUL character")

	require.ErrorContains(t, (start{
		CallID: strings.Repeat("c", validation.MaxIDBytes+1),
	}).Validate(), "call_id must have 255 bytes or fewer")

	require.ErrorContains(t, (start{
		CallID: "call\x001",
	}).Validate(), "call_id cannot contain a NUL character")

	require.ErrorContains(t, (start{
		Tags: map[string]string{"env": "prod\x00drop"},
	}).Validate(), `the value of the tag "env" cannot contain a NUL character`)
}
