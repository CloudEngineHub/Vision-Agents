package oauth2cc_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core/contracttest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
)

// TestOAuth2ClientCredentialsSchemeContract runs the scheme contract against the fake
// provider with client credentials on: the fake's preregistered client supplied, its token
// and revoke endpoints in the manifest, and a clock the contract moves with the fake's.
func TestOAuth2ClientCredentialsSchemeContract(t *testing.T) {
	suite.Run(t, &contracttest.SchemeContract{New: func(t *testing.T, _ *slog.Logger) contracttest.Subject {
		srv := fakeprovider.New(t, fakeprovider.ClientCredentials)
		clock := &clock{now: time.Now()}
		scheme, err := oauth2cc.New(oauth2cc.Config{HTTP: srv.Client(), Now: clock.Now, PublicEndpoint: loopbackOrPublic})
		if err != nil {
			t.Fatal(err)
		}
		return contracttest.Subject{
			Scheme:    scheme,
			Manifest:  manifest(srv),
			Supplied:  map[string]string{oauth2cc.SuppliedClientID: srv.ClientID, oauth2cc.SuppliedClientSecret: srv.ClientSecret},
			Transport: srv.Client().Transport,
			Call:      func() *http.Request { return toolCall(srv) },
			Secrets: func(stored core.StoredCredentials) []string {
				var payload struct {
					AccessToken string `json:"access_token"`
				}
				_ = json.Unmarshal(stored.Payload, &payload)
				return []string{payload.AccessToken, srv.ClientSecret}
			},
			Expire: func() {
				clock.Advance(fakeprovider.AccessTTL)
				srv.Advance(fakeprovider.AccessTTL)
			},
			// The first grant is Complete's; a renewal is every one after it.
			Renewals: func() int { return srv.ClientCredentialsGrants() - 1 },
		}
	}})
}

// OAuth2CCSuite covers what is the client credentials scheme's own: when it asks for a new
// token, what it sends, and what each refusal means.
type OAuth2CCSuite struct {
	suite.Suite
	ctx context.Context
	// now is the clock the scheme reads; tests move it.
	now time.Time
}

func TestOAuth2CCSuite(t *testing.T) {
	suite.Run(t, new(OAuth2CCSuite))
}

func (s *OAuth2CCSuite) SetupTest() {
	s.ctx = context.Background()
	s.now = time.Now()
}

func (s *OAuth2CCSuite) TestBeginIsDoneAndSendsNothing() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	out, err := s.scheme(srv.Client()).Begin(s.ctx, core.BeginInput{Manifest: manifest(srv)})
	s.Require().NoError(err)
	s.True(out.Done)
	s.Empty(out.AuthorizeURL)
	s.Zero(srv.Hits(fakeprovider.PathToken))
}

func (s *OAuth2CCSuite) TestCompleteGetsATokenWithTheSuppliedClientSoAWrongOneFailsAtOnce() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())

	stored := s.complete(srv, scheme, manifest(srv))
	s.Equal(1, srv.ClientCredentialsGrants())
	credential, again, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(stored, again)
	s.Equal(http.StatusOK, s.wrapped(srv, scheme, credential))

	_, _, err = scheme.Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: map[string]string{
		oauth2cc.SuppliedClientID: srv.ClientID, oauth2cc.SuppliedClientSecret: "not-the-secret",
	}})
	s.Equal(core.OutcomeInvalidGrant, s.outcome(err).Kind, "the fake answers 401 invalid_client")
	s.NotContains(err.Error(), "not-the-secret")
}

// AI-990 F36: the access token last issued is named by its fingerprint with its expiry; the
// client secret is not, and there is no refresh token.
func (s *OAuth2CCSuite) TestFingerprintsNameTheAccessTokenAndItsExpiryOnly() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	got, err := scheme.Fingerprints(stored)

	s.Require().NoError(err)
	s.Equal(core.Fingerprint(s.token(stored)), got.Access)
	s.Empty(got.Refresh)
	s.Equal(s.now.Add(fakeprovider.AccessTTL).Unix(), got.AccessExpiresAt.Unix())
	s.True(got.RefreshExpiresAt.IsZero())
	_, err = scheme.Fingerprints(core.StoredCredentials{Scheme: "bearer", Version: 1, Payload: stored.Payload})
	s.Error(err)
}

func (s *OAuth2CCSuite) TestAServerWithoutTheGrantRefusesItAtComplete() {
	srv := fakeprovider.New(s.T())
	_, _, err := s.scheme(srv.Client()).Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: supplied(srv)})
	s.ErrorContains(err, "unsupported_grant_type")
}

func (s *OAuth2CCSuite) TestATokenIsHandedOutAsStoredUntilItIsInsideTheMargin() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	s.now = s.now.Add(fakeprovider.AccessTTL - 61*time.Second)
	_, again, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(stored, again)
	s.Equal(1, srv.ClientCredentialsGrants(), "outside the one-minute margin nothing is asked for")
}

func (s *OAuth2CCSuite) TestATokenInsideTheMarginIsReplacedWithTheSameClient() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	s.now = s.now.Add(fakeprovider.AccessTTL - 59*time.Second)
	credential, renewed, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.True(s.token(stored) != s.token(renewed), "a new token")
	s.Equal(s.now.Add(fakeprovider.AccessTTL).Unix(), credential.ExpiresAt.Unix())
	s.Equal(http.StatusOK, s.wrapped(srv, scheme, credential))

	again, _, err := scheme.Retrieve(s.ctx, renewed, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants(), "the new token is handed out until it is due in turn")
	s.True(s.token(renewed) == s.secretToken(again))
}

func (s *OAuth2CCSuite) TestATokenPastItsExpiryIsNeverHandedOut() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	s.now = s.now.Add(fakeprovider.AccessTTL + time.Hour)
	srv.Advance(fakeprovider.AccessTTL + time.Hour)
	credential, renewed, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.True(s.token(stored) != s.token(renewed))
	s.True(credential.ExpiresAt.After(s.now))
	s.Equal(http.StatusOK, s.wrapped(srv, scheme, credential), "the fake refuses the expired one")
}

func (s *OAuth2CCSuite) TestATokenThatExpiresBeforeValidUntilIsReplacedOutsideTheMargin() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	before, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)

	s.now = before.ExpiresAt.Add(-10 * time.Minute)
	credential, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{ValidUntil: before.ExpiresAt})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.True(credential.ExpiresAt.After(before.ExpiresAt), "the new token outlives the call")
}

func (s *OAuth2CCSuite) TestATokenTheProviderRefusedIsReplacedWhateverItsExpiry() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	_, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(1, srv.ClientCredentialsGrants(), "the token from Complete is still valid")

	_, renewed, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{Refused: true})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.NotEqual(stored, renewed)
}

func (s *OAuth2CCSuite) TestATokenThatOutlivesValidUntilIsNotReplaced() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	before, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)

	s.now = before.ExpiresAt.Add(-10 * time.Minute)
	_, again, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{ValidUntil: before.ExpiresAt.Add(-time.Second)})
	s.Require().NoError(err)
	s.Equal(stored, again)
	s.Equal(1, srv.ClientCredentialsGrants())
}

// A token response without expires_in (RFC 6749 section 5.1 only RECOMMENDS it, and
// Salesforce sends none) lives the manifest's refresh.access_ttl, and is replaced inside the
// margin before that ends, though the provider would take it longer.
func (s *OAuth2CCSuite) TestATokenWithoutExpiresInIsReplacedBeforeTheManifestsAccessTTLEnds() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials, fakeprovider.NoExpiresIn)
	scheme := s.scheme(srv.Client())
	m := manifest(srv)
	m.Refresh.AccessTTL = core.Duration(15 * time.Minute)
	stored := s.complete(srv, scheme, m)
	credential, _, err := scheme.Retrieve(s.ctx, stored, m, core.RetrieveOptions{})
	s.Require().NoError(err)
	s.WithinDuration(s.now.Add(15*time.Minute), credential.ExpiresAt, 0)

	s.now = s.now.Add(15*time.Minute - 61*time.Second)
	_, again, err := scheme.Retrieve(s.ctx, stored, m, core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(stored, again, "outside the margin of the access_ttl")

	s.now = s.now.Add(2 * time.Second)
	renewed, next, err := scheme.Retrieve(s.ctx, stored, m, core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.True(s.token(stored) != s.token(next))
	s.WithinDuration(s.now.Add(15*time.Minute), renewed.ExpiresAt, 0)
}

// A call that outlives the access_ttl gets a new token for it, even with the margin far off.
func (s *OAuth2CCSuite) TestATokenWithoutExpiresInIsReplacedWhenValidUntilOutlivesTheAccessTTL() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials, fakeprovider.NoExpiresIn)
	scheme := s.scheme(srv.Client())
	m := manifest(srv)
	m.Refresh.AccessTTL = core.Duration(15 * time.Minute)
	stored := s.complete(srv, scheme, m)

	s.now = s.now.Add(5 * time.Minute)
	credential, _, err := scheme.Retrieve(s.ctx, stored, m, core.RetrieveOptions{ValidUntil: s.now.Add(12 * time.Minute)})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.WithinDuration(s.now.Add(15*time.Minute), credential.ExpiresAt, 0)
}

// With neither expires_in nor refresh.access_ttl a token would be handed out until the
// provider ends it, and then never renewed. Complete refuses it, so nothing is connected.
func (s *OAuth2CCSuite) TestATokenWithNoKnownLifetimeIsRefusedAtComplete() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials, fakeprovider.NoExpiresIn)
	_, _, err := s.scheme(srv.Client()).Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: supplied(srv)})
	s.ErrorIs(err, oauth2cc.ErrNoLifetime)
	s.ErrorContains(err, "refresh.access_ttl")
}

// Stored credentials without an expiry (none are written now) are due at once.
func (s *OAuth2CCSuite) TestAStoredTokenWithoutAnExpiryIsReplacedAtOnce() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	var payload map[string]any
	s.Require().NoError(json.Unmarshal(stored.Payload, &payload))
	delete(payload, "expires_at")
	raw, err := json.Marshal(payload)
	s.Require().NoError(err)
	stored.Payload = raw

	credential, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(2, srv.ClientCredentialsGrants())
	s.False(credential.ExpiresAt.IsZero())
}

// A client credentials request spends nothing (no refresh token, RFC 6749 section 4.4.3),
// so there is nothing for the resolver's checkpoint to guard.
func (s *OAuth2CCSuite) TestReplacingATokenNeverCheckpoints() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	s.now = s.now.Add(fakeprovider.AccessTTL)
	checkpoints := 0
	_, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{Checkpoint: func() error {
		checkpoints++
		return nil
	}})
	s.Require().NoError(err)
	s.Zero(checkpoints)
	s.Equal(2, srv.ClientCredentialsGrants())
}

// RFC 6749 section 2.3.1: client_secret_basic, the method every server must support, is the
// default; the secret travels in the Authorization header, never in the URL or the body.
func (s *OAuth2CCSuite) TestTheSecretGoesInTheAuthorizationHeaderOnly() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	sent := &recorder{next: srv.Client().Transport}
	scheme := s.scheme(&http.Client{Transport: sent})
	s.complete(srv, scheme, manifest(srv))

	requests := sent.all()
	s.Require().Len(requests, 1)
	s.Equal(srv.URL+fakeprovider.PathToken, requests[0].url)
	s.Equal(url.Values{"grant_type": {"client_credentials"}}, requests[0].form, "no secret, no client_id, no scope")
	id, secret, ok := requests[0].basic()
	s.True(ok)
	s.True(id == url.QueryEscape(srv.ClientID) && secret == url.QueryEscape(srv.ClientSecret), "RFC 6749 section 2.3.1 form-encodes both")
}

func (s *OAuth2CCSuite) TestClientSecretPostPutsTheSecretInTheBodyNotTheURL() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	sent := &recorder{next: srv.Client().Transport}
	scheme := s.scheme(&http.Client{Transport: sent})
	m := manifest(srv)
	m.Client.AuthMethod = core.AuthClientSecretPost
	s.complete(srv, scheme, m)

	requests := sent.all()
	s.Require().Len(requests, 1)
	s.NotContains(requests[0].url, srv.ClientSecret)
	s.True(requests[0].form.Get("client_secret") == srv.ClientSecret)
	_, _, ok := requests[0].basic()
	s.False(ok)
}

func (s *OAuth2CCSuite) TestAMethodWithoutASecretIsRefusedAtBegin() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	for _, method := range []core.ClientAuthMethod{core.AuthNone, core.AuthPrivateKeyJWT, core.AuthTLSClientAuth} {
		m := manifest(srv)
		m.Client.AuthMethod = method
		_, err := s.scheme(srv.Client()).Begin(s.ctx, core.BeginInput{Manifest: m})
		s.ErrorContains(err, "is not one this scheme sends", method)
	}
}

func (s *OAuth2CCSuite) TestAManifestWithoutATokenEndpointIsRefusedAtBegin() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	m := manifest(srv)
	delete(m.Endpoints, "token")
	_, err := s.scheme(srv.Client()).Begin(s.ctx, core.BeginInput{Manifest: m})
	s.ErrorContains(err, "has no endpoints.token")
}

// RFC 6749 Appendix A.1, A.2: an id and a secret are VSCHAR, and section 4.4 needs both.
func (s *OAuth2CCSuite) TestAClientRFC6749CannotSendIsRefusedWithoutQuotingIt() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	for _, client := range []map[string]string{
		{oauth2cc.SuppliedClientID: srv.ClientID},
		{oauth2cc.SuppliedClientSecret: srv.ClientSecret},
		{oauth2cc.SuppliedClientID: srv.ClientID, oauth2cc.SuppliedClientSecret: srv.ClientSecret + "\n"},
		{oauth2cc.SuppliedClientID: "idé", oauth2cc.SuppliedClientSecret: srv.ClientSecret},
	} {
		_, _, err := s.scheme(srv.Client()).Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: client})
		s.ErrorContains(err, "values.client_")
		s.NotContains(err.Error(), srv.ClientSecret)
	}
	s.Zero(srv.Hits(fakeprovider.PathToken))
}

func (s *OAuth2CCSuite) TestASuppliedValueItDoesNotTakeIsRefused() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	in := supplied(srv)
	in["api_key"] = srv.ClientSecret
	_, _, err := s.scheme(srv.Client()).Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: in})
	s.EqualError(err, `values must not contain the key "api_key": use "client_id" and "client_secret"`)
	s.NotContains(err.Error(), srv.ClientSecret)
}

// A secret rotated at the provider makes the stored client useless: only new client
// credentials help, so the resolver moves the connection to needs_reauthorization.
func (s *OAuth2CCSuite) TestARefusedClientIsInvalidGrant() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.withSecret(s.complete(srv, scheme, manifest(srv)), "rotated-at-the-provider")

	s.now = s.now.Add(fakeprovider.AccessTTL)
	_, _, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Equal(core.OutcomeInvalidGrant, s.outcome(err).Kind)
	s.NotContains(err.Error(), "rotated-at-the-provider")
}

// The contract reads every log line for secrets on the paths it walks, none of which is a
// refusal; this one is. slog's default is where a stray line would go, written by both
// handlers, since the JSON one marshals a value and the text one formats it.
func (s *OAuth2CCSuite) TestARefusedClientLeavesItsSecretOutOfEveryLogLine() {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewMultiHandler(slog.NewJSONHandler(&logs, nil), slog.NewTextHandler(&logs, nil))))
	defer slog.SetDefault(previous)
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.withSecret(s.complete(srv, scheme, manifest(srv)), "rotated-at-the-provider")

	_, _, err := scheme.Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: map[string]string{
		oauth2cc.SuppliedClientID: srv.ClientID, oauth2cc.SuppliedClientSecret: "not-the-secret",
	}})
	s.Require().Error(err)
	s.now = s.now.Add(fakeprovider.AccessTTL)
	_, _, err = scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Require().Error(err)
	for _, secret := range []string{srv.ClientSecret, "not-the-secret", "rotated-at-the-provider"} {
		s.NotContains(logs.String(), secret)
	}
}

// A token endpoint or a revocation endpoint answering with the client secret, or the token to
// revoke, as its error member leaves it out of the error a caller logs and of the outcome's
// code (AI-1649).
func (s *OAuth2CCSuite) TestAnErrorMemberEchoingWhatTheRequestCarriedQuotesNoSecret() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	s.Require().NoError(json.Unmarshal(stored.Payload, &payload))
	s.Require().NotEmpty(payload.AccessToken)
	srv.Use(fakeprovider.ClientCredentials, fakeprovider.EchoedErrorCode)

	revoked := scheme.Revoke(s.ctx, stored, manifest(srv))
	s.now = s.now.Add(fakeprovider.AccessTTL)
	_, _, minted := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})

	s.Require().Error(revoked)
	s.Require().Error(minted)
	s.Equal("[redacted]", s.outcome(minted).Code)
	for _, err := range []error{revoked, minted} {
		s.NotContains(err.Error(), payload.AccessToken)
		s.NotContains(err.Error(), srv.ClientSecret)
		s.Contains(err.Error(), "HTTP 400: [redacted]")
	}
}

// RFC 6749 section 5.2's codes for a client the server refuses, Salesforce's spelling of
// one, a 401 (which section 5.2 lets a server answer invalid_client with) and invalid_grant:
// the client is the whole grant here, so only new client credentials help.
func (s *OAuth2CCSuite) TestEachAnswerThatRefusesTheClientIsInvalidGrant() {
	for name, answer := range map[string]answer{
		"invalid_client":                 {status: 401, body: `{"error":"invalid_client"}`},
		"unauthorized_client":            {status: 400, body: `{"error":"unauthorized_client"}`},
		"Salesforce's invalid_client_id": {status: 400, body: `{"error":"invalid_client_id","error_description":"client identifier invalid"}`},
		"a bare 401":                     {status: 401},
		"invalid_grant":                  {status: 400, body: `{"error":"invalid_grant"}`},
	} {
		s.Equal(core.Outcome{Kind: core.OutcomeInvalidGrant}, s.refusedWith(answer), name)
	}
}

// TestARefusalKeepsTheProvidersCodeAndDescriptionWithoutTheSecret: the code and the
// description are for the resolver's log line (AI-1245), the client secret the description
// echoes redacted and its URL kept to the host.
func (s *OAuth2CCSuite) TestARefusalKeepsTheProvidersCodeAndDescriptionWithoutTheSecret() {
	outcome := s.described(answer{status: 400, body: `{"error":"invalid_client_id",` +
		`"error_description":"client secret sec-ret-9 is not valid, see https://idp.example/clients?client_secret=sec-ret-9"}`,
		secret: "sec-ret-9"})

	s.Equal(core.Outcome{Kind: core.OutcomeInvalidGrant, Code: "invalid_client_id",
		Description: "client secret [redacted] is not valid, see https://idp.example"}, outcome)
}

// A refresh that may have taken effect is Uncertain, since it may have spent a rotating
// refresh token. A client credentials request spends nothing, so the same answers, and any
// other refusal, are Transient: a later request may get a token.
func (s *OAuth2CCSuite) TestEachAnswerThatGaveNoTokenAndSpentNothingIsTransient() {
	for name, answer := range map[string]answer{
		"a 500 (RFC 9110 section 15.6.1)":                      {status: 500, body: `{"error":"server_error"}`},
		"a 502 (RFC 9110 section 15.6.3)":                      {status: 502},
		"a 503 (RFC 9110 section 15.6.4)":                      {status: 503},
		"an error member at 200 (RFC 6749 section 5.2)":        {status: 200, body: `{"error":"invalid_scope"}`},
		"a 200 without an access_token (RFC 6749 section 5.1)": {status: 200, body: `{"token_type":"Bearer"}`},
		"a bare 400":             {status: 400},
		"unsupported_grant_type": {status: 400, body: `{"error":"unsupported_grant_type"}`},
	} {
		s.Equal(core.Outcome{Kind: core.OutcomeTransient}, s.refusedWith(answer), name)
	}
}

// RFC 6585 section 4 for 429, RFC 9110 section 10.2.3 for Retry-After in delay-seconds.
func (s *OAuth2CCSuite) TestA429IsRateLimitedWithItsRetryAfter() {
	s.Equal(core.Outcome{Kind: core.OutcomeRateLimited, RetryAfter: 30 * time.Second},
		s.refusedWith(answer{status: 429, header: http.Header{"Retry-After": {"30"}}}))
}

func (s *OAuth2CCSuite) TestALostAnswerIsTransientSinceARetrySpendsNothing() {
	provider := s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	_, _, err := s.scheme(provider.Client()).Complete(s.ctx, core.CompleteInput{Manifest: at(provider.URL), Supplied: map[string]string{
		oauth2cc.SuppliedClientID: "client", oauth2cc.SuppliedClientSecret: "secret",
	}})
	s.Equal(core.OutcomeTransient, s.outcome(err).Kind)
}

// With its context live, a token answer that fails to read is Transient and no network
// failure, so PUT credentials still answers 400 "try again later". An empty 200 is no token.
func (s *OAuth2CCSuite) TestATokenAnswerThatFailsInTimeIsTheProvidersFault() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	for _, row := range []struct {
		body func() io.Reader
		text string
	}{
		{unreadable, "transient: oauth2cc: token: the router cannot read the answer of the provider"},
		{empty, "transient: oauth2cc: token: HTTP 200 without a readable access_token"},
	} {
		client := s.answeringAt(srv, fakeprovider.PathToken, row.body, false)

		_, _, err := s.scheme(client).Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: supplied(srv)})

		s.Equal(row.text, err.Error())
		s.Equal(core.OutcomeTransient, s.outcome(err).Kind, row.text)
		_, network := errors.AsType[net.Error](err)
		s.False(network, row.text)
	}
}

// With its context live, a revocation answer that fails to read is no network failure. An
// empty 200 revokes.
func (s *OAuth2CCSuite) TestARevocationAnswerThatFailsInTimeIsTheProvidersFault() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	client := s.answeringAt(srv, fakeprovider.PathRevoke, unreadable, false)
	scheme := s.scheme(client)
	stored := s.complete(srv, scheme, manifest(srv))

	err := scheme.Revoke(s.ctx, stored, manifest(srv))

	s.Equal("uncertain: oauth2cc: revoke: the router cannot read the answer of the provider", err.Error())
	_, network := errors.AsType[net.Error](err)
	s.False(network)

	client = s.answeringAt(srv, fakeprovider.PathRevoke, empty, false)
	s.NoError(s.scheme(client).Revoke(s.ctx, stored, manifest(srv)))
}

// A token answer that fails to read once the caller's deadline has passed names the deadline,
// as oauth2_code's token answers do.
func (s *OAuth2CCSuite) TestAnUnreadableTokenAnswerAfterTheDeadlineNamesTheDeadline() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	client := s.answeringAt(srv, fakeprovider.PathToken, unreadable, true)
	ctx, cancel := context.WithTimeout(s.ctx, 100*time.Millisecond)
	defer cancel()

	_, _, err := s.scheme(client).Complete(ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: supplied(srv)})

	s.Equal("transient: oauth2cc: token: context deadline exceeded: the router cannot read the answer of the provider", err.Error())
	s.ErrorIs(err, context.DeadlineExceeded)
	_, network := errors.AsType[net.Error](err)
	s.True(network, "PUT credentials answers it as a request cut before any answer")
}

func (s *OAuth2CCSuite) TestAFailedReplacementBeforeExpiryHandsOutTheValidToken() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	srv.Use(fakeprovider.ClientCredentials, fakeprovider.Unavailable)
	s.now = s.now.Add(fakeprovider.AccessTTL - 30*time.Second)
	credential, renewed, err := scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Equal(core.OutcomeTransient, s.outcome(err).Kind)
	s.Equal(core.StoredCredentials{}, renewed)
	s.Equal(http.StatusOK, s.wrapped(srv, scheme, credential), "the old token still works")

	s.now = s.now.Add(time.Minute)
	credential, _, err = scheme.Retrieve(s.ctx, stored, manifest(srv), core.RetrieveOptions{})
	s.Error(err)
	s.Empty(credential.Scheme, "past expiry there is no token to hand out")
}

func (s *OAuth2CCSuite) TestATokenEndpointThatIsNotPublicIsRefusedBeforeTheSecretLeaves() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme, err := oauth2cc.New(oauth2cc.Config{HTTP: srv.Client(), Now: s.clock})
	s.Require().NoError(err)
	_, _, err = scheme.Complete(s.ctx, core.CompleteInput{Manifest: manifest(srv), Supplied: supplied(srv)})
	s.Equal(core.OutcomeTransient, s.outcome(err).Kind, "nothing was sent, so nothing changed")
	s.Zero(srv.Hits(fakeprovider.PathToken))
}

func (s *OAuth2CCSuite) TestATokenEndpointThatIsNotPublicIsRefusedAsOneThatDoesNotResolve() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme, err := oauth2cc.New(oauth2cc.Config{HTTP: srv.Client(), Now: s.clock})
	s.Require().NoError(err)
	for endpoint, cause := range map[string]string{
		"https://tokens.invalid/token": "egress: endpoint host could not be resolved",
		"https://localhost/token":      "egress: endpoint host resolved to a non-public address",
		"https://10.0.0.1/token":       "egress: endpoint host is not publicly routable",
		"https://10.0.0.1/a?key=k-1":   "egress: endpoint host is not publicly routable",
	} {
		m := manifest(srv)
		m.Endpoints["token"] = endpoint
		_, _, err = scheme.Complete(s.ctx, core.CompleteInput{Manifest: m, Supplied: supplied(srv)})
		before := `transient: oauth2cc: token: oauth2code: the request was not sent: the endpoint "`
		after := `" must be an https URL of a public host that has a DNS record`
		s.EqualError(err, before+endpoint+after)
		host := strings.Join(strings.SplitN(endpoint, "/", 4)[:3], "/")
		s.Equal(before+host+after+": "+cause, core.LoggedError(err), "the log says why, and names the host alone")
	}
}

func (s *OAuth2CCSuite) TestRevokeWithNoEndpointSaysSoAndSendsNothing() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))
	m := manifest(srv)
	delete(m.Endpoints, "revoke")

	s.ErrorIs(scheme.Revoke(s.ctx, stored, m), oauth2cc.ErrNoRevocationEndpoint)
	s.Zero(srv.Hits(fakeprovider.PathRevoke))
}

func (s *OAuth2CCSuite) TestRevokingAnAccessTokenTheProviderDoesNotRevokeSaysSo() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials, fakeprovider.AccessTokenNotRevocable)
	scheme := s.scheme(srv.Client())
	stored := s.complete(srv, scheme, manifest(srv))

	s.ErrorIs(scheme.Revoke(s.ctx, stored, manifest(srv)), oauth2cc.ErrTokenTypeNotRevocable)
}

func (s *OAuth2CCSuite) revokeWith(srv *fakeprovider.Server, status int, body string) (*oauth2cc.Scheme, core.StoredCredentials, core.ResolvedManifest) {
	base := s.scheme(srv.Client())
	stored := s.complete(srv, base, manifest(srv))
	revoker := s.answering(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	m := manifest(srv)
	m.Endpoints["revoke"] = revoker.URL + fakeprovider.PathRevoke
	return s.scheme(revoker.Client()), stored, m
}

func (s *OAuth2CCSuite) TestRevokeAcceptsHTTP200WithoutJSONError() {
	for name, body := range map[string]string{
		"empty body":            "",
		"whitespace only":       "   \n",
		"plain text":            "ok",
		"json null":             "null",
		"json array":            "[]",
		"empty object":          "{}",
		"ok true":               `{"ok":true}`,
		"ok true empty error":   `{"ok":true,"error":""}`,
		"ok string false":       `{"ok":"false"}`,
		"bool false error":      `{"error":false}`,
		"null error alone":      `{"error":null}`,
		"whitespace error only": `{"error":"   "}`,
	} {
		srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
		scheme, stored, m := s.revokeWith(srv, http.StatusOK, body)
		s.NoError(scheme.Revoke(s.ctx, stored, m), name)
	}
}

func (s *OAuth2CCSuite) TestRevokeFailsOnHTTP200JSONErrorsAndBareRefusals() {
	const okFalseCode = "ok_false"
	for name, row := range map[string]struct {
		status int
		body   string
		kind   core.OutcomeKind
		code   string
	}{
		"ok false with invalid_auth":  {status: http.StatusOK, body: `{"ok":false,"error":"invalid_auth"}`, kind: core.OutcomeInvalidGrant, code: "invalid_auth"},
		"ok false alone":              {status: http.StatusOK, body: `{"ok":false}`, kind: core.OutcomeTransient, code: okFalseCode},
		"ok false with empty error":   {status: http.StatusOK, body: `{"ok":false,"error":""}`, kind: core.OutcomeTransient, code: okFalseCode},
		"ok false with numeric error": {status: http.StatusOK, body: `{"ok":false,"error":123}`, kind: core.OutcomeTransient, code: okFalseCode},
		"ok false with spaces error":  {status: http.StatusOK, body: `{"ok":false,"error":"   "}`, kind: core.OutcomeTransient, code: okFalseCode},
		"object error alone":          {status: http.StatusOK, body: `{"error":{"reason":"bad"}}`, kind: core.OutcomeTransient, code: okFalseCode},
		"numeric error alone":         {status: http.StatusOK, body: `{"error":123}`, kind: core.OutcomeTransient, code: okFalseCode},
		"array error alone":           {status: http.StatusOK, body: `{"error":["bad"]}`, kind: core.OutcomeTransient, code: okFalseCode},
		"bool true error alone":       {status: http.StatusOK, body: `{"error":true}`, kind: core.OutcomeTransient, code: okFalseCode},
		"error invalid_auth alone":    {status: http.StatusOK, body: `{"error":"invalid_auth"}`, kind: core.OutcomeInvalidGrant, code: "invalid_auth"},
		"ok true with error":          {status: http.StatusOK, body: `{"ok":true,"error":"invalid_auth"}`, kind: core.OutcomeInvalidGrant, code: "invalid_auth"},
		"trimmed custom error":        {status: http.StatusOK, body: `{"error":"  custom_error  "}`, kind: core.OutcomeTransient, code: "custom_error"},
		"non-200 ok false alone":      {status: http.StatusBadRequest, body: `{"ok":false}`, kind: core.OutcomeTransient, code: okFalseCode},
		"bare 404 keeps empty code":   {status: http.StatusNotFound, body: "", kind: core.OutcomeTransient, code: ""},
	} {
		srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
		scheme, stored, m := s.revokeWith(srv, row.status, row.body)
		err := scheme.Revoke(s.ctx, stored, m)
		s.Require().Error(err, name)
		s.Equal(row.kind, s.outcome(err).Kind, name)
		tokErr, ok := errors.AsType[*oauth2code.TokenError](err)
		s.Require().True(ok, name)
		s.Equal(row.status, tokErr.Status, name)
		s.Equal(row.code, tokErr.Code, name)
	}
}

func (s *OAuth2CCSuite) TestRevokeRedactsAccessTokenAndClientSecretOnHTTP200Error() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	base := s.scheme(srv.Client())
	stored := s.complete(srv, base, manifest(srv))
	token := s.token(stored)
	revoker := s.answering(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"ok":false,"error":"%s %s"}`, token, srv.ClientSecret)
	})
	m := manifest(srv)
	m.Endpoints["revoke"] = revoker.URL + fakeprovider.PathRevoke
	err := s.scheme(revoker.Client()).Revoke(s.ctx, stored, m)
	s.Require().Error(err)
	s.Equal(core.OutcomeTransient, s.outcome(err).Kind)
	s.NotContains(err.Error(), token)
	s.NotContains(err.Error(), srv.ClientSecret)
	tokErr, ok := errors.AsType[*oauth2code.TokenError](err)
	s.Require().True(ok)
	s.Equal(http.StatusOK, tokErr.Status)
	s.Equal("[redacted] [redacted]", tokErr.Code)
}

func (s *OAuth2CCSuite) TestRevokeRedactsMixedCasePercentEscapedSecretsOnHTTP200Error() {
	const accessToken = "at/a+b=c&d"
	const clientSecret = "tok/a+b=c&d"
	mixPlusCase := func(v string) string {
		return strings.ReplaceAll(url.QueryEscape(v), "%2B", "%2b")
	}
	echoedSecret := mixPlusCase(clientSecret)
	echoedToken := mixPlusCase(accessToken)
	provider := s.answering(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == fakeprovider.PathRevoke {
			_, _ = fmt.Fprintf(w, `{"ok":false,"error":"refused: %s %s"}`, echoedSecret, echoedToken)
			return
		}
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, accessToken)
	})
	m := at(provider.URL)
	m.Endpoints["revoke"] = provider.URL + fakeprovider.PathRevoke
	scheme := s.scheme(provider.Client())
	stored, _, err := scheme.Complete(s.ctx, core.CompleteInput{
		Manifest: m,
		Supplied: map[string]string{oauth2cc.SuppliedClientID: "mixed-case-client", oauth2cc.SuppliedClientSecret: clientSecret},
	})
	s.Require().NoError(err)

	err = scheme.Revoke(s.ctx, stored, m)
	s.Require().Error(err)
	s.Equal(core.OutcomeTransient, s.outcome(err).Kind)
	s.NotContains(core.LoggedError(err), echoedSecret)
	s.NotContains(core.LoggedError(err), echoedToken)
	tokErr, ok := errors.AsType[*oauth2code.TokenError](err)
	s.Require().True(ok)
	s.Equal(http.StatusOK, tokErr.Status)
	s.Equal("refused: [redacted] [redacted]", tokErr.Code)
}

func (s *OAuth2CCSuite) TestRevokeReturnsErrTokenTypeNotRevocableOnUnsupportedTokenType() {
	for status, body := range map[int]string{
		http.StatusOK:         `{"ok":false,"error":"unsupported_token_type"}`,
		http.StatusBadRequest: `{"error":"  unsupported_token_type  "}`,
	} {
		srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
		scheme, stored, m := s.revokeWith(srv, status, body)
		err := scheme.Revoke(s.ctx, stored, m)
		s.ErrorIs(err, oauth2cc.ErrTokenTypeNotRevocable)
		s.EqualError(err, fmt.Sprintf("oauth2cc: the provider does not revoke access tokens (HTTP %d)", status))
		var failed *core.OutcomeError
		s.False(errors.As(err, &failed))
	}
}

func (s *OAuth2CCSuite) TestRevokeAndMintTransportErrorsRedactURLsAndKeepPrefix() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	stored := s.complete(srv, s.scheme(srv.Client()), manifest(srv))
	m := manifest(srv)
	m.Endpoints["revoke"] = srv.URL + "/revoke/secret-seg?tok=secret-val"
	m.Endpoints["token"] = srv.URL + "/token/secret-seg?tok=secret-val"
	failing := s.scheme(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.EOF
	})})

	revoked := failing.Revoke(s.ctx, stored, m)
	s.Require().Error(revoked)
	s.Equal(core.OutcomeTransient, s.outcome(revoked).Kind)
	s.Equal(fmt.Sprintf(`transient: oauth2cc: revoke: oauth2code: the request was not sent: Post %q: EOF`, srv.URL), core.LoggedError(revoked))

	s.now = s.now.Add(fakeprovider.AccessTTL)
	_, _, minted := failing.Retrieve(s.ctx, stored, m, core.RetrieveOptions{})
	s.Require().Error(minted)
	s.Equal(core.OutcomeTransient, s.outcome(minted).Kind)
	s.Equal(fmt.Sprintf(`transient: oauth2cc: token: oauth2code: the request was not sent: Post %q: EOF`, srv.URL), core.LoggedError(minted))
}

func (s *OAuth2CCSuite) TestRevokeRedirectRefusalRedactsLocationAndKeepsPrefix() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	stored := s.complete(srv, s.scheme(srv.Client()), manifest(srv))
	redirect := s.answering(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://redirect.example/cb/redir-secret?code=redir-tok")
		w.WriteHeader(http.StatusFound)
	})
	m := manifest(srv)
	m.Endpoints["revoke"] = redirect.URL + "/revoke/secret-seg?tok=secret-val"
	client := redirect.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }

	err := s.scheme(client).Revoke(s.ctx, stored, m)
	s.Require().Error(err)
	s.Equal(core.OutcomeUncertain, s.outcome(err).Kind)
	s.Equal(`uncertain: oauth2cc: revoke: Post "https://redirect.example": redirect refused`, core.LoggedError(err))
}

// The Salesforce manifest at revision 4, with every endpoint pointed at the fake. A connection is made
// from the client alone, and its account id is the identity URL in the token response. Tokens
// come from the org's My Domain with no resource, because Salesforce refuses the grant on the
// login host and with a resource.
func (s *OAuth2CCSuite) TestTheSalesforceManifestConnectsWithoutABrowser() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientCredentials, fakeprovider.IdentityURL, fakeprovider.NoExpiresIn)
	sent := &recorder{next: srv.Client().Transport}
	scheme := s.scheme(&http.Client{Transport: sent})
	resolved := salesforce(s.T(), map[string]string{"my_domain": "acme.my.salesforce.com"})
	s.Equal(map[string]string{
		"token":  "https://acme.my.salesforce.com/services/oauth2/token",
		"revoke": "https://acme.my.salesforce.com/services/oauth2/revoke",
		"mcp":    "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all",
	}, resolved.Endpoints)
	resolved.Endpoints = fake(s.T(), srv, resolved.Endpoints)

	out, err := scheme.Begin(s.ctx, core.BeginInput{Manifest: resolved})
	s.Require().NoError(err)
	s.Require().True(out.Done)
	stored, account, err := scheme.Complete(s.ctx, core.CompleteInput{Manifest: resolved, Supplied: supplied(srv)})
	s.Require().NoError(err)
	s.Equal(srv.IdentityURL, account.AccountID)

	requests := sent.all()
	s.Require().Len(requests, 1, "one token request and no authorize")
	s.Equal(url.Values{"grant_type": {"client_credentials"}}, requests[0].form)
	credential, _, err := scheme.Retrieve(s.ctx, stored, resolved, core.RetrieveOptions{})
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.wrapped(srv, scheme, credential))
	s.WithinDuration(s.now.Add(15*time.Minute), credential.ExpiresAt, 0, "no expires_in, so the manifest's access_ttl")
}

func (s *OAuth2CCSuite) TestTheSalesforceSandboxGetsItsTokenFromItsMyDomain() {
	resolved := salesforce(s.T(), map[string]string{"environment": "sandbox", "my_domain": "acme--uat.sandbox.my.salesforce.com"})
	s.Equal(map[string]string{
		"token":  "https://acme--uat.sandbox.my.salesforce.com/services/oauth2/token",
		"revoke": "https://acme--uat.sandbox.my.salesforce.com/services/oauth2/revoke",
		"mcp":    "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all",
	}, resolved.Endpoints)
}

// The router sends the client's secret to the My Domain, so the manifest takes only a host under
// my.salesforce.com, in the production or the sandbox form.
func (s *OAuth2CCSuite) TestTheSalesforceManifestTakesOnlyAMyDomain() {
	m := salesforceManifest(s.T())
	for _, value := range []string{"", "evil.example.com", "acme.my.salesforce.com.evil.example", "acme.my.salesforce.com/x",
		"acme.my.salesforce.com:8443", "user@acme.my.salesforce.com", "https://acme.my.salesforce.com", "127.0.0.1",
		".my.salesforce.com", "-acme.my.salesforce.com", "acme.my.salesforce.com.", "acme.evil.my.salesforce.com",
		"acme.sandbox.my.salesforce.com.evil.example", "acme.my.salesforce.com\n", "acme.my-salesforce.com",
		"acme-.my.salesforce.com", "acme-.sandbox.my.salesforce.com", strings.Repeat("a", 64) + ".my.salesforce.com",
		strings.Repeat("a", 64) + ".develop.my.salesforce.com", "acme.other.my.salesforce.com", "acme.sandbox.develop.my.salesforce.com"} {
		_, err := m.Resolve(oauth2cc.Name, map[string]string{"my_domain": value}, nil)
		s.EqualError(err, `inputs.my_domain must match the pattern "[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\\.(sandbox|develop|scratch|demo|patch|trailblaze|free))?\\.my\\.salesforce\\.com"`, value)
	}
}

// Every host form in the sfdx-core list the manifest cites is taken, so a real org can connect:
// production, a sandbox, and a developer, scratch, demo, patch, trailblaze or free org, with a
// first label from one character to the 63 a DNS label holds.
func (s *OAuth2CCSuite) TestTheSalesforceManifestTakesEveryFormOfAMyDomain() {
	m := salesforceManifest(s.T())
	for _, value := range []string{"a.my.salesforce.com", "acme.my.salesforce.com", "acme-uat.my.salesforce.com",
		"acme--uat.sandbox.my.salesforce.com", "acme.develop.my.salesforce.com", "acme.scratch.my.salesforce.com",
		"acme.demo.my.salesforce.com", "acme.patch.my.salesforce.com", "acme.trailblaze.my.salesforce.com",
		"acme.free.my.salesforce.com", strings.Repeat("a", 63) + ".my.salesforce.com",
		"a" + strings.Repeat("-", 61) + "a.sandbox.my.salesforce.com"} {
		resolved, err := m.Resolve(oauth2cc.Name, map[string]string{"my_domain": value}, nil)
		s.Require().NoError(err, value)
		s.Equal("https://"+value+"/services/oauth2/token", resolved.Endpoints["token"], value)
	}
}

// Every byte at each place of a My Domain: only letters, digits and an inner hyphen fill the
// first label, and the dots of the fixed parts are dots.
func (s *OAuth2CCSuite) TestEveryByteOfAMyDomain() {
	m := salesforceManifest(s.T())
	alnum := func(c string) bool {
		return len(c) == 1 && (c[0] >= 'a' && c[0] <= 'z' || c[0] >= 'A' && c[0] <= 'Z' || c[0] >= '0' && c[0] <= '9')
	}
	for b := 0; b < 256; b++ {
		c := string([]byte{byte(b)})
		for value, want := range map[string]bool{
			c + "acme.my.salesforce.com":             alnum(c),
			"ac" + c + "me.my.salesforce.com":        alnum(c) || c == "-",
			"acme" + c + ".my.salesforce.com":        alnum(c),
			"acme" + c + "my.salesforce.com":         c == ".",
			"acme.my" + c + "salesforce.com":         c == ".",
			"acme.my.salesforce" + c + "com":         c == ".",
			"acme" + c + "sandbox.my.salesforce.com": alnum(c) || c == "-" || c == ".",
		} {
			_, err := m.Resolve(oauth2cc.Name, map[string]string{"my_domain": value}, nil)
			s.Equal(want, err == nil, "%q", value)
		}
	}
	for value, want := range map[string]bool{"ACME.my.salesforce.com": true, "Acme--UAT.sandbox.my.salesforce.com": true} {
		_, err := m.Resolve(oauth2cc.Name, map[string]string{"my_domain": value}, nil)
		s.Equal(want, err == nil, value)
	}
}

func (s *OAuth2CCSuite) scheme(client *http.Client) *oauth2cc.Scheme {
	scheme, err := oauth2cc.New(oauth2cc.Config{HTTP: client, Now: s.clock, PublicEndpoint: loopbackOrPublic})
	s.Require().NoError(err)
	return scheme
}

func (s *OAuth2CCSuite) clock() time.Time {
	return s.now
}

func (s *OAuth2CCSuite) complete(srv *fakeprovider.Server, scheme *oauth2cc.Scheme, m core.ResolvedManifest) core.StoredCredentials {
	stored, _, err := scheme.Complete(s.ctx, core.CompleteInput{Manifest: m, Supplied: supplied(srv)})
	s.Require().NoError(err)
	return stored
}

// withSecret is stored with another client secret, as after the customer rotated it at the
// provider.
func (s *OAuth2CCSuite) withSecret(stored core.StoredCredentials, secret string) core.StoredCredentials {
	var payload map[string]any
	s.Require().NoError(json.Unmarshal(stored.Payload, &payload))
	payload["client_secret"] = secret
	raw, err := json.Marshal(payload)
	s.Require().NoError(err)
	stored.Payload = raw
	return stored
}

// token is the access token sealed in stored. Compare two with ==, so a failure prints none.
func (s *OAuth2CCSuite) token(stored core.StoredCredentials) string {
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	s.Require().NoError(json.Unmarshal(stored.Payload, &payload))
	return payload.AccessToken
}

func (s *OAuth2CCSuite) secretToken(credential core.AccessCredential) string {
	var secret struct {
		AccessToken string `json:"access_token"`
	}
	s.Require().NoError(json.Unmarshal(credential.Secret(), &secret))
	return secret.AccessToken
}

func (s *OAuth2CCSuite) outcome(err error) core.Outcome {
	var failed *core.OutcomeError
	s.Require().ErrorAs(err, &failed)
	return failed.Outcome
}

// wrapped is the status of a tool call sent through Wrap with credential.
func (s *OAuth2CCSuite) wrapped(srv *fakeprovider.Server, scheme *oauth2cc.Scheme, credential core.AccessCredential) int {
	response, err := (&http.Client{Transport: scheme.Wrap(srv.Client().Transport, credential)}).Do(toolCall(srv))
	s.Require().NoError(err)
	_, _ = io.Copy(io.Discard, response.Body)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

// answer is what a token endpoint answers.
type answer struct {
	status int
	header http.Header
	body   string
	// secret is the client secret Complete sends; "" is "secret".
	secret string
}

// refusedWith is how Complete's outcome classifies the token endpoint's answer a: the outcome
// without the provider's code and description, which only a log line reads (described).
func (s *OAuth2CCSuite) refusedWith(a answer) core.Outcome {
	outcome := s.described(a)
	outcome.Code, outcome.Description = "", ""
	return outcome
}

// described is the outcome Complete fails with when the token endpoint answers a.
func (s *OAuth2CCSuite) described(a answer) core.Outcome {
	provider := s.answering(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range a.header {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	})
	_, _, err := s.scheme(provider.Client()).Complete(s.ctx, core.CompleteInput{Manifest: at(provider.URL), Supplied: map[string]string{
		oauth2cc.SuppliedClientID: "client", oauth2cc.SuppliedClientSecret: cmp.Or(a.secret, "secret"),
	}})
	return s.outcome(err)
}

// empty and unreadable are the bodies of a 200 that answeringAt gives.
var (
	empty      = func() io.Reader { return strings.NewReader("") }
	unreadable = func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) }
)

// answeringAt is srv's client with each request for path answered 200 with body. With late,
// the answer comes once the request's context has ended.
func (s *OAuth2CCSuite) answeringAt(srv *fakeprovider.Server, path string, body func() io.Reader, late bool) *http.Client {
	base := srv.Client().Transport
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != path {
			return base.RoundTrip(r)
		}
		if late {
			<-r.Context().Done()
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body()), Request: r}, nil
	})}
}

// roundTripFunc is an http.RoundTripper made of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// answering is a TLS token endpoint that answers every request with handler.
func (s *OAuth2CCSuite) answering(handler http.HandlerFunc) *httptest.Server {
	server := httptest.NewTLSServer(handler)
	s.T().Cleanup(server.Close)
	return server
}

// manifest is a connector at the fake: its token and revoke endpoints and its MCP endpoint,
// and no policy of its own, so each test sets the one field it is about.
func manifest(srv *fakeprovider.Server) core.ResolvedManifest {
	return core.ResolvedManifest{
		ConnectorID: "custom_fake",
		Scheme:      oauth2cc.Name,
		Endpoints: map[string]string{
			"token":  srv.URL + fakeprovider.PathToken,
			"revoke": srv.URL + fakeprovider.PathRevoke,
			"mcp":    srv.URL + fakeprovider.PathMCP,
		},
	}
}

// at is a manifest whose token endpoint is base's.
func at(base string) core.ResolvedManifest {
	return core.ResolvedManifest{ConnectorID: "custom_fake", Scheme: oauth2cc.Name, Endpoints: map[string]string{"token": base + "/token"}}
}

func supplied(srv *fakeprovider.Server) map[string]string {
	return map[string]string{oauth2cc.SuppliedClientID: srv.ClientID, oauth2cc.SuppliedClientSecret: srv.ClientSecret}
}

// salesforce is the Salesforce manifest at revision 4 resolved for this scheme with inputs.
func salesforce(t *testing.T, inputs map[string]string) core.ResolvedManifest {
	resolved, err := salesforceManifest(t).Resolve(oauth2cc.Name, inputs, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// salesforceManifest is the Salesforce manifest at revision 4 as the router parses it. Revision 5
// dropped client credentials, and the connections made on revision 4 keep using it.
func salesforceManifest(t *testing.T) core.Manifest {
	raw, err := os.ReadFile("../../providers/testdata/salesforce_revision4.yaml")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := core.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// fake points every endpoint role in endpoints at the fake's endpoint for that role, and adds
// none (as providers' consent tests do).
func fake(t *testing.T, srv *fakeprovider.Server, endpoints map[string]string) map[string]string {
	roles := map[string]string{
		"authorize": srv.URL + fakeprovider.PathAuthorize,
		"token":     srv.URL + fakeprovider.PathToken,
		"revoke":    srv.URL + fakeprovider.PathRevoke,
		"mcp":       srv.URL + fakeprovider.PathMCP,
		"resource":  srv.URL + fakeprovider.PathMCP,
	}
	out := map[string]string{}
	for role := range endpoints {
		endpoint, ok := roles[role]
		if !ok {
			t.Fatalf("the fake has no %s endpoint", role)
		}
		out[role] = endpoint
	}
	return out
}

func toolCall(srv *fakeprovider.Server) *http.Request {
	request, _ := http.NewRequest(http.MethodPost, srv.URL+fakeprovider.PathMCP,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`))
	return request
}

// loopbackOrPublic is egress's endpoint check with one hole, a loopback IP literal, where the
// fake listens (as in the oauth2code suite).
func loopbackOrPublic(ctx context.Context, raw string) error {
	if u, err := url.Parse(raw); err == nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && ip.IsLoopback() && u.User == nil {
			return nil
		}
	}
	return egress.ValidatePublicHTTPSURL(ctx, raw)
}

// sent is one request the recorder saw: its URL, form body and Authorization header.
type sent struct {
	url           string
	form          url.Values
	authorization string
}

func (r sent) basic() (id, secret string, ok bool) {
	request := http.Request{Header: http.Header{"Authorization": {r.authorization}}}
	return request.BasicAuth()
}

// recorder is the transport under the scheme: it keeps what each request carried and sends
// it on.
type recorder struct {
	next http.RoundTripper
	mu   sync.Mutex
	seen []sent
}

func (r *recorder) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		var err error
		body, err = io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil {
			return nil, err
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
	}
	form, _ := url.ParseQuery(string(body))
	r.mu.Lock()
	r.seen = append(r.seen, sent{url: request.URL.String(), form: form, authorization: request.Header.Get("Authorization")})
	r.mu.Unlock()
	return r.next.RoundTrip(request)
}

func (r *recorder) all() []sent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sent(nil), r.seen...)
}

// clock is a time the contract moves, safe to read from the concurrent resolves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
