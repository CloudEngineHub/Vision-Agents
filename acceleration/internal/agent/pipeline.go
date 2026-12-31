package agent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// pipeline is what hears and answers on the call: the cascade's model, voice and
// transcribers, or one speech-to-speech model. The call, the history and the emitter
// belong to the agent and outlive it, which is what lets a session move onto other models
// without leaving the call.
type pipeline struct {
	native      bool
	ctx         context.Context
	cancel      context.CancelFunc
	running     sync.WaitGroup
	writeFailed atomic.Bool
	// speechEnded is set once a native pipeline's speech-to-speech session has stopped
	// sending, before the agent recovers it (recoverNative).
	speechEnded atomic.Bool
	// replying is the cascade's goroutine that reads the model's replies. It reads the harness
	// without the lock, so stopping the pipeline clears the harness only once it has ended.
	replying sync.WaitGroup
}

// ErrSpeechEnded refuses a change of tools whose speech-to-speech session ended while the
// change waited for it: the agent is replacing the session, which the change would hold up.
var ErrSpeechEnded = errors.New("agent: the speech-to-speech session ended while the tools were changing; try again")

func newPipeline(parent context.Context, native bool) *pipeline {
	ctx, cancel := context.WithCancel(parent)
	return &pipeline{native: native, ctx: ctx, cancel: cancel}
}

// Settings is what a running session is moved onto. A speech-to-speech target makes it
// native; an empty one makes it a cascade on the other targets.
type Settings struct {
	LLMTarget        string
	LLMFallbacks     []string
	ControllerTarget string
	STTTarget        string
	TTSTarget        string
	STSTarget        string
	SubagentTarget   string
	Voice            string
	Overwrites       options.LLM
}

// controller is the flow controller's target, which follows the conversation's model
// when none was named.
func (s Settings) controller() string {
	if s.ControllerTarget != "" {
		return s.ControllerTarget
	}
	return s.LLMTarget
}

// prepared is what a swap opened before touching the running pipeline, so one that could
// not open everything it needs changes nothing.
type prepared struct {
	llm *llmrouter.Session
	// controller is owned by harness when there is one.
	controller *llmrouter.Session
	harness    *harness.Harness
	tts        *ttsrouter.Session
	sts        *stsrouter.Session
	subagent   *llmrouter.Session
}

// close releases what was opened and never used.
func (p *prepared) close() {
	if p.harness != nil {
		_ = p.harness.Close()
	} else if p.controller != nil {
		_ = p.controller.Close()
	}
	for _, session := range []*llmrouter.Session{p.llm, p.subagent} {
		if session != nil {
			_ = session.Close()
		}
	}
	if p.tts != nil {
		_ = p.tts.Close()
	}
	if p.sts != nil {
		_ = p.sts.Close()
	}
}

// newNotRunningError returns the error for a change to a session that ended or has not started.
func (a *Agent) newNotRunningError() error {
	return stack.Wrap(fmt.Errorf("the session with ID %q is not running", a.options.SessionID))
}

// SetSettings changes the models, the voice or the pipeline of the session. It does not
// change the agent config that the session started from.
//
// The router opens everything that the change needs first, so a change that fails changes
// nothing. The change applies at the next turn boundary. A reply in progress finishes on the
// models that it started on. SetInstructions follows the same rule.
func (a *Agent) SetSettings(ctx context.Context, next Settings) error {
	a.swapping.Lock()
	defer a.swapping.Unlock()

	a.mu.Lock()
	if !a.joined || a.closed || a.pipe == nil {
		a.mu.Unlock()
		return a.newNotRunningError()
	}
	current := a.settingsLocked()
	wasNative := a.pipe.native
	a.mu.Unlock()

	if err := a.validate(next); err != nil {
		return stack.Wrap(err)
	}
	native := next.STSTarget != ""
	// Delegation changes the tools a native model is offered and whether a cascade has
	// anything to hand work to, so gaining or losing a subagent rebuilds the pipeline.
	restart := native != wasNative || (current.SubagentTarget == "") != (next.SubagentTarget == "")

	prep, err := a.prepare(current, next, native, restart)
	if err != nil {
		return stack.Wrap(err)
	}
	if err := a.quiesce(ctx, false); err != nil {
		prep.close()
		return stack.Wrap(err)
	}
	defer a.endSwitching()

	a.mu.Lock()
	a.options.LLMTarget = next.LLMTarget
	a.options.LLMFallbacks = next.LLMFallbacks
	a.options.ControllerTarget = next.ControllerTarget
	a.options.STTTarget = next.STTTarget
	if next.STTTarget != current.STTTarget {
		// The new target may open where the old one failed, so each participant tries it on their
		// next frame.
		for id, caller := range a.unheardCallers {
			caller.other = failureRun{}
			a.unheardCallers[id] = caller
		}
	}
	a.options.TTSTarget = next.TTSTarget
	a.options.STSTarget = next.STSTarget
	a.options.SubagentTarget = next.SubagentTarget
	a.options.Voice = next.Voice
	a.options.Overwrites = next.Overwrites
	a.mu.Unlock()

	var failures []error
	switch {
	case restart:
		// Work handed to the old pipeline's subagent is abandoned with its harness.
		failures = a.stopPipeline(false)
		if native {
			a.startNative(prep)
		} else {
			a.startCascade(prep)
		}
	case native && prep.sts != nil:
		failures = a.stopPipeline(true)
		a.startNative(prep)
	case !native:
		failures = a.swapCascade(current, next, prep)
	}
	if !restart {
		a.swapDelegation(next, prep)
	}
	for _, failure := range failures {
		a.logger.Warn("closing a replaced session failed", "error", failure)
	}

	changed := a.modelsChanged()
	a.logger.Info("models changed", "native", changed.Native, "llm", changed.LLM,
		"stt", changed.STT, "tts", changed.TTS, "sts", changed.STS, "voice", changed.Voice)
	a.emitter.Send(changed)
	return nil
}

// SetTools replaces what the model may call. It waits for a turn boundary with no call of
// any tool in flight, one answered as still running included, and holds the floor while it
// changes them and runs changed: a call is only ever checked against the tools it was made
// with, approval included, and changed puts whatever routes calls in step before the next
// turn can make one. A speech-to-speech model that takes its tools only when it opens refuses
// (sts.ErrToolsFixed), and then nothing changes and changed does not run.
func (a *Agent) SetTools(ctx context.Context, tools harness.Tools, changed func()) error {
	a.swapping.Lock()
	defer a.swapping.Unlock()

	a.mu.Lock()
	closed, joined := a.closed, a.joined
	a.mu.Unlock()
	if closed {
		return a.newNotRunningError()
	}
	if joined {
		if err := a.quiesce(ctx, true); err != nil {
			return err
		}
		defer func() {
			a.mu.Lock()
			a.toolsChanging = false
			a.mu.Unlock()
			a.endSwitching()
		}()
	}

	before := a.availableTools()
	a.toolsMu.Lock()
	previous := a.options.Tools
	a.options.Tools = tools
	a.toolsMu.Unlock()

	a.mu.Lock()
	conversation, speech := a.harness, a.sts
	a.mu.Unlock()
	var err error
	switch {
	case a.native() && speech != nil:
		// A native model has a harness only for the work it delegates.
		err = speech.SetTools(a.nativeTools(conversation != nil))
	case conversation != nil:
		err = conversation.SetTools(a.availableTools())
	}
	if err != nil {
		a.toolsMu.Lock()
		a.options.Tools = previous
		a.toolsMu.Unlock()
		return stack.Wrap(err)
	}
	a.lapseChangedApprovals(before, a.availableTools())
	// The notes are shown under their handles only while forget_memories is the router's own.
	a.renderNotes()
	changed()
	return nil
}

// lapseChangedApprovals lets go of the calls waiting for a caller's yes whose tool is no
// longer offered as it was when they were asked, as silence does: a yes to one would run the
// tool as it is now, for a call the caller was asked about as it was.
func (a *Agent) lapseChangedApprovals(before, after harness.Tools) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, waiting := range a.approvals {
		if !waiting.state.pending() {
			continue
		}
		was, _ := before.Lookup(waiting.call.Name)
		if now, offered := after.Lookup(waiting.call.Name); offered && reflect.DeepEqual(was, now) {
			continue
		}
		a.finishApprovalLocked(waiting, approvalStateLapsed)
	}
}

// tools is what the agent was given to offer, before availableTools drops what this call
// cannot carry out.
func (a *Agent) tools() harness.Tools {
	a.toolsMu.RLock()
	defer a.toolsMu.RUnlock()
	return a.options.Tools
}

// Native reports whether the session is held by one speech-to-speech model.
func (a *Agent) Native() bool { return a.native() }

// validate refuses a change this deployment or this kind of session cannot make.
func (a *Agent) validate(next Settings) error {
	if next.STSTarget != "" {
		if a.options.Text {
			return stack.Wrap(errors.New("agent: a text agent has no voice, so it cannot run a speech-to-speech model"))
		}
		if a.options.STS == nil {
			return stack.Wrap(errors.New("this deployment has no speech-to-speech models"))
		}
	} else {
		if a.options.LLM == nil {
			return stack.Wrap(errors.New("agent: an llm router is required"))
		}
		if !a.options.Text && (a.options.STT == nil || a.options.TTS == nil) {
			return stack.Wrap(errors.New("this deployment cannot run stt and tts models"))
		}
	}
	if next.SubagentTarget != "" && a.options.LLM == nil {
		return stack.Wrap(errors.New("agent: a subagent requires an llm router"))
	}
	return nil
}

// prepare opens what the change needs, closing everything it opened if any of it fails.
func (a *Agent) prepare(current, next Settings, native, restart bool) (*prepared, error) {
	if restart {
		if native {
			return a.openNative(next)
		}
		rebuilt, err := a.openCascade(next)
		if err != nil {
			return nil, err
		}
		// Only on a swap: joining a call already pays for the first turn, and a model that
		// was chosen once and works does not need proving again on every call.
		if err := answers(a.ctx, rebuilt.llm); err != nil {
			rebuilt.close()
			return nil, stack.Wrap(&CannotAnswerError{Target: next.LLMTarget, Err: err})
		}
		return rebuilt, nil
	}

	prep := &prepared{}
	var err error
	fail := func(failure error) (*prepared, error) {
		prep.close()
		return nil, stack.Wrap(failure)
	}
	if native {
		if next.STSTarget != current.STSTarget || next.Voice != current.Voice {
			if prep.sts, err = a.openSpeech(a.ctx, next, current.SubagentTarget != ""); err != nil {
				return fail(err)
			}
		}
	} else {
		// Checked before anything opens, so a move onto an stt or a tts that does not exist sends
		// nothing.
		if !a.options.Text && next.STTTarget != current.STTTarget {
			if next.STTTarget == "" {
				return fail(cannotStart(ModelSTT, routing.Refused(errors.New("the target must not be empty"))))
			}
			if err := CheckSTT(a.options.STT, next.STTTarget); err != nil {
				return fail(err)
			}
		}
		if !a.options.Text && next.TTSTarget != current.TTSTarget {
			if err := CheckTTS(a.options.TTS, next.TTSTarget); err != nil {
				return fail(err)
			}
		}
		if next.LLMTarget != current.LLMTarget || !slices.Equal(next.LLMFallbacks, current.LLMFallbacks) {
			if prep.llm, err = a.startLLM(next.LLMTarget, next.LLMFallbacks); err != nil {
				return fail(cannotStart("llm", err))
			}
			if err = answers(a.ctx, prep.llm); err != nil {
				return fail(&CannotAnswerError{Target: next.LLMTarget, Err: err})
			}
		}
		// A text session has no floor to control, so it never opens a flow controller.
		if !a.options.Text && next.controller() != current.controller() {
			if prep.controller, err = a.startLLM(next.controller(), nil); err != nil {
				return fail(cannotStart("floor_control", err))
			}
		}
		if !a.options.Text && (next.TTSTarget != current.TTSTarget || next.Voice != current.Voice) {
			if prep.tts, err = a.startVoice(next, nil); err != nil {
				return fail(cannotStart(ModelTTS, err))
			}
		}
		// A transcriber opens per participant on first hearing them, so the new target is
		// tried once here: a mistake is reported now rather than as a deaf agent later.
		if !a.options.Text && next.STTTarget != current.STTTarget {
			probe, err := a.startListener(next.STTTarget)
			if err != nil {
				return fail(cannotStart(ModelSTT, err))
			}
			_ = probe.Close()
		}
	}
	if next.SubagentTarget != "" && next.SubagentTarget != current.SubagentTarget {
		if prep.subagent, err = a.openSubagent(next.SubagentTarget)(a.ctx); err != nil {
			return fail(cannotStart("subagent", err))
		}
	}
	return prep, nil
}

// quiesce waits for a turn boundary: nothing being written, said or run on the caller's
// behalf. It then holds the floor, so no turn starts and no audio is taken in while the
// pipeline changes underneath. toolsDone also waits out a call answered as still running,
// which no longer holds up a turn but is still being run, and a native reply whose opening
// receiveSTS has seen and the consumer has not, and marks the tools changing under the same
// lock, so native calls are refused until SetTools is done.
func (a *Agent) quiesce(ctx context.Context, toolsDone bool) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return a.newNotRunningError()
		}
		// A session that ended mid-reply leaves the reply generating until recoverNative,
		// which waits for the swap this holds, replaces the session.
		if toolsDone && a.pipe != nil && a.pipe.speechEnded.Load() {
			a.mu.Unlock()
			return stack.Wrap(ErrSpeechEnded)
		}
		if a.turnPhaseLocked() == turnIdle && !a.playoutPaused && !a.hasUnifiedSpeculationLocked() &&
			len(a.streams) == 0 && len(a.generatingCancel) == 0 &&
			(!toolsDone || len(a.toolsRunning) == 0 && len(a.nativeResponses) == 0) {
			a.toolsChanging = toolsDone
			a.switching.Store(true)
			a.dropUpdateLocked()
			stale := a.takePrefetchesLocked()
			a.mu.Unlock()
			for _, spec := range stale {
				spec.drop()
			}
			return nil
		}
		a.mu.Unlock()

		select {
		case <-ticker.C:
		case <-ctx.Done():
			return stack.Wrap(ctx.Err())
		}
	}
}

// parkedTurn is a turn generate was asked for while a swap held the floor.
type parkedTurn struct {
	turn   harness.Turn
	screen string
}

// endSwitching lets go of the floor quiesce held and starts the turns that arrived meanwhile.
// Their callers already said they are being answered (Responding), so one left parked would
// never end. A turn taken back meanwhile was ended by the interruption that took it back.
func (a *Agent) endSwitching() {
	a.mu.Lock()
	// Cleared under the lock generate parks under, so no turn is parked after these are taken.
	a.switching.Store(false)
	parked := slices.DeleteFunc(a.parked, func(p parkedTurn) bool {
		_, abandoned := a.abandoned[p.turn.ID]
		return abandoned
	})
	a.parked = nil
	for i := range parked {
		// The swap may have changed the voice, and with it how a reply is to be written.
		parked[i].turn.Instructions = a.prompted()
	}
	a.mu.Unlock()
	for _, p := range parked {
		// generate ends a turn it cannot start, as cut off. Reported as an llm failure as well,
		// the session would fail every turn still open with it.
		if err := a.generate(p.turn, p.screen); err != nil {
			a.logger.Warn("a turn that waited for the models to change could not be started", "turn", p.turn.ID, "error", err)
		}
	}
}

// swapCascade moves a running cascade onto the sessions prepared for it, in place.
func (a *Agent) swapCascade(current, next Settings, prep *prepared) []error {
	a.mu.Lock()
	replacedLLM, replacedTTS := a.llm, a.tts
	if prep.llm != nil {
		a.llm = prep.llm
	}
	if prep.tts != nil {
		a.tts = prep.tts
		a.voicePrompt = prep.tts.Prompt()
		a.performs = prep.tts.Performs()
	}
	var listeners []*sttrouter.Session
	if next.STTTarget != current.STTTarget {
		for _, listener := range a.listeners {
			listeners = append(listeners, listener)
		}
		a.listeners = map[string]*sttrouter.Session{}
		a.voices = map[string]string{}
	}
	model, conversation, p := a.llm, a.harness, a.pipe
	a.mu.Unlock()

	if prep.llm != nil || prep.controller != nil {
		conversation.SetModel(model, prep.controller)
	}
	var failures []error
	if prep.tts != nil {
		p.running.Add(1)
		goroutine.Go(a.ctx, func() { a.consumeTTS(p, prep.tts) })
		if err := replacedTTS.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close tts: %w", err))
		}
	}
	if prep.llm != nil {
		if err := replacedLLM.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close llm: %w", err))
		}
	}
	for _, listener := range listeners {
		if err := listener.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close stt: %w", err))
		}
	}
	return failures
}

// swapDelegation moves delegated work onto the prepared subagent and new overwrites.
// Tasks already running finish on the model they started on.
func (a *Agent) swapDelegation(next Settings, prep *prepared) {
	a.mu.Lock()
	conversation := a.harness
	a.mu.Unlock()
	if conversation == nil {
		return
	}
	if prep.subagent != nil {
		subagent := prep.subagent
		conversation.SetSubagent(func(context.Context) (*llmrouter.Session, error) { return subagent, nil })
	}
	conversation.SetOverwrites(next.Overwrites)
}

// startCascade runs a cascade on the sessions opened for it.
func (a *Agent) startCascade(prep *prepared) {
	p := newPipeline(a.ctx, false)
	replies := make(chan llm.Event, replyBuffer)
	drained := make(chan struct{})
	a.mu.Lock()
	a.pipe = p
	a.llm, a.harness, a.tts = prep.llm, prep.harness, prep.tts
	a.replies = replies
	a.harnessDrained = drained
	a.voicePrompt, a.performs = "", false
	if prep.tts != nil {
		// What the voice wants said about it is read once, here, rather than on every
		// turn: instructions() is called under the lock this session was opened outside of.
		a.voicePrompt = prep.tts.Prompt()
		a.performs = prep.tts.Performs()
	}
	a.mu.Unlock()
	a.nativeMode.Store(false)

	a.running.Add(1)
	goroutine.Go(a.ctx, func() { a.consumeHarness(prep.harness, drained) })
	p.running.Add(1)
	p.replying.Add(1)
	goroutine.Go(a.ctx, func() { a.consumeLLM(p, replies) })
	// The other three all begin at a microphone or end at a speaker, so a conversation
	// held in writing runs none of them.
	if !a.options.Text {
		p.running.Add(3)
		goroutine.Go(a.ctx, func() { a.consumeTTS(p, prep.tts) })
		goroutine.Go(a.ctx, func() { a.consumeCadence(p) })
		goroutine.Go(a.ctx, func() { a.consumePresence(p) })
	}
}

// startNative runs a speech-to-speech model on the session opened for it. A prepared
// harness replaces the one the agent had; without one, the agent keeps its own.
func (a *Agent) startNative(prep *prepared) {
	p := newPipeline(a.ctx, true)
	// The cascade's flow controller went with it, if the session was on one.
	a.converse.Unruled()
	var drained chan struct{}
	a.mu.Lock()
	a.pipe = p
	a.sts = prep.sts
	a.forgetUtterancesLocked()
	if prep.harness != nil {
		drained = make(chan struct{})
		a.harness, a.harnessDrained = prep.harness, drained
	}
	if a.arrivals == nil {
		a.arrivals = map[string]struct{}{}
	}
	a.voicePrompt, a.performs = "", false
	a.nativeListening, a.nativeAwaiting = false, false
	// A key turn sent to the old session is lost with it. Keys must not wait for its reply.
	a.nativeKeysAsked = false
	// The new session heard none of the old one's stops, so it owes no answer to one, and
	// has opened no reply.
	a.nativeAnswerDue = false
	a.nativeResponses = nil
	a.mu.Unlock()
	a.nativeMode.Store(true)

	if drained != nil {
		a.running.Add(1)
		goroutine.Go(a.ctx, func() { a.consumeHarness(prep.harness, drained) })
	}
	events := make(chan sts.Event, sts.EmitterBuffer)
	source := prep.sts.Events()
	p.running.Add(3)
	goroutine.Go(a.ctx, func() { a.receiveSTS(p, source, events) })
	goroutine.Go(a.ctx, func() { a.consumeSTS(p, prep.sts, events) })
	goroutine.Go(a.ctx, func() { a.consumeNativePresence(p) })
}

// stopPipeline closes the running pipeline's sessions and waits for its goroutines. The
// harness survives when kept, and the call is never left.
func (a *Agent) stopPipeline(keepHarness bool) []error {
	p, failures := a.releasePipeline(keepHarness)
	if p != nil {
		p.replying.Wait()
	}
	a.mu.Lock()
	if !keepHarness {
		a.harness, a.harnessDrained = nil, nil
	}
	a.llm, a.tts, a.sts, a.replies, a.pipe = nil, nil, nil, nil, nil
	// Clear cascade voiced state so a later swap to native does not mistake a finished cascade
	// turn for active audio and suppress late cut drops.
	a.voiced, a.voicedAt, a.voicedPausedAt = "", time.Time{}, 0
	a.mu.Unlock()
	if p != nil {
		p.running.Wait()
	}
	return failures
}

// releasePipeline cancels the running pipeline and closes its sessions, in the order that
// lets each of its goroutines run out of work. It does not wait for them.
func (a *Agent) releasePipeline(keepHarness bool) (*pipeline, []error) {
	a.dropSpeculations()
	a.mu.Lock()
	closing := a.closed
	p := a.pipe
	listeners := make([]*sttrouter.Session, 0, len(a.listeners))
	for _, listener := range a.listeners {
		listeners = append(listeners, listener)
	}
	a.listeners = map[string]*sttrouter.Session{}
	conversation, drained := a.harness, a.harnessDrained
	model, voice, speech, replies := a.llm, a.tts, a.sts, a.replies
	a.mu.Unlock()

	if p != nil {
		p.cancel()
	}
	var failures []error
	for _, listener := range listeners {
		if err := listener.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close stt: %w", err))
		}
	}
	// The harness goes before the model: it owns the subagent, and abandoning work
	// nobody will hear is the last useful thing either of them does. Its consumer is
	// waited on here rather than at the end, so what it abandoned is still reported: the
	// events channel is about to close. If the caller stopped draining Agent.Events(),
	// closing the emitter unblocks the consumer so shutdown does not deadlock.
	if !keepHarness && conversation != nil {
		if err := conversation.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close harness: %w", err))
		}
		if drained != nil {
			a.waitBeforeEmitterClose(closing, drained)
		}
	}
	// Closing the model abandons every reply still being generated, which is what lets the
	// goroutine draining each one reach the end of its stream. Only once they have all
	// stopped can the channel they share close, and only then does the speaking goroutine
	// run out of work.
	if model != nil {
		if err := model.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close llm: %w", err))
		}
	}
	if closing {
		pumpsDone := make(chan struct{})
		goroutine.Go(a.ctx, func() {
			a.pumps.Wait()
			close(pumpsDone)
		})
		a.waitBeforeEmitterClose(true, pumpsDone)
	} else {
		a.pumps.Wait()
	}
	if replies != nil {
		close(replies)
	}
	if voice != nil {
		if err := voice.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close tts: %w", err))
		}
	}
	// Closing the native session ends its event stream, which is what lets its consumer
	// run out of work.
	if speech != nil {
		if err := speech.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close sts: %w", err))
		}
	}
	return p, failures
}

// openCascade opens the conversation model, the flow controller, the harness and the
// voice a cascade runs on. A text cascade opens only the model and the harness.
func (a *Agent) openCascade(s Settings) (*prepared, error) {
	// The stt and the tts are refused before anything opens. A missing or batch-only stt would fail on every
	// frame. A missing tts would fail only after the model and the harness had opened.
	if !a.options.Text {
		// An empty stt target passes CheckSTTStart because config and spec checks leave it to the
		// router's default, so openCascade refuses it here rather than leaving the agent deaf.
		if s.STTTarget == "" {
			return nil, stack.Wrap(cannotStart(ModelSTT, routing.Refused(errors.New("the target must not be empty"))))
		}
		if err := CheckSTTStart(a.options.STT, s.STTTarget); err != nil {
			return nil, err
		}
		if err := CheckTTS(a.options.TTS, s.TTSTarget); err != nil {
			return nil, err
		}
	}
	prep := &prepared{}
	var err error
	if prep.llm, err = a.startLLM(s.LLMTarget, s.LLMFallbacks); err != nil {
		return nil, stack.Wrap(cannotStart("llm", err))
	}
	// Flow decisions use their own fast-model session so deciding whether speech is
	// complete never competes with the reply being streamed to the voice. It routes to a
	// non-thinking model of its own, since a decision this small has nothing to think about
	// and thinking would only add latency to every turn the caller waits through.
	//
	// A conversation held in writing has no floor: nothing is transcribed, so nothing is
	// ever put to the flow controller or the judge. Neither is opened for one, or a
	// deployment whose only model is the caller's own would refuse every text session for
	// want of a hosted vendor's key it would never use.
	var judge harness.Judge
	if !a.options.Text {
		if a.options.Judge != nil && a.options.JudgeTarget != "" {
			if judge, err = a.options.Judge.Start(a.ctx, decisionrouter.Request{
				CustomerID: a.options.CustomerID,
				AgentID:    a.options.AgentID,
				CallID:     a.options.CallID,
				Region:     a.options.Region,
				Tags:       a.options.Tags,
				Target:     a.options.JudgeTarget,
			}); err != nil {
				prep.close()
				return nil, stack.Wrap(fmt.Errorf("agent: start flow judge: %w", err))
			}
		} else if prep.controller, err = a.startLLM(s.controller(), nil); err != nil {
			prep.close()
			return nil, stack.Wrap(cannotStart("floor_control", err))
		}
	}
	prep.harness, err = harness.New(harness.Options{
		Text:         a.options.Text,
		Model:        prep.llm,
		Controller:   prep.controller,
		Judge:        judge,
		Hearer:       a.audioFloor.acting(),
		OpenSubagent: a.openSubagent(s.SubagentTarget),
		Capture:      a.captureVideo,
		Skills:       a.options.Skills,
		Tools:        a.availableTools(),
		Sandbox:      a.options.Sandbox,
		Publish:      a.options.Publish,
		Lookup:       a.subagentLookup(),
		Search:       a.subagentSearch(),
		Tasks:        a.options.Tasks,
		MaxTokens:    a.options.MaxTokens,
		Overwrites:   s.Overwrites,
		CacheKey:     a.options.ConfigID,
		OnModelCall:  func(timing llm.CallTiming) { a.emitter.Send(ModelCall{CallTiming: timing}) },
		Logger:       a.logger,
		Call:         a.ctx,
	})
	if err != nil {
		prep.harness = nil
		prep.close()
		return nil, err
	}
	if !a.options.Text {
		if prep.tts, err = a.startVoice(s, nil); err != nil {
			prep.close()
			return nil, stack.Wrap(cannotStart(ModelTTS, err))
		}
	}
	return prep, nil
}

// openNative opens the speech-to-speech model a native agent runs on, and the harness its
// delegated work runs in when it has a subagent.
func (a *Agent) openNative(s Settings) (*prepared, error) {
	prep := &prepared{}
	if subagent := a.openSubagent(s.SubagentTarget); subagent != nil {
		var err error
		prep.harness, err = harness.New(harness.Options{
			OpenSubagent: subagent, Capture: a.captureVideo, Skills: a.options.Skills,
			Sandbox: a.options.Sandbox, Publish: a.options.Publish, Tasks: a.options.Tasks, Logger: a.logger, Call: a.ctx,
			Lookup: a.subagentLookup(), Search: a.subagentSearch(),
			OnModelCall: func(timing llm.CallTiming) { a.emitter.Send(ModelCall{CallTiming: timing}) },
		})
		if err != nil {
			return nil, err
		}
	}
	var err error
	if prep.sts, err = a.openSpeech(a.ctx, s, prep.harness != nil); err != nil {
		prep.close()
		return nil, err
	}
	return prep, nil
}

// openSpeech opens a speech-to-speech session told everything it needs to carry on the
// conversation, the conversation so far included.
//
// Both transcripts are asked for, and asked for as terms: what the caller said and what
// the model said back are what the history, the chat log, the review and memory are all
// built on, so a model that cannot write them down is not a candidate.
func (a *Agent) openSpeech(ctx context.Context, s Settings, delegating bool, failed ...string) (*stsrouter.Session, error) {
	tools := a.nativeTools(delegating)
	a.mu.Lock()
	instructions := a.nativeInstructions(delegating) + transcript(a.history, a.nativeCalls)
	a.mu.Unlock()

	on := true
	session, err := a.options.STS.Start(routing.WithAttribution(ctx, a.options.Attribution), stsrouter.Request{
		CustomerID:    a.options.CustomerID,
		Caller:        a.options.Caller,
		AgentID:       a.options.AgentID,
		CallID:        a.options.CallID,
		Region:        a.options.Region,
		Tags:          a.options.Tags,
		Target:        s.STSTarget,
		LanguageHints: a.options.LanguageHints,
		Failed:        failed,
		Tools:         tools,
		Options: options.STS{
			Instructions:     instructions,
			Voice:            s.Voice,
			InputTranscript:  &on,
			OutputTranscript: &on,
			// It answers in place of the llm, so it meets what the llm has to.
			DataPolicy: a.options.LLMDataPolicy,
		},
	})
	if err != nil {
		return nil, stack.Wrap(cannotStart("sts", err))
	}
	return session, nil
}

// llmRequest builds a policy-aware LLM request carrying this agent's region and data rules.
func (a *Agent) llmRequest(target string) llmrouter.Request {
	return llmrouter.ForAgent(a.options.CustomerID, a.options.Region, a.options.LLMDataPolicy, target).
		WithCaller(a.options.Caller).
		WithAgent(a.options.AgentID).
		WithCall(a.options.CallID).
		WithTags(a.options.Tags).
		WithLanguageHints(a.options.LanguageHints)
}

// startLLM opens a session on target, or on target and then each of fallbacks in order: a
// priority list, so a response target fails, or is late to start, is asked of the next.
func (a *Agent) startLLM(target string, fallbacks []string) (*llmrouter.Session, error) {
	var providers []string
	if len(fallbacks) > 0 {
		providers = append([]string{target}, fallbacks...)
	}
	return a.options.LLM.Start(a.ctx, a.llmRequest(target).WithProviders(providers))
}

// CannotAnswerError is the error when the new LLM of a running session fails the test request.
// A caller can change the LLM of a running session. Before the agent uses the new LLM, the
// agent sends one test request to it.
type CannotAnswerError struct {
	Target string // The LLM target, for example "openai/gpt-4.1".
	Err    error  // The error from the model.
}

func (e *CannotAnswerError) Error() string {
	return fmt.Sprintf("agent: %s cannot answer: %v", e.Target, e.Err)
}

func (e *CannotAnswerError) Unwrap() error { return e.Err }

// answers asks the model for one token, so a model that cannot answer is refused while the
// caller can still be told rather than on the next turn.
//
// Opening a session proves only that the target routes somewhere: nothing is sent, so a
// deployment whose key is rejected passes and the agent then goes quiet mid-call, which is
// the one failure nobody in the call can see. A word of one model's cheapest output is
// worth not finding out that way.
func answers(ctx context.Context, session *llmrouter.Session) error {
	stream, err := session.Create(ctx, llm.ResponseParams{
		Instructions:    "Reply with the word ok.",
		Input:           []llm.Message{{Role: llm.User, Content: "ok"}},
		MaxOutputTokens: 16,
	})
	if err != nil {
		return err
	}
	defer stream.Close()
	for stream.Next() {
	}
	return stream.Err()
}

func (a *Agent) startVoice(s Settings, failed []string) (*ttsrouter.Session, error) {
	return a.options.TTS.Start(a.ctx, ttsrouter.Request{
		CustomerID:    a.options.CustomerID,
		AgentID:       a.options.AgentID,
		CallID:        a.options.CallID,
		Region:        a.options.Region,
		Tags:          a.options.Tags,
		Target:        s.TTSTarget,
		LanguageHints: a.options.LanguageHints,
		Voice:         s.Voice,
		Failed:        failed,
	})
}

// maxLostVoices is how many voices a call may lose before the agent stops replacing them:
// past it, every voice there is has failed, and opening another is only more of the same.
const maxLostVoices = 3

// loseVoice is what follows a voice going for good. Whatever it was saying will never
// finish, and an agent still counted as talking hears everything the caller says next as
// talking over it, so that is let go of first. Then another voice is opened for the rest
// of the call, with the one that went tried last. It returns the turn the voice that
// replaces this one says again, empty when there is none.
func (a *Agent) loseVoice(p *pipeline, lost *ttsrouter.Session) string {
	a.mu.Lock()
	if a.pipe != p || a.tts != lost {
		a.mu.Unlock()
		return ""
	}
	a.utterances = 0
	// What a reply cut off with the voice had been heard of, and what it had been sent,
	// before it is forgotten.
	var cutShort cutShort
	var unsaid []unsaidUtterance
	if lost == a.tts && a.speakingTurn != "" {
		cutShort = a.cutShortLocked(a.speakingTurn, time.Now())
		unsaid = a.unsaidLocked(a.speakingTurn, lost.Streaming())
	}
	// A reply held for a lone greeting is dropped, as a greeting over one held for a lost
	// voice drops it: the voice replacing this one would say it while the greeting may still
	// grow into more.
	greeted, greeter := "", ""
	if a.heldLocked(a.speakingTurn) && a.held.greeting && a.unheard.turnID == a.speakingTurn {
		greeted, greeter = a.speakingTurn, a.unheard.participant
	}
	// A voice that replaced a lost one and was lost too may not have been sent all of the
	// reply yet: what it had still to be sent comes after what it was.
	if a.heldLocked(a.speakingTurn) {
		unsaid = append(unsaid, a.held.unsaid...)
	}
	a.held = nil
	a.stopReleasingLocked()
	// None of it is counted any more: the count starts again from nothing.
	for i := range unsaid {
		unsaid[i].counted = false
	}
	outstanding := a.speakingTurn != "" && a.audioOutstandingLocked(a.speakingTurn)
	// What the lost voice was saying will not be heard from it.
	a.forgetUtterancesLocked()
	replace := !a.closed && !a.switching.Load() &&
		len(a.lostVoices) < maxLostVoices
	if replace {
		a.recoveringVoice = lost
		a.lostVoices = append(a.lostVoices, lost.Provider()+"/"+lost.Model())
	}
	settings, failed := a.settingsLocked(), slices.Clone(a.lostVoices)
	// Whatever the voice had been given all of is over with it: a greeting, a check-in, or a
	// reply the model has finished writing. Each is reported cut off like a reply talked
	// over, since a transcript otherwise keeps it as still being said until the call ends,
	// and what was handed to it is owed to the caller again. What the edge already had
	// plays out. A reply the model is still writing goes on in the voice that replaces
	// this one, so it is left to finish, and a murmur was never a reply.
	//
	// A reply or a line none of whose sound went out is not over: the caller heard nothing
	// of it, so the voice that replaces this one says it, as a provider refusing the agent's
	// voice on its first word otherwise leaves them waiting in silence for an answer, or
	// with no greeting at all. What is written of a reply while that voice opens is held for
	// it too: sent to the lost one, it would never be heard.
	cut, again := "", ""
	if lost == a.tts && a.speakingTurn != "" && !a.murmurLocked(a.speakingTurn) && greeted == "" {
		resaid := replace && a.voiced != a.speakingTurn && len(unsaid) > 0
		if resaid {
			again = a.speakingTurn
		}
		if resaid || replace && a.generating {
			a.held = &heldReply{turnID: a.speakingTurn, written: !a.generating, lostAt: time.Now()}
			if resaid {
				a.held.unsaid = unsaid
			}
		} else if !a.generating {
			// What the edge already queued plays out, so losing an idle voice after TTS
			// finished cleanly (or after a silent tool-only turn) cuts nothing off unless
			// utterances were still unsaid or TTS itself terminated interrupted.
			if len(unsaid) > 0 || a.cutByVoice {
				cut = a.speakingTurn
				a.markAbandonedLocked(cut)
			}
			a.speakingTurn = ""
			a.saying = ""
			a.cutByVoice = false
		}
	}
	held, current := a.held, a.harness
	a.mu.Unlock()
	if greeted != "" {
		a.converse.wentOnUnheard(greeter)
		a.dropUnheard(stt.Participant{ID: greeter}, greeted, interruption{cause: causeUnheard}, true)
	}
	if cut != "" {
		a.resumePlayout()
		a.lostWith(cut, current, outstanding, cutShort)
	}
	if !replace {
		return ""
	}

	// The new voice is consumed under this pipeline like the one it replaces, so it is
	// counted before this one's consumer can return.
	p.running.Add(1)
	goroutine.Go(a.ctx, func() {
		next, err := a.startVoice(settings, failed)
		if err != nil {
			a.mu.Lock()
			if a.recoveringVoice == lost {
				a.recoveringVoice = nil
			}
			a.mu.Unlock()
			a.unsay(held)
			p.running.Done()
			a.fail(fmt.Errorf("agent: replace the lost voice: %w", err), "tts")
			return
		}
		a.mu.Lock()
		if a.closed || a.pipe != p || a.tts != lost {
			if a.recoveringVoice == lost {
				a.recoveringVoice = nil
			}
			a.mu.Unlock()
			a.unsay(held)
			_ = next.Close()
			p.running.Done()
			return
		}
		a.tts = next
		a.voicePrompt = next.Prompt()
		a.performs = next.Performs()
		a.mu.Unlock()
		a.logger.Warn("the voice was lost, speaking in another",
			"lost", failed[len(failed)-1], "provider", next.Provider(), "model", next.Model())
		// A voice reopened on the same instance, all a target with one voice has, moved off
		// nothing.
		if moved := next.Config(); moved.Name() != lost.Config().Name() || moved.BYOK != lost.Config().BYOK {
			routing.CountHandover(routing.TTS, lost.Config(), nil)
		}
		// A provider may take its close timeout to close (ElevenLabs waits up to 2 s for its
		// server to close the socket), and the reply held for the caller does not wait on it.
		// The pipeline counts the close, so stopping it or closing the agent waits for it.
		p.running.Add(1)
		goroutine.Go(a.ctx, func() {
			defer p.running.Done()
			if err := lost.Close(); err != nil {
				a.logger.Debug("closing the lost voice", "error", err)
			}
		})
		// Start draining before releasing the recovery barrier. The queued answer may
		// synthesize as soon as it is admitted, and a new voice can fail immediately.
		goroutine.Go(a.ctx, func() { a.consumeTTS(p, next) })
		a.mu.Lock()
		recovered := a.recoveringVoice == lost && a.pipe == p && a.tts == next
		if recovered {
			a.recoveringVoice = nil
		}
		// Counted as being said under the same lock, so nothing finds the agent quiet
		// between the recovery ending and the reply going to the new voice.
		resay := recovered && held != nil && a.held == held && a.owedLocked(held.turnID) &&
			!a.talkedOverLocked(held)
		if resay {
			for i := range held.unsaid {
				if held.unsaid[i].counts && !held.unsaid[i].counted {
					a.utterances++
					held.unsaid[i].counted = true
				}
			}
		}
		a.mu.Unlock()
		if resay {
			a.sayAgain(next, held)
		} else {
			a.unsay(held)
		}
		if recovered {
			a.respondQueued()
		}
	})
	return again
}

// murmurLocked reports whether turnID is a murmur. A check-in goes out under a murmur's
// prefix when the agent is not acting on chorus-asr, but unlike a murmur it is a line the
// agent kept in its history: lost with its voice, it is a line like the greeting.
// Agent.mu must be held.
func (a *Agent) murmurLocked(turnID string) bool {
	return strings.HasPrefix(turnID, backchannelPrefix) && a.keptReply != turnID
}

// talkedOverLocked reports whether a check-in held for the next voice was overtaken by the
// caller: they said more than a murmur (takesFloor, the rule overlap holds a reply to) after
// its voice was lost. A reply they talk over is abandoned, which lets go of it, but talking is
// no interruption of a line under a murmur's prefix, so the next voice would say it over them.
// Agent.mu must be held.
func (a *Agent) talkedOverLocked(held *heldReply) bool {
	return strings.HasPrefix(held.turnID, backchannelPrefix) && a.talkedAt.After(held.lostAt)
}

// lostWith reports a reply the voice was lost under as cut off, and owes the caller again
// what it was handed when some of it was never heard.
func (a *Agent) lostWith(turnID string, current *harness.Harness, outstanding bool, cut cutShort) {
	if current != nil && outstanding {
		current.Release(turnID)
	}
	a.interrupted(turnID, stt.Participant{}, interruption{cause: causeVoiceLost})
	a.emitter.Send(cut.cut(Interrupted{TurnID: turnID}))
}

// owedLocked reports whether a reply a lost voice left unsaid is still the one the agent
// is on: the caller talking over it in the meantime abandoned it, which let go of it.
// Agent.mu must be held.
func (a *Agent) owedLocked(turnID string) bool {
	return turnID != "" && a.speakingTurn == turnID
}

// sayAgain has the voice that replaced a lost one say what the lost one was sent of a
// reply none of which was heard, each utterance under its own synthesis as before, so the
// turn is told it was spoken once each has finished. The utterances are already counted.
// It stops once the caller has taken the floor, this voice is lost too, a settings swap
// replaced it or the call ended: what is sent after is billed and never heard.
func (a *Agent) sayAgain(voice *ttsrouter.Session, held *heldReply) {
	a.mu.Lock()
	performs := a.performs
	a.mu.Unlock()
	streaming := voice.Streaming()
	first := true
	for {
		a.mu.Lock()
		if a.held != held {
			// Lost too, this voice handed what is left to the one that replaces it: every
			// voice lost lets go of what was held for the one before.
			a.mu.Unlock()
			return
		}
		if len(held.unsaid) == 0 || !a.owedLocked(held.turnID) || a.tts != voice || a.closed {
			a.unsentLocked(held)
			a.held = nil
			a.stopReleasingLocked()
			a.mu.Unlock()
			return
		}
		heard := held.unsaid[0]
		held.unsaid = held.unsaid[1:]
		text := heard.text
		// The lost voice may have acted directions this one would read out.
		if !performs {
			text = tts.Unperformed(text)
		}
		// A mid-reply failover starts a fresh utterance on the replacement voice, so drop
		// any separating space that was prepended to continue the lost voice's sentence.
		if first && strings.TrimSpace(text) != "" {
			text = strings.TrimLeft(text, " ")
			first = false
		}
		if !streaming {
			var send bool
			text, send = a.coalesceUnsaidLocked(held, &heard, text, performs)
			if !send {
				a.mu.Unlock()
				continue
			}
		}
		// Kept with the taking, so a voice lost while it is being sent hands it over too. A
		// request that only ends the utterance has nothing to keep.
		if text != "" {
			a.sendingLocked(held.turnID, heard.synthesisID, text, heard.message)
			if held.greeting {
				a.turns.released(held.turnID, time.Now())
			}
			a.turns.voiced(held.turnID)
		}
		a.mu.Unlock()
		err := voice.Synthesize(tts.Request{ID: heard.synthesisID, Text: text, Final: heard.final})
		if err == nil {
			continue
		}
		a.mu.Lock()
		mine := a.held == held
		// More of an utterance refused for money leaves one this voice is saying, which settles
		// only once it is told that is all.
		finish := refusedMoney(err) && !heard.counts && slices.ContainsFunc(held.unsaid, func(unsaid unsaidUtterance) bool {
			return unsaid.final
		})
		if mine {
			// Refused, it is never said, and neither is what comes after it.
			held.unsaid = append(held.unsaid, heard)
			a.unsentLocked(held)
		}
		a.mu.Unlock()
		// Lost meanwhile, the voice refused it as a lost one: the next voice says it.
		if mine {
			if finish {
				err = errors.Join(err, voice.Synthesize(tts.Request{ID: heard.synthesisID, Final: true}))
			}
			a.takeUtterance(heard.synthesisID)
			a.unsay(held)
			if !errors.Is(err, ttsrouter.ErrInterrupted) {
				a.fail(err, "tts")
			}
		}
		return
	}
}

// coalesceUnsaidLocked merges consecutive queued chunks of heard's synthesis into one
// Final: true request for a non-streaming fallback voice (which runs through tts.InOrder and
// waits for Final: true while closeUtterance skips non-streaming voices), keeping a.utterances
// balanced. Reports whether the resulting request has speakable text to send.
// Agent.mu must be held.
func (a *Agent) coalesceUnsaidLocked(held *heldReply, heard *unsaidUtterance, text string, performs bool) (string, bool) {
	for len(held.unsaid) > 0 && held.unsaid[0].synthesisID == heard.synthesisID {
		next := held.unsaid[0]
		held.unsaid = held.unsaid[1:]
		nextText := next.text
		if !performs {
			nextText = tts.Unperformed(nextText)
		}
		if trimmed := strings.TrimSpace(nextText); trimmed != "" {
			if text != "" {
				text = strings.TrimRight(text, " ") + " " + trimmed
			} else {
				text = nextText
			}
		}
		heard.message.End = max(heard.message.End, next.message.End)
		if next.counted {
			if heard.counted {
				a.utterances = max(0, a.utterances-1)
			} else {
				heard.counted = true
			}
		}
		heard.counts = heard.counts || next.counts
	}
	if strings.TrimSpace(text) == "" {
		if heard.counted {
			a.utterances = max(0, a.utterances-1)
		}
		return "", false
	}
	heard.final = true
	if !heard.counted {
		// Sending an uncounted tail chunk as its own Final: true synthesis produces
		// its own SynthesisComplete, so count it to keep a.utterances balanced.
		a.utterances++
		heard.counts = true
		heard.counted = true
	}
	return text, true
}

// unsentLocked lets go of what of a held reply will not be sent: counted as being said, it
// would never finish. Agent.mu must be held.
func (a *Agent) unsentLocked(held *heldReply) {
	for _, unsent := range held.unsaid {
		if unsent.counted {
			a.utterances = max(0, a.utterances-1)
		}
	}
	held.unsaid = nil
}

// unsay reports a reply a lost voice left unsaid cut off once no other voice will say it,
// as loseVoice does one it cannot hand over: no voice replaced the lost one, or the voice
// that did refused it. One the caller took the floor from first, or that a voice lost
// later took with it, is not cut off here.
func (a *Agent) unsay(held *heldReply) {
	if held == nil {
		return
	}
	a.mu.Lock()
	mine := a.held == held
	// A reply still being written when its voice went goes on as before: what is written
	// after goes to the voice there is.
	owed := mine && held.written && a.owedLocked(held.turnID)
	if mine {
		a.unsentLocked(held)
		a.held = nil
		a.stopReleasingLocked()
	}
	if owed {
		a.markAbandonedLocked(held.turnID)
		a.speakingTurn = ""
		a.saying = ""
	}
	current := a.harness
	a.mu.Unlock()
	if owed {
		a.resumePlayout()
		a.lostWith(held.turnID, current, true, cutShort{})
	}
}

// ModelSTT and ModelTTS are the two values of UnknownModelError.Model: the session fields that name a speech model.
const (
	ModelSTT = "stt"
	ModelTTS = "tts"
)

// UnknownModelError is a transcriber or a voice refused before it opens, since its target names
// no model or shortcut of this deployment. Model is ModelSTT or ModelTTS. It wraps the
// routing.UnknownTargetError that says which target.
type UnknownModelError struct {
	Model string
	error
}

func (e *UnknownModelError) Unwrap() error { return e.error }

// CheckSTT refuses a transcriber target that names no model or shortcut of this deployment,
// with an UnknownModelError. An empty target passes, since the router picks one for it.
func CheckSTT(router *sttrouter.Router, target string) error {
	return checkTarget(ModelSTT, router.Config(), target)
}

// CheckTTS refuses a voice target that names no model or shortcut of this deployment, as
// CheckSTT does for a transcriber.
func CheckTTS(router *ttsrouter.Router, target string) error {
	return checkTarget(ModelTTS, router.Config(), target)
}

func checkTarget(model string, config routing.ModalityConfig, target string) error {
	if err := config.CheckTarget(target); err != nil {
		return stack.Wrap(&UnknownModelError{Model: model, error: cannotStart(model, err)})
	}
	return nil
}

// CheckSTTStart refuses a transcriber that could never start: a target that names no model or
// shortcut of this deployment (CheckSTT), or one that serves only recordings. A voice start
// refuses it once, as openCascade does, so a caller can check it before it rings anyone.
func CheckSTTStart(router *sttrouter.Router, target string) error {
	if err := CheckSTT(router, target); err != nil {
		return err
	}
	if err := router.Live(sttrouter.Request{Target: target}); err != nil {
		return stack.Wrap(cannotStart(ModelSTT, err))
	}
	return nil
}

// cannotStart wraps the error from the start of the model that the session field model selects,
// for example "stt". If the error was a refusal of the request, cannotStart marks it as a refusal
// again. The text that the caller reads (session.CallerText) then starts with this message and
// has the name of the model.
func cannotStart(model string, err error) error {
	err = fmt.Errorf("the %s model of the session cannot start: %w", model, err)
	if errors.Is(err, routing.ErrRequest) {
		return marked{err, routing.ErrRequest}
	}
	return err
}

func (a *Agent) startListener(target string) (*sttrouter.Session, error) {
	return a.options.STT.Start(a.ctx, sttrouter.Request{
		CustomerID:    a.options.CustomerID,
		AgentID:       a.options.AgentID,
		CallID:        a.options.CallID,
		Region:        a.options.Region,
		Tags:          a.options.Tags,
		Target:        target,
		LanguageHints: a.options.LanguageHints,
		Keyterms:      a.options.Keyterms,
	})
}

func (a *Agent) settingsLocked() Settings {
	return Settings{
		LLMTarget:        a.options.LLMTarget,
		LLMFallbacks:     a.options.LLMFallbacks,
		ControllerTarget: a.options.ControllerTarget,
		STTTarget:        a.options.STTTarget,
		TTSTarget:        a.options.TTSTarget,
		STSTarget:        a.options.STSTarget,
		SubagentTarget:   a.options.SubagentTarget,
		Voice:            a.options.Voice,
		Overwrites:       a.options.Overwrites,
	}
}

// modelsChanged reports what the session runs on now.
func (a *Agent) modelsChanged() ModelsChanged {
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := ModelsChanged{At: time.Now(), Native: a.pipe != nil && a.pipe.native, Voice: a.options.Voice}
	if a.llm != nil {
		changed.LLM = a.llm.Provider() + "/" + a.llm.Model()
	}
	if a.tts != nil {
		changed.TTS = a.tts.Provider() + "/" + a.tts.Model()
		if voice := a.tts.Voice(); voice != "" {
			changed.Voice = voice
		}
	}
	if a.sts != nil {
		changed.STS = a.sts.Provider() + "/" + a.sts.Model()
		if voice := a.sts.Voice(); voice != "" {
			changed.Voice = voice
		}
	}
	if !changed.Native && !a.options.Text {
		changed.STT = a.options.STTTarget
	}
	if a.harness != nil {
		if subagent := a.harness.Subagent(); subagent != nil {
			changed.Subagent = subagent.Provider() + "/" + subagent.Model()
		} else {
			changed.Subagent = a.options.SubagentTarget
		}
	}
	return changed
}

const (
	// transcriptMessages and transcriptChars cap the conversation a speech-to-speech model
	// is told about when it takes over, keeping the newest.
	transcriptMessages = 40
	transcriptChars    = 8000
)

// transcript renders the conversation so far for a speech-to-speech model taking over
// mid-call. Such a model takes no history, only instructions, so this is how it knows
// what it is continuing. Empty when nothing has been said yet.
func transcript(history []llm.Message, calls map[string]llm.ToolCall) string {
	var lines []string
	length := 0
	for i := len(history) - 1; i >= 0 && len(lines) < transcriptMessages; i-- {
		message := history[i]
		text := strings.TrimSpace(llm.TextOf(message.Parts))
		if text == "" {
			text = strings.TrimSpace(message.Content)
		}
		var speaker string
		switch message.Role {
		case llm.User:
			speaker = "Caller"
			if message.Speaker != "" {
				speaker = message.Speaker
			}
		case llm.Assistant:
			speaker = "You"
		case llm.ToolResult:
			call, ok := calls[message.ToolCallID]
			if !ok || strings.HasPrefix(text, stillRunning) {
				continue
			}
			speaker = fmt.Sprintf("Completed tool %s(%s)", call.Name, call.Arguments)
		default:
			continue
		}
		if text == "" {
			continue
		}
		line := speaker + ": " + text
		if length+len(line) > transcriptChars {
			break
		}
		length += len(line)
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return "\n\nThe conversation so far, which you are continuing. Do not greet the caller again:\n" +
		strings.Join(lines, "\n")
}
