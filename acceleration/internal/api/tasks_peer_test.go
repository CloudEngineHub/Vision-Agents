package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/shardroute"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

func TestOnlyAPeerCanSendATaskToThisRouter(t *testing.T) {
	tr := taskstest.New(t, taskstest.Manual())
	var received []chatinboundtasks.DispatchMessage
	tasks.RegisterFunc(tr.Registry(), func(ctx context.Context, task chatinboundtasks.DispatchMessage) error {
		received = append(received, task)
		return nil
	})

	manageKeys, err := auth.ParseKeySet("m1:secret-manage-key-32-bytes-long!!")
	require.NoError(t, err)
	srv, err := NewServer(Options{
		Permissions:  testPermissions,
		Routers:      map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		ManageKeys:   manageKeys,
		Tasks:        tasks.NewManager(tr),
		TaskReceiver: shardroute.NewReceiver(tr),
	})
	require.NoError(t, err)
	h := srv.Handler()

	payload, err := json.Marshal(chatinboundtasks.DispatchMessage{
		StreamAppPK: 101,
		MessageID:   "msg-1",
		Body:        []byte(`{"type":"message.new"}`),
	})
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"task_type": chatinboundtasks.TypeDispatchMessage,
		"queue":     tasks.QueueEvents,
		"scope":     tasks.ScopeShard,
		"task_id":   "chatinbound:101:msg-1",
		"payload":   json.RawMessage(payload),
	})
	require.NoError(t, err)

	// Unauthenticated request -> 404
	req := httptest.NewRequest(http.MethodPost, shardroute.EventDispatchPath, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Valid Manage JWT -> 404 (peer-only route)
	manageTok, err := auth.SignManageToken("m1", "secret-manage-key-32-bytes-long!!", auth.ManageClaims{
		Scope:     auth.ScopeManage,
		ActorID:   "staff-1",
		ActorName: "Staff",
		IssuedAt:  time.Now(),
		ExpiresAt: time.Now().Add(time.Minute),
	})
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodPost, shardroute.TaskEnqueuePath, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+manageTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Spoofed X-Acceleration-Forwarded header -> 404
	req = httptest.NewRequest(http.MethodPost, shardroute.EventDispatchPath, bytes.NewReader(body))
	req.Header.Set(node.ForwardedHeader, "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Authenticated peer forward via gRPC -> 200 and queued
	resp := peerAsk(t, h, shardroute.EventDispatchPath, body)
	require.Equal(t, int32(http.StatusOK), resp.Status)
	cacheControl := ""
	for _, header := range resp.GetHeaders() {
		if header.GetName() == "Cache-Control" {
			cacheControl = header.GetValues()[0]
		}
	}
	require.Equal(t, "no-store", cacheControl)

	require.NoError(t, tr.Drain(t.Context()))
	require.Len(t, received, 1)
	require.Equal(t, "msg-1", received[0].MessageID)
}

func TestARouterWithoutATaskReceiverAnswersAPeersTaskUnavailable(t *testing.T) {
	srv, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
	})
	require.NoError(t, err)

	resp := peerAsk(t, srv.Handler(), shardroute.TaskEnqueuePath, []byte(`{"task_type":"chatinbound:dispatch_message","payload":{}}`))
	require.Equal(t, int32(http.StatusServiceUnavailable), resp.Status)
	var env apierr.ErrorResponse
	require.NoError(t, json.Unmarshal(resp.Body, &env))
	require.Equal(t, "unavailable", env.Error.Code)
}

// peerAsk forwards body to path on h as a peer of this deployment does.
func peerAsk(t *testing.T, h http.Handler, path string, body []byte) *node.ForwardResponse {
	t.Helper()
	credential := []byte("peer-shared-secret")
	peerSrv := httptest.NewServer(node.Serve(h, [][]byte{credential}))
	t.Cleanup(peerSrv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := node.NewForwarder(nil, credential).Ask(t.Context(), peerSrv.Listener.Addr().String(), req, body)
	require.NoError(t, err)
	return resp
}

type failingEnqueuer struct{ err error }

func (f failingEnqueuer) EnqueueRaw(context.Context, tasks.TaskType, []byte, tasks.Scope, tasks.EnqueueOptions) (tasks.TaskInfo, error) {
	return tasks.TaskInfo{}, f.err
}

func TestAPeerTaskTheRouterRefusesIsAnsweredInvalidRequestWithItsReason(t *testing.T) {
	srv, err := NewServer(Options{
		Permissions:  testPermissions,
		Routers:      map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		TaskReceiver: shardroute.NewReceiver(taskstest.New(t, taskstest.Manual())),
	})
	require.NoError(t, err)

	resp := peerAsk(t, srv.Handler(), shardroute.TaskEnqueuePath, []byte(`{"task_type":"x","queue":"nope","payload":{}}`))

	require.Equal(t, int32(http.StatusBadRequest), resp.Status)
	var env apierr.ErrorResponse
	require.NoError(t, json.Unmarshal(resp.Body, &env))
	require.Equal(t, "invalid_request", env.Error.Code)
	require.Contains(t, env.Error.Message, `the queue "nope" does not exist`)
}

func TestAPeerTaskTheBrokerCannotTakeIsAnsweredUnavailableWithNothingOfTheCause(t *testing.T) {
	srv, err := NewServer(Options{
		Permissions:  testPermissions,
		Routers:      map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		TaskReceiver: shardroute.NewReceiver(failingEnqueuer{err: errors.New("dial tcp 10.0.0.5:6379: connection refused")}),
		Logger:       slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)

	resp := peerAsk(t, srv.Handler(), shardroute.TaskEnqueuePath, []byte(`{"task_type":"x","payload":{}}`))

	require.Equal(t, int32(http.StatusServiceUnavailable), resp.Status)
	require.NotContains(t, string(resp.Body), "10.0.0.5")
	var env apierr.ErrorResponse
	require.NoError(t, json.Unmarshal(resp.Body, &env))
	require.Equal(t, "unavailable", env.Error.Code)
}

func TestQueueFailureAnswersAStrictMessageNoShardTookWithResidencyDown(t *testing.T) {
	tr := taskstest.New(t, taskstest.Manual())
	srv, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Tasks:       tasks.NewManager(tr),
	})
	require.NoError(t, err)

	_, err = srv.tasks.Publish(t.Context(), chatinboundtasks.DispatchMessage{StreamAppPK: 1, MessageID: "m1"},
		tasks.InShards([]string{"eu"}, true))

	var apiErr APIError
	require.ErrorAs(t, queueFailure(err), &apiErr)
	require.Equal(t, errResidencyDown.Code, apiErr.Code)
	require.Equal(t, 0, tr.PendingCount())
}

func TestQueueFailureCountsAMessageAlreadyQueuedAsDone(t *testing.T) {
	tr := taskstest.New(t, taskstest.Manual())
	tasks.RegisterFunc(tr.Registry(), func(context.Context, chatinboundtasks.DispatchMessage) error { return nil })
	srv, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Tasks:       tasks.NewManager(tr),
	})
	require.NoError(t, err)
	publish := func() error {
		_, err := srv.tasks.Publish(t.Context(), chatinboundtasks.DispatchMessage{StreamAppPK: 1, MessageID: "m1"},
			tasks.WithTaskID("chatinbound:1:m1"))
		return queueFailure(err)
	}

	require.NoError(t, publish())
	require.NoError(t, publish())
	require.Equal(t, 1, tr.PendingCount())
}

func TestChatInboundInMemoryFenceAndHeardCache(t *testing.T) {
	tr := taskstest.New(t, taskstest.Manual())
	srv, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Tasks:       tasks.NewManager(tr),
	})
	require.NoError(t, err)

	// Verify settlement fence (in-memory fallback when Redis is absent)
	origin := hookOrigin{app: 77, queuedMessage: "msg-fence-1"}
	answer, settled := srv.answerOnce(t.Context(), origin, messageEvent{ChannelID: "c1"})
	require.True(t, answer)
	require.True(t, settled)

	// Second call is fenced out
	answer, settled = srv.answerOnce(t.Context(), origin, messageEvent{ChannelID: "c1"})
	require.False(t, answer)
	require.True(t, settled)

	// Release allows retry
	srv.unanswered(t.Context(), origin)
	answer, settled = srv.answerOnce(t.Context(), origin, messageEvent{ChannelID: "c1"})
	require.True(t, answer)
	require.True(t, settled)

	// Heard cache round-trip
	require.Nil(t, srv.loadAsyncHeard(t.Context(), 77, "msg-fence-1"))
	srv.saveAsyncHeard(t.Context(), 77, "msg-fence-1", "transcribed hello")
	heard := srv.loadAsyncHeard(t.Context(), 77, "msg-fence-1")
	require.NotNil(t, heard)
	require.Equal(t, "transcribed hello", *heard)
}
