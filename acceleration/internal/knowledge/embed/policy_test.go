package embed

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

type PolicyEmbedderSuite struct {
	suite.Suite
}

func TestPolicyEmbedderSuite(t *testing.T) {
	suite.Run(t, new(PolicyEmbedderSuite))
}

type recordingEmbedder struct {
	tag   string
	calls *[]string
}

func (r recordingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	*r.calls = append(*r.calls, r.tag)
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

func (s *PolicyEmbedderSuite) TestHIPAAAndRegionalPathsSelectDedicatedRoutesAndNeverFallBackToGlobalKey() {
	var calls []string
	pe := &PolicyEmbedder{
		Routes: []PolicyRoute{
			{
				AccountID:   "openai_hipaa_us",
				Region:      "us",
				AllowedUses: []string{"approved_hipaa"},
				BAA:         true,
				DataHandling: options.DataHandling{
					TrainsOnData: options.ClaimNo,
					Retention:    options.RetentionNone,
				},
				Embedder: recordingEmbedder{tag: "hipaa_us", calls: &calls},
			},
		},
		Fallback: recordingEmbedder{tag: "global_fallback", calls: &calls},
	}

	// Default general US workload uses fallback (never lands on approved_hipaa-only route).
	_, err := pe.Embed(WithPolicyScope(context.Background(), PolicyScope{Region: "us"}), []string{"hello"})
	s.Require().NoError(err)
	s.Equal([]string{"global_fallback"}, calls)

	// HIPAA US workload uses dedicated HIPAA route.
	_, err = pe.Embed(WithPolicyScope(context.Background(), PolicyScope{Region: "us", HIPAA: true}), []string{"phi"})
	s.Require().NoError(err)
	s.Equal([]string{"global_fallback", "hipaa_us"}, calls)

	// EU workload with no EU route must fail closed instead of leaking to US global fallback.
	_, err = pe.Embed(WithPolicyScope(context.Background(), PolicyScope{Region: "eu"}), []string{"eu-text"})
	s.Require().ErrorIs(err, ErrNoCompliantEmbedder)
	s.Equal([]string{"global_fallback", "hipaa_us"}, calls)
}

func (s *PolicyEmbedderSuite) TestDisableEnvFallbackRefusesAmbientOpenAIKey() {
	s.T().Setenv("OPENAI_API_KEY", "sk-ambient-global-key")
	_, err := NewOpenAI(OpenAIOptions{DisableEnvFallback: true})
	s.Require().ErrorIs(err, ErrNoAPIKey)
}
