package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

// upstreamGoldens records, per model and frame, the request a provider sent upstream before
// the socket took the Anthropic-only fields. A caller that sends none of them must still get
// these requests byte for byte. UPDATE_UPSTREAM_GOLDENS=1 rewrites them.
const upstreamGoldens = "testdata/upstream"

var upstreamFrames = map[string]string{
	"plain": `{"type":"respond","id":"r1","instructions":"Be brief.",
		"messages":[{"role":"user","content":"hi"}]}`,
	"mid_system": `{"type":"respond","id":"r1","instructions":"Be brief.",
		"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"Hello."},
			{"role":"system","content":"Answer in French from now on."},{"role":"user","content":"How are you?"}]}`,
	"trailing_system": `{"type":"respond","id":"r1",
		"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"Hello."},
			{"role":"user","content":"Review it."},{"role":"system","content":"Launch agents in parallel."}]}`,
	"tools": `{"type":"respond","id":"r1","instructions":"Use tools.","tool_choice":"auto",
		"messages":[{"role":"user","content":"Weather in Paris?"}],
		"tools":[{"name":"weather","description":"Looks up the weather.","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}]}`,
	"tool_results": `{"type":"respond","id":"r1",
		"messages":[{"role":"user","content":"Weather in Paris?"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"}]},
			{"role":"tool","tool_call_id":"call_1","content":"18C, sunny"}],
		"tools":[{"name":"weather","description":"Looks up the weather.","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}`,
	"metadata": `{"type":"respond","id":"r1","max_output_tokens":300,"temperature":0.3,"reasoning_effort":"low",
		"prompt_cache_key":"k1","metadata":{"customer":"c1","trace":"t1"},
		"messages":[{"role":"user","content":"hi"}]}`,
	// Every field the socket now passes to Claude, sent to a model that is not Claude.
	"anthropic_fields": `{"type":"respond","id":"r1",
		"messages":[{"role":"user","content":"hi"},{"role":"system","content":"Be brief."}],
		"tools":[{"name":"later","description":"Loaded by tool search.","parameters":{"type":"object"},"defer_loading":true}],
		"anthropic_beta":["interleaved-thinking-2025-05-14","per-turn-control-2026-07-01"],
		"thinking":{"type":"adaptive"},
		"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}}`,
}

// routerNote is what a hosted session sends: its own note to the model mid-conversation,
// built by the router rather than read off a socket frame.
var routerNote = llm.ResponseParams{
	Instructions: "You are a helpful agent.",
	Input: []llm.Message{
		{Role: llm.User, Content: "hi"},
		{Role: llm.Assistant, Content: "Hello."},
		{Role: llm.System, Content: "The caller has been silent for 10 seconds."},
		{Role: llm.User, Content: "Still there?"},
	},
}

type upstreamModel struct {
	name    string
	vertex  bool
	openai  bool
	skipped map[string]bool // frames this model is not asked
}

var upstreamModels = []upstreamModel{
	{name: "claude-opus-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-sonnet-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-haiku-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-fable-5-2", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-sonnet-5-5", vertex: true, skipped: map[string]bool{"anthropic_fields": true}},
	{name: "gpt-5.6-luna", openai: true},
}

type upstreamRequest struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

func TestUpstreamRequestsAreUnchangedForCallersWithoutAnthropicFields(t *testing.T) {
	t.Setenv("ANTHROPIC_OPENAI_COMPAT", "")
	t.Setenv("ANTHROPIC_WORKSPACE_ID", "")
	t.Setenv("VERTEX_PROJECT_ID", "stream-test")
	update := os.Getenv("UPDATE_UPSTREAM_GOLDENS") == "1"

	sent := make(chan upstreamRequest, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		headers := map[string][]string{}
		for name, values := range r.Header {
			switch http.CanonicalHeaderKey(name) {
			// Secrets, and what differs by attempt or by the machine running the test.
			case "Authorization", "X-Api-Key", "Idempotency-Key", "X-Goog-Api-Client", "X-Stainless-Retry-Count",
				"X-Stainless-Os", "X-Stainless-Arch", "X-Stainless-Runtime-Version":
				continue
			}
			headers[name] = values
		}
		sent <- upstreamRequest{Method: r.Method, Path: r.URL.Path, Headers: headers, Body: string(raw)}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"captured"}}`)
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	// Vertex AI hosts are fixed by the SDK, so every TLS dial goes to a stand-in instead.
	vertexServer := httptest.NewTLSServer(handler)
	defer vertexServer.Close()
	defaultTransport := http.DefaultTransport
	steered := defaultTransport.(*http.Transport).Clone()
	steered.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // a local stand-in
	steered.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if strings.HasSuffix(address, ":443") {
			address = vertexServer.Listener.Addr().String()
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	steered.DialTLSContext = nil
	steered.Proxy = nil
	http.DefaultTransport = steered
	t.Cleanup(func() { http.DefaultTransport = defaultTransport })

	names := make([]string, 0, len(upstreamFrames))
	for name := range upstreamFrames {
		names = append(names, name)
	}
	sort.Strings(names)
	cases := 0
	for _, model := range upstreamModels {
		provider := newUpstreamProvider(t, model, server.URL)
		label := model.name
		if model.vertex {
			label += "_vertex"
		}
		capture := func(params llm.ResponseParams) upstreamRequest {
			stream, err := provider.Create(t.Context(), params)
			if err == nil {
				_, _ = llm.Collect(stream)
			}
			select {
			case got := <-sent:
				return got
			case <-time.After(10 * time.Second):
				require.FailNow(t, "nothing reached the stand-in", label)
				return upstreamRequest{}
			}
		}
		check := func(name string, got upstreamRequest) {
			cases++
			path := filepath.Join(upstreamGoldens, label+"_"+name+".json")
			encoded, err := json.MarshalIndent(got, "", "  ")
			require.NoError(t, err)
			if update {
				require.NoError(t, os.MkdirAll(upstreamGoldens, 0o755))
				require.NoError(t, os.WriteFile(path, append(encoded, '\n'), 0o644))
				return
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, string(bytes.TrimSpace(want)), string(encoded), "%s %s", label, name)
		}
		for _, name := range names {
			if model.skipped[name] {
				continue
			}
			var frame respond
			require.NoError(t, json.Unmarshal([]byte(upstreamFrames[name]), &frame))
			params, err := frame.params(options.LLM{})
			require.NoError(t, err, "%s %s", label, name)
			check(name, capture(params))
		}
		check("router_note", capture(routerNote))
	}
	t.Logf("%d upstream requests compared", cases)
}

func newUpstreamProvider(t *testing.T, model upstreamModel, baseURL string) llm.LLM {
	t.Helper()
	if model.openai {
		provider, err := openai.New(openai.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: model.name})
		require.NoError(t, err)
		return provider
	}
	options := anthropic.Options{APIKey: "test", BaseURL: baseURL, Model: model.name}
	if model.vertex {
		options = anthropic.Options{
			Model:             model.name,
			BaseURL:           "https://europe-west4-aiplatform.googleapis.com",
			VertexCredentials: &google.Credentials{ProjectID: "stream-test", TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake"})},
		}
	}
	provider, err := anthropic.New(options)
	require.NoError(t, err)
	return provider
}
