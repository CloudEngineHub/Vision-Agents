//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ExpiredConversationSuite proves how resume, fork, and call transcripts behave once Stream Chat
// retention deletes a session's agent channel while the router's Postgres rows still exist.
type ExpiredConversationSuite struct {
	RouterSuite
}

func TestExpiredConversationSuite(t *testing.T) {
	runSuite(t, new(ExpiredConversationSuite))
}

func (s *ExpiredConversationSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ExpiredConversationSuite) recitingSession() (Session, string) {
	agent := store.AgentConfig{
		CustomerID: s.customerID(), Name: "expired-conv-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "recites/recites-model"},
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &agent))
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &agent.ID})
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	respondIn(&s.RouterSuite, s.serverClient, opened.Id, "Remember secret code 4242.")
	s.await(watching, "responded")
	s.Require().NoError(s.manager.FlushRecords(context.Background()))
	leaf, err := s.store.Responses.ActiveLeaf(context.Background(), s.customerID(), opened.Id)
	s.Require().NoError(err)
	s.Require().NotEmpty(leaf)
	return opened, leaf
}

func (s *ExpiredConversationSuite) assertExpired(status int, body []byte) {
	s.Require().Equal(http.StatusGone, status, string(body))
	var parsed ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &parsed))
	s.Equal(errcode.ConversationExpired, parsed.Error.Code)
	s.Equal(ErrorTypeGone, parsed.Error.Type)
}

func (s *ExpiredConversationSuite) TestResumingAnExpiredSessionReturnsConversationExpired() {
	for path, end := range s.ends() {
		s.Run(path, func() {
			opened, _ := s.recitingSession()
			s.Require().NotNil(opened.ConversationId)
			end(opened.Id)

			s.chat.DeleteChannel(*opened.ConversationId)

			status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})
			s.assertExpired(status, body)

			status, body = s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses",
				CreateResponseRequest{RequestId: pointerTo(s.utils.uuid()), Text: "Still there?"})
			s.assertExpired(status, body)
		})
	}
}

func (s *ExpiredConversationSuite) TestForkingAnExpiredSessionReturnsConversationExpiredWithoutResurrectingHistory() {
	for path, end := range s.ends() {
		s.Run(path, func() {
			opened, leaf := s.recitingSession()
			s.Require().NotNil(opened.ConversationId)
			end(opened.Id)

			s.chat.DeleteChannel(*opened.ConversationId)

			// Whole fork must fail with 410 conversation_expired rather than 404 or opening a new channel.
			status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{})
			s.assertExpired(status, body)

			// Fork at a recorded response_id must also fail with 410 rather than resurrecting turns from agent_responses.
			status, body = s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{
				ResponseId: &leaf,
			})
			s.assertExpired(status, body)
		})
	}
}

func (s *ExpiredConversationSuite) TestCallTranscriptReturnsEmptyAfterChannelDeletionAndNotFoundAfterCallDeletion() {
	now := time.Now().UTC().Truncate(time.Second)
	agentID := "agent-" + s.utils.uuid()
	callID := "call-" + s.utils.uuid()
	call := store.Call{
		ID: callID, CallID: callID, CustomerID: s.customerID(), AgentID: agentID,
		CallType: "agent", StartedAt: now.Add(-2 * time.Minute),
		EndedAt: pointerTo(now),
	}
	s.Require().NoError(s.store.Calls.Start(context.Background(), &call))

	// Populate the call's Stream Chat transcript channel.
	_, err := s.chat.Client.Chat().GetOrCreateChannel(context.Background(), chatlog.ChannelType, callID, &getstream.GetOrCreateChannelRequest{
		Data: &getstream.ChannelInput{
			CreatedByID: &agentID,
			Custom:      map[string]any{conversation.CustomerField: s.customerID()},
		},
	})
	s.Require().NoError(err)
	s.chat.At(now.Add(-time.Minute))
	line := "spoken on the call"
	_, err = s.chat.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, callID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{
			Text: &line, UserID: &agentID,
			Custom: map[string]any{conversation.SourceField: chatlog.SourceAgent, "generating": false},
		},
	})
	s.Require().NoError(err)

	var read []TranscriptMessage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/calls/"+callID+"/transcript", nil, &read))
	s.Require().Len(read, 1)
	s.Equal(line, read[0].Text)

	// After Chat retention deletes the channel, transcript returns 200 with an empty list.
	s.chat.DeleteChannel(chatlog.ChannelType + ":" + callID)
	read = nil
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/calls/"+callID+"/transcript", nil, &read))
	s.Empty(read)

	// Once the call row itself is pruned from Postgres, the endpoint returns 404 not_found.
	_, err = s.store.ShardDB().NewDelete().Table("calls").Where("id = ?", callID).Exec(context.Background())
	s.Require().NoError(err)
	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/calls/"+callID+"/transcript", nil)
	s.Require().Equal(http.StatusNotFound, status, string(body))
}
