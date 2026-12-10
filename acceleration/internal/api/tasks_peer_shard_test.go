//go:build integration

package api

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/shardroute"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// TaskShardSuite queues tasks through a router's own task manager, on a real node directory.
type TaskShardSuite struct {
	RouterSuite
}

func TestTaskShardSuite(t *testing.T) {
	runSuite(t, new(TaskShardSuite))
}

// queue is a runner that takes chat messages.
func (s *TaskShardSuite) queue() *taskstest.Runner {
	runner := taskstest.New(s.T(), taskstest.Manual())
	tasks.RegisterFunc(runner.Registry(), func(context.Context, chatinboundtasks.DispatchMessage) error { return nil })
	return runner
}

// nodeIn is a router in shard that queues its own tasks on runner, and whose task route
// queues what other routers send it on received.
func (s *TaskShardSuite) nodeIn(shard string, runner, received *taskstest.Runner) *Server {
	logger := slog.New(slog.DiscardHandler)
	listener := s.unstartedNode()
	options := Options{
		Routers:     s.modalities,
		Tasks:       tasks.NewManager(runner),
		Directory:   s.nodeDirectory(listener, shard, logger),
		Secrets:     s.sealer,
		Logger:      logger,
		Permissions: testPermissions,
	}
	if received != nil {
		options.TaskReceiver = shardroute.NewReceiver(received)
	}
	server := s.newNode(shard, logger, options)
	_, accepted := s.sealer.Derive(node.CredentialPurpose)
	listener.Config.Handler = node.Serve(server.Handler(), accepted)
	listener.Start()
	s.T().Cleanup(listener.Close)
	return server
}

// A router does not reach the nodes of another shard, so a strict task for one is refused though
// a router of it is up.
func (s *TaskShardSuite) TestAStrictMessageForAnotherShardIsRefused() {
	local, remote := s.queue(), s.queue()
	here := s.nodeIn("here-"+uuid.NewString(), local, nil)
	there := "there-" + uuid.NewString()
	s.nodeIn(there, s.queue(), remote)

	_, err := here.tasks.Publish(s.T().Context(), chatinboundtasks.DispatchMessage{StreamAppPK: 1, MessageID: "m1"},
		tasks.InShards([]string{there}, true))

	s.Require().ErrorIs(err, tasks.ErrShardUnavailable)
	s.Equal(0, remote.PendingCount())
	s.Equal(0, local.PendingCount())
}

func (s *TaskShardSuite) TestAMessageForAShardWithNoRouterUpIsQueuedHereAndCounted() {
	local := s.queue()
	here := s.nodeIn("here-"+uuid.NewString(), local, nil)
	nowhere := "nowhere-" + uuid.NewString()
	work := string(chatinboundtasks.TypeDispatchMessage)
	before := testutil.ToFloat64(shardFallbacks.WithLabelValues(nowhere, work))

	_, err := here.tasks.Publish(s.T().Context(), chatinboundtasks.DispatchMessage{StreamAppPK: 1, MessageID: "m2"},
		tasks.InShards([]string{nowhere}, false))

	s.Require().NoError(err)
	s.Equal(1, local.PendingCount())
	s.Equal(before+1, testutil.ToFloat64(shardFallbacks.WithLabelValues(nowhere, work)))
}
