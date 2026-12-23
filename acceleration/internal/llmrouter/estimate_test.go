package llmrouter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// pictures is a request of three pictures and no text, capped at 100 output tokens.
func pictures() llm.ResponseParams {
	return llm.ResponseParams{Input: []llm.Message{llmtest.Pictures()}, MaxOutputTokens: 100}
}

// EstimateSuite covers what a session counts a picture at: the provider's most for the reservation of an
// unfunded organization, and 765 tokens (85 at low detail) everywhere else.
type EstimateSuite struct{ suite.Suite }

func TestEstimateSuite(t *testing.T) { suite.Run(t, new(EstimateSuite)) }

const claudeModel = "claude-opus-5"

func (s *EstimateSuite) claudeSession() *Session {
	provider, err := Started(anthropic.New(anthropic.Options{APIKey: "test", Model: claudeModel}))
	s.Require().NoError(err)
	return newSession(provider, routing.ProviderConfig{Provider: "anthropic", Model: claudeModel}, routing.Owner{}, nil, nil)
}

func (s *EstimateSuite) TestAnUnfundedOrganizationReservesEachPictureAtTheMostClaudeBillsForOne() {
	estimate := s.claudeSession().estimate(pictures(), true)

	s.Equal(pricing.Quantities{pricing.OutputTokens: 100, pricing.CacheWriteInputTokens: 3 * 4_784}, estimate)
}

func (s *EstimateSuite) TestAFundedOrganizationEstimatesPicturesAsBefore() {
	estimate := s.claudeSession().estimate(pictures(), false)

	s.Equal(pricing.Quantities{pricing.InputTokens: 765 + 85 + 765, pricing.OutputTokens: 100}, estimate)
}

func (s *EstimateSuite) TestAProviderThatCannotSayTheMostItBillsEstimatesPicturesAsBefore() {
	session := newSession(newStubLLM(), routing.ProviderConfig{Provider: "stub", Model: "stub-model"}, routing.Owner{}, nil, nil)

	s.Equal(pricing.Quantities{pricing.InputTokens: 765 + 85 + 765, pricing.OutputTokens: 100}, session.estimate(pictures(), true))
}

// The prompt a provider counted is shared out over the parts of the prompt by the router's own rough
// count, which stays 765 tokens a picture, 85 at low detail. Twice the rough total is reported, so each
// part gets twice its rough count.
func (s *EstimateSuite) TestTheRecordedPartsOfAPromptAreSharedOutByTheRoughCountOfAPicture() {
	session, provider, sink := sinkSession(s.T())

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: []llm.Message{llmtest.Pictures()}})
	s.Require().NoError(err)
	provider.script(0).Usage(llm.Usage{InputTokens: 2 * (765 + 85 + 765), OutputTokens: 1})
	provider.script(0).Done()
	drain(stream)

	row := sink.only(s.T())
	s.Equal(store.InputParts{ImageTokens: 2 * (765 + 85), VideoTokens: 2 * 765}, row.InputParts)
}
