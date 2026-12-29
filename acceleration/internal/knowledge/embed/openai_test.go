package embed

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"
)

type openAIStub struct {
	server *httptest.Server

	mu       sync.Mutex
	paths    []string
	auths    []string
	requests []map[string]any
	handler  func(w http.ResponseWriter, body map[string]any)
}

func newOpenAIStub() *openAIStub {
	stub := &openAIStub{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)

		stub.mu.Lock()
		stub.paths = append(stub.paths, r.URL.Path)
		stub.auths = append(stub.auths, r.Header.Get("Authorization"))
		stub.requests = append(stub.requests, body)
		handler := stub.handler
		stub.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if handler != nil {
			handler(w, body)
			return
		}
		inputs, _ := body["input"].([]any)
		data := make([]map[string]any, len(inputs))
		for i := range inputs {
			data[i] = map[string]any{
				"index":     i,
				"embedding": []float32{float32(i + 1), 0.5},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	return stub
}

type OpenAISuite struct {
	suite.Suite
	ctx  context.Context
	stub *openAIStub
}

func TestOpenAISuite(t *testing.T) {
	suite.Run(t, new(OpenAISuite))
}

func (s *OpenAISuite) SetupTest() {
	s.ctx = s.T().Context()
	s.stub = newOpenAIStub()
	s.T().Cleanup(s.stub.server.Close)
}

func (s *OpenAISuite) TestAnAPIKeyIsRequired() {
	s.T().Setenv("OPENAI_API_KEY", "")

	_, err := NewOpenAI(OpenAIOptions{BaseURL: s.stub.server.URL})

	s.ErrorIs(err, ErrNoAPIKey)
}

func (s *OpenAISuite) TestEmbedSendsModelAndReturnsVectorsInInputOrder() {
	s.stub.handler = func(w http.ResponseWriter, _ map[string]any) {
		// Return items out of order to verify index-based ordering rather than slice position.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float32{0, 1}},
				{"index": 0, "embedding": []float32{1, 0}},
			},
		})
	}
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	vectors, err := client.Embed(s.ctx, []string{"refund policy", "warranty coverage"})

	s.Require().NoError(err)
	s.Equal([][]float32{{1, 0}, {0, 1}}, vectors)
	s.Equal([]string{"/v1/embeddings"}, s.stub.paths)
	s.Equal([]string{"Bearer sk-test"}, s.stub.auths)
	s.Equal(DefaultOpenAIModel, s.stub.requests[0]["model"])
	s.Equal("float", s.stub.requests[0]["encoding_format"])
}

func (s *OpenAISuite) TestBaseURLWithV1SuffixDoesNotDuplicateV1() {
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL + "/v1",
	})
	s.Require().NoError(err)

	_, err = client.Embed(s.ctx, []string{"shipping"})

	s.Require().NoError(err)
	s.Equal([]string{"/v1/embeddings"}, s.stub.paths)
}

func (s *OpenAISuite) TestLargeInputsAreEmbeddedInBatchesAndPreserveOrder() {
	s.stub.handler = func(w http.ResponseWriter, body map[string]any) {
		inputs := body["input"].([]any)
		data := make([]map[string]any, len(inputs))
		for i, raw := range inputs {
			text := raw.(string)
			data[i] = map[string]any{
				"index":     i,
				"embedding": []float32{float32(len(text))},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:    "sk-test",
		BaseURL:   s.stub.server.URL,
		BatchSize: 2,
	})
	s.Require().NoError(err)

	vectors, err := client.Embed(s.ctx, []string{"a", "bb", "ccc", "dddd", "eeeee"})

	s.Require().NoError(err)
	s.Len(s.stub.requests, 3)
	s.Equal([][]float32{{1}, {2}, {3}, {4}, {5}}, vectors)
}

func (s *OpenAISuite) TestBlankInputIsRejectedBeforeTheNetwork() {
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	_, err = client.Embed(s.ctx, []string{"valid", "   "})

	s.Require().Error(err)
	s.Empty(s.stub.requests)
}

func (s *OpenAISuite) TestEmptySliceMakesNoRequest() {
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	vectors, err := client.Embed(s.ctx, nil)

	s.Require().NoError(err)
	s.Nil(vectors)
	s.Empty(s.stub.requests)
}

func (s *OpenAISuite) TestOversizedPassageIsTrimmedToFitTheModelsTokenLimit() {
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	huge := strings.Repeat("a", maxInputTokens+500)
	_, err = client.Embed(s.ctx, []string{huge})

	s.Require().NoError(err)
	sent := s.stub.requests[0]["input"].([]any)[0].(string)
	s.LessOrEqual(estimateTokens(sent), maxInputTokens)
}

func (s *OpenAISuite) TestDenseCJKInputIsTrimmedAtRuneBoundaryWithinTokenBudget() {
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	// 4,000 CJK characters occupy 12,000 UTF-8 bytes and can exceed OpenAI's 8,191-token
	// single-input limit if only capped at 16 KB.
	denseCJK := strings.Repeat("退", 4000)
	_, err = client.Embed(s.ctx, []string{denseCJK})

	s.Require().NoError(err)
	sent := s.stub.requests[0]["input"].([]any)[0].(string)
	s.True(utf8.ValidString(sent), "trimmed multi-byte CJK input must remain valid UTF-8")
	s.LessOrEqual(estimateTokens(sent), maxInputTokens)
	s.NotEmpty(sent)
}

func (s *OpenAISuite) TestLargeInputsBelowBatchCountAreSplitByRequestTokenBudget() {
	s.stub.handler = func(w http.ResponseWriter, body map[string]any) {
		inputs := body["input"].([]any)
		data := make([]map[string]any, len(inputs))
		for i, raw := range inputs {
			text := raw.(string)
			data[i] = map[string]any{
				"index":     i,
				"embedding": []float32{float32(text[0])},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	// 40 inputs is well below defaultBatchSize (128), but 40 * 7,500 = 300,000 estimated
	// tokens exceeds maxBatchTokens (250,000), forcing a split into two requests.
	inputs := make([]string, 40)
	for i := range inputs {
		prefix := string(rune('A' + (i % 26)))
		inputs[i] = prefix + strings.Repeat("x", maxInputTokens-1)
	}

	vectors, err := client.Embed(s.ctx, inputs)

	s.Require().NoError(err)
	s.Require().Len(vectors, len(inputs))
	s.Require().Len(s.stub.requests, 2, "batch must split by token budget even with fewer than 128 inputs")
	for _, req := range s.stub.requests {
		batchTokens := 0
		for _, raw := range req["input"].([]any) {
			batchTokens += estimateTokens(raw.(string))
		}
		s.LessOrEqual(batchTokens, maxBatchTokens)
	}
	for i, vec := range vectors {
		s.Equal([]float32{float32(inputs[i][0])}, vec)
	}
}

func (s *OpenAISuite) TestAnHTTPErrorReturnsStatusError() {
	s.stub.handler = func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limit reached"}}`))
	}
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	_, err = client.Embed(s.ctx, []string{"refunds"})

	var statusErr *StatusError
	s.Require().ErrorAs(err, &statusErr)
	s.Equal(http.StatusTooManyRequests, statusErr.StatusCode)
	s.Contains(statusErr.Body, "rate limit reached")
}

func (s *OpenAISuite) TestMissingEmbeddingsInResponseAreRejected() {
	s.stub.handler = func(w http.ResponseWriter, _ map[string]any) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float32{1}}},
		})
	}
	client, err := NewOpenAI(OpenAIOptions{
		APIKey:  "sk-test",
		BaseURL: s.stub.server.URL,
	})
	s.Require().NoError(err)

	_, err = client.Embed(s.ctx, []string{"one", "two"})

	s.ErrorContains(err, "1 embeddings for 2 inputs")
}
