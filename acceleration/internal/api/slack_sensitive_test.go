//go:build integration

package api

import (
	"net/http"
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
	s.Equal(`connector binding "chat" binds "slack", whose tools read private data, and connector binding "chat" `+
		`can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "chat" `+strings.Join(slackWrites, ", "), failure)
	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{approving(chat, slackWrites...)}})
	s.Equal(slackWrites, value(created.Connectors)[0].RequireApproval)
}

// A binding that grants slack's tools by pattern is outbound until a require_approval entry holds each pattern.
func (s *ConfigsSuite) TestSlackGrantedByPatternIsRefusedUntilApprovalHoldsEveryPattern() {
	every := sessionGranting("slack", "chat")
	every["tool_patterns"] = []string{"slack_*"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "connectors": []map[string]any{every}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`connector binding "chat" binds "slack", whose tools read private data, and connector binding "chat" `+
		`can send data out with no person's approval: take them out of this config, or add to each binding's `+
		`require_approval its tools that do not only read: "chat" slack_*`, failure)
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
