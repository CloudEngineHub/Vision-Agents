package api

import (
	"errors"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/shardroute"
)

// acceptTaskForPeer queues a task that a router of another shard sent here. Only
// keyring-authenticated peers (node.Forwarded) may call it; every other caller,
// including staff manage keys, gets 404.
func (s *Server) acceptTaskForPeer(w http.ResponseWriter, r *http.Request) {
	if !node.Forwarded(r.Context()) {
		writeError(w, notFound("the route does not exist"))
		return
	}
	if s.taskReceiver == nil {
		writeError(w, unavailable("this router does not accept tasks from other regions: send the task to another router of this region"))
		return
	}
	accepted, err := s.taskReceiver.Accept(r.Context(), r.Body)
	if refused, ok := errors.AsType[*shardroute.RefusedError](err); ok {
		writeError(w, invalidRequest(refused.Message))
		return
	}
	if err != nil {
		s.logger.ErrorContext(r.Context(), "could not queue a task another shard sent", "error", err)
		writeError(w, unavailable("this router cannot queue the task now: send it again later"))
		return
	}
	writeJSON(w, accepted)
}

// setTasks sets the manager the router publishes tasks with. It wraps local in shard
// routing, so a task published with tasks.InShards is queued by a router of its shard. A
// task that falls back here is counted in shardFallbacks.
func (s *Server) setTasks(local tasks.Manager) {
	options := shardroute.Options{
		Logger: s.logger,
		OnFallback: func(shard, address string, task tasks.Task, err error) {
			s.doneHere(shard, string(task.TaskType()), address, err)
		},
	}
	// A nil *node.Directory would make a non-nil Directory interface.
	if s.directory != nil {
		options.Directory, options.Forwarder = s.directory, s.forwarder
	}
	s.tasks = shardroute.NewManager(local, options)
}

// queueFailure turns the error of queuing a message into the error its hook handles. A
// message already queued is done (nil), and one that no shard of its residency took is
// errResidencyDown.
func queueFailure(err error) error {
	switch {
	case errors.Is(err, tasks.ErrTaskIDConflict), errors.Is(err, tasks.ErrDuplicateTask):
		return nil
	case errors.Is(err, tasks.ErrShardUnavailable):
		return errResidencyDown
	}
	return err
}
