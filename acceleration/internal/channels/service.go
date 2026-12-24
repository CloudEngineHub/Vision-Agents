package channels

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// runTimeout bounds the turn one message earns.
const runTimeout = 10 * time.Minute

// settleGap is how long the agent stays quiet, with nothing left to do, before a message is
// taken as answered.
const settleGap = 2 * time.Second

// LinkValidFor is how long a code to claim a number is good for.
const LinkValidFor = 15 * time.Minute

// maxLinkFailures is the most messages claiming no code that one number may text a line in a
// window of LinkValidFor, and maxLineLinkFailures the most from every number together. Past
// either, no code is claimed there until the next window: a code is six digits, so without
// them it could be guessed from one number or from many.
const (
	maxLinkFailures     = 5
	maxLineLinkFailures = 20
)

// releaseTimeout bounds giving a counted code back: it runs detached from the message's context,
// so a router shutting down after the code was counted does not leave it counted to the end of the
// window, and a database that does not answer cannot hold the turn. The 2 s is that of the
// store's credentialDetachedTimeout for a single write, unmeasured here.
const releaseTimeout = 2 * time.Second

// Options configures a Service. Store, Sessions and Secrets are required.
type Options struct {
	Store    *store.Store
	Sessions *session.Manager
	// Secrets opens the credentials a connected line was stored with.
	Secrets *auth.Sealer
	// DataKeys opens the credentials sealed under an app's data key, and with sealing on moves
	// the ones that opened under the router's key to the app's data key. Nil when no KMS key
	// wraps data keys.
	DataKeys *appkeys.Keys
	// Transport reaches the providers. Nil is http.DefaultClient.
	Transport *http.Client
	// Gate keeps the agent from writing to somebody who opted out, or past the sandbox.
	Gate *dlc.Gate
	// Recorder files every message that arrives and every one sent as a row, priced by its
	// channel, direction and country. Nil records none.
	Recorder *routing.Recorder
	// Tasks enqueues inbound channel messages onto the shared async runtime so answering
	// survives restarts instead of running on fire-and-forget goroutines.
	Tasks  tasks.Manager
	Logger *slog.Logger
}

// Service answers what arrives on an app's channels.
type Service struct {
	store     *store.Store
	sessions  *session.Manager
	secrets   *auth.Sealer
	dataKeys  *appkeys.Keys
	transport *http.Client
	gate      *dlc.Gate
	recorder  *routing.Recorder
	tasks     tasks.Manager
	logger    *slog.Logger

	// mu guards answering, keyed by who is writing: two messages from one person are
	// answered one after the other, since both carry on the same conversation.
	mu      sync.Mutex
	turns   map[string]*holder
	ctx     context.Context
	cancel  context.CancelFunc
	working sync.WaitGroup
}

// Answer is what a delivery to a webhook is answered with, which is not what the agent says:
// that goes back over the channel, not in this response.
type Answer struct {
	Status int
	Body   any
	// Text is answered instead of Body when it is set, which the challenge a provider
	// checks a webhook with needs: it is echoed back as itself, not as JSON.
	Text string
}

// New validates the options and returns a Service.
func New(options Options) (*Service, error) {
	if options.Store == nil {
		return nil, errors.New("channels: a database is required")
	}
	if options.Sessions == nil {
		return nil, errors.New("channels: a session manager is required")
	}
	if options.Secrets == nil {
		return nil, errors.New("channels: a key encryption key is required to open a line's credentials")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		store:      options.Store,
		sessions:   options.Sessions,
		secrets:    options.Secrets,
		dataKeys:   options.DataKeys,
		transport:  options.Transport,
		gate:       options.Gate,
		recorder:  options.Recorder,
		tasks:     options.Tasks,
		logger:    options.Logger,
		turns:      map[string]*holder{},
		ctx:        ctx,
		cancel:     cancel,
	}, nil
}

// Close stops answering and waits for the turns already running to finish.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.cancel()
	s.working.Wait()
}

// Challenge answers the GET a provider checks a webhook with before it delivers to it.
// WhatsApp is the one that does this: it asks for the verify token back along with a
// challenge to echo, so an URL cannot be pointed at somebody else's router. Any other line
// agrees to none.
func (s *Service) Challenge(ctx context.Context, token string, query url.Values) Answer {
	line, _, err := s.line(ctx, token)
	if err != nil {
		return s.unread(err)
	}
	return webhookCheck(line, query)
}

// webhookCheck answers a line's webhook check as the whatsapp connector's events URL answers
// one, with the line's verify token.
func webhookCheck(line Account, query url.Values) Answer {
	rule := core.ChannelRule{Handshake: core.HandshakeHubChallenge}
	challenge, agreed := rule.AnswerHandshake(query, line.Challenge)
	if line.Kind != WhatsApp || !agreed {
		return Answer{Status: http.StatusForbidden, Body: failure("the line does not accept this webhook check")}
	}
	return Answer{Status: http.StatusOK, Text: challenge}
}

// Receive answers one delivery: every message in it that has not been seen before earns a
// turn, in the background, since the provider is waiting on this request and a model takes
// seconds.
func (s *Service) Receive(ctx context.Context, token string, header http.Header, body []byte) Answer {
	line, account, err := s.line(ctx, token)
	if err != nil {
		return s.unread(err)
	}
	provider, ok := For(line.Kind, s.transport)
	if !ok {
		return Answer{Status: http.StatusGone, Body: failure(fmt.Sprintf("the channel kind %q is not available", line.Kind))}
	}
	if err := provider.Verify(line, header, body, time.Now()); err != nil {
		return Answer{Status: http.StatusUnauthorized, Body: failure(err.Error())}
	}
	activity.NoteCustomer(ctx, account.CustomerID, activity.AreaPhoneSMS)

	delivered, err := provider.Parse(body)
	if err != nil {
		return Answer{Status: http.StatusBadRequest, Body: failure(err.Error())}
	}
	for _, message := range delivered {
		fresh, err := s.claim(ctx, account, message)
		if err != nil {
			s.logger.Error("could not claim a channel delivery", "app_id", account.CustomerID, "error", err)
			return Answer{Status: http.StatusInternalServerError, Body: failure(somethingWentWrong)}
		}
		// A provider that did not hear back in time sends the same message again. Answering
		// it twice is the agent talking over itself, so a message already taken is dropped.
		if !fresh {
			continue
		}
		// Files with no words are billed, and there is nothing in them for the agent to answer.
		if message.Text == "" {
			continue
		}
		if s.tasks != nil {
			task := channelstasks.AnswerMessage{
				AccountID: account.ID,
				Kind:      string(message.Kind),
				MessageID: message.ID,
				From:      message.From,
				To:        message.To,
				Thread:    message.Thread,
				Group:     message.Group,
				Name:      message.Name,
				Text:      message.Text,
				Media:     message.Media,
			}
			if _, err := s.tasks.Publish(ctx, task,
				tasks.WithTaskID("channel-msg:"+account.ID+":"+message.ID)); err != nil && !errors.Is(err, tasks.ErrTaskIDConflict) {
				// Release the delivery claim so the provider's retry after 503 is not
				// dropped as already taken.
				if forgetErr := s.store.ChannelDeliveries.Forget(context.WithoutCancel(ctx), account.ID, message.ID); forgetErr != nil {
					s.logger.Error("could not release channel delivery claim after enqueue failure",
						"app_id", account.CustomerID, "message", message.ID, "error", forgetErr)
				}
				s.logger.Error("could not enqueue inbound channel message", "app_id", account.CustomerID, "message", message.ID, "error", err)
				return Answer{Status: http.StatusServiceUnavailable, Body: failure(somethingWentWrong)}
			}
			continue
		}
		s.working.Add(1)
		go func(message Message) {
			defer s.working.Done()
			s.answer(s.ctx, account, line, provider, message)
		}(message)
	}
	return Answer{Status: http.StatusAccepted, Body: map[string]string{}}
}

// AnswerAsyncMessage handles a channels:answer_message async task by reloading the line
// credentials by account ID (keeping webhook tokens and provider credentials out of task
// payloads) and answering on the task's context.
func (s *Service) AnswerAsyncMessage(ctx context.Context, task channelstasks.AnswerMessage) error {
	line, account, err := s.lineByID(ctx, task.AccountID)
	if err != nil {
		if errors.Is(err, errNoLine) || errors.Is(err, errUnopened) {
			return tasks.SkipRetry(fmt.Errorf("channels: resolve line for async message: %w", err))
		}
		return fmt.Errorf("channels: resolve line for async message: %w", err)
	}
	provider, ok := For(line.Kind, s.transport)
	if !ok {
		return tasks.SkipRetry(fmt.Errorf("channels: unknown channel kind %q", line.Kind))
	}
	msg := Message{
		Kind:   Kind(task.Kind),
		ID:     task.MessageID,
		From:   task.From,
		To:     task.To,
		Thread: task.Thread,
		Group:  task.Group,
		Name:   task.Name,
		Text:   task.Text,
		Media:  task.Media,
	}
	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	defer cancel()
	s.answer(runCtx, account, line, provider, msg)
	return nil
}

// Link mints a code somebody signed in may text from their phone to claim it. It is how an
// agent that keeps something personal learns which end user a number belongs to.
func (s *Service) Link(ctx context.Context, customerID, configID, userID string) (store.ChannelLink, error) {
	link := store.ChannelLink{
		CustomerID: customerID,
		ConfigID:   configID,
		UserID:     userID,
		ExpiresAt:  time.Now().UTC().Add(LinkValidFor),
	}
	if err := s.store.ChannelLinks.Insert(ctx, &link, linkCode); err != nil {
		return store.ChannelLink{}, err
	}
	return link, nil
}

// Notice is a message sent to one end user on a channel, first, rather than
// as an answer: who it is for, on which agent's line, and what it says and
// carries.
type Notice struct {
	CustomerID string
	ConfigID   string
	Kind       Kind
	UserID     string
	Text       string
	// Files are what the agent's code made, sent by URL as a reply's files are.
	Files []sandbox.Attachment
}

// whatsappWindow is how long after somebody last wrote WhatsApp lets a line
// write first. Outside it only a pre-approved template may open, which this
// router does not send, so the write is refused and the caller falls back.
const whatsappWindow = 24 * time.Hour

// ErrUnreachable is a notice the channel would refuse its user now: they never wrote on it, opted
// out or are outside its window, or the agent has no line there. dlc.ErrUnpaid is the organization
// that may not pay for the text. Any other error is the router's own.
var ErrUnreachable = errors.New("channels: the user cannot be reached on this channel")

// Notify sends text and files to one end user on a channel they already talk to the
// agent on, over the line that agent answers on there.
//
// Everything that keeps an answer from going out keeps a first message from
// going out, and for the same reasons: the gate refuses a number that opted
// out, a sandboxed app counts the message against its day, and WhatsApp is
// written only inside the day after the person last wrote, because outside
// it Meta wants a template this router does not send. A refusal is an error
// like any other, which is what a caller with another channel falls back on.
func (s *Service) Notify(ctx context.Context, notice Notice) error {
	reply := Reply{Text: notice.Text, Files: filesOf(notice.Files)}
	if reply.Empty() {
		return stack.Wrap(errors.New("channels: there is nothing to send"))
	}
	line, thread, address, provider, err := s.reach(ctx, notice)
	if err != nil {
		return err
	}
	// Who a text or a WhatsApp message goes to is its thread; an iMessage chat is in no
	// country, and costs the same wherever it is.
	to := thread
	attribution := routing.AttributionFrom(ctx)
	if attribution.APIKey == "" {
		attribution.APIKey = OriginNotice
	}
	owner := routing.Owner{CustomerID: notice.CustomerID, Attribution: attribution}
	err = s.deliver(ctx, line, provider, to, thread, reply, owner)
	// A notice partly sent, such as words whose file was refused, is sent: a caller trying
	// again would send its words twice.
	var partly partlySent
	if errors.As(err, &partly) {
		s.logger.Warn("a notice went out without all of its files", "channel", line.Kind,
			"number", line.E164, "error", err)
	} else if err != nil {
		return stack.Wrap(err)
	}
	s.gate.Sent(ctx, notice.CustomerID, string(notice.Kind), address)
	return nil
}

// Reachable says whether Notify would send to the notice's user now, its text aside. A
// caller that pays for the text, such as a turn the agent runs to write it, asks first.
func (s *Service) Reachable(ctx context.Context, notice Notice) error {
	_, _, _, _, err := s.reach(ctx, notice)
	return err
}

// reach is the line, chat and provider a notice goes out on, and the person it reaches, or why
// it may not.
func (s *Service) reach(ctx context.Context, notice Notice) (Account, string, string, Provider, error) {
	if !notice.Kind.Valid() {
		return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("channels: no channel called %s", notice.Kind))
	}
	identity, err := s.store.ContactMapEntries.GetByUser(ctx, notice.CustomerID, notice.ConfigID,
		string(notice.Kind), notice.UserID)
	if errors.Is(err, store.ErrNoContact) {
		return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: the user has never written on %s", ErrUnreachable, notice.Kind))
	}
	if err != nil {
		return Account{}, "", "", nil, stack.Wrap(err)
	}
	config, err := s.store.AgentConfigs.Get(ctx, notice.CustomerID, notice.ConfigID)
	if err != nil {
		return Account{}, "", "", nil, stack.Wrap(err)
	}
	number := config.Channels.Lines.Lines()[string(notice.Kind)]
	if number == "" {
		return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: the agent answers on no %s line", ErrUnreachable, notice.Kind))
	}
	account, err := s.store.ChannelAccounts.GetByNumber(ctx, notice.CustomerID, string(notice.Kind), number)
	if errors.Is(err, store.ErrUnknownChannelAccount) {
		return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: the %s line %s is not connected", ErrUnreachable, notice.Kind, number))
	}
	if err != nil {
		return Account{}, "", "", nil, stack.Wrap(err)
	}
	line, err := s.open(ctx, account)
	if err != nil {
		return Account{}, "", "", nil, stack.Wrap(err)
	}
	if err := s.gate.Allow(ctx, notice.CustomerID, string(notice.Kind), identity.Address); err != nil {
		if errors.Is(err, dlc.ErrRefused) {
			err = fmt.Errorf("%w: %w", ErrUnreachable, err)
		}
		return Account{}, "", "", nil, err
	}
	if notice.Kind == WhatsApp {
		last, err := s.store.ChannelDeliveries.LastAt(ctx, account.ID, identity.Address)
		if err != nil {
			return Account{}, "", "", nil, stack.Wrap(err)
		}
		switch {
		case last.IsZero():
			return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: %s has never written on WhatsApp, "+
				"so there is no window to write first in", ErrUnreachable, identity.Address))
		case time.Since(last) > whatsappWindow:
			return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: %s last wrote over a day ago, "+
				"outside WhatsApp's window for writing first", ErrUnreachable, identity.Address))
		}
	}
	thread := identity.Address
	if notice.Kind == IMessage {
		thread = identity.Thread
		if thread == "" {
			return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("%w: there is no iMessage chat with %s to write to", ErrUnreachable, identity.Address))
		}
	}
	provider, ok := For(notice.Kind, s.transport)
	if !ok {
		return Account{}, "", "", nil, stack.Wrap(fmt.Errorf("channels: no channel called %s", notice.Kind))
	}
	return line, thread, identity.Address, provider, nil
}

// SecretsRecord is the record label of a line's credentials in the appkeys counters.
const SecretsRecord = "channel_account"

// init serves the channel_account series of the appkeys counters at 0 from the router's start,
// so dashboards and alerts find them before the first line is sealed or opened under the
// router's key.
func init() { appkeys.StartCounting(SecretsRecord) }

// Seal encrypts a line's credentials and stores the blob and the version of the key that sealed it in
// account. With data key sealing on, it uses the app's data key and binds the blob to the line. With
// sealing off, or while KMS is unavailable, it uses the router's key and binds the blob to the customer
// only, so a rollback to the old build can still open it.
func Seal(ctx context.Context, sealer *auth.Sealer, keys *appkeys.Keys, account *store.ChannelAccount, secrets Secrets) error {
	raw, err := json.Marshal(secrets)
	if err != nil {
		return stack.Wrap(err)
	}
	sealed, err := keys.SealRecord(ctx, secretsRecord(*account), raw, lineAAD(*account),
		func() ([]byte, int, error) {
			blob, err := sealer.SealWithAAD(string(raw), []byte(account.CustomerID))
			return blob, sealer.CurrentVersion(), err
		})
	if err != nil {
		return err
	}
	account.SecretsSealed, account.SecretsKEKVersion, account.SecretsDataKeyVersion =
		sealed.Blob, sealed.KEKVersion, sealed.DataKeyVersion
	return nil
}

// Open returns the credentials a line was stored with. Under the app's data key every line is bound to
// itself, so a blob moved to another row does not open. Under the router's key, Open tries the line's own
// binding (secretsAAD) first, then the customer-only binding, and counts each line that needed the second.
func Open(ctx context.Context, secrets *auth.Sealer, keys *appkeys.Keys, stored store.ChannelAccount) (Account, error) {
	account, _, err := open(ctx, secrets, keys, stored)
	return account, err
}

// open does what Open does and also returns the credentials as raw JSON, so the caller can seal them again under the app's data key.
func open(ctx context.Context, secrets *auth.Sealer, keys *appkeys.Keys, stored store.ChannelAccount) (Account, []byte, error) {
	account := Account{
		Kind:      Kind(stored.Kind),
		E164:      stored.E164,
		AccountID: stored.AccountID,
	}
	if secrets == nil || len(stored.SecretsSealed) == 0 {
		return account, nil, stack.Wrap(errors.New("channels: this line has no stored credentials"))
	}
	dataKeyVersion := secretsDataKeyVersion(stored)
	raw, err := keys.OpenRecord(ctx, secretsRecord(stored), dataKeyVersion, stored.SecretsSealed, lineAAD(stored),
		func() ([]byte, error) {
			raw, err := secrets.OpenWithLegacyAAD(stored.SecretsSealed, lineAAD(stored), []byte(stored.CustomerID),
				stored.SecretsKEKVersion, SecretsRecord)
			return []byte(raw), err
		})
	if err != nil && dataKeyVersion != nil {
		// The cause can name the KMS key or a setting, and a scheduled delivery stores this
		// error's text, so the cause goes only to the log.
		slog.ErrorContext(ctx, "could not open a channel line's credentials under the app's data key",
			"app_id", stored.CustomerID, "account_id", stored.ID, "error", err)
		if errors.Is(err, appkeys.ErrDoesNotOpen) {
			return account, nil, stack.Wrap(errUnopened)
		}
		return account, nil, stack.Wrap(errKeysUnavailable)
	}
	if err != nil {
		return account, nil, err
	}
	var opened Secrets
	if err := json.Unmarshal(raw, &opened); err != nil {
		return account, nil, stack.Wrap(err)
	}
	account.Token = opened.Token
	account.Signing = opened.Signing
	account.Challenge = opened.Challenge
	return account, raw, nil
}

// open opens a line's credentials, and with sealing on moves the ones that opened under the
// router's key to the app's data key. A failed move is logged and leaves the row as it was, since
// the credentials opened and the line can still be used.
func (s *Service) open(ctx context.Context, stored store.ChannelAccount) (Account, error) {
	account, raw, err := open(ctx, s.secrets, s.dataKeys, stored)
	if err != nil || secretsDataKeyVersion(stored) != nil {
		return account, err
	}
	sealed, err := s.dataKeys.ResealRecord(ctx, secretsRecord(stored), raw, lineAAD(stored))
	// ResealRecord returns no version when sealing is off or the router has no data keys, so there is nothing to write.
	if err == nil && sealed.DataKeyVersion != nil {
		_, err = s.store.ChannelAccounts.Reseal(ctx, stored, sealed.Blob, *sealed.DataKeyVersion)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "left a channel line's credentials under the router's key, since they could not "+
			"be sealed again under the app's data key", "app_id", stored.CustomerID, "account_id", stored.ID, "error", err)
	}
	return account, nil
}

// secretsDataKeyVersion returns the version of the app's data key that sealed the line's credentials,
// or nil when the router's key sealed them. A row with a SecretsKEKVersion counts as sealed under the
// router's key even if it still has a data key version. An older build wrote new credentials over the
// row and left that version as it was.
func secretsDataKeyVersion(stored store.ChannelAccount) *int {
	if stored.SecretsKEKVersion != 0 {
		return nil
	}
	return stored.SecretsDataKeyVersion
}

// secretsRecord is a line's credentials as the appkeys counters and log lines name them. A line
// being connected has no id yet, so its log lines name the channel and the number instead.
func secretsRecord(account store.ChannelAccount) appkeys.Record {
	attrs := []slog.Attr{slog.String("account_id", account.ID)}
	if account.ID == "" {
		attrs = []slog.Attr{slog.String("channel", account.Kind), slog.String("number", account.E164)}
	}
	return appkeys.Record{Kind: SecretsRecord, CustomerID: account.CustomerID, Attrs: attrs}
}

// lineAAD is secretsAAD of the account's line.
func lineAAD(account store.ChannelAccount) []byte {
	return secretsAAD(account.CustomerID, account.Kind, account.E164)
}

// secretsAAD binds a line's sealed credentials to the line: its customer, channel and number. We use
// these and not the row id, since no two live lines share them (channel_accounts_line_idx) and a
// reconnect keeps them, while the row id is not known until Upsert returns. Each part is length-prefixed,
// as in pgsealed's credentialsAAD, so two lines never give the same bytes. Change v1 when the layout
// changes. Under the app's data key this is the row's part of the record's AAD.
func secretsAAD(customerID, kind, e164 string) []byte {
	return fmt.Appendf(nil, "accelerate:channel-secrets:v1:%d:%s:%d:%s:%d:%s",
		len(customerID), customerID, len(kind), kind, len(e164), e164)
}

// line opens the credentials of the account a delivery is addressed to.
func (s *Service) line(ctx context.Context, token string) (Account, store.ChannelAccount, error) {
	account, err := s.store.ChannelAccounts.GetByToken(ctx, token)
	if errors.Is(err, store.ErrUnknownChannelAccount) {
		return Account{}, store.ChannelAccount{}, errNoLine
	}
	if err != nil {
		return Account{}, store.ChannelAccount{}, err
	}
	return s.openAccount(ctx, account)
}

// lineByID opens the credentials of the account with id (used by async task workers so
// webhook secret tokens are never stored in Redis task payloads).
func (s *Service) lineByID(ctx context.Context, id string) (Account, store.ChannelAccount, error) {
	account, err := s.store.ChannelAccounts.GetByID(ctx, id)
	if errors.Is(err, store.ErrUnknownChannelAccount) {
		return Account{}, store.ChannelAccount{}, errNoLine
	}
	if err != nil {
		return Account{}, store.ChannelAccount{}, err
	}
	return s.openAccount(ctx, account)
}

func (s *Service) openAccount(ctx context.Context, account store.ChannelAccount) (Account, store.ChannelAccount, error) {
	line, err := s.open(ctx, account)
	// open already logged the cause of these two errors.
	if errors.Is(err, errKeysUnavailable) || errors.Is(err, errUnopened) {
		return Account{}, account, err
	}
	if err != nil {
		s.logger.Error("could not open a channel line's credentials", "app_id", account.CustomerID,
			"channel", account.Kind, "error", err)
		return Account{}, account, errUnopened
	}
	return line, account, nil
}

// somethingWentWrong is what a provider is told of a failure of ours, which it retries.
const somethingWentWrong = "something went wrong"

var (
	errNoLine   = errors.New("no line is connected at this webhook URL")
	errUnopened = errors.New("the router cannot read the credentials of the line: connect the line again")
	// errKeysUnavailable is a line under the app's data key that could not be opened because KMS
	// failed or this router has no data keys. The credentials are fine, so the line is not gone.
	errKeysUnavailable = errors.New("channels: this line's credentials cannot be opened right now")
)

// unread answers a delivery whose line could not be read. A line that is gone is a 410, which
// stops the provider delivering; a database or key failure is a 500 it tries again.
func (s *Service) unread(err error) Answer {
	if errors.Is(err, errNoLine) || errors.Is(err, errUnopened) {
		return Answer{Status: http.StatusGone, Body: failure(err.Error())}
	}
	// open already logged the cause, so we only answer the provider here.
	if errors.Is(err, errKeysUnavailable) {
		return Answer{Status: http.StatusInternalServerError, Body: failure(somethingWentWrong)}
	}
	s.logger.Error("could not read the line a delivery is for", "error", err)
	return Answer{Status: http.StatusInternalServerError, Body: failure(somethingWentWrong)}
}

// answer has the agent on a line take one message and writes back what it says.
func (s *Service) answer(parent context.Context, account store.ChannelAccount, line Account, provider Provider, message Message) {
	ctx, cancel := context.WithTimeout(parent, runTimeout)
	defer cancel()
	logger := s.logger.With("app_id", account.CustomerID)

	if s.keyword(ctx, account, line, provider, message) {
		return
	}
	// The agent answers in the sender's own conversation, with their history and connectors,
	// and a reply to a group reaches everyone in it. So a group's message is not answered, and
	// the group does not become the chat the sender's later messages go to (identify). A
	// keyword above is still confirmed there, as the channel bridge does.
	if message.Group {
		logger.Debug("not answering a message in a group chat", "channel", account.Kind, "number", account.E164)
		return
	}
	config, found, err := s.store.ConfigOnChannel(ctx, account.CustomerID, account.Kind, account.E164)
	if err != nil {
		logger.Error("could not find the agent on a channel", "channel", account.Kind,
			"number", account.E164, "error", err)
		return
	}
	if !found {
		logger.Warn("a message arrived on a line no agent answers on", "channel", account.Kind,
			"number", account.E164, "hint", "name it under channels in the agent's config")
		return
	}

	unlock := s.hold(account.ID + "\x00" + message.From)
	defer unlock()

	if err := s.gate.Allow(ctx, account.CustomerID, account.Kind, message.From); err != nil {
		s.logGateRefusal("not answering a channel message", account.CustomerID, account.Kind, err)
		return
	}

	identity, ok := s.identify(ctx, config, account, line, provider, message)
	if !ok {
		return
	}

	spec := session.FromConfig(config)
	spec.Text = true
	spec.CallID = ""
	spec.STSTarget = ""
	spec.Greeting = ""
	spec.PersistConversation = true
	spec.ConversationID = identity.ConversationID
	spec.Caller = routing.Caller{UserID: identity.UserID, Verified: true}
	spec.CallerKind = auth.KindAuthenticated
	// No key started it: the person texted one of the app's numbers.
	spec.Attribution = routing.Attribution{APIKey: routing.OriginPhoneInbound,
		UserID: identity.UserID, CallerKind: routing.CallerUser}
	// The conversation is kept in Stream Chat like any other, and this is what says it was
	// held over a channel, so a dashboard or an inbox can tell it from one typed in an app.
	spec.SetCustom("channel", account.Kind)
	spec.SetCustom("channel_number", account.E164)
	spec.SetCustom("channel_from", message.From)

	spec.Origin = session.OriginRouter
	created, err := s.sessions.Create(ctx, spec)
	if err == nil && identity.ConversationID == "" {
		created, err = s.recordConversation(ctx, created, spec, &identity, logger)
	}
	if err != nil {
		logger.Error("could not open a conversation for a channel message", "channel", account.Kind,
			"agent", config.Name, "error", err)
		return
	}
	// The session ends with the message it answered, which is what saves the conversation:
	// the next message reopens it by its id rather than starting over.
	defer func() {
		if _, err := s.sessions.Close(created.ID(), session.OwnerOf(created.Spec())); err != nil {
			logger.Debug("could not close a channel conversation", "session", created.ID(), "error", err)
		}
	}()
	events, detach := created.Watch()
	defer detach()

	sending := make(chan struct{})
	var sent bool
	go func() {
		defer close(sending)
		sent = s.send(ctx, created, answering(account.CustomerID, identity.UserID), line, provider, message, events)
	}()
	// The provider's own message id is the command id, so the durable conversation refuses a
	// repeat for the same reason the delivery table does.
	receipt, _, err := created.RespondCommand(ctx, message.ID, message.Text, "", nil, options.LLM{})
	if err != nil {
		logger.Error("the agent could not take a channel message", "session", created.ID(), "error", err)
	}
	<-sending
	// A turn that failed before it wrote anything back is told to the person, rather than left
	// unanswered. One that wrote back part of its answer, such as its words before a tool ran,
	// is not: the person has a reply. Why: a provider delivers a message again when it did not
	// see the first answer in time, and that delivery is answered with the first one's receipt
	// (Duplicate) without running the turn, so only the delivery that ran it tells them.
	if state, _, _ := created.FollowUpReply(message.ID); err == nil && !receipt.Duplicate && !sent &&
		conversation.NoticeOwed(state, created.FollowUpFailure(message.ID)) {
		s.noticeFailedTurn(ctx, line, provider, message, answering(account.CustomerID, identity.UserID))
	}
}

// noticeFailedTurn sends the person conversation.FailedTurnNotice through the gate, as a
// reply goes (send).
func (s *Service) noticeFailedTurn(ctx context.Context, line Account, provider Provider, message Message, owner routing.Owner) {
	if err := s.gate.Allow(ctx, owner.CustomerID, string(line.Kind), message.From); err != nil {
		s.logGateRefusal("not telling a channel that its turn failed", owner.CustomerID, string(line.Kind), err)
		return
	}
	if s.say(ctx, line, provider, message, Reply{Text: conversation.FailedTurnNotice}, owner) {
		s.gate.Sent(ctx, owner.CustomerID, string(line.Kind), message.From)
	}
}

// recordConversation records the conversation a person's first message opened, and returns
// the session the message goes on in. It is recorded before the turn rather than after: a turn
// that fails halfway still leaves the person's history where they can see it.
func (s *Service) recordConversation(ctx context.Context, created *session.Session, spec session.Spec,
	identity *store.ContactMapEntry, logger *slog.Logger) (*session.Session, error) {
	opened := created.Spec().ConversationID
	identity.ConversationID = opened
	if err := s.store.ContactMapEntries.Upsert(ctx, identity); err != nil {
		logger.Error("could not record a channel conversation", "agent", spec.AgentName, "error", err)
		return created, nil
	}
	if identity.ConversationID == opened {
		return created, nil
	}
	// Another router opened one for this person's first message at the same time and recorded
	// it first: this message goes on in that one, which is what continues. The one opened here
	// is left empty, and closed only once the kept one is open: if that fails, the message is
	// still answered here rather than dropped.
	spec.ConversationID = identity.ConversationID
	spec.Origin = session.OriginRouter
	kept, err := s.sessions.Create(ctx, spec)
	if err != nil {
		logger.Error("could not open the conversation another router recorded first, answering in this one",
			"agent", spec.AgentName, "kept", spec.ConversationID, "opened", opened, "error", err)
		return created, nil
	}
	if _, err := s.sessions.Close(created.ID(), session.OwnerOf(created.Spec())); err != nil {
		logger.Debug("could not close a channel conversation", "session", created.ID(), "error", err)
	}
	return kept, nil
}

// identify is who the number writing belongs to, and false when nobody is to be answered.
//
// Under phone, which is the default, each number is an end user of its own: anybody who
// writes is answered and what they say is theirs alone. Under link, a number means nothing
// until somebody signed in has tied it to themselves with a code, which is what an agent
// that reads a person's own calendar or orders needs before it says a word.
func (s *Service) identify(ctx context.Context, config store.AgentConfig, account store.ChannelAccount,
	line Account, provider Provider, message Message) (store.ContactMapEntry, bool) {
	identity, err := s.store.ContactMapEntries.GetByAddress(ctx, account.CustomerID, config.ID, account.Kind, message.From)
	if err == nil {
		// Where a reply reaches this person moves with the chat they wrote in,
		// which a proactive message later needs: it is kept as it changes.
		if message.Thread != "" && identity.Thread != message.Thread {
			identity.Thread = message.Thread
			if err := s.store.ContactMapEntries.Upsert(ctx, &identity); err != nil {
				s.logger.Error("could not record where a channel reply goes", "channel", account.Kind, "error", err)
			}
		}
		return identity, true
	}
	if !errors.Is(err, store.ErrNoContact) {
		s.logger.Error("could not tell who is writing", "channel", account.Kind, "error", err)
		return store.ContactMapEntry{}, false
	}

	identity = store.ContactMapEntry{
		CustomerID: account.CustomerID,
		ConfigID:   config.ID,
		Kind:       account.Kind,
		Address:    message.From,
		Thread:     message.Thread,
		UserID:     "phone:" + message.From,
	}
	if config.Channels.Lines.Identity == store.ChannelIdentityLink {
		window := time.Now().UTC().Truncate(LinkValidFor)
		reserved, err := s.store.ChannelLinkFailures.Reserve(ctx, account.ID, message.From, window,
			window.Add(-LinkValidFor), maxLinkFailures, maxLineLinkFailures)
		if err != nil {
			s.logger.Error("could not count the codes texted to a line", "channel", account.Kind, "error", err)
			return store.ContactMapEntry{}, false
		}
		if !reserved {
			s.say(ctx, line, provider, message, Reply{Text: "Too many codes did not match. Try again in a few minutes."},
				answering(account.CustomerID, ""))
			return store.ContactMapEntry{}, false
		}
		link, err := s.store.ChannelLinks.Claim(ctx, account.CustomerID, config.ID, strings.TrimSpace(message.Text))
		// The code was counted before it was tried, so that codes texted at once are counted one
		// after the other; only one that matched nothing stays counted.
		if !errors.Is(err, store.ErrUnknownChannelLink) {
			release, stop := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
			if err := s.store.ChannelLinkFailures.Release(release, account.ID, message.From, window); err != nil {
				s.logger.Error("could not give back a code counted on a line", "channel", account.Kind, "error", err)
			}
			stop()
		}
		if err != nil {
			s.say(ctx, line, provider, message, Reply{Text: "Send me the code from your account to " +
				"get started. It ties this number to you, so I can answer about what is yours."},
				answering(account.CustomerID, ""))
			return store.ContactMapEntry{}, false
		}
		identity.UserID = link.UserID
	}
	if err := s.store.ContactMapEntries.Upsert(ctx, &identity); err != nil {
		s.logger.Error("could not record who is writing", "channel", account.Kind, "error", err)
		return store.ContactMapEntry{}, false
	}
	if config.Channels.Lines.Identity == store.ChannelIdentityLink {
		s.say(ctx, line, provider, message, Reply{Text: "This number is yours now. What can I do for you?"},
			answering(account.CustomerID, identity.UserID))
		return identity, false
	}
	return identity, true
}

// send writes back what the agent says, as it says it, and returns once the turn has
// settled: one message can earn several replies, and work it hands off produces files. It
// reports whether the provider took any of them.
func (s *Service) send(ctx context.Context, created *session.Session, owner routing.Owner, line Account,
	provider Provider, message Message, events <-chan session.Event) (sent bool) {
	customerID := owner.CustomerID
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	last := time.Now()
	for {
		var reply Reply
		select {
		case <-ctx.Done():
			return
		case event, open := <-events:
			if !open {
				return
			}
			last = time.Now()
			reply = replyOf(event)
		case <-ticker.C:
			if time.Since(last) >= settleGap && !created.Busy() {
				return
			}
			continue
		}
		if reply.Empty() {
			continue
		}
		// A sandboxed app can reach its daily limit halfway through a turn.
		if err := s.gate.Allow(ctx, customerID, string(line.Kind), message.From); err != nil {
			s.logGateRefusal("not writing back on a channel", customerID, string(line.Kind), err)
			continue
		}
		// Only a reply the provider took counts against the day: an outage uses none of it.
		if s.say(ctx, line, provider, message, reply, owner) {
			s.gate.Sent(ctx, customerID, string(line.Kind), message.From)
			sent = true
		}
	}
}

// replyOf is what an event is worth writing back, if anything.
func replyOf(event session.Event) Reply {
	switch happened := event.(type) {
	case agent.Responded:
		return Reply{Text: happened.Text}
	case agent.TaskSettled:
		return Reply{Text: happened.Text, Files: filesOf(happened.Files)}
	case agent.ToolRan:
		// The files the agent's code handed back, sent as the reply's files.
		return Reply{Files: filesOf(happened.Files)}
	}
	return Reply{}
}

func filesOf(attached []sandbox.Attachment) []File {
	files := make([]File, 0, len(attached))
	for _, one := range attached {
		if one.URL == "" {
			continue
		}
		files = append(files, File{Name: one.Name, MimeType: one.MIME, URL: one.URL})
	}
	return files
}

// logGateRefusal logs why the gate kept an inbound text or its reply from going on. The customer
// loses it until the organization pays when dlc.ErrUnpaid refuses, so that is a warning naming the
// customer; the refusal says why and names no number. Any other refusal names the recipient's
// number in its text (dlc.Gate), so it is logged by its code only.
func (s *Service) logGateRefusal(message, customerID, channel string, err error) {
	if errors.Is(err, dlc.ErrUnpaid) {
		s.logger.Warn(message, "channel", channel, "app_id", customerID, "reason", err)
		return
	}
	s.logger.Info(message, "channel", channel, "reason", dlc.RefusalCode(err))
}

// answering is who a reply to somebody who wrote is billed to: the app, under the origin of a
// conversation a text started, for the end user it is for when that is known.
func answering(customerID, userID string) routing.Owner {
	return routing.Owner{CustomerID: customerID, Attribution: routing.Attribution{
		APIKey: routing.OriginPhoneInbound, UserID: userID, CallerKind: routing.CallerUser}}
}

// say writes reply back to whoever sent message, and reports whether the provider took it, in
// part at least; a failure is logged.
func (s *Service) say(ctx context.Context, line Account, provider Provider, message Message, reply Reply, owner routing.Owner) bool {
	err := s.deliver(ctx, line, provider, message.From, message.Thread, reply, owner)
	// A reply partly sent, such as words whose file was refused, went out: it counts as sent.
	var partly partlySent
	if errors.As(err, &partly) {
		s.logger.Warn("a reply went out without all of its files", "channel", line.Kind,
			"number", line.E164, "error", err)
		return true
	}
	if err != nil {
		s.logger.Error("could not write back on a channel", "channel", line.Kind,
			"number", line.E164, "error", err)
		return false
	}
	return true
}

// hold serializes the turns for one person, so their second message carries on the
// conversation their first one opened rather than racing it.
func (s *Service) hold(key string) func() {
	s.mu.Lock()
	held, waiting := s.turns[key]
	if !waiting {
		held = &holder{}
		s.turns[key] = held
	}
	held.waiting++
	s.mu.Unlock()

	held.lock.Lock()
	return func() {
		held.lock.Unlock()
		s.mu.Lock()
		held.waiting--
		if held.waiting == 0 {
			delete(s.turns, key)
		}
		s.mu.Unlock()
	}
}

// holder is one person's turn, counted so the last one out forgets them again.
type holder struct {
	lock    sync.Mutex
	waiting int
}

// linkCode is six digits, which is short enough to read off a screen and type into a text.
func linkCode() (string, error) {
	digits := make([]byte, 6)
	for i := range digits {
		drawn, err := rand.Int(rand.Reader, big.NewInt(10))
		if err != nil {
			return "", stack.Wrap(fmt.Errorf("channels: minting a code: %w", err))
		}
		digits[i] = byte('0' + drawn.Int64())
	}
	return string(digits), nil
}

func failure(message string) map[string]string {
	return map[string]string{"error": message}
}
