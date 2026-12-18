package core

import (
	"slices"
	"strings"
)

// signInAndCredentials takes a sign-in (oauth2_code) on the login host of its region and client
// credentials on the org's own host, as salesforce.yaml revision 4 did. Nothing reads team.
const signInAndCredentials = `id: example
revision: 1
name: Example
schemes: [oauth2_code, oauth2_client_credentials]
inputs:
  - name: region
    enum: [eu, us]
    default: eu
  - name: org
    pattern: '[a-z]+\.example\.com'
    optional: true
  - name: team
    pattern: '[a-z]+'
    optional: true
vars:
  login:
    from: region
    values:
      eu: login.eu.example.com
      us: login.us.example.com
endpoints:
  token: https://{login}/token
  mcp: https://mcp.example.com/mcp
scheme_endpoints:
  oauth2_client_credentials:
    token: https://{org}/token
    mcp: https://mcp.example.com/mcp
scopes:
  list: [read]
tool_sources:
  - kind: mcp
    endpoint: mcp
`

const (
	signInScheme      = "oauth2_code"
	credentialsScheme = "oauth2_client_credentials"
)

// signIn is signInAndCredentials at revision 1, or at revision 2 changed by change.
func (s *ManifestSuite) signIn(change func(*Manifest)) Manifest {
	m, err := ParseManifest([]byte(signInAndCredentials))
	s.Require().NoError(err)
	if change != nil {
		m.Revision = 2
		change(&m)
	}
	return m
}

// withoutInput drops the input name from m.
func withoutInput(m *Manifest, name string) {
	m.Inputs = slices.DeleteFunc(slices.Clone(m.Inputs), func(in Input) bool { return in.Name == name })
}

// withoutCredentials is salesforce.yaml revision 5's change: client credentials go, with their
// endpoints and the org input only they read.
func withoutCredentials(m *Manifest) {
	m.Schemes, m.SchemeEndpoints = []string{signInScheme}, nil
	withoutInput(m, "org")
}

// Defect caught: every sign-in connection shown as outdated once client credentials are dropped.
func (s *ManifestSuite) TestARevisionDroppingAnotherSchemeReadsTheSameForASignIn() {
	later := s.signIn(withoutCredentials)

	s.True(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.False(s.signIn(nil).ReadsAsConnection(later), "the whole manifest still differs")
}

func (s *ManifestSuite) TestARevisionDroppingTheConnectionsOwnSchemeReadsOtherwise() {
	s.False(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, s.signIn(withoutCredentials)))
}

func (s *ManifestSuite) TestARevisionDroppingAnInputNothingReadsReadsTheSameForEitherScheme() {
	later := s.signIn(func(m *Manifest) { withoutInput(m, "team") })

	s.True(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.True(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, later))
}

// Defect caught: a pinned revision whose inputs were all dropped was left with an empty list,
// which differed from the later revision's nil list.
func (s *ManifestSuite) TestARevisionDroppingTheOnlyInputReadsTheSame() {
	pinned, err := ParseManifest(minimal("inputs:\n  - name: team\n    pattern: '[a-z]+'\n    optional: true\n"))
	s.Require().NoError(err)
	later, err := ParseManifest([]byte(strings.Replace(string(minimal("")), "revision: 1", "revision: 2", 1)))
	s.Require().NoError(err)

	s.True(pinned.ReadsAsSchemeConnection(signInScheme, later))
}

// The sign-in's endpoints read region through the login var, so a revision that drops region
// has other endpoints.
func (s *ManifestSuite) TestARevisionDroppingAnInputTheSchemesEndpointsReadReadsOtherwise() {
	later := s.signIn(func(m *Manifest) {
		withoutInput(m, "region")
		m.Vars = nil
		m.Endpoints = map[string]string{"token": "https://login.example.com/token", "mcp": "https://mcp.example.com/mcp"}
	})

	s.False(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
}

func (s *ManifestSuite) TestARevisionChangingOnlyAnotherSchemesEndpointsReadsTheSame() {
	later := s.signIn(func(m *Manifest) {
		m.SchemeEndpoints = map[string]map[string]string{credentialsScheme: {
			"token": "https://{org}/oauth/token", "mcp": "https://mcp.example.com/mcp"}}
	})

	s.True(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.False(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, later))
}

// Only the sign-in reads the shared endpoints: client credentials have their own scheme_endpoints,
// so a change to the shared ones leaves them current.
func (s *ManifestSuite) TestARevisionChangingOnlyEndpointsReadsOtherwiseOnlyForTheSchemeThatUsesThem() {
	later := s.signIn(func(m *Manifest) {
		m.Endpoints = map[string]string{"token": "https://{login}/oauth/token", "mcp": "https://mcp.example.com/mcp"}
	})

	s.False(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.True(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, later))
}

// An added input counts: a connection made without a required one cannot resolve the later
// revision, so it is not shown as current.
func (s *ManifestSuite) TestARevisionAddingARequiredInputReadsOtherwise() {
	later := s.signIn(func(m *Manifest) { m.Inputs = append(m.Inputs, Input{Name: "tenant", Pattern: "[a-z]+"}) })

	s.False(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	_, err := later.ResolveStored(signInScheme, map[string]string{"region": "eu"}, nil)
	s.EqualError(err, "inputs.tenant must not be empty")
}

// Control: what ReadsAsConnection counts still counts for a connection of one scheme.
func (s *ManifestSuite) TestARevisionAskingForOtherScopesReadsOtherwiseForEitherScheme() {
	later := s.signIn(func(m *Manifest) { m.Scopes.List = []string{"read", "write"} })

	s.False(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.False(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, later))
}

// Control: a label only the catalog shows still does not count.
func (s *ManifestSuite) TestARevisionChangingOnlyAnInputsLabelReadsTheSameForEitherScheme() {
	later := s.signIn(func(m *Manifest) { m.Inputs[1].Label = "Org host" })

	s.True(s.signIn(nil).ReadsAsSchemeConnection(signInScheme, later))
	s.True(s.signIn(nil).ReadsAsSchemeConnection(credentialsScheme, later))
}

func (s *ManifestSuite) TestReadsAsSchemeConnectionLeavesBothManifestsAsTheyWere() {
	pinned, later := s.signIn(nil), s.signIn(func(m *Manifest) { withoutInput(m, "team") })

	pinned.ReadsAsSchemeConnection(credentialsScheme, later)

	s.Equal(s.signIn(nil), pinned)
	s.Equal(s.signIn(func(m *Manifest) { withoutInput(m, "team") }), later)
}

// Defect caught: a consent on a revision that dropped an input the connection stored failed
// with 500, since Resolve refuses an input the manifest does not declare.
func (s *ManifestSuite) TestAStoredInputTheRevisionDroppedIsLeftOut() {
	latest := s.signIn(withoutCredentials)
	stored := map[string]string{"region": "us", "org": "acme.example.com"}

	resolved, err := latest.ResolveStored(signInScheme, stored, nil)

	s.Require().NoError(err)
	s.Equal(map[string]string{"region": "us"}, resolved.Inputs)
	s.Equal("https://login.us.example.com/token", resolved.Endpoints["token"])
	s.Equal(map[string]string{"region": "us", "org": "acme.example.com"}, stored, "the caller's map is as it was")
	_, err = latest.Resolve(signInScheme, stored, nil)
	s.EqualError(err, `the connector with ID "example" has no input "org"`)
}

func (s *ManifestSuite) TestAStoredValueTheRevisionNoLongerCapturesIsLeftOut() {
	latest := s.signIn(func(m *Manifest) {
		m.Capture = []CaptureRule{{Name: "team_id", From: FromTokenResponse, Path: "$.team.id"}}
	})
	stored := map[string]string{"team_id": "T1", "user_id": "U1"}

	resolved, err := latest.ResolveStored(signInScheme, nil, stored)

	s.Require().NoError(err)
	s.Equal(map[string]string{"team_id": "T1"}, resolved.Metadata)
	s.Equal(map[string]string{"team_id": "T1", "user_id": "U1"}, stored, "the caller's map is as it was")
}

// Only what the revision does not declare is left out: a declared input with a value it no
// longer takes, or a scheme it no longer has, is still refused.
func (s *ManifestSuite) TestAStoredInputTheRevisionStillDeclaresIsStillChecked() {
	latest := s.signIn(withoutCredentials)

	_, err := latest.ResolveStored(signInScheme, map[string]string{"region": "mars"}, nil)
	s.EqualError(err, `inputs.region must be "eu" or "us"`)
	_, err = latest.ResolveStored(credentialsScheme, map[string]string{"org": "acme.example.com"}, nil)
	s.EqualError(err, `the connector with ID "example" has no auth scheme "oauth2_client_credentials"`)
}

// A connection with no captured values resolves with a nil Metadata, as Resolve gives it, so the
// resolved manifest's JSON keeps "Metadata":null.
func (s *ManifestSuite) TestAStoredConnectionWithoutCapturedValuesResolvesWithNone() {
	resolved, err := s.signIn(nil).ResolveStored(signInScheme, map[string]string{"region": "eu"}, nil)

	s.Require().NoError(err)
	s.Nil(resolved.Metadata)
}
