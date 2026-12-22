// Package nvidia asks NVIDIA's Nemotron Decision models (hosted on build.nvidia.com or
// self-hosted via llama-server, vLLM, or SGLang) for typed judgements over the System One
// wire format.
//
// NVIDIA's hosted endpoint (POST https://integrate.api.nvidia.com/v1/systemone) serves the
// System One schema with two stricter requirements than systemone.Client: `state` must be a
// JSON string (structured states are JSON-encoded into that string), and choice `criteria`
// values must be strings rather than null. Self-hosted servers on a custom NVIDIA_BASE_URL
// may also run without an API key.
package nvidia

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

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is how this is named in stats and configuration.
const ProviderName = "nvidia"

const (
	apiKeyEnvVar  = "NVIDIA_API_KEY"
	baseURLEnvVar = "NVIDIA_BASE_URL"
	defaultURL    = "https://integrate.api.nvidia.com"
	path          = "/v1/systemone"
	// DefaultModel is NVIDIA Nemotron 3.5 Decision 8B.
	DefaultModel = "nvidia/nemotron-3.5-decision-8b"
)

// defaultTimeout bounds one request on the live path.
const defaultTimeout = 6 * time.Second

// errorBodyLimit caps how much of a failed response is read into an error message.
const errorBodyLimit = 2048

// StatusError is a request the API refused, with its status so a caller can tell a bad
// question from a rate limit.
type StatusError struct {
	StatusCode int
	Body       string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: the API returned %d: %s", ProviderName, e.StatusCode, e.Body)
}

// Unwrap says which of decisionmodel's failures this is.
func (e *StatusError) Unwrap() error {
	switch e.StatusCode {
	case http.StatusTooManyRequests:
		return decisionmodel.ErrRateLimited
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return decisionmodel.ErrUnavailable
	}
	return nil
}

// Options configures a Client. APIKey falls back to NVIDIA_API_KEY; a custom BaseURL (or
// NVIDIA_BASE_URL) may omit the key for unauthenticated local inference servers.
type Options struct {
	APIKey string
	// Model is which model answers. Empty means DefaultModel.
	Model string
	// BaseURL replaces the API host for self-hosted Nemotron Decision servers (llama-server,
	// vLLM, SGLang) or tests. Empty reads NVIDIA_BASE_URL, then NVIDIA's hosted API.
	BaseURL string
	// Timeout bounds one request. Zero means defaultTimeout.
	Timeout time.Duration
	// HTTPClient replaces the one built from Timeout.
	HTTPClient *http.Client
}

// Client asks NVIDIA Nemotron Decision for judgements. It satisfies decisionmodel.Provider.
type Client struct {
	apiKey string
	model  string
	url    string
	client *http.Client
}

// New validates the options and returns a Client.
func New(options Options) (*Client, error) {
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.BaseURL == "" {
		options.BaseURL = os.Getenv(baseURLEnvVar)
	}
	customBase := options.BaseURL != "" && strings.TrimSuffix(options.BaseURL, "/") != defaultURL
	if options.BaseURL == "" {
		options.BaseURL = defaultURL
	}

	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 && !customBase {
		return nil, stack.Wrap(errors.New(ProviderName + ": " + apiKeyEnvVar + " is required"))
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{Timeout: options.Timeout}
	}

	httpClient := options.HTTPClient
	apiKey := ""
	if keys.Len() > 0 {
		apiKey = keys.Peek()
		httpClient = keys.WrapClient(options.HTTPClient, keypool.Bearer)
	}

	return &Client{
		apiKey: apiKey,
		model:  options.Model,
		url:    endpointURL(options.BaseURL),
		client: httpClient,
	}, nil
}

// endpointURL joins base with /v1/systemone without duplicating /v1 when NVIDIA_BASE_URL
// already ends in /v1.
func endpointURL(base string) string {
	trimmed := strings.TrimSuffix(base, "/")
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/systemone"
	}
	return trimmed + path
}

// Provider is how this is named in stats.
func (c *Client) Provider() string { return ProviderName }

// Model is the model this asks.
func (c *Client) Model() string { return c.model }

// Start opens nothing: every judgement is one request.
func (c *Client) Start(context.Context) error { return nil }

// Close releases nothing, for the same reason.
func (c *Client) Close() error { return nil }

type wireRequest struct {
	Model     string                  `json:"model"`
	State     string                  `json:"state"`
	Questions map[string]wireQuestion `json:"questions"`
}

type wireQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type wireAnswer struct {
	Type          string             `json:"type"`
	Chosen        string             `json:"choice"`
	Yes           float64            `json:"noul"`
	Level         float64            `json:"score"`
	Legend        map[string]string  `json:"legend"`
	Probabilities map[string]float64 `json:"probabilities"`
	Confidence    float64            `json:"confidence"`
}

type wireResponse struct {
	Model   string                `json:"model"`
	Answers map[string]wireAnswer `json:"answers"`
	Usage   struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
}

func encodeState(state any) (string, error) {
	if state == nil {
		return "", errors.New(ProviderName + ": the state is empty")
	}
	if text, ok := state.(string); ok {
		if strings.TrimSpace(text) == "" {
			return "", errors.New(ProviderName + ": the state is empty")
		}
		return text, nil
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("%s: encode state: %w", ProviderName, err)
	}
	if strings.TrimSpace(string(encoded)) == "" {
		return "", errors.New(ProviderName + ": the state is empty")
	}
	return string(encoded), nil
}

// normalizeCriteria turns Choice criteria maps with nil *string values into
// map[string]string with empty strings, matching NVIDIA's strict Record<string, string>
// schema.
func normalizeCriteria(q decisionmodel.Question) any {
	if q.Type != decisionmodel.TypeChoice {
		return q.Criteria
	}
	raw, ok := q.Criteria.(map[string]*string)
	if !ok {
		return q.Criteria
	}
	clean := make(map[string]string, len(raw))
	for opt, desc := range raw {
		if desc != nil {
			clean[opt] = *desc
		} else {
			clean[opt] = ""
		}
	}
	return clean
}

// Classify puts every question to Nemotron Decision in one request and hands back the answers.
func (c *Client) Classify(
	ctx context.Context, asked decisionmodel.Request,
) (decisionmodel.Result, error) {
	if err := asked.Validate(); err != nil {
		return decisionmodel.Result{}, stack.Wrap(err)
	}
	if len(asked.Audio) > 0 {
		return decisionmodel.Result{}, stack.Wrap(errors.New(ProviderName + ": audio input is not supported"))
	}
	state, err := encodeState(asked.State)
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(err)
	}

	questions := make(map[string]wireQuestion, len(asked.Questions))
	for id, q := range asked.Questions {
		questions[id] = wireQuestion{
			Type:         string(q.Type),
			Instructions: q.Instructions,
			Criteria:     normalizeCriteria(q),
		}
	}
	payload, err := json.Marshal(wireRequest{
		Model:     c.model,
		State:     state,
		Questions: questions,
	})
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: encode questions: %w", ProviderName, err))
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(payload))
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: build request: %w", ProviderName, err))
	}
	if c.apiKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	httpRequest.Header.Set("Content-Type", "application/json")

	httpResponse, err := c.client.Do(httpRequest)
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: classify: %w: %w", ProviderName, decisionmodel.ErrUnavailable, err))
	}
	defer httpResponse.Body.Close()

	if httpResponse.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(httpResponse.Body, errorBodyLimit))
		return decisionmodel.Result{}, stack.Wrap(&StatusError{
			StatusCode: httpResponse.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		})
	}

	var decoded wireResponse
	if err := json.NewDecoder(httpResponse.Body).Decode(&decoded); err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: decode answers: %w", ProviderName, err))
	}

	answers := make(map[string]decisionmodel.Answer, len(asked.Questions))
	for id := range asked.Questions {
		got, answered := decoded.Answers[id]
		if !answered {
			return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: %q was not answered", ProviderName, id))
		}
		answers[id] = decisionmodel.Answer{
			Type:          decisionmodel.QuestionType(got.Type),
			Chosen:        got.Chosen,
			Yes:           got.Yes,
			Level:         got.Level,
			Legend:        got.Legend,
			Probabilities: got.Probabilities,
			Confidence:    got.Confidence,
		}
	}

	model := decoded.Model
	if model == "" {
		model = c.model
	}
	return decisionmodel.Result{
		Model:   model,
		Answers: answers,
		Usage: decisionmodel.Usage{
			InputTokens:  decoded.Usage.InputTokens,
			OutputTokens: decoded.Usage.OutputTokens,
		},
	}, nil
}
