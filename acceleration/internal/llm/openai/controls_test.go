package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

type OpenAIControlsSuite struct {
	suite.Suite
}

func TestOpenAIControlsSuite(t *testing.T) {
	suite.Run(t, new(OpenAIControlsSuite))
}

func (s *OpenAIControlsSuite) TestDisableEnvFallbackRefusesAmbientAPIKey() {
	s.T().Setenv("OPENAI_API_KEY", "sk-ambient-global")
	_, err := New(Options{
		Model:              "gpt-5-mini",
		DisableEnvFallback: true,
	})
	s.Require().Error(err)
	s.ErrorContains(err, "explicit account API key is required")
}

func (s *OpenAIControlsSuite) TestExplicitControlsAndAccountTokenAreSentOnWire() {
	s.T().Setenv("OPENAI_API_KEY", "sk-ambient-should-not-be-used")

	var capturedAuth string
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &capturedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n")
	}))
	defer srv.Close()

	storeFalse := false
	bgFalse := false
	client, err := New(Options{
		Model:              "gpt-5-mini",
		APIKey:             "sk-hipaa-account-token",
		BaseURL:            srv.URL,
		Store:              &storeFalse,
		Background:         &bgFalse,
		DisableEnvFallback: true,
	})
	s.Require().NoError(err)
	defer client.Close()

	stream, err := client.Create(context.Background(), llm.ResponseParams{
		Input: []llm.Message{{Role: llm.User, Content: "hi"}},
	})
	s.Require().NoError(err)
	_, err = llm.Collect(stream)
	s.Require().NoError(err)

	s.Equal("Bearer sk-hipaa-account-token", capturedAuth)
	s.Equal(false, capturedBody["store"])
	s.Equal(false, capturedBody["background"])
}
