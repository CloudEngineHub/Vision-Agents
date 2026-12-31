// Package embed turns passages and questions into dense vectors for semantic knowledge
// search.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

const (
	apiKeyEnvVar  = "OPENAI_API_KEY"
	baseURLEnvVar = "OPENAI_BASE_URL"
	defaultURL    = "https://api.openai.com"
	embeddingsAPI = "/v1/embeddings"

	// DefaultOpenAIModel is the OpenAI embedding model used when none is named.
	DefaultOpenAIModel = "text-embedding-3-small"
	// defaultBatchSize caps how many inputs go in one request, keeping ingestion well under
	// OpenAI's 2,048-input batch cap.
	defaultBatchSize = 128
	// maxInputTokens caps each trimmed input below OpenAI's 8,191-token single-input limit.
	// Byte-level BPE (cl100k_base) emits at most one token per UTF-8 byte, so trimming to at
	// most 7,500 UTF-8 bytes keeps dense code, base64, and multi-byte CJK safely in range.
	maxInputTokens = 7_500
	// maxBatchTokens caps estimated tokens per embeddings request below OpenAI's 300,000-token
	// per-request limit, splitting even sub-128 batches of large passages across requests.
	maxBatchTokens = 250_000
	// defaultTimeout bounds one outbound embedding request so a stalled call cannot hang
	// ingestion; callers on the live lookup path set a tighter context deadline.
	defaultTimeout = 15 * time.Second
	// errorBodyLimit caps how much of a failed response body is kept in an error.
	errorBodyLimit = 2048
)

// ErrNoAPIKey says no OpenAI API key is configured, so the caller can fall back to keyword
// search without checking error text.
var ErrNoAPIKey = errors.New("embed: " + apiKeyEnvVar + " is required")

// StatusError is a non-200 answer from the embeddings API.
type StatusError struct {
	StatusCode int
	Body       string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("embed: openai returned %d: %s", e.StatusCode, e.Body)
}

// OpenAIOptions configures an OpenAI embedder. APIKey falls back to OPENAI_API_KEY and
// BaseURL falls back to OPENAI_BASE_URL, matching the other OpenAI clients in this service.
type OpenAIOptions struct {
	APIKey string
	// Model defaults to DefaultOpenAIModel.
	Model string
	// BaseURL replaces OpenAI's host, which is what a test or proxy needs.
	BaseURL string
	// Dimensions requests a truncated output vector when positive. Zero uses the model's
	// native dimension count.
	Dimensions int
	// BatchSize caps how many texts go in one request. Zero uses defaultBatchSize.
	BatchSize int
	// Timeout bounds one HTTP request when HTTPClient is nil. Zero uses defaultTimeout.
	Timeout time.Duration
	// DisableEnvFallback refuses falling back to ambient OPENAI_API_KEY when APIKey is empty
	// (enforced for explicit provider-account bindings).
	DisableEnvFallback bool
	// HTTPClient replaces the client built from Timeout.
	HTTPClient *http.Client
}

// OpenAI embeds text through OpenAI's POST /v1/embeddings endpoint.
type OpenAI struct {
	apiKey     string
	model      string
	url        string
	dimensions int
	batchSize  int
	client     *http.Client
}

var _ knowledge.Embedder = (*OpenAI)(nil)

// NewOpenAI validates options and returns an OpenAI embedder.
func NewOpenAI(options OpenAIOptions) (*OpenAI, error) {
	var keys *keypool.Pool
	if options.DisableEnvFallback {
		if strings.TrimSpace(options.APIKey) == "" {
			return nil, stack.Wrap(ErrNoAPIKey)
		}
		keys = keypool.FromEnv(options.APIKey, "")
	} else {
		keys = keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	}
	if keys.Len() == 0 {
		return nil, stack.Wrap(ErrNoAPIKey)
	}
	if options.Model == "" {
		options.Model = DefaultOpenAIModel
	}
	if options.BaseURL == "" {
		options.BaseURL = os.Getenv(baseURLEnvVar)
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultURL
	}
	if options.BatchSize <= 0 {
		options.BatchSize = defaultBatchSize
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{Timeout: options.Timeout}
	}

	return &OpenAI{
		apiKey:     keys.Peek(),
		model:      options.Model,
		url:        endpointURL(options.BaseURL),
		dimensions: options.Dimensions,
		batchSize:  options.BatchSize,
		client:     keys.WrapClient(options.HTTPClient, keypool.Bearer),
	}, nil
}

// endpointURL joins base with /v1/embeddings without duplicating /v1 when OPENAI_BASE_URL
// already ends in /v1.
func endpointURL(base string) string {
	trimmed := strings.TrimSuffix(base, "/")
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/embeddings"
	}
	return trimmed + embeddingsAPI
}

// Embed returns one embedding vector per text in the same order, splitting large inputs
// into batches that stay within both BatchSize and OpenAI's per-request token budget.
func (o *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	prepared := make([]string, len(texts))
	for i, text := range texts {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return nil, stack.Wrap(errors.New("embed: every text must be non-empty"))
		}
		prepared[i] = quote.CutAtRune(trimmed, maxInputTokens)
	}

	vectors := make([][]float32, 0, len(prepared))
	for _, batch := range splitBatches(prepared, o.batchSize, maxBatchTokens) {
		embedded, err := o.embedBatch(ctx, batch)
		if err != nil {
			return nil, err
		}
		vectors = append(vectors, embedded...)
	}
	return vectors, nil
}

// estimateTokens returns a conservative upper bound on OpenAI BPE tokens for text. Every
// byte-level BPE token consumes at least one UTF-8 byte, so len(text) never underestimates
// dense ASCII code, base64, or multi-byte CJK/emoji.
func estimateTokens(text string) int { return len(text) }

// splitBatches partitions prepared texts so every batch stays within maxCount inputs and
// maxTokens estimated tokens while preserving input order.
func splitBatches(texts []string, maxCount, maxTokens int) [][]string {
	var batches [][]string
	start := 0
	batchTokens := 0
	for i, text := range texts {
		tokens := estimateTokens(text)
		if i > start && (i-start >= maxCount || batchTokens+tokens > maxTokens) {
			batches = append(batches, texts[start:i])
			start = i
			batchTokens = 0
		}
		batchTokens += tokens
	}
	if start < len(texts) {
		batches = append(batches, texts[start:])
	}
	return batches
}

type embedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format"`
	Dimensions     int      `json:"dimensions,omitempty"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

func (o *OpenAI) embedBatch(ctx context.Context, batch []string) ([][]float32, error) {
	payload, err := json.Marshal(embedRequest{
		Model:          o.model,
		Input:          batch,
		EncodingFormat: "float",
		Dimensions:     o.dimensions,
	})
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("embed: encode openai request: %w", err))
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url, bytes.NewReader(payload))
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("embed: build openai request: %w", err))
	}
	request.Header.Set("Authorization", "Bearer "+o.apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")

	response, err := o.client.Do(request)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("embed: openai request: %w", err))
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, errorBodyLimit))
		return nil, stack.Wrap(&StatusError{
			StatusCode: response.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		})
	}

	var decoded embedResponse
	if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil {
		return nil, stack.Wrap(fmt.Errorf("embed: decode openai response: %w", err))
	}
	if len(decoded.Data) != len(batch) {
		return nil, stack.Wrap(fmt.Errorf("embed: openai returned %d embeddings for %d inputs", len(decoded.Data), len(batch)))
	}

	ordered := make([][]float32, len(batch))
	for _, item := range decoded.Data {
		if item.Index < 0 || item.Index >= len(batch) {
			return nil, stack.Wrap(fmt.Errorf("embed: openai returned out-of-range index %d for %d inputs", item.Index, len(batch)))
		}
		if ordered[item.Index] != nil {
			return nil, stack.Wrap(fmt.Errorf("embed: openai returned duplicate index %d", item.Index))
		}
		if len(item.Embedding) == 0 {
			return nil, stack.Wrap(fmt.Errorf("embed: openai returned an empty embedding at index %d", item.Index))
		}
		ordered[item.Index] = item.Embedding
	}
	return ordered, nil
}
