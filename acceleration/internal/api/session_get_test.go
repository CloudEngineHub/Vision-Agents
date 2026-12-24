//go:build integration

package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SessionGetSuite covers reading one session back, running or ended, held by this process or
// read from its row.
type SessionGetSuite struct {
	RouterSuite
}

func TestSessionGetSuite(t *testing.T) {
	runSuite(t, new(SessionGetSuite))
}

// unwatchedGrace is how long a conversation of the suite outlives its last watcher.
const unwatchedGrace = 100 * time.Millisecond

func (s *SessionGetSuite) SetupSuite() {
	s.deploymentKnown = true
	s.detachedGrace = unwatchedGrace
	s.RouterSuite.SetupSuite()
}

func (s *SessionGetSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// A user's conversation that nobody watches ends after its grace and stays held by the process
// that ran it. The app's backend lists it, and reads it as it reads one only its row keeps.
func (s *SessionGetSuite) TestTheBackendReadsAUsersConversationThatEndedUnwatched() {
	alice := s.data.createUser()
	opened := s.endedUnwatched(alice)

	listed := s.serverClient.querySessions(SessionQuery{Filter: sessionFilter(map[string]any{"user_id": alice.userID})})

	s.Require().True(slices.ContainsFunc(listed.Items, func(item Session) bool { return item.Id == opened.Id }))
	read := s.serverClient.getSession(opened.Id)
	s.Equal(Ended, read.State)
	s.Equal(value(opened.ConversationId), value(read.ConversationId))
}

// The user reads their own conversation that ended unwatched, and another user is told there
// is no such session.
func (s *SessionGetSuite) TestOnlyItsUserReadsAConversationThatEndedUnwatched() {
	alice := s.data.createUser()
	opened := s.endedUnwatched(alice)

	s.Equal(Ended, alice.getSession(opened.Id).State)
	s.assertDoesNotReach(s.data.createUser(), opened.Id)
}

// A backend that reads or resumes a guest's ended conversation, still held here, after the guest
// was claimed is told it is the account's, as its row and the list say.
func (s *SessionGetSuite) TestAClaimedGuestsHeldSessionIsReadAndResumedAsTheAccounts() {
	guestID, account := guestPrefix+s.utils.uuid(), s.data.createUser()
	s.Require().NoError(s.store.Users.InsertGuest(context.Background(), &store.User{
		ID: guestID, CustomerID: s.customerID(), Name: "Guest",
	}))
	opened := s.endedUnwatched(s.signedIn(auth.KindGuest, guestID, guest))
	s.Require().Eventually(func() bool {
		return slices.Contains(ids(s.serverClient.querySessions(SessionQuery{}).Items), opened.Id)
	}, settleFor, 20*time.Millisecond, "the conversation was never written down")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guestID, UserId: account.userID}, nil))

	read := s.serverClient.getSession(opened.Id)
	s.Equal(account.userID, value(read.OwnerUserId), "read")
	s.Equal(opened.UserId, read.UserId, "read")
	var resumed Session
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", map[string]any{}, &resumed))
	s.Equal(account.userID, value(resumed.OwnerUserId), "resumed")
	s.Equal(opened.UserId, resumed.UserId, "resumed")
}

// endedUnwatched is a text conversation of caller's that was watched, let go and ended by its
// grace, and that this process still holds.
func (s *SessionGetSuite) endedUnwatched(caller *testClient) Session {
	opened := caller.createSession(textSession(nil))
	s.Require().NotNil(opened.ConversationId)
	watching := caller.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().NoError(watching.Close())
	held, ok := s.manager.Get(opened.Id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "the process holds the conversation it ran")
	s.Require().Eventually(func() bool { return held.State() == session.Ended }, settleFor, 10*time.Millisecond,
		"nobody watches the conversation, so its grace ends it")
	_, ok = s.manager.Get(opened.Id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "the process still holds the conversation that ended")
	return opened
}
