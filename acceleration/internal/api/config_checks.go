package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// shadowedBuiltIn is a tool group entry that declares a function of the caller's own under
// the name of one of the router's built-in tools (agent.BuiltInTool), with where it is.
type shadowedBuiltIn struct {
	name, does string
	// field is where the problem is as a message names it, path as exception_fields does.
	field, path string
	// defined is whether the config defines the function, rather than only listing its name.
	defined bool
}

// shadowedBuiltIns are the entries of groups that declare a function of the caller's own by the
// name of a built-in tool. A group entry that names a built-in tool is how a config sets the
// loading and the output_retention of that built-in tool (the session's toolLoading), so
// only an entry that also says it is a function of the caller's own is one:
//   - when the config defines any of its functions, an entry the config defines;
//   - when it defines none, and the functions come from the SDK at run time, an entry of a
//     group that sets neither loading nor output_retention, so configures nothing.
func shadowedBuiltIns(groups []store.ToolGroup) []shadowedBuiltIn {
	defines := slices.ContainsFunc(groups, func(group store.ToolGroup) bool { return len(group.Definitions) > 0 })
	var shadowed []shadowedBuiltIn
	for i, group := range groups {
		if defines {
			for k, definition := range group.Definitions {
				name := strings.TrimSpace(definition.Name)
				if does, builtIn := agent.BuiltInTool(name); builtIn {
					shadowed = append(shadowed, shadowedBuiltIn{name: name, does: does, defined: true,
						field: fmt.Sprintf("tools[%d].definitions[%d]", i, k), path: fmt.Sprintf("tools.%d.definitions.%d.name", i, k)})
				}
			}
			continue
		}
		if group.Loading != "" || group.OutputRetention != "" {
			continue
		}
		for j, tool := range group.Tools {
			name := strings.TrimSpace(tool)
			if does, builtIn := agent.BuiltInTool(name); builtIn {
				shadowed = append(shadowed, shadowedBuiltIn{name: name, does: does,
					field: fmt.Sprintf("tools[%d].tools", i), path: fmt.Sprintf("tools.%d.tools.%d", i, j)})
			}
		}
	}
	return shadowed
}

// problem is what is wrong with the entry, and how to fix it in where.
func (s shadowedBuiltIn) problem(where string) string {
	declared, fix := "has", "give your function another name"+where+", or set loading or output_retention on the group to configure the built-in tool"
	if s.defined {
		declared, fix = "defines", "give your function another name"+where+", or remove its definition to have the group configure the built-in tool"
	}
	return fmt.Sprintf("%s %s %q, the name of the router's built-in tool that %s: in most sessions the built-in tool "+
		"takes the calls by that name, so a function of yours by it does not run. To fix it, %s", s.field, declared, s.name, s.does, fix)
}

// builtInToolRefusal refuses a function of the caller's own named as one of the router's
// built-in tools (shadowedBuiltIns). One that prior already declared is let through, so a config
// stored before the check can still be changed in other ways; a sync warns about it
// (builtInToolWarnings).
func builtInToolRefusal(groups, prior []store.ToolGroup) (APIError, bool) {
	held := map[string]bool{}
	for _, was := range shadowedBuiltIns(prior) {
		held[was.name] = true
	}
	for _, shadowed := range shadowedBuiltIns(groups) {
		if held[shadowed.name] {
			continue
		}
		return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: shadowed.problem("")}.
			WithExceptionFields(map[string]string{shadowed.path: "is the name of a built-in tool"}), true
	}
	return APIError{}, false
}

// builtInToolWarnings name each function of the caller's own named as a built-in tool, for a
// sync to say about one that builtInToolRefusal let through.
func builtInToolWarnings(groups []store.ToolGroup) []string {
	var warnings []string
	for _, shadowed := range shadowedBuiltIns(groups) {
		warnings = append(warnings, shadowed.problem(" in agent.yaml"))
	}
	return warnings
}

// durationWarnings says what a max_duration_seconds of 0 lets a voice call do. A limits block
// that leaves it out keeps the default, so only an explicit 0 is warned about. A text agent is
// warned too: a session of it becomes a voice call with start_voice, a phone call or the audio
// socket, and keeps the config's limits.
func durationWarnings(config store.AgentConfig) []string {
	limits := config.Limits
	if limits.MaxDurationSeconds == nil || *limits.MaxDurationSeconds != 0 {
		return nil
	}
	return []string{fmt.Sprintf("limits.max_duration_seconds is 0, so a voice call of this agent has no time limit: "+
		"while someone keeps talking, the call runs and is billed until it is hung up, and only "+
		"max_idle_timeout_seconds (%d seconds) ends a quiet one. For the default of %d seconds, "+
		"leave it out of limits or send an empty limits object; or set the longest call you accept", int(limits.EffectiveMaxIdleTimeout().Seconds()), store.DefaultMaxDurationSeconds)}
}

// modelTarget is one routing target a config names, with the field that names it.
type modelTarget struct {
	// field is the field as a message names it (llm_fallbacks[0]), and path as exception_fields
	// does (llm_fallbacks.0).
	field, path string
	modality    routing.Modality
	target      string
	stored      bool
	// sentinel is a value the field takes to turn the model off (none, for subagent and
	// search), which names no router config whatever the app named one.
	sentinel bool
	// listed is whether the target is an entry of a priority list (llm with llm_fallbacks),
	// which may also name a bare vendor, rather than a single target, which may not.
	listed bool
}

// routesTarget reports whether config routes the target as its field reads it: a priority list
// entry by any name it holds, a single target only by a provider/model or a shortcut.
func routesTarget(config routing.ModalityConfig, named modelTarget) bool {
	if named.listed {
		return config.Names(named.target)
	}
	return config.CheckTarget(named.target) == nil
}

// modelTargets are the routing targets of config, each marked stored when prior named it in
// the same field, or anywhere in its fallbacks for a fallback, so a reordered list is not new.
func modelTargets(config, prior store.AgentConfig) []modelTarget {
	one := func(field string, modality routing.Modality, target, was string) modelTarget {
		target = strings.TrimSpace(target)
		return modelTarget{field: field, path: field, modality: modality, target: target, stored: target == strings.TrimSpace(was)}
	}
	off := func(target modelTarget, none string) modelTarget {
		target.sentinel = target.target == none
		return target
	}
	named := []modelTarget{
		one("llm", routing.LLM, config.Models.LLM, prior.Models.LLM),
		off(one("subagent", routing.LLM, config.Models.Subagent, prior.Models.Subagent), session.NoSubagent),
		one("stt", routing.STT, config.Models.STT, prior.Models.STT),
		one("tts", routing.TTS, config.Models.TTS, prior.Models.TTS),
		one("sts", routing.STS, config.Models.STS, prior.Models.STS),
		off(one("search", routing.Search, config.Models.Search, prior.Models.Search), session.NoSearch),
		one("image", routing.Image, config.Models.Image, prior.Models.Image),
	}
	// With fallbacks, llm heads a priority list (agent.pipeline), which may name a vendor.
	named[0].listed = len(config.Models.LLMFallbacks) > 0
	for i, fallback := range config.Models.LLMFallbacks {
		target := strings.TrimSpace(fallback)
		stored := slices.ContainsFunc(prior.Models.LLMFallbacks, func(was string) bool { return strings.TrimSpace(was) == target })
		named = append(named, modelTarget{field: fmt.Sprintf("llm_fallbacks[%d]", i), path: fmt.Sprintf("llm_fallbacks.%d", i),
			modality: routing.LLM, target: target, stored: stored, listed: true})
	}
	for i, child := range config.Agents {
		stored := slices.ContainsFunc(prior.Agents, func(was store.ChildAgent) bool { return was.LLM == child.LLM })
		named = append(named, modelTarget{field: fmt.Sprintf("agents[%d].llm", i), path: fmt.Sprintf("agents.%d.llm", i),
			modality: routing.LLM, target: child.LLM, stored: stored})
	}
	return named
}

// routerConfigTargets refuses a model field that names one of the app's router configs. A
// session of an agent routes its models by provider/model or shortcut and never reads a
// router config, so an agent that names one cannot route that model. A target this deployment
// routes is never refused, even if a router config has the same name. A field that prior
// already held is let through, so a config stored before the check can still be changed in
// other ways, and its warning is returned instead, for a sync to give.
func (s *Server) routerConfigTargets(ctx context.Context, customerID string, config, prior store.AgentConfig) (APIError, bool, []string, error) {
	var warnings []string
	for _, named := range modelTargets(config, prior) {
		if named.target == "" || named.sentinel {
			continue
		}
		if _, own := routing.CustomName(named.target); own {
			continue
		}
		if routed, ok := s.routerFor(Modality(named.modality)); ok && routesTarget(routed.Config(), named) {
			continue
		}
		found, err := s.namesRouterConfig(ctx, customerID, named.target)
		if err != nil {
			return APIError{}, false, nil, err
		}
		if !found {
			continue
		}
		problem := fmt.Sprintf("%s names the router config %q, which an agent cannot use: a session of the agent "+
			"routes each of its models by a shortcut or a provider/model and does not read router configs", named.field, quote.Value(named.target))
		if !named.stored {
			return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
				Message: problem + ". Set a shortcut or a provider/model"}.
				WithExceptionFields(map[string]string{named.path: "names a router config, which an agent cannot use"}), true, nil, nil
		}
		warnings = append(warnings, problem+", so its sessions cannot route it. Set a shortcut or a provider/model in agent.yaml")
	}
	return APIError{}, false, warnings, nil
}

// namesRouterConfig reports whether the customer holds a router config with the ID or the name
// target, as a modality stream finds one (routerOptions).
func (s *Server) namesRouterConfig(ctx context.Context, customerID, target string) (bool, error) {
	if s.store == nil {
		return false, nil
	}
	_, err := s.findRouterConfig(ctx, customerID, target)
	if errors.Is(err, store.ErrNoRouterConfig) {
		return false, nil
	}
	return err == nil, err
}

// sandboxEntry is an entry of a config's allowed_domains or network_allow_list that cannot work
// or that names a private range (sandbox.DomainProblem, sandbox.RangeProblem).
type sandboxEntry struct {
	// field is the entry as a message names it (sandbox_options.allowed_domains[0]), and path
	// as exception_fields does (sandbox_options.allowed_domains.0).
	field, path, value, problem string
	stored                      bool
	// whole is whether the entry covers the whole network (sandbox.Config.ReachesTheWholeNetwork),
	// which the sandbox limits count as full network access.
	whole bool
}

// sandboxEntries are the entries of options that cannot work or that name a private range, each
// marked stored when prior holds the same entry in the same list, so a reordered list is not new.
func sandboxEntries(options, prior sandbox.Config) []sandboxEntry {
	var entries []sandboxEntry
	for _, list := range []struct {
		name          string
		values, prior []string
		problem       func(string) string
		alone         func(string) sandbox.Config
	}{
		{"allowed_domains", options.AllowedDomains, prior.AllowedDomains, sandbox.DomainProblem,
			func(value string) sandbox.Config { return sandbox.Config{AllowedDomains: []string{value}} }},
		{"network_allow_list", options.NetworkAllowList, prior.NetworkAllowList, sandbox.RangeProblem,
			func(value string) sandbox.Config { return sandbox.Config{NetworkAllowList: []string{value}} }},
	} {
		for i, value := range list.values {
			if problem := list.problem(value); problem != "" {
				entries = append(entries, sandboxEntry{field: fmt.Sprintf("sandbox_options.%s[%d]", list.name, i),
					path: fmt.Sprintf("sandbox_options.%s.%d", list.name, i), value: value, problem: problem,
					stored: slices.Contains(list.prior, value), whole: list.alone(value).ReachesTheWholeNetwork()})
			}
		}
	}
	return entries
}

// message says what is wrong with the entry, and where it is set.
func (e sandboxEntry) message(where string) string {
	return fmt.Sprintf("%s %q%s %s", e.field, quote.Value(e.value), where, e.problem)
}

// sandboxEntryRefusal refuses an allowed_domains or network_allow_list entry that cannot work
// or that names a private range, and a network_allow_list longer than the sandbox takes. One
// that prior already held is let through, and so is a long list of ranges prior already held,
// so a config stored before the check can still be changed in other ways; a sync warns about it
// (sandboxEntryWarnings).
func sandboxEntryRefusal(options, prior sandbox.Config) (APIError, bool) {
	if tooManyRanges(options) && (len(options.NetworkAllowList) > len(prior.NetworkAllowList) ||
		slices.ContainsFunc(options.NetworkAllowList, func(entry string) bool {
			return !slices.Contains(prior.NetworkAllowList, entry)
		})) {
		problem := fmt.Sprintf("must have %d items or fewer", sandbox.MaxNetworkAllowList)
		return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: "sandbox_options.network_allow_list " + problem}.
			WithExceptionFields(map[string]string{"sandbox_options.network_allow_list": problem}), true
	}
	for _, entry := range sandboxEntries(options, prior) {
		if entry.stored {
			continue
		}
		return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: entry.message("")}.
			WithExceptionFields(map[string]string{entry.path: entry.problem}), true
	}
	return APIError{}, false
}

// sandboxEntryWarnings name each allowed_domains or network_allow_list entry that cannot work
// or that names a private range, for a sync to say about one that sandboxEntryRefusal let
// through.
func sandboxEntryWarnings(options sandbox.Config) []string {
	var warnings []string
	if tooManyRanges(options) {
		warnings = append(warnings, fmt.Sprintf("sandbox_options.network_allow_list in agent.yaml has %d items, and the sandbox "+
			"takes %d or fewer: a sandbox of the agent cannot be made until you remove some", len(options.NetworkAllowList), sandbox.MaxNetworkAllowList))
	}
	for _, entry := range sandboxEntries(options, sandbox.Config{}) {
		warning := entry.message(" in agent.yaml")
		if entry.whole {
			warning += ". The entry covers the whole network, which counts as full network access: where the sandbox " +
				"limits allow only allow lists, sessions of the agent run without the sandbox until you change it"
		}
		warnings = append(warnings, warning)
	}
	return warnings
}

// tooManyRanges reports whether options have more network_allow_list ranges than the sandbox
// provider takes.
func tooManyRanges(options sandbox.Config) bool {
	return len(options.NetworkAllowList) > sandbox.MaxNetworkAllowList
}

// inlineSubagentToolWarnings name each tool listed on an inline subagent that the agent config
// does not provide, because a session of the agent drops any subagent tool its parent does not
// offer and the subagent would otherwise run without it silently.
func inlineSubagentToolWarnings(config store.AgentConfig) []string {
	if len(config.Agents) == 0 {
		return nil
	}
	grouped := map[string]bool{}
	for _, group := range config.ToolGroups {
		for _, tool := range group.Tools {
			grouped[strings.TrimSpace(tool)] = true
		}
	}
	bindings := make(map[string]store.ConnectorBinding, len(config.Connectors))
	hasWhatsAppTemplates := false
	for _, binding := range config.Connectors {
		bindings[binding.Name] = binding
		if binding.ConnectorID == store.WhatsAppConnector && len(binding.Templates) > 0 {
			hasWhatsAppTemplates = true
		}
	}
	leftOut := make(map[string]bool, len(config.LeftOutConnectors))
	for _, connector := range config.LeftOutConnectors {
		leftOut[connector.Name] = true
	}

	var warnings []string
	for i, child := range config.Agents {
		if child.Instructions == "" || len(child.Tools) == 0 {
			continue
		}
		subagent := quote.Value(child.Tool)
		for _, tool := range child.Tools {
			switch {
			case tool == "search":
				if strings.TrimSpace(config.Models.Search) == session.NoSearch {
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which the agent does not have "+
						"because search is set to %q: the subagent runs without it. Remove search: none (or set a search model) in agent.yaml, "+
						"or remove %q from agents[%d].tools", i, tool, subagent, session.NoSearch, tool, i))
				}
			case tool == "lookup":
				if config.KnowledgeNamespace == "" {
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which the agent does not have "+
						"because it has no knowledge: the subagent runs without it. Add files or URLs under knowledge/, "+
						"or remove %q from agents[%d].tools in agent.yaml", i, tool, subagent, tool, i))
				}
			case grouped[tool] || tool == agent.VideoFramesTool:
				continue
			case session.IsSchedulingTool(tool):
				if !config.Scheduling.Enabled {
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which the agent does not have "+
						"because scheduling is not enabled: the subagent runs without it. Enable scheduling in agent.yaml "+
						"(or list %q in a tool group under tools), or remove it from agents[%d].tools", i, tool, subagent, tool, i))
				}
			case moderator.IsTool(tool):
				if config.Role != store.RoleAgentModerator {
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which the agent does not have "+
						"because role is not %q: the subagent runs without it. Set role to %q in agent.yaml "+
						"(or list %q in a tool group under tools), or remove it from agents[%d].tools",
						i, tool, subagent, store.RoleAgentModerator, store.RoleAgentModerator, tool, i))
				}
			case tool == session.SendTemplateTool:
				if !hasWhatsAppTemplates {
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which the agent does not have "+
						"because no WhatsApp connector binding lists templates: the subagent runs without it. Add templates to a WhatsApp binding "+
						"under connectors (or list %q in a tool group under tools) in agent.yaml, or remove it from agents[%d].tools",
						i, tool, subagent, tool, i))
				}
			default:
				if alias, toolName, cut := strings.Cut(tool, aliasSeparator); cut && alias != "" && toolName != "" {
					if binding, bound := bindings[alias]; bound {
						if bindingGrantsTool(binding, toolName) {
							continue
						}
						warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which connector %q does not grant: "+
							"the subagent runs without it. Grant %q on connector %q under connectors in agent.yaml, or remove %q from agents[%d].tools",
							i, quote.Value(tool), subagent, quote.Value(alias), quote.Value(toolName), quote.Value(alias), quote.Value(tool), i))
						continue
					}
					if leftOut[alias] {
						warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, whose connector %q was left out of the sync: "+
							"the subagent runs without it. Create the connector or connection in the app and sync again, or remove %q from agents[%d].tools",
							i, quote.Value(tool), subagent, quote.Value(alias), quote.Value(tool), i))
						continue
					}
					warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which no tool group or connector binding of the agent declares: "+
						"the subagent runs without it. Add connector %q under connectors or %q to a tool group under tools in agent.yaml, or remove it from agents[%d].tools",
						i, quote.Value(tool), subagent, quote.Value(alias), quote.Value(tool), i))
					continue
				}
				warnings = append(warnings, fmt.Sprintf("agents[%d].tools names %q for subagent %q, which no tool group of the agent declares: "+
					"the subagent runs without it. Add %q to a tool group under tools in agent.yaml, or remove it from agents[%d].tools",
					i, quote.Value(tool), subagent, quote.Value(tool), i))
			}
		}
	}
	return warnings
}

// bindingGrantsTool reports whether binding can offer a connector tool named name: the login
// tools of an optional session binding (session.IsConnectorLoginTool), a match against
// tool_patterns when set (core.Offered), or a named grant in tools otherwise.
func bindingGrantsTool(binding store.ConnectorBinding, name string) bool {
	if binding.Connection.Type == string(AgentConnectorSelectionTypeSession) && !binding.Required &&
		session.IsConnectorLoginTool(name) {
		return true
	}
	if binding.ToolPatterns != nil {
		return core.Offered(*binding.ToolPatterns, name)
	}
	return slices.ContainsFunc(binding.Tools, func(grant store.ToolGrant) bool {
		return grant.Name == name
	})
}
