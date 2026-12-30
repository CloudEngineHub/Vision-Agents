//go:build integration

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/transitional"
)

// SessionReopenSettingsSuite covers what a conversation carried on keeps of what its caller
// opened it with, the tool_timeout_ms and the declared tools, and what resumeSession says
// over them. A stopped session is no longer held, so the next request carries it on from its
// row, as a router that never held it would; one that ended here (endHere) is carried on from
// the spec it ran on. A fork keeps them as a conversation carried on does.
type SessionReopenSettingsSuite struct {
	RouterSuite
}

func TestSessionReopenSettingsSuite(t *testing.T) {
	// A database of its own: one of its tests puts a trigger on agent_sessions.
	runSuite(t, &SessionReopenSettingsSuite{RouterSuite: RouterSuite{database: "session_reopen_settings"}})
}

func (s *SessionReopenSettingsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SessionReopenSettingsSuite) TestAConversationCarriedOnFromItsRowKeepsItsToolTimeoutAndTools() {
	ended := s.endedWith(180_000, s.declared("lookup_order"))

	s.respond(ended)

	held := s.heldSpec(ended)
	s.Equal(180_000, held.ToolTimeoutMs)
	s.Equal(s.harnessTools("lookup_order"), held.Tools)
}

func (s *SessionReopenSettingsSuite) TestAConversationCarriedOnFromItsRowKeepsUnlimitedToolRounds() {
	request := textSession(nil)
	request.MaxToolRounds = pointerTo(-1)
	opened := s.serverClient.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	s.serverClient.stopSession(opened.Id)

	s.resume(opened.Id, ResumeSessionRequest{})

	s.Equal(-1, s.heldSpec(opened.Id).MaxToolRounds)
}

// Defect AI-4881: the row did not keep the memory, so the user's own conversation, kept under
// it, refused to open again: "created with different memory settings".
func (s *SessionReopenSettingsSuite) TestAUsersConversationWithMemoryCarriedOnFromItsRowKeepsItsMemory() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Memory = &SessionMemory{Enabled: true, UserId: &user.userID, AppId: pointerTo("shop"),
		Filter: &map[string]string{"company": "acme"}}
	backend := s.serverClient.actingFor(user)
	opened := backend.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	backend.stopSession(opened.Id)

	status, body := user.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})
	s.Require().Equal(http.StatusOK, status, string(body))

	s.Equal(session.MemorySpec{UserID: user.userID, AppID: "shop", Filter: map[string]string{"company": "acme"}},
		s.heldSpec(opened.Id).Memory)
}

// The memory user id a backend named for its user is kept when the user's device carries the
// conversation on from its row, as it is when the session ended in this process.
func (s *SessionReopenSettingsSuite) TestADeviceCarryingOnItsBackendsConversationFromItsRowKeepsTheMemoryTheBackendNamed() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Memory = &SessionMemory{Enabled: true, UserId: pointerTo("household-7")}
	backend := s.serverClient.actingFor(user)
	opened := backend.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	backend.stopSession(opened.Id)

	status, body := user.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})
	s.Require().Equal(http.StatusOK, status, string(body))

	s.Equal("household-7", s.heldSpec(opened.Id).Memory.UserID)
}

// A conversation opened without memory, its memory user id holding "*", is carried on from its
// row without memory again rather than refused.
func (s *SessionReopenSettingsSuite) TestAConversationOpenedWithoutItsWildcardMemoryCarriedOnFromItsRowStaysWithout() {
	request := textSession(nil)
	request.Memory = &SessionMemory{Enabled: true, UserId: pointerTo("ali*ce")}
	opened := s.serverClient.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	s.serverClient.stopSession(opened.Id)

	s.resume(opened.Id, ResumeSessionRequest{})

	s.Empty(s.heldSpec(opened.Id).Memory.UserID)
}

func (s *SessionReopenSettingsSuite) TestAResumeWithNothingToSayCarriesItOnWithWhatItRanWith() {
	ended := s.endedWith(180_000, s.declared("lookup_order"))

	s.resume(ended, ResumeSessionRequest{})

	held := s.heldSpec(ended)
	s.Equal(180_000, held.ToolTimeoutMs)
	s.Equal(s.harnessTools("lookup_order"), held.Tools)
}

func (s *SessionReopenSettingsSuite) TestAResumesToolTimeoutWinsOverTheOneItRanWith() {
	ended := s.endedWith(180_000, nil)

	s.resume(ended, ResumeSessionRequest{ToolTimeoutMs: pointerTo(60_000)})

	s.Equal(60_000, s.heldSpec(ended).ToolTimeoutMs)
	s.Eventually(func() bool { return s.storedToolTimeout(ended) == 60_000 }, settleFor, 20*time.Millisecond,
		"the row keeps the resume's, for the next time it is carried on")
}

func (s *SessionReopenSettingsSuite) TestAResumesToolsWinOverTheOnesItWasOpenedWith() {
	ended := s.endedWith(0, s.declared("lookup_order"))

	s.resume(ended, ResumeSessionRequest{Tools: s.declared("book_flight")})

	s.Equal(s.harnessTools("book_flight"), s.heldSpec(ended).Tools)
}

func (s *SessionReopenSettingsSuite) TestAResumeWithNoToolsOffersNone() {
	ended := s.endedWith(0, s.declared("lookup_order"))

	s.resume(ended, ResumeSessionRequest{Tools: &[]SessionTool{}})

	s.Empty(s.heldSpec(ended).Tools)
}

func (s *SessionReopenSettingsSuite) TestAResumedRunningSessionWaitsForItsToolsAsLongAsTheResumeSays() {
	request := textSession(nil)
	request.Llm = pointerTo("tooling/tool-model")
	// No timeout of the tool's own, which would replace the session's.
	request.Tools = &[]SessionTool{{Name: lookupOrder, Description: "find an order by its number"}}
	running := s.serverClient.createSession(request)
	watching := s.serverClient.opens("/v1/agents/sessions/" + running.Id + "/events")

	s.resume(running.Id, ResumeSessionRequest{ToolTimeoutMs: pointerTo(300)})
	s.respond(running.Id)
	s.await(watching, "tool_call")

	// await gives it settleFor, well under the 30 s the session was opened with.
	s.await(watching, "tool_cancel")
}

func (s *SessionReopenSettingsSuite) TestAResumedRunningSessionKeepsTheToolsItRunsWith() {
	request := textSession(nil)
	request.Tools = s.declared("lookup_order")
	running := s.serverClient.createSession(request)

	s.resume(running.Id, ResumeSessionRequest{Tools: s.declared("book_flight")})

	s.Equal(s.harnessTools("lookup_order"), s.heldSpec(running.Id).Tools)
}

func (s *SessionReopenSettingsSuite) TestARunningSessionsResumedToolTimeoutOutlivesItsEnding() {
	running := s.serverClient.createSession(textSession(nil))
	s.Require().Eventually(func() bool { return s.stored(running.Id) }, settleFor, 20*time.Millisecond)

	s.resume(running.Id, ResumeSessionRequest{ToolTimeoutMs: pointerTo(60_000)})
	s.Require().Eventually(func() bool { return s.storedToolTimeout(running.Id) == 60_000 }, settleFor, 20*time.Millisecond)
	s.serverClient.stopSession(running.Id)
	s.respond(running.Id)

	s.Equal(60_000, s.heldSpec(running.Id).ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestABackendsToolsAreNotCarriedOnByItsUsersDevice() {
	user := s.data.createUser()
	request := textSession(nil)
	request.ToolTimeoutMs = pointerTo(180_000)
	request.Tools = s.declared("refund_order")
	opened := s.serverClient.actingFor(user).createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	s.serverClient.actingFor(user).stopSession(opened.Id)

	s.Require().Equal(http.StatusOK,
		user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))

	held := s.heldSpec(opened.Id)
	s.Empty(held.Tools, "the device would answer the backend's tool")
	s.Equal(180_000, held.ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestADeviceDoesNotChangeHowLongItsBackendsToolsAreWaitedFor() {
	user := s.data.createUser()
	request := textSession(nil)
	request.ToolTimeoutMs = pointerTo(60_000)
	running := s.serverClient.actingFor(user).createSession(request)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+running.Id+"/resume",
		ResumeSessionRequest{ToolTimeoutMs: pointerTo(1)}, nil))

	s.Equal(60_000, s.heldSpec(running.Id).ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestADeviceCarryingOnItsBackendsConversationLeavesTheBackendItsTools() {
	user, opened := s.endedForUser(180_000, s.declared("refund_order"))
	backend := s.serverClient.actingFor(user)

	s.Require().Equal(http.StatusOK,
		user.do(http.MethodPost, "/v1/agents/sessions/"+opened+"/resume", ResumeSessionRequest{}, nil))
	backend.stopSession(opened)
	s.Require().Equal(http.StatusOK,
		backend.do(http.MethodPost, "/v1/agents/sessions/"+opened+"/resume", ResumeSessionRequest{}, nil))

	held := s.heldSpec(opened)
	s.Equal(s.harnessTools("refund_order"), held.Tools)
	s.Equal(180_000, held.ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestADeviceDoesNotSetTheToolsOrTimeoutItsBackendCarriesOnWith() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	user := s.data.createUser()
	request := textSession(nil)
	request.ConfigId = s.configAllowingTools("refund_order", "device_tool")
	request.ToolTimeoutMs = pointerTo(180_000)
	request.Tools = s.declared("refund_order")
	backend := s.serverClient.actingFor(user)
	opened := backend.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	backend.stopSession(opened.Id)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{ToolTimeoutMs: pointerTo(1), Tools: s.declared("device_tool")}, nil))
	deviceHeld := s.heldSpec(opened.Id)
	s.Equal(1, deviceHeld.ToolTimeoutMs, "the device's own conversation runs with what it said")
	s.Equal(s.harnessTools("device_tool"), deviceHeld.Tools, "the device's own conversation runs with what it said")
	backend.stopSession(opened.Id)
	s.Require().Equal(http.StatusOK,
		backend.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))

	held := s.heldSpec(opened.Id)
	s.Equal(s.harnessTools("refund_order"), held.Tools)
	s.Equal(180_000, held.ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestABackendsToolsAreNotCarriedOnByItsUsersDeviceFromAConversationEndedHere() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Tools = s.declared("refund_order")
	opened := s.serverClient.actingFor(user).createSession(request)
	s.endHere(opened.Id)

	s.Require().Equal(http.StatusOK,
		user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))

	s.Empty(s.heldSpec(opened.Id).Tools, "the device would answer the backend's tool")
}

func (s *SessionReopenSettingsSuite) TestADeviceDoesNotSetTheToolsOrTimeoutItsBackendCarriesOnWithFromAConversationEndedHere() {
	user := s.data.createUser()
	backend := s.serverClient.actingFor(user)
	request := textSession(nil)
	request.ToolTimeoutMs = pointerTo(180_000)
	request.Tools = s.declared("refund_order")
	opened := backend.createSession(request)
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{ToolTimeoutMs: pointerTo(1)}, nil))
	s.endHere(opened.Id)

	s.Require().Equal(http.StatusOK,
		backend.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))

	held := s.heldSpec(opened.Id)
	s.Equal(s.harnessTools("refund_order"), held.Tools)
	s.Equal(180_000, held.ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestADeviceCarriesOnAConversationEndedHereWithItsOverwrites() {
	user := s.data.createUser()
	request := textSession(nil)
	request.ModelOverwrites = &ModelOverwrites{Llm: pointerTo("counted/counted-model")}
	opened := s.serverClient.actingFor(user).createSession(request)
	s.endHere(opened.Id)

	s.Require().Equal(http.StatusOK,
		user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))

	s.Equal("counted/counted-model", s.heldSpec(opened.Id).ModelOverwrites.LLM)
}

func (s *SessionReopenSettingsSuite) TestAConversationEndedHereIsCarriedOnWithItsTools() {
	request := textSession(nil)
	request.Tools = s.declared("lookup_order")
	opened := s.serverClient.createSession(request)
	s.endHere(opened.Id)

	s.resume(opened.Id, ResumeSessionRequest{})

	s.Equal(s.harnessTools("lookup_order"), s.heldSpec(opened.Id).Tools)
}

func (s *SessionReopenSettingsSuite) TestResumesOfAnEndedSessionAtOnceAllCarryItOn() {
	ended := s.endedWith(180_000, s.declared("lookup_order"))

	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Go(func() {
			statuses[i], _ = s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+ended+"/resume",
				ResumeSessionRequest{ToolTimeoutMs: pointerTo((i + 1) * 1000)})
		})
	}
	wg.Wait()

	for _, status := range statuses {
		s.Equal(http.StatusOK, status)
	}
	s.Require().NoError(s.manager.FlushRecords(context.Background()))
	s.Equal(s.heldSpec(ended).ToolTimeoutMs, s.storedToolTimeout(ended), "the row says what the session runs with")
}

// A resume's timeout given to a running session just before it ended is read by the reopen
// that follows, though its row write is slow to land.
func (s *SessionReopenSettingsSuite) TestAReopenReadsTheTimeoutAResumeGaveJustBeforeTheSessionEnded() {
	running := s.serverClient.createSession(textSession(nil))
	s.Require().Eventually(func() bool { return s.stored(running.Id) }, settleFor, 20*time.Millisecond)
	s.trigger("slow_resumed_timeout_"+strings.ReplaceAll(s.utils.uuid(), "-", ""), "agent_sessions", "UPDATE",
		"NEW.id = '"+running.Id+"' AND NEW.tool_timeout_ms IS DISTINCT FROM OLD.tool_timeout_ms AND NEW.state = 'running'",
		"PERFORM pg_sleep(1);")

	s.resume(running.Id, ResumeSessionRequest{ToolTimeoutMs: pointerTo(60_000)})
	s.serverClient.stopSession(running.Id)
	s.respond(running.Id)

	s.Equal(60_000, s.heldSpec(running.Id).ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestAForkOfAnEndedSessionStillHasTheDefaultToolTimeout() {
	ended := s.endedWith(180_000, nil)

	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+ended+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)}, &forked))

	s.Zero(s.heldSpec(forked.Id).ToolTimeoutMs)
}

func (s *SessionReopenSettingsSuite) TestABackendsToolsAreNotForkedByItsUsersDevice() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Tools = s.declared("refund_order")
	running := s.serverClient.actingFor(user).createSession(request)

	forked := s.fork(user, running.Id)

	s.Empty(s.heldSpec(forked).Tools, "the device would answer the backend's tool")
}

func (s *SessionReopenSettingsSuite) TestADevicesForkOfItsOwnConversationKeepsItsTools() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	user := s.data.createUser()
	request := textSession(nil)
	request.ConfigId = s.configAllowingTools("share_location")
	request.Tools = s.declared("share_location")
	running := user.createSession(request)

	forked := s.fork(user, running.Id)

	s.Equal(s.harnessTools("share_location"), s.heldSpec(forked).Tools)
}

func (s *SessionReopenSettingsSuite) TestADeviceResumingASessionWithoutAConfigCannotDeclareTools() {
	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	user := s.data.createUser()
	opened := user.createSession(textSession(nil))
	user.stopSession(opened.Id)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: s.declared("refund_order")}, nil))

	s.Empty(s.heldSpec(opened.Id).Tools)
	s.Equal(1.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionReopenSettingsSuite) TestWithTheSwitchOffADeviceResumingAndForkingASessionWithoutAConfigKeepsItsTools() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Tools = s.declared("share_location")
	opened := user.createSession(request)
	user.stopSession(opened.Id)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: s.declared("refund_order")}, nil))
	s.Equal(s.harnessTools("refund_order"), s.heldSpec(opened.Id).Tools)

	forked := s.fork(user, opened.Id)
	s.Equal(s.harnessTools("refund_order"), s.heldSpec(forked).Tools)
	s.Equal(3.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeWouldChange))
	s.Zero(s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionReopenSettingsSuite) TestADeviceCannotForkASessionWithoutAConfigThatCarriesTools() {
	user := s.data.createUser()
	request := textSession(nil)
	request.Tools = s.declared("share_location")
	running := user.createSession(request)

	s.T().Cleanup(session.DeviceConfiglessToolsSwitch.EnableForApp(s.customerID()))
	status, body := user.call(http.MethodPost, "/v1/agents/sessions/"+running.Id+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"code":"tool_not_configured"`)
	s.Equal(1.0, s.transitionalCount(session.DeviceConfiglessToolsSwitch, transitional.OutcomeEnforced))
}

func (s *SessionReopenSettingsSuite) TestOnlyItsOwnerResumesASession() {
	owner := s.data.createUser()
	opened := owner.createSession(textSession(nil))

	s.Equal(http.StatusOK, owner.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
	s.Equal(http.StatusNotFound,
		s.data.createUser().do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil)
	})
}

func (s *SessionReopenSettingsSuite) TestANegativeToolTimeoutOnAResumeIsRefused() {
	opened := s.serverClient.createSession(textSession(nil))

	s.Equal(http.StatusBadRequest, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{ToolTimeoutMs: pointerTo(-1)}, nil))
}

// A resume that cannot carry the conversation on for a reason of the request's own, tools that
// name one tool twice, is the caller's to change: a 400 that says why, not the 500 of a failure
// that is ours.
func (s *SessionReopenSettingsSuite) TestAResumeNamingOneToolTwiceIsRefusedAsABadRequest() {
	ended := s.endedWith(0, nil)
	twice := append(*s.declared("book_flight"), *s.declared("book_flight")...)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+ended+"/resume",
		ResumeSessionRequest{Tools: &twice})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"type":"invalid_request"`)
	s.Contains(string(body), `"code":"invalid_request"`)
	s.Contains(string(body), `"message":"two tools have the name \"book_flight\""`)
}

// A message to a stopped conversation whose agent config can no longer be run is the same: the
// reopen is refused as a bad request, with the reason.
func (s *SessionReopenSettingsSuite) TestAMessageToAConversationWhoseConfigCannotRunIsRefusedAsABadRequest() {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "reopened-" + s.utils.uuid(), "mode": "text"}, &config))
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &config.Id})
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond,
		"the row is written")
	s.serverClient.stopSession(opened.Id)
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), config.Id)
	s.Require().NoError(err)
	stored.Harness = "gone"
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &stored))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		SayRequest{Text: "where is my order"})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"type":"invalid_request"`)
	s.Contains(string(body), `"code":"invalid_request"`)
	s.Contains(string(body), `the harness \"gone\" does not exist`)
}

// endedWith is a conversation the backend opened with timeout and tools, whose row was
// written and which was then stopped.
func (s *SessionReopenSettingsSuite) endedWith(timeout int, tools *[]SessionTool) string {
	request := textSession(nil)
	if timeout > 0 {
		request.ToolTimeoutMs = &timeout
	}
	request.Tools = tools
	opened := s.serverClient.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond,
		"the row is written")
	s.serverClient.stopSession(opened.Id)
	return opened.Id
}

// endedForUser is a conversation a backend opened for a new end user with timeout and tools,
// whose row was written and which was then stopped.
func (s *SessionReopenSettingsSuite) endedForUser(timeout int, tools *[]SessionTool) (*testClient, string) {
	user := s.data.createUser()
	request := textSession(nil)
	request.ToolTimeoutMs = &timeout
	request.Tools = tools
	backend := s.serverClient.actingFor(user)
	opened := backend.createSession(request)
	s.Require().Eventually(func() bool { return s.stored(opened.Id) }, settleFor, 20*time.Millisecond)
	backend.stopSession(opened.Id)
	return user, opened.Id
}

// configAllowingTools is the id of an agent config whose tool group allows names.
func (s *SessionReopenSettingsSuite) configAllowingTools(names ...string) *string {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name:  "tools-" + s.utils.uuid(),
		Tools: &[]ToolGroup{{Name: "allowed", Tools: names}},
	}, &config))
	return &config.Id
}

// declared is one tool of the caller's own by name, with every setting a tool may carry.
func (s *SessionReopenSettingsSuite) declared(name string) *[]SessionTool {
	executor := SessionToolExecutorClient
	return &[]SessionTool{{
		Name: name, Description: "the " + name + " tool",
		Parameters:    &map[string]any{"type": "object"},
		Executor:      &executor,
		DisplayTitle:  pointerTo("Running " + name),
		Interruptible: pointerTo(true),
		TimeoutMs:     pointerTo(5000),
		Approval:      &SessionToolApproval{Title: "Run " + name + "?", Message: pointerTo("It is asked first.")},
	}}
}

// harnessTools is declared as the session's model is offered it.
func (s *SessionReopenSettingsSuite) harnessTools(name string) []harness.Tool {
	return declaredTools(*s.declared(name))
}

func (s *SessionReopenSettingsSuite) resume(id string, request ResumeSessionRequest) {
	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", request)
	s.Require().Equal(http.StatusOK, status, string(body))
}

func (s *SessionReopenSettingsSuite) respond(id string) {
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+id+"/respond", SayRequest{Text: "where is my order"}, nil))
}

// fork forks the session id as caller, with none of its history, answering the fork's id.
func (s *SessionReopenSettingsSuite) fork(caller *testClient, id string) string {
	var forked Session
	s.Require().Equal(http.StatusCreated, caller.do(http.MethodPost, "/v1/agents/sessions/"+id+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)}, &forked))
	return forked.Id
}

// heldSpec is the spec of the session id this node holds, which is running: one carried on
// rather than the one that ended under its id.
func (s *SessionReopenSettingsSuite) heldSpec(id string) session.Spec {
	held, ok := s.manager.Get(id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "session %s is held here", id)
	s.Require().Equal(session.Live, held.State(), "session %s is running", id)
	return held.Spec()
}

func (s *SessionReopenSettingsSuite) stored(id string) bool {
	var found string
	return s.store.ShardDB().QueryRowContext(context.Background(),
		"SELECT id FROM agent_sessions WHERE id = ?", id).Scan(&found) == nil
}

// storedToolTimeout is the row's tool_timeout_ms, zero for none or no row.
func (s *SessionReopenSettingsSuite) storedToolTimeout(id string) int {
	var timeout sql.NullInt64
	err := s.store.ShardDB().QueryRowContext(context.Background(),
		"SELECT tool_timeout_ms FROM agent_sessions WHERE id = ?", id).Scan(&timeout)
	if errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	s.Require().NoError(err)
	return int(timeout.Int64)
}
