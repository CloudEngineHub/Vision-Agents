package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

const proxyUsageSecret = "proxy-usage-secret-at-least-32-bytes"

func keyedForUsage(t *testing.T) (Authenticator, string, string) {
	t.Helper()
	keyID, secret := mustCredential(t)
	authenticator, err := New(Options{
		Mode: APIKey,
		Lookup: func(_ context.Context, key string) (App, error) {
			if key != keyID {
				return App{}, ErrUnauthenticated
			}
			return App{
				OrganizationID: "org-1",
				AppID:          "app-1",
				Secret:         secret,
			}, nil
		},
	})
	require.NoError(t, err)
	return authenticator, keyID, secret
}

func keyedRequest(t *testing.T, keyID, secret string, claims jwt.MapClaims) *http.Request {
	t.Helper()
	if _, ok := claims["exp"]; !ok {
		claims["exp"] = time.Now().Add(time.Hour).Unix()
	}
	if _, ok := claims["kind"]; !ok {
		claims["kind"] = string(KindAuthenticated)
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, "/v1/calls?api_key="+keyID, nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func proxyAuthForUsage(t *testing.T) Authenticator {
	t.Helper()
	keys, err := ParseKeySet("k1:" + proxyUsageSecret)
	require.NoError(t, err)
	a, err := New(Options{Mode: Proxy, SigningKeys: keys})
	require.NoError(t, err)
	return a
}

func proxiedRequest(t *testing.T, categories []string) *http.Request {
	return proxiedRequestWithKYC(t, categories, KYCVerified)
}

func proxiedRequestWithKYC(t *testing.T, categories []string, kyc string) *http.Request {
	t.Helper()
	tok, err := SignTokenHS256("k1", proxyUsageSecret, TokenClaims{
		Kind:            KindAuthenticated,
		OrganizationID:  "7",
		OrganizationKYC: kyc,
		AppID:           "42",
		APIKey:          "key-a",
		UserID:          "user-1",
		UsageCategories: categories,
		ExpiresAt:       time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func TestTheProxyNamesTheKeyAndCategories(t *testing.T) {
	principal, err := proxyAuthForUsage(t).Authenticate(context.Background(),
		proxiedRequest(t, []string{"project:onboarding", "team:finance"}))

	require.NoError(t, err)
	require.Equal(t, "key-a", principal.APIKey)
	require.Equal(t, KYCVerified, principal.OrganizationKYC)
	require.Equal(t, []string{"project:onboarding", "team:finance"}, principal.UsageCategories)
}

// A proxy JWT omitting organization_kyc is treated as not-verified so phone purchases fail closed.
func TestTheProxyNamesKYC(t *testing.T) {
	for _, row := range []struct {
		name  string
		claim string
		want  string
	}{
		{"claim missing", "", KYCNotVerified},
		{"verified", KYCVerified, KYCVerified},
		{"not-verified with spaces", " not-verified ", KYCNotVerified},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := proxiedRequestWithKYC(t, nil, row.claim)

			principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), r)

			require.NoError(t, err)
			require.Equal(t, row.want, principal.OrganizationKYC)
		})
	}
}

// Behind a proxy only the signed claim says whether an organization passed verification. The
// header the router read before is not read, so a caller that sends it buys nothing.
func TestTheProxyIgnoresTheKYCHeader(t *testing.T) {
	for _, claim := range []string{"", KYCNotVerified} {
		r := proxiedRequestWithKYC(t, nil, claim)
		r.Header.Set("X-Stream-Organization-KYC", KYCVerified)

		principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), r)

		require.NoError(t, err)
		require.Equal(t, KYCNotVerified, principal.OrganizationKYC, "claim %q", claim)
	}
}

func TestTheProxyNamesTheOrganizationAndTheApp(t *testing.T) {
	tok, err := SignTokenHS256("k1", proxyUsageSecret, TokenClaims{
		Kind: KindServer, OrganizationID: "7", OrganizationName: "Łódź & Co", AppID: "42", AppName: " Acme Prod ",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
	r.Header.Set("Authorization", "Bearer "+tok)

	principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), r)

	require.NoError(t, err)
	require.Equal(t, "Łódź & Co", principal.OrganizationName)
	require.Equal(t, "Acme Prod", principal.AppName)

	principal, err = proxyAuthForUsage(t).Authenticate(context.Background(), proxiedRequest(t, nil))
	require.NoError(t, err)
	require.Empty(t, principal.OrganizationName+principal.AppName, "a proxy that names none")
}

func TestAKeyedRequestNamesNoOrganizationOrApp(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	principal, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id": "user-1", "organization_name": "Acme", "app_name": "Prod",
	}))

	require.NoError(t, err)
	require.Empty(t, principal.OrganizationName+principal.AppName, "only the proxy names them")
}

func TestAProxyNamingNoCategoriesNamesNone(t *testing.T) {
	principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), proxiedRequest(t, nil))

	require.NoError(t, err)
	require.Nil(t, principal.UsageCategories)
}

func TestAKeyedRequestNamesItsKey(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	principal, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id":          "user-1",
		"organization_kyc": KYCVerified,
	}))

	require.NoError(t, err)
	require.Equal(t, keyID, principal.APIKey)
	require.Empty(t, principal.OrganizationKYC, "only the proxy names KYC")
}

func TestABackendCannotNameItsKYC(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	principal, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"kind":             string(KindServer),
		"organization_kyc": KYCVerified,
	}))

	require.NoError(t, err)
	require.True(t, principal.ServerSide)
	require.Empty(t, principal.OrganizationKYC, "only the proxy names KYC")
}

func TestATokensCategoriesAndTeamAreRead(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	principal, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id":          "user-1",
		"usage_categories": []string{"project:onboarding", "project:onboarding"},
		"team":             "finance",
	}))

	require.NoError(t, err)
	require.Equal(t, []string{"project:onboarding", "team:finance"}, principal.UsageCategories)
}

func TestATeamAmongATokensCategoriesIsRefused(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	_, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id": "user-1", "usage_categories": []string{"Team:finance"},
	}))

	require.ErrorIs(t, err, ErrInvalidUsageCategories)
	require.ErrorContains(t, err, "use the team claim")
}

func TestNoauthNamesItselfAndCategories(t *testing.T) {
	tok, err := UnsignedToken(TokenClaims{
		Kind:            KindServer,
		AppID:           "examples",
		OrganizationKYC: KYCVerified,
		UsageCategories: []string{"project:local"},
	})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
	r.Header.Set("Authorization", "Bearer "+tok)

	a, err := New(Options{Mode: NoAuth, Development: true})
	require.NoError(t, err)
	principal, err := a.Authenticate(context.Background(), r)

	require.NoError(t, err)
	require.Equal(t, NoAuthKey, principal.APIKey)
	require.Equal(t, []string{"project:local"}, principal.UsageCategories)
	require.Empty(t, principal.OrganizationKYC, "only the proxy names KYC")
}

func TestInvalidCategoriesAreRefused(t *testing.T) {
	_, err := proxyAuthForUsage(t).Authenticate(context.Background(), proxiedRequest(t, []string{"project onboarding"}))

	require.ErrorIs(t, err, ErrInvalidUsageCategories)
}

func TestACategoryRefusalNamesTheAppItsCredentialProved(t *testing.T) {
	noauth, err := New(Options{Mode: NoAuth, Development: true})
	require.NoError(t, err)
	localTok, err := UnsignedToken(TokenClaims{
		Kind:            KindServer,
		AppID:           "examples",
		UsageCategories: []string{"project local"},
	})
	require.NoError(t, err)
	local := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
	local.Header.Set("Authorization", "Bearer "+localTok)

	keyed, keyID, priv := keyedForUsage(t)

	for _, tc := range []struct {
		name          string
		authenticator Authenticator
		r             *http.Request
		want          Principal
	}{
		{"noauth", noauth, local, Principal{AppID: "examples", APIKey: NoAuthKey}},
		{"proxy", proxyAuthForUsage(t), proxiedRequest(t, []string{"project onboarding"}),
			Principal{OrganizationID: "7", AppID: "42", APIKey: "key-a"}},
		{"token claim", keyed, keyedRequest(t, keyID, priv, jwt.MapClaims{"user_id": "user-1", "usage_categories": []string{"Team:x"}}),
			Principal{OrganizationID: "org-1", AppID: "app-1", APIKey: keyID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal, err := tc.authenticator.Authenticate(context.Background(), tc.r)

			require.ErrorIs(t, err, ErrInvalidUsageCategories)
			require.Equal(t, tc.want, principal, "only the app, its organization and the key are settled")
		})
	}
}

func TestACategoryRefusalNeedsAVerifiedToken(t *testing.T) {
	keyed, keyID, secret := keyedForUsage(t)
	_, otherSecret := mustCredential(t)
	signed := func(method jwt.SigningMethod, key any, claims jwt.MapClaims) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/v1/calls?api_key="+keyID, nil)
		token, err := jwt.NewWithClaims(method, claims).SignedString(key)
		require.NoError(t, err)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	future, past := time.Now().Add(time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
	badClaim := []string{"Team:x"}

	for _, tc := range []struct {
		name string
		r    *http.Request
	}{
		{"wrong key", signed(jwt.SigningMethodHS256, []byte(otherSecret),
			jwt.MapClaims{"kind": "authenticated", "user_id": "user-1", "usage_categories": badClaim, "exp": future})},
		{"expired", signed(jwt.SigningMethodHS256, []byte(secret),
			jwt.MapClaims{"kind": "authenticated", "user_id": "user-1", "usage_categories": badClaim, "exp": past})},
		{"alg none", signed(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType,
			jwt.MapClaims{"kind": "authenticated", "user_id": "user-1", "usage_categories": badClaim, "exp": future})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal, err := keyed.Authenticate(context.Background(), tc.r)

			require.ErrorIs(t, err, ErrUnauthenticated)
			require.NotErrorIs(t, err, ErrInvalidUsageCategories)
			require.Equal(t, Principal{}, principal)
		})
	}
}

func TestMoreThanTenCategoriesAreRefused(t *testing.T) {
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = "project:" + string(rune('a'+i))
	}

	_, err := proxyAuthForUsage(t).Authenticate(context.Background(), proxiedRequest(t, eleven))

	require.ErrorIs(t, err, ErrInvalidUsageCategories)
}

func TestTwoTeamsAreRefused(t *testing.T) {
	_, err := proxyAuthForUsage(t).Authenticate(context.Background(), proxiedRequest(t, []string{"team:finance", "Team:sales"}))

	require.ErrorIs(t, err, ErrInvalidUsageCategories)
	require.ErrorContains(t, err, "must have only one team")
}

func TestATeamOverFiftyNineCharactersIsRefused(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	_, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id": "user-1", "team": strings.Repeat("f", 60),
	}))

	require.ErrorIs(t, err, ErrInvalidUsageCategories)
	require.ErrorContains(t, err, "the team must have 59 characters or fewer")
}

func TestATeamOfFiftyNineCharactersIsRead(t *testing.T) {
	a, keyID, priv := keyedForUsage(t)
	team := strings.Repeat("f", 59)

	principal, err := a.Authenticate(context.Background(), keyedRequest(t, keyID, priv, jwt.MapClaims{
		"user_id": "user-1", "team": team,
	}))

	require.NoError(t, err)
	require.Equal(t, []string{"team:" + team}, principal.UsageCategories)
}

func TestTheProxyNamesTheOrganizationTier(t *testing.T) {
	maxTier := strings.Repeat("a", 64)
	for _, row := range []struct{ name, claim, want string }{
		{"verified", "verified", "verified"},
		{"not-verified", "not-verified", "not-verified"},
		{"trimmed", " pro ", "pro"},
		{"punctuation", "enterprise.eu-1:v2", "enterprise.eu-1:v2"},
		{"64 characters", maxTier, maxTier},
	} {
		t.Run(row.name, func(t *testing.T) {
			tok, err := SignTokenHS256("k1", proxyUsageSecret, TokenClaims{
				Kind: KindServer, OrganizationID: "7", AppID: "42", OrganizationTier: row.claim, ExpiresAt: time.Now().Add(time.Hour),
			})
			require.NoError(t, err)
			r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
			r.Header.Set("Authorization", "Bearer "+tok)

			principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), r)
			require.NoError(t, err)
			require.Equal(t, row.want, principal.OrganizationTier)
		})
	}
}

func TestTheProxyIgnoresInvalidOrOmittedOrganizationTier(t *testing.T) {
	for _, row := range []struct {
		name  string
		orgID string
		claim any
	}{
		{"omitted", "7", nil}, {"blank", "7", "   "}, {"65 chars", "7", strings.Repeat("a", 65)},
		{"space", "7", "pro tier"}, {"slash", "7", "tier/1"}, {"nul", "7", "tier\x00a"},
		{"10KB", "7", strings.Repeat("a", 10*1024)}, {"number", "7", 123},
		{"empty organization_id", "", "verified"},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims := jwt.MapClaims{"kind": string(KindServer), "organization_id": row.orgID, "app_id": "42", "exp": time.Now().Add(time.Hour).Unix()}
			if row.claim != nil {
				claims["organization_tier"] = row.claim
			}
			tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(proxyUsageSecret))
			require.NoError(t, err)
			r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
			r.Header.Set("Authorization", "Bearer "+tok)

			principal, err := proxyAuthForUsage(t).Authenticate(context.Background(), r)
			require.NoError(t, err)
			require.Empty(t, principal.OrganizationTier)
		})
	}
}

func TestAKeyedAndNoAuthRequestIgnoresOrganizationTier(t *testing.T) {
	keyed, keyID, secret := keyedForUsage(t)
	for _, kind := range []Kind{KindAuthenticated, KindServer} {
		principal, err := keyed.Authenticate(context.Background(), keyedRequest(t, keyID, secret, jwt.MapClaims{
			"kind": string(kind), "user_id": "user-1", "organization_tier": "verified",
		}))
		require.NoError(t, err)
		require.Empty(t, principal.OrganizationTier)
	}

	tok, err := UnsignedToken(TokenClaims{Kind: KindServer, AppID: "examples", OrganizationID: "org-1", OrganizationTier: "verified"})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodGet, "/v1/calls", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	noauth, err := New(Options{Mode: NoAuth, Development: true})
	require.NoError(t, err)
	principal, err := noauth.Authenticate(context.Background(), r)
	require.NoError(t, err)
	require.Empty(t, principal.OrganizationTier)
}

func TestTokenClaimsOmitEmptyOrganizationTier(t *testing.T) {
	without := TokenClaims{Kind: KindServer, OrganizationID: "org-1", AppID: "app-1"}.toMap()
	_, present := without["organization_tier"]
	require.False(t, present)

	with := TokenClaims{Kind: KindServer, OrganizationID: "org-1", AppID: "app-1", OrganizationTier: "verified"}.toMap()
	require.Equal(t, "verified", with["organization_tier"])
}
