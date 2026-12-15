//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
)

// ActivityKeySuite checks scoped Management API tokens. A token with activity:read reaches the
// activity, usage and credit routes and gets 403 on every other manage route. A token with
// manage reaches all of them. Both signing keys work during a rotation.
type ActivityKeySuite struct {
	RouterSuite
}

func TestActivityKeySuite(t *testing.T) {
	runSuite(t, new(ActivityKeySuite))
}

func (s *ActivityKeySuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ActivityKeySuite) activityPaths() []string {
	day := daysAgo(1, 0)
	return []string{activityPath(day, day, 1), "/v1/manage/orgs/" + s.app.organization.ID + "/activity"}
}

func (s *ActivityKeySuite) bearer(token string) *testClient {
	h := http.Header{}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return &testClient{suite: &s.RouterSuite, header: h, kind: noCredential}
}

func (s *ActivityKeySuite) TestEitherRotatedManageKeyReadsBothActivityRoutes() {
	for _, pair := range []struct{ kid, secret string }{
		{suiteManageKeyID, suiteManageKey},
		{suitePreviousManageKeyID, suitePreviousManageKey},
	} {
		tok := s.manageToken(pair.kid, pair.secret, auth.ScopeActivityRead, "digest-job", "Digest")
		for _, path := range s.activityPaths() {
			status, body := s.bearer(tok).call(http.MethodGet, path, nil)
			s.Equal(http.StatusOK, status, pair.kid+" "+path+": "+string(body))
		}
	}
}

func (s *ActivityKeySuite) TestManageScopeAlsoReadsBothActivityRoutes() {
	caller := s.manageClient(auth.ScopeManage, "staff:1", "Staff")
	for _, path := range s.activityPaths() {
		s.Equal(http.StatusOK, caller.do(http.MethodGet, path, nil, nil), path)
	}
}

func (s *ActivityKeySuite) TestUnauthenticatedAndWrongTokensAreRefused() {
	wrongSecret := s.manageToken(suiteManageKeyID, suiteManageKey+"-bad", auth.ScopeActivityRead, "job", "")
	unknownKid := s.manageToken("m99", suiteManageKey, auth.ScopeActivityRead, "job", "")
	for name, caller := range map[string]*testClient{
		"wrong secret":     s.bearer(wrongSecret),
		"unknown kid":      s.bearer(unknownKid),
		"no token":         s.bearer(""),
		"an app's backend": s.serverClient,
		"an end user":      s.client,
	} {
		s.Run(name, func() {
			for _, path := range s.activityPaths() {
				s.refused(caller, http.MethodGet, path, http.StatusUnauthorized)
			}
		})
	}
}

func (s *ActivityKeySuite) TestActivityReadScopeReachesNoOtherManageRoute() {
	for _, pair := range []struct{ kid, secret string }{
		{suiteManageKeyID, suiteManageKey},
		{suitePreviousManageKeyID, suitePreviousManageKey},
	} {
		tok := s.manageToken(pair.kid, pair.secret, auth.ScopeActivityRead, "digest-job", "")
		caller := s.bearer(tok)
		s.refused(caller, http.MethodGet, "/v1/manage/use-cases", http.StatusForbidden)
		s.refused(caller, http.MethodPost, "/v1/manage/stats/rollup", http.StatusForbidden)
		s.refused(caller, http.MethodGet, "/v1/manage/status", http.StatusForbidden)
		s.refused(caller, http.MethodGet, "/v1/phone/use-cases", http.StatusUnauthorized)
	}
	// Control: manage scope reaches them.
	s.Equal(http.StatusOK, s.staffClient().do(http.MethodGet, "/v1/manage/use-cases", nil, nil))
}

// Defect: an operation that the spec keeps to the manage scope is reached with activity:read, or
// one that lists activity:read is refused to it. The route group grants the scope to every
// operation it mounts, so only the spec tells which operation is meant for it.
func (s *ActivityKeySuite) TestActivityReadScopeReachesExactlyTheOperationsTheSpecListsItFor() {
	caller := s.bearer(s.manageToken(suiteManageKeyID, suiteManageKey, auth.ScopeActivityRead, "digest-job", ""))
	pathParam := regexp.MustCompile(`\{[^}]*\}`)
	reached, kept := 0, 0
	for path, item := range (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Paths {
		if !strings.HasPrefix(path, "/v1/manage/") {
			continue
		}
		for _, operation := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if operation == nil {
				continue
			}
			named := operation.Method + " " + path
			status, body := caller.call(operation.Method, pathParam.ReplaceAllString(path, "x"), nil)
			if listsActivityRead(operation) {
				reached++
				s.NotContains([]int{http.StatusUnauthorized, http.StatusForbidden}, status, "activity:read is refused on "+named+", which the spec lists it for: "+string(body))
			} else {
				kept++
				s.Equal(http.StatusForbidden, status, "activity:read reached "+named+", which the spec keeps to manage: "+string(body))
			}
		}
	}
	s.GreaterOrEqual(reached, 4, "the two activity routes, usage and credits")
	s.GreaterOrEqual(kept, 7, "the manage-only routes")
}

func listsActivityRead(operation *huma.Operation) bool {
	for _, requirement := range operation.Security {
		if slices.Contains(requirement["ManageAuth"], auth.ScopeActivityRead) {
			return true
		}
	}
	return false
}

// Defect: the 403 for the activity:read scope names only the activity operations, so the caller
// does not learn that it also reaches the usage and credit reports.
func (s *ActivityKeySuite) TestTheRefusalOfTheActivityReadScopeNamesTheOperationsItReaches() {
	caller := s.bearer(s.manageToken(suiteManageKeyID, suiteManageKey, auth.ScopeActivityRead, "digest-job", ""))

	status, message := caller.failure(http.MethodGet, "/v1/manage/status", nil)

	s.Equal(http.StatusForbidden, status)
	s.Equal(`the scope claim of the management JWT does not allow this operation: use the scope "manage", or "activity:read" for the activity, usage and credit operations`, message)
}

func (s *ActivityKeySuite) refused(caller *testClient, method, path string, wantStatus int) {
	status, body := caller.call(method, path, nil)
	s.Require().Equal(wantStatus, status, method+" "+path+": "+string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered), string(body))
	for _, secret := range []string{suiteManageKey, suitePreviousManageKey} {
		s.NotContains(string(body), secret, path)
	}
}
