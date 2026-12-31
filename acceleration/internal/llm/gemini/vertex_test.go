package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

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

func TestAModelRoutedAsVertexIsReportedAsVertex(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("VERTEX_PROJECT_ID", "stream-us-test")

	provider, err := New(Options{
		Provider:    vertex.ProviderName,
		Model:       "gemini-3.8-flash",
		BaseURL:     "https://aiplatform.us.rep.googleapis.com",
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fake-token"}),
	})

	require.NoError(t, err)
	require.Equal(t, "vertex", provider.Provider(), "its work is priced as Google Cloud's")
}
