package api

import (
	"testing"

	"github.com/stretchr/testify/suite"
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
	s.True(providerAppsURL("https://[::1]:8443"))
}
