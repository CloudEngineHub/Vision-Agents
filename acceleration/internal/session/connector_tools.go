package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Connectors is the connector layer a session calls tools through: the registry's schemes
// and tool sources, and each connection's outbound client (core.Transports), which applies
// the resolver's credential, the scheme and the egress policy to every request.
type Connectors struct {
	Registry   core.Registry
	Transports *core.Transports
	// Consents begins a consent for the caller's own connection when a tool call needs one
	// (connector_login.go). Nil leaves such a binding out of the session, as it was before.
	Consents Consents
	// Limiter holds a connector's calls after its provider answered 429, until Retry-After
	// passes. Nil, as without Redis, limits nothing.
	Limiter *core.Limiter
	// Resolver hands a sandbox binding's credential to the sandbox's broker. Nil gives no
	// sandbox binding a credential.
	Resolver core.Resolver
	// ApprovalWait is how long a call held for its person's approval waits for them. Zero is
	// approvalWait, ten minutes; a test sets less.
	ApprovalWait time.Duration
	// LoginPoll is how often a waiting login or approval checks the store / reply state. Zero is
	// loginPoll, three seconds; a test sets less.
	LoginPoll time.Duration
}

// defaultConnectorTimeout bounds one connector tool call whose binding sets no timeout_ms.
// 5 s is the prototype's defaultConnectorToolTimeout (internal/session/connector_tools.go:19
// on codex/connector-support at cf62af0d), which gives no reason for it: unverified. A
// binding may set 1 to 30000 ms (api.AgentConnectorBinding.TimeoutMs).
const defaultConnectorTimeout = 5 * time.Second

// The two ways a binding picks its connection, as store.ConnectionBinding.Type holds them
// (api.AgentConnectorSelectionType).
const (
	selectionFixed   = store.ConnectionFixed
	selectionSession = "session"
)

// Why a binding was left out of a session: ConnectorUnavailable.Reason, and the reason a
// required binding fails the session with. Stable codes for a program to branch on; none
// names a credential or says whose a connection is.
const (
	// unavailableNoSelection: a session binding the caller picked no connection for, and does
	// not have exactly one connected connection to the connector of (impliedSelection).
	unavailableNoSelection = "no_selection"
	// unavailableShared: a session binding in a conversation more than one verified person
	// writes in (Spec.Shared), which uses the app's connections only.
	unavailableShared = "shared_session"
	// unavailableUnverified: a session binding, and a caller whose name nobody vouched for.
	unavailableUnverified = "caller_unverified"
	// unavailableConnection: no live connection by that id that the binding may use. One code
	// for a missing connection and for another person's, so it says nothing of whose an id is.
	// A custom connector deleted while the session opens gets it too: a forced delete deletes
	// its connections with it (store.ConnectorDefinitions.Delete).
	unavailableConnection = "connection_unavailable"
	// unavailableProvider: the connection is to another connector than the binding names.
	unavailableProvider = "provider_mismatch"
	// unavailableReauthorize: the provider no longer takes the connection's credential, or the
	// connection reads a definition revision a later one marked broken.
	unavailableReauthorize = "needs_reauthorization"
	// unavailableCredentialRejected: the provider no longer takes the token or key a
	// core.Static scheme holds (AI-990), or the connection that holds one reads a definition
	// revision a later one marked broken (AI-1002). Only saving its credentials again helps,
	// never a consent.
	unavailableCredentialRejected = "credential_rejected"
	// unavailableNotConnected: the connection has no credential yet, or was disconnected.
	unavailableNotConnected = "not_connected"
	// unavailableOpenFailed: the provider could not be reached or listed nothing, or this
	// deployment has connectors off.
	unavailableOpenFailed = "open_failed"
	// unavailableTool: the provider no longer offers a granted tool with the schema it was
	// granted against, or for a grant by name or a pattern match, pinned at for the connection
	// (pinGrants, patternGrants). The tools it still offers are kept. A tool the connector's
	// manifest leaves out for a scope it never asks for (AI-1394) is not offered either, nor is
	// one that needs a scope outside the app's scope subset or the connection's grant.
	unavailableTool = "tool_unavailable"
	// unavailableDropped: a fork's or a reopened chat's selection for an alias its config no
	// longer declares as a session binding.
	unavailableDropped = "selection_dropped"
	// unavailableSandbox: a required binding with sandbox set, whose connection was saved on
	// a connector revision without a sandbox block.
	unavailableSandbox = "sandbox_unavailable"
)

// ErrConnectorSetup marks a session refused because of what the agent config binds. Its message
// names a binding or a connector id, which are the app's settings, so the API shows it only to
// server-side callers and gives a device a fixed sentence.
var ErrConnectorSetup = errors.New("session: the agent config's connector bindings refuse this session")

// connectorSetup marks err as ErrConnectorSetup and as ErrInvalid without changing its message.
func connectorSetup(err error) error { return invalid(marked{err, ErrConnectorSetup}) }

// ErrConnectorAccount is a session refused because the end user's own connection for a required
// binding is missing or has to be connected again. The text names the binding, as
// ErrConnectorSetup's does, but the end user can fix this one, so the API tells a device to
// connect the account.
var ErrConnectorAccount = errors.New("session: the end user's own connection for a required connector binding needs connecting")

// accountReasons are the reasons a required session binding fails for that the end user fixes
// by connecting or reconnecting their own account.
var accountReasons = []string{unavailableNoSelection, unavailableReauthorize, unavailableCredentialRejected, unavailableNotConnected}

// requiredRefusal marks err, a required binding's refusal for reason, as ErrConnectorAccount when
// the binding uses the end user's own connection and the user can fix reason, and otherwise as
// ErrConnectorSetup. A fixed binding's connection is the app's, so its user cannot fix it.
func requiredRefusal(binding store.ConnectorBinding, reason string, err error) error {
	if binding.Connection.Type == selectionSession && slices.Contains(accountReasons, reason) {
		return invalid(marked{err, ErrConnectorAccount})
	}
	return connectorSetup(err)
}

// unavailableWhy is each reason in words, for the error a required binding fails with.
var unavailableWhy = map[string]string{
	unavailableNoSelection: "connector_bindings of the session has no connection for it",
	unavailableShared:      "more than one person writes in the conversation, and such a conversation uses only the connections of the app",
	unavailableUnverified:  "it uses the connection of the caller, and the caller is anonymous, a guest or a backend that acts for no user",
	unavailableConnection:  "the connection does not exist, or the binding cannot use it",
	unavailableProvider:    "the connection is for a different connector",
	unavailableReauthorize: "the provider does not accept the credential of the connection now: reconnect the connection",
	unavailableCredentialRejected: "the provider rejected the token or key of the connection, or the connector revision of the " +
		"connection is marked as broken: save the credentials again with PUT /v1/agents/connections/{id}/credentials",
	unavailableNotConnected: "the connection is not connected",
	unavailableOpenFailed:   "the list of its tools is not available",
	unavailableTool: "the provider does not offer a granted tool with the schema of the grant now, " +
		"or a granted tool needs a scope that the connector does not ask for, that the app does not ask for, " +
		"or that the connection was not granted",
	unavailableSandbox: "the connector revision of its connection gives no access to a sandbox: reconnect the connection",
}

// attachConnectors opens the connector bindings the session may use and returns the
// dispatcher over their tools, the tools, and why each optional binding was left out. A
// required binding that cannot be used fails the session with why. The dispatcher is nil when
// the config binds nothing.
//
// A selection for an alias the config does not declare as a session binding fails the session,
// since the caller asked for something it cannot have. A fork, or a chat reopened from what
// it chose before (Spec.Reopened), drops it from spec instead, with an event, so the new row
// does not keep it: both re-resolve the earlier selections against the config as it is now
// and the principal asking. Example: a chat opened with crm, whose config dropped crm since,
// is answered without it.
func (m *Manager) attachConnectors(ctx context.Context, spec *Spec) (*dispatcher, []harness.Tool, []ConnectorUnavailable, error) {
	selected, unavailable, err := selections(*spec)
	if err != nil {
		return nil, nil, nil, err
	}
	// A new slice, since the one a fork holds is its parent's.
	var kept []ConnectorSelection
	for _, selection := range spec.ConnectorSelections {
		if _, found := selected[selection.Name]; found {
			kept = append(kept, selection)
		}
	}
	spec.ConnectorSelections = kept
	maps.Copy(selected, spec.weighed)
	if len(spec.ConnectorBindings) == 0 {
		return nil, nil, unavailable, nil
	}
	// The dispatcher reads the config again before every call, so a binding is only ever
	// one a stored config still holds.
	if spec.ConfigID == "" {
		return nil, nil, nil, stack.Wrap(errors.New("session: connector bindings come from a stored agent config, and this session names none"))
	}
	// A config stored past a config write's check, as one stored before the rule held was,
	// opens no session while it breaks the rule alone.
	latest, err := m.readLatest(ctx, *spec)
	if err != nil {
		return nil, nil, nil, err
	}
	config := spec.connectorConfig()
	reads := m.connectorReads(*spec, latest, latest, selected)
	if message, ok, err := sensitive.ConfigComplaint(ctx, reads, spec.CustomerID, config); err != nil {
		return nil, nil, nil, err
	} else if !ok {
		return nil, nil, nil, stack.Wrap(connectorSetup(errors.New(message)))
	}
	if message, ok := latest.ownerComplaint(spec.ConnectorBindings); !ok {
		return nil, nil, nil, stack.Wrap(connectorSetup(errors.New(message)))
	}
	d := &dispatcher{store: m.options.Store, spec: *spec, routes: map[string]route{}, invocations: m.invocations,
		limiter: m.options.Connectors.Limiter, slots: &m.slots, logger: m.logger, held: &heldConnections{byAlias: map[string]string{}},
		approvals: approvals{wait: m.options.Connectors.ApprovalWait, poll: m.options.Connectors.LoginPoll,
			permissions: m.options.Permissions}}
	// Opened on the context a call runs on (dispatcher.correlated): a refresh while the tools
	// are listed is audited as one during a call is, with no request or session id for an
	// incognito session. The MCP client keeps the values of the context it connected on for
	// what it sends outside a call, the standalone stream and the DELETE that Close sends
	// (connCtx, xcontext.Detach, in go-sdk v1.8.0 mcp/streamable.go:2074 and :2782), so this
	// covers those too.
	opening := d.correlated(ctx)
	for _, binding := range spec.ConnectorBindings {
		selection, err := reads.selection(opening, config, binding)
		if err != nil {
			d.Close()
			return nil, nil, nil, err
		}
		reason, err := m.openBinding(opening, *spec, binding, selection, reads, d)
		if err != nil {
			d.Close()
			return nil, nil, nil, err
		}
		if reason == "" {
			continue
		}
		// A required binding is used without a tool whose schema changed, as an optional one is.
		if binding.Required && (reason != unavailableTool || !d.onlyLeftOut(binding)) {
			d.Close()
			return nil, nil, nil, stack.Wrap(requiredRefusal(binding, reason, fmt.Errorf("the required connector binding %q cannot be used (reason %q) because %s",
				binding.Name, reason, unavailableWhy[reason])))
		}
		m.logger.Warn("opening the session without a connector", "connector", binding.Name, "reason", reason)
		unavailable = append(unavailable, ConnectorUnavailable{Name: binding.Name, ConnectorID: binding.ConnectorID, Reason: reason})
		if !m.offerLogin(ctx, *spec, binding, reason, selection, d) {
			continue
		}
		if err := m.lateGrant(opening, *spec, binding, d); err != nil {
			d.Close()
			return nil, nil, nil, err
		}
	}
	return d, d.tools, unavailable, nil
}

// latestDefinitions are the latest definitions of a session's connectors by id, read once when
// the session opens. A connector that a forced delete removed has none.
type latestDefinitions map[string]store.ConnectorDefinition

// readLatest reads the latest definition of each connector that spec binds.
func (m *Manager) readLatest(ctx context.Context, spec Spec) (latestDefinitions, error) {
	latest := latestDefinitions{}
	for _, binding := range spec.ConnectorBindings {
		// A config may bind one connector under two aliases.
		if _, seen := latest[binding.ConnectorID]; seen {
			continue
		}
		definition, err := m.options.Store.ConnectorDefinitions.Latest(ctx, spec.CustomerID, binding.ConnectorID)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			continue
		}
		if err != nil {
			return nil, err
		}
		latest[binding.ConnectorID] = definition
	}
	return latest, nil
}

// Latest serves the sensitive check from what readLatest read, so the check reads nothing again.
func (l latestDefinitions) Latest(_ context.Context, _, id string) (store.ConnectorDefinition, error) {
	definition, found := l[id]
	if !found {
		return store.ConnectorDefinition{}, store.ErrNoConnectorDefinition
	}
	return definition, nil
}

// ownerComplaint names a binding whose connection.type needs an owner its connector does not
// take. The session is refused even for an optional binding, since only a fix of the config helps.
func (l latestDefinitions) ownerComplaint(bindings []store.ConnectorBinding) (string, bool) {
	for _, binding := range bindings {
		definition, found := l[binding.ConnectorID]
		if !found {
			continue
		}
		if message, ok := definition.Manifest.OwnerComplaint(binding.ConnectorID, binding.Name, binding.Connection.Type); !ok {
			return message, false
		}
	}
	return "", true
}

// impliedSelection is the connection a session binding the session named none for uses: the
// verified caller's one connected connection to the binding's connector, of the session's
// customer (Kanat's decision of 2026-10-09, AI-994), so an app that creates sessions without
// connector_bindings, as it did before connectors, needs no new login after the plugin rows
// move. Empty with none, or with more than one, which the caller has to choose between; a
// connection pending, needing reauthorization or disconnected is not counted, since only a
// connected one opens without a login. Not kept as the session's selection: a fork or a
// reopened chat implies again from the connections as they are then. Nothing is implied for
// a fixed binding, a shared conversation, an unverified caller, or with connectors off.
//
// A session the router opens itself implies the same way (Kanat's decision of 2026-10-09,
// AI-1000): for an MCP event, nobody, since it opens as the app (mcpevents.Service.run);
// for a channel message, the number that wrote, as phone:+E164, or the user it was linked to
// (channels.Service.answer). Pinned by api.RouterOpenedConnectorsSuite.
//
// Example: Alice's only connected Linear connection is the one the plugin migration moved, so
// a session of a config binding linear as session opens on it with no connector_bindings.
// Once she connects a second Linear account, a session has to name one.
func (m *Manager) impliedSelection(ctx context.Context, spec Spec, binding store.ConnectorBinding) (string, error) {
	if binding.Connection.Type != selectionSession || spec.Shared() || spec.MembersShared || !verifiedCaller(spec) ||
		m.options.Store == nil || m.options.Connectors.Transports == nil {
		return "", nil
	}
	// Limit 1 lists at most two, enough to tell one from more than one.
	connected, err := m.options.Store.ConnectorConnections.Select(ctx, spec.CustomerID, store.ConnectionFilter{
		OwnerType: store.OwnerUser, OwnerID: spec.Caller.UserID, ConnectorID: binding.ConnectorID,
		Status: store.ConnectionConnected, Limit: 1,
	})

	if err != nil || len(connected) != 1 {
		return "", err
	}
	m.logger.Debug("a session binding uses the caller's only connected connection", "connector", binding.Name,
		"connection", connected[0].ID)
	return connected[0].ID, nil
}

// selections are the caller's connections by alias. One for an alias the config does not
// declare as a session binding is refused, and on a fork or a reopened chat dropped with an
// event.
func selections(spec Spec) (map[string]string, []ConnectorUnavailable, error) {
	selected := make(map[string]string, len(spec.ConnectorSelections))
	var dropped []ConnectorUnavailable
	for _, selection := range spec.ConnectorSelections {
		if selection.Name == "" || selection.ConnectionID == "" {
			return nil, nil, stack.Wrap(invalid(errors.New("each item of connector_bindings must have name and connection_id")))
		}
		if _, twice := selected[selection.Name]; twice {
			return nil, nil, stack.Wrap(invalid(fmt.Errorf("the binding %q is in connector_bindings more than once", quote.Value(selection.Name))))
		}
		binding, bound := spec.binding(selection.Name)
		if bound && binding.Connection.Type == selectionSession {
			selected[selection.Name] = selection.ConnectionID
			continue
		}
		switch {
		case spec.ForkedFrom != "" || !spec.Reopened.IsZero():
			connectorID := ""
			if bound {
				connectorID = binding.ConnectorID
			}
			dropped = append(dropped, ConnectorUnavailable{Name: selection.Name, ConnectorID: connectorID, Reason: unavailableDropped})
		case bound:
			return nil, nil, stack.Wrap(connectorSetup(fmt.Errorf("the connector binding %q has a fixed connection in the agent config: "+
				"remove the binding from connector_bindings", quote.Value(selection.Name))))
		default:
			return nil, nil, stack.Wrap(connectorSetup(fmt.Errorf("the agent config has no connector binding %q", quote.Value(selection.Name))))
		}
	}
	return selected, dropped, nil
}

// openBinding opens one binding's tools into d, or returns why it cannot be used. An error refuses
// the session: a store failure, or a fixed connection with an owner the connector does not take.
func (m *Manager) openBinding(ctx context.Context, spec Spec, binding store.ConnectorBinding, selection string,
	reads *connectorReads, d *dispatcher) (string, error) {
	id := binding.Connection.ConnectionID
	if binding.Connection.Type == selectionSession {
		switch {
		// Every member reads what a member's own connection returns, as in a thread channel.
		case spec.Shared() || spec.MembersShared:
			return unavailableShared, nil
		case !verifiedCaller(spec):
			return unavailableUnverified, nil
		case selection == "":
			return unavailableNoSelection, nil
		}
		id = selection
	}
	registry, transports := m.options.Connectors.Registry, m.options.Connectors.Transports
	if m.options.Store == nil || transports == nil {
		m.logger.Warn("a connector binding cannot be opened: connectors are off on this deployment", "connector", binding.Name)
		return unavailableOpenFailed, nil
	}
	connection, err := reads.connection(ctx, m.options.Store.ConnectorConnections, spec.CustomerID, id)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return unavailableConnection, nil
	}
	if err != nil {
		return "", err
	}
	// ownerComplaint has refused a binding type the connector does not take, so a fixed binding here
	// can hold only a user connection of an app-only connector. A session binding's connection is checked by mayUse.
	if manifest := reads.latestManifest(binding.ConnectorID); binding.Connection.Type == selectionFixed && !manifest.AllowsOwner(connection.OwnerType) {
		return "", stack.Wrap(connectorSetup(fmt.Errorf("%s: set connection.connection_id of the connector binding %q to an app connection",
			manifest.OwnerRule(binding.ConnectorID), quote.Value(binding.Name))))
	}
	if !mayUse(spec, binding, connection) {
		return unavailableConnection, nil
	}
	if connection.ConnectorID != binding.ConnectorID {
		return unavailableProvider, nil
	}
	switch connection.Status {
	case store.ConnectionConnected:
	case store.ConnectionNeedsReauthorization:
		if none.SavedAgain(registry.Schemes, connection.AuthScheme) {
			return unavailableCredentialRejected, nil
		}
		return unavailableReauthorize, nil
	default:
		return unavailableNotConnected, nil
	}
	scheme, found := registry.Schemes[connection.AuthScheme]
	if !found {
		m.logger.Warn("a connector binding cannot be opened: no such scheme", "connector", binding.Name, "scheme", connection.AuthScheme)
		return unavailableOpenFailed, nil
	}
	definition, err := m.options.Store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return unavailableConnection, nil
	}
	if err != nil {
		return "", err
	}
	// The resolver gives a connection on a revision marked broken no credential, so it is
	// one that needs a reconnect: a binding of the caller's own waits for their login, whose
	// consent runs on the latest revision. A token or key has no consent: saving it again
	// moves it (AI-1002), so it is left out as a rejected one is.
	_, broken, err := m.options.Store.ConnectorBrokenRevisions.Get(ctx, connection.ConnectorID, connection.DefinitionRevision)
	if err != nil {
		return "", err
	}
	if broken {
		if none.SavedAgain(registry.Schemes, connection.AuthScheme) {
			return unavailableCredentialRejected, nil
		}
		return unavailableReauthorize, nil
	}
	manifest, err := definition.Resolve(connection.AuthScheme, connection.Inputs, connection.Metadata)
	if err != nil {
		m.logger.Warn("a connector binding cannot be opened", "connector", binding.Name, "error", err)
		return unavailableOpenFailed, nil
	}
	subset, err := m.options.Store.ConnectorScopeSubsets.Asked(ctx, connection.CustomerID, connection.ConnectorID, manifest.Scopes)
	if err != nil {
		return "", err
	}
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	resolved := core.ResolvedBinding{
		// No Timeout: the dispatcher bounds every call itself, the one envelope for every
		// source.
		Binding:    core.Binding{Name: binding.Name, ConnectorID: binding.ConnectorID, Selection: binding.Connection.Type, ConnectionID: connection.ID, Required: binding.Required},
		Connection: coreConnection(connection),
		Manifest:   manifest,
		HTTP:       transports.Client(ref, scheme),
	}
	resolved.Connection.ScopeSubset = subset
	var grants []core.ToolGrant
	var patternMiss []string
	digests := make(map[string]string, len(binding.Tools))
	if binding.ToolPatterns != nil {
		var reason string
		grants, patternMiss, reason, err = m.patternGrants(ctx, binding, connection, resolved, reads.latestManifest(binding.ConnectorID))
		if reason != "" || err != nil {
			return reason, err
		}
		toolchanges.Count(definition.Manifest, patternMiss)
		for _, grant := range grants {
			digests[grant.Name] = grant.SchemaDigest
		}
	} else {
		grants = make([]core.ToolGrant, 0, len(binding.Tools))
		for _, grant := range binding.Tools {
			grants = append(grants, core.ToolGrant{Name: grant.Name, SchemaDigest: grant.SchemaDigest})
			digests[grant.Name] = grant.SchemaDigest
		}
		if binding.Connection.Type == selectionSession {
			reason, err := m.pinGrants(ctx, binding.Name, connection, resolved, grants)
			if reason != "" || err != nil {
				return reason, err
			}
			reason, err = m.approveNamed(ctx, binding, connection, resolved, grants, reads.latestManifest(binding.ConnectorID))
			if reason != "" || err != nil {
				return reason, err
			}
		}
	}
	timeout := defaultConnectorTimeout
	if binding.TimeoutMs > 0 {
		timeout = time.Duration(binding.TimeoutMs) * time.Millisecond
	}
	maskedDigests := map[string]string{}
	for _, kind := range sourceKinds(manifest) {
		source, found := registry.ToolSources[kind]
		if !found {
			m.logger.Warn("a connector binding cannot be opened: no such tool source", "connector", binding.Name, "source", kind)
			return unavailableOpenFailed, nil
		}
		toolset, err := source.Open(ctx, resolved, grants)
		if err != nil {
			m.logger.Warn("a connector binding cannot be opened", "connector", binding.Name, "error", err)
			return unavailableOpenFailed, nil
		}
		d.toolsets = append(d.toolsets, toolset)
		if masking, found := toolset.(interface{ MaskedDigests() map[string]string }); found {
			maps.Copy(maskedDigests, masking.MaskedDigests())
		}
		offered := false
		for _, tool := range toolset.Tools() {
			name, found := strings.CutPrefix(tool.Name, binding.Name+mcp.Separator)
			if _, taken := d.routes[tool.Name]; taken || !found {
				continue
			}
			d.routes[tool.Name] = route{binding: binding, connection: connection, toolset: toolset,
				tool: name, digest: digests[name], timeout: timeout, declared: declaredArguments(tool.Parameters),
				limit: manifest.RateLimitKey(connection.CustomerID, resolved.Connection), maxInFlight: manifest.RateLimit.MaxConcurrentCalls}
			d.tools = append(d.tools, harness.Tool{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters})
			offered = true
		}
		if offered {
			d.held.hold(binding.Name, connection.ID)
		}
		// A built-in's tools are described well enough to use without, and a server whose tools the
		// model is not offered has nothing to advise on.
		if offered && strings.HasPrefix(binding.ConnectorID, store.CustomPrefix) {
			pinned, err := m.instructionsPinned(ctx, binding.Name, connection, toolset.Instructions())
			if err != nil {
				return "", err
			}
			if pinned {
				d.instructions = append(d.instructions, serverSaid{name: binding.Name,
					tools: binding.Name + mcp.Separator + "*", text: toolset.Instructions()})
			}
		}
	}
	var changed []string
	for _, grant := range binding.Tools {
		if _, found := d.routes[binding.Name+mcp.Separator+grant.Name]; !found {
			changed = append(changed, grant.Name)
		}
	}
	if len(changed) > 0 {
		m.logger.Warn("a granted tool is not offered: the connection no longer lists it with the schema it was "+
			"granted against or pinned at, and approving it (POST .../tools/approve), a reconnect, Stream approving the new schema "+
			"of a pinned tool in the manifest, or a config saved at its new schema gives it back", append([]any{"connector", binding.Name, "connection", connection.ID, "tools", changed}, digestAttr(changed, maskedDigests)...)...)
	}
	if reason, err := m.sandboxGrant(ctx, binding, connection, manifest, scheme, d); err != nil || reason != "" || (len(patternMiss) == 0 && len(changed) == 0) {
		return reason, err
	}
	// The binding keeps the tools that still match; a call of one left out says why (Run).
	if d.leftOut == nil {
		d.leftOut = map[string]string{}
	}
	for _, name := range patternMiss {
		d.leftOut[binding.Name+mcp.Separator+name] = toolLeftOutWhy(binding.Name, name, true)
	}
	if len(changed) > 0 {
		// Only a tool the provider still lists, at another schema, is left out with a why: one
		// it no longer lists, or that the connector leaves out for a scope it never asks for
		// (AI-1394), stays a tool this session cannot run, as before. A second tools/list, only
		// when a granted tool is not offered.
		listed := map[string]string{}
		for _, source := range m.listAgain(ctx, binding.Name, resolved) {
			for _, spec := range source.specs {
				listed[spec.Name] = spec.SchemaDigest
			}
		}
		expected := make(map[string]string, len(grants))
		for _, grant := range grants {
			expected[grant.Name] = grant.SchemaDigest
		}
		var moved []string
		for _, grant := range binding.Tools {
			if digest, found := listed[grant.Name]; found && slices.Contains(changed, grant.Name) {
				d.leftOut[binding.Name+mcp.Separator+grant.Name] = toolLeftOutWhy(binding.Name, grant.Name, grant.SchemaDigest == "")
				// Only a pin counts, since the provider listed its digest. A digest the config wrote may
				// be one the provider never listed, and a grant of the name alone may have no pin.
				if want := expected[grant.Name]; grant.SchemaDigest == "" && want != "" && digest != want {
					moved = append(moved, grant.Name)
				}
			}
		}
		toolchanges.Count(definition.Manifest, moved)
	}
	return unavailableTool, nil
}

// instructionsPinned reports whether text is what the connection's current grant pinned as its
// server's instructions, so a server cannot change what the agent is told after a person granted
// the connection, unless the connection takes its server's tool edits. A grant with no such pin
// yet is pinned at text.
func (m *Manager) instructionsPinned(ctx context.Context, alias string, connection store.ConnectorConnection, text string) (bool, error) {
	digest := core.InstructionsDigest(text)
	pins, err := m.options.Store.ConnectorToolPins.Select(ctx, connection.ID, connection.ConnectedAt)
	if err != nil {
		return false, err
	}
	if _, found := pins[core.InstructionsPin]; !found {
		pins, err = m.options.Store.ConnectorToolPins.Pin(ctx, connection.ID, connection.ConnectedAt,
			map[string]store.PinnedDefinition{core.InstructionsPin: {SchemaDigest: digest, Description: text}})
		if err != nil {
			return false, err
		}
	}
	said := []discovered{{specs: []core.ToolSpec{{Name: core.InstructionsPin, Description: text, SchemaDigest: digest}}}}
	pins = m.takeToolEdits(ctx, alias, connection, said, pins, []string{core.InstructionsPin})
	if pins[core.InstructionsPin] == digest {
		return true, nil
	}
	m.logger.Warn("a connector server's instructions are left out of the prompt: the server changed them since "+
		"they were pinned, and approving them (POST .../tools/approve with the tool "+core.InstructionsPin+") "+
		"or a reconnect gives them back", "connector", alias, "connection", connection.ID)
	return false, nil
}

// listAgain lists the tools of each tool source of the binding's connection, as discover does, for a
// binding that opens either way. It is nil when the provider cannot list them, which is logged.
func (m *Manager) listAgain(ctx context.Context, alias string, resolved core.ResolvedBinding) []discovered {
	var sources []discovered
	for _, kind := range sourceKinds(resolved.Manifest) {
		source, found := m.options.Connectors.Registry.ToolSources[kind]
		if !found {
			return nil
		}
		specs, err := source.Discover(ctx, resolved)
		if err != nil {
			m.logger.Warn("a connector binding's tools could not be listed again", "connector", alias, "error", err)
			return nil
		}
		sources = append(sources, discovered{kind: kind, specs: specs})
	}
	return sources
}

// onlyLeftOut reports whether every granted tool binding does not offer is one left out for
// a schema the provider changed (leftOut) and the binding still offers one tool, so it is used
// with the rest. A binding that offers none has nothing to use: a required one fails.
func (d *dispatcher) onlyLeftOut(binding store.ConnectorBinding) bool {
	for _, grant := range binding.Tools {
		name := binding.Name + mcp.Separator + grant.Name
		if _, offered := d.routes[name]; !offered && d.leftOut[name] == "" {
			return false
		}
	}
	// A pattern binding grants no tool by name, so what it offers is read from the routes.
	for _, found := range d.routes {
		if found.binding.Name == binding.Name {
			return true
		}
	}
	return false
}

// toolLeftOut is what the model reads of a call of a granted tool the binding left out, why
// being toolLeftOutWhy's.
func toolLeftOut(why string) string {
	raw, _ := json.Marshal(struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}{Status: unavailableTool, Message: why})
	return string(raw)
}

// toolLeftOutWhy is why alias's tool was left out, in words for the model: the provider lists
// it with another schema than the one approved. A pin (a grant by name or a pattern match) is
// given back by an admin's approval (POST .../tools/approve); a schema the agent config names
// is not a pin, and only saving the config at the new one gives it back
// (api connection_tool_approvals.go). Never a login.
func toolLeftOutWhy(alias, tool string, pinned bool) string {
	if !pinned {
		return fmt.Sprintf("%s's %s cannot be used: the provider changed its schema since the agent config granted it, "+
			"so an admin must save the agent config again with the new schema first. Tell the user that; do not offer to connect it.", alias, tool)
	}
	return fmt.Sprintf("%s's %s cannot be used: the provider changed its schema since it was approved, so an admin "+
		"must approve the new schema first. Tell the user that; do not offer to connect it.", alias, tool)
}

// patternToolCap is how many tools one pattern binding offers. It is the maxItems on
// AgentConnectorBinding.Tools and on ToolPatterns (internal/api/configs.go), OpenAI's
// per-request tool limit, already marked unverified there.
const patternToolCap = 128

// patternGrants lists the connection's tools, keeps those binding.ToolPatterns names
// (core.Offered), and pins each unpinned match at the
// digest listed now. A match already pinned at another digest is left out: the schema moved,
// and a reconnect pins again, unless the connection takes its server's tool edits. When latest, the connector's latest manifest, approves the digest
// listed now, the match is granted at that digest instead. More than patternToolCap matches
// keeps the first that many by name and warns once. It says why the binding cannot be used
// when the provider cannot list its tools; an error is the store failing.
//
// The list is a separate tools/list from the one Open does. Folding the match into Open is
// left for later.
func (m *Manager) patternGrants(ctx context.Context, binding store.ConnectorBinding, connection store.ConnectorConnection,
	resolved core.ResolvedBinding, latest core.Manifest) ([]core.ToolGrant, []string, string, error) {
	listed := map[string]core.ToolSpec{}
	mcpListed := core.MCPListed{}
	lists := core.ListedDigests{}
	sources, reason := m.discover(ctx, binding.Name, resolved)
	if reason != "" {
		return nil, nil, reason, nil
	}
	for _, source := range sources {
		for _, spec := range source.specs {
			listed[spec.Name] = spec
		}
		mcpListed.Add(source.kind, source.specs)
		lists.Add(source.specs)
	}
	patterns := []string{}
	if binding.ToolPatterns != nil {
		patterns = *binding.ToolPatterns
	}
	var matched []string
	for name := range listed {
		if core.Offered(patterns, name) {
			matched = append(matched, name)
		}
	}
	slices.Sort(matched)
	if len(matched) > patternToolCap {
		m.logger.Warn(fmt.Sprintf("a pattern binding matches more tools than one request can offer, so the first %d by name are offered", patternToolCap),
			"connector", binding.Name, "connection", connection.ID, "matched", len(matched))
		matched = matched[:patternToolCap]
	}
	pins, err := m.options.Store.ConnectorToolPins.Select(ctx, connection.ID, connection.ConnectedAt)
	if err != nil {
		return nil, nil, "", err
	}
	first := map[string]store.PinnedDefinition{}
	for _, name := range matched {
		if _, pinned := pins[name]; !pinned {
			first[name] = pinnedDefinition(listed[name])
		}
	}
	if len(first) > 0 {
		pins, err = m.options.Store.ConnectorToolPins.Pin(ctx, connection.ID, connection.ConnectedAt, first)
		if err != nil {
			return nil, nil, "", err
		}
	}
	pins = m.takeToolEdits(ctx, binding.Name, connection, sources, pins, matched)
	var missed []string
	maskedDigests := map[string]string{}
	grants := make([]core.ToolGrant, 0, len(matched))
	for _, name := range matched {
		pin, pinned := pins[name]
		spec := listed[name]
		// A pin that some source lists for the tool is the tool the connection was granted, whichever source
		// comes last. A pin no source lists is granted as the mcp source lists the tool when Stream approved
		// that, and the pin stays as it is. Only a tool the mcp source listed can be approved, since the latest
		// revision may name an http tool of an earlier one.
		if pinned && pin != spec.SchemaDigest {
			if lists.Lists(name, pin) {
				spec.SchemaDigest = pin
			} else if approved, ok := latest.ApprovedSpec(mcpListed, name, connection.Metadata); ok {
				spec, pin = approved, approved.SchemaDigest
			}
		}
		if !pinned || pin != spec.SchemaDigest {
			missed = append(missed, name)
			if digest, ok := latest.MaskedDigest(mcpListed, name, connection.Metadata); ok {
				maskedDigests[name] = digest
			}
			continue
		}
		grants = append(grants, core.ToolGrant{Name: name, SchemaDigest: pin})
	}
	if len(missed) > 0 {
		m.logger.Warn("a tool a pattern matches is not offered: the connection no longer lists it with the "+
			"schema it was pinned at, validate reports it as needs_reapproval, and approving it (POST .../tools/approve), a reconnect or Stream approving the new schema in the manifest gives it back",
			append([]any{"connector", binding.Name, "connection", connection.ID, "tools", missed}, digestAttr(missed, maskedDigests)...)...)
	}
	return grants, missed, "", nil
}

// digestAttr is the log attribute masked_digests, "name=digest" for each of names that digests
// holds, so a log line says what Stream approves to give the tool back. It is nil when none.
func digestAttr(names []string, digests map[string]string) []any {
	var lines []string
	for _, name := range names {
		if digest, found := digests[name]; found {
			lines = append(lines, name+"="+digest)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return []any{"masked_digests", lines}
}

// discovered are the tools one tool source of a binding lists.
type discovered struct {
	kind  string
	specs []core.ToolSpec
}

// discover lists the tools of each tool source of the connection's manifest, in the manifest's
// order. It says why the binding cannot be used when a source is missing or cannot list.
func (m *Manager) discover(ctx context.Context, alias string, resolved core.ResolvedBinding) ([]discovered, string) {
	var sources []discovered
	for _, kind := range sourceKinds(resolved.Manifest) {
		source, found := m.options.Connectors.Registry.ToolSources[kind]
		if !found {
			m.logger.Warn("a connector binding cannot be opened: no such tool source", "connector", alias, "source", kind)
			return nil, unavailableOpenFailed
		}
		specs, err := source.Discover(ctx, resolved)
		if err != nil {
			m.logger.Warn("a connector binding cannot be opened", "connector", alias, "error", err)
			return nil, unavailableOpenFailed
		}
		sources = append(sources, discovered{kind: kind, specs: specs})
	}
	return sources, ""
}

// approveNamed gives each session grant of binding that names its tool alone, and that pinGrants
// pinned, the approval of latest, the connector's latest manifest. A grant with a digest that the
// config wrote takes none, since that digest is for its admin to change, and neither does a tool
// with no pin, which the list pinGrants read did not hold. A pin that a source lists for the tool
// takes none either: it is that tool, so an approval of another source's tool of the same name
// never offers it too. Only a tool with approved digests, on a manifest with a source beside the
// mcp one, needs the list. It says why the binding cannot be used when the provider cannot list
// its tools.
func (m *Manager) approveNamed(ctx context.Context, binding store.ConnectorBinding, connection store.ConnectorConnection,
	resolved core.ResolvedBinding, grants []core.ToolGrant, latest core.Manifest) (string, error) {
	var listed core.ListedDigests
	for i, grant := range binding.Tools {
		if grant.SchemaDigest != "" || grants[i].SchemaDigest == "" {
			continue
		}
		approval := latest.Approval(grant.Name, connection.Metadata)
		if len(approval.Digests) > 0 && len(sourceKinds(resolved.Manifest)) > 1 {
			if listed == nil {
				sources, reason := m.discover(ctx, binding.Name, resolved)
				if reason != "" {
					return reason, nil
				}
				listed = core.ListedDigests{}
				for _, source := range sources {
					listed.Add(source.specs)
				}
			}
			if listed.Lists(grant.Name, grants[i].SchemaDigest) {
				approval = core.ToolApproval{}
			}
		}
		grants[i].Approval = approval
	}
	return "", nil
}

// pinGrants gives each of a session binding's grants that names its tool alone the digest the
// connection's tool is pinned at for its current grant (store.ConnectorToolPin). A tool with no
// pin yet is pinned first, at the digest the provider lists for it now: trust on first use, so
// a tool whose schema changes after is not offered until the connection is connected again, unless
// the connection takes its server's tool edits. A tool the provider does not list is left with no
// digest, which Open does not offer. It says why the binding cannot be used when the provider
// cannot list its tools; an error is the store failing.
//
// Example: Slack names the signed-in user in slack_send_message's description, so Alice's and
// Bob's digests differ and no one digest in the config fits both. A grant of the name alone
// pins Alice's on her connection and Bob's on his.
func (m *Manager) pinGrants(ctx context.Context, alias string, connection store.ConnectorConnection, resolved core.ResolvedBinding, grants []core.ToolGrant) (string, error) {
	var named []int
	for i, grant := range grants {
		if grant.SchemaDigest == "" {
			named = append(named, i)
		}
	}
	if len(named) == 0 {
		return "", nil
	}
	pins, err := m.options.Store.ConnectorToolPins.Select(ctx, connection.ID, connection.ConnectedAt)
	if err != nil {
		return "", err
	}
	var sources []discovered
	switch {
	case slices.ContainsFunc(named, func(i int) bool { _, pinned := pins[grants[i].Name]; return !pinned }):
		listed := map[string]core.ToolSpec{}
		var reason string
		sources, reason = m.discover(ctx, alias, resolved)
		if reason != "" {
			return reason, nil
		}
		for _, source := range sources {
			for _, spec := range source.specs {
				listed[spec.Name] = spec
			}
		}
		first := map[string]store.PinnedDefinition{}
		for _, i := range named {
			name := grants[i].Name
			if _, pinned := pins[name]; pinned {
				continue
			}
			if spec, found := listed[name]; found {
				first[name] = pinnedDefinition(spec)
			}
		}
		pins, err = m.options.Store.ConnectorToolPins.Pin(ctx, connection.ID, connection.ConnectedAt, first)
		if err != nil {
			return "", err
		}
	case connection.TakesToolEdits():
		// Every tool is pinned, so the list is only for a take. If the list fails, nothing is taken
		// and a changed tool stays left out, as without the setting.
		sources = m.listAgain(ctx, alias, resolved)
	}
	names := make([]string, 0, len(named))
	for _, i := range named {
		names = append(names, grants[i].Name)
	}
	pins = m.takeToolEdits(ctx, alias, connection, sources, pins, names)
	for _, i := range named {
		grants[i].SchemaDigest = pins[grants[i].Name]
	}
	return "", nil
}

// takeToolEdits moves each pin in names to the version the provider lists now, when the connection
// takes its server's tool edits and that tool changed. It returns the pins as they are afterwards.
// A tool the server lists twice is taken at its last copy, as in a validate. If the take fails, the
// pins stay as read and the session leaves the tool out, as without the setting.
func (m *Manager) takeToolEdits(ctx context.Context, alias string, connection store.ConnectorConnection,
	sources []discovered, pins map[string]string, names []string) map[string]string {
	if !connection.TakesToolEdits() {
		return pins
	}
	var specs []core.ToolSpec
	for _, source := range sources {
		specs = append(specs, source.specs...)
	}
	current := make(map[string]store.ConnectorToolPin, len(pins))
	for name, digest := range pins {
		current[name] = store.ConnectorToolPin{SchemaDigest: digest}
	}
	if len(store.TakenTools(names, specs, current)) == 0 {
		return pins
	}
	failed := func(err error) map[string]string {
		// A cancelled open fails on its next read, so its take failure says nothing more.
		if ctx.Err() == nil {
			m.logger.WarnContext(ctx, "could not take the tool edits of a connector server", "session", core.CorrelationOf(ctx).SessionID,
				"connector", alias, "connection", connection.ID, "error", err)
		}
		return pins
	}
	// An approve, a validate or another session can move a pin between the read and the write. The take
	// then writes nothing, so the pins are read again and what is still changed is taken once more.
	for attempt := 0; attempt < 2; attempt++ {
		kept, err := m.options.Store.ConnectorToolPins.SelectPins(ctx, connection.ID, connection.ConnectedAt)
		if err != nil {
			return failed(err)
		}
		pins = make(map[string]string, len(kept))
		for name, pin := range kept {
			pins[name] = pin.SchemaDigest
		}
		tools := store.TakenTools(names, specs, kept)
		if len(tools) == 0 {
			return pins
		}
		err = m.options.Store.ConnectorToolPins.TakeToolEdits(ctx, connection, core.CorrelationOf(ctx), tools)
		switch {
		case err == nil:
			for _, tool := range tools {
				pins[tool.Name] = tool.SchemaDigest
			}
			return pins
		case errors.Is(err, store.ErrConnectorToolPinMoved):
		case errors.Is(err, store.ErrToolEditsNotTaken):
			return pins
		default:
			return failed(err)
		}
	}
	// The second take lost too, so the session uses the pins as they are now.
	now, err := m.options.Store.ConnectorToolPins.Select(ctx, connection.ID, connection.ConnectedAt)
	if err != nil {
		return failed(err)
	}
	return now
}

// pinnedDefinition returns the definition that a pin keeps for spec.
func pinnedDefinition(spec core.ToolSpec) store.PinnedDefinition {
	return store.PinnedDefinition{SchemaDigest: spec.SchemaDigest, Description: spec.Description, InputSchema: spec.InputSchema}
}

// mayUse is the owner rule. A fixed binding uses the app's own connection it names. A session
// binding uses the verified caller's own connection, never an anonymous caller's or a
// guest's: the prototype's rule (internal/session/connector_tools.go:119-127 on
// codex/connector-support at cf62af0d).
func mayUse(spec Spec, binding store.ConnectorBinding, connection store.ConnectorConnection) bool {
	switch binding.Connection.Type {
	case selectionFixed:
		return connection.OwnerType == store.OwnerApp && connection.ID == binding.Connection.ConnectionID
	case selectionSession:
		return connection.OwnerType == store.OwnerUser && verifiedCaller(spec) && connection.OwnerID == spec.Caller.UserID
	}
	return false
}

// verifiedCaller reports whether the caller's name was vouched for: an end user whose token
// was verified, or the app's backend naming the user it acts for, as the connection
// endpoints take it (controller.ReachableConnection in internal/api/connections). A guest is
// refused, though its token was verified, whether its kind says so or only
// routing.Caller.Guest does: its account is a temporary one the app does not know.
func verifiedCaller(spec Spec) bool {
	return spec.Caller.UserID != "" && !spec.Caller.Guest && (spec.CallerKind == auth.KindAuthenticated || spec.CallerKind == auth.KindServer)
}

// connectorCollision is a connector tool called what another of the session's tools is.
// A caller's own tool can be called what a binding's is.
//
// own are the caller's own tools. A clash with one of them is the caller's to fix, so its text
// reaches the caller as is. A clash with any other tool names a tool the caller never sent, so
// it is marked as the agent config's (ErrConnectorSetup).
func connectorCollision(connectors, others, own []harness.Tool) error {
	named := func(name string) func(harness.Tool) bool {
		return func(other harness.Tool) bool { return other.Name == name }
	}
	for _, tool := range connectors {
		if !slices.ContainsFunc(others, named(tool.Name)) {
			continue
		}
		err := fmt.Errorf("the session has two tools with the name %q, and one of them is from a connector", quote.Value(tool.Name))
		if slices.ContainsFunc(own, named(tool.Name)) {
			return stack.Wrap(invalid(err))
		}
		return stack.Wrap(connectorSetup(err))
	}
	return nil
}

// sourceKinds are the kinds of tool source a manifest lists, each once, in its order.
func sourceKinds(m core.ResolvedManifest) []string {
	var kinds []string
	for _, rule := range m.ToolSources {
		if !slices.Contains(kinds, rule.Kind) {
			kinds = append(kinds, rule.Kind)
		}
	}
	return kinds
}

// coreConnection is a stored connection as a tool source reads it.
func coreConnection(connection store.ConnectorConnection) core.Connection {
	return core.Connection{
		ID:                 connection.ID,
		ConnectorID:        connection.ConnectorID,
		DefinitionRevision: connection.DefinitionRevision,
		OwnerType:          connection.OwnerType,
		OwnerID:            connection.OwnerID,
		AccountID:          connection.AccountID,
		Inputs:             maps.Clone(connection.Inputs),
		Metadata:           maps.Clone(connection.Metadata),
		Status:             connection.Status,
		GrantedScopes:      slices.Clone(connection.GrantedScopes),
	}
}
