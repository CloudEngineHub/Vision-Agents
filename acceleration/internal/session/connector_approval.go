package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// approvalWait is how long a call held for approval waits for its person: ten minutes, as long
// as the consent a call waiting for a login waits on lives (Consents, api.attemptLifetime).
const approvalWait = 10 * time.Minute

// approvals are a dispatcher's calls held for a person to allow them, by call id, and the
// conversation that asks.
type approvals struct {
	// await shows the question and the call's arguments on the step of a call of the reply being
	// written, for owner or the writer of the message the reply answers, and returns the command
	// the reply answers and who was asked (conversation.AwaitApproval).
	// waits reports whether the step still waits (conversation.AwaitsApproval), and decide
	// settles it if it still does, and reports whether it did (conversation.DecideApproval).
	// Without await, as in a session with no conversation, nobody is asked.
	await  func(owner, callID, arguments string, approval persistent.ToolApproval) (string, string, bool)
	waits  func(callID string) bool
	decide func(agent.ToolApprovalDecided) bool
	// changed is told a call started waiting and how it was answered, for its state
	// (Session.trackToolCall). Nil tells nobody.
	changed func(agent.Event)
	// wait is how long a call waits, approvalWait when zero.
	wait time.Duration
	// poll is how often a held call checks whether its reply still waits, loginPoll when zero.
	poll time.Duration
	// permissions decides whether the person behind a call may answer approvals (mayApprove). Nil
	// allows everyone.
	permissions *permission.Checker

	mu   sync.Mutex
	held map[string]heldCall
}

// heldCall is a call waiting for its person, asked, who answers it on the command its reply
// answers.
type heldCall struct {
	commandID string
	asked     Owner
	answer    chan approvalAnswer
}

// ErrNoApprovalHeld is an answer to an approval no call waits for: answered already, stopped,
// or named by another call or command id.
var ErrNoApprovalHeld = errors.New("no call waits for this approval")

// ErrApprovalAskedOfAnother is an answer to a call held for another person to allow.
var ErrApprovalAskedOfAnother = errors.New("this call waits for another person to allow it")

type approvalAnswer struct {
	allowed bool
	summary string
}

// asksIn has the approvals ask in conv, the session's own conversation.
func (a *approvals) asksIn(conv *persistent.Conversation) {
	a.await, a.waits, a.decide = conv.AwaitApproval, conv.AwaitsApproval, conv.DecideApproval
}

// holdForApproval holds a call until the session's user, or the writer of the message the
// reply answers in a channel of a type an agent config answers in, allows it on its step, and reports
// whether they did. Otherwise nothing is sent, and it returns what the model reads instead: the
// person declined, nobody answered in approvalWait, or the reply ended first. A session with
// nobody to ask refuses the call at once: one with no conversation, as an incognito run has, a
// shared one, or one opened as the app, as an MCP event's is (conversation.CanAskToConnect).
//
// The turn ending stops the wait whatever the binding's policy says, as for a call still
// waiting for a slot: it was never sent.
func (d *dispatcher) holdForApproval(ctx context.Context, r route, call llm.ToolCall) (bool, []llm.ContentPart, failure, error) {
	title := fmt.Sprintf("Allow %s to run %s?", r.binding.Name, r.tool)
	unavailable := fmt.Sprintf("%s runs only once the user allows it, and nobody can be "+
		"asked here, so it was not run. Tell the user it needs their approval in a chat of their own.", call.Name)
	return d.approvals.hold(ctx, d.spec, title, unavailable, call)
}

// mayApprove reports whether the person behind call may answer approvals. If not, the call is answered at once, since
// nobody could answer it before approvalWait ran out. In shadow it counts the refusal and returns true.
// checkedAtOpen is true when session open already counted this binding as needing approval for the session's caller.
// Counting it again would overstate what enforce takes out. A turn that another sender typed is checked for that sender.
func (a *approvals) mayApprove(ctx context.Context, spec Spec, checkedAtOpen bool) bool {
	if a.permissions == nil {
		return true
	}
	set, check := approver(ctx, spec, checkedAtOpen)
	if !check {
		return true
	}
	// An incognito session's id is never written down, so the log line leaves it out too.
	sessionID := spec.ID
	if spec.Incognito {
		sessionID = ""
	}
	result := a.permissions.Session(ctx, set, nil, permission.Features{permission.ToolApprove}, nil, spec.CustomerID, sessionID)
	return len(result.Drop()) == 0
}

// approver returns the permissions of the person who must answer the call's approval, and false
// when nothing needs checking. Whoever sent a typed turn decides, because a guest can send turns
// into a session its backend opened. A turn that was heard, or sent by the session's own device,
// is decided by the session's caller, as when the session opened.
func approver(ctx context.Context, spec Spec, checkedAtOpen bool) (permission.Set, bool) {
	if sender, ok := agent.SenderFrom(ctx); ok && !sentByOwnDevice(spec, sender) {
		kind := auth.KindAnonymous
		if sender.Verified {
			kind = auth.KindAuthenticated
		}
		return permission.For(kind, sender), true
	}
	if checkedAtOpen {
		return permission.Set{}, false
	}
	caller := spec.Caller
	switch {
	case spec.runForDevice() || spec.routerForPerson():
		// A scheduled run acts for its task's device, and the router's session for its person. That
		// person answers the approval, and only if their kind may.
		caller.ServerSide = false
	case !endUserKind(spec):
		return permission.Set{}, false
	}
	return permission.For(spec.checkedKind(), caller), true
}

// sentByOwnDevice reports whether the device that opened the session sent the turn. The backend
// sends for the same user id but is not that device, except in a scheduled run, which acts for it.
func sentByOwnDevice(spec Spec, sender routing.Caller) bool {
	if sender.ServerSide && !spec.runForDevice() {
		return false
	}
	return DeviceKind(spec.CallerKind) && sender.UserID == spec.Caller.UserID
}

// cannotApprove is what the model reads, and how the call is recorded, when the person behind the
// call may not answer approvals.
func cannotApprove(call llm.ToolCall) ([]llm.ContentPart, failure) {
	return approvalText("unavailable", fmt.Sprintf("%s runs only once the user allows it, and this user may not allow "+
			"it, so it was not run. Do not call it again. Tell the user it cannot be used in this chat.", call.Name)),
		failure{kind: store.InvocationDenied, message: "declined: the caller may not approve"}
}

// hold waits until spec's user, or the writer of the message the reply answers in a channel of
// a type an agent config answers in, allows call on its step, showing title as the question.
// When nobody can be asked here it returns unavailable at once.
func (a *approvals) hold(ctx context.Context, spec Spec, title, unavailable string, call llm.ToolCall) (bool, []llm.ContentPart, failure, error) {
	answer := make(chan approvalAnswer, 1)
	// The call is held before its question is shown, under the lock an answer takes, so an
	// answer that comes at once finds it (answerApproval).
	a.mu.Lock()
	commandID, person, asked := "", "", false
	if a.await != nil {
		commandID, person, asked = a.await(spec.Caller.UserID, call.ID, call.Arguments, persistent.ToolApproval{Title: title})
	}
	if asked {
		if a.held == nil {
			a.held = map[string]heldCall{}
		}
		a.held[call.ID] = heldCall{commandID: commandID, asked: askedAs(spec, person), answer: answer}
	}
	a.mu.Unlock()
	if asked {
		a.tell(agent.ToolAwaitingApproval{ID: call.ID, TurnID: call.TurnID, Tool: call.Name, Question: title})
	}
	if !asked {
		return false, approvalText("unavailable", unavailable),
			failure{kind: store.InvocationDenied, message: "no person can approve the call in this session"}, nil
	}
	defer func() {
		a.mu.Lock()
		delete(a.held, call.ID)
		a.mu.Unlock()
	}()
	expiry := time.NewTimer(cmp.Or(a.wait, approvalWait))
	defer expiry.Stop()
	// The reply can end and leave its calls running, as an interruption that lets tools finish
	// does (agent.stopTools); such a call stops waiting rather than run for nobody.
	poll := time.NewTicker(cmp.Or(a.poll, loginPoll))
	defer poll.Stop()
	stopped := func() (bool, []llm.ContentPart, failure, error) {
		return false, approvalText("stopped", fmt.Sprintf("The reply was stopped before the user allowed %s, so it was "+
			"not run.", call.Name)), failure{kind: store.InvocationDenied, message: "the reply ended before the person answered"}, nil
	}
	for {
		select {
		case <-ctx.Done():
			return false, nil, failure{kind: store.InvocationClientTimeout},
				stack.Wrap(fmt.Errorf("session: %s stopped waiting for its approval: %w", call.Name, ctx.Err()))
		case got := <-answer:
			decided := agent.ToolApprovalDecided{ID: call.ID, TurnID: call.TurnID, Allowed: got.allowed, Summary: got.summary}
			if !a.decide(decided) {
				return stopped()
			}
			a.tell(decided)
			if got.allowed {
				return true, nil, failure{}, nil
			}
			return false, approvalText("declined", fmt.Sprintf("The user declined %s, so it was not "+
					"run. Do not call it again unless they ask.", call.Name)),
				failure{kind: store.InvocationDenied, message: "the person declined the call"}, nil
		case <-expiry.C:
			decided := agent.ToolApprovalDecided{ID: call.ID, TurnID: call.TurnID, Summary: "Not allowed in time"}
			a.decide(decided)
			a.tell(decided)
			return false, approvalText("declined", fmt.Sprintf("Nobody allowed %s in time, so it "+
					"was declined and not run. Tell the user, and that they can ask again.", call.Name)),
				failure{kind: store.InvocationDenied, message: "the person did not answer in time"}, nil
		case <-poll.C:
			if !a.waits(call.ID) {
				return stopped()
			}
		}
	}
}

// tell passes event on to changed, when anything listens.
func (a *approvals) tell(event agent.Event) {
	if a.changed != nil {
		a.changed(event)
	}
}

// askedAs is the person a call is held for, as whoever answers it has to reach them
// (Owner.Reaches): the session's own user as the kind of caller that opened it, even when they
// wrote the message the reply answers, and any other writer as a backend names a user. The hook
// that brought such a writer's message says who wrote it and not what proved it, so any verified
// caller of their id answers for them.
func askedAs(spec Spec, person string) Owner {
	kind := auth.KindServer
	if person == spec.Caller.UserID {
		kind = spec.CallerKind
	}
	return Owner{CustomerID: spec.CustomerID, UserID: person, Kind: kind}
}

// answerApproval hands an answer to the call id held for a person, when it names the command
// the call's reply answers and may says the one answering may answer for whom was asked. The
// call is taken as it is answered, so it is answered once.
func (d *dispatcher) answerApproval(callID, commandID string, may func(asked Owner) bool, allowed bool, summary string) error {
	return d.approvals.answer(callID, commandID, may, allowed, summary)
}

func (a *approvals) answer(callID, commandID string, may func(asked Owner) bool, allowed bool, summary string) error {
	a.mu.Lock()
	held, ok := a.held[callID]
	if !ok || held.commandID != commandID {
		a.mu.Unlock()
		return stack.Wrap(ErrNoApprovalHeld)
	}
	if !may(held.asked) {
		a.mu.Unlock()
		return stack.Wrap(ErrApprovalAskedOfAnother)
	}
	delete(a.held, callID)
	a.mu.Unlock()
	held.answer <- approvalAnswer{allowed: allowed, summary: summary}
	return nil
}

// ExpireApprovals has the reply being written, if it ends with a call still waiting for a
// person, decline that call as expired and say so (persistent.Conversation.ExpireApprovals).
// For a session about to close with its turn; a session with no conversation asks nobody.
func (s *Session) ExpireApprovals() {
	if s.persisted != nil {
		s.persisted.ExpireApprovals()
	}
}

// approvalText is what the model reads of a call that waited for approval and was not run.
func approvalText(status, message string) []llm.ContentPart {
	raw, _ := json.Marshal(struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}{status, message})
	return llm.TextParts(string(raw))
}

// AnswerConnectorApproval hands a person's answer to a call the router holds for their
// approval (a connector tool with require_approval or a repeating scheduling tool call), by
// the call's id and the command its reply answers. Allowed, the call proceeds; declined, it
// does not, and the model is told so. Only the person the call asks, the session's own user
// or the writer of the message its reply answers (hold), by their id and kind as a session's
// owner is reached (askedAs), or the customer's backend may answer: ErrApprovalAskedOfAnother
// for anyone else, and ErrNoApprovalHeld when no call is held for the answer.
func (s *Session) AnswerConnectorApproval(id, commandID string, allowed bool, summary string, by Owner) error {
	if by.CustomerID != s.spec.CustomerID {
		return stack.Wrap(ErrNoApprovalHeld)
	}
	if s.connectors != nil {
		err := s.connectors.answerApproval(id, commandID, by.Reaches, allowed, summary)
		if !errors.Is(err, ErrNoApprovalHeld) {
			return err
		}
	}
	if s.scheduling != nil {
		return s.scheduling.approvals.answer(id, commandID, by.Reaches, allowed, summary)
	}
	return stack.Wrap(ErrNoApprovalHeld)
}
