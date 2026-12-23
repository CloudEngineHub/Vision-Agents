package custom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
)

// CustomSuite asks a customer's endpoint, served here over real HTTP, and checks what it is
// sent: whatever the weights, the request has to render through their own chat template.
type CustomSuite struct {
	suite.Suite

	server *httptest.Server
	mu     sync.Mutex
	// bodies and headers are what each request sent.
	bodies  []map[string]any
	headers []http.Header
	// refuseCap answers a request that sends max_tokens the way vLLM answers one whose prompt
	// and cap together exceed the model's length.
	refuseCap bool
	// refuseAll answers every request with refusal, capped or not.
	refuseAll bool
	refusal   string
	// refuseThinkingTools answers a request that offers tools at any reasoning effort but none
	// the way OpenAI's chat completions answers one for gpt-6-luna.
	refuseThinkingTools bool
}

// thinkingToolsRefusal is OpenAI's answer to function tools for gpt-6-luna on chat completions
// sent without reasoning_effort none, as it gave it on 2026-12-03.
const thinkingToolsRefusal = `{"error":{"message":"Function tools with reasoning_effort are not supported for gpt-6-luna in /v1/chat/completions. To use function tools, use /v1/responses or set reasoning_effort to 'none'.","type":"invalid_request_error","param":"reasoning_effort","code":null}}`

// lengthRefusal is how vLLM refuses a request whose prompt and max_tokens together exceed the
// model's length.
const lengthRefusal = `{"object":"error","message":"This model's maximum context length is 8192 tokens. However, you requested 9000 tokens (2952 in the messages, 6048 in the completion). Please reduce the length of the messages or completion.","type":"BadRequestError","param":null,"code":400}`

func TestCustomSuite(t *testing.T) {
	suite.Run(t, new(CustomSuite))
}

func (s *CustomSuite) SetupTest() {
	s.bodies, s.headers, s.refuseCap, s.refuseAll, s.refusal = nil, nil, false, false, lengthRefusal
	s.refuseThinkingTools = false
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		s.Require().NoError(err)
		var body map[string]any
		s.Require().NoError(json.Unmarshal(raw, &body))
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.headers = append(s.headers, r.Header.Clone())
		s.mu.Unlock()

		if _, capped := body["max_tokens"]; (capped && s.refuseCap) || s.refuseAll {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, s.refusal)
			return
		}
		if _, offered := body["tools"]; offered && s.refuseThinkingTools && body["reasoning_effort"] != "none" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, thinkingToolsRefusal)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	s.T().Cleanup(s.server.Close)
}

// ask sends params to model on the test server, with no key, and returns the body sent.
func (s *CustomSuite) ask(model string, params llm.ResponseParams) map[string]any {
	return s.askIn(model, 0, params)
}

// askIn is ask for a model served with a context of contextWindow tokens.
func (s *CustomSuite) askIn(model string, contextWindow int64, params llm.ResponseParams) map[string]any {
	provider, err := New(Options{Name: "mine", Model: model, BaseURL: s.server.URL, ContextWindow: contextWindow})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })

	stream, err := provider.Create(context.Background(), params)
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	s.Equal("ok", response.OutputText)
	return s.bodies[len(s.bodies)-1]
}

func hello() llm.ResponseParams {
	return llm.ResponseParams{Input: []llm.Message{{Role: llm.User, Content: "hi"}}}
}

func (s *CustomSuite) TestAReplyIsCappedWhenTheCallerSetNoCap() {
	body := s.ask("Qwen/Qwen3-8B", hello())

	s.EqualValues(answerTokens, body["max_tokens"], "llama.cpp otherwise generates until the context is full")
	s.NotContains(body, "max_completion_tokens")
}

func (s *CustomSuite) TestAModelThatMayThinkIsGivenRoomToThinkBeforeItAnswers() {
	// Mistral has no thinking switch the router knows, so it cannot be told not to think.
	body := s.ask("mistralai/Mistral-7B-Instruct-v0.3", hello())

	s.EqualValues(answerTokens+llm.ThinkingRoom, body["max_tokens"])
}

// prompted is a request whose prompt the router estimates at about tokens.
func prompted(tokens int) llm.ResponseParams {
	params := hello()
	params.Instructions = strings.Repeat("abcd", tokens)
	return params
}

func (s *CustomSuite) TestTheDefaultCapLeavesRoomForThePromptInTheContext() {
	// 4500 tokens counted half again is 6750, which leaves 1442 of 8192: less than the 2048 a
	// reply is otherwise given.
	params := prompted(4500)
	s.Require().EqualValues(4501, llm.Compose(params).Total())

	body := s.askIn("Qwen/Qwen3-8B", 8192, params)

	s.EqualValues(8192-4501*3/2, body["max_tokens"])
}

// A picture still takes 765 tokens of the context, 85 at low detail, as the rough count has always said:
// the custom model has no figure of its own to take in its place.
func (s *CustomSuite) TestPicturesLeaveRoomInTheContextAsBefore() {
	params := hello()
	params.Input = append(params.Input, llmtest.Pictures())

	body := s.askIn("Qwen/Qwen3-VL-8B", 4096, params)

	s.EqualValues(4096-(1+765+85+765)*3/2, body["max_tokens"])
}

func (s *CustomSuite) TestAContextWithLittleRoomLeftSendsNoDefaultCap() {
	// About 300 tokens are left: too few to answer in, so no cap rather than one that cuts the
	// reply short.
	params := prompted(5260)
	s.Require().Less(8192-llm.Compose(params).Total()*3/2, int64(leastCap))
	s.Require().Positive(8192 - llm.Compose(params).Total()*3/2)

	body := s.askIn("Qwen/Qwen3-8B", 8192, params)

	s.NotContains(body, "max_tokens")
}

func (s *CustomSuite) TestAContextWithNoRoomLeftSendsNoDefaultCap() {
	body := s.askIn("Qwen/Qwen3-8B", 8192, prompted(7500))

	s.NotContains(body, "max_tokens", "a cap too small to answer in would fail what used to be answered")
}

func (s *CustomSuite) TestADefaultCapTheEndpointRefusesIsDroppedAndTheTurnAskedAgain() {
	s.refuseCap = true

	body := s.ask("mistralai/Mistral-7B-Instruct-v0.3", hello())

	s.Len(s.bodies, 2, "asked once with the cap, once without")
	s.Contains(s.bodies[0], "max_tokens")
	s.NotContains(body, "max_tokens")
}

// refused is the error Create returns from an endpoint answering every request with refusal,
// and how many requests it was sent.
func (s *CustomSuite) refused(refusal string) (error, int) {
	s.refuseAll, s.refusal = true, refusal
	provider, err := New(Options{Name: "mine", Model: "mistralai/Mistral-7B-Instruct-v0.3", BaseURL: s.server.URL})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	_, err = provider.Create(context.Background(), hello())
	return err, len(s.bodies)
}

func (s *CustomSuite) TestADefaultCapIsDroppedOnlyOnce() {
	err, requests := s.refused(lengthRefusal)

	s.ErrorContains(err, "maximum context length")
	s.Equal(2, requests)
}

func (s *CustomSuite) TestARefusalOfAnythingButTheReplysLengthIsNotAskedAgain() {
	err, requests := s.refused(`{"object":"error","message":"The request was refused by the content policy.","type":"BadRequestError","code":400}`)

	s.ErrorContains(err, "content policy")
	s.Equal(1, requests)
}

func (s *CustomSuite) TestAPromptTooLongForTheContextIsNotAskedAgain() {
	// Without the cap the prompt is just as long.
	err, requests := s.refused(`{"error":{"code":400,"message":"the request exceeds the available context size, try increasing it","type":"exceed_context_size_error"}}`)

	s.ErrorContains(err, "context size")
	s.Equal(1, requests)
}

func (s *CustomSuite) TestACapTheCallerSetIsNotDroppedWhenRefused() {
	s.refuseCap = true
	params := hello()
	params.MaxOutputTokens = 64
	provider, err := New(Options{Name: "mine", Model: "mistralai/Mistral-7B-Instruct-v0.3", BaseURL: s.server.URL})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })

	_, err = provider.Create(context.Background(), params)

	s.ErrorContains(err, "maximum context length")
	s.Len(s.bodies, 1, "the caller's own cap is theirs to change")
}

func (s *CustomSuite) TestTheCallersCapIsSentAsMaxTokens() {
	params := hello()
	params.MaxOutputTokens = 64

	body := s.ask("mistralai/Mistral-7B-Instruct-v0.3", params)

	s.EqualValues(64, body["max_tokens"], "Ollama reads only max_tokens")
	s.EqualValues(64, body["max_completion_tokens"])
}

// toOpenAI sends what is meant for api.openai.com to the test server instead.
type toOpenAI struct{ server string }

func (t toOpenAI) Do(request *http.Request) (*http.Response, error) {
	if request.URL.Host != "api.openai.com" {
		return nil, errors.New("not sent to api.openai.com: " + request.URL.String())
	}
	request.URL.Scheme, request.URL.Host = "http", strings.TrimPrefix(t.server, "http://")
	request.Host = ""
	return http.DefaultClient.Do(request)
}

// onOpenAI is the provider for model on OpenAI's own API, served by the test server.
func (s *CustomSuite) onOpenAI(model string) *openaicompat.LLM {
	provider, err := New(Options{Name: "mine", Model: model, BaseURL: "https://api.openai.com/v1",
		APIKey: "sk-test", HTTPClient: toOpenAI{server: s.server.URL}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	return provider
}

func (s *CustomSuite) TestAReasoningModelOnOpenAIsOwnAPICanCallATool() {
	s.refuseThinkingTools = true
	provider := s.onOpenAI("gpt-6-luna")
	params := hello()
	params.Tools = []llm.Tool{{Name: "get_time", Description: "The time now."}}

	stream, err := provider.Create(context.Background(), params)
	s.Require().NoError(err, "OpenAI refuses function tools on chat completions unless told not to think")
	response, err := llm.Collect(stream)
	s.Require().NoError(err)

	s.Equal("ok", response.OutputText)
	s.Equal("none", s.bodies[len(s.bodies)-1]["reasoning_effort"])
}

func (s *CustomSuite) TestAReasoningModelOnOpenAIsOwnAPIIsNotRaisedPastNone() {
	model := s.onOpenAI("gpt-6-luna").Capabilities()

	s.Equal([]string{"none"}, model.ReasoningEfforts,
		"chat completions refuses function tools at any other effort, so the reply to a tool result is not raised")
	s.Equal("none", model.DefaultEffort)
}

func (s *CustomSuite) TestAnOpenAIModelNameOnAnotherEndpointIsSentNoEffort() {
	// vLLM reads reasoning_effort too, and there it can switch thinking on.
	body := s.ask("gpt-6-luna", hello())

	s.NotContains(body, "reasoning_effort")
}

func (s *CustomSuite) TestAModelOnOpenAIsOwnAPIThatDoesNotReasonIsSentNoEffort() {
	provider := s.onOpenAI("gpt-4.1-mini")

	stream, err := provider.Create(context.Background(), hello())
	s.Require().NoError(err)
	_, err = llm.Collect(stream)
	s.Require().NoError(err)

	s.NotContains(s.bodies[len(s.bodies)-1], "reasoning_effort", "OpenAI refuses it as an unrecognized argument")
}

func (s *CustomSuite) TestAnEndpointWithNoKeyIsSentNoAuthorization() {
	s.ask("mistralai/Mistral-7B-Instruct-v0.3", hello())

	s.Empty(s.headers[0].Values("Authorization"), "not Bearer none")
}

func (s *CustomSuite) TestTheThinkingSwitchGoesOnlyToAFamilyThatHasOne() {
	mistral := s.ask("mistralai/Mistral-7B-Instruct-v0.3", hello())
	qwen := s.ask("Qwen/Qwen3-8B", hello())

	s.NotContains(mistral, "chat_template_kwargs")
	s.Equal(map[string]any{"enable_thinking": false}, qwen["chat_template_kwargs"])
}

func (s *CustomSuite) TestTheConversationIsShapedForTheWeightsOwnTemplate() {
	body := s.ask("mistralai/Mistral-7B-Instruct-v0.3", llm.ResponseParams{
		Instructions: "Be terse.",
		Input: []llm.Message{
			{Role: llm.User, Content: "what's the weather in Paris?"},
			{Role: llm.System, Content: "Today is Monday."},
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "weather", Arguments: `{"city":"Paris"}`}}},
			{Role: llm.ToolResult, ToolCallID: "call-1", Content: "18C"},
		},
	})

	messages, ok := body["messages"].([]any)
	s.Require().True(ok)
	var roles []any
	for _, message := range messages {
		roles = append(roles, message.(map[string]any)["role"])
	}
	s.Equal([]any{"system", "user", "assistant", "tool"}, roles)
	s.Equal("what's the weather in Paris?\n\nToday is Monday.", messages[1].(map[string]any)["content"])
	s.Equal("", messages[2].(map[string]any)["content"])
}

func (s *CustomSuite) TestWhatTheCallerSaysWhileAToolRunsComesAfterItsResult() {
	body := s.ask("mistralai/Mistral-7B-Instruct-v0.3", llm.ResponseParams{
		Instructions: "Be terse.",
		Input: []llm.Message{
			{Role: llm.User, Content: "what's the weather in Paris?"},
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call_b0jupvrg", Name: "weather", Arguments: `{"city":"Paris"}`}}},
			{Role: llm.User, Content: "hello?"},
			{Role: llm.ToolResult, ToolCallID: "call_b0jupvrg", Content: "18C"},
		},
	})

	messages, ok := body["messages"].([]any)
	s.Require().True(ok)
	var roles []any
	for _, message := range messages {
		roles = append(roles, message.(map[string]any)["role"])
	}
	s.Equal([]any{"system", "user", "assistant", "tool", "assistant", "user"}, roles)
	calls := messages[2].(map[string]any)["tool_calls"].([]any)
	id := calls[0].(map[string]any)["id"]
	s.Regexp(`^[0-9A-Za-z]{9}$`, id, "Mistral's templates take nothing else")
	s.Equal(id, messages[3].(map[string]any)["tool_call_id"])
}
