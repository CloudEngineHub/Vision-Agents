package stream

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Agents/sdks/go/acceleration"
)

var (
	homeHost   = strings.TrimPrefix(DefaultURL, httpsPrefix)
	otherHost  = regionLabel + "europe-west4." + hostedDomain
	thirdHost  = regionLabel + "us-east4." + hostedDomain
	otherURL   = httpsPrefix + otherHost
	thirdURL   = httpsPrefix + thirdHost
	unresolved = "router.invalid"
)

// SocketRegionSuite opens sockets against hosts that answer as the hosted router does for an
// app held to one region: a foreign edge refuses the handshake with a 403 wrong_region and
// names the right region in Stream-Region-URL. Every host name reaches one test server.
type SocketRegionSuite struct {
	suite.Suite
	httpClient *http.Client
	// app is the API key of the test's app, its own since a region is kept per app.
	app string

	mu    sync.Mutex
	seen  []string
	hosts map[string]http.Handler
	// unreachable is a host every connection to fails, as a region that is down.
	unreachable string
}

func TestSocketRegionSuite(t *testing.T) {
	suite.Run(t, new(SocketRegionSuite))
}

func (s *SocketRegionSuite) SetupTest() {
	s.T().Setenv(URLEnv, "")
	s.T().Setenv(RegionEnv, "")
	s.T().Setenv(CustomerEnv, "")
	s.app = s.T().Name() + "-" + rand.Text()
	s.seen = nil
	s.hosts = map[string]http.Handler{}
	s.unreachable = ""

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.seen = append(s.seen, r.Host)
		handler := s.hosts[r.Host]
		s.mu.Unlock()
		if handler == nil {
			http.Error(w, "no router answers for "+r.Host, http.StatusBadGateway)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	s.T().Cleanup(server.Close)
	s.httpClient = server.Client()
	transport := s.httpClient.Transport.(*http.Transport)
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		s.mu.Lock()
		unreachable := s.unreachable
		s.mu.Unlock()
		if unreachable != "" && strings.HasPrefix(address, unreachable+":") {
			return nil, errors.New("connection refused")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	s.T().Cleanup(func() {
		keptRegions.mu.Lock()
		defer keptRegions.mu.Unlock()
		delete(keptRegions.urls, regionKey{DefaultURL, s.app})
	})
}

func (s *SocketRegionSuite) serve(host string, handler http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts[host] = handler
}

func (s *SocketRegionSuite) hostsSeen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

// backend is the test's app on the default URL.
func (s *SocketRegionSuite) backend() Backend {
	return Backend{APIKey: s.app, APISecret: "test-secret", HTTPClient: s.httpClient}
}

// socketURL is where the next socket of the app opens, without the ?api_key= it carries.
func (s *SocketRegionSuite) socketURL() string {
	resolved, err := s.backend().Resolve()
	s.Require().NoError(err)
	address, _, _ := strings.Cut(resolved.SocketURL("/x"), "?")
	return address
}

// refuse answers a handshake with an error of the given status and code, naming where the app
// is served unless named is empty.
func refuse(status int, code, named string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if named != "" {
			w.Header().Set(RegionURLHeader, named)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(acceleration.ErrorResponse{Error: acceleration.ErrorDetail{
			Code: code, Message: "this app takes requests only through its own region",
		}})
	}
}

func wrongRegion(named string) http.HandlerFunc {
	return refuse(http.StatusForbidden, WrongRegionCode, named)
}

// started is a modality socket that hands on the frame it was opened with.
func started(opened chan<- Frame) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		connection, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		var frame Frame
		if connection.ReadJSON(&frame) == nil {
			opened <- frame
		}
		_, _, _ = connection.ReadMessage()
	}
}

// transcribe opens a transcription socket for backend and closes it at the end of the test.
func (s *SocketRegionSuite) transcribe(backend Backend) error {
	transcriber, err := Router{Config: "healthcare", Backend: backend}.STT().Realtime(s.T().Context(), nil)
	if err == nil {
		s.T().Cleanup(func() { _ = transcriber.Close() })
	}
	return err
}

func (s *SocketRegionSuite) requireRefused(err error, status int, code string) {
	var refused *RouterError
	s.Require().ErrorAs(err, &refused)
	s.Equal(status, refused.Status)
	s.Equal(code, refused.Code)
}

func (s *SocketRegionSuite) TestADispatchWorkerSentToAnotherRegionTakesWorkThere() {
	s.serve(homeHost, wrongRegion(otherURL))
	worker := newPool(s.T(), func(connection *websocket.Conn) {
		_ = connection.WriteJSON(Frame{"type": "message", "work_id": "work-1", "channel_id": "c", "text": "hello"})
	})
	s.serve(otherHost, worker.Config.Handler)
	dispatch, err := NewDispatch(DispatchOptions{Backend: s.backend(), Logger: discarded()})
	s.Require().NoError(err)
	heard := make(chan string, 1)
	dispatch.OnMessage(func(_ context.Context, message InboundMessage) error {
		heard <- message.Text
		return nil
	})

	ctx, stop := context.WithCancel(s.T().Context())
	defer stop()
	stopped := run(s.T(), ctx, dispatch)
	worker.told(s.T(), "done")
	stop()
	_ = stopped()

	s.Equal("hello", <-heard)
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
}

func (s *SocketRegionSuite) TestADispatchWorkerReconnectsStraightToTheRegionItWasSentTo() {
	s.serve(homeHost, wrongRegion(otherURL))
	var mu sync.Mutex
	connections := 0
	worker := newPool(s.T(), func(connection *websocket.Conn) {
		mu.Lock()
		connections++
		first := connections == 1
		mu.Unlock()
		if first {
			_ = connection.UnderlyingConn().Close()
		}
	})
	s.serve(otherHost, worker.Config.Handler)
	dispatch, err := NewDispatch(DispatchOptions{Backend: s.backend(), Logger: discarded()})
	s.Require().NoError(err)
	dispatch.firstRetry = 10 * time.Millisecond
	dispatch.OnMessage(func(context.Context, InboundMessage) error { return nil })

	ctx, stop := context.WithCancel(s.T().Context())
	defer stop()
	stopped := run(s.T(), ctx, dispatch)
	s.Eventually(func() bool { return len(s.hostsSeen()) >= 3 }, 3*time.Second, 10*time.Millisecond)
	stop()
	_ = stopped()

	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen()[:3])
}

func (s *SocketRegionSuite) TestADispatchWorkerReconnectingToTheKeptRegionCarriesTheAPIKey() {
	s.serve(homeHost, wrongRegion(otherURL))
	var mu sync.Mutex
	connections := 0
	var queries []url.Values
	worker := newPool(s.T(), func(connection *websocket.Conn) {
		mu.Lock()
		connections++
		first := connections == 1
		mu.Unlock()
		if first {
			_ = connection.UnderlyingConn().Close()
		}
	})
	s.serve(otherHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		worker.Config.Handler.ServeHTTP(w, r)
	}))
	dispatch, err := NewDispatch(DispatchOptions{Backend: s.backend(), Logger: discarded()})
	s.Require().NoError(err)
	dispatch.firstRetry = 10 * time.Millisecond
	dispatch.OnMessage(func(context.Context, InboundMessage) error { return nil })

	ctx, stop := context.WithCancel(s.T().Context())
	defer stop()
	stopped := run(s.T(), ctx, dispatch)
	s.Eventually(func() bool { mu.Lock(); defer mu.Unlock(); return len(queries) >= 2 }, 3*time.Second, 10*time.Millisecond)
	stop()
	_ = stopped()

	mu.Lock()
	defer mu.Unlock()
	s.Equal(s.app, queries[0].Get(APIKeyParam), "the socket the home URL sent to the region")
	s.Equal(s.app, queries[1].Get(APIKeyParam), "the reconnect straight to the kept region")
}

func (s *SocketRegionSuite) TestADispatchWorkerSentToAnotherRegionKeepsItsQueryAndCredentials() {
	s.serve(homeHost, wrongRegion(otherURL))
	worker := newPool(s.T(), func(connection *websocket.Conn) {
		_ = connection.WriteJSON(Frame{"type": "message", "work_id": "work-1", "channel_id": "c", "text": "hello"})
	})
	dials := make(chan *http.Request, 1)
	s.serve(otherHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case dials <- r.Clone(context.WithoutCancel(r.Context())):
		default:
		}
		worker.Config.Handler.ServeHTTP(w, r)
	}))
	dispatch, err := NewDispatch(DispatchOptions{Backend: s.backend(), Capacity: 9, Logger: discarded()})
	s.Require().NoError(err)
	dispatch.OnMessage(func(context.Context, InboundMessage) error { return nil })

	ctx, stop := context.WithCancel(s.T().Context())
	defer stop()
	stopped := run(s.T(), ctx, dispatch)
	worker.told(s.T(), "done")
	stop()
	_ = stopped()

	worker.mu.Lock()
	query := worker.query
	worker.mu.Unlock()
	s.Equal(url.Values{"active": {"0"}, APIKeyParam: {s.app}, "capacity": {"9"}, "handles": {"message"}}.Encode(), query)
	sent := <-dials
	s.NotEmpty(sent.Header.Get(AuthorizationHeader))
}

func (s *SocketRegionSuite) TestATranscriptionSocketSentToAnotherRegionOpensThere() {
	s.serve(homeHost, wrongRegion(otherURL))
	opened := make(chan Frame, 1)
	s.serve(otherHost, started(opened))

	s.Require().NoError(s.transcribe(s.backend()))

	s.Equal("healthcare", (<-opened).String("config_id"))
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
	s.Equal("wss://"+otherHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestATranscriptionSocketAtTheKeptRegionCarriesTheAPIKey() {
	s.serve(homeHost, wrongRegion(otherURL))
	queries := make(chan url.Values, 2)
	opened := make(chan Frame, 2)
	s.serve(otherHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		started(opened).ServeHTTP(w, r)
	}))
	s.Require().NoError(s.transcribe(s.backend()))
	s.Equal(s.app, (<-queries).Get(APIKeyParam), "the moved socket")

	s.Require().NoError(s.transcribe(s.backend()))

	s.Equal([]string{homeHost, otherHost, otherHost}, s.hostsSeen())
	s.Equal(s.app, (<-queries).Get(APIKeyParam), "the socket straight at the kept region")
}

func (s *SocketRegionSuite) TestAWatchedSessionsSocketAtTheKeptRegionCarriesTheAPIKey() {
	s.serve(homeHost, wrongRegion(otherURL))
	router := newRouter(s.T(), hold)
	queries := make(chan url.Values, 4)
	s.serve(otherHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			queries <- r.URL.Query()
		}
		if strings.HasPrefix(r.URL.Path, "/v1/agents/sessions/") {
			router.Config.Handler.ServeHTTP(w, r)
			return
		}
		started(make(chan Frame, 1)).ServeHTTP(w, r)
	}))
	s.Require().NoError(s.transcribe(s.backend()))
	pipeline := Accelerated(Config{Backend: s.backend(), Logger: discarded()})

	err := pipeline.Watch(s.T().Context(), &acceleration.Session{Id: "session-9", State: "running", CreatedAt: time.Now()})

	s.Require().NoError(err)
	defer func() { _ = pipeline.Leave(context.WithoutCancel(s.T().Context())) }()
	s.Equal(s.app, (<-queries).Get(APIKeyParam), "the transcription socket that moved")
	s.Equal(s.app, (<-queries).Get(APIKeyParam), "the session socket straight at the kept region")
}

func (s *SocketRegionSuite) TestAWatchedSessionsSocketSentToAnotherRegionOpensThere() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.serve(otherHost, newRouter(s.T(), hold).Config.Handler)
	pipeline := Accelerated(Config{Backend: s.backend(), Logger: discarded()})

	err := pipeline.Watch(s.T().Context(), &acceleration.Session{Id: "session-9", State: "running", CreatedAt: time.Now()})

	s.Require().NoError(err)
	defer func() { _ = pipeline.Leave(context.WithoutCancel(s.T().Context())) }()
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
}

func (s *SocketRegionSuite) TestASocketTheRouterAcceptsOpensAtTheDefaultURL() {
	opened := make(chan Frame, 1)
	s.serve(homeHost, started(opened))

	s.Require().NoError(s.transcribe(s.backend()))

	<-opened
	s.Equal([]string{homeHost}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestASocketOfABackendSetToARegionIsNotMoved() {
	s.serve(thirdHost, wrongRegion(otherURL))
	s.serve(otherHost, started(make(chan Frame, 1)))
	backend := s.backend()
	backend.Region = "us-east4"

	err := s.transcribe(backend)

	s.requireRefused(err, http.StatusForbidden, WrongRegionCode)
	s.Equal([]string{thirdHost}, s.hostsSeen())
}

func (s *SocketRegionSuite) TestASecondWrongRegionOnASocketIsReturnedAndNothingIsKept() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.serve(otherHost, wrongRegion(thirdURL))
	s.serve(thirdHost, started(make(chan Frame, 1)))

	err := s.transcribe(s.backend())

	s.requireRefused(err, http.StatusForbidden, WrongRegionCode)
	s.Equal([]string{homeHost, otherHost}, s.hostsSeen())
	s.Equal("wss://"+homeHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestASocketRefusedByTheKeptRegionMovesToTheRegionItNames() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.serve(otherHost, started(make(chan Frame, 1)))
	s.Require().NoError(s.transcribe(s.backend()))
	s.serve(otherHost, wrongRegion(thirdURL))
	s.serve(thirdHost, started(make(chan Frame, 1)))

	s.Require().NoError(s.transcribe(s.backend()))

	s.Equal([]string{homeHost, otherHost, otherHost, thirdHost}, s.hostsSeen())
	s.Equal("wss://"+thirdHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestASocketSentToAURLThatIsNotARegionIsNotMoved() {
	s.serve(homeHost, wrongRegion("https://accelerate-europe-west4.example.com"))
	s.serve("accelerate-europe-west4.example.com", started(make(chan Frame, 1)))

	err := s.transcribe(s.backend())

	s.requireRefused(err, http.StatusForbidden, WrongRegionCode)
	s.Equal([]string{homeHost}, s.hostsSeen())
}

func (s *SocketRegionSuite) TestASocketRefusedForAnotherReasonIsNotMoved() {
	s.serve(homeHost, refuse(http.StatusForbidden, "forbidden", otherURL))
	s.serve(otherHost, started(make(chan Frame, 1)))

	err := s.transcribe(s.backend())

	s.requireRefused(err, http.StatusForbidden, "forbidden")
	s.Equal([]string{homeHost}, s.hostsSeen())
}

func (s *SocketRegionSuite) TestARegionThatRefusesTheCredentialIsStillKept() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.serve(otherHost, refuse(http.StatusUnauthorized, "unauthenticated", ""))

	err := s.transcribe(s.backend())

	s.requireRefused(err, http.StatusUnauthorized, "unauthenticated")
	s.Equal("wss://"+otherHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestARegionThatCannotBeReachedIsNotKept() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.unreachable = otherHost

	err := s.transcribe(s.backend())

	s.ErrorContains(err, "connection refused")
	s.Equal("wss://"+homeHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestARegionThatCannotBeReachedIsNamedInTheError() {
	s.serve(homeHost, wrongRegion(otherURL))
	s.unreachable = otherHost

	err := s.transcribe(s.backend())

	s.ErrorContains(err, "dialling wss://"+otherHost+"/")
}

func (s *SocketRegionSuite) TestADefaultURLThatCannotBeReachedIsTheErrorReturned() {
	s.unreachable = homeHost

	err := s.transcribe(s.backend())

	s.ErrorContains(err, "connection refused")
	s.Equal("wss://"+homeHost+"/x", s.socketURL())
}

func (s *SocketRegionSuite) TestTheHandshakeGoesThroughTheHTTPClientsTransport() {
	opened := make(chan Frame, 1)
	s.serve(unresolved, started(opened))

	err := s.transcribe(Backend{URL: httpsPrefix + unresolved, CustomerID: "acme", HTTPClient: s.httpClient})

	s.Require().NoError(err)
	<-opened
	s.Equal([]string{unresolved}, s.hostsSeen())
}

func discarded() *slog.Logger { return slog.New(slog.DiscardHandler) }
