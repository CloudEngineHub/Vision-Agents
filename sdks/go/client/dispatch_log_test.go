package client

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Agents/sdks/go/stream"
	"github.com/GetStream/Agents/sdks/go/tools"
)

// DispatchLogSuite covers where RunDispatch logs: the client's logger.
type DispatchLogSuite struct {
	suite.Suite
}

func TestDispatchLogSuite(t *testing.T) {
	suite.Run(t, new(DispatchLogSuite))
}

// written is a log a test reads back, safe to write from the worker's goroutines.
type written struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (w *written) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.Write(line)
}

func (w *written) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

// dispatched runs RunDispatch on a client made with options, hosting one tool that fails,
// until the router has its answer, and returns what slog.Default() was given meanwhile.
func (s *DispatchLogSuite) dispatched(options ...Option) string {
	answered := make(chan struct{}, 1)
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		if connection.WriteJSON(stream.Frame{"type": "ready", "worker_id": "worker-1"}) != nil {
			return
		}
		for {
			var frame stream.Frame
			if connection.ReadJSON(&frame) != nil {
				return
			}
			switch frame.Type() {
			case "host_tools":
				_ = connection.WriteJSON(stream.Frame{"type": "tool_call", "id": "call-1", "session_id": "s", "name": "weather_lookup", "arguments": "{}"})
			case "tool_result":
				answered <- struct{}{}
			}
		}
	}))
	s.T().Cleanup(router.Close)

	byDefault := &written{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(byDefault, nil)))
	s.T().Cleanup(func() { slog.SetDefault(previous) })

	api, err := New(stream.Backend{URL: router.URL, CustomerID: "acme"}, options...)
	s.Require().NoError(err)
	s.Require().NoError(tools.Register(api.Tools(), "weather_lookup", "Look up the weather", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("the forecast is down")
	}))
	ctx, cancel := context.WithCancel(s.T().Context())
	stopped := make(chan error, 1)
	go func() { stopped <- api.RunDispatch(ctx) }()
	select {
	case <-answered:
	case <-time.After(3 * time.Second):
		s.FailNow("the hosted call was never answered")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		s.FailNow("RunDispatch kept running after its context ended")
	}
	return byDefault.String()
}

func (s *DispatchLogSuite) TestRunDispatchLogsToTheDefaultLoggerUnlessToldOtherwise() {
	logged := s.dispatched()

	s.Contains(logged, `msg="running tool dispatch" tools=[weather_lookup]`)
	s.Contains(logged, `level=WARN msg="a hosted tool failed" tool=weather_lookup error="the forecast is down"`)
	s.Contains(logged, `msg="so far handled tool calls" handled=1`)
	s.Contains(logged, `success_rate=0 errors=1`)
}

func (s *DispatchLogSuite) TestRunDispatchLogsToTheClientsLogger() {
	mine := &written{}
	logged := s.dispatched(WithLogger(slog.New(slog.NewTextHandler(mine, nil))))

	s.NotContains(logged, "running tool dispatch")
	s.Contains(mine.String(), `msg="running tool dispatch"`)
	s.Contains(mine.String(), `msg="a hosted tool failed"`)
	s.Contains(mine.String(), `msg="so far handled tool calls"`)
}

func (s *DispatchLogSuite) TestADiscardingLoggerTurnsRunDispatchsLoggingOff() {
	logged := s.dispatched(WithLogger(slog.New(slog.DiscardHandler)))

	s.Empty(logged)
}

func (s *DispatchLogSuite) TestAUserClientKeepsTheLogger() {
	mine := &written{}
	api, err := New(stream.Backend{URL: "http://127.0.0.1:1", CustomerID: "acme"}, WithLogger(slog.New(slog.NewTextHandler(mine, nil))))
	s.Require().NoError(err)

	user, err := api.SetUser("jane", "token")

	s.Require().NoError(err)
	s.Same(api.logger, user.logger)
}
