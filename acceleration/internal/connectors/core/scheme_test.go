package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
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

type hostsMultiWrapStub struct{ multiWrapStub }

func (hostsMultiWrapStub) LoggedWithHostsOnly() {}

type singleWrapStub struct {
	msg string
	err error
}

func (e singleWrapStub) Error() string { return e.msg }
func (e singleWrapStub) Unwrap() error { return e.err }

const (
	http1BrokenPrefix               = "net/http: HTTP/1.x transport connection broken: "
	malformedMIMEInitialReason      = "malformed MIME header initial line"
	malformedMIMELineReason         = "malformed MIME header line"
	malformedMIMEMissingColonReason = "malformed MIME header: missing colon"
	unsupportedTEReason             = "unsupported transfer encoding"
	tooManyTEReason                 = "too many transfer encodings"
	malformedHTTPResponseReason     = "malformed HTTP response"
	malformedHTTPStatusReason       = "malformed HTTP status code"
	malformedHTTPVersionReason      = "malformed HTTP version"
	badContentLengthReason          = "bad Content-Length"
	invalidEmptyContentLengthReason = "invalid empty Content-Length"
	multipleContentLengthReason     = "http: message cannot contain multiple Content-Length headers"
	badTrailerKeyReason             = "bad trailer key"
	idpEndpointURL                  = "https://idp.example/tok?s=1"
	loggedIDPPrefix                 = `Post "https://idp.example": `
	outerErrorPrefix                = "outer "
	proseSuffix                     = " from peer"
)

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

func (s *LoggedErrorHostsSuite) TestHostOnlyURLOrRejectsInvalidEmptyDelimiterAndMultiColonHosts() {
	const fallback = "<fallback>"
	s.Equal(fallback, HostOnlyURLOr("https://:8080/p?s=1", fallback))
	s.Equal(fallback, HostOnlyURLOr("https://evil.example'SECRET", fallback))
	s.Equal(fallback, HostOnlyURLOr("https://evil.example!SECRET", fallback))
	s.Equal(fallback, HostOnlyURLOr("https://evil_host.example/p", fallback))
	s.Equal(fallback, HostOnlyURLOr("postgres://evil.example:1234:5678/p", fallback))
	s.Equal(fallback, HostOnlyURLOr("mongodb://evil.example:1234:5678/p", fallback))
	s.Equal(redactedURL, hostOnlyURL("https://evil_host.example/p"))
	s.Equal("https://api.example.com", HostOnlyURLOr("https://api.example.com/p?s=1", fallback))
	s.Equal("https://127.0.0.1:8080", HostOnlyURLOr("https://127.0.0.1:8080/p?s=1", fallback))
	s.Equal("https://[::1]:8080", HostOnlyURLOr("https://[::1]:8080/p?s=1", fallback))
	s.Equal("https://[::1]", HostOnlyURLOr("https://[::1]/p?s=1", fallback))
}

func (s *LoggedErrorHostsSuite) TestMalformedMIMEHeaderErrorsAreCollapsedWithoutClobberingSiblings() {
	const (
		rawLine    = malformedMIMELineReason + `: "Location: /path\x7f/secret-tok=1"`
		rawInitial = malformedMIMEInitialReason + `: "BAD\x7fsecret-tok=2"`
		rawMissing = malformedMIMEMissingColonReason + `: "BadHeader secret-tok=3"`
	)
	wrappedLine := &url.Error{Op: "Post", URL: idpEndpointURL, Err: fmt.Errorf(http1BrokenPrefix+"%w", textproto.ProtocolError(rawLine))}
	s.Equal(loggedIDPPrefix+http1BrokenPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{wrappedLine}))

	wrappedInitial := &url.Error{Op: "Post", URL: idpEndpointURL, Err: fmt.Errorf(http1BrokenPrefix+"%w", textproto.ProtocolError(rawInitial))}
	s.Equal(loggedIDPPrefix+http1BrokenPrefix+malformedMIMEInitialReason, LoggedError(hostsLoggedStub{wrappedInitial}))

	wrappedMissing := &url.Error{Op: "Post", URL: idpEndpointURL, Err: fmt.Errorf(http1BrokenPrefix+"%w", textproto.ProtocolError(rawMissing))}
	s.Equal(loggedIDPPrefix+http1BrokenPrefix+malformedMIMEMissingColonReason, LoggedError(hostsLoggedStub{wrappedMissing}))

	directLine := &url.Error{Op: "Post", URL: idpEndpointURL, Err: textproto.ProtocolError(rawLine)}
	s.Equal(loggedIDPPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{directLine}))

	flatHTTP1 := &url.Error{Op: "Post", URL: idpEndpointURL, Err: errors.New(http1BrokenPrefix + rawLine)}
	s.Equal(loggedIDPPrefix+http1BrokenPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{flatHTTP1}))

	s.Equal(malformedMIMELineReason, LoggedError(hostsLoggedStub{fmt.Errorf("%w", textproto.ProtocolError(rawLine))}))

	joined := errors.Join(textproto.ProtocolError(rawLine), errors.New("dial timeout"))
	s.Equal(malformedMIMELineReason+"\ndial timeout", LoggedError(hostsLoggedStub{joined}))
	s.Equal(loggedIDPPrefix+malformedMIMELineReason+"\ndial timeout", LoggedError(hostsLoggedStub{&url.Error{Op: "Post", URL: idpEndpointURL, Err: joined}}))

	s.Equal(malformedMIMELineReason, LoggedError(hostsLoggedStub{errors.New(malformedMIMELineReason)}))
	s.Equal(malformedMIMELineReason+"X", LoggedError(hostsLoggedStub{errors.New(malformedMIMELineReason + "X")}))
	s.Equal(malformedMIMEInitialReason+proseSuffix, LoggedError(hostsLoggedStub{errors.New(malformedMIMEInitialReason + proseSuffix)}))
	s.Equal(malformedMIMEMissingColonReason+proseSuffix, LoggedError(hostsLoggedStub{errors.New(malformedMIMEMissingColonReason + proseSuffix)}))
	s.Equal(http1BrokenPrefix+"unexpected EOF", LoggedError(hostsLoggedStub{errors.New(http1BrokenPrefix + "unexpected EOF")}))
}

func (s *LoggedErrorHostsSuite) TestHTTP1MalformedHeadersAreOmittedFromLoggedError() {
	s.assertHTTP1HeaderOmitted("HTTP/1.1 302 Found\r\nLocation: /path\x7f/secret-tok=1\r\nContent-Length: 0\r\n\r\n", malformedMIMELineReason, "secret-tok=1")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nBadHeader secret-tok=2\r\nContent-Length: 0\r\n\r\n", malformedMIMEMissingColonReason, "secret-tok=2")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nBAD\x7fHEADER: secret-tok=3\r\nContent-Length: 0\r\n\r\n", malformedMIMELineReason, "secret-tok=3")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\n Bad: secret-tok=4\r\nContent-Length: 0\r\n\r\n", malformedMIMEInitialReason, "secret-tok=4")
}

func (s *LoggedErrorHostsSuite) TestHTTP1MalformedResponseLinesAreOmittedFromLoggedError() {
	s.assertHTTP1HeaderOmitted("SECRET_RAW_LINE\r\n\r\n", malformedHTTPResponseReason, "SECRET_RAW_LINE")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 BAD_SECRET_CODE OK\r\nContent-Length: 0\r\n\r\n", malformedHTTPStatusReason, "BAD_SECRET_CODE")
	s.assertHTTP1HeaderOmitted("SECRET_PROTO/1.1 200 OK\r\nContent-Length: 0\r\n\r\n", malformedHTTPVersionReason, "SECRET_PROTO/1.1")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nContent-Length: secret-len\r\n\r\n", badContentLengthReason, "secret-len")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nContent-Length: \r\n\r\n", invalidEmptyContentLengthReason, `""`)
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nContent-Length: secretion\r\nContent-Length: 5\r\n\r\n", multipleContentLengthReason, "secretion")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nTransfer-Encoding: secret-te\r\n\r\n", unsupportedTEReason, "secret-te")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTransfer-Encoding: secrettr\r\n\r\n", tooManyTEReason, "secrettr")
	s.assertHTTP1HeaderOmitted("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: Content-Length\r\n\r\n0\r\n\r\n", badTrailerKeyReason, "Content-Length")
}

func (s *LoggedErrorHostsSuite) assertHTTP1HeaderOmitted(rawResponse, wantReason, secret string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer ln.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = conn.Write([]byte(rawResponse))
	}()

	req, err := http.NewRequestWithContext(s.T().Context(), http.MethodPost, "http://"+ln.Addr().String()+"/tok?s=1", nil)
	s.Require().NoError(err)
	client := &http.Client{Timeout: 5 * time.Second}
	_, err = client.Do(req)
	<-done
	s.Require().Error(err)

	logged := LoggedError(hostsLoggedStub{err})
	s.Equal(fmt.Sprintf(`Post "http://%s": %s%s`, ln.Addr().String(), http1BrokenPrefix, wantReason), logged)
	s.NotContains(logged, secret)
}

func (s *LoggedErrorHostsSuite) TestEndpointErrorRedactsOuterAndInnerErrorsAndHandlesNilErr() {
	const endpointErrPrefix = `the endpoint "https://idp.example" must be an https URL of a public host that has a DNS record`

	normal := &EndpointError{Endpoint: "https://idp.example/mcp?secret=1", Err: egress.ErrNoPublicAddress}
	s.Equal(endpointErrPrefix+`: egress: endpoint host has no public address`, LoggedError(normal))

	innerURL := &EndpointError{
		Endpoint: "https://idp.example/mcp?secret=1",
		Err:      &url.Error{Op: "Get", URL: "https://other.example/p?tok=1", Err: errors.New("refused")},
	}
	s.Equal(endpointErrPrefix+`: Get "https://other.example": refused`, LoggedError(innerURL))

	outerURL := &url.Error{
		Op:  "Post",
		URL: "/outer?tok=2",
		Err: &EndpointError{Endpoint: "https://idp.example/mcp?secret=1", Err: errors.New("refused")},
	}
	s.Equal(`Post "<url>": `+endpointErrPrefix+`: refused`, LoggedError(outerURL))

	nilErr := &url.Error{
		Op:  "Post",
		URL: "/outer-nil?tok=3",
		Err: &EndpointError{Endpoint: "https://idp.example/mcp?secret=1"},
	}
	s.Equal(`Post "<url>": `+endpointErrPrefix, LoggedError(nilErr))

	mimeErr := &EndpointError{
		Endpoint: "https://idp.example/mcp?secret=1",
		Err:      textproto.ProtocolError(`malformed MIME header line: "Location: secret-1"`),
	}
	s.Equal(endpointErrPrefix+`: `+malformedMIMELineReason, LoggedError(mimeErr))

	flatInner := &EndpointError{
		Endpoint: "https://idp.example/mcp?secret=2",
		Err:      fmt.Errorf("oauth2code: %v", textproto.ProtocolError(`malformed MIME header line: "Location: secret-2"`)),
	}
	s.Equal(endpointErrPrefix+`: oauth2code: `+malformedMIMELineReason, LoggedError(flatInner))

	multiInner := &EndpointError{
		Endpoint: "https://idp.example/mcp?secret=3",
		Err:      fmt.Errorf("%s: %w %w", `malformed MIME header line: "Location: secret-3"`, io.EOF, errors.New("other")),
	}
	s.Equal(endpointErrPrefix+`: `+malformedMIMELineReason, LoggedError(multiInner))

	nonLeafURLInner := &EndpointError{
		Endpoint: "https://idp.example/mcp?secret=4",
		Err:      singleWrapStub{msg: `malformed MIME header line: "Location: secret-4": ` + innerURL.Err.Error(), err: innerURL.Err},
	}
	s.Equal(endpointErrPrefix+`: `+malformedMIMELineReason, LoggedError(nonLeafURLInner))
}

func (s *LoggedErrorHostsSuite) TestMalformedMIMEHeaderErrorsCollapseAcrossWrappersAndEarliestPrefix() {
	const (
		rawLine      = `malformed MIME header line: "Location: /path\x7f/secret-tok=5"`
		endpointURL  = "https://idp.example/oauth?tok=1"
		siblingText  = "upstream timeout"
		oauthPrefix  = "oauth2code: "
		loggedPrefix = `Post "https://idp.example": `
		eofSuffix    = ": eof"
	)

	s.Equal(malformedMIMELineReason, LoggedError(hostsLoggedStub{singleWrapStub{msg: rawLine}}))
	s.Equal(malformedMIMELineReason, LoggedError(hostsMultiWrapStub{multiWrapStub{msg: rawLine}}))
	s.Equal(malformedMIMELineReason, LoggedError(hostsMultiWrapStub{multiWrapStub{msg: rawLine, errs: []error{nil}}}))
	s.Equal(malformedMIMELineReason, LoggedError(hostsLoggedStub{singleWrapStub{msg: rawLine + ": EOF", err: io.EOF}}))
	pctVErr := fmt.Errorf("%s%v", oauthPrefix, textproto.ProtocolError(rawLine))
	s.Equal(oauthPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{pctVErr}))
	s.Equal(http1BrokenPrefix+http1BrokenPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{errors.New(http1BrokenPrefix + http1BrokenPrefix + rawLine)}))

	joinedPctV := errors.Join(pctVErr, errors.New(siblingText))
	s.Equal(oauthPrefix+malformedMIMELineReason+"\n"+siblingText, LoggedError(hostsLoggedStub{joinedPctV}))
	s.Equal(oauthPrefix+oauthPrefix+malformedMIMELineReason+"\n"+siblingText, LoggedError(hostsLoggedStub{fmt.Errorf("%s%w", oauthPrefix, joinedPctV)}))
	s.Equal(loggedPrefix+oauthPrefix+malformedMIMELineReason+"\n"+siblingText, LoggedError(hostsLoggedStub{&url.Error{Op: "Post", URL: endpointURL, Err: joinedPctV}}))

	innerURL := &url.Error{Op: "Get", URL: "https://other.example/p?t=1", Err: errors.New("eof")}
	nonLeafInner := singleWrapStub{msg: rawLine + ": " + innerURL.Error(), err: innerURL}
	nonLeafURL := &url.Error{
		Op:  "Post",
		URL: endpointURL,
		Err: nonLeafInner,
	}
	s.Equal(loggedPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{nonLeafURL}))

	s.Equal(malformedMIMELineReason, LoggedError(hostsMultiWrapStub{multiWrapStub{msg: rawLine + eofSuffix, errs: []error{io.EOF}}}))
	s.Equal(malformedMIMELineReason, LoggedError(hostsLoggedStub{nonLeafInner}))
	s.Equal("wrapped: "+malformedMIMELineReason, LoggedError(fmt.Errorf("wrapped: %w", hostsLoggedStub{nonLeafInner})))
	s.Equal(malformedMIMELineReason+"\n"+siblingText, LoggedError(hostsLoggedStub{errors.Join(nonLeafInner, errors.New(siblingText))}))

	nonLeafEOF := &url.Error{
		Op:  "Post",
		URL: endpointURL,
		Err: singleWrapStub{msg: rawLine + eofSuffix, err: io.EOF},
	}
	s.Equal(loggedPrefix+malformedMIMELineReason, LoggedError(hostsLoggedStub{nonLeafEOF}))

	const (
		quotedColon  = `: "`
		secretSuffix = `: secret"`
	)
	s.Equal(outerErrorPrefix+malformedMIMELineReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + malformedMIMELineReason + quotedColon + malformedMIMEInitialReason + secretSuffix)}))
	s.Equal(outerErrorPrefix+malformedMIMEInitialReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + malformedMIMEInitialReason + quotedColon + malformedMIMELineReason + secretSuffix)}))
	s.Equal(outerErrorPrefix+malformedMIMEMissingColonReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + malformedMIMEMissingColonReason + quotedColon + malformedMIMELineReason + secretSuffix)}))
	s.Equal(malformedMIMEInitialReason,
		LoggedError(hostsLoggedStub{errors.New(malformedMIMEInitialReason + `: "secret-tok=6; ` + malformedMIMELineReason + `: x"`)}))
}

func (s *LoggedErrorHostsSuite) TestMalformedHTTPResponseErrorsCollapseAndKeepProseControls() {
	const (
		colonDelim             = ":"
		quoteDelim             = ` "`
		gotDelim               = "; got ["
		multipleCLPartialProse = multipleContentLengthReason + "; got error"
	)

	s.assertCollapsedPrefix(unsupportedTEReason, colonDelim, quoteDelim)
	s.assertCollapsedPrefix(tooManyTEReason, colonDelim, quoteDelim)
	s.assertCollapsedPrefix(malformedHTTPResponseReason, quoteDelim, colonDelim)
	s.assertCollapsedPrefix(malformedHTTPStatusReason, quoteDelim, colonDelim)
	s.assertCollapsedPrefix(malformedHTTPVersionReason, quoteDelim, colonDelim)
	s.assertCollapsedPrefix(badContentLengthReason, quoteDelim, colonDelim)
	s.assertCollapsedPrefix(invalidEmptyContentLengthReason, quoteDelim, colonDelim)
	s.assertCollapsedPrefix(multipleContentLengthReason, gotDelim, colonDelim)
	s.assertCollapsedPrefix(badTrailerKeyReason, quoteDelim, colonDelim)

	s.Equal(multipleCLPartialProse, LoggedError(hostsLoggedStub{errors.New(multipleCLPartialProse)}))
	s.Equal(outerErrorPrefix+malformedHTTPStatusReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + malformedHTTPStatusReason + ` "bad: ` + malformedMIMELineReason + `: x"`)}))
	s.Equal(outerErrorPrefix+unsupportedTEReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + unsupportedTEReason + `: "` + malformedHTTPResponseReason + ` \"x\""`)}))
	s.Equal(outerErrorPrefix+tooManyTEReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + tooManyTEReason + `: "` + malformedHTTPResponseReason + ` \"x\""`)}))
	s.Equal(outerErrorPrefix+multipleContentLengthReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + multipleContentLengthReason + gotDelim + `["bad: ` + tooManyTEReason + `: x"]`)}))
	s.Equal(outerErrorPrefix+malformedMIMELineReason,
		LoggedError(hostsLoggedStub{errors.New(outerErrorPrefix + malformedMIMELineReason + `: "` + badContentLengthReason + ` \"x\""`)}))
	s.Equal(malformedHTTPResponseReason,
		LoggedError(hostsLoggedStub{errors.New(malformedHTTPResponseReason + ` "secret; ` + malformedMIMELineReason + `: x"`)}))
	s.Equal(multipleContentLengthReason,
		LoggedError(hostsLoggedStub{errors.New(multipleContentLengthReason + gotDelim + `["secret; ` + malformedMIMELineReason + `: x"]`)}))
}

func (s *LoggedErrorHostsSuite) assertCollapsedPrefix(reason, delim, wrongDelim string) {
	const secretSuffix = `secret-val=1"`
	raw := reason + delim + secretSuffix
	s.Equal(reason, LoggedError(hostsLoggedStub{errors.New(raw)}))
	wrapped := &url.Error{Op: "Post", URL: idpEndpointURL, Err: errors.New(http1BrokenPrefix + raw)}
	s.Equal(loggedIDPPrefix+http1BrokenPrefix+reason, LoggedError(hostsLoggedStub{wrapped}))
	s.Equal(reason+proseSuffix, LoggedError(hostsLoggedStub{errors.New(reason + proseSuffix)}))
	wrongRaw := reason + wrongDelim + secretSuffix
	s.Equal(wrongRaw, LoggedError(hostsLoggedStub{errors.New(wrongRaw)}))
}
