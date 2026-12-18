//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ManageSuite tests the Management API (/v1/manage/*): HS256 JWT auth, key rotation, scopes,
// actor claims, OpenAPI tags/security, and organization/app upserts.
type ManageSuite struct {
	RouterSuite
	staff         *testClient
	actorID       string
	selectOrgHook *pauseManageOrgSelectHook
}

func TestManageSuite(t *testing.T) {
	runSuite(t, new(ManageSuite))
}

func (s *ManageSuite) SetupSuite() {
	s.selectOrgHook = &pauseManageOrgSelectHook{}
	s.queryHooks = append(s.queryHooks, s.selectOrgHook)
	s.RouterSuite.SetupSuite()
}

func (s *ManageSuite) SetupTest() {
	s.useFixture("standard")
	s.actorID = "staff:" + s.utils.uuid()
	s.staff = s.manageClient(auth.ScopeManage, s.actorID, "")
}

func (s *ManageSuite) TestAManagementCallWithValidJWTIsAnswered() {
	var status ManageStatus
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, "/v1/manage/status", nil, &status))

	s.Equal(s.actorID, status.Actor)
	s.Empty(status.Name, "the call named no one")
	s.Equal(auth.ScopeManage, status.Scope)
	s.Equal(suiteManageKeyID, status.KeyID)
}

func (s *ManageSuite) TestAManagementCallWithoutATokenIsRefused() {
	caller := &testClient{suite: &s.RouterSuite, kind: noCredential, header: http.Header{}}

	status, body := caller.call(http.MethodGet, "/v1/manage/status", nil)

	s.Equal(http.StatusUnauthorized, status)
	s.NotContains(string(body), suiteManageKey)
}

func (s *ManageSuite) TestAManagementCallWithWrongSecretIsRefused() {
	badTok := s.manageToken(suiteManageKeyID, suiteManageKey+"-wrong", auth.ScopeManage, s.actorID, "Staff")
	caller := &testClient{suite: &s.RouterSuite, kind: noCredential, header: http.Header{"Authorization": {"Bearer " + badTok}}}

	status, body := caller.call(http.MethodGet, "/v1/manage/status", nil)

	s.Equal(http.StatusUnauthorized, status)
	s.NotContains(string(body), suiteManageKey)
}

func (s *ManageSuite) TestAManagementCallWithExpiredTokenIsRefused() {
	tok, err := auth.SignManageToken(suiteManageKeyID, suiteManageKey, auth.ManageClaims{
		Scope:     auth.ScopeManage,
		ActorID:   s.actorID,
		IssuedAt:  time.Now().Add(-2 * time.Hour),
		ExpiresAt: time.Now().Add(-time.Hour),
	})
	s.Require().NoError(err)
	caller := &testClient{suite: &s.RouterSuite, kind: noCredential, header: http.Header{"Authorization": {"Bearer " + tok}}}

	s.Equal(http.StatusUnauthorized, caller.do(http.MethodGet, "/v1/manage/status", nil, nil))
}

func (s *ManageSuite) TestAManagementCallWithPreviousKeySucceedsDuringRotation() {
	tok := s.manageToken(suitePreviousManageKeyID, suitePreviousManageKey, auth.ScopeManage, s.actorID, "Rotator")
	caller := &testClient{suite: &s.RouterSuite, kind: noCredential, header: http.Header{"Authorization": {"Bearer " + tok}}}

	var status ManageStatus
	s.Require().Equal(http.StatusOK, caller.do(http.MethodGet, "/v1/manage/status", nil, &status))
	s.Equal(s.actorID, status.Actor)
	s.Equal("Rotator", status.Name)
	s.Equal(suitePreviousManageKeyID, status.KeyID)
}

func (s *ManageSuite) TestAnActivityReadScopeCannotReachManageOnlyOperations() {
	reader := s.manageClient(auth.ScopeActivityRead, s.actorID, "Digest Job")

	s.Equal(http.StatusForbidden, reader.do(http.MethodGet, "/v1/manage/status", nil, nil))
	s.Equal(http.StatusForbidden, reader.do(http.MethodGet, "/v1/manage/use-cases", nil, nil))
}

func (s *ManageSuite) TestTheAuditKeepsAManagementChangeWithTheClaimsNameAndNoApp() {
	caller := s.manageClient(auth.ScopeManage, s.actorID, "Łukasz")
	var status ManageStatus
	s.Require().Equal(http.StatusOK, caller.do(http.MethodGet, "/v1/manage/status", nil, &status))
	entry := store.AuditEntry{
		ResourceType: store.AuditResourcePriceList, ResourceID: "change-" + s.utils.uuid(),
		Action: store.AuditCreated, Source: store.AuditSourceManage,
		ActorID: status.Actor, ActorName: status.Name,
		Changes: []store.AuditChange{{Field: "unit_price_micros", After: 1}},
	}

	s.Require().NoError(s.store.AuditEntries.Insert(s.T().Context(), &entry))

	var kept store.AuditEntry
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&kept).Where("id = ?", entry.ID).Scan(s.T().Context()))
	s.Equal("price_list", kept.ResourceType)
	s.Equal("manage", kept.Source)
	s.Empty(kept.CustomerID)
	s.Equal(s.actorID, kept.ActorID)
	s.Equal("Łukasz", kept.ActorName)
}

func (s *ManageSuite) TestAnAppCredentialDoesNotReachManagement() {
	backend := s.serverClient.from("dashboard", "volt-7", "Ada Lovelace")

	s.Equal(http.StatusUnauthorized, backend.do(http.MethodGet, "/v1/manage/status", nil, nil))
	s.Equal(http.StatusUnauthorized, s.client.do(http.MethodGet, "/v1/manage/status", nil, nil))
}

func (s *ManageSuite) TestUpsertOrganizationAndAppViaManageAPI() {
	orgID := "org-manage-" + s.utils.uuid()
	appID := "app-manage-" + s.utils.uuid()

	var org ManagedOrganization
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme Corp", Tier: "enterprise"}, &org))
	s.Equal(orgID, org.ID)
	s.Equal("Acme Corp", org.Name)
	s.Equal("enterprise", org.Tier)

	// Update tier idempotently.
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme Inc", Tier: "scale"}, &org))
	s.Equal("Acme Inc", org.Name)
	s.Equal("scale", org.Tier)

	// Upsert app under org.
	var app ManagedApp
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/apps/"+appID,
		UpsertAppRequest{OrganizationID: orgID, Name: "Prod App"}, &app))
	s.Equal(appID, app.ID)
	s.Equal(orgID, app.OrganizationID)
	s.Equal("Prod App", app.Name)

	stored, err := s.store.Apps.Get(context.Background(), appID)
	s.Require().NoError(err)
	s.Equal(orgID, stored.OrganizationID)
	s.Equal("Prod App", stored.Name)

	// Both upserts leave audit rows naming the manage actor.
	var orgEntries, appEntries []store.AuditEntry
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&orgEntries).
		Where("resource_type = ? AND resource_id = ?", store.AuditOrganization, orgID).Scan(context.Background()))
	s.Require().Len(orgEntries, 2)
	s.Empty(orgEntries[0].CustomerID)
	s.Equal(s.actorID, orgEntries[0].ActorID)
	s.Equal(store.AuditSourceManage, orgEntries[0].Source)

	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&appEntries).
		Where("resource_type = ? AND resource_id = ?", store.AuditApp, appID).Scan(context.Background()))
	s.Require().Len(appEntries, 1)
	s.Equal(s.actorID, appEntries[0].ActorID)
	s.Equal(store.AuditSourceManage, appEntries[0].Source)

	// Manage token without actor_id is rejected with 401.
	noActorTok := s.manageToken(suiteManageKeyID, suiteManageKey, auth.ScopeManage, "", "")
	noActor := &testClient{suite: &s.RouterSuite, kind: noCredential, header: http.Header{"Authorization": {"Bearer " + noActorTok}}}
	s.Equal(http.StatusUnauthorized, noActor.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "No Actor"}, nil))

	// activity:read cannot upsert orgs or apps.
	reader := s.manageClient(auth.ScopeActivityRead, s.actorID, "Reader")
	s.Equal(http.StatusForbidden, reader.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Blocked"}, nil))
	s.Equal(http.StatusForbidden, reader.do(http.MethodPut, "/v1/manage/apps/"+appID,
		UpsertAppRequest{OrganizationID: orgID, Name: "Blocked"}, nil))
}

func (s *ManageSuite) TestOrganizationAuditDoesNotLeakToCollidingApp() {
	collidingID := s.customerID()

	var org ManagedOrganization
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+collidingID,
		UpsertOrganizationRequest{Name: "Colliding Org", Tier: "scale"}, &org))

	orgType := AuditResourceType(store.AuditOrganization)
	var page AuditPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/audit/query",
		AuditQuery{Filter: &AuditFilter{ResourceType: &orgType}}, &page))
	s.Empty(page.Items, "organization audit rows must not appear in an app's audit query even when org_id == app_id")
}

func (s *ManageSuite) TestStaffOperationsAreTaggedStaffAndUseManageAuth() {
	staff := 0
	for path, item := range (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Paths {
		for _, operation := range []*huma.Operation{item.Get, item.Post, item.Put, item.Patch, item.Delete} {
			if operation == nil {
				continue
			}
			if staffOperation(operation) {
				staff++
			}
			named := operation.Method + " " + path
			s.Equal(staffOperation(operation), slices.Contains(operation.Tags, staffTag), named)
			s.Equal(strings.HasPrefix(path, "/v1/manage/"), staffOperation(operation), named)
			s.False(strings.HasPrefix(path, "/v1/ops/"), "legacy /v1/ops/ path must not exist: %s", named)
		}
	}
	s.GreaterOrEqual(staff, 11, "all /v1/manage operations including status, org/app upsert, and migrated ops")

	spec, err := Spec()
	s.Require().NoError(err)
	s.Contains(string(spec), "\n  /v1/manage/status:\n", "the spec keeps what the SDKs leave out")
	s.Contains(string(spec), "\n  /v1/manage/use-cases:\n")
	s.NotContains(string(spec), "\n  /v1/ops/")
}

// with is c sending value in header, or not sending header at all when value is empty.
func (c *testClient) with(header, value string) *testClient {
	named := *c
	named.header = c.header.Clone()
	named.header.Del(header)
	if value != "" {
		named.header.Set(header, value)
	}
	return &named
}

// ManageOffSuite is a router whose deployment never set ROUTER_AUTH_MANAGE_KEYS.
type ManageOffSuite struct {
	RouterSuite
}

func TestManageOffSuite(t *testing.T) {
	runSuite(t, new(ManageOffSuite))
}

func (s *ManageOffSuite) SetupSuite() {
	s.manageOff = true
	s.RouterSuite.SetupSuite()
}

func (s *ManageOffSuite) SetupTest() {
	s.useFixture("standard")
}

func (s *ManageOffSuite) TestManagementIsOffWithoutKeys() {
	tok := s.manageToken(suiteManageKeyID, suiteManageKey, auth.ScopeManage, "staff:1", "Staff")
	for _, header := range []http.Header{{}, {"Authorization": {"Bearer " + tok}}} {
		caller := &testClient{suite: &s.RouterSuite, kind: noCredential, header: header}

		for _, path := range []string{"/v1/manage/status", "/v1/manage/use-cases"} {
			status, body := caller.call(http.MethodGet, path, nil)
			s.Equal(http.StatusBadRequest, status, path)
			var answered ErrorResponse
			s.Require().NoError(json.Unmarshal(body, &answered))
			s.Equal(codeNotConfigured, answered.Error.Code)
			s.Equal(errNoManagement.Message, answered.Error.Message)
			s.NotContains(answered.Error.Message, "ROUTER_", "a caller is told no setting of the deployment")
		}
	}
}

func (s *ManageSuite) TestAnOrganizationPutWithoutATierKeepsTheStoredOne() {
	orgID := "org-manage-" + s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme", Tier: "enterprise"}, nil))

	var org ManagedOrganization
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme Inc"}, &org))

	s.Equal("Acme Inc", org.Name)
	s.Equal("enterprise", org.Tier)
	stored, err := s.store.Organizations.Get(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("enterprise", stored.Tier)
}

type pauseManageOrgSelectHook struct {
	mu               sync.Mutex
	orgID            string
	armed            bool
	entered, release chan struct{}
}

func (h *pauseManageOrgSelectHook) arm(orgID string) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.orgID, h.armed, h.entered, h.release = orgID, true, entered, release
	h.mu.Unlock()
	return entered, release
}

func (h *pauseManageOrgSelectHook) disarm() {
	h.mu.Lock()
	h.armed = false
	h.mu.Unlock()
}

func (h *pauseManageOrgSelectHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (h *pauseManageOrgSelectHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	h.mu.Lock()
	armed, orgID, entered, release := h.armed, h.orgID, h.entered, h.release
	if armed && strings.Contains(event.Query, "SELECT") && strings.Contains(event.Query, orgID) {
		h.armed = false
	} else {
		armed = false
	}
	h.mu.Unlock()
	if !armed {
		return
	}
	close(entered)
	select {
	case <-release:
	case <-time.After(5 * time.Second):
	}
}

func (s *ManageSuite) TestAnOrganizationPutWithoutATierDoesNotOverwriteConcurrentSetTier() {
	orgID := "org-manage-" + s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme", Tier: "tier-a"}, nil))

	entered, hookRelease := s.selectOrgHook.arm(orgID)
	var releaseOnce sync.Once
	release := func() {
		s.selectOrgHook.disarm()
		releaseOnce.Do(func() { close(hookRelease) })
	}
	s.T().Cleanup(release)

	type putResult struct {
		status int
		org    ManagedOrganization
	}
	done := make(chan putResult, 1)
	go func() {
		var org ManagedOrganization
		status := s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
			UpsertOrganizationRequest{Name: "Acme Inc"}, &org)
		done <- putResult{status: status, org: org}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("expected management PUT to read the stored organization before upserting")
	}

	_, err := s.store.Organizations.SetTier(context.Background(), orgID, "tier-b")
	s.Require().NoError(err)

	release()

	var res putResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("expected management PUT to complete")
	}
	s.Equal(http.StatusOK, res.status)
	s.Equal("Acme Inc", res.org.Name)
	s.Equal("tier-b", res.org.Tier)

	stored, err := s.store.Organizations.Get(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("Acme Inc", stored.Name)
	s.Equal("tier-b", stored.Tier)

	_, err = s.store.Organizations.SetTier(context.Background(), orgID, "tier-a")
	s.Require().NoError(err)
	stored, err = s.store.Organizations.Get(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("tier-a", stored.Tier)
}

func (s *ManageSuite) TestAnAppUnderAnOrganizationThatDoesNotExistIsAValidationFailure() {
	status, payload := s.staff.call(http.MethodPut, "/v1/manage/apps/app-manage-"+s.utils.uuid(),
		UpsertAppRequest{OrganizationID: "org-missing-" + s.utils.uuid(), Name: "Prod App"})

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, answered.Error.Code)
	s.Contains(answered.Error.Message, "body.organization_id")
}

func (s *ManageSuite) TestAnOrganizationAndAnAppAreAuditedAsCreatedThenUpdated() {
	orgID := "org-manage-" + s.utils.uuid()
	appID := "app-manage-" + s.utils.uuid()
	for _, name := range []string{"first", "renamed"} {
		s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
			UpsertOrganizationRequest{Name: "Acme " + name, Tier: "scale"}, nil))
		s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/apps/"+appID,
			UpsertAppRequest{OrganizationID: orgID, Name: "Prod " + name}, nil))
	}

	actions := func(resourceType, id string) []string {
		var entries []store.AuditEntry
		s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&entries).
			Where("resource_type = ? AND resource_id = ?", resourceType, id).Order("created_at").Scan(context.Background()))
		var found []string
		for _, entry := range entries {
			found = append(found, string(entry.Action))
		}
		return found
	}
	s.Equal([]string{string(store.AuditCreated), string(store.AuditUpdated)}, actions(store.AuditOrganization, orgID))
	s.Equal([]string{string(store.AuditCreated), string(store.AuditUpdated)}, actions(store.AuditApp, appID))
}

func (s *ManageSuite) TestAnOrganizationWhoseStoredRecordCannotBeReadIsNotWrittenAsNew() {
	orgID := "org-manage-" + s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme", Tier: "scale"}, nil))
	s.failQueriesAfter("FROM \"organizations\"", 0, 1)

	status, _ := s.staff.failure(http.MethodPut, "/v1/manage/organizations/"+orgID, UpsertOrganizationRequest{Name: "Renamed"})

	s.Equal(http.StatusInternalServerError, status)
	stored, err := s.store.Organizations.Get(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("Acme", stored.Name, "a read that failed is not a record that was not there")
}

// The tier policy a request is admitted under is read from a cache the upsert drops, so the
// answer after a change is the new one at once and not after the cache's TTL.
func (s *ManageSuite) TestAnUpsertDropsTheCachedTierAndTheCachedOrganizationOfAnApp() {
	ctx := context.Background()
	first, second := "org-manage-"+s.utils.uuid(), "org-manage-"+s.utils.uuid()
	appID := "app-manage-" + s.utils.uuid()
	for org, tier := range map[string]string{first: "tier-first", second: "tier-second"} {
		s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+org,
			UpsertOrganizationRequest{Name: org, Tier: tier}, nil))
	}
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/apps/"+appID,
		UpsertAppRequest{OrganizationID: first, Name: "Prod App"}, nil))
	// Admitting the app's work keeps its decision, with the organization it was read under.
	_, err := s.enforcer.Admit(ctx, routing.Owner{CustomerID: appID})
	s.Require().NoError(err)
	admitted, err := s.enforcer.Attribute(ctx, appID)
	s.Require().NoError(err)
	s.Require().Equal(first, admitted.OrganizationID)
	s.Require().Equal("tier-first", admitted.OrganizationTier)

	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/organizations/"+first,
		UpsertOrganizationRequest{Name: first, Tier: "tier-changed"}, nil))
	admitted, err = s.enforcer.Attribute(ctx, appID)
	s.Require().NoError(err)
	s.Equal("tier-changed", admitted.OrganizationTier, "the organization's upsert drops its cached tier")

	// The organization's upsert cleared every decision, so the app's is kept again.
	_, err = s.enforcer.Admit(ctx, routing.Owner{CustomerID: appID})
	s.Require().NoError(err)
	s.Require().Equal(first, s.attributedTo(appID))
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodPut, "/v1/manage/apps/"+appID,
		UpsertAppRequest{OrganizationID: second, Name: "Prod App"}, nil))
	admitted, err = s.enforcer.Attribute(ctx, appID)
	s.Require().NoError(err)
	s.Equal(second, admitted.OrganizationID, "the app's upsert drops the organization cached for it")
	s.Equal("tier-second", admitted.OrganizationTier)
}

func (s *ManageSuite) TestAManagementTokenNamesAnActorOfALimitedLengthWithNoControlCharacter() {
	for name, test := range map[string]struct {
		actor string
		want  int
	}{
		"256 characters":      {strings.Repeat("é", 256), http.StatusOK},
		"257 characters":      {strings.Repeat("é", 257), http.StatusBadRequest},
		"a control character": {"staff\x07bell", http.StatusBadRequest},
		"a new line":          {"staff\nline", http.StatusBadRequest},
	} {
		client := s.manageClient(auth.ScopeManage, test.actor, "")
		s.Equal(test.want, client.do(http.MethodGet, "/v1/manage/status", nil, nil), name)
	}
}

func (s *ManageSuite) TestARefusedActorLeavesNothingAudited() {
	orgID := "org-manage-" + s.utils.uuid()
	bad := s.manageClient(auth.ScopeManage, "staff\x07bell", "")

	s.Equal(http.StatusBadRequest, bad.do(http.MethodPut, "/v1/manage/organizations/"+orgID,
		UpsertOrganizationRequest{Name: "Acme"}, nil))

	_, err := s.store.Organizations.Get(context.Background(), orgID)
	s.ErrorIs(err, store.ErrNoOrganization)
}

// attributedTo is the organization the enforcer says an app's work is billed to.
func (s *ManageSuite) attributedTo(appID string) string {
	admitted, err := s.enforcer.Attribute(context.Background(), appID)
	s.Require().NoError(err)
	return admitted.OrganizationID
}
