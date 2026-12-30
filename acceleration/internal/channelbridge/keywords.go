package channelbridge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The words a texting program obeys whatever the agent would have said (T53, AI-881; wave 3c
// Q9: STOP, START and HELP are handled on the bridge, before the agent; the bridge answers
// only the ones the provider did not, episodeSource.answered). WhatsApp has them too (T51,
// AI-879): Meta's policy asks a business to «respect all requests (either on or off
// WhatsApp) by a person to block, discontinue, or otherwise opt out of communications from
// you via WhatsApp» and names no keyword Meta answers itself
// (https://whatsappbusiness.com/policy/, opened October 8, 2026),
// and internal/channels answers these words on its WhatsApp lines. iMessage through Linq has
// them too (T62a, AI-921), as internal/channels' iMessage lines do. Linq answers none of them
// itself: it refuses every later send to a person who texted «STOP» with 403, «including a
// final courtesy message», unless that one send sets override_optout, and lifts the block on
// the person's next message that is no stop keyword
// (https://docs.linqapp.com/channel/imessage/error/codes/2xxx/2024/index.md, opened October 8,
// 2026). A message is one of them when it is nothing else, read without its case or
// punctuation (keywordOf).
//
//   - stopWords: the CTIA Messaging Principles and Best Practices (May 2023), 5.1.3, «stop,
//     end, unsubscribe, cancel, quit»; the FCC's per se revocation by reply text, «'stop,'
//     'quit,' 'end,' 'revoke,' 'opt out,' 'cancel,' or 'unsubscribe'» (FCC 24-24, 89 FR 15756,
//     47 CFR 64.1200(a)(10),
//     https://www.govinfo.gov/content/pkg/FR-2024-03-05/html/2024-04587.htm); and Telnyx's
//     default opt-out words, which add STOPALL and STOP ALL.
//   - startWords and helpWords: Telnyx's default opt-in and help words, START, UNSTOP and HELP.
//
// Telnyx's page: https://developers.telnyx.com/docs/messaging/messages/advanced-opt-in-out
// (opened October 8, 2026). internal/channels/keywords.go keeps its own list until T62 moves
// its lines here.
//
// The three words a button label can opt out with are named once, since the typed words and the
// button rule both use them.
const (
	wordStop        = "STOP"
	wordUnsubscribe = "UNSUBSCRIBE"
	wordOptOut      = "OPT OUT"
)

var (
	stopWords  = []string{wordStop, "STOPALL", "STOP ALL", "END", wordUnsubscribe, "CANCEL", "QUIT", "REVOKE", wordOptOut}
	startWords = []string{"START", "UNSTOP"}
	helpWords  = []string{"HELP"}
	// tapStopWords are the first words of a button label that opts out, and wordOptOut opts out
	// anywhere in the label. A template's opt-out button says more than the word:
	// Meta's examples label quick-reply buttons «Unsubscribe from Promos» and «Unsubscribe from
	// All» (https://developers.facebook.com/documentation/business-messaging/whatsapp/templates/components,
	// opened December 4, 2026), and the button webhook's example is «Unsubscribe» (whatsapp.yaml,
	// [button]). CANCEL, END and QUIT are left out, since a template may well have a button
	// labelled «Cancel» or «End» for its own purpose, such as cancelling an appointment.
	tapStopWords = []string{wordStop, wordUnsubscribe}
)

// keywordsOf reads a message as the keywords the bridge answers. A tap on a template's button is
// only ever an opt-out (tapOptsOut), so a button labelled «Help» or «Start» reaches the agent
// like any other answer to the template. Typed text is a keyword only when it is nothing else.
func keywordsOf(message core.InboundMessage) (stop, start, help bool) {
	word := keywordOf(message.Text)
	if isTap(message) {
		return tapOptsOut(word), false, false
	}
	return slices.Contains(stopWords, word), slices.Contains(startWords, word), slices.Contains(helpWords, word)
}

// isTap is whether a message is a tap on a template's button, on a connector that has taps.
func isTap(message core.InboundMessage) bool {
	tap := episodeSources[message.ConnectorID].tap
	return tap != nil && tap(message)
}

// tapOptsOut is whether a button's label, read by keywordOf, opts the person out: it starts with
// the word STOP or UNSUBSCRIBE, or it holds OPT OUT. So «Stop updates» opts out, and «Don't stop»
// or «Stopwatch» does not.
func tapOptsOut(label string) bool {
	first, _, _ := strings.Cut(label, " ")
	return slices.Contains(tapStopWords, first) || strings.Contains(" "+label+" ", " "+wordOptOut+" ")
}

// What a keyword is answered with when the line's 10DLC use case says nothing
// (store.UseCases.GetForNumber: the use case its number is assigned to, else the customer's
// default): internal/channels/keywords.go's texts, so a person reads the same answer on either
// line. The CTIA's 5.1.3 asks for «one final opt-out confirmation message»; no other message
// follows it (Bridge.reply).
const (
	stoppedReply = "You are unsubscribed and will receive no more messages. Reply START to resubscribe."
	startedReply = "You are subscribed again. Reply STOP to unsubscribe."
	helpReply    = "Reply STOP to unsubscribe."
)

// optOutSource is opt_outs.source for a texted keyword, as internal/channels records it.
const optOutSource = "keyword"

// keyword answers a carrier keyword before any agent sees the message, on a connector whose
// episode source names an opt-out channel, and keeps the messages of a person who opted out
// from the agent. handled is whether the message stops here. STOP and START are recorded in
// the customer's opt-outs (store.OptOut), the record dlc.Gate and the opt-out API read. The
// answer is the use case's text when the line's use case has one (useCase), as
// internal/channels answers, and it goes out past the sandbox gate: the confirmation is the
// one message a person is still owed. A keyword the provider answered itself is not answered
// again. A store that fails fails the worker's attempt, which runs the row again: an opt-out is
// never lost, since the worker never gives its row up (optsOut). The answer is sent at most
// once, whatever the attempts: the row records it before it is sent
// (store.ChannelInbounds.MarkKeywordAnswered), as a reply is claimed before it is sent.
func (b *Bridge) keyword(ctx context.Context, thread store.ChannelThread, queued store.ChannelInbound) (bool, error) {
	message := queued.Message()
	source := episodeSources[message.ConnectorID]
	channel := source.optOuts
	if channel == "" {
		return false, nil
	}
	stop, start, help := keywordsOf(message)
	if !stop && !start && !help {
		optedOut, err := b.store.OptOuts.OptedOut(ctx, thread.CustomerID, source.recipientOf(message.AuthorID), channel)
		if err != nil {
			return false, err
		}
		if optedOut {
			b.logger.Info("dropped an inbound message from a person who opted out",
				"connector", message.ConnectorID, "channel", thread.ChannelID)
			return true, nil
		}
		// No turn is paid for whose reply the chat may not get (refusesReply).
		silenced, err := b.silenced(ctx, thread)
		if err != nil {
			return false, err
		}
		if silenced {
			b.logger.Info("dropped an inbound message in a chat with a person who opted out",
				"connector", message.ConnectorID, "channel", thread.ChannelID)
		}
		return silenced, nil
	}
	useCase := b.useCase(ctx, thread)
	// A chat that is no 1:1 one is a group, whose every answer reaches everyone in it (silenced):
	// the one STOP confirmation a person is owed goes out, and nothing else while anyone in it is
	// opted out. muted is whether the answer stays unsent.
	group := source.chats && thread.ChatPerson == ""
	muted := false
	var reply string
	var err error
	switch {
	case stop:
		if group {
			muted, err = b.store.OptOuts.OptedOut(ctx, thread.CustomerID, source.recipientOf(message.AuthorID), channel)
			if err != nil {
				return false, err
			}
		}
		err = b.store.OptOuts.Insert(ctx, source.optOut(thread.CustomerID, message.AuthorID))
		reply = optOutAnswer(useCase)
	case start:
		err = b.store.OptOuts.RevokeAll(ctx, thread.CustomerID, source.recipientOf(message.AuthorID), channel)
		reply = cmp.Or(useCase.OptInMessage, startedReply)
	default:
		reply = cmp.Or(useCase.HelpMessage, helpReply)
	}
	if err != nil {
		return false, err
	}
	if stop || start {
		b.announceOptOuts(ctx, thread)
	}
	if group && !stop {
		muted, err = b.silenced(ctx, thread)
		if err != nil {
			return false, err
		}
	}
	if muted {
		b.logger.Info("dropped a keyword answer to a group with a person who opted out",
			"connector", message.ConnectorID, "channel", thread.ChannelID)
		return true, nil
	}
	if source.answered != nil && source.answered(message.Raw) {
		return true, nil
	}
	marked, err := b.store.ChannelInbounds.MarkKeywordAnswered(ctx, queued)
	if err != nil {
		return false, err
	}
	if !marked {
		// An earlier attempt answered it, or the row's lease ran out and the worker that took it
		// since answers.
		return true, nil
	}
	b.sendAnswer(ctx, thread, reply)
	return true, nil
}

// optOutAnswer is what a STOP is answered with: the use case's text, else the default one.
func optOutAnswer(useCase store.UseCase) string {
	return cmp.Or(useCase.OptOutMessage, stoppedReply)
}

// sendAnswer sends a keyword's answer to the person on thread. A send that fails is logged and not returned, because the
// answer was recorded before the send and no later attempt sends it again.
func (b *Bridge) sendAnswer(ctx context.Context, thread store.ChannelThread, reply string) {
	sending, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	out, err := b.connectionOf(sending, thread)
	if err == nil {
		err = b.send(sending, thread, out, reply)
	}
	var refused refusal
	switch {
	case errors.As(err, &refused):
		// Expected, not a failure: Linq refuses every send to a person who texted STOP with
		// 403, the confirmation included (AI-2016). The error carries the cause.
		b.logger.Info("the provider refused a keyword answer", "connector", thread.ConnectorID,
			"channel", thread.ChannelID, "connection", thread.ConnectionID, "error", err)
	case err != nil:
		b.logger.Error("could not answer a keyword", "connector", thread.ConnectorID, "channel", thread.ChannelID,
			"connection", thread.ConnectionID, "error", err)
	}
}

// droppedMessage is a message take dropped for its kind, with the connection it came in on.
type droppedMessage struct {
	message    core.InboundMessage
	connection store.ConnectorConnection
}

// optOutDropped records the opt-out of each tap take dropped that opts out, as keyword records it for a queued one,
// such as a tap on «Stop promotions» on a line without a waba_id: the line takes no taps, but the person still asked to
// stop, and Meta's policy asks a business to respect that. Without the record, the dropped tap would open the 24-hour
// window (markInbound), and the backend's next follow-up would reach the person as free text. take drops a message for
// its kind only after it found the provider app's connection, so app always names the customer. It returns the taps it
// recorded now, for Deliver to confirm (confirmDropped), and on an error the ones it recorded before the error.
//
// The opt-out is recorded with a claim of the message's id, in one transaction (ChannelDeliveries.ClaimStop), so it is
// recorded once. Without the claim, the same tap delivered again would opt the person out again after they typed
// START: Meta retries a delivery we answered with 500, and anyone the customer forwards the signed body to can send it
// again. The claim is kept under droppedLine, a key no line of internal/channels has.
func (b *Bridge) optOutDropped(ctx context.Context, app store.ConnectorOAuthClient, dropped []droppedMessage) ([]droppedMessage, error) {
	var stopped []droppedMessage
	for _, drop := range dropped {
		message := drop.message
		// Only a tap: a message dropped for another reason, such as a photo captioned «STOP» on a revision that reads no
		// captions, records nothing.
		if !isTap(message) || !optsOut(message) {
			continue
		}
		optOut := episodeSources[message.ConnectorID].optOut(app.CustomerID, message.AuthorID)
		// Off the request, as Accept is: a hang-up must not roll the claim back, or end it committed with the tap never
		// confirmed.
		claiming, cancel := b.detached(ctx)
		fresh, err := b.store.ChannelDeliveries.ClaimStop(claiming, droppedLine(app.CustomerID, message), message.ProviderMessageID, message.AuthorID, optOut)
		cancel()
		if err != nil {
			return stopped, err
		}
		if fresh {
			stopped = append(stopped, drop)
		}
	}
	return stopped, nil
}

// confirmDropped sends the answer a typed STOP gets (keyword) to the person behind each tap that optOutDropped recorded.
// A person who tapped «Stop promotions» on a line that takes no taps then learns that they are opted out. The tap's claim
// keeps it to one answer: it is stored before the send, so Meta's retry, or a delivery again after a router stopped during
// the send, finds the tap claimed and sends nothing. The send runs on the request, because a queued send would need a
// record of its own to stay at most once, and taps that opt out are rare.
func (b *Bridge) confirmDropped(ctx context.Context, stopped []droppedMessage) {
	if len(stopped) == 0 {
		return
	}
	// Meta hanging up must not cut a confirmation that started, because its retry would not send it again. All the
	// confirmations of the delivery share one timeout, so Meta waits for it once, however many taps the delivery holds.
	confirming, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.confirmTimeout)
	defer cancel()
	for _, drop := range stopped {
		thread, err := b.droppedThread(confirming, drop)
		if err == nil {
			b.sendAnswer(confirming, thread, optOutAnswer(b.useCase(confirming, thread)))
		} else {
			b.logger.Error("could not read whom to confirm a dropped tap to", "connector", drop.connection.ConnectorID,
				"connection", drop.connection.ID, "error", err)
		}
	}
}

// droppedThread is the thread a dropped message would be on, unlinked, for a keyword's answer to reach the person. Its
// parts come from the connector's latest revision, because the events route read the message with it and the
// connection's own revision may not read it at all, as revision 3 reads no tap.
func (b *Bridge) droppedThread(ctx context.Context, drop droppedMessage) (store.ChannelThread, error) {
	latest, err := b.store.ConnectorDefinitions.Latest(ctx, drop.connection.CustomerID, drop.connection.ConnectorID)
	if err != nil {
		return store.ChannelThread{}, err
	}
	read, _, err := b.read(drop.connection, latest, drop.message)
	if err != nil {
		return store.ChannelThread{}, err
	}
	return store.ChannelThread{
		CustomerID: drop.connection.CustomerID, ConnectorID: drop.message.ConnectorID, ProviderUnitID: drop.message.ProviderUnitID,
		ConnectionID: drop.connection.ID, ThreadParts: read.ThreadParts,
	}, nil
}

// droppedLine is the account a dropped message's claim is kept under in channel_deliveries: the customer, the connector
// and the provider unit. The customer is part of it because two customers may each connect the same number and both
// get its deliveries. The "bridge/" prefix keeps it apart from internal/channels' account ids, which are ids of
// channel_accounts.
func droppedLine(customerID string, message core.InboundMessage) string {
	return "bridge/" + customerID + "/" + message.ConnectorID + "/" + message.ProviderUnitID
}

// optOut returns the record that a STOP from author adds to the customer's opt-outs.
func (source episodeSource) optOut(customerID, author string) *store.OptOut {
	return &store.OptOut{CustomerID: customerID, Recipient: source.recipientOf(author), Channel: source.optOuts, Source: optOutSource}
}

// optsOut is whether a message is a STOP on a connector with an opt-out channel, which keyword
// records in the customer's opt-outs. The worker never gives its row up (Bridge.attempt): an
// opt-out must be honoured (CTIA 5.1.3, FCC 47 CFR 64.1200(a)(10)), so a store that keeps
// failing delays the record, never drops it.
func optsOut(message core.InboundMessage) bool {
	stop, _, _ := keywordsOf(message)
	return episodeSources[message.ConnectorID].optOuts != "" && stop
}

// telnyxAnswered is whether Telnyx answered a keyword itself: «When a user sends an opt-in,
// opt-out, or help keyword, the inbound message webhook includes an autoresponse_type field»,
// «STOP», «START» or «HELP» in the page's examples. Telnyx answers STOP, START and HELP
// whatever the customer configures («the defaults always remain active») and refuses a send
// to a number that texted STOP (40300, «Blocked due to STOP message»), so the bridge answers
// only the words Telnyx does not, such as REVOKE and OPT OUT. Page:
// https://developers.telnyx.com/docs/messaging/messages/advanced-opt-in-out (opened October 8,
// 2026). # unverified: whether the field is absent or null on a message Telnyx did not
// answer; either reads as not answered.
func telnyxAnswered(raw []byte) bool {
	var event struct {
		Data struct {
			Payload struct {
				AutoresponseType string `json:"autoresponse_type"`
			} `json:"payload"`
		} `json:"data"`
	}
	return json.Unmarshal(raw, &event) == nil && event.Data.Payload.AutoresponseType != ""
}

// whatsAppTap is whether a WhatsApp message is a tap on a quick-reply button of a template:
// «"type": "button"» in Meta's button webhook reference (whatsapp.yaml, [button]). The message
// is the one in its raw delivery with its id, since a delivery may batch several.
func whatsAppTap(message core.InboundMessage) bool {
	var event struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Messages []struct {
						ID   string `json:"id"`
						Type string `json:"type"`
					} `json:"messages"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(message.Raw, &event) != nil {
		return false
	}
	for _, entry := range event.Entry {
		for _, change := range entry.Changes {
			for _, read := range change.Value.Messages {
				if read.ID == message.ProviderMessageID {
					return read.Type == "button"
				}
			}
		}
	}
	return false
}

// detached is ctx without its cancellation, bounded by queueTimeout, for the transaction that
// claims and queues a message (store.ChannelInbounds.Accept): a provider that hangs up cancels
// the request's context (net/http), and the message is queued all the same.
func (b *Bridge) detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), b.queueTimeout)
}

// useCase is the 10DLC use case a thread's line sends as, whose texts answer a keyword
// (internal/channels/keywords.go reads it the same way). The line is the provider unit: the
// customer's number in E.164 on Telnyx and Linq (telnyx.yaml, linq.yaml). WhatsApp's is the
// business number's phone_number_id (whatsapp.yaml), which no number is stored under, so a
// WhatsApp line has the customer's default use case. None, or a store that fails, is the zero
// use case, whose empty texts leave today's; the keyword is answered either way.
func (b *Bridge) useCase(ctx context.Context, thread store.ChannelThread) store.UseCase {
	useCase, err := b.store.UseCases.GetForNumber(ctx, thread.CustomerID, thread.ProviderUnitID)
	if err != nil && !errors.Is(err, store.ErrUnknownUseCase) {
		b.logger.Error("could not find the use case a line sends as", "connector", thread.ConnectorID,
			"channel", thread.ChannelID, "error", err)
	}
	return useCase
}

// keywordOf is a message as a keyword: its words in upper case, without the punctuation
// around them. The CTIA's 5.1.3: an opt-out «should not be impacted by any de minimis
// variances ... such as capitalization, punctuation, or any letter-case sensitivities». So
// "Stop." and "opt-out" are STOP and OPT OUT, and "stop texting me" is no keyword.
func keywordOf(text string) string {
	words := strings.FieldsFunc(strings.ToUpper(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	return strings.Join(words, " ")
}
