package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ConnectorToolPin is the schema digest one tool of one connection had when a session first
// offered it, for a tool a session binding grants by name alone. It holds for the grant the
// connection had then, its ConnectedAt: a reconnect is a new trust event, and the next session
// pins again.
type ConnectorToolPin struct {
	bun.BaseModel `bun:"table:connector_tool_pins,alias:ctp"`

	ConnectionID string `bun:"connection_id,pk"`
	ToolName     string `bun:"tool_name,pk"`
	SchemaDigest string `bun:"schema_digest,notnull"`
	// ConnectedAt is the connection's ConnectedAt when the pin was taken; nil for a connection
	// connected before connected_at was kept.
	ConnectedAt *time.Time `bun:"connected_at"`
	PinnedAt    time.Time  `bun:"pinned_at,notnull"`
	// Definition is the tool as it was pinned, so a validate can show what changed. It is nil for a
	// pin that a router of an earlier release wrote.
	Definition *PinnedDefinition `bun:"definition,type:jsonb"`
}

// PinnedDefinition is a tool as a pin keeps it. For the server's instructions, Description is their
// text.
type PinnedDefinition struct {
	SchemaDigest string         `json:"schema_digest"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"input_schema,omitempty"`
}

// KeptDefinition returns the definition the pin was taken at, or false if the pin kept none. A router
// of an earlier release moves the digest and leaves the old definition, so a definition with another
// digest than the pin is not the pin's.
func (p ConnectorToolPin) KeptDefinition() (PinnedDefinition, bool) {
	if p.Definition == nil || p.Definition.SchemaDigest != p.SchemaDigest {
		return PinnedDefinition{}, false
	}
	return *p.Definition, true
}

// EditTo is the pin move that takes spec, the tool as the provider lists it now, in place of p.
func (p ConnectorToolPin) EditTo(spec core.ToolSpec) ApprovedTool {
	tool := ApprovedTool{Name: spec.Name, SchemaDigest: spec.SchemaDigest, PreviousSchemaDigest: p.SchemaDigest,
		Description: spec.Description, InputSchema: spec.InputSchema}
	if kept, found := p.KeptDefinition(); found {
		tool.Previous = &kept
	}
	return tool
}

// TakenTools is the pin move of each of names that specs list at another digest than its pin in pins.
// A server can list one name twice, and a pin move writes one pin for a name, so each name is taken
// once, at the copy listed last. A name that is not listed, or not pinned, or whose last copy is at its
// pin, is not taken. It leaves names as it is.
func TakenTools(names []string, specs []core.ToolSpec, pins map[string]ConnectorToolPin) []ApprovedTool {
	listed := make(map[string]core.ToolSpec, len(specs))
	for _, spec := range specs {
		listed[spec.Name] = spec
	}
	tools := make([]ApprovedTool, 0, len(names))
	done := make(map[string]bool, len(names))
	for _, name := range names {
		if done[name] {
			continue
		}
		done[name] = true
		spec, found := listed[name]
		pin, pinned := pins[name]
		if !found || !pinned || spec.SchemaDigest == pin.SchemaDigest {
			continue
		}
		tools = append(tools, pin.EditTo(spec))
	}
	return tools
}

// Validate refuses a pin with no tool or no digest to compare a later listing with.
func (p *ConnectorToolPin) Validate() error {
	return validate("connector tool pin").
		required("connection_id", p.ConnectionID).
		required("tool_name", p.ToolName).
		required("schema_digest", p.SchemaDigest).
		done()
}

// ConnectorToolPins are the schema digests connections' tools are pinned at.
type ConnectorToolPins struct {
	store *Store
}

// Select is the digests a connection's tools are pinned at, by tool name, for the
// grant that began at connectedAt: the connection's ConnectedAt as the caller read it. A pin
// taken under another grant is not one. It does not read the definitions the pins kept.
func (r *ConnectorToolPins) Select(ctx context.Context, connectionID string, connectedAt *time.Time) (map[string]string, error) {
	pins, err := r.selectPins(ctx, connectionID, connectedAt, "tool_name", "schema_digest")
	if err != nil {
		return nil, err
	}
	digests := make(map[string]string, len(pins))
	for name, pin := range pins {
		digests[name] = pin.SchemaDigest
	}
	return digests, nil
}

// SelectPins is the pins Select reads, by tool name, with what each pin kept.
func (r *ConnectorToolPins) SelectPins(ctx context.Context, connectionID string, connectedAt *time.Time) (map[string]ConnectorToolPin, error) {
	return r.selectPins(ctx, connectionID, connectedAt)
}

// selectPins reads the given columns of the pins, or every column with none.
func (r *ConnectorToolPins) selectPins(ctx context.Context, connectionID string, connectedAt *time.Time, columns ...string) (map[string]ConnectorToolPin, error) {
	if connectionID == "" {
		return nil, stack.Wrap(errors.New("store: a connection id is required"))
	}
	var pins []ConnectorToolPin
	query := r.store.global.NewSelect().Model(&pins).
		Where("ctp.connection_id = ?", connectionID).
		Where("ctp.connected_at IS NOT DISTINCT FROM ?", connectedAt)
	if len(columns) > 0 {
		query = query.Column(columns...)
	}
	if err := query.Scan(ctx); err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: connector tool pins: %w", err))
	}
	byName := make(map[string]ConnectorToolPin, len(pins))
	for _, pin := range pins {
		byName[pin.ToolName] = pin
	}
	return byName, nil
}

// Pin writes the pin of each tool in tools for the grant that began at connectedAt, and returns the
// digest of each pin of that grant. A pin of an older grant is replaced, and a pin of the same or a
// newer grant stays, so of two sessions that pin at once the first one wins.
func (r *ConnectorToolPins) Pin(ctx context.Context, connectionID string, connectedAt *time.Time, tools map[string]PinnedDefinition) (map[string]string, error) {
	if connectionID == "" {
		return nil, stack.Wrap(errors.New("store: a connection id is required"))
	}
	if len(tools) > 0 {
		now := time.Now().UTC()
		pins := make([]ConnectorToolPin, 0, len(tools))
		// In one order, so two sessions pinning the same tools at once take the rows' locks in
		// the same order and neither waits on the other in a cycle.
		for _, name := range slices.Sorted(maps.Keys(tools)) {
			definition := tools[name]
			pin := ConnectorToolPin{ConnectionID: connectionID, ToolName: name, SchemaDigest: definition.SchemaDigest,
				ConnectedAt: connectedAt, PinnedAt: now, Definition: &definition}
			if err := pin.Validate(); err != nil {
				return nil, stack.Wrap(err)
			}
			pins = append(pins, pin)
		}
		_, err := r.store.global.NewInsert().Model(&pins).
			On("CONFLICT (connection_id, tool_name) DO UPDATE").
			Set("schema_digest = EXCLUDED.schema_digest").
			Set("connected_at = EXCLUDED.connected_at").
			Set("pinned_at = EXCLUDED.pinned_at").
			Set("definition = EXCLUDED.definition").
			Where("EXCLUDED.connected_at > ctp.connected_at OR (ctp.connected_at IS NULL AND EXCLUDED.connected_at IS NOT NULL)").
			Exec(ctx)
		if err != nil {
			return nil, stack.Wrap(fmt.Errorf("store: pin connector tools: %w", err))
		}
	}
	return r.store.ConnectorToolPins.Select(ctx, connectionID, connectedAt)
}

// ErrConnectorToolPinMoved says a pin move (a re-approval or a take) found the connection's
// grant, or a tool's pin, other than its caller read: another approve, a session's first pin or a
// consent came first.
// Nothing was written; reading again and retrying is the remedy.
var ErrConnectorToolPinMoved = errors.New("store: a connector tool pin moved")

// ErrToolEditsNotTaken says a take found the connection's take_tool_edits off in the row it locked:
// the app turned it off after the caller read it. Nothing was written.
var ErrToolEditsNotTaken = errors.New("store: the connection does not take tool edits")

// ApprovedTool is one tool a pin move (a re-approval or a take) pins at SchemaDigest, the digest
// the provider lists now, for the connection's current grant, in place of PreviousSchemaDigest:
// the digest it was pinned at for that grant, "" when it was not pinned for it.
type ApprovedTool struct {
	Name                 string `json:"name"`
	SchemaDigest         string `json:"schema_digest"`
	PreviousSchemaDigest string `json:"previous_schema_digest,omitempty"`
	// Description and InputSchema are what the pin keeps of the tool listed now. A tool_reapproved
	// audit row records only the digests.
	Description string         `json:"-"`
	InputSchema map[string]any `json:"-"`
	// Previous and Taken are the text a tool_edit_taken audit row keeps, so the app can see what
	// changed. Previous is nil when the pin kept no definition. A version above maxAuditedToolText
	// is kept in part (keepTextWithinTheAuditCap).
	Previous *PinnedDefinition `json:"previous,omitempty"`
	Taken    *PinnedDefinition `json:"taken,omitempty"`
}

// maxAuditedToolText is the most text, in stored bytes, that a tool_edit_taken audit row keeps
// of one version of one tool: its description and the JSON of its input schema. The audit is
// never pruned and a server chooses its tools' text, so a version above the cap keeps its first
// and last auditTextEnd bytes, with a marker between them. Real descriptions are a few hundred bytes.
const maxAuditedToolText = 64 << 10

// auditTextEnd is how many stored bytes a version above the cap keeps at each end.
const auditTextEnd = maxAuditedToolText / 2

// nulStoredBytes is what a NUL costs in the row: the text \u0000 (see jsonbText).
const nulStoredBytes = 6

// auditLeftOutMarker sits between the two ends of a version above the cap, and says how many bytes
// of its text the row left out.
const auditLeftOutMarker = "\n[%d bytes left out]\n"

// keepTextWithinTheAuditCap cuts each version of tool above maxAuditedToolText to its first and its
// last auditTextEnd stored bytes with auditLeftOutMarker between them. The cut version is a
// description alone, since the cut text of a schema is no JSON.
func keepTextWithinTheAuditCap(tool *ApprovedTool) error {
	for _, version := range []**PinnedDefinition{&tool.Previous, &tool.Taken} {
		if *version == nil {
			continue
		}
		text, err := auditText(**version)
		if err != nil {
			return err
		}
		if storedSize(text) > maxAuditedToolText {
			*version = &PinnedDefinition{SchemaDigest: (*version).SchemaDigest, Description: keepEnds(text)}
		}
	}
	return nil
}

// auditText is the text of a version that the cap counts: its description, a newline, then its input
// schema as JSON, where < > & are one byte each as the jsonb column stores them.
func auditText(version PinnedDefinition) (string, error) {
	if version.InputSchema == nil {
		return version.Description, nil
	}
	var schema bytes.Buffer
	encoder := json.NewEncoder(&schema)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(version.InputSchema); err != nil {
		return "", err
	}
	// Encode ends the JSON with a newline.
	return version.Description + "\n" + strings.TrimSuffix(schema.String(), "\n"), nil
}

// storedSize is the bytes text takes in the row, where each NUL is the 6 bytes of \u0000.
func storedSize(text string) int {
	return len(text) + (nulStoredBytes-1)*strings.Count(text, "\x00")
}

// keepEnds is the first and the last auditTextEnd stored bytes of text, cut between two characters,
// with auditLeftOutMarker between them. Only text above the cap is cut, so the two ends never overlap.
func keepEnds(text string) string {
	head, tail := 0, len(text)
	for used := 0; head < len(text); {
		r, size := utf8.DecodeRuneInString(text[head:])
		if used += runeStoredSize(r, size); used > auditTextEnd {
			break
		}
		head += size
	}
	for used := 0; tail > head; {
		r, size := utf8.DecodeLastRuneInString(text[head:tail])
		if used += runeStoredSize(r, size); used > auditTextEnd {
			break
		}
		tail -= size
	}
	return text[:head] + fmt.Sprintf(auditLeftOutMarker, tail-head) + text[tail:]
}

// runeStoredSize is the bytes of a character of size bytes in the row.
func runeStoredSize(r rune, size int) int {
	if r == 0 {
		return nulStoredBytes
	}
	return size
}

// reapprovePins writes every pin of a re-approval in one statement, in the order given, which
// is the order its row locks are taken in. A tool with a previous digest is moved only from that
// digest under this grant; one with none replaces only a pin of an earlier grant, as Pin does.
// It returns each row it wrote, and whether it inserted it: an insert of a tool that was to be
// moved, or fewer rows than tools, is a pin that moved.
const reapprovePins = `WITH approved AS (
    SELECT * FROM unnest(?::text[], ?::text[], ?::text[], ?::jsonb[]) WITH ORDINALITY AS a (tool_name, schema_digest, previous, definition, n)
)
INSERT INTO connector_tool_pins AS ctp (connection_id, tool_name, schema_digest, connected_at, pinned_at, definition)
SELECT ?, tool_name, schema_digest, ?::timestamptz, ?, definition FROM approved ORDER BY n
ON CONFLICT (connection_id, tool_name) DO UPDATE
SET schema_digest = EXCLUDED.schema_digest, connected_at = EXCLUDED.connected_at, pinned_at = EXCLUDED.pinned_at,
    definition = EXCLUDED.definition
WHERE CASE (SELECT previous FROM approved WHERE approved.tool_name = EXCLUDED.tool_name)
    WHEN '' THEN EXCLUDED.connected_at > ctp.connected_at OR (ctp.connected_at IS NULL AND EXCLUDED.connected_at IS NOT NULL)
    ELSE ctp.schema_digest = (SELECT previous FROM approved WHERE approved.tool_name = EXCLUDED.tool_name)
        AND ctp.connected_at IS NOT DISTINCT FROM EXCLUDED.connected_at
END
RETURNING ctp.tool_name, ctp.xmax = 0 AS inserted`

// Reapprove pins each of tools at its SchemaDigest for connection's grant, the
// one that began at its ConnectedAt as the caller read it, and records one tool_reapproved
// audit row naming them, in one transaction: all of it or none.
//
// Each pin is a compare-and-set. It is written only while the connection's connected_at is
// still connection.ConnectedAt and the tool is still pinned at its PreviousSchemaDigest for
// that grant, or still unpinned for it when that is "". Otherwise nothing is written and the
// error is ErrConnectorToolPinMoved, so an approve that raced another, a session's first pin
// or a consent never replaces what that one wrote, nor brings back a pin it replaced. A
// connection deleted since is ErrNoConnectorConnection.
func (r *ConnectorToolPins) Reapprove(ctx context.Context, connection ConnectorConnection, requestID string, tools []ApprovedTool) error {
	return r.move(ctx, connection, core.Correlation{RequestID: requestID}, AuditToolReapproved, tools)
}

// TakeToolEdits pins each of tools at its SchemaDigest, with the same compare-and-set as Reapprove.
// It records one tool_edit_taken audit row with each tool's previous and new definition, and the
// request id and session id. It returns ErrToolEditsNotTaken and writes nothing when take_tool_edits is off.
func (r *ConnectorToolPins) TakeToolEdits(ctx context.Context, connection ConnectorConnection, correlation core.Correlation, tools []ApprovedTool) error {
	return r.move(ctx, connection, correlation, AuditToolEditTaken, tools)
}

// move moves the pins for Reapprove and TakeToolEdits, and records action in the audit row.
func (r *ConnectorToolPins) move(ctx context.Context, connection ConnectorConnection, correlation core.Correlation, action string, tools []ApprovedTool) error {
	if connection.CustomerID == "" || connection.ID == "" || len(tools) == 0 {
		return stack.Wrap(errors.New("store: a pin move needs a customer, a connection and a tool"))
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	// By name, so two approves of the same tools take the pins' locks in one order, as
	// Pin does.
	ordered := slices.SortedFunc(slices.Values(tools), func(a, b ApprovedTool) int { return strings.Compare(a.Name, b.Name) })
	names, digests, previous := make([]string, len(ordered)), make([]string, len(ordered)), make([]string, len(ordered))
	definitions := make([]string, len(ordered))
	for i, tool := range ordered {
		pin := ConnectorToolPin{ConnectionID: connection.ID, ToolName: tool.Name, SchemaDigest: tool.SchemaDigest}
		if err := pin.Validate(); err != nil {
			return stack.Wrap(err)
		}
		pinned := PinnedDefinition{SchemaDigest: tool.SchemaDigest, Description: tool.Description, InputSchema: tool.InputSchema}
		definition, err := json.Marshal(pinned)
		if err != nil {
			return stack.Wrap(err)
		}
		if action == AuditToolEditTaken {
			ordered[i].Taken = &pinned
			if err := keepTextWithinTheAuditCap(&ordered[i]); err != nil {
				return stack.Wrap(err)
			}
		}
		names[i], digests[i], previous[i], definitions[i] = tool.Name, tool.SchemaDigest, tool.PreviousSchemaDigest, jsonbText(definition)
	}
	err := r.store.global.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// FOR SHARE: a consent or a credentials write that begins a new grant updates this row,
		// so one that comes later waits for this transaction, and one that came first is seen.
		var sameGrant, takesToolEdits bool
		err := tx.NewSelect().Model((*ConnectorConnection)(nil)).
			ColumnExpr("cc.connected_at IS NOT DISTINCT FROM ?", connection.ConnectedAt).
			Column("cc.take_tool_edits").
			Where("cc.customer_id = ? AND cc.id = ? AND cc.deleted_at IS NULL", connection.CustomerID, connection.ID).
			For("SHARE").
			Scan(ctx, &sameGrant, &takesToolEdits)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrNoConnectorConnection, connection.ID)
		}
		if err != nil {
			return err
		}
		if action == AuditToolEditTaken && !takesToolEdits {
			return ErrToolEditsNotTaken
		}
		if !sameGrant {
			return ErrConnectorToolPinMoved
		}
		var written []struct {
			ToolName string `bun:"tool_name"`
			Inserted bool   `bun:"inserted"`
		}
		err = tx.NewRaw(reapprovePins, pgdialect.Array(names), pgdialect.Array(digests), pgdialect.Array(previous),
			pgdialect.Array(definitions), connection.ID, connection.ConnectedAt, now).Scan(ctx, &written)
		if err != nil {
			return err
		}
		if len(written) != len(ordered) {
			return ErrConnectorToolPinMoved
		}
		moved := make(map[string]bool, len(ordered))
		for _, tool := range ordered {
			moved[tool.Name] = tool.PreviousSchemaDigest != ""
		}
		for _, pin := range written {
			// The tool was to be moved from a pin that is gone.
			if pin.Inserted && moved[pin.ToolName] {
				return ErrConnectorToolPinMoved
			}
		}
		event := ConnectorAuditEvent{ID: newID(), CustomerID: connection.CustomerID,
			ConnectionID: connection.ID, ConnectorID: connection.ConnectorID, OwnerType: connection.OwnerType,
			Action: action, Revision: connection.Revision, RequestID: correlation.RequestID, SessionID: correlation.SessionID,
			Tools: ordered, CreatedAt: now}
		if err := event.Validate(); err != nil {
			return err
		}
		_, err = tx.NewInsert().Model(&event).Exec(ctx)
		return err
	})
	if errors.Is(err, ErrConnectorToolPinMoved) || errors.Is(err, ErrNoConnectorConnection) {
		return stack.Wrap(err)
	}
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: move connector tool pins: %w", err))
	}
	return nil
}

// jsonbText is raw with each escaped NUL written as the text \u0000, as bun writes a jsonb value:
// Postgres refuses the escape in jsonb, and a custom server can put a NUL in a tool's text.
func jsonbText(raw []byte) string {
	const nulEscape = "u0000"
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 == len(raw) {
			b.WriteByte(raw[i])
			continue
		}
		if bytes.HasPrefix(raw[i+1:], []byte(nulEscape)) {
			b.WriteString(`\\u0000`)
			i += len(nulEscape)
			continue
		}
		b.WriteString(string(raw[i : i+2]))
		i++
	}
	return b.String()
}
