package conversation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SourceSuite covers how the router marks the messages it writes into an agent channel, and
// how it reads the mark back from messages stored before and after the mark got its own name.
type SourceSuite struct {
	suite.Suite
}

func TestSourceSuite(t *testing.T) {
	suite.Run(t, new(SourceSuite))
}

// sourcedAs checks that custom carries source under both field names, the new one and the old one.
func (s *SourceSuite) sourcedAs(source string, custom map[string]any) {
	s.Equal(source, custom[SourceField])
	s.Equal(source, custom[LegacySourceField], "clients that read only the old name must still see it")
}

// wire is a stored message with custom, as Chat returns it.
func (s *SourceSuite) wire(author string, custom map[string]any) getstream.MessageResponse {
	raw, err := json.Marshal(map[string]any{
		"id": "message-1", "text": "Hello", "created_at": time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixNano(),
		"user": map[string]any{"id": author}, "custom": custom,
	})
	s.Require().NoError(err)
	var wire getstream.MessageResponse
	s.Require().NoError(json.Unmarshal(raw, &wire))
	return wire
}

func (s *SourceSuite) TestTheMarkIsReadUnderItsOwnName() {
	source, sourced := SourceOf(map[string]any{SourceField: "agent"})

	s.True(sourced)
	s.Equal("agent", source)
}

func (s *SourceSuite) TestAMessageStoredBeforeTheMarkHadItsOwnNameIsReadUnderTheOldOne() {
	source, sourced := SourceOf(map[string]any{LegacySourceField: "speech"})

	s.True(sourced)
	s.Equal("speech", source)
}

func (s *SourceSuite) TestTheOwnNameWinsOverTheOldOne() {
	source, sourced := SourceOf(map[string]any{SourceField: SourceAgent, LegacySourceField: SourceSpeech})

	s.True(sourced)
	s.Equal(SourceAgent, source)
}

// An older router, and the Python agent, write only the old name. Each value they write there
// marks the message as the router's.
func (s *SourceSuite) TestEachValueTheRouterWritesUnderTheOldNameIsTheRouters() {
	for _, written := range []string{"agent", "speech", "call", "slack", "imessage", "sms", "whatsapp", "chat"} {
		s.Run(written, func() {
			source, sourced := SourceOf(map[string]any{LegacySourceField: written})

			s.True(sourced)
			s.Equal(written, source)
		})
	}
}

func (s *SourceSuite) TestACustomersOwnSourceUnderTheOldNameIsNotTheRouters() {
	_, sourced := SourceOf(map[string]any{LegacySourceField: chattest.CustomersSource})

	s.False(sourced)
}

func (s *SourceSuite) TestAnEmptyOldNameIsNotTheRouters() {
	_, sourced := SourceOf(map[string]any{LegacySourceField: ""})

	s.False(sourced)
}

func (s *SourceSuite) TestTheOwnNameIsTheRoutersWhateverItsValue() {
	source, sourced := SourceOf(map[string]any{SourceField: chattest.CustomersSource})

	s.True(sourced)
	s.Equal(chattest.CustomersSource, source)
}

// A null or empty mark is still the router's: the router skips any message that has the key, so a
// message it skipped must not read back as a person's turn.
func (s *SourceSuite) TestAnEmptyOrNullMarkIsStillTheRouters() {
	for name, mark := range map[string]any{"null": nil, "empty": ""} {
		s.Run(name, func() {
			source, sourced := SourceOf(map[string]any{SourceField: mark})

			s.True(sourced)
			s.Equal(mark, source)
		})
	}
}

func (s *SourceSuite) TestAMessageWithNeitherNameIsNotTheRouters() {
	_, sourced := SourceOf(map[string]any{"generating": false})

	s.False(sourced)
}

func (s *SourceSuite) TestAReplyIsWrittenUnderBothNames() {
	db, client := newChat(s.T())
	service := NewForChat(client)
	defer service.Close()
	c, _, _, err := service.Open(context.Background(), "customer", "support-agent", "")
	s.Require().NoError(err)
	s.Require().NoError(c.Begin("question"))

	c.Observe(agent.ResponseDelta{Text: "The answer."})
	s.Eventually(func() bool { db.mu.Lock(); defer db.mu.Unlock(); return len(db.patches) > 0 }, 3*time.Second, 20*time.Millisecond)
	c.Observe(agent.Responded{})
	saved(s.T(), c)

	db.mu.Lock()
	defer db.mu.Unlock()
	s.Require().Len(db.messages, 2, "the question and the reply")
	for _, stored := range db.messages {
		s.sourcedAs("agent", stored["custom"].(map[string]any))
	}
	for _, shown := range db.patches {
		s.sourcedAs("agent", shown)
	}
}

func (s *SourceSuite) TestASpokenReplyMarkedUnderItsOwnNameIsRestored() {
	message, ok := messageFromVoice(s.wire("media-agent", map[string]any{SourceField: "agent", "generating": false}), "media-agent")

	s.Require().True(ok)
	s.Equal("assistant", message.Role)
}

func (s *SourceSuite) TestAThreadMessageMarkedUnderItsOwnNameIsNotAPersons() {
	_, ok := messageFromThread(s.wire("support-agent", map[string]any{SourceField: "agent"}), true)

	s.False(ok)
}

func (s *SourceSuite) TestAThreadMessageStoredBeforeTheMarkHadItsOwnNameIsNotAPersons() {
	_, ok := messageFromThread(s.wire("support-agent", map[string]any{LegacySourceField: "agent"}), true)

	s.False(ok)
}

func (s *SourceSuite) TestACopyOfAMessageStoredBeforeTheMarkHadItsOwnNameIsSentAgainUnderBothNames() {
	held := store.AgentBranchMessage{OriginalMessageID: "reply-1", AuthorID: "support-agent",
		Message: map[string]any{"text": "Rain.", "custom": map[string]any{LegacySourceField: "agent"}}}

	resent := resentMessage(held, map[string]string{"reply-1": "copy-1"})

	s.sourcedAs("agent", resent.Custom)
}

func (s *SourceSuite) TestACopyOfASpokenLineStoredBeforeTheMarkHadItsOwnNameKeepsItsValue() {
	held := store.AgentBranchMessage{OriginalMessageID: "line-1", AuthorID: "alice",
		Message: map[string]any{"text": "Is it raining?", "custom": map[string]any{LegacySourceField: SourceSpeech}}}

	resent := resentMessage(held, map[string]string{"line-1": "copy-1"})

	s.sourcedAs(SourceSpeech, resent.Custom)
}

func (s *SourceSuite) TestACopyOfAPersonsMessageGetsNoMark() {
	held := store.AgentBranchMessage{OriginalMessageID: "question-1", AuthorID: "alice",
		Message: map[string]any{"text": "Is it raining?", "custom": map[string]any{}}}

	resent := resentMessage(held, map[string]string{"question-1": "copy-1"})

	s.NotContains(resent.Custom, SourceField)
	s.NotContains(resent.Custom, LegacySourceField)
}

func (s *SourceSuite) TestACopyOfAPersonsMessageWithTheirOwnSourceGetsNoMark() {
	held := store.AgentBranchMessage{OriginalMessageID: "question-1", AuthorID: "alice",
		Message: map[string]any{"text": "Is it raining?", "custom": map[string]any{LegacySourceField: chattest.CustomersSource}}}

	resent := resentMessage(held, map[string]string{"question-1": "copy-1"})

	s.NotContains(resent.Custom, SourceField)
	s.Equal(chattest.CustomersSource, resent.Custom[LegacySourceField], "the person's own field is kept as they wrote it")
}

func (s *SourceSuite) TestAThreadMessageWithAPersonsOwnSourceIsTheirs() {
	message, ok := messageFromThread(s.wire("alice", map[string]any{LegacySourceField: chattest.CustomersSource}), true)

	s.Require().True(ok)
	s.Equal("user", message.Role)
}
