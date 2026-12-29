//go:build integration

package store

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

func (s *StoreSuite) shardRowCount(table, where string, args ...any) int {
	s.T().Helper()
	var count int
	err := s.store.shard.NewSelect().TableExpr(table).ColumnExpr("count(*)").Where(where, args...).Scan(s.ctx, &count)
	s.Require().NoError(err)
	return count
}

func (s *StoreSuite) globalRowCount(table, where string, args ...any) int {
	s.T().Helper()
	var count int
	err := s.store.global.NewSelect().TableExpr(table).ColumnExpr("count(*)").Where(where, args...).Scan(s.ctx, &count)
	s.Require().NoError(err)
	return count
}

func (s *StoreSuite) seedSessionWithChildren(customerID, sessionID string, activityAt time.Time) (responseID string) {
	s.T().Helper()
	s.opened(sessionID, customerID, activityAt, func(sess *AgentSession) {
		sess.UpdatedAt = activityAt
		sess.LastResponseAt = &activityAt
		sess.ClosedAt = &activityAt
		sess.State = SessionClosed
	})
	_, err := s.store.shard.ExecContext(s.ctx,
		"UPDATE agent_sessions SET created_at = ?, updated_at = ?, last_response_at = ?, closed_at = ? WHERE id = ? AND customer_id = ?",
		activityAt, activityAt, activityAt, activityAt, sessionID, customerID)
	s.Require().NoError(err)

	responseID = "resp-" + sessionID
	s.Require().NoError(s.store.Responses.Insert(s.ctx, &AgentResponse{
		ID: responseID, SessionID: sessionID, CustomerID: customerID,
		Said: "hello", Status: ResponseCompleted, CreatedAt: activityAt,
	}))
	s.Require().NoError(s.store.ResponseItems.InsertMany(s.ctx, []AgentResponseItem{{
		ResponseID: responseID, SessionID: sessionID, Ordinal: 1,
		Kind: ItemToolResult, ToolName: "lookup", Text: "result payload", At: activityAt,
	}}))
	s.Require().NoError(s.store.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
		SessionID: sessionID, OriginalMessageID: "msg-" + sessionID, CustomerID: customerID,
		ResponseID: responseID, SwitchID: "sw-" + sessionID, ChatCreatedAt: activityAt,
		AuthorID: "user-1", Message: map[string]any{"text": "branch"},
	}}))
	s.Require().NoError(s.store.BranchSwitches.Insert(s.ctx, &AgentBranchSwitch{
		ID: "sw-" + sessionID, SessionID: sessionID, CustomerID: customerID,
		Kind: SwitchRegenerate, TargetResponseID: responseID, ForkMessageID: "msg-" + sessionID,
		HiddenFrom: activityAt, State: SwitchDone, CreatedAt: activityAt, UpdatedAt: activityAt,
	}))
	_, err = s.store.shard.ExecContext(s.ctx,
		"INSERT INTO agent_session_tools (session_id, customer_id, tools, updated_at) VALUES (?, ?, '[]'::jsonb, ?)",
		sessionID, customerID, activityAt)
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConversationDocuments.Insert(s.ctx, &ConversationDocument{
		ID: "doc-" + sessionID, CustomerID: customerID, OwnerUserID: "user-1",
		SessionID: sessionID, ResponseID: responseID, Name: "notes.pdf", Pages: 2,
		SHA256: "abc", Markdown: "secret notes", CreatedAt: activityAt,
	}))
	s.Require().NoError(s.store.SessionHeartbeats.Beat(s.ctx, []SessionKey{{CustomerID: customerID, ID: sessionID}}, activityAt))
	return responseID
}

func (s *StoreSuite) TestPruneShardConversationsRemovesExpiredRowsAcrossAllTablesAndPreservesAggregates() {
	now := s.base
	old := now.Add(-91 * 24 * time.Hour)
	recent := now.Add(-10 * 24 * time.Hour)
	app := "ret-default-app"

	oldResp := s.seedSessionWithChildren(app, "sess-old", old)
	recentResp := s.seedSessionWithChildren(app, "sess-recent", recent)

	// Orphan conversation document whose session never existed.
	s.Require().NoError(s.store.ConversationDocuments.Insert(s.ctx, &ConversationDocument{
		ID: "doc-orphan-old", CustomerID: app, OwnerUserID: "user-1",
		SessionID: "missing-session", Name: "orphan.pdf", Pages: 1,
		SHA256: "def", Markdown: "orphan", CreatedAt: old,
	}))

	// Calls (one linked to expired session, one linked to active session, one recent standalone).
	s.Require().NoError(s.store.Calls.Start(s.ctx, &Call{
		ID: "call-old", SessionID: "sess-old", CustomerID: app, AgentID: "agent-1",
		CallType: "default", CallID: "c-old", StartedAt: old, EndedAt: &old,
	}))
	s.Require().NoError(s.store.Calls.Start(s.ctx, &Call{
		ID: "call-recent", SessionID: "sess-recent", CustomerID: app, AgentID: "agent-1",
		CallType: "default", CallID: "c-recent", StartedAt: recent, EndedAt: &recent,
	}))
	// Ship index so sharded runs also verify session_index, session_homes, and call_index cleanup.
	if s.store.Indexed() {
		s.Require().NoError(s.store.ShipIndex(s.ctx, now))
		s.Equal(1, s.globalRowCount("session_index", "customer_id = ? AND id = ?", app, "sess-old"))
		s.Equal(1, s.globalRowCount("session_homes", "customer_id = ? AND session_id = ?", app, "sess-old"))
		s.Equal(1, s.globalRowCount("call_index", "customer_id = ? AND id = ?", app, "call-old"))
	}

	// Call bridges.
	s.Require().NoError(s.store.CallBridges.Insert(s.ctx, &CallBridge{
		Token: "bridge-old", CustomerID: app, Vendor: "telnyx", TrunkURI: "sip:old",
		CallID: "c-old", CreatedAt: old, ExpiresAt: old.Add(time.Minute),
	}))
	s.Require().NoError(s.store.CallBridges.Insert(s.ctx, &CallBridge{
		Token: "bridge-recent", CustomerID: app, Vendor: "telnyx", TrunkURI: "sip:recent",
		CallID: "c-recent", CreatedAt: recent, ExpiresAt: recent.Add(time.Minute),
	}))

	// Call legs.
	_, err := s.store.CallLegs.Open(s.ctx, &CallLeg{
		CustomerID: app, CallType: "default", CallID: "c-old", Vendor: "telnyx",
		Direction: Inbound, LocalNumber: "+15550001111", RemoteNumber: "+15550002222",
		StreamSessionID: "sfu-old", DialedAt: old, StartedAt: &old, EndedAt: &old, EndReason: LegLeft,
	})
	s.Require().NoError(err)
	_, err = s.store.CallLegs.Open(s.ctx, &CallLeg{
		CustomerID: app, CallType: "default", CallID: "c-recent", Vendor: "telnyx",
		Direction: Inbound, LocalNumber: "+15550001111", RemoteNumber: "+15550003333",
		StreamSessionID: "sfu-recent", DialedAt: recent, StartedAt: &recent, EndedAt: &recent, EndReason: LegLeft,
	})
	s.Require().NoError(err)

	// Call participants.
	s.Require().NoError(s.store.CallParticipants.Record(s.ctx, AppScope{Unpinned: true}, CallParticipant{
		CallType: "default", CallID: "c-old", ParticipantSession: "p-old",
	}, old))
	s.Require().NoError(s.store.CallParticipants.Record(s.ctx, AppScope{Unpinned: true}, CallParticipant{
		CallType: "default", CallID: "c-recent", ParticipantSession: "p-recent",
	}, recent))

	// Call resources are intentionally left untouched for phone.Service.SweepCallResources.
	s.Require().NoError(s.store.CallResources.Insert(s.ctx, &CallResource{
		CustomerID: app, CallType: "default", CallID: "c-old", TrunkID: "tr-old", RouteID: "rt-old", CreatedAt: old,
	}))
	s.Require().NoError(s.store.CallResources.Insert(s.ctx, &CallResource{
		CustomerID: app, CallType: "default", CallID: "c-recent", TrunkID: "tr-recent", RouteID: "rt-recent", CreatedAt: recent,
	}))

	// Recordings.
	recOld := &Recording{CustomerID: app, Modality: "stt"}
	s.Require().NoError(s.store.Recordings.Insert(s.ctx, recOld))
	_, err = s.store.shard.ExecContext(s.ctx, "UPDATE recordings SET created_at = ?, updated_at = ?, completed_at = ? WHERE id = ?", old, old, old, recOld.ID)
	s.Require().NoError(err)
	recRecent := &Recording{CustomerID: app, Modality: "stt"}
	s.Require().NoError(s.store.Recordings.Insert(s.ctx, recRecent))
	_, err = s.store.shard.ExecContext(s.ctx, "UPDATE recordings SET created_at = ?, updated_at = ?, completed_at = ? WHERE id = ?", recent, recent, recent, recRecent.ID)
	s.Require().NoError(err)

	// Requests: use >400d so the shipped row is past the unhomed 400-day stats floor too.
	oldReq := now.Add(-401 * 24 * time.Hour)
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt", StartedAt: oldReq, Success: true, ToShip: false,
	}))
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt", StartedAt: oldReq, Success: true, ToShip: true,
	}))
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt", StartedAt: recent, Success: true, ToShip: false,
	}))

	// Seed aggregated stats tables that MUST remain untouched.
	_, err = s.store.shard.ExecContext(s.ctx, `INSERT INTO stats_hourly
		(modality, customer_id, provider, model, bucket, request_count, error_count, audio_ms_total, characters_total, cost_micros_total)
		VALUES ('llm', ?, 'openai', 'gpt', ?, 5, 0, 0, 100, 500)`, app, old.Truncate(time.Hour))
	s.Require().NoError(err)
	_, err = s.store.shard.ExecContext(s.ctx, `INSERT INTO stats_daily
		(modality, customer_id, provider, model, bucket, request_count, error_count, audio_ms_total, characters_total, cost_micros_total)
		VALUES ('llm', ?, 'openai', 'gpt', ?, 5, 0, 0, 100, 500)`, app, old.Truncate(24*time.Hour))
	s.Require().NoError(err)
	_, err = s.store.shard.ExecContext(s.ctx, `INSERT INTO turn_stats_hourly
		(customer_id, agent_id, bucket, turn_count, interrupted_count, audio_out_ms_total)
		VALUES (?, 'agent-1', ?, 10, 1, 2000)`, app, old.Truncate(time.Hour))
	s.Require().NoError(err)
	_, err = s.store.shard.ExecContext(s.ctx, `INSERT INTO turn_latency_hourly
		(customer_id, agent_id, bucket, leg, bin, count)
		VALUES (?, 'agent-1', ?, 'llm', 1, 4)`, app, old.Truncate(time.Hour))
	s.Require().NoError(err)

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)

	s.EqualValues(1, counts.Sessions)
	s.EqualValues(2, counts.ConversationDocuments)
	s.EqualValues(1, counts.Calls)
	s.EqualValues(1, counts.CallBridges)
	s.EqualValues(1, counts.CallLegs)
	s.EqualValues(1, counts.CallParticipants)
	s.EqualValues(1, counts.Recordings)
	s.EqualValues(1, counts.Requests)

	// Expired session and every cascaded/child table row are gone; recent session and children remain.
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("agent_responses", "id = ?", oldResp))
	s.Equal(1, s.shardRowCount("agent_responses", "id = ?", recentResp))
	s.Equal(0, s.shardRowCount("agent_response_items", "session_id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("agent_response_items", "session_id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("agent_branch_messages", "session_id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("agent_branch_messages", "session_id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("agent_branch_switches", "session_id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("agent_branch_switches", "session_id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("agent_session_tools", "session_id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("agent_session_tools", "session_id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("conversation_documents", "id IN ('doc-sess-old', 'doc-orphan-old')"))
	s.Equal(1, s.shardRowCount("conversation_documents", "id = ?", "doc-sess-recent"))
	s.Equal(0, s.shardRowCount("session_heartbeats", "session_id = ?", "sess-old"))
	s.Equal(1, s.shardRowCount("session_heartbeats", "session_id = ?", "sess-recent"))
	s.Equal(0, s.shardRowCount("calls", "id = ?", "call-old"))
	s.Equal(1, s.shardRowCount("calls", "id = ?", "call-recent"))
	s.Equal(1, s.shardRowCount("call_bridges", "customer_id = ?", app))
	s.Equal(1, s.shardRowCount("call_legs", "customer_id = ?", app))
	s.Equal(1, s.shardRowCount("call_participants", "participant_session = ?", "p-recent"))
	s.Equal(0, s.shardRowCount("call_participants", "participant_session = ?", "p-old"))
	s.Equal(2, s.shardRowCount("call_resources", "customer_id = ?", app), "call_resources is left to SweepCallResources")
	s.Equal(0, s.shardRowCount("recordings", "id = ?", recOld.ID))
	s.Equal(1, s.shardRowCount("recordings", "id = ?", recRecent.ID))
	// 2 requests remain: the recent one and the old unshipped one.
	s.Equal(2, s.shardRowCount("requests", "customer_id = ?", app))

	if s.store.Indexed() {
		s.Equal(0, s.globalRowCount("session_index", "customer_id = ? AND id = ?", app, "sess-old"))
		s.Equal(0, s.globalRowCount("session_homes", "customer_id = ? AND session_id = ?", app, "sess-old"))
		s.Equal(0, s.globalRowCount("call_index", "customer_id = ? AND id = ?", app, "call-old"))
		s.Equal(1, s.globalRowCount("session_index", "customer_id = ? AND id = ?", app, "sess-recent"))
		s.Equal(1, s.globalRowCount("call_index", "customer_id = ? AND id = ?", app, "call-recent"))
	}

	// Aggregated metrics tables are untouched.
	s.Equal(1, s.shardRowCount("stats_hourly", "customer_id = ?", app))
	s.Equal(1, s.shardRowCount("stats_daily", "customer_id = ?", app))
	s.Equal(1, s.shardRowCount("turn_stats_hourly", "customer_id = ?", app))
	s.Equal(1, s.shardRowCount("turn_latency_hourly", "customer_id = ?", app))
}

func (s *StoreSuite) TestPruneGlobalConversationsRemovesClosedEpisodesAndInactiveChannelThreads() {
	now := s.base
	old := now.Add(-91 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)
	app := "ret-global-app"

	contact := &ContactMapEntry{
		ID: "contact-1", CustomerID: app, ConfigID: "cfg-1",
		Kind: ContactPhone, Address: "+15551112222", ConversationID: "agent:omni-1",
	}
	_, err := s.store.ContactMapEntries.Map(s.ctx, contact)
	s.Require().NoError(err)

	// Old closed episode (summarized) -> pruned.
	oldClosed := &Episode{
		ID: "ep-old-closed", CustomerID: app, ContactID: contact.ID, Source: EpisodeSMS,
		ThreadChannel: "agent:thread-old", CardMessageID: "card-1", StartedAt: old,
	}
	_, err = s.store.Episodes.Open(s.ctx, oldClosed)
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE episodes SET status = 'summarized', created_at = ?, started_at = ?, ended_at = ?, last_message_at = ? WHERE id = ?",
		old, old, old, old, oldClosed.ID)
	s.Require().NoError(err)

	// Old in_progress episode -> MUST be preserved!
	oldOpen := &Episode{
		ID: "ep-old-open", CustomerID: app, ContactID: contact.ID, Source: EpisodeSMS,
		ThreadChannel: "agent:thread-open", CardMessageID: "card-2", StartedAt: old,
	}
	_, err = s.store.Episodes.Open(s.ctx, oldOpen)
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE episodes SET created_at = ?, started_at = ? WHERE id = ?", old, old, oldOpen.ID)
	s.Require().NoError(err)

	// Recent closed episode -> MUST be preserved!
	recentClosed := &Episode{
		ID: "ep-recent-closed", CustomerID: app, ContactID: contact.ID, Source: EpisodeSMS,
		ThreadChannel: "agent:thread-recent", CardMessageID: "card-3", StartedAt: recent,
	}
	_, err = s.store.Episodes.Open(s.ctx, recentClosed)
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE episodes SET status = 'ended', created_at = ?, started_at = ?, ended_at = ? WHERE id = ?",
		recent, recent, recent, recentClosed.ID)
	s.Require().NoError(err)

	// Inactive channel_thread with non-cascading channel_thread_messages and an expired channel_turn.
	_, err = s.store.ChannelThreads.Link(s.ctx, &ChannelThread{
		ChannelID: "thread-old", CustomerID: app, ConnectorID: "slack",
		ProviderUnitID: "team-1", ThreadKey: "k-old", ConnectionID: "conn-1",
	})
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE channel_threads SET created_at = ?, last_inbound_at = ? WHERE channel_id = ?", old, old, "thread-old")
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-old", ClaimInbound, "m-old")
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"INSERT INTO channel_turns (stream_app_pk, cid, leased_by, lease_until) VALUES (0, 'agent:thread-old', 'r1', ?)", old)
	s.Require().NoError(err)

	// Active channel_thread with one old message (pruned) and one recent message (preserved).
	_, err = s.store.ChannelThreads.Link(s.ctx, &ChannelThread{
		ChannelID: "thread-active", CustomerID: app, ConnectorID: "slack",
		ProviderUnitID: "team-1", ThreadKey: "k-active", ConnectionID: "conn-1",
	})
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE channel_threads SET created_at = ?, last_inbound_at = ? WHERE channel_id = ?", old, recent, "thread-active")
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-active", ClaimInbound, "m-active-old")
	s.Require().NoError(err)
	_, err = s.store.ChannelThreadMessages.Claim(s.ctx, "thread-active", ClaimInbound, "m-active-recent")
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE channel_thread_messages SET created_at = ? WHERE channel_id = 'thread-active' AND message_id = 'm-active-old'", old)
	s.Require().NoError(err)
	_, err = s.store.global.ExecContext(s.ctx,
		"UPDATE channel_thread_messages SET created_at = ? WHERE channel_id = 'thread-active' AND message_id = 'm-active-recent'", recent)
	s.Require().NoError(err)

	// Standalone channel_turns: one old expired (pruned), one active future lease (preserved).
	_, err = s.store.global.ExecContext(s.ctx,
		"INSERT INTO channel_turns (stream_app_pk, cid, leased_by, lease_until) VALUES (0, 'agent:standalone-old', 'r1', ?), (0, 'agent:standalone-live', 'r1', ?)",
		old, now.Add(time.Minute))
	s.Require().NoError(err)

	counts, err := s.store.PruneGlobalConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)

	s.EqualValues(1, counts.Episodes)
	s.EqualValues(1, counts.ChannelThreads)
	s.EqualValues(2, counts.ChannelThreadMessages)
	s.EqualValues(2, counts.ChannelTurns)

	s.Equal(0, s.globalRowCount("episodes", "id = ?", oldClosed.ID))
	s.Equal(1, s.globalRowCount("episodes", "id = ?", oldOpen.ID))
	s.Equal(1, s.globalRowCount("episodes", "id = ?", recentClosed.ID))
	s.Equal(0, s.globalRowCount("channel_threads", "channel_id = ?", "thread-old"))
	s.Equal(1, s.globalRowCount("channel_threads", "channel_id = ?", "thread-active"))
	s.Equal(0, s.globalRowCount("channel_thread_messages", "channel_id = ?", "thread-old"))
	s.Equal(0, s.globalRowCount("channel_thread_messages", "message_id = ?", "m-active-old"))
	s.Equal(1, s.globalRowCount("channel_thread_messages", "message_id = ?", "m-active-recent"))
	s.Equal(0, s.globalRowCount("channel_turns", "cid IN ('agent:thread-old', 'agent:standalone-old')"))
	s.Equal(1, s.globalRowCount("channel_turns", "cid = ?", "agent:standalone-live"))
}

func (s *StoreSuite) TestPruneConversationsRespectsPerAppAndOrgPoliciesAndNoneOverride() {
	now := s.base
	days40 := now.Add(-40 * 24 * time.Hour)
	days120 := now.Add(-120 * 24 * time.Hour)

	orgShort := "org-short-" + uuid.NewString()
	orgNone := "org-none-" + uuid.NewString()
	for _, org := range []string{orgShort, orgNone} {
		s.Require().NoError(s.store.Organizations.Ensure(s.ctx, org))
	}

	appOrgFloor := "app-org-floor-" + uuid.NewString()
	appDisabled := "app-disabled-" + uuid.NewString()
	appLong := "app-long-" + uuid.NewString()
	appTight := "app-tight-" + uuid.NewString()
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &App{ID: appOrgFloor, OrganizationID: orgShort, Name: appOrgFloor}))
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &App{ID: appDisabled, OrganizationID: orgNone, Name: appDisabled}))
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &App{ID: appLong, OrganizationID: orgNone, Name: appLong}))
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &App{ID: appTight, OrganizationID: orgNone, Name: appTight}))

	// orgShort sets 30d; appOrgFloor tries to disable with "none", but org 30d ceiling wins.
	s.Require().NoError(s.store.Policies.Upsert(s.ctx, &Policy{
		Scope: ScopeOrganization, ScopeID: orgShort, Document: PolicyDocument{ConversationRetention: "30d"},
	}))
	s.Require().NoError(s.store.Policies.Upsert(s.ctx, &Policy{
		Scope: ScopeApp, ScopeID: appOrgFloor, Document: PolicyDocument{ConversationRetention: options.RetentionNone},
	}))

	// orgNone disables pruning; appDisabled inherits "none" (preserved even at 120d),
	// appLong sets 365d (preserved at 120d), appTight sets 7d (pruned at 40d).
	s.Require().NoError(s.store.Policies.Upsert(s.ctx, &Policy{
		Scope: ScopeOrganization, ScopeID: orgNone, Document: PolicyDocument{ConversationRetention: options.RetentionNone},
	}))
	s.Require().NoError(s.store.Policies.Upsert(s.ctx, &Policy{
		Scope: ScopeApp, ScopeID: appLong, Document: PolicyDocument{ConversationRetention: "365d"},
	}))
	s.Require().NoError(s.store.Policies.Upsert(s.ctx, &Policy{
		Scope: ScopeApp, ScopeID: appTight, Document: PolicyDocument{ConversationRetention: "7d"},
	}))

	s.seedSessionWithChildren(appOrgFloor, "sess-org-floor", days40)
	s.seedSessionWithChildren(appDisabled, "sess-disabled", days120)
	s.seedSessionWithChildren(appLong, "sess-long", days120)
	s.seedSessionWithChildren(appTight, "sess-tight", days40)

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)

	s.EqualValues(2, counts.Sessions)
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-org-floor"), "org 30d ceiling beats app none")
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-tight"), "app 7d tightens org none")
	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-disabled"), "none disables pruning")
	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-long"), "365d keeps 120d session")
}

func (s *StoreSuite) TestToolOutputRetentionRedactsEarlierInsideConversationRetentionWindow() {
	now := s.base
	age := now.Add(-10 * 24 * time.Hour)
	app := "ret-tool-app"

	s.opened("sess-redact", app, age, func(sess *AgentSession) {
		sess.UpdatedAt = age
		sess.LastResponseAt = &age
	})
	_, err := s.store.shard.ExecContext(s.ctx,
		"UPDATE agent_sessions SET created_at = ?, updated_at = ?, last_response_at = ? WHERE id = ?",
		age, age, age, "sess-redact")
	s.Require().NoError(err)
	s.Require().NoError(s.store.Responses.Insert(s.ctx, &AgentResponse{
		ID: "resp-redact", SessionID: "sess-redact", CustomerID: app,
		Said: "look up", Status: ResponseCompleted, CreatedAt: age,
	}))
	redactAt := age.Add(7 * 24 * time.Hour)
	s.Require().NoError(s.store.ResponseItems.InsertMany(s.ctx, []AgentResponseItem{{
		ResponseID: "resp-redact", SessionID: "sess-redact", Ordinal: 1,
		Kind: ItemToolResult, ToolName: "lookup", Text: "sensitive payload",
		Payload: map[string]any{"call_id": "c1", "arguments": `{"q":"secret"}`},
		At:      age, RedactAt: &redactAt,
	}}))

	// At day 10 (past 7d tool_output_retention, inside 90d conversation_retention):
	// redaction strips the tool payload, while conversation pruning keeps the session and item.
	redacted, err := s.store.ResponseItems.Redact(s.ctx, now, 100)
	s.Require().NoError(err)
	s.EqualValues(1, redacted)

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)
	s.Zero(counts.Sessions)

	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-redact"))
	items, err := s.store.ResponseItems.Select(s.ctx, app, "sess-redact", ItemFilter{})
	s.Require().NoError(err)
	s.Require().Len(items, 1)
	s.Empty(items[0].Text)
	s.Equal(true, items[0].Payload["redacted"])
}

func (s *StoreSuite) TestPruneShardConversationsHonorsBatchBoundsAndRoundRobinFairness() {
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	appA := "ret-batch-a"
	appB := "ret-batch-b"

	for i := range 3 {
		s.seedSessionWithChildren(appA, "sess-a-"+string(rune('0'+i)), old.Add(time.Duration(i)*time.Minute))
		s.seedSessionWithChildren(appB, "sess-b-"+string(rune('0'+i)), old.Add(time.Duration(i)*time.Minute))
	}

	// 2 batches of 1 session each should touch both appA and appB (1 each) and stop at MaxBatches=2.
	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{
		SessionBatchSize: 1,
		BatchSize:        10,
		MaxBatches:       2,
	})
	s.Require().NoError(err)
	s.EqualValues(2, counts.Sessions)
	s.Equal(2, s.shardRowCount("agent_sessions", "customer_id = ?", appA))
	s.Equal(2, s.shardRowCount("agent_sessions", "customer_id = ?", appB))

	// A second tick with generous bounds drains the remaining 4 sessions.
	counts, err = s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{
		SessionBatchSize: 2,
		BatchSize:        10,
		MaxBatches:       10,
	})
	s.Require().NoError(err)
	s.EqualValues(4, counts.Sessions)
	s.Equal(0, s.shardRowCount("agent_sessions", "customer_id IN (?, ?)", appA, appB))
}

func (s *StoreSuite) TestPruneShardConversationsPreservesFreshHeartbeatsAndPinnedSessions() {
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	app := "ret-keep-app"

	// 1. Old session with a fresh heartbeat -> preserved along with its heartbeat.
	s.seedSessionWithChildren(app, "sess-live-hb", old)
	s.Require().NoError(s.store.SessionHeartbeats.Beat(s.ctx, []SessionKey{{CustomerID: app, ID: "sess-live-hb"}}, now.Add(-2*time.Minute)))

	// 2. Old session with an expired heartbeat -> pruned along with its heartbeat.
	s.seedSessionWithChildren(app, "sess-expired-hb", old)

	// 3. Old session with no heartbeat -> pruned.
	s.seedSessionWithChildren(app, "sess-no-hb", old)
	_, err := s.store.shard.ExecContext(s.ctx, "DELETE FROM session_heartbeats WHERE customer_id = ? AND session_id = ?", app, "sess-no-hb")
	s.Require().NoError(err)

	// 4. Old pinned session -> preserved despite inactivity past cutoff.
	s.seedSessionWithChildren(app, "sess-pinned", old)
	_, err = s.store.shard.ExecContext(s.ctx, "UPDATE agent_sessions SET pinned_at = ? WHERE customer_id = ? AND id = ?", old, app, "sess-pinned")
	s.Require().NoError(err)

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)
	s.EqualValues(2, counts.Sessions)

	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-live-hb"), "fresh heartbeat keeps running session alive")
	s.Equal(1, s.shardRowCount("session_heartbeats", "session_id = ?", "sess-live-hb"), "live session heartbeat is preserved")
	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-pinned"), "pinned session is exempt from retention pruning")
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-expired-hb"), "expired heartbeat session is pruned")
	s.Equal(0, s.shardRowCount("session_heartbeats", "session_id = ?", "sess-expired-hb"), "pruned session heartbeat is removed")
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-no-hb"), "unpinned session without heartbeat is pruned")
}

func (s *StoreSuite) TestPruneShardConversationsPreservesRejectedRequestsAndUnhomedStatsWindow() {
	now := s.base
	days91 := now.Add(-91 * 24 * time.Hour)
	days401 := now.Add(-401 * 24 * time.Hour)
	app := "ret-req-app"

	// 1. 401d shipped row -> always pruned.
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt",
		StartedAt: days401, Success: true, ToShip: false, ShipError: "",
	}))
	// 2. 401d rejected billing row (to_ship=false, ship_error set) -> ALWAYS preserved for reship!
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt",
		StartedAt: days401, Success: true, ToShip: false, ShipError: "rejected",
	}))
	// 3. 91d shipped row -> preserved on unhomed (!StatsShipped, inside 400d stats window), pruned on sharded (StatsShipped).
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt",
		StartedAt: days91, Success: true, ToShip: false, ShipError: "",
	}))

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)

	s.Equal(1, s.shardRowCount("requests", "customer_id = ? AND ship_error = 'rejected'", app),
		"rejected billing rows must be preserved until reshipped")
	s.Equal(0, s.shardRowCount("requests", "customer_id = ? AND started_at = ? AND ship_error = ''", app, days401),
		"shipped requests older than 400d are pruned")

	if s.store.StatsShipped() {
		s.EqualValues(2, counts.Requests)
		s.Equal(0, s.shardRowCount("requests", "customer_id = ? AND started_at = ?", app, days91),
			"sharded deployments prune shipped requests at the normal retention cutoff")
	} else {
		s.EqualValues(1, counts.Requests)
		s.Equal(1, s.shardRowCount("requests", "customer_id = ? AND started_at = ?", app, days91),
			"unhomed deployments preserve requests inside the 400-day stats window")
	}
}

func (s *StoreSuite) TestPruneShardConversationsRotatesCursorAcrossCustomersBeyondMaxBatches() {
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)

	// ret-rot-0 has only recent data (empty for pruning) and must not consume budget.
	s.seedSessionWithChildren("ret-rot-0", "sess-rot-0", recent)
	// ret-rot-1..4 each have 1 expired session; MaxBatches=2 can prune only 2 per tick.
	for _, suffix := range []string{"1", "2", "3", "4"} {
		s.seedSessionWithChildren("ret-rot-"+suffix, "sess-rot-"+suffix, old)
	}

	opts := ConversationPruneOptions{SessionBatchSize: 1, BatchSize: 10, MaxBatches: 2}

	// Tick 1 prunes ret-rot-1 and ret-rot-2.
	counts1, err := s.store.PruneShardConversations(s.ctx, now, opts)
	s.Require().NoError(err)
	s.EqualValues(2, counts1.Sessions)
	s.Equal(0, s.shardRowCount("agent_sessions", "id IN ('sess-rot-1', 'sess-rot-2')"))
	s.Equal(2, s.shardRowCount("agent_sessions", "id IN ('sess-rot-3', 'sess-rot-4')"))

	// Tick 2 rotates past ret-rot-2 and prunes ret-rot-3 and ret-rot-4 instead of starving them.
	counts2, err := s.store.PruneShardConversations(s.ctx, now, opts)
	s.Require().NoError(err)
	s.EqualValues(2, counts2.Sessions)
	s.Equal(0, s.shardRowCount("agent_sessions", "id IN ('sess-rot-3', 'sess-rot-4')"))
	s.Equal(1, s.shardRowCount("agent_sessions", "id = ?", "sess-rot-0"))
}

func (s *StoreSuite) TestPruneShardConversationsForgetsHiddenBranchMessageChanges() {
	if s.store.Sharded() {
		s.T().Skip("a shard's own tables record no changes (watchDataChanges)")
	}
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	recent := now.Add(-5 * 24 * time.Hour)
	app := "ret-changes-app"

	s.Require().NoError(s.store.StartDataCapture(s.ctx, app, time.Hour, time.Second))

	s.opened("sess-old-hidden", app, old, func(sess *AgentSession) {
		sess.UpdatedAt = old
		sess.LastResponseAt = &old
	})
	_, err := s.store.shard.ExecContext(s.ctx,
		"UPDATE agent_sessions SET created_at = ?, updated_at = ?, last_response_at = ? WHERE id = ?",
		old, old, old, "sess-old-hidden")
	s.Require().NoError(err)
	s.Require().NoError(s.store.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
		SessionID: "sess-old-hidden", OriginalMessageID: "msg-old-hidden", CustomerID: app,
		SwitchID: "sw-old", ChatCreatedAt: old, AuthorID: "user-1",
		Message: map[string]any{"text": "pruned-secret-words"},
	}}))

	s.opened("sess-new-hidden", app, recent, func(sess *AgentSession) {
		sess.UpdatedAt = recent
		sess.LastResponseAt = &recent
	})
	s.Require().NoError(s.store.BranchMessages.UpsertMany(s.ctx, []AgentBranchMessage{{
		SessionID: "sess-new-hidden", OriginalMessageID: "msg-new-hidden", CustomerID: app,
		SwitchID: "sw-new", ChatCreatedAt: recent, AuthorID: "user-1",
		Message: map[string]any{"text": "kept-secret-words"},
	}}))

	s.Require().NotEmpty(s.payloadsNaming(app, "pruned-secret-words"), "hidden message insert was recorded in data_changes")

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)
	s.EqualValues(1, counts.Sessions)

	s.Empty(s.payloadsNaming(app, "pruned-secret-words"), "pruned session's hidden message payload must be forgotten from data_changes")
	s.NotEmpty(s.payloadsNaming(app, "kept-secret-words"), "active session's hidden message payload stays recorded")
}

func (s *StoreSuite) TestPruneShardConversationsContinuesLaterTablesWhenEarlierTableErrors() {
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	app := "ret-err-app"

	s.Require().NoError(s.store.Calls.Start(s.ctx, &Call{
		ID: "call-fail", CustomerID: app, AgentID: "agent-1",
		CallType: "default", CallID: "c-fail", StartedAt: old, EndedAt: &old,
	}))
	recOld := &Recording{CustomerID: app, Modality: "stt"}
	s.Require().NoError(s.store.Recordings.Insert(s.ctx, recOld))
	_, err := s.store.shard.ExecContext(s.ctx, "UPDATE recordings SET created_at = ?, updated_at = ?, completed_at = ? WHERE id = ?", old, old, old, recOld.ID)
	s.Require().NoError(err)

	_, err = s.store.shard.ExecContext(s.ctx, `
		CREATE OR REPLACE FUNCTION fail_call_delete() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'simulated calls delete failure';
		END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER fail_call_delete_trg BEFORE DELETE ON calls FOR EACH ROW EXECUTE FUNCTION fail_call_delete();
	`)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, _ = s.store.shard.ExecContext(s.ctx, "DROP TRIGGER IF EXISTS fail_call_delete_trg ON calls; DROP FUNCTION IF EXISTS fail_call_delete();")
	})

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().Error(err, "errors from failing tables must be surfaced, not silently dropped")
	s.ErrorContains(err, "simulated calls delete failure")
	s.EqualValues(0, counts.Calls)
	s.EqualValues(1, counts.Recordings, "later tables must still be pruned when an earlier table fails")
	s.Equal(0, s.shardRowCount("recordings", "id = ?", recOld.ID))
}

func (s *StoreSuite) TestPruneGlobalConversationsPreservesChannelThreadsWithPendingScheduledTasks() {
	now := s.base
	old := now.Add(-91 * 24 * time.Hour)
	app := "ret-sched-thread-app"

	linkOldThread := func(channelID, threadKey string) {
		_, err := s.store.ChannelThreads.Link(s.ctx, &ChannelThread{
			ChannelID: channelID, CustomerID: app, ConnectorID: "sms",
			ProviderUnitID: "line-1", ThreadKey: threadKey, ConnectionID: "conn-1",
		})
		s.Require().NoError(err)
		_, err = s.store.global.ExecContext(s.ctx,
			"UPDATE channel_threads SET created_at = ?, last_inbound_at = ? WHERE channel_id = ?", old, old, channelID)
		s.Require().NoError(err)
	}

	linkOldThread("thread-active-task", "k-active")
	linkOldThread("thread-paused-task", "k-paused")
	linkOldThread("thread-completed-task", "k-completed")
	linkOldThread("thread-failed-task", "k-failed")
	linkOldThread("thread-no-task", "k-none")

	insertTask := func(id, channelID, state string) {
		nextRun := now.Add(10 * 24 * time.Hour)
		var nextRunPtr *time.Time
		if state == ScheduledTaskActive {
			nextRunPtr = &nextRun
		}
		_, err := s.store.global.ExecContext(s.ctx, `INSERT INTO scheduled_tasks
			(id, customer_id, config_id, user_id, title, instructions, channel_thread, start_local, timezone, next_run_at, state, created_at, updated_at)
			VALUES (?, ?, 'cfg-1', 'user-1', 'reminder', 'check in', ?, ?, 'UTC', ?, ?, ?, ?)`,
			id, app, channelID, nextRun.UTC(), nextRunPtr, state, old, old)
		s.Require().NoError(err)
	}

	insertTask("task-active", "thread-active-task", ScheduledTaskActive)
	insertTask("task-paused", "thread-paused-task", ScheduledTaskPaused)
	insertTask("task-completed", "thread-completed-task", ScheduledTaskCompleted)
	insertTask("task-failed", "thread-failed-task", ScheduledTaskFailed)

	counts, err := s.store.PruneGlobalConversations(s.ctx, now, ConversationPruneOptions{})
	s.Require().NoError(err)
	s.EqualValues(3, counts.ChannelThreads)

	s.Equal(1, s.globalRowCount("channel_threads", "channel_id = ?", "thread-active-task"), "active scheduled task must keep its thread")
	s.Equal(1, s.globalRowCount("channel_threads", "channel_id = ?", "thread-paused-task"), "paused scheduled task must keep its thread")
	s.Equal(0, s.globalRowCount("channel_threads", "channel_id = ?", "thread-completed-task"), "completed scheduled task does not block thread prune")
	s.Equal(0, s.globalRowCount("channel_threads", "channel_id = ?", "thread-failed-task"), "failed scheduled task does not block thread prune")
	s.Equal(0, s.globalRowCount("channel_threads", "channel_id = ?", "thread-no-task"), "thread with no scheduled task is pruned")
}

func (s *StoreSuite) TestPruneShardConversationsDeletesOldestExpiredRequestsFirst() {
	now := s.base
	oldest := now.Add(-420 * 24 * time.Hour)
	newerExpired := now.Add(-405 * 24 * time.Hour)
	app := "ret-req-order-app"

	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt",
		StartedAt: oldest, Success: true, ToShip: false,
	}))
	s.Require().NoError(insertRequest(s.ctx, s.store, &Request{
		CustomerID: app, Modality: "llm", Provider: "openai", Model: "gpt",
		StartedAt: newerExpired, Success: true, ToShip: false,
	}))

	counts, err := s.store.PruneShardConversations(s.ctx, now, ConversationPruneOptions{
		BatchSize:  1,
		MaxBatches: 1,
	})
	s.Require().NoError(err)
	s.EqualValues(1, counts.Requests)
	s.Equal(0, s.shardRowCount("requests", "customer_id = ? AND started_at = ?", app, oldest),
		"oldest expired request must be deleted first")
	s.Equal(1, s.shardRowCount("requests", "customer_id = ? AND started_at = ?", app, newerExpired),
		"newer expired request waits for the next batch")
}

type cancelAfterQueryHook struct {
	active  *atomic.Bool
	match   func(query string) bool
	cancel  context.CancelFunc
	fired   *atomic.Bool
}

func (h *cancelAfterQueryHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (h *cancelAfterQueryHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if h.active.Load() && h.match(event.Query) {
		h.fired.Store(true)
		h.cancel()
	}
}

func (s *StoreSuite) TestPruneShardConversationsCleansGlobalIndexesAfterPostCommitContextCancel() {
	if !s.store.Indexed() {
		s.T().Skip("global session_index/session_homes/call_index cleanup only runs on sharded/homed stores")
	}
	now := s.base
	old := now.Add(-100 * 24 * time.Hour)
	app := "ret-postcommit-app"

	s.seedSessionWithChildren(app, "sess-postcommit", old)
	s.Require().NoError(s.store.Calls.Start(s.ctx, &Call{
		ID: "call-postcommit", CustomerID: app, AgentID: "agent-1",
		CallType: "default", CallID: "c-postcommit", StartedAt: old, EndedAt: &old,
	}))
	s.Require().NoError(s.store.ShipIndex(s.ctx, now))
	s.Require().Equal(1, s.globalRowCount("session_index", "customer_id = ? AND id = ?", app, "sess-postcommit"))
	s.Require().Equal(1, s.globalRowCount("session_homes", "customer_id = ? AND session_id = ?", app, "sess-postcommit"))
	s.Require().Equal(1, s.globalRowCount("call_index", "customer_id = ? AND id = ?", app, "call-postcommit"))

	// Cancel ctx immediately after the shard session transaction commits, before global cleanup runs.
	sessCtx, cancelSess := context.WithCancel(s.ctx)
	defer cancelSess()
	var sessActive, sessFired atomic.Bool
	sessActive.Store(true)
	s.T().Cleanup(func() { sessActive.Store(false) })
	s.store.shard.AddQueryHook(&cancelAfterQueryHook{
		active: &sessActive,
		match:  func(q string) bool { return strings.EqualFold(strings.TrimSpace(q), "COMMIT") },
		cancel: cancelSess,
		fired:  &sessFired,
	})

	deletedSessions, _, err := s.store.pruneSessionBatch(sessCtx, app, now.Add(-90*24*time.Hour), 10)
	sessActive.Store(false)
	s.Require().NoError(err, "post-commit global index cleanup must succeed even when ctx cancels after commit")
	s.True(sessFired.Load(), "hook must have canceled ctx on shard COMMIT")
	s.ErrorIs(sessCtx.Err(), context.Canceled)
	s.EqualValues(1, deletedSessions)
	s.Equal(0, s.shardRowCount("agent_sessions", "id = ?", "sess-postcommit"))
	s.Equal(0, s.globalRowCount("session_index", "customer_id = ? AND id = ?", app, "sess-postcommit"))
	s.Equal(0, s.globalRowCount("session_homes", "customer_id = ? AND session_id = ?", app, "sess-postcommit"))

	// Cancel ctx immediately after the shard call DELETE ... RETURNING commits, before call_index cleanup runs.
	callCtx, cancelCall := context.WithCancel(s.ctx)
	defer cancelCall()
	var callActive, callFired atomic.Bool
	callActive.Store(true)
	s.T().Cleanup(func() { callActive.Store(false) })
	s.store.shard.AddQueryHook(&cancelAfterQueryHook{
		active: &callActive,
		match:  func(q string) bool { return strings.Contains(q, "DELETE FROM calls AS c") },
		cancel: cancelCall,
		fired:  &callFired,
	})

	deletedCalls, err := s.store.pruneCallBatch(callCtx, app, now.Add(-90*24*time.Hour), 10)
	callActive.Store(false)
	s.Require().NoError(err, "post-commit call_index cleanup must succeed even when ctx cancels after commit")
	s.True(callFired.Load(), "hook must have canceled ctx after shard calls DELETE")
	s.ErrorIs(callCtx.Err(), context.Canceled)
	s.EqualValues(1, deletedCalls)
	s.Equal(0, s.shardRowCount("calls", "id = ?", "call-postcommit"))
	s.Equal(0, s.globalRowCount("call_index", "customer_id = ? AND id = ?", app, "call-postcommit"))
}
