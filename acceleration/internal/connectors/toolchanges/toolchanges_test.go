package toolchanges_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/alerts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges/toolchangestest"
)

// ToolChangesSuite counts changed tools as sessions and validate do, and reads what the alert
// holds and sends. The counter is the process's, so each test counts under a connector of its own.
type ToolChangesSuite struct {
	suite.Suite
	connector string
	// builtIn is the manifest of connector, whose MCP endpoint is written out in full.
	builtIn core.Manifest
}

func TestToolChangesSuite(t *testing.T) {
	suite.Run(t, new(ToolChangesSuite))
}

func (s *ToolChangesSuite) SetupTest() {
	s.connector = toolchangestest.NewConnectorID()
	s.builtIn = toolchangestest.BuiltIn(s.connector)
}

func (s *ToolChangesSuite) TestAChangedBuiltInToolIsSentAsOneWarningThatNamesItsConnectorAndTool() {
	toolchanges.Count(s.builtIn, []string{"search"})
	toolchanges.Count(s.builtIn, []string{"search"})

	events := s.sent()

	s.Require().Len(events, 1)
	event := events[0]
	item := s.connector + "/search"
	s.Equal(sentry.LevelError, event.Level, "a warn alert is sent at the error level")
	s.Equal("usage alert: connector_tool_changed "+item+": the provider changed this built-in tool's description "+
		"or input schema, so sessions stop offering it on connections that pinned or granted the old one; review the change",
		event.Message)
	s.Equal(map[string]string{"usage_alert": "connector_tool_changed", "item": item, "source": "router/test"}, event.Tags)
	s.Equal([]string{"usage_connector_tool_changed:test:" + item}, event.Fingerprint)
	s.Equal(sentry.Context{"value": 2.0, "increase": 2.0}, event.Contexts["usage_alert"])
}

func (s *ToolChangesSuite) TestEachToolOfAConnectorIsItsOwnAlert() {
	toolchanges.Count(s.builtIn, []string{"search", "create_page"})

	s.Equal(map[string]map[string]any{
		s.connector + "/search":      {"value": 1.0, "increase": 1.0},
		s.connector + "/create_page": {"value": 1.0, "increase": 1.0},
	}, toolchangestest.Held(s.connector))
}

func (s *ToolChangesSuite) TestACustomConnectorsToolIsNotCounted() {
	custom := "custom_" + s.connector
	toolchanges.Count(toolchangestest.BuiltIn(custom), []string{"search"})

	s.Empty(toolchangestest.Held(custom))
}

// TestABuiltInWhoseServerTheConnectionPicksIsNotCounted: each manifest takes the host of a tool
// source's endpoint from the connection, so the app could point it at a server that names any
// tools it likes.
func (s *ToolChangesSuite) TestABuiltInWhoseServerTheConnectionPicksIsNotCounted() {
	byInput := s.builtIn
	byInput.Endpoints = map[string]string{"mcp": "https://{host}/api/mcp"}
	byScheme := s.builtIn
	byScheme.SchemeEndpoints = map[string]map[string]string{"bearer": {"mcp": "https://{host}/api/mcp"}}
	bySecondSource := s.builtIn
	bySecondSource.Endpoints = map[string]string{"api_base": "https://api.example.com", "mcp": "https://api.example.com/{path}"}
	bySecondSource.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: "api_base"}, {Kind: core.SourceKindMCP, Endpoint: "mcp"}}

	for _, manifest := range []core.Manifest{byInput, byScheme, bySecondSource} {
		toolchanges.Count(manifest, []string{"search"})
	}

	s.Empty(toolchangestest.Held(s.connector))
}

// TestABuiltInWhoseOtherEndpointsTakeAnInputIsCounted: only the login host takes a value from
// the connection, and the tools come from a server the manifest names.
func (s *ToolChangesSuite) TestABuiltInWhoseOtherEndpointsTakeAnInputIsCounted() {
	s.builtIn.Endpoints["authorize"] = "https://{login_host}/services/oauth2/authorize"

	toolchanges.Count(s.builtIn, []string{"search"})

	s.Equal(map[string]map[string]any{s.connector + "/search": {"value": 1.0, "increase": 1.0}},
		toolchangestest.Held(s.connector))
}

// TestAToolTheManifestWritesIsNotCounted: Stream writes each tool of an http source, so a digest
// that differs from a pin is no change by the provider. Every http source of the manifest is read,
// not the first alone, and a name that an MCP source lists too is still the manifest's tool.
func (s *ToolChangesSuite) TestAToolTheManifestWritesIsNotCounted() {
	manifest := s.builtIn
	manifest.Endpoints["api_base"] = "https://api.example.com"
	manifest.Endpoints["second_base"] = "https://second.example.com"
	manifest.ToolSources = append(manifest.ToolSources,
		core.SourceRule{Kind: core.SourceKindHTTP, Endpoint: "api_base", HTTPTools: []core.HTTPTool{{Name: "post_message"}, {Name: "list_things"}}},
		core.SourceRule{Kind: core.SourceKindHTTP, Endpoint: "second_base", HTTPTools: []core.HTTPTool{{Name: "second_tool"}}})

	toolchanges.Count(manifest, []string{"post_message", "list_things", "second_tool"})

	s.Empty(toolchangestest.Held(s.connector))
}

// TestAnMCPToolBesideAnHTTPSourceIsCounted: only the names an http source defines are left out.
func (s *ToolChangesSuite) TestAnMCPToolBesideAnHTTPSourceIsCounted() {
	manifest := s.builtIn
	manifest.Endpoints["api_base"] = "https://api.example.com"
	manifest.ToolSources = append(manifest.ToolSources,
		core.SourceRule{Kind: core.SourceKindHTTP, Endpoint: "api_base", HTTPTools: []core.HTTPTool{{Name: "post_message"}}})

	toolchanges.Count(manifest, []string{"search", "post_message", "post", "create_page"})

	s.Equal(map[string]map[string]any{
		s.connector + "/search":      {"value": 1.0, "increase": 1.0},
		s.connector + "/post":        {"value": 1.0, "increase": 1.0},
		s.connector + "/create_page": {"value": 1.0, "increase": 1.0},
	}, toolchangestest.Held(s.connector))
}

// TestANameOutsideTheMCPRuleIsNotCounted: a server could send each of these as a tool name, and
// each would be a label of its own of any length or text.
func (s *ToolChangesSuite) TestANameOutsideTheMCPRuleIsNotCounted() {
	toolchanges.Count(s.builtIn, []string{"", strings.Repeat("a", 129), strings.Repeat("a", 64<<10), "search\n",
		"\nsearch", "create page", "notion/search", "a:b", "café"})

	s.Empty(toolchangestest.Held(s.connector))
}

// TestANameOfEveryKindTheMCPRuleTakesIsCounted: the longest name the rule takes, and one with each
// kind of character it takes.
func (s *ToolChangesSuite) TestANameOfEveryKindTheMCPRuleTakesIsCounted() {
	longest := strings.Repeat("a", 128)

	toolchanges.Count(s.builtIn, []string{longest, "Get_page-2.v9"})

	s.Equal(map[string]map[string]any{
		s.connector + "/" + longest:    {"value": 1.0, "increase": 1.0},
		s.connector + "/Get_page-2.v9": {"value": 1.0, "increase": 1.0},
	}, toolchangestest.Held(s.connector))
}

func (s *ToolChangesSuite) TestAToolIsAlertedAtMostOnceAnHour() {
	alert := toolchanges.Alert(time.Hour)
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	toolchanges.Count(s.builtIn, []string{"search"})
	first := s.held(alert, start)
	toolchanges.Count(s.builtIn, []string{"search"})

	within := s.held(alert, start.Add(59*time.Minute))
	after := s.held(alert, start.Add(time.Hour))

	s.Equal(map[string]map[string]any{s.connector + "/search": {"value": 1.0, "increase": 1.0}}, first)
	s.Empty(within)
	s.Equal(map[string]map[string]any{s.connector + "/search": {"value": 2.0, "increase": 1.0}}, after)
}

// held is what alert holds at now for this test's connector.
func (s *ToolChangesSuite) held(alert alerts.Condition, now time.Time) map[string]map[string]any {
	return toolchangestest.HeldAt(alert, now, s.connector)
}

// sent runs the alert once in a loop of its own, as the router's metering loop does, and returns
// the Sentry events it sent about this test's connector.
func (s *ToolChangesSuite) sent() []*sentry.Event {
	var mu sync.Mutex
	var events []*sentry.Event
	client, err := sentry.NewClient(sentry.ClientOptions{
		Environment: "test", BeforeSend: func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(event.Tags["item"], s.connector+"/") {
				events = append(events, event)
			}
			return nil
		},
	})
	s.Require().NoError(err)
	loop := alerts.New(alerts.Options{Hub: sentry.NewHub(client, sentry.NewScope()), Logger: slog.New(slog.DiscardHandler),
		Source: "router/test", Every: time.Hour, Limit: time.Hour}, toolchanges.Alert(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	loop.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	return events
}
