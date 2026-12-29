package anthropic

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

func TestVertexLocation(t *testing.T) {
	loc, ok := vertexLocation("https://europe-west4-aiplatform.googleapis.com")
	require.True(t, ok)
	require.Equal(t, "europe-west4", loc)

	loc, ok = vertexLocation("https://aiplatform.eu.rep.googleapis.com")
	require.True(t, ok)
	require.Equal(t, "eu", loc)

	_, ok = vertexLocation("https://api.anthropic.com/")
	require.False(t, ok)

	_, ok = vertexLocation("http://127.0.0.1:8080")
	require.False(t, ok)
}

func TestVertexRequiresProjectID(t *testing.T) {
	t.Setenv("VERTEX_PROJECT_ID", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	_, err := New(Options{
		Model:             "claude-sonnet-5-5",
		BaseURL:           "https://europe-west4-aiplatform.googleapis.com",
		VertexCredentials: &google.Credentials{ProjectID: "unused", TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake"})},
	})
	require.ErrorContains(t, err, "VERTEX_PROJECT_ID")
}

func TestVertexRejectsCustomerKey(t *testing.T) {
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")

	_, err := New(Options{
		Model:             "claude-sonnet-5-5",
		BaseURL:           "https://europe-west4-aiplatform.googleapis.com",
		APIKey:            "sk-ant-customer",
		CustomerKey:       true,
		VertexCredentials: &google.Credentials{ProjectID: "stream-eu-test", TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake"})},
	})
	require.ErrorContains(t, err, "customer API keys are not supported on Vertex AI")
}

func TestVertexBuildsWithoutAnthropicAPIKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_OPENAI_COMPAT", "true")
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")

	provider, err := New(Options{
		Model:             "claude-sonnet-5-5",
		BaseURL:           "https://europe-west4-aiplatform.googleapis.com",
		VertexCredentials: &google.Credentials{ProjectID: "stream-eu-test", TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake"})},
	})
	require.NoError(t, err)
	_, ok := provider.(*LLM)
	require.True(t, ok, "Vertex AI uses the native Messages API even if ANTHROPIC_OPENAI_COMPAT is set")
}

func TestVertexResolvesADCLazily(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/nonexistent/adc-file.json")

	provider, err := New(Options{
		Model:   "claude-sonnet-5-5",
		BaseURL: "https://europe-west4-aiplatform.googleapis.com",
	})
	require.NoError(t, err, "New must not block on or fail during ADC discovery")
	require.NoError(t, provider.Close())

	_, err = (&lazyVertexTokenSource{}).Token()
	require.ErrorContains(t, err, "anthropic: vertex credentials:")
}
