package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/deepseek"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	llmoptions "github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// answerWithThinking runs one turn of a session whose thinking is effort on a route served by
// build, and reports the request body the provider sent upstream and the turn's error.
func (s *HarnessSuite) answerWithThinking(effort string, build func(baseURL string) (llm.LLM, error)) (map[string]any, error) {
	var (
		mu   sync.Mutex
		sent map[string]any
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s.NoError(json.NewDecoder(r.Body).Decode(&sent))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	s.T().Cleanup(server.Close)
	registry := llmrouter.NewRegistry()
	registry.Register("upstream", func(routing.Spec) (llmrouter.Provider, error) { return llmrouter.Started(build(server.URL)) })
	config := stubConfig()
	config.Providers[0].Provider, config.Providers[0].Model = "upstream", "upstream-model"
	router, err := llmrouter.New(llmrouter.Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, llmrouter.Request{CustomerID: "acme", Target: "en-low-latency"})
	s.Require().NoError(err)
	// A session's thinking reaches the harness as this reasoning effort (session.Spec.LLMOverwrites).
	h, err := New(Options{Model: session, Tools: testTools(), Overwrites: llmoptions.LLM{ReasoningEffort: effort}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = h.Close() })

	stream, err := h.Respond(s.ctx, Turn{ID: "ask", History: []llm.Message{{Role: llm.User, Content: "hi"}}})
	if err == nil {
		_, err = llm.Collect(stream)
	}
	mu.Lock()
	defer mu.Unlock()
	return sent, err
}

func (s *HarnessSuite) TestASessionThinkingAtMaxReachesDeepSeekAsMax() {
	sent, err := s.answerWithThinking("max", func(baseURL string) (llm.LLM, error) {
		return deepseek.New(deepseek.Options{APIKey: "k", Model: "DeepSeek-V4-Flash-0731", BaseURL: baseURL})
	})

	s.Require().NoError(err)
	s.Equal(map[string]any{"thinking": true, "reasoning_effort": "max"}, sent["chat_template_kwargs"])
}

// A model without max refuses it as it refuses any effort it does not take, before sending.
func (s *HarnessSuite) TestASessionThinkingAtMaxIsRefusedByAModelWithoutIt() {
	gemini38 := func(baseURL string) (llm.LLM, error) {
		return gemini.New(gemini.Options{APIKey: "k", Model: "gemini-3.8-flash", BaseURL: baseURL})
	}
	sent, err := s.answerWithThinking("max", gemini38)
	s.Nil(sent, "nothing goes upstream")
	s.ErrorContains(err, `reasoning_effort "max" must be one of ["low" "medium" "high"]`)

	_, unsupported := s.answerWithThinking("minimal", gemini38)
	s.ErrorContains(unsupported, `reasoning_effort "minimal" must be one of ["low" "medium" "high"]`, "the same refusal as any other effort it lacks")
}
