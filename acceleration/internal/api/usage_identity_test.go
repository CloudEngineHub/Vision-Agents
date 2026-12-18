//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
)

// UsageIdentitySuite checks that every usage row names its organization, tier, app, key,
// user and categories, with the router authenticating keys as a deployment of its own does.
type UsageIdentitySuite struct {
	RouterSuite
}

func TestUsageIdentitySuite(t *testing.T) {
	runSuite(t, new(UsageIdentitySuite))
}

// ShadowUsageIdentitySuite reruns, with ROUTER_PERMISSIONS_MODE=shadow, the tests of
// UsageIdentitySuite in which enforce refuses an anonymous caller its search.
type ShadowUsageIdentitySuite struct{ UsageIdentitySuite }

func TestShadowUsageIdentitySuite(t *testing.T) {
	shadow := new(ShadowUsageIdentitySuite)
	shadow.permissionsMode = config.PermissionsShadow
	runSuite(t, shadow)
}

func (s *ShadowUsageIdentitySuite) BeforeTest(suiteName, testName string) {
	runsOnly(s.T(), testName, "TestAnAnonymousCallerRecordsNoUser")
	s.UsageIdentitySuite.BeforeTest(suiteName, testName)
}

func (s *UsageIdentitySuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *UsageIdentitySuite) TestARequestRecordsAllSixFields() {
	s.Require().NoError(s.store.Organizations.Upsert(context.Background(), &store.Organization{ID: s.app.organization.ID, Name: s.app.organization.Name, Tier: "tier-a"}))
	asking := s.userWith([]string{"project:onboarding"}, "finance")

	row := s.searched(asking)

	s.Equal(s.app.organization.ID, row.OrganizationID)
	s.Equal("tier-a", row.OrganizationTier, "the tier last recorded for the organization, which no request named")
	s.Equal(s.customerID(), row.CustomerID)
	s.Equal(s.app.key, row.APIKey)
	s.Equal(asking.userID, row.UserID)
	s.Equal([]string{"project:onboarding", "team:finance"}, row.UsageCategories)
	s.Equal(routing.CallerUser, row.Attributes[routing.CallerAttribute])
}

func (s *UsageIdentitySuite) TestAnOrganizationWithNoTierRecordsTheDefault() {
	row := s.searched(s.client)

	s.Equal("default", row.OrganizationTier)
}

func (s *UsageIdentitySuite) TestACallerClaimedOrganizationTierIsIgnoredInAPIKeyMode() {
	spoof := func(c *testClient) *testClient { return c.with("X-Stream-Organization-Tier", "tier-spoof") }

	srv := spoof(s.signedInClaims(auth.TokenClaims{Kind: auth.KindServer, OrganizationTier: "tier-spoof"}, server))
	probe := s.utils.uuid()
	status, payload := srv.call(http.MethodPost, "/v1/search?organization_tier=tier-spoof",
		SearchRequest{Query: "what is the time", Tags: &map[string]string{"probe": probe}})
	s.Require().Equal(http.StatusOK, status, string(payload))
	s.Require().Eventually(func() bool {
		rows := s.rowsWhere("tags->>'probe' = ?", probe)
		return len(rows) == 1 && rows[0].OrganizationTier == usage.DefaultTier
	}, settleFor, 25*time.Millisecond)

	usr := spoof(s.signedInClaims(auth.TokenClaims{Kind: auth.KindAuthenticated, UserID: s.utils.uuid(), OrganizationTier: "tier-spoof"}, user))
	s.Equal(usage.DefaultTier, s.searched(usr).OrganizationTier)

	for _, tc := range []struct {
		kind   auth.Kind
		caller callerKind
	}{{auth.KindGuest, guest}, {auth.KindAnonymous, anonymous}} {
		c := spoof(s.signedInClaims(auth.TokenClaims{Kind: tc.kind, UserID: s.utils.uuid(), OrganizationTier: "tier-spoof"}, tc.caller))
		sess := c.createSession(textSession(nil))
		s.respond(c, sess.Id, "hello")
		s.Equal(usage.DefaultTier, newest(s.sessionRows(sess.Id, 1)).OrganizationTier)
	}

	wsCaller := spoof(s.signedInClaims(auth.TokenClaims{Kind: auth.KindServer, OrganizationTier: "tier-spoof"}, server))
	startedAt := time.Now().UTC()
	conn := wsCaller.opens("/v1/llm/stream?organization_tier=tier-spoof")
	defer conn.Close() //nolint:errcheck // the test ignores close errors because all assertions already passed
	s.Require().NoError(conn.WriteJSON(map[string]any{"type": "start", "target": "llm-flow"}))
	s.Equal("started", s.await(conn, "started")["type"])
	s.Require().NoError(conn.WriteJSON(map[string]any{"type": "respond", "id": "r1", "instructions": s.utils.uuid(), "messages": []map[string]any{{"role": "user", "content": "hi"}}}))
	s.Equal("complete", s.await(conn, "complete")["type"])
	s.Require().Eventually(func() bool {
		rows := s.rowsWhere("customer_id = ? AND modality = 'llm' AND started_at >= ?", s.customerID(), startedAt)
		return len(rows) >= 1 && rows[0].OrganizationTier == usage.DefaultTier
	}, settleFor, 25*time.Millisecond)

	tier, err := s.store.Organizations.Tier(context.Background(), s.app.organization.ID)
	s.Require().NoError(err)
	s.Empty(tier)
}

func (s *UsageIdentitySuite) TestABackendActingForAUserRecordsTheUser() {
	owner := s.data.createUser()

	row := s.searched(s.serverClient.actingFor(owner))

	s.Equal(owner.userID, row.UserID)
	s.Equal(routing.CallerServer, row.Attributes[routing.CallerAttribute])
}

// In enforce an anonymous caller has no search.run, so the work it is recorded for is a reply in its
// own session. In shadow it still searches.
func (s *UsageIdentitySuite) TestAnAnonymousCallerRecordsNoUser() {
	var row store.Request
	if s.enforced() {
		opened := s.anonymousClient.createSession(textSession(nil))
		s.respond(s.anonymousClient, opened.Id, "hello")
		row = newest(s.sessionRows(opened.Id, 1))
	} else {
		row = s.searched(s.anonymousClient)
	}

	s.Empty(row.UserID, "a name nobody checked is not recorded")
	s.Equal(routing.CallerAnonymous, row.Attributes[routing.CallerAttribute])
}

func (s *UsageIdentitySuite) TestABackendActingForAUserTheUsageServiceWouldRefuseRecordsNoUser() {
	before := userIDsDropped(&s.RouterSuite)

	row := s.searched(s.serverClient.actingFor(&testClient{userID: "auth0|" + s.utils.uuid()}))

	s.Empty(row.UserID, "the request is served and billed, without its user")
	s.Equal(routing.CallerServer, row.Attributes[routing.CallerAttribute])
	s.Greater(userIDsDropped(&s.RouterSuite), before)
}

func (s *UsageIdentitySuite) TestAUserTokenTheUsageServiceWouldRefuseRecordsNoUser() {
	before := userIDsDropped(&s.RouterSuite)
	id := "a{b}" + s.utils.uuid()

	row := s.searched(s.signedIn(auth.KindAuthenticated, id, user))

	s.Empty(row.UserID)
	s.Equal(routing.CallerUser, row.Attributes[routing.CallerAttribute], "who asked is still said")
	s.Greater(userIDsDropped(&s.RouterSuite), before)
}

func (s *UsageIdentitySuite) TestInvalidCategoriesAreRefused() {
	asking := s.userWith([]string{"not a category"}, "")

	status, payload := asking.call(http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"})

	s.Equal(http.StatusBadRequest, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(codeInvalidUsageCategories, answered.Error.Code)
}

func (s *UsageIdentitySuite) TestASessionKeepsTheKeyAndCategoriesItWasOpenedWith() {
	opener := s.userWith([]string{"project:onboarding"}, "finance")
	opened := opener.createSession(textSession(nil))
	s.respond(opener, opened.Id, "hello")
	backend := s.signedInClaims(auth.TokenClaims{
		Kind:            auth.KindServer,
		UserID:          opener.userID,
		UsageCategories: []string{"project:elsewhere"},
	}, server)

	s.respond(backend, opened.Id, "and again")

	rows := s.sessionRows(opened.Id, 2)
	for _, row := range rows {
		s.Equal(s.app.key, row.APIKey)
		s.Equal(opener.userID, row.UserID)
		s.Equal([]string{"project:onboarding", "team:finance"}, row.UsageCategories,
			"the categories a later request names are not the session's")
	}
}

func (s *UsageIdentitySuite) TestAChatCarriedOnInAnotherProcessKeepsItsKeyAndCategories() {
	opener := s.userWith([]string{"project:onboarding"}, "finance")
	opened := opener.createSession(textSession(nil))
	s.respond(opener, opened.Id, "hello")
	s.sessionRows(opened.Id, 1)
	opener.stopSession(opened.Id)
	_, other := s.otherRouter(nil)
	// What the request carrying it on there says: its own key and categories.
	ctx := reqctx.WithIdentity(context.Background(), reqctx.Identity{
		AppID:  s.customerID(),
		Caller: routing.Caller{UserID: opener.userID},
		Kind:   auth.KindAuthenticated,
	})
	ctx = routing.WithAttribution(ctx, routing.Attribution{
		APIKey: "key-of-whoever-carries-it-on", UserID: opener.userID, UsageCategories: []string{"project:elsewhere"},
	})

	// As sessionToAnswer carries on a chat that ended in another process.
	spec, failure := other.reopenedFromRow(ctx, opened.Id)
	s.Require().NoError(failure)
	spec.Caller, spec.CallerKind = CallerFrom(ctx), KindFrom(ctx)
	spec.Origin = session.OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	carried, err := other.sessions.Create(ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _, _ = other.sessions.Close(carried.ID(), session.OwnerOf(carried.Spec())) })
	asked := time.Now()
	_, err = carried.Ask(ctx, "and again")
	s.Require().NoError(err)

	var answered store.Request
	s.Require().Eventually(func() bool {
		for _, row := range s.rowsWhere("session_id = ? AND modality = 'llm' AND started_at >= ?", opened.Id, asked) {
			answered = row
			return true
		}
		return false
	}, settleFor, 25*time.Millisecond, "the answer in the other process recorded nothing")
	s.Equal(s.app.key, answered.APIKey, "the key the chat was opened with")
	s.Equal([]string{"project:onboarding", "team:finance"}, answered.UsageCategories)
}

func (s *UsageIdentitySuite) TestEveryOwnerSiteSetsAKey() {
	// A request, a session's turns and what the router does for the session in the
	// background, its title among them.
	s.searched(s.client)
	opened := s.client.createSession(textSession(nil))
	s.respond(s.client, opened.Id, "hello")
	s.sessionRows(opened.Id, 1)

	for _, row := range s.rowsWhere("customer_id = ?", s.customerID()) {
		s.Equal(s.app.key, row.APIKey, "%s %s %s", row.Modality, row.Purpose, row.Model)
	}
}

func (s *UsageIdentitySuite) TestSpendIsNarrowedToAKeyAUserATeamAndACategory() {
	finance := s.userWith([]string{"project:onboarding"}, "finance")
	sales := s.userWith(nil, "sales")
	s.searched(finance)
	s.searched(sales)

	s.Equal(int64(1), s.spentCount("team=finance"))
	s.Equal(int64(1), s.spentCount("category=project:onboarding"))
	s.Equal(int64(1), s.spentCount("user_id="+url.QueryEscape(sales.userID)))
	s.Equal(int64(2), s.spentCount("origin="+url.QueryEscape(s.app.key)))
	s.Equal(int64(0), s.spentCount("origin=hook:chat"))
}

// Stream's proxy forwards the app's key as api_key in every call's query: spend read through it
// counts every key's and origin's work, and origin narrows it (AI-2684).
func (s *UsageIdentitySuite) TestSpendWithTheCallersKeyInTheQueryCountsEveryKey() {
	s.searched(s.client)
	s.hookRow()
	proxied := "api_key=" + url.QueryEscape(s.app.key)

	s.Equal(int64(2), s.spentCount(proxied))
	s.Equal(int64(1), s.spentCount(proxied+"&origin=hook%3Achat"))
	s.Equal(int64(1), s.spentCount(proxied+"&origin="+url.QueryEscape(s.app.key)))
}

// Spend read with no key in the query counts every key's and origin's work (AI-2684).
func (s *UsageIdentitySuite) TestSpendWithNoKeyInTheQueryCountsEveryKey() {
	s.searched(s.client)
	s.hookRow()

	s.Equal(int64(2), s.spentCount(""))
}

// origin narrows spend to a key or to an origin no key started; empty, it narrows nothing
// (AI-2811).
func (s *UsageIdentitySuite) TestSpendIsNarrowedToAnOrigin() {
	s.searched(s.client)
	s.hookRow()

	s.Equal(int64(1), s.spentCount("origin=hook%3Achat"))
	s.Equal(int64(2), s.spentCount("origin="), "an empty origin narrows nothing")
}

// api_key_id was origin's name until AI-2851. Ignored, it would count every key's spend for a
// caller that asked for one key's, so it is refused, even naming what origin names.
func (s *UsageIdentitySuite) TestSpendRefusesTheOldNameAPIKeyID() {
	s.searched(s.client)
	s.hookRow()
	key := url.QueryEscape(s.app.key)

	for _, query := range []string{"api_key_id=hook%3Achat", "api_key_id=" + key + "&origin=" + key,
		"api_key=" + key + "&api_key_id=hook%3Achat"} {
		status, message := s.serverClient.failure(http.MethodGet, s.spendPath(query), nil)
		s.Equal(http.StatusBadRequest, status, "%s: %s", query, message)
		s.Contains(message, "api_key_id is not accepted: use origin", query)
	}
	s.Equal(int64(2), s.spentCount("api_key_id="), "an empty api_key_id names nothing")
}

func (s *UsageIdentitySuite) TestASpendFilterNamingTwoTeamsIsRefused() {
	status, payload := s.serverClient.call(http.MethodGet, s.spendPath("team=finance&category=team:sales"), nil)

	s.Equal(http.StatusBadRequest, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(codeInvalidUsageCategories, answered.Error.Code)
}

// An agent tagged with a team counts the sessions of a caller who names none under it, as a
// token naming that team would.
func (s *UsageIdentitySuite) TestAnAgentsTeamTagCountsItsSessionsUnderTheTeam() {
	config := s.taggedConfig(map[string]string{"team": "support"})
	opener := s.userWith([]string{"project:onboarding"}, "")
	request := textSession(nil)
	request.ConfigId = &config
	opened := opener.createSession(request)

	s.respond(opener, opened.Id, "hello")

	for _, row := range s.sessionRows(opened.Id, 1) {
		s.Equal([]string{"project:onboarding", "team:support"}, row.UsageCategories)
	}
	s.Equal(int64(1), s.spentCount("team=support"))
}

// The team a token was signed for is the session's, whatever the agent is tagged with.
func (s *UsageIdentitySuite) TestATokensTeamIsNotMovedByTheAgentsTeamTag() {
	config := s.taggedConfig(map[string]string{"team": "support"})
	opener := s.userWith(nil, "finance")
	request := textSession(nil)
	request.ConfigId = &config
	opened := opener.createSession(request)

	s.respond(opener, opened.Id, "hello")

	for _, row := range s.sessionRows(opened.Id, 1) {
		s.Equal([]string{"team:finance"}, row.UsageCategories)
	}
}

// A backend names the session's team over the agent's tag, and the session keeps it for the
// turns a device asks afterwards.
func (s *UsageIdentitySuite) TestABackendNamesTheTeamASessionIsCountedUnder() {
	config := s.taggedConfig(map[string]string{"team": "support"})
	owner := s.data.createUser()
	request := textSession(nil)
	request.ConfigId, request.Team = &config, pointerTo("finance")
	opened := s.serverClient.actingFor(owner).createSession(request)

	s.respond(s.serverClient.actingFor(owner), opened.Id, "hello")

	for _, row := range s.sessionRows(opened.Id, 1) {
		s.Equal([]string{"team:finance"}, row.UsageCategories)
	}
}

func (s *UsageIdentitySuite) TestATeamASessionCannotBeCountedUnderIsRefused() {
	request := textSession(nil)
	request.Team = pointerTo("finance")
	status, message := s.userWith(nil, "").failure(http.MethodPost, "/v1/agents/sessions", request)
	s.Equal(http.StatusForbidden, status, message)
	s.Contains(message, "field team can only be sent using server-side authentication")

	signed := s.signedInClaims(auth.TokenClaims{Kind: auth.KindServer, Team: "sales"}, server)
	status, message = signed.failure(http.MethodPost, "/v1/agents/sessions", request)
	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `must be the team "sales" of the token`)

	request.Team = pointerTo("fin:ance")
	status, message = s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", request)
	s.Equal(http.StatusBadRequest, status, message)
}

func (s *UsageIdentitySuite) TestAConfigWhoseTeamTagIsNoTeamIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Llm: pointerTo("en-low-latency"), Tags: &map[string]string{"team": "customer support"},
	})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `tags.team "customer support" is not a correct team name`)
}

// taggedConfig is the id of an agent config of the suite's app with tags.
func (s *UsageIdentitySuite) taggedConfig(tags map[string]string) string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Llm: pointerTo("en-low-latency"), Tags: &tags,
	}, &created))
	return created.Id
}

// userWith is a new user of the app whose token names usage categories and a team.
func (s *UsageIdentitySuite) userWith(categories []string, team string) *testClient {
	id := s.utils.uuid()
	return s.signedInClaims(auth.TokenClaims{
		Kind:            auth.KindAuthenticated,
		UserID:          id,
		UsageCategories: categories,
		Team:            team,
	}, user)
}

// searched has client search once and returns the row it recorded.
func (s *UsageIdentitySuite) searched(client *testClient) store.Request {
	return searchedBy(&s.RouterSuite, client)
}

// hookRow records a row of work a chat hook started, which names the origin hook:chat in
// place of a key.
func (s *UsageIdentitySuite) hookRow() {
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality: "stt", CustomerID: s.customerID(), OrganizationID: s.app.organization.ID, APIKey: "hook:chat",
		Provider: "stub", Model: "stub-stt", StartedAt: time.Now(), CostMicros: 1_000, Billable: true, Success: true,
	}))
}

// respond asks a session a question as client.
func (s *UsageIdentitySuite) respond(client *testClient, id, text string) {
	respondIn(&s.RouterSuite, client, id, text)
}

// sessionRows waits for a session's model rows, at least n of them, and returns every row it has.
func (s *UsageIdentitySuite) sessionRows(id string, n int) []store.Request {
	return sessionRowsOf(&s.RouterSuite, id, n)
}

func (s *UsageIdentitySuite) rowsWhere(query string, args ...any) []store.Request {
	var rows []store.Request
	s.Require().NoError(s.store.ShardDB().NewSelect().Model(&rows).Where(query, args...).Scan(context.Background()))
	return rows
}

func (s *UsageIdentitySuite) spendPath(filter string) string {
	from := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	return "/v1/stats/spend?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to) + "&" + filter
}

// spentCount is how many requests the app's spend counts under a filter.
func (s *UsageIdentitySuite) spentCount(filter string) int64 {
	var buckets []SpendBucket
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, s.spendPath(filter), nil, &buckets))
	var count int64
	for _, bucket := range buckets {
		count += bucket.RequestCount
	}
	return count
}

// ShippedUsageSuite checks what reaches the usage service, which the conversation model's rows
// are shipped to.
type ShippedUsageSuite struct {
	RouterSuite
}

func TestShippedUsageSuite(t *testing.T) {
	shipped := new(ShippedUsageSuite)
	shipped.shipping = true
	runSuite(t, shipped)
}

func (s *ShippedUsageSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ShippedUsageSuite) TestEveryRowOfASessionCarriesItsID() {
	asking := s.data.createUser()
	opened := asking.createSession(textSession(nil))

	respondIn(&s.RouterSuite, asking, opened.Id, "hello")

	rows := sessionRowsOf(&s.RouterSuite, opened.Id, 1)
	for _, row := range rows {
		s.Equal(opened.Id, row.SessionID)
	}
	var events []ledger.UsageEvent
	s.Require().Eventually(func() bool {
		events = nil
		err := s.usage.Ledger.DB().NewSelect().Model(&events).Where("session_id = ?", opened.Id).Scan(context.Background())
		return err == nil && !slices.ContainsFunc(rows, func(row store.Request) bool {
			return !slices.ContainsFunc(events, func(event ledger.UsageEvent) bool { return event.UsageID == row.UsageID })
		})
	}, 10*time.Second, 50*time.Millisecond, "every row of the session is shipped with its id")
	for _, event := range events {
		s.Equal(s.customerID(), event.AppID)
		s.Equal(s.app.key, event.APIKey)
		s.Equal(asking.userID, event.UserID)
	}
}

// ProxiedUsageSuite checks the same behind Stream's proxy, which names the key, the tier and
// the categories in headers of its own.
type ProxiedUsageSuite struct {
	RouterSuite
}

func TestProxiedUsageSuite(t *testing.T) {
	proxied := new(ProxiedUsageSuite)
	proxied.proxied = true
	runSuite(t, proxied)
}

func (s *ProxiedUsageSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ProxiedUsageSuite) TestTheProxysClaimsAreRecorded() {
	s.Require().NoError(s.store.Organizations.Upsert(context.Background(), &store.Organization{ID: s.app.organization.ID, Name: s.app.organization.Name, Tier: "tier-a"}))
	asking := s.proxiedClient(s.utils.uuid(), "project:onboarding", "team:finance")

	row := searchedBy(&s.RouterSuite, asking)

	s.Equal(s.app.organization.ID, row.OrganizationID)
	s.Equal("tier-a", row.OrganizationTier)
	s.Equal(s.app.key, row.APIKey)
	s.Equal(asking.userID, row.UserID)
	s.Equal([]string{"project:onboarding", "team:finance"}, row.UsageCategories)
}

func (s *ProxiedUsageSuite) TestAProxiedUserTheUsageServiceWouldRefuseRecordsNoUser() {
	before := userIDsDropped(&s.RouterSuite)

	row := searchedBy(&s.RouterSuite, s.proxiedClient(strings.Repeat("u", 300)))

	s.Empty(row.UserID, "an id over 255 bytes")
	s.Equal(s.app.key, row.APIKey)
	s.Greater(userIDsDropped(&s.RouterSuite), before)
}

func (s *ProxiedUsageSuite) TestATierChangeReachesARunningSession() {
	s.Require().NoError(s.store.Organizations.Upsert(context.Background(), &store.Organization{ID: s.app.organization.ID, Name: s.app.organization.Name, Tier: "tier-a"}))
	opener := s.proxiedClient(s.utils.uuid())
	opened := opener.createSession(textSession(nil))
	respondIn(&s.RouterSuite, opener, opened.Id, "hello")
	s.Require().Equal("tier-a", newest(sessionRowsOf(&s.RouterSuite, opened.Id, 1)).OrganizationTier)

	// The proxy updates the organization's tier via the management API. The session's next turn picks it up immediately.
	s.Require().Equal(http.StatusOK, s.manageClient(auth.ScopeManage, "proxy", "Proxy").do(http.MethodPut,
		"/v1/manage/organizations/"+s.app.organization.ID,
		UpsertOrganizationRequest{Name: s.app.organization.Name, Tier: "tier-b"}, nil))
	respondIn(&s.RouterSuite, opener, opened.Id, "and again")

	rows := sessionRowsOf(&s.RouterSuite, opened.Id, 2)
	s.Equal("tier-b", newest(rows).OrganizationTier, "the session's next row carries the organization's tier now")
}

func (s *ProxiedUsageSuite) TestANewOrganizationUsesClaimedTierAndRetriesAfterDatabaseError() {
	ctx := context.Background()
	orgID, appID := "org-claimed-"+s.utils.uuid(), "app-claimed-"+s.utils.uuid()
	asking := s.proxiedClientWith(auth.TokenClaims{
		Kind: auth.KindAuthenticated, OrganizationID: orgID, AppID: appID, UserID: s.utils.uuid(), APIKey: "key-" + s.utils.uuid(), OrganizationTier: "verified",
	}, user)

	// Fail the first insert to verify the request still succeeds and records the JWT tier in usage,
	// while Postgres stays empty and the next request retries SetTier.
	s.failFirstQueries(`INSERT INTO "organizations"`, 1)
	first := searchedBy(&s.RouterSuite, asking)
	s.Equal("verified", first.OrganizationTier)
	_, err := s.store.Organizations.Get(ctx, orgID)
	s.ErrorIs(err, store.ErrNoOrganization)

	row := searchedBy(&s.RouterSuite, asking)
	s.Equal(orgID, row.OrganizationID)
	s.Equal("verified", row.OrganizationTier)
	saved, err := s.store.Organizations.Get(ctx, orgID)
	s.Require().NoError(err)
	s.Equal(orgID, saved.Name)
	s.Equal("verified", saved.Tier)

	admitted, err := s.enforcer.Attribute(ctx, appID)
	s.Require().NoError(err)
	s.Equal("verified", admitted.OrganizationTier)
}

func (s *ProxiedUsageSuite) TestAClaimedTierChangeReachesARunningSessionAndDatabase() {
	s.enforcer.DropOrganization(s.app.organization.ID, "")
	openerA := s.proxiedClientWith(auth.TokenClaims{Kind: auth.KindAuthenticated, UserID: s.utils.uuid(), APIKey: s.app.key, OrganizationTier: "tier-a"}, user)
	opened := openerA.createSession(textSession(nil))
	respondIn(&s.RouterSuite, openerA, opened.Id, "hello")
	s.Require().Equal("tier-a", newest(sessionRowsOf(&s.RouterSuite, opened.Id, 1)).OrganizationTier)

	// A separate request changes the tier before turn 2 omits the claim to verify the cached tier updated.
	callerB := s.proxiedClientWith(auth.TokenClaims{Kind: auth.KindServer, APIKey: s.app.key, OrganizationTier: "tier-b"}, server)
	s.Require().Equal(http.StatusOK, callerB.do(http.MethodGet, "/v1/agents/configs", nil, nil))
	tier, err := s.store.Organizations.Tier(context.Background(), s.app.organization.ID)
	s.Require().NoError(err)
	s.Equal("tier-b", tier)

	respondIn(&s.RouterSuite, s.proxiedClient(openerA.userID), opened.Id, "and again")
	s.Equal("tier-b", newest(sessionRowsOf(&s.RouterSuite, opened.Id, 2)).OrganizationTier)

	// Management API still overrides the tier, and a later proxy claim updates it again.
	s.Require().Equal(http.StatusOK, s.manageClient(auth.ScopeManage, "proxy", "Proxy").do(http.MethodPut,
		"/v1/manage/organizations/"+s.app.organization.ID,
		UpsertOrganizationRequest{Name: s.app.organization.Name, Tier: "tier-c"}, nil))
	respondIn(&s.RouterSuite, s.proxiedClient(openerA.userID), opened.Id, "after manage")
	s.Equal("tier-c", newest(sessionRowsOf(&s.RouterSuite, opened.Id, 3)).OrganizationTier)

	callerD := s.proxiedClientWith(auth.TokenClaims{Kind: auth.KindServer, APIKey: s.app.key, OrganizationTier: "tier-d"}, server)
	s.Require().Equal(http.StatusOK, callerD.do(http.MethodGet, "/v1/agents/configs", nil, nil))
	tier, err = s.store.Organizations.Tier(context.Background(), s.app.organization.ID)
	s.Require().NoError(err)
	s.Equal("tier-d", tier)
	respondIn(&s.RouterSuite, s.proxiedClient(openerA.userID), opened.Id, "after proxy")
	s.Equal("tier-d", newest(sessionRowsOf(&s.RouterSuite, opened.Id, 4)).OrganizationTier)

	// Repeated unchanged claims must not drop the policy tier cache.
	_, err = s.store.GlobalDB().NewUpdate().Model((*store.Organization)(nil)).
		Set("tier = ?", "tier-other").
		Where("id = ?", s.app.organization.ID).
		Exec(context.Background())
	s.Require().NoError(err)
	s.enforcer.DropOrganization(s.app.organization.ID, "")
	admitted, err := s.enforcer.Attribute(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Require().Equal("tier-other", admitted.OrganizationTier)

	s.Require().Equal(http.StatusOK, callerD.do(http.MethodGet, "/v1/agents/configs", nil, nil))
	s.failFirstQueries(s.app.organization.ID, 1)
	admitted, err = s.enforcer.Attribute(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Equal("tier-other", admitted.OrganizationTier, "unchanged cached SetTier must not drop policy tier cache")
	s.EqualValues(1, s.failing.left.Load(), "unchanged cached SetTier must not call DropTier")
	s.failing.value.Store(nil)
}

func (s *ProxiedUsageSuite) TestAnOmittedOrInvalidTierClaimFallsBackToStoredTierOrDefault() {
	ctx := context.Background()
	unseenOrg, unseenApp := "org-omitted-"+s.utils.uuid(), "app-omitted-"+s.utils.uuid()
	for _, claim := range []string{"", "bad tier"} {
		c := s.proxiedClientWith(auth.TokenClaims{
			Kind: auth.KindAuthenticated, OrganizationID: unseenOrg, AppID: unseenApp, UserID: s.utils.uuid(), APIKey: "key-" + s.utils.uuid(), OrganizationTier: claim,
		}, user)
		s.Equal(usage.DefaultTier, searchedBy(&s.RouterSuite, c).OrganizationTier)
	}
	_, err := s.store.Organizations.Get(ctx, unseenOrg)
	s.ErrorIs(err, store.ErrNoOrganization)

	s.Require().NoError(s.store.Organizations.Upsert(ctx, &store.Organization{ID: s.app.organization.ID, Name: s.app.organization.Name, Tier: "tier-a"}))
	s.enforcer.DropOrganization(s.app.organization.ID, "")

	for _, claim := range []string{"", "bad tier", strings.Repeat("x", 65)} {
		client := s.proxiedClientWith(auth.TokenClaims{Kind: auth.KindAuthenticated, UserID: s.utils.uuid(), APIKey: s.app.key, OrganizationTier: claim}, user).
			with("X-Stream-Organization-Tier", "tier-spoof")
		probe := s.utils.uuid()
		status, payload := client.call(http.MethodPost, "/v1/search?organization_tier=tier-spoof",
			SearchRequest{Query: "what is the time", Tags: &map[string]string{"probe": probe}})
		s.Require().Equal(http.StatusOK, status, string(payload))
		var rows []store.Request
		s.Require().Eventually(func() bool {
			rows = nil
			err := s.store.ShardDB().NewSelect().Model(&rows).Where("tags->>'probe' = ?", probe).Scan(ctx)
			return err == nil && len(rows) == 1
		}, 5*time.Second, 50*time.Millisecond)
		s.Equal("tier-a", rows[0].OrganizationTier)
	}
	tier, err := s.store.Organizations.Tier(ctx, s.app.organization.ID)
	s.Require().NoError(err)
	s.Equal("tier-a", tier)
}

type pauseAPIOrganizationHook struct {
	mu               sync.Mutex
	match            string
	beforeArmed      bool
	entered, release chan struct{}
}

func (h *pauseAPIOrganizationHook) armBefore(match string) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.match, h.beforeArmed, h.entered, h.release = match, true, entered, release
	h.mu.Unlock()
	return entered, release
}

func (h *pauseAPIOrganizationHook) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	h.mu.Lock()
	armed, match, entered, release := h.beforeArmed, h.match, h.entered, h.release
	if armed && strings.Contains(event.Query, match) {
		h.beforeArmed = false
	} else {
		armed = false
	}
	h.mu.Unlock()
	if armed {
		close(entered)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}
	return ctx
}

func (*pauseAPIOrganizationHook) AfterQuery(context.Context, *bun.QueryEvent) {}

func (s *ProxiedUsageSuite) TestAProxyClaimWithoutOrganizationIDIgnoresOrganizationTier() {
	ctx := context.Background()
	tok, err := auth.SignTokenHS256(suiteProxyKeyID, suiteProxySigningKey, auth.TokenClaims{
		Kind: auth.KindAuthenticated, AppID: s.customerID(), UserID: s.utils.uuid(), APIKey: s.app.key,
		OrganizationTier: "verified", ExpiresAt: time.Now().Add(time.Hour),
	})
	s.Require().NoError(err)
	client := &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, apiKey: s.app.key, kind: user, token: tok}

	row := searchedBy(&s.RouterSuite, client)
	s.Equal(usage.DefaultTier, row.OrganizationTier)
	tier, err := s.store.Organizations.Tier(ctx, s.app.organization.ID)
	s.Require().NoError(err)
	s.Empty(tier)
}

func (s *ProxiedUsageSuite) TestARetriedSetTierAfterLostCommitReplyDropsStaleEnforcerTier() {
	ctx := context.Background()
	callerA := s.proxiedClientWith(auth.TokenClaims{
		Kind: auth.KindAuthenticated, UserID: s.utils.uuid(), APIKey: s.app.key, OrganizationTier: "tier-a",
	}, user)
	first := searchedBy(&s.RouterSuite, callerA)
	s.Equal("tier-a", first.OrganizationTier)
	admitted, err := s.enforcer.Attribute(ctx, s.customerID())
	s.Require().NoError(err)
	s.Equal("tier-a", admitted.OrganizationTier)

	// Simulate Postgres already holding tier-b (lost commit reply or cross-pod write) while Enforcer caches tier-a.
	_, err = s.store.GlobalDB().NewUpdate().Model((*store.Organization)(nil)).
		Set("tier = ?", "tier-b").
		Where("id = ?", s.app.organization.ID).
		Exec(ctx)
	s.Require().NoError(err)

	callerB := s.proxiedClientWith(auth.TokenClaims{
		Kind: auth.KindAuthenticated, UserID: s.utils.uuid(), APIKey: s.app.key, OrganizationTier: "tier-b",
	}, user)
	retried := searchedBy(&s.RouterSuite, callerB)
	s.Equal("tier-b", retried.OrganizationTier)
	admitted, err = s.enforcer.Attribute(ctx, s.customerID())
	s.Require().NoError(err)
	s.Equal("tier-b", admitted.OrganizationTier)

	// Clear store.tiered (as after 1m tierTTL expiry) while Enforcer already caches tier-b:
	// SetTier checks PG (checked=true), and DropTier(..., "tier-b") keeps Enforcer's cache intact.
	s.Require().NoError(s.store.Organizations.Upsert(ctx, &store.Organization{ID: s.app.organization.ID, Name: s.app.organization.Name, Tier: "tier-b"}))
	serverCallerB := s.proxiedClientWith(auth.TokenClaims{
		Kind: auth.KindServer, APIKey: s.app.key, OrganizationTier: "tier-b",
	}, server)
	s.Require().Equal(http.StatusOK, serverCallerB.do(http.MethodGet, "/v1/agents/configs", nil, nil))
	s.failFirstQueries(s.app.organization.ID, 1)
	admitted, err = s.enforcer.Attribute(ctx, s.customerID())
	s.Require().NoError(err)
	s.Equal("tier-b", admitted.OrganizationTier)
	s.EqualValues(1, s.failing.left.Load(), "DropTier with matching expected tier must keep Enforcer's cached tier")
	s.failing.value.Store(nil)
}

type ProxiedTierSuite struct {
	RouterSuite
}

func TestProxiedTierSuite(t *testing.T) {
	suite := new(ProxiedTierSuite)
	suite.proxied = true
	suite.limited = true
	runSuite(t, suite)
}

func (s *ProxiedTierSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ProxiedTierSuite) TestANewOrganizationsFirstRequestSendsClaimedTierToStandings() {
	orgID, appID := "org-first-standing-"+s.utils.uuid(), "app-first-standing-"+s.utils.uuid()
	s.usage.SetTier(s.T(), usage.Tier{
		Name: "tier-b", FailMode: usage.FailClosed,
		Limits: usage.Limits{LowBalanceMicros: pointerTo(int64(5_000_000))},
	})
	s.usage.Credit(s.T(), orgID, 4_000_000)

	target, err := url.Parse(s.usage.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(target)

	var mu sync.Mutex
	var standingsTiers []string
	firstStandingSeen := make(chan struct{})
	var markOnce sync.Once
	var handler http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == usage.PathStandings {
			body, readErr := io.ReadAll(r.Body)
			if readErr == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				var query usage.StandingQuery
				if json.Unmarshal(body, &query) == nil {
					for _, org := range query.Organizations {
						if org.OrganizationID == orgID {
							mu.Lock()
							standingsTiers = append(standingsTiers, org.OrganizationTier)
							mu.Unlock()
							markOnce.Do(func() { close(firstStandingSeen) })
						}
					}
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}
	s.usageFront.answer.Store(&handler)
	s.T().Cleanup(func() { s.usageFront.answer.Store(nil) })

	hook := &pauseAPIOrganizationHook{}
	s.store.GlobalDB().AddQueryHook(hook)
	entered, release := hook.armBefore("EXCLUDED.tier")
	s.T().Cleanup(func() {
		hook.mu.Lock()
		hook.beforeArmed = false
		hook.mu.Unlock()
	})
	var joinedBeforeSetTier string
	attrDone := make(chan struct{})
	go func() {
		defer close(attrDone)
		select {
		case <-entered:
			admitted, attrErr := s.enforcer.Attribute(s.T().Context(), appID)
			if attrErr == nil {
				joinedBeforeSetTier = admitted.OrganizationID
			}
			if joinedBeforeSetTier != "" {
				select {
				case <-firstStandingSeen:
				case <-time.After(5 * time.Second):
				}
			}
			close(release)
		case <-time.After(5 * time.Second):
		}
	}()

	tok := s.proxiedToken(auth.TokenClaims{
		Kind: auth.KindServer, OrganizationID: orgID, OrganizationName: "Acme", AppID: appID,
		APIKey: "key-" + s.utils.uuid(), OrganizationTier: "tier-b",
	})
	caller := &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, apiKey: "key", kind: server, token: tok}
	resp := s.answered(caller, http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"}, http.StatusOK)
	if resp.Header.Get(headerBalanceWarning) != balanceLow {
		s.Require().Eventually(func() bool {
			again := s.answered(caller, http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"}, http.StatusOK)
			return again.Header.Get(headerBalanceWarning) == balanceLow
		}, 5*time.Second, 50*time.Millisecond)
	}

	select {
	case <-attrDone:
	case <-time.After(5 * time.Second):
		s.FailNow("expected SetTier query hook to complete")
	}
	s.Empty(joinedBeforeSetTier)

	select {
	case <-firstStandingSeen:
	case <-time.After(5 * time.Second):
		s.FailNow("expected first Standings call for new organization")
	}
	mu.Lock()
	gotTiers := slices.Clone(standingsTiers)
	mu.Unlock()
	s.Require().NotEmpty(gotTiers)
	s.Equal("tier-b", gotTiers[0])

	tier, err := s.store.Organizations.Tier(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("tier-b", tier)

	conn := caller.opens("/v1/llm/stream")
	defer conn.Close() //nolint:errcheck // the test ignores close errors because all assertions already passed
	s.Require().NoError(conn.WriteJSON(map[string]any{"type": "start", "target": "llm-flow"}))
	s.Equal("started", s.await(conn, "started")["type"])
	s.Require().NoError(conn.WriteJSON(map[string]any{"type": "respond", "id": "r1", "instructions": s.utils.uuid(), "messages": []map[string]any{{"role": "user", "content": "hi"}}}))
	s.Equal("complete", s.await(conn, "complete")["type"])

	var events []ledger.UsageEvent
	s.Require().Eventually(func() bool {
		events = nil
		err := s.usage.Ledger.DB().NewSelect().Model(&events).Where("organization_id = ?", orgID).Scan(context.Background())
		return err == nil && len(events) >= 1
	}, 10*time.Second, 50*time.Millisecond)
	s.Equal("tier-b", events[0].OrganizationTier)
}

func (s *ProxiedTierSuite) TestATierUpgradeUpdatesStandingsAndUsageEventsImmediately() {
	orgID, appID := "org-upgrade-"+s.utils.uuid(), "app-upgrade-"+s.utils.uuid()
	s.usage.SetTier(s.T(), usage.Tier{
		Name: "tier-a", FailMode: usage.FailClosed,
		Limits: usage.Limits{LowBalanceMicros: pointerTo(int64(1_000_000))},
	})
	s.usage.SetTier(s.T(), usage.Tier{
		Name: "tier-b", FailMode: usage.FailClosed,
		Limits: usage.Limits{LowBalanceMicros: pointerTo(int64(5_000_000))},
	})
	s.usage.Credit(s.T(), orgID, 4_000_000)

	clientFor := func(tier string) *testClient {
		apiKey := "key-" + s.utils.uuid()
		tok := s.proxiedToken(auth.TokenClaims{
			Kind: auth.KindServer, OrganizationID: orgID, OrganizationName: "Acme", AppID: appID,
			APIKey: apiKey, OrganizationTier: tier,
		})
		return &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, apiKey: apiKey, kind: server, token: tok}
	}
	streamTurn := func(c *testClient, id string) {
		conn := c.opens("/v1/llm/stream")
		defer conn.Close() //nolint:errcheck // the test ignores close errors because all assertions already passed
		s.Require().NoError(conn.WriteJSON(map[string]any{"type": "start", "target": "llm-flow"}))
		s.Equal("started", s.await(conn, "started")["type"])
		s.Require().NoError(conn.WriteJSON(map[string]any{"type": "respond", "id": id, "instructions": s.utils.uuid(), "messages": []map[string]any{{"role": "user", "content": "hi"}}}))
		s.Equal("complete", s.await(conn, "complete")["type"])
	}

	resp := s.answered(clientFor("tier-a"), http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"}, http.StatusOK)
	s.Empty(resp.Header.Get(headerBalanceWarning))
	r1Client := clientFor("tier-a")
	streamTurn(r1Client, "r1")
	var r1Events []ledger.UsageEvent
	s.Require().Eventually(func() bool {
		r1Events = nil
		err := s.usage.Ledger.DB().NewSelect().Model(&r1Events).
			Where("organization_id = ? AND api_key = ?", orgID, r1Client.apiKey).
			Scan(context.Background())
		return err == nil && len(r1Events) == 1
	}, 10*time.Second, 50*time.Millisecond)
	s.Equal("tier-a", r1Events[0].OrganizationTier)

	r2Client := clientFor("tier-b")
	streamTurn(r2Client, "r2")
	tier, err := s.store.Organizations.Tier(context.Background(), orgID)
	s.Require().NoError(err)
	s.Equal("tier-b", tier)

	s.Require().Eventually(func() bool {
		unclaimed := s.answered(clientFor(""), http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"}, http.StatusOK)
		return unclaimed.Header.Get(headerBalanceWarning) == balanceLow
	}, 5*time.Second, 50*time.Millisecond)

	var r2Events []ledger.UsageEvent
	s.Require().Eventually(func() bool {
		r2Events = nil
		err := s.usage.Ledger.DB().NewSelect().Model(&r2Events).
			Where("organization_id = ? AND api_key = ?", orgID, r2Client.apiKey).
			Scan(context.Background())
		return err == nil && len(r2Events) == 1
	}, 10*time.Second, 50*time.Millisecond)
	s.Equal("tier-b", r2Events[0].OrganizationTier)
}

func (s *ProxiedUsageSuite) proxiedClientWith(claims auth.TokenClaims, kind callerKind) *testClient {
	token := s.proxiedToken(claims)
	return &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + token}}, apiKey: claims.APIKey, kind: kind, userID: claims.UserID, token: token}
}

// proxiedClient is a signed-in user of the app as the proxy signs one.
func (s *ProxiedUsageSuite) proxiedClient(userID string, categories ...string) *testClient {
	token := s.proxiedToken(auth.TokenClaims{Kind: auth.KindAuthenticated, UserID: userID, APIKey: s.app.key, UsageCategories: categories})
	header := http.Header{"Authorization": {"Bearer " + token}}
	return &testClient{suite: &s.RouterSuite, header: header, apiKey: s.app.key, kind: user, userID: userID, token: token}
}

// userIDsDropped is router_usage_user_id_dropped_total over every reason. Suites run beside
// each other in one process, so a test asserts only that it rose.
func userIDsDropped(s *RouterSuite) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	var total float64
	for _, family := range families {
		if family.GetName() != "router_usage_user_id_dropped_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			total += metric.GetCounter().GetValue()
		}
	}
	return total
}

func searchedBy(s *RouterSuite, client *testClient) store.Request {
	probe := s.utils.uuid()
	status, payload := client.call(http.MethodPost, "/v1/search",
		SearchRequest{Query: "what is the time", Tags: &map[string]string{"probe": probe}})
	s.Require().Equal(http.StatusOK, status, string(payload))
	var recorded store.Request
	s.Require().Eventually(func() bool {
		var rows []store.Request
		err := s.store.ShardDB().NewSelect().Model(&rows).Where("tags->>'probe' = ?", probe).Scan(context.Background())
		if err != nil || len(rows) != 1 {
			return false
		}
		recorded = rows[0]
		return true
	}, 5*time.Second, 50*time.Millisecond)
	return recorded
}

// respondIn asks a session a question as client, once the answer before it has finished.
func respondIn(s *RouterSuite, client *testClient, id, text string) {
	request := CreateResponseRequest{Text: text, RequestId: pointerTo(s.utils.uuid())}
	var status int
	var failure string
	s.Require().Eventually(func() bool {
		status, failure = client.failure(http.MethodPost, "/v1/agents/sessions/"+id+"/responses", request)
		return status != http.StatusBadRequest || !strings.Contains(failure, "already running")
	}, 5*time.Second, 50*time.Millisecond)
	s.Require().Equal(http.StatusAccepted, status, failure)
}

// sessionRowsOf waits for a session's replies, at least n of them, and returns every row it has.
func sessionRowsOf(s *RouterSuite, id string, n int) []store.Request {
	var rows []store.Request
	s.Require().Eventually(func() bool {
		rows = nil
		err := s.store.ShardDB().NewSelect().Model(&rows).Where("session_id = ?", id).Order("started_at").Scan(context.Background())
		return err == nil && len(slices.DeleteFunc(slices.Clone(rows), func(row store.Request) bool { return !isReply(row) })) >= n
	}, 10*time.Second, 50*time.Millisecond, "want %d replies for session %s", n, id)
	return rows
}

// newest is the reply that started last.
func newest(rows []store.Request) store.Request {
	var last store.Request
	for _, row := range rows {
		if isReply(row) && !row.StartedAt.Before(last.StartedAt) {
			last = row
		}
	}
	return last
}

func isReply(row store.Request) bool { return row.Modality == "llm" && row.Purpose == "reply" }
