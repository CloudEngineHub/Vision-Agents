package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing/routingtest"
)

// A router whose app middleware has no authentication wired must not start and serve open routes.
// Every app middleware with no Auth wired must stop the router from starting, never serve.
func TestAppMiddlewareWithNoAuthWiredFailsAtMount(t *testing.T) {
	for name, mw := range map[string]routing.Middleware{
		"RequireApp":     (&routes.Deps{}).RequireApp(),
		"AllowAnonymous": (&routes.Deps{}).AllowAnonymous(),
	} {
		t.Run(name+"/raw", func(t *testing.T) {
			r := routing.New(routing.WithOpenAPI(routingtest.Config()))
			r.Middleware(mw).Get("/x", routing.HTTP(okHandler("reached")))
			require.Panics(t, func() { r.Handler() })
		})
	}
}

// ServerOnly with no Auth never reaches the handler.
func TestServerOnlyWithNoAuthWiredNeverReachesTheHandler(t *testing.T) {
	r := routing.New(routing.WithOpenAPI(routingtest.Config()))
	r.Middleware(apiauth.ServerOnly{}).Get("/x", routing.HTTP(okHandler("reached")))
	h := r.Handler()
	rec := httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	require.NotEqual(t, "reached", rec.Body.String())
}

// A nil Deps refuses rather than serves.
func TestRequireAppOfNoDepsPanics(t *testing.T) {
	var d *routes.Deps
	require.Panics(t, func() { _ = d.RequireApp().Handle(okHandler("reached")) })
}

func TestAppMiddlewareOfAHumaOperationWithNoAuthWiredFailsAtMount(t *testing.T) {
	for name, mw := range map[string]routing.Middleware{
		"RequireApp":     (&routes.Deps{}).RequireApp(),
		"AllowAnonymous": (&routes.Deps{}).AllowAnonymous(),
	} {
		t.Run(name, func(t *testing.T) {
			require.Panics(t, func() { mw.(routing.HumaMiddleware).HumaMiddleware() })
		})
	}
}
