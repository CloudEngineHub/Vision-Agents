package api

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectorRegistrationSuite covers which client.registration methods toConnector shows a caller
// for a connector on this deployment.
type ConnectorRegistrationSuite struct {
	suite.Suite
}

func TestConnectorRegistrationSuite(t *testing.T) {
	suite.Run(t, new(ConnectorRegistrationSuite))
}

func (s *ConnectorRegistrationSuite) builtin(id string) store.ConnectorDefinition {
	raw, err := fs.ReadFile(providers.FS, id+".yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	return store.ConnectorDefinition{
		CustomerID: store.BuiltinCustomer,
		ID:         manifest.ID,
		Manifest:   manifest,
	}
}

func offeredFrom(env map[string]string) OperatorClientOffered {
	return ConnectorOperatorClientOffered(func(key string) string { return env[key] })
}

func (s *ConnectorRegistrationSuite) TestSlackBotOmitsOperatorEvenWhenItsEnvClientIsSet() {
	offered := offeredFrom(map[string]string{
		"SLACK_BOT_MCP_CLIENT_ID":     "streams-bot",
		"SLACK_BOT_MCP_CLIENT_SECRET": "bot-secret",
	})

	shown := toConnector(s.builtin("slack_bot"), "", offered)

	s.Equal([]ConnectorClientRegistrationMethod{"customer", "managed"}, shown.Client.Registration)
}

func (s *ConnectorRegistrationSuite) TestGitHubShowsOperatorOnlyWhenItsEnvClientIsSet() {
	github := s.builtin("github")

	withEnv := toConnector(github, "", offeredFrom(map[string]string{"GITHUB_MCP_CLIENT_ID": "gh-client"}))
	withoutEnv := toConnector(github, "", offeredFrom(map[string]string{}))
	withoutLookup := toConnector(github, "", nil)

	s.Equal([]ConnectorClientRegistrationMethod{"operator", "customer"}, withEnv.Client.Registration)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, withoutEnv.Client.Registration)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, withoutLookup.Client.Registration)
}

func (s *ConnectorRegistrationSuite) TestAChannelSignedByTheOperatorShowsOperatorWhenItsEnvClientIsSet() {
	channel := &core.ChannelRule{Messages: core.MessageRule{Text: "$.text"}}
	channel.Verifier.Secret = core.SecretOperator
	def := store.ConnectorDefinition{
		CustomerID: store.BuiltinCustomer,
		ID:         "example_channel",
		Manifest: core.Manifest{
			ID:      "example_channel",
			Schemes: []string{"oauth2_code"},
			Channel: channel,
			Client: core.ClientPolicy{
				Registration: []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer},
				Env:          "EXAMPLE",
			},
		},
	}

	withEnv := toConnector(def, "", offeredFrom(map[string]string{"EXAMPLE_MCP_CLIENT_ID": "op-client"}))
	withoutEnv := toConnector(def, "", offeredFrom(map[string]string{}))

	s.Equal([]ConnectorClientRegistrationMethod{"operator", "customer"}, withEnv.Client.Registration)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, withoutEnv.Client.Registration)
}

func (s *ConnectorRegistrationSuite) TestAConnectorWithNoEnvPrefixOmitsOperator() {
	def := store.ConnectorDefinition{
		CustomerID: store.BuiltinCustomer,
		ID:         "no_env",
		Manifest: core.Manifest{
			ID:      "no_env",
			Schemes: []string{"oauth2_code"},
			Client: core.ClientPolicy{
				Registration: []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer},
			},
		},
	}

	shown := toConnector(def, "", offeredFrom(map[string]string{"_MCP_CLIENT_ID": "should-not-match"}))

	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, shown.Client.Registration)
}

func (s *ConnectorRegistrationSuite) TestACustomConnectorOmitsOperator() {
	def := store.ConnectorDefinition{
		CustomerID: "customer-app",
		ID:         "custom_github",
		Manifest: core.Manifest{
			ID:      "custom_github",
			Schemes: []string{"oauth2_code"},
			Client: core.ClientPolicy{
				Registration: []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer},
				Env:          "GITHUB",
			},
		},
	}

	shown := toConnector(def, "", offeredFrom(map[string]string{"GITHUB_MCP_CLIENT_ID": "gh-client"}))

	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, shown.Client.Registration)
}
