package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// forwardTimeout bounds one request carried to the node that can answer it. Generous,
// because what is carried is an ordinary API call and the node answering it applies
// whatever timeout that call already had; short enough that a node which has stopped
// answering does not hold a caller indefinitely.
const forwardTimeout = 30 * time.Second

// shardHeader names the shard (the region) that answered a list read from one shard alone,
// such as the agent logs.
const shardHeader = "X-Shard"

// unreachableNode is what a caller is told when the session exists but the node running
// it does not answer, which is a different thing from a session that is not there.
const unreachableNode = "the server that must answer this request is not available"

// onOwningNode carries a request about a session to the node running it, and an answer to a
// call held for a person's approval in a conversation (answerToolApproval) to the node running
// the session that holds it.
//
// A session lives in one process's memory and a load balancer has no reason to prefer
// that process, so without this a request lands on a node that cannot answer it and is
// told the session does not exist.
//
// This runs inside wrapAppHTTP, after it has authenticated the caller. So this node finds a
// session by the caller's customer and its id. Two customers may each have a session of one id.
// The node that answers authenticates the caller again, as it does for every request it serves.
// That node alone logs the request and counts it against a quota. One case differs. When this
// node cannot read the body, this node refuses the request and logs it.
func (s *Server) onOwningNode(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.refusedAtForeignEdge(w, r) || s.inPolicyShard(w, r) {
			return
		}
		address, elsewhere, failure := s.owningNode(r)
		if failure != nil {
			var refused APIError
			if !errors.As(failure, &refused) {
				s.logger.Error("could not find out which shard a session lives in", "error", failure)
				refused = internalError()
			}
			writeError(w, refused)
			return
		}
		if !elsewhere {
			next.ServeHTTP(w, r)
			return
		}
		// A stream, like a socket, cannot be carried over a call that answers once.
		if r.Header.Get("Upgrade") != "" || r.URL.Path == "/v1/agents/logs/stream" {
			s.proxySocket(w, r, address)
			return
		}

		body, err := s.forwardedBody(w, r)
		if err != nil {
			s.withRequestLog(s.mux, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeHandError(w, r, err)
			})).ServeHTTP(w, r)
			return
		}
		carried := r.Context()
		if carried.Err() != nil {
			// net/http ends it when a read of the body fails, and one left out is still answered.
			carried = context.WithoutCancel(carried)
		}
		ctx, cancel := context.WithTimeout(carried, s.forwardTimeout)
		defer cancel()
		if err := s.forwarder.Forward(ctx, address, w, r, body); err != nil {
			s.logger.Error("could not reach the node running a session",
				"node", address, "path", loggedPath(s.mux, r), "error", err)
			writeError(w, unavailable(unreachableNode))
		}
	})
}

// What an operation that names neither reads a body with (ensureMaxBodyBytes and
// ensureBodyReadTimeout in huma.go, v2.39.1).
const (
	defaultMaxBody     = 1 << 20
	defaultBodyTimeout = 5 * time.Second
)

// forwardedBody reads the body of a request another node answers, as that node's operation reads
// one (readBody in huma.go, v2.39.1): up to its limit, for as long as it waits, refused as it
// refuses. An operation this node does not have, which a newer node may, is read with the
// defaults. So is one that takes no body here, which a newer node's may, but its body is refused
// for nothing: what does not arrive within them is left out.
func (s *Server) forwardedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	operation, known := s.operations[r.Method+" "+findRoute(s.mux, r, r.Method)]
	ignored := known && operation.maxBody == 0
	if operation.maxBody == 0 {
		operation.maxBody, operation.bodyTimeout = defaultMaxBody, defaultBodyTimeout
	}
	// A writer that cannot take a deadline still reads the body, only without one.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(operation.bodyTimeout))
	// Huma refuses a body of the limit itself.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, operation.maxBody-1))
	if err != nil && ignored {
		return nil, nil
	}
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return nil, payloadTooLarge(fmt.Sprintf("request body is too large limit=%d bytes", operation.maxBody))
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, invalidRequest("request body read timeout")
	}
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: read a request for another node: %w", err))
	}
	_ = controller.SetReadDeadline(time.Time{})
	return body, nil
}

// owningNode returns the node to send a request to when this node cannot answer it, and false when
// this node is the one to answer. It fails when the session lives in another shard, or a node of
// another shard runs it: the router cannot reach a node there, so the directory never names one
// (node.ErrInAnotherShard).
func (s *Server) owningNode(r *http.Request) (string, bool, error) {
	if s.directory == nil || s.forwarder == nil {
		return "", false, nil
	}
	// A request a peer handed over is answered here. Two nodes each believing the other
	// holds the session would otherwise pass it back and forth.
	if r.Header.Get(node.ForwardedHeader) != "" {
		return "", false, nil
	}
	address, ok, failure := s.nodeFor(r)
	if !ok || failure != nil {
		return "", false, failure
	}
	// Nothing says it is running and it lives in this shard: the session ended, or never
	// existed, and what reads the row is as able to answer here as anywhere in the shard.
	if address == "" || address == s.directory.Address() {
		return "", false, nil
	}
	return address, true, nil
}

// nodeFor is the node the directory says runs the session a request is about, or a node of
// the shard it lives in when nothing runs it, false when the request is about none, names no
// customer, or this node runs it. A request that names no customer is answered here, where it
// is refused.
func (s *Server) nodeFor(r *http.Request) (string, bool, error) {
	customer, ok := CustomerFrom(r.Context())
	if !ok {
		return "", false, nil
	}
	if cid, ok := approvalInPath(r.URL.Path); ok {
		if s.sessions != nil {
			// Another customer's session in a conversation of the same cid is no reason to answer here.
			if _, running := s.sessions.ByConversationWhere(cid, func(owner string, _ int64) bool { return owner == customer }); running {
				return "", false, nil
			}
		}
		address, err := inDirectoryTime(r.Context(), func(ctx context.Context) (string, error) {
			return s.directory.NodeByConversation(ctx, customer, cid)
		})
		if errors.Is(err, node.ErrInAnotherShard) {
			return "", false, errConversationShardDown
		}
		if err != nil {
			s.logger.Warn(logApprovalNodeUnknown,
				"app_id", customer, "conversation", cid, "error", err)
			return "", false, directoryRefusal(err)
		}
		return address, true, nil
	}
	if call, ok := callInPath(r.URL.Path); ok {
		return s.callNode(r.Context(), customer, call)
	}
	if shardRowsInPath(r.URL.Path) {
		return s.regionNode(r, customer)
	}
	id, ok := sessionInPath(r.URL.Path)
	if !ok {
		return "", false, nil
	}
	if s.sessions != nil && s.sessions.Running(customer, id) {
		return "", false, nil
	}

	address, err := inDirectoryTime(r.Context(), func(ctx context.Context) (string, error) {
		return s.directory.Node(ctx, customer, id)
	})
	if errors.Is(err, node.ErrInAnotherShard) {
		return "", false, errSessionInAnotherShard
	}
	if err != nil {
		s.logger.Warn(logSessionNodeUnknown,
			"app_id", customer, "session", id, "error", err)
		return "", false, directoryRefusal(err)
	}
	if address == "" {
		return s.homeNode(r.Context(), customer, id)
	}
	return address, true, nil
}

// The log line of each refusal because the directory could not say which node answers. The id that finds
// the request goes beside it.
const (
	logApprovalNodeUnknown = "could not find out which node is answering in a conversation"
	logSessionNodeUnknown  = "could not find out which node is running a session"
	logShardNodeUnknown    = "could not find out which node answers in a shard"
)

// errDirectorySlow refuses a request when the directory does not say in time which node answers it.
// Answering it here instead would tell the caller that a session another node runs does not exist.
var errDirectorySlow = unavailable("the router did not find the server for this request in time: try again later")

// errDirectoryUnread refuses a request when the directory could not be read at all, so the request is not answered
// here as one about a session that does not exist.
var errDirectoryUnread = unavailable("the router cannot find the server for this request now: try again later")

// directoryRefusal is what a request is refused with when the directory read that would find its node failed.
func directoryRefusal(err error) error {
	if errors.Is(err, errDirectorySlow) {
		return errDirectorySlow
	}
	return errDirectoryUnread
}

// inDirectoryTime returns what read answers within directoryTimeout, or errDirectorySlow after that,
// so a Redis that takes a command and never answers does not hold the caller.
func inDirectoryTime[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	bounded, cancel := context.WithTimeout(ctx, directoryTimeout)
	defer cancel()
	answer, err := node.InTime(bounded, func() (T, error) { return read(bounded) })
	// Redis can give up on a connect a moment before bounded ends, and then the error is
	// os.ErrDeadlineExceeded, not context.DeadlineExceeded. Both mean the directory was too slow, so we
	// test err and not bounded.Err().
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return answer, errDirectorySlow
	}
	return answer, err
}

// nodeInShard returns a node of shard, as node.Directory.NodeInShard does, waiting at most directoryTimeout.
// A read that fails or is too slow is refused as directoryRefusal says.
func (s *Server) nodeInShard(ctx context.Context, shard string) (string, error) {
	address, err := inDirectoryTime(ctx, func(ctx context.Context) (string, error) { return s.directory.NodeInShard(ctx, shard) })
	if err != nil {
		s.logger.Warn(logShardNodeUnknown, "shard", shard, "error", err)
		return "", directoryRefusal(err)
	}
	return address, nil
}

// errHomeShardDown is a session whose shard has no node answering. Its rows are there alone,
// so no other shard can read it, carry it on or answer in it.
var errHomeShardDown = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "the region of the session is not available now"}

// errConversationShardDown refuses an approval in a conversation that a node of another shard runs.
// A router cannot reach a node there.
var errConversationShardDown = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "the conversation runs in a different region"}

// errSessionInAnotherShard refuses a request about a session that a node of another shard runs.
// A router cannot reach a node there.
var errSessionInAnotherShard = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "the session runs in a different region"}

// errCallShardDown is a call whose shard has no node answering: its rows are there alone.
var errCallShardDown = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "the region of the call is not available now"}

// homeNode is a node of the shard a session nothing runs lives in, when that is another shard:
// it is read and carried on there, where its rows are.
func (s *Server) homeNode(ctx context.Context, customer, id string) (string, bool, error) {
	if s.store == nil {
		return "", false, nil
	}
	home, err := s.store.SessionHomes.Elsewhere(ctx, customer, id)
	if err != nil || home == "" {
		return "", false, err
	}
	address, err := s.nodeInShard(ctx, home)
	if err != nil {
		return "", false, err
	}
	if address == "" {
		return "", false, errHomeShardDown
	}
	return address, true, nil
}

// answeringShard is the shard a read of rows one shard keeps is answered from, for shardHeader,
// empty on a deployment of one.
func (s *Server) answeringShard() string {
	if s.store == nil || !s.store.Indexed() {
		return ""
	}
	return s.store.ShardName()
}

// unknownRegion is the error for a read of the rows of one shard when the request sets a region
// that no shard has.
func unknownRegion(region string) APIError {
	return invalidRequest(fmt.Sprintf("the region %q does not exist in this deployment", quote.Value(region)))
}

// errRegionDown is a read of one shard's rows asking for a region no node of which answers.
var errRegionDown = APIError{Type: ErrorTypeUnavailable, Code: codeShardUnavailable,
	Message: "the region is not available now"}

// regionNode is a node of the shard a read of one shard's rows is for, when that is another
// shard: the home of the session the logs are filtered to, or else the region asked for.
func (s *Server) regionNode(r *http.Request, customer string) (string, bool, error) {
	query := r.URL.Query()
	if id := query.Get("session_id"); id != "" && strings.HasPrefix(r.URL.Path, "/v1/agents/logs") {
		return s.homeNode(r.Context(), customer, id)
	}
	region := query.Get("region")
	if region == "" || region == s.directory.Shard() {
		return "", false, nil
	}
	if !slices.Contains(s.shardNames, region) {
		return "", false, unknownRegion(region)
	}
	address, err := s.nodeInShard(r.Context(), region)
	if err != nil {
		return "", false, err
	}
	if address == "" {
		return "", false, errRegionDown
	}
	return address, true, nil
}

// callNode is a node of the shard a call lives in, when that is another shard: its row, and the
// requests and turns it made, are there alone.
func (s *Server) callNode(ctx context.Context, customer, id string) (string, bool, error) {
	if s.store == nil {
		return "", false, nil
	}
	home, err := s.store.Calls.Elsewhere(ctx, customer, id)
	if err != nil || home == "" {
		return "", false, err
	}
	address, err := s.nodeInShard(ctx, home)
	if err != nil {
		return "", false, err
	}
	if address == "" {
		return "", false, errCallShardDown
	}
	return address, true, nil
}

// socketProxyTransport dials a peer directly without an HTTP proxy so internal pod-to-pod
// WebSocket upgrades and streams never route through HTTP_PROXY. ResponseHeaderTimeout bounds
// the handshake wait without timing out upgraded connections or long-lived streams.
var socketProxyTransport = &http.Transport{
	Proxy: nil,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ResponseHeaderTimeout: forwardTimeout,
	IdleConnTimeout:       90 * time.Second,
}

// proxySocket carries a socket to the node running its session, upgrade and all, for as long
// as it stays open. The node at the other end answers it as one that landed there.
func (s *Server) proxySocket(w http.ResponseWriter, r *http.Request, address string) {
	if err := carrySocket(w, r, address); err != nil {
		s.logger.Error("could not reach the node running a session",
			"node", address, "path", loggedPath(s.mux, r), "error", err)
		writeError(w, unavailable(unreachableNode))
	}
}

// carrySocket is proxySocket answering nothing on w when the node at address could not be
// reached, which it returns.
func carrySocket(w http.ResponseWriter, r *http.Request, address string) error {
	var failed error
	proxy := &httputil.ReverseProxy{
		Transport: socketProxyTransport,
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(&url.URL{Scheme: "http", Host: address})
			out.Out.Host = r.Host
			out.Out.Header.Set(node.ForwardedHeader, "1")
			if out.Out.Header.Get(RequestIDHeader) == "" {
				if id := RequestIDFrom(r.Context()); id != "" {
					out.Out.Header.Set(RequestIDHeader, id)
				}
			}
		},
		// The owning node already ran its own CORS, request-id and timing middlewares; drop
		// overlapping headers that outer middleware on this node already wrote to w so
		// ReverseProxy does not duplicate them, while ErrorHandler still keeps them if the
		// peer is unreachable.
		ModifyResponse: func(resp *http.Response) error {
			leaveUntimed(r.Context())
			for k := range resp.Header {
				w.Header().Del(k)
			}
			return nil
		},
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) { failed = err },
	}
	proxy.ServeHTTP(w, r)
	return failed
}

// sessionInPath returns the session a path is about, if it is about one. The collection path
// /v1/agents/sessions/query is about none: looking it up as an id would cost every list a trip
// to the shared Redis and database that finds nobody.
func sessionInPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/agents/sessions/")
	if !ok {
		return "", false
	}
	id, _, _ := strings.Cut(rest, "/")

	return id, id != "" && id != "query"
}

// callInPath returns the call a path is about, if it is about one (/v1/agents/calls/{id}...),
// and not for the collection under /v1/agents/calls/reviews.
func callInPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/agents/calls/")
	if !ok {
		return "", false
	}
	id, _, _ := strings.Cut(rest, "/")

	return id, id != "" && id != "reviews"
}

// shardRowsInPath reports whether a path reads rows each shard keeps of its own and ships
// nowhere: the agent logs and a connection's invocations.
func shardRowsInPath(path string) bool {
	if path == "/v1/agents/logs" || strings.HasPrefix(path, "/v1/agents/logs/") {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/v1/agents/connections/")
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(rest, "/invocations")

	return ok && id != "" && !strings.Contains(id, "/")
}

// approvalInPath returns the conversation an answer to a held call is about, if the path is
// one (POST /v1/agents/conversations/{cid}/tool_approvals).
func approvalInPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/v1/agents/conversations/")
	if !ok {
		return "", false
	}
	cid, ok := strings.CutSuffix(rest, "/tool_approvals")

	return cid, ok && cid != "" && !strings.Contains(cid, "/")
}

// forwardedMessage hands an arriving message to the node running the conversation on its
// channel, reporting whether this node is not the one to answer it.
//
// Without it an agent answering on another node is invisible from here and the message
// goes to a worker instead, which is a second agent writing into a conversation the first
// is already answering in. So the directory decides, not the handover: a node that holds
// the conversation and cannot be reached is still the only one that may answer. taken is
// false when that node could not be reached or would not take the message. A channel sessions
// of more than one customer write in, and that nothing says is one customer's, is answered by
// none of them, as liveSessionOn answers one here: elsewhere and taken.
func (s *Server) forwardedMessage(ctx context.Context, origin hookOrigin, event messageEvent) (elsewhere, taken bool) {
	if s.directory == nil || s.forwarder == nil || origin.handOver == nil {
		return false, false
	}

	customerID, address, err := s.answeringNode(ctx, origin, event)
	if errors.Is(err, store.ErrAmbiguousHook) {
		s.logger.Warn("not answering a message in a channel more than one customer's sessions run on",
			"channel", event.ChannelID, "stream_app", origin.app, "error", err)
		return true, true
	}
	// A router cannot reach that node, and answered here the message would get a second agent
	// writing into the conversation. A later try may find the session ended.
	if errors.Is(err, node.ErrInAnotherShard) {
		s.logger.Warn("not answering a message in a channel a session in another region answers in",
			"channel", event.ChannelID, "stream_app", origin.app)
		return true, false
	}
	if err != nil {
		s.logger.Warn("could not find out which node is answering in a channel",
			"channel", event.ChannelID, "error", err)
		return false, false
	}
	if address == "" || address == s.directory.Address() {
		return false, false
	}
	// The message is counted on this node, since a node counts no hook a peer handed it
	// (recordActivity).
	s.noteMessageCustomer(ctx, origin, customerID)

	ctx, cancel := context.WithTimeout(ctx, s.forwardTimeout)
	defer cancel()
	answer, err := origin.handOver(ctx, address)
	switch {
	case err != nil:
		s.logger.Error("could not reach the node answering in a channel",
			"node", address, "channel", event.ChannelID, "error", err)
	case answer.GetStatus() != http.StatusOK:
		s.logger.Warn("the node answering in a channel would not take a message",
			"node", address, "channel", event.ChannelID, "status", answer.GetStatus())
	default:
		return true, true
	}

	return true, false
}

// answeringNode is the node running the session that answers a message, and the session's
// customer, among the sessions in the hook's app (origin.owns), by customer as liveSessionOn
// picks one here: the hook's customer's, and in the deployment's app the customer's the channel
// names or else the store does. While neither does, it is the only customer's writing as the
// agent, and store.ErrAmbiguousHook when there are more. It is node.ErrInAnotherShard when a node
// of another shard runs that session.
func (s *Server) answeringNode(ctx context.Context, origin hookOrigin, event messageEvent) (customerID, address string, err error) {
	if !origin.deployment {
		address, err = s.directory.NodeByAgent(ctx, origin.customer, origin.app, event.ChannelID)
		return origin.customer, address, err
	}
	nodes, err := s.directory.NodesByAgent(ctx, event.ChannelID, origin.owns)
	if err != nil || len(nodes) == 0 {
		return "", "", err
	}
	// NodesByAgent lists a customer whose node is in another shard with no address.
	nodeOf := func(customer string) (string, string, error) {
		if address, listed := nodes[customer]; !listed || address != "" {
			return customer, address, nil
		}
		return customer, "", stack.Wrap(node.ErrInAnotherShard)
	}
	if owner, stamped := event.ChannelCustom[conversation.CustomerField]; stamped {
		customer, _ := owner.(string)
		return nodeOf(customer)
	}
	owner, known, err := s.resolveStoredOwner(ctx, origin, event)
	if err != nil {
		return "", "", err
	}
	if known {
		return nodeOf(owner)
	}
	if len(nodes) > 1 {
		return "", "", store.ErrAmbiguousHook
	}
	for customer := range nodes {
		return nodeOf(customer)
	}
	return "", "", nil
}

// forwardedToWorkers hands a hook to another node with a worker waiting for the customer,
// reporting whether this node is not the one to answer it.
//
// A worker waits on whichever node its socket landed on, and Stream's hook lands wherever
// the load balancer sends it, so without this a call rings out on a node with nobody
// connected while a worker sits idle on the next one. A worker connected here that takes the
// hook's kind of work is always asked first, which costs nothing and is most of the time; one
// that takes other work, such as a process only hosting tools, is passed over.
//
// Handed over with handOver, as forwardedMessage hands a message over; nil hands nothing over.
// taken is false when that node could not be reached or would not take the hook.
func (s *Server) forwardedToWorkers(ctx context.Context, handOver func(context.Context, string) (*node.ForwardResponse, error), customerID string, kind dispatch.Kind) (elsewhere, taken bool) {
	if s.directory == nil || s.forwarder == nil || handOver == nil {
		return false, false
	}
	if s.dispatch.Takes(customerID, kind) {
		return false, false
	}

	// A read that times out falls through to the workers here, as a read that fails does.
	addresses, err := inDirectoryTime(ctx, func(ctx context.Context) ([]string, error) {
		return s.directory.WaitingInThisShard(ctx, customerID)
	})
	if err != nil {
		s.logger.Warn("could not find out which nodes have a customer's workers",
			"app_id", customerID, "error", err)
		return false, false
	}
	if len(addresses) == 0 {
		return false, false
	}
	address := addresses[rand.IntN(len(addresses))]

	ctx, cancel := context.WithTimeout(ctx, s.forwardTimeout)
	defer cancel()
	answer, err := handOver(ctx, address)
	switch {
	case err != nil:
		s.logger.Error("could not reach the node with a customer's workers",
			"node", address, "app_id", customerID, "error", err)
	case answer.GetStatus() != http.StatusOK:
		s.logger.Warn("the node with a customer's workers would not take a hook",
			"node", address, "app_id", customerID, "status", answer.GetStatus())
	default:
		return true, true
	}

	return true, false
}
