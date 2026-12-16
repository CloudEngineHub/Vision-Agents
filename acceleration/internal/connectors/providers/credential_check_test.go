package providers_test

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// Each bearer connector whose sources send nothing with the token (the channels) or list tools
// without checking it (Instacart) names the read a validate checks it with, resolved for a
// connection's inputs to the URL its vendor page gives (the file's comments).
func TestTheBearerConnectorsNameTheReadThatChecksTheirToken(t *testing.T) {
	for _, check := range []struct {
		id, input, value, want string
	}{
		{"whatsapp", "phone_number_id", "200000000000001", "https://graph.facebook.com/v25.0/200000000000001/whatsapp_business_profile"},
		{"telnyx", "phone_number", "+17735550002", "https://api.telnyx.com/v2/messaging_profiles"},
		{"linq", "phone_number", "+12025550100", "https://api.linqapp.com/api/partner/v3/phone_numbers"},
		{"instacart", "", "", "https://connect.instacart.com/idp/v1/retailers?postal_code=94107&country_code=US"},
	} {
		raw, err := fs.ReadFile(providers.FS, check.id+".yaml")
		require.NoError(t, err)
		manifest, err := core.ParseManifest(raw)
		require.NoError(t, err)

		var inputs map[string]string
		if check.input != "" {
			inputs = map[string]string{check.input: check.value}
		}
		resolved, err := manifest.Resolve("bearer", inputs, nil)

		require.NoError(t, err, check.id)
		require.Equal(t, check.want, resolved.Endpoints[core.CredentialCheck], check.id)
	}
}
