//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"gopkg.in/yaml.v3"
)

// ConnectorsSuite is about the connector catalog: the built-ins, an app's own custom MCP
// connectors, and what of a manifest a caller is shown.
type ConnectorsSuite struct {
	RouterSuite
}

func TestConnectorsSuite(t *testing.T) {
	runSuite(t, new(ConnectorsSuite))
}

// SetupSuite registers the scheme the built-ins name, none and the http source, for a
// connection to an http connector, and seeds the built-ins as a router start does. Seeding is
// idempotent, so suites running beside this one see the same rows.
func (s *ConnectorsSuite) SetupSuite() {
	s.connectors = core.Registry{Schemes: map[string]core.Scheme{
		"oauth2_code":               namedScheme("oauth2_code"),
		"oauth2_client_credentials": namedScheme("oauth2_client_credentials"),
		"api_key":                   namedScheme("api_key"),
		none.Name:                   none.New(),
	}, ToolSources: map[string]core.ToolSource{httpsource.Kind: httpsource.New()}}
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

// SetupTest gives every test an app of its own, so a list holds the built-ins and only what
// the test made.
func (s *ConnectorsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ConnectorsSuite) TestABuiltInShowsItsSchemesInputsScopesAndClientRegistrations() {
	slack := s.get("slack")

	s.False(slack.Custom)
	s.Equal("Slack", slack.Name)
	s.GreaterOrEqual(slack.Revision, 1)
	s.Equal([]string{"oauth2_code"}, slack.Schemes)
	s.Empty(slack.Inputs, "Slack is connected with nothing but a consent")
	s.Contains(slack.Scopes, "chat:write")
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, slack.Client.Registration)
	s.Equal(ConnectorClientAuthMethod("client_secret_post"), slack.Client.AuthMethod)
}

func (s *ConnectorsSuite) TestOperatorRegistrationReflectsWhatTheDeploymentOffers() {
	previous := s.router.operatorClients
	s.T().Cleanup(func() { s.router.operatorClients = previous })
	env := map[string]string{
		"GITHUB_MCP_CLIENT_ID":    "gh-client",
		"HUBSPOT_MCP_CLIENT_ID":   "hubspot-client",
		"SLACK_BOT_MCP_CLIENT_ID": "bot-client",
	}
	s.router.operatorClients = ConnectorOperatorClientOffered(func(key string) string { return env[key] })

	s.Equal([]ConnectorClientRegistrationMethod{"operator", "customer"}, s.get("github").Client.Registration)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, s.get("hubspot").Client.Registration)
	s.Equal([]ConnectorClientRegistrationMethod{"customer", "managed"}, s.get("slack_bot").Client.Registration)

	listed := map[string][]ConnectorClientRegistrationMethod{}
	for _, item := range s.list("").Items {
		listed[item.ID] = item.Client.Registration
	}
	s.Equal([]ConnectorClientRegistrationMethod{"operator", "customer"}, listed["github"])
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, listed["hubspot"])
	s.Equal([]ConnectorClientRegistrationMethod{"customer", "managed"}, listed["slack_bot"])
}

// TestOnlyAConnectorThatReadsMessagesIsAChannel (AI-1053): the manifest's channel block with
// messages makes slack_bot one, in a read and in the list; Slack, whose block reads only
// signals, and a custom MCP connector are not.
func (s *ConnectorsSuite) TestOnlyAConnectorThatReadsMessagesIsAChannel() {
	s.True(s.get("slack_bot").Channel)
	s.False(s.get("slack").Channel)
	listed := map[string]bool{}
	for _, item := range s.list("").Items {
		listed[item.ID] = item.Channel
	}
	s.True(listed["slack_bot"])
	s.False(listed["slack"])
}

// TestGitHubShowsWhatASandboxGetsForItsAPI: github's sandbox block (revision 9, kept by 10 to
// 12), in a read and in the list, is what code in a sandbox reads (env) and where its token may go
// (hosts). Revision 11's LFS download host gets no token, so it is not shown.
func (s *ConnectorsSuite) TestGitHubShowsWhatASandboxGetsForItsAPI() {
	want := &ConnectorSandbox{Env: "GITHUB_TOKEN", Hosts: []string{"api.github.com", "uploads.github.com", "github.com"}}
	github := s.get("github")
	s.Equal(12, github.Revision)
	s.Equal(want, github.Sandbox)
	for _, item := range s.list("").Items {
		if item.ID == "github" {
			s.Equal(want, item.Sandbox)
		}
	}
}

// TestNoOtherConnectorShowsASandbox is the control: on the base, b7187f62, no connector in the
// list, built-in or custom, was answered with a sandbox key (pr-w13-man/author-1.md, «Control
// probe»). On 8e132bd37 only github.yaml has a sandbox block; google_drive.yaml adds the second
// and linear_app.yaml (revision 2, AI-2082) the third, bigquery.yaml (revision 4, AI-2114) the
// fourth, each asserted exactly below.
func (s *ConnectorsSuite) TestNoOtherConnectorShowsASandbox() {
	s.create(s.customConnector(s.customID()))
	var items []map[string]any
	s.walkList(s.serverClient, "", func(raw []byte) {
		var page struct {
			Items []map[string]any `json:"items"`
		}
		s.Require().NoError(json.Unmarshal(raw, &page))
		items = append(items, page.Items...)
	})
	s.Require().Greater(len(items), 20)
	seen := map[string]bool{}
	for _, item := range items {
		id, _ := item["id"].(string)
		seen[id] = true
		if item["id"] == "google_drive" {
			s.Equal(map[string]any{"env": "GOOGLE_DRIVE_TOKEN", "hosts": []any{"www.googleapis.com"}}, item["sandbox"])
		} else if item["id"] == "linear_app" {
			s.Equal(map[string]any{"env": "LINEAR_ACCESS_TOKEN", "hosts": []any{"api.linear.app", "uploads.linear.app"}}, item["sandbox"])
		} else if item["id"] == "bigquery" {
			s.Equal(map[string]any{"env": "BIGQUERY_TOKEN", "hosts": []any{"bigquery.googleapis.com"}}, item["sandbox"])
		} else if item["id"] == "github" {
			s.Contains(item, "sandbox", item["id"])
		} else {
			s.NotContains(item, "sandbox", item["id"])
		}
	}
	// A connector missing from the list would skip its branch above and pass.
	for _, id := range []string{"github", "google_drive", "linear_app", "bigquery"} {
		s.True(seen[id], "%s is in the list", id)
	}
}

// TestAMovedPluginShowsItsSetupSteps: the steps the removed plugin catalog showed before a
// client was pasted in come with its connector (T58), and a connector whose manifest has none shows none.
func (s *ConnectorsSuite) TestAMovedPluginShowsItsSetupSteps() {
	calendar := s.get("google_calendar")
	calcom := s.get("calcom")

	s.Require().NotNil(calendar.Setup)
	s.Equal("https://console.cloud.google.com/auth/clients", calendar.Setup.URL)
	s.Len(calendar.Setup.Steps, 5)
	s.Equal("Enable the API", calendar.Setup.Steps[0].Title)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, calendar.Client.Registration)
	s.Nil(calcom.Setup)
}

// TestWhatsAppShowsItsFieldsLabelsAndSetupSteps (AI-2915): whatsapp.yaml revision 7 names its
// two inputs and its Meta app's two fields, and gives the six steps a person takes at Meta; its
// channel is verified with the Meta app's App Secret and Meta checks the URL with the app id as
// the Verify token. This suite's router has no ROUTER_PUBLIC_URL, so no events URL is shown.
func (s *ConnectorsSuite) TestWhatsAppShowsItsFieldsLabelsAndSetupSteps() {
	whatsapp := s.get("whatsapp")

	s.Equal(12, whatsapp.Revision)
	s.Require().Len(whatsapp.Inputs, 2)
	s.Equal("phone_number_id", whatsapp.Inputs[0].Name)
	s.Equal("Phone number ID", whatsapp.Inputs[0].Label)
	s.Contains(whatsapp.Inputs[0].Description, "WhatsApp > API Setup")
	s.False(whatsapp.Inputs[0].Optional)
	s.Equal("waba_id", whatsapp.Inputs[1].Name)
	s.Equal("WhatsApp Business Account ID", whatsapp.Inputs[1].Label)
	s.Contains(whatsapp.Inputs[1].Description, "message templates")
	s.Contains(whatsapp.Inputs[1].Description, "Messaging account ID")
	s.True(whatsapp.Inputs[1].Optional)
	s.Require().NotNil(whatsapp.ProviderApp)
	s.True(whatsapp.ProviderApp.VerifyToken)
	s.Empty(whatsapp.ProviderApp.EventsURLPrefix)
	s.Equal("Meta App ID", whatsapp.ProviderApp.IDLabel)
	s.Contains(whatsapp.ProviderApp.IDDescription, "Verify token")
	s.Equal("Meta App Secret", whatsapp.ProviderApp.SecretLabel)
	s.Contains(whatsapp.ProviderApp.SecretDescription, "Meta signs every webhook with it")
	s.Require().NotNil(whatsapp.Setup)
	s.Equal("https://developers.facebook.com/apps", whatsapp.Setup.URL)
	var titles []string
	for _, step := range whatsapp.Setup.Steps {
		titles = append(titles, step.Title)
	}
	s.Equal([]string{"Copy the app's ID and secret", "Point the webhook at the router", "Subscribe to messages",
		"Copy the phone number ID", "Make a system user token", "Connect the number"}, titles)
}

// TestOnlyAConnectorThatReadsTheAppsOwnEventsShowsAProviderApp: only a connector that reads events
// from the app's own provider app shows provider_app, in the list and in a read.
// Only the shipped built-ins are compared, since other suites seed copies of slack.yaml under other ids.
func (s *ConnectorsSuite) TestOnlyAConnectorThatReadsTheAppsOwnEventsShowsAProviderApp() {
	files, err := fs.Glob(providers.FS, "*.yaml")
	s.Require().NoError(err)
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = "https://router.example"
	s.create(s.customConnector(s.customID()))
	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors?limit=200", nil)
	s.Require().Equal(http.StatusOK, status)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(raw, &page))
	shown := map[string]any{}
	for _, item := range page.Items {
		app, ok := item["provider_app"]
		if ok && slices.Contains(files, item["id"].(string)+".yaml") {
			shown[item["id"].(string)] = app
		}
	}
	unnamed := func(id string) map[string]any {
		return map[string]any{"verify_token": false, "events_url_prefix": "https://router.example/v1/connectors/events/" + id + "/"}
	}
	s.Equal(map[string]any{
		"linq": unnamed("linq"), "slack_bot": unnamed("slack_bot"), "telnyx": unnamed("telnyx"),
		"whatsapp": map[string]any{
			"verify_token":      true,
			"events_url_prefix": "https://router.example/v1/connectors/events/whatsapp/",
			"id_label":          "Meta App ID",
			"id_description": "In the App Dashboard, open your app's Basic settings and copy the App ID. " +
				"You also enter it as the Verify token when you set up the webhook.",
			"secret_label": "Meta App Secret",
			"secret_description": "In the App Dashboard, open your app's Basic settings and copy the App Secret. " +
				"Meta signs every webhook with it, so the router can check that a message came from Meta.",
		},
		"slack": map[string]any{
			"verify_token":      false,
			"events_url_prefix": "https://router.example/v1/connectors/events/slack/",
			"id_label":          "Slack App ID",
			"id_description": "In your Slack app's settings, open Basic Information and copy the App ID. " +
				"Save the ID and the Signing Secret here first, since Slack checks the Request URL at once. " +
				"Then open Event Subscriptions, turn events on and set the Request URL to the Events URL shown here once the ID is saved. " +
				"An older dashboard calls it Callback URL. Subscribe to the events app_uninstalled and tokens_revoked.",
			"secret_label": "Slack Signing Secret",
			"secret_description": "In your Slack app's settings, open Basic Information and copy the Signing Secret. " +
				"Slack signs every event with it, so the router can check that an event came from Slack.",
		},
	}, shown)

	for id, app := range shown {
		status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/"+id, nil)
		s.Require().Equal(http.StatusOK, status)
		var one map[string]any
		s.Require().NoError(json.Unmarshal(raw, &one))
		s.Equal(app, one["provider_app"], "the read of %s shows what the list does", id)
	}
	status, raw = s.serverClient.call(http.MethodGet, "/v1/agents/connectors/github", nil)
	s.Require().Equal(http.StatusOK, status)
	s.NotContains(string(raw), "provider_app")
}

// A channel on the operator's secret that no customer can register its own app for reads no
// app's events, so neither its read nor its list item shows provider_app.
func (s *ConnectorsSuite) TestAChannelOnTheOperatorsSecretAloneShowsNoProviderApp() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.T().Context(),
		fstest.MapFS{"events_test_bot.yaml": {Data: []byte(eventsBot)}}))

	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/events_test_bot", nil)
	s.Require().Equal(http.StatusOK, status, string(raw))
	s.NotContains(string(raw), "provider_app")

	status, raw = s.serverClient.call(http.MethodGet, "/v1/agents/connectors?limit=200", nil)
	s.Require().Equal(http.StatusOK, status)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(raw, &page))
	var listed map[string]any
	for _, item := range page.Items {
		if item["id"] == "events_test_bot" {
			listed = item
		}
	}
	s.Require().NotNil(listed, "the list shows the connector")
	s.NotContains(listed, "provider_app")
}

// TestTheEventsURLPrefixIsROUTER_PUBLIC_URLsProviderAppRoute (AI-2915): with ROUTER_PUBLIC_URL
// set, a provider-app channel's events URL is it, the provider app route and the connector's
// id, to which the app's id is appended; a trailing slash on ROUTER_PUBLIC_URL is not doubled.
func (s *ConnectorsSuite) TestTheEventsURLPrefixIsROUTER_PUBLIC_URLsProviderAppRoute() {
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })

	for _, set := range []string{"https://router.example", "https://router.example/"} {
		s.router.publicURL = set
		s.Equal("https://router.example/v1/connectors/events/whatsapp/", s.get("whatsapp").ProviderApp.EventsURLPrefix, set)
		s.Equal("https://router.example/v1/connectors/events/telnyx/", s.get("telnyx").ProviderApp.EventsURLPrefix, set)
		s.Equal("https://router.example/v1/connectors/events/slack/", s.get("slack").ProviderApp.EventsURLPrefix, set)
	}
}

// An app Stream marks internal lists and reads the internal connector with the client and
// setup its staff need.
func (s *ConnectorsSuite) TestAnAppMarkedInternalListsAndReadsTheInternalConnector() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))

	s.Contains(connectorIDs(s.list("").Items), internaltest.ID)
	internal := s.get(internaltest.ID)
	s.Equal([]string{"oauth2_code"}, internal.Schemes)
	s.Equal([]string{"mcp", "openid"}, internal.Scopes)
	s.Equal([]ConnectorClientRegistrationMethod{"customer"}, internal.Client.Registration)
	s.Equal(ConnectorClientAuthMethod("client_secret_basic"), internal.Client.AuthMethod)
	s.Require().NotNil(internal.Setup)
	s.Equal("https://internal.example.com/admin", internal.Setup.URL)
	s.Len(internal.Setup.Steps, 2)
}

// An app not marked internal, whether its settings say nothing or say false, lists every
// built-in an internal app does but the internal connector, and reading that one is a 404.
// Other suites seed and remove built-ins while this one runs, so the lists are compared on the
// built-ins an internal app listed before and after the other app's read.
func (s *ConnectorsSuite) TestAnAppNotMarkedInternalNeitherListsNorReadsTheInternalConnector() {
	internal := s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)})
	s.useApp(internal)
	own := s.seedBuiltIn()

	for _, settings := range []store.AppSettings{{}, {InternalConnectors: new(false)}} {
		s.useApp(internal)
		before := connectorIDs(s.list("").Items)
		s.Require().Contains(before, internaltest.ID)
		app := s.data.createAppAdmitting(settings)
		s.useApp(app)
		listed := s.list("").Items
		s.useApp(internal)
		kept := keptBetween(before, connectorIDs(s.list("").Items))
		s.Require().Contains(kept, own)
		public := slices.DeleteFunc(slices.Clone(kept), func(id string) bool { return id == internaltest.ID })

		s.Equal(public, s.knownTo(kept, listed))
		s.useApp(app)
		status, _ := s.serverClient.failure(http.MethodGet, "/v1/agents/connectors/"+internaltest.ID, nil)
		s.Equal(http.StatusNotFound, status)
	}
}

// unknownInternalID is an id no connector has. The answer for it is compared with the answer for
// the internal connector's id.
const unknownInternalID = "internal_nothing_here"

// An app not marked internal is told there is no such connector when it connects the internal
// one, as for an id nobody has, and nothing is stored.
func (s *ConnectorsSuite) TestAnAppNotMarkedInternalCannotConnectTheInternalConnector() {
	for _, settings := range []store.AppSettings{{}, {InternalConnectors: new(false)}} {
		s.useApp(s.data.createAppAdmitting(settings))

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connections", appOwned(internaltest.ID))
		unknownStatus, unknown := s.serverClient.failure(http.MethodPost, "/v1/agents/connections", appOwned(unknownInternalID))

		s.Equal(http.StatusBadRequest, status)
		s.Equal(unknownStatus, status)
		s.Contains(failure, `the connector with ID "`+internaltest.ID+`" does not exist`)
		s.Equal(strings.ReplaceAll(unknown, unknownInternalID, internaltest.ID), failure, "the answer for an unknown id")
		var stored ConnectionPage
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections?limit=200", nil, &stored))
		s.Empty(stored.Items)
	}
}

func (s *ConnectorsSuite) TestWhatTheRouterReadsToConnectIsNeverShown() {
	// slack.yaml has endpoints, capture and identity rules, a refresh and a rate limit,
	// sources, and client.env naming the operator's variables.
	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/slack", nil)
	s.Require().Equal(http.StatusOK, status)

	var shown map[string]any
	s.Require().NoError(json.Unmarshal(raw, &shown))
	for _, withheld := range []string{
		"endpoints", "vars", "authorize_params", "token_params", "identity", "capture",
		"refresh", "rate_limit", "hooks", "manifest",
		// A custom connector shows its protections; a built-in keeps them with the router.
		"rate_limit_per", "refresh_ttl_seconds", "owner_email", "sensitive", "revoke_on_delete",
	} {
		s.NotContains(shown, withheld)
	}
	// The sources are shown by kind alone (TestAConnectorShowsItsSourceKindAndNoAddress), under both names.
	s.Equal([]any{map[string]any{"kind": "mcp"}}, shown["tool_sources"])
	s.Equal([]any{map[string]any{"kind": "mcp"}}, shown["sources"])
	// The manifest's channel block stays withheld; AI-1053 shows only whether there is one.
	s.IsType(false, shown["channel"])
	client, ok := shown["client"].(map[string]any)
	s.Require().True(ok, string(raw))
	s.NotContains(client, "env")
	for _, value := range []string{"SLACK", "mcp.slack.com", "slack.com/api", "$.team.id"} {
		s.NotContains(string(raw), value)
	}
	// linear.yaml names read_only_tools, which stay with the router too.
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, s.get("linear").ToolSources)
}

func (s *ConnectorsSuite) TestACustomConnectorsEndpointIsNeverShown() {
	created := s.create(s.customConnector(s.customID()))

	for _, path := range []string{"/v1/agents/connectors/" + created.ID, "/v1/agents/connectors"} {
		status, raw := s.serverClient.call(http.MethodGet, path, nil)
		s.Require().Equal(http.StatusOK, status)
		s.NotContains(string(raw), "8.8.8.8", "an MCP URL can carry a secret in its path")
		s.NotContains(string(raw), `"endpoint"`)
	}
}

// The keys of each built-in are fixed, so a new key in the answer fails here until it is added on purpose.
// Without ROUTER_PUBLIC_URL the answer has no redirect URI, so these are the keys of a built-in on such a router.
func (s *ConnectorsSuite) TestABuiltInReadsAsBeforeOnARouterWithoutAPublicURL() {
	keys := []string{"category", "channel", "client", "created_at", "custom", "description", "duration", "id", "inputs",
		"name", "owners", "revision", "schemes", "scopes", "sources", "tool_sources"}
	// slack allows a scope subset from revision 9; linear does not.
	slack := slices.Sorted(slices.Values(append(slices.Clone(keys), "provider_app", "scopes_narrowable")))
	for id, want := range map[string][]string{"slack": slack, "linear": keys, "telnyx": slices.Sorted(slices.Values(append(slices.Clone(keys), "provider_app")))} {
		status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/"+id, nil)
		s.Require().Equal(http.StatusOK, status)
		var shown map[string]any
		s.Require().NoError(json.Unmarshal(raw, &shown))
		s.Equal(want, slices.Sorted(maps.Keys(shown)), id)
	}
	for id, want := range map[string][][]string{"telnyx": {{"name", "pattern"}},
		"salesforce": {{"default", "enum", "name"}, {"default", "description", "enum", "label", "name"}}, "metabase": {{"name", "pattern"}},
		"whatsapp": {{"description", "label", "name", "pattern"}, {"description", "label", "name", "optional", "pattern"}}} {
		status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/"+id, nil)
		s.Require().Equal(http.StatusOK, status)
		var shown struct {
			Inputs []map[string]any `json:"inputs"`
		}
		s.Require().NoError(json.Unmarshal(raw, &shown))
		s.Require().Len(shown.Inputs, len(want), id)
		for i, keys := range want {
			s.Equal(keys, slices.Sorted(maps.Keys(shown.Inputs[i])), id)
		}
	}
}

// TestTheSpecDoesNotRequireToolSources is about a client generated from the spec reading an
// answer from a router built before tool_sources existed: the field must not be required, or
// that client fails on the answer, while sources, which every build sends, stays required.
func (s *ConnectorsSuite) TestTheSpecDoesNotRequireToolSources() {
	rendered, err := Spec()
	s.Require().NoError(err)
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string       `yaml:"required"`
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	s.Require().NoError(yaml.Unmarshal(rendered, &document))

	connector := document.Components.Schemas["Connector"]
	s.Contains(connector.Properties, "tool_sources")
	s.NotContains(connector.Required, "tool_sources")
	s.Contains(connector.Required, "sources")
}

func (s *ConnectorsSuite) TestACustomMCPConnectorIsStoredAndReadBack() {
	id := s.customID()
	sent := s.customConnector(id)
	sent["category"] = "  CRM  "
	sent["scopes"] = []string{"crm.read", "crm.write"}
	sent["client"] = map[string]any{"registration": []string{"dcr", "customer"}, "auth_method": "client_secret_basic"}

	created := s.create(sent)
	s.Equal(id, created.ID)
	s.Equal(1, created.Revision)
	s.True(created.Custom)
	s.Equal("CRM", created.Category, "trimmed")
	s.Equal([]string{"oauth2_code"}, created.Schemes)
	s.Equal([]string{"crm.read", "crm.write"}, created.Scopes)
	s.Equal([]ConnectorClientRegistrationMethod{"dcr", "customer"}, created.Client.Registration)
	s.Equal(ConnectorClientAuthMethod("client_secret_basic"), created.Client.AuthMethod)

	s.Equal(created, s.get(id), "the answer to the create is the stored row")
}

// A custom connector is stored with its tool sources under sources, the key a router from before the rename reads, so
// an older pod in a rolling deploy, or a rollback, still finds its tools. A row stored with tool_sources reads the same,
// and sending the connector again stores no new revision, since it still says the same.
func (s *ConnectorsSuite) TestACustomConnectorIsStoredUnderTheKeySourcesThatOlderRoutersRead() {
	id := s.customID()
	s.create(s.customConnector(id))
	stored := func() string {
		var stored string
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			`SELECT manifest::text FROM connector_definitions WHERE customer_id = ? AND id = ?`, s.customerID(), id).Scan(&stored))
		return stored
	}
	s.Require().Contains(stored(), `"sources": [{"kind": "mcp", "endpoint": "mcp"}]`)
	s.Require().NotContains(stored(), "tool_sources")

	_, err := s.store.GlobalDB().ExecContext(context.Background(), `
UPDATE connector_definitions SET manifest = manifest - 'sources' || jsonb_build_object('tool_sources', manifest->'sources')
WHERE customer_id = ? AND id = ?`, s.customerID(), id)
	s.Require().NoError(err)
	s.Require().Contains(stored(), `"tool_sources": [{"kind": "mcp", "endpoint": "mcp"}]`)
	read := s.get(id)
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, read.ToolSources)
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, read.Sources)

	again := s.create(s.customConnector(id))
	s.Equal(1, again.Revision, "the stored revision says the same")
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, again.ToolSources)
}

func (s *ConnectorsSuite) TestAnIdThatWouldShadowABuiltInIsRefused() {
	before := s.get("slack")

	status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", s.customConnector("slack"))

	s.Equal(http.StatusBadRequest, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(raw, &answered), "the error envelope: %s", raw)
	s.Contains(answered.Error.Message, "custom_")
	s.Equal(ErrorTypeInvalidRequest, answered.Error.Type)
	s.Equal(before, s.get("slack"), "the built-in is untouched")
}

func (s *ConnectorsSuite) TestAnEndpointOnAPrivateNetworkIsRefused() {
	for _, endpoint := range []string{
		"https://127.0.0.1/mcp",       // loopback
		"https://10.0.0.7/mcp",        // private-use, RFC 1918
		"https://169.254.169.254/mcp", // link-local, where cloud metadata servers answer
		"https://[::1]/mcp",           // IPv6 loopback
	} {
		sent := s.customConnector(s.customID())
		sent["endpoint"] = endpoint

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
		s.Equal(http.StatusBadRequest, status, endpoint)
		s.Contains(failure, "endpoint", endpoint)
	}
}

// TestAnEndpointThatDoesNotResolveIsRefusedLikeAPrivateOne: the answers differ only in the host,
// which the caller sent.
func (s *ConnectorsSuite) TestAnEndpointThatDoesNotResolveIsRefusedLikeAPrivateOne() {
	answers := map[string]bool{}
	for endpoint, host := range map[string]string{
		"https://router-probe.invalid/mcp": "router-probe.invalid", // .invalid never resolves, RFC 6761 section 6.4
		"https://localhost/mcp":            "localhost",            // a name that resolves to loopback
	} {
		sent := s.customConnector(s.customID())
		sent["endpoint"] = endpoint

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
		s.Equal(http.StatusBadRequest, status, endpoint)
		answers[strings.Replace(failure, `"`+host+`"`, `"<host>"`, 1)] = true
	}
	s.Len(answers, 1, "a caller cannot tell which names the router's resolver knows: %v", answers)
}

func (s *ConnectorsSuite) TestAnEndpointThatIsNotPlainHTTPSIsRefused() {
	for _, endpoint := range []string{
		"http://8.8.8.8/mcp",
		"https://8.8.8.8/mcp?token=secret",
		"https://user:secret@8.8.8.8/mcp",
		"https://8.8.8.8/{tenant}/mcp",
	} {
		sent := s.customConnector(s.customID())
		sent["endpoint"] = endpoint

		status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
		s.Equal(http.StatusBadRequest, status, endpoint)
	}
}

func (s *ConnectorsSuite) TestASchemeThisDeploymentDoesNotHaveIsRefused() {
	sent := s.customConnector(s.customID())
	sent["schemes"] = []string{"aws_sigv4"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "aws_sigv4")
}

func (s *ConnectorsSuite) TestAnOperatorClientIsRefusedForACustomConnector() {
	sent := s.customConnector(s.customID())
	sent["client"] = map[string]any{"registration": []string{"operator"}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "operator")
}

func (s *ConnectorsSuite) TestAnOperatorClientListedAfterAnotherIsRefusedForACustomConnector() {
	sent := s.customConnector(s.customID())
	sent["client"] = map[string]any{"registration": []string{"customer", "operator"}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "operator")
}

func (s *ConnectorsSuite) TestAnOAuthConnectorWithoutClientRegistrationsIsRefused() {
	sent := s.customConnector(s.customID())
	delete(sent, "client")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "client.registration")
}

func (s *ConnectorsSuite) TestClientCredentialsIsRefusedForACustomConnectorAndAnotherSchemeIsNot() {
	refused := s.customConnector(s.customID())
	refused["schemes"] = []string{"oauth2_client_credentials"}
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", refused)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(`schemes must not contain "oauth2_client_credentials" for a custom connector`, failure)

	beside := s.customConnector(s.customID())
	beside["schemes"] = []string{"api_key", "oauth2_client_credentials"}
	status, _ = s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", beside)
	s.Equal(http.StatusBadRequest, status, "listed beside another scheme")

	first := s.customConnector(s.customID())
	first["schemes"] = []string{"oauth2_client_credentials", "api_key"}
	status, _ = s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", first)
	s.Equal(http.StatusBadRequest, status, "listed first, before another scheme")

	allowed := s.customConnector(s.customID())
	allowed["schemes"] = []string{"api_key"}
	delete(allowed, "client")
	s.Equal([]string{"api_key"}, s.create(allowed).Schemes)
}

func (s *ConnectorsSuite) TestARepeatedScopeOrClientRegistrationIsRefused() {
	for name, change := range map[string]func(map[string]any){
		"scope":  func(sent map[string]any) { sent["scopes"] = []string{"crm.read", "crm.read"} },
		"source": func(sent map[string]any) { sent["client"] = map[string]any{"registration": []string{"dcr", "dcr"}} },
	} {
		sent := s.customConnector(s.customID())
		change(sent)

		status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
		s.Equal(http.StatusBadRequest, status, name)
	}
}

func (s *ConnectorsSuite) TestAFieldTheRequestDoesNotHaveIsRefused() {
	for field, value := range map[string]any{
		"hooks":     map[string]string{"before_complete": "shopify.callback_hmac"},
		"endpoints": map[string]string{"token": "https://8.8.8.8/token"},
	} {
		sent := s.customConnector(s.customID())
		sent[field] = value

		status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
		s.Equal(http.StatusBadRequest, status, field)
	}
	sent := s.customConnector(s.customID())
	sent["client"] = map[string]any{"registration": []string{"dcr"}, "env": "SLACK"}
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)
	s.Equal(http.StatusBadRequest, status, "client.env")
}

func (s *ConnectorsSuite) TestAScopeThatIsNotAnRFC6749ScopeTokenIsRefused() {
	sent := s.customConnector(s.customID())
	sent["scopes"] = []string{"read write"}

	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

	s.Equal(http.StatusBadRequest, status)
}

func (s *ConnectorsSuite) TestSendingTheSameConnectorAgainChangesNothingAndAChangeIsTheNextRevision() {
	id := s.customID()
	s.Equal(1, s.create(s.customConnector(id)).Revision)
	s.Equal(1, s.create(s.customConnector(id)).Revision, "the same definition again")

	changed := s.customConnector(id)
	changed["name"] = "Renamed"
	s.Equal(2, s.create(changed).Revision)
	s.Equal("Renamed", s.get(id).Name)
}

// AI-3663: the hash a sync sends is on the revision it stores, or on the newest when that
// already says the same, and on every read of the connector.
func (s *ConnectorsSuite) TestASyncedConnectorShowsItsHashOnEveryRead() {
	id := s.customID()
	created := s.create(s.synced(s.customConnector(id), "hash-one"))
	s.Equal("hash-one", created.SyncHash)

	s.Equal("hash-one", s.get(id).SyncHash)
	listed := s.list(id).Items
	s.Require().Len(listed, 1)
	s.Equal("hash-one", listed[0].SyncHash)
}

func (s *ConnectorsSuite) TestSyncingTheSameFileAgainAddsNoRevision() {
	id := s.customID()
	created := s.create(s.synced(s.customConnector(id), "hash-one"))

	again := s.create(s.synced(s.customConnector(id), "hash-one"))

	s.Equal(created, again, "the revision already stored, as it was")
}

func (s *ConnectorsSuite) TestTheSameDefinitionUnderAnotherHashRecordsTheHashOnTheSameRevision() {
	id := s.customID()
	s.create(s.synced(s.customConnector(id), "hash-one"))

	rehashed := s.create(s.synced(s.customConnector(id), "hash-two"))

	s.Equal(1, rehashed.Revision)
	s.Equal("hash-two", s.get(id).SyncHash, "so the next sync of the same file finds it unchanged")
}

// A client that copies the read connector into a create, edits it and keeps the hash the read
// carried writes a revision no sync wrote.
func (s *ConnectorsSuite) TestAnEditCarryingTheReadHashClearsIt() {
	id := s.customID()
	s.create(s.synced(s.customConnector(id), "hash-one"))
	edited := s.synced(s.customConnector(id), s.get(id).SyncHash)
	edited["name"] = "Renamed"

	revised := s.create(edited)

	s.Equal(2, revised.Revision)
	s.Empty(revised.SyncHash)
	s.Empty(s.get(id).SyncHash)
}

// A dashboard or API create sends no hash, so the next sync of the file sees a hash it did not
// write, whether the definition changed or not.
func (s *ConnectorsSuite) TestACreateThatIsNoSyncClearsTheHash() {
	id := s.customID()
	s.create(s.synced(s.customConnector(id), "hash-one"))

	same := s.create(s.customConnector(id))
	s.Equal(1, same.Revision)
	s.Empty(same.SyncHash)
	s.Empty(s.get(id).SyncHash)

	s.create(s.synced(s.customConnector(id), "hash-one"))
	changed := s.customConnector(id)
	changed["name"] = "Renamed"
	edited := s.create(changed)
	s.Equal(2, edited.Revision)
	s.Empty(s.get(id).SyncHash)

	resynced := s.create(s.synced(s.customConnector(id), "hash-one"))
	s.Equal(3, resynced.Revision, "the file differs from the edit, so it is the next revision")
	s.Equal("hash-one", s.get(id).SyncHash)
}

// The base's behaviour, checked on 89e9e0c5c: no answer names a sync hash, on a built-in or
// on a connector created without one.
func (s *ConnectorsSuite) TestAConnectorNoSyncWroteShowsNoHash() {
	id := s.customID()
	var created map[string]any
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodPost, "/v1/agents/connectors", s.customConnector(id), &created))
	s.NotContains(created, "sync_hash")
	for _, read := range []string{id, "github"} {
		var answered map[string]any
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+read, nil, &answered))
		s.NotContains(answered, "sync_hash", read)
	}
}

func (s *ConnectorsSuite) TestASyncHashThatIsNotPrintableASCIIOrTooLongIsRefused() {
	longest := strings.Repeat("f", 128)
	s.Equal(longest, s.create(s.synced(s.customConnector(s.customID()), longest)).SyncHash)
	for name, hash := range map[string]string{
		"a space":      "hash one",
		"a NUL":        "hash\x00",
		"a non-ASCII":  "hashé",
		"129 of them":  strings.Repeat("f", 129),
		"a line break": "hash\n",
	} {
		s.Run(name, func() {
			status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors",
				s.synced(s.customConnector(s.customID()), hash))
			s.Equal(http.StatusBadRequest, status)
		})
	}
}

// AI-3831: a checked sync is refused over a newest revision no sync wrote that says something
// else, whether an edit outside sync cleared the hash or the connector was never synced.
func (s *ConnectorsSuite) TestACheckedSyncOverADefinitionNoSyncWroteIsRefused() {
	for name, edited := range map[string]bool{"edited after a sync": true, "never synced": false} {
		s.Run(name, func() {
			id := s.customID()
			if edited {
				s.create(s.synced(s.customConnector(id), "hash-one"))
			}
			renamed := s.customConnector(id)
			renamed["name"] = "Renamed"
			stored := s.create(renamed)

			s.assertRefusedAsUnsynced(s.serverClient, http.MethodPost, "/v1/agents/connectors",
				s.checked(s.customConnector(id), "hash-two"))

			s.Equal(stored, s.get(id), "a refused sync writes nothing")
		})
	}
}

// A dashboard save of the definition the file already holds loses nothing, so the checked sync
// goes through and records its hash on that revision, as one without the check does.
func (s *ConnectorsSuite) TestACheckedSyncOfWhatTheNewestRevisionAlreadySaysIsNotRefused() {
	id := s.customID()
	s.create(s.customConnector(id))

	synced := s.create(s.checked(s.customConnector(id), "hash-one"))

	s.Equal(1, synced.Revision)
	s.Equal("hash-one", s.get(id).SyncHash)
}

func (s *ConnectorsSuite) TestACheckedSyncOverASyncedDefinitionStoresTheNextRevision() {
	id := s.customID()
	s.Equal(1, s.create(s.checked(s.customConnector(id), "hash-one")).Revision,
		"a first create has nothing stored to write over")
	renamed := s.checked(s.customConnector(id), "hash-two")
	renamed["name"] = "Renamed"

	revised := s.create(renamed)

	s.Equal(2, revised.Revision)
	s.Equal("hash-two", s.get(id).SyncHash)
}

// Another app's definition of the same custom id, edited outside sync, refuses only that app's
// sync.
func (s *ConnectorsSuite) TestAnotherAppsEditOutsideSyncRefusesOnlyItsOwnCheckedSync() {
	id := s.customID()
	stranger := s.data.backendOfAnotherApp()
	renamed := s.customConnector(id)
	renamed["name"] = "Renamed"
	s.Require().Equal(http.StatusOK, stranger.do(http.MethodPost, "/v1/agents/connectors", renamed, nil))
	s.create(s.synced(s.customConnector(id), "hash-ours"))

	s.Equal(2, s.create(s.checked(renamed, "hash-two")).Revision)
	s.assertRefusedAsUnsynced(stranger, http.MethodPost, "/v1/agents/connectors",
		s.checked(s.customConnector(id), "hash-theirs"))
}

// checked is body as a sync that asks to be told of an edit outside sync sends it, with hash.
func (s *ConnectorsSuite) checked(body map[string]any, hash string) map[string]any {
	body["check_changes"] = true
	return s.synced(body, hash)
}

// synced is body as a sync sends it, with hash.
func (s *ConnectorsSuite) synced(body map[string]any, hash string) map[string]any {
	body["sync_hash"] = hash
	return body
}

func (s *ConnectorsSuite) TestAnotherAppsCustomConnectorIsNeitherListedNorRead() {
	id := s.customID()
	s.create(s.customConnector(id))
	stranger := s.data.backendOfAnotherApp()

	theirs := s.listAs(stranger, "")
	s.NotContains(connectorIDs(theirs.Items), id)
	s.Contains(connectorIDs(theirs.Items), "slack", "the built-ins are everybody's")
	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil)
	})
}

func (s *ConnectorsSuite) TestAnotherAppMayUseTheSameCustomIdWithoutTouchingThisOne() {
	id := s.customID()
	s.create(s.customConnector(id))

	theirs := s.customConnector(id)
	theirs["name"] = "Theirs"
	var created Connector
	s.Require().Equal(http.StatusOK,
		s.data.backendOfAnotherApp().do(http.MethodPost, "/v1/agents/connectors", theirs, &created))
	s.Equal(1, created.Revision)

	s.Equal("Our CRM", s.get(id).Name)
	s.Equal(1, s.get(id).Revision)
}

// Another app syncing the same custom id and definition, under its own hash and then under
// none, records each on its own revision only.
func (s *ConnectorsSuite) TestAnotherAppsSyncOfTheSameCustomIdLeavesThisOnesHash() {
	id := s.customID()
	s.create(s.synced(s.customConnector(id), "hash-ours"))
	stranger := s.data.backendOfAnotherApp()

	var theirs, cleared Connector
	s.Require().Equal(http.StatusOK, stranger.do(http.MethodPost, "/v1/agents/connectors",
		s.synced(s.customConnector(id), "hash-theirs"), &theirs))
	s.Require().Equal(http.StatusOK, stranger.do(http.MethodPost, "/v1/agents/connectors",
		s.customConnector(id), &cleared))

	s.Equal("hash-theirs", theirs.SyncHash)
	s.Empty(cleared.SyncHash)
	ours := s.get(id)
	s.Equal("hash-ours", ours.SyncHash)
	s.Equal(1, ours.Revision)
}

func (s *ConnectorsSuite) TestTheListIsTheBuiltInsThenTheAppsOwnEachById() {
	second, first := "custom_b"+s.suffix(), "custom_a"+s.suffix()
	s.create(s.customConnector(second))
	s.create(s.customConnector(first))

	listed := s.list("")
	custom := slices.IndexFunc(listed.Items, func(d Connector) bool { return d.Custom })
	s.Require().Positive(custom, "the built-ins come first")
	builtIns := connectorIDs(listed.Items[:custom])
	s.True(slices.IsSorted(builtIns), "%v", builtIns)
	s.Contains(builtIns, "linear")
	s.Contains(builtIns, "slack")
	s.Equal([]string{first, second}, connectorIDs(listed.Items[custom:]))
}

// Other suites seed and remove built-ins while this one runs, so the walk is compared only on the ids the
// whole list holds before and after the walk. The walk must list each of those once, in order. The test seeds
// one built-in itself after the first page, so it does not need another suite to.
func (s *ConnectorsSuite) TestPagingWalksTheWholeListWithoutRepeatingOrSkipping() {
	for range 3 {
		s.create(s.customConnector(s.customID()))
	}
	whole := connectorIDs(s.list("").Items)

	var walked []Connector
	cursor := ""
	for pages := 0; ; pages++ {
		s.Require().Less(pages, len(whole), "paging does not end")
		var listed ConnectorPage
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
			"/v1/agents/connectors?limit=2&cursor="+url.QueryEscape(cursor), nil, &listed))
		s.LessOrEqual(len(listed.Items), 2)
		walked = append(walked, listed.Items...)
		if pages == 0 {
			s.seedBuiltIn()
		}
		if !listed.HasMore {
			s.Nil(listed.NextCursor)
			break
		}
		s.Require().NotNil(listed.NextCursor)
		cursor = *listed.NextCursor
	}
	kept := keptBetween(whole, connectorIDs(s.list("").Items))
	s.Require().Contains(kept, "slack")
	s.Equal(kept, s.knownTo(kept, walked))
}

func (s *ConnectorsSuite) TestACursorThisListDidNotHandOutIsRefused() {
	status, _ := s.serverClient.failure(http.MethodGet, "/v1/agents/connectors?cursor=not-a-cursor", nil)

	s.Equal(http.StatusBadRequest, status)
}

func (s *ConnectorsSuite) TestTheSearchMatchesTheIdNameCategoryOrDescriptionIgnoringCase() {
	id := s.customID()
	sent := s.customConnector(id)
	sent["category"] = "Ticketing"
	sent["description"] = "Reads the helpdesk queue."
	s.create(sent)

	for _, q := range []string{id, "OUR crm", "ticketing", "HELPDESK"} {
		s.Equal([]string{id}, connectorIDs(s.list(q).Items), q)
	}
	s.Contains(connectorIDs(s.list("slack").Items), "slack", "a built-in is searched too")
	s.Empty(s.list("CRM Ticketing").Items, "the end of the name and the start of the category are two fields")
}

func (s *ConnectorsSuite) TestTheSearchReadsTheNewestRevisionOnly() {
	id := s.customID()
	s.create(s.customConnector(id))
	renamed := s.customConnector(id)
	renamed["name"] = "Ledger"
	s.create(renamed)

	s.Empty(s.list("Our CRM").Items, "revision 1 was called that, and is not the connector any more")
	s.Equal([]string{id}, connectorIDs(s.list("ledger").Items))
}

func (s *ConnectorsSuite) TestASearchForAWildcardMatchesOnlyItself() {
	s.create(s.customConnector(s.customID()))

	s.Empty(s.list("%").Items, "nothing has a percent sign in it")
	s.Empty(s.list("Our_CRM").Items, "as a wildcard, _ would match the space in Our CRM")
}

func (s *ConnectorsSuite) TestAnUnknownConnectorIsNotFound() {
	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/connectors/custom_nobody", nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "custom_nobody" does not exist`, failure)
}

func (s *ConnectorsSuite) TestOnlyTheAppsBackendMayListConnectors() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/connectors", nil, nil)
	})
}

func (s *ConnectorsSuite) TestOnlyTheAppsBackendMayReadAConnector() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/connectors/slack", nil, nil)
	})
}

func (s *ConnectorsSuite) TestOnlyTheAppsBackendMayAddAConnector() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/connectors", s.customConnector(s.customID()), nil)
	})
}

func (s *ConnectorsSuite) TestOnlyTheAppsBackendMayDeleteAConnector() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodDelete, "/v1/agents/connectors/"+s.create(s.customConnector(s.customID())).ID, nil, nil)
	})
}

func (s *ConnectorsSuite) TestAnUnknownOrBuiltInConnectorIsNotFoundToDelete() {
	unknown, missing := s.serverClient.failure(http.MethodDelete, "/v1/agents/connectors/custom_nobody", nil)
	builtin, answered := s.serverClient.failure(http.MethodDelete, "/v1/agents/connectors/slack?force=true", nil)

	s.Equal(http.StatusNotFound, unknown)
	s.Equal(http.StatusNotFound, builtin)
	s.Equal(strings.ReplaceAll(missing, "custom_nobody", "slack"), answered, "one answer for both")
	s.Equal("Slack", s.get("slack").Name, "the built-in is untouched")
}

func (s *ConnectorsSuite) TestAnotherAppCannotDeleteTheAppsConnector() {
	id := s.create(s.customConnector(s.customID())).ID

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodDelete, "/v1/agents/connectors/"+id+"?force=true", nil, nil)
	})
	s.Equal(id, s.get(id).ID)
}

func (s *ConnectorsSuite) TestAnUnusedConnectorIsDeletedWithItsOAuthClientAndMayBeCreatedAgain() {
	sent := s.customConnector(s.customID())
	sent["client"] = map[string]any{"registration": []string{"customer"}}
	id := s.create(sent).ID
	sent["name"] = "Our CRM, renamed"
	s.Require().Equal(2, s.create(sent).Revision)
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, "/v1/agents/connectors/"+id+"/oauth-client",
		map[string]any{"client_id": "crm-client", "client_secret": "crm-secret"}, nil))

	s.Equal(http.StatusNoContent, s.deleteConnector(id, false))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
	s.NotContains(connectorIDs(s.list("").Items), id)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id+"/oauth-client", nil, nil),
		"the client and its sealed secret went with it")
	s.Equal(1, s.create(sent).Revision, "created again, it starts over")
}

func (s *ConnectorsSuite) TestAConnectorAConnectionUsesIsRefusedNamingTheConnection() {
	id := s.create(s.customConnector(s.customID())).ID
	var connection Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &connection))

	status, raw := s.serverClient.call(http.MethodDelete, "/v1/agents/connectors/"+id, nil)

	s.Equal(http.StatusConflict, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(raw, &answered), "the error envelope: %s", raw)
	s.Equal(ErrorTypeConflict, answered.Error.Type)
	s.Equal("conflict", answered.Error.Code)
	s.Equal(`the connector with ID "`+id+`" is in use by the connections "`+connection.ID+`": remove them first or set force to true`,
		answered.Error.Message)
	s.Equal(id, s.get(id).ID)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+connection.ID, nil, nil))
}

func (s *ConnectorsSuite) TestAConnectorAConfigBindsIsRefusedNamingTheBinding() {
	id := s.create(s.customConnector(s.customID())).ID
	binding := sessionSlack("crm")
	binding["connector_id"] = id
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}}, &config))

	status, failure := s.serverClient.failure(http.MethodDelete, "/v1/agents/connectors/"+id, nil)

	s.Equal(http.StatusConflict, status)
	s.Equal(`the connector with ID "`+id+`" is in use by the bindings "crm" of the agent config "`+config.Name+`": remove them first or set force to true`, failure)
}

func (s *ConnectorsSuite) TestADeleteOfAConnectorInUseReturnsEveryConnectionAndBinding() {
	id := s.create(s.customConnector(s.customID())).ID
	var connections []apierr.ConnectorUseConnection
	for range usesNamed + 1 {
		var connection Connection
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &connection))
		connections = append(connections, apierr.ConnectorUseConnection{ID: connection.ID})
	}
	binding := sessionSlack("crm")
	binding["connector_id"] = id
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}}, &config))

	status, failure := s.serverClient.failureDetail(http.MethodDelete, "/v1/agents/connectors/"+id, nil)

	s.Equal(http.StatusConflict, status)
	s.Equal("conflict", failure.Code)
	s.Contains(failure.Message, ` and 1 more and by the bindings "crm" of the agent config "`+config.Name+`"`)
	s.Require().NotNil(failure.Context)
	s.Require().NotNil(failure.Context.Uses)
	s.ElementsMatch(connections, failure.Context.Uses.Connections)
	s.Equal([]apierr.ConnectorUseBinding{{ConfigName: config.Name, Binding: "crm"}}, failure.Context.Uses.Bindings)
}

func (s *ConnectorsSuite) TestARefusalNamesTenUsersOfEachKindAndCountsTheRest() {
	id := s.create(s.customConnector(s.customID())).ID
	var ids []string
	for range usesNamed + 2 {
		var connection Connection
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &connection))
		ids = append(ids, fmt.Sprintf("%q", connection.ID))
	}
	var bound []string
	for i := range usesNamed + 2 {
		binding := sessionSlack(fmt.Sprintf("crm%02d", i))
		binding["connector_id"] = id
		var config AgentConfig
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": fmt.Sprintf("support-%02d-%s", i, s.suffix()), "connectors": []map[string]any{binding}}, &config))
		bound = append(bound, fmt.Sprintf("\"crm%02d\" of the agent config %q", i, config.Name))
	}

	status, failure := s.serverClient.failure(http.MethodDelete, "/v1/agents/connectors/"+id, nil)

	s.Equal(http.StatusConflict, status)
	s.Equal(`the connector with ID "`+id+`" is in use by the connections `+strings.Join(ids[:usesNamed], ", ")+
		" and 2 more and by the bindings "+strings.Join(bound[:usesNamed], ", ")+
		" and 2 more: remove them first or set force to true", failure)
}

func (s *ConnectorsSuite) TestAForcedDeleteDeletesTheConnectionsAndLeavesTheBindings() {
	id := s.create(s.customConnector(s.customID())).ID
	var connection Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &connection))
	binding := sessionSlack("crm")
	binding["connector_id"] = id
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}}, &config))

	s.Equal(http.StatusNoContent, s.deleteConnector(id, true))

	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+connection.ID, nil, nil))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+config.Id, nil, &read))
	s.Require().Len(value(read.Connectors), 1, "left in place, as a forced connection delete leaves its binding")
	s.Equal(id, value(read.Connectors)[0].ConnectorId)
}

// TestAGetNamesTheConfigsThatBindTheConnector: a forced delete leaves the bindings in place, so a
// get names them first, for a client to say what the delete leaves bound. The list does not.
func (s *ConnectorsSuite) TestAGetNamesTheConfigsThatBindTheConnector() {
	id := s.create(s.customConnector(s.customID())).ID
	binding := sessionSlack("crm")
	binding["connector_id"] = id
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}}, &config))

	read := s.get(id)

	s.Equal([]ConnectorBindingUse{{ConfigId: config.Id, ConfigName: config.Name, Name: "crm"}}, value(read.BoundBy))
	listed := s.list(id)
	s.Require().Len(listed.Items, 1)
	s.Nil(listed.Items[0].BoundBy)
}

// TestAGetNamesNoConfigOfAnotherApp: a built-in is the same connector in every app, and another
// app's config that binds it is not this app's to see.
func (s *ConnectorsSuite) TestAGetNamesNoConfigOfAnotherApp() {
	stranger := s.data.backendOfAnotherApp()
	s.Require().Equal(http.StatusCreated, stranger.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{sessionSlack("inbox")}}, nil))

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/slack", nil)

	s.Require().Equal(http.StatusOK, status, string(body))
	var shown map[string]json.RawMessage
	s.Require().NoError(json.Unmarshal(body, &shown))
	s.NotContains(shown, "bound_by")
	var theirs Connector
	s.Require().Equal(http.StatusOK, stranger.do(http.MethodGet, "/v1/agents/connectors/slack", nil, &theirs))
	s.Require().NotNil(theirs.BoundBy, "the control: the other app sees its own binding")
	s.Len(*theirs.BoundBy, 1)
}

// TestAGetOfAConnectorNoConfigBindsHasNoBoundBy: the key is left out, and an unbound connector
// is shown as before.
func (s *ConnectorsSuite) TestAGetOfAConnectorNoConfigBindsHasNoBoundBy() {
	id := s.create(s.customConnector(s.customID())).ID
	binding := sessionSlack("crm")
	binding["connector_id"] = id
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}}, &config))
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+config.Id, nil, nil))

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/"+id, nil)

	s.Require().Equal(http.StatusOK, status)
	var shown map[string]json.RawMessage
	s.Require().NoError(json.Unmarshal(body, &shown))
	s.NotContains(shown, "bound_by")
}

// TestAConnectionToAConnectorDeletedMeanwhileIsRefusedAsUnknown: the create read the connector
// before the delete committed and stores the connection after, so the store finds it gone.
func (s *ConnectorsSuite) TestAConnectionToAConnectorDeletedMeanwhileIsRefusedAsUnknown() {
	id := s.create(s.customConnector(s.customID())).ID

	status, failure := s.duringADeleteOf(id, func() (int, string) {
		return s.serverClient.failure(http.MethodPost, "/v1/agents/connections", appOwned(id))
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "`+id+`" does not exist`, failure)
}

func (s *ConnectorsSuite) TestAnOAuthClientForAConnectorDeletedMeanwhileIsNotFound() {
	sent := s.customConnector(s.customID())
	sent["client"] = map[string]any{"registration": []string{"customer"}}
	id := s.create(sent).ID

	status, failure := s.duringADeleteOf(id, func() (int, string) {
		return s.serverClient.failure(http.MethodPut, "/v1/agents/connectors/"+id+"/oauth-client",
			map[string]any{"client_id": "crm-client", "client_secret": "crm-secret"})
	})

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "`+id+`" does not exist`, failure)
}

func (s *ConnectorsSuite) TestABindingToAConnectorDeletedMeanwhileIsRefused() {
	id := s.create(s.customConnector(s.customID())).ID
	binding := sessionSlack("crm")
	binding["connector_id"] = id

	status, failure := s.duringADeleteOf(id, func() (int, string) {
		return s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "support-" + s.suffix(), "connectors": []map[string]any{binding}})
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, id)
}

// duringADeleteOf makes call while a delete of the app's connector id holds its lock on the
// definition: a SHARE lock on connector_oauth_clients holds the delete at its DELETE there,
// which comes after that lock (store.ConnectorDefinitions.Delete). The call is let go once it
// waits for the definition, and it answers after the delete committed. Suites beside this one
// may wait on the table meanwhile; the waits counted are the delete's and the call's alone.
func (s *ConnectorsSuite) duringADeleteOf(id string, call func() (int, string)) (int, string) {
	held, err := s.store.GlobalDB().BeginTx(context.Background(), nil)
	s.Require().NoError(err)
	defer held.Rollback() //nolint:errcheck // after the commit below there is nothing to roll back
	_, err = held.ExecContext(context.Background(), "LOCK TABLE connector_oauth_clients IN SHARE MODE")
	s.Require().NoError(err)
	deleted := make(chan int, 1)
	go func() { deleted <- s.deleteConnector(id, false) }()
	// The two seconds and the ten milliseconds are assertTheWaitEnded's (internal/store/credential_lock_test.go).
	s.Require().Eventually(func() bool { return s.waitingFor(`DELETE FROM "connector_oauth_clients"`, id) == 1 },
		2*time.Second, 10*time.Millisecond, "the delete waits at its DELETE")
	type answer struct {
		status  int
		failure string
	}
	answered := make(chan answer, 1)
	go func() {
		status, failure := call()
		answered <- answer{status, failure}
	}()
	s.Require().Eventually(func() bool { return s.waitingFor("FOR KEY SHARE", id) == 1 },
		2*time.Second, 10*time.Millisecond, "the call waits for the delete's lock on the definition")
	s.Require().NoError(held.Commit())
	s.Require().Equal(http.StatusNoContent, <-deleted)
	got := <-answered
	return got.status, got.failure
}

// waitingFor counts the statements in this database waiting for a lock whose text holds both
// statement and the connector id (https://www.postgresql.org/docs/current/monitoring-stats.html#WAIT-EVENT-TABLE).
func (s *ConnectorsSuite) waitingFor(statement, id string) int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(), `
SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'
  AND strpos(query, ?) > 0 AND strpos(query, ?) > 0`, statement, id).Scan(&count))
	return count
}

// A custom MCP connector's create and endpoint refusals answer as before, except for sources,
// tool_sources and owners.
func (s *ConnectorsSuite) TestAnMCPConnectorIsAnsweredAsBefore() {
	id := s.customID()
	status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", s.customConnector(id))

	s.Require().Equal(http.StatusOK, status)
	var shown map[string]any
	s.Require().NoError(json.Unmarshal(raw, &shown))
	s.Equal([]string{"channel", "client", "created_at", "custom", "duration", "id", "inputs", "name", "owners", "revision", "schemes", "scopes",
		"sources", "tool_sources"}, slices.Sorted(maps.Keys(shown)))
	for _, key := range []string{"created_at", "duration"} {
		delete(shown, key)
	}
	s.Equal(map[string]any{"channel": false, "client": map[string]any{"registration": []any{"dcr"}}, "custom": true, "id": id,
		"inputs": []any{}, "name": "Our CRM", "owners": []any{"app", "user"}, "revision": float64(1), "schemes": []any{"oauth2_code"}, "scopes": []any{},
		"sources": []any{map[string]any{"kind": "mcp"}}, "tool_sources": []any{map[string]any{"kind": "mcp"}}}, shown)

	for endpoint, message := range map[string]string{
		"https://10.0.0.7/mcp":    `the host "10.0.0.7" of endpoint is not a public address`,
		"https://8.8.8.8/mcp?x=1": "endpoint must be a public https URL without userinfo, query or fragment",
		"http://8.8.8.8/mcp":      "endpoint must start with https:// or a {name} placeholder",
	} {
		sent := s.customConnector(s.customID())
		sent["endpoint"] = endpoint

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, endpoint)
		s.Equal(message, failure, endpoint)
	}
}

// TestACustomHTTPConnectorIsStoredAndItsAPIIsNeverShown is AC-1 of AI-3669 through the API:
// open_meteo's file as the CLI posts it is stored at revision 1 as the manifest the http
// source runs, and no answer shows its base URL or its tools.
func (s *ConnectorsSuite) TestACustomHTTPConnectorIsStoredAndItsAPIIsNeverShown() {
	id := s.customID()

	created := s.create(s.httpConnector(id))

	s.Equal(id, created.ID)
	s.Equal(1, created.Revision)
	s.True(created.Custom)
	s.Equal([]string{none.Name}, created.Schemes)
	s.Equal(created, s.get(id), "the answer to the create is the stored row")
	stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(map[string]string{core.SourceKindHTTP: "https://8.8.8.8"}, stored.Manifest.Endpoints)
	s.Equal([]core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{{
		Name: "get_forecast", Description: "The weather at a place.", Method: http.MethodGet, Path: "/v1/forecast", ReadOnly: true,
		Parameters: map[string]core.HTTPParameter{
			"latitude":  {Type: "number", Description: "Degrees north.", Required: true},
			"longitude": {Type: "number", Description: "Degrees east.", Required: true},
			"current":   {Type: "string"},
		}}}}}, stored.Manifest.ToolSources)
	for _, path := range []string{"/v1/agents/connectors/" + id, "/v1/agents/connectors?limit=200&q=" + id} {
		status, raw := s.serverClient.call(http.MethodGet, path, nil)
		s.Require().Equal(http.StatusOK, status)
		s.Contains(string(raw), id, path)
		for _, hidden := range []string{"8.8.8.8", "base_url", `"http":`, "/v1/forecast", "get_forecast"} {
			s.NotContains(string(raw), hidden, path)
		}
	}
}

// TestAConnectionToAnHTTPConnectorListsItsReadOnlyTool is AC-2 of AI-3669 through the API: a
// connection with scheme none validates as connected, and its tools listing says the GET
// tool only reads. Discover sends nothing (internal/connectors/sources/http), so the API at
// the public address is never called.
func (s *ConnectorsSuite) TestAConnectionToAnHTTPConnectorListsItsReadOnlyTool() {
	id := s.customID()
	sent := s.httpConnector(id)
	tools := sent["http"].(map[string]any)["tools"].([]map[string]any)
	sent["http"].(map[string]any)["tools"] = append(tools, map[string]any{
		"name": "add_note", "description": "Adds a note.", "method": "POST", "path": "/v1/notes",
		"parameters": map[string]any{"text": map[string]any{"type": "string", "required": true}}},
		// A GET tool is read-only only when the file says so.
		map[string]any{"name": "list_notes", "description": "Lists the notes.", "method": "GET", "path": "/v1/notes"})
	s.create(sent)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		map[string]any{"expected_revision": 1}, nil))

	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+created.ID+"/validate", nil, &validation))
	var listed ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+created.ID+"/tools", nil, &listed))

	s.Equal(validationConnected, string(validation.Status), validation.Error)
	readOnly := map[string]bool{}
	for _, tool := range listed.Tools {
		readOnly[tool.Name] = tool.ReadOnly
	}
	s.Equal(map[string]bool{"get_forecast": true, "add_note": false, "list_notes": false}, readOnly)
}

// TestAReadOnlyToolThatWritesIsRefusedNamingItsField is AC-5 of AI-3669 through the API: a POST
// or a DELETE tool saying read_only is a 400 naming the field of the tool, and nothing is stored.
func (s *ConnectorsSuite) TestAReadOnlyToolThatWritesIsRefusedNamingItsField() {
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		id := s.customID()
		sent := s.httpConnector(id)
		tool := sent["http"].(map[string]any)["tools"].([]map[string]any)[0]
		tool["name"], tool["method"] = "remove_forecast", method

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, method)
		s.Equal(fmt.Sprintf(`http.tools[0].read_only must be false if method is %q`, method), failure, method)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), method)
	}
}

// Literal non-public IPs get a direct error, while host names share one resolution message
// so callers cannot probe internal DNS names.
func (s *ConnectorsSuite) TestAnHTTPConnectorWhoseAPIHasNoPublicAddressIsRefusedNamingTheHost() {
	for base, want := range map[string]string{
		"https://127.0.0.1":            `the host "127.0.0.1" of base_url is not a public address`,
		"https://10.0.0.1":             `the host "10.0.0.1" of base_url is not a public address`,
		"https://169.254.169.254":      `the host "169.254.169.254" of base_url is not a public address`,
		"https://[::1]":                `the host "::1" of base_url is not a public address`,
		"https://localhost":            `the host "localhost" of base_url does not resolve to a public address: check the host name`,
		"https://router-probe.invalid": `the host "router-probe.invalid" of base_url does not resolve to a public address: check the host name`,
	} {
		id := s.customID()
		sent := s.httpConnector(id)
		sent["http"].(map[string]any)["base_url"] = base

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, base)
		s.Equal(want, failure, base)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), base)
	}
}

// TestAnMCPConnectorWhoseHostHasNoPublicAddressIsRefusedNamingTheHost: a name that does not
// resolve and one that resolves to loopback get the same answer but for the host, which the
// caller sent, so a caller cannot probe the names the router's resolver knows.
func (s *ConnectorsSuite) TestAnMCPConnectorWhoseHostHasNoPublicAddressIsRefusedNamingTheHost() {
	for endpoint, host := range map[string]string{
		"https://nonexistent-zz9-bramble-qx.invalid/mcp": "nonexistent-zz9-bramble-qx.invalid",
		"https://localhost/mcp":                          "localhost",
	} {
		sent := s.customConnector(s.customID())
		sent["endpoint"] = endpoint

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, endpoint)
		s.Equal(`the host "`+host+`" of endpoint does not resolve to a public address: check the host name`, failure, endpoint)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+sent["id"].(string), nil, nil), endpoint)
	}
}

// TestAnHTTPConnectorWhoseAPIIsNotPublicHTTPSIsRefused: a base URL whose shape is refused gets
// one fixed message, whatever rule refused it, and nothing is stored.
func (s *ConnectorsSuite) TestAnHTTPConnectorWhoseAPIIsNotPublicHTTPSIsRefused() {
	for _, base := range []string{
		"http://api.open-meteo.com",     // not https
		"https://8.8.8.8/v1?key=secret", // a query
		"https://user:secret@8.8.8.8",   // userinfo
		"https://8.8.8.8/v1#top",        // a fragment
		"HTTPS://8.8.8.8",               // public to egress, which reads the scheme in any case, not to the manifest's rules
		"https://8.8.8.8/{x}",           // a {name} the manifest's rules refuse, since a custom connector declares no input
	} {
		id := s.customID()
		sent := s.httpConnector(id)
		sent["http"].(map[string]any)["base_url"] = base

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, base)
		s.Equal("base_url must be a public https URL without userinfo, query or fragment", failure, base)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), base)
	}
}

// TestANewRevisionOfAnHTTPConnectorIsCheckedAgain: AI-3674 S1.5, the base URL is checked on
// every revision as on the first. A refused one leaves the stored revision as it was.
func (s *ConnectorsSuite) TestANewRevisionOfAnHTTPConnectorIsCheckedAgain() {
	id := s.customID()
	s.Equal(1, s.create(s.httpConnector(id)).Revision)
	private := s.httpConnector(id)
	private["http"].(map[string]any)["base_url"] = "https://169.254.169.254/v1"

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", private)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the host "169.254.169.254" of base_url is not a public address`, failure)
	stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(1, stored.Revision)
	s.Equal("https://8.8.8.8", stored.Manifest.Endpoints[core.SourceKindHTTP])
	moved := s.httpConnector(id)
	moved["http"].(map[string]any)["base_url"] = "https://1.1.1.1"
	s.Equal(2, s.create(moved).Revision)
}

// TestAConnectorWithBothOrNeitherOfEndpointAndHTTPIsRefused: a custom connector is an MCP
// server or an http API, so one naming both or neither is refused and nothing is stored.
func (s *ConnectorsSuite) TestAConnectorWithBothOrNeitherOfEndpointAndHTTPIsRefused() {
	both := s.httpConnector(s.customID())
	both["endpoint"] = "https://8.8.8.8/mcp"
	neither := s.customConnector(s.customID())
	delete(neither, "endpoint")
	empty := s.customConnector(s.customID())
	empty["endpoint"] = ""
	for name, sent := range map[string]map[string]any{"both": both, "neither": neither, "an empty endpoint": empty} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, name)
		s.Equal(neitherEndpointNorHTTP.Message, failure, name)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+sent["id"].(string), nil, nil), name)
	}
}

// TestAnHTTPConnectorTheManifestRefusesIsRefusedWithItsReason: an http block the schema takes
// but the manifest's rules refuse is a 400 with core's reason, and nothing is stored.
func (s *ConnectorsSuite) TestAnHTTPConnectorTheManifestRefusesIsRefusedWithItsReason() {
	for name, test := range map[string]struct {
		change func(sent, api map[string]any)
		reason string
	}{
		"oauth2_code": {func(sent, _ map[string]any) {
			sent["schemes"], sent["client"] = []string{"oauth2_code"}, map[string]any{"registration": []string{"dcr"}}
		}, `schemes must not contain "oauth2_code" for an http custom connector`},
		"a method override parameter": {func(_, api map[string]any) {
			api["tools"].([]map[string]any)[0]["parameters"].(map[string]any)["_method"] = map[string]any{"type": "string"}
		}, `http.tools[0].parameters must not have the method override "_method"`},
	} {
		id := s.customID()
		sent := s.httpConnector(id)
		test.change(sent, sent["http"].(map[string]any))

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, name)
		s.Contains(failure, test.reason, name)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), name)
	}
}

// TestAnHTTPToolTheSchemaRefusesIsAValidationFailure: what the request's schema says of an
// http block (CustomHTTPAPI) is held before any rule of the manifest, an unknown field included.
func (s *ConnectorsSuite) TestAnHTTPToolTheSchemaRefusesIsAValidationFailure() {
	for name, change := range map[string]func(api, tool, parameter map[string]any){
		"a method that is not one of the six": func(_, tool, _ map[string]any) { tool["method"] = "TRACE" },
		"a lowercase method":                  func(_, tool, _ map[string]any) { tool["method"] = "get" },
		"a parameter type that is no scalar":  func(_, _, parameter map[string]any) { parameter["type"] = "object" },
		"a base_url over 2048":                func(api, _, _ map[string]any) { api["base_url"] = "https://8.8.8.8/" + strings.Repeat("a", 2033) },
		"a header on a tool": func(_, tool, _ map[string]any) {
			tool["headers"] = map[string]string{"X-HTTP-Method-Override": "DELETE"}
		},
		"an unknown field of the api":     func(api, _, _ map[string]any) { api["headers"] = map[string]string{"X-HTTP-Method-Override": "DELETE"} },
		"an unknown field of a parameter": func(_, _, parameter map[string]any) { parameter["in"] = "header" },
		"no base_url":                     func(api, _, _ map[string]any) { delete(api, "base_url") },
		"tools null":                      func(api, _, _ map[string]any) { api["tools"] = nil },
		"a parameter with no type":        func(_, _, parameter map[string]any) { delete(parameter, "type") },
		// AI-3676 R1.4: core's caps and tool name pattern, which the schema carries.
		"no tool": func(api, _, _ map[string]any) { api["tools"] = []any{} },
		"129 tools": func(api, tool, _ map[string]any) {
			tools := make([]map[string]any, 129)
			for i := range tools {
				tools[i] = maps.Clone(tool)
				tools[i]["name"] = fmt.Sprintf("tool_%d", i)
			}
			api["tools"] = tools
		},
		"a name of 64":                      func(_, tool, _ map[string]any) { tool["name"] = strings.Repeat("n", 64) },
		"a name with a dot":                 func(_, tool, _ map[string]any) { tool["name"] = "get.forecast" },
		"a description over 1000":           func(_, tool, _ map[string]any) { tool["description"] = strings.Repeat("d", 1001) },
		"a path over 2048":                  func(_, tool, _ map[string]any) { tool["path"] = "/" + strings.Repeat("p", 2048) },
		"a parameter description over 1000": func(_, _, parameter map[string]any) { parameter["description"] = strings.Repeat("d", 1001) },
		"65 parameters": func(_, tool, _ map[string]any) {
			parameters := tool["parameters"].(map[string]any)
			for i := len(parameters); i < 65; i++ {
				parameters[fmt.Sprintf("p%d", i)] = map[string]any{"type": "string"}
			}
		},
	} {
		id := s.customID()
		sent := s.httpConnector(id)
		api := sent["http"].(map[string]any)
		tool := api["tools"].([]map[string]any)[0]
		change(api, tool, tool["parameters"].(map[string]any)["latitude"].(map[string]any))

		status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, name)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(raw, &answered), name)
		s.Equal("validation_failed", answered.Error.Code, "%s: %s", name, raw)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), name)
	}
}

// httpConnector is AC-1 of AI-3669's open_meteo as the CLI posts it, scheme none, at a public
// IP literal, so checking it resolves nothing.
func (s *ConnectorsSuite) httpConnector(id string) map[string]any {
	return map[string]any{
		"id":      id,
		"name":    "Open-Meteo",
		"schemes": []string{none.Name},
		"http": map[string]any{
			"base_url": "https://8.8.8.8",
			"tools": []map[string]any{{
				"name": "get_forecast", "description": "The weather at a place.", "method": "GET", "path": "/v1/forecast",
				"read_only": true,
				"parameters": map[string]any{
					"latitude":  map[string]any{"type": "number", "description": "Degrees north.", "required": true},
					"longitude": map[string]any{"type": "number", "description": "Degrees east.", "required": true},
					"current":   map[string]any{"type": "string"},
				},
			}},
		},
	}
}

// TestAConnectorShowsItsSourceKindAndNoAddress is AC of AI-3871: an http custom connector reads
// sources [{kind: http}] and an MCP one [{kind: mcp}], in the create's answer, the read and
// the list, and none of them shows a URL, a path or a tool. A built-in shows its kind too.
func (s *ConnectorsSuite) TestAConnectorShowsItsSourceKindAndNoAddress() {
	httpID, mcpID := s.customID(), s.customID()
	created := map[string]string{}
	for id, sent := range map[string]map[string]any{httpID: s.httpConnector(httpID), mcpID: s.customConnector(mcpID)} {
		status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", sent)
		s.Require().Equal(http.StatusOK, status, string(raw))
		created[id] = string(raw)
	}
	read := func(id string) string {
		status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/"+id, nil)
		s.Require().Equal(http.StatusOK, status, string(raw))
		return string(raw)
	}
	sourcesOf := func(raw string) any {
		var shown map[string]any
		s.Require().NoError(json.Unmarshal([]byte(raw), &shown), raw)
		s.Equal(shown["tool_sources"], shown["sources"], "the deprecated name holds the same")
		return shown["tool_sources"]
	}
	httpKind, mcpKind := []any{map[string]any{"kind": "http"}}, []any{map[string]any{"kind": "mcp"}}

	for id, want := range map[string][]any{httpID: httpKind, mcpID: mcpKind} {
		s.Equal(want, sourcesOf(created[id]), "created "+id)
		s.Equal(want, sourcesOf(read(id)), "read "+id)
		for _, raw := range []string{created[id], read(id)} {
			for _, address := range []string{"base_url", "endpoint", "8.8.8.8", "/v1/forecast", "get_forecast", "http_tools"} {
				s.NotContains(raw, address, id)
			}
		}
	}
	listed := map[string][]ConnectorSource{}
	for _, item := range s.list("").Items {
		s.Equal(item.ToolSources, item.Sources, item.ID)
		listed[item.ID] = item.ToolSources
	}
	s.Equal([]ConnectorSource{{Kind: "http"}}, listed[httpID])
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, listed[mcpID])
	s.Equal([]ConnectorSource{{Kind: "mcp"}}, listed["slack"])
}

// protectedConnector is customConnector as an MCP server over private data that turns on every
// protection the request takes, with the client and scopes such a server asks for.
func (s *ConnectorsSuite) protectedConnector(id string) map[string]any {
	sent := s.customConnector(id)
	sent["scopes"] = []string{"mcp", "openid"}
	sent["client"] = map[string]any{"registration": []string{"customer"}, "auth_method": "client_secret_basic"}
	for key, value := range map[string]any{"sensitive": true, "owner_email": true, "identity": []string{"sub"}, "read_only": true,
		"revoke_on_delete": true, "refresh_ttl_seconds": 86400, "rate_limit_per": "user"} {
		sent[key] = value
	}
	return sent
}

func (s *ConnectorsSuite) TestACustomConnectorWithEveryProtectionIsStoredAndReadBack() {
	id := s.customID()

	created := s.create(s.protectedConnector(id))

	s.True(created.Sensitive)
	s.True(created.OwnerEmail)
	s.Equal([]string{"sub"}, created.Identity)
	s.True(created.RevokeOnDelete)
	s.Equal(86400, created.RefreshTTLSeconds)
	s.Equal(ConnectorRateLimitScope("user"), created.RateLimitPer)
	s.Equal([]ConnectorSource{{Kind: "mcp", ReadOnly: true}}, created.ToolSources)
	s.Equal(created.ToolSources, created.Sources)
	s.Equal(created, s.get(id), "the answer to the create is the stored row")
	listed := slices.IndexFunc(s.list(id).Items, func(item Connector) bool { return item.ID == id })
	s.Require().GreaterOrEqual(listed, 0)
	s.Equal(created, s.list(id).Items[listed])
	stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.Duration(24*time.Hour), stored.Manifest.Refresh.RefreshTTL)
	s.Equal(core.RateLimitPerUser, stored.Manifest.RateLimit.Per)
	s.Equal([]string{"sub", "email", "email_verified"}, []string{stored.Manifest.Capture[0].Name, stored.Manifest.Capture[1].Name,
		stored.Manifest.Capture[2].Name})
	s.Equal(1, s.create(s.protectedConnector(id)).Revision, "sending it again says the same")
}

func (s *ConnectorsSuite) TestACustomConnectorsReadOnlyToolsAreReadBackOnItsSource() {
	id := s.customID()
	sent := s.protectedConnector(id)
	delete(sent, "read_only")
	sent["read_only_tools"] = []string{"lookup", "search"}

	created := s.create(sent)

	s.Equal([]ConnectorSource{{Kind: "mcp", ReadOnlyTools: []string{"lookup", "search"}}}, s.get(id).ToolSources)
	s.Equal(created, s.get(id))
}

// TestAProtectionWithoutWhatItNeedsIsRefusedNamingIt: each refusal is a 400 validation_failed
// naming the field, every refused field at once, and nothing is stored.
func (s *ConnectorsSuite) TestAProtectionWithoutWhatItNeedsIsRefusedNamingIt() {
	for name, test := range map[string]struct {
		change func(sent map[string]any)
		answer string
	}{
		"owner_email and identity without openid": {func(sent map[string]any) { sent["scopes"] = []string{"mcp"} },
			"validation failed: needs oauth2_code in schemes and openid in scopes, since it reads the email from the id_token (body.owner_email); " +
				"needs oauth2_code in schemes and openid in scopes, since it reads the claims of the id_token (body.identity)"},
		"read_only with read_only_tools": {func(sent map[string]any) { sent["read_only_tools"] = []string{"lookup"} },
			"validation failed: cannot be sent with read_only, since read_only already says every tool only reads: send one of them (body.read_only_tools)"},
		"read_only on an http connector": {func(sent map[string]any) {
			http := s.httpConnector("")
			delete(sent, "endpoint")
			sent["http"], sent["schemes"], sent["client"], sent["scopes"] = http["http"], http["schemes"], nil, nil
			for _, key := range []string{"owner_email", "identity", "revoke_on_delete", "refresh_ttl_seconds"} {
				delete(sent, key)
			}
		}, "validation failed: can be sent only with endpoint: for http, set read_only on each tool instead (body.read_only)"},
		"revoke_on_delete and refresh_ttl_seconds with a bearer token": {func(sent map[string]any) {
			sent["schemes"], sent["client"], sent["scopes"] = []string{"api_key"}, nil, nil
			delete(sent, "owner_email")
			delete(sent, "identity")
		}, "validation failed: needs oauth2_code in schemes, since only an OAuth grant can be revoked (body.revoke_on_delete); " +
			"needs oauth2_code in schemes, since only an OAuth grant has a refresh token (body.refresh_ttl_seconds)"},
	} {
		id := s.customID()
		sent := s.protectedConnector(id)
		test.change(sent)

		status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, name)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(raw, &answered), name)
		s.Equal("validation_failed", answered.Error.Code, name)
		s.Equal(test.answer, answered.Error.Message, name)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), name)
	}
}

// TestAProtectionTheSchemaRefusesIsAValidationFailure: the request's schema carries core's limits
// on the protections, so a value past one is refused before any rule of the manifest.
func (s *ConnectorsSuite) TestAProtectionTheSchemaRefusesIsAValidationFailure() {
	many := make([]string, 129)
	for i := range many {
		many[i] = fmt.Sprintf("tool_%d", i)
	}
	for name, change := range map[string]func(sent map[string]any){
		"an uppercase claim":       func(sent map[string]any) { sent["identity"] = []string{"Sub"} },
		"a claim of 65 characters": func(sent map[string]any) { sent["identity"] = []string{"a" + strings.Repeat("b", 64)} },
		"9 claims":                 func(sent map[string]any) { sent["identity"] = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} },
		"a claim twice":            func(sent map[string]any) { sent["identity"] = []string{"sub", "sub"} },
		"an empty tool name":       func(sent map[string]any) { delete(sent, "read_only"); sent["read_only_tools"] = []string{""} },
		"a tool name of 129": func(sent map[string]any) {
			delete(sent, "read_only")
			sent["read_only_tools"] = []string{strings.Repeat("t", 129)}
		},
		"129 tools":                   func(sent map[string]any) { delete(sent, "read_only"); sent["read_only_tools"] = many },
		"a tool twice":                func(sent map[string]any) { delete(sent, "read_only"); sent["read_only_tools"] = []string{"a", "a"} },
		"a refresh_ttl of 0":          func(sent map[string]any) { sent["refresh_ttl_seconds"] = 0 },
		"a refresh_ttl over 10 years": func(sent map[string]any) { sent["refresh_ttl_seconds"] = 315360001 },
		"a rate limit per org":        func(sent map[string]any) { sent["rate_limit_per"] = "org" },
	} {
		id := s.customID()
		sent := s.protectedConnector(id)
		change(sent)

		status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/connectors", sent)

		s.Equal(http.StatusBadRequest, status, name)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(raw, &answered), name)
		s.Equal("validation_failed", answered.Error.Code, "%s: %s", name, raw)
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, nil), name)
	}
}

// TestEachProtectionAtItsLimitAndEachRateLimitScopeIsStored: the request's schema takes every
// rate_limit_per value and each value at its limit, so the schema is no tighter than core.
func (s *ConnectorsSuite) TestEachProtectionAtItsLimitAndEachRateLimitScopeIsStored() {
	tools := make([]string, core.CustomReadOnlyToolsMaxItems)
	for i := range tools {
		tools[i] = fmt.Sprintf("tool_%d", i)
	}
	claims := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	longClaim, longTool := "a"+strings.Repeat("b", 63), strings.Repeat("t", core.CustomToolNameMaxLength)
	for name, test := range map[string]struct {
		change func(sent map[string]any)
		stored func(created Connector, manifest core.Manifest)
	}{
		"rate_limit_per app": {func(sent map[string]any) { sent["rate_limit_per"] = "app" },
			func(created Connector, manifest core.Manifest) {
				s.Equal(ConnectorRateLimitScope("app"), created.RateLimitPer)
				s.Equal(core.RateLimitPerApp, manifest.RateLimit.Per)
			}},
		"rate_limit_per tenant": {func(sent map[string]any) { sent["rate_limit_per"] = "tenant" },
			func(created Connector, manifest core.Manifest) {
				s.Equal(ConnectorRateLimitScope("tenant"), created.RateLimitPer)
				s.Equal(core.RateLimitPerTenant, manifest.RateLimit.Per)
			}},
		"a refresh_ttl of ten years": {func(sent map[string]any) { sent["refresh_ttl_seconds"] = 315360000 },
			func(created Connector, manifest core.Manifest) {
				s.Equal(315360000, created.RefreshTTLSeconds)
				s.Equal(core.CustomRefreshTTLMax, manifest.Refresh.RefreshTTL)
			}},
		"8 claims": {func(sent map[string]any) { sent["identity"] = claims },
			func(created Connector, _ core.Manifest) { s.Equal(claims, created.Identity) }},
		"a claim of 64 characters": {func(sent map[string]any) { sent["identity"] = []string{longClaim} },
			func(created Connector, _ core.Manifest) { s.Equal([]string{longClaim}, created.Identity) }},
		"128 tools": {func(sent map[string]any) { delete(sent, "read_only"); sent["read_only_tools"] = tools },
			func(created Connector, _ core.Manifest) {
				s.Equal([]ConnectorSource{{Kind: "mcp", ReadOnlyTools: tools}}, created.ToolSources)
			}},
		"a tool name of 128": {func(sent map[string]any) { delete(sent, "read_only"); sent["read_only_tools"] = []string{longTool} },
			func(created Connector, _ core.Manifest) {
				s.Equal([]ConnectorSource{{Kind: "mcp", ReadOnlyTools: []string{longTool}}}, created.ToolSources)
			}},
	} {
		id := s.customID()
		sent := s.protectedConnector(id)
		test.change(sent)

		var created Connector
		status := s.serverClient.do(http.MethodPost, "/v1/agents/connectors", sent, &created)

		if !s.Equal(http.StatusOK, status, name) {
			continue
		}
		stored, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), id)
		s.Require().NoError(err, name)
		test.stored(created, stored.Manifest)
	}
}

// customConnector is a custom MCP connector the router accepts. Its endpoint is a public IP
// literal, so checking it resolves nothing.
func (s *ConnectorsSuite) customConnector(id string) map[string]any {
	return map[string]any{
		"id":       id,
		"name":     "Our CRM",
		"endpoint": "https://8.8.8.8/mcp",
		"schemes":  []string{"oauth2_code"},
		"client":   map[string]any{"registration": []string{"dcr"}},
	}
}

// customID is a custom connector id nothing else has.
func (s *ConnectorsSuite) customID() string { return "custom_t" + s.suffix() }

// suffix is a fresh UUID written as an id may have it.
func (s *ConnectorsSuite) suffix() string { return strings.ReplaceAll(s.utils.uuid(), "-", "") }

func (s *ConnectorsSuite) create(body map[string]any) Connector {
	var created Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", body, &created))
	return created
}

func (s *ConnectorsSuite) get(id string) Connector {
	var read Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, &read))
	return read
}

// list is every connector the app sees that matches q, read page after page. The shared database
// holds a built-in for each fake another suite seeded, and how many that is depends on what ran
// before, so no one page is sure to hold the app's own connectors.
func (s *ConnectorsSuite) list(q string) ConnectorPage {
	return s.listAs(s.serverClient, q)
}

// listAs is list for the server of another app.
func (s *ConnectorsSuite) listAs(client *testClient, q string) ConnectorPage {
	var all ConnectorPage
	s.walkList(client, q, func(raw []byte) {
		var page ConnectorPage
		s.Require().NoError(json.Unmarshal(raw, &page))
		all.Items = append(all.Items, page.Items...)
	})
	return all
}

// walkList gives visit the raw answer of every page of the list matching q, the largest the
// API allows. A list that never ends fails the test after maxWalkPages pages, so a cursor bug
// does not hang the package until its timeout.
func (s *ConnectorsSuite) walkList(client *testClient, q string, visit func(raw []byte)) {
	// maxWalkPages is far above what the list needs: a run has under 1,000 built-ins, 200 to a page.
	const maxWalkPages = 100
	cursor := ""
	for pages := 0; ; pages++ {
		s.Require().Less(pages, maxWalkPages, "the list does not end")
		status, raw := client.call(http.MethodGet,
			"/v1/agents/connectors?limit=200&q="+url.QueryEscape(q)+"&cursor="+url.QueryEscape(cursor), nil)
		s.Require().Equal(http.StatusOK, status)
		visit(raw)
		var page ConnectorPage
		s.Require().NoError(json.Unmarshal(raw, &page))
		if !page.HasMore {
			return
		}
		s.Require().NotNil(page.NextCursor)
		cursor = *page.NextCursor
	}
}

// seedBuiltIn adds a built-in connector, as a router start with its file does and as the suites
// that connect to a fake provider do. Every app lists it from then on. It returns the id.
func (s *ConnectorsSuite) seedBuiltIn() string {
	id := "fake" + s.suffix()
	manifest := "id: " + id + "\nrevision: 1\nname: Fake\nendpoints:\n  mcp: https://8.8.8.8/mcp\n" +
		"schemes: [oauth2_code]\nclient:\n  registration: [dcr]\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{id + ".yaml": {Data: []byte(manifest)}}))
	return id
}

// knownTo is the ids of listed that are in ids, in the order listed. A list read between two others
// may hold more built-ins than the first, and these are the ones the reads can be compared on.
func (s *ConnectorsSuite) knownTo(ids []string, listed []Connector) []string {
	return slices.DeleteFunc(connectorIDs(listed), func(id string) bool { return !slices.Contains(ids, id) })
}

// keptBetween is the ids of before that after lists too, in the order of before. Another suite may seed or remove
// a built-in at any time, so a list read between the two can only be held to the ids both have.
func keptBetween(before, after []string) []string {
	return slices.DeleteFunc(slices.Clone(before), func(id string) bool { return !slices.Contains(after, id) })
}

func connectorIDs(definitions []Connector) []string {
	ids := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		ids = append(ids, definition.ID)
	}
	return ids
}

// AI-3831 for an http connector: a checked sync is refused over a newest revision no sync wrote
// that says something else (here a tool's path), and goes through over one that says the same.
func (s *ConnectorsSuite) TestACheckedSyncOfAnHTTPConnectorIsRefusedOnlyOverAnEditNoSyncWrote() {
	id := s.customID()
	s.create(s.httpConnector(id))

	synced := s.create(s.checked(s.httpConnector(id), "hash-one"))
	s.Equal(1, synced.Revision, "what the newest revision already says is no change")
	s.Equal("hash-one", s.get(id).SyncHash)

	edited := s.httpConnector(id)
	edited["http"].(map[string]any)["tools"].([]map[string]any)[0]["path"] = "/v2/forecast"
	s.create(edited)
	stored := s.get(id)
	s.Equal(2, stored.Revision)

	s.assertRefusedAsUnsynced(s.serverClient, http.MethodPost, "/v1/agents/connectors",
		s.checked(s.httpConnector(id), "hash-two"))
	s.Equal(stored, s.get(id), "a refused sync writes nothing")
}
