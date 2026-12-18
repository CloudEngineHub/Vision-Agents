package session

import (
	"context"
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// connectorReads holds what a session's sensitive check reads: the latest definitions and the
// connection each binding opens. It keeps each connection it reads, so the open that follows opens
// the same connection and reads it only once.
type connectorReads struct {
	store.Definitions
	manager *Manager
	spec    Spec
	// latest is what readLatest read. It is nil when no open follows the check.
	latest latestDefinitions
	// selected are the connections of spec's own session bindings by alias, as the session named
	// or implied them.
	selected map[string]string
	// implied are the connections the reads implied for the session bindings of other configs.
	implied     map[bindingOf]string
	connections map[string]store.ConnectorConnection
	// held are the connections spec's own bindings are open on, by alias, set for a delegation.
	// One is weighed at its revision whatever its status, owner or broken mark now, since the session
	// keeps its tools and calls them again once it is connected.
	held map[string]string
}

// bindingOf names one binding of one config.
type bindingOf struct{ config, alias string }

func (m *Manager) connectorReads(spec Spec, definitions store.Definitions, latest latestDefinitions, selected map[string]string) *connectorReads {
	return &connectorReads{Definitions: definitions, manager: m, spec: spec, latest: latest, selected: selected,
		implied: map[bindingOf]string{}, connections: map[string]store.ConnectorConnection{}}
}

// Get returns the definition of a revision, even one marked broken. Opens checks that mark for a
// connection the session's own binding does not hold.
func (r *connectorReads) Get(ctx context.Context, customerID, id string, revision int) (store.ConnectorDefinition, error) {
	return r.manager.options.Store.ConnectorDefinitions.Get(ctx, customerID, id, revision)
}

// BindingConnection returns the connection for binding, and true when openBinding can use it. A broken
// revision is left to Opens, and a connection spec's own binding holds is true whatever its status.
func (r *connectorReads) BindingConnection(ctx context.Context, _ string, config store.AgentConfig, binding store.ConnectorBinding) (store.ConnectorConnection, bool, error) {
	id := binding.Connection.ConnectionID
	if binding.Connection.Type == selectionSession {
		if r.spec.Shared() || r.spec.MembersShared || !verifiedCaller(r.spec) {
			return store.ConnectorConnection{}, false, nil
		}
		var err error
		if id, err = r.selection(ctx, config, binding); err != nil {
			return store.ConnectorConnection{}, false, err
		}
	}
	if id == "" {
		return store.ConnectorConnection{}, false, nil
	}
	connection, err := r.connection(ctx, r.manager.options.Store.ConnectorConnections, r.spec.CustomerID, id)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return store.ConnectorConnection{}, false, nil
	}
	if err != nil {
		return store.ConnectorConnection{}, false, err
	}
	if r.holds(config, binding, id) {
		return connection, true, nil
	}
	return connection, mayUse(r.spec, binding, connection) && connection.Status == store.ConnectionConnected, nil
}

// Opens reports whether openBinding opens binding on connection, which is on an older revision
// than latest: a revision marked broken is not opened, unless spec's own binding holds it.
func (r *connectorReads) Opens(ctx context.Context, config store.AgentConfig, binding store.ConnectorBinding,
	connection store.ConnectorConnection, _ store.ConnectorDefinition) (bool, error) {
	if r.holds(config, binding, connection.ID) {
		return true, nil
	}
	_, broken, err := r.manager.options.Store.ConnectorBrokenRevisions.Get(ctx, connection.ConnectorID, connection.DefinitionRevision)
	return !broken, err
}

// holds reports whether spec's own binding is open on the connection with id.
func (r *connectorReads) holds(config store.AgentConfig, binding store.ConnectorBinding, id string) bool {
	return config.ID == r.spec.ConfigID && id == r.held[binding.Name]
}

// selection returns the connection a session binding of config uses. For spec's own config that
// is the one in selected, else the caller's only connected one. A child agent's binding uses the
// implied one, and the reads keep it, so the child's session opens it there (Spec.weighed).
func (r *connectorReads) selection(ctx context.Context, config store.AgentConfig, binding store.ConnectorBinding) (string, error) {
	own := config.ID == r.spec.ConfigID
	if id, found := r.selected[binding.Name]; own && found {
		return id, nil
	}
	id, err := r.manager.impliedSelection(ctx, r.spec, binding)
	if err != nil {
		return "", err
	}
	if own {
		r.selected[binding.Name] = id
	} else {
		r.implied[bindingOf{config.ID, binding.Name}] = id
	}
	return id, nil
}

// impliedFor returns the connection the reads implied for each session binding of config, by
// alias.
func (r *connectorReads) impliedFor(config store.AgentConfig) map[string]string {
	implied := map[string]string{}
	for _, binding := range config.Connectors {
		if id, found := r.implied[bindingOf{config.ID, binding.Name}]; found {
			implied[binding.Name] = id
		}
	}
	return implied
}

// connection is the live connection with id, read once for the check and the open.
func (r *connectorReads) connection(ctx context.Context, connections *store.ConnectorConnections, customerID, id string) (store.ConnectorConnection, error) {
	if connection, kept := r.connections[id]; kept {
		return connection, nil
	}
	connection, err := connections.Get(ctx, customerID, id)
	if err == nil {
		r.connections[id] = connection
	}
	return connection, err
}

// latestManifest is the latest manifest of a connector the session binds.
func (r *connectorReads) latestManifest(connectorID string) core.Manifest {
	return r.latest[connectorID].Manifest
}

// connectorConfig is the part of spec's agent config that the sensitive rule judges.
func (s Spec) connectorConfig() store.AgentConfig {
	return store.AgentConfig{ID: s.ConfigID, Connectors: s.ConnectorBindings,
		Sandbox: store.AgentSandbox{Provider: s.Sandbox, Options: s.SandboxOptions}}
}

// loginReads judges spec's config again before a login opens binding on connectionID, since the
// check at session start did not know that connection. The other bindings use the connections the
// session named. It reads the latest definitions again, since a revision may have come after the
// session started. It returns the reads the open goes on with. If the rule refuses, it returns that
// refusal and the login keeps waiting, as it does for a connection the session cannot use.
func (m *Manager) loginReads(ctx context.Context, spec Spec, binding store.ConnectorBinding,
	connectionID string) (*connectorReads, error) {
	latest, err := m.readLatest(ctx, spec)
	if err != nil {
		return nil, err
	}
	selected := map[string]string{}
	for _, selection := range spec.ConnectorSelections {
		selected[selection.Name] = selection.ConnectionID
	}
	selected[binding.Name] = connectionID
	reads := m.connectorReads(spec, latest, latest, selected)
	message, ok, err := sensitive.ConfigComplaint(ctx, reads, spec.CustomerID, spec.connectorConfig())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, stack.Wrap(connectorSetup(errors.New(message)))
	}
	return reads, nil
}
