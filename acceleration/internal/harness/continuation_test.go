package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	llmoptions "github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

func (s *HarnessSuite) TestAnOpenAIAccountWithZeroDataRetentionAnswersEveryTurn() {
	var mu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		var request struct {
			Previous string `json:"previous_response_id"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// What OpenAI answers an organisation that keeps nothing, so has nothing to continue.
		if request.Previous != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Previous response cannot be used for this organization due to Zero Data Retention.","type":"invalid_request_error","param":"previous_response_id","code":"unsupported_parameter"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Yes, until nine.\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"provider-reply\",\"status\":\"completed\"}}\n\n")
	}))
	s.T().Cleanup(server.Close)
	registry := llmrouter.NewRegistry()
	registry.Register("openai", func(routing.Spec) (llmrouter.Provider, error) {
		return llmrouter.Started(openai.New(openai.Options{APIKey: "test", Model: "gpt-6.1-sol", BaseURL: server.URL}))
	})
	config := stubConfig()
	config.Providers[0].Provider, config.Providers[0].Model = "openai", "gpt-6.1-sol"
	router, err := llmrouter.New(llmrouter.Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, testLLMRequest("acme", "en-low-latency"))
	s.Require().NoError(err)
	h, err := New(Options{Model: session})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = h.Close() })

	history := []llm.Message{{Role: llm.User, Content: "Is the pool open today?"}}
	stream, err := h.Respond(s.ctx, Turn{ID: "first", Instructions: "Answer as the front desk.", History: history})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	s.Require().Equal(llm.StatusCompleted, response.Status)
	h.Remember(response)

	history = append(history,
		llm.Message{Role: llm.Assistant, Content: response.OutputText},
		llm.Message{Role: llm.User, Content: "And tomorrow?"})
	stream, err = h.Respond(s.ctx, Turn{ID: "second", Instructions: "Answer as the front desk.", History: history})
	s.Require().NoError(err, "the second turn must not ask OpenAI to continue a response it never kept")
	response, err = llm.Collect(stream)
	s.Require().NoError(err)
	s.Equal(llm.StatusCompleted, response.Status)

	mu.Lock()
	defer mu.Unlock()
	s.Require().Len(bodies, 2)
	var sent struct {
		Input []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"input"`
	}
	s.Require().NoError(json.Unmarshal(bodies[1], &sent))
	s.Require().Len(sent.Input, 4, "the second turn carries the whole conversation")
	for i, want := range []struct{ role, text string }{
		{"developer", "Answer as the front desk."},
		{"user", "Is the pool open today?"},
		{"assistant", "Yes, until nine."},
		{"user", "And tomorrow?"},
	} {
		s.Equal(want.role, sent.Input[i].Role)
		s.Contains(string(sent.Input[i].Content), want.text)
	}
}

// TestATemperatureSetForTheSessionDoesNotFailTheReplyToAToolResult: the reply to a tool result
// is given a little thinking, and OpenAI refuses a temperature alongside any effort but none,
// as it answered gpt-6-luna on 2026-12-03.
func (s *HarnessSuite) TestATemperatureSetForTheSessionDoesNotFailTheReplyToAToolResult() {
	var mu sync.Mutex
	var sent []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		sent = append(sent, body)
		mu.Unlock()
		reasoning, _ := body["reasoning"].(map[string]any)
		if _, set := body["temperature"]; set && reasoning["effort"] != "none" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model.","type":"invalid_request_error","param":"temperature","code":"unsupported_parameter"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Your refund is on its way.\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"provider-reply\",\"status\":\"completed\"}}\n\n")
	}))
	s.T().Cleanup(server.Close)
	registry := llmrouter.NewRegistry()
	registry.Register("openai", func(routing.Spec) (llmrouter.Provider, error) {
		return llmrouter.Started(openai.New(openai.Options{APIKey: "test", Model: "gpt-6-luna", BaseURL: server.URL}))
	})
	config := stubConfig()
	config.Providers[0].Provider, config.Providers[0].Model = "openai", "gpt-6-luna"
	router, err := llmrouter.New(llmrouter.Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, testLLMRequest("acme", "en-low-latency"))
	s.Require().NoError(err)
	zero := 0.0
	h, err := New(Options{Model: session, Tools: testTools(), Overwrites: llmoptions.LLM{Temperature: &zero}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = h.Close() })

	history := []llm.Message{{Role: llm.User, Content: "I want a refund"}}
	stream, err := h.Respond(s.ctx, Turn{ID: "ask", History: history})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	s.Require().Equal(llm.StatusCompleted, response.Status)
	history = append(history,
		llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "transfer", Arguments: `{}`}}},
		llm.Message{Role: llm.ToolResult, ToolCallID: "call-1", Content: "refund issued"})
	stream, err = h.Respond(s.ctx, Turn{ID: "after-tool", History: history, AfterTool: true})
	s.Require().NoError(err, "a temperature the session was given must not fail the reply to a tool result")
	response, err = llm.Collect(stream)
	s.Require().NoError(err)

	s.Equal(llm.StatusCompleted, response.Status)
	s.Equal("Your refund is on its way.", response.OutputText)
	mu.Lock()
	defer mu.Unlock()
	s.Require().Len(sent, 2)
	s.Equal(map[string]any{"effort": "none"}, sent[0]["reasoning"])
	s.EqualValues(0, sent[0]["temperature"], "a turn that does not think keeps the session's temperature")
	s.Equal(map[string]any{"effort": "low"}, sent[1]["reasoning"], "the reply to a tool result still thinks")
	s.NotContains(sent[1], "temperature")
}

func (s *HarnessSuite) TestATokenLimitedToolCallDoesNotPoisonTheNextTurn() {
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Previous string `json:"previous_response_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// The provider kept a call whose arguments never finished. There can be no
		// result for that call, so continuing its response is refused.
		if request.Previous != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"No tool output found for function call call-cut-off.","type":"invalid_request_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
		if asked.Add(1) == 1 {
			send(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc-cut-off","call_id":"call-cut-off","name":"transfer"}}`)
			send(`{"type":"response.function_call_arguments.delta","item_id":"fc-cut-off","delta":"{\"to\":"}`)
			send(`{"type":"response.incomplete","response":{"id":"provider-cut-off","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"output_tokens":256}}}`)
			return
		}
		send(`{"type":"response.output_text.delta","delta":"Please confirm the number."}`)
		send(`{"type":"response.completed","response":{"id":"provider-recovered","status":"completed"}}`)
	}))
	s.T().Cleanup(server.Close)
	registry := llmrouter.NewRegistry()
	registry.Register("openai", func(routing.Spec) (llmrouter.Provider, error) {
		return llmrouter.Started(openai.New(openai.Options{APIKey: "test", Model: "gpt-6-sol", BaseURL: server.URL}))
	})
	config := stubConfig()
	config.Providers[0].Provider, config.Providers[0].Model = "openai", "gpt-6-sol"
	router, err := llmrouter.New(llmrouter.Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, testLLMRequest("acme", "en-low-latency"))
	s.Require().NoError(err)
	h, err := New(Options{Model: session, Tools: testTools()})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = h.Close() })
	history := []llm.Message{{Role: llm.User, Content: "transfer me"}}
	stream, err := h.Respond(s.ctx, Turn{ID: "cut-off", History: history})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	s.Equal(llm.StatusIncomplete, response.Status)
	s.Equal(llm.ReasonMaxOutputTokens, response.IncompleteReason)
	s.Empty(response.ToolCalls, "unfinished arguments must never be executed")
	s.Equal("provider-cut-off", response.ProviderResponseID)
	h.Remember(response)
	stream, err = h.Respond(s.ctx, Turn{ID: "recovery", History: history})
	s.Require().NoError(err, "recovery must not continue the provider's unfinished tool call")
	response, err = llm.Collect(stream)
	s.Require().NoError(err)
	s.Equal(llm.StatusCompleted, response.Status)
	s.Equal("Please confirm the number.", response.OutputText)
}

func (s *HarnessSuite) TestAFailedStoredReplyIsNotContinued() {
	s.assertUnfinishedReplyIsNotContinued(llm.StatusFailed)
}

func (s *HarnessSuite) TestACancelledStoredReplyIsNotContinued() {
	s.assertUnfinishedReplyIsNotContinued(llm.StatusCancelled)
}

func (s *HarnessSuite) assertUnfinishedReplyIsNotContinued(status llm.ResponseStatus) {
	s.build(false)
	s.fast.capabilities.Store = true
	history := []llm.Message{{Role: llm.User, Content: "find my booking"}}
	s.answer(Turn{ID: "lookup", Instructions: "be brief", History: history})
	s.harness.Remember(llm.Response{ID: "lookup", Status: status,
		Provider: "stub", Model: "stub-model", ProviderResponseID: "provider-unfinished"})
	s.answer(Turn{ID: "recover", Instructions: "be brief", History: history})
	sent := s.fast.requests()[1]
	s.Empty(sent.PreviousResponseID)
	s.Equal(history, sent.Input)
}

func (s *HarnessSuite) TestReadOnlyRespondDoesNotClaimPendingNotesOrOverwriteStoredState() {
	// An over-agent second opinion runs with Turn.ReadOnly so it never claims pending subagent
	// notes, never injects colleague notes or working status, never suppresses tools via asking,
	// and never clobbers h.stored continuation state.
	s.tools = Tools{Tools: []Tool{{
		Name: "lookup", Description: "Look up", Parameters: map[string]any{"type": "object"},
	}}}
	s.build(true)
	s.fast.capabilities.Store = true
	history := []llm.Message{{Role: llm.User, Content: "check my flight"}}
	s.answer(Turn{ID: "turn-1", Instructions: "be brief", History: history})
	s.harness.Remember(llm.Response{
		ID: "turn-1", Status: llm.StatusCompleted,
		Provider: "stub", Model: "stub-model", ProviderResponseID: "resp-1",
	})

	// Start an in-flight subagent task so h.Working() is non-empty, and queue a pending
	// colleague question note using the real envelope format.
	s.reply("turn-1", `<ask skill="think">check gate</ask>`)
	s.eventually(func() bool { return len(s.harness.Working()) > 0 }, "subagent task never started")
	data := envelope(payload{Kind: "colleague_question", Skill: "flights", Question: "Which gate?"})
	s.harness.mu.Lock()
	s.harness.notes = append(s.harness.notes, noted{skill: "flights", text: "Flight 42 is on time.", data: data, asking: true})
	s.harness.mu.Unlock()
	s.Require().True(s.harness.Pending())

	// ReadOnly request (simulating overAgent second opinion).
	roHistory := append(append([]llm.Message(nil), history...),
		llm.Message{Role: llm.Assistant, Content: "Checking now."},
		llm.Message{Role: llm.User, Content: "wait what?"})
	s.answer(Turn{
		ID: "second-op", Instructions: "be brief", History: roHistory, ReadOnly: true,
	})

	s.True(s.harness.Pending(), "ReadOnly Respond must not claim pending notes")
	s.harness.mu.Lock()
	s.Require().Len(s.harness.notes, 1)
	s.Empty(s.harness.notes[0].turn, "pending note must remain unclaimed")
	s.Equal("resp-1", s.harness.stored.responseID, "ReadOnly Respond must preserve stored continuation")
	s.NotContains(s.harness.carried, "second-op")
	s.NotContains(s.harness.generations, "second-op")
	s.harness.mu.Unlock()

	reqs := s.fast.requests()
	s.Require().Len(reqs, 2)
	s.False(reqs[1].Store, "ReadOnly turn must set Store=false")
	s.Empty(reqs[1].PreviousResponseID, "ReadOnly turn must not consume PreviousResponseID")
	s.Empty(reqs[1].ToolChoice, "ReadOnly turn must not inherit asking=true from pending colleague questions")
	for _, msg := range reqs[1].Input {
		s.NotContains(msg.Content, "Flight 42 is on time.", "ReadOnly turn must not inject pending subagent notes")
		s.NotContains(msg.Content, "Which gate?", "ReadOnly turn must not inject pending subagent data")
		s.NotContains(msg.Content, "Your colleague is still working", "ReadOnly turn must not inject stillWorking")
	}
}
