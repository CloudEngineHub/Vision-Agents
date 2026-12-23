package anthropic

import (
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

// billedPrompt is a request of 100 tokens of instructions and 200 of conversation, at four
// characters a token.
func billedPrompt() llm.ResponseParams {
	return llm.ResponseParams{
		Instructions: strings.Repeat("i", 400),
		Input:        []llm.Message{{Role: llm.User, Content: strings.Repeat("u", 800)}},
	}
}

// mostBilled returns what the provider says one response to params may bill, and the cap the
// request was sent with.
func (s *AnthropicSuite) mostBilled(params llm.ResponseParams) (pricing.Quantities, any) {
	provider := s.provider(Options{})
	_, err := s.collect(provider, params)
	s.Require().NoError(err)
	return provider.(*LLM).MostBilled(params), s.sent()[0].body["max_tokens"]
}

func (s *AnthropicSuite) TestAnUncappedResponseMayBillItsDefaultCapAndAPromptWrittenToTheCache() {
	most, sentCap := s.mostBilled(billedPrompt())

	s.EqualValues(64000, sentCap)
	s.Equal(pricing.Quantities{pricing.OutputTokens: 64000, pricing.CacheWriteInputTokens: 300}, most)
}

func (s *AnthropicSuite) TestACappedResponseMayBillItsOwnCap() {
	params := billedPrompt()
	params.MaxOutputTokens = 1000

	most, sentCap := s.mostBilled(params)

	s.EqualValues(1000, sentCap)
	s.Equal(pricing.Quantities{pricing.OutputTokens: 1000, pricing.CacheWriteInputTokens: 300}, most)
}

// The tools, the instructions and the system turns that open the input all go out as the system
// prompt, which an hour-long TTL keeps for an hour.
func (s *AnthropicSuite) TestAnHourLongTTLWritesTheToolsAndTheSystemPromptAtTheHourRate() {
	params := billedPrompt()
	params.PromptCacheOptions.TTL = time.Hour
	params.Tools = []llm.Tool{{Name: "look", Description: strings.Repeat("d", 40), Parameters: map[string]any{"type": "object"}}}
	params.Input = append([]llm.Message{
		{Role: llm.System, Content: strings.Repeat("s", 40)},
		{Role: llm.System, Content: strings.Repeat("t", 80)},
	}, params.Input...)

	most, _ := s.mostBilled(params)

	s.Len(s.sent()[0].body["system"], 3, "both system turns joined the system prompt")
	s.Equal(pricing.Quantities{
		pricing.OutputTokens: 64000, pricing.CacheWrite1hInputTokens: 100 + 16 + 10 + 20, pricing.CacheWriteInputTokens: 200,
	}, most)
}

func (s *AnthropicSuite) TestExplicitCachingBillsTheConversationAsPlainInput() {
	params := billedPrompt()
	params.PromptCacheOptions.Mode = llm.CacheExplicit

	most, _ := s.mostBilled(params)

	s.Equal(pricing.Quantities{pricing.OutputTokens: 64000, pricing.CacheWriteInputTokens: 100, pricing.InputTokens: 200}, most)
}

// Claude has no detail setting that costs less, so the most-billed count puts every picture at 4,784 tokens,
// the cost of the largest image. The pictures are written to the cache with the conversation, not with the system prompt.
func (s *AnthropicSuite) TestEveryPictureCountsTheMostClaudeBillsForOneImage() {
	params := billedPrompt()
	params.PromptCacheOptions.TTL = time.Hour
	params.Input = append(params.Input, llmtest.Pictures())

	most, _ := s.mostBilled(params)

	s.Equal(pricing.Quantities{
		pricing.OutputTokens: 64000, pricing.CacheWrite1hInputTokens: 100, pricing.CacheWriteInputTokens: 200 + 3*4_784,
	}, most)
}
