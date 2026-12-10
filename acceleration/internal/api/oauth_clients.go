package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const noOAuthClient = "the app has no OAuth client of its own for this connector"

// These are the record labels the appkeys counters use for the two secrets of an OAuth client
// record. Each secret has its own label, so one cannot be opened as the other under the app's
// data key.
const (
	clientSecretRecord  = "connector_oauth_client_secrets"
	signingSecretRecord = "connector_signing_secrets"
)

// Both series start at 0 when the router starts, so a dashboard has a series to read before
// the first secret opens under the router's key.
func init() {
	appkeys.StartCounting(clientSecretRecord)
	appkeys.StartCounting(signingSecretRecord)
}

// noStoredOAuthClient is a read of a connector for which the router keeps no client for the
// app: neither the app's own, nor one it created, nor the operator's recorded for the app.
const noStoredOAuthClient = "the router keeps no OAuth client or provider app for the app and this connector"

// errClientIDRequired is what Huma answered for a put without client_id while the schema required
// it. Without connectors no provider app exists, so the put keeps answering it.
var errClientIDRequired = APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
	Message: "validation failed: expected required property client_id to be present (body)"}.
	WithExceptionFields(map[string]string{"client_id": "Enter a value."})

// errProviderAppTaken is the answer to a record naming a provider app another customer's
// record of the connector already names (store.ErrProviderAppTaken). 409: the request
// conflicts with the state of the resource (RFC 9110 section 15.5.10).
var errProviderAppTaken = conflict("another customer's record already names this provider app: an app serves one customer")

// ConnectorOAuthClient is the OAuth client an app registered with a provider itself, as the
// router keeps it for one connector. Its secret is never shown.
type ConnectorOAuthClient struct {
	ConnectorID  string                            `json:"connector_id" readOnly:"true"`
	Registration ConnectorClientRegistrationMethod `json:"registration" readOnly:"true" doc:"customer: the app's own client, which every consent and refresh of the connector's connections then uses."`
	ClientID     string                            `json:"client_id" doc:"Empty for a provider app put without an OAuth client, such as a Linq account."`
	AuthMethod   ConnectorOAuthClientAuthMethod    `json:"auth_method,omitempty"`
	// Left out when the record names no app, so the answer to a put without one is what it
	// was before provider apps.
	ProviderAppID string    `json:"provider_app_id,omitempty" doc:"The provider's id for the app the client belongs to, as put. Absent when none was put."`
	CreatedAt     time.Time `json:"created_at" readOnly:"true"`
	UpdatedAt     time.Time `json:"updated_at" readOnly:"true" doc:"When the client, its secrets or its method last changed."`
}

func (*ConnectorOAuthClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The OAuth client the app registered with a connector's provider itself. " +
		"The client secret and the signing secret are write-only: no response carries them."
	return schema
}

// StoredConnectorOAuthClient is the OAuth client and provider app the router keeps for the app
// and one connector, as GET reads it (AI-990 F15): which client, and whether each secret is
// stored, never the secrets.
type StoredConnectorOAuthClient struct {
	ConnectorID      string                            `json:"connector_id"`
	Registration     ConnectorClientRegistrationMethod `json:"registration" doc:"customer: the app's own, put through PUT /v1/agents/connectors/{id}/oauth-client. managed: the one the router created for the app (PUT /v1/agents/connectors/{id}/provider-app). operator: this deployment's own app, recorded for the app by Stream staff."`
	ClientID         string                            `json:"client_id" doc:"Empty for a provider app without an OAuth client, such as a Linq account."`
	AuthMethod       ConnectorOAuthClientAuthMethod    `json:"auth_method,omitempty" doc:"Absent when the record leaves it to the connector."`
	ProviderAppID    string                            `json:"provider_app_id,omitempty" doc:"The provider's id for the app the client belongs to. Absent when there is none."`
	HasClientSecret  bool                              `json:"has_client_secret" doc:"A client secret is stored, sealed. False for a public client."`
	HasSigningSecret bool                              `json:"has_signing_secret" doc:"A signing secret for the provider app's events is stored, sealed."`
	CreatedAt        time.Time                         `json:"created_at"`
	UpdatedAt        time.Time                         `json:"updated_at" doc:"When the client, its secrets or its method last changed."`
}

func (*StoredConnectorOAuthClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The OAuth client and provider app the router keeps for the app and one connector. " +
		"It says whether each secret is stored, and never carries one."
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
	ClientID      string                         `json:"client_id,omitempty" minLength:"1" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII, RFC 6749 Appendix A.1" doc:"Required, unless the record is only a provider app: provider_app_id and signing_secret without client_secret or auth_method, for a connector whose connections are not consented through oauth2_code, such as linq."`
	ClientSecret  string                         `json:"client_secret,omitempty" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII, RFC 6749 Appendix A.2" writeOnly:"true" doc:"Sealed at rest and never returned. Left out for a public client (auth_method none)."`
	AuthMethod    ConnectorOAuthClientAuthMethod `json:"auth_method,omitempty" doc:"Overrides the connector's own client.auth_method. Left out, the connector's applies, and failing that the consent picks: none without a secret, else client_secret_basic where the provider accepts it."`
	ProviderAppID string                         `json:"provider_app_id,omitempty" maxLength:"2048" pattern:"^[A-Za-z0-9._~-]+$" patternDescription:"RFC 3986 section 2.3 unreserved characters, not . or .." doc:"The provider's id for the app the client belongs to, such as a Slack app id (A012ABCD0A0). The app's events then reach POST /v1/connectors/events/{id}/{provider_app_id}. An app serves one customer: another customer's record naming it is a 409."`
	SigningSecret string                         `json:"signing_secret,omitempty" maxLength:"2048" pattern:"^[ -~]+$" patternDescription:"printable ASCII" writeOnly:"true" doc:"The secret the provider signs the app's events with, such as a Slack app's signing secret. Needs provider_app_id, and a connector whose events are verified with the app's own secret (channel.verifier.secret provider_app). Sealed at rest and never returned. Putting the client again without it removes it, as it does client_secret."`
}

func (*ConnectorOAuthClientRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The OAuth client the app registered with the connector's provider. An " +
		"unknown field is refused rather than ignored."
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
		"How the app's own OAuth client authenticates at the token endpoint (RFC 7591 section 2): "+
			"none for a public client, which has no secret, client_secret_basic or client_secret_post.",
		string(core.AuthNone), string(core.AuthClientSecretBasic), string(core.AuthClientSecretPost))
}

type oauthClientRequest struct {
	ID   string `path:"id" doc:"The connector, such as github or custom_crm."`
	Body ConnectorOAuthClientRequest
}

type getOAuthClientRequest struct {
	ID string `path:"id" doc:"The connector, such as github or custom_crm."`
}

type deleteOAuthClientRequest struct {
	ID string `path:"id" doc:"The connector, such as github or custom_crm."`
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
		Summary:     "Set the app's own OAuth client for a connector",
		Description: "Stores the OAuth client the app registered with the connector's provider, " +
			"for every consent and refresh of the app's connections to it. Putting it again " +
			"replaces it: a rotated secret is used from the next refresh of each connection. A " +
			"new client_id makes the connections consented with the old one need a reconnect, " +
			"since a refresh token is bound to the client it was issued to (RFC 6749 section 6). " +
			"A connector whose client.registration does not list customer refuses it. With " +
			"provider_app_id and signing_secret it is also the app's own provider app: the " +
			"provider's events for the app, posted to /v1/connectors/events/{id}/{provider_app_id}, " +
			"are verified with that secret and reach the app alone. Both secrets are sealed and " +
			"never returned. A connector whose connections take no OAuth client, such as linq, " +
			"takes the provider app alone: provider_app_id and signing_secret without client_id.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		// Huma describes the body of the default status (200) alone, so 201 names it here.
		Responses: map[string]*huma.Response{
			"200": {Description: "The client was replaced"},
			"201": {Description: "The client was stored", Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/ConnectorOAuthClient"}},
			}},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.setConnectorOAuthClient))
	route.Get("/agents/connectors/{id}/oauth-client", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConnectorOAuthClient",
		Summary:     "Read the OAuth client the router keeps for the app and a connector",
		Description: "Says which OAuth client and provider app the app's connections to the " +
			"connector use: the app's own, the one the router created for it, or this " +
			"deployment's own app recorded for it. It says whether a client secret and a " +
			"signing secret are stored, and never returns either. Not found when there is none: " +
			"the connector then uses this deployment's client, or registers one per consent.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"200": {Description: "The client"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConnectorOAuthClient))
	route.Delete("/agents/connectors/{id}/oauth-client", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnectorOAuthClient",
		Summary:       "Remove the app's own OAuth client for a connector",
		DefaultStatus: http.StatusNoContent,
		Description: "Drops the client and its secret. Connections consented with it stop " +
			"refreshing and need a reconnect with another client. Where the connector's manifest " +
			"says revoke_on_delete, the provider is first asked to revoke the grant of " +
			"each, and a refusal is logged; the connections stay.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"204": {Description: "The client is removed"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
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
		return nil, notConfigured("connectors", "OAuth clients cannot be stored: connectors are not enabled on this deployment, so there is no key to seal the secret with")
	}
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, request.ID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, notFound("no such connector")
	}
	if err != nil {
		return nil, err
	}
	sent := request.Body
	if err := checkOAuthClient(definition.Manifest, sent); err != nil {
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
		return nil, notFound("no such connector")
	}
	// 409: the request conflicts with the state of the resource (RFC 9110 section 15.5.10).
	if errors.Is(err, store.ErrOAuthClientRegistration) {
		return nil, conflict("the connector's OAuth client for the app is one this deployment's operator registered or the router created, and it cannot be replaced through the API")
	}
	if errors.Is(err, store.ErrProviderAppTaken) {
		return nil, errProviderAppTaken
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
	return &oauthClientResponse{Status: status, Body: toOAuthClient(*record)}, nil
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
		return nil, notFound(noStoredOAuthClient)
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
		HasClientSecret:  len(record.SecretSealed) > 0,
		HasSigningSecret: len(record.SigningSecretSealed) > 0,
		CreatedAt:        record.CreatedAt,
		UpdatedAt:        record.UpdatedAt,
	}}, nil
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
	if err := s.revokeClientGrants(ctx, customerID, request.ID); err != nil {
		return nil, err
	}
	err := s.store.ConnectorOAuthClients.Delete(ctx, customerID, request.ID, core.ClientCustomer)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		return nil, notFound(noOAuthClient)
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// revokeClientGrants revokes at the provider the grants the app's own client for the connector
// issued, for a manifest that opts in (revocableGrants). It runs before the client goes, since
// the revoke authenticates with its secret (oauth2code's clientSecret answers ClientRemovedError
// once it is gone). The connections stay, as the delete leaves them: they need a reconnect, and
// the agent configs that bind them still name them. Each one revoked is marked so at once, as a
// refused refresh would mark it later, so its export and its use answer the reconnect error, not
// the access token the provider just revoked.
func (s *Server) revokeClientGrants(ctx context.Context, customerID, connectorID string) error {
	record, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, connectorID)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		return nil
	}
	if err != nil {
		return err
	}
	// A provider app's record holds no client, so no grant was issued to it.
	if record.ClientID == "" {
		return nil
	}
	granted, err := s.store.ConnectorConnections.SelectGrantedOfClient(ctx, customerID, connectorID, core.ClientCustomer, record.ClientID)
	if err != nil {
		return err
	}
	// No held: a grant a consent got during the revokes came from the client that goes now, so
	// it ends too.
	s.markRevoked(ctx, s.revokeGrants(ctx, granted, s.revocableGrants(ctx, granted), "client_delete"), nil)
	return nil
}

// markRevoked marks each of connections, whose grant the provider just revoked, as needing a
// reconnect, as a refused refresh would mark it later. Its export and its use then answer the
// reconnect error, not the access token the provider revoked. With held, the grants read
// before the revokes, a connection connected again since then keeps its newer grant; without
// it, every one is marked.
func (s *Server) markRevoked(ctx context.Context, connections []store.ConnectorConnection, held map[string]core.CredentialState) {
	if s.connectorResolver == nil {
		return
	}
	// Detached as the revoke is: the grant is gone at the provider whatever the caller does.
	ctx = context.WithoutCancel(ctx)
	for _, connection := range connections {
		ref := core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID}
		// A consent may have connected it again since its grant was read, and the revoke did not
		// end that newer grant. Revoke keeps a connection connected more than a second after
		// endedAt, so a second is taken off to keep every grant newer than the one read.
		var endedAt time.Time
		if held != nil {
			endedAt = held[connection.ID].ConnectedAt.Add(-time.Second)
		}
		if err := s.connectorResolver.Revoke(ctx, ref, core.SignalRevoked, endedAt); err != nil {
			s.logger.Error("could not mark a revoked connection as needing a reconnect", "connection", connection.ID, "error", err)
		}
	}
}

// checkOAuthClient is why the connector cannot use the client sent, or nil. The method checked
// is the one a consent would use: the client's, else the manifest's (preregisteredMethod in
// oauth2code/client.go).
func checkOAuthClient(manifest core.Manifest, sent ConnectorOAuthClientRequest) error {
	if !slices.Contains(manifest.Client.Registration, core.ClientCustomer) {
		return stack.Wrap(fmt.Errorf("%s does not take an app's own OAuth client: its client.registration is %v, which does not list customer",
			manifest.ID, manifest.Client.Registration))
	}
	// A record without a client is only a provider app (AI-863), whose signing secret the events
	// route reads. oauth2_code reads the client at every consent and refresh (ConnectorClients),
	// so a connector that lists it needs one, and a client secret or a method is a client's.
	if sent.ClientID == "" && (sent.SigningSecret == "" || sent.ClientSecret != "" || sent.AuthMethod != "" ||
		slices.Contains(manifest.Schemes, oauth2code.Name)) {
		return stack.Wrap(fmt.Errorf("client_id is required: %s takes a record without one only as a provider app, "+
			"with provider_app_id and signing_secret and no client_secret or auth_method, and only when it does not list %s",
			manifest.ID, oauth2code.Name))
	}
	method := core.ClientAuthMethod(sent.AuthMethod)
	if method == "" {
		method = manifest.Client.AuthMethod
	}
	switch method {
	case core.AuthNone:
		// RFC 7591 section 2: none is «a public client ... and does not have a client secret».
		if sent.ClientSecret != "" {
			return stack.Wrap(errors.New("auth_method none is a public client, which has no secret (RFC 7591 section 2): leave client_secret out"))
		}
	case core.AuthClientSecretBasic, core.AuthClientSecretPost:
		if sent.ClientSecret == "" {
			return stack.Wrap(fmt.Errorf("auth_method %s needs client_secret", method))
		}
	case "":
	default:
		return stack.Wrap(fmt.Errorf("the connector's client.auth_method %s needs a key or a certificate this client cannot hold: "+
			"set auth_method to none, client_secret_basic or client_secret_post", method))
	}
	// RFC 3986 section 3.3: a dot segment would be removed from the events URL it is in. The
	// store refuses it too (store.ConnectorOAuthClient.Validate); checked here so it is a 400.
	if sent.ProviderAppID == "." || sent.ProviderAppID == ".." {
		return stack.Wrap(errors.New("provider_app_id is a dot segment, which an events URL cannot carry (RFC 3986 section 3.3)"))
	}
	if sent.SigningSecret == "" {
		return nil
	}
	// The events route finds a signing secret by the app it signs for (ProviderApp).
	if sent.ProviderAppID == "" {
		return stack.Wrap(errors.New("signing_secret needs provider_app_id: an app's events are found, and verified, by the app their URL names"))
	}
	// Only a channel verified with the app's own secret reads it (receiveProviderAppEvent).
	if manifest.Channel == nil || manifest.Channel.Verifier.Secret != core.SecretProviderApp {
		return stack.Wrap(fmt.Errorf("%s does not verify its events with the app's own secret (channel.verifier.secret provider_app), so nothing would read signing_secret: leave it out",
			manifest.ID))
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
// and only for a built-in connector (m.Builtin). A custom manifest belongs to its customer,
// whose client.env could name any of the operator's clients.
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
				client, ok, err := openOAuthClient(ctx, records, secrets, dataKeys, record)
				if err != nil {
					return oauth2code.Client{}, false, fmt.Errorf("%w: %w", errClientUnreadable, err)
				}
				return client, ok, nil
			}
		}
		if registration == core.ClientOperator {
			return environment(ctx, ref, m, registration)
		}
		return oauth2code.Client{}, false, nil
	}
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
	record, err := records.ConnectorOAuthClients.GetByProviderApp(ctx, connectorID, providerAppID)
	if err != nil {
		return store.ConnectorOAuthClient{}, "", err
	}
	if len(record.SigningSecretSealed) == 0 {
		return store.ConnectorOAuthClient{}, "", stack.Wrap(fmt.Errorf("%w: provider app %s of %s has no signing secret",
			store.ErrNoConnectorOAuthClient, providerAppID, connectorID))
	}
	aad := providerAppAAD(record.CustomerID, record.ConnectorID, record.ProviderAppID)
	secret, err := openOAuthSecret(ctx, secrets, dataKeys, newSigningSecretRecord(record), record.SigningSecretSealed,
		record.SigningKEKVersion, record.SigningSecretDataKeyVersion, aad)
	if err != nil {
		return store.ConnectorOAuthClient{}, "", stack.Wrap(fmt.Errorf("api: the signing secret of provider app %s of %s does not open: %w",
			providerAppID, connectorID, err))
	}
	return record, secret, nil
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
