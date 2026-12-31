//go:build integration

package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/userteams"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/blob"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/resolver"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/detectionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagerouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/siptrunk"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/vendors"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing/pricingtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/relay"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/daytona/daytonatest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store/storetest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/internal/transitional"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voices"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/twiliosig"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

// suiteActivityInterval is how often a suite's activity record is written: a router writes it
// once a minute, which no test waits for.
const suiteActivityInterval = 250 * time.Millisecond

// suiteConnections caps each suite's pool, so ten suites at once stay well inside the
// hundred connections Postgres allows.
const suiteConnections = 5

// settleFor is how long a test waits for something crossing a socket or a queue to arrive.
const settleFor = 5 * time.Second

// migrated runs the migrations once per database for every suite in the run: they set
// goose's globals and attach triggers, neither of which two suites may do at once.
var migrated = struct {
	sync.Mutex
	databases map[string]bool
}{databases: map[string]bool{}}

// migrate applies the migrations to the suite's database, unless a suite before it did.
func migrate(ctx context.Context, db *store.Store, dsn string) error {
	migrated.Lock()
	defer migrated.Unlock()
	if migrated.databases[dsn] {
		return nil
	}
	if err := db.Migrate(ctx); err != nil {
		return err
	}
	migrated.databases[dsn] = true
	return nil
}

// queueSeq and queueRun give each suite's Asynq queues a name unique across suites and
// concurrent test processes, so everything stays isolated on Redis database 0.
var (
	queueSeq atomic.Int32
	queueRun = uuid.NewString()[:8]
)

// runSuite runs a suite beside the others. Every suite has its own router, sessions,
// queues and connections, and shares only Postgres, where every row a test makes has an id
// of its own.
func runSuite(t *testing.T, s suite.TestingSuite) {
	t.Parallel()
	runSerialSuite(t, s)
}

// runSerialSuite runs a suite before any parallel suites start, for suites that assert
// exact counts on process-wide Prometheus counters that parallel suites also increment.
func runSerialSuite(t *testing.T, s suite.TestingSuite) {
	// Registered first, so it runs once every other cleanup has.
	t.Cleanup(func() { forgetCleanups(t) })
	suite.Run(t, s)
}

// forgetCleanups lets go of the cleanups t has run, and so of the suite they close over. The
// testing package keeps every parallel test until the package ends, and a test keeps the slice
// its cleanups were taken from: new ones write over them.
func forgetCleanups(t *testing.T) {
	for range maxSuiteCleanups {
		t.Cleanup(func() {})
	}
}

// maxSuiteCleanups is more cleanups than any suite registers on its own test, those its tests
// and their subtests register on theirs not counted.
const maxSuiteCleanups = 256

// BeforeTest, in a suite with a database of its own, requires that no scheduled task is left
// and empties the table once the test is done, whoever's tasks they are, so none a test leaves
// due is claimed by the next test's worker. It runs after SetupTest, which may start tasks of its own.
func (s *RouterSuite) BeforeTest(_, _ string) {
	if s.database == "" || s.store == nil {
		return
	}
	t := s.T()
	count, err := s.store.GlobalDB().NewSelect().Model((*store.ScheduledTask)(nil)).Count(context.Background())
	require.NoError(t, err)
	require.Zero(t, count, "a task is left from an earlier test or run")
	// A database that stalls past the driver's 10s read timeout fails the delete, and the next
	// test would then fail on this one's tasks; the delete is tried again until it lands.
	t.Cleanup(func() {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			_, err := s.store.GlobalDB().NewDelete().Model((*store.ScheduledTask)(nil)).Where("true").Exec(context.Background())
			assert.NoError(c, err)
		}, time.Minute, 100*time.Millisecond, "the tasks were never deleted")
	})
}

// suiteKEK seals the secrets of the keys the suite makes. It is the same for every suite,
// so a fixture one suite loaded opens in another.
const suiteKEK = "router suite"

// suiteTrunkKEK seals the trunk passwords of the numbers the phone service attaches.
const suiteTrunkKEK = "router suite sip trunks"

// The Stream app the suite mints call tokens for. Minting signs a token rather than
// fetching one, so a made-up app is enough to exercise the join paths.
const (
	suiteStreamKey    = "suite-stream-key"
	suiteStreamSecret = "suite-stream-secret"
	// suiteStreamApp is that app's id, which the router knows, so work pinned to any other
	// app is recognised as somebody else's.
	suiteStreamApp = 1
)

// suiteManageKey and suitePreviousManageKey are the HS256 keys that sign management API JWTs.
const (
	suiteManageKeyID         = "m1"
	suiteManageKey           = "suite-manage-key-32-bytes-long!!"
	suitePreviousManageKeyID = "m0"
	suitePreviousManageKey   = "suite-prev-manage-key-32-bytes!!"
	suiteProxyKeyID          = "p1"
	suiteProxySigningKey     = "suite-proxy-signing-key-32bytes!"
)

// RouterSuite runs the whole router against Postgres and Redis with real API key auth, for
// suites to embed. A suite picks the app its clients call in its SetupTest:
// s.useFixture("standard") for the app most tests share, or s.useApp(s.data.createApp())
// for one of its own.
//
// Nothing is cleaned up. Every row a test makes has a fresh UUID, so nothing an earlier
// test or run left in Postgres gets in its way.
type RouterSuite struct {
	suite.Suite

	store *store.Store
	// teamClocks is the clock of each node newNode made, until the test that made it ends.
	teamClocks map[*Server]*teamClock
	// otherStore is the store of otherNode, on the same databases, named for its shard.
	otherStore *store.Store
	// otherShardApart keeps otherStore's shard rows in a database of their own, as a shard in
	// another region keeps them, for a suite to set before it starts.
	otherShardApart bool
	configs         *store.Store
	live            *live.Client
	sealer          *auth.Sealer
	// dataKeys, when a suite sets it before SetupSuite runs, is the KMS that wraps the apps'
	// data keys: the suite's credential stores then open credentials sealed under them, as
	// cmd/router's do with auth.app_keys_kms_key set.
	dataKeys appkeys.KMS
	// sealDataKeys turns on auth.app_keys_seal for dataKeys, so new secrets go under the apps'
	// data keys.
	sealDataKeys bool
	// appKeys are the data keys dataKeys wraps, as the suite's stores and routers use them, and
	// nil without dataKeys.
	appKeys *appkeys.Keys
	// storeOptions are what the suite's store was opened with, for a node on the same databases.
	storeOptions store.Options
	// activity is the activity record every node of the suite counts in.
	activity *activity.Recorder
	// manager runs the suite's sessions, for a test about what ends them from inside.
	manager *session.Manager
	// library is the voice libraries the suite's router reads, empty until a test registers one.
	library *voices.Catalogue
	// afterClientRead is run once, by the next lookup of a connector's client that afterReadingAClient wraps, after it
	// read the client.
	afterClientRead atomic.Pointer[func()]

	// appMode runs the suite's Stream through app mode's own source, over the suite's
	// database and keyring, with the deployment's app as the fallback: behind a gateway,
	// whose mint endpoint is the suite's, that forwards each app's server token and vouches
	// for its hooks. A suite sets it, and the one after it, before SetupSuite runs.
	appMode bool
	// appRefuses turns app mode's fallback off, so a customer with no app of its own is
	// written nowhere.
	appRefuses bool
	// refusedMintApps lists Stream app IDs that the suite's fake gatewayMint refuses with 404,
	// simulating an app that has no Stream app of its own.
	refusedMintApps sync.Map
	// proxied authenticates as a router behind Stream's proxy does, believing the headers it
	// writes, so a test names its caller with proxiedClient rather than a key.
	proxied bool
	// release is the version the router says it was built from (Options.Release). A suite
	// sets it before SetupSuite runs; empty, as a local build is, names none.
	release string
	// byCustomer authenticates as a local router in proxy mode with nothing in front, as
	// every example runs: a caller names its customer itself and is a backend unless it
	// declares otherwise.
	byCustomer bool
	// recordsConversations writes the rows of the stub speech-to-speech model, for a suite that
	// reads them. The other suites leave them unwritten, since their agents talk to it in every call.
	recordsConversations bool
	// shipping ships the conversation model's rows to a usage service of the suite's own,
	// usage, as cmd/router's writer does.
	shipping bool
	usage    *usagetest.Service
	// usageReportTimeout is how long the usage report waits for the usage service. A suite sets
	// it before SetupSuite runs; zero keeps the router's own.
	usageReportTimeout time.Duration
	// limited reads every organization's money from that usage service, started with its
	// management API before the policies, through usageFront, which a test can take down; and
	// lets the rows the service acks go from what the policies hold. It ships, too.
	limited    bool
	usageFront *usageFront
	enforcer   *policy.Enforcer
	// holds is the Redis the suite's policies share holds through, as the routers of a
	// deployment do; nil keeps them in the process.
	holds rueidis.Client
	// limitsMode is the suite's ROUTER_LIMITS_MODE, for a suite to set before it starts the
	// harness. Empty is enforce.
	limitsMode config.LimitsMode
	// permissionsMode is the suite's ROUTER_PERMISSIONS_MODE, for a suite to set before it starts
	// the harness. Empty is enforce, as the spec has tests run.
	permissionsMode config.PermissionsMode
	permissions     *permission.Checker
	// privateModels lets the suite's custom models sit on a private address, as a self-hosted
	// router's models.private_endpoints does; a suite sets it before it starts the harness.
	privateModels bool
	// simulationTasks, when a suite sets it before SetupSuite runs, is the queue the suite's
	// simulation runner puts its runs on, as cmd/router's runner puts them on the async
	// runtime. Nil has the runner hold them in the process.
	simulationTasks *taskstest.Runner
	// owned are the apps the suite made or used, whose rows must all name a key.
	ownedMu sync.Mutex
	owned   []string
	// deploymentKnown has the suite's Stream say which app is the deployment's own, as a
	// deployment-mode router that was given its app id does.
	deploymentKnown bool
	// database gives the suite a database of its own, named after it, in place of the one
	// the suites share, for a suite whose tests act on rows other tests made: a
	// scheduled-task worker claims every task due in its database, whoever made it, the
	// channel bridge's inbound worker every queued message, and the guest memory move sweep
	// every move due. A suite sets it before SetupSuite runs.
	database string
	server   *httptest.Server
	// router is the suite's router itself, for what cmd/router calls on it besides serving.
	router *Server
	app    testApp
	// handOffs, while a test holds them (holdHandOffs), and handedOver, the hand-offs and their
	// turns running, are the inbound worker's hand-offs to the agent (answerQueued).
	handOffs   atomic.Pointer[chan struct{}]
	handedOver atomic.Int32

	// streams, modalities and conversations are what the suite's router was built from,
	// kept so that otherNode can build a second one over the same routing.
	streams       *Streams
	modalities    map[routing.Modality]routing.Inspector
	conversations *conversation.Service
	// relayPrefix names this suite's relay channels and the keys saying which of its
	// nodes runs what. Pub/sub ignores the database number the rest of a suite's keys are
	// kept apart by, so this is the only thing stopping one suite's nodes from reading
	// another's sessions.
	relayPrefix string
	// redisAddr and shardRedisAddr are the addresses of the deployment's Redis, which the work
	// bus is on, and of the one every node's relay is on.
	redisAddr, shardRedisAddr string
	// workRedis, set by a test about a node made again, is the client the work bus is on, in
	// place of the suite's own.
	workRedis rueidis.Client
	// shard and otherShard are the shards of the suite's node and of otherNode, for a suite
	// about shards to set before it starts the harness. Nodes in two shards have a relay
	// each. Empty is one deployment of one shard.
	shard, otherShard string
	// shardRouting is where every node of the suite sends a hook's work, by shard.
	shardRouting shardmap.Map
	// shards are the shards every node of the suite knows (Options.Shards), for a suite to set
	// before it starts the harness.
	shards []string
	// reachesWorkers gives the suite's node a view of the workers on every node over the work
	// bus, as cmd/router builds one wherever there is Redis, for a suite whose sessions on other
	// nodes use a worker connected here.
	reachesWorkers bool

	// unauthenticatedClient sends no credentials. The rest hold the app's key:
	// anonymousClient goes by a name nothing proves, guestClient and client are signed-in
	// end users, a guest and a permanent one, and serverClient is the app's own backend.
	unauthenticatedClient *testClient
	anonymousClient       *testClient
	guestClient           *testClient
	client                *testClient
	serverClient          *testClient

	// The stubs standing in for providers, for a test to read back what the router asked
	// them for. model answers questions, vision is the one that can see, knowledge keeps the
	// passages written to it. holding answers once a test lets it, for a summary that has to
	// still be in the writing. thinker signs its thinking, as Claude does.
	model     *scriptedLLM
	vision    *scriptedLLM
	holding   *scriptedLLM
	thinker   *scriptedLLM
	knowledge *knowledgeBase
	// pageKnowledge is the base the page reader writes to, apart from knowledge.
	pageKnowledge *knowledgeBase
	// knowledgeBucket is where an uploaded knowledge file waits to be read.
	knowledgeBucket *blob.Bucket
	// knowledgeRedis and knowledgeQueue are where uploaded files wait to be read.
	knowledgeRedis asynq.RedisClientOpt
	knowledgeQueue string
	memories       *keptMemories
	// signed are the vendors of memory, knowledge bases and sandboxes under a BAA.
	signed routing.BAAs
	// voice keeps what every stub voice was told to say. Each socket is given a stub voice
	// and transcriber of its own, so one a test left open cannot read what the next test
	// sends; newestVoice and newestEars are the last the router started, read through
	// speaking and ears.
	voice *saidLog
	// hearingOpens, if set, runs as a transcriber opens, once it was admitted.
	hearingOpens func()
	speechMu     sync.Mutex
	newestVoice  *recordingTTS
	newestEars   *quietSTT
	newestEdge   *silentEdge
	// unconfiguredBuilds counts what the "unconfigured" transcriber was asked to build.
	unconfiguredBuilds atomic.Int64
	// noted are the "noted" models opened so far, one per session, newest last, for a test
	// whose sessions each need a model of their own to read back.
	notedMu sync.Mutex
	noted   []*scriptedLLM
	// scheduled are the "scheduling" models opened so far, one per session, newest last.
	// They run the tool calls schedulingScript queues, so a test of the scheduling tools
	// scripts its own sessions' turns and reads back what each model was offered.
	scheduledMu      sync.Mutex
	scheduled        []*schedulingModel
	schedulingScript schedulingScript
	// retries, when set, are the waits the test's scheduled-task workers retry a failed
	// occurrence after (newScheduler), in place of the scheduler's own; finishRetries the
	// waits before they write a failed outcome again.
	retries       []time.Duration
	finishRetries []time.Duration

	// chat is the Stream Chat the conversations are written to and transcripts read from:
	// the deployment's own app. apps gives a customer an app of its own instead, and
	// stream is what the API resolves through.
	chat   *chattest.Server
	apps   *suiteApps
	stream *streamapp.Clients

	// dispatch is the pool the hooks hand an arriving call or message to, for a test to
	// register a worker in and read back what it was given.
	dispatch *dispatch.Pool

	// messagesPerDay is what one end user may spend, for a suite about the cap to set
	// before it starts the harness. Zero is a cap nothing reaches.
	messagesPerDay int64
	// limiter is the router's daily limit, for a suite to spend a user's day with.
	limiter *quota.Limiter

	// memoryStore is where sessions remember, for a suite about memory to set before it
	// starts the harness. Nil keeps them in memories.
	memoryStore memory.Backend
	// metering is what memory, knowledge and voice cloning record through, as the process
	// writer is in cmd/router.
	metering *routing.Recorder
	// memoryOff gives the router no memory store, as a deployment with no memory provider
	// has, for a control suite to set before it starts the harness.
	memoryOff bool

	// connectors is what connector adapters the router has, for a suite about connectors to
	// set before it starts the harness. Empty has none.
	connectors core.Registry
	// audioFloor is the router's chorus-asr server, for a suite about floor control to set
	// before it starts the harness. Nil is none.
	audioFloor *audiofloor.Client
	// connectorsOff gives the router no connector keyring, transports or limiter, as a deployment with
	// ROUTER_CONNECTORS_ENABLED unset has, for a control suite to set before it starts the
	// harness. The suite's store, resolver and sealer are still built.
	connectorsOff bool
	// ttsVoices resolves the voice of every text-to-speech request, live and recorded, for a
	// suite about voices to set before it starts the harness. Nil passes each one through.
	ttsVoices routing.VoiceResolver
	// ttsConfig is what the text-to-speech routers, live and recorded, route over, for a
	// suite about voices to set before it starts the harness. Empty is routableConfig.
	ttsConfig routing.ModalityConfig
	// proxyCallsPerMinute caps one customer's direct calls to one connector, for a suite about
	// the connection proxy to set before it starts the harness. Zero caps nothing.
	proxyCallsPerMinute int64
	// runsPerApp caps one app's runs in flight, for a suite about runs to set before it starts
	// the harness. Zero caps nothing.
	runsPerApp int64
	// knowledgeLimits is how documents are cut, for a suite about knowledge limits to set
	// before it starts the harness. Zero is ingest.DefaultLimits.
	knowledgeLimits ingest.Limits
	// withKnowledgeURLs and withKnowledgeFiles opt a suite into the asynq-backed background
	// workers for URL crawling and uploaded file ingestion. Suites that do not exercise those
	// endpoints leave them off to avoid spinning up idle Redis polling workers per suite.
	withKnowledgeURLs  bool
	withKnowledgeFiles bool
	// eventSecrets and bridge are the connector events endpoint's secrets and channel
	// bridge, for a suite about connector events to set before it starts the harness. Nil
	// takes no events and drops messages, as a deployment without them does.
	eventSecrets EventSecretLookup
	bridge       ChannelBridge
	// slackApps and operatorApps are what the provider app paths reach Slack with and find
	// the operator's app by, for a suite about provider apps to set before it starts the
	// harness. Nil leaves those paths unconfigured, as a deployment without connectors has.
	slackApps    *slackapps.Client
	operatorApps OperatorAppLookup
	// channelProvider, set by a suite about the channel bridge before it starts the harness,
	// gives the router the real bridge (internal/channelbridge), whose replies dial the address
	// it returns at the time, whatever host a manifest's reply names: the test's own fake
	// provider. Nil leaves bridge as the suite set it. Such a suite has a database of its own
	// (database): the bridge's inbound worker writes every message queued in its database into
	// its own suite's Stream Chat, whoever queued it.
	channelProvider func() string
	// logs, set by a suite before it starts the harness, is where the router logs, as text at
	// debug and up, for a suite about what it warns of. Nil discards them.
	logs io.Writer
	// failing makes the queries that a test names with failQueries fail.
	failing *failingQueries
	// queryHooks are bun hooks a suite sets before it calls SetupSuite, to count queries or run a
	// step before one. SetupSuite adds them before the router's goroutines start, since bun's
	// AddQueryHook appends to a slice that every query reads without a lock.
	queryHooks []bun.QueryHook
	// telnyxPublicKey, set by a suite about Telnyx's call webhook before it starts the
	// harness, is the key Telnyx's requests are checked against. Nil leaves it unconfigured.
	telnyxPublicKey ed25519.PublicKey
	// twilioAuthToken, set by a suite about Twilio's webhooks before it starts the harness, is
	// the Auth Token Twilio's requests are checked against. Empty leaves it unconfigured.
	twilioAuthToken string
	// twilioAccountSID is the Twilio account the router's Twilio numbers are under, for the
	// same suite to set. Empty is a router with none, which answers no Twilio call.
	twilioAccountSID string
	// chatInboundKeys, set by a suite about Stream Chat's delivery endpoint before it starts
	// the harness, are what its deliveries are checked against, on every node. Nil leaves it
	// unconfigured.
	chatInboundKeys []ed25519.PublicKey
	// telnyxConnectionID is the TeXML application the router's Telnyx numbers are on, for the
	// same suite to set. Empty is a router with none, which answers no Telnyx call.
	telnyxConnectionID string
	// episodes is the router's closer, for a suite to sweep the idle thread episodes with.
	episodes *omnichannel.Closer
	// transcripts, set by a suite before it starts the harness, opens each voice session's
	// transcript, as cmd/router's chatlog does. Nil keeps none, as the other suites do.
	transcripts session.TranscriptFactory
	// forwardHTTP, set by a suite about event forwarding before it starts the harness, gives
	// the router an event forwarder (internal/eventforward) whose sends go through it, to the
	// test's own destinations on loopback, which egress refuses; a destination URL on loopback
	// is let through at create, any other is checked by egress. Nil leaves forwarding off, as
	// a deployment without connectors has, and runs no forwarder worker beside the other
	// suites'.
	forwardHTTP *http.Client
	forwarder   *eventforward.Forwarder
	// mcpEventsOn, set by a suite about MCP events before it starts the harness, gives the
	// router an MCP events service (internal/mcpevents) whose callbacks are the suite's own
	// router, reached on loopback over http. Off leaves it absent, as a deployment with
	// connectors off has, and runs no worker beside the other suites'.
	mcpEventsOn bool
	mcpEvents   *mcpevents.Service
	// transports is the connections' outbound clients the router was built with.
	transports *core.Transports
	// resolver is the router's connector resolver over the suite's store and sealer, with
	// connectors' schemes, set by SetupSuite.
	resolver *resolver.Resolver
	// connectorHTTP is what each connection's client sends through, for a suite whose
	// providers listen on loopback, which egress refuses, to set before it starts the harness.
	// Nil is egress's, as in the router.
	connectorHTTP *http.Client
	// approvalWait is how long a connector call held for approval waits, for a suite to set
	// before it starts the harness. Zero is the router's ten minutes.
	approvalWait time.Duration
	// publicURL and dashboardURL are the router's ROUTER_PUBLIC_URL and DASHBOARD_BASE_URL,
	// for a suite about connector consents to set before it starts the harness. Empty leaves
	// them unset, as a deployment that never set them has.
	publicURL    string
	dashboardURL string
	// callbackURL is the router's ROUTER_REGION_PUBLIC_URL, for a suite about telephony vendors'
	// webhooks to set before it starts the harness. Empty leaves it unset.
	callbackURL string

	// imageHTTP is what runs fetch their images with, for a suite whose images are served on
	// loopback. Nil reaches only public hosts.
	imageHTTP *http.Client
	// callbackHTTP is what a finished recording is posted to its callback with, for a suite
	// whose receiver listens on loopback. Nil reaches only public hosts.
	callbackHTTP *http.Client

	// channelAPI is where every channel provider is reached, for a suite about channels to
	// set before it starts the harness. Nil reaches the real WhatsApp, Telnyx and Linq.
	channelAPI *httptest.Server
	// inbound answers what arrives on the app's channels.
	inbound *channels.Service

	// daytona is where the sessions' sandboxes are made, for a suite whose agents run code to
	// set before it starts the harness. Nil makes them on the Daytona the environment names.
	daytona *daytonatest.Server
	// llmInstances, llmFactories, knowledgeRegions and sandboxTargets are a suite about regions'
	// own, set before it starts the harness: model instances laid over reasoningConfig, what
	// registers their factories over the suite's stubs, a knowledge backend for each region
	// beyond us, and the Daytona target of each region's sandboxes. Unset, everything is in us.
	llmInstances []routing.ProviderConfig
	// llmAliases are shortcuts laid over reasoningConfig's, for a suite to set before it starts the harness.
	llmAliases map[string]routing.Alias
	// sttInstances are batch transcription instances added to the recording config.
	sttInstances []routing.ProviderConfig
	// speechToSpeech gives the sessions the suite's speech-to-speech stub, for a suite to set
	// before it starts the harness. Off, a session naming one is refused.
	speechToSpeech bool
	// sessionSearch gives the sessions the suite's search router, so a session offers the search
	// tool, for a suite to set before it starts the harness. Off, no session offers it.
	sessionSearch    bool
	llmFactories     func(*llmrouter.Registry)
	knowledgeRegions map[string]knowledge.Backend
	sandboxTargets   map[string]string
	// sandbox is what an app with no approved use case may do, for a suite about the
	// sandbox to set before it starts the harness. The zero value is off.
	sandbox dlc.Sandbox
	// registrar is who registers 10DLC campaigns, for a suite about registration to set
	// before it starts the harness. Nil makes Stream's approval final.
	registrar dlc.Registrar
	// gate is what every text and call passes.
	gate *dlc.Gate
	// phoneRecorder is what texts, call minutes, numbers and 10DLC fees record through, priced
	// from the vendor list as a router's first start prices them.
	phoneRecorder *routing.Recorder
	// phoneNow, set by a suite before it starts the harness, is the clock the phone service
	// times call legs and months by. Nil is the wall clock.
	phoneNow func() time.Time
	// phoneVendors is the vendors the phone service opens, for a suite to set before it starts
	// the harness. Nil is every vendor the router knows, with no credentials.
	phoneVendors *phone.Registry
	// phoneOnChat has the phone service place calls in the suite's Stream app, the chattest,
	// for a suite to set before it starts the harness. Off, it has no Stream to place them in.
	phoneOnChat bool
	// sessionTelephony gives the suite's sessions the phone service, as cmd/router does, for a
	// suite to set before it starts the harness. Off, a session with a number cannot open.
	sessionTelephony bool
	// detachedGrace is how long the suite's persistent text sessions outlive their last watcher,
	// for a suite to set before it starts the harness. Zero is the session manager's default.
	detachedGrace time.Duration
	// registrar10DLC is the router's 10DLC service, for a suite to poll and bill with.
	registrar10DLC *dlc.Service
	// manageOff builds the router with no management keys, as a deployment that never set
	// ROUTER_AUTH_MANAGE_KEYS has, for a suite about that to set before it starts the harness.
	manageOff bool
	// manageKeySet overrides the default suite management keyset when non-empty.
	manageKeySet string
	// pricedFromDatabase seeds the price list from the embedded vendor list, as a router's
	// first start does, and prices the LLM router's rows and the API from it, read every
	// priceReload, for a suite about the price list to set before it starts the harness.
	// prices is that list.
	pricedFromDatabase bool
	prices             *pricing.Active

	utils testUtils
	data  testData
}

// testDatabase is the suites' own database, whatever a local router is pointed at. These
// tests write apps, sessions and change rows by the hundred, and a running router reading
// the same tables is a router answering with a test's data.
func testDatabase(t *testing.T, dsn string) string {
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	name := strings.TrimPrefix(parsed.Path, "/")
	if strings.HasSuffix(name, "_test") {
		return dsn
	}
	parsed.Path = "/" + name + "_test"
	own := parsed.String()

	parsed.Path = "/postgres"
	admin := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(parsed.String())))
	defer admin.Close() //nolint:errcheck // the error on the way out says nothing
	_, err = admin.ExecContext(context.Background(), `CREATE DATABASE "`+name+`_test"`)
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		require.NoError(t, err)
	}
	return own
}

// testApp is an app with an organization and an HS256 API key to call it with.
type testApp struct {
	organization store.Organization
	app          store.App
	key          string
	secret       string
}

func (s *RouterSuite) SetupSuite() {
	dsn, redisAddr := os.Getenv("ROUTER_POSTGRES_DSN"), os.Getenv("ROUTER_REDIS_ADDR")
	if dsn == "" || redisAddr == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN and ROUTER_REDIS_ADDR must be set")
	}
	s.forgetPhoneVendors()
	s.library = voices.NewCatalogue()
	if s.knowledgeLimits == (ingest.Limits{}) {
		s.knowledgeLimits = ingest.DefaultLimits
	}
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler)
	if s.logs != nil {
		logger = slog.New(NewLogHandler(slog.NewTextHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: store.RedactLogAttr})))
	}

	// A shard database and Redis run the suite as a hosted shard runs: the shared rows in one
	// place and the calls, sessions and requests in another.
	baseDSN := testDatabase(s.T(), dsn)
	options := store.Options{
		DSN:          baseDSN,
		Redis:        store.Redis{Address: redisAddr},
		ShardRedis:   store.Redis{Address: os.Getenv("ROUTER_REDIS_SHARD_ADDR")},
		MaxOpenConns: suiteConnections,
		MaxLockConns: 4,
	}
	if s.channelProvider != nil && s.database == "" {
		s.T().Fatal("a suite with the real channel bridge needs a database of its own: its inbound worker takes every queued message there")
	}
	if s.database != "" {
		freshDSN, err := storetest.FreshDatabase(ctx, baseDSN, s.database)
		s.Require().NoError(err)
		options.DSN = freshDSN
		forgetFixtures(s.database)
	}
	if shardDSN := os.Getenv("ROUTER_POSTGRES_SHARD_DSN"); shardDSN != "" {
		options.ShardDSN = testDatabase(s.T(), shardDSN)
	}
	options.Shard = s.shard
	s.storeOptions = options
	pgStore, err := store.OpenShards(options)
	s.Require().NoError(err)
	if s.database == "" {
		s.Require().NoError(migrate(ctx, pgStore, options.DSN))
	}
	s.store = pgStore
	s.failing = &failingQueries{}
	s.failing.hook(pgStore)
	for _, hook := range s.queryHooks {
		pgStore.GlobalDB().AddQueryHook(hook)
	}
	s.T().Cleanup(func() { s.Require().NoError(pgStore.Close()) })
	s.otherStore = pgStore
	if s.otherShard != s.shard {
		otherOptions := options
		otherOptions.Shard = s.otherShard
		if s.otherShardApart {
			suiteTag := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(s.T().Name(), "Test"), "Suite"))
			otherDSN, err := storetest.MigratedShardDatabase(ctx, baseDSN, "other_"+suiteTag)
			s.Require().NoError(err)
			otherOptions.ShardDSN = otherDSN
		}
		s.otherStore, err = store.OpenShards(otherOptions)
		s.Require().NoError(err)
		// The other node's reads fail as the suite's own do.
		s.failing.hook(s.otherStore)
		s.T().Cleanup(func() { s.Require().NoError(s.otherStore.Close()) })
		if s.otherShardApart {
			s.Require().NoError(migrate(ctx, s.otherStore, otherOptions.ShardDSN))
		}
	}
	// Registered before everything that records, so it runs once all of it has closed and
	// written what it held.
	s.T().Cleanup(s.assertEveryRowNamesAKey)
	queueFull := usageLostQueueFull(s)
	s.T().Cleanup(func() {
		s.Zero(usageLostQueueFull(s)-queueFull, "usage rows were lost to a full writer queue "+
			"(suiteQueueSize) while this suite ran, by it or by a suite beside it")
	})
	if s.database != "" {
		// Only a suite's own database is emptied, never the shared one. A run killed by
		// -timeout skips its cleanups, and the database outlives it. A queued inbound row it
		// left is claimed once its lease lapses, before SetupTest has made the channel fakes.
		_, err := pgStore.GlobalDB().NewDelete().Model((*store.ScheduledTask)(nil)).Where("true").Exec(ctx)
		s.Require().NoError(err)
		_, err = pgStore.GlobalDB().NewDelete().Model((*store.ChannelInbound)(nil)).Where("true").Exec(ctx)
		s.Require().NoError(err)
	}

	s.redisAddr, s.shardRedisAddr = redisAddr, cmp.Or(os.Getenv("ROUTER_REDIS_SHARD_ADDR"), redisAddr)
	liveClient, err := redisready.Retry(redisAddr, func() (*live.Client, error) {
		return live.New(live.Options{Address: redisAddr, Shard: live.Shard{Address: os.Getenv("ROUTER_REDIS_SHARD_ADDR")}})
	})
	s.Require().NoError(err)
	s.live = liveClient
	s.T().Cleanup(liveClient.Close)

	s.sealer, err = auth.NewSealer(suiteKEK)
	s.Require().NoError(err)
	s.data = testData{suite: s}

	s.chat = chattest.NewServer(s.T())
	s.apps = &suiteApps{own: map[string]streamapp.Identity{}, readOnly: map[string]bool{}, waiting: map[string]bool{}, nowhere: map[string]bool{}, keyless: map[string]bool{}, deployment: streamapp.NewDeployment(streamapp.DeploymentOptions{
		APIKey: suiteStreamKey, Secret: suiteStreamSecret, BaseURL: s.chat.URL, App: suiteStreamApp,
	})}
	s.stream = streamapp.NewClients(s.apps, streamapp.ClientsOptions{})
	if s.deploymentKnown {
		s.stream = streamapp.NewClients(knownApps{s.apps}, streamapp.ClientsOptions{})
	}
	if s.appMode {
		mint, err := streamapp.NewMint(s.gatewayMint().URL, suiteMintBearer)
		s.Require().NoError(err)
		forwarded, err := streamapp.NewForwarded(streamapp.ForwardedOptions{
			Store: pgStore, Sealer: s.sealer, Mint: mint, BaseURL: s.chat.URL, Logger: logger,
		})
		s.Require().NoError(err)
		stored, err := streamapp.NewStored(streamapp.StoredOptions{
			Store: pgStore, Deployment: s.apps.deployment, FallbackToDeployment: !s.appRefuses, Forwarded: forwarded, Logger: logger,
		})
		s.Require().NoError(err)
		s.stream = streamapp.NewClients(stored, streamapp.ClientsOptions{})
	}
	s.store.SetStreamPins(store.StreamPins{Deployment: s.apps.deployment.App, For: s.stream.Pin, Knowable: s.stream.DeploymentAppKnowable})
	// As openStore (cmd/router) sets it.
	s.store.SetConfigRule(ImportRule())
	s.configs = pgStore
	s.relayPrefix = uuid.NewString()

	if s.pricedFromDatabase {
		s.prices = s.databasePrices(logger)
	}
	s.metering = s.meteringRecorder(logger)
	policies := s.policies(logger)
	s.limiter = s.quota(liveClient, policies, logger)
	// Before the routers, whose custom models open keys under the apps' data keys.
	if s.dataKeys != nil {
		options := appkeystest.Options()
		options.Seal = s.sealDataKeys
		s.appKeys, err = appkeys.New(pgStore, s.dataKeys, options)
		s.Require().NoError(err)
	}
	streams := s.routers(s.limiter, policies, logger)
	// Built before it is served on, because a node says where it is before it has
	// anything to say it is running.
	listener := s.unstartedNode()
	directory := s.nodeDirectory(listener, s.shard, logger)
	// Before the sessions, whose dispatcher shares the transports with the validate
	// endpoint, as cmd/router builds them.
	dataKeys := s.appKeys
	credentials, err := pgsealed.New(pgStore, s.sealer, pgsealed.WithDataKeys(dataKeys))
	s.Require().NoError(err)
	s.resolver, err = resolver.New(resolver.Config{Store: pgStore, Credentials: credentials, Schemes: s.connectors.Schemes})
	s.Require().NoError(err)
	transports, err := core.NewTransports(core.TransportsConfig{Resolver: s.resolver, Timeout: suiteConnectorTimeout,
		NewClient: loopbackClients(s.connectorHTTP)})
	s.Require().NoError(err)
	s.transports = transports
	// Every text, call and number asks the same admission as a model, as in cmd/router.
	s.gate = dlc.NewGate(pgStore, liveClient.Redis(), s.sandbox, logger).Charging(policies).Limiting(s.limitsMode)
	s.phoneRecorder = s.telephonyRecorder(logger)
	s.permissions = permission.NewChecker(config.Permissions{Mode: cmp.Or(s.permissionsMode, config.PermissionsEnforce)}, logger)
	sessions := s.sessionManager(streams, directory, session.Connectors{Registry: s.connectors, Transports: transports,
		Consents: ConnectorConsents(pgStore, s.connectors, s.sealer, dataKeys, s.publicURL), ApprovalWait: s.approvalWait}, policies, logger)
	s.inbound = s.channels(sessions, logger)
	s.dispatch = dispatch.NewPool()
	var everyWorker *node.Workers
	if s.reachesWorkers {
		everyWorker = s.deploymentWorkers(s.dispatch, directory, s.workBus(logger))
	}
	s.streams = streams
	s.modalities = map[routing.Modality]routing.Inspector{
		routing.LLM:           streams.LLM,
		routing.STT:           streams.STT,
		routing.TTS:           streams.TTS,
		routing.STS:           streams.STS,
		routing.Search:        streams.Search,
		routing.DecisionModel: streams.DecisionModel,
		routing.Image:         streams.Image,
		routing.Detection:     streams.Detection,
		routing.OCR:           streams.OCR,
	}

	if s.forwardHTTP != nil {
		s.forwarder, err = eventforward.New(eventforward.Options{
			Store: pgStore, Secrets: s.sealer, DataKeys: s.appKeys, HTTP: s.forwardHTTP, PublicURL: loopbackOrPublic, Logger: logger,
			// A forward sent again waits milliseconds here, not the production seconds.
			Retries: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}, Poll: 10 * time.Millisecond,
		})
		s.Require().NoError(err)
		s.forwarder.Start()
		s.T().Cleanup(s.forwarder.Close)
	}
	// After the forwarder, which the bridge hands the deliveries of the messages it gives up,
	// as cmd/router builds them.
	if s.channelProvider != nil {
		bridge := s.channelBridge(logger)
		s.bridge = bridge
		// As cmd/router hands it the sessions, which send a WhatsApp thread's templates through it.
		sessions.SetWhatsAppTemplates(bridge)
	}

	if s.mcpEventsOn {
		s.mcpEvents, err = mcpevents.New(mcpevents.Options{
			Store: pgStore, Sessions: sessions, Registry: s.connectors, Transports: transports, Secrets: s.sealer,
			DataKeys: dataKeys, PublicURL: "http://" + listener.Listener.Addr().String(), Logger: logger,
			// A second, not the production minute, so a test's look by this worker comes and
			// saves within its window, and is longer than an attempt against the fake.
			Lease: time.Second,
		})
		s.Require().NoError(err)
		s.mcpEvents.Start()
		s.T().Cleanup(s.mcpEvents.Close)
	}

	// The closer cmd/router builds wherever there is a store and an LLM router, which the call
	// hook ends a call's episodes with. Its idle sweeper is not started: cmd/router starts it
	// only with connectors on or a config with episode_cards (startEpisodeSweeper).
	episodes, err := omnichannel.NewCloser(omnichannel.CloserOptions{
		Store: pgStore, Stream: s.stream, LLM: streams.LLM, IdleAfter: time.Hour, Logger: logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(episodes.Close)
	s.episodes = episodes

	// cmd/router passes no connector keyring with connectors off (main.go, connectorSecrets).
	connectorSecrets := s.sealer
	// cmd/router builds no transports and no limiter with connectors off either
	// (newConnectorTransports, newConnectorLimiter).
	serverTransports, connectorLimiter := transports, core.NewLimiter(liveClient.Redis(), nil)
	if s.connectorsOff {
		connectorSecrets, serverTransports, connectorLimiter = nil, nil, nil
	}
	var manageKeys auth.KeySet
	if !s.manageOff {
		raw := s.manageKeySet
		if raw == "" {
			raw = suiteManageKeyID + ":" + suiteManageKey + "," + suitePreviousManageKeyID + ":" + suitePreviousManageKey
		}
		manageKeys, err = auth.ParseKeySet(raw)
		s.Require().NoError(err)
	}
	// Every suite keeps an activity record, as cmd/router does, written often enough for a test
	// to wait for. Closed before the store and after the server, so it writes what it held.
	s.activity, err = activity.New(activity.Options{Store: pgStore, Interval: suiteActivityInterval, Logger: logger})
	s.Require().NoError(err)
	s.activity.Start()
	s.T().Cleanup(s.activity.Close)
	knowledgeBase := s.knowledgeWriter(policies)
	var knowledgeURLs *urls.Service
	if s.withKnowledgeURLs {
		knowledgeURLs = s.pages(redisAddr, policies)
	}
	var knowledgeFiles *files.Service
	if s.withKnowledgeFiles {
		knowledgeFiles = s.knowledgeFiles(redisAddr, knowledgeBase, streams.OCR)
	}
	server := s.newNode(s.shard, logger, Options{
		Routers:         s.modalities,
		Pricer:          s.serverPricer(logger),
		Prices:          s.prices,
		Streams:         streams,
		Directory:       directory,
		Sessions:        sessions,
		Store:           pgStore,
		Activity:        s.activity,
		Live:            liveClient,
		Auth:            s.authenticator(),
		AuthMode:        s.authMode(),
		SigningKeys:     s.proxyKeys(),
		Permissions:     s.permissions,
		ShardRouting:    s.shardRouting,
		Shards:          s.shards,
		Phone:           s.telephony(logger),
		Simulations:     s.simulations(sessions, streams, logger),
		Channels:        s.inbound,
		DLC:             s.registrations(listener, logger),
		Gate:            s.gate,
		ManageKeys:      manageKeys,
		Secrets:         s.sealer,
		Knowledge:       knowledgeBase,
		KnowledgeLimits: s.knowledgeLimits,
		KnowledgeURLs:   knowledgeURLs,
		KnowledgeFiles:  knowledgeFiles,
		Voices:          s.voiceService(policies),
		VoiceLibrary:    s.library,
		Dispatch:        s.dispatch,
		Workers:         everyWorker,
		Policies:        policies,
		Documents:       s.documentReader(),
		Connectors:      s.connectors,
		// Connector consents and credentials seal under the suite's key.
		ConnectorSecrets:   connectorSecrets,
		ConnectorDataKeys:  dataKeys,
		PublicURL:          s.publicURL,
		CallbackURL:        s.callbackURL,
		DashboardURL:       s.dashboardURL,
		Quota:              s.limiter,
		DataRetention:      time.Hour,
		Stream:             s.stream,
		HookSecret:         suiteStreamSecret,
		TelnyxPublicKey:    s.telnyxPublicKey,
		TwilioAuthToken:    s.twilioAuthToken,
		TwilioAccountSID:   s.twilioAccountSID,
		ChatInboundKeys:    s.chatInboundKeys,
		TelnyxConnectionID: s.telnyxConnectionID,
		AudioFloor:         s.audioFloor,
		Release:            s.release,
		Logger:             logger,
		// The connector events endpoint revokes through the suite's resolver.
		ConnectorResolver:     s.resolver,
		ConnectorTransports:   serverTransports,
		ConnectorLimiter:      connectorLimiter,
		ProxyCallsPerMinute:   s.proxyCallsPerMinute,
		RunsPerApp:            s.runsPerApp,
		ImageHTTP:             s.imageHTTP,
		CallbackHTTP:          s.callbackHTTP,
		ConnectorEventSecrets: s.eventSecrets,
		ChannelBridge:         s.bridge,
		EventForwarder:        s.forwarder,
		MCPEvents:             s.mcpEvents,
		Episodes:              episodes,
		SlackApps:             s.slackApps,
		OperatorProviderApps:  s.operatorApps,
		PrivateModelEndpoints: s.privateModels,
	})
	if s.usageReportTimeout > 0 {
		server.usageReportTimeout = s.usageReportTimeout
	}
	listener.Config.Handler = server.Handler()
	listener.Start()
	s.server = listener
	s.router = server
	s.T().Cleanup(s.server.Close)
	// After the server, which answers what the worker writes, as cmd/router starts it.
	if bridge, built := s.bridge.(*channelbridge.Bridge); built {
		bridge.Start(context.Background(), s.answerQueued)
	}
	// No campaign dialer, unlike cmd/router: suites share a database, and one suite's dialer
	// would ring every other suite's running campaigns. A suite that dials builds its own over
	// a database of its own (AdmissionSuite.dialer).
}

// answerQueued is the hand-off cmd/router gives the inbound worker (Server.AnswerQueued). It
// waits while the test holds hand-offs (holdHandOffs) and counts the hand-offs and the turns
// they hand over, which each test waits for at its end (useApp): a reply that leaves later goes
// to the next test's provider (channelProvider).
func (s *RouterSuite) answerQueued(ctx context.Context, thread store.ChannelThread, written channelbridge.Written) (func(), error) {
	s.handedOver.Add(1)
	if held := s.handOffs.Load(); held != nil {
		select {
		case <-*held:
		case <-ctx.Done():
			s.handedOver.Add(-1)
			return nil, ctx.Err()
		}
	}
	turn, err := s.router.AnswerQueued(ctx, thread, written)
	if turn == nil {
		s.handedOver.Add(-1)
		return nil, err
	}
	return func() {
		defer s.handedOver.Add(-1)
		turn()
	}, nil
}

// holdHandOffs holds the inbound worker's hand-offs to the agent until release, at the latest
// at the test's end, for a test that opens a session on a thread channel before the agent is
// handed its first message.
func (s *RouterSuite) holdHandOffs() (release func()) {
	held := make(chan struct{})
	s.handOffs.Store(&held)
	var once sync.Once
	release = func() {
		once.Do(func() {
			s.handOffs.Store(nil)
			close(held)
		})
	}
	s.T().Cleanup(release)
	return release
}

// turnsEnded waits until the inbound worker is done with the test's messages and no hand-off
// of it, turn it handed over, reply not yet written to Stream (conversation.Service.Writing),
// or reply the bridge sends runs: a reply that leaves later dials the next test's provider
// (channelProvider) while its SetupTest replaces it. They are read in the order a reply passes
// them, so one between two of them is still seen.
func (s *RouterSuite) turnsEnded() {
	bridge, built := s.bridge.(*channelbridge.Bridge)
	if !built {
		return
	}
	s.Eventually(func() bool {
		return s.inboundRows(store.ChannelInboundQueued) == 0 && s.handedOver.Load() == 0 && !s.conversations.Writing() &&
			bridge.Replying() == 0
	}, settleFor, 10*time.Millisecond, "the inbound worker, a turn it handed over or a reply still runs")
}

// Never is testify's Never with its condition run on the test's goroutine. testify runs each
// check on a goroutine of its own and returns at the deadline without waiting for the last
// one, which then reads the suite's fakes while the next test's SetupTest replaces them.
func (s *RouterSuite) Never(condition func() bool, waitFor, tick time.Duration, msgAndArgs ...any) bool {
	s.T().Helper()
	deadline := time.Now().Add(waitFor)
	for {
		if condition() {
			return s.Fail("Condition satisfied", msgAndArgs...)
		}
		if !time.Now().Before(deadline) {
			return true
		}
		time.Sleep(tick)
	}
}

// channelBridge is the router's channel bridge over the suite's store, Stream Chat and
// resolver, whose replies leave through core.Transports, as cmd/router builds it, with a
// client that dials channelProvider instead of the egress client, which refuses loopback. Its
// worker starts once the server is built.
func (s *RouterSuite) channelBridge(logger *slog.Logger) *channelbridge.Bridge {
	bridge, err := channelbridge.New(s.channelBridgeOptions(logger))
	s.Require().NoError(err)
	s.T().Cleanup(bridge.Close)
	// As cmd/router hands it the finished replies of the conversations on thread channels.
	s.conversations.OnFinishedReply(bridge.Reply)
	return bridge
}

// writtenByTheInboundWorker requires a thread channel's one person's message to be the one its
// inbound worker wrote from the queue: its row is done, and the message has the id the worker
// gives it, the channel's and the provider's for the message (channelbridge.inboundMessageID).
func (s *RouterSuite) writtenByTheInboundWorker(channel string) {
	var providerID string
	s.Require().Eventually(func() bool {
		return s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT provider_message_id FROM channel_thread_inbound WHERE channel_id = ? AND state = 'done'", channel).Scan(&providerID) == nil
	}, settleFor, 10*time.Millisecond, "no written row of %s", channel)
	stored := s.bridged(channel)
	s.Require().Len(stored, 1)
	sum := sha256.Sum256([]byte(providerID))
	s.Contains([]string{channel + "-" + providerID, channel + "=" + hex.EncodeToString(sum[:])}, stored[0]["id"])
}

// bridged are the people's messages the channel bridge wrote into a thread channel
// (channelbridge.BridgedField), in order: the agent's replies beside them are not.
func (s *RouterSuite) bridged(channel string) []map[string]any {
	var written []map[string]any
	for _, message := range s.chat.Stored(channel) {
		if custom, _ := message["custom"].(map[string]any); custom[channelbridge.BridgedField] == true {
			written = append(written, message)
		}
	}
	return written
}

// personal are a channel's stored messages but the system messages the bridge announces a
// thread's state with (channelbridge notice.go): what people and the agent wrote.
func (s *RouterSuite) personal(channel string) []map[string]any {
	var written []map[string]any
	for _, message := range s.chat.Stored(channel) {
		if message["type"] != "system" {
			written = append(written, message)
		}
	}
	return written
}

// settled waits until the inbound worker is done with every message the test's customer
// queued: none of its rows is queued any more. Deliver queues a message before it answers, so
// what the worker records when it admits one (opt-outs, a chat's person and members) can be
// read once it returns, and what it held back is held back for good.
func (s *RouterSuite) settled() {
	s.Require().Eventually(func() bool { return s.inboundRows(store.ChannelInboundQueued) == 0 }, settleFor, 10*time.Millisecond,
		"the inbound worker left messages queued")
}

// inboundRows is how many of the test customer's queued inbound messages are in state.
func (s *RouterSuite) inboundRows(state string) int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM channel_thread_inbound WHERE customer_id = ? AND state = ?", s.customerID(), state).Scan(&count))
	return count
}

// failedOnce waits until the first attempt of one of the test customer's queued inbound messages
// failed, for a test that broke the store to mend it before the row is given up.
func (s *RouterSuite) failedOnce() {
	s.Require().Eventually(func() bool {
		var count int
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT count(*) FROM channel_thread_inbound WHERE customer_id = ? AND state = 'queued' AND attempts > 0", s.customerID()).Scan(&count))
		return count > 0
	}, settleFor, 5*time.Millisecond, "no attempt failed")
}

// requireOwnDatabase refuses DDL in the database suites share. DDL on a table waits for every
// lock on it, a row lock another suite holds included, and every query of every suite on that
// table then queues behind it until lock_timeout (3s) cancels it.
func (s *RouterSuite) requireOwnDatabase() {
	s.Require().NotEmpty(s.database, "DDL runs only in a suite with a database of its own: set database")
}

// trigger runs body before each op on table for a row where when holds, until the test ends or
// drop. The table is in the suite's own database (database), and when names the test's
// customer, so no other test's rows meet it.
func (s *RouterSuite) trigger(name, table, op, when, body string) (drop func()) {
	s.requireOwnDatabase()
	db := s.store.GlobalDB()
	_, err := db.ExecContext(context.Background(), "CREATE OR REPLACE FUNCTION "+name+"() RETURNS trigger AS $$ BEGIN IF "+when+" THEN "+body+
		" END IF; RETURN COALESCE(NEW, OLD); END $$ LANGUAGE plpgsql")
	s.Require().NoError(err)
	_, err = db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS "+name+" ON "+table)
	s.Require().NoError(err)
	_, err = db.ExecContext(context.Background(), "CREATE TRIGGER "+name+" BEFORE "+op+" ON "+table+" FOR EACH ROW EXECUTE FUNCTION "+name+"()")
	s.Require().NoError(err)
	var once sync.Once
	drop = func() {
		once.Do(func() {
			_, err := db.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS "+name+" ON "+table)
			s.Require().NoError(err)
			_, err = db.ExecContext(context.Background(), "DROP FUNCTION IF EXISTS "+name+"()")
			s.Require().NoError(err)
		})
	}
	s.T().Cleanup(drop)
	return drop
}

// failQueries makes each query that contains value fail, until the test ends.
func (s *RouterSuite) failQueries(value string) {
	s.failFirstQueries(value, math.MaxInt64)
}

// failFirstQueries makes the first n queries that contain value fail, and the ones after them
// pass, until the test ends.
func (s *RouterSuite) failFirstQueries(value string, n int64) {
	s.failQueriesAfter(value, 0, n)
}

// failQueriesAfter lets the first skip queries that contain value pass, makes the n after them
// fail, and lets the rest pass, until the test ends. It reaches a read that runs the same query
// as the reads before it.
func (s *RouterSuite) failQueriesAfter(value string, skip, n int64) {
	s.failing.skip.Store(skip)
	s.failing.left.Store(n)
	s.failing.value.Store(&value)
	s.T().Cleanup(func() { s.failing.value.Store(nil) })
}

// hangUpOnQuery has the caller hang up, by calling hangUp, when the first query that contains
// value runs, until the test ends. hangUp cancels the context the caller's request was made with.
func (s *RouterSuite) hangUpOnQuery(value string, hangUp context.CancelFunc) {
	s.failing.hangUp.Store(&hangUp)
	s.T().Cleanup(func() { s.failing.hangUp.Store(nil) })
	s.failFirstQueries(value, 1)
}

// hangUpAfterQuery has the caller hang up, by calling hangUp, once the first query that contains value has run,
// until the test ends.
func (s *RouterSuite) hangUpAfterQuery(value string, hangUp context.CancelFunc) {
	s.failing.afterValue.Store(&value)
	s.failing.afterHangUp.Store(&hangUp)
	s.T().Cleanup(func() { s.failing.afterValue.Store(nil) })
}

// failingQueries makes each query that contains a value fail, while it has failures left. The
// query stops before Postgres gets it, with the same error as when the database does not answer
// in time, or, with hangUp set, as when the caller hangs up.
type failingQueries struct {
	value  atomic.Pointer[string]
	skip   atomic.Int64
	left   atomic.Int64
	hangUp atomic.Pointer[context.CancelFunc]
	// afterValue and afterHangUp have the caller hang up once the first query that contains afterValue has run.
	afterValue  atomic.Pointer[string]
	afterHangUp atomic.Pointer[context.CancelFunc]
}

func (f *failingQueries) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	value := f.value.Load()
	if value == nil || !strings.Contains(event.Query, *value) || f.skip.Add(-1) >= 0 || f.left.Add(-1) < 0 {
		return ctx
	}
	if hangUp := f.hangUp.Load(); hangUp != nil {
		(*hangUp)()
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Time{})
	cancel()
	return expired
}

func (f *failingQueries) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	value := f.afterValue.Load()
	if value == nil || !strings.Contains(event.Query, *value) {
		return
	}
	if hangUp := f.afterHangUp.Swap(nil); hangUp != nil {
		(*hangUp)()
	}
}

// hook makes the queries of each of pgStore's databases fail as f says.
func (f *failingQueries) hook(pgStore *store.Store) {
	pgStore.GlobalDB().AddQueryHook(f)
	if pgStore.Sharded() {
		pgStore.ShardDB().AddQueryHook(f)
	}
}

// channelBridgeOptions are the options channelBridge builds the bridge with, for a test to
// build another router's bridge.
func (s *RouterSuite) channelBridgeOptions(logger *slog.Logger) channelbridge.Options {
	transports, err := core.NewTransports(core.TransportsConfig{
		Resolver: s.resolver,
		NewClient: func(timeout time.Duration, wrap func(http.RoundTripper) http.RoundTripper) *http.Client {
			base := &http.Transport{
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, s.channelProvider())
				},
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test's own fake provider
			}
			return &http.Client{Timeout: timeout, Transport: wrap(base)}
		},
	})
	s.Require().NoError(err)
	options := channelbridge.Options{
		Store: s.store, Stream: s.stream, Schemes: s.connectors.Schemes, Transports: transports, Resolver: s.resolver,
		Gate: s.gate, Logger: logger, ChatBridge: true,
		// A reply sent again waits milliseconds here, not the production seconds; so does a
		// queued inbound message written again, but for the last wait: a test that breaks the
		// store and mends it once an attempt failed has half a second before the row is given up.
		RetryBackoff:   []time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
		InboundRetries: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 500 * time.Millisecond},
		InboundPoll:    10 * time.Millisecond,
		// A photo whose download stalls is cut in 2 s, not the production 10 s, well inside
		// the settleFor a test waits for its caption's answer.
		DownloadTimeout: 2 * time.Second,
		// The confirmations of a delivery wait for a Graph that does not answer for this long, not the production 20 s.
		ConfirmTimeout: confirmTimeout,
	}
	if s.forwarder != nil {
		options.Unhandled = s.forwarder.Unhandled()
	}
	return options
}

// channels answers deliveries against channelAPI, whatever host a provider's API is at, so a
// test's reply is sent to the suite's own server rather than to Meta.
func (s *RouterSuite) channels(sessions *session.Manager, logger *slog.Logger) *channels.Service {
	inbound, err := channels.New(channels.Options{
		Store:     s.store,
		Sessions:  sessions,
		Secrets:   s.sealer,
		DataKeys:  s.appKeys,
		Transport: redirected(s.channelAPI),
		Gate:      s.gate,
		Recorder:  s.phoneRecorder,
		Logger:    logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(inbound.Close)
	return inbound
}

// sealChannelSecrets seals a line's credentials as connecting a line does on a router without data
// keys: under the router's key, bound to the customer.
func (s *RouterSuite) sealChannelSecrets(customerID string, secrets channels.Secrets) ([]byte, error) {
	account := store.ChannelAccount{CustomerID: customerID}
	err := channels.Seal(context.Background(), s.sealer, nil, &account, secrets)
	return account.SecretsSealed, err
}

// registrations reviews use cases and registers them with the suite's registrar, which
// reports back to the suite's own router.
func (s *RouterSuite) registrations(listener *httptest.Server, logger *slog.Logger) *dlc.Service {
	service, err := dlc.NewService(dlc.Options{
		Store: s.store, Registrar: s.registrar, PublicURL: "http://" + listener.Listener.Addr().String(),
		Recorder: s.phoneRecorder, Booker: s.gate, Logger: logger,
	})
	s.Require().NoError(err)
	s.registrar10DLC = service
	return service
}

// telephonyRecorder records telephony through a writer of its own, priced at the vendor list's
// rates, and writes what it holds when the suite ends.
func (s *RouterSuite) telephonyRecorder(logger *slog.Logger) *routing.Recorder {
	list, err := pricing.NewList("vendor", pricing.AllAtCost(prices.Vendor().Entries), logger)
	s.Require().NoError(err)
	return routing.NewRecorderOn(routing.Phone, s.routerWriter(s.store, s.live, nil, logger), list, logger)
}

// vendorPriced is what used of a phone item costs at the vendor list's rates, as
// telephonyRecorder prices it, read from vendor.json so a price change there leaves the tests
// passing. The test names the item, so a row recorded under the wrong one fails.
func (s *RouterSuite) vendorPriced(provider, model string, attributes map[string]string, used pricing.Quantities) int64 {
	list, err := pricing.NewList("vendor", pricing.AllAtCost(prices.Vendor().Entries), slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	item := pricing.Item{Modality: string(routing.Phone), Provider: provider, Model: model, Region: pricing.DefaultRegion, Attributes: attributes}
	return pricingtest.Micros(s.T(), list, item, used)
}

// redirected dials one server whatever host is asked for, or nothing when there is none.
func redirected(to *httptest.Server) *http.Client {
	if to == nil {
		return &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("tests reach no real provider")
			},
		}}
	}
	address := to.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the suite's own server
	}}
}

// speaking is the stub voice the router started last, the one a test's newest socket speaks
// in.
func (s *RouterSuite) speaking() *recordingTTS {
	s.speechMu.Lock()
	defer s.speechMu.Unlock()
	return s.newestVoice
}

// ears is the stub transcriber the router started last, the one a test's newest socket
// hears through.
func (s *RouterSuite) ears() *quietSTT {
	s.speechMu.Lock()
	defer s.speechMu.Unlock()
	return s.newestEars
}

// callerSays has somebody speak on the call the router joined last. A reply to nobody yet
// heard is offered no tools, so a test whose model calls one has the caller speak.
func (s *RouterSuite) callerSays(text string) {
	before := s.ears()
	s.speechMu.Lock()
	edge := s.newestEdge
	s.speechMu.Unlock()
	caller := stt.Participant{ID: "caller", UserID: "caller"}
	edge.inbound <- agent.InboundAudio{Participant: caller, Audio: audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}}
	s.Require().Eventually(func() bool { return s.ears() != before }, settleFor, 5*time.Millisecond, "the call never began listening")
	s.ears().emitter.Send(stt.Transcript{Participant: caller, Mode: stt.ModeFinal, Text: text, Language: "en", Confidence: 1})
}

func (s *RouterSuite) spoke(voice *recordingTTS) {
	s.speechMu.Lock()
	defer s.speechMu.Unlock()
	s.newestVoice = voice
}

func (s *RouterSuite) heard(ears *quietSTT) {
	s.speechMu.Lock()
	s.newestEars = ears
	opening := s.hearingOpens
	s.speechMu.Unlock()
	if opening != nil {
		opening()
	}
}

// routers builds every modality against stubs that answer in process. What a real vendor
// makes of real audio is that provider package's own suite; what is under test here is the
// HTTP surface in front of it.
func (s *RouterSuite) routers(limiter *quota.Limiter, gate routing.Gate, logger *slog.Logger) *Streams {
	hearing := sttrouter.NewRegistry()
	hearing.Register("stub", func(routing.Spec) (stt.STT, error) {
		return &quietSTT{emitter: stt.NewEmitter(64), started: s.heard}, nil
	})
	hearing.Register("refusing", func(routing.Spec) (stt.STT, error) {
		return &refusingSTT{emitter: stt.NewEmitter(64)}, nil
	})
	hearing.Register("echoing", func(routing.Spec) (stt.STT, error) {
		return &echoingSTT{emitter: stt.NewEmitter(64)}, nil
	})
	hearing.Register("batch", func(routing.Spec) (stt.STT, error) { return batchOnlySTT{}, nil })
	// A live model whose vendor is down: its socket fails to open the way batchOnlySTT's does.
	hearing.Register("down", func(routing.Spec) (stt.STT, error) { return batchOnlySTT{}, nil })
	hearing.Register("unconfigured", func(routing.Spec) (stt.STT, error) {
		s.unconfiguredBuilds.Add(1)
		return nil, errUnconfigured
	})
	// Reached by name only: no shortcut asks for Latin.
	heard := routableConfig()
	// A title is what makes a shortcut a listed route (speech_recorders_test.go reads the list).
	heard.Aliases["en-low-latency"] = routing.Alias{Title: "Low latency", Languages: []string{"en"}, RequireRealtime: true}
	heard.Providers = append(heard.Providers, routing.ProviderConfig{
		Provider: "refusing", Model: refusingModel, Languages: []string{"la"}, Realtime: true,
	}, routing.ProviderConfig{Provider: "refusing", Model: handingOverModel, Languages: []string{"la"}, Realtime: true},
		routing.ProviderConfig{Provider: "echoing", Model: "echoing-model", Languages: []string{"la"}, Realtime: true},
		routing.ProviderConfig{Provider: "batch", Model: batchModel, Languages: []string{"la"}},
		routing.ProviderConfig{Provider: "down", Model: downModel, Languages: []string{"la"}, Realtime: true},
		routing.ProviderConfig{Provider: "unconfigured", Model: unconfiguredModel, Languages: []string{"la"}, Realtime: true},
		routing.ProviderConfig{Provider: "stub", Model: "priced-model", Languages: []string{"la"}, Realtime: true, Price: routing.Price{PerAudioHour: 1}})
	// As the deployment's own registries do: what cannot be built is listed unavailable.
	hearing.Probe()
	transcriber, err := sttrouter.New(sttrouter.Options{
		Config: heard, Registry: hearing, Store: s.store, Live: s.live, Gate: gate, Logger: logger,
		Writer: s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)

	// A session opens a model for the conversation and another for its flow controller,
	// and two sessions sharing one stub would each consume the other's turns. The first
	// open is the one a test reads back.
	s.model = &scriptedLLM{reply: "Hello."}
	var opened atomic.Int64
	reasoning := llmrouter.NewRegistry()
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) {
		if opened.Add(1) == 1 {
			return s.model, nil
		}
		return &scriptedLLM{}, nil
	})
	s.vision = &scriptedLLM{reply: "Two roses.", sees: true}
	reasoning.Register("vision", func(routing.Spec) (llmrouter.Provider, error) { return s.vision, nil })
	reasoning.Register("echo", func(routing.Spec) (llmrouter.Provider, error) { return &scriptedLLM{echoes: true}, nil })
	reasoning.Register("streamed", func(routing.Spec) (llmrouter.Provider, error) {
		chunks := make([]string, 100)
		for i := range chunks {
			chunks[i] = fmt.Sprintf("[%03d]", i)
		}
		return &scriptedLLM{chunks: chunks}, nil
	})
	reasoning.Register("recites", func(routing.Spec) (llmrouter.Provider, error) { return &scriptedLLM{recites: true}, nil })
	s.holding = &scriptedLLM{reply: "Held."}
	reasoning.Register("holding", func(routing.Spec) (llmrouter.Provider, error) { return s.holding, nil })
	s.thinker = &scriptedLLM{reply: "Looking.", calls: []llm.ToolCall{{ID: "call-1", Name: "lookup", Arguments: "{}"}}, thinks: []llm.ReasoningBlock{
		{Text: "plan", Signature: "sig-1"},
		{Signature: "sig-2", AfterText: len("Looking.")},
		{Redacted: "enc-1", AfterToolCalls: 1},
	}}
	reasoning.Register("thinking", func(routing.Spec) (llmrouter.Provider, error) { return s.thinker, nil })
	reasoning.Register("noted", func(routing.Spec) (llmrouter.Provider, error) {
		opened := &scriptedLLM{reply: "Noted."}
		s.notedMu.Lock()
		defer s.notedMu.Unlock()
		s.noted = append(s.noted, opened)
		return opened, nil
	})
	reasoning.Register("summarising", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Noted.", summarises: true}, nil
	})
	reasoning.Register("analysing", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Noted.", analyses: true}, nil
	})
	// An analyst that thinks for longer than the analysis's own cap before it writes.
	reasoning.Register("pondering", func(routing.Spec) (llmrouter.Provider, error) {
		return &llmtest.Thinker{Thinks: 3500, Answer: `{"summary": "Callers asking about refunds were not helped.", "causes": []}`}, nil
	})
	// A guardrail judge that finds every turn against its policy.
	reasoning.Register("judging", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: `{"violates": 1, "reason": "it is against the policy"}`}, nil
	})
	reasoning.Register("counted", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Counted.", usage: llm.Usage{InputTokens: 1000, InputTokensDetails: llm.InputTokensDetails{CachedTokens: 400}, OutputTokens: 20}}, nil
	})

	// A model that loads the skill called policy on its first turn and answers once it is
	// back, the way a moderator's run reads a skill before it judges.
	reasoning.Register("checking", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Checking.", then: "Judged.", calls: []llm.ToolCall{{
			ID: store.NewID(), Name: harness.LoadSkillTool, Arguments: `{"name":"policy"}`,
		}}}, nil
	})

	reasoning.Register("failing", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{refuses: errors.New("failing: the provider is down")}, nil
	})
	reasoning.Register("unfit", func(routing.Spec) (llmrouter.Provider, error) {
		return nil, routing.Refused(errors.New("unfit: this model does not take the request"))
	})
	// A model whose every reply its token cap cuts off.
	reasoning.Register("capped", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "First, unplug the", cuts: llm.ReasonMaxOutputTokens}, nil
	})
	// A model whose every request fails with the prompt injection screen's refusal, for a
	// run whose input the screen refused: the suite routes no screen of its own.
	reasoning.Register("screened", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{refuses: fmt.Errorf("%w: instruction_override", policy.ErrPromptInjection)}, nil
	})

	// A model whose every request fails as a response with an image does while the screen is on.
	reasoning.Register("unreadable", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{refuses: fmt.Errorf("%w: %w", policy.ErrPromptInjection, policy.ErrScreenImages)}, nil
	})

	// A model whose every request fails as a response does when the screen could not check
	// its input under a policy that fails closed.
	reasoning.Register("unchecked", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{refuses: fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked, policy.ErrScreenUnavailable)}, nil
	})

	// A model that recites what it was handed and refuses a request quoting guardedInjection
	// as the prompt injection screen does, for a conversation past a refused turn.
	reasoning.Register("guarded", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{recites: true, refusesQuoting: guardedInjection}, nil
	})

	// A model that is a while in the writing, for a command that has to still be running
	// when the test asks it to stop.
	reasoning.Register("slow", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Here it is.", takes: time.Second}, nil
	})
	// A model that outlasts the moment a closing session gives its reply to finish, for a
	// reply that is still being written when the router stops.
	reasoning.Register("stuck", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Too late.", takes: time.Minute}, nil
	})

	// A model that reaches for the caller's own tool on its first turn. One of these per
	// session rather than one for the suite, so a test reads back its own turn.
	reasoning.Register("tooling", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Let me check.", calls: []llm.ToolCall{{
			ID: store.NewID(), Name: lookupOrder, Arguments: `{"order":"12"}`,
		}}}, nil
	})
	// Hands its first turn to the subagent ask, then recites what came back.
	reasoning.Register("delegating", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{recites: true, calls: []llm.ToolCall{{ID: "ask-0", Name: "ask", Arguments: `{"input":"ask the crm"}`}}}, nil
	})
	// tooling with a call id longer than a frame repeats back, as a provider's may be.
	reasoning.Register("long-tooling", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Let me check.", calls: []llm.ToolCall{{
			ID: store.NewID() + strings.Repeat("x", 128), Name: lookupOrder, Arguments: `{"order":"12"}`,
		}}}, nil
	})
	// A model that says goodbye and hangs up on its first turn.
	reasoning.Register("hanging-up", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Goodbye.", calls: []llm.ToolCall{{ID: store.NewID(), Name: "end_call", Arguments: "{}"}}}, nil
	})
	// A model that reaches for a connector's tool on its first turn: echo of the binding
	// called crm, which says back what it is given.
	reasoning.Register("connecting", func(routing.Spec) (llmrouter.Provider, error) {
		return &scriptedLLM{reply: "Let me ask.", calls: []llm.ToolCall{{
			ID: store.NewID(), Name: connectorEcho, Arguments: `{"text":"` + connectorEchoText + `"}`,
		}}}, nil
	})
	// A model that runs the tool calls its test queued in the suite's schedulingScript,
	// one call per person who speaks, for the scheduling tools' tests.
	reasoning.Register("scheduling", s.schedulingModel)
	// A model that runs crm's echo through a waiting binding's call_tool whenever somebody
	// asks it something, a follow-up after a login included (chat_logins_test.go).
	reasoning.Register("logging-in", func(routing.Spec) (llmrouter.Provider, error) { return &loggingInLLM{}, nil })
	// A customer's own model, answering with where it was told to go, so a test reads back
	// that the stored endpoint and key reached the provider. One serving acme/down refuses
	// every request, as a deployment that is down or scaling up does, and one serving
	// acme/unfunded as an account out of quota does, quoting the key it was sent.
	reasoning.Register(routing.CustomProvider, func(spec routing.Spec) (llmrouter.Provider, error) {
		switch spec.Endpoint.Model {
		case "acme/down":
			return &scriptedLLM{refuses: errors.New("custom: the deployment is down")}, nil
		case "acme/unfunded":
			return &scriptedLLM{refuses: &llm.ProviderFailure{Status: http.StatusTooManyRequests, Code: "insufficient_quota",
				Err: fmt.Errorf("custom: %s (Authorization: Bearer %s)", unfundedQuota, spec.Endpoint.APIKey)}}, nil
		}
		return &scriptedLLM{reply: spec.Endpoint.BaseURL + " " + spec.Endpoint.Model + " " + spec.Endpoint.APIKey}, nil
	})
	// Nil unless the suite prices from the database: a nil *pricing.Active is no nil Pricer.
	var pricer pricing.Pricer
	if s.prices != nil {
		pricer = s.prices
	}
	reasoned := reasoningConfig()
	reasoned.Providers = append(reasoned.Providers, s.llmInstances...)
	maps.Copy(reasoned.Aliases, s.llmAliases)
	if s.llmFactories != nil {
		s.llmFactories(reasoning)
	}
	reasoner, err := llmrouter.New(llmrouter.Options{
		Config: reasoned, Registry: reasoning, Store: s.store, Live: s.live,
		Quota: limiter, Gate: gate, Pricer: pricer, Logger: logger,
		Models: llmrouter.NewCustomModels(s.store, s.sealer, s.appKeys, false),
		Writer: s.shippingWriter(gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)

	s.voice = &saidLog{}
	speaking := ttsrouter.NewRegistry()
	speaking.Register("stub", func(spec routing.Spec) (tts.TTS, error) {
		return &recordingTTS{emitter: tts.NewEmitter(64), said: s.voice, voice: spec.Voice, started: s.spoke}, nil
	})
	speaking.Register("plain", func(routing.Spec) (tts.TTS, error) {
		return &recordingTTS{emitter: tts.NewEmitter(64), said: s.voice, started: s.spoke}, nil
	})
	ttsConfig := s.ttsConfig
	if len(ttsConfig.Providers) == 0 {
		ttsConfig = routableConfig()
	}
	speaker, err := ttsrouter.New(ttsrouter.Options{
		Config: ttsConfig, Registry: speaking, Store: s.store, Live: s.live, Voices: s.ttsVoices, Gate: gate,
		Logger: logger, Writer: s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)

	recorded := recordingConfig()
	recorded.Providers = append(recorded.Providers, s.sttInstances...)
	transcriptions, err := sttrouter.NewRecordings(sttrouter.Options{
		Config:       recorded,
		Transcribers: transcriberRegistry(),
		Store:        s.store,
		Live:         s.live,
		Gate:         gate,
		Logger:       logger,
		Writer:       s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(transcriptions.Close)

	recordings, err := ttsrouter.NewRecordings(ttsrouter.Options{
		Config:    ttsConfig,
		Recorders: recorderRegistry(),
		Store:     s.store,
		Live:      s.live,
		Voices:    s.ttsVoices,
		Gate:      gate,
		Logger:    logger,
		Writer:    s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(recordings.Close)

	finding, err := searchrouter.New(searchrouter.Options{
		Config: searchConfig(), Registry: searchRegistry(), Store: s.store, Live: s.live, Gate: gate,
		Logger: logger, Writer: s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(finding.Close)

	judging, err := decisionrouter.New(decisionrouter.Options{
		Config: classifyConfig(), Registry: classifierRegistry(), Logger: logger,
		Writer: s.routerWriter(nil, nil, nil, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(judging.Close)

	imaging, err := imagerouter.New(imagerouter.Options{
		Config: imageConfig(), Registry: painterRegistry(), Store: s.store, Live: s.live, Gate: gate, Logger: logger,
		Writer: s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(imaging.Close)

	detecting, err := detectionrouter.New(detectionrouter.Options{
		Config: detectionConfig(), Registry: detectorRegistry(), Gate: gate, Logger: logger,
		Writer: s.routerWriter(nil, nil, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(detecting.Close)

	reading, err := ocrrouter.New(ocrrouter.Options{
		Config: ocrConfig(), Registry: ocrRegistry(), Store: s.store, Live: s.live, Gate: gate, Logger: logger,
		Writer: s.routerWriter(s.store, s.live, gate, logger),
	})
	s.Require().NoError(err)
	s.T().Cleanup(reading.Close)

	conversationStore, conversationLive, conversationGate := s.store, s.live, gate
	if !s.recordsConversations {
		conversationStore, conversationLive, conversationGate = nil, nil, nil
	}
	conversing, err := stsrouterStub(s.routerWriter(conversationStore, conversationLive, conversationGate, logger))
	s.Require().NoError(err)
	s.T().Cleanup(conversing.Close)

	return &Streams{
		STT: transcriber, TTS: speaker, LLM: reasoner, STS: conversing,
		Search: finding, DecisionModel: judging, Image: imaging, Detection: detecting, OCR: reading,
		Transcriptions: transcriptions, Speech: recordings,
	}
}

// suitePriceReload is how often a suite pricing from the database reads its list again: a
// tenth of a second rather than a router's 30, so a change made in a test prices within it.
const suitePriceReload = 100 * time.Millisecond

// serverPricer is the list the suite's server prices from when the suite prices from no
// database: the one a server builds from its routers' config, with the stand-in models it
// leaves unpriced marked as models the deployment runs itself, as a deployment marks its own,
// so an agent naming one is saved rather than refused for work with no price. Nil for a suite
// pricing from the database.
func (s *RouterSuite) serverPricer(logger *slog.Logger) pricing.Pricer {
	if s.prices != nil {
		return nil
	}
	capabilities := routing.Config{}
	for modality, router := range s.modalities {
		capabilities[modality] = router.Config()
	}
	knowledgeBase := capabilities[routing.Knowledge]
	for _, model := range []string{metered.KnowledgeLookup, metered.KnowledgeWrite, metered.KnowledgeStorage} {
		knowledgeBase.Providers = append(knowledgeBase.Providers, routing.ProviderConfig{
			Provider: newKnowledgeBase().Provider(), Model: model, Region: pricing.DefaultRegion})
	}
	capabilities[routing.Knowledge] = knowledgeBase
	routed, err := routing.Prices(capabilities, logger)
	s.Require().NoError(err)
	unpriced := routed.Unpriced(routing.Items(capabilities))
	for modality, config := range capabilities {
		config.Providers = slices.Clone(config.Providers)
		for i, provider := range config.Providers {
			item := routing.ItemOf(modality, provider, nil)
			config.Providers[i].Local = provider.Local || slices.ContainsFunc(unpriced, func(other pricing.Item) bool {
				return other.Modality == item.Modality && other.Provider == item.Provider && other.Model == item.Model &&
					other.Region == item.Region && other.BYOK == item.BYOK
			})
		}
		capabilities[modality] = config
	}
	list, err := routing.Prices(capabilities, logger)
	s.Require().NoError(err)
	return list
}

// databasePrices seeds the suite's price list from the fixtures' price file laid over the
// embedded vendor list, as a router's first start does with a file of its own (once: every
// later start finds it seeded and adds only what it lacks), and reads it every
// suitePriceReload until the suite ends.
func (s *RouterSuite) databasePrices(logger *slog.Logger) *pricing.Active {
	ctx, cancel := context.WithCancel(context.Background())
	s.T().Cleanup(cancel)
	_, _, _, err := s.store.PriceChanges.Sync(ctx, store.PriceLoad{Entries: pricingtest.Entries(s.T()),
		Source: pricingtest.FileName + ", " + prices.VendorFile, Release: "suite"})
	s.Require().NoError(err)
	reasoned := reasoningConfig()
	reasoned.Providers = append(reasoned.Providers, s.llmInstances...)
	local := routing.LocalItems(routing.Config{routing.LLM: reasoned})
	fallback, err := prices.Embedded(local, "suite", logger)
	s.Require().NoError(err)
	return pricing.NewActive(ctx, pricing.ActiveOptions{
		Source: s.store.PriceEntries.Source(), Fallback: fallback, Local: local, Interval: suitePriceReload, RequireEntries: true, Logger: logger,
	})
}

// sessionManager runs conversations, writing them down in Stream Chat through a stand-in
// for the chat backend: what a session records is under test, what Stream does with it is
// not.
func (s *RouterSuite) sessionManager(
	streams *Streams,
	directory *node.Directory,
	connectors session.Connectors,
	policies *policy.Enforcer,
	logger *slog.Logger,
) *session.Manager {
	conversations := conversation.NewForChats(conversation.StreamApps(s.stream))
	s.T().Cleanup(conversations.Close)
	s.conversations = conversations

	s.memories = &keptMemories{}
	var remembering memory.Backend = s.memories
	if s.memoryStore != nil {
		remembering = s.memoryStore
	}
	var metering *metered.Memory
	if !s.memoryOff {
		metering = metered.NewMemory(remembering, s.metering).WithBAAs(s.baas(policies))
	}
	var sandboxes *metered.Sandboxes
	if s.daytona != nil {
		sandboxes = metered.NewSandboxes(metered.SandboxesOptions{APIKey: "daytona-key", APIURL: s.daytona.APIURL(),
			Targets: s.sandboxTargets, Recorder: s.metering, Logger: logger}).WithBAAs(s.baas(policies))
	}
	var telephony *phone.Service
	if s.sessionTelephony {
		sealer, err := auth.NewSealer(suiteTrunkKEK)
		s.Require().NoError(err)
		// In the suite's Stream apps, as cmd/router's is, so what a session does to its call
		// reaches the suite's Stream.
		telephony = s.telephonySealedBy(sealer, phone.AppsOf(s.stream), logger)
	}
	var speechToSpeech *stsrouter.Router
	if s.speechToSpeech {
		speechToSpeech = streams.STS
	}
	var finding *searchrouter.Router
	if s.sessionSearch {
		finding = streams.Search
	}
	sessions, err := session.NewManager(session.ManagerOptions{
		STS:           speechToSpeech,
		Search:        finding,
		Phone:         telephony,
		Sandboxes:     sandboxes,
		LLM:           streams.LLM,
		STT:           streams.STT,
		TTS:           streams.TTS,
		Memory:        metering,
		Transcript:    s.transcripts,
		Conversations: conversations,
		Stream:        s.stream,
		Store:         s.store,
		AgentLog:      s.agentLog(s.store, logger),
		Policies:      policies,
		Live:          s.live,
		Directory:     directory,
		Connectors:    connectors,
		DetachedGrace: s.detachedGrace,
		Logger:        logger,
		Writer:        s.routerWriter(s.store, s.live, nil, logger),
		// The policies a session's resume_history falls back to, as cmd/router passes them.
		ResumeHistories: policies,
		// A claimed guest's memory moves pass by pass as a test sweeps, none waiting on the clock.
		MemoryMoves: session.MemoryMovePacing{After: []time.Duration{0, 0}, GiveUp: time.Hour},
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			edge := &silentEdge{inbound: make(chan agent.InboundAudio, 4)}
			s.speechMu.Lock()
			s.newestEdge = edge
			s.speechMu.Unlock()
			return edge, nil
		},
		Permissions: s.permissions,
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sessions.Shutdown() })
	s.manager = sessions
	return sessions
}

// own notes an app the suite made or used.
func (s *RouterSuite) own(appID string) {
	s.ownedMu.Lock()
	defer s.ownedMu.Unlock()
	if !slices.Contains(s.owned, appID) {
		s.owned = append(s.owned, appID)
	}
}

// assertEveryRowNamesAKey fails the suite when anything it drove recorded usage with neither a
// key nor an origin: the owner site that wrote it was missed.
func (s *RouterSuite) assertEveryRowNamesAKey() {
	s.ownedMu.Lock()
	owned := slices.Clone(s.owned)
	s.ownedMu.Unlock()
	if len(owned) == 0 {
		return
	}
	var rows []store.Request
	s.Require().NoError(s.store.ShardDB().NewSelect().Model(&rows).
		Where("customer_id IN (?)", bun.In(owned)).Where("api_key = ?", routing.Unattributed).
		Scan(context.Background()))
	for _, row := range rows {
		s.Failf("a usage row names no key", "customer %s, %s %s/%s, purpose %q, session %q, agent %q",
			row.CustomerID, row.Modality, row.Provider, row.Model, row.Purpose, row.SessionID, row.AgentID)
	}
}

// transitionalCount is router_security_would_change_total for sw, the suite's current app,
// and outcome.
func (s *RouterSuite) transitionalCount(sw transitional.Switch, outcome string) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	var total float64
	for _, family := range families {
		if family.GetName() != "router_security_would_change_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["switch"] == sw.Name && labels["app_id"] == s.customerID() && labels["outcome"] == outcome {
				total += metric.GetCounter().GetValue()
			}
		}
	}
	return total
}

// usageLostQueueFull is router_usage_lost_total{reason="queue_full"}, the rows a writer
// dropped because its queue was full (internal/routing/writer.go).
func usageLostQueueFull(s *RouterSuite) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	for _, family := range families {
		if family.GetName() != "router_usage_lost_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == "reason" && pair.GetValue() == "queue_full" {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

// suiteQueueSize is how many rows each writer of the suite holds, where a deployment's holds
// 20,000 (internal/routing/writer.go). A writer drains its queue in batches of 200 as rows
// arrive, and 1,000 is five such batches.
const suiteQueueSize = 1_000

// routerWriter is the writer a router or recorder builds for itself when given none
// (routing.newRecorder), over pgStore and liveClient, with room for suiteQueueSize rows. It
// writes what it holds when the suite ends, as the router's Close would.
func (s *RouterSuite) routerWriter(pgStore *store.Store, liveClient *live.Client, gate routing.Gate, logger *slog.Logger) *routing.Writer {
	options := routing.WriterOptions{Store: pgStore, Live: liveClient, Logger: logger, QueueSize: suiteQueueSize}
	if counter, ok := gate.(interface{ Counted([]routing.Acked) }); ok {
		options.Counted = counter.Counted
	}
	writer := routing.NewWriter(options)
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		writer.Close(ctx)
	})
	return writer
}

// shippingWriter is the writer the conversation model records through when the suite ships,
// and routerWriter's, the one the router would build for itself, when it does not.
func (s *RouterSuite) shippingWriter(gate routing.Gate, logger *slog.Logger) *routing.Writer {
	if !s.shipping {
		return s.routerWriter(s.store, s.live, gate, logger)
	}
	if s.usage == nil {
		s.usage = usagetest.Start(s.T(), usagetest.Options{Logger: logger})
	}
	var shipped func([]routing.Acked)
	if s.limited {
		shipped = s.enforcer.Acked
	}
	writer := routing.NewWriter(routing.WriterOptions{
		Store: s.store, Live: s.live, Logger: logger, Gate: gate, Usage: s.usage.Client, Source: "router/suite/" + s.utils.uuid(),
		Shipped: shipped, QueueSize: suiteQueueSize,
	})
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		writer.Close(ctx)
	})
	return writer
}

// proxyKeys are the keys the suite's proxy signs its tokens with.
func (s *RouterSuite) proxyKeys() auth.KeySet {
	keys, err := auth.ParseKeySet(suiteProxyKeyID + ":" + suiteProxySigningKey)
	s.Require().NoError(err)
	return keys
}

// authenticator resolves credentials the way the configured mode does: HS256 signing secret
// lookup in api_key mode, HS256 signing keys in proxy mode, or unsigned JWTs in noauth mode.
func (s *RouterSuite) authenticator() auth.Authenticator {
	if s.proxied {
		authenticator, err := auth.New(auth.Options{Mode: auth.Proxy, SigningKeys: s.proxyKeys()})
		s.Require().NoError(err)
		return authenticator
	}
	if s.byCustomer {
		authenticator, err := auth.New(auth.Options{Mode: auth.NoAuth, Development: true})
		s.Require().NoError(err)
		return authenticator
	}
	authenticator, err := auth.New(auth.Options{Mode: auth.APIKey, Lookup: s.configs.APIKeys.Lookup(s.sealer)})
	s.Require().NoError(err)
	return authenticator
}

// forgetPhoneVendors unsets every credential a phone vendor is opened with, so no suite
// searches or buys at a real vendor whatever keys testenv loaded from the repo's .env. The
// suites share one process, and a parallel suite cannot use t.Setenv, so they go for all.
func (s *RouterSuite) forgetPhoneVendors() {
	config, err := phone.DefaultConfig()
	s.Require().NoError(err)
	for _, vendor := range config.Vendors {
		for _, name := range vendor.Credentials {
			s.Require().NoError(os.Unsetenv(name))
		}
	}
	// The Twilio provider reads it too, to point numbers at the call webhook.
	s.Require().NoError(os.Unsetenv(twiliosig.AuthTokenEnvVar))
}

// telephony serves the phone paths against the real vendor registry with no credentials
// behind it, which is what a deployment that has bought no numbers yet looks like.
func (s *RouterSuite) telephony(logger *slog.Logger) *phone.Service {
	sealer, err := auth.NewSealer(suiteTrunkKEK)
	s.Require().NoError(err)
	return s.telephonySealedBy(sealer, nil, logger)
}

// telephonySealedBy is telephony with trunk passwords sealed under sealer; nil is a
// deployment with no keyring. Lines are made in apps, and nowhere when it is nil.
func (s *RouterSuite) telephonySealedBy(sealer *auth.Sealer, apps phone.Apps, logger *slog.Logger) *phone.Service {
	// Every vendor the router knows is declared, and none of them has credentials: what a
	// vendor does with a real number is its own package's suite, and what is under test
	// here is the HTTP surface in front of them.
	registry := s.phoneVendors
	if registry == nil {
		config, err := phone.DefaultConfig()
		s.Require().NoError(err)
		registry = vendors.Registry(config)
	}

	var stream *phone.Stream
	if s.phoneOnChat {
		stream = phone.NewStreamFromClient(s.chat.Client)
	}
	service, err := phone.NewService(phone.ServiceOptions{
		Registry:  registry,
		Stream:    stream,
		Store:     s.store,
		Recorder:  s.phoneRecorder,
		Now:       s.phoneNow,
		Gate:      s.gate,
		Sealer:    sealer,
		SIPTrunks: siptrunk.New(siptrunk.Options{Logger: logger}),
		Apps:      apps,
		Logger:    logger,
	})
	s.Require().NoError(err)
	return service
}

func (s *RouterSuite) simulations(sessions *session.Manager, streams *Streams, logger *slog.Logger) *simulation.Runner {
	options := simulation.Options{
		Store: s.store, Sessions: sessions, LLM: streams.LLM,
		TTS: streams.TTS, STT: streams.STT, Logger: logger,
	}
	if s.simulationTasks != nil {
		options.Tasks = tasks.NewManager(s.simulationTasks)
	}
	runner, err := simulation.New(options)
	s.Require().NoError(err)
	s.T().Cleanup(runner.Close)
	if s.simulationTasks != nil {
		simtasks.Register(s.simulationTasks.Registry(), simtasks.Deps{Executor: runner})
	}
	return runner
}

// meteringRecorder is the recorder the suite's memory, knowledge and voice cloning record
// through, priced as the suite's routers are, and drained when the suite ends.
func (s *RouterSuite) meteringRecorder(logger *slog.Logger) *routing.Recorder {
	var pricer pricing.Pricer
	if s.prices != nil {
		pricer = s.prices
	}
	return routing.NewRecorderOn(routing.Knowledge, s.routerWriter(s.store, s.live, nil, logger), pricer, logger)
}

func (s *RouterSuite) baas(policies *policy.Enforcer) metered.BAAs {
	return metered.BAAs{Signed: s.signed, Policies: policies}
}

func (s *RouterSuite) knowledgeWriter(policies *policy.Enforcer) *metered.Knowledge {
	s.knowledge = newKnowledgeBase()
	backends := map[string]knowledge.Backend{pricing.DefaultRegion: s.knowledge}
	maps.Copy(backends, s.knowledgeRegions)
	return metered.NewRegionalKnowledge(backends, s.metering, policies, s.store.KnowledgeNamespaces).WithBAAs(s.baas(policies))
}

// schedulingModel is a model that runs the tool calls its test queued in the suite's
// schedulingScript, one call per person who speaks, for the scheduling tools' tests.
func (s *RouterSuite) schedulingModel(routing.Spec) (llmrouter.Provider, error) {
	model := &schedulingModel{script: &s.schedulingScript, failing: s.schedulingScript.failingTurns()}
	s.scheduledMu.Lock()
	s.scheduled = append(s.scheduled, model)
	s.scheduledMu.Unlock()
	return model, nil
}

// pages keeps the knowledge bases filled from pages published elsewhere. Its queue is named
// uniquely per suite and process on Redis database 0, so neither another suite nor a router
// running against the same Redis takes the jobs for itself.
func (s *RouterSuite) pages(redisAddr string, policies *policy.Enforcer) *urls.Service {
	n := queueSeq.Add(1)
	redisOpt := asynq.RedisClientOpt{Addr: redisAddr}
	queue := fmt.Sprintf("knowledge-%s-%d", queueRun, n)
	s.pageKnowledge = newKnowledgeBase()
	service, err := urls.New(urls.Options{
		Store:         s.store,
		Redis:         redisOpt,
		Queue:         queue,
		Reader:        pageReader{},
		PublicURL:     exampleOrPublic,
		Knowledge:     metered.NewKnowledge(s.pageKnowledge, s.metering, policies).WithBAAs(s.baas(policies)),
		Limits:        s.knowledgeLimits,
		CheckInterval: 10 * time.Millisecond,
	})
	s.Require().NoError(err)
	s.Require().NoError(service.Start())
	s.T().Cleanup(func() {
		s.Require().NoError(service.Close())
		inspector := asynq.NewInspector(redisOpt)
		_ = inspector.DeleteQueue(queue+":"+string(tasks.QueueKnowledge), true)
		_ = inspector.Close()
	})
	return service
}

// exampleOrPublic lets the pages the suites subscribe to on example.com through without a
// DNS lookup, and hands every other url to the router's own check.
func exampleOrPublic(ctx context.Context, raw string) error {
	if u, err := url.Parse(raw); err == nil && u.User == nil &&
		(u.Hostname() == "example.com" || strings.HasSuffix(u.Hostname(), ".example.com")) {
		return nil
	}
	return egress.ValidatePublicPageURL(ctx, raw)
}

// knowledgeFiles reads the files uploaded to the suite's knowledge bases into the same base
// the knowledge API writes, from a bucket in a directory of its own, on a queue of its own
// as pages' is, with scans read by the suite's OCR stubs.
func (s *RouterSuite) knowledgeFiles(redisAddr string, base *metered.Knowledge, scans *ocrrouter.Router) *files.Service {
	bucket, err := blob.Open(context.Background(), "file://"+s.T().TempDir())
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(bucket.Close()) })
	s.knowledgeBucket = bucket

	n := queueSeq.Add(1)
	s.knowledgeRedis = asynq.RedisClientOpt{Addr: redisAddr}
	prefix := fmt.Sprintf("knowledge-files-%s-%d", queueRun, n)
	// The service uses Queue as a prefix and queues the reads on "<prefix>:knowledge-files", so the
	// suite has to wait on that queue: a queue named only for the prefix never exists.
	s.knowledgeQueue = prefix + ":" + string(tasks.QueueKnowledgeFiles)
	service, err := files.New(files.Options{
		Store:         s.store,
		Redis:         s.knowledgeRedis,
		Queue:         prefix,
		Bucket:        bucket,
		Extractor:     extract.New(extract.Options{}),
		Knowledge:     base,
		OCR:           scans,
		Limits:        s.knowledgeLimits,
		CheckInterval: 10 * time.Millisecond,
	})
	s.Require().NoError(err)
	s.Require().NoError(service.Start())
	s.T().Cleanup(func() {
		s.Require().NoError(service.Close())
		inspector := asynq.NewInspector(s.knowledgeRedis)
		_ = inspector.DeleteQueue(s.knowledgeQueue, true)
		_ = inspector.Close()
	})
	return service
}

// voiceService keeps the voices a customer brought with them in a directory of its own,
// and clones them at a provider answering in process.
func (s *RouterSuite) voiceService(gate routing.Gate) *voices.Service {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/text-to-speech/") {
			_, _ = w.Write([]byte("spoken"))
			return
		}
		_, _ = w.Write([]byte(`{"voice_id":"el-cloned"}`))
	}))
	s.T().Cleanup(provider.Close)

	bucket, err := blob.Open(context.Background(), "file://"+s.T().TempDir())
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(bucket.Close()) })

	cloner, err := voices.NewElevenLabs(voices.ElevenLabsOptions{APIKey: "secret", BaseURL: provider.URL})
	s.Require().NoError(err)
	cloners := voices.NewRegistry()
	cloners.Register("elevenlabs", cloner)

	service, err := voices.NewService(voices.Options{Store: s.store, Bucket: bucket, Cloners: cloners, Recorder: s.metering, Gate: gate,
		Models: s.ttsConfig.Providers})
	s.Require().NoError(err)
	return service
}

// otherNode is a second router over the same Postgres, Redis and relay channels as the
// suite's own, with sessions of its own.
//
// It is what a deployment of more than one process looks like: a session opened on one
// node is in the other's memory nowhere, so a socket that lands on the wrong one has to
// be served over the relay, and anything else asked of it carried to the node running it.
// The routing is shared because what differs between two nodes is which conversations
// they are holding, not what they route to.
func (s *RouterSuite) otherNode() *httptest.Server {
	return s.otherNodeDispatching(nil)
}

// otherNodeDispatching is otherNode with dispatch workers of its own, waiting in workers.
func (s *RouterSuite) otherNodeDispatching(workers *dispatch.Pool) *httptest.Server {
	other, _ := s.otherRouter(workers)
	return other
}

// otherRouter is otherNodeDispatching with the router behind it, for a test that stops it.
func (s *RouterSuite) otherRouter(workers *dispatch.Pool) (*httptest.Server, *Server) {
	return s.otherRouterSealedBy(workers, s.sealer, slog.New(slog.DiscardHandler))
}

// otherRouterSealedBy is otherRouter holding keyring rather than the suite's, which is
// what its peers' credentials are checked against, and logging to logger. Nil is a node
// with no keyring.
func (s *RouterSuite) otherRouterSealedBy(workers *dispatch.Pool, keyring *auth.Sealer, logger *slog.Logger) (*httptest.Server, *Server) {
	other, server, _ := s.otherNodeHolding(workers, keyring, logger)
	return other, server
}

// otherNodeHolding is otherRouterSealedBy with the sessions it runs, for a test that stops
// them the way a router going down does. Each of adjust changes the node's options.
func (s *RouterSuite) otherNodeHolding(workers *dispatch.Pool, keyring *auth.Sealer, logger *slog.Logger, adjust ...func(*Options)) (*httptest.Server, *Server, *session.Manager) {
	other := s.unstartedNode()
	directory := s.nodeDirectory(other, s.otherShard, logger)
	permissions := permission.NewChecker(config.Permissions{Mode: cmp.Or(s.permissionsMode, config.PermissionsEnforce)}, logger)
	sessions, err := session.NewManager(session.ManagerOptions{
		LLM:           s.streams.LLM,
		STT:           s.streams.STT,
		TTS:           s.streams.TTS,
		Memory:        metered.NewMemory(&keptMemories{}, s.metering),
		Conversations: s.conversations,
		Stream:        s.stream,
		Store:         s.otherStore,
		AgentLog:      s.agentLog(s.otherStore, logger),
		Live:          s.live,
		Directory:     directory,
		Logger:        logger,
		Writer:        s.routerWriter(s.otherStore, s.live, nil, logger),
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return &silentEdge{inbound: make(chan agent.InboundAudio, 4)}, nil
		},
		Permissions: permissions,
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = sessions.Shutdown() })

	var everyWorker *node.Workers
	if workers != nil {
		everyWorker = s.deploymentWorkers(workers, directory, s.workBus(logger))
	}
	options := Options{
		Routers:         s.modalities,
		Streams:         s.streams,
		Sessions:        sessions,
		Directory:       directory,
		ShardRouting:    s.shardRouting,
		Shards:          s.shards,
		Dispatch:        workers,
		Workers:         everyWorker,
		Store:           s.otherStore,
		Activity:        s.activity,
		Live:            s.live,
		Auth:            s.authenticator(),
		AuthMode:        s.authMode(),
		SigningKeys:     s.proxyKeys(),
		Permissions:     permissions,
		Stream:          s.stream,
		HookSecret:      suiteStreamSecret,
		ChatInboundKeys: s.chatInboundKeys,
		Secrets:         keyring,
		Channels:        s.inbound,
		// The node's phone service is the suite's: the call hook a peer hands over answers
		// the same database.
		Phone:  s.router.phone,
		Logger: logger,
	}
	for _, change := range adjust {
		change(&options)
	}
	server := s.newNode(s.otherShard, logger, options)
	// The node shares the suite's phone service, and the last node made takes its unanswered
	// calls; a deployment's nodes each have their own, so the status path stays the suite's.
	s.router.phone.OnUnanswered(s.router.endUnanswered)
	s.router.phone.OnMachine(s.router.tellMachine)
	other.Config.Handler = server.Handler()
	other.Start()
	s.T().Cleanup(other.Close)
	return other, server, sessions
}

// otherNodeServingFrom is otherNodeHolding whose API reads served, rather than the suite's
// store; nil is a node with no store. Its sessions keep the suite's.
func (s *RouterSuite) otherNodeServingFrom(served *store.Store, workers *dispatch.Pool, keyring *auth.Sealer, logger *slog.Logger) (*httptest.Server, *Server, *session.Manager) {
	return s.otherNodeHolding(workers, keyring, logger, func(o *Options) { o.Store = served })
}

// onAShardDown is the app's client on a node of the suite's databases, shard "here", whose
// other shard, "there", has no node up; and the store that node reads. Each of adjust changes
// the node's options.
func (s *RouterSuite) onAShardDown(adjust ...func(*Options)) (*testClient, *store.Store) {
	shared := testDatabase(s.T(), os.Getenv("ROUTER_POSTGRES_DSN"))
	if s.database != "" {
		shared = testenv.Database(shared, s.database)
	}
	own := shared
	if shardDSN := os.Getenv("ROUTER_POSTGRES_SHARD_DSN"); shardDSN != "" {
		own = testDatabase(s.T(), shardDSN)
	}
	served, err := store.OpenShards(store.Options{DSN: shared, ShardDSN: own, Shard: "here", Shards: []string{"here", "there"}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(served.Close()) })
	other, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		append([]func(*Options){func(o *Options) { o.Store = served }}, adjust...)...)
	return s.serverClient.on(other), served
}

// deploymentWorkers is one node's view of the dispatch workers across the deployment.
//
// The workers subscribe to the bus as they are made, which is tried again as newNode's relay
// is; a failed attempt's context is cancelled, which ends the subscriptions it left trying.
func (s *RouterSuite) deploymentWorkers(workers *dispatch.Pool, directory *node.Directory, bus *relay.Bus) *node.Workers {
	everyWorker, err := redisready.Retry(s.redisAddr, func() (*node.Workers, error) {
		ctx, cancel := context.WithCancel(context.Background())
		everyWorker, err := node.NewWorkers(ctx, workers, directory, bus, slog.New(slog.DiscardHandler))
		if err != nil {
			cancel()
			return nil, err
		}
		s.T().Cleanup(cancel)
		return everyWorker, nil
	})
	s.Require().NoError(err)
	return everyWorker
}

// nodeDirectory is one node's end of the register of which node is running which session.
//
// The address is the listener's, which is known before anything is served on it, and the
// prefix is the suite's, because every suite in the run shares one Redis and a node of
// another suite is a node that is not there.
func (s *RouterSuite) nodeDirectory(listener *httptest.Server, shard string, logger *slog.Logger) *node.Directory {
	directory, err := node.NewDirectory(node.DirectoryOptions{
		Redis:   s.live.Redis(),
		Address: listener.Listener.Addr().String(),
		Prefix:  s.relayPrefix,
		Shard:   shard,
		Logger:  logger,
	})
	s.Require().NoError(err)
	s.T().Cleanup(directory.Close)
	return directory
}

// unstartedNode is the server of a node, to be started once its handler is made. A connection
// a peer forwards over, or a socket, is out of its Close's hands, and would hold the node to the
// end of the package: it is closed when the test that made the node ends.
func (s *RouterSuite) unstartedNode() *httptest.Server {
	listener := httptest.NewUnstartedServer(nil)
	var mu sync.Mutex
	var taken []net.Conn
	listener.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateHijacked {
			mu.Lock()
			defer mu.Unlock()
			taken = append(taken, conn)
		}
	}
	s.T().Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range taken {
			conn.Close() //nolint:errcheck // most are closed already
		}
	})
	return listener
}

// newNode is NewServer for one of the suite's nodes. A node whose options carry no
// UserTeams gets a resolver on a clock the suite moves (teamClocks). The node is closed
// when the test that made it ends, as cmd/router closes it.
func (s *RouterSuite) newNode(_ string, logger *slog.Logger, options Options) *Server {
	var clock *teamClock
	if options.UserTeams == nil {
		clock = &teamClock{}
		options.UserTeams = userteams.NewResolver(options.Store, options.Stream, logger, userteams.WithClock(clock.now))
	}
	server, err := NewServer(options)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.NoError(server.Close(ctx), "the node's background work did not end")
		delete(s.teamClocks, server)
	})
	if clock != nil {
		if s.teamClocks == nil {
			s.teamClocks = map[*Server]*teamClock{}
		}
		s.teamClocks[server] = clock
	}
	return server
}

// teamClock is the clock a node tells its held teams' age by: the wall clock, or the time it was
// frozen at, moved on by offset.
type teamClock struct {
	mu     sync.Mutex
	frozen *time.Time
	offset time.Duration
}

func (c *teamClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen != nil {
		return c.frozen.Add(c.offset)
	}
	return time.Now().Add(c.offset)
}

// workBus is one node's end of the bus its workers take work on, which every shard shares.
func (s *RouterSuite) workBus(logger *slog.Logger) *relay.Bus {
	redis := s.live.Redis()
	if s.workRedis != nil {
		redis = s.workRedis
	}
	bus, err := relay.New(relay.Options{
		Redis: redis, Logger: logger,
	})
	s.Require().NoError(err)
	return bus
}

// suiteFresh is how often a suite's policies read money and their decisions again: a tenth of
// a second rather than a router's five, so a limit a test spends is measured within it.
const suiteFresh = 100 * time.Millisecond

// suiteFlushMaxLag is how long a suite sharing holds lets one wait unshared before billable
// work is refused, rather than a router's ten seconds. It is longer than one flush pass may
// take (the policy package's flushPassTimeout), so a pass a loaded machine holds up refuses
// nothing.
const suiteFlushMaxLag = 3 * time.Second

// limitApp gives the suite's app a spend limit of its own, as the limits API writes one.
func (s *RouterSuite) limitApp(interval usage.Interval, micros int64) store.Limit {
	limit := store.Limit{
		Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.app.organization.ID, AppID: s.customerID(),
		Interval: interval, LimitMicros: micros, UpdatedBy: "test",
	}
	s.Require().NoError(s.store.Limits.Insert(s.T().Context(), &limit, store.LimitAudit{CustomerID: s.customerID(), Source: store.AuditSourceAPI}))
	return limit
}

// unreadLimits says a refusal is the one a router answers while it has not yet read what a
// limited subject spent (the tier fails closed): it is no word on whether a limit is spent, and
// once the read lands the same work may be admitted.
func unreadLimits(failure ErrorDetail) bool {
	return strings.Contains(failure.Message, "cannot read the spend limits")
}

func (s *RouterSuite) policies(logger *slog.Logger) *policy.Enforcer {
	settings := policy.Settings{Mode: s.limitsMode, Fresh: suiteFresh, SpendEvery: suiteFresh, SumEvery: suiteFresh}
	if s.holds != nil {
		settings.Holds = s.holds
		settings.FlushEvery, settings.HoldRefresh, settings.FlushMaxLag = 10*time.Millisecond, 50*time.Millisecond, suiteFlushMaxLag
	}
	if s.limited {
		s.shipping = true
		// A database of the suite's own: suites run in parallel, and starting one empties it.
		database := "usage_" + strings.ToLower(strings.TrimPrefix(s.T().Name(), "Test"))
		s.usage = usagetest.Start(s.T(), usagetest.Options{
			DSN: usagetest.Database(s.T(), database), ManageKey: "manage-" + s.utils.uuid(), Logger: logger,
		})
		s.usageFront = newUsageFront(s.T(), s.usage)
		client, err := usage.NewClient(usage.ClientOptions{URL: s.usageFront.server.URL, Token: s.usage.Token})
		s.Require().NoError(err)
		settings.Usage, settings.MaxStale, settings.PendingTTL = client, time.Minute, time.Minute
	}
	enforcer, err := policy.New(s.configs, settings, logger)
	s.Require().NoError(err)
	s.T().Cleanup(enforcer.Close)
	s.enforcer = enforcer
	return enforcer
}

// credited adds micros of credit to the app's organization. It returns when the suite's policies
// admit billed work on a balance they have read, which is what opening a session asks. An
// admission alone does not show this, because the read under way may have been asked before the
// credit landed.
func (s *RouterSuite) credited(micros int64) {
	organization := s.app.organization.ID
	s.usage.Credit(s.T(), organization, micros)
	// As every request of the app joins it, naming no tier, so its account is read.
	s.enforcer.Join(context.Background(), s.customerID(), organization)
	owner := routing.Owner{CustomerID: s.customerID(), Attribution: routing.Attribution{OrganizationID: organization}}
	s.Require().Eventually(func() bool {
		// A read from before the credit holds none of it, so a positive balance is the credit read,
		// whichever of the two calls is asked first.
		balance, read := s.enforcer.Balance(s.customerID(), organization)
		admission, err := s.enforcer.Admit(context.Background(), owner)
		return read && balance.AvailableMicros > 0 && err == nil && admission.Spend == nil
	}, 10*time.Second, 50*time.Millisecond, "the credit is read")
}

// usageFront is the usage service as the suite's policies reach it: the real one, through a
// proxy a test can take down, as the service going away does.
type usageFront struct {
	server *httptest.Server
	// service forwards a call to the real usage service. A test's answer uses it for the calls it
	// does not play.
	service *httputil.ReverseProxy
	down    atomic.Bool
	// stalled, while set, takes each call and answers none until the channel is closed.
	stalled atomic.Pointer[chan struct{}]
	// answer, when set, replies to every call instead of the service. A test uses it to play a
	// failing service or an older one.
	answer atomic.Pointer[http.HandlerFunc]
}

func newUsageFront(t *testing.T, service *usagetest.Service) *usageFront {
	target, err := url.Parse(service.URL)
	require.NoError(t, err)
	front := &usageFront{service: httputil.NewSingleHostReverseProxy(target)}
	front.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if front.down.Load() {
			panic(http.ErrAbortHandler)
		}
		if stalled := front.stalled.Load(); stalled != nil {
			select {
			case <-*stalled:
			case <-r.Context().Done():
			}
			panic(http.ErrAbortHandler)
		}
		if answer := front.answer.Load(); answer != nil {
			(*answer)(w, r)
			return
		}
		front.service.ServeHTTP(w, r)
	}))
	t.Cleanup(front.server.Close)
	return front
}

// quota caps what one end user may spend in a day, unless their app's policy says otherwise.
// The default is high enough that nothing a test does reaches it; a suite about the cap sets
// messagesPerDay before it starts the harness.
func (s *RouterSuite) quota(liveClient *live.Client, policies *policy.Enforcer, logger *slog.Logger) *quota.Limiter {
	allowed := s.messagesPerDay
	if allowed == 0 {
		allowed = 1_000_000
	}
	limiter, err := quota.New(liveClient.Redis(), quota.Limits{MessagesPerDay: allowed}, policies, logger)
	s.Require().NoError(err)
	return limiter
}

// gateOnClosedStore has the gate every text and call passes read from a store closed for the
// test, so its opt-out check fails as an unreachable database does, which is no refusal. It
// returns the way to put the gate back, which the test's end does too.
func (s *RouterSuite) gateOnClosedStore() (restore func()) {
	closed, err := store.Open(testDatabase(s.T(), os.Getenv("ROUTER_POSTGRES_DSN")))
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	original := *s.gate
	*s.gate = *dlc.NewGate(closed, s.live.Redis(), s.sandbox, nil)
	restored := false
	restore = func() {
		if !restored {
			*s.gate = original
			restored = true
		}
	}
	s.T().Cleanup(restore)
	return restore
}

// useFixture points the clients at the app of the fixture called name, with client signed
// in as the fixture's user.
func (s *RouterSuite) useFixture(name string) {
	loaded := s.requireFixture(name)
	s.useApp(loaded.testApp)
	s.client = s.data.signedInAs(loaded.userID)
}

// useInternalApp gives the test an app Stream marks internal, the only kind that sees the internal connector.
func (s *RouterSuite) useInternalApp() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
}

// useApp points the clients at an app, each as a new caller of its kind.
func (s *RouterSuite) useApp(app testApp) {
	s.app = app
	// Last, after the test's own cleanups, which may let a turn finish.
	s.T().Cleanup(s.turnsEnded)
	s.own(app.app.ID)
	s.unauthenticatedClient = &testClient{suite: s, header: http.Header{}, kind: noCredential}
	s.anonymousClient = s.data.createAnonymous()
	s.guestClient = s.data.createGuest()
	s.client = s.data.createUser()
	s.serverClient = s.signedIn(auth.KindServer, "", server)
}

// customerID is the tenant the suite's clients are, which is the app an API key belongs
// to. It is what the rows a test writes straight into Postgres have to be filed under to
// be the ones an endpoint reads back.
func (s *RouterSuite) customerID() string { return s.app.app.ID }

// endHere ends a session in this node the way one nobody watches ends, which leaves it held
// under its id, ended, with the spec it ran on.
func (s *RouterSuite) endHere(id string) {
	held, ok := s.manager.Get(id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "session %s is held here", id)
	s.Require().NoError(held.Close())
	s.Require().Equal(session.Ended, held.State())
}

// heldCall records call as one of a session's, of its customer and agent, under the config
// and in the conversation named: the session first, as its recorder writes them, since the
// call names it.
func (s *RouterSuite) heldCall(call store.Call, configID, conversationID string) store.Call {
	call.SessionID = s.utils.uuid()
	call.ConversationID = cmp.Or(call.ConversationID, conversationID)
	s.Require().NoError(s.store.Sessions.Upsert(context.Background(), &store.AgentSession{ID: call.SessionID,
		CustomerID: call.CustomerID, AgentID: call.AgentID, ConfigID: configID, ConversationID: conversationID,
		CreatedAt: call.StartedAt}))
	s.Require().NoError(s.store.Calls.Start(context.Background(), &call))
	return call
}

// sessionCall reads the newest call of session id into into, which may be nil, and answers
// as a read of the call would: 200, or 404 while none is written.
func (s *RouterSuite) sessionCall(id string, into *Call) int {
	var listed []Call
	status := s.serverClient.do(http.MethodGet, "/v1/agents/calls?session_id="+url.QueryEscape(id), nil, &listed)
	if status != http.StatusOK {
		return status
	}
	if len(listed) == 0 {
		return http.StatusNotFound
	}
	if into != nil {
		*into = listed[0]
	}
	return http.StatusOK
}

// signedFor is an HS256 token for an end user signed with another key's secret, for a test
// presenting one that was signed with the wrong one.
func (s *RouterSuite) signedFor(secret string) string {
	token, err := auth.SignTokenHS256("", secret, auth.TokenClaims{
		Kind:      auth.KindAuthenticated,
		UserID:    s.utils.uuid(),
		IssuedAt:  time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	})
	s.Require().NoError(err)
	return token
}

// manageToken signs a Management API HS256 JWT with the given key id, secret, scope and actor.
func (s *RouterSuite) manageToken(kid, secret, scope, actorID, actorName string) string {
	tok, err := auth.SignManageToken(kid, secret, auth.ManageClaims{
		Scope:     scope,
		ActorID:   actorID,
		ActorName: actorName,
		IssuedAt:  time.Now(),
		ExpiresAt: time.Now().Add(10 * time.Minute),
	})
	s.Require().NoError(err)
	return tok
}

// manageClient returns a testClient authenticating against /v1/manage/* with a valid Manage JWT.
func (s *RouterSuite) manageClient(scope, actorID, actorName string) *testClient {
	tok := s.manageToken(suiteManageKeyID, suiteManageKey, scope, actorID, actorName)
	return &testClient{
		suite:   s,
		header:  http.Header{"Authorization": {"Bearer " + tok}},
		kind:    noCredential,
		token:   tok,
		actorID: actorID,
	}
}

// staffClient returns a testClient with full manage scope.
func (s *RouterSuite) staffClient() *testClient {
	return s.manageClient(auth.ScopeManage, "staff:"+s.utils.uuid(), "Staff")
}

// signedIn is a client holding the app's HS256 key and a JWT signed with its secret.
func (s *RouterSuite) signedIn(authKind auth.Kind, userID string, kind callerKind) *testClient {
	token, err := auth.SignTokenHS256("", s.app.secret, auth.TokenClaims{
		Kind:      authKind,
		UserID:    userID,
		IssuedAt:  time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	})
	s.Require().NoError(err)

	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	return &testClient{suite: s, header: header, apiKey: s.app.key, secret: s.app.secret, kind: kind, userID: userID, token: token}
}

// signedInClaims signs a custom set of JWT claims with the suite app's HS256 secret.
func (s *RouterSuite) signedInClaims(claims auth.TokenClaims, kind callerKind) *testClient {
	if claims.IssuedAt.IsZero() {
		claims.IssuedAt = time.Now()
	}
	if claims.ExpiresAt.IsZero() {
		claims.ExpiresAt = time.Now().Add(time.Hour)
	}
	token, err := auth.SignTokenHS256("", s.app.secret, claims)
	s.Require().NoError(err)
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	return &testClient{suite: s, header: header, apiKey: s.app.key, secret: s.app.secret, kind: kind, userID: claims.UserID, token: token}
}

// proxiedToken signs an HS256 proxy JWT using the suite's proxy signing key.
func (s *RouterSuite) proxiedToken(claims auth.TokenClaims) string {
	if claims.AppID == "" {
		claims.AppID = s.customerID()
	}
	if claims.OrganizationID == "" {
		claims.OrganizationID = s.app.organization.ID
	}
	if claims.IssuedAt.IsZero() {
		claims.IssuedAt = time.Now()
	}
	if claims.ExpiresAt.IsZero() {
		claims.ExpiresAt = time.Now().Add(time.Hour)
	}
	tok, err := auth.SignTokenHS256(suiteProxyKeyID, suiteProxySigningKey, claims)
	s.Require().NoError(err)
	return tok
}

// testClient calls the router with one set of credentials. Its helpers expect the call to
// succeed; do is for asserting on a status.
type testClient struct {
	suite  *RouterSuite
	header http.Header
	apiKey string
	secret string
	kind   callerKind
	// userID is who the client acts for, empty for the backend and the unauthenticated.
	userID string
	// token is the JWT presented in Authorization: Bearer (HTTP) or Sec-WebSocket-Protocol (WS).
	token string
	// actorID is the actor_id claim embedded in a Management API JWT.
	actorID string
	// address is the node the client sends to, empty for the suite's own.
	address string
	// claimedUser is a user the client names in ?user_id=, which the router does not read.
	claimedUser string
}

// actingFor is the backend naming user as who it acts for, so what it opens is theirs.
// On a non-server (device) client it keeps the device's own token and only attaches a
// spoofed legacy X-Stream-User-Id header, so tests proving devices cannot impersonate
// another user still authenticate as the device.
func (c *testClient) actingFor(user *testClient) *testClient {
	named := *c
	named.header = c.header.Clone()
	named.userID = user.userID
	if c.kind == server && c.secret != "" {
		token, err := auth.SignTokenHS256("", c.secret, auth.TokenClaims{
			Kind:      auth.KindServer,
			UserID:    user.userID,
			IssuedAt:  time.Now(),
			ExpiresAt: time.Now().Add(time.Hour),
		})
		c.suite.Require().NoError(err)
		named.token = token
		named.header.Set("Authorization", "Bearer "+token)
	} else {
		named.header.Set("X-Stream-User-Id", user.userID)
	}
	return &named
}

// from is the same caller saying which client it is and who is at the keyboard, which is
// what the audit records a change as having been made with.
func (c *testClient) from(client, actorID, actorName string) *testClient {
	named := *c
	named.header = c.header.Clone()
	named.header.Set(clientHeader, client)
	named.header.Set(actorIDHeader, actorID)
	named.header.Set(actorNameHeader, actorName)
	return &named
}

// on is the same caller sending to another node of the same deployment, for a test about
// what a caller reaches when their request did not land where the session is.
func (c *testClient) on(other *httptest.Server) *testClient {
	elsewhere := *c
	elsewhere.header = c.header.Clone()
	elsewhere.address = other.URL
	return &elsewhere
}

// base is the node the client sends to.
func (c *testClient) base() string {
	if c.address != "" {
		return c.address
	}
	return c.suite.server.URL
}

// do sends body as JSON and decodes the answer into into, when there is one to decode.
func (c *testClient) do(method, path string, body, into any) int {
	status, payload := c.call(method, path, body)
	if into != nil && status < http.StatusBadRequest {
		c.suite.Require().NoError(json.Unmarshal(payload, into), string(payload))
	}
	return status
}

// requestURL appends ?api_key=... when the client holds one and the path does not already carry it.
func (c *testClient) requestURL(base, path string) string {
	full := base + path
	if c.apiKey == "" {
		return full
	}
	u, err := url.Parse(full)
	if err != nil {
		return full
	}
	if !u.Query().Has(auth.APIKeyParam) {
		param := auth.APIKeyParam + "=" + url.QueryEscape(c.apiKey)
		if u.RawQuery == "" {
			u.RawQuery = param
		} else {
			u.RawQuery += "&" + param
		}
	}
	if c.claimedUser != "" {
		u.RawQuery += "&user_id=" + url.QueryEscape(c.claimedUser)
	}
	return u.String()
}

// request is the client's request with body as JSON, not yet sent.
func (c *testClient) request(method, path string, body any) *http.Request {
	require := c.suite.Require()
	payload := bytes.NewReader(nil)
	if body != nil {
		encoded, err := encode(body)
		require.NoError(err)
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, c.requestURL(c.base(), path), payload)
	require.NoError(err)
	request.Header = c.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	return request
}

// call is do without decoding, for a test reading the error it was answered with.
// raw is a request's whole answer, headers and all, its body already read.
func (c *testClient) raw(method, path string, body any) *http.Response {
	require := c.suite.Require()
	response, err := c.suite.server.Client().Do(c.request(method, path, body))
	require.NoError(err)
	defer response.Body.Close()
	read, err := readAll(response)
	require.NoError(err)
	response.Body = io.NopCloser(bytes.NewReader(read))
	return response
}

func (c *testClient) call(method, path string, body any) (int, []byte) {
	require := c.suite.Require()
	response, err := c.suite.server.Client().Do(c.request(method, path, body))
	require.NoError(err)
	defer response.Body.Close()
	answered, err := readAll(response)
	require.NoError(err)
	return response.StatusCode, answered
}

// failure is what the router said was wrong, for a test asserting on the message as well
// as the status.
func (c *testClient) failure(method, path string, body any) (int, string) {
	status, payload := c.call(method, path, body)
	var answered ErrorResponse
	if err := json.Unmarshal(payload, &answered); err != nil || answered.Error.Message == "" {
		return status, string(payload)
	}
	return status, answered.Error.Message
}

// failureDetail is the status and the error envelope of a request that fails.
func (c *testClient) failureDetail(method, path string, body any) (int, ErrorDetail) {
	status, payload := c.call(method, path, body)
	var answered ErrorResponse
	c.suite.Require().NoError(json.Unmarshal(payload, &answered), "the error envelope: %s", payload)
	return status, answered.Error
}

// watch opens a socket, with the client's credentials in the query string as well as in
// the headers: a browser cannot set headers on one and an SDK can, and a backend has to,
// since nothing in a query string may say a caller is one.
//
// It returns the status when the handshake is refused.
func (c *testClient) watch(path string) (*websocket.Conn, int) {
	connection, response, err := c.dial(path)
	if err != nil {
		c.suite.Require().NotNil(response, "dialling %s: %v", path, err)
		return nil, response.StatusCode
	}
	c.suite.T().Cleanup(func() { _ = connection.Close() })
	return connection, response.StatusCode
}

// onTheGuestLine says whether the client's token kind, guest or anonymous, gets the guest permissions. They lack
// session.incognito, session.tools and session.memory. A minted guest's token is of kind authenticated, so it does
// not count here.
func (c *testClient) onTheGuestLine() bool {
	return c.kind == guest || c.kind == anonymous
}

// enforced says whether the suite's router refuses a device what the permission map does not
// give it. Production runs shadow by default, where a guest or an anonymous caller still reaches
// it, so a shadow suite reruns the tests whose guest or anonymous checks enforce hides.
func (s *RouterSuite) enforced() bool {
	return cmp.Or(s.permissionsMode, config.PermissionsEnforce) == config.PermissionsEnforce
}

// runsOnly skips the test named test unless it is one of tests: a shadow suite reruns only the
// tests of the suite it embeds whose answers the permission mode changes.
func runsOnly(t *testing.T, test string, tests ...string) {
	if !slices.Contains(tests, test) {
		t.Skip("does not depend on the permission mode, run by the suite this one embeds")
	}
}

// refusal is what the router said when it refused to open a socket, for a test asserting
// on the message as well as the status.
func (c *testClient) refusal(path string) (int, string) {
	connection, response, err := c.dial(path)
	if err == nil {
		_ = connection.Close()
		c.suite.Require().FailNow("the handshake for " + path + " was accepted")
	}
	c.suite.Require().NotNil(response, "dialling %s: %v", path, err)
	payload, err := readAll(response)
	c.suite.Require().NoError(err)
	var answered ErrorResponse
	if err := json.Unmarshal(payload, &answered); err != nil || answered.Error.Message == "" {
		return response.StatusCode, string(payload)
	}
	return response.StatusCode, answered.Error.Message
}

// dial opens a socket with the client's credentials, the way watch describes.
func (c *testClient) dial(path string) (*websocket.Conn, *http.Response, error) {
	return c.dialWith(websocket.DefaultDialer, path)
}

// dialWith is dial through dialer.
func (c *testClient) dialWith(dialer *websocket.Dialer, path string) (*websocket.Conn, *http.Response, error) {
	wsBase := "ws" + strings.TrimPrefix(c.base(), "http")
	address := c.requestURL(wsBase, path)
	headers := c.header.Clone()
	d := *dialer
	if c.token != "" && !c.suite.proxied {
		// In api_key and noauth modes, WebSocket auth travels in Sec-WebSocket-Protocol.
		headers.Del("Authorization")
		d.Subprotocols = []string{auth.WSProtocol, auth.WSAuthProtocolPrefix + c.token}
	} else if len(d.Subprotocols) == 0 {
		d.Subprotocols = []string{auth.WSProtocol}
	}
	return d.Dial(address, headers)
}

// handshaking starts opening the socket at path and returns what gives it up: its connection is
// closed before the router answers, as a client that stops waiting does.
func (c *testClient) handshaking(path string) (giveUp func()) {
	connected := make(chan net.Conn, 1)
	dialer := &websocket.Dialer{NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		connection, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err == nil {
			connected <- connection
		}
		return connection, err
	}}
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		if connection, _, err := c.dialWith(dialer, path); err == nil {
			_ = connection.Close()
		}
	}()
	var connection net.Conn
	select {
	case connection = <-connected:
	case <-answered:
		c.suite.Require().FailNow("the socket " + path + " never connected")
	}
	return func() {
		_ = connection.Close()
		<-answered
	}
}

// opens a socket the handshake must accept.
func (c *testClient) opens(path string) *websocket.Conn {
	connection, status := c.watch(path)
	c.suite.Require().NotNil(connection, "the handshake for %s answered %d", path, status)
	return connection
}

// await reads frames off a socket until one of the wanted type arrives.
func (s *RouterSuite) await(connection *websocket.Conn, wanted string) map[string]any {
	s.Require().NoError(connection.SetReadDeadline(time.Now().Add(settleFor)))
	for {
		var received map[string]any
		if err := connection.ReadJSON(&received); err != nil {
			s.Require().FailNow("the socket closed before " + wanted + " arrived: " + err.Error())
		}
		if received["type"] == wanted {
			return received
		}
	}
}

// createSession opens a session the router must accept.
func (c *testClient) createSession(request CreateSessionRequest) Session {
	var created Session
	status, payload := c.call(http.MethodPost, "/v1/agents/sessions", request)
	c.suite.Require().Equal(http.StatusCreated, status, string(payload))
	c.suite.Require().NoError(json.Unmarshal(payload, &created))
	return created
}

// forkSession forks session id, which the router must accept.
func (c *testClient) forkSession(id string, request ForkSessionRequest) Session {
	var forked Session
	status, payload := c.call(http.MethodPost, "/v1/agents/sessions/"+id+"/fork", request)
	c.suite.Require().Equal(http.StatusCreated, status, string(payload))
	c.suite.Require().NoError(json.Unmarshal(payload, &forked))
	return forked
}

// getSession reads one back.
func (c *testClient) getSession(id string) Session {
	var read Session
	c.suite.Require().Equal(http.StatusOK, c.do(http.MethodGet, "/v1/agents/sessions/"+id, nil, &read))
	return read
}

// updateSession renames or re-describes one.
func (c *testClient) updateSession(id string, request UpdateSessionRequest) Session {
	var updated Session
	c.suite.Require().Equal(http.StatusOK,
		c.do(http.MethodPatch, "/v1/agents/sessions/"+id, request, &updated))
	return updated
}

// stopSession ends one, and waits for it to be gone from the live set, because stopping is
// what frees its id for another session to take.
func (c *testClient) stopSession(id string) {
	c.suite.Require().Equal(http.StatusNoContent,
		c.do(http.MethodPost, "/v1/agents/sessions/"+id+"/stop", nil, nil))
}

// deleteSession deletes one, with its turns and what it remembered.
func (c *testClient) deleteSession(id string) {
	c.suite.Require().Equal(http.StatusNoContent,
		c.do(http.MethodDelete, "/v1/agents/sessions/"+id, nil, nil))
}

// querySessions lists what the caller may see.
func (c *testClient) querySessions(query SessionQuery) SessionPage {
	var page SessionPage
	c.suite.Require().Equal(http.StatusOK,
		c.do(http.MethodPost, "/v1/agents/sessions/query", query, &page))
	return page
}

// testUtils makes the values a test needs to be unique.
type testUtils struct{}

// uuid is a fresh UUIDv7, the kind the router gives its own rows.
func (testUtils) uuid() string {
	return uuid.Must(uuid.NewV7()).String()
}

// callID is a call nobody else is on.
func (u testUtils) callID() string {
	return "call-" + u.uuid()
}

// number is an E.164 number nobody else holds in this run: the next one of a sequence that
// starts at a random place, so that runs on a kept database start in different places. A number
// drawn at random could be one another suite of the run holds, and a held number is unique
// (phone_numbers_held_idx). It is not read off the clock, which ticks in microseconds on some
// machines and so repeats every ten thousand numbers.
func (testUtils) number() string {
	return fmt.Sprintf("+1512%07d", nextNumber())
}

// numbersFrom and numbersGiven make nextNumber's numbers; numbersAvailable is how many there
// are in the seven digits of a number's last part.
const numbersAvailable = 10_000_000

var (
	numbersFrom  = rand.Int64N(numbersAvailable)
	numbersGiven atomic.Int64
)

// nextNumber is a number no other call in this process gave out, as the seven digits that follow
// a prefix.
func nextNumber() int64 {
	return (numbersFrom + numbersGiven.Add(1)) % numbersAvailable
}

// testData makes what a test runs against. Nothing it makes is cleaned up.
type testData struct {
	suite *RouterSuite
}

// createApp makes an organization and an app with a key, none of which any other test sees.
func (d testData) createApp() testApp {
	s, ctx := d.suite, context.Background()
	organization := store.Organization{Name: "organization-" + s.utils.uuid()}
	s.Require().NoError(s.store.Organizations.Insert(ctx, &organization))
	app := store.App{OrganizationID: organization.ID, Name: "app-" + s.utils.uuid()}
	s.Require().NoError(s.store.Apps.Insert(ctx, &app))
	return d.keyed(organization, app)
}

// createAppAdmitting is an app of its own that takes only some levels of end user, for a
// test about a caller an app turns away.
func (d testData) createAppAdmitting(settings store.AppSettings) testApp {
	s, ctx := d.suite, context.Background()
	organization := store.Organization{Name: "organization-" + s.utils.uuid()}
	s.Require().NoError(s.store.Organizations.Insert(ctx, &organization))
	app := store.App{OrganizationID: organization.ID, Name: "app-" + s.utils.uuid(), Settings: settings}
	s.Require().NoError(s.store.Apps.Insert(ctx, &app))
	return d.keyed(organization, app)
}

// keyed mints an HS256 credential for an app and stores its sealed secret.
func (d testData) keyed(organization store.Organization, app store.App) testApp {
	s, ctx := d.suite, context.Background()
	s.own(app.ID)
	key, secret, err := auth.NewCredential(auth.Test)
	s.Require().NoError(err)
	sealed, err := s.sealer.SealWithAAD(secret, store.APIKeyAAD(app.ID, key))
	s.Require().NoError(err)
	s.Require().NoError(s.store.APIKeys.Insert(ctx, &store.APIKey{
		ID: key, AppID: app.ID, Name: "router suite", Env: string(auth.Test),
		Sealed: sealed, KEKVersion: s.sealer.CurrentVersion(), Last4: auth.Last4(secret), CreatedBy: "router suite",
	}))
	return testApp{organization: organization, app: app, key: key, secret: secret}
}

// createAgentConfig is an agent of the suite's app, for the endpoints that need one to
// name. The models are the stub the suite routes to.
func (d testData) createAgentConfig() AgentConfig {
	var created AgentConfig
	d.suite.Require().Equal(http.StatusCreated, d.suite.serverClient.do(
		http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
			Name: "agent-" + d.suite.utils.uuid(),
			Llm:  pointerTo("llm-flow"), Instructions: pointerTo("be brief"),
		}, &created))
	return created
}

// instructedAgent is the id of an agent config of the suite's app told instructions.
func (d testData) instructedAgent(instructions string) *string {
	var created AgentConfig
	d.suite.Require().Equal(http.StatusCreated, d.suite.serverClient.do(
		http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
			Name: "agent-" + d.suite.utils.uuid(), Instructions: &instructions,
		}, &created))
	return &created.Id
}

// briefed is request with instructions of its own, such as the brief of a customer somebody
// practises on, returned with the brief.
func (d testData) briefed(request CreateSessionRequest) (CreateSessionRequest, string) {
	brief := "Be a customer whose order " + d.suite.utils.uuid() + " never came."
	request.Instructions = &brief
	return request, brief
}

// storedSession is the id of a session of the suite's app that is not running, its row put
// straight into the store, for an endpoint that only asks whose a session is.
func (d testData) storedSession() string {
	id := "session-" + d.suite.utils.uuid()
	d.suite.Require().NoError(d.suite.store.Sessions.Upsert(context.Background(),
		&store.AgentSession{ID: id, CustomerID: d.suite.customerID()}))
	return id
}

// createUser is a client signed in as a new end user of the suite's app.
func (d testData) createUser() *testClient {
	return d.signedInAs(d.suite.utils.uuid())
}

// signedInAs is a client signed in as the end user id.
func (d testData) signedInAs(id string) *testClient {
	return d.suite.signedIn(auth.KindAuthenticated, id, user)
}

// createGuest is a client signed in as a new guest, a user Stream issued a temporary account.
func (d testData) createGuest() *testClient {
	id := d.suite.utils.uuid()
	return d.suite.signedIn(auth.KindGuest, id, guest)
}

// createAnonymous is an anonymous client going by a name of its own, as one device does.
func (d testData) createAnonymous() *testClient {
	return d.suite.signedIn(auth.KindAnonymous, d.suite.utils.uuid(), anonymous)
}

// claiming is an anonymous client going by the name given, which nothing checked. It also names
// the user the ways the router no longer reads: X-Stream-User-Id on a request and ?user_id= on a
// socket. A test that says this caller reaches nothing of the user's proves that neither the name in
// an anonymous token nor those old ways make it that user. An empty name is a device that names nobody.
func (d testData) claiming(name string) *testClient {
	client := d.suite.signedIn(auth.KindAnonymous, name, anonymous)
	if name != "" {
		client.header.Set("X-Stream-User-Id", name)
		client.claimedUser = name
	}
	return client
}

// backendOfAnotherApp is the server of an app this test has nothing to do with, for
// checking that one customer's rows do not reach another's.
func (d testData) backendOfAnotherApp() *testClient {
	s := d.suite
	mine := s.app
	s.app = d.createApp()
	stranger := s.signedIn(auth.KindServer, "", server)
	s.app = mine
	return stranger
}

// pointerTo is an optional field set to a value, which the generated requests take as a
// pointer because the absent key means something other than the zero one.
func pointerTo[T any](value T) *T { return &value }

// textSession asks for a conversation in writing, which needs no call, on the default models,
// so a device may open it as a backend does.
func textSession(id *string) CreateSessionRequest {
	return CreateSessionRequest{Id: id}
}

// inProject lists the sessions in one project, which is how a test sharing a fixture's app
// finds its own.
func inProject(project string) SessionQuery {
	return SessionQuery{Filter: sessionFilter(map[string]any{"project_id": project})}
}

// ids is the ids of a list of sessions, in order.
func ids(sessions []Session) []string {
	listed := make([]string, 0, len(sessions))
	for _, one := range sessions {
		listed = append(listed, one.Id)
	}
	return listed
}

// encode marshals a body, passing a string through as the JSON it already is so a test can
// send something the generated types cannot hold.
func encode(body any) ([]byte, error) {
	if raw, ok := body.(string); ok {
		return []byte(raw), nil
	}
	return json.Marshal(body)
}

func readAll(response *http.Response) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(response.Body)
	return buffer.Bytes(), err
}

// suiteApps is the Stream apps the suite's customers act in. A customer given none acts in
// the deployment's app, which is the suite's chattest.
type suiteApps struct {
	mu         sync.Mutex
	own        map[string]streamapp.Identity
	deployment *streamapp.Deployment
	// readOnly are customers whose work in the deployment's app may be read and not
	// added to, as app mode leaves it once the fallback is off.
	readOnly map[string]bool
	// waiting are customers whose app cannot be told until the deployment's own is known.
	waiting map[string]bool
	// nowhere are customers with no app to act in at all.
	nowhere map[string]bool
	// keyless are customers of a deployment with no Stream keys, which the deployment's own app
	// answers ErrNoIdentity for whatever it is asked, as an unconfigured Deployment does.
	keyless map[string]bool
	// perApp answers as app mode does, where customers act in apps of their own.
	perApp bool
}

func (a *suiteApps) PerApp() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.perApp
}

func (a *suiteApps) For(ctx context.Context, customer string) (streamapp.Identity, error) {
	a.mu.Lock()
	identity, ok := a.own[customer]
	waiting, nowhere := a.waiting[customer], a.nowhere[customer] || a.keyless[customer]
	a.mu.Unlock()
	switch {
	case waiting:
		return streamapp.Identity{}, streamapp.ErrDeploymentAppUnknown
	case nowhere:
		return streamapp.Identity{}, streamapp.ErrNoIdentity
	case ok:
		return identity, nil
	}
	return a.deployment.For(ctx, customer)
}

func (a *suiteApps) ForApp(ctx context.Context, customer string, app int64) (streamapp.Identity, error) {
	a.mu.Lock()
	readOnly := a.readOnly[customer]
	a.mu.Unlock()
	if readOnly && (app == 0 || app == a.deployment.App()) {
		return streamapp.Identity{}, streamapp.ErrReadOnly
	}
	return a.ForAppReading(ctx, customer, app)
}

func (a *suiteApps) ForAppReading(ctx context.Context, customer string, app int64) (streamapp.Identity, error) {
	a.mu.Lock()
	identity, ok := a.own[customer]
	waiting, keyless := a.waiting[customer], a.keyless[customer]
	a.mu.Unlock()
	switch {
	case waiting:
		return streamapp.Identity{}, streamapp.ErrDeploymentAppUnknown
	case keyless:
		return streamapp.Identity{}, streamapp.ErrNoIdentity
	case ok && identity.StreamApp == app:
		return identity, nil
	}
	return a.deployment.ForApp(ctx, customer, app)
}

// knownApps are the suite's apps saying which one is the deployment's own.
type knownApps struct{ *suiteApps }

func (a knownApps) App() int64 { return a.deployment.App() }

// set changes how the suite's apps answer for a customer, and forgets what they said.
func (s *RouterSuite) setApps(customer string, change func(*suiteApps)) {
	s.apps.mu.Lock()
	change(s.apps)
	s.apps.mu.Unlock()
	s.stream.Invalidate(customer)
}

// authMode is the mode the suite's router runs in.
func (s *RouterSuite) authMode() auth.Mode {
	if s.appMode || s.proxied {
		return auth.Proxy
	}
	if s.byCustomer {
		return auth.NoAuth
	}
	return auth.APIKey
}

// giveApp makes the customer act in an app of its own, a chattest of its own, from now on.
func (s *RouterSuite) giveApp(customer string, app int64, key string) *chattest.Server {
	own := chattest.NewServer(s.T())
	s.apps.mu.Lock()
	s.apps.own[customer] = streamapp.Identity{
		CustomerID: customer, StreamApp: app, APIKey: key,
		Secret: streamapp.NewSecret(key + "-secret"), BaseURL: own.URL,
		Registered: true,
	}
	s.apps.mu.Unlock()
	s.stream.Invalidate(customer)
	return own
}

// documentReader reads the files sent with a question, closed with the suite.
func (s *RouterSuite) documentReader() *extract.Extractor {
	reader := NewDocumentReader(extract.Options{})
	s.T().Cleanup(func() { _ = reader.Close() })
	return reader
}

// agentLog is the agent log a router keeps, as cmd/router wires it, closed after the sessions
// that write to it (cleanups run last first).
func (s *RouterSuite) agentLog(db *store.Store, logger *slog.Logger) func(*session.Session) publish.Publisher[session.Event] {
	agentLog := session.NewAgentLog(db, logger)
	agentLog.Start()
	s.T().Cleanup(agentLog.Close)
	return agentLog.For
}

// revise stores the next revision of the app's own connector, changed by change.
func (s *RouterSuite) revise(connector string, change func(*core.Manifest)) {
	latest, err := s.store.ConnectorDefinitions.Latest(context.Background(), s.customerID(), connector)
	s.Require().NoError(err)
	manifest := latest.Manifest
	change(&manifest)
	revised, err := s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.Require().Equal(latest.Revision+1, revised.Revision)
}

// boundForcedDelete sets the bound of detached waits that read forcedDeleteBudget() for the test.
func (s *RouterSuite) boundForcedDelete(wait time.Duration) {
	s.router.forcedDeleteWait = wait
	s.T().Cleanup(func() { s.router.forcedDeleteWait = forcedDeleteWait })
}

// lockDefinition takes the lock ConnectorDefinitions.Delete takes first on connector, in a
// transaction the test ends: lockUntilCommit with definitionLockSeed, 833.
func (s *RouterSuite) lockDefinition(connector string) bun.Tx {
	tx, err := s.store.GlobalDB().BeginTx(context.Background(), nil)
	s.Require().NoError(err)
	_, err = tx.ExecContext(context.Background(), "SELECT pg_advisory_xact_lock((?)::bigint)", store.AdvisoryLockKey(833, s.customerID(), connector))
	s.Require().NoError(err)
	return tx
}

// boundRevoke sets the bound of detached revocations that read revokeBudget() for the test.
func (s *RouterSuite) boundRevoke(wait time.Duration) {
	s.router.revokeTimeout = wait
	s.T().Cleanup(func() { s.router.revokeTimeout = revokeTimeout })
}

// awaitLockWait waits until a statement whose text contains query and id waits on a lock. The id
// is a row of this test, so a statement of a suite that runs beside it does not end the wait.
// The wait ends at once when the statement waits, so its long bound only matters to a test that fails.
func (s *RouterSuite) awaitLockWait(query, id string) {
	s.Require().Eventually(func() bool { return s.lockWaiting(query, id) }, 60*time.Second, 10*time.Millisecond)
}

// lockWaiting says whether a statement whose text contains query and id waits on a lock now.
func (s *RouterSuite) lockWaiting(query, id string) bool {
	var waiting int
	_ = s.store.GlobalDB().QueryRowContext(context.Background(), "SELECT count(*) FROM pg_stat_activity "+
		"WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE ? AND query LIKE ?",
		"%"+query+"%", "%"+id+"%").Scan(&waiting)
	return waiting > 0
}
