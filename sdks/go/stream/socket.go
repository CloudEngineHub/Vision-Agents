package stream

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// closeWriteWait bounds sending the WebSocket close control frame on shutdown so
// the router notices a clean disconnect immediately rather than waiting out pongWait.
const closeWriteWait = time.Second

// ErrSocketClosed is returned by a send on a socket that is no longer open.
var ErrSocketClosed = errors.New("stream: the socket is not open")

// Frame is one JSON message on a session socket. Every frame carries a "type" and the
// fields of that event.
type Frame map[string]any

// Type is the frame's kind, or the empty string if it has none.
func (f Frame) Type() string {
	kind, _ := f["type"].(string)
	return kind
}

// String reads a string field, or the empty string if it is absent or another type.
func (f Frame) String(key string) string {
	value, _ := f[key].(string)
	return value
}

// Bool reads a boolean field, false if it is absent or another type.
func (f Frame) Bool(key string) bool {
	value, _ := f[key].(bool)
	return value
}

// Int reads a numeric field, zero if it is absent or another type. JSON numbers decode as
// float64, which is why this is not a plain assertion.
func (f Frame) Int(key string) int {
	value, _ := f[key].(float64)
	return int(value)
}

// Int64 reads a numeric field as int64, such as an amount of micros, zero if it is absent or
// another type.
func (f Frame) Int64(key string) int64 {
	value, _ := f[key].(float64)
	return int64(value)
}

// Frame reads a nested object, nil if it is absent or another type.
func (f Frame) Frame(key string) Frame {
	value, _ := f[key].(map[string]any)
	return Frame(value)
}

// Socket is one WebSocket to the router.
//
// The rest of the client is generated from the OpenAPI spec, but OpenAPI stops at the
// upgrade, so the sockets are written by hand. This is the whole of it: JSON one way, JSON
// and audio the other.
type Socket struct {
	url     string
	headers http.Header
	dialer  *websocket.Dialer
	logger  *slog.Logger
	// app is the app whose region a 403 wrong_region moves the socket to, as it moves requests.
	// It is nil for a socket that never moves.
	app *regionKey

	// writes serialises sending, because a WebSocket allows one writer at a time and tool
	// results are answered from a goroutine per call.
	writes sync.Mutex

	mu         sync.Mutex
	connection *websocket.Conn
}

// NewSocket describes a socket without opening it.
// A socket from NewSocket never follows a 403 wrong_region; the SDK's own sockets do, on DefaultURL.
func NewSocket(url string, headers http.Header, client *http.Client, logger *slog.Logger) *Socket {
	dialer := *websocket.DefaultDialer
	if client != nil {
		dialer.Proxy = http.ProxyFromEnvironment
		dialer.Jar = client.Jar
		if client.Timeout > 0 {
			dialer.HandshakeTimeout = client.Timeout
		}
		if transport, ok := client.Transport.(*http.Transport); ok {
			dialer.NetDialContext = transport.DialContext
			dialer.TLSClientConfig = socketTLS(transport)
		}
	}
	if headers != nil {
		if authHeader := strings.TrimSpace(headers.Get(AuthorizationHeader)); authHeader != "" {
			if tok, ok := strings.CutPrefix(authHeader, "Bearer "); ok && strings.TrimSpace(tok) != "" {
				dialer.Subprotocols = []string{WSProtocol, WSAuthProtocolPrefix + strings.TrimSpace(tok)}
			}
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Socket{url: url, headers: headers, dialer: &dialer, logger: logger}
}

// socketTLS returns a copy of transport's TLS config for a WebSocket handshake. net/http adds h2
// to the transport's config at its first request, and a socket that offers h2 fails its upgrade,
// so the copy offers no protocol. Clone copies the config after net/http has set it, so reading
// it never races a request.
func socketTLS(transport *http.Transport) *tls.Config {
	config := transport.Clone().TLSClientConfig
	if config != nil {
		config.NextProtos = nil
	}
	return config
}

// Open dials the router and returns a RouterError if the router refuses the upgrade.
//
// After a 403 wrong_region on a DefaultURL backend, it dials once more at the named region
// and keeps that region for later sockets of the app.
func (s *Socket) Open(ctx context.Context) error {
	address := s.url
	connection, response, err := s.dialer.DialContext(ctx, address, s.headers)
	if moved, region, ok := s.movedBy(address, response); ok {
		address = moved
		connection, response, err = s.dialer.DialContext(ctx, address, s.headers)
		// A second wrong_region is returned as it is and the region is not kept, as for a request.
		if response != nil && !refusedForRegion(response) {
			keepRegion(s.app.home, s.app.apiKey, region)
		}
	}
	if err != nil {
		if response != nil {
			return refusedSocket(response, err)
		}
		return fmt.Errorf("stream: dialling %s: %w", address, err)
	}

	s.mu.Lock()
	s.connection = connection
	s.mu.Unlock()
	return nil
}

// movedBy returns address with its host set to the region that response names, and that region's
// URL. It returns false when the socket does not move or response names no region.
func (s *Socket) movedBy(address string, response *http.Response) (string, string, bool) {
	if s.app == nil || response == nil {
		return "", "", false
	}
	asked, err := url.Parse(address)
	if err != nil {
		return "", "", false
	}
	region, ok := regionToFollow(asked, response)
	if !ok {
		return "", "", false
	}
	asked.Host = strings.TrimPrefix(region, httpsPrefix)
	return asked.String(), region, true
}

// IsOpen reports whether the socket can still carry a message.
func (s *Socket) IsOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connection != nil
}

// Send writes one JSON frame.
func (s *Socket) Send(frame Frame) error {
	s.mu.Lock()
	connection := s.connection
	s.mu.Unlock()
	if connection == nil {
		return ErrSocketClosed
	}

	s.writes.Lock()
	defer s.writes.Unlock()
	return connection.WriteJSON(frame)
}

// SendAudio writes one binary frame.
func (s *Socket) SendAudio(payload []byte) error {
	s.mu.Lock()
	connection := s.connection
	s.mu.Unlock()
	if connection == nil {
		return ErrSocketClosed
	}

	s.writes.Lock()
	defer s.writes.Unlock()
	return connection.WriteMessage(websocket.BinaryMessage, payload)
}

// Read returns the next frame, or an error once the socket closes.
//
// A text frame that is not JSON is dropped rather than returned: it can only be a bug on
// the far side, and ending the stream over it would lose everything said after. Binary
// frames come back as they are.
func (s *Socket) Read() (Frame, []byte, error) {
	s.mu.Lock()
	connection := s.connection
	s.mu.Unlock()
	if connection == nil {
		return nil, nil, ErrSocketClosed
	}

	for {
		kind, payload, err := connection.ReadMessage()
		if err != nil {
			return nil, nil, err
		}
		if kind == websocket.BinaryMessage {
			return nil, payload, nil
		}

		var frame Frame
		if err := json.Unmarshal(payload, &frame); err != nil {
			s.logger.Warn("dropping a frame that is not JSON", "error", err)
			continue
		}
		return frame, nil, nil
	}
}

// Close shuts the socket, sending a normal WebSocket close frame first so the
// router can release the connection immediately. Safe to call twice.
func (s *Socket) Close() error {
	s.mu.Lock()
	connection := s.connection
	s.connection = nil
	s.mu.Unlock()
	if connection == nil {
		return nil
	}
	_ = connection.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(closeWriteWait),
	)
	return connection.Close()
}
