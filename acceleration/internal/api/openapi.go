package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/jsonkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/valuerule"
	"github.com/GetStream/Vision-Agents/acceleration/internal/apispec"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

const specDescription = `The router sends speech-to-text, text-to-speech, LLM, search and other model requests to providers. It also runs agents and records the cost of each request.

The auth mode of the deployment (ROUTER_AUTH_MODE) sets how the router identifies the caller. With ` + "`api_key`" + `, the default, the caller sets an API key in the ` + "`api_key`" + ` query parameter. The caller also sets a JWT that is signed with HS256 and the secret of the key. With ` + "`proxy`" + `, a proxy in front of the router signs the JWT with HS256 and a key of ` + "`ROUTER_AUTH_SIGNING_KEYS`" + `. With ` + "`noauth`" + `, the JWT has no signature and no ` + "`alg`" + `, and the router does not verify it. The ` + "`noauth`" + ` mode is only for development and needs ` + "`DEVELOPMENT=true`" + `.

An operation is server-side only unless it has ` + "`x-client-accessible: true`" + `. A server-side caller has a JWT with ` + "`kind: server`" + `. If another caller calls a server-side operation, the response is a 403 with the code ` + "`server_side_only`" + `.

An end user is anonymous, a guest or authenticated. The ` + "`kind`" + ` claim of the token is the kind of caller. In api_key mode, a token can have no ` + "`kind`" + ` claim. Then the caller is anonymous if the token has no ` + "`user_id`" + ` claim. The caller is a guest if the token has ` + "`role: guest`" + ` or if createGuestUser made the user. The settings of an app can forbid anonymous users and guests. Their requests then get a 403.

A server-side caller can get all sessions of the app. An end user can get a session only if the session has the same user ID and the same kind of caller (anonymous, guest or authenticated). For other sessions, the response is a 404. An anonymous caller cannot get the sessions of an authenticated user with the same user ID. A server-side caller can set ` + "`user_id`" + ` in its JWT to act for a user. An authenticated user or a guest can then get the sessions that the server-side caller opened for them.

The router limits each end user to a number of model responses and a number of tokens per UTC day. The deployment sets the default limits with ROUTER_RATE_LIMIT_MESSAGES_PER_DAY and ROUTER_RATE_LIMIT_TOKENS_PER_DAY. The default limits apply only to client devices. The router counts them for the user ID and for the IP address. For an IPv6 address, the router counts the /64 prefix. The policies of the customer can set daily limits for an organization, an app or a user. These limits also apply to a server-side caller that sets ` + "`user_id`" + ` in its JWT. If a limit is spent, the response is a 429 with the code ` + "`rate_limited`" + `. ` + "`Retry-After`" + ` has the number of seconds until the limit resets. On an open socket, the router sends an ` + "`error`" + ` frame. After a limit is spent, a client device can still read data, and stop and delete sessions. A server-side caller gets a 429 only for a request that starts model work. These are the requests for a session, a response, a voice, a run, a search or a socket. If the deployment has no Redis, the router applies no daily limits.
`

// Router API authentication: a Bearer JWT (and ?api_key= in api_key mode).
var specSecurity = []map[string][]string{
	{"BearerAuth": {}, "ApiKey": {}},
	{"BearerAuth": {}},
}

var securitySchemes = map[string]*huma.SecurityScheme{
	"ApiKey": {
		Type: "apiKey",
		In:   "query",
		Name: "api_key",
		Description: "The API key of the app. In api_key mode, it is required, and the router verifies the JWT with " +
			"the secret of the key. In noauth mode, the router does not check it and only records it with the request. " +
			"In proxy mode, the router ignores it and reads the api_key claim of the JWT.",
	},
	"BearerAuth": {
		Type:         "http",
		Scheme:       "bearer",
		BearerFormat: "JWT",
		Description: "A JWT. The `kind` claim is the kind of caller: `server`, `authenticated`, `guest` or `anonymous`. " +
			"The `user_id` claim is the ID of the end user. It is required for `authenticated` and `guest`. " +
			"A server-side caller can set `user_id` to act for one of its users, and `email` to the email of that user. " +
			"Some connectors compare this email with the email of the account that the user connects. " +
			"In proxy and noauth modes, the JWT also has `organization_id` and `app_id`. " +
			"In api_key and proxy modes, the JWT is signed with HS256. In api_key mode, it must have an `exp` claim. " +
			"In noauth mode, the JWT has no signature and no `alg`. " +
			"For a WebSocket in api_key or noauth mode, set `stream-auth.<jwt>` next to `stream-agents.v1` in " +
			"`Sec-WebSocket-Protocol`. In proxy mode, set the JWT in `Authorization: Bearer`, also for a WebSocket.",
	},
	"ManageAuth": {
		Type:         "http",
		Scheme:       "bearer",
		BearerFormat: "JWT",
		Description: "A JWT for the management operations of Stream staff. Apps do not get it. It is signed with HS256 " +
			"and a key of `ROUTER_AUTH_MANAGE_KEYS`, and its header has the `kid` of that key. It must have the claims " +
			"`scope` (`manage` or `activity:read`), `actor_id`, `iat` and `exp`. `exp` must be no later than 15 minutes after `iat`. " +
			"The `actor_name` claim is optional. On a deployment with no manage keys, the response of each management " +
			"operation is a 400 `not_configured`.",
	},
}

// sharedResponses are the error responses every operation describes in the same words, by
// status code and the name each is declared under.
var sharedResponses = map[string]string{
	"400": "BadRequest",
	"401": "Unauthorized",
	"402": "PaymentRequired",
	"403": "Forbidden",
	"404": "NotFound",
	"500": "InternalError",
	"503": "Unavailable",
}

var responseDescriptions = map[string]string{
	"BadRequest": "The router refused the request. The code identifies the reason. For a field that is " +
		"not valid, the code is validation_failed. For a feature that this deployment does not " +
		"have, the code is not_configured. The description of ErrorDetail.code has the other codes.",
	"Unauthorized": "The credentials of the request are missing or not valid.",
	"PaymentRequired": "The organization cannot spend money now. The router refuses work that costs money. Work on a model " +
		"that costs nothing is still allowed. With the code insufficient_credits, the organization has no credit " +
		"left. With the code top_up_required, the organization has only trial credit. A purchase of a phone number " +
		"or a 10DLC registration needs a top-up. With the code system_limit_reached, the organization reached its daily or monthly spend hard " +
		"limit. With the code spend_limit_reached, a spend limit that the customer set is spent. For a limit, " +
		"the message has the time when it resets.",
	"Forbidden": "The caller cannot do this operation. With the code server_side_only, only a server-side caller can do " +
		"the operation: a caller with a JWT with kind: server. With the code account_suspended, the organization is " +
		"suspended: contact support.",
	"NotFound": "The resource does not exist. The code is not_found.",
	"InternalError": "An error occurred in the router. The message is only \"something went wrong\". " +
		"The X-Request-Id header of the response identifies the request.",
	"Unavailable": "The router cannot do the request now. With the code spend_check_unavailable, the router " +
		"cannot share the spend of the organization with the other routers. It refuses work that costs money, " +
		"and Retry-After has the number of seconds to wait. Work on a model that costs nothing is still allowed.",
}

// answerHeaders are what an answer to a customer's backend says of money, declared once under
// components/headers and referred to from every answer that can carry them.
var answerHeaders = map[string]*huma.Header{
	headerCostMicros: {
		Description: "The cost of the request, in millionths of a dollar. It is the sum of the usage that the request recorded. " +
			"Only a server-side caller gets it, on a success, if the request recorded usage. The responses of " +
			"createResponse, respondSession, rewindSession and activateResponse do not have it.",
		Schema: &huma.Schema{Type: huma.TypeInteger, Format: "int64"},
	},
	headerCostEstimated: {
		Description: "If true, a part of X-Stream-Cost-Micros is an estimate by the router. The provider did not report " +
			"the usage of that part.",
		Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"true"}},
	},
	headerBalanceMicros: {
		Description: "The amount that the organization can spend now, in millionths of a dollar. It is the credit, less the " +
			"amount reserved for work in progress. Only a server-side caller gets it, on a success or a 402, after " +
			"the router reads the account of the organization. A deployment without billing does not send it.",
		Schema: &huma.Schema{Type: huma.TypeInteger, Format: "int64"},
	},
	headerBalanceWarning: {
		Description: "The state of X-Stream-Balance-Micros. With low, the balance is at or below balance_warning_micros of " +
			"the account. With exhausted, the balance is 0 or lower. It is absent while the balance is above " +
			"balance_warning_micros.",
		Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{balanceLow, balanceExhausted}},
	},
}

// costHeaderNames are the headers an answer that recorded work carries, and balanceHeaderNames
// the ones every answer to a backend carries, a refusal for money included.
var (
	costHeaderNames    = []string{headerCostMicros, headerCostEstimated}
	balanceHeaderNames = []string{headerBalanceMicros, headerBalanceWarning}
)

// declareHeaders refers the response to the named headers of answerHeaders.
func declareHeaders(response *huma.Response, names ...string) {
	if response.Headers == nil {
		response.Headers = map[string]*huma.Header{}
	}
	for _, name := range names {
		response.Headers[name] = &huma.Header{Ref: "#/components/headers/" + name}
	}
}

// There is one Huma API per process, so its error constructor is set once for all of it.
func init() {
	huma.NewError = func(status int, message string, errs ...error) huma.StatusError {
		details := make([]string, 0, len(errs))
		for _, err := range withoutRefusedValues(errs) {
			details = append(details, err.Error())
		}
		if len(details) > 0 {
			message += ": " + strings.Join(details, "; ")
		}
		// The spec promises a 400 for a request that does not validate, where Huma's own
		// answer is a 422.
		if status == http.StatusUnprocessableEntity {
			failure := invalidRequest(message)
			failure.Code = codeValidationFailed
			return failure.WithExceptionFields(exceptionFields(errs))
		}
		return statusError(status, message)
	}
	huma.NewErrorWithContext = answerFailure
}

// withoutRefusedValues is errs as an answer or the request log may repeat them. A detail names
// the value it refused. The value of a secret is the secret, for a field missing or
// unexpected the value is the whole object around it, and for the body as a whole (of a
// content type not read, JSON of the wrong type, or text that does not parse) it is the body,
// whatever else they carry. Only a single value at a field that is not a secret, and short
// enough to read, is repeated back.
func withoutRefusedValues(errs []error) []error {
	kept := make([]error, 0, len(errs))
	for _, err := range errs {
		var detail *huma.ErrorDetail
		if errors.As(err, &detail) && (detail.Value == nil || detail.Location == "body" || strings.Contains(strings.ToLower(detail.Location), "secret") || !scalar(detail.Value) || long(detail.Value)) {
			kept = append(kept, errors.New(detail.Message+" ("+detail.Location+")"))
			continue
		}
		kept = append(kept, err)
	}
	return kept
}

// long reports whether a refused value is text too long to repeat.
func long(value any) bool {
	text, ok := value.(string)
	return ok && len(text) > quote.Limit
}

// scalar reports whether a value is one thing rather than an object or a list of them.
func scalar(value any) bool {
	if value == nil {
		return true
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.Map, reflect.Slice, reflect.Array, reflect.Struct, reflect.Pointer, reflect.Interface:
		return false
	}
	return true
}

// namedEnum declares a string enum as a schema of its own, where a Huma enum tag would
// repeat the values inline on every field using it, and returns the reference to it.
func namedEnum(registry huma.Registry, name, description string, values ...string) *huma.Schema {
	return schema.NamedEnum(registry, name, description, values...)
}

// optionalParam is a query parameter a request may leave out (schema.OptionalParam), under
// the name this package's handlers read it by.
type optionalParam[T any] struct {
	schema.OptionalParam[T]
}

// ptr is the value when the request named one, and nil when it left it out.
func (o optionalParam[T]) ptr() *T { return o.Ptr() }

// itemLimit is a length bound on the items of an array, which a struct tag can only put on
// the array itself.
func itemLimit(length int) *int {
	return &length
}

// errorResponse is a failure an operation describes in words of its own, answered in the
// Error shape every other failure is.
func errorResponse(description string) *huma.Response {
	return humabind.ErrorResponse(description)
}

// bodyLocation is the location Huma gives a refusal of the request body as a whole, and the start of every body
// field's location (body.name).
const bodyLocation = "body"

// jsonFormat reads and writes JSON as Huma's own format does, and refuses a body with two keys that fill one struct
// field, such as name and NAME. Huma decodes a body twice: into an any for the schema check, where a failure is
// answered as a body that does not parse, and then into the request's own type, where a failure is answered as one
// that does not validate. An any has no struct to fill, so the check refuses only on the second decode, and the
// caller gets a 400 validation_failed.
var jsonFormat = huma.Format{
	Marshal: huma.DefaultJSONFormat.Marshal,
	Unmarshal: func(data []byte, v any) error {
		if err := json.Unmarshal(data, v); err != nil {
			return err
		}
		return jsonkeys.Check(data, bodyLocation, v)
	},
}

// openAPIConfig builds the Huma/OpenAPI configuration shared by every Router
// serving this API.
func (s *Server) openAPIConfig() huma.Config {
	responses := make(map[string]*huma.Response, len(responseDescriptions))
	for name, description := range responseDescriptions {
		responses[name] = &huma.Response{
			Description: description,
			Content: map[string]*huma.MediaType{
				"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/ErrorResponse"}},
			},
		}
	}
	declareHeaders(responses["PaymentRequired"], balanceHeaderNames...)
	config := huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI: "3.1.0",
			Info: &huma.Info{
				Title:       "Model Router",
				Version:     "0.2.0",
				Description: specDescription,
			},
			Servers:  []*huma.Server{{URL: "http://localhost:8080"}},
			Security: specSecurity,
			Components: &huma.Components{
				Schemas:         huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer),
				Responses:       responses,
				Headers:         answerHeaders,
				SecuritySchemes: securitySchemes,
			},
			OnAddOperation: []huma.AddOpFunc{shareErrorResponses, apispec.DeprecateParams, valuerule.ApplyToOperation},
		},
		// Huma reads every JSON media type with the format of its suffix, so "json" covers application/foo+json.
		Formats:       map[string]huma.Format{"application/json": jsonFormat, "json": jsonFormat},
		DefaultFormat: "application/json",
		Transformers:  []huma.Transformer{noteRefusals},
	}
	// The generated operations ignore a field they do not know, and a client written
	// against a newer spec sends them.
	config.AllowAdditionalPropertiesByDefault = true
	return config
}

// RouteDeps builds the route-level dependency container from this Server's
// config-wired dependencies and auth middleware. Route files in internal/api/routes
// attach auth and logging middleware from the returned *routes.Deps.
func (s *Server) RouteDeps() *routes.Deps {
	d := &routes.Deps{
		Container:     s.deps(),
		AppAuth:       s.appAuthMiddleware(),
		ManageAuth:    s.manageAuthMiddleware(),
		RequestLog:    apirouting.MiddlewareFunc(func(next http.Handler) http.Handler { return s.withRequestLog(s.mux, next) }),
		NameOperation: nameHumaOperation,
		Sessions:      s.sessionDeps(),
		Simulations:   s.simulationDeps(),
		UsageReport:   usagereport.NewDeps(s.deps(), s.policies, s.usageReportTimeout),
		Health:        s.healthController(),
		CreateGuest:   s.createGuestController(),

		WatchSession:        s.watchSession,
		OpenSocketSession:   s.openSocketSession,
		ListAgentLogs:       s.listAgentLogs,
		StreamAgentLogs:     s.streamAgentLogs,
		GetAgentLog:         s.getAgentLog,
		UploadKnowledgeFile: s.uploadKnowledgeFile,
		ExportData:          s.exportData,
		ImportData:          s.importData,
		ListDataChanges:     s.listDataChanges,
		StreamModality:      s.streamModality,
		DispatchCalls:       s.dispatchCalls,

		RegisterLegacyApp: func(app *apirouting.Router) {
			s.registerPolicies(app)
			s.registerPrices(app)
			s.registerSettings(app)
			s.registerSessionQuery(app)
			s.registerSessionUpdate(app)
			s.registerSessionStop(app)
			s.registerSessionVoice(app)
			s.registerSessionDelete(app)
			s.registerMemories(app)
			s.registerUserPhones(app)
			s.registerSessionTools(app)
			s.registerConfigs(app)
			s.registerServer(app)
			s.registerRouterconfigs(app)
			s.registerVoices(app)
			s.registerCustomModels(app)
			s.registerProviderKeys(app)
			s.registerScheduledTasks(app)
			s.registerKnowledge(app)
			s.registerKnowledgeurls(app)
			s.registerPhone(app)
			s.registerConversations(app)
			s.registerCampaigns(app)
			s.registerCampaignContacts(app)
			s.registerCalls(app)
			s.registerReviews(app)
			s.registerRuns(app)
			s.registerClaimGuest(app)
			s.registerSessions(app)
			s.registerResponses(app)
			s.registerBranches(app)
			s.registerSearch(app)
			s.registerClassify(app)
			s.registerRecordings(app)
			s.registerImages(app)
			s.registerDetection(app)
			s.registerOCR(app)
			s.registerConfigPatch(app)
			s.registerSync(app)
			s.registerAudit(app)
			s.registerConnectors(app)
			s.registerOAuthClients(app)
			s.registerConnectorProviderApps(app)
			s.registerEventDestinations(app)
			s.registerConnections(app)
			s.registerAuthorizations(app)
			s.registerConnectionTools(app)
			s.registerConnectionRecords(app)
			s.registerChannels(app)
			s.registerDLC(app)
			s.registerUserPolicies(app, nil)
			s.registerLimitGrants(app, nil)
			s.registerLimits(app, nil)
			s.registerAccount(app, nil)
		},

		RegisterLegacyActivity: func(act *apirouting.Router) {
			s.registerOrganizationActivity(act)
			s.registerActivity(act)
		},

		RegisterLegacyAdmin: func(admin *apirouting.Router) {
			s.registerManage(admin)
			s.registerPriceLists(admin)
			s.registerSuspensions(admin)
			s.registerManageConnectorProviderApps(admin)
			s.registerManageDLC(admin)
			s.registerManageRollup(admin)
			s.registerUserPolicies(nil, admin)
			s.registerLimitGrants(nil, admin)
			s.registerLimits(nil, admin)
			s.registerAccount(nil, admin)
		},

		Webhooks: routes.WebhookHandlers{
			AnswerPhoneCall:            s.inTokenShard("", s.answerPhoneCall),
			ReceiveCallStatus:          s.inTokenShard("status", s.receiveCallStatus),
			ReceiveCallMachine:         s.inTokenShard("machine report", s.receiveCallMachine),
			ReceiveCallEvent:           s.receiveCallEvent,
			ReceiveTelnyxCall:          s.receiveTelnyxCall,
			ReceiveTelnyxEvent:         s.receiveTelnyxEvent,
			ReceiveTwilioCall:          s.receiveTwilioCall,
			ReceiveTwilioEvent:         s.receiveTwilioEvent,
			ReceiveDLCReport:           s.receiveDLCReport,
			ReceiveMessageEvent:        s.receiveMessageEvent,
			ReceiveChatInbound:         s.receiveChatInbound,
			ReceiveConnectorEvent:      s.receiveConnectorEvent,
			ReceiveProviderAppEvent:    s.receiveProviderAppEvent,
			AnswerProviderAppHandshake: s.answerProviderAppHandshake,
			ReceiveConnectionEvent:     s.receiveConnectionEvent,
			ReceiveChannelMessage:      s.receiveChannelMessage,
		},

		Consent: routes.ConsentHandlers{
			ServeLaunch:         s.serveConnectorLaunch,
			HandOffLaunch:       s.handOffConnectorLaunch,
			FinishConsent:       s.finishConnectorConsent,
			ServeClientMetadata: s.serveConnectorClientMetadata,
		},

		Peers: routes.PeerHandlers{
			DeliverScheduled:  s.deliverScheduledForPeer,
			AnswerChatInbound: s.answerChatInboundForPeer,
			AcceptTask:        s.acceptTaskForPeer,
			AnswerThreadTurn:  s.answerThreadTurnForPeer,
			EndUnanswered:     s.endUnansweredForPeer,
			TellMachine:       s.tellMachineForPeer,
		},
	}
	if s.connectorTransports != nil {
		d.ProxyConnection = s.proxyConnection
	}
	return d
}

// newAPI registers every operation declared in Go on router, and returns the API whose
// OpenAPI document describes them.
func (s *Server) newAPI(router chi.Router) huma.API {
	var mux *chi.Mux
	if m, ok := router.(*chi.Mux); ok {
		mux = m
	}
	humaAPI := humabind.New(humachi.New(router, s.openAPIConfig()), validators...)
	rt := apirouting.New(
		apirouting.WithMux(mux),
		apirouting.WithAPI(humaAPI),
		apirouting.WithPostMount(func(r *apirouting.Router) {
			documentHandWritten(r.HumaAPI())
		}),
	)
	routes.All(rt, s.RouteDeps())
	rt.Mount()
	return humaAPI
}

// deps is what this server's controllers run on.
func (s *Server) deps() deps.Container {
	return deps.New(deps.Options{
		Sessions:  s.sessions,
		Store:     s.store,
		Stream:    s.stream,
		UserTeams: s.userTeams,
		Tasks:     s.tasks,
		Logger:    s.logger,
	})
}

func (s *Server) sessionDeps() sessions.Deps {
	return sessions.NewDeps(s.deps(), s.audioFloor)
}

func (s *Server) simulationDeps() simulations.Deps {
	return simulations.NewDeps(s.deps(), s.simulations)
}

// shareErrorResponses points an operation's error responses at the shared ones, and folds
// Huma's 422 into the 400 its error constructor answers with instead.
func shareErrorResponses(_ *huma.OpenAPI, operation *huma.Operation) {
	if _, ok := operation.Responses["422"]; ok {
		delete(operation.Responses, "422")
		if _, declared := operation.Responses["400"]; !declared {
			operation.Responses["400"] = &huma.Response{}
		}
	}
	// Any operation can fail in a way that is not the caller's.
	if _, ok := operation.Responses["500"]; !ok {
		operation.Responses["500"] = &huma.Response{}
	}
	// Any operation a customer calls can be refused for money. A socket is refused in a frame,
	// after the upgrade.
	_, socket := operation.Responses["101"]
	public := operation.Security != nil && len(operation.Security) == 0
	if _, ok := operation.Responses["402"]; !ok && !socket && !public && !staffOperation(operation) {
		operation.Responses["402"] = &huma.Response{}
	}
	// Whatever can be refused for money can be refused while the spend check is unavailable, and
	// can record work: its answers to a backend say what it cost and what credit is left.
	if _, ok := operation.Responses["402"]; ok {
		if _, declared := operation.Responses["503"]; !declared {
			operation.Responses["503"] = &huma.Response{}
		}
		for code, response := range operation.Responses {
			if strings.HasPrefix(code, "2") && response.Ref == "" {
				declareHeaders(response, append(slices.Clone(costHeaderNames), balanceHeaderNames...)...)
			}
		}
	}
	for code, name := range sharedResponses {
		// A failure the operation describes in words of its own keeps them.
		response, ok := operation.Responses[code]
		if !ok {
			continue
		}
		status, _ := strconv.Atoi(code)
		if response.Description == "" || response.Description == http.StatusText(status) {
			operation.Responses[code] = &huma.Response{Ref: "#/components/responses/" + name}
		}
	}
}

// operationSummary is what the access checks need to know about one operation in the
// spec, whichever half of it declares the operation.
type operationSummary struct {
	method, path string
	// id is the operation's OperationID, as declared.
	id string
	// public is an operation declaring no security at all, reached before there is a
	// caller to classify.
	public bool
	// open is an operation marked x-client-accessible.
	open bool
	// maxBody and bodyTimeout are the operation's MaxBodyBytes and BodyReadTimeout, 0 for one
	// that takes no body.
	maxBody     int64
	bodyTimeout time.Duration
}

// nameHumaOperation names the operation a huma.Register declared for the access line, by its id
// with the first letter upper-cased (pascalCase).
func nameHumaOperation(ctx huma.Context, next func(huma.Context)) {
	nameOperation(ctx.Context(), pascalCase(ctx.Operation().OperationID))
	next(ctx)
}

// specifiedOperations lists every operation document declares.
func specifiedOperations(document *huma.OpenAPI) []operationSummary {
	var operations []operationSummary
	for path, item := range document.Paths {
		for method, operation := range map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodPut: item.Put,
			http.MethodPatch: item.Patch, http.MethodDelete: item.Delete,
		} {
			if operation == nil {
				continue
			}
			open, _ := operation.Extensions[clientAccessibleExtension].(bool)
			operations = append(operations, operationSummary{
				method: method,
				path:   path,
				id:     operation.OperationID,
				public: operation.Security != nil && len(operation.Security) == 0,
				open:   open,

				maxBody:     operation.MaxBodyBytes,
				bodyTimeout: operation.BodyReadTimeout,
			})
		}
	}
	return operations
}

// Spec renders the router's whole OpenAPI document, which is what api/openapi.yaml holds.
func Spec() ([]byte, error) {
	rendered, err := (&Server{}).newAPI(chi.NewRouter()).OpenAPI().Downgrade()
	if err != nil {
		return nil, err
	}
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(rendered))
	// Numbers stay as written rather than turning into floats yaml prints as 1e+08.
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	tidy(document)

	// The docs page of the error codes is made from these two lists.
	sortedEntries := slices.Clone(errcode.Entries)
	slices.SortFunc(sortedEntries, func(a, b errcode.Entry) int {
		// A code that no error response contains has status 0. Sort it last.
		if (a.Status == 0) != (b.Status == 0) {
			return cmp.Compare(b.Status, a.Status)
		}
		return cmp.Or(cmp.Compare(a.Status, b.Status), strings.Compare(a.Code, b.Code))
	})
	codes := make([]any, 0, len(sortedEntries))
	for _, entry := range sortedEntries {
		codeItem := map[string]any{"code": entry.Code, "description": entry.Description}
		if entry.Status != 0 {
			codeItem["status"] = entry.Status
		}
		codes = append(codes, codeItem)
	}
	document["x-error-codes"] = codes
	types := make([]any, 0, len(apierr.ErrorTypeEntries()))
	for _, entry := range apierr.ErrorTypeEntries() {
		types = append(types, map[string]any{"type": string(entry.Type), "status": entry.Status, "code": entry.Code})
	}
	document["x-error-types"] = types

	var out bytes.Buffer
	out.WriteString("# Generated by cmd/openapi from the operations in internal/api. Do not edit.\n")
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// tidy rewrites what Huma rendered into what clients are generated from: a number as a
// number rather than the json.Number yaml would quote, and no additionalProperties: true.
// Huma writes that on every object, and client generators turn it into a catch-all map
// on the type; a schema that means it says so with a schema of its own.
func tidy(value any) any {
	switch value := value.(type) {
	case map[string]any:
		if allowed, ok := value["additionalProperties"].(bool); ok && allowed {
			delete(value, "additionalProperties")
		}
		for key, child := range value {
			value[key] = tidy(child)
		}
	case []any:
		for i, child := range value {
			value[i] = tidy(child)
		}
	case string:
		// Huma writes a base64 string's encoding as the 3.1 contentEncoding, which the
		// downgrade spells base64. OpenAPI 3.0, which clients are generated from, says byte.
		if value == "base64" {
			return "byte"
		}
	case json.Number:
		if integer, err := value.Int64(); err == nil {
			return integer
		}
		float, _ := value.Float64()
		return float
	}
	return value
}
