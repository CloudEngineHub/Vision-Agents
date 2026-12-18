package api

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// slack_bot's operator client goes only to the app with its record, and slack and hubspot list
// none, so their users sign in with a record of the app's own. github offers the operator's
// client to every app.
func TestOnlyAChannelSignedByTheProviderAppMakesTheOperatorsClientTheAppsOwn(t *testing.T) {
	manifest := func(id string) core.Manifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		parsed, err := core.ParseManifest(raw)
		require.NoError(t, err)
		return parsed
	}

	require.True(t, usesOwnClient(manifest("slack_bot")))
	require.True(t, usesOwnClient(manifest("slack")))
	require.True(t, usesOwnClient(manifest("hubspot")))
	require.False(t, usesOwnClient(manifest("github")))
}

// A custom connector cannot declare a channel, so a bearer one that lists customer has no
// events to read and no client to store: no put can succeed, and the answer says so once.
func TestAConnectorThatReadsNoProviderAppsEventsAndNoClientRefusesEveryPut(t *testing.T) {
	manifest := core.Manifest{ID: "custom", Schemes: []string{"bearer"},
		Client: core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientCustomer}}}
	for _, sent := range []ConnectorOAuthClientRequest{
		{},
		{ClientID: "client"},
		{ProviderAppID: "app", SigningSecret: "secret"},
	} {
		err := checkOAuthClient(manifest, sent)
		require.EqualError(t, err, `the connector with ID "custom" does not accept your own OAuth client`)
		_, isAPIError := errors.AsType[APIError](err)
		require.False(t, isAPIError)
	}
}

// The refusal is for a connector that neither reads a client nor gets a provider app's events:
// linq keeps its provider app and github (oauth2_code, no channel) keeps its client.
func TestAConnectorThatReadsAClientOrAProviderAppsEventsStillTakesAPut(t *testing.T) {
	manifest := func(id string) core.Manifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		parsed, err := core.ParseManifest(raw)
		require.NoError(t, err)
		return parsed
	}

	require.NoError(t, checkOAuthClient(manifest("linq"), ConnectorOAuthClientRequest{ProviderAppID: "app", SigningSecret: "secret"}))
	require.NoError(t, checkOAuthClient(manifest("github"), ConnectorOAuthClientRequest{ClientID: "client", ClientSecret: "secret"}))
}

// Each missing field is refused with a text that names that field, not the other one.
func TestAMissingProviderAppFieldIsNamedByItsOwnRefusal(t *testing.T) {
	raw, err := fs.ReadFile(providers.FS, "linq.yaml")
	require.NoError(t, err)
	manifest, err := core.ParseManifest(raw)
	require.NoError(t, err)

	for _, missing := range []string{"provider_app_id", "signing_secret"} {
		sent := ConnectorOAuthClientRequest{ProviderAppID: "app", SigningSecret: "secret"}
		if missing == "provider_app_id" {
			sent.ProviderAppID = ""
		} else {
			sent.SigningSecret = ""
		}

		failure, ok := errors.AsType[APIError](checkOAuthClient(manifest, sent))

		require.True(t, ok, missing)
		require.Equal(t, map[string]string{missing: `the connector with ID "linq" gets no events without this field: send it`}, failure.ExceptionFields(), missing)
	}
}

// A put with neither field names both, so each is refused on its own and not only when the
// other is sent.
func TestAPutWithNeitherProviderAppFieldNamesBoth(t *testing.T) {
	raw, err := fs.ReadFile(providers.FS, "linq.yaml")
	require.NoError(t, err)
	manifest, err := core.ParseManifest(raw)
	require.NoError(t, err)

	failure, ok := errors.AsType[APIError](checkOAuthClient(manifest, ConnectorOAuthClientRequest{}))

	require.True(t, ok)
	require.Equal(t, map[string]string{
		"provider_app_id": `the connector with ID "linq" gets no events without this field: send it`,
		"signing_secret":  `the connector with ID "linq" gets no events without this field: send it`,
	}, failure.ExceptionFields())
}

// Only the operator's registration on a channel signed with the provider app's secret counts as
// the app's own. dcr lets a user sign in without a client, and a channel signed with the
// operator's secret gives every app the environment's client.
func TestTheOperatorsClientIsTheAppsOwnOnlyOnAChannelSignedByTheProviderApp(t *testing.T) {
	channel := func(secret core.SecretSource) *core.ChannelRule {
		rule := &core.ChannelRule{Messages: core.MessageRule{Text: "$.text"}}
		rule.Verifier.Secret = secret
		return rule
	}
	manifest := func(secret core.SecretSource, registration ...core.ClientRegistrationMethod) core.Manifest {
		return core.Manifest{Schemes: []string{"oauth2_code"}, Channel: channel(secret),
			Client: core.ClientPolicy{Registration: registration}}
	}

	require.True(t, usesOwnClient(manifest(core.SecretProviderApp, core.ClientOperator, core.ClientCustomer)))
	require.False(t, usesOwnClient(manifest(core.SecretProviderApp, core.ClientCustomer, core.ClientDCR)),
		"dcr lets a user sign in without the app's client")
	require.False(t, usesOwnClient(manifest(core.SecretOperator, core.ClientOperator, core.ClientCustomer)),
		"the operator's secret: every app gets the environment's client")
}

// The environment's client goes to every app only for a connector with no channel or a channel
// on the operator's secret. A channel on any other secret, such as one added later, gets none
// until someone decides it should.
func TestTheEnvironmentsClientGoesOnlyToAConnectorWithNoChannelOrTheOperatorsChannel(t *testing.T) {
	environment := map[string]string{
		"SLACK_BOT_MCP_CLIENT_ID": "streams-bot", "SLACK_BOT_MCP_CLIENT_SECRET": "bot-secret",
		"SLACK_MCP_CLIENT_ID": "streams-slack", "SLACK_MCP_CLIENT_SECRET": "slack-secret",
		"GITHUB_MCP_CLIENT_ID": "operators", "GITHUB_MCP_CLIENT_SECRET": "operators-secret",
	}
	lookup := ConnectorClients(nil, nil, nil, func(name string) string { return environment[name] })
	resolved := func(id string, secret core.SecretSource) core.ResolvedManifest {
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		manifest, err := core.ParseManifest(raw)
		require.NoError(t, err)
		channel := manifest.Channel
		if channel != nil && secret != "" {
			changed := *channel
			changed.Verifier.Secret = secret
			channel = &changed
		}
		return core.ResolvedManifest{ConnectorID: id, Builtin: true, Client: manifest.Client, Channel: channel}
	}
	offered := func(manifest core.ResolvedManifest) bool {
		_, found, err := lookup(context.Background(), core.ConnectionRef{CustomerID: "app"}, manifest, core.ClientOperator)
		require.NoError(t, err)
		return found
	}

	require.True(t, offered(resolved("github", "")), "no channel")
	require.True(t, offered(resolved("slack", "")), "a channel on the operator's secret")
	require.False(t, offered(resolved("slack_bot", "")), "a channel on the provider app's secret")
	require.False(t, offered(resolved("slack_bot", core.SecretSource("customer_app"))), "a secret source nobody decided on")
}
