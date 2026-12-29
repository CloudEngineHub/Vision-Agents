package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestVertexLocation(t *testing.T) {
	loc, ok := vertexLocation("https://europe-west4-aiplatform.googleapis.com")
	require.True(t, ok)
	require.Equal(t, "europe-west4", loc)

	loc, ok = vertexLocation("https://aiplatform.eu.rep.googleapis.com")
	require.True(t, ok)
	require.Equal(t, "eu", loc)

	_, ok = vertexLocation("https://generativelanguage.googleapis.com/v1beta/openai/")
	require.False(t, ok)

	_, ok = vertexLocation("http://127.0.0.1:8080/v1")
	require.False(t, ok)
}

func TestVertexRequiresProjectID(t *testing.T) {
	t.Setenv("VERTEX_PROJECT_ID", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GOOGLE_API_KEY", "")

	_, err := New(Options{
		Model:       "gemini-3.8-flash",
		BaseURL:     "https://europe-west4-aiplatform.googleapis.com",
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"}),
	})
	require.ErrorContains(t, err, "VERTEX_PROJECT_ID")
}

func TestVertexRejectsCustomerKey(t *testing.T) {
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")

	_, err := New(Options{
		Model:       "gemini-3.8-flash",
		BaseURL:     "https://europe-west4-aiplatform.googleapis.com",
		APIKey:      "customer-key",
		CustomerKey: true,
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"}),
	})
	require.ErrorContains(t, err, "customer API keys are not supported on Vertex AI")
}

func TestVertexBuildsWithoutGoogleAPIKey(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")

	provider, err := New(Options{
		Model:       "gemini-3.8-flash",
		BaseURL:     "https://europe-west4-aiplatform.googleapis.com",
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"}),
	})
	require.NoError(t, err)
	require.Equal(t, "gemini-3.8-flash", provider.Model(), "StatsModel stays unprefixed for pricing and health")
}

func TestVertexResolvesADCLazily(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("VERTEX_PROJECT_ID", "stream-eu-test")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/nonexistent/adc-file.json")

	provider, err := New(Options{
		Model:   "gemini-3.8-flash",
		BaseURL: "https://europe-west4-aiplatform.googleapis.com",
	})
	require.NoError(t, err, "New must not block on or fail during ADC discovery")
	require.NoError(t, provider.Close())

	_, err = (&lazyVertexTokenSource{}).Token()
	require.ErrorContains(t, err, "gemini: vertex credentials:")
}
