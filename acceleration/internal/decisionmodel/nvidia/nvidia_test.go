package nvidia

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
)

const answered = `{"model":"nvidia/nemotron-3.5-decision-8b","answers":{"heard":{"type":"noul","noul":0.94}},
	"usage":{"input_tokens":58,"output_tokens":0}}`

type NvidiaSuite struct {
	suite.Suite
	ctx    context.Context
	server *httptest.Server
	client *Client

	path    string
	auth    string
	body    map[string]any
	status  int
	respond string
}

func TestNvidiaSuite(t *testing.T) {
	suite.Run(t, new(NvidiaSuite))
}

func (s *NvidiaSuite) SetupTest() {
	s.ctx = context.Background()
	s.status, s.respond = http.StatusOK, answered
	s.path, s.auth, s.body = "", "", nil
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.auth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		s.body = map[string]any{}
		_ = json.Unmarshal(raw, &s.body)
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.respond))
	}))
	s.T().Cleanup(s.server.Close)

	client, err := New(Options{APIKey: "nvapi-test", BaseURL: s.server.URL})
	s.Require().NoError(err)
	s.client = client
}

func (s *NvidiaSuite) ask(state any, questions map[string]decisionmodel.Question) (decisionmodel.Result, error) {
	return s.client.Classify(s.ctx, decisionmodel.Request{State: state, Questions: questions})
}

func (s *NvidiaSuite) heard() map[string]decisionmodel.Question {
	return map[string]decisionmodel.Question{"heard": decisionmodel.Noul("Did anyone speak?", "", "")}
}

func (s *NvidiaSuite) TestAKeyIsRequiredForTheHostedAPI() {
	s.T().Setenv(apiKeyEnvVar, "")
	s.T().Setenv(baseURLEnvVar, "")

	_, err := New(Options{})

	s.ErrorContains(err, apiKeyEnvVar)
}

func (s *NvidiaSuite) TestASelfHostedBaseURLDoesNotRequireAKey() {
	s.T().Setenv(apiKeyEnvVar, "")
	client, err := New(Options{BaseURL: s.server.URL})
	s.Require().NoError(err)

	_, err = client.Classify(s.ctx, decisionmodel.Request{State: "hello?", Questions: s.heard()})
	s.Require().NoError(err)

	s.Equal("/v1/systemone", s.path)
	s.Empty(s.auth)
}

func (s *NvidiaSuite) TestTheQuestionsGoToSystemOneWithBearerAuth() {
	result, err := s.ask("hello?", s.heard())
	s.Require().NoError(err)

	s.Equal("/v1/systemone", s.path)
	s.Equal("Bearer nvapi-test", s.auth)
	s.Equal(DefaultModel, s.body["model"])
	s.Equal("nvidia", s.client.Provider())
	s.Equal(DefaultModel, result.Model)
	s.InDelta(0.94, result.Answers["heard"].Yes, 0.001)
	s.EqualValues(58, result.Usage.InputTokens)
}

func (s *NvidiaSuite) TestABaseURLWithV1DoesNotDuplicateThePrefix() {
	client, err := New(Options{APIKey: "nvapi-test", BaseURL: s.server.URL + "/v1"})
	s.Require().NoError(err)

	_, err = client.Classify(s.ctx, decisionmodel.Request{State: "hello?", Questions: s.heard()})
	s.Require().NoError(err)

	s.Equal("/v1/systemone", s.path)
}

func (s *NvidiaSuite) TestStructuredStateIsEncodedAsAJSONString() {
	_, err := s.ask(map[string]any{"policy": "SDK only", "message": "pizza?"}, s.heard())
	s.Require().NoError(err)

	stateStr, ok := s.body["state"].(string)
	s.Require().True(ok, "NVIDIA expects state as a JSON string")
	s.JSONEq(`{"policy":"SDK only","message":"pizza?"}`, stateStr)
}

func (s *NvidiaSuite) TestChoiceCriteriaNeverContainsNullValues() {
	s.respond = `{"model":"nvidia/nemotron-3.5-decision-8b","answers":{"queue":{"type":"choice","choice":"billing",
		"probabilities":{"billing":0.88,"other":0.12},"confidence":0.88}},
		"usage":{"input_tokens":70,"output_tokens":0}}`

	result, err := s.ask("charged twice", map[string]decisionmodel.Question{
		"queue": decisionmodel.Choice("Which queue?", map[string]string{"billing": "Payments.", "other": ""}),
	})
	s.Require().NoError(err)

	questions := s.body["questions"].(map[string]any)
	queue := questions["queue"].(map[string]any)
	s.Equal(map[string]any{"billing": "Payments.", "other": ""}, queue["criteria"])
	s.Equal("billing", result.Answers["queue"].Chosen)
	s.InDelta(0.88, result.Answers["queue"].Confidence, 0.001)
}

func (s *NvidiaSuite) TestAnUnansweredQuestionIsAFailureRatherThanAZero() {
	_, err := s.ask("hello?", map[string]decisionmodel.Question{
		"heard":    decisionmodel.Noul("Did anyone speak?", "", ""),
		"shouting": decisionmodel.Noul("Is anyone shouting?", "", ""),
	})

	s.ErrorContains(err, "shouting")
}

func (s *NvidiaSuite) TestAudioInputIsRefusedBeforeCallingTheAPI() {
	_, err := s.client.Classify(s.ctx, decisionmodel.Request{
		Audio:     []decisionmodel.Audio{{Data: []byte("wav"), MIMEType: "audio/wav"}},
		Questions: s.heard(),
	})

	s.ErrorContains(err, "audio input is not supported")
	s.Empty(s.path)
}

func (s *NvidiaSuite) TestNothingIsSentForAnEmptyState() {
	_, err := s.ask("  ", s.heard())

	s.ErrorContains(err, "empty")
	s.Empty(s.path)
}

func (s *NvidiaSuite) TestFailuresMapOntoTheContract() {
	cases := map[int]error{
		http.StatusTooManyRequests:     decisionmodel.ErrRateLimited,
		http.StatusInternalServerError: decisionmodel.ErrUnavailable,
		http.StatusBadGateway:          decisionmodel.ErrUnavailable,
		http.StatusServiceUnavailable:  decisionmodel.ErrUnavailable,
		http.StatusGatewayTimeout:      decisionmodel.ErrUnavailable,
	}
	for status, want := range cases {
		s.status, s.respond = status, `{"detail":"try later"}`
		_, err := s.ask("hello?", s.heard())
		s.ErrorIs(err, want, "status %d", status)
	}

	s.status, s.respond = http.StatusBadRequest, `{"detail":"bad question"}`
	_, err := s.ask("hello?", s.heard())
	s.ErrorContains(err, "nvidia: the API returned 400")
	s.NotErrorIs(err, decisionmodel.ErrRateLimited)
	s.NotErrorIs(err, decisionmodel.ErrUnavailable)
}

func (s *NvidiaSuite) TestAnAPINobodyCanReachIsUnavailable() {
	client, err := New(Options{APIKey: "nvapi-test", BaseURL: "http://127.0.0.1:1"})
	s.Require().NoError(err)

	_, err = client.Classify(s.ctx, decisionmodel.Request{State: "hello?", Questions: s.heard()})

	s.ErrorIs(err, decisionmodel.ErrUnavailable)
}
