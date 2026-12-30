package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// connectorEventsPath is where a provider delivers the events of a built-in connector,
// followed by its id: the per-connector route the architecture doc decided on October 5
// («AI-816: keep, change, add» → Add, item 4 on connectors/planning). The per-provider-app
// route (T38) is a second route into the same handling, receiveEvent.
const connectorEventsPath = routes.Version + routes.ConnectorEventsPath

// providerAppEventsPath is where a provider delivers the events of one customer's provider app,
// followed by the connector id and the record's events id, such as a customer's Slack app's
// Request URL (T38, AI-878; channels.md on connectors/planning, «Integration modes: one Slack app
// for each customer»). A record saved before events ids has the app's id there instead. The URL
// names the record, and with it the customer and the signing secret, so no lookup by account
// picks the customer. It names the connector too, because an app id is unique only among one
// connector's records that have no events id (connector_oauth_clients_provider_app).
const providerAppEventsPath = routes.Version + routes.ProviderAppEventsPath

// providerAppEventsURLPrefix is the URL a connector's provider apps deliver to, without the
// app's id: the public URL, providerAppEventsPath and the connector id, ending in "/".
// The prefix is empty when publicURL is empty or invalid, so the API never returns a malformed webhook URL.
func providerAppEventsURLPrefix(publicURL, connectorID string) string {
	base := strings.TrimRight(publicURL, "/")
	if !egress.ValidBaseURL(base) {
		return ""
	}
	return base + providerAppEventsPath + connectorID + "/"
}

// providerAppEventsURL is the URL a record's provider app delivers to, or empty when the record
// has none. readsEvents says whether the connector gets events from a provider app. A record
// saved before events ids is still served on its provider app id.
func providerAppEventsURL(publicURL string, readsEvents bool, record store.ConnectorOAuthClient) string {
	prefix := providerAppEventsURLPrefix(publicURL, record.ConnectorID)
	if prefix == "" || record.ProviderAppID == "" || !readsEvents {
		return ""
	}
	if record.EventsID != "" {
		return prefix + record.EventsID
	}
	return prefix + record.ProviderAppID
}

// maxConnectorEventBytes caps the body read before it is verified. Slack's pages name no
// largest event (the Events API and request verification pages, opened October 6, 2026), so
// this is the cap the router's other provider webhooks already use, channels.MaxDeliveryBytes
// and webhook.MaxEventBytes (256 KiB). Unverified against Slack's largest event.
const maxConnectorEventBytes = 256 << 10

// signingSecretSuffix follows client.env in the variable that holds the operator's signing
// secret. The operator's client id and secret are <client.env>_MCP_CLIENT_ID and _SECRET
// (oauth2code.EnvClients), and the signing secret belongs to the same provider app, so it
// sits under the same prefix. A new name: the prototype read no provider events.
const signingSecretSuffix = "_MCP_SIGNING_SECRET"

// errNoConnectorEvents is the one answer of a connector's own route that takes no events: no
// such built-in, one without a channel block, or a verifier or a secret this deployment lacks.
// The provider app route gives it only on a deployment without connectors.
var errNoConnectorEvents = notFound("this connector takes no events here")

// errUnsigned is the answer to a request the verifier did not prove the provider sent. The
// provider app route gives it to every request it does not verify, so that a known and an
// unknown app id get the same answer.
var errUnsigned = unauthenticated("the request is not signed by the provider")

// EventSecretLookup finds the secret a connector's events are verified with on a connector's
// route. found is false when this deployment has none. The route of a provider app (T38)
// finds the customer's own secret by its path instead, so it needs no lookup of this kind.
type EventSecretLookup func(m core.Manifest) (secret []byte, found bool)

// ConnectorEventSecrets reads the operator's signing secret from the environment, as
// <client.env>_MCP_SIGNING_SECRET, for a manifest whose channel.verifier.secret is operator.
// A provider_app secret is a customer's, which this route has no customer to read for.
func ConnectorEventSecrets(getenv func(string) string) EventSecretLookup {
	return func(m core.Manifest) ([]byte, bool) {
		if m.Channel == nil || m.Channel.Verifier.Secret != core.SecretOperator || m.Client.Env == "" {
			return nil, false
		}
		secret := getenv(m.Client.Env + signingSecretSuffix)
		return []byte(secret), secret != ""
	}
}

// ChannelBridge moves messages between external threads and their thread channels
// (internal/channelbridge, whose AGENTS.md has the rules).
// Deliver takes the messages a verified inbound request carried, and says whether an agent answers
// at least one of them. It also takes the messages the request carried that the manifest does not
// read, and records that their person wrote.
// Reachable says whether a reply on a thread would go out now, and whether only a template would.
// It calls bindings only when it needs the agent's bindings to decide.
// Hold keeps the reply to a command from being sent, so the caller sends it itself.
// Send sends a reply on the caller and returns why it did not go out.
// Reply sends a reply in the background, as the bridge sends a finished one. Replies do not pass
// here: the conversation on a thread channel hands its finished replies to the bridge itself
// (conversation.Service.OnFinishedReply). Only the notice for a turn that failed does
// (noticeFailedTurn).
type ChannelBridge interface {
	Deliver(ctx context.Context, app store.ConnectorOAuthClient, messages, unread []core.InboundMessage, unanswered *eventforward.Event) (answered bool, err error)
	Reachable(ctx context.Context, thread store.ChannelThread, bindings func(context.Context) ([]store.ConnectorBinding, error)) (templateOnly bool, err error)
	Hold(commandID string) (<-chan conversation.FinishedReply, func())
	Send(reply conversation.FinishedReply) error
	Reply(reply conversation.FinishedReply)
	// Statuses writes the statuses of a WhatsApp delivery onto the Chat messages they name.
	Statuses(ctx context.Context, customerID string, body []byte) error
	// Reactions writes the reactions of a WhatsApp delivery onto the Chat messages they name.
	Reactions(ctx context.Context, customerID string, body []byte)
}

// droppingBridge is the bridge of a deployment without one: it logs that messages came and
// drops them. It logs no text and no author, which are a person's.
type droppingBridge struct {
	logger *slog.Logger
}

func (b droppingBridge) Deliver(_ context.Context, _ store.ConnectorOAuthClient, messages, _ []core.InboundMessage, _ *eventforward.Event) (bool, error) {
	if len(messages) > 0 {
		b.logger.Info("dropped inbound connector messages: no channel bridge",
			"connector", messages[0].ConnectorID, "messages", len(messages))
	}
	return false, nil
}

func (b droppingBridge) Reachable(context.Context, store.ChannelThread, func(context.Context) ([]store.ConnectorBinding, error)) (bool, error) {
	return false, errors.New("this router has no channel bridge, so it cannot tell whether a reply on a thread would go out")
}

func (b droppingBridge) Hold(string) (<-chan conversation.FinishedReply, func()) {
	return nil, func() {}
}

func (b droppingBridge) Send(conversation.FinishedReply) error {
	return errors.New("this router has no channel bridge to reply on a thread with")
}

func (b droppingBridge) Reply(conversation.FinishedReply) {}

func (b droppingBridge) Statuses(context.Context, string, []byte) error {
	return nil
}

func (b droppingBridge) Reactions(context.Context, string, []byte) {}

// receiveConnectorEvent is the inbound handler for a built-in connector's provider events,
// verified with the operator's secret. It is unauthenticated: the provider is no customer, and
// what proves a request is the provider's is its verifier. Nothing is acted on before the
// request verifies.
//
//	read the body, at most maxConnectorEventBytes   413 past it
//	the latest built-in definition and its channel  404 errNoConnectorEvents
//	verify with the operator's secret               401, nothing changed
//	then receiveEvent's steps, for every customer
func (s *Server) receiveConnectorEvent(w http.ResponseWriter, r *http.Request) {
	body, ok := readConnectorEvent(w, r)
	if !ok {
		return
	}
	if s.store == nil || s.connectorResolver == nil || s.eventSecrets == nil {
		writeError(w, errNoConnectorEvents)
		return
	}
	connectorID := r.PathValue("connector_id")
	definition, err := s.store.ConnectorDefinitions.LatestBuiltin(r.Context(), connectorID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		writeError(w, errNoConnectorEvents)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	manifest := definition.Manifest
	if manifest.Channel == nil {
		countEvent(manifest.ID, eventRefused)
		writeError(w, errNoConnectorEvents)
		return
	}
	secret, found := s.eventSecrets(manifest)
	if !found {
		s.logger.Warn("refused a connector event this deployment has no secret for", "connector", connectorID)
		countEvent(manifest.ID, eventRefused)
		writeError(w, errNoConnectorEvents)
		return
	}
	s.receiveEvent(w, r, body, manifest, secret, store.ConnectorOAuthClient{})
}

// receiveProviderAppEvent is the inbound handler for the events of one customer's provider
// app (T38), verified with that app's own signing secret, which api.ProviderApp opens. A
// request signed with another app's secret fails the verifier, so a customer's events act only
// on that customer's connections and threads.
//
//	read the body, at most maxConnectorEventBytes   413 past it
//	the deployment has connectors                   404 errNoConnectorEvents
//	the provider app's record and signing secret    401 errUnsigned
//	the customer's latest definition, whose channel
//	  reads a provider app's events                 401 errUnsigned
//	verify with the app's secret                    401 errUnsigned, nothing changed
//	then receiveEvent's steps, for the app's customer alone
func (s *Server) receiveProviderAppEvent(w http.ResponseWriter, r *http.Request) {
	body, ok := readConnectorEvent(w, r)
	if !ok {
		return
	}
	if s.store == nil || s.connectorResolver == nil || s.connectorSecrets == nil {
		writeError(w, errNoConnectorEvents)
		return
	}
	connectorID, appID := r.PathValue("connector_id"), r.PathValue("provider_app_id")
	app, secret, err := ProviderApp(r.Context(), s.store, s.connectorSecrets, s.connectorDataKeys, connectorID, appID)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		s.logger.Info("dropped a provider app's event: no customer holds the provider app with a signing secret",
			"connector", connectorID, "provider_app", appID)
		writeError(w, errUnsigned)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	definition, err := s.store.ConnectorDefinitions.Latest(r.Context(), app.CustomerID, connectorID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		s.logger.Info("dropped a provider app's event: the customer has no definition of the connector",
			"connector", connectorID, "provider_app", app.ProviderAppID, "app_id", app.CustomerID)
		writeError(w, errUnsigned)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	manifest := definition.Manifest
	if !manifest.ReadsProviderAppEvents() {
		s.logger.Info("dropped a provider app's event: the connector reads no provider app's events",
			"connector", connectorID, "provider_app", app.ProviderAppID, "app_id", app.CustomerID)
		countEvent(manifest.ID, eventRefused)
		writeError(w, errUnsigned)
		return
	}
	s.receiveEvent(w, r, body, manifest, []byte(secret), app)
}

// answerProviderAppHandshake is the GET a provider checks a provider app's events URL with
// before it delivers to it, such as Meta's Verify Token check (T51, AI-879). Only a connector
// whose manifest declares channel.handshake answers it, and the verify token is the provider
// app's id of the record that the URL names (wave 3d Q1): nothing else is stored for it, since every
// delivery is still verified with the app's own secret. Every other GET here, and every GET
// with connectors off, is answered as the route answered before it served one.
//
//	the provider app's record                          405, as for any method not served
//	the customer's latest definition, with a handshake 405, as for any method not served
//	the query agrees (core.ChannelRule.AnswerHandshake) 405, as for any method not served
//	                                                   200 text/plain, the challenge
func (s *Server) answerProviderAppHandshake(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.connectorResolver == nil || s.connectorSecrets == nil {
		methodNotAllowed(w, r)
		return
	}
	connectorID, appID := r.PathValue("connector_id"), r.PathValue("provider_app_id")
	// The handshake never uses the signing secret, so it stays sealed.
	app, err := providerAppWithSecret(r.Context(), s.store, connectorID, appID)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		methodNotAllowed(w, r)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	definition, err := s.store.ConnectorDefinitions.Latest(r.Context(), app.CustomerID, connectorID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		methodNotAllowed(w, r)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	channel := definition.Manifest.Channel
	if channel == nil || channel.Handshake == "" {
		methodNotAllowed(w, r)
		return
	}
	challenge, agreed := channel.AnswerHandshake(r.URL.Query(), app.ProviderAppID)
	if !agreed {
		s.logger.Info("refused a provider app's handshake", "connector", connectorID)
		methodNotAllowed(w, r)
		return
	}
	writeChallenge(w, challenge)
}

// writeChallenge echoes a handshake's challenge as text/plain. Slack takes it back so
// (url_verification, https://docs.slack.dev/reference/events/url_verification, opened October
// 6, 2026). nosniff keeps a browser from reading the echoed value as anything else.
func writeChallenge(w http.ResponseWriter, challenge string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, challenge)
}

// readConnectorEvent reads an event's body, at most maxConnectorEventBytes. false is an
// answer already written.
func readConnectorEvent(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxConnectorEventBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, payloadTooLarge("the event must be 256 KiB or smaller"))
		return nil, false
	}
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the event"))
		return nil, false
	}
	return body, true
}

// receiveEvent verifies one event with secret and acts on it: the steps both routes share.
// app is the provider app the route named, or the zero record on a connector's route, where a
// signal acts on every customer's connections of the account, since the operator's app serves
// them all.
//
//	the manifest's verifier                         404 errNoConnectorEvents when not registered,
//	                                                  401 errUnsigned on a provider app's route
//	verify                                          401, nothing changed
//	a challenge                                     200 text/plain, the challenge
//	each message the manifest skipped -> a debug line naming the rule
//	each signal -> the connections of its account -> Resolver.Revoke, with when it ended
//	the messages, and the ones the manifest does not read -> ChannelBridge.Deliver, with app: it queues
//	  the messages, then records that their people wrote (the unread ones and the ones it drops)
//	  none, none skipped and no signal -> an info line
//	a WhatsApp provider app's statuses -> ChannelBridge.Statuses, queued per wamid and status
//	a provider app's delivery -> eventforward.Forwarder.Enqueue, queued for the customer's event
//	  destinations, handled when a signal or an answered message was in it
//	                                                200, or 500 so the provider retries
//
// Each event is counted once, by how it ended (connectorEvents); every return that answers
// 500 leaves eventFailed.
func (s *Server) receiveEvent(w http.ResponseWriter, r *http.Request, body []byte, manifest core.Manifest, secret []byte, app store.ConnectorOAuthClient) {
	outcome := eventFailed
	defer func() { countEvent(manifest.ID, outcome) }()
	verifier, registered := s.connectors.Verifiers[string(manifest.Channel.Verifier.Kind)]
	if !registered {
		s.logger.Warn("refused a connector event this deployment cannot verify",
			"connector", manifest.ID, "verifier", manifest.Channel.Verifier.Kind)
		outcome = eventRefused
		refusal := errNoConnectorEvents
		if app.ProviderAppID != "" {
			refusal = errUnsigned
		}
		writeError(w, refusal)
		return
	}
	event, err := verifier.Verify(r, body, manifest, secret)
	if err != nil {
		// The reason names no signature or secret (hmacheader.ErrUnsigned, ErrStale).
		s.logger.Info("refused an unverified connector event", "connector", manifest.ID, "reason", err.Error())
		outcome = eventRefused
		writeError(w, errUnsigned)
		return
	}
	if app.ProviderAppID != "" {
		resealSigningSecret(r.Context(), s.store, s.connectorSecrets, s.connectorDataKeys, app, string(secret))
	}
	// A connector's own route is the operator's app's, whose events are no one customer's.
	activity.NoteCustomer(r.Context(), app.CustomerID, activity.AreaHooksIn)
	if event.Challenge != "" {
		outcome = eventChallenge
		writeChallenge(w, event.Challenge)
		return
	}
	// Answered 200 like any verified delivery, so the provider does not send it again.
	for _, rule := range event.Skipped {
		// Info: a skip makes a delivered event vanish, which at a quieter level looks like the bot ignored it (AI-1053 F67).
		s.logger.Info("skipped a connector event's message", "connector", manifest.ID,
			"provider_app", app.ProviderAppID, "rule", rule)
	}
	for _, signal := range event.Signals {
		if err := s.revokeAccount(r.Context(), manifest, signal, app); err != nil {
			writeFailure(w, r, err)
			return
		}
	}
	handled := len(event.Signals) > 0
	// Only a provider app's delivery is forwarded: its route names the customer whose
	// destinations take it. A connector's own route is the operator's app, whose events are
	// no one customer's. Enqueue queues and returns, so the ack does not wait on a customer.
	forwarding := s.connectorEvents != nil && app.CustomerID != ""
	var forward eventforward.Event
	if forwarding {
		forward = eventforward.ProviderEvent(manifest, r.Header, body)
		forward.CustomerID = app.CustomerID
	}
	// A verified event with no message, no message skipped and no signal, such as a WhatsApp
	// delivery report, is one the manifest reads nothing from. Answered 200 like any other.
	if len(event.Messages) == 0 && len(event.Skipped) == 0 && len(event.Signals) == 0 {
		s.logger.Info("a connector event carried no message", "connector", manifest.ID,
			"provider_app", app.ProviderAppID, "app_id", app.CustomerID)
	}
	if len(event.Messages) > 0 || len(event.Unread) > 0 {
		var unanswered *eventforward.Event
		if forwarding && !handled {
			unanswered = &forward
		}
		answered, err := s.channelBridge.Deliver(r.Context(), app, event.Messages, event.Unread, unanswered)
		if err != nil {
			writeFailure(w, r, err)
			return
		}
		handled = handled || answered
	}
	// The manifest reads no WhatsApp delivery report (value.statuses) or reaction, so they are read
	// here, on a provider app's route, whose customer the statuses' and reactions' messages are.
	// They are read after the messages, so a status that cannot be queued never holds a message
	// back. Statuses reads nothing on a deployment without ChatBridge.
	if manifest.ID == store.WhatsAppConnector && app.CustomerID != "" {
		if err := s.channelBridge.Statuses(r.Context(), app.CustomerID, body); err != nil {
			writeFailure(w, r, err)
			return
		}
		s.channelBridge.Reactions(r.Context(), app.CustomerID, body)
	}
	if forwarding {
		forward.Handled = handled
		if err := s.connectorEvents.Enqueue(r.Context(), forward); err != nil {
			writeFailure(w, r, err)
			return
		}
	}
	outcome = eventUnhandled
	if handled {
		outcome = eventHandled
	}
	w.WriteHeader(http.StatusOK)
}

// revokeAccount moves every connection of the account a signal names to
// needs_reauthorization, through the resolver, so the next Resolve on any router fails. Each
// identity part is matched where the manifest keeps it: an input, or a captured value. Only
// the connections whose grant the route's app issued move (issuedThrough). A connection a
// consent connected after the signal's time is left alone (core.Resolver.Revoke): a delivery
// Slack retried after the account reconnected.
func (s *Server) revokeAccount(ctx context.Context, m core.Manifest, signal core.Signal, app store.ConnectorOAuthClient) error {
	inputs, metadata := map[string]string{}, map[string]string{}
	for name, value := range signal.Identity {
		if slices.ContainsFunc(m.Inputs, func(in core.Input) bool { return in.Name == name }) {
			inputs[name] = value
		} else {
			metadata[name] = value
		}
	}
	connections, err := s.store.ConnectorConnections.SelectByIdentity(ctx, m.ID, inputs, metadata)
	if err != nil {
		return err
	}
	var refs []core.ConnectionRef
	for _, connection := range connections {
		if issuedThrough(m, connection, app) {
			refs = append(refs, core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID})
		}
	}
	for _, ref := range refs {
		// A connection deleted since the lookup has no grant left to end, so it counts as
		// revoked and the rest of the account's connections are still revoked on this
		// delivery. Revoke itself leaves one already needs_reauthorization as it is.
		err := s.connectorResolver.Revoke(ctx, ref, signal.Kind, signal.At)
		if err != nil && !errors.Is(err, store.ErrNoConnectorConnection) {
			return err
		}
	}
	if len(refs) > 0 {
		s.logger.Info("a provider ended connector grants", "connector", m.ID, "signal", signal.Kind, "connections", len(refs))
	}
	return nil
}

// issuedThrough is whether the route's app issued the connection's grant, since a provider
// app's event speaks only for its own grants. Stream's route (no app) also keeps the grants recorded
// with no client, which all came from Stream's app. A channel on a provider app's secret has
// no other app, so every grant of that app's customer is the app's.
func issuedThrough(m core.Manifest, connection store.ConnectorConnection, app store.ConnectorOAuthClient) bool {
	if app.CustomerID == "" {
		return connection.Client.Registration == core.ClientOperator || connection.Client.Registration == ""
	}
	if connection.CustomerID != app.CustomerID {
		return false
	}
	return m.Channel.Verifier.Secret == core.SecretProviderApp || connection.Client.ClientID == app.ClientID
}
