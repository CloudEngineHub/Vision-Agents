package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Catches a Gmail list or proxy send that does not name the user it is for: the router would
// then list every user's connections, or refuse the user's own connection.
func TestGmailCallsNameTheUser(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = tokenUser(r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/proxy/") {
			_, _ = w.Write([]byte(`{"id":"m1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"c1","status":"connected"}],"has_more":false}`))
	}))
	defer router.Close()
	t.Setenv("STREAM_ACCELERATION_URL", router.URL)
	t.Setenv("STREAM_ACCELERATION_CUSTOMER_ID", "acme")

	if _, err := gmailConnections(t.Context(), "anya"); err != nil {
		t.Fatal(err)
	}
	if _, err := proxy(t.Context(), "anya", "c1", "gmail/v1/users/me/messages/send", map[string]string{"raw": "x"}); err != nil {
		t.Fatal(err)
	}
	for _, request := range []string{"GET /v1/agents/connections", "POST /v1/agents/connections/c1/proxy/gmail/v1/users/me/messages/send"} {
		if got := seen[request]; got != "anya" {
			t.Errorf("%s named %q, want anya", request, got)
		}
	}
}

// tokenUser is the user_id claim of a bearer token, which names the user a backend acts for.
// A local router's token is unsigned, so it is read without checking a signature.
func tokenUser(authorization string) string {
	parts := strings.Split(strings.TrimPrefix(authorization, "Bearer "), ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.UserID
}
