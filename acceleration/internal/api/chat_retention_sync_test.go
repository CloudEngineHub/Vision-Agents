//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ChatRetentionSyncSuite verifies that the router applies the default 90-day
// inactive-channels-by-type rule on Stream Chat's "agent" channel type silently on setup and
// keeps it synchronized with app and organization conversation_retention policies.
type ChatRetentionSyncSuite struct {
	RouterSuite
}

func TestChatRetentionSyncSuite(t *testing.T) {
	runSuite(t, new(ChatRetentionSyncSuite))
}

func (s *ChatRetentionSyncSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ChatRetentionSyncSuite) putAppPolicy(retention string) {
	var body Policy
	if retention != "" {
		body.ConversationRetention = &retention
	}
	var out Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app", body, &out))
}

func (s *ChatRetentionSyncSuite) putOrgPolicy(retention string) {
	var body Policy
	if retention != "" {
		body.ConversationRetention = &retention
	}
	var out Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/organization", body, &out))
}

func (s *ChatRetentionSyncSuite) giveOwnApp(streamApp int64, apiKey string) *chattest.Server {
	customerID := s.customerID()
	own := s.giveApp(customerID, streamApp, apiKey)
	s.T().Cleanup(func() {
		s.apps.mu.Lock()
		delete(s.apps.own, customerID)
		s.apps.mu.Unlock()
		s.stream.Invalidate(customerID)
	})
	return own
}

func (s *ChatRetentionSyncSuite) TestCreatingConfigSilentlyProvisions90dRuleAndSecondSyncIsNoOp() {
	own := s.giveOwnApp(5101, "own-ret-key-1")

	var created AgentConfig
	status := s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "ret-cfg-" + s.utils.uuid(),
	}, &created)
	s.Require().Equal(http.StatusCreated, status)

	hours, ok := own.AgentRetentionRule("own-ret-key-1")
	s.Require().True(ok, "creating an agent config must provision the default 90d agent retention rule")
	s.Equal(90*24, hours)

	reqs := own.RetentionRequests()
	var posts []chattest.RetentionRequest
	for _, r := range reqs {
		if r.Method == http.MethodPost {
			posts = append(posts, r)
		}
	}
	s.Require().Len(posts, 1)
	s.Equal("inactive-channels-by-type", posts[0].Policy)
	s.Equal("agent", posts[0].ChannelType)
	s.Equal(2160, posts[0].MaxAgeHours)
	s.True(posts[0].SkipNotification, "initial automated provisioning must set skip_notification: true")

	// A second reconcile is a no-op (no POST written).
	changed, err := s.router.syncAppChatRetention(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.False(changed)

	postCount := 0
	for _, r := range own.RetentionRequests() {
		if r.Method == http.MethodPost {
			postCount++
		}
	}
	s.Equal(1, postCount, "idempotent re-sync must not re-POST an unchanged rule")
}

func (s *ChatRetentionSyncSuite) TestPolicyChangesUpdateDeleteAndRespectOrgCeiling() {
	own := s.giveOwnApp(5102, "own-ret-key-2")

	// Initial provision via reconciler (backfill path): 90d with skip_notification: true.
	changed, err := s.router.syncAppChatRetention(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.True(changed)
	hours, ok := own.AgentRetentionRule("own-ret-key-2")
	s.Require().True(ok)
	s.Equal(2160, hours)

	// App lowers conversation_retention to 30d: updates rule to 720h with notifications enabled.
	s.putAppPolicy("30d")
	hours, ok = own.AgentRetentionRule("own-ret-key-2")
	s.Require().True(ok)
	s.Equal(30*24, hours)

	reqs := own.RetentionRequests()
	last := reqs[len(reqs)-1]
	s.Equal(http.MethodPost, last.Method)
	s.Equal(720, last.MaxAgeHours)
	s.False(last.SkipNotification, "updating an existing rule must not suppress admin notification")

	// App disables retention ("none"): deletes the Chat rule.
	s.putAppPolicy("none")
	_, ok = own.AgentRetentionRule("own-ret-key-2")
	s.False(ok, "setting conversation_retention to none must delete the agent retention rule")

	// Organization sets a 14d ceiling: beats app's "none" and re-applies 336h.
	s.putOrgPolicy("14d")
	hours, ok = own.AgentRetentionRule("own-ret-key-2")
	s.Require().True(ok, "finite organization ceiling must override app none")
	s.Equal(14*24, hours)
}

func (s *ChatRetentionSyncSuite) TestFallbackAppDoesNotMutateSharedDeploymentApp() {
	// No giveApp call: this customer falls back to the shared deployment Stream app.
	s.putAppPolicy("30d")
	_, ok := s.chat.AgentRetentionRule(suiteStreamKey)
	s.False(ok, "a customer sharing the deployment Stream app must not overwrite its retention rule")
	s.Empty(s.chat.RetentionRequests(), "a fallback customer must not send retention_policy requests to the deployment app")
}

func (s *ChatRetentionSyncSuite) TestMissingAgentChannelTypeAndTransientChatErrorsAreNonFatalAndReconciled() {
	own := s.giveOwnApp(5103, "own-ret-key-3")
	own.SetApp(chattest.App{ID: 5103, ChannelTypes: map[string]map[string][]string{"messaging": {}}})

	// Missing "agent" channel type skips without calling /retention_policy.
	s.putAppPolicy("30d")
	s.Empty(own.RetentionRequests())

	// Enable "agent" channel type, simulate Chat 400 (e.g. missing shard scan index): policy save still succeeds.
	own.SetApp(chattest.App{
		ID:           5103,
		ChannelTypes: map[string]map[string][]string{"agent": {"channel_member": {"read-channel"}}},
		CallTypes:    []string{"agent"},
	})
	s.stream.Invalidate(s.customerID())
	own.FailWith(http.MethodPost, "/retention_policy", http.StatusBadRequest)

	s.putAppPolicy("45d")
	_, ok := own.AgentRetentionRule("own-ret-key-3")
	s.False(ok)

	// Once Chat heals, the reconciler converges the app to 45d (1080h).
	own.Heal(http.MethodPost, "/retention_policy")
	s.Require().NoError(s.router.SyncAllChatRetention(context.Background()))
	hours, ok := own.AgentRetentionRule("own-ret-key-3")
	s.Require().True(ok)
	s.Equal(45*24, hours)

	// Sanity check store helper matches.
	window, enabled, err := s.store.EffectiveConversationRetention(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.True(enabled)
	s.Equal(45*24*3600, int(window.Seconds()))
	_ = store.DefaultConversationRetention
}
