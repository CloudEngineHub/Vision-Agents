package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// chatInboundPath is where Stream Chat delivers the messages written in agent channels
// itself, rather than through the app's webhook, which the customer can overwrite.
const chatInboundPath = routes.Version + routes.ChatInboundPath

// chatInboundPeerPath is where an async worker hands a queued delivery to the router
// answering in its channel. It is served by hand and named in no spec: only a peer calls it,
// through the peer forwarder, which is what node.Forwarded(ctx) attests.
const chatInboundPeerPath = routes.ChatInboundPeerPath

// errChatInboundUnsettled is a queued delivery nothing took this time: the reason is logged
// where it happened, and the task is retried.
var errChatInboundUnsettled = errors.New("api: nothing took the queued chat inbound message")

// chatInboundReleaseTimeout bounds releasing the Redis settlement fence for a delivery that
// nothing took.
const chatInboundReleaseTimeout = 10 * time.Second

// asyncTTLMap is a bounded-lifetime in-memory map used as the no-Redis fallback for
// chat-inbound settlement fences and voice-recording transcripts (single-node / tests).
type asyncTTLMap struct {
	mu      sync.Mutex
	entries map[string]asyncTTLEntry
}

type asyncTTLEntry struct {
	value     string
	expiresAt time.Time
}

func (m *asyncTTLMap) pruneLocked(now time.Time) {
	for k, e := range m.entries {
		if !now.Before(e.expiresAt) {
			delete(m.entries, k)
		}
	}
}

func (m *asyncTTLMap) load(key string, now time.Time) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok || !now.Before(e.expiresAt) {
		delete(m.entries, key)
		return "", false
	}
	return e.value, true
}

func (m *asyncTTLMap) store(key, val string, ttl time.Duration, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = make(map[string]asyncTTLEntry)
	}
	m.pruneLocked(now)
	m.entries[key] = asyncTTLEntry{value: val, expiresAt: now.Add(ttl)}
}

func (m *asyncTTLMap) loadOrStore(key, val string, ttl time.Duration, now time.Time) (loaded bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = make(map[string]asyncTTLEntry)
	}
	m.pruneLocked(now)
	if e, ok := m.entries[key]; ok && now.Before(e.expiresAt) {
		return true
	}
	m.entries[key] = asyncTTLEntry{value: val, expiresAt: now.Add(ttl)}
	return false
}

func (m *asyncTTLMap) delete(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
}

// chatInbound is what Stream Chat delivers: the message.new or message.deleted event the
// webhook carries, and the app it was written in. The app is read from the signed body and never from a header,
// so nobody can name another app on a delivery Stream signed.
type chatInbound struct {
	AppID int64  `json:"app_id"`
	Type  string `json:"type"`
	// CreatedAt is when Stream made the event, read as the webhook reads it (hookStamp).
	CreatedAt json.RawMessage `json:"created_at"`
	messageEvent
}

// stamp is what the webhook would tell the delivery apart and date it by (hookStamp).
func (d chatInbound) stamp() hookStamp {
	stamp := hookStamp{CreatedAt: d.CreatedAt}
	stamp.Message.ID = d.Message.ID
	return stamp
}

// receiveChatInbound takes a message Stream Chat delivers and queues it onto the owning
// shard's events queue as a chatinbound:dispatch_message task, for a worker to answer as the
// message webhook does (receiveMessageEvent). A deleted message is not queued: its copies are
// deleted on the request (receiveDeletedMessage). The 200 comes once the task is queued, so a
// router that stops after it still has the message answered by whichever worker claims it next;
// a delivery that could not be queued is a 503, which Stream Chat delivers again.
//
// Only Stream can sign one: it holds the private key, and the router only the public ones.
// Nothing an app's customer holds, its API secret, a token or its key, is enough. Every
// outcome short of something Stream did not sign, an app this router does not serve, or a
// message it could not queue, is a 200, for the reason the webhook gives.
func (s *Server) receiveChatInbound(w http.ResponseWriter, r *http.Request) {
	if len(s.chatInboundKeys) == 0 {
		// Without a key there is no telling Stream from anyone who found the URL.
		writeError(w, notConfigured("chat_deliveries", "this deployment cannot receive Stream Chat deliveries"))
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, hookBodyLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, payloadTooLarge("the delivery is larger than 1 MiB"))
		return
	}
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the body of the delivery"))
		return
	}
	// Checked before anything reads the body, so what a forger sends is never parsed.
	if err := chatinbound.Verify(s.chatInboundKeys, r.Header, body, time.Now()); err != nil {
		s.logger.Warn("rejected a Stream Chat delivery", "bytes", len(body), "error", err)
		writeError(w, unauthenticated("the delivery does not have a valid Stream Chat signature"))
		return
	}

	var delivery chatInbound
	if err := json.Unmarshal(body, &delivery); err != nil || delivery.AppID <= 0 {
		writeError(w, invalidRequest("the delivery must be JSON with an app_id"))
		return
	}
	origin, ok := s.chatInboundOrigin(w, delivery.AppID)
	if !ok {
		return
	}
	s.noteHook(r.Context(), origin)
	r = loggedHook(r, origin)
	if delivery.Type == getstream.EventTypeMessageDeleted {
		s.receiveDeletedMessage(r.Context(), w, origin, body)
		return
	}
	if delivery.Type != getstream.EventTypeMessageNew {
		s.logger.DebugContext(r.Context(), "ignoring a Stream Chat delivery", "type", delivery.Type)
		w.WriteHeader(http.StatusOK)
		return
	}
	if delivery.Message.ID == "" {
		writeError(w, invalidRequest("the message of the delivery has no id"))
		return
	}
	if !s.addressedIn(r.Context(), origin, delivery.messageEvent) || s.stale(delivery.Type, delivery.stamp()) {
		w.WriteHeader(http.StatusOK)
		return
	}
	// Deduplicate against deliveries_seen so a message already answered by the webhook (or an
	// older pod during a rolling deploy) is not queued a second time.
	if !s.acting(r.Context(), origin, delivery.Type, body) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err := s.queueChatInbound(r.Context(), origin, delivery, body); err != nil {
		s.unrecord(r.Context(), origin, delivery.Type, body)
		s.logger.ErrorContext(r.Context(), "could not queue a Stream Chat delivery", "message", delivery.Message.ID,
			"stream_app", origin.app, "error", err)
		writeError(w, unavailable("the router cannot queue the delivery now: try again later"))
		return
	}
	w.WriteHeader(http.StatusOK)
}

// queueChatInbound queues a Stream Chat delivery in its shard (tasks.InShards), once for each
// message: the task id is the message's.
func (s *Server) queueChatInbound(ctx context.Context, origin hookOrigin, delivery chatInbound, body []byte) error {
	if s.tasks == nil {
		return stack.Wrap(errors.New("api: no task manager configured to queue Stream Chat deliveries"))
	}
	return s.queueChatInboundAsync(ctx, origin, delivery, body)
}

func chatInboundTaskID(app int64, messageID string) string {
	return "chatinbound:" + strconv.FormatInt(app, 10) + ":" + messageID
}

func chatInboundSettledKey(app int64, messageID string) string {
	return "chatinbound:settled:" + strconv.FormatInt(app, 10) + ":" + messageID
}

func chatInboundHeardKey(app int64, messageID string) string {
	return "chatinbound:heard:" + strconv.FormatInt(app, 10) + ":" + messageID
}

const chatInboundFenceTTL = 24 * time.Hour

func (s *Server) queueChatInboundAsync(ctx context.Context, origin hookOrigin, delivery chatInbound, body []byte) error {
	var place placement
	if origin.customer != "" && s.routesByShard(ctx) {
		var failure APIError
		var refused bool
		place, failure, refused = s.placed(ctx, origin.customer, "", "")
		if refused {
			return stack.Wrap(fmt.Errorf("api: shard placement refused: %s", failure.Message))
		}
	}
	task := chatinboundtasks.DispatchMessage{
		StreamAppPK: origin.app,
		MessageID:   delivery.Message.ID,
		CustomerID:  origin.customer,
		Deployment:  origin.deployment,
		APIKey:      origin.apiKey,
		Body:        body,
	}
	_, err := s.tasks.Publish(ctx, task,
		tasks.WithTaskID(chatInboundTaskID(origin.app, delivery.Message.ID)),
		tasks.InShards(place.shards, place.strict))
	return queueFailure(err)
}

// DrainLegacyChatInbound drains any rows left in the legacy chat_inbound Postgres queue
// (written by older pods before a rolling deploy) into the shared async events queue and
// prunes expired rows.
func (s *Server) DrainLegacyChatInbound(ctx context.Context) error {
	if s.store == nil || s.tasks == nil {
		return nil
	}
	const batchSize = 50
	for {
		claimed, err := s.store.ChatInbounds.Claim(ctx, batchSize, 2*time.Minute)
		if err != nil {
			return err
		}
		for _, row := range claimed {
			if row.Heard != nil {
				s.saveAsyncHeard(ctx, row.StreamAppPK, row.MessageID, *row.Heard)
			}
			origin := hookOrigin{
				customer:   row.CustomerID,
				app:        row.StreamAppPK,
				deployment: row.Deployment,
				apiKey:     row.APIKey,
			}
			var delivery chatInbound
			delivery.Message.ID = row.MessageID
			if err := s.queueChatInboundAsync(ctx, origin, delivery, row.Body); err != nil {
				s.logger.ErrorContext(ctx, "could not drain legacy chat_inbound row into async queue",
					"seq", row.Seq, "message", row.MessageID, "stream_app", row.StreamAppPK, "error", err)
				continue
			}
			if _, err := s.store.ChatInbounds.Finish(ctx, row, time.Now()); err != nil {
				s.logger.WarnContext(ctx, "could not mark drained legacy chat_inbound row finished",
					"seq", row.Seq, "error", err)
			}
		}
		if len(claimed) < batchSize {
			break
		}
	}
	_, err := s.store.ChatInbounds.Prune(ctx, time.Now())
	return err
}

// AnswerAsyncChatInbound handles a chatinbound:dispatch_message task on the owning shard's
// events worker.
func (s *Server) AnswerAsyncChatInbound(ctx context.Context, task chatinboundtasks.DispatchMessage) error {
	var event chatInbound
	if err := json.Unmarshal(task.Body, &event); err != nil {
		return tasks.SkipRetry(fmt.Errorf("api: read async chat inbound message: %w", err))
	}
	queued := queuedChatInbound{
		StreamApp:  task.StreamAppPK,
		MessageID:  task.MessageID,
		CustomerID: task.CustomerID,
		Deployment: task.Deployment,
		APIKey:     task.APIKey,
		Body:       task.Body,
	}
	origin := queued.origin()
	origin.queued = true
	origin.heard = s.loadAsyncHeard(ctx, task.StreamAppPK, task.MessageID)
	origin.handOver = func(ctx context.Context, address string) (*node.ForwardResponse, error) {
		return s.handChatInboundToPeer(ctx, address, queued)
	}
	ctx, note := activity.WithNote(ctx)
	if !s.routeArrivingMessage(ctx, origin, event.messageEvent) {
		return errChatInboundUnsettled
	}
	// In shared deployment mode the hook's own request is counted under nobody, since the message's
	// customer is found here, so the message is counted here. A try that did not settle returned
	// above, so a message that is tried again is counted once.
	s.activity.Record(activity.Request{AppID: note.AppID, Area: note.Area, Client: store.AuditSourceAPI, At: time.Now()})
	return nil
}

func (s *Server) loadAsyncHeard(ctx context.Context, app int64, messageID string) *string {
	key := chatInboundHeardKey(app, messageID)
	if s.live != nil && s.live.Redis() != nil {
		val, err := s.live.Redis().Do(ctx, s.live.Redis().B().Get().Key(key).Build()).ToString()
		if err == nil {
			return &val
		}
		return nil
	}
	if val, ok := s.asyncHeard.load(key, time.Now()); ok {
		return &val
	}
	return nil
}

func (s *Server) saveAsyncHeard(ctx context.Context, app int64, messageID, heard string) {
	key := chatInboundHeardKey(app, messageID)
	if s.live != nil && s.live.Redis() != nil {
		err := s.live.Redis().Do(ctx, s.live.Redis().B().Set().Key(key).Value(heard).Ex(chatInboundFenceTTL).Build()).Error()
		if err != nil {
			s.logger.Warn("could not keep async voice recording transcript in redis",
				"message", messageID, "stream_app", app, "error", err)
		}
		return
	}
	s.asyncHeard.store(key, heard, chatInboundFenceTTL, time.Now())
}

// chatInboundOrigin is the app a delivery is from, as the webhook's would be for the same
// app (verifyHook): in deployment mode the deployment's own app only, and in app mode the
// deployment's app or a customer's own. It answers the request itself when the app is not
// one to act on.
func (s *Server) chatInboundOrigin(w http.ResponseWriter, app int64) (hookOrigin, bool) {
	origin, served, waiting := s.chatAppOrigin(app)
	switch {
	case waiting:
		// Stream retries, and by then the deployment will know which app is its own.
		writeStreamWaiting(w)
	case !served:
		writeError(w, notConfigured("chat_deliveries", fmt.Sprintf("this deployment does not serve the Stream app with ID %q", strconv.FormatInt(app, 10))))
	default:
		return origin, true
	}
	return hookOrigin{}, false
}

// chatAppOrigin finds the app that Stream Chat names on a delivery (chatInboundOrigin) or on a
// ChatBridge call (ChatBridgeApp). served is false when this router does not act in that app.
// waiting is true while the deployment does not know its own app yet.
func (s *Server) chatAppOrigin(app int64) (origin hookOrigin, served, waiting bool) {
	var own int64
	if s.stream != nil {
		own = s.stream.DeploymentApp()
	}
	if own == 0 && s.stream != nil && s.stream.DeploymentAppKnowable() {
		return hookOrigin{}, false, true
	}
	if app == own {
		return hookOrigin{app: own, deployment: true}, true, false
	}
	if s.stream == nil || !s.stream.PerApp() {
		// Deployment mode acts in its own app alone, so another app's message is not this
		// router's to answer.
		return hookOrigin{}, false, false
	}
	return hookOrigin{customer: streamapp.CustomerOf(app), app: app}, true, false
}

// errChatBridgeWaiting is a ChatBridge call that came before the deployment knew its own app:
// Chat retries it.
var errChatBridgeWaiting = errors.New("api: the deployment does not know its own Stream app yet")

// ChatBridgeApp is the app a ChatBridge call names, as for a Stream Chat delivery.
func (s *Server) ChatBridgeApp(app int64) (chatbridge.App, error) {
	origin, served, waiting := s.chatAppOrigin(app)
	switch {
	case waiting:
		return chatbridge.App{}, stack.Wrap(errChatBridgeWaiting)
	case !served:
		return chatbridge.App{}, chatbridge.ErrAppNotServed
	}
	return chatbridge.App{ID: origin.app, Customer: origin.customer, Deployment: origin.deployment}, nil
}

// queuedChatInbound is a queued delivery as one router hands it to another: the origin the
// endpoint verified, and the event.
type queuedChatInbound struct {
	StreamApp  int64  `json:"stream_app"`
	MessageID  string `json:"message_id"`
	CustomerID string `json:"customer_id"`
	Deployment bool   `json:"deployment"`
	APIKey     string `json:"api_key"`
	Body       []byte `json:"body"`
	// Heard is loaded from Redis (or in-memory fallback) on the receiving peer, never sent over the wire.
	Heard *string `json:"-"`
}

// origin is where the delivery came from, as the endpoint verified it.
func (q queuedChatInbound) origin() hookOrigin {
	return hookOrigin{customer: q.CustomerID, app: q.StreamApp, deployment: q.Deployment, apiKey: q.APIKey,
		queuedMessage: q.MessageID, heard: q.Heard}
}

// handChatInboundToPeer gives a queued delivery to the node at address. The signed request is
// gone by now, so the peer takes this router's word for its origin, which only a node holding
// the deployment's credential can give (answerChatInboundForPeer).
func (s *Server) handChatInboundToPeer(ctx context.Context, address string, queued queuedChatInbound) (*node.ForwardResponse, error) {
	body, err := json.Marshal(queued)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, chatInboundPeerPath, bytes.NewReader(body))
	if err != nil {
		return nil, stack.Wrap(err)
	}
	s.logger.Info("handing a queued chat inbound message to another node",
		"message", queued.MessageID, "stream_app", queued.StreamApp, "node", address)
	return s.forwarder.Ask(ctx, address, request, body)
}

// answerChatInboundForPeer is the peer hand-off's other end: the message is answered here, off
// the request, as the webhook's is. Anything not handed over by a peer is answered as no such
// route, because the payload names its app and customer outright, which is only a peer's to say.
func (s *Server) answerChatInboundForPeer(w http.ResponseWriter, r *http.Request) {
	if !node.Forwarded(r.Context()) {
		writeError(w, notFound("the route does not exist"))
		return
	}
	var handed queuedChatInbound
	if json.NewDecoder(r.Body).Decode(&handed) != nil {
		writeError(w, invalidRequest("the router cannot read the queued delivery"))
		return
	}
	queued := handed
	queued.Heard = s.loadAsyncHeard(r.Context(), handed.StreamApp, handed.MessageID)
	var event chatInbound
	if json.Unmarshal(queued.Body, &event) != nil {
		writeError(w, invalidRequest("the router cannot read the queued delivery"))
		return
	}
	s.logger.Info("answering a queued chat inbound message another node handed over", "message", queued.MessageID, "stream_app", queued.StreamApp)
	origin := queued.origin()
	// Handed to this node's shard rather than to what runs here, so it may still go on to a
	// worker or the node running its conversation (node.HandedToShard).
	if node.HandedToShard(r.Context()) {
		origin.handOver = func(ctx context.Context, address string) (*node.ForwardResponse, error) {
			return s.handChatInboundToPeer(ctx, address, queued)
		}
	}
	if !s.routeArrivingMessage(r.Context(), origin, event.messageEvent) {
		writeError(w, unavailable("the router cannot answer the queued delivery now: try again later"))
		return
	}
	w.WriteHeader(http.StatusOK)
}

// answerOnce claims the answer marker for a queued delivery in Redis (or the bounded-TTL
// in-memory fallback) before the answer starts, so a retry on this router or another answers
// nothing. answer is true when this attempt claimed the marker and should answer the message.
// settled is true when the marker state is known (either claimed now or already claimed by an
// earlier attempt) and false when Redis could not be reached so the task should retry.
func (s *Server) answerOnce(ctx context.Context, origin hookOrigin, event messageEvent) (answer, settled bool) {
	if origin.queuedMessage == "" {
		return true, true
	}
	key := chatInboundSettledKey(origin.app, origin.queuedMessage)
	if s.live != nil && s.live.Redis() != nil {
		ok, err := s.live.Redis().Do(ctx, s.live.Redis().B().Set().Key(key).Value("1").Nx().Ex(chatInboundFenceTTL).Build()).AsBool()
		if err != nil {
			// rueidis returns Nil error when NX fails to set
			if rueidis.IsRedisNil(err) {
				s.logger.Info("not answering a queued chat inbound message whose answer already started",
					"channel", event.ChannelID, "message", origin.queuedMessage, "stream_app", origin.app)
				return false, true
			}
			s.logger.Error("could not settle an async chat inbound message in redis",
				"channel", event.ChannelID, "message", origin.queuedMessage, "stream_app", origin.app, "error", err)
			return false, false
		}
		return ok, true
	}
	loaded := s.asyncSettled.loadOrStore(key, "1", chatInboundFenceTTL, time.Now())
	if loaded {
		s.logger.Info("not answering a queued chat inbound message whose answer already started",
			"channel", event.ChannelID, "message", origin.queuedMessage, "stream_app", origin.app)
	}
	return !loaded, true
}

// unanswered releases the settlement fence for a delivery that answerOnce settled and nothing
// then took, so a later retry answers it.
func (s *Server) unanswered(ctx context.Context, origin hookOrigin) {
	if origin.queuedMessage == "" {
		return
	}
	key := chatInboundSettledKey(origin.app, origin.queuedMessage)
	if s.live != nil && s.live.Redis() != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatInboundReleaseTimeout)
		defer cancel()
		if err := s.live.Redis().Do(ctx, s.live.Redis().B().Del().Key(key).Build()).Error(); err != nil {
			s.logger.Error("could not release async chat inbound settlement fence",
				"message", origin.queuedMessage, "stream_app", origin.app, "error", err)
		}
		return
	}
	s.asyncSettled.delete(key)
}
