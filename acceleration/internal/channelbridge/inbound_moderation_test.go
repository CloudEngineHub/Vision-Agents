//go:build integration

package channelbridge

import (
	"net/http"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func (s *InboundSuite) TestModerationEnabledSendsForceModerationAndSkipsAgentWhenBounced() {
	s.config.Moderation = true
	s.Require().NoError(s.store.AgentConfigs.Update(s.ctx, &s.config))

	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "blocked inbound") {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})

	thread := s.thread("fake_line")
	s.queue(thread, "m-mod-1", "blocked inbound message", nil)
	handed := s.handedTo(nil)

	s.Require().Eventually(func() bool {
		return s.row(thread, "m-mod-1").State == store.ChannelInboundDone
	}, 5*time.Second, 10*time.Millisecond)
	s.Empty(handed, "bounced inbound message must not be handed to the agent")

	var sawForced bool
	for _, req := range s.chat.Requests(s.chat.Key) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/"+thread.ChannelID+"/message") {
			s.True(req.ForceModeration, "inbound SendMessage must set force_moderation: true when config.Moderation is true")
			sawForced = true
		}
	}
	s.True(sawForced)
	s.Contains(s.logs.String(), `msg="an inbound message Stream Chat bounced is not handed to the agent" connector=fake_line app_id=`+
		s.customer+" channel="+thread.ChannelID)
}

func (s *InboundSuite) TestModerationDisabledDoesNotSendForceModerationOnInboundMessage() {
	s.config.Moderation = false
	s.Require().NoError(s.store.AgentConfigs.Update(s.ctx, &s.config))

	thread := s.thread("fake_line")
	s.queue(thread, "m-mod-off", "ordinary inbound message", nil)
	handed := s.handedTo(nil)

	msg := s.handed(handed)
	s.Equal("ordinary inbound message", msg.Text)
	s.Require().Eventually(func() bool {
		return s.row(thread, "m-mod-off").State == store.ChannelInboundDone
	}, 5*time.Second, 10*time.Millisecond)

	for _, req := range s.chat.Requests(s.chat.Key) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/"+thread.ChannelID+"/message") {
			s.False(req.ForceModeration, "inbound SendMessage must not set force_moderation when config.Moderation is false")
		}
	}
}

func (s *InboundSuite) TestModerationAlreadyWrittenRemovedMessageIsStillTreatedAsBounced() {
	s.config.Moderation = true
	s.Require().NoError(s.store.AgentConfigs.Update(s.ctx, &s.config))

	s.chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "removed inbound") {
			return "remove", []string{"hate_speech"}
		}
		return "keep", nil
	})

	thread := s.thread("fake_line")
	// Pre-write the inbound message under its deterministic ID with action: "remove" (simulating a
	// previous worker attempt that landed in Stream Chat before crashing prior to committing the row).
	msgID := inboundMessageID(thread.ChannelID, "m-mod-retry")
	text := "removed inbound message"
	_, err := s.chat.Client.Chat().SendMessage(s.ctx, chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{
			ID:     &msgID,
			Text:   &text,
			UserID: getstream.PtrTo("user-1"),
			Custom: map[string]any{BridgedField: true},
		},
		ForceModeration: new(true),
	})
	s.Require().NoError(err)

	s.queue(thread, "m-mod-retry", text, nil)
	handed := s.handedTo(nil)

	s.Require().Eventually(func() bool {
		return s.row(thread, "m-mod-retry").State == store.ChannelInboundDone
	}, 5*time.Second, 10*time.Millisecond)
	s.Empty(handed, "AlreadyWritten retry of a removed message must still be treated as bounced")
}
