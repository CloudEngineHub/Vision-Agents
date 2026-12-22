package api

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// MissingOAuthClientSuite covers missingOAuthClient, the answer to a consent that finds no
// OAuth client to start with.
type MissingOAuthClientSuite struct {
	suite.Suite
}

func TestMissingOAuthClientSuite(t *testing.T) {
	suite.Run(t, new(MissingOAuthClientSuite))
}

// A slack consent with no client tells the app to put its own Slack app with its signing
// secret, since that app's events reach the router only on the app's own route.
func (s *MissingOAuthClientSuite) TestASlackConsentWithoutAClientAsksForTheAppsSigningSecret() {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	resolved, err := manifest.Resolve(oauth2code.Name, nil, nil)
	s.Require().NoError(err)

	failure, ok := missingOAuthClient(`the connector with ID "slack" has no OAuth client`, resolved, "slack",
		"https://router.example/callback", false)

	s.Require().True(ok)
	s.Equal(`the connector with ID "slack" has no OAuth client: set your own OAuth client with `+
		"PUT /v1/agents/connectors/slack/oauth-client (client_id, client_secret, provider_app_id, signing_secret), "+
		`and add the redirect URI "https://router.example/callback" to the client`, failure.Message)
}

func (s *MissingOAuthClientSuite) TestPublicURLHelpersKeepLocalHTTPAndRejectUnsafeShapes() {
	invalid := []string{
		"", "/", "HTTPS://router.example", "https://:8080",
		"https://user:pass@router.example", "https://router.example?a=1",
		"https://router.example#frag", `https://evil.com\@router.example`,
		"https://router.example/\x80", "https://router.example:0", "https://router.example:65536",
		"https://router.example:0443", "https://[fe80::1%25en0]", "https://router.example/a/../b",
	}
	registry := core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: nil}}

	for _, valid := range []string{"http://localhost:8080", "http://127.0.0.1:54321", "https://router.example/prefix/"} {
		base := strings.TrimRight(valid, "/")
		s.Equal(base+ConnectorCallbackPath, connectorCallbackURL(valid), valid)
		s.Equal(base+providerAppEventsPath+"slack_bot/", providerAppEventsURLPrefix(valid, "slack_bot"), valid)
		s.NotNil(ConnectorConsents(&store.Store{}, registry, &auth.Sealer{}, nil, valid), valid)
	}
	s.Equal("https://router.example/prefix"+ConnectorClientMetadataPath, ConnectorClientMetadataURL("https://router.example/prefix/"))
	s.Equal("https://localhost:8443"+ConnectorClientMetadataPath, ConnectorClientMetadataURL("https://localhost:8443"))
	s.Empty(ConnectorClientMetadataURL("http://localhost:8080"))
	s.True((&Server{publicURL: "https://localhost:8443"}).attemptCookie("id", "val", time.Now().Add(time.Minute)).Secure)
	s.False((&Server{publicURL: "http://localhost:8080"}).attemptCookie("id", "val", time.Now().Add(time.Minute)).Secure)

	handoffRec := httptest.NewRecorder()
	handoffReq := httptest.NewRequest(http.MethodPost, "/", nil)
	handoffReq.Header.Set("Origin", "http://localhost:8080")
	(&Server{store: &store.Store{}, connectorSecrets: &auth.Sealer{}, publicURL: "http://localhost:8080"}).handOffConnectorLaunch(handoffRec, handoffReq)
	s.Equal(http.StatusBadRequest, handoffRec.Code)
	s.Contains(handoffRec.Body.String(), "the body must have a handoff_token")

	raw, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	def := store.ConnectorDefinition{ID: "slack_bot", Manifest: manifest}
	s.Equal("http://localhost:8080"+providerAppEventsPath+"slack_bot/", toConnector(def, "http://localhost:8080", nil).ProviderApp.EventsURLPrefix)

	for _, bad := range invalid {
		s.Empty(connectorCallbackURL(bad), bad)
		s.Empty(providerAppEventsURLPrefix(bad, "slack_bot"), bad)
		s.Empty(toConnector(def, bad, nil).ProviderApp.EventsURLPrefix, bad)
		s.Empty(ConnectorClientMetadataURL(bad), bad)
		s.False((&Server{publicURL: bad}).attemptCookie("id", "val", time.Now().Add(time.Minute)).Secure, bad)
		s.Nil(ConnectorConsents(&store.Store{}, registry, &auth.Sealer{}, nil, bad), bad)

		_, beginErr := (consents{publicURL: bad}).begin(s.T().Context(), store.ConnectorConnection{}, nil, "", "", confirmation{})
		s.Require().Error(beginErr, bad)
		s.Contains(beginErr.Error(), "this deployment cannot start consents", bad)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		// We send the matching Origin header so only ValidBaseURL rejects query or uppercase-scheme public URLs.
		req.Header.Set("Origin", "https://router.example")
		(&Server{store: &store.Store{}, connectorSecrets: &auth.Sealer{}, publicURL: bad}).handOffConnectorLaunch(rec, req)
		s.Equal(http.StatusForbidden, rec.Code, bad)

		noOriginRec := httptest.NewRecorder()
		noOriginReq := httptest.NewRequest(http.MethodPost, "/", nil)
		(&Server{store: &store.Store{}, connectorSecrets: &auth.Sealer{}, publicURL: bad}).handOffConnectorLaunch(noOriginRec, noOriginReq)
		s.Equal(http.StatusForbidden, noOriginRec.Code, bad)
	}
}

func (s *MissingOAuthClientSuite) TestParseOriginKeepsReturnURLQueriesAndRejectsUnsafeShapes() {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: "https://app.example/connectors/done?tab=tools&from=chat", want: "https://app.example"},
		{raw: `https://app.example/done?q=a\b`, want: "https://app.example"},
		{raw: "https://app.example:0/done", want: "https://app.example:0"},
		{raw: "https://app.example:65536/done", want: "https://app.example:65536"},
		{raw: "https://[fe80::1%25en0]/done", want: "https://[fe80::1%en0]"},
		{raw: "http://localhost:3000", want: "http://localhost:3000"},
	} {
		s.Require().NoError(returnurl.Check(tc.raw), tc.raw)
		origin, err := parseOrigin(tc.raw)
		s.Require().NoError(err, tc.raw)
		s.Equal(tc.want, origin, tc.raw)
	}

	for _, bad := range []string{
		"https://:8080", "https://", "https://user@example.com", "https:example.com", "ftp://example.com",
	} {
		_, err := parseOrigin(bad)
		s.Error(err, bad)
	}
}
