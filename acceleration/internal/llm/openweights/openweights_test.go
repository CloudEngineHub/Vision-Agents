package openweights

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

type OpenWeightsSuite struct {
	suite.Suite
}

func TestOpenWeightsSuite(t *testing.T) {
	suite.Run(t, new(OpenWeightsSuite))
}

// fields runs the switch the way openaicompat would.
func (s *OpenWeightsSuite) fields(model string, thinking bool, effort string) map[string]any {
	build := RequestFields(model, thinking)
	s.Require().NotNil(build, "%s should have a switch", model)
	return build(llm.ResponseParams{}, effort)
}

func (s *OpenWeightsSuite) TestTheSameWeightsAreRecognisedHoweverAHostSpellsThem() {
	for _, id := range []string{"zai-org/GLM-5.3-Flash", "glm:5.3-flash", "z-ai-glm-5-3-flash", "GLM-5.2"} {
		s.Equal(FamilyGLM, FamilyOf(id), id)
	}
	for _, id := range []string{"deepseek-ai/DeepSeek-V4.1-Flash", "deepseek:v4-flash-0731", "deepseek-v4-1-flash"} {
		s.Equal(FamilyDeepSeek, FamilyOf(id), id)
	}
	for _, id := range []string{"deepseek-ai/DeepSeek-V4-Pro-0813", "deepseek:v4-pro"} {
		s.Equal(FamilyDeepSeekPro, FamilyOf(id), id)
	}
	s.Equal(FamilyQwen, FamilyOf("Qwen/Qwen3.8-27B"))
	s.Equal(FamilyKimi, FamilyOf("moonshotai/Kimi-K3"))
	s.Equal(FamilyMiniMax, FamilyOf("MiniMaxAI/MiniMax-M3"))
	for _, id := range []string{"nvidia/NVIDIA-Nemotron-3.5-Super-VL", "nvidia/nemotron-3.5-super-vl", "nvidia-nemotron-3-5-super-vl"} {
		s.Equal(FamilyNemotron, FamilyOf(id), id)
	}
	s.Equal(FamilyHy, FamilyOf("tencent/Hy4.1-flash"))
}

func (s *OpenWeightsSuite) TestAModelWithNothingToSwitchIsAskedForNothing() {
	for _, id := range []string{"google/gemma-4-26B-A4B-it", "nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B", "XiaomiMiMo/MiMo-V2.5", "tencent/Hy3"} {
		s.Equal(FamilyNone, FamilyOf(id), id)
		s.False(Thinks(id), id)
		s.Nil(RequestFields(id, false), id)
	}
}

func (s *OpenWeightsSuite) TestEachFamilyIsToldNotToThinkTheWayItsOwnTemplateReadsIt() {
	s.Equal(
		map[string]any{"thinking": map[string]any{"type": "disabled"}},
		s.fields("zai-org/GLM-5.3-Flash", false, ""),
	)
	s.Equal(
		map[string]any{"thinking": map[string]any{"type": "disabled"}},
		s.fields("MiniMaxAI/MiniMax-M3", false, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}},
		s.fields("Qwen/Qwen3.8-2.4T-A95B", false, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}},
		s.fields("nvidia/NVIDIA-Nemotron-3.5-Super-VL", false, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": false}},
		s.fields("tencent/Hy4.1-flash", false, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"thinking": false}},
		s.fields("moonshotai/Kimi-K3", false, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"thinking": false}},
		s.fields("deepseek-ai/DeepSeek-V4.1-Flash", false, ""),
	)
}

func (s *OpenWeightsSuite) TestTurningThinkingOnSaysSoRatherThanSayingNothing() {
	s.Equal(
		map[string]any{"thinking": map[string]any{"type": "enabled"}},
		s.fields("zai-org/GLM-5.3", true, ""),
	)
	s.Equal(
		map[string]any{"chat_template_kwargs": map[string]any{"enable_thinking": true}},
		s.fields("Qwen/Qwen3.8-27B", true, ""),
	)
}

func (s *OpenWeightsSuite) TestOnlyDeepSeekProCarriesAReasoningEffort() {
	s.Equal(
		map[string]any{
			"thinking":         map[string]any{"type": "enabled"},
			"reasoning_effort": "high",
		},
		s.fields("deepseek-ai/DeepSeek-V4-Pro-0813", true, "high"),
	)
	s.Equal([]string{"low", "medium", "high", "max"}, Efforts("deepseek-ai/DeepSeek-V4-Pro-0813"))

	// A family with no ladder is sent no effort even when one is resolved for it.
	s.Equal(
		map[string]any{"thinking": map[string]any{"type": "enabled"}},
		s.fields("zai-org/GLM-5.3", true, "high"),
	)
	s.Equal([]string{"high"}, Efforts("zai-org/GLM-5.3"), "a switch is full thinking, so only high")
	s.Empty(Efforts("nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B"), "no switch, nothing to ask for")
	s.Equal([]string{"low", "medium", "high", "max"}, Efforts("deepseek-ai/DeepSeek-V4.1-Flash"), "as the deepseek provider takes for the same weights")
	s.Equal(map[string]any{"chat_template_kwargs": map[string]any{"thinking": true, "reasoning_effort": "low"}},
		s.fields("deepseek-ai/DeepSeek-V4.1-Flash", false, "low"))
}

func (s *OpenWeightsSuite) TestAnEffortTurnsThinkingOnForThatRequest() {
	quiet := Capabilities("moonshotai/Kimi-K3", false, "")
	s.True(quiet.ThinksOnlyWhenAsked)
	s.False(Capabilities("moonshotai/Kimi-K3", true, "").ThinksOnlyWhenAsked)
	s.False(Capabilities("nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B", false, "").ThinksOnlyWhenAsked, "no switch to ask for")
	s.NoError(quiet.Validate(llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: "high"}}))
	s.Error(quiet.Validate(llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: "low"}}),
		"low would buy full thinking on a model with only a switch")
	s.Empty(quiet.Effort(llm.ResponseParams{}), "no effort asked, none resolved")

	s.Equal(map[string]any{"chat_template_kwargs": map[string]any{"thinking": true}},
		s.fields("moonshotai/Kimi-K3", false, "high"))
	s.Equal(map[string]any{"chat_template_kwargs": map[string]any{"thinking": false}},
		s.fields("moonshotai/Kimi-K3", false, ""))
	s.Equal(map[string]any{"thinking": map[string]any{"type": "enabled"}},
		s.fields("zai-org/GLM-5.3", false, "high"))
}

func (s *OpenWeightsSuite) TestCapabilitiesFollowWhetherTheModelIsThinking() {
	quiet := Capabilities("zai-org/GLM-5.3-Flash", false, "medium")
	s.False(quiet.StreamsReasoning)
	s.Empty(quiet.DefaultEffort, "the entry's effort applies only once the entry thinks")

	s.Empty(Capabilities("zai-org/GLM-5.3", true, "medium").DefaultEffort, "a default the model does not take is not advertised")

	loud := Capabilities("deepseek-ai/DeepSeek-V4-Pro-0813", true, "medium")
	s.True(loud.StreamsReasoning)
	s.Equal([]string{"low", "medium", "high", "max"}, loud.ReasoningEfforts)
	s.Equal("medium", loud.DefaultEffort)
}

// fieldsSent is the request body a host sends for model when the request asks effort.
func (s *OpenWeightsSuite) fieldsSent(model, effort string) map[string]any {
	var sent map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.NoError(json.NewDecoder(r.Body).Decode(&sent))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	host := Host{Provider: "host", APIKeyEnvVar: "UNUSED_KEY", BaseURLEnvVar: "UNUSED_URL"}
	provider, err := host.New(Options{APIKey: "k", Model: model, BaseURL: server.URL})
	s.Require().NoError(err)
	defer provider.Close()
	stream, err := provider.Create(s.T().Context(), llm.ResponseParams{
		Reasoning: llm.ReasoningParams{Effort: effort}, Input: []llm.Message{{Role: llm.User, Content: "hi"}},
	})
	s.Require().NoError(err)
	for stream.Next() {
	}
	return sent
}

func (s *OpenWeightsSuite) TestDeepSeekIsSentMaxAsTheVLLMRecipeSpellsIt() {
	flash := s.fieldsSent("deepseek-ai/DeepSeek-V4.1-Flash", "max")
	s.Equal(map[string]any{"thinking": true, "reasoning_effort": "max"}, flash["chat_template_kwargs"])

	pro := s.fieldsSent("deepseek-ai/DeepSeek-V4-Pro-0813", "max")
	s.Equal(map[string]any{"type": "enabled"}, pro["thinking"])
	s.Equal("max", pro["reasoning_effort"])
}

func (s *OpenWeightsSuite) TestOnlyDeepSeekTakesMax() {
	for _, model := range []string{"zai-org/GLM-5.3", "Qwen/Qwen3.5-397B-A17B", "moonshotai/Kimi-K3", "MiniMaxAI/MiniMax-M3", "nvidia/NVIDIA-Nemotron-3.5-Super-VL"} {
		s.Require().NotEqual(FamilyNone, FamilyOf(model), model)
		s.EqualError(Capabilities(model, true, "").Validate(llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: "max"}}),
			`reasoning_effort "max" must be one of ["high"]`, model)
	}
	s.EqualError(Capabilities("nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B", false, "").Validate(llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: "max"}}),
		`reasoning_effort "max" must not be set for a model that does not reason`)
}

func (s *OpenWeightsSuite) TestOnlyAVisionModelAcceptsImages() {
	for _, id := range []string{"nvidia/NVIDIA-Nemotron-3.5-Super-VL", "Qwen/Qwen3-VL-235B-A22B-Instruct", "tencent/Hy4.1-flash"} {
		s.True(Capabilities(id, false, "").Accepts(llm.ModalityImage), id)
	}
	for _, id := range []string{"nvidia/NVIDIA-Nemotron-3-Ultra-550B-A55B", "zai-org/GLM-5.3-Flash", "deepseek-ai/DeepSeek-V4.1-Flash", "tencent/Hy3"} {
		s.False(Capabilities(id, false, "").Accepts(llm.ModalityImage), id)
	}
}

// thinkOnce sends params to a model of host and reports the earlier assistant turn's
// reasoning_content as sent, and the reasoning blocks of the reply, which thinks then answers.
func (s *OpenWeightsSuite) thinkOnce(host Host, model string, thinking bool, params llm.ResponseParams) (string, []llm.ReasoningBlock) {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		s.NoError(json.Unmarshal(raw, &body))
		for _, message := range body.Messages {
			if message["role"] == "assistant" {
				sent, _ = message["reasoning_content"].(string)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":%s}]}` + "\n\n"
		_, _ = io.WriteString(w, fmt.Sprintf(chunk, `{"reasoning_content":"look it up"}`)+fmt.Sprintf(chunk, `{"content":"ok"}`)+
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	host.Provider, host.APIKeyEnvVar, host.BaseURLEnvVar = "host", "UNUSED_KEY", "UNUSED_URL"
	provider, err := host.New(Options{APIKey: "k", Model: model, BaseURL: server.URL, Thinking: thinking})
	s.Require().NoError(err)
	defer provider.Close()
	stream, err := provider.Create(s.T().Context(), params)
	s.Require().NoError(err)
	for stream.Next() {
	}
	s.Require().NoError(stream.Err())
	return sent, stream.Response().ReasoningBlocks
}

func (s *OpenWeightsSuite) TestAHostThatReplaysReasoningSendsPlainThinkingBackWhenTheRequestThinks() {
	loop := func(effort string) llm.ResponseParams {
		return llm.ResponseParams{Reasoning: llm.ReasoningParams{Effort: effort}, Input: []llm.Message{
			{Role: llm.User, Content: "weather?"},
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "weather", Arguments: "{}"}},
				ReasoningBlocks: []llm.ReasoningBlock{{Text: "check it", Signature: llm.PlainSignature}, {Text: "not ours", Signature: "sig"}}},
			{Role: llm.ToolResult, ToolCallID: "c1", Content: "rain"},
		}}
	}
	replays := Host{ReplaysReasoning: true}
	plain := []llm.ReasoningBlock{{Text: "look it up", Signature: llm.PlainSignature}}

	for _, model := range []string{"zai-org/GLM-5.3", "zai-org/GLM-5.3-Flash", "zai-org/GLM-5.4", "moonshotai/Kimi-K3.1-Pro"} {
		sent, blocks := s.thinkOnce(replays, model, false, loop("high"))
		s.Equal("check it", sent, "%s: an effort turns thinking on, and only plain blocks go back", model)
		s.Equal(plain, blocks, model)

		sent, blocks = s.thinkOnce(replays, model, true, loop(""))
		s.Equal("check it", sent, "%s: configured to think", model)
		s.Equal(plain, blocks, model)

		sent, blocks = s.thinkOnce(replays, model, false, loop(""))
		s.Empty(sent, "%s: a request that does not think is sent as before", model)
		s.Empty(blocks, model)

		sent, blocks = s.thinkOnce(Host{}, model, false, loop("high"))
		s.Empty(sent, "%s: a host not seen to read it back is sent as before", model)
		s.Empty(blocks, model)
	}
	for _, model := range []string{"Qwen/Qwen3.8-27B", "MiniMaxAI/MiniMax-M3", "nvidia/NVIDIA-Nemotron-3.5-Super-VL", "deepseek-ai/DeepSeek-V4.1-Flash"} {
		sent, blocks := s.thinkOnce(replays, model, false, loop("high"))
		s.Empty(sent, "%s: a family not seen to read it back is sent as before", model)
		s.Empty(blocks, model)
	}
}
