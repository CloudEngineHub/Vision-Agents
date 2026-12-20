package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

type AccessCredentialSuite struct {
	suite.Suite
	credential AccessCredential
}

func TestAccessCredentialSuite(t *testing.T) {
	suite.Run(t, new(AccessCredentialSuite))
}

func (s *AccessCredentialSuite) SetupTest() {
	s.credential = NewAccessCredential("bearer", time.Unix(1_800_000_000, 0).UTC(), json.RawMessage(`"tok-very-secret"`))
}

func (s *AccessCredentialSuite) TestTheIssuingSchemeReadsTheSecretBack() {
	s.JSONEq(`"tok-very-secret"`, string(s.credential.Secret()))
}

func (s *AccessCredentialSuite) TestNoFormatVerbPrintsTheSecret() {
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		s.NotContains(fmt.Sprintf(verb, s.credential), "tok-very-secret", verb)
	}
}

func (s *AccessCredentialSuite) TestJSONLeavesTheSecretOut() {
	raw, err := json.Marshal(s.credential)
	s.Require().NoError(err)
	s.NotContains(string(raw), "tok-very-secret")
}

func (s *AccessCredentialSuite) TestALogLineLeavesTheSecretOut() {
	var text, structured strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Info("resolved", "credential", s.credential)
	slog.New(slog.NewJSONHandler(&structured, nil)).Info("resolved", "credential", s.credential)
	s.NotContains(text.String(), "tok-very-secret")
	s.NotContains(structured.String(), "tok-very-secret")
	s.Contains(text.String(), "bearer")
}

type ExportedCredentialSuite struct {
	suite.Suite
	exported ExportedCredential
}

func TestExportedCredentialSuite(t *testing.T) {
	suite.Run(t, new(ExportedCredentialSuite))
}

func (s *ExportedCredentialSuite) SetupTest() {
	s.exported = ExportedCredential{Header: "Authorization", Value: "Bearer tok-very-secret", Client: ClientCustomer}
}

func (s *ExportedCredentialSuite) TestNoFormatVerbPrintsTheValue() {
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		s.NotContains(fmt.Sprintf(verb, s.exported), "tok-very-secret", verb)
	}
}

func (s *ExportedCredentialSuite) TestALogLineLeavesTheValueOut() {
	var text, structured strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Info("exported", "credential", s.exported)
	slog.New(slog.NewJSONHandler(&structured, nil)).Info("exported", "credential", s.exported)
	s.NotContains(text.String(), "tok-very-secret")
	s.NotContains(structured.String(), "tok-very-secret")
	s.Contains(text.String(), "Authorization")
}

type StoredCredentialsSuite struct {
	suite.Suite
	stored StoredCredentials
}

func TestStoredCredentialsSuite(t *testing.T) {
	suite.Run(t, new(StoredCredentialsSuite))
}

func (s *StoredCredentialsSuite) SetupTest() {
	s.stored = StoredCredentials{Scheme: "oauth2_code", Version: 1, Payload: json.RawMessage(`{"refresh_token":"rt-very-secret"}`)}
}

func (s *StoredCredentialsSuite) TestNoFormatVerbPrintsThePayload() {
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(verb, s.stored)
		s.NotContains(out, "rt-very-secret", verb)
		s.Contains(out, "oauth2_code", verb)
	}
}

func (s *StoredCredentialsSuite) TestALogLineLeavesThePayloadOut() {
	var text, structured strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Info("rotated", "credentials", s.stored)
	slog.New(slog.NewJSONHandler(&structured, nil)).Info("rotated", "credentials", s.stored)
	s.NotContains(text.String(), "rt-very-secret")
	s.NotContains(structured.String(), "rt-very-secret")
	s.Contains(structured.String(), "oauth2_code")
}

type OutcomeErrorSuite struct {
	suite.Suite
}

func TestOutcomeErrorSuite(t *testing.T) {
	suite.Run(t, new(OutcomeErrorSuite))
}

func (s *OutcomeErrorSuite) TestTheResolverReadsTheOutcomeThroughAWrappedError() {
	cause := errors.New("token endpoint answered 400 invalid_grant")
	err := fmt.Errorf("access credential: %w", &OutcomeError{Outcome: Outcome{Kind: OutcomeInvalidGrant}, Err: cause})
	var failed *OutcomeError
	s.Require().ErrorAs(err, &failed)
	s.Equal(OutcomeInvalidGrant, failed.Outcome.Kind)
	s.ErrorIs(err, cause)
	s.Equal("access credential: invalid_grant: token endpoint answered 400 invalid_grant", err.Error())
}

func (s *StoredCredentialsSuite) TestJSONKeepsThePayloadForSealing() {
	raw, err := json.Marshal(s.stored)
	s.Require().NoError(err)
	var back StoredCredentials
	s.Require().NoError(json.Unmarshal(raw, &back))
	s.Equal(s.stored, back)
}

type stubScheme struct {
	name string
}

func (s stubScheme) Name() string { return s.name }
func (stubScheme) Begin(context.Context, BeginInput) (BeginOutput, error) {
	return BeginOutput{}, nil
}
func (stubScheme) Complete(context.Context, CompleteInput) (StoredCredentials, AccountInfo, error) {
	return StoredCredentials{}, AccountInfo{}, nil
}
func (stubScheme) Retrieve(context.Context, StoredCredentials, ResolvedManifest, RetrieveOptions) (AccessCredential, StoredCredentials, error) {
	return AccessCredential{}, StoredCredentials{}, nil
}
func (stubScheme) Wrap(base http.RoundTripper, _ AccessCredential) http.RoundTripper {
	return base
}
func (stubScheme) Classify(*http.Response, []byte, error) Outcome { return Outcome{} }
func (stubScheme) Revoke(context.Context, StoredCredentials, ResolvedManifest) error {
	return nil
}

type tokenSharerStub struct {
	stubScheme
	shares bool
}

func (t tokenSharerStub) SharesToken(StoredCredentials, StoredCredentials) bool {
	return t.shares
}

type CredentialsShareTokenSuite struct {
	suite.Suite
}

func TestCredentialsShareTokenSuite(t *testing.T) {
	suite.Run(t, new(CredentialsShareTokenSuite))
}

func (s *CredentialsShareTokenSuite) TestDifferentOrEmptySchemesNeverShareTokens() {
	const schemeA, schemeB = "scheme_a", "scheme_b"
	payload := json.RawMessage(`{"token":"same"}`)
	schemes := map[string]Scheme{schemeA: stubScheme{name: schemeA}, schemeB: stubScheme{name: schemeB}}

	s.False(CredentialsShareToken(schemes, StoredCredentials{Version: 1, Payload: payload}, StoredCredentials{Scheme: schemeA, Version: 1, Payload: payload}))
	s.False(CredentialsShareToken(schemes, StoredCredentials{Version: 1, Payload: payload}, StoredCredentials{Version: 1, Payload: payload}))
	s.False(CredentialsShareToken(schemes, StoredCredentials{Scheme: schemeA, Version: 1, Payload: payload}, StoredCredentials{Scheme: schemeB, Version: 1, Payload: payload}))
}

func (s *CredentialsShareTokenSuite) TestFallbackComparesVersionAndPayloadBytes() {
	const scheme = "plain"
	payloadA := json.RawMessage(`{"token":"alpha"}`)
	payloadB := json.RawMessage(`{"token":"beta"}`)
	schemes := map[string]Scheme{scheme: stubScheme{name: scheme}}

	s.True(CredentialsShareToken(schemes, StoredCredentials{Scheme: scheme, Version: 1, Payload: payloadA}, StoredCredentials{Scheme: scheme, Version: 1, Payload: payloadA}))
	s.False(CredentialsShareToken(schemes, StoredCredentials{Scheme: scheme, Version: 1, Payload: payloadA}, StoredCredentials{Scheme: scheme, Version: 2, Payload: payloadA}))
	s.False(CredentialsShareToken(schemes, StoredCredentials{Scheme: scheme, Version: 1, Payload: payloadA}, StoredCredentials{Scheme: scheme, Version: 1, Payload: payloadB}))
}

func (s *CredentialsShareTokenSuite) TestTokenSharerOverridesFallbackPayloadComparison() {
	const schemeMatch, schemeDiffer = "sharer_match", "sharer_differ"
	payloadA := json.RawMessage(`{"token":"one"}`)
	payloadB := json.RawMessage(`{"token":"two"}`)
	schemes := map[string]Scheme{
		schemeMatch:  tokenSharerStub{stubScheme: stubScheme{name: schemeMatch}, shares: true},
		schemeDiffer: tokenSharerStub{stubScheme: stubScheme{name: schemeDiffer}, shares: false},
	}

	s.True(CredentialsShareToken(schemes, StoredCredentials{Scheme: schemeMatch, Version: 1, Payload: payloadA}, StoredCredentials{Scheme: schemeMatch, Version: 1, Payload: payloadB}))
	s.False(CredentialsShareToken(schemes, StoredCredentials{Scheme: schemeDiffer, Version: 1, Payload: payloadA}, StoredCredentials{Scheme: schemeDiffer, Version: 1, Payload: payloadA}))
}

type hostsLoggedStub struct{ error }

func (e hostsLoggedStub) Unwrap() error      { return e.error }
func (hostsLoggedStub) LoggedWithHostsOnly() {}

type multiWrapStub struct {
	msg  string
	errs []error
}

func (e multiWrapStub) Error() string   { return e.msg }
func (e multiWrapStub) Unwrap() []error { return e.errs }

type LoggedErrorHostsSuite struct {
	suite.Suite
}

func TestLoggedErrorHostsSuite(t *testing.T) {
	suite.Run(t, new(LoggedErrorHostsSuite))
}

func (s *LoggedErrorHostsSuite) TestNonAbsoluteOpaqueAndInvalidURLErrorsBecomePlaceholderAndCapHost() {
	longHost := "https://" + strings.Repeat("a", quote.Limit+40) + ".example"
	for name, tc := range map[string]struct {
		raw  string
		want string
	}{
		"relative":       {"/other/cb?secret=tok", `Post "<url>": refused`},
		"schemeRelative": {"//redir.example/cb?secret=tok", `Post "<url>": refused`},
		"opaque":         {"data:text/plain;base64,secret-tok", `Post "<url>": refused`},
		"opaqueScheme":   {"https:redir.example/cb?secret=tok", `Post "<url>": refused`},
		"emptyHost":      {"file:///etc/passwd?secret=tok", `Post "<url>": refused`},
		"spaceInHost":    {"https://redir.example 2&secret=tok", `Post "<url>": refused`},
		"spaceInQuery":   {"https://redir.example/cb?a=b c&secret=tok", `Post "https://redir.example": refused`},
		"oversizedHost":  {longHost + "/cb?secret=tok", fmt.Sprintf(`Post %q: refused`, longHost[:quote.Limit])},
	} {
		err := fmt.Errorf("oauth2code: token: %w", hostsLoggedStub{&url.Error{Op: "Post", URL: tc.raw, Err: errors.New("refused")}})
		s.Equal("oauth2code: token: "+tc.want, LoggedError(err), name)
	}
	plain := &url.Error{Op: "Post", URL: "/other/cb?secret=tok", Err: errors.New("refused")}
	s.Equal(`Post "/other/cb?secret=tok": refused`, LoggedError(plain))
}

var unsafeHostTestCases = map[string]string{
	"ipv6Zone":      "https://[fe80::1%25secret-zone]/p",
	"percentInHost": "https://host.example%25secret/p",
	"quoteInHost":   `https://evil"secret.example/p`,
	"nbspInHost":    "https://host.example\u00a0secret/p",
	"lineSepInHost": "https://host.example\u2028secret/p",
	"zwspInHost":    "https://host.example\u200bsecret/p",
}

func (s *LoggedErrorHostsSuite) TestHostOnlyURLRejectsUnsafeHostRunes() {
	for name, raw := range unsafeHostTestCases {
		s.Equal("<url>", hostOnlyURL(raw), name)
		err := fmt.Errorf("oauth2code: token: %w", hostsLoggedStub{&url.Error{Op: "Post", URL: raw, Err: errors.New("refused")}})
		s.Equal(`oauth2code: token: Post "<url>": refused`, LoggedError(err), name)
	}
	// We also call hasUnsafeHost directly because Go's url.Parse already rejects raw backslashes and ASCII spaces outside IPv6 zones.
	s.True(hasUnsafeHost(`bad\host`))
	s.True(hasUnsafeHost("bad host"))
	s.False(hasUnsafeHost("api.example.com:8443"))

	const customFallback = "<custom>"
	s.Equal(customFallback, HostOnlyURLOr("/rel?secret=tok", customFallback))
	s.Equal("https://api.example.com", HostOnlyURLOr("https://api.example.com/path?secret=tok", customFallback))
}

func (s *LoggedErrorHostsSuite) TestNestedJoinedAndNilInnerURLErrorsAreRedacted() {
	inner := &url.Error{Op: "Get", URL: "//inner.example/p?secret=inner-tok", Err: errors.New("eof")}
	outer := &url.Error{Op: "Post", URL: "/outer?secret=outer-tok", Err: inner}
	s.Equal(`Post "<url>": Get "<url>": eof`, LoggedError(hostsLoggedStub{outer}))

	joined := errors.Join(
		&url.Error{Op: "Get", URL: "/first?secret=1", Err: errors.New("one")},
		&url.Error{Op: "Post", URL: "//second.example/p?secret=2", Err: errors.New("two")},
	)
	s.Equal("Get \"<url>\": one\nPost \"<url>\": two", LoggedError(hostsLoggedStub{joined}))

	u1 := &url.Error{Op: "Get", URL: "https://a.example/s?secret=one", Err: errors.New("eof")}
	u2 := &url.Error{Op: "Post", URL: "/b?secret=two", Err: u1}
	s.Equal("Get \"https://a.example\": eof\nPost \"<url>\": Get \"https://a.example\": eof", LoggedError(hostsLoggedStub{errors.Join(u1, u2)}))
	s.Equal("Get \"https://a.example\": eof\nouter: Post \"<url>\": Get \"https://a.example\": eof", LoggedError(hostsLoggedStub{errors.Join(u1, fmt.Errorf("outer: %w", u2))}))

	dup := &url.Error{Op: "Post", URL: "/dup?secret=tok", Err: errors.New("boom")}
	s.Equal(`Post "<url>": boom; again: Post "<url>": boom`, LoggedError(hostsLoggedStub{fmt.Errorf("%w; again: %v", dup, dup)}))

	var typedNilURL *url.Error
	unchanged := "unchanged"
	s.Equal(unchanged, replaceURLErrors(unchanged, typedNilURL))

	child := &url.Error{Op: "Post", URL: "/typed-nil?secret=1", Err: errors.New("one")}
	typedNilChild := multiWrapStub{msg: child.Error(), errs: []error{nil, typedNilURL, child}}
	s.Equal(`Post "<url>": one`, replaceURLErrors(typedNilChild.Error(), typedNilChild))

	nilChild := multiWrapStub{msg: `Post "/child?secret=1": one`, errs: []error{nil, &url.Error{Op: "Post", URL: "/child?secret=1", Err: errors.New("one")}}}
	s.Equal(`Post "<url>": one`, LoggedError(hostsLoggedStub{nilChild}))

	nilInner := &url.Error{Op: "Post", URL: "/nil?secret=1"}
	s.Equal(`Post "<url>": `, LoggedError(hostsLoggedStub{nilInner}))

	prefixed := fmt.Errorf("GET https://a.example/p?secret=1: %w", hostsLoggedStub{fmt.Errorf("not sent: %w", inner)})
	s.Equal(`GET https://a.example not sent: Get "<url>": eof`, LoggedError(prefixed))
}

func (s *LoggedErrorHostsSuite) TestUnparseableLocationHeaderErrorIsCollapsed() {
	badLoc := &url.Error{
		Op:  "Post",
		URL: "https://idp.example/tok?secret=1",
		Err: errors.New(`failed to parse Location header "https://redir.example 2&secret=tok": parse "https://redir.example 2&secret=tok": invalid character " " in host name`),
	}
	s.Equal(`Post "https://idp.example": failed to parse Location header`, LoggedError(hostsLoggedStub{badLoc}))

	exact := &url.Error{Op: "Post", URL: "https://idp.example/tok?secret=1", Err: errors.New("failed to parse Location header")}
	s.Equal(`Post "https://idp.example": failed to parse Location header`, LoggedError(hostsLoggedStub{exact}))

	noSpace := &url.Error{Op: "Post", URL: "https://idp.example/tok?secret=2", Err: errors.New("failed to parse Location headerX")}
	s.Equal(`Post "https://idp.example": failed to parse Location headerX`, LoggedError(hostsLoggedStub{noSpace}))
}
