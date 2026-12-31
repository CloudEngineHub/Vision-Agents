package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent/streamedge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// frontDesk is the agent whose channel the transcript tests open.
const frontDesk = "front-desk"

// TranscriptForSuite covers the transcript a session is written into in the app it is pinned to.
type TranscriptForSuite struct {
	suite.Suite
}

func TestTranscriptForSuite(t *testing.T) {
	suite.Run(t, new(TranscriptForSuite))
}

func (s *TranscriptForSuite) TestAVoiceTranscriptsChannelIsMadeInTheSessionsChannelTeam() {
	chat := chattest.NewServer(s.T())
	spec := session.Spec{Origin: session.OriginBackend, AgentID: frontDesk, UserID: "agent", CustomerID: "customer-1", ChannelTeam: "red"}

	transcript, err := transcriptFor(false)(context.Background(), spec, streamapp.Bound{Client: chat.Client}, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	s.Require().NoError(transcript.Start(context.Background()))
	transcript.Close()

	created, ok := chat.Channel(frontDesk)
	s.Require().True(ok)
	s.Equal("red", created["team"])
}

// startVoiceTranscript starts customer-1's voice transcript on an agent channel that is saved for
// stampedFor, in a Chat of its own, and returns what Start answers.
func (s *TranscriptForSuite) startVoiceTranscript(stampedFor string) error {
	chat := chattest.NewServer(s.T())
	creator := "agent"
	_, err := chat.Client.Chat().GetOrCreateChannel(context.Background(), "agent", frontDesk, &getstream.GetOrCreateChannelRequest{
		Data: &getstream.ChannelInput{CreatedByID: &creator, Custom: map[string]any{conversation.CustomerField: stampedFor}},
	})
	s.Require().NoError(err)
	spec := session.Spec{Origin: session.OriginBackend, AgentID: frontDesk, UserID: "agent", CustomerID: "customer-1"}

	transcript, err := transcriptFor(false)(context.Background(), spec, streamapp.Bound{Client: chat.Client}, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	defer transcript.Close()

	return transcript.Start(context.Background())
}

// A voice session of one customer that names an agent channel of another customer in the same
// Stream app writes into none of it.
func (s *TranscriptForSuite) TestAVoiceTranscriptIsNotOpenedOnAnotherCustomersChannel() {
	s.ErrorIs(s.startVoiceTranscript("customer-2"), conversation.ErrChannelOfAnother)
}

// A voice session writes into an agent channel its own customer's earlier session stamped.
func (s *TranscriptForSuite) TestAVoiceTranscriptIsWrittenIntoItsOwnCustomersChannel() {
	s.Require().NoError(s.startVoiceTranscript("customer-1"))
}

// EdgeForSuite covers the call edge a voice session joins with.
type EdgeForSuite struct {
	suite.Suite
}

func TestEdgeForSuite(t *testing.T) {
	suite.Run(t, new(EdgeForSuite))
}

// edge is the edge edgeFor joins a call with under phoneSettings.
func (s *EdgeForSuite) edge(phoneSettings config.Phone) *streamedge.Edge {
	return s.edgeWith(phoneSettings, session.Spec{})
}

// edgeOf is the edge edgeFor joins a call with for an agent with spec's settings.
func (s *EdgeForSuite) edgeOf(spec session.Spec) *streamedge.Edge {
	return s.edgeWith(config.Phone{EchoMaxDelay: time.Second}, spec)
}

func (s *EdgeForSuite) edgeWith(phoneSettings config.Phone, spec session.Spec) *streamedge.Edge {
	factory, err := edgeFor(streamapp.NewClients(nil, streamapp.ClientsOptions{}), phoneSettings, "")
	s.Require().NoError(err)
	spec.Origin, spec.CallID, spec.UserID = session.OriginBackend, "call-1", "agent"
	bound := streamapp.Bound{Identity: streamapp.Identity{APIKey: "key", Secret: streamapp.NewSecret("secret")}}
	joined, err := factory(context.Background(), spec, bound, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	edge, ok := joined.(*streamedge.Edge)
	s.Require().True(ok)
	return edge
}

func (s *EdgeForSuite) TestWithEchoCancellationOnAPhoneCallersAudioIsCleanedAndNobodyElses() {
	edge := s.edge(config.Phone{EchoCancellation: true, EchoMaxDelay: time.Second})

	s.True(edge.EchoCancelled("sip-+15550100"))
	s.True(edge.EchoCancelled("sip-"), "a caller with no number is still on a phone")
	s.False(edge.EchoCancelled("alice"))
	s.False(edge.EchoCancelled("agent-sip-"))
}

func (s *EdgeForSuite) TestAnAgentWithTheKeypadOnHearsKeysAndOneWithItOffDoesNot() {
	on := session.Spec{Calls: store.AgentCalls{Keypad: &store.KeypadSettings{Enabled: true}}}
	s.True(s.edgeOf(on).HearsKeys())
	s.False(s.edgeOf(session.Spec{}).HearsKeys())
}

func (s *EdgeForSuite) TestWithEchoCancellationOffNobodysAudioIsCleaned() {
	edge := s.edge(config.Phone{EchoMaxDelay: time.Second})

	s.False(edge.EchoCancelled("sip-+15550100"))
}

// AEC3 takes every delay in echodelay's bounds (echocancel's
// TestEveryLongestDelayInItsBoundsMakesACanceller), so a delay out of them is what a start
// refuses.
func (s *EdgeForSuite) TestAnEchoDelayOutOfItsBoundsIsRefusedAtStart() {
	_, err := edgeFor(streamapp.NewClients(nil, streamapp.ClientsOptions{}),
		config.Phone{EchoCancellation: true, EchoMaxDelay: 5 * time.Second}, "")

	s.Error(err)
}

func (s *EdgeForSuite) TestAnUnknownTransportIsRefusedAtStart() {
	_, err := edgeFor(streamapp.NewClients(nil, streamapp.ClientsOptions{}),
		config.Phone{EchoMaxDelay: time.Second}, "carrier-pigeon")

	s.Require().Error(err)
	s.ErrorContains(err, "carrier-pigeon")
}

func (s *EdgeForSuite) TestEdgeForAcceptsConfiguredTransport() {
	factory, err := edgeFor(streamapp.NewClients(nil, streamapp.ClientsOptions{}),
		config.Phone{EchoMaxDelay: time.Second}, "auto")
	s.Require().NoError(err)
	spec := session.Spec{Origin: session.OriginBackend, CallID: "call-1", UserID: "agent"}
	bound := streamapp.Bound{Identity: streamapp.Identity{APIKey: "key", Secret: streamapp.NewSecret("secret")}}
	joined, err := factory(context.Background(), spec, bound, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	s.NotNil(joined)
}
