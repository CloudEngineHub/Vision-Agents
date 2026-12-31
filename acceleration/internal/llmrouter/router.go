// Package llmrouter routes large-language-model traffic and records what each completion
// cost.
//
// Resolving a target, ranking candidates and failing over are generic and live in
// internal/routing. What this package adds is the LLM shape: which providers exist, what a
// session does with a conversation, and which events count as a unit of work.
package llmrouter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Provider is an llm.LLM as the generic router sees it.
//
// The router opens every modality the same way, and an LLM has nothing to open: a response
// is one request, so there is no connection to make before the first one. Start is here to
// satisfy that shape and does nothing, which is what Started wraps a provider to say.
type Provider interface {
	llm.LLM
	Start(ctx context.Context) error
}

// Registry is the set of LLM providers a build can construct.
type Registry = routing.Registry[Provider]

// Started adapts a provider to the router's shape by giving it a Start that opens nothing.
// It takes a constructor's two results so a registry entry stays one line.
func Started[P llm.LLM](provider P, err error) (Provider, error) {
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return started{LLM: provider}, nil
}

type started struct{ llm.LLM }

func (started) Start(context.Context) error { return nil }

// Options configures a Router. Store and Live are optional: without them the router still
// routes, it just stops recording.
type Options struct {
	Config   routing.ModalityConfig
	Registry *Registry
	Store    *store.Store
	Live     *live.Client
	// Quota caps what one end user may spend in a day. Absent means nothing is capped.
	Quota *quota.Limiter
	// Gate enforces the customer's policies. Nil enforces nothing.
	Gate routing.Gate
	// Pricer prices every row recorded. Nil is routing.Prices of Config.
	Pricer pricing.Pricer
	// Models resolves the custom/<name> models customers serve themselves. Nil leaves
	// none.
	Models routing.ModelResolver
	// Keys are the keys customers keep for their own accounts at the vendors: each model of a
	// vendor a customer keeps one for is asked on it first. Nil routes on the deployment's keys.
	Keys routing.CustomerKeys
	// Screen judges each response's input for prompt injection. Nil screens nothing.
	Screen Screen
	// ReplyHedge is how long a reply may say nothing before the same request is asked of
	// another candidate of its target as well, and whichever says something first is kept.
	// Zero hedges nothing.
	ReplyHedge time.Duration
	// FlowHedge is the same for the flow controller's decisions, and for the question whether a
	// person refuses a warm transfer when the flow controller's model answers it. Zero hedges none.
	FlowHedge time.Duration
	Writer    *routing.Writer
	// SafetyKey is the secret the router hashes end-user ids with before sending them to a vendor; see routing.Options.SafetyKey.
	SafetyKey []byte
	Logger    *slog.Logger
}

// Screen judges what a response is asked while the model answers it. It returns nil when
// the owner's policies screen nothing, and otherwise a channel yielding one verdict, as
// llm.Stream.Screen takes it.
type Screen func(ctx context.Context, owner routing.Owner, input []llm.Message) <-chan error

// Router selects an LLM provider and opens sessions.
type Router struct {
	*routing.Router[Provider]
	quota      *quota.Limiter
	screen     Screen
	replyHedge time.Duration
	flowHedge  time.Duration
}

// New validates the options and returns a Router.
func New(options Options) (*Router, error) {
	core, err := routing.New(routing.Options[Provider]{
		Validate: func(provider Provider, config routing.ProviderConfig) error {
			for _, modality := range config.InputModalities {
				if !provider.Capabilities().Accepts(modality) {
					return stack.Wrap(fmt.Errorf("%s declares unsupported input modality %s", config.Name(), modality))
				}
			}
			return nil
		},
		Modality:  routing.LLM,
		Config:    options.Config,
		Registry:  options.Registry,
		Store:     options.Store,
		Live:      options.Live,
		Models:    options.Models,
		Keys:      options.Keys,
		Gate:      options.Gate,
		Writer:    options.Writer,
		Pricer:    options.Pricer,
		SafetyKey: options.SafetyKey,
		Logger:    options.Logger,
	})
	if err != nil {
		return nil, err
	}
	return &Router{
		Router: core, quota: options.Quota, screen: options.Screen,
		replyHedge: options.ReplyHedge, flowHedge: options.FlowHedge,
	}, nil
}

// Start selects a provider and opens a session, falling back to the next candidate when one
// fails to build. One session answers many turns.
func (r *Router) Start(ctx context.Context, request Request) (*Session, error) {
	if !request.built {
		return nil, stack.Wrap(errors.New("llmrouter: request must be built with ForConfig, ForAgent, ForOwner or Direct"))
	}
	attribution := routing.AttributionFrom(ctx)
	// Secondary work on this session (such as prompt-injection screening) reads owner.Attribution,
	// so a request-level BAA requirement must be carried on attribution too.
	if request.dataPolicy.NeedsBAA() {
		attribution.HIPAA = true
	}
	core := routing.Request{
		CustomerID:      request.customerID,
		Attribution:     attribution,
		Spent:           routing.SpentFrom(ctx),
		Caller:          request.caller,
		AgentID:         request.agentID,
		CallID:          request.callID,
		Region:          request.region,
		Tags:            request.tags,
		Target:          request.target,
		Providers:       request.providers,
		LanguageHints:   request.languageHints,
		InputModalities: request.inputModalities,
		DataPolicy:      request.dataPolicy,
	}
	provider, config, err := r.Select(ctx, core)
	if err != nil {
		return nil, err
	}

	session := newSession(provider, config, core.Owner(), r.Recorder(), r.quota)
	session.admit = r.Admit
	session.screen = r.screen
	session.hedgeAfter = r.replyHedge
	session.flowHedgeAfter = r.flowHedge
	session.hedge = func(ctx context.Context, params llm.ResponseParams) (*Session, error) {
		candidates, err := r.Candidates(ctx, core)
		if err != nil {
			return nil, err
		}
		var failures []error
		for _, candidate := range hedgeCandidates(calling(candidates, params), config) {
			child, err := r.child(ctx, core, session, candidate.Config)
			if err == nil {
				return child, nil
			}
			failures = append(failures, err)
		}
		return nil, stack.Wrap(errors.Join(append(failures, errors.New("llmrouter: no other candidate to hedge on"))...))
	}
	var fallbackFrom func(context.Context, llm.ResponseParams, map[candidateKey]struct{}) (*llm.Stream, error)
	fallbackFrom = func(ctx context.Context, params llm.ResponseParams, tried map[candidateKey]struct{}) (*llm.Stream, error) {
		candidates, err := r.Candidates(ctx, core)
		if err != nil {
			return nil, err
		}
		var failures []error
		// failed are the candidates that failed this response, each beside its failure in
		// failures: failovers once a later one answers.
		var failed []routing.ProviderConfig
		for _, candidate := range calling(candidates, params) {
			if ctx.Err() != nil {
				return nil, stack.Wrap(ctx.Err())
			}
			// The model on another binding or key is another instance: on one failing,
			// the next policy-compliant binding or candidate is asked.
			key := candidateKeyOf(candidate.Config)
			if _, seen := tried[key]; seen {
				continue
			}
			tried[key] = struct{}{}
			child, err := r.child(ctx, core, session, candidate.Config)
			if errors.Is(err, errClosed) {
				return nil, err
			}
			if err != nil {
				failures = append(failures, err)
				failed = append(failed, candidate.Config)
				continue
			}
			fitted, room := child.fittedChild(params, admissionOf(ctx))
			if !room {
				session.releaseChild(child)
				continue
			}
			var childHandedOver atomic.Bool
			stream, err := child.attempt(ctx, fitted, nil, &childHandedOver)
			if err != nil {
				session.releaseChild(child)
				failures = append(failures, fmt.Errorf("for the model %q, %w", candidate.Config.Name(), err))
				failed = append(failed, candidate.Config)
				continue
			}
			for i, config := range failed {
				routing.CountHandover(routing.LLM, config, failures[i])
			}
			stream = stream.Observe(func(event llm.Event) {
				if _, done := event.(llm.ResponseCompleted); done {
					session.releaseChild(child)
				}
			})
			return session.withStreamFallback(ctx, stream, child.config, &childHandedOver, params, tried, fallbackFrom), nil
		}
		// This error is no candidate's error, so it stays out of the join that decides
		// whether the candidates refused the request or failed it.
		if len(failures) == 0 {
			return nil, stack.Wrap(llm.ErrNoOtherModel)
		}
		return nil, stack.Wrap(routing.Join(failures...))
	}
	session.fallback = fallbackFrom
	return session, nil
}

// calling drops the candidates that would ignore the tools a response offers, so no failover
// or hedge answers a turn that needed a tool without one. A response offering none keeps
// them all.
func calling(candidates []routing.Candidate, params llm.ResponseParams) []routing.Candidate {
	if len(params.Tools) == 0 {
		return candidates
	}
	return slices.DeleteFunc(slices.Clone(candidates), func(candidate routing.Candidate) bool {
		return candidate.Config.IgnoresTools
	})
}

// child opens a session on one candidate for a response its parent has already allowed.
//
// It reaches for create rather than Create: the limit is asked once per response, not once
// per provider tried. It still holds the limiter, because whichever provider ends up
// answering is the one whose tokens have to be debited.
func (r *Router) child(ctx context.Context, core routing.Request, parent *Session, candidate routing.ProviderConfig) (*Session, error) {
	// The list would win over the target, so it is cleared to ask this exact candidate alone,
	// pinned to its BYOK flag and (when explicit) exact compiled binding ID so retries and
	// hedges never cross account or policy boundaries.
	alternative := core
	alternative.Target = candidate.Name()
	alternative.Providers = nil
	alternative.BYOK = &candidate.BYOK
	if !candidate.BYOK && candidate.Binding.Explicit && candidate.Binding.ID != "" {
		alternative.BindingID = candidate.Binding.ID
	}
	provider, selected, err := r.Select(ctx, alternative)
	if err != nil {
		return nil, err
	}
	// Selected by name, it would see what only a caller naming it may send it.
	if selected.SeesOnlyWhenNamed {
		selected.InputModalities = candidate.InputModalities
	}
	child := newSession(provider, selected, core.Owner(), r.Recorder(), r.quota)
	if !parent.addChild(child) {
		_ = child.Close()
		return nil, stack.Wrap(errClosed)
	}
	return child, nil
}
