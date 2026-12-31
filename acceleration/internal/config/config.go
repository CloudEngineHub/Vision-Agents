// Package config holds the settings the router runs with: where Postgres and Redis are,
// how a caller proves who it is, and where the capability files live.
//
// A deployment writes them in a YAML file and points the router at it, with `--config
// /etc/router.yaml` or ROUTER_CONFIG_FILE. Saying nothing picks one of the files embedded
// here by ROUTER_ENV: a laptop, the test suites and the hosted staging deployment each
// have one, and none of them holds a secret.
//
// Every ROUTER_ variable the router used to read directly still wins over the file, so a
// chart, compose and .env keep working with nothing changed. The effective settings are
// written back into the environment on the way out, because the other commands in this
// repository and the packages that hold their own credentials still read them there.
package config

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/echocancel/echodelay"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/logging"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
)

const (
	// EnvVar names which embedded file to start from. Unset means Local.
	EnvVar = "ROUTER_ENV"
	// FileVar is a path to a file of the deployment's own, and is what --config sets.
	FileVar = "ROUTER_CONFIG_FILE"
)

const (
	Local   = "local"
	Testing = "testing"
	Staging = "staging"
)

//go:embed *.yaml
var files embed.FS

// Config is everything the router reads before it serves anything.
type Config struct {
	// Addr is where to listen, which behind a load balancer is not where anyone reaches
	// the router. PublicURL is that. Telephony vendors call the router back on
	// RegionPublicURL when it is set, and on PublicURL when it is not.
	Addr string `koanf:"addr"`
	// ListenFD is a listening socket this process inherited, served in place of Addr. A
	// supervisor that keeps the socket open across processes passes it, so a new router
	// takes connections from the same queue the old one did and none is refused between
	// them. Zero means listen on Addr.
	ListenFD  int    `koanf:"listen_fd"`
	PublicURL string `koanf:"public_url"`
	// RegionPublicURL is the public address of this region's routers only, such as
	// https://region-1.router.example.com. Telephony vendors get it for a call's callbacks and a
	// Twilio number's webhook, so they call back the region that placed the call. Empty means vendors
	// get PublicURL, and a request through a foreign gateway is served.
	RegionPublicURL string `koanf:"region_public_url"`
	// LogLevel is the level of every logger (warn), or a JSON object of a level per logger
	// name, where "*" is every logger not named ({"*": "warn", "turn": "info"}).
	LogLevel string `koanf:"log_level"`
	// Development enables development-only features such as auth.mode=noauth (DEVELOPMENT=true).
	Development bool `koanf:"development"`
	// DashboardURL is where a finished connector consent sends the browser when no return_url
	// was given, and the page a consent is launched from.
	DashboardURL string `koanf:"dashboard_url"`
	// TrustedProxies are the CIDR ranges this deployment's own proxies sit in, and they
	// decide how much of X-Forwarded-For is believed. Empty means none of it is.
	TrustedProxies []string `koanf:"trusted_proxies"`
	// RoutingConfig and PhoneConfig are paths to the capability files. Empty means the
	// ones embedded in the binary.
	RoutingConfig string `koanf:"routing_config"`
	PhoneConfig   string `koanf:"phone_config"`
	// PricesFile is a price file of the deployment's own, laid over the embedded vendor.json
	// when the router loads the price list into its database. Empty loads vendor.json alone.
	PricesFile string `koanf:"prices_file"`
	// VoicesBucketURL is where the recordings behind a customer's own voice are kept.
	VoicesBucketURL string `koanf:"voices_bucket_url"`
	// KnowledgeBucketURL is where a file uploaded to a knowledge base waits until it is read.
	// It is deleted once read, so the bucket holds only what is still to be read.
	KnowledgeBucketURL string `koanf:"knowledge_bucket_url"`
	// MockProviders builds the mock/* speech, voice and language models the load
	// benchmark runs against. They reach no vendor, recognise nothing and say nothing, so
	// a thousand conversations cost what one does. Off by default: with it off the
	// catalogue still declares them and nothing can be built for them, which is what a
	// deployment carrying real traffic wants.
	MockProviders bool `koanf:"mock_providers"`
	// PprofAddr serves net/http/pprof on its own listener, never the public one. Empty
	// means no profiling endpoint.
	PprofAddr string `koanf:"pprof_addr"`
	// MetricsAddr serves Prometheus metrics at /metrics on its own listener, never the
	// public one. Empty means no metrics endpoint.
	MetricsAddr string `koanf:"metrics_addr"`
	// MetricsOwn is true when no other router serves MetricsAddr, as when a supervisor gives each
	// router a port of its own. The router then serves metrics through its drain, and for 60 s
	// after it has ended its sessions and finished its last writes, so the counts of the drain get
	// scraped.
	MetricsOwn bool `koanf:"metrics_own"`
	// Shard names the part of a deployment this router is in, when its calls are kept apart
	// from what every part shares (see Postgres.ShardDSN and Redis.Shard). Empty is a
	// deployment of one part.
	Shard string `koanf:"shard"`
	// Shards names every shard of the deployment, this one's included. No shard opens
	// another's database: they agree on the list (node:shards) and each runs its part of the
	// work queued for all of them.
	Shards     []string   `koanf:"shards"`
	Postgres   Postgres   `koanf:"postgres"`
	Redis      Redis      `koanf:"redis"`
	Node       Node       `koanf:"node"`
	Shutdown   Shutdown   `koanf:"shutdown"`
	Auth       Auth       `koanf:"auth"`
	RateLimit  RateLimit  `koanf:"rate_limit"`
	DataMove   DataMove   `koanf:"data_move"`
	Stream     Stream     `koanf:"stream"`
	Chat       Chat       `koanf:"chat"`
	Agent      Agent      `koanf:"agent"`
	Connectors Connectors `koanf:"connectors"`
	Runs       Runs       `koanf:"runs"`
	Episodes   Episodes   `koanf:"episodes"`
	Phone      Phone      `koanf:"phone"`
	Sandbox    Sandbox    `koanf:"sandbox"`
	// CodeSandbox is the sandbox code runs in, not the 10DLC Sandbox above.
	CodeSandbox CodeSandbox `koanf:"code_sandbox"`
	Models      Models      `koanf:"models"`
	Telnyx      Telnyx      `koanf:"telnyx"`
	Twilio      Twilio      `koanf:"twilio"`
	Usage       Usage       `koanf:"usage"`
	Knowledge   Knowledge   `koanf:"knowledge"`
	Limits           Limits           `koanf:"limits"`
	Permissions      Permissions      `koanf:"permissions"`
	ProviderAccounts ProviderAccounts `koanf:"provider_accounts"`
	// Async configures background task queueing, in-process or standalone worker pools,
	// queue selection, concurrency, and periodic scheduling.
	Async Async `koanf:"async"`
	// ShardRouting is which shard does work for a place, the same on every router of the
	// deployment. Unset, work stays on the router that received it.
	ShardRouting ShardRouting `koanf:"shard_routing"`
	// Retired says, of each setting the deployment set that is no longer read, what took its
	// place. The router warns of each once at start, and neither refuses to start over one
	// nor acts on it.
	Retired []string `koanf:"-"`
}

// chorusASRModeRetired is what took the place of agent.chorus_asr_mode, which once had every
// agent on the router shadow or act on chorus-asr: each agent chooses itself, and
// agent.floor_control_default is what one that chose nothing gets.
const chorusASRModeRetired = "agent.chorus_asr_mode (ROUTER_CHORUS_ASR_MODE) is no longer read: an agent chooses with " +
	"floor_control: {model: stream/chorus-asr} on its config or in its agent.yaml, and agent.floor_control_default " +
	"(ROUTER_FLOOR_CONTROL_DEFAULT) is what an agent that chose none gets"

// floorControlChorusASR and floorControlFlowController are what agent.floor_control_default
// may name, store.FloorControlChorusASR and store.FloorControlFlowController, which this
// package does not import.
const (
	floorControlChorusASR      = "stream/chorus-asr"
	floorControlFlowController = "flow-controller"
)

// minOverlapTimeout and maxOverlapTimeout bound agent.chorus_asr_overlap_timeout.
const (
	minOverlapTimeout = 100 * time.Millisecond
	maxOverlapTimeout = 450 * time.Millisecond
)

// ShardRouting sends a hook to the shard nearest the person it is for (shardmap.Map). A
// call goes by the country of the number dialled, a chat message by the shard that last served
// its user's own client, or the shard of its agent's region when that is not the default.
type ShardRouting struct {
	// Default is the shard of a country Countries does not list, such as us-east4.
	Default string `koanf:"default"`
	// Countries maps an ISO 3166-1 alpha-2 country code to its shard, such as DE=europe-west4.
	Countries map[string]string `koanf:"countries"`
	// Regions maps an agent region other than us to its shard, such as eu=europe-west4.
	Regions map[string]string `koanf:"regions"`
	// Home is the shard holding the configs, where an app or agent on shardmap.PolicyUSEast
	// has its work done, such as us-east4.
	Home string `koanf:"home"`
	// Residency maps a geography, us, eu or ca, to its shards in order of preference, where an
	// app or agent on its residency policy has its work done and nowhere else, such as
	// us=us-east4|us-west1.
	Residency map[string][]string `koanf:"residency"`
}

// Knowledge is the knowledge store's settings.
type Knowledge struct {
	// StreamCost is what the knowledge provider charges the operator, by meter: bytes_queried
	// and bytes_returned for a query, bytes_written for a write (its minimum is per request),
	// byte_hours for storage. Each call's cost under it is kept beside its row as
	// attributes.provider_cost_micros; what a customer pays is the price list's. It is here,
	// not in code, so a change in the provider's prices is a change of config.
	StreamCost map[string]pricing.Rate `koanf:"stream_cost"`
	// MinChunk is the smallest size, in bytes, a document is cut at: a smaller chunk_size is
	// raised to it.
	MinChunk int `koanf:"min_chunk"`
	// MaxHeading is how many bytes of a heading are repeated in each later passage of its
	// section and in every passage's source.
	MaxHeading int `koanf:"max_heading"`
	// Regions maps each region knowledge is kept in, such as eu, to the turbopuffer region
	// serving it, such as aws-eu-central-1. The default region, us, is always served: left
	// out here, at TURBOPUFFER_REGION, then gcp-us-central1, as before. A customer whose
	// policies name a region mapped to none has its knowledge refused.
	Regions map[string]string `koanf:"regions"`
}

// LimitsMode is how much of credit, the spend hard limit and the customers' spend limits the
// router enforces.
type LimitsMode string

// PermissionsMode says whether the router refuses end-user devices that lack a permission.
type PermissionsMode string

// ProviderAccountsMode controls rollout of profile-backed provider account routing.
type ProviderAccountsMode string

const (
	// ProviderAccountsLegacy keeps pre-profile selection active.
	ProviderAccountsLegacy ProviderAccountsMode = "legacy"
	// ProviderAccountsShadow compares profile-backed selection against legacy without
	// sending a second upstream call or writing a second usage event.
	ProviderAccountsShadow ProviderAccountsMode = "shadow"
	// ProviderAccountsEnforce routes matching traffic through the compiled account bindings.
	ProviderAccountsEnforce ProviderAccountsMode = "enforce"
)

const (
	// PermissionsEnforce refuses them.
	PermissionsEnforce PermissionsMode = "enforce"
	// PermissionsShadow only logs `would refuse` and lets the request through.
	PermissionsShadow PermissionsMode = "shadow"
	// PermissionsOff does not check, not even the apps in Permissions.EnforceApps.
	PermissionsOff PermissionsMode = "off"
)

const (
	// LimitsEnforce refuses what they refuse.
	LimitsEnforce LimitsMode = "enforce"
	// LimitsShadow works every refusal out, logs it as would refuse, and admits the request.
	LimitsShadow LimitsMode = "shadow"
	// LimitsOff refuses nothing for money. Work is still priced, recorded and shipped.
	LimitsOff LimitsMode = "off"
)

const (
	// AsyncBackendAsynq backs async task queues with Redis via asynq (staging & production).
	AsyncBackendAsynq = "asynq"
	// AsyncBackendInProcess runs async tasks through an in-memory worker pool inside this
	// process (default in local development and testing).
	AsyncBackendInProcess = "in_process"

	// AsyncScopeBoth runs both shard-scoped and global-scoped queues.
	AsyncScopeBoth = "both"
	// AsyncScopeShard runs only shard-scoped queues (e.g. regional `router async-worker`).
	AsyncScopeShard = "shard"
	// AsyncScopeGlobal runs only global-scoped queues (e.g. global `router async-worker`).
	AsyncScopeGlobal = "global"
)

// AsyncQueueNames are the canonical queue names accepted by async.worker.queues and
// async.worker.queue_concurrency. Kept in sync with internal/tasks/queues.go.
var AsyncQueueNames = []string{
	"events",
	"webhooks",
	"media",
	"image-post",
	"image-draw",
	"knowledge",
	"knowledge-files",
	"simulations",
	"maintenance",
}

// Async configures background task processing: Celery-style queue selection, concurrency,
// per-queue caps, backend choice (asynq vs in_process), and periodic scheduling.
type Async struct {
	// Backend is "asynq" (Redis) or "in_process" (in-memory worker pool).
	Backend string `koanf:"backend"`
	// Scope restricts which Redis scope workers process: "both" (default), "shard", or "global".
	Scope string `koanf:"scope"`
	// Worker configures the embedded or standalone async worker pool.
	Worker AsyncWorker `koanf:"worker"`
	// Scheduler configures periodic maintenance tasks (asynq.Scheduler / in-process ticker).
	Scheduler AsyncScheduler `koanf:"scheduler"`
}

// AsyncWorker configures which queues a router or `router async-worker` process consumes and
// how many tasks run concurrently.
type AsyncWorker struct {
	// Enabled starts the worker pool in this process. Set false on API pods when all queues
	// are offloaded to dedicated `router async-worker` pods.
	Enabled bool `koanf:"enabled"`
	// Queues selects which queues to process, Celery-style:
	//   ["all"]                       process every queue for this scope
	//   ["events", "webhooks"]        process only the named queues (default weights)
	//   ["events:10", "webhooks:6"]   process named queues with explicit priority weights
	Queues []string `koanf:"queues"`
	// Concurrency is the maximum number of concurrent tasks across general queues.
	Concurrency int `koanf:"concurrency"`
	// QueueConcurrency sets hard per-queue concurrency caps (e.g. knowledge-files=2,
	// image-draw=2) run in their own worker pools so heavy tasks never starve fast queues.
	QueueConcurrency map[string]int `koanf:"queue_concurrency"`
	// StrictPriority always drains higher-priority queues before lower-priority ones.
	StrictPriority bool `koanf:"strict_priority"`
	// ShutdownTimeout bounds how long SIGTERM waits for active tasks to finish.
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout"`
}

// AsyncScheduler configures periodic task scheduling.
type AsyncScheduler struct {
	Enabled bool `koanf:"enabled"`
}

// Permissions holds the settings for end-user permissions.
type Permissions struct {
	// Mode is enforce, shadow or off. Empty is shadow.
	Mode PermissionsMode `koanf:"mode"`
	// EnforceApps are the apps the router runs in enforce when Mode is shadow, so enforce can be
	// turned on one app at a time. Mode off checks none of them.
	EnforceApps []string `koanf:"enforce_apps"`
}

// ProviderAccounts configures the private per-deployment account and serving profile overlay.
type ProviderAccounts struct {
	// File is the path to provider-accounts.yaml. Mutually exclusive with YAML.
	File string `koanf:"file"`
	// YAML carries the inline provider-accounts.yaml document (ROUTER_PROVIDER_ACCOUNTS_YAML).
	// Mutually exclusive with File.
	YAML string `koanf:"yaml"`
	// Mode is legacy (default), shadow or enforce.
	Mode ProviderAccountsMode `koanf:"mode"`
	// EnforceApps limits enforcement to specific app IDs when non-empty.
	EnforceApps []string `koanf:"enforce_apps"`
	// EnforceRegions limits enforcement to specific routing regions when non-empty.
	EnforceRegions []string `koanf:"enforce_regions"`
	// EnforceOperations limits enforcement to specific profile operations when non-empty.
	EnforceOperations []string `koanf:"enforce_operations"`
}

// Limits is what the router does about an organization's money before its work: a suspension,
// its credit, the operator's spend hard limit and its budgets.
type Limits struct {
	// Mode is enforce, shadow or off. Empty is enforce.
	Mode LimitsMode `koanf:"mode"`
	// SlackToken and SlackChannel are where the operator is told the first time each
	// organization is refused at its credit, the spend hard limit or its own spend limits, and
	// of each day an organization's spend jumps past its own baseline: a bot token holding
	// chat:write, and the id of a channel the bot is a member of. Either empty tells nobody.
	SlackToken   string `koanf:"slack_token"`
	SlackChannel string `koanf:"slack_channel"`
	// AppURL and StaffURL are the pages each Slack notice links to, as URLs in which
	// {organization} and {app} stand for the organization's and the app's ids: the app's own
	// page, and the operator's. Either empty links nothing.
	AppURL   string `koanf:"app_url"`
	StaffURL string `koanf:"staff_url"`
	// RefusalsByAppOrganizations lists the organizations whose admissions over a money limit are
	// counted by app in router_limit_refusals_by_app_total: the app's paid work is refused, its free
	// work (free models, guest tokens) still runs, and one turn can add more than one. Keep the list
	// short: each app adds a series.
	RefusalsByAppOrganizations []string `koanf:"refusals_by_app_organizations"`
	// UnfundedHourlyLimitMicros caps aggregate billable spend across all unfunded organizations
	// (usage.Standing.Funded == false) in a UTC hour; 0 turns it off.
	UnfundedHourlyLimitMicros int64 `koanf:"unfunded_hourly_limit_micros"`
	// UnfundedDailyLimitMicros caps aggregate billable spend across all unfunded organizations
	// (usage.Standing.Funded == false) in a UTC day; 0 turns it off.
	UnfundedDailyLimitMicros int64 `koanf:"unfunded_daily_limit_micros"`
	// PlatformHourlyAlertMicros is an absolute hourly spend ceiling across all providers and
	// organizations that triggers a platform burn-rate Slack alert; 0 uses only the relative
	// 5x baseline (with a $50 floor) and $100 no-baseline threshold.
	PlatformHourlyAlertMicros int64 `koanf:"platform_hourly_alert_micros"`
}

// Usage is the usage service the router ships the rows it writes to. An empty URL is none:
// rows are written, and never shipped.
type Usage struct {
	// URL is the service's base URL, such as http://usage:8070.
	URL string `koanf:"url"`
	// Token is the service's ingest token.
	Token string `koanf:"token"`
	// ManageKey is the service's manage key (its USAGE_MANAGE_KEY), which `router usage
	// forget-user` calls the service's management API with. The router itself never uses it.
	ManageKey string `koanf:"manage_key"`
	// RedisURL is the Redis the service keeps every subject's spend in (its USAGE_REDIS_URL),
	// which the customer's spend limits are read from every second. Empty: they are read from
	// the service itself every few seconds.
	RedisURL string `koanf:"redis_url"`
}

// Models are the language models a customer serves themselves, named custom/<name>.
type Models struct {
	// PrivateEndpoints lets one be served from a private address or over plain http, such
	// as a vLLM server beside a self-hosted router. Off by default, and never on for a
	// router tenants share: there a tenant's endpoint would be a way into its network.
	PrivateEndpoints bool `koanf:"private_endpoints"`
}

// Postgres is where everything worth keeping is written. An empty DSN is a router that
// records nothing, which /health reports.
type Postgres struct {
	// DSN is the database every shard shares: tenancy, agents, connectors and phone numbers.
	// A deployment of one shard keeps everything there.
	DSN string `koanf:"dsn"`
	// ShardDSN is where this shard writes the calls, sessions and requests it runs. Empty
	// writes them to DSN.
	ShardDSN string `koanf:"shard_dsn"`
	// MigrateDSN is DSN's database as the role that owns its schema, which router migrate
	// connects with. Set, every other command checks the schema and never changes it. Empty
	// migrates with DSN on every start.
	MigrateDSN string `koanf:"migrate_dsn"`
	// ShardMigrateDSN is the same for ShardDSN's database.
	ShardMigrateDSN string `koanf:"shard_migrate_dsn"`
}

// Redis holds live provider health and the daily counters. An empty address is a router
// that routes without them.
type Redis struct {
	// Addr is the Redis every shard shares: caches, counters and which node holds a session.
	Addr     string `koanf:"addr"`
	Username string `koanf:"username"`
	Password string `koanf:"password"`
	// Shard is this shard's own Redis, for provider health and a session's events. An empty
	// address uses the shared one.
	Shard ShardRedis `koanf:"shard"`
}

// ShardRedis is one shard's own Redis.
type ShardRedis struct {
	Addr     string `koanf:"addr"`
	Username string `koanf:"username"`
	Password string `koanf:"password"`
}

// Node is how one process of a deployment is reached by the others, which is what lets a
// request for a session land on any of them.
type Node struct {
	// Advertise is the host and port this node's peers reach it at, which is not Addr:
	// Addr is where to listen, and a node listening on every interface still has one
	// address its peers use. Empty means this host's own address and the port from Addr,
	// which is right wherever a pod's address is reachable from its peers.
	Advertise string `koanf:"advertise"`
	// Listen is a second address, where only this node's peers reach it. Empty means they
	// reach it on Addr. It is what two processes sharing one Addr need, since a peer
	// asking about a session on Addr could land on the other.
	Listen string `koanf:"listen"`
}

// Shutdown is how a router stops.
type Shutdown struct {
	// Drain is how long a stopping router keeps the sessions it holds, after it stops
	// taking new work, before it ends the rest. Zero ends them as soon as HTTP has
	// drained. A voice call lasts minutes, so a deployment that lets an old process
	// finish its calls sets this to the longest one it will wait for.
	Drain time.Duration `koanf:"drain"`
}

// Auth decides who the router believes a caller is.
type Auth struct {
	// Mode is api_key, proxy, noauth or custom. Empty means api_key.
	Mode string `koanf:"mode"`
	// KMSKey names the KMS key that unwraps each ROUTER_AUTH_KEK_V<n>_WRAPPED at startup, so
	// the keyring itself is in no variable. Empty reads only the plain keys.
	KMSKey string `koanf:"kms_key"`
	// AppKeysKMSKey names the Cloud KMS key that wraps each app's data key. When it is set, the
	// router can open the records sealed under an app's data key. The README section «Each app's
	// data key» lists them. It seals new ones that way only with AppKeysSeal on. Leave it empty to
	// keep only the router's own key, as before.
	AppKeysKMSKey string `koanf:"app_keys_kms_key"`
	// AppKeysSeal seals each new record listed in the README section «Each app's data key» under the app's data key. It needs AppKeysKMSKey.
	// Turn it on only after every replica and every job that runs a router command runs a build that can open those records, since an older build cannot.
	// While KMS is down a write seals under the router's key instead, and router_app_key_seal_fallbacks_total counts these.
	AppKeysSeal bool `koanf:"app_keys_seal"`
	// AppKeysTTL is how long the router keeps using an app's data key after KMS unwrapped it,
	// before it asks KMS again.
	AppKeysTTL time.Duration `koanf:"app_keys_ttl"`
	// AppKeysStaleLimit is how long after its unwrap an app's data key is still used while
	// KMS fails. Past it, a secret under that key does not open until KMS answers again.
	AppKeysStaleLimit time.Duration `koanf:"app_keys_stale_limit"`
	// AppKeysKMSTimeout is how long the router may take for each KMS call on an app's data key,
	// together with the database read or insert that goes with it. That covers reading and
	// unwrapping a key, and wrapping and storing a new one.
	AppKeysKMSTimeout time.Duration `koanf:"app_keys_kms_timeout"`
	// SigningKeys are the HS256 keys accepted in proxy mode ("kid1:secret1,kid2:secret2").
	SigningKeys string `koanf:"signing_keys"`
	// ManageKeys are the HS256 keys accepted by the /v1/manage/* API ("kid1:secret1,kid2:secret2").
	// Empty disables the management API (400 not_configured).
	ManageKeys string `koanf:"manage_keys"`
}

// RateLimit caps what one of a customer's end users may spend in a day, for a customer
// whose policies set no number of their own. Either at 0 turns that half off.
type RateLimit struct {
	MessagesPerDay int64 `koanf:"messages_per_day"`
	TokensPerDay   int64 `koanf:"tokens_per_day"`
}

// DataMove is how long a customer moving to another deployment has to finish.
type DataMove struct {
	// Retention is how long recorded changes are kept, and how long an export keeps
	// recording them for. A move that takes longer than this starts again from an
	// export rather than resuming from a cursor nothing can honour.
	Retention time.Duration `koanf:"retention"`
}

// Stream is the deployment's own Stream app: the one the router acts in for every
// customer in deployment mode, and for its own customer in app mode.
type Stream struct {
	APIKey    string `koanf:"api_key"`
	APISecret string `koanf:"api_secret"`
	// UserToken is a fixed token the voice edge has always preferred to minting its own,
	// for the deployment's app only.
	UserToken string `koanf:"user_token"`
	// BaseURL is the Stream API the deployment's app is reached at. Empty is Stream's
	// default. It is read here once, so every app's client is told where to go rather than
	// each reading the environment for itself.
	BaseURL string `koanf:"base_url"`
	// Tenancy says whose app the router acts in. deployment, the default, is the
	// deployment's own app for every customer, as it always was. app is each customer's
	// own, acted in with the server token the gateway in front forwards for it.
	Tenancy string `koanf:"tenancy"`
	// Fallback is what app mode does for a customer with no token for its own app: deployment
	// writes it into the deployment's own app, as before, and refuse writes it nowhere.
	// Unset is refuse. Deployment mode never reads it.
	Fallback string `koanf:"fallback"`
	// AppID is the deployment's own app's id, which Stream is asked for when it is not
	// set. A pin naming it is finished with the deployment's own key, in either mode.
	AppID int64 `koanf:"app_id"`
	// MintURL is the gateway's internal mint endpoint, which signs the tokens a forwarded
	// server token cannot, and MintToken the bearer it expects.
	MintURL   string `koanf:"mint_url"`
	MintToken string `koanf:"mint_token"`
}

// What Stream.Tenancy holds.
const (
	TenancyDeployment = "deployment"
	TenancyApp        = "app"
)

// What Stream.Fallback holds.
const (
	FallbackDeployment = "deployment"
	FallbackRefuse     = "refuse"
)

// EffectiveFallback is what app mode does for a customer with no app of its own: refuse
// unless the deployment said otherwise, so leaving it out fails closed.
func (s Stream) EffectiveFallback() string {
	if s.Fallback == "" {
		return FallbackRefuse
	}
	return s.Fallback
}

// Chat is the settings of the router's side of Stream Chat's own delivery of messages.
type Chat struct {
	// InboundKeys are the ed25519 public keys Stream Chat signs its own delivery of messages
	// with, each the standard base64 of 32 bytes: one, or two while Stream rotates. Only
	// Stream holds the private key, and no app's secret is one. None leaves the inbound
	// endpoint off.
	InboundKeys []string `koanf:"inbound_keys"`
	// BridgeAddr serves ChatBridge, the gRPC service Chat shards deliver bridged channels'
	// events to, as h2c on a listener of its own, which only the load balancer that checks
	// Chat's certificate may reach. Empty means no ChatBridge.
	BridgeAddr string `koanf:"bridge_addr"`
	// BridgeCallers are the SPIFFE ids of the Chat shards that may call ChatBridge. The load
	// balancer puts the id of the caller's certificate in a header, and a call with any other id is
	// refused. Required with BridgeAddr. Set it on every process of a deployment bridged to Chat, also
	// on one that serves no ChatBridge: a process without it does nothing with its queued status,
	// window and resend tasks (see Bridged).
	BridgeCallers []string `koanf:"bridge_callers"`
	// BridgePeers are the CIDR ranges (or bare addresses) of the load balancer in front of
	// ChatBridge. A call whose connection comes from anywhere else is refused, since only the
	// load balancer sets the SPIFFE id header. Required with BridgeAddr.
	BridgePeers []string `koanf:"bridge_peers"`
	// BridgeHold is how long a bridged channel's event waits before it is sent, so an event Chat
	// wrote earlier but handed over later is still sent first: Chat hands each event over on its
	// own, which can swap two a few hundred milliseconds apart. 2s by default; 0 sends at once.
	BridgeHold time.Duration `koanf:"bridge_hold"`
}

// Bridged is whether this deployment is bridged to Chat. Every process of it answers the same,
// also one that serves no ChatBridge itself.
func (c Chat) Bridged() bool {
	return len(c.BridgeCallers) > 0
}

// Agent is how an agent holds a conversation, where that is the deployment's choice.
type Agent struct {
	// SpeculativeReplies starts a reply while the flow controller is still deciding
	// whether the words were meant for the agent, and holds it until the ruling says to
	// answer. It saves the ruling's round trip on every answered turn and pays for the
	// replies a ruling throws away. Off by default.
	SpeculativeReplies bool `koanf:"speculative_replies"`
	// UnifiedReplies has the conversation model rule on a settled turn in the reply it
	// writes to it, instead of asking the flow controller first. Off by default.
	UnifiedReplies bool `koanf:"unified_replies"`
	// ChatTimings shows how long each stage of a turn took after the agent's reply in its
	// chat channel, for a developer talking to the agent. Off by default: it is not something a
	// caller should read.
	ChatTimings bool `koanf:"chat_timings"`
	// ReplyHedge is how long a reply may say nothing, neither text nor a tool call, before the same
	// request is asked of another candidate of its target as well. Whichever says something first is
	// kept and the other is cancelled. It only applies to a target with more than one candidate.
	// 1.2s by default; 0 turns it off.
	ReplyHedge time.Duration `koanf:"reply_hedge"`
	// FlowHedge is ReplyHedge for the flow controller's decisions. A decision is a few tokens
	// the caller is waiting in silence for, and one that has said nothing after this is
	// stalled rather than thinking, so it is asked of another candidate far sooner than a
	// reply is. The question whether a person refuses a warm transfer is hedged the same way,
	// but after ReplyHedge when a judge rules the floor, since the conversation's model answers it then.
	// 400ms by default; 0 turns it off.
	FlowHedge time.Duration `koanf:"flow_hedge"`
	// FlowJudge routes the flow controller to a decision model, such as
	// typesafe/jev-latest, in place of a language model. Empty keeps the language model.
	FlowJudge string `koanf:"flow_judge"`
	// AudioFloorURL is a chorus-asr server (internal/audiofloor) for floor control: it rules
	// the floor of an agent whose floor_control opts in (store.FloorControl), or of every agent
	// that chose none where FloorControlDefault says so. AudioFloorAudio is how the audio is
	// sent: opus (the default) or pcm, for debugging. AudioFloorAPIKey is sent as a bearer
	// token on every request to a server behind a gateway that asks for one.
	AudioFloorURL    string `koanf:"chorus_asr_url"`
	AudioFloorAPIKey string `koanf:"chorus_asr_api_key"`
	AudioFloorAudio  string `koanf:"chorus_asr_audio"`
	// AudioFloorOverlapTimeout is how long the router waits for the server to rule on a
	// caller talking over the agent, before the flow controller rules instead: 250ms by
	// default, from 100ms to 450ms, as the agent stops within 800 ms of the caller's first
	// word and the first such check is asked 350 ms into it. A server that needs longer needs
	// to be faster. The checks of a pause keep the flow controller's own share of its deadline
	// (harness.HearDeadline).
	AudioFloorOverlapTimeout time.Duration `koanf:"chorus_asr_overlap_timeout"`
	// FloorControlDefault is what controls the floor of an agent that chose no floor control
	// of its own, on its config or its session: empty (the default) or flow-controller, the
	// flow controller, as every agent had before there was a choice; or stream/chorus-asr,
	// chorus-asr at the server's default point, on a router with AudioFloorURL. Without a
	// server the router warns once at start and the flow controller rules, refusing no session
	// for it. An agent's own choice always wins: stream/chorus-asr with its own max_wait_ms, or
	// flow-controller to keep the flow controller whatever this says. It is a default of the
	// floor control's model alone, not a mode: which transcriber writes the words does not
	// change, and agent.chorus_asr_mode, which once did both, is not back.
	FloorControlDefault string `koanf:"floor_control_default"`
	// Transport selects how the router joins Stream calls: empty or webrtc, piccolo, or auto.
	Transport string `koanf:"transport"`
}

// Connectors is whether agents may reach the customer's accounts elsewhere.
type Connectors struct {
	// Enabled builds the versioned key encryption keyring that seals connector
	// credentials, in every auth mode, and refuses to start without one. Off by default.
	Enabled bool `koanf:"enabled"`
	// ProxyCallsPerMinute caps the direct calls one customer sends to one connector through
	// the connection proxy in a minute, counted in Redis across every router (AI-958): all
	// customers share the router's egress, so one customer's calls could otherwise spend a
	// provider's limit for everyone. 0 turns it off; so does a deployment with no Redis.
	ProxyCallsPerMinute int64 `koanf:"proxy_calls_per_minute"`
}

// Runs is how many headless runs (POST /v1/agents/runs) one app may have going at once.
type Runs struct {
	// ConcurrentPerApp caps one app's runs in flight, counted in Redis across every router,
	// so one app's backlog cannot hold every model slot of the deployment. A run over it is a
	// 429 with Retry-After. 0 turns it off; so does a deployment with no Redis.
	ConcurrentPerApp int64 `koanf:"concurrent_per_app"`
}

// Episodes is how a person's episodes close (T55, AI-884; omnichannel.Closer).
type Episodes struct {
	// IdleAfter is how long a text episode goes without a message before it closes and is
	// summarized. One setting for the whole router.
	IdleAfter time.Duration `koanf:"idle_after"`
}

// Phone is how the router treats the phone calls it places.
type Phone struct {
	// AgentJoinTimeout is how long the router waits before it asks Stream who is in a call, and it
	// ends a call that has only a phone in it. The wait starts when a person answers a call that the
	// router placed. After a transfer, it also starts when somebody who is not a phone leaves and one
	// phone is left, or when a phone leaves and one phone is left with somebody else. A check that a
	// leave starts ends the call only when the phone is alone after two waits in a row and no other
	// phone can still ring. Zero turns all these checks off. The value is one setting for the whole router.
	AgentJoinTimeout time.Duration `koanf:"agent_join_timeout"`
	// EchoCancellation takes the agent's voice out of what a phone caller's line sends back
	// (internal/echocancel), before anything of the agent's hears it: a phone with no echo
	// cancellation of its own sends it back, and the agent hears its own words as the
	// caller's. Off by default: a router built without GOEXPERIMENT=simd runs AEC3 in pure Go,
	// which took 0.46 ms of a core per 10 ms of every phone caller on an Apple M4 Max (not
	// measured on production hardware), so each environment turns it on for itself.
	EchoCancellation bool `koanf:"echo_cancellation"`
	// EchoMaxDelay is the longest an echo is looked for after the agent's voice went out, from
	// echodelay.Min to echodelay.Max. 1s by default. Each 96 ms more is another
	// of AEC3's matched filters, the costliest part of cancelling a line.
	EchoMaxDelay time.Duration `koanf:"echo_max_delay"`
}

// maxEpisodeIdle bounds IdleAfter from above. It is the only external bound: WhatsApp's
// customer service window, 24 hours from the person's last message, which AI-884 names as
// the one a text episode must close inside.
const maxEpisodeIdle = 24 * time.Hour

// Sandbox holds an app with no approved 10DLC use case to a few numbers and a little
// traffic. It is for the hosted router: a self-hosted one registers, or not, on its own
// account, and only opt-outs are enforced there.
type Sandbox struct {
	Enabled            bool  `koanf:"enabled"`
	Recipients         int   `koanf:"recipients"`
	MessagesPerDay     int64 `koanf:"messages_per_day"`
	AudioMinutesPerDay int64 `koanf:"audio_minutes_per_day"`
}

// CodeSandbox is how code the model wrote reaches a connection's API from its sandbox
// (internal/sandbox) without holding the connection's credential.
type CodeSandbox struct {
	// Broker holds the credential for code there: daytona, Daytona Secrets, or proxy, the
	// egress proxy at ProxyPublicURL.
	Broker string `koanf:"broker"`
	// SecretPrefix names this router's environment in every secret it leaves with the
	// provider, since routers sharing one Daytona organization must never take or sweep each
	// other's: stg on staging. A session with a sandbox binding is refused while it is empty.
	SecretPrefix string `koanf:"secret_prefix"`
	// ProxyAddr is where the router serves the sandbox egress proxy (internal/sandbox/egress),
	// such as :8091; empty serves none.
	ProxyAddr string `koanf:"proxy_addr"`
	// ProxyListenFD is a listening socket this process inherited, served in place of
	// ProxyAddr, as ListenFD is for Addr: a supervisor that keeps it open across processes
	// passes it, so no sandbox's CONNECT is refused while one router hands over to the next.
	// Zero means listen on ProxyAddr, which must still be set to serve the proxy at all.
	ProxyListenFD int `koanf:"proxy_listen_fd"`
	// ProxyCACert and ProxyCAKey are the PEM certificate and private key of the CA the proxy
	// signs each granted host's certificate with. Both are needed when ProxyAddr is set.
	ProxyCACert string `koanf:"proxy_ca_cert"`
	ProxyCAKey  string `koanf:"proxy_ca_key"`
	// ProxyPublicURL is the proxy as a sandbox reaches it, http or https://<IPv4 address>:port,
	// which the proxy broker needs, with ProxyCACert. With https the proxy serves TLS on
	// ProxyAddr, with a certificate for that address the CA signs.
	ProxyPublicURL string `koanf:"proxy_public_url"`
	// IdleStop is how long a sandbox runs no code before Daytona stops it, after which only its
	// disk is billed, and StoppedDelete how long a stopped one is kept before Daytona deletes
	// it. The next run starts a stopped sandbox again, or makes a new one. Both are whole
	// minutes, as Daytona takes them, and the sandbox meter keeps the same clock. The defaults
	// are Daytona's own 15 idle minutes and an hour stopped: a conversation that comes back
	// within the hour finds its files and installed packages where it left them.
	IdleStop      time.Duration `koanf:"idle_stop"`
	StoppedDelete time.Duration `koanf:"stopped_delete"`
	// Deployment names this deployment on every sandbox its routers make, as the
	// stream.deployment label, so deployments sharing a Daytona organization tell their
	// sandboxes apart. The sandbox job (router usage sandboxes) refuses to run without it and
	// touches only sandboxes carrying it. Empty labels nothing, and the job leaves the
	// sandboxes alone.
	Deployment string `koanf:"deployment"`
	// Targets maps each region sandboxes run in, such as eu, to the Daytona target they are
	// made on, such as eu. The default region, us, is always served: left out here, on
	// DAYTONA_TARGET, then Daytona's own default, as before. A session whose customer's
	// policies name a region mapped to none is refused its sandbox.
	Targets map[string]string `koanf:"targets"`
}

// sandboxDeployment is what code_sandbox.deployment may hold: a Daytona label value.
var sandboxDeployment = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// secretPrefix is what code_sandbox.secret_prefix may hold. Secrets are named
// va_<prefix>_<session>_..., so a prefix with an underscore in it would make one router's
// sweep of va_stg_ match the secrets of another named stg_dev.
var secretPrefix = regexp.MustCompile(`^[a-z0-9]+$`)

// CodeSandboxBrokerDaytona is the code_sandbox.broker value for Daytona Secrets
// (daytona.BrokerName).
const CodeSandboxBrokerDaytona = "daytona"

// CodeSandboxBrokerProxy is the code_sandbox.broker value for the egress proxy
// (egress.BrokerName).
const CodeSandboxBrokerProxy = "proxy"

// Telnyx is the account Telnyx numbers are bought on and the TeXML application they answer
// on. The Telnyx provider still reads its own variables, which export writes back.
type Telnyx struct {
	APIKey string `koanf:"api_key"`
	// ConnectionID is the TeXML application. A call webhook for any other is hung up.
	ConnectionID string `koanf:"connection_id"`
	// PublicKey is Telnyx's base64 key, which checks the calls it sends to the webhook.
	PublicKey string `koanf:"public_key"`
}

// Twilio is what the router checks Twilio's webhooks with. The Twilio provider reads its own
// credentials, TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN, which export writes back.
type Twilio struct {
	// AccountSID is the account the router's Twilio numbers are under. A call webhook naming
	// any other is hung up.
	AccountSID string `koanf:"account_sid"`
	// WebhookAuthToken is the Auth Token of the account whose webhooks are checked. It only
	// checks signatures: nothing calls Twilio with it.
	WebhookAuthToken string `koanf:"webhook_auth_token"`
}

// variables maps each setting to the environment variable that has always carried it.
// Both directions are read from here: the variable wins over the file on the way in, and
// the effective value is written back to it on the way out.
var variables = map[string]string{
	"addr":                 "ROUTER_ADDR",
	"public_url":           "ROUTER_PUBLIC_URL",
	"region_public_url":    "ROUTER_REGION_PUBLIC_URL",
	"log_level":            "ROUTER_LOG_LEVEL",
	"dashboard_url":        "DASHBOARD_BASE_URL",
	"trusted_proxies":      "ROUTER_TRUSTED_PROXIES",
	"routing_config":       "ROUTER_CONFIG",
	"phone_config":         "ROUTER_PHONE_CONFIG",
	"prices_file":          "ROUTER_PRICES_FILE",
	"voices_bucket_url":    "ROUTER_VOICES_BUCKET_URL",
	"knowledge_bucket_url": "ROUTER_KNOWLEDGE_BUCKET_URL",
	"mock_providers":       "ROUTER_MOCK_PROVIDERS",
	"pprof_addr":           "ROUTER_PPROF_ADDR",
	"metrics_addr":         "ROUTER_METRICS_ADDR",
	"metrics_own":          "ROUTER_METRICS_OWN",
	"shard":                "ROUTER_SHARD",
	"shards":               "ROUTER_SHARDS",
	"postgres.dsn":         "ROUTER_POSTGRES_DSN",
	"postgres.shard_dsn":   "ROUTER_POSTGRES_SHARD_DSN",
	"redis.addr":           "ROUTER_REDIS_ADDR",
	"redis.username":       "ROUTER_REDIS_USERNAME",
	"redis.password":       "ROUTER_REDIS_PASSWORD",

	"postgres.migrate_dsn":       "ROUTER_POSTGRES_MIGRATE_DSN",
	"postgres.shard_migrate_dsn": "ROUTER_POSTGRES_SHARD_MIGRATE_DSN",

	"redis.shard.addr":          "ROUTER_REDIS_SHARD_ADDR",
	"redis.shard.username":      "ROUTER_REDIS_SHARD_USERNAME",
	"redis.shard.password":      "ROUTER_REDIS_SHARD_PASSWORD",
	"node.advertise":            "ROUTER_NODE_ADVERTISE",
	"node.listen":               "ROUTER_NODE_LISTEN",
	"listen_fd":                 "ROUTER_LISTEN_FD",
	"shutdown.drain":            "ROUTER_SHUTDOWN_DRAIN",
	"auth.mode":                 "ROUTER_AUTH_MODE",
	"auth.kms_key":              "ROUTER_AUTH_KMS_KEY",
	"auth.app_keys_kms_key":     "ROUTER_AUTH_APP_KEYS_KMS_KEY",
	"auth.app_keys_seal":        "ROUTER_AUTH_APP_KEYS_SEAL",
	"auth.app_keys_ttl":         "ROUTER_AUTH_APP_KEYS_TTL",
	"auth.app_keys_stale_limit": "ROUTER_AUTH_APP_KEYS_STALE_LIMIT",
	"auth.app_keys_kms_timeout": "ROUTER_AUTH_APP_KEYS_KMS_TIMEOUT",
	"auth.signing_keys":         "ROUTER_AUTH_SIGNING_KEYS",
	"auth.manage_keys":          "ROUTER_AUTH_MANAGE_KEYS",
	"development":               "DEVELOPMENT",
	"data_move.retention":       "ROUTER_DATA_MOVE_RETENTION",
	"stream.api_key":            "STREAM_API_KEY",
	"stream.api_secret":         "STREAM_API_SECRET",
	"stream.base_url":           "STREAM_BASE_URL",
	"stream.user_token":         "STREAM_USER_TOKEN",
	"stream.tenancy":            "ROUTER_STREAM_TENANCY",
	"stream.fallback":           "ROUTER_STREAM_FALLBACK",
	"stream.app_id":             "ROUTER_STREAM_APP_ID",

	"stream.mint_url":   "ROUTER_STREAM_MINT_URL",
	"stream.mint_token": "ROUTER_STREAM_MINT_TOKEN",

	"chat.inbound_keys":   "ROUTER_CHAT_INBOUND_KEYS",
	"chat.bridge_addr":    "ROUTER_CHAT_BRIDGE_ADDR",
	"chat.bridge_callers": "ROUTER_CHAT_BRIDGE_CALLERS",
	"chat.bridge_peers":   "ROUTER_CHAT_BRIDGE_PEERS",
	"chat.bridge_hold":    "ROUTER_CHAT_BRIDGE_HOLD",

	"rate_limit.messages_per_day": "ROUTER_RATE_LIMIT_MESSAGES_PER_DAY",
	"rate_limit.tokens_per_day":   "ROUTER_RATE_LIMIT_TOKENS_PER_DAY",

	"agent.speculative_replies": "ROUTER_SPECULATIVE_REPLIES",
	"agent.unified_replies":     "ROUTER_UNIFIED_REPLIES",
	"agent.chat_timings":        "ROUTER_CHAT_TIMINGS",
	"agent.reply_hedge":         "ROUTER_REPLY_HEDGE",
	"agent.flow_hedge":          "ROUTER_FLOW_HEDGE",
	"agent.flow_judge":          "ROUTER_FLOW_JUDGE",
	"agent.chorus_asr_url":      "ROUTER_CHORUS_ASR_URL",
	"agent.chorus_asr_api_key":  "ROUTER_CHORUS_ASR_API_KEY",
	"agent.chorus_asr_audio":    "ROUTER_CHORUS_ASR_AUDIO",
	"connectors.enabled":        "ROUTER_CONNECTORS_ENABLED",
	"episodes.idle_after":       "ROUTER_EPISODES_IDLE_AFTER",
	"phone.agent_join_timeout":  "ROUTER_PHONE_AGENT_JOIN_TIMEOUT",
	"phone.echo_cancellation":   "ROUTER_PHONE_ECHO_CANCELLATION",
	"phone.echo_max_delay":      "ROUTER_PHONE_ECHO_MAX_DELAY",
	"models.private_endpoints":  "ROUTER_MODELS_PRIVATE_ENDPOINTS",

	"agent.chorus_asr_overlap_timeout":  "ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT",
	"agent.floor_control_default":       "ROUTER_FLOOR_CONTROL_DEFAULT",
	"agent.transport":                   "ROUTER_AGENT_TRANSPORT",
	"connectors.proxy_calls_per_minute": "ROUTER_CONNECTORS_PROXY_CALLS_PER_MINUTE",
	"runs.concurrent_per_app":           "ROUTER_RUNS_CONCURRENT_PER_APP",

	"sandbox.enabled":               "ROUTER_SANDBOX_ENABLED",
	"sandbox.recipients":            "ROUTER_SANDBOX_RECIPIENTS",
	"sandbox.messages_per_day":      "ROUTER_SANDBOX_MESSAGES_PER_DAY",
	"sandbox.audio_minutes_per_day": "ROUTER_SANDBOX_AUDIO_MINUTES_PER_DAY",

	"code_sandbox.broker":           "ROUTER_CODE_SANDBOX_BROKER",
	"code_sandbox.secret_prefix":    "ROUTER_CODE_SANDBOX_SECRET_PREFIX",
	"code_sandbox.proxy_addr":       "ROUTER_CODE_SANDBOX_PROXY_ADDR",
	"code_sandbox.proxy_listen_fd":  "ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD",
	"code_sandbox.proxy_ca_cert":    "ROUTER_CODE_SANDBOX_PROXY_CA_CERT",
	"code_sandbox.proxy_ca_key":     "ROUTER_CODE_SANDBOX_PROXY_CA_KEY",
	"code_sandbox.proxy_public_url": "ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL",
	"code_sandbox.idle_stop":        "ROUTER_CODE_SANDBOX_IDLE_STOP",
	"code_sandbox.stopped_delete":   "ROUTER_CODE_SANDBOX_STOPPED_DELETE",
	"code_sandbox.deployment":       "ROUTER_CODE_SANDBOX_DEPLOYMENT",
	"code_sandbox.targets":          "ROUTER_CODE_SANDBOX_TARGETS",

	"telnyx.api_key":       "TELNYX_API_KEY",
	"telnyx.connection_id": "TELNYX_CONNECTION_ID",
	"telnyx.public_key":    "TELNYX_PUBLIC_KEY",

	"twilio.account_sid":        "TWILIO_ACCOUNT_SID",
	"twilio.webhook_auth_token": "TWILIO_WEBHOOK_AUTH_TOKEN",

	"usage.url":        "ROUTER_USAGE_URL",
	"usage.token":      "ROUTER_USAGE_TOKEN",
	"usage.manage_key": "ROUTER_USAGE_MANAGE_KEY",
	"usage.redis_url":  "ROUTER_USAGE_REDIS_URL",

	"limits.mode":              "ROUTER_LIMITS_MODE",
	"permissions.mode":         "ROUTER_PERMISSIONS_MODE",
	"permissions.enforce_apps": "ROUTER_PERMISSIONS_ENFORCE_APPS",

	"provider_accounts.file":               "ROUTER_PROVIDER_ACCOUNTS_FILE",
	"provider_accounts.yaml":               "ROUTER_PROVIDER_ACCOUNTS_YAML",
	"provider_accounts.mode":               "ROUTER_PROVIDER_ACCOUNTS_MODE",
	"provider_accounts.enforce_apps":       "ROUTER_PROVIDER_ACCOUNTS_ENFORCE_APPS",
	"provider_accounts.enforce_regions":    "ROUTER_PROVIDER_ACCOUNTS_ENFORCE_REGIONS",
	"provider_accounts.enforce_operations": "ROUTER_PROVIDER_ACCOUNTS_ENFORCE_OPERATIONS",
	"limits.slack_token":       "ROUTER_LIMITS_SLACK_TOKEN",
	"limits.slack_channel":     "ROUTER_LIMITS_SLACK_CHANNEL",
	"limits.app_url":           "ROUTER_LIMITS_APP_URL",
	"limits.staff_url":         "ROUTER_LIMITS_STAFF_URL",

	"limits.refusals_by_app_organizations": "ROUTER_LIMITS_REFUSALS_BY_APP_ORGANIZATIONS",
	"limits.unfunded_hourly_limit_micros":  "ROUTER_UNFUNDED_HOURLY_LIMIT_MICROS",
	"limits.unfunded_daily_limit_micros":   "ROUTER_UNFUNDED_DAILY_LIMIT_MICROS",
	"limits.platform_hourly_alert_micros":  "ROUTER_PLATFORM_HOURLY_ALERT_MICROS",

	"knowledge.min_chunk":   "ROUTER_KNOWLEDGE_MIN_CHUNK",
	"knowledge.max_heading": "ROUTER_KNOWLEDGE_MAX_HEADING",
	"knowledge.regions":     "ROUTER_KNOWLEDGE_REGIONS",

	"shard_routing.default":   "ROUTER_SHARD_ROUTING_DEFAULT",
	"shard_routing.countries": "ROUTER_SHARD_ROUTING_COUNTRIES",
	"shard_routing.regions":   "ROUTER_SHARD_ROUTING_REGIONS",
	"shard_routing.home":      "ROUTER_SHARD_ROUTING_HOME",
	"shard_routing.residency": "ROUTER_SHARD_ROUTING_RESIDENCY",

	"async.backend":                  "ROUTER_ASYNC_BACKEND",
	"async.scope":                    "ROUTER_ASYNC_SCOPE",
	"async.worker.enabled":           "ROUTER_ASYNC_WORKER_ENABLED",
	"async.worker.queues":            "ROUTER_ASYNC_WORKER_QUEUES",
	"async.worker.concurrency":       "ROUTER_ASYNC_WORKER_CONCURRENCY",
	"async.worker.queue_concurrency": "ROUTER_ASYNC_WORKER_QUEUE_CONCURRENCY",
	"async.worker.strict_priority":   "ROUTER_ASYNC_WORKER_STRICT_PRIORITY",
	"async.worker.shutdown_timeout":  "ROUTER_ASYNC_WORKER_SHUTDOWN_TIMEOUT",
	"async.scheduler.enabled":        "ROUTER_ASYNC_SCHEDULER_ENABLED",
}

// lists are the settings written as a comma-separated variable and as a sequence in YAML.
var lists = map[string]bool{
	"trusted_proxies":          true,
	"chat.inbound_keys":        true,
	"chat.bridge_callers":      true,
	"chat.bridge_peers":        true,
	"shards":                   true,
	"async.worker.queues":      true,
	"permissions.enforce_apps":             true,
	"provider_accounts.enforce_apps":       true,
	"provider_accounts.enforce_regions":    true,
	"provider_accounts.enforce_operations": true,

	"limits.refusals_by_app_organizations": true,
}

// pairs are the settings written as a comma-separated variable of name=value and as a
// mapping in YAML.
var pairs = map[string]bool{"knowledge.regions": true, "code_sandbox.targets": true,
	"shard_routing.countries": true, "shard_routing.regions": true}

// intPairs are settings written as a comma-separated variable of name=int and as a
// map[string]int in YAML.
var intPairs = map[string]bool{"async.worker.queue_concurrency": true}

// pairLists are the settings written as a comma-separated variable of name=value|value and as
// a mapping of sequences in YAML.
var pairLists = map[string]bool{"shard_routing.residency": true}

// countryCode is an ISO 3166-1 alpha-2 country code, as phone_numbers.country holds it.
var countryCode = regexp.MustCompile(`^[A-Z]{2}$`)

// providerRegion is what a turbopuffer region or a Daytona target may be called: part of a
// host name, or a value Daytona takes.
var providerRegion = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Defaults are what a deployment gets for saying nothing at all.
func Defaults() Config {
	return Config{
		Addr:         ":8080",
		DashboardURL: "http://localhost:3000",
		// A day's allowance for one end user. The token limit is a backstop under the
		// message count rather than a second cap: an agent with a few MCP servers sends
		// tens of thousands of tokens of tool definitions with every turn, so 200 messages
		// can come to millions of tokens.
		RateLimit: RateLimit{MessagesPerDay: 200, TokensPerDay: 5_000_000},
		DataMove:  DataMove{Retention: 7 * 24 * time.Hour},
		Chat:      Chat{BridgeHold: 2 * time.Second},
		// Ten minutes and an hour are product decisions, not measurements. The Cloud KMS client
		// retries a Decrypt that failed with Unavailable after 100 ms, then waits 1.3 times longer
		// each try (defaultKeyManagementCallOptions, cloud.google.com/go/kms v1.26.0), so 3 s
		// leaves room for a few retries and the request still gets its answer quickly.
		Auth: Auth{AppKeysTTL: 10 * time.Minute, AppKeysStaleLimit: time.Hour, AppKeysKMSTimeout: 3 * time.Second},
		Agent: Agent{ReplyHedge: 1200 * time.Millisecond, FlowHedge: 400 * time.Millisecond,
			AudioFloorOverlapTimeout: 250 * time.Millisecond},
		// One hour is Kanat's decision of 2026-10-07 (D4, wave 3b), not a measurement:
		// unverified against any traffic. The only external bound is maxEpisodeIdle.
		Episodes: Episodes{IdleAfter: time.Hour},
		// Provisional, not a measurement: staging measures how long sessions.Create takes for
		// campaign and scheduled calls, and this is set above the longest (AI-800).
		Phone:       Phone{AgentJoinTimeout: 10 * time.Second, EchoMaxDelay: echodelay.Default},
		Sandbox:     Sandbox{Recipients: 2, MessagesPerDay: 30, AudioMinutesPerDay: 30},
		CodeSandbox: CodeSandbox{Broker: CodeSandboxBrokerDaytona, IdleStop: 15 * time.Minute, StoppedDelete: time.Hour},
		// Slack's rate limits page (https://docs.slack.dev/apis/web-api/rate-limits, opened
		// 2026-10-09): «we do recommend you design your apps with a limit of 1 request per
		// second for any given API call». slack_bot and github are the built-ins with an
		// api_base, so the ones the proxy reaches, and that page names no limit per IP address.
		// One a second is the rate Slack tells an app to design for. Whether Slack keeps a limit
		// per egress address, and so whether 60 keeps one customer from spending it for the
		// others, is not on that page. # unverified
		// GitHub (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api,
		// opened 2026-10-15) counts an authenticated call against the user, not the address,
		// and 60 a minute is under its «5,000 requests per hour» and «80 content-generating
		// requests per minute».
		Connectors: Connectors{ProxyCallsPerMinute: 60},
		// A choice, not a measurement: room for a moderation worker's batch without letting
		// one app's backlog take every model slot. # unverified
		Runs: Runs{ConcurrentPerApp: 20},
		// turbopuffer's list prices (turbopuffer.com/pricing, read 2026-10-23): $1 per PB
		// queried, $0.05 per GB returned, $2 per GB written with every write billed at least
		// 10 KB, $0.33 per GB-month stored, a month taken as 730 hours. Its batch discount on
		// writes is a formula, not a rate, so it is the store's code.
		Knowledge: Knowledge{StreamCost: map[string]pricing.Rate{
			string(pricing.BytesQueried):  {USD: 1, Per: 1_000_000_000_000_000},
			string(pricing.BytesReturned): {USD: 0.05, Per: 1_000_000_000},
			string(pricing.BytesWritten):  {USD: 2, Per: 1_000_000_000, Minimum: 10_000},
			string(pricing.ByteHours):     {USD: 0.33, Per: 730_000_000_000},
		}, MinChunk: ingest.DefaultLimits.MinChunk, MaxHeading: ingest.DefaultLimits.MaxHeading},
		Limits:           Limits{Mode: LimitsEnforce},
		Permissions:      Permissions{Mode: PermissionsShadow},
		ProviderAccounts: ProviderAccounts{Mode: ProviderAccountsLegacy},
		Async: Async{
			Backend: AsyncBackendAsynq,
			Scope:   AsyncScopeBoth,
			Worker: AsyncWorker{
				Enabled:     true,
				Queues:      []string{"all"},
				Concurrency: 32,
				QueueConcurrency: map[string]int{
					"events":          64,
					"knowledge":       4,
					"knowledge-files": 2,
					"image-draw":      2,
					"simulations":     4,
				},
				ShutdownTimeout: 30 * time.Second,
			},
			Scheduler: AsyncScheduler{Enabled: true},
		},
	}
}

// Load reads the settings a deployment runs with.
//
// path is the file the deployment named on the command line, and empty means the one
// FileVar names, or the embedded file for ROUTER_ENV. It returns the settings and the
// name of what they came from, for the line the router logs on the way up.
func Load(path string) (Config, string, error) {
	name := strings.TrimSpace(os.Getenv(EnvVar))
	switch name {
	case "":
		name = Local
	// The file was called development before it was one of several a self-hosted
	// deployment chooses between, and a chart still says so.
	case "development":
		name = Local
	}

	embedded, err := files.ReadFile(name + ".yaml")
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, "", fmt.Errorf("config: unknown %s %q, want %s, %s or %s", EnvVar, name, Local, Testing, Staging)
	}
	if err != nil {
		return Config{}, "", err
	}

	k := koanf.New(".")
	if err := k.Load(rawbytes.Provider(embedded), yaml.Parser()); err != nil {
		return Config{}, "", fmt.Errorf("config: parse %s: %w", name, err)
	}

	if path == "" {
		path = strings.TrimSpace(os.Getenv(FileVar))
	}
	if path != "" {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return Config{}, "", fmt.Errorf("config: read %s: %w", path, err)
		}
		name = path
	}

	if err := k.Load(environment(), nil); err != nil {
		return Config{}, "", err
	}

	// The test suites are the one place a file wins over the environment: the store suite
	// drops the whole schema, so it must never be pointed at the database a local router
	// is using, however the shell that started it is set up.
	if name == Testing {
		if err := k.Load(rawbytes.Provider(embedded), yaml.Parser()); err != nil {
			return Config{}, "", err
		}
	}

	config := Defaults()
	if err := k.Unmarshal("", &config); err != nil {
		return Config{}, "", fmt.Errorf("config: %s: %w", name, err)
	}
	if name == Testing {
		if err := applyTestPorts(&config); err != nil {
			return Config{}, "", err
		}
	}
	// A file that still holds a plain key would otherwise start a router that silently
	// lacks it. The router refuses the variable that once carried it at its own start.
	if k.Exists("auth.kek") {
		return Config{}, "", fmt.Errorf("config: %s: auth.kek is no longer read: set ROUTER_DEV_KEK on a laptop "+
			"or in CI, or ROUTER_AUTH_KEK_V1_WRAPPED with auth.kms_key on a hosted router", name)
	}
	// A deployment that still sets one of these would otherwise start with the management API or
	// the proxy login it relied on turned off, and nothing would say so.
	for _, retired := range retiredAuthSettings {
		if os.Getenv(retired.env) != "" || k.Exists(retired.key) {
			return Config{}, "", fmt.Errorf("config: %s: %s (%s) is no longer read: %s", name, retired.key, retired.env, retired.instead)
		}
	}
	// A router that still reads it would open every other shard's database.
	if os.Getenv("ROUTER_POSTGRES_SHARDS") != "" || k.Exists("postgres.shards") {
		return Config{}, "", fmt.Errorf("config: %s: postgres.shards (ROUTER_POSTGRES_SHARDS) is no longer read, since no shard "+
			"opens another's database: set shards (ROUTER_SHARDS) to every shard's name, this one's included, such as "+
			"us-east4,europe-west4, and keep this shard's own DSN in postgres.shard_dsn (ROUTER_POSTGRES_SHARD_DSN)", name)
	}
	if os.Getenv("ROUTER_CHORUS_ASR_MODE") != "" || k.Exists("agent.chorus_asr_mode") {
		config.Retired = append(config.Retired, chorusASRModeRetired)
	}
	if config.Permissions.Mode == "" {
		config.Permissions.Mode = PermissionsShadow
	}
	if config.Limits.Mode == "" {
		config.Limits.Mode = LimitsEnforce
	}
	if config.ProviderAccounts.Mode == "" {
		config.ProviderAccounts.Mode = ProviderAccountsLegacy
	}
	// Every reader puts a path after it, so a trailing slash would make it "//v1/...".
	config.RegionPublicURL = strings.TrimRight(config.RegionPublicURL, "/")
	if rawQC := strings.TrimSpace(os.Getenv("ROUTER_ASYNC_WORKER_QUEUE_CONCURRENCY")); rawQC != "" {
		for name, rawVal := range splitPairs(rawQC) {
			if n, err := strconv.Atoi(rawVal); err != nil || n <= 0 {
				return Config{}, "", fmt.Errorf("config: async.worker.queue_concurrency.%s (ROUTER_ASYNC_WORKER_QUEUE_CONCURRENCY) must be a positive integer, got %q", name, rawVal)
			}
		}
	}
	if err := config.validate(); err != nil {
		return Config{}, "", err
	}

	if err := config.export(); err != nil {
		return Config{}, "", err
	}
	return config, name, nil
}

// applyTestPorts redirects the testing file's Postgres and Redis ports to the ephemeral ports
// CI or a local runner bound them to, without editing testing.yaml (which is embedded and would
// invalidate the Go build cache) and without allowing the database name or host to change.
func applyTestPorts(cfg *Config) error {
	if raw := strings.TrimSpace(os.Getenv("ROUTER_TEST_POSTGRES_PORT")); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("config: ROUTER_TEST_POSTGRES_PORT must be a TCP port, got %q", raw)
		}
		parsed, err := url.Parse(cfg.Postgres.DSN)
		if err != nil {
			return fmt.Errorf("config: parse testing postgres.dsn: %w", err)
		}
		parsed.Host = fmt.Sprintf("%s:%d", parsed.Hostname(), port)
		cfg.Postgres.DSN = parsed.String()
	}
	if raw := strings.TrimSpace(os.Getenv("ROUTER_TEST_REDIS_PORT")); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("config: ROUTER_TEST_REDIS_PORT must be a TCP port, got %q", raw)
		}
		host := strings.Split(cfg.Redis.Addr, ":")[0]
		if host == "" {
			host = "localhost"
		}
		cfg.Redis.Addr = fmt.Sprintf("%s:%d", host, port)
	}
	return nil
}

// environment reads the ROUTER_ variables this package knows, and nothing else: a
// deployment's environment holds every provider credential too, and those belong to the
// packages that read them rather than here.
func environment() *env.Env {
	byVariable := make(map[string]string, len(variables))
	for key, variable := range variables {
		byVariable[variable] = key
	}
	return env.Provider(".", env.Opt{
		TransformFunc: func(variable, value string) (string, any) {
			key, known := byVariable[variable]
			if !known {
				return "", nil
			}
			if strings.HasPrefix(key, "async.") && strings.TrimSpace(value) == "" {
				return "", nil
			}
			if lists[key] {
				return key, splitList(value)
			}
			if pairs[key] {
				return key, splitPairs(value)
			}
			if intPairs[key] {
				return key, splitIntPairs(value)
			}
			if pairLists[key] {
				return key, splitPairLists(value)
			}
			return key, value
		},
	})
}

// validate refuses settings that would otherwise be found out from a customer.
func (c Config) validate() error {
	if _, err := logging.ParseLevels(c.LogLevel); err != nil {
		return fmt.Errorf("config: log_level (ROUTER_LOG_LEVEL): %w", err)
	}
	if c.Connectors.ProxyCallsPerMinute < 0 {
		return fmt.Errorf("config: connectors.proxy_calls_per_minute cannot be negative, got %d", c.Connectors.ProxyCallsPerMinute)
	}
	if c.Runs.ConcurrentPerApp < 0 {
		return fmt.Errorf("config: runs.concurrent_per_app cannot be negative, got %d", c.Runs.ConcurrentPerApp)
	}
	if c.Knowledge.MinChunk < 0 || c.Knowledge.MaxHeading < 0 {
		return fmt.Errorf("config: knowledge.min_chunk and knowledge.max_heading cannot be negative, got %d and %d",
			c.Knowledge.MinChunk, c.Knowledge.MaxHeading)
	}
	// A heading repeated whole in a passage no bigger than it leaves no room for the passage.
	if c.Knowledge.MinChunk > 0 && c.Knowledge.MaxHeading >= c.Knowledge.MinChunk {
		return fmt.Errorf("config: knowledge.max_heading (%d) must be less than knowledge.min_chunk (%d)",
			c.Knowledge.MaxHeading, c.Knowledge.MinChunk)
	}
	if c.RateLimit.MessagesPerDay < 0 || c.RateLimit.TokensPerDay < 0 {
		return fmt.Errorf("config: a daily limit cannot be negative, got %d messages and %d tokens",
			c.RateLimit.MessagesPerDay, c.RateLimit.TokensPerDay)
	}
	if c.Agent.AudioFloorURL != "" && !egress.ValidBaseURL(c.Agent.AudioFloorURL) {
		// The message omits the value because its user part can hold a password.
		return errors.New("config: agent.chorus_asr_url (ROUTER_CHORUS_ASR_URL) must be an http or https address " +
			"with a host and no userinfo, query, or fragment, such as http://floor:8080")
	}
	if c.PublicURL != "" && !egress.ValidBaseURL(c.PublicURL) {
		// The message omits the value because its user part can hold a password.
		return errors.New("config: public_url (ROUTER_PUBLIC_URL) must be an http or https address " +
			"with a host and no userinfo, query, or fragment, such as https://router.example.com")
	}
	if c.RegionPublicURL != "" {
		// We reject a user part, query, or fragment because vendors append a path to this URL.
		// The error message omits the value because the URL's user part can hold a password.
		if !egress.ValidBaseURL(c.RegionPublicURL) {
			return errors.New("config: region_public_url (ROUTER_REGION_PUBLIC_URL) must be an http or https address " +
				"with a host and no userinfo, query, or fragment, such as https://region-1.router.example.com")
		}
		// The app's Stream call hook is only ever put on public_url, so with a region URL alone
		// a number would ring and no agent would be told of the call.
		if c.PublicURL == "" {
			return errors.New("config: region_public_url (ROUTER_REGION_PUBLIC_URL) is set but public_url " +
				"(ROUTER_PUBLIC_URL) is not: set public_url as well")
		}
	}
	// Why: the load balancer's header is the only thing that names the caller, and app_id is
	// trusted, so a ChatBridge that took any caller would act for every app the router serves.
	if c.Chat.BridgeAddr != "" && len(c.Chat.BridgeCallers) == 0 {
		return errors.New("config: chat.bridge_addr (ROUTER_CHAT_BRIDGE_ADDR) is set but chat.bridge_callers " +
			"(ROUTER_CHAT_BRIDGE_CALLERS) is not: list the SPIFFE ids of the Chat shards that may call it, or leave chat.bridge_addr empty")
	}
	// Why: the header is only the load balancer's word when the connection comes from it; a pod
	// that reaches the port directly could send a listed id and act for any app.
	if c.Chat.BridgeAddr != "" && len(c.Chat.BridgePeers) == 0 {
		return errors.New("config: chat.bridge_addr (ROUTER_CHAT_BRIDGE_ADDR) is set but chat.bridge_peers " +
			"(ROUTER_CHAT_BRIDGE_PEERS) is not: list the CIDR ranges of the load balancer in front of it, or leave chat.bridge_addr empty")
	}
	for _, peer := range c.Chat.BridgePeers {
		if _, err := netip.ParsePrefix(peer); err != nil {
			if _, err := netip.ParseAddr(peer); err != nil {
				return fmt.Errorf("config: chat.bridge_peers (ROUTER_CHAT_BRIDGE_PEERS) holds %q, which is not a CIDR range or an address", peer)
			}
		}
	}
	switch c.Agent.AudioFloorAudio {
	case "", "opus", "pcm":
	default:
		return fmt.Errorf("config: agent.chorus_asr_audio (ROUTER_CHORUS_ASR_AUDIO) is opus or pcm, got %q", c.Agent.AudioFloorAudio)
	}
	// The agent stops within 800 ms of a caller's first word over it, and the first check is
	// asked 350 ms into it: a longer wait than 450 ms can't keep that line whatever the server
	// says, and one under 100 ms gives up on an in-cluster TPU with four calls at once.
	if wait := c.Agent.AudioFloorOverlapTimeout; wait < minOverlapTimeout || wait > maxOverlapTimeout {
		return fmt.Errorf("config: agent.chorus_asr_overlap_timeout (ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT) is from %s to %s, got %s: "+
			"the agent stops within 800 ms of the caller's first word over it and the first check is asked 350 ms in, "+
			"so a longer wait can't keep that line, and a server that needs one needs to be faster",
			minOverlapTimeout, maxOverlapTimeout, wait)
	}
	switch c.Agent.FloorControlDefault {
	case "", floorControlFlowController, floorControlChorusASR:
	default:
		return fmt.Errorf("config: agent.floor_control_default (ROUTER_FLOOR_CONTROL_DEFAULT) is %s, or %s or empty for the flow controller, got %q",
			floorControlChorusASR, floorControlFlowController, c.Agent.FloorControlDefault)
	}
	switch c.Agent.Transport {
	case "", "webrtc", "piccolo", "auto":
	default:
		return fmt.Errorf("config: agent.transport (ROUTER_AGENT_TRANSPORT) is webrtc, piccolo or auto, got %q",
			c.Agent.Transport)
	}
	switch c.Stream.Tenancy {
	case "", TenancyDeployment:
	case TenancyApp:
		if err := c.validateAppTenancy(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("config: stream.tenancy is %s or %s, got %q", TenancyDeployment, TenancyApp, c.Stream.Tenancy)
	}
	switch c.Stream.Fallback {
	case "", FallbackDeployment, FallbackRefuse:
	default:
		return fmt.Errorf("config: stream.fallback is %s or %s, got %q", FallbackDeployment, FallbackRefuse, c.Stream.Fallback)
	}
	if c.Stream.AppID < 0 {
		return fmt.Errorf("config: stream.app_id is a Stream app's id, got %d", c.Stream.AppID)
	}
	for setting, limit := range map[string]time.Duration{
		"auth.app_keys_ttl (ROUTER_AUTH_APP_KEYS_TTL)":                 c.Auth.AppKeysTTL,
		"auth.app_keys_kms_timeout (ROUTER_AUTH_APP_KEYS_KMS_TIMEOUT)": c.Auth.AppKeysKMSTimeout,
	} {
		if limit <= 0 {
			return fmt.Errorf("config: %s must be more than zero, got %s", setting, limit)
		}
	}
	if c.Auth.AppKeysSeal && c.Auth.AppKeysKMSKey == "" {
		return errors.New("config: auth.app_keys_seal (ROUTER_AUTH_APP_KEYS_SEAL) is on, and auth.app_keys_kms_key " +
			"(ROUTER_AUTH_APP_KEYS_KMS_KEY) is empty. Set auth.app_keys_kms_key to the Cloud KMS key that wraps " +
			"the apps' data keys, or turn auth.app_keys_seal off")
	}
	if c.Auth.AppKeysStaleLimit < c.Auth.AppKeysTTL {
		return fmt.Errorf("config: auth.app_keys_stale_limit (ROUTER_AUTH_APP_KEYS_STALE_LIMIT) is %s, shorter than "+
			"auth.app_keys_ttl (%s). Set it to at least auth.app_keys_ttl, since a key is used that long anyway",
			c.Auth.AppKeysStaleLimit, c.Auth.AppKeysTTL)
	}
	if c.DataMove.Retention < 0 {
		return fmt.Errorf("config: data_move.retention cannot be negative, got %s", c.DataMove.Retention)
	}
	if c.Episodes.IdleAfter <= 0 || c.Episodes.IdleAfter >= maxEpisodeIdle {
		return fmt.Errorf("config: episodes.idle_after is more than zero and less than %s, got %s",
			maxEpisodeIdle, c.Episodes.IdleAfter)
	}
	if c.Phone.AgentJoinTimeout < 0 {
		return fmt.Errorf("config: phone.agent_join_timeout cannot be negative, got %s", c.Phone.AgentJoinTimeout)
	}
	if err := echodelay.Check(c.Phone.EchoMaxDelay); err != nil {
		return fmt.Errorf("config: phone.echo_max_delay %s: %w", c.Phone.EchoMaxDelay, err)
	}
	if c.Chat.BridgeHold < 0 {
		return fmt.Errorf("config: chat.bridge_hold cannot be negative, got %s", c.Chat.BridgeHold)
	}
	if c.Agent.ReplyHedge < 0 {
		return fmt.Errorf("config: agent.reply_hedge cannot be negative, got %s", c.Agent.ReplyHedge)
	}
	if c.CodeSandbox.Broker != CodeSandboxBrokerDaytona && c.CodeSandbox.Broker != CodeSandboxBrokerProxy {
		return fmt.Errorf("config: code_sandbox.broker is %s or %s, got %q", CodeSandboxBrokerDaytona, CodeSandboxBrokerProxy,
			c.CodeSandbox.Broker)
	}
	_, validProxy := ProxyURL(c.CodeSandbox.ProxyPublicURL)
	if c.CodeSandbox.Broker == CodeSandboxBrokerProxy && (!validProxy || c.CodeSandbox.ProxyCACert == "") {
		return errors.New("config: code_sandbox.broker is proxy, so code_sandbox.proxy_public_url " +
			"(http://<public IPv4 address>:port or https://<public IPv4 address>:port: a sandbox reaches that address " +
			"alone and has no DNS to look a host name up with) and proxy_ca_cert " +
			"(ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL, ROUTER_CODE_SANDBOX_PROXY_CA_CERT) must say how a sandbox reaches the proxy")
	}
	// An https URL a sandbox cannot use is served as plain HTTP by the listener, which would
	// leave a router running a different proxy from the one its settings say.
	if raw := c.CodeSandbox.ProxyPublicURL; c.CodeSandbox.ProxyAddr != "" && len(raw) >= len("https://") &&
		strings.EqualFold(raw[:len("https://")], "https://") && !validProxy {
		// The URL may carry a credential as its user, so the error names the host alone.
		host := "unparseable"
		if parsed, err := url.Parse(raw); err == nil {
			host = parsed.Host
		}
		return fmt.Errorf("config: code_sandbox.proxy_public_url (ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL) has host %q, an https URL that is not "+
			"https://<public IPv4 address>:port, so the proxy would be served in plain HTTP: fix it or use http", host)
	}
	// Every router of a proxy broker serves the proxy, so no sandbox is sent to a proxy no
	// router runs.
	if c.CodeSandbox.Broker == CodeSandboxBrokerProxy && c.CodeSandbox.ProxyAddr == "" {
		return errors.New("config: code_sandbox.broker is proxy, so this router serves the proxy: set " +
			"code_sandbox.proxy_addr (ROUTER_CODE_SANDBOX_PROXY_ADDR)")
	}
	if err := c.validateProxyListenFD(); err != nil {
		return err
	}
	if strings.Contains(c.CodeSandbox.ProxyCACert, "PRIVATE KEY") {
		return errors.New("config: code_sandbox.proxy_ca_cert (ROUTER_CODE_SANDBOX_PROXY_CA_CERT) holds a private key, " +
			"which every sandbox would be given: keep the certificate there and the key in proxy_ca_key")
	}
	if c.CodeSandbox.SecretPrefix != "" && !secretPrefix.MatchString(c.CodeSandbox.SecretPrefix) {
		return fmt.Errorf("config: code_sandbox.secret_prefix is lowercase letters and digits only, got %q: "+
			"a prefix holding _ would match another router's secrets (va_stg_ and va_stg_dev_)", c.CodeSandbox.SecretPrefix)
	}
	if c.CodeSandbox.ProxyAddr != "" && (c.CodeSandbox.ProxyCACert == "" || c.CodeSandbox.ProxyCAKey == "") {
		return fmt.Errorf("config: code_sandbox.proxy_addr is set, so code_sandbox.proxy_ca_cert and proxy_ca_key " +
			"(ROUTER_CODE_SANDBOX_PROXY_CA_CERT, ROUTER_CODE_SANDBOX_PROXY_CA_KEY) must hold the CA the proxy signs with")
	}
	// Daytona takes whole minutes, and the meter bills by the same clock: a fraction would
	// have one stop the sandbox before the other.
	for setting, interval := range map[string]time.Duration{
		"code_sandbox.idle_stop (ROUTER_CODE_SANDBOX_IDLE_STOP)":           c.CodeSandbox.IdleStop,
		"code_sandbox.stopped_delete (ROUTER_CODE_SANDBOX_STOPPED_DELETE)": c.CodeSandbox.StoppedDelete,
	} {
		if interval < time.Minute || interval%time.Minute != 0 {
			return fmt.Errorf("config: %s is a whole number of minutes, at least one, got %s", setting, interval)
		}
	}
	if c.CodeSandbox.Deployment != "" && !sandboxDeployment.MatchString(c.CodeSandbox.Deployment) {
		return fmt.Errorf("config: code_sandbox.deployment (ROUTER_CODE_SANDBOX_DEPLOYMENT) is up to 63 lowercase letters, "+
			"digits, '.', '_' and '-', starting with a letter or digit, got %q", c.CodeSandbox.Deployment)
	}
	if c.Agent.FlowHedge < 0 {
		return fmt.Errorf("config: agent.flow_hedge cannot be negative, got %s", c.Agent.FlowHedge)
	}
	if err := c.validateAuth(); err != nil {
		return err
	}
	if err := c.validateUsage(); err != nil {
		return err
	}
	for meter, rate := range c.Knowledge.StreamCost {
		if rate.Per <= 0 || rate.USD < 0 || rate.Minimum < 0 {
			return fmt.Errorf("config: knowledge.stream_cost.%s is usd per a positive number of units, got %+v", meter, rate)
		}
	}
	for _, regions := range []struct {
		setting, example string
		mapped           map[string]string
	}{
		{"knowledge.regions (ROUTER_KNOWLEDGE_REGIONS)", "the turbopuffer region serving it, such as eu=aws-eu-central-1", c.Knowledge.Regions},
		{"code_sandbox.targets (ROUTER_CODE_SANDBOX_TARGETS)", "the Daytona target serving it, such as eu=eu", c.CodeSandbox.Targets},
	} {
		for _, region := range slices.Sorted(maps.Keys(regions.mapped)) {
			if !pricing.ValidRegion(region) || !providerRegion.MatchString(regions.mapped[region]) {
				return fmt.Errorf("config: %s maps a region to %s, got %s=%q", regions.setting, regions.example, region, regions.mapped[region])
			}
		}
	}
	if err := c.ShardRouting.validate(); err != nil {
		return err
	}
	switch c.Limits.Mode {
	case LimitsEnforce, LimitsShadow, LimitsOff:
	default:
		return fmt.Errorf("config: limits.mode (ROUTER_LIMITS_MODE) is %s, %s or %s, got %q",
			LimitsEnforce, LimitsShadow, LimitsOff, c.Limits.Mode)
	}
	switch c.Permissions.Mode {
	case PermissionsEnforce, PermissionsShadow, PermissionsOff:
	default:
		return fmt.Errorf("config: permissions.mode (ROUTER_PERMISSIONS_MODE) is %s, %s or %s, got %q",
			PermissionsEnforce, PermissionsShadow, PermissionsOff, c.Permissions.Mode)
	}
	if err := checkIDs("permissions.enforce_apps", "app id", c.Permissions.EnforceApps); err != nil {
		return err
	}
	switch c.ProviderAccounts.Mode {
	case ProviderAccountsLegacy, ProviderAccountsShadow, ProviderAccountsEnforce:
	default:
		return fmt.Errorf("config: provider_accounts.mode (ROUTER_PROVIDER_ACCOUNTS_MODE) is %s, %s or %s, got %q",
			ProviderAccountsLegacy, ProviderAccountsShadow, ProviderAccountsEnforce, c.ProviderAccounts.Mode)
	}
	if strings.TrimSpace(c.ProviderAccounts.File) != "" && strings.TrimSpace(c.ProviderAccounts.YAML) != "" {
		return errors.New("config: provider_accounts.file (ROUTER_PROVIDER_ACCOUNTS_FILE) and provider_accounts.yaml (ROUTER_PROVIDER_ACCOUNTS_YAML) cannot both be set")
	}
	if err := checkIDs("provider_accounts.enforce_apps", "app id", c.ProviderAccounts.EnforceApps); err != nil {
		return err
	}
	for _, region := range c.ProviderAccounts.EnforceRegions {
		if !pricing.ValidRegion(region) {
			return fmt.Errorf("config: provider_accounts.enforce_regions (ROUTER_PROVIDER_ACCOUNTS_ENFORCE_REGIONS) names invalid region %q", region)
		}
	}
	if err := checkIDs("limits.refusals_by_app_organizations", "organization id", c.Limits.RefusalsByAppOrganizations); err != nil {
		return err
	}
	if c.Limits.UnfundedHourlyLimitMicros < 0 {
		return fmt.Errorf("config: limits.unfunded_hourly_limit_micros (ROUTER_UNFUNDED_HOURLY_LIMIT_MICROS) cannot be negative, got %d",
			c.Limits.UnfundedHourlyLimitMicros)
	}
	if c.Limits.UnfundedDailyLimitMicros < 0 {
		return fmt.Errorf("config: limits.unfunded_daily_limit_micros (ROUTER_UNFUNDED_DAILY_LIMIT_MICROS) cannot be negative, got %d",
			c.Limits.UnfundedDailyLimitMicros)
	}
	if c.Limits.PlatformHourlyAlertMicros < 0 {
		return fmt.Errorf("config: limits.platform_hourly_alert_micros (ROUTER_PLATFORM_HOURLY_ALERT_MICROS) cannot be negative, got %d",
			c.Limits.PlatformHourlyAlertMicros)
	}
	if err := c.Async.validate(); err != nil {
		return err
	}
	return c.validateShard()
}

// checkIDs refuses an id of the list setting key that is empty, has spaces around it or holds
// two ids. A variable is split at commas and trimmed, but a YAML file is not, and an id that
// matches nothing turns the setting off for it without a word.
func checkIDs(key, noun string, ids []string) error {
	for _, id := range ids {
		if id == "" {
			return fmt.Errorf("config: %s (%s) has an empty %s: remove the empty item", key, variables[key], noun)
		}
		if id != strings.TrimSpace(id) {
			return fmt.Errorf("config: %s (%s) holds %ss with no spaces around them, got %q", key, variables[key], noun, id)
		}
		if !listedID.MatchString(id) {
			return fmt.Errorf("config: %s holds one %s per item, made of letters, digits, "+
				"'.', '_', '~' and '-', got %q: write the ids as a YAML list", key, noun, id)
		}
	}
	return nil
}

// listedID is the shape of an id in a list setting: a comma, a space or a semicolon in it would
// mean the operator meant two ids.
var listedID = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// asyncQueueScopes mirrors internal/tasks.QueueCatalog for config validation without an import cycle.
var asyncQueueScopes = map[string]struct{ shard, global bool }{
	"events":          {shard: true},
	"webhooks":        {shard: true, global: true},
	"media":           {shard: true},
	"image-post":      {shard: true},
	"image-draw":      {shard: true},
	"knowledge":       {global: true},
	"knowledge-files": {shard: true},
	"simulations":     {shard: true},
	"maintenance":     {shard: true, global: true},
}

// validate refuses unknown async backends, scopes, queue names, or non-positive concurrency.
func (a Async) validate() error {
	switch a.Backend {
	case AsyncBackendAsynq, AsyncBackendInProcess:
	default:
		return fmt.Errorf("config: async.backend (ROUTER_ASYNC_BACKEND) is %s or %s, got %q",
			AsyncBackendAsynq, AsyncBackendInProcess, a.Backend)
	}
	switch a.Scope {
	case AsyncScopeBoth, AsyncScopeShard, AsyncScopeGlobal:
	default:
		return fmt.Errorf("config: async.scope (ROUTER_ASYNC_SCOPE) is %s, %s or %s, got %q",
			AsyncScopeBoth, AsyncScopeShard, AsyncScopeGlobal, a.Scope)
	}
	if a.Worker.Concurrency <= 0 {
		return fmt.Errorf("config: async.worker.concurrency (ROUTER_ASYNC_WORKER_CONCURRENCY) must be positive, got %d",
			a.Worker.Concurrency)
	}
	if a.Worker.ShutdownTimeout < 0 {
		return fmt.Errorf("config: async.worker.shutdown_timeout (ROUTER_ASYNC_WORKER_SHUTDOWN_TIMEOUT) cannot be negative, got %s",
			a.Worker.ShutdownTimeout)
	}
	var hasAll bool
	var matchedScope int
	for _, entry := range a.Worker.Queues {
		spec := strings.TrimSpace(entry)
		if spec == "" {
			continue
		}
		if spec == "all" {
			hasAll = true
			continue
		}
		name, weightRaw, hasWeight := strings.Cut(spec, ":")
		name = strings.TrimSpace(name)
		if !slices.Contains(AsyncQueueNames, name) {
			return fmt.Errorf("config: async.worker.queues (ROUTER_ASYNC_WORKER_QUEUES) names unknown queue %q (known: %s)",
				name, strings.Join(AsyncQueueNames, ", "))
		}
		if hasWeight {
			weight, err := strconv.Atoi(strings.TrimSpace(weightRaw))
			if err != nil || weight <= 0 {
				return fmt.Errorf("config: async.worker.queues (ROUTER_ASYNC_WORKER_QUEUES) weight for %q must be a positive integer, got %q",
					name, weightRaw)
			}
		}
		sc := asyncQueueScopes[name]
		if (a.Scope == AsyncScopeBoth && (sc.shard || sc.global)) ||
			(a.Scope == AsyncScopeShard && sc.shard) ||
			(a.Scope == AsyncScopeGlobal && sc.global) {
			matchedScope++
		}
	}
	if a.Worker.Enabled && len(a.Worker.Queues) > 0 && !hasAll && matchedScope == 0 {
		return fmt.Errorf("config: async.worker.queues (%s) selects no queue for async.scope=%s",
			strings.Join(a.Worker.Queues, ","), a.Scope)
	}
	for _, name := range slices.Sorted(maps.Keys(a.Worker.QueueConcurrency)) {
		if !slices.Contains(AsyncQueueNames, name) {
			return fmt.Errorf("config: async.worker.queue_concurrency (ROUTER_ASYNC_WORKER_QUEUE_CONCURRENCY) names unknown queue %q (known: %s)",
				name, strings.Join(AsyncQueueNames, ", "))
		}
		if a.Worker.QueueConcurrency[name] <= 0 {
			return fmt.Errorf("config: async.worker.queue_concurrency.%s must be positive, got %d",
				name, a.Worker.QueueConcurrency[name])
		}
	}
	return nil
}

// retiredAuthSettings are the auth settings the router no longer reads, each with what to set
// instead. Load refuses one the deployment still sets, as it refuses auth.kek.
var retiredAuthSettings = []struct{ key, env, instead string }{
	{"auth.manage_key", "ROUTER_AUTH_MANAGE_KEY", managementKeysInstead},
	{"auth.ops_key", "ROUTER_AUTH_OPS_KEY", managementKeysInstead},
	{"auth.activity_key", "ROUTER_AUTH_ACTIVITY_KEY", managementKeysInstead},
	{"auth.activity_key_previous", "ROUTER_AUTH_ACTIVITY_KEY_PREVIOUS", managementKeysInstead},
	{"auth.proxy_declares_kind", "ROUTER_AUTH_PROXY_DECLARES_KIND", "remove it. A proxy now signs a token that says each caller's " +
		"kind, with a key from auth.signing_keys (ROUTER_AUTH_SIGNING_KEYS), as kid:secret"},
}

// managementKeysInstead is what to set in place of a key header of the management API.
const managementKeysInstead = "the management API takes a signed token, not a key header. Set auth.manage_keys " +
	"(ROUTER_AUTH_MANAGE_KEYS) to kid:secret, with a secret of at least 32 bytes, and sign each token with that key, " +
	"with the scope manage or activity:read"

// validateAuth checks auth mode, DEVELOPMENT requirement for noauth, and signing/manage key sets.
func (c Config) validateAuth() error {
	mode, err := auth.ParseMode(c.Auth.Mode)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if mode == auth.NoAuth && !c.Development {
		return errors.New("config: auth.mode=noauth requires DEVELOPMENT=true")
	}
	signingKeys, err := auth.ParseKeySet(c.Auth.SigningKeys)
	if err != nil {
		return fmt.Errorf("config: auth.signing_keys (ROUTER_AUTH_SIGNING_KEYS): %w", err)
	}
	manageKeys, err := auth.ParseKeySet(c.Auth.ManageKeys)
	if err != nil {
		return fmt.Errorf("config: auth.manage_keys (ROUTER_AUTH_MANAGE_KEYS): %w", err)
	}
	for _, s := range signingKeys.Entries() {
		for _, m := range manageKeys.Entries() {
			if slices.Equal(s.Secret, m.Secret) {
				return errors.New("config: auth.signing_keys (ROUTER_AUTH_SIGNING_KEYS) and auth.manage_keys (ROUTER_AUTH_MANAGE_KEYS) must not share a secret")
			}
		}
	}
	return nil
}

// validate refuses a shard routing naming a country, a region or a shard that cannot be one.
// A shard is named as ROUTER_SHARD names it, a lowercase word such as europe-west4.
func (r ShardRouting) validate() error {
	if r.Default != "" && !providerRegion.MatchString(r.Default) {
		return fmt.Errorf("config: shard_routing.default (ROUTER_SHARD_ROUTING_DEFAULT) is a shard such as us-east4, got %q", r.Default)
	}
	for _, country := range slices.Sorted(maps.Keys(r.Countries)) {
		if !countryCode.MatchString(country) || !providerRegion.MatchString(r.Countries[country]) {
			return fmt.Errorf("config: shard_routing.countries (ROUTER_SHARD_ROUTING_COUNTRIES) maps a country code to its shard, "+
				"such as DE=europe-west4, got %s=%q", country, r.Countries[country])
		}
	}
	for _, region := range slices.Sorted(maps.Keys(r.Regions)) {
		if !pricing.ValidRegion(region) || region == pricing.DefaultRegion || !providerRegion.MatchString(r.Regions[region]) {
			return fmt.Errorf("config: shard_routing.regions (ROUTER_SHARD_ROUTING_REGIONS) maps an agent region other than %s "+
				"to its shard, such as eu=europe-west4, got %s=%q", pricing.DefaultRegion, region, r.Regions[region])
		}
	}
	if r.Home != "" && !providerRegion.MatchString(r.Home) {
		return fmt.Errorf("config: shard_routing.home (ROUTER_SHARD_ROUTING_HOME) is a shard such as us-east4, got %q", r.Home)
	}
	geographyOf := map[string]string{}
	for _, geography := range slices.Sorted(maps.Keys(r.Residency)) {
		shards := r.Residency[geography]
		known := slices.Contains([]string{shardmap.GeographyUS, shardmap.GeographyEU, shardmap.GeographyCanada}, geography)
		unnamed := slices.ContainsFunc(shards, func(shard string) bool { return !providerRegion.MatchString(shard) })
		if !known || len(shards) == 0 || unnamed {
			return fmt.Errorf("config: shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY) maps us, eu or ca to its shards "+
				"in order of preference, such as us=us-east4|us-west1, got %s=%q", geography, strings.Join(shards, "|"))
		}
		for _, shard := range shards {
			if other, ok := geographyOf[shard]; ok && other != geography {
				return fmt.Errorf("config: shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY) puts a shard in one geography, "+
					"got %q in both %s and %s", shard, other, geography)
			}
			geographyOf[shard] = geography
		}
	}
	return nil
}

// validateUsage refuses a usage service the router could not ship to. A token without a URL is
// allowed, since unsetting the URL alone is how shipping is stopped; the router warns of it.
func (c Config) validateUsage() error {
	if c.Usage.URL == "" {
		if c.Usage.RedisURL != "" {
			return errors.New("config: usage.redis_url (ROUTER_USAGE_REDIS_URL) is the usage service's Redis, so it needs usage.url (ROUTER_USAGE_URL)")
		}
		return nil
	}
	if parsed, err := url.Parse(c.Usage.URL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("config: usage.url (ROUTER_USAGE_URL) is the usage service's base URL, such as http://usage:8070")
	}
	if c.Usage.Token == "" {
		return errors.New("config: usage.url (ROUTER_USAGE_URL) is set, so usage.token (ROUTER_USAGE_TOKEN) must hold " +
			"the usage service's ingest token")
	}
	return nil
}

// ProxyURL parses raw as the proxy's public URL, http or https://<IPv4 address>:port, and says
// whether it is one a sandbox can use. https is the proxy serving TLS. The URL carries the sandbox's own credential as its user, so it has
// none. The sandbox may reach that address alone, through Daytona's network allow list, which
// takes IP ranges, so it has no DNS to look a name up with, and no IPv6 route (live probe,
// 2026-10-22). The address must be public: a sandbox reaches no loopback, private (RFC 1918),
// link-local (169.254/16, the metadata address too), unspecified or broadcast address, nor one
// of reservedRanges, and the range would let it reach that address of the provider's network.
// The port is 1 to 65535, and the URL has no path, query or fragment.
func ProxyURL(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return nil, false
	}
	address, err := netip.ParseAddr(parsed.Hostname())
	if err != nil || !address.Is4() || !address.IsGlobalUnicast() || address.IsPrivate() ||
		slices.ContainsFunc(reservedRanges, func(reserved netip.Prefix) bool { return reserved.Contains(address) }) {
		return nil, false
	}
	port, err := strconv.Atoi(parsed.Port())
	return parsed, err == nil && port >= 1 && port <= 65535
}

// reservedRanges are the IPv4 ranges IsGlobalUnicast and IsPrivate let through that IANA's IPv4
// Special-Purpose Address Registry (RFC 6890,
// https://www.iana.org/assignments/iana-ipv4-special-registry) marks not globally reachable or
// deprecated: no host a proxy runs on has an address in them. egress.IsPublic refuses them too,
// and also the documentation ranges (RFC 5737), which are left out so a test can stand in a
// public address with one.
var reservedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "This network", RFC 791 section 3.2: a source, never a destination
	netip.MustParsePrefix("100.64.0.0/10"), // Shared Address Space, RFC 6598: a carrier's NAT
	// IETF Protocol Assignments, RFC 6890 section 2.1. Its two globally reachable addresses,
	// 192.0.0.9 and 192.0.0.10 (RFC 7723, RFC 8155), are anycast services, not a proxy.
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), // 6to4 Relay Anycast, deprecated by RFC 7526
	netip.MustParsePrefix("198.18.0.0/15"),  // Benchmarking, RFC 2544
	netip.MustParsePrefix("240.0.0.0/4"),    // Reserved, RFC 1112 section 4
}

// validateProxyListenFD refuses an inherited proxy socket the router would not serve: one
// without the proxy on, a descriptor that cannot be one, or the public listener's own.
func (c Config) validateProxyListenFD() error {
	fd := c.CodeSandbox.ProxyListenFD
	switch {
	case fd == 0:
		return nil
	case fd < 0:
		return fmt.Errorf("config: code_sandbox.proxy_listen_fd (ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD) is a file descriptor, got %d", fd)
	case c.CodeSandbox.ProxyAddr == "":
		return errors.New("config: code_sandbox.proxy_listen_fd (ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD) is the proxy's socket, " +
			"and the proxy is served only with code_sandbox.proxy_addr (ROUTER_CODE_SANDBOX_PROXY_ADDR) set")
	case fd == c.ListenFD:
		return fmt.Errorf("config: code_sandbox.proxy_listen_fd and listen_fd are both %d: the proxy and the API need a socket each", fd)
	}
	return nil
}

// validateShard refuses shard settings that would write a shard's calls where no reader
// looks for them.
func (c Config) validateShard() error {
	if c.Postgres.ShardDSN != "" && c.Postgres.DSN == "" {
		return errors.New("config: postgres.shard_dsn is a shard's half of postgres.dsn: set postgres.dsn")
	}
	if c.Postgres.MigrateDSN != "" && c.Postgres.DSN == "" {
		return errors.New("config: postgres.migrate_dsn migrates postgres.dsn's database: set postgres.dsn")
	}
	if c.Postgres.ShardMigrateDSN != "" && (c.Postgres.MigrateDSN == "" || c.Postgres.ShardDSN == "" || c.Postgres.ShardDSN == c.Postgres.DSN) {
		return errors.New("config: postgres.shard_migrate_dsn migrates postgres.shard_dsn's own database: set postgres.shard_dsn and postgres.migrate_dsn")
	}
	if c.Postgres.MigrateDSN != "" && c.Postgres.ShardMigrateDSN == "" &&
		c.Postgres.ShardDSN != "" && c.Postgres.ShardDSN != c.Postgres.DSN {
		return errors.New("config: postgres.migrate_dsn migrates the shared database alone: set postgres.shard_migrate_dsn too")
	}
	if c.Redis.Shard.Addr != "" && c.Redis.Addr == "" {
		return errors.New("config: redis.shard.addr is a shard's half of redis.addr: set redis.addr")
	}
	if len(c.Shards) == 0 {
		if c.Postgres.ShardDSN != "" {
			return errors.New("config: postgres.shard_dsn keeps this shard's calls apart, and every shard runs its part of " +
				"the work queued for all of them only if shards lists it: set shards (ROUTER_SHARDS) to every shard's name, " +
				"this one's included")
		}
		return nil
	}
	if c.Shard == "" {
		return errors.New("config: shards (ROUTER_SHARDS) names every shard: set shard (ROUTER_SHARD) to this one's name")
	}
	if !slices.Contains(c.Shards, c.Shard) {
		return fmt.Errorf("config: shards (ROUTER_SHARDS) does not list this shard, %q", c.Shard)
	}
	placed := slices.Concat(slices.Collect(maps.Values(c.ShardRouting.Residency))...)
	if c.ShardRouting.Home != "" {
		placed = append(placed, c.ShardRouting.Home)
	}
	for _, shard := range slices.Sorted(slices.Values(placed)) {
		if !slices.Contains(c.Shards, shard) {
			return fmt.Errorf("config: shard_routing.home and shard_routing.residency name shards of shards (ROUTER_SHARDS), "+
				"which does not list %q", shard)
		}
	}
	if c.Usage.URL == "" {
		return errors.New("config: a deployment of shards counts spend against limits in the usage service, " +
			"since no shard reads another's requests: set usage.url (ROUTER_USAGE_URL)")
	}
	return nil
}

// validateAppTenancy refuses an app mode that could not keep its promises. Registered apps
// and their keys live in Postgres. A fixed user token is the deployment's own, and the voice
// edge would prefer it to a token of the app a session is in. And the customer picks whose
// stored Stream secret mints a caller's tokens, so it has to be one nobody could name for
// themselves: noauth, and a proxy that does not declare kinds, take it from the caller's own
// X-Customer-Id.
func (c Config) validateAppTenancy() error {
	if c.Postgres.DSN == "" {
		return fmt.Errorf("config: stream.tenancy=%s keeps every app's server token in Postgres: set postgres.dsn", TenancyApp)
	}
	if strings.TrimSpace(c.Auth.Mode) != "proxy" {
		return fmt.Errorf("config: stream.tenancy=%s requires auth.mode=proxy", TenancyApp)
	}
	if c.Stream.MintURL == "" || c.Stream.MintToken == "" {
		return fmt.Errorf("config: stream.tenancy=%s signs agents' and guests' tokens at the gateway: "+
			"set stream.mint_url and stream.mint_token", TenancyApp)
	}
	if c.Stream.UserToken != "" {
		return fmt.Errorf("config: stream.tenancy=%s cannot use stream.user_token, which is one "+
			"app's fixed token: unset it", TenancyApp)
	}
	return nil
}

// export writes the settings back into the environment.
//
// The router is not the only thing that reads them: cmd/agent and cmd/phone run against
// the same database, the integration suites find it the same way, and the packages
// holding a bucket or a provider credential read their own variable. One loader that
// leaves the environment as it found it would mean two answers to where Postgres is.
func (c Config) export() error {
	values := map[string]string{
		"addr":                          c.Addr,
		"public_url":                    c.PublicURL,
		"region_public_url":             c.RegionPublicURL,
		"log_level":                     c.LogLevel,
		"dashboard_url":                 c.DashboardURL,
		"trusted_proxies":               strings.Join(c.TrustedProxies, ","),
		"routing_config":                c.RoutingConfig,
		"phone_config":                  c.PhoneConfig,
		"prices_file":                   c.PricesFile,
		"voices_bucket_url":             c.VoicesBucketURL,
		"knowledge_bucket_url":          c.KnowledgeBucketURL,
		"mock_providers":                fmt.Sprint(c.MockProviders),
		"pprof_addr":                    c.PprofAddr,
		"metrics_addr":                  c.MetricsAddr,
		"shard":                         c.Shard,
		"shards":                        strings.Join(c.Shards, ","),
		"postgres.dsn":                  c.Postgres.DSN,
		"postgres.shard_dsn":            c.Postgres.ShardDSN,
		"postgres.migrate_dsn":          c.Postgres.MigrateDSN,
		"postgres.shard_migrate_dsn":    c.Postgres.ShardMigrateDSN,
		"redis.addr":                    c.Redis.Addr,
		"redis.username":                c.Redis.Username,
		"redis.password":                c.Redis.Password,
		"redis.shard.addr":              c.Redis.Shard.Addr,
		"redis.shard.username":          c.Redis.Shard.Username,
		"redis.shard.password":          c.Redis.Shard.Password,
		"node.advertise":                c.Node.Advertise,
		"node.listen":                   c.Node.Listen,
		"listen_fd":                     listenFD(c.ListenFD),
		"shutdown.drain":                c.Shutdown.Drain.String(),
		"auth.mode":                     c.Auth.Mode,
		"auth.kms_key":                  c.Auth.KMSKey,
		"auth.app_keys_kms_key":         c.Auth.AppKeysKMSKey,
		"auth.app_keys_seal":            fmt.Sprint(c.Auth.AppKeysSeal),
		"auth.app_keys_ttl":             c.Auth.AppKeysTTL.String(),
		"auth.app_keys_stale_limit":     c.Auth.AppKeysStaleLimit.String(),
		"auth.app_keys_kms_timeout":     c.Auth.AppKeysKMSTimeout.String(),
		"auth.signing_keys":             c.Auth.SigningKeys,
		"auth.manage_keys":              c.Auth.ManageKeys,
		"development":                   fmt.Sprint(c.Development),
		"stream.api_key":                c.Stream.APIKey,
		"stream.api_secret":             c.Stream.APISecret,
		"stream.base_url":               c.Stream.BaseURL,
		"stream.user_token":             c.Stream.UserToken,
		"stream.tenancy":                c.Stream.Tenancy,
		"stream.fallback":               c.Stream.Fallback,
		"stream.app_id":                 appID(c.Stream.AppID),
		"stream.mint_url":               c.Stream.MintURL,
		"stream.mint_token":             c.Stream.MintToken,
		"chat.inbound_keys":             strings.Join(c.Chat.InboundKeys, ","),
		"chat.bridge_addr":              c.Chat.BridgeAddr,
		"chat.bridge_callers":           strings.Join(c.Chat.BridgeCallers, ","),
		"chat.bridge_peers":             strings.Join(c.Chat.BridgePeers, ","),
		"chat.bridge_hold":              c.Chat.BridgeHold.String(),
		"data_move.retention":           c.DataMove.Retention.String(),
		"rate_limit.messages_per_day":   fmt.Sprint(c.RateLimit.MessagesPerDay),
		"rate_limit.tokens_per_day":     fmt.Sprint(c.RateLimit.TokensPerDay),
		"agent.speculative_replies":     fmt.Sprint(c.Agent.SpeculativeReplies),
		"agent.unified_replies":         fmt.Sprint(c.Agent.UnifiedReplies),
		"agent.chat_timings":            fmt.Sprint(c.Agent.ChatTimings),
		"agent.reply_hedge":             c.Agent.ReplyHedge.String(),
		"agent.flow_hedge":              c.Agent.FlowHedge.String(),
		"agent.transport":               c.Agent.Transport,
		"connectors.enabled":            fmt.Sprint(c.Connectors.Enabled),
		"episodes.idle_after":           c.Episodes.IdleAfter.String(),
		"phone.agent_join_timeout":      c.Phone.AgentJoinTimeout.String(),
		"phone.echo_cancellation":       fmt.Sprint(c.Phone.EchoCancellation),
		"phone.echo_max_delay":          c.Phone.EchoMaxDelay.String(),
		"sandbox.enabled":               fmt.Sprint(c.Sandbox.Enabled),
		"sandbox.recipients":            fmt.Sprint(c.Sandbox.Recipients),
		"sandbox.messages_per_day":      fmt.Sprint(c.Sandbox.MessagesPerDay),
		"sandbox.audio_minutes_per_day": fmt.Sprint(c.Sandbox.AudioMinutesPerDay),

		"code_sandbox.broker":           c.CodeSandbox.Broker,
		"code_sandbox.secret_prefix":    c.CodeSandbox.SecretPrefix,
		"code_sandbox.proxy_addr":       c.CodeSandbox.ProxyAddr,
		"code_sandbox.proxy_listen_fd":  listenFD(c.CodeSandbox.ProxyListenFD),
		"code_sandbox.proxy_ca_cert":    c.CodeSandbox.ProxyCACert,
		"code_sandbox.proxy_ca_key":     c.CodeSandbox.ProxyCAKey,
		"code_sandbox.proxy_public_url": c.CodeSandbox.ProxyPublicURL,
		"code_sandbox.idle_stop":        c.CodeSandbox.IdleStop.String(),
		"code_sandbox.stopped_delete":   c.CodeSandbox.StoppedDelete.String(),
		"code_sandbox.deployment":       c.CodeSandbox.Deployment,
		"code_sandbox.targets":          joinPairs(c.CodeSandbox.Targets),

		"connectors.proxy_calls_per_minute": fmt.Sprint(c.Connectors.ProxyCallsPerMinute),
		"runs.concurrent_per_app":           fmt.Sprint(c.Runs.ConcurrentPerApp),

		"telnyx.api_key":       c.Telnyx.APIKey,
		"telnyx.connection_id": c.Telnyx.ConnectionID,
		"telnyx.public_key":    c.Telnyx.PublicKey,

		"twilio.account_sid":        c.Twilio.AccountSID,
		"twilio.webhook_auth_token": c.Twilio.WebhookAuthToken,

		"usage.url":        c.Usage.URL,
		"usage.token":      c.Usage.Token,
		"usage.manage_key": c.Usage.ManageKey,
		"usage.redis_url":  c.Usage.RedisURL,

		"limits.mode":              string(c.Limits.Mode),
		"permissions.mode":         string(c.Permissions.Mode),
		"permissions.enforce_apps": strings.Join(c.Permissions.EnforceApps, ","),

		"provider_accounts.file":               c.ProviderAccounts.File,
		"provider_accounts.yaml":               c.ProviderAccounts.YAML,
		"provider_accounts.mode":               string(c.ProviderAccounts.Mode),
		"provider_accounts.enforce_apps":       strings.Join(c.ProviderAccounts.EnforceApps, ","),
		"provider_accounts.enforce_regions":    strings.Join(c.ProviderAccounts.EnforceRegions, ","),
		"provider_accounts.enforce_operations": strings.Join(c.ProviderAccounts.EnforceOperations, ","),
		"limits.slack_token":       c.Limits.SlackToken,
		"limits.slack_channel":     c.Limits.SlackChannel,
		"limits.app_url":           c.Limits.AppURL,
		"limits.staff_url":         c.Limits.StaffURL,

		"limits.refusals_by_app_organizations": strings.Join(c.Limits.RefusalsByAppOrganizations, ","),
		"limits.unfunded_hourly_limit_micros":  fmt.Sprint(c.Limits.UnfundedHourlyLimitMicros),
		"limits.unfunded_daily_limit_micros":   fmt.Sprint(c.Limits.UnfundedDailyLimitMicros),
		"limits.platform_hourly_alert_micros":  fmt.Sprint(c.Limits.PlatformHourlyAlertMicros),

		"knowledge.min_chunk":   fmt.Sprint(c.Knowledge.MinChunk),
		"knowledge.max_heading": fmt.Sprint(c.Knowledge.MaxHeading),
		"knowledge.regions":     joinPairs(c.Knowledge.Regions),

		"shard_routing.default":   c.ShardRouting.Default,
		"shard_routing.countries": joinPairs(c.ShardRouting.Countries),
		"shard_routing.regions":   joinPairs(c.ShardRouting.Regions),
		"shard_routing.home":      c.ShardRouting.Home,
		"shard_routing.residency": joinPairLists(c.ShardRouting.Residency),

		"async.backend":                  c.Async.Backend,
		"async.scope":                    c.Async.Scope,
		"async.worker.enabled":           fmt.Sprint(c.Async.Worker.Enabled),
		"async.worker.queues":            strings.Join(c.Async.Worker.Queues, ","),
		"async.worker.concurrency":       fmt.Sprint(c.Async.Worker.Concurrency),
		"async.worker.queue_concurrency": joinIntPairs(c.Async.Worker.QueueConcurrency),
		"async.worker.strict_priority":   fmt.Sprint(c.Async.Worker.StrictPriority),
		"async.worker.shutdown_timeout":  c.Async.Worker.ShutdownTimeout.String(),
		"async.scheduler.enabled":        fmt.Sprint(c.Async.Scheduler.Enabled),
	}
	for key, value := range values {
		if value == "" {
			continue
		}
		if err := os.Setenv(variables[key], value); err != nil {
			return err
		}
	}
	return nil
}

// splitList reads a comma-separated variable, dropping the empty entries a trailing comma
// leaves behind.
func splitList(raw string) []string {
	var entries []string
	for _, entry := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			entries = append(entries, trimmed)
		}
	}
	return entries
}

// splitPairs reads a comma-separated variable of name=value entries. An entry with no name
// is dropped, the same as an empty one.
func splitPairs(raw string) map[string]string {
	entries := map[string]string{}
	for _, entry := range splitList(raw) {
		name, value, _ := strings.Cut(entry, "=")
		if name = strings.TrimSpace(name); name != "" {
			entries[name] = strings.TrimSpace(value)
		}
	}
	return entries
}

// splitPairLists reads a comma-separated variable of name=value|value entries, dropping the
// empty values and the entries with no name.
func splitPairLists(raw string) map[string][]string {
	entries := map[string][]string{}
	for name, values := range splitPairs(raw) {
		entries[name] = nil
		for _, value := range strings.Split(values, "|") {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				entries[name] = append(entries[name], trimmed)
			}
		}
	}
	return entries
}

// joinPairLists writes what splitPairLists reads, in name order.
func joinPairLists(entries map[string][]string) string {
	joined := make(map[string]string, len(entries))
	for name, values := range entries {
		joined[name] = strings.Join(values, "|")
	}
	return joinPairs(joined)
}

// joinPairs writes what splitPairs reads, in name order so the variable is the same every
// time.
func joinPairs(entries map[string]string) string {
	written := make([]string, 0, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		written = append(written, name+"="+entries[name])
	}
	return strings.Join(written, ",")
}

// splitIntPairs reads a comma-separated variable of name=int entries. A non-integer value is
// recorded as 0 so validate() refuses it clearly.
func splitIntPairs(raw string) map[string]int {
	entries := map[string]int{}
	for name, value := range splitPairs(raw) {
		n, err := strconv.Atoi(value)
		if err != nil {
			n = 0
		}
		entries[name] = n
	}
	return entries
}

// joinIntPairs writes what splitIntPairs reads, in name order.
func joinIntPairs(entries map[string]int) string {
	written := make([]string, 0, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		written = append(written, fmt.Sprintf("%s=%d", name, entries[name]))
	}
	return strings.Join(written, ",")
}

// listenFD writes an inherited socket back, or nothing for none: descriptor zero is standard
// input, never a listener.
func listenFD(fd int) string {
	if fd == 0 {
		return ""
	}
	return fmt.Sprint(fd)
}

// appID writes an app id back, or nothing for one nobody set.
func appID(id int64) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprint(id)
}
