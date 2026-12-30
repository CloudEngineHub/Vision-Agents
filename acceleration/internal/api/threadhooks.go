package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// threadTurnPoll is how often a turn in a thread channel is checked for being over, and a
// follow-up refused because a reply is still running is tried again. A choice, not a
// measurement: short against a model reply of seconds, long against a Postgres-free check.
const threadTurnPoll = 50 * time.Millisecond

// threadTurnWait is how often a router waiting for a thread's turn asks Postgres again. A
// choice: a reply takes seconds, and a waiter asking every quarter second costs one indexed
// update per ask.
const threadTurnWait = 250 * time.Millisecond

// threadTurnLease is how long a turn's lease holds: the turn's own budget, askTimeout, and a
// margin for closing its session, so a lease outlives the turn that holds it and a router
// that stopped mid-turn holds the thread no longer than that.
const threadTurnLease = askTimeout + 30*time.Second

// A thread channel holds one external thread, such as a Slack thread, which the channel bridge
// (internal/channelbridge) writes into as the people in it write. The Router answers it
// itself, with a persistent text session held on the thread channel, so the reply is written
// there too and leaves for the external thread once its final text is stored
// (conversation.Service.OnFinishedReply).
//
//	the bridge's inbound worker wrote it               AnswerQueued, on the worker's attempt
//	  claim (thread channel, turn, Stream message id)    claimed before: nothing
//	  the rest below, off the worker's slot
//	message.new, no router's mark,
//	  in agent:thread-<uuid>                           receiveMessageEvent
//	  linkedThread: channel_threads row, this app's
//	  bridged (channelbridge.BridgedField): nothing      the worker answers it
//	  answerThread, off the request
//	    claim (thread channel, turn, Stream message id)    a repeat delivery: nothing
//	    lease the thread's turn in Postgres                another router's turn: wait
//	    the session on the channel (ByConversationWhere), else
//	      FromConfig(the config binding the line now), Text, PersistConversation,
//	      ConversationID agent:thread-<uuid>               reply lands in the thread channel
//	    Session.FollowUp(text, photos), its author         the person's message is already
//	      (WithAuthor); a photo the agent cannot see       in the channel: none is written
//	      or that cannot be fetched is dropped, with a
//	      note to the turn (messagePhotos)
//	    wait until the turn is over; close the session it opened; let go of the lease

// linkedThread is the external thread a channel holds, when it is a thread channel of the
// app the hook came from. An error is a channel nobody can tell is one or not: the hook
// answers it nowhere, rather than hand the thread's message to a session under its id.
func (s *Server) linkedThread(ctx context.Context, origin hookOrigin, channelID string) (store.ChannelThread, bool, error) {
	if s.store == nil || s.sessions == nil || !strings.HasPrefix(channelID, conversation.ThreadChannelPrefix) {
		return store.ChannelThread{}, false, nil
	}
	thread, err := s.store.ChannelThreads.Get(ctx, channelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return store.ChannelThread{}, false, nil
	}
	if err != nil {
		return store.ChannelThread{}, false, err
	}
	if !origin.owns(thread.CustomerID, thread.StreamAppPK) {
		s.logger.Info("ignoring a message in a thread channel of another app", "channel", channelID, "stream_app", origin.app)
		return store.ChannelThread{}, false, nil
	}
	return thread, true, nil
}

// answerThread has a session on a thread channel answer a person's message there. One turn
// of a thread at a time across every router: the turn's lease is a row in Postgres
// (store.ChannelTurns.Take), and a message that arrives while another router answers
// waits for it. A session this router opens for the turn is closed after it, so the next
// turn, on whichever router, opens the conversation again from the channel, with every reply
// in it.
func (s *Server) answerThread(ctx context.Context, origin hookOrigin, thread store.ChannelThread, event messageEvent) {
	ctx, cancel := context.WithTimeout(ctx, s.askTimeout)
	defer cancel()

	// Stream may deliver one message.new more than once, and each would be another reply.
	fresh, err := s.store.ChannelThreadMessages.Claim(ctx, thread.ChannelID, store.ClaimTurn, event.Message.ID)
	if err != nil || !fresh {
		if err != nil {
			s.logger.Error("could not claim a message of a thread channel", "channel", thread.ChannelID, "app_id", thread.CustomerID, "error", err)
		}
		return
	}
	s.answerClaimed(ctx, origin, thread, event)
}

// AnswerQueued hands the agent a person's message the channel bridge's inbound worker wrote
// into thread (channelbridge.Answer), as the message.new Stream Chat sends about it would,
// which the hook leaves to the worker (bridged). It claims the message's turn on the worker's
// attempt and returns the turn: answerThread past its claim. A message the hook would not
// answer (addressed) returns no turn. The origin is the thread's own customer and app, which
// the worker's write was just let into (channelbridge openThread, streamapp.Clients.ForApp), so
// the turn asks mayWrite nothing it did not.
//
// A thread whose agent's routing policy places it in another shard is answered by a node of that
// shard, which claims its turn, and returns no turn here (threadElsewhere). One no node took is
// an error, for the worker to try again.
func (s *Server) AnswerQueued(ctx context.Context, thread store.ChannelThread, written channelbridge.Written) (func(), error) {
	// A router with no LLM router has no sessions (cmd/router buildSessions): its hook answers
	// no thread channel (linkedThread), and neither does the worker.
	if s.sessions == nil {
		return nil, nil
	}
	event := messageEvent{ChannelType: chatlog.ChannelType, ChannelID: thread.ChannelID}
	event.Message.ID, event.Message.Text, event.Message.User.ID = written.ID, written.Text, written.Author
	attachments, err := json.Marshal(written.Attachments)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	event.Message.Attachments = attachments
	// As the hook would: a message with no text, photo or voice recording, such as a video
	// alone, is not answered (addressed). Of a message's files the bridge writes only its photos
	// (channelbridge photos), so a thread is answered from the text and photos, as before.
	if !addressed(event) {
		return nil, nil
	}
	handOver := func(ctx context.Context, address string) (*node.ForwardResponse, error) {
		return s.handThreadTurnToPeer(ctx, address, thread, written)
	}
	if elsewhere, taken, failure := s.threadElsewhere(ctx, handOver, thread); elsewhere {
		if failure.Code != "" {
			return nil, stack.Wrap(failure)
		}
		if !taken {
			return nil, stack.Wrap(errors.New("api: no node of the shard a thread is answered in took its message"))
		}
		return nil, nil
	}
	fresh, err := s.store.ChannelThreadMessages.Claim(ctx, thread.ChannelID, store.ClaimTurn, written.ID)
	if err != nil || !fresh {
		return nil, err
	}
	origin := hookOrigin{customer: thread.CustomerID, app: thread.StreamAppPK}
	return func() {
		turn, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.askTimeout)
		defer cancel()
		s.answerClaimed(turn, origin, thread, event)
	}, nil
}

// answerClaimed is answerThread past the claim of the message's turn, within ctx.
func (s *Server) answerClaimed(ctx context.Context, origin hookOrigin, thread store.ChannelThread, event messageEvent) {
	holder := uuid.NewString()
	if err := s.takeThreadTurn(ctx, thread, holder); err != nil {
		s.logger.Error("a message in a thread channel waited too long for the thread's turn", "channel", thread.ChannelID, "app_id", thread.CustomerID, "error", err)
		return
	}
	// A context of its own: the lease is not let go of because the wait used the budget.
	defer func() {
		releasing, done := context.WithTimeout(context.WithoutCancel(ctx), threadTurnPoll*20)
		defer done()
		if err := s.store.ChannelTurns.Release(releasing, thread.StreamAppPK, thread.CID(), holder); err != nil {
			s.logger.Error("could not let go of a thread's turn; it runs out instead", "channel", thread.ChannelID, "app_id", thread.CustomerID, "error", err)
		}
	}()
	s.answerHosted(ctx, origin, thread.CID(), thread.CustomerID, event,
		func(turn context.Context) (*session.Session, error) {
			return s.threadSession(turn, origin, thread, event)
		})
}

// answerHosted has the Router's own session on the channel cid, the customer's, answer a
// person's message there: a thread channel's (answerClaimed), or a channel of a type an agent
// config answers in (answerChatChannel). open opens the session when none runs on the channel.
func (s *Server) answerHosted(ctx context.Context, origin hookOrigin, cid, customer string, event messageEvent,
	open func(context.Context) (*session.Session, error)) {
	// A thread's author is told to the agent by their Stream user alone: the bridge names that
	// user after the provider's id for them (channelbridge openThread), a phone number on a
	// texting line, which no model is told. So each person goes under "Speaker N". The people in
	// a channel of a type an agent config answers in are the customer's own Stream users, whom a
	// tool may need to name: each goes under their name and user id (agent.WithWriter).
	attributed := routing.WithAttribution(context.WithoutCancel(ctx), chatHookAttribution(event))
	written := agent.WithAuthor(attributed, event.Message.User.ID)
	if event.ChannelType != chatlog.ChannelType {
		written = agent.WithWriter(attributed, event.Message.User.ID, conversation.AuthorName(event.Message.User.Name))
	}
	turn, cancelTurn := context.WithTimeout(written, s.askTimeout)
	defer cancelTurn()

	// A session a caller opened on the channel through the API answers there; otherwise this
	// router opens one for the turn. It is found by its conversation, not by its agent id,
	// which any caller may name (session.Manager.resolveThreadChannel).
	found, running := s.sessions.ByConversationWhere(cid, origin.owns)
	opened := false
	var err error
	if !running || !found.Spec().PersistConversation {
		if found, err = open(turn); err != nil {
			if errors.Is(err, errNoConfigBindsLine) {
				s.logger.Warn("could not open the conversation of a thread channel: no agent config binds its line", "channel", cid,
					"app_id", customer, "error", err)
				return
			}
			// A channel type no agent can be held in, such as a bridge type whose grants let staff
			// read every channel, is the app's setup: every message would say the same.
			if errors.Is(err, session.ErrUnsafeAgentChannelType) || errors.Is(err, session.ErrNoAgentChannelType) {
				channelType, _, _ := strings.Cut(cid, ":")
				level := slog.LevelDebug
				if s.channelTypeLogs.Due(customer+":"+channelType, time.Hour) {
					level = slog.LevelWarn
				}
				s.logger.Log(ctx, level, "the Router does not answer in a channel of this type: no agent can be held in it",
					"channel", cid, "app_id", customer, "error", err)
				return
			}
			s.logger.Error("could not open the conversation of a channel the Router answers in", "channel", cid,
				"app_id", customer, "error", err)
			return
		}
		opened = true
	}
	// Held to the end of the turn, so the grace of a session nobody watches does not end it in
	// the middle (Session.Hold); a session opened for the turn is closed first.
	defer found.Hold()()
	if opened {
		defer func() {
			// The session ends with the turn, before a call held for a person's approval would
			// stop waiting (session.approvalWait), so the model is never told the call expired:
			// the reply says it.
			found.ExpireApprovals()
			if _, err := s.sessions.Close(found.ID(), session.OwnerOf(found.Spec())); err != nil {
				s.logger.Error("could not close the session of a channel the Router answers in", "channel", cid,
					"session", found.ID(), "app_id", customer, "error", err)
			}
		}()
	}

	// One id for the message, kept across the retries below: an attempt that
	// started the reply before the wait gave up makes the next a duplicate
	// rather than a second answer. Only a reply another way into the session is
	// still writing is waited out; any other failure ends the message, as each
	// attempt whose turn did not start leaves a cancelled reply in the channel.
	text, images := s.messagePhotos(turn, found.SeesImages(), event.Message.Text, event)
	followUpID := "thread_" + store.NewID()
	for {
		err = found.FollowUp(turn, followUpID, text, images)
		if !errors.Is(err, conversation.ErrResponseRunning) || turn.Err() != nil {
			break
		}
		time.Sleep(threadTurnPoll)
	}
	if err != nil {
		s.logger.Error("could not answer a message in a channel the Router answers in", "channel", cid,
			"session", found.ID(), "app_id", customer, "error", err)
		return
	}
	for found.Busy() && turn.Err() == nil {
		time.Sleep(threadTurnPoll)
	}
	if event.ChannelType == chatlog.ChannelType {
		s.noticeFailedTurn(found, followUpID)
	}
}

// noticeFailedTurn has the bridge send the person in a thread channel's external thread, such as
// a Slack thread, FailedTurnNotice when the turn answering their message failed (NoticeOwed):
// the bridge sends only a reply that finished, so they would see nothing. It goes out as the
// failed reply would have, under its message id, which the bridge claims once, and in the
// background (channelbridge.Reply), so a slow provider does not hold the thread's turn.
func (s *Server) noticeFailedTurn(found *session.Session, followUpID string) {
	state, _, _ := found.FollowUpReply(followUpID)
	if !conversation.NoticeOwed(state, found.FollowUpFailure(followUpID)) {
		return
	}
	notice := found.FollowUpFinished(followUpID)
	if notice.MessageID == "" {
		return
	}
	notice.Text, notice.Files = conversation.FailedTurnNotice, nil
	s.channelBridge.Reply(notice)
}

// messagePhotos is what a message tells the model: text, which is what was written with it,
// and the photos sent with it, read into bytes (fetchImages). A photo the model is not handed, as sees says the agent has
// nothing that looks at one (the turn would be refused with ErrCannotSeeImages) or it could
// not be fetched, is dropped and the turn is told of it, so the reply says so rather than the
// person hearing nothing.
func (s *Server) messagePhotos(ctx context.Context, sees bool, text string, event messageEvent) (string, []llm.ImagePart) {
	sent := event.photos()
	if len(sent) == 0 {
		return text, nil
	}
	if !sees {
		return withPhotoNote(text, nil, unseenPhoto, unseenPhotoWithText), nil
	}
	if fetchImages(ctx, s.imageHTTP, sent) == nil {
		return text, sent
	}
	var images []llm.ImagePart
	for index, photo := range sent {
		if photo.Data != nil {
			images = append(images, photo)
			continue
		}
		// The host alone: a photo's URL may carry the signature that lets anyone fetch it.
		s.logger.Warn("could not fetch a photo of a message", "channel", event.ChannelID, "photo", index, "host", parseHost(photo.URL))
	}
	return withPhotoNote(text, images, unfetchedPhoto, unfetchedPhotoWithMore), images
}

// parseHost is the host of the URL raw, or nothing for one that does not parse.
func parseHost(raw string) string {
	if parsed, err := url.Parse(raw); err == nil {
		return parsed.Host
	}
	return ""
}

// withPhotoNote is text with the note that says a photo was dropped: alone, the note for a
// message with nothing else left in it, else the note for one with text or photos left.
func withPhotoNote(text string, images []llm.ImagePart, alone, withMore string) string {
	switch {
	case text != "":
		return text + "\n\n" + withMore
	case len(images) == 0:
		return alone
	default:
		return withMore
	}
}

// The turn of a message whose photos are dropped: unseenPhoto and unseenPhotoWithText for an
// agent that cannot see, unfetchedPhoto and unfetchedPhotoWithMore for a photo that could not
// be fetched; each for a photo sent alone and one sent with text or other photos.
const (
	unseenPhoto            = "(The person sent a photo, which you cannot see. Reply in one short sentence that you cannot look at photos.)"
	unseenPhotoWithText    = "(The person also sent a photo, which you cannot see. Answer their message, and say in your reply that you cannot see the photo.)"
	unfetchedPhoto         = "(The person sent a photo, which could not be opened. Reply in one short sentence that you could not open it.)"
	unfetchedPhotoWithMore = "(The person also sent a photo that could not be opened. Answer the rest of their message, and say in your reply that you could not open that photo.)"
)

// The turn of a message whose voice recording could not be heard (heardText): sent alone, and
// sent with text or photos.
const (
	unheardRecording         = "(The person sent a voice recording, which could not be heard. Reply in one short sentence that you could not listen to it.)"
	unheardRecordingWithMore = "(The person also sent a voice recording that could not be heard. Answer the rest of their message, and say in your reply that you could not listen to that recording.)"
)

// takeThreadTurn waits for a thread channel's turn and leases it to holder for threadTurnLease.
func (s *Server) takeThreadTurn(ctx context.Context, thread store.ChannelThread, holder string) error {
	return takeTurn(ctx, func(ctx context.Context) (bool, error) {
		return s.store.ChannelTurns.Take(ctx, store.ChannelTurn{StreamAppPK: thread.StreamAppPK,
			CID: thread.CID(), LeasedBy: holder, Lease: threadTurnLease})
	})
}

// takeTurn waits for a channel's turn, asking take for a lease of threadTurnLease every
// threadTurnWait: a thread channel's (takeThreadTurn) or a chat channel's
// (answerChatChannel).
func takeTurn(ctx context.Context, take func(context.Context) (bool, error)) error {
	for {
		taken, err := take(ctx)
		if err != nil || taken {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(threadTurnWait):
		}
	}
}

// threadSession opens the persistent conversation held on a thread channel, as the Router's
// own session: no end user owns a thread several people write in. Its agent config is the one
// binding the thread's line now, the oldest when several do, as the bridge picks it for the
// message (channelbridge take), not the one the thread's earlier turns ran on: a binding moved
// to another config moves the thread with it, and the history in the channel goes along. On an
// SMS or WhatsApp thread or a 1:1 iMessage chat the tasks it schedules are the person the
// thread belongs to, when they are the one who wrote (personalThreads).
func (s *Server) threadSession(ctx context.Context, origin hookOrigin, thread store.ChannelThread, event messageEvent) (*session.Session, error) {
	config, err := s.threadConfig(ctx, thread)
	if err != nil {
		return nil, err
	}
	if !s.mayWrite(ctx, origin, thread.CustomerID) {
		return nil, errors.New("the customer no longer writes in the app the hook came from")
	}
	spec := threadSpec(config, thread)
	spec.Attribution = chatHookAttribution(event)
	if person, personal := threadPerson(thread); personal && event.Message.User.ID == person {
		spec.ThreadPerson, spec.ThreadChannel, spec.ThreadDelivery = person, thread.ChannelID, personalThreads[thread.ConnectorID]
	}
	spec.Origin = session.OriginRouter
	return s.sessions.Create(conversation.RouterOpensThread(ctx, spec.ConversationID), spec)
}

// threadConfig is the agent config a thread is answered by: the one binding its line now, the
// oldest when several do (threadSession).
func (s *Server) threadConfig(ctx context.Context, thread store.ChannelThread) (store.AgentConfig, error) {
	configs, err := s.store.AgentConfigsBindingConnection(ctx, thread.CustomerID, thread.ConnectionID)
	if err != nil {
		return store.AgentConfig{}, err
	}
	if len(configs) == 0 {
		return store.AgentConfig{}, errNoConfigBindsLine
	}
	return configs[0], nil
}

// errNoConfigBindsLine is a thread whose line no agent config of its customer binds: the
// customer's to fix, as the bridge's own drop of such a message is.
var errNoConfigBindsLine = errors.New("no agent config of the thread's customer binds its line")

// threadElsewhere hands a message in a thread with handOver to a node of the shard the routing
// policy of the thread's agent (threadConfig) places it in, as an arriving message is handed
// (handedToShard). elsewhere is a message this node does not answer, and taken that node
// answering it. failure, when set, is why it is answered nowhere, such as a geography no shard
// of which took it: the message is left for a later try. A thread no config answers is left
// to the turn, which says so.
func (s *Server) threadElsewhere(ctx context.Context, handOver func(context.Context, string) (*node.ForwardResponse, error),
	thread store.ChannelThread) (elsewhere, taken bool, failure APIError) {
	if s.store == nil || !s.routesByShard(ctx) {
		return false, false, APIError{}
	}
	config, err := s.threadConfig(ctx, thread)
	if errors.Is(err, errNoConfigBindsLine) {
		return false, false, APIError{}
	}
	if err != nil {
		s.logger.Error("could not read the agent config answering a thread", "channel", thread.ChannelID, "error", err)
		return true, false, errPolicyUnread
	}
	place, failure, refused := s.placed(ctx, thread.CustomerID, config.ID, "")
	if refused {
		return true, false, failure
	}
	elsewhere, taken, down := s.handedToShard(ctx, handOver, place, shardWorkMessage)
	if down {
		return true, false, errResidencyDown
	}
	return elsewhere, taken, APIError{}
}

// threadTurnPeerPath is where a channel bridge worker hands a message it wrote into a thread
// channel to a node of the shard the thread is answered in (AnswerQueued). Served by hand and
// named in no spec, as chatInboundPeerPath.
const threadTurnPeerPath = routes.ThreadTurnPeerPath

// threadTurnPeerRequest is a message the bridge wrote into a thread channel, as one node hands
// it to another.
type threadTurnPeerRequest struct {
	ChannelID string                `json:"channel_id"`
	Written   channelbridge.Written `json:"written"`
}

// handThreadTurnToPeer posts a message the bridge wrote into thread to threadTurnPeerPath on the
// node at address.
func (s *Server) handThreadTurnToPeer(ctx context.Context, address string, thread store.ChannelThread, written channelbridge.Written) (*node.ForwardResponse, error) {
	body, err := json.Marshal(threadTurnPeerRequest{ChannelID: thread.ChannelID, Written: written})
	if err != nil {
		return nil, stack.Wrap(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, threadTurnPeerPath, bytes.NewReader(body))
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return s.forwarder.Ask(ctx, address, request, body)
}

// answerThreadTurnForPeer is handThreadTurnToPeer's other end: the message is answered here as
// the bridge's worker would have (AnswerQueued), off the request. Anything not handed over by a
// peer is answered as no such route, because only the deployment's own worker wrote the message.
func (s *Server) answerThreadTurnForPeer(w http.ResponseWriter, r *http.Request) {
	if !node.Forwarded(r.Context()) {
		writeError(w, notFound("the route does not exist"))
		return
	}
	var handed threadTurnPeerRequest
	if json.NewDecoder(r.Body).Decode(&handed) != nil {
		writeError(w, invalidRequest("the router cannot read the thread message"))
		return
	}
	if s.store == nil {
		writeError(w, threadNotFound(handed.ChannelID))
		return
	}
	thread, err := s.store.ChannelThreads.Get(r.Context(), handed.ChannelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		writeError(w, threadNotFound(handed.ChannelID))
		return
	}
	if err != nil {
		s.logger.Error("could not read the thread of a message a peer handed over", "channel", handed.ChannelID, "error", err)
		writeError(w, internalError())
		return
	}
	turn, err := s.AnswerQueued(r.Context(), thread, handed.Written)
	if err != nil {
		s.logger.Error("could not take the turn of a thread's message a peer handed over", "channel", thread.ChannelID, "error", err)
		writeError(w, unavailable("the router cannot answer the thread message now: try again later"))
		return
	}
	if turn != nil {
		go turn()
	}
	w.WriteHeader(http.StatusOK)
}

// threadNotFound is the error for a thread channel that the router does not have.
func threadNotFound(channelID string) APIError {
	return notFound(fmt.Sprintf("the thread with ID %q does not exist", quote.Value(channelID)))
}

// threadSpec is the persistent text session held on a thread channel, as the Router's own.
func threadSpec(config store.AgentConfig, thread store.ChannelThread) session.Spec {
	spec := session.FromConfig(config)
	spec.Text = true
	spec.CallID, spec.STSTarget, spec.Greeting = "", "", ""
	spec.PersistConversation = true
	spec.ConversationID = thread.CID()
	spec.Thread = true
	return spec
}

// threadPerson is the Stream user the person a thread belongs to writes as, when the thread
// is one person's (personalThreads).
func threadPerson(thread store.ChannelThread) (string, bool) {
	person := thread.ThreadKey
	if thread.ConnectorID == "linq" {
		person = thread.ChatPerson
	}
	if personalThreads[thread.ConnectorID] == "" || person == "" {
		return "", false
	}
	return thread.AuthorUserID(person), true
}

// personalThreads are the connectors whose thread can be one person's, so its session schedules
// tasks for the person the thread belongs to (session.Spec.ThreadPerson), and the channel a
// task delivered back to such a thread is recorded as: an SMS or WhatsApp thread's key is the
// person's number (channelbridge.replyTo), so the thread names them. A Linq thread key is the
// chat id, which names nobody, so a Linq thread is one person's only while its latest message
// says the chat is no group, and its person is that message's author (ChatPerson): a group
// chat, or one whose message does not say, schedules nothing. A Slack thread is shared by
// everyone in the channel, so it schedules nothing either.
var personalThreads = map[string]string{"telnyx": "sms", "whatsapp": "whatsapp", "linq": "imessage"}

// heldOnThread is whether a session's conversation is held on a thread channel: a live one
// says so (Spec.Thread), and an ended one's channel has a channel_threads row.
func (s *Server) heldOnThread(ctx context.Context, found session.Found) (bool, error) {
	if found.Live != nil {
		return found.Live.Spec().Thread, nil
	}
	if found.Stored == nil || s.store == nil {
		return false, nil
	}
	_, channel, held := strings.Cut(found.Stored.ConversationID, ":")
	if !held || !strings.HasPrefix(channel, conversation.ThreadChannelPrefix) {
		return false, nil
	}
	thread, err := s.store.ChannelThreads.Get(ctx, channel)
	if errors.Is(err, store.ErrNoChannelThread) {
		return false, nil
	}
	return err == nil && thread.CID() == found.Stored.ConversationID, err
}
