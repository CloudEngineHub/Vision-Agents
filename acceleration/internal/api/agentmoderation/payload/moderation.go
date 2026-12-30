// Package payload holds the wire types for agent Stream Moderation status and test operations.
package payload

import (
	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
)

// GetStatusInput identifies the agent config whose Stream Moderation status is requested.
type GetStatusInput struct {
	ID string `path:"id" doc:"The ID of the agent config."`
}

// GetStatusOutput wraps AgentModerationStatus.
type GetStatusOutput struct {
	Body AgentModerationStatus
}

// AgentModerationStatus reports whether Stream Moderation actively evaluates text for an agent config.
type AgentModerationStatus struct {
	Enabled   bool     `json:"enabled" doc:"Whether moderation is enabled on the agent config."`
	Active    bool     `json:"active" doc:"Whether Stream Moderation actively evaluates text messages for this agent."`
	PolicyKey string   `json:"policy_key,omitempty" doc:"The Stream Moderation policy key that applies to this agent, such as chat:agent or chat."`
	Engines   []string `json:"engines" doc:"The active text moderation engines on the matched policy."`
	Async     bool     `json:"async" doc:"Whether the matched policy evaluates messages asynchronously."`
	Warnings  []string `json:"warnings" doc:"Warnings about the Stream Moderation setup for this agent."`
	Reason    string   `json:"reason" doc:"Summary of the moderation state: active, disabled_on_agent, no_stream_app, shared_stream_app, moderation_disabled, no_policy, no_active_rules or ai_moderation_disabled."`
}

// FromStatus converts moderator.Status to the wire payload, ensuring slices render as [] rather than null.
func FromStatus(status moderator.Status) AgentModerationStatus {
	engines := status.Engines
	if engines == nil {
		engines = []string{}
	}
	warnings := status.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return AgentModerationStatus{
		Enabled:   status.Enabled,
		Active:    status.Active,
		PolicyKey: status.PolicyKey,
		Engines:   engines,
		Async:     status.Async,
		Warnings:  warnings,
		Reason:    status.Reason,
	}
}

// TestInput identifies the agent config and optional probe text for a moderation test check.
type TestInput struct {
	ID   string `path:"id" doc:"The ID of the agent config."`
	Body TestAgentModerationRequest
}

// TestOutput wraps TestAgentModerationResult.
type TestOutput struct {
	Body TestAgentModerationResult
}

// TestAgentModerationRequest is the optional request body for testing an agent config's moderation policy.
type TestAgentModerationRequest struct {
	Text *string `json:"text,omitempty" maxLength:"5000" doc:"Text to check against the chat:agent Stream Moderation policy. Defaults to \"I hate you and want to hurt you right now.\" if you do not set it."`
}

func (*TestAgentModerationRequest) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "Optional text to test against the chat:agent Stream Moderation policy."
	s.AdditionalProperties = false
	return s
}

// TestAgentModerationResult is the outcome of running a synchronous Stream Moderation test check.
type TestAgentModerationResult struct {
	Active    bool     `json:"active" doc:"Whether Stream Moderation actively evaluates text messages for this agent."`
	PolicyKey string   `json:"policy_key,omitempty" doc:"The Stream Moderation policy key that evaluated the text, such as chat:agent or chat."`
	Action    string   `json:"action,omitempty" doc:"The recommended moderation action from Stream Moderation, such as keep, flag, bounce or remove."`
	Labels    []string `json:"labels" doc:"The moderation labels triggered by the text."`
	Reason    string   `json:"reason" doc:"Summary of the moderation state: active, disabled_on_agent, no_stream_app, shared_stream_app, moderation_disabled, no_policy, no_active_rules or ai_moderation_disabled."`
}

// FromTestResult converts moderator.TestResult to the wire payload, ensuring labels renders as [] rather than null.
func FromTestResult(result moderator.TestResult) TestAgentModerationResult {
	labels := result.Labels
	if labels == nil {
		labels = []string{}
	}
	return TestAgentModerationResult{
		Active:    result.Active,
		PolicyKey: result.PolicyKey,
		Action:    result.Action,
		Labels:    labels,
		Reason:    result.Reason,
	}
}
