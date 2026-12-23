package streamedge

import (
	"net/http"
	"net/http/httptest"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

// joinRefusedAt is the error of a join with options, whose base URL is a Stream that refuses
// every join as a server with no video.
func (s *StreamEdgeSuite) joinRefusedAt(options Options) error {
	stream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":17,"message":"` + noVideoRefusal + `","StatusCode":403}`))
	}))
	s.T().Cleanup(stream.Close)
	options.BaseURL = stream.URL
	edge, err := New(options)
	s.Require().NoError(err)
	return edge.Join(s.ctx)
}

// keyHeardAt is the key an edge with options hears when the websocket of the Stream at its
// base URL sends one.
func (s *StreamEdgeSuite) keyHeardAt(options Options) string {
	socket := s.newCoordinatorSocket()
	options.BaseURL = socket.server.URL
	edge, err := New(options)
	s.Require().NoError(err)
	client, err := edge.connect()
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = client.Close() })
	s.T().Cleanup(edge.listenForKeys(client.Call(defaultCallType, "call-1")))
	socket.pressed("agent:call-1", "sip-+15550100", "", "5")
	return s.nextKey(edge).Digit
}

func (s *StreamEdgeSuite) TestAJoinWithASecretGoesToTheBaseURL() {
	// Catches the base URL given only to the REST client that mints the token.
	err := s.joinRefusedAt(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key", APISecret: "secret"})

	s.ErrorIs(err, agent.ErrNoVideo)
}

func (s *StreamEdgeSuite) TestAJoinWithAUserTokenGoesToTheBaseURL() {
	err := s.joinRefusedAt(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key", UserToken: "token"})

	s.ErrorIs(err, agent.ErrNoVideo)
}

func (s *StreamEdgeSuite) TestTheWebsocketWithASecretGoesToTheBaseURL() {
	s.Equal("5", s.keyHeardAt(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key",
		APISecret: "secret", Keypad: true}))
}

func (s *StreamEdgeSuite) TestTheWebsocketWithAUserTokenGoesToTheBaseURL() {
	s.Equal("5", s.keyHeardAt(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key",
		UserToken: "token", Keypad: true}))
}

func (s *StreamEdgeSuite) TestALocalBackendsWebsocketIsOnItsOwnPort() {
	s.Equal("ws://localhost:8800/api/v2/connect", websocketURL("http://localhost:3030"))
}

func (s *StreamEdgeSuite) TestAHostedWebsocketIsSecureAndOnTheSameHost() {
	s.Equal("wss://chat.stream-io-api.com/api/v2/connect", websocketURL("https://chat.stream-io-api.com"))
}
