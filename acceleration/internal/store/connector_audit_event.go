package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// What an audit row records (ConnectorAuditEvent.Action). The three grant actions are T47's
// (subtasks.md on connectors/planning: «grant created, refreshed or revoked»); the proxy call
// and the token export are T44's and T45's, allowed now so neither needs a migration.
const (
	AuditGrantCreated   = "grant_created"
	AuditGrantRefreshed = "grant_refreshed"
	AuditGrantRevoked   = "grant_revoked"
	AuditProxyCall      = "proxy_call"
	AuditTokenExport    = "token_export"
	// AuditToolReapproved: the app's backend approved tools at the schema the provider lists
	// now (ConnectorToolPins.Reapprove).
	AuditToolReapproved = "tool_reapproved"
	// AuditToolEditTaken: a validate or a session pinned a custom connector's changed tools at the version
	// listed now, without an approval (ConnectorToolPins.TakeToolEdits).
	AuditToolEditTaken = "tool_edit_taken"
)

// Why a grant was created or revoked (ConnectorAuditEvent.Reason). A revocation the resolver
// writes gives the provider's outcome or signal kind instead (core.OutcomeKind,
// core.SignalKind), so the reason is what the provider said, in its own word.
const (
	// AuditReasonConsent: an OAuth consent finished at the callback.
	AuditReasonConsent = "consent"
	// AuditReasonCredentials: the app's backend stored a credential it holds itself.
	AuditReasonCredentials = "credentials"
	// AuditReasonDeleted: the connection was deleted.
	AuditReasonDeleted = "deleted"
	// AuditReasonUserDeleted: every connection of its user was deleted, for offboarding.
	AuditReasonUserDeleted = "user_deleted"
)

// How many audit rows are handed back at once: the connection list's sizes. Neither is
// measured.
const (
	defaultAuditLimit = 25
	maxAuditLimit     = 200
)

// ConnectorAuditEvent is one grant a connection got, renewed or lost, with the ids that tie it
// to what caused it. It names no owner id and no account id, so it outlives a user delete.
type ConnectorAuditEvent struct {
	bun.BaseModel `bun:"table:connector_audit,alias:ca"`

	ID           string `bun:"id,pk"`
	CustomerID   string `bun:"customer_id,notnull"`
	ConnectionID string `bun:"connection_id,notnull"`
	ConnectorID  string `bun:"connector_id,notnull"`
	OwnerType    string `bun:"owner_type,notnull"`
	Action       string `bun:"action,notnull"`
	Reason       string `bun:"reason,notnull"`
	// Revision is the connection's credential revision once the change committed, 0 when it
	// names none.
	Revision int `bun:"revision,notnull"`
	// RequestID, SessionID and AttemptID are the correlation ids, each empty when nothing of
	// that kind caused it.
	RequestID string `bun:"request_id,notnull"`
	SessionID string `bun:"session_id,notnull"`
	AttemptID string `bun:"attempt_id,notnull"`
	// StatusCode, LatencyMs and Target are a proxy call's (T44), nil and empty for a grant.
	StatusCode *int      `bun:"status_code"`
	LatencyMs  *int64    `bun:"latency_ms"`
	Target     string    `bun:"target,notnull"`
	CreatedAt  time.Time `bun:"created_at,notnull"`
	// Tools are a tool_reapproved or tool_edit_taken row's tools, nil for every other action.
	Tools []ApprovedTool `bun:"tools,type:jsonb,nullzero"`
	// Credential names the tokens the event left, by fingerprint, nil when its scheme does not
	// name them or the event touched no token (a proxy call, an export, a delete).
	Credential *ConnectorAuditCredential `bun:"credential,type:jsonb"`
}

// Validate refuses a row that connector_audit_action_check refuses or that no list could tie to its connection.
// It also refuses a row that has tools and is not a tool_reapproved or tool_edit_taken row, and the reverse.
func (e *ConnectorAuditEvent) Validate() error {
	movedPins := e.Action == AuditToolReapproved || e.Action == AuditToolEditTaken
	return validate("connector audit event").
		required("customer_id", e.CustomerID).
		required("connection_id", e.ConnectionID).
		oneOf("action", e.Action, AuditGrantCreated, AuditGrantRefreshed, AuditGrantRevoked, AuditProxyCall, AuditTokenExport,
			AuditToolReapproved, AuditToolEditTaken).
		check(movedPins == (len(e.Tools) > 0), "tools", "must be set on a tool_reapproved or tool_edit_taken row and on no other").
		done()
}

// ConnectorAuditCredential is a grant event's tokens by core.Fingerprint, never a token
// (AI-990): Rotated with two different refresh fingerprints is a provider that rotated the
// refresh token, without the sealed credentials being opened to tell.
type ConnectorAuditCredential struct {
	AccessFingerprint          string `json:"access_fingerprint"`
	PreviousAccessFingerprint  string `json:"previous_access_fingerprint"`
	RefreshFingerprint         string `json:"refresh_fingerprint"`
	PreviousRefreshFingerprint string `json:"previous_refresh_fingerprint"`
	Rotated                    bool   `json:"rotated"`
	// AccessExpiresAt and RefreshExpiresAt are zero when the provider did not say.
	AccessExpiresAt  time.Time `json:"access_expires_at,omitzero"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at,omitzero"`
}

// AuditCredential is change as an audit row keeps it.
func AuditCredential(change core.CredentialChange) *ConnectorAuditCredential {
	return &ConnectorAuditCredential{
		AccessFingerprint: change.Current.Access, PreviousAccessFingerprint: change.Previous.Access,
		RefreshFingerprint: change.Current.Refresh, PreviousRefreshFingerprint: change.Previous.Refresh,
		Rotated:         change.Rotated(),
		AccessExpiresAt: change.Current.AccessExpiresAt, RefreshExpiresAt: change.Current.RefreshExpiresAt,
	}
}

// AuditFilter picks a customer's audit rows, of one connection when ConnectionID is set, a
// page at a time.
type AuditFilter struct {
	ConnectionID string
	Limit        int
	// After is the last row of the previous page.
	After *AuditPosition
}

// AuditPosition is where a page of audit rows ended, newest first.
type AuditPosition struct {
	CreatedAt time.Time `json:"c"`
	ID        string    `json:"id"`
}

// AuditLimit is the page size an audit list uses for the limit asked for.
// Select returns one row more than this.
func AuditLimit(asked int) int {
	return ClampLimit(asked, defaultAuditLimit, maxAuditLimit)
}

// ConnectorAuditEvents are the connector audit log.
type ConnectorAuditEvents struct {
	store *Store
}

// Insert stores one audit row, at now, with its Credential when it has one.
func (r *ConnectorAuditEvents) Insert(ctx context.Context, event *ConnectorAuditEvent) error {
	if err := event.Validate(); err != nil {
		return stack.Wrap(err)
	}
	event.ID = newID()
	event.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	_, err := r.store.global.NewInsert().Model(event).Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: record connector audit: %w", err))
	}
	return nil
}

// Select lists the customer's audit rows, newest first, one more than
// AuditLimit(filter.Limit). A deleted connection's rows are listed too.
func (r *ConnectorAuditEvents) Select(ctx context.Context, customerID string, filter AuditFilter) ([]ConnectorAuditEvent, error) {
	if customerID == "" {
		return nil, stack.Wrap(errors.New("store: a customer id is required"))
	}
	events := []ConnectorAuditEvent{}
	query := r.store.global.NewSelect().Model(&events).Where("customer_id = ?", customerID)
	if filter.ConnectionID != "" {
		query = query.Where("connection_id = ?", filter.ConnectionID)
	}
	if after := filter.After; after != nil {
		query = query.Where("(created_at, id) < (?, ?)", after.CreatedAt, after.ID)
	}
	err := query.
		Order("created_at DESC", "id DESC").
		Limit(AuditLimit(filter.Limit) + 1).
		Scan(ctx)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: list connector audit: %w", err))
	}
	return events, nil
}
