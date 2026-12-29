package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
)

type unpaidLeaseGate struct{ err error }

func (g unpaidLeaseGate) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{}, nil
}

func (g unpaidLeaseGate) Reserve(routing.Owner, uuid.UUID, int64, time.Duration) error {
	return g.err
}

func (g unpaidLeaseGate) Release(uuid.UUID) {}

func (s *AgentSuite) TestLoseNativeWriteSkipsRetryOnNonTransientMoneyOrQuotaRefusal() {
	registry := stsrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (sts.STS, error) { return newStubSTS(""), nil })
	router, err := stsrouter.New(stsrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider:  "stub",
				Model:     "stub-sts",
				Languages: []string{"en"},
			}},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	for _, tc := range []struct {
		name      string
		err       error
		wantRetry bool
	}{
		{"no credits", policy.ErrNoCredits, false},
		{"budget spent", policy.ErrBudgetSpent, false},
		{"suspended", policy.ErrSuspended, false},
		{"quota exhausted", fmt.Errorf("quota: %w", quota.ErrExhausted), false},
		{"transient spend check unavailable", policy.Refusal(policy.Code(policy.ErrSpendCheckUnavailable), true), true},
		{"transport write failure", errors.New("broken pipe"), true},
	} {
		session, err := router.Start(s.ctx, stsrouter.Request{CustomerID: "acme", Target: "stub/stub-sts"})
		s.Require().NoError(err, tc.name)
		s.T().Cleanup(func() { _ = session.Close() })

		pipe := &pipeline{}
		emitter := NewEmitter(4)
		s.T().Cleanup(emitter.Close)
		a := &Agent{
			logger:  slog.New(slog.DiscardHandler),
			emitter: emitter,
			sts:     session,
			pipe:    pipe,
		}
		a.loseNativeWrite(session, tc.err)
		s.Equal(tc.wantRetry, pipe.writeFailed.Load(), tc.name)
		if !tc.wantRetry {
			// Because session was not closed by unpaid(), loseNativeWrite must still report
			// the refusal via a.fail instead of silently dropping it.
			select {
			case ev := <-emitter.Events():
				reported, ok := ev.(Error)
				s.Require().True(ok, "%s: expected agent.Error, got %T", tc.name, ev)
				s.ErrorIs(reported.Err, tc.err, tc.name)
			default:
				s.FailNowf("missing agent.Error", "%s: undelivered refusal was dropped", tc.name)
			}
		}
	}
}

func (s *AgentSuite) TestFollowNativeSuppressesOnlyRefusalsAlreadyDeliveredOnEvents() {
	registry := stsrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (sts.STS, error) { return newStubSTS(""), nil })
	router, err := stsrouter.New(stsrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider:  "stub",
				Model:     "stub-sts",
				Languages: []string{"en"},
				Price:     routing.Price{PerMillionInputTokens: 1},
			}},
		},
		Registry: registry,
		Store:    &store.Store{},
		Gate:     unpaidLeaseGate{err: policy.ErrNoCredits},
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	s.join(false)
	s.agent.mu.Lock()
	h := s.agent.harness
	s.agent.mu.Unlock()

	seedPending := func() {
		h.Filter("seed", `<ask skill="unknown_skill">check</ask>`)
		h.Flush()
		s.Require().True(h.Pending())
	}

	// Case 1: unpaid() closes the session and emits sts.Error on Events() while the pipeline
	// consumer is live; followNative and loseNativeWrite must suppress duplicate a.fail.
	unpaidSession, err := router.Start(s.ctx, stsrouter.Request{CustomerID: "acme", Target: "stub/stub-sts"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = unpaidSession.Close() })

	seedPending()
	s.agent.mu.Lock()
	s.agent.sts = unpaidSession
	s.agent.mu.Unlock()
	s.Require().NoError(s.agent.followNative(), "unpaid refusal delivered on a live Events() consumer must not also be returned to followUp")
	s.True(unpaidSession.ClosedUnpaid())
	var events []sts.Event
	for ev := range unpaidSession.Events() {
		events = append(events, ev)
	}
	s.Require().Len(events, 1)
	reported, ok := events[0].(sts.Error)
	s.Require().True(ok)
	s.ErrorIs(reported.Err, policy.ErrNoCredits)

	// Verify loseNativeWrite suppresses duplicate a.fail when unpaidSession is live and
	// reports a.fail when the pipeline context has been cancelled.
	livePipe := &pipeline{ctx: s.ctx}
	liveEmitter := NewEmitter(4)
	s.T().Cleanup(liveEmitter.Close)
	liveAgent := &Agent{
		logger:  slog.New(slog.DiscardHandler),
		emitter: liveEmitter,
		sts:     unpaidSession,
		pipe:    livePipe,
	}
	liveAgent.loseNativeWrite(unpaidSession, policy.ErrNoCredits)
	s.False(livePipe.writeFailed.Load())
	select {
	case ev := <-liveEmitter.Events():
		s.FailNowf("unexpected agent.Error", "live unpaid-closed session emitted duplicate error: %T", ev)
	default:
	}

	cancelledCtx, cancel := context.WithCancel(s.ctx)
	cancel()
	cancelledPipe := &pipeline{ctx: cancelledCtx}
	liveAgent.pipe = cancelledPipe
	liveAgent.loseNativeWrite(unpaidSession, policy.ErrNoCredits)
	s.False(cancelledPipe.writeFailed.Load())
	select {
	case ev := <-liveEmitter.Events():
		got, ok := ev.(Error)
		s.Require().True(ok)
		s.ErrorIs(got.Err, policy.ErrNoCredits)
	default:
		s.FailNow("missing agent.Error when pipeline consumer is already cancelled")
	}

	// Case 2: Close() already closed the session without a cause, so Events() emits nothing;
	// followNative must return the refusal rather than silently dropping it.
	closedSession, err := router.Start(s.ctx, stsrouter.Request{CustomerID: "acme", Target: "stub/stub-sts"})
	s.Require().NoError(err)
	s.Require().NoError(closedSession.Close())

	seedPending()
	s.agent.mu.Lock()
	s.agent.sts = closedSession
	s.agent.mu.Unlock()
	err = s.agent.followNative()
	s.Require().ErrorIs(err, policy.ErrNoCredits, "a refusal after a normal Close() must not be suppressed")
	s.False(closedSession.ClosedUnpaid())

	// Case 3: unpaid() closes the session, but the pipeline consumer is already cancelled;
	// followNative must return the refusal so it is not lost.
	cancelledSession, err := router.Start(s.ctx, stsrouter.Request{CustomerID: "acme", Target: "stub/stub-sts"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = cancelledSession.Close() })

	seedPending()
	s.agent.mu.Lock()
	origPipe := s.agent.pipe
	s.agent.sts = cancelledSession
	s.agent.pipe = &pipeline{ctx: cancelledCtx, cancel: cancel}
	s.agent.mu.Unlock()
	defer func() {
		s.agent.mu.Lock()
		s.agent.pipe = origPipe
		s.agent.mu.Unlock()
	}()
	err = s.agent.followNative()
	s.Require().ErrorIs(err, policy.ErrNoCredits, "a refusal must not be suppressed when the pipeline consumer is cancelled")
}
