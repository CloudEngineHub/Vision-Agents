package streamedge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	rtc "github.com/GetStream/getstream-go-webrtc"
	"github.com/GetStream/getstream-go-webrtc/coordinator"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

// The message Stream's JoinCall answers on a server that runs no video, as a staging app
// answered it.
const noVideoRefusal = `JoinCall failed with error: \"video is not enabled on this server\"`

// joinAnswered is the error the edge's join of call-1 returns when Stream's coordinator
// answers fast_join with status and body, read through the SDK as a real join reads it.
func (s *StreamEdgeSuite) joinAnswered(status int, body string) error {
	coordinatorAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/video/call/agent/call-1/fast_join" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	s.T().Cleanup(coordinatorAPI.Close)
	return s.joinAt(s.ctx, coordinatorAPI.URL)
}

// joinAt is the error the edge's join of call-1 returns with Stream's coordinator at address.
func (s *StreamEdgeSuite) joinAt(ctx context.Context, address string) error {
	edge, err := New(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key", UserToken: "token"})
	s.Require().NoError(err)
	client, err := rtc.NewClient("key", rtc.User{ID: "agent"}, rtc.StaticToken("token"),
		rtc.WithoutCoordinatorWS(),
		rtc.WithCoordinatorOptions(coordinator.ApiURL(address)))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = client.Close() })

	info, voice, err := edge.voice()
	s.Require().NoError(err)
	joined, err := edge.joinCall(ctx, client.Call(defaultCallType, "call-1"), info, voice)
	s.Require().Error(err)
	s.Nil(joined)
	return err
}

func (s *StreamEdgeSuite) TestTheEdgesJoinMarksAServerWithNoVideo() {
	// Catches Join calling the SDK's join directly, so the refusal never gets its mark, however
	// well the classification itself works.
	coordinatorAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":17,"message":"` + noVideoRefusal + `","StatusCode":403}`))
	}))
	s.T().Cleanup(coordinatorAPI.Close)
	edge, err := New(Options{CallID: "call-1", User: User{ID: "agent"}, APIKey: "key", UserToken: "token",
		clientOptions: []rtc.Option{rtc.WithoutCoordinatorWS(),
			rtc.WithCoordinatorOptions(coordinator.ApiURL(coordinatorAPI.URL))}})
	s.Require().NoError(err)

	err = edge.Join(s.ctx)

	s.Require().Error(err)
	s.Nil(edge.client, "a failed join left the SDK client open")
	s.ErrorIs(err, agent.ErrNoVideo)
	s.Equal(`streamedge: join agent:call-1: fast join call agent:call-1: code: 17, status: 403, message: JoinCall failed with error: `+
		`"video is not enabled on this server"`, err.Error())
}

func (s *StreamEdgeSuite) TestAJoinRefusedForAServerWithNoVideoIsNoVideoInStreamsOwnWords() {
	// Catches the refusal of an app whose server runs no video counted as the router failing,
	// and its mark changing the words the caller is answered with.
	err := s.joinAnswered(http.StatusForbidden,
		`{"code":17,"message":"`+noVideoRefusal+`","StatusCode":403,"duration":"0.00ms","more_info":""}`)

	s.ErrorIs(err, agent.ErrNoVideo)
	s.NotErrorIs(err, agent.ErrCallLeft, "the mark is every error")
	refused, ok := errors.AsType[*coordinator.Error](err)
	s.Require().True(ok, "the mark hides Stream's refusal")
	s.Equal(17, refused.Code)
	s.Equal(`streamedge: join agent:call-1: fast join call agent:call-1: code: 17, status: 403, message: JoinCall failed with error: `+
		`"video is not enabled on this server"`, err.Error())
}

func (s *StreamEdgeSuite) TestAJoinRefusedAfterFastJoinFallbackIsNoVideo() {
	// Catches a deployment with fast_join disabled (code 143) falling back to legacy /join
	// and losing the ErrNoVideo classification on the fallback refusal.
	var mu sync.Mutex
	var paths []string
	coordinatorAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/video/call/agent/call-1/fast_join":
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":143,"message":"FastJoinCall failed with error: \"fast join is disabled\"","StatusCode":404}`))
		case "/api/v2/video/call/agent/call-1/join":
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":17,"message":"` + noVideoRefusal + `","StatusCode":403}`))
		default:
			http.NotFound(w, r)
		}
	}))
	s.T().Cleanup(coordinatorAPI.Close)

	err := s.joinAt(s.ctx, coordinatorAPI.URL)

	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	s.Equal([]string{"/api/v2/video/call/agent/call-1/fast_join", "/api/v2/video/call/agent/call-1/join"}, got)
	s.ErrorIs(err, agent.ErrNoVideo)
	s.Equal(`streamedge: join agent:call-1: join call agent:call-1: code: 17, status: 403, message: JoinCall failed with error: `+
		`"video is not enabled on this server"`, err.Error())
}

func (s *StreamEdgeSuite) TestAJoinRefusedForAnAccountWithVideoOffIsNoVideo() {
	// Catches an account with Video off, the same refusal at the account rather than the
	// server, counted as the router failing.
	err := s.joinAnswered(http.StatusForbidden,
		`{"code":17,"message":"JoinCall failed with error: \"video is not enabled for your account\"","StatusCode":403}`)

	s.ErrorIs(err, agent.ErrNoVideo)
	s.ErrorContains(err, `message: JoinCall failed with error: "video is not enabled for your account"`)
}

func (s *StreamEdgeSuite) TestAJoinThePermissionsRefuseIsNotNoVideo() {
	// Catches every Not Allowed answer taken for a server with no video: a call type's grants
	// refuse a join under the same code.
	err := s.joinAnswered(http.StatusForbidden, `{"code":17,"message":"JoinCall failed with error: \"User 'agent' `+
		`with role 'user' is not allowed to perform action JoinCall in scope 'video:agent'\"","StatusCode":403}`)

	s.NotErrorIs(err, agent.ErrNoVideo)
	s.ErrorContains(err, "is not allowed to perform action JoinCall")
}

func (s *StreamEdgeSuite) TestTheNoVideoWordsUnderAnotherCodeAreNotNoVideo() {
	// Catches the words alone taken for the refusal, whatever Stream's code says it is.
	err := s.joinAnswered(http.StatusBadRequest, `{"code":4,"message":"`+noVideoRefusal+`","StatusCode":400}`)

	s.NotErrorIs(err, agent.ErrNoVideo)
	s.ErrorContains(err, "video is not enabled on this server")

	// A code past the Not Allowed one is not it either.
	err = s.joinAnswered(http.StatusBadRequest, `{"code":99,"message":"`+noVideoRefusal+`","StatusCode":400}`)

	s.NotErrorIs(err, agent.ErrNoVideo)
}

func (s *StreamEdgeSuite) TestAJoinThatNeverReachedStreamIsNotNoVideo() {
	// Catches a failure with no answer from Stream, such as a coordinator out of reach, read
	// as a refusal, or the check failing on an error that is not Stream's.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()

	err := s.joinAt(ctx, gone.URL)

	s.NotErrorIs(err, agent.ErrNoVideo)
	_, fromStream := errors.AsType[*coordinator.Error](err)
	s.False(fromStream, "the coordinator out of reach answered")
}
