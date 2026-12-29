//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// PlaygroundRetentionSuite proves that unowned ephemeral playground/CLI test sessions delete
// their router-created Stream Chat transcript channel on DeleteSession (retrying safely on
// transient Chat failure) and within 24 hours on abnormal exit, while owned `--user` sessions,
// normal sessions, and sessions carrying caller-owned custom.origin stay untouched.
type PlaygroundRetentionSuite struct {
	RouterSuite
}

func TestPlaygroundRetentionSuite(t *testing.T) {
	runSuite(t, new(PlaygroundRetentionSuite))
}

func (s *PlaygroundRetentionSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *PlaygroundRetentionSuite) textConfig() store.AgentConfig {
	cfg := store.AgentConfig{
		CustomerID: s.customerID(), Name: "playground-ret-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "recites/recites-model"},
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &cfg))
	return cfg
}

func (s *PlaygroundRetentionSuite) TestDeletingAnUnownedEphemeralSessionDeletesItsChatChannelAndKeepsRowOnChatFailure() {
	cfg := s.textConfig()
	opened := s.serverClient.createSession(CreateSessionRequest{
		ConfigId:  &cfg.ID,
		Ephemeral: pointerTo(true),
	})
	s.Require().NotNil(opened.ConversationId)
	s.Require().True(s.chat.HasChannel(*opened.ConversationId))
	s.Require().NoError(s.manager.FlushRecords(context.Background()))

	// Transient Chat 500 during DeleteSession returns 503 and keeps the row so retry or sweep succeeds.
	s.chat.FailWith(http.MethodDelete, "/channels/agent/"+opened.Id, http.StatusInternalServerError)
	status := s.serverClient.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id, nil, nil)
	s.Equal(http.StatusServiceUnavailable, status)
	s.True(s.stored(opened.Id), "failed channel delete must keep the session row so retry/sweep does not orphan the channel")
	s.True(s.chat.HasChannel(*opened.ConversationId))

	// Clear the failure and retry DeleteSession: both row and Chat channel are deleted.
	s.chat.FailWith(http.MethodDelete, "/channels/agent/"+opened.Id, 0)
	s.serverClient.deleteSession(opened.Id)
	s.False(s.stored(opened.Id), "the session row must be deleted")
	s.False(s.chat.HasChannel(*opened.ConversationId), "unowned ephemeral DeleteSession must delete the router-created Chat channel")
}

func (s *PlaygroundRetentionSuite) TestDeletingAnOwnedSessionOrCallerCustomOriginSessionKeepsItsChatChannel() {
	cfg := s.textConfig()

	// Owned session (--user alice) stays on normal retention even if custom.origin is set.
	alice := s.client
	owned := alice.createSession(CreateSessionRequest{
		ConfigId: &cfg.ID,
		Custom:   &map[string]any{"origin": "playground"},
	})
	s.Require().NotNil(owned.ConversationId)
	s.Require().True(s.chat.HasChannel(*owned.ConversationId))
	s.Require().NoError(s.manager.FlushRecords(context.Background()))

	alice.deleteSession(owned.Id)
	s.False(s.stored(owned.Id))
	s.True(s.chat.HasChannel(*owned.ConversationId), "owned sessions stay on normal retention and keep their Chat channel")

	// Unowned server session with caller-owned custom.origin == "playground" (without ephemeral: true) keeps its Chat channel.
	customOrigin := s.serverClient.createSession(CreateSessionRequest{
		ConfigId: &cfg.ID,
		Custom:   &map[string]any{"origin": "playground"},
	})
	s.Require().NotNil(customOrigin.ConversationId)
	s.Require().True(s.chat.HasChannel(*customOrigin.ConversationId))
	s.Require().NoError(s.manager.FlushRecords(context.Background()))

	s.serverClient.deleteSession(customOrigin.Id)
	s.False(s.stored(customOrigin.Id))
	s.True(s.chat.HasChannel(*customOrigin.ConversationId), "caller-owned custom.origin must never trigger channel deletion")
}

func (s *PlaygroundRetentionSuite) TestPrunePlaygroundSessionsCleansExpiredUnownedEphemeralRunsAndIgnoresCustomOrigin() {
	cfg := s.textConfig()
	ageRow := func(id string, age time.Duration) {
		ts := time.Now().UTC().Add(-age)
		_, err := s.store.ShardDB().NewUpdate().Table("agent_sessions").
			Set("created_at = ?, closed_at = ?, last_response_at = NULL", ts, ts).
			Where("id = ?", id).Exec(context.Background())
		s.Require().NoError(err)
	}

	// 1. Expired unowned ephemeral session (30h old) -> must be pruned (Chat channel + Postgres row).
	expired := s.serverClient.createSession(CreateSessionRequest{
		ConfigId:  &cfg.ID,
		Ephemeral: pointerTo(true),
	})
	s.stopped(expired.Id)
	ageRow(expired.Id, 30*time.Hour)

	// 2. Recent unowned ephemeral session (2h old) -> must stay.
	recent := s.serverClient.createSession(CreateSessionRequest{
		ConfigId:  &cfg.ID,
		Ephemeral: pointerTo(true),
	})
	s.stopped(recent.Id)
	ageRow(recent.Id, 2*time.Hour)

	// 3. Caller-owned custom.origin == "playground" without ephemeral: true (30h old) -> must stay on normal 90d retention.
	customOrigin := s.serverClient.createSession(CreateSessionRequest{
		ConfigId: &cfg.ID,
		Custom:   &map[string]any{"origin": "playground"},
	})
	s.stopped(customOrigin.Id)
	ageRow(customOrigin.Id, 30*time.Hour)

	// 4. Normal unowned backend session (30h old) -> must stay on normal 90d retention.
	normal := s.serverClient.createSession(CreateSessionRequest{ConfigId: &cfg.ID})
	s.stopped(normal.Id)
	ageRow(normal.Id, 30*time.Hour)

	// 5. Old unowned ephemeral session (30h old) still held/beating on another router pod -> must NOT be pruned.
	heldElsewhere := s.serverClient.createSession(CreateSessionRequest{
		ConfigId:  &cfg.ID,
		Ephemeral: pointerTo(true),
	})
	s.stopped(heldElsewhere.Id)
	ageRow(heldElsewhere.Id, 30*time.Hour)
	s.Require().NoError(s.store.SessionHeartbeats.Beat(context.Background(), []store.SessionKey{{CustomerID: s.customerID(), ID: heldElsewhere.Id}}, time.Now().UTC()))

	s.T().Cleanup(func() {
		for _, id := range []string{expired.Id, recent.Id, customOrigin.Id, normal.Id, heldElsewhere.Id} {
			_ = s.store.Sessions.Delete(context.Background(), s.customerID(), id)
		}
	})

	// Transient Chat 500 on channel delete keeps the expired ephemeral row so the next sweep retries without orphaning.
	s.chat.FailWith(http.MethodDelete, "/channels/agent/"+expired.Id, http.StatusInternalServerError)
	_, err := s.manager.PrunePlaygroundSessions(context.Background(), time.Now().UTC())
	s.Error(err)
	s.True(s.stored(expired.Id), "transient Chat error must keep the row so the channel is not orphaned")
	s.True(s.chat.HasChannel(*expired.ConversationId))

	// Clear the failure and sweep again: expired unowned ephemeral session + channel are removed; all others remain.
	s.chat.FailWith(http.MethodDelete, "/channels/agent/"+expired.Id, 0)
	pruned, err := s.manager.PrunePlaygroundSessions(context.Background(), time.Now().UTC())
	s.Require().NoError(err)
	s.GreaterOrEqual(pruned, 1)
	s.False(s.stored(expired.Id))
	s.False(s.chat.HasChannel(*expired.ConversationId))

	s.True(s.stored(recent.Id))
	s.True(s.chat.HasChannel(*recent.ConversationId))
	s.True(s.stored(customOrigin.Id))
	s.True(s.chat.HasChannel(*customOrigin.ConversationId))
	s.True(s.stored(normal.Id))
	s.True(s.chat.HasChannel(*normal.ConversationId))
	s.True(s.stored(heldElsewhere.Id), "a session still beating on another pod must not be pruned")
	s.True(s.chat.HasChannel(*heldElsewhere.ConversationId))
	s.Equal(24*time.Hour, session.PlaygroundRetention)
}
