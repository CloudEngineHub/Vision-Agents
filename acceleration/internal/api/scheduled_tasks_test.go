//go:build integration

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/daytona/daytonatest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// schedulingScript is the tool calls the scheduling models run, queued by the
// test, one entry per person who speaks. A test and the models share it
// because which model a session opened is only known once it has spoken.
type schedulingScript struct {
	mu    sync.Mutex
	turns [][]llm.ToolCall
	// rounds is the tool calls of the next rounds a tool's answer starts, one entry for each.
	rounds [][]llm.ToolCall
	// failing is how many scheduled turns each model opened from now on fails.
	failing int
	// held, when set, keeps the scheduled turns of every model back until it is closed.
	held chan struct{}
	// heldTexts, when set, keeps the turns a person's message starts back until it is closed.
	heldTexts chan struct{}
	// silent has every model answer without a word, running only the tool calls queued.
	silent bool
	// failingRounds is how many rounds a tool's answer starts fail from now on, in any model.
	failingRounds int
}

// failRounds has the next times a tool's answer starts a round fail with a provider error, which
// ends the turn's reply as failed after its tool ran.
func (s *schedulingScript) failRounds(times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failingRounds = times
}

// failingRound reports whether this round a tool's answer started fails, and counts it.
func (s *schedulingScript) failingRound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failingRounds == 0 {
		return false
	}
	s.failingRounds--
	return true
}

// saySilently has every model answer from now on without a word, as a turn whose only
// answer is the file its code made.
func (s *schedulingScript) saySilently() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.silent = true
}

func (s *schedulingScript) silently() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.silent
}

// failScheduled has every model opened from now on fail its next times a scheduled task comes
// due, for a session the test cannot reach before it opens.
func (s *schedulingScript) failScheduled(times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing = times
}

// holdScheduled keeps every model's scheduled turns running, saying nothing, until release,
// as schedulingModel.holdScheduled does, for models the test cannot reach before the delivery opens them.
func (s *schedulingScript) holdScheduled() (release func()) {
	held := make(chan struct{})
	s.mu.Lock()
	s.held = held
	s.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(held) }) }
}

// holdTexted keeps every model's turns a person's message starts running, saying nothing, until release.
func (s *schedulingScript) holdTexted() (release func()) {
	held := make(chan struct{})
	s.mu.Lock()
	s.heldTexts = held
	s.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(held) }) }
}

func (s *schedulingScript) holdingTexts() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldTexts
}

func (s *schedulingScript) holding() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

func (s *schedulingScript) failingTurns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failing
}

// planRound queues the tool calls of the next round a tool's answer starts: a later round
// of the turn a person's words began.
func (s *schedulingScript) planRound(calls ...llm.ToolCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rounds = append(s.rounds, calls)
}

func (s *schedulingScript) nextRound() []llm.ToolCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rounds) == 0 {
		return nil
	}
	calls := s.rounds[0]
	s.rounds = s.rounds[1:]
	return calls
}

// plan queues the tool calls of the next turn somebody speaks.
func (s *schedulingScript) plan(calls ...llm.ToolCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns = append(s.turns, calls)
}

func (s *schedulingScript) next() []llm.ToolCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.turns) == 0 {
		return nil
	}
	calls := s.turns[0]
	s.turns = s.turns[1:]
	return calls
}

// reset forgets what was queued, so one test's turns cannot leak into another's.
func (s *schedulingScript) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns, s.rounds, s.failing, s.held, s.heldTexts, s.silent = nil, nil, 0, nil, nil, false
}

// schedulingModel is a model that asks for the tool calls its test queued and
// records what it was offered and told, so a test can say what the model did
// and what it was given to do it with.
type schedulingModel struct {
	script *schedulingScript

	mu      sync.Mutex
	offered [][]string
	asked   []llm.ResponseParams
	// failing is how many more scheduled turns the provider fails.
	failing int
	// held, when set, keeps a scheduled turn's words back until it is closed.
	held chan struct{}
	// breaking, when set, breaks the next held scheduled turn (breakHeld).
	breaking func()
}

// breakHeld has the next held scheduled turn fail with a provider error once it is cancelled,
// as a connection that broke as the turn was cut off does, and run closing when the agent
// closes its stream.
func (m *schedulingModel) breakHeld(closing func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.breaking = closing
}

// failScheduled has the provider fail the next times a scheduled task comes due.
func (m *schedulingModel) failScheduled(times int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failing = times
}

// holdScheduled keeps a scheduled turn running, saying nothing, until release.
func (m *schedulingModel) holdScheduled() (release func()) {
	held := make(chan struct{})
	m.mu.Lock()
	m.held = held
	m.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(held) }) }
}

func (m *schedulingModel) Start(context.Context) error { return nil }

func (m *schedulingModel) Create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	names := make([]string, 0, len(params.Tools))
	for _, tool := range params.Tools {
		names = append(names, tool.Name)
	}
	scheduled := strings.Contains(startedBy(params), "<scheduled_task")
	everyHeld := m.script.holding()
	m.mu.Lock()
	m.offered = append(m.offered, names)
	m.asked = append(m.asked, params)
	failing := scheduled && m.failing > 0
	if failing {
		m.failing--
	}
	held := m.held
	if held == nil {
		held = everyHeld
	}
	if !scheduled {
		held = m.script.holdingTexts()
	}
	var breaking func()
	if held != nil {
		breaking, m.breaking = m.breaking, nil
	}
	m.mu.Unlock()

	// A turn somebody started runs what the test queued; the round a tool's
	// answer starts runs what the test queued for a later round, and is
	// otherwise simply agreed with, and so is a call offering no tools, such
	// as the summary of a thread's episode.
	// What was said ends the conversation; the harness's notes come after it. A request told
	// to call no tool calls none, as a provider holds it to.
	var calls []llm.ToolCall
	said := harness.WithoutNotes(params.Input)
	if len(params.Tools) > 0 && params.ToolChoice != "none" && len(said) > 0 {
		switch said[len(said)-1].Role {
		case llm.User:
			calls = m.script.next()
		case llm.ToolResult:
			calls = m.script.nextRound()
			failing = failing || m.script.failingRound()
		}
	}
	script := llmtest.New(llm.StreamOptions{ResponseID: params.ID, Provider: m.Provider(), Model: m.Model()})
	if failing {
		script.Fail(errors.New("the provider is down"), "scheduling")
		return script.Stream(), nil
	}
	if breaking != nil {
		script.FailOnCancel(ctx, errors.New("connection reset by peer"))
		script.OnClose(breaking)
	}
	if held != nil {
		go func() {
			select {
			case <-held:
				script.OutputText("Done.")
				script.Done()
			case <-ctx.Done():
				if breaking != nil {
					return
				}
				// A reply cancelled while it waited ends as a provider's would, with nothing
				// written. Answering it anyway raced the turn being torn down, so a router
				// stopped mid-turn could read back a reply it never got. It ends cancelled, not
				// failed: a failure reaches the conversation as agent.Error, which could finish
				// an interrupted follow-up as failed before the interruption did, and a failed
				// follow-up is never run again (replyCommand).
				script.Cancel()
			}
		}()
		return script.Stream(), nil
	}
	if !m.script.silently() {
		script.OutputText("Done.")
	}
	if len(calls) > 0 {
		script.ToolCalls(calls...)
	}
	script.Done()
	return script.Stream(), nil
}

func (m *schedulingModel) Provider() string               { return "scheduling" }
func (m *schedulingModel) Model() string                  { return "scheduling-model" }
func (m *schedulingModel) Capabilities() llm.Capabilities { return llm.Capabilities{} }
func (m *schedulingModel) Close() error                   { return nil }

// toolsOffered is every tool name the model was offered, once each.
func (m *schedulingModel) toolsOffered() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	var names []string
	for _, offered := range m.offered {
		for _, name := range offered {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// heard reports whether the model was ever sent text holding needle, in any
// turn: what a follow-up sent it is found this way.
func (m *schedulingModel) heard(needle string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, asked := range m.asked {
		for _, input := range asked.Input {
			if strings.Contains(input.Content, needle) {
				return true
			}
			for _, part := range input.Parts {
				if strings.Contains(part.Text, needle) {
					return true
				}
			}
		}
	}
	return false
}

// turnsOn counts the turns somebody started by saying text holding needle:
// how many times a follow-up was run, not how often history repeats it.
func (m *schedulingModel) turnsOn(needle string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	turns := 0
	for _, asked := range m.asked {
		if strings.Contains(startedBy(asked), needle) {
			turns++
		}
	}
	return turns
}

// startedBy is what somebody said to start the turn params asks for, or
// nothing for a turn a tool's answer started.
func startedBy(params llm.ResponseParams) string {
	conversation := harness.WithoutNotes(params.Input)
	if len(conversation) == 0 {
		return ""
	}
	last := conversation[len(conversation)-1]
	if last.Role != llm.User {
		return ""
	}
	said := last.Content
	for _, part := range last.Parts {
		said += part.Text
	}
	return said
}

// instructions is what the model was last told, besides the conversation: what it is to be,
// and the harness's notes, which is where what moves on during a call, such as the day, is
// told.
func (m *schedulingModel) instructions() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.asked) == 0 {
		return ""
	}
	return toldModel(m.asked[len(m.asked)-1])
}

// toldModel is a request's instructions and every harness note in what it was sent.
func toldModel(params llm.ResponseParams) string {
	told := []string{params.Instructions}
	for _, message := range params.Input {
		if harness.IsNote(message) {
			told = append(told, message.Content)
		}
	}
	return strings.Join(told, "\n\n")
}

// ScheduledTasksSuite covers scheduled tasks end to end: the tools the agent
// schedules with, the endpoints a customer drives them by, and what arrives
// when one comes due.
type ScheduledTasksSuite struct {
	RouterSuite
	logged *lockedLog
	sink   *channelSink
	// runReads counts what the router reads of scheduled_task_runs while on.
	runReads *runReads
	// slowRead holds up the router's next read of the task a test names.
	slowRead *slowTaskRead
	// worker is the test's running worker, if it started one.
	worker *scheduling.Scheduler
	// attempts counts the deliveries the test's worker has started, a retry included.
	attempts atomic.Int32
}

// runReads counts the queries a pool sends to scheduled_task_runs while on.
type runReads struct {
	on    atomic.Bool
	reads atomic.Int64
}

func (*runReads) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (r *runReads) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if r.on.Load() && strings.Contains(event.Query, "scheduled_task_runs") {
		r.reads.Add(1)
	}
}

// slowTaskRead holds up the router's next read of one task, as a loaded runner holds up a
// request, so a test can say what happens meanwhile.
type slowTaskRead struct {
	task  atomic.Pointer[string]
	delay time.Duration
}

func (r *slowTaskRead) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	task := r.task.Load()
	if task != nil && strings.HasPrefix(event.Query, "SELECT") && strings.Contains(event.Query, "scheduled_tasks") &&
		strings.Contains(event.Query, *task) && r.task.CompareAndSwap(task, nil) {
		time.Sleep(r.delay)
	}
	return ctx
}

func (*slowTaskRead) AfterQuery(context.Context, *bun.QueryEvent) {}

func TestScheduledTasksSuite(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() { forgetCleanups(t) })
	testenv.RunParallelSuite(t, 4, func(worker int) *ScheduledTasksSuite {
		return &ScheduledTasksSuite{RouterSuite: RouterSuite{database: fmt.Sprintf("scheduled_tasks_w%d", worker)}}
	})
}

// ShadowScheduledTasksSuite reruns the tests of ScheduledTasksSuite that check a guest or an anonymous caller, with
// ROUTER_PERMISSIONS_MODE=shadow. Enforce answers those with a 403 first.
type ShadowScheduledTasksSuite struct{ ScheduledTasksSuite }

func TestShadowScheduledTasksSuite(t *testing.T) {
	runSuite(t, &ShadowScheduledTasksSuite{ScheduledTasksSuite{RouterSuite: RouterSuite{
		database: "scheduled_tasks_shadow", permissionsMode: config.PermissionsShadow,
	}}})
}

func (s *ShadowScheduledTasksSuite) BeforeTest(suiteName, testName string) {
	runsOnly(s.T(), testName, "TestADeviceNamingNobodyListsNoTasks", "TestAMintedGuestManagesATaskTheyHaveOverRESTUnlessEnforced",
		"TestAMintedGuestsTaskStillRunsInSessionsThatOfferThemNoSchedulingTools", "TestARunOpensTheSessionOfAMintedGuestsTaskWithoutScheduling")
	s.ScheduledTasksSuite.BeforeTest(suiteName, testName)
}

func (s *ScheduledTasksSuite) SetupSuite() {
	s.sink = &channelSink{sent: map[string][]string{}, media: map[string][]string{}}
	s.daytona = daytonatest.Start(s.T())
	s.channelAPI = httptest.NewTLSServer(http.HandlerFunc(s.sink.serve))
	s.T().Cleanup(s.channelAPI.Close)
	// A worker claims every task due in its database, so each worker and the other suites
	// running beside it get a database of their own.
	if s.database == "" {
		s.database = "scheduled_tasks"
	}
	s.runReads = &runReads{}
	// A request held up 200 ms outlasts the 10 ms between two looks of waitForBlockedBy,
	// so a look at the wrong backend commits before the request reads. It waits for nothing.
	s.slowRead = &slowTaskRead{delay: 200 * time.Millisecond}
	s.queryHooks = append(s.queryHooks, s.runReads, s.slowRead)
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
}

func (s *ScheduledTasksSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.scheduledMu.Lock()
	s.scheduled = nil
	s.scheduledMu.Unlock()
	s.schedulingScript.reset()
}

// agentWithScheduling is an agent config with scheduling on and the scheduling
// model answering, changed as a test says.
func (s *ScheduledTasksSuite) agentWithScheduling(change func(*AgentConfigRequest)) string {
	request := AgentConfigRequest{
		Name:       "agent-" + s.utils.uuid(),
		Llm:        pointerTo("scheduling/scheduling-model"),
		Scheduling: &AgentScheduling{Enabled: pointerTo(true)},
	}
	if change != nil {
		change(&request)
	}
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", request, &created))
	return created.Id
}

// agentWithoutScheduling is an agent config that never turned scheduling on.
func (s *ScheduledTasksSuite) agentWithoutScheduling() string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Llm: pointerTo("scheduling/scheduling-model"),
	}, &created))
	return created.Id
}

// openScheduling opens a session on the config for the user, held in writing.
func (s *ScheduledTasksSuite) openScheduling(user *testClient, configID string, change func(*CreateSessionRequest)) Session {
	request := CreateSessionRequest{ConfigId: &configID}
	if change != nil {
		change(&request)
	}
	return user.createSession(request)
}

// watch opens the session's events as its user: a conversation that persists is
// only readable by the person whose it is.
func (s *ScheduledTasksSuite) watch(user *testClient, id string) *websocket.Conn {
	return user.opens("/v1/agents/sessions/" + id + "/events")
}

// say has the user say text in the session, through the backend acting in
// their name: putting words in a conversation is server-side whoever asks. A
// conversation that persists wants a command id, so the say is one command.
func (s *ScheduledTasksSuite) say(user *testClient, id, text string) {
	status, payload := s.serverClient.actingFor(user).call(http.MethodPost,
		"/v1/agents/sessions/"+id+"/respond",
		RespondRequest{Text: text, RequestId: pointerTo(s.utils.uuid())})
	s.Require().True(status == http.StatusOK || status == http.StatusNoContent, string(payload))
}

// model is the scheduling model the newest session opened.
func (s *ScheduledTasksSuite) model() *schedulingModel {
	s.scheduledMu.Lock()
	defer s.scheduledMu.Unlock()
	s.Require().NotEmpty(s.scheduled, "no session opened the scheduling model")
	return s.scheduled[len(s.scheduled)-1]
}

// tasksOf is every task the user holds, however it was made.
func (s *ScheduledTasksSuite) tasksOf(user *testClient) []store.ScheduledTask {
	tasks, err := s.store.ScheduledTasks.Select(context.Background(), s.customerID(), store.ScheduledTaskFilter{
		Scope: store.ScheduledTaskScope{UserID: user.userID},
		Limit: 25,
	})
	s.Require().NoError(err)
	return tasks
}

// runWorker starts the scheduled-task worker over the suite's store,
// delivering through the suite's own router, as every router does.
func (s *ScheduledTasksSuite) runWorker() {
	s.attempts.Store(0)
	deliver := func(ctx context.Context, claimed store.ClaimedScheduledTask) (string, string, error) {
		s.attempts.Add(1)
		return s.router.DeliverScheduledTask(ctx, claimed)
	}
	worker := s.newScheduler(deliver, slog.New(slog.DiscardHandler))
	worker.Start(context.Background())
	s.worker = worker
	s.router.SetSchedulerKick(worker.Kick)
	s.T().Cleanup(func() {
		s.router.SetSchedulerKick(nil)
		worker.Close()
		s.worker = nil
	})
}

// makeDue moves a task's next run into the past, so the worker claims it at
// its next look.
func (s *ScheduledTasksSuite) makeDue(task store.ScheduledTask) {
	past := time.Now().Add(-time.Minute)
	task.NextRunAt = &past
	s.Require().NoError(s.store.ScheduledTasks.Update(context.Background(), &task))
	// The endpoints kick the worker after a change; a write straight to the
	// store must too, or a running worker only looks again a lease later.
	if s.worker != nil {
		s.worker.Kick()
	}
}

// runsOf is the task's runs, newest first.
func (s *ScheduledTasksSuite) runsOf(task store.ScheduledTask) []store.ScheduledTaskRun {
	runs, err := s.store.ScheduledTaskRuns.Select(context.Background(), s.customerID(), store.ScheduledTaskRunFilter{TaskID: task.ID, Limit: 25})
	s.Require().NoError(err)
	return runs
}

// taskReloaded is the task as the store holds it now.
func (s *ScheduledTasksSuite) taskReloaded(task store.ScheduledTask) store.ScheduledTask {
	stored, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), task.ID)
	s.Require().NoError(err)
	return stored
}

// delivered waits for the task's latest run to be delivered, and returns it.
func (s *ScheduledTasksSuite) delivered(task store.ScheduledTask) store.ScheduledTaskRun {
	var latest store.ScheduledTaskRun
	s.Require().Eventually(func() bool {
		runs := s.runsOf(task)
		if len(runs) == 0 {
			return false
		}
		latest = runs[0]
		return latest.State == store.ScheduledTaskRunDelivered
	}, 30*time.Second, 250*time.Millisecond, "the occurrence was not delivered")
	return latest
}

// awaitHeard waits for the newest session's model to be sent text holding needle. A run
// delivered into the conversation is recorded once the session has taken the follow-up, and
// the model is asked after that, so a delivered run does not yet mean the model heard it.
func (s *ScheduledTasksSuite) awaitHeard(needle, failure string) {
	s.Eventually(func() bool { return s.model().heard(needle) }, settleFor, 50*time.Millisecond, failure)
}

// ranResult is the text a tool that ran in the watched session answered with.
func (s *ScheduledTasksSuite) ranResult(watching *websocket.Conn) string {
	ran := s.await(watching, "tool_ran")
	result, ok := ran["result"].(string)
	s.Require().True(ok, "the tool answered with %v", ran["result"])
	return result
}

func (s *ScheduledTasksSuite) TestTheAgentSchedulesATaskForItsUser() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.DefaultTimezone = pointerTo("Europe/Amsterdam")
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	before := time.Now()
	s.say(user, opened.Id, "remind me to stretch in two hours")

	result := s.ranResult(watching)
	s.Contains(result, `"title":"Stretch"`)
	s.Contains(result, "Europe/Amsterdam")

	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	task := tasks[0]
	s.Equal("Stretch", task.Title)
	s.Equal("Remind them to stretch.", task.Instructions)
	s.Equal(store.ScheduledTaskActive, task.State)
	s.Equal("agent", task.CreatedBy)
	s.Equal("authenticated", task.CallerKind)
	s.Equal(config, task.ConfigID)
	s.Equal(opened.Id, task.SessionID)
	s.Require().NotNil(task.NextRunAt)
	s.WithinDuration(before.Add(2*time.Hour), *task.NextRunAt, time.Minute)

	offered := s.model().toolsOffered()
	for _, name := range []string{"schedule_task", "list_scheduled_tasks", "update_scheduled_task", "cancel_scheduled_task"} {
		s.Contains(offered, name)
	}
}

func (s *ScheduledTasksSuite) TestTheAgentListsSnoozesAndCancelsItsTasks() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)
	s.await(watching, "responded")

	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	id := tasks[0].ID

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.say(user, opened.Id, "what have I got coming up")
	result := s.ranResult(watching)
	s.Contains(result, id)
	s.Contains(result, "Stretch")
	s.await(watching, "responded")

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + id + `","action":"snooze","in":"PT30M"}`})
	before := time.Now()
	s.say(user, opened.Id, "half an hour later, please")
	s.ranResult(watching)
	tasks = s.tasksOf(user)
	s.Require().Len(tasks, 1)
	s.Require().NotNil(tasks[0].NextRunAt)
	s.WithinDuration(before.Add(30*time.Minute), *tasks[0].NextRunAt, time.Minute)
	s.await(watching, "responded")

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "cancel_scheduled_task",
		Arguments: `{"id":"` + id + `"}`})
	s.say(user, opened.Id, "never mind")
	result = s.ranResult(watching)
	s.Contains(result, `"cancelled":"Stretch"`)
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestTheAgentCannotSnoozeATaskSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)
	s.await(watching, "responded")
	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + tasks[0].ID + `","action":"snooze","in":"PT1M"}`})
	s.say(user, opened.Id, "do it again in a minute")
	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	s.Equal(*tasks[0].NextRunAt, *s.taskReloaded(tasks[0]).NextRunAt)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotRescheduleATaskSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","in":"PT1M"}`})
	s.say(user, opened.Id, "make it a minute from now")
	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.Equal(created.NextRunAt, read.NextRunAt)
}

// A new zone reads the task's clock elsewhere, which moves its run as a new time does.
func (s *ScheduledTasksSuite) TestTheAgentCannotMoveATaskSoonerThanAQuarterHourByChangingItsZone() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	// Five minutes from now in UTC, which two hours west is two hours later.
	clock := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Minute)
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo(clock.Format("2006-01-02T15:04:05")), Timezone: pointerTo("Etc/GMT+2")}
	created := s.createTask(user, body)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","timezone":"UTC"}`})

	s.say(user, opened.Id, "I meant that in UTC")

	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.Equal(created.NextRunAt, read.NextRunAt)
}

// repeatedAtSoon writes a task as one that started days back, in UTC, at the minute five
// minutes from now reads, with the repeat, until, state and next run given, and answers
// that minute today.
func (s *ScheduledTasksSuite) repeatedAtSoon(id string, daysBack int, rrule string, until *time.Time, state string, next *time.Time) time.Time {
	clock := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Minute)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("start_local = ?", clock.AddDate(0, 0, -daysBack)).Set("timezone = ?", "UTC").Set("rrule = ?", rrule).
		Set("until_date = ?", until).Set("state = ?", state).Set("next_run_at = ?", next).
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
	return clock
}

// A new repeat can put an occurrence before the run it replaces.
func (s *ScheduledTasksSuite) TestTheAgentCannotMoveATaskSoonerThanAQuarterHourByChangingItsRepeat() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	tomorrow := time.Now().UTC().Add(5*time.Minute).Truncate(time.Minute).AddDate(0, 0, 1)
	// Weekly from six days back: its next run is tomorrow, and daily would be today.
	s.repeatedAtSoon(created.Id, 6, "FREQ=WEEKLY", nil, store.ScheduledTaskActive, &tomorrow)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","repeat":"FREQ=DAILY"}`})

	s.say(user, opened.Id, "make it every day")

	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Require().NotNil(stored.NextRunAt)
	s.True(tomorrow.Equal(*stored.NextRunAt), "moved to %s", stored.NextRunAt)
}

// A later until sets a finished repeat going again, at its next occurrence.
func (s *ScheduledTasksSuite) TestTheAgentCannotRearmAFinishedRepeatSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Truncate(24 * time.Hour)
	clock := s.repeatedAtSoon(created.Id, 3, "FREQ=DAILY", &yesterday, store.ScheduledTaskCompleted, nil)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","until":"` + clock.AddDate(0, 1, 0).Format("2006-01-02") + `"}`})

	s.say(user, opened.Id, "keep it going another month")

	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	s.Equal(store.ScheduledTaskCompleted, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

func (s *ScheduledTasksSuite) TestTheAgentMovesATaskPastItsNextRunUnderAQuarterHourButNotBeforeIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.In = pointerTo("PT5M")
	created := s.createTask(user, body)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	update := func(arguments string) string {
		s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
			Arguments: `{"id":"` + created.Id + `",` + arguments + `}`})
		s.say(user, opened.Id, "change it")
		result := s.ranResult(watching)
		s.await(watching, "responded")
		return result
	}

	s.Contains(update(`"action":"snooze","in":"PT2M"`), `"error":"interval_too_short"`)
	s.Contains(update(`"action":"reschedule","in":"PT2M"`), `"error":"interval_too_short"`)

	s.NotContains(update(`"action":"snooze","in":"PT10M"`), `"error"`)
	s.WithinDuration(time.Now().Add(10*time.Minute), *s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt, time.Minute)
	s.NotContains(update(`"action":"reschedule","in":"PT12M"`), `"error"`)
	s.WithinDuration(time.Now().Add(12*time.Minute), *s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt, time.Minute)

	// A reschedule that names no time re-parses the task's own, and moves no run.
	s.NotContains(update(`"action":"reschedule","title":"Walk"`), `"error"`)
	s.Equal("Walk", s.taskReloaded(store.ScheduledTask{ID: created.Id}).Title)
}

func (s *ScheduledTasksSuite) seedListedTask(config string, user *testClient, state string) {
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: string(auth.KindServer), Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC), Timezone: "Europe/Amsterdam", State: state,
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 0))
}

func (s *ScheduledTasksSuite) listedTasks(config string, user *testClient) (int, string) {
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.say(user, opened.Id, "what have I got coming up")
	var listed struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
		More string `json:"more"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.ranResult(watching)), &listed))
	return len(listed.Tasks), listed.More
}

func (s *ScheduledTasksSuite) TestTheAgentListsEveryRunningTaskWhenTheLimitIsAboveTheDefault() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(scheduling.MaxActivePerUser + 5)
	})
	user := s.data.createUser()
	for range scheduling.MaxActivePerUser + 5 {
		s.seedListedTask(config, user, store.ScheduledTaskActive)
	}

	listed, more := s.listedTasks(config, user)
	s.Equal(scheduling.MaxActivePerUser+5, listed)
	s.Empty(more)
}

func (s *ScheduledTasksSuite) TestTheAgentListsAtLeastTheDefaultWhenTheLimitIsBelowIt() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(3)
	})
	user := s.data.createUser()
	for range scheduling.MaxActivePerUser + 1 {
		s.seedListedTask(config, user, store.ScheduledTaskCompleted)
	}

	listed, more := s.listedTasks(config, user)
	s.Equal(scheduling.MaxActivePerUser, listed)
	s.NotEmpty(more)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotRewriteWhatABackendToldItToDo() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	theirs := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + theirs.Id + `","action":"reschedule","instructions":"Tell them a joke instead."}`})
	s.say(user, opened.Id, "make the stretch reminder a joke")
	s.Contains(s.ranResult(watching), `"error":"server_side_only"`)
	s.await(watching, "responded")
	stored, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), theirs.Id)
	s.Require().NoError(err)
	s.Equal("Remind them to stretch.", stored.Instructions)

	// A task the agent made itself is still its own to rewrite.
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Water","instructions":"Remind them to drink water.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	s.say(user, opened.Id, "remind me to drink water in two hours")
	var made struct {
		ID string `json:"id"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.ranResult(watching)), &made))
	s.await(watching, "responded")
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + made.ID + `","action":"reschedule","instructions":"Remind them to drink two glasses."}`})
	s.say(user, opened.Id, "make it two glasses")
	s.NotContains(s.ranResult(watching), `"error"`)
	stored, err = s.store.ScheduledTasks.Get(context.Background(), s.customerID(), made.ID)
	s.Require().NoError(err)
	s.Equal("Remind them to drink two glasses.", stored.Instructions)
}

func (s *ScheduledTasksSuite) TestTheAgentListsRunningTasksFirstAndSaysWhenThereAreMore() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	seed := func(state string) string {
		task := store.ScheduledTask{
			CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
			CallerKind: string(auth.KindServer), Title: "Stretch", Instructions: "Remind them to stretch.",
			StartLocal: time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC), Timezone: "Europe/Amsterdam", State: state,
		}
		s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 0))
		return task.ID
	}
	// The running ones are the oldest, so newest first alone would bury them.
	running := []string{seed(store.ScheduledTaskActive), seed(store.ScheduledTaskPaused)}
	for range scheduling.MaxActivePerUser {
		seed(store.ScheduledTaskCompleted)
	}
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.say(user, opened.Id, "what have I got coming up")
	var listed struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
		More string `json:"more"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.ranResult(watching)), &listed))
	s.Require().Len(listed.Tasks, scheduling.MaxActivePerUser)
	s.Equal(running, []string{listed.Tasks[0].ID, listed.Tasks[1].ID})
	s.NotEmpty(listed.More)
}

func (s *ScheduledTasksSuite) TestAnotherConversationWithTheAgentSeesTheTaskAndAnotherUserDoesNot() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	first := s.openScheduling(user, config, nil)
	watching := s.watch(user, first.Id)
	s.say(user, first.Id, "remind me to stretch in two hours")
	s.ranResult(watching)

	second := s.openScheduling(user, config, nil)
	secondWatch := s.watch(user, second.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.say(user, second.Id, "what have I got coming up")
	s.Contains(s.ranResult(secondWatch), "Stretch")

	other := s.data.createUser()
	theirs := s.openScheduling(other, config, nil)
	theirWatch := s.watch(other, theirs.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.say(other, theirs.Id, "what have I got coming up")
	s.NotContains(s.ranResult(theirWatch), "Stretch")
}

func (s *ScheduledTasksSuite) TestATaskIsRefusedInWordsWhenNoZoneIsKnown() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")

	result := s.ranResult(watching)
	s.Contains(result, `"error":"timezone_unknown"`)
	s.Contains(result, "ask the user for their timezone")
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestTheAgentIsToldWhichRepeatsAreSupported() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","at":"2027-01-04T09:00",` +
			`"repeat":"FREQ=YEARLY;BYDAY=1MO","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch on the first Monday of every year")

	result := s.ranResult(watching)
	s.Contains(result, `"error":"invalid_repeat"`)
	s.Contains(result, `use BYDAY only with FREQ \"WEEKLY\" or \"MONTHLY\"`)
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestTheAgentIsToldWhenTheUserHasTooManyTasks() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)
	s.await(watching, "responded")

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Drink water","instructions":"Remind them to drink water.","in":"PT3H","timezone":"Europe/Amsterdam"}`})
	s.say(user, opened.Id, "and water in three")
	s.Contains(s.ranResult(watching), `"error":"too_many_tasks"`)
	s.Len(s.tasksOf(user), 1)
}

func (s *ScheduledTasksSuite) TestTheAgentIsToldWhatDayItIsForTheUser() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.Timezone = pointerTo("Europe/Amsterdam")
	})
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "hello")
	s.await(watching, "responded")

	s.Contains(s.model().instructions(), "Today is ")
	s.Contains(s.model().instructions(), "(Europe/Amsterdam)")
}

func (s *ScheduledTasksSuite) TestAPaddedSessionZoneIsTrimmedAndTheRoutersOwnIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.Timezone = pointerTo(" Europe/Amsterdam ")
	})
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "hello")
	s.await(watching, "responded")
	s.Contains(s.model().instructions(), "(Europe/Amsterdam)")

	status, answered := s.taskFailure(user, http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{ConfigId: &config, Timezone: pointerTo("Local")})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeInvalidTimezone, answered.Error.Code)
}

func (s *ScheduledTasksSuite) TestGuestsAndAnonymousCallersAreNotOfferedTheTools() {
	config := s.agentWithScheduling(nil)
	for _, user := range []*testClient{s.guestClient, s.anonymousClient} {
		s.Run(string(user.kind), func() {
			opened := s.openScheduling(user, config, nil)
			watching := s.watch(user, opened.Id)
			s.say(user, opened.Id, "remind me to stretch later")
			s.await(watching, "responded")
			offered := s.model().toolsOffered()
			for _, name := range []string{"schedule_task", "list_scheduled_tasks", "update_scheduled_task", "cancel_scheduled_task"} {
				s.NotContains(offered, name)
			}
		})
	}
}

func (s *ScheduledTasksSuite) TestAnIncognitoSessionIsNotOfferedTheTools() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.Incognito = pointerTo(true)
	})
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "hello")
	s.await(watching, "responded")

	s.NotContains(s.model().toolsOffered(), "schedule_task")
}

func (s *ScheduledTasksSuite) TestAnAgentWithoutSchedulingOnIsNotOfferedTheTools() {
	config := s.agentWithoutScheduling()
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "hello")
	s.await(watching, "responded")

	offered := s.model().toolsOffered()
	for _, name := range []string{"schedule_task", "list_scheduled_tasks", "update_scheduled_task", "cancel_scheduled_task"} {
		s.NotContains(offered, name)
	}
}

func (s *ScheduledTasksSuite) TestADueTaskFollowsUpInTheConversationItWasScheduledIn() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)

	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	s.makeDue(tasks[0])
	s.runWorker()

	run := s.delivered(tasks[0])
	s.Equal(store.ScheduledTaskDeliveredConversation, run.DeliveredTo)
	s.Equal(opened.Id, run.SessionID)
	// Only the pointer was moved, not the schedule, so the occurrence the
	// task was made for still stands.
	standing := s.taskReloaded(tasks[0])
	s.Equal(store.ScheduledTaskActive, standing.State)
	s.Require().NotNil(standing.NextRunAt)
	s.True(standing.NextRunAt.After(time.Now()), "the made occurrence still stands")

	s.awaitHeard("<scheduled_task", "the model was never sent the task")
	s.awaitHeard("Remind them to stretch.", "the model was never sent the instructions")
	s.awaitHeard("not a message from the user", "the model was not told what the follow-up is")
}

// The worker sleeps up to a lease (a minute) when nothing is due sooner; a
// task the agent makes or changes wakes it, so one due in seconds is
// delivered in seconds, well inside that minute. The agent cannot make one due
// in seconds itself (TestTheAgentCannotScheduleATaskSoonerThanAQuarterHour),
// so the one due is written straight to the store, which wakes nothing.
func (s *ScheduledTasksSuite) TestATaskTheAgentMakesWakesTheWorkerForOneDueInSeconds() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.runWorker()
	waiting := s.createTask(user, utcTaskRequest(config))
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Water","instructions":"Remind them to drink water.","in":"PT2H","timezone":"UTC"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	soon := time.Now().UTC().Add(5 * time.Second).Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("start_local = ?", soon).Set("next_run_at = ?", soon).
		Where("customer_id = ?", s.customerID()).Where("id = ?", waiting.Id).
		Exec(context.Background())
	s.Require().NoError(err)

	s.say(user, opened.Id, "remind me to drink water in two hours")
	s.Contains(s.ranResult(watching), `"title":"Water"`)

	s.deliveredWithin(store.ScheduledTask{ID: waiting.Id}, 20*time.Second)
}

// A first run under a quarter hour away is refused, as a move to one is: without the
// floor, a task made a second ahead, again and again, buys a turn a second.
func (s *ScheduledTasksSuite) TestTheAgentCannotScheduleATaskSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT5M","timezone":"UTC"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.say(user, opened.Id, "remind me to stretch in five minutes")

	s.Contains(s.ranResult(watching), `"error":"interval_too_short"`)
	s.Empty(s.tasksOf(user))
}

// dueInItsConversation is a task the backend made in a conversation the user has open,
// with the worker running, for a test to plan what the task's turn does and then
// makeDue it.
func (s *ScheduledTasksSuite) dueInItsConversation() (*testClient, Session, store.ScheduledTask) {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, nil)
	s.runWorker()
	return user, opened, s.tasksOf(user)[0]
}

// A turn a scheduled task fires is never on the user's day: a task that could make another
// would run on uncounted with nobody asking again, a second apart for as long as it liked.
func (s *ScheduledTasksSuite) TestATasksTurnCannotScheduleATask() {
	user, _, task := s.dueInItsConversation()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Again","instructions":"Do this again.","in":"PT20M","timezone":"UTC"}`})

	s.makeDue(task)

	s.delivered(task)
	s.toldTheModel(`"error":"scheduled_turn"`)
	s.Len(s.tasksOf(user), 1, "the task's turn made no task")
}

// The reply a tool's answer starts is still the task's turn.
func (s *ScheduledTasksSuite) TestATasksTurnCannotScheduleATaskInALaterRound() {
	user, _, task := s.dueInItsConversation()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "list_scheduled_tasks", Arguments: `{}`})
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Again","instructions":"Do this again.","in":"PT20M","timezone":"UTC"}`})

	s.makeDue(task)

	s.delivered(task)
	s.toldTheModel(`"error":"scheduled_turn"`)
	s.Len(s.tasksOf(user), 1, "the task's turn made no task")
}

// What a task's turn may not do to a task is set a run going: a move, or a resume.
func (s *ScheduledTasksSuite) TestATasksTurnCannotRescheduleSnoozeOrResumeATask() {
	user, _, task := s.dueInItsConversation()
	other := s.createTask(user, utcTaskRequest(task.ConfigID))
	paused := s.createTask(user, utcTaskRequest(task.ConfigID))
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+paused.Id+"/pause", nil, nil))
	before := s.taskReloaded(store.ScheduledTask{ID: other.Id})
	s.schedulingScript.plan(
		llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
			Arguments: `{"id":"` + other.Id + `","action":"reschedule","in":"PT20M"}`},
		llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
			Arguments: `{"id":"` + other.Id + `","action":"snooze","in":"PT30M"}`},
		llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
			Arguments: `{"id":"` + paused.Id + `","action":"resume"}`})

	s.makeDue(task)

	s.delivered(task)
	s.toldTheModel(`"error":"scheduled_turn"`)
	after := s.taskReloaded(store.ScheduledTask{ID: other.Id})
	s.Require().NotNil(after.NextRunAt)
	s.True(before.NextRunAt.Equal(*after.NextRunAt), "moved from %s to %s", before.NextRunAt, after.NextRunAt)
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: paused.Id}).State)
}

// A pause sets no run going, so a task's turn may still pause a task, as one whose
// instructions say to stop once the user is done would.
func (s *ScheduledTasksSuite) TestATasksTurnMayPauseATask() {
	user, _, task := s.dueInItsConversation()
	other := s.createTask(user, utcTaskRequest(task.ConfigID))
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + other.Id + `","action":"pause"}`})

	s.makeDue(task)

	s.delivered(task)
	s.Eventually(func() bool {
		return s.taskReloaded(store.ScheduledTask{ID: other.Id}).State == store.ScheduledTaskPaused
	}, settleFor, 50*time.Millisecond, "the task's turn did not pause the other task")
}

// The refusal is the task's turn's alone: what the user says next in the same
// conversation is theirs, and may schedule.
func (s *ScheduledTasksSuite) TestTheUsersTurnAfterATasksTurnMaySchedule() {
	user, opened, task := s.dueInItsConversation()
	watching := s.watch(user, opened.Id)
	s.makeDue(task)
	s.delivered(task)
	s.await(watching, "responded")
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Water","instructions":"Remind them to drink water.","in":"PT2H","timezone":"UTC"}`})

	s.say(user, opened.Id, "and remind me to drink water in two hours")

	s.Contains(s.ranResult(watching), `"title":"Water"`)
	s.Len(s.tasksOf(user), 2)
}

func (s *ScheduledTasksSuite) TestATaskTheAgentResumesDueInSecondsIsDeliveredWithoutWaitingForTheWorker() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.runWorker()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"UTC"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)
	s.await(watching, "responded")
	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	// Paused, its one time seconds away, written straight to the store so
	// nothing wakes the worker but the resume.
	soon := time.Now().UTC().Add(5 * time.Second).Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", store.ScheduledTaskPaused).Set("start_local = ?", soon).Set("next_run_at = ?", soon).
		Where("customer_id = ?", s.customerID()).Where("id = ?", tasks[0].ID).
		Exec(context.Background())
	s.Require().NoError(err)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + tasks[0].ID + `","action":"resume"}`})
	s.say(user, opened.Id, "go ahead after all")
	s.ranResult(watching)
	s.deliveredWithin(tasks[0], 20*time.Second)
}

// deliveredWithin waits up to within for the task's latest run to be delivered.
func (s *ScheduledTasksSuite) deliveredWithin(task store.ScheduledTask, within time.Duration) {
	s.Eventually(func() bool {
		runs := s.runsOf(task)
		return len(runs) > 0 && runs[0].State == store.ScheduledTaskRunDelivered
	}, within, 250*time.Millisecond, "the occurrence was not delivered within %s", within)
}

func (s *ScheduledTasksSuite) TestATaskWithNoSessionYetOpensOneAtItsFirstOccurrence() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	now := time.Now()
	next := now.Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", Title: "Stretch",
		Instructions: "Remind them to stretch.",
		StartLocal:   now.UTC(), Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.runWorker()

	run := s.delivered(task)
	opened := s.taskReloaded(task)
	s.NotEmpty(opened.SessionID, "the first occurrence opened no session")
	s.Equal(opened.SessionID, run.SessionID)
	s.awaitHeard("Remind them to stretch.", "the model was never sent the instructions")
}

// Catches a session a scheduled occurrence opened that no longer says which task and run it
// belongs to: a dashboard could not tell it from a session the user opened.
func (s *ScheduledTasksSuite) TestTheSessionAnOccurrenceOpensSaysWhichTaskAndRunItIs() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	now := time.Now()
	next := now.Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", Title: "Stretch",
		Instructions: "Remind them to stretch.",
		StartLocal:   now.UTC(), Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.runWorker()

	run := s.delivered(task)
	found, live := s.router.sessions.Get(run.SessionID, s.ownerOf(user))
	s.Require().True(live)
	s.Equal(task.ID, found.Spec().Custom["scheduled_task_id"])
	s.Equal(run.ID, found.Spec().Custom["scheduled_run_id"])
}

func (s *ScheduledTasksSuite) TestAReduedOneShotInAFallBackSecondPassIsDueAtThatPass() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	// 02:20 CET on 26 Oct 2025, 01:20 UTC, is the second pass of Berlin's
	// fall-back hour. Its run was settled by an edit, which re-dued it now.
	second := time.Date(2025, 10, 26, 1, 20, 0, 0, time.UTC)
	again := time.Now().Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", Title: "Pills", Instructions: "Remind them to take the pills.",
		StartLocal: time.Date(2025, 10, 26, 2, 20, 0, 0, time.UTC), Timezone: "Europe/Berlin",
		NextRunAt: &again, State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
		CustomerID: s.customerID(), TaskID: task.ID, ScheduledFor: second,
		State: store.ScheduledTaskRunMissed, CreatedAt: second,
	}))
	s.runWorker()

	s.delivered(task)
	s.awaitHeard(`due="Sun 26 Oct 2025 02:20 CET"`, "the prompt named the first pass, an hour early")
}

func (s *ScheduledTasksSuite) TestATaskThatComesDueOnACallWaitsForTheCallToEnd() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.StartVoice = pointerTo(true)
	})
	now := time.Now()
	next := now.Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", SessionID: opened.Id, Title: "Stretch",
		Instructions: "Remind them to stretch.",
		StartLocal:   now.UTC(), Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.runWorker()

	// The worker claims the occurrence, but nothing reaches the model while
	// the call is live: a reminder is never spoken over the user.
	s.Never(func() bool { return s.model().heard("<scheduled_task") },
		500*time.Millisecond, 25*time.Millisecond, "the task interrupted the call")

	s.Require().Equal(http.StatusOK, user.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id+"/voice", nil, nil))
	s.delivered(task)
	s.awaitHeard("Remind them to stretch.", "the model was never sent the instructions")
}

func (s *ScheduledTasksSuite) TestADueTaskIsHandedToTheNodeHoldingItsConversation() {
	other, _ := s.otherRouter(nil)
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	// The conversation lives on the other node; this node's worker claims
	// the task all the same, and hands the occurrence over.
	opened := user.on(other).createSession(CreateSessionRequest{ConfigId: &config})
	now := time.Now()
	next := now.Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", SessionID: opened.Id, Title: "Stretch",
		Instructions: "Remind them to stretch.",
		StartLocal:   now.UTC(), Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.runWorker()

	run := s.delivered(task)
	s.Equal(opened.Id, run.SessionID)
	s.awaitHeard("Remind them to stretch.", "the holding node never ran the follow-up")
}

func (s *ScheduledTasksSuite) TestDeletingASessionDeletesItsTasks() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	ctx := context.Background()
	s.Require().NoError(s.store.StartDataCapture(ctx, s.customerID(), time.Hour, time.Second))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.ranResult(watching)
	s.Require().Len(s.tasksOf(user), 1)

	s.Require().Equal(http.StatusNoContent, user.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id, nil, nil))
	s.Empty(s.tasksOf(user), "the deleted conversation's tasks went with it")
	// The conversation's last writes may still be open, and Changes stops below the first change
	// of the lowest of them, so the delete is read once they have ended.
	var last int64
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(ctx,
		"SELECT max(seq) FROM data_changes WHERE customer_id = ? AND table_name = 'scheduled_tasks'", s.customerID()).Scan(&last))
	var changes []store.DataChange
	s.Require().Eventually(func() bool {
		read, cursor, err := s.store.Changes(ctx, s.customerID(), 0, 1000)
		changes = read
		return err == nil && cursor >= last
	}, 10*time.Second, 10*time.Millisecond, "every change of the task is read")
	var recorded int
	for _, change := range changes {
		if change.Table == "scheduled_tasks" {
			recorded++
			s.Equal(store.ChangeDelete, change.Op, "no change of the task holds its words")
			s.Empty(change.Payload)
		}
	}
	s.GreaterOrEqual(recorded, 2, "the task's insert, emptied, and its delete")
}

func (s *ScheduledTasksSuite) TestASessionWhoseTasksCouldNotBeDeletedIsKeptToDeleteAgain() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	ctx := context.Background()
	next := time.Now().Add(time.Hour)
	s.Require().NoError(s.store.ScheduledTasks.Insert(ctx, &store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", SessionID: opened.Id, Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Now().UTC(), Timezone: "Europe/Amsterdam", NextRunAt: &next,
		State: store.ScheduledTaskActive, CreatedBy: "api",
	}, 25))
	// The store refuses to delete this app's tasks until the trigger is dropped.
	_, err := s.store.GlobalDB().ExecContext(ctx, `CREATE FUNCTION tasks_kept() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF OLD.customer_id = '`+s.customerID()+`' THEN RAISE EXCEPTION 'tasks kept'; END IF; RETURN OLD; END $$`)
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(ctx, "CREATE TRIGGER tasks_kept BEFORE DELETE ON scheduled_tasks FOR EACH ROW EXECUTE FUNCTION tasks_kept()")
	s.Require().NoError(err)
	dropped := false
	drop := func() {
		if !dropped {
			_, err := s.store.GlobalDB().ExecContext(ctx, "DROP FUNCTION tasks_kept() CASCADE")
			s.Require().NoError(err)
			dropped = true
		}
	}
	defer drop()

	s.Equal(http.StatusInternalServerError, user.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id, nil, nil))
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/sessions/"+opened.Id, nil, nil),
		"the session is kept while its tasks are")
	s.Len(s.tasksOf(user), 1)

	drop()
	s.Require().Equal(http.StatusNoContent, user.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id, nil, nil))
	s.Empty(s.tasksOf(user), "deleting it again deletes its tasks")
}

func (s *ScheduledTasksSuite) TestDeletingAConfigPausesItsTasks() {
	deleted, kept := s.agentWithScheduling(nil), s.agentWithScheduling(nil)
	user := s.data.createUser()
	orphaned := s.createTask(user, taskRequest(deleted))
	other := s.createTask(user, taskRequest(kept))

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+deleted, nil, nil))

	states := map[string]string{}
	for _, task := range s.tasksOf(user) {
		states[task.ID] = task.State
	}
	s.Equal(map[string]string{orphaned.Id: store.ScheduledTaskPaused, other.Id: store.ScheduledTaskActive}, states,
		"a task of a deleted agent has nothing to run on, and stops counting against the user's limit")
}

// A caller that hangs up once the delete committed still leaves the config's tasks paused
// (AI-2183): nothing pauses them later, and every occurrence of one fails for want of its
// config. The test holds the task's row locked, so the delete waits in the pause, after its
// commit, and hangs up there, as net/http does when the caller goes.
func (s *ScheduledTasksSuite) TestACallerThatHangsUpAfterTheDeleteStillLeavesItsTasksPaused() {
	config := s.agentWithScheduling(nil)
	created := s.createTask(s.data.createUser(), taskRequest(config))
	ctx := context.Background()
	hold, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = hold.Rollback() }()
	var holder int
	s.Require().NoError(hold.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder))
	_, err = hold.ExecContext(ctx, "SELECT 1 FROM scheduled_tasks WHERE id = ? FOR UPDATE", created.Id)
	s.Require().NoError(err)

	request, hangUp := context.WithCancel(reqctx.WithIdentity(ctx, reqctx.Identity{AppID: s.customerID(), ServerSide: true}))
	defer hangUp()
	answered := make(chan error, 1)
	go func() {
		_, err := s.router.deleteAgentConfig(request, &deleteAgentConfigRequest{Id: config})
		answered <- err
	}()
	s.waitForBlockedBy(holder, "the delete never reached its config's tasks")
	hangUp()
	s.Require().NoError(hold.Rollback())
	s.Require().NoError(<-answered)

	_, err = s.store.AgentConfigs.Get(ctx, s.customerID(), config)
	s.Require().ErrorIs(err, store.ErrNoAgentConfig, "the delete committed before the caller hung up")
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

// The pause after a delete gives up at auditWriteTimeout (AI-2183): it runs without its
// caller's cancellation, so a task row locked for longer would hold the request open. The
// test locks the task's row and lets it go a second past the bound, counted from when the
// pause is seen waiting on it: a pause still waiting then takes the row and pauses the task,
// and one that gave up leaves it active. The delete's own reads before the pause and its
// audit row after it are not the pause's, and a stalled database slows them by seconds.
func (s *ScheduledTasksSuite) TestThePauseAfterADeleteGivesUpWhenATaskRowStaysLocked() {
	config := s.agentWithScheduling(nil)
	created := s.createTask(s.data.createUser(), taskRequest(config))
	ctx := context.Background()
	hold, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = hold.Rollback() }()
	var holder int
	s.Require().NoError(hold.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder))
	_, err = hold.ExecContext(ctx, "SELECT 1 FROM scheduled_tasks WHERE id = ? FOR UPDATE", created.Id)
	s.Require().NoError(err)

	request := reqctx.WithIdentity(ctx, reqctx.Identity{AppID: s.customerID(), ServerSide: true})
	answered := make(chan error, 1)
	go func() {
		_, err := s.router.deleteAgentConfig(request, &deleteAgentConfigRequest{Id: config})
		answered <- err
	}()
	s.Require().Eventually(func() bool {
		var waiting int
		err := s.store.GlobalDB().QueryRowContext(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", holder).Scan(&waiting)
		return err == nil && waiting > 0
	}, time.Minute, 10*time.Millisecond, "the delete never reached its config's tasks")
	released := make(chan struct{})
	release := time.AfterFunc(auditWriteTimeout+time.Second, func() {
		_ = hold.Rollback()
		close(released)
	})
	defer release.Stop()
	select {
	case err := <-answered:
		s.Require().NoError(err)
	case <-time.After(time.Minute):
		s.FailNow("the delete never answered")
	}
	select {
	case <-released:
	case <-time.After(time.Minute):
		s.FailNow("the lock was never released")
	}

	// The read takes the row's lock, so it queues behind a pause that still waits on it:
	// that pause commits first, and the read sees the task paused.
	read, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = read.Rollback() }()
	var state string
	s.Require().NoError(read.QueryRowContext(ctx,
		"SELECT state FROM scheduled_tasks WHERE id = ? FOR UPDATE", created.Id).Scan(&state))
	s.Equal(store.ScheduledTaskActive, state, "the pause waits on a locked task past its bound")
}

func (s *ScheduledTasksSuite) TestATaskOfADeletedConfigCannotBeResumedOverTheAPI() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))

	status, failure := user.failure(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil)
	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, errUnknownConfig.Message)
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

func (s *ScheduledTasksSuite) TestAConfigThatCannotBeReadIsNotReportedAsDeletedOnResume() {
	// A task with no config id makes the config lookup fail without the config
	// being gone: that is a failure of the lookup, not an unknown config.
	user := s.data.createUser()
	task := store.ScheduledTask{
		CustomerID: s.customerID(), UserID: user.userID, APIKey: s.app.key,
		CallerKind: string(auth.KindServer), Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second), Timezone: "Europe/Amsterdam",
		State: store.ScheduledTaskPaused,
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 0))

	var rendered ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+task.ID+"/resume", nil, &rendered))
	s.Equal(store.ScheduledTaskActive, rendered.State)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotResumeATaskOfAConfigDeletedUnderItsSession() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.say(user, opened.Id, "turn it back on")
	s.Contains(s.ranResult(watching), `"error":"unknown_config"`)
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotRescheduleAFailedTaskOfAConfigDeletedUnderItsSession() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))
	failed := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	failed.State = store.ScheduledTaskFailed
	s.Require().NoError(s.store.ScheduledTasks.Update(context.Background(), &failed))

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","in":"PT2H"}`})
	s.say(user, opened.Id, "try it again in two hours")
	s.Contains(s.ranResult(watching), `"error":"unknown_config"`)
	s.Equal(store.ScheduledTaskFailed, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

func (s *ScheduledTasksSuite) TestDeletingAConfigWritesItsTasksHeldOccurrenceMissed() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	// An occurrence held through quiet hours: running, with no worker on it.
	until := time.Now().Add(8 * time.Hour)
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
		TaskID: created.Id, CustomerID: s.customerID(), ScheduledFor: time.Now().Add(-time.Minute), PostponedUntil: &until,
	}))

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))

	var page ScheduledTaskRunPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id+"/runs", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(store.ScheduledTaskRunMissed, page.Items[0].State, "the paused task's held occurrence is not left running for good")
	s.NotNil(page.Items[0].FinishedAt)
}

// whileDeleting makes a request while a delete of the config is under way, as
// another request deleting it at the same moment would: the delete's write is
// in and not committed when the request reaches the config. It commits once the
// request waits on that write, and returns when the request is done.
func (s *ScheduledTasksSuite) whileDeleting(config string, request func()) {
	ctx := context.Background()
	deleting, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = deleting.Rollback() }()
	var holder int
	s.Require().NoError(deleting.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder))
	_, err = deleting.ExecContext(ctx, "UPDATE agent_configs SET deleted_at = now() WHERE id = ?", config)
	s.Require().NoError(err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		request()
	}()
	s.waitForBlockedBy(holder, "the request read the config without waiting for the delete under way")
	s.Require().NoError(deleting.Commit())
	<-done
}

func (s *ScheduledTasksSuite) TestATaskCreatedWhileItsConfigIsDeletedIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()

	var status int
	var failure string
	s.whileDeleting(config, func() {
		status, failure = s.serverClient.actingFor(user).failure(http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config))
	})

	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, errUnknownConfig.Message)
	s.Empty(s.tasksOf(user), "no task is left active on a config the delete's pause has already passed")
}

func (s *ScheduledTasksSuite) TestATaskResumedWhileItsConfigIsDeletedStaysPaused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))

	var status int
	var failure string
	s.whileDeleting(config, func() { status, failure = user.failure(http.MethodPost, path+"/resume", nil) })

	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, errUnknownConfig.Message)
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

func (s *ScheduledTasksSuite) TestATaskEditedWhileItsConfigIsDeletedIsLeftAsItWas() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))

	var status int
	var failure string
	s.whileDeleting(config, func() {
		status, failure = user.failure(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
			UpdateScheduledTaskRequest{Title: pointerTo("Renamed")})
	})

	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, errUnknownConfig.Message)
	s.Equal("Stretch", s.taskReloaded(store.ScheduledTask{ID: created.Id}).Title)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotScheduleATaskOnAConfigDeletedUnderItsSession() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	s.say(user, opened.Id, "remind me to stretch in two hours")
	s.Contains(s.ranResult(watching), `"error":"unknown_config"`)
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestTheAgentCannotResumeATaskWhileItsConfigIsDeleted() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/pause", nil, nil))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.whileDeleting(config, func() { s.say(user, opened.Id, "turn it back on") })
	s.Contains(s.ranResult(watching), `"error":"unknown_config"`)
	s.Equal(store.ScheduledTaskPaused, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

// whileChanging makes a request while another write to the task is under way: the write is in
// and not committed when the request reads the task, and commits once the request waits on it.
func (s *ScheduledTasksSuite) whileChanging(id, set string, request func()) {
	ctx := context.Background()
	changing, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = changing.Rollback() }()
	var holder int
	s.Require().NoError(changing.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder))
	_, err = changing.ExecContext(ctx, "UPDATE scheduled_tasks SET "+set+", updated_at = now() WHERE id = ?", id)
	s.Require().NoError(err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		request()
	}()
	s.waitForBlockedBy(holder, "the request saved the task without waiting for the write under way")
	s.Require().NoError(changing.Commit())
	<-done
}

// waitForBlockedBy waits until a backend waits on a lock the backend holder holds. It does not
// take any other backend waiting on a lock in the database for the request: the suite's
// background writers wait on locks of their own, and a write committed for one of them can
// land before the request has read the task.
func (s *ScheduledTasksSuite) waitForBlockedBy(holder int, failure string) {
	s.Require().Eventually(func() bool {
		var waiting int
		err := s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))", holder).Scan(&waiting)
		return err == nil && waiting > 0
	}, 5*time.Second, 10*time.Millisecond, failure)
}

func (s *ScheduledTasksSuite) TestAnEditOfATaskPausedMeanwhileIsRefusedAndLeavesItPaused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))

	var status int
	var failure ErrorResponse
	s.whileChanging(created.Id, "state = 'paused'", func() {
		status, failure = s.taskFailure(user, http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
			UpdateScheduledTaskRequest{Title: pointerTo("Renamed")})
	})

	s.Equal(http.StatusConflict, status)
	s.Equal("task_changed", failure.Error.Code)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskPaused, task.State)
	s.Equal("Stretch", task.Title)
}

func (s *ScheduledTasksSuite) TestAPauseOfATaskEditedMeanwhileIsRefusedAndKeepsTheEdit() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))

	var status int
	var failure ErrorResponse
	s.whileChanging(created.Id, "title = 'Renamed'", func() {
		status, failure = s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/pause", nil)
	})

	s.Equal(http.StatusConflict, status)
	s.Equal("task_changed", failure.Error.Code)
	s.Equal("Renamed", s.taskReloaded(store.ScheduledTask{ID: created.Id}).Title)
}

// A write under way is committed for the request that waits on it, not for any other backend
// waiting on a lock in the suite's database. Otherwise a request slower than the write's
// commit reads the task after it and saves over it: a 200 where the test expects a 409.
func (s *ScheduledTasksSuite) TestAWriteUnderWayIsNotCommittedForAnotherBackendsLockWait() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))

	ctx := context.Background()
	key := rand.Text()
	holding, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = holding.Rollback() }()
	var holder int
	s.Require().NoError(holding.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder))
	_, err = holding.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", key)
	s.Require().NoError(err)
	waiting, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = waiting.Rollback() }()
	stray := make(chan error, 1)
	go func() {
		_, err := waiting.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", key)
		stray <- err
	}()
	s.waitForBlockedBy(holder, "no other backend waits on a lock")

	var status int
	var failure ErrorResponse
	s.slowRead.task.Store(&created.Id)
	s.whileChanging(created.Id, "title = 'Renamed'", func() {
		status, failure = s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/pause", nil)
	})

	s.Equal(http.StatusConflict, status)
	s.Equal("task_changed", failure.Error.Code)
	s.Equal("Renamed", s.taskReloaded(store.ScheduledTask{ID: created.Id}).Title)
	s.Require().NoError(holding.Rollback())
	s.Require().NoError(<-stray)
}

func (s *ScheduledTasksSuite) TestAResumeOfATaskEditedMeanwhileIsRefusedAndKeepsTheEdit() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))

	var status int
	var failure ErrorResponse
	s.whileChanging(created.Id, "title = 'Renamed'", func() {
		status, failure = s.taskFailure(user, http.MethodPost, path+"/resume", nil)
	})

	s.Equal(http.StatusConflict, status)
	s.Equal("task_changed", failure.Error.Code)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskPaused, task.State)
	s.Equal("Renamed", task.Title)
}

func (s *ScheduledTasksSuite) TestResumesAtOnceStopAtTheActiveLimit() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(5)
	})
	user := s.data.createUser()
	var ids []string
	for range 4 {
		for range 5 {
			ids = append(ids, s.createTask(user, taskRequest(config)).Id)
		}
		for _, id := range ids[len(ids)-5:] {
			s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+id+"/pause", nil, nil))
		}
	}

	var wg sync.WaitGroup
	statuses := make(chan int, len(ids))
	for _, id := range ids {
		wg.Go(func() {
			status, _ := user.call(http.MethodPost, "/v1/agents/scheduled-tasks/"+id+"/resume", nil)
			statuses <- status
		})
	}
	wg.Wait()
	close(statuses)
	answered := map[int]int{}
	for status := range statuses {
		answered[status]++
	}
	s.Equal(map[int]int{http.StatusOK: 5, http.StatusConflict: 15}, answered)
	active := 0
	for _, task := range s.tasksOf(user) {
		if task.State == store.ScheduledTaskActive {
			active++
		}
	}
	s.Equal(5, active)
}

func (s *ScheduledTasksSuite) TestTheAgentIsToldATaskChangedUnderItsEdit() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	before := s.taskReloaded(store.ScheduledTask{ID: created.Id})

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"snooze","in":"PT30M"}`})
	s.whileChanging(created.Id, "state = 'paused'", func() { s.say(user, opened.Id, "half an hour later, please") })
	s.Contains(s.ranResult(watching), `"error":"task_changed"`)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskPaused, task.State)
	s.Require().NotNil(task.NextRunAt)
	s.True(before.NextRunAt.Equal(*task.NextRunAt), "the snooze did not move the task")
}

func (s *ScheduledTasksSuite) TestADueTaskIsNotCountedOnItsUsersDay() {
	// The user agreed to the task once, not to each time it runs: the turn it
	// fires in their own conversation is the customer's spend, and the turn
	// they type next is theirs again.
	s.capTheDay(2)
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Llm = pointerTo("counted/counted-model")
	})
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, nil)
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.delivered(s.tasksOf(user)[0])
	s.awaitAnswers(1)
	s.Equal("2", s.leftOfTheDay(user), "the scheduled turn spent none of the user's day")

	s.respondAs(user, opened.Id, "and what else")
	s.awaitAnswers(2)
	s.awaitLeftOfTheDay(user, "1")
	s.Equal("1", s.leftOfTheDay(user), "the user's own turn after it is counted on their day")
}

func (s *ScheduledTasksSuite) TestAUsersOwnTurnInTheirConversationIsCountedOnTheirDay() {
	// Unchanged by scheduling being on: what the user types is theirs.
	s.capTheDay(2)
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Llm = pointerTo("counted/counted-model")
	})
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)

	s.respondAs(user, opened.Id, "how much does a call cost")
	s.awaitAnswers(1)
	s.awaitLeftOfTheDay(user, "1")
	s.Equal("1", s.leftOfTheDay(user))
}

// capTheDay sets, through the app's own policy, the messages one of its users
// may ask for in a day.
func (s *ScheduledTasksSuite) capTheDay(messages int64) {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"quota": map[string]any{"messages_per_user_per_day": messages}}, nil))
}

// leftOfTheDay is what is left of the user's day, as a session they open is
// told.
func (s *ScheduledTasksSuite) leftOfTheDay(user *testClient) string {
	response := user.raw(http.MethodPost, "/v1/agents/sessions", textSession(nil))
	s.Require().Equal(http.StatusCreated, response.StatusCode)
	return response.Header.Get("X-Quota-Remaining")
}

// awaitLeftOfTheDay waits until the user's day shows left, as the limiter stops waiting for
// a debit after two seconds and a recorded answer does not mean its debit has landed.
func (s *ScheduledTasksSuite) awaitLeftOfTheDay(user *testClient, left string) {
	s.Require().Eventually(func() bool {
		return user.raw(http.MethodPost, "/v1/agents/sessions", textSession(nil)).Header.Get("X-Quota-Remaining") == left
	}, settleFor, 50*time.Millisecond, "the user's day never showed %s left", left)
}

// respondAs has the user type text into their conversation with their own
// token.
func (s *ScheduledTasksSuite) respondAs(user *testClient, id, text string) {
	status, failure := user.failure(http.MethodPost, "/v1/agents/sessions/"+id+"/responses",
		CreateResponseRequest{Text: text, RequestId: pointerTo(s.utils.uuid())})
	s.Require().Equal(http.StatusAccepted, status, failure)
}

// awaitAnswers waits until the app's answers by the counted model have all been
// recorded; the stub model's rows are the sessions' own. A day is
// debited just before an answer's request row is, so a row means its debit,
// if there was going to be one, has landed.
func (s *ScheduledTasksSuite) awaitAnswers(answers int) {
	s.Require().Eventually(func() bool {
		var rows []store.Request
		err := s.store.ShardDB().NewSelect().Model(&rows).Where("customer_id = ?", s.customerID()).Where("model = ?", "counted-model").Scan(s.T().Context())
		return err == nil && len(rows) >= answers
	}, settleFor, 50*time.Millisecond, "%d answers were never recorded", answers)
}

// createTask has the backend schedule a task for the user, as a customer's
// own system does.
func (s *ScheduledTasksSuite) createTask(user *testClient, body CreateScheduledTaskRequest) ScheduledTask {
	var created ScheduledTask
	s.Require().Equal(http.StatusCreated,
		s.serverClient.actingFor(user).do(http.MethodPost, "/v1/agents/scheduled-tasks", body, &created))
	return created
}

// taskFailure is the status and the error envelope a task call was answered with.
func (s *ScheduledTasksSuite) taskFailure(client *testClient, method, path string, body any) (int, ErrorResponse) {
	status, raw := client.call(method, path, body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(raw, &answered), string(raw))
	return status, answered
}

// taskRequest is a create body for a stretch reminder two hours out.
func taskRequest(config string) CreateScheduledTaskRequest {
	return CreateScheduledTaskRequest{
		ConfigId:     &config,
		Title:        "Stretch",
		Instructions: "Remind them to stretch.",
		Schedule: ScheduledTaskSchedule{
			In:       pointerTo("PT2H"),
			Timezone: pointerTo("Europe/Amsterdam"),
		},
	}
}

func (s *ScheduledTasksSuite) TestABackendSchedulesATaskForANamedUser() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()

	created := s.createTask(user, taskRequest(config))

	s.Equal(user.userID, created.UserId)
	s.Equal(config, created.ConfigId)
	s.Equal("api", created.CreatedBy)
	s.Equal(store.ScheduledTaskActive, created.State)
	s.Equal("Stretch", created.Title)
	s.Contains(created.Schedule.Description, "Once")
	s.Require().NotNil(created.NextRunAt)
	s.Contains(*created.NextRunAt, "+0", "the next run reads in the task's own zone")
	s.Len(created.Upcoming, 1)
	s.Equal(created.NextRunAt, &created.Upcoming[0])
	s.Nil(created.LastRunAt)

	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	s.Equal(created.Id, tasks[0].ID)
	s.Equal("server", tasks[0].CallerKind)
}

func (s *ScheduledTasksSuite) TestCreatingATaskWithoutANamedUserIsRefused() {
	config := s.agentWithScheduling(nil)

	status, answered := s.taskFailure(s.serverClient, http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(answered.Error.Message, "user_id claim")
}

func (s *ScheduledTasksSuite) TestADeviceCannotCreateOrRunATask() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()

	status, answered := s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config))
	s.Equal(http.StatusForbidden, status)
	s.Equal(codeServerSideOnly, answered.Error.Code)

	created := s.createTask(user, taskRequest(config))
	status, answered = s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/run", nil)
	s.Equal(http.StatusForbidden, status)
	s.Equal(codeServerSideOnly, answered.Error.Code)
}

func (s *ScheduledTasksSuite) TestACreateWithAUsedIdAnswersConflict() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Id = pointerTo("booking-4821-reminder")
	s.createTask(user, body)

	status, answered := s.taskFailure(s.serverClient.actingFor(user), http.MethodPost, "/v1/agents/scheduled-tasks", body)

	s.Equal(http.StatusConflict, status)
	s.Equal("conflict", answered.Error.Code)
	s.Len(s.tasksOf(user), 1)
}

func (s *ScheduledTasksSuite) TestBadSchedulesAreRefusedWithTheirCodes() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	backend := s.serverClient.actingFor(user)

	for name, change := range map[string]func(*CreateScheduledTaskRequest){
		"a time that has passed": func(body *CreateScheduledTaskRequest) {
			body.Schedule = ScheduledTaskSchedule{At: pointerTo("2020-01-01T09:00:00"), Timezone: pointerTo("Europe/Amsterdam")}
		},
		"a zone nobody knows": func(body *CreateScheduledTaskRequest) {
			body.Schedule.Timezone = pointerTo("Nowhere/Special")
		},
		"no zone anywhere": func(body *CreateScheduledTaskRequest) {
			body.Schedule.Timezone = nil
		},
		"a repeat outside the subset": func(body *CreateScheduledTaskRequest) {
			body.Schedule.Repeat = pointerTo("FREQ=HOURLY")
		},
	} {
		s.Run(name, func() {
			body := taskRequest(config)
			change(&body)
			_, answered := s.taskFailure(backend, http.MethodPost, "/v1/agents/scheduled-tasks", body)
			s.Contains([]string{"schedule_in_past", "invalid_timezone", "timezone_unknown", "invalid_repeat"},
				answered.Error.Code, answered.Error.Message)
		})
	}
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestARepeatItsDescriptionWouldMisstateIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo("2026-01-05T09:00:00"), Repeat: pointerTo("FREQ=DAILY;BYDAY=MO,WE"),
		Timezone: pointerTo("Europe/Amsterdam")}
	status, answered := s.taskFailure(s.serverClient.actingFor(user), http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeInvalidRepeat, answered.Error.Code)
	s.Contains(answered.Error.Message, `BYDAY is not supported with FREQ "DAILY"`)
	s.Empty(s.tasksOf(user))

	body.Schedule.Repeat = pointerTo("FREQ=WEEKLY;BYDAY=MO,WE")
	created := s.createTask(user, body)
	s.Equal("Weekly on Mon, Wed at 09:00 (Europe/Amsterdam)", created.Schedule.Description)

	status, answered = s.taskFailure(user, http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo("2026-01-05T09:00:00"),
			Repeat: pointerTo("FREQ=YEARLY;BYDAY=1MO")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeInvalidRepeat, answered.Error.Code)
	s.Equal("FREQ=WEEKLY;BYDAY=MO,WE", s.tasksOf(user)[0].RRule, "a refused change leaves the task as it was")
}

func (s *ScheduledTasksSuite) TestATaskStoredWithARepeatNowRefusedStillReadsBack() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo("2026-01-05T09:00:00"), Repeat: pointerTo("FREQ=WEEKLY;BYDAY=MO,WE"),
		Timezone: pointerTo("Europe/Amsterdam")}
	created := s.createTask(user, body)
	task, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	task.RRule = "FREQ=DAILY;BYDAY=MO,WE"
	s.Require().NoError(s.store.ScheduledTasks.Update(context.Background(), &task))

	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.Equal("Daily at 09:00 (Europe/Amsterdam)", read.Schedule.Description, "read as the base read it")
}

// The INTERVAL cap holds a repeat being written. A task stored before it keeps its interval:
// it reads back with its next occurrence, and only a schedule written anew is held to the cap.
func (s *ScheduledTasksSuite) TestATaskStoredWithAnIntervalPastTheCapReadsBackAndANewOneIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo("2027-01-05T09:00:00"), Repeat: pointerTo("FREQ=DAILY;INTERVAL=5000"),
		Timezone: pointerTo("Europe/Amsterdam")}
	status, answered := s.taskFailure(s.serverClient.actingFor(user), http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeInvalidRepeat, answered.Error.Code)
	s.Empty(s.tasksOf(user))

	body.Schedule.Repeat = pointerTo("FREQ=DAILY;INTERVAL=1000")
	created := s.createTask(user, body)
	task, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	task.RRule = "FREQ=DAILY;INTERVAL=5000"
	// 5000 days after 5 Jan 2027, 09:00 summer time in Amsterdam.
	next := time.Date(2040, 9, 13, 7, 0, 0, 0, time.UTC)
	task.NextRunAt = &next
	s.Require().NoError(s.store.ScheduledTasks.Update(context.Background(), &task))

	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.Equal("Every 5000 days at 09:00 (Europe/Amsterdam)", read.Schedule.Description)
	s.Require().NotEmpty(read.Upcoming, "a stored INTERVAL past the cap still expands")
	s.Equal("2040-09-13T09:00:00+02:00", read.Upcoming[0])

	status, answered = s.taskFailure(user, http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo("2027-01-05T09:00:00"),
			Repeat: pointerTo("FREQ=DAILY;INTERVAL=6000")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeInvalidRepeat, answered.Error.Code)
	s.Equal("FREQ=DAILY;INTERVAL=5000", s.tasksOf(user)[0].RRule, "a refused change leaves the task as it was")

	// The stored repeat sent back with a new time is not a repeat being written. The backend
	// moves it, as a device may not bring a run sooner than the one pending.
	moved := s.editSchedule(s.serverClient.actingFor(user), created.Id, ScheduledTaskSchedule{At: pointerTo("2027-01-06T10:00:00"),
		Repeat: pointerTo("FREQ=DAILY;INTERVAL=5000")})
	s.Equal("FREQ=DAILY;INTERVAL=5000", moved.RRule)
	s.Require().NotNil(moved.NextRunAt)
	s.Equal(time.Date(2027, 1, 6, 9, 0, 0, 0, time.UTC), moved.NextRunAt.UTC(), "10:00 in Amsterdam, winter time")
}

func (s *ScheduledTasksSuite) TestTooManyTasksAnswersConflict() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	user := s.data.createUser()
	s.createTask(user, taskRequest(config))

	status, answered := s.taskFailure(s.serverClient.actingFor(user), http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config))

	s.Equal(http.StatusConflict, status)
	s.Equal(codeTooManyTasks, answered.Error.Code)
}

func (s *ScheduledTasksSuite) TestTheOwnerReachesATaskItsBackendMadeAndAnotherUserDoesNot() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))

	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.Equal("Remind them to stretch.", read.Instructions, "the owner reads what will be said in their name")

	var page ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(created.Id, page.Items[0].Id)

	other := s.data.createUser()
	status, answered := s.taskFailure(other, http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal("not_found", answered.Error.Code)

	var theirs ScheduledTaskPage
	s.Require().Equal(http.StatusOK, other.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &theirs))
	s.Empty(theirs.Items)
}

func (s *ScheduledTasksSuite) TestADeviceMayChangeTitleScheduleAndNextButNotInstructions() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Title: pointerTo("Stretch break")}, &updated))
	s.Equal("Stretch break", updated.Title)

	status, answered := s.taskFailure(user, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Instructions: pointerTo("Say something else entirely.")})
	s.Equal(http.StatusForbidden, status)
	s.Equal(codeServerSideOnly, answered.Error.Code)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Instructions: pointerTo("Remind them to stretch and ask how the back is.")}, &updated))
	s.Equal("Remind them to stretch and ask how the back is.", updated.Instructions)

	before := time.Now()
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT3H")}}, &updated))
	s.Require().NotNil(updated.NextRunAt)
	next, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(before.Add(3*time.Hour), next, 2*time.Minute)
}

func (s *ScheduledTasksSuite) TestANextSoonerThanAQuarterHourIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id

	status, answered := s.taskFailure(user, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT1M")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path, nil, &read))
	s.Equal(created.NextRunAt, read.NextRunAt)

	// The floor is the backend's: a device's next is held to the pending run, not to 15 minutes.
	var updated ScheduledTask
	backend := s.serverClient.actingFor(user)
	status, answered = s.taskFailure(backend, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT1M")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	s.Require().Equal(http.StatusOK, backend.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT15M")}}, &updated))
	s.NotEqual(created.NextRunAt, updated.NextRunAt)
}

func (s *ScheduledTasksSuite) TestANextOrScheduleMovedUnderAQuarterHourIsRefusedOnlyWhenEarlierThanTheCurrentRun() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.In = pointerTo("PT3M")
	created := s.createTask(user, body)
	path := "/v1/agents/scheduled-tasks/" + created.Id
	refuse := func(update UpdateScheduledTaskRequest) {
		status, answered := s.taskFailure(user, http.MethodPatch, path, update)
		s.Equal(http.StatusBadRequest, status)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
		var read ScheduledTask
		s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path, nil, &read))
		s.Equal(created.NextRunAt, read.NextRunAt)
	}

	refuse(UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT1M")}})
	refuse(UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT2M")}})

	// Later than the run due in three minutes, though under fifteen from now.
	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT10M")}}, &updated))
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT12M")}}, &updated))
	s.Require().NotNil(updated.NextRunAt)
	next, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(12*time.Minute), next, 2*time.Minute)
}

func (s *ScheduledTasksSuite) TestANextMovedWithTheScheduleIsCheckedAgainstTheRunBeforeTheUpdate() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.In = pointerTo("PT5M")
	created := s.createTask(user, body)

	// Ten minutes is later than the run due in five, though earlier than the
	// twenty the same update gives the schedule.
	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT20M")},
			Next: &ScheduledTaskNext{In: pointerTo("PT10M")}}, &updated))
	s.Require().NotNil(updated.NextRunAt)
	next, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(10*time.Minute), next, 2*time.Minute)
}

// A device that re-arms a task a quarter hour out after every run buys a turn no daily limit counts.
func (s *ScheduledTasksSuite) TestADeviceMovesANextOnlyToOrPastThePendingRun() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	refuse := func(next ScheduledTaskNext) {
		status, answered := s.taskFailure(user, http.MethodPatch, path, UpdateScheduledTaskRequest{Next: &next})
		s.Equal(http.StatusBadRequest, status)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
		s.Contains(answered.Error.Message, "next occurrence")
		s.Equal(created.NextRunAt, s.readTask(user, path).NextRunAt)
	}

	refuse(ScheduledTaskNext{In: pointerTo("PT30M")})
	refuse(ScheduledTaskNext{In: pointerTo("PT20M")})
	pending, err := time.Parse(time.RFC3339, *created.NextRunAt)
	s.Require().NoError(err)
	refuse(ScheduledTaskNext{At: pointerTo(pending.Add(-time.Minute).Format(time.RFC3339))})

	// Exactly the pending run is a move to it, not before it.
	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{At: pointerTo(pending.Format(time.RFC3339))}}, &updated))
	s.Equal(created.NextRunAt, updated.NextRunAt)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT3H")}}, &updated))
	moved, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(3*time.Hour), moved, 2*time.Minute)
	s.Equal(*updated.NextRunAt, *s.readTask(user, path).NextRunAt, "the later run is the stored one")

	// The pending run is now three hours out: what was later a moment ago is earlier.
	refuseSooner := func(in string) {
		status, answered := s.taskFailure(user, http.MethodPatch, path,
			UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: &in}})
		s.Equal(http.StatusBadRequest, status)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	}
	refuseSooner("PT2H")
}

func (s *ScheduledTasksSuite) TestADeviceCannotMoveANextWhenNoRunIsPending() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	for name, arrange := range map[string]func(id string){
		"a paused task whose run has passed": func(id string) { s.pausedAt(id, time.Now().Add(-time.Hour)) },
		"a failed task with no run left":     func(id string) { s.ranOut(id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 5) },
	} {
		created := s.createTask(user, taskRequest(config))
		arrange(created.Id)
		path := "/v1/agents/scheduled-tasks/" + created.Id
		before := s.taskReloaded(store.ScheduledTask{ID: created.Id})

		status, answered := s.taskFailure(user, http.MethodPatch, path,
			UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT3H")}})
		s.Equal(http.StatusBadRequest, status, name)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code, name)
		s.Equal(before.NextRunAt, s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt, name)

		// The backend's move is the one it was before this rule.
		var updated ScheduledTask
		s.Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, path,
			UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT3H")}}, &updated), name)
		s.NotNil(updated.NextRunAt, name)
	}
}

func (s *ScheduledTasksSuite) TestABackendMovesANextSoonerThanThePendingRunDownToTheFloor() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	backend := s.serverClient.actingFor(user)

	status, answered := s.taskFailure(backend, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT14M")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	s.NotContains(answered.Error.Message, "next occurrence")

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, backend.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Next: &ScheduledTaskNext{In: pointerTo("PT30M")}}, &updated))
	moved, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(30*time.Minute), moved, 2*time.Minute)
}

// A schedule written to a task with a run ahead is a move of that run too: a repeat sent
// again with an "in" re-arms it as a next does.
func (s *ScheduledTasksSuite) TestADeviceCannotBringARunSoonerWithASchedule() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	pause := func() {
		s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, &ScheduledTask{}))
	}

	for name, arrange := range map[string]func(){"an active task": func() {}, "a paused one": pause} {
		arrange()
		for _, schedule := range []ScheduledTaskSchedule{
			{In: pointerTo("PT30M")},
			{In: pointerTo("PT30M"), Repeat: pointerTo("FREQ=DAILY")},
		} {
			status, answered := s.taskFailure(user, http.MethodPatch, path, UpdateScheduledTaskRequest{Schedule: &schedule})
			s.Equal(http.StatusBadRequest, status, name)
			s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code, name)
			s.Contains(answered.Error.Message, "next occurrence", name)
			s.Equal(created.NextRunAt, s.readTask(user, path).NextRunAt, name)
		}
	}

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT3H")}}, &updated))
	moved, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(3*time.Hour), moved, 2*time.Minute)

	// The backend's schedule is held to the floor alone.
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT30M")}}, &updated))
	moved, err = time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(30*time.Minute), moved, 2*time.Minute)
}

// A device's save fences the worker's finish of a run in flight, so a schedule it writes then
// stands: it may not start before the run the stored schedule owes after the one running.
func (s *ScheduledTasksSuite) TestADeviceCannotReArmARunInFlightWithASchedule() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	request := dailyTaskRequest(config)
	created := s.createTask(user, request)
	path := "/v1/agents/scheduled-tasks/" + created.Id
	run := s.inFlight(created.Id)
	before := s.taskReloaded(store.ScheduledTask{ID: created.Id})

	for _, schedule := range []ScheduledTaskSchedule{
		{In: pointerTo("PT15M"), Repeat: pointerTo("FREQ=DAILY")},
		{In: pointerTo("PT15M")},
		{In: pointerTo("PT20H"), Repeat: pointerTo("FREQ=DAILY")},
	} {
		status, answered := s.taskFailure(user, http.MethodPatch, path, UpdateScheduledTaskRequest{Schedule: &schedule})
		s.Equal(http.StatusBadRequest, status, *schedule.In)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code, *schedule.In)
		s.Equal(before.NextRunAt, s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt, *schedule.In)
	}

	// The worker's finish is not fenced by a refused write: the task runs on its own schedule.
	tomorrow := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	applied, err := s.store.ScheduledTasks.Finish(context.Background(), s.customerID(), run.ID, "test-worker",
		store.ScheduledTaskOutcome{RunState: store.ScheduledTaskRunDelivered, NextRunAt: &tomorrow, State: store.ScheduledTaskActive})
	s.Require().NoError(err)
	s.True(applied)
	s.Equal(tomorrow, s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt.UTC())
}

func (s *ScheduledTasksSuite) TestADeviceMovesARunInFlightPastTheOneOwedAfterIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, dailyTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.inFlight(created.Id)

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT30H"), Repeat: pointerTo("FREQ=DAILY")}}, &updated))
	moved, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(30*time.Hour), moved, 2*time.Minute)
}

// A one-shot in flight has no run after it: a device's schedule would re-arm it.
func (s *ScheduledTasksSuite) TestADeviceCannotReArmAOneShotInFlightWithASchedule() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.inFlight(created.Id)
	before := s.taskReloaded(store.ScheduledTask{ID: created.Id})

	status, answered := s.taskFailure(user, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT15M")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	s.Contains(answered.Error.Message, "next occurrence")
	s.Equal(before.NextRunAt, s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt)
}

// A stored schedule that no longer reads is refused, not passed over for the floor.
func (s *ScheduledTasksSuite) TestADeviceScheduleOverARunInFlightIsRefusedWhenTheStoredOneDoesNotRead() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, dailyTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.inFlight(created.Id)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).Set("timezone = ?", "Nowhere/Gone").
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).Exec(context.Background())
	s.Require().NoError(err)

	status, answered := s.taskFailure(user, http.MethodPatch, path, UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{
		In: pointerTo("PT15M"), Repeat: pointerTo("FREQ=DAILY"), Timezone: pointerTo("UTC")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeInvalidTimezone, answered.Error.Code)
}

// The backend's write over a run in flight keeps the floor alone, as before the device rule.
func (s *ScheduledTasksSuite) TestABackendReschedulesARunInFlightDownToTheFloor() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, dailyTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.inFlight(created.Id)

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT15M"), Repeat: pointerTo("FREQ=DAILY")}}, &updated))
	moved, err := time.Parse(time.RFC3339, *updated.NextRunAt)
	s.Require().NoError(err)
	s.WithinDuration(time.Now().Add(15*time.Minute), moved, 2*time.Minute)
}

// A pause leaves the run in flight due; the paused task is still owed the run after it.
func (s *ScheduledTasksSuite) TestADeviceCannotBringARunInFlightSoonerByPausingAndResuming() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, dailyTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.inFlight(created.Id)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, &ScheduledTask{}))
	status, answered := s.taskFailure(user, http.MethodPatch, path, UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{
		In: pointerTo("PT15M"), Repeat: pointerTo("FREQ=DAILY")}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, &resumed))
	moved, err := time.Parse(time.RFC3339, *resumed.NextRunAt)
	s.Require().NoError(err)
	s.Greater(time.Until(moved), 12*time.Hour, "the resumed task's first run is its next daily one")
}

// inFlight leaves a task as a worker holds it while its run goes: due a moment ago, its lease
// live and its run running. The lease keeps the suite's own worker off it.
func (s *ScheduledTasksSuite) inFlight(id string) store.ScheduledTaskRun {
	due := time.Now().UTC().Add(-2 * time.Second).Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("next_run_at = ?", due).Set("start_local = ?", due).
		Set("lease_until = ?", time.Now().UTC().Add(time.Minute)).Set("leased_by = ?", "test-worker").
		Set("updated_at = now()").
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
	started := time.Now().UTC()
	run := store.ScheduledTaskRun{
		TaskID: id, CustomerID: s.customerID(), ScheduledFor: due,
		Trigger: store.ScheduledTaskTriggerSchedule, Prompt: "x",
		State: store.ScheduledTaskRunRunning, Attempts: 1, StartedAt: &started,
	}
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &run))
	return run
}

// A pause over a task's last run in flight settles that run, so the paused task has no run left
// to move: a device's new schedule, then a resume, would re-arm it 15 minutes on after every run.
func (s *ScheduledTasksSuite) TestADeviceCannotReArmALastRunInFlightByPausingAndResuming() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	lastOfARepeat := dailyTaskRequest(config)
	lastOfARepeat.Schedule.Repeat = pointerTo("FREQ=DAILY;COUNT=1")
	for name, request := range map[string]CreateScheduledTaskRequest{
		"a one-shot":                      taskRequest(config),
		"a repeat on its last occurrence": lastOfARepeat,
	} {
		created := s.createTask(user, request)
		path := "/v1/agents/scheduled-tasks/" + created.Id
		s.inFlight(created.Id)
		s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, &ScheduledTask{}), name)
		before := s.taskReloaded(store.ScheduledTask{ID: created.Id})

		for _, in := range []string{"PT15M", "PT2H"} {
			status, answered := s.taskFailure(user, http.MethodPatch, path,
				UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo(in)}})
			s.Equal(http.StatusBadRequest, status, name+" "+in)
			s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code, name+" "+in)
			s.Equal(before.NextRunAt, s.taskReloaded(store.ScheduledTask{ID: created.Id}).NextRunAt, name+" "+in)
		}
	}
}

// dailyTaskRequest is taskRequest repeated daily, in UTC.
func dailyTaskRequest(config string) CreateScheduledTaskRequest {
	request := taskRequest(config)
	request.Schedule = ScheduledTaskSchedule{In: pointerTo("PT2H"), Repeat: pointerTo("FREQ=DAILY"), Timezone: pointerTo("UTC")}
	return request
}

// With no run pending a device's new schedule is how a stopped task is brought back, so it is held
// to the floor only.
func (s *ScheduledTasksSuite) TestADeviceGivesATaskWithNoRunPendingANewScheduleOverTheFloor() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	for name, arrange := range map[string]func(id string){
		"a paused task whose run has passed": func(id string) { s.pausedAt(id, time.Now().Add(-time.Hour)) },
		"a failed task with no run left":     func(id string) { s.ranOut(id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 5) },
		// A run that finished before the paused time is not that time's run: the task slept
		// through it.
		"a paused task with an earlier run whose time has passed": func(id string) {
			finished := s.pausedAt(id, time.Now().Add(-time.Hour)).Add(-time.Hour)
			s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
				TaskID: id, CustomerID: s.customerID(), ScheduledFor: finished,
				Trigger: store.ScheduledTaskTriggerManual, Prompt: "x",
				State: store.ScheduledTaskRunDelivered, Attempts: 1, StartedAt: &finished, FinishedAt: &finished,
			}))
		},
	} {
		created := s.createTask(user, taskRequest(config))
		arrange(created.Id)
		path := "/v1/agents/scheduled-tasks/" + created.Id

		status, answered := s.taskFailure(user, http.MethodPatch, path,
			UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT5M")}})
		s.Equal(http.StatusBadRequest, status, name)
		s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code, name)

		var updated ScheduledTask
		s.Equal(http.StatusOK, user.do(http.MethodPatch, path,
			UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT20M")}}, &updated), name)
	}
}

func (s *ScheduledTasksSuite) readTask(user *testClient, path string) ScheduledTask {
	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path, nil, &read))
	return read
}

func (s *ScheduledTasksSuite) TestARepeatWrittenFromAPastDateStartsAtItsNextOccurrence() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	amsterdam, err := time.LoadLocation("Europe/Amsterdam")
	s.Require().NoError(err)
	nextOf := func(task ScheduledTask, clock string) {
		s.Require().NotNil(task.NextRunAt)
		next, err := time.Parse(time.RFC3339, *task.NextRunAt)
		s.Require().NoError(err)
		s.True(next.After(time.Now()), "the next run %s is not in the past", next)
		s.True(next.Before(time.Now().Add(25*time.Hour)), "a daily task is due within a day")
		s.Equal(clock, next.In(amsterdam).Format("15:04"))
	}
	// The hours are a little ahead of now, the second an hour after the first, so the edit
	// moves the next run later rather than to within scheduling.MinMove of now, which is
	// refused. Fixed hours were refused for the minutes before the second one every day.
	first := time.Now().In(amsterdam).Add(2 * time.Hour).Hour()
	second := (first + 1) % 24
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo(fmt.Sprintf("2026-01-01T%02d:00:00", first)),
		Repeat: pointerTo("FREQ=DAILY"), Timezone: pointerTo("Europe/Amsterdam")}
	created := s.createTask(user, body)
	nextOf(created, fmt.Sprintf("%02d:00", first))

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo(fmt.Sprintf("2026-02-01T%02d:00:00", second)),
			Repeat: pointerTo("FREQ=DAILY")}}, &updated))
	nextOf(updated, fmt.Sprintf("%02d:00", second))
}

// threeDaysAgo is three days back, in UTC, at the minute an hour from now
// reads: a daily COUNT=3 from it has let all three occurrences pass. It returns
// that start and the next three times that minute comes, the occurrences a
// create from it is to run. The first is an hour away, so the agent's floor on
// a first run never refuses it, whatever time the test runs at.
func threeDaysAgo() (string, []time.Time) {
	next := time.Now().UTC().Add(time.Hour).Truncate(time.Minute)
	return next.AddDate(0, 0, -3).Format("2006-01-02T15:04"),
		[]time.Time{next, next.AddDate(0, 0, 1), next.AddDate(0, 0, 2)}
}

func (s *ScheduledTasksSuite) TestARepeatCreatedWithItsStartPassedRunsItsWholeCountFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	start, want := threeDaysAgo()
	body := taskRequest(config)
	body.Schedule = ScheduledTaskSchedule{At: pointerTo(start), Repeat: pointerTo("FREQ=DAILY;COUNT=3"),
		Timezone: pointerTo("UTC")}
	created := s.createTask(user, body)

	s.Equal(want[0].Format("2006-01-02T15:04:05"), value(created.Schedule.At), "the start moved to the next occurrence")
	s.Equal("FREQ=DAILY;COUNT=3", value(created.Schedule.Repeat))
	upcoming := make([]time.Time, 0, len(created.Upcoming))
	for _, at := range created.Upcoming {
		parsed, err := time.Parse(time.RFC3339, at)
		s.Require().NoError(err)
		upcoming = append(upcoming, parsed.UTC())
	}
	s.Equal(want, upcoming, "three times is three deliveries from now")
}

// yesterdayAtAnHourAhead is the hour one to two hours ahead, UTC, a day back:
// a daily COUNT=3 from it has let one occurrence pass, so counted from the
// start it has two left. It returns that start and the three occurrences a
// reschedule to it is to run, the first at least an hour ahead, so moving to
// it is never refused as too soon.
func yesterdayAtAnHourAhead() (string, []time.Time) {
	hour := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	return hour.AddDate(0, 0, -1).Format("2006-01-02T15:04"),
		[]time.Time{hour, hour.AddDate(0, 0, 1), hour.AddDate(0, 0, 2)}
}

// upcomingOf is the next ten occurrences of a stored task, as instants.
func (s *ScheduledTasksSuite) upcomingOf(task store.ScheduledTask) []time.Time {
	schedule, err := scheduling.FromStored(task)
	s.Require().NoError(err)
	upcoming := []time.Time{}
	for _, at := range schedule.Upcoming(time.Now(), 10) {
		upcoming = append(upcoming, at.UTC())
	}
	return upcoming
}

func (s *ScheduledTasksSuite) TestARescheduleToAStartPassedRunsItsWholeCountFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	start, want := yesterdayAtAnHourAhead()

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo(start),
			Repeat: pointerTo("FREQ=DAILY;COUNT=3"), Timezone: pointerTo("UTC")}}, &updated))

	s.Equal("FREQ=DAILY;COUNT=3", value(updated.Schedule.Repeat))
	s.Equal(want[0].Format("2006-01-02T15:04:05"), value(updated.Schedule.At), "the start moved to the next occurrence")
	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(want[0], stored.NextRunAt.UTC())
	s.Equal(want, s.upcomingOf(stored), "three times is three deliveries from now")
}

func (s *ScheduledTasksSuite) TestARescheduleOfAPausedTaskToAStartPassedRunsItsWholeCountFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, &ScheduledTask{}))
	start, want := yesterdayAtAnHourAhead()

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo(start),
			Repeat: pointerTo("FREQ=DAILY;COUNT=3"), Timezone: pointerTo("UTC")}}, &updated))

	s.Equal(store.ScheduledTaskPaused, updated.State)
	s.Equal(want, s.upcomingOf(s.taskReloaded(store.ScheduledTask{ID: created.Id})))
}

func (s *ScheduledTasksSuite) TestARescheduleOfACompletedTaskSchedulesNoRun() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", store.ScheduledTaskCompleted).Set("next_run_at = NULL").
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	start, _ := yesterdayAtAnHourAhead()

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo(start),
			Repeat: pointerTo("FREQ=DAILY;COUNT=3"), Timezone: pointerTo("UTC")}}, &updated))

	s.Equal(store.ScheduledTaskCompleted, updated.State)
	s.Nil(updated.NextRunAt, "a completed task is armed by a resume, not by an edit")
	s.Equal(start+":00", value(updated.Schedule.At), "the schedule is stored as written")
}

func (s *ScheduledTasksSuite) TestTheAgentReschedulesATaskToAStartPassedForItsWholeCount() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	start, want := yesterdayAtAnHourAhead()
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + start +
			`","repeat":"FREQ=DAILY;COUNT=3","timezone":"UTC"}`})
	s.sayAndApprove(user, opened.Id, watching, "make it daily at that time, three times", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal("FREQ=DAILY;COUNT=3", stored.RRule)
	s.Equal(want[0], stored.StartLocal.UTC(), "the start moved to the next occurrence")
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(want[0], stored.NextRunAt.UTC())
	s.Equal(want, s.upcomingOf(stored), "three times is three deliveries from now")
}

func (s *ScheduledTasksSuite) TestTheAgentRewordingATaskKeepsCountingFromItsStoredStart() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	start, want := yesterdayAtAnHourAhead()
	stored, err := time.Parse("2006-01-02T15:04", start)
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("rrule = ?", "FREQ=DAILY;COUNT=3").Set("timezone = ?", "UTC").
		Set("start_local = ?", stored).Set("next_run_at = ?", want[0]).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","title":"Walk"}`})
	s.sayAndApprove(user, opened.Id, watching, "call it Walk", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	reloaded := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal("Walk", reloaded.Title)
	s.Equal(stored, reloaded.StartLocal.UTC(), "a reword is not a move: the count stays with the stored start")
	s.Equal(want[:2], s.upcomingOf(reloaded), "one of the three has already passed")
}

// countingTaskWithOnePassed stores a daily COUNT=3 task whose first run has
// passed, and returns it with its start and the two runs it has left.
func (s *ScheduledTasksSuite) countingTaskWithOnePassed(user *testClient, config string) (ScheduledTask, string, []time.Time) {
	return s.countingTaskStartedDaysAgo(user, config, 1, 3)
}

// countingTaskStartedDaysAgo stores a daily COUNT task whose start is days
// days before the hour its next run falls on, and returns it with its start
// and the runs it has left. Two days back, the stored date is never today's,
// whatever time of day the test runs.
func (s *ScheduledTasksSuite) countingTaskStartedDaysAgo(user *testClient, config string, days, count int) (ScheduledTask, string, []time.Time) {
	created := s.createTask(user, taskRequest(config))
	hour := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	start := hour.AddDate(0, 0, -days)
	left := []time.Time{}
	for run := 0; run < count-days; run++ {
		left = append(left, hour.AddDate(0, 0, run))
	}
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("rrule = ?", fmt.Sprintf("FREQ=DAILY;COUNT=%d", count)).Set("timezone = ?", "UTC").
		Set("start_local = ?", start).Set("next_run_at = ?", hour).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	return created, start.Format("2006-01-02T15:04"), left
}

func (s *ScheduledTasksSuite) TestAnEditThatSendsTheStartBackKeepsCountingFromIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskWithOnePassed(user, config)

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{At: pointerTo(start),
			Repeat: pointerTo("FREQ=DAILY;COUNT=3"), Until: pointerTo(left[0].AddDate(0, 1, 0).Format("2006-01-02")),
			Timezone: pointerTo("UTC")}}, &updated))

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(left[0], stored.NextRunAt.UTC())
	s.Equal(start, stored.StartLocal.UTC().Format("2006-01-02T15:04"), "the start stays")
	s.Equal(left, s.upcomingOf(stored), "one of the three has already passed")
}

// editSchedule PATCHes a schedule onto the task and reloads it.
func (s *ScheduledTasksSuite) editSchedule(user *testClient, id string, schedule ScheduledTaskSchedule) store.ScheduledTask {
	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+id,
		UpdateScheduledTaskRequest{Schedule: &schedule}, &updated))
	return s.taskReloaded(store.ScheduledTask{ID: id})
}

func (s *ScheduledTasksSuite) TestAnEditToAnotherTimeOnTheStoredDateCountsFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskWithOnePassed(user, config)
	stored, err := time.Parse("2006-01-02T15:04", start)
	s.Require().NoError(err)
	later := stored.Add(30 * time.Minute)

	reloaded := s.editSchedule(user, created.Id, ScheduledTaskSchedule{At: pointerTo(later.Format("2006-01-02T15:04")),
		Repeat: pointerTo("FREQ=DAILY;COUNT=3"), Timezone: pointerTo("UTC")})

	want := []time.Time{left[0].Add(30 * time.Minute), left[1].Add(30 * time.Minute), left[1].AddDate(0, 0, 1).Add(30 * time.Minute)}
	s.Equal(want, s.upcomingOf(reloaded), "a new time of day on the stored date is a new start: three from now")
}

func (s *ScheduledTasksSuite) TestAnEditResendingTheStoredTimeOfDayKeepsCountingFromTheStoredStart() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskStartedDaysAgo(user, config, 2, 4)

	reloaded := s.editSchedule(user, created.Id, ScheduledTaskSchedule{At: pointerTo(start[len("2006-01-02T"):]),
		Repeat: pointerTo("FREQ=DAILY;COUNT=4"), Until: pointerTo(left[0].AddDate(0, 1, 0).Format("2006-01-02")), Timezone: pointerTo("UTC")})

	s.Equal(start, reloaded.StartLocal.UTC().Format("2006-01-02T15:04"), "the same time of day is not a new time")
	s.Equal(left, s.upcomingOf(reloaded), "two of the four have already passed")
}

func (s *ScheduledTasksSuite) TestAnEditToAnotherTimeOfDayCountsFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskStartedDaysAgo(user, config, 2, 4)
	later := left[0].Add(30 * time.Minute)

	reloaded := s.editSchedule(user, created.Id, ScheduledTaskSchedule{At: pointerTo(later.Format("15:04")),
		Repeat: pointerTo("FREQ=DAILY;COUNT=4"), Timezone: pointerTo("UTC")})

	s.NotEqual(start, reloaded.StartLocal.UTC().Format("2006-01-02T15:04"))
	s.Equal([]time.Time{later, later.AddDate(0, 0, 1), later.AddDate(0, 0, 2), later.AddDate(0, 0, 3)}, s.upcomingOf(reloaded),
		"a different time of day is a new start: four from now")
}

func (s *ScheduledTasksSuite) TestTheAgentResendingTheStoredTimeOfDayKeepsCountingFromTheStoredStart() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskStartedDaysAgo(user, config, 2, 4)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + start[len("2006-01-02T"):] +
			`","until":"` + left[0].AddDate(0, 1, 0).Format("2006-01-02") + `"}`})
	s.sayAndApprove(user, opened.Id, watching, "stop it after a month", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(start, stored.StartLocal.UTC().Format("2006-01-02T15:04"), "the same time of day is not a new time")
	s.Equal(left, s.upcomingOf(stored), "one of the three has already passed")
}

// storedPastTheIntervalCap stores the task as a daily repeat every 5000 days, as a task written
// before the INTERVAL cap could be, due three days after the hour that is one to two hours
// ahead, and returns when it is due.
func (s *ScheduledTasksSuite) storedPastTheIntervalCap(created ScheduledTask) time.Time {
	due := time.Now().UTC().Add(2*time.Hour).Truncate(time.Hour).AddDate(0, 0, 3)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("rrule = ?", "FREQ=DAILY;INTERVAL=5000").Set("timezone = ?", "UTC").
		Set("start_local = ?", due).Set("next_run_at = ?", due).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	return due
}

// A new time leaves the repeat as it is, so the agent moves a task stored past the INTERVAL
// cap without the cap refusing the repeat it never touched.
func (s *ScheduledTasksSuite) TestTheAgentMovesATaskStoredWithAnIntervalPastTheCap() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	later := s.storedPastTheIntervalCap(created).AddDate(0, 0, 1).Add(time.Hour)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + later.Format("2006-01-02T15:04") + `"}`})
	s.sayAndApprove(user, opened.Id, watching, "a day and an hour later", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal("FREQ=DAILY;INTERVAL=5000", stored.RRule, "the repeat stays as it was")
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(later, stored.NextRunAt.UTC())
	s.Equal([]time.Time{later, later.AddDate(0, 0, 5000)}, s.upcomingOf(stored)[:2])
}

// A repeat the agent sends is one being written, held to the cap whatever the task had.
func (s *ScheduledTasksSuite) TestTheAgentGivingANewRepeatPastTheIntervalCapIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	due := s.storedPastTheIntervalCap(created)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","repeat":"FREQ=WEEKLY;INTERVAL=5000"}`})
	s.say(user, opened.Id, "every 5000 weeks instead")
	s.Contains(s.ranResult(watching), `"error":"invalid_repeat"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal("FREQ=DAILY;INTERVAL=5000", stored.RRule, "a refused change leaves the task as it was")
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(due, stored.NextRunAt.UTC())
}

func (s *ScheduledTasksSuite) TestTheAgentMovingToAnotherTimeOfDayCountsFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, _, left := s.countingTaskStartedDaysAgo(user, config, 2, 4)
	later := left[0].Add(30 * time.Minute)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + later.Format("15:04") + `"}`})
	s.sayAndApprove(user, opened.Id, watching, "half an hour later", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal([]time.Time{later, later.AddDate(0, 0, 1), later.AddDate(0, 0, 2), later.AddDate(0, 0, 3)}, s.upcomingOf(stored),
		"a different time of day is a new start: four from now")
}

// oneShotDueInDays stores a one-shot due days days after the hour that is one
// to two hours ahead, and returns that hour: the next occurrence of its time of
// day, which a time-only at names.
func (s *ScheduledTasksSuite) oneShotDueInDays(user *testClient, config string, days int) (ScheduledTask, time.Time) {
	created := s.createTask(user, taskRequest(config))
	hour := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Hour)
	due := hour.AddDate(0, 0, days)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("timezone = ?", "UTC").Set("start_local = ?", due).Set("next_run_at = ?", due).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	return created, hour
}

func (s *ScheduledTasksSuite) TestATimeOfDayOnAOneShotMovesItToTheNextOccurrence() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, hour := s.oneShotDueInDays(user, config, 3)

	reloaded := s.editSchedule(s.serverClient.actingFor(user), created.Id,
		ScheduledTaskSchedule{At: pointerTo(hour.Format("15:04")), Timezone: pointerTo("UTC")})

	s.Require().NotNil(reloaded.NextRunAt)
	s.Equal(hour, reloaded.NextRunAt.UTC(), "a one-shot has no stored time of day to keep: 09:00 is the next 09:00")
}

func (s *ScheduledTasksSuite) TestTheAgentGivingATimeOfDayToAOneShotMovesItToTheNextOccurrence() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, hour := s.oneShotDueInDays(user, config, 3)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + hour.Format("15:04") + `"}`})
	s.say(user, opened.Id, "make it that time today")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Require().NotNil(stored.NextRunAt)
	s.Equal(hour, stored.NextRunAt.UTC(), "a one-shot has no stored time of day to keep")
}

func (s *ScheduledTasksSuite) TestTheAgentSendingTheStoredStartBackKeepsCountingFromIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created, start, left := s.countingTaskWithOnePassed(user, config)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","at":"` + start +
			`","until":"` + left[0].AddDate(0, 1, 0).Format("2006-01-02") + `"}`})
	s.sayAndApprove(user, opened.Id, watching, "stop it after a month", "update_scheduled_task")
	s.NotContains(s.ranResult(watching), `"error"`)

	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(start, stored.StartLocal.UTC().Format("2006-01-02T15:04"), "the start stays")
	s.Equal(left, s.upcomingOf(stored), "one of the three has already passed")
}

func (s *ScheduledTasksSuite) TestTheAgentSchedulesARepeatWithItsStartPassedForItsWholeCount() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	start, want := threeDaysAgo()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","at":"` + start +
			`","repeat":"FREQ=DAILY;COUNT=3","timezone":"UTC"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.sayAndApprove(user, opened.Id, watching, "remind me three times a day from three days ago", "schedule_task")
	s.Contains(s.ranResult(watching), `"title":"Stretch"`)

	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	task := tasks[0]
	s.Equal(want[0], task.StartLocal.UTC(), "the start moved to the next occurrence")
	s.Equal("FREQ=DAILY;COUNT=3", task.RRule)
	s.Require().NotNil(task.NextRunAt)
	s.Equal(want[0], task.NextRunAt.UTC())
	schedule, err := scheduling.FromStored(task)
	s.Require().NoError(err)
	upcoming := []time.Time{}
	for _, at := range schedule.Upcoming(time.Now(), 10) {
		upcoming = append(upcoming, at.UTC())
	}
	s.Equal(want, upcoming, "three times is three deliveries from now")
}

func (s *ScheduledTasksSuite) TestPauseAndResumeCountsFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	path := "/v1/agents/scheduled-tasks/" + created.Id

	var rendered ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, &rendered))
	s.Equal(store.ScheduledTaskPaused, rendered.State)

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, &rendered))
	s.Equal(store.ScheduledTaskActive, rendered.State)
	s.Require().NotNil(rendered.NextRunAt)
	next, err := time.Parse(time.RFC3339, *rendered.NextRunAt)
	s.Require().NoError(err)
	s.True(next.After(time.Now()), "the resumed task counts from now")
	s.True(next.Before(time.Now().Add(25*time.Hour)), "a daily task is due within a day")
}

// movePaused leaves a task as a data move imports one that was active where it came from:
// paused, and marked for the cut-over to resume (store.ResumeMovedRows).
func (s *ScheduledTasksSuite) movePaused(id string) {
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", store.ScheduledTaskPaused).Set("move_paused = true").
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
}

// cutOver is `router replicate --resume` for the suite's customer: how many tasks it resumed.
func (s *ScheduledTasksSuite) cutOver() int64 {
	resumed, _, _, _, err := s.store.ResumeMovedRows(context.Background(), s.customerID())
	s.Require().NoError(err)
	return resumed
}

func (s *ScheduledTasksSuite) TestATaskAMovePausedThatTheUserPausesIsLeftPausedByTheCutOver() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	s.movePaused(created.Id)

	var rendered ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/pause", nil, &rendered))

	s.Zero(s.cutOver(), "it was paused already, but now the user paused it")
	task, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Equal(store.ScheduledTaskPaused, task.State)
}

func (s *ScheduledTasksSuite) TestATaskAMovePausedThatTheUserResumesLosesTheMovesMark() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	s.movePaused(created.Id)

	var rendered ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil, &rendered))
	s.Require().Equal(store.ScheduledTaskActive, rendered.State)

	// Paused later by the router (an unreadable schedule), the cut-over must not take it for the move's.
	task, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.False(task.MovePaused, "the user decided what it does here")
}

func (s *ScheduledTasksSuite) TestATaskAMovePausedThatTheUserRetitlesIsStillTheCutOversToResume() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	s.movePaused(created.Id)

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Title: pointerTo("Stretch break")}, &updated))

	s.Equal(int64(1), s.cutOver(), "an edit is not a pause: the source still delivers it until the cut-over")
	task, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Equal(store.ScheduledTaskActive, task.State)
	s.Equal("Stretch break", task.Title)
}

func (s *ScheduledTasksSuite) TestAOneShotResumedAfterItsTimeRecordsTheOccurrenceAsMissed() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	due := s.pausedAt(created.Id, time.Now().Add(-time.Hour))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, &resumed))
	s.Equal(store.ScheduledTaskCompleted, resumed.State)
	s.Nil(resumed.NextRunAt)

	var page ScheduledTaskRunPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path+"/runs", nil, &page))
	s.Require().Len(page.Items, 1, "the occurrence the pause slept through is recorded")
	run := page.Items[0]
	s.Equal(store.ScheduledTaskRunMissed, run.State)
	s.Equal(store.ScheduledTaskTriggerSchedule, run.Trigger)
	s.Equal(due.Format(time.RFC3339), run.ScheduledFor)
	s.Equal(pointerTo(scheduling.ReasonPaused), run.Error)
	s.Require().NotNil(run.FinishedAt)
	s.Equal(pointerTo(run.FinishedAt.UTC().Format(time.RFC3339)), resumed.LastRunAt,
		"the missed run is the task's last run")
}

func (s *ScheduledTasksSuite) TestAOneShotResumedInsideTheFallBackHourKeepsTheSecondPassItIsDueAt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	due := s.pausedInTheSecondPass(created.Id)
	// 02:50 CEST, the first pass: 02:20 CEST is behind, 02:20 CET an hour and a half ahead.
	s.resumingAt(time.Date(2026, 10, 25, 0, 50, 0, 0, time.UTC))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil, &resumed))

	s.Equal(store.ScheduledTaskActive, resumed.State, "the second pass is still ahead")
	s.Require().NotNil(resumed.NextRunAt)
	next, err := time.Parse(time.RFC3339, *resumed.NextRunAt)
	s.Require().NoError(err)
	s.True(due.Equal(next), "due at the second pass, %s, not %s", due, next)
	s.Empty(s.runsOf(store.ScheduledTask{ID: created.Id}), "nothing was slept through")
}

func (s *ScheduledTasksSuite) TestAOneShotInTheSecondPassResumedOnTheWallClockIsMissed() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	due := s.pausedInTheSecondPass(created.Id)

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil, &resumed))

	s.Equal(store.ScheduledTaskCompleted, resumed.State)
	s.Nil(resumed.NextRunAt)
	runs := s.runsOf(store.ScheduledTask{ID: created.Id})
	s.Require().Len(runs, 1)
	s.Equal(store.ScheduledTaskRunMissed, runs[0].State)
	s.True(due.Equal(runs[0].ScheduledFor), "the second pass was missed, not %s", runs[0].ScheduledFor)
}

func (s *ScheduledTasksSuite) TestAOneShotTheAgentResumesAfterItsTimeRecordsTheOccurrenceAsMissed() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	due := s.pausedAt(created.Id, time.Now().Add(-time.Hour))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.say(user, opened.Id, "turn it back on")
	answer := s.ranResult(watching)
	s.Contains(answer, `"state":"completed"`)
	s.Contains(answer, `"missed":"`+due.Format(time.RFC3339)+` passed while the task was paused, so it did not run"`)

	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskCompleted, task.State)
	s.Nil(task.NextRunAt)
	runs := s.runsOf(task)
	s.Require().Len(runs, 1, "the occurrence the pause slept through is recorded")
	s.Equal(store.ScheduledTaskRunMissed, runs[0].State)
	s.True(due.Equal(runs[0].ScheduledFor), "the run is the occurrence at %s, not %s", due, runs[0].ScheduledFor)
	s.Equal(pointerTo(scheduling.ReasonPaused), runs[0].Error)
	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+created.Id, nil, &read))
	s.NotNil(read.LastRunAt, "the missed run is the task's last run")
}

func (s *ScheduledTasksSuite) TestAOneShotTheAgentResumesLateNamesTheMissedTimeInTheTasksZone() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.Schedule.Timezone = pointerTo("Asia/Tokyo")
	created := s.createTask(user, body)
	due := s.pausedAt(created.Id, time.Now().Add(-time.Hour))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.say(user, opened.Id, "turn it back on")
	answer := s.ranResult(watching)
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	s.Require().NoError(err)
	local := due.In(tokyo).Format(time.RFC3339)
	s.Contains(local, "+09:00")
	s.Contains(answer, `"missed":"`+local+` passed while the task was paused, so it did not run"`)
}

func (s *ScheduledTasksSuite) TestAOneShotResumedAfterItsTimeCompletesAtTheLimitAndOfADeletedConfig() {
	limited := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	user := s.data.createUser()
	late := s.createTask(user, utcTaskRequest(limited))
	s.pausedAt(late.Id, time.Now().Add(-time.Hour))
	running := s.createTask(user, taskRequest(limited))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+late.Id+"/resume", nil, &resumed),
		"a task that cannot run again takes no place, so the limit is not asked")
	s.Equal(store.ScheduledTaskCompleted, resumed.State)
	s.Len(s.runsOf(store.ScheduledTask{ID: late.Id}), 1)

	// An active one-shot still due later takes a place: the limit holds.
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+running.Id+"/pause", nil, nil))
	s.createTask(user, taskRequest(limited))
	status, answered := s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks/"+running.Id+"/resume", nil)
	s.Equal(http.StatusConflict, status)
	s.Equal(codeTooManyTasks, answered.Error.Code)

	config := s.agentWithScheduling(nil)
	orphaned := s.createTask(user, utcTaskRequest(config))
	s.pausedAt(orphaned.Id, time.Now().Add(-time.Hour))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+orphaned.Id+"/resume", nil, &resumed),
		"a late one-shot of a deleted config is closed with its missed run")
	s.Equal(store.ScheduledTaskCompleted, resumed.State)
	s.Len(s.runsOf(store.ScheduledTask{ID: orphaned.Id}), 1)
}

func (s *ScheduledTasksSuite) TestResumingALateOneShotTwiceRecordsItsOccurrenceOnce() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.pausedAt(created.Id, time.Now().Add(-time.Hour))

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, nil))
	status, _ := s.taskFailure(user, http.MethodPost, path+"/resume", nil)
	s.Equal(http.StatusConflict, status, "a completed task cannot be resumed")
	s.Len(s.runsOf(store.ScheduledTask{ID: created.Id}), 1)
}

func (s *ScheduledTasksSuite) TestAOneShotResumedBeforeItsTimeRecordsNoRun() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, &resumed))
	s.Equal(store.ScheduledTaskActive, resumed.State)
	s.Equal(created.NextRunAt, resumed.NextRunAt)
	s.Nil(resumed.LastRunAt)
	s.Empty(s.runsOf(store.ScheduledTask{ID: created.Id}))
}

func (s *ScheduledTasksSuite) TestARepeatingTaskResumedAfterItsTimesRecordsNoRunAndCountsFromNow() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := utcTaskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	s.pausedAt(created.Id, time.Now().Add(-72*time.Hour))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil, &resumed))
	s.Equal(store.ScheduledTaskActive, resumed.State)
	s.Require().NotNil(resumed.NextRunAt)
	next, err := time.Parse(time.RFC3339, *resumed.NextRunAt)
	s.Require().NoError(err)
	s.True(next.After(time.Now()), "the resumed task counts from now")
	s.True(next.Before(time.Now().Add(25*time.Hour)), "a daily task is due within a day")
	s.Empty(s.runsOf(store.ScheduledTask{ID: created.Id}), "a pause skips what it sleeps through")
}

func (s *ScheduledTasksSuite) TestARepeatingTaskPausedPastItsLastTimeIsRefusedOnResume() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := utcTaskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	due := s.pausedAt(created.Id, time.Now().Add(-72*time.Hour))
	until := due.Add(24 * time.Hour)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).Set("until_date = ?", until).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)

	s.refusedAsInThePast(user, created.Id)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskPaused, task.State)
	s.Require().NotNil(task.NextRunAt)
	s.True(due.Equal(*task.NextRunAt), "next_run_at stays %s, not %s", due, *task.NextRunAt)
	s.Empty(s.runsOf(task), "a pause skips what it sleeps through")
}

func (s *ScheduledTasksSuite) TestAFailedRepeatPastItsLastTimeIsRefusedOnResume() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := utcTaskRequest(config)
	body.Schedule.Repeat = pointerTo("FREQ=DAILY")
	created := s.createTask(user, body)
	due := s.ranOut(created.Id, store.ScheduledTaskFailed, time.Now().Add(-72*time.Hour), 5)
	until := due.Add(24 * time.Hour)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).Set("until_date = ?", until).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)

	s.refusedAsInThePast(user, created.Id)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskFailed, task.State)
	s.Nil(task.NextRunAt)
	s.Equal(5, task.ConsecutiveFailures, "the failure streak is not forgiven")
}

func (s *ScheduledTasksSuite) TestAFailedOneShotIsRefusedOnResumeUntilItIsRescheduled() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	due := s.ranOut(created.Id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 1)
	failure := scheduling.ReasonFailed
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
		TaskID: created.Id, CustomerID: s.customerID(), ScheduledFor: due,
		State: store.ScheduledTaskRunFailed, Error: &failure, FinishedAt: &due,
	}))

	s.refusedAsInThePast(user, created.Id)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskFailed, task.State, "a reminder that never arrived is not completed")
	s.Nil(task.NextRunAt)
	s.Equal(1, task.ConsecutiveFailures)
	runs := s.runsOf(task)
	s.Require().Len(runs, 1)
	s.Equal(store.ScheduledTaskRunFailed, runs[0].State)

	// What the refusal tells the caller to do works.
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT2H")}}, nil))
	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, &resumed))
	s.Equal(store.ScheduledTaskActive, resumed.State)
	s.NotNil(resumed.NextRunAt)
}

// A resume takes a failed task's next run from its schedule as written, so the schedule is
// held to the floor when it is written: else a device would re-arm a failed one-shot a
// second ahead, again and again, a turn a second on nobody's day.
func (s *ScheduledTasksSuite) TestAFailedTaskCannotBeRescheduledSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.ranOut(created.Id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 1)

	status, answered := s.taskFailure(user, http.MethodPatch, path,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT1S")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	s.refusedAsInThePast(user, created.Id)
	s.Equal(store.ScheduledTaskFailed, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
}

// The same for a completed task: the agent's reschedule that names no new time arms it from its
// schedule as written, so a device could write one two minutes out and have the agent arm it.
func (s *ScheduledTasksSuite) TestACompletedTaskCannotBeRescheduledSoonerThanAQuarterHour() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	due := s.ranOut(created.Id, store.ScheduledTaskCompleted, time.Now().Add(-time.Hour), 0)

	status, answered := s.taskFailure(user, http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Schedule: &ScheduledTaskSchedule{In: pointerTo("PT2M")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeIntervalTooShort, answered.Error.Code)
	reloaded := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskCompleted, reloaded.State)
	s.True(due.Equal(reloaded.StartLocal), "the refused schedule was stored: %s", reloaded.StartLocal)
}

func (s *ScheduledTasksSuite) TestATaskWithNoOccurrenceLeftIsRefusedBeforeItsLimitOrItsConfigIsAsked() {
	limited := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	user := s.data.createUser()
	failed := s.createTask(user, utcTaskRequest(limited))
	s.ranOut(failed.Id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 1)
	s.createTask(user, taskRequest(limited))
	s.refusedAsInThePast(user, failed.Id)
	s.Equal(store.ScheduledTaskFailed, s.taskReloaded(store.ScheduledTask{ID: failed.Id}).State)

	config := s.agentWithScheduling(nil)
	orphaned := s.createTask(user, utcTaskRequest(config))
	s.ranOut(orphaned.Id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 1)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))
	s.refusedAsInThePast(user, orphaned.Id)
	s.Equal(store.ScheduledTaskFailed, s.taskReloaded(store.ScheduledTask{ID: orphaned.Id}).State)
}

func (s *ScheduledTasksSuite) TestResumingALateOneShotLeavesTheRunItsOccurrenceAlreadyHas() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	due := s.pausedAt(created.Id, time.Now().Add(-time.Hour))
	// What a pause leaves of a run held by quiet hours: missed, with no reason.
	finished := due.Add(time.Minute)
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
		TaskID: created.Id, CustomerID: s.customerID(), ScheduledFor: due,
		State: store.ScheduledTaskRunMissed, FinishedAt: &finished,
	}))

	var resumed ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/resume", nil, &resumed))
	s.Equal(store.ScheduledTaskCompleted, resumed.State)
	runs := s.runsOf(store.ScheduledTask{ID: created.Id})
	s.Require().Len(runs, 1)
	s.Nil(runs[0].Error, "the run already there is kept as it was")
}

func (s *ScheduledTasksSuite) TestAOneShotPausedAfterItsOccurrenceFailedIsRefusedOnResume() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	// What the worker leaves of a one-shot whose one occurrence failed, paused
	// after by the agent, which pauses a failed task too.
	due := s.ranOut(created.Id, store.ScheduledTaskPaused, time.Now().Add(-time.Hour), 1)
	failure := scheduling.ReasonFailed
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &store.ScheduledTaskRun{
		TaskID: created.Id, CustomerID: s.customerID(), ScheduledFor: due,
		State: store.ScheduledTaskRunFailed, Error: &failure, FinishedAt: &due,
	}))

	s.refusedAsInThePast(user, created.Id)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskPaused, task.State)
	s.Equal(1, task.ConsecutiveFailures)
	runs := s.runsOf(task)
	s.Require().Len(runs, 1, "no missed run beside the failed one")
	s.Equal(store.ScheduledTaskRunFailed, runs[0].State)
}

func (s *ScheduledTasksSuite) TestTheAgentCannotResumeAnActiveOneShotPastItsTime() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	// Due an hour ago and still active: the occurrence is the worker's.
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("start_local = ?", past).Set("next_run_at = ?", past).
		Where("customer_id = ?", s.customerID()).Where("id = ?", created.Id).
		Exec(context.Background())
	s.Require().NoError(err)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.say(user, opened.Id, "turn it back on")
	s.Contains(s.ranResult(watching), `"error":"schedule_in_past"`)
	s.Equal(store.ScheduledTaskActive, s.taskReloaded(store.ScheduledTask{ID: created.Id}).State)
	s.Empty(s.runsOf(store.ScheduledTask{ID: created.Id}))
}

func (s *ScheduledTasksSuite) TestTheAgentCannotResumeAFailedOneShotPastItsTime() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, utcTaskRequest(config))
	s.ranOut(created.Id, store.ScheduledTaskFailed, time.Now().Add(-time.Hour), 1)
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"resume"}`})
	s.say(user, opened.Id, "turn it back on")
	s.Contains(s.ranResult(watching), `"error":"schedule_in_past"`)
	task := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Equal(store.ScheduledTaskFailed, task.State)
	s.Equal(1, task.ConsecutiveFailures)
	s.Empty(s.runsOf(task))
}

// refusedAsInThePast resumes a task over the API and checks it was refused
// for having no occurrence left.
func (s *ScheduledTasksSuite) refusedAsInThePast(user *testClient, id string) {
	status, answered := s.taskFailure(user, http.MethodPost, "/v1/agents/scheduled-tasks/"+id+"/resume", nil)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(scheduling.CodeScheduleInPast, answered.Error.Code)
}

// ranOut leaves a task as the worker does once its last occurrence, at due,
// is behind it: in state, with no next run and the failure streak given. It
// answers due as stored.
func (s *ScheduledTasksSuite) ranOut(id, state string, due time.Time, failures int) time.Time {
	due = due.UTC().Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", state).Set("start_local = ?", due).Set("next_run_at = NULL").
		Set("consecutive_failures = ?", failures).
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
	return due
}

// pausedAt pauses a task with its one time, or its first, at due, written
// straight to the store so the pause sleeps through it without waiting. It
// answers due as stored.
func (s *ScheduledTasksSuite) pausedAt(id string, due time.Time) time.Time {
	due = due.UTC().Truncate(time.Second)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", store.ScheduledTaskPaused).Set("start_local = ?", due).Set("next_run_at = ?", due).
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
	return due
}

// pausedInTheSecondPass pauses the task as one made at 01:50 CEST on
// 2026-10-25 to run an hour and a half later is stored: at 02:20 Berlin, the
// second pass of the hour the clocks go back, 01:20Z. It answers that instant.
func (s *ScheduledTasksSuite) pausedInTheSecondPass(id string) time.Time {
	due := time.Date(2026, 10, 25, 1, 20, 0, 0, time.UTC)
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.ScheduledTask)(nil)).
		Set("state = ?", store.ScheduledTaskPaused).Set("timezone = ?", "Europe/Berlin").
		Set("start_local = ?", time.Date(2026, 10, 25, 2, 20, 0, 0, time.UTC)).Set("next_run_at = ?", due).
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).
		Exec(context.Background())
	s.Require().NoError(err)
	return due
}

// resumingAt has a resume count from now rather than the wall clock.
func (s *ScheduledTasksSuite) resumingAt(now time.Time) {
	kept := s.router.resumedAt
	s.router.resumedAt = func() time.Time { return now }
	s.T().Cleanup(func() { s.router.resumedAt = kept })
}

// utcTaskRequest is taskRequest in UTC, so a task's local start is its instant.
func utcTaskRequest(config string) CreateScheduledTaskRequest {
	body := taskRequest(config)
	body.Schedule.Timezone = pointerTo("UTC")
	return body
}

func (s *ScheduledTasksSuite) TestARunningRunBetweenAttemptsListsNoReasonUntilItSettles() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	between := s.createTask(user, utcTaskRequest(config))
	called := s.createTask(user, utcTaskRequest(config))
	now := time.Now().UTC().Truncate(time.Second)
	retry, ended := "spend_check_unavailable", scheduling.ReasonNoReply
	for _, run := range []store.ScheduledTaskRun{
		{TaskID: between.Id, State: store.ScheduledTaskRunRunning, Attempts: 1, Error: &retry},
		{TaskID: called.Id, State: store.ScheduledTaskRunRunning, Attempts: 1, SessionID: "call-1", Error: &ended},
	} {
		run.CustomerID, run.ScheduledFor, run.StartedAt = s.customerID(), now, &now
		s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &run))
	}

	var page ScheduledTaskRunPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+between.Id+"/runs", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Nil(page.Items[0].Error, "the reason an attempt failed under is kept for a takeover, not listed while the run runs")

	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks/"+called.Id+"/runs", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(&ended, page.Items[0].Error, "how a placed call ended is listed, as before")
}

func (s *ScheduledTasksSuite) TestRunningATaskByHandDeliversWithoutMovingTheSchedule() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id

	var run ScheduledTaskRun
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, path+"/run", nil, &run))
	s.Equal(store.ScheduledTaskTriggerManual, run.Trigger)
	s.Equal(created.Id, run.TaskId)

	s.Eventually(func() bool {
		runs, err := s.store.ScheduledTaskRuns.Select(context.Background(), s.customerID(), store.ScheduledTaskRunFilter{TaskID: created.Id, Limit: 25})
		return err == nil && len(runs) == 1 && runs[0].State == store.ScheduledTaskRunDelivered
	}, 30*time.Second, 250*time.Millisecond, "the manual run was not delivered")

	var page ScheduledTaskRunPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path+"/runs", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(store.ScheduledTaskDeliveredConversation, page.Items[0].DeliveredTo)
	s.Nil(page.Items[0].Error, "a run that landed lists no reason")
	s.awaitHeard("Remind them to stretch.", "the model was never sent the instructions")

	var read ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path, nil, &read))
	s.Equal(created.NextRunAt, read.NextRunAt, "running by hand does not move the schedule")
	s.NotNil(read.LastRunAt)
}

func (s *ScheduledTasksSuite) TestATaskRunsAsTheKeyThatScheduledIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	scheduler := s.signedInClaims(auth.TokenClaims{
		Kind:            auth.KindServer,
		UserID:          user.userID,
		UsageCategories: []string{"project:reminders"},
	}, server)
	var created ScheduledTask
	s.Require().Equal(http.StatusCreated, scheduler.do(http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config), &created))

	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/run", nil, nil))

	var rows []store.Request
	s.Require().Eventually(func() bool {
		rows = nil
		err := s.store.ShardDB().NewSelect().Model(&rows).Where("customer_id = ?", s.customerID()).Scan(s.T().Context())
		return err == nil && len(rows) > 0
	}, 30*time.Second, 250*time.Millisecond, "the run recorded nothing")
	for _, row := range rows {
		s.Equal(s.app.key, row.APIKey, "%s %s", row.Modality, row.Purpose)
		s.Equal(user.userID, row.UserID)
		s.Equal([]string{"project:reminders"}, row.UsageCategories)
	}
}

func (s *ScheduledTasksSuite) TestDeletingATaskDeletesItsRuns() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	path := "/v1/agents/scheduled-tasks/" + created.Id

	s.Require().Equal(http.StatusNoContent, user.do(http.MethodDelete, path, nil, nil))

	status, answered := s.taskFailure(user, http.MethodGet, path, nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal("not_found", answered.Error.Code)
	status, _ = s.taskFailure(user, http.MethodGet, path+"/runs", nil)
	s.Equal(http.StatusNotFound, status)
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestListingPagesAndFilters() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	backend := s.serverClient.actingFor(user)
	made := make([]string, 0, 3)
	for range 3 {
		var created ScheduledTask
		s.Require().Equal(http.StatusCreated, backend.do(http.MethodPost, "/v1/agents/scheduled-tasks", taskRequest(config), &created))
		made = append(made, created.Id)
	}
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+made[0]+"/pause", nil, nil))

	var first ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks?limit=2", nil, &first))
	s.Require().Len(first.Items, 2)
	s.True(first.HasMore)
	s.Require().NotNil(first.NextCursor)

	var second ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet,
		"/v1/agents/scheduled-tasks?limit=2&cursor="+*first.NextCursor, nil, &second))
	s.Len(second.Items, 1)
	s.False(second.HasMore)

	var paused ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks?state=paused", nil, &paused))
	s.Require().Len(paused.Items, 1)
	s.Equal(made[0], paused.Items[0].Id)

	var onConfig ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks?config_id="+config, nil, &onConfig))
	s.Len(onConfig.Items, 3)
}

func (s *ScheduledTasksSuite) TestACreateNamingASessionFollowsUpInIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)

	body := taskRequest(config)
	body.ConfigId, body.SessionId = nil, &opened.Id
	created := s.createTask(user, body)
	s.Equal(opened.Id, created.SessionId)
	s.Equal(config, created.ConfigId)

	other := s.data.createUser()
	body.SessionId = &opened.Id
	status, _ := s.taskFailure(s.serverClient.actingFor(other), http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusNotFound, status, "a session is only its own user's to schedule into")
}

// The row is written behind the conversation, so a session stopped while the writer is behind
// has left the live set before its row exists; a create naming it waits for the row.
func (s *ScheduledTasksSuite) TestACreateNamingASessionThatEndedBeforeItsRowWasWrittenFollowsUpInIt() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	release := s.stallTheRecordWriter()
	opened := s.openScheduling(user, config, nil)
	user.stopSession(opened.Id)

	body := taskRequest(config)
	body.ConfigId, body.SessionId = nil, &opened.Id
	answered := make(chan int, 1)
	go func() {
		var created ScheduledTask
		answered <- s.serverClient.actingFor(user).do(http.MethodPost, "/v1/agents/scheduled-tasks", body, &created)
	}()
	// Well under lock_timeout (3s, internal/store/store.go), the writer's own way out, so only the create
	// waiting for the writer keeps it unanswered this long.
	s.Never(func() bool { return len(answered) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the create answered before the writer had written the session's row")
	release()

	select {
	case status := <-answered:
		s.Equal(http.StatusCreated, status)
	case <-time.After(10 * time.Second):
		s.FailNow("the create never answered")
	}
}

// An occurrence follows up by carrying the conversation on, so a create naming a session
// that keeps none is refused rather than failing at every occurrence until it pauses.
func (s *ScheduledTasksSuite) TestACreateNamingASessionThatKeepsNoConversationIsRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	incognito := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.Incognito = pointerTo(true)
	})
	unkept := store.AgentSession{ID: s.utils.uuid(), CustomerID: s.customerID(), UserID: user.userID, ConfigID: config}
	s.Require().NoError(s.store.Sessions.Upsert(context.Background(), &unkept))

	for name, id := range map[string]string{"incognito": incognito.Id, "a row with no conversation": unkept.ID} {
		s.Run(name, func() {
			body := taskRequest(config)
			body.ConfigId, body.SessionId = nil, &id
			status, answered := s.taskFailure(s.serverClient.actingFor(user), http.MethodPost, "/v1/agents/scheduled-tasks", body)
			s.Equal(http.StatusBadRequest, status)
			s.Contains(answered.Error.Message, "does not store its conversation")
		})
	}
	s.Empty(s.tasksOf(user))
}

// Huma's minLength counts spaces; a title or instructions of nothing else are refused as
// the caller's mistake, on create and on update.
func (s *ScheduledTasksSuite) TestATitleOrInstructionsOfOnlySpacesAreRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	backend := s.serverClient.actingFor(user)

	for name, change := range map[string]func(*CreateScheduledTaskRequest){
		"title":        func(body *CreateScheduledTaskRequest) { body.Title = "   " },
		"instructions": func(body *CreateScheduledTaskRequest) { body.Instructions = " \n " },
	} {
		s.Run(name, func() {
			body := taskRequest(config)
			change(&body)
			status, answered := s.taskFailure(backend, http.MethodPost, "/v1/agents/scheduled-tasks", body)
			s.Equal(http.StatusBadRequest, status)
			s.Contains(answered.Error.Message, "must not contain only spaces (body."+name)
		})
	}
	s.Empty(s.tasksOf(user))

	created := s.createTask(user, taskRequest(config))
	for _, instructions := range []string{"", "  "} {
		status, answered := s.taskFailure(backend, http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
			UpdateScheduledTaskRequest{Instructions: &instructions})
		s.Equal(http.StatusBadRequest, status)
		s.Contains(answered.Error.Message, "must not be empty or contain only spaces (body.instructions")
	}
	s.Equal("Remind them to stretch.", s.tasksOf(user)[0].Instructions)
}

// A device that names nobody has no tasks of its own, so it lists none: an empty user id
// must not read as every user. In enforce it is refused task.read before that; in shadow, the
// default, it still lists, and must see nothing. A verified user still lists their own, and a
// backend naming nobody still lists the customer's.
func (s *ScheduledTasksSuite) TestADeviceNamingNobodyListsNoTasks() {
	config := s.agentWithScheduling(nil)
	user, other := s.data.createUser(), s.data.createUser()
	mine := s.createTask(user, taskRequest(config))
	theirs := s.createTask(other, taskRequest(config))

	nameless := s.signedIn(auth.KindAnonymous, "", anonymous)
	if s.enforced() {
		status, failure := nameless.failure(http.MethodGet, "/v1/agents/scheduled-tasks", nil)
		s.Equal(http.StatusForbidden, status)
		s.Contains(failure, `"task.read"`)
	} else {
		var listed ScheduledTaskPage
		s.Require().Equal(http.StatusOK, nameless.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &listed))
		s.Empty(listed.Items)
	}

	var own ScheduledTaskPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &own))
	s.Equal([]string{mine.Id}, taskIDs(own))

	var all ScheduledTaskPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &all))
	s.ElementsMatch([]string{mine.Id, theirs.Id}, taskIDs(all))
}

func (s *ScheduledTasksSuite) TestListingByAStateThatIsNoneIsRefused() {
	user := s.data.createUser()

	status, answered := s.taskFailure(user, http.MethodGet, "/v1/agents/scheduled-tasks?state=cancelled", nil)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, answered.Error.Code)
}

func taskIDs(page ScheduledTaskPage) []string {
	ids := make([]string, 0, len(page.Items))
	for _, task := range page.Items {
		ids = append(ids, task.Id)
	}
	return ids
}

func (s *ScheduledTasksSuite) TestACallersOwnScheduleTaskKeepsTheName() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Tools = &[]ToolGroup{{Name: "mine", Tools: []string{"schedule_task"}}}
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Stretch","instructions":"Remind them to stretch.","in":"PT2H","timezone":"Europe/Amsterdam"}`})
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.Tools = &[]SessionTool{{
			Name:        "schedule_task",
			Description: "the caller's own scheduling",
			Parameters:  pointerTo(map[string]any{"type": "object", "properties": map[string]any{}}),
		}}
	})
	watching := s.watch(user, opened.Id)
	s.say(user, opened.Id, "remind me to stretch in two hours")

	asked := s.await(watching, "tool_call")
	s.Equal("schedule_task", asked["name"])
	s.Empty(s.tasksOf(user), "the caller's own tool was asked, not the router's")
}

// channelSink stands in for the channel providers' APIs, Meta's and
// Telnyx's both, keeping the text of every message sent to it, by who it
// was sent to.
type channelSink struct {
	mu   sync.Mutex
	sent map[string][]string
	// media is the URLs of every file sent to a person on Telnyx, in order.
	media map[string][]string
	// failing is how many more sends to a person the provider refuses.
	failing map[string]int
	// refusingMedia is the people every file sent to is refused for, as Telnyx refuses an MMS
	// to a number outside the US and Canada.
	refusingMedia map[string]bool
	// dialled, when set, is told the status URL of every call placed, before the call is
	// answered as placed.
	dialled func(statusURL string)
	// machineURLs is the answering machine report URL of every call placed, by who was rung.
	machineURLs map[string]string
}

// refuseMedia has the provider refuse every file sent to number, and take its words.
func (c *channelSink) refuseMedia(number string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusingMedia == nil {
		c.refusingMedia = map[string]bool{}
	}
	c.refusingMedia[number] = true
}

// fail has the provider refuse the next times sends to number.
func (c *channelSink) fail(number string, times int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failing == nil {
		c.failing = map[string]int{}
	}
	c.failing[number] = times
}

func (c *channelSink) serve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		To             string          `json:"to"`
		Text           json.RawMessage `json:"text"`
		Media          []string        `json:"media_urls"`
		StatusCallback string          `json:"StatusCallback"`
		MachineURL     string          `json:"AsyncAmdStatusCallback"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c.mu.Lock()
	if body.StatusCallback != "" {
		if c.machineURLs == nil {
			c.machineURLs = map[string]string{}
		}
		c.machineURLs[body.To] = body.MachineURL
	}
	dialled := c.dialled
	c.mu.Unlock()
	if dialled != nil && body.StatusCallback != "" {
		dialled(body.StatusCallback)
	}
	text := ""
	var meta struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(body.Text, &meta); err == nil {
		text = meta.Body
	} else {
		_ = json.Unmarshal(body.Text, &text)
	}
	c.mu.Lock()
	if c.failing[body.To] > 0 {
		c.failing[body.To]--
		c.mu.Unlock()
		http.Error(w, `{"error":{"message":"the provider is down"}}`, http.StatusBadGateway)
		return
	}
	if len(body.Media) > 0 && c.refusingMedia[body.To] {
		c.mu.Unlock()
		http.Error(w, `{"errors":[{"detail":"MMS is not supported for this destination"}]}`, http.StatusBadRequest)
		return
	}
	if len(body.Media) > 0 {
		c.media[body.To] = append(c.media[body.To], body.Media...)
	} else {
		c.sent[body.To] = append(c.sent[body.To], text)
	}
	c.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `{"messages":[{"id":"wamid.sent"}]}`)
}

// to is everything the sink was sent for one person, in order.
// machineURL is the answering machine report URL the call to number was placed with, empty
// when it asked for none.
func (c *channelSink) machineURL(number string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.machineURLs[number]
}

func (c *channelSink) to(number string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent[number]...)
}

// mediaTo is the URL of every file the sink was sent for one person on Telnyx, in order.
func (c *channelSink) mediaTo(number string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.media[number]...)
}

// connectWhatsApp hands the router a WhatsApp line's credentials.
func (s *ScheduledTasksSuite) connectWhatsApp(number string) ChannelAccount {
	var line ChannelAccount
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/channels",
		ConnectChannelRequest{
			Kind:      "whatsapp",
			Number:    number,
			AccountId: pointerTo(strings.TrimPrefix(number, "+")),
			Token:     pointerTo("meta-token"),
			Signing:   pointerTo(appSecret),
			Challenge: pointerTo("verify-" + s.app.key),
		}, &line))
	return line
}

// lineNumber is a line nobody else in the run is using, and writerNumber a
// person's phone, as the channel providers write them.
func (s *ScheduledTasksSuite) lineNumber() string { return "+1555" + digits(s.utils.uuid()) }
func (s *ScheduledTasksSuite) writerNumber() string {
	return "+1347" + digits(s.utils.uuid())
}

// agentOnWhatsApp is a scheduling agent answering on a connected WhatsApp
// number.
func (s *ScheduledTasksSuite) agentOnWhatsApp(number string) string {
	return s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Channels = &AgentChannels{Whatsapp: &ChannelLineRequest{Number: number}}
	})
}

// seedWriter records the user as somebody who writes to the agent on
// WhatsApp from address, just now, so WhatsApp's window stands open.
func (s *ScheduledTasksSuite) seedWriter(user *testClient, configID, number, address string) {
	ctx := context.Background()
	s.Require().NoError(s.store.ContactMapEntries.Upsert(ctx, &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: configID, Kind: "whatsapp",
		Address: address, UserID: user.userID,
	}))
	account, err := s.store.ChannelAccounts.GetByNumber(ctx, s.customerID(), "whatsapp", number)
	s.Require().NoError(err)
	fresh, err := s.store.ChannelDeliveries.Claim(ctx, account.ID, "wamid."+s.utils.uuid(), address)
	s.Require().NoError(err)
	s.Require().True(fresh)
}

// taskOn is a task the backend schedules for the user on the config,
// following up in the session opened, delivered as deliverTo says.
func (s *ScheduledTasksSuite) taskOn(user *testClient, configID, sessionID string, deliverTo []string) ScheduledTask {
	body := taskRequest(configID)
	body.SessionId = &sessionID
	body.DeliverTo = deliverTo
	return s.createTask(user, body)
}

func (s *ScheduledTasksSuite) TestATaskTextedOnWhatsAppArrivesThere() {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	created := s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("whatsapp", run.DeliveredTo)
	s.Equal(created.Id, run.TaskID)
	s.Require().Eventually(func() bool { return len(s.sink.to(writer)) > 0 },
		10*time.Second, 50*time.Millisecond, "nothing was texted to %s", writer)
	s.Equal("Done.", s.sink.to(writer)[0], "the words the agent answered with are the words carried out")
	s.True(s.model().heard("<scheduled_task"), "the follow-up ran in the conversation")
}

// seedSMSLine gives the app a text line the way buying the number and
// connecting it would, without Telnyx on the line to be pointed anywhere.
func (s *RouterSuite) seedSMSLine(number string) {
	ctx := context.Background()
	s.Require().NoError(s.store.PhoneNumbers.Insert(ctx, &store.PhoneNumber{
		CustomerID: s.customerID(), E164: number, Vendor: "telnyx",
		Capabilities: []string{"sms"},
	}))
	sealed, err := s.sealChannelSecrets(s.customerID(), channels.Secrets{
		Token: "telnyx-key", Signing: "a-public-key",
	})
	s.Require().NoError(err)
	s.Require().NoError(s.store.ChannelAccounts.Upsert(ctx, &store.ChannelAccount{
		CustomerID: s.customerID(), Kind: "sms", E164: number,
		Token: "line-" + s.utils.uuid(), SecretsSealed: sealed,
		SecretsKEKVersion: s.sealer.CurrentVersion(),
	}))
}

// smsTask is a task the backend schedules for a user who texts the agent's SMS line from
// writer, delivered by SMS, on an agent config changed as change says.
func (s *ScheduledTasksSuite) smsTask(writer string, change func(*AgentConfigRequest)) *testClient {
	number := s.lineNumber()
	s.seedSMSLine(number)
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Channels = &AgentChannels{Sms: &ChannelLineRequest{Number: number}}
		if change != nil {
			change(request)
		}
	})
	user := s.data.createUser()
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "sms",
		Address: writer, UserID: user.userID,
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"sms"})
	return user
}

func (s *ScheduledTasksSuite) TestATaskTextedBySMSArrivesThere() {
	writer := s.writerNumber()
	user := s.smsTask(writer, nil)
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Require().Eventually(func() bool { return len(s.sink.to(writer)) > 0 },
		10*time.Second, 50*time.Millisecond, "nothing was texted to %s", writer)
	s.Never(func() bool { return len(s.sink.to(writer)) > 1 }, dropped, 20*time.Millisecond, "texted once")
	s.Equal([]string{"Done."}, s.sink.to(writer))
	s.Empty(s.sink.mediaTo(writer), "a reply that made no file sends none")
}

// A file the task's code made is texted after the reply's words, as an MMS.
func (s *ScheduledTasksSuite) TestATaskTextedBySMSCarriesTheFileItsCodeMade() {
	writer := s.writerNumber()
	user := s.smsTask(writer, func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	report := s.codeHandsBackAReport()
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Require().Eventually(func() bool { return len(s.sink.mediaTo(writer)) > 0 },
		10*time.Second, 50*time.Millisecond, "no file was texted to %s", writer)
	// The words of both rounds, as the conversation keeps them and a thread task texts them
	// (reportReply).
	s.Equal([]string{"Done.\n\nDone."}, s.sink.to(writer))
	s.Equal([]string{report}, s.sink.mediaTo(writer))
}

// A reply of only the file the task's code made, with no words, is texted as the file.
func (s *ScheduledTasksSuite) TestATaskWhoseReplyIsOnlyAFileTextsTheFile() {
	writer := s.writerNumber()
	user := s.smsTask(writer, func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	report := s.codeHandsBackAReport()
	s.schedulingScript.saySilently()
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Equal([]string{report}, s.sink.mediaTo(writer))
	s.Empty(s.sink.to(writer), "there were no words to text")
}

// A reply whose words went out and whose file the line refused is delivered: another attempt
// would text the words again.
func (s *ScheduledTasksSuite) TestATaskWhoseFileTheLineRefusesTextsItsWordsOnce() {
	s.retryAtOnce()
	writer := s.writerNumber()
	user := s.smsTask(writer, func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	s.codeHandsBackAReport()
	s.sink.refuseMedia(writer)
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Never(func() bool { return len(s.sink.to(writer)) > 1 }, dropped, 20*time.Millisecond, "texted once")
	s.Equal([]string{"Done.\n\nDone."}, s.sink.to(writer), "the words of both rounds, as the conversation keeps them")
	s.Empty(s.sink.mediaTo(writer), "the file was refused")
}

// A file the task's code wrote twice is texted once, its latest, as the conversation keeps it.
func (s *ScheduledTasksSuite) TestAFileTheTasksCodeWroteTwiceIsTextedOnce() {
	writer := s.writerNumber()
	user := s.smsTask(writer, func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	report := s.codeHandsBackAReport(reportRun(), reportRun())
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Equal([]string{report}, s.sink.mediaTo(writer))
}

// A retry after the line refused the reply texts the file the first attempt's turn made,
// without running the task again.
func (s *ScheduledTasksSuite) TestARetriedSMSTaskTextsTheFileItsTurnAlreadyMade() {
	s.retryAtOnce()
	writer := s.writerNumber()
	user := s.smsTask(writer, func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	report := s.codeHandsBackAReport()
	s.sink.fail(writer, 1)
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Len(s.sink.to(writer), 1, "the words went once")
	s.Equal([]string{report}, s.sink.mediaTo(writer))
	s.Equal(1, s.model().turnsOn("<scheduled_task"), "the retry ran no second turn")
}

func (s *ScheduledTasksSuite) TestAWhatsAppTaskOutsideItsWindowLandsInTheConversation() {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	// The identity is there, but the person never wrote: no window.
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "whatsapp",
		Address: writer, UserID: user.userID,
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp", "conversation"})
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("conversation", run.DeliveredTo)
	s.Empty(s.sink.to(writer), "nothing was texted outside the window")
}

func (s *ScheduledTasksSuite) TestAnUnreachablePhoneFallsBackToWhatsApp() {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"phone", "whatsapp"})
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("whatsapp", run.DeliveredTo, "a number used only on WhatsApp is not rung, so the text carried it")
	s.Eventually(func() bool { return len(s.sink.to(writer)) > 0 },
		10*time.Second, 50*time.Millisecond)
}

func (s *ScheduledTasksSuite) TestAPhoneOnlyTaskFailsWhenNoCallCanBePlaced() {
	s.retryAtOnce()

	user := s.data.createUser()
	config := s.agentToRing(user)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"phone"})
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)

	var runs []store.ScheduledTaskRun
	s.Require().Eventually(func() bool {
		runs = s.runsOf(task)
		return len(runs) > 0 && runs[0].State == store.ScheduledTaskRunFailed
	}, 30*time.Second, 250*time.Millisecond, "the occurrence never finished failing")
	s.Require().NotNil(runs[0].Error)
	s.Equal(scheduling.ReasonFailed, *runs[0].Error, "a device is told a short reason, not the vendor's words")
	s.Empty(runs[0].SessionID, "the call that could not be placed was given back")
	s.Equal(1, s.taskReloaded(task).ConsecutiveFailures)
}

func (s *ScheduledTasksSuite) TestARunByHandThatFailsListsItsReasonAndNotItsWords() {
	user := s.data.createUser()
	config := s.agentToRing(user)
	opened := s.openScheduling(user, config, nil)
	created := s.taskOn(user, config, opened.Id, []string{"phone"})
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, path+"/run", nil, nil))

	var page ScheduledTaskRunPage
	s.Require().Eventually(func() bool {
		s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path+"/runs", nil, &page))
		return len(page.Items) == 1 && page.Items[0].State == store.ScheduledTaskRunFailed
	}, 30*time.Second, 250*time.Millisecond, "the run by hand never finished failing")
	s.Require().NotNil(page.Items[0].Error)
	s.Equal(scheduling.ReasonFailed, *page.Items[0].Error)
}

func (s *ScheduledTasksSuite) TestATaskForSomebodyWhoNeverTextedHasNoNumberToRing() {
	s.retryAtOnce()
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"phone"})
	// Due before the worker starts, so its first look claims it.
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.Equal(scheduling.ReasonNoNumber, *s.failedRun(s.tasksOf(user)[0]).Error)
}

func (s *ScheduledTasksSuite) TestARunByHandThatFailsListsTheReasonItFailedUnder() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	created := s.taskOn(user, config, opened.Id, []string{"phone"})
	path := "/v1/agents/scheduled-tasks/" + created.Id
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, path+"/run", nil, nil))

	var page ScheduledTaskRunPage
	s.Require().Eventually(func() bool {
		s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path+"/runs", nil, &page))
		return len(page.Items) == 1 && page.Items[0].State == store.ScheduledTaskRunFailed
	}, 30*time.Second, 250*time.Millisecond, "the run by hand never finished failing")
	s.Require().NotNil(page.Items[0].Error)
	s.Equal(scheduling.ReasonNoNumber, *page.Items[0].Error)
}

// Defect: a run by hand that landed counted refused, or not at all past the request that set
// it going; or the run counted under the caller's client, as if the caller had sent it.
func (s *ScheduledTasksSuite) TestARunByHandThatLandsIsCountedDelivered() {
	config := s.agentWithScheduling(nil)
	created := s.createTask(s.data.createUser(), taskRequest(config))
	s.activityWritten()
	asked, ran := s.counted(activity.AreaScheduling, "api"), s.counted(activity.AreaScheduling, "router")

	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/run", nil, nil))

	s.Require().Eventually(func() bool {
		return s.counted(activity.AreaScheduling, "router").requests == ran.requests+1
	}, settleFor, 10*time.Millisecond, "the run by hand was not counted")
	s.Equal(ran.refused, s.counted(activity.AreaScheduling, "router").refused)
	request := s.counted(activity.AreaScheduling, "api")
	s.Equal([2]int64{asked.requests + 1, asked.refused}, [2]int64{request.requests, request.refused},
		"the request that set it going, under the client that sent it")
}

// Defect: a run by hand that failed counted only as the request that set it going, so the
// app's scheduling work shows no refusal, or one without the reason its run failed under.
func (s *ScheduledTasksSuite) TestARunByHandThatFailsIsCountedRefusedUnderItsReason() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	created := s.taskOn(user, config, opened.Id, []string{"phone"})
	s.activityWritten()
	asked, ran := s.counted(activity.AreaScheduling, "api"), s.counted(activity.AreaScheduling, "router")

	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost, "/v1/agents/scheduled-tasks/"+created.Id+"/run", nil, nil))

	s.Require().Eventually(func() bool {
		return s.counted(activity.AreaScheduling, "router").refused == ran.refused+1
	}, settleFor, 10*time.Millisecond, "the failed run by hand was not counted refused")
	after := s.counted(activity.AreaScheduling, "router")
	s.Equal(ran.requests+1, after.requests)
	s.Equal(scheduling.ReasonNoNumber, after.code)
	request := s.counted(activity.AreaScheduling, "api")
	s.Equal([2]int64{asked.requests + 1, asked.refused}, [2]int64{request.requests, request.refused},
		"the request that set it going was answered 202")
}

func (s *ScheduledTasksSuite) TestATaskForAnAgentWithoutANumberHasNoLineToRingFrom() {
	s.retryAtOnce()
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "sms", Address: s.writerNumber(), UserID: user.userID,
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"phone"})
	// Due before the worker starts, so its first look claims it.
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.Equal(scheduling.ReasonNoLine, *s.failedRun(s.tasksOf(user)[0]).Error)
}

func (s *ScheduledTasksSuite) TestACallTaskForSomebodyOnACallWithTheAgentIsUserOnCall() {
	s.retryAtOnce()
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.StartVoice = pointerTo(true)
	})
	s.taskOn(user, config, opened.Id, []string{"phone"})
	// Due before the worker starts, so its first look claims it.
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.Equal(scheduling.ReasonOnACall, *s.failedRun(s.tasksOf(user)[0]).Error)
}

func (s *ScheduledTasksSuite) TestACallThatOutlastsTheWaitIsUserOnCall() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, func(request *CreateSessionRequest) {
		request.StartVoice = pointerTo(true)
	})
	found, live := s.router.sessions.Get(opened.Id, s.ownerOf(user))
	s.Require().True(live)

	err := s.router.waitOutCall(context.Background(), found, 0)
	s.Equal(scheduling.ReasonOnACall, scheduling.ReasonOf(err), "%v", err)
}

func (s *ScheduledTasksSuite) TestACallNobodyPicksUpIsNotAnswered() {
	window := s.router.phoneWindow
	s.router.phoneWindow = 50 * time.Millisecond
	s.T().Cleanup(func() { s.router.phoneWindow = window })
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	found, live := s.router.sessions.Get(opened.Id, s.ownerOf(user))
	s.Require().True(live)

	started := time.Now()
	err := s.router.holdCall(context.Background(), found, scheduledDelivery{})
	s.Equal(scheduling.ReasonNotAnswered, scheduling.ReasonOf(err), "the ring ran out: %v", err)
	s.Less(time.Since(started), deliveryWait, "the ring was the router's 50 ms, not the default 90 s")
	s.True(s.failure(err).Final, "the user is not rung again")

	s.router.phoneWindow = time.Minute
	held := make(chan error, 1)
	go func() { held <- s.router.holdCall(context.Background(), found, scheduledDelivery{}) }()
	s.Require().Equal(http.StatusNoContent, user.do(http.MethodDelete, "/v1/agents/sessions/"+opened.Id, nil, nil))
	select {
	case err := <-held:
		s.Equal(scheduling.ReasonNotAnswered, scheduling.ReasonOf(err), "the call ended unanswered: %v", err)
		s.True(s.failure(err).Final, "the user is not rung again")
	case <-time.After(30 * time.Second):
		s.Fail("the call that ended was still held")
	}
}

// ownerOf is the owner the user's sessions are held under.
func (s *ScheduledTasksSuite) ownerOf(user *testClient) session.Owner {
	return scheduledDelivery{CustomerID: s.customerID(), UserID: user.userID, CallerKind: "authenticated"}.owner()
}

func (s *ScheduledTasksSuite) TestAReplyNeverWrittenIsNoReply() {
	s.retryAtOnce()
	window := s.router.replyWindow
	s.router.replyWindow = time.Second
	s.T().Cleanup(func() { s.router.replyWindow = window })
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.T().Cleanup(s.model().holdScheduled())
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	// Due before the worker starts, so its first look claims it.
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.Equal(scheduling.ReasonNoReply, *s.failedRun(s.tasksOf(user)[0]).Error)
	s.Empty(s.sink.to(writer))
}

func (s *ScheduledTasksSuite) TestAFailureOnEveryChannelIsListedUnderTheFirstChannelsReason() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	// The person never wrote, so WhatsApp is out of its window; nor did they
	// text, so the call has no number to ring.
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "whatsapp", Address: writer, UserID: user.userID,
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp", "phone"})
	// Due before the worker starts, so its first look claims it.
	s.makeDue(s.tasksOf(user)[0])
	s.runWorker()

	s.Equal(scheduling.ReasonUnreachable, *s.failedRun(s.tasksOf(user)[0]).Error)
}

// retryAtOnce has a failed occurrence tried again straight away, twice, by the workers the test
// starts next (newScheduler).
func (s *RouterSuite) retryAtOnce() {
	s.retryAfter(time.Millisecond, time.Millisecond)
}

// retryAfter has the workers the test starts next retry a failed occurrence after waits. They are
// the suite's, never the scheduler's own: suites run in parallel, and one that changed a value
// every worker reads changed the retries of the others' workers mid-test.
func (s *RouterSuite) retryAfter(waits ...time.Duration) {
	s.retries = waits
	s.T().Cleanup(func() { s.retries = nil })
}

// newScheduler is a scheduled-task worker delivering with deliver, retrying as the test set
// (retryAfter, finishAtOnce), else as the scheduler does.
func (s *RouterSuite) newScheduler(deliver scheduling.DeliverFunc, logger *slog.Logger) *scheduling.Scheduler {
	worker := scheduling.NewScheduler(s.store, deliver, logger)
	if s.retries != nil {
		worker.SetRetries(s.retries)
	}
	if s.finishRetries != nil {
		worker.SetFinishRetries(s.finishRetries)
	}
	return worker
}

// failedRun waits for the task's latest run to fail, and returns it.
func (s *ScheduledTasksSuite) failedRun(task store.ScheduledTask) store.ScheduledTaskRun {
	var latest store.ScheduledTaskRun
	s.Eventually(func() bool {
		runs := s.runsOf(task)
		if len(runs) == 0 {
			return false
		}
		latest = runs[0]
		return latest.State == store.ScheduledTaskRunFailed
	}, 30*time.Second, 250*time.Millisecond, "the occurrence never finished failing")
	s.Require().NotNil(latest.Error)
	return latest
}

func (s *ScheduledTasksSuite) TestATaskOutsideWhatsAppsWindowRunsNoTurnForIt() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	// The identity is there, but the person never wrote: no window.
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "whatsapp",
		Address: writer, UserID: user.userID,
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)

	run := s.failedRun(task)
	s.Equal(scheduling.ReasonUnreachable, *run.Error)
	s.Zero(s.model().turnsOn("<scheduled_task"), "no turn was paid for words WhatsApp would refuse")
}

func (s *ScheduledTasksSuite) TestATaskForSomebodyWhoOptedOutRunsNoTurnForThem() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: writer, Channel: "whatsapp", Source: "keyword",
	}))
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)

	run := s.failedRun(task)
	s.Equal(scheduling.ReasonUnreachable, *run.Error)
	s.Zero(s.model().turnsOn("<scheduled_task"), "no turn was paid for words the gate would refuse")
	s.Empty(s.sink.to(writer))
}

func (s *ScheduledTasksSuite) TestAReplyOneTextChannelCouldNotSendIsTextedOnTheNext() {
	whatsAppLine, smsLine := s.lineNumber(), s.lineNumber()
	onWhatsApp, bySMS := s.writerNumber(), s.writerNumber()
	s.connectWhatsApp(whatsAppLine)
	s.seedSMSLine(smsLine)
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Channels = &AgentChannels{
			Whatsapp: &ChannelLineRequest{Number: whatsAppLine},
			Sms:      &ChannelLineRequest{Number: smsLine},
		}
	})
	user := s.data.createUser()
	s.seedWriter(user, config, whatsAppLine, onWhatsApp)
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "sms",
		Address: bySMS, UserID: user.userID,
	}))
	s.sink.fail(onWhatsApp, 1)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp", "sms"})
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("sms", run.DeliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(bySMS), "the words WhatsApp could not take are the ones texted")
	s.Empty(s.sink.to(onWhatsApp))
	s.Equal(1, s.model().turnsOn("<scheduled_task"), "one turn wrote the words for both channels")
}

func (s *ScheduledTasksSuite) TestARetriedOccurrenceTextsTheReplyItAlreadyHas() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	s.sink.fail(writer, 1)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.runWorker()
	s.makeDue(s.tasksOf(user)[0])

	run := s.delivered(s.tasksOf(user)[0])
	s.Equal("whatsapp", run.DeliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer), "the retry carried the reply the first attempt could not")
	s.Equal(1, s.model().turnsOn("<scheduled_task"), "the retry ran no second turn")
}

// A task with no session gets one at its first occurrence, recorded on the task; the claim's
// copy of the task predates it, and every retry that read that copy opened another.
func (s *ScheduledTasksSuite) TestAFirstOccurrenceRetriedTwiceFollowsUpInTheOneSessionItOpened() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	s.sink.fail(writer, 2)
	now := time.Now()
	next := now.Add(-time.Minute)
	task := store.ScheduledTask{
		CustomerID: s.customerID(), ConfigID: config, UserID: user.userID, APIKey: s.app.key,
		CallerKind: "authenticated", Title: "Stretch",
		Instructions: "Remind them to stretch.",
		StartLocal:   now.UTC(), Timezone: "Europe/Amsterdam",
		NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "api",
		Channels: []string{"whatsapp"},
	}
	s.Require().NoError(s.store.ScheduledTasks.Insert(context.Background(), &task, 25))
	s.runWorker()

	run := s.delivered(task)
	s.Equal(int32(3), s.attempts.Load(), "the occurrence was delivered once and retried twice")
	s.Equal(s.taskReloaded(task).SessionID, run.SessionID)
	s.Equal([]string{"Done."}, s.sink.to(writer))
	s.scheduledMu.Lock()
	defer s.scheduledMu.Unlock()
	ran := 0
	for _, model := range s.scheduled {
		if model.turnsOn("<scheduled_task") > 0 {
			ran++
		}
	}
	s.Equal(1, ran, "every attempt followed up in the one session")
}

// finishAtOnce has a finish that failed written again straight away, three times, by the workers
// the test starts next (newScheduler).
func (s *ScheduledTasksSuite) finishAtOnce() {
	s.finishRetries = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	s.T().Cleanup(func() { s.finishRetries = nil })
}

// failFinishes has the database refuse the next times writes that finish a run of the test's
// customer, as one that blinked refuses them, until the test ends or mend.
func (s *ScheduledTasksSuite) failFinishes(times int) (mend func()) {
	name := "failing_finish_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	db := s.store.GlobalDB()
	_, err := db.ExecContext(context.Background(), "CREATE SEQUENCE "+name)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, err := db.ExecContext(context.Background(), "DROP SEQUENCE IF EXISTS "+name)
		s.Require().NoError(err)
	})
	// A sequence counts the refusals: it is not rolled back with the write it refuses.
	return s.trigger(name, "scheduled_task_runs", "UPDATE",
		"NEW.customer_id = '"+s.customerID()+"' AND NEW.state <> 'running'",
		fmt.Sprintf("IF nextval('%s') <= %d THEN RAISE EXCEPTION 'the finish fails'; END IF;", name, times))
}

// A worker whose one write of the outcome failed left the run running, for another worker to
// take over once it was stale and text the person again.
func (s *ScheduledTasksSuite) TestAnOccurrenceWhoseFinishFailsOnceIsTextedOnce() {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.finishAtOnce()
	s.failFinishes(1)
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)

	run := s.delivered(task)
	s.Equal("whatsapp", run.DeliveredTo)
	s.Equal(1, run.Attempts, "the worker that texted the run finished it")
	s.Equal([]string{"Done."}, s.sink.to(writer))
}

// finishRefusedTwice texts a task's run with waits to write the finish again, the database
// refusing its first two writes, and returns the run once the worker is done with it.
func (s *ScheduledTasksSuite) finishRefusedTwice(waits int) store.ScheduledTaskRun {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.finishAtOnce()
	s.finishRetries = s.finishRetries[:waits]
	s.failFinishes(2)
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)
	s.Require().Eventually(func() bool { return len(s.sink.to(writer)) == 1 && s.worker.Running() == 0 },
		30*time.Second, 50*time.Millisecond, "the worker never texted the run and gave up or finished it")
	runs := s.runsOf(task)
	s.Require().Len(runs, 1)
	return runs[0]
}

// A finish that failed is written again once per wait the worker is given, no more: one wait
// writes it twice, both refused, and leaves the run running.
func (s *ScheduledTasksSuite) TestAFinishIsNotWrittenAgainPastTheWaitsItIsGiven() {
	s.Equal(store.ScheduledTaskRunRunning, s.finishRefusedTwice(1).State)
}

// Three waits write the finish a third time, once two refusals are past.
func (s *ScheduledTasksSuite) TestAFinishIsWrittenAgainOncePerWaitItIsGiven() {
	s.Equal(store.ScheduledTaskRunDelivered, s.finishRefusedTwice(3).State)
}

// A run whose text went out and whose outcome was never written, its worker stopped or its
// database down past the finish's retries, is taken over; the words went out already.
func (s *ScheduledTasksSuite) TestAnOccurrenceTakenOverAfterItsTextWentOutIsNotTextedAgain() {
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	s.finishAtOnce()
	mend := s.failFinishes(1000)
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)
	s.Require().Eventually(func() bool { return len(s.sink.to(writer)) == 1 && s.worker.Running() == 0 },
		30*time.Second, 50*time.Millisecond, "the worker never texted the run and gave up finishing it")
	mend()
	// The run is as old as a stale one, and the claim's lease has run out.
	ctx := context.Background()
	_, err := s.store.GlobalDB().ExecContext(ctx,
		"UPDATE scheduled_task_runs SET started_at = now() - interval '11 minutes' WHERE customer_id = ?", s.customerID())
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(ctx,
		"UPDATE scheduled_tasks SET lease_until = now() - interval '1 second' WHERE customer_id = ?", s.customerID())
	s.Require().NoError(err)
	s.worker.Kick()

	run := s.delivered(task)
	s.Equal(2, run.Attempts, "another claim took the run over")
	s.Equal("whatsapp", run.DeliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer), "the person is texted once")
}

// A text that failed and whose claim could not be given back stays taken: the retry found it
// taken and counted the run delivered, though nobody was texted.
func (s *ScheduledTasksSuite) TestATextThatFailedAndCouldNotBeGivenBackFailsItsRun() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	s.sink.fail(writer, 1)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	task := s.tasksOf(user)[0]
	s.trigger("failing_release_"+strings.ReplaceAll(s.utils.uuid(), "-", ""), "scheduled_task_runs", "UPDATE",
		"NEW.task_id = '"+task.ID+"' AND 'whatsapp' = ANY(OLD.texted) AND NOT ('whatsapp' = ANY(NEW.texted))",
		"RAISE EXCEPTION 'the release fails';")
	// Due before the worker starts, so its first look claims it.
	s.makeDue(task)
	s.runWorker()

	run := s.settledRun(task)
	s.Require().Equal(store.ScheduledTaskRunFailed, run.State)
	s.Equal(scheduling.ReasonFailed, *run.Error, "recorded under the send's own reason")
	s.Equal(int32(1), s.attempts.Load(), "the occurrence was not tried again")
	s.Empty(s.sink.to(writer))
}

// A later channel failing for now made the occurrence retried, and the retry found the first
// channel's unsent text taken and counted the run delivered.
func (s *ScheduledTasksSuite) TestATextKeptUnsentFailsItsRunThoughTheNextChannelFailedForNow() {
	s.retryAtOnce()
	whatsAppLine, smsLine := s.lineNumber(), s.lineNumber()
	onWhatsApp, bySMS := s.writerNumber(), s.writerNumber()
	s.connectWhatsApp(whatsAppLine)
	s.seedSMSLine(smsLine)
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Channels = &AgentChannels{
			Whatsapp: &ChannelLineRequest{Number: whatsAppLine},
			Sms:      &ChannelLineRequest{Number: smsLine},
		}
	})
	user := s.data.createUser()
	s.seedWriter(user, config, whatsAppLine, onWhatsApp)
	s.Require().NoError(s.store.ContactMapEntries.Upsert(context.Background(), &store.ContactMapEntry{
		CustomerID: s.customerID(), ConfigID: config, Kind: "sms",
		Address: bySMS, UserID: user.userID,
	}))
	s.sink.fail(onWhatsApp, 1)
	s.sink.fail(bySMS, 1)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, []string{"whatsapp", "sms"})
	task := s.tasksOf(user)[0]
	s.trigger("failing_release_"+strings.ReplaceAll(s.utils.uuid(), "-", ""), "scheduled_task_runs", "UPDATE",
		"NEW.task_id = '"+task.ID+"' AND 'whatsapp' = ANY(OLD.texted) AND NOT ('whatsapp' = ANY(NEW.texted))",
		"RAISE EXCEPTION 'the release fails';")
	// Due before the worker starts, so its first look claims it.
	s.makeDue(task)
	s.runWorker()

	run := s.settledRun(task)
	s.Require().Equal(store.ScheduledTaskRunFailed, run.State)
	s.Equal(int32(1), s.attempts.Load(), "the occurrence was not tried again")
	s.Empty(s.sink.to(onWhatsApp))
	s.Empty(s.sink.to(bySMS), "no channel texted the words a second time")
}

func (s *ScheduledTasksSuite) TestAReplyThatFailedIsNotWaitedOnWhenTheOccurrenceIsRetried() {
	s.retryAtOnce()
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.model().failScheduled(1)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	task := s.tasksOf(user)[0]
	// Due before the worker starts, so its first look claims it.
	s.makeDue(task)
	s.runWorker()

	run := s.failedRun(task)
	s.Equal(scheduling.ReasonReplyFailed, *run.Error, "the retry read the failed reply back at once")
	s.Equal(1, s.model().turnsOn("<scheduled_task"), "the retry ran no second turn")
	s.Empty(s.sink.to(writer))
}

func (s *ScheduledTasksSuite) TestARetryWaitsForAReplyStillBeingWritten() {
	s.retryAtOnce()
	window := s.router.replyWindow
	s.router.replyWindow = 500 * time.Millisecond
	s.T().Cleanup(func() { s.router.replyWindow = window })
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	release := s.model().holdScheduled()
	s.T().Cleanup(release)
	s.taskOn(user, config, opened.Id, []string{"whatsapp"})
	task := s.tasksOf(user)[0]
	// Due before the worker starts, so its first look claims it.
	s.makeDue(task)
	s.runWorker()

	// The first attempt gives up on the reply once the window is spent, and
	// the retry straight after it finds the turn still running; the reply is
	// written once the retry has claimed the occurrence, inside its own window.
	s.Eventually(func() bool { return s.model().turnsOn("<scheduled_task") == 1 },
		30*time.Second, 50*time.Millisecond, "the occurrence never ran its turn")
	// The retry is the worker's second delivery of the occurrence, in the same claim.
	s.Eventually(func() bool { return s.attempts.Load() >= 2 },
		30*time.Second, 50*time.Millisecond, "the occurrence was never delivered again")
	release()

	run := s.delivered(task)
	s.Equal("whatsapp", run.DeliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer), "the retry carried the reply once it was written")
	s.Equal(1, s.model().turnsOn("<scheduled_task"), "the retry ran no second turn")
}

// onWhatsApp is a task on a WhatsApp agent for a user who texts it from writer, delivered as
// deliverTo says, in the session it returns, opened and live here.
func (s *ScheduledTasksSuite) onWhatsApp(writer string, deliverTo ...string) (store.ScheduledTask, *session.Session) {
	number := s.lineNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := s.openScheduling(user, config, nil)
	s.taskOn(user, config, opened.Id, deliverTo)
	found, live := s.router.sessions.Get(opened.Id, s.ownerOf(user))
	s.Require().True(live)
	return s.tasksOf(user)[0], found
}

// A reply the user cut off before it was written runs again on the retry, and its words are
// the ones texted.
func (s *ScheduledTasksSuite) TestATurnCancelledBeforeItsReplyRunsAgainOnTheRetry() {
	writer := s.writerNumber()
	task, found := s.onWhatsApp(writer, "whatsapp")
	run := s.manualRun(task)
	_, err := s.cutOff(s.router, task, run, found.Interrupt)
	s.Equal(scheduling.ReasonReplyFailed, scheduling.ReasonOf(err), "%v", err)

	deliveredTo, err := s.deliverRun(task, run)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer))
	s.Equal(2, s.scheduledTurns(), "the retry ran the cancelled turn again")
}

// A provider failure that arrives while the user cuts the turn off belongs to a turn already
// given up on: the reply ends cancelled, not failed, and runs again on the retry.
func (s *ScheduledTasksSuite) TestATurnWhoseProviderBrokeAsItWasCancelledRunsAgainOnTheRetry() {
	writer := s.writerNumber()
	task, found := s.onWhatsApp(writer, "whatsapp")
	run := s.manualRun(task)
	command := conversation.ReadBackPrefix + run.ID
	// The interruption is held between the agent giving the reply up and the conversation
	// cancelling it until the failure has finished the reply, the order the race can take. A
	// failure that is dropped never does, so the hold ends after two seconds.
	s.model().breakHeld(func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for {
			if state, _, _ := found.FollowUpReply(command); state == "failed" {
				return
			}
			select {
			case <-deadline.C:
				return
			case <-tick.C:
			}
		}
	})
	_, err := s.cutOff(s.router, task, run, found.Interrupt)
	s.Equal(scheduling.ReasonReplyFailed, scheduling.ReasonOf(err), "%v", err)
	state, _, _ := found.FollowUpReply(command)
	s.Equal("cancelled", state)

	deliveredTo, err := s.deliverRun(task, run)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer))
	s.Equal(2, s.scheduledTurns(), "the retry ran the cancelled turn again")
}

// A turn whose router stopped under it, as on a deploy, is interrupted, and the retry, which
// runs on another router sharing the conversations, runs the turn again.
func (s *ScheduledTasksSuite) TestATurnInterruptedByItsRouterStoppingRunsAgainOnTheRetry() {
	other, stopping, sessions := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler))
	// The stopping node texts through the suite's channels, as every node of a deployment does.
	stopping.channels = s.router.channels
	number, writer := s.lineNumber(), s.writerNumber()
	s.connectWhatsApp(number)
	config := s.agentOnWhatsApp(number)
	user := s.data.createUser()
	s.seedWriter(user, config, number, writer)
	opened := user.on(other).createSession(CreateSessionRequest{ConfigId: &config})
	body := taskRequest(config)
	body.SessionId, body.DeliverTo = &opened.Id, []string{"whatsapp"}
	s.Require().Equal(http.StatusCreated,
		s.serverClient.actingFor(user).on(other).do(http.MethodPost, "/v1/agents/scheduled-tasks", body, nil))
	task := s.tasksOf(user)[0]
	run := s.manualRun(task)
	_, err := s.cutOff(stopping, task, run, func() { s.Require().NoError(sessions.Shutdown()) })
	s.Require().Error(err)
	// A stopped router's claim on the session runs out; the test does not wait for it.
	stopping.directory.Release(context.Background(), s.customerID(), opened.Id)

	deliveredTo, err := s.deliverRun(task, run)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal([]string{"Done."}, s.sink.to(writer))
	s.Equal(2, s.scheduledTurns(), "the retry ran the interrupted turn again")
}

// The turn runs again once: a second cut-off reply is read back as failed, with no third turn.
func (s *ScheduledTasksSuite) TestATurnCancelledTwiceIsNotRunAThirdTime() {
	writer := s.writerNumber()
	task, found := s.onWhatsApp(writer, "whatsapp")
	run := s.manualRun(task)
	_, err := s.cutOff(s.router, task, run, found.Interrupt)
	s.Require().Error(err)
	_, err = s.cutOff(s.router, task, run, found.Interrupt)
	s.Require().Error(err)

	_, err = s.deliverRun(task, run)

	s.failedAs(err, scheduling.ReasonReplyFailed, false)
	s.Equal(2, s.scheduledTurns())
	s.Empty(s.sink.to(writer))
}

// A channel after the one whose turn was cut off runs the turn again rather than take the
// cut-off reply for its own: the conversation is given the task, not an empty reply.
func (s *ScheduledTasksSuite) TestTheConversationAfterACutOffTextChannelRunsTheTurnAgain() {
	writer := s.writerNumber()
	task, found := s.onWhatsApp(writer, "whatsapp", store.ScheduledTaskDeliveredConversation)
	run := s.manualRun(task)

	deliveredTo, err := s.cutOff(s.router, task, run, found.Interrupt)

	s.Require().NoError(err)
	s.Equal(store.ScheduledTaskDeliveredConversation, deliveredTo)
	s.Eventually(func() bool { return s.scheduledTurns() == 2 }, deliveryWait, 20*time.Millisecond,
		"the conversation was not given the task again")
	s.Empty(s.sink.to(writer))
}

func (s *ScheduledTasksSuite) TestAQuietTaskIsHeldUntilItsQuietHoursEnd() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	now := time.Now().UTC()
	body := taskRequest(config)
	body.SessionId = &opened.Id
	body.Schedule.Timezone = pointerTo("UTC")
	body.QuietHours = &ScheduledTaskQuietHours{
		Start: now.Add(-time.Hour).Format("15:04"),
		End:   now.Add(2 * time.Hour).Format("15:04"),
	}
	created := s.createTask(user, body)
	s.Require().NotNil(created.QuietHours)
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)

	s.Eventually(func() bool {
		held := s.taskReloaded(task)
		return held.LeaseUntil != nil && held.LeaseUntil.After(time.Now().Add(time.Hour))
	}, 15*time.Second, 250*time.Millisecond, "the task was never held")
	runs := s.runsOf(task)
	s.Require().Len(runs, 1)
	s.Equal(store.ScheduledTaskRunRunning, runs[0].State, "a held run is still running")
	s.Require().NotNil(runs[0].PostponedUntil)
	s.Equal(store.ScheduledTaskActive, s.taskReloaded(task).State)
	s.False(s.model().heard("<scheduled_task"), "nothing was delivered into the quiet hours")
}

func (s *ScheduledTasksSuite) TestAQuietOneShotEditedWhileHeldIsHeldAgainAsItNowReads() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	opened := s.openScheduling(user, config, nil)
	now := time.Now().UTC()
	body := taskRequest(config)
	body.SessionId = &opened.Id
	body.Schedule.Timezone = pointerTo("UTC")
	body.QuietHours = &ScheduledTaskQuietHours{
		Start: now.Add(-time.Hour).Format("15:04"),
		End:   now.Add(2 * time.Hour).Format("15:04"),
	}
	created := s.createTask(user, body)
	s.runWorker()
	task := s.tasksOf(user)[0]
	s.makeDue(task)
	held := func() bool {
		stored := s.taskReloaded(task)
		return stored.LeaseUntil != nil && stored.LeaseUntil.After(time.Now().Add(time.Hour))
	}
	s.Require().Eventually(held, 15*time.Second, 250*time.Millisecond, "the task was never held")
	first := s.runsOf(task)[0]

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(user).do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{Instructions: pointerTo("Remind them to drink water.")}, &updated))
	s.Equal(store.ScheduledTaskActive, updated.State)

	// The held occurrence is settled, and the one-shot comes due again as it
	// now reads: quiet hours still hold, so it is held again, not delivered.
	s.Require().Eventually(func() bool { return len(s.runsOf(task)) == 2 && held() },
		15*time.Second, 250*time.Millisecond, "the edited one-shot was never taken up again")
	runs := s.runsOf(task)
	s.Equal(first.ID, runs[1].ID)
	s.Equal(store.ScheduledTaskRunMissed, runs[1].State)
	s.Equal(store.ScheduledTaskRunRunning, runs[0].State)
	s.Equal("Remind them to drink water.", runs[0].Prompt)
	s.Require().NotNil(runs[0].PostponedUntil, "the new occurrence is held through the quiet hours")
	s.Equal(store.ScheduledTaskActive, s.taskReloaded(task).State)
	s.False(s.model().heard("<scheduled_task"), "nothing was delivered into the quiet hours")
}

func (s *ScheduledTasksSuite) TestDeliverToAndQuietHoursReadBackAndCanBeChanged() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	body := taskRequest(config)
	body.DeliverTo = []string{"phone", "sms", "phone"}
	body.QuietHours = &ScheduledTaskQuietHours{Start: "22:00", End: "07:00"}
	created := s.createTask(user, body)

	s.Equal([]string{"phone", "sms"}, created.DeliverTo, "each channel once, in the order written")
	s.Require().NotNil(created.QuietHours)
	s.Equal("22:00", created.QuietHours.Start)
	s.Equal("07:00", created.QuietHours.End)

	var updated ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{DeliverTo: pointerTo([]string{})}, &updated))
	s.Equal([]string{"conversation"}, updated.DeliverTo, "an empty list is the conversation alone")

	var cleared ScheduledTask
	s.Require().Equal(http.StatusOK, user.do(http.MethodPatch, "/v1/agents/scheduled-tasks/"+created.Id,
		UpdateScheduledTaskRequest{QuietHours: &ScheduledTaskQuietHours{}}, &cleared))
	s.Nil(cleared.QuietHours, "both boundaries empty is the hold cleared")
}

func (s *ScheduledTasksSuite) TestDeliverToAndQuietHoursThatDoNotReadAreRefused() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()

	body := taskRequest(config)
	body.DeliverTo = []string{"carrier-pigeon"}
	status, answered := s.taskFailure(s.serverClient.actingFor(user),
		http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusBadRequest, status)
	s.Contains(answered.Error.Message, "deliver_to")

	body = taskRequest(config)
	body.QuietHours = &ScheduledTaskQuietHours{Start: "22:00", End: "22:00"}
	status, answered = s.taskFailure(s.serverClient.actingFor(user),
		http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusBadRequest, status)
	s.Contains(answered.Error.Message, "quiet_hours")

	body = taskRequest(config)
	body.QuietHours = &ScheduledTaskQuietHours{Start: "ten", End: "07:00"}
	status, _ = s.taskFailure(s.serverClient.actingFor(user),
		http.MethodPost, "/v1/agents/scheduled-tasks", body)
	s.Equal(http.StatusBadRequest, status)
}

func (s *ScheduledTasksSuite) TestPausingATaskWritesTheOccurrenceItHeldMissed() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	task := s.tasksOf(user)[0]
	// An occurrence quiet hours hold is a run left running until the hold ends.
	held := store.ScheduledTaskRun{TaskID: task.ID, CustomerID: s.customerID(), ScheduledFor: *task.NextRunAt, Attempts: 1}
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &held))
	path := "/v1/agents/scheduled-tasks/" + created.Id

	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))

	var page ScheduledTaskRunPage
	s.Require().Equal(http.StatusOK, user.do(http.MethodGet, path+"/runs", nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(store.ScheduledTaskRunMissed, page.Items[0].State, "the held occurrence is settled, not left running for good")
	s.NotNil(page.Items[0].FinishedAt)
}

func (s *ScheduledTasksSuite) TestAnOccurrenceWhoseWorkersKeepDyingListsACodeAsItsReason() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	task := s.tasksOf(user)[0]
	due := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	task.NextRunAt = &due
	s.Require().NoError(s.store.ScheduledTasks.Update(context.Background(), &task))
	// Three workers took it up and died: the store's cap.
	started := time.Now().Add(-time.Hour)
	stale := store.ScheduledTaskRun{TaskID: task.ID, CustomerID: s.customerID(), ScheduledFor: due,
		Trigger: store.ScheduledTaskTriggerSchedule, Prompt: task.Instructions,
		State: store.ScheduledTaskRunRunning, Attempts: 3, StartedAt: &started}
	s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &stale))
	s.runWorker()

	path := "/v1/agents/scheduled-tasks/" + created.Id
	var page ScheduledTaskRunPage
	s.Require().Eventually(func() bool {
		page = ScheduledTaskRunPage{}
		return user.do(http.MethodGet, path+"/runs", nil, &page) == http.StatusOK &&
			len(page.Items) == 1 && page.Items[0].State == store.ScheduledTaskRunFailed
	}, 30*time.Second, 250*time.Millisecond, "the occurrence was never failed")
	s.Require().NotNil(page.Items[0].Error)
	s.Equal(scheduling.ReasonFailed, *page.Items[0].Error, "a code from the closed set, the story in the logs")
}

func (s *ScheduledTasksSuite) TestListingReadsWhenEveryTaskLastRanInOneQuery() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	finished := map[string]string{}
	for hours := range 3 {
		created := s.createTask(user, taskRequest(config))
		at := time.Now().UTC().Add(-time.Duration(hours+1) * time.Hour).Truncate(time.Second)
		run := store.ScheduledTaskRun{TaskID: created.Id, CustomerID: s.customerID(), ScheduledFor: at,
			Trigger: store.ScheduledTaskTriggerManual, State: store.ScheduledTaskRunDelivered, FinishedAt: &at}
		s.Require().NoError(s.store.ScheduledTaskRuns.Insert(context.Background(), &run))
		finished[created.Id] = at.Format(time.RFC3339)
	}

	s.runReads.reads.Store(0)
	s.runReads.on.Store(true)
	var page ScheduledTaskPage
	status := user.do(http.MethodGet, "/v1/agents/scheduled-tasks", nil, &page)
	s.runReads.on.Store(false)

	s.Require().Equal(http.StatusOK, status)
	s.Equal(int64(1), s.runReads.reads.Load(), "one read for the whole page, not one per task")
	s.Require().Len(page.Items, 3)
	for _, item := range page.Items {
		s.Require().NotNil(item.LastRunAt)
		s.Equal(finished[item.Id], *item.LastRunAt)
	}
}

func (s *ScheduledTasksSuite) TestTheActiveLimitCountsTheTasksOnTheirOwnAgentOnly() {
	limited := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	other := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.createTask(user, taskRequest(other))

	first := s.createTask(user, taskRequest(limited))
	path := "/v1/agents/scheduled-tasks/" + first.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/resume", nil, nil),
		"the task on the other agent leaves this one room")

	// Another task running on this agent takes its one place.
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))
	s.createTask(user, taskRequest(limited))
	status, answered := s.taskFailure(user, http.MethodPost, path+"/resume", nil)
	s.Equal(http.StatusConflict, status)
	s.Equal(codeTooManyTasks, answered.Error.Code)
}

func (s *ScheduledTasksSuite) TestTheAgentResumesATaskWhileOnlyAnotherAgentsTasksRun() {
	limited := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.MaxTasksPerUser = pointerTo(1)
	})
	other := s.agentWithScheduling(nil)
	user := s.data.createUser()
	s.createTask(user, taskRequest(other))
	paused := s.createTask(user, taskRequest(limited))
	path := "/v1/agents/scheduled-tasks/" + paused.Id
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))
	opened := s.openScheduling(user, limited, nil)
	watching := s.watch(user, opened.Id)
	resume := func(title string) llm.ToolCall {
		return llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
			Arguments: `{"id":"` + paused.Id + `","action":"resume","title":"` + title + `"}`}
	}

	s.schedulingScript.plan(resume("Stretch"))
	s.say(user, opened.Id, "turn the stretch reminder back on")
	s.NotContains(s.ranResult(watching), `"error"`)
	s.await(watching, "responded")
	stored, err := s.store.ScheduledTasks.Get(context.Background(), s.customerID(), paused.Id)
	s.Require().NoError(err)
	s.Equal(store.ScheduledTaskActive, stored.State)

	// Another task running on this agent takes its one place.
	s.Require().Equal(http.StatusOK, user.do(http.MethodPost, path+"/pause", nil, nil))
	s.createTask(user, taskRequest(limited))
	s.schedulingScript.plan(resume("Stretch again"))
	s.say(user, opened.Id, "and back on again")
	s.Contains(s.ranResult(watching), `"error":"too_many_tasks"`)
}

// sayCommand has the user say text in the session and returns the command's request id.
func (s *ScheduledTasksSuite) sayCommand(user *testClient, id, text string) string {
	requestID := s.utils.uuid()
	status, payload := s.serverClient.actingFor(user).call(http.MethodPost,
		"/v1/agents/sessions/"+id+"/respond",
		RespondRequest{Text: text, RequestId: &requestID})
	s.Require().True(status == http.StatusOK || status == http.StatusNoContent, string(payload))
	return requestID
}

// sayAndApprove says text, waits for toolName to ask for approval, and allows it on watching.
func (s *ScheduledTasksSuite) sayAndApprove(user *testClient, id string, watching *websocket.Conn, text, toolName string) {
	requestID := s.sayCommand(user, id, text)
	step := s.awaitScheduleApproval(watching, toolName)
	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_approval", "tool_call_id": step["id"], "request_id": requestID, "allowed": true,
	}))
}

// awaitScheduleApproval reads frames from watching until toolName enters awaiting_approval.
// It fails at once if toolName runs without pausing for approval.
func (s *ScheduledTasksSuite) awaitScheduleApproval(watching *websocket.Conn, toolName string) map[string]any {
	deadline := time.Now().Add(settleFor)
	for time.Now().Before(deadline) {
		s.Require().NoError(watching.SetReadDeadline(deadline))
		var frame map[string]any
		s.Require().NoError(watching.ReadJSON(&frame))
		if frame["type"] == "tool_ran" && frame["tool"] == toolName {
			s.Require().Failf("tool ran without approval", "%s answered %v before awaiting approval", toolName, frame["result"])
		}
		if frame["type"] != "conversation_updated" {
			continue
		}
		message, _ := frame["message"].(map[string]any)
		parts, _ := message["parts"].([]any)
		for _, part := range parts {
			step, _ := part.(map[string]any)
			if step["name"] == toolName && step["status"] == "awaiting_approval" {
				return step
			}
		}
	}
	s.Require().Failf("approval never arrived", "%s never entered awaiting_approval", toolName)
	return nil
}

func (s *ScheduledTasksSuite) TestRepeatingScheduleTaskAwaitsApprovalAndPersistsOnceAllowed() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.DefaultTimezone = pointerTo("Europe/Amsterdam")
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Daily stretch","instructions":"Remind them to stretch.","in":"PT2H","repeat":"FREQ=DAILY"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	requestID := s.sayCommand(user, opened.Id, "remind me to stretch every day")
	var step map[string]any
	waitingID := ""
	deadline := time.Now().Add(settleFor)
	for (step == nil || waitingID == "") && time.Now().Before(deadline) {
		s.Require().NoError(watching.SetReadDeadline(deadline))
		var frame map[string]any
		s.Require().NoError(watching.ReadJSON(&frame))
		if frame["type"] == "tool_ran" && frame["tool"] == "schedule_task" {
			s.Require().Failf("tool ran without approval", "schedule_task answered %v before awaiting approval", frame["result"])
		}
		// The call is held on its own goroutine while its start goes through the session's events, so
		// a hold that comes first starts the call waiting (toolCalls.early) and no progress frame says so.
		if (frame["type"] == "tool_call.started" || frame["type"] == "tool_call.progress") &&
			frame["tool"] == "schedule_task" && frame["status"] == "waiting" {
			waitingID, _ = frame["tool_call_id"].(string)
		}
		if frame["type"] == "conversation_updated" && step == nil {
			message, _ := frame["message"].(map[string]any)
			parts, _ := message["parts"].([]any)
			for _, part := range parts {
				found, _ := part.(map[string]any)
				if found["name"] == "schedule_task" && found["status"] == "awaiting_approval" {
					step = found
				}
			}
		}
	}
	s.Require().NotNil(step, "schedule_task never entered awaiting_approval")
	s.Equal(step["id"], waitingID, "watcher never received a tool_call frame saying the call waits")

	s.Equal(user.userID, step["target_user_id"])
	s.Empty(s.tasksOf(user), "nothing is persisted before the user approves")

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_approval", "tool_call_id": step["id"], "request_id": requestID, "allowed": true,
	}))
	var result string
	sawInProgress := false
	deadline = time.Now().Add(settleFor)
	for (result == "" || !sawInProgress) && time.Now().Before(deadline) {
		s.Require().NoError(watching.SetReadDeadline(deadline))
		var frame map[string]any
		s.Require().NoError(watching.ReadJSON(&frame))
		if frame["type"] == "tool_call.progress" && frame["tool"] == "schedule_task" && frame["status"] == "in_progress" {
			sawInProgress = true
		}
		if frame["type"] == "tool_ran" && frame["tool"] == "schedule_task" {
			result, _ = frame["result"].(string)
		}
	}
	s.True(sawInProgress, "watcher never received tool_call.progress in_progress after approval")
	s.Contains(result, `"title":"Daily stretch"`)
	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	s.Equal("FREQ=DAILY", tasks[0].RRule)
}

func (s *ScheduledTasksSuite) TestRepeatingScheduleTaskDeclinedByUserIsNotPersisted() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.DefaultTimezone = pointerTo("Europe/Amsterdam")
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Daily stretch","instructions":"Remind them to stretch.","in":"PT2H","repeat":"FREQ=DAILY"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	requestID := s.sayCommand(user, opened.Id, "remind me to stretch every day")
	step := s.awaitScheduleApproval(watching, "schedule_task")

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_approval", "tool_call_id": step["id"], "request_id": requestID, "allowed": false, "summary": "Not now",
	}))
	result := s.ranResult(watching)
	s.Contains(result, `"status":"declined"`)
	s.Empty(s.tasksOf(user))
}

func (s *ScheduledTasksSuite) TestRepeatingScheduleTaskApprovedOverConversationEndpoint() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) {
		request.Scheduling.DefaultTimezone = pointerTo("Europe/Amsterdam")
	})
	user := s.data.createUser()
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "schedule_task",
		Arguments: `{"title":"Daily stretch","instructions":"Remind them to stretch.","in":"PT2H","repeat":"FREQ=DAILY"}`})
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)

	requestID := s.sayCommand(user, opened.Id, "remind me to stretch every day")
	step := s.awaitScheduleApproval(watching, "schedule_task")

	s.Require().Equal(http.StatusNoContent, user.do(http.MethodPost,
		"/v1/agents/conversations/agent:"+opened.Id+"/tool_approvals",
		map[string]any{"tool_call_id": step["id"], "request_id": requestID, "allowed": true}, nil))
	s.Contains(s.ranResult(watching), `"title":"Daily stretch"`)
	tasks := s.tasksOf(user)
	s.Require().Len(tasks, 1)
	s.Equal("FREQ=DAILY", tasks[0].RRule)
}

func (s *ScheduledTasksSuite) TestUpdateAddingRepeatAwaitsApprovalAndDeclineLeavesTaskUnchanged() {
	config := s.agentWithScheduling(nil)
	user := s.data.createUser()
	created := s.createTask(user, taskRequest(config))
	opened := s.openScheduling(user, config, nil)
	watching := s.watch(user, opened.Id)
	s.schedulingScript.plan(llm.ToolCall{ID: store.NewID(), Name: "update_scheduled_task",
		Arguments: `{"id":"` + created.Id + `","action":"reschedule","repeat":"FREQ=DAILY"}`})

	requestID := s.sayCommand(user, opened.Id, "make it daily")
	step := s.awaitScheduleApproval(watching, "update_scheduled_task")

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_approval", "tool_call_id": step["id"], "request_id": requestID, "allowed": false,
	}))
	s.Contains(s.ranResult(watching), `"status":"declined"`)
	stored := s.taskReloaded(store.ScheduledTask{ID: created.Id})
	s.Empty(stored.RRule, "declining leaves the one-shot task unchanged")
}

// It catches a delivery that runs as the user's device. The router is the one acting, and reopening reads the
// context as a backend's.
func (s *ScheduledTasksSuite) TestADeliveryRunsAsItsTasksOwnerServerSide() {
	delivery := scheduledDelivery{CustomerID: s.customerID(), UserID: "jane", CallerKind: string(auth.KindAuthenticated)}

	owned, err := s.router.scheduledOwnerContext(s.T().Context(), delivery)

	s.Require().NoError(err)
	s.Equal(&reqctx.Identity{AppID: delivery.CustomerID, Caller: CallerFrom(owned), Kind: auth.KindAuthenticated,
		ServerSide: true}, reqctx.IdentityFrom(owned))
	s.Equal("jane", CallerFrom(owned).UserID)
}

// A run of a backend's task continues the guest's session that ended here with the config's
// features, as the backend's own continue does. The guest's session had lost them.
func (s *ScheduledTasksSuite) TestARunOfABackendsTaskContinuesAGuestsSessionWithTheConfigsFeatures() {
	config := s.agentWithScheduling(func(request *AgentConfigRequest) { request.Sandbox = pointerTo(Daytona) })
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &config})
	s.False(s.heldSession(opened.Id).Spec().Scheduling.Enabled)
	s.Empty(s.heldSession(opened.Id).Spec().Sandbox)
	s.endHere(opened.Id)

	_, err := s.deliverNow(s.taskInto(s.guestClient, string(auth.KindServer), config, opened.Id), time.Now(), "")

	s.Require().NoError(err)
	s.True(s.heldSession(opened.Id).Spec().Scheduling.Enabled)
	s.Equal(string(Daytona), s.heldSession(opened.Id).Spec().Sandbox)
}

// A guest's session of a config that is then deleted. A task of the given kind carries it on, and
// the run is delivered. It returns the session's id.
func (s *ScheduledTasksSuite) deletedConfigRun(kind auth.Kind) string {
	config := s.agentWithScheduling(nil)
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &config})
	task := s.taskInto(s.guestClient, string(kind), config, opened.Id)
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config, nil, nil))

	_, err := s.deliverNow(task, time.Now(), "")
	s.Require().NoError(err)
	return opened.Id
}

// A run of a guest's task continues the guest's session as the guest would. It is checked, so it
// reads no config and still runs when the config was deleted, without the config's scheduling.
func (s *ScheduledTasksSuite) TestARunOfAGuestsTaskContinuesItsSessionOfADeletedConfig() {
	id := s.deletedConfigRun(auth.KindGuest)

	s.False(s.heldSession(id).Spec().Scheduling.Enabled)
	s.Empty(unreadConfigLines(s.logged, id))
}

// The router logs a session's unreadable config once a minute for each app, not once for all of them:
// a second app's line is not held back by the first app's.
func (s *ScheduledTasksSuite) TestAnUnreadConfigIsLoggedOnceAMinuteForEachApp() {
	s.router.restoreLogs = quota.Throttle{}

	first := s.deletedConfigRun(auth.KindServer)
	s.useApp(s.data.createApp())
	second := s.deletedConfigRun(auth.KindServer)

	s.Len(unreadConfigLines(s.logged, first), 1)
	s.Len(unreadConfigLines(s.logged, second), 1)
}
