package api

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SteppedUpSuite is what a step-up's authorize request asks for (steppedUp, AI-854).
type SteppedUpSuite struct {
	suite.Suite
	connection store.ConnectorConnection
}

func TestSteppedUpSuite(t *testing.T) {
	suite.Run(t, new(SteppedUpSuite))
}

func (s *SteppedUpSuite) SetupTest() {
	s.connection = store.ConnectorConnection{GrantedScopes: []string{"files:read", "profile"}}
}

func (s *SteppedUpSuite) TestAUnionManifestAsksForItsListTheGrantAndTheMissingScopes() {
	manifest := core.ResolvedManifest{Scopes: core.ScopePolicy{List: []string{"files:read"}, StepUpUnion: true}}

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"files:write"}}, nil)
	s.Require().NoError(err)

	s.Equal([]string{"files:read", "profile", "files:write"}, asked.Scopes.List)
}

func (s *SteppedUpSuite) TestWithoutUnionOnlyTheScopesTheProviderAskedForAreAsked() {
	manifest := core.ResolvedManifest{Scopes: core.ScopePolicy{List: []string{"files:read"}}}

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"files:write"}}, nil)
	s.Require().NoError(err)

	s.Equal([]string{"files:write"}, asked.Scopes.List)
}

func (s *SteppedUpSuite) TestAClaimsChallengeIsTheClaimsParameterAndLeavesTheManifestsOwnAlone() {
	params := map[string]string{"access_type": "offline"}
	manifest := core.ResolvedManifest{Scopes: core.ScopePolicy{List: []string{"files:read"}}, AuthorizeParams: params}

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Claims: `{"access_token":{}}`}, nil)
	s.Require().NoError(err)

	s.Equal(map[string]string{"access_type": "offline", "claims": `{"access_token":{}}`}, asked.AuthorizeParams)
	s.Equal(map[string]string{"access_type": "offline"}, params, "the manifest's map is not written")
	s.Equal([]string{"files:read"}, asked.Scopes.List, "no scope asked, so the manifest's own")
}

// subsetted is a manifest whose app asks for chat:write and files:read of its three scopes.
func (s *SteppedUpSuite) subsetted(union bool) (core.ResolvedManifest, []string) {
	subset := []string{"chat:write", "files:read"}
	return core.ResolvedManifest{Scopes: core.ScopePolicy{List: subset, StepUpUnion: union, Narrowable: true}}, subset
}

func (s *SteppedUpSuite) TestAStepUpInsideTheSubsetAsksForWhatTheProviderAskedFor() {
	manifest, subset := s.subsetted(false)

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"files:read"}}, subset)

	s.Require().NoError(err)
	s.Equal([]string{"files:read"}, asked.Scopes.List)
}

// The provider asked for channels:history too, which the app does not ask for, so the step-up
// asks only for chat:write, which the connection does not hold.
func (s *SteppedUpSuite) TestAStepUpPartlyOutsideTheSubsetAsksOnlyForThePartInsideIt() {
	manifest, subset := s.subsetted(false)

	asked, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "chat:write"}}, subset)

	s.Require().NoError(err)
	s.Equal([]string{"chat:write"}, asked.Scopes.List)
}

// The connection already holds files:read, so the step-up leaves it out and asks for chat:write.
func (s *SteppedUpSuite) TestAStepUpPartlyOutsideTheSubsetAsksOnlyForTheScopesInsideItThatAreNotGranted() {
	manifest, subset := s.subsetted(false)

	asked, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "files:read", "chat:write"}}, subset)

	s.Require().NoError(err)
	s.Equal([]string{"chat:write"}, asked.Scopes.List)
}

// The part of the challenge inside the subset is granted already, so a consent would ask for
// nothing new and the call would fail again: the answer is the one for a challenge wholly
// outside the subset. The union manifest is refused the same way.
func (s *SteppedUpSuite) TestAStepUpWhoseInsidePartIsGrantedAlreadyIsRefusedNamingTheScopesOutside() {
	for _, union := range []bool{false, true} {
		manifest, subset := s.subsetted(union)
		s.connection.ID, s.connection.ConnectorID = "conn_1", "slack"

		_, err := steppedUp(manifest, s.connection,
			core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "files:read"}}, subset)

		refusal, ok := errors.AsType[APIError](err)
		s.Require().True(ok, "union %v: %v", union, err)
		s.Equal(ErrorTypeConflict, refusal.Type, union)
		s.Equal(codeScopeSubsetOutdated, refusal.Code, union)
		s.Equal(`the connection with ID "conn_1" needs scopes that the app does not ask for ("channels:history"): `+
			"add them with PUT /v1/agents/connectors/slack/scopes", refusal.Message, union)
	}
}

// A union step-up whose inside part is not granted yet asks for the subset's scopes, as it does
// when nothing is outside.
func (s *SteppedUpSuite) TestAUnionStepUpPartlyOutsideTheSubsetAsksForTheSubset() {
	manifest, subset := s.subsetted(true)

	asked, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "chat:write"}}, subset)

	s.Require().NoError(err)
	s.Equal(subset, asked.Scopes.List)
}

// A union step-up keeps no granted scope outside the subset either: profile is granted but
// not asked for.
func (s *SteppedUpSuite) TestAUnionStepUpAsksForNothingOutsideTheSubset() {
	manifest, subset := s.subsetted(true)

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"chat:write"}}, subset)

	s.Require().NoError(err)
	s.Equal([]string{"chat:write", "files:read"}, asked.Scopes.List)
}

func (s *SteppedUpSuite) TestAStepUpWhollyOutsideTheSubsetIsRefusedNamingTheScopes() {
	manifest, subset := s.subsetted(false)
	s.connection.ID, s.connection.ConnectorID = "conn_1", "slack"

	_, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "groups:history"}}, subset)

	refusal, ok := errors.AsType[APIError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ErrorTypeConflict, refusal.Type)
	s.Equal(codeScopeSubsetOutdated, refusal.Code)
	s.Equal(`the connection with ID "conn_1" needs scopes that the app does not ask for ("channels:history", "groups:history"): `+
		"add them with PUT /v1/agents/connectors/slack/scopes", refusal.Message)
}

// A claims challenge names no scope, so a subset leaves it as it was.
func (s *SteppedUpSuite) TestAClaimsChallengeWithASubsetAsksForTheSubset() {
	manifest, subset := s.subsetted(false)

	asked, err := steppedUp(manifest, s.connection, core.Outcome{Kind: core.OutcomeScopeRequired, Claims: `{"access_token":{}}`}, subset)

	s.Require().NoError(err)
	s.Equal(subset, asked.Scopes.List)
}

// Neither inside scope is granted, so the step-up asks for both and not only the first.
func (s *SteppedUpSuite) TestAStepUpPartlyOutsideTheSubsetAsksForEveryScopeInsideItThatIsNotGranted() {
	manifest, subset := s.subsetted(false)
	s.connection.GrantedScopes = []string{"profile"}

	asked, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "chat:write", "files:read"}}, subset)

	s.Require().NoError(err)
	s.Equal([]string{"chat:write", "files:read"}, asked.Scopes.List)
}

// The connection holds files:all, which covers files:read, so the inside part is granted
// already and the step-up is refused. Only the manifest's covered_by says so.
func (s *SteppedUpSuite) TestAStepUpWhoseInsideScopeIsCoveredByAGrantedOneIsRefused() {
	manifest, subset := s.subsetted(false)
	manifest.Scopes.CoveredBy = map[string][]string{"files:read": {"files:all"}}
	s.connection.ID, s.connection.ConnectorID = "conn_1", "slack"
	s.connection.GrantedScopes = []string{"files:all"}

	_, err := steppedUp(manifest, s.connection,
		core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"channels:history", "files:read"}}, subset)

	refusal, ok := errors.AsType[APIError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(codeScopeSubsetOutdated, refusal.Code)
}
