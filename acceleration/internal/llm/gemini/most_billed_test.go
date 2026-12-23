package gemini

import (
	"strings"

	"golang.org/x/oauth2"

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

func (s *GeminiSuite) mostBilled(params llm.ResponseParams) pricing.Quantities {
	provider, err := New(Options{APIKey: "k", Model: "gemini-4-neon"})
	s.Require().NoError(err)
	return provider.MostBilled(params)
}

func (s *GeminiSuite) TestAnUncappedResponseMayBillTheModelsMaxOutputAndThePromptAsInput() {
	s.Equal(pricing.Quantities{pricing.OutputTokens: 65_536, pricing.InputTokens: 300}, s.mostBilled(billedPrompt()))
}

func (s *GeminiSuite) TestACappedResponseMayBillItsOwnCap() {
	params := billedPrompt()
	params.MaxOutputTokens = 1_000

	s.Equal(pricing.Quantities{pricing.OutputTokens: 1_000, pricing.InputTokens: 300}, s.mostBilled(params))
}

// Each picture may cost 2,240 tokens, the cost of an image at the highest media resolution. That holds
// for a video frame and for a picture sent at low detail too.
func (s *GeminiSuite) TestEveryPictureCountsTheMostGoogleBillsForOneImage() {
	params := billedPrompt()
	params.Input = append(params.Input, llmtest.Pictures())

	s.Equal(pricing.Quantities{pricing.OutputTokens: 65_536, pricing.InputTokens: 300 + 3*2_240}, s.mostBilled(params))
}

// A catalog model without its own cap falls back to the largest cap in the table. A new model
// that writes more than that would then be held for too little.
func (s *GeminiSuite) TestEveryCatalogModelHasAnOutputCap() {
	for _, model := range llmtest.CatalogModels(s.T(), ProviderName) {
		s.Contains(outputCaps, model)
	}
}

// A key list with no key in it passes the check on the option and fails in the client, so New
// returns that error and not a model with nothing behind it.
func (s *GeminiSuite) TestAKeyListWithNoKeyIsRefused() {
	s.T().Setenv("GOOGLE_API_KEY", "")

	provider, err := New(Options{APIKey: ",", Model: "gemini-3.8-flash"})

	s.Error(err)
	s.Nil(provider)
}

// differingCaps gives each model a cap of its own, so a lookup under another name shows.
func (s *GeminiSuite) differingCaps() {
	original := outputCaps
	outputCaps = llm.OutputCaps{"gemini-4-neon": 1_000, "gemini-4-argon": 2_000}
	s.T().Cleanup(func() { outputCaps = original })
}

func (s *GeminiSuite) TestTheOutputCapIsThatOfTheModelAsTheCatalogNamesIt() {
	s.differingCaps()

	s.EqualValues(1_000, s.mostBilled(billedPrompt())[pricing.OutputTokens])
}

// Vertex AI is sent the name with google/ in front, which the table does not hold.
func (s *GeminiSuite) TestTheOutputCapOfAModelOnVertexIsThatOfTheModelAsTheCatalogNamesIt() {
	s.differingCaps()
	s.T().Setenv("VERTEX_PROJECT_ID", "stream-eu-test")
	provider, err := New(Options{
		Model:       "gemini-4-neon",
		BaseURL:     "https://europe-west4-aiplatform.googleapis.com",
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"}),
	})
	s.Require().NoError(err)

	s.EqualValues(1_000, provider.MostBilled(billedPrompt())[pricing.OutputTokens])
}
