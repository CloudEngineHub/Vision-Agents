// Package channelbridge moves messages between an external thread, such as a Slack thread,
// and the thread channel it is written into in Stream Chat (T57, AI-878; channels.md on
// connectors/planning, «Who moves messages: the channel bridge»).
//
// The inbound half takes the messages a verified provider event carries, links each external
// thread to a thread channel of its own, and writes the message there as the person who sent
// it, without the router's mark, so Router's message hook wakes or starts the session as it does for
// any message written to an agent. The outbound half takes the agent's reply in a linked
// thread channel, which the message hook hands it, and sends it to the same external thread
// through the reply template of the connector's manifest, with the connection's credential.
package channelbridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// configField is the custom field on an agent channel naming the agent config that answers in
// it: api.ConfigField, which the message hook reads to find who answers a plain channel no
// session ran on. A thread channel is answered by the line's current binding instead, so the
// value is the config the thread opened under. The value is the hook's; the bridge cannot
// import the api package, which serves it.
const configField = "agent_config_id"

// agentField is the channel custom field a persistent conversation reads its agent from
// (conversation.ownedBy, support_agent_id).
const agentField = "support_agent_id"

// BridgedField is the custom field the bridge sets, to true, on every person's message it
// writes into a thread channel: the message hook skips a message that has it, since the
// worker hands that message to the agent itself (Answer). Stream Chat keeps a message's custom
// fields and its message.new carries them at the top level of the message, as it does the
// source the agent writes on its own (conversation.SourceField), which the hook reads the same way.
// The field is in the customer's Stream app, where the customer's own clients write custom
// fields too, so its name is this router's own: a customer's plain bridged: true marks nothing.
const BridgedField = "stream_agents_bridged"

// SkipBridgeField is the custom field that Chat's bridge client reads. A message of a bridge
// channel that has it set to true is not sent back to the Router as a staff message. The bridge
// sets it on every message it writes, so a WhatsApp person's own message never comes back to them.
const SkipBridgeField = conversation.SkipBridgeField

// skipBridge is custom with SkipBridgeField set when thread's channel is a bridge channel.
func skipBridge(thread store.ChannelThread, custom map[string]any) map[string]any {
	if thread.ChannelType() == store.BridgeChannelType {
		custom[SkipBridgeField] = true
	}
	return custom
}

// Written is a person's message as the worker wrote it into its thread channel: what the
// agent is handed (Answer).
type Written struct {
	// ID is its Stream message id, which its turn is claimed by.
	ID   string
	Text string
	// Author is the Stream user the person writes as (store.ChannelAuthorUserID).
	Author      string
	Attachments []getstream.Attachment
	// bounced is a message Stream Chat answered with type "error", as a moderation block does:
	// it sends no message.new for one, so the agent is not handed it either.
	bounced bool
}

// Answer hands the agent a message the worker wrote into thread (api.Server.AnswerQueued). It
// claims the message's turn and returns the turn, which the bridge runs off the worker's slot
// on a context of the turn's own, as a reply waits up to minutes; nil is a message whose turn
// was claimed already. An error is the claim failing: the worker tries the message again, and
// Stream Chat refuses the write as already done, so the next attempt claims it.
type Answer func(ctx context.Context, thread store.ChannelThread, message Written) (turn func(), err error)

// threadChannelPrefix starts every thread channel's id: conversation.ThreadChannelPrefix,
// the prefix a persistent conversation may be held on. Never support-, which durable session
// commands own and the message hook ignores (conversation.SessionCommandChannel). With a UUID
// after it the id is within Stream's «max length 64 characters» for a channel id
// (https://getstream.io/chat/docs/go-golang/creating_channels/).
const threadChannelPrefix = conversation.ThreadChannelPrefix

// writeTimeout bounds one attempt of a queued inbound message, off the request path: admitting
// it and writing it into Stream Chat. It is chatlog's writeTimeout for one write, 10 s, for
// three of them in a row (the author, the channel, the message); a keyword's answer, the one
// send an attempt may make instead, takes sendTimeout of it.
const writeTimeout = 30 * time.Second

// sendTimeout bounds sending one reply to the provider: the 10 s the router gives one
// connector request (cmd/router connectorHTTPTimeout), twice, for the transport's one resend
// after a refused credential (core.Transports).
const sendTimeout = 20 * time.Second

// defaultQueueTimeout bounds the transaction that claims and queues a message, which Deliver
// finishes off the request (detached). It is chatlog's writeTimeout for one write, 10 s; the
// provider, which waits a few seconds, may have hung up by then, and its retry finds the
// message queued or unclaimed.
const defaultQueueTimeout = 10 * time.Second

// episodeSources is the episode card source of each connector whose threads get a card in the
// person's omni-channel (T41), and how the contact map keys the author of a message in the
// provider unit. The manifest's channel block does not say what its threads are to the
// contact map, so each channel adds its connector here: slack_bot is Slack (T35), keyed by
// the workspace and the user; linq is iMessage (T36), keyed by the sender's number, so an
// author Linq names by an email address gets no card; telnyx is SMS (T53), keyed by the
// sender's number, with the carriers' keywords (keywords.go); whatsapp is WhatsApp (T51),
// keyed by the sender's number with a +, with the same keywords, which Meta answers none of.
// linq has them too since T62a (AI-921), as internal/channels' iMessage lines do; Linq answers
// none of them itself (keywords.go).
var episodeSources = map[string]episodeSource{
	"slack_bot": {source: store.EpisodeSlack, person: omnichannel.SlackUser},
	"linq":      {source: store.EpisodeIMessage, label: "iMessage", person: byNumber, optOuts: dlc.IMessage, chats: true, oneToOne: LinqOneToOne},
	"telnyx":    {source: store.EpisodeSMS, label: "SMS", person: byNumber, optOuts: dlc.SMS, answered: telnyxAnswered},
	"whatsapp":  {source: store.EpisodeWhatsApp, label: "WhatsApp", person: byWhatsAppNumber, optOuts: dlc.WhatsApp, recipient: whatsAppNumber, window: whatsAppWindow, tap: whatsAppTap},
}

// LinqOneToOne is whether a Linq event's chat is one person's: data.chat.is_group false, as the
// 2026-02-03 payload in linq.yaml's [events] shows it. That page shows the field in its example
// only, so an event that leaves it out, or writes it as anything but a boolean, is taken as a
// group's: a task scheduled there would reach everyone in the chat. internal/channels' iMessage
// lines read their deliveries with it too (linqProvider.Parse).
func LinqOneToOne(raw []byte) bool {
	var event struct {
		Data struct {
			Chat struct {
				IsGroup *bool `json:"is_group"`
			} `json:"chat"`
		} `json:"data"`
	}
	return json.Unmarshal(raw, &event) == nil && event.Data.Chat.IsGroup != nil && !*event.Data.Chat.IsGroup
}

// whatsAppWindow is Meta's customer service window: free text may be sent within 24 hours of
// the person's last message, and only an approved template after it
// (https://developers.facebook.com/docs/whatsapp/cloud-api/guides/send-messages#customer-service-windows),
// internal/channels' whatsappWindow.
const whatsAppWindow = 24 * time.Hour

// episodeSource is one connector's card source and the person its message's author is.
type episodeSource struct {
	source string
	// label names the channel to staff in a notice (notice.go), such as WhatsApp.
	label  string
	person func(providerUnitID, authorID string) (omnichannel.Person, error)
	// optOuts is the opt-out channel (dlc.OptOutChannels) whose carrier keywords the bridge
	// answers before the agent and whose opted-out people it neither hands to the agent nor
	// replies to (keywords.go). Empty for a connector whose messages carry no such keywords.
	optOuts string
	// answered is whether the provider answered a keyword itself, read from the raw event, so
	// the bridge records it without answering it again (keywords.go). Nil is never.
	answered func(raw []byte) bool
	// recipient is the opt-out recipient an author id, or the thread key a reply goes to, is:
	// the number in E.164, the shape the opt-out API names (api.OptOut, «The number, in
	// E.164»). Nil is the id as the provider wrote it.
	recipient func(id string) string
	// chats is a thread key that is a chat, not the person a reply reaches: a Linq chat id
	// (linq.yaml). Its replies reach the person who started the thread (replyTo) and everyone
	// else in the chat, its members as far as their messages show them
	// (store.ChannelThreadMembers.Insert), so one of them who opted out silences it (refusesReply).
	chats bool
	// oneToOne is whether a chat's raw event says the chat is one person's, not a group, so the
	// thread records its author as the chat's person (store.ChannelThreads.SetChatPerson). Nil is
	// never.
	oneToOne func(raw []byte) bool
	// window is how long after the person's last message the provider takes free text, when
	// it limits that; zero is no limit. A manifest whose reply has an after_window template
	// still reaches the person past it (Reachable).
	window time.Duration
	// tap is whether a message is a tap on a button, read from its raw event. The only keyword a tap
	// can be is an opt-out (keywordsOf). A connector with no tap func has no taps, so none of its
	// messages is read as one.
	tap func(message core.InboundMessage) bool
}

// recipientOf is the opt-out recipient an author id or a thread key is.
func (source episodeSource) recipientOf(id string) string {
	if source.recipient == nil {
		return id
	}
	return source.recipient(id)
}

// byNumber is the person an author's E.164 number is to the contact map.
func byNumber(_, author string) (omnichannel.Person, error) {
	return omnichannel.Phone(author)
}

// whatsAppNumber is a WhatsApp author's number in E.164. Meta writes messages[].from as the
// digits of the international number with no + («"from": "16505551234"»,
// https://developers.facebook.com/docs/whatsapp/cloud-api/webhooks/payload-examples, opened
// October 8, 2026), the rule internal/channels' e164 follows too.
func whatsAppNumber(from string) string {
	return "+" + from
}

// byWhatsAppNumber is the person a WhatsApp author's number is to the contact map.
func byWhatsAppNumber(_, author string) (omnichannel.Person, error) {
	return omnichannel.Phone(whatsAppNumber(author))
}

// Options configures a Bridge.
type Options struct {
	Store *store.Store
	// Stream is how the thread channels are written, in the Stream app each provider app is
	// pinned to.
	Stream *streamapp.Clients
	// Schemes are the registry's, by name: the one a connection names applies its credential
	// to a reply.
	Schemes map[string]core.Scheme
	// Transports builds each connection's outbound client, through which every reply leaves.
	Transports *core.Transports
	// Resolver is told when the provider refuses a reply's credential in an answer the
	// transport does not read, such as Slack's HTTP 200 invalid_auth.
	Resolver core.Resolver
	// RetryBackoff is how long to wait before each send of a reply again after one that
	// failed for a reason a later send can get past. Nil is defaultRetryBackoff.
	RetryBackoff []time.Duration
	// Gate is the sandbox and opt-out gate every text passes (dlc.Gate). A message on a
	// texting connector, one whose episode source names an opt-out channel, passes it before
	// it reaches the agent, and each reply before it is sent, as on internal/channels' lines
	// (T62a, AI-921). Nil lets everything through, as a nil *dlc.Gate does.
	Gate *dlc.Gate
	// InboundRetries are the waits before each write again of a queued inbound message whose
	// write failed (Start). Nil is defaultInboundRetries.
	InboundRetries []time.Duration
	// InboundPoll is the shortest wait between looks for queued inbound messages while some are
	// queued. Zero is defaultInboundPoll. Tests shorten it.
	InboundPoll time.Duration
	// QueueTimeout bounds the transaction that claims and queues a message, which Deliver
	// finishes off the request (detached). Zero is defaultQueueTimeout. Tests shorten it.
	QueueTimeout time.Duration
	// ConfirmTimeout bounds all the confirmations Deliver sends for one delivery (confirmDropped). Zero is
	// sendTimeout. Tests shorten it.
	ConfirmTimeout time.Duration
	// DownloadTimeout bounds downloading one message's photos (download). Zero is
	// downloadTimeout. Tests shorten it.
	DownloadTimeout time.Duration
	// Unhandled queues a delivery for the customer's event destinations of unhandled events
	// (eventforward.Forwarder.Unhandled), for a queued message the worker gave up. Nil
	// forwards nothing.
	Unhandled publish.Enqueuer[eventforward.Event]
	// Tasks enqueues outbound reply deliveries on the shared async runtime. When nil,
	// Reply falls back to an untracked local goroutine (legacy tests).
	Tasks tasks.Manager
	// ChatBridge is set when the deployment is bridged to Chat (chat.bridge_callers, on every
	// process, also one that serves no ChatBridge itself). Only then are
	// WhatsApp statuses read, notices written into thread channels for staff, and the bridge's
	// rows pruned. Without it the bridge behaves as it did before ChatBridge.
	ChatBridge bool
	Logger     *slog.Logger
}

// defaultRetryBackoff is a choice, not a vendor's figure: three more sends within about 45 s,
// spaced so a provider that answered 5xx or 429 has time to recover. Slack posts «1 message
// per second to a specific channel» (https://docs.slack.dev/reference/methods/chat.postMessage),
// which the first wait already respects. Retry-After is not read yet.
var defaultRetryBackoff = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// Bridge is the channel bridge. Its writes into Stream Chat and its replies run off the
// request that brought them, so Close waits for the ones in flight.
type Bridge struct {
	store      *store.Store
	stream     *streamapp.Clients
	schemes    map[string]core.Scheme
	transports *core.Transports
	resolver   core.Resolver
	// cards writes the episode card of a thread's first message into the person's
	// omni-channel.
	cards *omnichannel.Cards
	// retries are the waits before each send of a reply again (Options.RetryBackoff).
	retries []time.Duration
	gate    *dlc.Gate
	tasks   tasks.Manager
	logger  *slog.Logger
	// chatBridge is Options.ChatBridge.
	chatBridge bool

	// inboundRetries, inboundPoll and unanswered are the worker's (Options).
	inboundRetries []time.Duration
	inboundPoll    time.Duration
	unanswered     publish.Enqueuer[eventforward.Event]
	// answer hands the agent each message the worker writes (Start).
	answer Answer
	// queueTimeout bounds the claim and queue transaction Deliver finishes off the request
	// (Options).
	queueTimeout time.Duration
	// confirmTimeout bounds all the confirmations of one delivery (confirmDropped).
	confirmTimeout time.Duration
	// downloadTimeout bounds downloading one message's photos (Options).
	downloadTimeout time.Duration
	// kick wakes the worker: a message was queued, or a slot freed.
	kick chan struct{}
	// slots holds one token for each queued message being written.
	slots chan struct{}
	// pruned is when the worker last deleted the rows past their keep.
	pruned time.Time
	// ctx ends the worker on Close.
	ctx    context.Context
	cancel context.CancelFunc

	working sync.WaitGroup
	// replying counts the replies Reply sends on goroutines of their own (Replying).
	replying atomic.Int32
	// turning counts the turns the worker handed the agent that have not ended (Running).
	turning atomic.Int32
	mu      sync.Mutex
	// held are the replies callers send themselves (Hold), by the command they answer.
	held map[string]chan conversation.FinishedReply
	// templateCache holds the WhatsApp templates read from Meta for a few minutes, so a session and
	// the sends after it do not each read them again.
	templateCache *templateCache
}

// New validates the options and returns a Bridge.
func New(options Options) (*Bridge, error) {
	if options.Store == nil || options.Stream == nil || options.Transports == nil || options.Resolver == nil {
		return nil, stack.Wrap(errors.New("channelbridge: a store, Stream clients, transports and a resolver are required"))
	}
	retries := options.RetryBackoff
	if retries == nil {
		retries = defaultRetryBackoff
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	inboundRetries := options.InboundRetries
	if inboundRetries == nil {
		inboundRetries = defaultInboundRetries
	}
	inboundPoll := options.InboundPoll
	if inboundPoll <= 0 {
		inboundPoll = defaultInboundPoll
	}
	queueTimeout := options.QueueTimeout
	if queueTimeout <= 0 {
		queueTimeout = defaultQueueTimeout
	}
	confirmTimeout := options.ConfirmTimeout
	if confirmTimeout <= 0 {
		confirmTimeout = sendTimeout
	}
	downloading := options.DownloadTimeout
	if downloading <= 0 {
		downloading = downloadTimeout
	}
	cards, err := omnichannel.New(omnichannel.Options{Store: options.Store, Stream: options.Stream})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Bridge{
		store:      options.Store,
		stream:     options.Stream,
		schemes:    options.Schemes,
		transports: options.Transports,
		resolver:   options.Resolver,
		cards:      cards,
		retries:    retries,
		gate:       options.Gate,
		tasks:      options.Tasks,
		chatBridge: options.ChatBridge,
		logger:     logger,
		held:       map[string]chan conversation.FinishedReply{},

		templateCache: newTemplateCache(),

		inboundRetries:  inboundRetries,
		inboundPoll:     inboundPoll,
		unanswered:      options.Unhandled,
		queueTimeout:    queueTimeout,
		confirmTimeout:  confirmTimeout,
		downloadTimeout: downloading,
		kick:            make(chan struct{}, 1),
		slots:           make(chan struct{}, inboundInFlight),
		ctx:             ctx,
		cancel:          cancel,
	}, nil
}

// Close stops the worker (Start) and waits for the writes and replies in flight, not for the
// turns the writes handed the agent. A reply handed over after it is still sent.
func (b *Bridge) Close() {
	b.cancel()
	b.working.Wait()
}

// Deliver takes the messages one verified event of a provider app carried. For each it finds
// the app's connection of the provider unit and the agent that answers there, links the
// external thread to its thread channel, and claims and queues the message by the provider's
// id for it in one transaction (store.ChannelInbounds.Accept), so a retried delivery is dropped
// and a claimed message is never left without its row. A worker on any router admits and
// writes it into Stream Chat with its episode card (Start), off the request: a provider waits
// a few seconds at most (Slack: «respond ... within three seconds»,
// https://docs.slack.dev/apis/events-api/), and a queued message outlives the router.
//
// app is the provider app the event's route named, the zero record on a connector's own
// route, whose events name no customer. A message nobody can be found to answer is logged
// and dropped, since delivering it again finds nobody either. An error is the store failing,
// for the endpoint to answer 500, so the provider delivers again.
//
// answered is whether an agent answers at least one of the messages, now or already for a
// delivery the provider retried. When it is false the bridge handled none of them, and the
// events route hands the delivery to the customer's event destinations that take what the
// router does not handle (internal/eventforward, T46). A message the worker gives up after the
// ack reaches no agent after all, so unanswered, when not nil, is stored with each message
// and the worker forwards it then, for those destinations to have it (AI-924). Its body is
// the message's Raw; its customer and connector are the thread's.
//
// A message that starts its thread takes the replies that waited for its link (take), which are
// queued after it, in the same transaction, so a failure leaves them waiting for the provider's
// retry. They are queued with no forward: each came in a delivery of its own, which no agent
// answered then, so those destinations got that delivery when it arrived (AI-1001). This
// delivery is not the one that carries them.
//
// unread holds the messages of the event that the manifest does not read (core.VerifiedEvent.Unread). The person still
// wrote each of them. take also drops some messages for their kind, such as a tap on a line that reads no taps. Deliver
// records the opt-out of each dropped tap that opts out (optOutDropped), then the window of all these messages in
// one statement (markInbound), after every message is taken. It waits because Meta batches several people into one
// delivery, and a store failure on one person's record must not stop another person's message from being queued. The
// error then reaches the endpoint, so the provider delivers the event again. Last, Deliver sends the person behind each
// tap it opted out the confirmation a typed STOP gets (confirmDropped). The provider waits for that send.
func (b *Bridge) Deliver(ctx context.Context, app store.ConnectorOAuthClient, messages, unread []core.InboundMessage, unanswered *eventforward.Event) (answered bool, err error) {
	var forward *store.ChannelInboundForward
	if unanswered != nil {
		forward = &store.ChannelInboundForward{ID: unanswered.ID, Headers: unanswered.Headers}
		if !unanswered.HeadersUntil.IsZero() {
			forward.HeadersUntil = &unanswered.HeadersUntil
		}
	}
	var dropped []droppedMessage
	for _, message := range messages {
		thread, config, waiting, droppedOn, err := b.take(ctx, app, &message)
		if err != nil {
			return false, err
		}
		if droppedOn != nil {
			dropped = append(dropped, droppedMessage{message: message, connection: *droppedOn})
		}
		// take links a thread only for a message an agent answers.
		if thread.ChannelID == "" {
			continue
		}
		answered = true
		b.logger.Info("accepted an inbound message", "connector", message.ConnectorID, "provider_app", app.ProviderAppID,
			"app_id", thread.CustomerID, "config", config.ID, "channel", thread.ChannelID)
		var waited func(core.InboundMessage) (store.ChannelInbound, bool, error)
		if waiting != nil {
			waited = func(reply core.InboundMessage) (store.ChannelInbound, bool, error) {
				reply, read, err := waiting(reply)
				return inboundRow(thread, config, reply, nil), read, err
			}
		}
		// Off the request, so a provider that hangs up meanwhile leaves the message queued, or
		// unclaimed, never claimed with no row.
		accepting, cancel := b.detached(ctx)
		fresh, err := b.store.ChannelInbounds.Accept(accepting, inboundRow(thread, config, message, forward), waited)
		cancel()
		if err != nil {
			return false, err
		}
		if !fresh {
			b.logger.Info("dropped a retried inbound message", "connector", message.ConnectorID, "provider_app", app.ProviderAppID,
				"app_id", app.CustomerID, "connection", thread.ConnectionID, "config", config.ID, "channel", thread.ChannelID)
		} else {
			b.logger.Info("queued an inbound message", "connector", message.ConnectorID, "provider_app", app.ProviderAppID,
				"app_id", thread.CustomerID, "config", config.ID, "channel", thread.ChannelID)
			// Why: staff send to a WhatsApp thread on their own; a STOP the worker reaches only
			// after the webhook is answered lets a staff message sent meanwhile go out. The
			// worker records it again (keyword), which keeps the first, and answers it.
			if stop, _, _ := keywordsOf(message); stop && message.ConnectorID == store.WhatsAppConnector {
				recording, cancel := b.detached(ctx)
				err := b.store.OptOuts.Insert(recording, episodeSources[message.ConnectorID].optOut(thread.CustomerID, message.AuthorID))
				cancel()
				if err != nil {
					return false, err
				}
			}
		}
		b.wake()
	}
	stopped, err := b.optOutDropped(ctx, app, dropped)
	if err == nil {
		// slices.Clone keeps the dropped messages out of the caller's slice, since append could write into its
		// spare capacity.
		inbound := slices.Clone(unread)
		for _, drop := range dropped {
			inbound = append(inbound, drop.message)
		}
		err = b.markInbound(ctx, app, inbound)
	}
	// Each tap claimed above is confirmed before an error is returned, because Meta's retry finds the tap claimed
	// and confirms nothing.
	b.confirmDropped(ctx, stopped)
	if err != nil {
		return false, err
	}
	return answered, nil
}

// markInbound records that the person wrote on the thread of each message no agent answers: the
// ones the manifest does not read (core.VerifiedEvent.Unread) and the ones take drops. Meta's
// customer service window opens again on any message the person sends («When a WhatsApp user
// messages you or calls you, a 24-hour timer called a customer service window starts»,
// https://developers.facebook.com/documentation/business-messaging/whatsapp/messages/send-messages),
// so after a voice note the agent's next reply is inside the window. Only a connector with a
// window keeps the time, and only on a thread that already exists.
func (b *Bridge) markInbound(ctx context.Context, app store.ConnectorOAuthClient, messages []core.InboundMessage) error {
	// A zero provider app, a connector's own route, names no customer whose threads to move, as take drops it.
	if app.CustomerID == "" {
		return nil
	}
	var threads []store.ChannelThreadKey
	for _, message := range messages {
		if episodeSources[message.ConnectorID].window != 0 {
			threads = append(threads, store.ChannelThreadKey{ConnectorID: message.ConnectorID, ProviderUnitID: message.ProviderUnitID, ThreadKey: message.ThreadKey})
		}
	}
	// Meta batches up to 1000 updates in one delivery, so the threads go in one statement.
	if len(threads) == 0 {
		return nil
	}
	return b.store.ChannelThreads.MarkInbound(ctx, app.CustomerID, threads)
}

// inboundRow is the queue row of a message in thread, due now.
func inboundRow(thread store.ChannelThread, config store.AgentConfig, message core.InboundMessage, forward *store.ChannelInboundForward) store.ChannelInbound {
	return store.ChannelInbound{
		ChannelID: thread.ChannelID, ProviderMessageID: message.ProviderMessageID, CustomerID: thread.CustomerID,
		ConnectorID: message.ConnectorID, ProviderUnitID: message.ProviderUnitID, ThreadKey: message.ThreadKey,
		ConfigID: config.ID, ConfigName: config.Name, AuthorID: message.AuthorID, Text: message.Text,
		Media: message.Media, Raw: message.Raw, Forward: forward,
	}
}

// admit runs the steps a queued message passes before it is written into its thread channel: it
// records the chat's person and member, answers a keyword, and asks the sandbox gate. admitted is
// true when the message is written for an agent to answer. quiet is true when it is written for
// staff to read and no agent answers it. On WhatsApp that is a keyword, or a message from a person
// who opted out. Chat staff read the thread channel, and an opt-out stops what the router sends to
// the person, not what the person sends.
//
// admit reads only the queued row and the row's thread channel, never the chat person the thread
// arrives with (store.ChannelThread brings the stored one), so a second attempt of the row decides
// as the first did. The chat's person it records is thread's too, which the worker hands the agent
// (Answer): the person a thread's tools serve. A store that fails is the attempt failing: the
// worker tries the row again after its next wait, and a second run leaves each earlier step as it
// is.
func (b *Bridge) admit(ctx context.Context, thread *store.ChannelThread, queued store.ChannelInbound) (admitted, quiet bool, err error) {
	message := queued.Message()
	// Only for a claimed message, so a retried delivery of an older message, such as a 1:1 one
	// after the chat became a group, does not name the chat's person again.
	if source := episodeSources[message.ConnectorID]; source.oneToOne != nil {
		// The latest message decides, not the person the thread arrives with.
		thread.ChatPerson = ""
		if source.oneToOne(message.Raw) {
			thread.ChatPerson = message.AuthorID
		}
		if err := b.store.ChannelThreads.SetChatPerson(ctx, thread.ChannelID, thread.ChatPerson); err != nil {
			return false, false, err
		}
	}
	// Before the keywords, so a person who opted out silences the chat with their STOP and with
	// any message after it (refusesReply). Every author counts, whatever data.chat.is_group
	// says: a reply reaches whoever is in the chat.
	if source := episodeSources[message.ConnectorID]; source.chats {
		if err := b.store.ChannelThreadMembers.Insert(ctx, thread.ChannelID, source.recipientOf(message.AuthorID)); err != nil {
			return false, false, err
		}
	}
	// Before the episode, so a keyword opens no card.
	handled, err := b.keyword(ctx, *thread, queued)
	if err != nil || handled {
		return false, err == nil && message.ConnectorID == store.WhatsAppConnector, err
	}
	// After the keywords, which reach a person whatever the sandbox says; before the
	// episode, so a message the gate holds back opens no card and reaches no agent.
	source := episodeSources[message.ConnectorID]
	to := source.recipientOf(message.AuthorID)
	admitted, err = b.allowed(ctx, thread.CustomerID, message.ConnectorID, to)
	if err != nil || admitted || message.ConnectorID != store.WhatsAppConnector {
		return admitted, false, err
	}
	// Why: Deliver records a STOP before it answers the webhook, so a STOP that races this message
	// can land between keyword's check and the gate's check. The message is still the person's, so
	// it is written quietly, as keyword writes it.
	optedOut, err := b.store.OptOuts.OptedOut(ctx, thread.CustomerID, to, source.optOuts)
	return false, optedOut && err == nil, err
}

// Reply sends an agent's finished reply in a thread channel to its external thread. The
// persistent conversation holding the channel calls it once the final text is stored
// (conversation.Service.OnFinishedReply), the one place a reply leaves. It claims the reply
// by its Stream Chat id first, so a reply written, and so told, again is sent once. A send
// that fails for a reason a later one can get past (no answer, a 5xx, a 429) is sent again
// after each of the bridge's retry backoffs. A reply not sent, after those or after a
// refusal, is unclaimed again, so a later hand-off of it sends it (AI-990 F28). A send that
// fails otherwise, such as a 2xx answer the bridge cannot read, keeps the claim: the provider
// may have posted it. It runs off the caller, which is the conversation's writer; a reply it
// cannot send is logged.
func (b *Bridge) Reply(reply conversation.FinishedReply) {
	b.mu.Lock()
	held, holding := b.held[reply.CommandID]
	delete(b.held, reply.CommandID)
	b.mu.Unlock()
	if holding {
		held <- reply
		return
	}
	if b.tasks != nil {
		task := bridgetasks.SendReply{
			Customer:  reply.Customer,
			CID:       reply.CID,
			MessageID: reply.MessageID,
			CommandID: reply.CommandID,
			Text:      reply.Text,
			Files:     reply.Files,
		}
		var opts []tasks.Option
		if reply.MessageID != "" {
			opts = append(opts, tasks.WithTaskID("channelbridge:reply:"+reply.MessageID))
		}
		_, err := b.tasks.Publish(context.Background(), task, opts...)
		if err == nil || errors.Is(err, tasks.ErrTaskIDConflict) || errors.Is(err, tasks.ErrDuplicateTask) {
			return
		}
		b.logger.Warn("could not enqueue channelbridge reply; falling back inline", "conversation", reply.CID, "error", err)
	}
	b.working.Add(1)
	b.replying.Add(1)
	go func() {
		defer b.working.Done()
		defer b.replying.Add(-1)
		// A reply that is refused on purpose is not a failure to log: the person opted out
		// (refusesReply), the window is closed, or the thread is gone.
		if err := b.reply(context.Background(), reply); err != nil && !heldBack(err) {
			b.logger.Error("could not send a reply to its external thread", "conversation", reply.CID, "error", err)
		}
	}()
}

// SendAsyncReply handles the channelbridge:send_reply task. A reply held back on purpose ends the
// task without an error, and one the provider refused or one whose claim is still held is never
// retried (taskOutcome).
func (b *Bridge) SendAsyncReply(ctx context.Context, reply conversation.FinishedReply) error {
	return taskOutcome(b.reply(ctx, reply))
}

// Replying is how many replies Reply is still sending. A test waits until it is zero, so no
// reply of one test reaches the provider of the next (api's RouterSuite.turnsEnded).
func (b *Bridge) Replying() int {
	return int(b.replying.Load())
}

// Hold hands the reply that answers commandID to the caller instead of sending it, so the
// caller sends it (Send) and learns whether it went out, as a scheduled task's delivery
// records. release stops holding it.
func (b *Bridge) Hold(commandID string) (replies <-chan conversation.FinishedReply, release func()) {
	held := make(chan conversation.FinishedReply, 1)
	b.mu.Lock()
	b.held[commandID] = held
	b.mu.Unlock()
	return held, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.held[commandID] == held {
			delete(b.held, commandID)
		}
	}
}

// Send sends a reply the way Reply does, but in the caller instead of in the background, and
// returns the reason when it did not go out. The reasons are ErrOptedOut, ErrHeldBack,
// dlc.ErrUnpaid, ErrOutsideWindow, store.ErrNoChannelThread, a refusal from the provider, or a
// store failure. It returns nil when the reply was sent already.
func (b *Bridge) Send(reply conversation.FinishedReply) error {
	return b.reply(context.Background(), reply)
}

// reply finds the thread a finished reply is in, claims it, and sends it, again on a failure
// a later send can get past.
func (b *Bridge) reply(parent context.Context, reply conversation.FinishedReply) error {
	ctx, cancel := context.WithTimeout(parent, sendTimeout)
	defer cancel()
	_, channelID, _ := strings.Cut(reply.CID, ":")
	thread, err := b.store.ChannelThreads.Get(ctx, channelID)
	if err != nil {
		return err
	}
	if thread.CustomerID != reply.Customer {
		return stack.Wrap(fmt.Errorf("channelbridge: %s is another customer's thread channel", reply.CID))
	}
	text := withFiles(reply.Text, reply.Files)
	return b.outbound(parent, thread, reply.MessageID, func(ctx context.Context, out outlet) error {
		return b.send(ctx, thread, out, text)
	})
}

// outbound sends one message to a thread's external thread with send, which posts it through out.
// It holds the message back when the person opted out (refusesReply) or the reply window is closed.
// It claims the message by its Stream Chat id, so a message handed over again is sent once, and it
// sends again after a failure that a later send can get past. A message that was not sent is
// unclaimed again. A message the provider answered with a 2xx the bridge cannot read keeps the
// claim, since the provider may have posted it.
func (b *Bridge) outbound(parent context.Context, thread store.ChannelThread, messageID string, send func(context.Context, outlet) error) error {
	ctx, cancel := context.WithTimeout(parent, sendTimeout)
	defer cancel()
	// Nothing follows an opt-out's confirmation (keywords.go), not even a reply the agent
	// was writing when the person texted STOP; nor a reply past the sandbox's daily limit.
	if err := b.refusesReply(ctx, thread); err != nil {
		refusedReply(err)
		b.announceRefusal(ctx, thread, err)
		// The gate logs the other refusals where it finds them.
		if errors.Is(err, ErrOptedOut) {
			b.logger.Info("dropped a reply to a thread whose person opted out", "connector", thread.ConnectorID,
				"app_id", thread.CustomerID, "connection", thread.ConnectionID, "channel", thread.ChannelID)
		}
		return err
	}
	out, err := b.connectionOf(ctx, thread)
	if err != nil {
		return err
	}
	// Meta refuses free text past WhatsApp's 24-hour window with error 131047
	// (https://developers.facebook.com/documentation/business-messaging/whatsapp/support/error-codes),
	// so the reply is not sent. Only a template reaches the person then (SendTemplate).
	if windowClosed(thread, out.resolved) {
		b.logger.Info("dropped a reply past the reply window of its thread", "connector", thread.ConnectorID,
			"app_id", thread.CustomerID, "connection", thread.ConnectionID, "channel", thread.ChannelID)
		refusedReply(ErrOutsideWindow)
		b.announceRefusal(ctx, thread, ErrOutsideWindow)
		return stack.Wrap(ErrOutsideWindow)
	}
	// An existing claim means another send is under way or done, so this one counts as sent.
	// shortcut: a router can stall past its 6-minute outbox lease (a send is bounded at about 2).
	// If the next drain then finds the claim and the stalled send fails, staff get no notice; hand
	// the event to the claim's owner if stalled routers are ever seen.
	fresh, err := b.store.ChannelThreadMessages.Claim(ctx, thread.ChannelID, store.ClaimReply, messageID)
	if err != nil || !fresh {
		return err
	}
	for attempt := 0; ; attempt++ {
		sending, done := context.WithTimeout(parent, sendTimeout)
		err = send(sending, out)
		done()
		if err == nil {
			b.sent(thread)
			return nil
		}
		var unread unreadAnswer
		if errors.As(err, &unread) {
			// The provider may have posted it, so the claim stays and no later hand-off posts it
			// twice. Reply logs it.
			return claimKept{err: err, posted: true}
		}
		var again retryable
		if !errors.As(err, &again) {
			// Refused, or failed before its request left: nothing was posted.
			break
		}
		if attempt == len(b.retries) {
			break
		}
		timer := time.NewTimer(b.retries[attempt])
		select {
		case <-parent.Done():
			timer.Stop()
			err = parent.Err()
		case <-timer.C:
		}
		if parent.Err() != nil {
			break
		}
		// Nor after a STOP that came in during the wait, or the limit another reply reached.
		checking, done := context.WithTimeout(parent, sendTimeout)
		err = b.refusesReply(checking, thread)
		done()
		if err != nil {
			break
		}
	}
	// Not sent, so not claimed: whoever hands it over next sends it.
	releasing, done := context.WithTimeout(context.WithoutCancel(parent), sendTimeout)
	defer done()
	if released := b.store.ChannelThreadMessages.ReleaseReply(releasing, thread.ChannelID, messageID); released != nil {
		return claimKept{err: errors.Join(err, released)}
	}
	return err
}

// claimKept is a failed send that still holds its claim, so a retry would skip the message and
// count it sent. posted is true when the provider may have posted the message, and false when
// releasing the claim failed.
type claimKept struct {
	err    error
	posted bool
}

func (k claimKept) Error() string { return k.err.Error() }
func (k claimKept) Unwrap() error { return k.err }

// unreadAnswer is a send the provider answered with a 2xx the bridge cannot read: it may have
// posted the message.
type unreadAnswer struct{ err error }

func (u unreadAnswer) Error() string { return u.err.Error() }
func (u unreadAnswer) Unwrap() error { return u.err }

// refusal is a send the provider answered and did not take: a non-2xx answer other than a 5xx
// or a 429, or a 2xx whose body says it refused the reply (ReplyRule.Accepted). It posted
// nothing, so the reply is unclaimed for a later hand-off to send.
type refusal struct{ err error }

func (r refusal) Error() string { return r.err.Error() }
func (r refusal) Unwrap() error { return r.err }

// retryable is a send that failed for a reason a later send can get past: no answer, a 5xx or
// a 429 (RFC 9110 sections 15.6 and 6585 section 4), or an answer the scheme classifies as
// transient or rate limited.
type retryable struct{ err error }

func (r retryable) Error() string { return r.err.Error() }
func (r retryable) Unwrap() error { return r.err }

// take finds who a message is for, links its thread channel, and leaves the mention of the
// connection's account out of the message's text (MessageRule.WithoutMention). thread is the
// zero one for a message nobody answers. waiting, for a message that starts its thread, reads
// a reply that waited for the link (wait) as take reads this message, so its mention is left
// out too; read is false for a reply the connection's revision does not read, which is
// dropped. It is nil for any other message. dropped is the connection of a message that no agent
// answers because of its kind: one its connection's revision does not read, or one the connection
// lacks an input for. It is nil for any other message. take writes nothing for a dropped message.
// Deliver records the window of all of them at once, after every message is taken, and uses this
// connection to confirm a dropped tap that opts out.
func (b *Bridge) take(ctx context.Context, app store.ConnectorOAuthClient, message *core.InboundMessage) (thread store.ChannelThread, config store.AgentConfig, waiting func(core.InboundMessage) (reply core.InboundMessage, read bool, err error), dropped *store.ConnectorConnection, err error) {
	if app.CustomerID == "" || message.ProviderUnitID == "" {
		b.logger.Info("dropped an inbound message that names no provider app or no provider unit",
			"connector", message.ConnectorID)
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, nil
	}
	connection, err := b.store.AppConnectionByAccount(ctx, app.CustomerID, message.ConnectorID, message.ProviderUnitID)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		b.logger.Info("dropped an inbound message: the provider app has no connection of its provider unit",
			"connector", message.ConnectorID, "app_id", app.CustomerID, "provider_unit", message.ProviderUnitID)
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, nil
	}
	if err != nil {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	configs, err := b.store.AgentConfigsBindingConnection(ctx, app.CustomerID, connection.ID)
	if err != nil {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	if len(configs) == 0 {
		// None answers a thread nobody bound: the customer's agent configs to fix. A test copy
		// is not listed, so it never answers (AI-1049).
		b.logger.Warn("dropped an inbound message: one agent config must bind the connection it came in on",
			"connector", message.ConnectorID, "app_id", app.CustomerID, "connection", connection.ID, "configs", len(configs))
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, nil
	}
	if len(configs) > 1 {
		// Two agents answering one thread would talk over each other, so the oldest answers: the
		// connection's owner. A save no longer lets a second live config bind it
		// (store.ChannelConnectionTakenError), so only configs that shared it before that rule
		// get here, and the others are named for the customer to unbind (AI-1049).
		others := make([]string, 0, len(configs)-1)
		for _, other := range configs[1:] {
			others = append(others, other.ID)
		}
		b.logger.Warn("more than one agent config binds the connection a message came in on: the oldest answers",
			"connector", message.ConnectorID, "app_id", app.CustomerID, "connection", connection.ID,
			"config", configs[0].ID, "not_answering", others)
	}
	definition, err := b.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
	if err != nil {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	read, rule, err := b.read(connection, definition, *message)
	if errors.Is(err, errNotRead) {
		// The events route reads with the latest revision, so it can accept a message that this
		// connection's older revision does not read, such as WhatsApp's photo with a caption
		// (revision 2, AI-2133) on a connection still on revision 1. Delivering it again finds the
		// same revision, so we drop it instead of answering 500. A kind the revision does not read
		// at all is normal traffic until the connection moves to the latest revision, so we log it
		// at info. A revision that reads the message with another thread key or id is a warn.
		level := slog.LevelWarn
		if errors.Is(err, errUnreadKind) {
			level = slog.LevelInfo
		}
		b.logger.Log(ctx, level, "dropped an inbound message the revision of its connection does not read",
			"connector", message.ConnectorID, "app_id", app.CustomerID, "connection", connection.ID,
			"revision", connection.DefinitionRevision)
		return store.ChannelThread{}, store.AgentConfig{}, nil, &connection, nil
	}
	if err != nil {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	// A connection without an input the message's kind requires does not take it, so it goes to
	// the customer's destinations of unhandled events. Example: on a WhatsApp line without a
	// waba_id, a tap on a template's button answers a template the customer's own backend sent,
	// which the agent never saw.
	if !read.TakenBy(connection.Inputs) {
		b.logger.Info("dropped an inbound message of a kind its connection lacks an input for",
			"connector", message.ConnectorID, "app_id", app.CustomerID, "connection", connection.ID, "input", read.Requires)
		return store.ChannelThread{}, store.AgentConfig{}, nil, &connection, nil
	}
	// A message that does not speak to the connection's own account, such as one in a Slack
	// channel that does not mention the bot, starts no thread: it is answered only on a
	// thread a message that did linked before (AI-989).
	if !rule.Addresses(read, connection.Metadata) {
		linked, err := b.store.ChannelThreads.Linked(ctx, app.CustomerID, message.ConnectorID, message.ProviderUnitID, message.ThreadKey)
		if err == nil && !linked && !startsThread(read) {
			linked, err = b.wait(ctx, app.CustomerID, *message)
		}
		if err != nil {
			return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
		}
		if !linked {
			// waiting is a reply kept for a message that links its thread to take (wait).
			b.logger.Info("dropped an inbound message that is not addressed to the connection on a thread nobody linked",
				"connector", message.ConnectorID, "provider_app", app.ProviderAppID, "app_id", app.CustomerID,
				"connection", connection.ID, "config", configs[0].ID, "waiting", !startsThread(read))
			return store.ChannelThread{}, store.AgentConfig{}, nil, nil, nil
		}
	}
	message.Text = rule.WithoutMention(read.Text, connection.Metadata)
	message.Media = read.Media
	thread = store.ChannelThread{
		ChannelID:      threadChannelPrefix + uuid.NewString(),
		CustomerID:     app.CustomerID,
		ConnectorID:    message.ConnectorID,
		ProviderUnitID: message.ProviderUnitID,
		ThreadKey:      message.ThreadKey,
		ConnectionID:   connection.ID,
		ThreadParts:    read.ThreadParts,
		StreamAppPK:    app.StreamAppPK,
	}
	// Why: only ChatBridge sends staff events of a bridge channel, nothing here creates that
	// channel type, and Chat turns ChatBridge on per app (chat.bridge_router_grpc), so a
	// deployment without it, or an app without the type, keeps new WhatsApp threads in agent
	// channels.
	// A thread linked already keeps its channel's type (Link), so Stream is asked only for a new
	// one: a Stream outage then holds back no message of a thread linked before.
	key := store.ChannelThreadKey{ConnectorID: thread.ConnectorID, ProviderUnitID: thread.ProviderUnitID, ThreadKey: thread.ThreadKey}
	existing, err := b.store.ChannelThreads.GetByKey(ctx, thread.CustomerID, key)
	if err != nil && !errors.Is(err, store.ErrNoChannelThread) {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	linked := err == nil && existing.ClosedAt.IsZero()
	bridged := false
	if !linked {
		if bridged, err = b.bridgesApp(ctx, thread); err != nil {
			return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
		}
	}
	switch {
	case linked:
		// Its own type, also for a new row should the thread close before Link.
		thread.Type = existing.ChannelType()
	case !bridged:
		thread.Type = streamapp.AgentChannelType
	}
	_, err = b.store.ChannelThreads.Link(ctx, &thread)
	if err != nil {
		return store.ChannelThread{}, store.AgentConfig{}, nil, nil, err
	}
	// Every reply in a thread comes after the message that started it, so the replies that
	// waited for that message are all to be answered. A link made by a reply, such as a
	// mention in a thread of people, leaves them waiting until they are dropped: some came
	// before the bot was spoken to, which it does not read (AI-989). The message takes them
	// whether or not it made the link now and whether or not it was taken before, and each
	// waiting reply is handed out once (store.ChannelInbounds.Accept).
	if startsThread(read) {
		waiting = func(reply core.InboundMessage) (core.InboundMessage, bool, error) {
			read, rule, err := b.read(connection, definition, reply)
			if errors.Is(err, errNotRead) {
				// As for the message itself: the connection was pinned to a revision that does
				// not read the reply after it waited. Every retry of the message finds the same
				// revision, so failing it would leave it unanswered for good (AI-2743).
				b.logger.Warn("dropped a waiting reply the revision of its connection does not read",
					"connector", reply.ConnectorID, "app_id", app.CustomerID, "connection", connection.ID,
					"revision", connection.DefinitionRevision, "channel", thread.ChannelID)
				return reply, false, nil
			}
			if err != nil {
				return reply, false, err
			}
			reply.Text, reply.Media = rule.WithoutMention(read.Text, connection.Metadata), read.Media
			return reply, true, nil
		}
	}
	return thread, configs[0], waiting, nil, nil
}

// wait keeps a reply that does not speak to the connection's account, on a thread nobody
// linked, for the message that links the thread to take (AI-990 F31a): a mention Slack retries
// after its first delivery failed arrives after the replies in its thread. linked is whether
// the thread was linked meanwhile and this reply took itself back, so it is answered now; the
// message that linked it did not see it, or took it first, in which case linked is false and
// that message answers it. The second look is after the reply is kept, so one of the two
// always finds it.
func (b *Bridge) wait(ctx context.Context, customerID string, message core.InboundMessage) (linked bool, err error) {
	if _, err := b.store.WaitingMessages.Wait(ctx, customerID, message); err != nil {
		return false, err
	}
	linked, err = b.store.ChannelThreads.Linked(ctx, customerID, message.ConnectorID, message.ProviderUnitID, message.ThreadKey)
	if err != nil || !linked {
		return false, err
	}
	return b.store.WaitingMessages.Unwait(ctx, customerID, message)
}

// startsThread is whether a message is the first of its thread: its own id is a part of its
// thread key, as a Slack message that starts a thread is keyed by its own ts (slack_bot.yaml,
// thread_ts falls back to the message's ts).
func startsThread(message core.ChannelMessage) bool {
	for _, part := range message.ThreadParts {
		if part == message.ProviderMessageID {
			return true
		}
	}
	return false
}

// episode opens the episode a message is in, in the omni-channel of the person who wrote it:
// the thread's first message opens it and the later ones find it open, so a thread has one
// card, in the omni-channel of whoever started it. Only an agent config that writes cards,
// episode_cards on or record (store.AgentConfig.WritesCards), opens one: off, the thread has
// no episode, so no card and no summary. A connector with no episode source, or an author the
// contact map cannot key, gets no card either; the message is answered all the same. started
// is when an episode the message opens starts; zero is now.
func (b *Bridge) episode(ctx context.Context, thread store.ChannelThread, config store.AgentConfig, message core.InboundMessage, started time.Time) (omnichannel.Opened, error) {
	source, carded := episodeSources[message.ConnectorID]
	if !carded || !config.WritesCards() {
		return omnichannel.Opened{}, nil
	}
	person, err := source.person(message.ProviderUnitID, message.AuthorID)
	if err != nil {
		b.logger.Info("no episode card for a message whose author the contact map cannot key",
			"connector", message.ConnectorID, "channel", thread.ChannelID)
		return omnichannel.Opened{}, nil
	}
	return b.cards.Open(ctx, omnichannel.Episode{
		CustomerID:    thread.CustomerID,
		AgentConfigID: config.ID,
		AgentName:     config.Name,
		Person:        person,
		Source:        source.source,
		ThreadChannel: thread.CID(),
		StartedAt:     started,
		StreamAppPK:   thread.StreamAppPK,
	})
}

// recordStarter records the author of a chat's message as the person who started the chat
// (store.ChannelThreads.SetStarter), at the step whose message would open the chat's episode, so
// the first one the bridge admits names them whatever the config's episode_cards: the person
// its replies reach while it has no episode (replyTo). An author the contact map cannot key,
// such as an email handle, starts no chat, as they open no episode.
func (b *Bridge) recordStarter(ctx context.Context, thread store.ChannelThread, message core.InboundMessage) error {
	source := episodeSources[message.ConnectorID]
	if !source.chats {
		return nil
	}
	person, err := source.person(message.ProviderUnitID, message.AuthorID)
	if err != nil {
		return nil
	}
	return b.store.ChannelThreads.SetStarter(ctx, thread.ChannelID, person.Address)
}

// queuedEpisode opens the episode of a queued message (episode) under its agent config as the
// store holds it now: the row names the config alone, and whether it writes cards
// (store.AgentConfig.WritesCards) is the config's to say when the message is written, so a
// config turned off opens no episode from its next message on. A config deleted since the
// message was queued opens none. A connector with no episode source opens none whatever its
// config says, so its config is not read.
func (b *Bridge) queuedEpisode(ctx context.Context, thread store.ChannelThread, message store.ChannelInbound, inbound core.InboundMessage) (omnichannel.Opened, error) {
	if _, carded := episodeSources[message.ConnectorID]; !carded {
		return omnichannel.Opened{}, nil
	}
	config, err := b.store.AgentConfigs.Get(ctx, message.CustomerID, message.ConfigID)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return omnichannel.Opened{}, nil
	}
	if err != nil {
		return omnichannel.Opened{}, err
	}
	return b.episode(ctx, thread, config, inbound, message.CreatedAt)
}

// read reads a message again from the raw body with the manifest of the connection's
// definition, by the provider's id for it (core.ChannelMessage), with the rule that read it:
// the verifier hands over the thread key alone, and a reply names the key's parts; whether the
// message addresses the connection is that revision's to say.
func (b *Bridge) read(connection store.ConnectorConnection, definition store.ConnectorDefinition, message core.InboundMessage) (core.ChannelMessage, core.MessageRule, error) {
	if definition.Manifest.Channel == nil {
		return core.ChannelMessage{}, core.MessageRule{}, stack.Wrap(fmt.Errorf("channelbridge: revision %d of %s has no channel block", connection.DefinitionRevision, connection.ConnectorID))
	}
	read, err := definition.Manifest.Channel.Read(message.ConnectorID, message.Raw)
	if err != nil {
		return core.ChannelMessage{}, core.MessageRule{}, stack.Wrap(err)
	}
	same := func(found core.InboundMessage) bool {
		return found.ProviderMessageID == message.ProviderMessageID && found.ThreadKey == message.ThreadKey
	}
	for _, found := range read.Messages {
		if same(found.InboundMessage) {
			return found, definition.Manifest.Channel.Messages, nil
		}
	}
	notRead := errNotRead
	if slices.ContainsFunc(read.Unread, same) {
		notRead = errUnreadKind
	}
	return core.ChannelMessage{}, core.MessageRule{}, stack.Wrap(fmt.Errorf("channelbridge: revision %d of %s does not read message %s the way the event's did: %w",
		connection.DefinitionRevision, connection.ConnectorID, message.ProviderMessageID, notRead))
}

var (
	// errNotRead is a message the revision of its connection does not read as the event's did.
	errNotRead = errors.New("not read by the connection's revision")
	// errUnreadKind marks a message of a kind the connection's revision does not read at all, such
	// as a tap on a connection still on WhatsApp's revision 3.
	errUnreadKind = fmt.Errorf("%w: its kind is not one the revision reads", errNotRead)
)

// streamThread is where writeInto writes a thread's message: the Stream client of the thread's
// app and the message's author, a user of it.
type streamThread struct {
	client *getstream.Stream
	author string
}

// openThread makes message's author and the agent users of the thread's Stream app and
// creates the thread channel the first time, with the agent config that answers it, for
// upload and writeInto.
func (b *Bridge) openThread(ctx context.Context, thread store.ChannelThread, config store.AgentConfig, message core.InboundMessage) (streamThread, error) {
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return streamThread{}, err
	}
	author := thread.AuthorUserID(message.AuthorID)
	name, agentName := message.AuthorID, config.Name
	// The WhatsApp number stays in the Router: Chat gets an opaque user id and a name that is no
	// number.
	if thread.ConnectorID == store.WhatsAppConnector {
		name = cmp.Or(whatsAppProfileName(message.Raw, message.AuthorID), "WhatsApp contact")
	}
	// The agent of a thread channel writes as a user of the channel's own id: the
	// conversation held on the channel writes as support_agent_id. The message hook finds
	// the session answering in the channel by its conversation (Manager.ByConversationWhere).
	if err := conversation.CreateMissingUsers(ctx, bound.Client, map[string]getstream.UserRequest{
		author:           {ID: author, Name: &name},
		thread.ChannelID: {ID: thread.ChannelID, Name: &agentName},
	}); err != nil {
		return streamThread{}, stack.Wrap(err)
	}
	// The data creates the channel on the thread's first message; the agent channel type
	// refuses a server-side create without a creator. The stamps are the ones a persistent
	// conversation is opened by (conversation.ownedBy): the customer and the agent, and no
	// owner, since no one end user owns a thread several people write in.
	data := &getstream.ChannelInput{
		CreatedByID: &author,
		Custom: map[string]any{
			configField:                config.ID,
			conversation.CustomerField: thread.CustomerID,
			agentField:                 thread.ChannelID,
		},
	}
	// The WhatsApp person is a member of their bridge channel, so the delivered and read marks
	// made as them (mark) count: Chat keeps no read state of a user who is not a member.
	person := thread.ConnectorID == store.WhatsAppConnector
	if person {
		data.Members = []getstream.ChannelMemberRequest{{UserID: author}}
	}
	channel, err := bound.Client.Chat().GetOrCreateChannel(ctx, thread.ChannelType(), thread.ChannelID, &getstream.GetOrCreateChannelRequest{Data: data})
	if err != nil {
		return streamThread{}, stack.Wrap(err)
	}
	// Data's members are added only when the channel is created: a thread made before the person
	// was added gets them on their next message.
	if person && !slices.ContainsFunc(channel.Data.Members, func(m getstream.ChannelMemberResponse) bool { return m.UserID != nil && *m.UserID == author }) {
		_, err = bound.Client.Chat().UpdateChannel(ctx, thread.ChannelType(), thread.ChannelID, &getstream.UpdateChannelRequest{
			AddMembers: []getstream.ChannelMemberRequest{{UserID: author}},
		})
		if err != nil {
			return streamThread{}, stack.Wrap(err)
		}
	}
	return streamThread{client: bound.Client, author: author}, nil
}

// upload stores files, the photos download fetched, on the thread channel as the message's
// author, and returns media with each one stored as uploaded (core.Media.Uploaded), whose
// uploads are writeInto's image attachments. An upload Stream Chat fails fails the attempt,
// as its other writes do, so the row is tried again. On the row's last attempt, or when Stream
// Chat refuses the upload for good (refusedForGood), the photo is left out and logged with ids
// only, as one that cannot be downloaded is, so the message's text is still written.
func (b *Bridge) upload(ctx context.Context, target streamThread, thread store.ChannelThread, media []core.Media, files []fetched, last bool, log *slog.Logger) ([]core.Media, error) {
	media = slices.Clone(media)
	for i, photo := range files {
		// As the person, as a photo they send in an app chat is (conversation.PublishPhotos).
		uploaded, err := conversation.Upload(ctx, target.client, thread.ChannelType(), thread.ChannelID, photo.file, target.author)
		if err != nil {
			if !last && !refusedForGood(err) {
				return nil, stack.Wrap(err)
			}
			log.Warn("a photo Stream Chat did not store is left out: the message goes on without it",
				"connection", thread.ConnectionID, "photo", i+1, "error", err)
			continue
		}
		media[photo.at].Uploaded, media[photo.at].MIMEType = uploaded.URL, photo.file.MIME
	}
	return media, nil
}

// uploads are the photos of media an attempt of the row uploaded (upload) as image
// attachments, as Stream Chat keeps them.
func uploads(media []core.Media) []getstream.Attachment {
	var attachments []getstream.Attachment
	for _, file := range media {
		if file.Uploaded != "" {
			attachments = append(attachments, getstream.Attachment{
				Type: getstream.PtrTo("image"), ImageUrl: &file.Uploaded, Custom: map[string]any{"mime_type": file.MIMEType},
			})
		}
	}
	return attachments
}

// bridgesApp is whether a new thread of thread's app goes in a bridge channel: ChatBridge runs
// and the app has the bridge channel type, which the operator makes when Chat's
// chat.bridge_router_grpc is turned on for the app. Stream's answer is kept for a minute
// (streamapp.Clients.ReadinessOf); an app Stream could not be asked about is an error, so the
// message is tried again rather than linked to the wrong type for good.
func (b *Bridge) bridgesApp(ctx context.Context, thread store.ChannelThread) (bool, error) {
	if !b.chatBridge || thread.ChannelType() != store.BridgeChannelType {
		return false, nil
	}
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return false, err
	}
	readiness, err := b.stream.ReadinessOf(ctx, bound, store.BridgeChannelType)
	if err != nil {
		return false, err
	}
	// An unsafe bridge type is refused as an agent channel would be (keepable), so the thread
	// stays in an agent channel the agent answers in; an unknown one is not taken as present.
	return readiness.ChannelType == streamapp.TypePresent, nil
}

// writeInto writes message into its thread channel as its author under the Stream message id
// id, with its photos at a URL and uploaded, the attachments upload stored. When Stream Chat
// refuses the write as already done (conversation.AlreadyWritten), that refusal carries no message, so the
// message is rebuilt as written and returned with the error: with the row's uploads,
// never a provider's URL that needs the connection's credential.
func (b *Bridge) writeInto(ctx context.Context, target streamThread, thread store.ChannelThread, message core.InboundMessage, id string, uploaded []getstream.Attachment, moderate bool) (Written, error) {
	attachments := append(photos(message.Media), uploaded...)
	// No router's mark: the conversation reads a message without one as the person's
	// (conversation.messageFromThread). Bridged: the message hook leaves it to the worker.
	request := getstream.MessageRequest{ID: &id, Text: &message.Text, UserID: &target.author, Attachments: attachments,
		Custom: skipBridge(thread, map[string]any{BridgedField: true})}
	if thread.ConnectorID == store.WhatsAppConnector {
		if quoted := whatsAppContext(message.Raw, message.ProviderMessageID); quoted != "" {
			chatID, err := b.chatMessageOf(ctx, thread, quoted)
			if err != nil {
				return Written{}, err
			}
			request.QuotedMessageID = &chatID
		}
	}
	sendReq := &getstream.SendMessageRequest{Message: request}
	if moderate {
		sendReq.ForceModeration = new(true)
	}
	sent, err := target.client.Chat().SendMessage(ctx, thread.ChannelType(), thread.ChannelID, sendReq)
	// Why: the quoted message may be none Chat has, such as an agent's reply or a template, which
	// Chat refuses for good; the person's message is written without the quote then.
	if sendReq.Message.QuotedMessageID != nil && err != nil && !conversation.AlreadyWritten(err) && refusedForGood(err) {
		sendReq.Message.QuotedMessageID = nil
		sent, err = target.client.Chat().SendMessage(ctx, thread.ChannelType(), thread.ChannelID, sendReq)
	}
	if conversation.AlreadyWritten(err) {
		written := Written{ID: id, Text: message.Text, Author: target.author, Attachments: attachments}
		if moderate {
			existing, readErr := target.client.Chat().GetMessage(ctx, id, &getstream.GetMessageRequest{})
			if readErr != nil {
				return Written{}, stack.Wrap(readErr)
			}
			stored := existing.Data.Message
			written.bounced = stored.Type == "error" || conversation.ModerationBlocks(stored.Moderation)
			if stored.Text != "" {
				written.Text = stored.Text
			}
		}
		return written, err
	}
	if err != nil {
		return Written{}, stack.Wrap(err)
	}
	stored := sent.Data.Message
	return Written{ID: stored.ID, Text: stored.Text, Author: stored.User.ID, Attachments: stored.Attachments,
		bounced: stored.Type == "error" || conversation.ModerationBlocks(stored.Moderation)}, nil
}

// photos are a message's image files as Stream Chat image attachments, the shape the message
// hook hands the model (api.messageEvent.photos), as conversation.chatFileAttachments writes
// one. Any other file, such as a video, is left out: the agent gets the text alone (AI-2094).
// So is one named by its id, which has no URL to read it at: download fetches it instead.
func photos(media []core.Media) []getstream.Attachment {
	var attachments []getstream.Attachment
	for _, file := range media {
		if file.ID == "" && strings.HasPrefix(file.MIMEType, "image/") {
			attachments = append(attachments, getstream.Attachment{
				Type: getstream.PtrTo("image"), ImageUrl: &file.URL, Custom: map[string]any{"mime_type": file.MIMEType},
			})
		}
	}
	return attachments
}

// withFiles is a reply's text with the links of the files the agent made for it, one a line
// after a blank one, so they reach the external thread on every provider: the manifests' reply
// templates carry text alone (slack_bot.yaml, linq.yaml, telnyx.yaml, whatsapp.yaml), and a
// link is what internal/channels sends where a provider takes no media. The links are where
// the conversation stored them in Stream Chat (conversation.Publish). Native media per
// provider is a later ticket.
func withFiles(text string, files []sandbox.Attachment) string {
	links := make([]string, 0, len(files))
	for _, file := range files {
		if file.URL != "" {
			links = append(links, file.URL)
		}
	}
	if len(links) == 0 {
		return text
	}
	if text == "" {
		return strings.Join(links, "\n")
	}
	return text + "\n\n" + strings.Join(links, "\n")
}

// send posts one reply through the connection's manifest reply template and transport.
func (b *Bridge) send(ctx context.Context, thread store.ChannelThread, out outlet, text string) error {
	connection, scheme, resolved := out.connection, out.scheme, out.resolved
	// The reply's flags come from the connector's latest revision, so a connection pinned to
	// an earlier one sends them without a reconnect (core.ReplyRule.Flags).
	latest, err := b.store.ConnectorDefinitions.Latest(ctx, connection.CustomerID, connection.ConnectorID)
	if err != nil {
		return err
	}
	var flags map[string]bool
	if latest.Manifest.Channel != nil {
		flags = latest.Manifest.Channel.Reply.Flags
	}
	target, body, err := resolved.Reply(core.ReplyValues{
		Text:           text,
		ProviderUnitID: thread.ProviderUnitID,
		ThreadParts:    thread.ThreadParts,
		SinceInbound:   time.Since(thread.LastInboundAt),
		Flags:          flags,
	})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return stack.Wrap(err)
	}
	request.Header.Set("Content-Type", "application/json")
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	response, err := b.transports.Client(ref, scheme).Do(request)
	if err != nil {
		return retryable{stack.Wrap(err)}
	}
	defer response.Body.Close() //nolint:errcheck // the answer has been read
	answer, err := io.ReadAll(io.LimitReader(response.Body, core.MaxAnswerBytes))
	if err != nil {
		return retryable{stack.Wrap(err)}
	}
	if response.StatusCode >= http.StatusInternalServerError || response.StatusCode == http.StatusTooManyRequests {
		return retryable{stack.Wrap(fmt.Errorf("channelbridge: %s answered a reply with %d", connection.ConnectorID, response.StatusCode))}
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return refusal{stack.Wrap(fmt.Errorf("channelbridge: %s answered a reply with %d", connection.ConnectorID, response.StatusCode))}
	}
	sent, err := resolved.Channel.Reply.Accepts(answer)
	if err != nil {
		return unreadAnswer{stack.Wrap(fmt.Errorf("channelbridge: %s answered a reply with a body it does not read: %w", connection.ConnectorID, err))}
	}
	if !sent {
		refused := stack.Wrap(fmt.Errorf("channelbridge: %s refused a reply in a %d answer%s", connection.ConnectorID, response.StatusCode, refusalCode(answer)))
		switch b.refused(ctx, ref, scheme, response, answer) {
		case core.OutcomeTransient, core.OutcomeRateLimited:
			return retryable{refused}
		}
		return refusal{refused}
	}
	return nil
}

// outlet is what a thread's messages leave through: the connection, the auth scheme that puts its
// credential on them, and the connector's manifest with the connection's inputs filled in.
type outlet struct {
	connection store.ConnectorConnection
	scheme     core.Scheme
	resolved   core.ResolvedManifest
}

// connectionOf loads the outlet of a thread's messages.
func (b *Bridge) connectionOf(ctx context.Context, thread store.ChannelThread) (outlet, error) {
	connection, err := b.store.ConnectorConnections.Get(ctx, thread.CustomerID, thread.ConnectionID)
	if err != nil {
		return outlet{}, err
	}
	scheme, found := b.schemes[connection.AuthScheme]
	if !found {
		return outlet{}, stack.Wrap(fmt.Errorf("%w: %q", store.ErrUnregisteredScheme, connection.AuthScheme))
	}
	resolved, err := b.resolve(ctx, connection)
	if err != nil {
		return outlet{}, err
	}
	return outlet{connection: connection, scheme: scheme, resolved: resolved}, nil
}

// resolve reads the connector's manifest at the connection's revision and fills in its inputs.
func (b *Bridge) resolve(ctx context.Context, connection store.ConnectorConnection) (core.ResolvedManifest, error) {
	definition, err := b.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
	if err != nil {
		return core.ResolvedManifest{}, err
	}
	resolved, err := definition.Resolve(connection.AuthScheme, connection.Inputs, connection.Metadata)
	if err != nil {
		return core.ResolvedManifest{}, stack.Wrap(err)
	}
	return resolved, nil
}

// refusalCode names, for the log, the error a provider refused a reply with in its answer's
// top-level error member, such as Slack's «"ok": false, "error": "not_in_channel"»
// (https://docs.slack.dev/reference/methods/chat.postMessage, opened October 9, 2026), or
// nothing when the answer has no such member.
func refusalCode(answer []byte) string {
	var refusal struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(answer, &refusal) != nil || refusal.Error == "" {
		return ""
	}
	return fmt.Sprintf(", error %q", refusal.Error)
}

// refused tells the resolver when the provider refused a reply's credential in an answer the
// transport does not read: it reads only a 401, and Slack refuses a revoked token with HTTP
// 200 and «"ok": false, "error": "invalid_auth"» (chat.postMessage). The scheme's own
// Classify reads the answer, as it does any provider answer. The credential is the one the
// resolver hands out now, the same one the reply was sent with unless another router
// renewed it meanwhile, in which case Invalidate leaves the connection as it is.
//
// It returns what the scheme read the refusal as, so the caller can tell one a later send
// can get past.
func (b *Bridge) refused(ctx context.Context, ref core.ConnectionRef, scheme core.Scheme, response *http.Response, answer []byte) core.OutcomeKind {
	outcome := scheme.Classify(response, answer, nil)
	if outcome.Kind != core.OutcomeInvalidGrant && outcome.Kind != core.OutcomeScopeRequired {
		return outcome.Kind
	}
	sent, err := b.resolver.Resolve(ctx, ref, core.CredentialRequest{})
	if err != nil {
		return outcome.Kind
	}
	if err := b.resolver.Invalidate(ctx, ref, sent, outcome); err != nil {
		b.logger.Error("could not mark a connection whose reply was refused", "connection", ref.ConnectionID, "error", err)
	}
	return outcome.Kind
}
