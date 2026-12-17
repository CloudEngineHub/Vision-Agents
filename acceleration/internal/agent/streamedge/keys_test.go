package streamedge

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	rtc "github.com/GetStream/getstream-go-webrtc"
	"github.com/GetStream/getstream-go-webrtc/coordinator"
	"github.com/GetStream/getstream-go-webrtc/coordinator/models"
	sfu_models "github.com/GetStream/protocol/protobuf/video/sfu/models"
	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// coordinatorSocket is Stream's coordinator as far as its websocket goes: it accepts the
// agent's connection and sends it the events a test gives it.
type coordinatorSocket struct {
	server *httptest.Server
	events chan string
}

func (s *StreamEdgeSuite) newCoordinatorSocket() *coordinatorSocket {
	socket := &coordinatorSocket{events: make(chan string, 8)}
	upgrader := websocket.Upgrader{}
	socket.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/connect" {
			// Any other path is an SDK call to the API that this test does not need, so it gets an
			// empty answer.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"connection.ok","connection_id":"conn-1","me":{"id":"agent"}}`)) != nil {
			return
		}
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		for {
			select {
			case event := <-socket.events:
				if conn.WriteMessage(websocket.TextMessage, []byte(event)) != nil {
					return
				}
			case <-r.Context().Done():
				return
			}
		}
	}))
	s.T().Cleanup(socket.server.Close)
	return socket
}

// pressed sends a call.dtmf event, as Stream SIP has the coordinator send one for each key.
func (c *coordinatorSocket) pressed(callCID, userID, userName, digit string) {
	event, _ := json.Marshal(map[string]any{
		"type":        "call.dtmf",
		"call_cid":    callCID,
		"digit":       digit,
		"duration_ms": 120,
		"seq_number":  1,
		"created_at":  time.Now().Format(time.RFC3339Nano),
		"timestamp":   time.Now().Format(time.RFC3339Nano),
		"user":        map[string]any{"id": userID, "name": userName},
	})
	c.events <- string(event)
}

// hearingKeys returns an edge for call-1 that joins as the user agent and gets its keys from
// socket.
func (s *StreamEdgeSuite) hearingKeys(socket *coordinatorSocket) *Edge {
	return s.listening(socket, true)
}

// listening is hearingKeys with the keypad on or off.
func (s *StreamEdgeSuite) listening(socket *coordinatorSocket, keypad bool) *Edge {
	edge, err := New(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key", UserToken: "token", Keypad: keypad,
		clientOptions: []rtc.Option{rtc.WithCoordinatorOptions(
			coordinator.ApiURL(socket.server.URL),
			coordinator.WithWsURL("ws"+strings.TrimPrefix(socket.server.URL, "http")+"/api/v2/connect"))}})
	s.Require().NoError(err)
	client, err := edge.connect()
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = client.Close() })
	s.T().Cleanup(edge.listenForKeys(client.Call(defaultCallType, "call-1")))
	return edge
}

// nextKey is the next key the edge heard.
func (s *StreamEdgeSuite) nextKey(edge *Edge) agent.KeyPress {
	select {
	case key := <-edge.Keys():
		return key
	case <-time.After(5 * time.Second):
		s.FailNow("no key was heard")
		return agent.KeyPress{}
	}
}

func (s *StreamEdgeSuite) TestAKeyIsHeardAsThePersonInTheCallWhoPressedIt() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1", Name: "Alice"}, true)

	socket.pressed("agent:call-1", "sip-+15550100", "", "5")

	s.Equal(agent.KeyPress{
		Participant: stt.Participant{ID: "session-1", UserID: "sip-+15550100", Name: "Alice"},
		Digit:       "5",
	}, s.nextKey(edge), "the key has the participant whose audio the agent hears")
}

// A key can come before the event that reports the person who pressed it.
func (s *StreamEdgeSuite) TestAKeyOfSomebodyNotReportedYetIsNamedByTheEvent() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)

	socket.pressed("agent:call-1", "sip-+15550100", "Alice", "#")

	s.Equal(agent.KeyPress{
		Participant: stt.Participant{UserID: "sip-+15550100", Name: "Alice"},
		Digit:       "#",
	}, s.nextKey(edge))
}

func (s *StreamEdgeSuite) TestAKeyOfSomebodyWhoCameBackIsHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, false)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-3"}, true)

	socket.pressed("agent:call-1", "sip-+15550100", "", "4")

	s.Equal("session-3", s.nextKey(edge).Participant.ID)
}

func (s *StreamEdgeSuite) TestAKeyAfterOneOfTwoSessionsLeftCarriesTheOtherSession() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-2"}, true)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, false)

	socket.pressed("agent:call-1", "sip-+15550100", "", "5")

	s.Equal("session-2", s.nextKey(edge).Participant.ID, "the key is the session still in the call")
}

func (s *StreamEdgeSuite) TestAKeyAfterTheOnlySessionLeftIsNotHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550200", SessionId: "session-2"}, true)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, false)

	socket.pressed("agent:call-1", "sip-+15550100", "", "1")
	socket.pressed("agent:call-1", "sip-+15550200", "", "2")

	s.Equal("2", s.nextKey(edge).Digit, "the key of somebody who hung up came first")
}

// A session the edge never reported can still leave, and its user has then hung up.
func (s *StreamEdgeSuite) TestAKeyAfterTheLeaveOfASessionNeverReportedIsNotHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, false)

	socket.pressed("agent:call-1", "sip-+15550100", "", "1")
	socket.pressed("agent:call-1", "sip-+15550200", "", "2")

	s.Equal("2", s.nextKey(edge).Digit, "the key of somebody who hung up came first")
}

// The coordinator delivers every event on one goroutine, so a key the agent does not read in
// time is dropped at once, and only the first drop is logged.
func (s *StreamEdgeSuite) TestKeysTheAgentDoesNotReadAreDroppedWithoutWaiting() {
	edge := s.hearingKeys(s.newCoordinatorSocket())
	var logged bytes.Buffer
	edge.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	name := "Alice"

	started := time.Now()
	for range 40 {
		edge.pressed(&models.CallDTMFEvent{Digit: "1", User: models.UserResponse{ID: "sip-+15550100", Name: &name}})
	}

	s.Less(time.Since(started), 500*time.Millisecond, "a full queue held the coordinator's events")
	s.Len(edge.Keys(), keysBuffer)
	s.Equal(1, strings.Count(logged.String(), "a key was dropped"), "one line for the drops of a call")
	s.Contains(logged.String(), "participant=sip-+15550100")
}

func (s *StreamEdgeSuite) TestNoKeyIsHeardWithTheKeypadOff() {
	socket := s.newCoordinatorSocket()
	edge := s.listening(socket, false)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)

	socket.pressed("agent:call-1", "sip-+15550100", "", "1")

	select {
	case key := <-edge.Keys():
		s.Failf("a key was heard with the keypad off", "%+v", key)
	case <-time.After(300 * time.Millisecond):
	}
}

func (s *StreamEdgeSuite) TestAKeyPressedInAnotherCallIsNotHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)

	socket.pressed("agent:call-2", "sip-+15550100", "", "1")
	socket.pressed("agent:call-1", "sip-+15550100", "", "2")

	s.Equal("2", s.nextKey(edge).Digit, "the key of call-2 came first")
}

func (s *StreamEdgeSuite) TestTheAgentsOwnKeysAreNotHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)

	socket.pressed("agent:call-1", "agent", "", "1")
	socket.pressed("agent:call-1", "sip-+15550100", "", "2")

	s.Equal("2", s.nextKey(edge).Digit, "the agent's own key came first")
}

func (s *StreamEdgeSuite) TestEachKeyOfAPhoneIsHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)

	for _, key := range strings.Split("0 1 2 3 4 5 6 7 8 9 * # A B C D", " ") {
		socket.pressed("agent:call-1", "sip-+15550100", "", key)
		s.Equal(key, s.nextKey(edge).Digit)
	}
}

func (s *StreamEdgeSuite) TestAKeyThatIsNoKeyOfAPhoneIsNotHeard() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)
	edge.report(&sfu_models.Participant{UserId: "sip-+15550100", SessionId: "session-1"}, true)

	for _, key := range []string{"12", "x", "", "a", "d", "E", "**"} {
		socket.pressed("agent:call-1", "sip-+15550100", "", key)
	}
	socket.pressed("agent:call-1", "sip-+15550100", "", "D")

	s.Equal("D", s.nextKey(edge).Digit, "only one of 0-9, *, # and A-D is a key")
}

func (s *StreamEdgeSuite) TestNoKeyIsHeardAfterTheEdgeLeaves() {
	socket := s.newCoordinatorSocket()
	edge := s.hearingKeys(socket)

	s.Require().NoError(edge.Leave())

	_, open := <-edge.Keys()
	s.False(open, "the keys end when the edge leaves")
}
