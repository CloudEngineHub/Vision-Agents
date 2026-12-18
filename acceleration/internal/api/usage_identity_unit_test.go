package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

func TestToAttributionCarriesOrganizationTierAndCallerFields(t *testing.T) {
	got := toAttribution(auth.Principal{
		OrganizationID: "org-1", OrganizationTier: "tier-a", OrganizationKYC: auth.KYCVerified,
		APIKey: "vak_1", UserID: "user-1", Kind: auth.KindAuthenticated, UsageCategories: []string{"project:onboarding", "team:eng"},
	})
	require.Equal(t, routing.Attribution{
		OrganizationID: "org-1", OrganizationTier: "tier-a", OrganizationKYC: auth.KYCVerified,
		APIKey: "vak_1", UserID: "user-1", CallerKind: routing.CallerUser, UsageCategories: []string{"project:onboarding", "team:eng"},
	}, got)

	anon := toAttribution(auth.Principal{OrganizationID: "org-1", APIKey: "vak_1", UserID: "unverified-name", Kind: auth.KindAnonymous})
	require.Equal(t, routing.Attribution{OrganizationID: "org-1", APIKey: "vak_1", CallerKind: routing.CallerAnonymous}, anon)
}

func TestWrapAppHTTPAttachesOrganizationTierWithoutPolicies(t *testing.T) {
	const signingSecret = "proxy-unit-signing-secret-32bytes"
	keys, err := auth.ParseKeySet("k1:" + signingSecret)
	require.NoError(t, err)
	proxyAuth, err := auth.New(auth.Options{Mode: auth.Proxy, SigningKeys: keys})
	require.NoError(t, err)

	routes := chi.NewRouter()
	routes.Get("/v1/agents/configs", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &Server{mux: routes, authenticator: proxyAuth, authMode: auth.Proxy, logger: slog.New(slog.DiscardHandler)}

	var got routing.Attribution
	handler := srv.wrapAppHTTP(false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = routing.AttributionFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	send := func(orgID string) {
		tok, err := auth.SignTokenHS256("k1", signingSecret, auth.TokenClaims{
			Kind: auth.KindServer, OrganizationID: orgID, OrganizationTier: "verified", AppID: "app-1", ExpiresAt: time.Now().Add(time.Hour),
		})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodGet, "/v1/agents/configs", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	}

	send("org-1")
	require.Equal(t, routing.Attribution{
		OrganizationID: "org-1", OrganizationTier: "verified", OrganizationKYC: auth.KYCNotVerified, CallerKind: routing.CallerServer,
	}, got)
	send("")
	require.Equal(t, routing.Attribution{
		OrganizationKYC: auth.KYCNotVerified, CallerKind: routing.CallerServer,
	}, got)
}
