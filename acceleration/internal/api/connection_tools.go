package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/resolver"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errConnectionToolsOff is the answer to a validate on a deployment with no resolver or no
// transports, which is what cmd/router builds with connectors off.
var errConnectionToolsOff = notConfigured("connectors", "this deployment cannot validate connections")

// errCredentialKeyUnavailable is the answer when a connection's credentials could not be opened
// because the key they are sealed under could not be used (pgsealed.ErrKeyUnavailable). The
// connection is left as it is, and the request log has the cause.
var errCredentialKeyUnavailable = unavailable("the key that protects the credentials of the connection is not " +
	"available now: try again later")

// keyFault is errCredentialKeyUnavailable when err is pgsealed.ErrKeyUnavailable, with err left
// for the request log. Any other err is returned as it is.
func keyFault(ctx context.Context, err error) error {
	if !errors.Is(err, pgsealed.ErrKeyUnavailable) {
		return err
	}
	recordFailure(ctx, err, stack.Trace(err))
	return errCredentialKeyUnavailable
}

// errStaleRevision is the answer to a credentials write whose expected_revision the
// connection has moved past. 409: the request conflicts with the state of the resource, which
// the caller can read again and retry (RFC 9110 section 15.5.10).
var errStaleRevision = conflict("the revision of the connection is different from expected_revision: read the connection again")

// providerUnreachable is a validate's error when the provider did not answer.
const providerUnreachable = "the provider did not answer: validate the connection again later"

// credentialNotRenewed is the error of a validate when the provider failed to renew the
// credential. A later validate can succeed.
const credentialNotRenewed = "the provider could not renew the credential: validate the connection again later"

// connectionFault is a validate's error when the router failed to get the connection's credential
// for a reason the caller cannot correct, such as a store error. The request log has the cause.
const connectionFault = "the router cannot validate the connection because of an internal error: try again later"

// ConnectionCredentials is what a credentials write sends. Values never come back: no
// response carries them.
type ConnectionCredentials struct {
	ExpectedRevision int               `json:"expected_revision" minimum:"1" doc:"The revision of the connection that you last read. It must be the current revision of the connection. Otherwise, the response is a 409."`
	Values           map[string]string `json:"values,omitempty" doc:"The credentials for the auth_scheme of the connection. No response contains them. For api_key, set api_key and header. For bearer, set token. For none, set no values. For oauth2_client_credentials, set client_id and client_secret. For oauth2_code, set access_token, refresh_token, expires_at and scope."`
}

func (*ConnectionCredentials) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The credentials for a connection."
	schema.AdditionalProperties = false
	return schema
}

type putConnectionCredentialsRequest struct {
	ID   string `path:"id" doc:"The ID of the connection."`
	Body ConnectionCredentials
}

// ConnectionValidationStatus is what a validate found.
type ConnectionValidationStatus string

const (
	validationConnected            = "connected"
	validationPending              = "pending"
	validationNeedsReauthorization = "needs_reauthorization"
	validationNeedsScopes          = "needs_scopes"
	validationNeedsReapproval      = "needs_reapproval"
	validationFailed               = "failed"
)

// codeScopeRequired is the code of a validate whose grant lacks a scope a tool needs: the
// connector_scope_required the architecture doc names («Add» item 5, from
// connector-design.md:389 on codex/connector-support).
const codeScopeRequired = "connector_scope_required"

// codeToolSchemaChanged is the code of a validate that found a tool the provider lists at a
// schema digest other than the one the connection's current grant pinned it at
// (store.ConnectorToolPin). Sessions leave such a tool out (session.patternGrants and Open), so
// the connection works while the tool does not; the code says which of the two a program sees.
const codeToolSchemaChanged = "connector_tool_schema_changed"

// codeCredentialRejected is the code of a validate whose connection holds a token or key the
// provider no longer takes (a core.Static scheme: bearer, api_key). New (AI-990): a reconnect
// cannot help such a connection, only new credentials, so a program needs to tell it apart
// from an OAuth grant that needs a reconnect. It is also the code of one that reads a revision
// marked broken (AI-1002): saving its credentials again moves it, the same remedy, so one code.
const codeCredentialRejected = "connector_credential_rejected"

// codeConsentRefused is the code of a connection's last validation that is not a validate's:
// the provider refused a consent for a connection that was not connected, with an RFC 6749
// section 4.1.2.1 error other than access_denied (Server.recordRefusal). New (AI-1379).
const codeConsentRefused = "connector_consent_refused"

func (ConnectionValidationStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectionValidationStatus",
		"The result of a validate. With connected, the credential works and the router listed the tools. "+
			"With pending, the connection has no credentials. "+
			"With needs_reauthorization, the provider does not accept the credential: connect the connection again. "+
			"If the code is connector_credential_rejected, save the credentials again. "+
			"With needs_scopes, the grant does not have all the scopes that the tools need: missing_scopes has them. "+
			"With needs_reapproval, the provider changed the schema of a pinned tool, and sessions do not use the tool "+
			"until you approve it again: changed_tools has the tools. "+
			"A tool of a built-in connector that Stream approved at its new schema is not one of them. "+
			"With failed, the router could not list the tools, or the provider refused a consent "+
			"(code connector_consent_refused): error has the reason.",
		validationConnected, validationPending, validationNeedsReauthorization, validationNeedsScopes,
		validationNeedsReapproval, validationFailed)
}

// ConnectionValidationRequest is what a validate may be asked to check beyond the credential.
type ConnectionValidationRequest struct {
	Tools []string `json:"tools,omitempty" doc:"The names of the tools to check the granted scopes for. Leave it out to check every tool the connection lists. A name may also be a tool that the provider lists only once the grant has its scopes. If the app set its scopes with PUT /v1/agents/connectors/{id}/scopes, leaving it out also checks those hidden tools. If you send an empty list, the router checks no tool."`
}

func (*ConnectionValidationRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tools for which a validate checks the granted scopes."
	schema.AdditionalProperties = false
	return schema
}

type validateConnectionRequest struct {
	ID   string `path:"id" doc:"The ID of the connection."`
	Body *ConnectionValidationRequest
}

// ConnectionValidation is what a validate found.
type ConnectionValidation struct {
	ConnectionID       string                        `json:"connection_id"`
	Status             ConnectionValidationStatus    `json:"status"`
	Code               string                        `json:"code,omitempty" doc:"The code for a status other than connected. With needs_scopes, the code is connector_scope_required. With needs_reapproval, the code is connector_tool_schema_changed. With needs_reauthorization, the code is connector_credential_rejected for a bearer, api_key or none connection: save the credentials again with PUT .../credentials."`
	MissingScopes      []string                      `json:"missing_scopes,omitempty" doc:"The scopes that the checked tools need and that the grant does not have, sorted. Only with needs_scopes."`
	ChangedTools       []string                      `json:"changed_tools,omitempty" doc:"The names of the pinned tools whose schema at the provider changed, sorted. A tool of a built-in connector that Stream approved at its new schema is not in the list. It is present only with needs_reapproval. The name (instructions) means that the MCP server of a custom connector changed its instructions."`
	ToolChanges        []ConnectionToolChange        `json:"tool_changes,omitempty" doc:"The pinned version and the listed version of each tool in changed_tools, sorted by name. The server instructions are not in this list: they are in instructions_change. This field is present only with needs_reapproval. It is not in last_validation. The digest of a tool of an HTTP source also covers its method, path, read_only, accepted and flags, which this answer does not show. If the two versions show the same description and input schema but different digests, the change is in one of those."`
	InstructionsChange *ConnectionInstructionsChange `json:"instructions_change,omitempty" doc:"The pinned version and the listed version of the server instructions. This field is present only if changed_tools has the name (instructions). It is not in last_validation."`
	Error              string                        `json:"error,omitempty" doc:"The reason for a status other than connected, for a person to read."`
	ToolsDigest        string                        `json:"tools_digest,omitempty" doc:"The digest of the tool list in GET .../tools. It is absent if the validate did not list the tools."`
	CheckedAt          *time.Time                    `json:"checked_at,omitempty" doc:"The time when the router listed the tools. It is absent if the validate did not list the tools."`
}

func (*ConnectionValidation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The result of a validate of a connection. The router asks the provider for the tools with the credential of the connection."
	return schema
}

type validationResponse struct {
	Body ConnectionValidation
}

// ConnectionToolChange is a tool that sessions do not use until it is approved again.
type ConnectionToolChange struct {
	Name   string                `json:"name" doc:"The name of the tool, as in changed_tools."`
	Pinned ConnectionToolVersion `json:"pinned" doc:"The tool as it was when it was pinned."`
	Listed ConnectionToolVersion `json:"listed" doc:"The tool as the provider lists it now. POST .../tools/approve pins this version."`
}

func (*ConnectionToolChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A tool that the provider changed: the version that is pinned and the version that the provider lists now."
	return schema
}

// ConnectionToolVersion is one version of a tool.
type ConnectionToolVersion struct {
	Description  *string        `json:"description,omitempty" doc:"The description of the tool. It is absent in pinned if the router did not keep the old text of the tool."`
	InputSchema  map[string]any `json:"input_schema,omitempty" doc:"The JSON Schema of the arguments. It is absent if the tool has no input schema, and in pinned if the router did not keep the old text of the tool."`
	SchemaDigest string         `json:"schema_digest" doc:"The SHA-256 digest of the tool definition."`
}

func (*ConnectionToolVersion) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One version of a tool: its description, its input schema and the digest of its definition."
	return schema
}

// ConnectionInstructionsChange is the server instructions that sessions leave out of the prompt
// until they are approved again.
type ConnectionInstructionsChange struct {
	Pinned ConnectionInstructionsVersion `json:"pinned" doc:"The instructions as they were when they were pinned."`
	Listed ConnectionInstructionsVersion `json:"listed" doc:"The instructions that the server sends now. POST .../tools/approve pins this version."`
}

func (*ConnectionInstructionsChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The instructions of an MCP server after the server changed them: the version that is pinned and the version that the server sends now."
	return schema
}

// ConnectionInstructionsVersion is one version of a server's instructions.
type ConnectionInstructionsVersion struct {
	Text   *string `json:"text,omitempty" doc:"The text of the instructions. It is absent in pinned if the router did not keep the old text."`
	Digest string  `json:"digest" doc:"The digest of the instructions."`
}

func (*ConnectionInstructionsVersion) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One version of the instructions of an MCP server: its text and its digest."
	return schema
}

// ConnectionTool is one tool a connection offered when it was last validated.
type ConnectionTool struct {
	Name         string         `json:"name" doc:"The name of the tool at the provider. An agent config grants the tool by this name."`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"input_schema" doc:"The JSON Schema of the arguments."`
	SchemaDigest string         `json:"schema_digest" doc:"The SHA-256 digest of the tool definition. If an agent config grants the tool without a schema_digest, a session pins the tool at this digest. If the digest changes, sessions do not use the tool until you approve it again. For a tool of a built-in connector, Stream may have approved the new definition already. Then sessions keep using the tool and you do not approve it. If the description holds a value of the connection, such as the id of the signed-in user, Stream approves the digest with that value replaced, so the approved digest is not this one: a session that leaves the tool out logs it as masked_digests. A digest that an agent config sets is not covered by Stream's approval: save the config again with the new digest."`
	NeedsScopes  []string       `json:"needs_scopes,omitempty" doc:"The scopes that the connector declares for a call of the tool."`
	ReadOnly     bool           `json:"read_only" doc:"If true, the tool only reads data on the latest revision of the connector. For an HTTP tool, it also only reads on the connection's revision at this digest. For an MCP tool, it also only reads on the connection's revision if a later revision changes fields that the connection uses. Beside a sensitive connector, an agent config accepts such a tool without require_approval by name for MCP, or at the latest revision's schema_digest for HTTP."`
}

// ConnectionTools is the tools a connection offered when it was last validated.
type ConnectionTools struct {
	ConnectionID string                  `json:"connection_id"`
	Tools        []ConnectionTool        `json:"tools"`
	Instructions *ConnectionInstructions `json:"instructions,omitempty" doc:"The instructions of the MCP server of a custom connector for its tools. Sessions add them to the instructions of the agent only if their digest is the pinned digest. It is absent for a built-in connector, and before a validate reads the instructions."`
	Digest       string                  `json:"digest,omitempty" doc:"The digest of the tool list. It is absent before a validate lists the tools."`
	CheckedAt    *time.Time              `json:"checked_at,omitempty" doc:"The time when a validate last listed the tools. It is absent before a validate lists the tools."`
}

// ConnectionInstructions is what a custom connector's server said about using its tools when
// the connection was last validated.
type ConnectionInstructions struct {
	Text   string `json:"text" doc:"The instructions from the server, without leading or trailing white space. It is empty if the server sent no instructions."`
	Digest string `json:"digest" doc:"The digest of the instructions. If the server changes its instructions, a validate gives needs_reapproval with (instructions) in changed_tools. To approve the new text, set the name (instructions) and this digest in POST .../tools/approve."`
}

func (*ConnectionTools) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	// Not a page: it is one connection's snapshot, kept in its row and bounded by what one
	// tools/list response may hold.
	schema.Description = "The tools of a connection, from the last validate that listed them."
	return schema
}

type connectionToolsResponse struct {
	Body ConnectionTools
}

// registerConnectionTools declares the operations that give a connection its credentials,
// check them against the provider, and read back the tools it found. All three are
// server-side only, like every connection operation: credentials are secret, and a user's
// connection is the backend's to manage for the user it acts for.
func (s *Server) registerConnectionTools(route *apirouting.Router) {
	route.Put("/agents/connections/{id}/credentials", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "putConnectionCredentials",
		Summary:     "Set the credentials of a connection",
		Description: "Stores the credentials for the auth_scheme of the connection and connects it. " +
			"expected_revision must be the current revision of the connection. Otherwise, the response is a 409. " +
			"For oauth2_client_credentials, the router gets a token with the client at once. " +
			"For oauth2_code, the values are a grant that the provider issued. refresh_token is optional. " +
			"expires_at is a time in RFC 3339 format. scope has the granted scopes, with the scope separator of the connector. " +
			"The endpoints and the client of the grant come from the connector. " +
			"For a bearer, api_key or none connection, the save also moves the connection to the latest " +
			"revision of the connector, if that revision accepts the auth_scheme and the inputs of the connection. " +
			"If the revision of such a connection is broken and the latest revision does not accept the connection, " +
			"the response is a 400. If the caller cannot read the connection, the response is a 404. " +
			ownerNoLongerTakenDoc +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The connected connection"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.putConnectionCredentials))
	route.Post("/agents/connections/{id}/validate", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "validateConnection",
		Summary:     "Validate a connection",
		Description: "Gets the credential of the connection and asks the provider for the tools of the connection. " +
			"The router renews the credential if necessary. GET .../tools then shows the tools. " +
			"If the connection is not connected, the router does not ask the provider. " +
			"The router compares the granted scopes with the scopes that the tools need: all tools, or the tools in the body. " +
			"If scopes are missing, the status is needs_scopes. " +
			"The router also compares the pinned tools with the list. If a tool has a different schema, the status is " +
			"needs_reapproval, and sessions do not use the tool. If both occur, the status is needs_scopes. " +
			"A tool of a built-in connector that Stream approved at the schema listed now is no change: " +
			"a session that pinned the tool uses it, and it is not in changed_tools. " +
			"Stream approves a description that holds a value of the connection, such as the id of the signed-in user, " +
			"with that value replaced, so GET .../tools can show another digest than the one Stream approved. " +
			"A pinned tool that the provider does not list now is not in changed_tools. " +
			"If the instructions of the MCP server changed, sessions do not add them to the prompt of the agent. " +
			"A validate does not pin tools again: use POST .../tools/approve. " +
			"After the approval, or after an OAuth connection connects again, sessions use the changed tools and instructions. " +
			"If the caller cannot read the connection, the response is a 404. " +
			ownerNoLongerTakenDoc +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The result of the validate"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusConflict},
	}, s.validateConnection))
	route.Get("/agents/connections/{id}/tools", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnectionTools",
		Summary:     "List the tools of a connection",
		Description: "Lists the tools of the connection from the last validate that listed them, with the " +
			"schema digest and the read_only value of each tool. The list is empty before a validate lists the tools. " +
			"If the caller cannot read the connection, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The tools of the connection"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listConnectionTools))
	s.registerToolApprovals(route)
}

// putConnectionCredentials completes the connection's scheme with the values sent and stores
// what it gives under the lock, at the revision the caller read.
func (s *Server) putConnectionCredentials(ctx context.Context, request *putConnectionCredentialsRequest) (*connectionResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	if s.credentials == nil {
		return nil, notConfigured("connectors", "this deployment cannot store credentials")
	}
	sent := request.Body
	// Checked before the scheme runs, so a stale write asks no token endpoint. Checked again
	// under the lock, which is the check that holds.
	if sent.ExpectedRevision != connection.Revision {
		return nil, errStaleRevision
	}
	scheme, found := s.connectors.Schemes[connection.AuthScheme]
	if !found {
		return nil, invalidRequest(fmt.Sprintf("the auth_scheme %q of the connection is not available on this deployment", connection.AuthScheme))
	}
	// New credentials make the connection work again, so the connector must still take its owner.
	// One read of the latest definition serves this check and the revision move below.
	latest, err := s.store.ConnectorDefinitions.Latest(ctx, connection.CustomerID, connection.ConnectorID)
	if err != nil {
		return nil, unseenConnector(err, connection.ConnectorID)
	}
	if err := ownerTakenBy(latest, connection); err != nil {
		return nil, err
	}
	// A token or key saved again is the static scheme's reconnect: no consent ever runs for one,
	// so this write is what moves it to the connector's latest revision, off one marked broken
	// since (AI-1002), as a consent moves an OAuth connection (begin, completeConsent). An
	// imported OAuth grant stays on the revision it was made on. none refuses a consent too
	// (begin), so its empty save moves it the same way. It is not core.Static: a 4xx other
	// than 401 on a validate (refusedStatic) says nothing of a credential it does not have.
	revision := connection.DefinitionRevision
	savedAgain := none.SavedAgain(s.connectors.Schemes, connection.AuthScheme)
	var manifest core.ResolvedManifest
	moved := false
	if savedAgain {
		// The latest revision may no longer take the connection's scheme or inputs, which no
		// write changes after create. A connection on a revision that still works keeps it, as
		// before AI-1002; one on a broken revision has none it can read.
		latestManifest, unfit := definitionManifest(latest, connection)
		if unfit == nil {
			revision, manifest, moved = latest.Revision, latestManifest, true
		} else {
			_, broken, err := s.store.ConnectorBrokenRevisions.Get(ctx, connection.ConnectorID, connection.DefinitionRevision)
			if err != nil {
				return nil, err
			}
			if broken {
				return nil, invalidRequest(fmt.Sprintf("the connection with ID %q uses a broken revision of the connector %q: "+
					"create a new connection", connection.ID, connection.ConnectorID))
			}
		}
	}
	if !moved {
		var err error
		manifest, err = s.connectionManifest(ctx, connection, revision)
		if err != nil {
			return nil, err
		}
	}
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	var previous core.CredentialState
	var credentials core.StoredCredentials
	// Take a shared lock on 846 for customer-client imports so concurrent imports run together
	// while client deletes wait, and release it before reading back or revoking the old grant.
	if connection.AuthScheme == oauth2code.Name && slices.Contains(manifest.Client.Registration, core.ClientCustomer) {
		lockCtx, cancelLock := context.WithTimeout(ctx, s.oauthClientLockWait())
		defer cancelLock()
		var innerErr error
		err := s.store.ConnectorOAuthClients.WithOAuthClientSharedLock(lockCtx, connection.CustomerID, connection.ConnectorID, func() error {
			previous, credentials, innerErr = s.putConnectionCredentialsLocked(ctx, connection, manifest, scheme, ref, sent, revision, savedAgain)
			return nil
		})
		if err != nil {
			if endErr := contextEnded(ctx); endErr != nil {
				return nil, endErr
			}
			if contextEnded(lockCtx) != nil {
				s.logger.WarnContext(ctx, oauthClientLockTimeoutLog,
					"app_id", connection.CustomerID, "connection", connection.ID, "connector", connection.ConnectorID, "error", err)
				return nil, unavailable(fmt.Sprintf("the OAuth client of the connector with ID %q is busy: try again", quote.Value(connection.ConnectorID)))
			}
			return nil, err
		}
		if innerErr != nil {
			return nil, innerErr
		}
	} else {
		var err error
		previous, credentials, err = s.putConnectionCredentialsLocked(ctx, connection, manifest, scheme, ref, sent, revision, savedAgain)
		if err != nil {
			return nil, err
		}
	}
	// Read the committed connection before revoking so a slow revoke cannot push this read past the caller's deadline.
	out, readErr := s.getConnection(ctx, &connectionRequest{ID: connection.ID})
	if previous.Credentials.Scheme != "" &&
		(previous.DefinitionRevision != latest.Revision || latest.Manifest.RevokeOnDelete) &&
		!core.CredentialsShareToken(s.connectors.Schemes, previous.Credentials, credentials) {
		// We revoke the previous grant here because nothing else can revoke a replaced grant later.
		s.revokeAtProvider(ctx, connection, previous, "reconnect")
	}
	return out, readErr
}

func (s *Server) putConnectionCredentialsLocked(ctx context.Context, connection store.ConnectorConnection,
	manifest core.ResolvedManifest, scheme core.Scheme, ref core.ConnectionRef, sent ConnectionCredentials,
	revision int, savedAgain bool) (core.CredentialState, core.StoredCredentials, error) {
	values := sent.Values
	if values == nil {
		values = map[string]string{}
	}
	credentials, account, err := scheme.Complete(ctx, core.CompleteInput{Ref: ref, Manifest: manifest, Supplied: values})
	// When a key is not available (for example, KMS is down), keyFault gives a 503, because the
	// same request can succeed later.
	if errors.Is(err, pgsealed.ErrKeyUnavailable) {
		return core.CredentialState{}, core.StoredCredentials{}, keyFault(ctx, err)
	}
	// These errors are not a refusal of the credentials:
	//   - the router cannot reach the token endpoint,
	//   - the database fails,
	//   - the router cannot read or open the stored OAuth client.
	// Their text can contain hosts, addresses and SQL. The router returns them unchanged, and the
	// caller gets a 500.
	if _, unreached := errors.AsType[net.Error](err); unreached || store.Transient(err) || errors.Is(err, errClientUnreadable) {
		return core.CredentialState{}, core.StoredCredentials{}, err
	}
	if err != nil {
		if refused, ok := errors.AsType[*core.EndpointError](err); ok {
			recordFailure(ctx, err, "")
			return core.CredentialState{}, core.StoredCredentials{}, invalidRequest(refused.Error())
		}
		// The token endpoint refused the client or gave no token (oauth2cc). The caller gets the
		// error code of the provider. The code shows what to correct at the provider. The request
		// log has the cause.
		if outcome, ok := errors.AsType[*core.OutcomeError](err); ok {
			recordFailure(ctx, err, "")
			reason, refused := tokenRefusal(err)
			switch {
			case !refused:
				return core.CredentialState{}, core.StoredCredentials{}, invalidRequest("the provider did not give an access token: try again later")
			case outcome.Outcome.Kind == core.OutcomeInvalidGrant:
				return core.CredentialState{}, core.StoredCredentials{}, invalidRequest("the provider refused the client with " + reason +
					": check client_id, client_secret and the settings of the client at the provider")
			}
			return core.CredentialState{}, core.StoredCredentials{}, invalidRequest("the provider refused the token request with " + reason +
				": check the settings of the client at the provider")
		}
		if _, ok := errors.AsType[*oauth2code.DiscoveryError](err); ok {
			recordFailure(ctx, err, "")
			return core.CredentialState{}, core.StoredCredentials{}, invalidRequest(oauth2code.ErrNoAuthorizationServer.Error())
		}
		// A scheme's error names what is wrong, never the value (core AGENTS.md, «Secrets never
		// print»; contracttest's TestAnErrorAboutAnUnusableValueDoesNotQuoteIt).
		return core.CredentialState{}, core.StoredCredentials{}, invalidRequest(err.Error())
	}
	stale := false
	var committed *core.CredentialState
	var previous core.CredentialState
	// The tokens a write replaces, and those it stores, for a scheme that names them.
	change := core.CredentialChange{Current: core.FingerprintsOf(s.connectors.Schemes, credentials)}
	client, namesClient := core.ClientOf(s.connectors.Schemes, credentials)
	err = s.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		// We clear the previous grant and stale flag on entry because a retry of this closure must start empty.
		previous = core.CredentialState{}
		stale = false
		if state.Revision != sent.ExpectedRevision {
			stale = true
			return false, nil
		}
		// The credential store leaves the revision it committed here (core.CredentialStore).
		committed = state
		previous = *state
		change.Previous = core.FingerprintsOf(s.connectors.Schemes, state.Credentials)
		// A write that connects a connection that was not connected begins a grant, as a
		// consent does (authorizations.go); one that replaces a connected one's keeps it.
		if state.Status != store.ConnectionConnected {
			state.ConnectedAt = time.Now().UTC()
		}
		state.Credentials = credentials
		if namesClient {
			state.Client = client
		}
		state.Status = store.ConnectionConnected
		state.LastError = ""
		// A static credential learns no account; what an earlier consent found stays.
		if account.AccountID != "" {
			state.AccountID = account.AccountID
		}
		if len(account.Metadata) > 0 {
			state.Metadata = account.Metadata
		}
		state.Scopes = account.Scopes
		// The resolver sets it the first time it retrieves an access credential, as after a
		// consent (authorizations.go).
		state.ExpiresAt = time.Time{}
		// A move to another revision begins a new grant, as a reconnect's does: the tools pinned
		// for the old one (store.ConnectorToolPin) are pinned again on the next session.
		if savedAgain && state.DefinitionRevision != revision {
			state.DefinitionRevision = revision
			state.Inputs = declaredInputs(state.Inputs, manifest)
			state.ConnectedAt = time.Now().UTC()
		}
		return true, nil
	})
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return core.CredentialState{}, core.StoredCredentials{}, connectionNotFound(connection.ID)
	}
	if err != nil {
		return core.CredentialState{}, core.StoredCredentials{}, keyFault(ctx, err)
	}
	if stale {
		return core.CredentialState{}, core.StoredCredentials{}, errStaleRevision
	}
	s.auditGrant(ctx, connection.CustomerID, connection.ID, connection.ConnectorID, connection.OwnerType,
		store.AuditGrantCreated, store.AuditReasonCredentials, committed.Revision, "", change)
	return previous, credentials, nil
}

// validateConnection checks the connection (checkConnection) and records what it found as the
// connection's last validation (AI-1052), which GET and list show.
func (s *Server) validateConnection(ctx context.Context, request *validateConnectionRequest) (*validationResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	if s.connectorResolver == nil || s.connectorTransports == nil {
		return nil, errConnectionToolsOff
	}
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	answered := &lastAnswer{}
	// The revision the validate checks: the credential's, or, when none was resolved, the
	// connection's as read before, so a credential saved since is never shown with this result.
	revision := connection.Revision
	var credential core.AccessCredential
	var response *validationResponse
	moved := false
	// The validate reads the definition before the credential. The resolver serves a cached credential
	// without reading the definition, so it would miss a connector the app can no longer see.
	latest, err := s.store.ConnectorDefinitions.Latest(ctx, connection.CustomerID, connection.ConnectorID)
	switch {
	case errors.Is(err, store.ErrNoConnectorDefinition):
		// An app without internal_connectors cannot see an internal connector, so the validate
		// says it does not exist, as the other routes of the connection do.
		response, err = failed(connection, apierr.ConnectorNotFound(quote.Value(connection.ConnectorID)).Message), nil
	case err != nil:
		return nil, err
	default:
		// A session and a consent refuse this connection, so a validate refuses it before it renews
		// the credential.
		if err := ownerTakenBy(latest, connection); err != nil {
			return nil, err
		}
		// The resolver refuses a connection that is not connected before anything is sent, and
		// moves one whose renewal the provider refused; either way the row says what to do.
		credential, err = s.connectorResolver.Resolve(ctx, ref, core.CredentialRequest{})
		if err != nil {
			response, err = s.validationAfter(ctx, connection, err, nil)
		} else {
			revision = credential.Revision
			response, err = s.checkConnection(ctx, connection, credential, request.Body, answered, latest.Manifest)
			if err == nil {
				// The transport resolves its own credential on every request (core/transport.go), so
				// one saved or renewed during the check may be what the provider saw and echoed, and
				// storedError cuts out only credential. pgsealed moves the revision on any change of
				// the stored credentials, so a revision that did not move means every request carried
				// credential; one that moved keeps no provider text.
				var current store.ConnectorConnection
				current, err = s.store.ConnectorConnections.Get(ctx, connection.CustomerID, connection.ID)
				moved = current.Revision != revision
			}
		}
	}
	if err != nil {
		return nil, err
	}
	validation := response.Body
	record := store.ConnectorConnectionValidation{Revision: revision, Status: string(validation.Status),
		Code: validation.Code, CheckedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if !moved {
		record.Error = storedError(validation.Error, s.connectors.Schemes[connection.AuthScheme], credential)
	}
	// The answer is the stored text (AI-1078). GET and list already show record.Error, and a
	// revision that moved keeps no provider text, so the answer is empty then too.
	response.Body.Error = record.Error
	if validation.CheckedAt != nil {
		record.CheckedAt = *validation.CheckedAt
	}
	if status := answered.status(); record.Code == "" && status >= http.StatusBadRequest {
		record.Code = strconv.Itoa(status)
	}
	if err := s.store.ConnectorConnections.SetValidation(ctx, connection.CustomerID, connection.ID, record); err != nil {
		return nil, err
	}
	return response, nil
}

// checkConnection lists the connection's tools through each of its sources with credential,
// the one Resolve gave, stores the list, and compares the granted scopes with what the tools
// need. answered is told the provider's answers. latest is the connector's latest manifest,
// whose approved digests a changed tool is checked against.
func (s *Server) checkConnection(ctx context.Context, connection store.ConnectorConnection, credential core.AccessCredential,
	body *ConnectionValidationRequest, answered *lastAnswer, latest core.Manifest) (*validationResponse, error) {
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	scheme, found := s.connectors.Schemes[connection.AuthScheme]
	if !found {
		return nil, invalidRequest(fmt.Sprintf("the auth_scheme %q of the connection is not available on this deployment", connection.AuthScheme))
	}
	definition, err := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
	if err != nil {
		return nil, err
	}
	manifest, err := definitionManifest(definition, connection)
	if err != nil {
		return nil, err
	}
	subset, err := s.store.ConnectorScopeSubsets.Asked(ctx, connection.CustomerID, connection.ConnectorID, manifest.Scopes)
	if err != nil {
		return nil, err
	}
	// A copy of the connection's client, on the same transport and so the same pool, whose
	// answers the validate reads.
	client := *s.connectorTransports.Client(ref, scheme)
	answered.base, client.Transport = client.Transport, answered
	binding := core.ResolvedBinding{
		Connection: coreConnection(connection),
		Manifest:   manifest,
		HTTP:       &client,
	}
	// The binding has no grant, so the router removes no tool because of the grant. The provider may still hide
	// a tool until the grant has its scopes, and missingScopes reports those scopes as needs_scopes.
	binding.Connection.ScopeSubset = subset
	// The source's requests carry an Exchange, which redacts the provider's words for the log
	// line of a refused credential, as a session's tool call does (session.dispatcher.send).
	observed, exchange := core.WithExchange(ctx)
	var specs []core.ToolSpec
	mcpListed := core.MCPListed{}
	// What a custom connector's server says about its tools goes into the agent's instructions
	// (session.instructionsPinned), so it is stored beside the tools and checked against its pin.
	var said []store.ConnectorTool
	// A connector whose sources send nothing with the credential, such as a channel's, is
	// checked by the read it names, so a token the provider refuses is caught now rather than at
	// the first reply.
	if refused, err := checkCredential(observed, &client, manifest, scheme); err != nil {
		refused = refused && core.IsStatic(s.connectors.Schemes, connection.AuthScheme)
		return s.afterRefusal(ctx, connection, credential, err, answered, exchange, refused)
	}
	for _, kind := range sourceKinds(manifest) {
		source, found := s.connectors.ToolSources[kind]
		if !found {
			return failed(connection, fmt.Sprintf("this deployment has no tool source of the kind %q", kind)), nil
		}
		var listed []core.ToolSpec
		var text string
		instructed, says := source.(core.InstructedSource)
		says = says && strings.HasPrefix(connection.ConnectorID, core.CustomPrefix)
		if says {
			listed, text, err = instructed.DiscoverInstructions(observed, binding)
		} else {
			listed, err = source.Discover(observed, binding)
		}
		if err != nil {
			refused := refusedStatic(s.connectors.Schemes, connection.AuthScheme, answered.status())
			return s.afterRefusal(ctx, connection, credential, err, answered, exchange, refused)
		}
		specs = append(specs, listed...)
		mcpListed.Add(kind, listed)
		if says {
			said = append(said, store.ConnectorTool{Name: core.InstructionsPin, Description: text,
				SchemaDigest: core.InstructionsDigest(text)})
		}
	}

	var checked []string
	if body != nil {
		checked = body.Tools
	}
	if refusal := toolOutsideSubset(manifest, connection.ConnectorID, subset, checked); refusal != nil {
		return nil, refusal
	}
	missing, err := missingScopes(specs, checked, connection.GrantedScopes, manifest, subset)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	tools := make([]store.ConnectorTool, 0, len(specs))
	for _, spec := range specs {
		tools = append(tools, store.ConnectorTool{Name: spec.Name, Description: spec.Description,
			InputSchema: spec.InputSchema, SchemaDigest: spec.SchemaDigest, NeedsScopes: spec.NeedsScopes})
	}
	digest, err := toolsDigest(tools)
	if err != nil {
		return nil, err
	}
	// Append after computing the digest, so tools_digest stays the digest of the tools GET .../tools lists.
	tools = append(tools, said...)
	listedAt := time.Now().UTC().Truncate(time.Microsecond)
	err = s.store.ConnectorConnections.SetTools(ctx, connection.CustomerID, connection.ID, tools, digest, listedAt)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, connectionNotFound(connection.ID)
	}
	if err != nil {
		return nil, err
	}
	// The connection is read again, after Resolve took the credential lock: the copy read
	// before it can be another router's renewal in flight, which Reconcile leaves alone, or
	// predate a consent that began the grant whose pins a session reads now.
	resolved, err := s.store.ConnectorConnections.Get(ctx, connection.CustomerID, connection.ID)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, connectionNotFound(connection.ID)
	}
	if err != nil {
		return nil, err
	}
	// The credential works, so the events its bindings declare are subscribed to, off the
	// request (internal/mcpevents). Nil with connectors off.
	if s.mcpEvents != nil {
		err := s.mcpEvents.Reconcile(ctx, resolved)
		if errors.Is(err, store.ErrNoConnectorConnection) {
			return nil, connectionNotFound(connection.ID)
		}
		if err != nil {
			return nil, err
		}
	}
	// A session pins a tool (session.pinGrants). A validate pins a changed tool only for a custom
	// connection that takes its server's tool edits. Any other changed tool stays left out until it
	// is approved again.
	pins, err := s.store.ConnectorToolPins.SelectPins(ctx, connection.ID, resolved.ConnectedAt)
	if err != nil {
		return nil, err
	}
	for _, instructions := range said {
		specs = append(specs, core.ToolSpec{Name: instructions.Name, Description: instructions.Description,
			SchemaDigest: instructions.SchemaDigest})
	}
	approved := func(spec core.ToolSpec) bool {
		_, approved := latest.ApprovedSpec(mcpListed, spec.Name, resolved.Metadata)
		return approved
	}
	changed := changedTools(specs, pinDigests(pins), approved)
	toolchanges.Count(definition.Manifest, changed)
	takes := resolved.TakeToolEdits && strings.HasPrefix(resolved.ConnectorID, core.CustomPrefix)
	// An approve or another validate can move a pin between the read and the write. The take
	// then writes nothing, so the pins are read again and what is still changed is taken once more.
	for attempt := 0; takes && attempt < 2 && len(changed) > 0; attempt++ {
		taking := takenTools(changed, specs, pins)
		if len(taking) == 0 {
			// Every changed name is a tool the server lists twice, and the copy listed last is pinned already.
			changed = nil
			break
		}
		err := s.store.ConnectorToolPins.TakeToolEdits(ctx, resolved, core.CorrelationOf(ctx).RequestID, taking)
		switch {
		case err == nil:
			changed = nil
		case errors.Is(err, store.ErrConnectorToolPinMoved):
			pins, err = s.store.ConnectorToolPins.SelectPins(ctx, connection.ID, resolved.ConnectedAt)
			if err != nil {
				return nil, err
			}
			changed = changedTools(specs, pinDigests(pins), approved)
		case errors.Is(err, store.ErrToolEditsNotTaken):
			// The app turned the setting off after the row was read: answer as with it off.
			takes = false
		case errors.Is(err, store.ErrNoConnectorConnection):
			return nil, connectionNotFound(connection.ID)
		default:
			return nil, err
		}
	}
	validation := ConnectionValidation{ConnectionID: connection.ID, Status: validationConnected,
		ToolsDigest: digest, CheckedAt: &listedAt}
	if len(missing) > 0 {
		validation.Status, validation.Code, validation.MissingScopes = validationNeedsScopes, codeScopeRequired, missing
		validation.Error = `the grant of the connection does not have the scopes "` + strings.Join(missing, `", "`) +
			`": start a consent that asks for them`
	} else if len(changed) > 0 {
		validation.Status, validation.Code, validation.ChangedTools = validationNeedsReapproval, codeToolSchemaChanged, changed
		validation.ToolChanges, validation.InstructionsChange = toolChanges(changed, specs, pins)
		validation.Error = `the provider changed the pinned tools or instructions "` + strings.Join(changed, `", "`) +
			`": approve them with POST /v1/agents/connections/{id}/tools/approve`
	}
	return &validationResponse{Body: validation}, nil
}

// afterRefusal is what a validate reports after a request it sent with credential failed with
// err: when refused, the provider refused a static credential, which is moved to
// needs_reauthorization first.
func (s *Server) afterRefusal(ctx context.Context, connection store.ConnectorConnection, credential core.AccessCredential,
	err error, answered *lastAnswer, exchange *core.Exchange, refused bool) (*validationResponse, error) {
	if refused {
		// validationAfter answers a fixed sentence with none of the provider's words, so this line keeps them.
		s.logger.Warn("a validate's credential was refused by the provider", "connection", connection.ID,
			"connector", connection.ConnectorID, "provider_status", answered.status(),
			"provider_message", core.LoggedMessage(err, exchange.Redact),
			"provider_body", core.LoggedBody(exchange.ErrorBody()))
		// The 401 path's move (core.Transports invalidates a refused credential nothing
		// renews), so the row and the validate say the same: replace the token or key.
		// Invalidate leaves a connection whose credentials changed since Resolve alone.
		ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
		moveErr := s.connectorResolver.Invalidate(ctx, ref, credential, core.Outcome{Kind: core.OutcomeInvalidGrant})
		if moveErr != nil {
			return nil, moveErr
		}
	}
	return s.validationAfter(ctx, connection, err, answered)
}

// maxCheckedBytes is how much of the credential check's answer is read before the connection
// is closed: only a refusal's is classified, and draining a small one lets its connection be
// reused.
const maxCheckedBytes = 64 << 10

// checkCredential sends a GET to the manifest's credential_check endpoint with the connection's
// client, when it names one, and fails unless the provider answers 2xx. Its answer says only
// whether the provider took the credential. refused says it did not: a 401 (RFC 9110 section
// 15.5.2, the request «lacks valid authentication credentials»), or any answer scheme's
// Classify reads as a refused grant, such as a Bearer challenge naming invalid_token (RFC 6750
// section 3.1) on a 400. Narrower than refusedStatic: the check's read is one the manifest
// names, not the server the tools come from, so a bare 403 (an edge in front of the provider,
// such as Cloudflare's), a 400 or a 404 may be the read's fault or the network's rather than
// the token's. It fails the validate without moving a connection that sends fine.
func checkCredential(ctx context.Context, client *http.Client, manifest core.ResolvedManifest,
	scheme core.Scheme) (refused bool, err error) {
	endpoint, found := manifest.Endpoints[core.CredentialCheck]
	if !found {
		return false, nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, stack.Wrap(err)
	}
	response, err := client.Do(request)
	if err != nil {
		return false, stack.Wrap(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, read := io.ReadAll(io.LimitReader(response.Body, maxCheckedBytes))
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		return false, nil
	}
	refused = response.StatusCode == http.StatusUnauthorized ||
		scheme.Classify(response, body, read).Kind == core.OutcomeInvalidGrant
	return refused, stack.Wrap(fmt.Errorf("the provider sent the HTTP status %d to the credential check", response.StatusCode))
}

// changedTools is the listed tools pinned at another schema digest than the one listed now, by
// name, sorted. A pinned tool specs does not hold is left out: the provider dropped it, and
// approving it again cannot bring it back, so a session not offering it is no drift to report.
// A tool that Stream approved as listed is left out too, since a session offers it.
func changedTools(specs []core.ToolSpec, pins map[string]string, approved func(core.ToolSpec) bool) []string {
	var changed []string
	for _, spec := range specs {
		if pin, pinned := pins[spec.Name]; pinned && pin != spec.SchemaDigest && !approved(spec) {
			changed = append(changed, spec.Name)
		}
	}
	slices.Sort(changed)
	return changed
}

// pinDigests is the digest of each pin, by tool name.
func pinDigests(pins map[string]store.ConnectorToolPin) map[string]string {
	digests := make(map[string]string, len(pins))
	for name, pin := range pins {
		digests[name] = pin.SchemaDigest
	}
	return digests
}

// specsByName is specs by tool name.
func specsByName(specs []core.ToolSpec) map[string]core.ToolSpec {
	listed := make(map[string]core.ToolSpec, len(specs))
	for _, spec := range specs {
		listed[spec.Name] = spec
	}
	return listed
}

// takenTools is each changed tool at the version listed now, with the definition its pin kept.
// A server can list one name twice, and the pin move writes one pin for a name, so each name is
// taken once, at the copy listed last. A name whose last copy is pinned already is not taken.
// It leaves changed as it is, since the answer still reads it.
func takenTools(changed []string, specs []core.ToolSpec, pins map[string]store.ConnectorToolPin) []store.ApprovedTool {
	listed := specsByName(specs)
	tools := make([]store.ApprovedTool, 0, len(changed))
	for _, name := range slices.Compact(slices.Clone(changed)) {
		spec, pin := listed[name], pins[name]
		if spec.SchemaDigest == pin.SchemaDigest {
			continue
		}
		tool := store.ApprovedTool{Name: name, SchemaDigest: spec.SchemaDigest, PreviousSchemaDigest: pin.SchemaDigest,
			Description: spec.Description, InputSchema: spec.InputSchema}
		if kept, found := pin.KeptDefinition(); found {
			tool.Previous = &kept
		}
		tools = append(tools, tool)
	}
	return tools
}

// toolChanges returns the pinned and the listed version of each tool in changed, in that order. It
// returns the instructions separately, if changed has the name (instructions).
func toolChanges(changed []string, specs []core.ToolSpec, pins map[string]store.ConnectorToolPin) ([]ConnectionToolChange, *ConnectionInstructionsChange) {
	listed := specsByName(specs)
	var tools []ConnectionToolChange
	var instructions *ConnectionInstructionsChange
	for _, name := range changed {
		spec, pin := listed[name], pins[name]
		kept, found := pin.KeptDefinition()
		if name == core.InstructionsPin {
			instructions = &ConnectionInstructionsChange{
				Pinned: ConnectionInstructionsVersion{Digest: pin.SchemaDigest},
				Listed: ConnectionInstructionsVersion{Text: &spec.Description, Digest: spec.SchemaDigest},
			}
			if found {
				instructions.Pinned.Text = &kept.Description
			}
			continue
		}
		change := ConnectionToolChange{Name: name,
			Pinned: ConnectionToolVersion{SchemaDigest: pin.SchemaDigest},
			Listed: ConnectionToolVersion{Description: &spec.Description, InputSchema: spec.InputSchema, SchemaDigest: spec.SchemaDigest},
		}
		if found {
			change.Pinned.Description, change.Pinned.InputSchema = &kept.Description, kept.InputSchema
		}
		tools = append(tools, change)
	}
	return tools, instructions
}

// missingScopes returns the scopes that the checked tools need and granted does not meet, sorted.
// With no names it checks every tool, and with a subset also the tools the provider hides. A name
// the connection does not offer is an error, unless the provider hides that tool until a grant (stepUpTools).
func missingScopes(specs []core.ToolSpec, names, granted []string, manifest core.ResolvedManifest, subset []string) ([]string, error) {
	needs := map[string][]string{}
	for _, spec := range specs {
		needs[spec.Name] = spec.NeedsScopes
	}
	stepUp := stepUpTools(manifest, subset, granted)
	if names == nil {
		names = slices.Collect(maps.Keys(needs))
		if subset != nil {
			names = append(names, slices.Collect(maps.Keys(stepUp))...)
		}
	}
	var missing []string
	for _, name := range names {
		scopes, offered := needs[name]
		if !offered {
			scopes, offered = stepUp[name]
		}
		if !offered {
			return nil, fmt.Errorf("the connection has no tool with the name %q", quote.Value(name))
		}
		for _, scope := range scopes {
			if !manifest.Scopes.Meets(granted, scope) && !slices.Contains(missing, scope) {
				missing = append(missing, scope)
			}
		}
	}
	slices.Sort(missing)
	return missing, nil
}

// stepUpTools returns the needs_scopes of each tool that the mcp source declares, if the app asks for
// all of the tool's scopes and granted lacks one. The provider may not list such a tool yet, but a
// consent adds its scopes and Slack's MCP server then lists it.
func stepUpTools(manifest core.ResolvedManifest, subset, granted []string) map[string][]string {
	rule := core.MCPSource(manifest.ToolSources)
	if rule == nil {
		return nil
	}
	asked := manifest.Scopes.Asked(subset)
	stepUp := map[string][]string{}
	for _, tool := range rule.Tools {
		lacking := slices.ContainsFunc(tool.NeedsScopes, func(scope string) bool { return !manifest.Scopes.Meets(granted, scope) })
		if lacking && len(rule.UnaskedScopes(asked, tool.Name)) == 0 {
			stepUp[tool.Name] = tool.NeedsScopes
		}
	}
	return stepUp
}

// toolOutsideSubset refuses a checked tool that needs a scope the connector lists but the app
// does not ask for (subset). A consent cannot ask for that scope, so needs_scopes would send
// the caller to one that cannot help.
func toolOutsideSubset(manifest core.ResolvedManifest, connectorID string, subset, names []string) error {
	rule := core.MCPSource(manifest.ToolSources)
	if rule == nil {
		return nil
	}
	asked := manifest.Scopes.Asked(subset)
	for _, name := range names {
		if len(rule.UnaskedScopes(manifest.Scopes, name)) > 0 {
			continue
		}
		if outside := rule.UnaskedScopes(asked, name); len(outside) > 0 {
			return scopeSubsetOutdated(fmt.Sprintf("the tool %q needs scopes that the app does not ask for (%s): add them with %s",
				quote.Value(name), quotedList(outside), scopesOperation(connectorID)))
		}
	}
	return nil
}

// quotedList is each value quoted, joined by commas.
func quotedList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, strconv.Quote(quote.Value(value)))
	}
	return strings.Join(quoted, ", ")
}

// lastAnswer is the provider's status for the last request of a validate that was answered, 0
// when none was: the answer the validate failed on, since an MCP client stops at the first
// failed request (go-sdk v1.8.0, MaxRetries -1 in sources/mcp). The DELETE that ends an MCP
// session is left out: a source sends it when it closes the session after the failure, and a
// server «MAY respond to this request with HTTP 405 Method Not Allowed» (MCP 2025-11-25,
// Transports, «Session Management»).
// It also notes an answer whose body broke off before its end.
type lastAnswer struct {
	base   http.RoundTripper
	mu     sync.Mutex
	answer int
	broken atomic.Bool
}

func (a *lastAnswer) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := a.base.RoundTrip(request)
	if err != nil || request.Method == http.MethodDelete {
		return response, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answer = response.StatusCode
	response.Body = answerBody{ReadCloser: response.Body, broken: &a.broken}
	return response, err
}

// brokeOff says whether the body of an answer failed to read to its end.
func (a *lastAnswer) brokeOff() bool {
	return a.broken.Load()
}

// answerBody is an answer's body that notes a read that failed before its end.
type answerBody struct {
	io.ReadCloser
	broken *atomic.Bool
}

func (b answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.broken.Store(true)
	}
	return n, err
}

func (a *lastAnswer) status() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.answer
}

// maxStoredErrorBytes caps the error a last validation keeps. A provider's error body reaches
// it whole: go-sdk v1.8.0 copies the body of a non-transient non-2xx answer into the error
// (mcp/streamable.go checkResponse), up to the 4 MiB the mcp source reads
// (sources/mcp/source.go maxResponseBytes), and a list page of up to 200 connections
// (listConnectionsRequest.Limit) would serve 800 MiB of them. 1 KiB is a choice, unverified
// and not measured: it keeps every error the router writes itself whole (the longest, a
// broken revision's, is under 300 bytes before the manifest's reason) and the start of a
// provider's, which is what a person reads first.
const maxStoredErrorBytes = 1 << 10

// storedErrorCut ends an error that was cut at maxStoredErrorBytes.
const storedErrorCut = " [cut]"

// storedRedacted stands for a credential value cut out of an error.
const storedRedacted = "[redacted]"

// storedError is text as a last validation keeps it: every value scheme sends credential as cut
// out, since a provider can echo a request in its error (an Authorization header in a JSON-RPC
// error message), then at most maxStoredErrorBytes of what is left, never splitting a UTF-8
// sequence. The validate answer is this text too (AI-1078).
func storedError(text string, scheme core.Scheme, credential core.AccessCredential) string {
	for _, value := range sentValues(scheme, credential) {
		text = strings.ReplaceAll(text, value, storedRedacted)
	}
	if len(text) <= maxStoredErrorBytes {
		return text
	}
	return quote.CutAtRune(text, maxStoredErrorBytes-len(storedErrorCut)) + storedErrorCut
}

// sentValues are the header values scheme's Wrap puts on a request for credential, longest
// first, and each one's part after its auth scheme (the token in "Bearer <token>", RFC 6750
// section 2.1), since a provider may echo either. Wrap is asked rather than the credential read,
// since only the scheme that issued it reads its secret (core.AccessCredential.Secret). Nothing
// is sent: the request stops at headerCatch. A zero credential or no scheme sends none.
func sentValues(scheme core.Scheme, credential core.AccessCredential) []string {
	if scheme == nil || credential.Scheme == "" {
		return nil
	}
	caught := &headerCatch{}
	request, err := http.NewRequest(http.MethodGet, "https://validate.invalid/", nil)
	if err != nil {
		return nil
	}
	_, _ = scheme.Wrap(caught, credential).RoundTrip(request) //nolint:bodyclose // headerCatch returns no response
	var values []string
	for _, sent := range caught.header {
		for _, value := range sent {
			if value != "" {
				values = append(values, value)
			}
			if _, token, found := strings.Cut(value, " "); found && token != "" {
				values = append(values, token)
			}
		}
	}
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	return values
}

// headerCatch is a RoundTripper that keeps the header of the request it is handed and sends
// nothing.
type headerCatch struct {
	header http.Header
}

func (c *headerCatch) RoundTrip(request *http.Request) (*http.Response, error) {
	c.header = request.Header.Clone()
	return nil, errors.New("api: a caught request is not sent")
}

// refusedStatic says a validate whose provider last answered status moves a connection of
// scheme to needs_reauthorization (Kanat, 2026-10-10, AI-1052): a bearer or api_key credential
// answered with any 4xx (RFC 9110 section 15.5, client errors) but 429. A provider can refuse a
// token it does not take with something other than 401: GitHub's MCP server answers a wrong
// token with 400 Bad Request (E2E F60). A 429 (RFC 6585 section 4) says to wait, not that the
// credential is wrong. A 5xx, a timeout or no answer says nothing about the credential, and
// keeps the status. OAuth grants keep the 401-only rule, as tool calls do (core.Transports):
// a reconnect, not a new token, is their remedy, and a 4xx on validate does not prove one is due.
func refusedStatic(schemes map[string]core.Scheme, scheme string, status int) bool {
	return core.IsStatic(schemes, scheme) && status >= http.StatusBadRequest && status < http.StatusInternalServerError &&
		status != http.StatusTooManyRequests
}

// validationAfter is what a validate reports after the resolver or a source failed: the
// connection's status when the failure moved it off connected (a refused credential, which
// the transport invalidated), and failed with why otherwise. answered is what the provider
// answered the source's requests, nil when the cause came from getting the credential before
// any request.
func (s *Server) validationAfter(ctx context.Context, connection store.ConnectorConnection, cause error,
	answered *lastAnswer) (*validationResponse, error) {
	// A key that cannot be used says nothing about the connection, so nothing is recorded:
	// the last validation stays as it was.
	if errors.Is(cause, pgsealed.ErrKeyUnavailable) {
		return nil, keyFault(ctx, cause)
	}
	now, err := s.store.ConnectorConnections.Get(ctx, connection.CustomerID, connection.ID)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, connectionNotFound(connection.ID)
	}
	if err != nil {
		return nil, err
	}
	// The resolver gives a connection on a revision marked broken no credential and leaves it
	// connected. A token or key is moved off it by saving it again (putConnectionCredentials),
	// never by a consent, so the validate says that, with the code of a rejected one: the
	// remedy a program branches on is the same (AI-1002). An OAuth connection fails as before.
	if now.Status == store.ConnectionConnected && none.SavedAgain(s.connectors.Schemes, now.AuthScheme) {
		_, broken, err := s.store.ConnectorBrokenRevisions.Get(ctx, now.ConnectorID, now.DefinitionRevision)
		if err != nil {
			return nil, err
		}
		if broken {
			return &validationResponse{Body: ConnectionValidation{ConnectionID: now.ID, Status: validationNeedsReauthorization,
				Code: codeCredentialRejected, Error: fmt.Sprintf("the connection with ID %q uses a broken revision of the connector %q: "+
					"save the credentials again with PUT /v1/agents/connections/{id}/credentials", now.ID, now.ConnectorID)}}, nil
		}
	}
	switch now.Status {
	case store.ConnectionPending:
		return &validationResponse{Body: ConnectionValidation{ConnectionID: now.ID, Status: validationPending,
			Error: "the connection has no credentials: start a consent or set the credentials"}}, nil
	case store.ConnectionNeedsReauthorization:
		validation := ConnectionValidation{ConnectionID: now.ID, Status: validationNeedsReauthorization, Error: now.LastError}
		if none.SavedAgain(s.connectors.Schemes, now.AuthScheme) {
			validation.Code = codeCredentialRejected
		}
		return &validationResponse{Body: validation}, nil
	}
	// A fault of the router's own, such as a store error, is nothing the caller can act on, and its
	// text names tables and keys, so the answer is a fixed sentence and the request log has the cause.
	if routerFault(cause, answered == nil) {
		recordFailure(ctx, cause, stack.Trace(cause))
		return failed(now, connectionFault), nil
	}
	// A provider the router could not reach is kept as a fixed reason, since the error names
	// hosts and addresses, the router's own among them; the request log has it. So is an answer
	// whose body broke off, such as a connection reset: go-sdk v1.8.0 keeps only the text of that
	// read error (mcp/streamable.go handleJSON, "failed to read body: %v"), so it is no net.Error.
	if _, unreached := errors.AsType[net.Error](cause); unreached || answered != nil && answered.brokeOff() {
		recordFailure(ctx, cause, stack.Trace(cause))
		return failed(now, providerUnreachable), nil
	}
	// The error of a renewal that the token endpoint refused contains the error code of the
	// provider. The error of a renewal that failed for a short time, for example a rate limit or
	// a 5xx, contains a fixed reason. The request log has the cause of both.
	if errors.Is(cause, resolver.ErrTemporarilyUnavailable) {
		recordFailure(ctx, cause, stack.Trace(cause))
		if reason, refused := tokenRefusal(cause); refused {
			return failed(now, "the provider refused the renewal of the credential with "+reason), nil
		}
		return failed(now, credentialNotRenewed), nil
	}
	// The error says what failed and where, never a credential: the transport applies those
	// below everything that writes an error (core AGENTS.md, «Secrets never print»).
	return failed(now, cause.Error()), nil
}

// tokenRefusal describes the refusal of the token endpoint in err: its error code, or its HTTP
// status if it gave no code. refused is false if the same request can succeed after the answer,
// for example after a rate limit or a 5xx, or if the token endpoint gave no answer.
func tokenRefusal(err error) (reason string, refused bool) {
	answer, ok := errors.AsType[*oauth2code.TokenError](err)
	if !ok || answer.Status == http.StatusTooManyRequests || answer.Status >= http.StatusInternalServerError {
		return "", false
	}
	if answer.Code == "" {
		return fmt.Sprintf("the HTTP status %d", answer.Status), true
	}
	return fmt.Sprintf("the error %q", answer.Code), true
}

// routerFault says whether cause is a resolver's error the caller cannot act on. fromResolver
// says it came from getting the credential before any request. The transport also gets the
// credential of each request a source sends, and the request's error wraps that error in a
// *url.Error, which is a net.Error; so the core.ResolveError inside is judged as a resolver's.
// A resolver's net.Error, such as a store that could not be reached, is not one.
func routerFault(cause error, fromResolver bool) bool {
	if resolved, ok := errors.AsType[*core.ResolveError](cause); ok {
		cause, fromResolver = resolved.Err, true
	}
	_, unreached := errors.AsType[net.Error](cause)
	return fromResolver && !unreached && !credentialAdvice(cause)
}

// credentialAdvice says whether a resolver's error tells the caller something to act on: the
// connection needs a reconnect, the provider could not renew the credential just now, or the
// router refused an endpoint the connector names, which the app can correct in a custom one, or
// the connector's manifest, OAuth client or token lifetime cannot be used as configured.
func credentialAdvice(err error) bool {
	_, refused := errors.AsType[*core.EndpointError](err)
	_, manifest := errors.AsType[*oauth2code.ManifestError](err)
	_, client := errors.AsType[*oauth2code.ClientError](err)
	return refused || manifest || client || errors.Is(err, oauth2cc.ErrNoLifetime) || errors.Is(err, resolver.ErrNotConnected) || errors.Is(err, resolver.ErrTemporarilyUnavailable)
}

// listConnectionTools reads back the tools a validate stored.
func (s *Server) listConnectionTools(ctx context.Context, request *connectionRequest) (*connectionToolsResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	// The connection's revision is checked when it has an HTTP source or does not read as the
	// latest (an MCP one too), because it still runs those tools. The latest revision must
	// also mark the tool read_only.
	// A connector the app can no longer see has no definition: a save skips such a binding, so
	// no tool of it is a read (read_only false) and the tools are still listed.
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, connection.CustomerID, connection.ConnectorID)
	if err != nil && !errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, err
	}
	known := err == nil
	pinned := definition
	if known && connection.DefinitionRevision != definition.Revision {
		revision, err := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			known = false
		} else if err != nil {
			return nil, err
		} else if core.HTTPSource(revision.Manifest.ToolSources) != nil || !revision.Manifest.ReadsAsConnection(definition.Manifest) {
			// A revision that does not read as the latest is judged on its own, as the sensitive
			// rule judges it (sensitive.ConfigComplaint).
			pinned = revision
		}
	}
	tools := make([]ConnectionTool, 0, len(connection.CachedTools))
	var instructions *ConnectionInstructions
	for _, tool := range connection.CachedTools {
		if tool.Name == core.InstructionsPin {
			instructions = &ConnectionInstructions{Text: tool.Description, Digest: tool.SchemaDigest}
			continue
		}
		grant := store.ToolGrant{Name: tool.Name, SchemaDigest: tool.SchemaDigest}
		tools = append(tools, ConnectionTool{Name: tool.Name, Description: tool.Description,
			InputSchema: maps.Clone(tool.InputSchema), SchemaDigest: tool.SchemaDigest,
			NeedsScopes: slices.Clone(tool.NeedsScopes),
			ReadOnly:    known && !definition.Manifest.SendsOutTool(tool.Name) && !sensitive.GrantSendsOut(pinned.Manifest, grant)})
	}
	return &connectionToolsResponse{Body: ConnectionTools{ConnectionID: connection.ID, Tools: tools,
		Instructions: instructions, Digest: connection.ToolsDigest, CheckedAt: connection.ToolsCheckedAt}}, nil
}

// failed is a validate that could not list the tools, saying why.
func failed(connection store.ConnectorConnection, why string) *validationResponse {
	return &validationResponse{Body: ConnectionValidation{ConnectionID: connection.ID, Status: validationFailed, Error: why}}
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

// toolsDigest is the SHA-256, in hex, of the tools' JSON: the prototype's connectorToolsDigest
// (internal/api/connectors.go:1246 on codex/connector-support at cf62af0d).
func toolsDigest(tools []store.ConnectorTool) (string, error) {
	data, err := json.Marshal(tools)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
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
	}
}
