package llmrouter

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// replyPurpose is what the agent calls the request a caller is waiting to hear the answer to.
const replyPurpose = "reply"

// flowPurpose is the flow controller's decision on whether, and when, to answer: the caller is
// waiting on it too, in silence, before the reply is even asked for.
const flowPurpose = "flow"

// lateAfter is how long a request may say nothing before it is asked a second time, zero for
// one that never is. Only what somebody is waiting on is: a reply, the decision before it, and
// the answer to whether a person refuses a warm transfer. That answer is as short as the decision,
// so it gets the same time. The conversation's model gets as long as for a reply (LateAsReply).
// A response that continues from one the provider holds cannot be asked of another provider,
// which is also why it is never failed over.
func (s *Session) lateAfter(params llm.ResponseParams) time.Duration {
	if s.hedge == nil || params.PreviousResponseID != "" || params.Conversation != "" {
		return 0
	}
	switch {
	case params.Purpose == replyPurpose || params.LateAsReply:
		return s.hedgeAfter
	case params.Purpose == flowPurpose || params.Purpose == llm.PurposeTransfer:
		return s.flowHedgeAfter
	}
	return 0
}

// hedges says whether a request is asked a second time when it is late.
func (s *Session) hedges(params llm.ResponseParams) bool {
	return s.lateAfter(params) > 0
}

// hedged asks for a response and, if nothing has been said once lateAfter has passed, asks
// for the same response on another candidate as well. Whichever says something first is
// returned, and the other is cancelled the moment it loses.
//
// A request that fails, or ends without saying anything, leaves the race and the other goes on
// alone, so a hedge that errors costs the original nothing. When both are out, the original's
// outcome stands: what a request that was never hedged would have had.
//
// params is what this session's model is sent and caller is what the caller sent. The other
// candidate is sent caller, fitted to its own model, since the output cap in params was fitted
// to this one.
func (s *Session) hedged(ctx context.Context, params, caller llm.ResponseParams) (*llm.Stream, *atomic.Bool, []candidateKey, error) {
	asked := &hedging{id: params.ID}
	first, second := &hedgeAttempt{hedging: asked, late: true}, &hedgeAttempt{hedging: asked}
	var firstHandover, secondHandover atomic.Bool
	original := race(ctx, func(ctx context.Context) (*llm.Stream, func(), error) {
		stream, err := s.attempt(ctx, params, first, &firstHandover)
		return stream, nil, err
	})
	late := time.NewTimer(s.lateAfter(params))
	defer late.Stop()

	var hedge *attempt
	tick, originalDone, hedgeDone := late.C, original.done, (<-chan struct{})(nil)
	for {
		select {
		case <-ctx.Done():
			original.abandon()
			hedge.abandon()
			return nil, nil, asked.triedKeys(), stack.Wrap(ctx.Err())
		case <-tick:
			tick = nil
			hedge = race(ctx, func(ctx context.Context) (*llm.Stream, func(), error) {
				return s.askAnother(ctx, caller, second, &secondHandover)
			})
			hedgeDone = hedge.done
		case <-originalDone:
			originalDone = nil
			// Either it won, or it is out and there is no hedge still to wait for.
			if original.content || hedgeDone == nil {
				asked.keep(first)
				hedge.abandon()
				stream, err := original.outcome()
				return stream, &firstHandover, asked.triedKeys(), err
			}
		case <-hedgeDone:
			hedgeDone = nil
			if hedge.content {
				asked.keep(second)
				original.abandon()
				// An original that failed before the hedge answered had the response moved off
				// it, as a fallback would have.
				if originalDone == nil && original.err != nil {
					routing.CountHandover(routing.LLM, s.config, original.err)
				}
				stream, err := hedge.outcome()
				return stream, &secondHandover, asked.triedKeys(), err
			}
			// It is out, so it is read out to its end while the original goes on alone.
			hedge.abandon()
			if originalDone == nil {
				asked.keep(first)
				stream, err := original.outcome()
				return stream, &firstHandover, asked.triedKeys(), err
			}
		}
	}
}

// hedging is one request that may be asked twice. Once it has been, each attempt's row names
// the request, and says whether its response is the one the caller was given.
type hedging struct {
	id string

	mu sync.Mutex
	// asked is set once the request was asked a second time: until then its one attempt is a
	// request like any other. kept is the attempt whose outcome the caller was given.
	asked bool
	kept  *hedgeAttempt
	// tried records each hedge candidate that was actually asked so stream failover does not
	// re-request a provider that already failed for this turn.
	tried []candidateKey
}

// hedgeAttempt is one of a hedged request's attempts.
type hedgeAttempt struct {
	hedging *hedging
	// late is set on the attempt asked first: the one that said nothing for as long as a
	// request may before it is asked again.
	late bool
}

// again says the request is being asked a second time.
func (h *hedging) again() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = true
}

func (h *hedging) recordTried(key candidateKey) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tried = append(h.tried, key)
}

func (h *hedging) triedKeys() []candidateKey {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.tried)
}

// keep says which attempt the caller is given. A loser is read out after, and an attempt
// that failed before either is chosen has already been recorded, so neither is kept.
func (h *hedging) keep(chosen *hedgeAttempt) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.kept = chosen
}

// outcome is the request the attempt belongs to and whether the caller was given its
// response, once the request was asked twice: hedged is false for a request that never was,
// a nil attempt included.
func (a *hedgeAttempt) outcome() (id string, kept, hedged bool) {
	if a == nil {
		return "", false, false
	}
	a.hedging.mu.Lock()
	defer a.hedging.mu.Unlock()
	if !a.hedging.asked {
		return "", false, false
	}
	return a.hedging.id, a.hedging.kept == a, true
}

// stalled reports whether the attempt was the late one and the caller was given the other's
// response instead. Unlike a caller who hung up, that says something about its provider: it
// was silent past the router's own limit, and still was when another provider answered.
func (a *hedgeAttempt) stalled() bool {
	if a == nil || !a.late {
		return false
	}
	a.hedging.mu.Lock()
	defer a.hedging.mu.Unlock()
	return a.hedging.kept != nil && a.hedging.kept != a
}

// askAnother opens the response on another candidate of the same target, which is a child of
// this session for as long as its stream runs.
func (s *Session) askAnother(ctx context.Context, params llm.ResponseParams, hedge *hedgeAttempt, handedOver *atomic.Bool) (*llm.Stream, func(), error) {
	child, err := s.hedge(ctx, params)
	if err != nil {
		return nil, nil, err
	}
	fitted, room := child.fittedChild(params, admissionOf(ctx))
	if !room {
		s.releaseChild(child)
		return nil, nil, errors.New("llmrouter: no room under the per-request limit to hedge on")
	}
	// Only now is the request asked twice: with no other candidate it never was.
	hedge.hedging.again()
	hedge.hedging.recordTried(candidateKey{name: child.config.Name(), byok: child.config.BYOK})
	stream, err := child.attempt(ctx, fitted, hedge, handedOver)
	if err != nil {
		s.releaseChild(child)
		return nil, nil, err
	}
	return stream, func() { s.releaseChild(child) }, nil
}

// hedgeCandidates are where a late request may be asked again, best first: never the
// candidate that was already asked, and none the router has found unavailable. The second
// request should share as little with the first as it can, so a different model comes first,
// then a different provider, and a different provider of the same model last.
func hedgeCandidates(candidates []routing.Candidate, asked routing.ProviderConfig) []routing.Candidate {
	others := slices.DeleteFunc(slices.Clone(candidates), func(candidate routing.Candidate) bool {
		return candidate.Config.Name() == asked.Name() || !candidate.Health.Available
	})
	apart := func(candidate routing.Candidate) (distance int) {
		if candidate.Config.Model != asked.Model {
			distance += 2
		}
		if candidate.Config.Provider != asked.Provider {
			distance++
		}
		return distance
	}
	slices.SortStableFunc(others, func(a, b routing.Candidate) int { return apart(b) - apart(a) })
	return others
}

// attempt is one request in a race. It runs on a goroutine of its own, because asking for a
// response can take as long as the answer does.
type attempt struct {
	// ctx is the context of the request. The goroutines of the attempt start under it.
	ctx    context.Context
	cancel context.CancelFunc
	// done is closed once the request has failed, or its response has said something or
	// ended without.
	done chan struct{}

	// mu guards what abandon reads while the attempt is still running.
	mu     sync.Mutex
	stream *llm.Stream
	lost   bool
	// ended is set when the response ended without saying anything. It ended on its own, so
	// it is read out to the end rather than closed, and records as what it was.
	ended bool

	// These are written before done is closed, and read after.
	err     error
	content bool
	release func()
}

// opener asks for a response. It returns what is to be let go of once the stream has settled.
type opener func(context.Context) (stream *llm.Stream, release func(), err error)

// race starts an attempt.
func race(ctx context.Context, open opener) *attempt {
	ctx, cancel := context.WithCancel(ctx)
	a := &attempt{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	goroutine.Go(ctx, func() {
		defer close(a.done)
		stream, release, err := open(ctx)
		a.release, a.err = release, err
		if err != nil {
			return
		}
		a.mu.Lock()
		a.stream = stream
		lost := a.lost
		a.mu.Unlock()
		if lost {
			stream.Close()
		}
		content := stream.Await()
		a.mu.Lock()
		a.content, a.ended = content, !content
		a.mu.Unlock()
	})
	return a
}

// outcome is what Create returns for this attempt: its stream, which lets go of the attempt
// once it has settled, or why there is none.
func (a *attempt) outcome() (*llm.Stream, error) {
	if a.err != nil {
		a.finish()
		return nil, a.err
	}
	return a.stream.Observe(func(event llm.Event) {
		if _, done := event.(llm.ResponseCompleted); done {
			a.finish()
		}
	}), nil
}

// abandon gives up on the attempt wherever it is. A request still being made is cancelled, and
// a stream that is open is closed. It is then read out to its end, which is what records it:
// a response cut short is still billed for what it had generated. It is safe to call on nil
// and more than once.
func (a *attempt) abandon() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.lost {
		a.mu.Unlock()
		return
	}
	a.lost = true
	stream, ended := a.stream, a.ended
	a.mu.Unlock()

	a.cancel()
	if stream != nil && !ended {
		stream.Close()
	}
	goroutine.Go(a.ctx, func() {
		<-a.done
		if a.stream != nil {
			for a.stream.Next() {
			}
		}
		a.finish()
	})
}

// finish lets go of what the attempt held.
func (a *attempt) finish() {
	a.cancel()
	if a.release != nil {
		a.release()
	}
}
