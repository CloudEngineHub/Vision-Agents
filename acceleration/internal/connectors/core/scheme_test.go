package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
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
