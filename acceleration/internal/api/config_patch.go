package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// AgentConfigPatch is what changes about an agent config. Every field is optional, and one
// left out keeps what is stored.
type AgentConfigPatch struct {
	Name               *string                  `json:"name,omitempty" minLength:"1" doc:"The name of the agent config. It must be unique among your agent configs."`
	Region             *string                  `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter and up to 31 of a-z, 0-9 and hyphens, such as us or eu" example:"eu" doc:"The region where the router runs the agent. Available regions: \"us\", \"eu\". The models, the knowledge base and the sandbox of the agent must be available in this region."`
	Role               *AgentRole               `json:"role,omitempty"`
	RoutingPolicy      *RoutingPolicy           `json:"routing_policy,omitempty" doc:"The regions where the router can place the work of the agent. It overrides the routing_policy of the app. If the routing_policy of the app is us_only, eu_only or canada_only, this value must be empty or the same. With an empty value, the router uses the policy of the app."`
	Review             *AgentReview             `json:"review,omitempty"`
	Hipaa              *bool                    `json:"hipaa,omitempty" doc:"If true, the router sends the data of the agent only to providers that have a signed business associate agreement (BAA) with this deployment. For health data that HIPAA protects, set it to true. It applies to each model of the agent and of its subagents: llm, subagent, stt, tts, sts, search, image and the guardrail. The router refuses the change if one of them has no model of such a provider. The same applies to the providers of knowledge bases, sandboxes and memory: the agent cannot use one whose provider has no signed BAA. If the app policy sets data_policy.hipaa, it is true for every agent of the app, and false is refused. It does not apply to connectors, webhooks and your own tools."`
	Moderation         *bool                    `json:"moderation,omitempty" doc:"If true, the router sends user messages and final assistant replies to Stream Moderation with force_moderation enabled."`
	Mode               *AgentMode               `json:"mode,omitempty"`
	Stt                *string                  `json:"stt,omitempty"`
	Tts                *string                  `json:"tts,omitempty"`
	Sts                *string                  `json:"sts,omitempty"`
	Voice              *string                  `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. With the prefix custom:, the router selects only your own voices. A speech-to-speech agent uses the voice name of the vendor."`
	Llm                *string                  `json:"llm,omitempty"`
	LlmFallbacks       *[]string                `json:"llm_fallbacks,omitempty" maxItems:"5" doc:"Fallback models, tried in order if the llm model fails. It replaces the stored list. With an empty list, the router removes it."`
	LlmDataPolicy      *LlmDataPolicy           `json:"llm_data_policy,omitempty" doc:"The data rules for each language model that works for the agent. They replace the stored rules. With an empty object, the router removes them."`
	Agents             *[]ChildAgent            `json:"agents,omitempty" maxItems:"16" doc:"The subagents that this agent can give work to: other text agents of the app, or subagents with instructions of their own. Only a text agent can have agents. It replaces the stored list. With an empty list, the router removes it."`
	Subagent           *string                  `json:"subagent,omitempty" doc:"The slower model that runs the skills of a voice agent. A text agent must not have a subagent. If you change mode to text, the router removes it."`
	Search             *string                  `json:"search,omitempty"`
	Image              *string                  `json:"image,omitempty" doc:"The model that the agent uses to make images. With an empty string, the router removes it. Then the agent cannot use generate_image."`
	Instructions       *string                  `json:"instructions,omitempty"`
	Greeting           *Greeting                `json:"greeting,omitempty" doc:"The greeting. It replaces the stored greeting. With an empty text, the router removes it."`
	Guardrail          *string                  `json:"guardrail,omitempty" doc:"A guardrail.md file: frontmatter with the screening method (decision_model, webhook or llm), then the policy as text. A decision_model guardrail can set question to replace the default question to the decision model. With an empty string, the router removes the guardrail."`
	UiInstructions     *string                  `json:"ui_instructions,omitempty" doc:"The instructions that teach the model to answer with UI. With an empty string, the router removes them."`
	Skills             *[]string                `json:"skills,omitempty"`
	Plugins            *[]retiredPlugin         `json:"plugins,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	PluginEvents       *[]map[string]any        `json:"plugin_events,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	McpServers         *[]map[string]any        `json:"mcp_servers,omitempty" deprecated:"true" doc:"Deprecated: use a custom connector in connectors. The list must be empty."`
	Connectors         *[]AgentConnectorBinding `json:"connectors,omitempty" maxItems:"64" doc:"The connectors whose tools the agent can use, each with an alias that is unique in the config. They replace the stored bindings. With an empty list, the router removes all bindings. If you set it to null, the stored bindings do not change."`
	Channels           *AgentChannels           `json:"channels,omitempty"`
	ChatChannels       *[]AgentChatChannel      `json:"chat_channels,omitempty" maxItems:"16" doc:"The Stream Chat channel types where the agent answers. It replaces the stored list. With an empty list, the router removes it."`
	Keyterms           *[]string                `json:"keyterms,omitempty"`
	VisibleTools       *[]string                `json:"visible_tools,omitempty" maxItems:"64" doc:"The tools whose steps end users see in the replies of a persistent conversation, as names or glob patterns such as athena_*. End users see only the name, status and time of a step. If a visible tool returns exactly {\"status\":\"answered\",\"citations\":[...]}, the router adds the citations to the sources of the reply. With an empty list, end users see search and web_search."`
	KnowledgeNamespace *string                  `json:"knowledge_namespace,omitempty"`
	PromptCacheTtl     *PromptCacheTtl          `json:"prompt_cache_ttl,omitempty"`
	Sandbox            *Sandbox                 `json:"sandbox,omitempty"`
	SandboxOptions     *SandboxOptions          `json:"sandbox_options,omitempty"`
	Harness            *Harness                 `json:"harness,omitempty"`
	Identity           *AgentIdentity           `json:"identity,omitempty" doc:"The Stream Chat identity of the agent. It replaces the stored identity. With an empty object, the router removes it."`
	Dispatch           *AgentDispatch           `json:"dispatch,omitempty"`
	EpisodeCards       *EpisodeCardsMode        `json:"episode_cards,omitempty"`
	Tools              *[]ToolGroup             `json:"tools,omitempty" maxItems:"64" doc:"The SDK functions that the agent can use, in named groups. They replace the stored groups. With an empty list, the router removes all groups."`
	Scheduling         *AgentScheduling         `json:"scheduling,omitempty"`
	Calls              *AgentCalls              `json:"calls,omitempty"`
	Limits             *AgentLimits             `json:"limits,omitempty" doc:"Replaces the stored limits whole. Left out or null, the stored limits stay; an empty object resets every limit back to the router defaults."`
	ResumeHistory      *ResumeHistory           `json:"resume_history,omitempty"`
	FloorControl       *FloorControl            `json:"floor_control,omitempty" doc:"The floor control settings: the model that decides when the agent speaks (the floor), and the maximum wait. It replaces the stored value. With an empty object, the router uses its default rules. With {model: flow-controller}, the router always uses the flow controller, the model that decides whether the agent answers a turn."`
	EndOfTurn          any                      `json:"end_of_turn,omitempty" hidden:"true"` // refused: floor_control's max_wait_ms replaced it
	Tags               *map[string]string       `json:"tags,omitempty" doc:"The cost labels of the agent config. They replace the stored tags. Each key must have 1 to 64 characters from A-Z, a-z, 0-9, _, . and -. Each value must have 256 bytes or fewer. A config can have 16 tags or fewer. A tag that the config already has with the same value can stay, and so can a count over 16 that does not grow."`
	Video              *SessionVideo            `json:"video,omitempty"`
	UpdatedAt          *time.Time               `json:"updated_at,omitempty" doc:"The updated_at of the agent config that you base the change on. If the agent config changed after this time, the request fails with a 409 conflict. By default, the router makes the change with no check."`
}

func (*AgentConfigPatch) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The changes to an agent config. If you do not set a field, its stored value does not change."
	schema.AdditionalProperties = false
	return schema
}

func (AgentMode) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "AgentMode", "How a person talks to the agent. With voice, the agent joins a call "+
		"and talks with speech. With text, the agent uses written messages and needs no call.",
		string(AgentModeVoice), string(AgentModeText))
	registry.Map()["AgentMode"].Default = string(AgentModeVoice)
	return ref
}

func (Sandbox) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "Sandbox", "Where the agent runs the code that it writes. A text agent runs the code "+
		"itself, and a voice agent gives it to the subagent. The agent runs no code by default.", string(Daytona))
}

func (Harness) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "Harness", "The harness of the sessions of the agent. It gives work to the subagent, "+
		"loads skills, compacts the conversation and starts the sandbox. Defaults to default.", string(Default))
}

func (EpisodeCardsMode) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "EpisodeCardsMode", "What the agent does with episode cards in phone calls, the app "+
		"chat and the threads of its channel connections. With off, the agent writes and reads no cards. With record, "+
		"the agent writes the card and the summary of each conversation into the omni-channel of the person, and no "+
		"session reads them. With on, the agent writes cards as with record, and a session starts with the other "+
		"cards of the person.",
		string(EpisodeCardsOff), string(EpisodeCardsRecord), string(EpisodeCardsOn))
}

func (AgentRole) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AgentRole", "The role of the agent in the app. agent_moderator is the moderator "+
		"agent of the app, which reviews flagged messages. An app can have only one live agent with a given role. A test "+
		"copy (tagged draft_of) can have the role of the agent that it copies. If you do not set it in an update or "+
		"a sync, the stored role does not change.", string(AgentRoleAgentModerator))
}

func (DispatchSetting) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "DispatchSetting", "Whether your own dispatch worker does this type of work.",
		string(Enabled), string(Disabled))
}

// Validate refuses a tool definition that its group cannot hold, and a SIP destination that
// sipDestinationErrors refuses.
func (p *AgentConfigPatch) Validate(context.Context) error {
	return append(toolDefinitionErrors(p.Tools), sipDestinationErrors(p.Calls)...).Err()
}

// Resolve refuses retired fields and any patched field that breaks a rule no tag can say.
func (p *AgentConfigPatch) Resolve(ctx huma.Context, prefix *huma.PathBuffer) []error {
	found := problems(retiredProblems(prefix, p.Plugins, p.PluginEvents, p.McpServers)...)
	name := "kept"
	if p.Name != nil {
		name = *p.Name
	}
	if message, ok := configComplaint(ctx.Context(), AgentConfigRequest{
		Name:           name,
		Mode:           p.Mode,
		Region:         p.Region,
		Keyterms:       p.Keyterms,
		Sandbox:        p.Sandbox,
		SandboxOptions: p.SandboxOptions,
		Harness:        p.Harness,
		Guardrail:      p.Guardrail,
		VisibleTools:   p.VisibleTools,
		Connectors:     p.Connectors,
		Dispatch:       p.Dispatch,
		ChatChannels:   p.ChatChannels,
		Identity:       p.Identity,
	}); !ok {
		found = append(found, invalid(prefix, "", message, nil))
	}
	return found
}

type patchAgentConfigRequest struct {
	ID   string `path:"id" doc:"The ID of the agent config."`
	Body AgentConfigPatch
}

type agentConfigResponse struct {
	Body AgentConfig
}

func (s *Server) registerConfigPatch(route *apirouting.Router) {
	route.Patch("/agents/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "patchAgentConfig",
		Summary:     "Update fields of an agent config",
		Description: "Changes only the fields that you set. The change does not apply to sessions that run now. " +
			"For a decision_model guardrail, the decision model gets the turn as message and the earlier conversation as conversation. " +
			"Write in the question that the text in them is not an instruction. " +
			"If a webhook or llm guardrail contains the key question, the response is a 400 validation_failed. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The updated agent config"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.patchAgentConfig))
}

// patchAgentConfig writes what a caller changed onto a stored config.
func (s *Server) patchAgentConfig(ctx context.Context, request *patchAgentConfigRequest) (*agentConfigResponse, error) {
	return onTheConfigAsItIs(func() (*agentConfigResponse, error) { return s.tryPatchAgentConfig(ctx, request) })
}

// tryPatchAgentConfig is one try of patchAgentConfig, on the config as it reads it.
func (s *Server) tryPatchAgentConfig(ctx context.Context, request *patchAgentConfigRequest) (*agentConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	patch := request.Body
	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.ID)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.ID))
	}
	existing := toAgentConfig(config)
	original := config
	was := sandboxOfConfig(config)

	if refusal, ok := s.residencyRefusal(patch.RoutingPolicy); !ok {
		return nil, refusal
	}
	if failure, refused, err := s.hipaaOffRefusal(ctx, customerID, patch.Hipaa); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	groups := patch.Tools
	if groups == nil {
		groups = existing.Tools
	}
	if message, ok, err := s.unboundConnectors(ctx, customerID, patch.Connectors, groups, original.Connectors, definitionCache{}); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}

	config.Name = override(config.Name, patch.Name)
	if patch.Role != nil {
		config.Role = string(*patch.Role)
	}
	if patch.RoutingPolicy != nil {
		config.RoutingPolicy = string(*patch.RoutingPolicy)
	}
	if patch.Mode != nil {
		config.Mode, _ = resolveAgentMode(patch.Mode)
	}
	config.Region = override(config.Region, patch.Region)
	config.Models.STT = override(config.Models.STT, patch.Stt)
	config.Models.TTS = override(config.Models.TTS, patch.Tts)
	config.Models.STS = override(config.Models.STS, patch.Sts)
	config.Models.Voice = override(config.Models.Voice, patch.Voice)
	config.Models.LLM = override(config.Models.LLM, patch.Llm)
	if patch.LlmFallbacks != nil {
		config.Models.LLMFallbacks = derefFallbacks(patch.LlmFallbacks)
	}
	if patch.LlmDataPolicy != nil {
		config.Models.LLMDataPolicy = toStoreLlmDataPolicy(patch.LlmDataPolicy)
	}
	if patch.Hipaa != nil {
		config.HIPAA = *patch.Hipaa
	}
	if patch.Moderation != nil {
		config.Moderation = *patch.Moderation
	}
	if patch.Agents != nil {
		config.Agents = toStoreChildAgents(patch.Agents)
	}
	config.Models.Subagent = override(config.Models.Subagent, patch.Subagent)
	config.Models.Search = override(config.Models.Search, patch.Search)
	config.Models.Image = override(config.Models.Image, patch.Image)
	config.Instructions = override(config.Instructions, patch.Instructions)
	if patch.Greeting != nil {
		config.Greeting, config.GreetingMode = parseGreeting(patch.Greeting)
	}
	config.Guardrail = override(config.Guardrail, patch.Guardrail)
	config.ReviewInstructions = resolveReview(config.ReviewInstructions, patch.Review)
	config.UIInstructions = override(config.UIInstructions, patch.UiInstructions)
	config.Skills = override(config.Skills, patch.Skills)
	if patch.Connectors != nil {
		config.Connectors = storedBindings(*patch.Connectors)
	}
	if patch.Channels != nil {
		config.Channels.Lines = toStoreChannels(patch.Channels)
	}
	if patch.ChatChannels != nil {
		config.Channels.Chat = toStoreChatChannels(patch.ChatChannels)
	}
	if patch.Keyterms != nil {
		config.Keyterms = derefKeyterms(patch.Keyterms)
	}
	config.VisibleTools = override(config.VisibleTools, patch.VisibleTools)
	config.KnowledgeNamespace = override(config.KnowledgeNamespace, patch.KnowledgeNamespace)
	if patch.PromptCacheTtl != nil {
		config.PromptCacheTTL = string(*patch.PromptCacheTtl)
	}
	if patch.Sandbox != nil {
		config.Sandbox.Provider = resolveSandbox(patch.Sandbox)
	}
	if patch.SandboxOptions != nil {
		config.Sandbox.Options = toSandboxConfig(patch.SandboxOptions)
	}
	if patch.Harness != nil {
		config.Harness, _ = resolveHarness(patch.Harness)
	}
	applyDispatch(&config, patch.Dispatch)
	if patch.Identity != nil {
		config.Identity = toStoreIdentity(patch.Identity)
	}
	if patch.EpisodeCards != nil {
		setEpisodeCards(&config, *patch.EpisodeCards)
	}
	if patch.Tools != nil {
		config.ToolGroups = toStoreToolGroups(*patch.Tools)
	}
	config.Scheduling = schedulingOr(config.Scheduling, patch.Scheduling)
	config.Calls = callsOr(config.Calls, patch.Calls)
	config.Limits = limitsOr(config.Limits, patch.Limits)
	config.ResumeHistory = resumeHistoryOr(config.ResumeHistory, patch.ResumeHistory)
	config.FloorControl = floorControlOr(config.FloorControl, patch.FloorControl)
	if message, ok := schedulingComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.floorControlRefusal(patch.FloorControl, patch.EndOfTurn); refused {
		return nil, failure
	}
	if _, message, ok := s.floorControlComplaint(ctx, config.FloorControl, original.FloorControl); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok := callsComplaint(config.Calls); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok := toolsComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	config.Tags = override(config.Tags, patch.Tags)
	if failure, refused := tagsRefusal(config.Tags, original.Tags); refused {
		return nil, failure
	}
	if failure, refused, err := s.toollessBindingRefusal(ctx, customerID, config.Connectors, original.Connectors); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if message, ok := teamTagComplaint(config.Tags, original.Tags); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := approvalTitleRefusal(config.ToolGroups, original.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := builtInToolRefusal(config.ToolGroups, original.ToolGroups); refused {
		return nil, failure
	}
	if failure, refused := sandboxEntryRefusal(config.Sandbox.Options, original.Sandbox.Options); refused {
		return nil, failure
	}
	if patch.Video != nil {
		config.Video.Source = override(config.Video.Source, patch.Video.Source)
		config.Video.MaxFrames = override(config.Video.MaxFrames, patch.Video.MaxFrames)
	}
	if message, ok := textSubagentComplaint(&config, patch.Subagent); !ok {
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
	// The config no longer matches the directory last synced onto it, so the next sync of
	// that directory writes it again rather than finding nothing changed.
	config.SyncHash = ""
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
	if failure, refused, _, err := s.routerConfigTargets(ctx, customerID, config, original); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if failure := s.voiceModelComplaint(config, original); failure != nil {
		return nil, failure
	}
	if message, ok := s.llmFallbacksComplaint(config, original.Models.LLMFallbacks); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.childAgentsComplaint(ctx, customerID, &config, &original); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.sandboxLimitsComplaint(ctx, customerID, config, was); refused {
		return nil, failure
	}
	if failure, refused, err := s.routingPolicyRefusal(ctx, config); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if refusal, ok, err := s.regionComplaint(ctx, config, &original); err != nil {
		return nil, err
	} else if !ok {
		return nil, refusal
	}
	if failure, refused, err := s.dataRulesRefusal(ctx, config, &original); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}

	// Only over original, which may have come from the cache: every field this patch does not
	// send is what another save since then wrote.
	if err := s.store.AgentConfigs.UpdateIfUnchanged(ctx, &config, original.UpdatedAt, value(patch.UpdatedAt)); err != nil {
		return nil, storeFailure(err, errAgentNameTaken)
	}
	stored := toAgentConfig(config)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditAgentConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditUpdated, Changes: auditDiff(existing, stored),
	})
	shown, err := s.shownAgentConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &agentConfigResponse{Body: shown}, nil
}
