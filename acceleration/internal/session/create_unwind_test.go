//go:build integration

package session

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// judged is a guardrail that asks a model, so a session that has it opens one more model.
const judged = "---\ntype: llm\n---\nNever promise a refund."

// A second Create of an id still being opened is refused before it writes anything, so the
// session row and the call of the first stay as the first wrote them.
func (s *RecordedCreateSuite) TestASecondCreateOfAnIDBeingOpenedLeavesTheFirstsRowAlone() {
	m := s.manager(newQuietEdge(), &stubTTS{emitter: tts.NewEmitter(64)}, nil)
	first, second := s.gatedJoin(), s.gatedJoin()
	edges := make(chan agent.Edge, 2)
	edges <- first
	edges <- second
	m.options.Edge = func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) { return <-edges, nil }
	spec := s.spec(Spec{Origin: OriginBackend, ID: "twice-" + uuid.NewString()})

	opened := make(chan error, 1)
	go func() {
		_, err := m.Create(s.ctx, spec)
		opened <- err
	}()
	s.joined(first)
	refused := make(chan error, 1)
	go func() {
		_, err := m.Create(s.ctx, spec)
		refused <- err
	}()
	// The second Create may be refused at once, or join its call first and be refused later, so
	// the test waits for either.
	select {
	case <-second.joining:
	case err := <-refused:
		refused <- err
	case <-time.After(settleFor):
		s.FailNow("the second Create neither joined nor returned")
	}
	close(first.joined)
	s.Require().NoError(<-opened)
	close(second.joined)
	s.Require().ErrorIs(<-refused, ErrSessionExists)

	s.Require().NoError(m.records.Flush(s.ctx))
	row, err := s.store.Sessions.Get(s.ctx, s.customer, spec.ID)
	s.Require().NoError(err)
	s.Equal(store.SessionRunning, row.State, "the running session's row was closed by the refused one")
	calls, err := s.store.Calls.Select(s.ctx, s.customer, store.CallFilter{SessionID: spec.ID})
	s.Require().NoError(err)
	s.Require().Len(calls, 1, "the refused session recorded a call")
	s.Nil(calls[0].EndedAt)
}

// A Create that fails after its conversation was opened lets the conversation go once. A
// second release, after somebody opened the conversation again, would mark it closed under them.
func (s *RecordedCreateSuite) TestAFailedCreateLetsItsConversationGoOnce() {
	m := s.chatting(s.store, chattest.Client(s.T()))
	m.options.Edge = func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
		return refusingEdge{newQuietEdge()}, nil
	}
	judge := s.judging(m)
	judge.hold = make(chan struct{})
	judge.entered = make(chan struct{})
	id := uuid.NewString()
	caller := routing.Caller{UserID: "employee-1"}

	failed := make(chan error, 1)
	go func() {
		_, err := m.Create(s.ctx, s.spec(Spec{Origin: OriginBackend, ID: id, PersistConversation: true, Caller: caller, Guardrail: judged}))
		failed <- err
	}()
	// The guardrail is closed after the conversation was let go, and before Create returns.
	select {
	case <-judge.entered:
	case err := <-failed:
		s.FailNow("Create returned before it closed the guardrail", "error: %v", err)
	case <-time.After(settleFor):
		s.FailNow("Create never closed the guardrail")
	}
	service, err := m.Conversations()
	s.Require().NoError(err)
	cid := streamapp.AgentChannelType + ":" + id
	_, _, _, err = service.OpenInApp(s.ctx, 0, s.customer, "", cid, caller.UserID, "", nil, "")
	s.Require().NoError(err, "the conversation of the failed session is not free to open")
	close(judge.hold)
	s.Require().Error(<-failed)

	_, _, _, err = service.OpenInApp(s.ctx, 0, s.customer, "", cid, caller.UserID, "", nil, "")
	s.ErrorIs(err, persistent.ErrAlreadyOpen, "the failed Create closed the conversation somebody else had opened")
}

// A session whose agent cannot be built closes the guardrail it opened for it.
func (s *RecordedCreateSuite) TestACreateWhoseAgentCannotBeBuiltClosesItsGuardrail() {
	m := s.manager(newQuietEdge(), &stubTTS{emitter: tts.NewEmitter(64)}, nil)
	m.options.Edge = func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
		return nil, errors.New("the call could not be reached")
	}
	judge := s.judging(m)
	_, err := m.Create(s.ctx, s.spec(Spec{Origin: OriginBackend}))
	s.Require().ErrorContains(err, "the call could not be reached", "a session with no guardrail fails as it did")

	_, err = m.Create(s.ctx, s.spec(Spec{Origin: OriginBackend, Guardrail: judged}))

	s.Require().ErrorContains(err, "the call could not be reached")
	s.Require().True(judge.opened.Load(), "the guardrail was never opened, so this test shows nothing")
	s.True(judge.closed.Load(), "the guardrail's model session is still open")
}

// gatedJoin is a call whose join says it began and then waits to be let through.
func (s *RecordedCreateSuite) gatedJoin() gatedEdge {
	return gatedEdge{newQuietEdge(), make(chan struct{}), make(chan struct{})}
}

// joined waits until edge's session has begun joining its call.
func (s *RecordedCreateSuite) joined(edge gatedEdge) {
	select {
	case <-edge.joining:
	case <-time.After(settleFor):
		s.FailNow("the session never joined its call")
	}
}

// judging routes m's models to stubs. The first model a session opens is its guardrail's, and
// the returned judge reports on it.
func (s *RecordedCreateSuite) judging(m *Manager) *judgeLLM {
	logger := slog.New(slog.DiscardHandler)
	config := stubConfig()
	config.Aliases["llm-fast"] = routing.Alias{Languages: []string{"en"}, RequireRealtime: true}
	judge := &judgeLLM{stubLLM: &stubLLM{reply: `{"violates": 0}`}}
	var models atomic.Int32
	reasoning := llmrouter.NewRegistry()
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) {
		if models.Add(1) == 1 {
			judge.opened.Store(true)
			return judge, nil
		}
		return &stubLLM{reply: "Hello."}, nil
	})
	router, err := llmrouter.New(llmrouter.Options{Config: config, Registry: reasoning, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	m.options.LLM = router
	return judge
}

// judgeLLM is a guardrail's model. It reports whether it was opened and closed, and with hold
// set its Close waits until hold is closed.
type judgeLLM struct {
	*stubLLM
	opened, closed atomic.Bool
	hold, entered  chan struct{}
}

func (j *judgeLLM) Close() error {
	if j.hold != nil {
		close(j.entered)
		<-j.hold
	}
	j.closed.Store(true)
	return nil
}
