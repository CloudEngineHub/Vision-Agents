package openai

import (
	"strings"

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

func (s *OpenAISuite) mostBilled(params llm.ResponseParams) pricing.Quantities {
	provider, err := New(Options{APIKey: "k", Model: "gpt-6-luna"})
	s.Require().NoError(err)
	return provider.MostBilled(params)
}

func (s *OpenAISuite) TestAnUncappedResponseMayBillTheModelsMaxOutputAndAPromptWrittenToTheCache() {
	s.Equal(pricing.Quantities{pricing.OutputTokens: 128_000, pricing.CacheWriteInputTokens: 300}, s.mostBilled(billedPrompt()))
}

func (s *OpenAISuite) TestACappedResponseMayBillItsOwnCap() {
	params := billedPrompt()
	params.MaxOutputTokens = 1_000

	s.Equal(pricing.Quantities{pricing.OutputTokens: 1_000, pricing.CacheWriteInputTokens: 300}, s.mostBilled(params))
}

// The most-billed count puts every picture at 36,000 tokens, the cost of the largest image OpenAI takes.
// This includes a picture sent at low detail, because OpenAI says low detail does not always cost less.
func (s *OpenAISuite) TestEveryPictureCountsTheMostOpenAIBillsForOneImage() {
	params := billedPrompt()
	params.Input = append(params.Input, llmtest.Pictures())

	s.Equal(pricing.Quantities{pricing.OutputTokens: 128_000, pricing.CacheWriteInputTokens: 300 + 3*36_000}, s.mostBilled(params))
}

// A picture at detail auto or high counts the same 36,000 tokens as one at low detail or with no detail.
func (s *OpenAISuite) TestAPictureAtAutoOrHighDetailCountsTheMostOpenAIBillsForOneImage() {
	params := billedPrompt()
	params.Input = append(params.Input, llm.Message{Role: llm.User, Parts: []llm.ContentPart{llmtest.Picture("auto"), llmtest.Picture("high")}})

	s.Equal(pricing.Quantities{pricing.OutputTokens: 128_000, pricing.CacheWriteInputTokens: 300 + 2*36_000}, s.mostBilled(params))
}

// A catalog model without its own cap falls back to the largest cap in the table. A new model
// that writes more than that would then be held for too little.
func (s *OpenAISuite) TestEveryCatalogModelHasAnOutputCap() {
	for _, model := range llmtest.CatalogModels(s.T(), ProviderName) {
		s.Contains(outputCaps, model)
	}
}
