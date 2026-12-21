package oauth2code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// IDTokenSuite covers the id_token claims check on its own, since the fake provider issues
// no id_token. The token is unsigned on purpose: OpenID Connect Core 1.0 section 3.1.3.7
// item 6 lets TLS to the token endpoint stand in for the signature, so a valid one passes
// whatever its signature segment holds.
type IDTokenSuite struct {
	suite.Suite
	now time.Time
}

func TestIDTokenSuite(t *testing.T) {
	suite.Run(t, new(IDTokenSuite))
}

func (s *IDTokenSuite) SetupTest() {
	s.now = time.Unix(1_800_000_000, 0)
}

func (s *IDTokenSuite) TestAnIDTokenFromTheIssuerForThisClientPassesUnsigned() {
	s.NoError(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "client", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
	s.NoError(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": []string{"client"}, "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
	s.NoError(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "client", "azp": "client", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
}

// TestAnIDTokenWithAnotherAudienceTooIsRefused is OpenID Connect Core 1.0 section 3.1.3.7
// item 3 in errata set 2: a token that «contains additional audiences not trusted by the
// Client» is rejected, and this client trusts no other audience.
func (s *IDTokenSuite) TestAnIDTokenWithAnotherAudienceTooIsRefused() {
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": []string{"other", "client"}, "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": []string{"other", "client"}, "azp": "client", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestAnIDTokenAuthorizedForAnotherPartyIsRefused() {
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "client", "azp": "other", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestAnIDTokenFromAnotherIssuerIsRefused() {
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://attacker.example", "aud": "client", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestAnIDTokenForAnotherClientIsRefused() {
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "other", "exp": s.now.Unix() + 60}), "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestAnExpiredIDTokenIsRefused() {
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "client", "exp": s.now.Unix()}), "https://issuer.example", "client", s.now))
	s.Error(checkIDToken(s.token(map[string]any{"iss": "https://issuer.example", "aud": "client"}), "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestAMissingIDTokenIsRefused() {
	s.Error(checkIDToken(tokenResponse{AccessToken: "a"}, "https://issuer.example", "client", s.now))
}

func (s *IDTokenSuite) TestMismatchedIDTokenRedactsAndBoundsIssuerValues() {
	longIssuer := "https://" + strings.Repeat("a", quote.Limit+40) + ".example"
	longISS := "https://" + strings.Repeat("b", quote.Limit+40) + ".example"
	for name, tc := range map[string]struct {
		iss    string
		issuer string
		want   string
	}{
		"pathsAndUserinfo": {"https://user:pass@attacker.example/s/secret?tok=1", "https://issuer.example/s/issuer-secret?k=v", `oauth2code: id_token iss "https://attacker.example" is not the issuer "https://issuer.example"`},
		"opaqueISS":        {"data:text/plain;base64,secret", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"emptyHostISS":     {"file:///etc/passwd?secret=tok", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"badParseISS":      {"https://bad host/secret", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"opaqueIssuer":     {"https://attacker.example/s/secret", "data:text/plain;base64,secret", `oauth2code: id_token iss "https://attacker.example" is not the issuer "<not an absolute URL>"`},
		"relativeISS":      {"//attacker.example/s/secret", "issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "<not an absolute URL>"`},
		"oversized":        {longISS + "/s/secret", longIssuer + "/s/secret", fmt.Sprintf(`oauth2code: id_token iss %q is not the issuer %q`, longISS[:quote.Limit], longIssuer[:quote.Limit])},
		"ipv6ZoneISS":      {"https://[fe80::1%25idt-zone]/p", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"percentISS":       {"https://idt.example%25secret/p", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"quoteISS":         {`https://idt"secret.example/p`, "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"nbspISS":          {"https://idt.example\u00a0secret/p", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"lineSepISS":       {"https://idt.example\u2028secret/p", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
		"zwspISS":          {"https://idt.example\u200bsecret/p", "https://issuer.example/s/secret", `oauth2code: id_token iss "<not an absolute URL>" is not the issuer "https://issuer.example"`},
	} {
		err := checkIDToken(s.token(map[string]any{"iss": tc.iss, "aud": "client", "exp": s.now.Unix() + 60}), tc.issuer, "client", s.now)
		s.EqualError(err, tc.want, name)
	}
}

func (s *IDTokenSuite) TestInvalidRequestURLsAreRedactedAndTokenPostIsNotSent() {
	scheme := &Scheme{cfg: Config{HTTP: &http.Client{}, Now: func() time.Time { return s.now }}}

	_, _, err := scheme.tokenPost(s.T().Context(), "https://idp.example/tok?secret=tok-val\x00", url.Values{}, client{AuthMethod: core.AuthNone})
	s.Require().Error(err)
	s.ErrorIs(err, errNotSent)
	s.Equal(core.OutcomeTransient, scheme.Classify(nil, nil, err).Kind)
	s.Equal(`oauth2code: the request was not sent: parse "<url>": net/url: invalid control character in URL`, core.LoggedError(err))

	_, err = scheme.register(s.T().Context(), core.ConnectionRef{}, core.ResolvedManifest{}, server{Registration: "https://idp.example/reg?secret=reg-val\x00"}, "https://cb.example/cb")
	s.Require().Error(err)
	s.NotErrorIs(err, ErrRegistration)
	s.Equal(`parse "<url>": net/url: invalid control character in URL`, core.LoggedError(err))
}

func (s *IDTokenSuite) TestDiscoveryParseAndRequestErrorsWrapHostsLoggedAndPreserveURLUnwrap() {
	scheme := &Scheme{cfg: Config{HTTP: &http.Client{}, Now: func() time.Time { return s.now }}}

	_, err := scheme.protectedResource(s.T().Context(), "https://idp.example/mcp?secret=mcp-tok\x00")
	s.Require().Error(err)
	var mcpURLErr *url.Error
	s.Require().True(errors.As(err, &mcpURLErr))
	s.Equal(`oauth2code: mcp endpoint: parse "<url>": net/url: invalid control character in URL`, core.LoggedError(err))

	var meta protectedResourceMetadata
	_, err = scheme.getJSON(s.T().Context(), "https://idp.example/meta?secret=meta-tok\x00", &meta)
	s.Require().Error(err)
	var reqURLErr *url.Error
	s.Require().True(errors.As(err, &reqURLErr))
	s.Equal(`parse "<url>": net/url: invalid control character in URL`, core.LoggedError(err))
}

func (s *IDTokenSuite) TestCutAnswerAndCutRegistrationRedactNestedURLErrors() {
	cutAns := &hostsLogged{&cutAnswer{
		cause: context.Canceled,
		err:   &url.Error{Op: "Get", URL: "/rel?tok=secret-val", Err: io.EOF},
	}}
	s.Equal(`context canceled: Get "<url>": EOF`, core.LoggedError(cutAns))

	cutReg := &hostsLogged{&cutRegistration{
		error:  fmt.Errorf("%w: %w", ErrRegistration, &url.Error{Op: "Post", URL: "/reg?tok=reg-secret", Err: context.Canceled}),
		answer: &readError{cause: &url.Error{Op: "Get", URL: "//host/path?tok=ans-secret", Err: io.EOF}},
	}}
	s.Equal(`the provider did not register an OAuth client: Post "<url>": context canceled: the router cannot read the answer of the provider: Get "<url>": EOF`, core.LoggedError(cutReg))

	cutRegRawAnswer := &hostsLogged{&cutRegistration{
		error:  fmt.Errorf("%w: %w", ErrRegistration, &url.Error{Op: "Post", URL: "/reg-raw?tok=reg-secret", Err: context.Canceled}),
		answer: &url.Error{Op: "Get", URL: "/ans?tok=ans-secret", Err: io.EOF},
	}}
	s.Equal(`the provider did not register an OAuth client: Post "<url>": context canceled: Get "<url>": EOF`, core.LoggedError(cutRegRawAnswer))
}

// token is a token response whose id_token carries claims, with an empty signature.
func (s *IDTokenSuite) token(claims map[string]any) tokenResponse {
	payload, err := json.Marshal(claims)
	s.Require().NoError(err)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	return tokenResponse{AccessToken: "a", IDToken: header + "." + base64.RawURLEncoding.EncodeToString(payload) + "."}
}
