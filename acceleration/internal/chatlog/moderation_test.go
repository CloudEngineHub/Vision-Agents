package chatlog

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type ModerationSuite struct {
	suite.Suite
}

func TestModerationSuite(t *testing.T) {
	suite.Run(t, new(ModerationSuite))
}

func (s *ModerationSuite) newLog(moderation bool) (*Log, *chattest.Server) {
	chat := chattest.NewServer(s.T())
	log, err := New(Options{
		AgentID:    "voice-agent-1",
		Agent:      User{ID: "vision-agent", Name: "Vision Agent"},
		Client:     chat.Client,
		Moderation: moderation,
		Logger:     slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.Require().NoError(log.Start(s.T().Context()))
	return log, chat
}

func (s *ModerationSuite) TestDisabledModerationNeverSendsForceModeration() {
	log, chat := s.newLog(false)
	log.Publish(agent.Heard{Participant: stt.Participant{UserID: "u1", Name: "User"}, Text: "hello", LineID: "line-1"})
	log.Publish(agent.Responded{TurnID: "t1", Text: "hi there"})
	log.Publish(agent.Spoke{TurnID: "t1"})
	log.Close()

	for _, req := range chat.Requests(chat.Key) {
		s.False(req.ForceModeration, "unexpected force_moderation on %s %s", req.Method, req.Path)
	}
}

func (s *ModerationSuite) TestEnabledModerationSendsForceModerationOnSettledUserAndFinishedAgentLinesOnly() {
	log, chat := s.newLog(true)
	// Stream user speech (hearing -> heard) and agent reply (delta -> tick -> responded -> spoke).
	log.Publish(agent.Heard{Participant: stt.Participant{UserID: "u1", Name: "User"}, Text: "settled user speech", LineID: "line-1"})
	log.Publish(agent.ResponseDelta{TurnID: "t1", Text: "partial "})
	s.Require().Eventually(func() bool {
		for _, req := range chat.Requests(chat.Key) {
			if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "partial " {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	log.Publish(agent.ResponseDelta{TurnID: "t1", Text: "finished reply"})
	log.Publish(agent.Responded{TurnID: "t1", Text: "partial finished reply"})
	log.Publish(agent.Spoke{TurnID: "t1"})
	log.Close()

	var sawUserSend, userForce bool
	var sawPartialCreate, partialForce bool
	var sawFinalUpdate, finalForce bool
	for _, req := range chat.Requests(chat.Key) {
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "settled user speech":
			sawUserSend = true
			userForce = req.ForceModeration
		case req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/message") && req.Text == "partial ":
			sawPartialCreate = true
			partialForce = req.ForceModeration
		case req.Method == http.MethodPut && strings.Contains(req.Path, "/messages/") && !strings.HasSuffix(req.Path, "/ephemeral") && req.Text == "partial finished reply":
			sawFinalUpdate = true
			finalForce = req.ForceModeration
		}
	}
	s.True(sawUserSend)
	s.True(userForce, "settled user speech must set force_moderation: true")
	s.True(sawPartialCreate)
	s.False(partialForce, "streaming partial create must not set force_moderation")
	s.True(sawFinalUpdate)
	s.True(finalForce, "finished spoken agent reply must set force_moderation: true")
}

func (s *ModerationSuite) TestBouncedFinishedVoiceReplySettlesPlaceholder() {
	log, chat := s.newLog(true)
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "unsafe voice reply") {
			return "bounce", []string{"toxicity"}
		}
		return "keep", nil
	})

	log.Publish(agent.ResponseDelta{TurnID: "t-bounce", Text: "partial"})
	var msgID string
	s.Require().Eventually(func() bool {
		for _, id := range chat.Visible(log.ChannelID()) {
			if stored := chat.Message(id); stored != nil && stored["text"] == "partial" {
				msgID = id
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	log.Publish(agent.Responded{TurnID: "t-bounce", Text: "unsafe voice reply"})
	log.Publish(agent.Spoke{TurnID: "t-bounce"})
	log.Close()

	stored := chat.Message(msgID)
	s.Require().NotNil(stored)
	s.Equal("", stored["text"])
	custom, _ := stored["custom"].(map[string]any)
	s.Equal(false, custom[generatingField])
	s.Equal(map[string]any{"kind": "moderation"}, custom[conversation.BlockedField])
}

func (s *ModerationSuite) TestBouncedVoicePatchForHeardAndAbandonSettlesPlaceholder() {
	log, chat := s.newLog(true)
	log.timings = true
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && (strings.Contains(text, "unsafe heard") || strings.Contains(text, "unsafe interrupted")) {
			return "bounce", []string{"harassment"}
		}
		return "keep", nil
	})

	// 1. Streamed user speech settled via patchWith is bounced -> settled as blocked, not generating.
	log.Publish(agent.Hearing{Participant: stt.Participant{UserID: "u1", Name: "User"}, Text: "partial speech", LineID: "line-patch"})
	var heardID string
	s.Require().Eventually(func() bool {
		for _, id := range chat.Visible(log.ChannelID()) {
			if stored := chat.Message(id); stored != nil && stored["text"] == "partial speech" {
				heardID = id
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	log.Publish(agent.Heard{Participant: stt.Participant{UserID: "u1", Name: "User"}, Text: "unsafe heard speech", LineID: "line-patch"})

	// 2. Interrupted agent reply patched via abandon -> patchWith is bounced -> settled as blocked and not kept for timings.
	log.Publish(agent.ResponseDelta{TurnID: "t-abandon", Text: "partial reply"})
	var replyID string
	s.Require().Eventually(func() bool {
		for _, id := range chat.Visible(log.ChannelID()) {
			if stored := chat.Message(id); stored != nil && stored["text"] == "partial reply" {
				replyID = id
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	log.Publish(agent.Interrupted{TurnID: "t-abandon"})
	log.Publish(agent.Responded{TurnID: "t-abandon", Text: "unsafe interrupted reply"})
	log.Publish(agent.Turn{TurnID: "t-abandon", SpeechEndToAudioMs: 900, CadenceMs: 300})
	log.Close()

	heardStored := chat.Message(heardID)
	s.Require().NotNil(heardStored)
	s.Equal("", heardStored["text"])
	heardCustom, _ := heardStored["custom"].(map[string]any)
	s.Equal(false, heardCustom[generatingField])
	s.Equal(map[string]any{"kind": "moderation"}, heardCustom[conversation.BlockedField])

	replyStored := chat.Message(replyID)
	s.Require().NotNil(replyStored)
	s.Equal("", replyStored["text"], "blocked abandoned reply must not be annotated with timings or kept text")
	replyCustom, _ := replyStored["custom"].(map[string]any)
	s.Equal(false, replyCustom[generatingField])
	s.Equal(map[string]any{"kind": "moderation"}, replyCustom[conversation.BlockedField])
	s.Nil(replyCustom[conversation.TimingsField], "blocked abandoned reply must not be kept for timings")
}

func (s *ModerationSuite) TestBlockedNonStreamingVoiceSendDoesNotRecordMessageID() {
	chat := chattest.NewServer(s.T())
	chat.SetModeration(func(text string, force bool) (string, []string) {
		if force && strings.Contains(text, "banned utterance") {
			return "bounce", []string{"toxicity"}
		}
		return "keep", nil
	})
	log, err := New(Options{
		AgentID:    "voice-agent-1",
		Agent:      User{ID: "vision-agent", Name: "Vision Agent"},
		Client:     chat.Client,
		Moderation: true,
		Logger:     slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)

	w := newWriter(s.T().Context(), log)
	u := User{ID: "u1", Name: "User"}

	// Non-streaming Heard bounced by SendMessage must not record line-bounced in heardLines.
	w.handle(message{author: u, text: "banned utterance", lineID: "line-bounced", kind: heard, source: SourceSpeech})
	s.NotContains(w.heardLines, "line-bounced", "blocked Heard must not record its message id in heardLines")

	// A subsequent Hearing reads heardLines; because the blocked id was not recorded, listening
	// starts without a messageID, so the follow-up Heard POSTs freshly rather than PUTting a
	// non-existent message (404).
	w.handle(message{author: u, text: "safe follow", lineID: "line-bounced", kind: hearing, source: SourceSpeech})
	s.Require().Contains(w.listening, "line-bounced")
	s.Empty(w.listening["line-bounced"].messageID)
	w.handle(message{author: u, text: "safe follow up", lineID: "line-bounced", kind: heard, source: SourceSpeech})

	s.Require().Len(chat.Visible(log.ChannelID()), 1)
	stored := chat.Message(chat.Visible(log.ChannelID())[0])
	s.Require().NotNil(stored)
	s.Equal("safe follow up", stored["text"])

	for _, req := range chat.Requests(chat.Key) {
		s.False(req.Method == http.MethodPut && strings.Contains(req.Path, "/messages/line-bounced"),
			"subsequent Heard must not PUT a message id that was never stored")
	}

	// Verify rewrite also treats a moderation-blocked UpdateMessagePartial as not stored.
	firstID, _, err := w.send(s.T().Context(), u, "initial ok", false, false, SourceSpeech, identity{id: "line-rewrite"})
	s.Require().NoError(err)
	s.Equal("line-rewrite", firstID)
	// Second send under the same ID hits AlreadyWritten and falls through to rewrite, which is bounced.
	rewrittenID, _, err := w.send(s.T().Context(), u, "banned utterance grown", false, false, SourceSpeech, identity{id: "line-rewrite"})
	s.Require().NoError(err)
	s.Empty(rewrittenID, "blocked rewrite must return empty id")
}
