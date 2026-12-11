//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// AI-1049: a channel connection belongs to one live agent config. A test copy of the agent
// (the dashboard's draft_of tag) leaves it answering; a second live config binding it as
// fixed is refused with a 409 naming the first.

// TestATestCopyOfTheAgentLeavesItAnswering pins AI-1049: on base the copy's binding made two
// configs, and every message was dropped.
func (s *SlackChannelSuite) TestATestCopyOfTheAgentLeavesItAnswering() {
	copied := s.saved(http.MethodPost, "/v1/agents/configs", s.botAgent("copy-"+s.utils.uuid(), map[string]string{store.DraftOfTag: s.config.ID}))
	s.Require().NotEqual(s.config.ID, copied)

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.004900", ""), 0)

	s.Equal(http.StatusOK, status)
	channel := s.threadChannel("C0000CHAN:1759740000.004900")
	s.written(channel, 1)
	data, found := s.chat.Channel(channel)
	s.Require().True(found)
	custom, _ := data["custom"].(map[string]any)
	s.Equal(s.config.ID, custom[ConfigField], "the live config answers, not its test copy")
	// The suite's log holds every test's lines, so the warning is looked for on this connection.
	s.NotContains(s.logged.String(), "connection="+s.bot.ConnectionID+" config=", "a test copy is no second config")
}

// TestATestCopyAloneOnTheBotAnswersNothing: a test copy never answers a channel message, even
// when no live config binds the connection.
func (s *SlackChannelSuite) TestATestCopyAloneOnTheBotAnswersNothing() {
	s.tagged(s.config.ID, `{"`+store.DraftOfTag+`":"`+s.utils.uuid()+`"}`)

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.004950", ""), 0)

	s.Equal(http.StatusOK, status)
	s.nothingLinked()
	s.Contains(s.logged.String(), `msg="dropped an inbound message: one agent config must bind the connection it came in on"`)
}

// TestASecondAgentBindingTheBotIsRefusedNamingTheFirst: create, update, patch, sync and
// save-as-new are each a 409 that names the config that has the connection.
func (s *SlackChannelSuite) TestASecondAgentBindingTheBotIsRefusedNamingTheFirst() {
	unbound := s.saved(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "other-" + s.utils.uuid(), "mode": "text"})
	for name, write := range map[string]func() (int, ErrorDetail){
		"create": func() (int, ErrorDetail) {
			return s.refusal(http.MethodPost, "/v1/agents/configs", s.botAgent("second-"+s.utils.uuid(), nil))
		},
		"update": func() (int, ErrorDetail) {
			return s.refusal(http.MethodPut, "/v1/agents/configs/"+unbound, s.botAgent("other-"+s.utils.uuid(), nil))
		},
		"patch": func() (int, ErrorDetail) {
			return s.refusal(http.MethodPatch, "/v1/agents/configs/"+unbound, map[string]any{"connectors": s.botBindings()})
		},
		"sync": func() (int, ErrorDetail) {
			return s.refusal(http.MethodPost, "/v1/agents/sync", map[string]any{
				"name": "synced-" + s.utils.uuid(), "hash": s.utils.uuid(), "connectors": s.botBindings(),
			})
		},
	} {
		status, failure := write()
		s.Equal(http.StatusConflict, status, name)
		s.Equal(ErrorTypeConflict, failure.Type, name)
		s.Equal(codeChannelConnectionTaken, failure.Code, name)
		s.Contains(failure.Message, `the agent config "`+s.config.Name+`" with ID "`+s.config.ID+`"`, name)
		s.Contains(failure.Message, s.bot.ConnectionID, name)
		s.Contains(failure.Message, "remove the connection from that agent config first", name)
	}
	var stored AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+unbound, nil, &stored))
	s.Empty(value(stored.Connectors), "the refused update and patch wrote nothing")
}

// TestPromotingATestCopyIsRefused: a copy that drops its draft_of tag becomes a live config,
// a second one on the connection.
func (s *SlackChannelSuite) TestPromotingATestCopyIsRefused() {
	copied := s.saved(http.MethodPost, "/v1/agents/configs", s.botAgent("copy-"+s.utils.uuid(), map[string]string{store.DraftOfTag: s.config.ID}))

	status, failure := s.refusal(http.MethodPut, "/v1/agents/configs/"+copied, s.botAgent("copy-"+s.utils.uuid(), nil))

	s.Equal(http.StatusConflict, status)
	s.Equal(codeChannelConnectionTaken, failure.Code)
}

// TestTheAgentThatAnswersIsSavedAsBefore is the control: the one config that binds the
// connection saves with its binding, as on base (200; probe in the PR's author log).
func (s *SlackChannelSuite) TestTheAgentThatAnswersIsSavedAsBefore() {
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+s.config.ID, s.botAgent(s.config.Name, nil), nil))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+s.config.ID,
		map[string]any{"instructions": "Be brief."}, nil))
}

// TestASessionBindingOfTheBotIsNotRefusedAsTakingTheConnection: only a fixed binding answers
// the connection's messages, so a session binding is refused as a user connection to a channel,
// never as a second agent on the suite's connection.
func (s *SlackChannelSuite) TestASessionBindingOfTheBotIsNotRefusedAsTakingTheConnection() {
	status, failure := s.refusal(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "session-" + s.utils.uuid(), "mode": "text",
		"connectors": []map[string]any{{"name": "slack", "connector_id": "slack_bot",
			"connection": map[string]any{"type": "session"}, "tools": []map[string]any{}}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, failure.Code)
	s.Equal(userChannelRefusal("slack", "slack_bot"), failure.Message)
}

// TestTwoAgentsMayBindAConnectionWhoseChannelReadsNoMessages: slack's channel block reads
// signals only (slack.yaml: «Nobody writes to this connector»), so its connection answers no
// message, and any number of configs may bind it, as on base.
func (s *SlackChannelSuite) TestTwoAgentsMayBindAConnectionWhoseChannelReadsNoMessages() {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack"), &created))
	for range 2 {
		body := map[string]any{"name": "slack-tools-" + s.utils.uuid(), "mode": "text", "connectors": []map[string]any{{
			"name": "slack", "connector_id": "slack", "tools": []map[string]any{}, "tool_patterns": []string{"*"},
			"connection": map[string]any{"type": "fixed", "connection_id": created.ID},
		}}}
		status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/configs", body)
		s.Equal(http.StatusCreated, status, string(payload))
	}
}

// TestAConnectionTwoAgentsAlreadySharedIsAnsweredByTheOldest: configs that both bound the
// connection before the 409 existed are not silenced: the oldest answers, the router warns
// naming the other, and the other can still be saved with its binding.
func (s *SlackChannelSuite) TestAConnectionTwoAgentsAlreadySharedIsAnsweredByTheOldest() {
	newer := s.sharedAsBefore()

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.005000", ""), 0)

	s.Equal(http.StatusOK, status)
	channel := s.threadChannel("C0000CHAN:1759740000.005000")
	s.written(channel, 1)
	data, found := s.chat.Channel(channel)
	s.Require().True(found)
	custom, _ := data["custom"].(map[string]any)
	s.Equal(s.config.ID, custom[ConfigField], "the oldest config answers")
	s.Contains(s.logged.String(), `level=WARN msg="more than one agent config binds the connection a message came in on: the oldest answers"`)
	s.Contains(s.logged.String(), "config="+s.config.ID+" not_answering=["+newer+"]")
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+newer,
		map[string]any{"instructions": "Be brief."}, nil), "a save that keeps the binding is not a new bind")
}

// TestTwoAgentsBindingTheBotAtOnceAreOneOwner: saves at once, as from several routers, take
// turns, so one is stored and the others are the 409. 64 at once stored 3 with the lock taken
// out, in each of 3 runs; 16 at once stored 1 (author log).
func (s *SlackChannelSuite) TestTwoAgentsBindingTheBotAtOnceAreOneOwner() {
	bot := s.connectedBot("T0000RACE"+strings.ToUpper(s.utils.uuid()[:8]), "xoxb-synthetic-race")
	const writers = 64
	statuses := make([]int, writers)
	var started, done sync.WaitGroup
	started.Add(1)
	for i := range statuses {
		done.Add(1)
		go func() {
			defer done.Done()
			started.Wait()
			body := s.botAgent("race-"+s.utils.uuid(), nil)
			body["connectors"].([]map[string]any)[0]["connection"] = map[string]any{"type": "fixed", "connection_id": bot.ConnectionID}
			statuses[i], _ = s.serverClient.call(http.MethodPost, "/v1/agents/configs", body)
		}()
	}
	started.Done()
	done.Wait()

	created := 0
	for _, status := range statuses {
		s.Contains([]int{http.StatusCreated, http.StatusConflict}, status)
		if status == http.StatusCreated {
			created++
		}
	}
	s.Equal(1, created, "one live config binds the connection")
	configs, err := s.store.AgentConfigsBindingConnection(context.Background(), s.customerID(), bot.ConnectionID)
	s.Require().NoError(err)
	s.Len(configs, 1)
}

// TestAThirdAgentIsRefusedNamingTheOldestOfTwoThatShared: of two configs that both bound the
// connection before the 409 existed, the refusal names the oldest, the one that answers.
func (s *SlackChannelSuite) TestAThirdAgentIsRefusedNamingTheOldestOfTwoThatShared() {
	newer := s.sharedAsBefore()

	status, failure := s.refusal(http.MethodPost, "/v1/agents/configs", s.botAgent("third-"+s.utils.uuid(), nil))

	s.Equal(http.StatusConflict, status)
	s.Contains(failure.Message, `the agent config "`+s.config.Name+`" with ID "`+s.config.ID+`"`)
	s.NotContains(failure.Message, newer)
}

// TestAReplyAfterAStopOnALineTwoAgentsSharedIsNotSent: on a Linq line two configs bound before
// AI-1049, the oldest answers, and who a chat's replies reach is read with it (replyTo), so a
// STOP keeps the reply away as it does with one config.
func (s *LinqChannelSuite) TestAReplyAfterAStopOnALineTwoAgentsSharedIsNotSent() {
	s.sharedAsBefore()
	chat, person := s.utils.uuid(), "+12025550198"
	handOver := s.holdHandOffs()
	s.deliver(s.received(chat, s.line, person, "Hi"), time.Now())
	channel := s.threadChannel(chat)
	s.written(channel, 1)
	write := s.replyHeld(channel, handOver)
	s.deliver(s.received(chat, s.line, person, "STOP"), time.Now())
	s.took(1)
	write()

	s.Require().Equal(http.StatusOK, s.streamDelivers(channel, 0))

	s.answeredAfter(channel, 0)
	s.Never(func() bool { return len(s.linq.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Equal(telnyxStopped, s.linq.sent()[0].text)
}

// botAgent is a text agent config body binding the bot connection as fixed, with tags.
func (s *SlackChannelSuite) botAgent(name string, tags map[string]string) map[string]any {
	body := map[string]any{"name": name, "mode": "text", "llm": "noted/noted-model", "connectors": s.botBindings()}
	if tags != nil {
		body["tags"] = tags
	}
	return body
}

// botBindings is the one fixed binding of the bot connection.
func (s *SlackChannelSuite) botBindings() []map[string]any {
	return []map[string]any{{"name": "slack", "connector_id": "slack_bot",
		"connection": map[string]any{"type": "fixed", "connection_id": s.bot.ConnectionID}, "tools": []map[string]any{}}}
}

// saved writes a config through the API, requires it stored, and returns its id.
func (s *SlackChannelSuite) saved(method, path string, body map[string]any) string {
	status, payload := s.serverClient.call(method, path, body)
	s.Require().Contains([]int{http.StatusOK, http.StatusCreated}, status, string(payload))
	var stored AgentConfig
	s.Require().NoError(json.Unmarshal(payload, &stored))
	return stored.Id
}

// refusal is a write's status and the failure it answered with.
func (s *SlackChannelSuite) refusal(method, path string, body any) (int, ErrorDetail) {
	status, payload := s.serverClient.call(method, path, body)
	var answer ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answer), string(payload))
	return status, answer.Error
}

// sharedAsBefore is a second live config binding the bot connection, as a save before AI-1049
// could store one: made while the suite's config is tagged a test copy, straight in its row,
// which the API now refuses to do.
func (s *SlackChannelSuite) sharedAsBefore() string {
	s.tagged(s.config.ID, `{"`+store.DraftOfTag+`":"`+s.config.ID+`"}`)
	newer := s.saved(http.MethodPost, "/v1/agents/configs", s.botAgent("newer-"+s.utils.uuid(), nil))
	s.tagged(s.config.ID, `{}`)
	return newer
}

// tagged sets a config's tags in its row.
func (s *SlackChannelSuite) tagged(configID, tags string) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "UPDATE agent_configs SET tags = ? WHERE id = ?", tags, configID)
	s.Require().NoError(err)
}

// TestAnIMessageOnALineTwoAgentsSharedIsAnswered: the oldest config answers in the chat.
func (s *LinqChannelSuite) TestAnIMessageOnALineTwoAgentsSharedIsAnswered() {
	s.sharedAsBefore()
	chat := s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(chat, s.line, "+12025550197", "Hi, is my order ready?"), time.Now()))
	channel := s.threadChannel(chat)
	s.written(channel, 1)

	s.Require().Equal(http.StatusOK, s.streamDelivers(channel, 0))

	s.Equal("Noted.", s.took(1)[0].text)
}

// sharedAsBefore is a second live config binding the line, as a save before AI-1049 could
// store one: made while the suite's config is tagged a test copy, which the store now needs.
func (s *LinqChannelSuite) sharedAsBefore() {
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "UPDATE agent_configs SET tags = ? WHERE id = ?",
		`{"`+store.DraftOfTag+`":"`+s.config.ID+`"}`, s.config.ID)
	s.Require().NoError(err)
	newer := store.AgentConfig{CustomerID: s.customerID(), Name: "linq-newer-" + s.utils.uuid(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "noted/noted-model"}, Connectors: s.config.Connectors}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &newer))
	_, err = s.store.GlobalDB().ExecContext(context.Background(), "UPDATE agent_configs SET tags = '{}' WHERE id = ?", s.config.ID)
	s.Require().NoError(err)
}

// AI-3503: a customer can hold two connections of one Slack workspace. A message from the
// workspace goes to the one an agent binds, whichever is newer.

// TestASecondConnectionToTheWorkspaceThatNoAgentBindsLeavesTheBoundOneAnswering pins AI-3503:
// on base the newer, unbound connection took the message and it was dropped.
func (s *SlackChannelSuite) TestASecondConnectionToTheWorkspaceThatNoAgentBindsLeavesTheBoundOneAnswering() {
	s.madeEarlier(s.bot, store.ConnectionConnected)
	second := s.connectedBot(s.workspace, s.slack.InstallBot())

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.006000", ""), 0)

	s.Equal(http.StatusOK, status)
	channel := s.threadChannel("C0000CHAN:1759740000.006000")
	s.written(channel, 1)
	s.Equal(s.config.ID, s.answeredBy(channel), "the agent of the older, bound connection answers")
	s.NotContains(s.logged.String(), "connection="+second.ConnectionID, "the unbound connection takes nothing")
}

// TestTheConnectedOfTwoBoundConnectionsToTheWorkspaceAnswers: the older connection needs
// reauthorization, so the agent of the newer, connected one answers.
func (s *SlackChannelSuite) TestTheConnectedOfTwoBoundConnectionsToTheWorkspaceAnswers() {
	s.madeEarlier(s.bot, store.ConnectionNeedsReauthorization)
	second := s.connectedBot(s.workspace, s.slack.InstallBot())
	newer := s.answering(second.ConnectionID)

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.006100", ""), 0)

	s.Equal(http.StatusOK, status)
	channel := s.threadChannel("C0000CHAN:1759740000.006100")
	s.written(channel, 1)
	s.Equal(newer.ID, s.answeredBy(channel))
}

// TestAMessageToAWorkspaceWhoseConnectionsNoAgentBindsIsDropped is the control: with neither
// connection bound the message is dropped with the warning, naming the newest, as on base.
func (s *SlackChannelSuite) TestAMessageToAWorkspaceWhoseConnectionsNoAgentBindsIsDropped() {
	s.tagged(s.config.ID, `{"`+store.DraftOfTag+`":"`+s.utils.uuid()+`"}`)
	s.madeEarlier(s.bot, store.ConnectionConnected)
	second := s.connectedBot(s.workspace, s.slack.InstallBot())

	status, _ := s.deliver(s.message("U0000ALICE", "Can you check the build?", "1759740000.006200", ""), 0)

	s.Equal(http.StatusOK, status)
	s.nothingLinked()
	s.Contains(s.logged.String(), `msg="dropped an inbound message: one agent config must bind the connection it came in on"`+
		` connector=slack_bot app_id=`+s.customerID()+` connection=`+second.ConnectionID)
}

// madeEarlier moves a connection's creation an hour back and sets its status, so it is the
// older of two whatever the clock does.
func (s *SlackChannelSuite) madeEarlier(ref core.ConnectionRef, status string) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_connections SET created_at = created_at - interval '1 hour', status = ? WHERE id = ?", status, ref.ConnectionID)
	s.Require().NoError(err)
}

// answeredBy is the agent config a thread channel names as the one that answers in it.
func (s *SlackChannelSuite) answeredBy(channel string) any {
	data, found := s.chat.Channel(channel)
	s.Require().True(found)
	custom, _ := data["custom"].(map[string]any)
	return custom[ConfigField]
}
