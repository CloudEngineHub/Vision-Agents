package shardroute

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

type sampleEventTask struct {
	ID string `json:"id"`
}

func (sampleEventTask) TaskType() tasks.TaskType { return "test:peer_event" }
func (sampleEventTask) Queue() tasks.Queue       { return tasks.QueueEvents }
func (sampleEventTask) Scope() tasks.Scope       { return tasks.ScopeShard }

type sampleMaintenanceTask struct {
	ID string `json:"id"`
}

func (sampleMaintenanceTask) TaskType() tasks.TaskType { return "test:peer_maintenance" }
func (sampleMaintenanceTask) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (sampleMaintenanceTask) Scope() tasks.Scope       { return tasks.ScopeShard }

type sampleGlobalTask struct {
	ID string `json:"id"`
}

func (sampleGlobalTask) TaskType() tasks.TaskType { return "test:peer_global" }
func (sampleGlobalTask) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (sampleGlobalTask) Scope() tasks.Scope       { return tasks.ScopeGlobal }

// sampleNewTask is a task this router knows and the router of the other shard does not, as
// during a rolling deploy.
type sampleNewTask struct {
	ID string `json:"id"`
}

func (sampleNewTask) TaskType() tasks.TaskType { return "test:peer_new" }
func (sampleNewTask) Queue() tasks.Queue       { return tasks.QueueEvents }
func (sampleNewTask) Scope() tasks.Scope       { return tasks.ScopeShard }

// shards is a Directory that knows a fixed node for each shard.
type shards struct {
	here  string
	nodes map[string]string
}

func (d shards) Shard() string { return d.here }

func (d shards) NodeInShard(_ context.Context, shard string) (string, error) {
	return d.nodes[shard], nil
}

type failingEnqueuer struct {
	err error
}

func (f failingEnqueuer) EnqueueRaw(context.Context, tasks.TaskType, []byte, tasks.Scope, tasks.EnqueueOptions) (tasks.TaskInfo, error) {
	return tasks.TaskInfo{}, f.err
}

type ShardRouteSuite struct {
	suite.Suite
	credential []byte
	runner     *taskstest.Runner
	received   []sampleEventTask
	maint      []sampleMaintenanceTask
	receiver   *Receiver
	forwarder  *node.Forwarder
	local      *taskstest.Runner
	localGot   []sampleEventTask
	mu         sync.Mutex
	paths      []string
	// fallbackErr is the error of the last task that fell back here.
	fallbackErr error
}

func TestShardRouteSuite(t *testing.T) {
	suite.Run(t, new(ShardRouteSuite))
}

func (s *ShardRouteSuite) SetupTest() {
	s.credential = []byte("peer-shared-secret")
	s.runner = taskstest.New(s.T(), taskstest.Manual())
	s.received, s.maint, s.paths, s.localGot = nil, nil, nil, nil
	tasks.RegisterFunc(s.runner.Registry(), func(_ context.Context, task sampleEventTask) error {
		s.received = append(s.received, task)
		return nil
	})
	tasks.RegisterFunc(s.runner.Registry(), func(_ context.Context, task sampleMaintenanceTask) error {
		s.maint = append(s.maint, task)
		return nil
	})
	s.receiver = NewReceiver(s.runner)
	s.forwarder = node.NewForwarder(slog.New(slog.DiscardHandler), s.credential)

	s.local = taskstest.New(s.T(), taskstest.Manual())
	tasks.RegisterFunc(s.local.Registry(), func(_ context.Context, task sampleEventTask) error {
		s.localGot = append(s.localGot, task)
		return nil
	})
	tasks.RegisterFunc(s.local.Registry(), func(context.Context, sampleMaintenanceTask) error { return nil })
	tasks.RegisterFunc(s.local.Registry(), func(context.Context, sampleGlobalTask) error { return nil })
	tasks.RegisterFunc(s.local.Registry(), func(context.Context, sampleNewTask) error { return nil })
	s.fallbackErr = nil
}

// peerRouter is a router of another shard that queues what it is sent on h. As the
// router's own route does, it answers 400 with the message of a refusal, 503 for any other
// failure, and 200 for a queued task.
func (s *ShardRouteSuite) peerRouter(h *Receiver) string {
	served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		accepted, err := h.Accept(r.Context(), r.Body)
		if refused, ok := errors.AsType[*RefusedError](err); ok {
			w.WriteHeader(http.StatusBadRequest)
			s.NoError(json.NewEncoder(w).Encode(map[string]map[string]string{"error": {"message": refused.Message}}))
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.NoError(json.NewEncoder(w).Encode(accepted))
	})
	srv := httptest.NewServer(node.Serve(served, [][]byte{s.credential}))
	s.T().Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// routed returns the local manager, routing by shard through a directory of the routers in
// nodes, and the shard and task type of each task that fell back here.
func (s *ShardRouteSuite) routed(nodes map[string]string) (tasks.Manager, *[]string) {
	var fellBack []string
	return NewManager(tasks.NewManager(s.local), Options{
		Directory: shards{here: "us", nodes: nodes},
		Forwarder: s.forwarder,
		Logger:    slog.New(slog.DiscardHandler),
		OnFallback: func(shard, _ string, task tasks.Task, err error) {
			fellBack = append(fellBack, shard+"/"+string(task.TaskType()))
			s.fallbackErr = err
		},
	}), &fellBack
}

func (s *ShardRouteSuite) accept(body string) (Accepted, error) {
	return s.receiver.Accept(s.T().Context(), strings.NewReader(body))
}

// refusal is the message the receiver refuses body with; the test fails if it does not.
func (s *ShardRouteSuite) refusal(body string) string {
	s.T().Helper()
	_, err := s.accept(body)
	refused, ok := errors.AsType[*RefusedError](err)
	s.Require().True(ok, "want a refusal, got %v", err)
	s.Equal(0, s.runner.PendingCount())
	return refused.Message
}

// takes checks that the receiver queues body.
func (s *ShardRouteSuite) takes(body string) {
	s.T().Helper()
	_, err := s.accept(body)
	s.Require().NoError(err)
}

func (s *ShardRouteSuite) TestATaskThatIsNotJSONIsRefused() {
	s.Equal("the task must be a JSON object with task_type", s.refusal(`{not json`))
}

func (s *ShardRouteSuite) TestATaskWithNoTypeIsRefused() {
	s.Equal("task_type must not be empty", s.refusal(`{"queue":"events","payload":{}}`))
}

func (s *ShardRouteSuite) TestATaskOnAnUnknownQueueIsRefused() {
	s.Equal(`the queue "no_such_queue" does not exist`, s.refusal(`{"task_type":"test:peer_event","queue":"no_such_queue","payload":{"id":"1"}}`))
}

func (s *ShardRouteSuite) TestATaskWithAnUnknownScopeIsRefused() {
	s.Equal(`the scope "mars" does not exist: use "shard" or "global"`, s.refusal(`{"task_type":"test:peer_event","scope":"mars","payload":{"id":"1"}}`))
}

func (s *ShardRouteSuite) TestATaskWhoseQueueDoesNotTakeItsScopeIsRefused() {
	s.Equal(`the scope "global" is not available for the queue "events"`, s.refusal(`{"task_type":"test:peer_event","queue":"events","scope":"global","payload":{"id":"1"}}`))
}

func (s *ShardRouteSuite) TestATaskOfAnUnknownTypeIsRefused() {
	s.Equal(`the task type "no:such_task" does not exist`, s.refusal(`{"task_type":"no:such_task","payload":{}}`))
}

func (s *ShardRouteSuite) TestMaxRetryMustBeBetween0And20() {
	const want = "max_retry must be 0 or higher and 20 or lower"
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","max_retry":-1,"payload":{"id":"1"}}`))
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","max_retry":21,"payload":{"id":"1"}}`))
	s.takes(`{"task_type":"test:peer_event","max_retry":20,"payload":{"id":"1"}}`)
}

func (s *ShardRouteSuite) TestTimeoutMustBeAtMostHalfAnHour() {
	const want = "timeout_ms must be 0 or higher and 1800000 or lower"
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","timeout_ms":-1,"payload":{"id":"1"}}`))
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","timeout_ms":1800001,"payload":{"id":"1"}}`))
	s.takes(`{"task_type":"test:peer_event","timeout_ms":1800000,"payload":{"id":"1"}}`)
}

func (s *ShardRouteSuite) TestProcessInMustBeAtMostADay() {
	const want = "process_in_ms must be 0 or higher and 86400000 or lower"
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","process_in_ms":-1,"payload":{"id":"1"}}`))
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","process_in_ms":86400001,"payload":{"id":"1"}}`))
	s.takes(`{"task_type":"test:peer_event","process_in_ms":86400000,"payload":{"id":"1"}}`)
}

func (s *ShardRouteSuite) TestUniqueMustBeAtMostADay() {
	const want = "unique_ms must be 0 or higher and 86400000 or lower"
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","unique_ms":-1,"payload":{"id":"1"}}`))
	s.Equal(want, s.refusal(`{"task_type":"test:peer_event","unique_ms":86400001,"payload":{"id":"1"}}`))
	s.takes(`{"task_type":"test:peer_event","unique_ms":86400000,"payload":{"id":"1"}}`)
}

func (s *ShardRouteSuite) TestATaskLargerThanTheLimitIsRefusedBeforeItIsQueued() {
	prefix := `{"task_type":"test:peer_event","pad":"`
	suffix := `","payload":{"id":"1"}}`
	body := prefix + strings.Repeat("a", bodyLimit+1-len(prefix)-len(suffix)) + suffix

	s.Equal("the task must have 2097152 bytes or fewer", s.refusal(body))
}

func (s *ShardRouteSuite) TestATaskTheBrokerCannotTakeIsAFailureNotARefusal() {
	s.receiver = NewReceiver(failingEnqueuer{err: errors.New("dial tcp 10.0.0.5:6379: connection refused")})

	_, err := s.accept(`{"task_type":"test:peer_event","payload":{"id":"1"}}`)

	s.Require().Error(err)
	_, refused := errors.AsType[*RefusedError](err)
	s.False(refused)
}

func (s *ShardRouteSuite) TestATaskIsQueuedOnceForItsTaskID() {
	body := `{"task_type":"test:peer_event","task_id":"evt-1","payload":{"id":"evt-1"}}`

	first, err := s.accept(body)
	s.Require().NoError(err)
	s.Equal(tasks.QueueEvents, first.Queue)
	s.False(first.Duplicate)
	second, err := s.accept(body)
	s.Require().NoError(err)
	s.True(second.Duplicate)

	s.Require().NoError(s.runner.Drain(s.T().Context()))
	s.Require().Len(s.received, 1)
	s.Equal("evt-1", s.received[0].ID)
}

func (s *ShardRouteSuite) TestATaskNamingNoQueueScopeOrOptionsGetsTheDefaults() {
	_, err := s.accept(`{"task_type":"test:peer_event","payload":{"id":"d"}}`)
	s.Require().NoError(err)
	s.Require().NoError(s.runner.Drain(s.T().Context()))

	recs := taskstest.Recorded[sampleEventTask](s.runner)
	s.Require().Len(recs, 1)
	s.Equal(tasks.QueueEvents, recs[0].Options.Queue)
	s.Equal(tasks.ScopeShard, recs[0].Scope)
	s.Equal(3, recs[0].Options.MaxRetry)
	s.False(recs[0].Options.HasRetry)
	s.Equal(2*time.Minute, recs[0].Options.Timeout)
}

func (s *ShardRouteSuite) TestATaskWithNoShardIsQueuedHere() {
	m, _ := s.routed(nil)

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "local-1"}, tasks.WithTaskID("dup-local"))
	s.Require().NoError(err)
	_, err = m.Publish(s.T().Context(), sampleEventTask{ID: "local-1"}, tasks.WithTaskID("dup-local"))
	s.Require().ErrorIs(err, tasks.ErrTaskIDConflict)

	s.Require().NoError(s.local.Drain(s.T().Context()))
	s.Require().Len(s.localGot, 1)
	s.Equal("local-1", s.localGot[0].ID)
}

func (s *ShardRouteSuite) TestTasksForAnotherShardAreQueuedByTheNodeItsDirectoryNames() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})
	eu := tasks.InShards([]string{"eu"}, true)

	id, err := m.Publish(s.T().Context(), sampleEventTask{ID: "remote-evt"}, tasks.WithTaskID("remote-evt-id"), eu)
	s.Require().NoError(err)
	s.Equal("remote-evt-id", id)
	_, err = m.Publish(s.T().Context(), sampleMaintenanceTask{ID: "remote-maint"}, eu)
	s.Require().NoError(err)

	s.Equal(0, s.local.PendingCount())
	s.Require().NoError(s.runner.Drain(s.T().Context()))
	s.Require().Len(s.received, 1)
	s.Equal("remote-evt", s.received[0].ID)
	s.Require().Len(s.maint, 1)
	s.Equal("remote-maint", s.maint[0].ID)
	s.Equal([]string{EventDispatchPath, TaskEnqueuePath}, s.paths)
}

func (s *ShardRouteSuite) TestATaskAnotherShardAlreadyHoldsIsATaskIDConflict() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})
	publish := func() error {
		_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "dup"}, tasks.WithTaskID("dup-id"), tasks.InShards([]string{"eu"}, true))
		return err
	}

	s.Require().NoError(publish())
	s.Require().ErrorIs(publish(), tasks.ErrTaskIDConflict)
	s.Equal(1, s.runner.PendingCount())
}

func (s *ShardRouteSuite) TestAGlobalTaskIsQueuedHereWhateverItsShards() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleGlobalTask{ID: "g"}, tasks.InShards([]string{"eu"}, true))

	s.Require().NoError(err)
	s.Equal(1, s.local.PendingCount())
	s.Empty(s.paths)
}

func (s *ShardRouteSuite) TestATaskForAnotherShardArrivesWithItsOptions() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleMaintenanceTask{ID: "opts-1"},
		tasks.WithMaxRetry(5),
		tasks.WithTimeout(30*time.Second),
		tasks.WithProcessIn(time.Minute),
		tasks.WithUnique(time.Hour),
		tasks.InShards([]string{"eu"}, true),
	)
	s.Require().NoError(err)
	s.runner.Advance(time.Minute)
	s.Require().NoError(s.runner.Drain(s.T().Context()))

	recs := taskstest.Recorded[sampleMaintenanceTask](s.runner)
	s.Require().Len(recs, 1)
	s.Equal(tasks.ScopeShard, recs[0].Scope)
	s.Equal(5, recs[0].Options.MaxRetry)
	s.True(recs[0].Options.HasRetry)
	s.Equal(30*time.Second, recs[0].Options.Timeout)
	s.Equal(time.Minute, recs[0].Options.ProcessIn)
	s.Equal(time.Hour, recs[0].Options.UniqueTTL)
}

func (s *ShardRouteSuite) TestATaskForAnotherShardKeepsTheTimeItIsDueAt() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleMaintenanceTask{ID: "at-1"},
		tasks.WithProcessAt(time.Now().Add(time.Hour)), tasks.InShards([]string{"eu"}, true))
	s.Require().NoError(err)
	s.runner.Advance(time.Hour + time.Minute)
	s.Require().NoError(s.runner.Drain(s.T().Context()))

	recs := taskstest.Recorded[sampleMaintenanceTask](s.runner)
	s.Require().Len(recs, 1)
	s.InDelta(time.Hour, recs[0].Options.ProcessIn, float64(time.Minute))
}

func (s *ShardRouteSuite) TestATaskWithARetentionIsNotSentToAnotherShard() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleMaintenanceTask{ID: "r"}, tasks.WithRetention(time.Hour), tasks.InShards([]string{"eu"}, false))

	s.Require().ErrorIs(err, errRetention)
	s.Empty(s.paths)
	s.Equal(0, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestATaskWithARetentionWhoseFirstShardIsThisOneIsQueuedHere() {
	m, _ := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleMaintenanceTask{ID: "r"}, tasks.WithRetention(time.Hour), tasks.InShards([]string{"us", "eu"}, true))

	s.Require().NoError(err)
	s.Empty(s.paths)
	s.Equal(1, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestATaskAnotherShardRefusesFallsBackHereWithTheReason() {
	m, fellBack := s.routed(map[string]string{"eu": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleNewTask{ID: "new-1"}, tasks.InShards([]string{"eu"}, false))

	s.Require().NoError(err)
	s.Equal([]string{"eu/test:peer_new"}, *fellBack)
	s.Require().Error(s.fallbackErr)
	s.Contains(s.fallbackErr.Error(), `the task type \"test:peer_new\" does not exist`)
	s.Equal(1, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestAShardWhoseQueueIsDownLeavesTheTaskHereWhenPlacementIsNotStrict() {
	down := s.peerRouter(NewReceiver(failingEnqueuer{err: errors.New("redis down")}))
	m, fellBack := s.routed(map[string]string{"eu": down})

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "fallback-1"}, tasks.InShards([]string{"eu"}, false))

	s.Require().NoError(err)
	s.Equal([]string{"eu/test:peer_event"}, *fellBack)
	s.Require().NoError(s.local.Drain(s.T().Context()))
	s.Require().Len(s.localGot, 1)
	s.Equal("fallback-1", s.localGot[0].ID)
}

func (s *ShardRouteSuite) TestAShardWhoseQueueIsDownMakesAStrictTaskUnavailable() {
	down := s.peerRouter(NewReceiver(failingEnqueuer{err: errors.New("redis down")}))
	m, fellBack := s.routed(map[string]string{"eu": down})

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "strict-1"}, tasks.InShards([]string{"eu"}, true))

	s.Require().ErrorIs(err, tasks.ErrShardUnavailable)
	s.Empty(*fellBack)
	s.Equal(0, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestAStrictTaskGoesOnToTheNextShardWhenOneHasNoRouterUp() {
	m, fellBack := s.routed(map[string]string{"de": s.peerRouter(s.receiver)})

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "next-1"}, tasks.InShards([]string{"eu", "de"}, true))

	s.Require().NoError(err)
	s.Empty(*fellBack)
	s.Equal(0, s.local.PendingCount())
	s.Equal(1, s.runner.PendingCount())
}

func (s *ShardRouteSuite) TestAShardWithNoRouterUpLeavesTheTaskHereWhenPlacementIsNotStrict() {
	m, fellBack := s.routed(nil)

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "none-1"}, tasks.InShards([]string{"eu"}, false))

	s.Require().NoError(err)
	s.Equal([]string{"eu/test:peer_event"}, *fellBack)
	s.Equal(1, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestWithoutADirectoryAStrictTaskForAnotherShardIsUnavailable() {
	m := NewManager(tasks.NewManager(s.local), Options{Logger: slog.New(slog.DiscardHandler)})

	_, err := m.Publish(s.T().Context(), sampleEventTask{ID: "x"}, tasks.InShards([]string{"eu"}, true))

	s.Require().ErrorIs(err, tasks.ErrShardUnavailable)
	s.Equal(0, s.local.PendingCount())
}

func (s *ShardRouteSuite) TestWithoutALocalManagerThereIsNone() {
	s.Nil(NewManager(nil, Options{}))
}
