package api

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// A forced delete's reads can wait behind a refresh that holds a grant's credential lock for the
// resolver's whole bound, so their own bound must be longer, or a stuck refresh fails every
// forced delete.
func TestAForcedDeleteWaitsLongerThanARefreshHoldsALock(t *testing.T) {
	// retrieveTimeout in internal/connectors/resolver/resolver.go, unexported there.
	const refreshHoldsALock = 30 * time.Second

	require.Greater(t, forcedDeleteWait, refreshHoldsALock)
}

func TestForcedDeleteBudgetDefaultsToForcedDeleteWaitWhenZero(t *testing.T) {
	require.Equal(t, time.Minute, (&Server{}).forcedDeleteBudget())
	require.Equal(t, 250*time.Millisecond, (&Server{forcedDeleteWait: 250 * time.Millisecond}).forcedDeleteBudget())
}

func TestForcedDeleteRanOutLogsDefaultBudgetWhenZero(t *testing.T) {
	var logs bytes.Buffer
	srv := &Server{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	require.True(t, srv.forcedDeleteRanOut(context.Background(), expired, "acme"))
	require.Contains(t, logs.String(), "wait=1m0s")
}

// An imported http tool keeps exactly the fields this API takes for a custom connector's tool
// (core's customTools): a field added to the request and not to the import is lost on import,
// and a field the import keeps that the request does not take, such as accepted, lets an import
// set what the API refuses.
func TestAnImportedHTTPToolKeepsTheFieldsTheAPITakes(t *testing.T) {
	sent := []CustomHTTPTool{
		{Name: "create_alert", Description: "Create an alert.", Method: "POST", Path: "/alerts/{city}",
			Parameters: map[string]CustomHTTPParameter{"city": {Type: "string", Description: "The city.", Required: true}}},
		{Name: "forecast", Description: "Read the forecast.", Method: "GET", Path: "/forecast", ReadOnly: true},
	}
	require.Equal(t, fieldsOf(reflect.TypeFor[CustomHTTPTool](), reflect.TypeFor[CustomHTTPParameter]()), setFields(sent),
		"every field of the request is set")
	// The same tools as a built-in may have them, with the fields only a built-in sets.
	every := httpTools(sent)
	every[0].Accepted, every[0].Flags = map[string]string{"$.ok": "true"}, core.BodyFlags{"notify": false}
	require.Equal(t, fieldsOf(reflect.TypeFor[core.HTTPTool](), reflect.TypeFor[core.HTTPParameter]()), setFields(every),
		"every field of a manifest's tool is set")
	manifest, err := core.CustomManifest(core.CustomConnector{ID: "custom_weather", Name: "Weather",
		BaseURL: "https://api.weather.example/v1", Tools: every, Schemes: []string{"api_key"}})
	require.NoError(t, err)

	imported, err := manifest.AsCustom("custom_weather")

	require.NoError(t, err)
	require.Equal(t, setFields(httpTools(sent)), setFields(core.HTTPSource(imported.ToolSources).HTTPTools))
}

// api/openapi.yaml is what every client generator reads, so we pin it against Spec() here
// because PostureSuite only runs with the integration tag.
func TestTheCommittedSpecIsRenderedFromTheOperations(t *testing.T) {
	committed, err := os.ReadFile("../../api/openapi.yaml")
	require.NoError(t, err)
	rendered, err := Spec()
	require.NoError(t, err)

	require.Equal(t, string(rendered), string(committed), "run go run ./cmd/openapi in acceleration/")
}

// The router accepts read_only and read_only_tools on an MCP update without endpoint, so we pin
// both field descriptions on CustomConnectorRequest against drift.
func TestCustomConnectorReadOnlyDescriptions(t *testing.T) {
	props := (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Components.Schemas.Map()["CustomConnectorRequest"].Properties
	require.Equal(t,
		"If true, each tool of the MCP server only reads. Set it for a sensitive connector whose tools never write, "+
			"so that an agent config can grant them. The router trusts each tool that the server lists, now and later. "+
			"Set it only for a server that you control. You can set read_only only for an MCP connector. "+
			"Set it with endpoint, or without endpoint in an update that keeps the stored endpoint. "+
			"For an http connector, set read_only on each tool in http.tools that only reads. "+
			"You cannot set both read_only and read_only_tools. By default, the tools of the connector can write.",
		props["read_only"].Description)
	require.Equal(t,
		"The names of the tools of the MCP server that only read, for a server that also has tools that write. "+
			"You can set read_only_tools only for an MCP connector. "+
			"Set it with endpoint, or without endpoint in an update that keeps the stored endpoint. "+
			"For an http connector, set read_only on each tool in http.tools that only reads. "+
			"You cannot set both read_only and read_only_tools.",
		props["read_only_tools"].Description)
}

// fieldsOf is the names of tool's fields, and of parameter's as "Parameters.<name>".
func fieldsOf(tool, parameter reflect.Type) []string {
	var names []string
	for field := range tool.Fields() {
		names = append(names, field.Name)
	}
	for field := range parameter.Fields() {
		names = append(names, "Parameters."+field.Name)
	}
	slices.Sort(names)
	return names
}

// setFields is the names of the fields that are not zero in any of tools, and of their
// parameters as "Parameters.<name>".
func setFields[Tool any](tools []Tool) []string {
	set := map[string]bool{}
	for _, tool := range tools {
		value := reflect.ValueOf(tool)
		for i := range value.NumField() {
			if !value.Field(i).IsZero() {
				set[value.Type().Field(i).Name] = true
			}
		}
		parameters := value.FieldByName("Parameters")
		for _, name := range parameters.MapKeys() {
			parameter := parameters.MapIndex(name)
			for i := range parameter.NumField() {
				if !parameter.Field(i).IsZero() {
					set["Parameters."+parameter.Type().Field(i).Name] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}
