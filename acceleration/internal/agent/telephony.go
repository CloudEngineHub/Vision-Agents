package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/sipuri"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// The tools the agent knows how to run. A tool the model asks for by any other name is
// reported and refused, which is what tells the model to say something instead.
const (
	toolTransfer = "transfer"
	toolPress    = "press"
	toolLookup   = "lookup"
	toolSearch   = "search"
	toolEndCall  = "end_call"
)

// defaultEndCallWhen is when the agent is told to hang up if the config does not say.
const defaultEndCallWhen = "the conversation is finished and the caller needs nothing else."

// endCallStillOpen is the end of what the model is told when the caller spoke before the
// call ended: it stays open, and only another end_call ends it.
const endCallStillOpen = "If the caller speaks before the call has ended, it stays open: " +
	"answer them, and call end_call again once they are done."

// endCallCancelled is what a cascade model is told when the caller spoke over its goodbye.
const endCallCancelled = "The caller spoke before the call ended, so it is still open. " +
	"Call end_call again once they are done."

// endCallNative is what a native model is told end_call did. Its goodbye may not have
// started yet, and the call ends only once it has been heard. A native model is told the
// rule for a caller who speaks up front: nothing reaches it mid-session without making it
// reply, and that reply would talk over the caller.
const endCallNative = "The call ends as soon as you finish speaking. Say a short goodbye now " +
	"if you have not already; otherwise say nothing more. " + endCallStillOpen

// goodbyeWait bounds how long a native model has to start its goodbye after end_call. A
// model that takes the result and says nothing would otherwise hold the call open, and
// billing, until the caller hangs up.
const goodbyeWait = 10 * time.Second

// goodbyeLength bounds how long a native goodbye that has started may take to finish. A
// reply whose end never arrives, a provider that drops it, would otherwise hold the call
// open, and billing, as an outbound call left in a voicemail box does. The introduction of a
// warm transfer has the same limit, with a native model and with a separate voice.
const goodbyeLength = time.Minute

// endCallPending is what a native model is told when it calls end_call again while the
// call is already ending, so only one hang-up waits on the goodbye.
const endCallPending = "The call is already ending: it ends as soon as you finish speaking. " + endCallStillOpen

// endCallTimeout bounds the hang-up request once the goodbye has been heard. It no longer
// follows the tool's context, which a caller's "bye" landing just then would cancel mid-request.
const endCallTimeout = 5 * time.Second

// goodbye is the reply a native model gives once told end_call ran.
type goodbye struct {
	// call is the end_call that asked for it.
	call string
	// ctx is the hang-up's own, and cancel keeps the call: the caller spoke before it ended.
	ctx    context.Context
	cancel context.CancelFunc
	// reply is the goodbye, once it has begun.
	reply   string
	started chan struct{}
	done    chan struct{}
	// finished is whether done is closed.
	finished bool
}

// finishLocked closes the goodbye's wait, as though it had been heard. The caller holds the
// lock.
func (bye *goodbye) finishLocked() {
	if bye.finished {
		return
	}
	bye.finished = true
	if bye.reply == "" {
		close(bye.started)
	}
	close(bye.done)
}

// arrivalTimeout is how long a warm transfer waits for the human to pick up. After that the agent
// treats the transfer as unanswered and stays with the caller.
const arrivalTimeout = 45 * time.Second

// transferRing is how long a warm transfer's phone may ring. It is shorter than arrivalTimeout,
// since Twilio can ring 5 seconds longer and a late answer needs time to connect and speak.
const transferRing = 30 * time.Second

// maxUnfinished is how many warm transfers of a conversation may end with the agent still on the call. Each
// one is a paid call that rings for up to 30 seconds, and after three a fourth is unlikely to help.
const maxUnfinished = 3

// arrivalPoll is how often the wait checks whether a new voice is on the call.
const arrivalPoll = 250 * time.Millisecond

// NavigatingInstructions is what to tell an agent that is calling somebody rather than
// being called, so it can get through whatever answers.
//
// It is a preset rather than the default because the two situations want opposite things.
// An agent taking calls should speak up: silence on a support line is a caller wondering
// whether anyone is there. An agent placing them should keep quiet until it is asked
// something, because most of what it hears at the start is a recording that cannot hear it
// back, and talking over a menu only makes the menu start again.
const NavigatingInstructions = `You have called this number, so you are the one who wants
something. Whoever answers may be a person or a recording.

A recording is not listening to you. Let it finish, then do what it asked: press the option
it named if it offered a keypad, or say the one word it asked for if it did not. Never
explain yourself to a recording and never press at a person, who cannot hear the tones.

When a person answers, say who you are and what you want in one sentence, and then have the
conversation.`

// Telephony is what the agent can do to the call it is on, as opposed to what it can say
// on it.
//
// It exists for the same reason Edge does. The agent decides that a caller should be handed
// to a person, and something else knows what a trunk is; keeping the two apart is what lets
// the decision be tested without a phone network.
type Telephony interface {
	// Transfer dials a human onto the call and returns the id of their leg before they answer. ring
	// limits how long their phone rings, if the vendor can set that. Zero keeps the vendor's default.
	Transfer(ctx context.Context, to string, ring time.Duration) (leg string, err error)
	// StopRinging hangs up a leg that Transfer returned, unless its phone may be on the call. It returns
	// at once. An empty leg is ignored.
	StopRinging(ctx context.Context, leg string)
	// SendDigits presses digits on the keypad of the call the agent placed, which is how
	// it gets past a menu.
	SendDigits(ctx context.Context, digits string) error
	// Placed reports whether the call was placed from here, which is what gives it a leg
	// to press digits on.
	Placed() bool
}

// Ender ends the call for everyone on it, which is how the agent hangs up rather than only
// leaving.
type Ender interface {
	// EndCall ends the call the agent is on, once the agent has finished speaking.
	EndCall(ctx context.Context) error
}

// EndDeferred is an Ender putting the hang-up off: the call ends later by itself, and the
// model is told Reason rather than that hanging up failed.
type EndDeferred struct{ Reason string }

func (e *EndDeferred) Error() string { return "agent: hanging up is put off: " + e.Reason }

// Destination is a number or a SIP address the agent may transfer the caller to. The model asks
// for it by Name and never sees the number or address.
type Destination struct {
	Name   string
	Number string
	// SipURI is the SIP address to call in place of Number.
	SipURI string
	// When tells the model what to transfer to this destination for.
	When string
	// Warm has the agent introduce the caller to whoever answers. Otherwise it just leaves.
	Warm bool
}

// Each kind of transfer needs its own rule, because only a warm one has the agent introduce the caller.
const (
	coldTransferRule = "You stop being on the call once the human answers, so say goodbye in the same reply."
	// If nobody answers a warm transfer, the agent stays with the caller, so it must not say goodbye first.
	warmTransferRule = "You stay on the call until the human answers, introduce the caller to them with your " +
		"summary, and then leave. In the same reply, tell the caller that you are connecting them and ask them " +
		"to hold. Do not say goodbye, because you stay with the caller if nobody answers."
)

// DestinationTransfer is the transfer tool for an agent that may only hand callers to the
// destinations named. The number is the router's to supply: a model that could write one
// could be talked into dialling any.
func DestinationTransfer(destinations []Destination) harness.Tool {
	names := make([]string, 0, len(destinations))
	var warm, cold []string
	var list strings.Builder
	for _, destination := range destinations {
		names = append(names, destination.Name)
		fmt.Fprintf(&list, "\n- %s", destination.Name)
		if destination.When != "" {
			fmt.Fprintf(&list, ": %s", destination.When)
		}
		if destination.Warm {
			warm = append(warm, destination.Name)
		} else {
			cold = append(cold, destination.Name)
		}
	}
	const choose = "Choose who to hand them to:"
	description := "Hand the caller to a human and leave the call. Use it when they ask for a " +
		"person, or when what they need is beyond you. "
	switch {
	case len(warm) == 0:
		description += coldTransferRule + " " + choose + list.String()
	case len(cold) == 0:
		description += warmTransferRule + " " + choose + list.String()
	default:
		description += choose + list.String() +
			"\n\nFor " + strings.Join(warm, ", ") + ": " + warmTransferRule +
			"\nFor " + strings.Join(cold, ", ") + ": " + coldTransferRule
	}
	properties := map[string]any{
		"destination": map[string]any{
			"type":        "string",
			"enum":        names,
			"description": "who to hand the caller to",
		},
	}
	required := []string{"destination"}
	if len(warm) > 0 {
		required = append(required, "summary")
		properties["summary"] = map[string]any{
			"type": "string",
			"description": "One or two sentences telling the human who is calling and what they want. " +
				"It is spoken aloud on the call, and the caller hears it too, so say it as you would " +
				"with them listening.",
		}
	}
	return harness.Tool{
		Name:        toolTransfer,
		Description: description,
		Parameters: map[string]any{
			"type":       "object",
			"properties": properties,
			"required":   required,
		},
	}
}

// ToolRunner carries out the tools this package does not know about, which is every tool
// but the two that act on the phone call.
//
// It exists so a caller who is not in this process can own its own tools: the Python SDK
// registers functions against a session, the model asks for one by name, and the runner is
// what takes the request out to whoever can answer it. The result is words for the model,
// so a runner that failed says so in a sentence rather than returning an error the caller
// would never hear about.
type ToolRunner interface {
	Run(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error)
}

// ToolReport is what a runner says of a call for the call's log line ("a tool call came back"),
// where the error it returned cannot say it: a connector call cut off at its binding's timeout
// returns words for the model and no error.
type ToolReport struct {
	// Connector is the connector the tool belongs to.
	Connector string
	// ErrorCode is how the call failed, "" when it answered.
	ErrorCode string
	// Error is what the failure said, with what the runner redacts already taken out. The line
	// logs it in place of the returned error's text, which can echo a token.
	Error string
	// Client is set when the caller's own code ran the tool and failed it. What it said of the
	// failure is the caller's, and can carry its users' data, so the line leaves it out.
	Client bool
	// Refused is set when the router answered the call itself and never sent it to the tool.
	// The line then logs the call as refused.
	Refused bool
}

type toolReportKey struct{}

// WithToolReport is ctx keeping what a runner reports of the call it is handed for (ReportTool).
func WithToolReport(ctx context.Context) (context.Context, *ToolReport) {
	report := &ToolReport{}
	return context.WithValue(ctx, toolReportKey{}, report), report
}

// ReportTool keeps report for the line of the call ctx was handed to a runner for. A context
// made by no WithToolReport keeps nothing.
func ReportTool(ctx context.Context, report ToolReport) {
	if kept, ok := ctx.Value(toolReportKey{}).(*ToolReport); ok {
		*kept = report
	}
}

// ToolPolicy is what one tool asks of the agent (Options.ToolPolicy). The zero value asks
// for nothing.
type ToolPolicy struct {
	// PreSpeech is what to say while the tool runs, in place of a line the model writes
	// for the moment (holdPurpose), and what ToolStarted carries. Empty says the model's.
	PreSpeech string
	// Waits is set for a tool its runner lets finish after its context ends. The call is
	// answered then with stillRunning, and its result, when it comes, is added as a
	// message of its own (lateResult).
	Waits bool
	// Cancels is set for a tool whose call is to be cancelled when the caller interrupts,
	// where any other but a telephony tool outlives the interruption.
	Cancels bool
}

// stillRunning answers a call that goes on after an interruption. A provider refuses a
// conversation that replays a call without its result right after it, and the next turn
// must not wait for the call.
const stillRunning = "This is still running. Its result will follow in a later message."

// stillRunningAnswer is stillRunning for one call, naming the tool the model would drop.
func stillRunningAnswer(tool string) string {
	return fmt.Sprintf("%s Only if the caller no longer wants it, write <drop skill=%q/>.", stillRunning, tool)
}

// spokenResult ends what a tool returned when a voice model reads it (spokenResults).
const spokenResult = "The caller is listening, not reading: tell them the part that answers " +
	"them in one to three short sentences, with no links, lists, markup or record ids, " +
	"and offer the rest."

// spokenResults is history as a voice model is given it: every tool result but a telephony
// tool's ends with spokenResult. The fast models read a page of results out whole,
// whatever the instructions said, unless the result itself says not to. It is the same on
// every turn, so a provider that keeps its replies still sees a conversation that only grew.
func spokenResults(history []llm.Message) []llm.Message {
	names := map[string]string{}
	for i, message := range history {
		for _, call := range message.ToolCalls {
			names[call.ID] = call.Name
		}
		if message.Role != llm.ToolResult || telephonyTool(names[message.ToolCallID]) {
			continue
		}
		if len(message.Parts) > 0 {
			message.Parts = append(slices.Clone(message.Parts), llm.ContentPart{Text: spokenResult})
		} else {
			message.Content += "\n" + spokenResult
		}
		history[i] = message
	}
	return history
}

// maxToolRounds is the reply to a tool result, counted since the caller last spoke, that is
// made to answer rather than reach for another tool, on a call or in text. Progressive tools
// spend a round describing each tool before running it, so it leaves room for three of them
// and a query corrected once. It is the default Options.MaxToolRounds overrides.
const maxToolRounds = 8

// toolRoundsSpentLocked reports whether the turn has had all the tool rounds it may, so its
// next reply must answer rather than call another tool. The caller holds the lock.
func (a *Agent) toolRoundsSpentLocked() bool {
	limit := cmp.Or(a.options.MaxToolRounds, maxToolRounds)
	return limit > 0 && a.toolRounds >= limit
}

// SubagentRounds is the most tool rounds one subagent of the agent may have, when it asks for
// own of them as Options.MaxToolRounds does. A limit the agent was given bounds its subagents.
func (a *Agent) SubagentRounds(own int) int {
	limit := a.options.MaxToolRounds
	if limit <= 0 {
		return own
	}
	if own = cmp.Or(own, maxToolRounds); own < 0 || own > limit {
		return limit
	}
	return own
}

// SpendSubagentRound counts a subagent's tool round on the turn as one of the agent's own, and
// reports whether there was one to spend. An agent that was given no limit keeps its default
// for itself, and its subagents spend none of it.
func (a *Agent) SpendSubagentRound() bool {
	if a.options.MaxToolRounds <= 0 {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// The round the subagent was called in is not counted until it is answered.
	if a.toolRounds+1 >= a.options.MaxToolRounds {
		return false
	}
	a.toolRounds++
	return true
}

// ShowSubagentTool sends the start or the end of a call an inline subagent made, after what the
// agent sent of its own call to the subagent. The model is told only what the subagent answers.
// ctx is the call's.
func (a *Agent) ShowSubagentTool(ctx context.Context, event Event) {
	switch typed := event.(type) {
	case ToolStarted:
		if a.options.OnToolStarted != nil {
			a.options.OnToolStarted(typed)
		}
	case ToolRan:
		if typed.Err != nil {
			a.mu.Lock()
			closing := a.closed
			a.mu.Unlock()
			// As in executeTool: a call that Close aborted is ended by the conversation.
			if closing && ctx.Err() != nil {
				return
			}
			typed.Result, typed.Err = toldFailure(typed.Err), toolTold{typed.Err}
			event = typed
		}
	}
	a.emitter.Send(event)
}

// nativeToolRoundLocked counts a tool round when the model gets the result of a call of the
// batch round. All the calls of one batch are one round, and a call with no round is a round
// of its own. It returns true when the model's reply to this result must answer without
// calling a tool. The caller holds the lock.
func (a *Agent) nativeToolRoundLocked(round string) bool {
	if round == "" || round != a.nativeRound {
		a.toolRounds++
		a.nativeRound = round
	}
	return a.toolRoundsSpentLocked()
}

// nativeRoundsOverLocked reports whether a native call of the batch round came after the
// turn's last tool round. Such a call is refused when the model cannot be asked to answer
// without tools. The caller holds the lock.
func (a *Agent) nativeRoundsOverLocked(round string) bool {
	return a.toolRoundsSpentLocked() && (round == "" || round != a.nativeRound)
}

// lateResult introduces the result of a call answered with stillRunning. It comes after
// other turns, where a tool result answering an earlier call is refused, so it is the
// caller's message, which every provider takes anywhere.
const lateResult = "The %s call (%s) that was still running has finished. Its result:"

// telephonyTool reports whether a tool is one of the two this package runs itself.
func telephonyTool(name string) bool {
	return name == toolTransfer || name == toolPress
}

// transferArguments is what the model fills in to hand the caller over. A summary makes it
// a warm transfer and its absence makes it a cold one, because the difference between the
// two is only whether the human is told anything before the agent goes.
type transferArguments struct {
	To          string `json:"to"`
	Destination string `json:"destination"`
	Summary     string `json:"summary"`
}

// pressArguments is what the model fills in to press a menu option.
type pressArguments struct {
	Digits string `json:"digits"`
}

// runTool carries out one call the model asked for and tells it what happened.
//
// Whatever the tool did, the model is told in words: a tool that failed is a fact about the
// conversation, and a model that is told the transfer did not go through can apologise for
// it instead of waiting for a caller who is no longer being handed anywhere.
func (a *Agent) runTool(requested harness.ToolRequested) {
	ctx, cancel := a.prepareTool(requested)
	a.executeTool(ctx, cancel, requested, nil)
}

// alreadyCalled opens the result a repeated call is given instead of being run again.
const alreadyCalled = "You already made this exact call and it returned the following. " +
	"Answer the caller from it and do not call it again: "

// didNotWork opens the result of a call that failed.
const didNotWork = "That did not work: "

// toolTold is a tool call's failure as harness.ToolFailure tells it. It is err to errors.Is
// and errors.As.
type toolTold struct{ err error }

func (t toolTold) Error() string { return harness.ToolFailure(t.err) }
func (t toolTold) Unwrap() error { return t.err }

// toldAs is err in the words the model is to read, which errors.Is still matches as err. The
// operator's log line reads err's own words (loggedTool).
type toldAs struct {
	said string
	err  error
}

func (t toldAs) Error() string { return t.said }
func (t toldAs) Unwrap() error { return t.err }

// toldFailure is what the model is told of a call that failed with err.
func toldFailure(err error) string {
	return fmt.Sprintf(didNotWork+"%s. Tell the caller, in your own words.", harness.ToolFailure(err))
}

// answeredSinceCaller returns the result of an identical call, the same tool with the same
// arguments, already answered since the caller last spoke, while no call since may have
// changed something. A model handed a result may ask for the same call again, and run twice
// an order or a booking is made twice. A call that failed may be tried again, since what
// failed may not fail twice, and so may one whose result says nothing was done
// (undoneResult), and code whose result tells the model to run it again now that the user
// connected what it needed (harness.RunAgain, connected being the bindings the user has
// connected): answered from the earlier result, it would repeat the failure the user has
// since fixed.
//
// Once the caller speaks, the same call is theirs to ask for again: a second identical order
// is a second order. And a call that may have changed something (changedState) ends the
// match, a read because what it read may no longer be so, a write because it may have been
// undone or used up by the call in between.
func answeredSinceCaller(history []llm.Message, call llm.ToolCall, connected []string) (string, bool) {
	earlier, _, repeated := repeatedResult(history, call, connected)
	return earlier, repeated
}

// answeredBefore is answeredSinceCaller over the agent's history. A repeat of a result handed
// back in a restored history (RestoreHistory) is handed back too: its result is that result's
// words under the new call's id, run in no session this agent can tell the tools of, so it is
// no more a source of a number to transfer to than the result it repeats (CHA-7533,
// Options.CallersTool, which is where the CHA-7261 switch decides whether that counts).
func (a *Agent) answeredBefore(call llm.ToolCall) (string, bool) {
	earlier, id, repeated := repeatedResult(harness.WithoutNotes(a.History()), call, a.connected())
	if repeated && call.ID != "" {
		a.mu.Lock()
		if a.handedBack[id] {
			a.handedBack[call.ID] = true
		}
		a.mu.Unlock()
	}
	return earlier, repeated
}

// repeatedResult is answeredSinceCaller with the id of the call whose result it returns.
func repeatedResult(history []llm.Message, call llm.ToolCall, connected []string) (string, string, bool) {
	same := func(other llm.ToolCall) bool {
		return other.Name == call.Name && fillsIn(other.Arguments, call.Arguments)
	}
	for i := len(history) - 1; i >= 0 && history[i].Role != llm.User; i-- {
		if history[i].Role != llm.ToolResult || failedResult(history[i].Content) ||
			undoneResult(history[i].Content) || strings.Contains(history[i].Content, notRun) ||
			call.Name == sandbox.ToolName && harness.RunAgain(history[i].Content, connected) {
			continue
		}
		for j := i - 1; j >= 0 && history[j].Role != llm.User; j-- {
			if slices.ContainsFunc(history[j].ToolCalls, func(asked llm.ToolCall) bool {
				return asked.ID == history[i].ToolCallID && same(asked)
			}) {
				return history[i].Content, history[i].ToolCallID, true
			}
		}
		// A call is taken as a change unless its name says it only reads, which can only
		// cost a call that was not needed.
		if changedState(history, i) {
			return "", "", false
		}
	}
	return "", "", false
}

// routerStatuses are the statuses only the router answers a connector call it held back with
// (internal/session: connector_login.go, step_up.go, connector_tools.go) until the person signs
// in or grants a scope. A tool does not use them for its own results, so they count on the
// status alone.
var routerStatuses = []string{"authorization_required", "scope_required", "credential_rejected"}

// sharedStatuses are statuses the router also answers with when a sign-in or an approval ended
// without the person acting (internal/session: connector_login.go, connector_approval.go;
// internal/conversation/parts.go) but a third-party tool uses too:
// {"status":"stopped","recording_id":"r1"} is a write that was done. They count only in the
// router's own shape, exactly {status, message}.
var sharedStatuses = []string{"declined", "expired", "failed", "stopped", "unavailable"}

// undoneResult reports whether a tool result is one the router held back (routerStatuses,
// sharedStatuses): nothing was done. Once the person has acted, the same call must run: the
// step-up's own result tells the model to call it again.
func undoneResult(content string) bool {
	var body map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &body) != nil {
		return false
	}
	var status string
	if json.Unmarshal(body["status"], &status) != nil {
		return false
	}
	if slices.Contains(routerStatuses, status) {
		return true
	}
	_, hasMessage := body["message"]
	return slices.Contains(sharedStatuses, status) && hasMessage && len(body) == 2
}

// refusedBefore returns the answer of an identical call the tool already refused since the
// caller last spoke ({"ok": false}, {"error": ...}). Sent again with nothing new from the
// caller, the same values get the same answer. Once the caller has spoken they may have
// confirmed the values or put right what the tool needed, so the call is theirs to make again.
// A call that could not be made, or that failed for a reason of the moment (transientResult),
// was not refused at all.
func refusedBefore(history []llm.Message, call llm.ToolCall) (string, bool) {
	for i := len(history) - 1; i >= 0 && history[i].Role != llm.User; i-- {
		result := history[i]
		if result.Role != llm.ToolResult || strings.HasPrefix(result.Content, didNotWork) ||
			!failedResult(result.Content) || transientResult(result.Content) {
			continue
		}
		for j := i - 1; j >= 0 && history[j].Role != llm.User; j-- {
			if slices.ContainsFunc(history[j].ToolCalls, func(asked llm.ToolCall) bool {
				return asked.ID == result.ToolCallID && asked.Name == call.Name && sameArguments(asked.Arguments, call.Arguments)
			}) {
				return result.Content, true
			}
		}
	}
	return "", false
}

// changedState reports whether history[i] is the result of a call that may have changed
// something: it succeeded, and its tool is not one whose name says it only reads.
func changedState(history []llm.Message, i int) bool {
	result := history[i]
	if result.Role != llm.ToolResult || failedResult(result.Content) || undoneResult(result.Content) {
		return false
	}
	for j := i - 1; j >= 0; j-- {
		for _, asked := range history[j].ToolCalls {
			if asked.ID == result.ToolCallID {
				return !readsOnly(asked.Name)
			}
		}
	}
	return false
}

// transientWords are what a tool's error says when it failed for a reason of the moment
// rather than because of the values it was sent.
var transientWords = []string{
	"timeout", "timed out", "rate limit", "too many requests",
	"service unavailable", "temporarily unavailable",
}

// transientResult reports whether a failed tool result says the same call may succeed if made
// again: an HTTP status that says so (llm.TransientStatus) under "status", "status_code" or
// "code", at the top or inside "error", or an error message in transientWords.
func transientResult(content string) bool {
	var body map[string]any
	if json.Unmarshal([]byte(content), &body) != nil {
		return false
	}
	fields := []map[string]any{body}
	var messages []string
	switch failure := body["error"].(type) {
	case string:
		messages = append(messages, failure)
	case map[string]any:
		fields = append(fields, failure)
		if message, ok := failure["message"].(string); ok {
			messages = append(messages, message)
		}
	}
	if message, ok := body["message"].(string); ok {
		messages = append(messages, message)
	}
	for _, field := range fields {
		for _, key := range []string{"status", "status_code", "code"} {
			if status, ok := field[key].(float64); ok && status == float64(int(status)) && llm.TransientStatus(int(status)) {
				return true
			}
		}
	}
	return slices.ContainsFunc(messages, func(message string) bool {
		message = strings.ToLower(message)
		return slices.ContainsFunc(transientWords, func(word string) bool { return strings.Contains(message, word) })
	})
}

// alreadyRefused opens the answer to a call repeated after the tool refused it.
// It opens with didNotWork so that it backs no claim.
const alreadyRefused = didNotWork + "you already made this exact call with these values and it was refused: "

// tryOtherValues closes it.
const tryOtherValues = ". Do not call it again with the same values before the caller says more."

// fillsIn reports whether a later call's arguments are an earlier call's, with a key left out
// taken to be the same as one sent with no value: null or blank text. Any value the earlier
// call did not have makes a different call: a date added to a booking asks for that date,
// and even false or zero may not be what the tool does when the key is left out.
func fillsIn(earlier, later string) bool {
	if sameArguments(earlier, later) {
		return true
	}
	var before, after map[string]any
	if json.Unmarshal([]byte(earlier), &before) != nil || json.Unmarshal([]byte(later), &after) != nil {
		return false
	}
	for key, value := range before {
		if !reflect.DeepEqual(value, after[key]) && !(empty(value) && empty(after[key])) {
			return false
		}
	}
	for key, value := range after {
		if _, ok := before[key]; !ok && !empty(value) {
			return false
		}
	}
	return true
}

// empty reports whether an argument has no value: absent, null or blank text.
func empty(value any) bool {
	text, isText := value.(string)
	return value == nil || isText && strings.TrimSpace(text) == ""
}

// sameArguments compares two calls' arguments as JSON, so spacing and key order do not count.
func sameArguments(a, b string) bool {
	var left, right any
	if json.Unmarshal([]byte(a), &left) != nil || json.Unmarshal([]byte(b), &right) != nil {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return reflect.DeepEqual(left, right)
}

// notRun marks a result that was never run, so it is not taken for an answer.
const notRun = " was not run: "

// leftBlank is the result of a call that was not run because it left required arguments
// empty.
const leftBlank = "%s was not run: %s left empty. Take them from what the caller has said and " +
	"call it again, or ask the caller for them."

// blankRequired returns the arguments a tool's schema requires that a call left out or empty.
// A model made to call fills the schema with whatever it has, and can leave out a value the
// caller has already given.
func blankRequired(tool harness.Tool, arguments string) []string {
	required, _ := tool.Parameters["required"].([]any)
	if len(required) == 0 {
		return nil
	}
	var given map[string]any
	if json.Unmarshal([]byte(arguments), &given) != nil {
		return nil
	}
	var blank []string
	for _, name := range required {
		key, _ := name.(string)
		value, present := given[key]
		if text, isText := value.(string); !present || value == nil || isText && strings.TrimSpace(text) == "" {
			blank = append(blank, key)
		}
	}
	return blank
}

// prepareTool registers cancellation before native execution starts in a goroutine.
func (a *Agent) prepareTool(requested harness.ToolRequested) (context.Context, context.CancelFunc) {
	cancels := telephonyTool(requested.Call.Name) || requested.Call.Name == toolEndCall ||
		a.options.ToolPolicy != nil && a.options.ToolPolicy(a.approvedName(requested.Call)).Cancels
	a.mu.Lock()
	parent := a.ctxLocked()
	if requester := a.requesterLocked(); requester != (Requester{}) {
		parent = WithRequester(parent, requester)
	}
	sender := a.sender
	if a.native() {
		sender = a.nativeSender
	}
	if !sender.IsZero() {
		parent = WithSender(parent, sender)
	}
	// A call is the scheduled task's when its reply is known to be (scheduledReply), or when
	// the last thing is a scheduled turn and the call's reply is not known to be the one that
	// answered the caller (answerReply).
	known := requested.TurnID != ""
	scheduled := a.scheduled && !(known && requested.TurnID == a.answerReply) ||
		known && requested.TurnID == a.scheduledReply
	if scheduled {
		parent = WithScheduledCall(parent)
	}
	ctx, cancel := context.WithCancel(parent)
	if a.toolCancels == nil {
		a.toolCancels = map[string]context.CancelFunc{}
	}
	a.toolCancels[requested.Call.ID] = cancel
	if a.toolContexts == nil {
		a.toolContexts = map[string]context.Context{}
	}
	a.toolContexts[requested.Call.ID] = ctx
	if a.toolTurns == nil {
		a.toolTurns = map[string]string{}
	}
	a.toolTurns[requested.Call.ID] = requested.TurnID
	if a.toolScheduled == nil {
		a.toolScheduled = map[string]bool{}
	}
	a.toolScheduled[requested.Call.ID] = scheduled
	if a.toolsRunning == nil {
		a.toolsRunning = map[string]string{}
	}
	a.toolsRunning[requested.Call.ID] = requested.Call.Name
	// Every tool but the two that act on the phone call, and one whose binding asks for it to
	// be cancelled, outlives an interruption: what it was asked is still what the caller
	// wants, and it is answered when it comes back.
	if !cancels {
		if a.toolHolds == nil {
			a.toolHolds = map[string]*toolHold{}
		}
		if existing := a.toolHolds[requested.Call.ID]; existing != nil {
			existing.cancels = false
		} else {
			a.toolHolds[requested.Call.ID] = &toolHold{}
		}
	} else if _, abandoned := a.abandoned[requested.TurnID]; abandoned {
		cancel()
	}
	a.mu.Unlock()
	return ctx, cancel
}

// executeTool runs one call and answers the model with its result. A refusal that is not nil
// is the answer instead, and the tool does not run. Each call carries its own refusal, since
// two calls in one reply can share an id.
func (a *Agent) executeTool(ctx context.Context, cancel context.CancelFunc, requested harness.ToolRequested, refusal error) {
	defer func() {
		cancel()
		a.mu.Lock()
		delete(a.toolCancels, requested.Call.ID)
		delete(a.toolContexts, requested.Call.ID)
		delete(a.toolTurns, requested.Call.ID)
		delete(a.toolScheduled, requested.Call.ID)
		delete(a.toolHolds, requested.Call.ID)
		a.mu.Unlock()
	}()
	began := time.Now()
	ctx, report := WithToolReport(ctx)
	started := ToolStarted{ID: requested.Call.ID, TurnID: requested.TurnID, Tool: requested.Call.Name, Arguments: requested.Call.Arguments, StartedAt: time.Now().UTC()}
	started.Product, started.SDK = toolScope(requested.Call)
	started.PreSpeech = a.preSpeech([]llm.ToolCall{requested.Call})
	if a.options.OnToolStarted != nil {
		a.options.OnToolStarted(started)
	}
	a.emitter.Send(started)
	requested.Call.TurnID = requested.TurnID
	hold := a.holdOnInterrupt(ctx, requested.Call)
	var parts []llm.ContentPart
	var files []sandbox.Attachment
	var egressRefused *sandbox.Refusal
	var left bool
	var err error
	// The tool as the call was offered it, so a change of tools since cannot take its
	// approval away; a call that carries none, run without the reply that asked for it, is
	// looked up as the tools are now.
	tool := requested.Tool
	if tool.Name == "" {
		// A call for a tool that is not offered now is refused. It has no approval to ask without
		// its tool, so it must not run.
		var offered bool
		if tool, offered = a.offeredTool(requested.Call.Name); !offered && refusal == nil {
			refusal = notOffered(requested.Call.Name)
		}
	}
	// A refused call gets a reply even when it is a press or a transfer. Those normally wait
	// for the phone menu or the handover, and a refused one never reaches either.
	follows := refusal != nil || a.followsTool(requested)
	// ran is whether the tool was called: the router refuses some calls itself, before it.
	// asked is whether it was answered with its approval question instead.
	var ran, asked, confirmed bool
	// What the caller said and the tools returned is checked against the whole call, not the
	// history the model reads: compaction summarises that, and a value it summarised away
	// was still said or returned.
	record := a.record()
	// What the operator told the agent is theirs to give too: an ID or number written in it.
	told := a.told()
	if refusal != nil {
		err = refusal
	} else if requested.Call.Name == confirmTool && a.offersConfirm() {
		ran = true
		parts, confirmed, err = a.confirm(ctx, requested.Call)
	} else if earlier, repeated := a.answeredBefore(requested.Call); repeated {
		parts = llm.TextParts(alreadyCalled + earlier)
	} else if refused, again := refusedBefore(harness.WithoutNotes(a.History()), requested.Call); again {
		parts = llm.TextParts(alreadyRefused + refused + tryOtherValues)
	} else if blank := blankRequired(tool, requested.Call.Arguments); len(blank) > 0 && !telephonyTool(tool.Name) {
		parts = llm.TextParts(fmt.Sprintf(leftBlank, requested.Call.Name, strings.Join(blank, ", ")))
	} else if refused, unsourced := a.refusedTransfer(record, requested.Call, told); unsourced {
		parts = llm.TextParts(refused)
	} else if key, value, heard, unheard := unheardNumber(record, requested.Call, told); unheard {
		parts = llm.TextParts(unheardResult(key, value, heard))
	} else if name, spelled, misspelled := misspelledName(record, requested.Call); misspelled {
		parts = llm.TextParts(misspelledResult(name, spelled))
	} else if name, stand := placeholderName(record, requested.Call); stand {
		parts = llm.TextParts(placeholderResult(name))
	} else if requested.Call.Name == sandbox.ToolName && a.runsCode() {
		var said string
		ran = true
		said, files, egressRefused, err = a.runCode(ctx, requested.Call)
		parts = llm.TextParts(said)
	} else if requested.Call.Name == GenerateImageTool && a.draws() {
		var said string
		ran = true
		said, err = a.generateImage(ctx, requested.Call)
		parts = llm.TextParts(said)
	} else if requested.Call.Name == forgetMemoriesTool && a.forgets() {
		var said string
		ran = true
		said, err = a.forgetMemories(ctx, requested.Call)
		parts = llm.TextParts(said)
	} else if question := a.approvalQuestion(tool); question != "" {
		parts, asked = a.askApproval(requested.Call, question)
	} else {
		ran = true
		parts, left, err = a.callTool(ctx, requested.Call)
	}
	a.mu.Lock()
	delete(a.toolsRunning, requested.Call.ID)
	delete(a.toolUpdates, requested.Call.ID)
	a.hurryUpdateLocked()
	charged := a.chargedLocked(ctx, a.toolScheduled[requested.Call.ID])
	current := a.harness
	a.mu.Unlock()
	// Visual tool results go to the vision worker in both native and cascade calls. The
	// call is still open in the history it is handed, which a provider refuses to replay.
	// With no worker, as in a chat, a model that sees images is shown them itself.
	if err == nil && current != nil && llm.HasImage([]llm.Message{{Parts: parts}}) && !a.looksItself() {
		_, err = current.Delegate(charged, visionSkill, "Analyze this tool result for the caller's current question.", requested.TurnID, parts, withOpenCallsAnswered(harness.WithoutNotes(a.History())))
		if err == nil {
			parts = llm.TextParts(llm.TextOf(parts) + "\nVisual analysis requested; wait for the vision findings before interpreting the images.")
		}
	}
	// The model, the caller's frames and the stored item read the failure as harness.ToolFailure
	// tells it; the log line below keeps err itself.
	var reported error
	if err != nil {
		reported = toolTold{err}
		parts = llm.TextParts(toldFailure(err))
	}
	// An interrupt that cuts the introduction, or comes right after it, also cancels ctx, but the people on the call
	// must still get an answer.
	dropped := func() bool {
		return ctx.Err() != nil && !errors.Is(err, errIntroductionCut) && !errors.Is(err, errPersonLeft) && !errors.Is(err, errPersonRefused)
	}
	noPerson := slices.ContainsFunc(alwaysTold, func(told error) bool { return errors.Is(err, told) })
	result := llm.TextOf(parts)
	a.mu.Lock()
	closing := a.closed
	if hold == nil {
		hold = a.toolHolds[requested.Call.ID]
	}
	// A model that keeps asking for a refused transfer must stop, even with no limit on tool rounds.
	follows = follows || noPerson && a.toolRounds < maxToolRounds
	a.resolveToolLocked(requested.Call, parts, hold, dropped())
	if !left && !a.native() && !dropped() && follows {
		a.toolReply = true
	}
	answered := hold != nil && hold.answered
	outcome := toolOutcome(ctx.Err() != nil, err != nil, !ran || report.Refused, answered)
	a.mu.Unlock()
	took := time.Since(began)
	toolCallSeconds.WithLabelValues(outcome).Observe(took.Seconds())
	var approval []any
	if asked {
		// Answered with its question, the call is not run here: the confirmation runs it.
		approval = []any{"approval", "asked"}
	}
	// The confirmation's line is about the answer; the approved run's own line carries the
	// connector and the error, so a count by either does not count a run twice.
	fields := a.loggedTool(*report, err)
	if confirmed {
		fields = a.loggedAnswer(err)
	}
	a.logToolBack(requested.Call, fields, took, outcome, approval...)

	// A tool aborted by Agent.Close() must not race with emitter.Close() to emit a failed
	// ToolRan before the session's conversation releases and cancels or expires open steps.
	if !(closing && err != nil && ctx.Err() != nil) {
		a.emitter.Send(ToolRan{
			ID:        requested.Call.ID,
			TurnID:    requested.TurnID,
			Tool:      requested.Call.Name,
			Arguments: requested.Call.Arguments,
			Result:    result,
			Files:     files,
			Refused:   egressRefused,
			Err:       reported,
			Asked:     asked,
		})
	}
	// A native model is answered on its own session and carries on by itself; there is no
	// follow-up turn to queue because the model speaks the moment it has the result.
	if model := a.speech(); model != nil {
		defer a.noteToolDone(hold)
		if !dropped() && answered {
			// The model cancelled this call (sts.ToolCancel) and accepts no answer to it, so the result
			// goes as a prompt. The prompt waits outside the call, since a lost model session is only
			// reopened once no call is running.
			if !left {
				a.running.Add(1)
				goroutine.Go(a.ctx, func() {
					defer a.running.Done()
					a.promptLate(requested.Call, result)
				})
			}
		} else if !dropped() {
			a.mu.Lock()
			a.nativeAwaiting = true
			// A call refused past the limit opens no round of its own, so the reply it came in stays refused.
			answers := refusal == errToolRoundsSpent || a.nativeToolRoundLocked(requested.Round) ||
				noPerson && a.toolRounds >= maxToolRounds
			a.mu.Unlock()
			// The reply after the turn's last tool round must answer, as the cascade's does
			// (respondAfterTool). A model that cannot be asked that has its next calls refused.
			answer := model.Answer
			if answers && model.AnswersWithoutTools() {
				answer = model.AnswerWithoutTools
			}
			err := answer(requested.Call.ID, result, nil)
			if err == nil {
				a.askedApproval(requested.Call.ID)
				if bye := a.goodbyeOf(requested.Call.ID, false); bye != nil {
					goroutine.Go(a.ctx, func() { a.hangUpAfter(bye) })
				}
			} else {
				a.goodbyeOf(requested.Call.ID, true)
				a.mu.Lock()
				a.nativeAwaiting = false
				a.mu.Unlock()
				capabilities := model.Capabilities()
				if a.switching.Load() {
					a.logger.Warn("could not deliver a tool result while the speech session was being replaced", "error", err)
				} else if !capabilities.Resumable && capabilities.Tools {
					a.loseNativeWrite(model, err)
				} else if !a.deliveredUnpaidRefusal(model, err) {
					a.fail(err, "sts")
				}
			}
		} else {
			a.goodbyeOf(requested.Call.ID, true)
		}
		if left {
			goroutine.Go(a.ctx, func() {
				if err := a.Close(); err != nil {
					a.logger.Error("could not leave after transferring", "error", err)
				}
			})
		}
		return
	}
	a.noteToolDone(hold)
	// A tool that left the call did so before the caller's speech cancelled ctx, so the
	// agent still goes.
	if dropped() && !left {
		a.respondQueued()
		return
	}
	if !left {
		// A tool result is not something the caller can hear. Whether it worked or not,
		// somebody asked a question and is waiting on the answer, so the agent says it
		// rather than sitting on it until they happen to speak again.
		if follows {
			a.queueToolReply()
		}
		a.respondQueued()
		return
	}
	// Closing waits for the goroutine this is running on, so the agent cannot end its own
	// call from inside the loop handling the request to end it.
	goroutine.Go(a.ctx, func() {
		if err := a.Close(); err != nil {
			a.logger.Error("could not leave after transferring", "error", err)
		}
	})
}

// promptLate tells a native model the result of a call it cancelled, once nobody is talking and the
// caller waits for no reply.
func (a *Agent) promptLate(call llm.ToolCall, result string) {
	ticker := time.NewTicker(arrivalPoll)
	defer ticker.Stop()
	for {
		if a.Finish(a.ctx) != nil {
			return
		}
		a.mu.Lock()
		// waitingSince is set a moment after the caller stops. nativeAnswerDue covers that gap.
		free := !a.callerHasFloorLocked() && !a.nativeAnswerDue && !a.switching.Load()
		a.mu.Unlock()
		if free {
			break
		}
		select {
		case <-ticker.C:
		case <-a.ctx.Done():
			return
		}
	}
	session := a.speech()
	if err := a.promptSession(session, fmt.Sprintf(lateResult, call.Name, call.ID)+"\n"+result); err != nil && !a.deliveredUnpaidRefusal(session, err) {
		a.fail(err, "sts")
	}
}

// loggedTool is what "a tool call came back" says beside the agent logger's app_id, session and
// call: whose agent it was, under the key "model call timing" names it with, the connector
// the tool belongs to, and whether it failed and how. A call fails when it returned err or
// its runner reported a failure (ToolReport); error_code is the runner's, else timeout or
// cancelled for a context that ended, else error. The error a connector call returned is
// never logged, only what its runner reported, redacted; nor is the one a caller's own tool
// failed with (ToolReport.Client). What a call was asked and answered is not logged: it is the
// caller's and its users'.
func (a *Agent) loggedTool(report ToolReport, err error) []any {
	fields := []any{"agent_id", a.options.AgentID}
	if report.Connector != "" {
		fields = append(fields, "connector", report.Connector)
	}
	code, message := report.ErrorCode, report.Error
	switch {
	case code != "" || err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		code = routing.ErrorTimeout
	case errors.Is(err, context.Canceled):
		code = routing.ErrorCancelled
	default:
		code = "error"
	}
	if err != nil && report.Connector == "" && !report.Client {
		message = err.Error()
		// The model read other words than the error's own (toldOfRun); the operator reads the error.
		if told, ok := errors.AsType[toldAs](err); ok {
			message = told.err.Error()
		}
	}
	fields = append(fields, "success", code == "", "error_code", code)
	if message != "" {
		fields = append(fields, "error", store.SafeLogText(message))
	}
	return fields
}

// loggedAnswer is loggedTool for a confirmation: who, and whether the answer failed; no
// connector, error_code or error, which belong to the line of the run it approved.
func (a *Agent) loggedAnswer(err error) []any {
	return []any{"agent_id", a.options.AgentID, "success", err == nil}
}

// logToolBack writes "a tool call came back" for call, which ran in its TurnID for took and
// ended as outcome, with more fields after the identity and result fields every such line has.
func (a *Agent) logToolBack(call llm.ToolCall, identity []any, took time.Duration, outcome string, more ...any) {
	fields := append(identity, "tool", call.Name, "tool_call", call.ID, "turn", call.TurnID,
		"duration_ms", took.Milliseconds(), "outcome", outcome)
	a.logger.Info("a tool call came back", append(fields, more...)...)
}

// toolOutcome names how a tool call ended: cancelled, failed, refused by the router before
// the tool was called, come back after it was answered with stillRunning, or ok.
func toolOutcome(cancelled, failed, refused, answered bool) string {
	switch {
	case cancelled:
		return "cancelled"
	case failed:
		return "error"
	case refused:
		return "refused"
	case answered:
		return "still-running"
	}
	return "ok"
}

// followsTool reports whether what a tool returned earns a reply of its own.
//
// Pressing at a menu does not: the digits are the whole point of the tool and the menu is
// what answers next, so talking over it would be talking to nobody. A transfer asked for
// in a reply to a tool does not either, so a broken one cannot keep the line open by
// retrying itself. The caller is still told why no person is coming (alwaysTold), unless
// maxToolRounds replies to tools were made since they last spoke. Other tools chain, a lookup
// leading to the lookup it needed, and are always followed: a result nobody speaks is the
// answer lost. A reply that has chained maxToolRounds times is made to answer instead
// (respondAfterTool).
func (a *Agent) followsTool(requested harness.ToolRequested) bool {
	switch {
	case requested.Call.Name == toolPress:
		return false
	case a.options.Text:
		return true
	case telephonyTool(requested.Call.Name):
		return !strings.HasPrefix(requested.TurnID, toolPrefix)
	}
	return true
}

// callTool runs one tool, reporting what to tell the model and whether the agent has left
// the call.
func (a *Agent) callTool(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, bool, error) {
	if err := ctx.Err(); err != nil {
		// An end_call cancelled before it ran is a goodbye the caller spoke over, as one
		// cancelled while it waits on the goodbye is (endCall), and the model is told so.
		if call.Name == toolEndCall && a.options.Ender != nil && !a.options.Text && !a.native() {
			return llm.TextParts(endCallCancelled), false, nil
		}
		return nil, false, err
	}
	if spend := a.options.SpendToolRound; spend != nil && !spend(call.TurnID) {
		return nil, false, errSharedRoundsSpent
	}
	if a.nativeDelegationTool(call.Name) {
		return a.nativeDelegate(ctx, call)
	}

	if telephonyTool(call.Name) {
		if a.options.Telephony == nil {
			return nil, false, harness.Correctable(errors.New("agent: this call has no telephony"))
		}
		var result string
		var left bool
		var err error
		if call.Name == toolTransfer {
			result, left, err = a.transfer(ctx, call)
		} else {
			result, left, err = a.press(ctx, call)
		}
		return llm.TextParts(result), left, err
	}

	if call.Name == toolEndCall {
		if a.options.Ender == nil || a.options.Text {
			return nil, false, harness.Correctable(errors.New("agent: this call cannot be ended"))
		}
		// A native model says its goodbye after the result, so the call ends after that
		// (hangUpAfter) rather than here. The goodbye is set before the answer goes, so the
		// reply the answer brings cannot start unseen.
		if a.native() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.goodbye != nil {
				return llm.TextParts(endCallPending), false, nil
			}
			bye := &goodbye{call: call.ID, started: make(chan struct{}), done: make(chan struct{})}
			bye.ctx, bye.cancel = context.WithCancel(a.ctx)
			a.goodbye = bye
			return llm.TextParts(endCallNative), false, nil
		}
		result, left, err := a.endCall(ctx)
		return llm.TextParts(result), left, err
	}

	if call.Name == toolLookup {
		if a.knowledge == nil {
			return nil, false, harness.Correctable(errors.New("agent: this agent has no knowledge base"))
		}
		result, left, err := a.lookup(ctx, call)
		return llm.TextParts(result), left, err
	}

	if call.Name == toolSearch {
		if a.searcher == nil {
			return nil, false, harness.Correctable(errors.New("agent: this agent cannot search"))
		}
		result, left, err := a.search(ctx, call)
		return llm.TextParts(result), left, err
	}

	if call.Name == harness.LoadSkillTool && a.loadsSkills() {
		result, err := a.loadSkill(ctx, call)
		return llm.TextParts(result), false, err
	}

	if slices.Contains(harness.DeferredToolNames, call.Name) && a.defers() {
		result, err := a.runDeferred(call)
		return llm.TextParts(result), false, err
	}

	if a.options.ToolRunner == nil {
		return nil, false, harness.Correctable(fmt.Errorf("agent: %s is not a tool this agent can run", call.Name))
	}
	// A remote tool cannot end the call: leaving is the transfer's business, and a runner
	// that hung up would strand the conversation the agent is still holding history for.
	result, err := a.options.ToolRunner.Run(ctx, call)
	return result, false, err
}

// errSharedRoundsSpent refuses a call when Options.SpendToolRound has no round for it.
var errSharedRoundsSpent = harness.Correctable(errors.New("no tool rounds are left: answer with what you have"))

// errToolRoundsSpent refuses a native call made after the turn's last tool round. It gives the
// model the same AnswerNow note the cascade's last reply gets, without its final period, since
// executeTool adds a sentence of its own after it.
var errToolRoundsSpent = harness.Correctable(errors.New(strings.TrimSuffix(harness.AnswerNow, ".")))

// errNobodyAnswered says that nobody picked up a warm transfer in time.
var errNobodyAnswered = harness.Correctable(errors.New("nobody answered the transfer, so you are still on the call " +
	"with the caller"))

// errTransferring refuses a transfer asked for while a warm one is not over.
var errTransferring = harness.Correctable(errors.New("another transfer in this conversation is still in " +
	"progress. You cannot start a new one until it ends"))

// errStillRinging refuses a transfer asked for soon after an interrupt ended the wait of a warm one.
var errStillRinging = harness.Correctable(errors.New("the phone from the last transfer may still be ringing. " +
	"Wait a minute before you start a new transfer"))

// errCallerNotAsked refuses a warm transfer when the last one left the agent on the call and nobody has
// spoken since.
var errCallerNotAsked = harness.Correctable(errors.New("the last transfer did not finish, and the caller has not spoken " +
	"since. Say what happened and ask what they want before you try again"))

// errTooManyUnfinished ends the result of the last warm transfer that maxUnfinished allows, and refuses each
// one after it.
var errTooManyUnfinished = harness.Correctable(fmt.Errorf("%d transfers in this conversation did not finish, so you cannot "+
	"start another one. Offer the caller something else", maxUnfinished))

// errIntroductionCut says that the person has joined, but the introduction did not play to its end.
var errIntroductionCut = harness.Correctable(errors.New("the person you transferred the caller to is on the call, but your " +
	"introduction was interrupted"))

// errPersonLeft says that the person has joined, but left before the end of the introduction.
var errPersonLeft = harness.Correctable(errors.New("the person you transferred the caller to joined and then left, so you are " +
	"still on the call with the caller"))

// errPersonRefused says that the person has joined and heard the introduction, but refused to take the caller.
var errPersonRefused = harness.Correctable(errors.New("the person you transferred the caller to is on the call, but did not " +
	"accept the transfer, so you are still on the call with the caller"))

// alwaysTold are the failures of a transfer that earn a reply in a follow-up turn too, where a
// transfer normally earns none (followsTool). Without one the caller hears only silence.
var alwaysTold = []error{errNobodyAnswered, errTransferring, errStillRinging, errCallerNotAsked, errTooManyUnfinished, errIntroductionCut, errPersonLeft, errPersonRefused}

// notOffered is the refusal of a call for a tool the model was not offered. It names only the
// tool the model asked for, since a tool the session hides must not be described to it.
func notOffered(name string) error {
	return harness.Correctable(fmt.Errorf("%s is not one of your tools. Use only the tools you were given", name))
}

// transferCallersTool is Options.CallersTool for a transfer's number, nil when Destinations
// are set: a transfer then goes to a destination by name, never to a number a tool gave.
func (a *Agent) transferCallersTool() func(id, name string) bool {
	callers := a.options.CallersTool
	if len(a.options.Destinations) > 0 || callers == nil {
		return nil
	}
	a.mu.Lock()
	handedBack := maps.Clone(a.handedBack)
	a.mu.Unlock()
	return func(id, name string) bool { return callers(name, handedBack[id]) }
}

// refusedTransfer reports whether a transfer to this number must be refused. When it must,
// it returns the text to tell the model and true. With Destinations it always returns false,
// because a transfer then names a destination and never a number.
func (a *Agent) refusedTransfer(record []llm.Message, call llm.ToolCall, told string) (string, bool) {
	if len(a.options.Destinations) > 0 {
		return "", false
	}
	// A SIP address has no digits, so the number checks below cannot find it. The operator can
	// name one only as a destination.
	var arguments transferArguments
	if call.Name == toolTransfer && json.Unmarshal([]byte(call.Arguments), &arguments) == nil && sipuri.Is(arguments.To) {
		return sipTransferResult, true
	}
	// Anyone can put a number on a web page or in a connector's result, so an agent that has
	// read them takes a number only from what the operator wrote.
	if a.searched.Load() || a.options.ReadsOutsideText {
		to, unsourced := unsourcedTransfer(nil, call, a.options.OperatorInstructions, nil)
		return outsideTransferResult(to), unsourced
	}
	to, unsourced := unsourcedTransfer(record, call, told, a.transferCallersTool())
	return unsourcedTransferResult(to), unsourced
}

// offeredTool is the tool called name as the model is offered it now, the native model's
// delegation tools included when offered.
func (a *Agent) offeredTool(name string) (harness.Tool, bool) {
	if a.nativeDelegationTool(name) {
		return harness.Tool{Name: name}, true
	}
	return a.availableTools().Lookup(name)
}

// availableTools is what the voice model is offered, which is the configured set minus
// whatever nothing on this call can carry out. Offering a transfer the agent cannot make
// would have it promise the caller a person and then sit there.
func (a *Agent) availableTools() harness.Tools {
	var available harness.Tools
	draws := a.draws()
	for _, tool := range a.tools().Tools {
		if draws && tool.Name == GenerateImageTool {
			continue
		}
		if tool.Name == toolTransfer && len(a.options.Destinations) > 0 {
			tool = DestinationTransfer(a.options.Destinations)
		}
		runnable := a.options.ToolRunner != nil
		switch {
		case tool.Name == toolPress:
			runnable = a.options.Telephony != nil && a.options.Telephony.Placed()
		case telephonyTool(tool.Name):
			runnable = a.options.Telephony != nil
		case tool.Name == toolEndCall:
			runnable = a.options.Ender != nil && !a.options.Text
			// The config's condition is written as a condition, which on its own reads as a
			// statement of fact.
			tool.Description = strings.TrimSpace(tool.Description) + " Call it when: " +
				cmp.Or(strings.TrimSpace(a.options.EndCallWhen), defaultEndCallWhen)
		case tool.Name == toolLookup:
			runnable = a.knowledge != nil
		case tool.Name == toolSearch:
			runnable = a.searcher != nil
		}
		if runnable {
			available.Tools = append(available.Tools, tool)
		}
	}
	if a.offersConfirm() {
		available.Tools = append(available.Tools, confirmToolDefinition())
	}
	if a.loadsSkills() {
		available.Tools = append(available.Tools, a.options.Skills.LoadTool())
	}
	if a.runsCode() {
		available.Tools = append(available.Tools, harness.SandboxTool(a.options.Sandbox))
	}
	if draws {
		available.Tools = append(available.Tools, generateImageTool())
	}
	if a.forgets() {
		available.Tools = append(available.Tools, forgetMemoriesToolDefinition())
	}
	// Last, so a tool the model loads is added after everything it was offered before.
	available.Tools = append(available.Tools, a.offeredDeferred()...)
	return available
}

// loadsSkills reports whether this agent's skills are read by the model holding the
// conversation rather than handed to a subagent: a written conversation with skills and no
// subagent. A tool of the caller's own by the same name, offered or deferred, keeps the name.
func (a *Agent) loadsSkills() bool {
	if !a.options.Text || a.options.SubagentTarget != "" || len(a.options.Skills.Skills) == 0 {
		return false
	}
	return !a.callerHas(harness.LoadSkillTool)
}

// loadSkill hands the model a skill's instructions to follow itself, or with a path one of
// the files the skill brought, so it reads only the ones it needs.
func (a *Agent) loadSkill(ctx context.Context, call llm.ToolCall) (string, error) {
	var arguments struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", harness.Correctable(fmt.Errorf("agent: could not read the load_skill arguments: %w", err))
	}
	name := strings.TrimSpace(arguments.Name)
	if file := strings.TrimSpace(arguments.Path); file != "" {
		content, err := a.options.Skills.File(ctx, name, file)
		if err != nil {
			return "", err
		}
		result, err := json.Marshal(map[string]string{"name": name, "path": file, "content": content})
		return string(result), err
	}
	loaded, err := a.options.Skills.Read(ctx, name)
	if err != nil {
		return "", err
	}
	instructions := loaded.Instructions
	if len(loaded.Files) > 0 {
		instructions += "\n\n" + harness.Listing(name, slices.Sorted(maps.Keys(loaded.Files)), a.runsCode())
		a.mu.Lock()
		if a.skillFiles == nil {
			a.skillFiles = map[string]map[string]string{}
		}
		a.skillFiles[name] = loaded.Files
		a.mu.Unlock()
	}
	result, err := json.Marshal(map[string]string{"name": name, "instructions": instructions})
	return string(result), err
}

// runsCode reports whether the model holding a written conversation runs code itself: it
// has a sandbox and no subagent to hand code to. A tool of the caller's own by the same
// name, offered or deferred, keeps the name.
func (a *Agent) runsCode() bool {
	if !a.options.Text || a.options.SubagentTarget != "" || a.options.Sandbox == nil {
		return false
	}
	return !a.callerHas(sandbox.ToolName)
}

// connected are the sandbox's late grants' bindings the user has connected by now
// (sandbox.Connecting).
func (a *Agent) connected() []string {
	box, ok := a.options.Sandbox.(sandbox.Connecting)
	if !ok {
		return nil
	}
	return box.Connected()
}

// runCode runs what the model wrote in the sandbox, with the scripts of every skill it has
// loaded put there first, and says what happened. The files the code handed back are
// published and returned for the reply to carry.
//
// Code that ran and failed is described rather than returned as an error: the model can
// only do something sensible about it if it is told how it failed.
func (a *Agent) runCode(ctx context.Context, call llm.ToolCall) (string, []sandbox.Attachment, *sandbox.Refusal, error) {
	var arguments struct {
		Code  string   `json:"code"`
		Files []string `json:"files"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", nil, nil, harness.Correctable(fmt.Errorf("agent: could not read the run_code arguments: %w", err))
	}
	if err := a.writeSkillFiles(ctx); err != nil {
		if told := toldOfRun(err); told != nil {
			return "", nil, nil, told
		}
		return "", nil, nil, fmt.Errorf("agent: could not put the skills' files in the sandbox: %w", err)
	}
	result, err := a.options.Sandbox.Run(ctx, arguments.Code, arguments.Files)
	if told := toldOfRun(err); told != nil {
		return "", nil, nil, told
	}
	if err != nil {
		return "", nil, nil, fmt.Errorf("agent: could not run the code: %w", err)
	}
	said, files := harness.HandBack(ctx, a.options.Publish, result, a.logger)
	return said, files, result.Refused, nil
}

// toldOfRun is what the model is told of a sandbox that would not run its code, when it may be
// told more than that the tool failed: the organization runs as many sandboxes as its limits
// allow, which a sandbox being made or started again for the skills' files meets too, or the
// code ran past its timeout. It is nil for any other failure.
func toldOfRun(err error) error {
	if busy, refused := errors.AsType[*policy.SandboxesBusy](err); refused {
		// The model is told the limit and nothing else of the organization, since the person it
		// talks to may be the customer's end user. The developer's log keeps err's own words.
		if busy.Most == 0 {
			return harness.Correctable(toldAs{"this organization may not run sandboxes, so the code cannot run. " +
				"Do not try again", err})
		}
		return harness.Correctable(toldAs{"no sandbox is free to run the code: the organization already runs " +
			sandbox.Count(busy.Most, "sandbox") + " at the same time, which is its limit. Try again when one of them stops", err})
	}
	if timeout, stopped := errors.AsType[*sandbox.TimedOut](err); stopped {
		return harness.Correctable(toldAs{"the code ran longer than " + sandbox.Words(timeout.After) +
			" and was stopped, so nothing it printed came back. Make it do less in one run", err})
	}
	return nil
}

// writeSkillFiles puts the files of each skill loaded so far that brought scripts into the
// sandbox under skills/<name>/, unless they are already there as they now are. A sandbox made
// again, after its provider deleted it, gets all of them again.
func (a *Agent) writeSkillFiles(ctx context.Context) error {
	a.mu.Lock()
	scripted := slices.ContainsFunc(slices.Collect(maps.Values(a.skillFiles)), func(files map[string]string) bool {
		return len(harness.Scripts(slices.Collect(maps.Keys(files)))) > 0
	})
	a.mu.Unlock()
	if !scripted {
		return nil
	}
	generation, err := a.options.Sandbox.Ready(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if generation != a.sandboxGeneration {
		a.writtenFiles, a.sandboxGeneration = nil, generation
	}
	stale := map[string]map[string]string{}
	for name, files := range a.skillFiles {
		if len(harness.Scripts(slices.Collect(maps.Keys(files)))) > 0 && !maps.Equal(a.writtenFiles[name], files) {
			stale[name] = files
		}
	}
	a.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(stale)) {
		files := stale[name]
		for _, file := range slices.Sorted(maps.Keys(files)) {
			if err := a.options.Sandbox.Write(ctx, harness.BundlePath(name, file), []byte(files[file])); err != nil {
				return err
			}
		}
		a.mu.Lock()
		if a.writtenFiles == nil {
			a.writtenFiles = map[string]map[string]string{}
		}
		a.writtenFiles[name] = files
		a.mu.Unlock()
	}
	return nil
}

// Tools names what the agent may do rather than say on this call.
func (a *Agent) Tools() []string {
	var names []string
	for _, tool := range a.availableTools().Tools {
		names = append(names, tool.Name)
	}
	return names
}

// ToolDefinitions is what the model is offered on this call, as it is sent.
func (a *Agent) ToolDefinitions() []llm.Tool { return a.availableTools().Requests() }

// transfer hands the caller to a human and leaves.
//
// A warm transfer waits for the human to be on the call before saying anything, because a
// summary spoken to an empty seat introduces nobody. Everyone in the call hears it, the
// caller included, which is why the model is told to write it as though they were listening.
// When nobody answers, the agent stays with the caller. The agent does not stop the summary when people
// speak, and it leaves after the whole summary has played, unless the person refused to take the caller.
func (a *Agent) transfer(ctx context.Context, call llm.ToolCall) (told string, left bool, err error) {
	var arguments transferArguments
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", false, harness.Correctable(fmt.Errorf("agent: could not read the transfer arguments: %w", err))
	}
	warm := strings.TrimSpace(arguments.Summary) != ""
	if len(a.options.Destinations) > 0 {
		// Whatever number the model wrote is ignored: with destinations it names one.
		chosen, found := a.destination(arguments.Destination)
		if !found {
			return fmt.Sprintf(didNotWork+"%q is not somewhere you can transfer to. Choose one of: %s.",
				arguments.Destination, strings.Join(a.destinationNames(), ", ")), false, nil
		}
		arguments.To = cmp.Or(chosen.SipURI, chosen.Number)
		warm = chosen.Warm
		if !warm {
			arguments.Summary = ""
		}
	}
	if strings.TrimSpace(arguments.To) == "" {
		return "", false, harness.Correctable(errors.New("agent: a transfer needs a number to transfer to"))
	}

	if refusal := a.transfers.begin(a, warm); refusal != nil {
		return "", false, refusal
	}
	var ring time.Duration
	if warm {
		defer a.transfers.end()
		// The caller may speak while the phone rings, and that must not end the transfer.
		a.HoldTool(call.ID)
		// An interrupt that came before the hold has cancelled the transfer, so nobody is dialled.
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		ring = transferRing
	}

	known := a.heardSoFar()
	leg, err := a.options.Telephony.Transfer(ctx, arguments.To, ring)
	dialled := time.Now()
	var joined []string
	if warm && err == nil {
		joined = a.awaitArrival(ctx, known, arrivalTimeout)
	}
	if warm && ctx.Err() != nil {
		// The wait returns nobody once the interrupt has ended it, so who is heard now counts too.
		if len(joined) == 0 && !a.arrived(known) {
			a.options.Telephony.StopRinging(ctx, leg)
			// The dialled phone may keep ringing, since some vendors cannot hang up and an interrupted
			// dial returns no leg. Whoever answers must not be counted as the person of the next transfer.
			a.transfers.interrupted(dialled.Add(arrivalTimeout))
			return "", false, ctx.Err()
		}
		return "", false, a.keptByTransfer(ctx.Err())
	}
	if err != nil {
		if len(a.options.Destinations) > 0 {
			// The model is told the failure, and the error may quote the number it must not see.
			a.logger.Error("transfer failed", "to", arguments.To, "error", err)
			return "", false, harness.Correctable(fmt.Errorf("agent: the transfer to %s did not go through", arguments.Destination))
		}
		return "", false, fmt.Errorf("agent: transfer to %s: %w", arguments.To, err)
	}
	if warm {
		if len(joined) == 0 {
			a.logger.Info("nobody answered the transfer in time, so the agent stays on the call", "to", arguments.To)
			a.options.Telephony.StopRinging(ctx, leg)
			return "", false, a.keptByTransfer(errNobodyAnswered)
		}
		a.mu.Lock()
		if strings.TrimSpace(arguments.Summary) != "" {
			a.introduction = &introduction{ctx: ctx, known: known}
		} else if hold := a.toolHolds[call.ID]; hold != nil {
			// Another tool call with the same id may have finished and removed this hold.
			hold.cancels = true
		}
		a.mu.Unlock()
	}
	a.emitter.Send(Transferred{
		TurnID:  call.ID,
		To:      arguments.To,
		Summary: arguments.Summary,
	})

	summary := strings.TrimSpace(arguments.Summary)
	if summary == "" {
		// Wait for the handover announcement spoken in this reply before leaving. Native
		// providers can hold the turn open until the tool answer arrives, so only cascade
		// waits here. Transfer already dialled out, so leave even if Finish was cancelled.
		if !a.native() {
			_ = a.Finish(ctx)
		}
		return "The caller has been transferred and you have left the call.", true, nil
	}

	defer func() {
		if !left {
			a.mu.Lock()
			a.introduction = nil
			a.mu.Unlock()
			err = a.keptByTransfer(err)
		}
	}()
	a.awaitGreeting(ctx)
	if ctx.Err() != nil || a.allLeft(joined) {
		return "", false, a.introductionCut(joined)
	}
	turnID := handoffPrefix + turnStamp()
	a.lockAfterAbandoningGenerating()
	a.introduction.asked = true
	if !a.native() {
		a.introduction.turn = turnID
	}
	a.speakingTurn = turnID
	a.clearTailHeardLocked()
	a.mu.Unlock()
	a.turns.started(turnID, kindHandoff)

	// A model or a voice that drops the introduction must not keep the agent on the call forever, since
	// people cannot stop it by speaking.
	finishCtx, cancelFinish := context.WithTimeout(ctx, goodbyeLength)
	defer cancelFinish()
	// A native model has no way to read the summary out, so it is asked to introduce the
	// caller from it instead.
	if model := a.speech(); model != nil {
		// Mark awaiting before prompting so Finish waits for the prompted reply to start
		// and play out rather than returning while turnPhase is still idle.
		a.mu.Lock()
		a.nativeAwaiting = true
		a.mu.Unlock()
		if err := model.Prompt("A colleague has just joined the call to take over. Introduce the caller to them from this summary, then stop: " + summary); err != nil {
			a.mu.Lock()
			a.nativeAwaiting = false
			if a.speakingTurn == turnID {
				a.speakingTurn = ""
				a.saying = ""
			}
			a.mu.Unlock()
			return "", false, fmt.Errorf("agent: speak the handover summary: %w", err)
		}
	} else if err := a.speakSummary(finishCtx, turnID, summary); err != nil {
		a.mu.Lock()
		if a.speakingTurn == turnID {
			a.speakingTurn = ""
			a.saying = ""
		}
		a.mu.Unlock()
		if !errors.Is(err, ttsrouter.ErrInterrupted) {
			return "", false, fmt.Errorf("agent: speak the handover summary: %w", err)
		}
	}
	// Finish can return nil because the interruption made the agent quiet, so ctx is checked too.
	err = cmp.Or(a.finishUnless(finishCtx, func() bool { return a.abandonedTurn(turnID) }), ctx.Err())
	if err == nil {
		a.awaitDecision(ctx, joined)
		err = ctx.Err()
	}
	if ctx.Err() != nil && a.ctx.Err() == nil {
		// An API interrupt cancels ctx before it stops the reply. We clear the turn below, so Interrupt would
		// not find the reply, and we stop it here.
		a.abandonReply(stt.Participant{}, func(speaking string) bool { return speaking == turnID }, interruption{cause: causeAPI}, false)
	}
	gone, refused := a.allLeft(joined), a.refused()
	late := errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
	if (gone || refused) && errors.Is(err, context.DeadlineExceeded) {
		// The agent stays, so it must not go on with a summary that has nobody to hear it.
		a.abandonReply(stt.Participant{}, nil, interruption{}, false)
	}
	a.mu.Lock()
	introduced := err == nil && a.introducedLocked()
	if a.introduction.awaited() {
		a.nativeAwaiting = false
	}
	if !introduced && a.speakingTurn == turnID {
		a.speakingTurn = ""
		a.saying = ""
	}
	a.mu.Unlock()
	switch {
	case gone || !introduced && !late:
		return "", false, a.introductionCut(joined)
	case refused:
		a.logger.Info("the person did not accept the transfer, so the agent stays on the call", "to", arguments.To)
		a.act(a.converse.Weighed(known))
		return "", false, errPersonRefused
	case late:
		a.logger.Warn("handover summary did not finish in time, leaving the call", "to", arguments.To)
		return "The caller has been transferred and you have left the call.", true, nil
	}
	return "The caller has been introduced and transferred, and you have left the call.", true, nil
}

// keptByTransfer counts a warm transfer that did not hand the caller over. It returns err with what
// the model may do next.
func (a *Agent) keptByTransfer(err error) error {
	if a.ctx.Err() != nil {
		// The app stopped voice during the transfer. It counts towards the limit, but the next agent may transfer
		// before anybody speaks.
		a.transfers.interrupted(time.Time{})
		return err
	}
	if a.transfers.keptAgent() {
		if !errors.Is(err, harness.ErrCorrectable) {
			// The text below hides this failure from the model, and so from the log of the tool call too.
			a.logger.Error("the last transfer that the limit allows failed", "error", err)
		}
		return fmt.Errorf("%w. %w", toolTold{err}, errTooManyUnfinished)
	}
	if errors.Is(err, errNobodyAnswered) || errors.Is(err, errPersonLeft) {
		return fmt.Errorf("%w. You can try again if the caller wants you to", err)
	}
	return err
}

// speakSummary gives the voice the summary, and waits for the voice to take it until ctx ends. A voice
// whose connection is stuck can block speakWhole for much longer.
func (a *Agent) speakSummary(ctx context.Context, turnID, summary string) error {
	taken := make(chan error, 1)
	a.running.Add(1)
	goroutine.Go(a.ctx, func() {
		defer a.running.Done()
		taken <- a.speakWhole(turnID, summary)
	})
	select {
	case err := <-taken:
		return err
	case <-ctx.Done():
		return nil
	}
}

// endCall hangs up once the goodbye the model said with the call has been heard. The
// caller speaking before then cancels ctx, which keeps the call; after, the call ends.
//
// Finish returns once the agent is quiet, and a goodbye the caller cut off leaves it as
// quiet as one heard to its end: an interruption cancels ctx and then drops the speech, and
// Finish, looking after both, as a busy machine has it, takes the quiet for the goodbye heard.
// A cancelled ctx is the caller's, however Finish returned.
func (a *Agent) endCall(ctx context.Context) (string, bool, error) {
	if a.Finish(ctx) != nil || ctx.Err() != nil {
		return endCallCancelled, false, nil
	}
	return a.hangUp(ctx)
}

func (a *Agent) hangUp(ctx context.Context) (string, bool, error) {
	if ctx.Err() != nil {
		return endCallCancelled, false, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endCallTimeout)
	defer cancel()
	if err := a.options.Ender.EndCall(ctx); err != nil {
		if deferred, ok := errors.AsType[*EndDeferred](err); ok {
			return deferred.Reason, false, nil
		}
		return "", false, fmt.Errorf("agent: end the call: %w", err)
	}
	return "You have ended the call.", true, nil
}

// goodbyeOf returns the goodbye the end_call call set, if it is still the pending one.
// With drop, it is cancelled and forgotten instead: its answer never reached the model.
func (a *Agent) goodbyeOf(call string, drop bool) *goodbye {
	a.mu.Lock()
	defer a.mu.Unlock()
	bye := a.goodbye
	if bye == nil || bye.call != call {
		return nil
	}
	if drop {
		bye.cancel()
		a.goodbye = nil
		return nil
	}
	return bye
}

// hangUpAfter ends the call once a native model's goodbye has been heard, or once it has
// gone goodbyeWait without starting one or goodbyeLength without finishing it. The caller
// speaking before the call ends cancels its context, which keeps the call.
func (a *Agent) hangUpAfter(bye *goodbye) {
	ctx := bye.ctx
	defer func() {
		a.mu.Lock()
		if a.goodbye == bye {
			a.goodbye = nil
		}
		a.mu.Unlock()
		bye.cancel()
	}()
	start := time.NewTimer(goodbyeWait)
	defer start.Stop()
	timedOut := false
	waitFinish := false
	select {
	case <-bye.started:
		waitFinish = true
	case <-start.C:
		a.mu.Lock()
		if bye.reply != "" {
			// A goodbye started right as goodbyeWait elapsed; give it goodbyeLength.
			waitFinish = true
		} else {
			// The model obeyed "say nothing more" so replyStarted never cleared
			// nativeAwaiting; release it so Finish drains any pre-tool audio.
			a.nativeAwaiting = false
			// If a pre-tool same-turn response itself stalled, hang up directly rather
			// than waiting forever on generating/utterances in Finish.
			timedOut = a.generating || a.utterances > 0
		}
		a.mu.Unlock()
	case <-ctx.Done():
		return
	}
	if waitFinish {
		finish := time.NewTimer(goodbyeLength)
		defer finish.Stop()
		select {
		case <-bye.done:
		case <-finish.C:
			timedOut = true
		case <-ctx.Done():
			return
		}
	}
	var left bool
	var err error
	if timedOut {
		// The goodbye or pre-tool turn never completed within its bound, so hang up
		// directly rather than waiting in Finish on the stalled state.
		_, left, err = a.hangUp(ctx)
	} else {
		_, left, err = a.endCall(ctx)
	}
	if err != nil {
		a.logger.Error("could not end the call", "error", err)
	}
	if !left {
		return
	}
	if err := a.Close(); err != nil {
		a.logger.Error("could not leave after ending the call", "error", err)
	}
}

func (a *Agent) destination(name string) (Destination, bool) {
	name = strings.TrimSpace(name)
	for _, destination := range a.options.Destinations {
		if strings.EqualFold(destination.Name, name) {
			return destination, true
		}
	}
	return Destination{}, false
}

func (a *Agent) destinationNames() []string {
	names := make([]string, 0, len(a.options.Destinations))
	for _, destination := range a.options.Destinations {
		names = append(names, destination.Name)
	}
	return names
}

// press presses digits at a menu.
func (a *Agent) press(ctx context.Context, call llm.ToolCall) (string, bool, error) {
	var arguments pressArguments
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", false, harness.Correctable(fmt.Errorf("agent: could not read the press arguments: %w", err))
	}
	digits := strings.TrimSpace(arguments.Digits)
	if digits == "" {
		return "", false, harness.Correctable(errors.New("agent: pressing needs digits to press"))
	}

	if err := a.options.Telephony.SendDigits(ctx, digits); err != nil {
		// The digits are often a PIN or an account number, and this error is logged.
		return "", false, fmt.Errorf("agent: press: %w", err)
	}
	a.emitter.Send(Pressed{TurnID: call.ID, Digits: digits})
	return fmt.Sprintf("You pressed %s. Wait for the menu to answer before saying anything.",
		digits), false, nil
}

// resolveToolLocked records what a tool returned, so the next turn carries the outcome.
// The caller holds the lock while recording both the result and whether it earns a reply.
//
// The result is a message rather than a note because the model asked for it by name: a
// provider matches every call against a result, and a conversation that replays the call
// without one is refused.
//
// A call answered with stillRunning at an interruption (hold) has its result added as the
// caller's message instead (lateResult). While the history ends in calls not all answered
// (callsOpen), that message is held back, so it never comes between a call and its
// result, and added once they are.
//
// A call answered with stillRunning and then cancelled was dropped, and what it returned
// is nothing anybody is waiting for. A transfer whose person has joined is not dropped
// (errIntroductionCut).
func (a *Agent) resolveToolLocked(call llm.ToolCall, parts []llm.ContentPart, hold *toolHold, cancelled bool) {
	message := llm.Message{
		Role:       llm.ToolResult,
		ToolCallID: call.ID,
	}
	late := false
	if hold != nil {
		hold.resolved = true
		if hold.answered && cancelled {
			return
		}
		if hold.answered {
			// On the caller's side for the provider's sake, and said by nobody on the call.
			message = llm.Message{Role: llm.User, Typed: true, Router: true}
			parts = append(llm.TextParts(fmt.Sprintf(lateResult, call.Name, call.ID)), parts...)
			late = true
		}
	}
	if llm.HasImage([]llm.Message{{Parts: parts}}) {
		message.Parts = parts
	} else {
		message.Content = llm.TextOf(parts)
	}
	if late {
		a.lateResults = append(a.lateResults, message)
	} else {
		a.history = append(a.history, message)
	}
	if !callsOpen(a.history) {
		a.history = append(a.history, a.lateResults...)
		a.lateResults = nil
	}
}

// looksItself reports whether a tool's pictures are shown to the conversation model rather
// than handed to a vision worker: there is no worker to hand them to, as in a chat, and the
// model takes images.
func (a *Agent) looksItself() bool {
	a.mu.Lock()
	current, model := a.harness, a.llm
	a.mu.Unlock()
	return current != nil && !current.Offers(visionSkill) && model != nil && model.Capabilities().Accepts(llm.ModalityImage)
}

// toolPicturesSeen is history with the pictures tools showed the model replaced by a note,
// for a new turn: like a person's photos, a tool's pictures are seen with the reply they
// came back for alone, rather than paid for again on every turn after it.
func toolPicturesSeen(history []llm.Message) []llm.Message {
	if !llm.HasImage(history) {
		return history
	}
	out := append([]llm.Message(nil), history...)
	for i, message := range out {
		if message.Role != llm.ToolResult || !message.HasImage() {
			continue
		}
		var words []llm.ContentPart
		for _, part := range message.Parts {
			if part.Image == nil {
				words = append(words, part)
			}
		}
		words = append(words, llm.ContentPart{Text: pictureSeen})
		out[i].Parts, out[i].Content = nil, llm.TextOf(words)
	}
	return out
}

// pictureSeen stands for a tool's picture once the reply it came back for is over.
const pictureSeen = "[the picture this returned was seen with an earlier reply]"

// callsOpen reports whether history ends in an assistant message with a tool call that no
// result after it answers yet.
func callsOpen(history []llm.Message) bool {
	return len(openCalls(history)) > 0
}

// openCalls returns the tool calls of the assistant message history ends on that no
// result after it answers yet.
func openCalls(history []llm.Message) []llm.ToolCall {
	answered := map[string]bool{}
	i := len(history) - 1
	for ; i >= 0 && history[i].Role == llm.ToolResult; i-- {
		answered[history[i].ToolCallID] = true
	}
	if i < 0 || history[i].Role != llm.Assistant {
		return nil
	}
	var open []llm.ToolCall
	for _, call := range history[i].ToolCalls {
		if !answered[call.ID] {
			open = append(open, call)
		}
	}
	return open
}

// toolHold is one call whose tool goes on after an interruption. Its fields are guarded by
// Agent.mu.
type toolHold struct {
	// answered is set once the call was answered with stillRunning.
	answered bool
	// resolved is set once its result went into the history.
	resolved bool
	// cancels marks a hold created solely to answer an open call before a new user turn
	// (answerOpenCallsLocked), so interruption still cancels tools that asked to be cancelled.
	cancels bool
}

// holdOnInterrupt returns the hold prepareTool registered for call, and answers the call
// with stillRunning the moment ctx ends when its runner lets it finish anyway
// (ToolPolicy.Waits). Nil for a telephony tool, which an interruption cancels.
func (a *Agent) holdOnInterrupt(ctx context.Context, call llm.ToolCall) *toolHold {
	a.mu.Lock()
	hold := a.toolHolds[call.ID]
	a.mu.Unlock()
	if hold != nil && !hold.cancels && a.options.ToolPolicy != nil && a.options.ToolPolicy(call.Name).Waits {
		context.AfterFunc(ctx, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.answerLocked(call.ID, hold, call.Name)
		})
	}
	return hold
}

// answerOpenCallsLocked answers any assistant tool calls left open at the end of a.history
// with stillRunning before a new user turn is appended, preventing HTTP 400 errors from
// providers that reject a user message directly after an unanswered tool call.
// The caller holds a.mu.
func (a *Agent) answerOpenCallsLocked() {
	open := openCalls(a.history)
	if len(open) == 0 {
		return
	}
	if a.toolHolds == nil {
		a.toolHolds = map[string]*toolHold{}
	}
	for _, call := range open {
		hold := a.toolHolds[call.ID]
		if hold == nil {
			hold = &toolHold{cancels: true}
			a.toolHolds[call.ID] = hold
		}
		a.answerLocked(call.ID, hold, call.Name)
	}
}

// answerLocked answers a call whose tool is still running with stillRunning, so the next
// turn replays it answered and is not held up by it. The caller holds the lock.
func (a *Agent) answerLocked(callID string, hold *toolHold, fallbackName string) {
	if hold.resolved || hold.answered {
		return
	}
	hold.answered = true
	if a.pendingTools > 0 {
		a.pendingTools--
	}
	a.history = append(a.history, llm.Message{
		Role: llm.ToolResult, ToolCallID: callID, Content: stillRunningAnswer(cmp.Or(a.toolsRunning[callID], fallbackName)),
	})
	if !callsOpen(a.history) {
		a.history = append(a.history, a.lateResults...)
		a.lateResults = nil
	}
}

// stopTools ends the tools still running when the caller takes the floor: a telephony
// tool is cancelled, and any other is answered with stillRunning and left to finish.
func (a *Agent) stopTools() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, cancel := range a.toolCancels {
		if hold := a.toolHolds[id]; hold != nil && !hold.cancels {
			a.answerLocked(id, hold, "")
			continue
		}
		cancel()
	}
	a.toolReply = false
}

// cancelToolsLocked cancels the tools stopTools cancels, and leaves the ones it answers
// (toolHolds) to it. The caller holds the lock.
func (a *Agent) cancelToolsLocked() {
	for id, cancel := range a.toolCancels {
		if hold := a.toolHolds[id]; hold == nil || hold.cancels {
			cancel()
		}
	}
}

// HoldTool makes a running call that an interruption would cancel outlive one from now on,
// as a call to a tool that never asked to be cancelled does: answered stillRunning, and its
// result told when it comes. It reports false when the call is not running, which for a
// call that was is an interruption that came first.
func (a *Agent) HoldTool(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	id = a.runningAsLocked(id)
	if ctx, running := a.toolContexts[id]; !running || ctx.Err() != nil {
		return false
	}
	if a.toolHolds == nil {
		a.toolHolds = map[string]*toolHold{}
	}
	if a.toolHolds[id] == nil {
		a.toolHolds[id] = &toolHold{}
	} else {
		a.toolHolds[id].cancels = false
	}
	return true
}

// dropTool cancels the calls to a tool still running, because the caller no longer wants
// what they would return.
func (a *Agent) dropTool(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, running := range a.toolsRunning {
		if !a.runsToolLocked(id, running, name) {
			continue
		}
		if hold := a.toolHolds[id]; hold != nil {
			a.answerLocked(id, hold, name)
		}
		if cancel := a.toolCancels[id]; cancel != nil {
			cancel()
		}
	}
}

// runsToolLocked reports whether running tool call id is executing name, directly or via an
// approved confirm_tool_call wrapper. The caller holds a.mu.
func (a *Agent) runsToolLocked(id, running, name string) bool {
	if running == name {
		return true
	}
	if running != confirmTool {
		return false
	}
	for _, run := range a.approvedRuns {
		if run.confirmation == id && run.tool == name {
			return true
		}
	}
	return false
}

// heardSoFar is who the agent has opened a transcription session for, which is everyone it
// has heard speak.
func (a *Agent) heardSoFar() map[string]struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()

	known := make(map[string]struct{}, len(a.listeners)+len(a.arrivals))
	for id := range a.listeners {
		known[id] = struct{}{}
	}
	// A native agent opens no listeners, so who it has heard is who has sent it audio.
	for id := range a.arrivals {
		known[id] = struct{}{}
	}
	return known
}

// awaitArrival waits up to timeout for a voice the agent had not heard before, and returns
// who arrived. The transfer keeps these ids, since a transcriber that stops takes its person
// off the list of listeners while they are still on the call.
//
// Someone joining is not announced to the agent, but the first thing a person does on
// answering a call is say hello, and a participant the agent has never heard is a
// participant who has just started talking. That is close enough to an arrival to introduce
// the caller to.
func (a *Agent) awaitArrival(ctx context.Context, known map[string]struct{}, timeout time.Duration) []string {
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(arrivalPoll)
	defer ticker.Stop()

	for {
		select {
		case <-deadline.Done():
			// Somebody may have spoken since the last check.
			if ctx.Err() != nil {
				return nil
			}
			return a.newcomers(known)
		case <-ticker.C:
			if joined := a.newcomers(known); len(joined) > 0 {
				return joined
			}
		}
	}
}

// arrived reports whether anyone is being listened to who was not before.
func (a *Agent) arrived(known map[string]struct{}) bool { return len(a.newcomers(known)) > 0 }

// newcomers returns who is being listened to now and was not before.
func (a *Agent) newcomers(known map[string]struct{}) []string {
	var joined []string
	for id := range a.heardSoFar() {
		if _, heard := known[id]; !heard {
			joined = append(joined, id)
		}
	}
	return joined
}

// allLeft reports whether everybody who joined for a transfer has left the call. It asks who left and
// not who is listened to, since a transcriber can stop while the person is still there. A voice first heard
// after they joined does not count, since it can be the caller's.
func (a *Agent) allLeft(joined []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !slices.ContainsFunc(joined, func(id string) bool {
		_, left := a.departed[id]
		return !left
	})
}

// toolScope deliberately extracts only recognized routing labels, never raw arguments.
func toolScope(call llm.ToolCall) (string, string) {
	var scope struct {
		Product string
		SDK     string
	}
	if json.Unmarshal([]byte(call.Arguments), &scope) != nil {
		return "", ""
	}
	switch scope.Product {
	case "chat", "video", "moderation", "feeds":
	default:
		return "", ""
	}
	switch scope.SDK {
	case "react", "ios-swiftui", "ios", "react-native", "android", "flutter", "javascript", "unity", "unreal", "go", "python":
	default:
		return scope.Product, ""
	}
	return scope.Product, scope.SDK
}
