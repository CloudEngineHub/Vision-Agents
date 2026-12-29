package stsrouter

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// leaseRefusingGate admits opening the session and refuses every lease reservation with err,
// matching a customer whose balance is exhausted as the first minute is reserved.
type leaseRefusingGate struct{ err error }

func (g leaseRefusingGate) Admit(context.Context, routing.Owner) (routing.Admission, error) {
	return routing.Admission{}, nil
}

func (g leaseRefusingGate) Reserve(routing.Owner, uuid.UUID, int64, time.Duration) error {
	return g.err
}

func (g leaseRefusingGate) Release(uuid.UUID) {}

func (s *STSRouterSuite) TestUnpaidCloseEmitsARefusalEventBeforeClosing() {
	// Catches a session closed silently by unpaid() (for instance on a greeting Prompt when
	// the organization has no credit): without an sts.Error on Events(), the agent leaves
	// without knowing why and the session is counted as agent_failed (router fault) instead
	// of model_no_credit (customer_credit).
	registry := NewRegistry()
	var opened *stubSTS
	registry.Register("stub", func(routing.Spec) (sts.STS, error) {
		opened = newStubSTS()
		return opened, nil
	})
	router, err := New(Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider:  "stub",
				Model:     "stub-model",
				Languages: []string{"en"},
				Price:     routing.Price{PerMillionInputTokens: 1},
			}},
		},
		Registry: registry,
		Store:    &store.Store{},
		Gate:     leaseRefusingGate{err: policy.ErrNoCredits},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "stub/stub-model"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	// Prompt hits unpaid(), which closes the provider and returns policy.ErrNoCredits.
	err = session.Prompt("Hello!")
	s.Require().ErrorIs(err, policy.ErrNoCredits)
	s.True(opened.closed, "the provider must close when the refusal is not transient")
	s.True(session.ClosedUnpaid(), "ClosedUnpaid must report true when unpaid initiated closing")

	// Events() must deliver the refusal as a non-fatal sts.Error before closing.
	var received []sts.Event
	for event := range session.Events() {
		received = append(received, event)
	}
	s.Require().Len(received, 1)
	reported, ok := received[0].(sts.Error)
	s.Require().True(ok, "expected sts.Error, got %T", received[0])
	s.False(reported.Fatal, "a non-transient credit refusal must not trigger reconnect retries")
	s.Equal("stub", reported.Provider)
	s.Equal("stub-model", reported.Model)
	s.Equal(policy.Code(policy.ErrNoCredits), reported.Context)
	s.ErrorIs(reported.Err, policy.ErrNoCredits)
	session.mu.Lock()
	s.Equal(policy.Code(policy.ErrNoCredits), session.timing.errorCode)
	session.mu.Unlock()
}

func (s *STSRouterSuite) TestTransientUnpaidRefusalKeepsSessionOpenAndEmitsNoError() {
	registry := NewRegistry()
	var opened *stubSTS
	registry.Register("stub", func(routing.Spec) (sts.STS, error) {
		opened = newStubSTS()
		return opened, nil
	})
	router, err := New(Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider:  "stub",
				Model:     "stub-model",
				Languages: []string{"en"},
				Price:     routing.Price{PerMillionInputTokens: 1},
			}},
		},
		Registry: registry,
		Store:    &store.Store{},
		Gate:     leaseRefusingGate{err: policy.Refusal(policy.Code(policy.ErrSpendCheckUnavailable), true)},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "stub/stub-model"})
	s.Require().NoError(err)

	err = session.Prompt("Hello!")
	s.Require().ErrorIs(err, policy.ErrSpendCheckUnavailable)
	s.False(opened.closed, "a transient refusal must keep the session open")

	s.Require().NoError(session.Close())
	var received []sts.Event
	for event := range session.Events() {
		received = append(received, event)
	}
	s.Empty(received, "closing normally after a transient refusal must not emit a refusal error")
}

func (s *STSRouterSuite) TestQuotaExhaustedCloseEmitsARefusalEventBeforeClosing() {
	session, provider := s.newSession()
	session.mu.Lock()
	session.spent = stack.Wrap(quota.ErrExhausted)
	session.mu.Unlock()

	err := session.Prompt("Hello!")
	s.Require().ErrorIs(err, quota.ErrExhausted)
	s.True(provider.closed, "an exhausted daily quota must close the provider")

	received := s.drain(session)
	s.Require().Len(received, 1)
	reported, ok := received[0].(sts.Error)
	s.Require().True(ok, "expected sts.Error, got %T", received[0])
	s.False(reported.Fatal, "a daily-quota refusal must not trigger reconnect retries")
	s.Equal("quota_exhausted", reported.Context)
	s.ErrorIs(reported.Err, quota.ErrExhausted)
	session.mu.Lock()
	s.Equal("quota_exhausted", session.timing.errorCode)
	session.mu.Unlock()
}

func (s *STSRouterSuite) TestCloseBeforeUnpaidDoesNotEmitASpuriousRefusalEvent() {
	session, _ := s.newSession()
	session.mu.Lock()
	session.spent = stack.Wrap(quota.ErrExhausted)
	session.mu.Unlock()

	s.Require().NoError(session.Close())
	err := session.Prompt("Hello!")
	s.Require().ErrorIs(err, quota.ErrExhausted)
	s.False(session.ClosedUnpaid(), "ClosedUnpaid must stay false when Close() initiated closing")

	s.Empty(s.drain(session), "an unpaid turn after Close must not inject a refusal onto a normally closed session")
}

func (s *STSRouterSuite) TestProviderClosingEventsBeforeUnpaidLeavesClosedUnpaidFalse() {
	session, provider := s.newSession()
	session.mu.Lock()
	session.spent = stack.Wrap(quota.ErrExhausted)
	session.mu.Unlock()

	// Simulate a provider closing its own event stream (e.g. after emitting Disconnected)
	// before unpaid() ever runs.
	provider.emitter.Close()
	s.Empty(s.drain(session))

	err := session.Prompt("Hello!")
	s.Require().ErrorIs(err, quota.ErrExhausted)
	s.False(session.ClosedUnpaid(), "ClosedUnpaid must be false when forward already exited without emitting a refusal")
}
