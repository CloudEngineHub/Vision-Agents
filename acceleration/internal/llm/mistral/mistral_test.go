package mistral

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

func TestRequiresAPIKey(t *testing.T) {
	t.Setenv("MISTRAL_API_KEY", "")

	_, err := New(Options{})
	require.ErrorContains(t, err, "MISTRAL_API_KEY")
}

func TestUsesOverrideKeyAndBaseURL(t *testing.T) {
	t.Setenv("MISTRAL_API_KEY", "")

	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"bonjour\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := New(Options{
		APIKey:  "eu-mistral-key",
		BaseURL: server.URL + "/v1",
		Model:   "mistral-large-latest",
	})
	require.NoError(t, err)
	defer provider.Close()

	stream, err := provider.Create(t.Context(), llm.ResponseParams{
		Input: []llm.Message{{Role: llm.User, Content: "hello"}},
	})
	require.NoError(t, err)
	response, err := llm.Collect(stream)
	require.NoError(t, err)
	require.Equal(t, "bonjour", response.OutputText)
	require.Equal(t, "Bearer eu-mistral-key", gotAuth)
}

// askWithEffort sends one request naming effort to a model behind a fake Mistral, and returns
// the reasoning_effort the request carried, absent when it carried none.
func askWithEffort(t *testing.T, model, effort string) (string, error) {
	t.Helper()
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var request map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(body, &request))
		sent = absent
		if raw, ok := request["reasoning_effort"]; ok {
			require.NoError(t, json.Unmarshal(raw, &sent))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"391\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	provider, err := New(Options{APIKey: "key", BaseURL: server.URL + "/v1", Model: model})
	require.NoError(t, err)
	defer provider.Close()

	stream, err := provider.Create(t.Context(), llm.ResponseParams{
		Input:     []llm.Message{{Role: llm.User, Content: "hello"}},
		Reasoning: llm.ReasoningParams{Effort: effort},
	})
	if err != nil {
		return "", err
	}
	_, err = llm.Collect(stream)
	return sent, err
}

// absent is what askWithEffort reports when the request carries no reasoning_effort.
const absent = "<absent>"

func TestMistral5FlashThinksAtLowUnlessAskedOtherwise(t *testing.T) {
	sent, err := askWithEffort(t, "mistral-5-flash", "")
	require.NoError(t, err)
	require.Equal(t, "low", sent)

	sent, err = askWithEffort(t, "mistral-5-flash", "low")
	require.NoError(t, err)
	require.Equal(t, "low", sent, "its default can be asked for by name")

	sent, err = askWithEffort(t, "mistral-5-flash", "max")
	require.NoError(t, err)
	require.Equal(t, "max", sent)
}

func TestMistral5FlashRefusesAnEffortMistralAnswersWith400(t *testing.T) {
	for _, effort := range []string{"none", "minimal", "medium", "xhigh"} {
		_, err := askWithEffort(t, "mistral-5-flash", effort)
		require.ErrorContains(t, err, "reasoning_effort", effort)
	}
}

func TestTheAliasOfMistral5FlashTakesTheSameEfforts(t *testing.T) {
	sent, err := askWithEffort(t, "mistral-5-0-flash", "high")
	require.NoError(t, err)
	require.Equal(t, "high", sent)
}

func TestMistral5NanoThinksAtLowUnlessAskedOtherwise(t *testing.T) {
	for _, model := range []string{"mistral-5-nano", "mistral-5-0-nano"} {
		sent, err := askWithEffort(t, model, "")
		require.NoError(t, err)
		require.Equal(t, "low", sent, model)

		sent, err = askWithEffort(t, model, "max")
		require.NoError(t, err)
		require.Equal(t, "max", sent, model)
	}
}

func TestMistral5NanoRefusesAnEffortMistralAnswersWith400(t *testing.T) {
	for _, effort := range []string{"none", "minimal", "medium", "xhigh"} {
		_, err := askWithEffort(t, "mistral-5-nano", effort)
		require.ErrorContains(t, err, "reasoning_effort", effort)
	}
}

func TestMistralLargeThinksAtItsOwnDefaultOfHigh(t *testing.T) {
	sent, err := askWithEffort(t, "mistral-large-latest", "")
	require.NoError(t, err)
	require.Equal(t, "high", sent)

	for _, effort := range []string{"low", "medium", "high"} {
		sent, err = askWithEffort(t, "mistral-large-latest", effort)
		require.NoError(t, err)
		require.Equal(t, effort, sent)
	}

	_, err = askWithEffort(t, "mistral-large-latest", "max")
	require.ErrorContains(t, err, "reasoning_effort")
}

func TestAModelThatDeclaresNoEffortsIsSentNone(t *testing.T) {
	sent, err := askWithEffort(t, "mistral-small-latest", "")
	require.NoError(t, err)
	require.Equal(t, absent, sent, "no reasoning_effort at all, not an empty one")
}
