package usage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type LimitsSuite struct {
	suite.Suite
}

func TestLimitsSuite(t *testing.T) {
	suite.Run(t, new(LimitsSuite))
}

func (s *LimitsSuite) TestAllowedModelsAndMaxRequestCostRoundTripThroughOver() {
	tier := Limits{
		AllowedModels:        []string{"openai/gpt-5-mini", "google/gemini-2.5-flash"},
		MaxRequestCostMicros: new(int64(500_000)),
	}

	s.Equal(tier, tier.Over(Limits{}))

	overrideModels := []string{"anthropic/claude-haiku-4"}
	replaced := tier.Over(Limits{
		AllowedModels:        overrideModels,
		MaxRequestCostMicros: new(int64(250_000)),
	})
	overrideModels[0] = "mutated/model"
	s.Equal([]string{"anthropic/claude-haiku-4"}, replaced.AllowedModels, "Over clones the override slice")
	capMicros, limited := replaced.MaxRequestCost()
	s.True(limited)
	s.Equal(int64(250_000), capMicros)

	lifted := tier.Over(Limits{MaxRequestCostMicros: new(int64(0))})
	s.Equal(tier.AllowedModels, lifted.AllowedModels)
	_, limited = lifted.MaxRequestCost()
	s.False(limited, "setting max_request_cost_micros to 0 lifts the tier limit")
}

func (s *LimitsSuite) TestCompactAndIsZeroHandleAllowedModelsAndMaxRequestCost() {
	emptyModels := Limits{AllowedModels: []string{}}
	s.True(emptyModels.IsZero())
	s.Nil(emptyModels.Compact().AllowedModels)

	withModels := Limits{AllowedModels: []string{"openai/gpt-5-mini"}}
	s.False(withModels.IsZero())
	s.Equal([]string{"openai/gpt-5-mini"}, withModels.Compact().AllowedModels)

	zeroCost := Limits{MaxRequestCostMicros: new(int64(0))}
	s.False(zeroCost.IsZero(), "0 is an explicit override that lifts a tier limit")
	s.NotNil(zeroCost.Compact().MaxRequestCostMicros)
	_, limited := zeroCost.MaxRequestCost()
	s.False(limited)

	withCost := Limits{MaxRequestCostMicros: new(int64(100_000))}
	s.False(withCost.IsZero())
	capMicros, limited := withCost.MaxRequestCost()
	s.True(limited)
	s.Equal(int64(100_000), capMicros)
}

func (s *LimitsSuite) TestProblemAcceptsValidAllowedModelsAndMaxRequestCost() {
	maxList := make([]string, maxAllowedModels)
	for i := range maxList {
		maxList[i] = fmt.Sprintf("openai/model-%d", i)
	}
	s.Empty(Limits{
		AllowedModels:        maxList,
		MaxRequestCostMicros: new(int64(0)),
	}.Problem())

	longest := "p/" + strings.Repeat("a", maxAllowedModelLength-2)
	s.Len(longest, maxAllowedModelLength)
	s.Empty(Limits{
		AllowedModels:        []string{longest, "openrouter/openai/gpt-5-mini"},
		MaxRequestCostMicros: new(int64(500_000)),
	}.Problem())
}

func (s *LimitsSuite) TestProblemRefusesTooManyAllowedModels() {
	tooMany := make([]string, maxAllowedModels+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("openai/model-%d", i)
	}

	problem := Limits{AllowedModels: tooMany}.Problem()

	s.Contains(problem, "allowed_models")
	s.Contains(problem, "256")
}

func (s *LimitsSuite) TestProblemRefusesEmptyOrOversizedAllowedModel() {
	s.Contains(Limits{AllowedModels: []string{""}}.Problem(), "allowed_models")

	tooLong := "p/" + strings.Repeat("a", maxAllowedModelLength-1)
	s.Len(tooLong, maxAllowedModelLength+1)
	s.Contains(Limits{AllowedModels: []string{tooLong}}.Problem(), "allowed_models")
}

func (s *LimitsSuite) TestProblemRefusesNonUTF8OrControlCharactersInAllowedModels() {
	s.Contains(Limits{AllowedModels: []string{"openai/gpt\xfe"}}.Problem(), "UTF-8")
	s.Contains(Limits{AllowedModels: []string{"openai/gpt\n"}}.Problem(), "control character")
	s.Contains(Limits{AllowedModels: []string{"openai/gpt\x00"}}.Problem(), "control character")
}

func (s *LimitsSuite) TestProblemRefusesAllowedModelWithoutProviderAndModel() {
	s.Contains(Limits{AllowedModels: []string{"gpt-5"}}.Problem(), "provider/model")
	s.Contains(Limits{AllowedModels: []string{"/gpt-5"}}.Problem(), "provider/model")
	s.Contains(Limits{AllowedModels: []string{"openai/"}}.Problem(), "provider/model")
}

func (s *LimitsSuite) TestProblemRefusesNegativeMaxRequestCost() {
	problem := Limits{MaxRequestCostMicros: new(int64(-1))}.Problem()

	s.Contains(problem, "max_request_cost_micros is -1")
}
