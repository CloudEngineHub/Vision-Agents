package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoChannels is what the channel paths say on a deployment that cannot hold the credentials.
// Sealing them needs a key encryption key, and without one there is nowhere safe to put a
// WhatsApp token, so the line is refused rather than stored in the clear.
var errNoChannels = notConfigured("channels", "this deployment cannot use channels")

// channelAccountNotFound is the error for a channel account that the app does not have.
func channelAccountNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the channel account with ID %q does not exist", quote.Value(id)))
}

// connectChannel stores an app's credentials for a line and says where its provider should
// deliver.
func (s *Server) connectChannel(ctx context.Context, request *connectChannelRequest) (*channelAccountResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	if s.secrets == nil {
		return nil, errNoChannels
	}
	body := request.Body
	kind := channels.Kind(body.Kind)
	number := strings.TrimSpace(body.Number)
	if !kind.Valid() {
		return nil, invalidRequest(fmt.Sprintf(`the channel kind %q is not valid: use "whatsapp", "sms" or "imessage"`, quote.Value(body.Kind)))
	}
	if message, ok := channelCredentialsComplaint(kind, body); !ok {
		return nil, invalidRequest(message)
	}
	// A number a vendor sells is the one the router can configure and bill, so an SMS line
	// has to be one the app actually holds rather than one it typed.
	if kind == channels.SMS {
		if message, ok := s.ownsNumber(ctx, customerID, number); !ok {
			return nil, invalidRequest(message)
		}
	}

	token, err := channelToken()
	if err != nil {
		return nil, err
	}
	account := store.ChannelAccount{
		CustomerID: customerID,
		Kind:       string(kind),
		E164:       number,
		AccountID:  strings.TrimSpace(value(body.AccountId)),
		Token:      token,
	}
	secrets := channels.Secrets{
		Token:     strings.TrimSpace(value(body.Token)),
		Signing:   strings.TrimSpace(value(body.Signing)),
		Challenge: strings.TrimSpace(value(body.Challenge)),
	}
	err = channels.Seal(ctx, s.secrets, s.dataKeys, &account, secrets)
	if err != nil {
		return nil, err
	}
	if err := s.store.ChannelAccounts.Upsert(ctx, &account); err != nil {
		return nil, err
	}

	rendered := s.toChannelAccount(account)
	// A number bought here can be pointed at this router without anybody visiting a
	// dashboard, so it is, and the reply says the line is ready. WhatsApp and iMessage have
	// no such call: their webhook is set where the app lives, which is why the URL is shown.
	if telnyx, ok := channels.Telnyx(nil); ok && kind == channels.SMS {
		// The credentials are already in hand, so nothing is opened again.
		line := channels.Account{
			Kind: kind, E164: number, AccountID: account.AccountID,
			Token: secrets.Token, Signing: secrets.Signing, Challenge: secrets.Challenge,
		}
		if err := telnyx.ConfigureMessaging(ctx, line, rendered.WebhookUrl); err != nil {
			// A request that never reached Telnyx names this router's network, not the app's account.
			if _, unreached := errors.AsType[*url.Error](err); unreached {
				return nil, err
			}
			s.logger.WarnContext(ctx, "Telnyx refused the webhook URL of a channel line", "error", err)
			return nil, invalidRequest(fmt.Sprintf("Telnyx did not set the webhook URL %q of the number: check token and account_id",
				rendered.WebhookUrl))
		}
		rendered.Delivering = true
	}
	return &channelAccountResponse{Body: rendered}, nil
}

// receiveChannelMessage is the unauthenticated webhook a channel's provider delivers to. The
// token in the path names the line, and each delivery is checked against the signing secret
// that line was connected with, so it is that provider or nobody.
func (s *Server) receiveChannelMessage(w http.ResponseWriter, r *http.Request) {
	if s.channels == nil {
		writeError(w, gone("this deployment cannot receive channel messages"))
		return
	}
	token := r.PathValue("token")
	// A GET is a provider checking the URL before it will deliver to it, which is WhatsApp's
	// way round: it asks for the verify token back along with a challenge to echo.
	if r.Method == http.MethodGet {
		writeChannelAnswer(w, s.channels.Challenge(r.Context(), token, r.URL.Query()))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, channels.MaxDeliveryBytes+1))
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the delivery"))
		return
	}
	if len(body) > channels.MaxDeliveryBytes {
		writeError(w, payloadTooLarge("the delivery must be 256 KiB or smaller"))
		return
	}
	writeChannelAnswer(w, s.channels.Receive(r.Context(), token, r.Header, body))
}

// writeChannelAnswer answers a delivery. A challenge is echoed as itself rather than as JSON,
// because that is what the provider compares against what it sent.
func writeChannelAnswer(w http.ResponseWriter, answer channels.Answer) {
	noteAnswered(w, answer.Status)
	if answer.Text != "" {
		writeChallenge(w, answer.Text)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.Status)
	_ = json.NewEncoder(w).Encode(answer.Body)
}

// linkChannelNumber mints a code somebody signed in texts from their phone to claim it. It is
// how an agent whose channels say identity: link learns which end user a number belongs to.
func (s *Server) linkChannelNumber(ctx context.Context, request *linkChannelRequest) (*channelLinkResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.channels == nil {
		return nil, errNoChannels
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.Body.ConfigId)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, errUnknownConfig)
	}
	if config.Channels.Lines.Identity != store.ChannelIdentityLink {
		return nil, invalidRequest(fmt.Sprintf(`the agent config %q identifies senders by phone number: set channels.identity to "link" first`, config.Name))
	}

	if failure, refused := refuseReservedUserID("user_id", request.Body.UserId); refused {
		return nil, failure
	}
	link, err := s.channels.Link(ctx, customerID, config.ID, request.Body.UserId)
	if err != nil {
		return nil, err
	}
	return &channelLinkResponse{Body: ChannelLink{Code: link.Code, ExpiresAt: link.ExpiresAt}}, nil
}

// listChannelAccounts returns the lines the app has connected. The credentials are not among
// them: they are sent once and never read back, the way a password is.
func (s *Server) listChannelAccounts(ctx context.Context, _ *struct{}) (*listChannelAccountsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	found, err := s.store.ChannelAccounts.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}
	listed := make([]ChannelAccount, 0, len(found))
	for _, account := range found {
		listed = append(listed, s.toChannelAccount(account))
	}
	return &listChannelAccountsResponse{Body: listed}, nil
}

// disconnectChannel drops a line's credentials, so nothing is delivered or sent on it again.
func (s *Server) disconnectChannel(ctx context.Context, request *disconnectChannelRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}

	found, err := s.store.ChannelAccounts.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}
	for _, account := range found {
		if account.ID != request.Id {
			continue
		}
		if err := s.store.ChannelAccounts.Delete(ctx, customerID, account.Kind, account.E164); err != nil {
			return nil, unknownOr(err, store.ErrUnknownChannelAccount, channelAccountNotFound(request.Id))
		}
		return nil, nil
	}
	return nil, channelAccountNotFound(request.Id)
}

// ownsNumber reports whether a number is one this app bought here.
func (s *Server) ownsNumber(ctx context.Context, customerID, number string) (string, bool) {
	held, err := s.store.PhoneNumbers.GetByE164(ctx, customerID, number)
	if err != nil {
		return fmt.Sprintf("the app has no phone number %q: buy it with POST /v1/phone/numbers first", quote.Value(number)), false
	}
	// Text messages are sent through Telnyx, so a line is a number Telnyx holds for the app.
	if held.Vendor != channels.Vendor(channels.SMS) {
		return fmt.Sprintf("the phone number %q is from the provider %q: an sms line must be a Telnyx number", quote.Value(number), held.Vendor), false
	}
	for _, capability := range held.Capabilities {
		if capability == string(phone.SMS) {
			return "", true
		}
	}
	return fmt.Sprintf("the phone number %q cannot send text messages", quote.Value(number)), false
}

// channelCredentialsComplaint reports what a line is missing, if anything. What each channel
// needs is the provider's, and saying so here is what keeps a half-connected line from being
// stored and then failing on the first message.
func channelCredentialsComplaint(kind channels.Kind, body ConnectChannelRequest) (string, bool) {
	switch kind {
	case channels.WhatsApp:
		switch {
		case value(body.AccountId) == "":
			return "account_id must be set for a whatsapp line: use the phone number ID from Meta", false
		case value(body.Token) == "":
			return "token must be set for a whatsapp line: use a Meta access token of the WhatsApp Business account", false
		case value(body.Signing) == "":
			return "signing must be set for a whatsapp line: use the app secret that Meta signs deliveries with", false
		case value(body.Challenge) == "":
			return "challenge must be set for a whatsapp line: use the verify token of the Meta webhook setup", false
		}
	case channels.IMessage:
		switch {
		case value(body.Token) == "":
			return "token must be set for an imessage line: use the API key of the iMessage provider", false
		case value(body.Signing) == "":
			return "signing must be set for an imessage line: use the whsec_ secret that the iMessage provider signs deliveries with", false
		}
	case channels.SMS:
		switch {
		case value(body.Token) == "":
			return "token must be set for an sms line: use a Telnyx API key", false
		case value(body.Signing) == "":
			return "signing must be set for an sms line: use the Telnyx public key for the signatures of deliveries", false
		}
	}
	return "", true
}

// toChannelAccount renders a line for the wire, with the URL its provider delivers to. That
// URL is the point of connecting: it is what is pasted into Meta's or Linq's setup.
func (s *Server) toChannelAccount(account store.ChannelAccount) ChannelAccount {
	rendered := ChannelAccount{
		Id:         account.ID,
		Kind:       ChannelKind(account.Kind),
		Number:     account.E164,
		WebhookUrl: strings.TrimSuffix(s.publicURL, "/") + channels.HookPath + account.Token,
		CreatedAt:  account.CreatedAt,
		UpdatedAt:  account.UpdatedAt,
	}
	rendered.AccountId = optional(account.AccountID)
	return rendered
}

// channelsComplaint reports what is wrong with the lines a config names, if anything.
//
// A line has to be one the app connected, because the credentials are what makes it
// answerable, and it has to be a line no other agent has claimed: two agents on one number
// would both answer every message to it.
func (s *Server) channelsComplaint(ctx context.Context, config store.AgentConfig) (string, bool, error) {
	unconnected, message, ok, err := s.channelsWarnings(ctx, config)
	if err != nil || !ok {
		return message, false, err
	}
	if len(unconnected) > 0 {
		return unconnected[0], false, nil
	}
	return "", true, nil
}

// channelsWarnings is channelsComplaint for a sync, which stores a line the app has not
// connected yet and says so: a provider can take days to approve a number, and the repo
// declaring it should not stop syncing meanwhile. Nothing answers on such a line until
// it is connected, since a message arrives through the connected account. err is a store
// failure, which is the router's and not the caller's to correct.
func (s *Server) channelsWarnings(ctx context.Context, config store.AgentConfig) ([]string, string, bool, error) {
	named := config.Channels.Lines.Lines()
	if len(named) == 0 {
		return nil, "", true, nil
	}
	if identity := config.Channels.Lines.Identity; identity != store.ChannelIdentityPhone && identity != store.ChannelIdentityLink {
		return nil, `channels.identity must be "phone" or "link"`, false, nil
	}
	var unconnected []string
	for _, kind := range channels.Kinds {
		number, ok := named[string(kind)]
		if !ok {
			continue
		}
		if _, err := s.store.ChannelAccounts.GetByNumber(ctx, config.CustomerID, string(kind), number); errors.Is(err, store.ErrUnknownChannelAccount) {
			unconnected = append(unconnected, fmt.Sprintf("the number %q in channels.%s is not connected: connect it with POST /v1/agents/channels",
				quote.Value(number), kind))
		} else if err != nil {
			return nil, "", false, err
		}
		claimed, found, err := s.store.ConfigOnChannel(ctx, config.CustomerID, string(kind), number)
		if err != nil {
			return nil, "", false, err
		}
		if found && claimed.ID != config.ID {
			return nil, fmt.Sprintf("the number %q in channels.%s is already in use by the agent config %q", quote.Value(number), kind, claimed.Name), false, nil
		}
	}
	return unconnected, "", true, nil
}

// toStoreChannels reads the lines a caller named, defaulting how a sender is identified.
func toStoreChannels(declared *AgentChannels) store.AgentChannels {
	if declared == nil {
		return store.AgentChannels{}
	}
	named := store.AgentChannels{
		WhatsApp: toStoreChannelLine(declared.Whatsapp),
		SMS:      toStoreChannelLine(declared.Sms),
		IMessage: toStoreChannelLine(declared.Imessage),
	}
	if len(named.Lines()) == 0 {
		return store.AgentChannels{}
	}
	// A number nobody has tied to an end user is a person of their own, which is what an
	// agent that keeps nothing personal wants and the safe thing for one that does.
	named.Identity = store.ChannelIdentityPhone
	if declared.Identity != nil {
		named.Identity = string(*declared.Identity)
	}
	return named
}

func toStoreChannelLine(line *ChannelLineRequest) *store.ChannelLine {
	if line == nil || strings.TrimSpace(line.Number) == "" {
		return nil
	}
	return &store.ChannelLine{Number: strings.TrimSpace(line.Number)}
}

// renderedChannels is a config's lines as the API shows them, or nothing for none.
func renderedChannels(named store.AgentChannels) *AgentChannels {
	if len(named.Lines()) == 0 {
		return nil
	}
	identity := ChannelIdentity(named.Identity)
	return &AgentChannels{
		Whatsapp: renderedChannelLine(named.WhatsApp),
		Sms:      renderedChannelLine(named.SMS),
		Imessage: renderedChannelLine(named.IMessage),
		Identity: &identity,
	}
}

func renderedChannelLine(line *store.ChannelLine) *ChannelLineRequest {
	if line == nil {
		return nil
	}
	return &ChannelLineRequest{Number: line.Number}
}

// AgentChannels are the lines an agent answers on outside a Stream Chat channel.
type AgentChannels struct {
	Whatsapp *ChannelLineRequest `json:"whatsapp,omitempty"`
	Sms      *ChannelLineRequest `json:"sms,omitempty"`
	Imessage *ChannelLineRequest `json:"imessage,omitempty"`
	Identity *ChannelIdentity    `json:"identity,omitempty"`
}

func (*AgentChannels) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The phone lines of the agent, in addition to its Stream Chat channel. " +
		"Only one agent config can use a number."
	return schema
}

// ChannelLineRequest is one line an agent is reachable on.
type ChannelLineRequest struct {
	Number string `json:"number" minLength:"2" maxLength:"20" doc:"The phone number of the line, in E.164 format. The app must connect the number with POST /v1/agents/channels first. A sync stores a number that is not connected, with a warning. The agent answers on it only after the app connects it."`
}

// ChannelIdentity is how a sender on a channel becomes an end user.
type ChannelIdentity string

func (ChannelIdentity) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ChannelIdentity",
		"How the router identifies the sender of a message. "+
			"With phone, each phone number is an end user with the user ID phone:<number>. The agent answers all senders. "+
			"With link, the agent answers only a number that an end user linked with a code from POST /v1/agents/channels/links. "+
			"Defaults to phone.",
		store.ChannelIdentityPhone, store.ChannelIdentityLink)
}

// ChannelKind is which channel a line carries.
type ChannelKind string

func (ChannelKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ChannelKind",
		"The kind of a phone line.",
		string(channels.WhatsApp), string(channels.SMS), string(channels.IMessage))
}

// ChannelAccount is one line the app has connected.
type ChannelAccount struct {
	Id     string      `json:"id"`
	Kind   ChannelKind `json:"kind"`
	Number string      `json:"number" doc:"The phone number of the line, in E.164 format."`
	// AccountId is shown because it is the provider's own name for the line, which is what
	// an operator matches against their dashboard. The credentials are not.
	AccountId  *string `json:"account_id,omitempty" doc:"The ID of the line at the provider, for example the phone number ID of WhatsApp."`
	WebhookUrl string  `json:"webhook_url" doc:"The URL where the provider must send the messages of the line. For whatsapp and imessage, set it in the webhook setup of the provider. For sms, the router sets it at Telnyx."`
	// Delivering says the router finished the setup itself, which only Telnyx allows.
	Delivering bool      `json:"delivering" doc:"If true, the router set the webhook URL at the provider. Only the response of connectChannel can have the value true."`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (*ChannelAccount) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A phone line of the app: its number and the URL where its provider sends messages. " +
		"It does not include the credentials."
	return schema
}

// ConnectChannelRequest is the credentials for one line.
type ConnectChannelRequest struct {
	Kind   string `json:"kind" minLength:"1" doc:"The kind of the line. Available kinds: \"whatsapp\", \"sms\", \"imessage\"."`
	Number string `json:"number" minLength:"2" maxLength:"20" doc:"The phone number of the line, in E.164 format. For sms, it must be a number that the app bought with POST /v1/phone/numbers."`
	// The credentials are named for what they do, because the three providers need the same
	// things under their own names.
	AccountId *string `json:"account_id,omitempty" doc:"The ID of the line at the provider. For whatsapp, it must be set to the phone number ID from Meta."`
	Token     *string `json:"token,omitempty" doc:"The key that the router uses to send messages: a Meta access token for whatsapp, a Telnyx API key for sms, or the API key of the iMessage provider for imessage. It must be set."`
	Signing   *string `json:"signing,omitempty" doc:"The secret that the provider signs messages with: the Meta app secret for whatsapp, the Telnyx public key for sms, or the whsec_ secret for imessage. It must be set."`
	Challenge *string `json:"challenge,omitempty" doc:"The verify token of the Meta webhook setup. It must be set for whatsapp."`
}

func (*ConnectChannelRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The credentials of a phone line of the app."
	return schema
}

type connectChannelRequest struct {
	Body ConnectChannelRequest
}

type channelAccountResponse struct {
	Body ChannelAccount
}

type listChannelAccountsResponse struct {
	Body []ChannelAccount
}

type disconnectChannelRequest struct {
	Id string `path:"id" doc:"The ID of the channel account."`
}

// registerChannels declares the channel account operations. They are server-side only: they
// carry a provider's credentials, which an end user's device has no business holding.
func (s *Server) registerChannels(route *apirouting.Router) {
	route.Post("/agents/channels", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "connectChannel",
		Summary:     "Connect a channel line",
		Description: "Stores the credentials of a WhatsApp, SMS or iMessage line of the app, and returns the URL where the provider must send messages. " +
			"To make an agent answer on the line, set the number under channels in its agent config. " +
			"If the line is already connected, the request replaces its credentials. The webhook URL does not change. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The line and its webhook URL"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.connectChannel))
	route.Get("/agents/channels", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listChannelAccounts",
		Summary:     "List channel lines",
		Description: "Lists the connected lines of the app, oldest first. The response does not include the credentials. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The lines"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listChannelAccounts))
	route.Delete("/agents/channels/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "disconnectChannel",
		Summary:       "Disconnect a channel line",
		Description:   "Deletes the credentials of a line. The router then does not receive or send messages on the line. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "Disconnected"}},
		Errors:        []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.disconnectChannel))
	route.Post("/agents/channels/links", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "linkChannelNumber",
		Summary:     "Create a link code",
		Description: "Creates a code that links a phone number to an end user. " +
			"When the end user sends the code to the agent from a phone number, the number belongs to this end user. " +
			"The agent config must have channels.identity set to link. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The code and its expiry time"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.linkChannelNumber))
}

// ChannelLink is a code somebody texts to claim their number.
type ChannelLink struct {
	Code      string    `json:"code" doc:"The code for the end user. The end user sends it to the agent from the phone number to link."`
	ExpiresAt time.Time `json:"expires_at" doc:"The time when the code expires."`
}

func (*ChannelLink) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A code that links a phone number to an end user, for one agent config."
	return schema
}

type linkChannelRequest struct {
	Body LinkChannelRequest
}

// LinkChannelRequest asks for a code on behalf of somebody signed in.
type LinkChannelRequest struct {
	ConfigId string `json:"config_id" minLength:"1" doc:"The ID of the agent config."`
	UserId   string `json:"user_id" minLength:"1" doc:"The ID of the end user who gets the phone number."`
}

type channelLinkResponse struct {
	Body ChannelLink
}

// channelToken is a webhook's path segment.
func channelToken() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", stack.Wrap(err)
	}
	return hex.EncodeToString(raw), nil
}
