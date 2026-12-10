//go:build integration

package store

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
)

// app stores an organization and an app inside it, which is what a key needs to exist.
func (s *StoreSuite) app() App {
	org := Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &org))

	app := App{OrganizationID: org.ID, Name: "production"}
	s.Require().NoError(s.store.Apps.Insert(s.ctx, &app))
	return app
}

func (s *StoreSuite) TestAnAppNeedsAnOrganizationAndAName() {
	s.Error(s.store.Apps.Insert(s.ctx, &App{Name: "production"}))
	s.Error(s.store.Apps.Insert(s.ctx, &App{OrganizationID: "org-1"}))
}

func (s *StoreSuite) TestAnAppKeepsTheIDItWasGivenAndIsReadBack() {
	org := Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &org))
	app := App{ID: "moved-app", OrganizationID: org.ID, Name: "production"}
	s.Require().NoError(s.store.Apps.Insert(s.ctx, &app))

	read, err := s.store.Apps.Get(s.ctx, "moved-app")
	s.Require().NoError(err)
	s.Equal(org.ID, read.OrganizationID)
	_, err = s.store.Apps.Get(s.ctx, "never-made")
	s.ErrorIs(err, ErrNoApp)
}

func (s *StoreSuite) TestAnAppsSettingsAreItsOwnAndAnUnknownAppAdmitsEverybody() {
	app, other := s.app(), s.app()
	_, err := s.store.GlobalDB().NewUpdate().Model((*App)(nil)).
		Set(`settings = '{"allow_anonymous": false, "agent_teams": true}'`).Where("id = ?", app.ID).Exec(s.ctx)
	s.Require().NoError(err)

	settings, err := s.store.Apps.GetSettings(s.ctx, app.ID)
	s.Require().NoError(err)
	s.False(settings.AnonymousAllowed())
	s.True(settings.GuestAllowed())
	s.True(settings.AgentTeamsChecked())
	for _, id := range []string{other.ID, "never-made"} {
		settings, err := s.store.Apps.GetSettings(s.ctx, id)
		s.Require().NoError(err)
		s.Equal(AppSettings{}, settings, id)
	}
	_, err = s.store.Apps.GetSettings(s.ctx, "")
	s.Error(err)
}

func (s *StoreSuite) TestAnAppIsKnownWhenRegisteredOrSeenWithAnOrganization() {
	registered := s.app()
	s.member("seen-app", "org-1")

	known, err := s.store.Apps.Known(s.ctx, []string{registered.ID, "seen-app", "elsewhere"})
	s.Require().NoError(err)
	s.Equal(map[string]bool{registered.ID: true, "seen-app": true}, known)
}

func (s *StoreSuite) TestAppQueryBudgets() {
	org := Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &org))
	app := App{OrganizationID: org.ID, Name: "production"}
	s.Equal(3+s.redisTrips(1), s.countQueries(func() { s.Require().NoError(s.store.Apps.Insert(s.ctx, &app)) }),
		"begin, the write, its transaction's id when there is a cache, and commit")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.Apps.Get(s.ctx, app.ID)
		s.Require().NoError(err)
	}))
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.Apps.Known(s.ctx, []string{app.ID, "a", "b"})
		s.Require().NoError(err)
	}), "registered and seen apps in one union")
	settings := func() {
		_, err := s.store.Apps.GetSettings(s.ctx, app.ID)
		s.Require().NoError(err)
	}
	s.Equal(1, s.countQueries(settings))
	if s.store.cache != nil {
		settings()
		s.Equal(0, s.countQueries(func() { s.Equal(0, s.countRedis(settings)) }), "then the local cache answers")
	}
}

func (s *StoreSuite) TestAnAppsRoutingPolicyIsWrittenWithoutTouchingItsOtherSettings() {
	app := s.app()
	_, err := s.store.GlobalDB().NewUpdate().Model((*App)(nil)).
		Set(`settings = '{"allow_anonymous": false}'`).Where("id = ?", app.ID).Exec(s.ctx)
	s.Require().NoError(err)

	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyEUOnly))

	read, err := s.store.Apps.Get(s.ctx, app.ID)
	s.Require().NoError(err)
	s.Equal("eu_only", read.Settings.RoutingPolicy)
	s.False(read.Settings.AnonymousAllowed())
}

func (s *StoreSuite) TestAnAppsRoutingPolicyIsReadBackAtOnceAfterACachedRead() {
	app := s.app()
	before, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "")
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyClosest, before)

	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyUSEast))

	after, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "")
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyUSEast, after)
}

func (s *StoreSuite) TestAnAppsRoutingPolicyWhoseCommitAnswerIsLostIsReadBackAtOnce() {
	if s.store.cache == nil {
		s.T().Skipf("%s not set", redisAddressVar)
	}
	app := s.app()
	_, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "")
	s.Require().NoError(err)
	_, lossy := s.lossyStore(false)

	s.Require().Error(lossy.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyEUOnly), "the COMMIT's answer never comes")

	policy, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "")
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyEUOnly, policy, "the COMMIT landed, and the cached settings were dropped with no answer to it")
}

func (s *StoreSuite) TestClearingAnAppsRoutingPolicyMakesItClosest() {
	app := s.app()
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyUSOnly))

	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, ""))

	read, err := s.store.Apps.Get(s.ctx, app.ID)
	s.Require().NoError(err)
	s.Empty(read.Settings.RoutingPolicy)
	policy, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "")
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyClosest, policy)
}

func (s *StoreSuite) TestARoutingPolicyThatIsNoneIsRefused() {
	app := s.app()

	err := s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, "eu")

	invalid, ok := errors.AsType[*ValidationError](err)
	s.Require().True(ok, "%v", err)
	s.Equal("routing_policy", invalid.Field)
}

func (s *StoreSuite) TestARoutingPolicyForAnAppWithNoRowIsRefused() {
	s.ErrorIs(s.store.Apps.SetRoutingPolicy(s.ctx, "never-made", shardmap.PolicyEUOnly), ErrNoApp)
}

func (s *StoreSuite) TestAnAgentsRoutingPolicyWinsOverItsAppsAndAnAgentWithNoneFollowsTheApp() {
	app := s.app()
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyUSEast))
	kept := &AgentConfig{CustomerID: app.ID, Name: "kept", RoutingPolicy: "eu_only"}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, kept))
	following := &AgentConfig{CustomerID: app.ID, Name: "following"}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, following))

	policy, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, kept.ID)
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyEUOnly, policy)
	policy, err = s.store.Apps.RoutingPolicy(s.ctx, app.ID, following.ID)
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyUSEast, policy)
}

// Catches an agent's policy, stored or imported before its app's, taking its work out of the
// geography its app keeps it in.
func (s *StoreSuite) TestAnAppsStrictRoutingPolicyWinsOverItsAgentsOwn() {
	app := s.app()
	config := &AgentConfig{CustomerID: app.ID, Name: "loose", RoutingPolicy: "us_only"}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, config))
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(s.ctx, app.ID, shardmap.PolicyEUOnly))

	policy, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, config.ID)
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyEUOnly, policy)
}

func (s *StoreSuite) TestAnAgentsRoutingPolicyIsKeptByAnUpdateAndReadBackAfterIt() {
	app := s.app()
	config := &AgentConfig{CustomerID: app.ID, Name: "kept", RoutingPolicy: "canada_only"}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, config))
	_, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, config.ID)
	s.Require().NoError(err)

	config.RoutingPolicy = "us_only"
	s.Require().NoError(s.store.AgentConfigs.Update(s.ctx, config))

	policy, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, config.ID)
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyUSOnly, policy)
}

func (s *StoreSuite) TestTheRoutingPolicyOfAConfigTheAppDoesNotHoldIsAnError() {
	app := s.app()

	_, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, "never-made")
	s.ErrorIs(err, ErrNoAgentConfig)
}

func (s *StoreSuite) TestAWarmRoutingPolicyReadSendsNoQuery() {
	if s.store.cache == nil {
		s.T().Skip("the store has no Redis to cache in")
	}
	app := s.app()
	config := &AgentConfig{CustomerID: app.ID, Name: "warm"}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, config))
	read := func() {
		_, err := s.store.Apps.RoutingPolicy(s.ctx, app.ID, config.ID)
		s.Require().NoError(err)
	}
	read()

	s.Equal(0, s.countQueries(read))
}

func (s *StoreSuite) TestAnAppIsInTheOrganizationItIsRegisteredUnder() {
	registered := s.app()

	for app, want := range map[string]bool{registered.ID: true, "app-never": false} {
		in, err := s.store.Apps.Holds(s.ctx, registered.OrganizationID, app)
		s.Require().NoError(err)
		s.Equal(want, in, app)
		other, err := s.store.Apps.Holds(s.ctx, "org-other", app)
		s.Require().NoError(err)
		s.False(other, app)
	}
}

func (s *StoreSuite) TestAnOrganizationsAppsAreTheOnesRegisteredUnderItAndItsOwn() {
	org := Organization{Name: "registering"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &org))
	s.member("app-b", org.ID)
	s.member("app-a", org.ID)
	s.member("app-elsewhere", "org-other")

	apps, err := s.store.Apps.Apps(s.ctx, org.ID)

	s.Require().NoError(err)
	s.Require().NotEmpty(apps)
	s.Equal(org.ID, apps[0], "its own id first")
	s.ElementsMatch([]string{org.ID, "app-a", "app-b"}, apps, "not another organization's apps")
	s.Less(slices.Index(apps, "app-a"), slices.Index(apps, "app-b"), "in order")

	members, err := s.store.Apps.Members(s.ctx, org.ID)
	s.Require().NoError(err)
	s.Equal([]string{"app-a", "app-b"}, members, "without its own id, which is no member")
}

func (s *StoreSuite) TestAnAppOfAnOrganizationsIdWithAnotherOrganizationIsLeftOutOfItsActivity() {
	org := "org-" + uuid.NewString()
	s.member("member", org)
	s.member(org, "org-other")

	activity, err := s.store.Apps.ActivityApps(s.ctx, org)
	s.Require().NoError(err)
	s.Equal([]string{"member"}, activity, "the app of the organization's id is another organization's")

	own := "org-" + uuid.NewString()
	s.member("member-2", own)
	activity, err = s.store.Apps.ActivityApps(s.ctx, own)
	s.Require().NoError(err)
	s.Equal([]string{own, "member-2"}, activity, "with no such app registered, the organization's own id counts")
}

func (s *StoreSuite) TestAnAppMovedToAnotherOrganizationIsAnsweredUnderTheNewOneOnEveryReplica() {
	replica := s.replica()
	app := "app-" + newID()
	s.member(app, "org-first")
	under, err := replica.Apps.OrganizationOf(s.ctx, app)
	s.Require().NoError(err)
	s.Equal("org-first", under)

	s.member(app, "org-second")

	s.Eventually(func() bool {
		under, err := replica.Apps.OrganizationOf(s.ctx, app)
		return err == nil && under == "org-second"
	}, 2*time.Second, 10*time.Millisecond, "the other replica still has the old organization")
}

func (s *StoreSuite) TestAppMembershipQueryBudgets() {
	app := s.app()
	get := func() {
		_, err := s.store.Apps.OrganizationOf(s.ctx, app.ID)
		s.Require().NoError(err)
	}
	s.Equal(1, s.countQueries(get))
	if s.store.cache != nil {
		get()
		s.Equal(0, s.countQueries(func() { s.Equal(0, s.countRedis(get)) }), "then the local cache answers")
	}

	a, b := s.app(), s.app()
	s.Equal(1, s.countQueries(func() {
		owners, err := s.store.Apps.OrganizationsOf(s.ctx, []string{a.ID, b.ID, "app-never"})
		s.Require().NoError(err)
		s.Equal(map[string]string{a.ID: a.OrganizationID, b.ID: b.OrganizationID}, owners, "an app no row names is left out")
	}), "many apps are read in one statement")

	s.Equal(1, s.countQueries(func() {
		apps, err := s.store.Apps.Apps(s.ctx, app.OrganizationID)
		s.Require().NoError(err)
		s.Equal([]string{app.OrganizationID, app.ID}, apps)
	}))
	s.Equal(2, s.countQueries(func() {
		_, err := s.store.Apps.ActivityApps(s.ctx, app.OrganizationID)
		s.Require().NoError(err)
	}), "its apps, then whether the app of its own id is another organization's")
}

func (s *StoreSuite) TestUpsertingAnAppKeepsItsSettings() {
	app := s.app()
	_, err := s.store.GlobalDB().NewUpdate().Model((*App)(nil)).
		Set("settings = ?", `{"allow_guest":false}`).Where("id = ?", app.ID).Exec(s.ctx)
	s.Require().NoError(err)

	moved := "org-" + uuid.NewString()
	s.Require().NoError(s.store.Organizations.Ensure(s.ctx, moved))
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &App{ID: app.ID, OrganizationID: moved, Name: "renamed"}))

	got, err := s.store.Apps.Get(s.ctx, app.ID)
	s.Require().NoError(err)
	s.Equal(moved, got.OrganizationID)
	s.Equal("renamed", got.Name)
	s.False(got.Settings.GuestAllowed(), "an upsert leaves the settings alone")
}
