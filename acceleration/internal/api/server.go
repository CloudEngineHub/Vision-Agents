// Package api serves the router's HTTP surface on a chi router. Operations are declared
// in Go with Huma, and the Go structs are the source of truth: api/openapi.yaml is
// rendered from them by cmd/openapi and never edited by hand.
//
// Every routing path is scoped by modality. The server holds one router per modality it
// serves and looks the right one up per request, so adding a modality is a matter of
// passing another router in.
package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/redis/rueidis"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/userteams"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/concurrency"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/shardroute"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tracing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voices"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// tracer records the spans this package opens around work a route pattern does not say.
var tracer = tracing.Tracer("api")

// clientAccessibleExtension is what the spec marks the few operations an end user's device
// may reach with. Everything else is server-side only. For a Huma operation, the check reads the
// mark from the operation itself, not from a list kept here. So what a generated SDK
// documents and what the server refuses cannot drift apart. For a hand-written route, the
// ServerOnly group in routes/api.go refuses a device. The mark of that route only documents it.
//
// The default is that way round because the two mistakes do not cost the same. An
// operation nobody thought about is refused to a browser, which arrives as a bug report;
// under the old default it was served to one, which arrives as a breach.
const clientAccessibleExtension = humabind.ClientAccessibleExtension

// Options configures a Server. The store and live client are optional; endpoints that
// need them report the dependency as unavailable rather than panicking.
type Options struct {
	// Routers is the router for each modality. A request for a modality without a router gets a
	// 400 not_configured.
	Routers map[routing.Modality]routing.Inspector
	// Pricer is what the providers' rates are read from. Nil is Prices when it is set, else
	// routing.Prices of the routers' configs.
	Pricer pricing.Pricer
	// Prices is the price list in force, read from Store's price tables. With it, /health
	// reports not ready until it is ready, and a price change made through the management API
	// is read back at once. Nil serves the price list operations from Store alone.
	Prices *pricing.Active
	// Billable is every item of work the deployment bills (billable.Items), which the price
	// list's unpriced and a price change's preview are checked against. Empty is the routed
	// providers alone.
	Billable []pricing.Item
	Store    *store.Store
	// Activity counts every request an app makes, by area and client. A deployment without
	// one keeps no activity record.
	Activity *activity.Recorder
	Live     *live.Client
	// Phone serves the telephony paths. Absent when the deployment has no vendors, in
	// which case those paths say so rather than pretending numbers can be bought.
	Phone *phone.Service
	// Sessions runs conversations. Absent when the deployment only inspects routing, in
	// which case the session paths report that there are none rather than 500ing.
	Sessions *session.Manager
	// Directory says which node of this deployment is running which session, so a request
	// or events socket only that node can answer is carried to it rather than answered with
	// a 404. Absent when there is no Redis to keep it in, or no address this node's peers
	// reach it at.
	Directory *node.Directory
	// ShardRouting is which shard a hook's work is done in, the same on every router. A hook
	// meant for another shard than the Directory's is handed to a node there. The zero Map, or
	// no Directory, keeps every hook where it lands.
	ShardRouting shardmap.Map
	// Shards names every shard of the deployment, this one's included: the regions a read of
	// rows one shard keeps may ask for. Empty is this shard alone.
	Shards []string
	// Workers is the deployment's dispatch workers, wherever they are connected: told what
	// the ones here host, and how a running session's text reaches one elsewhere. Absent
	// when the Directory or the Relay is.
	Workers *node.Workers
	// Streams serves the per-modality sockets, for callers running their own pipeline.
	// Absent when the deployment routes nothing itself.
	Streams *Streams
	// AudioFloor is the router's chorus-asr server, which an agent's floor control opts in to.
	// Absent, such a floor control is refused. Present, a floor control's max_wait_ms is
	// checked against what the server publishes.
	AudioFloor *audiofloor.Client
	// Stream resolves which Stream app, and which credential, the router acts in for each
	// customer: tokens, guests and the transcripts read back. Absent when the deployment
	// has no Stream app at all, in which case those paths say so.
	Stream *streamapp.Clients
	// UserTeams reads the teams of end users. When it is nil, the server builds one from Store and Stream.
	UserTeams *userteams.Resolver
	// Simulations puts an agent through a conversation somebody wrote down and rules on
	// how it went. Absent without sessions or model routing, in which case a simulation
	// can be written down but not run.
	Simulations *simulation.Runner
	// Channels answers what arrives on the app's WhatsApp, text and iMessage lines. Absent
	// without a database, sessions or a key encryption key, in which case a line cannot be
	// connected and nothing is delivered.
	Channels *channels.Service
	// DLC reviews and registers the app's 10DLC use cases. Absent without a database, in
	// which case the 10DLC paths say so.
	DLC *dlc.Service
	// Gate is what the sandbox and opt-out paths read. Nil enforces nothing.
	Gate *dlc.Gate
	// ManageKeys holds the HS256 signing keys (kid -> secret) for Management API JWTs.
	// Empty turns off /v1/manage/*: every management operation answers 400 not_configured.
	ManageKeys auth.KeySet
	// SigningKeys are the proxy's HS256 keys (ROUTER_AUTH_SIGNING_KEYS). In proxy mode they check the
	// hook token that names a forwarded hook's app.
	SigningKeys auth.KeySet
	// ManageAuth optionally overrides the Management API authenticator built from ManageKeys.
	ManageAuth auth.ManageAuthenticator
	// Documents reads the files a person sends with a question (createResponse files). Nil
	// refuses them as a feature this deployment does not offer.
	Documents *extract.Extractor
	// Knowledge fills the bases a config's knowledge_namespace has an agent read from, each
	// call recorded for the customer and key that asked. Absent when the deployment has no
	// knowledge provider, in which case there is nothing to fill and the path says so.
	Knowledge *metered.Knowledge
	// KnowledgeLimits bound how much larger a posted document's passages can be than the
	// document, as the router's settings name them.
	KnowledgeLimits ingest.Limits
	// KnowledgeURLs keeps those bases filled from pages published elsewhere. Absent
	// without a database or without something that can read a page, in which case the url
	// paths say so rather than accepting a subscription nothing would honour.
	KnowledgeURLs *urls.Service
	// KnowledgeFiles takes files uploaded to those bases and reads them in the background.
	// Absent, an upload is refused as not configured.
	KnowledgeFiles *files.Service
	// Voices holds the voices customers brought with them. Absent when the deployment has
	// no object storage, in which case there is nowhere to keep a recording and the voice
	// paths say so.
	Voices *voices.Service
	// VoiceLibrary reads the voices the speech providers themselves offer. Absent when no
	// provider that publishes one has a key here, in which case the library path says so
	// rather than answering with an empty catalogue.
	VoiceLibrary *voices.Catalogue
	// Dispatch holds the workers waiting to answer inbound calls. Absent when nothing is
	// meant to answer a phone, in which case the dispatch socket says so rather than
	// accepting a worker whose calls would never arrive.
	Dispatch *dispatch.Pool
	// HookSecret is the deployment app's secret, which signs the events Stream sends to
	// the hooks. Without it the hooks refuse every request, because an unsigned hook is
	// anyone who found the URL.
	HookSecret string
	// TelnyxPublicKey checks that a call webhook came from Telnyx (TELNYX_PUBLIC_KEY).
	// Without it the Telnyx call webhook answers nothing, since anyone could ask it for a
	// number's trunk credentials.
	TelnyxPublicKey ed25519.PublicKey
	// ChatInboundKeys check that a message at the Stream Chat delivery endpoint came from Stream
	// (ROUTER_CHAT_INBOUND_KEYS). Without a key, that endpoint answers 400 not_configured.
	ChatInboundKeys []ed25519.PublicKey
	// TwilioAuthToken checks that a webhook came from Twilio (TWILIO_WEBHOOK_AUTH_TOKEN).
	// Without it no Twilio webhook is believed.
	TwilioAuthToken string
	// TwilioAccountSID is the Twilio account this router's Twilio numbers are under
	// (TWILIO_ACCOUNT_SID). A call webhook naming any other is hung up.
	TwilioAccountSID string
	// TelnyxConnectionID is the TeXML application this router's Telnyx numbers are on
	// (TELNYX_CONNECTION_ID). A call webhook for any other is hung up.
	TelnyxConnectionID string
	// CORSOrigins are the browser origins allowed to call this API directly, which is
	// what a dashboard talking to the router without a proxy in between needs. Empty
	// means no browser may, which is right for a deployment only servers reach.
	CORSOrigins []string
	// Secrets seals the credentials this API is given to keep: a channel's provider tokens.
	// Absent when the deployment has no key encryption key, in which case the paths that
	// would store one say so rather than holding it in the clear.
	Secrets *auth.Sealer
	// PrivateModelEndpoints lets a customer's model sit on a private address or plain http,
	// which only a router no other tenant shares should allow.
	PrivateModelEndpoints bool
	// PublicURL is where this process is reachable, which connector OAuth callbacks need.
	PublicURL string
	// CallbackURL is the public address of this region's routers only, which telephony vendors call
	// back on, with no trailing slash. Empty means PublicURL, and then no request is refused with
	// wrong_region.
	CallbackURL string
	// DashboardURL is where a finished connector consent sends the browser when no return_url
	// was given, and the page a consent is launched from.
	DashboardURL string
	// AuthMode is how this deployment decided that, which a handler needs when the mode
	// itself is the answer: moving a customer's data is refused outright in noauth,
	// where the tenant is a header rather than something anybody proved. Empty means
	// noauth, matching Auth being absent.
	AuthMode auth.Mode
	// Permissions decides what an end user's device may call (ROUTER_PERMISSIONS_MODE).
	Permissions *permission.Checker
	// DataRetention is how long a customer moving away has to finish, which is how long
	// their changes are recorded for.
	DataRetention time.Duration
	// Auth decides who a request is from. Absent means noauth, which reads the customer
	// header and takes every caller for that customer's own backend. That is the right
	// default for a server built in code rather than from configuration — a test, or a
	// deployment embedding this package — because there the absence is deliberate, where
	// an unset environment variable is somebody who has not thought about it yet and
	// gets api_key instead.
	Auth auth.Authenticator
	// Quota caps what one end user may spend in a day. Absent means nothing is capped,
	// which is right for a deployment with no Redis to count in and for one whose callers
	// are all backends the customer runs.
	Quota *quota.Limiter
	// Policies holds each organization's and app's budget, data policy and prompt
	// injection setting. Absent without a database, in which case the policy paths say so.
	Policies *policy.Enforcer
	// Connectors holds the adapters connectors are built from. A custom connector may only
	// name a scheme registered here, so with none registered every custom one is refused.
	Connectors core.Registry
	// ConnectorSecrets is the keyring connector consents and credentials are sealed under.
	// Absent when connectors are off, in which case no consent can be started.
	ConnectorSecrets *auth.Sealer
	// ConnectorDataKeys opens connector credentials and OAuth client secrets sealed under an
	// app's data key, and seals new OAuth client secrets under it when its sealing is on. It is
	// nil when no KMS key wraps data keys.
	ConnectorDataKeys *appkeys.Keys
	// ConnectorResolver is the one door to a connection's credential. The events endpoint
	// revokes through it when a provider says a grant ended. Absent when connectors are off,
	// in which case the endpoint takes no events.
	ConnectorResolver core.Resolver
	// ConnectorTransports builds each connection's outbound client over ConnectorResolver.
	// The validate endpoint lists a connection's tools through it. Absent when connectors are
	// off, in which case no connection can be validated.
	ConnectorTransports *core.Transports
	// ConnectorLimiter holds a connection's direct calls after its provider answered 429, until
	// the Retry-After it asked for (core.Limiter). Absent, which it is with connectors off or
	// without Redis, nothing is held and the provider limits alone.
	ConnectorLimiter *core.Limiter
	// ProxyCallsPerMinute caps one customer's direct calls to one connector in a minute,
	// counted by ConnectorLimiter (config connectors.proxy_calls_per_minute). 0 caps nothing,
	// and so does an absent ConnectorLimiter.
	ProxyCallsPerMinute int64
	// RunsPerApp caps one app's headless runs in flight, counted in Live's Redis across every
	// router (config runs.concurrent_per_app). 0 caps nothing, and neither does an absent Live.
	RunsPerApp int64
	// ImageHTTP fetches the images a run is handed by URL. Absent reaches only public hosts.
	ImageHTTP *http.Client
	// CallbackHTTP posts a finished recording to its callback. Absent is egress.NewClient,
	// which reaches only public https addresses; tests pass one that reaches their receiver.
	CallbackHTTP *http.Client
	// ConnectorEventSecrets finds the secret a connector's events are verified with
	// (ConnectorEventSecrets reads the operator's from the environment). Absent, the
	// endpoint takes no events.
	ConnectorEventSecrets EventSecretLookup
	// ChannelBridge takes the messages a verified provider event carries
	// (internal/channelbridge). Absent, they are logged and dropped.
	ChannelBridge ChannelBridge
	// EventForwarder forwards a provider app's verified deliveries to the customer's event
	// destinations, and serves the endpoints that manage them (internal/eventforward). Absent,
	// nothing is forwarded and the destination endpoints say forwarding is not enabled.
	EventForwarder *eventforward.Forwarder
	// MCPEvents subscribes connector bindings to their connection's MCP events and answers
	// the deliveries (internal/mcpevents). Absent, which it is with connectors off, a validate
	// subscribes to nothing and the deliveries route answers 410.
	MCPEvents *mcpevents.Service
	// Episodes closes the episodes of a call when the call.session_ended hook says it ended,
	// and summarizes them (internal/omnichannel, T55). Absent, a call's episodes stay in
	// progress, as before T55.
	Episodes *omnichannel.Closer
	// SlackApps creates, updates and deletes the Slack app the router keeps for a customer
	// (managed, T54). Absent, the provider app paths say connectors are not enabled.
	SlackApps *slackapps.Client
	// OperatorProviderApps finds this deployment's own provider app for a built-in connector
	// (ConnectorOperatorApps reads it from the environment), which Stream staff make one
	// customer's. Absent, the staff paths say it is not configured.
	OperatorProviderApps OperatorAppLookup
	// OperatorClientOffered reports whether this deployment offers its own OAuth client to every
	// app by default for a built-in connector (ConnectorOperatorClientOffered reads it from the
	// environment). Connector reads filter client.registration with this check alone, so
	// client.registration reflects only the deployment-wide default and omits per-app operator
	// records that Stream staff stored with setOperatorProviderApp. Callers read those per-app
	// records from GET /v1/agents/connectors/{id}/oauth-client instead. If OperatorClientOffered
	// is nil, connector reads omit operator from client.registration.
	OperatorClientOffered OperatorClientOffered
	// TrustedProxies are the ranges this deployment's own proxies sit in, and they decide
	// how much of X-Forwarded-For is believed when working out who a request is from.
	// Empty means none of it is, and the connection's own address is used.
	TrustedProxies []netip.Prefix
	// Release is the version this binary was built from, logged on every access line as
	// build_version. Empty, which a local build is, logs none.
	Release string
	// Tasks publishes, inspects, and cancels durable background tasks (Stream Chat inbound
	// events, post-call hooks, episode cards, controller tasks). Nil falls back to legacy
	// inline/SQL paths in unit tests that do not supply a task manager. NewServer wraps it
	// (setTasks), so a task published with tasks.InShards is queued by a router of
	// its shard.
	Tasks tasks.Manager
	// TaskReceiver accepts the tasks that routers of other shards send to this one
	// (/internal/tasks/enqueue and /internal/events/dispatch). Without it, this router
	// answers them 503.
	TaskReceiver *shardroute.Receiver
	Logger       *slog.Logger
	// TurnLogger logs one session.TurnLine per turn on direct modality sockets (/v1/llm/stream,
	// /v1/sts/stream), sharing the logger session.Manager writes managed turns to. Nil logs none.
	TurnLogger *slog.Logger
}

// Server serves the router's HTTP API.
type Server struct {
	// mux is what Handler built, which a middleware asks for the pattern of a path.
	mux                *chi.Mux
	routers            map[routing.Modality]routing.Inspector
	pricer             pricing.Pricer
	prices             *pricing.Active
	billable           []pricing.Item
	store              *store.Store
	activity           *activity.Recorder
	live               *live.Client
	phone              *phone.Service
	sessions           *session.Manager
	directory          *node.Directory
	shards             shardmap.Map
	shardNames         []string
	workers            *node.Workers
	forwarder          *node.Forwarder
	peerCredentials    [][]byte // what a peer may present: one credential per key of the keyring
	streams            *Streams
	audioFloor         *audiofloor.Client // nil without a chorus-asr server
	stream             *streamapp.Clients
	hookSecret         string
	telnyxPublicKey    ed25519.PublicKey
	chatInboundKeys    []ed25519.PublicKey
	twilioAuthToken    string
	twilioAlertSids    rueidis.Client // nil without Redis: every copy of an alert is counted
	callSids           rueidis.Client // nil without Redis: every Twilio or Telnyx call is hung up
	twilioAccountSID   string
	telnyxConnectionID string
	simulations        *simulation.Runner
	knowledge          *metered.Knowledge
	knowledgeLimits    ingest.Limits
	pages              *urls.Service
	knowledgeFiles     *files.Service
	voices             *voices.Service
	library            *voices.Catalogue
	dispatch           *dispatch.Pool
	secrets            *auth.Sealer
	// callbackURL is options.CallbackURL, empty when this region has no URL of its own.
	// refusedAtForeignEdge sends a caller here too.
	callbackURL string
	// dataKeys seals new provider keys, custom model keys and channel line credentials under the
	// app's data key when its sealing is on. It is options.ConnectorDataKeys, and nil when no KMS key wraps data keys.
	dataKeys         *appkeys.Keys
	privateModels    bool
	corsOrigins      []string
	publicURL        string
	dashboardURL     string
	channels         *channels.Service
	dlc              *dlc.Service
	gate             *dlc.Gate
	manageAuth       auth.ManageAuthenticator
	authenticator    auth.Authenticator
	authMode         auth.Mode
	signingKeys      auth.KeySet
	permissions      *permission.Checker
	dataRetention    time.Duration
	exportWritesWait time.Duration
	exportLineWait   time.Duration
	importLineWait   time.Duration
	forwardTimeout   time.Duration
	exportWait       time.Duration
	forcedDeleteWait time.Duration
	revokeTimeout    time.Duration
	askTimeout       time.Duration
	// usageReportTimeout is how long a usage report waits for the usage service. Field so a test
	// need not wait out the real time.
	usageReportTimeout time.Duration
	// healthcheckEvery is how often a session socket that asked for healthchecks is sent one.
	// Field so a test need not wait out the real interval.
	healthcheckEvery time.Duration
	quota            *quota.Limiter
	policies         *policy.Enforcer
	connectors       core.Registry
	// exporting holds the customers with an export running on this router, one each, and
	// exports a place for each export running on it, of maxExports.
	exporting sync.Map
	exports   chan struct{}
	// importing and imports are the same for imports, of maxImports.
	importing sync.Map
	imports   chan struct{}
	// healthLogs throttles the line a dependency that did not answer the health check logs:
	// every probe asks.
	healthLogs quota.Throttle
	// forkRecallLogs throttles the line a reopened fork whose parent's turns cannot be read
	// logs, to once a minute per app.
	forkRecallLogs quota.Throttle
	// channelTypeLogs throttles the warning of a channel type no agent can be held in to once an
	// hour per app and type; the lines between are debug.
	channelTypeLogs quota.Throttle
	// shardLogs throttles the lines that work meant for another shard logs, done here or refused,
	// to once a minute per shard and work, and the line of a policy that could not be read to once a
	// minute per app. Placement by a number's country or a user's last shard names another shard for
	// every such call or message, and no router reaches its nodes.
	shardLogs quota.Throttle
	// hookTokenLogs throttles the line a hook whose token was refused logs, to once a minute per
	// route. The key is the route, never the token's key id, which a caller picks.
	hookTokenLogs quota.Throttle
	// restoreLogs throttles the line a backend's session logs when its config cannot be read to
	// give back what a device's check took out, to once a minute per app.
	restoreLogs quota.Throttle
	// chatWriterLogs throttles the two warnings that chatWriterKind logs when it cannot read a writer's kind,
	// to once a minute per app and read. Every message of a channel asks again while the store or Chat is down.
	chatWriterLogs quota.Throttle
	// eventsURLLogs throttles the line a GET of an OAuth client logs when the connector cannot be read
	// to give the events URL, to once a minute per app. Every GET of a record with a provider app
	// reads it again while the store is down.
	eventsURLLogs quota.Throttle
	// connectorSecrets seals consent attempts; credentials stores what a consent got. Both
	// are nil when connectors are off.
	connectorSecrets *auth.Sealer
	credentials      core.CredentialStore
	// connectorDataKeys seals the apps' own OAuth client and signing secrets under the app's
	// data key, and opens them. It is nil when no KMS key wraps data keys.
	connectorDataKeys *appkeys.Keys
	// connectorResolver, eventSecrets and channelBridge serve the connector events endpoint.
	connectorResolver core.Resolver
	eventSecrets      EventSecretLookup
	channelBridge     ChannelBridge
	eventForwarder    *eventforward.Forwarder
	connectorEvents   publish.Enqueuer[eventforward.Event]
	// kickScheduler wakes the scheduled-task worker after a task changes, so
	// a task due now is claimed now rather than at the worker's next look.
	// Set by the process wiring (SetSchedulerKick); nil where no worker runs.
	kickScheduler func()
	tasks         tasks.Manager
	taskReceiver  *shardroute.Receiver
	asyncSettled  asyncTTLMap // answer markers of queued deliveries, used when s.live is nil (single node, tests)
	asyncHeard    asyncTTLMap // cached speech-to-text transcripts of queued deliveries, used when s.live is nil
	mcpEvents     *mcpevents.Service
	// episodes ends a call's episodes on call.session_ended.
	episodes *omnichannel.Closer
	// chatCards opens the episodes of the app chat and writes their cards (chatEpisode); nil
	// without a store or Stream clients.
	chatCards *omnichannel.Cards
	// chatCardsWriting counts the chat cards being written off a hook's request
	// (ChatCardsRunning).
	chatCardsWriting atomic.Int32
	// owing is what each running session still owes an app chat's channel (retire).
	owing owedReplies
	// readCallStats and callStatsWaits are how an ended phone call's sites are read from
	// Stream, and how long to wait before each read. Tests replace both.
	readCallStats  readCallStats
	callStatsWaits []time.Duration
	// slackApps and operatorApps serve the provider app paths.
	slackApps       *slackapps.Client
	operatorApps    OperatorAppLookup
	operatorClients OperatorClientOffered
	trusted         []netip.Prefix

	// connectorTransports is what the validate endpoint reaches a connection's tools through.
	connectorTransports *core.Transports
	// connectorLimiter holds the proxy's calls after a provider's 429; nil holds none.
	connectorLimiter *core.Limiter
	// proxyCallsPerMinute caps one customer's direct calls to one connector; 0 caps nothing.
	proxyCallsPerMinute int64
	// runSlots counts each app's runs in flight against runsPerApp; nil counts none.
	runSlots   *concurrency.Slots
	runsPerApp int64
	// newGuests counts the guests each address mints in an app (guestsPerAddress); nil counts
	// none.
	newGuests *core.Limiter
	// imageHTTP fetches the images a run is handed by URL.
	imageHTTP *http.Client
	// documents reads the files sent with a question.
	documents *extract.Extractor
	// callbackHTTP posts a finished recording to its callback.
	callbackHTTP *http.Client
	// scheduledPoll is how often a delivery waiting on the holding session looks again: a call
	// ending, a peer's directory entry lapsing (a Redis round trip). A reply finishing, or a
	// person's reply a follow-up waits out, is looked for every replyPoll.
	scheduledPoll time.Duration
	// scheduledPeerWait is how long a delivery keeps looking at the directory for a node that did
	// not take it to let go of the session, before it fails as the node unreachable.
	scheduledPeerWait time.Duration
	// replyPoll is how often a delivery reading back a follow-up's reply looks at it again. A
	// look reads the conversation held in memory (conversation.Conversation.FollowUpReply,
	// Session.FollowUp: a lock and a map), so it costs next to nothing; at scheduledPoll a reply
	// that finished just after a look waited up to 2 s to leave, and every thread task took 2 s
	// at least. 100 ms is not a delay a person waiting for a text notices.
	replyPoll time.Duration
	// replyWindow bounds reading an answer for a channel (scheduledReplyWindow); phoneWindow is how
	// long a ring is waited out (scheduledPhoneWindow), and callLimit how long a call a task placed
	// may last (scheduledCallLimit). Each router holds its own, so a test that shortens them on its
	// router changes no other suite's: the suites run in parallel in one process.
	replyWindow time.Duration
	phoneWindow time.Duration
	callLimit   time.Duration
	// resumedAt is the clock a resume counts a task's next run from. A test sets it to resume inside
	// an hour the wall clock is not in.
	resumedAt func() time.Time

	// operations are those of the spec by "METHOD path", for forwardedBody.
	operations map[string]operationSummary
	// handOpNames maps "METHOD pattern" -> operation_type for hand-written chi routes so
	// access logs still carry operation_type when auth rejects a request before the handler runs.
	handOpNames map[string]string
	upgrader    websocket.Upgrader
	popularity  *popularity
	userTeams   *userteams.Resolver
	logger      *slog.Logger
	turnLogger  *slog.Logger
	// release is Options.Release.
	release string

	// draining is closed when the process stops taking work, which sends its dispatch
	// workers to another one.
	draining  chan struct{}
	drainOnce sync.Once

	// stopBackground ends the work the server runs for as long as it lives, the relay's
	// subscriptions and the expiry of its watchers, and background is that work, which Close
	// waits for.
	stopBackground context.CancelFunc
	background     sync.WaitGroup
}

// Option adjusts the options a server is built from. It exists for the settings a
// deployment supplies as code rather than as configuration, which cannot be written in the
// struct a configuration file is decoded into.
type Option func(*Options)

// WithAuthenticator supplies an authenticator of the deployment's own, which is the whole
// of auth.Custom: the mode names an answer this module does not have, and this is where
// the answer arrives. Anything satisfying auth.Authenticator will do, and auth.Func makes
// one out of a function.
//
// It overrides whatever ROUTER_AUTH_MODE asked for, because a deployment that compiled an
// authenticator in meant it.
func WithAuthenticator(authenticator auth.Authenticator) Option {
	return func(options *Options) { options.Auth = authenticator }
}

// NewServer wires the handlers.
func NewServer(options Options, with ...Option) (*Server, error) {
	for _, option := range with {
		option(&options)
	}
	// A missing checker stops the router at start. Without this check the router would fail on a device's first request.
	if options.Permissions == nil {
		return nil, errors.New("api: a permission checker is required")
	}
	if len(options.Routers) == 0 {
		return nil, errors.New("api: at least one router is required")
	}
	// In proxy mode the signing keys also check the hook token, so a router without them would
	// answer every forwarded hook with a 401 and say nothing about the cause.
	if options.AuthMode == auth.Proxy && options.SigningKeys.Empty() {
		return nil, errors.New("api: proxy mode requires signing keys")
	}
	// The events route queues a verified delivery on the forwarder. A nil *Forwarder in the
	// interface would not be a nil interface.
	var connectorEvents publish.Enqueuer[eventforward.Event]
	if options.EventForwarder != nil {
		connectorEvents = options.EventForwarder
	}
	for modality, router := range options.Routers {
		if router == nil {
			return nil, errors.New("api: router for " + string(modality) + " is nil")
		}
	}

	authenticator := options.Auth
	if authenticator == nil {
		// A deployment that names no mode in code is a local/test one, running noauth.
		var err error
		if authenticator, err = auth.New(auth.Options{Mode: auth.NoAuth, Development: true}); err != nil {
			return nil, err
		}
	}
	manageAuth := options.ManageAuth
	if manageAuth == nil {
		manageAuth = auth.NewManage(options.ManageKeys)
	}

	authMode := options.AuthMode
	if authMode == "" {
		authMode = auth.NoAuth
	}
	// A deployment that names no window still records changes for somebody moving, for
	// as long as the settings say by default.
	retention := options.DataRetention
	if retention <= 0 {
		retention = 7 * 24 * time.Hour
	}

	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	pricer := options.Pricer
	if pricer == nil && options.Prices != nil {
		pricer = options.Prices
	}
	if pricer == nil {
		capabilities := routing.Config{}
		for modality, router := range options.Routers {
			capabilities[modality] = router.Config()
		}
		list, err := routing.Prices(capabilities, logger)
		if err != nil {
			return nil, err
		}
		pricer = list
	}
	if options.UserTeams == nil {
		options.UserTeams = userteams.NewResolver(options.Store, options.Stream, logger)
	}
	server := &Server{
		routers:            options.Routers,
		pricer:             pricer,
		prices:             options.Prices,
		billable:           options.Billable,
		store:              options.Store,
		activity:           options.Activity,
		live:               options.Live,
		phone:              options.Phone,
		sessions:           options.Sessions,
		directory:          options.Directory,
		shards:             options.ShardRouting,
		shardNames:         options.Shards,
		workers:            options.Workers,
		streams:            options.Streams,
		audioFloor:         options.AudioFloor,
		stream:             options.Stream,
		hookSecret:         options.HookSecret,
		telnyxPublicKey:    options.TelnyxPublicKey,
		chatInboundKeys:    options.ChatInboundKeys,
		twilioAuthToken:    options.TwilioAuthToken,
		twilioAccountSID:   options.TwilioAccountSID,
		telnyxConnectionID: options.TelnyxConnectionID,
		simulations:        options.Simulations,
		knowledge:          options.Knowledge,
		knowledgeLimits:    options.KnowledgeLimits,
		pages:              options.KnowledgeURLs,
		knowledgeFiles:     options.KnowledgeFiles,
		voices:             options.Voices,
		library:            options.VoiceLibrary,
		dispatch:           options.Dispatch,
		secrets:            options.Secrets,
		dataKeys:           options.ConnectorDataKeys,
		privateModels:      options.PrivateModelEndpoints,
		corsOrigins:        options.CORSOrigins,
		publicURL:          options.PublicURL,
		callbackURL:        options.CallbackURL,
		dashboardURL:       options.DashboardURL,
		authenticator:      authenticator,
		authMode:           authMode,
		signingKeys:        options.SigningKeys,
		permissions:        options.Permissions,
		dataRetention:      retention,
		exportWritesWait:   exportWritesWait,
		exportLineWait:     exportLineWait,
		importLineWait:     importLineWait,
		forwardTimeout:     forwardTimeout,
		exportWait:         exportWait,
		forcedDeleteWait:   forcedDeleteWait,
		revokeTimeout:      revokeTimeout,
		askTimeout:         askTimeout,
		usageReportTimeout: usagereport.DefaultReportTimeout,
		healthcheckEvery:   healthcheckEvery,
		exports:            make(chan struct{}, maxExports),
		imports:            make(chan struct{}, maxImports),
		scheduledPoll:      2 * time.Second,
		scheduledPeerWait:  30 * time.Second,
		replyPoll:          100 * time.Millisecond,
		replyWindow:        scheduledReplyWindow,
		phoneWindow:        scheduledPhoneWindow,
		callLimit:          scheduledCallLimit,
		resumedAt:          time.Now,
		quota:              options.Quota,
		policies:           options.Policies,
		connectors:         options.Connectors,
		connectorResolver:  options.ConnectorResolver,
		eventSecrets:       options.ConnectorEventSecrets,
		channelBridge:      options.ChannelBridge,
		eventForwarder:     options.EventForwarder,
		taskReceiver:       options.TaskReceiver,
		connectorEvents:    connectorEvents,
		mcpEvents:          options.MCPEvents,
		episodes:           options.Episodes,
		readCallStats:      streamCallStats,
		callStatsWaits:     slices.Clone(defaultCallStatsWaits),
		slackApps:          options.SlackApps,
		operatorApps:       options.OperatorProviderApps,
		operatorClients:    options.OperatorClientOffered,
		trusted:            options.TrustedProxies,
		upgrader:           newUpgrader(authMode),
		channels:           options.Channels,
		dlc:                options.DLC,
		gate:               options.Gate,
		manageAuth:         manageAuth,
		popularity:         newPopularity(options.Store, logger),
		userTeams:          options.UserTeams,
		logger:             logger,
		turnLogger:         options.TurnLogger,
		release:            options.Release,
		draining:           make(chan struct{}),
	}
	if options.Store != nil && options.ConnectorSecrets != nil {
		credentials, err := pgsealed.New(options.Store, options.ConnectorSecrets, pgsealed.WithDataKeys(options.ConnectorDataKeys))
		if err != nil {
			return nil, err
		}
		server.connectorSecrets, server.credentials = options.ConnectorSecrets, credentials
		server.connectorDataKeys = options.ConnectorDataKeys
	}
	server.connectorTransports = options.ConnectorTransports
	server.connectorLimiter = options.ConnectorLimiter
	server.proxyCallsPerMinute = options.ProxyCallsPerMinute
	if options.Live != nil {
		server.runSlots, server.runsPerApp = concurrency.New(options.Live.Redis(), nil), options.RunsPerApp
		server.newGuests = core.NewLimiter(options.Live.Redis(), nil)
		server.twilioAlertSids = options.Live.Redis()
		server.callSids = options.Live.Redis()
	}
	server.imageHTTP = options.ImageHTTP
	server.documents = options.Documents
	if server.imageHTTP == nil {
		// No proxy, which would dial on the client's behalf where the check cannot see.
		// A host may take as long to begin its answer as the longest fetch may take in all. The
		// TLS limit and the idle limits are http.DefaultTransport's.
		server.imageHTTP = &http.Client{Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            egress.DialPublic,
			TLSHandshakeTimeout:    10 * time.Second,
			ResponseHeaderTimeout:  inlineDeadline,
			MaxResponseHeaderBytes: egress.MaxResponseHeaderBytes,
			MaxIdleConns:           100,
			IdleConnTimeout:        90 * time.Second,
		}}
	}
	server.callbackHTTP = options.CallbackHTTP
	if server.callbackHTTP == nil {
		// The URL is the caller's, so the post may reach only a public address, checked at
		// each dial and redirect.
		server.callbackHTTP = egress.NewClient(callbackTimeout, nil)
	}
	if server.channelBridge == nil {
		server.channelBridge = droppingBridge{logger: logger}
	}
	if cards, err := omnichannel.New(omnichannel.Options{Store: options.Store, Stream: options.Stream}); err == nil {
		server.chatCards = cards
	}

	// Background work outlives every request, so it is held against the server rather
	// than against a context a handler brought with it. Close is what ends it.
	_, stopBackground := context.WithCancel(context.Background())
	server.stopBackground = stopBackground
	if options.Directory != nil {
		var credential []byte
		if options.Secrets == nil {
			// Peers prove they are this deployment's nodes with a credential the keyring
			// derives, so without one no node can be let in and none of this node's
			// requests is answered by another.
			logger.Warn("peers cannot forward to or from this node without a key encryption key",
				"setting", "ROUTER_DEV_KEK (local), or ROUTER_AUTH_KEK_V1_WRAPPED with ROUTER_AUTH_KMS_KEY (hosted)")
		} else {
			credential, server.peerCredentials = options.Secrets.Derive(node.CredentialPurpose)
		}
		server.forwarder = node.NewForwarder(logger, credential)
		if options.Store != nil && options.ShardRouting.Enabled() {
			options.Directory.KeepWithin(server.workerShards)
		}
	}
	server.setTasks(options.Tasks)
	if server.phone != nil {
		server.phone.OnUnanswered(server.endUnanswered)
		server.phone.OnMachine(server.tellMachine)
	}
	return server, nil
}

// SetSchedulerKick hands the server the scheduled-task worker's wake-up, so
// a task created, changed or run by hand is claimed without waiting for the
// worker's next look at the store, and so is one the agent's scheduling tools
// make or change.
func (s *Server) SetSchedulerKick(kick func()) {
	s.kickScheduler = kick
	if s.sessions != nil {
		s.sessions.SetSchedulerKick(kick)
	}
}

// kickScheduled wakes the scheduled-task worker, when this process runs one.
func (s *Server) kickScheduled() {
	if s.kickScheduler != nil {
		s.kickScheduler()
	}
}

// Drain sends every dispatch worker connected here to reconnect, which lands it on whichever
// process is taking work now. A worker told the socket is going away reconnects; one told it
// closed normally stops waiting for work at all.
func (s *Server) Drain() {
	s.drainOnce.Do(func() { close(s.draining) })
}

// Close ends the work the server runs in the background, the relay's subscriptions among it,
// and waits for it until ctx is done, returning ctx's error if it had not ended by then. A
// watcher on another node is not served once it is called, so it comes after the HTTP
// servers have stopped.
func (s *Server) Close(ctx context.Context) error {
	s.stopBackground()
	ended := make(chan struct{})
	go func() {
		s.background.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// methodNotAllowed is the answer to a method a route does not serve.
func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeError(w, newAPIError(ErrorTypeMethodNotAllowed, fmt.Sprintf("the method %q is not allowed on this route", quote.Value(r.Method))))
}

// NewRouter creates a *routing.Router configured with this Server's OpenAPI
// schema, validators, 404/405 handlers, operation naming, and post-mount hooks.
// Callers (such as cmd/router) mount route groups from internal/api/routes onto
// it and call router.Bind(srv, server.WrapHTTP(router), ...) to attach it to an
// *http.Server.
func (s *Server) NewRouter() *apirouting.Router {
	mux := chi.NewRouter()
	s.mux = mux

	notFoundHandler := s.withRequestLog(mux, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, notFound("the route does not exist"))
	}))
	methodNotAllowedHandler := s.withRequestLog(mux, http.HandlerFunc(methodNotAllowed))
	forwardNotFound := s.wrapAppHTTP(false, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, notFound("the route does not exist"))
	}))
	forwardMethodNotAllowed := s.wrapAppHTTP(false, http.HandlerFunc(methodNotAllowed))

	return apirouting.New(
		apirouting.WithMux(mux),
		apirouting.WithOpenAPI(s.openAPIConfig(), validators...),
		apirouting.WithOperationNamer(nameOperation),
		apirouting.WithNotFound(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := sessionInPath(r.URL.Path); ok && s.directory != nil {
				forwardNotFound.ServeHTTP(w, r)
				return
			}
			notFoundHandler.ServeHTTP(w, r)
		}),
		apirouting.WithMethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := sessionInPath(r.URL.Path); ok && s.directory != nil {
				forwardMethodNotAllowed.ServeHTTP(w, r)
				return
			}
			methodNotAllowedHandler.ServeHTTP(w, r)
		}),
		apirouting.WithPostMount(func(r *apirouting.Router) {
			s.handOpNames = r.OperationNames()
			if humaAPI := r.HumaAPI(); humaAPI != nil {
				documentHandWritten(humaAPI)
				s.operations = map[string]operationSummary{}
				for _, operation := range specifiedOperations(humaAPI.OpenAPI()) {
					s.operations[operation.method+" "+operation.path] = operation
				}
			}
		}),
	)
}

// WrapHTTP returns the server-level HTTP middleware chain (CORS, timing,
// metrics, tracing, request ID, Sentry, and peer transport auth) for router.
func (s *Server) WrapHTTP(router *apirouting.Router) func(http.Handler) http.Handler {
	return func(handler http.Handler) http.Handler {
		mux := router.Mux()
		served := withSentry(mux, withRequestID(withTrace(mux, withMetrics(mux, withTiming(withCORS(s.authMode, handler))))))
		if s.directory == nil {
			return served
		}
		// Peers reach this node on the same port its callers do, so what they forward is
		// served beside everything else rather than on a listener of its own.
		return node.Serve(served, s.peerCredentials)
	}
}

// Handler returns the HTTP handler for the whole API with all route surfaces
// mounted.
//
// The sockets are written by hand because an operation returns a response and an upgrade
// returns a connection, and the logs, exports and imports because they stream;
// documentHandWritten declares them in the spec.
func (s *Server) Handler() http.Handler {
	router := s.NewRouter()
	routes.All(router, s.RouteDeps())
	return router.Handler(s.WrapHTTP(router))
}

// withSentry reports what goes wrong serving a request to Sentry.
func withSentry(routes *chi.Mux, handler http.Handler) http.Handler {
	return sentryhttp.New(sentryhttp.Options{
		Repanic:         false,
		WaitForDelivery: false,
	}).Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// sentryhttp has already put the raw URL on the scope and named the transaction with
		// its path, and a token route's path is its secret.
		if path := loggedPath(routes, r); path != r.URL.Path {
			ctx := r.Context()
			redacted := r.Clone(ctx)
			redacted.URL.Path, redacted.URL.RawPath = path, ""
			sentry.GetHubFromContext(ctx).Scope().SetRequest(redacted)
			if transaction := sentry.TransactionFromContext(ctx); transaction != nil {
				transaction.Name, transaction.Source = r.Method+" "+path, sentry.SourceRoute
			}
		}
		handler.ServeHTTP(w, r)
	}))
}

// withTiming reports how long the server itself spent, so a caller timing a call can tell
// a slow API from a slow network rather than having to guess which it is looking at.
//
// It is said twice because the two readers are different. Server-Timing is what a
// browser's network panel reads with nothing taught to it, beside the time on the wire.
// The duration field is what the rest of Stream's API already answers with, so an SDK
// reads it the way it reads every other response.
//
// Outermost of our own middlewares, so the number covers authentication, the quota and
// the policies as well as the handler: all of it is time the caller waited.
func withTiming(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timed := &timedResponse{ResponseWriter: w, started: time.Now()}
		next.ServeHTTP(timed, r.WithContext(context.WithValue(r.Context(), timedResponseKey{}, timed)))
	})
}

// timedResponseKey holds the request's timedResponse, for leaveUntimed.
type timedResponseKey struct{}

// leaveUntimed has the answer written as the handler writes it, with no Server-Timing and no
// duration field: for an answer that is somebody else's, as the connection proxy's is.
func leaveUntimed(ctx context.Context) {
	if timed, ok := ctx.Value(timedResponseKey{}).(*timedResponse); ok {
		timed.stamped, timed.opened = true, true
	}
}

// timedResponse stamps the header and names the duration in the body, both at the moment
// the answer begins rather than when it ends: what is reported is how long the caller
// waited to be answered, which for a streamed response is not how long the stream ran.
type timedResponse struct {
	http.ResponseWriter
	started time.Time
	stamped bool
	opened  bool
}

func (t *timedResponse) WriteHeader(code int) {
	t.stamp()
	t.ResponseWriter.WriteHeader(code)
}

func (t *timedResponse) Write(body []byte) (int, error) {
	if !t.opened {
		t.opened = true
		if opening, ok := t.opening(body); ok {
			t.stamp()
			if _, err := t.ResponseWriter.Write(opening); err != nil {
				return 0, err
			}
			// The brace the body starts with has just been written as part of the
			// opening, so what is left is everything after it. A short write is reported
			// as it happened; a complete one consumed the whole of what was handed in.
			written, err := t.ResponseWriter.Write(body[1:])
			if err != nil {
				return written, err
			}
			return len(body), nil
		}
	}
	t.stamp()
	return t.ResponseWriter.Write(body)
}

// Unwrap lets flushing, deadlines and a socket upgrade reach the writer underneath through
// http.ResponseController.
func (t *timedResponse) Unwrap() http.ResponseWriter { return t.ResponseWriter }

func (t *timedResponse) stamp() {
	if t.stamped {
		return
	}
	t.stamped = true
	t.ResponseWriter.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.2f", t.spent()))
}

// spent is how long the server has had the request, in milliseconds.
func (t *timedResponse) spent() float64 {
	return float64(time.Since(t.started).Microseconds()) / 1000
}

// opening returns what to write in place of the brace a JSON object starts with, naming
// the duration as its first field.
//
// Only a JSON object gets one: an array has nowhere to put it, and a stream, a recording
// and a socket are not documents. A response that declared its length is left alone too,
// since lengthening it afterwards would make the header a lie.
func (t *timedResponse) opening(body []byte) ([]byte, bool) {
	header := t.ResponseWriter.Header()
	if header.Get("Content-Length") != "" {
		return nil, false
	}
	media, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return nil, false
	}
	if len(body) < 2 || body[0] != '{' {
		return nil, false
	}

	// What follows the brace says whether the field needs a comma after it, so a body
	// that has not got that far yet is left alone rather than guessed at.
	rest := bytes.TrimLeft(body[1:], " \t\r\n")
	if len(rest) == 0 {
		return nil, false
	}
	opening := fmt.Sprintf(`{"duration":"%.2fms"`, t.spent())
	if rest[0] == '}' {
		return []byte(opening), true
	}
	return []byte(opening + ","), true
}

// withTrace opens a span for the whole request and names it after the route that served
// it.
//
// The name is settled afterwards because the pattern is not known until chi has matched
// one, and a span per session id is a trace nobody can group by. A route context is seeded
// here so that the mux fills in the one this can read back; chi only makes its own when
// there is none.
func withTrace(mux *chi.Mux, next http.Handler) http.Handler {
	traced := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes := chi.NewRouteContext()
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, routes))
		// Deferred: a panic skips what follows next, and otelhttp ends the span as it unwinds.
		defer func() {
			span := trace.SpanFromContext(r.Context())
			if pattern := routes.RoutePattern(); pattern != "" {
				span.SetName(r.Method + " " + pattern)
			}
			// otelhttp records the path as sent, which for a token route is the secret.
			span.SetAttributes(attribute.String("url.path", loggedPath(mux, r)))
		}()
		next.ServeHTTP(w, r)
	}), "router", otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
		return r.Method
	}))
	return traced
}

// withRequestLog records one line per request served.
//
// It sits inside the authentication of wrapAppHTTP, so it can name the caller. It sits outside
// the server-side check, so a refusal is a logged 403, not a request that appears not to have
// arrived. The server-side check is auth.RequireApp for an operation and auth.ServerOnly for a
// hand-written route.
// It is inside withCORS, so it does not log a preflight. A preflight carries nothing worth
// routing. A log line for each one doubles the volume and records only that a browser
// asked permission.
// wrapAppHTTP refuses a request for a level or for usage categories it does not accept.
// refuseLogged logs that refusal too. Sometimes wrapAppHTTP cannot check a credential. Then
// refuseUnchecked logs the refusal where it makes it.
//
// The path is logged without the query, because a socket names its customer there and a
// vendor names a token, and an access log is the last place either should end up.
//
// A successful health probe is not logged (answeredHealthy).
//
// A 5xx is logged at error level. An access log at a busy deployment is the one stream
// nobody reads all of, and a server error that only appears in it is a server error nobody
// notices.
//
// The error a handler returned is logged on the same line, with its stack, since its
// answer names only the request id.
//
// A panic is logged with its stack and answered with a 500 here, then panicked again so
// Sentry still reports it. Sentry recovers without writing a status, which net/http sends
// as an empty 200, and a request that panicked would otherwise leave no line at all.
//
// A request an app made is counted in the activity record here too (recordActivity), for the
// same reasons: it has a customer, a refusal is one, and a request handed to the node
// running its session is counted once, by that node. routes is what finds its area.
func (s *Server) withRequestLog(routes *chi.Mux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &loggedResponse{ResponseWriter: w}
		failure := &requestFailure{}
		ctx, note := activity.WithNote(context.WithValue(r.Context(), requestFailureContextKey{}, failure))
		r = r.WithContext(ctx)
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			// ErrAbortHandler is net/http's own way of dropping a connection, not a bug.
			if recovered != http.ErrAbortHandler {
				logged := failure.loggedContext(r.Context())
				fields := append([]any{"method", r.Method, "path", loggedPath(routes, r)}, loggedAppFields(logged, r, note)...)
				s.logger.ErrorContext(logged, "a request panicked",
					append(fields, "request_id", RequestIDFrom(r.Context()),
						"panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))...)
				if recorder.code == 0 && recorder.written == 0 && !recorder.hijacked {
					writeError(recorder, internalError())
				}
			}
			panic(recovered)
		}()
		next.ServeHTTP(recorder, r)
		s.recordActivity(routes, r, recorder, note, started)
		if answeredHealthy(routes, r, recorder.status(), failure) {
			return
		}

		// A socket reports the life of the connection rather than a time to respond,
		// since it is logged once it has closed, and why it closed (socketEnd).
		fields := []any{
			"method", r.Method,
			"path", loggedPath(routes, r),
			"status", recorder.status(),
			"duration", time.Since(started).Round(time.Millisecond),
		}
		logged := failure.loggedContext(r.Context())
		fields = append(fields, loggedAppFields(logged, r, note)...)
		fields = append(fields, "request_id", RequestIDFrom(r.Context()))
		if recorder.written > 0 {
			fields = append(fields, "bytes", recorder.written)
		}
		fields = append(fields, failure.closed.fields()...)
		if failure.err != nil {
			fields = append(fields, "error", core.LoggedError(failure.err))
		} else if recorder.reason != "" {
			fields = append(fields, "error", string(recorder.reason))
		}
		if failure.trace != "" {
			fields = append(fields, "stack", failure.trace)
		}
		if note.Connector != "" {
			fields = append(fields, "connector", note.Connector)
		}
		opName := failure.operation
		if opName == "" && s.handOpNames != nil {
			if pattern := findRoute(routes, r, r.Method); pattern != "" {
				opName = s.handOpNames[r.Method+" "+pattern]
			}
		}
		fields = append(fields, s.accessFields(r, recorder, opName)...)
		if recorder.status() >= http.StatusInternalServerError {
			s.logger.ErrorContext(logged, "served a request", fields...)
			return
		}
		s.logger.InfoContext(logged, "served a request", fields...)
	})
}

// loggedAppFields is the app_id the request's access line names when the log handler names none:
// a line logged with a context marked with an app (WithLoggedApp) gets that app from the handler,
// so it names app_id once. Any other line names the customer its credential names, or, for a hook,
// which no credential names, the app its handler noted once it checked the hook
// (activity.NoteCustomer). A hook it did not check names none.
func loggedAppFields(logged context.Context, r *http.Request, note *activity.Note) []any {
	if app, ok := logged.Value(loggedAppContextKey{}).(loggedApp); ok && app.appID != "" {
		return nil
	}
	app, ok := CustomerFrom(r.Context())
	if !ok {
		app = note.AppID
	}
	if app == "" {
		return nil
	}
	return []any{logAppField, app}
}

// refuseLogged answers r with failure through withRequestLog, for a refusal made before the
// request reaches it, so the refusal has its access line and its code like any other.
func (s *Server) refuseLogged(w http.ResponseWriter, r *http.Request, failure APIError) {
	s.withRequestLog(s.mux, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, failure)
	})).ServeHTTP(w, r)
}

// answeredHealthy is whether r is a health probe the router answered below 400 with no error
// recorded. The load balancer and kubelet ask every few seconds, so the lines would crowd out
// every request of a customer. A probe that fails keeps its line, so a failing check stays
// visible. A panic is logged on its own line.
func answeredHealthy(routes *chi.Mux, r *http.Request, status int, failure *requestFailure) bool {
	return routeLabel(routes, r) == healthPath && status < http.StatusBadRequest && failure.err == nil
}

// maxLoggedValue caps a value the caller chose, a header or an anonymous caller's user id, on
// the access line. net/http admits up to 1 MiB of headers (http.DefaultMaxHeaderBytes), which
// would otherwise land on one line. The clients the router knows by X-Stream-Client are a word
// or an SDK's name and release (store.AuditSource), well under it, and 256 bytes is enough to
// tell user agents apart.
const maxLoggedValue = 256

// accessFields are the access line's fields named as the Stream platform's access logs name
// them, each left out when the request has none.
//
// trace_id is logged for a sampled span only: the sampler's dropped span is never exported, so
// its id would name a trace nobody can open.
// operation_type is the name the operation's handler gave itself (nameOperation), so a request
// no handler took has none: an unknown path, a method its route does not take, a caller withQuota
// refused. The server-side check does name what it refuses. auth.RequireApp records the
// operation. A hand-written route gets its name from its declaration in routes/api.go. user_id
// is the end user's. A backend's request is its own, whichever user it says it acts for.
// request_size is the declared Content-Length, so a chunked body names none.
func (s *Server) accessFields(r *http.Request, answered *loggedResponse, operation string) []any {
	var fields []any
	if span := trace.SpanContextFromContext(r.Context()); span.IsValid() && span.IsSampled() {
		fields = append(fields, "trace_id", span.TraceID().String())
	}
	if operation != "" {
		fields = append(fields, "operation_type", operation)
	}
	if answered.refusal != "" {
		fields = append(fields, "error_code", answered.refusal)
	}
	for _, header := range []struct{ field, name string }{
		{"x_stream_client", clientHeader},
		{"user_agent", "User-Agent"},
	} {
		if value := trimmedTo(r.Header.Get(header.name), maxLoggedValue); value != "" {
			fields = append(fields, header.field, value)
		}
	}
	// The address the router takes as the caller's, as the trusted proxies vouch for it.
	if address := clientIP(r, s.trusted); address != "" {
		fields = append(fields, "client_ip", address)
	}
	if kind := KindFrom(r.Context()); kind != "" {
		fields = append(fields, "caller_kind", string(kind))
	}
	if r.ContentLength > 0 {
		fields = append(fields, "request_size", r.ContentLength)
	}
	if caller, ok := routing.CallerFrom(r.Context()); ok && !caller.ServerSide && caller.UserID != "" {
		fields = append(fields, "user_id", trimmedTo(caller.UserID, maxLoggedValue))
	}
	if s.release != "" {
		fields = append(fields, "build_version", s.release)
	}
	return fields
}

// loggedResponse remembers what was answered so it can be logged once the handler is done.
type loggedResponse struct {
	http.ResponseWriter
	code     int
	written  int64
	hijacked bool
	// refusal is the error code the request was answered with (noteRefusal).
	refusal string
	// reason is why the request was refused, as the access line says it (noteReason).
	reason apierr.LoggedReason
}

// status reports what the caller was told, filling in the two codes a handler can answer
// with without ever naming: writing a body implies a 200, and writing nothing at all is the
// 200 net/http sends when the handler returns.
func (l *loggedResponse) status() int {
	switch {
	case l.code != 0:
		return l.code
	case l.hijacked:
		return http.StatusSwitchingProtocols
	default:
		return http.StatusOK
	}
}

func (l *loggedResponse) WriteHeader(code int) {
	if l.code == 0 {
		l.code = code
	}
	l.ResponseWriter.WriteHeader(code)
}

func (l *loggedResponse) Write(body []byte) (int, error) {
	written, err := l.ResponseWriter.Write(body)
	l.written += int64(written)
	return written, err
}

// Hijack hands the connection over for a socket upgrade, and is declared here rather than
// left to Unwrap so that the upgrade is what gets logged instead of an empty 200.
func (l *loggedResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := http.NewResponseController(l.ResponseWriter).Hijack()
	if err == nil {
		l.hijacked = true
	}
	return conn, buffered, err
}

// Unwrap lets a handler reach the flushing and deadline setting of the writer underneath
// through http.ResponseController, which a streamed response needs.
func (l *loggedResponse) Unwrap() http.ResponseWriter {
	return l.ResponseWriter
}

// pascalCase is id with its first letter upper-cased, the way the Stream platform's access logs
// name a handler: getSession is GetSession.
func pascalCase(id string) string {
	if id == "" {
		return ""
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// appAuthMiddleware builds the Router API auth middleware configuration for routes.MountRouterAPI.
func (s *Server) appAuthMiddleware() *apiauth.AppAuth {
	return &apiauth.AppAuth{
		WrapHTTP: s.wrapAppHTTP,
		OnOperation: func(ctx context.Context, op *huma.Operation) {
			if op != nil {
				nameOperation(ctx, pascalCase(op.OperationID))
			}
		},
		RefuseUnauthenticated: func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, errMissingCustomer)
		},
		RefuseClientSide:        s.refuseClientSide,
		RefuseWithoutPermission: s.refuseWithoutPermission,
	}
}

// refuseClientSide answers a caller that has authenticated as an end user's device and
// asked for something only a backend may have, and reports whether it did.
func (s *Server) refuseClientSide(w http.ResponseWriter, r *http.Request) bool {
	if _, known := CustomerFrom(r.Context()); !known || ServerSideFrom(r.Context()) {
		return false
	}
	s.logger.Debug("refused a client-side caller a server-side operation",
		"method", r.Method, "path", loggedPath(s.mux, r))
	writeError(w, errServerSideOnly)
	return true
}

// refuseWithoutPermission refuses a device that lacks a permission the operation needs and returns
// true. In shadow mode it only logs and counts the refusal.
func (s *Server) refuseWithoutPermission(w http.ResponseWriter, r *http.Request, operation string) bool {
	refusal, refused := s.requestRefusal(r.Context(), operation)
	if refused {
		writeError(w, refusal)
	}
	return refused
}

// requestRefusal is permissionRefusal for the device that sent the request of ctx. A backend is
// refused nothing.
func (s *Server) requestRefusal(ctx context.Context, operation string) (APIError, bool) {
	customer, known := CustomerFrom(ctx)
	if !known || ServerSideFrom(ctx) {
		return APIError{}, false
	}
	return s.permissionRefusal(ctx, permission.For(KindFrom(ctx), CallerFrom(ctx)), operation, customer)
}

// permissionRefusal is the refusal of a device of appID with set that lacks a permission
// operation needs. In shadow mode it only logs and counts the refusal, and refuses nothing.
func (s *Server) permissionRefusal(ctx context.Context, set permission.Set, operation, appID string) (APIError, bool) {
	check := s.permissions.Operation(ctx, set, operation, appID)
	if !check.Refuse {
		return APIError{}, false
	}
	if !check.Listed {
		return errNoPermissionsListed, true
	}
	return permissionDenied((&permission.DeniedError{Kind: set.CallerKind(), Missing: check.Missing}).Error()), true
}

// errNoPermissionsListed is the refusal for an operation that permission.Operations does not list.
// A route served by hand is not in the spec, so the operations test cannot check that it names a listed operation.
var errNoPermissionsListed = APIError{
	Type: ErrorTypePermission, Code: codePermissionDenied,
	Message: "a client device cannot call this operation: call it from your server",
}

var errServerSideOnly = APIError{
	Type: ErrorTypePermission, Code: codeServerSideOnly,
	Message: `only a server-side caller can call this operation: use a JWT with "kind": "server"`,
}

// statusClientClosed is what a request whose caller hung up before it was answered is counted
// as, nginx's 499: no caller reads it.
const statusClientClosed = 499

// wrapAppHTTP authenticates a Router API request and checks its tenant and guest level before
// calling next.
func (s *Server) wrapAppHTTP(allowAnonymous bool, next http.Handler) http.Handler {
	// Only a Server built without New has no authenticator: Spec and unit tests that put the
	// caller in the context themselves. New always sets one, noauth included.
	if s.authenticator == nil {
		return next
	}
	inner := s.onOwningNode(s.withCost(s.withRequestLog(s.mux, s.withQuota(next))))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, span := tracer.Start(r.Context(), "auth.authenticate")
		principal, err := s.authenticator.Authenticate(ctx, r)
		if allowAnonymous && errors.Is(err, auth.ErrUnauthenticated) && !auth.HasCredentials(r) {
			if anon, ok := s.authenticator.(auth.AnonymousAuthenticator); ok {
				principal, err = anon.AuthenticateAnonymous(ctx, r)
			}
		}
		span.End()
		if errors.Is(err, auth.ErrLevelRefused) {
			s.refuseLevel(w, r, principal, principal.Kind)
			return
		}
		// The categories are what the request's usage is counted under, so a request naming
		// ones that break the rule is refused rather than counted under fewer.
		if errors.Is(err, auth.ErrInvalidUsageCategories) {
			ctx := reqctx.WithCustomer(r.Context(), principal.AppID)
			ctx = reqctx.WithOrganization(ctx, principal.OrganizationID)
			ctx = WithLoggedApp(ctx, principal.AppID, principal.APIKey)
			s.refuseLogged(w, r.WithContext(ctx), APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidUsageCategories,
				Message: strings.TrimPrefix(err.Error(), auth.ErrInvalidUsageCategories.Error()+": ")})
			return
		}
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
			s.refuseUnchecked(w, r, err)
			return
		}
		if err == nil && principal.AppID != "" {
			guest, err := s.guestUser(r.Context(), principal.AppID, principal.UserID, principal.Kind)
			if err != nil {
				s.refuseUnchecked(w, r, err)
				return
			}
			// The authenticator asked whether the app admits a KindGuest. One this router minted
			// it took for an account, so that is asked here.
			if guest {
				admitted, err := s.guestAdmitted(r.Context(), principal)
				if err != nil {
					s.refuseUnchecked(w, r, err)
					return
				}
				if !admitted {
					s.refuseLevel(w, r, principal, auth.KindGuest)
					return
				}
			}
			ctx := reqctx.WithIdentity(r.Context(), reqctx.Identity{
				OrganizationID: principal.OrganizationID,
				AppID:          principal.AppID,
				Caller: routing.Caller{
					UserID:     principal.UserID,
					IP:         s.callerIP(r, principal.UserID),
					ServerSide: principal.ServerSide,
					Verified:   principal.UserID != "" && principal.Kind.Verified(),
					Guest:      guest,
				},
				Kind:       principal.Kind,
				ServerSide: principal.ServerSide,
			})
			ctx = streamapp.WithRequestKey(ctx, s.vouchedKey(principal))
			ctx = WithLoggedApp(ctx, principal.AppID, principal.APIKey)
			ctx = routing.WithClient(ctx, s.clientOf(r))
			ctx = context.WithValue(ctx, actorContextKey{}, extractActor(r, principal.ServerSide))
			ctx = context.WithValue(ctx, ownerContextKey{}, owner{
				organization: store.Organization{ID: principal.OrganizationID, Name: principal.OrganizationName},
				app:          store.App{ID: principal.AppID, OrganizationID: principal.OrganizationID, Name: principal.AppName},
			})
			ctx = routing.WithAttribution(ctx, toAttribution(principal))
			r = r.WithContext(ctx)
			s.recordOrganizationTier(ctx, principal)
			s.policies.Join(ctx, principal.AppID, principal.OrganizationID)
			recorded := recordsActingFor(principal)
			if recorded {
				s.recordUser(ctx, principal)
			}
			s.recordShard(ctx, principal)
			if recorded {
				s.recordEmail(ctx, principal)
			}
			s.recordOrganization(ctx, principal)
		}
		inner.ServeHTTP(w, r)
	})
}

// refuseUnchecked answers a caller whose credential, whether it is a guest, or whether its app
// takes it, could not be checked.
func (s *Server) refuseUnchecked(w http.ResponseWriter, r *http.Request, err error) {
	// A caller that hung up while its credential was checked is no failure of the router's,
	// and nobody is left to answer. The status is for withMetrics, which counts and times it
	// as a 4xx: callers giving up on a stalled key store still show there.
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		s.logger.Debug("the caller left before its credential was checked", "method", r.Method,
			"path", loggedPath(s.mux, r), "request_id", RequestIDFrom(r.Context()))
		w.WriteHeader(statusClientClosed)
		return
	}
	// A credential that could not be checked (the key store down, a key that would not
	// unseal) is the router's failure, not a wrong key. It is logged here: withRequestLog
	// runs after this.
	s.logger.Error("could not check a credential", "method", r.Method,
		"path", loggedPath(s.mux, r), "request_id", RequestIDFrom(r.Context()),
		"error", err, "stack", stack.Trace(err))
	writeError(w, internalError())
}

// refuseLevel answers a caller of a kind the app turns away.
func (s *Server) refuseLevel(w http.ResponseWriter, r *http.Request, principal auth.Principal, kind auth.Kind) {
	s.logger.Debug("refused a level of user this app turns away",
		"method", r.Method, "path", loggedPath(s.mux, r), "kind", kind)
	// The caller proved which app it is of, so its lines name the app, though it is
	// no customer here: nothing it asked for is counted under the app.
	r = r.WithContext(WithLoggedApp(r.Context(), principal.AppID, principal.APIKey))
	s.refuseLogged(w, r, forbidden(fmt.Sprintf("this app does not accept requests from a caller of the kind %q", kind)))
}

// guestUser reports whether a user a credential of that kind named is a guest: by kind, or one
// this router minted, whose token reads as an account's. A backend naming a guest is a backend.
// Only an id the router could have minted is looked up. A row that cannot be read is an error: it
// makes a guest of no account, and an account of no guest.
func (s *Server) guestUser(ctx context.Context, customerID, userID string, kind auth.Kind) (bool, error) {
	if kind != auth.KindAuthenticated {
		return kind == auth.KindGuest, nil
	}
	if s.store == nil {
		// Without a store no row says which ids this router minted, so an id shaped like a minted one counts as a guest.
		// If it did not, that guest would get every permission of a signed-in user.
		return mintedGuestID.MatchString(userID), nil
	}
	if !strings.HasPrefix(userID, guestPrefix) {
		return false, nil
	}
	return s.store.Users.Minted(ctx, customerID, userID)
}

// guestAdmitted reports whether the caller's app takes guests: as its key's levels say, or behind
// a proxy, which resolves none, as its settings do. Settings that cannot be read are an error, as
// a key that cannot be is.
func (s *Server) guestAdmitted(ctx context.Context, principal auth.Principal) (bool, error) {
	if s.authMode == auth.Proxy && s.store != nil {
		return s.store.Apps.GuestAllowed(ctx, principal.AppID)
	}
	return principal.Levels.Admits(auth.KindGuest), nil
}

// toAttribution is who a request's usage is recorded as asked for by. The user is recorded as
// given, a backend's included, since per-user usage and limits are counted by it, unless the
// usage service would refuse its events for the id (routing.RecordedUser); an anonymous
// caller's is a name nobody checked, so it is not, as recordUser does not keep it either.
func toAttribution(principal auth.Principal) routing.Attribution {
	attribution := routing.Attribution{
		OrganizationID:   principal.OrganizationID,
		OrganizationTier: principal.OrganizationTier,
		OrganizationKYC:  principal.OrganizationKYC,
		APIKey:           principal.APIKey,
		UsageCategories:  principal.UsageCategories,
	}
	switch principal.Kind {
	case auth.KindServer:
		attribution.CallerKind = routing.CallerServer
	case auth.KindAuthenticated:
		attribution.CallerKind = routing.CallerUser
	case auth.KindGuest:
		attribution.CallerKind = routing.CallerGuest
	case auth.KindAnonymous:
		attribution.CallerKind = routing.CallerAnonymous
	}
	if principal.Kind.Verified() {
		attribution.UserID = principal.UserID
	}
	return attribution
}

// vouchedKey is the app's key passed for usage attribution in proxy mode.
func (s *Server) vouchedKey(principal auth.Principal) string {
	if s.authMode != auth.Proxy {
		return ""
	}
	return principal.APIKey
}

// recordUser writes down the end user a request is for, so an app can ask who its users
// are rather than only which of them it minted as guests.
//
// Only a verified caller is recorded. An anonymous one goes by a name nobody checked, so
// a table filled with those names would be a table of what callers asked to be called. A
// backend naming one of its users is recorded as an authenticated user, because a caller
// holding the secret could mint that user a token and so has nothing to gain by lying; but
// a backend may name a guest of its own, so only the user's own full token turns a guest's
// row into an account's.
//
// A failure is logged rather than returned. Writing down who called is not what the
// caller asked for, and refusing the request they did ask for because of it would be the
// wrong trade.
func (s *Server) recordUser(ctx context.Context, principal auth.Principal) {
	if s.store == nil || principal.UserID == "" {
		return
	}
	userKind, ok := principal.Kind.UserRecordKind()
	if !ok {
		return
	}
	var err error
	if principal.Kind.IsServer() {
		err = s.store.Users.Named(ctx, principal.AppID, principal.UserID)
	} else {
		err = s.store.Users.Seen(ctx, principal.AppID, principal.UserID, userKind)
	}
	if err != nil {
		s.logger.Error("could not record an end user",
			"app_id", principal.AppID, "user", principal.UserID, "error", err)
	}
}

// recordsActingFor reports whether a request's user is written down (recordUser, recordEmail).
// A backend acting for a user id Stream keeps for itself (!) is not, once actingfor.Switch is
// on: no session, run, task or connection is made for such an id then (actingfor.Refuse),
// and the reads left open to it should not leave a users row behind either. Off, it is recorded
// as before. Not counted here: the switch's count is of requests it would refuse, and a read is not one.
func recordsActingFor(principal auth.Principal) bool {
	if !principal.ServerSide || !validation.ReservedUserID(principal.UserID) {
		return true
	}
	return !actingfor.Switch.On(principal.AppID)
}

// recordShard keeps the shard that served a request the user's own client sent, which the load
// balancer picked by where they are, so their messages are answered there (userShard). A
// backend's request says nothing of where its user is, and one a peer handed over was routed to
// another node. A failure is logged, as recordUser's is.
func (s *Server) recordShard(ctx context.Context, principal auth.Principal) {
	if s.store == nil || s.directory == nil || s.directory.Shard() == "" || node.Forwarded(ctx) {
		return
	}
	if !principal.Kind.IsEndUser() {
		return
	}
	if err := s.store.Users.Served(ctx, principal.AppID, principal.UserID, s.directory.Shard()); err != nil {
		s.logger.Error("could not record the shard serving an end user",
			"app_id", principal.AppID, "user", principal.UserID, "error", err)
	}
}

// recordOrganization keeps the organization's name the proxy sent, so the operator's Slack
// notices and digest name an organization that never synced an agent, not only its id. A
// failure is logged, as recordUser's is: the notices then name the organization by its id.
func (s *Server) recordOrganization(ctx context.Context, principal auth.Principal) {
	if s.store == nil {
		return
	}
	if err := s.store.Organizations.Named(ctx, principal.OrganizationID, principal.OrganizationName); err != nil {
		s.logger.Error("could not record an organization's name", "organization", principal.OrganizationID, "error", err)
	}
}

// recordOrganizationTier saves the proxy JWT's billing tier and drops a stale cached tier in policies.
// It logs Postgres errors because saving the tier must not fail the request.
func (s *Server) recordOrganizationTier(ctx context.Context, principal auth.Principal) {
	if s.store == nil || principal.OrganizationID == "" || principal.OrganizationTier == "" {
		return
	}
	checked, err := s.store.Organizations.SetTier(ctx, principal.OrganizationID, principal.OrganizationTier)
	if err != nil {
		s.logger.Error("could not record an organization's tier", "organization", principal.OrganizationID, "error", err)
		return
	}
	if checked {
		s.policies.DropTier(principal.OrganizationID, principal.OrganizationTier)
	}
}

// recordEmail keeps the address a backend said its user signs in with (the email claim of its
// server token), which a consent for a connector whose manifest sets owner_email is checked
// against. Only a server-side caller has one (auth.Principal.Email), and store.Users.Email does
// nothing without one or without a user, nor for the address it last wrote. A failure is logged,
// as recordUser's is: the consent it would have served then finds no address and is refused.
func (s *Server) recordEmail(ctx context.Context, principal auth.Principal) {
	if s.store == nil {
		return
	}
	if err := s.store.Users.Email(ctx, principal.AppID, principal.UserID, principal.Email); err != nil {
		s.logger.Error("could not record an end user's email", "app_id", principal.AppID, "user", principal.UserID, "error", err)
	}
}

// corsRequestHeaders are the request headers a browser may send.
const corsRequestHeaders = "Authorization, " + clientHeader + ", " + actorIDHeader + ", " + actorNameHeader + ", Content-Type"

// corsMethods are the methods this API serves: every method an operation in the spec
// uses, PATCH included for patchAgentConfig and updateScheduledTask, and OPTIONS.
const corsMethods = "GET, POST, PUT, PATCH, DELETE, OPTIONS"

// corsExposedHeaders are the response headers a page's script may read.
const corsExposedHeaders = "Server-Timing, " + RequestIDHeader + ", " + quotaLimitHeader + ", " +
	quotaRemainingHeader + ", " + quotaResetHeader + ", Retry-After, " + shardHeader + ", " + regionURLHeader

// withCORS lets a browser at the API from the origins originAllowed accepts.
//
// It exists for a customer's website that talks to the router directly with its API key
// and a user token, rather than through a server of its own: an extra hop would only be
// there to move a header, and the router is already the thing that decides who may read a
// call.
func withCORS(mode auth.Mode, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && originAllowed(mode, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", corsRequestHeaders)
			w.Header().Set("Access-Control-Allow-Methods", corsMethods)
			w.Header().Set("Access-Control-Expose-Headers", corsExposedHeaders)
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		// A preflight asks whether the real request would be allowed and carries nothing
		// worth routing, so it is answered here rather than by a handler that would only
		// report that nothing serves OPTIONS. Any other OPTIONS is routed like a request.
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// CustomerFrom returns the customer identifier carried by the request.
func CustomerFrom(ctx context.Context) (string, bool) { return reqctx.CustomerFrom(ctx) }

// OrganizationFrom returns the organization the request's customer belongs to.
func OrganizationFrom(ctx context.Context) string { return reqctx.OrganizationFrom(ctx) }

// ownerContextKey holds the organization and the app a request was made for.
type ownerContextKey struct{}

// owner is the organization and the app a request was made for.
type owner struct {
	organization store.Organization
	app          store.App
}

// ownerFrom returns the organization and the app the request was made for. Their names are
// empty outside proxy mode or when the proxy named none.
func ownerFrom(ctx context.Context) owner {
	held, _ := ctx.Value(ownerContextKey{}).(owner)
	return held
}

// ServerSideFrom reports whether the request came from a process the customer runs rather
// than from an end user's device.
func ServerSideFrom(ctx context.Context) bool { return reqctx.ServerSideFrom(ctx) }

// CallerFrom returns the end user the request is for and where they made it from.
func CallerFrom(ctx context.Context) routing.Caller { return reqctx.CallerFrom(ctx) }

// KindFrom returns what sort of caller made the request.
func KindFrom(ctx context.Context) auth.Kind { return reqctx.KindFrom(ctx) }

// requestKeyFrom is the app's key the request was made with, empty where no proxy said.
func requestKeyFrom(ctx context.Context) string {
	return streamapp.RequestKeyFrom(ctx)
}

// OwnerFrom is who the request may reach sessions as: the customer, the end user behind
// it and which sort of caller that is. A backend reaches all of its customer's sessions
// whether or not it names a user; anybody else reaches only what they opened themselves,
// or what their own backend opened in their name.
func OwnerFrom(ctx context.Context) session.Owner {
	customerID, _ := CustomerFrom(ctx)
	return session.Owner{
		CustomerID: customerID,
		UserID:     CallerFrom(ctx).UserID,
		Kind:       KindFrom(ctx),
	}
}

// routerFor returns the router serving a modality, or false when this deployment does not
// serve it.
func (s *Server) routerFor(modality Modality) (routing.Inspector, bool) {
	router, ok := s.routers[routing.Modality(modality)]
	return router, ok
}

// HealthStatus is whether the router is serving, and how each dependency answered.
type HealthStatus struct {
	Status       HealthStatusStatus `json:"status" enum:"ok,degraded"`
	Dependencies map[string]string  `json:"dependencies" doc:"The status of each dependency, by name: \"ok\", \"not configured\", \"unavailable\" or a description of the failure." example:"{\"postgres\":\"ok\",\"redis\":\"ok\"}"`
}

// HealthStatusStatus is whether every dependency answered.
type HealthStatusStatus string

const (
	Ok       HealthStatusStatus = "ok"
	Degraded HealthStatusStatus = "degraded"
)

// healthPath is the route the load balancer and kubelet probe.
const healthPath = "/health"

type healthResponse struct {
	Status int
	Body   HealthStatus
}

// healthController declares GET /health via LegacyHumaController.
func (s *Server) healthController() apirouting.Handler {
	return apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getHealth",
		Summary:     "Check the health of the router",
		Description: "Returns the status of the router and of each dependency. A caller needs no credentials.",
		Security:    []map[string][]string{},
		Responses: map[string]*huma.Response{
			"200": {Description: "The router is available"},
			"503": {
				Description: "A dependency is not available",
				Content: map[string]*huma.MediaType{
					"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/HealthStatus"}},
				},
			},
		},
	}, s.getHealth)
}

// getHealth reports whether the router and its dependencies are usable.
func (s *Server) getHealth(ctx context.Context, _ *struct{}) (*healthResponse, error) {
	dependencies := map[string]string{}
	healthy := true

	if s.store == nil {
		dependencies["postgres"] = "not configured"
	} else if err := s.store.Ping(ctx); err != nil {
		// Anyone may read the health check, and the error names where the database is.
		if s.healthLogs.Due("postgres", time.Minute) {
			s.logger.Error("the database did not answer the health check", "error", err)
		}
		dependencies["postgres"] = "unavailable"
		healthy = false
	} else {
		dependencies["postgres"] = "ok"
	}

	if s.live == nil {
		dependencies["redis"] = "not configured"
	} else if err := s.live.Ping(ctx); err != nil {
		if s.healthLogs.Due("redis", time.Minute) {
			s.logger.Error("redis did not answer the health check", "error", err)
		}
		dependencies["redis"] = "unavailable"
		healthy = false
	} else {
		dependencies["redis"] = "ok"
	}

	for modality := range s.routers {
		dependencies[string(modality)] = "ok"
	}

	// A router reading its prices from the database is not ready until it has read them, so
	// it never serves on the price files it carries, which have none of the prices staff set.
	if s.prices != nil {
		if err := s.prices.Ready(); err != nil {
			dependencies["prices"] = err.Error()
			healthy = false
		} else {
			dependencies["prices"] = "ok"
		}
	}

	if !healthy {
		return &healthResponse{
			Status: http.StatusServiceUnavailable,
			Body:   HealthStatus{Status: Degraded, Dependencies: dependencies},
		}, nil
	}
	return &healthResponse{
		Status: http.StatusOK,
		Body:   HealthStatus{Status: Ok, Dependencies: dependencies},
	}, nil
}

// listProviders returns the providers configured for a modality and their live health.
func (s *Server) listProviders(ctx context.Context, request *listProvidersRequest) (*listProvidersResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	router, ok := s.routerFor(request.Modality)
	if !ok {
		return nil, unknownModality(request.Modality)
	}

	candidates := router.Providers(ctx)
	shares := s.popularity.shares(ctx, string(request.Modality))
	regionsByModel := modelRegions(candidates)
	providers := make([]Provider, 0, len(candidates))
	type publicKey struct{ name, region string }
	indexByKey := make(map[publicKey]int, len(candidates))
	for _, candidate := range candidates {
		name := candidate.Config.Name()
		region := cmp.Or(candidate.Config.Region, pricing.DefaultRegion)
		key := publicKey{name: name, region: region}
		// Keep one public discovery row per logical model and region, independent of how many
		// internal serving profiles back it. Account and binding IDs are never exposed.
		if idx, seen := indexByKey[key]; seen {
			if candidate.Config.BAA && !candidate.Config.Binding.Revoked {
				providers[idx].Hipaa = true
			}
			if candidate.Health.Available && !providers[idx].Health.Available {
				providers[idx].Health = providerHealth(candidate.Health)
			}
			continue
		}
		share := shares[name]
		indexByKey[key] = len(providers)
		providers = append(providers, Provider{
			Provider:    candidate.Config.Provider,
			Model:       candidate.Config.Model,
			Description: &candidate.Config.Description,
			Hipaa:       candidate.Config.BAA && !candidate.Config.Binding.Revoked,
			Languages:   candidate.Config.Languages,
			Realtime:    candidate.Config.Realtime,
			Region:      region,
			Regions:     regionsByModel[name],
			Supports:    supportedTerms(candidate.Config.Terms),
			Tier:        toTier(candidate.Config),
			Health:      providerHealth(candidate.Health),
			UsageShare:  &share,
			Benchmark:   providerBenchmark(candidate.Config.Benchmark),
			Price:       s.providerPrice(request.Modality, candidate.Config),
			Voices:      toModelVoices(candidate.Config.Voices),
		})
	}
	return &listProvidersResponse{Body: providers}, nil
}

// modelRegions maps each provider/model to the sorted regions it runs in, default region first.
func modelRegions(candidates []routing.Candidate) map[string][]string {
	byModel := make(map[string][]string, len(candidates))
	for _, candidate := range candidates {
		name := candidate.Config.Name()
		region := cmp.Or(candidate.Config.Region, pricing.DefaultRegion)
		if !slices.Contains(byModel[name], region) {
			byModel[name] = append(byModel[name], region)
		}
	}
	for _, regions := range byModel {
		slices.SortFunc(regions, func(a, b string) int {
			if a == pricing.DefaultRegion && b != pricing.DefaultRegion {
				return -1
			}
			if b == pricing.DefaultRegion && a != pricing.DefaultRegion {
				return 1
			}
			return cmp.Compare(a, b)
		})
	}
	return byModel
}

// toModelVoices renders a model's built-in voices for the wire, nil when it declares none.
func toModelVoices(voices []routing.ModelVoice) []ModelVoice {
	if len(voices) == 0 {
		return nil
	}
	listed := make([]ModelVoice, 0, len(voices))
	for _, voice := range voices {
		item := ModelVoice{
			Id:          voice.ID,
			Name:        voice.Name,
			Description: optional(voice.Description),
			Gender:      optional(voice.Gender),
		}
		if voice.Default {
			item.Default = new(true)
		}
		listed = append(listed, item)
	}
	return listed
}

// supportedTerms is the terms a model declared, as the names a request's options use.
func supportedTerms(terms []options.Term) []string {
	var names []string
	for _, term := range terms {
		names = append(names, string(term))
	}
	return names
}

// listRoutes returns the shortcuts offered as a choice and what each resolves to now.
func (s *Server) listRoutes(ctx context.Context, request *listRoutesRequest) (*listRoutesResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	router, ok := s.routerFor(request.Modality)
	if !ok {
		return nil, unknownModality(request.Modality)
	}

	config := router.Config()
	offered := config.Offered()
	routes := make([]Route, 0, len(offered))
	for _, name := range offered {
		candidates, err := router.Resolve(ctx, name, nil)
		if err != nil {
			return nil, err
		}
		alias := config.Aliases[name]
		routes = append(routes, Route{
			Id:          name,
			Title:       alias.Title,
			Description: alias.Description,
			Candidates:  s.renderCandidates(request.Modality, name, candidates),
		})
	}
	return &listRoutesResponse{Body: routes}, nil
}

// resolveTarget explains which providers would serve a target, best first.
func (s *Server) resolveTarget(ctx context.Context, request *resolveTargetRequest) (*resolveTargetResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	router, ok := s.routerFor(request.Modality)
	if !ok {
		return nil, unknownModality(request.Modality)
	}

	var languageHints []string
	if request.Language.ptr() != nil {
		languageHints = *request.Language.ptr()
	}

	candidates, err := router.Resolve(ctx, request.Target, languageHints)
	if err != nil {
		return nil, notFound(err.Error())
	}

	return &resolveTargetResponse{Body: s.renderCandidates(request.Modality, request.Target, candidates)}, nil
}

// renderCandidates is what a target resolved to, as the routes say it. Each comes from the live
// router, so a text-to-speech candidate also says whether a recording can use it. A model that
// target leads only a hipaa request to is left out, since the routes are not asked for one.
func (s *Server) renderCandidates(modality Modality, target string, candidates []routing.Candidate) []Candidate {
	resolved := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if !candidate.Config.Reaches(target, false) {
			continue
		}
		var canRecord *bool
		if modality == Tts && s.streams != nil && s.streams.Speech != nil {
			records := s.streams.Speech.Records(candidate.Config.Provider)
			canRecord = &records
		}
		resolved = append(resolved, Candidate{
			CanRecord: canRecord,
			Provider:  candidate.Config.Provider,
			Model:     candidate.Config.Model,
			Health:    providerHealth(candidate.Health),
		})
	}
	return resolved
}

// errNoStatistics is the refusal of a statistics request on a deployment without a database.
var errNoStatistics = invalidRequest("this deployment cannot store statistics")

// getStats returns the calling customer's aggregated usage for one modality.
func (s *Server) getStats(ctx context.Context, request *getStatsRequest) (*getStatsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	// Statistics are not limited to the routed modalities: memory and phone are recorded
	// the same way and cost the same customer money.
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if err := checkStatsSpan(toStoreGranularity(request.Granularity.ptr()), request.From, request.To, time.Now()); err != nil {
		return nil, err
	}
	tags, err := parseTagFilter(request.Tag.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	granularity := toStoreGranularity(request.Granularity.ptr())
	read := s.store.Buckets.Select
	if s.store.StatsShipped() {
		read = s.store.Buckets.Shipped
	}
	buckets, err := read(ctx, customerID, store.BucketFilter{
		Modality: string(request.Modality), Granularity: granularity, From: request.From, To: request.To, Tags: tags})
	if err != nil {
		return nil, err
	}

	stats := make([]StatsBucket, 0, len(buckets))
	for _, bucket := range buckets {
		stats = append(stats, StatsBucket{
			Provider:               bucket.Provider,
			Model:                  bucket.Model,
			Label:                  checksLabelFor(string(request.Modality)),
			Bucket:                 bucket.Bucket,
			AudioMsTotal:           bucket.AudioMsTotal,
			CharactersTotal:        bucket.CharactersTotal,
			InputTokensTotal:       bucket.InputTokensTotal,
			CachedInputTokensTotal: bucket.CachedInputTokensTotal,
			OutputTokensTotal:      bucket.OutputTokensTotal,
			ImagesTotal:            bucket.ImagesTotal,
			CostMicrosTotal:        bucket.CostMicrosTotal,
			RequestCount:           bucket.RequestCount,
			ErrorCount:             bucket.ErrorCount,
			LatencyP50Ms:           bucket.LatencyP50Ms,
			LatencyP95Ms:           bucket.LatencyP95Ms,
			Uptime:                 bucket.Uptime,
		})
	}
	return &getStatsResponse{Body: stats}, nil
}

// getTagStats returns the calling customer's usage broken down by one cost label.
func (s *Server) getTagStats(ctx context.Context, request *getTagStatsRequest) (*getTagStatsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if err := checkStatsSpan(toStoreGranularity(request.Granularity.ptr()), request.From, request.To, time.Now()); err != nil {
		return nil, err
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	granularity := toStoreGranularity(request.Granularity.ptr())
	read := s.store.TagBuckets.Select
	if s.store.StatsShipped() {
		read = s.store.TagBuckets.Shipped
	}
	buckets, err := read(ctx, customerID, store.TagBucketFilter{
		Modality: string(request.Modality), Key: request.Key, Granularity: granularity, From: request.From, To: request.To})
	if err != nil {
		return nil, err
	}

	stats := make([]TagStatsBucket, 0, len(buckets))
	for _, bucket := range buckets {
		stats = append(stats, TagStatsBucket{
			TagKey:                 bucket.TagKey,
			TagValue:               bucket.TagValue,
			Bucket:                 bucket.Bucket,
			AudioMsTotal:           bucket.AudioMsTotal,
			CharactersTotal:        bucket.CharactersTotal,
			InputTokensTotal:       bucket.InputTokensTotal,
			CachedInputTokensTotal: bucket.CachedInputTokensTotal,
			OutputTokensTotal:      bucket.OutputTokensTotal,
			ImagesTotal:            bucket.ImagesTotal,
			CostMicrosTotal:        bucket.CostMicrosTotal,
			RequestCount:           bucket.RequestCount,
			ErrorCount:             bucket.ErrorCount,
			LatencyP50Ms:           bucket.LatencyP50Ms,
			LatencyP95Ms:           bucket.LatencyP95Ms,
			Uptime:                 bucket.Uptime,
		})
	}
	return &getTagStatsResponse{Body: stats}, nil
}

// getTurnStats returns the calling customer's conversational latency.
func (s *Server) getTurnStats(ctx context.Context, request *getTurnStatsRequest) (*getTurnStatsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if err := checkStatsSpan(toStoreGranularity(request.Granularity.ptr()), request.From, request.To, time.Now()); err != nil {
		return nil, err
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	var agentID string
	if request.AgentId.ptr() != nil {
		agentID = *request.AgentId.ptr()
	}

	granularity := toStoreGranularity(request.Granularity.ptr())
	read := s.store.TurnBuckets.Select
	if s.store.StatsShipped() {
		read = s.store.TurnBuckets.Shipped
	}
	buckets, err := read(ctx, customerID, store.TurnBucketFilter{
		AgentID: agentID, Granularity: granularity, From: request.From, To: request.To})
	if err != nil {
		return nil, err
	}

	stats := make([]TurnStatsBucket, 0, len(buckets))
	for _, bucket := range buckets {
		stats = append(stats, TurnStatsBucket{
			AgentId:          bucket.AgentID,
			Bucket:           bucket.Bucket,
			TurnCount:        bucket.TurnCount,
			InterruptedCount: bucket.InterruptedCount,
			AudioOutMsTotal:  bucket.AudioOutMsTotal,
			SttLatencyP50Ms:  bucket.STTLatencyP50Ms,
			SttLatencyP95Ms:  bucket.STTLatencyP95Ms,
			LlmTtftP50Ms:     bucket.LLMTTFTP50Ms,
			LlmTtftP95Ms:     bucket.LLMTTFTP95Ms,
			TtsTtfbP50Ms:     bucket.TTSTTFBP50Ms,
			TtsTtfbP95Ms:     bucket.TTSTTFBP95Ms,
			RoundtripP50Ms:   bucket.RoundtripP50Ms,
			RoundtripP95Ms:   bucket.RoundtripP95Ms,
			RoundtripP99Ms:   bucket.RoundtripP99Ms,
		})
	}
	return &getTurnStatsResponse{Body: stats}, nil
}

// getSpend returns what the calling customer spent, grouped.
func (s *Server) getSpend(ctx context.Context, request *getSpendRequest) (*getSpendResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if err := checkStatsSpan(toStoreGranularity(request.Granularity.ptr()), request.From, request.To, time.Now()); err != nil {
		return nil, err
	}
	tags, err := parseTagFilter(request.Tag.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	who, failure := buildUsageFilter(request)
	if failure != nil {
		return nil, failure
	}
	if s.store == nil {
		return nil, errNoStatistics
	}
	if scope := request.Scope.ptr(); scope != nil && *scope == spendScopeOrganization {
		// An app in no organization is its own.
		if organization := OrganizationFrom(ctx); organization != "" {
			apps, err := s.store.Apps.Apps(ctx, organization)
			if err != nil {
				return nil, err
			}
			who.OrganizationID, who.Apps = organization, apps
		}
	}

	groupBy := defaultSpendGroupBy
	if request.GroupBy.ptr() != nil && *request.GroupBy.ptr() != "" {
		groupBy = *request.GroupBy.ptr()
	}
	if groupBy == spendGroupByOldOrigin {
		return nil, errGroupByOriginRenamed
	}
	limit := defaultSpendGroups
	if request.Limit.ptr() != nil {
		limit = *request.Limit.ptr()
	}

	buckets, err := s.store.Requests.Spend(ctx, customerID, groupBy,
		toStoreGranularity(request.Granularity.ptr()), request.From, request.To, limit, tags, who)
	if err != nil {
		return nil, err
	}

	spend := make([]SpendBucket, 0, len(buckets))
	for _, bucket := range buckets {
		spend = append(spend, SpendBucket{
			Bucket:          bucket.Bucket,
			Value:           bucket.Value,
			Other:           bucket.Other,
			CostMicrosTotal: bucket.CostMicrosTotal,
			RequestCount:    bucket.RequestCount,
		})
	}
	return &getSpendResponse{Body: spend}, nil
}

// buildUsageFilter is who a spend request narrows the usage to. A team is the category
// team:<name>, which every row the team's users asked for carries.
func buildUsageFilter(request *getSpendRequest) (store.UsageFilter, error) {
	var who store.UsageFilter
	if request.APIKeyID != "" {
		return store.UsageFilter{}, errOriginRenamed
	}
	if origin := request.Origin.ptr(); origin != nil {
		who.APIKey = *origin
	}
	if user := request.UserID.ptr(); user != nil {
		who.UserID = *user
	}
	if categories := request.Category.ptr(); categories != nil {
		who.Categories = append(who.Categories, *categories...)
	}
	if team := request.Team.ptr(); team != nil {
		who.Categories = append(who.Categories, usage.TeamPrefix+*team)
	}
	if err := usage.CheckCategories(who.Categories); err != nil {
		return store.UsageFilter{}, APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidUsageCategories, Message: err.Error()}
	}
	return who, nil
}

// getTagKeys returns which cost labels the calling customer's spend carries.
func (s *Server) getTagKeys(ctx context.Context, request *getTagKeysRequest) (*getTagKeysResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	tags, err := parseTagFilter(request.Tag.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	found, err := s.store.Requests.TagKeys(ctx, customerID, request.From, request.To, tags)
	if err != nil {
		return nil, err
	}

	keys := make([]TagKeySummary, 0, len(found))
	for _, key := range found {
		values := make([]TagValueSummary, 0, len(key.TopValues))
		for _, value := range key.TopValues {
			values = append(values, TagValueSummary{
				Value:           value.Value,
				CostMicrosTotal: value.CostMicrosTotal,
				RequestCount:    value.RequestCount,
				Share:           value.Share,
			})
		}
		keys = append(keys, TagKeySummary{
			Key:             key.Key,
			ValueCount:      key.ValueCount,
			CostMicrosTotal: key.CostMicrosTotal,
			RequestCount:    key.RequestCount,
			Coverage:        key.Coverage,
			TopValues:       values,
		})
	}
	return &getTagKeysResponse{Body: keys}, nil
}

// getActivity returns who used the calling customer's agents, and how much.
func (s *Server) getActivity(ctx context.Context, request *getActivityRequest) (*getActivityResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	buckets, err := s.store.CustomerActivity(ctx, customerID,
		toStoreActivityGranularity(request.Granularity.ptr()), request.From, request.To)
	if err != nil {
		return nil, err
	}

	activity := make([]ActivityBucket, 0, len(buckets))
	for _, bucket := range buckets {
		activity = append(activity, ActivityBucket{
			Bucket:       bucket.Bucket,
			ActiveUsers:  bucket.ActiveUsers,
			Sessions:     bucket.Sessions,
			Messages:     bucket.Messages,
			Calls:        bucket.Calls,
			VoiceMinutes: bucket.VoiceMinutes,
			PhoneMinutes: bucket.PhoneMinutes,
		})
	}
	return &getActivityResponse{Body: activity}, nil
}

// getAgentStats returns how the calling customer's agents ran over a window.
func (s *Server) getAgentStats(ctx context.Context, request *getAgentStatsRequest) (*getAgentStatsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if !request.To.After(request.From) {
		return nil, invalidRequest("to must be after from")
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	configID := value(request.Agent.ptr())
	if configID != "" {
		if _, err := s.store.AgentConfigs.Get(ctx, customerID, configID); err != nil {
			return nil, unknownOr(err, store.ErrNoAgentConfig, errUnknownConfig)
		}
	}

	peak, err := s.store.CustomerConcurrencyPeak(ctx, customerID, request.From, request.To)
	if err != nil {
		return nil, err
	}
	turns, err := s.store.CustomerTurns(ctx, customerID, configID, request.From, request.To)
	if err != nil {
		return nil, err
	}
	overall, tools, err := s.store.CustomerToolUsage(ctx, customerID, configID, request.From, request.To)
	if err != nil {
		return nil, err
	}

	stats := AgentStats{
		PeakConcurrentSessions: peak.Sessions,
		PeakAt:                 peak.At,
		Sessions:               turns.Sessions,
		AvgTurns:               share(turns.Turns, turns.Sessions),
		ToolCalls:              toToolStats(overall, turns.Sessions),
		Tools:                  make([]ToolStats, 0, len(tools)),
	}
	for _, tool := range tools {
		stats.Tools = append(stats.Tools, toToolStats(tool, turns.Sessions))
	}
	return &getAgentStatsResponse{Body: stats}, nil
}

func toToolStats(usage store.ToolUsage, sessions int64) ToolStats {
	return ToolStats{
		Tool:              usage.Tool,
		Calls:             usage.Calls,
		Failed:            usage.Failed,
		Sessions:          usage.Sessions,
		SessionShare:      share(usage.Sessions, sessions),
		AvgTurnsBeforeUse: usage.AvgTurnsBeforeUse,
		AvgTokens:         usage.AvgTokens,
		AvgMs:             usage.AvgMs,
		P99Ms:             usage.P99Ms,
		Loading:           usage.Loading,
		DefinitionTokens:  usage.DefinitionTokens,
		SummaryTokens:     usage.SummaryTokens,
	}
}

// share is part over whole, nil when whole is none.
func share(part, whole int64) *float64 {
	if whole == 0 {
		return nil
	}
	ratio := float64(part) / float64(whole)
	return &ratio
}

// runRollup aggregates every customer's request rows into a rollup table. It is a
// maintenance job over the whole deployment, so it takes the ops key and no customer.
func (s *Server) runRollup(ctx context.Context, request *runRollupRequest) (*runRollupResponse, error) {
	if !request.Body.To.After(request.Body.From) {
		return nil, invalidRequest("to must be after from")
	}
	if s.store == nil {
		return nil, errNoStatistics
	}

	granularity := toStoreGranularity(request.Body.Granularity)
	written, err := s.store.Buckets.Rollup(ctx, granularity, request.Body.From, request.Body.To)
	if err != nil {
		return nil, err
	}

	return &runRollupResponse{Body: RollupResult{Granularity: Granularity(granularity),
		BucketsWritten: written}}, nil
}

// parseTagFilter turns repeated "key:value" query parameters into a label filter. A tag
// key never contains a colon, so the first one separates the two.
func parseTagFilter(raw *[]string) (map[string]string, error) {
	if raw == nil || len(*raw) == 0 {
		return nil, nil
	}

	tags := make(map[string]string, len(*raw))
	for _, entry := range *raw {
		key, value, found := strings.Cut(entry, ":")
		if !found || key == "" {
			return nil, stack.Wrap(fmt.Errorf("the tag %q must have the format key:value", quote.Value(entry)))
		}
		tags[key] = value
	}
	return tags, nil
}

// toStoreGranularity defaults to hourly, matching the spec.
func toStoreGranularity(requested *Granularity) store.Granularity {
	if requested != nil && *requested == GranularityDaily {
		return store.Daily
	}
	return store.Hourly
}

// The widest window each granularity answers, in days, before the database reads every
// row in it.
const (
	maxHourlyStatsDays = 31
	maxDailyStatsDays  = 400
)

// checkStatsSpan refuses a window wider than the limit of its granularity. An end after now
// adds nothing to the span.
func checkStatsSpan(granularity store.Granularity, from, to, now time.Time) error {
	limit := maxHourlyStatsDays
	if granularity == store.Daily {
		limit = maxDailyStatsDays
	}
	if to.After(now) {
		to = now
	}
	span := to.Sub(from)
	if span <= time.Duration(limit)*24*time.Hour {
		return nil
	}
	days := int((span-1)/(24*time.Hour)) + 1
	return invalidRequest(fmt.Sprintf("the window is %d days long: with granularity %q, it must be %d days or shorter",
		days, granularity, limit))
}

// The spend defaults, matching the spec: the whole bill by where it went, and few enough
// groups to read.
const (
	defaultSpendGroupBy = "modality"
	defaultSpendGroups  = 6
)

// spendGroupByOldOrigin is who:origin's old name, refused rather than read as a cost label:
// no label key holds a ':', so it would answer the whole spend as one group.
const spendGroupByOldOrigin = "who:api_key"

// toStoreActivityGranularity defaults to daily, matching the spec.
func toStoreActivityGranularity(requested *ActivityGranularity) store.ActivityGranularity {
	if requested != nil && *requested == ActivityGranularityMonthly {
		return store.ActivityMonthly
	}
	return store.ActivityDaily
}

// toTier reports the effective tier, which is low-latency for a model that declares none.
func toTier(config routing.ProviderConfig) Tier {
	if config.Tier == routing.HighQuality {
		return HighQuality
	}
	return LowLatency
}

func providerHealth(health live.Health) ProviderHealth {
	return ProviderHealth{
		Available:    health.Available,
		Requests:     health.Requests,
		Errors:       health.Errors,
		ErrorRate:    health.ErrorRate(),
		LatencyMsAvg: health.LatencyMsAvg,
	}
}

// providerBenchmark leaves out what was not measured, and is nil for a model with no
// measurements at all.
func providerBenchmark(benchmark routing.Benchmark) *ProviderBenchmark {
	if benchmark == (routing.Benchmark{}) {
		return nil
	}
	measured := func(v float64) *float64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	counted := func(v int) *int {
		if v == 0 {
			return nil
		}
		return &v
	}
	return &ProviderBenchmark{
		Elo:                   counted(benchmark.Elo),
		CharactersPerSecond:   measured(benchmark.CharactersPerSecond),
		WordErrorRate:         measured(benchmark.WordErrorRate),
		LatencyMs:             counted(benchmark.LatencyMs),
		SearchIndex:           counted(benchmark.SearchIndex),
		CostPerTask:           measured(benchmark.CostPerTask),
		IntelligenceIndex:     counted(benchmark.IntelligenceIndex),
		OutputTokensPerSecond: measured(benchmark.OutputTokensPerSecond),
	}
}

// providerPrice is the token prices a model is billed at, and nil for a model not billed by
// the token. A customer is shown what they are charged, never the vendor's rates.
func (s *Server) providerPrice(modality Modality, config routing.ProviderConfig) *ProviderPrice {
	entry, _ := s.pricer.Entry(routing.ItemOf(routing.Modality(modality), config, nil))
	input, output := perMillion(entry.Prices[pricing.InputTokens]), perMillion(entry.Prices[pricing.OutputTokens])
	if input == 0 && output == 0 {
		return nil
	}
	return &ProviderPrice{PerMillionInputTokens: &input, PerMillionOutputTokens: &output}
}

// perMillion is a rate in US dollars a million units, and zero for no rate. The factor is
// worked out first so a rate already per million comes back exactly as it was written.
func perMillion(rate pricing.Rate) float64 {
	if rate.Per == 0 {
		return 0
	}
	return rate.USD * (1_000_000 / float64(rate.Per))
}

var errMissingCustomer = apierr.ErrMissingCustomer

func unknownModality(modality Modality) APIError {
	return notConfigured(string(modality), fmt.Sprintf("this deployment does not route the modality %q", quote.Value(string(modality))))
}

// registerServer declares the operations served in server.go.
func (s *Server) registerServer(route *apirouting.Router) {
	route.Get("/{modality}/providers", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listProviders",
		Summary:     "List the models of a modality",
		Description: "Lists the models that this deployment routes for the modality, with the health, the benchmarks and the price of each. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The models"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listProviders))
	route.Get("/{modality}/routes", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listRoutes",
		Summary:     "List the capability shortcuts",
		Description: "Lists the capability shortcuts that have a title, in the order that the deployment sets. " +
			"Each shortcut has the models that it resolves to now. " +
			"A shortcut with no title is not in the list, but you can use it as a target. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The capability shortcuts"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listRoutes))
	route.Get("/{modality}/routes/{target}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "resolveTarget",
		Summary:     "Resolve a target",
		Description: "Returns the candidates for a provider/model name or a capability shortcut. The best candidate is first. " +
			"If the target does not exist, or no model of the shortcut supports the languages, the response is a 404. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The candidates. The best candidate is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.resolveTarget))
	route.Get("/{modality}/stats", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getStats",
		Summary:     "Get the usage of a modality",
		Description: "Returns the usage of the calling app for the modality. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each bucket, provider and model"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getStats))
	route.Get("/{modality}/stats/tags", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getTagStats",
		Summary:     "Get the usage by cost label",
		Description: "Returns the usage of the calling app for the modality, grouped by the values of one cost label. " +
			"For example, with key=project, the response has one row for each project and bucket. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each bucket and label value"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getTagStats))
	route.Get("/turns/stats", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getTurnStats",
		Summary:     "Get the turn latency",
		Description: "Returns the latency of the turns of the calling app. " +
			"The latency of a turn is the time from the final transcript of the user to the first audio of the agent. " +
			"The response also has separate latencies for the transcriber, the model and the voice. " +
			"The percentiles come from a histogram and are within 5% of the true values. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each bucket and agent"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.getTurnStats))
	route.Get("/stats/spend", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSpend",
		Summary:     "Get the spend",
		Description: "Returns the spend of the calling app across all modalities, grouped by group_by. " +
			"With \"modality\", each modality has a series. " +
			"With \"who:app\", \"who:origin\", \"who:user\", \"who:team\" or \"who:category\", each app, origin, user, team or usage category has a series. " +
			"With a cost label key, each value of the label has a series. " +
			"The origin is the API key that started the work, or the source of work that no key started, for example hook:chat. " +
			"Work with no team has the empty value under \"who:team\". " +
			"Under \"who:category\", a request with several usage categories counts once in each, so the rows add up to more than the total.\n" +
			"With scope=organization, the spend includes all apps of the organization. " +
			"Then each value under \"who:user\" is <app_id>/<user_id>.\n" +
			"Only the largest values have their own series. The other values are summed into one row with other set to true and the value \"other\". " +
			"Spend with no value of the label is in the row with the empty value. Because of this, the rows add up to the total.\n" +
			"The response includes the spend of today before a rollup runs. " +
			"A client device cannot call it.",
		// Declared rather than read off the input, so the default is documented without
		// being filled in: the handler tells a parameter left out from one sent.
		Parameters: []*huma.Param{
			{Name: "group_by", In: "query", Description: "The grouping of the spend: \"modality\", \"who:app\", \"who:origin\", \"who:user\", \"who:team\", \"who:category\" or a cost label key.", Schema: &huma.Schema{Type: huma.TypeString, Default: "modality"}},
			{Name: "limit", In: "query", Description: "The number of values that have their own series.", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(1), Maximum: bound(50), Default: 6}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each bucket and group. The oldest bucket is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.getSpend))
	route.Get("/stats/tags/keys", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getTagKeys",
		Summary:     "List the cost label keys",
		Description: "Lists the cost label keys on the requests of the calling app in the window, with the spend and the largest values of each key. " +
			"Use value_count to find a key that has only one value. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each label key. The key with the largest spend is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.getTagKeys))
	route.Get("/stats/activity", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getActivity",
		Summary:     "Get the activity",
		Description: "Returns the activity of the agents of the calling app for each bucket: the sessions, the responses, the calls and the active users. " +
			"The active users of a month are the distinct users in the month, so they are not the sum of the days. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "One row for each bucket. The oldest bucket is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.getActivity))
	route.Get("/stats/agents", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAgentStats",
		Summary:     "Get the agent statistics",
		Description: "Returns the statistics of the agents of the calling app for the whole window: the maximum number of sessions at the same time, and the calls of each tool. " +
			"With agent, the sessions, turns and tools are only those of that agent config. The peak is the peak of all agents. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The statistics of the window"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getAgentStats))
}

func (s *Server) registerManageRollup(route *apirouting.Router) {
	route.Post("/stats/rollup", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "runRollup",
		Summary:     "Run a rollup",
		Description: "Sums the requests of all modalities and customers of the region that answers into the rollup buckets. " +
			"The window extends to whole buckets. " +
			"If you run it again over the same window, it calculates the same buckets again. " +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:     []string{staffTag},
		Security: manageSecurity,
		Responses: map[string]*huma.Response{
			"200": {Description: "The rollup is complete"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.runRollup))
}

type listProvidersRequest struct {
	Modality Modality `path:"modality" doc:"The modality of the models."`
}

type listProvidersResponse struct {
	Body []Provider `nullable:"false"`
}

type listRoutesRequest struct {
	Modality Modality `path:"modality" doc:"The modality of the models."`
}

type listRoutesResponse struct {
	Body []Route `nullable:"false"`
}

type resolveTargetRequest struct {
	Modality Modality                `path:"modality" doc:"The modality of the models."`
	Target   string                  `path:"target" doc:"A provider/model name or a capability shortcut, for example en-low-latency."`
	Language optionalParam[[]string] `query:"language,explode" doc:"The languages that each candidate must support. It applies to a capability shortcut. Repeat the parameter for each language."`
}

type resolveTargetResponse struct {
	Body []Candidate `nullable:"false"`
}

type getStatsRequest struct {
	Modality    Modality                   `path:"modality" doc:"The modality of the usage."`
	Granularity optionalParam[Granularity] `query:"granularity"`
	From        time.Time                  `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To          time.Time                  `query:"to" doc:"The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket." required:"true"`
	Tag         optionalParam[[]string]    `query:"tag,explode" doc:"Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label."`
}

type getStatsResponse struct {
	Body []StatsBucket `nullable:"false"`
}

type getTagStatsRequest struct {
	Modality    Modality                   `path:"modality" doc:"The modality of the usage."`
	Key         string                     `query:"key" doc:"The cost label key to group by." required:"true"`
	Granularity optionalParam[Granularity] `query:"granularity"`
	From        time.Time                  `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To          time.Time                  `query:"to" doc:"The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket." required:"true"`
}

type getTagStatsResponse struct {
	Body []TagStatsBucket `nullable:"false"`
}

type getTurnStatsRequest struct {
	AgentId     optionalParam[string]      `query:"agent_id" doc:"The ID of an agent. Only its turns count. By default, the turns of all agents count."`
	Granularity optionalParam[Granularity] `query:"granularity"`
	From        time.Time                  `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To          time.Time                  `query:"to" doc:"The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket." required:"true"`
}

type getTurnStatsResponse struct {
	Body []TurnStatsBucket `nullable:"false"`
}

// SpendScope is whose spend a spend read counts, and whose events a usage read lists.
type SpendScope string

const (
	spendScopeApp          SpendScope = "app"
	spendScopeOrganization SpendScope = "organization"
)

func (SpendScope) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "SpendScope", "The apps that the result covers. "+
		"With app, the result covers only the calling app. With organization, it covers all apps of the organization of the calling app.", string(spendScopeApp), string(spendScopeOrganization))
}

type getSpendRequest struct {
	GroupBy     optionalParam[string]      `query:"group_by" doc:"The grouping of the spend: \"modality\", \"who:app\", \"who:origin\", \"who:user\", \"who:team\", \"who:category\" or a cost label key."`
	Scope       optionalParam[SpendScope]  `query:"scope" doc:"The apps that the result covers. With app, the result covers only the calling app. With organization, it covers all apps of the organization of the calling app. Defaults to app."`
	Granularity optionalParam[Granularity] `query:"granularity"`
	From        time.Time                  `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To          time.Time                  `query:"to" doc:"The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket." required:"true"`
	Limit       optionalParam[int]         `query:"limit" doc:"The maximum number of group_by values that get a series of their own. The router adds up all other values in one series with the value \"other\"." minimum:"1" maximum:"50"`
	Tag         optionalParam[[]string]    `query:"tag,explode" doc:"Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label."`
	Origin      optionalParam[string]      `query:"origin" doc:"An origin: a public API key, or the source of work that no key started, for example hook:chat. Only usage of this origin counts." maxLength:"255"`
	UserID      optionalParam[string]      `query:"user_id" doc:"The ID of an end user of the app. Only usage of this user counts." maxLength:"255"`
	Team        optionalParam[string]      `query:"team" doc:"The team. The team claim of the user tokens sets it. Only usage of this team counts." pattern:"^[A-Za-z0-9_.-]{1,59}$"`
	Category    optionalParam[[]string]    `query:"category,explode" doc:"The usage categories that the tokens set. Only usage with all these categories counts. Repeat the parameter for each category."`

	// APIKeyID is origin's old name, refused rather than ignored: a caller still sending it
	// would otherwise read every key's spend as if it were one key's.
	APIKeyID string `query:"api_key_id" hidden:"true"`
}

type getSpendResponse struct {
	Body []SpendBucket `nullable:"false"`
}

type getTagKeysRequest struct {
	From time.Time               `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To   time.Time               `query:"to" doc:"The end of the window. The window does not include this time." required:"true"`
	Tag  optionalParam[[]string] `query:"tag,explode" doc:"Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label."`
}

type getTagKeysResponse struct {
	Body []TagKeySummary `nullable:"false"`
}

type getActivityRequest struct {
	Granularity optionalParam[ActivityGranularity] `query:"granularity"`
	From        time.Time                          `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To          time.Time                          `query:"to" doc:"The end of the window. The window does not include this time." required:"true"`
}

type getActivityResponse struct {
	Body []ActivityBucket `nullable:"false"`
}

type getAgentStatsRequest struct {
	From  time.Time             `query:"from" doc:"The start of the window. The window includes this time." required:"true"`
	To    time.Time             `query:"to" doc:"The end of the window. The window does not include this time." required:"true"`
	Agent optionalParam[string] `query:"agent" doc:"The ID of an agent config. Only its sessions count. By default, the sessions of all agents count."`
}

type getAgentStatsResponse struct {
	Body AgentStats
}

// AgentStats is how a customer's agents ran over a window, across all of them.
type AgentStats struct {
	PeakConcurrentSessions int64       `json:"peak_concurrent_sessions" doc:"The maximum number of sessions that were open at the same time. A session that is still open counts until now."`
	PeakAt                 *time.Time  `json:"peak_at" nullable:"true" doc:"The time when the number of open sessions first reached the peak. It is null if no session was open in the window."`
	Sessions               int64       `json:"sessions" doc:"The number of sessions with a turn in the window. The session_share of a tool is a share of this number."`
	AvgTurns               *float64    `json:"avg_turns" nullable:"true" doc:"The average number of turns of a session in the window. A turn is a reply that was not rewound. Delegated work that returns after its turn ended also counts. It is null if no session had a turn."`
	ToolCalls              ToolStats   `json:"tool_calls" doc:"The totals of all tool calls in the window. On this row, tool is empty."`
	Tools                  []ToolStats `json:"tools" nullable:"false" doc:"One row for each tool. The tool with the most calls is first."`
}

// ToolStats is how often a tool ran and what it cost.
type ToolStats struct {
	Tool              string   `json:"tool"`
	Calls             int64    `json:"calls"`
	Failed            int64    `json:"failed" doc:"The number of calls that ended with an error."`
	Sessions          int64    `json:"sessions" doc:"The number of sessions that called the tool at least once."`
	SessionShare      *float64 `json:"session_share" nullable:"true" minimum:"0" doc:"The share of the sessions of the window that called the tool, from 0 to 1. It is null if no session had a turn."`
	AvgTurnsBeforeUse *float64 `json:"avg_turns_before_use" nullable:"true" doc:"The average number of turns of a session before its first call of the tool. The value 0 is a call on the first turn. It is null on the row of all tools."`
	AvgTokens         float64  `json:"avg_tokens" doc:"The average size of the arguments and the result of a call, in tokens. The size is an estimate."`
	AvgMs             *float64 `json:"avg_ms" nullable:"true" doc:"The average time from the start of a call to its result, in milliseconds. It is null if no call has a time."`
	P99Ms             *float64 `json:"p99_ms" nullable:"true"`
	Loading           string   `json:"loading" doc:"How the model got the tool in the latest call: full, summary or deferred. It is empty if no call recorded it, for example for old calls and built-in tools."`
	DefinitionTokens  *int64   `json:"definition_tokens" nullable:"true" doc:"The size of the full definition of the tool in each turn that has it, in tokens: the name, the description and the schema. The size is an estimate. It is null if no call recorded it."`
	SummaryTokens     *int64   `json:"summary_tokens" nullable:"true" doc:"The size of the definition as a summary, in tokens. It is null if loading is not summary."`
}

type runRollupRequest struct {
	Body RollupRequest
}

type runRollupResponse struct {
	Body RollupResult
}

// ActivityBucket is the ActivityBucket schema.
type ActivityBucket struct {
	ActiveUsers  int64     `json:"active_users" doc:"The number of distinct end users who opened a session or asked an agent something in the bucket. A guest who later became a known user counts as that user. A caller with no user ID and an anonymous user do not count."`
	Bucket       time.Time `json:"bucket"`
	Calls        int64     `json:"calls"`
	Messages     int64     `json:"messages" doc:"The number of responses of the agents."`
	PhoneMinutes float64   `json:"phone_minutes" doc:"The part of voice_minutes from calls with a phone number."`
	Sessions     int64     `json:"sessions"`
	VoiceMinutes float64   `json:"voice_minutes" doc:"The total length of the calls, in minutes. A call that still runs counts until now."`
}

// ActivityGranularity Separate from Granularity, and coarser, because distinct users cannot be summed: a month of them is who came back rather than the sum of its days.
type ActivityGranularity string

// Defines values for ActivityGranularity.
const (
	ActivityGranularityDaily   ActivityGranularity = "daily"
	ActivityGranularityMonthly ActivityGranularity = "monthly"
)

// Valid indicates whether the value is a known member of the ActivityGranularity enum.
func (e ActivityGranularity) Valid() bool {
	switch e {
	case ActivityGranularityDaily:
		return true
	case ActivityGranularityMonthly:
		return true
	default:
		return false
	}
}

func (ActivityGranularity) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "ActivityGranularity", "The length of an activity bucket. With daily, a bucket is one day. With monthly, a bucket is one month.", "daily", "monthly")
	registry.Map()["ActivityGranularity"].Default = "daily"
	return ref
}

// Candidate is the Candidate schema.
type Candidate struct {
	CanRecord *bool          `json:"can_record,omitempty" doc:"If true, the candidate can record speech. The router sets it only for the modality tts."`
	Health    ProviderHealth `json:"health"`
	Model     string         `json:"model"`
	Provider  string         `json:"provider"`
}

// Granularity is the Granularity schema.
type Granularity string

// Defines values for Granularity.
const (
	GranularityDaily  Granularity = "daily"
	GranularityHourly Granularity = "hourly"
)

// Valid indicates whether the value is a known member of the Granularity enum.
func (e Granularity) Valid() bool {
	switch e {
	case GranularityDaily:
		return true
	case GranularityHourly:
		return true
	default:
		return false
	}
}

func (Granularity) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "Granularity", "", "hourly", "daily")
	registry.Map()["Granularity"].Default = "hourly"
	return ref
}

// ProviderBenchmark What Artificial Analysis measured for this model, refreshed by hand rather than live. A field is absent when the model was not measured on it.
type ProviderBenchmark struct {
	CharactersPerSecond   *float64 `json:"characters_per_second,omitempty" doc:"The number of characters that a text-to-speech model makes into speech each second, on the API of the vendor." example:"115"`
	CostPerTask           *float64 `json:"cost_per_task,omitempty" doc:"The cost of one task of the search benchmark, in US dollars. It includes the searches and the tokens of the model that answers." example:"0.127"`
	Elo                   *int     `json:"elo,omitempty" doc:"The Elo rating of a text-to-speech model in the speech arena." example:"1273"`
	IntelligenceIndex     *int     `json:"intelligence_index,omitempty" doc:"The Artificial Analysis Intelligence Index of a text model, at the reasoning effort that the router uses." example:"33"`
	LatencyMs             *int     `json:"latency_ms,omitempty" doc:"The time from the end of speech to the final transcript of a speech-to-text model, in milliseconds." example:"490"`
	OutputTokensPerSecond *float64 `json:"output_tokens_per_second,omitempty" doc:"The number of tokens that a text model writes each second, on the host that the router calls." example:"330"`
	SearchIndex           *int     `json:"search_index,omitempty" doc:"The Artificial Analysis Search Index of a search provider, from 0 to 100." example:"74"`
	WordErrorRate         *float64 `json:"word_error_rate,omitempty" doc:"The streaming AA-WER of a speech-to-text model, from 0 to 1." example:"0.027"`
}

func (*ProviderBenchmark) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["elo"].Format = ""
	schema.Properties["intelligence_index"].Format = ""
	schema.Properties["latency_ms"].Format = ""
	schema.Properties["search_index"].Format = ""
	schema.Description = "The Artificial Analysis measurements of the model. A field is absent if Artificial Analysis did not measure it."
	return schema
}

// ProviderHealth is the ProviderHealth schema.
type ProviderHealth struct {
	Available    bool    `json:"available" doc:"If true, the model is healthy. It is false when the health window has 3 or more requests and the error rate is 0.5 or higher. It is also false for one health window after a fatal error, for example an account that the vendor does not accept."`
	ErrorRate    float64 `json:"error_rate"`
	Errors       int64   `json:"errors"`
	LatencyMsAvg float64 `json:"latency_ms_avg"`
	Requests     int64   `json:"requests" doc:"The number of requests in the current health window."`
}

// ProviderPrice What this deployment is billed for the model, in US dollars. A rate is absent when the model is not billed by that unit.
type ProviderPrice struct {
	PerMillionInputTokens  *float64 `json:"per_million_input_tokens,omitempty" example:"0.75"`
	PerMillionOutputTokens *float64 `json:"per_million_output_tokens,omitempty" example:"3.75"`
}

func (*ProviderPrice) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The token prices of the model, in US dollars for each million tokens. It is absent if the model has no token prices."
	return schema
}

// RollupRequest is the RollupRequest schema.
type RollupRequest struct {
	From        time.Time    `json:"from"`
	Granularity *Granularity `json:"granularity,omitempty"`
	To          time.Time    `json:"to"`
}

// RollupResult is the RollupResult schema.
type RollupResult struct {
	BucketsWritten int64       `json:"buckets_written"`
	Granularity    Granularity `json:"granularity"`
}

// SpendBucket is the SpendBucket schema.
type SpendBucket struct {
	Bucket          time.Time `json:"bucket"`
	CostMicrosTotal int64     `json:"cost_micros_total" doc:"The cost, in millionths of a US dollar."`
	Other           bool      `json:"other,omitempty" doc:"If true, the row adds up all values that have no series of their own, and its value is \"other\". It is not set for a real value that is named \"other\"."`
	RequestCount    int64     `json:"request_count"`
	Value           string    `json:"value" doc:"The value of the group_by grouping for the row, for example a modality or a label value. The empty string is the spend with no value for the grouping." example:"support"`
}

// StatsBucket is the StatsBucket schema.
type StatsBucket struct {
	AudioMsTotal           int64     `json:"audio_ms_total" doc:"The billable audio, transcribed or made, in milliseconds."`
	Bucket                 time.Time `json:"bucket"`
	CachedInputTokensTotal int64     `json:"cached_input_tokens_total" doc:"The part of the input tokens that came from the cache of the provider."`
	CharactersTotal        int64     `json:"characters_total" doc:"The billable characters of text. It is 0 for providers that bill by audio."`
	CostMicrosTotal        int64     `json:"cost_micros_total" doc:"The cost, in millionths of a US dollar."`
	ErrorCount             int64     `json:"error_count"`
	ImagesTotal            int64     `json:"images_total" doc:"The number of billable images."`
	InputTokensTotal       int64     `json:"input_tokens_total" doc:"The number of input tokens, with the cached tokens."`
	Label                  string    `json:"label,omitempty" doc:"The name to show in place of provider and model. Only the model that the router selects for its own checks has it: guardrails, the prompt injection screen and turn-taking."`
	LatencyP50Ms           *float64  `json:"latency_p50_ms,omitempty" nullable:"true"`
	LatencyP95Ms           *float64  `json:"latency_p95_ms,omitempty" nullable:"true"`
	Model                  string    `json:"model"`
	OutputTokensTotal      int64     `json:"output_tokens_total" doc:"The number of output tokens, with the reasoning tokens."`
	Provider               string    `json:"provider"`
	RequestCount           int64     `json:"request_count"`
	Uptime                 *float64  `json:"uptime,omitempty" doc:"The share of the requests in the bucket that succeeded." nullable:"true"`
}

// TagKeySummary is the TagKeySummary schema.
type TagKeySummary struct {
	CostMicrosTotal int64             `json:"cost_micros_total"`
	Coverage        float64           `json:"coverage" doc:"The share of the requests of the window that have this key, from 0 to 1."`
	Key             string            `json:"key" example:"product"`
	RequestCount    int64             `json:"request_count"`
	TopValues       []TagValueSummary `json:"top_values" doc:"The ten values with the largest spend. The value with the largest spend is first." nullable:"false"`
	ValueCount      int64             `json:"value_count" doc:"The number of distinct values of the key."`
}

// TagStatsBucket is the TagStatsBucket schema.
type TagStatsBucket struct {
	AudioMsTotal           int64     `json:"audio_ms_total"`
	Bucket                 time.Time `json:"bucket"`
	CachedInputTokensTotal int64     `json:"cached_input_tokens_total"`
	CharactersTotal        int64     `json:"characters_total"`
	CostMicrosTotal        int64     `json:"cost_micros_total" doc:"The cost, in millionths of a US dollar."`
	ErrorCount             int64     `json:"error_count"`
	ImagesTotal            int64     `json:"images_total"`
	InputTokensTotal       int64     `json:"input_tokens_total"`
	LatencyP50Ms           *float64  `json:"latency_p50_ms,omitempty" nullable:"true"`
	LatencyP95Ms           *float64  `json:"latency_p95_ms,omitempty" nullable:"true"`
	OutputTokensTotal      int64     `json:"output_tokens_total"`
	RequestCount           int64     `json:"request_count"`
	TagKey                 string    `json:"tag_key" example:"project"`
	TagValue               string    `json:"tag_value" example:"moderation"`
	Uptime                 *float64  `json:"uptime,omitempty" nullable:"true"`
}

// TagValueSummary is the TagValueSummary schema.
type TagValueSummary struct {
	CostMicrosTotal int64   `json:"cost_micros_total"`
	RequestCount    int64   `json:"request_count"`
	Share           float64 `json:"share" doc:"The share of the spend of the key that has this value, from 0 to 1. If the key has no spend, it is the share of the requests."`
	Value           string  `json:"value" example:"support"`
}

// Tier What the model optimises for.
type Tier string

// Defines values for Tier.
const (
	HighQuality Tier = "high-quality"
	LowLatency  Tier = "low-latency"
)

// Valid indicates whether the value is a known member of the Tier enum.
func (e Tier) Valid() bool {
	switch e {
	case HighQuality:
		return true
	case LowLatency:
		return true
	default:
		return false
	}
}

func (Tier) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "Tier", "The tier of the model. With low-latency, the model answers fast. With high-quality, the model gives better answers more slowly.", "low-latency", "high-quality")
}

// TurnStatsBucket is the TurnStatsBucket schema.
type TurnStatsBucket struct {
	AgentId          string    `json:"agent_id"`
	AudioOutMsTotal  float64   `json:"audio_out_ms_total" doc:"The total speech of the agent in the bucket, in milliseconds."`
	Bucket           time.Time `json:"bucket"`
	InterruptedCount int64     `json:"interrupted_count" doc:"The number of turns that a participant interrupted before the turn ended."`
	LlmTtftP50Ms     *float64  `json:"llm_ttft_p50_ms,omitempty" nullable:"true"`
	LlmTtftP95Ms     *float64  `json:"llm_ttft_p95_ms,omitempty" nullable:"true"`
	RoundtripP50Ms   *float64  `json:"roundtrip_p50_ms,omitempty" doc:"The median time from the final transcript to the first audio of the agent, in milliseconds." nullable:"true"`
	RoundtripP95Ms   *float64  `json:"roundtrip_p95_ms,omitempty" nullable:"true"`
	RoundtripP99Ms   *float64  `json:"roundtrip_p99_ms,omitempty" nullable:"true"`
	SttLatencyP50Ms  *float64  `json:"stt_latency_p50_ms,omitempty" nullable:"true"`
	SttLatencyP95Ms  *float64  `json:"stt_latency_p95_ms,omitempty" nullable:"true"`
	TtsTtfbP50Ms     *float64  `json:"tts_ttfb_p50_ms,omitempty" nullable:"true"`
	TtsTtfbP95Ms     *float64  `json:"tts_ttfb_p95_ms,omitempty" nullable:"true"`
	TurnCount        int64     `json:"turn_count"`
}
