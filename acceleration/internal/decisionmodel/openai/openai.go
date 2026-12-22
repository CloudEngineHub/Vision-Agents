// Package openai asks OpenAI's Decisions API for typed judgements.
//
// OpenAI's Decisions API (POST /v1/decisions) answers the same three question shapes as
// System One, but uses its own wire format: the state is `input`, questions and answers are
// arrays carrying `name`, a noul is `predicate` with `probability`, choices are an array of
// `{value, description}` objects, and score levels are an array of `{label, description}`
// objects. So this package implements decisionmodel.Provider directly and keeps the
// translation contained here.
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is how this is named in stats and configuration, matching OpenAI's other
// providers here.
const ProviderName = "openai"

const (
	apiKeyEnvVar  = "OPENAI_API_KEY"
	baseURLEnvVar = "OPENAI_BASE_URL"
	defaultURL    = "https://api.openai.com"
	path          = "/v1/decisions"
	// DefaultModel is OpenAI's Decisions API model.
	DefaultModel = "gpt-6-luna"
)

// defaultTimeout bounds one request, as systemone and gemini do: on the live path a
// judgement that has not arrived is worth less than the pause it costs.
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

// Options configures a Client. APIKey falls back to OPENAI_API_KEY.
type Options struct {
	APIKey string
	// Model is which model answers. Empty means DefaultModel.
	Model string
	// BaseURL replaces the API host, which is what a test or a proxy needs. Empty reads
	// OPENAI_BASE_URL, then OpenAI's own host.
	BaseURL string
	// Timeout bounds one request. Zero means defaultTimeout.
	Timeout time.Duration
	// HTTPClient replaces the one built from Timeout.
	HTTPClient *http.Client
}

// Client asks OpenAI's Decisions API for judgements. It satisfies decisionmodel.Provider.
type Client struct {
	apiKey string
	model  string
	url    string
	client *http.Client
}

// New validates the options and returns a Client.
func New(options Options) (*Client, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 {
		return nil, stack.Wrap(errors.New(ProviderName + ": " + apiKeyEnvVar + " is required"))
	}
	if options.Model == "" {
		options.Model = DefaultModel
	}
	if options.BaseURL == "" {
		options.BaseURL = os.Getenv(baseURLEnvVar)
	}
	if options.BaseURL == "" {
		options.BaseURL = defaultURL
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{Timeout: options.Timeout}
	}

	return &Client{
		apiKey: keys.Peek(),
		model:  options.Model,
		url:    endpointURL(options.BaseURL),
		client: keys.WrapClient(options.HTTPClient, keypool.Bearer),
	}, nil
}

// endpointURL joins base with /v1/decisions without duplicating /v1 when OPENAI_BASE_URL
// already ends in /v1 (as OpenAI SDK callers often configure it).
func endpointURL(base string) string {
	trimmed := strings.TrimSuffix(base, "/")
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/decisions"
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
	Model     string         `json:"model"`
	Input     string         `json:"input"`
	Questions []wireQuestion `json:"questions"`
}

type wireQuestion struct {
	Type         string       `json:"type"`
	Name         string       `json:"name"`
	Instructions string       `json:"instructions"`
	Choices      []wireChoice `json:"choices,omitempty"`
	Levels       []wireLevel  `json:"levels,omitempty"`
}

type wireChoice struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

type wireLevel struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type wireChoiceProb struct {
	Value       any     `json:"value"`
	Label       string  `json:"label"`
	Probability float64 `json:"probability"`
}

type wireAnswer struct {
	Type          string           `json:"type"`
	Name          string           `json:"name"`
	Probability   float64          `json:"probability"`
	Choice        any              `json:"choice"`
	Score         float64          `json:"score"`
	Confidence    float64          `json:"confidence"`
	Probabilities []wireChoiceProb `json:"probabilities"`
}

type wireResponse struct {
	Model   string       `json:"model"`
	Answers []wireAnswer `json:"answers"`
	Usage   struct {
		InputTokens        int64 `json:"input_tokens"`
		OutputTokens       int64 `json:"output_tokens"`
		InputTokensDetails struct {
			CachedTokens     int64 `json:"cached_tokens"`
			CacheWriteTokens int64 `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

func encodeInput(state any) (string, error) {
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

func buildWireQuestion(id string, q decisionmodel.Question) (wireQuestion, error) {
	switch q.Type {
	case decisionmodel.TypeNoul:
		instructions := q.Instructions
		if meanings, ok := q.Criteria.(map[string]string); ok {
			var extras []string
			if meanings["true"] != "" {
				extras = append(extras, "True: "+meanings["true"])
			}
			if meanings["false"] != "" {
				extras = append(extras, "False: "+meanings["false"])
			}
			if len(extras) > 0 {
				instructions = instructions + "\n" + strings.Join(extras, "\n")
			}
		}
		return wireQuestion{
			Type:         "predicate",
			Name:         id,
			Instructions: instructions,
		}, nil

	case decisionmodel.TypeChoice:
		var choices []wireChoice
		switch criteria := q.Criteria.(type) {
		case map[string]*string:
			for _, opt := range slices.Sorted(maps.Keys(criteria)) {
				desc := ""
				if criteria[opt] != nil {
					desc = *criteria[opt]
				}
				choices = append(choices, wireChoice{Value: opt, Description: desc})
			}
		case map[string]string:
			for _, opt := range slices.Sorted(maps.Keys(criteria)) {
				choices = append(choices, wireChoice{Value: opt, Description: criteria[opt]})
			}
		default:
			return wireQuestion{}, fmt.Errorf("%s: choice question %q has invalid criteria", ProviderName, id)
		}
		if len(choices) < 2 {
			return wireQuestion{}, fmt.Errorf("%s: choice question %q must have 2 options or more", ProviderName, id)
		}
		return wireQuestion{
			Type:         "choice",
			Name:         id,
			Instructions: q.Instructions,
			Choices:      choices,
		}, nil

	case decisionmodel.TypeScore:
		rawLevels, ok := q.Criteria.([]string)
		if !ok || len(rawLevels) < 2 {
			return wireQuestion{}, fmt.Errorf("%s: score question %q must have 2 levels or more", ProviderName, id)
		}
		levels := make([]wireLevel, len(rawLevels))
		for i, level := range rawLevels {
			levels[i] = wireLevel{Label: level}
		}
		return wireQuestion{
			Type:         "score",
			Name:         id,
			Instructions: q.Instructions,
			Levels:       levels,
		}, nil

	default:
		return wireQuestion{}, fmt.Errorf("%s: unsupported question type %q", ProviderName, q.Type)
	}
}

func valueString(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case bool:
		return strconv.FormatBool(typed)
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

// Classify puts every question to OpenAI's Decisions API in one request and hands back the
// answers keyed by the caller's IDs.
func (c *Client) Classify(
	ctx context.Context, asked decisionmodel.Request,
) (decisionmodel.Result, error) {
	if err := asked.Validate(); err != nil {
		return decisionmodel.Result{}, stack.Wrap(err)
	}
	if len(asked.Audio) > 0 {
		return decisionmodel.Result{}, stack.Wrap(errors.New(ProviderName + ": audio input is not supported"))
	}
	state, err := encodeInput(asked.State)
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(err)
	}

	ids := slices.Sorted(maps.Keys(asked.Questions))
	questions := make([]wireQuestion, 0, len(ids))
	for _, id := range ids {
		wq, err := buildWireQuestion(id, asked.Questions[id])
		if err != nil {
			return decisionmodel.Result{}, stack.Wrap(err)
		}
		questions = append(questions, wq)
	}

	payload, err := json.Marshal(wireRequest{
		Model:     c.model,
		Input:     state,
		Questions: questions,
	})
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: encode questions: %w", ProviderName, err))
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(payload))
	if err != nil {
		return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: build request: %w", ProviderName, err))
	}
	httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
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

	byName := make(map[string]wireAnswer, len(decoded.Answers))
	for i, answer := range decoded.Answers {
		name := answer.Name
		if name == "" && i < len(ids) {
			name = ids[i]
		}
		if name != "" {
			byName[name] = answer
		}
	}

	model := decoded.Model
	if model == "" {
		model = c.model
	}
	result := decisionmodel.Result{
		Model:   model,
		Answers: make(map[string]decisionmodel.Answer, len(asked.Questions)),
		Usage: decisionmodel.Usage{
			InputTokens:           decoded.Usage.InputTokens,
			CachedInputTokens:     decoded.Usage.InputTokensDetails.CachedTokens,
			CacheWriteInputTokens: decoded.Usage.InputTokensDetails.CacheWriteTokens,
			OutputTokens:          decoded.Usage.OutputTokens,
		},
	}

	for _, id := range ids {
		answer, answered := byName[id]
		if !answered {
			return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: %q was not answered", ProviderName, id))
		}
		switch answer.Type {
		case "refusal":
			return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: %q was refused", ProviderName, id))
		case "predicate":
			result.Answers[id] = decisionmodel.Answer{
				Type: decisionmodel.TypeNoul,
				Yes:  answer.Probability,
			}
		case "choice":
			probs := make(map[string]float64, len(answer.Probabilities))
			for _, p := range answer.Probabilities {
				probs[valueString(p.Value)] = p.Probability
			}
			result.Answers[id] = decisionmodel.Answer{
				Type:          decisionmodel.TypeChoice,
				Chosen:        valueString(answer.Choice),
				Probabilities: probs,
				Confidence:    answer.Confidence,
			}
		case "score":
			probs := make(map[string]float64, len(answer.Probabilities))
			legend := make(map[string]string, len(answer.Probabilities))
			for i, p := range answer.Probabilities {
				key := valueString(p.Value)
				if key == "" {
					key = strconv.Itoa(i)
				}
				probs[key] = p.Probability
				if p.Label != "" {
					legend[key] = p.Label
				}
			}
			result.Answers[id] = decisionmodel.Answer{
				Type:          decisionmodel.TypeScore,
				Level:         answer.Score,
				Legend:        legend,
				Probabilities: probs,
				Confidence:    answer.Confidence,
			}
		default:
			return decisionmodel.Result{}, stack.Wrap(fmt.Errorf("%s: unexpected answer type %q for %q", ProviderName, answer.Type, id))
		}
	}

	return result, nil
}
