package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// LlmDataPolicy is what an agent requires of what happens to what its language models are sent.
// It has no region: the agent's own is where they run.
type LlmDataPolicy struct {
	AllowTraining *bool   `json:"allow_training,omitempty" doc:"If false, the router uses only models whose declared data handling says that the provider does not train on the data. A model with no such declaration counts as a model that trains on the data. By default, there is no training rule."`
	Retention     *string `json:"retention,omitempty" doc:"The maximum time that a provider can store the data: none, or a duration such as 30d or 24h. By default, there is no retention rule." example:"none"`
}

func (*LlmDataPolicy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The data rules for each language model that works for the agent: llm, llm_fallbacks, " +
		"subagent, sts, the models of its subagents, and the models that the router uses to title, review, " +
		"summarize and screen its conversations. If a model is a shortcut, the router selects only from the " +
		"models of the shortcut that meet these rules. The rules of the app and the organization also apply. " +
		"The rules do not apply to stt, tts, search and image. For a business associate agreement (BAA), set " +
		"hipaa of the agent. The object must not have region or other unknown fields."
	schema.AdditionalProperties = false
	return schema
}

// toStoreLlmDataPolicy and llmDataPolicyFor move an agent's policy between the two shapes.
func toStoreLlmDataPolicy(sent *LlmDataPolicy) store.PolicyDataPolicy {
	if sent == nil {
		return store.PolicyDataPolicy{}
	}
	return store.PolicyDataPolicy{AllowTraining: sent.AllowTraining, Retention: options.Retention(value(sent.Retention))}
}

func llmDataPolicyFor(stored store.PolicyDataPolicy) *LlmDataPolicy {
	if !stored.Floor().Asks() {
		return nil
	}
	return &LlmDataPolicy{AllowTraining: stored.AllowTraining, Retention: optional(string(stored.Retention))}
}

// dataRulesRefusal refuses an agent whose data rules, its llm_data_policy and the hipaa of its own
// or of its app's policy, rule out something it is configured with: a model that does not meet
// them in the agent's region, a shortcut with no such model, or, under hipaa, a feature whose
// vendor has signed no agreement. A session would be refused it once it is used, so the save is refused instead. A
// model setting left empty is asked about as the shortcut a session defaults to.
//
// was is the agent before this save, nil for a new one. A model the save leaves as it was, under
// the rules and in the region it had, is not asked about again, as regionComplaint leaves it.
// A model that does not exist is refused under a rule, since nothing says what it does with data.
func (s *Server) dataRulesRefusal(ctx context.Context, config store.AgentConfig, was *store.AgentConfig) (APIError, bool, error) {
	policy := config.Models.LLMDataPolicy.Floor()
	if err := policy.Validate(); err != nil {
		return bodyFieldRefusal("llm_data_policy.retention", `must be "none" or a duration such as "30d" or "24h"`,
			string(policy.Retention)), true, nil
	}
	byApp, err := s.appRequiresBAA(ctx, config.CustomerID)
	if err != nil {
		return APIError{}, false, err
	}
	byApp = byApp && !config.HIPAA
	config.HIPAA = config.HIPAA || byApp
	if !config.LanguagePolicy().Asks() {
		return APIError{}, false, nil
	}
	prior, changed := store.AgentConfig{}, true
	if was != nil {
		prior = *was
		changed = cmp.Or(was.Region, pricing.DefaultRegion) != cmp.Or(config.Region, pricing.DefaultRegion) ||
			was.HIPAA != config.HIPAA || was.Mode != config.Mode ||
			!reflect.DeepEqual(was.Models.LLMDataPolicy, config.Models.LLMDataPolicy)
	}
	broken, err := s.brokenDataRule(ctx, config, prior, changed)
	if err != nil {
		return APIError{}, false, err
	}
	if broken != nil {
		return refusalOf(broken, byApp), true, nil
	}

	// A child of its own config is told what this agent was, so it is held to this agent's rules
	// beside its own, in its own region.
	for i, child := range config.Agents {
		if child.Config == "" {
			continue
		}
		held, err := s.store.AgentConfigs.GetByName(ctx, config.CustomerID, child.Config)
		if errors.Is(err, store.ErrNoAgentConfig) {
			continue
		}
		if err != nil {
			return APIError{}, false, err
		}
		both := held.Models.LLMDataPolicy.Floor().Stricter(policy)
		held.Models.LLMDataPolicy = store.PolicyDataPolicy{AllowTraining: both.AllowTraining, Retention: both.Retention}
		held.HIPAA = held.HIPAA || config.HIPAA
		broken, err := s.brokenDataRule(ctx, held, store.AgentConfig{}, true)
		if err != nil {
			return APIError{}, false, err
		}
		if broken != nil {
			return refusalOf(&brokenRule{field: fmt.Sprintf("agents[%d].config", i), path: fmt.Sprintf("agents.%d.config", i),
				problem: fmt.Sprintf("the agent %q does not meet the data rules of this agent: %s: %s",
					quote.Value(child.Config), broken.field, broken.problem)}, byApp), true, nil
		}
	}
	return APIError{}, false, nil
}

// appRequiresBAA reports whether the app's policy sets hipaa, which holds every agent of the app
// to it whatever the agent says.
func (s *Server) appRequiresBAA(ctx context.Context, customerID string) (bool, error) {
	policy, err := s.policies.DataPolicy(ctx, customerID)
	return policy.NeedsBAA(), err
}

// hipaaOffRefusal refuses a save that turns hipaa off for an agent of an app whose policy sets it.
// One that leaves it out is held to the policy without saying so.
func (s *Server) hipaaOffRefusal(ctx context.Context, customerID string, sent *bool) (APIError, bool, error) {
	if sent == nil || *sent {
		return APIError{}, false, nil
	}
	required, err := s.appRequiresBAA(ctx, customerID)
	if err != nil || !required {
		return APIError{}, false, err
	}
	const problem = "must not be false: the app policy sets data_policy.hipaa, which applies to every agent of the app"
	return modelRefusal(modelTarget{field: "hipaa", path: "hipaa"}, problem), true, nil
}

// shownAgentConfigs are configs as a caller reads them: hipaa is true under an app policy that sets
// it. The row keeps the agent's own value, which holds again once the policy no longer does, so
// the audit log is written from toAgentConfig.
func (s *Server) shownAgentConfigs(ctx context.Context, customerID string, configs ...store.AgentConfig) ([]AgentConfig, error) {
	required, err := s.appRequiresBAA(ctx, customerID)
	if err != nil {
		return nil, err
	}
	shown := make([]AgentConfig, 0, len(configs))
	for _, config := range configs {
		config.HIPAA = config.HIPAA || required
		shown = append(shown, toAgentConfig(config))
	}
	return shown, nil
}

func (s *Server) shownAgentConfig(ctx context.Context, config store.AgentConfig) (AgentConfig, error) {
	shown, err := s.shownAgentConfigs(ctx, config.CustomerID, config)
	if err != nil {
		return AgentConfig{}, err
	}
	return shown[0], nil
}

// brokenRule is one setting of an agent its data rules rule out: field as the request spells it,
// path as an exception field names it.
type brokenRule struct{ field, path, problem string }

// refusalOf is the refusal of broken. byApp says that hipaa is the app policy's, which the agent
// itself does not show.
func refusalOf(broken *brokenRule, byApp bool) APIError {
	problem := broken.problem
	if byApp {
		problem += ": the app policy sets data_policy.hipaa for every agent of the app"
	}
	return modelRefusal(modelTarget{field: broken.field, path: broken.path}, problem)
}

// brokenDataRule is the first setting of config that its own data rules rule out, nil when none is.
// prior is what the settings are compared with to skip one that was let through before, unless
// changed says the rules are new to it.
func (s *Server) brokenDataRule(ctx context.Context, config, prior store.AgentConfig, changed bool) (*brokenRule, error) {
	region := cmp.Or(config.Region, pricing.DefaultRegion)
	for _, named := range s.ruledTargets(config, prior) {
		if named.target == "" || named.sentinel || named.stored && !changed {
			continue
		}
		problem, err := s.unmetRule(ctx, config, named, region)
		if err != nil {
			return nil, err
		}
		if problem != "" {
			return &brokenRule{field: named.field, path: named.path, problem: problem}, nil
		}
	}
	if !config.HIPAA {
		return nil, nil
	}
	owner := routing.Owner{CustomerID: config.CustomerID, Region: region, Attribution: routing.Attribution{HIPAA: true}}
	if namespace := strings.TrimSpace(config.KnowledgeNamespace); namespace != "" && s.knowledge != nil {
		err := s.knowledge.For(owner).Covered(ctx, namespace)
		if errors.Is(err, metered.ErrNoBAA) {
			return &brokenRule{field: "knowledge", path: "knowledge_namespace", problem: err.Error()}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if config.Sandbox.Provider != "" && s.sessions != nil {
		err := s.sessions.SandboxCovered(ctx, owner)
		if errors.Is(err, metered.ErrNoBAA) {
			return &brokenRule{field: "sandbox", path: "sandbox", problem: err.Error()}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// ruledTargets are the models config's data rules are asked of, each empty setting that a session
// defaults named by its default. A search left empty is not one: a session with no search that
// meets the rules goes without the tool. A guardrail is one by the model that screens with it.
func (s *Server) ruledTargets(config, prior store.AgentConfig) []modelTarget {
	named := modelTargets(config, prior)
	native := config.Models.STS != ""
	for i := range named {
		if named[i].target != "" || native {
			continue
		}
		switch voiced := config.Mode != store.AgentModeText; {
		case named[i].field == "llm":
			named[i].target = llmDefaultTarget
		case named[i].field == "stt" && voiced:
			named[i].target = sttDefaultTarget
		case named[i].field == "tts" && voiced:
			named[i].target = ttsDefaultTarget
		}
	}
	if !guardrail.Screens(config.Guardrail) {
		return named
	}
	// One that does not parse is refused by the check of its own.
	screening, err := guardrail.Parse(config.Guardrail)
	if err != nil {
		return named
	}
	model := modelTarget{field: "guardrail", path: "guardrail", stored: config.Guardrail == prior.Guardrail}
	switch screening.Kind {
	case guardrail.KindDecisionModel:
		model.modality, model.target = routing.DecisionModel, s.guardrailClassifierTarget(screening)
	case guardrail.KindLLM:
		model.modality, model.target = routing.LLM, cmp.Or(screening.Target, llmDefaultTarget)
	}
	return append(named, model)
}

func (s *Server) guardrailClassifierTarget(screening guardrail.Policy) string {
	var classifierConfig routing.ModalityConfig
	if router, ok := s.routers[routing.DecisionModel]; ok {
		classifierConfig = router.Config()
	}
	return guardrail.ClassifierTarget(screening, classifierConfig)
}

// unmetRule says why no model named routes to in region meets config's data rules, empty when one
// does. llm_data_policy is asked only of the models that converse, and hipaa of every one.
func (s *Server) unmetRule(ctx context.Context, config store.AgentConfig, named modelTarget, region string) (string, error) {
	policy := config.LanguagePolicy()
	if named.modality != routing.LLM && named.modality != routing.STS {
		policy = options.DataPolicy{HIPAA: policy.HIPAA}
	}
	router, ok := s.routers[named.modality]
	if !ok || !policy.Asks() {
		return "", nil
	}
	if problem, err := s.unknownTarget(ctx, config.CustomerID, named); err != nil || problem != "" {
		return problem, err
	}
	met, err := router.Meets(ctx, config.CustomerID, named.target, region, policy)
	if err != nil || met {
		return "", err
	}
	subject := fmt.Sprintf("the model %q does not meet", quote.Value(named.target))
	if _, shortcut := router.Config().Aliases[named.target]; shortcut {
		subject = fmt.Sprintf("no model of the shortcut %q meets", quote.Value(named.target))
	}
	if region != pricing.DefaultRegion {
		if metDefault, err := router.Meets(ctx, config.CustomerID, named.target, pricing.DefaultRegion, policy); err == nil && metDefault {
			return fmt.Sprintf("%s %s in the region %q", subject, asked(policy), region), nil
		}
	}
	return fmt.Sprintf("%s %s", subject, asked(policy)), nil
}

// unknownTarget says that this deployment has no model or shortcut that named names, and the
// customer no such model of their own. It is empty when there is one.
func (s *Server) unknownTarget(ctx context.Context, customerID string, named modelTarget) (string, error) {
	router, ok := s.routers[named.modality]
	if !ok || named.target == "" || named.sentinel {
		return "", nil
	}
	if _, own := routing.CustomName(named.target); own {
		// Asked for no policy, so the only refusal left is that the customer has no such model.
		_, err := router.Meets(ctx, customerID, named.target, "", options.DataPolicy{})
		if errors.Is(err, routing.ErrRequest) {
			return fmt.Sprintf("the custom model %q does not exist", quote.Value(named.target)), nil
		}
		return "", err
	}
	config := router.Config()
	if routesTarget(config, named) {
		return "", nil
	}
	if unknown, ok := errors.AsType[*routing.UnknownTargetError](config.CheckTarget(named.target)); ok {
		return unknown.Error(), nil
	}
	return unavailableTarget(named.target), nil
}

// modelRefusal is the 400 validation_failed for a model field of an agent config.
func modelRefusal(named modelTarget, problem string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: named.field + ": " + problem}.
		WithExceptionFields(map[string]string{named.path: problem})
}

// asked is what policy requires, as a refusal names it: by the settings of the agent that ask it.
func asked(policy options.DataPolicy) string {
	var rules, settings []string
	if policy.AllowTraining != nil {
		rules = append(rules, fmt.Sprintf("allow_training %t", *policy.AllowTraining))
	}
	if policy.Retention != "" {
		rules = append(rules, fmt.Sprintf("retention %q", policy.Retention))
	}
	if len(rules) > 0 {
		settings = append(settings, "llm_data_policy ("+strings.Join(rules, " and ")+")")
	}
	if policy.NeedsBAA() {
		settings = append(settings, "hipaa")
	}
	return strings.Join(settings, " and ")
}
