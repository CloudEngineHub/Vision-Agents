package store

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

func TestConnectorOAuthClientValidate(t *testing.T) {
	valid := func() ConnectorOAuthClient {
		return ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: core.ClientManaged,
			ClientID: "created", SecretSealed: []byte("sealed"), KEKVersion: 1, ProviderAppID: "A012ABCD0A0",
			SigningSecretSealed: []byte("signing"), SigningKEKVersion: 2}
	}
	require.NoError(t, (&ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: "github", Registration: core.ClientCustomer,
		ClientID: "id"}).Validate(), "a public client has no secret")
	require.NoError(t, (&ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: "acme_chat", Registration: core.ClientOperator,
		ProviderAppID: "A012ABCD0A0", SigningSecretSealed: []byte("signing"), SigningKEKVersion: 1}).Validate(),
		"a provider app with a signing secret alone needs no client id")
	require.NoError(t, (&ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: "acme_line", Registration: core.ClientCustomer,
		ProviderAppID: "line-1"}).Validate(), "a provider app alone needs no client id and no signing secret yet")
	withEventsID := valid()
	withEventsID.EventsID = rand.Text()
	require.NoError(t, withEventsID.Validate(), "an events id is what crypto/rand.Text returns")

	cases := []struct {
		field  string
		broken func(*ConnectorOAuthClient)
	}{
		{"customer_id", func(c *ConnectorOAuthClient) { c.CustomerID = "" }},
		{"connector_id", func(c *ConnectorOAuthClient) { c.ConnectorID = "" }},
		{"registration", func(c *ConnectorOAuthClient) { c.Registration = core.ClientDCR }},
		{"client_id", func(c *ConnectorOAuthClient) {
			c.Registration, c.ClientID, c.ProviderAppID, c.SigningSecretSealed, c.SigningKEKVersion = core.ClientCustomer, "", "", nil, 0
		}},
		{"kek_version", func(c *ConnectorOAuthClient) { c.KEKVersion = 0 }},
		{"kek_version", func(c *ConnectorOAuthClient) { c.SecretSealed = nil }},
		{"provider_app_id", func(c *ConnectorOAuthClient) { c.ProviderAppID = "" }},
		{"signing_kek_version", func(c *ConnectorOAuthClient) { c.SigningKEKVersion = 0 }},
		{"provider_app_id", func(c *ConnectorOAuthClient) { c.Registration, c.ProviderAppID = core.ClientCustomer, "" }},
		{"events_id", func(c *ConnectorOAuthClient) {
			c.Registration, c.ProviderAppID, c.SigningSecretSealed, c.SigningKEKVersion = core.ClientCustomer, "", nil, 0
			c.EventsID = rand.Text()
		}},
	}
	// RFC 3986: each is more than one path segment, escaped, or a dot segment.
	for _, id := range []string{"A0/../B0", "A0 B0", "A0%2FB0", ".", "..", "A0?x=1"} {
		cases = append(cases, struct {
			field  string
			broken func(*ConnectorOAuthClient)
		}{"provider_app_id", func(c *ConnectorOAuthClient) { c.ProviderAppID = id }})
	}
	// Too short, too long, lower case, a digit base32 leaves out, and a second path segment.
	for _, id := range []string{"ABCDEFGHIJKLMNOPQRSTUVWXY", "ABCDEFGHIJKLMNOPQRSTUVWXYZ2", "abcdefghijklmnopqrstuvwxyz",
		"ABCDEFGHIJKLMNOPQRSTUVWXY1", "ABCDEFGHIJKLM/NOPQRSTUVWXY"} {
		cases = append(cases, struct {
			field  string
			broken func(*ConnectorOAuthClient)
		}{"events_id", func(c *ConnectorOAuthClient) { c.EventsID = id }})
	}
	for i, tc := range cases {
		client := valid()
		tc.broken(&client)
		var invalid *ValidationError
		require.True(t, errors.As(client.Validate(), &invalid), "case %d: %s", i, tc.field)
		require.Equal(t, tc.field, invalid.Field, "case %d", i)
	}
}

func TestConnectorOAuthClientValidateAcceptsProviderAppIDAtMaxLength(t *testing.T) {
	client := &ConnectorOAuthClient{
		CustomerID:    "acme-app",
		ConnectorID:   "acme_chat",
		Registration:  core.ClientManaged,
		ClientID:      "created",
		ProviderAppID: strings.Repeat("A", 2048),
	}
	require.NoError(t, client.Validate())
}

func TestConnectorOAuthClientValidateRejectsProviderAppIDOverMaxLength(t *testing.T) {
	client := &ConnectorOAuthClient{
		CustomerID:    "acme-app",
		ConnectorID:   "acme_chat",
		Registration:  core.ClientManaged,
		ClientID:      "created",
		ProviderAppID: strings.Repeat("A", 2049),
	}
	var invalid *ValidationError
	require.ErrorAs(t, client.Validate(), &invalid)
	require.Equal(t, "provider_app_id", invalid.Field)
	require.Equal(t, "is longer than 2048 characters", invalid.Reason)
}

func TestConnectorOAuthClientValidateChecksProviderAppIDLengthBeforePattern(t *testing.T) {
	client := &ConnectorOAuthClient{
		CustomerID:    "acme-app",
		ConnectorID:   "acme_chat",
		Registration:  core.ClientManaged,
		ClientID:      "created",
		ProviderAppID: strings.Repeat("?", 2049),
	}
	var invalid *ValidationError
	require.ErrorAs(t, client.Validate(), &invalid)
	require.Equal(t, "provider_app_id", invalid.Field)
	require.Equal(t, "is longer than 2048 characters", invalid.Reason)
}

func TestConnectorOAuthClientValidateRejectsMultibyteProviderAppIDWithinRuneLimit(t *testing.T) {
	id := strings.Repeat("é", 1500)
	require.LessOrEqual(t, len([]rune(id)), maxProviderAppIDLength)
	require.Greater(t, len(id), maxProviderAppIDLength)
	client := &ConnectorOAuthClient{
		CustomerID:    "acme-app",
		ConnectorID:   "acme_chat",
		Registration:  core.ClientManaged,
		ClientID:      "created",
		ProviderAppID: id,
	}
	var invalid *ValidationError
	require.ErrorAs(t, client.Validate(), &invalid)
	require.Equal(t, "provider_app_id", invalid.Field)
	require.Equal(t, "is not unreserved characters (RFC 3986 section 2.3) or is a dot segment", invalid.Reason)
}

func TestIsEventsIDTakesOnlyTheEventsAlphabet(t *testing.T) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	for c := 0x00; c <= 0xff; c++ {
		want := c < 0x80 && strings.Contains(alphabet, string(rune(c)))
		for _, at := range []int{0, 13, 25} {
			id := []byte(strings.Repeat("A", 26))
			id[at] = byte(c)
			require.Equal(t, want, IsEventsID(string(id)), "byte %#x at %d", c, at)
		}
	}
	require.False(t, IsEventsID(strings.Repeat("A", 25)+"é"))
	require.False(t, IsEventsID(strings.Repeat("A", 25)+"\n"))
	require.True(t, IsEventsID(alphabet[:26]))
	require.True(t, IsEventsID(alphabet[6:]))
	require.False(t, IsEventsID(strings.Repeat("A", 25)))
	require.False(t, IsEventsID(strings.Repeat("A", 27)))
	require.False(t, IsEventsID(""))
}
