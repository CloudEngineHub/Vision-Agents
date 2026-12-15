//go:build integration

package api

import (
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// botPostToolName is the post tool's name in the slack_bot manifest.
const botPostToolName = "post_message_as_bot"

// botPostTool is the name the model calls the post tool by: the binding is named slack.
const botPostTool = "slack" + mcp.Separator + botPostToolName

// When its binding names the post tool, the agent can post a report to another channel. The
// session sends it with the bot's token and asks nobody first.
func (s *SlackChannelSuite) TestTheBotsAgentPostsToAChannelWithoutApproval() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.postBinding()), nil))

	ran := s.postRan()

	s.Equal(botPostTool, ran["tool"])
	s.Empty(ran["error"])
	posts := s.slack.Posts()
	s.Require().Len(posts, 1)
	s.Equal("C0000REPORTS", posts[0].Channel)
	s.Equal("Weekly report", posts[0].Text)
	s.Empty(posts[0].ThreadTS)
	s.True(posts[0].Token == s.botToken, "posted with the bot's token")
}

// The test's Slack refuses a post in a channel the bot is not in with "ok": false. The model reads
// Slack's reason as the call's error.
func (s *SlackChannelSuite) TestAPostSlackRefusesReachesTheModelAsAnError() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.postBinding()), nil))
	s.slack.RefusePosts(1, "not_in_channel")

	ran := s.postRan()

	s.Equal(`The API answered 200 OK: {"error":"not_in_channel","ok":false}`+"\n", ran["error"])
	s.Empty(s.slack.Posts())
	s.Equal(store.ConnectionConnected, s.status(s.bot), "a refusal that is not the token's leaves the connection")
	s.Equal(store.InvocationExternalServer, s.loggedAs(), "the connection's log blames Slack, not the token")
}

// Slack's internal_error is not about the token either: the log says Slack failed.
func (s *SlackChannelSuite) TestAPostSlackFailsIsLoggedAsSlacksFailure() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.postBinding()), nil))
	s.slack.RefusePosts(1, "internal_error")

	ran := s.postRan()

	s.Contains(ran["error"], "internal_error")
	s.Equal(store.ConnectionConnected, s.status(s.bot))
	s.Equal(store.InvocationExternalServer, s.loggedAs())
}

// The test's Slack refuses a revoked bot token with invalid_auth. The model reads an error, and the
// connection needs a new consent, as when a reply is refused for its token.
func (s *SlackChannelSuite) TestAPostSlackRefusesForItsTokenMovesTheConnection() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.postBinding()), nil))
	s.slack.RevokeBot(s.botToken)

	ran := s.postRan()

	s.Contains(ran["error"], "invalid_auth")
	s.Require().Eventually(func() bool {
		return s.status(s.bot) == store.ConnectionNeedsReauthorization
	}, settleFor, 10*time.Millisecond)
	s.Empty(s.slack.Posts())
	s.Equal(store.InvocationCustomerAuth, s.loggedAs(), "the connection's log says to connect again, as for a 401")
}

// The test's Slack posts the message, but its answer cannot be read. The model reads a result that
// says the post may have run, not an error it could answer by posting again.
func (s *SlackChannelSuite) TestAPostWhoseAnswerCannotBeReadMayHaveRun() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.postBinding()), nil))
	s.slack.GarblePosts(1)

	ran := s.postRan()

	s.Equal(botPostTool, ran["tool"])
	s.Empty(ran["error"])
	s.Len(s.slack.Posts(), 1)
}

// A binding that names no tools gets no post tool, as every Slack line does today. The model's
// call to it is refused.
func (s *SlackChannelSuite) TestTheBotsAgentWithoutThePostToolPostsNothing() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(s.botBindings()[0]), nil))

	ran := s.postRan()

	s.Equal(botPostTool, ran["tool"])
	s.Equal(botPostTool+" is not one of your tools. Use only the tools you were given", ran["error"])
	s.Empty(s.slack.Posts())
}

// The post tool sends data out, so it must wait for a person's approval when it sits beside slack,
// which reads a person's messages. The same config saves once the tool is in require_approval.
func (s *SlackChannelSuite) TestThePostToolBesideSlackMustWaitForApproval() {
	slack := sessionGranting("slack", "chat", slackReads...)

	status, failure := s.refusal(http.MethodPut, "/v1/agents/configs/"+s.config.ID, s.posting(s.postBinding(), slack))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`connector binding "chat" binds "slack", whose tools read private data, and connector binding "slack" `+
		`can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "slack" post_message_as_bot`, failure.Message)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
		s.posting(approving(s.postBinding(), botPostToolName), slack), nil))
}

// A pattern grants the post tool as a name does. Beside slack, the save needs a require_approval entry that holds the pattern.
// The tool name holds a literal pattern. A wildcard such as post_* is held only by an entry that matches it, like post_* or *, not by the tool name.
// Alone, the pattern opens the tool.
func (s *SlackChannelSuite) TestAPatternThatMatchesThePostToolGrantsItAndBesideSlackNeedsApproval() {
	slack := sessionGranting("slack", "chat", slackReads...)
	for _, pattern := range []string{botPostToolName, "post_*"} {
		pinned := func() map[string]any {
			binding := s.botBindings()[0]
			binding["tool_patterns"] = []string{pattern}
			return binding
		}

		status, failure := s.refusal(http.MethodPut, "/v1/agents/configs/"+s.config.ID, s.posting(pinned(), slack))

		s.Equal(http.StatusBadRequest, status, pattern)
		s.Contains(failure.Message, `"slack" `+pattern, pattern)
		s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID,
			s.posting(approving(pinned(), pattern), slack), nil), pattern)
	}

	binding := s.botBindings()[0]
	binding["tool_patterns"] = []string{botPostToolName}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID, s.posting(binding), nil))

	ran := s.postRan()

	s.Empty(ran["error"])
	s.Len(s.slack.Posts(), 1)
}

// loggedAs is the error_type of the one call in the bot connection's log.
func (s *SlackChannelSuite) loggedAs() string {
	logged := s.calls(s.serverClient, s.bot.ConnectionID, 1)[0]
	s.Require().NotNil(logged.ErrorType)
	return string(*logged.ErrorType)
}

// posting returns the suite's config body, with the posting model and the given bindings.
func (s *SlackChannelSuite) posting(bindings ...map[string]any) map[string]any {
	return map[string]any{"name": s.config.Name, "mode": "text", "llm": "posting/posting-model", "connectors": bindings}
}

// postBinding returns the bot's binding with the post tool granted, at the schema digest that the
// connection's tool list shows.
func (s *SlackChannelSuite) postBinding() map[string]any {
	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+s.bot.ConnectionID+"/validate", nil, &validation))
	s.Require().Equal(validationConnected, string(validation.Status), validation.Error)
	var listed ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+s.bot.ConnectionID+"/tools", nil, &listed))
	s.Require().Len(listed.Tools, 1)
	binding := s.botBindings()[0]
	binding["tools"] = []map[string]any{{"name": listed.Tools[0].Name, "schema_digest": listed.Tools[0].SchemaDigest}}
	return binding
}

// postRan opens a session on the suite's config, sends one message and returns the tool_ran event.
// The model posts on its first turn.
func (s *SlackChannelSuite) postRan() map[string]any {
	opened := s.client.createSession(CreateSessionRequest{ConfigId: &s.config.ID})
	events := s.client.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.client).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		RespondRequest{Text: "post the weekly report", RequestId: pointerTo(s.utils.uuid())}, nil))
	return s.await(events, "tool_ran")
}
