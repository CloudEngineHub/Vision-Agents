package session

import (
	"net/http"
	"strings"
	"time"

	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func (s *SessionSuite) TestFromConfigCopiesModerationFlag() {
	s.False(FromConfig(store.AgentConfig{}).Moderation)
	s.True(FromConfig(store.AgentConfig{Moderation: true}).Moderation)
}

func (s *SessionSuite) TestRespondCommandWithModerationEnabledSkipsLLMWhenUserMessageIsBounced() {
	chat := chattest.NewServer(s.T())
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "blocked input") {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          true,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	events, unsubscribe := created.Watch()
	defer unsubscribe()

	receipt, responseID, err := created.RespondCommand(s.ctx, "cmd-mod-blocked", "this is blocked input", "", nil, options.LLM{})
	s.Require().NoError(err)
	s.True(receipt.Blocked)
	s.Empty(receipt.AssistantMessageID)
	s.Empty(responseID)

	// Confirm the LLM was never invoked.
	select {
	case asked := <-s.gated.entered:
		s.Fail("LLM must not be called for a moderation-blocked user message", "asked: %q", asked)
	case <-time.After(150 * time.Millisecond):
	}

	// Confirm moderation_blocked event was published.
	var sawBlocked bool
	deadline := time.After(time.Second)
	for !sawBlocked {
		select {
		case evt := <-events:
			if mb, ok := evt.(persistent.ModerationBlocked); ok {
				s.Equal("user", mb.Role)
				s.Equal("cmd-mod-blocked", mb.MessageID)
				s.Equal("bounce", mb.Action)
				s.Equal([]string{"harassment"}, mb.Labels)
				sawBlocked = true
			}
		case <-deadline:
			s.Fail("expected persistent.ModerationBlocked event")
			return
		}
	}
}

func (s *SessionSuite) TestRespondCommandWithModerationDisabledNeverSendsForceModeration() {
	chat := chattest.NewServer(s.T())
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          false,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	s.gated.answers(1)
	receipt, _, err := created.RespondCommand(s.ctx, "cmd-mod-off", "hello agent", "", nil, options.LLM{})
	s.Require().NoError(err)
	s.False(receipt.Blocked)
	s.NotEmpty(receipt.AssistantMessageID)

	// Wait for the assistant reply to be persisted via UpdateMessagePartial.
	s.Require().Eventually(func() bool {
		stored := chat.Message(receipt.AssistantMessageID)
		return stored != nil && stored["text"] == "Answer to hello agent"
	}, 5*time.Second, 10*time.Millisecond)

	for _, req := range chat.Requests(chat.Key) {
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			s.False(req.ForceModeration, "force_moderation must not be sent when moderation is false (%s %s)", req.Method, req.Path)
		}
	}
}

func (s *SessionSuite) TestRespondUnkeyedReturnsErrModerationBlockedWhenBounced() {
	chat := chattest.NewServer(s.T())
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "blocked unkeyed") {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          true,
		LLMTarget:           "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	responseID, err := created.Respond(s.ctx, "blocked unkeyed message", nil, options.LLM{})
	s.Empty(responseID)
	s.ErrorIs(err, ErrModerationBlocked)
}

func (s *SessionSuite) TestAwaitCommandDoesNotTrackBlockedCommand() {
	chat := chattest.NewServer(s.T())
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "blocked dispatch") {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          true,
		DispatchText:        true,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	receipt, err := created.AwaitCommand(s.ctx, "cmd-dispatch-blocked", "blocked dispatch text", "")
	s.Require().NoError(err)
	s.True(receipt.Blocked)
	s.NotContains(created.awaiting, "cmd-dispatch-blocked", "blocked command must not be added to awaiting")
}

func (s *SessionSuite) TestMaskedUserTextIsPassedToLLM() {
	chat := chattest.NewServer(s.T())
	chat.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "secret-token") {
			return "mask", strings.ReplaceAll(text, "secret-token", "[REDACTED]"), []string{"pii"}
		}
		return "", "", nil
	})
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          true,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	s.gated.answers(1)
	receipt, _, err := created.RespondCommand(s.ctx, "cmd-mask-llm", "please check secret-token", "", nil, options.LLM{})
	s.Require().NoError(err)
	s.False(receipt.Blocked)

	select {
	case asked := <-s.gated.entered:
		s.Equal("please check [REDACTED]", asked, "LLM must receive Stream Chat's masked text")
	case <-time.After(5 * time.Second):
		s.FailNow("LLM was not called")
	}
}

func (s *SessionSuite) TestAwaitCommandMaskedTextAcceptedByDispatchWorkerRespondCommand() {
	chat := chattest.NewServer(s.T())
	chat.SetModerationMask(func(text string, force bool) (string, string, []string) {
		if force && strings.Contains(text, "123-45-6789") {
			return "mask", strings.ReplaceAll(text, "123-45-6789", "***"), []string{"pii"}
		}
		return "", "", nil
	})
	service := persistent.NewForChat(chat.Client)
	s.T().Cleanup(service.Close)
	s.conversations = service
	s.gated = newGatedLLM()
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{
		Origin:              OriginBackend,
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		Moderation:          true,
		DispatchText:        true,
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	accepted, err := created.AwaitCommand(s.ctx, "cmd-dispatch-mask", "my ssn is 123-45-6789", "")
	s.Require().NoError(err)
	s.False(accepted.Blocked)
	s.Equal("my ssn is ***", accepted.ModeratedText)

	// Dispatch worker echoes the masked text handed to it with the same request_id.
	s.gated.answers(1)
	receipt, _, err := created.RespondCommand(s.ctx, "cmd-dispatch-mask", accepted.ModeratedText, "", nil, options.LLM{})
	s.Require().NoError(err, "RespondCommand with masked text must not fail with ErrCommandConflict")
	s.True(receipt.Duplicate)
	s.Equal(accepted.AssistantMessageID, receipt.AssistantMessageID)

	select {
	case asked := <-s.gated.entered:
		s.Equal("my ssn is ***", asked)
	case <-time.After(5 * time.Second):
		s.FailNow("LLM was not called")
	}
}
