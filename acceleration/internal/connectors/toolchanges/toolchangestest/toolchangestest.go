// Package toolchangestest reads the changed-tool alert for the tests of the packages that count
// into it.
package toolchangestest

import (
	"crypto/rand"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/alerts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges"
)

// NewConnectorID is a built-in connector id that no other test counts under. The counter is the
// process's, so each test reads only a connector of its own.
func NewConnectorID() string {
	return "changed" + strings.ToLower(rand.Text())
}

// BuiltIn is the manifest of the built-in connector id, whose MCP endpoint it writes out in full,
// so its changed tools are counted.
func BuiltIn(id string) core.Manifest {
	return core.Manifest{ID: id, Endpoints: map[string]string{core.SourceKindMCP: "https://mcp.example.com/mcp"},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP}}}
}

// Held is what a new changed-tool alert holds now for connector's tools: every count so far.
func Held(connector string) map[string]map[string]any {
	return HeldAt(toolchanges.Alert(time.Hour), time.Now(), connector)
}

// HeldAt is what alert holds at now for connector's tools.
func HeldAt(alert alerts.Condition, now time.Time, connector string) map[string]map[string]any {
	held := map[string]map[string]any{}
	for item, numbers := range alert.Items(now) {
		if strings.HasPrefix(item, connector+"/") {
			held[item] = numbers
		}
	}
	return held
}
