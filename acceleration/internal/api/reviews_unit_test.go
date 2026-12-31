package api

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type ReviewAnalysisRequestSuite struct {
	suite.Suite
}

func TestReviewAnalysisRequestSuite(t *testing.T) {
	suite.Run(t, new(ReviewAnalysisRequestSuite))
}

func (s *ReviewAnalysisRequestSuite) TestDefaultAnalysisTargetIsLLMSmart() {
	s.Equal("llm-smart", analysisTarget)
}

func (s *ReviewAnalysisRequestSuite) TestCallsWithoutSessionsUseDefaultRegionAndEmptyPolicy() {
	calls := []store.Call{{ID: "call-1"}, {ID: "call-2"}}

	req, err := buildReviewAnalysisRequest("acme", calls, nil, nil, analysisTarget)
	s.Require().NoError(err)
	s.Equal(pricing.DefaultRegion, req.Region())
	s.Equal(options.DataPolicy{}, req.DataPolicy())
	s.Equal("llm-smart", req.Target())
}

func (s *ReviewAnalysisRequestSuite) TestCallsUnderEUConfigsStayInEU() {
	calls := []store.Call{
		{ID: "call-1", SessionID: "sess-1"},
		{ID: "call-2", SessionID: "sess-2"},
	}
	sessionConfigs := map[string]string{"sess-1": "cfg-1", "sess-2": "cfg-2"}
	configs := map[string]store.AgentConfig{
		"cfg-1": {ID: "cfg-1", CustomerID: "acme", Region: pricing.RegionEU},
		"cfg-2": {ID: "cfg-2", CustomerID: "acme", Region: pricing.RegionEU},
	}

	req, err := buildReviewAnalysisRequest("acme", calls, sessionConfigs, configs, analysisTarget)
	s.Require().NoError(err)
	s.Equal(pricing.RegionEU, req.Region())
}

func (s *ReviewAnalysisRequestSuite) TestMultipleConfigsMergeHIPAAAndStrictestDataPolicy() {
	yes := true
	no := false
	calls := []store.Call{
		{ID: "call-1", SessionID: "sess-1"},
		{ID: "call-2", SessionID: "sess-2"},
	}
	sessionConfigs := map[string]string{"sess-1": "cfg-1", "sess-2": "cfg-2"}
	configs := map[string]store.AgentConfig{
		"cfg-1": {
			ID:         "cfg-1",
			CustomerID: "acme",
			Region:     pricing.RegionEU,
			HIPAA:      false,
			Models: store.AgentModels{
				LLMDataPolicy: store.PolicyDataPolicy{
					AllowTraining: &yes,
					Retention:     options.Retention("30d"),
				},
			},
		},
		"cfg-2": {
			ID:         "cfg-2",
			CustomerID: "acme",
			Region:     pricing.RegionEU,
			HIPAA:      true,
			Models: store.AgentModels{
				LLMDataPolicy: store.PolicyDataPolicy{
					AllowTraining: &no,
					Retention:     options.RetentionNone,
				},
			},
		},
	}

	req, err := buildReviewAnalysisRequest("acme", calls, sessionConfigs, configs, analysisTarget)
	s.Require().NoError(err)
	s.Equal(pricing.RegionEU, req.Region())
	s.True(req.DataPolicy().NeedsBAA())
	s.Require().NotNil(req.DataPolicy().AllowTraining)
	s.False(*req.DataPolicy().AllowTraining)
	s.Equal(options.RetentionNone, req.DataPolicy().Retention)
}

func (s *ReviewAnalysisRequestSuite) TestCallsSpanningMoreThanOneRegionAreRefused() {
	calls := []store.Call{
		{ID: "call-eu", SessionID: "sess-eu"},
		{ID: "call-us", SessionID: "sess-us"},
	}
	sessionConfigs := map[string]string{"sess-eu": "cfg-eu", "sess-us": "cfg-us"}
	configs := map[string]store.AgentConfig{
		"cfg-eu": {ID: "cfg-eu", CustomerID: "acme", Region: pricing.RegionEU},
		"cfg-us": {ID: "cfg-us", CustomerID: "acme", Region: pricing.RegionUS},
	}

	_, err := buildReviewAnalysisRequest("acme", calls, sessionConfigs, configs, analysisTarget)
	s.Require().Error(err)
	s.Contains(err.Error(), "more than one region")
}

func (s *ReviewAnalysisRequestSuite) TestEUCallMixedWithDefaultRegionCallIsRefused() {
	calls := []store.Call{
		{ID: "call-eu", SessionID: "sess-eu"},
		{ID: "call-default"},
	}
	sessionConfigs := map[string]string{"sess-eu": "cfg-eu"}
	configs := map[string]store.AgentConfig{
		"cfg-eu": {ID: "cfg-eu", CustomerID: "acme", Region: pricing.RegionEU},
	}

	_, err := buildReviewAnalysisRequest("acme", calls, sessionConfigs, configs, analysisTarget)
	s.Require().Error(err)
	s.Contains(err.Error(), "more than one region")
}

func (s *ReviewAnalysisRequestSuite) TestMissingAgentConfigRefusesAnalysis() {
	calls := []store.Call{{ID: "call-1", SessionID: "sess-1"}}
	sessionConfigs := map[string]string{"sess-1": "cfg-missing"}

	_, err := buildReviewAnalysisRequest("acme", calls, sessionConfigs, map[string]store.AgentConfig{}, analysisTarget)
	s.Require().Error(err)
	s.Contains(err.Error(), "agent config")
}
