package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/getsentry/sentry-go"
	"golang.org/x/sync/errgroup"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// oauthClientNotFound is the error for a delete of the app's own client for a connector that has none.
func oauthClientNotFound(connectorID string) APIError {
	return notFound(fmt.Sprintf("no OAuth client is set for the connector with ID %q", quote.Value(connectorID)))
}

// These are the record labels the appkeys counters use for the two secrets of an OAuth client
// record. Each secret has its own label, so one cannot be opened as the other under the app's
// data key.
const (
	clientSecretRecord        = "connector_oauth_client_secrets"
	signingSecretRecord       = "connector_signing_secrets"
	unreadGrantLog            = "could not read whether a connection's grant is revoked"
	oauthClientLockTimeoutLog = "could not lock the connector's OAuth client in time"
	oauthClientListTimeoutLog = "could not list the connector's grants in time"
	eventsURLUnreadLog        = "could not read the connector to give the events URL of its OAuth client"
)

// Both series start at 0 when the router starts, so a dashboard has a series to read before
// the first secret opens under the router's key.
func init() {
	appkeys.StartCounting(clientSecretRecord)
	appkeys.StartCounting(signingSecretRecord)
}

// storedOAuthClientNotFound is the error for a read of a connector that has no stored client
// for the app: no client that the app set, no client that the router created, and no client
// that the operator registered for the app.
func storedOAuthClientNotFound(connectorID string) APIError {
	return notFound(fmt.Sprintf("the connector with ID %q has no stored OAuth client or provider app", quote.Value(connectorID)))
}

// errClientIDRequired is what Huma answered for a put without client_id while the schema required
// it. Without connectors no provider app exists, so the put keeps answering it.
var errClientIDRequired = APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
	Message: "validation failed: expected required property client_id to be present (body)"}.
	WithExceptionFields(map[string]string{"client_id": "Enter a value."})

// The operator provider app path answers with errProviderAppTaken (store.ErrProviderAppTaken)
// when another customer's operator record names the same provider app. An operator record has no
// events id, so only one customer can hold Stream's app. Customer and managed records get an
// events id and never see it.
var errProviderAppTaken = conflict("another app already uses this provider app")

// ConnectorOAuthClient is the OAuth client an app registered with a provider itself, as the
// router keeps it for one connector. Its secret is never shown.
type ConnectorOAuthClient struct {
	ConnectorID  string                            `json:"connector_id" readOnly:"true"`
	Registration ConnectorClientRegistrationMethod `json:"registration" readOnly:"true" doc:"The source of the client. It is always customer: your own OAuth client."`
	ClientID     string                            `json:"client_id" doc:"The client ID at the provider. It is empty for a provider app with no OAuth client, for example a Linq account."`
	AuthMethod   ConnectorOAuthClientAuthMethod    `json:"auth_method,omitempty"`
	// Left out when the record names no app, so the answer to a put without one is what it
	// was before provider apps.
	ProviderAppID string    `json:"provider_app_id,omitempty" doc:"The ID of the app at the provider."`
	EventsURL     string    `json:"events_url,omitempty" readOnly:"true" format:"uri" doc:"The URL where your provider app sends its events. Set it at the provider, for example as the Request URL of a Slack app or the Callback URL of a Meta webhook. It is absent if ROUTER_PUBLIC_URL is not set, the record has no provider_app_id, or the connector gets no events from your own provider app."`
	CreatedAt     time.Time `json:"created_at" readOnly:"true"`
	UpdatedAt     time.Time `json:"updated_at" readOnly:"true" doc:"When the client was last set."`
}

func (*ConnectorOAuthClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Your own OAuth client at the provider of a connector."
	return schema
}

// StoredConnectorOAuthClient is the OAuth client and provider app the router keeps for the app
// and one connector, as GET reads it (AI-990 F15): which client, and whether each secret is
// stored, never the secrets.
type StoredConnectorOAuthClient struct {
	ConnectorID      string                            `json:"connector_id"`
	Registration     ConnectorClientRegistrationMethod `json:"registration" doc:"The source of the client. With customer, you set it with PUT /v1/agents/connectors/{id}/oauth-client. With managed, the router created it for your app with PUT /v1/agents/connectors/{id}/provider-app. With operator, it is a client of this deployment that the operator stored for your app."`
	ClientID         string                            `json:"client_id" doc:"The client ID at the provider. It is empty for a provider app with no OAuth client, for example a Linq account."`
	AuthMethod       ConnectorOAuthClientAuthMethod    `json:"auth_method,omitempty" doc:"The auth method of the client. It is absent if the record has no auth method. Then the client uses the client.auth_method of the connector, or the router selects the auth method if the connector has none."`
	ProviderAppID    string                            `json:"provider_app_id,omitempty" doc:"The ID of the app at the provider."`
	EventsURL        string                            `json:"events_url,omitempty" format:"uri" doc:"The URL where your provider app sends its events. Set it at the provider, for example as the Request URL of a Slack app or the Callback URL of a Meta webhook. It is absent if ROUTER_PUBLIC_URL is not set, the record has no provider_app_id, or the connector gets no events from your own provider app."`
	HasClientSecret  bool                              `json:"has_client_secret" doc:"If true, the router stores a client secret for the client."`
	HasSigningSecret bool                              `json:"has_signing_secret" doc:"If true, the router stores a signing secret for the events of the provider app."`
	CreatedAt        time.Time                         `json:"created_at"`
	UpdatedAt        time.Time                         `json:"updated_at" doc:"When the client was last set."`
}

func (*StoredConnectorOAuthClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The OAuth client and the provider app that the router stores for a connector of your app. " +
		"It does not contain the secrets."
	return schema
}

// ConnectorOAuthClientRequest is the app's own OAuth client for one connector.
//
// RFC 6749 Appendix A.1 and A.2 make client_id and client_secret *VSCHAR, %x20-7E, which the
// pattern holds them to. Section 2.2 leaves the client identifier's size undefined; 2048 is
// the bound CustomConnectorRequest.Endpoint already uses here, since a CIMD client_id is a
// URL, and is not measured, nor is the same bound on the secret.
//
// ProviderAppID is one path segment of the app's events URL, so it is held to the store's RFC
// 3986 section 2.3 unreserved characters (store.providerAppIDPattern). Slack publishes no
// grammar for an app id, only examples such as A012ABCD0A0
// (https://docs.slack.dev/reference/methods/apps.manifest.create), so no Slack-only pattern is
// applied. No grammar is shared by the providers' signing secrets either; the three this repo
// verifies are printable ASCII: Slack's is hex
// (https://docs.slack.dev/authentication/verifying-requests-from-slack), Linq's whsec_ and
// base64 (internal/channels/linq.go), Telnyx's a base64 Ed25519 public key
// (internal/channels/telnyx.go). Both are bounded at client_id's 2048, which is not measured
// for them either.
type ConnectorOAuthClientRequest struct {
	ClientID      string                         `json:"client_id,omitempty" minLength:"1" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII, RFC 6749 Appendix A.1" doc:"The client ID at the provider. For a connector that does not use oauth2_code, you can set only provider_app_id and signing_secret, with no client_id. You can set signing_secret later."`
	ClientSecret  string                         `json:"client_secret,omitempty" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII, RFC 6749 Appendix A.2" writeOnly:"true" doc:"The client secret. The router encrypts it and never returns it. For the auth method none, it must be empty. For client_secret_basic and client_secret_post, it must not be empty."`
	AuthMethod    ConnectorOAuthClientAuthMethod `json:"auth_method,omitempty" doc:"The auth method of the client. It replaces the client.auth_method of the connector. By default, the client uses the client.auth_method of the connector. If the connector has none, the router selects the auth method."`
	ProviderAppID string                         `json:"provider_app_id,omitempty" maxLength:"2048" pattern:"^[A-Za-z0-9._~-]+$" patternDescription:"RFC 3986 section 2.3 unreserved characters, except the values . and .." doc:"The ID of the app at the provider, for example a Slack app ID (A012ABCD0A0). The router accepts the events of this app at events_url. It must not be \".\" or \"..\"."`
	SigningSecret string                         `json:"signing_secret,omitempty" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII" writeOnly:"true" doc:"The secret that the provider uses to sign the events of the app, for example the signing secret of a Slack app. If you set it, provider_app_id must not be empty and the connector must get events from your own provider app. The router encrypts it and never returns it."`
}

func (*ConnectorOAuthClientRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Your own OAuth client at the provider of the connector. The router refuses an unknown field."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorOAuthClientAuthMethod is how an app's own OAuth client authenticates at the token
// endpoint: the three token_endpoint_auth_method values RFC 7591 section 2 defines, which are
// the ones oauth2_code implements (supportedMethods in
// internal/connectors/schemes/oauth2code/client.go). private_key_jwt and tls_client_auth
// need a key or a certificate this record does not hold.
type ConnectorOAuthClientAuthMethod string

func (ConnectorOAuthClientAuthMethod) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorOAuthClientAuthMethod",
		"The method that your own OAuth client uses to authenticate at the token endpoint (RFC 7591 section 2). "+
			"With none, the client is a public client and has no secret. "+
			"With client_secret_basic, the router sends the client secret in the Authorization header. "+
			"With client_secret_post, the router sends the client secret in the request body.",
		string(core.AuthNone), string(core.AuthClientSecretBasic), string(core.AuthClientSecretPost))
}

type oauthClientRequest struct {
	ID   string `path:"id" doc:"The ID of the connector, for example github or custom_crm."`
	Body ConnectorOAuthClientRequest
}

type getOAuthClientRequest struct {
	ID string `path:"id" doc:"The ID of the connector, for example github or custom_crm."`
}

type deleteOAuthClientRequest struct {
	ID string `path:"id" doc:"The ID of the connector, for example github or custom_crm."`
}

type oauthClientResponse struct {
	Status int
	Body   ConnectorOAuthClient
}

type getOAuthClientResponse struct {
	Body StoredConnectorOAuthClient
}

// registerOAuthClients declares the operations on an app's own OAuth client. All are
// server-side only: the client secret is the app's backend's to hold, as every connector
// operation is (registerConnectors).
func (s *Server) registerOAuthClients(route *apirouting.Router) {
	route.Put("/agents/connectors/{id}/oauth-client", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setConnectorOAuthClient",
		Summary:     "Set the OAuth client of a connector",
		Description: "Stores your own OAuth client at the provider of the connector. " +
			"A consent of a connection to the connector uses this client first. If you set the client again, the new client replaces the old client. " +
			"A connection uses a new client_secret from its next token refresh. If you change client_id, the " +
			"connections that the old client connected cannot refresh their tokens: connect them again. " +
			"If the client.registration of the connector does not include customer, the response is a 400. " +
			"With provider_app_id, the record is also your own provider app. If the connector gets events from your own provider app and ROUTER_PUBLIC_URL is set, the response has its events_url. " +
			"The router checks each event sent to events_url with signing_secret, and the event reaches only your app. " +
			"For a connector that does not use oauth2_code, you can set only provider_app_id and signing_secret. " +
			"If the record already has a signing secret, a put without client_id and signing_secret is a 400, so the put cannot erase the stored secret. " +
			"A client device cannot call it.",
		// Huma describes the body of the default status (200) alone, so 201 names it here.
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated OAuth client"},
			"201": {Description: "The new OAuth client", Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/ConnectorOAuthClient"}},
			}},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.setConnectorOAuthClient))
	route.Get("/agents/connectors/{id}/oauth-client", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConnectorOAuthClient",
		Summary:     "Get the OAuth client of a connector",
		Description: "Returns the OAuth client and the provider app that the router stores for your app and the connector. " +
			"It can be your own client, a client that the router created for your app, or a client of this deployment. " +
			"The response has a flag for each of the client secret and the signing secret: has_client_secret and has_signing_secret. " +
			"The flag is true if the router stores the secret. The response does not contain the secrets. " +
			"If the router stores no client, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The OAuth client"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConnectorOAuthClient))
	route.Delete("/agents/connectors/{id}/oauth-client", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnectorOAuthClient",
		Summary:       "Delete the OAuth client of a connector",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes your own OAuth client of the connector, with its secrets and its provider app. " +
			"The connections that the client connected cannot refresh their tokens: connect them again. " +
			"If the connector manifest sets revoke_on_delete, the router first asks the provider to revoke " +
			"the grants of these connections. The connections are not deleted. " +
			"If waiting for an active consent or reading the connections times out, nothing changes and the response is a 503. " +
			"Then send the request again. " +
			"If no OAuth client is set for the connector, the response is a 404. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The OAuth client is deleted"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.deleteConnectorOAuthClient))
}

// setConnectorOAuthClient stores the caller's own client for a connector that takes one.
func (s *Server) setConnectorOAuthClient(ctx context.Context, request *oauthClientRequest) (*oauthClientResponse, error) {
	if s.connectorSecrets == nil && request.Body.ClientID == "" {
		return nil, errClientIDRequired
	}
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	if s.connectorSecrets == nil {
		return nil, notConfigured("connectors", "this deployment cannot store OAuth clients")
	}
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, request.ID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, apierr.ConnectorNotFound(quote.Value(request.ID))
	}
	if err != nil {
		return nil, err
	}
	sent := request.Body
	if err := checkOAuthClient(definition.Manifest, sent); err != nil {
		if failure, ok := errors.AsType[APIError](err); ok {
			return nil, failure
		}
		return nil, invalidRequest(err.Error())
	}

	record := &store.ConnectorOAuthClient{
		CustomerID:    customerID,
		ConnectorID:   definition.ID,
		Registration:  core.ClientCustomer,
		ClientID:      sent.ClientID,
		AuthMethod:    core.ClientAuthMethod(sent.AuthMethod),
		ProviderAppID: sent.ProviderAppID,
	}
	// The router sends an events id with every put that names a provider app. The store saves it only
	// on a new record or when the provider app changes, so a record keeps the events URL already set
	// up at the provider.
	if sent.ProviderAppID != "" {
		record.EventsID = rand.Text()
	}
	// The app the customer acts in now is the record's pin when this put creates it; a put
	// that replaces the record keeps the pin it has (store.ConnectorOAuthClients.Upsert).
	if s.stream != nil {
		record.StreamAppPK, err = s.stream.Pin(ctx, customerID)
		if err != nil {
			return nil, err
		}
	}
	if sent.ClientSecret != "" {
		record.SecretSealed, record.KEKVersion, record.SecretDataKeyVersion, err = sealOAuthSecret(ctx, s.connectorSecrets,
			s.connectorDataKeys, newClientSecretRecord(*record), sent.ClientSecret, oauthClientAAD(customerID, definition.ID))
		if err != nil {
			return nil, err
		}
	}
	// Bound to the app it signs for, as sealProviderApp seals it and ProviderApp opens it.
	if sent.SigningSecret != "" {
		record.SigningSecretSealed, record.SigningKEKVersion, record.SigningSecretDataKeyVersion, err = sealOAuthSecret(ctx,
			s.connectorSecrets, s.connectorDataKeys, newSigningSecretRecord(*record), sent.SigningSecret,
			providerAppAAD(customerID, definition.ID, sent.ProviderAppID))
		if err != nil {
			return nil, err
		}
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(ctx, record)
	// Deleted since it was read above (store.ConnectorDefinitions.Delete), so answered as one never made.
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, apierr.ConnectorNotFound(quote.Value(request.ID))
	}
	// A put of the provider app alone would erase the stored signing secret, so the events of the app
	// would answer 401.
	if errors.Is(err, store.ErrSigningSecretKept) {
		return nil, validationError(field.Errors{{Field: "body.signing_secret", Message: signingSecretKeptMessage(definition.ID)}})
	}
	// 409: the request conflicts with the state of the resource (RFC 9110 section 15.5.10).
	if errors.Is(err, store.ErrOAuthClientRegistration) {
		return nil, conflict(fmt.Sprintf("the router created the OAuth client of the connector with ID %q, "+
			"or this deployment registered it: you cannot replace it", quote.Value(request.ID)))
	}
	if err != nil {
		return nil, err
	}
	// RFC 9110 section 9.3.4: a PUT that creates the resource MUST answer 201, one that
	// replaces it 200 or 204.
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	answered := toOAuthClient(*record)
	answered.EventsURL = providerAppEventsURL(s.publicURL, definition.Manifest.ReadsProviderAppEvents(), *record)
	return &oauthClientResponse{Status: status, Body: answered}, nil
}

// getConnectorOAuthClient reads the record of the caller's client for a connector, of
// whichever registration it is, without its secrets.
func (s *Server) getConnectorOAuthClient(ctx context.Context, request *getOAuthClientRequest) (*getOAuthClientResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	record, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, request.ID)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		return nil, storedOAuthClientNotFound(request.ID)
	}
	if err != nil {
		return nil, err
	}
	return &getOAuthClientResponse{Body: StoredConnectorOAuthClient{
		ConnectorID:      record.ConnectorID,
		Registration:     ConnectorClientRegistrationMethod(record.Registration),
		ClientID:         record.ClientID,
		AuthMethod:       ConnectorOAuthClientAuthMethod(record.AuthMethod),
		ProviderAppID:    record.ProviderAppID,
		EventsURL:        s.oauthClientEventsURL(ctx, record),
		HasClientSecret:  len(record.SecretSealed) > 0,
		HasSigningSecret: len(record.SigningSecretSealed) > 0,
		CreatedAt:        record.CreatedAt,
		UpdatedAt:        record.UpdatedAt,
	}}, nil
}

// oauthClientEventsURL is the events URL of a stored record, read against the connector's
// latest definition. A record without a provider app has none, so it costs no definition read.
// A GET read no definition before events URLs, so it still answers the record when the definition
// cannot be read.
func (s *Server) oauthClientEventsURL(ctx context.Context, record store.ConnectorOAuthClient) string {
	if record.ProviderAppID == "" {
		return ""
	}
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, record.CustomerID, record.ConnectorID)
	// An app that lost internal_connectors can no longer see an internal connector. The router
	// still reads the record of the app and returns it without an events URL.
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return ""
	}
	if err != nil {
		// A caller that hung up is no failure of the router, and a store that is down fails every GET.
		if ctx.Err() == nil && s.eventsURLLogs.Due(record.CustomerID, time.Minute) {
			s.logger.WarnContext(ctx, eventsURLUnreadLog, "connector", quote.Value(record.ConnectorID), "error", err)
		}
		// A record that a customer or the router saved with a provider app has an events id, so it
		// keeps its events URL. A staff record of Stream's app and a record saved before events ids
		// have none, and answer without one.
		return providerAppEventsURL(s.publicURL, record.EventsID != "", record)
	}
	return providerAppEventsURL(s.publicURL, definition.Manifest.ReadsProviderAppEvents(), record)
}

// oauthClientLockWait bounds shared OAuth client lock waits, since deleteConnectorOAuthClient
// and deleteConnector hold the exclusive lock to read and revoke grants before deleting: a forced
// delete always, an unforced one when a consent still holds a grant for its user to confirm.
func (s *Server) oauthClientLockWait() time.Duration {
	return 2*s.forcedDeleteBudget() + s.revokeBudget()
}

// deleteConnectorOAuthClient removes the caller's own client for a connector.
func (s *Server) deleteConnectorOAuthClient(ctx context.Context, request *deleteOAuthClientRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	// Lock wait, grant listing, and grant reads share one deadline so they fit in one timeout budget.
	deadline := time.Now().Add(s.forcedDeleteBudget())
	lockCtx, cancelLock := context.WithDeadline(ctx, deadline)
	defer cancelLock()
	var record store.ConnectorOAuthClient
	var revoked []store.ConnectorConnection
	var held map[string]core.CredentialState
	var revoking, deleted bool
	var apiErr error
	// We take an exclusive lock on 846 so active shared consents finish and new ones wait until
	// the client row is gone.
	err := s.store.ConnectorOAuthClients.WithOAuthClientLock(lockCtx, customerID, request.ID, func() error {
		var err error
		record, revoked, held, revoking, err = s.revokeClientGrants(ctx, customerID, request.ID, deadline)
		if err != nil {
			apiErr = err
			return nil
		}
		if record.Registration != core.ClientCustomer {
			apiErr = oauthClientNotFound(request.ID)
			return nil
		}
		deleteCtx := ctx
		if revoking {
			// We detach after starting revokes so a caller disconnect cannot leave the client row behind.
			var cancel context.CancelFunc
			deleteCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
			defer cancel()
		}
		// We delete conditionally so a replacement client installed after Get stays intact.
		deleted, err = s.store.ConnectorOAuthClients.DeleteIfUnchanged(deleteCtx, customerID, request.ID,
			core.ClientCustomer, record.ClientID, record.UpdatedAt)
		apiErr = err
		return nil
	})
	if err != nil {
		if endErr := contextEnded(ctx); endErr != nil {
			return nil, endErr
		}
		if s.forcedDeleteRanOut(ctx, lockCtx, request.ID) {
			s.logger.WarnContext(ctx, oauthClientLockTimeoutLog, "connector", quote.Value(request.ID), "error", err)
			return nil, errForcedDeleteWait(request.ID)
		}
		return nil, err
	}
	// Mark connections after releasing lock 846 because the client row is already gone and
	// marking can take up to revokeBudget.
	if len(revoked) > 0 {
		if deleted {
			s.markRevokedOfClient(context.WithoutCancel(ctx), revoked, core.ClientCustomer, record.ClientID)
		} else {
			// A concurrent update kept a replacement client row (possibly with the same client_id),
			// so only grants connected before the read are marked revoked.
			s.markRevoked(context.WithoutCancel(ctx), revoked, held)
		}
	}
	return nil, apiErr
}

// revokeClientGrants revokes opted-in grants before deleting the customer client, since revocation
// uses the client's secret. It returns a zero record when no customer row exists.
func (s *Server) revokeClientGrants(ctx context.Context, customerID, connectorID string, deadline time.Time) (store.ConnectorOAuthClient, []store.ConnectorConnection, map[string]core.CredentialState, bool, error) {
	record, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, connectorID)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		return store.ConnectorOAuthClient{}, nil, nil, false, nil
	}
	if err != nil {
		return store.ConnectorOAuthClient{}, nil, nil, false, err
	}
	// We return a zero record for non-customer rows because this route deletes only customer clients.
	if record.Registration != core.ClientCustomer {
		return store.ConnectorOAuthClient{}, nil, nil, false, nil
	}
	// A provider-app row without a client ID holds no OAuth client and issued no grants.
	if record.ClientID == "" {
		return record, nil, nil, false, nil
	}
	listCtx, cancelList := context.WithDeadline(ctx, deadline)
	granted, err := s.store.ConnectorConnections.SelectGrantedOfClient(listCtx, customerID, connectorID, core.ClientCustomer, record.ClientID)
	cancelList()
	if err != nil {
		if endErr := contextEnded(ctx); endErr != nil {
			return store.ConnectorOAuthClient{}, nil, nil, false, endErr
		}
		if s.forcedDeleteRanOut(ctx, listCtx, connectorID) {
			s.logger.WarnContext(ctx, oauthClientListTimeoutLog, "connector", quote.Value(connectorID), "error", err)
			return store.ConnectorOAuthClient{}, nil, nil, false, errForcedDeleteWait(connectorID)
		}
		return store.ConnectorOAuthClient{}, nil, nil, false, err
	}
	if len(granted) == 0 {
		return record, nil, nil, false, nil
	}
	reads, cancelReads := context.WithDeadline(ctx, deadline)
	held, unread := s.readRevocableGrants(reads, granted)
	readsErr := reads.Err()
	cancelReads()
	if err := contextEnded(ctx); err != nil {
		return store.ConnectorOAuthClient{}, nil, nil, false, err
	}
	if s.forcedDeleteRanOut(ctx, reads, connectorID) {
		// We log the grant-read error here because a 503 APIError bypasses the 500 failure logger.
		if unread != nil {
			s.logger.WarnContext(ctx, unreadGrantLog, "error", unread)
		}
		return store.ConnectorOAuthClient{}, nil, nil, false, errForcedDeleteWait(connectorID)
	}
	if readsErr != nil {
		if unread != nil {
			return store.ConnectorOAuthClient{}, nil, nil, false, unread
		}
		return store.ConnectorOAuthClient{}, nil, nil, false, stack.Wrap(readsErr)
	}
	if unread != nil {
		s.logger.WarnContext(ctx, unreadGrantLog, "error", unread)
	}
	// An older pod or another client's consent can replace a grant between listing and reading.
	// We skip any grant that no longer belongs to this customer client.
	for id, state := range held {
		client, ok := core.ClientOf(s.connectors.Schemes, state.Credentials)
		if !ok || client.Registration != core.ClientCustomer || client.ID != record.ClientID {
			delete(held, id)
		}
	}
	if !hasRevocableGrant(held) {
		return record, nil, nil, false, nil
	}
	// We detach once revocation starts so a caller disconnect cannot leave remaining grants live or
	// the client row behind.
	detached := withRevokingClient(context.WithoutCancel(ctx), record)
	return record, s.revokeGrants(detached, granted, held, "client_delete"), held, true, nil
}

// revokingClientKey is the context key for the client a caller read before it revokes grants issued to that client.
type revokingClientKey struct{}

// withRevokingClient returns ctx with the client read, which the revokes under it open in place of a client with
// another client_id that a PUT stored since.
func withRevokingClient(ctx context.Context, read store.ConnectorOAuthClient) context.Context {
	return context.WithValue(ctx, revokingClientKey{}, read)
}

// revokingClientFor returns ctx for revoking grant. The client a caller read is for a grant issued to it only: a grant
// issued to another client opens the stored one, as a revoke outside a delete or an exchange does.
func (s *Server) revokingClientFor(ctx context.Context, grant core.StoredCredentials) context.Context {
	read, ok := ctx.Value(revokingClientKey{}).(store.ConnectorOAuthClient)
	if !ok {
		return ctx
	}
	if issued, _ := core.ClientOf(s.connectors.Schemes, grant); issued.ID == read.ClientID {
		return ctx
	}
	return context.WithValue(ctx, revokingClientKey{}, nil)
}

// openedClientKey is the context key for where a lookup leaves the client it opened, for an exchange.
type openedClientKey struct{}

// withExchangeClient returns ctx for an exchange, so the lookup under it leaves the client it opened in opened.
func withExchangeClient(ctx context.Context, opened *atomic.Pointer[store.ConnectorOAuthClient]) context.Context {
	return context.WithValue(ctx, openedClientKey{}, opened)
}

// withExchangedClient returns ctx for the revokes after an exchange, which open the client the exchange used.
func withExchangedClient(ctx context.Context, opened *atomic.Pointer[store.ConnectorOAuthClient]) context.Context {
	if client := opened.Load(); client != nil {
		return withRevokingClient(ctx, *client)
	}
	return ctx
}

// recordOpenedClient leaves the client a lookup opened where ctx asks for it, if it does.
func recordOpenedClient(ctx context.Context, opened store.ConnectorOAuthClient) {
	if into, ok := ctx.Value(openedClientKey{}).(*atomic.Pointer[store.ConnectorOAuthClient]); ok {
		into.Store(&opened)
	}
}

// clientToRevokeWith returns the client that a lookup opens. A PUT can store another client_id while a client delete
// revokes, or after a consent's exchange or an import read the client. The grants issued to the client the caller
// read belong to it, so their revokes keep using that client (revokingClientFor).
func clientToRevokeWith(ctx context.Context, stored store.ConnectorOAuthClient) store.ConnectorOAuthClient {
	read, ok := ctx.Value(revokingClientKey{}).(store.ConnectorOAuthClient)
	// The delete, the consent and the import revoke under this key, and a lookup for another customer, connector
	// or registration is not for the client they read.
	if !ok || read.CustomerID != stored.CustomerID || read.ConnectorID != stored.ConnectorID ||
		read.Registration != stored.Registration || read.ClientID == stored.ClientID {
		return stored
	}
	return read
}

func hasRevocableGrant(held map[string]core.CredentialState) bool {
	for _, cred := range held {
		if cred.Credentials.Scheme != "" {
			return true
		}
	}
	return false
}

// markRevoked marks revoked connections as needing a reconnect so exports and tool calls do not
// send revoked tokens. It runs detached under revokeBudget with bounded concurrency.
func (s *Server) markRevoked(ctx context.Context, connections []store.ConnectorConnection, held map[string]core.CredentialState) {
	s.markConnectionsRevoked(ctx, connections, func(markCtx context.Context, ref core.ConnectionRef) error {
		// Revoke skips marking a grant connected more than a second after endedAt. Subtracting one
		// second preserves any grant reconnected after the read.
		var endedAt time.Time
		if held != nil {
			endedAt = held[ref.ConnectionID].ConnectedAt.Add(-time.Second)
		}
		return s.connectorResolver.Revoke(markCtx, ref, core.SignalRevoked, endedAt)
	})
}

// markRevokedOfClient marks connections whose stored credentials still belong to the deleted
// client as needing a reconnect, even if committed after readRevocableGrants by an older pod.
func (s *Server) markRevokedOfClient(ctx context.Context, connections []store.ConnectorConnection,
	registration core.ClientRegistrationMethod, clientID string) {
	s.markConnectionsRevoked(ctx, connections, func(markCtx context.Context, ref core.ConnectionRef) error {
		return s.connectorResolver.RevokeOfClient(markCtx, ref, core.SignalRevoked, registration, clientID)
	})
}

func (s *Server) markConnectionsRevoked(ctx context.Context, connections []store.ConnectorConnection,
	mark func(context.Context, core.ConnectionRef) error) {
	if s.connectorResolver == nil || len(connections) == 0 {
		return
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.revokeBudget())
	defer cancel()
	var group errgroup.Group
	group.SetLimit(revokeConcurrency)
	for _, connection := range connections {
		group.Go(func() error {
			defer func() {
				if recovered := recover(); recovered != nil {
					s.logger.ErrorContext(markCtx, "a grant mark panicked", "connection", connection.ID,
						"connector", connection.ConnectorID, "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
					// Each worker clones the hub before reporting since multiple workers share markCtx and
					// could panic concurrently.
					hub := sentry.GetHubFromContext(markCtx)
					if hub == nil {
						hub = sentry.CurrentHub()
					}
					hub.Clone().RecoverWithContext(markCtx, recovered)
				}
			}()
			ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
			if err := mark(markCtx, ref); err != nil {
				s.logger.ErrorContext(markCtx, "could not mark a revoked connection as needing a reconnect",
					"connection", connection.ID, "error", err)
			}
			return nil
		})
	}
	// Each worker logs its own error and returns nil because marking errors do not fail the delete.
	_ = group.Wait()
}

// noEventsWithoutField is the refusal of a provider app put that leaves out a field the app's
// events need.
func noEventsWithoutField(connectorID string) string {
	return fmt.Sprintf("the connector with ID %q gets no events without this field: send it", quote.Value(connectorID))
}

// signingSecretKeptMessage is the refusal of a provider app put with no signing secret over a
// record that holds one: nothing is written, and the secret is replaced only by sending a new one.
func signingSecretKeptMessage(connectorID string) string {
	return fmt.Sprintf("the connector with ID %q has a signing secret that this put would erase: send signing_secret to replace it",
		quote.Value(connectorID))
}

// checkOAuthClient is why the connector cannot use the client sent, or nil. The method checked
// is the one a consent would use: the client's, else the manifest's (preregisteredMethod in
// oauth2code/client.go).
func checkOAuthClient(manifest core.Manifest, sent ConnectorOAuthClientRequest) error {
	// Only oauth2_code reads a client (ConnectorClients). Without it, the record holds only the
	// provider app, so a connector that reads no provider app's events has nothing to store.
	if !slices.Contains(manifest.Client.Registration, core.ClientCustomer) ||
		(!slices.Contains(manifest.Schemes, oauth2code.Name) && !manifest.ReadsProviderAppEvents()) {
		return stack.Wrap(fmt.Errorf("the connector with ID %q does not accept your own OAuth client", quote.Value(manifest.ID)))
	}
	// Without oauth2_code the record is only a provider app, so it needs a provider app id. The
	// signing secret may come later, since some providers give it only after the events URL is set.
	if !slices.Contains(manifest.Schemes, oauth2code.Name) {
		id := quote.Value(manifest.ID)
		unused := fmt.Sprintf("the connector with ID %q takes no OAuth client: remove this field", id)
		noEventsWithout := noEventsWithoutField(manifest.ID)
		var errs field.Errors
		for _, sentField := range []struct {
			name    string
			refused bool
			missing bool
		}{
			{"client_id", sent.ClientID != "", false},
			{"client_secret", sent.ClientSecret != "", false},
			{"auth_method", sent.AuthMethod != "", false},
			{"provider_app_id", sent.ProviderAppID == "", true},
		} {
			if !sentField.refused {
				continue
			}
			message := unused
			if sentField.missing {
				message = noEventsWithout
			}
			errs = append(errs, field.Error{Field: "body." + sentField.name, Message: message})
		}
		if len(errs) > 0 {
			return validationError(errs)
		}
	} else if sent.ClientID == "" {
		return stack.Wrap(fmt.Errorf("client_id must not be empty: for a connector that does not use %q, "+
			"you can set only provider_app_id and signing_secret", oauth2code.Name))
	}
	method := core.ClientAuthMethod(sent.AuthMethod)
	if method == "" {
		method = manifest.Client.AuthMethod
	}
	switch method {
	case core.AuthNone:
		// RFC 7591 section 2: none is «a public client ... and does not have a client secret».
		if sent.ClientSecret != "" {
			return stack.Wrap(errors.New(`client_secret must be empty for the auth method "none"`))
		}
	case core.AuthClientSecretBasic, core.AuthClientSecretPost:
		if sent.ClientSecret == "" {
			return stack.Wrap(fmt.Errorf("client_secret must not be empty for the auth method %q", method))
		}
	case "":
	default:
		return stack.Wrap(fmt.Errorf("your own OAuth client cannot use the auth method %q of the connector: "+
			`set auth_method to "none", "client_secret_basic" or "client_secret_post"`, method))
	}
	// RFC 3986 section 3.3: a dot segment would be removed from the events URL it is in. The
	// store refuses it too (store.ConnectorOAuthClient.Validate); checked here so it is a 400.
	if sent.ProviderAppID == "." || sent.ProviderAppID == ".." {
		return stack.Wrap(errors.New(`provider_app_id must not be "." or ".."`))
	}
	if sent.SigningSecret == "" {
		return nil
	}
	// The events route finds a signing secret by the app it signs for (ProviderApp).
	if sent.ProviderAppID == "" {
		return stack.Wrap(errors.New("provider_app_id must not be empty if you set signing_secret"))
	}
	// Only a channel that reads a provider app's events takes a signing secret (see
	// receiveProviderAppEvent).
	if !manifest.ReadsProviderAppEvents() {
		return stack.Wrap(fmt.Errorf("the connector with ID %q does not get events from your own provider app: "+
			"remove signing_secret", quote.Value(manifest.ID)))
	}
	return nil
}

// errClientUnreadable is the error when the router cannot read or open the stored OAuth client
// of a connector. This error is a failure of the router, not a mistake of the caller.
var errClientUnreadable = errors.New("api: read the stored OAuth client")

// ConnectorClients tells oauth2_code which clients are registered in advance
// (oauth2code.Config.Clients): the app's own, the one the router created for the app, and the
// operator's. It runs on every exchange, refresh and revocation, so a secret saved again is the
// one the next refresh sends. Without a store or a keyring it reads no record, and dataKeys is
// nil when no KMS key wraps data keys.
//
// The operator's client comes from a record or from the environment (oauth2code.EnvClients),
// and only for a built-in connector (m.Builtin), since a custom manifest could name any
// operator client in client.env. The environment's client is used only when the connector has
// no channel or its channel is signed with the operator's secret. For any other secret, its bot
// would never get the events of an app that has no record.
func ConnectorClients(records *store.Store, secrets *auth.Sealer, dataKeys *appkeys.Keys,
	getenv func(string) string) oauth2code.ClientLookup {
	environment := oauth2code.EnvClients(getenv)
	return func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
		if registration == core.ClientOperator && !m.Builtin {
			return oauth2code.Client{}, false, nil
		}
		if records != nil && secrets != nil {
			record, err := records.ConnectorOAuthClients.Get(ctx, ref.CustomerID, m.ConnectorID)
			if err != nil && !errors.Is(err, store.ErrNoConnectorOAuthClient) {
				return oauth2code.Client{}, false, fmt.Errorf("%w: %w", errClientUnreadable, err)
			}
			if err == nil && record.Registration == registration {
				recordOpenedClient(ctx, record)
				client, ok, err := openOAuthClient(ctx, records, secrets, dataKeys, clientToRevokeWith(ctx, record))
				if err != nil {
					return oauth2code.Client{}, false, fmt.Errorf("%w: %w", errClientUnreadable, err)
				}
				return client, ok, nil
			}
		}
		if registration == core.ClientOperator && usesOperatorEnvClient(m.Channel) {
			return environment(ctx, ref, m, registration)
		}
		return oauth2code.Client{}, false, nil
	}
}

// OperatorClientOffered reports whether this deployment offers its own OAuth client to every app
// by default for a built-in connector. Connector reads use it to filter client.registration and
// omit per-app operator records stored with setOperatorProviderApp. Callers read those records
// from GET /v1/agents/connectors/{id}/oauth-client.
type OperatorClientOffered func(m core.Manifest) bool

// ConnectorOperatorClientOffered reads the deployment's environment, as oauth2code.EnvClients
// does, to report whether this deployment offers an operator OAuth client to every app for a
// built-in connector. A channel whose events are not signed by the operator's secret never falls
// back to the environment, so it always reports false.
func ConnectorOperatorClientOffered(getenv func(string) string) OperatorClientOffered {
	return func(m core.Manifest) bool {
		return usesOperatorEnvClient(m.Channel) && m.Client.Env != "" && getenv(m.Client.Env+"_MCP_CLIENT_ID") != ""
	}
}

// usesOperatorEnvClient reports whether ConnectorClients falls back to the deployment's
// environment for the operator's OAuth client, which holds when there is no channel or when the
// operator's secret signs the channel's events.
func usesOperatorEnvClient(channel *core.ChannelRule) bool {
	return channel == nil || channel.Verifier.Secret == core.SecretOperator
}

// signedByProviderApp is whether the provider signs the channel's events with the secret of
// the app's own provider app, rather than with the operator's.
func signedByProviderApp(channel *core.ChannelRule) bool {
	return channel != nil && channel.Verifier.Secret == core.SecretProviderApp
}

// openOAuthClient returns the record in the form oauth2code takes, with its secret opened. A
// secret still under the router's key is sealed again on use, under the app's data key when
// sealing is on, otherwise under the keyring's current version. An old router key can be
// removed once every record has been used (auth.NewSealerWithKeyring).
func openOAuthClient(ctx context.Context, records *store.Store, secrets *auth.Sealer, dataKeys *appkeys.Keys,
	record store.ConnectorOAuthClient) (oauth2code.Client, bool, error) {
	client := oauth2code.Client{ID: record.ClientID, AuthMethod: record.AuthMethod}
	if len(record.SecretSealed) == 0 {
		return client, true, nil
	}
	aad := oauthClientAAD(record.CustomerID, record.ConnectorID)
	secret, err := openOAuthSecret(ctx, secrets, dataKeys, newClientSecretRecord(record), record.SecretSealed, record.KEKVersion,
		record.SecretDataKeyVersion, aad)
	if err != nil {
		// Not the opener's error alone: it would not say whose client failed to open.
		return oauth2code.Client{}, false, stack.Wrap(fmt.Errorf("api: the %s OAuth client of %s does not open: %w", record.Registration, record.ConnectorID, err))
	}
	client.Secret = secret
	if record.SecretDataKeyVersion == nil {
		rewrapOAuthClient(ctx, record, newClientSecretRecord(record), secret, aad, record.KEKVersion, secrets, dataKeys,
			func(sealed []byte, version int, dataKeyVersion *int) (bool, error) {
				return records.ConnectorOAuthClients.RewrapSecret(ctx, record.CustomerID, record.ConnectorID, record.SecretSealed,
					sealed, version, dataKeyVersion)
			})
	}
	return client, true, nil
}

// ProviderApp returns the provider app record that an inbound request names, with its signing
// secret opened for the verifier. A record without a signing secret is
// store.ErrNoConnectorOAuthClient, because an HMAC under an empty key is one anybody can
// compute. It does not seal the secret again: the events route does that once the request has
// verified (resealSigningSecret).
func ProviderApp(ctx context.Context, records *store.Store, secrets *auth.Sealer, dataKeys *appkeys.Keys,
	connectorID, providerAppID string) (store.ConnectorOAuthClient, string, error) {
	record, err := providerAppWithSecret(ctx, records, connectorID, providerAppID)
	if err != nil {
		return store.ConnectorOAuthClient{}, "", err
	}
	aad := providerAppAAD(record.CustomerID, record.ConnectorID, record.ProviderAppID)
	secret, err := openOAuthSecret(ctx, secrets, dataKeys, newSigningSecretRecord(record), record.SigningSecretSealed,
		record.SigningKEKVersion, record.SigningSecretDataKeyVersion, aad)
	if err != nil {
		return store.ConnectorOAuthClient{}, "", stack.Wrap(fmt.Errorf("api: the signing secret of provider app %s of %s does not open: %w",
			record.ProviderAppID, connectorID, err))
	}
	return record, secret, nil
}

// providerAppWithSecret is the provider app record that holds a signing secret, left sealed. A
// record without one is store.ErrNoConnectorOAuthClient.
func providerAppWithSecret(ctx context.Context, records *store.Store, connectorID, providerAppID string) (store.ConnectorOAuthClient, error) {
	record, err := providerAppRecord(ctx, records, connectorID, providerAppID)
	if err != nil {
		return store.ConnectorOAuthClient{}, err
	}
	if len(record.SigningSecretSealed) == 0 {
		return store.ConnectorOAuthClient{}, stack.Wrap(fmt.Errorf("%w: provider app %s of %s has no signing secret",
			store.ErrNoConnectorOAuthClient, record.ProviderAppID, connectorID))
	}
	return record, nil
}

// providerAppRecord is the record that the last segment of an events URL names. A segment in
// the shape of an events id names the record with that events id. When no record has it, or the
// segment has another shape, it is the provider app id of a record saved before events ids.
func providerAppRecord(ctx context.Context, records *store.Store, connectorID, id string) (store.ConnectorOAuthClient, error) {
	if store.IsEventsID(id) {
		record, err := records.ConnectorOAuthClients.GetByEventsID(ctx, connectorID, id)
		if !errors.Is(err, store.ErrNoConnectorOAuthClient) {
			return record, err
		}
	}
	return records.ConnectorOAuthClients.GetByProviderApp(ctx, connectorID, id)
}

// resealSigningSecret seals a provider app's signing secret again once a request has been
// verified with it, under the app's data key when sealing is on, or under the keyring's current
// version. It is not part of ProviderApp: an unsigned request must not make the router create
// the app's data key or rewrite the row.
func resealSigningSecret(ctx context.Context, records *store.Store, secrets *auth.Sealer, dataKeys *appkeys.Keys,
	record store.ConnectorOAuthClient, secret string) {
	if record.SigningSecretDataKeyVersion != nil {
		return
	}
	rewrapOAuthClient(ctx, record, newSigningSecretRecord(record), secret,
		providerAppAAD(record.CustomerID, record.ConnectorID, record.ProviderAppID), record.SigningKEKVersion, secrets, dataKeys,
		func(sealed []byte, version int, dataKeyVersion *int) (bool, error) {
			return records.ConnectorOAuthClients.RewrapSigningSecret(ctx, record.CustomerID, record.ConnectorID,
				record.SigningSecretSealed, sealed, version, dataKeyVersion)
		})
}

// newClientSecretRecord returns the appkeys.Record of the client secret: its Kind is the label of the
// counters, and its Attrs are the ids the log lines carry.
func newClientSecretRecord(record store.ConnectorOAuthClient) appkeys.Record {
	return appkeys.Record{Kind: clientSecretRecord, CustomerID: record.CustomerID,
		Attrs: []slog.Attr{slog.String("connector_id", record.ConnectorID)}}
}

// newSigningSecretRecord is newClientSecretRecord for the signing secret.
func newSigningSecretRecord(record store.ConnectorOAuthClient) appkeys.Record {
	return appkeys.Record{Kind: signingSecretRecord, CustomerID: record.CustomerID,
		Attrs: []slog.Attr{slog.String("connector_id", record.ConnectorID), slog.String("provider_app", record.ProviderAppID)}}
}

// sealOAuthSecret seals one OAuth secret and returns the blob, the key version and the data
// key version to store. It uses the app's data key when sealing is on, and falls back to the
// router's key when KMS is down, so a put never fails because of KMS. The key version is always
// the keyring's current one, because the table's CHECK requires one. For that reason a rollback
// must stay on a build that opens data-key secrets (README).
func sealOAuthSecret(ctx context.Context, secrets *auth.Sealer, dataKeys *appkeys.Keys, record appkeys.Record, secret string,
	aad []byte) ([]byte, int, *int, error) {
	sealed, err := dataKeys.SealRecord(ctx, record, []byte(secret), aad, func() ([]byte, int, error) {
		blob, err := secrets.SealWithAAD(secret, aad)
		return blob, secrets.CurrentVersion(), err
	})
	if err != nil {
		return nil, 0, nil, err
	}
	return sealed.Blob, secrets.CurrentVersion(), sealed.DataKeyVersion, nil
}

// openOAuthSecret opens one sealed secret of an OAuth client record: under the app's data key
// when dataKeyVersion is set, and under the router's key at kekVersion otherwise. Any failure
// under the data key is returned and never retried under the router's key. A data key that
// cannot be used is core.ErrKeyUnavailable, so the transport answers with fixed text
// (core.KeyFault) and never with the cause, which names a setting or the KMS key.
func openOAuthSecret(ctx context.Context, secrets *auth.Sealer, dataKeys *appkeys.Keys, record appkeys.Record, sealed []byte,
	kekVersion int, dataKeyVersion *int, aad []byte) (string, error) {
	plain, err := dataKeys.OpenRecord(ctx, record, dataKeyVersion, sealed, aad, func() ([]byte, error) {
		secret, err := secrets.OpenWithAADVersion(sealed, aad, kekVersion)
		return []byte(secret), err
	})
	if errors.Is(err, appkeys.ErrUnavailable) || errors.Is(err, appkeys.ErrNoKeys) {
		return "", fmt.Errorf("%w: %w", core.ErrKeyUnavailable, err)
	}
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// rewrapOAuthClient seals the opened secret again, under the app's data key when sealing is on,
// otherwise under the keyring's current version if the stored one is older. A failure is only
// logged, because the old seal still opens and the next use tries again. write leaves a secret
// that was replaced meanwhile as it is.
func rewrapOAuthClient(ctx context.Context, client store.ConnectorOAuthClient, record appkeys.Record, secret string, aad []byte,
	kekVersion int, secrets *auth.Sealer, dataKeys *appkeys.Keys, write func(sealed []byte, version int, dataKeyVersion *int) (bool, error)) {
	if dataKeys != nil && dataKeys.Seals() {
		resealed, err := dataKeys.ResealRecord(ctx, record, []byte(secret), aad)
		if err == nil {
			_, err = write(resealed.Blob, secrets.CurrentVersion(), resealed.DataKeyVersion)
		}
		if err == nil {
			return
		}
		slog.WarnContext(ctx, "connectors: could not move an OAuth client's secret under the app's data key",
			"customer_id", client.CustomerID, "connector_id", client.ConnectorID, "record", record.Kind, "error", err)
	}
	if kekVersion == secrets.CurrentVersion() {
		return
	}
	sealed, err := secrets.SealWithAAD(secret, aad)
	if err == nil {
		_, err = write(sealed, secrets.CurrentVersion(), nil)
	}
	if err != nil {
		slog.WarnContext(ctx, "connectors: could not seal an OAuth client's secret again under the current key version",
			"customer_id", client.CustomerID, "connector_id", client.ConnectorID, "record", record.Kind, "error", err)
	}
}

// providerAppAAD binds a sealed signing secret to its customer, its connector and the provider
// app it signs for, so a blob copied onto another app's row, or a row whose app id was changed,
// does not open. Laid out as oauthClientAAD, with its own prefix, so a client secret's blob
// never opens as a signing secret. v1 changes with the layout.
func providerAppAAD(customerID, connectorID, providerAppID string) []byte {
	return fmt.Appendf(nil, "accelerate:connector-provider-app-signing-secret:v1:%d:%s:%d:%s:%d:%s",
		len(customerID), customerID, len(connectorID), connectorID, len(providerAppID), providerAppID)
}

// oauthClientAAD binds a sealed client secret to its customer and connector, the row's key,
// so a blob copied onto another app's or another connector's row does not open. Each part is
// length-prefixed, as attemptAAD and pgsealed's credentialsAAD are, so no two pairs give the
// same bytes. v1 changes with the layout.
func oauthClientAAD(customerID, connectorID string) []byte {
	return fmt.Appendf(nil, "accelerate:connector-oauth-client:v1:%d:%s:%d:%s",
		len(customerID), customerID, len(connectorID), connectorID)
}

func toOAuthClient(record store.ConnectorOAuthClient) ConnectorOAuthClient {
	return ConnectorOAuthClient{
		ConnectorID:   record.ConnectorID,
		Registration:  ConnectorClientRegistrationMethod(record.Registration),
		ClientID:      record.ClientID,
		AuthMethod:    ConnectorOAuthClientAuthMethod(record.AuthMethod),
		ProviderAppID: record.ProviderAppID,
		CreatedAt:     record.CreatedAt,
		UpdatedAt:     record.UpdatedAt,
	}
}
