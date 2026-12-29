package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// ErrPlaybackFull is a speech-to-speech model's audio arriving faster than the call plays it,
// which the agent leaves the call for: a failure of the router's own, not the model's.
var ErrPlaybackFull = errors.New("agent: speech-to-speech playback queue is full")

const (
	maxNativeRetries        = 3
	nativeRetrySetupTimeout = 5 * time.Second
	nativeRetryToolTimeout  = 5 * time.Second
	nativeRetryBackoff      = 100 * time.Millisecond
)

// The native agent: one speech-to-speech model in place of a transcriber, a conversation
// model and a voice.
//
// The model owns endpointing, transcription, synthesis and barge-in, so the cascade's
// flow controller, cadence and chunker do not run. The harness still runs delegated work.
// What is left for the agent to
// do is carry audio in and out of the call, keep the history and the timings, report the
// same events the cascade reports so nothing downstream can tell the two apart, and run
// the tools the model asks for.

// native reports whether this agent is held by one speech-to-speech model.
func (a *Agent) native() bool { return a.nativeMode.Load() }

// speech returns the native session, or nil when the agent has not joined or is a cascade.
func (a *Agent) speech() *stsrouter.Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sts
}

// Prompt asks a native model to speak now, guided by the text. It is what a greeting is
// on a native call: the model says what it makes of the words rather than the words.
func (a *Agent) Prompt(ctx context.Context, text string) error {
	return a.promptSession(a.speech(), text)
}

func (a *Agent) promptSession(session *stsrouter.Session, text string) error {
	if session == nil {
		if a.native() {
			return stack.Wrap(errors.New("agent: not joined"))
		}
		return stack.Wrap(errors.New("agent: only a speech-to-speech agent takes a prompt; use Say"))
	}
	a.mu.Lock()
	a.nativeAwaiting = true
	a.mu.Unlock()
	if err := session.Prompt(text); err != nil {
		a.mu.Lock()
		a.nativeAwaiting = false
		a.mu.Unlock()
		return err
	}
	return nil
}

// errNativeTakesNoImages is a typed turn with images for a speech-to-speech agent.
var errNativeTakesNoImages = invalid(errors.New("a speech-to-speech agent does not accept images in a text turn"))

// errNotJoined is a typed turn for an agent that has not joined, or has left.
var errNotJoined = errors.New("agent: not joined")

// respondNative injects a typed turn. The model answers it as it would a spoken one, and
// the reply arrives on the same events. Images are refused: what a native model sees is
// its own business, and a typed turn is words. Whether a scheduled task fired it is kept
// for the work the model hands over until the caller is next heard.
func (a *Agent) respondNative(ctx context.Context, text string, images []llm.ImagePart, caller stt.Participant) error {
	return a.respondNativeSession(ctx, a.speech(), text, images, caller)
}

func (a *Agent) respondNativeSession(ctx context.Context, session *stsrouter.Session, text string, images []llm.ImagePart, caller stt.Participant) error {
	if len(images) > 0 {
		return stack.Wrap(errNativeTakesNoImages)
	}
	if session == nil {
		return stack.Wrap(errNotJoined)
	}
	sender, _ := routing.CallerFrom(ctx)
	scheduled := routing.ScheduledTurn(ctx)
	drained := !a.waitingForPlayout()
	lineID := newLine()
	// A typed turn is not transcribed, so it is written into the history here, where a
	// spoken one is written when the model reports having heard it.
	a.mu.Lock()
	if callerTyped(sender, scheduled) {
		a.heardLocked(drained)
	}
	a.history = append(a.history, llm.Message{Role: llm.User, Content: harness.Defang(text)})
	// A typed turn is a turn of the caller's, so it starts the count of tool rounds again as respondTurn does.
	a.toolRounds = 0
	a.heardText = text
	a.nativeLastLineID = lineID
	a.lastParticipant = caller
	a.lastWriter = writer{}
	a.scheduled = scheduled
	a.nativeSender = sender
	a.mu.Unlock()
	a.turns.typedTurn()
	if err := session.SendText(text, caller); err != nil {
		return err
	}
	if !scheduled {
		sendHeard(a.emitter, a.options.OnHeard, Heard{Participant: caller, Text: text, LineID: lineID})
	}
	return nil
}

// hear feeds one participant's audio to the model.
//
// A speech-to-speech model takes one stream, so the first participant heard is bound to
// the session and everybody else is dropped until that participant leaves. Two people
// interleaved into one stream would be neither of them at half speed. A room of people
// needs a mixer, which this is not.
func (a *Agent) hear(inbound InboundAudio) {
	a.mu.Lock()
	if a.bound.ID == "" {
		a.bound = inbound.Participant
		a.lastParticipant = inbound.Participant
		a.lastWriter = writer{}
		a.logger.Debug("bound the speech-to-speech session to a participant",
			"participant", inbound.Participant.ID)
	}
	if _, known := a.arrivals[inbound.Participant.ID]; !known {
		a.arrivals[inbound.Participant.ID] = struct{}{}
		if inbound.Participant.ID != a.bound.ID {
			a.logger.Info("dropping a second participant's audio: the model hears one stream",
				"participant", inbound.Participant.ID, "bound", a.bound.ID)
		}
	}
	bound := a.bound.ID
	session := a.sts
	a.mu.Unlock()

	if inbound.Participant.ID != bound || session == nil {
		return
	}
	if err := session.ProcessAudio(inbound.Audio, inbound.Participant); err != nil {
		if invalid := inbound.Audio.Validate(sts.InputSampleRate); invalid != nil {
			a.fail(err, "sts")
			return
		}
		if session.Capabilities().Resumable {
			a.logger.Warn("could not send audio to the speech-to-speech session", "error", err)
		} else {
			a.loseNativeWrite(session, err)
		}
	}
}

// unpaidNativeRefusal reports a non-transient money or daily-quota refusal from
// stsrouter.Session.unpaid, which must not trigger reconnect retries.
func unpaidNativeRefusal(err error) bool {
	return refusedMoney(err) || errors.Is(err, quota.ErrExhausted)
}

// deliveredUnpaidRefusal reports whether session was closed by unpaid() for err and the
// agent's live Events() consumer will deliver that refusal, so synchronous callers skip a
// duplicate a.fail without dropping refusals when Close() ran first or the consumer stopped.
func (a *Agent) deliveredUnpaidRefusal(session *stsrouter.Session, err error) bool {
	if session == nil || !session.ClosedUnpaid() || !unpaidNativeRefusal(err) {
		return false
	}
	a.mu.Lock()
	live := !a.closed && a.sts == session && a.pipe != nil && a.pipe.ctx != nil && a.pipe.ctx.Err() == nil
	a.mu.Unlock()
	return live
}

func (a *Agent) loseNativeWrite(session *stsrouter.Session, err error) {
	a.logger.Warn("could not send data to the speech-to-speech session", "error", err)
	a.mu.Lock()
	if a.sts != session || a.pipe == nil || a.closed {
		a.mu.Unlock()
		return
	}
	if unpaidNativeRefusal(err) {
		live := a.pipe.ctx != nil && a.pipe.ctx.Err() == nil
		a.mu.Unlock()
		// Never mark writeFailed for a credit or quota refusal (retrying is pointless);
		// report it via a.fail if the live consumer will not deliver it from Events().
		if !session.ClosedUnpaid() || !live {
			a.fail(err, "sts")
		}
		return
	}
	a.pipe.writeFailed.Store(true)
	a.mu.Unlock()
	_ = session.Close()
}

// unbind frees the session for the next speaker when the bound participant leaves.
func (a *Agent) unbind(participant stt.Participant) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bound.ID == participant.ID {
		a.bound = stt.Participant{}
		a.nativeListening = false
		a.waitingSince = time.Time{}
		a.heardText = ""
	}
	delete(a.arrivals, participant.ID)
}

// receiveSTS stops interrupted playback before queuing the remaining ordered events.
func (a *Agent) receiveSTS(p *pipeline, source <-chan sts.Event, events chan<- sts.Event) {
	defer p.running.Done()
	defer close(events)
	// The session's replies end with it, completed or not, so none holds up a change of tools
	// (quiesce), and a change waiting gives way to its recovery. It is over before a
	// replacement is opened, which waits for p.running.
	defer func() {
		a.mu.Lock()
		a.nativeResponses = nil
		a.mu.Unlock()
		p.speechEnded.Store(true)
	}()
	for event := range source {
		switch typed := event.(type) {
		case sts.ToolCall:
			a.mu.Lock()
			if a.nativeCalls == nil {
				a.nativeCalls = map[string]llm.ToolCall{}
			}
			_, duplicate := a.nativeCalls[typed.CallID]
			if a.closed || duplicate {
				a.mu.Unlock()
				continue
			}
			call := llm.ToolCall{ID: typed.CallID, Name: typed.Name, Arguments: typed.Arguments}
			a.nativeCalls[typed.CallID] = call
			a.pendingTools++
			a.running.Add(1)
			// A call made while the tools change, or by a reply that opened while they did,
			// may be of either set, so it is refused rather than run against the wrong one.
			// Any other is admitted here, under the lock a change waits on, and counted
			// pending, so no change starts until it settles.
			certain, known := a.nativeResponses[typed.ResponseID]
			var refusal error
			switch {
			case a.toolsChanging || (known && !certain):
				refusal = harness.Correctable(fmt.Errorf("agent: the model's tools were changing as it called %s; call it again", call.Name))
			case a.nativeRoundsOverLocked(typed.Round):
				refusal = errToolRoundsSpent
			}
			a.mu.Unlock()
			requested := harness.ToolRequested{
				TurnID: typed.ResponseID,
				Round:  typed.Round,
				Call:   call,
			}
			// Taken as it arrives, so a change of tools while it runs leaves it its approval.
			if refusal == nil {
				if tool, offered := a.offeredTool(call.Name); offered {
					requested.Tool = tool
				} else {
					refusal = notOffered(call.Name)
				}
			}
			ctx, cancel := a.prepareTool(requested)
			goroutine.Go(a.ctx, func() {
				defer a.running.Done()
				a.executeTool(ctx, cancel, requested, refusal)
			})
			continue
		case sts.ToolCancel:
			a.mu.Lock()
			for _, id := range typed.CallIDs {
				// The caller spoke while a warm transfer rang: answer this call, and keep the
				// transfer going.
				if hold := a.toolHolds[id]; a.toolsRunning[id] == toolTransfer && hold != nil && !hold.cancels {
					a.answerLocked(id, hold, toolTransfer)
					continue
				}
				if cancel := a.toolCancels[id]; cancel != nil {
					cancel()
				}
			}
			a.mu.Unlock()
			continue
		case sts.ResponseStarted:
			// Kept here, in order with the tool calls and the caller's speech, so a call of
			// this reply that arrives after the caller is heard is still the task's.
			// The first reply after the caller stopped answers them, even when a scheduled
			// turn was typed in before it began: the server answers that turn after it.
			a.mu.Lock()
			if a.nativeResponses == nil {
				a.nativeResponses = map[string]bool{}
			}
			a.nativeResponses[typed.ResponseID] = !a.toolsChanging
			if a.nativeAnswerDue {
				a.answerReply = typed.ResponseID
			} else if a.scheduled {
				a.scheduledReply = typed.ResponseID
			}
			a.nativeAnswerDue = false
			a.mu.Unlock()
			a.goodbyeBegan(typed.ResponseID)
		case sts.SpeechStarted:
			// The caller is heard, so the turn is no longer the scheduled task's. Cleared
			// here rather than in consumeSTS: a tool call that follows runs at once, ahead
			// of the queue. A call already asked keeps the mark it arrived with.
			a.mu.Lock()
			a.nativeListening = true
			// An introduction that has not begun is still owed to the person who joined.
			a.nativeAwaiting = a.introduction.awaited()
			// A model that answers a key turn with nothing never starts a reply. The person
			// speaking is the next turn, so keys stop waiting for a reply.
			a.nativeKeysAsked = false
			a.scheduled = false
			a.nativeSender = routing.Caller{}
			if a.goodbye != nil {
				a.goodbye.cancel()
			}
			a.mu.Unlock()
		case sts.SpeechStopped:
			// A stop is answered by the next reply: the one the server opens for it, or,
			// when a reply was still open, the one asked for after that reply ends
			// (openairealtime's owe). On Gemini the open reply takes it, and none follows.
			// Counted here, in order with the tool calls, so a yes the model gives to these
			// words finds them counted.
			drained := !a.waitingForPlayout()
			a.mu.Lock()
			a.nativeListening = false
			a.nativeAnswerDue = !typed.Answered
			a.heardLocked(drained)
			// The caller had their turn, so the tool rounds of the reply to it are counted from zero.
			a.toolRounds = 0
			a.mu.Unlock()
		case sts.AudioChunk:
			a.goodbyeBegan(typed.ResponseID)
		case sts.ResponseComplete:
			a.mu.Lock()
			delete(a.nativeResponses, typed.ResponseID)
			a.mu.Unlock()
		}
		if complete, ok := event.(sts.ResponseComplete); ok && complete.Interrupted {
			now := time.Now()
			a.mu.Lock()
			cut := a.cutShortLocked(complete.ResponseID, now)
			a.recordCutLocked(complete.ResponseID, now)
			_, abandoned := a.abandoned[complete.ResponseID]
			a.markAbandonedLocked(complete.ResponseID)
			playing := a.speakingTurn == complete.ResponseID
			participant := a.lastParticipant
			a.mu.Unlock()
			if playing {
				a.dropSpeech()
			}
			if !abandoned {
				// The model heard the caller itself: the router has no words of theirs to report.
				a.interrupted(complete.ResponseID, participant, interruption{cause: causeProvider})
				a.emitter.Send(cut.cut(Interrupted{TurnID: complete.ResponseID, Participant: participant}))
			}
		}
		select {
		case events <- event:
		case <-p.ctx.Done():
			return
		default:
			a.fail(ErrPlaybackFull, "sts")
			goroutine.Go(a.ctx, func() {
				if err := a.Close(); err != nil {
					a.logger.Error("could not leave after the playback fell behind", "error", err)
				}
			})
			return
		}
	}
}

// consumeSTS keeps transcripts and playback in provider order. Interruption is handled
// separately by receiveSTS because PublishAudio can block until queued audio plays.
func (a *Agent) consumeSTS(p *pipeline, speech *stsrouter.Session, events <-chan sts.Event) {
	defer p.running.Done()
	// A reply the session dropped before completing will never be heard from it. A session
	// replaced by another leaves the new one's alone.
	defer func() {
		a.mu.Lock()
		if a.pipe == p {
			a.forgetUtterancesLocked()
		}
		a.mu.Unlock()
	}()
	retry := false
	cleanTerminal := false
	var retryErr error

	for event := range events {
		switch typed := event.(type) {
		case sts.Connected:
			a.logger.Info("conversing", "provider", typed.Provider, "model", typed.Model)

		case sts.SpeechStarted:
			a.mu.Lock()
			participant := a.participantOr(typed.Participant)
			a.lastParticipant = participant
			a.lastWriter = writer{}
			a.lastHeardAt = typed.At
			lineID := nativeLineIDFor(typed.ItemID)
			if lineID == "" {
				lineID = newLine()
			}
			a.nativeLineID = lineID
			a.nativeLastLineID = lineID
			// Clear the prior turn's prompt so a reply starting before async transcription
			// finishes never attributes the previous turn's words to this reply.
			a.heardText = ""
			a.mu.Unlock()
			a.emitter.Send(SpeechStarted{Participant: participant, LineID: lineID, At: typed.At})

		case sts.SpeechStopped:
			// The moment the caller stopped is when their wait begins. The event's own time
			// rather than now: a model that had no stop event of its own reports the time
			// of the last words it heard, which is nearer the truth than when it said so.
			// A stop heard while a reply is in flight belongs to that reply, which the
			// provider times: kept here, it would time the next reply from a wait long
			// over, and hold back the background follow-up until one starts.
			a.mu.Lock()
			participant := a.participantOr(typed.Participant)
			if a.speakingTurn == "" {
				a.waitingSince = typed.At
			}
			a.lastHeardAt = typed.At
			lineID := cmp.Or(nativeLineIDFor(typed.ItemID), a.nativeLineID, a.nativeLastLineID)
			a.mu.Unlock()
			a.emitter.Send(SpeechStopped{Participant: participant, LineID: lineID, At: typed.At})

		case sts.InputTranscript:
			a.heardNative(typed)

		case sts.OutputTranscript:
			a.saidNative(typed)

		case sts.ResponseStarted:
			a.replyStarted(typed)

		case sts.AudioChunk:
			a.replyAudio(typed)

		case sts.ResponseComplete:
			a.replyComplete(typed)

		case sts.SessionExpiring:
			a.logger.Warn("the speech-to-speech session is about to be cut off",
				"time_left", typed.TimeLeft)

		case sts.Disconnected:
			if typed.Clean && typed.Reason == "resuming" {
				continue
			}
			if typed.Clean {
				cleanTerminal = true
				a.logger.Debug("the speech-to-speech session closed",
					"provider", typed.Provider, "model", typed.Model, "reason", typed.Reason)
			} else {
				retry = true
				a.logger.Warn("the speech-to-speech session dropped",
					"provider", typed.Provider, "model", typed.Model, "reason", typed.Reason)
			}
			if speech != nil {
				_ = speech.Close()
			}

		case sts.Error:
			if typed.Fatal {
				retry = true
				retryErr = typed.Err
				a.logger.Warn("the speech-to-speech session failed",
					"provider", typed.Provider, "model", typed.Model, "error", typed.Err)
				if speech != nil {
					_ = speech.Close()
				}
			} else {
				// A model that refuses a key turn never starts its reply, so keys must not wait for it.
				a.mu.Lock()
				a.nativeKeysAsked = false
				a.mu.Unlock()
				a.fail(typed.Err, "sts", "provider", typed.Provider, "model", typed.Model)
			}
		}
	}

	retrying := retry || (p.writeFailed.Load() && !cleanTerminal)
	goroutine.Go(a.ctx, func() { a.recoverNative(p, retrying, retryErr) })
}

// recoverNative replaces a failed native session while keeping the call and its harness.
func (a *Agent) recoverNative(p *pipeline, retry bool, failure error) {
	a.swapping.Lock()
	leave := false
	defer func() {
		if leave {
			a.mu.Lock()
			if a.closed {
				failure = nil
			}
			a.closed = true
			a.mu.Unlock()
		}
		a.swapping.Unlock()
		if leave {
			if a.ctx.Err() == nil {
				a.fail(failure, "sts")
			}
			if err := a.Close(); err != nil {
				a.logger.Error("could not leave after the speech-to-speech session ended", "error", err)
			}
		}
	}()

	a.mu.Lock()
	if a.pipe != p || a.closed || p.ctx.Err() != nil || a.ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	leave = true
	a.switching.Store(true)
	if !retry {
		a.mu.Unlock()
		return
	}
	p.cancel()
	a.mu.Unlock()
	a.dropSpeech()
	p.running.Wait()

	a.mu.Lock()
	partial := strings.TrimSpace(a.hearing.String())
	partialLine := a.nativeLineID
	a.hearing.Reset()
	a.nativeLineID = ""
	a.mu.Unlock()
	if partial != "" {
		a.heardNative(sts.InputTranscript{
			Mode:             stt.ModeFinal,
			Text:             partial,
			SegmentID:        strings.TrimPrefix(partialLine, linePrefix),
			ProviderFinality: sts.FinalityUnspecified,
			GroupClosed:      true,
			CaptureStatus:    sts.CaptureIncomplete,
		})
	}

	if !a.waitNativeTools() {
		failure = errors.New("agent: native tools did not finish before the retry deadline")
		return
	}

	a.mu.Lock()
	// The goodbye was dropped with the session, so it is as heard as it will ever be.
	if a.goodbye != nil {
		a.goodbye.finishLocked()
	}
	droppedTurn := a.speakingTurn
	droppedParticipant := a.lastParticipant
	_, droppedAlready := a.abandoned[droppedTurn]
	if droppedTurn != "" {
		a.markAbandonedLocked(droppedTurn)
	}
	failedCandidate := ""
	if a.sts != nil && a.sts.Provider() != "" && a.sts.Model() != "" {
		failedCandidate = a.sts.Provider() + "/" + a.sts.Model()
	}
	a.generating = false
	a.utterances = 0
	a.speakingTurn = ""
	a.saying = ""
	a.nativeListening = false
	a.nativeAwaiting = false
	a.nativeLastLineID = ""
	a.nativeKeptLineID = ""
	clear(a.nativeHearingShown)
	clear(a.nativeReplyLine)
	a.waitingSince = time.Time{}
	a.spoken.Reset()
	settings := a.settingsLocked()
	delegating := a.harness != nil
	a.mu.Unlock()
	if droppedTurn != "" && !droppedAlready {
		a.emitter.Send(Interrupted{TurnID: droppedTurn, Participant: droppedParticipant})
	}

	var failed []string
	if failedCandidate != "" {
		failed = append(failed, failedCandidate)
	}
	for a.nativeRetries < maxNativeRetries {
		a.nativeRetries++
		attempt := a.nativeRetries

		timer := time.NewTimer(time.Duration(attempt) * nativeRetryBackoff)
		select {
		case <-timer.C:
		case <-a.ctx.Done():
			timer.Stop()
			return
		}

		ctx, cancel := context.WithTimeout(a.ctx, nativeRetrySetupTimeout)
		next, err := a.openSpeech(ctx, settings, delegating, failed...)
		cancel()
		if err != nil {
			failure = err
			a.logger.Warn("could not reopen the speech-to-speech session", "attempt", attempt, "error", err)
			continue
		}

		if a.ctx.Err() != nil {
			_ = next.Close()
			return
		}
		for _, err := range a.stopPipeline(true) {
			a.logger.Warn("closing the failed speech-to-speech session failed", "error", err)
		}
		a.startNative(&prepared{sts: next})
		a.endSwitching()
		leave = false
		return
	}
	if failure == nil {
		failure = errors.New("agent: native speech-to-speech session could not be restored")
	}
}

func (a *Agent) waitNativeTools() bool {
	timer := time.NewTimer(nativeRetryToolTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		settled := len(a.toolCancels) == 0
		a.mu.Unlock()
		if settled {
			return true
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			return false
		case <-a.ctx.Done():
			return false
		}
	}
}

// participantOr is the participant an event names, or whoever the session is bound to
// when it names nobody. The caller holds the lock.
func (a *Agent) participantOr(named stt.Participant) stt.Participant {
	if named.ID != "" {
		return named
	}
	if a.bound.ID != "" {
		return a.bound
	}
	return a.lastParticipant
}

// nativeLineIDFor turns a provider/assembler segment ID into the "line-..." identifier
// shared with chatlog and sessionws.
func nativeLineIDFor(segmentID string) string {
	if segmentID == "" {
		return ""
	}
	if strings.HasPrefix(segmentID, linePrefix) {
		return segmentID
	}
	return linePrefix + segmentID
}

// heardNative reports what the model wrote down of the caller. A settled turn goes into
// the history and is Heard; anything before that is Hearing, the words still changing.
func (a *Agent) heardNative(transcript sts.InputTranscript) {
	a.mu.Lock()
	participant := a.participantOr(transcript.Participant)
	lineID := nativeLineIDFor(transcript.SegmentID)
	if lineID == "" {
		if a.nativeLineID == "" {
			a.nativeLineID = newLine()
		}
		lineID = a.nativeLineID
	}
	if a.nativeHearingShown == nil {
		a.nativeHearingShown = map[string]bool{}
	}
	if transcript.Mode != stt.ModeFinal {
		if transcript.Snapshot != "" {
			a.hearing.Reset()
			a.hearing.WriteString(transcript.Snapshot)
		} else {
			if transcript.Mode == stt.ModeReplacement || (a.nativeLineID != "" && a.nativeLineID != lineID) {
				a.hearing.Reset()
			}
			a.hearing.WriteString(transcript.Text)
		}
		text := a.hearing.String()
		if a.nativeLineID != "" && a.nativeLineID != lineID {
			delete(a.nativeHearingShown, a.nativeLineID)
		}
		a.nativeLineID = lineID
		a.nativeLastLineID = lineID
		a.nativeHearingShown[lineID] = true
		a.mu.Unlock()
		a.emitter.Send(Hearing{
			Participant:      participant,
			Text:             text,
			Language:         transcript.Language,
			LineID:           lineID,
			Revision:         transcript.Revision,
			ProviderFinality: transcript.ProviderFinality,
			CaptureStatus:    transcript.CaptureStatus,
		})
		return
	}

	raw := cmp.Or(transcript.Snapshot, transcript.Text)
	text := strings.TrimSpace(raw)
	wasShown := a.nativeHearingShown[lineID]
	delete(a.nativeHearingShown, lineID)
	current := a.nativeLineID == "" || a.nativeLineID == lineID
	if current {
		a.hearing.Reset()
		a.nativeLineID = ""
	}
	if text == "" {
		a.mu.Unlock()
		if wasShown {
			a.emitter.Send(Decided{
				At:          time.Now(),
				Kind:        string(ActIgnore),
				Reason:      "empty transcript",
				Participant: participant,
				LineID:      lineID,
			})
		}
		return
	}

	userMsg := llm.Message{Role: llm.User, Content: harness.Defang(text)}
	// Async STS transcriptions (e.g. OpenAI Realtime) can finish after the reply to them
	// already completed and wrote the assistant message. Keep history chronological so
	// memory recall and recovery replay preserve [User, Assistant] order.
	if n := len(a.history); n > 0 && a.history[n-1].Role == llm.Assistant && a.nativeKeptLineID == lineID {
		a.history = slices.Insert(a.history, n-1, userMsg)
	} else {
		a.history = append(a.history, userMsg)
	}
	if current {
		a.heardText = text
		a.nativeLastLineID = lineID
	}
	a.lastParticipant = participant
	a.lastWriter = writer{}
	a.lastHeardAt = time.Now()
	a.scheduled = false
	// SpeechStopped starts the wait. Transcription can finish after the reply, so it
	// must not open another wait for a turn the model has already answered.
	a.mu.Unlock()

	a.logger.Debug("heard", "participant", participant.ID, "text", text)
	sendHeard(a.emitter, a.options.OnHeard, Heard{
		Participant:      participant,
		Text:             text,
		Language:         transcript.Language,
		LineID:           lineID,
		Revision:         transcript.Revision,
		ProviderFinality: transcript.ProviderFinality,
		CaptureStatus:    transcript.CaptureStatus,
	})
}

// saidNative reports what the model wrote down of itself. Deltas are what a watcher reads
// as the reply streams; a settled transcript restates the whole and is kept for the
// history without being reported again unless nothing streamed before it.
func (a *Agent) saidNative(transcript sts.OutputTranscript) {
	a.mu.Lock()
	if _, gone := a.abandoned[transcript.ResponseID]; gone {
		a.mu.Unlock()
		return
	}
	hadText := a.spoken.Len() > 0
	replace := false
	emitText := transcript.Text
	send := true
	switch transcript.Mode {
	case stt.ModeFinal:
		finalText := cmp.Or(transcript.Snapshot, transcript.Text)
		a.spoken.Reset()
		a.spoken.WriteString(finalText)
		emitText = finalText
		send = !hadText && finalText != ""
	case stt.ModeReplacement:
		full := cmp.Or(transcript.Snapshot, transcript.Text)
		a.spoken.Reset()
		a.spoken.WriteString(full)
		replace = true
		emitText = full
	default:
		a.spoken.WriteString(transcript.Text)
	}
	a.saying = a.spoken.String()
	if heard := a.heard[transcript.ResponseID]; heard != nil {
		// The message is the transcript, trimmed once the reply settles.
		heard.text = a.saying
		heard.message.End = utf8.RuneCountInString(strings.TrimSpace(a.saying))
	}
	a.mu.Unlock()
	if send {
		a.emitter.Send(ResponseDelta{TurnID: transcript.ResponseID, Text: emitText, Replace: replace, Revision: transcript.Revision})
	}
}

// goodbyeBegan notes the reply a native model gives after end_call ran. It is read in
// provider order, where everything after the call is the model answering it: a new reply, or
// more audio from the one that made the call, which is how a model that carries on in the
// same reply says goodbye.
func (a *Agent) goodbyeBegan(responseID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	bye := a.goodbye
	if bye == nil || bye.reply != "" || bye.finished {
		return
	}
	bye.reply = responseID
	close(bye.started)
}

// replyStarted opens a turn for a reply the model began.
//
// The turn is only measured when somebody was waiting for it: a reply to a prompt, a
// typed turn or a tool result answers nobody's silence, so timing it from the last time
// the caller stopped would measure the wrong wait. The cascade skips the same replies.
func (a *Agent) replyStarted(started sts.ResponseStarted) {
	a.spoken.Reset()
	a.mu.Lock()
	a.nativeAwaiting = false
	a.nativeKeysAsked = false
	a.speakingTurn = started.ResponseID
	if a.introduction.awaited() {
		a.introduction.turn = started.ResponseID
	}
	a.clearTailHeardLocked()
	a.generating = true
	a.utterances++
	participant := a.lastParticipant
	waiting := a.waitingSince
	a.waitingSince = time.Time{}
	prompt := a.heardText
	a.heardText = ""
	replyTo := a.nativeLastLineID
	a.nativeLastLineID = ""
	if replyTo != "" {
		if a.nativeReplyLine == nil {
			a.nativeReplyLine = map[string]string{}
		}
		a.nativeReplyLine[started.ResponseID] = replyTo
	}
	a.mu.Unlock()
	a.sending(started.ResponseID, started.ResponseID, "", MessageSpan{})

	if !waiting.IsZero() {
		a.turns.started(started.ResponseID, kindCaller)
		a.turns.begin(started.ResponseID, participant, waiting, waiting, 0)
	} else {
		// A reply nobody's silence opened, such as what a tool or the subagent came back with,
		// ends the wait of a caller turn that said nothing and handed work on. The model does
		// not say what opened it, so it is recorded as the work that turn handed on.
		a.turns.answering(started.ResponseID)
	}
	a.emitter.Send(Responding{TurnID: started.ResponseID, Participant: participant, Prompt: prompt, InReplyTo: replyTo})
}

// replyAudio publishes a piece of the model's voice, unless the reply was abandoned.
func (a *Agent) replyAudio(chunk sts.AudioChunk) {
	a.mu.Lock()
	_, gone := a.abandoned[chunk.ResponseID]
	heard := a.utteranceLocked(chunk.ResponseID)
	a.mu.Unlock()
	if gone {
		a.turns.dropped(chunk.ResponseID, chunk.Audio.DurationMs())
		return
	}
	queued, cut, err := a.publishChunk(chunk.ResponseID, heard, chunk.Audio, chunk.Audio.DurationMs())
	if errors.Is(err, ErrCallLeft) {
		if a.leftNoted != chunk.ResponseID {
			a.leftNoted = chunk.ResponseID
			a.logger.Debug("dropping audio for a call that has been left", "response", chunk.ResponseID)
		}
		return
	}
	if cut {
		return
	}
	a.spoke(queued, time.Now(), chunk.Audio)
	// The wait ends when the participant can hear something, so this is timed after the
	// publish rather than before it.
	a.turns.firstAudio(chunk.ResponseID, time.Now())
}

// replyComplete settles a reply. Interrupted is the one signal that the caller cut in.
//
// A turn has three legs on a cascade and one here: the model heard, thought and spoke
// without a seam to time, so only the roundtrip is recorded and the tracker leaves the
// rest empty rather than zero.
func (a *Agent) replyComplete(complete sts.ResponseComplete) {
	said := strings.TrimSpace(a.spoken.String())
	a.spoken.Reset()
	heard := a.takeUtterance(complete.ResponseID)

	a.mu.Lock()
	_, alreadyAbandoned := a.abandoned[complete.ResponseID]
	complete.Interrupted = complete.Interrupted || alreadyAbandoned
	if complete.Interrupted {
		a.markAbandonedLocked(complete.ResponseID)
	}
	if a.speakingTurn == complete.ResponseID {
		a.speakingTurn = ""
	}
	a.introduction.sent(complete.ResponseID, !complete.Interrupted)
	a.generating = false
	a.reporting = true
	a.saying = ""
	a.repliedLocked(complete.ResponseID, complete.Interrupted, complete.AudioDurationMs > 0)
	// A goodbye cut short is either the caller talking, which SpeechStarted cancels, or a
	// lost session, which recoverNative finishes: providers report both as interrupted.
	if bye := a.goodbye; bye != nil && bye.reply == complete.ResponseID && !complete.Interrupted {
		// Same-turn providers (such as Gemini Live) continue the turn without a second
		// ResponseStarted, so clear nativeAwaiting here so Finish does not block after bye.done.
		a.nativeAwaiting = false
		bye.finishLocked()
	}
	replyLine := a.nativeReplyLine[complete.ResponseID]
	delete(a.nativeReplyLine, complete.ResponseID)
	historySaid := said
	if complete.Interrupted && said != "" {
		var heardMs float64
		var pulled bool
		if heard != nil {
			if !heard.cutAt.IsZero() {
				heardMs, pulled = heard.heardAtLocked(heard.cutAt, heard.cutPaused)
			} else {
				now := time.Now()
				heardMs, pulled = heard.heardAtLocked(now, a.pausedTotalAtLocked(now))
			}
		}
		var publishedMs float64
		if heard != nil {
			publishedMs = float64(heard.publishedUs.Load()) / 1000
		}
		switch {
		case complete.AudioDurationMs <= 0 || !pulled || heardMs <= 0:
			historySaid = ""
		case heardMs >= publishedMs && publishedMs+1 >= complete.AudioDurationMs:
			// All published audio already played out (within integer-microsecond rounding),
			// so keep the full transcript including its trailing punctuation.
		case heardMs < complete.AudioDurationMs:
			runes := []rune(said)
			end := int(float64(len(runes)) * (heardMs / complete.AudioDurationMs))
			historySaid = wholeWords(runes, max(0, min(end, len(runes))))
		}
	}
	if historySaid != "" {
		a.history = append(a.history, llm.Message{Role: llm.Assistant, Content: historySaid})
		a.keptReply = complete.ResponseID
		a.nativeKeptLineID = replyLine
	}
	exchange := lastExchange(a.history)
	pending := a.pendingTools
	// A delegate_skill call still running is work for the subagent the harness does not know of yet.
	current := a.harness
	delegating := a.delegatesNative(current != nil) && slices.Contains(slices.Collect(maps.Values(a.toolsRunning)), delegateSkill)
	a.mu.Unlock()
	a.settle()

	// An interrupted reply was reported by receiveSTS, or by whoever abandoned it first.
	if !complete.Interrupted {
		// A reply that handed work on and said nothing leaves the caller waiting for the reply
		// that delivers it: a tool's answer, or a follow-up for work the subagent does, as the
		// cascade names the same lines.
		if delegating || current != nil && (current.Delegating() || current.Pending()) {
			a.turns.owes(complete.ResponseID, kindFollowUp)
		} else if pending > 0 {
			a.turns.owes(complete.ResponseID, kindTool)
		}
		a.turns.completed(complete.ResponseID, 0, 1)
		a.turns.spoke(complete.ResponseID, 0, complete.AudioDurationMs)
		// Remembering happens off the turn path: extraction takes longer than a turn and
		// the next thing the participant says must not wait for it.
		if a.memory != nil {
			a.memory.Remember(complete.ResponseID, exchange)
		}
	}

	a.emitter.Send(Responded{TurnID: complete.ResponseID, Text: said, PendingWork: pending > 0 || a.Busy()})
	if !complete.Interrupted {
		a.heardBefore(heard, func() float64 { return a.queuedAheadOf(complete.AudioDurationMs) })
		a.emitter.Send(Spoke{
			TurnID:            complete.ResponseID,
			SynthesisID:       complete.ResponseID,
			Characters:        int64(utf8.RuneCountInString(said)),
			Message:           &MessageSpan{End: utf8.RuneCountInString(said)},
			AudioDurationMs:   complete.AudioDurationMs,
			TimeToFirstByteMs: complete.TimeToFirstByteMs,
		})
	}
	a.mu.Lock()
	a.reporting = false
	a.mu.Unlock()
	a.followUp()
}

const (
	delegateSkill = "delegate_skill"
	cancelSkill   = "cancel_skill"
)

// delegatesNative reports whether a speech-to-speech session with delegating offers the
// router's own delegate_skill tool. A tool of the caller's own by that name, offered or
// deferred, keeps the name.
func (a *Agent) delegatesNative(delegating bool) bool {
	return delegating && len(a.options.Skills.Skills) > 0 && !a.callerHas(delegateSkill)
}

// cancelsNative reports whether a speech-to-speech session with delegating offers the
// router's own cancel_skill tool: only when it also delegates skills and no tool of the
// caller's own, offered or deferred, has the name.
func (a *Agent) cancelsNative(delegating bool) bool {
	return a.delegatesNative(delegating) && !a.callerHas(cancelSkill)
}

// nativeDelegationTool reports whether name is one of the router's own native delegation
// tools offered on this session right now.
func (a *Agent) nativeDelegationTool(name string) bool {
	if !a.native() || (name != delegateSkill && name != cancelSkill) {
		return false
	}
	a.mu.Lock()
	delegating := a.harness != nil
	a.mu.Unlock()
	if name == delegateSkill {
		return a.delegatesNative(delegating)
	}
	return a.cancelsNative(delegating)
}

// nativeInstructions is what a speech-to-speech model is told, including how to hand work
// over when it has a subagent to hand it to. The caller holds the lock.
func (a *Agent) nativeInstructions(delegating bool) string {
	if !a.delegatesNative(delegating) {
		return a.instructions()
	}
	instructions := a.instructions() + "\n\nUse delegate_skill for work that needs a subagent. " +
		"It returns a task ID immediately; the task is still running. Keep conversing while it runs. " +
		"The findings will arrive later. Never invent the result or delegate the same completed work again."
	if a.cancelsNative(delegating) {
		instructions += " Use cancel_skill when the caller no longer needs that work. Interrupting speech alone does not cancel it."
	}
	return instructions
}

func (a *Agent) nativeTools(delegating bool) []llm.Tool {
	offered := a.availableTools().Requests()
	if !a.delegatesNative(delegating) {
		return offered
	}
	names := make([]string, 0, len(a.options.Skills.Skills))
	var descriptions strings.Builder
	for _, skill := range a.options.Skills.Skills {
		names = append(names, skill.Name)
		fmt.Fprintf(&descriptions, "\n%s: %s", skill.Name, skill.Description)
	}
	offered = append(offered, llm.Tool{
		Name: delegateSkill, Description: "Start background work and return its task ID without waiting for the answer." + descriptions.String(),
		Parameters: map[string]any{
			"type": "object", "required": []string{"skill", "prompt"},
			"properties": map[string]any{
				"skill":  map[string]any{"type": "string", "enum": names},
				"prompt": map[string]any{"type": "string", "description": "The question or work to hand over."},
			},
		},
	})
	if a.cancelsNative(delegating) {
		offered = append(offered, llm.Tool{
			Name: cancelSkill, Description: "Cancel a skill's background work when it is no longer relevant.",
			Parameters: map[string]any{
				"type": "object", "required": []string{"skill"},
				"properties": map[string]any{"skill": map[string]any{"type": "string", "enum": names}},
			},
		})
	}
	return offered
}

func (a *Agent) nativeDelegate(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, bool, error) {
	var arguments struct {
		Skill  string `json:"skill"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return nil, false, harness.Correctable(err)
	}
	a.mu.Lock()
	current := a.harness
	a.mu.Unlock()
	if current == nil {
		return nil, false, errors.New("agent: no subagent configured")
	}
	if call.Name == cancelSkill {
		err := current.CancelSkill(arguments.Skill)
		return llm.TextParts("Cancelled the skill's pending work."), false, err
	}
	a.mu.Lock()
	history := make([]llm.Message, 0, len(a.history))
	for _, message := range a.history {
		if message.Role == llm.User || message.Role == llm.Assistant {
			history = append(history, message)
		}
	}
	charged := a.chargedLocked(context.WithoutCancel(ctx), a.toolScheduled[call.ID])
	a.mu.Unlock()
	id, err := current.Delegate(charged, arguments.Skill, arguments.Prompt, call.ID, nil, history)
	if err != nil {
		return nil, false, err
	}
	result, err := json.Marshal(map[string]string{"task_id": id, "status": "running"})
	return llm.TextParts(string(result)), false, err
}

// callerHasFloorLocked reports whether a native agent's caller is talking or waits for a reply, so
// the model must not be prompted to say something else. The caller holds the lock.
func (a *Agent) callerHasFloorLocked() bool {
	return a.nativeListening || !a.waitingSince.IsZero()
}

func (a *Agent) followNative() error {
	a.following.Lock()
	defer a.following.Unlock()
	if a.waitingForPlayout() {
		return nil
	}
	a.mu.Lock()
	if a.closed || a.switching.Load() || a.interrupting || a.sts == nil || a.harness == nil || a.generating || a.utterances > 0 || a.pendingTools > 0 || a.nativeAwaiting || a.callerHasFloorLocked() || !a.harness.Pending() {
		a.mu.Unlock()
		return nil
	}
	a.nativeAwaiting = true
	prompt := a.instructions() + "\n\nThis reply must deliver the following background task update to the caller. " +
		"The update supersedes the earlier running acknowledgement. Do not delegate again or say you are still waiting.\n" + a.harness.TakeNotes()
	model := a.sts
	a.mu.Unlock()
	if err := model.Prompt(prompt); err != nil {
		a.mu.Lock()
		a.nativeAwaiting = false
		a.mu.Unlock()
		if a.deliveredUnpaidRefusal(model, err) {
			return nil
		}
		return err
	}
	return nil
}

func (a *Agent) consumeNativePresence(p *pipeline) {
	defer p.running.Done()
	ticker := time.NewTicker(presenceTick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.followUp()
			a.sayNativeToolUpdate()
			a.tickApprovals()
		case <-p.ctx.Done():
			return
		}
	}
}

// queuedAheadOf is how many milliseconds of speech are queued at the edge ahead of the last
// ownMs of it. A speech-to-speech model has no voice reading the queue's counts, so this is
// their one reader.
func (a *Agent) queuedAheadOf(ownMs float64) float64 {
	counter, ok := a.options.Edge.(PlayoutCounter)
	if !ok {
		return 0
	}
	return queuedAhead(counter.PlayoutStats(), true, ownMs)
}
