package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// composePrefix names a request for a line the agent says between replies. No audio is
// gated on it: the line, if it is said at all, is said under a turn of its own.
const composePrefix = "compose-"

// composeTimeout is how long a composed line other than an update may take. One said late is worse than none:
// by then the moment it was written for has usually passed.
const composeTimeout = 3 * time.Second

// updateTimeout is how long the model may take to write an update line. It is longer than composeTimeout, since a late
// line is still useful while the caller waits for the same work.
const updateTimeout = 10 * time.Second

// composeNote asks for the line and nothing else. It ends the conversation for that one
// request and is never kept.
const composeNote = "Write only the one short sentence you would say to the caller right now, " +
	"in your own words, fitted to this conversation and unlike anything you have already " +
	"said, with no markup. %s"

// What a composed line is for.
const (
	holdPurpose = "You have just started on what they asked and have said nothing yet: " +
		"tell them what you are doing, so they are not left in silence."
	updatePurpose = "They have heard nothing for a while and what they asked for is still " +
		"being worked on: tell them it is still going, in terms of what they asked for."
	idlePurpose = "Nobody has said anything for a while: check whether they are still " +
		"there or want anything else."
	// answerPurpose is the same silence after a question the caller has not answered.
	answerPurpose = "They have not answered your question: check they are still there, and " +
		"offer to wait if they need a moment. Do not repeat the whole question."
	// greetPurpose takes the greeting the agent was configured with.
	greetPurpose = "The call has just started and nobody has spoken: greet them with your own " +
		"variation of this greeting, keeping what it says and about as long: %s"
)

// compose asks the reply model for one line to say at a moment the agent chose rather
// than the caller, such as telling someone kept waiting that their answer is on its way.
// The model reads the conversation so far but is given no tools, and nothing of the
// request is kept: the line joins the history only once it has been said. aside is what
// was heard on the caller's line that the floor ruled no turn of theirs (converse.peekAside),
// which the line is written in view of, as a reply is (asideNote): a caller who gave their
// zip over the agent and went quiet is not asked whether they are still there as if they
// had said nothing.
//
// A native agent has no text model to ask, so it is never given a line.
func (a *Agent) compose(ctx context.Context, purpose, aside string) (string, error) {
	if a.native() {
		return "", nil
	}

	a.mu.Lock()
	if a.closed || a.llm == nil {
		a.mu.Unlock()
		return "", errors.New("agent: not joined")
	}
	history := append(append(withOpenCallsAnswered(a.replayLocked()), a.lateResults...),
		llm.Message{Role: llm.User, Content: joinNotes(fmt.Sprintf(composeNote, purpose), asideNote(aside))})
	instructions := a.instructions()
	model, overwrites := a.llm, a.options.Overwrites
	a.mu.Unlock()

	timeout := composeTimeout
	if purpose == updatePurpose {
		timeout = updateTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stream, err := model.Create(ctx, llm.ResponseParams{
		ID:              composePrefix + turnStamp(),
		Purpose:         "compose",
		Instructions:    instructions,
		Input:           history,
		MaxOutputTokens: a.options.MaxTokens,
		PromptCacheKey:  a.options.ConfigID,
	}.Overwrite(overwrites))
	if err != nil {
		return "", err
	}
	response, err := llm.Collect(stream)
	if err != nil {
		return "", err
	}

	var directions tts.Directions
	line := strings.TrimSpace(directions.Add(response.OutputText) + directions.Flush())
	// The line is spoken as it is, past the filter that acts on a reply's skill tags.
	if strings.Contains(line, "<") {
		return "", fmt.Errorf("agent: a composed line carried markup: %q", line)
	}
	return line, nil
}

// updateRequest is a request for an update line that is not said or dropped yet.
type updateRequest struct {
	asked  time.Time
	cancel context.CancelFunc
}

// composingLocked reports whether a line the agent chose to say is pending. While one is, the agent asks for
// no other line and Busy is true. An update counts as pending for composeTimeout only, although the model may take
// updateTimeout to write it. Agent.mu must be held.
func (a *Agent) composingLocked() bool {
	return a.composing || a.update != nil && time.Since(a.update.asked) < composeTimeout
}

// dropUpdateLocked cancels the request for an update line, so the line is never said. Agent.mu must be held.
func (a *Agent) dropUpdateLocked() {
	if a.update != nil {
		a.update.cancel()
		a.update = nil
	}
}

// dropUpdate is dropUpdateLocked for a caller that does not hold Agent.mu.
func (a *Agent) dropUpdate() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dropUpdateLocked()
}

// hurryUpdateLocked drops an update line that is not said composeTimeout after it was asked for. It is called when
// the work changes, since the caller must not hear old news about it. Agent.mu must be held.
func (a *Agent) hurryUpdateLocked() {
	update := a.update
	if update == nil {
		return
	}
	left := composeTimeout - time.Since(update.asked)
	if left <= 0 {
		// A timer would first have to take the lock, and a line that is already written could take it before that.
		a.dropUpdateLocked()
		return
	}
	time.AfterFunc(left, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.update == update {
			a.dropUpdateLocked()
		}
	})
}

// withOpenCallsAnswered answers the calls history ends on that are still running, for a
// request sent before they finish: a provider refuses a conversation that replays a call
// without its result.
func withOpenCallsAnswered(history []llm.Message) []llm.Message {
	for _, call := range openCalls(history) {
		history = append(history, llm.Message{Role: llm.ToolResult, ToolCallID: call.ID, Content: stillRunning})
	}
	return history
}
