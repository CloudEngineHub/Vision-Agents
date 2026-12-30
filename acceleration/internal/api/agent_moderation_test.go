//go:build integration

package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentmoderation/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type AgentModerationSuite struct {
	RouterSuite
}

func TestAgentModerationSuite(t *testing.T) {
	runSuite(t, new(AgentModerationSuite))
}

func (s *AgentModerationSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func activePolicy(key string, async bool) getstream.ConfigResponse {
	return getstream.ConfigResponse{
		Key:   key,
		Async: async,
		AiTextConfig: &getstream.AITextConfig{
			Enabled: getstream.PtrTo(true),
			Rules:   []getstream.BodyguardRule{{Action: getstream.PtrTo("bounce"), Label: "harassment"}},
		},
	}
}

func (s *AgentModerationSuite) TestConfigCRUDPatchAndSyncPreserveAndUpdateModeration() {
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, ModerationEnabled: true, AIModerationEnabled: getstream.PtrTo(true)})
	own.SetModerationConfigs([]getstream.ConfigResponse{activePolicy("chat:agent", false)})

	// Create with moderation: true.
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "moderated-agent", "mode": "text", "moderation": true,
	}, &created))
	s.True(created.Moderation)

	// PUT without moderation preserves stored true.
	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id, map[string]any{
		"name": "moderated-agent", "mode": "text",
	}, &updated))
	s.True(updated.Moderation)

	// PATCH sets moderation to false.
	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id, map[string]any{
		"moderation": false,
	}, &patched))
	s.False(patched.Moderation)

	// Sync with hash and moderation: true writes even if hash matches on next call when moderation differs.
	hash := s.utils.uuid()
	var synced SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "moderated-agent", "hash": hash, "mode": "text", "moderation": true,
	}, &synced))
	s.False(synced.Unchanged)
	s.True(synced.Config.Moderation)
	s.Empty(synced.Warnings)

	// Same hash without moderation preserves stored true and is unchanged.
	var unchanged SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "moderated-agent", "hash": hash, "mode": "text",
	}, &unchanged))
	s.True(unchanged.Unchanged)
	s.True(unchanged.Config.Moderation)
	s.Empty(unchanged.Warnings)

	// Same hash with moderation: false detects moderationDiffers and writes.
	var turnedOff SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "moderated-agent", "hash": hash, "mode": "text", "moderation": false,
	}, &turnedOff))
	s.False(turnedOff.Unchanged)
	s.False(turnedOff.Config.Moderation)
	s.Require().NotEmpty(turnedOff.Warnings, "explicit chat:agent policy with moderation: false must warn")
	s.Contains(turnedOff.Warnings[0], "moderation: true")
}

func (s *AgentModerationSuite) TestSyncWarnsOnBothWriteAndUnchangedPathsWhenStreamModerationIsNotActive() {
	own := s.giveApp(s.customerID(), 4243, "own-key-2")
	own.SetApp(chattest.App{ID: 4243, ModerationEnabled: true, AIModerationEnabled: getstream.PtrTo(false)})
	own.SetModerationConfigs([]getstream.ConfigResponse{activePolicy("chat:agent", false)})

	hash := s.utils.uuid()
	var first SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "warn-agent", "hash": hash, "mode": "text", "moderation": true,
	}, &first))
	s.False(first.Unchanged)
	s.Require().NotEmpty(first.Warnings)
	s.Contains(first.Warnings[0], "ai_moderation_enabled")

	// Unchanged-hash path must still emit the moderation warning.
	var second SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "warn-agent", "hash": hash, "mode": "text", "moderation": true,
	}, &second))
	s.True(second.Unchanged)
	s.Require().NotEmpty(second.Warnings)
	s.Contains(second.Warnings[0], "ai_moderation_enabled")

	// Switching to an async active policy warns about async on unchanged sync.
	own.SetApp(chattest.App{ID: 4243, ModerationEnabled: true, AIModerationEnabled: getstream.PtrTo(true)})
	own.SetModerationConfigs([]getstream.ConfigResponse{activePolicy("chat:agent", true)})
	var third SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "warn-agent", "hash": hash, "mode": "text", "moderation": true,
	}, &third))
	s.True(third.Unchanged)
	s.Require().NotEmpty(third.Warnings)
	s.Contains(third.Warnings[0], "async: true")
}

func (s *AgentModerationSuite) TestModerationStatusAndTestEndpoints() {
	own := s.giveApp(s.customerID(), 4244, "own-key-3")
	own.SetApp(chattest.App{ID: 4244, ModerationEnabled: true, AIModerationEnabled: getstream.PtrTo(true)})
	own.SetModerationConfigs([]getstream.ConfigResponse{activePolicy("chat:agent", false)})
	own.SetModerationCheck(func(body map[string]any) map[string]any {
		return map[string]any{
			"recommended_action": "bounce",
			"status":             "completed",
			"item": map[string]any{
				"config_key": "chat:agent",
				"flags":      []map[string]any{{"labels": []string{"harassment"}}},
			},
		}
	})

	var cfg AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "status-agent", "mode": "text", "moderation": true,
	}, &cfg))

	// GET status
	var status payload.AgentModerationStatus
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+cfg.Id+"/moderation/status", nil, &status))
	s.True(status.Enabled)
	s.True(status.Active)
	s.Equal("chat:agent", status.PolicyKey)
	s.Equal([]string{"ai_text"}, status.Engines)
	s.False(status.Async)
	s.Empty(status.Warnings)
	s.Equal(moderator.ReasonActive, status.Reason)

	// POST test with empty body (uses canonical default test phrase)
	var tested payload.TestAgentModerationResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/configs/"+cfg.Id+"/moderation/test", map[string]any{}, &tested))
	s.True(tested.Active)
	s.Equal("chat:agent", tested.PolicyKey)
	s.Equal("bounce", tested.Action)
	s.Equal([]string{"harassment"}, tested.Labels)
	s.Equal(moderator.ReasonActive, tested.Reason)

	// POST test with explicit text
	var testedCustom payload.TestAgentModerationResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/configs/"+cfg.Id+"/moderation/test", map[string]any{
		"text": "custom probe phrase",
	}, &testedCustom))
	s.Equal("bounce", testedCustom.Action)

	// Unknown config returns 404 not_found.
	st, detail := s.serverClient.failureDetail(http.MethodGet, "/v1/agents/configs/does-not-exist/moderation/status", nil)
	s.Equal(http.StatusNotFound, st)
	s.Equal(errcode.NotFound, detail.Code)
	st, detail = s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs/does-not-exist/moderation/test", map[string]any{})
	s.Equal(http.StatusNotFound, st)
	s.Equal(errcode.NotFound, detail.Code)

	// End-user client device is refused with 403 server_side_only.
	st, detail = s.client.failureDetail(http.MethodGet, "/v1/agents/configs/"+cfg.Id+"/moderation/status", nil)
	s.Equal(http.StatusForbidden, st)
	s.Equal(codeServerSideOnly, detail.Code)
	st, detail = s.client.failureDetail(http.MethodPost, "/v1/agents/configs/"+cfg.Id+"/moderation/test", map[string]any{})
	s.Equal(http.StatusForbidden, st)
	s.Equal(codeServerSideOnly, detail.Code)
}

func (s *AgentModerationSuite) TestModerationBlockedFrameAndDeveloperLogAreEmitted() {
	frame, ok := toSessionFrame(conversation.ModerationBlocked{
		CID:       "agent:sess-1",
		MessageID: "msg-1",
		CommandID: "req-1",
		Role:      "assistant",
		Action:    "bounce",
		Labels:    []string{"toxicity"},
	})
	s.Require().True(ok)
	s.Equal("moderation_blocked", frame["type"])
	s.Equal("agent:sess-1", frame["conversation_id"])
	s.Equal("msg-1", frame["message_id"])
	s.Equal("req-1", frame["request_id"])
	s.Equal("assistant", frame["role"])
	s.Equal("bounce", frame["action"])
	s.Equal([]string{"toxicity"}, frame["labels"])

	// End-to-end session with moderation: true and Stream Chat bouncing the user message records an agent_logs row.
	own := s.giveApp(s.customerID(), 4245, "own-key-4")
	own.SetModeration(func(text string, force bool) (string, []string) {
		if force && text == "bounce me" {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})
	var cfg AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "log-mod-agent", "mode": "text", "moderation": true,
	}, &cfg))

	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &cfg.Id})
	var receipt CommandReceipt
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond", map[string]any{
		"text": "bounce me", "request_id": "req-bounce-log",
	}, &receipt))
	s.Equal("failed", receipt.State)
	s.Empty(receipt.AssistantMessageId)

	var blockedLogID int64
	s.Require().Eventually(func() bool {
		rows, err := s.store.AgentLogs.Select(s.T().Context(), s.customerID(), store.AgentLogFilter{
			SessionID: opened.Id, Limit: 50,
		})
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.EventType == "moderation_blocked" {
				blockedLogID = row.ID
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)

	logged, err := s.store.AgentLogs.Get(s.T().Context(), s.customerID(), blockedLogID)
	s.Require().NoError(err)
	s.Equal("warn", logged.Severity)
	s.Equal("system", logged.Source)
	s.Equal("user", logged.Details["role"])
	s.Equal("bounce", logged.Details["action"])
	s.Equal("harassment", logged.Details["labels"])
	s.Equal("req-bounce-log", logged.Details["message_id"])
	s.Equal("req-bounce-log", logged.Details["request_id"])
}

func (s *AgentModerationSuite) TestModerationStatusAndTestEnforceCrossTenantIsolation() {
	customerA := s.customerID()
	ownA := s.giveApp(customerA, 4246, "own-key-a")
	ownA.SetApp(chattest.App{ID: 4246, ModerationEnabled: true, AIModerationEnabled: getstream.PtrTo(true)})
	ownA.SetModerationConfigs([]getstream.ConfigResponse{activePolicy("chat:agent", false)})

	var cfgA AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "tenant-a-agent", "mode": "text", "moderation": true,
	}, &cfgA))
	beforeReqs := len(ownA.Requests(ownA.Key))

	// Switch to a second customer B and attempt to access customer A's config ID.
	appB := s.data.createApp()
	s.useApp(appB)

	st, detail := s.serverClient.failureDetail(http.MethodGet, "/v1/agents/configs/"+cfgA.Id+"/moderation/status", nil)
	s.Equal(http.StatusNotFound, st)
	s.Equal(errcode.NotFound, detail.Code)

	st, detail = s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs/"+cfgA.Id+"/moderation/test", map[string]any{
		"text": "probe",
	})
	s.Equal(http.StatusNotFound, st)
	s.Equal(errcode.NotFound, detail.Code)

	s.Equal(beforeReqs, len(ownA.Requests(ownA.Key)), "customer A's Stream app must never be queried by customer B")
}

func (s *AgentModerationSuite) TestBlockedUnkeyedResponseAndBlockedEditReturnFailedAndKeepPreviousBranch() {
	own := s.giveApp(s.customerID(), 4247, "own-key-5")
	own.SetModeration(func(text string, force bool) (string, []string) {
		if force && (strings.Contains(text, "bounce unkeyed") || strings.Contains(text, "bounce edit")) {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})

	var cfg AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "responses-mod-agent", "mode": "text", "moderation": true,
	}, &cfg))

	// 1. Unkeyed POST /responses (no request_id) returns status: "failed" when blocked.
	unkeyedSession := s.serverClient.createSession(CreateSessionRequest{ConfigId: &cfg.Id})
	var unkeyedResp AgentResponse
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+unkeyedSession.Id+"/responses", map[string]any{
		"text": "bounce unkeyed",
	}, &unkeyedResp))
	s.Equal(AgentResponseStatusFailed, unkeyedResp.Status)
	s.Empty(unkeyedResp.Id)

	// 2. Edit (replaces) with blocked text returns status: "failed" and leaves the previous branch intact.
	branchSession := s.client.createSession(CreateSessionRequest{ConfigId: &cfg.Id})
	req1 := s.utils.uuid()
	var first AgentResponse
	s.Require().Equal(http.StatusAccepted, s.client.do(http.MethodPost, "/v1/agents/sessions/"+branchSession.Id+"/responses", map[string]any{
		"text": "hello original", "request_id": req1,
	}, &first))
	s.Require().NotEmpty(first.Id)

	// Wait for the first turn to complete and flush both messages to Stream Chat.
	channelID := strings.TrimPrefix(value(branchSession.ConversationId), "agent:")
	s.Require().Eventually(func() bool {
		var receipt CommandReceipt
		if s.serverClient.actingFor(s.client).do(http.MethodGet,
			"/v1/agents/sessions/"+branchSession.Id+"/commands/"+req1, nil, &receipt) != http.StatusOK ||
			receipt.State != "completed" {
			return false
		}
		return len(own.Visible(channelID)) == 2
	}, settleFor, 10*time.Millisecond)

	visibleBefore := own.Visible(channelID)
	s.Require().Len(visibleBefore, 2, "original question and answer should be visible before edit")

	reqEdit := s.utils.uuid()
	var edited AgentResponse
	s.Require().Equal(http.StatusAccepted, s.client.do(http.MethodPost, "/v1/agents/sessions/"+branchSession.Id+"/responses", map[string]any{
		"text": "bounce edit", "request_id": reqEdit, "replaces": first.Id,
	}, &edited))
	s.Equal(AgentResponseStatusFailed, edited.Status)
	s.Empty(edited.Id)
	s.Nil(edited.RewoundTo)

	// The original messages and active response must remain intact (not rewound).
	s.Equal(visibleBefore, own.Visible(channelID), "blocked edit must not rewind the channel")
	storedResp, err := s.store.Responses.Get(s.T().Context(), s.customerID(), branchSession.Id, first.Id)
	s.Require().NoError(err)
	s.Nil(storedResp.RewoundAt, "original response must remain on the active path")
}

func (s *AgentModerationSuite) TestDispatchTextDoesNotDispatchBlockedMessageToWorker() {
	own := s.giveApp(s.customerID(), 4248, "own-key-6")
	own.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "banned dispatch") {
			return "bounce", []string{"toxicity"}
		}
		return "keep", nil
	})

	worker, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 4})
	defer release()

	cfg := store.AgentConfig{
		CustomerID: s.customerID(), Name: "dispatch-mod-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "en-low-latency"},
		Dispatch: store.AgentDispatch{Text: true}, Moderation: true,
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.T().Context(), &cfg))
	opened := s.client.createSession(CreateSessionRequest{Agent: &cfg.Name})

	watching := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.T().Cleanup(func() { _ = watching.Close() })
	cmdID := s.utils.uuid()
	s.Require().NoError(watching.WriteJSON(frame{
		"type": "respond", "request_id": cmdID, "text": "banned dispatch message",
	}))

	// Wait for moderation_blocked frame on the WebSocket.
	s.Require().NoError(watching.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var received map[string]any
		s.Require().NoError(watching.ReadJSON(&received))
		if received["type"] == "moderation_blocked" {
			s.Equal("user", received["role"])
			s.Equal(cmdID, received["request_id"])
			break
		}
	}

	// Worker must NEVER receive the blocked message.
	select {
	case msg := <-worker.Messages():
		s.Fail("dispatch worker must not receive a moderation-blocked message", "got: %+v", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

func (s *AgentModerationSuite) TestBlockedTurn1EditRestoresBranchWhenPrecheckFailsOpen() {
	s.assertBlockedTurn1EditRestoresBranch("bounce", 4249, "own-key-7", "turn1-fallback-mod-agent")
}

func (s *AgentModerationSuite) TestRemovedTurn1EditRestoresBranchWhenPrecheckFailsOpen() {
	s.assertBlockedTurn1EditRestoresBranch("remove", 4251, "own-key-9", "turn1-remove-fallback-mod-agent")
}

func (s *AgentModerationSuite) assertBlockedTurn1EditRestoresBranch(action string, appID int64, appKey, agentName string) {
	own := s.giveApp(s.customerID(), appID, appKey)
	// Force /api/v2/moderation/check to fail with HTTP 500 so PrecheckModeration fails open
	// and exercises the post-Rewind SendMessage block + Turn 1 branch restoration fallback.
	own.SetModerationCheck(func(map[string]any) map[string]any {
		return nil
	})
	own.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "blocked turn 1 edit") {
			return action, []string{"harassment"}
		}
		return "keep", nil
	})

	var cfg AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": agentName, "mode": "text", "moderation": true,
	}, &cfg))

	branchSession := s.client.createSession(CreateSessionRequest{ConfigId: &cfg.Id})
	req1 := s.utils.uuid()
	var first AgentResponse
	s.Require().Equal(http.StatusAccepted, s.client.do(http.MethodPost, "/v1/agents/sessions/"+branchSession.Id+"/responses", map[string]any{
		"text": "hello original turn 1", "request_id": req1,
	}, &first))
	s.Require().NotEmpty(first.Id)

	channelID := strings.TrimPrefix(value(branchSession.ConversationId), "agent:")
	s.Require().Eventually(func() bool {
		var receipt CommandReceipt
		if s.serverClient.actingFor(s.client).do(http.MethodGet,
			"/v1/agents/sessions/"+branchSession.Id+"/commands/"+req1, nil, &receipt) != http.StatusOK ||
			receipt.State != "completed" {
			return false
		}
		return len(own.Visible(channelID)) == 2
	}, settleFor, 10*time.Millisecond)

	beforeIDs := own.Visible(channelID)
	s.Require().Len(beforeIDs, 2)
	beforeTexts := []string{
		own.Message(beforeIDs[0])["text"].(string),
		own.Message(beforeIDs[1])["text"].(string),
	}

	// Edit Turn 1 (ParentResponseID == "") with text that PrecheckModeration misses (500)
	// and SendMessage blocks with the given action ("bounce" or "remove").
	reqEdit := s.utils.uuid()
	var edited AgentResponse
	s.Require().Equal(http.StatusAccepted, s.client.do(http.MethodPost, "/v1/agents/sessions/"+branchSession.Id+"/responses", map[string]any{
		"text": "blocked turn 1 edit", "request_id": reqEdit, "replaces": first.Id,
	}, &edited))
	s.Equal(AgentResponseStatusFailed, edited.Status)
	s.Empty(edited.Id)
	s.Nil(edited.RewoundTo, "restored branch must not report rewound")

	// A "remove"-persisted error message must be hard-deleted so no orphan placeholder remains.
	s.Nil(own.Message(reqEdit), "blocked edit message must not remain stored in the channel")

	// Turn 1's question and answer must be visible again in the channel.
	afterIDs := own.Visible(channelID)
	s.Require().Len(afterIDs, 2, "Turn 1 question and answer must remain visible after fallback restore")
	afterTexts := []string{
		own.Message(afterIDs[0])["text"].(string),
		own.Message(afterIDs[1])["text"].(string),
	}
	s.Equal(beforeTexts, afterTexts)

	// Turn 1 must remain active in the response tree.
	storedResp, err := s.store.Responses.Get(s.T().Context(), s.customerID(), branchSession.Id, first.Id)
	s.Require().NoError(err)
	s.Nil(storedResp.RewoundAt, "Turn 1 response must remain active after fallback restore")

	// A subsequent Turn 2 must chain off Turn 1 (proving s.leaf was restored to first.Id).
	req2 := s.utils.uuid()
	var second AgentResponse
	s.Require().Equal(http.StatusAccepted, s.client.do(http.MethodPost, "/v1/agents/sessions/"+branchSession.Id+"/responses", map[string]any{
		"text": "follow up turn 2", "request_id": req2,
	}, &second))
	s.Require().NotEmpty(second.Id)
	s.Require().Eventually(func() bool {
		row, getErr := s.store.Responses.Get(s.T().Context(), s.customerID(), branchSession.Id, second.Id)
		return getErr == nil && row.ParentResponseID == first.Id
	}, settleFor, 10*time.Millisecond, "s.leaf must remain at Turn 1 after blocked Turn 1 edit fallback")
}

func (s *AgentModerationSuite) TestDispatchTextMaskedMessageAcceptedByWorkerRespond() {
	own := s.giveApp(s.customerID(), 4250, "own-key-8")
	own.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "123-45-6789") {
			return "mask", strings.ReplaceAll(text, "123-45-6789", "***"), []string{"pii"}
		}
		return "", "", nil
	})

	worker, release := s.dispatch.Register(s.customerID(), dispatch.Registration{Capacity: 4})
	defer release()

	cfg := store.AgentConfig{
		CustomerID: s.customerID(), Name: "dispatch-mask-" + s.utils.uuid(),
		Mode: store.AgentModeText, Models: store.AgentModels{LLM: "en-low-latency"},
		Dispatch: store.AgentDispatch{Text: true}, Moderation: true,
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.T().Context(), &cfg))
	opened := s.client.createSession(CreateSessionRequest{Agent: &cfg.Name})

	watching := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.T().Cleanup(func() { _ = watching.Close() })
	cmdID := s.utils.uuid()
	s.Require().NoError(watching.WriteJSON(frame{
		"type": "respond", "request_id": cmdID, "text": "my ssn is 123-45-6789",
	}))

	var handed dispatch.Message
	select {
	case handed = <-worker.Messages():
	case <-time.After(settleFor):
		s.FailNow("dispatch worker did not receive masked message")
	}
	s.Equal(cmdID, handed.CommandID)
	s.Equal("my ssn is ***", handed.Text)

	var answering AgentResponse
	s.Require().Equal(http.StatusAccepted, s.serverClient.actingFor(s.client).do(
		http.MethodPost, "/v1/agents/sessions/"+handed.SessionID+"/responses",
		CreateResponseRequest{RequestId: &handed.CommandID, Text: handed.Text}, &answering))
	s.NotEmpty(answering.Id)
	s.Require().Eventually(func() bool {
		var receipt CommandReceipt
		return s.serverClient.actingFor(s.client).do(http.MethodGet,
			"/v1/agents/sessions/"+opened.Id+"/commands/"+cmdID, nil, &receipt) == http.StatusOK &&
			receipt.State == "completed"
	}, settleFor, 10*time.Millisecond)
}
