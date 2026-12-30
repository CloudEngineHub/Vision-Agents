package conversation

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

type ModerationSuite struct {
	suite.Suite
	chat    *chattest.Server
	service *Service
	conv    *Conversation
	channel string
	mu      sync.Mutex
	blocked []ModerationBlocked
}

func TestModerationSuite(t *testing.T) {
	suite.Run(t, new(ModerationSuite))
}

func (s *ModerationSuite) SetupTest() {
	s.chat = chattest.NewServer(s.T())
	s.service = NewForChat(s.chat.Client)
	s.T().Cleanup(s.service.Close)
	s.channel = "mod-" + uuid.NewString()
	conv, _, _, err := s.service.CreateInApp(s.T().Context(), 0, "customer", "agent", "agent:"+s.channel, "user-1", "", nil, "")
	s.Require().NoError(err)
	s.conv = conv
	s.blocked = nil
	s.conv.AttachModeration(func(b ModerationBlocked) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.blocked = append(s.blocked, b)
	})
}

func (s *ModerationSuite) drained() {
	s.Require().Eventually(func() bool {
		return len(s.service.pending("customer", "agent:"+s.channel)) == 0
	}, 5*time.Second, 10*time.Millisecond)
}

func (s *ModerationSuite) blockedEvents() []ModerationBlocked {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ModerationBlocked(nil), s.blocked...)
}

func (s *ModerationSuite) TestDisabledModerationNeverSendsForceModeration() {
	s.conv.Moderate(false)
	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-1", "hello", "", nil)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.conv.Observe(agent.ResponseDelta{Text: "hi there"})
	s.conv.Observe(agent.Responded{})
	s.drained()

	for _, req := range s.chat.Requests(s.chat.Key) {
		s.False(req.ForceModeration, "unexpected force_moderation on %s %s", req.Method, req.Path)
	}
}

func (s *ModerationSuite) TestEnabledModerationForcesModerationOnlyOnUserSendAndFinalAssistantUpdate() {
	s.conv.Moderate(true)
	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-2", "hello", "", nil)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.NotEmpty(receipt.AssistantMessageID)

	// Wait for assistant placeholder create, stream a delta (triggers ephemeral update), then finish.
	s.drained()
	s.conv.Observe(agent.ResponseDelta{Text: "streaming chunk"})
	s.Require().Eventually(func() bool {
		for _, req := range s.chat.Requests(s.chat.Key) {
			if strings.HasSuffix(req.Path, "/ephemeral") {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	s.conv.Observe(agent.Responded{})
	s.drained()

	var userSendForce, assistantCreateForce, ephemeralForce, finalUpdateForce bool
	var sawUserSend, sawAssistantCreate, sawEphemeral, sawFinalUpdate bool
	for _, req := range s.chat.Requests(s.chat.Key) {
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "hello":
			sawUserSend = true
			userSendForce = req.ForceModeration
		case req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "":
			sawAssistantCreate = true
			assistantCreateForce = req.ForceModeration
		case strings.HasSuffix(req.Path, "/ephemeral"):
			sawEphemeral = true
			if req.ForceModeration {
				ephemeralForce = true
			}
		case req.Method == http.MethodPut && strings.HasSuffix(req.Path, "/messages/"+receipt.AssistantMessageID):
			sawFinalUpdate = true
			finalUpdateForce = req.ForceModeration
		}
	}
	s.True(sawUserSend)
	s.True(userSendForce, "user SendMessage must set force_moderation: true")
	s.True(sawAssistantCreate)
	s.False(assistantCreateForce, "empty assistant thinking placeholder must not set force_moderation")
	s.True(sawEphemeral)
	s.False(ephemeralForce, "ephemeral streaming updates must not set force_moderation")
	s.True(sawFinalUpdate)
	s.True(finalUpdateForce, "final durable assistant UpdateMessagePartial must set force_moderation: true")
}

func (s *ModerationSuite) TestBouncedUserMessageCreatesNoAssistantPlaceholderAndEmitsModerationBlocked() {
	s.conv.Moderate(true)
	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "banned") {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})

	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-bounce", "banned words", "", nil)
	s.Require().NoError(err)
	s.True(receipt.Blocked)
	s.Empty(receipt.AssistantMessageID)
	s.Equal("failed", receipt.State)
	s.Empty(s.chat.Visible(s.channel), "no assistant placeholder should be written")

	events := s.blockedEvents()
	s.Require().Len(events, 1)
	s.Equal("user", events[0].Role)
	s.Equal("cmd-bounce", events[0].MessageID)
	s.Equal("bounce", events[0].Action)
	s.Equal([]string{"harassment"}, events[0].Labels)

	// Retrying the same request_id returns a duplicate blocked receipt without re-calling Chat.
	before := len(s.chat.Requests(s.chat.Key))
	retry, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-bounce", "banned words", "", nil)
	s.Require().NoError(err)
	s.True(retry.Duplicate)
	s.True(retry.Blocked)
	s.Empty(retry.AssistantMessageID)
	s.Equal(before, len(s.chat.Requests(s.chat.Key)))
}

func (s *ModerationSuite) openThreadConversation() (*Conversation, string) {
	threadChannel := ThreadChannelPrefix + uuid.NewString()
	threadCID := "agent:" + threadChannel
	ctx := RouterOpensThread(s.T().Context(), threadCID)
	_, err := s.chat.Client.Chat().GetOrCreateChannel(ctx, "agent", threadChannel, &getstream.GetOrCreateChannelRequest{
		Data: &getstream.ChannelInput{
			CreatedByID: getstream.PtrTo("user-1"),
			Custom: map[string]any{
				CustomerField:      "customer",
				"support_agent_id": "agent",
			},
		},
	})
	s.Require().NoError(err)
	threadConv, _, _, err := s.service.OpenInApp(ctx, 0, "customer", "agent", threadCID, "", "", nil, "")
	s.Require().NoError(err)
	threadConv.Moderate(true)
	return threadConv, threadCID
}

func (s *ModerationSuite) TestBouncedFinalAssistantReplySuppressesFinishedReplyAndSettlesPlaceholder() {
	// Open on a thread channel so FinishedReply would fire if the reply were allowed.
	threadConv, threadCID := s.openThreadConversation()

	var finishedReplies []FinishedReply
	var finishedMu sync.Mutex
	s.service.OnFinishedReply(func(reply FinishedReply) {
		finishedMu.Lock()
		defer finishedMu.Unlock()
		finishedReplies = append(finishedReplies, reply)
	})
	var blocked []ModerationBlocked
	var blockedMu sync.Mutex
	threadConv.AttachModeration(func(b ModerationBlocked) {
		blockedMu.Lock()
		defer blockedMu.Unlock()
		blocked = append(blocked, b)
	})

	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "unsafe reply") {
			return "bounce", []string{"toxicity"}
		}
		return "keep", nil
	})

	receipt, err := threadConv.BeginFollowUp("fu-1", "normal question", "")
	s.Require().NoError(err)
	threadConv.Observe(agent.ResponseDelta{Text: "unsafe reply"})
	threadConv.Observe(agent.Responded{})

	s.Require().Eventually(func() bool {
		return len(s.service.pending("customer", threadCID)) == 0
	}, 5*time.Second, 10*time.Millisecond)

	s.Require().Eventually(func() bool {
		blockedMu.Lock()
		defer blockedMu.Unlock()
		return len(blocked) == 1
	}, 5*time.Second, 10*time.Millisecond)

	finishedMu.Lock()
	s.Empty(finishedReplies, "blocked reply must never trigger FinishedReply")
	finishedMu.Unlock()

	blockedMu.Lock()
	s.Equal("assistant", blocked[0].Role)
	s.Equal(receipt.AssistantMessageID, blocked[0].MessageID)
	s.Equal("bounce", blocked[0].Action)
	s.Equal([]string{"toxicity"}, blocked[0].Labels)
	blockedMu.Unlock()

	// Verify the assistant placeholder was settled without force_moderation so clients are not stuck on generating.
	stored := s.chat.Message(receipt.AssistantMessageID)
	s.Require().NotNil(stored)
	s.Equal("", stored["text"])
	custom, _ := stored["custom"].(map[string]any)
	s.Equal(false, custom["generating"])
	s.Equal(map[string]any{"kind": "moderation"}, custom[BlockedField])
}

func (s *ModerationSuite) TestRemovedFinalAssistantReplySuppressesFinishedReplyAndEmitsBlocked() {
	threadConv, _ := s.openThreadConversation()

	var finishedCount int
	var finishedMu sync.Mutex
	s.service.OnFinishedReply(func(FinishedReply) {
		finishedMu.Lock()
		defer finishedMu.Unlock()
		finishedCount++
	})
	var blocked []ModerationBlocked
	var blockedMu sync.Mutex
	threadConv.AttachModeration(func(b ModerationBlocked) {
		blockedMu.Lock()
		defer blockedMu.Unlock()
		blocked = append(blocked, b)
	})

	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "removed reply") {
			return "remove", []string{"hate_speech"}
		}
		return "keep", nil
	})

	_, err := threadConv.BeginFollowUp("fu-2", "normal question", "")
	s.Require().NoError(err)
	threadConv.Observe(agent.ResponseDelta{Text: "removed reply"})
	threadConv.Observe(agent.Responded{})

	s.Require().Eventually(func() bool {
		blockedMu.Lock()
		defer blockedMu.Unlock()
		return len(blocked) == 1
	}, 5*time.Second, 10*time.Millisecond)

	finishedMu.Lock()
	s.Zero(finishedCount)
	finishedMu.Unlock()

	blockedMu.Lock()
	s.Equal("remove", blocked[0].Action)
	s.Equal([]string{"hate_speech"}, blocked[0].Labels)
	blockedMu.Unlock()
}

func (s *ModerationSuite) TestPostModeratesFinishedAssistantReplyAndSkipsFinishedReplyWhenBlocked() {
	_, threadCID := s.openThreadConversation()

	var finished []FinishedReply
	var finishedMu sync.Mutex
	s.service.OnFinishedReply(func(reply FinishedReply) {
		finishedMu.Lock()
		defer finishedMu.Unlock()
		finished = append(finished, reply)
	})

	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "unsafe image caption") {
			return "bounce", []string{"toxicity"}
		}
		return "keep", nil
	})

	// Moderated Post that gets bounced must send force_moderation: true and skip FinishedReply.
	err := s.service.Post(s.T().Context(), "customer", 0, threadCID, "agent", "post-blocked", time.Now().UTC(), "unsafe image caption", nil, true)
	s.Require().NoError(err)

	finishedMu.Lock()
	s.Empty(finished, "bounced Service.Post must not fire FinishedReply")
	finishedMu.Unlock()

	var sawForced bool
	for _, req := range s.chat.Requests(s.chat.Key) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "unsafe image caption" {
			sawForced = req.ForceModeration
		}
	}
	s.True(sawForced, "moderated Service.Post must set force_moderation: true")

	// Unmoderated Post bypasses force_moderation and fires FinishedReply.
	err = s.service.Post(s.T().Context(), "customer", 0, threadCID, "agent", "post-unmod", time.Now().UTC(), "unsafe image caption", nil, false)
	s.Require().NoError(err)
	finishedMu.Lock()
	s.Require().Len(finished, 1)
	s.Equal("post-unmod", finished[0].MessageID)
	finishedMu.Unlock()
}

func (s *ModerationSuite) TestAlreadyWrittenRetryRecoversModeratedCommandWithNewStartedAt() {
	s.conv.Moderate(true)

	// 1. Pre-store an allowed user message under cmd-retry with an earlier StartedAt (simulating a
	// previous SendMessage that landed on Stream Chat before its HTTP response timed out).
	earlier := time.Now().UTC().Add(-2 * time.Second)
	u := Message{
		ID: "cmd-retry-ok", CommandID: "cmd-retry-ok", Role: "user", Text: "hello retry",
		State: "completed", StartedAt: earlier, StateStartedAt: earlier, FinishedAt: &earlier, Tools: []Tool{},
	}
	_, blocked, err := s.conv.sendWith(s.T().Context(), s.chat.Client, operation{Message: u, Create: true, Author: "user-1"}, false, nil)
	s.Require().NoError(err)
	s.Nil(blocked)

	// Retry via BeginCommandWithTurnCtx creates a fresh StartedAt and hits AlreadyWritten;
	// recovery must match on CommandID and succeed idempotently.
	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-retry-ok", "hello retry", "", nil)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.NotEmpty(receipt.AssistantMessageID)

	// 2. Pre-store a removed user message under cmd-retry-removed with an earlier StartedAt.
	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && text == "remove me" {
			return "remove", []string{"hate_speech"}
		}
		return "keep", nil
	})
	removedMsg := Message{
		ID: "cmd-retry-removed", CommandID: "cmd-retry-removed", Role: "user", Text: "remove me",
		State: "completed", StartedAt: earlier, StateStartedAt: earlier, FinishedAt: &earlier, Tools: []Tool{},
	}
	_, blocked, err = s.conv.sendWith(s.T().Context(), s.chat.Client, operation{Message: removedMsg, Create: true, Author: "user-1"}, false, nil)
	s.Require().NoError(err)
	s.Require().NotNil(blocked)

	// Finish the earlier turn so the conversation is idle for the next command.
	s.conv.Observe(agent.Responded{})
	s.drained()

	// Retry via BeginCommandWithTurnCtx hits AlreadyWritten on the removed message and must detect Blocked.
	removedReceipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-retry-removed", "remove me", "", nil)
	s.Require().NoError(err)
	s.True(removedReceipt.Blocked)
	s.Equal("failed", removedReceipt.State)
	s.Empty(removedReceipt.AssistantMessageID)
}

func (s *ModerationSuite) TestMaskedTextFromStreamModerationIsPropagated() {
	threadConv, threadCID := s.openThreadConversation()

	var finished []FinishedReply
	var finishedMu sync.Mutex
	s.service.OnFinishedReply(func(reply FinishedReply) {
		finishedMu.Lock()
		defer finishedMu.Unlock()
		finished = append(finished, reply)
	})

	s.chat.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "123-45-6789") {
			return "mask", strings.ReplaceAll(text, "123-45-6789", "***"), []string{"pii"}
		}
		return "", "", nil
	})

	// User message masked on SendMessage propagates ModeratedText on CommandReceipt.
	receipt, err := threadConv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask", "my ssn is 123-45-6789", "", nil)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.Equal("my ssn is ***", receipt.ModeratedText)

	// Assistant final reply masked on UpdateMessagePartial propagates masked text to FinishedReply.
	threadConv.Observe(agent.ResponseDelta{Text: "echoing 123-45-6789"})
	threadConv.Observe(agent.Responded{})
	s.Require().Eventually(func() bool {
		return len(s.service.pending("customer", threadCID)) == 0
	}, 5*time.Second, 10*time.Millisecond)

	s.Require().Eventually(func() bool {
		finishedMu.Lock()
		defer finishedMu.Unlock()
		return len(finished) == 1
	}, 5*time.Second, 10*time.Millisecond)

	finishedMu.Lock()
	s.Equal("echoing ***", finished[0].Text)
	finishedMu.Unlock()
}

func (s *ModerationSuite) TestMaskedCommandRetryAcceptsBothOriginalAndMaskedTextAcrossRestart() {
	s.conv.Moderate(true)
	s.chat.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "123-45-6789") {
			return "mask", strings.ReplaceAll(text, "123-45-6789", "***"), []string{"pii"}
		}
		return "", "", nil
	})

	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "my ssn is 123-45-6789", "", nil)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.Equal("my ssn is ***", receipt.ModeratedText)

	// 1. Live retry with masked text (e.g. dispatch worker echoing ModeratedText) succeeds as duplicate.
	maskedRetry, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "my ssn is ***", "", nil)
	s.Require().NoError(err)
	s.True(maskedRetry.Duplicate)
	s.Equal(receipt.AssistantMessageID, maskedRetry.AssistantMessageID)

	// 2. Live retry with original unmasked text also succeeds as duplicate.
	origRetry, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "my ssn is 123-45-6789", "", nil)
	s.Require().NoError(err)
	s.True(origRetry.Duplicate)
	s.Equal(receipt.AssistantMessageID, origRetry.AssistantMessageID)

	// 3. Unrelated text still fails with ErrCommandConflict.
	_, err = s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "something else", "", nil)
	s.Require().ErrorIs(err, ErrCommandConflict)

	s.conv.Observe(agent.ResponseDelta{Text: "done"})
	s.conv.Observe(agent.Responded{})
	s.drained()
	s.conv.Release()

	// 4. Simulate router restart: a new Service reopens the channel and rebuilds commandsIn
	// from the stored masked message and its persisted original command digest.
	restarted := NewForChat(s.chat.Client)
	s.T().Cleanup(restarted.Close)
	reopened, _, _, err := restarted.OpenInApp(s.T().Context(), 0, "customer", "agent", "agent:"+s.channel, "user-1", "", nil, "")
	s.Require().NoError(err)

	// Both moderated (beginModeratedCommand) and unmoderated (beginCommandCtx) paths must
	// accept either the original unmasked text or the masked text after restart.
	for _, moderated := range []bool{true, false} {
		reopened.Moderate(moderated)

		afterRestartOrig, err := reopened.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "my ssn is 123-45-6789", "", nil)
		s.Require().NoError(err, "original text retry after restart must succeed (moderated=%v)", moderated)
		s.True(afterRestartOrig.Duplicate)
		s.Equal(receipt.AssistantMessageID, afterRestartOrig.AssistantMessageID)

		afterRestartMasked, err := reopened.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "my ssn is ***", "", nil)
		s.Require().NoError(err, "masked text retry after restart must succeed (moderated=%v)", moderated)
		s.True(afterRestartMasked.Duplicate)
		s.Equal(receipt.AssistantMessageID, afterRestartMasked.AssistantMessageID)

		_, err = reopened.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-retry", "different content", "", nil)
		s.Require().ErrorIs(err, ErrCommandConflict, "unrelated text must still conflict (moderated=%v)", moderated)
	}
}

func (s *ModerationSuite) TestMaskedPhotoCommandRetryConsistentAcrossRestart() {
	s.conv.Moderate(true)
	s.chat.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "123-45-6789") {
			return "mask", strings.ReplaceAll(text, "123-45-6789", "***"), []string{"pii"}
		}
		return "", "", nil
	})

	teapot := llm.ImagePart{MIME: "image/jpeg", Data: []byte("teapot")}
	kettle := llm.ImagePart{MIME: "image/jpeg", Data: []byte("kettle")}
	photos, err := s.conv.PublishPhotos(s.T().Context(), []llm.ImagePart{teapot})
	s.Require().NoError(err)

	receipt, err := s.conv.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-photo", "my ssn is 123-45-6789", "", nil, photos...)
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.Equal("my ssn is ***", receipt.ModeratedText)

	assertConsistent := func(c *Conversation, phase string) {
		// Original text + original photo matches Digest.
		origRetry, err := c.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-photo", "my ssn is 123-45-6789", "", nil, Photo{Sent: teapot})
		s.Require().NoError(err, "%s: original text + original photo must match", phase)
		s.True(origRetry.Duplicate)
		s.Equal(receipt.AssistantMessageID, origRetry.AssistantMessageID)

		// Masked text without photos (e.g. dispatch worker / commandsIn) matches ModeratedDigest.
		maskedRetry, err := c.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-photo", "my ssn is ***", "", nil)
		s.Require().NoError(err, "%s: masked text without photos must match", phase)
		s.True(maskedRetry.Duplicate)
		s.Equal(receipt.AssistantMessageID, maskedRetry.AssistantMessageID)

		// Original text with a different photo conflicts.
		_, err = c.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-photo", "my ssn is 123-45-6789", "", nil, Photo{Sent: kettle})
		s.Require().ErrorIs(err, ErrCommandConflict, "%s: different photo must conflict", phase)

		// Masked text with photo conflicts both live and after restart (ModeratedDigest hashes text+action without photos).
		_, err = c.BeginCommandWithTurnCtx(s.T().Context(), Turn{}, "cmd-mask-photo", "my ssn is ***", "", nil, Photo{Sent: teapot})
		s.Require().ErrorIs(err, ErrCommandConflict, "%s: masked text with photo must conflict consistently", phase)
	}

	assertConsistent(s.conv, "live")

	s.conv.Observe(agent.ResponseDelta{Text: "done"})
	s.conv.Observe(agent.Responded{})
	s.drained()
	s.conv.Release()

	restarted := NewForChat(s.chat.Client)
	s.T().Cleanup(restarted.Close)
	reopened, _, _, err := restarted.OpenInApp(s.T().Context(), 0, "customer", "agent", "agent:"+s.channel, "user-1", "", nil, "")
	s.Require().NoError(err)
	reopened.Moderate(true)

	assertConsistent(reopened, "after-restart")
}
