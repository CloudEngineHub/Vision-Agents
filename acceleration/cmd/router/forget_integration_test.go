//go:build integration

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store/storetest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	usageservice "github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// person is the end user id the tests forget: an email, as a user id often is.
const person = "ada@example.com"

// ForgetUserSuite runs `router usage forget-user` against a shared database and two shards of
// its own, the real usage service on a database of its own mirroring to Redis, and the routers'
// Redis.
type ForgetUserSuite struct {
	suite.Suite
	ctx      context.Context
	settings config.Config
	// shards are a router's store on each shard, here first.
	shards   []*store.Store
	usageDSN string
	service  *usagetest.Service
	// routers is the routers' Redis, which keeps holds and quota buckets; counters is the one
	// the usage service mirrors spend to.
	routers, counters rueidis.Client
	// app and organization are this test's own, so their keys are too.
	app, organization string
	keys              []string
	// stopThere stops the worker of the shard there, which runs its part of each job.
	stopThere func()
}

func TestForgetUserSuite(t *testing.T) {
	suite.Run(t, new(ForgetUserSuite))
}

func (s *ForgetUserSuite) SetupSuite() {
	s.ctx = context.Background()
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	s.usageDSN = usagetest.Database(s.T(), "usage_forget")
	s.counters = usagetest.Redis(s.T())
	routers, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(routers.Close)
	s.routers = routers
}

func (s *ForgetUserSuite) SetupTest() {
	dsn := os.Getenv(dsnEnvVar)
	if dsn == "" {
		s.T().Skipf("%s not set", dsnEnvVar)
	}
	shared, shardDSNs, err := storetest.FreshShardedDatabases(s.ctx, dsn, "forget", []string{"forget_here", "forget_there"}, false)
	s.Require().NoError(err)
	here, there := shardDSNs[0], shardDSNs[1]
	names := []string{"here", "there"}
	s.shards = nil
	for i, shard := range []string{here, there} {
		router, err := store.OpenShards(store.Options{DSN: shared, ShardDSN: shard, Shard: names[i], Shards: names})
		s.Require().NoError(err)
		s.T().Cleanup(func() { router.Close() })
		s.shards = append(s.shards, router)
	}
	s.stopThere = s.working()
	s.service = usagetest.Start(s.T(), usagetest.Options{
		DSN: s.usageDSN, RedisURL: usagetest.RedisURL(s.T()), ManageKey: "manage-" + uuid.NewString(),
	})
	usagetest.Empty(s.T(), s.service.Ledger)
	s.app, s.organization = "app-"+uuid.NewString(), usagetest.Organization()
	s.keys = nil

	s.settings = config.Defaults()
	s.settings.Shard, s.settings.Shards = "here", names
	s.settings.Postgres = config.Postgres{DSN: shared, ShardDSN: here}
	s.settings.Redis.Addr = os.Getenv("ROUTER_REDIS_ADDR")
	s.settings.Usage = config.Usage{
		URL: s.service.URL, Token: s.service.Token, ManageKey: s.service.ManageKey, RedisURL: usagetest.RedisURL(s.T()),
	}
}

// TearDownTest deletes, by name, every key a test made or the service mirrored for it.
func (s *ForgetUserSuite) TearDownTest() {
	for _, apps := range [][2]string{{s.app, person}, {s.app, "grace"}, {"other-" + s.app, person}} {
		ref := usageservice.SubjectRef{OrganizationID: s.organization, Subject: usageservice.SubjectUser, AppID: apps[0], UserID: apps[1]}
		s.keys = append(s.keys, ref.Key(usageservice.CounterPrefix))
	}
	for _, scope := range []usageservice.SubjectRef{
		{OrganizationID: s.organization, Subject: usageservice.SubjectOrganization},
		{OrganizationID: s.organization, Subject: usageservice.SubjectApp, AppID: s.app},
		{OrganizationID: s.organization, Subject: usageservice.SubjectApp, AppID: "other-" + s.app},
		{OrganizationID: s.organization, Subject: usageservice.SubjectAPIKey, AppID: s.app, APIKey: "key"},
		{OrganizationID: s.organization, Subject: usageservice.SubjectAPIKey, AppID: "other-" + s.app, APIKey: "key"},
	} {
		s.keys = append(s.keys, scope.Key(usageservice.CounterPrefix))
	}
	for _, client := range []rueidis.Client{s.routers, s.counters} {
		for _, key := range s.keys {
			s.Require().NoError(client.Do(s.ctx, client.B().Del().Key(key).Build()).Error())
		}
	}
}

// working runs the worker of the shard there, as its routers do, until the test ends or stop.
func (s *ForgetUserSuite) working() (stop func()) {
	stop = sync.OnceFunc(startShardJobs(s.ctx, s.shards[1].ShardJobWorker(slog.Default(), 20*time.Millisecond)))
	s.T().Cleanup(stop)
	return stop
}

// recorded writes one billable row of app's user on a shard and ships its event, as the router
// would, and answers its usage id.
func (s *ForgetUserSuite) recorded(shard int, app, user string, cost int64) uuid.UUID {
	id := s.written(shard, app, user, cost)
	s.shipped(id, app, user, cost)
	return id
}

// written writes one billable row of app's user on a shard, not shipped yet.
func (s *ForgetUserSuite) written(shard int, app, user string, cost int64) uuid.UUID {
	id := uuid.Must(uuid.NewV7())
	_, err := s.shards[shard].Requests.InsertMany(s.ctx, []store.Request{{
		UsageID: id, Modality: "llm", CustomerID: app, OrganizationID: s.organization, OrganizationTier: usageservice.DefaultTier,
		APIKey: "key", UserID: user, Provider: "openai", Model: "gpt", StartedAt: time.Now().UTC(),
		CostMicros: cost, BaseCostMicros: cost, Billable: true, Success: true,
	}})
	s.Require().NoError(err)
	return id
}

// shipped ships a row's event as the router's shipper does, carrying the user it read.
func (s *ForgetUserSuite) shipped(id uuid.UUID, app, user string, cost int64) {
	s.service.Spend(s.T(), s.organization, cost, func(e *usageservice.Event) { e.UsageID, e.AppID, e.UserID = id, app, user })
}

// stopped is what a run that stopped after its first call to the usage service left: every
// shard and the service rewritten to replacement, and nothing after.
func (s *ForgetUserSuite) stopped(replacement string) {
	for _, shard := range s.shards {
		_, err := shard.Requests.RenameUser(s.ctx, s.app, person, replacement)
		s.Require().NoError(err)
	}
	manage, err := usageservice.NewClient(usageservice.ClientOptions{URL: s.service.URL, ManageKey: s.service.ManageKey})
	s.Require().NoError(err)
	_, err = manage.ForgetUser(s.ctx, "staff@example.com", usageservice.ForgetUser{AppID: s.app, UserID: person, Replacement: replacement})
	s.Require().NoError(err)
}

// runForget runs the usage command, again while its one dial of Redis fails, which it makes
// before it writes anything. Any other error is the command's own.
func (s *ForgetUserSuite) runForget(command []string, out *bytes.Buffer) error {
	var failed error
	_, err := redisready.Retry(s.settings.Redis.Addr, func() (struct{}, error) {
		out.Reset()
		failed = runUsage(command, s.settings, out)
		if failed != nil && strings.Contains(failed.Error(), "usage forget-user: redis:") {
			return struct{}{}, failed
		}
		return struct{}{}, nil
	})
	if err != nil {
		return err
	}
	return failed
}

// forget runs the command with --settle 0 and the args, and answers what it printed.
func (s *ForgetUserSuite) forget(app, user string, args ...string) string {
	var out bytes.Buffer
	command := append([]string{"forget-user", "--app", app, "--user", user, "--actor", "staff@example.com", "--settle", "0s"}, args...)
	s.Require().NoError(s.runForget(command, &out))
	return out.String()
}

// requests is every shard's rows, user by usage id.
func (s *ForgetUserSuite) requests() map[uuid.UUID]store.Request {
	rows := map[uuid.UUID]store.Request{}
	for _, shard := range s.shards {
		var found []store.Request
		s.Require().NoError(shard.ShardDB().NewSelect().Model(&found).Scan(s.ctx))
		for _, row := range found {
			rows[row.UsageID] = row
		}
	}
	return rows
}

// events is the usage service's events, by usage id.
func (s *ForgetUserSuite) events() map[uuid.UUID]ledger.UsageEvent {
	var found []ledger.UsageEvent
	s.Require().NoError(s.service.Ledger.DB().NewSelect().Model(&found).Scan(s.ctx))
	events := map[uuid.UUID]ledger.UsageEvent{}
	for _, event := range found {
		events[event.UsageID] = event
	}
	return events
}

// windows is how many user windows of app's user the usage service keeps.
func (s *ForgetUserSuite) windows(app, user string) int {
	count, err := s.service.Ledger.DB().NewSelect().Model((*ledger.UsageWindow)(nil)).
		Where("subject = ?", usageservice.SubjectUser).Where("app_id = ?", app).Where("user_id = ?", user).Count(s.ctx)
	s.Require().NoError(err)
	return count
}

// spendOf is the count and cost of app's rows on every shard, and of its events.
func (s *ForgetUserSuite) spendOf(app string) [4]int64 {
	var spend [4]int64
	for _, row := range s.requests() {
		if row.CustomerID == app {
			spend[0]++
			spend[1] += row.CostMicros
		}
	}
	for _, event := range s.events() {
		if event.AppID == app {
			spend[2]++
			spend[3] += event.CostMicros
		}
	}
	return spend
}

// userKeys writes the user's holds, the routers' totals of those holds and every day's quota buckets into the routers' Redis.
// It returns those keys and the key of the user's counter in the usage service's Redis, which this function does not write: shipping the user's rows creates it.
func (s *ForgetUserSuite) userKeys(app, user string) (routers, counters []string) {
	ref := usageservice.SubjectRef{OrganizationID: s.organization, Subject: usageservice.SubjectUser, AppID: app, UserID: user}
	routers = append([]string{policy.HoldKey(ref), policy.HoldTotalsKey(ref)}, quota.UserKeys(app, user, time.Now())...)
	for _, key := range routers {
		s.Require().NoError(s.routers.Do(s.ctx, s.routers.B().Hset().Key(key).FieldValue().FieldValue("messages", "3").Build()).Error())
	}
	s.keys = append(s.keys, routers...)
	return routers, []string{ref.Key(usageservice.CounterPrefix)}
}

// present is how many of keys client has.
func (s *ForgetUserSuite) present(client rueidis.Client, keys []string) int64 {
	var found int64
	for _, key := range keys {
		exists, err := client.Do(s.ctx, client.B().Exists().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		found += exists
	}
	return found
}

// settingsOf writes app's user's own policy, a limit of theirs and one of the app's for every
// user, a reset, a grant and a campaign they scheduled.
func (s *ForgetUserSuite) settingsOf(app, user string) {
	shared := s.shards[0]
	audit := store.LimitAudit{CustomerID: app, Source: store.AuditSourceAPI, ActorID: "staff"}
	ten := int64(10)
	s.Require().NoError(shared.Policies.Upsert(s.ctx, &store.Policy{Scope: store.ScopeUser, ScopeID: store.UserScopeID(app, user),
		Document: store.PolicyDocument{Quota: &store.Quota{MessagesPerUserPerDay: &ten}}}))
	for _, limit := range []store.Limit{
		{Subject: usageservice.SubjectUser, Level: store.LevelUser, UserID: user},
		{Subject: usageservice.SubjectUser, Level: store.LevelApp},
	} {
		limit.OrganizationID, limit.AppID, limit.Interval, limit.LimitMicros, limit.UpdatedBy = s.organization, app, usageservice.Daily, 1_000, "staff"
		s.Require().NoError(shared.Limits.Insert(s.ctx, &limit, audit))
	}
	start, _ := usageservice.Window(usageservice.Daily, time.Now())
	s.Require().NoError(shared.UsageResets.InsertMany(s.ctx, []store.UsageReset{{
		OrganizationID: s.organization, Subject: usageservice.SubjectUser, AppID: app, UserID: user,
		Interval: usageservice.Daily, WindowStart: start, BaselineMicros: 5, Reason: "support", Actor: "staff",
	}}, audit))
	s.Require().NoError(shared.LimitGrants.Insert(s.ctx, &store.LimitGrant{
		OrganizationID: s.organization, Subject: usageservice.SubjectUser, AppID: app, UserID: user,
		AmountMicros: 500, Reason: "support", Actor: "staff",
	}, audit))
	s.Require().NoError(shared.Campaigns.Insert(s.ctx, &store.Campaign{CustomerID: app, Name: "renewals", APIKey: "key", UserID: user}))
	s.Require().NoError(shared.ScheduledTasks.Insert(s.ctx, &store.ScheduledTask{
		ID: "reminder", CustomerID: app, UserID: user, Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Now(), Timezone: "UTC", State: store.ScheduledTaskActive,
	}, 0))
}

// userRows is what the shared database holds of app's user: their own policy, the limits naming
// them and the app's for every user, and the user ids on their resets, grants and campaigns.
type userRows struct {
	policy       bool
	ownLimits    int
	appLimits    int
	resetUsers   []string
	grantUsers   []string
	campaignUser []string
}

func (s *ForgetUserSuite) userRows(app, user string) userRows {
	shared := s.shards[0].GlobalDB()
	var rows userRows
	policy, err := s.shards[0].Policies.Get(s.ctx, store.ScopeUser, store.UserScopeID(app, user))
	s.Require().NoError(err)
	rows.policy = policy.Quota != nil
	rows.ownLimits, err = shared.NewSelect().Model((*store.Limit)(nil)).Where("app_id = ?", app).Where("level = ?", store.LevelUser).Count(s.ctx)
	s.Require().NoError(err)
	rows.appLimits, err = shared.NewSelect().Model((*store.Limit)(nil)).Where("app_id = ?", app).Where("level = ?", store.LevelApp).Count(s.ctx)
	s.Require().NoError(err)
	s.Require().NoError(shared.NewSelect().Model((*store.UsageReset)(nil)).Column("user_id").Where("app_id = ?", app).Scan(s.ctx, &rows.resetUsers))
	s.Require().NoError(shared.NewSelect().Model((*store.LimitGrant)(nil)).Column("user_id").Where("app_id = ?", app).Scan(s.ctx, &rows.grantUsers))
	s.Require().NoError(shared.NewSelect().Model((*store.Campaign)(nil)).Column("user_id").Where("customer_id = ?", app).Scan(s.ctx, &rows.campaignUser))
	return rows
}

// snapshotted writes, on a shard, a session of app's user and a hidden message copied from it,
// and answers the session id.
func (s *ForgetUserSuite) snapshotted(shard int, app, user string) string {
	id := "session-" + uuid.NewString()
	now := time.Now().UTC()
	s.Require().NoError(s.shards[shard].Sessions.Upsert(s.ctx, &store.AgentSession{
		ID: id, CustomerID: app, AgentName: "docs", UserID: user, CallerKind: "user", CreatedAt: now,
	}))
	s.Require().NoError(s.shards[shard].BranchMessages.UpsertMany(s.ctx, []store.AgentBranchMessage{{
		SessionID: id, OriginalMessageID: "m-" + uuid.NewString(), CustomerID: app, ResponseID: "second",
		SwitchID: "switch", ChatCreatedAt: now, AuthorID: user, Message: map[string]any{"text": "hello from " + user},
	}}))
	return id
}

// snapshots is how many hidden messages app's sessions hold on every shard, by the user of the
// session they were copied from.
func (s *ForgetUserSuite) snapshots(app string) map[string]int {
	found := map[string]int{}
	for _, shard := range s.shards {
		var users []string
		s.Require().NoError(shard.ShardDB().NewRaw(
			`SELECT s.user_id FROM agent_branch_messages AS m JOIN agent_sessions AS s ON s.id = m.session_id WHERE m.customer_id = ? AND s.customer_id = ?`,
			app, app).Scan(s.ctx, &users))
		for _, user := range users {
			found[user]++
		}
	}
	return found
}

// forgottenAs is the one replacement every row of the user now carries.
func (s *ForgetUserSuite) forgottenAs(out string) string {
	_, rest, found := strings.Cut(out, "replacing the user's id with ")
	s.Require().True(found, out)
	replacement, _, _ := strings.Cut(rest, "\n")
	s.Require().True(usageservice.IsReplacement(replacement), replacement)
	return replacement
}

func (s *ForgetUserSuite) TestForgettingAUserRewritesEveryShardAndTheUsageService() {
	ids := []uuid.UUID{s.recorded(0, s.app, person, 300), s.recorded(0, s.app, person, 200), s.recorded(1, s.app, person, 500)}
	grace := s.recorded(1, s.app, "grace", 70)
	before := s.spendOf(s.app)

	out := s.forget(s.app, person)

	replacement := s.forgottenAs(out)
	s.Contains(out, "requests: 3 rows rewritten")
	s.Contains(out, "usage service: 3 events, 4 windows rewritten")
	requests, events := s.requests(), s.events()
	for _, id := range ids {
		s.Equal(replacement, requests[id].UserID, "on both shards")
		s.Equal(replacement, events[id].UserID)
	}
	s.Equal("grace", requests[grace].UserID)
	s.Equal("grace", events[grace].UserID)
	s.Zero(s.windows(s.app, person))
	s.Equal(len(usageservice.Intervals), s.windows(s.app, replacement))
	s.Equal(before, s.spendOf(s.app), "count and cost per app are unchanged")
	s.Equal([4]int64{4, 1070, 4, 1070}, before)
}

func (s *ForgetUserSuite) TestForgettingAUserWaitsForEveryShardToRunItsPart() {
	s.stopThere()
	here, there := s.recorded(0, s.app, person, 300), s.recorded(1, s.app, person, 500)
	var out bytes.Buffer
	finished := make(chan error, 1)
	go func() {
		finished <- s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com", "--settle", "0s"}, &out)
	}()

	s.Never(func() bool { return len(finished) > 0 }, time.Second, 20*time.Millisecond, "it finished before the shard there ran its part")
	s.Equal(person, s.requests()[there].UserID)
	s.working()
	select {
	case err := <-finished:
		s.Require().NoError(err)
	case <-time.After(time.Minute):
		s.FailNow("it never finished once the shard there ran its part")
	}

	replacement := s.forgottenAs(out.String())
	s.Contains(out.String(), "requests: 2 rows rewritten", "both shards' counts")
	s.Equal(replacement, s.requests()[here].UserID)
	s.Equal(replacement, s.requests()[there].UserID)
}

func (s *ForgetUserSuite) TestARunThatWaitedLongerThanItsWaitNamesTheShardBehind() {
	s.stopThere()
	s.recorded(1, s.app, person, 500)

	err := s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com", "--dry-run", "--wait", "1s"}, &bytes.Buffer{})

	s.Require().Error(err)
	s.Contains(err.Error(), "waits on shards there")
}

func (s *ForgetUserSuite) TestForgettingAUserDeletesTheirBranchSnapshotsOnEveryShardAlone() {
	other := "other-" + s.app
	s.snapshotted(0, s.app, person)
	s.snapshotted(1, s.app, person)
	s.snapshotted(1, s.app, "grace")
	s.snapshotted(0, other, person)

	out := s.forget(s.app, person)

	s.Contains(out, "branch snapshots: 2 messages deleted")
	s.Equal(map[string]int{"grace": 1}, s.snapshots(s.app))
	s.Equal(map[string]int{person: 1}, s.snapshots(other), "another app's user of the same id keeps theirs")
}

func (s *ForgetUserSuite) TestADryRunCountsBranchSnapshotsAndKeepsThem() {
	s.snapshotted(0, s.app, person)
	s.snapshotted(1, s.app, person)

	out := s.forget(s.app, person, "--dry-run")

	s.Contains(out, "branch snapshots: 2 messages to delete\n")
	s.Equal(map[string]int{person: 2}, s.snapshots(s.app))
}

func (s *ForgetUserSuite) TestForgettingAUserLeavesOtherAppsAlone() {
	other := "other-" + s.app
	s.recorded(0, s.app, person, 100)
	theirs := s.recorded(1, other, person, 40)
	routers, counters := s.userKeys(other, person)
	s.settingsOf(other, person)
	before := s.userRows(other, person)

	s.forget(s.app, person)

	s.Equal(person, s.requests()[theirs].UserID)
	s.Equal(person, s.events()[theirs].UserID)
	s.Equal(len(usageservice.Intervals), s.windows(other, person))
	s.Equal(int64(len(routers)), s.present(s.routers, routers))
	s.Equal(int64(1), s.present(s.counters, counters))
	s.Equal(before, s.userRows(other, person))
	s.Equal(userRows{policy: true, ownLimits: 1, appLimits: 1, resetUsers: []string{person}, grantUsers: []string{person},
		campaignUser: []string{person}}, before)
}

func (s *ForgetUserSuite) TestForgettingAUserClearsTheirCountersPolicyAndLimits() {
	s.recorded(0, s.app, person, 100)
	routers, counters := s.userKeys(s.app, person)
	s.settingsOf(s.app, person)
	s.Require().Equal(int64(1), s.present(s.counters, counters), "shipping their row mirrored their counter")

	out := s.forget(s.app, person)

	replacement := s.forgottenAs(out)
	s.Zero(s.present(s.routers, routers), "their holds and quota buckets")
	s.Zero(s.present(s.counters, counters), "their spend counter")
	s.Contains(out, "redis: 12 keys deleted")
	s.Equal(userRows{appLimits: 1, resetUsers: []string{replacement}, grantUsers: []string{replacement},
		campaignUser: []string{replacement}}, s.userRows(s.app, person), "the app's limit for every user is what applies now")
	s.Contains(out, "shared database: 1 policies and 1 limits deleted; 1 resets, 1 grants and 1 campaigns rewritten")
}

func (s *ForgetUserSuite) TestForgettingAUserDropsTheirPolicyARouterCached() {
	router, err := store.OpenShards(store.Options{
		DSN: s.settings.Postgres.DSN, ShardDSN: s.settings.Postgres.ShardDSN, Shard: s.settings.Shard, Shards: s.settings.Shards,
		Redis: store.Redis{Address: s.settings.Redis.Addr},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(router.Close()) })
	s.settingsOf(s.app, person)
	cached, err := router.Policies.Get(s.ctx, store.ScopeUser, store.UserScopeID(s.app, person))
	s.Require().NoError(err)
	s.Require().NotNil(cached.Quota)

	s.forget(s.app, person)

	s.Eventually(func() bool {
		read, err := router.Policies.Get(s.ctx, store.ScopeUser, store.UserScopeID(s.app, person))
		s.Require().NoError(err)
		return read.Quota == nil
	}, 5*time.Second, 10*time.Millisecond, "the router still answers the policy the user had")
}

func (s *ForgetUserSuite) TestTheAuditRowNeverNamesTheUser() {
	s.recorded(0, s.app, person, 100)
	s.settingsOf(s.app, person)
	s.snapshotted(0, s.app, person)

	out := s.forget(s.app, person)

	replacement := s.forgottenAs(out)
	s.NotContains(out, person)
	entries, err := s.shards[0].AuditEntries.Select(s.ctx, s.app, store.AuditEntryFilter{ResourceType: store.AuditEndUser})
	s.Require().NoError(err)
	s.Require().Len(entries, 1)
	entry := entries[0]
	s.Equal([]string{replacement, store.AuditSourceCLI, "staff@example.com"}, []string{entry.ResourceID, entry.Source, entry.ActorID})
	s.Contains(out, "audit: "+entry.ID)
	recorded, err := json.Marshal(entry)
	s.Require().NoError(err)
	s.NotContains(string(recorded), person)
	counts := map[string]float64{}
	for _, change := range entry.Changes {
		counts[change.Field] = change.After.(float64)
	}
	s.Equal(map[string]float64{
		"requests": 1, "call_legs": 0, "branch_messages": 1, "agent_logs": 0, "events": 1, "windows": 4, "redis_keys": 1,
		"policies_deleted": 1, "limits_deleted": 1, "resets": 1, "grants": 1, "campaigns": 1, "tasks_deleted": 1, "task_changes_redacted": 0,
		"phones_unlinked": 0, "contacts_unlinked": 0, "channel_links_deleted": 0, "profiles_deleted": 0, "claims": 0,
		"channel_threads_deleted": 0, "channel_thread_members_deleted": 0, "episodes_deleted": 0, "channel_deliveries_deleted": 0,
		"channel_link_failures_deleted": 0,
	}, counts)
	var audits []ledger.ManageAudit
	s.Require().NoError(s.service.Ledger.DB().NewSelect().Model(&audits).Where("action = ?", ledger.ActionForgetUser).Scan(s.ctx))
	s.Require().Len(audits, 1, "one organization rewritten in the usage service, audited there too")
	s.NotContains(string(audits[0].After), person)
}

func (s *ForgetUserSuite) TestADryRunChangesNothing() {
	id := s.recorded(0, s.app, person, 100)
	s.recorded(1, s.app, person, 100)
	routers, counters := s.userKeys(s.app, person)
	s.settingsOf(s.app, person)
	before := s.userRows(s.app, person)

	out := s.forget(s.app, person, "--dry-run")

	s.Equal("dry run, nothing is changed\nscheduled tasks: 1 to delete, 0 recorded changes to redact\nrequests: 2 rows\ncall legs: 0 rows\n"+
		"branch snapshots: 0 messages to delete\nagent logs: 0 to delete\nusage service: 2 events, 4 windows\nredis: 12 keys\n"+
		"shared database: 1 policies and 1 limits to delete; 1 resets, 1 grants and 1 campaigns to rewrite\n"+
		"links: 0 phone links, 0 channel link codes and 0 profiles to delete; 0 contacts to unlink; 0 claimed guests to rewrite\n"+
		"channels: 0 threads, 0 chat memberships, 0 episodes, 0 line deliveries and 0 link code counts to delete\n", out)
	s.Equal(person, s.requests()[id].UserID)
	s.Equal(person, s.events()[id].UserID)
	s.Equal(len(usageservice.Intervals), s.windows(s.app, person))
	s.Equal(int64(len(routers)), s.present(s.routers, routers))
	s.Equal(int64(1), s.present(s.counters, counters))
	s.Equal(before, s.userRows(s.app, person))
	entries, err := s.shards[0].AuditEntries.Select(s.ctx, s.app, store.AuditEntryFilter{ResourceType: store.AuditEndUser})
	s.Require().NoError(err)
	s.Empty(entries)
}

// holdFirstDial puts a TCP forwarder in front of the routers' Redis that holds the first
// connection which does not open with redisready's PING past rueidis' 5 s dial timeout, the
// command's dial, and forwards every other.
func (s *ForgetUserSuite) holdFirstDial() {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	done := make(chan struct{})
	s.T().Cleanup(func() {
		close(done)
		listener.Close()
	})
	target := s.settings.Redis.Addr
	var held atomic.Bool
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				opening := bufio.NewReader(conn)
				first, err := opening.Peek(4)
				if err != nil {
					return
				}
				if string(first) != "PING" && held.CompareAndSwap(false, true) {
					select {
					case <-time.After(6 * time.Second):
					case <-done:
					}
					return
				}
				upstream, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer upstream.Close()
				go io.Copy(upstream, opening)
				io.Copy(conn, upstream)
			}()
		}
	}()
	s.settings.Redis.Addr = listener.Addr().String()
	// When the usage mirror shares Redis database 0 with the router, keep both URLs on the same
	// endpoint so forgetRedis deduplicates them instead of scanning database 0 twice.
	if usagetest.RedisDB == 0 {
		s.settings.Usage.RedisURL = "redis://" + listener.Addr().String() + "/0"
	}
}

func (s *ForgetUserSuite) TestARunWhoseRedisDialStallsIsRunAgain() {
	s.recorded(0, s.app, person, 100)
	s.recorded(1, s.app, person, 100)
	routers, _ := s.userKeys(s.app, person)
	s.Require().NotEmpty(routers)
	s.holdFirstDial()

	out := s.forget(s.app, person, "--dry-run")

	s.Contains(out, "requests: 2 rows\n")
	s.Contains(out, "redis: 12 keys\n", "the Redis was reached on the second run")
}

func (s *ForgetUserSuite) TestARunWhoseUsageServiceIsGoneFailsAtOnce() {
	s.recorded(0, s.app, person, 100)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.settings.Usage.URL = "http://" + closed.Addr().String()
	s.Require().NoError(closed.Close())
	started := time.Now()

	err = s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com", "--dry-run"}, &bytes.Buffer{})

	s.Require().Error(err)
	s.NotContains(err.Error(), "redis:")
	s.Less(time.Since(started), 10*time.Second, "an error that is not the Redis dial is not run again")
}

func (s *ForgetUserSuite) TestARunThatStoppedIsFinishedWithItsReplacement() {
	ids := []uuid.UUID{s.recorded(0, s.app, person, 300), s.recorded(1, s.app, person, 200)}
	late := s.written(1, s.app, person, 50)
	routers, counters := s.userKeys(s.app, person)
	s.settingsOf(s.app, person)
	replacement := usageservice.NewReplacement()
	s.stopped(replacement)
	// A batch the shipper read before the shards were rewritten, landing after the run stopped.
	s.shipped(late, s.app, person, 50)

	out := s.forget(s.app, person, "--replacement", replacement)

	s.Equal(replacement, s.forgottenAs(out))
	s.Contains(out, "requests: 0 rows rewritten", "the rows the stopped run rewrote are not matched again")
	s.Contains(out, "usage service: 1 events, 4 windows rewritten")
	requests, events := s.requests(), s.events()
	for _, id := range append(ids, late) {
		s.Equal(replacement, requests[id].UserID)
		s.Equal(replacement, events[id].UserID)
	}
	s.Zero(s.windows(s.app, person))
	s.Equal(len(usageservice.Intervals), s.windows(s.app, replacement), "the late window is merged into the replacement's")
	s.Equal([4]int64{3, 550, 3, 550}, s.spendOf(s.app))
	s.Zero(s.present(s.routers, routers))
	s.Zero(s.present(s.counters, counters))
	s.Equal(userRows{appLimits: 1, resetUsers: []string{replacement}, grantUsers: []string{replacement},
		campaignUser: []string{replacement}}, s.userRows(s.app, person))
	entries, err := s.shards[0].AuditEntries.Select(s.ctx, s.app, store.AuditEntryFilter{ResourceType: store.AuditEndUser})
	s.Require().NoError(err)
	s.Require().Len(entries, 1, "one audit row, for the run that completed")
	s.Equal(replacement, entries[0].ResourceID)
}

func (s *ForgetUserSuite) TestAFinishingRunFindsTheCountersOfRowsAlreadyRewritten() {
	s.recorded(0, s.app, person, 100)
	_, counters := s.userKeys(s.app, person)
	replacement := usageservice.NewReplacement()
	s.stopped(replacement)

	out := s.forget(s.app, person, "--replacement", replacement)

	s.Contains(out, "usage service: 0 events, 0 windows rewritten")
	s.Zero(s.present(s.counters, counters), "found through the organization of the rows that carry the replacement")
}

func (s *ForgetUserSuite) TestAReplacementNoRunPrintedIsRefused() {
	id := s.recorded(0, s.app, person, 100)

	for _, replacement := range []string{"grace", "forgotten:ada", usageservice.ForgottenPrefix + strings.Repeat("A", 32)} {
		err := s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com",
			"--replacement", replacement}, &bytes.Buffer{})
		s.ErrorContains(err, "--replacement", replacement)
	}

	s.Equal(person, s.requests()[id].UserID)
	s.Equal(person, s.events()[id].UserID)
}

func (s *ForgetUserSuite) TestForgettingAUserNeedsTheManageKey() {
	s.settings.Usage.ManageKey = ""

	err := s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com"}, &bytes.Buffer{})

	s.ErrorContains(err, "ROUTER_USAGE_MANAGE_KEY")
}

func (s *ForgetUserSuite) TestForgettingAUserDeletesTheirScheduledTasks() {
	s.recorded(0, s.app, person, 100)
	s.Require().NoError(s.shards[0].StartDataCapture(s.ctx, s.app, time.Hour, time.Second))
	s.settingsOf(s.app, person)
	s.settingsOf("other-"+s.app, person)
	s.Contains(s.forget(s.app, person, "--dry-run"), "\nscheduled tasks: 1 to delete, 1 recorded changes to redact\n")

	out := s.forget(s.app, person)

	s.Contains(out, "\nscheduled tasks: 1 deleted, 1 recorded changes redacted\nmemory moves: 0 deleted, their guests' memories with them\nrequests: ",
		"the tasks go first, so none runs during the forget, then the memory moves, before anything waits")
	_, err := s.shards[0].ScheduledTasks.Get(s.ctx, s.app, "reminder")
	s.ErrorIs(err, store.ErrNoScheduledTask)
	_, err = s.shards[0].ScheduledTasks.Get(s.ctx, "other-"+s.app, "reminder")
	s.Require().NoError(err, "the same user id in another app keeps theirs")
}

// reachedOf writes, for app's user, a call leg on each shard, an agent log, a phone link, a
// channel link code, a contact map row linked to them and their profile.
func (s *ForgetUserSuite) reachedOf(app, user, phone string) {
	shared := s.shards[0]
	for _, shard := range s.shards {
		_, err := shard.ShardDB().NewInsert().Model(&store.CallLeg{CustomerID: app, UserID: user, CallType: "phone", CallID: "call-" + uuid.NewString(),
			Vendor: "twilio", Direction: store.Outbound, LocalNumber: "+15550100", RemoteNumber: phone, DialedAt: time.Now()}).Exec(s.ctx)
		s.Require().NoError(err)
	}
	s.Require().NoError(shared.AgentLogs.Insert(s.ctx, &store.AgentLog{CustomerID: app, UserID: user, Source: "agent", Severity: "info",
		EventType: "turn", Message: "a turn"}))
	s.Require().NoError(shared.UserPhones.Link(s.ctx, &store.UserPhone{CustomerID: app, UserID: user, Phone: phone}))
	s.Require().NoError(shared.ChannelLinks.Insert(s.ctx, &store.ChannelLink{CustomerID: app, ConfigID: "agent", UserID: user,
		ExpiresAt: time.Now().Add(time.Hour)}, func() (string, error) { return phone[len(phone)-6:], nil }))
	s.Require().NoError(shared.ContactMapEntries.Upsert(s.ctx, &store.ContactMapEntry{CustomerID: app, ConfigID: "agent", Kind: "sms",
		Address: phone, ConversationID: "conversation", UserID: user}))
	s.Require().NoError(shared.Users.Insert(s.ctx, &store.User{CustomerID: app, ID: user, Kind: store.UserKindAuthenticated, Email: user}))
}

// namingRows counts, for each table that reachedOf writes, the rows of app naming user.
func (s *ForgetUserSuite) namingRows(app, user string) map[string]int {
	found := map[string]int{}
	for _, shard := range s.shards {
		count, err := shard.ShardDB().NewSelect().Model((*store.CallLeg)(nil)).Where("customer_id = ? AND user_id = ?", app, user).Count(s.ctx)
		s.Require().NoError(err)
		found["call_legs"] += count
		logs, err := shard.ShardDB().NewSelect().Model((*store.AgentLog)(nil)).Where("customer_id = ? AND user_id = ?", app, user).Count(s.ctx)
		s.Require().NoError(err)
		found["agent_logs"] += logs
	}
	for table, where := range map[string]string{
		"agent_logs": "user_id = ?", "user_phones": "user_id = ?", "channel_links": "user_id = ?", "contact_map": "user_id = ?", "users": "id = ?",
	} {
		var count int
		s.Require().NoError(s.shards[0].GlobalDB().QueryRowContext(s.ctx,
			"SELECT count(*) FROM "+table+" WHERE customer_id = ? AND "+where, app, user).Scan(&count))
		found[table] += count
	}
	return found
}

func (s *ForgetUserSuite) TestForgettingAUserReachesTheirCallLegsLogsLinksAndProfile() {
	other := "other-" + s.app
	s.recorded(0, s.app, person, 100)
	s.reachedOf(s.app, person, "+15550199")
	s.reachedOf(s.app, "grace", "+15550198")
	s.reachedOf(other, person, "+15550199")
	every := map[string]int{"call_legs": 2, "agent_logs": 1, "user_phones": 1, "channel_links": 1, "contact_map": 1, "users": 1}
	s.Require().Equal(every, s.namingRows(s.app, person))

	dry := s.forget(s.app, person, "--dry-run")

	s.Contains(dry, "\ncall legs: 2 rows\n")
	s.Contains(dry, "\nagent logs: 1 to delete\n")
	s.Contains(dry, "\nlinks: 1 phone links, 1 channel link codes and 1 profiles to delete; 1 contacts to unlink; 0 claimed guests to rewrite\n")
	s.Equal(every, s.namingRows(s.app, person), "a dry run changes nothing")

	out := s.forget(s.app, person)

	replacement := s.forgottenAs(out)
	s.Contains(out, "\ncall legs: 2 rows rewritten\n")
	s.Contains(out, "\nagent logs: 1 deleted\n")
	s.Contains(out, "\nlinks: 1 phone links, 1 channel link codes and 1 profiles deleted; 1 contacts unlinked; 0 claimed guests rewritten\n")
	s.Equal(map[string]int{"call_legs": 0, "agent_logs": 0, "user_phones": 0, "channel_links": 0, "contact_map": 0, "users": 0},
		s.namingRows(s.app, person))
	s.Equal(2, s.namingRows(s.app, replacement)["call_legs"], "the legs stay, as billed, on both shards")
	s.Equal(every, s.namingRows(s.app, "grace"), "another user keeps theirs")
	s.Equal(every, s.namingRows(other, person), "the same user id in another app keeps theirs")
}

// A move of a guest the user claimed holds memories the forget has to delete: without a memory
// store to delete them with, the forget stops before it changes anything of the move.
func (s *ForgetUserSuite) TestForgettingAUserWithAMemoryMoveAndNoMemoryStoreIsRefused() {
	s.T().Setenv("MEM0_API_KEY", "")
	s.Require().NoError(s.shards[0].GuestMemoryMoves.Queue(s.ctx, store.GuestMemoryMove{CustomerID: s.app, GuestID: "guest-of-" + person, UserID: person}))

	err := s.runForget([]string{"forget-user", "--app", s.app, "--user", person, "--actor", "staff@example.com", "--settle", "0s"}, &bytes.Buffer{})

	s.ErrorContains(err, "MEM0_API_KEY")
	_, pending, err := s.shards[0].GuestMemoryMoves.Pending(s.ctx, s.app, "guest-of-"+person)
	s.Require().NoError(err)
	s.True(pending, "the move is kept for a forget that can delete its memories")
}
