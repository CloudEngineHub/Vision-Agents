package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/deepseek"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

// A stream caller asking DeepSeek V4 for reasoning_effort max gets the template's top effort.
func TestRespondAsksDeepSeekToThinkAtMax(t *testing.T) {
	var decoded respond
	require.NoError(t, json.Unmarshal([]byte(`{"type":"respond","id":"r1",
		"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`), &decoded))
	params, err := decoded.params(options.LLM{})
	require.NoError(t, err)

	var sent map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	provider, err := deepseek.New(deepseek.Options{APIKey: "k", Model: "DeepSeek-V4-Flash-0731", BaseURL: server.URL})
	require.NoError(t, err)
	stream, err := provider.Create(t.Context(), params)
	require.NoError(t, err)
	_, err = llm.Collect(stream)
	require.NoError(t, err)

	require.Equal(t, map[string]any{"thinking": true, "reasoning_effort": "max"}, sent["chat_template_kwargs"])
}
