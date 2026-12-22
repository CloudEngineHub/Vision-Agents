package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// orderedRecorder lists the writes about turns in the order they reach the writer, since the writer
// runs them in that order. A held recorder keeps the first row back until release is closed,
// as a slow goroutine would.
type orderedRecorder struct {
	heldRecorder
	writes []string
	// rowArrived is closed when the held row reaches the recorder.
	rowArrived chan struct{}
	release    chan struct{}
	rowSeen    bool
}

func newOrderedRecorder(held bool) *orderedRecorder {
	r := &orderedRecorder{}
	if held {
		r.rowArrived, r.release = make(chan struct{}), make(chan struct{})
	}
	return r
}

func (r *orderedRecorder) Responding(row store.AgentResponse) {
	r.mu.Lock()
	first := !r.rowSeen
	r.rowSeen = true
	r.mu.Unlock()
	if first && r.rowArrived != nil {
		close(r.rowArrived)
		<-r.release
	}
	r.heldRecorder.Responding(row)
	r.wrote("row %s %s", row.ID, row.Said)
}

func (r *orderedRecorder) Item(item store.AgentResponseItem) {
	r.heldRecorder.Item(item)
	r.wrote("%s %s #%d", item.Kind, item.ResponseID, item.Ordinal)
}

func (r *orderedRecorder) Responded(customerID, id, status, failure, failureCode string, at time.Time) {
	r.heldRecorder.Responded(customerID, id, status, failure, failureCode, at)
	r.wrote("%s %s", status, id)
}

func (r *orderedRecorder) wrote(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, fmt.Sprintf(format, args...))
}

func (r *orderedRecorder) written() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.writes...)
}

// askedTurn is the response a caller claims for its question before it asks the model, as
// Respond and RespondCommand do.
var askedTurn = persistent.Turn{ResponseID: "response-1", QuestionResponseID: "response-1"}

const (
	commandA = "command-a"
	question = "Is invoice 7 paid?"
	// The question the SessionSuite rows ask, and the answer the model gives.
	firstQuestion = "First question"
	paidAnswer    = "Yes, on the 3rd."
)

// heldWhileTheTurnGoesOn opens the caller's turn as Respond does and holds its row on the way
// to the writer. While the row is held, it runs meanwhile (the turn's events, or the end of the
// session). It returns the writes in the order they reached the writer.
func (s *RecordSuite) heldWhileTheTurnGoesOn(meanwhile func()) []string {
	recorder := newOrderedRecorder(true)
	s.session.records = recorder
	s.session.claim(askedTurn)

	opened := make(chan string, 1)
	go func() { opened <- s.session.openAskedTurn("turn-1", question) }()
	s.within(recorder.rowArrived, "the turn's row never reached the writer")
	released := false
	defer func() {
		if !released {
			close(recorder.release)
		}
	}()
	// Every write about a turn takes turnsMu first, so while the row's opener holds it nothing
	// can overtake the row. When it does not, the turn's events run to their end before the row
	// is let through, with no timer that a slow runner could outlast.
	rowHoldsTheTurn := !s.session.turnsMu.TryLock()
	if !rowHoldsTheTurn {
		s.session.turnsMu.Unlock()
	}
	done := make(chan struct{})
	go func() {
		meanwhile()
		close(done)
	}()
	if !rowHoldsTheTurn {
		s.within(done, "the turn's events never reached the writer")
	}
	released = true
	close(recorder.release)
	s.within(done, "the turn never finished recording")
	s.within(waitFor(opened), "the caller never got its turn back")
	s.session.unclaim()
	return recorder.written()
}

// within fails the test unless finished is closed within a few seconds.
func (s *RecordSuite) within(finished <-chan struct{}, message string) {
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		s.Require().Fail(message)
	}
}

// waitFor returns a channel that is closed once opened has received a value.
func waitFor(opened <-chan string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		<-opened
		close(done)
	}()
	return done
}

func (s *RecordSuite) TestAnAnswerThatArrivesWhileTheRowIsOnItsWayIsRecordedOnTheRow() {
	writes := s.heldWhileTheTurnGoesOn(func() {
		s.took(
			agent.Responding{TurnID: "turn-1", Prompt: question},
			agent.Responded{TurnID: "turn-1", Text: paidAnswer},
		)
	})

	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"answer response-1 #1",
		"completed response-1",
	}, writes)
}

func (s *RecordSuite) TestATurnCancelledWhileItsRowIsOnItsWayIsCancelledOnTheRow() {
	writes := s.heldWhileTheTurnGoesOn(func() {
		s.took(
			agent.Responding{TurnID: "turn-1", Prompt: question},
			agent.Interrupted{TurnID: "turn-1"},
		)
	})

	s.Equal([]string{"row response-1 " + question, "said response-1 #0", "cancelled response-1"}, writes)
}

func (s *RecordSuite) TestATurnThatFailsWhileItsRowIsOnItsWayFailsOnTheRow() {
	writes := s.heldWhileTheTurnGoesOn(func() {
		s.took(
			agent.Responding{TurnID: "turn-1", Prompt: question},
			agent.Error{Context: "llm", Err: errors.New("upstream is down")},
		)
	})

	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"error response-1 #1",
		"failed response-1",
	}, writes)
}

func (s *RecordSuite) TestASessionThatEndsWhileATurnsRowIsOnItsWayCancelsTheRow() {
	writes := s.heldWhileTheTurnGoesOn(s.session.abandonTurns)

	s.Equal([]string{"row response-1 " + question, "said response-1 #0", "cancelled response-1"}, writes)
}

// finishedBeforeItWasOpened runs the whole turn on the event goroutine first, and only then lets the
// caller that asked for the turn open it. It returns the response id the caller gets.
func (s *RecordSuite) finishedBeforeItWasOpened(claimed persistent.Turn, ended ...Event) (string, *orderedRecorder) {
	recorder := newOrderedRecorder(false)
	s.session.records = recorder
	s.session.claim(claimed)
	s.took(append([]Event{agent.Responding{TurnID: "turn-1", Prompt: question}}, ended...)...)
	responseID := s.session.openAskedTurn("turn-1", question)
	s.session.unclaim()
	return responseID, recorder
}

func (s *RecordSuite) TestATurnAnsweredBeforeItsCallerOpenedItIsRecordedOnce() {
	responseID, recorder := s.finishedBeforeItWasOpened(askedTurn, agent.Responded{TurnID: "turn-1", Text: paidAnswer})

	s.Equal("response-1", responseID, "the caller is handed the response its turn was recorded as")
	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"answer response-1 #1",
		"completed response-1",
	}, recorder.written(), "no second row asks the question again")
}

func (s *RecordSuite) TestATurnCancelledBeforeItsCallerOpenedItIsRecordedOnce() {
	responseID, recorder := s.finishedBeforeItWasOpened(askedTurn, agent.Interrupted{TurnID: "turn-1"})

	s.Equal("response-1", responseID)
	s.Equal([]string{"row response-1 " + question, "said response-1 #0", "cancelled response-1"}, recorder.written())
}

func (s *RecordSuite) TestATurnThatFailedBeforeItsCallerOpenedItIsRecordedOnce() {
	responseID, recorder := s.finishedBeforeItWasOpened(askedTurn, agent.Error{Context: "llm", Err: errors.New("upstream is down")})

	s.Equal("response-1", responseID)
	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"error response-1 #1",
		"failed response-1",
	}, recorder.written())
}

func (s *RecordSuite) TestATurnTheSessionEndedBeforeItsCallerOpenedItIsRecordedOnce() {
	recorder := newOrderedRecorder(false)
	s.session.records = recorder
	s.session.claim(askedTurn)
	s.took(agent.Responding{TurnID: "turn-1", Prompt: question})
	s.session.abandonTurns()
	responseID := s.session.openAskedTurn("turn-1", question)
	s.session.unclaim()

	s.Equal("response-1", responseID)
	s.Equal([]string{"row response-1 " + question, "said response-1 #0", "cancelled response-1"}, recorder.written())
}

// A reply that delivers the turn's tool results ends it under the reply's own turn id.
func (s *RecordSuite) TestATurnContinuedAndAnsweredBeforeItsCallerOpenedItIsRecordedOnce() {
	responseID, recorder := s.finishedBeforeItWasOpened(askedTurn,
		agent.Responded{TurnID: "turn-1", Text: "Let me check.", PendingWork: true},
		agent.Responding{TurnID: "turn-2", Continues: "turn-1"},
		agent.Responded{TurnID: "turn-2", Text: paidAnswer},
	)

	s.Equal("response-1", responseID)
	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"answer response-1 #1",
		"answer response-1 #2",
		"completed response-1",
	}, recorder.written())
}

// A turn typed into a call claims no response, because a turn said aloud could be opened first and take it.
func (s *RecordSuite) TestATurnWithNoClaimedResponseAnsweredBeforeItsCallerOpenedItIsRecordedOnce() {
	responseID, recorder := s.finishedBeforeItWasOpened(persistent.Turn{}, agent.Responded{TurnID: "turn-1", Text: paidAnswer})

	s.Require().Len(recorder.responses, 1, "no second row asks the question again")
	opened := recorder.responses[0].ID
	s.NotEmpty(opened, "a claim with no response gives the row an id of its own")
	s.Equal(opened, responseID, "the caller is handed the response its turn was recorded as")
	s.Equal([]string{
		"row " + opened + " " + question,
		"said " + opened + " #0",
		"answer " + opened + " #1",
		"completed " + opened,
	}, recorder.written())
}

// The controls below pin how a turn with no race in it is recorded: the caller opens its
// turn before anything else happens to it.

// opensThen opens the caller's turn as Respond does, then hands the session the rest of it.
func (s *RecordSuite) opensThen(events ...Event) (string, []string) {
	recorder := newOrderedRecorder(false)
	s.session.records = recorder
	s.session.claim(askedTurn)
	responseID := s.session.openAskedTurn("turn-1", question)
	s.session.unclaim()
	s.took(append([]Event{agent.Responding{TurnID: "turn-1", Prompt: question}}, events...)...)
	return responseID, recorder.written()
}

func (s *RecordSuite) TestASlowAnswerIsRecordedOnTheRowItsCallerOpened() {
	responseID, writes := s.opensThen(
		agent.ToolStarted{TurnID: "turn-1", ID: "call-1", Tool: "invoices"},
		agent.ToolRan{TurnID: "turn-1", ID: "call-1", Tool: "invoices", Result: "paid"},
		agent.Responded{TurnID: "turn-1", Text: paidAnswer},
	)

	s.Equal("response-1", responseID)
	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"tool_call response-1 #1",
		"tool_result response-1 #2",
		"answer response-1 #3",
		"completed response-1",
	}, writes)
}

func (s *RecordSuite) TestATurnCancelledAfterItsCallerOpenedItIsCancelled() {
	responseID, writes := s.opensThen(agent.Interrupted{TurnID: "turn-1"})

	s.Equal("response-1", responseID)
	s.Equal([]string{"row response-1 " + question, "said response-1 #0", "cancelled response-1"}, writes)
}

func (s *RecordSuite) TestATurnThatFailsAfterItsCallerOpenedItFails() {
	responseID, writes := s.opensThen(agent.Error{Context: "llm", Err: errors.New("upstream is down")})

	s.Equal("response-1", responseID)
	s.Equal([]string{
		"row response-1 " + question,
		"said response-1 #0",
		"error response-1 #1",
		"failed response-1",
	}, writes)
}

// finishes waits until the turn's end reached the writer. A command reads as completed before
// that, so the writes are what to wait on.
func (s *SessionSuite) finishes(recorder *orderedRecorder, responseID string) {
	s.eventually(func() bool {
		return slices.Contains(recorder.written(), "completed "+responseID)
	}, "the turn should finish")
}

func (s *SessionSuite) TestACommandTurnIsRecordedOnTheResponseItNames() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.commands()

	_, responseID, err := running.RespondCommand(s.ctx, commandA, firstQuestion, "", nil, options.LLM{})
	s.Require().NoError(err)
	s.gated.answers(1)
	s.finishes(recorder, responseID)

	s.Equal([]string{
		"row " + responseID + " First question",
		"said " + responseID + " #0",
		"answer " + responseID + " #1",
		"completed " + responseID,
	}, recorder.written())
}

// A question asked without a command id is written to Chat under the response id it claimed,
// so its row must use that same id.
func (s *SessionSuite) TestAQuestionWithoutACommandIsRecordedOnTheResponseItClaimed() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(true)

	responseID, err := running.Respond(s.ctx, firstQuestion, nil, options.LLM{})
	s.Require().NoError(err)
	s.gated.answers(1)
	s.finishes(recorder, responseID)

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	s.Require().Len(recorder.responses, 1)
	s.Equal(responseID, recorder.responses[0].QuestionResponseID, "the row is the response the question claimed")
}

// textSession opens a text session on the suite's recorder, which keeps the conversation
// when persisted is true (so a question claims the response it is recorded as).
func (s *SessionSuite) textSession(persisted bool) *Session {
	running, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CustomerID: "acme", Text: true,
		PersistConversation: persisted, LLMTarget: "en-low-latency"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = running.Close() })
	return running
}

// holdsNothingAfterTheCaller says the session keeps no claim and no ended turns once the
// caller that made them has returned.
func (s *SessionSuite) holdsNothingAfterTheCaller(running *Session) {
	running.turnsMu.Lock()
	defer running.turnsMu.Unlock()
	s.Nil(running.claimed, "a claim outlived the caller that made it")
	s.Nil(running.endedWhileAsking, "the session still keeps turns that ended after its caller returned")
}

// completedTurns is the writes that finished a turn, whichever response it was.
func completedTurns(recorder *orderedRecorder) []string {
	return slices.DeleteFunc(recorder.written(), func(write string) bool { return !strings.HasPrefix(write, "completed ") })
}

// answersWhenAsked has the agent answer a turn as soon as its caller has asked for it, and waits
// until the turn is recorded as finished, before the caller opens it. The result says whether the
// session reached that point, so a row cannot pass with the hook never called.
func (s *SessionSuite) answersWhenAsked(running *Session, recorder *orderedRecorder) *bool {
	answered := new(bool)
	running.afterAsk = func(string) {
		s.gated.answers(1)
		s.eventually(func() bool { return len(completedTurns(recorder)) > 0 }, "the turn should finish before its caller opens it")
		*answered = true
	}
	return answered
}

func (s *SessionSuite) TestAQuestionTheModelRefusedLeavesNoClaimForTheAgentsNextTurn() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(true)

	_, err := running.Respond(s.ctx, "what is this", []llm.ImagePart{{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}, options.LLM{})
	s.Require().ErrorIs(err, agent.ErrCannotSeeImages)
	running.record(agent.Responding{TurnID: agentsOwnTurn})

	recorder.mu.Lock()
	responses := append([]store.AgentResponse(nil), recorder.responses...)
	recorder.mu.Unlock()
	s.Require().Len(responses, 1)
	s.Empty(responses[0].QuestionResponseID, "the agent's own turn asked no question")
	s.holdsNothingAfterTheCaller(running)
}

// agentsOwnTurn is a turn the agent starts by itself, with no caller asking for it.
const agentsOwnTurn = "agent-own-turn"

// turnWhileCancelling has the agent start a turn of its own while the conversation cancels a
// reply that never started. A claim its caller still held then would be taken by that turn.
type turnWhileCancelling struct {
	session *Session
	started atomic.Bool
}

func (t *turnWhileCancelling) Publish(event Event) {
	if update, ok := event.(persistent.Updated); ok && update.Message.State == "cancelled" && t.started.CompareAndSwap(false, true) {
		t.session.record(agent.Responding{TurnID: agentsOwnTurn})
	}
}

// startsATurnWhenCancelled has the next session manager opens start a turn of the agent's own
// when its conversation cancels a reply.
func startsATurnWhenCancelled(manager *Manager) *turnWhileCancelling {
	hook := &turnWhileCancelling{}
	manager.options.AgentLog = func(created *Session) publish.Publisher[Event] {
		hook.session = created
		return hook
	}
	return hook
}

// withNoRoomForItsFile brings a file larger than a conversation has room for, so the agent
// refuses the turn after its caller claimed a response.
func withNoRoomForItsFile(ctx context.Context) context.Context {
	return agent.WithDocument(ctx, agent.Document{ID: "manual", Name: "manual.txt", Text: strings.Repeat("a", agent.MaxDocumentRunes+1)})
}

// agentsOwnRow is the row of the turn the agent started by itself.
func agentsOwnRow(recorder *orderedRecorder) store.AgentResponse {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, row := range recorder.responses {
		if row.Said == "" {
			return row
		}
	}
	return store.AgentResponse{}
}

func (s *SessionSuite) TestATurnTheAgentStartsWhileARefusedQuestionIsCancelledTakesNoClaim() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	cancelling := startsATurnWhenCancelled(s.manager)
	running := s.textSession(true)

	_, err := running.Respond(withNoRoomForItsFile(s.ctx), question, nil, options.LLM{})

	s.Require().ErrorIs(err, agent.ErrNoRoomForDocument)
	s.Require().True(cancelling.started.Load(), "the agent should have started its turn while the question was cancelled")
	own := agentsOwnRow(recorder)
	s.Require().NotEmpty(own.ID, "the agent's own turn should have a row")
	s.Empty(own.QuestionResponseID, "the agent's own turn asked no question")
}

func (s *SessionSuite) TestATurnTheAgentStartsWhileARefusedCommandIsCancelledTakesNoClaim() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	cancelling := startsATurnWhenCancelled(s.manager)
	running := s.commands()

	_, _, err := running.RespondCommand(withNoRoomForItsFile(s.ctx), commandA, question, "", nil, options.LLM{})

	s.Require().ErrorIs(err, agent.ErrNoRoomForDocument)
	s.Require().True(cancelling.started.Load(), "the agent should have started its turn while the command was cancelled")
	own := agentsOwnRow(recorder)
	s.Require().NotEmpty(own.ID, "the agent's own turn should have a row")
	s.Empty(own.QuestionResponseID, "the agent's own turn asked no question")
}

func (s *SessionSuite) TestRespondKeepsNoClaimAndNoEndedTurnsOnceItReturned() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(true)

	responseID, err := running.Respond(s.ctx, firstQuestion, nil, options.LLM{})
	s.Require().NoError(err)
	s.gated.answers(1)
	s.finishes(recorder, responseID)

	s.holdsNothingAfterTheCaller(running)
}

func (s *SessionSuite) TestRespondCommandKeepsNoClaimAndNoEndedTurnsOnceItReturned() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.commands()

	_, responseID, err := running.RespondCommand(s.ctx, commandA, firstQuestion, "", nil, options.LLM{})
	s.Require().NoError(err)
	s.gated.answers(1)
	s.finishes(recorder, responseID)

	s.holdsNothingAfterTheCaller(running)
}

func (s *SessionSuite) TestAFollowUpKeepsNoClaimAndNoEndedTurnsOnceItReturned() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(true)

	s.Require().NoError(running.FollowUp(s.ctx, "follow-1", "Remind them to stretch", nil))
	s.gated.answers(1)
	s.eventually(func() bool { return len(completedTurns(recorder)) > 0 }, "the turn should finish")

	s.holdsNothingAfterTheCaller(running)
}

func (s *SessionSuite) TestAFollowUpAnsweredBeforeItsCallerOpenedItIsOneRow() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(true)
	answered := s.answersWhenAsked(running, recorder)

	s.Require().NoError(running.FollowUp(s.ctx, "follow-1", "Remind them to stretch", nil))
	s.True(*answered, "the agent should have answered before the follow-up was opened")

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	s.Len(recorder.responses, 1, "no second row asks the follow-up again")
}

// A session that keeps no conversation claims no response, so only the ended turns tell the
// caller's open that the turn is already recorded.
func (s *SessionSuite) TestAQuestionWithoutChatAnsweredBeforeItsCallerOpenedItIsOneRow() {
	s.persists()
	recorder := newOrderedRecorder(false)
	s.manager.records = recorder
	running := s.textSession(false)
	answered := s.answersWhenAsked(running, recorder)

	responseID, err := running.Respond(s.ctx, firstQuestion, nil, options.LLM{})
	s.Require().NoError(err)
	s.True(*answered, "the agent should have answered before the question was opened")

	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	s.Require().Len(recorder.responses, 1, "no second row asks the question again")
	s.Equal(recorder.responses[0].ID, responseID)
}

// openTurn serves a follow-up, which claims no response, so the turn's end is found among the
// ended ones whether or not its caller asked for an answer.
func (s *RecordSuite) TestAFollowUpAnsweredBeforeItsCallerOpenedItIsRecordedOnce() {
	recorder := newOrderedRecorder(false)
	s.session.records = recorder
	s.session.claim(persistent.Turn{})
	s.took(agent.Responding{TurnID: "turn-1", Prompt: question}, agent.Responded{TurnID: "turn-1", Text: "Yes."})
	responseID := s.session.openTurn("turn-1", question)
	s.session.unclaim()

	s.Require().Len(recorder.responses, 1, "no second row asks the question again")
	s.Equal(recorder.responses[0].ID, responseID)
}
