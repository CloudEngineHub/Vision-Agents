package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
)

// MessageSourceSuite reads the router's mark on a message.new as Stream delivers it, with the
// message's custom fields at the top level: a message that has the mark, or the old name of it
// with a value the router writes, is the router's own, and any other is somebody writing to
// the agent.
type MessageSourceSuite struct {
	suite.Suite
}

func TestMessageSourceSuite(t *testing.T) {
	suite.Run(t, new(MessageSourceSuite))
}

// sent is a message.new with text in an agent channel, its custom fields given as raw JSON
// members of the message.
func (s *MessageSourceSuite) sent(custom string) messageEvent {
	var event messageEvent
	s.Require().NoError(json.Unmarshal([]byte(fmt.Sprintf(
		`{"channel_type":"agent","channel_id":"chat-1","message":{"id":"m","text":"Where is my order?","user":{"id":"sam"}%s}}`,
		custom)), &event))
	return event
}

func (s *MessageSourceSuite) TestAMessageWithNoCustomFieldsIsAddressed() {
	s.True(addressed(s.sent("")))
}

func (s *MessageSourceSuite) TestAMessageWithTheCustomersOwnSourceIsAddressed() {
	s.True(addressed(s.sent(fmt.Sprintf(`,"source":%q`, chattest.CustomersSource))))
}

func (s *MessageSourceSuite) TestAMessageWithTheCustomersOwnSourceOfAnotherTypeIsAddressed() {
	s.True(addressed(s.sent(`,"source":{"kind":"agent"}`)))
}

func (s *MessageSourceSuite) TestAReplyAnOlderRouterWroteUnderTheOldNameIsNotAddressed() {
	s.False(addressed(s.sent(`,"source":"agent","generating":false`)))
}

func (s *MessageSourceSuite) TestACardAnOlderRouterWroteUnderTheOldNameIsNotAddressed() {
	s.False(addressed(s.sent(`,"source":"slack"`)))
}

// The cost of reading the old name while older routers write it: a customer's own value that
// the router writes too is taken as the router's.
func (s *MessageSourceSuite) TestAMessageWithTheCustomersOwnSourceOfAgentIsNotAddressed() {
	s.False(addressed(s.sent(`,"source":"agent"`)))
}

func (s *MessageSourceSuite) TestTheMarkWinsOverTheCustomersOwnSource() {
	s.False(addressed(s.sent(fmt.Sprintf(`,"stream_agents_source":"agent","source":%q`, chattest.CustomersSource))))
}

func (s *MessageSourceSuite) TestAMessageTheRouterWroteIsNotAddressed() {
	s.False(addressed(s.sent(`,"stream_agents_source":"agent","source":"agent"`)))
}

func (s *MessageSourceSuite) TestAMessageWithOnlyTheRoutersMarkIsNotAddressed() {
	s.False(addressed(s.sent(`,"stream_agents_source":"speech"`)))
}

func (s *MessageSourceSuite) TestAnEmptyMarkIsStillTheRouters() {
	s.False(addressed(s.sent(`,"stream_agents_source":""`)))
}

func (s *MessageSourceSuite) TestANullMarkIsStillTheRouters() {
	s.False(addressed(s.sent(`,"stream_agents_source":null`)))
}

func (s *MessageSourceSuite) TestAMarkOfAnotherTypeIsStillTheRouters() {
	s.False(addressed(s.sent(`,"stream_agents_source":{"kind":"agent"}`)))
}
