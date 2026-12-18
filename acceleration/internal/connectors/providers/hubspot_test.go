package providers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// A new consent of hubspot takes only the app's own client, and no environment variable names
// Stream's, so no app can sign its users in through a deployment's shared HubSpot app.
func TestHubSpotTakesOnlyTheAppsOwnClient(t *testing.T) {
	manifest := builtInManifest(t, "hubspot")

	require.Equal(t, []core.ClientRegistrationMethod{core.ClientCustomer}, manifest.Client.Registration)
	require.Empty(t, manifest.Client.Env)
}
