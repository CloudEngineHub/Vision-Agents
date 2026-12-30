package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
)

// ChatInboundStartupSuite starts the router with ROUTER_CHAT_INBOUND_KEYS set, as its serve
// command does, with no database, Redis or Stream app.
type ChatInboundStartupSuite struct {
	suite.Suite
	settings config.Config
	// logger is what run logs to; the discarding one unless a test reads the log.
	logger *slog.Logger
	// stopped is closed when run returns, with what it returned in err.
	stopped chan struct{}
	err     error
}

func TestChatInboundStartupSuite(t *testing.T) {
	suite.Run(t, new(ChatInboundStartupSuite))
}

func (s *ChatInboundStartupSuite) SetupTest() {
	s.settings = config.Defaults()
	s.logger = slog.New(slog.DiscardHandler)
	s.settings.Development = true
	s.settings.Auth.Mode = string(auth.NoAuth)
	s.settings.Limits.Mode = config.LimitsOff
}

// A key that does not read stops the router at start, rather than leaving it to refuse
// every delivery Stream sends.
func (s *ChatInboundStartupSuite) TestAKeyThatDoesNotReadStopsTheRouter() {
	s.settings.Addr = "127.0.0.1:0"
	s.settings.Chat.InboundKeys = []string{"not-a-key"}

	s.start()

	select {
	case <-s.stopped:
		s.ErrorContains(s.err, "delivery key 1 is not")
	case <-time.After(10 * time.Second):
		s.Fail("the router started with a key that does not read")
	}
}

// ChatBridge answers an event accepted once it is queued, so a router with no queue a restart
// keeps (here no database or Redis) stops rather than serve it.
func (s *ChatInboundStartupSuite) TestAChatBridgeWithoutADurableQueueStopsTheRouter() {
	s.settings.Addr = "127.0.0.1:0"
	s.settings.Chat.BridgeAddr = "127.0.0.1:0"

	s.start()

	select {
	case <-s.stopped:
		s.ErrorContains(s.err, "chat.bridge_addr needs postgres, redis and async.backend asynq")
	case <-time.After(10 * time.Second):
		s.Fail("the router served ChatBridge with no durable queue")
	}
}

// With a key the route is served: an unsigned delivery is refused 401, where a router with
// no key answers 404.
func (s *ChatInboundStartupSuite) TestWithAKeyAnUnsignedDeliveryIsRefused() {
	public, _, err := ed25519.GenerateKey(nil)
	s.Require().NoError(err)
	s.settings.Chat.InboundKeys = []string{base64.StdEncoding.EncodeToString(public)}
	opened, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.settings.Addr = opened.Addr().String()
	s.Require().NoError(opened.Close())

	s.start()

	// A transport of its own: run sets up http.DefaultTransport as it starts, and the next
	// run in this process would do so under this request's connection.
	transport := &http.Transport{}
	s.T().Cleanup(transport.CloseIdleConnections)
	client := http.Client{Timeout: time.Second, Transport: transport}
	deadline := time.Now().Add(30 * time.Second)
	for {
		response, err := client.Post("http://"+s.settings.Addr+"/v1/chat/internal/messages",
			"application/json", strings.NewReader(`{"type":"message.new","app_id":1257545}`))
		if err == nil {
			s.Require().NoError(response.Body.Close())
			s.Equal(http.StatusUnauthorized, response.StatusCode)
			return
		}
		s.Require().True(time.Now().Before(deadline), "the router never answered: %v", err)
		time.Sleep(50 * time.Millisecond)
	}
}

// start runs the router as its serve command does. A router still running when the test ends
// is stopped with SIGTERM, which run handles only while it runs.
func (s *ChatInboundStartupSuite) start() {
	s.stopped = make(chan struct{})
	go func() {
		s.err = run(s.settings, s.logger)
		close(s.stopped)
	}()
	s.T().Cleanup(func() {
		select {
		case <-s.stopped:
			return
		default:
		}
		s.NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
		select {
		case <-s.stopped:
			s.NoError(s.err)
		case <-time.After(30 * time.Second):
			s.Fail("the router did not stop on SIGTERM")
		}
	})
}

// The router's access line names the release the binary was built from, which run passes on
// to the server: a line that lost it could not tell one rollout's errors from the last's.
func (s *ChatInboundStartupSuite) TestTheAccessLineNamesTheRelease() {
	previous := release
	release = "v9.9.9-test"
	s.T().Cleanup(func() { release = previous })
	logged := &lockedBuffer{}
	s.logger = slog.New(slog.NewTextHandler(logged, nil))
	opened, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	s.settings.Addr = opened.Addr().String()
	s.Require().NoError(opened.Close())

	s.start()

	transport := &http.Transport{}
	s.T().Cleanup(transport.CloseIdleConnections)
	client := http.Client{Timeout: time.Second, Transport: transport}
	s.Require().Eventually(func() bool {
		response, err := client.Get("http://" + s.settings.Addr + "/v1/account")
		if err != nil {
			return false
		}
		s.Require().NoError(response.Body.Close())
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, `msg="served a request"`) && strings.Contains(line, " path=/v1/account ") {
				s.Contains(line, " build_version=v9.9.9-test")
				return true
			}
		}
		return false
	}, 30*time.Second, 50*time.Millisecond)
}

// A key set that does not read stops the router at start, in every auth mode, rather than leaving
// it to refuse every hook the gateway sends.
func (s *ChatInboundStartupSuite) TestASigningKeySetThatDoesNotReadStopsTheRouter() {
	s.settings.Auth.Mode = string(auth.NoAuth)
	s.settings.Auth.SigningKeys = "not-a-key-set"
	s.settings.Addr = freeAddress(s.T())

	s.start()

	select {
	case <-s.stopped:
		s.ErrorContains(s.err, "auth.signing_keys")
	case <-time.After(10 * time.Second):
		s.Fail("the router started with a signing key set that does not read")
	}
}

// The router hands its signing keys on to the API server, which refuses to start in proxy mode
// without them.
func (s *ChatInboundStartupSuite) TestAProxyRouterWithSigningKeysStarts() {
	s.settings.Auth.Mode = string(auth.Proxy)
	s.settings.Auth.SigningKeys = "v1:test-signing-key-at-least-32-bytes"
	s.settings.Addr = freeAddress(s.T())

	s.start()

	client := http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	s.T().Cleanup(client.CloseIdleConnections)
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case <-s.stopped:
			s.Require().NoError(s.err, "the router stopped instead of serving")
			s.FailNow("the router stopped without an error")
		default:
		}
		response, err := client.Get("http://" + s.settings.Addr + "/health")
		if err == nil {
			s.Require().NoError(response.Body.Close())
			s.Equal(http.StatusOK, response.StatusCode)
			return
		}
		s.Require().True(time.Now().Before(deadline), "the router never answered: %v", err)
		time.Sleep(50 * time.Millisecond)
	}
}
