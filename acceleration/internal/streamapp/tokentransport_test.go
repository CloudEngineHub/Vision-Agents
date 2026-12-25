//go:build integration

package streamapp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/golang-jwt/jwt/v5"
)

// rotatingApp is a Stream app whose secret can be rotated: Stream, which takes only a token signed
// with the secret of now, and the gateway, which mints with the secret it knows.
type rotatingApp struct {
	stream, gateway *httptest.Server
	clock           *clock

	mu sync.Mutex
	// secret is what Stream checks with, and known what the gateway signs with.
	secret, known string
	// key is the API key that Stream takes a token with.
	key  string
	down bool
	// mints is how often the gateway was asked, and names each token it mints, so no two are equal
	// unless same holds one to hand out again.
	mints  int
	same   string
	bodies []string
}

func (s *StoredSuite) rotatingApp() *rotatingApp {
	a := &rotatingApp{clock: s.clock, secret: "first-secret", known: "first-secret", key: forwardedKey}
	a.stream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		defer a.mu.Unlock()
		_, err := jwt.Parse(r.Header.Get("Authorization"), func(*jwt.Token) (any, error) { return []byte(a.secret), nil },
			jwt.WithTimeFunc(a.clock.Now))
		if err != nil || r.URL.Query().Get("api_key") != a.key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":5,"message":"Token signature is invalid","StatusCode":401}`))
			return
		}
		a.bodies = append(a.bodies, string(body))
		_, _ = w.Write([]byte(`{}`))
	}))
	s.T().Cleanup(a.stream.Close)
	a.gateway = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.mints++
		if a.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		token, expires := a.same, a.clock.Now().Add(24*time.Hour)
		if token == "" {
			token = a.signed(a.known, expires)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"api_key": forwardedKey, "token": token, "expires_at": expires})
	}))
	s.T().Cleanup(a.gateway.Close)
	return a
}

func (a *rotatingApp) signed(secret string, expires time.Time) string {
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"exp": expires.Unix(), "jti": strconv.Itoa(a.mints)}).SignedString([]byte(secret))
	if err != nil {
		panic(err)
	}
	return token
}

// rotate changes the app's secret, a minute after whatever came before.
func (a *rotatingApp) rotate(secret string) {
	a.clock.Advance(time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.secret, a.known = secret, secret
}

func (a *rotatingApp) set(change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change()
}

func (a *rotatingApp) asked() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mints
}

// rotatingReplica is a router replica of its own over the suite's store.
func (s *StoredSuite) rotatingReplica(app *rotatingApp) *Clients {
	mint, err := NewMint(app.gateway.URL, gatewayBearer)
	s.Require().NoError(err)
	forwarded, err := NewForwarded(ForwardedOptions{
		Store: s.store, Sealer: s.sealer, Mint: mint, BaseURL: app.stream.URL, Now: s.clock.Now,
	})
	s.Require().NoError(err)
	return NewClients(s.forwardedSource(forwarded), ClientsOptions{Now: s.clock.Now})
}

func (s *StoredSuite) bound(clients *Clients) Bound {
	bound, err := clients.For(s.ctx, s.customer)
	s.Require().NoError(err)
	return bound
}

func (s *StoredSuite) call(bound Bound) error {
	_, err := bound.Client.GetApp(s.ctx, &getstream.GetAppRequest{})
	return err
}

func (s *StoredSuite) TestACallAfterTheSecretWasRotatedIsMadeWithANewToken() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	s.Require().NoError(s.call(s.bound(clients)))
	app.rotate("second-secret")

	_, err := s.bound(clients).Client.UpdateUsers(s.ctx, &getstream.UpdateUsersRequest{
		Users: map[string]getstream.UserRequest{"user-1": {ID: "user-1"}},
	})

	s.Require().NoError(err)
	s.Contains(app.bodies[len(app.bodies)-1], "user-1", "the whole request is sent again")
	s.Require().NoError(s.call(s.bound(clients)))
	s.Equal(2, app.asked(), "one token at the start and one after the rotation")
}

func (s *StoredSuite) TestASessionThatKeepsItsClientActsAfterEachRotation() {
	app := s.rotatingApp()
	kept := s.bound(s.rotatingReplica(app))

	for _, secret := range []string{"second-secret", "third-secret"} {
		app.rotate(secret)
		s.NoError(s.call(kept))
		s.NoError(s.call(kept))
	}

	s.Equal(3, app.asked())
}

func (s *StoredSuite) TestASessionThatKeepsItsClientActsAfterItsTokenExpired() {
	app := s.rotatingApp()
	kept := s.bound(s.rotatingReplica(app))
	s.clock.Advance(25 * time.Hour)

	s.NoError(s.call(kept))
}

func (s *StoredSuite) TestCallsRefusedAtTheSameTimeAllWork() {
	app := s.rotatingApp()
	bound := s.bound(s.rotatingReplica(app))
	app.rotate("second-secret")

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { s.NoError(s.call(bound)) })
	}
	wg.Wait()
}

func (s *StoredSuite) TestAReplicaTakesTheTokenAnotherReplicaReplacedTheRefusedOneWith() {
	app := s.rotatingApp()
	one, other := s.rotatingReplica(app), s.rotatingReplica(app)
	s.Require().NoError(s.call(s.bound(one)))
	s.Require().NoError(s.call(s.bound(other)))
	app.rotate("second-secret")
	s.Require().NoError(s.call(s.bound(one)))
	asked := app.asked()

	s.NoError(s.call(s.bound(other)))

	s.Equal(asked, app.asked(), "the store holds the new token")
}

// The store keeps the token that expires last. Catches a replica that goes back to the refused one
// because the store did not keep the one that replaced it.
func (s *StoredSuite) TestATokenTheStoreDidNotKeepStillReplacesTheRefusedOne() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	_, err := s.forwarded(nil).Keep(s.ctx, s.customer, forwardedKey, app.signed("first-secret", s.clock.Now().Add(48*time.Hour)))
	s.Require().NoError(err)
	s.Require().NoError(s.call(s.bound(clients)))
	app.rotate("second-secret")

	refused := s.bound(clients).Identity.Token
	s.NoError(s.call(s.bound(clients)))
	s.NotEqual(refused.Reveal(), s.bound(clients).Identity.Token.Reveal(), "the next use does not wait for identityTTL")
	s.clock.Advance(identityTTL + time.Second)

	s.NotEqual(refused.Reveal(), s.bound(clients).Identity.Token.Reveal())
	s.NoError(s.call(s.bound(clients)))
	s.Equal(1, app.asked())

	app.rotate("third-secret")
	s.NoError(s.call(s.bound(clients)), "the store still holds the token of the first secret")
	s.Equal(2, app.asked())
}

// Catches a replica that goes back to the refused token, which the store still holds, when the one
// that replaced it is about to expire.
func (s *StoredSuite) TestTheTokenThatReplacedARefusedOneIsUsedUntilItExpires() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	_, err := s.forwarded(nil).Keep(s.ctx, s.customer, forwardedKey, app.signed("first-secret", s.clock.Now().Add(48*time.Hour)))
	s.Require().NoError(err)
	s.Require().NoError(s.call(s.bound(clients)))
	app.rotate("second-secret")
	s.Require().NoError(s.call(s.bound(clients)))
	app.set(func() { app.down = true })
	s.clock.Advance(24*time.Hour - refreshBefore/2)

	s.NoError(s.call(s.bound(clients)))

	app.set(func() { app.down = false })
	s.clock.Advance(refusalWindow + time.Second)
	asked := app.asked()
	for range 2 {
		s.NoError(s.call(s.bound(clients)))
		s.clock.Advance(identityTTL + time.Second)
	}
	s.Equal(asked+1, app.asked(), "the refreshed token is held, though the store keeps the refused one")
}

// An app can have several keys, and the token that replaces a refused one can go with another key.
func (s *StoredSuite) TestATokenOfAnotherKeyIsSentWithThatKey() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	bound := s.bound(clients)
	app.rotate("second-secret")
	app.set(func() { app.key = "another-key" })
	_, err := s.forwarded(nil).Keep(s.ctx, s.customer, "another-key", app.signed("second-secret", s.clock.Now().Add(48*time.Hour)))
	s.Require().NoError(err)

	s.NoError(s.call(bound))
}

func (s *StoredSuite) TestARedirectToAnotherHostDoesNotGetTheToken() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	var got []*http.Request
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	// net/http treats two ports of one address as one host.
	elsewhere := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	redirecting := httptest.NewServer(http.RedirectHandler(elsewhere, http.StatusTemporaryRedirect))
	defer redirecting.Close()
	request, err := http.NewRequestWithContext(s.ctx, http.MethodGet, redirecting.URL, http.NoBody)
	s.Require().NoError(err)
	asked := app.asked()

	response, err := clients.withToken(s.bound(clients).Identity).Do(request)

	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Require().Len(got, 1)
	s.Empty(got[0].Header.Get("Authorization"))
	s.Empty(got[0].URL.Query().Get("api_key"))
	s.Equal(asked+1, app.asked(), "only the first token was asked for")
}

func (s *StoredSuite) TestAGatewayThatIsDownIsAskedOnceAWindowToReplaceARefusedToken() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	s.Require().NoError(s.call(s.bound(clients)))
	app.rotate("second-secret")
	app.set(func() { app.down = true })

	for range 3 {
		s.True(Refused(s.call(s.bound(clients))), "Stream's refusal is the error")
	}
	s.Equal(2, app.asked())

	app.set(func() { app.down = false })
	s.clock.Advance(refusalWindow + time.Second)
	s.NoError(s.call(s.bound(clients)))
}

func (s *StoredSuite) TestAGatewayThatMintsTheRefusedTokenAgainIsAskedOnceAWindow() {
	app := s.rotatingApp()
	app.same = app.signed("wrong-secret", s.clock.Now().Add(24*time.Hour))
	clients := s.rotatingReplica(app)

	for range 3 {
		s.True(Refused(s.call(s.bound(clients))))
	}
	s.Equal(2, app.asked(), "one for the first token and one to replace it")

	s.clock.Advance(refusalWindow + time.Second)
	s.True(Refused(s.call(s.bound(clients))))
	s.Equal(3, app.asked())
}

func (s *StoredSuite) TestAGatewayWhoseEveryTokenIsRefusedIsAskedOnceAWindow() {
	app := s.rotatingApp()
	app.known = "wrong-secret"
	clients := s.rotatingReplica(app)

	for range 5 {
		s.True(Refused(s.call(s.bound(clients))))
	}

	s.Equal(2, app.asked(), "one for the first token and one to replace it")
}

func (s *StoredSuite) TestARequestWhoseBodyCannotBeSentAgainIsRefusedAndTheNextWorks() {
	app := s.rotatingApp()
	clients := s.rotatingReplica(app)
	bound := s.bound(clients)
	app.rotate("second-secret")
	client := clients.withToken(bound.Identity)
	post := func() int {
		request, err := http.NewRequestWithContext(s.ctx, http.MethodPost, app.stream.URL+"?api_key="+forwardedKey,
			io.MultiReader(strings.NewReader("read once")))
		s.Require().NoError(err)
		response, err := client.Do(request)
		s.Require().NoError(err)
		s.Require().NoError(response.Body.Close())
		return response.StatusCode
	}

	s.Equal([]int{http.StatusUnauthorized, http.StatusOK}, []int{post(), post()})
	s.Equal([]string{"read once"}, app.bodies)
}
