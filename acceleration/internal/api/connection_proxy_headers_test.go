package api

import (
	"net/http"
	"testing"
)

func TestForwardedHeaderDropsAllStreamHeaders(t *testing.T) {
	in := http.Header{
		"X-Stream-Api-Key-Id":        {"key-123"},
		"X-Stream-Organization-Tier": {"enterprise"},
		"X-Stream-Organization-Kyc":  {"verified"},
		"X-Stream-Usage-Categories":  {"agents"},
		"X-Stream-Future-Header":     {"internal"},
		"Stream-Future-Header":       {"internal"},
		"Stream-Auth-Type":           {"jwt"},
		"x-stream-non-canonical":     {"internal"},
		"stream-non-canonical":       {"internal"},
		"Authorization":              {"Bearer router-jwt"},
		"X-Provider-Keep":            {"keep-me"},
		"Accept":                     {"application/json"},
	}

	got := forwardedHeader(in)

	for _, dropped := range []string{
		"X-Stream-Api-Key-Id",
		"X-Stream-Organization-Tier",
		"X-Stream-Organization-Kyc",
		"X-Stream-Usage-Categories",
		"X-Stream-Future-Header",
		"Stream-Future-Header",
		"Stream-Auth-Type",
		"Authorization",
	} {
		if values := got.Values(dropped); len(values) != 0 {
			t.Fatalf("expected header %q to be stripped, got %v", dropped, values)
		}
	}
	for _, rawKey := range []string{"x-stream-non-canonical", "stream-non-canonical"} {
		if _, exists := got[rawKey]; exists {
			t.Fatalf("expected non-canonical header key %q to be stripped", rawKey)
		}
	}
	if got.Get("X-Provider-Keep") != "keep-me" {
		t.Fatalf("expected X-Provider-Keep to survive, got %q", got.Get("X-Provider-Keep"))
	}
	if got.Get("Accept") != "application/json" {
		t.Fatalf("expected Accept to survive, got %q", got.Get("Accept"))
	}
}
