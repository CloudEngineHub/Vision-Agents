package channelbridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// whatsAppReaction is a person's reaction to a message, from $.entry[*].changes[*].value.messages[*]
// of type reaction: «"reaction": {"message_id": <wamid>, "emoji": ...}», an empty emoji taking it
// back (https://developers.facebook.com/docs/whatsapp/cloud-api/webhooks/reference/messages/reaction).
type whatsAppReaction struct {
	unit, from, wamid, emoji string
}

// whatsAppReactions are the reactions of a WhatsApp webhook's body. The manifest reads no
// reaction (whatsapp.yaml), so they are read here. A body that is not JSON has none.
func whatsAppReactions(body []byte) []whatsAppReaction {
	var event struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Metadata struct {
						PhoneNumberID string `json:"phone_number_id"`
					} `json:"metadata"`
					Messages []struct {
						From     string `json:"from"`
						Type     string `json:"type"`
						Reaction struct {
							MessageID string `json:"message_id"`
							Emoji     string `json:"emoji"`
						} `json:"reaction"`
					} `json:"messages"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &event) != nil {
		return nil
	}
	var reactions []whatsAppReaction
	for _, entry := range event.Entry {
		for _, change := range entry.Changes {
			for _, message := range change.Value.Messages {
				if message.Type == "reaction" && message.From != "" && message.Reaction.MessageID != "" {
					reactions = append(reactions, whatsAppReaction{unit: change.Value.Metadata.PhoneNumberID, from: message.From,
						wamid: message.Reaction.MessageID, emoji: message.Reaction.Emoji})
				}
			}
		}
	}
	return reactions
}

// Reactions writes the reactions of a WhatsApp webhook's body into Chat, as the person, on the
// Chat message of the WhatsApp message each names: a staff message the bridge sent
// (store.BridgeMessages) or the person's own (inboundMessageID). A reaction to a message the
// bridge has no Chat message for, or of a person with no thread, is dropped. A Chat write that
// fails costs the reaction, not the webhook's messages, so it is logged.
func (b *Bridge) Reactions(ctx context.Context, customerID string, body []byte) {
	for _, reaction := range whatsAppReactions(body) {
		if err := b.react(ctx, customerID, reaction); err != nil {
			b.logger.Warn("could not write a WhatsApp reaction into Chat", "app_id", customerID, "error", err)
		}
	}
}

func (b *Bridge) react(ctx context.Context, customerID string, reaction whatsAppReaction) error {
	thread, err := b.store.ChannelThreads.GetByKey(ctx, customerID, store.ChannelThreadKey{
		ConnectorID: store.WhatsAppConnector, ProviderUnitID: reaction.unit, ThreadKey: reaction.from,
	})
	if errors.Is(err, store.ErrNoChannelThread) {
		return nil
	}
	if err != nil {
		return err
	}
	messageID, err := b.chatMessageOf(ctx, thread, reaction.wamid)
	if err != nil {
		return err
	}
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return err
	}
	person := thread.PersonUserID()
	if reaction.emoji == "" {
		held, err := bound.Client.Chat().QueryReactions(ctx, messageID, &getstream.QueryReactionsRequest{
			Filter: map[string]any{"user_id": person},
		})
		if err != nil {
			return dropUnknown(err)
		}
		for _, theirs := range held.Data.Reactions {
			if _, err := bound.Client.Chat().DeleteReaction(ctx, messageID, theirs.Type, &getstream.DeleteReactionRequest{UserID: &person}); err != nil {
				return dropUnknown(err)
			}
		}
		return nil
	}
	// skip_bridge: Chat does not hand the reaction back to be sent to WhatsApp as staff's.
	// WhatsApp holds one reaction per person and message, so it replaces the person's others.
	_, err = bound.Client.Chat().SendReaction(ctx, messageID, &getstream.SendReactionRequest{
		Reaction:      getstream.ReactionRequest{Type: chatReactionType(reaction.emoji), UserID: &person, Custom: map[string]any{SkipBridgeField: true}},
		EnforceUnique: getstream.PtrTo(true),
	})
	return dropUnknown(err)
}

// chatMessageOf is the Chat message of a WhatsApp message in thread: the staff message the
// bridge sent under that wamid, else the person's own message the bridge wrote.
func (b *Bridge) chatMessageOf(ctx context.Context, thread store.ChannelThread, wamid string) (string, error) {
	sent, err := b.store.BridgeMessages.Get(ctx, thread.CustomerID, wamid)
	if err == nil {
		return sent.ChatMessageID, nil
	}
	if !errors.Is(err, store.ErrNoBridgeMessage) {
		return "", err
	}
	return inboundMessageID(thread.ChannelID, wamid), nil
}

// dropUnknown is nil for a Chat refusal for good, such as a reaction to a message Chat does not
// have (an agent's reply the bridge keeps no id of): nothing later gets past it.
func dropUnknown(err error) error {
	if refusedForGood(err) {
		return nil
	}
	return stack.Wrap(err)
}

// chatReactionType is the Chat reaction type of a WhatsApp emoji: the default type whose emoji it
// is (reactionEmoji), else the emoji itself.
func chatReactionType(emoji string) string {
	for reactionType, mapped := range reactionEmoji {
		if mapped == emoji {
			return reactionType
		}
	}
	return emoji
}

// whatsAppContext is the wamid a person's WhatsApp message replies to, its «"context": {"id":
// <wamid>}», read from the delivery's body by the message's id; "" when it quotes nothing.
func whatsAppContext(body []byte, wamid string) string {
	var event struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Messages []struct {
						ID      string `json:"id"`
						Context struct {
							ID string `json:"id"`
						} `json:"context"`
					} `json:"messages"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &event) != nil {
		return ""
	}
	for _, entry := range event.Entry {
		for _, change := range entry.Changes {
			for _, message := range change.Value.Messages {
				if message.ID == wamid {
					return message.Context.ID
				}
			}
		}
	}
	return ""
}

// whatsAppProfileName is the WhatsApp profile name Meta sends with the sender's messages
// (value.contacts[].profile.name for the contact whose wa_id is from), "" when it sends none.
func whatsAppProfileName(body []byte, from string) string {
	var event struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Contacts []struct {
						WAID    string `json:"wa_id"`
						Profile struct {
							Name string `json:"name"`
						} `json:"profile"`
					} `json:"contacts"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &event) != nil {
		return ""
	}
	for _, entry := range event.Entry {
		for _, change := range entry.Changes {
			for _, contact := range change.Value.Contacts {
				if contact.WAID == from {
					return strings.TrimSpace(contact.Profile.Name)
				}
			}
		}
	}
	return ""
}
