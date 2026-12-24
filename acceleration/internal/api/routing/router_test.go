package routing_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing/routingtest"
)

type traceMiddleware struct {
	tag   string
	trace *[]string
}

func (m traceMiddleware) Handle(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*m.trace = append(*m.trace, m.tag)
		next.ServeHTTP(w, r)
	})
}

type authGuardMiddleware struct {
	header string
}

func (m authGuardMiddleware) Handle(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(m.header) == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type roleGuardMiddleware struct {
	required string
}

func (m roleGuardMiddleware) Handle(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Role") != m.required {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type humaOpRecorder struct {
	ops *[]string
}

func (m humaOpRecorder) Handle(next http.Handler) http.Handler { return next }

func (m humaOpRecorder) HumaMiddleware() func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		*m.ops = append(*m.ops, ctx.Operation().OperationID)
		next(ctx)
	}
}

type pingInput struct {
	ID string `path:"id"`
}

type pingOutput struct {
	Body struct {
		ID string `json:"id"`
	}
}

type pingController struct{}

func (pingController) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "getPing",
		Summary: "Ping",
		Access:  endpoint.AccessServerOnly,
	}
}

func (pingController) Handle(_ context.Context, in *pingInput) (*pingOutput, error) {
	out := &pingOutput{}
	out.Body.ID = in.ID
	return out, nil
}

func newTestRouter(t *testing.T, opts ...routing.Option) *routing.Router {
	t.Helper()
	all := append([]routing.Option{routing.WithOpenAPI(routingtest.Config())}, opts...)
	return routing.New(all...)
}

func TestRouterMethodsPrefixesGroupsAndImmutability(t *testing.T) {
	route := newTestRouter(t)

	route.Get("/health", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})).Name("Health")

	admin := route.Prefix("/v1/manage")
	admin.Get("/", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("manage-root"))
	}))
	admin.Prefix("/users").Group(func(route *routing.Router) {
		route.Get("/{id}", routing.HTTP(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("user:" + chi.URLParam(r, "id")))
		})).Name("ShowUser")
		route.Post("/", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
		}))
	})

	// Registering on the original router must not inherit /v1/manage.
	route.Match([]string{http.MethodGet, http.MethodPost}, "/answer/{token}", routing.HTTP(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Method + ":" + chi.URLParam(r, "token")))
	})).Name("Answer")

	h := route.Handler()

	for _, tc := range []struct {
		method, path string
		wantStatus   int
		wantBody     string
	}{
		{http.MethodGet, "/health", http.StatusOK, "ok"},
		{http.MethodGet, "/v1/manage", http.StatusOK, "manage-root"},
		{http.MethodGet, "/v1/manage/users/42", http.StatusOK, "user:42"},
		{http.MethodPost, "/v1/manage/users", http.StatusCreated, ""},
		{http.MethodGet, "/answer/tok1", http.StatusOK, "GET:tok1"},
		{http.MethodPost, "/answer/tok1", http.StatusOK, "POST:tok1"},
		{http.MethodDelete, "/answer/tok1", http.StatusMethodNotAllowed, ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, tc.wantStatus, rec.Code, "%s %s", tc.method, tc.path)
		if tc.wantBody != "" {
			require.Equal(t, tc.wantBody, rec.Body.String(), "%s %s", tc.method, tc.path)
		}
	}
}

func TestRouterMiddlewareOrderAndWithout(t *testing.T) {
	route := newTestRouter(t)
	var trace []string

	route.Prefix("/v1").
		Middleware(
			traceMiddleware{tag: "outer", trace: &trace},
			authGuardMiddleware{header: "Authorization"},
		).
		Group(func(route *routing.Router) {
			route.Middleware(roleGuardMiddleware{required: "server"}).Group(func(route *routing.Router) {
				route.Get("/protected", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
					trace = append(trace, "handler")
					w.WriteHeader(http.StatusOK)
				})).Middleware(traceMiddleware{tag: "route", trace: &trace})

				// Exclude only roleGuardMiddleware on a single route.
				route.Get("/client-ok", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				})).Without(roleGuardMiddleware{})
			})

			// Exclude authGuardMiddleware on a public subgroup.
			route.Without(authGuardMiddleware{}).Get("/status", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
		})

	h := route.Handler()

	// Missing auth -> 401 on /v1/protected, but /v1/status succeeds.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/protected", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	// Auth present, wrong role -> 403 on /v1/protected, 200 on /v1/client-ok.
	req := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/client-ok", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// Full middleware order: outer -> route -> handler.
	trace = nil
	req = httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("X-Role", "server")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []string{"outer", "route", "handler"}, trace)
}

func TestRouterUnifiedControllersHTTPAndLegacyHuma(t *testing.T) {
	var named []string
	var humaOps []string
	route := newTestRouter(t, routing.WithOperationNamer(func(_ context.Context, name string) {
		named = append(named, name)
	}))

	// 1. Raw net/http handler via routing.HTTP.
	route.Prefix("/v1/agents").Name("Agents.").Group(func(route *routing.Router) {
		route.Get("/socket", routing.HTTP(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).Name("OpenSocket")
	})

	// 2. Typed endpoint.Controller passed directly to route.Get.
	route.Prefix("/v1/pings").
		Middleware(authGuardMiddleware{header: "Authorization"}, humaOpRecorder{ops: &humaOps}).
		Group(func(route *routing.Router) {
			route.Get("/{id}", pingController{})
		})

	// 3. Legacy Huma (operation, handler) passed via routing.LegacyHumaController.
	type legacyOut struct {
		Body struct {
			Legacy bool `json:"legacy"`
		}
	}
	legacyCtrl := routing.LegacyHumaController(huma.Operation{
		OperationID: "getLegacyPing",
		Summary:     "Legacy ping",
	}, func(_ context.Context, _ *struct{}) (*legacyOut, error) {
		out := &legacyOut{}
		out.Body.Legacy = true
		return out, nil
	})
	route.Prefix("/v1/legacy").
		Middleware(authGuardMiddleware{header: "Authorization"}, humaOpRecorder{ops: &humaOps}).
		Group(func(route *routing.Router) {
			route.Get("/ping", legacyCtrl)
			route.Get("/public", legacyCtrl).Without(authGuardMiddleware{}).Name("getLegacyPublic")
		})

	// Bind onto an *http.Server and verify routing + OpenAPI.
	srv := &http.Server{}
	route.Bind(srv)
	require.NotNil(t, srv.Handler)

	require.Equal(t, map[string]string{
		"GET /v1/agents/socket": "Agents.OpenSocket",
	}, route.OperationNames())

	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/agents/socket", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []string{"Agents.OpenSocket"}, named)

	// Controller route enforces auth and runs HumaMiddleware.
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/pings/abc", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	req := httptest.NewRequest(http.MethodGet, "/v1/pings/abc", nil)
	req.Header.Set("Authorization", "Bearer ok")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"id":"abc"`)

	// LegacyHumaController route inherits auth and Without() overrides work per-route.
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/legacy/ping", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/legacy/ping", nil)
	req.Header.Set("Authorization", "Bearer ok")
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"legacy":true`)

	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/legacy/public", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []string{"getPing", "getLegacyPing", "getLegacyPublic"}, humaOps)

	// OpenAPI contains both the controller and legacy Huma operations.
	doc := route.OpenAPI()
	require.NotNil(t, doc)
	require.Contains(t, doc.Paths, "/v1/pings/{id}")
	require.Contains(t, doc.Paths, "/v1/legacy/ping")
	require.Contains(t, doc.Paths, "/v1/legacy/public")

	// Routes() lists HTTP, controller, and legacy Huma routes.
	var paths []string
	for _, info := range route.Routes() {
		paths = append(paths, info.Method+" "+info.Path)
	}
	require.ElementsMatch(t, []string{
		"GET /v1/agents/socket",
		"GET /v1/pings/{id}",
		"GET /v1/legacy/ping",
		"GET /v1/legacy/public",
	}, paths)
}

func TestRouterValidatorsOnHumaGroup(t *testing.T) {
	route := newTestRouter(t)

	errDisabled := huma.Error400BadRequest("feature disabled")
	route.Prefix("/v1/pings").
		With(humabind.Require(false, errDisabled)).
		Group(func(route *routing.Router) {
			route.Get("/{id}", pingController{})
		})

	h := route.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/pings/1", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.True(t, strings.Contains(rec.Body.String(), "feature disabled"))
}
