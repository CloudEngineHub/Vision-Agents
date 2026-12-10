package agentconfig

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type FloorSuite struct {
	suite.Suite
	logged bytes.Buffer
	logger *slog.Logger
}

func TestFloorSuite(t *testing.T) {
	suite.Run(t, new(FloorSuite))
}

func (s *FloorSuite) SetupTest() {
	s.logged.Reset()
	s.logger = slog.New(slog.NewTextHandler(&s.logged, nil))
}

// asking is a client of a chorus-asr server that answers with handler.
func (s *FloorSuite) asking(handler http.HandlerFunc) *audiofloor.Client {
	server := httptest.NewServer(handler)
	s.T().Cleanup(server.Close)
	return audiofloor.New(server.URL, audiofloor.Opus, server.Client())
}

func (s *FloorSuite) waiting(maxWaitMs int) store.FloorControl {
	return store.FloorControl{Model: store.FloorControlChorusASR, MaxWaitMs: maxWaitMs}
}

// A choice rendered without its wait, or as nothing, would be dropped when a client sends the config back.
func (s *FloorSuite) TestAChoiceRendersAsItIsStored() {
	s.Equal(&schema.FloorControl{Model: new("stream/chorus-asr"), MaxWaitMs: new(1400)}, RenderedFloorControl(s.waiting(1400)))
	s.Equal(&schema.FloorControl{Model: new("stream/chorus-asr")}, RenderedFloorControl(s.waiting(0)))
	s.Equal(&schema.FloorControl{Model: new("flow-controller")},
		RenderedFloorControl(store.FloorControl{Model: store.FloorControlFlowController}))
	s.Nil(RenderedFloorControl(store.FloorControl{}))
}

// A check with no bound of its own would hold an agent's write for as long as the server is stuck.
func (s *FloorSuite) TestAServerThatDoesNotAnswerDoesNotHoldTheWrite() {
	ctx, cancel := context.WithTimeout(s.T().Context(), 20*time.Second)
	defer cancel()
	stuck := s.asking(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	started := time.Now()

	warning, message, ok := FloorComplaint(ctx, stuck, s.logger, s.waiting(800), store.FloorControl{})

	s.True(ok, message)
	s.Contains(warning, "the router did not check floor_control.max_wait_ms")
	s.Less(time.Since(started), 10*time.Second)
}

// Nobody reads the warning a config's write drops, so a server that is down has to show in the log.
func (s *FloorSuite) TestAServerThatCouldNotBeAskedIsLogged() {
	down := s.asking(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })

	_, _, ok := FloorComplaint(s.T().Context(), down, s.logger, s.waiting(800), store.FloorControl{})

	s.True(ok)
	s.Contains(s.logged.String(), "level=WARN")
	s.Contains(s.logged.String(), "could not check an agent's floor_control.max_wait_ms against the chorus-asr server")
}

// A stored wait stays editable on a router that lost its server, which would panic if it were asked.
func (s *FloorSuite) TestAWaitIsKeptOnARouterWithNoServer() {
	warning, message, ok := FloorComplaint(s.T().Context(), nil, s.logger, s.waiting(800), store.FloorControl{})

	s.True(ok, message)
	s.Empty(warning)
}

// The opt-out and the server's default point have no wait to check, so a server that is down warns of nothing.
func (s *FloorSuite) TestAChoiceWithNoWaitToCheckAsksNothing() {
	down := s.asking(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	for _, chosen := range []store.FloorControl{
		s.waiting(0),
		{Model: store.FloorControlFlowController, MaxWaitMs: 800},
	} {
		warning, message, ok := FloorComplaint(s.T().Context(), down, s.logger, chosen, store.FloorControl{})

		s.True(ok, message)
		s.Empty(warning, chosen.Model)
		s.Empty(s.logged.String(), chosen.Model)
	}
}
