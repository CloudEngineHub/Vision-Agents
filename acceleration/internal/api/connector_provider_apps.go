package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// configTokenMargin is how long before its expiry a configuration token is rotated rather
// than used. A PUT spends the token on up to two Slack calls after the rotation check (create,
// then update or orphan delete), each bounded by connectorHTTPTimeout (10 s in cmd/router),
// with KMS sealing (auth.app_keys_kms_timeout, 3 s) and the OAuth client upsert
// (statement_timeout, 8 s) between them. Those intermediate steps each have their own
// forcedDeleteBudget() (1 minute by default), so a stall near that bound can expire a token
// that started just over a minute from expiry before the second Slack call runs. Not a Slack
// value: Slack only recommends rotating «before it expires, rather than waiting for it to
// expire» (https://docs.slack.dev/app-manifests/configuring-apps-with-app-manifests#config-tokens).
const configTokenMargin = time.Minute

// configTokenRecord is the record label the appkeys counters use for configuration tokens.
const configTokenRecord = "connector_config_tokens"

// The series starts at 0 when the router starts, so a dashboard has a series to read before the
// first token opens under the router's key.
func init() {
	appkeys.StartCounting(configTokenRecord)
}

// errConfigTokenKeyUnavailable is the answer when the kept configuration token could not be
// opened because the app's data key is unavailable. The token is unchanged, and the request log
// has the cause.
var errConfigTokenKeyUnavailable = unavailable("the router cannot read the stored app configuration token of the connector now: try again later")

// operatorAppIDSuffix follows client.env in the variable that holds the operator's provider
// app id, beside <client.env>_MCP_CLIENT_ID, _SECRET and _MCP_SIGNING_SECRET, which belong to
// the same app. A new name, as signingSecretSuffix is.
const operatorAppIDSuffix = "_MCP_APP_ID"

// providerAppsUnavailableMessage is the fixed message for missing setup and URL errors so deployment URLs stay hidden.
const providerAppsUnavailableMessage = "this deployment cannot create provider apps"

// managedAppNotFound is the error for a connector that has no provider app the router created.
func managedAppNotFound(connectorID string) APIError {
	return notFound(fmt.Sprintf("the connector with ID %q has no provider app that the router created", quote.Value(connectorID)))
}

// ConnectorProviderApp is the customer's app at a connector's provider, as the router keeps
// it. Its secrets are never shown.
type ConnectorProviderApp struct {
	ConnectorID   string                            `json:"connector_id" readOnly:"true"`
	Registration  ConnectorClientRegistrationMethod `json:"registration" readOnly:"true" doc:"How the app was registered. With managed, the router created the app in your workspace. With operator, the app is Stream's app."`
	ProviderAppID string                            `json:"provider_app_id" readOnly:"true" doc:"The ID of the app at the provider, for example a Slack app ID."`
	ClientID      string                            `json:"client_id" readOnly:"true" doc:"The ID of the OAuth client of the app. Each consent of a connection to this connector uses this client."`
	CreatedAt     time.Time                         `json:"created_at" readOnly:"true"`
	UpdatedAt     time.Time                         `json:"updated_at" readOnly:"true"`
}

func (*ConnectorProviderApp) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Your app at the provider of a connector, for example a Slack app. " +
		"The router does not return its client secret or its signing secret."
	return schema
}

// ConnectorProviderAppRequest is what the customer decides about the app the router creates.
// The scopes and the events come from the connector.
type ConnectorProviderAppRequest struct {
	// Slack's display_information.name: «Maximum length is 35 characters»
	// (https://docs.slack.dev/reference/app-manifest).
	Name string `json:"name" minLength:"1" maxLength:"35" doc:"The name of the app in your workspace."`
	// The refresh token tooling.tokens.rotate takes
	// (https://docs.slack.dev/reference/methods/tooling.tokens.rotate).
	ConfigRefreshToken string `json:"config_refresh_token,omitempty" writeOnly:"true" doc:"The refresh token of an app configuration token from the app settings of Slack. You must set it in the first request, and in the first request after a delete. The router rotates it and stores the result. If you set it again, it replaces the stored token."`
	// settings.allowed_ip_address_ranges: «Maximum 10 items» (https://docs.slack.dev/reference/app-manifest).
	AllowedIPAddressRanges []string `json:"allowed_ip_address_ranges,omitempty" maxItems:"10" doc:"The IP addresses or CIDR ranges from which the tokens of the app work. By default, the tokens work from all addresses."`
}

// maxConfigRefreshTokenBytes sets a router-chosen 4 KiB cap on config_refresh_token so oversized
// values do not trigger unnecessary upstream calls or redaction work.
const maxConfigRefreshTokenBytes = 4096

// Validate rejects an oversized config_refresh_token with a nil value because error responses and logs must not echo the token.
func (r *ConnectorProviderAppRequest) Validate(context.Context) error {
	if len(r.ConfigRefreshToken) > maxConfigRefreshTokenBytes {
		return field.List(field.Invalid("config_refresh_token",
			fmt.Sprintf("must have %d bytes or fewer", maxConfigRefreshTokenBytes), nil))
	}
	return nil
}

func (*ConnectorProviderAppRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The app that the router creates and manages in your workspace."
	schema.AdditionalProperties = false
	return schema
}

type providerAppRequest struct {
	ID   string `path:"id" doc:"The ID of the connector, for example slack_bot."`
	Body ConnectorProviderAppRequest
}

type deleteProviderAppRequest struct {
	ID string `path:"id" doc:"The ID of the connector, for example slack_bot."`
}

type operatorProviderAppRequest struct {
	AppID string `path:"app_id" doc:"The ID of the customer app that Stream's app serves."`
	ID    string `path:"id" doc:"The ID of the built-in connector, for example slack."`
}

type providerAppResponse struct {
	Status int
	Body   ConnectorProviderApp
}

// OperatorProviderApp is the operator's own provider app for one connector, as this
// deployment's environment holds it. Its secrets never print.
type OperatorProviderApp struct {
	AppID         string
	ClientID      string
	ClientSecret  string
	SigningSecret string
}

// String names the app and hides both secrets.
func (a OperatorProviderApp) String() string {
	return fmt.Sprintf("api.OperatorProviderApp{AppID: %s, ClientID: %s, ClientSecret: [redacted], SigningSecret: [redacted]}", a.AppID, a.ClientID)
}

// GoString is String, so %#v hides the secrets too.
func (a OperatorProviderApp) GoString() string { return a.String() }

// LogValue keeps the secrets out of slog.
func (a OperatorProviderApp) LogValue() slog.Value {
	return slog.GroupValue(slog.String("app_id", a.AppID), slog.String("client_id", a.ClientID))
}

// OperatorAppLookup finds the operator's provider app for a connector. found is false when
// this deployment lacks any part of it.
type OperatorAppLookup func(m core.Manifest) (app OperatorProviderApp, found bool)

// ConnectorOperatorApps reads the operator's provider app from the environment, as
// <client.env>_MCP_APP_ID, _MCP_CLIENT_ID, _MCP_CLIENT_SECRET and _MCP_SIGNING_SECRET: the
// client the router already reads there (oauth2code.EnvClients), the secret its events are
// verified with (ConnectorEventSecrets) and the id of the app all three belong to.
func ConnectorOperatorApps(getenv func(string) string) OperatorAppLookup {
	return func(m core.Manifest) (OperatorProviderApp, bool) {
		if m.Client.Env == "" {
			return OperatorProviderApp{}, false
		}
		app := OperatorProviderApp{
			AppID:         getenv(m.Client.Env + operatorAppIDSuffix),
			ClientID:      getenv(m.Client.Env + "_MCP_CLIENT_ID"),
			ClientSecret:  getenv(m.Client.Env + "_MCP_CLIENT_SECRET"),
			SigningSecret: getenv(m.Client.Env + signingSecretSuffix),
		}
		return app, app.AppID != "" && app.ClientID != "" && app.ClientSecret != "" && app.SigningSecret != ""
	}
}

// registerConnectorProviderApps declares the operations on a customer's provider app: the
// app the router creates and deletes in the customer's workspace (managed, server-side only),
// and Stream's own app set for one customer by Stream staff (operator).
func (s *Server) registerConnectorProviderApps(route *apirouting.Router) {
	route.Put("/agents/connectors/{id}/provider-app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setConnectorProviderApp",
		Summary:     "Create or update a provider app",
		Description: "Creates your Slack app for the connector, or updates the manifest of the app if it exists. " +
			"The app gets the scopes and the events of the connector, the name, and the callback URL of this deployment. " +
			"For a connector with a channel, the app also gets its own events URL as its Request URL. " +
			"Each later consent of a connection to the connector uses the OAuth client of the app. " +
			"You must set config_refresh_token in the first request, and in the first request after a delete. " +
			"If the connector cannot use an app that the router creates, the response is a 400. " +
			"If you have an OAuth client of another registration for the connector, the response is a 409. " +
			"A client device cannot call it.",
		// Huma describes the body of the default status (200) alone, so 201 names it here.
		Responses: map[string]*huma.Response{
			"200": {Description: "The router updated the manifest of the app"},
			"201": {Description: "The router created the app", Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/ConnectorProviderApp"}},
			}},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests, http.StatusServiceUnavailable},
	}, s.setConnectorProviderApp))
	route.Delete("/agents/connectors/{id}/provider-app", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnectorProviderApp",
		Summary:       "Delete a provider app",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes your Slack app at Slack, then deletes the record of the app and the stored " +
			"app configuration token. If Slack does not have the app, the router deletes the record too. " +
			"Connections that consented with the app must connect again. " +
			"If the router did not create an app for the connector, the response is a 404. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The router deleted the app"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests, http.StatusServiceUnavailable},
	}, s.deleteConnectorProviderApp))
}

func (s *Server) registerManageConnectorProviderApps(route *apirouting.Router) {
	staffErrors := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict}
	route.Put("/apps/{app_id}/connectors/{id}/provider-app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setOperatorProviderApp",
		Summary:     "Set Stream's app as the provider app of a customer",
		Description: "Records the app of this deployment for a built-in connector as the provider app of the customer. " +
			"Then the events of the app go to this customer. " +
			"If this deployment has no app for the connector, the response is a 400. " +
			"If another customer has an operator record of the app, or a record of it saved before events URLs, the response is a 409. " +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`.",
		Tags:     []string{staffTag},
		Security: manageSecurity,
		Responses: map[string]*huma.Response{
			"200": {Description: "The router replaced the record"},
			"201": {Description: "The router stored the record", Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/ConnectorProviderApp"}},
			}},
		},
		Errors: staffErrors,
	}, s.setOperatorProviderApp))
	route.Delete("/apps/{app_id}/connectors/{id}/provider-app", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteOperatorProviderApp",
		Summary:       "Remove Stream's app as the provider app of a customer",
		DefaultStatus: http.StatusNoContent,
		Description:   "Removes the record that setOperatorProviderApp made. Stream's app does not change. Only Stream staff can call it, with a management JWT that has the scope `manage`.",
		Tags:          []string{staffTag},
		Security:      manageSecurity,
		Responses:     map[string]*huma.Response{"204": {Description: "The router removed the record"}},
		Errors:        staffErrors,
	}, s.deleteOperatorProviderApp))
}

// setConnectorProviderApp creates the customer's managed app, or applies its manifest again.
// Everything that spends the configuration token runs under the provider app lock, so of two
// PUTs for one customer the second finds the app the first created.
//
//	the connector authorizes at Slack and lists managed     400 otherwise
//	lock (customer, connector)
//	  configuration token: the one sent, rotated; else the
//	  one kept, rotated when it expires within the margin
//	  a managed record   -> apps.manifest.update            200
//	  none -> apps.manifest.create, no request URL
//	       -> record: client, sealed secrets, app id, pin,
//	          events id
//	       -> apps.manifest.update with the record's
//	          events URL as the request URL                 201
func (s *Server) setConnectorProviderApp(ctx context.Context, request *providerAppRequest) (*providerAppResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	if s.connectorSecrets == nil || s.slackApps == nil {
		return nil, notConfigured("connectors", providerAppsUnavailableMessage)
	}
	public := strings.TrimRight(s.publicURL, "/")
	if !providerAppsURL(public) {
		return nil, notConfigured("provider_apps", providerAppsUnavailableMessage)
	}
	manifest, err := s.managedConnector(ctx, customerID, request.ID)
	if err != nil {
		return nil, err
	}
	template := slackapps.Template{
		Name:                   request.Body.Name,
		RedirectURL:            connectorCallbackURL(public),
		AllowedIPAddressRanges: request.Body.AllowedIPAddressRanges,
	}
	initial, err := slackapps.ManifestFor(manifest, template)
	if err != nil {
		return nil, providerAppManifestFailure(err)
	}
	// The pin of a new record, read before anything is created at Slack.
	var pin int64
	if s.stream != nil {
		if pin, err = s.stream.Pin(ctx, customerID); err != nil {
			return nil, err
		}
	}

	var answer *providerAppResponse
	err = s.store.ConnectorConfigTokens.WithProviderAppLock(ctx, customerID, manifest.ID, func() error {
		token, err := s.configToken(ctx, customerID, manifest.ID, request.Body.ConfigRefreshToken)
		if err != nil {
			return err
		}
		existing, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, manifest.ID)
		switch {
		case err == nil && existing.Registration != core.ClientManaged:
			return conflict(fmt.Sprintf("the OAuth client of the connector with ID %q has the registration %q: delete the OAuth client first",
				quote.Value(manifest.ID), existing.Registration))
		case err == nil:
			if err := s.applyProviderAppManifest(ctx, manifest, template, token, existing); err != nil {
				return err
			}
			answer = &providerAppResponse{Status: http.StatusOK, Body: toProviderApp(existing)}
			return nil
		case !errors.Is(err, store.ErrNoConnectorOAuthClient):
			return err
		}

		created, err := s.slackApps.Create(ctx, token, initial)
		if err != nil {
			return slackFailure(err)
		}
		// Slack has already created the app. Sealing its secrets can now ask KMS, and a caller
		// that goes away must not fail that, because the router would then delete the new app.
		recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
		defer cancelRecord()
		record, err := s.managedRecord(recordCtx, customerID, manifest.ID, pin, created)
		if err != nil {
			return s.deleteOrphan(ctx, token, created.AppID, err)
		}

		upsertCtx, cancelUpsert := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
		defer cancelUpsert()
		_, err = s.store.ConnectorOAuthClients.Upsert(upsertCtx, record)
		if err != nil {
			return s.deleteOrphan(ctx, token, created.AppID,
				providerAppPutFailure(err, apierr.ConnectorNotFound(quote.Value(manifest.ID))))
		}
		// The app has no request URL until this call succeeds, so a failure here leaves no app
		// pointing at a URL no record serves. The next PUT finds the record and sets the URL.
		if err := s.applyProviderAppManifest(ctx, manifest, template, token, *record); err != nil {
			return err
		}
		answer = &providerAppResponse{Status: http.StatusCreated, Body: toProviderApp(*record)}
		return nil
	})

	if err != nil {
		return nil, err
	}
	return answer, nil
}

// deleteConnectorProviderApp deletes the customer's managed app at Slack, then its record and
// its configuration token.
func (s *Server) deleteConnectorProviderApp(ctx context.Context, request *deleteProviderAppRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	if s.connectorSecrets == nil || s.slackApps == nil {
		return nil, notConfigured("connectors", "this deployment cannot delete provider apps")
	}
	err := s.store.ConnectorConfigTokens.WithProviderAppLock(ctx, customerID, request.ID, func() error {
		record, err := s.store.ConnectorOAuthClients.Get(ctx, customerID, request.ID)
		if errors.Is(err, store.ErrNoConnectorOAuthClient) {
			// We delete the configuration token even when the client row is missing, because an
			// earlier delete removes the client row first.
			if err := s.store.ConnectorConfigTokens.Delete(ctx, customerID, request.ID); err != nil {
				return err
			}
			return managedAppNotFound(request.ID)
		}
		if err != nil {
			return err
		}
		if record.Registration != core.ClientManaged {
			return managedAppNotFound(request.ID)
		}
		token, err := s.configToken(ctx, customerID, request.ID, "")
		if err != nil {
			return err
		}

		if err := s.slackApps.Delete(ctx, token, record.ProviderAppID); err != nil && !errors.Is(err, slackapps.ErrAppNotFound) {
			return slackFailure(err)
		}

		clientCtx, cancelClient := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
		defer cancelClient()
		if err := s.store.ConnectorOAuthClients.Delete(clientCtx, customerID, request.ID, core.ClientManaged); err != nil {
			return err
		}
		tokenCtx, cancelToken := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
		defer cancelToken()
		return s.store.ConnectorConfigTokens.Delete(tokenCtx, customerID, request.ID)
	})

	if err != nil {
		return nil, err
	}
	return nil, nil
}

// setOperatorProviderApp records this deployment's own app as one customer's provider app.
// The record has no events id: Stream's app has one Request URL, so it delivers to one customer.
// A second operator record of the app, or a record of it saved before events URLs, is a 409.
func (s *Server) setOperatorProviderApp(ctx context.Context, request *operatorProviderAppRequest) (*providerAppResponse, error) {
	if s.store == nil {
		return nil, errNoConnectors
	}
	if s.connectorSecrets == nil || s.operatorApps == nil {
		return nil, notConfigured("connectors", "this deployment cannot set operator apps")
	}
	definition, err := s.store.ConnectorDefinitions.LatestBuiltin(ctx, request.ID)
	unknown := notFound(fmt.Sprintf("the built-in connector with ID %q does not exist", quote.Value(request.ID)))
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, unknown
	}
	if err != nil {
		return nil, err
	}
	manifest := definition.Manifest
	if !slices.Contains(manifest.Client.Registration, core.ClientOperator) {
		return nil, invalidRequest(fmt.Sprintf("the client.registration of the connector with ID %q does not contain %q",
			quote.Value(manifest.ID), core.ClientOperator))
	}
	app, found := s.operatorApps(manifest)
	if !found {
		return nil, notConfigured("provider_apps", fmt.Sprintf("this deployment has no app for the connector with ID %q: set %s%s, %s_MCP_CLIENT_ID, %s_MCP_CLIENT_SECRET and %s%s",
			quote.Value(manifest.ID), manifest.Client.Env, operatorAppIDSuffix, manifest.Client.Env, manifest.Client.Env, manifest.Client.Env, signingSecretSuffix))
	}
	record := &store.ConnectorOAuthClient{
		CustomerID:    request.AppID,
		ConnectorID:   manifest.ID,
		Registration:  core.ClientOperator,
		ClientID:      app.ClientID,
		ProviderAppID: app.AppID,
	}
	if s.stream != nil {
		if record.StreamAppPK, err = s.stream.Pin(ctx, request.AppID); err != nil {
			return nil, err
		}
	}
	if err := s.sealProviderApp(ctx, record, app.ClientSecret, app.SigningSecret); err != nil {
		return nil, err
	}
	created, err := s.store.ConnectorOAuthClients.Upsert(ctx, record)
	if err != nil {
		return nil, providerAppPutFailure(err, unknown)
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return &providerAppResponse{Status: status, Body: toProviderApp(*record)}, nil
}

// deleteOperatorProviderApp removes a customer's record of this deployment's own app.
func (s *Server) deleteOperatorProviderApp(ctx context.Context, request *operatorProviderAppRequest) (*struct{}, error) {
	if s.store == nil {
		return nil, errNoConnectors
	}
	err := s.store.ConnectorOAuthClients.Delete(ctx, request.AppID, request.ID, core.ClientOperator)
	if errors.Is(err, store.ErrNoConnectorOAuthClient) {
		return nil, notFound(fmt.Sprintf("the app with ID %q has no provider app of this deployment for the connector with ID %q",
			quote.Value(request.AppID), quote.Value(request.ID)))
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// managedConnector is the customer's latest definition of a connector the router can create a
// Slack app for, or why it cannot.
func (s *Server) managedConnector(ctx context.Context, customerID, id string) (core.Manifest, error) {
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, id)
	if err != nil {
		return core.Manifest{}, unseenConnector(err, id)
	}
	manifest := definition.Manifest
	if err := whyNotManaged(manifest); err != nil {
		return core.Manifest{}, err
	}
	return manifest, nil
}

// whyNotManaged is the error saying why the router cannot create a Slack app for the connector, or nil when it can.
func whyNotManaged(manifest core.Manifest) error {
	if !slackapps.Serves(manifest) {
		return invalidRequest(fmt.Sprintf("the connector with ID %q does not authorize at Slack", quote.Value(manifest.ID)))
	}
	// The store refuses such a record too (store.ConnectorOAuthClients.Upsert); checked here so no
	// app is created at Slack that could never be recorded.
	if !slices.Contains(manifest.Client.Registration, core.ClientManaged) {
		return invalidRequest(fmt.Sprintf("the client.registration of the connector with ID %q does not contain %q",
			quote.Value(manifest.ID), core.ClientManaged))
	}
	// The app's events reach the provider app's own route (receiveProviderAppEvent), which
	// reads them for a channel on the provider_app secret. An app the router creates is held to
	// that channel.
	if manifest.Channel != nil && manifest.Channel.Verifier.Secret != core.SecretProviderApp {
		return invalidRequest(fmt.Sprintf("the channel.verifier.secret of the connector with ID %q is %q: it must be %q",
			quote.Value(manifest.ID), manifest.Channel.Verifier.Secret, core.SecretProviderApp))
	}
	return nil
}

// managedRecord is the record of an app Slack just created for the customer, its secrets
// sealed.
func (s *Server) managedRecord(ctx context.Context, customerID, connectorID string, pin int64,
	created slackapps.Credentials) (*store.ConnectorOAuthClient, error) {
	record := &store.ConnectorOAuthClient{
		CustomerID:    customerID,
		ConnectorID:   connectorID,
		Registration:  core.ClientManaged,
		ClientID:      created.ClientID,
		ProviderAppID: created.AppID,
		EventsID:      rand.Text(),
		StreamAppPK:   pin,
	}
	return record, s.sealProviderApp(ctx, record, created.ClientSecret, created.SigningSecret)
}

// sealProviderApp seals a provider app's client secret and signing secret onto its record,
// bound to the record as openOAuthClient and ProviderApp open them.
func (s *Server) sealProviderApp(ctx context.Context, record *store.ConnectorOAuthClient, clientSecret, signingSecret string) error {
	var err error
	record.SecretSealed, record.KEKVersion, record.SecretDataKeyVersion, err = sealOAuthSecret(ctx, s.connectorSecrets,
		s.connectorDataKeys, newClientSecretRecord(*record), clientSecret, oauthClientAAD(record.CustomerID, record.ConnectorID))
	if err != nil {
		return err
	}
	record.SigningSecretSealed, record.SigningKEKVersion, record.SigningSecretDataKeyVersion, err = sealOAuthSecret(ctx,
		s.connectorSecrets, s.connectorDataKeys, newSigningSecretRecord(*record), signingSecret,
		providerAppAAD(record.CustomerID, record.ConnectorID, record.ProviderAppID))
	return err
}

// applyProviderAppManifest sets the manifest of the record's app with the record's events URL:
// the connector's own scopes and events at its latest revision, and the template's name and
// ranges.
func (s *Server) applyProviderAppManifest(ctx context.Context, manifest core.Manifest, template slackapps.Template, token string,
	record store.ConnectorOAuthClient) error {
	// A connector without a channel reads no events, so its app gets no request URL. A record saved
	// before events ids keeps the URL that ends with its app id.
	template.RequestURL = providerAppEventsURL(s.publicURL, manifest.ReadsProviderAppEvents(), record)
	appID := record.ProviderAppID
	applied, err := slackapps.ManifestFor(manifest, template)
	if err != nil {
		return providerAppManifestFailure(err)
	}
	err = s.slackApps.Update(ctx, token, appID, applied)
	if errors.Is(err, slackapps.ErrAppNotFound) {
		return conflict(fmt.Sprintf("Slack has no app with ID %q: delete the provider app, then create it again", quote.Value(appID)))
	}
	if err != nil {
		return slackFailure(err)
	}
	return nil
}

// deleteOrphan deletes an unrecorded Slack app so the app does not stay in the customer's workspace.
// deleteOrphan logs delete failures itself because answerFailure drops errors joined with an APIError.
func (s *Server) deleteOrphan(ctx context.Context, token, appID string, why error) error {
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
	defer cancel()
	if err := s.slackApps.Delete(detached, token, appID); err != nil {
		s.logger.ErrorContext(detached, "could not delete an unrecorded Slack app",
			"provider_app", appID, "request_id", RequestIDFrom(detached), "error", err)
	}
	return why
}

// configTokenBlob is what a configuration token's sealed blob holds.
type configTokenBlob struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
}

// configToken is a configuration token good for configTokenMargin more: sent, the refresh
// token the caller sent, rotated; else the one kept, rotated when it is due. A rotated token
// is saved before it is used. The caller holds the provider app lock, so no other router
// spends the same refresh token. A rotation and its save run detached from the caller: once
// Slack has rotated, the refresh token just spent may no longer work, so the new one is kept
// whether or not the caller is still waiting.
func (s *Server) configToken(ctx context.Context, customerID, connectorID, sent string) (string, error) {
	refresh := sent
	if refresh == "" {
		stored, err := s.store.ConnectorConfigTokens.Get(ctx, customerID, connectorID)
		if errors.Is(err, store.ErrNoConnectorConfigToken) {
			return "", invalidRequest(fmt.Sprintf("the connector with ID %q has no stored app configuration token: set config_refresh_token",
				quote.Value(connectorID)))
		}
		if err != nil {
			return "", err
		}
		aad := configTokenAAD(customerID, connectorID)
		raw, err := openOAuthSecret(ctx, s.connectorSecrets, s.connectorDataKeys, newConfigTokenRecord(customerID, connectorID),
			stored.TokensSealed, stored.KEKVersion, stored.TokensDataKeyVersion, aad)
		if errors.Is(err, core.ErrKeyUnavailable) {
			recordFailure(ctx, err, stack.Trace(err))
			return "", errConfigTokenKeyUnavailable
		}
		if err != nil {
			return "", stack.Wrap(fmt.Errorf("api: the configuration token of %s does not open: %w", connectorID, err))
		}
		var opened configTokenBlob
		if err := json.Unmarshal([]byte(raw), &opened); err != nil {
			return "", stack.Wrap(fmt.Errorf("api: the configuration token of %s is not one this router sealed: %w", connectorID, err))
		}
		if time.Now().Add(configTokenMargin).Before(stored.ExpiresAt) {
			if stored.TokensDataKeyVersion == nil {
				s.resealConfigToken(ctx, stored, raw, aad)
			}
			return opened.Token, nil
		}
		refresh = opened.RefreshToken
	}
	rotateCtx, cancelRotate := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
	defer cancelRotate()
	rotated, err := s.slackApps.Rotate(rotateCtx, refresh)
	if errors.Is(err, slackapps.ErrInvalidRefreshToken) {
		if sent != "" {
			return "", invalidRequest("Slack refused config_refresh_token: set the refresh token of an app configuration token from the app settings of Slack")
		}
		return "", conflict("Slack refused the stored app configuration token: set a new config_refresh_token in a PUT request")
	}
	if err != nil {
		return "", slackFailure(err)
	}
	blob, err := json.Marshal(configTokenBlob{Token: rotated.Token, RefreshToken: rotated.RefreshToken})
	if err != nil {
		return "", stack.Wrap(err)
	}
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), s.forcedDeleteBudget())
	defer cancelSave()
	sealed, kekVersion, dataKeyVersion, err := sealOAuthSecret(saveCtx, s.connectorSecrets, s.connectorDataKeys,
		newConfigTokenRecord(customerID, connectorID), string(blob), configTokenAAD(customerID, connectorID))
	attempts := 0
	if err == nil {
		attempts, err = s.saveConfigToken(saveCtx, &store.ConnectorConfigToken{
			CustomerID: customerID, ConnectorID: connectorID,
			TokensSealed: sealed, KEKVersion: kekVersion, TokensDataKeyVersion: dataKeyVersion, ExpiresAt: rotated.ExpiresAt,
		})
	}
	if err != nil {
		s.logger.Error("could not save a rotated app configuration token; its customer must send a new config_refresh_token",
			"app_id", customerID, "connector", connectorID, "attempts", attempts, "error", err)
		return "", err
	}
	return rotated.Token, nil
}

// resealConfigToken moves a configuration token that opened under the router's key under the
// app's data key, when sealing is on. A failure is only logged, because the old seal still
// opens and the next use tries again.
func (s *Server) resealConfigToken(ctx context.Context, stored store.ConnectorConfigToken, raw string, aad []byte) {
	if s.connectorDataKeys == nil || !s.connectorDataKeys.Seals() {
		return
	}
	resealed, err := s.connectorDataKeys.ResealRecord(ctx, newConfigTokenRecord(stored.CustomerID, stored.ConnectorID), []byte(raw), aad)
	if err == nil {
		_, err = s.store.ConnectorConfigTokens.Reseal(ctx, stored.CustomerID, stored.ConnectorID, stored.TokensSealed,
			resealed.Blob, s.connectorSecrets.CurrentVersion(), *resealed.DataKeyVersion)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "connectors: could not move an app configuration token under the app's data key",
			"app_id", stored.CustomerID, "connector", stored.ConnectorID, "record", configTokenRecord, "error", err)
	}
}

// newConfigTokenRecord returns the appkeys.Record of a configuration token, as the counters and the
// log lines name it.
func newConfigTokenRecord(customerID, connectorID string) appkeys.Record {
	return appkeys.Record{Kind: configTokenRecord, CustomerID: customerID,
		Attrs: []slog.Attr{slog.String("connector", connectorID)}}
}

// configTokenSaveAttempts and configTokenSaveFirstPause bound how often a rotated configuration
// token is saved: the first save and two more, 100 ms and then 200 ms after the one before, for
// a dropped connection or a failover, the short failures a retry fixes. Slack has spent the
// refresh token the router rotated, so the save is the only way the new pair is kept. Each save
// is bounded by the store (Upsert's credentialDetachedTimeout, 2 s), so the whole is under
// 6.3 s, inside the provider app lock the caller holds. A choice, not measured; a database
// down for longer still loses the pair. The same numbers as the resolver's saveAttempts
// (internal/connectors/resolver) and the 10DLC service's; theirs are unexported, and a shared
// helper would need a package of its own, so only store.Unwritable is shared.
const (
	configTokenSaveAttempts   = 3
	configTokenSaveFirstPause = 100 * time.Millisecond
)

// saveConfigToken saves a rotated configuration token and says how many saves it took. It
// tries again while the failure is one a retry may fix: not a row the store or Postgres refused
// (store.Unwritable). The save is an upsert, so one whose answer was lost and landed is safe to
// repeat.
func (s *Server) saveConfigToken(ctx context.Context, token *store.ConnectorConfigToken) (int, error) {
	pause := configTokenSaveFirstPause
	attempts, err := 1, s.store.ConnectorConfigTokens.Upsert(ctx, token)
	for err != nil && !store.Unwritable(err) && attempts < configTokenSaveAttempts {
		// ctx is detached from the caller, so nothing ends this wait early.
		time.Sleep(pause)
		pause *= 2
		attempts, err = attempts+1, s.store.ConnectorConfigTokens.Upsert(ctx, token)
	}
	return attempts, err
}

// slackFailure is the answer to a Slack call that failed: its own code when Slack refused,
// the error as it is otherwise.
func slackFailure(err error) error {
	var refused *slackapps.Error
	switch {
	case errors.Is(err, slackapps.ErrRateLimited):
		// The app manifest methods are Tier 1, «1+ per minute»
		// (https://docs.slack.dev/apis/web-api/rate-limits).
		return rateLimited("Slack limits the calls to its app manifest API: try again in a minute")
	case errors.Is(err, slackapps.ErrTokenExpired), errors.Is(err, slackapps.ErrInvalidAuth):
		return conflict("Slack refused the stored app configuration token: set a new config_refresh_token in a PUT request")
	case errors.As(err, &refused):
		return unavailable(fmt.Sprintf("Slack refused the call %s with the error %q", refused.Method, refused.Code))
	}
	return err
}

// providerAppManifestFailure maps ManifestFor errors to 400 responses, since raw errors can quote deployment URLs.
func providerAppManifestFailure(err error) error {
	if invalidIP, ok := errors.AsType[*slackapps.InvalidIPRangeError](err); ok {
		return invalidRequest(fmt.Sprintf("the value %q in allowed_ip_address_ranges is not an IP address or a CIDR range", quote.Value(invalidIP.Value)))
	}
	if tooManyEvents, ok := errors.AsType[*slackapps.TooManyEventsError](err); ok {
		return invalidRequest(fmt.Sprintf("the connector with ID %q subscribes to %d events, more than Slack's limit of %d: set %d or fewer in channel.subscriptions",
			quote.Value(tooManyEvents.ConnectorID), tooManyEvents.Count, tooManyEvents.Limit, tooManyEvents.Limit))
	}
	switch {
	case errors.Is(err, slackapps.ErrInvalidName):
		return invalidRequest(fmt.Sprintf("name must have 1 to %d characters", slackapps.MaxNameLength))
	case errors.Is(err, slackapps.ErrTooManyIPRanges):
		return invalidRequest(fmt.Sprintf("allowed_ip_address_ranges must have %d items or fewer", slackapps.MaxAllowedIPAddressRanges))
	default:
		// ErrInvalidURL and unrecognized errors return a fixed message so deployment URLs stay hidden.
		return invalidRequest(providerAppsUnavailableMessage)
	}
}

// providerAppPutFailure is the answer to a provider app record the store refused.
// It returns unknown when the app cannot see the connector.
func providerAppPutFailure(err error, unknown APIError) error {
	switch {
	case errors.Is(err, store.ErrNoConnectorDefinition):
		return unknown
	case errors.Is(err, store.ErrOAuthClientRegistrationNotListed):
		return invalidRequest("the client.registration of the connector does not contain the registration of this app")
	// 409: the request conflicts with the state of the resource (RFC 9110 section 15.5.10).
	case errors.Is(err, store.ErrOAuthClientRegistration):
		return conflict("the OAuth client of the connector has another registration: delete the OAuth client first")
	case errors.Is(err, store.ErrProviderAppTaken):
		return errProviderAppTaken
	}
	return err
}

// configTokenAAD binds a sealed configuration token to its customer and connector, the row's
// key, so a blob copied onto another row does not open. Laid out as oauthClientAAD, with its
// own prefix. v1 changes with the layout.
func configTokenAAD(customerID, connectorID string) []byte {
	return fmt.Appendf(nil, "accelerate:connector-config-token:v1:%d:%s:%d:%s",
		len(customerID), customerID, len(connectorID), connectorID)
}

func toProviderApp(record store.ConnectorOAuthClient) ConnectorProviderApp {
	return ConnectorProviderApp{
		ConnectorID:   record.ConnectorID,
		Registration:  ConnectorClientRegistrationMethod(record.Registration),
		ProviderAppID: record.ProviderAppID,
		ClientID:      record.ClientID,
		CreatedAt:     record.CreatedAt,
		UpdatedAt:     record.UpdatedAt,
	}
}

// providerAppsURL reports whether publicURL is a public lowercase https base URL, since Slack callbacks and events require public HTTPS.
func providerAppsURL(publicURL string) bool {
	return egress.ValidPublicHTTPSBaseURL(publicURL)
}
