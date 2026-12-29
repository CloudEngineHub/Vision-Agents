// Package simulation puts an agent through a conversation somebody wrote down and rules on
// how it went.
//
// A simulation is the question "does this agent still do the thing" made runnable. What
// makes it more than a scripted exchange is that the caller is a model too: a scenario that
// says to change your mind once the order is handled only means anything to somebody
// reading the replies, so the caller reads them and decides what to say next. Ten
// variations of a scenario are ten of those conversations, had at once, and a third model
// rules on each against what the customer said had to be true.
//
// The conversations happen in this process, which is the same place sessions already live,
// and a run is held by the process that started it for as long as that process renews it: a
// router that goes down mid-run has its runs written off by the others rather than picked
// up.
package simulation

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// What bounds a conversation, layered because each of them fails differently: a caller that
// never finishes, an agent that answers slower every turn, and an agent that stopped
// answering are three problems and only the last of them is quick to notice.
const (
	// replyWithin is how long one turn waits for the agent. Generous: a turn that looks
	// something up legitimately takes most of it.
	replyWithin = 60 * time.Second
	// caseTimeout bounds one whole conversation.
	caseTimeout = 5 * time.Minute
	// runTimeout bounds all of them together.
	runTimeout = 30 * time.Minute
	// writeTimeout bounds the writes a run makes on its way out, which have to happen on a
	// context that cancelling the run did not cancel.
	writeTimeout = 10 * time.Second
	// holdFor is how long a router's claim on a run lasts unrenewed, and renewEvery how often
	// it renews, which is also how long a cancel asked of another router takes to land. A
	// router that dies leaves its runs looking held for at most holdFor.
	holdFor    = time.Minute
	renewEvery = 10 * time.Second
)

// How much of this a process does at once. A customer who presses Run on every simulation
// they have should be told to wait rather than open a hundred conversations, and a run of
// ten variations is ten agents talking at once if nothing says otherwise.
const (
	runsAtOnce  = 4
	casesAtOnce = 5
)

// What Start refuses before a run is written.
var (
	// ErrNoAudio is an audio simulation on a deployment with no speech models for the caller.
	ErrNoAudio = errors.New(
		"simulation: this deployment cannot give the caller a voice or ears, so it cannot run an audio simulation")
	// ErrBusy is a run asked for while as many as the runner holds at once are going.
	ErrBusy = errors.New("simulation: as many runs as can go at once are already going, so this one would have to wait")
	// ErrClosed is a run asked of a runner that is shut down.
	ErrClosed = errors.New("simulation: the runner is shut down")
)

// Options configures a Runner. The first three are required: a simulation is a
// conversation, a model to judge it and a row, and it cannot be any of the three alone.
type Options struct {
	Store    *store.Store
	Sessions *session.Manager
	LLM      *llmrouter.Router
	// TTS and STT give the simulated caller a voice and ears. Absent means text
	// simulations only, and an audio one is refused rather than quietly held in writing.
	TTS *ttsrouter.Router
	STT *sttrouter.Router
	// Activity counts each run that ends under its app, as area evals. Nil counts none.
	Activity *activity.Recorder
	// Tasks puts a run on the simulations queue for a worker to have. Nil runs it in this process.
	Tasks  tasks.Manager
	Logger *slog.Logger
}

// Runner works through the simulation runs that have been started.
type Runner struct {
	store    *store.Store
	sessions *session.Manager
	llm      *llmrouter.Router
	tts      *ttsrouter.Router
	stt      *sttrouter.Router
	activity *activity.Recorder
	tasks    tasks.Manager
	logger   *slog.Logger

	mu sync.Mutex
	// running is how a run is cancelled: the entry is the way to stop its conversations.
	running map[string]context.CancelFunc
	closed  bool

	working sync.WaitGroup
	// stopKeeping ends keep, and kept is closed once it has.
	stopKeeping context.CancelFunc
	kept        chan struct{}
}

// New validates the options and returns a Runner, which renews the runs it holds until
// Close.
func New(options Options) (*Runner, error) {
	if options.Store == nil {
		return nil, errors.New("simulation: a database is required")
	}
	if options.Sessions == nil {
		return nil, errors.New("simulation: a session manager is required")
	}
	if options.LLM == nil {
		return nil, errors.New("simulation: a model is required to play the caller and judge the call")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}

	ctx, stop := context.WithCancel(context.Background())
	runner := &Runner{
		store:       options.Store,
		sessions:    options.Sessions,
		llm:         options.LLM,
		tts:         options.TTS,
		stt:         options.STT,
		activity:    options.Activity,
		tasks:       options.Tasks,
		logger:      options.Logger,
		running:     map[string]context.CancelFunc{},
		stopKeeping: stop,
		kept:        make(chan struct{}),
	}
	go runner.keep(ctx)
	return runner, nil
}

// Abandon writes off the runs whose router stopped renewing them. Nothing else will finish
// them: the conversations were held in that router, and it is gone.
func (r *Runner) Abandon(ctx context.Context) error {
	return r.store.SimulationRuns.Abandon(ctx, time.Now().UTC())
}

// Start has the conversations a simulation asks for and returns the run they happen under.
// It returns as soon as the run is written: the conversations outlive the request.
func (r *Runner) Start(ctx context.Context, customerID, id string) (store.SimulationRun, error) {
	simulation, err := r.store.Simulations.Get(ctx, customerID, id)
	if err != nil {
		return store.SimulationRun{}, err
	}
	if simulation.Mode == store.SimulationAudio && (r.tts == nil || r.stt == nil) {
		return store.SimulationRun{}, stack.Wrap(ErrNoAudio)
	}
	// The config is read once, here, rather than per conversation: a run is one agent
	// asked the same thing several ways, and editing it halfway through would mean the
	// variations were not comparable.
	config, err := r.store.AgentConfigs.Get(ctx, customerID, simulation.ConfigID)
	if err != nil {
		return store.SimulationRun{}, err
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return store.SimulationRun{}, stack.Wrap(ErrClosed)
	}
	if len(r.running) >= runsAtOnce {
		r.mu.Unlock()
		return store.SimulationRun{}, stack.Wrap(ErrBusy)
	}
	r.mu.Unlock()

	if r.tasks != nil {
		active, err := r.store.SimulationRuns.CountRunning(ctx)
		if err != nil {
			return store.SimulationRun{}, err
		}
		if active >= runsAtOnce {
			return store.SimulationRun{}, stack.Wrap(ErrBusy)
		}
	}

	scenarios := r.scenarios(ctx, simulation, config)

	run := store.SimulationRun{
		CustomerID:   customerID,
		SimulationID: simulation.ID,
		Mode:         simulation.Mode,
		ConfigID:     simulation.ConfigID,
		Scenario:     simulation.Scenario,
		Assertion:    simulation.Assertion,
		JudgeTarget:  simulation.JudgeTarget,
	}
	cases := make([]store.SimulationCase, 0, len(scenarios))
	for i, scenario := range scenarios {
		cases = append(cases, store.SimulationCase{Variation: i, Scenario: scenario})
	}
	// When dispatched asynchronously, grant an initial queue lease of runTimeout so a run
	// waiting behind busy simulation slots is not prematurely abandoned before a worker picks
	// it up. ExecuteAsyncRun immediately resets the lease to holdFor and starts renewing it.
	initialLease := holdFor
	if r.tasks != nil {
		initialLease = runTimeout
	}
	if err := r.store.SimulationRuns.Start(ctx, &run, cases, initialLease); err != nil {
		return store.SimulationRun{}, err
	}

	if r.tasks != nil {
		if _, err := r.tasks.Publish(ctx, simtasks.RunSimulation{
			CustomerID: customerID,
			RunID:      run.ID,
		}, tasks.WithTaskID("simulation:run:"+run.ID)); err != nil &&
			!errors.Is(err, tasks.ErrTaskIDConflict) && !errors.Is(err, tasks.ErrDuplicateTask) {
			run.State = store.SimulationErrored
			run.Error, run.ErrorCode = "the router failed to start the run: run the simulation again", errcode.InternalError
			_ = r.store.SimulationRuns.Finish(context.WithoutCancel(ctx), run)
			return store.SimulationRun{}, stack.Wrap(err)
		}
		return run, nil
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return store.SimulationRun{}, stack.Wrap(ErrClosed)
	}
	// The run outlives the request that started it, so it takes the background rather than
	// a context that is cancelled the moment the caller is answered.
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.running[run.ID] = cancel
	r.mu.Unlock()

	r.working.Add(1)
	go func() {
		defer r.working.Done()
		defer cancel()
		r.run(loop, simulation, config, run, cases)
	}()
	return run, nil
}

// ExecuteAsyncRun executes a persisted simulation run on the shared async worker.
func (r *Runner) ExecuteAsyncRun(ctx context.Context, customerID, runID string) error {
	run, err := r.store.SimulationRuns.Get(ctx, customerID, runID)
	if errors.Is(err, store.ErrNoSimulationRun) {
		return nil
	}
	if err != nil {
		return err
	}
	if run.State != store.SimulationRunning || run.StopRequested {
		return nil
	}
	simulation, err := r.store.Simulations.Get(ctx, customerID, run.SimulationID)
	if errors.Is(err, store.ErrNoSimulation) {
		return nil
	}
	if err != nil {
		return err
	}
	config, err := r.store.AgentConfigs.Get(ctx, customerID, run.ConfigID)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return nil
	}
	if err != nil {
		return err
	}
	cases, err := r.store.SimulationCases.Select(ctx, run.ID)
	if err != nil {
		return err
	}

	// Tighten the lease from the queue lease to holdFor and verify the run was not cancelled
	// while queued.
	stopped, err := r.store.SimulationRuns.Renew(ctx, []string{run.ID}, holdFor)
	if err != nil {
		return err
	}
	if len(stopped) > 0 {
		return nil
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrClosed
	}
	loop, cancel := context.WithCancel(ctx)
	r.running[run.ID] = cancel
	r.mu.Unlock()

	r.working.Add(1)
	defer r.working.Done()
	defer cancel()
	r.run(loop, simulation, config, run, cases)
	return nil
}

// Cancel stops a run. Unlike a paused campaign the conversations in flight are ended too:
// there is nobody on the other end of them to be hung up on.
//
// A run this router is not holding is stopped by the one that is, the next time it renews.
func (r *Runner) Cancel(ctx context.Context, customerID, id string) (store.SimulationRun, error) {
	run, err := r.store.SimulationRuns.Get(ctx, customerID, id)
	if err != nil {
		return store.SimulationRun{}, err
	}
	if err := r.store.SimulationRuns.Stop(ctx, customerID, run.ID); err != nil {
		return store.SimulationRun{}, err
	}

	r.forget(run.ID)
	return run, nil
}

// Close stops every run and waits for the conversations to end.
func (r *Runner) Close() {
	r.stopKeeping()
	<-r.kept

	r.mu.Lock()
	r.closed = true
	for id, cancel := range r.running {
		cancel()
		delete(r.running, id)
	}
	r.mu.Unlock()

	r.working.Wait()
}

// scenarios is the ways this run will ask, thought of in the agent's region as everything a
// run of it does is. The scenario as written is always the first of them, so a run that asks
// ten ways still asks the one the customer actually wrote.
//
// Failing to think of the other nine is not a failed run: it is a run of one, which is what
// a simulation without variations is anyway.
func (r *Runner) scenarios(ctx context.Context, simulation store.Simulation, config store.AgentConfig) []string {
	scenarios := []string{simulation.Scenario}
	if simulation.Variations <= 1 {
		return scenarios
	}

	rewrites, err := expand(ctx, r.llm, llmrouter.Request{
		CustomerID: simulation.CustomerID,
		Region:     config.Region,
		Tags:       simulation.Tags,
		Target:     simulation.CallerTarget,
		DataPolicy: config.LanguagePolicy(),
	}, "expand-"+simulation.ID, simulation.Scenario, simulation.Variations-1)
	if err != nil {
		r.logger.Error("could not think of other ways to ask",
			"simulation", simulation.ID, "error", err)
		return scenarios
	}
	return append(scenarios, rewrites...)
}

// run has a simulation's conversations, holding at most its variations at once.
func (r *Runner) run(
	ctx context.Context,
	simulation store.Simulation,
	config store.AgentConfig,
	run store.SimulationRun,
	cases []store.SimulationCase,
) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	defer r.forget(run.ID)

	slots := make(chan struct{}, min(len(cases), casesAtOnce))
	var held sync.WaitGroup
	var tally sync.Mutex

	for i, kase := range cases {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			// Nobody is going to have the conversations that had not started, so they are
			// written off here rather than left saying they are about to happen.
			for _, waiting := range cases[i:] {
				waiting.State = store.SimulationCancelled
				r.finish(ctx, waiting)
			}
			held.Wait()
			run.State = ended(ctx, run)
			r.settle(ctx, run)
			return
		}

		held.Add(1)
		go func() {
			defer held.Done()
			defer func() { <-slots }()

			finished := r.play(ctx, simulation, config, kase)
			r.finish(ctx, finished)

			tally.Lock()
			switch finished.State {
			case store.SimulationPassed:
				run.Passed++
			case store.SimulationFailed:
				run.Failed++
			}
			tally.Unlock()
		}()
	}
	held.Wait()

	run.State = ended(ctx, run)
	r.settle(ctx, run)
}

// play holds one conversation and records what the judge made of it.
func (r *Runner) play(
	ctx context.Context,
	simulation store.Simulation,
	config store.AgentConfig,
	kase store.SimulationCase,
) store.SimulationCase {
	ctx, cancel := context.WithTimeout(ctx, caseTimeout)
	defer cancel()

	// The caller and the judge are handed the agent's conversation, so they are in its region and
	// meet its data policy.
	owner := llmrouter.Request{
		CustomerID: simulation.CustomerID,
		AgentID:    agentID(kase.ID),
		Region:     config.Region,
		Tags:       tag(simulation.Tags, simulation.ID),
		DataPolicy: config.LanguagePolicy(),
	}

	persona, err := newCaller(ctx, r.llm, llmrouter.Request{
		CustomerID: owner.CustomerID,
		AgentID:    owner.AgentID,
		Region:     owner.Region,
		Tags:       owner.Tags,
		Target:     simulation.CallerTarget,
		DataPolicy: owner.DataPolicy,
	}, kase.Scenario)
	if err != nil {
		return r.errored(kase, "start the simulated caller", err)
	}
	defer persona.Close()

	over, err := r.hold(ctx, simulation, config, kase)
	if err != nil {
		return r.errored(kase, "open the conversation", err)
	}
	defer over.Close()

	kase.CallID = over.Session().ID()
	if err := r.store.SimulationCases.Start(ctx, kase.ID, kase.CallID); err != nil {
		r.logger.Error("could not record which call a conversation became",
			"case", kase.ID, "error", err)
	}
	defer r.hang(over)

	so, why, err := exchange(ctx, persona, over, turnsOf(simulation))
	kase, judge := r.heard(kase, so, why, err)
	if !judge {
		return kase
	}

	ruled, err := rule(ctx, r.llm, llmrouter.Request{
		CustomerID: owner.CustomerID,
		AgentID:    owner.AgentID,
		Region:     owner.Region,
		Tags:       owner.Tags,
		Target:     simulation.JudgeTarget,
		DataPolicy: owner.DataPolicy,
	}, "judge-"+kase.ID, simulation.Assertion, over.Session().Tools(), so)
	if err != nil {
		return r.unjudged(kase, err)
	}

	kase.State = store.SimulationFailed
	if ruled.Passed {
		kase.State = store.SimulationPassed
	}
	kase.Passed = &ruled.Passed
	kase.Verdict = ruled.Reason
	if ruled.Score >= 1 && ruled.Score <= 5 {
		kase.Score = &ruled.Score
	}
	return kase
}

// hold opens the conversation, out loud or in writing as the simulation asks.
func (r *Runner) hold(
	ctx context.Context,
	simulation store.Simulation,
	config store.AgentConfig,
	kase store.SimulationCase,
) (transport, error) {
	spec := r.spec(simulation, config, kase)
	if simulation.Mode == store.SimulationAudio {
		return r.converse(ctx, spec, simulation)
	}
	return r.speak(ctx, spec)
}

// spec is the agent under test, as the session manager wants it.
func (r *Runner) spec(
	simulation store.Simulation,
	config store.AgentConfig,
	kase store.SimulationCase,
) session.Spec {
	spec := session.FromConfig(config)
	spec.CustomerID = simulation.CustomerID
	spec.AgentID = agentID(kase.ID)
	if simulation.Mode == store.SimulationAudio {
		// A conversation out loud is a call, even though the call is a loopback with no
		// network in it, and Normalize insists on one having an id.
		spec.Text = false
		spec.CallID = agentID(kase.ID)
	} else {
		spec.Text = true
		// A text session holds no call, and Normalize says so rather than ignoring one.
		// Nor has it a voice, so a native config is simulated in writing on the cascade.
		spec.CallID = ""
		spec.STSTarget = ""
	}
	spec.Tags = tag(spec.Tags, simulation.ID)
	// The judge has already ruled on this conversation, so paying a second model to
	// summarise it afterwards buys nothing. On a run of ten that is ten completions.
	spec.NoReview = true
	return spec
}

// hang ends a conversation through the manager rather than the session, which takes it off
// the list of sessions as well as ending it.
func (r *Runner) hang(over transport) {
	created := over.Session()
	if _, err := r.sessions.Close(created.ID(), session.OwnerOf(created.Spec())); err != nil {
		r.logger.Error("could not end a simulated conversation",
			"session", created.ID(), "error", err)
	}
}

// finish records what became of one conversation, off the context the run was cancelled
// with: a stopped run must still write down what it heard.
func (r *Runner) finish(ctx context.Context, kase store.SimulationCase) {
	written, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	if err := r.store.SimulationCases.Finish(written, kase); err != nil {
		r.logger.Error("could not record how a conversation went", "case", kase.ID, "error", err)
	}
}

// settle records how the run as a whole came out, and counts it in the activity record: refused
// when it errored, which is the router not getting a ruling on every conversation. A run the judge
// failed is still a ruling, and one cancelled was stopped before it had them all.
func (r *Runner) settle(ctx context.Context, run store.SimulationRun) {
	written, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	if err := r.store.SimulationRuns.Finish(written, run); err != nil {
		r.logger.Error("could not record how a run ended", "run", run.ID, "error", err)
	}
	request := activity.Request{AppID: run.CustomerID, Area: activity.AreaEvals, Client: activity.ClientRouter, At: time.Now()}
	if run.State == store.SimulationErrored {
		request.Refused, request.Code = true, store.SimulationErrored
	}
	r.activity.Record(request)
}

// keep renews the runs this router holds, stops the ones it was asked to stop from
// elsewhere, and writes off the runs of routers that are gone.
func (r *Runner) keep(ctx context.Context) {
	defer close(r.kept)
	ticker := time.NewTicker(renewEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		r.mu.Lock()
		held := slices.Collect(maps.Keys(r.running))
		r.mu.Unlock()

		stop, err := r.store.SimulationRuns.Renew(ctx, held, holdFor)
		if err != nil {
			r.logger.Error("could not renew the simulation runs this router holds", "error", err)
		}
		for _, id := range stop {
			r.forget(id)
		}
		if err := r.Abandon(ctx); err != nil {
			r.logger.Error("could not write off the runs of a router that is gone", "error", err)
		}
	}
}

func (r *Runner) forget(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if cancel, ok := r.running[id]; ok {
		cancel()
		delete(r.running, id)
	}
}

// ended is what a run came to. It passed only if every conversation did, because a
// simulation that holds nine times out of ten is a simulation that does not hold.
func ended(ctx context.Context, run store.SimulationRun) string {
	switch {
	case ctx.Err() != nil && run.Passed+run.Failed < run.Cases:
		return store.SimulationCancelled
	case run.Passed+run.Failed < run.Cases:
		return store.SimulationErrored
	case run.Failed > 0:
		return store.SimulationFailed
	default:
		return store.SimulationPassed
	}
}

// errored is a conversation that never got as far as a ruling, which is not the same as one
// that was ruled against.
func (r *Runner) errored(kase store.SimulationCase, step string, err error) store.SimulationCase {
	kase.State = store.SimulationErrored
	kase.Error, kase.ErrorCode = r.failed(kase, step, err)
	return kase
}

// unjudged is a conversation the judge could not rule on. One that had already failed keeps
// its own reason, because the judge's says the agent is not to blame, and it may be.
func (r *Runner) unjudged(kase store.SimulationCase, err error) store.SimulationCase {
	stopped := kase.Error != ""
	judged := r.errored(kase, "get a ruling from the judge", err)
	if stopped {
		judged.Error, judged.ErrorCode = kase.Error, kase.ErrorCode
	}
	return judged
}

// told is a failure with a reason and a code. This package writes the reason for the reader of
// the case.
type told struct{ reason, code string }

func (t *told) Error() string { return t.reason }

// heard records how a conversation went and says whether there is anything in it to judge.
//
// The conversation is still judged on what was said before it stopped. A run that ran out of
// turns is a failure with evidence, and only a run with no evidence is an error. A greeting
// alone is no evidence: it takes the caller having said something, because without it the
// agent was never asked, and a ruling would fail the agent for a silence that was the
// caller's.
func (r *Runner) heard(kase store.SimulationCase, so said, why string, err error) (store.SimulationCase, bool) {
	kase.Transcript = so
	kase.Turns = so.turns()
	kase.Ended = why
	if err != nil {
		kase.Error, kase.ErrorCode = r.failed(kase, "finish the conversation", err)
	}
	if !judgeable(so) {
		kase.State = store.SimulationErrored
		return kase, false
	}
	return kase, true
}

// judgeable is whether a conversation has anything to rule on: the caller said something.
func judgeable(so said) bool {
	return so.turns() > 0
}

// errCallerSilent is the simulated caller ending the conversation before it said anything.
// It is the caller's failure, not the agent's: a scenario that gives the caller nothing to
// say, or one the caller model will not act out, leaves it with nothing to ask.
var errCallerSilent = &told{
	reason: "the simulated caller sent no message, so the agent was not tested: give the caller something to say, or a role to play",
	code:   errcode.ModelFailed,
}

// errNoAnswer is an agent that said nothing in time. What its turn failed with, if anything,
// is wrapped after it for the log.
var errNoAnswer = &told{reason: "the agent did not answer", code: errcode.ModelFailed}

// failed logs why a conversation stopped. It returns the reason and the code for the case. It
// returns only the reason of a told error, because any other error can contain the answer of a
// model vendor, a host or a query. A refusal for money gives its own code, so the customer can
// add credit. Any other error that is not told has the code of its error frame.
func (r *Runner) failed(kase store.SimulationCase, step string, err error) (reason, code string) {
	r.logger.Warn("a simulated conversation stopped", "case", kase.ID, "step", step, "error", store.SafeLogText(err.Error()))
	reason, code = "the router failed to "+step, session.FailureCode(err)
	if told, ok := errors.AsType[*told](err); ok {
		reason, code = told.reason, told.code
	}
	if money := policy.Code(err); money != "" {
		code = money
	}
	return reason, code
}

// turnsOf is how many times the caller may speak.
func turnsOf(simulation store.Simulation) int {
	if simulation.MaxTurns > 0 {
		return simulation.MaxTurns
	}
	return 12
}

// agentID names the conversation the way the transcript and the call row will. A simulated
// conversation is still a call, and it is worth being able to find it as one.
func agentID(caseID string) string {
	return "simulation-" + caseID
}

// tag labels what a run spends so it can be told apart from what the same agent costs
// answering real callers.
func tag(configured routing.Tags, simulationID string) routing.Tags {
	tagged := routing.Tags{}
	for key, value := range configured {
		tagged[key] = value
	}
	tagged["simulation"] = simulationID
	return tagged
}
