package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// writeWait bounds one frame write, so a reader that stopped reading cannot hold the
// fan-out goroutine open for the rest of the call.
const writeWait = 10 * time.Second

// pingEvery keeps the socket alive through whatever is between the two ends. A control
// channel can be quiet for minutes while the conversation carries on.
const pingEvery = 30 * time.Second

// pongWait is how long a silent peer is given before it is treated as gone. It is longer
// than the ping interval so one lost ping is not a disconnection.
const pongWait = 90 * time.Second

// healthcheckEvery is how often a watcher that asked for healthchecks is sent one. A browser
// answers control pings without telling the page, so a page whose network went away without a
// close (a sleeping laptop, a change of network) cannot tell the socket is dead until TCP gives
// up, minutes later. A frame it reads on a schedule lets it notice within a few intervals.
const healthcheckEvery = 10 * time.Second

// newUpgrader accepts the origins originAllowed accepts, and any request that names none.
//
// A request without an Origin header did not come from a browser, so there is no session
// for another site to ride on and nothing for this check to protect. One that does carry
// an origin is held to the same rule as an ordinary cross-origin request: a socket with a
// looser one would be the way around the check the rest of the API makes.
//
// A handshake it refuses is answered as gorilla answers one by default, with its code noted
// for the access line.
func newUpgrader(mode auth.Mode) websocket.Upgrader {
	return websocket.Upgrader{
		Subprotocols: []string{auth.WSProtocol},
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			return origin == "" || originAllowed(mode, origin)
		},
		Error: func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
			noteAnswered(w, status)
			w.Header().Set("Sec-Websocket-Version", "13")
			http.Error(w, http.StatusText(status), status)
		},
	}
}

// originAllowed reports whether a page on origin may call this API from the browser.
//
// Any origin may where the caller proves who it is, which is every mode but NoAuth: the
// credential is an API key and a token in a header or the query string, which a page can
// only send if it already holds them, and no cookie is a credential here. So a customer's
// own website calls the router the way their servers do, with no list of sites to keep.
//
// NoAuth believes the tenant a request names, so any site open in the developer's browser
// could name one. It answers pages served from this machine only.
func originAllowed(mode auth.Mode, origin string) bool {
	if mode != auth.NoAuth {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return returnurl.LoopbackHost(parsed.Hostname())
}

// frame is one message in either direction. The type names the event and the rest of the
// object is that event's own fields, flattened rather than nested so a reader can switch
// on the type and decode once.
type frame map[string]any

// watchSession streams a conversation and takes the caller's answers to its tool calls.
//
// The socket is the only path where traffic runs both ways: everything else the caller can
// do is a request. It is here rather than in the generated server because an upgrade
// returns a connection and a strict handler has to return a response.
func (s *Server) watchSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := CustomerFrom(r.Context()); !ok {
		writeError(w, errMissingCustomer)
		return
	}
	if s.sessions == nil {
		writeError(w, errNoSessions)
		return
	}
	id := r.PathValue("id")
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		if err := session.CheckCursor(cursor); err != nil {
			writeError(w, errBadSocketCursor)
			return
		}
	}
	// Found as a message to it finds it: one running here is watched only by an end user still
	// in its config's team, and a text conversation that ended is carried on under the same id,
	// so watching it again is how a client resumes it. A session running on another node has
	// already been proxied directly there by onOwningNode.
	found, sent, err := s.sessionToAnswer(r.Context(), id)
	var failure APIError
	if errors.As(err, &failure) {
		writeError(w, failure)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	sent()
	if !canReadSession(r.Context(), found.Spec()) {
		writeError(w, sessionNotFound(id))
		return
	}

	// Watching starts before the upgrade so nothing said between the two is missed.
	seat := buildSeat(r, OwnerFrom(r.Context()))
	resuming := parseResuming(r)
	var events <-chan session.Event
	var detach func()
	if resuming.resumable {
		var err error
		if events, detach, err = found.WatchFrom(seat, resuming.cursor, resuming.requestID); err != nil {
			writeError(w, errBadSocketCursor)
			return
		}
	} else {
		events, detach = found.WatchAs(seat)
	}
	defer detach()

	connection, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade has already written its own response, so there is nothing to say here
		// that the caller would see.
		s.logger.Debug("could not upgrade the session socket", "error", err)
		return
	}
	defer connection.Close()
	connection.SetReadLimit(maxSocketMessage)

	// Reading and writing each own the connection in one direction, which is what gorilla
	// requires: two goroutines writing to one socket interleave frames.
	gone := make(chan error, 1)
	var closing atomic.Bool
	go func() {
		gone <- s.readCommands(r.Context(), connection, found, seat, events, CallerFrom(r.Context()), s.clientOf(r), &closing)
	}()
	ended := s.writeEvents(connection, events, watching(r), gone, resolveEnding(resuming, found.Halted))
	// A close command ends the session before the reader stops, so the writer sees the end first.
	// One that came once the session had ended set no closing, and the end stays the session's.
	if closing.Load() && ended.cause == sessionEnded {
		ended.cause = closedByClient
	}
	if ended.cause == sessionEnded {
		ended.endReason = found.EndedFor()
	}
	recordClose(r.Context(), ended)
}

// resuming is what a resumable watcher asked for: cursor is the last frame it was sent,
// requestID a command it is waiting on. A watcher asks with resumable=true, or by naming a
// cursor; one that does neither is sent the frames it always was.
type resuming struct {
	resumable bool
	cursor    string
	requestID string
}

func parseResuming(r *http.Request) resuming {
	asked := r.URL.Query()
	cursor := asked.Get("cursor")
	return resuming{
		resumable: asked.Get("resumable") == "true" || cursor != "",
		cursor:    cursor,
		requestID: asked.Get("request_id"),
	}
}

// ending is the close code and reason a socket is sent once its session's events stop.
type ending func() (int, string)

// resolveEnding says a session ended, except to a resumable watcher whose session this router
// stopped on its way down: that one is told the router is restarting, which is its cue to
// reconnect, where every other watcher is told what it always was.
func resolveEnding(asked resuming, halted func() bool) ending {
	return func() (int, string) {
		if asked.resumable && halted() {
			return websocket.CloseServiceRestart, "router restarting"
		}
		return websocket.CloseNormalClosure, "the session ended"
	}
}

// buildSeat is the watcher a request attaches as: its caller, and the tools it says it runs
// in tools, a comma-separated list that may be empty. Without tools it runs what its side
// of the session declared.
func buildSeat(r *http.Request, owner session.Owner) session.Seat {
	asked := r.URL.Query()
	seat := session.Seat{Owner: owner, ReplayPendingVoiceTools: asked.Get("replay_pending_tools") == "true"}
	if asked.Has("tools") {
		seat.Declares = true
		seat.Tools = namesIn(asked.Get("tools"))
	}
	return seat
}

func namesIn(list string) []string {
	var names []string
	for _, name := range strings.Split(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// wanted says which of the frequent frames this watcher asked for.
//
// Interim transcripts and decisions arrive several times a second, which is what a person
// watching a call wants and what an SDK holding a conversation would only have to throw
// away. Neither is worth sending to somebody who is not reading it. Healthchecks are only for
// a client that cannot see the control pings, which is a browser.
type wanted struct {
	interim     bool
	decisions   bool
	healthcheck bool
}

func watching(r *http.Request) wanted {
	asked := r.URL.Query()
	return wanted{
		interim:     asked.Get("interim") == "true",
		decisions:   asked.Get("decisions") != "false",
		healthcheck: asked.Get("healthcheck") == "true",
	}
}

// healthchecks ticks every s.healthcheckEvery for a watcher that asked for healthchecks, and never
// for one that did not: a receive from a nil channel blocks for good.
func (s *Server) healthchecks(asked wanted) (<-chan time.Time, func()) {
	if !asked.healthcheck {
		return nil, func() {}
	}
	ticker := time.NewTicker(s.healthcheckEvery)
	return ticker.C, ticker.Stop
}

// writeHealthcheck sends one healthcheck. It carries no cursor: it is this socket's, not the
// session's, so it is not kept for a socket that resumes and takes no place among the frames a
// session keeps for one. It names its interval so a client waits for the router's, not one it
// was built with.
func (s *Server) writeHealthcheck(connection *websocket.Conn) error {
	connection.SetWriteDeadline(time.Now().Add(writeWait))
	return connection.WriteJSON(frame{"type": "healthcheck", "interval_ms": s.healthcheckEvery.Milliseconds()})
}

func (w wanted) takes(event session.Event) bool {
	switch typed := event.(type) {
	case session.Sequenced:
		return w.takes(typed.Event)
	case agent.Hearing:
		return w.interim
	case agent.Decided:
		return w.decisions
	default:
		return true
	}
}

// writeEvents pushes the conversation to the caller until the session ends or the socket
// breaks, and says why the socket closed. gone carries why the reader stopped, which is
// answered here because this is the goroutine that writes.
func (s *Server) writeEvents(connection *websocket.Conn, events <-chan session.Event, asked wanted, gone <-chan error, ended ending) socketEnd {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	healthcheck, stopHealthcheck := s.healthchecks(asked)
	defer stopHealthcheck()

	for {
		select {
		case stopped := <-gone:
			switch {
			case stopped == nil:
				// The reader stops on a close command, whoever ended the session; watchSession
				// tells the two apart.
				closeSocket(connection, websocket.CloseNormalClosure, "the session ended")
				return socketEnd{cause: sessionEnded, code: websocket.CloseNormalClosure}
			case errors.Is(stopped, errUnreadableFrame):
				refuseUnreadable(connection)
				return socketEnd{cause: refusedByRouter, code: websocket.ClosePolicyViolation}
			}
			return readEnd(stopped)
		case event, open := <-events:
			if !open {
				code, reason := ended()
				closeBeforeReader(connection, code, reason, gone)
				return sessionEnd(code)
			}
			if !asked.takes(event) {
				continue
			}
			encoded, ok := toSessionFrame(event)
			if !ok {
				continue
			}
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(encoded); err != nil {
				s.logger.Debug("session socket write failed", "error", err)
				return writeEnd(err, gone)
			}

		case <-ping.C:
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteMessage(websocket.PingMessage, nil); err != nil {
				return writeEnd(err, gone)
			}

		case <-healthcheck:
			if err := s.writeHealthcheck(connection); err != nil {
				return writeEnd(err, gone)
			}
		}
	}
}

// watcherCommand is what the caller may send on a session socket.
type watcherCommand struct {
	Type string `json:"type"`
	// ToolCallID names the call a tool_result answers.
	ToolCallID string `json:"tool_call_id"`
	// ID is tool_call_id under the name the tool_call frame gives it, which a client
	// echoing that frame's fields sends. tool_call_id wins when both are sent. It is read raw
	// and used only when it is a string: a command that never named a call by id may carry an
	// id of any shape, and must not close the socket over a field it never read.
	ID        json.RawMessage `json:"id"`
	CommandID string          `json:"request_id"`
	// LegacyCommandID is request_id under its name before v0.6.35, which clients built
	// against an older SDK (the getstream.io Ask panel among them) still send.
	LegacyCommandID string `json:"command_id"`
	TurnID          string `json:"turn_id"`
	// Output is a string or a parts array, which is what a tool that returns an
	// image sends.
	Output json.RawMessage `json:"output"`
	// Error is what to tell the model instead, when the tool did not work.
	Error string `json:"error"`
	// Allowed and Summary carry tool_approval: a person's answer to a call that
	// waited for them, and what a declined call shows.
	Allowed *bool  `json:"allowed"`
	Summary string `json:"summary"`
	// Text carries say, respond and tool_update.
	Text string `json:"text"`
	// Verbatim says a tool_update's text is to be said as written.
	Verbatim bool `json:"verbatim"`
	// Custom is a tool_update's data for the call, replacing what it had.
	Custom map[string]any `json:"custom"`
	// Images attach to a respond command, and become image parts on that turn.
	Images []wireImage `json:"images"`
	// AuthorizationID and ConfirmationCode carry confirm_consent, from the query of the return_url.
	AuthorizationID  string `json:"authorization_id"`
	ConfirmationCode string `json:"confirmation_code"`
}

// ConfirmConsentCommand is the confirm_consent frame, as the spec describes it.
type ConfirmConsentCommand struct {
	Type             string `json:"type" enum:"confirm_consent"`
	AuthorizationID  string `json:"authorization_id" doc:"The authorization_id in the query of the return_url."`
	ConfirmationCode string `json:"confirmation_code" doc:"The confirmation_code in the query of the return_url."`
}

func (*ConfirmConsentCommand) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Confirms a consent whose browser went back to the return_url with the status " +
		"awaiting_confirmation. Only the user of the session can confirm it."
	return schema
}

// readCommands applies what the caller sends, which is tool results and the handful of
// things it can do to the conversation.
//
// A command of a type it does not know is reported and skipped rather than closing the
// socket: dropping the connection over one bad message would take the tool calls in flight
// with it. A frame that is not JSON it can read ends the socket.
//
// It returns nil once a command closed the session, errUnreadableFrame for a frame that is not
// a command, and the read's own error when the connection ended. closing is set before a close
// command that ends the session is applied (closesSession).
func (s *Server) readCommands(
	ctx context.Context, connection *websocket.Conn, found *session.Session, seat session.Seat,
	watching <-chan session.Event, sender routing.Caller, client routing.Client, closing *atomic.Bool,
) error {
	connection.SetReadDeadline(time.Now().Add(pongWait))
	connection.SetPongHandler(func(string) error {
		return connection.SetReadDeadline(time.Now().Add(pongWait))
	})

	for {
		_, payload, err := connection.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				s.logger.Debug("session socket read failed", "error", err)
			}
			return stack.Wrap(err)
		}
		connection.SetReadDeadline(time.Now().Add(pongWait))
		var command watcherCommand
		if json.Unmarshal(payload, &command) != nil {
			return errUnreadableFrame
		}

		if !s.applyCommand(ctx, found, seat, watching, sender, client, command, closing) {
			return nil
		}
	}
}

// closesSession is whether a close command from owner ends found: the manager still holds it.
// A session that already left the manager was ended by something else, which a close command
// sent as its end crossed it only follows.
func (s *Server) closesSession(found *session.Session, owner session.Owner) bool {
	_, held := s.sessions.Get(found.ID(), owner)
	return held
}

// errNoApprovalWaits answers a tool_approval no call waits for.
var errNoApprovalWaits = errors.New("no call waits for this tool_approval: check tool_call_id, request_id and turn_id")

// errApprovalNeedsTurn answers a tool_approval with a request_id and no turn_id for a call of a
// durable command, whose answer must repeat both.
var errApprovalNeedsTurn = errors.New("the tool_approval for a durable command has request_id and has no turn_id: " +
	"set turn_id to the turn_id of the tool_call")

// errDeviceSay answers a say sent by an end user's device.
var errDeviceSay = APIError{
	Type: ErrorTypePermission, Code: codeServerSideOnly,
	Message: "a client device cannot send say: send it from your backend",
}

// errToolResultNeedsCall answers a tool_result that names no call.
var errToolResultNeedsCall = invalidRequest("the tool_result has no tool_call_id: set it to the ID of the tool_call")

// errNoResultWaits answers a tool_result no call waits for.
var errNoResultWaits = errors.New("no call waits for this tool_result: check tool_call_id, request_id and turn_id")

// errBadSocketCursor refuses a cursor that is not of the form a session gives.
var errBadSocketCursor = invalidRequest("the cursor is not valid: use the cursor of an event of this session")

// maxEchoedID is the most of an id a frame repeats back, the length a request_id may have on
// the HTTP API.
const maxEchoedID = 128

// echoedID is id as a frame repeats it back. Every watcher is sent that frame and it is
// kept for replay, so a watcher sending ids of a megabyte must not be able to fill the buffer
// with them. No request_id or turn_id the router hands out is longer than this; a provider's
// tool call id may be, so a call is always looked up by the whole id.
func echoedID(id string) string {
	if len(id) <= maxEchoedID {
		return id
	}
	return strings.ToValidUTF8(id[:maxEchoedID], "")
}

// echoedCallID is a call id as a frame repeats it back: whole for a call the session waits on,
// as its tool_call named it, so the sender can match the frame to the call; else echoedID.
func echoedCallID(found *session.Session, id string) string {
	if found.WaitsForResult(id) {
		return id
	}
	return echoedID(id)
}

// errUnreadableFrame ends a socket on a frame that is not JSON of the shape it reads.
var errUnreadableFrame = invalidRequest("the frame is not a valid frame of this socket")

// refuseUnreadable tells the caller its frame could not be read, then closes with 1008,
// policy violation, since the frame is the caller's to fix (RFC 6455 section 7.4.1,
// https://www.rfc-editor.org/rfc/rfc6455#section-7.4.1). Only a socket's writer may call it,
// once its reader has stopped: it writes a frame and then reads.
func refuseUnreadable(connection *websocket.Conn) {
	connection.SetWriteDeadline(time.Now().Add(writeWait))
	if connection.WriteJSON(errorFrame(errUnreadableFrame, nil)) != nil {
		return
	}
	closeSocket(connection, websocket.ClosePolicyViolation, errUnreadableFrame.Message)
}

// applyCommand carries out one command of a watcher and reports whether the socket keeps reading. Only closing the
// session ends it.
// seat is the socket's caller and what it runs. watching is its events channel. sender is the caller whose day a sent
// turn counts on, and client the device it sends from, as the turn log records it. What a command starts outlives
// the socket that sent it.
// closing is set before the close is applied, so the socket knows the client's own close ended the session.
func (s *Server) applyCommand(
	ctx context.Context, found *session.Session, seat session.Seat, watching <-chan session.Event, sender routing.Caller,
	client routing.Client, command watcherCommand, closing *atomic.Bool,
) bool {
	ctx = context.WithoutCancel(ctx)
	owner := seat.Owner
	if command.CommandID == "" {
		command.CommandID = command.LegacyCommandID
	}
	if command.ToolCallID == "" {
		command.ToolCallID = stringID(command.ID)
	}
	check, known := frameChecks[command.Type]
	if !known {
		found.Report(invalidRequest(fmt.Sprintf("the command %q does not exist", echoedID(command.Type))), "command")
		return true
	}
	// The socket opened with watchSession's permissions, so a frame that needs only those is not
	// checked again: in shadow it would be counted once more for every frame.
	if check.operation != permission.WatchSession {
		set := permission.For(owner.Kind, sender)
		if refusal, refused := s.permissionRefusal(ctx, set, check.operation, owner.CustomerID); refused {
			found.ReportTo(watching, refusal, check.context)
			return true
		}
	}
	switch command.Type {
	case "tool_result":
		if command.ToolCallID == "" {
			found.Report(errToolResultNeedsCall, "tool")
			return true
		}
		// A watcher that was not asked to run the call does not answer it, so a browser
		// without the tool cannot fail a call the backend that holds it is running.
		if !found.Answers(seat, command.ToolCallID) {
			s.logger.Debug("a tool result from a watcher that does not run it",
				"session", found.ID(), "call", command.ToolCallID)
			return true
		}
		parts, err := parseToolOutput(command.Output)
		failure := command.Error
		if err != nil {
			found.Report(invalidContent(err), "tool")
			parts, failure = nil, err.Error()
		}
		// Without a word back, a result naming no call it can settle looks to its sender as
		// though it was taken, while the model waits out the call's timeout.
		if !resolveTool(found, command.ToolCallID, command.CommandID, command.TurnID, parts, failure) {
			found.IgnoreToolResult(echoedCallID(found, command.ToolCallID), echoedID(command.CommandID), echoedID(command.TurnID),
				errNoResultWaits)
		}

	case "tool_hold":
		// A watcher that does not answer it names a call the session waits on, so the id logged
		// here, as for a tool_result or tool_update, is its provider's and not one the sender sized.
		if !found.Answers(seat, command.ToolCallID) {
			s.logger.Debug("a hold from a watcher that does not run the call",
				"session", found.ID(), "call", command.ToolCallID)
			return true
		}
		// A call it does not find is cancelled to every watcher under the start of the id sent;
		// one it finds, under its whole id.
		found.HoldTool(command.ToolCallID, echoedID(command.ToolCallID))

	case "tool_update":
		if !found.Answers(seat, command.ToolCallID) {
			s.logger.Debug("an update from a watcher that does not run the call",
				"session", found.ID(), "call", command.ToolCallID)
			return true
		}
		// From a device, verbatim is ignored, as its say is refused: exact words are a backend's to send.
		found.ToolUpdate(command.ToolCallID, command.Text, command.Verbatim && owner.Kind.IsServer(), command.Custom)

	case "tool_approval":
		if command.Allowed == nil {
			found.Report(invalidRequest("the tool_approval has no allowed: set it to true or false"), "tool")
			return true
		}
		// A connector call the router holds for the person's approval is sent only once they
		// allow it, and only they or their backend may answer it.
		if found.AnswerConnectorApproval(command.ToolCallID, command.CommandID, *command.Allowed, command.Summary, owner) == nil {
			return true
		}
		// A connector call waiting for the person to sign in is declined the same way.
		if !*command.Allowed && found.DeclineLogin(command.ToolCallID) {
			return true
		}
		if found.DecideCommandTool(command.ToolCallID, command.CommandID, command.TurnID, *command.Allowed, command.Summary) {
			return true
		}
		// A client call outside a durable command records no answer: the approval comes before
		// its tool_result, which settles it. The JS SDK's decide sends one there.
		if command.CommandID == "" && found.WaitsForResult(command.ToolCallID) {
			return true
		}
		// The sender cannot tell otherwise that the person's answer reached nothing. A call the
		// session waits on is named by its whole id, which a provider's may make longer than an
		// id repeated back; the request_id and turn_id are only what the sender sent.
		if command.TurnID == "" && found.WaitsOnCommand(command.ToolCallID) {
			found.IgnoreApproval(command.ToolCallID, echoedID(command.CommandID), echoedID(command.TurnID),
				errApprovalNeedsTurn)
			return true
		}
		found.IgnoreApproval(echoedCallID(found, command.ToolCallID), echoedID(command.CommandID), echoedID(command.TurnID),
			errNoApprovalWaits)

	case "confirm_consent":
		connectionID, status, err := s.confirmConsent(ctx, found.ID(), owner, command.AuthorizationID, command.ConfirmationCode)
		if err != nil {
			found.ReportTo(watching, err, "consent")
			return true
		}
		found.ConfirmedConsent(command.AuthorizationID, connectionID, status)

	case "say":
		// say is server-side only: a device cannot have the agent say words the model did not choose.
		if !owner.Kind.IsServer() {
			found.Report(errDeviceSay, "command")
			return true
		}
		if err := found.Say(ctx, command.Text); err != nil {
			s.logger.Debug("could not say it", "session", found.ID(), "error", err)
		}

	case "respond":
		if leftToDispatch(found, owner.Kind) {
			if len(command.Images) > 0 {
				found.Report(invalidRequest("this agent accepts only text: remove the images from the request"), "dispatch")
				return true
			}
			if _, err := s.dispatchText(ctx, found, dispatch.Message{
				Text: command.Text, CommandID: command.CommandID, UserID: owner.UserID,
			}, ""); err != nil {
				found.Report(err, "dispatch")
			}
			return true
		}
		images, err := imagesFromWire(command.Images)
		if err != nil {
			found.Report(invalidContent(err), "llm")
			return true
		}
		if command.CommandID != "" && found.Durable() {
			if _, _, err := found.RespondCommand(routing.WithClient(routing.WithCaller(ctx, sender), client), command.CommandID, command.Text, "", images, options.LLM{}); err != nil {
				found.Report(refusedResponse(err), "llm")
			}
			return true
		}
		if _, err := found.Respond(routing.WithClient(routing.WithCaller(ctx, sender), client), command.Text, images, options.LLM{}, images...); err != nil && !errors.Is(err, session.ErrModerationBlocked) {
			found.Report(refusedResponse(err), "llm")
		}

	case "interrupt":
		// A stop naming a command stops that command wherever it got to. Without a
		// name it stops whatever is being said now, which is what a voice caller
		// talking over the agent means.
		if command.CommandID != "" {
			if _, err := found.InterruptCommand(command.CommandID); err != nil {
				found.Report(err, "command")
			}
			return true
		}
		found.Interrupt()

	case "close":
		// Through the manager rather than found.Close(), which ends the conversation
		// and leaves it in the manager's map: a session closed this way stayed listed
		// as live for the rest of the process's life. Every SDK closes over the socket
		// when it is holding one, so that was every conversation, and the resource
		// surface made it visible — a query returns live sessions ahead of the rows,
		// so conversations that were over came back as running ones.
		if s.closesSession(found, owner) {
			closing.Store(true)
		}
		if _, err := s.sessions.Close(found.ID(), owner); err != nil {
			s.logger.Debug("could not close the session", "session", found.ID(), "error", err)
		}
		return false
	}
	return true
}

// frameCheck is the permission check of one frame type a watcher sends.
type frameCheck struct {
	// operation is the operation whose permissions the frame needs: the one that does the same
	// over HTTP, or watchSession for a frame that needs no more than the socket.
	operation string
	// context is the context of the error frame that refuses the frame.
	context string
}

// frameChecks has a row for every frame type applyCommand takes. applyCommand answers a type with
// no row as unknown, so a new frame type cannot skip the check.
var frameChecks = map[string]frameCheck{
	// These frames answer a tool call, and a watcher answers only the calls its seat runs, so the socket's permissions are enough.
	"tool_result": {operation: permission.WatchSession},
	"tool_hold":   {operation: permission.WatchSession},
	"tool_update": {operation: permission.WatchSession},
	// say is refused for every device in its own case, so this table needs no more than the socket's permissions.
	"say":           {operation: permission.WatchSession},
	"tool_approval": {operation: permission.AnswerConversationToolApproval, context: "tool"},
	// A refused respond is reported as a failed reply, so a client stops waiting for one.
	"respond": {operation: permission.CreateResponse, context: "llm"},
	// interrupt stops the agent's reply, so it needs what starting one needs.
	"interrupt": {operation: permission.CreateResponse, context: "command"},
	"close":     {operation: permission.StopSession, context: "command"},
	// confirm_consent finishes a consent of the caller's own, which confirmConsent checks, so it needs no more than the socket.
	"confirm_consent": {operation: permission.WatchSession},
}

// stringID is raw as a string, or empty when it is not one.
func stringID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) != nil {
		return ""
	}
	return id
}

func resolveTool(found *session.Session, callID, commandID, turnID string, parts []llm.ContentPart, failure string) bool {
	if commandID != "" {
		return found.ResolveCommandTool(callID, commandID, turnID, parts, failure)
	}
	if turnID != "" {
		return found.ResolveTurnTool(callID, turnID, parts, failure)
	}
	return found.ResolveToolParts(callID, parts, failure)
}

// toSessionFrame renders one event for the wire, reporting false for anything with no
// representation.
//
// The mapping is written out rather than reflected because the wire format is a contract
// with the SDKs: a field renamed in Go should break this function, not a client.
func toSessionFrame(event session.Event) (frame, bool) {
	switch typed := event.(type) {
	case session.Sequenced:
		rendered, ok := toSessionFrame(typed.Event)
		if ok {
			rendered["cursor"] = typed.Cursor
		}
		return rendered, ok

	case session.Resumed:
		resumed := frame{"type": "resumed", "cursor": typed.Cursor, "complete": typed.Complete}
		if typed.Command != nil {
			resumed["command"] = toCommandReceipt(*typed.Command)
		}
		return resumed, true

	case session.ToolCall:
		if typed.Cancel {
			return frame{"type": "tool_cancel", "id": typed.ID, "request_id": typed.CommandID, "turn_id": typed.TurnID}, true
		}
		call := frame{
			"type":       "tool_call",
			"id":         typed.ID,
			"name":       typed.Name,
			"arguments":  typed.Arguments,
			"request_id": typed.CommandID,
			"turn_id":    typed.TurnID,
			"session_id": typed.SessionID,
			"run":        typed.Run,
		}
		if typed.Approved {
			call["approved"] = true
		}
		if typed.User != nil {
			call["user"] = toolUserFrame(typed.User.ID, typed.User.Name)
		}
		if typed.Conversation != nil {
			call["conversation"] = toolConversationFrame(typed.Conversation.CID, typed.Conversation.Custom)
		}
		return call, true

	case session.ToolHeld:
		return frame{"type": "tool_held", "id": typed.ID}, true

	case session.ToolApprovalIgnored:
		ignored := frame{"type": "tool_approval_ignored", "reason": typed.Reason}
		for key, id := range map[string]string{"tool_call_id": typed.ID, "request_id": typed.CommandID, "turn_id": typed.TurnID} {
			if id != "" {
				ignored[key] = id
			}
		}
		return ignored, true

	case session.ConsentConfirmed:
		return frame{"type": "consent_confirmed", "authorization_id": typed.AuthorizationID, "connection_id": typed.ConnectionID,
			"status": typed.Status}, true

	case session.ToolResultIgnored:
		ignored := frame{"type": "tool_result_ignored", "reason": typed.Reason}
		for key, id := range map[string]string{"tool_call_id": typed.ID, "request_id": typed.CommandID, "turn_id": typed.TurnID} {
			if id != "" {
				ignored[key] = id
			}
		}
		return ignored, true

	case session.ToolCallChanged:
		return toolStateFrame(typed), true

	case agent.ToolUpdated:
		// An update with only custom data is in the call's state, and says nothing.
		if typed.Text == "" {
			return nil, false
		}
		updated := frame{
			"type": "tool_updated", "id": typed.ID, "turn_id": typed.TurnID, "tool": typed.Tool,
			"text": typed.Text, "verbatim": typed.Verbatim,
		}
		if typed.Custom != nil {
			updated["custom"] = typed.Custom
		}
		return updated, true

	case agent.Joined:
		return frame{"type": "joined", "at": typed.At, "on_call": !typed.Text}, true

	case agent.ParticipantJoined:
		return frame{
			"type":        "participant_joined",
			"participant": toParticipantFrame(typed.Participant),
			"at":          typed.At,
		}, true

	case agent.ParticipantLeft:
		return frame{
			"type":        "participant_left",
			"participant": toParticipantFrame(typed.Participant),
			"at":          typed.At,
		}, true

	case agent.SpeechStarted:
		return withLine(frame{
			"type":        "speech_started",
			"participant": toParticipantFrame(typed.Participant),
			"at":          typed.At,
		}, typed.LineID), true

	case agent.SpeechStopped:
		return withLine(frame{
			"type":        "speech_stopped",
			"participant": toParticipantFrame(typed.Participant),
			"at":          typed.At,
		}, typed.LineID), true

	case agent.Hearing:
		return withTranscriptMeta(withLine(frame{
			"type":        "hearing",
			"participant": toParticipantFrame(typed.Participant),
			"text":        typed.Text,
			"language":    typed.Language,
		}, typed.LineID), typed.Revision, typed.ProviderFinality, typed.CaptureStatus), true

	case agent.Heard:
		return withTranscriptMeta(withLine(frame{
			"type":        "heard",
			"participant": toParticipantFrame(typed.Participant),
			"text":        typed.Text,
			"language":    typed.Language,
		}, typed.LineID), typed.Revision, typed.ProviderFinality, typed.CaptureStatus), true

	case agent.Said:
		// A frame of its own rather than a responded: a client waiting on the model's answer
		// is not handed the greeting as one.
		return withPurpose(frame{
			"type":    "said",
			"turn_id": typed.TurnID,
			"text":    typed.Text,
		}, typed.Purpose), true

	case agent.Decided:
		return withLine(frame{
			"type":        "decision",
			"at":          typed.At,
			"kind":        typed.Kind,
			"reason":      typed.Reason,
			"turn_id":     typed.TurnID,
			"participant": toParticipantFrame(typed.Participant),
			"said":        typed.Text,
			"latency_ms":  typed.LatencyMs,
		}, typed.LineID), true

	case agent.Responding:
		out := frame{
			"type":        "responding",
			"turn_id":     typed.TurnID,
			"participant": toParticipantFrame(typed.Participant),
			"prompt":      typed.Prompt,
		}
		if typed.InReplyTo != "" {
			out["in_reply_to"] = typed.InReplyTo
		}
		return out, true

	case agent.ResponseDelta:
		out := frame{"type": "response_delta", "turn_id": typed.TurnID, "text": typed.Text}
		if typed.Replace {
			out["replace"] = true
		}
		if typed.Revision > 0 {
			out["revision"] = typed.Revision
		}
		return out, true

	case agent.ReasoningDelta:
		// The only way a written session with no conversation, an incognito one, shows its
		// reply's thinking: a kept one also streams it into the reply's Chat message.
		return frame{"type": "reasoning_delta", "turn_id": typed.TurnID, "text": typed.Text}, true

	case agent.UIDelta:
		out := frame{
			"type":    "ui_delta",
			"turn_id": typed.TurnID,
			"format":  typed.Format,
			"delta":   typed.Delta,
		}
		if typed.Version != "" {
			out["version"] = typed.Version
		}
		if typed.Mode != "" && typed.Mode != "replace" {
			out["mode"] = typed.Mode
		}
		return out, true

	case agent.UICompleted:
		out := frame{
			"type":    "ui_completed",
			"turn_id": typed.TurnID,
			"format":  typed.Format,
			"content": typed.Content,
		}
		if typed.Version != "" {
			out["version"] = typed.Version
		}
		if typed.Mode != "" && typed.Mode != "replace" {
			out["mode"] = typed.Mode
		}
		return out, true

	case agent.Responded:
		out := frame{
			"pending_work":           typed.PendingWork,
			"type":                   "responded",
			"turn_id":                typed.TurnID,
			"text":                   typed.Text,
			"time_to_first_token_ms": typed.TimeToFirstTokenMs,
		}
		if typed.IncompleteReason != "" {
			out["incomplete_reason"] = typed.IncompleteReason
		}
		return withPurpose(out, typed.Purpose), true

	case agent.Blocked:
		return frame{
			"type":        "blocked",
			"turn_id":     typed.TurnID,
			"reason":      typed.Reason,
			"probability": typed.Probability,
			"held_ms":     typed.HeldMs,
			"kind":        typed.Kind,
		}, true

	case agent.Speaking:
		return withMessageSpan(frame{
			"type":         "speaking",
			"turn_id":      typed.TurnID,
			"synthesis_id": typed.SynthesisID,
			"text":         typed.Text,
			"at":           typed.At,
			"delay_ms":     typed.DelayMs,
		}, typed.Message), true

	case agent.Spoke:
		return withMessageSpan(frame{
			"type":                  "spoke",
			"turn_id":               typed.TurnID,
			"synthesis_id":          typed.SynthesisID,
			"characters":            typed.Characters,
			"audio_duration_ms":     typed.AudioDurationMs,
			"time_to_first_byte_ms": typed.TimeToFirstByteMs,
		}, typed.Message), true

	case agent.Turn:
		measured := frame{
			"type":                     "turn",
			"turn_id":                  typed.TurnID,
			"participant":              toParticipantFrame(typed.Participant),
			"started_at":               typed.StartedAt,
			"stt_latency_ms":           typed.STTLatencyMs,
			"cadence_ms":               typed.CadenceMs,
			"decision_ms":              typed.DecisionMs,
			"model_to_first_text_ms":   typed.ModelToFirstTextMs,
			"text_to_tts_ms":           typed.TextToTTSMs,
			"tts_to_audio_ms":          typed.TTSToAudioMs,
			"llm_ttft_ms":              typed.LLMTTFTMs,
			"tts_ttfb_ms":              typed.TTSTTFBMs,
			"roundtrip_ms":             typed.RoundtripMs,
			"speech_end_to_audio_ms":   typed.SpeechEndToAudioMs,
			"first_frame_queued_ms":    typed.FirstFrameQueuedMs,
			"first_audible_frame_ms":   typed.FirstAudibleFrameMs,
			"speech_end_to_audible_ms": typed.SpeechEndToAudibleMs,
			"audio_out_ms":             typed.AudioOutMs,
			"interrupted":              typed.Interrupted,
		}
		// Only an agent with chorus-asr floor control adds them, as a timeline entry does.
		if len(typed.FloorChecks) > 0 {
			measured["floor_checks"] = toFloorChecks(typed.FloorChecks)
		}
		// Only a turn a guardrail checked adds it, as a timeline entry does.
		if typed.Guardrail != nil {
			measured["guardrail"] = toGuardrailCheck(*typed.Guardrail)
		}
		return measured, true

	case agent.ModelCall:
		called := frame{
			"type": "model_call", "operation_id": typed.OperationID,
			"purpose": typed.Purpose, "turn_id": typed.TurnID,
			"provider": typed.Provider, "model": typed.Model,
			"ttft_ms": typed.TTFTMs, "duration_ms": typed.DurationMs,
			"success": typed.Success,
		}
		// Only a call that did not run to its end adds it, so a served call's frame is the
		// one it always was.
		if typed.ErrorCode != "" {
			called["error_code"] = typed.ErrorCode
			if typed.ErrorMessage != "" {
				called["error_message"] = typed.ErrorMessage
			}
		}
		return called, true

	case agent.Delegated:
		return frame{
			"type":    "delegated",
			"task_id": typed.TaskID,
			"skill":   typed.Skill,
			"prompt":  typed.Prompt,
			"turn_id": typed.TurnID,
		}, true

	case agent.TaskSettled:
		return frame{
			"type":       "task_settled",
			"evidence":   typed.Evidence,
			"task_id":    typed.TaskID,
			"skill":      typed.Skill,
			"text":       typed.Text,
			"question":   typed.Question,
			"elapsed_ms": typed.ElapsedMs,
			"error":      errorText(typed.Err),
			"files":      cloneAttachments(typed.Files),
		}, true

	case agent.TaskCancelled:
		return frame{
			"type":    "task_cancelled",
			"task_id": typed.TaskID,
			"skill":   typed.Skill,
			"reason":  typed.Reason,
		}, true

	case conversation.CommandReceipt:
		return frame{"type": "command_accepted", "command": typed}, true
	case session.CommandStopped:
		return frame{"type": "command_stopped", "command": typed.CommandReceipt}, true
	case session.ConnectorUnavailable:
		return frame{"type": "connector_unavailable", "name": typed.Name, "connector_id": typed.ConnectorID, "reason": typed.Reason}, true
	case session.ConnectorScopeRequired:
		return frame{
			"type":             "connector_scope_required",
			"name":             typed.Name,
			"connector_id":     typed.ConnectorID,
			"connection_id":    typed.ConnectionID,
			"scopes":           typed.Scopes,
			"authorization_id": typed.AuthorizationID,
			"launch_url":       typed.LaunchURL,
			"handoff_token":    typed.HandoffToken,
			"expires_at":       typed.ExpiresAt,
		}, true
	case conversation.Updated:
		return frame{"type": "conversation_updated", "conversation_id": typed.CID, "message": typed.Message}, true
	case conversation.ModerationBlocked:
		out := frame{
			"type":            "moderation_blocked",
			"conversation_id": typed.CID,
			"message_id":      typed.MessageID,
			"role":            typed.Role,
		}
		if typed.CommandID != "" {
			out["request_id"] = typed.CommandID
		}
		if typed.Action != "" {
			out["action"] = typed.Action
		}
		if len(typed.Labels) > 0 {
			out["labels"] = typed.Labels
		}
		return out, true
	case agent.ToolStarted:
		started := frame{"type": "tool_started", "tool_call_id": typed.ID, "tool": typed.Tool, "turn_id": typed.TurnID, "started_at": typed.StartedAt}
		// Only a connector binding whose policy sets pre_speech adds it, so every other
		// tool_started is the frame it always was.
		if typed.PreSpeech != "" {
			started["pre_speech"] = typed.PreSpeech
		}
		if typed.ParentID != "" {
			started["parent_tool_call_id"] = typed.ParentID
		}
		return started, true
	case agent.ToolRan:
		ran := frame{
			"type":         "tool_ran",
			"tool_call_id": typed.ID,
			"turn_id":      typed.TurnID,
			"tool":         typed.Tool,
			"arguments":    typed.Arguments,
			"result":       typed.Result,
			"files":        typed.Files,
			"error":        errorText(typed.Err),
		}
		if typed.ParentID != "" {
			ran["parent_tool_call_id"] = typed.ParentID
		}
		return ran, true

	case agent.Transferred:
		return frame{
			"type":    "transferred",
			"turn_id": typed.TurnID,
			"to":      typed.To,
			"summary": typed.Summary,
		}, true

	case agent.Pressed:
		return frame{"type": "pressed", "turn_id": typed.TurnID, "digits": typed.Digits}, true

	case agent.LookedUp:
		return frame{
			"type":      "looked_up",
			"turn_id":   typed.TurnID,
			"query":     typed.Query,
			"documents": typed.Documents,
		}, true

	case agent.Backchannel:
		return frame{
			"type":        "backchannel",
			"participant": toParticipantFrame(typed.Participant),
			"text":        typed.Text,
		}, true

	case agent.Interrupted:
		cut := frame{
			"type":        "interrupted",
			"turn_id":     typed.TurnID,
			"participant": toParticipantFrame(typed.Participant),
		}
		// Only when some of the turn had been heard, so a client falls back on its own
		// count rather than freezing at nothing.
		if typed.SynthesisID != "" {
			cut["synthesis_id"] = typed.SynthesisID
			cut["heard_ms"] = typed.HeardMs
		}
		return withMessageSpan(cut, typed.Message), true

	case agent.OverlapDecided:
		return frame{
			"type":        "overlap_decided",
			"turn_id":     typed.TurnID,
			"participant": toParticipantFrame(typed.Participant),
			"action":      typed.Action,
		}, true

	case agent.ConversationCompacted:
		return frame{
			"type":    "conversation_compacted",
			"before":  typed.Before,
			"after":   typed.After,
			"summary": typed.Summary,
		}, true

	case agent.Error:
		return errorFrame(socketFailure(typed.Err), frame{"context": typed.Context}), true

	case agent.Left:
		return frame{"type": "left", "at": typed.At}, true

	case agent.ModelsChanged:
		mode := "cascade"
		if typed.Native {
			mode = "native"
		}
		return frame{
			"type":     "models_changed",
			"at":       typed.At,
			"mode":     mode,
			"llm":      typed.LLM,
			"stt":      typed.STT,
			"tts":      typed.TTS,
			"sts":      typed.STS,
			"subagent": typed.Subagent,
			"voice":    typed.Voice,
		}, true

	default:
		return nil, false
	}
}

// withPurpose says why the agent said a line unasked, for a line that has a reason.
func withPurpose(rendered frame, purpose string) frame {
	if purpose != "" {
		rendered["purpose"] = purpose
	}
	return rendered
}

// withMessageSpan adds where an utterance is in its reply's Chat message to a frame about it,
// when the agent knows. A router before them sent neither, and a client falls back on
// counting the voice's characters.
func withMessageSpan(sent frame, message *agent.MessageSpan) frame {
	if message != nil {
		sent["message_start"] = message.Start
		sent["message_end"] = message.End
	}
	return sent
}

// withLine names the transcript line a frame is about, which is the id the stored transcript
// gives it, so a watcher can match the words it is shown live to the line stored later
// without comparing the words. Frames about no line, or from a source that keeps none,
// leave it out.
func withLine(rendered frame, line string) frame {
	if line != "" {
		rendered["line_id"] = line
	}
	return rendered
}

// toolStateFrame renders one change to a tool call's state, as ToolCallState describes it.
func withTranscriptMeta(rendered frame, revision int, finality sts.Finality, status sts.CaptureStatus) frame {
	if revision > 0 {
		rendered["revision"] = revision
	}
	if finality != "" {
		rendered["provider_finality"] = string(finality)
	}
	if status != "" {
		rendered["capture_status"] = string(status)
	}
	return rendered
}

func toolStateFrame(changed session.ToolCallChanged) frame {
	state := changed.State
	rendered := frame{
		"type":         "tool_call." + string(changed.Phase),
		"tool_call_id": state.ID,
		"tool":         state.Tool,
		"turn_id":      state.TurnID,
		"status":       string(state.Status),
		"started_at":   state.StartedAt,
		"duration_ms":  state.Duration.Milliseconds(),
	}
	for key, value := range map[string]string{"parent_tool_call_id": state.ParentID, "display_title": state.DisplayTitle, "progress": state.Progress, "error": state.Error} {
		if value != "" {
			rendered[key] = value
		}
	}
	for key, at := range map[string]time.Time{"approved_at": state.ApprovedAt, "rejected_at": state.RejectedAt} {
		if !at.IsZero() {
			rendered[key] = at
		}
	}
	if state.Custom != nil {
		rendered["custom"] = state.Custom
	}
	return rendered
}

// ToolCallState is one change to a tool call's state, sent to every watcher of the session.
type ToolCallState struct {
	Type         ToolCallFrameType `json:"type"`
	ToolCallID   string            `json:"tool_call_id" doc:"The ID of the call, as in tool_call, tool_started and tool_ran."`
	Tool         string            `json:"tool"`
	TurnID       string            `json:"turn_id"`
	ParentID     string            `json:"parent_tool_call_id,omitempty" doc:"The ID of the call to a subagent that made this call. It is present only for a call that an inline subagent made."`
	Status       ToolCallStatus    `json:"status"`
	DisplayTitle string            `json:"display_title,omitempty" doc:"A short text that tells what the call does, for example \"Checking the weather\". It is the display_title of the tool, or \"Searching the web\" for the search of the router."`
	Progress     string            `json:"progress,omitempty" doc:"The last progress text of the running call, for example \"Searching for flights\". It comes from a tool_update, from the pre_speech of the connector binding, or from the question that a person must answer before the call continues."`
	StartedAt    time.Time         `json:"started_at"`
	DurationMS   int64             `json:"duration_ms" doc:"The time from started_at to this change, in milliseconds. On tool_call.finished, it is the duration of the call."`
	ApprovedAt   *time.Time        `json:"approved_at,omitempty" doc:"The time when a person approved the call."`
	RejectedAt   *time.Time        `json:"rejected_at,omitempty" doc:"The time when a person declined the call, or when the wait for approval ended."`
	Error        string            `json:"error,omitempty" doc:"The reason that the call failed, or the text that a declined call shows, for example \"Not allowed in time\"."`
	Custom       map[string]any    `json:"custom,omitempty" doc:"The data from the last tool_update of the call, for example the content of a card under the message. Each update with custom replaces the data. The data stays after the call ends."`
}

func (*ToolCallState) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A frame with the state of a tool call. Every watcher gets tool_call.started one time, " +
		"tool_call.progress for each change while the call runs or waits, and tool_call.finished one time. " +
		"Each frame has the full state of the call, so a client needs only the last frame for each tool_call_id."
	return schema
}

// ToolCallFrameType is which of a call's changes a ToolCallState is.
type ToolCallFrameType string

func (ToolCallFrameType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ToolCallFrameType",
		"The kind of change. With tool_call.started, the frame is the first frame of the call. "+
			"With tool_call.progress, the call runs or waits. "+
			"With tool_call.finished, the frame is the last frame of the call.",
		"tool_call.started", "tool_call.progress", "tool_call.finished")
}

// ToolCallStatus is where a tool call stands.
type ToolCallStatus string

func (ToolCallStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ToolCallStatus",
		"The status of the call. With in_progress, the call runs. With waiting, a person must approve the call. "+
			"With success, the call ended and succeeded. With failed, the call ended and failed. "+
			"With cancelled, the call ended without a result. A call that a person declines, or does not "+
			"approve in time, is cancelled and has rejected_at.",
		string(session.ToolCallInProgress), string(session.ToolCallWaiting), string(session.ToolCallSuccess),
		string(session.ToolCallFailed), string(session.ToolCallCancelled))
}

func toParticipantFrame(participant stt.Participant) frame {
	return frame{
		"id":      participant.ID,
		"user_id": participant.UserID,
		"name":    participant.Name,
	}
}

// errorText renders a failure as the empty string when there was none, so a client can
// read one field rather than checking whether it is there. A refusal can echo a credential
// the caller sent, so the text goes through the redactor the requests table keeps failures by.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	return store.SafeLogText(socketFailure(err).Message)
}

// socketFailure returns the failure that a frame sends the caller for err, as an HTTP answer
// would. A run that the screen did not check (policy.ErrScreenUnchecked) has its own code. A
// start frame that the router refused (startRefused) has its own words. A tool call failure
// that the model or the caller can correct (harness.ErrCorrectable) has its own words too. If a
// command with different content uses the request_id (conversation.ErrCommandConflict), the
// failure is errRequestIDTaken, as on HTTP. A refusal that the caller can correct
// (refusedRequest, or a non-internal APIError in err) has its own code. A
// turn that the prompt injection screen refused gets the fixed words of the screen, without the
// harms that it found, as the turn stores them. A failed model or vendor is model_failed, with
// the kind of failure in fixed words when the provider named one (llm.FailureReason). A
// failed database or network is unavailable. Any other failure is only that something went
// wrong. session.FailureCode gives the same code for a stored failure. The redactor of the
// requests table redacts the message at its whole length, because a refusal can contain a credential that the
// caller sent. A refusal that contains what the caller sent thus stays whole. The agent log line, the socket access line or the request row of a router
// records the failure itself.
func socketFailure(err error) APIError {
	failure := internalError()
	_, started := errors.AsType[startRefused](err)
	answer, refused := apierr.Of(refusedRequest(err))
	carried, carries := errors.AsType[APIError](err)
	switch {
	case errors.Is(err, policy.ErrScreenUnchecked):
		failure = errRunUnchecked
	case started || errors.Is(err, harness.ErrCorrectable):
		failure = invalidRequest(err.Error())
	case errors.Is(err, conversation.ErrCommandConflict):
		failure = errRequestIDTaken
	case refused:
		failure = answer
	case errors.Is(err, quota.ErrExhausted):
		failure = rateLimited(err.Error())
	case carries && carried.Type != ErrorTypeInternal:
		failure = carried
	case errors.Is(err, policy.ErrScreenImages):
		failure = APIError{Type: ErrorTypeInvalidRequest, Code: codePromptInjection, Message: policy.ErrScreenImages.Error()}
	case errors.Is(err, policy.ErrPromptInjection):
		failure = APIError{Type: ErrorTypeInvalidRequest, Code: codePromptInjection, Message: policy.ErrPromptInjection.Error()}
	case session.VendorFailed(err), session.ProviderFailed(err):
		// The kind of failure in fixed words (llm.FailureReasonText), such as the app's own
		// account out of quota, so the caller can tell it from a fault of its own; never the
		// provider's words, and never the state of the deployment's own account.
		failure = APIError{Type: ErrorTypeUnavailable, Code: codeModelFailed, Message: somethingWentWrong}
		if session.ProviderFailed(err) {
			failure.Message = cmp.Or(llm.FailureReasonText(llm.FailureReason(err)), somethingWentWrong)
		}
	case session.DependencyFailed(err):
		failure = unavailable(somethingWentWrong)
	}
	failure.Message = store.RedactLogText(failure.Message)
	return failure
}

// errorFrame returns the error frame of failure. The frame has the message, the code, the type
// and the doc_url of failure. An HTTP answer to the same failure has the same code, type and
// doc_url; the message of a failed model can say more on the socket (socketFailure).
// fields adds the fields of the socket.
func errorFrame(failure APIError, fields frame) frame {
	failed := frame{"type": "error", "error": failure.Message, "code": failure.Code, "error_type": failure.Type, "doc_url": failure.DocURL()}
	maps.Copy(failed, fields)
	return failed
}

// cloneAttachments is what a settled task handed back, as a frame lists it: always a list, so a
// client reading it need not tell an absent one from an empty one.
func cloneAttachments(files []sandbox.Attachment) []sandbox.Attachment {
	if files == nil {
		return []sandbox.Attachment{}
	}
	return files
}
