//go:build integration

package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// A guest this router minted holds a token that names no role, so it authenticates as a full
// user does, and the router knows it for a guest by its row.

// mintedGuest is a guest of the suite's app the router minted, holding the token it was handed.
//
// The app's Stream secret is its API key's secret here, as it is for an app that holds its token
// for the router, Chat and Video alike, so the router verifies the token it minted.
func (s *RouterSuite) mintedGuest() *testClient {
	identity, err := s.apps.deployment.For(context.Background(), s.customerID())
	s.Require().NoError(err)
	identity.Secret = streamapp.NewSecret(s.app.secret)
	s.apps.mu.Lock()
	s.apps.own[s.customerID()] = identity
	s.apps.mu.Unlock()
	s.stream.Invalidate(s.customerID())

	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.data.createAnonymous().do(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{}, &minted))
	header := http.Header{}
	header.Set("Authorization", "Bearer "+minted.Token)
	return &testClient{suite: s, header: header, apiKey: s.app.key, secret: s.app.secret, kind: user, userID: minted.Id, token: minted.Token}
}

// recordedGuest is a minted guest of an app that no longer admits guests, so it is not minted
// over HTTP.
func (s *RouterSuite) recordedGuest() *testClient {
	id := guestPrefix + s.utils.uuid()
	s.Require().NoError(s.store.Users.InsertGuest(context.Background(), &store.User{
		ID: id, CustomerID: s.customerID(), Name: "Guest",
	}))
	return s.data.signedInAs(id)
}

// appsOwnUser is a user of the app whose id happens to start as a minted guest's does.
func (s *RouterSuite) appsOwnUser() *testClient {
	return s.data.signedInAs(guestPrefix + "app-" + s.utils.uuid())
}

// offeredTo is the tools a new session on the config offers the user once they say something.
func (s *ScheduledTasksSuite) offeredTo(user *testClient, configID string) []string {
	opened := s.openScheduling(user, configID, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "what can you do")
	s.await(watching, "responded")
	return s.model().toolsOffered()
}

func (s *ScheduledTasksSuite) TestAMintedGuestIsOfferedNoSchedulingTools() {
	config := s.agentWithScheduling(nil)

	s.NotContains(s.offeredTo(s.mintedGuest(), config), "schedule_task")
	moved := s.mintedGuest()
	s.importedUsersAgain(moved.userID)
	s.NotContains(s.offeredTo(moved, config), "schedule_task", "nor is one an import brought")
	s.NotContains(s.offeredTo(s.data.createGuest(), config), "schedule_task", "nor is a guest by role")
	s.Contains(s.offeredTo(s.data.createUser(), config), "schedule_task")
	s.Contains(s.offeredTo(s.appsOwnUser(), config), "schedule_task", "an app's own user may be called guest-")
}

func (s *ScheduledTasksSuite) TestABackendActingForAMintedGuestIsOfferedTheSchedulingTools() {
	config, guest := s.agentWithScheduling(nil), s.mintedGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{ConfigId: &config})
	watching := s.watch(guest, opened.Id)

	s.say(guest, opened.Id, "what can you do")
	s.await(watching, "responded")

	s.Contains(s.model().toolsOffered(), "schedule_task")
}

func (s *ScheduledTasksSuite) TestAForkAMintedGuestMakesOffersNoSchedulingTools() {
	config, guest := s.agentWithScheduling(nil), s.mintedGuest()
	opened := s.openScheduling(guest, config, nil)
	var forked Session
	s.Require().Equal(http.StatusCreated, guest.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{}, &forked))
	watching := s.watch(guest, forked.Id)

	s.say(guest, forked.Id, "what can you do")
	s.await(watching, "responded")

	s.NotContains(s.model().toolsOffered(), "schedule_task")
}

func (s *ScheduledTasksSuite) TestWhileAGuestsRowCannotBeReadTheirSessionsAreAnsweredA500() {
	config, guest, own, other := s.agentWithScheduling(nil), s.mintedGuest(), s.appsOwnUser(), s.data.createUser()
	s.failQueries("(minted OR")

	for _, unread := range []*testClient{guest, own} {
		status, body := unread.call(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &config})
		s.Equal(http.StatusInternalServerError, status)
		s.Contains(string(body), "something went wrong")
	}
	s.Empty(s.serverClient.actingFor(guest).querySessions(SessionQuery{}).Items, "none was opened")
	s.Contains(s.offeredTo(other, config), "schedule_task", "no other id is looked up")

	s.failing.value.Store(nil)
	s.Contains(s.offeredTo(own, config), "schedule_task", "the failure is not kept")
	s.NotContains(s.offeredTo(guest, config), "schedule_task")
}

func (s *ScheduledTasksSuite) TestAMintedGuestsSessionDoesNotRunInTheirStoredTimezone() {
	config := s.agentWithScheduling(nil)
	zone := func(user *testClient, kind string) string {
		s.Require().NoError(s.store.Users.SetTimezone(context.Background(), s.customerID(), user.userID, kind, "Asia/Tokyo"))
		opened := s.openScheduling(user, config, nil)
		owner := session.Owner{CustomerID: s.customerID(), UserID: user.userID, Kind: auth.KindAuthenticated}
		live, running := s.router.sessions.Get(opened.Id, owner)
		s.Require().True(running)
		return live.Spec().Timezone
	}

	s.Equal("Asia/Tokyo", zone(s.data.createUser(), "authenticated"))
	s.Empty(zone(s.mintedGuest(), "guest"))
}

// guestsTask is a task of the guest's, scheduled before minted guests stopped being offered the
// tools, with no session yet.
func (s *ScheduledTasksSuite) guestsTask(guest *testClient, configID string) store.ScheduledTask {
	return s.taskInto(guest, "authenticated", configID, "")
}

// taskInto is a task of user's, stored with the caller kind, whose runs continue the session id.
func (s *ScheduledTasksSuite) taskInto(user *testClient, kind, configID, id string) store.ScheduledTask {
	next := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), UserID: user.userID, CallerKind: kind, APIKey: s.app.key, SessionID: id,
		ConfigID: configID, Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: next, Timezone: "UTC", RRule: "FREQ=DAILY", NextRunAt: &next,
		State: store.ScheduledTaskActive, Channels: []string{store.ScheduledTaskDeliveredConversation}, CreatedBy: "agent",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	return task
}

func (s *ScheduledTasksSuite) TestAMintedGuestsTaskStillRunsInSessionsThatOfferThemNoSchedulingTools() {
	config, guest := s.agentWithScheduling(nil), s.mintedGuest()
	task := s.guestsTask(guest, config)
	s.runWorker()

	s.makeDue(task)
	s.delivered(task)

	s.awaitHeard("Remind them to stretch.", "the task never ran")
	s.NotContains(s.model().toolsOffered(), "schedule_task", "in the session its first run opened")

	stored := s.taskReloaded(task)
	owner := session.Owner{CustomerID: s.customerID(), UserID: guest.userID, Kind: auth.KindAuthenticated}
	_, err := s.router.sessions.Close(stored.SessionID, owner)
	s.Require().NoError(err)
	s.makeDue(s.taskReloaded(task))
	s.Require().Eventually(func() bool {
		runs := s.runsOf(task)
		return len(runs) == 2 && runs[0].State == store.ScheduledTaskRunDelivered
	}, 30*time.Second, 100*time.Millisecond)
	s.awaitHeard("Remind them to stretch.", "the second run never ran")
	live, running := s.router.sessions.Get(stored.SessionID, owner)
	s.Require().True(running, "the second run carried the conversation on")
	s.True(live.Spec().Caller.Guest)
	s.Equal(!s.enforced(), live.Spec().Scheduling.Enabled, "the run's carry-on is checked as the guest's own would be")
	s.NotContains(s.model().toolsOffered(), "schedule_task", "in the session a later run carried on")
}

// The session a run opens for a minted guest's task goes without the config's scheduling in
// enforce, as the guest's own session does. Shadow keeps it, and a signed-in user's run keeps it.
func (s *ScheduledTasksSuite) TestARunOpensTheSessionOfAMintedGuestsTaskWithoutScheduling() {
	config := s.agentWithScheduling(nil)
	scheduling := func(user *testClient) bool {
		task := s.guestsTask(user, config)
		_, err := s.deliverNow(task, time.Now(), "")
		s.Require().NoError(err)
		stored := s.taskReloaded(task)
		owner := session.Owner{CustomerID: s.customerID(), UserID: user.userID, Kind: auth.KindAuthenticated}
		live, running := s.router.sessions.Get(stored.SessionID, owner)
		s.Require().True(running, "the run opened the task's session")
		return live.Spec().Scheduling.Enabled
	}

	s.Equal(!s.enforced(), scheduling(s.mintedGuest()))
	s.True(scheduling(s.data.createUser()))
}

// The check reads only the kind of caller that opened the session. A guest resumes a session that a run opened for it,
// and the check gives the same result whether the session ended in this process or loads from its row after a restart.
func (s *ScheduledTasksSuite) TestAGuestsCarryOnOfARunsSessionIsCheckedTheSameHereAndFromItsRow() {
	config, guest := s.agentWithScheduling(nil), s.mintedGuest()
	task := s.guestsTask(guest, config)
	s.runWorker()
	s.makeDue(task)
	s.delivered(task)
	s.awaitHeard("Remind them to stretch.", "the task never ran")
	id := s.taskReloaded(task).SessionID
	carriedOn := func() bool {
		s.Require().Equal(http.StatusOK, guest.do(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", ResumeSessionRequest{}, nil))
		return s.heldSession(id).Spec().Scheduling.Enabled
	}

	s.endHere(id)
	here := carriedOn()
	_, err := s.router.sessions.Close(id, session.Owner{CustomerID: s.customerID(), UserID: guest.userID, Kind: auth.KindAuthenticated})
	s.Require().NoError(err)
	fromRow := carriedOn()

	s.Equal(fromRow, here, "the same carry-on is checked differently here and from the row")
	s.False(here, "a guest's carry-on of a session opened for it is checked in full")
}

// unreadMinted makes whether the user is minted unreadable, and unknown to the router again.
func (s *ScheduledTasksSuite) unreadMinted(user *testClient) {
	client := s.live.Redis()
	key := "appcfg:minted-guest:" + s.customerID() + ":" + user.userID
	s.Require().NoError(client.Do(context.Background(), client.B().Del().Key(key).Build()).Error())
	s.failQueries("(minted OR")
	s.Require().Eventually(func() bool {
		_, err := s.store.Users.Minted(context.Background(), s.customerID(), user.userID)
		return err != nil
	}, settleFor, 10*time.Millisecond)
}

func (s *ScheduledTasksSuite) TestARunIsTriedAgainWhileItsUsersRowCannotBeRead() {
	s.retryAtOnce()
	own := s.appsOwnUser()
	task := s.guestsTask(own, s.agentWithScheduling(nil))
	s.failFirstQueries("(minted OR", 1)
	s.runWorker()

	s.makeDue(task)

	s.delivered(task)
	s.Len(s.runsOf(task), 1)
	s.Equal(int32(2), s.attempts.Load())
}

func (s *ScheduledTasksSuite) TestARunOpensNoSessionWhileItsUsersRowCannotBeRead() {
	guest := s.mintedGuest()
	task := s.guestsTask(guest, s.agentWithScheduling(nil))
	s.failQueries("(minted OR")

	_, err := s.deliverNow(task, time.Now(), "")

	s.Require().Error(err)
	var failure *scheduling.Failure
	var missed *scheduling.Missed
	s.False(errors.As(err, &failure) || errors.As(err, &missed), "%v", err)
	s.Empty(s.taskReloaded(task).SessionID)
	s.Empty(s.serverClient.actingFor(guest).querySessions(SessionQuery{}).Items)
}

func (s *ScheduledTasksSuite) TestACallIsNotPlacedWhileItsUsersRowCannotBeRead() {
	s.placingCalls()
	own := s.appsOwnUser()
	task := s.phoneTask(own, []string{"phone"}, time.Now())
	s.unreadMinted(own)

	run, err := s.deliverNow(task, time.Now(), "")

	s.False(s.failure(err).Final)
	s.Empty(s.sink.to(s.numberRungFor(task)), "nobody was rung")
	s.Empty(run.SessionID, "a later attempt may ring")

	s.failing.value.Store(nil)
	_, _, err = s.router.DeliverScheduledTask(context.Background(), store.ClaimedScheduledTask{Task: task, Run: run})
	// The suite's sessions have no telephony, so the call's session cannot open.
	s.True(s.failure(err).Final)
	s.Len(s.sink.to(s.numberRungFor(task)), 1, "the later attempt rang once")
}

func (s *ScheduledTasksSuite) TestACallAMintedGuestsTaskPlacesIsHeldWithThemAsAGuest() {
	s.placingCalls()
	placed := func(user *testClient) session.Spec {
		task := s.phoneTask(user, []string{"phone"}, time.Now())
		delivery := taskDelivery(task, s.utils.uuid(), "stretch", time.Now())
		found, live := s.router.sessions.Get(task.SessionID, delivery.owner())
		s.Require().True(live)
		spec, err := s.router.placeCall(context.Background(), delivery, found, s.utils.uuid())
		s.Require().NoError(err)
		return spec
	}
	for _, user := range []*testClient{s.mintedGuest(), s.data.createUser()} {
		caller := placed(user).Caller

		s.Equal(strings.HasPrefix(user.userID, "guest-"), caller.Guest)
		s.True(caller.ServerSide, "the router's, acting for its user")
		s.Equal(user.userID, caller.UserID)
	}
}

func (s *ScheduledTasksSuite) TestATasksUserIsAGuestByItsRowOrTheKindItWasMadeBy() {
	guest := func(user *testClient, kind auth.Kind) bool {
		caller, err := s.router.scheduledCaller(context.Background(), scheduledDelivery{
			CustomerID: s.customerID(), UserID: user.userID, CallerKind: string(kind),
		})
		s.Require().NoError(err)
		return caller.Guest
	}

	s.True(guest(s.mintedGuest(), auth.KindAuthenticated))
	s.True(guest(s.data.createUser(), auth.KindGuest))
	s.False(guest(s.data.createUser(), auth.KindAuthenticated))
	s.False(guest(s.mintedGuest(), auth.KindServer), "a task their backend made")
}

// A minted guest's own task is found and managed over REST. A minted guest has no task.read or task.manage, so in
// enforce each call is refused and the task stays as it was.
func (s *ScheduledTasksSuite) TestAMintedGuestManagesATaskTheyHaveOverRESTUnlessEnforced() {
	guest := s.mintedGuest()
	task := s.guestsTask(guest, s.agentWithScheduling(nil))
	path := "/v1/agents/scheduled-tasks/" + task.ID

	if !s.enforced() {
		var listed ScheduledTaskPage
		s.Require().Equal(http.StatusOK, guest.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &listed))
		s.Require().Len(listed.Items, 1)
		s.Equal(task.ID, listed.Items[0].Id)
		s.Equal(http.StatusOK, guest.do(http.MethodGet, path, nil, nil))
		s.Equal(http.StatusOK, guest.do(http.MethodPost, path+"/pause", nil, nil))
		s.Equal(http.StatusOK, guest.do(http.MethodPost, path+"/resume", nil, nil))
		s.Equal(http.StatusOK, guest.do(http.MethodPatch, path, map[string]any{"title": "Walk"}, nil))
		s.Equal(http.StatusNoContent, guest.do(http.MethodDelete, path, nil, nil))
		return
	}
	for _, call := range []struct {
		method, path string
		body         any
		needs        string
	}{
		{http.MethodGet, "/v1/agents/scheduled-tasks", nil, "task.read"},
		{http.MethodGet, path, nil, "task.read"},
		{http.MethodPost, path + "/pause", nil, "task.manage"},
		{http.MethodPost, path + "/resume", nil, "task.manage"},
		{http.MethodPatch, path, map[string]any{"title": "Walk"}, "task.manage"},
		{http.MethodDelete, path, nil, "task.manage"},
	} {
		status, failure := guest.failure(call.method, call.path, call.body)
		s.Equal(http.StatusForbidden, status, "%s %s", call.method, call.path)
		s.Contains(failure, `"`+call.needs+`"`, "%s %s", call.method, call.path)
	}
	stored := s.taskReloaded(task)
	s.Equal(store.ScheduledTaskActive, stored.State)
	s.Equal("Stretch", stored.Title)
}

// MintedGuestsSuite covers what a minted guest may reach, asked of two routers.
type MintedGuestsSuite struct {
	RouterSuite
	other *httptest.Server
}

func TestMintedGuestsSuite(t *testing.T) {
	runSuite(t, new(MintedGuestsSuite))
}

func (s *MintedGuestsSuite) SetupSuite() {
	s.shard, s.otherShard = "here", "there"
	s.RouterSuite.SetupSuite()
	s.other = s.otherNode()
}

func (s *MintedGuestsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// closedToGuests makes the suite's app one that takes no guests.
func (s *MintedGuestsSuite) closedToGuests() {
	no := false
	s.useApp(s.data.createAppAdmitting(store.AppSettings{AllowGuest: &no}))
}

func (s *MintedGuestsSuite) lists(as *testClient) int {
	return as.do(http.MethodPost, "/v1/agents/sessions/query", SessionQuery{}, nil)
}

func (s *MintedGuestsSuite) TestAMintedGuestOfAnAppThatAdmitsGuestsIsServed() {
	guest := s.mintedGuest()

	s.Equal(http.StatusOK, s.lists(guest))
	s.Equal(http.StatusOK, s.lists(guest.on(s.other)))
}

func (s *MintedGuestsSuite) TestAnAppThatTakesNoGuestsRefusesTheOnesTheRouterMinted() {
	s.closedToGuests()
	guest := s.recordedGuest()

	status, failure := guest.failure(http.MethodPost, "/v1/agents/sessions/query", SessionQuery{})
	s.Equal(http.StatusForbidden, status)
	s.Contains(failure, `this app does not accept requests from a caller of the kind "guest"`)
	s.Equal(http.StatusForbidden, s.lists(guest.on(s.other)))
	s.Equal(http.StatusForbidden, s.lists(s.data.createGuest()))
	_, status = guest.watch("/v1/agents/sessions/any/events")
	s.Equal(http.StatusForbidden, status)
}

func (s *MintedGuestsSuite) TestAnAppThatTakesNoGuestsServesEverybodyElse() {
	s.closedToGuests()
	guest := s.recordedGuest()

	s.Equal(http.StatusOK, s.lists(s.data.createUser()))
	s.Equal(http.StatusOK, s.lists(s.appsOwnUser()))
	s.Equal(http.StatusOK, s.lists(s.serverClient.actingFor(guest)))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest.userID, UserId: s.utils.uuid()}, nil))
}

func (s *MintedGuestsSuite) TestOneAppsGuestIsNotAnothersWhateverTheirSettings() {
	guest := s.recordedGuest()
	s.closedToGuests()

	s.Equal(http.StatusOK, s.lists(s.data.signedInAs(guest.userID)))
}

func (s *MintedGuestsSuite) TestAClaimedGuestsTokenIsStillAGuests() {
	guest := s.recordedGuest()
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest.userID, UserId: s.utils.uuid()}, nil))

	isGuest, err := s.router.guestUser(context.Background(), s.customerID(), guest.userID, auth.KindAuthenticated)
	s.Require().NoError(err)
	s.True(isGuest)
}

func (s *MintedGuestsSuite) TestWhileAGuestsRowCannotBeReadAnAppThatTakesNoGuestsAnswersTheIdA500() {
	s.closedToGuests()
	own, account := s.appsOwnUser(), s.data.createUser()
	s.failQueries("(minted OR")

	status, body := own.call(http.MethodPost, "/v1/agents/sessions/query", SessionQuery{})
	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), "something went wrong")
	s.NotContains(string(body), "a caller of the kind")
	s.Equal(http.StatusOK, s.lists(account))

	s.failing.value.Store(nil)
	s.Equal(http.StatusOK, s.lists(own), "the failure is not kept")
}

func (s *MintedGuestsSuite) TestWhileAGuestsRowCannotBeReadAnAppThatAdmitsGuestsAnswersThemA500() {
	guest := s.mintedGuest()
	s.failQueries("(minted OR")

	s.Equal(http.StatusInternalServerError, s.lists(guest))
	s.Equal(http.StatusInternalServerError, s.lists(s.behindProxy(guest.userID, auth.KindAuthenticated)))
	s.Equal(http.StatusOK, s.lists(s.behindProxy(guest.userID, auth.KindServer)))

	s.failing.value.Store(nil)
	s.Equal(http.StatusOK, s.lists(guest))
}

func (s *MintedGuestsSuite) TestAGuestWhoseRowWasReadIsServedWhileItCannotBeReadAgain() {
	guest := s.mintedGuest()
	s.Require().Equal(http.StatusOK, s.lists(guest))
	s.failQueries("(minted OR")

	s.Equal(http.StatusOK, s.lists(guest))
}

func (s *MintedGuestsSuite) TestWhileSettingsCannotBeReadAnAppTakesGuestsAsItsKeySays() {
	guest := s.recordedGuest()
	s.Require().Equal(http.StatusOK, s.lists(s.data.createUser()))
	s.failQueries(`"ap"."settings"`)
	s.Equal(http.StatusOK, s.lists(guest))

	s.failing.value.Store(nil)
	s.closedToGuests()
	guest = s.recordedGuest()
	s.Require().Equal(http.StatusOK, s.lists(s.data.createUser()))
	s.failQueries(`"ap"."settings"`)
	s.Equal(http.StatusForbidden, s.lists(guest))
}

func (s *MintedGuestsSuite) TestBehindAProxyAMintedGuestIsAnsweredA500WhileSettingsCannotBeRead() {
	s.closedToGuests()
	minted, own := s.recordedGuest().userID, guestPrefix+"app-"+s.utils.uuid()
	guest, other, backend := s.behindProxy(minted, auth.KindAuthenticated), s.behindProxy(own, auth.KindAuthenticated), s.behindProxy(minted, auth.KindServer)
	s.failQueries(`"ap"."settings"`)

	status, body := guest.call(http.MethodPost, "/v1/agents/sessions/query", SessionQuery{})
	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), "something went wrong")
	s.NotContains(string(body), "a caller of the kind", "one answer")
	s.Equal(http.StatusOK, s.lists(other))
	s.Equal(http.StatusOK, s.lists(backend))

	s.failing.value.Store(nil)
	s.Equal(http.StatusForbidden, s.lists(guest), "the failure is not kept")
}

// admitGuests turns guests back on for the suite's app, and ends the minute-long copies of what
// it takes, which Redis does itself in production.
func (s *MintedGuestsSuite) admitGuests() {
	ctx := context.Background()
	_, err := s.store.GlobalDB().ExecContext(ctx, "UPDATE apps SET settings = '{}' WHERE id = ?", s.customerID())
	s.Require().NoError(err)
	client := s.live.Redis()
	for _, key := range []string{"appcfg:key:" + s.app.key, "appcfg:app-guests:" + s.customerID()} {
		left, err := client.Do(ctx, client.B().Pttl().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.LessOrEqual(left, int64(60_000), key)
		s.Require().NoError(client.Do(ctx, client.B().Del().Key(key).Build()).Error())
	}
}

func (s *MintedGuestsSuite) TestAnAppThatTurnsGuestsBackOnServesANewOneWithinTheMinute() {
	s.closedToGuests()
	_, err := s.configs.Apps.GetSettings(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Require().Equal(http.StatusForbidden, s.lists(s.recordedGuest()))

	s.admitGuests()

	s.Eventually(func() bool { return s.lists(s.mintedGuest()) == http.StatusOK }, settleFor, 20*time.Millisecond)
}

func (s *MintedGuestsSuite) TestAnAppThatTurnsGuestsBackOnServesANewOneWithinTheMinuteBehindAProxy() {
	s.closedToGuests()
	_, err := s.configs.Apps.GetSettings(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Require().Equal(http.StatusForbidden, s.lists(s.behindProxy(s.recordedGuest().userID, auth.KindAuthenticated)))

	s.admitGuests()

	next := s.behindProxy(s.mintedGuest().userID, auth.KindAuthenticated)
	s.Eventually(func() bool { return s.lists(next) == http.StatusOK }, settleFor, 20*time.Millisecond)
}

func (s *MintedGuestsSuite) TestARefusedGuestOpensNoSession() {
	s.closedToGuests()

	s.Equal(http.StatusForbidden, s.recordedGuest().do(http.MethodPost, "/v1/agents/sessions", textSession(nil), nil))

	s.Empty(s.serverClient.querySessions(SessionQuery{}).Items)
}

func (s *MintedGuestsSuite) TestAnAppThatTakesNoGuestsServesAnAnonymousCaller() {
	s.closedToGuests()

	s.Equal(http.StatusOK, s.lists(s.data.createAnonymous()))
}

func (s *MintedGuestsSuite) TestWhileNoRowCanBeReadABackendMintsAndClaimsGuests() {
	guest := s.recordedGuest()
	s.failQueries("(minted OR")

	s.mintedGuest()
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest.userID, UserId: s.utils.uuid()}, nil))
}

// The key says which levels its app takes sooner than the cached settings do.
func (s *MintedGuestsSuite) TestAGuestByRoleIsAdmittedAsTheirKeySays() {
	s.closedToGuests()
	settings, err := s.configs.Apps.GetSettings(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Require().False(settings.GuestAllowed())
	_, err = s.store.GlobalDB().ExecContext(context.Background(), "UPDATE apps SET settings = '{}' WHERE id = ?", s.customerID())
	s.Require().NoError(err)

	s.Equal(http.StatusOK, s.lists(s.data.createGuest()))
}

// behindProxy is a client of a second router, one behind a proxy, as the user.
func (s *MintedGuestsSuite) behindProxy(userID string, kind auth.Kind) *testClient {
	router, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(o *Options) {
		keys, err := auth.ParseKeySet(suiteProxyKeyID + ":" + suiteProxySigningKey)
		s.Require().NoError(err)
		proxyAuth, err := auth.New(auth.Options{Mode: auth.Proxy, SigningKeys: keys})
		s.Require().NoError(err)
		o.Auth, o.AuthMode = proxyAuth, auth.Proxy
	})
	token := s.proxiedToken(auth.TokenClaims{Kind: kind, UserID: userID})
	return (&testClient{
		suite:  &s.RouterSuite,
		header: http.Header{"Authorization": {"Bearer " + token}},
		userID: userID,
	}).on(router)
}

func (s *MintedGuestsSuite) TestAnAppThatTakesNoGuestsRefusesTheOnesTheRouterMintedBehindAProxy() {
	s.closedToGuests()
	guest := s.recordedGuest().userID

	s.Equal(http.StatusForbidden, s.lists(s.behindProxy(guest, auth.KindAuthenticated)))
	s.Equal(http.StatusOK, s.lists(s.behindProxy(guest, auth.KindServer)))
	s.Equal(http.StatusOK, s.lists(s.behindProxy(s.utils.uuid(), auth.KindAuthenticated)))
	s.Equal(http.StatusOK, s.lists(s.behindProxy(guestPrefix+"app-"+s.utils.uuid(), auth.KindAuthenticated)))
}

func (s *MintedGuestsSuite) TestAMintedGuestIsServedBehindAProxyByAnAppThatAdmitsGuests() {
	s.Equal(http.StatusOK, s.lists(s.behindProxy(s.recordedGuest().userID, auth.KindAuthenticated)))
}

func (s *MintedGuestsSuite) TestAMintedGuestsSessionsAreKeptAsAnAuthenticatedUsers() {
	guest := s.mintedGuest()
	opened := guest.createSession(textSession(nil))
	sameIDByRole := s.signedIn(auth.KindGuest, guest.userID, user)

	s.Equal(opened.Id, guest.getSession(opened.Id).Id)
	s.Equal(http.StatusNotFound, sameIDByRole.do(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil, nil))
	live, running := s.sessionsHere().Get(opened.Id, session.Owner{CustomerID: s.customerID(), UserID: guest.userID, Kind: auth.KindAuthenticated})
	s.Require().True(running)
	s.Equal("authenticated", string(live.Spec().CallerKind))
	s.True(live.Spec().Caller.Guest)
	s.Equal("user", string(live.Spec().Attribution.CallerKind), "and its usage as a user's")
	guest.stopSession(opened.Id)
}

// A minted guest an import brought is a guest in the app's own Stream app and in a shared one, and
// an account the import brought with the same word is not.
func (s *MintedGuestsSuite) TestAMintedGuestAnImportBroughtIsAGuestInEitherKindOfApp() {
	for name, own := range map[string]bool{"own app": true, "shared app": false} {
		s.Run(name, func() {
			s.useApp(s.data.createAppAdmitting(store.AppSettings{}))
			if own {
				id := streamAppID()
				s.useApp(s.numberedApp(id))
				s.giveApp(s.customerID(), id, "key-"+s.customerID())
			}
			guest, account := s.mintedGuest(), s.mintedGuest()
			s.importedUsersAgain(guest.userID)
			s.Require().Equal(http.StatusOK, s.lists(guest.on(s.other)))
			s.importedAsAnAccount(account.userID)
			guestIs := func(user *testClient) bool {
				opened := user.createSession(textSession(nil))
				defer user.stopSession(opened.Id)
				live, running := s.sessionsHere().Get(opened.Id, session.Owner{CustomerID: s.customerID(), UserID: user.userID, Kind: auth.KindAuthenticated})
				s.Require().True(running)
				return live.Spec().Caller.Guest
			}
			s.True(guestIs(guest))
			s.False(guestIs(account))

			_, err := s.store.GlobalDB().ExecContext(context.Background(), `UPDATE apps SET settings = '{"allow_guest": false}' WHERE id = ?`, s.customerID())
			s.Require().NoError(err)
			s.Equal(http.StatusForbidden, s.lists(s.behindProxy(guest.userID, auth.KindAuthenticated)))
			s.Equal(http.StatusOK, s.lists(s.behindProxy(account.userID, auth.KindAuthenticated)))
		})
	}
}

func (s *MintedGuestsSuite) TestAnAppThatTakesNoGuestsRefusesTheOnesAnImportBrought() {
	s.closedToGuests()
	guest := s.recordedGuest()
	s.Require().Equal(http.StatusForbidden, s.lists(guest.on(s.other)))

	s.importedUsersAgain(guest.userID)
	s.Equal(http.StatusForbidden, s.lists(guest))
	s.Equal(http.StatusForbidden, s.lists(guest.on(s.other)))

	s.importedAsAnAccount(guest.userID)
	s.Equal(http.StatusOK, s.lists(guest))
	s.Eventually(func() bool { return s.lists(guest.on(s.other)) == http.StatusOK }, settleFor, 10*time.Millisecond)
}

// importedAsAnAccount imports the user's own row as an account's that says it was minted.
func (s *MintedGuestsSuite) importedAsAnAccount(id string) {
	row := strings.Replace(s.exportedUsers(id), `"kind":"guest"`, `"kind":"authenticated"`, 1)
	s.Require().Contains(row, `"kind":"authenticated"`)
	status, body := s.serverClient.call(http.MethodPost, "/v1/data/import?full=true", row)
	s.Require().Equal(http.StatusOK, status, "%s", body)
}

func (s *MintedGuestsSuite) sessionsHere() *session.Manager { return s.router.sessions }

// ShadowRouterOpenedConnectorsSuite reruns the minted guest tests of RouterOpenedConnectorsSuite with
// ROUTER_PERMISSIONS_MODE=shadow. Enforce answers those with a 403 first.
type ShadowRouterOpenedConnectorsSuite struct{ RouterOpenedConnectorsSuite }

func TestShadowRouterOpenedConnectorsSuite(t *testing.T) {
	shadow := new(ShadowRouterOpenedConnectorsSuite)
	shadow.permissionsMode = config.PermissionsShadow
	runSuite(t, shadow)
}

func (s *ShadowRouterOpenedConnectorsSuite) BeforeTest(suiteName, testName string) {
	runsOnly(s.T(), testName, "TestAMintedGuestUsesNoConnectionOfTheirOwn", "TestAMintedGuestAnImportBroughtUsesNoConnectionOfTheirOwn")
	s.RouterOpenedConnectorsSuite.BeforeTest(suiteName, testName)
}

// The connector tests run beside the ones of sessions the router opens, whose suite holds the fake.
func (s *RouterOpenedConnectorsSuite) TestAMintedGuestUsesNoConnectionOfTheirOwn() {
	s.usesNoConnectionOfTheirOwn(s.mintedGuest())
}

func (s *RouterOpenedConnectorsSuite) TestAMintedGuestAnImportBroughtUsesNoConnectionOfTheirOwn() {
	guest := s.mintedGuest()
	s.importedUsersAgain(guest.userID)

	s.usesNoConnectionOfTheirOwn(guest)
}

// usesNoConnectionOfTheirOwn checks that a minted guest's session uses no connection of its own. In shadow the guest
// gets caller_unverified for an optional connection and a 400 for a required one. In enforce the guest's session opens
// without the config's bindings, optional or required.
func (s *RouterOpenedConnectorsSuite) usesNoConnectionOfTheirOwn(guest *testClient) {
	connector := s.connector()
	grant := s.grant(s.userConnection(connector, guest.userID))
	owner := s.data.createUser()
	s.userConnection(connector, owner.userID)
	config := func(required bool) string {
		bound := binding(connector, grant)
		bound[0]["required"] = required
		var created AgentConfig
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "bound-" + s.utils.uuid(), "mode": "text", "llm": "logging-in/login-model", "connectors": bound,
		}, &created))
		return created.Id
	}
	optional, required := config(false), config(true)

	if s.enforced() {
		// A minted guest has the guest permissions, which lack session.connectors. Its session of a config with connector
		// bindings, required or not, opens without those bindings.
		for _, configID := range []string{optional, required} {
			opened := guest.createSession(CreateSessionRequest{ConfigId: &configID})
			s.Empty(s.heldSession(opened.Id).Spec().ConnectorBindings)
			guest.stopSession(opened.Id)
		}
	} else {
		opened := guest.createSession(CreateSessionRequest{ConfigId: &optional})
		s.Equal("caller_unverified", s.await(guest.opens("/v1/agents/sessions/"+opened.Id+"/events"), "connector_unavailable")["reason"])
		status, failure := guest.failure(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &required})
		s.Equal(http.StatusBadRequest, status)
		s.Equal(deviceSetupRefusal, failure)
	}

	owner.createSession(CreateSessionRequest{ConfigId: &required})
	s.serverClient.actingFor(guest).createSession(CreateSessionRequest{ConfigId: &required})
}

func (s *RouterOpenedConnectorsSuite) TestWhileAUsersRowCannotBeReadARequiredConnectorIsNotTheReason() {
	connector := s.connector()
	own := s.appsOwnUser()
	bound := binding(connector, s.grant(s.userConnection(connector, own.userID)))
	bound[0]["required"] = true
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "bound-" + s.utils.uuid(), "mode": "text", "llm": "logging-in/login-model", "connectors": bound,
	}, &config))
	s.failQueries("(minted OR")

	status, body := own.call(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &config.Id})
	s.Equal(http.StatusInternalServerError, status)
	s.NotContains(string(body), "caller_unverified")

	s.failing.value.Store(nil)
	own.createSession(CreateSessionRequest{ConfigId: &config.Id})
}
