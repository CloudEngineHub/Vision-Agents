package moderator

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// Policy keys and entity type used when inspecting and testing Stream Moderation for agents.
const (
	AgentConfigKey    = "chat:agent"
	ChatConfigKey     = "chat"
	MessageEntityType = "stream:chat:v1:message"

	// DefaultTestText is evaluated by the moderation test endpoint when a caller omits text.
	DefaultTestText = "I hate you and want to hurt you right now."

	inspectTimeout = 10 * time.Second
)

// Machine-readable status reasons returned by Inspect and Test.
const (
	ReasonActive               = "active"
	ReasonDisabledOnAgent      = "disabled_on_agent"
	ReasonNoStreamApp          = "no_stream_app"
	ReasonSharedStreamApp      = "shared_stream_app"
	ReasonModerationDisabled   = "moderation_disabled"
	ReasonNoPolicy             = "no_policy"
	ReasonNoActiveRules        = "no_active_rules"
	ReasonAIModerationDisabled = "ai_moderation_disabled"
	ReasonCheckFailed          = "check_failed"
)

// Status describes whether Stream Moderation actively evaluates text for an agent config.
type Status struct {
	Enabled   bool
	Active    bool
	PolicyKey string
	Engines   []string
	Async     bool
	Warnings  []string
	Reason    string
}

// TestResult is the outcome of running a synchronous Stream Moderation check for an agent config.
type TestResult struct {
	Active    bool
	PolicyKey string
	Action    string
	Labels    []string
	Reason    string
}

// appModerationSettings reads the moderation flags returned by GET /api/v2/app.
// Pointer booleans distinguish fields omitted by older Chat shards from an explicit false.
type appModerationSettings struct {
	App struct {
		ModerationEnabled                   bool  `json:"moderation_enabled"`
		AIModerationEnabled                 *bool `json:"ai_moderation_enabled"`
		ModerationLLMConfigurabilityEnabled *bool `json:"moderation_llm_configurability_enabled"`
	} `json:"app"`
}

// Inspect checks the customer's pinned Stream app and its moderation policies for chat:agent.
// Shared deployment apps are never queried because their policies belong to the deployment, not the customer.
func Inspect(ctx context.Context, stream *streamapp.Clients, customerID string, enabled bool) (Status, error) {
	status, _, err := inspectWithClient(ctx, stream, customerID, enabled)
	return status, err
}

func inspectWithClient(ctx context.Context, stream *streamapp.Clients, customerID string, enabled bool) (Status, *getstream.Stream, error) {
	if stream == nil {
		return noStreamStatus(enabled), nil, nil
	}
	bound, ok, err := stream.OptionalFor(ctx, customerID)
	if err != nil {
		return Status{Enabled: enabled, Reason: ReasonCheckFailed}, nil, stack.Wrap(fmt.Errorf("moderator: resolve stream app: %w", err))
	}
	if !ok || bound.Client == nil {
		return noStreamStatus(enabled), nil, nil
	}
	if !bound.Identity.Registered && !stream.OwnsApp(customerID, bound.Identity.StreamApp) {
		status := Status{Enabled: enabled, Reason: ReasonSharedStreamApp}
		if enabled {
			status.Warnings = append(status.Warnings,
				"This app uses the shared Stream app, so Stream Moderation policies cannot be inspected or enforced. Connect your own Stream app.")
		}
		return status, nil, nil
	}
	status, err := InspectClient(ctx, bound.Client, enabled)
	return status, bound.Client, err
}

func noStreamStatus(enabled bool) Status {
	status := Status{Enabled: enabled, Reason: ReasonNoStreamApp}
	if enabled {
		status.Warnings = append(status.Warnings,
			"This app has no Stream app connected, so Stream Moderation cannot run on agent messages.")
	}
	return status
}

// InspectClient inspects moderation settings and policies on client for chat:agent.
func InspectClient(ctx context.Context, client *getstream.Stream, enabled bool) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()

	var app appModerationSettings
	if _, err := getstream.MakeRequest[any](client.Client, ctx, http.MethodGet, "/api/v2/app", nil, nil, &app, nil); err != nil {
		return Status{Enabled: enabled, Reason: ReasonCheckFailed}, stack.Wrap(fmt.Errorf("moderator: get app settings: %w", err))
	}
	if !app.App.ModerationEnabled {
		status := Status{Enabled: enabled, Reason: ReasonModerationDisabled}
		if enabled {
			status.Warnings = append(status.Warnings,
				"Stream Moderation is disabled on your Stream app (moderation_enabled is false). Enable Moderation in your Stream dashboard.")
		}
		return status, nil
	}

	configsResp, err := client.Moderation().QueryModerationConfigs(ctx, &getstream.QueryModerationConfigsRequest{
		Filter: map[string]any{"key": map[string]any{"$in": []string{AgentConfigKey, ChatConfigKey}}},
	})
	if err != nil {
		return Status{Enabled: enabled, Reason: ReasonCheckFailed}, stack.Wrap(fmt.Errorf("moderator: query moderation configs: %w", err))
	}

	agentPolicy := selectPolicy(configsResp.Data.Configs, AgentConfigKey)
	chatPolicy := selectPolicy(configsResp.Data.Configs, ChatConfigKey)
	effective := agentPolicy
	if effective == nil {
		effective = chatPolicy
	}

	if effective == nil {
		status := Status{Enabled: enabled, Reason: ReasonNoPolicy}
		if enabled {
			status.Warnings = append(status.Warnings,
				`No Stream Moderation policy was found for "chat:agent" or "chat". Create a "chat:agent" policy with text rules in your Stream dashboard.`)
		}
		return status, nil
	}

	engines, engineWarnings, aiDisabled, allEnginesAsync := activeTextEngines(*effective, app.App.AIModerationEnabled, app.App.ModerationLLMConfigurabilityEnabled)
	isAsync := effective.Async || (len(engines) > 0 && allEnginesAsync)

	status := Status{
		Enabled:   enabled,
		PolicyKey: effective.Key,
		Engines:   engines,
		Async:     isAsync,
	}

	if !enabled {
		status.Reason = ReasonDisabledOnAgent
		// Warn only when an explicit chat:agent policy has active text rules, since a generic chat policy
		// may exist for non-agent channels.
		if agentPolicy != nil && len(engines) > 0 {
			status.Warnings = append(status.Warnings,
				`Your Stream app has an active "chat:agent" moderation policy, but this agent has moderation disabled. Server-side agent writes skip moderation until you set moderation: true in agent.yaml.`)
		}
		return status, nil
	}

	status.Warnings = append(status.Warnings, engineWarnings...)
	if len(engines) == 0 {
		if aiDisabled {
			status.Reason = ReasonAIModerationDisabled
		} else {
			status.Reason = ReasonNoActiveRules
			status.Warnings = append(status.Warnings,
				fmt.Sprintf("Moderation policy %q has no active text rules. Enable at least one text moderation engine or blocklist.", effective.Key))
		}
		return status, nil
	}

	status.Active = true
	status.Reason = ReasonActive
	if isAsync {
		status.Warnings = append(status.Warnings,
			fmt.Sprintf("Moderation policy %q runs asynchronously (async: true), so it will not block user messages before the agent answers or block replies before delivery.", effective.Key))
	}
	return status, nil
}

// Test runs a synchronous Stream Moderation check for chat:agent in test mode so developers can
// verify their policy without writing to the production review queue.
func Test(ctx context.Context, stream *streamapp.Clients, customerID string, enabled bool, text string) (TestResult, error) {
	status, client, err := inspectWithClient(ctx, stream, customerID, enabled)
	if err != nil {
		return TestResult{}, err
	}
	// Run the live check whenever Stream Moderation has an active text policy on the customer's app,
	// even if moderation is still false on the agent config, so developers can test before enabling it.
	if client == nil || len(status.Engines) == 0 {
		return TestResult{
			Active:    false,
			PolicyKey: status.PolicyKey,
			Reason:    status.Reason,
		}, nil
	}
	return TestClient(ctx, client, status, text)
}

// TestClient runs a synchronous Stream Moderation check against client using a pre-computed Status.
func TestClient(ctx context.Context, client *getstream.Stream, status Status, text string) (TestResult, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()

	probe := strings.TrimSpace(text)
	if probe == "" {
		probe = DefaultTestText
	}
	resp, err := client.Moderation().Check(ctx, &getstream.CheckRequest{
		EntityID:        "agent-moderation-test-" + uuid.NewString(),
		EntityType:      MessageEntityType,
		EntityCreatorID: "agent-moderation-test",
		ConfigKey:       getstream.PtrTo(AgentConfigKey),
		TestMode:        getstream.PtrTo(true),
		ModerationPayload: &getstream.ModerationPayload{
			Texts: []string{probe},
		},
		Options: map[string]any{"force_sync": true},
	})
	if err != nil {
		return TestResult{}, stack.Wrap(fmt.Errorf("moderator: check moderation: %w", err))
	}

	policyKey := status.PolicyKey
	if resp.Data.Item != nil && resp.Data.Item.ConfigKey != nil && *resp.Data.Item.ConfigKey != "" {
		policyKey = *resp.Data.Item.ConfigKey
	}
	labels := extractCheckLabels(resp.Data)
	return TestResult{
		Active:    status.Active,
		PolicyKey: policyKey,
		Action:    resp.Data.RecommendedAction,
		Labels:    labels,
		Reason:    status.Reason,
	}, nil
}

// selectPolicy picks the matching policy for key, preferring the default (empty) team over team-scoped copies.
func selectPolicy(configs []getstream.ConfigResponse, key string) *getstream.ConfigResponse {
	var fallback *getstream.ConfigResponse
	for i := range configs {
		if configs[i].Key != key {
			continue
		}
		if configs[i].Team == "" {
			return &configs[i]
		}
		if fallback == nil {
			fallback = &configs[i]
		}
	}
	return fallback
}

func activeTextEngines(cfg getstream.ConfigResponse, aiModerationEnabled, llmConfigEnabled *bool) (engines, warnings []string, aiDisabled, allAsync bool) {
	allAsync = true
	record := func(name string, async *bool) {
		engines = append(engines, name)
		if async == nil || !*async {
			allAsync = false
		}
	}

	if cfg.BlockListConfig != nil && boolValue(cfg.BlockListConfig.Enabled) && len(cfg.BlockListConfig.Rules) > 0 {
		record("blocklist", cfg.BlockListConfig.Async)
	}
	if cfg.AiTextConfig != nil && boolValue(cfg.AiTextConfig.Enabled) && (len(cfg.AiTextConfig.Rules) > 0 || len(cfg.AiTextConfig.SeverityRules) > 0) {
		if aiModerationEnabled != nil && !*aiModerationEnabled {
			aiDisabled = true
			warnings = append(warnings,
				fmt.Sprintf("AI text moderation is configured on policy %q, but ai_moderation_enabled is false on your Stream app.", cfg.Key))
		} else {
			record("ai_text", cfg.AiTextConfig.Async)
		}
	}
	if cfg.LlmConfig != nil && boolValue(cfg.LlmConfig.Enabled) && len(cfg.LlmConfig.Rules) > 0 {
		if llmConfigEnabled != nil && !*llmConfigEnabled {
			warnings = append(warnings,
				fmt.Sprintf("LLM moderation is configured on policy %q, but moderation_llm_configurability_enabled is false on your Stream app.", cfg.Key))
		} else {
			record("llm", cfg.LlmConfig.Async)
		}
	}
	if cfg.AutomodToxicityConfig != nil && boolValue(cfg.AutomodToxicityConfig.Enabled) && len(cfg.AutomodToxicityConfig.Rules) > 0 {
		record("automod_toxicity", cfg.AutomodToxicityConfig.Async)
	}
	if cfg.AutomodPlatformCircumventionConfig != nil && boolValue(cfg.AutomodPlatformCircumventionConfig.Enabled) && len(cfg.AutomodPlatformCircumventionConfig.Rules) > 0 {
		record("automod_platform_circumvention", cfg.AutomodPlatformCircumventionConfig.Async)
	}
	if cfg.AutomodSemanticFiltersConfig != nil && boolValue(cfg.AutomodSemanticFiltersConfig.Enabled) && len(cfg.AutomodSemanticFiltersConfig.Rules) > 0 {
		record("automod_semantic_filters", cfg.AutomodSemanticFiltersConfig.Async)
	}
	if len(engines) == 0 {
		allAsync = false
	}
	return engines, warnings, aiDisabled, allAsync
}

func extractCheckLabels(resp getstream.CheckResponse) []string {
	if resp.Item == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var labels []string
	add := func(label string) {
		label = strings.TrimSpace(label)
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
	}
	for _, flag := range resp.Item.Flags {
		for _, label := range flag.Labels {
			add(label)
		}
		if len(flag.Labels) == 0 && flag.Reason != nil {
			add(*flag.Reason)
		}
	}
	slices.Sort(labels)
	return labels
}

func boolValue(v *bool) bool {
	return v != nil && *v
}
