package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/emit"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

func (s *AgentSuite) TestKeepTurnAnswersOpenToolCallsBeforeAppendingUserMessage() {
	// When a new user turn is recorded while assistant tool calls are still open (either
	// before prepareTool registered toolHolds or while a cancelling tool unwinds),
	// keepTurnLocked must close each open call with a ToolResult before appending User,
	// prepareTool must preserve answered=true, and resolveToolLocked must not emit a
	// duplicate ToolResult.
	s.join(false)
	p := stt.Participant{ID: "alice"}

	s.agent.mu.Lock()
	s.agent.pendingTools = 2
	s.agent.history = []llm.Message{
		{Role: llm.User, Content: "check order and transfer me"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{
			{ID: "call-read", Name: "lookup_order"},
			{ID: "call-cancel", Name: toolTransfer},
		}},
	}
	s.agent.keepTurnLocked(p, "actually never mind", 0, nil, false)
	history := append([]llm.Message(nil), s.agent.history...)
	s.agent.mu.Unlock()

	s.False(callsOpen(history), "history must have no unanswered tool calls before a user turn")
	s.Require().Len(history, 5)
	s.Equal(llm.ToolResult, history[2].Role)
	s.Equal("call-read", history[2].ToolCallID)
	s.Contains(history[2].Content, "lookup_order")
	s.Equal(llm.ToolResult, history[3].Role)
	s.Equal("call-cancel", history[3].ToolCallID)
	s.Contains(history[3].Content, toolTransfer)
	s.Equal(llm.User, history[4].Role)

	// prepareTool for the non-cancelling tool must not overwrite the answered hold, and
	// prepareTool for the cancelling tool must remain cancellable by stopTools().
	readCtx, readCancel := s.agent.prepareTool(harness.ToolRequested{
		TurnID: "turn-1", Call: llm.ToolCall{ID: "call-read", Name: "lookup_order"},
	})
	defer readCancel()
	cancelCtx, cancelCancel := s.agent.prepareTool(harness.ToolRequested{
		TurnID: "turn-1", Call: llm.ToolCall{ID: "call-cancel", Name: toolTransfer},
	})
	defer cancelCancel()

	s.agent.stopTools()
	s.NoError(readCtx.Err(), "non-cancelling tool must still outlive stopTools")
	s.Error(cancelCtx.Err(), "cancelling tool answered by keepTurnLocked must still cancel on stopTools")

	// Late resolution of the cancelled tool must not append a duplicate ToolResult.
	s.agent.mu.Lock()
	hold := s.agent.toolHolds["call-cancel"]
	s.agent.resolveToolLocked(llm.ToolCall{ID: "call-cancel", Name: toolTransfer}, llm.TextParts("cancelled"), hold, true)
	after := append([]llm.Message(nil), s.agent.history...)
	s.agent.mu.Unlock()
	s.Len(after, 5, "cancelled already-answered tool must not append a duplicate ToolResult")
}

func (s *AgentSuite) TestSpeakSentenceReturnsNilOnTTSInterruptedWithoutEmittingError() {
	// A streaming TTS synthesis aborted in ttsrouter.Session.reserve() by a concurrent
	// barge-in returns ttsrouter.ErrInterrupted. speakSentence must balance a.utterances
	// and clear openTurn, and return nil so no spurious Error event is emitted.
	s.join(false)
	s.voice.mu.Lock()
	s.voice.refuses = ttsrouter.ErrInterrupted
	s.voice.mu.Unlock()

	err := s.agent.speakSentence("turn-1", "Hello there.", MessageSpan{Start: 0, End: 12})
	s.NoError(err)

	s.agent.mu.Lock()
	utterances := s.agent.utterances
	openTurn := s.agent.openTurn
	s.agent.mu.Unlock()
	s.Zero(utterances, "interrupted opening sentence must settle a.utterances back to 0")
	s.Empty(openTurn, "interrupted opening sentence must clear openTurn")
	s.Zero(countOf[Error](s.reported()), "ErrInterrupted must not emit a user-facing Error")
}

func (s *AgentSuite) TestSayAgainCoalescesStreamingChunksForNonStreamingFallback() {
	// When a streaming voice is replaced by a non-streaming fallback (wrapped in tts.InOrder),
	// sayAgain must drop empty flush items, coalesce consecutive chunks of the same synthesis,
	// and send Final: true so tts.InOrder speaks and completes without deadlocking.
	s.join(false)

	fallbackStub := newStubTTS(false)
	reg := ttsrouter.NewRegistry()
	reg.Register("stub", func(routing.Spec) (tts.TTS, error) { return fallbackStub, nil })
	router, err := ttsrouter.New(ttsrouter.Options{
		Config:   stubConfig(),
		Registry: reg,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	fallbackSession, err := router.Start(s.ctx, ttsrouter.Request{CustomerID: "acme", Target: "en-low-latency"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = fallbackSession.Close() })
	s.Require().False(fallbackSession.Streaming())

	held := &heldReply{
		turnID:  "turn-1",
		written: true,
		unsaid: []unsaidUtterance{
			{synthesisID: "turn-1", text: "First sentence.", message: MessageSpan{Start: 0, End: 15}, final: false, counts: true, counted: true},
			{synthesisID: "turn-1", text: "Second sentence.", message: MessageSpan{Start: 16, End: 32}, final: false, counts: false, counted: false},
			{synthesisID: "turn-1", text: "", message: MessageSpan{}, final: true, counts: false, counted: false},
		},
	}
	s.agent.mu.Lock()
	oldVoice := s.agent.tts
	s.agent.tts = fallbackSession
	s.agent.speakingTurn = "turn-1"
	s.agent.utterances = 1
	s.agent.held = held
	p := s.agent.pipe
	p.running.Add(1)
	s.agent.mu.Unlock()
	_ = oldVoice.Close()
	go s.agent.consumeTTS(p, fallbackSession)

	s.agent.sayAgain(fallbackSession, held)

	s.eventually(func() bool {
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		return s.agent.utterances == 0
	}, "non-streaming fallback never completed coalesced utterance (tts.InOrder deadlock)")

	fallbackStub.mu.Lock()
	said := append([]tts.Request(nil), fallbackStub.said...)
	fallbackStub.mu.Unlock()
	s.Require().Len(said, 1, "chunks of the same synthesis must coalesce into one Final: true request")
	s.True(said[0].Final)
	s.Equal("First sentence. Second sentence.", said[0].Text)
}

func (s *AgentSuite) TestActInterruptFollowedByAnswerDoesNotFireRespondQueued() {
	// When act() runs [ActInterrupt, ActAnswer(B)], abandonReply must not run respondQueued()
	// in between and launch an older queued turn Q before ActAnswer(B) executes.
	s.join(false)
	p := stt.Participant{ID: "alice"}

	// Seed a held queued turn Q and an active speaking reply A.
	s.agent.converse.hold(queuedCandidate{
		candidate: candidate{ID: "turn-Q", Participant: p, Text: "older queued question"},
		heard:     true,
	})
	s.agent.mu.Lock()
	s.agent.speakingTurn = "turn-A"
	s.agent.saying = "Long reply A."
	s.agent.mu.Unlock()

	s.agent.act([]Action{
		{Kind: ActInterrupt, Participant: p, TurnID: "turn-A"},
		{Kind: ActAnswer, Participant: p, Candidate: candidate{ID: "turn-B", Participant: p, Text: "new barge-in request", ReadyAt: time.Now()}},
	})

	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "turn-B never ran")
	reqs := s.model.requests()
	s.Equal("turn-B", reqs[0].ID, "ActAnswer(B) must run directly without respondQueued launching turn-Q first")
}

func (s *AgentSuite) TestRespondQueuedAfterCloseDoesNotEmitNotJoinedError() {
	// While Close() is tearing down TTS (a.closed is true, emitter is still open until
	// consumeTTS exits), consumeTTS receiving Done calls respondQueued(). It must not pop
	// a queued turn or emit a spurious "agent: not joined" Error event, nor may a racing
	// ActAnswer after Close() emit errNotJoined.
	s.join(false)
	p := stt.Participant{ID: "alice"}

	var errs []Error
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range s.agent.Events() {
			if e, ok := ev.(Error); ok {
				errs = append(errs, e)
			}
		}
	}()

	s.agent.converse.hold(queuedCandidate{
		candidate: candidate{ID: "turn-Q", Participant: p, Text: "queued before close"},
		heard:     true,
	})

	// Enter the exact teardown window where Close() has marked a.closed = true while
	// consumeTTS is draining its final Done event before emitter closes.
	s.agent.mu.Lock()
	s.agent.closed = true
	s.agent.mu.Unlock()

	s.agent.respondQueued()
	s.agent.converse.mu.Lock()
	stillQueued := s.agent.converse.queued
	s.agent.converse.mu.Unlock()
	s.Require().NotNil(stillQueued, "respondQueued after close must not pop the queued turn")
	s.Equal("turn-Q", stillQueued.candidate.ID)

	s.agent.performAction(Action{
		Kind:        ActAnswer,
		Participant: p,
		Candidate:   candidate{ID: "turn-R", Participant: p, Text: "racing answer during close"},
	}, false)

	s.Require().NoError(s.agent.Close())
	<-done
	s.Empty(errs, "teardown must not emit spurious errNotJoined Error events")
}

func (s *AgentSuite) TestSayForWhileGeneratingAbandonsInFlightTurnWithoutWedgingGenerating() {
	// Calling Say() while a model reply is actively generating must abandon the generating
	// reply first so a.generating is cleared instead of wedging true when ResponseCompleted
	// arrives after speakingTurn moved on.
	s.join(false)
	p := stt.Participant{ID: "alice"}

	hold := make(chan struct{})
	defer close(hold)
	s.model.mu.Lock()
	s.model.holdCreate = hold
	s.model.mu.Unlock()

	s.speak(p)
	s.says(p, "start a slow reply")
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "reply never entered Create")

	s.Require().NoError(s.agent.Say(s.ctx, "Hold on one moment."))

	s.agent.mu.Lock()
	generating := s.agent.generating
	s.agent.mu.Unlock()
	s.False(generating, "Say() must abandon the in-flight generating reply instead of wedging a.generating=true")
}

func (s *AgentSuite) TestCloseDoesNotDeadlockWhenEventsChannelIsFull() {
	// If the caller stops draining Agent.Events() and the buffer fills up, Agent.Close()
	// must still return promptly instead of deadlocking on <-drained, a.turns.giveUp(), or Left.
	s.join(false)
	// Stop the suite's default event drainer by creating a dedicated agent with no reader.
	edge := newLoopbackEdge()
	agent, err := New(Options{
		Edge:       edge,
		CustomerID: "acme",
		STT:        s.agent.options.STT,
		STTTarget:  s.agent.options.STTTarget,
		LLM:        s.agent.options.LLM,
		LLMTarget:  s.agent.options.LLMTarget,
		TTS:        s.agent.options.TTS,
		TTSTarget:  s.agent.options.TTSTarget,
		Logger:     slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.Require().NoError(agent.Join(s.ctx))

	// Fill the emitter buffer completely without draining agent.Events().
	for range eventBuffer + 5 {
		if !agent.emitter.SendWithin(Speaking{TurnID: "fill"}, 5*time.Millisecond) {
			break
		}
	}
	// Seed an open caller turn so a.turns.giveUp() tries to emit a Turn during Close().
	agent.turns.started("turn-open", kindCaller)

	done := make(chan error, 1)
	go func() {
		done <- agent.Close()
	}()
	select {
	case closeErr := <-done:
		s.NoError(closeErr)
	case <-time.After(3 * time.Second):
		s.Require().Fail("Agent.Close() deadlocked when Agent.Events() was full and unread")
	}
}

func (s *AgentSuite) TestQuiesceDropsHeldSpeculations() {
	// quiesce() must drop any held speculations before SetTools/SetSettings mutates
	// instructions or tools, so a stale speculation cannot be adopted after the swap.
	s.speculates = true
	s.delegates()
	s.join(true)
	p := stt.Participant{ID: "caller"}
	s.speak(p)

	pauseAsker{s.agent}.PreSpeculate(p, "check my account")
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "pre-EOT speculation never started")

	s.Require().NoError(s.agent.quiesce(s.ctx, true))
	s.agent.mu.Lock()
	remaining := len(s.agent.speculations)
	s.agent.mu.Unlock()
	s.agent.endSwitching()
	s.Zero(remaining, "quiesce must drop held speculations")
}

func (s *AgentSuite) TestAdoptPreEOTSpeculationRekeysHarnessUnderLockBeforeInterrupt() {
	// adoptSpeculation must Rekey the harness under a.mu before speakingTurn = ready.ID
	// becomes visible, so an immediate abandonReply calls ReleaseTalkedOver(ready.ID) and
	// marks notes claimed by the pre-EOT request quiet even before runSpeculation wakes.
	s.speculates = true
	s.delegates()
	s.join(true)
	p := stt.Participant{ID: "caller"}
	s.speak(p)

	// Seed a real pending note in the harness (Pending() == true) that PreSpeculate will claim
	// under its pre-EOT UUID when Respond() enters Create.
	s.agent.mu.Lock()
	h := s.agent.harness
	s.agent.mu.Unlock()
	h.Filter("seed", `<ask skill="unknown_skill">check</ask>`)
	h.Flush()
	s.Require().True(h.Pending(), "harness should hold a pending note before PreSpeculate")

	hold := make(chan struct{})
	defer close(hold)
	s.model.mu.Lock()
	s.model.holdCreate = hold
	s.model.mu.Unlock()

	pauseAsker{s.agent}.PreSpeculate(p, "check flights")
	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "pre-EOT never reached Respond")
	s.Require().False(h.Pending(), "PreSpeculate should have claimed the pending note")

	s.agent.mu.Lock()
	var preID string
	var spec *speculation
	for id, sp := range s.agent.speculations {
		preID, spec = id, sp
	}
	delete(s.agent.speculations, preID)
	s.agent.speculations["turn-final"] = spec
	s.agent.mu.Unlock()

	s.Require().NotEmpty(preID)
	adopted, _ := s.agent.adoptSpeculation(candidate{ID: "turn-final", Participant: p, Text: "check flights"}, "")
	s.Require().True(adopted)

	// Caller interrupts while runSpeculation is still blocked inside Create (so its late Rekey
	// has not run). ReleaseTalkedOver("turn-final") must match the rekeyed note and mark it
	// quiet so it stays non-pending after Create unwinds on context cancel.
	s.True(s.agent.abandonReply(p, nil, interruption{cause: causeTalking}, false))
	s.agent.pumps.Wait()
	s.False(h.Pending(), "note claimed by adopted pre-EOT reply must be marked quiet by ReleaseTalkedOver, not released non-quiet under preID")
}

func (s *AgentSuite) TestDropToolCancelsRunningApprovedToolUnderConfirmTool() {
	// An approval-gated tool runs inside confirm_tool_call, so a.toolsRunning[confirmID] is
	// confirmTool while a.approvedRuns[callID] records {confirmation: confirmID, tool: name}.
	// dropTool(name) must cancel the running confirmation context.
	s.join(false)
	var mu sync.Mutex
	cancelled := false
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	s.agent.mu.Lock()
	s.agent.toolsRunning = map[string]string{"confirm-1": confirmTool}
	s.agent.toolCancels = map[string]context.CancelFunc{
		"confirm-1": func() {
			mu.Lock()
			cancelled = true
			mu.Unlock()
			cancel()
		},
	}
	s.agent.approvedRuns = map[string]approvedRun{
		"orig-call-1": {confirmation: "confirm-1", tool: "wire_transfer"},
	}
	s.agent.mu.Unlock()

	s.agent.dropTool("wire_transfer")
	mu.Lock()
	wasCancelled := cancelled
	mu.Unlock()
	s.True(wasCancelled, "dropTool must cancel an approved tool running under confirm_tool_call")
	s.Error(ctx.Err())
}

func (s *AgentSuite) TestWaitBeforeEmitterClosePreservesHealthyTeardownAndUnblocksStalled() {
	// A slow teardown (> closeSendWait) with an active consumer must not close the emitter
	// early so final Turn and Left events still deliver, while a Send blocked on a full
	// buffer with zero drain progress across closeSendWait must close the emitter to unblock.
	synctest.Test(s.T(), func(t *testing.T) {
		healthy := &Agent{emitter: emit.New[Event](2)}
		defer healthy.emitter.Close()

		done := make(chan struct{})
		go func() {
			time.Sleep(3 * closeSendWait)
			close(done)
		}()
		healthy.waitBeforeEmitterClose(true, done)

		if !healthy.emitter.SendWithin(Left{At: time.Now()}, time.Second) {
			t.Fatal("slow healthy teardown closed emitter early, dropping Left")
		}
		if _, ok := (<-healthy.emitter.Events()).(Left); !ok {
			t.Fatal("expected Left event after slow healthy teardown")
		}
	})

	synctest.Test(s.T(), func(t *testing.T) {
		stalled := &Agent{emitter: emit.New[Event](1)}
		defer stalled.emitter.Close()
		stalled.emitter.Send(Speaking{TurnID: "fill"})

		done := make(chan struct{})
		go func() {
			defer close(done)
			stalled.emitter.Send(Speaking{TurnID: "blocked"})
		}()
		synctest.Wait()

		stalled.waitBeforeEmitterClose(true, done)
		if stalled.emitter.SendWithin(Left{At: time.Now()}, time.Millisecond) {
			t.Fatal("stalled consumer should have caused waitBeforeEmitterClose to close emitter")
		}
	})
}

func (s *AgentSuite) TestSpeakWholeAndCloseUtteranceHandleTTSInterruptedWithoutFailure() {
	// When barge-in cancels a TTS reserve() with ttsrouter.ErrInterrupted, sayFor,
	// backchannel, sayComposed, askLocked, and closeUtterance must clean up unspoken state
	// without emitting a user-facing Error or returning a failure.
	s.join(true)
	p := stt.Participant{ID: "alice"}

	s.voice.mu.Lock()
	s.voice.refuses = ttsrouter.ErrInterrupted
	s.voice.mu.Unlock()

	// 1. Say / sayFor
	s.Require().NoError(s.agent.Say(s.ctx, "Welcome aboard."))
	s.agent.mu.Lock()
	s.Empty(s.agent.opened, "interrupted opening Say must not stay in opened")
	s.Empty(s.agent.speakingTurn)
	s.Zero(s.agent.utterances)
	s.agent.mu.Unlock()

	// 2. backchannel
	s.agent.backchannel(p, "uh-huh")
	s.agent.mu.Lock()
	s.Empty(s.agent.speakingTurn)
	s.Zero(s.agent.utterances)
	s.agent.mu.Unlock()

	// 3. sayComposed
	s.agent.sayComposed(s.ctx, p, "Still checking on that.", idlePurpose, time.Now().Add(time.Second))
	s.agent.mu.Lock()
	s.Empty(s.agent.history, "interrupted sayComposed must not remain in history")
	s.Empty(s.agent.speakingTurn)
	s.Zero(s.agent.utterances)
	s.agent.mu.Unlock()

	// 4. askLocked
	entry := &approval{state: approvalStateQueued}
	s.agent.mu.Lock()
	s.agent.approvals = map[string]*approval{"call-1": entry}
	err := s.agent.askLocked("turn-ask", "Should I proceed?", []*approval{entry})
	s.Require().NoError(err)
	s.agent.mu.Lock()
	s.True(entry.cut, "interrupted approval question must be marked cut")
	s.Equal(approvalStateAsked, entry.state)
	s.Empty(s.agent.history, "interrupted approval question must not remain in history")
	s.Empty(s.agent.speakingTurn)
	s.Zero(s.agent.utterances)
	s.agent.mu.Unlock()

	// 5. closeUtterance
	s.agent.openTurn = "turn-stream"
	s.NoError(s.agent.closeUtterance("turn-stream"))

	s.voice.mu.Lock()
	attempts := len(s.voice.said)
	s.voice.mu.Unlock()
	s.Equal(5, attempts, "all five TTS entry points must have reached Synthesize")

	events := s.reported()
	s.Zero(countOf[Error](events), "ErrInterrupted must never emit an Error event")
	s.Zero(countOf[Backchannel](events), "interrupted backchannel must not emit Backchannel")
	s.Zero(countOf[Responded](events), "interrupted composed/approval lines must not emit Responded")
}

func (s *AgentSuite) TestOverAgentSecondOpinionPromptToolChoiceAndCleanup() {
	// An over-agent second opinion must send TalkedThroughNote without the contradictory
	// UnifiedNote/UnifiedReminder instructions, switch off tool calls via tool_choice="none"
	// while keeping tools offered for prefix caching, run ReadOnly (Store=false), and clean
	// up its speculation entry immediately after reading the lead tag.
	s.runner = &stubToolRunner{result: "sunny"}
	s.tools = harness.Tools{Tools: []harness.Tool{{
		Name:        "lookup_weather",
		Description: "Look up weather",
		Parameters:  map[string]any{"type": "object"},
	}}}
	release := s.talkedThrough("That makes sense.", "[ignore]", "unused")
	defer close(release)

	s.eventually(func() bool { return len(s.model.requests()) == 1 }, "over-agent second opinion never ran")
	req := s.model.requests()[0]
	hasText := func(needle string) bool {
		return slices.ContainsFunc(req.Input, func(m llm.Message) bool {
			return strings.Contains(m.Content, needle)
		})
	}
	s.True(hasText(harness.TalkedThroughNote), "over-agent second opinion must carry TalkedThroughNote")
	s.False(hasText(harness.UnifiedNote), "over-agent second opinion must not prepend UnifiedNote")
	s.False(hasText(harness.UnifiedReminder), "over-agent second opinion must not append UnifiedReminder")
	s.NotEmpty(req.Tools, "tools must remain in request prefix for prompt caching")
	s.Equal("none", req.ToolChoice, "over-agent second opinion must disable tool calls via tool_choice")
	s.False(req.Store, "over-agent second opinion must stay read-only")
}

func (s *AgentSuite) TestOverAgentRunSpeculationCancelsAndCleansUpWithoutRelease() {
	// Direct regression check for the early return in runSpeculation: even when nothing sends
	// on spec.release (no consumeHarness/dropSpeculation), an over-agent runSpeculation must
	// cancel its context, close its stream, remove itself from a.speculations, and return.
	s.join(true)
	s.model.mu.Lock()
	s.model.reply = []string{"[ignore] extra tail"}
	s.model.mu.Unlock()

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.agent.mu.Lock()
	h, m := s.agent.harness, s.agent.llm
	spec := &speculation{
		id:      "spec-over-agent",
		ready:   candidate{ID: "cand-over-agent", Participant: stt.Participant{ID: "alice"}, Text: "That makes sense."},
		harness: h,
		model:   m,
		turn: harness.Turn{
			ID:       "cand-over-agent",
			History:  []llm.Message{{Role: llm.User, Content: "That makes sense."}},
			Note:     harness.TalkedThroughNote,
			NoTools:  true,
			ReadOnly: true,
		},
		startedAt: time.Now(),
		ctx:       ctx,
		cancel:    cancel,
		release:   make(chan bool, 1),
		unified:   true,
		opinion:   overAgent,
	}
	s.agent.speculations[spec.ready.ID] = spec
	s.agent.pumps.Add(1)
	s.agent.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.agent.runSpeculation(spec)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.Require().Fail("over-agent runSpeculation blocked waiting on spec.release instead of closing immediately")
	}
	s.Error(ctx.Err(), "over-agent runSpeculation must cancel its context immediately after ruleFromLead")
	s.agent.mu.Lock()
	_, stillStored := s.agent.speculations[spec.ready.ID]
	s.agent.mu.Unlock()
	s.False(stillStored, "over-agent runSpeculation must remove itself from a.speculations without waiting for dropSpeculation")
}

func (s *AgentSuite) TestAfterStopSecondOpinionUsesStoppedNoteWithoutUnifiedBias() {
	// After a stop over the agent, StoppedNote states its own [ignore]/[respond] contract and
	// must not be paired with UnifiedNote or UnifiedReminder pulling a bare "Stop." towards [respond].
	s.onFakeClock(func() {
		participant := stt.Participant{ID: "alice"}
		s.stoppedOver(participant, "Stop.", "Stop.", "[ignore]")

		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "after-stop second opinion never ran")
		req := s.model.requests()[1]
		hasText := func(needle string) bool {
			return slices.ContainsFunc(req.Input, func(m llm.Message) bool {
				return strings.Contains(m.Content, needle)
			})
		}
		s.True(hasText(harness.StoppedNote), "after-stop request must include StoppedNote")
		s.False(hasText(harness.UnifiedNote), "after-stop request must not prepend UnifiedNote")
		s.False(hasText(harness.UnifiedReminder), "after-stop request must not append UnifiedReminder")
	})
}

func (s *AgentSuite) TestDropPrefetchesPreservesSoleRulerUnifiedSpeculation() {
	// Optional prefetches (unified=false) may be discarded on preSpeculate, quiesce, or
	// ActInterrupt, but sole-ruler unified speculations must not be orphaned.
	s.join(true)
	unifiedCtx, unifiedCancel := context.WithCancel(s.ctx)
	defer unifiedCancel()
	prefetchCtx, prefetchCancel := context.WithCancel(s.ctx)
	defer prefetchCancel()

	s.agent.mu.Lock()
	s.agent.speculations["sole"] = &speculation{
		id:      "spec-sole",
		unified: true,
		ctx:     unifiedCtx,
		cancel:  unifiedCancel,
		release: make(chan bool, 1),
	}
	s.agent.speculations["prefetch"] = &speculation{
		id:      "spec-prefetch",
		unified: false,
		ctx:     prefetchCtx,
		cancel:  prefetchCancel,
		release: make(chan bool, 1),
	}
	s.agent.mu.Unlock()

	s.agent.dropPrefetches()

	s.NoError(unifiedCtx.Err(), "sole-ruler unified speculation must survive dropPrefetches")
	s.Error(prefetchCtx.Err(), "optional prefetch must be cancelled by dropPrefetches")
	s.agent.mu.Lock()
	_, soleKept := s.agent.speculations["sole"]
	_, prefetchKept := s.agent.speculations["prefetch"]
	s.agent.mu.Unlock()
	s.True(soleKept)
	s.False(prefetchKept)
}

func (s *AgentSuite) TestSpeculationAdoptionMatchesPunctuationAndInvalidatesOnContextChange() {
	s.onFakeClock(func() {
		s.speculates = true
		s.join(true)
		alice := stt.Participant{ID: "alice"}

		// Start an optional prefetch with unpunctuated text and matching aside note.
		s.agent.converse.keepAside(alice.ID, "flight 42")
		s.agent.preSpeculate(alice, "what time is it")
		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "pre-speculation never started")

		// Final transcript arrives with punctuation/casing difference and the same aside note:
		// speculate() reuses the pre-speculated entry under ready.ID, then adoptSpeculation adopts it
		// without firing a second LLM request.
		ready := candidate{ID: "cand-1", Participant: alice, Text: "What time is it?"}
		s.agent.mu.Lock()
		h := s.agent.harness
		s.agent.mu.Unlock()
		s.False(s.agent.speculate(h, ready, false, false, noOpinion))
		adopted, _ := s.agent.adoptSpeculation(ready, asideNote("flight 42"))
		s.True(adopted, "punctuation/casing difference with matching asideNote must adopt pre-speculation")
		s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 }, "adopted reply never finished")
		s.Len(s.model.requests(), 1, "adopted speculation must not fire a second LLM request")
		// Responded comes before the reply is heard to the end, and the agent does not prefetch
		// while it is still talking.
		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			return s.agent.utterances == 0
		}, "the adopted reply was never heard to the end")

		// Start a second prefetch, then pin a document: contextVersion bumps and drops the stale prefetch.
		s.agent.preSpeculate(alice, "read my contract")
		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "second pre-speculation never started")
		s.agent.PinDocuments(Document{ID: "doc-1", Name: "contract.txt", Text: "Terms..."})
		s.agent.mu.Lock()
		remaining := len(s.agent.speculations)
		s.agent.mu.Unlock()
		s.Zero(remaining, "PinDocuments must drop stale optional prefetches")
	})
}

func (s *AgentSuite) TestIdleAPIInterruptAndIdleVoiceLossDoNotEmitBogusInterrupted() {
	s.onFakeClock(func() {
		s.join(true)
		s.replacement = newStubTTS(true)
		alice := stt.Participant{ID: "alice"}
		s.speak(alice)
		s.says(alice, "hello there")
		s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "reply never finished cleanly")
		s.eventually(func() bool { return !s.agent.Busy() && !s.agent.speechPending() }, "agent never became idle")

		// API Interrupt while idle must not emit a bogus Interrupted event.
		s.agent.Interrupt()
		s.Zero(countOf[Interrupted](s.reported()), "idle API Interrupt must not emit Interrupted")

		// Fatal TTS disconnect while idle replaces the voice without emitting a bogus Interrupted.
		s.refusesVoice()
		s.eventually(func() bool { return countOf[Error](s.reported()) >= 1 }, "voice loss was not reported")
		s.Zero(countOf[Interrupted](s.reported()), "idle voice loss after clean Spoke must not emit Interrupted")
	})
}

func (s *AgentSuite) TestCancelledCancelsPolicyToolUnblocksQueuedCallerTurn() {
	s.ownsTools("")
	s.toolPolicy = func(string) ToolPolicy { return ToolPolicy{Cancels: true} }
	s.join(true)
	runner := &cancellationTool{began: make(chan struct{}), stopped: make(chan struct{})}
	s.agent.options.ToolRunner = runner
	s.model.reply = []string{"Let me check."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	alice := stt.Participant{ID: "alice"}
	s.speak(alice)
	s.says(alice, "where is my order")
	select {
	case <-runner.began:
	case <-time.After(settleFor):
		s.FailNow("tool did not start")
	}

	// Interrupting with a new request cancels the Cancels-policy tool and queues the new turn
	// while the tool call is still open; once the cancelled tool settles, respondQueued must
	// dispatch the queued caller turn.
	s.model.mu.Lock()
	s.model.reply = []string{"Checking your refund instead."}
	s.model.mu.Unlock()
	s.flow.then = []string{`{"disposition":"respond","floor":"stop"}`}
	s.replyWentOut()
	s.says(alice, "actually check my refund")
	select {
	case <-runner.stopped:
	case <-time.After(settleFor):
		s.FailNow("tool was not cancelled")
	}
	s.eventually(func() bool {
		return slices.ContainsFunc(s.history(), func(m llm.Message) bool {
			return m.Role == llm.Assistant && strings.Contains(m.Content, "Checking your refund instead.")
		})
	}, "queued caller turn was never answered after cancelled tool settled")
}

func (s *AgentSuite) TestDepartedParticipantExpiresOwnApprovalAndPreservesOtherSpeakerChorusState() {
	s.onFakeClock(func() {
		s.agentAsksAndWaits(time.Minute)
		alice := stt.Participant{ID: "alice"}
		bob := stt.Participant{ID: "bob"}

		s.agent.setPausesAsked(alice.ID, true)
		s.agent.setPausesAsked(bob.ID, true)
		s.Require().True(s.agent.actsOnChorusASR())

		s.agent.mu.Lock()
		s.agent.lastParticipant = alice
		s.agent.mu.Unlock()
		s.agent.askApproval(llm.ToolCall{ID: "call-alice", TurnID: "turn-1", Name: "lookup_order", Arguments: `{"order":"1"}`}, "Look up order 1?")

		// Alice leaves: her approval lapses, while Bob's chorus-asr floor state stays active.
		s.agent.attend(Attendance{Participant: alice, Joined: false})

		s.True(s.agent.actsOnChorusASR(), "Bob's chorus-asr state must remain active after Alice leaves")
		s.eventually(func() bool {
			for _, ev := range s.reported() {
				if decided, ok := ev.(ToolApprovalDecided); ok && decided.ID == "call-alice" && decided.Summary == "Participant left" {
					return true
				}
			}
			return false
		}, "departing participant's pending approval must lapse")

		// When Bob leaves too, actsOnChorusASR drops to false.
		s.agent.attend(Attendance{Participant: bob, Joined: false})
		s.False(s.agent.actsOnChorusASR())
	})
}

func (s *AgentSuite) TestNativeUnbindAndSpeechStartedClearWedgedState() {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { _ = agent.Close() })

	alice := stt.Participant{ID: "alice"}
	agent.mu.Lock()
	agent.bound = alice
	agent.nativeListening = true
	agent.waitingSince = time.Now()
	agent.heardText = "stale partial"
	agent.mu.Unlock()

	agent.unbind(alice)
	agent.mu.Lock()
	s.Empty(agent.bound.ID)
	s.False(agent.nativeListening, "unbind must clear nativeListening so followNative is not wedged")
	s.True(agent.waitingSince.IsZero(), "unbind must clear waitingSince")
	s.Empty(agent.heardText, "unbind must clear heardText")
	agent.nativeAwaiting = true
	agent.mu.Unlock()

	source := make(chan sts.Event, 4)
	ordered := make(chan sts.Event, 4)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(1)
	go agent.receiveSTS(agent.pipe, source, ordered)
	source <- sts.SpeechStarted{Participant: alice, At: time.Now()}
	select {
	case <-ordered:
	case <-time.After(settleFor):
		s.FailNow("SpeechStarted was not forwarded")
	}
	close(source)
	agent.pipe.running.Wait()

	agent.mu.Lock()
	s.False(agent.nativeAwaiting, "SpeechStarted must clear nativeAwaiting if caller speaks before ResponseStarted")
	agent.mu.Unlock()
}

func (s *AgentSuite) TestExpectedSynthesesExcludesFailedSentence() {
	s.join(false)
	s.voice.mu.Lock()
	s.voice.refuses = errors.New("stub: first sentence failed")
	s.voice.mu.Unlock()
	s.Error(s.agent.speakSentence("turn-1", "First sentence.", MessageSpan{Start: 0, End: 15}))

	s.voice.mu.Lock()
	s.voice.refuses = nil
	s.voice.mu.Unlock()
	s.NoError(s.agent.speakSentence("turn-1", "Second sentence.", MessageSpan{Start: 16, End: 32}))

	s.Equal(1, s.agent.expectedSyntheses(), "failed sentence must not be counted in expectedSyntheses")
}

func (s *AgentSuite) TestLateToolResultWaitsBehindNewTurnSpeaking() {
	s.onFakeClock(func() {
		s.ownsTools("")
		s.join(true)
		s.voice.silent = true
		alice := stt.Participant{ID: "alice"}

		// Simulate Turn 2 actively synthesizing while Turn 1's late tool result is ready.
		s.agent.mu.Lock()
		s.agent.lastParticipant = alice
		s.agent.speakingTurn = "turn-2"
		s.agent.owedTurn = "turn-1"
		s.agent.utterances = 1
		s.agent.toolReply = true
		s.agent.history = []llm.Message{
			{Role: llm.User, Content: "check order"},
			{Role: llm.Assistant, Content: "Let me check.", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup_order"}}},
			{Role: llm.ToolResult, ToolCallID: "c1", Content: "order 12 shipped"},
		}
		s.agent.mu.Unlock()

		s.agent.queueToolReply()
		s.agent.mu.Lock()
		turnDuringSpeech := s.agent.speakingTurn
		stillPending := s.agent.toolReply
		s.agent.mu.Unlock()
		s.Equal("turn-2", turnDuringSpeech, "late Turn-1 tool result must not clobber Turn-2 speakingTurn")
		s.True(stillPending, "toolReply must remain pending until Turn 2 finishes speaking")

		// Once Turn 2 finishes synthesizing, followUp delivers the pending tool reply.
		s.agent.mu.Lock()
		s.agent.utterances = 0
		s.agent.mu.Unlock()
		s.agent.followUp()
		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "pending tool reply was not delivered after Turn 2 finished")
	})
}

type stalledCountedEdge struct {
	*loopbackEdge
	waiting time.Duration
}

func (e *stalledCountedEdge) PlayoutStats() PlayoutStats {
	return PlayoutStats{Waiting: e.waiting}
}

func TestFinishUnblocksWhenCountedEdgePlayoutStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := newLoopbackEdge()
		base.holdSpeech(true)
		edge := &stalledCountedEdge{loopbackEdge: base, waiting: 500 * time.Millisecond}
		a := &Agent{
			options: Options{Edge: edge},
			logger:  slog.New(slog.DiscardHandler),
		}
		if err := a.Finish(t.Context()); err != nil {
			t.Fatalf("Finish should unblock after playoutWaitCeiling on stalled edge, got %v", err)
		}
	})
}

func (s *AgentSuite) TestFloorConfirmedGreetingHoldReleasesImmediatelyWithoutCallerHoldDelay() {
	s.onFakeClock(func() {
		s.join(true)
		s.agent.converse.cadence.endedBy = "chorus-asr"
		turn := s.answering("two")

		// Interim greeting holds the unheard reply and arms the callerHold (1.5s) timer.
		s.mutters(nash, "Hello")
		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			return s.agent.held != nil && s.agent.held.greeting && s.agent.held.turnID == turn
		}, "interim greeting never held the unheard reply")
		s.model.writes(turn, "Hi there! How can I help?")
		s.model.finishes(turn)

		// Floor-confirmed final (Ended=true) settles: ActReleaseUnheard carries zero At,
		// shortening the 1.5s hold timer so the reply speaks immediately instead of waiting callerHold.
		started := time.Now()
		s.ears.emitter.Send(stt.Transcript{
			Participant: nash,
			Mode:        stt.ModeFinal,
			Provider:    "chorus-asr",
			Utterance:   2,
			Text:        "Hello?",
			Language:    "en",
			Confidence:  1,
		})
		s.eventually(func() bool { return s.spokenText("Hi there!") }, "held reply was not released immediately")
		s.Less(time.Since(started), callerHold/2, "floor-confirmed greeting must not wait callerHold")
	})
}

func (s *AgentSuite) TestIdleVoiceLossDuringPlayoutTailOrSilentTurnDoesNotEmitBogusInterrupted() {
	s.onFakeClock(func() {
		s.join(true)
		s.replacement = newStubTTS(true)
		s.edge.holdSpeech(true)
		alice := stt.Participant{ID: "alice"}
		s.speak(alice)
		s.says(alice, "hello there")
		s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "reply never finished synthesizing")
		s.Require().True(s.agent.speechPending(), "audio should still be draining at edge")

		// Idle TTS drops while the already-synthesized audio plays out on the edge:
		// edge audio keeps playing so nothing was cut off and no bogus Interrupted fires.
		s.refusesVoice()
		s.eventually(func() bool { return countOf[Error](s.reported()) >= 1 }, "voice loss was not reported")
		s.Zero(countOf[Interrupted](s.reported()), "voice loss during playout tail after clean Spoke must not emit Interrupted")
		s.edge.holdSpeech(false)
	})
}

func (s *AgentSuite) TestQuiesceWaitsForUnifiedSpeculationAndPlayoutPause() {
	s.join(true)
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	s.agent.mu.Lock()
	s.agent.speculations["sole"] = &speculation{
		id:      "spec-sole",
		unified: true,
		ctx:     ctx,
		cancel:  cancel,
		release: make(chan bool, 1),
	}
	s.agent.mu.Unlock()

	shortCtx, shortCancel := context.WithTimeout(s.ctx, 40*time.Millisecond)
	defer shortCancel()
	s.Error(s.agent.quiesce(shortCtx, false), "quiesce must wait while a sole-ruler unified speculation is active")

	s.agent.mu.Lock()
	delete(s.agent.speculations, "sole")
	s.agent.playoutPaused = true
	s.agent.mu.Unlock()

	shortCtx2, shortCancel2 := context.WithTimeout(s.ctx, 40*time.Millisecond)
	defer shortCancel2()
	s.Error(s.agent.quiesce(shortCtx2, false), "quiesce must wait while playout is soft-paused")

	s.agent.mu.Lock()
	s.agent.playoutPaused = false
	s.agent.mu.Unlock()
	s.NoError(s.agent.quiesce(s.ctx, false))
	s.agent.endSwitching()
}

func (s *AgentSuite) TestNativeReplyStartedClearsPreviousTailHeard() {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { _ = agent.Close() })

	for i := range 3 {
		id := "resp-" + string(rune('1'+i))
		agent.replyStarted(sts.ResponseStarted{ResponseID: id})
		agent.mu.Lock()
		u := agent.heard[id]
		agent.mu.Unlock()
		s.Require().NotNil(u)
		u.published.Store(true)
		u.publishedUs.Store(500_000)
		agent.replyComplete(sts.ResponseComplete{ResponseID: id, AudioDurationMs: 500})
		agent.mu.Lock()
		tailLen := len(agent.tailHeard)
		agent.mu.Unlock()
		s.Equal(1, tailLen, "tailHeard must only keep the latest completed turn, never grow unbounded")
	}
}

func (s *AgentSuite) TestApprovalOwnershipTracksTurnParticipantAcrossMultiPartySpeechAndDeparture() {
	s.onFakeClock(func() {
		s.agentAsksAndWaits(time.Minute)
		alice := stt.Participant{ID: "alice"}
		bob := stt.Participant{ID: "bob"}

		// Alice starts a turn, then Bob speaks last before Alice's tool asks for approval.
		s.agent.turns.started("turn-alice", kindCaller)
		s.agent.turns.begin("turn-alice", alice, time.Now(), time.Now(), 0)
		s.agent.mu.Lock()
		s.agent.lastParticipant = bob
		s.agent.mu.Unlock()

		_, asked := s.agent.askApproval(llm.ToolCall{
			ID: "call-alice", TurnID: "turn-alice", Name: "lookup_order", Arguments: `{"order":"1"}`,
		}, "Look up order 1?")
		s.Require().True(asked)

		// Bob leaving must not lapse Alice's approval even though Bob was lastParticipant.
		s.agent.attend(Attendance{Participant: bob, Joined: false})
		s.agent.mu.Lock()
		s.Equal(approvalStateQueued, s.agent.approvals["call-alice"].state,
			"another speaker leaving must not lapse Alice's pending approval")
		s.agent.mu.Unlock()

		// Alice leaving lapses her pending approval.
		s.agent.attend(Attendance{Participant: alice, Joined: false})
		s.agent.mu.Lock()
		s.Equal(approvalStateLapsed, s.agent.approvals["call-alice"].state,
			"turn owner leaving must lapse their pending approval")
		s.agent.mu.Unlock()

		// A tool approval queued for a turn whose owner already departed lapses immediately.
		parts, askedLate := s.agent.askApproval(llm.ToolCall{
			ID: "call-alice-late", TurnID: "turn-alice", Name: "lookup_order", Arguments: `{"order":"2"}`,
		}, "Look up order 2?")
		s.False(askedLate, "approval for an already-departed turn owner must not be queued")
		s.Contains(llm.TextOf(parts), "left before confirming")

		// An unstamped approval (empty participant) lapses on departure rather than staying stuck.
		s.agent.mu.Lock()
		s.agent.lastParticipant = stt.Participant{}
		s.agent.mu.Unlock()
		_, askedUnstamped := s.agent.askApproval(llm.ToolCall{
			ID: "call-unstamped", TurnID: "turn-unknown", Name: "lookup_order", Arguments: `{"order":"3"}`,
		}, "Look up order 3?")
		s.Require().True(askedUnstamped)
		s.agent.attend(Attendance{Participant: stt.Participant{ID: "carol"}, Joined: false})
		s.agent.mu.Lock()
		s.Equal(approvalStateLapsed, s.agent.approvals["call-unstamped"].state,
			"unstamped pending approval must lapse on departure rather than hanging forever")
		s.agent.mu.Unlock()
	})
}
