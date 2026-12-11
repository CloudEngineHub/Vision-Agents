package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// defaultCapacity is how many calls a worker that did not say is assumed to take at once.
// Small, because a worker that has not told us what it can handle is one we should not pile
// calls onto.
const defaultCapacity = 4

// maxCapacity is the most work one worker may say it takes at once. The router queues that
// much for it up front, so an unbounded number is memory the router cannot have. A worker's
// capacity is the agents its own process runs at once. The whole router holds 512 voice
// agents on two full nodes (performance_benchmark/findings.md, "What 512 is"), so this leaves
// one worker process twice that, where the SDKs ask for 4.
const maxCapacity = 1024

// dispatchCalls hands arriving calls to a worker waiting for one.
//
// The direction is the point: the worker connects here and waits, because the agent runs in
// the customer's own process which this service cannot reach. It is a socket rather than
// long polling because a call that is ringing has seconds, not a poll interval.
//
// Server-side only, and this is the clearest case of why: a worker is offered other
// people's callers, so anything that can open this socket can answer for the whole app.
// routes/api.go mounts this socket in the ServerOnly group, which already refuses a device.
// The handler asks the same question again. This socket is the one where a wrong answer
// costs most. A second check costs one comparison.
func (s *Server) dispatchCalls(w http.ResponseWriter, r *http.Request) {
	customerID, ok := CustomerFrom(r.Context())
	if !ok {
		writeError(w, errMissingCustomer)
		return
	}
	if s.refuseClientSide(w, r) {
		return
	}
	if s.dispatch == nil {
		writeError(w, notConfigured("dispatch", "this deployment cannot dispatch work to workers"))
		return
	}

	registration, failure := parseDispatchRegistration(r)
	if failure != "" {
		writeError(w, invalidRequest(failure))
		return
	}
	// A socket a peer carried here is registered here, or two nodes disagreeing on where it
	// belongs would pass it back and forth.
	if s.shards.Enabled() && s.store != nil && s.reachesShards(r.Context()) && r.Header.Get(node.ForwardedHeader) == "" {
		address, err := s.workerNode(r.Context(), customerID)
		if err != nil {
			var refused APIError
			if !errors.As(err, &refused) {
				s.logger.Error("could not find the shard a dispatch worker registers in", "app_id", customerID, "error", err)
				refused = internalError()
			}
			writeError(w, refused)
			return
		}
		if address != "" {
			s.proxySocket(w, r, address)
			return
		}
	}

	// Registering before the upgrade would put a worker in the rotation that cannot be
	// written to yet, so a call arriving in between would be dropped rather than queued.
	connection, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Debug("could not upgrade the dispatch socket", "error", err)
		return
	}
	defer connection.Close()

	worker, release := s.dispatch.Register(customerID, registration)
	defer func() {
		hosted := s.dispatch.AgentsHostedBy(worker)
		release()
		if s.workers == nil {
			return
		}
		// r.Context() may already be cancelled when the socket closes; bound cleanup
		// on a detached context so Redis still withdraws or updates this node's offer.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		for _, agentID := range hosted {
			s.workers.Offer(cleanupCtx, customerID, agentID)
		}
	}()
	if s.directory != nil {
		defer s.directory.Wait(r.Context(), customerID)()
	}

	s.logger.Info("a dispatch worker is waiting for calls",
		"app_id", customerID, "worker", worker.ID, "capacity", registration.Capacity,
		"carried", registration.Active, "handles", registration.Handles)

	// A worker that goes away is noticed by the reader, and the writer is asleep on a
	// channel until a call arrives. Without being told, it would sit there until the next
	// ping failed and hold the worker's place in the rotation for that whole time, which
	// is calls handed to a socket nobody is on the other end of.
	gone := make(chan error, 1)
	pongs := make(chan float64)
	replies := make(chan frame)
	writerDone := make(chan struct{})
	stopTaking := sync.OnceFunc(func() { close(writerDone) })
	defer stopTaking()
	go func() {
		gone <- s.readWorker(r.Context(), connection, worker, pongs, replies, writerDone)
	}()
	ended := s.writeCalls(connection, worker, gone, pongs, replies, stopTaking)

	s.logger.Info("a dispatch worker stopped waiting", "worker", worker.ID)
	recordClose(r.Context(), ended)
}

// errWorkerShardDown is a dispatch worker of an app kept in one geography none of whose shards
// has a node up: registered anywhere else, the work it took would leave the geography.
var errWorkerShardDown = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "no region this app's routing policy keeps its work in could be reached"}

// workerNode returns the address of the node a customer's dispatch worker must register on, or
// empty when this node is the one. A worker of an app with a strict routing policy registers here
// when this shard is in the app's geography (workerShards). When it is not, the worker is refused
// with errWorkerShardDown, so its work never leaves the geography: the directory names no node of
// another shard (NodeInShard), since a router cannot reach one. Any other worker registers on the
// node it connected to, because the gateway sends an app's work to the app's region and the
// sessions there reach the worker over the work bus.
func (s *Server) workerNode(ctx context.Context, customerID string) (string, error) {
	policy, err := s.store.Apps.RoutingPolicy(ctx, customerID, "")
	if err != nil || !policy.Strict() {
		return "", err
	}
	here := s.directory.Shard()
	first, err := s.shards.Place(policy, here)
	if err != nil {
		return "", errWorkerShardDown
	}
	shards := []string{first}
	for _, other := range s.shards.Allowed(policy) {
		if other != first {
			shards = append(shards, other)
		}
	}
	for _, shard := range shards {
		if shard == here {
			return "", nil
		}
		address, err := s.directory.NodeInShard(ctx, shard)
		switch {
		case address != "":
			return address, nil
		case err != nil:
			return "", stack.Wrap(err)
		}
	}
	return "", errWorkerShardDown
}

// workerShards is the shards a customer's dispatch workers may be reached in, nil for any
// (node.Directory.KeepWithin).
func (s *Server) workerShards(ctx context.Context, customerID string) ([]string, error) {
	policy, err := s.store.Apps.RoutingPolicy(ctx, customerID, "")
	if err != nil {
		return nil, err
	}
	return s.shards.Allowed(policy), nil
}

// parseDispatchRegistration reads what a worker says about itself off its query string, returning why
// it cannot be registered if anything in there is not something a worker can be.
//
// Saying `active` at all, even as zero, is what says the worker reports each piece of work
// finished. A worker that says nothing is one built against an older router, which can only
// be held to its queue.
func parseDispatchRegistration(r *http.Request) (dispatch.Registration, string) {
	asked := r.URL.Query()
	registration := dispatch.Registration{Capacity: defaultCapacity}

	if capacity := asked.Get("capacity"); capacity != "" {
		parsed, err := strconv.Atoi(capacity)
		if err != nil || parsed < 1 {
			return registration, "capacity must be an integer, 1 or higher"
		}
		if parsed > maxCapacity {
			return registration, "capacity must be " + strconv.Itoa(maxCapacity) + " or lower"
		}
		registration.Capacity = parsed
	}
	if asked.Has("active") {
		parsed, err := strconv.Atoi(asked.Get("active"))
		if err != nil || parsed < 0 {
			return registration, "active must be an integer, 0 or higher"
		}
		registration.Active = parsed
		registration.Tracking = true
	}
	if asked.Has("handles") {
		// Present but naming nothing is a worker that takes no work at all, which a process
		// hosting tools and answering neither calls nor messages is. Absent is a worker that
		// takes everything, which is what one built against a router that never asked means.
		registration.Handles = []dispatch.Kind{}
		for kind := range strings.SplitSeq(asked.Get("handles"), ",") {
			switch dispatch.Kind(kind) {
			case "":
			case dispatch.Calls, dispatch.Messages:
				registration.Handles = append(registration.Handles, dispatch.Kind(kind))
			default:
				return registration, `the items of handles must be "` + string(dispatch.Calls) + `" or "` + string(dispatch.Messages) + `"`
			}
		}
	}
	return registration, ""
}

// writeCalls pushes calls and messages to the worker until it goes away, is released, or
// the socket breaks, and says why the socket closed. gone carries why the reader stopped, and
// stopTaking tells the reader the writer takes no more pongs or replies from it.
func (s *Server) writeCalls(connection *websocket.Conn, worker *dispatch.Worker, gone <-chan error, pongs <-chan float64, replies <-chan frame, stopTaking func()) socketEnd {
	// A reader left handing over a pong would never read the worker's answer to the close.
	end := func(code int, reason string) {
		stopTaking()
		closeBeforeReader(connection, code, reason, gone)
	}
	connection.SetWriteDeadline(time.Now().Add(writeWait))
	ready := frame{"type": "ready", "worker_id": worker.ID}
	if err := connection.WriteJSON(ready); err != nil {
		s.logger.Debug("dispatch socket write failed", "worker", worker.ID, "error", err)
		return writeEnd(err, gone)
	}

	ping := time.NewTicker(pingEvery)
	defer ping.Stop()

	for {
		select {
		case at := <-pongs:
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(frame{"type": "pong", "at": at}); err != nil {
				return writeEnd(err, gone)
			}

		case reply := <-replies:
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(reply); err != nil {
				return writeEnd(err, gone)
			}

		case call := <-worker.ToolCalls():
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(toolCallFrame(call)); err != nil {
				// The call never reached this worker (Delivered was not called), so
				// releasing the worker marks it undelivered and lets RunHosted reroute
				// immediately to another connected worker.
				s.logger.Error("could not hand a tool call to a worker",
					"worker", worker.ID, "tool", call.Name, "error", err)
				return writeEnd(err, gone)
			}
			if !call.Cancel {
				worker.Delivered(call.ID)
			}

		case call := <-worker.Calls():
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(callFrame(call)); err != nil {
				// The call is already out of the pool, so there is nobody else it can be
				// given to. Losing it is worth an error rather than a debug line.
				s.logger.Error("could not hand a call to a worker",
					"worker", worker.ID, "call", call.CallID, "error", err)
				return writeEnd(err, gone)
			}

		case message := <-worker.Messages():
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteJSON(messageFrame(message)); err != nil {
				s.logger.Error("could not hand a message to a worker",
					"worker", worker.ID, "channel", message.ChannelID, "error", err)
				return writeEnd(err, gone)
			}

		case <-ping.C:
			connection.SetWriteDeadline(time.Now().Add(writeWait))
			if err := connection.WriteMessage(websocket.PingMessage, nil); err != nil {
				return writeEnd(err, gone)
			}

		case <-s.draining:
			end(websocket.CloseGoingAway, "router restarting")
			return socketEnd{cause: routerShutdown, code: websocket.CloseGoingAway}

		case stopped := <-gone:
			if errors.Is(stopped, errUnreadableFrame) {
				refuseUnreadable(connection)
				return socketEnd{cause: refusedByRouter, code: websocket.ClosePolicyViolation}
			}
			return readEnd(stopped)
		}
	}
}

// readWorker applies what the worker sends back, which is how it is doing and whether it
// took the call.
//
// A message of a type it does not know is reported and skipped rather than closing the socket:
// dropping a worker over one bad message would take the calls it is already in with it. So is one
// over maxSocketMessage (largeFrame): the Rust, PHP and Ruby workers do not reconnect. A frame
// that is not JSON at all returns errUnreadableFrame, and a read that failed returns the read's
// own error.
func (s *Server) readWorker(ctx context.Context, connection *websocket.Conn, worker *dispatch.Worker, pongs chan<- float64, replies chan<- frame, writerDone <-chan struct{}) error {
	connection.SetReadDeadline(time.Now().Add(pongWait))
	connection.SetPongHandler(func(string) error {
		return connection.SetReadDeadline(time.Now().Add(pongWait))
	})
	// Each hold is answered from its own goroutine, which waits for the writer. A worker that sends holds faster
	// than it reads the answers would otherwise add one goroutine per frame, so the reader waits for a free slot.
	holding := make(chan struct{}, maxCapacity)

	for {
		var report struct {
			Type string `json:"type"`
			// ActiveAgents, CPUPercent, MemoryPercent and LatencyMs carry load.
			ActiveAgents  int     `json:"active_agents"`
			CPUPercent    float64 `json:"cpu_percent"`
			MemoryPercent float64 `json:"memory_percent"`
			LatencyMs     float64 `json:"latency_ms"`
			// CallID names the call accepted or rejected answers for.
			CallID string `json:"call_id"`
			// WorkID names the piece of work done reports finished.
			WorkID string `json:"work_id"`
			// Reason is why a call was rejected, in words for a log.
			Reason string `json:"reason"`
			// At echoes back a ping, so the worker can measure the round trip itself.
			At float64 `json:"at"`
			// AgentID, Tools and TimeoutMs are what a worker offers to run for every
			// session opened under one agent id, or with EveryAgent instead of an agent
			// id, for every agent of the app whose tool groups name them.
			AgentID    string       `json:"agent_id"`
			EveryAgent bool         `json:"every_agent"`
			Tools      []hostedTool `json:"tools"`
			TimeoutMs  int          `json:"timeout_ms"`
			// ToolCallID, Output and Error answer one hosted tool call, as a session's
			// tool_result does: Output is a string or a parts array. ID is ToolCallID under
			// the name workers sent it by before.
			ToolCallID string          `json:"tool_call_id"`
			ID         string          `json:"id"`
			Output     json.RawMessage `json:"output"`
			Error      string          `json:"error"`
			// Text and Verbatim say how a running hosted call is going, as a session's
			// tool_update does.
			Text     string         `json:"text"`
			Verbatim bool           `json:"verbatim"`
			Custom   map[string]any `json:"custom"`
		}
		payload, large, err := readWorkerFrame(connection)
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				s.logger.Debug("dispatch socket read failed", "worker", worker.ID, "error", err)
			}
			return stack.Wrap(err)
		}
		connection.SetReadDeadline(time.Now().Add(pongWait))
		if large != nil {
			s.largeFrame(worker, large.named())
			select {
			case replies <- errorFrame(errLargeFrame, nil):
			case <-writerDone:
				return nil
			}
			continue
		}
		if json.Unmarshal(payload, &report) != nil {
			return errUnreadableFrame
		}

		switch report.Type {
		case "load":
			worker.Report(dispatch.Load{
				ActiveAgents:  report.ActiveAgents,
				CPUPercent:    report.CPUPercent,
				MemoryPercent: report.MemoryPercent,
				LatencyMs:     report.LatencyMs,
			})

		case "ping":
			// The worker times its own round trip, because the network it is on is the one
			// that will carry the audio. All this does is send the timestamp back.
			// Keep all data writes in writeCalls, including their deadlines.
			select {
			case pongs <- report.At:
			case <-writerDone:
				return nil
			}

		case "host_tools":
			reply := s.hostTools(ctx, worker, report.AgentID, report.EveryAgent, report.Tools, report.TimeoutMs)
			select {
			case replies <- reply:
			case <-writerDone:
				return nil
			}

		case "tool_result":
			id := report.ToolCallID
			if id == "" {
				id = report.ID
			}
			result := dispatch.ToolResult{Failure: report.Error}
			if parts, err := parseToolOutput(report.Output); err != nil {
				result.Failure = "the tool's output could not be read: " + err.Error()
			} else {
				result.Output = parts
			}
			if !worker.Resolve(id, result) {
				s.logger.Debug("a hosted tool answered a call nobody is waiting on",
					"worker", worker.ID, "id", id)
			}

		case "tool_update":
			worker.Update(report.ToolCallID, report.Text, report.Verbatim, report.Custom)

		case "tool_hold":
			// The conversation may be on another node, so the answer is a round trip that
			// the worker's other frames are not held up behind.
			select {
			case holding <- struct{}{}:
			case <-writerDone:
				return nil
			}
			go func(id string) {
				defer func() { <-holding }()
				reply := frame{"type": "tool_held", "id": id}
				if sessionID, held := worker.Hold(id); !held {
					reply = frame{"type": "tool_cancel", "id": id, "session_id": sessionID}
				}
				select {
				case replies <- reply:
				case <-writerDone:
				}
			}(report.ToolCallID)

		case "done":
			// What the worker is holding is what it has been handed and not yet reported,
			// so this is where its room for the next piece of work comes back.
			if report.Error != "" {
				s.logger.Error("a worker could not do the work it was handed",
					"worker", worker.ID, "work", report.WorkID, "error", report.Error)
			}
			worker.Done(report.WorkID)

		case "accepted":
			s.logger.Debug("a worker took a call", "worker", worker.ID, "call", report.CallID)

		case "rejected":
			// Nothing is re-assigned here. A worker that says no has already had the call
			// taken out of the pool, and giving it to somebody else after the caller has
			// been waiting is worse than the log line saying so.
			s.logger.Error("a worker refused a call",
				"worker", worker.ID, "call", report.CallID, "reason", report.Reason)

		default:
			s.logger.Debug("ignoring an unknown dispatch message",
				"worker", worker.ID, "type", report.Type)
		}
	}
}

// errLargeFrame answers a frame a worker sends that is over maxSocketMessage.
var errLargeFrame = payloadTooLarge(fmt.Sprintf("a frame on this socket is at most %d MiB", maxSocketMessage>>20))

// readWorkerFrame reads one frame. Of one over maxSocketMessage it returns no payload but what the
// frame names, and drops the rest as it arrives. The read limit the other sockets set ends the
// socket on such a frame, and with it every call the worker is in.
func readWorkerFrame(connection *websocket.Conn) ([]byte, *frameNames, error) {
	_, reader, err := connection.NextReader()
	if err != nil {
		return nil, nil, err
	}
	return parseWorkerFrame(reader)
}

func parseWorkerFrame(reader io.Reader) ([]byte, *frameNames, error) {
	payload, err := io.ReadAll(io.LimitReader(reader, maxSocketMessage+1))
	if err != nil || len(payload) <= maxSocketMessage {
		return payload, nil, err
	}
	names := &frameNames{}
	_, _ = names.Write(payload) // it never fails
	_, err = io.Copy(names, reader)
	return nil, names, err
}

// largeFrame ends what a worker's frame that was too large to read answers or reports: the hosted
// call fails with the reason, and the piece of work gives its room back.
func (s *Server) largeFrame(worker *dispatch.Worker, named frameNamed) {
	id := named.ToolCallID
	if id == "" {
		id = named.ID
	}
	s.logger.Warn("a worker sent a frame over the limit", "worker", worker.ID,
		"type", trimmedTo(named.Type, maxLoggedValue), "id", trimmedTo(id, maxLoggedValue), "work", trimmedTo(named.WorkID, maxLoggedValue))
	switch named.Type {
	case "tool_result":
		worker.Resolve(id, dispatch.ToolResult{Failure: "the tool's answer is too large: " + errLargeFrame.Message})
	case "done":
		worker.Done(named.WorkID)
	}
}

// frameNamed is what a frame says it is about.
type frameNamed struct {
	Type       string `json:"type"`
	ToolCallID string `json:"tool_call_id"`
	ID         string `json:"id"`
	WorkID     string `json:"work_id"`
}

const (
	// maxFrameName is the most of a string frameNames keeps, longer than any name of a frame.
	maxFrameName = 1 << 10
	// maxFrameNames is the most frameNames keeps of a frame. A frame has some fifteen members.
	maxFrameNames = 64 << 10
)

// frameNames keeps what names a frame of any length as it is written to it, wherever in the frame
// the names are: its top-level members, with each nested value replaced by 0 and each string over
// maxFrameName by an empty one.
type frameNames struct {
	kept  []byte
	depth int
	// quoted is whether a string is being read, long whether it is over maxFrameName, escaped
	// whether its next byte is escaped, and start where it starts in kept.
	quoted, long, escaped bool
	start                 int
}

func (n *frameNames) Write(written []byte) (int, error) {
	for _, b := range written {
		if n.quoted {
			n.takeQuoted(b)
		} else {
			n.take(b)
		}
	}
	return len(written), nil
}

func (n *frameNames) takeQuoted(b byte) {
	closing := b == '"' && !n.escaped
	n.escaped = b == '\\' && !n.escaped
	n.quoted = !closing
	if n.depth > 1 {
		return
	}
	if !closing && len(n.kept)-n.start >= maxFrameName {
		n.kept, n.long = n.kept[:n.start], true
	}
	if closing || !n.long {
		n.keep(b)
	}
}

func (n *frameNames) take(b byte) {
	switch b {
	case ' ', '\t', '\r', '\n':
		return
	case '{', '[':
		n.depth++
		if n.depth == 2 {
			n.keep('0')
		}
	case '}', ']':
		n.depth--
		if n.depth == 1 {
			return
		}
	case '"':
		n.quoted, n.long, n.start = true, false, len(n.kept)+1
	}
	if n.depth <= 1 {
		n.keep(b)
	}
}

func (n *frameNames) keep(b byte) {
	if len(n.kept) < maxFrameNames {
		n.kept = append(n.kept, b)
	}
}

// named is what the frame written names, nothing for one that is no JSON object.
func (n *frameNames) named() frameNamed {
	var named frameNamed
	_ = json.Unmarshal(n.kept, &named) // a name that is no string is no name
	return named
}

// hostedTool is one tool as a worker declares it.
type hostedTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	// DisplayTitle, Interruptible and TimeoutMs mean what they do on a session's own tool.
	DisplayTitle  string `json:"display_title"`
	Interruptible bool   `json:"interruptible"`
	TimeoutMs     int    `json:"timeout_ms"`
	// Approval is the question a voice caller is asked before each call runs, as on a
	// session's own tool. Only its title is asked.
	Approval *hostedApproval `json:"approval"`
}

// hostedApproval is the question a hosted tool asks.
type hostedApproval struct {
	Title string `json:"title"`
}

// hostTools records what a worker offers to run for sessions under an agent id, and says
// whether it was taken.
//
// The offer is scoped to the worker's own customer, which is what makes it safe: a worker
// is trusted with its customer's conversations already, and naming an agent is not a way
// into anybody else's. The agent is named as its config is, since that is the name sessions
// are opened by, and a name no config has is refused.
func (s *Server) hostTools(ctx context.Context, worker *dispatch.Worker, agentID string, everyAgent bool, declared []hostedTool, timeoutMs int) frame {
	refuse := func(reason string) frame {
		s.logger.Warn("refused a worker's hosted tools", "worker", worker.ID, "agent", agentID, "reason", reason)
		return frame{"type": "hosting_refused", "agent_id": agentID, "every_agent": everyAgent, "reason": reason}
	}
	// An agent id left out by mistake would otherwise offer the tools to every agent.
	switch {
	case everyAgent && agentID != "":
		return refuse("you cannot set both agent_id and every_agent")
	case !everyAgent && agentID == "":
		return refuse("agent_id or every_agent must be set")
	}
	tools := make([]dispatch.Tool, 0, len(declared))
	names := make([]string, 0, len(declared))
	for _, tool := range declared {
		if tool.Name == "" || tool.Description == "" {
			return refuse("each hosted tool must have a name and a description")
		}
		if tool.TimeoutMs < 0 {
			return refuse(fmt.Sprintf("the timeout_ms of the tool %q must be 0 or higher", quote.Value(tool.Name)))
		}
		hosted := dispatch.Tool{
			Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters,
			DisplayTitle:  strings.TrimSpace(tool.DisplayTitle),
			Interruptible: tool.Interruptible, Timeout: time.Duration(tool.TimeoutMs) * time.Millisecond,
		}
		if tool.Approval != nil {
			if hosted.Approval = strings.TrimSpace(tool.Approval.Title); hosted.Approval == "" {
				return refuse(fmt.Sprintf("the approval of the tool %q must have a title", quote.Value(tool.Name)))
			}
		}
		tools = append(tools, hosted)
		names = append(names, tool.Name)
	}
	if reason := s.unknownHostedAgent(ctx, worker.CustomerID, agentID); reason != "" {
		return refuse(reason)
	}
	if err := s.dispatch.Host(worker, agentID, tools, time.Duration(timeoutMs)*time.Millisecond); err != nil {
		return refuse(err.Error())
	}
	if s.workers != nil {
		s.workers.Offer(ctx, worker.CustomerID, agentID)
	}
	s.logger.Info("a worker hosts tools", "worker", worker.ID, "agent", agentID, "every_agent", everyAgent, "tools", names)
	return frame{"type": "hosting", "agent_id": agentID, "every_agent": everyAgent, "tools": names}
}

// unknownHostedAgent says why tools offered under a name the customer has no agent config
// for are refused, or nothing when there is one. Sessions are only opened by an existing
// config's name, so a misspelled name would host tools nothing ever calls while the worker
// looks healthy. A router without configs, or one that cannot read them now, takes the offer.
func (s *Server) unknownHostedAgent(ctx context.Context, customerID, agentID string) string {
	if s.store == nil || agentID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, hostedAgentLookup)
	defer cancel()
	_, err := s.store.AgentConfigs.GetByName(ctx, customerID, agentID)
	if err == nil {
		return ""
	}
	if !errors.Is(err, store.ErrNoAgentConfig) {
		s.logger.Warn("could not check the agent a worker hosts tools for", "agent", agentID, "error", err)
		return ""
	}
	return fmt.Sprintf("the agent config %q does not exist: sync the agent config before you start the worker", quote.Value(agentID))
}

// hostedAgentLookup bounds reading the config a worker's tools are offered for.
const hostedAgentLookup = 5 * time.Second

// toolCallFrame renders one hosted call, or the cancelling of one, for the wire.
func toolCallFrame(call dispatch.ToolCall) frame {
	if call.Cancel {
		return frame{"type": "tool_cancel", "id": call.ID, "session_id": call.SessionID}
	}
	rendered := frame{
		"type":       "tool_call",
		"id":         call.ID,
		"session_id": call.SessionID,
		"turn_id":    call.TurnID,
		"name":       call.Name,
		"arguments":  call.Arguments,
	}
	if call.User != nil {
		rendered["user"] = toolUserFrame(call.User.ID, call.User.Name)
	}
	if call.Conversation != nil {
		rendered["conversation"] = toolConversationFrame(call.Conversation.CID, call.Conversation.Custom)
	}
	if call.Approved {
		rendered["approved"] = true
	}
	return rendered
}

// toolUserFrame is who a tool call was made for, as both sockets carry it.
func toolUserFrame(id, name string) frame {
	user := frame{"id": id}
	if name != "" {
		user["name"] = name
	}
	return user
}

// toolConversationFrame is the conversation a tool call was made in, as both sockets carry
// it. custom is always an object, so a client reads an empty one rather than a missing one.
func toolConversationFrame(cid string, custom map[string]any) frame {
	if custom == nil {
		custom = map[string]any{}
	}
	conversation := frame{"custom": custom}
	if cid != "" {
		conversation["cid"] = cid
	}
	return conversation
}

// callFrame renders one arriving call for the wire.
//
// Written out rather than reflected for the same reason the session frames are: this is a
// contract with the SDKs, and a field renamed in Go should break this function rather than a
// client.
func callFrame(call dispatch.Call) frame {
	custom := call.Custom
	if custom == nil {
		// A client reading an absent field and a client reading an empty object should not
		// have to differ.
		custom = map[string]string{}
	}
	return frame{
		"type":          "call",
		"work_id":       call.WorkID,
		"call_id":       call.CallID,
		"call_type":     call.CallType,
		"session_id":    call.SessionID,
		"called_number": call.CalledNumber,
		"caller_number": call.CallerNumber,
		"custom":        custom,
		"at":            call.At,
	}
}

// messageFrame renders one arriving message for the wire, spelled out for the same reason
// callFrame is.
func messageFrame(message dispatch.Message) frame {
	custom := message.Custom
	if custom == nil {
		custom = map[string]string{}
	}
	sent := frame{
		"type":         "message",
		"work_id":      message.WorkID,
		"channel_type": message.ChannelType,
		"channel_id":   message.ChannelID,
		"agent_id":     message.AgentID,
		"config_id":    message.ConfigID,
		"session_id":   message.SessionID,
		"request_id":   message.CommandID,
		"custom":       custom,
		"text":         message.Text,
		"message_id":   message.MessageID,
		"user_id":      message.UserID,
		"user_name":    message.UserName,
		"at":           message.At,
	}
	// Left out when there are none, so a worker written before photos were carried reads
	// the same frame it always has.
	if len(message.Images) > 0 {
		images := make([]frame, 0, len(message.Images))
		for _, image := range message.Images {
			described := frame{"url": image.URL}
			if image.MIME != "" {
				described["mime_type"] = image.MIME
			}
			images = append(images, described)
		}
		sent["images"] = images
	}
	return sent
}
