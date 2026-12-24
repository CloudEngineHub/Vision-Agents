package conversation

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// ChannelStampSuite covers when a channel's customer stamp makes it another customer's.
type ChannelStampSuite struct {
	suite.Suite
}

func TestChannelStampSuite(t *testing.T) {
	suite.Run(t, new(ChannelStampSuite))
}

func (s *ChannelStampSuite) TestAChannelStampedForAnotherCustomerIsAnothers() {
	s.True(StampedForAnother(map[string]any{CustomerField: "customer-2"}, "customer-1"))
}

func (s *ChannelStampSuite) TestAChannelStampedForTheCustomerIsNotAnothers() {
	s.False(StampedForAnother(map[string]any{CustomerField: "customer-1"}, "customer-1"))
}

func (s *ChannelStampSuite) TestAChannelWithNoStampIsNobodys() {
	s.False(StampedForAnother(nil, "customer-1"))
	s.False(StampedForAnother(map[string]any{"other": "customer-2"}, "customer-1"))
}

func (s *ChannelStampSuite) TestACallerWithNoCustomerIsRefusedAChannelThatIsStamped() {
	s.True(StampedForAnother(map[string]any{CustomerField: "customer-2"}, ""))
	s.False(StampedForAnother(map[string]any{}, ""))
}

func (s *ChannelStampSuite) TestAStampThatIsNotTheCustomersTextIsAnothers() {
	s.True(StampedForAnother(map[string]any{CustomerField: 7.0}, "customer-1"))
	s.True(StampedForAnother(map[string]any{CustomerField: ""}, "customer-1"))
}
