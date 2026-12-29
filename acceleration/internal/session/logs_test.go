package session

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func (s *SessionSuite) joinedRowFor(sfu agent.SFU) store.AgentLog {
	queue := make(chan store.AgentLog, 1)
	sess := &Session{spec: Spec{Origin: OriginBackend, CustomerID: "customer-1"}}
	queuedLog(queue)(sess).Publish(agent.Joined{At: time.Now(), SFU: sfu})
	return <-queue
}

func (s *SessionSuite) TestTheJoinedRowNamesTheAgentsSFU() {
	row := s.joinedRowFor(agent.SFU{Edge: "sfu-a1", Host: "sfu-a1.example.com"})

	s.Equal("joined", row.EventType)
	s.Equal(map[string]any{"sfu_edge": "sfu-a1", "sfu_host": "sfu-a1.example.com"}, row.Details)
}

func (s *SessionSuite) TestAJoinedRowWithoutAnSFUHasNoSFUKeys() {
	row := s.joinedRowFor(agent.SFU{})

	s.Equal("joined", row.EventType)
	s.Empty(row.Details)
}

// toolRow is the agent log row of one finished call of tool, with what the model was told and
// what its sandbox refused.
func (s *SessionSuite) toolRow(tool, result string, refused *sandbox.Refusal) store.AgentLog {
	queue := make(chan store.AgentLog, 1)
	sess := &Session{spec: Spec{Origin: OriginBackend, CustomerID: "customer-1"}}
	queuedLog(queue)(sess).Publish(agent.ToolRan{ID: "call-1", TurnID: "turn-1", Tool: tool, Result: result, Refused: refused})
	return <-queue
}

func (s *SessionSuite) TestARunWhoseConnectionDaytonaRefusedWarnsWithTheHostsItReaches() {
	row := s.toolRow(sandbox.ToolName, "URLError: <urlopen error Tunnel connection failed: 403 Forbidden>",
		&sandbox.Refusal{Reachable: []string{"example.com"}})

	s.Equal("tool_finished", row.EventType)
	s.Equal("warn", row.Severity, "a filter for warnings finds it")
	s.Equal(true, row.Details["egress_refused"])
	s.Equal("example.com", row.Details["reachable_hosts"])
	s.Equal("Code in this sandbox reaches only the hosts in sandbox_options.allowed_domains and its connectors' hosts. To allow a host, add it to "+
		"sandbox_options.allowed_domains and run `getstream agents sync`.", row.Details["hint"])
}

func (s *SessionSuite) TestARunWhoseNoNetworkSandboxRefusedItSaysTheSandboxReachesNoNetwork() {
	row := s.toolRow(sandbox.ToolName, "URLError: <urlopen error [Errno -3] Temporary failure in name resolution>",
		&sandbox.Refusal{})

	s.Equal("warn", row.Severity)
	s.Equal(true, row.Details["egress_refused"])
	s.Equal("", row.Details["reachable_hosts"])
	s.Equal("Code in this sandbox reaches no network. To allow a host, add it to sandbox_options.allowed_domains "+
		"and run `getstream agents sync`.", row.Details["hint"])
}

// TestARunRefusedForTheSandboxLimitIsLoggedWithWhoSetIt: the model is told the limit alone, and
// the developer reading the agent log also reads who set it and how many sandboxes run.
func (s *SessionSuite) TestARunRefusedForTheSandboxLimitIsLoggedWithWhoSetIt() {
	refusal := &policy.SandboxesBusy{Running: 5, Most: 5, Whose: `the sandbox limits of the tier "verified"`}
	queue := make(chan store.AgentLog, 1)
	sess := &Session{spec: Spec{Origin: OriginBackend, CustomerID: "customer-1"}}

	queuedLog(queue)(sess).Publish(agent.ToolRan{ID: "call-1", TurnID: "turn-1", Tool: sandbox.ToolName,
		Err: harness.Correctable(fmt.Errorf("no sandbox is free to run the code: %w", refusal))})

	row := <-queue
	s.Equal("error", row.Severity)
	s.Equal(refusal.Error(), row.Details["error_message"])
}

// finishedRow is the tool_call_finished row of a call to tool that succeeded, its sandbox having
// refused a connection or not.
func (s *SessionSuite) finishedRow(tool string, refused bool) store.AgentLog {
	queue := make(chan store.AgentLog, 1)
	sess := &Session{spec: Spec{Origin: OriginBackend, CustomerID: "customer-1"}}
	queuedLog(queue)(sess).Publish(ToolCallChanged{Phase: ToolCallFinished, State: ToolCallState{
		ID: "call-1", TurnID: "turn-1", Tool: tool, Status: ToolCallSuccess, EgressRefused: refused}})
	return <-queue
}

// TestARefusedRunsFinishedRowSaysItCarriesTheRefusal: the call succeeded, but its row does not
// read as a plain success beside the warning of its tool_finished row.
func (s *SessionSuite) TestARefusedRunsFinishedRowSaysItCarriesTheRefusal() {
	row := s.finishedRow(sandbox.ToolName, true)

	s.Equal("tool_call_finished", row.EventType)
	s.Equal("warn", row.Severity)
	s.Equal(sandbox.ToolName+" success, but its output suggests the sandbox refused a connection", row.Message)
	s.Equal(true, row.Details["egress_refused"])
	s.Equal("success", row.Details["status"])
}

func (s *SessionSuite) TestARunsFinishedRowWithNoRefusalIsAPlainSuccess() {
	row := s.finishedRow(sandbox.ToolName, false)

	s.Equal("info", row.Severity)
	s.Equal(sandbox.ToolName+" success", row.Message)
	s.NotContains(row.Details, "egress_refused")
}

func (s *SessionSuite) TestARunTheRoutersProxyRefusedNamesThePortAndAddressRules() {
	row := s.toolRow(sandbox.ToolName, "curl: (56) CONNECT tunnel failed, response 403",
		&sandbox.Refusal{Reachable: []string{"pypi.org", "api.github.com"}, Router: true})

	s.Equal("warn", row.Severity)
	s.Contains(row.Details["hint"], "on port 443", "a port other than 443 is refused too")
	s.Contains(row.Details["hint"], "no IP address", "an IP address is refused too")
}

func (s *SessionSuite) TestARunWhoseOutputMerelyPrintsARefusalIsInfo() {
	row := s.toolRow(sandbox.ToolName, "The output suggests the sandbox refused a connection this code opened", nil)

	s.Equal("info", row.Severity)
	s.Equal(sandbox.ToolName+" completed", row.Message)
	s.NotContains(row.Details, "egress_refused")
}

func (s *SessionSuite) TestAnotherToolIsNeverTakenForARefusedRun() {
	row := s.toolRow("search", "Tunnel connection failed: 403 Forbidden", &sandbox.Refusal{})

	s.Equal("info", row.Severity, "only run_code runs code in the sandbox")
}

// Close used to wait forever without Start, because only the writer closes done, and a second
// Start closed done twice and panicked. Nothing is queued, so no store is reached.
func (s *SessionSuite) TestAnAgentLogClosesWithoutStartAndStartsOnce() {
	unstarted := NewAgentLog(nil, slog.Default())
	s.Eventually(func() bool { unstarted.Close(); return true }, 5*time.Second, 10*time.Millisecond, "Close without Start returns")

	twice := NewAgentLog(nil, slog.Default())
	twice.Start()
	twice.Start()
	s.NotPanics(twice.Close)
}

// A session given its publishers as newSession gives them writes each event to the agent
// log and sends it to its watchers.
func (s *SessionSuite) TestASessionEventReachesTheAgentLogAndItsWatchers() {
	sess, queue := s.logged()
	sess.state = Live
	sess.watchers = map[uint64]*watcher{}
	events, detach := sess.Watch()
	defer detach()

	sess.events.Publish(agent.Joined{At: time.Now()})

	select {
	case row := <-queue:
		s.Equal("joined", row.EventType)
	case <-time.After(time.Second):
		s.Fail("no agent log row")
	}
	select {
	case got := <-events:
		s.IsType(agent.Joined{}, got)
	case <-time.After(time.Second):
		s.Fail("the watcher got nothing")
	}
}

// queuedLog is an agent log whose rows go to queue instead of Postgres.
func queuedLog(queue chan store.AgentLog) func(*Session) publish.Publisher[Event] {
	return (&AgentLog{recorder: &logRecorder{queue: queue, store: &store.Store{}}}).For
}

// logged is a session that writes its agent log rows to the returned queue.
func (s *SessionSuite) logged() (*Session, chan store.AgentLog) {
	queue := make(chan store.AgentLog, 1)
	sess := &Session{
		spec:   Spec{Origin: OriginBackend, CustomerID: "customer-1"},
		logger: slog.New(slog.DiscardHandler),
	}
	sess.usePublishers(queuedLog(queue))
	return sess, queue
}

func (s *SessionSuite) TestASessionWithoutItsSandboxSaysWhyInItsAgentLog() {
	sess, queue := s.logged()

	sess.logOnly.Publish(SandboxWithheld{Reason: "the sandbox has full network access, and the sandbox limits of the organization allow no network access"})

	row := <-queue
	s.Equal("sandbox_withheld", row.EventType)
	s.Equal("warn", row.Severity)
	s.Equal("The session runs without its sandbox: the sandbox has full network access, and the sandbox limits of the "+
		"organization allow no network access", row.Message)
}

func (s *SessionSuite) TestAFailedTaskRowSaysOnlyThatTheToolFailed() {
	sess, queue := s.logged()

	sess.logOnly.Publish(agent.TaskSettled{TaskID: "task-1", Skill: "think",
		Err: errors.New(`http 400: {"error":"no model at https://vendor.example/v1"}`)})

	row := <-queue
	s.Equal("task_settled", row.EventType)
	s.Equal("the tool failed", row.Details["error_message"])
}

func (s *SessionSuite) TestARuntimeErrorRowSaysNothingOfAVendorsFailure() {
	sess, queue := s.logged()

	sess.Report(errors.New(`dial tcp 10.0.3.7:5432: connect: connection refused`), "llm")

	row := <-queue
	s.Equal("runtime_error", row.EventType)
	s.Equal("something went wrong", row.Details["error_message"])
}

// A request on the customer's own key whose fallback on the deployment's key could not start is
// joined with the router's words about its own settings: the row keeps neither.
func (s *SessionSuite) TestARuntimeErrorRowSaysNothingOfAFallbackBesideTheCustomersRequest() {
	own := &llm.CallFailure{Err: errors.New("401 Unauthorized: invalid_api_key"), Status: 401, Code: "invalid_api_key", CustomerAccount: true}
	for name, err := range map[string]error{
		"not started":      errors.Join(own, errors.New("routing: every candidate names its key in OPENAI_API_KEY, which is not set")),
		"failed in stream": errors.Join(own, &llm.ProviderFailure{Err: errors.New("server_error at https://vendor.example")}),
	} {
		sess, queue := s.logged()

		sess.Report(err, "llm")

		row := <-queue
		s.Equal("something went wrong", row.Details["error_message"], name)
	}
}

func (s *SessionSuite) TestARuntimeErrorRowKeepsOnlyTheWordsOfRequestsOnTheCustomersAccount() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("routing: OPENAI_API_KEY: %w", &llm.CallFailure{Err: errors.New("429 insufficient_quota"),
		Status: 429, Code: "insufficient_quota", CustomerAccount: true}), "llm")

	row := <-queue
	s.Equal("429 insufficient_quota", row.Details["error_message"])
}

func (s *SessionSuite) TestARuntimeErrorRowKeepsARefusalTheCallerCanCorrectInItsWords() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("%w: temperature must be at most 2", routing.ErrRequest), "llm")

	row := <-queue
	s.Equal("runtime_error", row.EventType)
	s.Contains(row.Details["error_message"], "temperature must be at most 2")
}

func (s *SessionSuite) TestARuntimeErrorRowForATurnTheScreenRefusedNamesNoHarm() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("%w: jailbreak", policy.ErrPromptInjection), "llm")

	row := <-queue
	s.Equal(policy.ErrPromptInjection.Error(), row.Details["error_message"])
}

func (s *SessionSuite) TestARuntimeErrorRowForATurnTheScreenCouldNotCheckDoesNotCallItAnInjection() {
	for name, cause := range map[string]error{
		"no cause":            policy.ErrScreenUnavailable,
		"a routing refusal":   fmt.Errorf("%w: it allows none of internalvendor/judge-model", routing.ErrModelNotAllowed),
		"a request refusal":   fmt.Errorf("%w: internalvendor/judge-model does not take realtime", routing.ErrRequest),
		"a refusal with code": statusRefusal{"internalvendor/judge-model is refused"},
	} {
		sess, queue := s.logged()

		sess.Report(fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked, cause), "llm")

		row := <-queue
		s.Equal(policy.ErrScreenUnchecked.Error(), row.Details["error_message"], name)
	}
}

func (s *SessionSuite) TestARuntimeErrorRowForAnImageTheScreenCannotReadSaysSo() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("%w: %w", policy.ErrPromptInjection, policy.ErrScreenImages), "llm")

	row := <-queue
	s.Equal(policy.ErrScreenImages.Error(), row.Details["error_message"])
}

// statusRefusal is a refusal with the HTTP status it is answered with, as the API's are.
type statusRefusal struct{ message string }

func (r statusRefusal) Error() string  { return r.message }
func (r statusRefusal) GetStatus() int { return 400 }

func (s *SessionSuite) TestARuntimeErrorRowKeepsTheMessageOfARefusalTheCallerIsAnsweredWith() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("dispatch to 10.0.3.7: %w", statusRefusal{"tool_approval needs allowed"}), "tool")

	row := <-queue
	s.Equal("tool_approval needs allowed", row.Details["error_message"])
}

func (s *SessionSuite) TestARuntimeErrorRowForARefusalAboutMoneyNamesItsCode() {
	sess, queue := s.logged()

	sess.Report(fmt.Errorf("llm: reserve at 10.0.3.7: %w", policy.ErrNoCredits), "llm")

	row := <-queue
	s.Equal("insufficient_credits", row.Details["error_message"])
}

func (s *SessionSuite) TestAFailedGuardrailCheckWarnsTheDeveloperInTheAgentLog() {
	sess, queue := s.logged()

	sess.logOnly.Publish(agent.GuardrailFailed{
		TurnID: "turn-1", Kind: "decision_model", Mode: "parallel", LatencyMs: 412.5, TimedOut: false,
	})

	row := <-queue
	s.Equal("guardrail_failed", row.EventType)
	s.Equal("warn", row.Severity)
	s.Equal("system", row.Source)
	s.Equal("Guardrail check failed; the turn was answered without screening", row.Message)
	s.Equal("turn-1", row.Details["turn_id"])
	s.Equal("decision_model", row.Details["kind"])
	s.Equal("parallel", row.Details["mode"])
	s.Equal(412.5, row.Details["latency_ms"])
	s.Equal(false, row.Details["timed_out"])
}

func (s *SessionSuite) TestATimedOutGuardrailCheckSaysItTimedOutInTheAgentLog() {
	sess, queue := s.logged()

	sess.logOnly.Publish(agent.GuardrailFailed{
		TurnID: "turn-2", Kind: "llm", Mode: "blocking", LatencyMs: 2001, TimedOut: true,
	})

	row := <-queue
	s.Equal("guardrail_failed", row.EventType)
	s.Equal("warn", row.Severity)
	s.Equal("system", row.Source)
	s.Equal("Guardrail check timed out; the turn was answered without screening", row.Message)
	s.Equal(true, row.Details["timed_out"])
	s.Equal("llm", row.Details["kind"])
	s.Equal("blocking", row.Details["mode"])
}
