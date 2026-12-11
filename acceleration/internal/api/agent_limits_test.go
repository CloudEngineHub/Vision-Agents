//go:build integration

package api

import (
	"net/http"
	"testing"
)

// AgentLimitsSuite covers agent config limits (max_concurrent, max_duration_seconds,
// max_idle_timeout_seconds) across configs, sync, and live sessions.
type AgentLimitsSuite struct {
	RouterSuite
}

func TestAgentLimitsSuite(t *testing.T) {
	runSuite(t, new(AgentLimitsSuite))
}

func (s *AgentLimitsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *AgentLimitsSuite) TestLimitsSurviveCreatePatchAndSync() {
	var created AgentConfig
	status := s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "voice-support",
		"mode": "voice",
		"limits": map[string]any{
			"max_concurrent":           50,
			"max_duration_seconds":     1800,
			"max_idle_timeout_seconds": 90,
		},
	}, &created)
	s.Require().Equal(http.StatusCreated, status)
	s.Require().NotNil(created.Limits)
	s.Equal(50, value(created.Limits.MaxConcurrent))
	s.Equal(1800, value(created.Limits.MaxDurationSeconds))
	s.Equal(90, value(created.Limits.MaxIdleTimeoutSeconds))

	var patched AgentConfig
	status = s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id, map[string]any{
		"limits": map[string]any{
			"max_concurrent":       0,
			"max_duration_seconds": 0,
		},
	}, &patched)
	s.Require().Equal(http.StatusOK, status)
	s.Require().NotNil(patched.Limits)
	s.Require().NotNil(patched.Limits.MaxConcurrent)
	s.Equal(0, *patched.Limits.MaxConcurrent)
	s.Require().NotNil(patched.Limits.MaxDurationSeconds)
	s.Equal(0, *patched.Limits.MaxDurationSeconds)
	s.Nil(patched.Limits.MaxIdleTimeoutSeconds, "sent limits replaces stored limits whole")

	// Omitting limits on PATCH leaves stored limits untouched.
	var kept AgentConfig
	status = s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id, map[string]any{
		"instructions": "updated",
	}, &kept)
	s.Require().Equal(http.StatusOK, status)
	s.Require().NotNil(kept.Limits)
	s.Require().NotNil(kept.Limits.MaxConcurrent)
	s.Equal(0, *kept.Limits.MaxConcurrent)

	// Sending an empty limits object resets every limit back to router defaults.
	var cleared AgentConfig
	status = s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id, map[string]any{
		"limits": map[string]any{},
	}, &cleared)
	s.Require().Equal(http.StatusOK, status)
	s.Nil(cleared.Limits, "empty limits object resets stored limits back to defaults")

	// Syncing with limits sets them, omitting leaves them, and {} clears them even on matching hash.
	var synced SyncAgentResult
	status = s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name":   "voice-support",
		"hash":   "v1",
		"limits": map[string]any{"max_concurrent": 20, "max_duration_seconds": 600},
	}, &synced)
	s.Require().Equal(http.StatusOK, status)
	s.Require().NotNil(synced.Config.Limits)
	s.Equal(20, value(synced.Config.Limits.MaxConcurrent))
	s.Equal(600, value(synced.Config.Limits.MaxDurationSeconds))

	var clearedBySync SyncAgentResult
	status = s.serverClient.do(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name":   "voice-support",
		"hash":   "v1",
		"limits": map[string]any{},
	}, &clearedBySync)
	s.Require().Equal(http.StatusOK, status)
	s.False(clearedBySync.Unchanged, "clearing limits with {} must not be skipped on matching hash")
	s.Nil(clearedBySync.Config.Limits)
}

func (s *AgentLimitsSuite) TestZeroMaxIdleTimeoutIsRefused() {
	status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "bad-idle",
		"mode": "voice",
		"limits": map[string]any{
			"max_idle_timeout_seconds": 0,
		},
	})
	s.Equal(http.StatusBadRequest, status)
}

func (s *AgentLimitsSuite) TestMaxConcurrentEnforcesCapWith429() {
	var created AgentConfig
	status := s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name":   "capped-agent",
		"mode":   "text",
		"limits": map[string]any{"max_concurrent": 1},
	}, &created)
	s.Require().Equal(http.StatusCreated, status)

	first := s.serverClient.createSession(CreateSessionRequest{ConfigId: &created.Id})
	firstStopped := false
	s.T().Cleanup(func() {
		if !firstStopped {
			s.serverClient.stopSession(first.Id)
		}
	})

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", map[string]any{
		"config_id": created.Id,
	})
	s.Equal(http.StatusTooManyRequests, status, string(body))
	s.Contains(string(body), string(codeConcurrencyLimited))

	// POST /v1/agents/runs must also return 429 concurrency_limited rather than 500.
	runStatus, runBody := s.serverClient.call(http.MethodPost, "/v1/agents/runs", map[string]any{
		"config_id": created.Id,
		"input":     "hello",
	})
	s.Equal(http.StatusTooManyRequests, runStatus, string(runBody))
	s.Contains(string(runBody), string(codeConcurrencyLimited))

	s.serverClient.stopSession(first.Id)
	firstStopped = true

	second := s.serverClient.createSession(CreateSessionRequest{ConfigId: &created.Id})
	s.serverClient.stopSession(second.Id)
}

func (s *AgentLimitsSuite) TestMaxDurationCanBeOverriddenOnCreateAndUpdatedViaPatch() {
	var created AgentConfig
	status := s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name":   "timed-agent",
		"mode":   "voice",
		"limits": map[string]any{"max_duration_seconds": 1800},
	}, &created)
	s.Require().Equal(http.StatusCreated, status)

	override := 600
	opened := s.serverClient.createSession(CreateSessionRequest{
		ConfigId:           &created.Id,
		MaxDurationSeconds: &override,
	})
	s.T().Cleanup(func() { s.serverClient.stopSession(opened.Id) })
	s.Require().NotNil(opened.MaxDurationSeconds)
	s.Equal(600, *opened.MaxDurationSeconds)

	unlimited := 0
	updated := s.serverClient.updateSession(opened.Id, UpdateSessionRequest{
		MaxDurationSeconds: &unlimited,
	})
	s.Require().NotNil(updated.MaxDurationSeconds)
	s.Equal(0, *updated.MaxDurationSeconds)
}
