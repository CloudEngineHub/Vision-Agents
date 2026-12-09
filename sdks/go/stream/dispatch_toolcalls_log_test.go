package stream

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Agents/sdks/go/tools"
)

// ToolCallLogSuite covers what a worker hosting tools logs about them: which it runs, each
// one that fails, and how their calls went.
type ToolCallLogSuite struct {
	suite.Suite
}

func TestToolCallLogSuite(t *testing.T) {
	suite.Run(t, new(ToolCallLogSuite))
}

// hosting runs a worker hosting functions on router, logging at Info into the returned log,
// and returns a stop that waits for Run to return.
func (s *ToolCallLogSuite) hosting(router *pool, functions *tools.Registry, logEvery time.Duration) (*captured, func()) {
	logged := &captured{}
	worker, err := NewDispatch(DispatchOptions{
		Backend:  Backend{URL: router.URL, CustomerID: "acme"},
		Logger:   logged.logger(slog.LevelInfo),
		LogEvery: logEvery,
	})
	s.Require().NoError(err)
	worker.Host(toolHost{functions}, time.Minute)
	ctx, cancel := context.WithCancel(s.T().Context())
	stopped := run(s.T(), ctx, worker)
	var once bool
	stop := func() {
		if once {
			return
		}
		once = true
		cancel()
		_ = stopped()
	}
	s.T().Cleanup(stop)
	return logged, stop
}

// lines are the log's records whose message is msg, decoded.
func lines(logged *captured, msg string) []map[string]any {
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == msg {
			found = append(found, record)
		}
	}
	return found
}

func calling(names ...string) func(*websocket.Conn) {
	return func(connection *websocket.Conn) {
		for i, name := range names {
			_ = connection.WriteJSON(Frame{"type": "tool_call", "id": "call-" + string(rune('a'+i)), "session_id": "s", "name": name, "arguments": "{}"})
		}
	}
}

func (s *ToolCallLogSuite) registry() *tools.Registry {
	functions := tools.NewRegistry()
	s.Require().NoError(tools.Register(functions, "weather_lookup", "Look up the weather", func(context.Context, struct{}) (any, error) {
		return "sunny", nil
	}))
	s.Require().NoError(tools.Register(functions, "other", "Fail", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("the forecast is down")
	}))
	return functions
}

func (s *ToolCallLogSuite) TestTheToolsItRunsAFailureAndOneSummaryAreLogged() {
	router := newPool(s.T(), calling("weather_lookup", "other"))
	logged, stop := s.hosting(router, s.registry(), 0)
	router.told(s.T(), "tool_result")
	router.told(s.T(), "tool_result")
	stop()

	started := lines(logged, "running tool dispatch")
	s.Require().Len(started, 1)
	s.Equal("INFO", started[0]["level"])
	s.ElementsMatch([]any{"weather_lookup", "other"}, started[0]["tools"])

	failed := lines(logged, "a hosted tool failed")
	s.Require().Len(failed, 1)
	s.Equal("WARN", failed[0]["level"])
	s.Equal("other", failed[0]["tool"])
	s.Equal("the forecast is down", failed[0]["error"])

	summaries := lines(logged, "so far handled tool calls")
	s.Require().Len(summaries, 1, "the summary is logged once, on the way out")
	s.Equal("INFO", summaries[0]["level"])
	s.EqualValues(2, summaries[0]["handled"])
	s.EqualValues(1, summaries[0]["errors"])
	s.EqualValues(50, summaries[0]["success_rate"])
	s.Contains(summaries[0], "average")
	s.Contains(summaries[0], "p99")
}

func (s *ToolCallLogSuite) TestAQuietWorkerDoesNotRepeatItsSummary() {
	router := newPool(s.T(), calling("weather_lookup"))
	logged, stop := s.hosting(router, s.registry(), 10*time.Millisecond)
	router.told(s.T(), "tool_result")

	deadline := time.Now().Add(3 * time.Second)
	for len(lines(logged, "so far handled tool calls")) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	stop()

	summaries := lines(logged, "so far handled tool calls")
	s.Require().Len(summaries, 1)
	s.EqualValues(1, summaries[0]["handled"])
	s.EqualValues(100, summaries[0]["success_rate"])
	s.EqualValues(0, summaries[0]["errors"])
}

func (s *ToolCallLogSuite) TestACallOfAToolThisWorkerDoesNotRunIsWarnedAboutAndNotCounted() {
	router := newPool(s.T(), calling("launch_rocket"))
	logged, stop := s.hosting(router, s.registry(), 0)
	s.Equal("this worker does not run launch_rocket", router.told(s.T(), "tool_result").String("error"))
	stop()

	warned := lines(logged, "the router sent a call of a tool this worker does not run")
	s.Require().Len(warned, 1)
	s.Equal("WARN", warned[0]["level"])
	s.Equal("launch_rocket", warned[0]["tool"])
	s.Empty(lines(logged, "so far handled tool calls"))
}

func (s *ToolCallLogSuite) TestAToolThatPanicsIsAnsweredAndLoggedAsFailed() {
	router := newPool(s.T(), calling("explode"))
	functions := tools.NewRegistry()
	s.Require().NoError(tools.Register(functions, "explode", "Panic", func(context.Context, struct{}) (any, error) {
		panic("boom")
	}))
	logged, stop := s.hosting(router, functions, 0)
	s.Contains(router.told(s.T(), "tool_result").String("error"), "boom")
	stop()

	failed := lines(logged, "a hosted tool failed")
	s.Require().Len(failed, 1)
	s.Contains(failed[0]["error"], "panicked: boom")
	summaries := lines(logged, "so far handled tool calls")
	s.Require().Len(summaries, 1)
	s.EqualValues(1, summaries[0]["errors"])
}

func (s *ToolCallLogSuite) TestACallTheRouterCancelledIsNeitherWarnedAboutNorCounted() {
	started := make(chan struct{})
	router := newPool(s.T(), func(connection *websocket.Conn) {
		_ = connection.WriteJSON(Frame{"type": "tool_call", "id": "call-1", "session_id": "s", "name": "investigate", "arguments": "{}"})
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			return
		}
		_ = connection.WriteJSON(Frame{"type": "tool_cancel", "id": "call-1", "session_id": "s"})
	})
	functions := tools.NewRegistry()
	s.Require().NoError(tools.Register(functions, "investigate", "Take a while", func(ctx context.Context, _ struct{}) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	logged, stop := s.hosting(router, functions, 0)
	router.told(s.T(), "tool_result")
	stop()

	s.Empty(lines(logged, "a hosted tool failed"))
	s.Empty(lines(logged, "so far handled tool calls"))
}

func (s *ToolCallLogSuite) TestADiscardingLoggerLogsNothing() {
	router := newPool(s.T(), calling("weather_lookup", "other", "launch_rocket"))
	worker := waiting(s.T(), router, DispatchOptions{LogEvery: time.Millisecond})
	worker.Host(toolHost{s.registry()}, time.Minute)
	previous := slog.Default()
	logged := &captured{}
	slog.SetDefault(logged.logger(slog.LevelDebug))
	s.T().Cleanup(func() { slog.SetDefault(previous) })
	ctx, cancel := context.WithCancel(s.T().Context())
	stopped := run(s.T(), ctx, worker)
	for range 3 {
		router.told(s.T(), "tool_result")
	}
	cancel()
	_ = stopped()

	s.Empty(logged.String())
}

// ToolCallStatsSuite covers the figures a summary is made of.
type ToolCallStatsSuite struct {
	suite.Suite
}

func TestToolCallStatsSuite(t *testing.T) {
	suite.Run(t, new(ToolCallStatsSuite))
}

func (s *ToolCallStatsSuite) TestTenCallsAreSummedUp() {
	var stats toolCallStats
	for i := range 9 {
		stats.add(time.Duration(10+i)*time.Millisecond, false)
	}
	stats.add(180*time.Millisecond, true)

	summary, ok := stats.summary()

	s.Require().True(ok)
	s.Equal(10, summary.handled)
	s.Equal(1, summary.errors)
	s.Equal(30600*time.Microsecond, summary.average)
	s.Equal(180*time.Millisecond, summary.p99)
	s.Equal(90.0, summary.successRate)
}

func (s *ToolCallStatsSuite) TestNothingNewIsNotSummedUpAgain() {
	var stats toolCallStats
	_, ok := stats.summary()
	s.False(ok, "no calls, no summary")

	stats.add(time.Millisecond, false)
	_, ok = stats.summary()
	s.True(ok)
	_, ok = stats.summary()
	s.False(ok)

	stats.add(time.Millisecond, false)
	summary, ok := stats.summary()
	s.True(ok)
	s.Equal(2, summary.handled, "the count is of every call ever")
}

func (s *ToolCallStatsSuite) TestOneFailureInAThousandDoesNotReadAHundredPercent() {
	var stats toolCallStats
	for i := range 1001 {
		stats.add(time.Millisecond, i == 0)
	}

	summary, _ := stats.summary()

	s.Equal(99.9, summary.successRate)
}

func (s *ToolCallStatsSuite) TestTheP99IsOverTheLatestThousandCalls() {
	var stats toolCallStats
	for range 20 {
		stats.add(time.Hour, false)
	}
	for range timingsKept {
		stats.add(time.Millisecond, false)
	}

	summary, _ := stats.summary()

	s.Equal(time.Millisecond, summary.p99)
	s.Equal(timingsKept+20, summary.handled)
}

func (s *ToolCallStatsSuite) TestDurationsAreRoundedForReading() {
	s.Equal(1200*time.Millisecond, rounded(1234*time.Millisecond))
	s.Equal(3400*time.Microsecond, rounded(3412*time.Microsecond))
	s.Equal(42*time.Millisecond, rounded(42400*time.Microsecond))
}
