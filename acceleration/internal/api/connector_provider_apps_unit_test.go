package api

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// ProviderAppsURLSuite tests providerAppsURL with valid and invalid ROUTER_PUBLIC_URL values.
type ProviderAppsURLSuite struct {
	suite.Suite
}

func TestProviderAppsURLSuite(t *testing.T) {
	suite.Run(t, new(ProviderAppsURLSuite))
}

func (s *ProviderAppsURLSuite) TestPathOnlyHTTPSURLIsRejected() {
	s.False(providerAppsURL("https:///foo"))
}

func (s *ProviderAppsURLSuite) TestPortOnlyHTTPSURLIsRejected() {
	s.False(providerAppsURL("https://:8080"))
}

func (s *ProviderAppsURLSuite) TestSchemeOnlyHTTPSURLIsRejected() {
	s.False(providerAppsURL("https://"))
}

func (s *ProviderAppsURLSuite) TestHTTPURLIsRejected() {
	s.False(providerAppsURL("http://example.com"))
}

func (s *ProviderAppsURLSuite) TestMalformedHTTPSURLIsRejected() {
	s.False(providerAppsURL("https://bad host"))
}

const uppercaseHTTPSPublicURL = "HTTPS://example.com"

func (s *ProviderAppsURLSuite) TestUppercaseSchemeHTTPSURLIsRejected() {
	s.False(providerAppsURL(uppercaseHTTPSPublicURL))
	s.False(providerAppsURL("Https://example.com"))
}

func (s *ProviderAppsURLSuite) TestEmptyURLIsRejected() {
	s.False(providerAppsURL(""))
}

func (s *ProviderAppsURLSuite) TestHTTPSHostIsAccepted() {
	s.True(providerAppsURL("https://example.com"))
}

func (s *ProviderAppsURLSuite) TestHTTPSHostWithPortIsAccepted() {
	s.True(providerAppsURL("https://example.com:8443"))
}

func (s *ProviderAppsURLSuite) TestHTTPSHostWithPathPrefixIsAccepted() {
	s.True(providerAppsURL("https://example.com/prefix"))
}

func (s *ProviderAppsURLSuite) TestHTTPSIPv6HostWithPortIsAccepted() {
	s.True(providerAppsURL("https://[2606:4700:4700::1111]:8443"))
}

func (s *ProviderAppsURLSuite) TestLoopbackAndMetadataHTTPSURLsAreRejected() {
	s.False(providerAppsURL("https://[::1]:8443"))
	s.False(providerAppsURL("https://127.0.0.1:8080"))
	s.False(providerAppsURL("https://169.254.169.254"))
}

// ProviderAppManifestFailureSuite tests providerAppManifestFailure without requiring Postgres.
type ProviderAppManifestFailureSuite struct {
	suite.Suite
}

func TestProviderAppManifestFailureSuite(t *testing.T) {
	suite.Run(t, new(ProviderAppManifestFailureSuite))
}

func (s *ProviderAppManifestFailureSuite) TestProviderAppManifestFailureMapsNameAndIPRangeCount() {
	wantName := invalidRequest("name must have 1 to 35 characters")
	wantIPCount := invalidRequest("allowed_ip_address_ranges must have 10 items or fewer")
	s.Equal(wantName, providerAppManifestFailure(slackapps.ErrInvalidName))
	s.Equal(wantName, providerAppManifestFailure(fmt.Errorf("wrap: %w", slackapps.ErrInvalidName)))
	s.Equal(wantIPCount, providerAppManifestFailure(slackapps.ErrTooManyIPRanges))
	s.Equal(wantIPCount, providerAppManifestFailure(fmt.Errorf("wrap: %w", slackapps.ErrTooManyIPRanges)))
}

func (s *ProviderAppManifestFailureSuite) TestProviderAppManifestFailureMapsAndBoundsInvalidIPRange() {
	long := strings.Repeat("x", quote.Limit+50)
	s.Equal(invalidRequest(`the value "router.example" in allowed_ip_address_ranges is not an IP address or a CIDR range`),
		providerAppManifestFailure(fmt.Errorf("wrap: %w", &slackapps.InvalidIPRangeError{Value: "router.example"})))
	s.Equal(invalidRequest(fmt.Sprintf("the value %q in allowed_ip_address_ranges is not an IP address or a CIDR range", long[:quote.Limit])),
		providerAppManifestFailure(&slackapps.InvalidIPRangeError{Value: long}))
}

func (s *ProviderAppManifestFailureSuite) TestProviderAppManifestFailureMapsAndBoundsTooManyEvents() {
	longID := strings.Repeat("c", quote.Limit+50)
	s.Equal(invalidRequest(`the connector with ID "custom_bot" subscribes to 101 events, more than Slack's limit of 100: set 100 or fewer in channel.subscriptions`),
		providerAppManifestFailure(fmt.Errorf("wrap: %w", &slackapps.TooManyEventsError{ConnectorID: "custom_bot", Count: 101, Limit: 100})))
	s.Equal(invalidRequest(fmt.Sprintf("the connector with ID %q subscribes to 101 events, more than Slack's limit of 100: set 100 or fewer in channel.subscriptions", longID[:quote.Limit])),
		providerAppManifestFailure(&slackapps.TooManyEventsError{ConnectorID: longID, Count: 101, Limit: 100}))
}

func (s *ProviderAppManifestFailureSuite) TestProviderAppManifestFailureHidesURLAndUnknownErrors() {
	want := invalidRequest(providerAppsUnavailableMessage)
	s.Equal(want, providerAppManifestFailure(slackapps.ErrInvalidURL))
	s.Equal(want, providerAppManifestFailure(fmt.Errorf("wrap: %w", slackapps.ErrInvalidURL)))
	raw := errors.New(`slackapps: "https://user:secret@internal.corp:8443/bad%zz?k=v" is not an https URL`)
	got := providerAppManifestFailure(raw)
	s.Equal(want, got)
	for _, secret := range []string{"user", "secret", "internal.corp", "8443", "bad%zz", "k=v", "slackapps", "https://"} {
		s.NotContains(got.Error(), secret)
	}
}

func (s *ProviderAppManifestFailureSuite) TestWhyNotManagedQuotesAndBoundsConnectorID() {
	longID := strings.Repeat("m", quote.Limit+50)
	wantID := longID[:quote.Limit]

	notSlack := core.Manifest{ID: longID, Endpoints: map[string]string{"authorize": "https://example.com/oauth"}}
	s.Equal(invalidRequest(fmt.Sprintf("the connector with ID %q does not authorize at Slack", wantID)), whyNotManaged(notSlack))

	noManaged := core.Manifest{
		ID:        longID,
		Endpoints: map[string]string{"authorize": "https://slack.com/oauth/v2/authorize"},
		Client:    core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientOperator}},
	}
	s.Equal(invalidRequest(fmt.Sprintf(`the client.registration of the connector with ID %q does not contain "managed"`, wantID)), whyNotManaged(noManaged))

	wrongSecret := core.Manifest{
		ID:        longID,
		Endpoints: map[string]string{"authorize": "https://slack.com/oauth/v2/authorize"},
		Client:    core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientManaged}},
		Channel:   &core.ChannelRule{Verifier: core.VerifierRule{Secret: core.SecretOperator}},
	}
	s.Equal(invalidRequest(fmt.Sprintf(`the channel.verifier.secret of the connector with ID %q is "operator": it must be "provider_app"`, wantID)), whyNotManaged(wrongSecret))
}
