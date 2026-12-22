// Package toolchanges counts the tools of built-in connectors that a provider changed, and
// raises the alert that asks Stream to review each change.
package toolchanges

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/alerts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// labels name the item the alert is about. The digest is not one, since Slack's digests differ
// for each signed-in user and would add a series per user.
var labels = []string{"connector", "tool"}

var changed = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "connector_tool_changed_total",
	Help: "Times a session or a validate found a tool of a built-in connector that its provider lists " +
		"with another schema digest than the connection pinned",
}, labels)

// toolName is MCP's rule for a tool name (2025-11-25, «Tool Names»): 1 to 128 letters, digits,
// "_", "-" and ".". A name outside it is not counted, since it could be a label of any length.
var toolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// Count counts each of tools as changed for the built-in connector of manifest: its provider
// lists them with another schema digest than the connection pinned. It counts nothing when the
// app picks the server, because that server names the tools and the labels would have no bound.
// The app picks it for a custom connector, and for a built-in whose tool source endpoint takes
// a value from the connection. A tool that an http source of the manifest defines is not counted
// either: Stream wrote it, so a provider cannot have changed it.
func Count(manifest core.Manifest, tools []string) {
	if strings.HasPrefix(manifest.ID, core.CustomPrefix) || !fixedEndpoints(manifest) {
		return
	}
	for _, tool := range tools {
		if toolName.MatchString(tool) && !writtenByManifest(manifest, tool) {
			changed.WithLabelValues(manifest.ID, tool).Inc()
		}
	}
}

// writtenByManifest reports whether an http source of manifest defines the tool name. A name
// that an MCP source lists too is left out, since the manifest's own tool is the one it names.
func writtenByManifest(manifest core.Manifest, name string) bool {
	return slices.ContainsFunc(manifest.ToolSources, func(source core.SourceRule) bool {
		return source.Kind == core.SourceKindHTTP &&
			slices.ContainsFunc(source.HTTPTools, func(tool core.HTTPTool) bool { return tool.Name == name })
	})
}

// fixedEndpoints reports whether manifest writes each tool source's endpoint out in full, for
// every scheme. A placeholder takes a value from the connection, such as an input's host.
func fixedEndpoints(manifest core.Manifest) bool {
	sets := append([]map[string]string{manifest.Endpoints}, slices.Collect(maps.Values(manifest.SchemeEndpoints))...)
	for _, source := range manifest.ToolSources {
		for _, endpoints := range sets {
			if strings.Contains(endpoints[source.Endpoint], "{") {
				return false
			}
		}
	}
	return true
}

// Alert returns the alert for changed built-in tools: one alert per connector and tool, at most
// once per limit. It is a warning because the tool is only left out until someone approves its
// new schema or connects again.
func Alert(limit time.Duration) alerts.Condition {
	return alerts.Condition{Name: "connector_tool_changed", Level: alerts.Warn,
		Items: alerts.IncreasedPer(changed, limit, labels, nil),
		Describe: func(string) string {
			return "the provider changed this built-in tool's description or input schema, so sessions stop " +
				"offering it on connections that pinned or granted the old one; review the change"
		}}
}
