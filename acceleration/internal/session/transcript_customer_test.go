//go:build integration

package session

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// chatlogTranscripts writes each session's transcript as the router does, into the suite's Chat.
func (s *EpisodeReadingSuite) chatlogTranscripts() {
	s.manager.options.Transcript = func(_ context.Context, spec Spec, stream streamapp.Bound, logger *slog.Logger) (Transcript, error) {
		channelType, channel := spec.ConversationChannel()
		return chatlog.New(chatlog.Options{
			AgentID: spec.AgentID, Channel: channel, ChannelType: channelType, Opened: spec.PersistConversation,
			CustomerID: spec.CustomerID, Team: spec.ChannelTeam, Agent: chatlog.User{ID: spec.UserID, Name: spec.UserName},
			Client: stream.Client, Logger: logger,
		})
	}
}

// sessionSpec is the spec of a session of customer under agentID that a caller of kind started.
func (s *EpisodeReadingSuite) sessionSpec(customer string, kind auth.Kind, agentID string) Spec {
	return Spec{Origin: OriginOf(false, kind),
		CustomerID: customer, ConfigID: s.configID, AgentName: "Athena", AgentID: agentID,
		CallerKind: kind, UserID: "agent-user",
		LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency", Instructions: "be brief",
	}
}

// callAs starts a call of customer under agentID with the episode cards on, and ends it with the test.
func (s *EpisodeReadingSuite) callAs(customer string, kind auth.Kind, agentID, caller string) *Session {
	call := "call-" + uuid.NewString()
	s.chat.PutCall("agent", call, caller)
	spec := s.sessionSpec(customer, kind, agentID)
	spec.EpisodeCards, spec.CallID = true, call
	created, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _, _ = s.manager.Close(created.ID(), OwnerOf(created.Spec())) })
	return created
}

// answered asks the session something and waits for its answer to be stored, if it is.
func (s *EpisodeReadingSuite) answered(created *Session) {
	_, err := created.Ask(s.ctx, "is my invoice reissuable?")
	s.Require().NoError(err)
}

// A thread channel's id is not secret. Another customer of the same Stream app can use it as
// its agent id: that call runs, and nothing is written into the channel.
func (s *EpisodeReadingSuite) TestAnotherCustomersCallUnderAThreadChannelWritesNothingThere() {
	s.chatlogTranscripts()
	thread := s.linkThread()
	s.channel(thread, "slack-author")
	other := "other-" + uuid.NewString()

	created := s.callAs(other, auth.KindServer, thread, "sip-+15550100100")
	s.answered(created)

	s.Nil(created.transcript, "the transcript is not open")
	s.Empty(s.chat.Messages(thread))
	s.Empty(created.transcribedInto, "the call has no channel for an episode card to name")
	s.Never(func() bool { return len(s.callEpisodes(created.ID())) > 0 }, 300*time.Millisecond, 20*time.Millisecond)
	kept, _ := s.chat.Channel("agent:" + thread)
	s.Equal(s.customerID, kept["custom"].(map[string]any)[persistent.CustomerField])
}

func (s *EpisodeReadingSuite) TestAnotherCustomersDeviceCallUnderAThreadChannelWritesNothingThere() {
	s.chatlogTranscripts()
	thread := s.linkThread()
	s.channel(thread, "slack-author")
	other := "other-" + uuid.NewString()

	created := s.callAs(other, auth.KindAuthenticated, thread, "sip-+15550100100")
	s.answered(created)

	s.Nil(created.transcript)
	s.Empty(s.chat.Messages(thread))
	s.Empty(created.transcribedInto)
}

// The customer's own backend keeps writing into its own thread channel and naming it in the card.
func (s *EpisodeReadingSuite) TestTheThreadsCustomerStillWritesItsCallsTranscriptThere() {
	s.chatlogTranscripts()
	thread := s.linkThread()
	s.channel(thread, "slack-author")

	created := s.callAs(s.customerID, auth.KindServer, thread, "sip-+15550100188")
	s.answered(created)

	s.NotNil(created.transcript)
	s.Equal("agent:"+thread, created.transcribedInto)
	s.Require().Eventually(func() bool { return len(s.chat.Messages(thread)) > 0 }, settleFor, 10*time.Millisecond)
	s.Require().Eventually(func() bool { return len(s.callEpisodes(created.ID())) == 1 }, settleFor, 10*time.Millisecond)
}

// Another customer's agent channel that is no thread's is protected the same way: the rule is on
// the channel.
func (s *EpisodeReadingSuite) TestAnotherCustomersCallUnderAnyStampedChannelWritesNothingThere() {
	s.chatlogTranscripts()
	front := "front-desk-" + uuid.NewString()
	s.channel(front, "agent-user")

	created := s.callAs("other-"+uuid.NewString(), auth.KindServer, front, "sip-+15550100100")
	s.answered(created)

	s.Nil(created.transcript)
	s.Empty(s.chat.Messages(front))
}

// A channel that does not exist yet is created for the customer who names it. A channel with
// no customer id, made before channels carried one, is written as before.
func (s *EpisodeReadingSuite) TestACallUnderANewChannelMakesItForItsCustomer() {
	s.chatlogTranscripts()
	fresh := "front-desk-" + uuid.NewString()

	created := s.callAs(s.customerID, auth.KindServer, fresh, "sip-+15550100100")
	s.answered(created)

	s.Require().Eventually(func() bool { return len(s.chat.Messages(fresh)) > 0 }, settleFor, 10*time.Millisecond)
	made, _ := s.chat.Channel("agent:" + fresh)
	s.Equal(s.customerID, made["custom"].(map[string]any)[persistent.CustomerField])
}

func (s *EpisodeReadingSuite) TestACallUnderAnUnstampedChannelIsWritten() {
	s.chatlogTranscripts()
	old := "front-desk-" + uuid.NewString()
	s.channel(old, "agent-user")
	s.chat.ForgetCustom("agent:"+old, persistent.CustomerField)

	created := s.callAs(s.customerID, auth.KindServer, old, "sip-+15550100100")
	s.answered(created)

	s.Require().Eventually(func() bool { return len(s.chat.Messages(old)) > 0 }, settleFor, 10*time.Millisecond)
}

// textThenVoice starts a session in writing under agentID, as customer, and moves it onto its call.
func (s *EpisodeReadingSuite) textThenVoice(customer string, kind auth.Kind, agentID string, persist bool) *Session {
	spec := s.sessionSpec(customer, kind, agentID)
	spec.Text, spec.PersistConversation = true, persist
	created, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _, _ = s.manager.Close(created.ID(), OwnerOf(created.Spec())) })
	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	return created
}

// A text session opens its transcript on moving to a call, through the same check.
func (s *EpisodeReadingSuite) TestAnotherCustomersSessionMovedOntoACallWritesNothingIntoAThreadChannel() {
	s.chatlogTranscripts()
	thread := s.linkThread()
	s.channel(thread, "slack-author")
	other := "other-" + uuid.NewString()

	created := s.textThenVoice(other, auth.KindServer, thread, false)
	s.answered(created)

	s.Never(func() bool { return len(s.chat.Messages(thread)) > 0 }, 300*time.Millisecond, 20*time.Millisecond)
}

func (s *EpisodeReadingSuite) TestTheThreadsCustomersSessionMovedOntoACallStillWritesIntoItsChannel() {
	s.chatlogTranscripts()
	thread := s.linkThread()
	s.channel(thread, "slack-author")

	created := s.textThenVoice(s.customerID, auth.KindServer, thread, false)
	s.answered(created)

	s.Require().Eventually(func() bool { return len(s.chat.Messages(thread)) > 0 }, settleFor, 10*time.Millisecond)
}

// A transcript that fails to open for a reason other than the channel's customer leaves the
// card unchanged. The card names the channel the transcript would have gone into.
func (s *EpisodeReadingSuite) TestACallWhoseTranscriptCannotBeOpenedStillNamesItsChannelInTheCard() {
	s.manager.options.Transcript = func(context.Context, Spec, streamapp.Bound, *slog.Logger) (Transcript, error) {
		return failingTranscript{}, nil
	}
	thread := s.linkThread()
	s.channel(thread, "slack-author")

	created := s.callAs(s.customerID, auth.KindServer, thread, "sip-+15550100188")

	s.Equal("agent:"+thread, created.transcribedInto)
	s.Require().Eventually(func() bool { return s.callEpisodes(created.ID())[created.ID()] == "agent:"+thread }, settleFor, 10*time.Millisecond)
}

// failingTranscript is a transcript that cannot start for a reason of its own.
type failingTranscript struct{ Transcript }

func (failingTranscript) Start(context.Context) error { return errors.New("stream is down") }
func (failingTranscript) Close()                      {}
