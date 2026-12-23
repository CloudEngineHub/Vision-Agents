package api

import (
	"net/http"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// TestTheTwilioCallHookIsDeclared is the handwritten call webhook: public, named in the spec
// with every answer it gives, and in the committed document.
func TestTheTwilioCallHookIsDeclared(t *testing.T) {
	item := (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Paths[twilioCallHookPath]
	require.NotNil(t, item)
	require.NotNil(t, item.Post)
	require.Equal(t, "receiveTwilioCall", item.Post.OperationID)
	require.Equal(t, http.MethodPost, item.Post.Method)
	require.NotNil(t, item.Post.Security)
	require.Empty(t, item.Post.Security)
	for _, code := range []string{"200", "400", "401", "413"} {
		require.Contains(t, item.Post.Responses, code)
	}
	require.NotContains(t, item.Post.Responses, "404")
	require.Contains(t, item.Post.Responses["200"].Content, "application/xml")

	committed, err := os.ReadFile("../../api/openapi.yaml")
	require.NoError(t, err)
	require.Contains(t, string(committed), "/v1/phone/hooks/twilio:")
}
