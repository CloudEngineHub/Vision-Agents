//go:build integration

package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// slackReads are the tools slack.yaml lists in read_only_tools. slackWrites are the tools it
// names that send, create, update or upload, in the order its tools list gives them.
var (
	slackReads = []string{slackReadTool, "slack_search_public_and_private", "slack_search_channels",
		"slack_search_users", "slack_read_channel", "slack_read_thread", "slack_read_canvas", "slack_read_user_profile",
		"slack_read_list", "slack_read_file", "slack_list_channel_members", "slack_list_user_channels", "slack_search_emojis"}
	slackWrites = []string{"slack_create_canvas", "slack_update_canvas", "slack_send_message",
		"slack_get_file_upload_url", "slack_complete_file_upload"}
)

const slackNetworkRefusal = `connector binding "chat" binds "slack", whose tools read private data, and the sandbox's ` +
	`network access can send data out with no person's approval: take them out of this config`

// A Slack user token reads one person's DMs, so slack is sensitive as gmail is: a sandbox that
// reaches the network beside it is refused, and the same config with a closed sandbox is saved.
func (s *ConfigsSuite) TestSlackBesideANetworkedSandboxIsRefusedAndWithoutNetworkIsAccepted() {
	chat := sessionGranting("slack", "chat", slackReads...)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant", "connectors": []map[string]any{chat},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackNetworkRefusal, failure)
	closed := s.createConfig(map[string]any{
		"name": "assistant", "connectors": []map[string]any{chat},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": false},
	})
	s.Len(value(closed.Connectors), 1)
}

// A patch that opens the network of a config already holding slack is refused as a save is, and
// the config keeps its sandbox.
func (s *ConfigsSuite) TestAPatchOpeningTheNetworkBesideSlackIsRefused() {
	created := s.createConfig(map[string]any{
		"name": "assistant", "connectors": []map[string]any{sessionGranting("slack", "chat", slackReads...)},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": false},
	})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sandbox_options": map[string]any{"network": true}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackNetworkRefusal, failure)
}

// A sync stores a config as a save does, so it refuses slack beside a networked sandbox too.
func (s *SyncSuite) TestASyncedSlackBesideANetworkedSandboxIsRefusedAndStoresNothing() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "connectors": []map[string]any{sessionGranting("slack", "chat", slackReads...)},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackNetworkRefusal, failure)
	s.Empty(s.configsNamed("assistant"))
}

// A slack binding that grants a tool that writes needs it in require_approval, and the message
// names each such tool and none of the read tools beside it.
func (s *ConfigsSuite) TestSlackGrantingAWriteToolWithoutApprovalIsRefusedAndHeldIsAccepted() {
	chat := sessionGranting("slack", "chat", append([]string{slackReadTool}, slackWrites...)...)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{chat}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut(strings.Join(slackWrites, ", ")), failure)
	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{approving(chat, slackWrites...)}})
	s.Equal(slackWrites, value(created.Connectors)[0].RequireApproval)
}

// A binding that grants slack's tools by a wildcard pattern is outbound until a require_approval entry holds each pattern.
func (s *ConfigsSuite) TestSlackGrantedByPatternIsRefusedUntilApprovalHoldsEveryPattern() {
	every := slackTools("slack_*")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{every}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_*")+grantingOnlyReads("chat", slackReads), failure)
	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{approving(every, "slack_*")}})
	s.Len(value(created.Connectors), 1)
}

// Control: a config that binds slack for its read tools alone saves as it did before slack was sensitive.
func (s *ConfigsSuite) TestSlackWithOnlyItsReadToolsIsAccepted() {
	created := s.createConfig(map[string]any{"name": "assistant",
		"connectors": []map[string]any{sessionGranting("slack", "chat", slackReads...)}})

	s.Len(value(created.Connectors), 1)
}

// A config stored before slack was sensitive, with slack and a sandbox that reaches the network,
// opens no session now.
func (s *ChildAgentsSuite) TestASessionOfAConfigStoredWithSlackBesideANetworkedSandboxIsRefused() {
	agent := s.agentWith("echo/echo-model", map[string]any{
		"connectors": []map[string]any{sessionGranting("slack", "chat", slackReads...)}})
	s.change(agent.Id, func(config *store.AgentConfig) {
		config.Sandbox = store.AgentSandbox{Provider: "daytona", Options: sandbox.Config{Network: true}}
	})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &agent.Id})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, slackNetworkRefusal)
}

// A folder sync sends the tools: list of an agent.yaml as tool_patterns. A pattern with no
// wildcard names one tool, so each caller of the rule judges it as that tool granted by name.
var (
	slackReadPatterns  = []string{"slack_read_channel", "slack_search_public"}
	slackWritePatterns = []string{"slack_read_channel", "slack_send_message"}
)

// slackTools is the slack binding "chat" granting patterns as tool_patterns.
func slackTools(patterns ...string) map[string]any {
	binding := sessionGranting("slack", "chat")
	binding["tool_patterns"] = patterns
	return binding
}

// sendsOut is the 400 message for a binding named `binding` of the connector `connector`, when the
// binding grants tools that do not only read and does not list them in require_approval. `unheld`
// is those tools, as the message prints them: one name, or several joined with ", ".
func sendsOut(connector, binding, unheld string) string {
	return `connector binding "` + binding + `" binds "` + connector + `", whose tools read private data, ` +
		`and connector binding "` + binding + `" can send data out with no person's approval: take them out ` +
		`of this config, or add to each binding's require_approval its tools that do not only read: "` +
		binding + `" ` + unheld
}

// grantingOnlyReads is what the 400 adds for a binding whose wildcard the connector's read-only tools could replace.
func grantingOnlyReads(binding string, reads []string) string {
	return `, or grant "` + binding + `" only its read-only tools, by name: "` + strings.Join(reads, `", "`) + `"`
}

// slackSendsOut is sendsOut for slack binding "chat".
func slackSendsOut(unheld string) string {
	return sendsOut("slack", "chat", unheld)
}

func (s *ConfigsSuite) TestSlackToolPatternsThatNameReadToolsAreAcceptedAndOneThatNamesAWriteToolIsRefused() {
	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{slackTools(slackReadPatterns...)}})
	s.Equal(slackReadPatterns, *value(created.Connectors)[0].ToolPatterns)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "writer", "connectors": []map[string]any{slackTools(slackWritePatterns...)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_send_message"), failure)
}

// A wildcard pattern is refused even if it matches only read tools.
// The message names the read tools to grant by name.
func (s *ConfigsSuite) TestSlackWildcardPatternOfReadToolsIsRefusedAndTheReadToolsAreNamed() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{slackTools("slack_read_*")}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_read_*")+grantingOnlyReads("chat", slackReads), failure)
}

func (s *ConfigsSuite) TestSlackToolPatternsInAPatchAreJudgedAsTheToolsTheyName() {
	created := s.createConfig(map[string]any{"name": "assistant"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{slackTools(slackWritePatterns...)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_send_message"), failure)
	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{slackTools(slackReadPatterns...)}}, &patched))
	s.Equal(slackReadPatterns, *value(patched.Connectors)[0].ToolPatterns)
}

func (s *SyncSuite) TestASyncedSlackBindingIsJudgedAsTheToolsItsPatternsName() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "assistant", "hash": "v1", "connectors": []map[string]any{slackTools(slackWritePatterns...)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_send_message"), failure)
	s.Empty(s.configsNamed("assistant"))
	synced := s.sync(map[string]any{"name": "assistant", "hash": "v2", "connectors": []map[string]any{slackTools(slackReadPatterns...)}})
	s.Equal(slackReadPatterns, *value(synced.Config.Connectors)[0].ToolPatterns)
}

// A config saved before this change can hold patterns the rule now judges differently, so a session checks it again when it opens.
func (s *ChildAgentsSuite) TestASessionOfASlackConfigIsJudgedAsTheToolsItsPatternsName() {
	agent := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{slackTools(slackReadPatterns...)}})
	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &agent.Id})
	s.Equal(http.StatusCreated, status, string(payload))
	s.change(agent.Id, func(config *store.AgentConfig) {
		config.Connectors[0].ToolPatterns = new(slices.Clone(slackWritePatterns))
	})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{ConfigId: &agent.Id})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(slackSendsOut("slack_send_message"), failure)
}

// github.yaml lists get_me in read_only_tools and not create_issue.
func (s *ChildAgentsSuite) TestADelegationBesideSlackIsJudgedAsTheToolsThePatternsName() {
	parent := s.agentWith("fanning/fanning-model", map[string]any{"connectors": []map[string]any{slackTools(slackReadPatterns...)}})
	reader := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{patterned("code", "get_me")}})
	s.delegate(parent, map[string]AgentConfig{"ask_a": reader})

	run := s.run(CreateRunRequest{ConfigId: parent.Id, Input: "review this"})

	s.Empty(s.refusals(parent))
	s.Equal(len(fanned), strings.Count(run.FinalText, "tool: be brief"), run.FinalText)
	writer := s.agentWith("echo/echo-model", map[string]any{"connectors": []map[string]any{patterned("code", "create_issue")}})
	s.delegate(parent, map[string]AgentConfig{"ask_a": writer})

	s.refusedAll(s.run(CreateRunRequest{ConfigId: parent.Id, Input: "review this"}))
	s.Contains(s.refusals(parent), strconv.Quote(parent.Name)+`'s connector binding "chat" binds "slack", whose tools `+
		`read private data, and connector binding "code" of the agent `+strconv.Quote(writer.Name)+` can send data out `+
		`with no person's approval, and a parent and its child agents pass on to each other what they read: take them `+
		`out of these agents, or add to each binding's require_approval its tools that do not only read: the agent `+
		strconv.Quote(writer.Name)+`'s "code" create_issue`)
}

// An import is refused into an app that already holds data, and a refused import still writes an
// activity row after it answers, so the import that must pass goes into an app of its own.
func (s *DataMoveSuite) TestAnImportedSlackBindingIsJudgedAsTheToolsItsPatternsName() {
	template := s.agentTemplate()
	s.useApp(s.data.createApp())
	writes, writesID := s.importedAgent(template, map[string]any{"connectors": []map[string]any{slackTools(slackWritePatterns...)}})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/data/import", ndjson([]dataLine{writes}))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the agent config with ID "`+writesID+`" cannot be imported: `+slackSendsOut("slack_send_message"), failure)
	s.False(s.holds(writesID))
	s.useApp(s.data.createApp())
	reads, readsID := s.importedAgent(template, map[string]any{"connectors": []map[string]any{slackTools(slackReadPatterns...)}})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/data/import", ndjson([]dataLine{reads}), nil))
	s.True(s.holds(readsID))
}
