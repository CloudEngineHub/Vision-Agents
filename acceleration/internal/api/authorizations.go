package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The browser routes of a consent. The launch path and the callback path are the prototype's
// (connectorOAuthLaunchPath in internal/api/connectors.go and CallbackPath in
// internal/mcp/oauth.go:119 on codex/connector-support at cf62af0d), so a redirect URI
// registered with a provider for the prototype still matches.
const (
	// ConnectorCallbackPath is where a provider sends the browser back to: the redirect URI
	// is ROUTER_PUBLIC_URL followed by it.
	ConnectorCallbackPath = routes.ConnectorCallbackPath
	// ConnectorClientMetadataPath is where the router's OAuth Client ID Metadata Document is
	// served. CIMD (draft-ietf-oauth-client-id-metadata-document-02 section 3) lets the
	// client choose any https URL with a path; this one is the prototype's ClientMetadataPath
	// (internal/mcp/oauth.go:122 at cf62af0d). It is not a registered well-known URI
	// (RFC 8615 section 3.1), which is unverified as a problem for any server.
	ConnectorClientMetadataPath = routes.ConnectorClientMetadataPath
	connectorLaunchPath         = routes.ConnectorLaunchPath
)

// connectorCallbackURL is the redirect URI every consent of a router at publicURL sends, and
// so the one a provider has to have registered for the OAuth client: publicURL followed by
// ConnectorCallbackPath. It is empty when publicURL is empty or invalid, since no consent can start then.
func connectorCallbackURL(publicURL string) string {
	base := strings.TrimRight(publicURL, "/")
	if !egress.ValidBaseURL(base) {
		return ""
	}
	return base + ConnectorCallbackPath
}

const (
	// attemptLifetime is how long a consent may take, from authorize to callback. It is RFC
	// 6749 section 4.1.2's recommended maximum authorization code lifetime (10 minutes), the
	// prototype's connectorAuthorizationLifetime and oauth2code's attemptTTL, so no attempt
	// outlives the code it is waiting for and the scheme's own expiry agrees with the row's.
	attemptLifetime = 10 * time.Minute
	// handoffBytes is the size of the handoff token and of the browser cookie's value, two
	// separate tokens. 32 random octets, as oauth2code's state: a guess succeeds with
	// probability 2^-256, below the 2^-128 RFC 6749 section 10.10 requires and the 2^-160 it
	// recommends for a token an attacker must not guess.
	handoffBytes = 32
	// nonceBytes is the launch page's CSP nonce: 128 bits, the minimum CSP Level 3 section
	// 7.1 («Nonce Reuse») says a nonce SHOULD have, fresh for every response.
	nonceBytes = 16
	// maxHandoffBody bounds the handoff's JSON, which holds one 43-character token. 4096 is
	// the prototype's io.LimitReader in connectorOAuthLaunchHandoff; not measured.
	maxHandoffBody = 4096
	// attemptCookiePrefix names the cookie that binds an attempt to the browser that began
	// it, one cookie per attempt so two consents in one browser do not overwrite each other.
	// The prototype's name (connectorAuthorizationCookieName at cf62af0d).
	attemptCookiePrefix = "va_connector_oauth_"
	// clientMetadataMaxAge is how long an authorization server may cache the client metadata
	// document; CIMD section 5.2 has it follow HTTP cache headers (RFC 9111). 300 seconds is
	// the prototype's (connectorOAuthClientMetadataHandler at cf62af0d); unverified, not
	// measured.
	clientMetadataMaxAge = "public, max-age=300"
	// accountSwitchError is the connection's last_error after a consent for another account.
	// The prototype's wording, shortened (finishConnectorLogin at cf62af0d).
	accountSwitchError = "the last consent returned a different provider account: create a new connection for that account"
)

// unauthorizedClientHint follows a consent the provider refused with unauthorized_client, «The
// client is not authorized to request an authorization code using this method» (RFC 6749
// section 4.1.2.1), with the redirect URI the provider's admin allows it with. Gong answers it
// until its tech admin adds the router as an MCP integration (staging, 2026-10-16T15:11:14Z,
// AI-1379; providers/gong.yaml).
const unauthorizedClientHint = ": ask an admin at the provider to allow this client with the redirect URI %q"

// Where a consent ended, sent to the return_url or the dashboard as the status query parameter.
const (
	consentConnected       = "connected"
	consentDenied          = "denied"
	consentFailed          = "failed"
	consentAccountMismatch = "account_mismatch"
	// consentAwaitingConfirmation is a consent whose grant waits for the session's user to confirm it.
	consentAwaitingConfirmation = "awaiting_confirmation"
)

// errNoAttempt is the one answer for a callback or a handoff whose attempt cannot be used:
// unknown, expired, already used, sealed for another row, or for a deleted connection. One
// answer, as store.ErrNoAuthorizationAttempt is one error, so a probe learns nothing.
var errNoAttempt = invalidRequest("the consent does not exist, expired or ended: start a new consent")

// errNoConsentToConfirm answers every confirm_consent that confirms nothing, so a caller cannot tell a wrong code
// from a consent of another user.
var errNoConsentToConfirm = invalidRequest("no consent waits for this confirmation: check authorization_id and confirmation_code")

// errConsentPolicyUnavailable is the answer when a session cannot begin a consent because the app policy, which says
// whether the consent waits for a confirmation, could not be read.
var errConsentPolicyUnavailable = unavailable("the router cannot read the app policy now: try again in a few minutes")

// errAttemptKeyUnavailable is the answer when an attempt could not be opened because the app's
// data key is unavailable. The attempt is unchanged, and the request log has the cause.
var errAttemptKeyUnavailable = unavailable("the router cannot read the consent now: try again in a few minutes")

// attemptRecord is the record label the appkeys counters use for authorization attempts.
const attemptRecord = "connector_authorization_attempts"

// The series starts at 0 when the router starts, so a dashboard has a series to read before the
// first attempt opens under the router's key.
func init() {
	appkeys.StartCounting(attemptRecord)
}

// AuthorizationKind is why an attempt was started.
type AuthorizationKind string

func (AuthorizationKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AuthorizationKind",
		"The kind of consent. With consent, the connection is pending. "+
			"With reconnect, the connection was connected before. If it has a provider account, the consent must return the same account.",
		store.AttemptConsent, store.AttemptReconnect)
}

// Authorization is a consent in flight, as the backend that started it is shown it.
type Authorization struct {
	ID           string            `json:"id" doc:"The ID of the consent."`
	Kind         AuthorizationKind `json:"kind"`
	LaunchURL    string            `json:"launch_url" doc:"The URL of the launch page of the router. Open it in a popup from a page with the origin of return_url, or of the dashboard if you did not set return_url. The page then sends the browser to the provider."`
	HandoffToken string            `json:"handoff_token" doc:"The token for the launch page. Send it to the page with postMessage from the origin of return_url or of the dashboard. Do not put it in a query string. A native app, or the local page of a CLI with an http loopback return_url, puts it in the fragment of launch_url. The router binds the consent to the first browser that sends the token, and refuses a second handoff."`
	ExpiresAt    time.Time         `json:"expires_at" doc:"The time when the consent expires, 10 minutes after it started. After this time, the router refuses the handoff and the callback."`
}

func (*Authorization) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A started consent for a connection."
	return schema
}

type createAuthorizationRequest struct {
	ID   string `path:"id" doc:"The ID of the connection."`
	Body *AuthorizationRequest
}

// The return_url rules live in returnurl, so a payload package can use them too. This delegate spares the call sites
// here.
func checkReturnURL(raw string) error { return returnurl.Check(raw) }

// AuthorizationRequest is what a backend may tell a consent it starts.
type AuthorizationRequest struct {
	Email     string `json:"email,omitempty" doc:"The email address of the end user. For a connection that a user owns, if the connector sets owner_email, the account that the user signs in with must have this email address."`
	ReturnURL string `json:"return_url,omitempty" doc:"The page of your app where the browser goes when the consent ends. The router adds connection_id and status to its query. By default, the browser goes to the dashboard. It must be an absolute https URL. For a native app, use its private-use scheme in reverse domain form, for example com.example.app:/connected. It needs no entry in allowed_return_urls of the app policy."`
}

type authorizationResponse struct {
	Body Authorization
}

// attempt is what an authorization attempt seals: everything the handoff and the callback
// need, so neither trusts a value the browser sends beyond the state and the cookie.
type attempt struct {
	ConnectorID        string `json:"connector_id"`
	DefinitionRevision int    `json:"definition_revision"`
	Scheme             string `json:"scheme"`
	// Handoff is the handoff token the backend was answered.
	Handoff string `json:"handoff"`
	// Cookie is the browser cookie's value, chosen at the handoff and empty before it. It is
	// not the handoff token, which the backend and the dashboard's script also hold.
	Cookie       string `json:"cookie,omitempty"`
	AuthorizeURL string `json:"authorize_url"`
	// State is the scheme's BeginOutput.State, handed back to Complete.
	State json.RawMessage `json:"scheme_state"`
	// ReturnURL is the backend's return_url: the launch page's opener origin and where the
	// callback sends the browser. Empty, as in an attempt sealed before it existed, is the
	// dashboard. A native app's own scheme has no origin: its launch page reads the handoff
	// token from its fragment.
	ReturnURL string `json:"return_url,omitempty"`
	// OwnerEmail is the email address asserted by the backend when starting the consent.
	OwnerEmail string `json:"owner_email,omitempty"`
	// ConfirmUser is the user of the session that began the consent. When it is set, the callback keeps the grant
	// in Held, and the grant is stored only after a watcher of ConfirmSession sends ConfirmationCode back as this
	// user, of ConfirmKind.
	ConfirmUser      string     `json:"confirm_user,omitempty"`
	ConfirmSession   string     `json:"confirm_session,omitempty"`
	ConfirmKind      auth.Kind  `json:"confirm_kind,omitempty"`
	ConfirmationCode string     `json:"confirmation_code,omitempty"`
	Held             *heldGrant `json:"held,omitempty"`
}

// confirmation is who confirms a consent before its grant is stored: the session that began it, and that session's
// user. The zero value is a consent whose callback stores the grant at once.
type confirmation struct {
	session string
	kind    auth.Kind
	user    string
}

// heldGrant is what the provider granted at the callback of a consent that waits for its user to confirm it.
type heldGrant struct {
	Credentials core.StoredCredentials `json:"credentials"`
	Account     core.AccountInfo       `json:"account"`
}

// heldState is the grant the consent holds for its user to confirm, as revokeAtProvider takes it. It is zero when the
// consent holds none, and revokeAtProvider then revokes nothing.
func (a attempt) heldState() core.CredentialState {
	if a.Held == nil {
		return core.CredentialState{}
	}
	return core.CredentialState{Credentials: a.Held.Credentials, Metadata: a.Held.Account.Metadata, DefinitionRevision: a.DefinitionRevision}
}

// registerAuthorizations declares the one Huma operation of the consent flow. It is
// server-side only, like every connection operation: a user-owned connection's consent is
// started by the backend for the user it acts for (architecture doc, one-way door 7), and
// the end user's browser only ever sees the launch page that backend hands it.
func (s *Server) registerAuthorizations(route *apirouting.Router) {
	route.Post("/agents/connections/{id}/authorizations", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "createAuthorization",
		Summary:       "Start a consent",
		DefaultStatus: http.StatusCreated,
		Description: "Starts the consent of the provider for a connection. " +
			"Open launch_url in a popup from a page with the origin of return_url, or of the dashboard if you do not set " +
			"return_url. When the launch page is ready, send handoff_token to it with postMessage. The page accepts " +
			"handoff_token from that origin, or, for a native app or a loopback http return_url, from the fragment of " +
			"launch_url. The browser goes to " +
			"the provider and then back to the router. The router stores the grant and sends the browser to return_url " +
			"or to the dashboard, with connection_id and status in the query. Available statuses: \"connected\", " +
			"\"denied\", \"failed\", \"account_mismatch\". The router replaces a connection_id or status that the query " +
			"of return_url has. It also encodes the query again with sorted keys: ?a=1&a=2&b becomes " +
			"?a=1&a=2&b=&connection_id=...&status=.... For a return_url with the scheme of a native app, the app opens " +
			"launch_url#handoff_token=<handoff_token> in its web authentication sheet. For an http return_url on a loopback " +
			"host, such as the local page of a CLI, you can also open launch_url#handoff_token=<handoff_token> in the browser. " +
			"That URL holds a one-time secret. Do not print or log it. Open it from your local page. " +
			"The return_url must have 2048 bytes or fewer. An http return_url is allowed only for localhost, 127.0.0.0/8 or " +
			"[::1]. Its host must be ASCII, with punycode (xn--) for other characters. The host must not be an IPv4-mapped " +
			"IPv6 address. The return_url must not have a user name, a password or a fragment. Its query must be " +
			"key=value pairs. If return_url breaks one of these rules, the response is a 400. " +
			"If a reconnect returns a different provider account, the old grant does not change. " +
			"Some connectors check the email of the owner. For them, the first consent of a user-owned " +
			"connection ends with account_mismatch. It ends with connected only if the email of the provider account " +
			"is the email of the request and the provider did not mark that email as unverified. If the request has no email, the router uses the " +
			"last email that the backend set for the user. " +
			"The consent uses the latest revision of the connector. After the consent connects the connection, the " +
			"connection uses that revision. If the caller cannot read the connection, the response is a 404. " +
			ownerNoLongerTakenDoc +
			"If the latest revision no longer takes the auth_scheme of the connection, the response is a 409. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"201": {Description: "The started consent"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, s.createAuthorization))
}

// createAuthorization begins a consent for a connection the caller may have.
func (s *Server) createAuthorization(ctx context.Context, request *createAuthorizationRequest) (*authorizationResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	if s.connectorSecrets == nil || s.credentials == nil {
		return nil, notConfigured("connectors", "this deployment cannot start consents").
			Because("connectors are not enabled on this deployment")
	}
	var returnURL, ownerEmail string
	if request.Body != nil {
		returnURL = request.Body.ReturnURL
		ownerEmail = strings.TrimSpace(request.Body.Email)
	}
	if returnURL != "" {
		if err := checkReturnURL(returnURL); err != nil {
			return nil, invalidRequest("return_url " + err.Error()).Because("the return_url is not a URL that a consent can return to")
		}
	}
	if ownerEmail != "" && connection.OwnerType == store.OwnerUser && connection.OwnerID != "" && s.store != nil {
		if err := s.store.Users.Email(ctx, connection.CustomerID, connection.OwnerID, ownerEmail); err != nil {
			s.logger.Error("could not record an end user's email", "app_id", connection.CustomerID, "user", connection.OwnerID, "error", err)
		}
	}
	begun, err := s.consents().begin(ctx, connection, nil, returnURL, ownerEmail, confirmation{})
	if err != nil {
		return nil, err
	}
	return &authorizationResponse{Body: begun}, nil
}

// consents begins consents for the backend that asks for one (createAuthorization) and for a
// session whose end user's own connection a tool call needs (ConnectorConsents). One path, so
// a consent begun from the chat is the same single-use attempt, bound to the first browser
// that hands it off, as one the backend begins.
type consents struct {
	store    *store.Store
	registry core.Registry
	secrets  *auth.Sealer
	// dataKeys seals new attempts under the app's data key when its sealing is on. It is nil
	// when no KMS key wraps data keys.
	dataKeys  *appkeys.Keys
	publicURL string
	// providerApps is whether PUT provider-app can answer on this deployment, which a missing
	// client's answer names only then.
	providerApps bool
}

func (s *Server) consents() consents {
	return consents{store: s.store, registry: s.connectors, secrets: s.connectorSecrets, dataKeys: s.connectorDataKeys,
		publicURL: s.publicURL, providerApps: s.connectorSecrets != nil && s.slackApps != nil && providerAppsURL(s.publicURL)}
}

// ConnectorConsents lets a session begin a consent for its caller's own connection when a
// tool call needs one (session.Consents). It begins the same attempt createAuthorization
// does. It uses the connection chosen, else the caller's newest connection to the connector
// in any status, else a new one. It returns nil when connectors are off or ROUTER_PUBLIC_URL
// is unset or invalid, and the session then leaves out any binding with no usable connection.
// dataKeys is nil when no KMS key wraps data keys.
func ConnectorConsents(records *store.Store, registry core.Registry, secrets *auth.Sealer, dataKeys *appkeys.Keys,
	publicURL string) session.Consents {
	if records == nil || secrets == nil || len(registry.Schemes) == 0 || !egress.ValidBaseURL(strings.TrimRight(publicURL, "/")) {
		return nil
	}
	// cmd/router builds the Slack apps client wherever connector secrets exist (main.go), and
	// secrets are not nil here.
	c := consents{store: records, registry: registry, secrets: secrets, dataKeys: dataKeys, publicURL: publicURL,
		providerApps: providerAppsURL(publicURL)}
	return func(ctx context.Context, request session.ConsentRequest) (session.Consent, error) {
		connection, err := c.connectionFor(ctx, request)
		if err != nil {
			return session.Consent{}, err
		}
		definition, err := records.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
		if err != nil {
			return session.Consent{}, err
		}
		confirm, err := c.confirmer(ctx, request)
		if err != nil {
			return session.Consent{}, err
		}
		// The session's return_url, which refuseSessionRequest checked as createAuthorization
		// checks its own; a session created without one finishes its consents on the dashboard.
		// begin leaves the cause of a refusal it words itself to the request's access line
		// (recordFailure), and a consent from the chat has none: the session's line logs it.
		failure := &requestFailure{}
		begun, err := c.begin(context.WithValue(ctx, requestFailureContextKey{}, failure), connection, request.StepUp, request.ReturnURL, "",
			confirm)
		if refusal, refused := errors.AsType[APIError](err); refused {
			if failure.err != nil {
				return session.Consent{}, refusedBecause{APIError: refusal, cause: failure.err}
			}
			if refusal.Code == codeAuthSchemeRemoved {
				return session.Consent{}, authSchemeRemovedError{APIError: refusal}
			}
		}
		if err != nil {
			return session.Consent{}, err
		}
		return session.Consent{
			ConnectionID: connection.ID, AuthorizationID: begun.ID, LaunchURL: begun.LaunchURL,
			HandoffToken: begun.HandoffToken, ExpiresAt: begun.ExpiresAt, Name: definition.Manifest.Name,
			Held: confirm.user != "",
		}, nil
	}
}

// confirmer is who must confirm the consent that request begins, or nobody when the callback stores the grant at once.
// A native app or a CLI's local page has no origin to check, so the app policy can ask the session's client to confirm.
func (c consents) confirmer(ctx context.Context, request session.ConsentRequest) (confirmation, error) {
	if !returnsToNativeApp(request.ReturnURL) && !returnsOverHTTP(request.ReturnURL) {
		return confirmation{}, nil
	}
	policy, err := c.store.Policies.Get(ctx, store.ScopeApp, request.CustomerID)
	// No consent begins when the router cannot tell whether the app asked for a confirmation.
	if err != nil {
		return confirmation{}, refusedBecause{APIError: errConsentPolicyUnavailable.Because("the app policy could not be read"), cause: err}
	}
	if !value(policy.RequireConsentConfirmation) {
		return confirmation{}, nil
	}
	return confirmation{session: request.SessionID, kind: request.UserKind, user: request.UserID}, nil
}

// refusedBecause is a refusal of a consent from the chat with the cause begin recorded for the
// log. The session is given the refusal's message, and logs (core.LoggedError) its reason and
// the cause: the host that did not answer and what each of its URLs said.
type refusedBecause struct {
	APIError
	cause error
}

func (r refusedBecause) LoggedText() string {
	return string(r.Reason()) + ": " + core.LoggedError(r.cause)
}

// authSchemeRemovedError pairs the APIError with session.ErrAuthSchemeRemoved so the chat login
// can retry without its saved connection ID while callers checking APIError still see it.
type authSchemeRemovedError struct {
	APIError
}

func (authSchemeRemovedError) Is(target error) bool { return target == session.ErrAuthSchemeRemoved }
func (e authSchemeRemovedError) Unwrap() error      { return e.APIError }

// connectionFor is the caller's own connection a consent from the chat is for. One chosen
// must be theirs and to the binding's connector, as controller.ReachableConnection
// (internal/api/connections) and the session's owner rule (session.mayUse) require.
func (c consents) connectionFor(ctx context.Context, request session.ConsentRequest) (store.ConnectorConnection, error) {
	if request.CustomerID == "" || request.ConnectorID == "" || request.UserID == "" {
		return store.ConnectorConnection{}, stack.Wrap(errors.New("a consent from the chat needs a customer, a connector and the caller"))
	}
	mine := func(connection store.ConnectorConnection) bool {
		return connection.OwnerType == store.OwnerUser && connection.OwnerID == request.UserID &&
			connection.ConnectorID == request.ConnectorID
	}
	if request.ConnectionID != "" {
		connection, err := c.store.ConnectorConnections.Get(ctx, request.CustomerID, request.ConnectionID)
		if err != nil {
			return store.ConnectorConnection{}, err
		}
		if !mine(connection) {
			return store.ConnectorConnection{}, stack.Wrap(errors.New("the connection chosen is not the caller's own to the binding's connector"))
		}
		return connection, nil
	}
	held, err := c.store.ConnectorConnections.Select(ctx, request.CustomerID, store.ConnectionFilter{
		OwnerType: store.OwnerUser, OwnerID: request.UserID, ConnectorID: request.ConnectorID,
	})

	if err != nil {
		return store.ConnectorConnection{}, err
	}
	definition, err := c.store.ConnectorDefinitions.Latest(ctx, request.CustomerID, request.ConnectorID)
	if err != nil {
		return store.ConnectorConnection{}, unseenConnector(err, request.ConnectorID)
	}
	// The caller's newest connection to the connector, in any status, so a new chat asking
	// again does not leave a row and a grant each time. The person still consents in this
	// chat: one connected before gets a reconnect (begin), which keeps the old grant when it
	// comes back with another account (completeConsent, account_mismatch), and the session
	// opens it only once that consent connected it anew (session.openOrAsk). A session uses a
	// connection nobody chose for it only when it is the caller's one connected connection to
	// the connector (session.impliedSelection, AI-994); here they have none or several, so it
	// uses this one by the person's own consent.
	//
	// A static token or key is replaced, never consented to (AI-990), so the chat passes over
	// a connection that holds one: a person's github token beside the consent the chat asks for.
	// It also skips a connection whose scheme the latest revision dropped, since a consent on
	// that connection fails with auth_scheme_removed.
	for _, connection := range held {
		if mine(connection) && !core.IsStatic(c.registry.Schemes, connection.AuthScheme) &&
			slices.Contains(definition.Manifest.Schemes, connection.AuthScheme) {
			return connection, nil
		}
	}
	if !definition.Manifest.AllowsOwner(store.OwnerUser) {
		return store.ConnectorConnection{}, ownerNotAllowed(definition, definition.Manifest.OwnerRule(definition.ID))
	}
	// The chat cannot ask for a scheme or an input, so only a connector that needs neither is
	// connected from it, as createConnection takes one with neither named.
	scheme, found := defaultScheme(definition.Manifest, c.registry.Schemes)
	if !found {
		return store.ConnectorConnection{}, stack.Wrap(fmt.Errorf("%s allows %d schemes, and the chat cannot choose one",
			definition.ID, len(definition.Manifest.Schemes)))
	}
	// Nor can it ask for a token or key, so it makes no connection that could only wait for one.
	if core.IsStatic(c.registry.Schemes, scheme) {
		return store.ConnectorConnection{}, stack.Wrap(fmt.Errorf("%s takes only a static token or key, which the chat cannot ask for",
			definition.ID))
	}
	profile, err := definition.Resolve(scheme, nil, nil)
	if err != nil {
		return store.ConnectorConnection{}, stack.Wrap(err)
	}
	connection := store.ConnectorConnection{
		CustomerID: request.CustomerID, ConnectorID: definition.ID, DefinitionRevision: definition.Revision,
		OwnerType: store.OwnerUser, OwnerID: request.UserID, AuthScheme: scheme, Inputs: profile.Inputs,
	}
	if err := c.store.ConnectorConnections.Insert(ctx, c.registry, &connection); err != nil {
		return store.ConnectorConnection{}, err
	}
	return connection, nil
}

// begin starts the provider's consent for connection and seals its attempt. A step-up (stepUp set) replaces
// the old grant only once the provider granted it, and one denied, failed or never finished leaves the old grant as it is.
func (c consents) begin(ctx context.Context, connection store.ConnectorConnection, stepUp *core.Outcome, returnURL, ownerEmail string,
	confirm confirmation) (Authorization, error) {
	// Checked here, not at the callback: a consent the provider cannot send back would
	// otherwise be found out only after the user approved it.
	public := strings.TrimRight(c.publicURL, "/")
	if !egress.ValidBaseURL(public) {
		return Authorization{}, notConfigured("consents", "this deployment cannot start consents").Because("the deployment has no public URL for consents")
	}
	scheme, found := c.registry.Schemes[connection.AuthScheme]
	if !found {
		return Authorization{}, invalidRequest(fmt.Sprintf("this deployment does not have the auth_scheme %q of the connection", connection.AuthScheme)).
			Because("this deployment does not have the auth_scheme")
	}
	// Every consent runs on the connector's latest revision, whatever the connection reads
	// now: a pending one made before a fix, or one connected on a revision marked broken
	// since, gets the fixed manifest. The connection moves to it only once the consent
	// connects it (completeConsent), so a consent denied, failed or for another account
	// leaves it reading what its grant was made with.
	latest, err := c.store.ConnectorDefinitions.Latest(ctx, connection.CustomerID, connection.ConnectorID)
	if err != nil {
		return Authorization{}, unseenConnector(err, connection.ConnectorID)
	}
	// We refuse a consent here, since it would connect a connection whose owner type the connector
	// no longer takes.
	if err := ownerTakenBy(latest, connection); err != nil {
		return Authorization{}, err
	}
	if !slices.Contains(latest.Manifest.Schemes, connection.AuthScheme) {
		return Authorization{}, authSchemeRemoved(latest, connection)
	}
	manifest, err := connectionManifest(ctx, c.store, connection, latest.Revision)
	if err != nil {
		return Authorization{}, err
	}
	subset, err := c.store.ConnectorScopeSubsets.Asked(ctx, connection.CustomerID, connection.ConnectorID, manifest.Scopes)
	if err != nil {
		return Authorization{}, err
	}
	if manifest.Scopes, err = askedScopes(connection.ConnectorID, manifest.Scopes, subset); err != nil {
		return Authorization{}, err
	}
	kind := store.AttemptReconnect
	if connection.Status == store.ConnectionPending {
		kind = store.AttemptConsent
	}
	if stepUp != nil {
		kind = store.AttemptStepUp
		if manifest, err = steppedUp(manifest, connection, *stepUp, subset); err != nil {
			return Authorization{}, err
		}
	}
	ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
	begun, err := scheme.Begin(ctx, core.BeginInput{Ref: ref, Manifest: manifest, RedirectURI: connectorCallbackURL(c.publicURL)})
	// The client comes from the app's own record or the operator's environment
	// (ConnectorClients), so a connector that takes a client the app can give and finds none,
	// or whose provider refused to register one (WWSD feedback #31, Gong), says how to give it
	// one. A registration that never reached the provider is a network failure, whose text
	// names hosts and addresses, so it is answered as one.
	_, unreached := errors.AsType[net.Error](err)
	if (errors.Is(err, oauth2code.ErrNoClient) || errors.Is(err, oauth2code.ErrRegistration)) && !unreached {
		cause := fmt.Sprintf("the connector with ID %q has no OAuth client", connection.ConnectorID)
		// The text of ErrRegistration tells the backend what to fix and quotes the provider's refusal.
		if errors.Is(err, oauth2code.ErrRegistration) {
			cause = err.Error()
		}
		if failure, ok := missingOAuthClient(cause, manifest, connection.ConnectorID, connectorCallbackURL(c.publicURL),
			c.providerApps && whyNotManaged(latest.Manifest) == nil); ok {
			return Authorization{}, failure.Because(loggedClientRefusal(err))
		}
		return Authorization{}, invalidRequest(cause).Because(loggedClientRefusal(err))
	}
	if refused, ok := errors.AsType[*oauth2code.ManifestError](err); ok {
		return Authorization{}, invalidRequest("the router cannot start the consent: " + refused.Reason).
			Because("the connector's endpoints or its authorization server cannot start a consent")
	}
	// A server the app named, by a custom connector or by an input such as Metabase's host, is
	// the app's to fix: a wrong host, or an MCP server that is off. A built-in's fixed server
	// that does not answer is no such mistake, so it stays a 500, and so does an issuer the
	// app's host names that does not answer, which the app never typed. A named server that is
	// down or out of reach is refused the same way: a host that does not resolve or answers 5xx
	// is most often a wrong one, and the answer names it. The cause names hosts and addresses,
	// and goes only to the log.
	if discovery, ok := errors.AsType[*oauth2code.DiscoveryError](err); ok && (latest.CustomerID != store.BuiltinCustomer ||
		typedEndpoint(latest.Manifest, manifest, "mcp", discovery.URL) || typedEndpoint(latest.Manifest, manifest, "issuer", discovery.URL)) {
		recordFailure(ctx, err, "")
		what, check := "an OAuth authorization server", "check the host"
		if discovery.URL == manifest.Endpoints["mcp"] {
			what, check = "an MCP server", "check the host and make sure that its MCP server runs"
		}
		return Authorization{}, invalidRequest(fmt.Sprintf("the host %q did not send the OAuth metadata of %s: %s",
			quote.Value(hostOf(discovery.URL)), what, check)).
			Because("the server the app named answered with no usable OAuth metadata")
	}
	if err != nil {
		return Authorization{}, err
	}
	if begun.Done {
		return Authorization{}, invalidRequest(fmt.Sprintf("the auth_scheme %q of the connection does not use a consent", connection.AuthScheme)).
			Because("the auth_scheme needs no consent")
	}
	state, err := authorizeState(begun.AuthorizeURL)
	if err != nil {
		return Authorization{}, err
	}
	handoff, err := randomToken(handoffBytes)
	if err != nil {
		return Authorization{}, err
	}
	var confirmationCode string
	if confirm.user != "" {
		if confirmationCode, err = randomToken(handoffBytes); err != nil {
			return Authorization{}, err
		}
	}

	id := store.NewID()
	raw, err := json.Marshal(attempt{
		ConnectorID:        connection.ConnectorID,
		DefinitionRevision: latest.Revision,
		Scheme:             connection.AuthScheme,
		Handoff:            handoff,
		AuthorizeURL:       begun.AuthorizeURL,
		State:              begun.State,
		ReturnURL:          returnURL,
		OwnerEmail:         ownerEmail,
		ConfirmUser:        confirm.user,
		ConfirmSession:     confirm.session,
		ConfirmKind:        confirm.kind,
		ConfirmationCode:   confirmationCode,
	})
	if err != nil {
		return Authorization{}, err
	}
	sealed, kekVersion, dataKeyVersion, err := sealOAuthSecret(ctx, c.secrets, c.dataKeys,
		newAuthAttemptRecord(connection.CustomerID, connection.ID, id), string(raw), attemptAAD(connection.CustomerID, connection.ID, id))
	if err != nil {
		return Authorization{}, err
	}
	expires := time.Now().UTC().Add(attemptLifetime).Truncate(time.Microsecond)
	err = c.store.ConnectorAuthorizationAttempts.Insert(ctx, &store.ConnectorAuthorizationAttempt{
		ID:                    id,
		CustomerID:            connection.CustomerID,
		ConnectionID:          connection.ID,
		Kind:                  kind,
		StateHash:             store.AuthorizationStateHash(state),
		AttemptSealed:         sealed,
		KEKVersion:            kekVersion,
		AttemptDataKeyVersion: dataKeyVersion,
		ExpiresAt:             expires,
	})

	// Deleted between the read above and the insert.
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return Authorization{}, connectionNotFound(connection.ID)
	}
	if err != nil {
		return Authorization{}, err
	}
	return Authorization{
		ID:           id,
		Kind:         AuthorizationKind(kind),
		LaunchURL:    public + connectorLaunchPath + id,
		HandoffToken: handoff,
		ExpiresAt:    expires,
	}, nil
}

// typedEndpoint says whether url is the endpoint of role, built from an input of the connection.
func typedEndpoint(m core.Manifest, resolved core.ResolvedManifest, role, url string) bool {
	return m.EndpointTakesInput(role) && resolved.Endpoints[role] == url
}

// hostOf is the host of a URL the router built from a manifest, or the URL itself when it does
// not parse.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

// askedScopes returns the scopes a consent at the connector asks for: the app's subset if the
// connector takes one (PUT /v1/agents/connectors/{id}/scopes), otherwise the full list.
func askedScopes(connectorID string, scopes core.ScopePolicy, subset []string) (core.ScopePolicy, error) {
	asked := scopes.Asked(subset)
	// A later revision of the connector can drop every scope the app chose, and a consent that
	// asks for nothing gets a token for nothing. A connector that lists no scope asks for none.
	if subset != nil && len(asked.List) == 0 {
		return core.ScopePolicy{}, scopeSubsetOutdated(fmt.Sprintf(
			"the connector with ID %q lists none of the scopes that the app asks for: set them again with %s",
			quote.Value(connectorID), scopesOperation(connectorID)))
	}
	return asked, nil
}

// scopeSubsetOutdated refuses a request that the app's scopes for a connector do not cover.
func scopeSubsetOutdated(message string) APIError {
	return APIError{Type: ErrorTypeConflict, Code: codeScopeSubsetOutdated, Message: message}
}

// scopesOperation is the operation that sets the app's scopes for the connector.
func scopesOperation(connectorID string) string {
	return "PUT /v1/agents/connectors/" + quote.Value(connectorID) + "/scopes"
}

// steppedUp is manifest asking for what a step-up needs (AI-854):
//
//   - the scopes the provider asked for (RFC 6750 section 3.1, insufficient_scope's scope),
//     with, when the manifest's scopes.step_up_union is set, the ones it lists and the ones
//     the grant has, for a provider whose new grant replaces the old one rather than adds to
//     it. MCP's «Scope Challenge Handling» (2025-11-25, Authorization) has a client ask for
//     the union too. Asked for none, the manifest's own list stays;
//   - a claims challenge as the authorize request's claims parameter: OpenID Connect Core 1.0
//     section 5.5, which Microsoft's «Claims challenges, claims requests and client
//     capabilities» has a client send back as it was decoded
//     (learn.microsoft.com/en-us/entra/identity-platform/claims-challenge).
//
// When the app asks for a subset, a step-up asks for no scope outside it. A provider that asked
// for scopes outside it gets a consent only for the scopes inside it that the connection does
// not hold yet. With none left there is nothing a consent could add, so it gets no consent.
func steppedUp(manifest core.ResolvedManifest, connection store.ConnectorConnection, asked core.Outcome, subset []string) (core.ResolvedManifest, error) {
	scopes := asked.Scopes
	if manifest.Scopes.StepUpUnion {
		scopes = slices.Concat(manifest.Scopes.List, connection.GrantedScopes, asked.Scopes)
	}
	if subset != nil {
		outside := slices.DeleteFunc(slices.Clone(asked.Scopes), func(scope string) bool { return slices.Contains(subset, scope) })
		if len(outside) > 0 {
			ungranted := slices.DeleteFunc(slices.Clone(asked.Scopes), func(scope string) bool {
				return !slices.Contains(subset, scope) || manifest.Scopes.Meets(connection.GrantedScopes, scope)
			})
			if len(ungranted) == 0 {
				return core.ResolvedManifest{}, scopeSubsetOutdated(fmt.Sprintf(
					"the connection with ID %q needs scopes that the app does not ask for (%s): add them with %s",
					quote.Value(connection.ID), quotedList(outside), scopesOperation(connection.ConnectorID)))
			}
			if !manifest.Scopes.StepUpUnion {
				scopes = ungranted
			}
		}
		scopes = slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return !slices.Contains(subset, scope) })
	}
	var unique []string
	for _, scope := range scopes {
		if !slices.Contains(unique, scope) {
			unique = append(unique, scope)
		}
	}
	if len(unique) > 0 {
		manifest.Scopes.List = unique
	}
	if asked.Claims != "" {
		params := maps.Clone(manifest.AuthorizeParams)
		if params == nil {
			params = map[string]string{}
		}
		params["claims"] = asked.Claims
		manifest.AuthorizeParams = params
	}
	return manifest, nil
}

// launchPage is the router-hosted page a consent starts on. It waits for the page that opened
// it, of the origin serveConnectorLaunch names, to post the handoff token, trades the token
// for the authorize URL (which sets the browser cookie on the way), and goes to the provider.
// The prototype's page (connectorOAuthLaunchPage at cf62af0d), unchanged but for the wording.
// The script's constant keeps its name dashboardOrigin whichever origin it holds, so a consent
// started without a return_url gets the page byte for byte as before.
//
// A consent that returns to a native app's own scheme has no opener and no origin to post
// from: the app opens the page in its web authentication sheet with the token in the fragment,
// which the page reads, drops from its history and hands off as the opener's would have been.
//
// For a loopback http return_url, a CLI's local page, the launch page reads the token from the
// fragment. With no token there, it waits for the opener, since older CLIs post the token from there.
var launchPage = template.Must(template.New("connector-launch").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Connecting your account</title></head>
<body><p id="status">Connecting securely to the provider…</p><script nonce="{{.Nonce}}">{{if .FromFragment}}
const status = document.getElementById('status');
const handoffToken = new URLSearchParams(window.location.hash.slice(1)).get('handoff_token');
history.replaceState(null, '', window.location.pathname);
(async () => {
  try {
    if (!handoffToken) throw new Error('Start from the app, so this browser can be checked.');
    const response = await fetch(window.location.pathname, { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ handoff_token: handoffToken }) });
    if (!response.ok) throw new Error('This consent has expired. Start again from the app.');
    const authorization = await response.json();
    window.location.replace(authorization.authorization_url);
  } catch (error) {
    status.textContent = error instanceof Error ? error.message : 'Could not reach the provider.';
  }
})();
{{else if .FragmentOrOpener}}
const dashboardOrigin = {{.OpenerOrigin}};
const status = document.getElementById('status');
const fragmentToken = new URLSearchParams(window.location.hash.slice(1)).get('handoff_token');
history.replaceState(null, '', window.location.pathname);
let handoffStarted = false;
const handOff = async (handoffToken) => {
  handoffStarted = true;
  try {
    const response = await fetch(window.location.pathname, { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ handoff_token: handoffToken }) });
    if (!response.ok) throw new Error('This consent has expired. Start again from the page or command that opened this.');
    const authorization = await response.json();
    window.opener = null;
    window.location.replace(authorization.authorization_url);
  } catch (error) {
    status.textContent = error instanceof Error ? error.message : 'Could not reach the provider.';
  }
};
window.addEventListener('message', (event) => {
  if (handoffStarted || event.source !== window.opener || event.origin !== dashboardOrigin || !event.data || event.data.type !== 'va.connector.oauth.handoff' || typeof event.data.handoff_token !== 'string') return;
  handOff(event.data.handoff_token);
});
if (fragmentToken) handOff(fragmentToken);
else if (window.opener) window.opener.postMessage({ type: 'va.connector.oauth.ready' }, dashboardOrigin);
else status.textContent = 'Start again from the page or command that opened this.';
{{else}}
const dashboardOrigin = {{.OpenerOrigin}};
const status = document.getElementById('status');
let handoffStarted = false;
window.addEventListener('message', async (event) => {
  if (handoffStarted || event.source !== window.opener || event.origin !== dashboardOrigin || !event.data || event.data.type !== 'va.connector.oauth.handoff' || typeof event.data.handoff_token !== 'string') return;
  handoffStarted = true;
  try {
    const response = await fetch(window.location.pathname, { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ handoff_token: event.data.handoff_token }) });
    if (!response.ok) throw new Error('{{if .ReturnsToApp}}This consent has expired. Start again from the page that opened this.{{else}}This consent has expired. Start again from the dashboard.{{end}}');
    const authorization = await response.json();
    window.opener = null;
    window.location.replace(authorization.authorization_url);
  } catch (error) {
    status.textContent = error instanceof Error ? error.message : 'Could not reach the provider.';
  }
});
if (window.opener) window.opener.postMessage({ type: 'va.connector.oauth.ready' }, dashboardOrigin);
else status.textContent = '{{if .ReturnsToApp}}Start from the page that opened this, so this browser can be checked.{{else}}Start from the dashboard, so this browser can be checked.{{end}}';
{{end}}</script></body></html>`))

// launchPolicy is the launch page's Content-Security-Policy (CSP Level 3): nothing loads but
// the one script carrying the nonce, it may fetch only its own origin (the handoff), no page
// may frame it (frame-ancestors, section 6.4.2), and it has no base URL or form to redirect.
// The prototype's policy (connectorOAuthLaunchPageHandler at cf62af0d).
const launchPolicy = "default-src 'none'; script-src 'nonce-%s'; connect-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// serveConnectorLaunch renders the launch page for the attempt's opener: the origin of the
// return_url it sealed, or else the dashboard's. It checks nothing else: the handoff that
// follows is what is checked. An attempt that is unknown, expired or used gets the
// dashboard's page, the one every attempt got before return_url, so the page says nothing
// about an id but the origin a live one returns to, which only the backend and the browser
// that holds the 128-bit id (store.NewID) know. One exception: when the app's data key cannot
// be used, a live id gets a 503 and an unknown one still gets the dashboard's page. We accept
// that, since the page of a live id cannot be served without the key, and only the holder of
// the id can see the difference.
func (s *Server) serveConnectorLaunch(w http.ResponseWriter, r *http.Request) {
	launch, err := s.launchOpener(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAttemptFailure(w, r, err)
		return
	}
	nonce, err := randomToken(nonceBytes)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", fmt.Sprintf(launchPolicy, nonce))
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// For a browser without frame-ancestors (CSP Level 3 section 6.4.2.2).
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := launchPage.Execute(w, struct {
		Nonce, OpenerOrigin                          string
		ReturnsToApp, FromFragment, FragmentOrOpener bool
	}{nonce, launch.origin, launch.returnsToApp, launch.fromFragment, launch.fragmentOrOpener}); err != nil {
		s.logger.Error("could not render the connector launch page", "error", err)
	}
}

// launchOpening is how the launch page of one attempt is handed its token.
type launchOpening struct {
	// origin is the opener the page takes the handoff from. Only a native app's attempt leaves it
	// empty, since that page reads only its fragment.
	origin string
	// returnsToApp is whether the attempt sealed a return_url, which the page's wording follows:
	// it does not send the person to a dashboard they never used.
	returnsToApp bool
	// fromFragment is a return_url of a native app's own scheme: no opener and no origin, so
	// the page reads the token from its fragment.
	fromFragment bool
	// fragmentOrOpener is true for a plain http return_url, a CLI's local page: the page reads the
	// token from the fragment and, with none there, waits for the opener at origin.
	fragmentOrOpener bool
}

// launchOpener says where the launch page of attempt id gets its token: from the opener at the
// origin of the sealed return_url, from the fragment, or from the dashboard's origin when there
// is no return_url. The fields of launchOpening tell which.
func (s *Server) launchOpener(ctx context.Context, id string) (launchOpening, error) {
	if s.store != nil && s.connectorSecrets != nil {
		_, sealed, err := s.openAttemptByID(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNoAuthorizationAttempt) {
			return launchOpening{}, err
		}
		if sealed.ReturnURL != "" {
			if returnsToNativeApp(sealed.ReturnURL) {
				return launchOpening{returnsToApp: true, fromFragment: true}, nil
			}
			// checkReturnURL took it, so a scheme that is not an app's has an http(s) origin.
			origin, err := parseOrigin(sealed.ReturnURL)
			return launchOpening{origin: origin, returnsToApp: true, fragmentOrOpener: returnsOverHTTP(sealed.ReturnURL)}, err
		}
	}
	dashboard, err := parseOrigin(s.dashboardURL)
	if err != nil {
		return launchOpening{}, fmt.Errorf("consents cannot be launched: DASHBOARD_BASE_URL is not an http(s) URL: %w", err)
	}
	return launchOpening{origin: dashboard}, nil
}

// handOffConnectorLaunch trades the handoff token for the authorize URL and binds the
// attempt to this browser with a cookie of a fresh value, which the callback then requires.
// A token is traded once: the first handoff wins, so a token that leaked is useless after
// the launch page used it, and if it was used first elsewhere the launch page fails where
// the person can see it. RFC 9700 section 2.1 asks for «one-time use CSRF tokens carried in
// the state parameter that are securely bound to the user agent»; this cookie is that
// binding, so only one user agent may ever hold it.
//
// Origin must be the router's own: the launch page's fetch sends it on a POST (Fetch
// Standard, «append a request Origin header»), so a form or a script on another site that
// learned a handoff token cannot make the router set the cookie in its own browser. That
// holds for browsers only: any other client sends whatever Origin it likes, which is why
// the token is single-use.
func (s *Server) handOffConnectorLaunch(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.connectorSecrets == nil {
		writeError(w, errNoAttempt)
		return
	}
	var public string
	var err error
	valid := egress.ValidBaseURL(s.publicURL)
	if valid {
		public, err = parseOrigin(s.publicURL)
	}
	if !valid || err != nil || r.Header.Get("Origin") != public {
		writeError(w, forbidden("the handoff must come from the launch page"))
		return
	}
	var body struct {
		HandoffToken string `json:"handoff_token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxHandoffBody)).Decode(&body); err != nil || body.HandoffToken == "" {
		writeError(w, invalidRequest("the body must have a handoff_token"))
		return
	}
	row, sealed, err := s.openAttemptByID(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNoAuthorizationAttempt) {
		writeError(w, errNoAttempt)
		return
	}
	if err != nil {
		writeAttemptFailure(w, r, err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.HandoffToken), []byte(sealed.Handoff)) != 1 {
		writeError(w, forbidden("the handoff_token is not the token of this consent"))
		return
	}
	if sealed.Cookie != "" {
		writeError(w, errNoAttempt)
		return
	}
	sealed.Cookie, err = randomToken(handoffBytes)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	raw, err := json.Marshal(sealed)
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	// The handoff writes a new blob, so it seals under the data key as a new attempt does, and
	// falls back to the router's key when KMS is down.
	resealed, kekVersion, dataKeyVersion, err := sealOAuthSecret(r.Context(), s.connectorSecrets, s.connectorDataKeys,
		newAuthAttemptRecord(row.CustomerID, row.ConnectionID, row.ID), string(raw), attemptAAD(row.CustomerID, row.ConnectionID, row.ID))
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	err = s.store.ConnectorAuthorizationAttempts.HandOff(r.Context(), row.ID, row.AttemptSealed, resealed, kekVersion, dataKeyVersion)
	if errors.Is(err, store.ErrNoAuthorizationAttempt) {
		writeError(w, errNoAttempt)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	http.SetCookie(w, s.attemptCookie(row.ID, sealed.Cookie, row.ExpiresAt))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		AuthorizationURL string `json:"authorization_url"`
	}{sealed.AuthorizeURL})
}

// finishConnectorConsent is the redirect URI. Its order is what makes it safe:
//
//  1. the state names an open attempt, read but not used up;
//  2. the browser holds that attempt's cookie (RFC 6749 section 10.12, RFC 9700 section
//     2.1: the state is bound to the user agent), so a callback in another browser is
//     refused and the right browser can still finish;
//  3. the attempt is used up, once (store.ConnectorAuthorizationAttempts.Consume), so a
//     replayed callback never reaches the provider again;
//  4. the manifest's before_complete hook sees the whole callback;
//  5. Scheme.Complete checks state, iss (RFC 9207 section 2.4) and the provider's error
//     before it exchanges the code;
//  6. under the connection's lock, a consent for another account than the connection has
//     keeps the old grant and says so (architecture doc, one-way door 1).
func (s *Server) finishConnectorConsent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	states := query["state"]
	if len(states) != 1 || states[0] == "" {
		writeError(w, invalidRequest("the callback must have exactly one state parameter"))
		return
	}
	if s.store == nil || s.connectorSecrets == nil || s.credentials == nil {
		writeError(w, errNoAttempt)
		return
	}
	row, sealed, err := s.openAttemptByState(ctx, states[0])
	if errors.Is(err, store.ErrNoAuthorizationAttempt) {
		writeError(w, errNoAttempt)
		return
	}
	// A key that cannot be used says nothing about the attempt, so the browser gets the failed
	// redirect and the person can start again. Without the opened attempt the router knows neither
	// the browser that started it nor its return_url, so it consumes nothing and sends the browser
	// to the dashboard. The redirect leaves out the connection, because the browser's cookie is
	// not checked yet.
	if errors.Is(err, core.ErrKeyUnavailable) {
		recordFailure(ctx, err, stack.Trace(err))
		s.endConsent(w, r, s.dashboardURL, "", consentFailed, nil)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	// An attempt not handed off yet has no cookie value, and an empty cookie must not match it.
	cookie, err := r.Cookie(attemptCookiePrefix + row.ID)
	if err != nil || sealed.Cookie == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(sealed.Cookie)) != 1 {
		writeError(w, forbidden("this browser did not start the consent: finish it in the browser that started it"))
		return
	}
	consumed, err := s.store.ConnectorAuthorizationAttempts.Consume(ctx, states[0])
	if errors.Is(err, store.ErrNoAuthorizationAttempt) || err == nil && consumed.ID != row.ID {
		writeError(w, errNoAttempt)
		return
	}
	if err != nil {
		writeFailure(w, r, err)
		return
	}
	http.SetCookie(w, s.attemptCookie(row.ID, "", time.Time{}))

	outcome := s.completeConsent(ctx, row, sealed, query)
	// The session goes on waiting while the grant waits for its user, so it is told nothing yet.
	if outcome == consentAwaitingConfirmation {
		s.endConsent(w, r, sealed.ReturnURL, row.ConnectionID, outcome,
			url.Values{"authorization_id": {row.ID}, "confirmation_code": {sealed.ConfirmationCode}})
		return
	}
	// A consent that was to wait for its user and holds no grant is removed, so a session that reads its consumed
	// attempt as a held grant (session.Consent.Held) sees it ended, as for a callback on another router.
	if sealed.ConfirmUser != "" {
		if err := s.store.ConnectorAuthorizationAttempts.Take(ctx, row.ID, row.AttemptSealed); err != nil &&
			!errors.Is(err, store.ErrNoAuthorizationAttempt) {
			s.logger.WarnContext(ctx, "could not remove a consent that holds no grant", "app_id", row.CustomerID,
				"attempt", row.ID, "error", err)
		}
	}
	s.consentEnded(ctx, row, outcome)
	// Every outcome goes back to the same page: the backend's return_url, or else the dashboard.
	returnTo := s.dashboardURL
	if sealed.ReturnURL != "" {
		returnTo = sealed.ReturnURL
	}
	s.endConsent(w, r, returnTo, row.ConnectionID, outcome, nil)
}

// consentEnded hands how a consent ended to a session that asked for it in its conversation, which carries on
// there or ends the calls waiting for it. The attempt names the session's own login, so no other session is
// handed it.
func (s *Server) consentEnded(ctx context.Context, row store.ConnectorAuthorizationAttempt, outcome string) {
	if s.sessions == nil {
		return
	}
	switch outcome {
	case consentConnected:
		s.sessions.ConnectorConsentFinished(ctx, row.CustomerID, row.ConnectionID, row.ID)
	case consentDenied:
		s.sessions.ConnectorConsentEnded(row.CustomerID, row.ConnectionID, row.ID, conversation.AuthorizationDeclined)
	default:
		s.sessions.ConnectorConsentEnded(row.CustomerID, row.ConnectionID, row.ID, conversation.AuthorizationFailed)
	}
}

// confirmConsent stores the grant that a consent holds when by watches sessionID, the session that began the consent,
// as that session's user, and code is right. It returns the connection and how the consent ended, and the session
// that asked for the consent carries on as after a callback.
func (s *Server) confirmConsent(ctx context.Context, sessionID string, by session.Owner, authorizationID, code string) (string, string, error) {
	if s.store == nil || s.connectorSecrets == nil || s.credentials == nil {
		return "", "", errNoConsentToConfirm
	}
	attempts := s.store.ConnectorAuthorizationAttempts
	row, err := attempts.GetConsumed(ctx, authorizationID)
	// The attempt of another app is not opened.
	if err == nil && row.CustomerID != by.CustomerID {
		return "", "", errNoConsentToConfirm
	}
	row, sealed, err := s.openedAttempt(ctx, row, err)
	if errors.Is(err, store.ErrNoAuthorizationAttempt) {
		return "", "", errNoConsentToConfirm
	}
	// The attempt stays as it is, so the same confirmation can succeed once the key is back.
	if errors.Is(err, core.ErrKeyUnavailable) {
		s.logger.WarnContext(ctx, "could not open a consent to confirm", "app_id", row.CustomerID, "attempt", row.ID, "error", err)
		return "", "", errAttemptKeyUnavailable
	}
	if err != nil {
		return "", "", err
	}
	if sealed.Held == nil || !by.Kind.Verified() || sessionID != sealed.ConfirmSession || by.UserID != sealed.ConfirmUser ||
		!by.Kind.Reaches(sealed.ConfirmKind, by.UserID) ||
		subtle.ConstantTimeCompare([]byte(code), []byte(sealed.ConfirmationCode)) != 1 {
		return "", "", errNoConsentToConfirm
	}
	if err := attempts.Take(ctx, row.ID, row.AttemptSealed); err != nil {
		if errors.Is(err, store.ErrNoAuthorizationAttempt) {
			return "", "", errNoConsentToConfirm
		}
		return "", "", err
	}
	outcome := s.completeConsent(ctx, row, sealed, nil)
	s.consentEnded(ctx, row, outcome)
	return row.ConnectionID, outcome, nil
}

// endConsent sends the browser back to returnTo with the connection, how its consent ended and
// the values of extra. An empty connectionID leaves the connection out.
func (s *Server) endConsent(w http.ResponseWriter, r *http.Request, returnTo, connectionID, outcome string, extra url.Values) {
	destination, err := url.Parse(returnTo)
	if err != nil || returnTo == "" {
		writeFailure(w, r, errors.Join(fmt.Errorf("the consent ended as %s, and DASHBOARD_BASE_URL is not set to go back to", outcome), err))
		return
	}
	back := destination.Query()
	if connectionID != "" {
		back.Set("connection_id", connectionID)
	}
	back.Set("status", outcome)
	maps.Copy(back, extra)
	destination.RawQuery = back.Encode()
	http.Redirect(w, r, destination.String(), http.StatusFound)
}

// failedConfirmation is how a revoke log names the grant of a confirmation that failed before it was stored.
const failedConfirmation = "failed_confirmation"

const (
	consentClientLockLog         = "could not lock the connector's OAuth client for a consent"
	consentConnectionReadLog     = "could not read the connection a consent finished for"
	consentPrevDefinitionReadLog = "could not read the previous connector definition for a consent"
	consentDeletedGrantLog       = "a connection was deleted while its consent finished, so its new grant was not stored"
)

// completeConsent exchanges the callback through the scheme and stores what it got, and
// says how the consent ended.
func (s *Server) completeConsent(ctx context.Context, row store.ConnectorAuthorizationAttempt, sealed attempt, query url.Values) (outcome string) {
	ran := false
	// A confirmation took the consent of a held grant, so a grant that it fails before it reaches completeConsentLocked
	// is never stored, and it is revoked as other new tokens nothing stores are.
	defer func() {
		if !ran {
			s.revokeConsentGrant(ctx, row, sealed.heldState(), failedConfirmation)
		}
	}()
	ref := core.ConnectionRef{CustomerID: row.CustomerID, ConnectionID: row.ConnectionID}
	scheme, found := s.connectors.Schemes[sealed.Scheme]
	if !found {
		s.logger.Error("a consent finished for a scheme this deployment no longer has", "scheme", sealed.Scheme)
		return consentFailed
	}
	connection, err := s.store.ConnectorConnections.Get(ctx, row.CustomerID, row.ConnectionID)
	if err != nil {
		s.logger.ErrorContext(ctx, consentConnectionReadLog, "app_id", row.CustomerID,
			"connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", err)
		return consentFailed
	}
	latest, err := s.store.ConnectorDefinitions.Latest(ctx, row.CustomerID, connection.ConnectorID)
	if err != nil {
		s.logger.Error("could not read the connector a consent finished for", "connection", row.ConnectionID,
			"connector", sealed.ConnectorID, "error", err)
		return consentFailed
	}
	// A consent begun before the connector stopped taking this owner type stores no grant, as begin
	// would refuse it now.
	if !latest.Manifest.AllowsOwner(connection.OwnerType) {
		s.logger.Info("a consent ended for a connection whose owner type the connector no longer takes",
			"connection", row.ConnectionID, "connector", sealed.ConnectorID)
		return consentFailed
	}
	var manifest core.ResolvedManifest
	definition, err := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, sealed.DefinitionRevision)
	if err == nil {
		manifest, err = definitionManifest(definition, connection)
	}
	if err != nil {
		s.logger.Error("could not resolve a connection's manifest for its consent", "connection", row.ConnectionID, "error", err)
		return consentFailed
	}
	// The before_complete hook already ran at the callback that held this grant, and the router keeps no query to run it again.
	if sealed.Held == nil {
		if err := s.beforeComplete(ctx, manifest, query); err != nil {
			s.logger.Info("a before_complete hook refused a consent", "connection", row.ConnectionID, "error", err)
			return consentFailed
		}
	}
	// We take the shared OAuth client lock so deletes wait for consents on customer clients, stored
	// customer-client grants, and revoke_on_delete custom connectors. Callbacks with an error or
	// without a single non-empty code skip the lock because they never exchange a code.
	isCustom := connection.IsCustom()
	needsClientLock := false
	exchanges := sealed.Held != nil || query.Get("error") == "" && len(query["code"]) == 1 && query["code"][0] != ""
	if sealed.Scheme == oauth2code.Name && exchanges {
		needsClientLock = oauth2code.UsesCustomerClient(sealed.State) || (isCustom && definition.Manifest.RevokeOnDelete) ||
			(len(connection.CredentialsSealed) > 0 && connection.Client.Registration == core.ClientCustomer)
		if !needsClientLock && isCustom && len(connection.CredentialsSealed) > 0 && connection.DefinitionRevision != sealed.DefinitionRevision {
			// We check the stored connection revision read before the lock here. We hold OAuth
			// client lock 846 when it differs because reconnecting off a revoke_on_delete revision
			// still revokes the old grant.
			previousDef, prevErr := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
			if prevErr != nil {
				switch {
				case errors.Is(prevErr, store.ErrNoConnectorDefinition):
					s.logger.InfoContext(ctx, consentPrevDefinitionReadLog,
						"app_id", row.CustomerID, "connection", row.ConnectionID, "connector", sealed.ConnectorID,
						"revision", connection.DefinitionRevision, "error", prevErr)
				case errors.Is(prevErr, context.Canceled):
					// We stop quietly without logging an error because the caller disconnected.
				default:
					s.logger.ErrorContext(ctx, consentPrevDefinitionReadLog,
						"app_id", row.CustomerID, "connection", row.ConnectionID, "connector", sealed.ConnectorID,
						"revision", connection.DefinitionRevision, "error", prevErr)
				}
				return consentFailed
			}
			needsClientLock = previousDef.Manifest.RevokeOnDelete
		}
	}
	var previous core.CredentialState
	var credentials core.StoredCredentials
	exchanged := &atomic.Pointer[store.ConnectorOAuthClient]{}
	finish := func() {
		ran = true
		outcome, previous, credentials = s.completeConsentLocked(ctx, exchanged, row, sealed, query, connection, manifest, scheme, ref)
		if outcome == consentConnected && previous.Credentials.Scheme != "" &&
			(previous.DefinitionRevision != latest.Revision || latest.Manifest.RevokeOnDelete) &&
			!core.CredentialsShareToken(s.connectors.Schemes, previous.Credentials, credentials) {
			// We revoke the replaced grant before releasing OAuth client lock 846 because a forced
			// connector delete can drop that grant's definition revision first.
			s.revokeAtProvider(withExchangedClient(ctx, exchanged), connection, previous, "reconnect")
		}
	}
	if needsClientLock {
		lockCtx, cancelLock := context.WithTimeout(ctx, s.oauthClientLockWait())
		defer cancelLock()
		err := s.store.ConnectorOAuthClients.WithOAuthClientSharedLock(lockCtx, row.CustomerID, connection.ConnectorID, func() error {
			// We re-read the connection inside the OAuth client lock because a forced delete can
			// remove the connection while a DCR or CIMD consent waits. For those clients,
			// oauth2code does not query Postgres before calling /token.
			if _, getErr := s.store.ConnectorConnections.Get(ctx, row.CustomerID, row.ConnectionID); getErr != nil {
				if errors.Is(getErr, store.ErrNoConnectorConnection) {
					s.logger.InfoContext(ctx, consentConnectionReadLog, "app_id", row.CustomerID,
						"connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", getErr)
				} else {
					s.logger.ErrorContext(ctx, consentConnectionReadLog, "app_id", row.CustomerID,
						"connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", getErr)
				}
				outcome = consentFailed
				return nil
			}
			finish()
			return nil
		})
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				s.logger.ErrorContext(ctx, consentClientLockLog,
					"app_id", row.CustomerID, "connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", err)
			}
			return consentFailed
		}
	} else {
		finish()
	}
	if outcome != consentConnected {
		return outcome
	}
	// We release OAuth client lock 846 before reconciling subscriptions because a connector delete
	// does not need to wait on them.
	s.reconcileMCPEvents(ctx, row.CustomerID, row.ConnectionID, sealed.ConnectorID)
	return consentConnected
}

func (s *Server) completeConsentLocked(ctx context.Context, exchanged *atomic.Pointer[store.ConnectorOAuthClient],
	row store.ConnectorAuthorizationAttempt, sealed attempt,
	query url.Values, connection store.ConnectorConnection,
	manifest core.ResolvedManifest, scheme core.Scheme, ref core.ConnectionRef) (string, core.CredentialState, core.StoredCredentials) {
	var credentials core.StoredCredentials
	var account core.AccountInfo
	var err error
	if sealed.Held != nil {
		credentials, account = sealed.Held.Credentials, sealed.Held.Account
	} else {
		credentials, account, err = scheme.Complete(withExchangeClient(ctx, exchanged),
			core.CompleteInput{Ref: ref, Manifest: manifest, State: sealed.State, Query: query})
		// A PUT holds no lock 846, so it can store another client after the exchange. The revokes below, of tokens
		// this exchange got, then open the client it used.
		ctx = withExchangedClient(ctx, exchanged)
	}
	var refused *oauth2code.AuthorizationError
	if errors.As(err, &refused) && refused.Code == "access_denied" {
		// RFC 6749 section 4.1.2.1: «The resource owner or authorization server denied the
		// request». Nothing is written: the connection stays as it was. The line keeps the
		// provider's description without the callback's state and code, which it may echo.
		s.logger.Info("a consent was denied at the provider", "connection", row.ConnectionID, "connector", sealed.ConnectorID,
			"provider_code", refused.Code, "error_description", core.LoggedDescription(refused.Description, query.Get("state"), query.Get("code")))
		return consentDenied, core.CredentialState{}, core.StoredCredentials{}
	}
	if refused != nil {
		// Any other error the provider sent back: its description is kept as the denied line
		// keeps it, not as AuthorizationError.Error carries it, raw and whole.
		description := core.LoggedDescription(refused.Description, query.Get("state"), query.Get("code"))
		code := core.LoggedDescription(refused.Code, query.Get("state"), query.Get("code"))
		s.logger.Info("a consent did not complete", "connection", row.ConnectionID, "provider_code", code,
			"error_description", description)
		s.recordRefusal(ctx, connection, code, description)
		return consentFailed, core.CredentialState{}, core.StoredCredentials{}
	}
	if err != nil {
		s.logger.Info("a consent did not complete", "connection", row.ConnectionID, "error", core.LoggedError(err))
		return consentFailed, core.CredentialState{}, core.StoredCredentials{}
	}
	if sealed.ConfirmUser != "" && sealed.Held == nil {
		return s.holdGrant(ctx, row, sealed, connection, credentials, account), core.CredentialState{}, core.StoredCredentials{}
	}

	// A user-owned connection's first account must be its owner's, where the manifest asks:
	// the consent link works in any browser, so another person could finish it (AI-1543).
	var refusal string
	if manifest.OwnerEmail && connection.OwnerType == store.OwnerUser {
		asserted := strings.TrimSpace(sealed.OwnerEmail)
		if asserted == "" {
			var err error
			asserted, err = s.store.Users.GetEmail(ctx, connection.CustomerID, connection.OwnerID)
			if err != nil {
				s.logger.Error("could not read the email a consent is checked against", "connection", row.ConnectionID, "error", err)
				s.revokeAtProvider(ctx, connection, sealed.heldState(), failedConfirmation)
				return consentFailed, core.CredentialState{}, core.StoredCredentials{}
			}
		}
		refusal = ownerEmailRefusal(asserted, account)
	}

	switched, notOwner := false, false
	var committed *core.CredentialState
	var previous core.CredentialState
	// The tokens a reconnect replaces, and those the consent got.
	change := core.CredentialChange{Current: core.FingerprintsOf(s.connectors.Schemes, credentials)}
	client, namesClient := core.ClientOf(s.connectors.Schemes, credentials)
	entered := false
	err = s.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		entered = true
		// We clear the previous grant and refusal flags on entry because a retry of this closure must start empty.
		previous = core.CredentialState{}
		notOwner, switched = false, false
		if state.AccountID == "" && refusal != "" {
			notOwner = true
			return false, nil
		}
		if state.AccountID != "" && state.AccountID != account.AccountID {
			switched = true
			state.LastError = accountSwitchError
			return true, nil
		}
		// The credential store leaves the revision it committed here (core.CredentialStore).
		committed = state
		previous = *state
		change.Previous = core.FingerprintsOf(s.connectors.Schemes, state.Credentials)
		state.Credentials = credentials
		if namesClient {
			state.Client = client
		}
		state.Status = store.ConnectionConnected
		state.LastError = ""
		state.AccountID = account.AccountID
		state.Metadata = account.Metadata
		state.Scopes = account.Scopes
		// The connection reads the revision its grant was made on from now on.
		state.DefinitionRevision = sealed.DefinitionRevision
		state.Inputs = declaredInputs(state.Inputs, manifest)
		// Unknown here: the expiry is inside the scheme's stored credentials, and the
		// resolver (T12) sets it the first time it retrieves an access credential.
		state.ExpiresAt = time.Time{}
		// The grant begins here; a provider's signal about an older one leaves it alone
		// (Resolver.Revoke).
		state.ConnectedAt = time.Now().UTC()
		return true, nil
	})
	if errors.Is(err, store.ErrNoConnectorConnection) || errors.Is(err, store.ErrConnectorConnectionChanged) {
		s.logger.InfoContext(ctx, consentDeletedGrantLog,
			"app_id", row.CustomerID, "connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", err)
		// We revoke the newly issued tokens here because a concurrent delete removed the connection before the grant could be saved.
		s.revokeAtProvider(ctx, connection, core.CredentialState{Credentials: credentials, Metadata: account.Metadata,
			DefinitionRevision: sealed.DefinitionRevision}, "deleted_connection")
		return consentFailed, core.CredentialState{}, core.StoredCredentials{}
	}
	if err != nil {
		s.logger.Error("could not store a consent's credentials", "connection", row.ConnectionID, "error", err)
		// A write that failed after the closure ran may have landed, so only a held grant the closure never saw is
		// known to be stored nowhere.
		if !entered {
			s.revokeAtProvider(ctx, connection, sealed.heldState(), failedConfirmation)
		}
		return consentFailed, core.CredentialState{}, core.StoredCredentials{}
	}
	if notOwner || switched {
		// Nothing stores the tokens the provider just issued, so nothing could revoke them later.
		s.revokeAtProvider(ctx, connection, core.CredentialState{Credentials: credentials, Metadata: account.Metadata,
			DefinitionRevision: sealed.DefinitionRevision}, "refused_consent")
	}
	if notOwner {
		s.logger.Info("a consent was refused for another account than its connection's owner", "connection", row.ConnectionID,
			"connector", sealed.ConnectorID, "reason", refusal)
		return consentAccountMismatch, core.CredentialState{}, core.StoredCredentials{}
	}
	if switched {
		return consentAccountMismatch, core.CredentialState{}, core.StoredCredentials{}
	}
	s.auditGrant(ctx, connection.CustomerID, connection.ID, connection.ConnectorID, connection.OwnerType,
		store.AuditGrantCreated, store.AuditReasonConsent, committed.Revision, row.ID, change)
	return consentConnected, previous, credentials
}

// holdGrant keeps the grant of a consent sealed in its attempt until the user of the session confirms it
// (confirmConsent). The attempt still expires at its time, and the grant goes with it.
func (s *Server) holdGrant(ctx context.Context, row store.ConnectorAuthorizationAttempt, sealed attempt,
	connection store.ConnectorConnection, credentials core.StoredCredentials, account core.AccountInfo) string {
	sealed.Held = &heldGrant{Credentials: credentials, Account: account}
	raw, err := json.Marshal(sealed)
	if err == nil {
		var resealed []byte
		var kekVersion int
		var dataKeyVersion *int
		resealed, kekVersion, dataKeyVersion, err = sealOAuthSecret(ctx, s.connectorSecrets, s.connectorDataKeys,
			newAuthAttemptRecord(row.CustomerID, row.ConnectionID, row.ID), string(raw), attemptAAD(row.CustomerID, row.ConnectionID, row.ID))
		if err == nil {
			err = s.store.ConnectorAuthorizationAttempts.Hold(ctx, row.ID, row.AttemptSealed, resealed, kekVersion, dataKeyVersion)
		}
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "could not hold a consent's grant for its user to confirm", "app_id", row.CustomerID,
			"connection", row.ConnectionID, "connector", sealed.ConnectorID, "error", err)
		// Nothing stores the tokens the provider just issued, so nothing could revoke them later.
		s.revokeAtProvider(ctx, connection, core.CredentialState{Credentials: credentials, Metadata: account.Metadata,
			DefinitionRevision: sealed.DefinitionRevision}, "unheld_consent")
		return consentFailed
	}
	return consentAwaitingConfirmation
}

// consentPruneBatch is how many expired consents the prune reads at once.
const consentPruneBatch = 100

// PruneExpiredConsents deletes the consents whose time is over, for the hourly prune, and returns how many. It revokes
// the grant a consent held for its user to confirm once the consent expires unconfirmed. The user delete, a forced or
// unforced connector delete and a failed confirmation revoke the grants of their own consents. A consent goes whether
// or not its revoke worked, as a delete goes after a failed revoke. The prune stops between consents when ctx is done,
// and the next prune takes the rest.
func (s *Server) PruneExpiredConsents(ctx context.Context) (int64, error) {
	attempts := s.store.ConnectorAuthorizationAttempts
	var removed int64
	for {
		used, err := attempts.ExpiredConsumed(ctx, consentPruneBatch)
		if err != nil {
			return removed, err
		}
		if len(used) == 0 {
			break
		}
		var failed error
		for _, row := range used {
			if err := ctx.Err(); err != nil {
				return removed, errors.Join(failed, err)
			}
			s.revokeConsentGrant(ctx, row, s.unconfirmedGrant(ctx, row), afterConsentExpiry)
			err := attempts.Delete(ctx, row.CustomerID, row.ID)
			// Another router's prune may have deleted it since the read.
			if errors.Is(err, store.ErrNoAuthorizationAttempt) {
				continue
			}
			if err != nil {
				failed = errors.Join(failed, err)
				continue
			}
			removed++
		}
		// A consent that could not be deleted is read again by the next pass, so the prune ends here.
		if failed != nil {
			return removed, failed
		}
	}
	unused, err := attempts.Prune(ctx)
	return removed + unused, err
}

// afterConsentExpiry is how a revoke log names a grant that a consent held until it expired.
const afterConsentExpiry = "expired_consent"

const consentGrantConnectionLog = "could not read the connection of a consent to revoke the grant it held"

// revokeConsentGrant revokes held, a grant that the consent row held for its user to confirm and nothing stores. It
// reads the consent's connection even after a delete, since the revoke needs the connection's scheme and inputs.
func (s *Server) revokeConsentGrant(ctx context.Context, row store.ConnectorAuthorizationAttempt, held core.CredentialState, after string) {
	if held.Credentials.Scheme == "" {
		return
	}
	connection, err := s.store.ConnectorConnections.GetAny(context.WithoutCancel(ctx), row.CustomerID, row.ConnectionID)
	if err != nil {
		s.logger.WarnContext(ctx, consentGrantConnectionLog, "app_id", row.CustomerID,
			"connection", row.ConnectionID, "after", after, "error", err)
		return
	}
	s.revokeAtProvider(ctx, connection, held, after)
}

// unconfirmedGrantsOf reads the grants that the used consents of the customer's connections to connectorID hold for
// their users to confirm, for the delete of the connector, and those consents. A read that fails is logged and
// the delete goes on, as a failed revoke does not stop it.
func (s *Server) unconfirmedGrantsOf(ctx context.Context, customerID, connectorID string) ([]unstoredGrant, []store.ConnectorAuthorizationAttempt) {
	used, err := s.store.ConnectorAuthorizationAttempts.ConsumedOfConnector(ctx, customerID, connectorID)
	if err != nil {
		s.logger.WarnContext(ctx, "could not read the consents that a connector delete ends", "connector", connectorID, "error", err)
		return nil, nil
	}
	var grants []unstoredGrant
	var consents []store.ConnectorAuthorizationAttempt
	for _, row := range used {
		held := s.unconfirmedGrant(ctx, row)
		if held.Credentials.Scheme == "" {
			continue
		}
		connection, err := s.store.ConnectorConnections.GetAny(ctx, customerID, row.ConnectionID)
		if err != nil {
			s.logger.WarnContext(ctx, consentGrantConnectionLog, "app_id", customerID,
				"connection", row.ConnectionID, "after", afterConnectorDelete, "error", err)
			continue
		}
		grants = append(grants, unstoredGrant{connection: connection, held: held})
		consents = append(consents, row)
	}
	return grants, consents
}

// unconfirmedGrant is the grant that a used consent still holds for its user to confirm, as revokeAtProvider takes
// it. It is zero when the consent holds none, and when it cannot be opened, which is logged.
func (s *Server) unconfirmedGrant(ctx context.Context, row store.ConnectorAuthorizationAttempt) core.CredentialState {
	if s.connectorSecrets == nil {
		return core.CredentialState{}
	}
	_, sealed, err := s.openedAttempt(ctx, row, nil)
	if err != nil {
		s.logger.WarnContext(ctx, "could not open an ended consent to revoke the grant it may hold", "app_id", row.CustomerID,
			"attempt", row.ID, "error", err)
		return core.CredentialState{}
	}
	return sealed.heldState()
}

// reconcileMCPEvents restores event subscriptions declared by a reconnected connection's bindings.
// We log failures here because the consent is already committed, so the next validate call retries.
func (s *Server) reconcileMCPEvents(ctx context.Context, customerID, connectionID, connectorID string) {
	if s.mcpEvents == nil {
		return
	}
	connected, err := s.store.ConnectorConnections.Get(ctx, customerID, connectionID)
	if err == nil {
		err = s.mcpEvents.Reconcile(ctx, connected)
	}
	if errors.Is(err, store.ErrNoConnectorConnection) {
		s.logger.Info("a connection was deleted while its consent finished, so its MCP events were not subscribed", "connection", connectionID,
			"connector", connectorID)
	} else if err != nil {
		s.logger.Error("could not subscribe a reconnected connection's MCP events", "connection", connectionID, "error", err)
	}
}

// ownerEmailRefusal is why a consent may not give a user-owned connection its first account
// under a manifest that sets owner_email, or "" when it may. The account's email, captured
// from the id_token, must match the email the app's backend asserted in the authorization
// request, compared without case and surrounding space, and an email_verified
// the id_token carries must be true (OpenID Connect Core 1.0 section 5.1). With no email
// said, nothing tells whose account it is, so the consent is refused.
func ownerEmailRefusal(asserted string, account core.AccountInfo) string {
	asserted = strings.TrimSpace(asserted)
	if asserted == "" {
		return "the app has not said which email its user signs in with (email)"
	}
	if verified, said := account.Metadata[core.OwnerEmailVerified]; said && verified != "true" {
		return "the provider has not verified the email of the account that consented"
	}
	if !strings.EqualFold(strings.TrimSpace(account.Metadata[core.OwnerEmailCapture]), asserted) {
		return "the account that consented is not the one the app's user signs in with"
	}
	return ""
}

// recordRefusal keeps why the provider refused a consent as the connection's last validation,
// which the dashboard shows on the connection, so its person reads why and not only that the
// consent failed. code and description are already cut as a log line has them
// (core.LoggedDescription), so neither holds the callback's state or code. A connected
// connection keeps its grant and the last validate of that grant, as on base.
func (s *Server) recordRefusal(ctx context.Context, connection store.ConnectorConnection, code, description string) {
	if connection.Status == store.ConnectionConnected {
		return
	}
	reason := fmt.Sprintf("the provider refused the consent with the error %q", code)
	if description != "" {
		reason += ": " + strings.TrimSuffix(description, ".")
	}
	if code == "unauthorized_client" {
		reason += fmt.Sprintf(unauthorizedClientHint, connectorCallbackURL(s.publicURL))
	}
	err := s.store.ConnectorConnections.SetValidation(ctx, connection.CustomerID, connection.ID, store.ConnectorConnectionValidation{
		Revision: connection.Revision, Status: validationFailed,
		Code: codeConsentRefused, Error: reason, CheckedAt: time.Now().UTC(),
	})

	if err != nil {
		s.logger.Error("could not record why a consent was refused", "connection", connection.ID, "error", err)
	}
}

// beforeComplete runs the hook the manifest names at before_complete, if any, on a copy of
// the full callback query (core.HookBeforeComplete), such as a signed callback's check. A
// hook the manifest names that is not registered fails the consent rather than skipping a
// check the manifest asked for.
func (s *Server) beforeComplete(ctx context.Context, manifest core.ResolvedManifest, query url.Values) error {
	name, named := manifest.Hooks[core.HookBeforeComplete]
	if !named {
		return nil
	}
	hook, found := s.connectors.Hooks[name]
	if !found {
		return fmt.Errorf("hook %q is not registered", name)
	}
	return hook(ctx, &core.HookContext{Point: core.HookBeforeComplete, Manifest: manifest, Query: cloneValues(query)})
}

// serveConnectorClientMetadata serves the router's OAuth Client ID Metadata Document, which
// a server that supports CIMD fetches at the client_id URL. With no https
// ROUTER_PUBLIC_URL there is no client_id URL (CIMD section 3), so there is no document.
func (s *Server) serveConnectorClientMetadata(w http.ResponseWriter, _ *http.Request) {
	clientID := ConnectorClientMetadataURL(s.publicURL)
	if clientID == "" {
		writeError(w, notFound("this deployment has no client metadata document"))
		return
	}
	document := oauth2code.ClientMetadataDocument(clientID,
		[]string{connectorCallbackURL(s.publicURL)})
	w.Header().Set("Cache-Control", clientMetadataMaxAge)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(document)
}

// ConnectorClientMetadataURL returns the router's OAuth client_id URL for Client ID Metadata Documents (CIMD) on publicURL.
// ConnectorClientMetadataURL returns empty unless publicURL is a valid https base URL, because CIMD section 3 requires https.
func ConnectorClientMetadataURL(publicURL string) string {
	base := strings.TrimRight(publicURL, "/")
	if !egress.ValidHTTPSBaseURL(base) {
		return ""
	}
	return base + ConnectorClientMetadataPath
}

// attemptCookie is the cookie binding an attempt to one browser, or, with no value, the one
// that clears it. Its attributes, from draft-ietf-httpbis-rfc6265bis-22:
//
//   - HttpOnly (section 4.1.2.6): no script reads it, the launch page's included.
//   - Secure (section 4.1.2.5) whenever ROUTER_PUBLIC_URL is https, so it never travels in
//     the clear; a local http router leaves it off, or no browser would send it back.
//   - SameSite=Lax (section 5.6.7.1): sent with the provider's redirect, which is a
//     cross-site top-level navigation with a safe method, and with nothing cross-site
//     else. Strict would not be sent with that redirect, so every consent would fail.
//   - Path is the callback alone (section 4.1.2.4), so no other route ever receives it;
//     the section says a path is not a security boundary, and nothing here relies on it.
//   - Expires and Max-Age (sections 4.1.2.1, 4.1.2.2) end it with the attempt.
func (s *Server) attemptCookie(id, value string, expires time.Time) *http.Cookie {
	cookie := &http.Cookie{
		Name:     attemptCookiePrefix + id,
		Value:    value,
		Path:     ConnectorCallbackPath,
		HttpOnly: true,
		Secure:   egress.ValidHTTPSBaseURL(s.publicURL),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	}
	if value != "" {
		cookie.Expires = expires
		cookie.MaxAge = max(int(time.Until(expires).Seconds()), 1)
	}
	return cookie
}

// loggedClientRefusal is why a consent got no OAuth client, for the access line. The text of err
// is not logged because a refused registration quotes the provider.
func loggedClientRefusal(err error) apierr.LoggedReason {
	if errors.Is(err, oauth2code.ErrRegistration) {
		return "the provider did not register an OAuth client"
	}
	return "no OAuth client is set for the connector"
}

// missingOAuthClient answers a consent that found no OAuth client (oauth2code.ErrNoClient), or
// whose dynamic registration gave none (oauth2code.ErrRegistration), with every way to give the
// connector one that its client.registration lists: the app's own client (customer,
// setConnectorOAuthClient) and the app the router creates (managed, setConnectorProviderApp).
// ok is false when it lists neither, since the app can then give none. WWSD platform feedback
// #4: the answer used to name only the first, and finding the second took reading every
// connector operation.
func missingOAuthClient(cause string, manifest core.ResolvedManifest, connectorID, redirectURI string, providerApp bool) (APIError, bool) {
	var ways []string
	if slices.Contains(manifest.Client.Registration, core.ClientCustomer) {
		// A signing secret and the app it signs for are asked of a client only when the channel
		// reads the app's own events.
		takes := "client_id, client_secret"
		if manifest.Client.AuthMethod == core.AuthNone {
			// A public client has no secret, and PUT oauth-client refuses one (checkOAuthClient).
			takes = "client_id"
		}
		if manifest.ReadsProviderAppEvents() {
			takes += ", provider_app_id, signing_secret"
		}
		ways = append(ways, fmt.Sprintf("set your own OAuth client with PUT /v1/agents/connectors/%s/oauth-client (%s), "+
			"and add the redirect URI %q to the client", connectorID, takes, redirectURI))
	}
	// providerApp is whether PUT provider-app would take the connector (whyNotManaged) on a
	// deployment that serves it (setConnectorProviderApp).
	if providerApp && slices.Contains(manifest.Client.Registration, core.ClientManaged) {
		// What setConnectorProviderApp needs the first time (ConnectorProviderAppRequest): the
		// name is required.
		ways = append(ways, fmt.Sprintf("let the router create the app with PUT /v1/agents/connectors/%s/provider-app "+
			"(name, config_refresh_token)", connectorID))
	}
	if len(ways) == 0 {
		return APIError{}, false
	}
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeNoOAuthClient, Message: fmt.Sprintf(
		"%s: %s", cause, strings.Join(ways, "; or "))}, true
}

// connectionManifest is the connection's definition at revision, resolved for its inputs
// and what earlier consents captured.
func (s *Server) connectionManifest(ctx context.Context, connection store.ConnectorConnection, revision int) (core.ResolvedManifest, error) {
	return connectionManifest(ctx, s.store, connection, revision)
}

// authSchemeRemoved refuses a consent for a connection whose auth_scheme the connector's latest
// revision no longer takes. No write changes a connection's scheme, so the caller needs a new one.
func authSchemeRemoved(latest store.ConnectorDefinition, connection store.ConnectorConnection) APIError {
	return APIError{Type: ErrorTypeConflict, Code: codeAuthSchemeRemoved, Message: fmt.Sprintf(
		"the connector with ID %q no longer takes the auth_scheme %q of the connection with ID %q: create a new connection with auth_scheme %q",
		latest.ID, connection.AuthScheme, connection.ID, latest.Manifest.Schemes[0])}
}

// connectionManifest keeps only the inputs and captured values revision still declares. A
// consent runs on the latest revision (begin), which may have dropped an input or a capture rule
// the connection's own revision had (core.Manifest.ResolveStored).
func connectionManifest(ctx context.Context, records *store.Store, connection store.ConnectorConnection, revision int) (core.ResolvedManifest, error) {
	definition, err := records.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, revision)
	if err != nil {
		return core.ResolvedManifest{}, err
	}
	return definitionManifest(definition, connection)
}

// declaredInputs is the part of stored that manifest declares: the inputs a connection keeps when
// it moves to manifest's revision. Resolve gives every declared input that has a value.
func declaredInputs(stored map[string]string, manifest core.ResolvedManifest) map[string]string {
	kept := maps.Clone(stored)
	maps.DeleteFunc(kept, func(name, _ string) bool {
		_, declared := manifest.Inputs[name]
		return !declared
	})
	return kept
}

// definitionManifest is definition resolved for the connection, as connectionManifest. Its
// only error is Resolve's: definition does not take the connection's scheme or inputs.
func definitionManifest(definition store.ConnectorDefinition, connection store.ConnectorConnection) (core.ResolvedManifest, error) {
	return definition.Resolve(connection.AuthScheme, connection.Inputs, connection.Metadata)
}

// openAttemptByID and openAttemptByState read an open attempt and open what it sealed. A
// blob that does not open for this row is the same as no attempt. A data key that cannot be
// used is core.ErrKeyUnavailable instead, since the attempt itself may be fine. Any other
// error from reading the app's data key, such as a failed database read, is returned as it
// is, so the caller answers 500 and logs the cause.
func (s *Server) openAttemptByID(ctx context.Context, id string) (store.ConnectorAuthorizationAttempt, attempt, error) {
	if id == "" {
		return store.ConnectorAuthorizationAttempt{}, attempt{}, store.ErrNoAuthorizationAttempt
	}
	row, err := s.store.ConnectorAuthorizationAttempts.Get(ctx, id)
	return s.openedAttempt(ctx, row, err)
}

func (s *Server) openAttemptByState(ctx context.Context, state string) (store.ConnectorAuthorizationAttempt, attempt, error) {
	row, err := s.store.ConnectorAuthorizationAttempts.GetByState(ctx, state)
	return s.openedAttempt(ctx, row, err)
}

func (s *Server) openedAttempt(ctx context.Context, row store.ConnectorAuthorizationAttempt, err error) (store.ConnectorAuthorizationAttempt, attempt, error) {
	if err != nil {
		return row, attempt{}, err
	}
	plain, err := openOAuthSecret(ctx, s.connectorSecrets, s.connectorDataKeys, newAuthAttemptRecord(row.CustomerID, row.ConnectionID, row.ID),
		row.AttemptSealed, row.KEKVersion, row.AttemptDataKeyVersion, attemptAAD(row.CustomerID, row.ConnectionID, row.ID))
	if errors.Is(err, core.ErrKeyUnavailable) ||
		err != nil && row.AttemptDataKeyVersion != nil && !errors.Is(err, appkeys.ErrDoesNotOpen) {
		return row, attempt{}, err
	}
	var opened attempt
	if err != nil || json.Unmarshal([]byte(plain), &opened) != nil || opened.Handoff == "" {
		return row, attempt{}, store.ErrNoAuthorizationAttempt
	}
	return row, opened, nil
}

// newAuthAttemptRecord returns the appkeys.Record of an attempt, as the counters and the log lines name it.
func newAuthAttemptRecord(customerID, connectionID, id string) appkeys.Record {
	return appkeys.Record{Kind: attemptRecord, CustomerID: customerID,
		Attrs: []slog.Attr{slog.String("connection", connectionID), slog.String("attempt", id)}}
}

// writeAttemptFailure answers a launch page or a handoff whose attempt failed to open. A key
// fault gets fixed text, because its cause can name a setting or the KMS key.
func writeAttemptFailure(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, core.ErrKeyUnavailable) {
		writeFailure(w, r, err)
		return
	}
	recordFailure(r.Context(), err, stack.Trace(err))
	writeError(w, errAttemptKeyUnavailable)
}

// attemptAAD binds a sealed attempt to its tenant, connection and id, so a blob copied onto
// another row does not open. Each part is length-prefixed, as pgsealed's credentialsAAD is,
// so no two triples give the same bytes. v1 changes with the layout.
func attemptAAD(customerID, connectionID, id string) []byte {
	return fmt.Appendf(nil, "accelerate:connector-attempt:v1:%d:%s:%d:%s:%d:%s",
		len(customerID), customerID, len(connectionID), connectionID, len(id), id)
}

// authorizeState is the state parameter of an authorize URL: RFC 6749 section 4.1.1 has the
// client send it there, and section 4.1.2 has the server return it unchanged in the
// callback, which is how the callback finds its attempt.
func authorizeState(authorizeURL string) (string, error) {
	parsed, err := url.Parse(authorizeURL)
	if err != nil {
		return "", fmt.Errorf("api: the scheme's authorize URL does not parse: %w", err)
	}
	state := parsed.Query()["state"]
	if len(state) != 1 || state[0] == "" {
		return "", errors.New("api: the scheme's authorize URL carries no single state")
	}
	return state[0], nil
}

// parseOrigin is scheme://host[:port] of an http(s) URL in the form a browser's Origin header
// has: scheme and host lowercased and the scheme's default port dropped, as the URL
// Standard's parser leaves them.
func parseOrigin(raw string) (string, error) {
	errInvalidOrigin := errors.New("api: not an http(s) URL with a host")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" {
		return "", errInvalidOrigin
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errInvalidOrigin
	}
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := parsed.Port(); port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// returnsToNativeApp is whether a return_url checkReturnURL took is a native app's own scheme.
func returnsToNativeApp(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && returnurl.NativeAppScheme(parsed.Scheme)
}

// returnsOverHTTP is whether the return_url uses plain http, which checkReturnURL allows only
// on a loopback host.
func returnsOverHTTP(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "http"
}

// randomToken is size bytes from crypto/rand, base64url without padding, which is safe in a
// cookie value (RFC 6265bis section 4.1.1, cookie-octet) and in JSON.
func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func cloneValues(values url.Values) url.Values {
	cloned := make(url.Values, len(values))
	for key, value := range values {
		cloned[key] = append([]string(nil), value...)
	}
	return cloned
}
