package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// agentRegionComplaint refuses a region that is not one: a letter, then up to 31 of a-z, 0-9
// and hyphens, as every price and instance names one. Left out is no complaint.
func agentRegionComplaint(region *string) (string, bool) {
	if region == nil || pricing.ValidRegion(*region) {
		return "", true
	}
	return fmt.Sprintf("region is us or eu for now, a letter and up to 31 of a-z, 0-9 and hyphens, not %q", *region), false
}

// regionComplaint refuses an agent whose work could not all be done in its region, naming each
// part that could not: a model it names with no instance there, its knowledge base kept in
// another region or in one this deployment keeps no knowledge in, and its sandbox in a region
// no Daytona target serves. Its sessions would be refused each of them, never served in
// another region, so the save is refused before anything is written instead.
//
// was is the agent before this save, nil for a new one. A model, a knowledge base or a sandbox
// the save leaves as it was, in the region it was in, is not asked about again, so an agent
// stored before the check stays editable, as voiceModelComplaint leaves it. An stt or a tts that
// does not exist, on a config that opens a voice, is refused by voiceModelComplaint. Any other target
// this deployment does not route at all is left to the session to refuse, as before regions. A read
// that fails is the error, and the caller tries again.
func (s *Server) regionComplaint(ctx context.Context, config store.AgentConfig, was *store.AgentConfig) (APIError, bool, error) {
	region := cmp.Or(config.Region, pricing.DefaultRegion)
	moved := was == nil || cmp.Or(was.Region, pricing.DefaultRegion) != region
	if was == nil {
		was = &store.AgentConfig{}
	}

	keyed, err := s.keyedIn(ctx, config.CustomerID, region)
	if err != nil {
		return APIError{}, false, err
	}
	hipaa := config.HIPAA
	if !hipaa {
		if hipaa, err = s.appRequiresBAA(ctx, config.CustomerID); err != nil {
			return APIError{}, false, err
		}
	}
	var unmet []string
	// billed is the work in the region the agent's save asks about, each named by its setting,
	// which must have a price: work with none is recorded at nothing and reserves nothing.
	var billed []settingItem
	type setting struct {
		setting       string
		modality      routing.Modality
		target, stood string
	}
	models := []setting{
		{"llm", routing.LLM, config.Models.LLM, was.Models.LLM},
		{"stt", routing.STT, config.Models.STT, was.Models.STT},
		{"tts", routing.TTS, config.Models.TTS, was.Models.TTS},
		{"sts", routing.STS, config.Models.STS, was.Models.STS},
		{"subagent", routing.LLM, config.Models.Subagent, was.Models.Subagent},
		{"search", routing.Search, config.Models.Search, was.Models.Search},
		{"image", routing.Image, config.Models.Image, was.Models.Image},
	}
	for _, target := range config.Models.LLMFallbacks {
		var stood string
		if slices.Contains(was.Models.LLMFallbacks, target) {
			stood = target
		}
		models = append(models, setting{"llm_fallbacks", routing.LLM, target, stood})
	}
	for i, child := range config.Agents {
		var stood string
		if slices.ContainsFunc(was.Agents, func(before store.ChildAgent) bool { return before.LLM == child.LLM }) {
			stood = child.LLM
		}
		models = append(models, setting{fmt.Sprintf("agents[%d].llm", i), routing.LLM, child.LLM, stood})
	}
	if guardrail.Screens(config.Guardrail) {
		if screening, err := guardrail.Parse(config.Guardrail); err == nil {
			var target string
			var modality routing.Modality
			switch screening.Kind {
			case guardrail.KindDecisionModel:
				modality, target = routing.DecisionModel, s.guardrailClassifierTarget(screening)
			case guardrail.KindLLM:
				modality, target = routing.LLM, cmp.Or(screening.Target, llmDefaultTarget)
			}
			var stood string
			if config.Guardrail == was.Guardrail {
				stood = target
			}
			if target != "" {
				models = append(models, setting{"guardrail", modality, target, stood})
			}
		}
	}
	for _, model := range models {
		if model.target == "" || (!moved && model.target == model.stood) {
			continue
		}
		router, ok := s.routers[model.modality]
		if !ok {
			continue
		}
		served, err := router.InRegion(ctx, model.target, region, nil)
		if err == nil && !served && hipaa {
			// A shortcut can have a model in the region that only an agent with hipaa reaches.
			served, err = router.Meets(ctx, config.CustomerID, model.target, region, options.DataPolicy{HIPAA: &hipaa})
		}
		switch {
		case err != nil && model.modality != routing.Image:
			continue
		case errors.Is(err, routing.ErrRequest):
			// A session refuses a model it cannot route when it opens; nothing refuses a picture
			// target until a draw after the turn fails, so one nothing answers to is refused here.
			unmet = append(unmet, fmt.Sprintf("image: %s is not something this deployment draws with", model.target))
			continue
		case err != nil:
			// Whether the target routes could not be told, which is no fault of the save's.
			return APIError{}, false, err
		}
		if !served {
			unmet = append(unmet, fmt.Sprintf("%s: no instance of %s in region %s", model.setting, model.target, region))
			continue
		}
		billed = append(billed, instancesIn(ctx, router, model.setting, model.modality, model.target, region, keyed)...)
	}

	namespace := strings.TrimSpace(config.KnowledgeNamespace)
	if s.knowledge != nil && namespace != "" && (moved || namespace != strings.TrimSpace(was.KnowledgeNamespace)) {
		place, kept, err := s.knowledge.Place(ctx, config.CustomerID, namespace)
		if err != nil {
			return APIError{}, false, err
		}
		switch {
		case kept && place.Region != region:
			unmet = append(unmet, fmt.Sprintf("knowledge: the knowledge base %q is kept in %s, and a knowledge base is never moved to another region",
				namespace, place.Region))
		case !kept && !slices.Contains(s.knowledge.Regions(), region):
			unmet = append(unmet, fmt.Sprintf("knowledge: this deployment keeps no knowledge in region %s", region))
		default:
			billed = append(billed, vendorWorkIn("knowledge", routing.Knowledge, s.knowledge.Provider(), region, keyed,
				metered.KnowledgeLookup, metered.KnowledgeWrite, metered.KnowledgeStorage)...)
		}
	}

	if s.sessions != nil && config.Sandbox.Provider != "" && (moved || was.Sandbox.Provider == "") {
		if s.sessions.SandboxesIn(region) {
			billed = append(billed, vendorWorkIn("sandbox", routing.Sandbox, providerkeys.Daytona, region, keyed,
				metered.SandboxRunning, metered.SandboxStopped)...)
		} else {
			unmet = append(unmet, fmt.Sprintf("sandbox: this deployment runs no sandboxes in region %s", region))
		}
	}

	if list := s.priceList(); list != nil {
		for _, work := range billed {
			if len(list.Unpriced([]pricing.Item{work.item})) > 0 {
				unmet = append(unmet, fmt.Sprintf("%s: %s has no price", work.setting, itemName(work.item)))
			}
		}
	}

	if len(unmet) == 0 {
		return APIError{}, true, nil
	}
	parts := strings.Join(unmet, "; ")
	return invalidRequest(fmt.Sprintf("this deployment cannot do part of the work of the agent in the region %q: %s", region, parts)).
		WithExceptionFields(map[string]string{"region": parts}), false, nil
}

// chooseAnotherPolicy is the advice of a refusal that the caller fixes by picking a different routing_policy.
// The agent saves and the app settings share it, so both give the caller the same words.
const chooseAnotherPolicy = "set a different routing_policy"

// changeAppPolicy is the advice of a refusal that no routing_policy of the agent can fix.
const changeAppPolicy = "change the routing_policy of the app first"

// routingPolicyField names the routing_policy request field in a refusal.
const routingPolicyField = "routing_policy"

// routingPolicyRefusal refuses an agent whose routing_policy, or its app's, cannot be kept. It runs
// on every save, an unchanged one too, because a kept agent would still run outside the geography.
func (s *Server) routingPolicyRefusal(ctx context.Context, config store.AgentConfig) (APIError, bool, error) {
	app, err := s.store.Apps.RoutingPolicy(ctx, config.CustomerID, "")
	if err != nil {
		return APIError{}, false, err
	}
	effective := shardmap.Effective(string(app), config.RoutingPolicy)
	var sent any
	if config.RoutingPolicy != "" {
		sent = config.RoutingPolicy
	}
	refuse := func(message string) APIError { return bodyFieldRefusal(routingPolicyField, message, sent) }
	if sent != nil && effective != shardmap.Policy(config.RoutingPolicy) {
		advice := fmt.Sprintf("set routing_policy to %q or to an empty value", app)
		// Every save of an agent in a canada_only app is refused below, so no policy of the agent helps.
		if app == shardmap.PolicyCanadaOnly {
			advice = changeAppPolicy
		}
		return refuse(fmt.Sprintf("the app has the routing_policy %q: %s", app, advice)), true, nil
	}

	named, fix := fmt.Sprintf("the routing_policy %q", effective), chooseAnotherPolicy
	if sent == nil {
		named += " of the app"
	}
	if app.Strict() {
		fix = changeAppPolicy
	}
	if effective == shardmap.PolicyCanadaOnly {
		return refuse(fmt.Sprintf("no model is available in %s, where %s keeps the work: %s", geographyName(shardmap.GeographyCanada), named, fix)), true, nil
	}
	if !effective.Strict() {
		return APIError{}, false, nil
	}
	geography := effective.Residency()
	if allowed := s.shards.Allowed(effective); allowed != nil && s.directory != nil && s.directory.Shard() != "" &&
		!slices.Contains(allowed, s.directory.Shard()) {
		return refuse(fmt.Sprintf("the region of the app is outside %s, where %s keeps the work: %s",
			geographyName(geography), named, fix)), true, nil
	}
	// The region and the geography are both us or eu, so they compare directly.
	if region := cmp.Or(config.Region, pricing.DefaultRegion); region != geography {
		fix := fmt.Sprintf("set region to %q", geography)
		// A knowledge base is never moved, so an agent whose base is kept elsewhere cannot change region.
		if namespace := strings.TrimSpace(config.KnowledgeNamespace); s.knowledge != nil && namespace != "" {
			place, kept, err := s.knowledge.Place(ctx, config.CustomerID, namespace)
			if err != nil {
				return APIError{}, false, err
			}
			if kept && place.Region != geography {
				fix = fmt.Sprintf("create a new agent config with region %q, because the knowledge base stays in the region %q",
					geography, place.Region)
			}
		}
		return bodyFieldRefusal("region", fmt.Sprintf("the region %q is outside %s, where %s keeps the work: %s",
			region, geographyName(geography), named, fix), region), true, nil
	}
	// A child runs its models in its own region, inside this agent's conversation. An inline one
	// has its parent's.
	for i, child := range config.Agents {
		if child.Config == "" {
			continue
		}
		found, err := s.store.AgentConfigs.GetByName(ctx, config.CustomerID, child.Config)
		if errors.Is(err, store.ErrNoAgentConfig) {
			continue
		}
		if err != nil {
			return APIError{}, false, err
		}
		if cmp.Or(found.Region, pricing.DefaultRegion) != geography {
			return bodyFieldRefusal(fmt.Sprintf("agents[%d].config", i), fmt.Sprintf("the region of the agent config %q is outside %s, "+
				"where %s keeps the work: set its region to %q",
				found.Name, geographyName(geography), named, geography), child.Config), true, nil
		}
	}
	return APIError{}, false, nil
}

// settingItem is a piece of work an agent's setting asks for.
type settingItem struct {
	setting string
	item    pricing.Item
}

// instancesIn is the work of each instance target resolves to in region, and its BYOK twin
// where the router takes a customer key for the instance's vendor and keyed holds one. A
// customer's own model bills nothing.
func instancesIn(ctx context.Context, router routing.Inspector, setting string, modality routing.Modality, target, region string,
	keyed map[string]bool) []settingItem {
	candidates, err := router.Resolve(ctx, target, nil)
	if err != nil {
		return nil
	}
	takes, _ := router.(interface{ TakesCustomerKey(provider string) bool })
	var billed []settingItem
	seen := map[string]bool{}
	for _, candidate := range candidates {
		instance := candidate.Config
		if instance.Provider == routing.CustomProvider || cmp.Or(instance.Region, pricing.DefaultRegion) != region {
			continue
		}
		own := routing.ItemOf(modality, instance, nil)
		if seen[itemName(own)] {
			continue
		}
		seen[itemName(own)] = true
		billed = append(billed, settingItem{setting, own})
		if takes != nil && keyed[instance.Provider] && takes.TakesCustomerKey(instance.Provider) {
			instance.BYOK = true
			billed = append(billed, settingItem{setting, routing.ItemOf(modality, instance, nil)})
		}
	}
	return billed
}

// vendorWorkIn is each model of a vendor's work in region, and its BYOK twin where keyed holds
// the customer's key for the vendor.
func vendorWorkIn(setting string, modality routing.Modality, vendor, region string, keyed map[string]bool, models ...string) []settingItem {
	var billed []settingItem
	for _, model := range models {
		work := pricing.Item{Modality: string(modality), Provider: vendor, Model: model, Region: region}
		billed = append(billed, settingItem{setting, work})
		if keyed[vendor] {
			work.BYOK = true
			billed = append(billed, settingItem{setting, work})
		}
	}
	return billed
}

// keyedIn is the vendors the customer keeps a key for in region, read through the store's cache. A key
// is not opened: that one is kept is what bills its work under the BYOK twin.
func (s *Server) keyedIn(ctx context.Context, customerID, region string) (map[string]bool, error) {
	keyed := map[string]bool{}
	if s.store == nil || customerID == "" {
		return keyed, nil
	}
	keys, err := s.store.ProviderKeys.SelectAll(ctx, customerID)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if key.Region == region {
			keyed[key.Provider] = true
		}
	}
	return keyed, nil
}

// priceList is the price list in force, nil where the server prices by something else.
func (s *Server) priceList() *pricing.List {
	if s.prices != nil {
		return s.prices.List()
	}
	list, _ := s.pricer.(*pricing.List)
	return list
}
