package channelbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// A staff message the bridge sent to WhatsApp gets statuses from Meta: sent, delivered, read or
// failed. Delivered and read become Chat's own receipts, marked as the WhatsApp person's Chat
// user; failed becomes a system message quoting the message, since Chat has no receipt for it.

// whatsAppSends bounds how often one staff message is sent to WhatsApp, the first send
// included, while Meta reports a temporary failure of it.
const whatsAppSends = 3

// resendWait is how long a send again waits per send already made: Meta asks to wait before
// sending to the same number again after its pair rate limit (131056).
const resendWait = 30 * time.Second

// Meta's error codes of a failed status
// (https://developers.facebook.com/documentation/business-messaging/whatsapp/support/error-codes,
// read 2026-12-17).
var (
	// temporaryFailures pass with time: an unknown error (131000), too many messages to one
	// number (131056) and the number's throughput (130429).
	temporaryFailures = map[int]bool{131000: true, 131056: true, 130429: true}
	// accountFailures fail every message of the business account or number: the account
	// restricted (131031, 368), its payment method (131042), or the number's spam limit (131048).
	// A notice in each channel would only repeat it, so they are logged and counted.
	accountFailures = map[int]bool{131031: true, 131042: true, 368: true, 131048: true}
	// failureTexts say why, in staff's words, a staff message was not delivered, by Meta's code;
	// the code itself stays on the message (DeliveryField). 131030 and 10 are not on the page
	// above: 131030 is a test number's send to a number outside its allowed list, 10 a missing
	// permission (200-299 on the page).
	failureTexts = map[int]string{
		131047: "the 24-hour reply window has closed",
		131026: "this number can't receive WhatsApp messages (not on WhatsApp, an outdated app, or WhatsApp's terms not accepted)",
		131030: "this number isn't one of the business's allowed test recipients",
		131049: "WhatsApp held it back to limit the messages this person gets",
		131050: "this person has stopped marketing messages from the business",
		131051: "this kind of message isn't supported",
		131052: "the attachment couldn't be downloaded",
		131053: "the attachment couldn't be sent (too large or unsupported)",
		131056: "too many messages were sent to this person in a short time",
		130429: "the business number is sending too many messages right now",
		131000: "something went wrong at WhatsApp",
		368:    "the business's WhatsApp account is restricted",
		131031: "the business's WhatsApp account is restricted",
		10:     "the business's WhatsApp setup is missing a permission",
		200:    "the business's WhatsApp setup is missing a permission",
		100:    "WhatsApp refused the message as invalid",
	}
)

// outcome is one of the fixed values ApplyStatus ends in: low cardinality.
var statusesApplied = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "channelbridge_whatsapp_statuses_total",
	Help:      "Statuses Meta reported for WhatsApp messages, by status and what the bridge did with them",
}, []string{"status", "outcome"})

// Statuses queues each status of a WhatsApp webhook's body (whatsAppStatuses) for ApplyStatus,
// once per wamid and status, so Meta sending a webhook again writes nothing twice. A router
// built without the async runtime applies them on the request.
func (b *Bridge) Statuses(ctx context.Context, customerID string, body []byte) error {
	// Why: a status acts only on a staff message, which only ChatBridge sends. Without it every
	// agent reply's statuses would queue tasks that find nothing.
	if !b.chatBridge {
		return nil
	}
	for _, status := range whatsAppStatuses(body) {
		status.CustomerID = customerID
		if status.Status == "sent" {
			// Chat already shows a message it holds as sent.
			statusesApplied.WithLabelValues(status.Status, "ignored").Inc()
			continue
		}
		// Why: a router built without the async runtime (Options.Tasks nil, as in tests) has no
		// queue; the status is applied once, with no wait for its wamid.
		if b.tasks == nil {
			if err := b.ApplyStatus(ctx, status); err != nil {
				b.logger.Warn("could not apply a WhatsApp status", "app_id", customerID, "status", status.Status, "error", err)
			}
			continue
		}
		_, err := b.tasks.Publish(ctx, status, tasks.WithTaskID(fmt.Sprintf("channelbridge:status:%s:%s", status.WAMID, status.Status)))
		if err != nil && !errors.Is(err, tasks.ErrTaskIDConflict) {
			return err
		}
	}
	return nil
}

// whatsAppStatuses are the statuses of $.entry[*].changes[*].value.statuses[*] that name a
// message and a status the bridge knows. A body that is not JSON has none.
func whatsAppStatuses(body []byte) []bridgetasks.Status {
	var event struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Statuses []struct {
						ID        string `json:"id"`
						Status    string `json:"status"`
						Timestamp string `json:"timestamp"`
						Callback  string `json:"biz_opaque_callback_data"`
						Errors    []struct {
							Code  int    `json:"code"`
							Title string `json:"title"`
						} `json:"errors"`
					} `json:"statuses"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &event) != nil {
		return nil
	}
	var statuses []bridgetasks.Status
	for _, entry := range event.Entry {
		for _, change := range entry.Changes {
			for _, raw := range change.Value.Statuses {
				if raw.ID == "" || store.BridgeStatusRank[raw.Status] == 0 {
					continue
				}
				status := bridgetasks.Status{WAMID: raw.ID, Status: raw.Status, CallbackData: raw.Callback}
				status.At, _ = strconv.ParseInt(raw.Timestamp, 10, 64)
				if len(raw.Errors) > 0 {
					status.ErrorCode, status.ErrorTitle = raw.Errors[0].Code, raw.Errors[0].Title
				}
				statuses = append(statuses, status)
			}
		}
	}
	return statuses
}

// ApplyStatus writes a status onto the Chat message whose WhatsApp message it names: the
// channelbridge:status task. A status of a wamid not recorded yet is looked up again, since
// Meta can report a status before the send that got the wamid recorded it; then it is dropped,
// as is one of a message the bridge did not send (an agent's reply, a template). A status that
// does not move its message forward (store.BridgeMessages.SetStatus) changes nothing.
func (b *Bridge) ApplyStatus(ctx context.Context, status bridgetasks.Status) error {
	// Why: a task queued while ChatBridge ran can run after chat.bridge_callers is unset (the
	// rollback step); it ends as a no-op instead of posting, writing or sending.
	if !b.chatBridge {
		return nil
	}
	count := func(outcome string) { statusesApplied.WithLabelValues(status.Status, outcome).Inc() }
	retried, _ := tasks.RetryCount(ctx)
	message, err := b.store.BridgeMessages.Get(ctx, status.CustomerID, status.WAMID)
	if errors.Is(err, store.ErrNoBridgeMessage) {
		if limit, _ := tasks.MaxRetry(ctx); retried < limit {
			return tasks.RetryAfter(err, bridgetasks.StatusPendingWait)
		}
		count("unknown")
		return nil
	}
	if err != nil {
		return err
	}
	at := time.Unix(status.At, 0)
	if status.At == 0 {
		at = time.Now()
	}
	moved, err := b.store.BridgeMessages.SetStatus(ctx, status.CustomerID, status.WAMID, status.Status, at, status.ErrorCode, status.ErrorTitle)
	if err != nil {
		return err
	}
	// Why: a retry after a Chat write failed finds the status its first attempt recorded.
	if !moved && (retried == 0 || message.Status != status.Status) {
		count("stale")
		return nil
	}
	thread, err := b.store.ChannelThreads.GetByKey(ctx, status.CustomerID, store.ChannelThreadKey{
		ConnectorID: store.WhatsAppConnector, ProviderUnitID: message.PhoneNumberID, ThreadKey: strings.TrimPrefix(message.Recipient, "+"),
	})
	// Why: the person's data was erased since the message was sent; there is no channel left.
	if errors.Is(err, store.ErrNoChannelThread) {
		count("no_thread")
		return nil
	}
	if err != nil {
		return err
	}
	if status.Status == "failed" {
		return b.failed(ctx, thread, message, status, count)
	}
	overtaken, err := b.store.BridgeMessages.Overtaken(ctx, message, status.Status)
	if err != nil || overtaken {
		if overtaken {
			count("overtaken")
		}
		return err
	}
	if err := b.mark(ctx, thread, message.ChatMessageID, status.Status); err != nil {
		return chatOutcome(err)
	}
	count("marked")
	return nil
}

// mark marks the thread channel delivered or read up to a message, as the WhatsApp person's
// Chat user, so Chat's own receipts show it. Chat takes a server-side mark delivered only for an
// app with server-side mark delivered on.
func (b *Bridge) mark(ctx context.Context, thread store.ChannelThread, chatMessageID, status string) error {
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return err
	}
	person := thread.PersonUserID()
	if status == "read" {
		_, err = bound.Client.Chat().MarkRead(ctx, thread.ChannelType(), thread.ChannelID, &getstream.MarkReadRequest{
			UserID: &person, MessageID: &chatMessageID,
		})
		return stack.Wrap(err)
	}
	cid := thread.CID()
	_, err = bound.Client.Chat().MarkDelivered(ctx, &getstream.MarkDeliveredRequest{
		UserID: &person, LatestDeliveredMessages: []getstream.DeliveredMessagePayload{{Cid: &cid, ID: &chatMessageID}},
	})
	return stack.Wrap(err)
}

// failed acts on a failed status by Meta's error code: a temporary failure sends the message
// again, up to whatsAppSends sends; a failure of the whole account is logged and counted; any
// other failure, or a temporary one past the last send, is a system message quoting the message.
func (b *Bridge) failed(ctx context.Context, thread store.ChannelThread, message store.BridgeMessage, status bridgetasks.Status, count func(string)) error {
	log := b.logger.With("app_id", thread.CustomerID, "channel", thread.ChannelID, "message", message.ChatMessageID, "code", status.ErrorCode)
	if accountFailures[status.ErrorCode] {
		log.Error("WhatsApp refused a staff message for a reason that fails the whole business account")
		b.MarkUndelivered(ctx, thread, message.ChatMessageID, strconv.Itoa(status.ErrorCode))
		count("account")
		return nil
	}
	if temporaryFailures[status.ErrorCode] && b.tasks != nil {
		sends, err := b.store.BridgeMessages.Sends(ctx, thread.CustomerID, message.ChatMessageID)
		if err != nil {
			return err
		}
		if sends < whatsAppSends {
			_, err := b.tasks.Publish(ctx, bridgetasks.Resend{
				CustomerID: thread.CustomerID, ChannelID: thread.ChannelID, ChatMessageID: message.ChatMessageID, Send: sends,
				CallbackData: status.CallbackData,
			}, tasks.WithProcessIn(time.Duration(sends)*resendWait),
				// Chat message ids are unique per app only (a client may pick them), so the id
				// names the channel too.
				tasks.WithTaskID(fmt.Sprintf("channelbridge:resend:%s:%s:%d", thread.ChannelID, message.ChatMessageID, sends)))
			if err != nil && !errors.Is(err, tasks.ErrTaskIDConflict) {
				return err
			}
			count("resent")
			return nil
		}
	}
	text := failureText(status.ErrorCode)
	// Under an id of the wamid, so a write repeated after its answer was lost is written once.
	sum := sha256.Sum256([]byte(message.WAMID))
	if err := b.post(ctx, thread, "whatsapp-failed-"+hex.EncodeToString(sum[:16]), text, false, message.ChatMessageID); err != nil {
		return chatOutcome(err)
	}
	b.MarkUndelivered(ctx, thread, message.ChatMessageID, strconv.Itoa(status.ErrorCode))
	log.Info("posted a notice of a staff message WhatsApp did not deliver")
	count("notice")
	return nil
}

// NoticeNotSent tells staff, quoting a staff message, that the bridge gave up sending it to
// WhatsApp: the last attempt of its task failed. It is written once per message, so a write
// repeated after its answer was lost is not a second notice.
// A long message of which a part reached the person gets partSentText instead: sending it again
// would repeat what they have.
func (b *Bridge) NoticeNotSent(ctx context.Context, thread store.ChannelThread, messageID string) error {
	text := notSentText
	// Why: both callers run this on the last attempt, so nothing retries it; a failed read costs
	// the partial wording and the mark, not the notice.
	partly, err := b.sentBefore(ctx, thread, messageID)
	if err != nil {
		b.logger.Warn("could not tell whether a staff message was partly sent", "channel", thread.ChannelID,
			"message", messageID, "error", err)
	} else if partly {
		text = partSentText
	}
	sum := sha256.Sum256([]byte(messageID))
	if err := b.post(ctx, thread, "whatsapp-not-sent-"+hex.EncodeToString(sum[:16]), text, false, messageID); err != nil {
		return err
	}
	// A message the person got part of is not marked: it was delivered, in part.
	if err == nil && !partly {
		b.MarkUndelivered(ctx, thread, messageID, "not_sent")
	}
	return nil
}

// NoticeOpenElsewhere tells staff in a thread channel Chat unfroze that it stays closed: the
// person wrote again while it was frozen, which opened a new thread channel, and the external
// thread has one open channel at a time (store.ErrOpenElsewhere). It is written once per unfreeze.
func (b *Bridge) NoticeOpenElsewhere(ctx context.Context, thread store.ChannelThread, unfrozenAt time.Time) error {
	sum := sha256.Sum256([]byte(thread.ChannelID + "\x00" + strconv.FormatInt(unfrozenAt.UnixMilli(), 10)))
	return b.post(ctx, thread, "whatsapp-elsewhere-"+hex.EncodeToString(sum[:16]), openElsewhereText, false, "")
}

// openElsewhereText is NoticeOpenElsewhere's notice.
const openElsewhereText = "This conversation continues in a newer channel: the customer wrote again while this one " +
	"was frozen. Messages written here are not sent to WhatsApp."

// notSentText and partSentText are NoticeNotSent's notices.
const (
	notSentText  = "Not delivered to WhatsApp: the message could not be sent. Send it again to retry."
	partSentText = "Only the start of this message was delivered to WhatsApp: the rest could not be sent. Send the end of it again as a new message."
)

// Resend sends a staff message to WhatsApp again after Meta reported a temporary failure of it:
// the channelbridge:resend task. It reads the message back from Chat, so a message deleted
// since is not sent.
func (b *Bridge) Resend(ctx context.Context, resend bridgetasks.Resend) error {
	// Why: a task queued while ChatBridge ran can run after chat.bridge_callers is unset (the
	// rollback step); it ends as a no-op instead of posting, writing or sending.
	if !b.chatBridge {
		return nil
	}
	thread, err := b.store.ChannelThreads.Get(ctx, resend.ChannelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return nil
	}
	if err != nil {
		return err
	}
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return err
	}
	got, err := bound.Client.Chat().GetMessage(ctx, resend.ChatMessageID, &getstream.GetMessageRequest{})
	if err != nil {
		return chatOutcome(stack.Wrap(err))
	}
	message := got.Data.Message
	// Chat does not bridge a shadowed, restricted-visibility or error message, so a resend skips
	// a message that has become one of them.
	if message.ID == "" || message.DeletedAt != nil || message.Type == "deleted" || message.Type == "error" ||
		message.Shadowed || len(message.RestrictedVisibility) > 0 {
		return nil
	}
	files := make([]string, 0, len(message.Attachments))
	for _, attachment := range message.Attachments {
		if url := firstOf(attachment.AssetUrl, attachment.ImageUrl); url != "" {
			files = append(files, url)
		}
	}
	var written time.Time
	if message.CreatedAt.Time != nil {
		written = *message.CreatedAt.Time
	}
	err = b.SendStaffMessage(ctx, thread, StaffMessage{
		ID: message.ID, Text: message.Text, Files: files, ReplyTo: firstOf(message.QuotedMessageID),
		StreamAppPK: thread.StreamAppPK, Send: resend.Send, WrittenAt: written, CallbackData: resend.CallbackData,
	})
	// Staff are told here when the last attempt fails, as chatbridge.Worker does for the first
	// send. SendStaffMessage already reports the never-retried failures that staff need to know
	// about.
	if err != nil && !tasks.IsSkipRetry(err) {
		retried, _ := tasks.RetryCount(ctx)
		if limit, _ := tasks.MaxRetry(ctx); retried >= limit {
			if err := b.NoticeNotSent(ctx, thread, message.ID); err != nil {
				b.logger.Error("could not tell staff a resent staff message was not sent", "channel", thread.ChannelID, "error", err)
			}
		}
	}
	return err
}

// firstOf is the first value set of a few optional strings, or "".
func firstOf(values ...*string) string {
	for _, value := range values {
		if value != nil && *value != "" {
			return *value
		}
	}
	return ""
}

// chatOutcome is what a task writing to Chat returns for err: a 4xx other than 429, such as the
// 404 of a message deleted since, is never retried; a 5xx, a 429 or a network failure is.
func chatOutcome(err error) error {
	if refusedForGood(err) {
		return tasks.SkipRetry(err)
	}
	return err
}

// failureText is the notice of a staff message WhatsApp did not deliver, by Meta's error code.
// Meta's message or title of it stays out: it can quote the person's text or number.
func failureText(code int) string {
	if reason, named := failureTexts[code]; named {
		return "Not delivered to WhatsApp: " + reason + "."
	}
	return fmt.Sprintf("Not delivered to WhatsApp (error %d).", code)
}
