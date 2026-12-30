package store

import (
	"errors"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelThreadValidate(t *testing.T) {
	valid := func() ChannelThread {
		return ChannelThread{ChannelID: "thread-one", CustomerID: "acme-app", ConnectorID: "acme", ThreadKey: "C0000CHAN:1", ConnectionID: "connection-one"}
	}
	thread := valid()
	require.NoError(t, thread.Validate())

	for field, broken := range map[string]func(*ChannelThread){
		"channel_id":    func(th *ChannelThread) { th.ChannelID = "" },
		"customer_id":   func(th *ChannelThread) { th.CustomerID = "" },
		"connector_id":  func(th *ChannelThread) { th.ConnectorID = "" },
		"thread_key":    func(th *ChannelThread) { th.ThreadKey = "" },
		"connection_id": func(th *ChannelThread) { th.ConnectionID = "" },
	} {
		th := valid()
		broken(&th)
		var invalid *ValidationError
		require.True(t, errors.As(th.Validate(), &invalid), field)
		require.Equal(t, field, invalid.Field)
	}
}

func TestAnAuthorIsTheSameUserOnEveryMessage(t *testing.T) {
	require.Equal(t, ChannelAuthorUserID("acme", "slack_bot", "T0000TEAM", "U0000ALICE"), ChannelAuthorUserID("acme", "slack_bot", "T0000TEAM", "U0000ALICE"))
}

// One Slack workspace can install two customers' apps; its person is a user of each, never
// one user both customers write as.
func TestTheSamePersonForAnotherCustomerIsAnotherUser(t *testing.T) {
	require.NotEqual(t, ChannelAuthorUserID("acme", "slack_bot", "T0000TEAM", "U0000ALICE"), ChannelAuthorUserID("globex", "slack_bot", "T0000TEAM", "U0000ALICE"))
}

func TestPartsThatJoinAlikeAreStillTwoUsers(t *testing.T) {
	require.NotEqual(t, ChannelAuthorUserID("acme", "slack_bot", "T0", "0U"), ChannelAuthorUserID("acme", "slack_bot", "T00", "U"))
}

// A phone number's "+" or any provider's id stays out of the user id.
func TestAnAuthorUserIDKeepsToLettersDigitsUnderscoreAndHyphen(t *testing.T) {
	require.Regexp(t, regexp.MustCompile(`^[A-Za-z0-9_-]+$`), ChannelAuthorUserID("acme", "linq", "+12025550100", "+12025550199"))
}
