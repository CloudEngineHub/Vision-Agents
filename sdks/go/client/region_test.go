package client

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/agents-go/acceleration"
	"github.com/GetStream/agents-go/stream"
)

type regionSuite struct {
	suite.Suite
	httpClient *http.Client
	host       string
}

func TestRegionalClients(t *testing.T) {
	suite.Run(t, new(regionSuite))
}

func (s *regionSuite) SetupTest() {
	s.T().Setenv(stream.URLEnv, "")
	s.T().Setenv(stream.RegionEnv, "")
	s.T().Setenv(stream.CustomerEnv, "")
	s.T().Setenv(stream.APIKeyEnv, "test-key")
	s.T().Setenv(stream.APISecretEnv, "test-secret")
	s.host = "accelerate-us-east4.gcp.stream-io-api.com"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/settings/app", func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.host ||
			r.URL.Query().Get(stream.APIKeyParam) != "test-key" ||
			r.Header.Get(stream.AuthorizationHeader) == "" {
			http.Error(w, "expected an authenticated regional request", http.StatusUnauthorized)
			return
		}
		answer(w, http.StatusOK, acceleration.AppSettings{Stream: acceleration.StreamSettings{
			Tenancy: "app", WritesInto: "customer_app", ChannelType: "present", CallType: "present",
		}})
	})
	server := httptest.NewTLSServer(mux)
	s.T().Cleanup(server.Close)
	s.httpClient = server.Client()
	transport := s.httpClient.Transport.(*http.Transport)
	transport.TLSClientConfig.ServerName = "example.com"
	// Keep the regional URL and TLS request, but connect only to the test server.
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
}

func (s *regionSuite) readSettings(backend stream.Backend) {
	backend.HTTPClient = s.httpClient
	api, err := New(backend)
	s.Require().NoError(err)
	settings, err := api.Settings().App(s.T().Context())
	s.Require().NoError(err)
	s.Equal(acceleration.StreamWritesInto("customer_app"), settings.Stream.WritesInto)
}

func (s *regionSuite) TestTheDefaultClientReadsAppSettings() {
	s.host = "accelerate.gcp.stream-io-api.com"
	s.readSettings(stream.Backend{})
}

func (s *regionSuite) TestAnExplicitRegionReadsAppSettings() {
	s.readSettings(stream.Backend{Region: "us-east4"})
}

func (s *regionSuite) TestARegionFromTheEnvironmentReadsAppSettings() {
	s.T().Setenv(stream.RegionEnv, "us-east4")
	s.readSettings(stream.Backend{})
}

func (s *regionSuite) TestARegionsOwnURLWithATrailingSlashReadsAppSettings() {
	url, err := stream.RegionURL("us-east4")
	s.Require().NoError(err)
	s.readSettings(stream.Backend{Region: "us-east4", URL: url + "/"})
}

func (s *regionSuite) TestAConflictingURLAndRegionAreRefused() {
	_, err := New(stream.Backend{Region: "europe-west4", URL: stream.DefaultURL})
	s.Require().EqualError(err, "stream: set a URL or a region, not both")
}

func (s *regionSuite) TestAnInvalidRegionWithAURLIsRefused() {
	_, err := New(stream.Backend{Region: "us-east4.evil.com/x", URL: stream.DefaultURL})
	s.Require().EqualError(err, "stream: set a URL or a region, not both")
}

func (s *regionSuite) TestARegionalClientCanActForAUser() {
	api, err := New(stream.Backend{Region: "us-east4"})
	s.Require().NoError(err)
	user, err := api.SetUser("jean", "user-token")
	s.Require().NoError(err)
	s.Equal("https://accelerate-us-east4.gcp.stream-io-api.com", user.Backend().URL)
	s.Equal("jean", user.Backend().UserID)
	s.Equal("user-token", user.Backend().Token)
}

const (
	homeHost  = "accelerate.gcp.stream-io-api.com"
	regional  = "accelerate-us-east4.gcp.stream-io-api.com"
	otherHost = "accelerate-europe-west4.gcp.stream-io-api.com"
)

// seen is one request a stand-in router got: which host it was addressed to and what it said.
type seen struct{ Host, Method, Path, Body string }

// followSuite runs hosts that answer as the hosted router does for an app held to one region:
// a foreign edge refuses with a 403 wrong_region and names the right region in Stream-Region-URL.
type followSuite struct {
	suite.Suite
	httpClient *http.Client

	// app is the API key of the test's app.
	app string

	mu       sync.Mutex
	requests []seen
	hosts    map[string]http.HandlerFunc
}

func TestFollowingARegion(t *testing.T) {
	suite.Run(t, new(followSuite))
}

func (s *followSuite) SetupTest() {
	s.T().Setenv(stream.URLEnv, "")
	s.T().Setenv(stream.RegionEnv, "")
	s.T().Setenv(stream.CustomerEnv, "")
	s.newApp()
	s.T().Setenv(stream.APISecretEnv, "test-secret")
	s.requests = nil
	s.hosts = map[string]http.HandlerFunc{}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.requests = append(s.requests, seen{r.Host, r.Method, r.URL.Path, string(body)})
		handle := s.hosts[r.Host]
		s.mu.Unlock()
		if handle == nil {
			http.Error(w, "no router answers for "+r.Host, http.StatusBadGateway)
			return
		}
		handle(w, r)
	}))
	s.T().Cleanup(server.Close)
	s.httpClient = server.Client()
	transport := s.httpClient.Transport.(*http.Transport)
	transport.TLSClientConfig.ServerName = "example.com"
	// Every host name reaches the one test server, which tells them apart by the Host header.
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
}

func (s *followSuite) SetupSubTest() {
	s.newApp()
}

// newApp makes the test an app of its own, since a region is kept per app for the life of the
// process, runs with -count included.
func (s *followSuite) newApp() {
	s.app = s.T().Name() + "-" + rand.Text()
	s.T().Setenv(stream.APIKeyEnv, s.app)
}

func (s *followSuite) hostsSeen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	hosts := make([]string, len(s.requests))
	for i, request := range s.requests {
		hosts[i] = request.Host
	}
	return hosts
}

// refuse answers with an error of the given status and code, naming where the app is served
// unless region is empty.
func refuse(status int, code, region string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if region != "" {
			w.Header().Set(stream.RegionURLHeader, region)
		}
		answer(w, status, acceleration.ErrorResponse{Error: acceleration.ErrorDetail{
			Code: code, Message: "this app is served from another region",
		}})
	}
}

// refuseWith is the answer of a foreign edge: a 403 with the given code.
func refuseWith(code, region string) http.HandlerFunc {
	return refuse(http.StatusForbidden, code, region)
}

// withoutQuery is a socket URL without the ?api_key= that an authenticated backend adds, so a
// test compares only the router and the path.
func withoutQuery(raw string) string {
	before, _, _ := strings.Cut(raw, "?")
	return before
}

func serveSettings(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, acceleration.AppSettings{Stream: acceleration.StreamSettings{
		Tenancy: "app", WritesInto: "customer_app", ChannelType: "present", CallType: "present",
	}})
}

func (s *followSuite) client(backend stream.Backend) *Client {
	backend.HTTPClient = s.httpClient
	api, err := New(backend)
	s.Require().NoError(err)
	return api
}

// servesTheApp answers as serveSettings for a request that carries the app's ?api_key=, and
// refuses any other with a 401, as the router does.
func (s *followSuite) servesTheApp(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get(stream.APIKeyParam) != s.app {
		refuse(http.StatusUnauthorized, "unauthorized", "")(w, r)
		return
	}
	serveSettings(w, r)
}

func (s *followSuite) TestARefusalIsRetriedOnTheNamedRegionAndThatRegionIsKept() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = s.servesTheApp
	api := s.client(stream.Backend{})

	for range 2 {
		settings, err := api.Settings().App(s.T().Context())
		s.Require().NoError(err)
		s.Equal(acceleration.StreamWritesInto("customer_app"), settings.Stream.WritesInto)
	}

	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen())
	s.Equal("wss://"+otherHost+"/v1/stream", withoutQuery(api.Backend().SocketURL("/v1/stream")))
}

// The router's answer is written out here as it goes over the wire, so a change to the header
// name or the code the SDK reads fails this test.
func (s *followSuite) TestTheRoutersWrongRegionAnswerOnTheWireIsFollowed() {
	s.hosts[homeHost] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Stream-Region-URL", "https://"+otherHost)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"type":"permission","code":"wrong_region","message":"send it to its own region"}}`))
	}
	s.hosts[otherHost] = serveSettings

	_, err := s.client(stream.Backend{}).Settings().App(s.T().Context())

	s.Require().NoError(err)
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
}

func (s *followSuite) TestAClientMadeFromTheOneThatWasSentThereStartsThere() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})
	held, err := api.Backend().Client()
	s.Require().NoError(err)
	user, err := api.SetUser("jean", "user-token")
	s.Require().NoError(err)

	_, err = api.Settings().App(s.T().Context())
	s.Require().NoError(err)
	_, err = user.Settings().App(s.T().Context())
	s.Require().NoError(err)
	// A generated client built before the move is sent there too.
	_, err = held.GetAppSettingsWithResponse(s.T().Context())
	s.Require().NoError(err)

	s.Equal([]string{homeHost, otherHost, otherHost, otherHost}, s.hostsSeen())
}

func (s *followSuite) TestARequestWithABodyIsSentAgainWithTheSameBody() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, acceleration.Limit{Id: 7})
	}
	api := s.client(stream.Backend{})

	limit, err := api.SpendLimits().Create(s.T().Context(), Limit{Subject: Organization, Interval: Monthly, Amount: 20 * Dollar})
	s.Require().NoError(err)

	s.Equal(int64(7), limit.Id)
	s.Require().Len(s.requests, 2)
	s.NotEmpty(s.requests[0].Body)
	s.Equal(seen{otherHost, http.MethodPost, "/v1/spend/limits", s.requests[0].Body}, s.requests[1])
}

func (s *followSuite) TestABodyThatCannotBeReadAgainIsNotSentAgain() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	backend := stream.Backend{HTTPClient: s.httpClient}
	generated, err := backend.Client()
	s.Require().NoError(err)

	// An io.NopCloser hides the reader's length from the request, so it has no GetBody.
	sent, err := generated.CreateLimitWithBodyWithResponse(s.T().Context(), "application/json",
		io.NopCloser(strings.NewReader("{}")))
	s.Require().NoError(err)

	s.Equal(http.StatusForbidden, sent.StatusCode())
	s.Equal([]string{homeHost}, s.hostsSeen())
}

// returnedUntouched calls the default host, which answers with answers, and checks that the
// answer comes back as the error with its status and nothing is sent anywhere else.
func (s *followSuite) returnedUntouched(answers http.HandlerFunc, status int) {
	s.hosts[homeHost] = answers
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})

	_, err := api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(status, refused.Status)
	s.Equal([]string{homeHost}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestA401IsNotFollowed() {
	s.returnedUntouched(refuse(http.StatusUnauthorized, stream.WrongRegionCode, "https://"+otherHost), http.StatusUnauthorized)
}

func (s *followSuite) TestAnother403IsNotFollowed() {
	s.returnedUntouched(refuseWith("forbidden", "https://"+otherHost), http.StatusForbidden)
}

func (s *followSuite) TestAWrongRegionWithNoURLIsNotFollowed() {
	s.returnedUntouched(refuseWith(stream.WrongRegionCode, ""), http.StatusForbidden)
}

func (s *followSuite) TestAWrongRegionWithA400IsNotFollowed() {
	s.returnedUntouched(refuse(http.StatusBadRequest, stream.WrongRegionCode, "https://"+otherHost), http.StatusBadRequest)
}

func (s *followSuite) TestACodeThatOnlyStartsWithWrongRegionIsNotFollowed() {
	s.returnedUntouched(refuseWith(stream.WrongRegionCode+"_pending", "https://"+otherHost), http.StatusForbidden)
}

func (s *followSuite) TestA403WithNoEnvelopeIsNotFollowed() {
	s.returnedUntouched(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(stream.RegionURLHeader, "https://"+otherHost)
		http.Error(w, "forbidden", http.StatusForbidden)
	}, http.StatusForbidden)
}

func (s *followSuite) TestAWrongRegionBodyIsStillReadableWhenItIsNotFollowed() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://accelerate-europe-west4.evil.example")
	api := s.client(stream.Backend{})

	_, err := api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(stream.WrongRegionCode, refused.Code)
	s.Equal("this app is served from another region", refused.Message)
}

func (s *followSuite) TestAURLThatIsNotARegionOfTheHostAskedIsNotFollowed() {
	for _, named := range []string{
		"https://accelerate-europe-west4.evil.example",
		"https://accelerate-europe-west4.gcp.stream-io-api.com.evil.example",
		"https://evil.example/accelerate-europe-west4.gcp.stream-io-api.com",
		"http://" + otherHost,
		"https://" + otherHost + "/v1/settings/app",
		"https://" + otherHost + "?x=1",
		"https://" + otherHost + ":8443",
		"https://accelerate-europe-west4",
		"https://user@" + otherHost,
		"https://evil." + hostedDomain(),
		"https://accelerate." + hostedDomain(),
		"https://accelerate-Europe." + hostedDomain(),
		"https://accelerate-europe-west4-x." + hostedDomain(),
		otherHost,
		"//" + otherHost,
	} {
		s.Run(named, func() {
			s.requests = nil
			s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, named)
			api := s.client(stream.Backend{})

			_, err := api.Settings().App(s.T().Context())

			var refused *stream.RouterError
			s.Require().ErrorAs(err, &refused)
			s.Equal(stream.WrongRegionCode, refused.Code)
			s.Equal([]string{homeHost}, s.hostsSeen())
		})
	}
}

func hostedDomain() string { return strings.TrimPrefix(homeHost, "accelerate.") }

func (s *followSuite) TestAURLWithATrailingSlashIsFollowed() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost+"/")
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})

	_, err := api.Settings().App(s.T().Context())

	s.Require().NoError(err)
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
}

func (s *followSuite) TestASecondWrongRegionIsReturnedAndNothingIsKept() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = refuseWith(stream.WrongRegionCode, "https://"+regional)
	api := s.client(stream.Backend{})

	for range 2 {
		_, err := api.Settings().App(s.T().Context())
		var refused *stream.RouterError
		s.Require().ErrorAs(err, &refused)
		s.Equal(stream.WrongRegionCode, refused.Code)
	}

	// Each call goes to its own host and then once to the host it was sent to, and neither
	// answer moves the client.
	s.Equal([]string{homeHost, otherHost, homeHost, otherHost}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

// refusedTwiceAfterAMove calls the default host twice. It sends the app to another region, which
// answers with second, a wrong_region of its own; each call must get that back and keep nothing.
func (s *followSuite) refusedTwiceAfterAMove(second http.HandlerFunc) {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = second
	api := s.client(stream.Backend{})

	for range 2 {
		_, err := api.Settings().App(s.T().Context())
		var refused *stream.RouterError
		s.Require().ErrorAs(err, &refused)
		s.Equal(stream.WrongRegionCode, refused.Code)
	}

	s.Equal([]string{homeHost, otherHost, homeHost, otherHost}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestASecondWrongRegionWithNoURLKeepsNothing() {
	s.refusedTwiceAfterAMove(refuseWith(stream.WrongRegionCode, ""))
}

func (s *followSuite) TestASecondWrongRegionNamingItselfKeepsNothing() {
	s.refusedTwiceAfterAMove(refuseWith(stream.WrongRegionCode, "https://"+otherHost))
}

func (s *followSuite) TestASecondWrongRegionNamingAURLOffTheDomainKeepsNothing() {
	s.refusedTwiceAfterAMove(refuseWith(stream.WrongRegionCode, "https://accelerate-us-east4.example.com"))
}

func (s *followSuite) TestAKeptRegionThatSendsTheAppOnMovesItToTheNextRegion() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})
	_, err := api.Settings().App(s.T().Context())
	s.Require().NoError(err)

	s.mu.Lock()
	s.hosts[otherHost] = refuseWith(stream.WrongRegionCode, "https://"+regional)
	s.hosts[regional] = serveSettings
	s.mu.Unlock()
	for range 2 {
		_, err = api.Settings().App(s.T().Context())
		s.Require().NoError(err)
	}

	s.Equal([]string{homeHost, otherHost, otherHost, regional, regional}, s.hostsSeen())
	s.Equal("wss://"+regional+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

// refusedTwiceOnRegion calls a backend that is set to a region twice. The regional host refuses
// the app, and both calls must reach it and get the 403 back, not follow it.
func (s *followSuite) refusedTwiceOnRegion(backend stream.Backend) {
	s.hosts[regional] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(backend)

	for range 2 {
		_, err := api.Settings().App(s.T().Context())
		var refused *stream.RouterError
		s.Require().ErrorAs(err, &refused)
		s.Equal(stream.WrongRegionCode, refused.Code)
	}

	s.Equal([]string{regional, regional}, s.hostsSeen())
	s.Equal("wss://"+regional+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestABackendSetToARegionIsNotMoved() {
	s.refusedTwiceOnRegion(stream.Backend{Region: "us-east4"})
}

func (s *followSuite) TestABackendSetToARegionURLIsNotMoved() {
	regionURL, err := stream.RegionURL("us-east4")
	s.Require().NoError(err)

	s.refusedTwiceOnRegion(stream.Backend{URL: regionURL})
}

func (s *followSuite) TestABackendWhoseRegionIsInTheEnvironmentIsNotMoved() {
	s.T().Setenv(stream.RegionEnv, "us-east4")

	s.refusedTwiceOnRegion(stream.Backend{})
}

func (s *followSuite) TestAFailureOfTheRetryIsTheFailureReturned() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = refuse(http.StatusUnauthorized, "unauthenticated", "")
	api := s.client(stream.Backend{})

	_, err := api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(http.StatusUnauthorized, refused.Status)
	// The region was right even though the credential was not, so the next call goes there.
	s.Equal("wss://"+otherHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestCallsAtTheSameTimeAllEndUpOnTheNamedRegion() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})

	var group sync.WaitGroup
	// Add and Done rather than WaitGroup.Go, which is Go 1.25: the SDK supports Go 1.24.
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := api.Settings().App(context.WithoutCancel(s.T().Context()))
			s.NoError(err)
		}()
	}
	group.Wait()
	_, err := api.Settings().App(s.T().Context())

	s.Require().NoError(err)
	s.Equal(otherHost, s.hostsSeen()[len(s.requests)-1])
}

func (s *followSuite) TestAHostThatIsNotARouterOfTheHostedDomainIsNotFollowed() {
	s.hosts["router.example.com"] = refuseWith(stream.WrongRegionCode, "https://accelerate-europe-west4.example.com")
	s.hosts["accelerate-europe-west4.example.com"] = serveSettings
	api := s.client(stream.Backend{URL: "https://router.example.com", APIKey: "test-key", APISecret: "test-secret"})

	_, err := api.Settings().App(s.T().Context())

	s.Require().Error(err)
	s.Equal([]string{"router.example.com"}, s.hostsSeen())
}

// refusedOnCustomHost calls a custom host that refuses the app and names region as its regional
// URL. The call must stop at the custom host and get the 403 back.
func (s *followSuite) refusedOnCustomHost(region string) {
	s.hosts["accelerate.example.com"] = refuseWith(stream.WrongRegionCode, region)
	s.hosts["accelerate-europe-west4.example.com"] = serveSettings
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{URL: "https://accelerate.example.com"})

	_, err := api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(stream.WrongRegionCode, refused.Code)
	s.Equal([]string{"accelerate.example.com"}, s.hostsSeen())
}

func (s *followSuite) TestACustomHostNamingARegionOfTheHostedDomainIsNotMoved() {
	s.refusedOnCustomHost("https://" + otherHost)
}

func (s *followSuite) TestACustomHostNamingARegionOnItsOwnDomainIsNotMoved() {
	s.refusedOnCustomHost("https://accelerate-europe-west4.example.com")
}

// The default host over plain http is not DefaultURL, so its token is never sent on, over
// http or https.
func (s *followSuite) TestTheDefaultHostOverPlainHTTPIsNotMoved() {
	s.hosts[otherHost] = serveSettings
	var plainRequests atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainRequests.Add(1)
		refuseWith(stream.WrongRegionCode, "https://"+otherHost)(w, r)
	}))
	s.T().Cleanup(plain.Close)
	transport := s.httpClient.Transport.(*http.Transport).Clone()
	tlsDial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if strings.HasSuffix(address, ":80") {
			return (&net.Dialer{}).DialContext(ctx, network, plain.Listener.Addr().String())
		}
		return tlsDial(ctx, network, address)
	}
	api, err := New(stream.Backend{URL: "http://" + homeHost, HTTPClient: &http.Client{Transport: transport}})
	s.Require().NoError(err)

	_, err = api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(stream.WrongRegionCode, refused.Code)
	s.Equal(int32(1), plainRequests.Load())
	s.Empty(s.hostsSeen())
}

// failingHost resets every connection to one host and passes the others on to the test server.
type failingHost struct {
	http.RoundTripper
	host string
}

func (f failingHost) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Host == f.host {
		return nil, errors.New("connection reset")
	}
	return f.RoundTripper.RoundTrip(request)
}

// unreachable calls the default host, which sends the app to another region, while every
// connection to failing is reset. The reset must be the error returned, and nothing is kept.
func (s *followSuite) unreachable(failing string) {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api, err := New(stream.Backend{HTTPClient: &http.Client{Transport: failingHost{s.httpClient.Transport, failing}}})
	s.Require().NoError(err)

	_, err = api.Settings().App(s.T().Context())

	s.ErrorContains(err, "connection reset")
	s.Equal("wss://"+homeHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestAFailureToReachTheDefaultHostIsTheErrorReturned() {
	s.unreachable(homeHost)
}

func (s *followSuite) TestAFailureToReachTheNamedRegionIsTheErrorReturned() {
	s.unreachable(otherHost)
}

// closeCounting counts the answers it hands on and how many of their bodies were closed.
type closeCounting struct {
	http.RoundTripper
	answered, closed *atomic.Int32
}

func (c closeCounting) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := c.RoundTripper.RoundTrip(request)
	if err == nil {
		c.answered.Add(1)
		response.Body = countedBody{response.Body, c.closed}
	}
	return response, err
}

type countedBody struct {
	io.ReadCloser
	closed *atomic.Int32
}

func (c countedBody) Close() error {
	c.closed.Add(1)
	return c.ReadCloser.Close()
}

// A 403 that is not sent as JSON reaches the follower unread, so the follower must close it.
func (s *followSuite) TestTheRefusedAnswerIsClosedBeforeTheRequestIsSentAgain() {
	s.hosts[homeHost] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(stream.RegionURLHeader, "https://"+otherHost)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"wrong_region"}}`))
	}
	s.hosts[otherHost] = serveSettings
	var answered, closed atomic.Int32
	api, err := New(stream.Backend{HTTPClient: &http.Client{Transport: closeCounting{s.httpClient.Transport, &answered, &closed}}})
	s.Require().NoError(err)

	_, err = api.Settings().App(s.T().Context())

	s.Require().NoError(err)
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
	s.Equal(int32(2), answered.Load())
	s.Equal(int32(2), closed.Load())
}

func (s *followSuite) doer(backend stream.Backend) acceleration.HttpRequestDoer {
	backend.HTTPClient = s.httpClient
	generated, err := backend.Client()
	s.Require().NoError(err)
	return generated.ClientInterface.(*acceleration.Client).Client
}

func (s *followSuite) TestABodyIsSentAgainOnlyWhenItCanBeRead() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	noBody, err := http.NewRequestWithContext(s.T().Context(), http.MethodGet, "https://"+homeHost+"/x", nil)
	s.Require().NoError(err)
	noBody.Body = http.NoBody
	noBody.GetBody = nil
	broken, err := http.NewRequestWithContext(s.T().Context(), http.MethodPost, "https://"+homeHost+"/x", strings.NewReader("{}"))
	s.Require().NoError(err)
	broken.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("gone") }

	retried, err := s.doer(stream.Backend{}).Do(noBody)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, retried.StatusCode)
	_ = retried.Body.Close()
	kept, err := s.doer(stream.Backend{APIKey: s.app + "-another", APISecret: "test-secret"}).Do(broken)
	s.Require().NoError(err)
	s.Equal(http.StatusForbidden, kept.StatusCode)
	_ = kept.Body.Close()

	s.Equal([]string{homeHost, otherHost, homeHost}, s.hostsSeen())
}

func (s *followSuite) TestABackendThatIsNeverResolvedKeepsTheRegion() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	// As agents.New builds it: a pipeline holds the Backend as given and resolves it per use.
	pipeline := stream.Accelerated(stream.Config{Backend: stream.Backend{HTTPClient: s.httpClient}})

	for range 2 {
		backend, err := pipeline.Backend()
		s.Require().NoError(err)
		generated, err := backend.Client()
		s.Require().NoError(err)
		_, err = generated.GetAppSettingsWithResponse(s.T().Context())
		s.Require().NoError(err)
	}

	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen())
	backend, err := pipeline.Backend()
	s.Require().NoError(err)
	s.Equal("wss://"+otherHost+"/x", withoutQuery(backend.SocketURL("/x")))
}

func (s *followSuite) TestACopyForAnotherAppOrRouterStartsAtItsOwnURL() {
	s.hosts[homeHost] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(stream.APIKeyParam) == s.app {
			refuseWith(stream.WrongRegionCode, "https://"+otherHost)(w, r)
			return
		}
		serveSettings(w, r)
	}
	s.hosts[otherHost] = serveSettings
	s.hosts["router.example.com"] = serveSettings
	api := s.client(stream.Backend{})
	_, err := api.Settings().App(s.T().Context())
	s.Require().NoError(err)

	anotherApp := api.Backend()
	anotherApp.APIKey = s.app + "-another"
	_, err = s.client(anotherApp).Settings().App(s.T().Context())
	s.Require().NoError(err)
	anotherRouter := api.Backend()
	anotherRouter.URL = "https://router.example.com"
	_, err = s.client(anotherRouter).Settings().App(s.T().Context())
	s.Require().NoError(err)

	s.Equal([]string{homeHost, otherHost, homeHost, "router.example.com"}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", withoutQuery(anotherApp.SocketURL("/x")))
	s.Equal("wss://router.example.com/x", withoutQuery(anotherRouter.SocketURL("/x")))
	s.Equal("wss://"+otherHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestAKeptRegionThatNamesItselfIsNotSentTheRequestTwice() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})
	_, err := api.Settings().App(s.T().Context())
	s.Require().NoError(err)

	s.mu.Lock()
	s.hosts[otherHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.mu.Unlock()
	_, err = api.Settings().App(s.T().Context())

	var refused *stream.RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(stream.WrongRegionCode, refused.Code)
	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen())
}

func (s *followSuite) TestACodePastTheReadLimitIsNotFollowed() {
	s.hosts[homeHost] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(stream.RegionURLHeader, "https://"+otherHost)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(strings.Repeat(" ", 64<<10) + `{"error":{"code":"wrong_region"}}`))
	}
	s.hosts[otherHost] = serveSettings

	_, err := s.client(stream.Backend{}).Settings().App(s.T().Context())

	s.Require().Error(err)
	s.Equal([]string{homeHost}, s.hostsSeen())
}

func (s *followSuite) TestAWrongRegionOnAConnectionsProxyIsSentAgainToTheNamedRegion() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, map[string]string{"id": "issue-1"})
	}
	api := s.client(stream.Backend{})
	generated, err := api.Backend().Client()
	s.Require().NoError(err)

	sent, err := generated.ProxyConnectionPostWithBodyWithResponse(s.T().Context(), "c1", "issues",
		"application/json", strings.NewReader(`{"title":"x"}`))

	s.Require().NoError(err)
	s.Equal(http.StatusCreated, sent.StatusCode())
	s.Equal([]seen{
		{homeHost, http.MethodPost, "/v1/agents/connections/c1/proxy/issues", `{"title":"x"}`},
		{otherHost, http.MethodPost, "/v1/agents/connections/c1/proxy/issues", `{"title":"x"}`},
	}, s.requests)
	s.Equal("wss://"+otherHost+"/x", withoutQuery(api.Backend().SocketURL("/x")))
}

func (s *followSuite) TestACallToAConnectionsProxyGoesToTheKeptRegion() {
	s.hosts[homeHost] = refuseWith(stream.WrongRegionCode, "https://"+otherHost)
	s.hosts[otherHost] = serveSettings
	api := s.client(stream.Backend{})
	_, err := api.Settings().App(s.T().Context())
	s.Require().NoError(err)
	generated, err := api.Backend().Client()
	s.Require().NoError(err)

	_, err = generated.ProxyConnectionGetWithResponse(s.T().Context(), "c1", "issues")
	s.Require().NoError(err)

	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen())
	s.Equal("/v1/agents/connections/c1/proxy/issues", s.requests[2].Path)
}
