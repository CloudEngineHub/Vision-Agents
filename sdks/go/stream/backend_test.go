package stream

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/gorilla/websocket"
)

// admit verifies an Authorization: Bearer <jwt> header and returns the user_id claim.
func admit(t *testing.T, header http.Header, secret string) (string, error) {
	t.Helper()
	raw := strings.TrimPrefix(header.Get(AuthorizationHeader), "Bearer ")
	if raw == "" || raw == header.Get(AuthorizationHeader) {
		return "", errNoToken
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(raw, claims,
		func(*jwt.Token) (any, error) { return []byte(secret), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	); err != nil {
		return "", err
	}
	user, _ := claims["user_id"].(string)
	return user, nil
}

// parseUnsignedClaims decodes an unsigned noauth JWT (alg unset, empty signature).
func parseUnsignedClaims(t *testing.T, header http.Header) jwt.MapClaims {
	t.Helper()
	raw := strings.TrimPrefix(header.Get(AuthorizationHeader), "Bearer ")
	if raw == "" || raw == header.Get(AuthorizationHeader) {
		t.Fatalf("missing Bearer token in %v", header)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[2] != "" {
		t.Fatalf("expected unsigned 3-part JWT, got %q", raw)
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var hdr map[string]any
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		t.Fatal(err)
	}
	if _, hasAlg := hdr["alg"]; hasAlg {
		t.Fatalf("noauth JWT header must leave alg unset, got %v", hdr)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

var (
	errNoToken = &admissionError{"Authorization Bearer token is required"}
)

type admissionError struct{ message string }

func (e *admissionError) Error() string { return e.message }

func TestABackendReadsTheEnvironmentForWhateverItWasNotTold(t *testing.T) {
	t.Setenv(URLEnv, "https://acceleration.example.com/")
	t.Setenv(CustomerEnv, "acme")

	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "https://acceleration.example.com" {
		t.Errorf("the url is %q, want the trailing slash gone", resolved.URL)
	}
	if resolved.CustomerID != "acme" {
		t.Errorf("the customer is %q", resolved.CustomerID)
	}
}

func TestWhatIsPassedInBeatsWhatTheEnvironmentSays(t *testing.T) {
	t.Setenv(URLEnv, "https://acceleration.example.com")
	t.Setenv(CustomerEnv, "acme")

	resolved, err := Backend{URL: "http://localhost:9999", CustomerID: "other"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "http://localhost:9999" || resolved.CustomerID != "other" {
		t.Errorf("resolved to %s as %s", resolved.URL, resolved.CustomerID)
	}
}

func TestABackendToldNothingIsTheHostedRouter(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(CustomerEnv, "")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != DefaultURL || !resolved.Authenticate {
		t.Errorf("resolved to %s, authenticating %v", resolved.URL, resolved.Authenticate)
	}
}

func TestARegionIsTheHostedRouterThere(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(RegionEnv, "")
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{Region: "us-east4"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "https://accelerate-us-east4.gcp.stream-io-api.com" || !resolved.Authenticate {
		t.Errorf("resolved to %s, authenticating %v", resolved.URL, resolved.Authenticate)
	}
}

func TestTheHostedRouterOutOfTheBoxIsTheNearestRegion(t *testing.T) {
	if DefaultURL != "https://accelerate.gcp.stream-io-api.com" {
		t.Errorf("the default is %s", DefaultURL)
	}
}

func TestTheNearestHostedRouterIsAuthenticated(t *testing.T) {
	t.Setenv(RegionEnv, "")
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	for _, url := range []string{"", "https://accelerate.gcp.stream-io-api.com/"} {
		t.Setenv(URLEnv, url)
		resolved, err := Backend{}.Resolve()
		if err != nil {
			t.Fatal(err)
		}
		if resolved.URL != DefaultURL || !resolved.Authenticate {
			t.Errorf("%q resolved to %s, authenticating %v", url, resolved.URL, resolved.Authenticate)
		}
	}
}

func TestTheHostedRouterInAnyRegionIsAuthenticated(t *testing.T) {
	t.Setenv(RegionEnv, "")
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	t.Setenv(URLEnv, "https://accelerate-europe-west4.gcp.stream-io-api.com")
	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Authenticate {
		t.Errorf("%s is not authenticated", resolved.URL)
	}
}

func TestARegionInTheEnvironmentGivesWayToAURLThere(t *testing.T) {
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(RegionEnv, "us-east4")

	t.Setenv(URLEnv, "http://localhost:8080")
	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "http://localhost:8080" {
		t.Errorf("resolved to %s", resolved.URL)
	}

	t.Setenv(URLEnv, "")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")
	resolved, err = Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "https://accelerate-us-east4.gcp.stream-io-api.com" || !resolved.Authenticate {
		t.Errorf("resolved to %s, authenticating %v", resolved.URL, resolved.Authenticate)
	}
}

func TestARegionPassedInBeatsAURLInTheEnvironment(t *testing.T) {
	t.Setenv(URLEnv, "http://localhost:8080")
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{Region: "europe-west4"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != "https://accelerate-europe-west4.gcp.stream-io-api.com" {
		t.Errorf("resolved to %s", resolved.URL)
	}
}

func TestAURLAndARegionTogetherAreRefused(t *testing.T) {
	_, err := Backend{URL: "https://acceleration.example.com", Region: "us-east4"}.Resolve()
	if err == nil {
		t.Fatal("a URL and a region resolved")
	}
}

func TestAnythingButARegionNameIsRefused(t *testing.T) {
	for _, name := range []string{"US-EAST4", "us-east4.evil.com/x", "us_east4", "useast4", "us-east"} {
		if _, err := (Backend{Region: name, CustomerID: "acme"}).Resolve(); err == nil {
			t.Errorf("%q resolved", name)
		}
	}
}

func TestABackendNobodyIsBilledForIsRefused(t *testing.T) {
	t.Setenv(URLEnv, "http://localhost:8080")
	t.Setenv(CustomerEnv, "")
	t.Setenv(APIKeyEnv, "")
	t.Setenv(APISecretEnv, "")

	_, err := (Backend{}).Resolve()
	if !errors.Is(err, ErrNoCredential) {
		t.Fatalf("resolved with %v, want a refusal naming the missing credential", err)
	}
	want := "stream: STREAM_API_KEY is not set: set Backend.APIKey or the STREAM_API_KEY environment variable, " +
		"or STREAM_ACCELERATION_APP_ID for a local noauth router"
	if err.Error() != want {
		t.Errorf("refused with %q, want %q", err, want)
	}
}

func TestTheHostedRouterWithoutAKeyNamesTheVariable(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(RegionEnv, "")
	t.Setenv(AppEnv, "")
	t.Setenv(CustomerEnv, "")
	t.Setenv(APIKeyEnv, "")
	t.Setenv(APISecretEnv, "")

	// An app id is no way into the hosted router, so the refusal does not offer one.
	_, err := (Backend{}).Resolve()
	want := "stream: STREAM_API_KEY is not set: set Backend.APIKey or the STREAM_API_KEY environment variable"
	if !errors.Is(err, ErrNoCredential) || err.Error() != want {
		t.Errorf("resolved with %v, want %q", err, want)
	}
}

func TestAKeyWithoutASecretNamesTheSecret(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(RegionEnv, "")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "")

	_, err := (Backend{}).Resolve()
	want := "stream: STREAM_API_SECRET is not set: set Backend.APISecret or the STREAM_API_SECRET environment " +
		"variable, or Backend.Token"
	if !errors.Is(err, ErrNoCredential) || err.Error() != want {
		t.Errorf("resolved with %v, want %q", err, want)
	}
}

func TestACredentialSaysWhoIsCallingWithoutACustomerID(t *testing.T) {
	t.Setenv(URLEnv, "https://acceleration.example.com")
	t.Setenv(CustomerEnv, "")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	// The proxy works the app out from the credential and strips the customer header, so
	// there is nothing left for a customer id to answer.
	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Authenticate || resolved.APIKey != "ntv9" || resolved.APISecret != "shh" {
		t.Errorf("the credential resolved to %q / %q", resolved.APIKey, resolved.APISecret)
	}
}

func TestACredentialLyingAroundDoesNotTurnAuthenticationOn(t *testing.T) {
	// A Stream key and secret are in the environment for video and chat whether or not this
	// router is reached through the proxy. Sending them anyway is not harmless: a router
	// with nothing in front of it reads stream-auth-type: jwt as an end user's device and
	// refuses it the paths that configure an agent.
	t.Setenv(URLEnv, "http://127.0.0.1:8098")
	t.Setenv(CustomerEnv, "support-local")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := resolved.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	claims := parseUnsignedClaims(t, credentials)
	if got, _ := claims["app_id"].(string); got != "support-local" {
		t.Errorf("the noauth app_id claim is %q, want support-local", got)
	}
	if got, _ := claims["kind"].(string); got != "server" {
		t.Errorf("the noauth kind claim is %q, want server", got)
	}
	for _, name := range []string{"X-Customer-Id", "X-Api-Key", "api_key", "Stream-Auth-Type", "X-Stream-User-Id"} {
		if got := credentials.Get(name); got != "" {
			t.Errorf("legacy header %s is set to %q", name, got)
		}
	}
}

func TestAskingToAuthenticateWithNothingToAuthenticateWithIsRefused(t *testing.T) {
	t.Setenv(URLEnv, "https://acceleration.example.com")
	t.Setenv(CustomerEnv, "acme")
	t.Setenv(APIKeyEnv, "")
	t.Setenv(APISecretEnv, "")

	// Falling back to the customer header would send a request the proxy refuses, and
	// report it as whatever the proxy says rather than as the missing credential it is.
	_, err := (Backend{Authenticate: true}).Resolve()
	want := "stream: STREAM_API_KEY is not set: set Backend.APIKey or the STREAM_API_KEY environment variable"
	if !errors.Is(err, ErrNoCredential) || err.Error() != want {
		t.Errorf("resolved with %v, want %q", err, want)
	}
}

func TestARequestForNoOneInParticularSpeaksForTheApp(t *testing.T) {
	backend := Backend{Authenticate: true, CustomerID: "acme", APIKey: "ntv9", APISecret: "shh"}
	credentials, err := backend.Credentials()
	if err != nil {
		t.Fatal(err)
	}

	user, err := admit(t, credentials, "shh")
	if err != nil {
		t.Fatalf("the proxy would refuse this: %v", err)
	}
	if user != "" {
		t.Errorf("the token names %q; a backend speaks for the app, which is what leaves the per-user limits out of it", user)
	}

	claims := claimsOf(t, credentials, "shh")
	if kind, _ := claims["kind"].(string); kind != "server" {
		t.Errorf("the token kind is %v, want server", claims["kind"])
	}
}

func TestARequestMadeForSomeoneNamesThem(t *testing.T) {
	credentials, err := Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh", UserID: "alice"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}

	user, err := admit(t, credentials, "shh")
	if err != nil {
		t.Fatalf("the proxy would refuse this: %v", err)
	}
	if user != "alice" {
		t.Errorf("the token names %q, want alice", user)
	}
}

func TestATokenSignedWithTheWrongSecretIsWorthless(t *testing.T) {
	credentials, err := Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := admit(t, credentials, "not-the-secret"); err == nil {
		t.Fatal("a token verified against the wrong secret, so it is not signed with the app's")
	}
}

func TestATokenExpiresAndCarriesNoPaddingForTheProxyToStrip(t *testing.T) {
	credentials, err := Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(credentials.Get(AuthorizationHeader), "Bearer ")
	if strings.Contains(token, "=") {
		t.Errorf("the token carries padding: %q", token)
	}

	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return []byte("shh"), nil }); err != nil {
		t.Fatal(err)
	}
	expiry, err := claims.GetExpirationTime()
	if err != nil || expiry == nil {
		t.Fatalf("the token never expires (%v), so a stolen one works forever", err)
	}
	if left := time.Until(expiry.Time); left <= 0 || left > tokenValidity {
		t.Errorf("the token has %s left, want at most %s", left, tokenValidity)
	}
}

func TestARouterThatTrustsTheCustomerHeaderIsToldNothingExtra(t *testing.T) {
	credentials, err := Backend{CustomerID: "acme"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	claims := parseUnsignedClaims(t, credentials)
	if claims["app_id"] != "acme" || claims["kind"] != "server" {
		t.Errorf("unexpected noauth claims: %v", claims)
	}
	for _, name := range []string{"X-Customer-Id", "X-Api-Key", "api_key", "Stream-Auth-Type"} {
		if got := credentials.Get(name); got != "" {
			t.Errorf("legacy header %s is set to %q", name, got)
		}
	}
}

func TestASocketURLFollowsWhetherTheRouterIsEncrypted(t *testing.T) {
	for raw, want := range map[string]string{
		"https://acceleration.example.com": "wss://acceleration.example.com/v1/agents/sessions/s1/events",
		"http://localhost:8080":            "ws://localhost:8080/v1/agents/sessions/s1/events",
	} {
		backend := Backend{URL: raw}
		if got := backend.SocketURL("/v1/agents/sessions/s1/events"); got != want {
			t.Errorf("%s became %s, want %s", raw, got, want)
		}
	}
	if got := (Backend{URL: "https://acceleration.example.com", Authenticate: true, APIKey: "k1"}).SocketURL("/v1/dispatch"); got != "wss://acceleration.example.com/v1/dispatch?api_key=k1" {
		t.Errorf("authenticated socket URL was %q", got)
	}
}

func TestASocketURLWithNoSchemeKeepsTheURLAsItIs(t *testing.T) {
	if got := (Backend{URL: "router.local"}).SocketURL("/x"); got != "router.local/x" {
		t.Errorf("router.local became %s, want router.local/x", got)
	}
}

func TestEveryRequestCarriesWhoIsBeingBilled(t *testing.T) {
	seen := make(chan http.Header, 1)
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer router.Close()

	client, err := Backend{URL: router.URL, CustomerID: "acme"}.Client()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListSkillsWithResponse(t.Context(), nil); err != nil {
		t.Fatal(err)
	}

	claims := parseUnsignedClaims(t, <-seen)
	if claims["app_id"] != "acme" {
		t.Errorf("the router was told %v", claims)
	}
}

func TestEveryRequestCarriesTheCredentialTheProxyAsksFor(t *testing.T) {
	t.Setenv(CustomerEnv, "")
	t.Setenv(APIKeyEnv, "")
	t.Setenv(APISecretEnv, "")

	type captured struct {
		header http.Header
		apiKey string
	}
	seen := make(chan captured, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- captured{header: r.Header.Clone(), apiKey: r.URL.Query().Get(APIKeyParam)}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer proxy.Close()

	client, err := Backend{URL: proxy.URL, Authenticate: true, APIKey: "ntv9", APISecret: "shh"}.Client()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListSkillsWithResponse(t.Context(), nil); err != nil {
		t.Fatal(err)
	}

	got := <-seen
	if got.apiKey != "ntv9" {
		t.Errorf("expected ?api_key=ntv9, got %q", got.apiKey)
	}
	if _, err := admit(t, got.header, "shh"); err != nil {
		t.Fatalf("the router would refuse what the client sent: %v", err)
	}
}

func TestASocketIsAuthenticatedOnTheHandshake(t *testing.T) {
	type captured struct {
		header http.Header
		apiKey string
	}
	seen := make(chan captured, 1)
	upgrader := websocket.Upgrader{Subprotocols: []string{WSProtocol}}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- captured{header: r.Header.Clone(), apiKey: r.URL.Query().Get(APIKeyParam)}
		connection, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		_, _, _ = connection.ReadMessage()
	}))
	defer proxy.Close()

	backend := Backend{URL: proxy.URL, Authenticate: true, APIKey: "ntv9", APISecret: "shh", UserID: "alice"}
	credentials, err := backend.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	socket := NewSocket(backend.SocketURL("/v1/dispatch"), credentials, nil, slog.New(slog.DiscardHandler))
	if err := socket.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer socket.Close()

	got := <-seen
	if got.apiKey != "ntv9" {
		t.Errorf("socket query api_key was %q, want ntv9", got.apiKey)
	}
	protoHeader := got.header.Get("Sec-WebSocket-Protocol")
	if !strings.Contains(protoHeader, WSProtocol) || !strings.Contains(protoHeader, WSAuthProtocolPrefix) {
		t.Errorf("expected Sec-WebSocket-Protocol with %s and %s, got %q", WSProtocol, WSAuthProtocolPrefix, protoHeader)
	}
	user, err := admit(t, got.header, "shh")
	if err != nil {
		t.Fatalf("the router would refuse the upgrade: %v", err)
	}
	if user != "alice" {
		t.Errorf("the socket was opened for %q, want alice", user)
	}
}

func TestABackendWithACustomerIdStillAuthenticates(t *testing.T) {
	t.Setenv(APIKeyEnv, "")
	t.Setenv(APISecretEnv, "")

	resolved, err := Backend{URL: "https://acceleration.example.com", CustomerID: "acme", APIKey: "ntv9", APISecret: "shh"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Authenticate {
		t.Fatal("a backend with a customer id and a credential sent neither key nor token")
	}
	credentials, err := resolved.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	if credentials.Get(AuthorizationHeader) == "" {
		t.Errorf("the credential was not sent: %v", credentials)
	}
}

func TestTheHostedRouterIsAlwaysAuthenticated(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{CustomerID: "acme"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.URL != DefaultURL || !resolved.Authenticate {
		t.Errorf("resolved to %s, authenticating %v", resolved.URL, resolved.Authenticate)
	}
}

func TestALocalRouterToldOnlyWhoToBillIsNotSentTheEnvironmentsCredential(t *testing.T) {
	t.Setenv(APIKeyEnv, "ntv9")
	t.Setenv(APISecretEnv, "shh")

	resolved, err := Backend{URL: "http://localhost:8080", CustomerID: "acme"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Authenticate {
		t.Error("a key and secret lying around turned authentication on for a local router")
	}
}

// claimsOf reads the claims of the token a request carries, verified with the secret.
func claimsOf(t *testing.T, credentials http.Header, secret string) jwt.MapClaims {
	t.Helper()
	raw := strings.TrimPrefix(credentials.Get(AuthorizationHeader), "Bearer ")
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(raw, claims,
		func(*jwt.Token) (any, error) { return []byte(secret), nil }); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestATeamAndUsageCategoriesAreSignedIntoTheToken(t *testing.T) {
	for _, user := range []string{"", "alice"} {
		resolved, err := Backend{
			URL: DefaultURL, APIKey: "ntv9", APISecret: "shh", UserID: user,
			Team: "finance", UsageCategories: []string{"project:onboarding", "env:prod", "project:onboarding"},
		}.Resolve()
		if err != nil {
			t.Fatal(err)
		}
		credentials, err := resolved.Credentials()
		if err != nil {
			t.Fatal(err)
		}
		claims := claimsOf(t, credentials, "shh")
		if claims["team"] != "finance" {
			t.Errorf("the token for %q names the team %v", user, claims["team"])
		}
		categories, _ := claims["usage_categories"].([]any)
		if len(categories) != 2 || categories[0] != "env:prod" || categories[1] != "project:onboarding" {
			t.Errorf("the token for %q names the categories %v, want them sorted and each once", user, claims["usage_categories"])
		}
	}
}

func TestATokenWithNoTeamOrCategoriesNamesNeither(t *testing.T) {
	credentials, err := Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	claims := claimsOf(t, credentials, "shh")
	for _, name := range []string{"team", "usage_categories"} {
		if _, ok := claims[name]; ok {
			t.Errorf("the token carries %s: %v", name, claims[name])
		}
	}
}

func TestANoAuthTokenCarriesTeamAndCategories(t *testing.T) {
	resolved, err := Backend{
		URL: "http://localhost:8080", CustomerID: "acme",
		Team: "finance", UsageCategories: []string{"project:onboarding", "env:prod"},
	}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := resolved.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	claims := parseUnsignedClaims(t, credentials)
	if claims["team"] != "finance" {
		t.Errorf("noauth team claim was %v", claims["team"])
	}
	categories, _ := claims["usage_categories"].([]any)
	if len(categories) != 2 || categories[0] != "env:prod" || categories[1] != "project:onboarding" {
		t.Errorf("noauth usage_categories was %v", claims["usage_categories"])
	}

	credentials, err = Backend{URL: "http://localhost:8080", CustomerID: "acme"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	claims = parseUnsignedClaims(t, credentials)
	if _, ok := claims["usage_categories"]; ok {
		t.Errorf("usage_categories is sent with nothing to name")
	}
}

func TestATeamOrCategoryTheRouterWouldRefuseIsRefusedHere(t *testing.T) {
	tooMany := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for _, backend := range []Backend{
		{Team: "fin:ance"},
		{Team: strings.Repeat("t", 60)},
		{UsageCategories: []string{""}},
		{UsageCategories: []string{"project onboarding"}},
		{UsageCategories: []string{strings.Repeat("c", 65)}},
		{UsageCategories: []string{"team:finance"}},
		{UsageCategories: []string{"Team:finance"}},
		{Team: "finance", UsageCategories: tooMany},
		{UsageCategories: append(tooMany, "k")},
	} {
		backend.URL, backend.CustomerID = "http://localhost:8080", "acme"
		if _, err := backend.Resolve(); err == nil {
			t.Errorf("team %q with categories %q resolved", backend.Team, backend.UsageCategories)
		}
	}

	_, err := Backend{URL: "http://localhost:8080", CustomerID: "acme", UsageCategories: []string{"TEAM:finance"}}.Resolve()
	if err == nil || !strings.Contains(err.Error(), "use Team") {
		t.Errorf("a team written as a category is refused with %v, want it to say to use Team", err)
	}

	if _, err := (Backend{URL: "http://localhost:8080", CustomerID: "acme", Team: strings.Repeat("t", 59),
		UsageCategories: tooMany[:9]}).Resolve(); err != nil {
		t.Errorf("ten categories, the team included, are refused: %v", err)
	}
}

func TestATokenHandedInCannotBeGivenAnotherTeamOrCategories(t *testing.T) {
	for _, backend := range []Backend{
		{Team: "finance"},
		{UsageCategories: []string{"project:onboarding"}},
	} {
		backend.URL, backend.APIKey, backend.Token, backend.UserID = DefaultURL, "ntv9", "minted.elsewhere", "alice"
		if _, err := backend.Resolve(); err == nil {
			t.Errorf("a token handed in resolved beside team %q and categories %q", backend.Team, backend.UsageCategories)
		}
	}
}

// sentBy is the request line and headers a client built from backend makes, with the token
// shown as <token> because it differs on every run, and the headers the Go transport adds
// left out.
func sentBy(t *testing.T, backend Backend) []string {
	t.Helper()
	seen := make(chan *http.Request, 1)
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer router.Close()

	backend.URL = router.URL
	client, err := backend.Client()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListSkillsWithResponse(t.Context(), nil); err != nil {
		t.Fatal(err)
	}

	request := <-seen
	sent := []string{request.Method + " " + request.URL.RequestURI()}
	for _, name := range slices.Sorted(maps.Keys(request.Header)) {
		if name == "Accept-Encoding" || name == "User-Agent" {
			continue
		}
		values := request.Header[name]
		if name == "Authorization" {
			values = []string{"<token>"}
		}
		sent = append(sent, name+": "+strings.Join(values, ","))
	}
	return sent
}

func TestABackendBuiltWithActingForSendsNewAuthWireFormat(t *testing.T) {
	cases := []struct {
		name    string
		backend Backend
		want    []string
	}{
		{
			"a local noauth router",
			Backend{CustomerID: "acme", ActingFor: "u"},
			[]string{"GET /v1/agents/skills", "Authorization: <token>", "X-Stream-Client: stream-agents-go-v" + Version},
		},
		{
			"an authenticated router",
			Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh", ActingFor: "u"},
			[]string{
				"GET /v1/agents/skills?api_key=ntv9", "Authorization: <token>",
				"X-Stream-Client: stream-agents-go-v" + Version,
			},
		},
		{
			"a team and usage categories",
			Backend{CustomerID: "acme", ActingFor: "u", Team: "finance", UsageCategories: []string{"project:x"}},
			[]string{
				"GET /v1/agents/skills", "Authorization: <token>", "X-Stream-Client: stream-agents-go-v" + Version,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sentBy(t, c.backend); !slices.Equal(got, c.want) {
				t.Errorf("the router was sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

// ActingFor signs kind: "server" with user_id set to the acting user.
func TestActingForAUserKeepsTheServersToken(t *testing.T) {
	credentials, err := Backend{Authenticate: true, APIKey: "ntv9", APISecret: "shh", ActingFor: "anya"}.Credentials()
	if err != nil {
		t.Fatal(err)
	}

	user, err := admit(t, credentials, "shh")
	if err != nil {
		t.Fatalf("the router would refuse this: %v", err)
	}
	if user != "anya" {
		t.Errorf("the token user_id was %q, want anya", user)
	}
	if kind := claimsOf(t, credentials, "shh")["kind"]; kind != "server" {
		t.Errorf("the token kind is %v, want server", kind)
	}
}

func TestEveryRequestAndSocketNamesTheGoSDKAndItsRelease(t *testing.T) {
	// The router's request log and its activity count read these two headers. Left out, a
	// call is logged as Go's own client with no release, and counted as the API's. The router
	// counts X-Stream-Client as the SDK's by its stream-agents- start.
	want := "stream-agents-go/" + Version
	seen := make(chan http.Header, 2)
	upgrader := websocket.Upgrader{}
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		if websocket.IsWebSocketUpgrade(r) {
			connection, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer connection.Close()
			_, _, _ = connection.ReadMessage()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer router.Close()

	for name, backend := range map[string]Backend{
		"a local router":    {URL: router.URL, CustomerID: "acme"},
		"through the proxy": {URL: router.URL, Authenticate: true, APIKey: "ntv9", APISecret: "shh"},
	} {
		client, err := backend.Client()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.ListSkillsWithResponse(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		credentials, err := backend.Credentials()
		if err != nil {
			t.Fatal(err)
		}
		socket := NewSocket(backend.SocketURL("/v1/dispatch"), credentials, nil, slog.New(slog.DiscardHandler))
		if err := socket.Open(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, call := range []string{"request", "socket handshake"} {
			header := <-seen
			if got := header.Get("User-Agent"); got != want {
				t.Errorf("%s: the %s says User-Agent %q, want %q", name, call, got, want)
			}
			if got := header.Get(ClientHeader); got != "stream-agents-go-v"+Version {
				t.Errorf("%s: the %s says %s %q, want stream-agents-go-v%s", name, call, ClientHeader, got, Version)
			}
		}
		socket.Close()
	}
}

func TestTheVersionIsAReleaseNumber(t *testing.T) {
	// A version read from build info is (devel) on any build not fetched by tag, and one
	// copied from the tag keeps its v: neither is what the release is called on the log.
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(Version) {
		t.Errorf("Version %q is not X.Y.Z", Version)
	}
}

func TestATokenHandedInCannotActForAnotherUser(t *testing.T) {
	backend := Backend{URL: DefaultURL, APIKey: "ntv9", Token: "minted.elsewhere", ActingFor: "anya"}
	_, err := backend.Resolve()
	if err == nil || !strings.Contains(err.Error(), "cannot act for another user") {
		t.Errorf("a token handed in beside ActingFor resolved with %v, want it refused", err)
	}
	backend.ActingFor = ""
	if _, err := backend.Resolve(); err != nil {
		t.Errorf("a token handed in alone is refused: %v", err)
	}
}

// noauthPayload is the header and claims of the unsigned token a noauth backend sends, with the
// signature that must be empty.
func noauthPayload(t *testing.T, backend Backend) (header string, claims map[string]any) {
	t.Helper()
	credentials, err := backend.Credentials()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(strings.TrimPrefix(credentials.Get(AuthorizationHeader), "Bearer "), ".")
	if len(parts) != 3 || parts[2] != "" {
		t.Fatalf("a noauth token is three parts with an empty signature, got %q", parts)
	}
	decoded := func(part string) []byte {
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if err := json.Unmarshal(decoded(parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	return string(decoded(parts[0])), claims
}

func TestANoauthTokenHasNoAlgAndNamesTheAppAndOrganization(t *testing.T) {
	header, claims := noauthPayload(t, Backend{CustomerID: "acme", OrganizationID: "org-1"})

	if header != `{"typ":"JWT"}` {
		t.Errorf("the header is %s, want one with no alg", header)
	}
	if claims["app_id"] != "acme" || claims["organization_id"] != "org-1" || claims["kind"] != "server" {
		t.Errorf("the claims are %v", claims)
	}
}

func TestTheAppAndOrganizationOfANoauthTokenComeFromTheEnvironment(t *testing.T) {
	t.Setenv(AppEnv, "acme")
	t.Setenv(OrganizationEnv, "org-9")
	resolved, err := Backend{URL: "http://localhost:8080"}.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	_, claims := noauthPayload(t, resolved)

	if claims["app_id"] != "acme" || claims["organization_id"] != "org-9" {
		t.Errorf("the claims are %v", claims)
	}
}

func TestABackendBuiltForAUserIsThatUserAndActingForOneIsAServer(t *testing.T) {
	_, built := noauthPayload(t, Backend{CustomerID: "acme", UserID: "jean"})
	_, acting := noauthPayload(t, Backend{CustomerID: "acme", UserID: "jean", ActingFor: "anya"})

	if built["kind"] != "authenticated" || built["user_id"] != "jean" {
		t.Errorf("a backend built for a user sent %v", built)
	}
	if acting["kind"] != "server" || acting["user_id"] != "anya" {
		t.Errorf("a backend acting for a user sent %v", acting)
	}
}

func TestDefaultTransportRaisesMaxIdleConnsPerHostAndReusesConnections(t *testing.T) {
	transport, ok := DefaultTransport().(*http.Transport)
	if !ok {
		t.Fatalf("DefaultTransport() is %T, want *http.Transport", DefaultTransport())
	}
	if transport == http.DefaultTransport {
		t.Fatal("DefaultTransport() must clone http.DefaultTransport rather than mutating it")
	}
	if transport.MaxIdleConnsPerHost < defaultMaxIdleConnsPerHost {
		t.Errorf("MaxIdleConnsPerHost = %d, want at least %d", transport.MaxIdleConnsPerHost, defaultMaxIdleConnsPerHost)
	}

	conns := map[string]struct{}{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conns[r.RemoteAddr] = struct{}{}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	// Separate Backend.Client() instances with nil HTTPClient share the keep-alive pool.
	for range 4 {
		c, err := (Backend{URL: server.URL, CustomerID: "acme"}).Client()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListAgentConfigsWithResponse(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(conns) != 1 {
		t.Errorf("expected 1 reused keep-alive connection across 4 sequential Backend.Client() calls, saw %d", len(conns))
	}
}

func TestAUserTokenNamesTheUserTeamAndCategories(t *testing.T) {
	backend := Backend{APIKey: "key", APISecret: "secret"}

	token, err := backend.UserToken("user-42", UserTokenOptions{
		Team:            "finance",
		UsageCategories: []string{"b", "a", "b"},
		Validity:        2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return []byte("secret"), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	); err != nil {
		t.Fatalf("token failed verification: %v", err)
	}
	if claims["kind"] != "authenticated" || claims["user_id"] != "user-42" || claims["team"] != "finance" {
		t.Fatalf("unexpected claims %v", claims)
	}
	rawCategories, ok := claims["usage_categories"].([]any)
	if !ok || len(rawCategories) != 2 || rawCategories[0] != "a" || rawCategories[1] != "b" {
		t.Fatalf("unexpected usage_categories %v", claims["usage_categories"])
	}
	if got := int64(claims["exp"].(float64)) - int64(claims["iat"].(float64)); got != 120 {
		t.Fatalf("exp - iat = %d, want 120", got)
	}
}

func TestAUserTokenDefaultsToOneHourAndOmitsUnsetClaims(t *testing.T) {
	backend := Backend{APIKey: "key", APISecret: "secret"}

	token, err := backend.UserToken("jlahey", UserTokenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return []byte("secret"), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	); err != nil {
		t.Fatalf("token failed verification: %v", err)
	}
	if _, hasTeam := claims["team"]; hasTeam {
		t.Errorf("unexpected team claim: %v", claims["team"])
	}
	if _, hasCategories := claims["usage_categories"]; hasCategories {
		t.Errorf("unexpected usage_categories claim: %v", claims["usage_categories"])
	}
	if got := int64(claims["exp"].(float64)) - int64(claims["iat"].(float64)); got != 3600 {
		t.Fatalf("exp - iat = %d, want 3600", got)
	}
}

func TestAUserTokenRequiresASecretAUserValidLifetimeAndValidCategories(t *testing.T) {
	if _, err := (Backend{APIKey: "key", Token: "tok"}).UserToken("ada", UserTokenOptions{}); err == nil {
		t.Error("expected error when APISecret is missing")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret", UserID: "ada"}).UserToken("ada", UserTokenOptions{}); err == nil {
		t.Error("expected error on a user-scoped backend")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret"}).UserToken("", UserTokenOptions{}); err == nil {
		t.Error("expected error when userID is empty")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret"}).UserToken("ada", UserTokenOptions{Validity: -time.Second}); err == nil {
		t.Error("expected error when validity is negative")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret"}).UserToken("ada", UserTokenOptions{Validity: 500 * time.Millisecond}); err == nil {
		t.Error("expected error when validity is under one second")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret"}).UserToken("ada", UserTokenOptions{Team: "fin:ance"}); err == nil {
		t.Error("expected error when team is invalid")
	}
	if _, err := (Backend{APIKey: "key", APISecret: "secret"}).UserToken("ada", UserTokenOptions{UsageCategories: []string{"team:finance"}}); err == nil {
		t.Error("expected error when a category uses the team: prefix")
	}
}
