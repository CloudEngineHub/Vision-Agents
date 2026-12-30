package conversation

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ModerationBlocked is emitted when Stream Moderation blocks a message written for the
// conversation (either the user's message or the agent's final reply).
type ModerationBlocked struct {
	CID       string   `json:"conversation_id"`
	MessageID string   `json:"message_id"`
	CommandID string   `json:"request_id,omitempty"`
	Role      string   `json:"role"`
	Action    string   `json:"action,omitempty"`
	Labels    []string `json:"labels,omitempty"`
}

// updateMessagePartialRequest matches getstream.UpdateMessagePartialRequest with force_moderation
// added so server-side partial updates can opt into Stream Moderation before the SDK exposes it.
type updateMessagePartialRequest struct {
	SkipEnrichUrl   *bool                  `json:"skip_enrich_url,omitempty"`
	SkipPush        *bool                  `json:"skip_push,omitempty"`
	UserID          *string                `json:"user_id,omitempty"`
	Unset           []string               `json:"unset"`
	Set             map[string]any         `json:"set"`
	User            *getstream.UserRequest `json:"user,omitempty"`
	ForceModeration *bool                  `json:"force_moderation,omitempty"`
}

// UpdateMessagePartialWithModeration sends a partial message update to Stream Chat, adding
// force_moderation: true when forceModeration is set.
func UpdateMessagePartialWithModeration(
	ctx context.Context,
	client *getstream.Stream,
	id string,
	request *getstream.UpdateMessagePartialRequest,
	forceModeration bool,
) (*getstream.StreamResponse[getstream.UpdateMessagePartialResponse], error) {
	if !forceModeration {
		return client.Chat().UpdateMessagePartial(ctx, id, request)
	}
	wire := updateMessagePartialRequest{
		SkipEnrichUrl:   request.SkipEnrichUrl,
		SkipPush:        request.SkipPush,
		UserID:          request.UserID,
		Unset:           request.Unset,
		Set:             request.Set,
		User:            request.User,
		ForceModeration: new(true),
	}
	var result getstream.UpdateMessagePartialResponse
	return getstream.MakeRequest[updateMessagePartialRequest, getstream.UpdateMessagePartialResponse](
		client.Client,
		ctx,
		http.MethodPut,
		"/api/v2/chat/messages/{id}",
		nil,
		&wire,
		&result,
		map[string]string{"id": id},
	)
}

// ModerationBlocks reports whether a Stream Chat moderation result has a blocking action (bounce or remove).
func ModerationBlocks(mod *getstream.ModerationV2Response) bool {
	if mod == nil {
		return false
	}
	return strings.EqualFold(mod.Action, "bounce") || strings.EqualFold(mod.Action, "remove")
}

// MessageBlocked reports whether Stream Chat returned a moderation-blocked message
// (type "error" or a bounce/remove moderation action), along with its action and triggered labels.
func MessageBlocked(msg *getstream.MessageResponse) (blocked bool, action string, labels []string) {
	if msg == nil {
		return false, "", nil
	}
	return messageFieldsBlocked(msg.Type, msg.Moderation)
}

func messageFieldsBlocked(msgType string, mod *getstream.ModerationV2Response) (blocked bool, action string, labels []string) {
	if msgType != "error" && !ModerationBlocks(mod) {
		return false, "", nil
	}
	if mod != nil {
		action = strings.ToLower(strings.TrimSpace(mod.Action))
		labels = moderationLabels(mod)
	}
	return true, action, labels
}

func moderationLabels(mod *getstream.ModerationV2Response) []string {
	if mod == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var labels []string
	add := func(label string) {
		label = strings.TrimSpace(label)
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
	}
	for _, h := range mod.TextHarms {
		add(h)
	}
	for _, h := range mod.ImageHarms {
		add(h)
	}
	for _, b := range mod.BlocklistsMatched {
		add(b)
	}
	if mod.BlocklistMatched != nil {
		add(*mod.BlocklistMatched)
	}
	if mod.SemanticFilterMatched != nil {
		add(*mod.SemanticFilterMatched)
	}
	if mod.PlatformCircumvented != nil && *mod.PlatformCircumvented {
		add("platform_circumvention")
	}
	slices.Sort(labels)
	return labels
}

// PrecheckModeration checks text against Stream Moderation's chat:agent policy in test mode
// before a destructive branch rewind. When moderation is disabled, or when the check allows
// the text (or is unavailable, leaving SendMessage's force_moderation as the authoritative
// check), blocked is false. When the policy blocks the text, the command is recorded as
// blocked, ModerationBlocked is emitted, and blocked is true so the caller skips the rewind.
func (c *Conversation) PrecheckModeration(ctx context.Context, id, text, clientID string) (CommandReceipt, bool, error) {
	if !c.isModerated() {
		return CommandReceipt{}, false, nil
	}
	c.mu.Lock()
	if !c.active {
		c.mu.Unlock()
		return CommandReceipt{}, false, nil
	}
	author := c.userAuthor()
	cid := c.data.CID
	customer := c.data.Customer
	c.mu.Unlock()

	if ctx == nil {
		ctx = c.ctx
	}
	client, err := c.chat(ctx)
	if err != nil {
		return CommandReceipt{}, false, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := client.Moderation().Check(checkCtx, &getstream.CheckRequest{
		EntityID:        id,
		EntityType:      "stream:chat:v1:message",
		EntityCreatorID: author,
		ConfigKey:       getstream.PtrTo("chat:agent"),
		TestMode:        getstream.PtrTo(true),
		ModerationPayload: &getstream.ModerationPayload{
			Texts: []string{text},
		},
		Options: map[string]any{"force_sync": true},
	})
	if err != nil || resp == nil {
		return CommandReceipt{}, false, nil
	}
	action := strings.ToLower(strings.TrimSpace(resp.Data.RecommendedAction))
	if action != "bounce" && action != "remove" {
		return CommandReceipt{}, false, nil
	}
	labels := checkResponseLabels(resp.Data)
	digest := commandDigest(text, nil, nil)
	if !validClientID.MatchString(clientID) {
		clientID = ""
	}
	receipt := CommandReceipt{CommandID: id, UserMessageID: id, State: "failed", Blocked: true}
	c.mu.Lock()
	if !c.active {
		c.mu.Unlock()
		return CommandReceipt{}, false, stack.Wrap(errors.New("conversation is not open"))
	}
	if c.data.Commands == nil {
		c.data.Commands = map[string]commandRecord{}
	}
	c.data.Commands[id] = commandRecord{CommandReceipt: receipt, Digest: digest, Initiator: c.data.Owner, ClientID: clientID}
	c.mu.Unlock()
	c.service.logger.Info("an edited user message Stream Moderation blocked is not rewound",
		"app_id", customer, "cid", cid, "message", id, "action", action)
	c.notifyModerationBlocked(ModerationBlocked{
		CID:       cid,
		MessageID: id,
		CommandID: id,
		Role:      "user",
		Action:    action,
		Labels:    labels,
	})
	return receipt, true, nil
}

// DeleteBlockedMessage hard-deletes a moderation-blocked user message (such as one persisted
// with type "error" by Stream Chat's "remove" action) so a rewound branch can be restored
// onto a clean channel. A 404 is ignored because "bounce" does not persist the message.
func (c *Conversation) DeleteBlockedMessage(ctx context.Context, messageID string) error {
	if messageID == "" {
		return nil
	}
	if ctx == nil {
		ctx = c.ctx
	}
	client, err := c.chat(ctx)
	if err != nil {
		return stack.Wrap(err)
	}
	delCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hard := true
	if _, err := client.Chat().DeleteMessage(delCtx, messageID, &getstream.DeleteMessageRequest{Hard: &hard}); err != nil {
		if refused, ok := errors.AsType[*getstream.StreamError](err); ok && refused.StatusCode == http.StatusNotFound {
			return nil
		}
		return stack.Wrap(err)
	}
	return nil
}

func checkResponseLabels(resp getstream.CheckResponse) []string {
	if resp.Item == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var labels []string
	add := func(label string) {
		label = strings.TrimSpace(label)
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
	}
	for _, flag := range resp.Item.Flags {
		for _, l := range flag.Labels {
			add(l)
		}
		if len(flag.Labels) == 0 && flag.Reason != nil {
			add(*flag.Reason)
		}
	}
	slices.Sort(labels)
	return labels
}
