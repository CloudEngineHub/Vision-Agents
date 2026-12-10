package stream

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"
)

// SocketTransportSuite opens sockets with the HTTP client of a router that also speaks HTTP/2,
// as the hosted router does. A request on that client makes net/http offer h2 in its TLS config.
type SocketTransportSuite struct {
	suite.Suite
	server *httptest.Server
}

func TestSocketTransportSuite(t *testing.T) {
	suite.Run(t, new(SocketTransportSuite))
}

func (s *SocketTransportSuite) SetupTest() {
	s.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			w.WriteHeader(http.StatusOK)
			return
		}
		connection, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = connection.Close()
	}))
	s.server.EnableHTTP2 = true
	s.server.StartTLS()
	s.T().Cleanup(s.server.Close)
}

// open opens a socket on client to the test server and closes it at the end of the test.
func (s *SocketTransportSuite) open(client *http.Client) error {
	socket := NewSocket("wss://"+strings.TrimPrefix(s.server.URL, httpsPrefix)+"/x", nil, client, discarded())
	err := socket.Open(s.T().Context())
	s.T().Cleanup(func() { _ = socket.Close() })
	return err
}

// get sends one request on client and returns the protocol it was answered on.
func (s *SocketTransportSuite) get(client *http.Client) (int, error) {
	response, err := client.Get(s.server.URL)
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.ProtoMajor, nil
}

func (s *SocketTransportSuite) TestASocketOpensOnAClientThatMadeAnHTTP2Request() {
	client := s.server.Client()
	major, err := s.get(client)
	s.Require().NoError(err)
	s.Require().Equal(2, major)

	s.NoError(s.open(client))
}

// Run with -race: the first request and the socket read and write the same TLS config. Each
// round takes a fresh transport, since only its first request writes the config.
func (s *SocketTransportSuite) TestASocketOpenedDuringTheFirstRequestDoesNotRaceIt() {
	for range 20 {
		client := &http.Client{Transport: s.server.Client().Transport.(*http.Transport).Clone()}
		var wg sync.WaitGroup
		var requestErr error
		// Add and Done rather than WaitGroup.Go, which is Go 1.25: the SDK supports Go 1.24.
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, requestErr = s.get(client)
		}()

		openErr := s.open(client)
		wg.Wait()

		s.Require().NoError(requestErr)
		s.Require().NoError(openErr)
	}
}

func (s *SocketTransportSuite) TestASocketOpensOnATransportWithNoTLSConfig() {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = connection.Close()
	}))
	s.T().Cleanup(plain.Close)
	client := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext}}

	socket := NewSocket("ws://"+strings.TrimPrefix(plain.URL, "http://")+"/x", nil, client, discarded())
	s.T().Cleanup(func() { _ = socket.Close() })

	s.NoError(socket.Open(s.T().Context()))
}
