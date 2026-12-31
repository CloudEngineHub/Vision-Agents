package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentconfig"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/sipuri"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/danielgtaylor/huma/v2"
)

var errNoConfigs = apierr.ErrNoConfigs

// errPluginsRetired, errPluginEventsRetired and errMCPServersRetired refuse a save that still
// names what connectors replaced. A request's unknown fields are ignored (openapi.go), so
// leaving the keys out of the schema would let an older client lose its tools with no word.
var (
	errPluginsRetired      = invalidRequest("plugins is not accepted: add the provider to connectors")
	errPluginEventsRetired = invalidRequest("plugin_events is not accepted: add the provider to connectors")
	errMCPServersRetired   = invalidRequest("mcp_servers is not accepted: add a custom connector for each server to connectors")
)

// retiredPlugin is one entry of a request's plugins: a catalog id or an object, as a client
// sent before connectors. Nothing in it is read, but its shape is still checked, so an entry
// that never was one, such as a number, is refused by the schema (validation_failed) as before.
type retiredPlugin struct{ json.RawMessage }

func (retiredPlugin) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{{Type: huma.TypeString}, {Type: huma.TypeObject}}}
}

// retiredProblems is the refusal of a save naming any plugin, plugin event or MCP server.
// An empty list names nothing, so a client that sends one saves as before. The entries of
// plugin_events and mcp_servers are objects, as they were: a non-object one is refused by
// the schema.
func retiredProblems(prefix *huma.PathBuffer, plugins *[]retiredPlugin, events, servers *[]map[string]any) []*huma.ErrorDetail {
	var found []*huma.ErrorDetail
	if plugins != nil && len(*plugins) > 0 {
		found = append(found, invalid(prefix, "plugins", errPluginsRetired.Message, nil))
	}
	if events != nil && len(*events) > 0 {
		found = append(found, invalid(prefix, "plugin_events", errPluginEventsRetired.Message, nil))
	}
	if servers != nil && len(*servers) > 0 {
		found = append(found, invalid(prefix, "mcp_servers", errMCPServersRetired.Message, nil))
	}
	return found
}

// Resolve refuses an agent config whose own fields break a rule no tag can say.
func (r *AgentConfigRequest) Resolve(ctx huma.Context, prefix *huma.PathBuffer) []error {
	found := problems(retiredProblems(prefix, r.Plugins, r.PluginEvents, r.McpServers)...)
	if message, ok := configComplaint(ctx.Context(), *r); !ok {
		found = append(found, invalid(prefix, "", message, nil))
	}
	return found
}

// Validate refuses a tool definition that its group cannot hold, and a SIP destination that
// sipDestinationErrors refuses.
func (r *AgentConfigRequest) Validate(context.Context) error {
	return append(toolDefinitionErrors(r.Tools), sipDestinationErrors(r.Calls)...).Err()
}

// listAgentConfigs returns the calling customer's configs, newest first.
func (s *Server) listAgentConfigs(ctx context.Context, request *listAgentConfigsRequest) (*listAgentConfigsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	// A name is resolved through the index rather than by reading every config and filtering
	// here, and an empty answer is an empty list rather than a 404: this is a list endpoint,
	// and a caller looking a name up is asking whether it is there.
	if named := value(request.Name.ptr()); named != "" {
		found, err := s.store.AgentConfigs.GetByName(ctx, customerID, named)
		if errors.Is(err, store.ErrNoAgentConfig) {
			return &listAgentConfigsResponse{Body: []AgentConfig{}}, nil
		}
		if err != nil {
			return nil, err
		}
		shown, err := s.shownAgentConfigs(ctx, customerID, found)
		if err != nil {
			return nil, err
		}
		return &listAgentConfigsResponse{Body: shown}, nil
	}

	// A role is held by one live config at most, so it answers as a name does.
	if role := request.Role.ptr(); role != nil {
		found, err := s.store.AgentConfigs.GetByRole(ctx, customerID, string(*role))
		if errors.Is(err, store.ErrNoAgentConfig) {
			return &listAgentConfigsResponse{Body: []AgentConfig{}}, nil
		}
		if err != nil {
			return nil, err
		}
		shown, err := s.shownAgentConfigs(ctx, customerID, found)
		if err != nil {
			return nil, err
		}
		return &listAgentConfigsResponse{Body: shown}, nil
	}

	stored, err := s.store.AgentConfigs.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}

	listed, err := s.shownAgentConfigs(ctx, customerID, stored...)
	if err != nil {
		return nil, err
	}
	return &listAgentConfigsResponse{Body: listed}, nil
}

// createAgentConfig stores a configuration sessions can be created from.
func (s *Server) createAgentConfig(ctx context.Context, request *createAgentConfigRequest) (*createAgentConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	if refusal, ok := s.residencyRefusal(request.Body.RoutingPolicy); !ok {
		return nil, refusal
	}
	if failure, refused, err := s.hipaaOffRefusal(ctx, customerID, request.Body.Hipaa); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	copied, err := s.copiedBindings(ctx, customerID, request.Body.Tags)
	if err != nil {
		return nil, err
	}
	if message, ok, err := s.unboundConnectors(ctx, customerID, request.Body.Connectors, request.Body.Tools, copied, definitionCache{}); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}

	config := storedConfig(request.Body, customerID)
	s.defaultVoiceSTS(ctx, &config, request.Body.Sts != nil)
	if message, ok := textSubagentComplaint(&config, request.Body.Subagent); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok := schedulingComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.floorControlRefusal(request.Body.FloorControl, request.Body.EndOfTurn); refused {
		return nil, failure
	}
	if _, message, ok := s.floorControlComplaint(ctx, config.FloorControl, store.FloorControl{}); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok := callsComplaint(config.Calls); !ok {
		return nil, invalidRequest(message)
	}
	testCopy, err := s.testCopyOf(ctx, customerID, config.Tags)
	if err != nil {
		return nil, err
	}
	if failure, refused := tagsRefusal(config.Tags, testCopy.Tags); refused {
		return nil, failure
	}
	if failure, refused, err := s.toollessBindingRefusal(ctx, customerID, config.Connectors, testCopy.Connectors); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if message, ok := teamTagComplaint(config.Tags, testCopy.Tags); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := approvalTitleRefusal(config.ToolGroups, testCopy.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := builtInToolRefusal(config.ToolGroups, testCopy.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := sandboxEntryRefusal(config.Sandbox.Options, testCopy.Sandbox.Options); refused {
		return nil, failure
	}
	if message, ok := toolsComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.channelsComplaint(ctx, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sandboxBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sensitiveBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused, _, err := s.routerConfigTargets(ctx, customerID, config, testCopy); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if failure := s.voiceModelComplaint(config, store.AgentConfig{}); failure != nil {
		return nil, failure
	}
	if message, ok := s.llmFallbacksComplaint(config, nil); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.childAgentsComplaint(ctx, customerID, &config, nil); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	// A test copy carries the sandbox of the config it copies, which its limits already let through.
	var copiedSandbox *savedSandbox
	if testCopy.ID != "" {
		copiedSandbox = sandboxOfConfig(testCopy)
	}
	if failure, refused := s.sandboxLimitsComplaint(ctx, customerID, config, copiedSandbox); refused {
		return nil, failure
	}
	if failure, refused, err := s.routingPolicyRefusal(ctx, config); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if refusal, ok, err := s.regionComplaint(ctx, config, nil); err != nil {
		return nil, err
	} else if !ok {
		return nil, refusal
	}
	if failure, refused, err := s.dataRulesRefusal(ctx, config, nil); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if err := s.store.AgentConfigs.Insert(ctx, &config); err != nil {
		return nil, storeFailure(err, errAgentNameTaken)
	}
	stored := toAgentConfig(config)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditAgentConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditCreated, Changes: auditDiff(nil, stored),
	})
	s.syncChatRetentionForApp(ctx, customerID)
	shown, err := s.shownAgentConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &createAgentConfigResponse{Body: shown}, nil
}

// getAgentConfig returns one config.
func (s *Server) getAgentConfig(ctx context.Context, request *getAgentConfigRequest) (*getAgentConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Id))
	}
	shown, err := s.shownAgentConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &getAgentConfigResponse{Body: shown}, nil
}

// updateAgentConfig replaces a config with what it now is.
func (s *Server) updateAgentConfig(ctx context.Context, request *updateAgentConfigRequest) (*updateAgentConfigResponse, error) {
	return onTheConfigAsItIs(func() (*updateAgentConfigResponse, error) { return s.tryUpdateAgentConfig(ctx, request) })
}

// tryUpdateAgentConfig is one try of updateAgentConfig, on the config as it reads it.
func (s *Server) tryUpdateAgentConfig(ctx context.Context, request *updateAgentConfigRequest) (*updateAgentConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	if refusal, ok := s.residencyRefusal(request.Body.RoutingPolicy); !ok {
		return nil, refusal
	}
	if failure, refused, err := s.hipaaOffRefusal(ctx, customerID, request.Body.Hipaa); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}

	existing, err := s.store.AgentConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Id))
	}
	groups := request.Body.Tools
	if groups == nil {
		groups = renderedToolGroups(existing.ToolGroups)
	}
	if message, ok, err := s.unboundConnectors(ctx, customerID, request.Body.Connectors, groups, existing.Connectors, definitionCache{}); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}

	config := storedConfig(request.Body, customerID)
	if message, ok := textSubagentComplaint(&config, request.Body.Subagent); !ok {
		return nil, invalidRequest(message)
	}
	config.ID = existing.ID
	config.CreatedAt = existing.CreatedAt
	// Unlike the rest of an update, bindings left out are kept rather than cleared: a client
	// written before they existed saves a config without them, and saving it would otherwise
	// take away every tool the agent was granted.
	if request.Body.Connectors == nil {
		config.Connectors = existing.Connectors
	}
	// Kept for the same reason: a client that does not know the setting must not turn the
	// cards off by saving.
	if request.Body.EpisodeCards == nil {
		config.EpisodeCards = existing.EpisodeCards
	}
	// Kept for the same reason: a client that does not know the list must not stop the agent
	// answering in the channel types it names.
	if request.Body.ChatChannels == nil {
		config.Channels.Chat = existing.Channels.Chat
	}
	// Kept for the same reason: a client that does not know the role must not take it away
	// from the agent the chat worker looks for by it.
	if request.Body.Role == nil {
		config.Role = existing.Role
	}
	// Kept for the same reason: a client that does not know the region must not move the
	// agent's work out of it by saving.
	if request.Body.Region == nil {
		config.Region = existing.Region
	}
	// Kept for the same reason: a client that does not know the policy must not move the
	// agent's work out of the regions it is kept in by saving.
	if request.Body.RoutingPolicy == nil {
		config.RoutingPolicy = existing.RoutingPolicy
	}
	// Kept for the same reason: a client that does not know the list must not take away the
	// model a custom one falls back to by saving.
	if request.Body.LlmFallbacks == nil {
		config.Models.LLMFallbacks = existing.Models.LLMFallbacks
	}
	// Kept for the same reason: a client that does not know the data policy must not let the
	// agent's conversations reach a model it rules out by saving.
	if request.Body.LlmDataPolicy == nil {
		config.Models.LLMDataPolicy = existing.Models.LLMDataPolicy
	}
	if request.Body.Hipaa == nil {
		config.HIPAA = existing.HIPAA
	}
	// Kept for the same reason: a client that does not know the setting must not turn Stream
	// Moderation off by saving.
	if request.Body.Moderation == nil {
		config.Moderation = existing.Moderation
	}
	// Kept for the same reason: a client that does not know the list must not take away the
	// agents this one hands work to by saving.
	if request.Body.Agents == nil {
		config.Agents = existing.Agents
	}
	// Kept for the same reason: a client that does not know the identity must not give a
	// device's sessions a nameless agent of their own again by saving.
	if request.Body.Identity == nil {
		config.Identity = existing.Identity
	}
	// Kept for the same reason: a client that does not know the setting must not shorten the
	// agent's cache lifetime by saving.
	if request.Body.PromptCacheTtl == nil {
		config.PromptCacheTTL = existing.PromptCacheTTL
	}
	// Only a sync writes them, so a save from the dashboard keeps them.
	config.LeftOutConnectors = existing.LeftOutConnectors
	// Kept for the same reason: a client that does not know the groups must not take away
	// every function the agent offers by saving.
	if request.Body.Tools == nil {
		config.ToolGroups = existing.ToolGroups
	}
	config.ReviewInstructions = resolveReview(existing.ReviewInstructions, request.Body.Review)
	config.UIInstructions = override(existing.UIInstructions, request.Body.UiInstructions)
	// Field by field, as the doc says of an update: a block naming only the limit keeps
	// enabled and the zone.
	config.Scheduling = schedulingOr(existing.Scheduling, request.Body.Scheduling)
	config.Calls = callsOr(existing.Calls, request.Body.Calls)
	config.Limits = limitsOr(existing.Limits, request.Body.Limits)
	config.ResumeHistory = resumeHistoryOr(existing.ResumeHistory, request.Body.ResumeHistory)
	config.FloorControl = floorControlOr(existing.FloorControl, request.Body.FloorControl)
	if message, ok := schedulingComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.floorControlRefusal(request.Body.FloorControl, request.Body.EndOfTurn); refused {
		return nil, failure
	}
	if _, message, ok := s.floorControlComplaint(ctx, config.FloorControl, existing.FloorControl); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok := callsComplaint(config.Calls); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := tagsRefusal(config.Tags, existing.Tags); refused {
		return nil, failure
	}
	if failure, refused, err := s.toollessBindingRefusal(ctx, customerID, config.Connectors, existing.Connectors); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if message, ok := teamTagComplaint(config.Tags, existing.Tags); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := approvalTitleRefusal(config.ToolGroups, existing.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := builtInToolRefusal(config.ToolGroups, existing.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := sandboxEntryRefusal(config.Sandbox.Options, existing.Sandbox.Options); refused {
		return nil, failure
	}
	if message, ok := toolsComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.channelsComplaint(ctx, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.storedSkillSandboxComplaint(ctx, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sandboxBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sensitiveBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused, _, err := s.routerConfigTargets(ctx, customerID, config, existing); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if failure := s.voiceModelComplaint(config, existing); failure != nil {
		return nil, failure
	}
	if message, ok := s.llmFallbacksComplaint(config, existing.Models.LLMFallbacks); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.childAgentsComplaint(ctx, customerID, &config, &existing); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.sandboxLimitsComplaint(ctx, customerID, config, sandboxOfConfig(existing)); refused {
		return nil, failure
	}
	if failure, refused, err := s.routingPolicyRefusal(ctx, config); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if refusal, ok, err := s.regionComplaint(ctx, config, &existing); err != nil {
		return nil, err
	} else if !ok {
		return nil, refusal
	}
	if failure, refused, err := s.dataRulesRefusal(ctx, config, &existing); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	// Only over existing, which may have come from the cache: the fields kept from it above are
	// what another save since then wrote.
	if err := s.store.AgentConfigs.UpdateIfUnchanged(ctx, &config, existing.UpdatedAt, time.Time{}); err != nil {
		return nil, storeFailure(err, errAgentNameTaken)
	}
	stored := toAgentConfig(config)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditAgentConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditUpdated, Changes: auditDiff(toAgentConfig(existing), stored),
	})
	shown, err := s.shownAgentConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &updateAgentConfigResponse{Body: shown}, nil
}

// deleteAgentConfig stops a config being usable.
func (s *Server) deleteAgentConfig(ctx context.Context, request *deleteAgentConfigRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	// Read before it goes, so the entry recording the deletion can say what was deleted.
	existing, err := s.store.AgentConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Id))
	}
	// Children are named by name, so one deleted would leave its parent calling whichever
	// config takes the name next.
	if parent, err := s.findParentAgent(ctx, customerID, existing.Name, existing.ID); err != nil {
		return nil, err
	} else if parent != "" {
		return nil, conflict(fmt.Sprintf("the agent config with ID %q is in the agents of the agent config %q: "+
			"remove it from agents first", quote.Value(request.Id), parent))
	}
	if err := s.store.AgentConfigs.Delete(ctx, customerID, request.Id); err != nil {
		if answering, ok := errors.AsType[*store.ConfigAnswersNumbersError](err); ok {
			return nil, configAnswersNumbers(answering.Numbers)
		}
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Id))
	}
	// A deleted config's tasks have no agent left to run on: paused, they stop failing
	// every occurrence and counting against their users' limit, and stay readable. The delete
	// has committed and nothing pauses them later, so the pause outlives a caller that hung up.
	paused, cancel := detachedWrite(ctx)
	defer cancel()
	if err := s.store.ScheduledTasks.PauseForConfig(paused, customerID, request.Id); err != nil {
		s.logger.Error("could not pause a deleted config's scheduled tasks",
			"config", request.Id, "error", err)
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditAgentConfig, ResourceID: existing.ID, ResourceName: existing.Name,
		Action: store.AuditDeleted, Changes: auditDiff(toAgentConfig(existing), nil),
	})
	return nil, nil
}

// listSkills returns the calling customer's skills, newest first, or only the ones
// belonging to one agent config.
func (s *Server) listSkills(ctx context.Context, request *listSkillsRequest) (*listSkillsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	stored, err := s.store.Skills.Select(ctx, customerID, store.SkillFilter{ConfigID: value(request.ConfigId.ptr())})
	if err != nil {
		return nil, err
	}

	listed := make([]Skill, 0, len(stored))
	for _, skill := range stored {
		listed = append(listed, toSkill(skill))
	}
	return &listSkillsResponse{Body: listed}, nil
}

// createSkill defines a kind of work worth handing to the slower model.
func (s *Server) createSkill(ctx context.Context, request *createSkillRequest) (*createSkillResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.Body.ConfigId)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Body.ConfigId))
	}
	if message, ok := skillSandboxComplaint([]SkillRequest{request.Body}, config.Sandbox.Provider != ""); !ok {
		return nil, invalidRequest(message)
	}

	if message, ok := skillNameComplaint(request.Body.Name); !ok {
		return nil, invalidRequest(message)
	}

	skill := storedSkill(request.Body, customerID)
	if err := s.store.Skills.Insert(ctx, &skill); err != nil {
		return nil, storeFailure(err, errSkillNameTaken)
	}
	stored := toSkill(skill)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditSkill, ResourceID: skill.ID, ResourceName: skill.Name,
		AgentID: skill.ConfigID, Action: store.AuditCreated, Changes: auditDiff(nil, stored),
	})
	return &createSkillResponse{Body: stored}, nil
}

// getSkill returns one skill.
func (s *Server) getSkill(ctx context.Context, request *getSkillRequest) (*getSkillResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	skill, err := s.store.Skills.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoSkill, skillNotFound(request.Id))
	}
	return &getSkillResponse{Body: toSkill(skill)}, nil
}

// updateSkill replaces a skill with what it now is.
func (s *Server) updateSkill(ctx context.Context, request *updateSkillRequest) (*updateSkillResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.Body.ConfigId)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Body.ConfigId))
	}
	if message, ok := skillSandboxComplaint([]SkillRequest{request.Body}, config.Sandbox.Provider != ""); !ok {
		return nil, invalidRequest(message)
	}

	existing, err := s.store.Skills.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoSkill, skillNotFound(request.Id))
	}

	skill := storedSkill(request.Body, customerID)
	if message, ok := skillNameComplaint(skill.Name); !ok && skill.Name != strings.TrimSpace(existing.Name) {
		return nil, invalidRequest(message)
	}
	skill.ID = existing.ID
	skill.CreatedAt = existing.CreatedAt
	if err := s.store.Skills.Update(ctx, &skill); err != nil {
		return nil, storeFailure(err, errSkillNameTaken)
	}
	stored := toSkill(skill)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditSkill, ResourceID: skill.ID, ResourceName: skill.Name,
		AgentID: skill.ConfigID, Action: store.AuditUpdated,
		Changes: auditDiff(toSkill(existing), stored),
	})
	return &updateSkillResponse{Body: stored}, nil
}

// deleteSkill stops a skill being usable.
func (s *Server) deleteSkill(ctx context.Context, request *deleteSkillRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	// Read before it goes, so the entry recording the deletion can say what was deleted and
	// which agent it was under.
	existing, err := s.store.Skills.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoSkill, skillNotFound(request.Id))
	}
	if err := s.store.Skills.Delete(ctx, customerID, request.Id); err != nil {
		return nil, unknownOr(err, store.ErrNoSkill, skillNotFound(request.Id))
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditSkill, ResourceID: existing.ID, ResourceName: existing.Name,
		AgentID: existing.ConfigID, Action: store.AuditDeleted,
		Changes: auditDiff(toSkill(existing), nil),
	})
	return nil, nil
}

// errUnknownConfig, agentConfigNotFound and skillNotFound are the errors for a resource that
// belongs to another customer. The caller gets the same error as for a resource that never existed.
var errUnknownConfig = apierr.ErrUnknownConfig

func agentConfigNotFound(id string) APIError {
	return apierr.AgentConfigNotFound(quote.Value(id))
}

func skillNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the skill with ID %q does not exist", quote.Value(id)))
}

// errAgentNameTaken and errSkillNameTaken are a create or a rename to a name that another
// live agent config of the customer, or another skill of the same config, already has.
var (
	errAgentNameTaken = APIError{
		Type: ErrorTypeConflict, Code: codeNameTaken,
		Message: "an agent with this name already exists",
	}.WithExceptionFields(map[string]string{"name": "an agent with this name already exists"})
	errSkillNameTaken = APIError{
		Type: ErrorTypeConflict, Code: codeNameTaken,
		Message: "this agent already has a skill with this name",
	}.WithExceptionFields(map[string]string{"name": "this agent already has a skill with this name"})
)

// errAgentConfigChanged is a patch made from a copy of the config older than the config: it
// sent updated_at, and the config was saved after it.
var errAgentConfigChanged = conflict("the agent config changed after updated_at: get the agent config again, then repeat the update")

// errAgentConfigBusy is a save of an agent config that other saves replaced the config under on
// every try: sent again, it is made on the config as it then is.
var errAgentConfigBusy = conflict("the agent config changed during the request: send the request again")

// configSaveTries is how many times a save of an agent config is made in all while other saves
// keep replacing the config it was made from. A try is lost only to a save that landed while it
// ran, so this many saves of one config at once all land.
const configSaveTries = 5

// onTheConfigAsItIs runs save, which reads an agent config, makes a change to it, checks the
// result and stores it, again when another save replaced the config in between
// (store.ErrStaleAgentConfig). The change is then made and checked again on the config as it
// now is, rather than written over a config nobody checked it against.
func onTheConfigAsItIs[T any](save func() (T, error)) (T, error) {
	for try := 1; ; try++ {
		saved, err := save()
		if !errors.Is(err, store.ErrStaleAgentConfig) {
			return saved, err
		}
		if try == configSaveTries {
			return saved, errAgentConfigBusy
		}
	}
}

// errAgentRoleTaken is a save that would give a second live agent config of the customer a
// role another one holds. The one there is, agent_moderator, is what the chat worker finds the
// app's moderator by, so two would leave it guessing.
var errAgentRoleTaken = APIError{
	Type: ErrorTypeConflict, Code: codeRoleTaken,
	Message: "another agent config has this role",
}

// configAnswersNumbers is a delete of a config that phone numbers still answer with: deleting
// it would leave their callers reaching no agent.
func configAnswersNumbers(numbers []string) APIError {
	if len(numbers) == 1 {
		return conflict(fmt.Sprintf("the phone number %q uses this agent config: remove the agent config from the number "+
			"with DELETE /v1/phone/numbers/{e164}/agent", numbers[0]))
	}
	quoted := make([]string, 0, len(numbers))
	for _, number := range numbers {
		quoted = append(quoted, strconv.Quote(number))
	}
	return conflict(fmt.Sprintf("the phone numbers %s use this agent config: remove the agent config from each number "+
		"with DELETE /v1/phone/numbers/{e164}/agent", strings.Join(quoted, ", ")))
}

// errChannelConnectionTaken is a save that would have a second live agent config bind a
// channel connection, such as a Slack bot's, as fixed: one agent answers each message that
// comes in on it, so the connection belongs to the live config that bound it first (AI-1049).
// A test copy is not refused, since it answers nothing. channelConnectionTaken names the
// config that has it.
var errChannelConnectionTaken = APIError{
	Type: ErrorTypeConflict, Code: codeChannelConnectionTaken,
	Message: "another agent config uses this channel connection",
}

// channelConnectionTaken is errChannelConnectionTaken naming the binding, the connection and
// the config that has the connection, and how to fix it.
func channelConnectionTaken(taken *store.ChannelConnectionTakenError) APIError {
	failure := errChannelConnectionTaken
	failure.Message = fmt.Sprintf("the connection %q of the connector binding %q is already in the agent config %q "+
		"with ID %q: remove the connection from that agent config first",
		taken.ConnectionID, taken.Binding, taken.OwnerName, taken.OwnerID)
	return failure
}

// storeFailure answers err from storing an agent config, a skill, a router config or a
// voice. A name that another live one of its kind has is taken, a 409 the caller fixes by
// choosing another name. A record, a connection or a custom connector that is not there, such
// as one deleted after the request was checked, is the invalid request it has always been
// answered with. A channel connection another live agent config binds is a 409 naming that
// config, and an agent config saved after the copy a patch was made from is a 409 too.
// Anything else is the database failing rather than the
// caller, so err goes back as it is, to be answered as a 500 and recorded with its stack.
func storeFailure(err error, taken APIError) error {
	if owned, ok := errors.AsType[*store.ChannelConnectionTakenError](err); ok {
		return channelConnectionTaken(owned)
	}
	// What channelsWarnings answers, for a config saved at the same time that passed it too.
	if line, ok := errors.AsType[*store.ChannelLineTakenError](err); ok {
		return invalidRequest(fmt.Sprintf("the number %q in channels.%s is already in use by the agent config %q",
			quote.Value(line.Number), line.Kind, line.OwnerName))
	}
	switch {
	case errors.Is(err, store.ErrNameTaken):
		return taken
	case errors.Is(err, store.ErrRoleTaken):
		return errAgentRoleTaken
	case errors.Is(err, store.ErrAgentConfigChanged):
		return errAgentConfigChanged
	case errors.Is(err, store.ErrNoConnectorConnection), errors.Is(err, store.ErrNoConnectorDefinition):
		// The store names the connection or the connector that the bindings refer to.
		return invalidRequest(err.Error())
	case errors.Is(err, store.ErrNoAgentConfig):
		return invalidRequest("an agent config in the request does not exist: check its ID")
	case errors.Is(err, store.ErrNoSkill):
		return invalidRequest("a skill in the request does not exist: check its ID")
	case errors.Is(err, store.ErrNoRouterConfig):
		return invalidRequest("a router config in the request does not exist: check its ID")
	case errors.Is(err, store.ErrNoVoice):
		return invalidRequest("a voice in the request does not exist: check its ID")
	}
	return err
}

// voiceModelComplaint refuses a voice config whose stt or tts does not exist with a 400
// `validation_failed`, and one whose stt can only be used for recordings with a 400
// `invalid_request`. A config with an STS model, or a text config, opens neither and passes. `was`
// is the config before this save: a model it already opened is not checked again, so a config
// stored earlier stays editable.
func (s *Server) voiceModelComplaint(config, was store.AgentConfig) error {
	if s.streams == nil || !opensVoice(config) {
		return nil
	}
	opened := opensVoice(was)
	if s.streams.STT != nil && !(opened && config.Models.STT == was.Models.STT) {
		if answer, refused := agentconfig.ModelRefusal(agent.CheckSTT(s.streams.STT, config.Models.STT), agent.ModelSTT, agentconfig.ModelOfRequest); refused {
			return answer
		}
		if err := s.streams.STT.Live(sttrouter.Request{Target: config.Models.STT}); err != nil {
			return invalidRequest(err.Error())
		}
	}
	if s.streams.TTS != nil && !(opened && config.Models.TTS == was.Models.TTS) {
		if answer, refused := agentconfig.ModelRefusal(agent.CheckTTS(s.streams.TTS, config.Models.TTS), agent.ModelTTS, agentconfig.ModelOfRequest); refused {
			return answer
		}
	}
	return nil
}

// opensVoice reports whether the sessions of config hear through a transcriber and speak
// through a tts.
func opensVoice(config store.AgentConfig) bool {
	return config.Models.STS == "" && config.Mode != store.AgentModeText
}

// llmFallbacksComplaint refuses a fallback this deployment could never route. llm alone is
// left to the session, which refuses it on the first turn; a fallback that cannot route is
// only skipped, so a typo would show once the model it backs had already failed. A list the
// save leaves as it was is not asked about again, as voiceModelComplaint leaves an stt or a tts.
func (s *Server) llmFallbacksComplaint(config store.AgentConfig, was []string) (string, bool) {
	if slices.Equal(config.Models.LLMFallbacks, was) {
		return "", true
	}
	if message, ok := s.chainComplaint(routing.LLM, config.Models.LLMFallbacks); !ok {
		return "llm_fallbacks: " + message, false
	}
	return "", true
}

// derefFallbacks is llm_fallbacks as stored: nil when there are none.
func derefFallbacks(sent *[]string) []string {
	if sent == nil || len(*sent) == 0 {
		return nil
	}
	return *sent
}

// configComplaint reports what is wrong with an agent config as a caller wrote it, if anything.
// What the stored config itself refuses, keyterms and the sandbox among it, is
// store.AgentConfig.Validate's.
func configComplaint(ctx context.Context, request AgentConfigRequest) (string, bool) {
	if strings.TrimSpace(request.Name) == "" {
		return "name must not be empty", false
	}
	if _, ok := resolveAgentMode(request.Mode); !ok {
		return fmt.Sprintf("mode must be %q or %q", store.AgentModeVoice, store.AgentModeText), false
	}
	if complaint, ok := agentRegionComplaint(request.Region); !ok {
		return complaint, false
	}
	if _, ok := resolveHarness(request.Harness); !ok {
		return fmt.Sprintf("the harness %q does not exist", quote.Value(string(*request.Harness))), false
	}
	if complaint, ok := guardrailComplaint(ctx, request.Guardrail); !ok {
		return complaint, false
	}
	if complaint, ok := visibleToolsComplaint(request.VisibleTools); !ok {
		return complaint, false
	}
	if complaint, ok := connectorBindingsComplaint(request.Connectors); !ok {
		return complaint, false
	}
	if complaint, ok := chatChannelsComplaint(request.ChatChannels); !ok {
		return complaint, false
	}
	if complaint, ok := identityComplaint(request.Identity); !ok {
		return complaint, false
	}
	return dispatchComplaint(request.Dispatch)
}

// identityComplaint reports an agent identity naming an id Stream keeps for itself, refused as a
// session's agent_id and user_id are (refuseReservedUserID), or a user no session can open its
// conversation as (conversation.ValidAuthor): stored, it would have every session naming the
// config refused, while its owner was told it was saved.
func identityComplaint(identity *AgentIdentity) (string, bool) {
	if identity == nil {
		return "", true
	}
	for _, named := range [][2]string{{"identity.agent_id", identity.AgentId}, {"identity.user_id", identity.UserId}} {
		if failure, refused := refuseReservedUserID(named[0], named[1]); refused {
			return failure.Message, false
		}
	}
	if identity.UserId != "" && !conversation.ValidAuthor(identity.UserId) {
		return "identity.user_id must have only letters, digits, _, . and -, and 128 characters or fewer", false
	}
	if err := validation.RequestID("identity.agent_id", identity.AgentId); err != nil {
		return err.Field + " " + err.Message, false
	}
	return "", true
}

// ImportRule is what an import holds the agent configs it writes to (store.SetConfigRule), as a
// config write holds them: a config's identity (identityComplaint), then the sensitive-connector
// rule.
func ImportRule() store.ConfigRule {
	return store.ConfigRule{Config: importedConfigComplaint, Graph: sensitive.GraphComplaint}
}

// importedConfigComplaint is identityComplaint over an imported config's identity, then
// sensitive.ConfigComplaint.
func importedConfigComplaint(ctx context.Context, definitions store.OpenedDefinitions, customerID string,
	config store.AgentConfig) (string, bool, error) {
	identity := config.Identity
	if complaint, ok := identityComplaint(&AgentIdentity{AgentId: identity.AgentID, UserId: identity.UserID, UserName: identity.UserName}); !ok {
		return complaint, false, nil
	}
	return sensitive.ConfigComplaint(ctx, definitions, customerID, config)
}

// toStoreIdentity is an agent identity as stored.
func toStoreIdentity(identity *AgentIdentity) store.AgentIdentity {
	if identity == nil {
		return store.AgentIdentity{}
	}
	return store.AgentIdentity{AgentID: identity.AgentId, UserID: identity.UserId, UserName: identity.UserName}
}

// aliasSeparator joins an alias to its tool's name in the name the model is offered,
// <alias>__<tool>, which is split back at the first one: Prefix and Split in
// internal/mcp/mcp.go:413-422 on codex/connector-support at cf62af0d, handed the alias by
// internal/session/connector_tools.go:167 there. An alias holding one would be split in the wrong place.
const aliasSeparator = "__"

// connectorBindingsComplaint reports what is wrong with a config's connector bindings as
// written that their schema cannot say, naming the binding. The alias pattern, the caps, the
// connection type, the timeout and the digest are tags on AgentConnectorBinding, which Huma
// checks first. Whether what they name exists is unboundConnectors', which asks the store.
// It is the prototype's connectorBindingsComplaint (internal/api/connectors.go:1147-1192 at
// cf62af0d).
func connectorBindingsComplaint(bindings *[]AgentConnectorBinding) (string, bool) {
	if bindings == nil {
		return "", true
	}
	aliases := make(map[string]bool, len(*bindings))
	// templateLines are the bindings that list templates, by the connection they bind. The bridge
	// reads the templates of a line from one binding, so a second list for the same connection
	// would never be offered.
	templateLines := map[string]string{}
	for _, binding := range *bindings {
		alias := binding.Name
		if strings.Contains(alias, aliasSeparator) {
			return fmt.Sprintf("the name of the connector binding %q must not contain %q", quote.Value(alias), aliasSeparator), false
		}
		if aliases[alias] {
			return fmt.Sprintf("two connector bindings have the name %q", quote.Value(alias)), false
		}
		aliases[alias] = true
		if strings.TrimSpace(binding.ConnectorId) == "" {
			return fmt.Sprintf("the connector binding %q has no connector_id", quote.Value(alias)), false
		}
		switch binding.Connection.Type {
		case AgentConnectorSelectionTypeFixed:
			if strings.TrimSpace(value(binding.Connection.ConnectionId)) == "" {
				return fmt.Sprintf("the fixed connector binding %q has no connection.connection_id", quote.Value(alias)), false
			}
		case AgentConnectorSelectionTypeSession:
			if binding.Connection.ConnectionId != nil {
				return fmt.Sprintf("the session connector binding %q must not have connection.connection_id", quote.Value(alias)), false
			}
		}
		if binding.Events != nil && len(*binding.Events) > 0 && binding.Connection.Type != AgentConnectorSelectionTypeFixed {
			return fmt.Sprintf("the connector binding %q is not fixed and must not have events", quote.Value(alias)), false
		}
		events := map[string]bool{}
		for _, event := range value(binding.Events) {
			if strings.TrimSpace(event.Event) == "" {
				return fmt.Sprintf("the connector binding %q has an event with no name", quote.Value(alias)), false
			}
			key := mcpevents.Key(strings.TrimSpace(event.Event), value(event.Arguments))
			if events[key] {
				return fmt.Sprintf("the connector binding %q has the event %q with the same arguments more than once",
					quote.Value(alias), quote.Value(event.Event)), false
			}
			events[key] = true
		}
		tools := make(map[string]bool, len(binding.Tools))
		for _, tool := range binding.Tools {
			if strings.TrimSpace(tool.Name) == "" {
				return fmt.Sprintf("the connector binding %q has a tool with no name", quote.Value(alias)), false
			}
			if tools[tool.Name] {
				return fmt.Sprintf("the connector binding %q has the tool %q more than once", quote.Value(alias), quote.Value(tool.Name)), false
			}
			// A pattern binding lists no tools, so it never reaches this line: its digests are
			// pinned per connection on first use, a fixed connection included (tool_patterns).
			// A fixed binding that grants tools by name still needs each digest.
			if tool.SchemaDigest == "" && binding.Connection.Type != AgentConnectorSelectionTypeSession {
				return fmt.Sprintf("the fixed connector binding %q has the tool %q with no schema_digest: "+
					"use the schema_digest from GET /v1/agents/connections/{id}/tools", quote.Value(alias), quote.Value(tool.Name)), false
			}
			tools[tool.Name] = true
		}
		if binding.ToolPatterns != nil && len(binding.Tools) > 0 {
			return fmt.Sprintf("the connector binding %q has tool_patterns and tools: set only one of them", quote.Value(alias)), false
		}
		if binding.ToolPatterns != nil {
			if err := core.CheckToolPatterns(*binding.ToolPatterns); err != nil {
				return fmt.Sprintf("the connector binding %q has an incorrect tool name or pattern in tool_patterns", quote.Value(alias)), false
			}
		}
		if complaint, ok := approvalComplaint(binding); !ok {
			return complaint, false
		}
		if len(binding.Templates) > 0 && binding.ConnectorId != store.WhatsAppConnector {
			return fmt.Sprintf("connector binding %q is not a %s binding: remove templates from it",
				alias, store.WhatsAppConnector), false
		}
		// The agent sends a template through the line's own connection, and a session binding
		// names none until a session opens, so its templates would never be offered.
		if len(binding.Templates) > 0 && binding.Connection.Type != AgentConnectorSelectionTypeFixed {
			return fmt.Sprintf("connector binding %q lists templates and is chosen per session: bind it to the "+
				"WhatsApp line's connection with connection.type fixed", alias), false
		}
		templates := make(map[WhatsAppTemplate]bool, len(binding.Templates))
		for _, template := range binding.Templates {
			if templates[template] {
				return fmt.Sprintf("connector binding %q lists template %q in language %q twice", alias, template.Name, template.Language), false
			}
			templates[template] = true
		}
		if len(binding.Templates) > 0 {
			connection := value(binding.Connection.ConnectionId)
			if other, found := templateLines[connection]; found {
				return fmt.Sprintf("connector bindings %q and %q list templates for the same connection: list all "+
					"of its templates on one binding", other, alias), false
			}
			templateLines[connection] = alias
		}
	}
	return "", true
}

// approvalComplaint reports a binding's require_approval that would hold nothing, or not hold
// what it names: an entry path.Match cannot read, one that matches no tool the binding grants,
// such as a typo that would leave a write ungated, or approval beside sandbox, whose code
// calls the connector's API without the dispatcher.
func approvalComplaint(binding AgentConnectorBinding) (string, bool) {
	if len(binding.RequireApproval) == 0 {
		return "", true
	}
	if binding.Sandbox {
		return fmt.Sprintf("the connector binding %q has require_approval and sandbox: set only one of them",
			quote.Value(binding.Name)), false
	}
	if err := core.CheckToolPatterns(binding.RequireApproval); err != nil {
		return fmt.Sprintf("the connector binding %q has an incorrect tool name or pattern in require_approval",
			quote.Value(binding.Name)), false
	}
	for _, entry := range binding.RequireApproval {
		if !approvalMatches(binding, entry) {
			return fmt.Sprintf("the require_approval entry %q of the connector binding %q matches no tool of the binding",
				quote.Value(entry), quote.Value(binding.Name)), false
		}
	}
	return "", true
}

// approvalMatches reports whether a require_approval entry matches a tool the binding grants by
// name, or for tool_patterns, a pattern: one the entry matches as written, such as linear_* for
// linear_create_*, or one that grants the entry, such as linear_* for linear_create_issue.
func approvalMatches(binding AgentConnectorBinding, entry string) bool {
	if binding.ToolPatterns != nil {
		return slices.ContainsFunc(*binding.ToolPatterns, func(pattern string) bool {
			covers, _ := path.Match(entry, pattern)
			granted, _ := path.Match(pattern, entry)
			return covers || granted
		})
	}
	return slices.ContainsFunc(binding.Tools, func(tool ConnectorToolGrant) bool {
		matched, _ := path.Match(entry, tool.Name)
		return matched
	})
}

// notAConnector is what to do about a binding that names no connector. A function an SDK or a
// worker hosts is often put under connectors by mistake: when a tool group names it, the
// answer says it is a tool, and otherwise where such a function goes.
func notAConnector(name string, groups *[]ToolGroup) string {
	if groups != nil {
		for _, group := range *groups {
			if slices.Contains(group.Tools, name) {
				return fmt.Sprintf("grant %q in the tool group %q under tools", name, group.Name)
			}
		}
	}
	return "grant a function of an SDK or a worker in a tool group under tools"
}

// unboundConnectors returns the first binding the app cannot use, with the reason: a connector it cannot see, or a fixed
// connection that is not its live one. It returns an error for a store failure, and for the refusals of noWABA,
// subsetCutGrant and, unless stored holds the binding, bindingOwnerRefusal.
func (s *Server) unboundConnectors(ctx context.Context, customerID string, bindings *[]AgentConnectorBinding,
	groups *[]ToolGroup, stored []store.ConnectorBinding, cache definitionCache) (string, bool, error) {
	if bindings == nil {
		return "", true, nil
	}
	for index, binding := range *bindings {
		definition, err := cache.read(ctx, s.store.ConnectorDefinitions, customerID, binding.ConnectorId)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			return fmt.Sprintf("the connector %q of the connector binding %q does not exist: %s",
				binding.ConnectorId, binding.Name, notAConnector(binding.ConnectorId, groups)), false, nil
		}
		if err != nil {
			return "", false, err
		}
		if message, ok := leftOutGrant(binding, definition.Manifest); !ok {
			return message, false, nil
		}
		if len(binding.Tools) > 0 {
			subset, err := s.store.ConnectorScopeSubsets.Asked(ctx, customerID, binding.ConnectorId, definition.Manifest.Scopes)
			if err != nil {
				return "", false, err
			}
			if refusal, ok := subsetCutGrant(index, binding, definition.Manifest, subset); !ok {
				return "", false, refusal
			}
		}
		if refusal, ok := bindingOwnerRefusal(index, binding, definition.Manifest); !ok && !holdsBinding(stored, binding) {
			return "", false, refusal
		}
		if binding.Connection.Type != AgentConnectorSelectionTypeFixed {
			continue
		}
		id := value(binding.Connection.ConnectionId)
		connection, err := s.store.ConnectorConnections.Get(ctx, customerID, id)
		if errors.Is(err, store.ErrNoConnectorConnection) {
			return fmt.Sprintf("the connection %q of the connector binding %q does not exist",
				quote.Value(id), quote.Value(binding.Name)), false, nil
		}
		if err != nil {
			return "", false, err
		}
		if connection.OwnerType != store.OwnerApp {
			return fmt.Sprintf("the connection %q of the fixed connector binding %q belongs to a user: "+
				"set connection.type to session", quote.Value(id), quote.Value(binding.Name)), false, nil
		}
		// The grants and digests describe the connector the binding names, so a connection to
		// another one would call them with the wrong provider's credentials.
		if connection.ConnectorID != binding.ConnectorId {
			return fmt.Sprintf("the connection %q of the connector binding %q is for the connector %q: use a connection for %q",
				quote.Value(id), quote.Value(binding.Name), connection.ConnectorID, quote.Value(binding.ConnectorId)), false, nil
		}
		// The bridge reads a template from the WhatsApp Business Account the connection names, so
		// with no waba_id the agent could never send one.
		if len(binding.Templates) > 0 && connection.Inputs[channelbridge.WABAInput] == "" {
			return "", false, noWABA(binding.Name, id)
		}
	}
	return "", true, nil
}

// copiedBindings returns the bindings of the config that a test copy's draft_of tag names, so the
// copy keeps the bindings its config already has. It returns nil when the tag names no config of the app.
func (s *Server) copiedBindings(ctx context.Context, customerID string, tags *map[string]string) ([]store.ConnectorBinding, error) {
	source := value(tags)[store.DraftOfTag]
	if source == "" {
		return nil, nil
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, source)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return config.Connectors, nil
}

// bindingOwnerRefusal refuses a binding whose connection.type needs an owner the connector does not
// take. A channel answers on one account of the app, and a user-only token is one person's.
func bindingOwnerRefusal(index int, binding AgentConnectorBinding, manifest core.Manifest) (APIError, bool) {
	message, ok := manifest.OwnerComplaint(binding.ConnectorId, binding.Name, string(binding.Connection.Type))
	if ok {
		return APIError{}, true
	}
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: message}.
		WithExceptionFields(map[string]string{
			fmt.Sprintf("connectors.%d.connection.type", index): ownerField(manifest),
		}), false
}

// userBindings are the bindings whose connection is the session user's own.
func userBindings(bindings []store.ConnectorBinding) []store.ConnectorBinding {
	return slices.DeleteFunc(slices.Clone(bindings), func(binding store.ConnectorBinding) bool {
		return binding.Connection.Type == string(AgentConnectorSelectionTypeFixed)
	})
}

// definitionCache holds the latest connector definitions one request has read, by connector ID.
// It reads a definition the first time a check asks for it.
type definitionCache map[string]store.ConnectorDefinition

// read returns the latest definition of the connector with ID id. It asks definitions only for a
// connector it has not read yet, so two checks of one request make one read.
func (l definitionCache) read(ctx context.Context, definitions store.Definitions, customerID, id string) (store.ConnectorDefinition, error) {
	if definition, found := l[id]; found {
		return definition, nil
	}
	definition, err := definitions.Latest(ctx, customerID, id)
	if err != nil {
		return store.ConnectorDefinition{}, err
	}
	l[id] = definition
	return definition, nil
}

// holdsBinding is whether stored already has binding, under the same name and connector and with
// the same connection.
func holdsBinding(stored []store.ConnectorBinding, binding AgentConnectorBinding) bool {
	connection := store.ConnectionBinding{Type: string(binding.Connection.Type), ConnectionID: value(binding.Connection.ConnectionId)}
	return slices.ContainsFunc(stored, func(held store.ConnectorBinding) bool {
		return held.Name == binding.Name && held.ConnectorID == binding.ConnectorId && held.Connection == connection
	})
}

// bindingWarnings returns a warning for each binding that no session can use: its owner is one the
// connector does not take, or its users have no OAuth client of the app to sign in with.
func (s *Server) bindingWarnings(ctx context.Context, customerID string, bindings []store.ConnectorBinding,
	cache definitionCache) ([]string, error) {
	var warnings []string
	for _, binding := range bindings {
		definition, err := cache.read(ctx, s.store.ConnectorDefinitions, customerID, binding.ConnectorID)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if message, ok := definition.Manifest.OwnerComplaint(binding.ConnectorID, binding.Name, binding.Connection.Type); !ok {
			warnings = append(warnings, message)
			continue
		}
		if binding.Connection.Type == string(AgentConnectorSelectionTypeFixed) || !usesOwnClient(definition.Manifest) {
			continue
		}
		if _, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, binding.ConnectorID); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNoConnectorOAuthClient) {
			return nil, err
		}
		warnings = append(warnings, fmt.Sprintf("the connector binding %q is a user connection to %q, whose users "+
			"sign in with the app's own OAuth client, and the app has none: set it with PUT /v1/agents/connectors/%s/oauth-client",
			quote.Value(binding.Name), quote.Value(definition.Name), definition.ID))
	}
	return warnings, nil
}

// usesOwnClient is whether each user must sign in with the app's own OAuth client. That holds
// when the consent is oauth2_code and every registration is customer or managed. A registration
// of operator also counts when the provider app's secret signs the channel, since the operator's
// client then goes only to the app that holds its record (ConnectorClients). With dcr or cimd
// listed, a user may sign in without a client.
func usesOwnClient(manifest core.Manifest) bool {
	registrations := manifest.Client.Registration
	return slices.Contains(manifest.Schemes, oauth2code.Name) && slices.Contains(registrations, core.ClientCustomer) &&
		!slices.ContainsFunc(registrations, func(method core.ClientRegistrationMethod) bool {
			return method != core.ClientCustomer && method != core.ClientManaged &&
				(method != core.ClientOperator || !signedByProviderApp(manifest.Channel))
		})
}

// noWABA refuses templates on a binding whose connection has no waba_id. The binding is an
// incorrect field of the request, so the code is validation_failed, like the other refusals of
// templates.
func noWABA(binding, connection string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: fmt.Sprintf(
		"connection %q of connector binding %q has no waba_id: bind a WhatsApp connection that has one",
		connection, binding)}
}

// leftOutGrant reports a tool the binding grants by name that the connector leaves out, as it
// needs a scope the connector never asks for: no session would be offered it. A pattern
// matches only what the connector lists, so tool_patterns never reach one.
func leftOutGrant(binding AgentConnectorBinding, manifest core.Manifest) (string, bool) {
	source := core.MCPSource(manifest.ToolSources)
	if source == nil {
		return "", true
	}
	for _, tool := range binding.Tools {
		if unasked := source.UnaskedScopes(manifest.Scopes, tool.Name); len(unasked) > 0 {
			return fmt.Sprintf("the connector %q does not request the scopes %q that the tool %q of the connector binding %q needs",
				quote.Value(binding.ConnectorId), strings.Join(unasked, ", "), quote.Value(tool.Name), quote.Value(binding.Name)), false
		}
	}
	return "", true
}

// subsetCutGrant refuses a binding that grants tools by name when they need a scope that the app's subset
// for the connector leaves out, since a session would not offer them.
func subsetCutGrant(index int, binding AgentConnectorBinding, manifest core.Manifest, subset []string) (APIError, bool) {
	source := core.MCPSource(manifest.ToolSources)
	if source == nil {
		return APIError{}, true
	}
	asked := manifest.Scopes.Asked(subset)
	var tools, scopes []string
	for _, tool := range binding.Tools {
		if outside := source.UnaskedScopes(asked, tool.Name); len(outside) > 0 {
			tools = append(tools, tool.Name)
			scopes = append(scopes, outside...)
		}
	}
	if len(tools) == 0 {
		return APIError{}, true
	}
	slices.Sort(scopes)
	message := fmt.Sprintf("the connector binding %q grants tools that need scopes the app does not ask for at the connector %q: "+
		"remove %s from tools, or add %s with %s", quote.Value(binding.Name), quote.Value(binding.ConnectorId),
		quotedList(tools), quotedList(slices.Compact(scopes)), scopesOperation(binding.ConnectorId))
	return invalidRequest(message).WithExceptionFields(map[string]string{toolsField(index): message}), false
}

// toolsField is the exception_fields key of the tools of the binding at index.
func toolsField(index int) string {
	return fmt.Sprintf("connectors.%d.tools", index)
}

// sandboxBindingsComplaint refuses a binding with sandbox set that the config cannot honour:
// the config runs no sandbox, the connector's latest manifest has no sandbox block, or another
// sandbox binding's connector names the same env var, which one sandbox holds once. It reads
// the config as it is about to be stored, so a binding kept from before is checked against a
// sandbox the save takes away. A config with no sandbox binding asks the store nothing.
func (s *Server) sandboxBindingsComplaint(ctx context.Context, customerID string, config store.AgentConfig) (string, bool, error) {
	envs := map[string]string{}
	for _, binding := range config.Connectors {
		if !binding.Sandbox {
			continue
		}
		if config.Sandbox.Provider == "" {
			return fmt.Sprintf("the agent config has no sandbox for the connector binding %q: set sandbox, for example to %q",
				quote.Value(binding.Name), Daytona), false, nil
		}
		definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, binding.ConnectorID)
		// unboundConnectors has already refused a sent binding to a connector the app cannot see,
		// so this binding is one the save keeps. The check skips it, as the other checks of a kept
		// binding do, and a session leaves it out.
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		rule := definition.Manifest.Sandbox
		if rule == nil {
			return fmt.Sprintf("the connector %q of the connector binding %q has no sandbox access",
				quote.Value(binding.ConnectorID), quote.Value(binding.Name)), false, nil
		}
		if other, taken := envs[rule.Env]; taken {
			return fmt.Sprintf("the connector bindings %q and %q both give the sandbox the variable %q: "+
				"set sandbox on only one of them", quote.Value(other), quote.Value(binding.Name), rule.Env), false, nil
		}
		envs[rule.Env] = binding.Name
	}
	return "", true, nil
}

// sandboxLimitsComplaint refuses a config whose sandbox is bigger or more open than the
// organization's sandbox limits allow, so the customer hears it while writing the config rather
// than finding the session without its sandbox. was is the sandbox the config had before this
// save, nil for a new config: a sandbox the save leaves as it was is not refused, so a config
// stored before its organization's limits tightened stays editable, and its sessions still run
// without the sandbox. Limits that cannot be read now refuse nothing here. The refusal is a
// tier_limit_reached naming the limit.
func (s *Server) sandboxLimitsComplaint(ctx context.Context, customerID string, config store.AgentConfig, was *savedSandbox) (APIError, bool) {
	if config.Sandbox.Provider == "" || s.policies == nil {
		return APIError{}, false
	}
	now := sandboxOfConfig(config)
	if was != nil && reflect.DeepEqual(*was, *now) {
		return APIError{}, false
	}
	err := s.policies.SandboxAllowed(ctx, routing.Owner{CustomerID: customerID}, now.ask)
	if err == nil || policy.Transient(err) {
		return APIError{}, false
	}
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeTierLimitReached, Message: err.Error(), Limit: policy.SandboxLimit(err)}, true
}

// savedSandbox is the sandbox a config's sessions ask for, copied from the config.
type savedSandbox struct {
	provider string
	ask      policy.SandboxAsk
}

func sandboxOfConfig(config store.AgentConfig) *savedSandbox {
	copied := func(list []string) []string {
		if len(list) == 0 {
			return nil
		}
		return slices.Clone(list)
	}
	options := config.Sandbox.Options
	options.Setup, options.AllowedDomains = copied(options.Setup), copied(options.AllowedDomains)
	options.NetworkAllowList = copied(options.NetworkAllowList)
	return &savedSandbox{provider: config.Sandbox.Provider, ask: policy.SandboxAsk{Config: options,
		Granted: slices.ContainsFunc(config.Connectors, func(binding store.ConnectorBinding) bool { return binding.Sandbox })}}
}

// sensitiveBindingsComplaint is sensitive.ConfigComplaint over the server's store.
func (s *Server) sensitiveBindingsComplaint(ctx context.Context, customerID string, config store.AgentConfig) (string, bool, error) {
	return sensitive.ConfigComplaint(ctx, s.store.OpenedDefinitions(), customerID, config)
}

// storedBindings turns the bindings a caller sent into what a config stores, as written.
func storedBindings(bindings []AgentConnectorBinding) []store.ConnectorBinding {
	stored := make([]store.ConnectorBinding, 0, len(bindings))
	for _, binding := range bindings {
		tools := make([]store.ToolGrant, 0, len(binding.Tools))
		for _, tool := range binding.Tools {
			tools = append(tools, store.ToolGrant{Name: tool.Name, SchemaDigest: tool.SchemaDigest})
		}
		stored = append(stored, store.ConnectorBinding{
			Name:        binding.Name,
			ConnectorID: binding.ConnectorId,
			Connection: store.ConnectionBinding{
				Type:         string(binding.Connection.Type),
				ConnectionID: value(binding.Connection.ConnectionId),
			},
			Tools:           tools,
			ToolPatterns:    copyPatterns(binding.ToolPatterns),
			Required:        value(binding.Required),
			TimeoutMs:       value(binding.TimeoutMs),
			Events:          toStoreBindingEvents(binding.Events),
			Policy:          toStoreBindingPolicy(binding.Policy),
			Sandbox:         binding.Sandbox,
			RequireApproval: binding.RequireApproval,
			Loading:         string(value(binding.Loading)),
			OutputRetention: options.Retention(value(binding.OutputRetention)),
			Templates:       storedTemplates(binding.Templates),
		})
	}
	return stored
}

// storedTemplates copies the templates a caller listed on a binding into the stored type. It returns
// nil when there are none, so a binding without templates is stored as before.
func storedTemplates(templates []WhatsAppTemplate) []store.WhatsAppTemplate {
	var stored []store.WhatsAppTemplate
	for _, template := range templates {
		stored = append(stored, store.WhatsAppTemplate{Name: template.Name, Language: template.Language})
	}
	return stored
}

// toStoreBindingPolicy reads the policy a caller wrote on a binding, or nil for none, so a binding
// without one is stored as it was before policies existed.
func toStoreBindingPolicy(policy *ConnectorBindingPolicy) *store.BindingPolicy {
	if policy == nil {
		return nil
	}
	return &store.BindingPolicy{
		PreSpeech:   value(policy.PreSpeech),
		OnInterrupt: string(value(policy.OnInterrupt)),
		Cancellable: policy.Cancellable,
	}
}

// copyPatterns is patterns, copied, or nil when none were set, so a binding without
// tool_patterns is read back without the field.
func copyPatterns(patterns *[]string) *[]string {
	if patterns == nil {
		return nil
	}
	copied := append([]string(nil), (*patterns)...)
	return &copied
}

// toStoreBindingEvents reads the events a caller declared on a binding, or nothing for none, so a
// binding without events is stored as it was before they existed.
func toStoreBindingEvents(events *[]ConnectorBindingEvent) []store.BindingEvent {
	var read []store.BindingEvent
	for _, event := range value(events) {
		read = append(read, store.BindingEvent{
			Event:        strings.TrimSpace(event.Event),
			Arguments:    value(event.Arguments),
			Instructions: strings.TrimSpace(value(event.Instructions)),
		})
	}
	return read
}

// toAgentConnectorBindings renders a config's bindings for the wire.
func toAgentConnectorBindings(bindings []store.ConnectorBinding) []AgentConnectorBinding {
	rendered := make([]AgentConnectorBinding, 0, len(bindings))
	for _, binding := range bindings {
		tools := make([]ConnectorToolGrant, 0, len(binding.Tools))
		for _, tool := range binding.Tools {
			tools = append(tools, ConnectorToolGrant{Name: tool.Name, SchemaDigest: tool.SchemaDigest})
		}
		required := binding.Required
		one := AgentConnectorBinding{
			Name:        binding.Name,
			ConnectorId: binding.ConnectorID,
			Connection: AgentConnectorSelection{
				Type:         AgentConnectorSelectionType(binding.Connection.Type),
				ConnectionId: optional(binding.Connection.ConnectionID),
			},
			Tools:           tools,
			ToolPatterns:    copyPatterns(binding.ToolPatterns),
			Required:        &required,
			Sandbox:         binding.Sandbox,
			RequireApproval: binding.RequireApproval,
			OutputRetention: optional(string(binding.OutputRetention)),
		}
		for _, template := range binding.Templates {
			one.Templates = append(one.Templates, WhatsAppTemplate{Name: template.Name, Language: template.Language})
		}
		if binding.Loading != "" {
			loading := ToolLoading(binding.Loading)
			one.Loading = &loading
		}
		if binding.TimeoutMs > 0 {
			timeout := binding.TimeoutMs
			one.TimeoutMs = &timeout
		}
		if len(binding.Events) > 0 {
			events := make([]ConnectorBindingEvent, 0, len(binding.Events))
			for _, event := range binding.Events {
				declared := ConnectorBindingEvent{Event: event.Event}
				if len(event.Arguments) > 0 {
					declared.Arguments = &event.Arguments
				}
				if event.Instructions != "" {
					declared.Instructions = &event.Instructions
				}
				events = append(events, declared)
			}
			one.Events = &events
		}
		if policy := binding.Policy; policy != nil {
			one.Policy = &ConnectorBindingPolicy{PreSpeech: optional(policy.PreSpeech), Cancellable: policy.Cancellable}
			if policy.OnInterrupt != "" {
				onInterrupt := ConnectorOnInterrupt(policy.OnInterrupt)
				one.Policy.OnInterrupt = &onInterrupt
			}
		}
		rendered = append(rendered, one)
	}
	return rendered
}

// textSubagentComplaint refuses a subagent on a text agent, which runs everything on its
// llm, and drops the one a voice agent kept when it became a text one. It reads the config
// as it will be stored, since a patch or a sync can change the mode without naming a
// subagent.
func textSubagentComplaint(config *store.AgentConfig, asked *string) (string, bool) {
	if config.Mode != store.AgentModeText {
		return "", true
	}
	if value(asked) != "" {
		return fmt.Sprintf("subagent must be empty when mode is %q: give a text agent its subagents in agents", store.AgentModeText), false
	}
	config.Models.Subagent = ""
	return "", true
}

// dispatchComplaint reports a dispatch setting that is neither enabled nor disabled.
func dispatchComplaint(asked *AgentDispatch) (string, bool) {
	if asked == nil {
		return "", true
	}
	if asked.IncomingCall != nil && !asked.IncomingCall.Valid() {
		return fmt.Sprintf("dispatch.incoming_call must be %q or %q", Enabled, Disabled), false
	}
	if asked.Text != nil && !asked.Text.Valid() {
		return fmt.Sprintf("dispatch.text must be %q or %q", Enabled, Disabled), false
	}
	return "", true
}

// applyDispatch writes what a caller said about dispatch onto a config. A setting left out
// keeps what is stored.
func applyDispatch(config *store.AgentConfig, asked *AgentDispatch) {
	if asked == nil {
		return
	}
	if asked.IncomingCall != nil {
		config.Dispatch.IncomingCall = *asked.IncomingCall == Enabled
	}
	if asked.Text != nil {
		config.Dispatch.Text = *asked.Text == Enabled
	}
}

// toAgentDispatch renders what a config leaves to dispatch workers, spelling out both settings.
func toAgentDispatch(config store.AgentConfig) *AgentDispatch {
	setting := func(enabled bool) *DispatchSetting {
		rendered := Disabled
		if enabled {
			rendered = Enabled
		}
		return &rendered
	}
	return &AgentDispatch{
		IncomingCall: setting(config.Dispatch.IncomingCall),
		Text:         setting(config.Dispatch.Text),
	}
}

// visibleToolsComplaint reports what is wrong with the tools a config shows end users, if
// anything. A pattern that cannot match is refused here rather than found showing nothing.
func visibleToolsComplaint(patterns *[]string) (string, bool) {
	if patterns == nil {
		return "", true
	}
	if len(*patterns) > 64 {
		return "visible_tools must have 64 items or fewer", false
	}
	for _, pattern := range *patterns {
		if !conversation.ValidVisibleTool(pattern) {
			return fmt.Sprintf("visible_tools has the incorrect tool name or pattern %q", quote.Value(pattern)), false
		}
	}
	return "", true
}

// guardrailComplaint reports what is wrong with a guardrail policy, if anything.
//
// It is read here, as it is written, rather than when a call starts: a policy that will
// not parse is a config that screens nothing, and finding that out at the first turn means
// finding it out from an agent that answered a question it was meant to refuse.
//
// A session posts a webhook only to a public address (egress.NewClient), so one on a private
// network, loopback or link-local address is refused here rather than saved to fail every
// check. The path and query are the endpoint's own and are not checked.
func guardrailComplaint(ctx context.Context, policy *string) (string, bool) {
	if policy == nil || strings.TrimSpace(*policy) == "" {
		return "", true
	}
	parsed, err := guardrail.Parse(*policy)
	if err != nil {
		return err.Error(), false
	}
	if parsed.Kind != guardrail.KindWebhook {
		return "", true
	}
	endpoint, err := url.Parse(parsed.URL)
	if err == nil {
		err = egress.ValidatePublicHTTPSURL(ctx, (&url.URL{Scheme: endpoint.Scheme, User: endpoint.User, Host: endpoint.Host}).String())
	}
	if err != nil {
		// One answer for every refusal, as for MCP servers and connectors: a name that does not
		// resolve is not told apart from one that resolves to a private address.
		return "the url of the guardrail must be a public https URL", false
	}
	return "", true
}

// resolveAgentMode reads the mode a caller sent, which is optional and defaults to voice. An
// unknown one is refused rather than defaulted, since a text agent asked for as "txt"
// would otherwise quietly join a call.
func resolveAgentMode(mode *AgentMode) (string, bool) {
	if mode == nil || *mode == "" {
		return store.AgentModeVoice, true
	}
	switch string(*mode) {
	case store.AgentModeVoice, store.AgentModeText:
		return string(*mode), true
	}
	return "", false
}

// toSandboxConfig reads how a caller asked for the sandbox to be built.
func toSandboxConfig(options *SandboxOptions) sandbox.Config {
	if options == nil {
		return sandbox.Config{}
	}
	return sandbox.Config{
		Image:            strings.TrimSpace(value(options.Image)),
		Setup:            value(options.Setup),
		TimeoutMs:        value(options.TimeoutMs),
		CPU:              value(options.Cpu),
		MemoryGB:         value(options.MemoryGb),
		DiskGB:           value(options.DiskGb),
		Network:          value(options.Network),
		AllowedDomains:   value(options.AllowedDomains),
		NetworkAllowList: value(options.NetworkAllowList),
	}
}

// toSandboxOptions renders how a config's sandbox is built, or nothing when it is the
// provider's own.
func toSandboxOptions(config sandbox.Config) *SandboxOptions {
	if config.Image == "" && len(config.Setup) == 0 && config.TimeoutMs == 0 &&
		config.CPU == 0 && config.MemoryGB == 0 && config.DiskGB == 0 && config.Isolated() {
		return nil
	}
	setup := append([]string{}, config.Setup...)
	domains := append([]string{}, config.AllowedDomains...)
	cidrs := append([]string{}, config.NetworkAllowList...)
	return &SandboxOptions{
		Image:            optional(config.Image),
		Setup:            &setup,
		TimeoutMs:        &config.TimeoutMs,
		Cpu:              &config.CPU,
		MemoryGb:         &config.MemoryGB,
		DiskGb:           &config.DiskGB,
		Network:          &config.Network,
		AllowedDomains:   &domains,
		NetworkAllowList: &cidrs,
	}
}

// resolveSandbox reads the sandbox a caller sent, which is optional. An unknown one is kept for
// AgentConfig.Validate to refuse rather than dropped, since a config that quietly runs no code
// is hard to tell from one whose subagent simply chose not to.
func resolveSandbox(box *Sandbox) string {
	if box == nil {
		return ""
	}
	return string(*box)
}

// resolveHarness reads the harness a caller sent, which is optional and defaults to the default
// one. An unknown one is refused rather than defaulted, since an agent asked to run one that
// does not exist would otherwise quietly run another.
func resolveHarness(named *Harness) (string, bool) {
	if named == nil || *named == "" {
		return harness.Default, true
	}
	if !named.Valid() {
		return "", false
	}
	return string(*named), true
}

// derefKeyterms reads the terms a caller sent, which are optional and may be blank.
func derefKeyterms(list *[]string) []string {
	if list == nil {
		return nil
	}
	return stt.CleanKeyterms(*list)
}

// Resolve refuses a skill that is missing what the model reads it by. A skill without a
// description is one the fast model would never know when to reach for. Its agent config
// is named where the skill is created or changed, since a config's sync names it by the
// request itself.
func (r *SkillRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	found := problems(
		blankProblem(prefix, "name", r.Name, "must not be empty"),
		blankProblem(prefix, "description", r.Description, "must not be empty"),
		blankProblem(prefix, "instructions", r.Instructions, "must not be empty"),
	)
	files := value(r.Files)
	if len(files) > maxSkillFiles {
		return append(found, invalid(prefix, "files", fmt.Sprintf("must have %d files or fewer", maxSkillFiles), nil))
	}
	size := 0
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !harness.ValidSkillFile(name) {
			found = append(found, invalid(prefix, "files", fmt.Sprintf("the path %.64q is not in the folder of the skill", name), nil))
		}
		size += len(files[name])
	}
	if size > maxSkillBytes {
		found = append(found, invalid(prefix, "files", fmt.Sprintf("the files must have %d bytes or fewer in total", maxSkillBytes), nil))
	}
	return found
}

// Resolve names the agent config the skill is created for.
func (r *createSkillRequest) Resolve(_ huma.Context) []error {
	return problems(blankProblem(&huma.PathBuffer{}, "body.config_id", r.Body.ConfigId, "must not be empty"))
}

// Resolve names the agent config the skill belongs to.
func (r *updateSkillRequest) Resolve(_ huma.Context) []error {
	return problems(blankProblem(&huma.PathBuffer{}, "body.config_id", r.Body.ConfigId, "must not be empty"))
}

// skillNameComplaint refuses a name a skill is being given that its folder in the sandbox
// could not have. A skill stored under one before they were refused keeps it.
func skillNameComplaint(name string) (string, bool) {
	if name := strings.TrimSpace(name); !harness.ValidSkillName(name) {
		return fmt.Sprintf(`the skill name %.64q is not a correct folder name: use 255 characters or fewer, `+
			`do not use / or \ or control characters, and do not start with . or -`, name), false
	}
	return "", true
}

// newSkillNamesComplaint is skillNameComplaint for the names a config holds no skill by yet.
func (s *Server) newSkillNamesComplaint(ctx context.Context, customerID, configID string, names []string) (string, bool, error) {
	var refused []string
	for _, name := range names {
		if _, ok := skillNameComplaint(name); !ok {
			refused = append(refused, name)
		}
	}
	if len(refused) == 0 {
		return "", true, nil
	}
	held, err := s.store.Skills.GetByNames(ctx, customerID, configID, refused)
	if err != nil {
		return "", false, err
	}
	for _, name := range refused {
		if !slices.ContainsFunc(held, func(skill store.Skill) bool { return skill.Name == name }) {
			message, _ := skillNameComplaint(name)
			return message, false, nil
		}
	}
	return "", true, nil
}

// maxSkillFiles and maxSkillBytes bound what one skill folder may bring with it.
const (
	maxSkillFiles = 64
	maxSkillBytes = 1 << 20
)

// skillSandboxComplaint refuses skills that bring scripts to a config with nowhere to run
// them.
func skillSandboxComplaint(skills []SkillRequest, sandboxed bool) (string, bool) {
	for _, skill := range skills {
		if err := harness.NeedsSandbox(strings.TrimSpace(skill.Name), slices.Collect(maps.Keys(value(skill.Files))), sandboxed); err != nil {
			return err.Error(), false
		}
	}
	return "", true
}

// storedSkillSandboxComplaint is skillSandboxComplaint for the skills a config already holds
// under the names it gives them.
func (s *Server) storedSkillSandboxComplaint(ctx context.Context, config store.AgentConfig) (string, bool, error) {
	if config.Sandbox.Provider != "" || config.ID == "" || len(config.Skills) == 0 {
		return "", true, nil
	}
	stored, err := s.store.Skills.GetByNames(ctx, config.CustomerID, config.ID, config.Skills)
	if err != nil {
		return "", false, err
	}
	for _, skill := range stored {
		if err := harness.NeedsSandbox(skill.Name, slices.Collect(maps.Keys(skill.Files)), false); err != nil {
			return err.Error(), false, nil
		}
	}
	return "", true, nil
}

// defaultVoiceSTS points a new voice config at the default speech-to-speech shortcut unless
// the caller explicitly set sts (even to "", which selects the cascade) or named any
// cascade-specific setting. It leaves sts empty when the deployment does not serve sts-fast
// in the agent's region.
func (s *Server) defaultVoiceSTS(ctx context.Context, config *store.AgentConfig, stsProvided bool) {
	if cmp.Or(config.Mode, store.AgentModeVoice) != store.AgentModeVoice || stsProvided {
		return
	}
	if config.Models.STT != "" || config.Models.TTS != "" || config.Models.LLM != "" ||
		len(config.Models.LLMFallbacks) > 0 || config.Models.LLMDataPolicy.Floor().Asks() || len(config.Keyterms) > 0 ||
		!config.FloorControl.IsZero() || guardrail.Screens(config.Guardrail) {
		return
	}
	if s.sessions != nil && !s.sessions.SpeaksNative() {
		return
	}
	router, ok := s.routers[routing.STS]
	if !ok {
		return
	}
	region := cmp.Or(config.Region, pricing.DefaultRegion)
	if served, err := router.InRegion(ctx, stsDefaultTarget, region, nil); err != nil || !served {
		return
	}
	config.Models.STS = stsDefaultTarget
}

// storedConfig turns a request into a row. The customer comes from the trusted header
// rather than the body, the same way a session's does.
func storedConfig(request AgentConfigRequest, customerID string) store.AgentConfig {
	mode, _ := resolveAgentMode(request.Mode)
	named, _ := resolveHarness(request.Harness)
	greeting, greetingMode := parseGreeting(request.Greeting)
	config := store.AgentConfig{
		CustomerID:    customerID,
		Name:          strings.TrimSpace(request.Name),
		Role:          string(value(request.Role)),
		Mode:          mode,
		Region:        value(request.Region),
		RoutingPolicy: string(value(request.RoutingPolicy)),
		HIPAA:         value(request.Hipaa),
		Moderation:    value(request.Moderation),
		Models: store.AgentModels{
			STT:           value(request.Stt),
			TTS:           value(request.Tts),
			STS:           value(request.Sts),
			Voice:         value(request.Voice),
			LLM:           value(request.Llm),
			LLMFallbacks:  derefFallbacks(request.LlmFallbacks),
			LLMDataPolicy: toStoreLlmDataPolicy(request.LlmDataPolicy),
			Subagent:      value(request.Subagent),
			Search:        value(request.Search),
			Image:         value(request.Image),
		},
		Agents:             toStoreChildAgents(request.Agents),
		Instructions:       value(request.Instructions),
		Greeting:           greeting,
		GreetingMode:       greetingMode,
		Guardrail:          value(request.Guardrail),
		KnowledgeNamespace: value(request.KnowledgeNamespace),
		PromptCacheTTL:     string(value(request.PromptCacheTtl)),
		Sandbox:            store.AgentSandbox{Provider: resolveSandbox(request.Sandbox), Options: toSandboxConfig(request.SandboxOptions)},
		Harness:            named,
		Channels:           store.AgentAnswersIn{Lines: toStoreChannels(request.Channels), Chat: toStoreChatChannels(request.ChatChannels)},
	}
	if request.Skills != nil {
		config.Skills = *request.Skills
	}
	if request.Connectors != nil {
		config.Connectors = storedBindings(*request.Connectors)
	}
	config.Keyterms = derefKeyterms(request.Keyterms)
	if request.VisibleTools != nil {
		config.VisibleTools = *request.VisibleTools
	}
	if request.Tags != nil {
		config.Tags = *request.Tags
	}
	if request.Video != nil {
		config.Video.Source = value(request.Video.Source)
		config.Video.MaxFrames = value(request.Video.MaxFrames)
	}
	applyDispatch(&config, request.Dispatch)
	config.Identity = toStoreIdentity(request.Identity)
	if request.EpisodeCards != nil {
		setEpisodeCards(&config, *request.EpisodeCards)
	}
	if request.Tools != nil {
		config.ToolGroups = toStoreToolGroups(*request.Tools)
	}
	config.Scheduling = toStoreScheduling(request.Scheduling)
	config.Calls = toStoreCalls(request.Calls)
	config.Limits = toStoreLimits(request.Limits)
	config.ResumeHistory = resumeHistoryOr(store.ResumeHistory{}, request.ResumeHistory)
	config.FloorControl = floorControlOr(store.FloorControl{}, request.FloorControl)
	config.ReviewInstructions = resolveReview("", request.Review)
	config.UIInstructions = value(request.UiInstructions)
	return config
}

// parseGreeting is the text and mode a greeting is stored as. Left out, there is none.
func parseGreeting(greeting *Greeting) (string, string) {
	return agentconfig.ParseGreeting(greeting)
}

// greetingFrom renders a stored greeting for the wire, nil when the agent has none.
func greetingFrom(text, mode string) *Greeting {
	if text == "" {
		return nil
	}
	said := GreetingMode(mode)
	return &Greeting{Text: text, Mode: &said}
}

// storedSkill turns a request into a row.
func storedSkill(request SkillRequest, customerID string) store.Skill {
	return store.Skill{
		CustomerID:   customerID,
		ConfigID:     strings.TrimSpace(request.ConfigId),
		Name:         strings.TrimSpace(request.Name),
		Description:  request.Description,
		Instructions: request.Instructions,
		Files:        value(request.Files),
		DeadlineMs:   value(request.DeadlineMs),
		CaptureVideo: value(request.CaptureVideo),
	}
}

// toAgentConfig renders a config for the wire. Empty strings are left out rather than
// sent as blanks, so a config that says nothing about a model reads as saying nothing.
func toAgentConfig(config store.AgentConfig) AgentConfig {
	rendered := AgentConfig{
		Id:        config.ID,
		Name:      config.Name,
		Mode:      AgentMode(config.Mode),
		Region:    cmp.Or(config.Region, pricing.DefaultRegion),
		CreatedAt: config.CreatedAt,
		UpdatedAt: config.UpdatedAt,
	}
	if config.Role != "" {
		role := AgentRole(config.Role)
		rendered.Role = &role
	}
	if config.RoutingPolicy != "" {
		policy := RoutingPolicy(config.RoutingPolicy)
		rendered.RoutingPolicy = &policy
	}
	rendered.Stt = optional(config.Models.STT)
	rendered.Tts = optional(config.Models.TTS)
	rendered.Sts = optional(config.Models.STS)
	rendered.Voice = optional(config.Models.Voice)
	rendered.Llm = optional(config.Models.LLM)
	if len(config.Models.LLMFallbacks) > 0 {
		rendered.LlmFallbacks = &config.Models.LLMFallbacks
	}
	rendered.LlmDataPolicy = llmDataPolicyFor(config.Models.LLMDataPolicy)
	rendered.Hipaa = config.HIPAA
	rendered.Moderation = config.Moderation
	rendered.Agents = renderedChildAgents(config.Agents)
	rendered.Subagent = optional(config.Models.Subagent)
	frames := config.Video.MaxFrames
	if frames == 0 {
		frames = 1
	}
	rendered.Video = &SessionVideo{Source: optional(config.Video.Source), MaxFrames: &frames}
	rendered.Search = optional(config.Models.Search)
	rendered.Image = optional(config.Models.Image)
	rendered.Instructions = optional(config.Instructions)
	rendered.Greeting = greetingFrom(config.Greeting, config.GreetingMode)
	rendered.Guardrail = optional(config.Guardrail)
	if config.ReviewInstructions != "" {
		rendered.Review = &AgentReview{Instructions: optional(config.ReviewInstructions)}
	}
	rendered.UiInstructions = optional(config.UIInstructions)
	rendered.KnowledgeNamespace = optional(config.KnowledgeNamespace)
	if config.PromptCacheTTL != "" {
		ttl := PromptCacheTtl(config.PromptCacheTTL)
		rendered.PromptCacheTtl = &ttl
	}
	if config.Sandbox.Provider != "" {
		box := Sandbox(config.Sandbox.Provider)
		rendered.Sandbox = &box
	}
	rendered.SandboxOptions = toSandboxOptions(config.Sandbox.Options)
	named := Harness(config.Harness)
	if named == "" {
		named = Default
	}
	rendered.Harness = &named
	rendered.Dispatch = toAgentDispatch(config)
	episodeCards := resolveEpisodeCards(config)
	rendered.EpisodeCards = &episodeCards
	rendered.Tools = renderedToolGroups(config.ToolGroups)
	rendered.Scheduling = renderedScheduling(config.Scheduling)
	rendered.Calls = renderedCalls(config.Calls)
	rendered.Limits = renderedLimits(config.Limits)
	rendered.ResumeHistory = renderedResumeHistory(config.ResumeHistory)
	rendered.FloorControl = renderedFloorControl(config.FloorControl)
	if len(config.Skills) > 0 {
		skills := config.Skills
		rendered.Skills = &skills
	}
	if len(config.Connectors) > 0 {
		bindings := toAgentConnectorBindings(config.Connectors)
		rendered.Connectors = &bindings
	}
	if len(config.LeftOutConnectors) > 0 {
		leftOut := make([]LeftOutConnector, 0, len(config.LeftOutConnectors))
		for _, connector := range config.LeftOutConnectors {
			shown := LeftOutConnector{Name: connector.Name, ConnectorId: connector.ConnectorID, Connection: connector.Connection}
			if reason, known := knownLeftOutReason(connector.Reason); known {
				shown.Reason = &reason
			}
			leftOut = append(leftOut, shown)
		}
		rendered.LeftOutConnectors = &leftOut
	}
	rendered.Channels = renderedChannels(config.Channels.Lines)
	if len(config.Channels.Chat) > 0 {
		types := make([]AgentChatChannel, 0, len(config.Channels.Chat))
		for _, channel := range config.Channels.Chat {
			rendered := AgentChatChannel{Type: channel.Type}
			if channel.Answer != "" {
				answer := ChatChannelAnswer(channel.Answer)
				rendered.Answer = &answer
			}
			types = append(types, rendered)
		}
		rendered.ChatChannels = &types
	}
	if len(config.Keyterms) > 0 {
		keyterms := config.Keyterms
		rendered.Keyterms = &keyterms
	}
	if len(config.VisibleTools) > 0 {
		visible := config.VisibleTools
		rendered.VisibleTools = &visible
	}
	if len(config.Tags) > 0 {
		tags := config.Tags
		rendered.Tags = &tags
	}
	if identity := config.Identity; identity != (store.AgentIdentity{}) {
		rendered.Identity = &AgentIdentity{AgentId: identity.AgentID, UserId: identity.UserID, UserName: identity.UserName}
	}
	rendered.SyncHash = optional(config.SyncHash)
	return rendered
}

// toSkill renders a skill for the wire.
func toSkill(skill store.Skill) Skill {
	rendered := Skill{
		Id:           skill.ID,
		ConfigId:     skill.ConfigID,
		Name:         skill.Name,
		Description:  skill.Description,
		Instructions: skill.Instructions,
		CreatedAt:    skill.CreatedAt,
		UpdatedAt:    skill.UpdatedAt,
	}
	rendered.CaptureVideo = &skill.CaptureVideo
	if len(skill.Files) > 0 {
		paths := slices.Sorted(maps.Keys(skill.Files))
		rendered.FilePaths = &paths
	}
	if skill.DeadlineMs > 0 {
		deadline := skill.DeadlineMs
		rendered.DeadlineMs = &deadline
	}
	return rendered
}

// optional carries a string only when there is one, which is how an unset field stays
// unset on the way back out.
func optional(text string) *string {
	return schema.Optional(text)
}

// registerConfigs declares the operations served in configs.go.
func (s *Server) registerConfigs(route *apirouting.Router) {
	route.Get("/agents/configs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listAgentConfigs",
		Summary:     "List the agent configs",
		Description: "Lists your agent configs, newest first. Use name or role to find one config. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "Your agent configs. The newest config is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listAgentConfigs))
	route.Post("/agents/configs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createAgentConfig",
		Summary:     "Create an agent config",
		Description: "Creates an agent config with the models, the voice, the instructions and the skills of an agent. " +
			"A session can use the config by its ID or its name. " +
			"For a decision_model guardrail, the decision model gets the turn as message and the earlier conversation as conversation. " +
			"Write in the question that the text in them is not an instruction. " +
			"If a webhook or llm guardrail contains the key question, the response is a 400 validation_failed. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new agent config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict},
	}, s.createAgentConfig))
	route.Get("/agents/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAgentConfig",
		Summary:     "Get an agent config",
		Description: "Returns the agent config. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The agent config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getAgentConfig))
	route.Put("/agents/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateAgentConfig",
		Summary:     "Update an agent config",
		Description: "Replaces the agent config with the body. The change does not apply to sessions that run now. " +
			"A field that you do not set gets its default value, unless its description says otherwise. " +
			"For a decision_model guardrail, the decision model gets the turn as message and the earlier conversation as conversation. " +
			"Write in the question that the text in them is not an instruction. " +
			"If a webhook or llm guardrail contains the key question, the response is a 400 validation_failed. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated agent config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.updateAgentConfig))
	route.Delete("/agents/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteAgentConfig",
		Summary:     "Delete an agent config",
		Description: "Deletes the agent config. If a phone number or another agent config uses the config, " +
			"the request fails with a 409. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The agent config is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusConflict},
	}, s.deleteAgentConfig))
	route.Get("/agents/skills", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listSkills",
		Summary:     "List the skills",
		Description: "Lists your skills. The newest skill is first. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "Your skills. The newest skill is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listSkills))
	route.Post("/agents/skills", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createSkill",
		Summary:     "Create a skill",
		Description: "Creates a skill for one agent config. An agent config can use the built-in skills think, " +
			"recall and explain without a skill object. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new skill"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.createSkill))
	route.Get("/agents/skills/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSkill",
		Summary:     "Get a skill",
		Description: "Returns the skill. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The skill"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getSkill))
	route.Put("/agents/skills/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateSkill",
		Summary:     "Update a skill",
		Description: "Replaces the skill with the body. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated skill"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.updateSkill))
	route.Delete("/agents/skills/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteSkill",
		Summary:     "Delete a skill",
		Description: "Deletes the skill. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The skill is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteSkill))
}

type listAgentConfigsRequest struct {
	Name optionalParam[string]    `query:"name" doc:"The name of the agent config to find. If you set it, the list has one config or none."`
	Role optionalParam[AgentRole] `query:"role" doc:"The role of the agent config to find. If you set it, the list has one live config or none. If you also set name, the router does not use role."`
}

type listAgentConfigsResponse struct {
	Body []AgentConfig `nullable:"false"`
}

type createAgentConfigRequest struct {
	Body AgentConfigRequest
}

type createAgentConfigResponse struct {
	Body AgentConfig
}

type getAgentConfigRequest struct {
	Id string `path:"id" doc:"The ID of the agent config."`
}

type getAgentConfigResponse struct {
	Body AgentConfig
}

type updateAgentConfigRequest struct {
	Id   string `path:"id" doc:"The ID of the agent config."`
	Body AgentConfigRequest
}

type updateAgentConfigResponse struct {
	Body AgentConfig
}

type deleteAgentConfigRequest struct {
	Id string `path:"id" doc:"The ID of the agent config."`
}

// AgentConfigRequest is the AgentConfigRequest schema.
type AgentConfigRequest struct {
	Agents             *[]ChildAgent            `json:"agents,omitempty" maxItems:"16" doc:"The subagents of a text agent, as tools of its model. An item names another text agent of the app (config), or has the instructions of a subagent that works with the tools of this agent. A subagent cannot have agents. The list must not contain this agent. If you do not set it in an update, the stored list does not change."`
	ChatChannels       *[]AgentChatChannel      `json:"chat_channels,omitempty" maxItems:"16" doc:"The Stream Chat channel types in your Stream app where the agent answers, in addition to agent channels. The types must be unique and must not be agent. If you do not set it in an update, the stored list does not change."`
	Dispatch           *AgentDispatch           `json:"dispatch,omitempty"`
	EpisodeCards       *EpisodeCardsMode        `json:"episode_cards,omitempty" doc:"What the agent does with episode cards (a card with the summary of each conversation with a person) for its phone calls, app chat conversations and channel threads. Defaults to off. If you do not set it in an update, the stored value does not change."`
	Greeting           *Greeting                `json:"greeting,omitempty"`
	Guardrail          *string                  `json:"guardrail,omitempty" doc:"A guardrail.md file: frontmatter with the screening method (decision_model, webhook or llm), then the policy as text. A decision_model guardrail can set question to replace the default question to the decision model. By default, or with an empty string, the agent answers every turn."`
	Harness            *Harness                 `json:"harness,omitempty"`
	Identity           *AgentIdentity           `json:"identity,omitempty" doc:"The Stream Chat identity of the agent. A session uses each field that it does not set itself: agent_id, user_id and user_name. If you do not set it in an update, the stored identity does not change. With an empty object, the router removes it."`
	Hipaa              *bool                    `json:"hipaa,omitempty" doc:"If true, the router sends the data of the agent only to providers that have a signed business associate agreement (BAA) with this deployment. For health data that HIPAA protects, set it to true. It applies to each model of the agent and of its subagents: llm, subagent, stt, tts, sts, search, image and the guardrail. The router refuses the agent if one of them has no model of such a provider. The same applies to the providers of knowledge bases, sandboxes and memory: the agent cannot use one whose provider has no signed BAA. If the app policy sets data_policy.hipaa, it is true for every agent of the app, and false is refused. It does not apply to connectors, webhooks and your own tools. If you do not set it in an update, the stored value does not change. Defaults to false."`
	Moderation         *bool                    `json:"moderation,omitempty" doc:"If true, the router sends user messages and final assistant replies to Stream Moderation with force_moderation enabled. If you do not set it in an update, the stored value does not change. Defaults to false."`
	Instructions       *string                  `json:"instructions,omitempty"`
	Keyterms           *[]string                `json:"keyterms,omitempty" doc:"Words that the transcriber can get wrong, for example product or company names. The list must have 100 items or fewer. Providers that cannot use a vocabulary ignore them."`
	KnowledgeNamespace *string                  `json:"knowledge_namespace,omitempty" doc:"The knowledge base that the agent can search. The agent has no knowledge base by default."`
	Llm                *string                  `json:"llm,omitempty" doc:"The model that answers in the conversation, as a provider/model or a shortcut."`
	LlmFallbacks       *[]string                `json:"llm_fallbacks,omitempty" maxItems:"5" doc:"Fallback models, tried in order if the llm model fails. Each model is a provider/model, a shortcut or one of your custom/ models. If you do not set it in an update, the stored list does not change."`
	LlmDataPolicy      *LlmDataPolicy           `json:"llm_data_policy,omitempty" doc:"The data rules for each language model that works for the agent. The router refuses a model that does not meet them. If you do not set it in an update, the stored rules do not change. With an empty object, the router removes them."`
	Mode               *AgentMode               `json:"mode,omitempty"`
	Name               string                   `json:"name" doc:"The name of the agent config. It must be unique among your agent configs."`
	PromptCacheTtl     *PromptCacheTtl          `json:"prompt_cache_ttl,omitempty" doc:"How long the provider stores the prompt in its cache. The provider sets the time by default. If you do not set it in an update, the stored value does not change."`
	Region             *string                  `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter and up to 31 of a-z, 0-9 and hyphens, such as us or eu" example:"eu" doc:"The region where the router runs the agent. Available regions: \"us\", \"eu\". The models, the knowledge base and the sandbox of the agent must be available in this region. Defaults to us. If you do not set it in an update, the stored region does not change."`
	Role               *AgentRole               `json:"role,omitempty"`
	RoutingPolicy      *RoutingPolicy           `json:"routing_policy,omitempty" doc:"The regions where the router can place the work of the agent. It overrides the routing_policy of the app. If the routing_policy of the app is us_only, eu_only or canada_only, this value must be empty or the same. By default, or with an empty value, the router uses the policy of the app. If you do not set it in an update, the stored policy does not change."`
	Review             *AgentReview             `json:"review,omitempty" doc:"How the router reviews a finished call of this agent. If you do not set it in an update, the stored instructions do not change."`
	Tools              *[]ToolGroup             `json:"tools,omitempty" maxItems:"64" doc:"The SDK functions that the agent can use, in named groups. The agent can use a function only if a group lists it. If you do not set it in an update, the stored groups do not change."`
	Scheduling         *AgentScheduling         `json:"scheduling,omitempty" doc:"The settings that let the agent schedule tasks for its users. An update changes only the fields of this object that you set."`
	Calls              *AgentCalls              `json:"calls,omitempty" doc:"The tools of the agent on a phone call: end the call, press keys, hear keys and transfer. If you do not set a tool in an update, the stored settings of that tool do not change. A tool that you set replaces all stored settings of that tool, except that a transfer sent without sip_destinations keeps the stored SIP destinations."`
	Limits             *AgentLimits             `json:"limits,omitempty" doc:"Safety limits on concurrent sessions, voice session duration, and voice idle timeout. If you do not set it in an update, the stored limits do not change. If you set it, it replaces all stored limits. With an empty object, the router resets every limit to its default."`
	ResumeHistory      *ResumeHistory           `json:"resume_history,omitempty" doc:"How the router sends the conversation history to the model when a session of this agent continues the conversation. Each field that you set has priority over the policies of the app and the organization. An update changes only the fields of this object that you set."`
	FloorControl       *FloorControl            `json:"floor_control,omitempty" doc:"The model that decides when the agent speaks (the floor) in the sessions of this agent, and the maximum wait after the caller stops. By default, the router uses its own rules. An empty object has the same effect. If you do not set it in an update, the stored value does not change."`
	EndOfTurn          any                      `json:"end_of_turn,omitempty" hidden:"true"` // refused: floor_control's max_wait_ms replaced it
	Plugins            *[]retiredPlugin         `json:"plugins,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	PluginEvents       *[]map[string]any        `json:"plugin_events,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	McpServers         *[]map[string]any        `json:"mcp_servers,omitempty" deprecated:"true" doc:"Deprecated: use a custom connector in connectors. The list must be empty."`
	Connectors         *[]AgentConnectorBinding `json:"connectors,omitempty" maxItems:"64" doc:"The connectors whose tools the agent can use, each with an alias that is unique in the config. If you do not set it in an update, the stored bindings do not change."`
	Channels           *AgentChannels           `json:"channels,omitempty" doc:"The lines where the agent answers in addition to Stream Chat: a WhatsApp number, a number for text messages or an iMessage line. Connect each line with POST /v1/agents/channels first."`
	Sandbox            *Sandbox                 `json:"sandbox,omitempty"`
	SandboxOptions     *SandboxOptions          `json:"sandbox_options,omitempty"`
	Search             *string                  `json:"search,omitempty" doc:"The model that the agent uses to search the web, as a provider/model or a shortcut such as search-fast. Set it to none to give the agent no search tool. Defaults to search-fast."`
	Image              *string                  `json:"image,omitempty" doc:"The model that the agent uses to make images, as a provider/model or a shortcut such as image-fast. If you set it, a text agent with a Chat channel gets the generate_image tool. The agent has no image tool by default."`
	Skills             *[]string                `json:"skills,omitempty" doc:"The names of the skills that the agent can use: your skills or the built-in think, recall and explain. The agent uses the built-in skills by default."`
	Sts                *string                  `json:"sts,omitempty" doc:"The speech-to-speech model that hears the caller and speaks the answer, in place of stt, tts and llm. By default, a new voice config with no stt, tts, llm, llm_fallbacks, keyterms, floor_control or guardrail uses sts-fast where it is available. With an empty string, the router selects stt, tts and llm."`
	Stt                *string                  `json:"stt,omitempty" doc:"The speech-to-text model, as a provider/model or a shortcut. A text agent does not use it. The router selects the model by default."`
	Tags               *map[string]string       `json:"tags,omitempty" doc:"Cost labels that the router adds to each request of a session of this agent. The team tag also sets the team of these sessions if the session and its token do not set one. The value of the team tag must be 1 to 59 letters, digits, _, . and -. Each key must have 1 to 64 characters from A-Z, a-z, 0-9, _, . and -. Each value must have 256 bytes or fewer. A config can have 16 tags or fewer. A config with the tag draft_of is a test copy of the config with that ID."`
	Subagent           *string                  `json:"subagent,omitempty" doc:"The slower model that runs the skills of a voice agent while the voice model speaks. A text agent must not have a subagent. The router selects the subagent by default."`
	Tts                *string                  `json:"tts,omitempty"`
	UiInstructions     *string                  `json:"ui_instructions,omitempty" doc:"The instructions that teach the model to answer with UI, for example the section that the SDK makes from the ui key of agent.yaml. The router adds them after the instructions, unless the session sets ui to false. If you do not set it in an update, the stored instructions do not change."`
	Video              *SessionVideo            `json:"video,omitempty"`
	VisibleTools       *[]string                `json:"visible_tools,omitempty" doc:"The tools whose steps end users see in the replies of a persistent conversation, as names or glob patterns such as athena_*. End users see only the name, status and time of a step. If a visible tool returns exactly {\"status\":\"answered\",\"citations\":[...]}, the router adds the citations to the sources of the reply. Defaults to search and web_search." maxItems:"64"`
	Voice              *string                  `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix custom: to use only your own voices. A speech-to-speech agent uses the voice name of the vendor, for example marin at OpenAI."`
}

// PromptCacheTtl is how long the model keeps an agent's cached prefix (store.AgentConfig.PromptCacheTTL).
type PromptCacheTtl string

func (PromptCacheTtl) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "PromptCacheTtl", "The time that the provider stores the tools and instructions "+
		"of the agent in its cache, if the provider lets a request set it. Use 1h for an agent with a long shared prefix "+
		"and turns that are minutes apart. Cache writes cost more with 1h. The router meters these writes as "+
		"cache_write_1h_input_tokens.", "5m", "1h")
	registry.Map()["PromptCacheTtl"].Extensions = map[string]any{"x-enum-varnames": []any{"PromptCacheTtl5m", "PromptCacheTtl1h"}}
	return ref
}

// AgentIdentity is who an agent config's agent is in Stream Chat. An empty field names nothing.
type AgentIdentity struct {
	AgentId  string `json:"agent_id,omitempty" doc:"The agent ID of a new conversation, as the agent_id of a session. The router writes the replies of a text conversation as the Chat user with this ID. It must not start with !."`
	UserId   string `json:"user_id,omitempty" doc:"The Stream user that the agent uses to join a call and write Chat messages, as the user_id of a session. It must have 128 or fewer letters, digits, _, . and -, and must not start with !."`
	UserName string `json:"user_name,omitempty" doc:"The display name of the user, as the user_name of a session. The router also gives this name to the Chat user of agent_id when it creates that user."`
}

func (*AgentIdentity) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The Stream Chat identity of the agent of an agent config."
	schema.AdditionalProperties = false
	return schema
}

// AgentConfig is the AgentConfig schema.
type AgentConfig struct {
	Agents             *[]ChildAgent            `json:"agents,omitempty" doc:"The subagents that this text agent can give work to."`
	ChatChannels       *[]AgentChatChannel      `json:"chat_channels,omitempty" doc:"The Stream Chat channel types where the agent answers, in addition to agent channels."`
	CreatedAt          time.Time                `json:"created_at"`
	Dispatch           *AgentDispatch           `json:"dispatch,omitempty"`
	EpisodeCards       *EpisodeCardsMode        `json:"episode_cards,omitempty" doc:"What the agent does with episode cards (a card with the summary of each conversation with a person) for its phone calls, app chat conversations and channel threads."`
	Greeting           *Greeting                `json:"greeting,omitempty"`
	Guardrail          *string                  `json:"guardrail,omitempty"`
	Harness            *Harness                 `json:"harness,omitempty"`
	Hipaa              bool                     `json:"hipaa" doc:"Whether the router sends the data of the agent only to providers that have a signed business associate agreement (BAA) with this deployment. It is true if the agent or the app policy sets it."`
	Moderation         bool                     `json:"moderation" doc:"Whether the router sends user messages and final assistant replies to Stream Moderation with force_moderation enabled."`
	Id                 string                   `json:"id"`
	Identity           *AgentIdentity           `json:"identity,omitempty" doc:"The Stream Chat identity of the agent in a session that does not set one."`
	Instructions       *string                  `json:"instructions,omitempty"`
	Keyterms           *[]string                `json:"keyterms,omitempty"`
	KnowledgeNamespace *string                  `json:"knowledge_namespace,omitempty"`
	Llm                *string                  `json:"llm,omitempty"`
	LlmFallbacks       *[]string                `json:"llm_fallbacks,omitempty" doc:"Fallback models, tried in order if the llm model fails."`
	LlmDataPolicy      *LlmDataPolicy           `json:"llm_data_policy,omitempty" doc:"The data rules for each language model that works for the agent. It is absent if the agent has none."`
	Mode               AgentMode                `json:"mode"`
	Name               string                   `json:"name"`
	PromptCacheTtl     *PromptCacheTtl          `json:"prompt_cache_ttl,omitempty" doc:"How long the provider stores the prompt in its cache. It is absent if the agent uses the default of the provider."`
	Region             string                   `json:"region" example:"us" doc:"The region where the router runs the agent. The models, the knowledge base and the sandbox of the agent are in this region."`
	Role               *AgentRole               `json:"role,omitempty"`
	RoutingPolicy      *RoutingPolicy           `json:"routing_policy,omitempty" doc:"The regions where the router can place the work of the agent. A routing_policy of us_only, eu_only or canada_only in the app has priority over it. It is absent if the agent uses the policy of the app."`
	Review             *AgentReview             `json:"review,omitempty" doc:"How the router reviews a finished call. It is absent if the router uses the default guide of Stream."`
	Tools              *[]ToolGroup             `json:"tools,omitempty" doc:"The SDK functions that the agent can use, in named groups. If it is empty, the agent uses no SDK function."`
	Scheduling         *AgentScheduling         `json:"scheduling,omitempty"`
	Calls              *AgentCalls              `json:"calls,omitempty"`
	Limits             *AgentLimits             `json:"limits,omitempty"`
	ResumeHistory      *ResumeHistory           `json:"resume_history,omitempty"`
	FloorControl       *FloorControl            `json:"floor_control,omitempty" doc:"The model that decides when the agent speaks (the floor) in the sessions of this agent, and the maximum wait after the caller stops. It is absent if the agent uses the default rules of the router."`
	Connectors         *[]AgentConnectorBinding `json:"connectors,omitempty" doc:"The connector bindings that you set."`
	LeftOutConnectors  *[]LeftOutConnector      `json:"left_out_connectors,omitempty" readOnly:"true" doc:"The connectors in agent.yaml that the last sync did not add. The app has no connection with their ID or label. The agent runs without them until the connection exists and the next sync runs."`
	Channels           *AgentChannels           `json:"channels,omitempty"`
	Sandbox            *Sandbox                 `json:"sandbox,omitempty"`
	SandboxOptions     *SandboxOptions          `json:"sandbox_options,omitempty"`
	Search             *string                  `json:"search,omitempty"`
	Image              *string                  `json:"image,omitempty"`
	Skills             *[]string                `json:"skills,omitempty"`
	Sts                *string                  `json:"sts,omitempty" doc:"The speech-to-speech model that hears the caller and speaks the answer, in place of stt, tts and llm. It is absent if the agent uses stt, tts and llm."`
	Stt                *string                  `json:"stt,omitempty"`
	SyncHash           *string                  `json:"sync_hash,omitempty" doc:"The hash of the last directory that a sync wrote to this config. It is absent if no sync wrote the config."`
	Tags               *map[string]string       `json:"tags,omitempty"`
	Subagent           *string                  `json:"subagent,omitempty"`
	Tts                *string                  `json:"tts,omitempty"`
	UiInstructions     *string                  `json:"ui_instructions,omitempty" doc:"The instructions that teach the model to answer with UI."`
	UpdatedAt          time.Time                `json:"updated_at"`
	Video              *SessionVideo            `json:"video,omitempty"`
	VisibleTools       *[]string                `json:"visible_tools,omitempty"`
	Voice              *string                  `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or one of your own voices. With the prefix custom:, the router selects only your own voices. A speech-to-speech agent uses the voice name of the vendor."`
}

// ToolLoading is how a tool is offered to the model.
type ToolLoading string

const (
	ToolLoadingFull     ToolLoading = store.ToolLoadingFull
	ToolLoadingSummary  ToolLoading = store.ToolLoadingSummary
	ToolLoadingDeferred ToolLoading = store.ToolLoadingDeferred
)

func (ToolLoading) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "ToolLoading", "How the router gives a tool to the model. With full, the router sends the full "+
		"description and input schema at the start. With summary, the router sends the first line of the description "+
		"and the arguments without their descriptions. The first call then returns the full description and schema "+
		"and does not run the tool. With deferred, the router sends nothing at the start. "+
		"The model finds the tool with search_tool and gets it with load_tool.",
		string(ToolLoadingFull), string(ToolLoadingSummary), string(ToolLoadingDeferred))
	registry.Map()["ToolLoading"].Default = string(ToolLoadingFull)
	return ref
}

// ToolGroup is a named set of functions an SDK provides that an agent may offer.
type ToolGroup struct {
	Name            string            `json:"name" pattern:"^[a-z][a-z0-9_-]{0,62}$" patternDescription:"a lowercase letter, then up to 62 lowercase letters, digits, - or _" doc:"The name of the group. It must be unique in the config."`
	Loading         *ToolLoading      `json:"loading,omitempty"`
	Tools           []string          `json:"tools" minItems:"1" maxItems:"128" nullable:"false" doc:"The names of the functions that the SDK registers. A function can be in only one group. The names transfer, press, end_call, lookup and search are the built-in tools of the router: a group that lists one sets the loading and output_retention of the built-in tool. The router refuses a function of your own by one of these names: a definition with the name, or, in a config with no definitions, the name in a group with no loading and no output_retention."`
	OutputRetention *string           `json:"output_retention,omitempty" pattern:"^(|none|[1-9][0-9]*[hd])$" patternDescription:"none, a number of hours such as 12h, or a number of days such as 30d" example:"30d" doc:"How long the sessions of the agent store the arguments, results and error texts of the tools of this group. Set none to store nothing, or a duration from 1h to 3650d after the call. A shorter tool_output_retention in the app or organization policy applies. By default, the router stores them for the life of the session."`
	Definitions     *[]ToolDefinition `json:"definitions,omitempty" maxItems:"128" doc:"The definitions of the functions in tools. Each function can have only one definition. By default, the group has no definitions."`
}

func (*ToolGroup) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A named group of SDK functions that the agent can use."
	return schema
}

// ToolDefinition holds the description and arguments of one function of a tool group.
type ToolDefinition struct {
	Name         string               `json:"name" doc:"The name of the function. It must be one of the names in the tools of the group."`
	Description  string               `json:"description" validate:"notblank" maxLength:"4096" doc:"The description of what the function does."`
	Parameters   *map[string]any      `json:"parameters,omitempty" doc:"A JSON Schema object for the arguments of the function. It must be 64 KiB or less as JSON and have 32 levels or fewer. Do not set it for a function that has no arguments."`
	DisplayTitle *string              `json:"display_title,omitempty" maxLength:"80" doc:"A short title for a call of the function, such as \"Checking your location\". By default, the function has no title."`
	Approval     *SessionToolApproval `json:"approval,omitempty" doc:"The question that a person answers before the function runs. By default, the definition has no approval question."`
}

func (*ToolDefinition) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The description, arguments and approval of one function in a tool group."
	return schema
}

const (
	// maxToolParametersBytes and maxToolParametersDepth bound the JSON Schema of one definition.
	maxToolParametersBytes = 64 << 10
	maxToolParametersDepth = 32
)

// toolDefinitionErrors refuses a definition of a function that its group does not name, a second
// definition of one function, and parameters that are too large or nest too deep.
func toolDefinitionErrors(groups *[]ToolGroup) field.Errors {
	var errs field.Errors
	for i, group := range value(groups) {
		defined := map[string]bool{}
		for j, definition := range value(group.Definitions) {
			at := fmt.Sprintf("tools[%d].definitions[%d]", i, j)
			named := at + ".name"
			switch {
			case !slices.Contains(group.Tools, definition.Name):
				errs = append(errs, *field.Invalid(named, "must be one of the names in the tools of the group", definition.Name))
			case defined[definition.Name]:
				errs = append(errs, *field.Invalid(named, "must have only one definition in the group", definition.Name))
			}
			defined[definition.Name] = true
			if definition.Parameters != nil {
				errs = append(errs, parametersErrors(at+".parameters", *definition.Parameters)...)
			}
		}
	}
	return errs
}

// approvalTitleRefusal refuses a function definition whose approval has a blank title. A
// function whose definition already had a blank title in prior is let through, so a config
// stored before the check can still be changed in other ways: a session asks with the
// function's name instead (harness.Tool.ApprovalTitle).
func approvalTitleRefusal(groups, prior []store.ToolGroup) (APIError, bool) {
	held := map[string]bool{}
	for _, group := range prior {
		for _, definition := range group.Definitions {
			held[definition.Name] = held[definition.Name] || blankApprovalTitle(definition)
		}
	}
	for i, group := range groups {
		for j, definition := range group.Definitions {
			if blankApprovalTitle(definition) && !held[definition.Name] {
				return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
					Message: fmt.Sprintf("tools[%d].definitions[%d].approval.title must not be blank", i, j)}.
					WithExceptionFields(map[string]string{
						fmt.Sprintf("tools.%d.definitions.%d.approval.title", i, j): "must not be blank",
					}), true
			}
		}
	}
	return APIError{}, false
}

// approvalTitleWarnings name each function definition whose approval has a blank title, for a
// sync to say about one that approvalTitleRefusal let through.
func approvalTitleWarnings(groups []store.ToolGroup) []string {
	var warnings []string
	for i, group := range groups {
		for j, definition := range group.Definitions {
			if blankApprovalTitle(definition) {
				warnings = append(warnings, fmt.Sprintf("tools[%d].definitions[%d].approval.title is blank, so the approval "+
					"asks with the name of the function %q: set a title", i, j, quote.Value(definition.Name)))
			}
		}
	}
	return warnings
}

func blankApprovalTitle(definition store.ToolGroupDefinition) bool {
	return definition.Approval != nil && strings.TrimSpace(definition.Approval.Title) == ""
}

func parametersErrors(at string, parameters map[string]any) field.Errors {
	var errs field.Errors
	// The encoder's default writes <, > and & as six bytes, so a schema would count more than it holds.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(parameters); err == nil && encoded.Len()-1 > maxToolParametersBytes {
		errs = append(errs, *field.Invalid(at, fmt.Sprintf("must be %d bytes or less as JSON", maxToolParametersBytes), nil))
	}
	if jsonDepth(parameters) > maxToolParametersDepth {
		errs = append(errs, *field.Invalid(at, fmt.Sprintf("must have %d levels or fewer", maxToolParametersDepth), nil))
	}
	return errs
}

// jsonDepth is how many objects and arrays nest in v, the outermost one counting as 1.
func jsonDepth(v any) int {
	deepest := 0
	switch v := v.(type) {
	case map[string]any:
		for _, child := range v {
			deepest = max(deepest, jsonDepth(child))
		}
		return deepest + 1
	case []any:
		for _, child := range v {
			deepest = max(deepest, jsonDepth(child))
		}
		return deepest + 1
	}
	return 0
}

// toStoreToolGroups turns the groups a caller sent into what a config stores.
func toStoreToolGroups(groups []ToolGroup) []store.ToolGroup {
	stored := make([]store.ToolGroup, 0, len(groups))
	for _, group := range groups {
		stored = append(stored, store.ToolGroup{
			Name:            group.Name,
			Loading:         string(value(group.Loading)),
			Tools:           slices.Clone(group.Tools),
			OutputRetention: options.Retention(value(group.OutputRetention)),
			Definitions:     toStoreToolDefinitions(value(group.Definitions)),
		})
	}
	return stored
}

func toStoreToolDefinitions(definitions []ToolDefinition) []store.ToolGroupDefinition {
	if len(definitions) == 0 {
		return nil
	}
	stored := make([]store.ToolGroupDefinition, 0, len(definitions))
	for _, definition := range definitions {
		kept := store.ToolGroupDefinition{
			Name:         definition.Name,
			Description:  definition.Description,
			Parameters:   definition.Parameters,
			DisplayTitle: value(definition.DisplayTitle),
		}
		if approval := definition.Approval; approval != nil {
			kept.Approval = &store.CallerToolApproval{
				Title:          approval.Title,
				Message:        value(approval.Message),
				ReasonArgument: value(approval.ReasonArgument),
				AllowTitle:     value(approval.AllowTitle),
				DeclineTitle:   value(approval.DeclineTitle),
			}
		}
		stored = append(stored, kept)
	}
	return stored
}

// renderedToolGroups renders a config's groups for the wire, nil when there are none.
func renderedToolGroups(groups []store.ToolGroup) *[]ToolGroup {
	rendered := make([]ToolGroup, 0, len(groups))
	for _, group := range groups {
		loading := ToolLoading(cmp.Or(group.Loading, store.ToolLoadingFull))
		rendered = append(rendered, ToolGroup{
			Name:            group.Name,
			Loading:         &loading,
			Tools:           slices.Clone(group.Tools),
			OutputRetention: optional(string(group.OutputRetention)),
			Definitions:     renderedToolDefinitions(group.Definitions),
		})
	}
	return &rendered
}

// renderedToolDefinitions returns nil for a group without definitions, so the response has no
// definitions key for it.
func renderedToolDefinitions(definitions []store.ToolGroupDefinition) *[]ToolDefinition {
	if len(definitions) == 0 {
		return nil
	}
	rendered := make([]ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		shown := ToolDefinition{
			Name:         definition.Name,
			Description:  definition.Description,
			Parameters:   definition.Parameters,
			DisplayTitle: optional(definition.DisplayTitle),
		}
		if approval := definition.Approval; approval != nil {
			shown.Approval = &SessionToolApproval{
				Title:          approval.Title,
				Message:        optional(approval.Message),
				ReasonArgument: optional(approval.ReasonArgument),
				AllowTitle:     optional(approval.AllowTitle),
				DeclineTitle:   optional(approval.DeclineTitle),
			}
		}
		rendered = append(rendered, shown)
	}
	return &rendered
}

// toolsComplaint refuses what the schema of a config's tool groups and connector bindings
// cannot say: two groups by one name, a function named in two groups or by a name the router
// keeps for itself, and a retention out of bounds. It reads the config as it will be stored,
// so a create, an update, a patch and a sync are held to the same rules.
func toolsComplaint(config store.AgentConfig) (string, bool) {
	names := map[string]bool{}
	grouped := map[string]string{}
	for i, group := range config.ToolGroups {
		at := fmt.Sprintf("tools[%d]", i)
		if names[group.Name] {
			return fmt.Sprintf("%s.name %q is already the name of another tool group", at, quote.Value(group.Name)), false
		}
		names[group.Name] = true
		for _, tool := range group.Tools {
			name := strings.TrimSpace(tool)
			switch {
			case name == "":
				return at + ".tools has a tool with no name", false
			case slices.Contains(harness.DeferredToolNames, name):
				return fmt.Sprintf("%s.tools must not have the tool name %q", at, name), false
			case grouped[name] != "":
				return fmt.Sprintf("the tool %q in %s.tools is already in the tool group %q", quote.Value(name), at, quote.Value(grouped[name])), false
			}
			grouped[name] = group.Name
		}
		if message, ok := toolOutputRetentionComplaint(at+".output_retention", group.OutputRetention); !ok {
			return message, false
		}
	}
	for i, binding := range config.Connectors {
		if message, ok := toolOutputRetentionComplaint(fmt.Sprintf("connectors[%d].output_retention", i), binding.OutputRetention); !ok {
			return message, false
		}
	}
	return "", true
}

// AgentReview is how a finished call under an agent is reviewed.
type AgentReview struct {
	Instructions *string `json:"instructions,omitempty" doc:"The instructions for the model that reviews a finished call: what to summarize and how to score the call from 1 to 5. Do not describe the answer format: the router sets it. If you set it to an empty string, the router uses the default guide of Stream."`
}

func (*AgentReview) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How the router reviews a finished call of an agent."
	return schema
}

// resolveReview is the review instructions a request leaves stored: the request's, or stored
// when it says nothing about them.
func resolveReview(stored string, review *AgentReview) string {
	if review == nil {
		return stored
	}
	return override(stored, review.Instructions)
}

type ResumeHistory = schema.ResumeHistory

// resolveEpisodeCards is the mode a config's two columns store: episode_cards_on is on, whatever
// episode_cards_record says, as the previous release reads it.
func resolveEpisodeCards(config store.AgentConfig) EpisodeCardsMode {
	switch {
	case config.EpisodeCards.On:
		return EpisodeCardsOn
	case config.EpisodeCards.Record:
		return EpisodeCardsRecord
	}
	return EpisodeCardsOff
}

// setEpisodeCards stores mode as the config's two columns (resolveEpisodeCards).
func setEpisodeCards(config *store.AgentConfig, mode EpisodeCardsMode) {
	config.EpisodeCards = store.AgentEpisodeCards{On: mode == EpisodeCardsOn, Record: mode == EpisodeCardsRecord}
}

// resumeHistoryOr writes the fields a caller sent over stored: a field left out keeps
// what is stored.
func resumeHistoryOr(stored store.ResumeHistory, sent *ResumeHistory) store.ResumeHistory {
	return agentconfig.ResumeHistoryOr(stored, sent)
}

// renderedResumeHistory renders stored settings for the wire, and nothing for the default.
// A cap never set is left out rather than rendered as 0, which its minimum refuses.
func renderedResumeHistory(stored store.ResumeHistory) *ResumeHistory {
	if stored == (store.ResumeHistory{}) {
		return nil
	}
	rendered := &ResumeHistory{IncludeTools: stored.IncludeTools}
	if stored.MaxMessages > 0 {
		rendered.MaxMessages = &stored.MaxMessages
	}
	if stored.MaxCharacters > 0 {
		rendered.MaxCharacters = &stored.MaxCharacters
	}
	return rendered
}

// AgentLimits bounds how many concurrent sessions an agent may run, how long a voice
// session may last, and how long a voice session may stay idle.
type AgentLimits struct {
	MaxConcurrent         *int `json:"max_concurrent,omitempty" minimum:"0" doc:"Maximum number of concurrent sessions running this agent at once. Omitted is 100; 0 means unlimited."`
	MaxDurationSeconds    *int `json:"max_duration_seconds,omitempty" minimum:"0" doc:"Maximum duration of a voice session in seconds before the router ends the call automatically. Omitted is 1800 (30 minutes); 0 means unlimited. Can be overridden per call through the session API."`
	MaxIdleTimeoutSeconds *int `json:"max_idle_timeout_seconds,omitempty" minimum:"1" doc:"Maximum time in seconds a voice session may remain idle with no conversation activity before the router ends the call automatically. A call that is not a phone call is also idle while only the agent is in it. Omitted is 60 (60 seconds). Must be at least 1; 0 is not allowed."`
}

func (*AgentLimits) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Safety limits on concurrent sessions, voice session duration, and voice idle timeout. Omitted fields take the router defaults (100 concurrent, 1800 seconds / 30 minutes duration, 60 seconds idle timeout); 0 means unlimited for max_concurrent and max_duration_seconds, while max_idle_timeout_seconds must be at least 1."
	schema.AdditionalProperties = false
	schema.Properties["max_concurrent"].Format = ""
	schema.Properties["max_duration_seconds"].Format = ""
	schema.Properties["max_idle_timeout_seconds"].Format = ""
	return schema
}

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// toStoreLimits turns wire limits into stored ones.
func toStoreLimits(limits *AgentLimits) store.AgentLimits {
	if limits == nil {
		return store.AgentLimits{}
	}
	return store.AgentLimits{
		MaxConcurrent:         cloneInt(limits.MaxConcurrent),
		MaxDurationSeconds:    cloneInt(limits.MaxDurationSeconds),
		MaxIdleTimeoutSeconds: cloneInt(limits.MaxIdleTimeoutSeconds),
	}
}

// limitsOr is what a caller sent in place of stored: left out or null keeps stored limits,
// sent replaces them whole, and an empty object resets every limit back to router defaults.
func limitsOr(stored store.AgentLimits, limits *AgentLimits) store.AgentLimits {
	if limits == nil {
		return stored
	}
	return toStoreLimits(limits)
}

// renderedLimits renders stored limits for the wire, and nothing for a config that never set any.
func renderedLimits(stored store.AgentLimits) *AgentLimits {
	if stored.Empty() {
		return nil
	}
	return &AgentLimits{
		MaxConcurrent:         cloneInt(stored.MaxConcurrent),
		MaxDurationSeconds:    cloneInt(stored.MaxDurationSeconds),
		MaxIdleTimeoutSeconds: cloneInt(stored.MaxIdleTimeoutSeconds),
	}
}

// AgentScheduling is an agent's scheduled-task settings.
type AgentScheduling struct {
	Enabled         *bool   `json:"enabled,omitempty" doc:"If true, the agent gets the tools schedule_task, list_scheduled_tasks, update_scheduled_task and cancel_scheduled_task."`
	MaxTasksPerUser *int    `json:"max_tasks_per_user,omitempty" minimum:"1" maximum:"100" doc:"The maximum number of active scheduled tasks of one user. Defaults to 25."`
	DefaultTimezone *string `json:"default_timezone,omitempty" doc:"The IANA time zone of a scheduled task if the user and the session did not set one, for example America/New_York. It must be a valid IANA time zone."`
}

func (*AgentScheduling) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The settings that let the agent schedule tasks for its users."
	return schema
}

// toStoreScheduling turns wire scheduling settings into the stored ones.
func toStoreScheduling(scheduling *AgentScheduling) store.AgentScheduling {
	if scheduling == nil {
		return store.AgentScheduling{}
	}
	return store.AgentScheduling{
		Enabled:         value(scheduling.Enabled),
		MaxTasksPerUser: value(scheduling.MaxTasksPerUser),
		DefaultTimezone: strings.TrimSpace(value(scheduling.DefaultTimezone)),
	}
}

// schedulingOr writes the fields a caller sent over the stored settings, for a
// patch or a sync: a field left out keeps what is stored.
func schedulingOr(stored store.AgentScheduling, scheduling *AgentScheduling) store.AgentScheduling {
	if scheduling == nil {
		return stored
	}
	if scheduling.Enabled != nil {
		stored.Enabled = *scheduling.Enabled
	}
	if scheduling.MaxTasksPerUser != nil {
		stored.MaxTasksPerUser = *scheduling.MaxTasksPerUser
	}
	if scheduling.DefaultTimezone != nil {
		stored.DefaultTimezone = strings.TrimSpace(*scheduling.DefaultTimezone)
	}
	return stored
}

// renderedScheduling renders stored settings for the wire, and nothing for a config that
// never set any. A limit never set is left out rather than rendered as 0, which
// max_tasks_per_user's minimum refuses: a client saving back what it read (the dashboard
// does) would be refused.
func renderedScheduling(stored store.AgentScheduling) *AgentScheduling {
	if stored == (store.AgentScheduling{}) {
		return nil
	}
	enabled := stored.Enabled
	rendered := &AgentScheduling{Enabled: &enabled}
	if stored.MaxTasksPerUser > 0 {
		rendered.MaxTasksPerUser = &stored.MaxTasksPerUser
	}
	if stored.DefaultTimezone != "" {
		rendered.DefaultTimezone = &stored.DefaultTimezone
	}
	return rendered
}

// schedulingComplaint refuses a scheduling block naming a zone nobody knows.
func schedulingComplaint(config store.AgentConfig) (string, bool) {
	zone := config.Scheduling.DefaultTimezone
	if zone == "" {
		return "", true
	}
	if _, err := scheduling.LoadZone(zone); err != nil {
		return fmt.Sprintf("scheduling.default_timezone %q is not an IANA timezone: use an IANA name, for example \"Europe/Amsterdam\"", quote.Value(zone)), false
	}
	return "", true
}

// AgentCalls is an agent's call tools.
type AgentCalls struct {
	EndCall  *EndCallSettings  `json:"end_call,omitempty" doc:"The tool that lets the agent end the call. The tool is off by default."`
	Press    *PressSettings    `json:"press,omitempty" doc:"The tool that lets the agent press keys on the call, for example to use a phone menu. The tool is on by default."`
	Keypad   *KeypadSettings   `json:"keypad,omitempty" doc:"The settings for the keys that a person on the phone presses. When enabled, the agent gets the keys as a message from that person. The keypad is off by default. The agent gets the keys the way it gets speech. The session and chat logs store them, so do not collect a secret such as a PIN by keypad."`
	Transfer *TransferSettings `json:"transfer,omitempty" doc:"The tool that lets the agent transfer the call to a person. The tool is on by default."`
}

func (*AgentCalls) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tools of an agent on a phone call: end the call, press keys, hear keys and transfer. A tool that you set replaces all stored settings of that tool, except that a transfer sent without sip_destinations keeps the stored SIP destinations."
	return schema
}

// EndCallSettings is the end_call tool.
type EndCallSettings struct {
	Enabled *bool  `json:"enabled,omitempty" doc:"If true, the agent gets the tool."`
	When    string `json:"when,omitempty" maxLength:"1000" doc:"The condition for the agent to end the call, in plain words."`
}

// PressSettings is the press tool.
type PressSettings struct {
	Enabled *bool `json:"enabled,omitempty" doc:"If true, the agent gets the tool. Defaults to true."`
}

// KeypadSettings is how the agent hears the keys pressed on the call. The model gets the keys as
// it gets speech, and the session and chat logs keep them.
type KeypadSettings struct {
	Enabled *bool   `json:"enabled,omitempty" doc:"If true, the agent hears the keys that a person on the phone presses. Defaults to false."`
	EndKey  *string `json:"end_key,omitempty" pattern:"^[#*]?$" patternDescription:"#, * or empty" doc:"The key that sends the keys pressed before it to the agent. Available values: \"#\", \"*\", \"\". The value \"\" means that only wait_ms sends them. Defaults to \"#\"."`
	WaitMs  *int    `json:"wait_ms,omitempty" minimum:"500" maximum:"10000" doc:"How long to wait, in milliseconds, after the last key. When the time has passed, the agent gets the keys pressed so far. Defaults to 2000."`
}

// TransferSettings is the transfer tool.
type TransferSettings struct {
	Enabled         *bool                     `json:"enabled,omitempty" doc:"If true, the agent gets the tool. Defaults to true."`
	Destinations    []TransferDestination     `json:"destinations,omitempty" maxItems:"20" doc:"The numbers that the agent can transfer the call to, each with a name. The names must be unique, also among sip_destinations. The router compares them without letter case and without spaces at the start and the end."`
	SipDestinations *[]SipTransferDestination `json:"sip_destinations,omitempty" maxItems:"20" doc:"The SIP addresses that the agent can transfer the call to, each with a name. The names must be unique, also among destinations. If you do not set it in an update, the stored SIP destinations do not change."`
}

// TransferDestination is a number the agent may transfer a call to.
type TransferDestination struct {
	Name   string `json:"name" minLength:"1" doc:"The name of the destination for the agent, for example Sales."`
	Number string `json:"number" pattern:"^\\+[1-9][0-9]{6,14}$" patternDescription:"an E.164 number, such as +15550001111" doc:"The phone number of the destination, in E.164 format."`
	When   string `json:"when,omitempty" maxLength:"1000" doc:"The condition for the agent to transfer the call to this destination, in plain words."`
	Warm   bool   `json:"warm,omitempty" doc:"If true, the agent tells the person who answers about the caller before it connects the call."`
}

// SipTransferDestination is a SIP address the agent may transfer a call to.
type SipTransferDestination struct {
	Name   string `json:"name" minLength:"1" doc:"The name of the destination for the agent, for example Support."`
	SipURI string `json:"sip_uri" minLength:"1" maxLength:"255" doc:"The SIP address of the destination, for example sips:queue@pbx.example.com. Use sips: for TLS. The host must be a name, not an IP address. Only a call on a Telnyx or Twilio number can transfer to it."`
	When   string `json:"when,omitempty" maxLength:"1000" doc:"The condition for the agent to transfer the call to this destination, in plain words."`
	Warm   bool   `json:"warm,omitempty" doc:"If true, the agent tells the person who answers about the caller before it connects the call."`
}

// toStoreCalls turns wire call tools into the stored ones.
func toStoreCalls(calls *AgentCalls) store.AgentCalls {
	return callsOr(store.AgentCalls{}, calls)
}

// callsOr writes the tools a caller sent over the stored ones, for an update or a sync: a
// tool left out keeps what is stored, a tool sent replaces its settings whole.
func callsOr(stored store.AgentCalls, calls *AgentCalls) store.AgentCalls {
	if calls == nil {
		return stored
	}
	if calls.EndCall != nil {
		stored.EndCall = &store.EndCallSettings{
			Enabled: calls.EndCall.Enabled != nil && *calls.EndCall.Enabled,
			When:    strings.TrimSpace(calls.EndCall.When),
		}
	}
	if calls.Press != nil {
		stored.Press = &store.PressSettings{Enabled: calls.Press.Enabled == nil || *calls.Press.Enabled}
	}
	if calls.Keypad != nil {
		keypad := &store.KeypadSettings{
			Enabled: calls.Keypad.Enabled != nil && *calls.Keypad.Enabled,
			EndKey:  store.DefaultKeypadEndKey,
			WaitMs:  store.DefaultKeypadWaitMs,
		}
		if calls.Keypad.EndKey != nil {
			keypad.EndKey = *calls.Keypad.EndKey
		}
		if calls.Keypad.WaitMs != nil {
			keypad.WaitMs = *calls.Keypad.WaitMs
		}
		stored.Keypad = keypad
	}
	if calls.Transfer != nil {
		transfer := &store.TransferSettings{Enabled: calls.Transfer.Enabled == nil || *calls.Transfer.Enabled}
		for _, destination := range calls.Transfer.Destinations {
			transfer.Destinations = append(transfer.Destinations, store.TransferDestination{
				Name:   strings.TrimSpace(destination.Name),
				Number: destination.Number,
				When:   strings.TrimSpace(destination.When),
				Warm:   destination.Warm,
			})
		}
		// A client that does not know sip_destinations sends transfer without it, and its save
		// must not delete the SIP destinations it never saw.
		if calls.Transfer.SipDestinations == nil && stored.Transfer != nil {
			transfer.SipDestinations = stored.Transfer.SipDestinations
		}
		for _, destination := range value(calls.Transfer.SipDestinations) {
			transfer.SipDestinations = append(transfer.SipDestinations, store.SipTransferDestination{
				Name:   strings.TrimSpace(destination.Name),
				SipURI: destination.SipURI,
				When:   strings.TrimSpace(destination.When),
				Warm:   destination.Warm,
			})
		}
		stored.Transfer = transfer
	}
	return stored
}

// renderedCalls renders every tool with its settings filled in, defaults included, so a
// client saving back what it read changes nothing.
func renderedCalls(stored store.AgentCalls) *AgentCalls {
	endCallOn, pressOn, transferOn := stored.EndCallOn(), stored.PressOn(), stored.TransferOn()
	keypad := store.KeypadSettings{EndKey: store.DefaultKeypadEndKey, WaitMs: store.DefaultKeypadWaitMs}
	if stored.Keypad != nil {
		keypad = *stored.Keypad
	}
	rendered := &AgentCalls{
		EndCall:  &EndCallSettings{Enabled: &endCallOn},
		Press:    &PressSettings{Enabled: &pressOn},
		Keypad:   &KeypadSettings{Enabled: &keypad.Enabled, EndKey: &keypad.EndKey, WaitMs: &keypad.WaitMs},
		Transfer: &TransferSettings{Enabled: &transferOn},
	}
	if stored.EndCall != nil {
		rendered.EndCall.When = stored.EndCall.When
	}
	if stored.Transfer != nil {
		for _, destination := range stored.Transfer.Destinations {
			rendered.Transfer.Destinations = append(rendered.Transfer.Destinations, TransferDestination(destination))
		}
		if len(stored.Transfer.SipDestinations) > 0 {
			sip := make([]SipTransferDestination, 0, len(stored.Transfer.SipDestinations))
			for _, destination := range stored.Transfer.SipDestinations {
				sip = append(sip, SipTransferDestination(destination))
			}
			rendered.Transfer.SipDestinations = &sip
		}
	}
	return rendered
}

// sipDestinationErrors refuses a SIP destination whose sip_uri a vendor must not dial.
func sipDestinationErrors(calls *AgentCalls) field.Errors {
	if calls == nil || calls.Transfer == nil {
		return nil
	}
	var errs field.Errors
	for i, destination := range value(calls.Transfer.SipDestinations) {
		if problem := sipuri.Problem(destination.SipURI); problem != "" {
			errs = append(errs, *field.Invalid(fmt.Sprintf("calls.transfer.sip_destinations[%d].sip_uri", i), problem, destination.SipURI))
		}
	}
	return errs
}

// callsComplaint refuses what the schema cannot check on its own: a name that is blank
// once trimmed, and a name another destination already has. The schema counts the raw
// when, which is never shorter than the trimmed one.
func callsComplaint(calls store.AgentCalls) (string, bool) {
	if calls.Transfer == nil {
		return "", true
	}
	// The agent picks a destination by name from both lists, so a name is unique across them.
	seen := map[string]bool{}
	named := func(at, name string) (string, bool) {
		if name == "" {
			return at + ".name must not be empty", false
		}
		key := strings.ToLower(name)
		if seen[key] {
			return fmt.Sprintf("%s.name %q is already the name of another destination", at, quote.Value(name)), false
		}
		seen[key] = true
		return "", true
	}
	for i, destination := range calls.Transfer.Destinations {
		if complaint, ok := named(fmt.Sprintf("calls.transfer.destinations[%d]", i), destination.Name); !ok {
			return complaint, false
		}
	}
	for i, destination := range calls.Transfer.SipDestinations {
		if complaint, ok := named(fmt.Sprintf("calls.transfer.sip_destinations[%d]", i), destination.Name); !ok {
			return complaint, false
		}
	}
	return "", true
}

// testCopyOf is the config that a new test copy (store.DraftOfTag) copies, if it is one of the
// customer's. The dashboard tests the unsaved changes of an agent on a copy that it creates
// with the stored values of the agent, so a rule that lets a stored value through on an
// update lets it through on the copy too.
func (s *Server) testCopyOf(ctx context.Context, customerID string, tags map[string]string) (store.AgentConfig, error) {
	id := tags[store.DraftOfTag]
	if id == "" {
		return store.AgentConfig{}, nil
	}
	copied, err := s.store.AgentConfigs.Get(ctx, customerID, id)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return store.AgentConfig{}, nil
	}
	return copied, err
}

// tagsRefusal refuses tags that every session of the agent would refuse as it starts
// (routing.Tags.Validate in session.Spec.Normalize). A tag the config already held with the same
// value is let through, as is a count over the limit but no higher than the count it had, so a
// config stored before the rule can still be saved (a sync warns: tagsWarning).
func tagsRefusal(tags, prior map[string]string) (APIError, bool) {
	changed := routing.Tags{}
	for key, value := range tags {
		if held, kept := prior[key]; !kept || held != value {
			changed[key] = value
		}
	}
	// Each changed tag is checked alone, so the count is checked only when it grew.
	var err error
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		if err = (routing.Tags{key: changed[key]}).Validate(); err != nil {
			break
		}
	}
	if err == nil && len(tags) > routing.TagLimit && len(tags) > len(prior) {
		err = routing.Tags(tags).Validate()
	}
	if err == nil {
		return APIError{}, false
	}
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: "tags: " + err.Error()}.
		WithExceptionFields(map[string]string{"tags": err.Error()}), true
}

// tagsWarning is what a sync says about tags that tagsRefusal let through and a session refuses.
func tagsWarning(tags map[string]string) []string {
	if err := routing.Tags(tags).Validate(); err != nil {
		return []string{"tags: " + err.Error() + ": a session of the agent cannot start until you change the tags"}
	}
	return nil
}

// grantsNothing is a binding that gives the agent nothing: no tools, no tool_patterns, no events
// and no sandbox access.
func grantsNothing(binding store.ConnectorBinding) bool {
	return len(binding.Tools) == 0 && (binding.ToolPatterns == nil || len(*binding.ToolPatterns) == 0) &&
		len(binding.Events) == 0 && !binding.Sandbox
}

// toollessBindingRefusal refuses a new or changed connector binding that grants nothing. A
// binding of a connector that answers messages (a channel) grants no tools on purpose: it is
// how the agent answers on that line. A binding the config already held under the same name and
// connector, granting nothing too, is let through. err is a store failure.
func (s *Server) toollessBindingRefusal(ctx context.Context, customerID string, bindings, prior []store.ConnectorBinding) (APIError, bool, error) {
	for index, binding := range bindings {
		if !grantsNothing(binding) || slices.ContainsFunc(prior, func(held store.ConnectorBinding) bool {
			return held.Name == binding.Name && held.ConnectorID == binding.ConnectorID && grantsNothing(held)
		}) {
			continue
		}
		definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, binding.ConnectorID)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			continue // unboundConnectors refuses it
		}
		if err != nil {
			return APIError{}, false, err
		}
		if definition.Manifest.IsChannel() {
			continue
		}
		const rule = "must not be empty: set tools or tool_patterns"
		return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
			Message: fmt.Sprintf("the connector binding %q allows no tools: set tools or tool_patterns", quote.Value(binding.Name))}.
			WithExceptionFields(map[string]string{toolsField(index): rule}), true, nil
	}
	return APIError{}, false, nil
}

// teamTagComplaint refuses a team tag that cannot be a team's name, since the tag is the team
// the agent's sessions are counted under (session.TeamTag). One the config already held is let
// through, so a config saved before the tag was a team can still be changed in other ways.
func teamTagComplaint(tags, prior map[string]string) (string, bool) {
	team, tagged := tags[session.TeamTag]
	if !tagged || team == prior[session.TeamTag] || usage.CheckTeam(strings.TrimSpace(team)) == nil {
		return "", true
	}
	return fmt.Sprintf("tags.%s %q is not a correct team name: use 1 to %d letters, digits, _, . and -",
		session.TeamTag, quote.Value(team), usage.MaxTeamLength), false
}

// AgentConnectorBinding is a connector whose tools an agent config may call, under an alias.
//
// The alias pattern is the prototype's connectorAliasPattern (internal/api/connectors.go:54 on
// codex/connector-support at cf62af0d), which gives no reason for the length of 63; that is
// unverified. A trailing _ is refused because the offered name would not split back: alias a_
// and tool search are offered as a___search, and a cut at the first aliasSeparator reads alias
// a and tool _search. A config holds at most 64 bindings (the maxItems on each connectors
// field), the cap visible_tools already has, and 128 tools is the most OpenAI documents taking
// in one request. tool_patterns has that same 128, and a session offers at most that many
// matches. Neither was measured for connectors, so both are unverified. The 30000 ms ceiling is the prototype's
// (internal/api/connectors.go:1176 at cf62af0d), and nothing there says why 30 seconds; it is
// unverified.
type AgentConnectorBinding struct {
	Name            string                   `json:"name" pattern:"^[a-z]([a-z0-9_-]{0,61}[a-z0-9-])?$" doc:"The alias of the binding. It must be unique in the config, must not contain __ and must not end with _. The model gets each tool as <name>__<tool>."`
	ConnectorId     string                   `json:"connector_id" doc:"The ID of a connector that the app can see. It is a built-in connector or one of your custom connectors, whose ID starts with custom_."`
	Connection      AgentConnectorSelection  `json:"connection"`
	Tools           []ConnectorToolGrant     `json:"tools" maxItems:"128" nullable:"false" doc:"The tools that the binding allows. The tool names must be unique. If you set tool_patterns, the list must be empty. The list must not be empty unless the binding has tool_patterns, events or sandbox, or the connector is a channel."`
	ToolPatterns    *[]string                `json:"tool_patterns,omitempty" minItems:"1" maxItems:"128" doc:"The names or glob patterns of the tools that the binding allows, for example search or linear_*. If you set it, tools must be empty. The first session of a connection pins the schema digest of each matching tool. A later session gets the tool only while the digest is the same."`
	Required        *bool                    `json:"required,omitempty" default:"false" doc:"If true, a session fails if it cannot open the connector."`
	TimeoutMs       *int                     `json:"timeout_ms,omitempty" minimum:"1" maximum:"30000" doc:"The maximum duration of one tool call, in milliseconds. By default, the session sets the limit."`
	Events          *[]ConnectorBindingEvent `json:"events,omitempty" maxItems:"32" doc:"The MCP events that the fixed connection of the binding subscribes to. Each event opens a text conversation of the config. Only a fixed binding can have events."`
	Policy          *ConnectorBindingPolicy  `json:"policy,omitempty" doc:"How the tool calls of the binding behave during speech and interruptions. By default, an interrupted call continues, and the model gets its result in a later message. Without pre_speech, the model writes its own short line while the call runs."`
	Sandbox         bool                     `json:"sandbox,omitempty" doc:"If true, code in the sandbox of the session can call the API of the connector with the connection of the binding. The sandbox gets the environment variable of the sandbox block of the connector with a placeholder. It puts in the credential only in a request to a host of that block. The agent config must set sandbox, the connector must have a sandbox block, and require_approval must be empty. Two sandbox bindings must not have connectors with the same environment variable."`
	Loading         *ToolLoading             `json:"loading,omitempty" doc:"How the router gives the tools of the binding to the model."`
	OutputRetention *string                  `json:"output_retention,omitempty" pattern:"^(|none|[1-9][0-9]*[hd])$" patternDescription:"none, a number of hours such as 12h, or a number of days such as 30d" example:"30d" doc:"How long the sessions of the agent store the arguments, results and error texts of the tools of this binding. It has the same values as output_retention of a tool group. By default, the router stores them as long as the session."`
	RequireApproval []string                 `json:"require_approval,omitempty" maxItems:"128" nullable:"false" doc:"The names or glob patterns of the tools of the binding that a person must approve for each call, for example create_issue or delete_*. The session user approves with tool_approval on the session socket. In a channel of a chat_channels type, the writer of the message that the reply answers approves. Each entry must match a tool of the binding. If sandbox is true, the list must be empty."`
	Templates       []WhatsAppTemplate       `json:"templates,omitempty" maxItems:"32" nullable:"false" doc:"The approved WhatsApp message templates that the agent can send through this binding. The agent sends only utility templates, not marketing or other categories. The binding must be a fixed binding of the whatsapp connector, and its connection must have a waba_id. By default, the agent sends no template."`
}

// WhatsAppTemplate is one approved WhatsApp message template a binding allows. Meta's rules are at
// https://developers.facebook.com/docs/whatsapp/business-management-api/message-templates: a name
// is at most 512 lowercase letters, digits and underscores, and a language code is two or three
// lowercase letters with an optional region, such as en, fil or en_US.
//
// A binding lists at most 32 templates, since the agent is shown every template it may send and a
// long list makes every turn's prompt longer. Meta allows 250 per account (6,000 once the business
// is verified), so the 32 is our own choice and was not measured.
type WhatsAppTemplate struct {
	Name     string `json:"name" maxLength:"512" pattern:"^[a-z0-9_]+$" patternDescription:"lowercase letters, digits and _, such as appointment_reminder" doc:"The name of the template in WhatsApp Manager, such as appointment_reminder."`
	Language string `json:"language" pattern:"^[a-z]{2,3}(_[A-Z]{2})?$" patternDescription:"a language code such as en or en_US" doc:"The language code of the template's approved translation, such as en_US."`
}

func (*WhatsAppTemplate) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An approved WhatsApp message template, by its name and language."
	return schema
}

// ConnectorBindingPolicy is a binding's policy envelope, read back as it was written.
type ConnectorBindingPolicy struct {
	PreSpeech   *string               `json:"pre_speech,omitempty" minLength:"1" doc:"The text that the agent says while a tool of the binding runs, for example \"Let me pull up your calendar.\". It replaces the phrase that the agent selects when the model calls the tool with no words. A voice session that uses tts says it. Each session sends it in tool_started."`
	OnInterrupt *ConnectorOnInterrupt `json:"on_interrupt,omitempty" doc:"The behavior of a tool call that runs when the turn is interrupted. By default, the call continues, and the model gets its result in a later message. The model can drop the call. An interrupt from the API or the socket stops every call."`
	Cancellable *bool                 `json:"cancellable,omitempty" doc:"If true, the router tells the provider to stop a call that the session no longer waits for. Set it to false for a tool that is not safe to stop, for example a payment. It has no effect if on_interrupt is wait. Defaults to true."`
}

func (*ConnectorBindingPolicy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How the tool calls of a binding behave during speech and interruptions."
	return schema
}

// ConnectorOnInterrupt is what an interruption does to a binding's call in flight.
type ConnectorOnInterrupt string

const (
	ConnectorOnInterruptCancel ConnectorOnInterrupt = store.InterruptCancel
	ConnectorOnInterruptWait   ConnectorOnInterrupt = store.InterruptWait
)

func (ConnectorOnInterrupt) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorOnInterrupt", "With cancel, the router stops the wait for the call "+
		"when the turn is interrupted. It tells the provider to stop the call if cancellable is true. With wait, the "+
		"router lets the call finish, up to the timeout of the binding, and adds its result to the conversation for "+
		"the next turn.",
		string(ConnectorOnInterruptCancel), string(ConnectorOnInterruptWait))
}

// ConnectorBindingEvent is one MCP event a binding subscribes to on its connection's server.
// The cap of 32 on a binding's events, the maxItems on its Events field, is a choice that is unverified.
type ConnectorBindingEvent struct {
	Event        string          `json:"event" minLength:"1" doc:"The name of the event in events/list of the server, for example issue.created."`
	Arguments    *map[string]any `json:"arguments,omitempty" doc:"The filters of the event. The inputSchema of the event describes them."`
	Instructions *string         `json:"instructions,omitempty" doc:"What the agent does with the event. The router adds it to the instructions of the conversation."`
}

func (*ConnectorBindingEvent) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An MCP event that a binding subscribes to on its fixed connection. Each event opens " +
		"a text conversation of the config, with the data of the event as the first message."
	return schema
}

func (*AgentConnectorBinding) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector whose tools an agent config can use, under an alias. The binding allows " +
		"the tools in tools, each pinned to a schema digest, or the tools that match tool_patterns. " +
		"For a tool in require_approval, if nobody can approve, the router refuses the call at once. " +
		"Nobody can approve in an incognito session or in a session for an MCP event. " +
		"If a person declines or does not answer in 10 minutes, the router does not send the call."
	return schema
}

// AgentConnectorSelection is which connection a binding's tools are called through.
type AgentConnectorSelection struct {
	Type         AgentConnectorSelectionType `json:"type"`
	ConnectionId *string                     `json:"connection_id,omitempty" doc:"The ID of the connection. If type is fixed, you must set it. If type is session, you must not set it."`
}

func (*AgentConnectorSelection) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The connection that the tools of a binding use."
	return schema
}

// AgentConnectorSelectionType is whether a binding's connection is fixed or picked per session.
type AgentConnectorSelectionType string

const (
	AgentConnectorSelectionTypeFixed   AgentConnectorSelectionType = "fixed"
	AgentConnectorSelectionTypeSession AgentConnectorSelectionType = "session"
)

func (AgentConnectorSelectionType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AgentConnectorSelectionType", "With fixed, the router uses the connection of the "+
		"app in connection_id for all sessions. With session, the router uses a connection of the verified end user "+
		"of the session. "+
		"The end user selects the connection when the session starts. If the user selects none, the session uses the only "+
		"connection of the user to the connector. A session that the router opens for an MCP event has "+
		"no end user. For a WhatsApp or SMS message, the end user is the sender (phone:+E164) or the user that "+
		"the number is linked to. A new or changed binding is refused when the owners of its connector do not "+
		"include the owner its type needs: app for fixed, user for session. For example, a binding to a built-in "+
		"connector with channel true must be fixed, and a binding to slack must be session.",
		string(AgentConnectorSelectionTypeFixed), string(AgentConnectorSelectionTypeSession))
}

// ConnectorToolGrant is one tool a binding allows. The digest is a SHA-256, 32 bytes in
// lowercase hex, which is what the prototype took of a tool's name, description and input
// schema (ToolSchemaDigest, internal/mcp/mcp.go:172-184 at cf62af0d) and checked a grant's
// digest against (connectorToolDigestPattern, internal/api/connectors.go:56).
//
// A session binding may leave the digest out (Kanat's decision of 2026-10-08, AI-816): its
// connection is each person's own, and a provider may write the person into a tool's
// description, as Slack does with the signed-in user's id, so no one digest fits everyone.
// The session that first opens a connection pins the digest it lists then
// (session.Manager.pinGrants, store.ConnectorToolPin).
type ConnectorToolGrant struct {
	Name         string `json:"name" minLength:"1" doc:"The name of the tool in the connector."`
	SchemaDigest string `json:"schema_digest,omitempty" pattern:"^[a-f0-9]{64}$" doc:"The SHA-256 of the name, description and input schema of the tool. If the schema changes, the agent no longer gets the tool. Save the config again with the new digest. Stream's approval of a new schema does not give the tool back while you set the digest here. You must set it in a fixed binding. In a session binding, by default, the first session of each connection pins the current digest."`
}

func (*ConnectorToolGrant) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A tool that a binding allows."
	return schema
}

func (*AgentConfigRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["visible_tools"].Items.MaxLength = itemLimit(128)
	return schema
}

type listSkillsRequest struct {
	ConfigId optionalParam[string] `query:"config_id" doc:"The ID of the agent config whose skills to list. By default, the list has all your skills."`
}

type listSkillsResponse struct {
	Body []Skill `nullable:"false"`
}

type createSkillRequest struct {
	Body SkillRequest
}

type createSkillResponse struct {
	Body Skill
}

type getSkillRequest struct {
	Id string `path:"id" doc:"The ID of the skill."`
}

type getSkillResponse struct {
	Body Skill
}

type updateSkillRequest struct {
	Id   string `path:"id" doc:"The ID of the skill."`
	Body SkillRequest
}

type updateSkillResponse struct {
	Body Skill
}

type deleteSkillRequest struct {
	Id string `path:"id" doc:"The ID of the skill."`
}

// AgentChatChannel is one Stream Chat channel type an agent config answers in
// (store.ChatChannel).
type AgentChatChannel struct {
	// The pattern is the type part of a cid as Stream Chat checks it, [\w-]+ (GetStream/chat
	// monolith/internal/validator/registry.go, ValidChannelCIDRe). 64 is a choice: the length
	// Stream Chat allows a channel id.
	Type   string             `json:"type" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9_-]+$" patternDescription:"letters, digits, _ and -" example:"callouts" doc:"The name of the channel type: the part of the channel cid before the colon. The agent does not answer in a type whose grants let a user, a channel member, a guest or an anonymous user create, change, delete or join a channel. The same is true for grants that let a user, a guest or an anonymous user read a channel that they are not a member of."`
	Answer *ChatChannelAnswer `json:"answer,omitempty"`
}

// ChatChannelAnswer is which messages in a channel of a type an agent config names are answered.
type ChatChannelAnswer string

func (ChatChannelAnswer) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ChatChannelAnswer",
		"The messages that the agent answers in a channel of the type. With always, the agent answers all "+
			"messages. With mentioned, the agent answers only a message that mentions it: mentioned_users contains the config ID, or the text contains @ "+
			"followed by the config ID or the config name. The agent does not answer other messages. It uses them as "+
			"context for the next answer. Defaults to always.",
		store.ChatChannelAnswerAlways, store.ChatChannelAnswerMentioned)
}

// chatChannelsComplaint reports what is wrong with a config's chat_channels that their schema
// cannot say: the agent type, which every config answers in already, and a type named twice.
func chatChannelsComplaint(channels *[]AgentChatChannel) (string, bool) {
	if channels == nil {
		return "", true
	}
	seen := map[string]bool{}
	for i, channel := range *channels {
		at := fmt.Sprintf("chat_channels[%d].type", i)
		if channel.Type == streamapp.AgentChannelType {
			return fmt.Sprintf("%s must not be %q", at, streamapp.AgentChannelType), false
		}
		if seen[channel.Type] {
			return fmt.Sprintf("%s %q is already in chat_channels", at, quote.Value(channel.Type)), false
		}
		seen[channel.Type] = true
	}
	return "", true
}

// toStoreChatChannels is the chat_channels a request names, as they are stored. None is nil.
func toStoreChatChannels(channels *[]AgentChatChannel) []store.ChatChannel {
	if channels == nil {
		return nil
	}
	var stored []store.ChatChannel
	for _, channel := range *channels {
		stored = append(stored, store.ChatChannel{Type: channel.Type, Answer: string(value(channel.Answer))})
	}
	return stored
}
