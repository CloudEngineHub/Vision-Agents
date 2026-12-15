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
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/baseten"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/deepseek"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openweights"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/qwen"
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
	// A model asked to think, on a conversation whose earlier turn carries signed thinking.
	"reasoning_turns": `{"type":"respond","id":"r1","reasoning_effort":"high","max_output_tokens":4000,
		"messages":[{"role":"user","content":"Weather in Paris?"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"}],
				"reasoning":[{"text":"Look it up first.","signature":"sig-abc"}]},
			{"role":"tool","tool_call_id":"call_1","content":"18C, sunny"}],
		"tools":[{"name":"weather","description":"Looks up the weather.","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}`,
	// A model not asked to think, on a conversation whose earlier turn carries plain thinking.
	"plain_turns": `{"type":"respond","id":"r1","max_output_tokens":4000,
		"messages":[{"role":"user","content":"Weather in Paris?"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"weather","arguments":"{\"city\":\"Paris\"}"}],
				"reasoning":[{"text":"Look it up first.","signature":"plain"}]},
			{"role":"tool","tool_call_id":"call_1","content":"18C, sunny"}],
		"tools":[{"name":"weather","description":"Looks up the weather.","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}`,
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
	name   string
	vertex bool
	// provider builds an OpenAI-compatible model rather than Claude.
	provider func(baseURL string) (llm.LLM, error)
	skipped  map[string]bool // frames this model is not asked
}

func openAIModel(name string) func(string) (llm.LLM, error) {
	return func(baseURL string) (llm.LLM, error) {
		return openai.New(openai.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: name})
	}
}

func deepSeekModel(name string) func(string) (llm.LLM, error) {
	return func(baseURL string) (llm.LLM, error) {
		return deepseek.New(deepseek.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: name})
	}
}

func basetenModel(name string) func(string) (llm.LLM, error) {
	return func(baseURL string) (llm.LLM, error) {
		return baseten.New(openweights.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: name})
	}
}

var upstreamModels = []upstreamModel{
	{name: "claude-opus-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-sonnet-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-haiku-5-5", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-fable-5-2", skipped: map[string]bool{"anthropic_fields": true}},
	{name: "claude-sonnet-5-5", vertex: true, skipped: map[string]bool{"anthropic_fields": true}},
	{name: "gpt-5.6-luna", provider: openAIModel("gpt-5.6-luna")},
	{name: "DeepSeek-V4.1-Flash", provider: deepSeekModel("DeepSeek-V4.1-Flash")},
	{name: "DeepSeek-V4.1-Flash-1017", provider: deepSeekModel("DeepSeek-V4.1-Flash-1017")},
	{name: "DeepSeek-V4.1-Flash-1214", provider: deepSeekModel("DeepSeek-V4.1-Flash-1214")},
	{name: "DeepSeek-V4-Pro-0813", provider: deepSeekModel("DeepSeek-V4-Pro-0813")},
	{name: "GLM-5.3", provider: basetenModel("zai-org/GLM-5.3"), skipped: map[string]bool{"metadata": true}},
	{name: "GLM-5.3-Flash", provider: basetenModel("zai-org/GLM-5.3-Flash"), skipped: map[string]bool{"metadata": true}},
	{name: "GLM-5.4", provider: basetenModel("zai-org/GLM-5.4"), skipped: map[string]bool{"metadata": true}},
	{name: "Kimi-K3.1-Pro", provider: basetenModel("moonshotai/Kimi-K3.1-Pro"), skipped: map[string]bool{"metadata": true}},
	{name: "qwen4-max", provider: func(baseURL string) (llm.LLM, error) {
		return qwen.New(qwen.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: "qwen4-max"})
	}, skipped: map[string]bool{"metadata": true}},
	{name: "gemini-3.8-flash", provider: func(baseURL string) (llm.LLM, error) {
		return gemini.New(gemini.Options{APIKey: "test", BaseURL: baseURL + "/v1", Model: "gemini-3.8-flash"})
	}},
}

type upstreamRequest struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

func TestUpstreamRequestsAreUnchangedForCallersWithoutAnthropicFields(t *testing.T) {
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("DEEPSEEK_BASE_URL", "")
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
			if string(bytes.TrimSpace(want)) != string(encoded) {
				// The fields outside a provider's schema are set from a map, so main sends them
				// in no fixed order either: the body then has to be the same JSON.
				var recorded upstreamRequest
				require.NoError(t, json.Unmarshal(want, &recorded))
				require.JSONEq(t, recorded.Body, got.Body, "%s %s", label, name)
				recorded.Body = got.Body
				require.Equal(t, recorded, got, "%s %s", label, name)
			}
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
	if model.provider != nil {
		provider, err := model.provider(baseURL)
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

// DeepSeek thinking reports its thinking as a plain block and is sent it back, and a caller's
// budget_tokens caps it. Not thinking, it is sent neither.
func TestThinkingDeepSeekGetsItsThinkingBackAndACallersCap(t *testing.T) {
	t.Setenv("DEEPSEEK_BASE_URL", "")
	sent := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range []string{
			`{"choices":[{"index":0,"delta":{"reasoning_content":"Look it up."}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"Sunny."},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":5}}`,
		} {
			_, _ = io.WriteString(w, "data: "+chunk+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	provider, err := deepseek.New(deepseek.Options{APIKey: "test", BaseURL: server.URL + "/v1", Model: "DeepSeek-V4.1-Flash"})
	require.NoError(t, err)

	ask := func(frame string) (map[string]any, llm.Response) {
		var r respond
		require.NoError(t, json.Unmarshal([]byte(frame), &r))
		params, err := r.params(options.LLM{})
		require.NoError(t, err)
		stream, err := provider.Create(t.Context(), params)
		require.NoError(t, err)
		response, _ := llm.Collect(stream)
		return <-sent, response
	}
	const turns = `"messages":[{"role":"user","content":"Weather?"},
		{"role":"assistant","content":"Checking.","reasoning":[{"text":"Look it up.","signature":"plain"}]},
		{"role":"user","content":"And now?"}]`

	body, response := ask(`{"type":"respond","id":"r1","reasoning_effort":"high","thinking":{"type":"enabled","budget_tokens":3000},` + turns + `}`)
	require.Equal(t, map[string]any{"max_tokens": float64(3000)}, body["reasoning"])
	require.Equal(t, "Look it up.", body["messages"].([]any)[1].(map[string]any)["reasoning_content"])
	require.Equal(t, []llm.ReasoningBlock{{Text: "Look it up.", Signature: llm.PlainSignature}}, response.ReasoningBlocks)

	body, response = ask(`{"type":"respond","id":"r1","reasoning_effort":"high",` + turns + `}`)
	require.NotContains(t, body, "reasoning")
	require.Equal(t, "Look it up.", body["messages"].([]any)[1].(map[string]any)["reasoning_content"])
	require.Len(t, response.ReasoningBlocks, 1)

	for _, off := range []string{`"thinking":{"type":"enabled","budget_tokens":3000},`, ``} {
		body, response = ask(`{"type":"respond","id":"r1",` + off + turns + `}`)
		require.NotContains(t, body, "reasoning")
		require.NotContains(t, body["messages"].([]any)[1], "reasoning_content")
		require.Empty(t, response.ReasoningBlocks)
		require.Equal(t, "Look it up.", response.ReasoningText)
	}
}

// An OpenAI model asked to think reports its reasoning item as a block, and is sent the block
// back on the next step of the tool loop. Not asked, it reports none.
func TestThinkingOpenAIGetsItsEncryptedReasoningBack(t *testing.T) {
	sent := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"enc-2"}}`,
			`{"type":"response.output_text.delta","item_id":"m","output_index":1,"content_index":0,"delta":"Sunny."}`,
			`{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":9,"output_tokens":5,"total_tokens":14}}}`,
		} {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
		}
	}))
	defer server.Close()
	provider, err := openAIModel("gpt-6.2-sol")(server.URL)
	require.NoError(t, err)

	ask := func(frame string) (map[string]any, llm.Response) {
		var r respond
		require.NoError(t, json.Unmarshal([]byte(frame), &r))
		params, err := r.params(options.LLM{})
		require.NoError(t, err)
		stream, err := provider.Create(t.Context(), params)
		require.NoError(t, err)
		response, err := llm.Collect(stream)
		require.NoError(t, err)
		return <-sent, response
	}
	const turns = `"messages":[{"role":"user","content":"Weather?"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call_1","name":"weather","arguments":"{}"}],
			"reasoning":[{"signature":"openai:rs_1:enc-1"}]},
		{"role":"tool","tool_call_id":"call_1","content":"18C"}]`

	body, response := ask(`{"type":"respond","id":"r1","reasoning_effort":"high",` + turns + `}`)
	require.Equal(t, map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "enc-1"}, body["input"].([]any)[1])
	require.Equal(t, "function_call", body["input"].([]any)[2].(map[string]any)["type"])
	require.Equal(t, []llm.ReasoningBlock{{Signature: "openai:rs_2:enc-2"}}, response.ReasoningBlocks)

	_, response = ask(`{"type":"respond","id":"r1",` + turns + `}`)
	require.Empty(t, response.ReasoningBlocks)
}
