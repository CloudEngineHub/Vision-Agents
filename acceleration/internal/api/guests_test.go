//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// GuestsSuite covers minting a guest so somebody can talk to an agent before they sign up,
// and moving their conversations onto the account they turn out to be.
//
// Minting the token itself reaches Stream, which this deployment has no real keys for, so
// what is asserted about minting is everything the router decides before it calls out.
type GuestsSuite struct {
	RouterSuite
}

func TestGuestsSuite(t *testing.T) {
	runSuite(t, new(GuestsSuite))
}

func (s *GuestsSuite) SetupTest() {
	s.useApp(s.data.createApp())
	// The moves earlier tests' claims queued are run out, so a test's sweep runs its own.
	for range 20 {
		if ran, err := s.manager.MoveGuestMemories(context.Background()); err != nil || ran == 0 {
			s.Require().NoError(err)
			break
		}
	}
}

func (s *GuestsSuite) TestAnAppThatDoesNotAdmitGuestsRefusesToMintOne() {
	no := false
	s.useApp(s.data.createAppAdmitting(store.AppSettings{AllowGuest: &no}))

	status, _ := s.data.createAnonymous().call(http.MethodPost, "/v1/agents/guests", nil)

	s.Equal(http.StatusForbidden, status)
}

func (s *GuestsSuite) TestUnauthenticatedOrBadTokenGuestRequestsNeverBypassAuth() {
	// 1. No credentials at all + body naming app_id -> 401 (never mints for named app).
	status, _ := s.unauthenticatedClient.call(http.MethodPost, "/v1/agents/guests",
		map[string]any{"app_id": s.customerID(), "organization_id": "org-spoof"})
	s.Equal(http.StatusUnauthorized, status)

	// 2. Bad Bearer token + valid api_key -> 401 (never downgrades to anonymous).
	badToken := &testClient{
		suite:  &s.RouterSuite,
		apiKey: s.app.key,
		header: http.Header{"Authorization": {"Bearer not-a-valid-jwt"}},
	}
	status, _ = badToken.call(http.MethodPost, "/v1/agents/guests",
		map[string]any{"app_id": s.customerID()})
	s.Equal(http.StatusUnauthorized, status)

	// 3. App that refuses anonymous callers + key-only request -> 403.
	no := false
	s.useApp(s.data.createAppAdmitting(store.AppSettings{AllowAnonymous: &no}))
	keyOnly := s.serverClient.without("Authorization")
	status, _ = keyOnly.call(http.MethodPost, "/v1/agents/guests", nil)
	s.Equal(http.StatusForbidden, status)
}

func (s *GuestsSuite) TestAClaimOnARouterWithNoDatabaseIsNotConfigured() {
	node, _, _ := s.otherNodeServingFrom(nil, nil, s.sealer, slog.New(slog.DiscardHandler))

	status, body := s.serverClient.on(node).call(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: s.data.createGuest().userID, UserId: s.utils.uuid()})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"code":"not_configured"`)
}

func (s *GuestsSuite) TestAnIdThatIsNotAGuestOfThisAppIsRefusedToTheBackend() {
	// The backend naming an id could otherwise be handed a token for a real user, and
	// whether a name belongs to one is not something this can tell apart.
	id := s.utils.uuid()
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{Id: pointerTo(id)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q does not exist in this app", id))
}

func (s *GuestsSuite) TestAnAnonymousCallerNamingAnIdThatIsNotAGuestIsMintedANewGuest() {
	// Refusing would tell whoever is guessing which ids are guests and which are accounts.
	named := s.utils.uuid()

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(named)})

	s.NotEqual(named, minted.Id)
	s.Contains(minted.Id, guestPrefix)
}

func (s *GuestsSuite) TestAGuestOnlySeenInTheAppsOwnTokenIsNotMintedAgainForTheBackend() {
	// The app signs its guest tokens itself, for any id it likes, so a guest seen in one is
	// no sign the id is nobody else's.
	seen := s.guestSeenInAToken()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{Id: pointerTo(seen)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q does not exist in this app", seen))
}

func (s *GuestsSuite) TestAnAnonymousCallerNamingAGuestOnlySeenInTheAppsOwnTokenIsMintedANewGuest() {
	seen := s.guestSeenInAToken()

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(seen)})

	s.NotEqual(seen, minted.Id)
}

func (s *GuestsSuite) TestAGuestWhoHasSignedUpIsNotMintedAgainForTheBackend() {
	guest := s.recordGuest()
	s.claim(guest, s.utils.uuid())

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{Id: pointerTo(guest)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q is claimed", guest))
}

func (s *GuestsSuite) TestAGuestWhoHasSignedUpIsNotMintedAgainForTheirOwnToken() {
	guest := s.recordGuest()
	s.claim(guest, s.utils.uuid())

	status, failure := s.data.signedInAs(guest).failure(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{Id: pointerTo(guest)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q is claimed", guest))
}

func (s *GuestsSuite) TestAnAnonymousCallerNamingAGuestWhoHasSignedUpIsMintedANewGuest() {
	guest := s.recordGuest()
	s.claim(guest, s.utils.uuid())

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(guest)})

	s.NotEqual(guest, minted.Id)
}

func (s *GuestsSuite) TestAFirstGuestIsHandedARefreshSecret() {
	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{})

	s.Require().NotNil(minted.RefreshSecret)
	s.NotEmpty(*minted.RefreshSecret)
	s.Equal(store.GuestSecretHash(*minted.RefreshSecret), s.storedGuest(minted.Id).RefreshSecretHash,
		"only the hash is kept, and it is the hash of what was handed out")
}

func (s *GuestsSuite) TestAnAnonymousCallerNamingAnExistingGuestCannotTakeThemOver() {
	// The takeover: a guest id is the author of their messages, so anybody who shared a
	// channel with them knows it. Naming it is no proof of being them.
	victim := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Name: pointerTo("Alice"), Custom: &map[string]any{"plan": "pro"},
	})
	before := s.storedGuest(victim.Id)

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Id: pointerTo(victim.Id), Name: pointerTo("Mallory"), Custom: &map[string]any{"plan": "free"},
	})

	s.NotEqual(victim.Id, minted.Id, "the caller is somebody new")
	s.Equal("Mallory", value(minted.Name), "and is called what it asked to be")
	after := s.storedGuest(victim.Id)
	s.Equal("Alice", after.Name)
	s.Equal(map[string]any{"plan": "pro"}, after.Custom)
	s.Equal(before.RefreshSecretHash, after.RefreshSecretHash, "the guest's secret still works")
	s.assertStreamProfile(victim.Id, "Alice", map[string]any{"plan": "pro"})
}

func (s *GuestsSuite) TestAnAnonymousCallerNamingTheGuestInTheUserHeaderIsStillMintedANewGuest() {
	// A header is something a caller writes about itself, so going by the guest's id there
	// makes it anonymous all the same.
	victim := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})

	minted := s.mint(s.data.claiming(victim.Id), GuestUserRequest{Id: pointerTo(victim.Id)})

	s.NotEqual(victim.Id, minted.Id)
	s.Equal("Alice", s.storedGuest(victim.Id).Name)
	s.assertStreamProfile(victim.Id, "Alice", nil)
}

func (s *GuestsSuite) TestAnotherSignedInUserNamingAGuestIsMintedANewGuest() {
	victim := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	before := s.storedGuest(victim.Id)

	minted := s.mint(s.data.createUser(), GuestUserRequest{Id: pointerTo(victim.Id), Name: pointerTo("Mallory")})

	s.NotEqual(victim.Id, minted.Id)
	after := s.storedGuest(victim.Id)
	s.Equal("Alice", after.Name)
	s.Equal(before.RefreshSecretHash, after.RefreshSecretHash)
	s.assertStreamProfile(victim.Id, "Alice", nil)
}

func (s *GuestsSuite) TestAGuestsOwnTokenRefreshesThemWithoutASecretAndWithoutTouchingTheirProfile() {
	// The token the router mints carries no role, so it arrives as a signed-in user's.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Name: pointerTo("Alice"), Custom: &map[string]any{"plan": "pro"},
	})
	writes := s.profileWrites()

	again := s.mint(s.data.signedInAs(first.Id), GuestUserRequest{
		Id: pointerTo(first.Id), Name: pointerTo("Mallory"), Custom: &map[string]any{"plan": "free"},
	})

	s.Equal(first.Id, again.Id)
	s.NotEmpty(again.Token)
	s.Equal("Alice", value(again.Name), "a guest's own token is no profile editor")
	s.Require().NotNil(again.Custom)
	s.Equal(map[string]any{"plan": "pro"}, *again.Custom)
	s.Nil(again.RefreshSecret, "the guest already holds a secret, which keeps working")
	s.Equal(store.GuestSecretHash(*first.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
	s.Equal(writes, s.profileWrites(), "Stream is not asked to change who they are")
	s.assertStreamProfile(first.Id, "Alice", map[string]any{"plan": "pro"})
}

func (s *GuestsSuite) TestAGuestWithNoSecretIsGivenOneByTheirOwnToken() {
	// A guest minted before secrets existed holds none, and gets one the next time they refresh.
	guest := s.recordGuest()

	again := s.mint(s.data.signedInAs(guest), GuestUserRequest{Id: pointerTo(guest)})

	s.Equal(guest, again.Id)
	s.Require().NotNil(again.RefreshSecret)
	s.Equal(store.GuestSecretHash(*again.RefreshSecret), s.storedGuest(guest).RefreshSecretHash)
}

func (s *GuestsSuite) TestAnAccountNamingItsOwnIdIsNotMadeAGuest() {
	account := s.data.createUser()
	writes := s.profileWrites()

	status, failure := account.failure(http.MethodPost, "/v1/agents/guests",
		GuestUserRequest{Id: pointerTo(account.userID)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q does not exist in this app", account.userID))
	s.Equal(writes, s.profileWrites(), "Stream is not told the account is a guest")
}

func (s *GuestsSuite) TestOneGuestsSecretDoesNotBringBackAnother() {
	alice := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	bob := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Bob")})

	answered := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(bob.Id), RefreshSecret: alice.RefreshSecret})

	s.NotEqual(bob.Id, answered.Id)
	s.NotEqual(alice.Id, answered.Id)
	s.Equal(store.GuestSecretHash(*bob.RefreshSecret), s.storedGuest(bob.Id).RefreshSecretHash)
	s.Equal(store.GuestSecretHash(*alice.RefreshSecret), s.storedGuest(alice.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestTwoRequestsRedeemingOneSecretBringTheGuestBackOnce() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})
	request := GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret}

	answers := make(chan GuestUser, 2)
	for range 2 {
		go func() {
			var minted GuestUser
			s.data.createAnonymous().do(http.MethodPost, "/v1/agents/guests", request, &minted)
			answers <- minted
		}()
	}
	same := 0
	var winner GuestUser
	for range 2 {
		if answer := <-answers; answer.Id == first.Id {
			same++
			winner = answer
		}
	}

	s.Equal(1, same, "a secret is spent once")
	s.Require().NotNil(winner.RefreshSecret)
	s.Equal(store.GuestSecretHash(*winner.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash,
		"the request that lost the race is no sign the secret leaked")
}

func (s *GuestsSuite) TestAnExpiredRefreshSecretMintsANewGuest() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	s.ageGuestSecret(first.Id, store.GuestSecretTTL+time.Second)

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.NotEqual(first.Id, minted.Id)
	s.Equal(store.GuestSecretHash(*first.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestASpentRefreshSecretPresentedAgainClearsTheGuestsSecrets() {
	// Whoever redeemed it first may be the thief, so neither secret brings the guest back.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	again := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})
	s.Require().Equal(first.Id, again.Id)
	s.ageGuestSecret(first.Id, store.GuestSecretReplayGrace+time.Second)

	replayed := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.NotEqual(first.Id, replayed.Id, "answered as any refused secret")
	s.Nil(s.storedGuest(first.Id).RefreshSecretHash)
	latest := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: again.RefreshSecret})
	s.NotEqual(first.Id, latest.Id, "the secret the rotation handed out no longer works either")
	back := s.mint(s.serverClient, GuestUserRequest{Id: pointerTo(first.Id)})
	s.Equal(first.Id, back.Id, "the app's backend can still bring them back")
	s.Require().NotNil(back.RefreshSecret)
	s.Equal(first.Id, s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: back.RefreshSecret}).Id)
}

func (s *GuestsSuite) TestAfterAReplayTheTokenTheLeakedSecretWasRedeemedForGetsNoNewSecret() {
	// The thief redeemed the victim's secret first, then the victim came back with it. The
	// thief's token must not re-arm the guest with a secret of its own.
	victims := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	thiefs := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(victims.Id), RefreshSecret: victims.RefreshSecret})
	s.Require().Equal(victims.Id, thiefs.Id)
	s.ageGuestSecret(victims.Id, store.GuestSecretReplayGrace+time.Second)
	s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(victims.Id), RefreshSecret: victims.RefreshSecret})

	refreshed := s.mint(s.asGuest(victims.Id), GuestUserRequest{Id: pointerTo(victims.Id)})

	s.Equal(victims.Id, refreshed.Id, "the token itself still works until it expires")
	s.Nil(refreshed.RefreshSecret)
	s.Nil(s.storedGuest(victims.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestASecretSpentRotationsAgoIsSeenAsLeaked() {
	// The thief rotated twice before the victim came back with the secret the thief stole.
	victims := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	thiefs := victims
	for range 2 {
		thiefs = s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(victims.Id), RefreshSecret: thiefs.RefreshSecret})
		s.Require().Equal(victims.Id, thiefs.Id)
	}
	s.ageGuestSecret(victims.Id, store.GuestSecretReplayGrace+time.Second)

	s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(victims.Id), RefreshSecret: victims.RefreshSecret})

	s.Nil(s.storedGuest(victims.Id).RefreshSecretHash)
	again := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(victims.Id), RefreshSecret: thiefs.RefreshSecret})
	s.NotEqual(victims.Id, again.Id, "the thief's secret no longer works")
}

func (s *GuestsSuite) TestAGuestWhoseSecretExpiredIsHandedANewOneByTheirOwnToken() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	s.ageGuestSecret(first.Id, store.GuestSecretTTL+time.Second)

	refreshed := s.mint(s.asGuest(first.Id), GuestUserRequest{Id: pointerTo(first.Id)})

	s.Require().NotNil(refreshed.RefreshSecret)
	s.Equal(first.Id, s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: refreshed.RefreshSecret}).Id)
}

func (s *GuestsSuite) TestTheBackendMintingAGuestAgainReplacesTheirSecret() {
	// The app hands the new one to the device it decided is this guest.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})

	again := s.mint(s.serverClient, GuestUserRequest{Id: pointerTo(first.Id)})
	stale := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.Require().NotNil(again.RefreshSecret)
	s.Equal(store.GuestSecretHash(*again.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
	s.NotEqual(first.Id, stale.Id, "the secret the backend replaced no longer works")
}

func (s *GuestsSuite) TestAGuestTokenWithTheGuestRoleRefreshesTheSameGuest() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})

	again := s.mint(s.asGuest(first.Id), GuestUserRequest{Id: pointerTo(first.Id)})

	s.Equal(first.Id, again.Id)
	s.Nil(again.RefreshSecret, "the guest keeps the secret they hold")
	s.Equal(store.GuestSecretHash(*first.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestAGuestOfTheAppsOwnTokenCarriesOnItsConversationWithTheTokenItRefreshesTo() {
	seen, resume := s.conversationOfAGuestSeenInAToken()

	again := s.mint(s.asGuest(seen), GuestUserRequest{Id: &seen})

	s.carriesOn(again, resume)
	s.refusedToASignedInUser(seen, resume)
}

func (s *GuestsSuite) TestAGuestOfTheAppsOwnTokenCarriesOnItsConversationWithTheTokensItsRefreshSecretBringsIt() {
	seen, resume := s.conversationOfAGuestSeenInAToken()
	again := s.mint(s.asGuest(seen), GuestUserRequest{Id: &seen})
	s.Require().NotNil(again.RefreshSecret)

	// Twice: presenting the first token leaves the guest one that may come back again.
	for range 2 {
		again = s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &seen, RefreshSecret: again.RefreshSecret})

		s.Require().Equal(seen, again.Id)
		s.carriesOn(again, resume)
	}
	s.refusedToASignedInUser(seen, resume)
}

func (s *GuestsSuite) TestAGuestOfTheAppsOwnTokenCarriesOnItsConversationWithTheTokenItsBackendRefreshes() {
	seen, resume := s.conversationOfAGuestSeenInAToken()

	again := s.mint(s.serverClient, GuestUserRequest{Id: &seen})

	s.carriesOn(again, resume)
	s.refusedToASignedInUser(seen, resume)
}

func (s *GuestsSuite) TestAMintedGuestsRefreshedTokenSaysTheRoleOnlyOfTheTokenPresented() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})
	asked := GuestUserRequest{Id: &first.Id, Custom: &map[string]any{"role": "guest"}}

	s.Equal("guest", s.claimsOf(s.mint(s.asGuest(first.Id), asked))["role"])
	s.NotContains(s.claimsOf(first), "role")
	s.NotContains(s.claimsOf(s.mint(s.data.signedInAs(first.Id), asked)), "role", "by their own token with no role")
	s.NotContains(s.claimsOf(s.mint(s.serverClient, asked)), "role", "by the backend")
	asked.RefreshSecret = s.mint(s.serverClient, GuestUserRequest{Id: &first.Id}).RefreshSecret
	again := s.mint(s.data.createAnonymous(), asked)
	s.Equal(first.Id, again.Id)
	s.NotContains(s.claimsOf(again), "role", "by their refresh secret")
}

func (s *GuestsSuite) TestAFullTokenWhoseAccountCannotBeRecordedRefreshesToOneOfNoRole() {
	seen, resume := s.conversationOfAGuestSeenInAToken()
	s.failQueries(`INSERT INTO "users"`)

	again := s.mint(s.data.signedInAs(seen), GuestUserRequest{Id: &seen})

	s.Equal(seen, again.Id)
	s.NotContains(s.claimsOf(again), "role")
	s.refusedToASignedInUser(seen, resume)
}

func (s *GuestsSuite) TestAClaimedGuestWhoseTokenSaysTheRoleIsNotMintedAgain() {
	guest := s.recordGuest()
	s.claim(guest, s.utils.uuid())

	status, failure := s.asGuest(guest).failure(http.MethodPost, "/v1/agents/guests", GuestUserRequest{Id: &guest})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q is claimed", guest))
}

func (s *GuestsSuite) TestARefreshSecretBringsTheSameGuestBackWithANewSecret() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Name: pointerTo("Alice"), Custom: &map[string]any{"plan": "pro"},
	})

	again := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret, Name: pointerTo("Mallory"),
	})

	s.Equal(first.Id, again.Id)
	s.NotEmpty(again.Token)
	s.Equal("Alice", value(again.Name), "a secret proves who they are, not what to call them")
	s.Require().NotNil(again.Custom)
	s.Equal(map[string]any{"plan": "pro"}, *again.Custom)
	s.Require().NotNil(again.RefreshSecret)
	s.NotEqual(*first.RefreshSecret, *again.RefreshSecret)
	s.Equal(store.GuestSecretHash(*again.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestARefreshSecretWorksOnce() {
	// Whoever copied a secret off a device must not be able to come back with it after the
	// guest has.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	again := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})
	s.Require().Equal(first.Id, again.Id)

	replayed := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.NotEqual(first.Id, replayed.Id)
	s.Equal(store.GuestSecretHash(*again.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash,
		"the guest's current secret still works")
}

func (s *GuestsSuite) TestAWrongRefreshSecretMintsANewGuest() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	before := s.storedGuest(first.Id)

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{
		Id: pointerTo(first.Id), RefreshSecret: pointerTo("not-" + *first.RefreshSecret),
	})

	s.NotEqual(first.Id, minted.Id)
	s.Equal(before.RefreshSecretHash, s.storedGuest(first.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestARefreshSecretNamingAnIdThatIsNotAGuestMintsANewGuest() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})
	for _, named := range []string{s.utils.uuid(), s.data.createUser().userID} {
		minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &named, RefreshSecret: first.RefreshSecret})

		s.NotEqual(named, minted.Id)
		s.NotContains(s.claimsOf(minted), "role")
	}
}

func (s *GuestsSuite) TestAGuestWhoseRowCannotBeReadKeepsTheSecretItCameWith() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})
	comingBack := GuestUserRequest{Id: &first.Id, RefreshSecret: first.RefreshSecret}
	s.Run("while it cannot", func() {
		s.failQueries(`SELECT "u"."customer_id"`)
		status, _ := s.data.createAnonymous().call(http.MethodPost, "/v1/agents/guests", comingBack)
		s.Equal(http.StatusInternalServerError, status)
	})

	s.Equal(store.GuestSecretHash(*first.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
}

func (s *GuestsSuite) TestAClaimedGuestsRefreshSecretMintsANewGuest() {
	// A guest who signed up has an account to sign in with; the secret they held is no way
	// back into the guest.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	s.claim(first.Id, s.utils.uuid())

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.NotEqual(first.Id, minted.Id)
}

func (s *GuestsSuite) TestTheBackendMintingAGuestAgainWithoutANameKeepsTheirName() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})

	again := s.mint(s.serverClient, GuestUserRequest{Id: pointerTo(first.Id)})

	s.Equal(first.Id, again.Id)
	s.Equal("Alice", value(again.Name), "not Guest")
	s.Require().NotNil(again.RefreshSecret)
	s.Equal(store.GuestSecretHash(*again.RefreshSecret), s.storedGuest(first.Id).RefreshSecretHash)
	s.assertStreamProfile(first.Id, "Alice", nil)
}

func (s *GuestsSuite) TestABackendRenameIsKeptForTheGuestsNextToken() {
	// Stream and the stored row must agree, or the next re-mint sends the old name back.
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	s.mint(s.serverClient, GuestUserRequest{Id: pointerTo(first.Id), Name: pointerTo("Bob")})

	again := s.mint(s.serverClient, GuestUserRequest{Id: pointerTo(first.Id)})
	self := s.mint(s.data.signedInAs(first.Id), GuestUserRequest{Id: pointerTo(first.Id)})

	s.Equal("Bob", value(again.Name), "the backend minting them again without a name")
	s.Equal("Bob", value(self.Name), "the guest refreshing with their own token")
	s.Equal("Bob", s.storedGuest(first.Id).Name)
	s.assertStreamProfile(first.Id, "Bob", nil)
}

func (s *GuestsSuite) TestTheBackendMayRenameAGuestItMintsAgain() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})

	again := s.mint(s.serverClient, GuestUserRequest{
		Id: pointerTo(first.Id), Name: pointerTo("Alicia"), Custom: &map[string]any{"plan": "pro"},
	})

	s.Equal(first.Id, again.Id)
	s.Equal("Alicia", value(again.Name))
	s.assertStreamProfile(first.Id, "Alicia", map[string]any{"plan": "pro"})
}

func (s *GuestsSuite) TestClaimingAGuestMovesTheirConversationsOntoTheAccount() {
	guest, account := s.recordGuest(), s.data.createUser()
	talked := s.talked(guest)

	claimed := s.claim(guest, account.userID)

	s.Equal(1, claimed.SessionsMoved)
	s.Contains(ids(account.querySessions(SessionQuery{}).Items), talked,
		"the conversation is the account's now")
}

// A session this process still holds is listed as the account's once the guest is claimed, as its
// row is, rather than as the guest's it was opened by.
func (s *GuestsSuite) TestAClaimedGuestsHeldSessionIsListedAsTheAccounts() {
	guest, account := s.recordGuest(), s.data.createUser()
	held := s.data.signedInAs(guest).createSession(textSession(nil))
	s.Require().Eventually(func() bool {
		return slices.Contains(ids(s.serverClient.querySessions(SessionQuery{}).Items), held.Id)
	}, settleFor, 20*time.Millisecond, "the conversation was never written down")

	s.claim(guest, account.userID)

	listed := s.serverClient.querySessions(SessionQuery{}).Items
	at := slices.IndexFunc(listed, func(one Session) bool { return one.Id == held.Id })
	s.Require().NotEqual(-1, at, "the session is listed")
	s.Equal(account.userID, value(listed[at].OwnerUserId))
	s.Equal(held.UserId, listed[at].UserId, "the agent's user does not move")
}

func (s *GuestsSuite) TestTheGuestNoLongerOwnsWhatTheyTalkedAbout() {
	guest := s.recordGuest()
	talked := s.talked(guest)

	s.claim(guest, s.data.createUser().userID)

	s.NotContains(ids(s.data.signedInAs(guest).querySessions(SessionQuery{}).Items), talked)
}

func (s *GuestsSuite) TestTheSameClaimArrivingTwiceIsNotAConflict() {
	// A retried request must not read as somebody else claiming the same guest.
	guest := s.recordGuest()
	account := s.utils.uuid()
	s.claim(guest, account)

	again := s.claim(guest, account)

	s.Equal(0, again.SessionsMoved, "the conversations moved the first time")
}

// A claim that stopped once the guest was marked, before the account joined the channels of
// the conversations it moved, was answered as done when sent again, and the account never
// could read them. The store's half is all the first claim got through.
func (s *GuestsSuite) TestAClaimThatStoppedAfterMovingTheRowsJoinsTheChannelsWhenSentAgain() {
	guest, account := s.recordGuest(), s.data.createUser()
	talked := s.talked(guest)
	_, err := s.store.Users.ClaimGuest(context.Background(), s.customerID(), guest, account.userID)
	s.Require().NoError(err)
	s.Require().NotContains(s.chat.Members(s.transcriptOf(talked)), account.userID)

	s.claim(guest, account.userID)

	s.Contains(s.chat.Members(s.transcriptOf(talked)), account.userID, "the account reads what the guest said")
}

// A claim sent again once every step of it ran did them all again: a backend that claims at
// every sign-in put the account back into the channel of a conversation it had left, with two
// Stream calls for each of the account's conversations every time.
func (s *GuestsSuite) TestAFinishedClaimSentAgainLeavesTheChannelsAsTheyAre() {
	guest, account := s.recordGuest(), s.data.createUser()
	talked := s.talked(guest)
	s.claim(guest, account.userID)
	channel := s.transcriptOf(talked)
	s.Require().Contains(s.chat.Members(channel), account.userID)
	_, err := s.chat.Client.Chat().UpdateChannel(context.Background(), chatlog.ChannelType, channel,
		&getstream.UpdateChannelRequest{RemoveMembers: []string{account.userID}})
	s.Require().NoError(err)

	s.claim(guest, account.userID)

	s.NotContains(s.chat.Members(channel), account.userID, "the claim had nothing left to do")
}

// The claim moves nothing itself: what the store extracts of the guest's last words lands after
// it, so the move runs off the claim's path, pass by pass, and ends once a pass after the last
// scheduled one leaves nothing under the guest.
func (s *GuestsSuite) TestAClaimQueuesAMoveThatFilesTheGuestsMemoriesUnderTheAccount() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})

	s.claim(guest, account.userID)

	s.Equal(1, s.memories.heldBy(s.customerID(), guest), "the claim does not wait on the memory store")
	s.moveMemories(guest)
	s.Zero(s.memories.heldBy(s.customerID(), guest), "nothing is recalled under the guest any more")
	s.Equal(1, s.memories.heldBy(s.customerID(), account.userID))
	s.moveMemories(guest)
	s.moveMemories(guest)
	s.False(s.movePending(guest), "the move ends once its passes leave nothing behind")
}

// The memory store cannot list or delete under an account id holding "*", so a claim by one
// leaves the guest's memories under the guest, where they still can be.
func (s *GuestsSuite) TestAClaimByAnAccountWhoseIdHoldsAWildcardLeavesTheMemoriesUnderTheGuest() {
	guest := s.recordGuest()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})

	s.claim(guest, "acct-*")

	s.False(s.movePending(guest), "no move is queued")
	s.Equal(1, s.memories.heldBy(s.customerID(), guest), "the guest keeps the memories")
}

func (s *GuestsSuite) TestAMemoryLandingUnderTheGuestAfterTheFirstPassIsMovedByALaterOne() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.claim(guest, account.userID)
	s.moveMemories(guest)

	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.moveMemories(guest)

	s.Zero(s.memories.heldBy(s.customerID(), guest), "what the store extracted after the claim is moved too")
	s.Equal(2, s.memories.heldBy(s.customerID(), account.userID))
}

func (s *GuestsSuite) TestAMoveWhosePassFailsIsRetriedAndCompletes() {
	guest, account := s.recordGuest(), s.data.createUser()
	talked := s.talked(guest)
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.failMoves(true)

	claimed := s.claim(guest, account.userID)
	s.moveMemories(guest)

	s.Equal(1, claimed.SessionsMoved, "the conversations moved whatever the memory store does")
	s.Contains(s.chat.Members(s.transcriptOf(talked)), account.userID)
	s.Equal(1, s.memories.heldBy(s.customerID(), guest), "a store that refused moved nothing")
	s.True(s.movePending(guest), "the move is kept to try again")

	s.failMoves(false)
	s.moveMemories(guest)

	s.Zero(s.memories.heldBy(s.customerID(), guest))
	s.Equal(1, s.memories.heldBy(s.customerID(), account.userID))
}

// A memory store that is down is tried again for a week after the claim, then the move is
// given up.
func (s *GuestsSuite) TestAMoveThatKeepsFailingIsGivenUpAWeekAfterTheClaim() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.failMoves(true)
	s.claim(guest, account.userID)
	s.moveMemories(guest)
	s.True(s.movePending(guest), "a failed pass is tried again")

	s.ageMove(guest, 2*time.Hour)
	s.moveMemories(guest)

	s.False(s.movePending(guest), "a move failing past its time is given up")
	s.Equal(1, s.memories.heldBy(s.customerID(), guest), "what is left stays under the guest")
}

// A router stopping mid-pass leaves the move due again with no failure counted.
func (s *GuestsSuite) TestAPassStoppedByTheRouterStoppingCountsNoFailure() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.claim(guest, account.userID)
	var stop context.CancelFunc
	s.duringMoves(func() { stop() })

	s.sweepUntilPass(guest, func() context.Context {
		var ctx context.Context
		ctx, stop = context.WithCancel(context.Background())
		return ctx
	})

	move, pending, err := s.store.GuestMemoryMoves.Pending(context.Background(), s.customerID(), guest)
	s.Require().NoError(err)
	s.Require().True(pending)
	s.Zero(move.Failures, "a deploy is not a failure of the memory store")
	s.Zero(move.Passes)
}

func (s *GuestsSuite) TestTruncatingTheAccountWhileItsMoveIsPendingErasesTheGuestsMemoriesToo() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.claim(guest, account.userID)

	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+account.userID+"/memories", nil, nil))
	s.moveMemories(guest)

	s.False(s.movePending(guest))
	s.Zero(s.memories.heldBy(s.customerID(), guest), "the guest's memories were the account's")
	s.Zero(s.memories.heldBy(s.customerID(), account.userID), "nothing is moved back after the truncate")
}

// A truncate the memory store failed is sent again, and still finds the guests to truncate.
func (s *GuestsSuite) TestATruncateThatFailedTruncatesTheGuestWhenSentAgain() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.claim(guest, account.userID)
	s.memories.mu.Lock()
	s.memories.truncateFails = true
	s.memories.mu.Unlock()
	status, _ := s.serverClient.call(http.MethodDelete, "/v1/agents/users/"+account.userID+"/memories", nil)
	s.Require().NotEqual(http.StatusNoContent, status)
	s.memories.mu.Lock()
	s.memories.truncateFails = false
	s.memories.mu.Unlock()

	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+account.userID+"/memories", nil, nil))

	s.Zero(s.memories.heldBy(s.customerID(), guest), "the guest's memories were the account's")
	s.False(s.movePending(guest))
}

func (s *GuestsSuite) TestTruncatingTheAccountDuringAPassTakesBackItsCopies() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})
	s.claim(guest, account.userID)
	s.duringMoves(func() {
		s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+account.userID+"/memories", nil, nil))
	})

	s.moveMemories(guest)

	s.False(s.movePending(guest))
	s.Zero(s.memories.heldBy(s.customerID(), account.userID), "the copies the pass made after the truncate are taken back")
	s.Zero(s.memories.heldBy(s.customerID(), guest))
}

// A session the guest still had open at the claim goes on remembering under the guest: its end
// queues the move again.
func (s *GuestsSuite) TestAGuestSessionEndingAfterTheMoveQueuesItAgain() {
	guest, account := s.recordGuest(), s.data.createUser()
	request := textSession(nil)
	request.Memory = &SessionMemory{Enabled: true, UserId: &guest}
	opened := s.serverClient.createSession(request)
	s.claim(guest, account.userID)
	for range 10 {
		if !s.movePending(guest) {
			break
		}
		s.moveMemories(guest)
	}
	s.Require().False(s.movePending(guest), "the move ended while the session was still open")

	s.serverClient.stopSession(opened.Id)

	s.Eventually(func() bool { return s.movePending(guest) }, settleFor, 20*time.Millisecond)
}

func (s *GuestsSuite) TestTwoClaimsOfOneGuestAtOnceMoveItsMemoriesOnce() {
	guest, account := s.recordGuest(), s.data.createUser()
	s.keepMemory(memory.Scope{AppID: s.customerID(), UserID: guest, RunID: s.utils.uuid()})

	var claims sync.WaitGroup
	for range 2 {
		claims.Go(func() {
			_, _ = s.serverClient.call(http.MethodPost, "/v1/agents/guests/claim",
				ClaimGuestRequest{GuestId: guest, UserId: account.userID})
		})
	}
	claims.Wait()
	s.Zero(s.memories.passes(guest), "neither claim moved anything itself")
	s.moveMemories(guest)

	s.Equal(1, s.memories.passes(guest), "one move, run by one sweep")
	s.Equal(1, s.memories.heldBy(s.customerID(), account.userID))
}

func (s *GuestsSuite) TestAGuestSomebodyElseClaimedIsAConflict() {
	guest := s.recordGuest()
	s.claim(guest, s.utils.uuid())

	status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()})

	s.Equal(http.StatusConflict, status)
}

func (s *GuestsSuite) TestAGuestIsNotClaimedByAReservedUserID() {
	guest := s.recordGuest()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest, UserId: "!anon"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `user_id must not start with "!"`)
}

func (s *GuestsSuite) TestAGuestNobodyMintedCannotBeClaimed() {
	guest := s.utils.uuid()
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()})

	s.Equal(http.StatusNotFound, status)
	s.Equal(guestNotFound(guest).Message, failure)
}

// TestClaimsRacingForOneGuestLoseWithAConflict: claims sent at once all read the guest
// unclaimed, and those the store then refuses lost to the one that won, which is a 409 as a
// claim arriving after it is, not a 500.
func (s *GuestsSuite) TestClaimsRacingForOneGuestLoseWithAConflict() {
	guest := s.recordGuest()
	const claims = 20
	statuses := make(chan int, claims)
	var wg sync.WaitGroup
	for range claims {
		wg.Go(func() {
			status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/guests/claim",
				ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()})
			statuses <- status
		})
	}
	wg.Wait()
	close(statuses)

	won := 0
	for status := range statuses {
		if status == http.StatusOK {
			won++
			continue
		}
		s.Equal(http.StatusConflict, status)
	}
	s.Equal(1, won)
}

// TestAClaimTheDatabaseCannotMoveIsAnsweredAsInternal (AI-3575): a move the database fails is a
// 500 that quotes none of the query, not a 400 the caller could correct.
func (s *GuestsSuite) TestAClaimTheDatabaseCannotMoveIsAnsweredAsInternal() {
	guest := s.recordGuest()
	s.failQueries("caller_kind = CASE")

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()})

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "claim guest")
	s.NotContains(string(body), "deadline")
}

// TestAGuestCannotClaimItself is the control: the one refusal the move made is still a 400
// saying what is wrong.
func (s *GuestsSuite) TestAGuestCannotClaimItself() {
	guest := s.recordGuest()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: guest, UserId: guest})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "guest_id and user_id must be different")
}

func (s *GuestsSuite) TestAClaimHasToSayWhoIsClaimingWhom() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests/claim",
		ClaimGuestRequest{GuestId: s.recordGuest()})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "user_id must not be empty")
}

func (s *GuestsSuite) TestAnotherAppsGuestIsNotTheirsToClaim() {
	guest := s.recordGuest()

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/guests/claim",
			ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()}, nil)
	})
}

func (s *GuestsSuite) TestOnlyTheAppsOwnBackendMayClaimAGuest() {
	// A page allowed to ask this could claim anybody's conversations by guessing an id.
	guest := s.recordGuest()

	s.assertPosture(serverOnly, func(as *testClient) int {
		status, _ := as.call(http.MethodPost, "/v1/agents/guests/claim",
			ClaimGuestRequest{GuestId: guest, UserId: s.utils.uuid()})
		return status
	})
}

func (s *GuestsSuite) TestAClaimMovesTheGuestsScheduledTasks() {
	guest := s.recordGuest()
	ctx := context.Background()
	task := store.ScheduledTask{
		CustomerID: s.customerID(), UserID: guest, CallerKind: string(auth.KindServer), APIKey: s.app.key,
		Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second), Timezone: "UTC",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(ctx, &task, 0))
	s.T().Cleanup(func() { _ = s.store.ScheduledTasks.Delete(ctx, task.CustomerID, task.ID) })
	account := s.utils.uuid()

	s.claim(guest, account)

	moved, err := s.store.ScheduledTasks.Get(ctx, s.customerID(), task.ID)
	s.Require().NoError(err)
	s.Equal(account, moved.UserID, "the task follows up for the account the guest turned out to be")
}

func (s *GuestsSuite) TestAClaimedGuestsConversationIsTheAccountsByListAndById() {
	// A guest talks with a guest's token, so the row says a guest wrote it. Once claimed it
	// is the account's, reached the way the account reaches its own.
	guestID, account := s.recordGuest(), s.data.createUser()
	talked := s.talkedAs(s.asGuest(guestID))

	s.claim(guestID, account.userID)

	s.Contains(ids(account.querySessions(SessionQuery{}).Items), talked, "the account lists it")
	s.Equal(http.StatusOK, account.do(http.MethodGet, "/v1/agents/sessions/"+talked, nil, nil), "and opens it by id")
}

func (s *GuestsSuite) TestAClaimedGuestKeepsItsConversationAndTheAccountReadsItBack() {
	guest, account := s.recordGuest(), s.data.createUser()
	talking := s.asGuest(guest)
	opened := talking.createSession(textSession(nil))
	talking.stopSession(opened.Id)
	s.Require().NoError(s.manager.FlushRecords(context.Background()))
	s.claim(guest, account.userID)
	resume := textSession(nil)
	resume.LegacyConversationId = opened.ConversationId

	resumed := talking.createSession(resume)

	s.Require().NotNil(opened.ConversationId)
	s.Equal(*opened.ConversationId, value(resumed.ConversationId))
	s.Equal(opened.Id, account.getSession(opened.Id).Id)
}

func (s *GuestsSuite) TestAClaimedGuestsScheduledTaskIsListedToTheAccount() {
	guestID, account := s.recordGuest(), s.data.createUser()
	task := s.scheduledFor(guestID, auth.KindGuest)

	s.claim(guestID, account.userID)

	var page ScheduledTaskPage
	s.Require().Equal(http.StatusOK, account.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(task, page.Items[0].Id)
}

func (s *GuestsSuite) TestAClaimLeavesWhatAnAnonymousNamesakeSaidWhereItWas() {
	// A caller with no token picks its own name, so going by the guest's id or the account's
	// makes it neither: its conversations are not moved, and the account is not let into them.
	guestID, account := s.recordGuest(), s.data.createUser()
	genuine := s.talkedAs(s.asGuest(guestID))
	underTheGuestsName := s.underTheName(guestID)
	underTheAccountsName := s.underTheName(account.userID)
	task := s.scheduledFor(guestID, auth.KindAnonymous)

	claimed := s.claim(guestID, account.userID)

	s.Equal(1, claimed.SessionsMoved, "only the guest's own conversation moved")
	s.Equal([]string{genuine}, ids(account.querySessions(SessionQuery{}).Items))
	var kept store.AgentSession
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&kept).Where("id = ?", underTheGuestsName).Scan(context.Background()))
	s.Equal(guestID, kept.UserID, "the legacy anonymous row is not moved")
	s.Contains(s.chat.Members(s.transcriptOf(genuine)), account.userID, "the account reads what the guest said")
	s.NotContains(s.chat.Members(s.transcriptOf(underTheGuestsName)), account.userID)
	s.NotContains(s.chat.Members(s.transcriptOf(underTheAccountsName)), account.userID)
	left, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), task)
	s.Require().NoError(err)
	s.Equal(guestID, left.UserID, "the namesake's task is not moved")
}

func (s *GuestsSuite) TestAClaimDoesNotLetTheAccountIntoAnotherAppsChannel() {
	// A session row comes in through the import as the file writes it, so it can name a
	// channel the router stamped for another app. The claim joins the account to the
	// channels of the sessions it moved, and that one is not the app's.
	otherUser := s.data.createUser()
	foreign := s.transcriptOf(s.talkedAs(otherUser))
	own := s.talkedAs(s.data.createUser())
	var raw string
	s.Require().NoError(s.store.GlobalDB().NewRaw("SELECT row_to_json(a)::text FROM agent_sessions AS a WHERE id = ?", own).
		Scan(context.Background(), &raw))
	row := map[string]any{}
	s.Require().NoError(json.Unmarshal([]byte(raw), &row))

	s.useApp(s.data.createApp())
	guest, account := s.recordGuest(), "acct-"+s.utils.uuid()
	row["id"], row["user_id"], row["conversation_id"], row["agent_id"] = store.NewID(), guest, "", foreign
	encoded, err := json.Marshal(row)
	s.Require().NoError(err)
	// full: the app already holds the guest.
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/data/import?full=true",
		ndjson([]dataLine{{Table: "agent_sessions", Row: encoded}}), nil))
	honest := s.talked(guest)

	s.claim(guest, account)

	s.NotContains(s.chat.Members(foreign), account, "the other app's channel is not the account's to join")
	s.Contains(s.chat.Members(s.transcriptOf(honest)), account, "the app's own conversation still is")
}

func (s *GuestsSuite) TestAClaimStillJoinsAChannelWithNoCustomerStamp() {
	// A channel created before the router stamped channels names no customer. The transcript
	// reader takes it as the app's, so a claim must still add the account to it.
	channel := "agent-" + s.utils.uuid()
	creator := "vision-agent"
	_, err := s.chat.Client.Chat().GetOrCreateChannel(context.Background(), chatlog.ChannelType, channel,
		&getstream.GetOrCreateChannelRequest{Data: &getstream.ChannelInput{CreatedByID: &creator}})
	s.Require().NoError(err)
	_, exists := s.chat.Channel(channel)
	s.Require().True(exists, "the channel exists")

	own := s.talkedAs(s.data.createUser())
	var raw string
	s.Require().NoError(s.store.GlobalDB().NewRaw("SELECT row_to_json(a)::text FROM agent_sessions AS a WHERE id = ?", own).
		Scan(context.Background(), &raw))
	row := map[string]any{}
	s.Require().NoError(json.Unmarshal([]byte(raw), &row))

	s.useApp(s.data.createApp())
	guest, account := s.recordGuest(), "acct-"+s.utils.uuid()
	row["id"], row["user_id"], row["conversation_id"], row["agent_id"] = store.NewID(), guest, "", channel
	encoded, err := json.Marshal(row)
	s.Require().NoError(err)
	// full: the app already holds the guest.
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/data/import?full=true",
		ndjson([]dataLine{{Table: "agent_sessions", Row: encoded}}), nil))

	s.claim(guest, account)

	s.Contains(s.chat.Members(channel), account, "a channel with no stamp is the app's to join")
}

func (s *GuestsSuite) TestAnAddressIsRefusedItsSixtyFirstNewGuestOfAnAppInAnHour() {
	s.mintSixtyGuests()
	written := s.profileWrites()

	status, payload := s.data.createAnonymous().call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})

	s.Require().Equal(http.StatusTooManyRequests, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered))
	s.Equal(ErrorTypeRateLimited, answered.Error.Type)
	s.Contains(answered.Error.Message, "60 guests of this app in this hour")
	s.Equal(written, s.profileWrites(), "a refused guest is never written to Stream")
}

func (s *GuestsSuite) TestAnAddressPastItsGuestsIsToldToWaitForTheHoursEnd() {
	s.mintSixtyGuests()
	left := time.Until(time.Now().Truncate(time.Hour).Add(time.Hour)).Seconds()

	refused := s.data.createAnonymous().raw(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})

	s.Require().Equal(http.StatusTooManyRequests, refused.StatusCode)
	wait, err := strconv.Atoi(refused.Header.Get("Retry-After"))
	s.Require().NoError(err)
	s.InDelta(left, wait, 5)
	_, message := s.data.createAnonymous().failure(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})
	_, told, found := strings.Cut(message, "try again in ")
	s.Require().True(found, message)
	said, err := strconv.Atoi(strings.TrimSuffix(told, "s"))
	s.Require().NoError(err, message)
	s.InDelta(left, said, 5)
}

func (s *GuestsSuite) TestAnotherAddressStillMintsGuests() {
	s.trustThisHost()
	s.mintSixtyGuests()

	minted := s.mint(s.from("203.0.113.9"), GuestUserRequest{})

	s.Contains(minted.Id, guestPrefix)
}

func (s *GuestsSuite) TestTheAddressesOfOneIPv6NetworkMintTheHoursGuestsTogether() {
	s.trustThisHost()
	awayFromTheHour()
	for i := range 60 {
		s.mint(s.from(fmt.Sprintf("2001:db8:0:1:%x::%x", i, i+1)), GuestUserRequest{})
	}

	status, payload := s.from("2001:db8:0:1:ffff:ffff:ffff:ffff").call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})

	s.Equal(http.StatusTooManyRequests, status, string(payload))
	minted := s.mint(s.from("2001:db8:0:2::1"), GuestUserRequest{})
	s.Contains(minted.Id, "guest-", "the next /64 has a count of its own")
}

func (s *GuestsSuite) TestNeighbouringIPv4AddressesMintGuestsApart() {
	s.trustThisHost()
	awayFromTheHour()
	for range 60 {
		s.mint(s.from("203.0.113.8"), GuestUserRequest{})
	}

	status, _ := s.from("::ffff:203.0.113.8").call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})

	s.Equal(http.StatusTooManyRequests, status, "an IPv4-mapped address is the IPv4 address it carries")
	minted := s.mint(s.from("::ffff:203.0.113.9"), GuestUserRequest{})
	s.Contains(minted.Id, guestPrefix)
}

// trustThisHost believes the X-Forwarded-For of this host for the rest of the test.
func (s *GuestsSuite) trustThisHost() {
	was := s.router.trusted
	s.router.trusted = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	s.T().Cleanup(func() { s.router.trusted = was })
}

// from is an anonymous caller of the app from address, once trustThisHost.
func (s *GuestsSuite) from(address string) *testClient {
	client := s.data.createAnonymous()
	client.header.Set(ForwardedHeader, address)
	return client
}

func (s *GuestsSuite) TestTheBackendStillMintsGuestsOnceAnAddressHasMintedItsHour() {
	s.mintSixtyGuests()

	minted := s.mint(s.serverClient, GuestUserRequest{})

	s.Contains(minted.Id, guestPrefix)
}

func (s *GuestsSuite) TestAGuestComingBackWithTheirSecretIsNotCountedAsANewGuest() {
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{})
	for range 59 {
		s.mint(s.data.createAnonymous(), GuestUserRequest{})
	}

	again := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: pointerTo(first.Id), RefreshSecret: first.RefreshSecret})

	s.Equal(first.Id, again.Id)
}

func (s *GuestsSuite) TestAnAddressThatMintedItsHourInOneAppStillMintsGuestsOfAnother() {
	s.mintSixtyGuests()
	s.useApp(s.data.createApp())

	minted := s.mint(s.data.createAnonymous(), GuestUserRequest{})

	s.Contains(minted.Id, guestPrefix)
}

// mintSixtyGuests mints as many new guests of the suite's app as one address may in an hour,
// each by a caller of its own.
func (s *GuestsSuite) mintSixtyGuests() {
	awayFromTheHour()
	for range 60 {
		s.mint(s.data.createAnonymous(), GuestUserRequest{})
	}
}

// GuestsProxiedSuite mints guests behind a proxy with no trusted ranges, where every request
// arrives from the proxy's address.
type GuestsProxiedSuite struct {
	RouterSuite
}

func TestGuestsProxiedSuite(t *testing.T) {
	proxied := new(GuestsProxiedSuite)
	proxied.proxied = true
	runSuite(t, proxied)
}

func (s *GuestsProxiedSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *GuestsProxiedSuite) TestCallersTheProxyNamesAreNotCountedTogetherByTheProxysAddress() {
	// The address is the proxy's, so counting a caller it names by it would hold every
	// visitor of the app to one count.
	for range 61 {
		status, payload := s.viaProxy(s.utils.uuid()).call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})
		s.Require().Equal(http.StatusCreated, status, string(payload))
	}
}

func (s *GuestsProxiedSuite) TestCallersTheProxyNamesNobodyForShareTheProxysAddress() {
	awayFromTheHour()
	for range 60 {
		status, payload := s.viaProxy("").call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})
		s.Require().Equal(http.StatusCreated, status, string(payload))
	}

	status, _ := s.viaProxy("").call(http.MethodPost, "/v1/agents/guests", GuestUserRequest{})

	s.Equal(http.StatusTooManyRequests, status)
}

// viaProxy is a caller of the app as the proxy forwards it (HS256 proxy JWT).
// When userID is non-empty the caller is authenticated; when empty it is anonymous.
func (s *GuestsProxiedSuite) viaProxy(userID string) *testClient {
	kind := auth.KindAnonymous
	if userID != "" {
		kind = auth.KindAuthenticated
	}
	tok := s.proxiedToken(auth.TokenClaims{
		Kind:           kind,
		UserID:         userID,
		AppID:          s.customerID(),
		OrganizationID: s.app.organization.ID,
	})
	return &testClient{
		suite:  &s.RouterSuite,
		header: http.Header{"Authorization": {"Bearer " + tok}},
		token:  tok,
		userID: userID,
	}
}

// awayFromTheHour waits out the last minute of a clock hour, so the guests a test mints next
// are counted in one hour's window: a count that started again at the hour would let the next
// guest through.
func awayFromTheHour() {
	if left := time.Until(time.Now().Truncate(time.Hour).Add(time.Hour)); left < time.Minute {
		time.Sleep(left)
	}
}

// mint asks for a guest as the caller and expects one.
func (s *GuestsSuite) mint(as *testClient, request GuestUserRequest) GuestUser {
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, as.do(http.MethodPost, "/v1/agents/guests", request, &minted))
	return minted
}

// ageGuestSecret moves a guest's secret expiry back by age, as if it had been handed out or
// rotated that much earlier.
func (s *GuestsSuite) ageGuestSecret(id string, age time.Duration) {
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.User)(nil)).
		Set("refresh_secret_expires_at = refresh_secret_expires_at - make_interval(secs => ?)", age.Seconds()).
		Where("customer_id = ? AND id = ?", s.customerID(), id).
		Exec(context.Background())
	s.Require().NoError(err)
}

// storedGuest is the guest's row as the store holds it.
func (s *GuestsSuite) storedGuest(id string) store.User {
	held, err := s.store.Users.GetGuest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return held
}

// profileWrites is how many user upserts Stream has been sent for the suite's app.
func (s *GuestsSuite) profileWrites() int {
	written := 0
	for _, request := range s.chat.Requests(suiteStreamKey) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/users") {
			written++
		}
	}
	return written
}

// assertStreamProfile checks who Stream holds the user to be. A nil custom is not checked.
func (s *GuestsSuite) assertStreamProfile(id, name string, custom map[string]any) {
	user, ok := s.chat.User(id)
	s.Require().True(ok, "Stream holds the guest")
	s.Equal(name, user["name"])
	if custom != nil {
		s.Equal(custom, user["custom"])
	}
}

// recordGuest is a guest of the suite's app, written the way minting one writes it. Minting
// over HTTP would reach Stream for the token.
func (s *GuestsSuite) recordGuest() string {
	id := guestPrefix + s.utils.uuid()
	s.Require().NoError(s.store.Users.InsertGuest(context.Background(), &store.User{
		ID: id, CustomerID: s.customerID(), Name: "Guest",
	}))
	return id
}

// guestSeenInAToken is an id the suite's app called as once, with a guest token it signed
// itself: recorded as its guest, though the router never minted it.
func (s *RouterSuite) guestSeenInAToken() string {
	id := "visitor-" + s.utils.uuid()
	s.signedIn(auth.KindGuest, id, guest).
		do(http.MethodGet, "/v1/agents/calls", nil, nil)
	seen, err := s.store.Users.GetGuest(context.Background(), s.customerID(), id)
	s.Require().NoError(err, "the call is what records the guest")
	s.Require().False(seen.Minted)
	return id
}

// talked is a conversation the guest had and has finished, which is the history a claim
// moves. The row is written off the request path, so it is waited for: a claim that
// arrives before it moves nothing.
func (s *GuestsSuite) talked(guest string) string {
	return s.talkedAs(s.data.signedInAs(guest))
}

// talkedAs is a finished conversation the caller had, waited for the same way as talked.
func (s *GuestsSuite) talkedAs(talking *testClient) string {
	opened := talking.createSession(textSession(nil))
	talking.stopSession(opened.Id)
	s.Require().Eventually(func() bool {
		return slices.Contains(ids(s.serverClient.querySessions(SessionQuery{}).Items), opened.Id)
	}, settleFor, 20*time.Millisecond, "the conversation was never written down")
	return opened.Id
}

func (s *GuestsSuite) claim(guest, account string) ClaimGuestResult {
	var claimed ClaimGuestResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost,
		"/v1/agents/guests/claim", ClaimGuestRequest{GuestId: guest, UserId: account}, &claimed))
	return claimed
}

// asGuest is a client holding a guest's token for the id, as the app signs one.
func (s *GuestsSuite) asGuest(id string) *testClient {
	return s.signedIn(auth.KindGuest, id, guest)
}

// claimsOf is what the guest's token says.
func (s *GuestsSuite) claimsOf(minted GuestUser) jwt.MapClaims {
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(minted.Token, claims)
	s.Require().NoError(err)
	return claims
}

// holding is a client whose router token reflects the role of the minted guest's token.
func (s *GuestsSuite) holding(minted GuestUser) *testClient {
	claims := s.claimsOf(minted)
	if role, _ := claims["role"].(string); role == "guest" {
		return s.signedIn(auth.KindGuest, minted.Id, guest)
	}
	return s.signedIn(auth.KindAuthenticated, minted.Id, user)
}

// conversationOfAGuestSeenInAToken is a guest of the app's own token, in a Stream app of its own,
// and a session carrying on the conversation it had.
func (s *GuestsSuite) conversationOfAGuestSeenInAToken() (string, CreateSessionRequest) {
	id := streamAppID()
	s.useApp(s.numberedApp(id))
	s.giveApp(s.customerID(), id, "key-"+s.customerID())
	seen := s.guestSeenInAToken()
	opened := s.asGuest(seen).createSession(textSession(nil))
	s.asGuest(seen).stopSession(opened.Id)
	s.Require().NotNil(opened.ConversationId)
	resume := textSession(nil)
	resume.LegacyConversationId = opened.ConversationId
	return seen, resume
}

// exportedUsers is the lines of the suite's app's own export that carry the users named.
func (s *RouterSuite) exportedUsers(named ...string) string {
	status, exported := s.serverClient.call(http.MethodGet, "/v1/data/export", nil)
	s.Require().Equal(http.StatusOK, status)
	var users []string
	for line := range strings.Lines(string(exported)) {
		if strings.Contains(line, `"table":"users"`) &&
			slices.ContainsFunc(named, func(id string) bool { return strings.Contains(line, `"`+id+`"`) }) {
			users = append(users, line)
		}
	}
	s.Require().Len(users, len(named))
	return strings.Join(users, "")
}

// importedUsersAgain is the suite's app as the deployment a move ends at holds it: the users named
// are the ones its own export carries, imported.
func (s *RouterSuite) importedUsersAgain(named ...string) {
	users := s.exportedUsers(named...)
	_, err := s.store.GlobalDB().NewDelete().Model((*store.User)(nil)).
		Where("customer_id = ?", s.customerID()).Where("id IN (?)", bun.In(named)).Exec(s.T().Context())
	s.Require().NoError(err)
	status, body := s.serverClient.call(http.MethodPost, "/v1/data/import?full=true", users)
	s.Require().Equal(http.StatusOK, status, "%s", body)
}

// conversationOfAMintedGuest is a guest the router minted, in a Stream app of its customer's own,
// a session it holds and one carrying on the conversation it had.
func (s *GuestsSuite) conversationOfAMintedGuest() (GuestUser, string, CreateSessionRequest) {
	id := streamAppID()
	s.useApp(s.numberedApp(id))
	s.giveApp(s.customerID(), id, "key-"+s.customerID())
	first := s.mint(s.data.createAnonymous(), GuestUserRequest{Name: pointerTo("Alice")})
	opened := s.holding(first).createSession(textSession(nil))
	s.holding(first).stopSession(opened.Id)
	s.Require().NotNil(opened.ConversationId)
	resume := textSession(nil)
	resume.LegacyConversationId = opened.ConversationId
	return first, s.talkedAs(s.holding(first)), resume
}

func (s *GuestsSuite) TestAMintedGuestAnImportBroughtKeepsWhatItHadThroughEveryRefresh() {
	first, held, resume := s.conversationOfAMintedGuest()
	s.importedUsersAgain(first.Id)
	s.Require().False(s.storedGuest(first.Id).Minted, "the import is not this deployment's word")
	// The token it came with is still valid, and is the first this deployment sees of it.
	s.carriesOn(first, resume)

	byBackend := s.mint(s.serverClient, GuestUserRequest{Id: &first.Id})
	bySecret := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &first.Id, RefreshSecret: byBackend.RefreshSecret})
	bySecretAgain := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &first.Id, RefreshSecret: bySecret.RefreshSecret})
	byItsToken := s.mint(s.holding(bySecretAgain), GuestUserRequest{Id: &first.Id})

	for _, again := range []GuestUser{byBackend, bySecret, bySecretAgain, byItsToken} {
		s.Equal(first.Id, again.Id)
		s.NotContains(s.claimsOf(again), "role")
		s.Contains(ids(s.holding(again).querySessions(SessionQuery{}).Items), held)
		s.carriesOn(again, resume)
	}
	status, body := s.asGuest(first.Id).call(http.MethodPost, "/v1/agents/sessions", resume)
	s.assertUnknownSession(status, body)
}

func (s *GuestsSuite) TestAGuestOfTheAppsOwnTokenAnImportBroughtIsStillRefreshedToTheRole() {
	seen, resume := s.conversationOfAGuestSeenInAToken()
	s.importedUsersAgain(seen)

	byBackend := s.mint(s.serverClient, GuestUserRequest{Id: &seen})
	bySecret := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &seen, RefreshSecret: byBackend.RefreshSecret})

	for _, again := range []GuestUser{byBackend, bySecret} {
		s.Equal("guest", s.claimsOf(again)["role"])
		s.carriesOn(again, resume)
	}
	s.refusedToASignedInUser(seen, resume)
}

// What an import says of a guest is the app's word, and an app shared with other customers does
// not take it: a guest the app moved away from its own Stream app with is refreshed as before.
func (s *GuestsSuite) TestAMintedGuestAnImportBroughtIsRefreshedToTheRoleOutsideItsCustomersOwnApp() {
	first, _, _ := s.conversationOfAMintedGuest()
	s.importedUsersAgain(first.Id)
	byBackend := s.mint(s.serverClient, GuestUserRequest{Id: &first.Id})
	s.giveApp(s.customerID(), streamAppID(), "shared-"+s.customerID())

	bySecret := s.mint(s.data.createAnonymous(), GuestUserRequest{Id: &first.Id, RefreshSecret: byBackend.RefreshSecret})
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/guests", GuestUserRequest{Id: &first.Id})

	s.Equal(first.Id, bySecret.Id)
	s.Equal("guest", s.claimsOf(bySecret)["role"])
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, fmt.Sprintf("the guest with ID %q does not exist in this app", first.Id))
}

func (s *GuestsSuite) carriesOn(guest GuestUser, resume CreateSessionRequest) {
	var resumed Session
	status, body := s.holding(guest).call(http.MethodPost, "/v1/agents/sessions", resume)
	s.Require().Equal(http.StatusCreated, status, "%s", body)
	s.Require().NoError(json.Unmarshal(body, &resumed))
	s.Equal(*resume.LegacyConversationId, value(resumed.ConversationId))
	s.holding(guest).stopSession(resumed.Id)
}

func (s *GuestsSuite) refusedToASignedInUser(name string, resume CreateSessionRequest) {
	status, body := s.data.signedInAs(name).call(http.MethodPost, "/v1/agents/sessions", resume)
	s.assertUnknownSession(status, body)
}

// scheduledFor is a task for the user, written as a caller of that kind would have.
func (s *GuestsSuite) scheduledFor(userID string, kind auth.Kind) string {
	ctx := context.Background()
	task := store.ScheduledTask{
		CustomerID: s.customerID(), UserID: userID, CallerKind: string(kind), APIKey: s.app.key,
		Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second), Timezone: "UTC",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(ctx, &task, 0))
	s.T().Cleanup(func() { _ = s.store.ScheduledTasks.Delete(ctx, task.CustomerID, task.ID) })
	return task.ID
}

// transcriptOf is the Stream Chat channel the session's words were written to.
func (s *GuestsSuite) transcriptOf(sessionID string) string {
	var row store.AgentSession
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&row).Where("id = ?", sessionID).Scan(context.Background()))
	channel := transcriptChannel(row)
	_, kept := s.chat.Channel(channel)
	s.Require().True(kept, "the session wrote a transcript")
	return channel
}

// underTheName is an ended conversation an anonymous caller had that the row files under the
// name, in a channel the name's owner was never put in. An anonymous caller opening one under
// a name would put the name in its channel, so the row is moved under it afterwards.
func (s *GuestsSuite) underTheName(name string) string {
	talked := s.talkedAs(s.data.createAnonymous())
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentSession)(nil)).
		Set("user_id = ?", name).Where("id = ?", talked).Exec(context.Background())
	s.Require().NoError(err)
	s.Require().NotContains(s.chat.Members(s.transcriptOf(talked)), name)
	return talked
}

// A reserved id is never a guest's, so even the backend naming one is minted a new guest
// rather than a token for that id.
func (s *GuestsSuite) TestAReservedIDIsTakenAsNamingNoGuest() {
	for _, caller := range []*testClient{s.serverClient, s.data.createAnonymous()} {
		minted := s.mint(caller, GuestUserRequest{Id: pointerTo("!anon")})

		s.Contains(minted.Id, guestPrefix, string(caller.kind))
	}
}

// moveMemories runs a pass of every guest memory move due, as a router's sweep does.
// moveMemories runs sweeps, as the routers' do, until one ran a pass of the guest's move: the
// other suites of the package queue moves of their own, which a sweep may take first.
func (s *GuestsSuite) moveMemories(guest string) {
	s.sweepUntilPass(guest, context.Background)
}

// sweepUntilPass runs sweeps under the context each makes, until one claimed the guest's move.
func (s *GuestsSuite) sweepUntilPass(guest string, sweeping func() context.Context) {
	before, pending, err := s.store.GuestMemoryMoves.Pending(context.Background(), s.customerID(), guest)
	s.Require().NoError(err)
	if !pending {
		return
	}
	for range 50 {
		_, err := s.manager.MoveGuestMemories(sweeping())
		s.Require().NoError(err)
		after, still, err := s.store.GuestMemoryMoves.Pending(context.Background(), s.customerID(), guest)
		s.Require().NoError(err)
		if !still || after.Attempts != before.Attempts {
			return
		}
	}
	s.FailNow("no sweep ran a pass of the guest's move")
}

// movePending is whether a move of the guest's memories is still queued.
func (s *GuestsSuite) movePending(guest string) bool {
	_, pending, err := s.store.GuestMemoryMoves.Pending(context.Background(), s.customerID(), guest)
	s.Require().NoError(err)
	return pending
}

// ageMove makes the guest's move as old as age.
func (s *GuestsSuite) ageMove(guest string, age time.Duration) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE guest_memory_moves SET created_at = now() - make_interval(secs => ?) WHERE customer_id = ? AND guest_id = ?",
		age.Seconds(), s.customerID(), guest)
	s.Require().NoError(err)
}

// duringMoves runs do in every pass once it found the move held, before it copies, until the
// test ends.
func (s *GuestsSuite) duringMoves(do func()) {
	s.memories.mu.Lock()
	defer s.memories.mu.Unlock()
	s.memories.copying = do
	s.T().Cleanup(func() {
		s.memories.mu.Lock()
		defer s.memories.mu.Unlock()
		s.memories.copying = nil
	})
}

// failMoves has the memory store fail every move, as one out of quota does, until set back.
func (s *GuestsSuite) failMoves(fail bool) {
	s.memories.mu.Lock()
	defer s.memories.mu.Unlock()
	s.memories.moveFails = fail
	if fail {
		s.T().Cleanup(func() { s.failMoves(false) })
	}
}

// keepMemory is a memory a session of the suite's app left behind.
func (s *GuestsSuite) keepMemory(scope memory.Scope) {
	s.memories.mu.Lock()
	defer s.memories.mu.Unlock()
	s.memories.kept = append(s.memories.kept, scope)
}
