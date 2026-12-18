// Package sensitive keeps a connector whose tools read private data away from tools that send
// data out, in one agent config and across a parent and the child agents it hands work to.
package sensitive

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConfigComplaint refuses a config that binds a sensitive connector, one whose manifest says
// its tools read private data, together with a tool that sends data out: a model that reads
// untrusted text could be steered into sending out what it read (AI-1545). These send data out:
//   - a binding whose connector has a source that does not say outbound: false, as one of its
//     tools may write, unless each tool it grants is in the source's read_only_tools or its
//     require_approval, which holds every call for a person to allow, and a binding with
//     sandbox set, whose code calls the connector's whole API;
//   - a sandbox that may reach the network.
//
// Only a binding's require_approval asks a person before a call is sent; the others ask
// nobody. It reads the config as it is about to be stored.
func ConfigComplaint(ctx context.Context, definitions store.OpenedDefinitions, customerID string, config store.AgentConfig) (string, bool, error) {
	latest, err := latestOf(ctx, definitions, customerID, config)
	if err != nil {
		return "", false, err
	}
	found, err := exposureOf(ctx, definitions, customerID, config, latest, latest.sensitive != nil)
	if err != nil {
		return "", false, err
	}
	if found.sensitive == nil || len(found.outbound) == 0 {
		return "", true, nil
	}
	message := fmt.Sprintf("connector binding %q binds %q, whose tools read private data, and %s can send data out "+
		"with no person's approval: take them out of this config", found.sensitive.Name, found.sensitive.ConnectorID,
		strings.Join(found.outbound, ", "))
	if len(found.unheld) > 0 {
		message += ", or add to each binding's require_approval its tools that do not only read: " +
			strings.Join(found.unheld, "; ")
	}
	return message + grantWays(found.readOnly), false, nil
}

// GraphComplaint is ConfigComplaint over a parent and its child agents taken as one config: a
// parent hands its input to each child and reads each child's answer, so what one of them
// reads may reach any other, a sibling's tools included, through the parent.
func GraphComplaint(ctx context.Context, definitions store.OpenedDefinitions, customerID string, configs []store.AgentConfig) (string, bool, error) {
	latest := make([]latestDefinitions, len(configs))
	anySensitive := false
	for i, config := range configs {
		var err error
		if latest[i], err = latestOf(ctx, definitions, customerID, config); err != nil {
			return "", false, err
		}
		anySensitive = anySensitive || latest[i].sensitive != nil
	}
	var sensitive *store.ConnectorBinding
	var holder string
	var outbound, unheld, readOnly []string
	for i, config := range configs {
		found, err := exposureOf(ctx, definitions, customerID, config, latest[i], anySensitive)
		if err != nil {
			return "", false, err
		}
		if found.sensitive != nil {
			sensitive, holder = found.sensitive, config.Name
		}
		for _, out := range found.outbound {
			outbound = append(outbound, fmt.Sprintf("%s of the agent %q", out, config.Name))
		}
		for _, tools := range found.unheld {
			unheld = append(unheld, ofAgent(config.Name, tools))
		}
		for _, way := range found.readOnly {
			readOnly = append(readOnly, ofAgent(config.Name, way))
		}
	}
	if sensitive == nil || len(outbound) == 0 {
		return "", true, nil
	}
	message := fmt.Sprintf("the agent %q's connector binding %q binds %q, whose tools read private data, and %s "+
		"can send data out with no person's approval, and a parent and its child agents pass on to each other "+
		"what they read: take them out of these agents", holder, sensitive.Name, sensitive.ConnectorID,
		strings.Join(outbound, ", "))
	if len(unheld) > 0 {
		message += ", or add to each binding's require_approval its tools that do not only read: " +
			strings.Join(unheld, "; ")
	}
	return message + grantWays(readOnly), false, nil
}

// ofAgent prefixes a binding's text with the agent it belongs to.
func ofAgent(agent, text string) string {
	return fmt.Sprintf("the agent %q's %s", agent, text)
}

// grantWays ends a refusal with one way out for each binding that could grant only its read-only tools.
func grantWays(ways []string) string {
	var message string
	for _, way := range ways {
		message += ", or grant " + way
	}
	return message
}

// exposure is what the rule weighs in one config: the sensitive binding, what may send data out,
// the tools a require_approval would hold, and the read-only tools a wildcard could be replaced by.
type exposure struct {
	sensitive *store.ConnectorBinding
	outbound  []string
	unheld    []string
	readOnly  []string
}

// latestDefinitions holds the latest definition of each binding of one config, in binding order
// (nil when the connector has none), and the config's sensitive binding.
type latestDefinitions struct {
	definitions []*store.ConnectorDefinition
	sensitive   *store.ConnectorBinding
}

func latestOf(ctx context.Context, definitions store.Definitions, customerID string, config store.AgentConfig) (latestDefinitions, error) {
	latest := latestDefinitions{definitions: make([]*store.ConnectorDefinition, len(config.Connectors))}
	for i, binding := range config.Connectors {
		definition, err := definitions.Latest(ctx, customerID, binding.ConnectorID)
		// A forced connector delete leaves its bindings behind (store.refuseUndefined), and
		// a binding to a connector with no definition opens nothing.
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			continue
		}
		if err != nil {
			return latestDefinitions{}, err
		}
		latest.definitions[i] = &definition
		if definition.Manifest.Sensitive {
			latest.sensitive = &config.Connectors[i]
		}
	}
	return latest, nil
}

// exposureOf weighs each binding at its connector's latest revision. When opened is set, it weighs
// a binding that sends nothing out there again at its connection's revision, since a session opens
// the binding at that revision.
func exposureOf(ctx context.Context, definitions store.OpenedDefinitions, customerID string, config store.AgentConfig,
	latest latestDefinitions, opened bool) (exposure, error) {
	found := exposure{sensitive: latest.sensitive}
	for i, binding := range config.Connectors {
		definition := latest.definitions[i]
		if definition == nil {
			continue
		}
		name := fmt.Sprintf("connector binding %q", binding.Name)
		manifests := []core.Manifest{definition.Manifest}
		tools, sends := bindingSendsOut(binding, definition.Manifest)
		if !sends && opened {
			older, ok, err := openedDefinition(ctx, definitions, customerID, config, binding, *definition)
			if err != nil {
				return exposure{}, err
			}
			if ok {
				name = fmt.Sprintf("connector binding %q (its connection uses revision %d of %q)", binding.Name,
					older.Revision, binding.ConnectorID)
				manifests = []core.Manifest{older.Manifest, definition.Manifest}
				tools, sends = bindingSendsOut(openedAt(binding, older.Manifest), older.Manifest)
			}
		}
		if !sends {
			continue
		}
		found.outbound = append(found.outbound, name)
		if len(tools) > 0 {
			found.unheld = append(found.unheld, fmt.Sprintf("%q %s", binding.Name, strings.Join(tools, ", ")))
		}
		if names := readOnlyInstead(binding, tools, manifests...); len(names) > 0 {
			found.readOnly = append(found.readOnly, fmt.Sprintf("%q only its read-only tools, by name: %s",
				binding.Name, quoteAll(names)))
		}
	}
	if config.Sandbox.Provider != "" && !config.Sandbox.Options.Isolated() {
		found.outbound = append(found.outbound, "the sandbox's network access")
	}
	return found, nil
}

// openedAt drops the http tools that binding pins at a digest manifest does not list, since a
// session that opens the binding at manifest's revision does not offer them (httpsource.Source.Open).
// It keeps one that another source of that revision may send, since that source may offer a
// tool of the same name.
func openedAt(binding store.ConnectorBinding, manifest core.Manifest) store.ConnectorBinding {
	source := core.HTTPSource(manifest.ToolSources)
	if source == nil {
		return binding
	}
	binding.Tools = slices.DeleteFunc(slices.Clone(binding.Tools), func(grant store.ToolGrant) bool {
		index := slices.IndexFunc(source.HTTPTools, func(tool core.HTTPTool) bool { return tool.Name == grant.Name })
		if grant.SchemaDigest == "" || index < 0 {
			return false
		}
		digest, err := httpsource.ToolSchemaDigest(source.HTTPTools[index])
		return err == nil && digest != grant.SchemaDigest && !slices.ContainsFunc(manifest.ToolSources, func(other core.SourceRule) bool {
			return other.Kind != core.SourceKindHTTP && other.SendsOutTool(grant.Name)
		})
	})
	return binding
}

// openedDefinition returns the definition of the revision a binding's connection is on, when that
// revision does not read as the latest (core.Manifest.ReadsAsConnection). One that does differs
// only in fields no connection reads from its own revision, such as outbound and read_only_tools,
// which the rule reads from the latest revision.
// It returns none when no connection is known, when the connection belongs to another connector,
// or when that revision has no definition, since a session opens none of these.
func openedDefinition(ctx context.Context, definitions store.OpenedDefinitions, customerID string, config store.AgentConfig,
	binding store.ConnectorBinding, latest store.ConnectorDefinition) (store.ConnectorDefinition, bool, error) {
	connection, found, err := definitions.BindingConnection(ctx, customerID, config, binding)
	if err != nil || !found || connection.ConnectorID != binding.ConnectorID || connection.DefinitionRevision == latest.Revision {
		return store.ConnectorDefinition{}, false, err
	}
	opens, err := definitions.Opens(ctx, config, binding, connection, latest)
	if err != nil || !opens {
		return store.ConnectorDefinition{}, false, err
	}
	definition, err := definitions.Get(ctx, customerID, binding.ConnectorID, connection.DefinitionRevision)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return store.ConnectorDefinition{}, false, nil
	}
	if err != nil {
		return store.ConnectorDefinition{}, false, err
	}
	return definition, !definition.Manifest.ReadsAsConnection(latest.Manifest), nil
}

// bindingSendsOut reports whether a binding grants a tool that may send data out with no approval,
// and lists those tools or patterns. A binding with sandbox set always sends out. A tool sends out
// when any source may send it, unless the binding grants it by name and read_only_tools lists it,
// or require_approval holds it. A pattern with a wildcard sends out if any source may, unless
// require_approval holds everything it matches. A pattern with no wildcard is judged as the one
// tool it names.
func bindingSendsOut(binding store.ConnectorBinding, manifest core.Manifest) ([]string, bool) {
	if binding.Sandbox {
		return nil, true
	}
	var unheld []string
	if binding.ToolPatterns != nil {
		if !slices.ContainsFunc(manifest.ToolSources, core.SourceRule.SendsOut) {
			return nil, false
		}
		for _, pattern := range grantedPatterns(binding) {
			sends := !holdsPattern(binding, pattern)
			if !hasWildcard(pattern) {
				sends = grantSendsOutUnheld(binding, manifest, store.ToolGrant{Name: pattern})
			}
			if sends {
				unheld = append(unheld, pattern)
			}
		}
		return unheld, len(unheld) > 0
	}
	for _, tool := range binding.Tools {
		if grantSendsOutUnheld(binding, manifest, tool) {
			unheld = append(unheld, tool.Name)
		}
	}
	return unheld, len(unheld) > 0
}

// readOnlyInstead lists, in manifest order, the read-only tools that a binding with a wildcard could
// grant by name instead. It lists none when the binding has no wildcard. The CLI syncs an agent.yaml
// entry with no tools list as "*", which is a wildcard. The names come from the first manifest, and
// a name is listed only if it sends nothing out at every manifest given.
func readOnlyInstead(binding store.ConnectorBinding, unheld []string, manifests ...core.Manifest) []string {
	if binding.ToolPatterns == nil || !slices.ContainsFunc(unheld, hasWildcard) {
		return nil
	}
	var names []string
	for _, source := range manifests[0].ToolSources {
		for _, name := range source.ReadOnlyTools {
			if !hasWildcard(name) && !slices.Contains(names, name) && !slices.ContainsFunc(manifests, func(manifest core.Manifest) bool {
				return GrantSendsOut(manifest, store.ToolGrant{Name: name})
			}) {
				names = append(names, name)
			}
		}
	}
	return names
}

// grantedPatterns are the tool patterns a pattern binding grants. An empty list is "*", since a
// session offers every tool for it (core.Offered).
func grantedPatterns(binding store.ConnectorBinding) []string {
	if len(*binding.ToolPatterns) == 0 {
		return []string{"*"}
	}
	return *binding.ToolPatterns
}

// quoteAll writes each name in quotes, so a name with a comma in it is not read as two.
func quoteAll(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	return strings.Join(quoted, ", ")
}

// hasWildcard reports whether the pattern has a character that path.Match treats as special.
func hasWildcard(pattern string) bool {
	return strings.ContainsAny(pattern, `*?[\`)
}

// grantSendsOutUnheld reports whether the granted tool may send data out and the binding's
// require_approval does not hold it.
func grantSendsOutUnheld(binding store.ConnectorBinding, manifest core.Manifest, grant store.ToolGrant) bool {
	return GrantSendsOut(manifest, grant) && !binding.RequiresApproval(grant.Name)
}

// GrantSendsOut reports whether the tool that grant names may send data out of the conversation
// (core.Manifest.SendsOutTool), with an http tool judged as the grant pins it: a session opens
// one only at the digest its grant pins (httpsource.Source.Open), and the digest covers its
// method, path and read_only (httpsource.ToolSchemaDigest). So an http tool that only reads at
// the latest revision still sends out when the grant pins no digest, which a session pins on
// first use at the revision its connection is on, or another revision's, such as a POST that
// revision 2 turned into a read-only GET while a connection stays on revision 1 (AI-3675). An
// mcp tool is judged at the latest revision alone while the connection's revision reads as the
// latest (openedDefinition), as its read_only_tools then say what the server's tool does.
func GrantSendsOut(manifest core.Manifest, grant store.ToolGrant) bool {
	if source := core.HTTPSource(manifest.ToolSources); source != nil {
		for _, tool := range source.HTTPTools {
			if tool.Name != grant.Name {
				continue
			}
			// The digest is JSON of strings and maps, which always encodes: an error is no
			// digest, which pins nothing.
			digest, err := httpsource.ToolSchemaDigest(tool)
			if err != nil || digest != grant.SchemaDigest {
				return true
			}
		}
	}
	return manifest.SendsOutTool(grant.Name)
}

// holdsPattern reports whether the binding's require_approval holds every tool a tool pattern
// matches: an entry does when it matches the pattern as written and has no wildcard or escape
// but *, such as * or create_* for create_*, as each * then also matches what the pattern's
// wildcards stand for. An entry's ? or class matches one character where the pattern's * may
// stand for several, an escaped \* only the pattern's own *, and the pattern's class may stand
// for a / that no * matches, so none of them is taken to hold the pattern.
func holdsPattern(binding store.ConnectorBinding, pattern string) bool {
	if strings.Contains(pattern, "[") {
		return false
	}
	return slices.ContainsFunc(binding.RequireApproval, func(entry string) bool {
		matched, _ := path.Match(entry, pattern)
		return matched && !strings.ContainsAny(entry, `?[\`)
	})
}
