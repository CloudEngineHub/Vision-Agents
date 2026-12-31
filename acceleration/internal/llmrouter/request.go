package llmrouter

import (
	"cmp"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Request is a policy-aware request for an LLM session.
//
// Its fields are unexported so a caller outside this package must build one through ForConfig,
// ForAgent, ForOwner or Direct, making it hard to omit an agent's region or data policy by
// accident. Chainable methods add optional routing metadata without weakening the region or
// data policy chosen at construction.
type Request struct {
	customerID      string
	caller          routing.Caller
	agentID         string
	callID          string
	region          string
	tags            routing.Tags
	target          string
	providers       []string
	languageHints   []string
	inputModalities []string
	dataPolicy      options.DataPolicy
	built           bool
}

// ForConfig builds an LLM request for work done on behalf of config. It carries the agent's
// customer, region and language data policy (including HIPAA) so callers cannot omit them.
func ForConfig(config store.AgentConfig, target string) Request {
	return ForAgent(config.CustomerID, cmp.Or(config.Region, pricing.DefaultRegion), config.LanguagePolicy(), target)
}

// ForAgent builds an LLM request for agent work whose effective region and data policy are
// already resolved, such as from a session spec, an agent's options, or an aggregate of calls.
// An empty region defaults to policy.Region or pricing.DefaultRegion while keeping an explicit
// conflict between region and policy.Region intact for routing to refuse.
func ForAgent(customerID, region string, policy options.DataPolicy, target string) Request {
	if region == "" {
		region = cmp.Or(policy.Region, pricing.DefaultRegion)
	}
	return Request{
		customerID: customerID,
		region:     region,
		target:     target,
		dataPolicy: policy,
		built:      true,
	}
}

// ForOwner builds an LLM request for work owned by owner under policy. When owner's attribution
// requires HIPAA, the request's data policy requires a BAA as well.
func ForOwner(owner routing.Owner, policy options.DataPolicy, target string) Request {
	if owner.Attribution.HIPAA {
		hipaa := true
		policy.HIPAA = &hipaa
	}
	return ForAgent(owner.CustomerID, owner.Region, policy, target).
		WithCaller(owner.Caller).
		WithAgent(owner.AgentID).
		WithCall(owner.CallID).
		WithTags(owner.Tags)
}

// Direct builds an LLM request for a direct non-agent caller such as the streaming LLM socket
// or the chat CLI. Agent-related packages must use ForConfig, ForAgent or ForOwner instead.
func Direct(customerID string, policy options.DataPolicy, target string) Request {
	return Request{
		customerID: customerID,
		region:     policy.Region,
		target:     target,
		dataPolicy: policy,
		built:      true,
	}
}

// WithTarget returns a copy of r routed to target.
func (r Request) WithTarget(target string) Request {
	r.target = target
	return r
}

// WithDefaultTarget returns a copy of r routed to target when r names no target yet.
func (r Request) WithDefaultTarget(target string) Request {
	if r.target == "" {
		r.target = target
	}
	return r
}

// WithProviders returns a copy of r with a priority list of targets to try in order.
func (r Request) WithProviders(providers []string) Request {
	r.providers = providers
	return r
}

// WithCaller returns a copy of r attributed to caller for end-user quota accounting.
func (r Request) WithCaller(caller routing.Caller) Request {
	r.caller = caller
	return r
}

// WithAgent returns a copy of r labelled with agentID.
func (r Request) WithAgent(agentID string) Request {
	r.agentID = agentID
	return r
}

// WithCall returns a copy of r labelled with callID.
func (r Request) WithCall(callID string) Request {
	r.callID = callID
	return r
}

// WithTags returns a copy of r labelled with tags.
func (r Request) WithTags(tags routing.Tags) Request {
	r.tags = tags
	return r
}

// WithLanguageHints returns a copy of r narrowed to models covering languages.
func (r Request) WithLanguageHints(languages []string) Request {
	r.languageHints = languages
	return r
}

// WithInputModalities returns a copy of r restricted to models accepting modalities.
func (r Request) WithInputModalities(modalities []string) Request {
	r.inputModalities = modalities
	return r
}

// Region reports the region r will be routed in.
func (r Request) Region() string { return r.region }

// DataPolicy reports the data policy r carries.
func (r Request) DataPolicy() options.DataPolicy { return r.dataPolicy }

// Target reports the target r names.
func (r Request) Target() string { return r.target }
