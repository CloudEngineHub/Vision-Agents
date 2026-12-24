package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// hookRequest is a hook request holding a token signed with testKeyOne under kid.
func hookRequest(t *testing.T, kid string, claims TokenClaims) *http.Request {
	t.Helper()
	token, err := SignTokenHS256(kid, testKeyOne, claims)
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/hooks/stream", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

// hookClaims are the claims of a token of kind for app 1234 that has not expired.
func hookClaims(kind Kind) TokenClaims {
	return TokenClaims{Kind: kind, AppID: "1234", ExpiresAt: time.Now().Add(time.Minute)}
}

func hookKeys(t *testing.T) KeySet {
	t.Helper()
	keys, err := ParseKeySet("v1:" + testKeyOne)
	require.NoError(t, err)
	return keys
}

func TestAHookTokenNamesItsApp(t *testing.T) {
	r := hookRequest(t, "v1", hookClaims(KindHook))

	require.Equal(t, "1234", HookApp(r, hookKeys(t)))
}

func TestAServerTokenNamesNoHookApp(t *testing.T) {
	r := hookRequest(t, "v1", hookClaims(KindServer))

	require.Empty(t, HookApp(r, hookKeys(t)))
}

func TestAHookTokenWithoutAKidNamesNoApp(t *testing.T) {
	r := hookRequest(t, "", hookClaims(KindHook))

	require.Empty(t, HookApp(r, hookKeys(t)))
}

func TestAHookTokenIsNoCallerOfTheAPI(t *testing.T) {
	proxy, err := New(Options{Mode: Proxy, SigningKeys: hookKeys(t)})
	require.NoError(t, err)
	r := hookRequest(t, "v1", hookClaims(KindHook))

	_, err = proxy.Authenticate(context.Background(), r)

	require.ErrorIs(t, err, ErrUnauthenticated)
}

func TestAHookTokenNamesItsAppUnderTheClaimNamesTheGatewayWrites(t *testing.T) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"kind": "hook", "app_id": "1234", "exp": time.Now().Add(time.Minute).Unix(),
	})
	token.Header["kid"] = "v1"
	signed, err := token.SignedString([]byte(testKeyOne))
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/hooks/stream", nil)
	r.Header.Set("Authorization", "Bearer "+signed)

	require.Equal(t, "1234", HookApp(r, hookKeys(t)))
}

func TestASignedHookTokenCarriesTheClaimNamesTheGatewayWrites(t *testing.T) {
	signed, err := SignTokenHS256("v1", testKeyOne, hookClaims(KindHook))
	require.NoError(t, err)

	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(signed, ".")[1])
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(payload, &claims))
	require.Equal(t, "hook", claims["kind"])
	require.Equal(t, "1234", claims["app_id"])
}
