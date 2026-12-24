package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing/routingtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/shardroute"
)

func okHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}
}

func TestRouteFilesWirePrefixesAndAuthFromDeps(t *testing.T) {
	router := routing.New(routing.WithOpenAPI(routingtest.Config()))

	var logHits int
	d := &routes.Deps{
		AppAuth: &apiauth.AppAuth{
			WrapHTTP: func(allowAnonymous bool, next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if app := r.Header.Get("X-Test-App"); app != "" {
						r = r.WithContext(reqctx.WithCustomer(r.Context(), app))
					}
					next.ServeHTTP(w, r)
				})
			},
			RefuseUnauthenticated: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			},
			RefuseClientSide: func(w http.ResponseWriter, r *http.Request) bool {
				if r.Header.Get("X-Test-Kind") != "server" {
					w.WriteHeader(http.StatusForbidden)
					return true
				}
				return false
			},
			// This test is about which routes sit behind auth; permissions are PermissionsSuite's.
			RefuseWithoutPermission: func(http.ResponseWriter, *http.Request, string) bool { return false },
		},
		ManageAuth: &apiauth.ManageAuth{
			Authenticator: manageStub{},
			WriteError: func(w http.ResponseWriter, _ *http.Request, err error) {
				switch err {
				case auth.ErrForbidden:
					w.WriteHeader(http.StatusForbidden)
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			},
		},
		RequestLog: routing.MiddlewareFunc(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				logHits++
				next.ServeHTTP(w, r)
			})
		}),
		Health:              routing.HTTP(okHandler("healthy")),
		CreateGuest:         routing.HTTP(okHandler("guest")),
		WatchSession:        okHandler("watch"),
		OpenSocketSession:   okHandler("socket"),
		ListAgentLogs:       okHandler("logs"),
		StreamAgentLogs:     okHandler("logs-stream"),
		GetAgentLog:         okHandler("log"),
		UploadKnowledgeFile: okHandler("knowledge"),
		ExportData:          okHandler("export"),
		ImportData:          okHandler("import"),
		ListDataChanges:     okHandler("changes"),
		StreamModality:      okHandler("stream"),
		DispatchCalls:       okHandler("dispatch"),
		ProxyConnection:     okHandler("proxy"),
		RegisterLegacyActivity: func(route *routing.Router) {
			route.Get("/activity", routing.HTTP(okHandler("activity")))
		},
		RegisterLegacyAdmin: func(route *routing.Router) {
			route.Get("/status", routing.HTTP(okHandler("manage-status")))
		},
		Webhooks: routes.WebhookHandlers{
			AnswerPhoneCall:            okHandler("answer"),
			ReceiveCallStatus:          okHandler("status"),
			ReceiveCallMachine:         okHandler("machine"),
			ReceiveCallEvent:           okHandler("phone-hook"),
			ReceiveTelnyxCall:          okHandler("telnyx"),
			ReceiveTelnyxEvent:         okHandler("telnyx-event"),
			ReceiveTwilioCall:          okHandler("twilio"),
			ReceiveTwilioEvent:         okHandler("twilio-event"),
			ReceiveDLCReport:           okHandler("dlc"),
			ReceiveMessageEvent:        okHandler("chat-hook"),
			ReceiveChatInbound:         okHandler("chat-inbound"),
			ReceiveConnectorEvent:      okHandler("connector-event"),
			ReceiveProviderAppEvent:    okHandler("provider-event"),
			AnswerProviderAppHandshake: okHandler("provider-handshake"),
			ReceiveConnectionEvent:     okHandler("mcp-event"),
			ReceiveChannelMessage:      okHandler("channel"),
		},
		Consent: routes.ConsentHandlers{
			ServeLaunch:         okHandler("launch-get"),
			HandOffLaunch:       okHandler("launch-post"),
			FinishConsent:       okHandler("callback"),
			ServeClientMetadata: okHandler("metadata"),
		},
		Peers: routes.PeerHandlers{
			DeliverScheduled:  okHandler("scheduled"),
			AnswerChatInbound: okHandler("peer-chat"),
			AcceptTask:        okHandler("task"),
			AnswerThreadTurn:  okHandler("thread"),
			EndUnanswered:     okHandler("unanswered"),
			TellMachine:       okHandler("peer-machine"),
		},
	}

	routes.All(router, d)
	srv := &http.Server{}
	router.Bind(srv)

	// Public route requires no auth and runs request log middleware.
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, logHits)

	// Anonymous guest route allows unauthenticated callers.
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/agents/guests", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	// Client socket requires app auth (401 without), allows client-side callers (200 with app).
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agents/socket", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	req := httptest.NewRequest(http.MethodGet, "/v1/agents/socket", nil)
	req.Header.Set("X-Test-App", "app-1")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// Server-only streams refuse client-side callers (403) and allow server callers (200).
	req = httptest.NewRequest(http.MethodGet, "/v1/agents/logs", nil)
	req.Header.Set("X-Test-App", "app-1")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/agents/logs", nil)
	req.Header.Set("X-Test-App", "app-1")
	req.Header.Set("X-Test-Kind", "server")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// Management routes inherit /v1/manage prefix and scope enforcement from Deps.
	req = httptest.NewRequest(http.MethodGet, "/v1/manage/activity", nil)
	req.Header.Set("X-Test-Scope", auth.ScopeActivityRead)
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/manage/status", nil)
	req.Header.Set("X-Test-Scope", auth.ScopeActivityRead)
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/manage/status", nil)
	req.Header.Set("X-Test-Scope", auth.ScopeManage)
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// Canonical webhook, consent, and peer paths must match package constants.
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodPost, phone.CallHookPath},
		{http.MethodPost, phone.TwilioCallHookPath},
		{http.MethodPost, dlc.HookPath},
		{http.MethodPost, chat.MessageHookPath},
		{http.MethodPost, channels.HookPath + "tok"},
		{http.MethodPost, mcpevents.Path + "tok"},
		{http.MethodPost, shardroute.TaskEnqueuePath},
		{http.MethodPost, shardroute.EventDispatchPath},
		{http.MethodGet, "/.well-known/oauth-client-metadata"},
		{http.MethodGet, "/v1/agents/connectors/oauth/callback"},
	} {
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusOK, rec.Code, "%s %s", tc.method, tc.path)
	}
}

type manageStub struct{}

func (manageStub) AuthenticateManage(_ context.Context, r *http.Request, allowedScopes ...string) (auth.ManagePrincipal, error) {
	scope := r.Header.Get("X-Test-Scope")
	if scope == "" {
		return auth.ManagePrincipal{}, auth.ErrUnauthenticated
	}
	for _, allowed := range allowedScopes {
		if scope == allowed {
			return auth.ManagePrincipal{Scope: scope, ActorID: "staff-1"}, nil
		}
	}
	return auth.ManagePrincipal{}, auth.ErrForbidden
}
