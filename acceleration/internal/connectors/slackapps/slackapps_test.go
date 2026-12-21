package slackapps_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// The router's callback and events URLs as a deployment at router.example would have them.
const (
	redirectURL = "https://router.example/v1/agents/connectors/oauth/callback"
	requestURL  = "https://router.example/v1/connectors/events/slack_bot/A0123456789"
)

// SlackAppsSuite runs the client against the fake Slack and builds manifests from the
// built-in Slack connector and core's bot fixture.
type SlackAppsSuite struct {
	suite.Suite
	ctx    context.Context
	slack  *fakeprovider.Server
	client *slackapps.Client
}

func TestSlackAppsSuite(t *testing.T) {
	suite.Run(t, new(SlackAppsSuite))
}

func (s *SlackAppsSuite) SetupTest() {
	s.ctx = context.Background()
	s.slack = fakeprovider.New(s.T())
	client, err := slackapps.New(slackapps.Config{HTTP: s.slack.Client(), BaseURL: s.slack.URL + fakeprovider.PathSlackAPI})
	s.Require().NoError(err)
	s.client = client
}

func (s *SlackAppsSuite) TestARotationGivesATokenThatExpiresInTwelveHoursAndANewRefreshToken() {
	given := s.slack.NewConfigToken()

	rotated, err := s.client.Rotate(s.ctx, given)

	s.Require().NoError(err)
	s.NotEmpty(rotated.Token)
	s.NotEqual(given, rotated.RefreshToken)
	s.WithinDuration(time.Now().Add(12*time.Hour), rotated.ExpiresAt, time.Minute)
}

func (s *SlackAppsSuite) TestASpentRefreshTokenIsRefused() {
	given := s.slack.NewConfigToken()
	_, err := s.client.Rotate(s.ctx, given)
	s.Require().NoError(err)

	_, err = s.client.Rotate(s.ctx, given)

	s.ErrorIs(err, slackapps.ErrInvalidRefreshToken)
	s.Equal(1, s.slack.ConfigTokenRotations())
}

func (s *SlackAppsSuite) TestCreateReturnsTheNewAppsIdAndCredentials() {
	token := s.token()

	created, err := s.client.Create(s.ctx, token, s.manifest(""))

	s.Require().NoError(err)
	apps := s.slack.SlackApps()
	s.Require().Len(apps, 1)
	s.Equal(slackapps.Credentials{
		AppID: apps[0].AppID, ClientID: apps[0].ClientID,
		ClientSecret: apps[0].ClientSecret, SigningSecret: apps[0].SigningSecret,
	}, created)
}

func (s *SlackAppsSuite) TestUpdateReplacesTheAppsManifest() {
	token := s.token()
	created, err := s.client.Create(s.ctx, token, s.manifest(""))
	s.Require().NoError(err)

	s.Require().NoError(s.client.Update(s.ctx, token, created.AppID, s.manifest(requestURL)))

	var sent slackapps.Manifest
	s.Require().NoError(json.Unmarshal(s.slack.SlackApps()[0].Manifest, &sent))
	s.Require().NotNil(sent.Settings.EventSubscriptions)
	s.Equal(requestURL, sent.Settings.EventSubscriptions.RequestURL)
}

func (s *SlackAppsSuite) TestDeletingAnAppTwiceFindsItGoneTheSecondTime() {
	token := s.token()
	created, err := s.client.Create(s.ctx, token, s.manifest(""))
	s.Require().NoError(err)

	s.Require().NoError(s.client.Delete(s.ctx, token, created.AppID))
	err = s.client.Delete(s.ctx, token, created.AppID)

	s.ErrorIs(err, slackapps.ErrAppNotFound)
	s.True(s.slack.SlackApps()[0].Deleted)
}

func (s *SlackAppsSuite) TestAnExpiredConfigTokenIsRefused() {
	token := s.token()
	s.slack.Advance(fakeprovider.ConfigTokenTTL)

	_, err := s.client.Create(s.ctx, token, s.manifest(""))

	s.ErrorIs(err, slackapps.ErrTokenExpired)
	s.Empty(s.slack.SlackApps())
}

func (s *SlackAppsSuite) TestTheBotConnectorsAppAsksForItsBotScopesAndSubscribesToItsEvents() {
	connector := s.connector()

	manifest, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: requestURL})

	s.Require().NoError(err)
	s.Equal("Acme agent", manifest.DisplayInformation.Name)
	s.Equal(connector.Scopes.List, manifest.OAuthConfig.Scopes.Bot)
	s.Empty(manifest.OAuthConfig.Scopes.User)
	s.Equal(&slackapps.Features{BotUser: &slackapps.BotUser{DisplayName: "Acme agent"}}, manifest.Features)
	s.Equal([]string{redirectURL}, manifest.OAuthConfig.RedirectURLs)
	s.Equal(&slackapps.EventSubscriptions{RequestURL: requestURL, BotEvents: []string{"message.channels", "message.im", "tokens_revoked"}},
		manifest.Settings.EventSubscriptions)
	s.True(manifest.Settings.TokenRotationEnabled)
	s.False(manifest.Settings.OrgDeployEnabled)
	s.False(manifest.Settings.SocketModeEnabled)
}

func (s *SlackAppsSuite) TestAUserTokenConnectorsAppAsksForUserScopesAndHasNoBotUser() {
	raw, err := providers.FS.ReadFile("slack.yaml")
	s.Require().NoError(err)
	connector, err := core.ParseManifest(raw)
	s.Require().NoError(err)

	manifest, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: requestURL})

	s.Require().NoError(err)
	s.Equal(connector.Scopes.List, manifest.OAuthConfig.Scopes.User)
	s.Empty(manifest.OAuthConfig.Scopes.Bot)
	s.Nil(manifest.Features)
	s.Empty(manifest.Settings.EventSubscriptions.UserEvents, "slack.yaml lists no subscriptions")
}

func (s *SlackAppsSuite) TestWithoutARequestURLTheAppSubscribesToNothing() {
	manifest, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL})

	s.Require().NoError(err)
	s.Nil(manifest.Settings.EventSubscriptions)
}

func (s *SlackAppsSuite) TestANameLongerThanSlacksLimitIsRefused() {
	_, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: strings.Repeat("a", 36), RedirectURL: redirectURL})

	s.Require().ErrorIs(err, slackapps.ErrInvalidName)
	s.Equal("name must have 1 to 35 characters", err.Error())
}

func (s *SlackAppsSuite) TestAnEmptyNameIsRefused() {
	_, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "", RedirectURL: redirectURL})

	s.Require().ErrorIs(err, slackapps.ErrInvalidName)
	s.Equal("name must have 1 to 35 characters", err.Error())
}

func (s *SlackAppsSuite) TestANameAtSlacksLimitSucceeds() {
	name := strings.Repeat("a", 35)
	manifest, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: name, RedirectURL: redirectURL})

	s.Require().NoError(err)
	s.Equal(name, manifest.DisplayInformation.Name)
}

func (s *SlackAppsSuite) TestMoreThanTenIPRangesAreRefused() {
	ranges := make([]string, 11)
	for i := range ranges {
		ranges[i] = fmt.Sprintf("203.0.113.%d/32", i)
	}

	_, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, AllowedIPAddressRanges: ranges})

	s.Require().ErrorIs(err, slackapps.ErrTooManyIPRanges)
	s.Equal("allowed_ip_address_ranges must have 10 items or fewer", err.Error())
}

func (s *SlackAppsSuite) TestTenIPRangesSucceed() {
	ranges := make([]string, 10)
	for i := range ranges {
		ranges[i] = fmt.Sprintf("203.0.113.%d/32", i)
	}

	manifest, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, AllowedIPAddressRanges: ranges})

	s.Require().NoError(err)
	s.Equal(ranges, manifest.Settings.AllowedIPAddressRanges)
}

func (s *SlackAppsSuite) TestAnIPRangeThatIsNotOneIsRefused() {
	_, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, AllowedIPAddressRanges: []string{"router.example"}})

	var invalidIP *slackapps.InvalidIPRangeError
	s.Require().ErrorAs(err, &invalidIP)
	s.Equal("router.example", invalidIP.Value)
	s.Equal(`the value "router.example" in allowed_ip_address_ranges is not an IP address or a CIDR range`, err.Error())
}

func (s *SlackAppsSuite) TestInvalidIPRangeErrorBoundsLongValue() {
	long := strings.Repeat("x", quote.Limit+50)
	err := &slackapps.InvalidIPRangeError{Value: long}

	s.Equal(fmt.Sprintf("the value %q in allowed_ip_address_ranges is not an IP address or a CIDR range", long[:quote.Limit]), err.Error())
}

func (s *SlackAppsSuite) TestAConnectorThatDoesNotAuthorizeAtSlackGetsNoSlackApp() {
	connector := s.connector()
	connector.Endpoints = map[string]string{"authorize": "https://slack.com.example/oauth/v2/authorize"}

	s.False(slackapps.Serves(connector))
	_, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL})
	s.Equal("slackapps: "+connector.ID+" does not authorize at slack.com", err.Error())
}

func (s *SlackAppsSuite) TestAConnectorWithMoreThanHundredEventsIsRefused() {
	connector := s.connector()
	connector.Channel.Subscriptions = make([]string, 101)
	for i := range connector.Channel.Subscriptions {
		connector.Channel.Subscriptions[i] = fmt.Sprintf("event_%d", i)
	}

	_, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: requestURL})

	var tooMany *slackapps.TooManyEventsError
	s.Require().ErrorAs(err, &tooMany)
	s.Equal(&slackapps.TooManyEventsError{ConnectorID: connector.ID, Count: 101, Limit: 100}, tooMany)
	s.Equal(fmt.Sprintf("slackapps: %q subscribes to 101 events, more than Slack's 100", connector.ID), err.Error())
}

func (s *SlackAppsSuite) TestTooManyEventsErrorQuotesAndBoundsConnectorID() {
	longID := strings.Repeat("c", quote.Limit+50)
	longErr := &slackapps.TooManyEventsError{ConnectorID: longID, Count: 101, Limit: 100}
	s.Equal(fmt.Sprintf("slackapps: %q subscribes to 101 events, more than Slack's 100", longID[:quote.Limit]), longErr.Error())

	dirtyErr := &slackapps.TooManyEventsError{ConnectorID: "custom_bot\nFORGED=1", Count: 101, Limit: 100}
	s.Equal(`slackapps: "custom_bot\nFORGED=1" subscribes to 101 events, more than Slack's 100`, dirtyErr.Error())
}

func (s *SlackAppsSuite) TestAConnectorWithHundredEventsSucceeds() {
	connector := s.connector()
	connector.Channel.Subscriptions = make([]string, 100)
	for i := range connector.Channel.Subscriptions {
		connector.Channel.Subscriptions[i] = fmt.Sprintf("event_%d", i)
	}

	manifest, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: requestURL})

	s.Require().NoError(err)
	s.Require().NotNil(manifest.Settings.EventSubscriptions)
	s.Len(manifest.Settings.EventSubscriptions.BotEvents, 100)
}

func (s *SlackAppsSuite) TestAConnectorWithMoreThanHundredEventsWithoutARequestURLIsRefused() {
	connector := s.connector()
	connector.Channel.Subscriptions = make([]string, 101)
	for i := range connector.Channel.Subscriptions {
		connector.Channel.Subscriptions[i] = fmt.Sprintf("event_%d", i)
	}

	_, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL})

	var tooMany *slackapps.TooManyEventsError
	s.Require().ErrorAs(err, &tooMany)
	s.Equal(&slackapps.TooManyEventsError{ConnectorID: connector.ID, Count: 101, Limit: 100}, tooMany)
}

func (s *SlackAppsSuite) TestAConnectorWithHundredEventsWithoutARequestURLSucceeds() {
	connector := s.connector()
	connector.Channel.Subscriptions = make([]string, 100)
	for i := range connector.Channel.Subscriptions {
		connector.Channel.Subscriptions[i] = fmt.Sprintf("event_%d", i)
	}

	manifest, err := slackapps.ManifestFor(connector, slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL})

	s.Require().NoError(err)
	s.Nil(manifest.Settings.EventSubscriptions)
}

func (s *SlackAppsSuite) assertInvalidManifestURL(tmpl slackapps.Template, forbidden ...string) {
	s.T().Helper()
	_, err := slackapps.ManifestFor(s.connector(), tmpl)

	s.Require().ErrorIs(err, slackapps.ErrInvalidURL)
	s.Equal("slackapps: URL is not an https URL", err.Error())
	s.assertNotExposed(err, forbidden...)
}

func (s *SlackAppsSuite) TestEmptyRedirectURLIsRefusedWithInvalidURL() {
	s.assertInvalidManifestURL(slackapps.Template{Name: "Acme agent", RedirectURL: ""})
}

func (s *SlackAppsSuite) TestNonHTTPSRedirectURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: "http://user:secret@internal.corp:8443/cb?k=v"},
		"http://", "user", "secret", "internal.corp", "8443", "/cb", "k=v",
	)
}

func (s *SlackAppsSuite) TestSchemeOnlyRedirectURLIsRefusedWithInvalidURL() {
	s.assertInvalidManifestURL(slackapps.Template{Name: "Acme agent", RedirectURL: "https://"}, "https://")
}

func (s *SlackAppsSuite) TestPathOnlyRedirectURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: "https:///internal-cb?k=v"},
		"https://", "internal-cb", "k=v",
	)
}

func (s *SlackAppsSuite) TestUnparseableRedirectURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: "https://user:secret@internal.corp:8443/bad%zz?k=v"},
		"https://", "user", "secret", "internal.corp", "8443", "bad%zz", "k=v",
	)
}

func (s *SlackAppsSuite) TestNonHTTPSRequestURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: "http://user:secret@internal.corp:8443/events?k=v"},
		"http://", "user", "secret", "internal.corp", "8443", "/events", "k=v",
	)
}

func (s *SlackAppsSuite) TestPathOnlyRequestURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: "https:///internal-events?k=v"},
		"https://", "internal-events", "k=v",
	)
}

func (s *SlackAppsSuite) TestUnparseableRequestURLIsRefusedWithoutQuotingIt() {
	s.assertInvalidManifestURL(
		slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: "https://user:secret@internal.corp:8443/bad%zz?k=v"},
		"https://", "user", "secret", "internal.corp", "8443", "bad%zz", "k=v",
	)
}

func (s *SlackAppsSuite) TestUnsafeRedirectAndRequestURLShapesAreRefusedWithoutQuotingThem() {
	unsafe := []string{
		"https://user:secret@internal.corp:8443/path",
		"https://internal.corp/path?k=secret",
		"https://internal.corp/path?",
		"https://internal.corp/path#secret",
		"https://internal.corp/path#",
		`https://evil.com\@internal.corp/path`,
		"https://internal.corp/\x80",
		"https://:8080/path",
		"https://internal.corp:0/path",
		"https://internal.corp:65536/path",
		"HTTPS://internal.corp/path",
		"https://127.0.0.1:8080/path",
		"https://[::1]:8443/path",
		"https://169.254.169.254/path",
		"https://localhost/path",
		"https://localhost../path",
		"https://../path",
		"https://ｌocalhost/path",
		"https://internal.corp:0443/path",
		"https://internal.corp/a/../b",
		"https://2130706433/path",
	}
	for _, raw := range unsafe {
		s.assertInvalidManifestURL(slackapps.Template{Name: "Acme agent", RedirectURL: raw}, "secret", "internal.corp", "169.254.169.254")
		s.assertInvalidManifestURL(slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: raw}, "secret", "internal.corp", "169.254.169.254")
	}
}

func (s *SlackAppsSuite) TestCredentialsAndConfigTokensNeverPrintTheirSecrets() {
	credentials := slackapps.Credentials{AppID: "A0123456789", ClientID: "1.2", ClientSecret: "client-secret-value", SigningSecret: "signing-secret-value"}
	token := slackapps.ConfigToken{Token: "xoxe.xoxp-token-value", RefreshToken: "xoxe-refresh-value", ExpiresAt: time.Now()}
	var text, structured bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("x", "credentials", credentials, "token", token)
	slog.New(slog.NewJSONHandler(&structured, nil)).Info("x", "credentials", credentials, "token", token)

	for _, printed := range []string{
		fmt.Sprintf("%v %v", credentials, token), fmt.Sprintf("%+v %+v", credentials, token),
		fmt.Sprintf("%#v %#v", credentials, token), fmt.Sprintf("%s %s", credentials, token),
		text.String(), structured.String(),
	} {
		for _, secret := range []string{"client-secret-value", "signing-secret-value", "token-value", "refresh-value"} {
			s.NotContains(printed, secret)
		}
		s.Contains(printed, "A0123456789")
	}
}

// token is a fresh configuration token, rotated from one the fake's admin generated.
func (s *SlackAppsSuite) token() string {
	rotated, err := s.client.Rotate(s.ctx, s.slack.NewConfigToken())
	s.Require().NoError(err)
	return rotated.Token
}

// connector is the built-in Slack bot connector, the one a managed app is for, at its latest
// revision.
func (s *SlackAppsSuite) connector() core.Manifest {
	raw, err := providers.FS.ReadFile("slack_bot.yaml")
	s.Require().NoError(err)
	connector, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	return connector
}

// manifest is the Slack bot connector's app manifest, with request as its events URL.
func (s *SlackAppsSuite) manifest(request string) slackapps.Manifest {
	manifest, err := slackapps.ManifestFor(s.connector(), slackapps.Template{Name: "Acme agent", RedirectURL: redirectURL, RequestURL: request})
	s.Require().NoError(err)
	return manifest
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func (s *SlackAppsSuite) clientWith(httpClient *http.Client, baseURL string) *slackapps.Client {
	client, err := slackapps.New(slackapps.Config{HTTP: httpClient, BaseURL: baseURL})
	s.Require().NoError(err)
	return client
}

func (s *SlackAppsSuite) jsonClient(status int, body string) *slackapps.Client {
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
	return s.clientWith(httpClient, "https://slack.example/api/")
}

func (s *SlackAppsSuite) redirectServer(location string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	s.T().Cleanup(srv.Close)
	return srv
}

type hidingError struct {
	msg   string
	inner error
}

func (e hidingError) Error() string { return e.msg }

func (e hidingError) Unwrap() error { return e.inner }

type sentinelHidingError struct {
	msg      string
	inner    error
	sentinel error
}

func (e sentinelHidingError) Error() string { return e.msg }

func (e sentinelHidingError) Unwrap() error { return e.inner }

func (e sentinelHidingError) Is(target error) bool { return target == e.sentinel }

type multiHidingError struct {
	msg  string
	errs []error
}

func (e multiHidingError) Error() string { return e.msg }

func (e multiHidingError) Unwrap() []error { return e.errs }

type multiSentinelError struct {
	msg      string
	errs     []error
	sentinel error
}

func (e multiSentinelError) Error() string { return e.msg }

func (e multiSentinelError) Unwrap() []error { return e.errs }

func (e multiSentinelError) Is(target error) bool { return target == e.sentinel }

func (s *SlackAppsSuite) assertNotExposed(err error, forbidden ...string) {
	var textLog, jsonLog bytes.Buffer
	slog.New(slog.NewTextHandler(&textLog, nil)).Error("call failed", "error", err)
	slog.New(slog.NewJSONHandler(&jsonLog, nil)).Error("call failed", "error", err)
	outputs := []string{err.Error(), fmt.Sprintf("%+v", err), core.LoggedError(err), textLog.String(), jsonLog.String()}
	var walk func(error)
	walk = func(cur error) {
		if cur == nil {
			return
		}
		outputs = append(outputs, cur.Error())
		if ue, ok := cur.(*url.Error); ok {
			outputs = append(outputs, ue.Op, ue.URL)
		}
		if multi, ok := cur.(interface{ Unwrap() []error }); ok {
			for _, child := range multi.Unwrap() {
				walk(child)
			}
			return
		}
		walk(errors.Unwrap(cur))
	}
	walk(err)
	for _, out := range outputs {
		for _, secret := range forbidden {
			s.NotContains(out, secret)
		}
	}
}

func (s *SlackAppsSuite) bodyErrClient(readErr error) *slackapps.Client {
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(readErr)), Request: r}, nil
	})}
	return s.clientWith(httpClient, "https://slack.example/api/")
}

func (s *SlackAppsSuite) assertKnownCode(err error, sentinel error, method, code string) {
	s.Require().ErrorIs(err, sentinel)
	var se *slackapps.Error
	s.Require().ErrorAs(err, &se)
	s.Equal(method, se.Method)
	s.Equal(code, se.Code)
	s.Equal(fmt.Sprintf("slackapps: %s answered %s", method, code), err.Error())
}

func (s *SlackAppsSuite) assertSlackCode(err error, want string) {
	var se *slackapps.Error
	s.Require().ErrorAs(err, &se)
	s.Equal(want, se.Code)
	s.Equal("slackapps: "+se.Method+" answered "+want, err.Error())
}

func (s *SlackAppsSuite) TestAppNotFoundKeepsItsTextAndSentinel() {
	err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"app_not_found"}`).Delete(s.ctx, "xoxe.xoxp-tok", "A1")
	s.assertKnownCode(err, slackapps.ErrAppNotFound, "apps.manifest.delete", "app_not_found")
}

func (s *SlackAppsSuite) TestInvalidRefreshTokenKeepsItsTextAndSentinel() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"invalid_refresh_token"}`).Rotate(s.ctx, "xoxe-rtok")
	s.assertKnownCode(err, slackapps.ErrInvalidRefreshToken, "tooling.tokens.rotate", "invalid_refresh_token")
}

func (s *SlackAppsSuite) TestTokenExpiredKeepsItsTextAndSentinel() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"token_expired"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertKnownCode(err, slackapps.ErrTokenExpired, "apps.manifest.create", "token_expired")
}

func (s *SlackAppsSuite) TestInvalidAuthKeepsItsTextAndSentinel() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"invalid_auth"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertKnownCode(err, slackapps.ErrInvalidAuth, "apps.manifest.create", "invalid_auth")
}

func (s *SlackAppsSuite) TestRateLimitedJSONAndHTTP429KeepTheirTextAndSentinel() {
	_, jsonErr := s.jsonClient(http.StatusOK, `{"ok":false,"error":"ratelimited"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	_, httpErr := s.jsonClient(http.StatusTooManyRequests, ``).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertKnownCode(jsonErr, slackapps.ErrRateLimited, "apps.manifest.create", "ratelimited")
	s.assertKnownCode(httpErr, slackapps.ErrRateLimited, "apps.manifest.create", "ratelimited")
}

func (s *SlackAppsSuite) TestUnlistedShortSlackCodesPassThroughUnchanged() {
	_, internalErr := s.jsonClient(http.StatusOK, `{"ok":false,"error":"internal_error"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	_, manifestErr := s.jsonClient(http.StatusOK, `{"ok":false,"error":"invalid_manifest"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal("slackapps: apps.manifest.create answered internal_error", internalErr.Error())
	s.Equal("slackapps: apps.manifest.create answered invalid_manifest", manifestErr.Error())
}

func (s *SlackAppsSuite) TestRedirectRefusalDropsQueryUserinfoPathAndFragment() {
	refused := errors.New("redirect refused")
	srv := s.redirectServer("https://user:pass@redirect.example/callback/secret-path?tok=opaque-tok-value#secret-frag")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	s.Equal(`slackapps: apps.manifest.create: Post "https://redirect.example": redirect refused`, err.Error())
	s.Equal(`slackapps: apps.manifest.create: Post "https://redirect.example": redirect refused`, core.LoggedError(err))
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://redirect.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "callback", "secret-path", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestRelativeRedirectRefusalReplacesLocationWithPlaceholder() {
	refused := errors.New("redirect refused")
	srv := s.redirectServer("/callback/secret-path?tok=opaque-tok-value#secret-frag")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	s.Equal(`slackapps: apps.manifest.create: Post "<url>": redirect refused`, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "callback", "secret-path", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestProtocolRelativeRedirectReplacesLocationWithPlaceholder() {
	refused := errors.New("redirect refused")
	srv := s.redirectServer("//evil.example/callback?tok=opaque-tok-value#secret-frag")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	s.Equal(`slackapps: apps.manifest.create: Post "<url>": redirect refused`, err.Error())
	s.assertNotExposed(err, "evil.example", "callback", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestWrappedDirtyInnerErrorIsScrubbedBehindUnwrap() {
	inner := errors.New("inner https://user:pass@inner.example/secret-path?tok=inner-tok")
	readErr := fmt.Errorf("outer https://outer.example/p?tok=outer-tok: %w", inner)

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal(`slackapps: apps.manifest.create: outer https://outer.example inner https://inner.example`, err.Error())
	s.assertNotExposed(err, "user:pass", "secret-path", "outer-tok", "inner-tok")
}

func (s *SlackAppsSuite) TestLongURLErrorIsBoundedAcrossTheWholeMessage() {
	readErr := &url.Error{Op: "Post", URL: "https://slack.example/api/create", Err: errors.New(strings.Repeat("x", 250))}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	want := `Post "https://slack.example": ` + strings.Repeat("x", 250)
	s.Equal("slackapps: apps.manifest.create: "+want[:core.DescriptionBytes], err.Error())
}

func (s *SlackAppsSuite) TestUnparseableRedirectLocationIsDropped() {
	srv := s.redirectServer("/bad%zz?tok=opaque-tok-value")

	_, err := s.clientWith(srv.Client(), srv.URL+"/unparseable-api-secret/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	want := fmt.Sprintf(`slackapps: apps.manifest.create: Post %q: failed to parse Location header`, srv.URL)
	s.Equal(want, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal(srv.URL, ue.URL)
	s.Equal("failed to parse Location header", ue.Err.Error())
	s.assertNotExposed(err, "bad%zz", "opaque-tok-value", "/unparseable-api-secret/")
}

func (s *SlackAppsSuite) TestUnparseableFullRedirectLocationIsDropped() {
	srv := s.redirectServer("https://user:pass@evil.example:badport/unparseable-host-secret?tok=opaque-tok-value")

	_, err := s.clientWith(srv.Client(), srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	want := fmt.Sprintf(`slackapps: apps.manifest.create: Post %q: failed to parse Location header`, srv.URL)
	s.Equal(want, err.Error())
	s.assertNotExposed(err, "user:pass", "evil.example", "badport", "unparseable-host-secret", "opaque-tok-value")
}

func (s *SlackAppsSuite) TestFollowedRedirectFailureDropsQueryPathAndFragment() {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	s.T().Cleanup(target.Close)
	srv := s.redirectServer(target.URL + "/redirect-hop/secret-path?tok=opaque-tok-value#secret-frag")

	_, err := s.clientWith(srv.Client(), srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().Error(err)
	s.Equal(fmt.Sprintf(`slackapps: apps.manifest.create: Post %q: EOF`, target.URL), err.Error())
	s.assertNotExposed(err, "redirect-hop", "secret-path", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestRequestBuildErrorDropsURLDetails() {
	client := s.clientWith(http.DefaultClient, "https://user:pass@slack.example/secret-path/%zz?tok=opaque-tok-value#secret-frag/")

	_, err := client.Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().Error(err)
	s.Equal(`slackapps: apps.manifest.create: parse "<url>": invalid URL escape "%zz"`, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "user:pass", "slack.example", "secret-path", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestTransportErrorWithFileURLReplacesItWithPlaceholder() {
	_, err := s.bodyErrClient(&url.Error{Op: "Post", URL: "file:///etc/passwd?tok=opaque-tok-value", Err: io.EOF}).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal(`slackapps: apps.manifest.create: Post "<url>": EOF`, err.Error())
	s.assertNotExposed(err, "/etc/passwd", "opaque-tok-value")
}

func (s *SlackAppsSuite) TestTransportErrorWithEmptyURLStaysEmpty() {
	_, err := s.bodyErrClient(&url.Error{Op: "Post", URL: "", Err: io.EOF}).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal(`slackapps: apps.manifest.create: Post "": EOF`, err.Error())
}

func (s *SlackAppsSuite) TestBodyReadErrorDropsURLDetailsAndKeepsDeadline() {
	readErr := &url.Error{Op: "Get", URL: "https://user:pass@read.example/read-cb-secret?tok=opaque-tok-value#secret-frag", Err: context.DeadlineExceeded}
	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Equal(`slackapps: apps.manifest.create: Get "https://read.example": context deadline exceeded`, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://read.example", ue.URL)
	s.True(ue.Timeout())
	s.assertNotExposed(err, "user:pass", "/read-cb-secret", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestCanceledTransportErrorStillMatchesContextCanceled() {
	readErr := &url.Error{Op: "Post", URL: "https://user:pass@slack.example/canceled-api-secret/apps.manifest.create?tok=opaque-tok-value#secret-frag", Err: context.Canceled}
	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.Canceled)
	s.Equal(`slackapps: apps.manifest.create: Post "https://slack.example": context canceled`, err.Error())
	s.assertNotExposed(err, "user:pass", "/canceled-api-secret/", "opaque-tok-value", "secret-frag")
}

func (s *SlackAppsSuite) TestNestedURLErrorScrubsEveryLevelAndKeepsCause() {
	readErr := &url.Error{
		Op:  "Post",
		URL: "https://user1:pass1@outer.example/outer-path?tok=outer-tok",
		Err: &url.Error{Op: "Get", URL: "https://user2:pass2@inner.example/inner-path?tok=inner-tok#frag", Err: context.DeadlineExceeded},
	}
	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Equal(`slackapps: apps.manifest.create: Post "https://outer.example": Get "https://inner.example": context deadline exceeded`, err.Error())
	s.assertNotExposed(err, "user1:pass1", "user2:pass2", "outer-tok", "inner-tok", "/outer-path", "/inner-path", "#frag")
}

func (s *SlackAppsSuite) TestWrappedLocationErrorKeepsItsSentinelAndDropsHeaderText() {
	cause := errors.New("bad redirect")
	readErr := &url.Error{
		Op:  "Post",
		URL: "https://slack.example/api/apps.manifest.create",
		Err: fmt.Errorf(`failed to parse Location header "/secret%%zz?tok=opaque-tok": %w`, cause),
	}
	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, cause)
	s.Equal(`slackapps: apps.manifest.create: Post "https://slack.example": failed to parse Location header`, err.Error())
	s.NotContains(err.Error(), "secret")
	s.NotContains(err.Error(), "opaque-tok")
}

func (s *SlackAppsSuite) TestNonURLErrorScrubsURLsSecretsControlCharsAndLength() {
	token := "xoxe.xoxp-transport-secret"
	_, err := s.bodyErrClient(fmt.Errorf("proxy https://user:pass@proxy.example/p?tok=opaque-tok\r\n%s: %w", token, context.Canceled)).Create(s.ctx, token, s.manifest(""))

	s.Require().ErrorIs(err, context.Canceled)
	s.Equal(`slackapps: apps.manifest.create: proxy https://proxy.example  [redacted]: context canceled`, err.Error())
	s.assertNotExposed(err, "user:pass", "opaque-tok", token)

	_, longErr := s.bodyErrClient(errors.New(strings.Repeat("x", 1000))).Create(s.ctx, token, s.manifest(""))
	s.Equal("slackapps: apps.manifest.create: "+strings.Repeat("x", core.DescriptionBytes), longErr.Error())
}

func (s *SlackAppsSuite) TestTransportErrorRedactsEchoedRefreshTokenDuringRotate() {
	refresh := "xoxe-refresh-transport-secret"
	_, err := s.bodyErrClient(errors.New("echo "+refresh)).Rotate(s.ctx, refresh)

	s.Equal("slackapps: tooling.tokens.rotate: echo [redacted]", err.Error())
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestOversizedSlackErrorIsBoundedToQuoteLimit() {
	huge := strings.Repeat("a", (1<<20)-100)
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"`+huge+`"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, strings.Repeat("a", quote.Limit))
}

func (s *SlackAppsSuite) TestSlackErrorCutStopsAtRuneBoundary() {
	raw := strings.Repeat("a", quote.Limit-1) + "ééé"
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"`+raw+`"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, strings.Repeat("a", quote.Limit-1))
}

func (s *SlackAppsSuite) TestURLInsideSlackErrorKeepsOnlySchemeAndHost() {
	body := `{"ok":false,"error":"see https://user:pass@evil.example/slack-err-cb-secret?tok=opaque-tok#slack-err-frag"}`
	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "see https://evil.example")
	s.assertNotExposed(err, "user:pass", "/slack-err-cb-secret", "opaque-tok", "slack-err-frag")
}

func (s *SlackAppsSuite) TestUnparseableURLInsideSlackErrorBecomesPlaceholder() {
	body := `{"ok":false,"error":"see https://evil.example/%zz?tok=opaque-tok"}`
	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "see <url>")
	s.assertNotExposed(err, "%zz", "opaque-tok")
}

func (s *SlackAppsSuite) TestEchoedTokenInSlackErrorIsRedacted() {
	token := "test-tok/1+2=3"
	body := fmt.Sprintf(`{"ok":false,"error":"bad %s and %s"}`, token, url.QueryEscape(token))
	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, token, s.manifest(""))
	s.assertSlackCode(err, "bad [redacted] and [redacted]")
	s.assertNotExposed(err, token, url.QueryEscape(token))
}

func (s *SlackAppsSuite) TestEchoedTokenStraddlingLengthCapInSlackErrorIsRedacted() {
	token := "secret-straddle-token-12345"
	body := fmt.Sprintf(`{"ok":false,"error":"%s%s"}`, strings.Repeat("a", quote.Limit-5), token)
	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, token, s.manifest(""))
	s.assertSlackCode(err, strings.Repeat("a", quote.Limit-5)+"[reda")
	s.assertNotExposed(err, "secret-straddle", token)
}

func (s *SlackAppsSuite) TestEchoedRefreshTokenInSlackErrorIsRedacted() {
	refresh := "xoxe-refresh-secret-98765"
	body := fmt.Sprintf(`{"ok":false,"error":"refused %s"}`, refresh)
	_, err := s.jsonClient(http.StatusOK, body).Rotate(s.ctx, refresh)
	s.assertSlackCode(err, "refused [redacted]")
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestControlCharsInSlackErrorAreReplacedAndDoNotMatchSentinels() {
	body := `{"ok":false,"error":"app_not_found\r\n\t\u0000\u001b[31m\u007f\u0085\u2028"}`
	err := s.jsonClient(http.StatusOK, body).Delete(s.ctx, "xoxe.xoxp-tok", "A1")
	s.NotErrorIs(err, slackapps.ErrAppNotFound)
	s.assertSlackCode(err, "app_not_found     [31m   ")
}

func (s *SlackAppsSuite) TestOmittedSlackErrorBecomesUnknownError() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "unknown_error")
}

func (s *SlackAppsSuite) TestEmptySlackErrorBecomesUnknownError() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":""}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "unknown_error")
}

func (s *SlackAppsSuite) TestWhitespaceOnlySlackErrorBecomesUnknownError() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"   \r\n\t  "}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "unknown_error")
}

func (s *SlackAppsSuite) TestControlOnlySlackErrorBecomesUnknownError() {
	_, err := s.jsonClient(http.StatusOK, `{"ok":false,"error":"\u0000\u001b\u007f"}`).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "unknown_error")
}

func (s *SlackAppsSuite) TestSpacesPushingSlackErrorPastQuoteLimitBecomeUnknownError() {
	body := fmt.Sprintf(`{"ok":false,"error":"%sreal_error"}`, strings.Repeat(" ", quote.Limit))
	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.assertSlackCode(err, "unknown_error")
}

func (s *SlackAppsSuite) TestDirectlyConstructedSlackErrorSanitizesItsCode() {
	raw := "bad\nhttps://user:pass@evil.example/cb?tok=opaque-tok " + strings.Repeat("z", 300)
	err := &slackapps.Error{Method: "apps.manifest.create", Code: raw}

	want := quote.Value("bad https://evil.example " + strings.Repeat("z", 300))
	s.Equal("slackapps: apps.manifest.create answered "+want, err.Error())
	s.NotContains(err.Error(), "\n")
	s.NotContains(err.Error(), "user:pass")
	s.NotContains(err.Error(), "opaque-tok")

	invalidUTF8 := &slackapps.Error{Method: "apps.manifest.create", Code: "bad\xffok"}
	s.Equal("slackapps: apps.manifest.create answered bad ok", invalidUTF8.Error())

	validReplacement := &slackapps.Error{Method: "apps.manifest.create", Code: "bad\ufffdok"}
	s.Equal("slackapps: apps.manifest.create answered bad\ufffdok", validReplacement.Error())

	empty := &slackapps.Error{Method: "apps.manifest.create"}
	s.Equal("slackapps: apps.manifest.create answered unknown_error", empty.Error())
}

func (s *SlackAppsSuite) TestRequestBuildErrorRedactsEchoedToken() {
	token := "%zz"
	client := s.clientWith(http.DefaultClient, "https://slack.example/%zz/")

	err := client.Delete(s.ctx, token, "A1")

	s.Equal(`slackapps: apps.manifest.delete: parse "<url>": invalid URL escape "[redacted]"`, err.Error())
	s.assertNotExposed(err, token)
}

func (s *SlackAppsSuite) TestRoundTripErrorRedactsEchoedToken() {
	token := "test-roundtrip-token"
	httpClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("echo " + token)
	})}

	err := s.clientWith(httpClient, "https://slack.example/api/").Delete(s.ctx, token, "A1")

	s.Equal(`slackapps: apps.manifest.delete: Post "https://slack.example": echo [redacted]`, err.Error())
	s.assertNotExposed(err, token)
}

func (s *SlackAppsSuite) TestURLErrorInnerErrorRedactsEchoedToken() {
	token := "test-url-inner-token"
	readErr := &url.Error{Op: "Post", URL: "https://slack.example", Err: errors.New("echo " + token)}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, token, s.manifest(""))

	s.Equal(`slackapps: apps.manifest.create: Post "https://slack.example": echo [redacted]`, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("echo [redacted]", ue.Err.Error())
	s.assertNotExposed(err, token)
}

func (s *SlackAppsSuite) TestURLErrorInnerErrorRedactsEchoedRefreshToken() {
	refresh := "test-url-inner-refresh"
	readErr := &url.Error{Op: "Post", URL: "https://slack.example", Err: errors.New("echo " + refresh)}

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, refresh)

	s.Equal(`slackapps: tooling.tokens.rotate: Post "https://slack.example": echo [redacted]`, err.Error())
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("echo [redacted]", ue.Err.Error())
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestWrappedNonURLErrorRedactsEchoedTokenAcrossUnwrap() {
	token := "test-wrapped-token"
	readErr := fmt.Errorf("outer: %w", errors.New("inner "+token))

	_, err := s.bodyErrClient(readErr).Create(s.ctx, token, s.manifest(""))

	s.Equal("slackapps: apps.manifest.create: outer: inner [redacted]", err.Error())
	s.assertNotExposed(err, token)
}

func (s *SlackAppsSuite) TestWrappedNonURLErrorRedactsEchoedRefreshTokenAcrossUnwrap() {
	refresh := "test-wrapped-refresh"
	readErr := fmt.Errorf("outer: %w", errors.New("inner "+refresh))

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, refresh)

	s.Equal("slackapps: tooling.tokens.rotate: outer: inner [redacted]", err.Error())
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestControlCharInsideSlackErrorURLDoesNotLeakQuery() {
	body := `{"ok":false,"error":"https://evil.example/p\u0007?tok=secret-ctl"}`
	err := s.jsonClient(http.StatusOK, body).Delete(s.ctx, "xoxe.xoxp-tok", "A1")

	s.assertSlackCode(err, "<url>")
	s.assertNotExposed(err, "secret-ctl", "tok=")
}

func (s *SlackAppsSuite) TestRepeatedLocationHeaderMarkerInTransportErrorDropsFirstSecret() {
	readErr := errors.New(`failed to parse Location header "/secret-loc?tok=opaque-loc-tok failed to parse Location header /bad%zz": invalid URL escape "%zz"`)

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal("slackapps: apps.manifest.create: failed to parse Location header", err.Error())
	s.assertNotExposed(err, "opaque-loc-tok", "secret-loc")
}

func (s *SlackAppsSuite) TestRepeatedLocationHeaderMarkerInSlackErrorDropsFirstSecret() {
	body := `{"ok":false,"error":"failed to parse Location header /secret-loc?tok=opaque-loc-tok failed to parse Location header /bad"}`

	_, err := s.jsonClient(http.StatusOK, body).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.assertSlackCode(err, "failed to parse Location header")
	s.assertNotExposed(err, "opaque-loc-tok", "secret-loc")
}

func (s *SlackAppsSuite) TestURLErrorOpScrubsURLsSecretsAndControlChars() {
	token := "test-op-token"
	readErr := &url.Error{
		Op:  "Post https://u:p@op.example/p?t=op-secret\n" + token,
		URL: "https://slack.example",
		Err: io.EOF,
	}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, token, s.manifest(""))

	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("Post https://op.example [redacted]", ue.Op)
	s.Equal("https://slack.example", ue.URL)
	s.NotContains(err.Error(), "\n")
	s.NotContains(ue.Op, "\n")
	s.assertNotExposed(err, "u:p", "op-secret", token)
}

func (s *SlackAppsSuite) TestURLErrorOpRedactsEchoedRefreshToken() {
	refresh := "test-op-refresh"
	readErr := &url.Error{
		Op:  "Post " + refresh,
		URL: "https://slack.example",
		Err: io.EOF,
	}

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, refresh)

	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("Post [redacted]", ue.Op)
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestJoinedErrorsPreserveAllSentinelsAndScrubDirtyURLs() {
	joined := errors.Join(
		context.DeadlineExceeded,
		&url.Error{Op: "Post", URL: "https://user:pass@joined.example/joined-secret-path?tok=joined-tok", Err: egress.ErrNoPublicAddress},
	)

	_, err := s.bodyErrClient(joined).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Require().ErrorIs(err, egress.ErrNoPublicAddress)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://joined.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "joined-tok", "/joined-secret-path")
}

func (s *SlackAppsSuite) TestMultiWrappedFmtErrorsPreserveAllSentinelsAndScrubDirtyURLs() {
	multi := fmt.Errorf(
		"both: %w and %w",
		context.Canceled,
		&url.Error{Op: "Post", URL: "https://user:pass@multi.example/multi-secret-path?tok=multi-tok", Err: context.DeadlineExceeded},
	)

	_, err := s.bodyErrClient(multi).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.Canceled)
	s.Require().ErrorIs(err, context.DeadlineExceeded)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://multi.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "multi-tok", "/multi-secret-path")
}

func (s *SlackAppsSuite) TestCleanWrapperAroundDirtyURLErrorScrubsWrappedChild() {
	readErr := hidingError{
		msg:   "dial failed",
		inner: &url.Error{Op: "Post", URL: "https://user:pass@hidden.example/secret-path?tok=hidden-tok", Err: io.EOF},
	}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal("slackapps: apps.manifest.create: dial failed", err.Error())
	s.Require().ErrorIs(err, io.EOF)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://hidden.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "secret-path", "hidden-tok")
}

func (s *SlackAppsSuite) TestCleanMultiUnwrapScrubsNonFirstDirtyChildAndPreservesSentinels() {
	readErr := multiHidingError{
		msg: "multiple failures",
		errs: []error{
			context.DeadlineExceeded,
			&url.Error{Op: "Post", URL: "https://user:pass@child2.example/secret-path?tok=child2-tok", Err: io.EOF},
		},
	}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal("slackapps: apps.manifest.create: multiple failures", err.Error())
	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Require().ErrorIs(err, io.EOF)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://child2.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "secret-path", "child2-tok")
}

func (s *SlackAppsSuite) TestCleanMultiUnwrapWithFirstDirtyChildThenCleanChildScrubsFirst() {
	readErr := multiHidingError{
		msg: "multiple failures",
		errs: []error{
			&url.Error{Op: "Post", URL: "https://user:pass@child1.example/secret-path?tok=child1-tok", Err: io.EOF},
			context.DeadlineExceeded,
		},
	}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.Require().ErrorIs(err, io.EOF)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://child1.example", ue.URL)
	s.assertNotExposed(err, "user:pass", "secret-path", "child1-tok")
}

func (s *SlackAppsSuite) TestJoinedErrorsRedactEchoedTokenAndRefreshTokenInNonFirstChild() {
	token := "test-joined-token"
	_, tokenErr := s.bodyErrClient(errors.Join(io.EOF, errors.New("echo "+token))).Create(s.ctx, token, s.manifest(""))
	s.Require().ErrorIs(tokenErr, io.EOF)
	s.assertNotExposed(tokenErr, token)

	refresh := "test-joined-refresh"
	_, refreshErr := s.bodyErrClient(errors.Join(io.EOF, errors.New("echo "+refresh))).Rotate(s.ctx, refresh)
	s.Require().ErrorIs(refreshErr, io.EOF)
	s.assertNotExposed(refreshErr, refresh)
}

func (s *SlackAppsSuite) TestCleanWrappersWithCustomIsPreserveSentinelMatching() {
	singleSentinel := errors.New("single custom sentinel")
	singleErr := sentinelHidingError{
		msg:      "clean single",
		inner:    &url.Error{Op: "Post", URL: "https://slack.example", Err: io.EOF},
		sentinel: singleSentinel,
	}
	_, err := s.bodyErrClient(singleErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.Require().ErrorIs(err, singleSentinel)
	s.Require().ErrorIs(err, io.EOF)

	multiSentinel := errors.New("multi custom sentinel")
	multiErr := multiSentinelError{
		msg:      "clean multi",
		errs:     []error{io.EOF, context.Canceled},
		sentinel: multiSentinel,
	}
	_, merr := s.bodyErrClient(multiErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	s.Require().ErrorIs(merr, multiSentinel)
	s.Require().ErrorIs(merr, context.Canceled)
}

func (s *SlackAppsSuite) TestRedirectWithBidiControlInHostReplacesURLWithPlaceholder() {
	refused := errors.New("redirect refused")
	srv := s.redirectServer("https://slack.example\u202e/cb?tok=bidi-tok")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "\u202e", "bidi-tok")
}

func (s *SlackAppsSuite) TestURLErrorWithNextLineControlInHostReplacesURLWithPlaceholder() {
	_, err := s.bodyErrClient(&url.Error{Op: "Post", URL: "https://evil.example\u0085/cb", Err: io.EOF}).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "\u0085")
}

func (s *SlackAppsSuite) TestURLErrorWithLineSeparatorInHostReplacesURLWithPlaceholder() {
	_, err := s.bodyErrClient(&url.Error{Op: "Post", URL: "https://evil.example\u2028/cb", Err: io.EOF}).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "\u2028")
}

func (s *SlackAppsSuite) TestURLErrorWithInvalidUTF8InHostReplacesURLWithPlaceholder() {
	_, err := s.bodyErrClient(&url.Error{Op: "Post", URL: "https://evil.example\xff/cb", Err: io.EOF}).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("<url>", ue.URL)
	s.assertNotExposed(err, "\xff")
}

func (s *SlackAppsSuite) TestRedirectHostAtQuoteLimitIsKeptIntact() {
	refused := errors.New("redirect refused")
	host := strings.Repeat("a", quote.Limit-len("https://"))
	srv := s.redirectServer("https://" + host + "/exact-limit-cb?tok=exact-tok")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://"+host, ue.URL)
	s.Len(ue.URL, quote.Limit)
	s.assertNotExposed(err, "exact-tok", "/exact-limit-cb")
}

func (s *SlackAppsSuite) TestRedirectHostOverQuoteLimitIsBoundedToQuoteLimit() {
	refused := errors.New("redirect refused")
	host := strings.Repeat("a", quote.Limit-len("https://")+1)
	srv := s.redirectServer("https://" + host + "/over-limit-cb?tok=over-tok")
	httpClient := srv.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return refused }

	_, err := s.clientWith(httpClient, srv.URL+"/api/").Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, refused)
	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://"+host[:len(host)-1], ue.URL)
	s.Len(ue.URL, quote.Limit)
	s.assertNotExposed(err, "over-tok", "/over-limit-cb")
}

func (s *SlackAppsSuite) TestMultiUnwrapWithDirtyOuterTextAndCleanChildrenScrubsOuterText() {
	readErr := multiHidingError{
		msg:  "outer https://user:pass@outer.example/p?tok=outer-tok",
		errs: []error{io.EOF, context.DeadlineExceeded},
	}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Equal("slackapps: apps.manifest.create: outer https://outer.example", err.Error())
	s.Require().ErrorIs(err, io.EOF)
	s.Require().ErrorIs(err, context.DeadlineExceeded)
	s.assertNotExposed(err, "user:pass", "outer-tok")
}

func (s *SlackAppsSuite) TestCleanURLErrorWrappingJoinedDirtyURLErrorScrubsInnerChain() {
	joined := errors.Join(
		io.EOF,
		&url.Error{Op: "Post", URL: "https://user:pass@inner.example/secret-path?tok=inner-tok", Err: io.EOF},
	)
	readErr := &url.Error{Op: "Post", URL: "https://slack.example", Err: joined}

	_, err := s.bodyErrClient(readErr).Create(s.ctx, "xoxe.xoxp-tok", s.manifest(""))

	s.Require().ErrorIs(err, io.EOF)
	var outerUE, innerUE *url.Error
	s.Require().ErrorAs(err, &outerUE)
	s.Require().ErrorAs(outerUE.Err, &innerUE)
	s.Equal("https://inner.example", innerUE.URL)
	s.assertNotExposed(err, "user:pass", "secret-path", "inner-tok")
}

func (s *SlackAppsSuite) TestLongURLErrorCutStopsAtRuneBoundary() {
	prefix := `Post "https://slack.example": `
	pad := strings.Repeat("x", core.DescriptionBytes-len(prefix)-1)
	readErr := &url.Error{Op: "Post", URL: "https://slack.example/api/rotate", Err: errors.New(pad + "ééé")}

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, "test-rune-cut-refresh")

	s.Equal("slackapps: tooling.tokens.rotate: "+prefix+pad, err.Error())
}

func (s *SlackAppsSuite) TestURLErrorHostCutStopsAtRuneBoundary() {
	host := strings.Repeat("a", quote.Limit-len("https://")-1) + "é"
	readErr := &url.Error{Op: "Post", URL: "https://" + host + "/cb?tok=tok", Err: io.EOF}

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, "test-host-cut-refresh")

	var ue *url.Error
	s.Require().ErrorAs(err, &ue)
	s.Equal("https://"+strings.Repeat("a", quote.Limit-len("https://")-1), ue.URL)
}

func (s *SlackAppsSuite) TestRequestBuildErrorRedactsEchoedRefreshToken() {
	refresh := "%yy"
	client := s.clientWith(http.DefaultClient, "https://slack.example/%yy/")

	_, err := client.Rotate(s.ctx, refresh)

	s.Equal(`slackapps: tooling.tokens.rotate: parse "<url>": invalid URL escape "[redacted]"`, err.Error())
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestRoundTripErrorRedactsEchoedRefreshToken() {
	refresh := "test-roundtrip-refresh"
	httpClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("echo " + refresh)
	})}

	_, err := s.clientWith(httpClient, "https://slack.example/api/").Rotate(s.ctx, refresh)

	s.Equal(`slackapps: tooling.tokens.rotate: Post "https://slack.example": echo [redacted]`, err.Error())
	s.assertNotExposed(err, refresh)
}

func (s *SlackAppsSuite) TestLocationHeaderPrefixWithoutTrailingSpaceStaysUnchanged() {
	readErr := errors.New("failed to parse Location header_extra /secret?tok=1")

	_, err := s.bodyErrClient(readErr).Rotate(s.ctx, "test-location-prefix-refresh")

	s.Equal("slackapps: tooling.tokens.rotate: failed to parse Location header_extra /secret?tok=1", err.Error())
}
