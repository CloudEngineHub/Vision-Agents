package moderator

import (
	"context"
	"testing"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

type StatusSuite struct {
	suite.Suite
	chat *chattest.Server
}

func TestStatusSuite(t *testing.T) {
	suite.Run(t, new(StatusSuite))
}

func (s *StatusSuite) SetupTest() {
	s.chat = chattest.NewServer(s.T())
}

type staticSource struct{ id streamapp.Identity }

func (s staticSource) For(_ context.Context, _ string) (streamapp.Identity, error) {
	return s.id, nil
}

func (s staticSource) ForApp(_ context.Context, _ string, _ int64) (streamapp.Identity, error) {
	return s.id, nil
}

func (s *StatusSuite) registeredClients() *streamapp.Clients {
	id := streamapp.Identity{
		CustomerID: "acme",
		StreamApp:  42,
		APIKey:     s.chat.Key,
		Secret:     streamapp.NewSecret("secret"),
		BaseURL:    s.chat.URL,
		Registered: true,
	}
	return streamapp.NewClients(staticSource{id: id}, streamapp.ClientsOptions{})
}

func (s *StatusSuite) sharedClients() *streamapp.Clients {
	id := streamapp.Identity{
		CustomerID: "acme",
		StreamApp:  0,
		APIKey:     s.chat.Key,
		Secret:     streamapp.NewSecret("secret"),
		BaseURL:    s.chat.URL,
		Registered: false,
	}
	return streamapp.NewClients(staticSource{id: id}, streamapp.ClientsOptions{})
}

func activeAITextPolicy(key string, async bool) getstream.ConfigResponse {
	return getstream.ConfigResponse{
		Key:   key,
		Async: async,
		AiTextConfig: &getstream.AITextConfig{
			Enabled: getstream.PtrTo(true),
			Rules:   []getstream.BodyguardRule{{Action: getstream.PtrTo("bounce"), Label: "harassment"}},
		},
	}
}

func (s *StatusSuite) TestActiveSyncChatAgentPolicy() {
	s.chat.SetApp(chattest.App{
		ID:                  42,
		ModerationEnabled:   true,
		AIModerationEnabled: getstream.PtrTo(true),
	})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", false)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.True(status.Enabled)
	s.True(status.Active)
	s.Equal("chat:agent", status.PolicyKey)
	s.Equal([]string{"ai_text"}, status.Engines)
	s.False(status.Async)
	s.Empty(status.Warnings)
	s.Equal(ReasonActive, status.Reason)
}

func (s *StatusSuite) TestFallsBackToChatPolicyWhenChatAgentMissing() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{
		{
			Key: "chat",
			BlockListConfig: &getstream.BlockListConfig{
				Enabled: getstream.PtrTo(true),
				Rules:   []getstream.BlockListRule{{Action: "block", Name: getstream.PtrTo("profanity")}},
			},
		},
	})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.True(status.Active)
	s.Equal("chat", status.PolicyKey)
	s.Equal([]string{"blocklist"}, status.Engines)
	s.Empty(status.Warnings)
}

func (s *StatusSuite) TestNilAIModerationEnabledFromOlderShardDoesNotFalseWarn() {
	s.chat.SetApp(chattest.App{
		ID:                  42,
		ModerationEnabled:   true,
		AIModerationEnabled: nil,
	})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", false)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.True(status.Active)
	s.Equal([]string{"ai_text"}, status.Engines)
	s.Empty(status.Warnings)
}

func (s *StatusSuite) TestExplicitFalseAIModerationEnabledWarnsAndMarksInactive() {
	s.chat.SetApp(chattest.App{
		ID:                  42,
		ModerationEnabled:   true,
		AIModerationEnabled: getstream.PtrTo(false),
	})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", false)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Empty(status.Engines)
	s.Equal(ReasonAIModerationDisabled, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "ai_moderation_enabled")
}

func (s *StatusSuite) TestModerationDisabledOnAppWarns() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: false})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Equal(ReasonModerationDisabled, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "moderation_enabled")
}

func (s *StatusSuite) TestMissingPolicyWarns() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs(nil)

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Equal(ReasonNoPolicy, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "chat:agent")
}

func (s *StatusSuite) TestPolicyWithNoActiveTextRulesWarns() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{
		{
			Key: "chat:agent",
			AiTextConfig: &getstream.AITextConfig{
				Enabled: getstream.PtrTo(false),
				Rules:   []getstream.BodyguardRule{{Action: getstream.PtrTo("bounce"), Label: "harassment"}},
			},
		},
	})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Equal(ReasonNoActiveRules, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "no active text rules")
}

func (s *StatusSuite) TestAsyncPolicyWarnsThatTurnsAreNotBlockedSynchronously() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", true)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", true)
	s.Require().NoError(err)
	s.True(status.Active)
	s.True(status.Async)
	s.Equal(ReasonActive, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "async: true")
}

func (s *StatusSuite) TestDisabledOnAgentWithExplicitChatAgentPolicyWarns() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", false)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", false)
	s.Require().NoError(err)
	s.False(status.Enabled)
	s.False(status.Active)
	s.Equal(ReasonDisabledOnAgent, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Contains(status.Warnings[0], "moderation: true")
}

func (s *StatusSuite) TestDisabledOnAgentWithOnlyGenericChatPolicyDoesNotWarn() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat", false)})

	status, err := Inspect(s.T().Context(), s.registeredClients(), "acme", false)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Equal(ReasonDisabledOnAgent, status.Reason)
	s.Empty(status.Warnings)
}

func (s *StatusSuite) TestSharedDeploymentAppNeverQueriesStream() {
	status, err := Inspect(s.T().Context(), s.sharedClients(), "acme", true)
	s.Require().NoError(err)
	s.False(status.Active)
	s.Equal(ReasonSharedStreamApp, status.Reason)
	s.Require().Len(status.Warnings, 1)
	s.Zero(s.chat.AppReads(), "shared deployment app must never be queried for moderation")
}

func (s *StatusSuite) TestLiveModerationCheckUsesForceSyncAndReturnsActionAndLabels() {
	s.chat.SetApp(chattest.App{ID: 42, ModerationEnabled: true})
	s.chat.SetModerationConfigs([]getstream.ConfigResponse{activeAITextPolicy("chat:agent", false)})
	var captured map[string]any
	s.chat.SetModerationCheck(func(body map[string]any) map[string]any {
		captured = body
		return map[string]any{
			"recommended_action": "bounce",
			"status":             "completed",
			"item": map[string]any{
				"config_key": "chat:agent",
				"flags": []map[string]any{
					{"labels": []string{"harassment", "toxicity"}},
					{"labels": []string{"harassment"}},
				},
			},
		}
	})

	res, err := Test(s.T().Context(), s.registeredClients(), "acme", true, "")
	s.Require().NoError(err)
	s.True(res.Active)
	s.Equal("chat:agent", res.PolicyKey)
	s.Equal("bounce", res.Action)
	s.Equal([]string{"harassment", "toxicity"}, res.Labels)
	s.Equal(ReasonActive, res.Reason)

	s.Equal("chat:agent", captured["config_key"])
	s.Equal("stream:chat:v1:message", captured["entity_type"])
	s.Equal(true, captured["test_mode"])
	opts, _ := captured["options"].(map[string]any)
	s.Equal(true, opts["force_sync"])
	payload, _ := captured["moderation_payload"].(map[string]any)
	s.Equal([]any{DefaultTestText}, payload["texts"])
}
