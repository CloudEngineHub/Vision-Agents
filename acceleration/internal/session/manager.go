package session

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/concurrency"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/guardrail"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagejobs"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/transitional"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// EdgeFactory opens the transport a session's agent talks over.
//
// It is a function rather than a field so this package does not depend on any one of them.
// The production edge is Stream's WebRTC, whose Opus path is cgo; keeping that in the
// command that wires it means a session can be tested without a sound library or a Stream
// account.
//
// It is handed the Stream app the session is pinned to, which is the app the call has to
// be joined in: the one the customer's clients created it in.
type EdgeFactory func(ctx context.Context, spec Spec, stream streamapp.Bound, logger *slog.Logger) (agent.Edge, error)

// Transcript stores what was said, so a call leaves something behind.
type Transcript interface {
	publish.Publisher[agent.Event]
	Start(ctx context.Context) error
	// Reply stores something the agent wrote rather than said. It is separate from Publish
	// because a written answer is not an agent event: nothing was spoken, so no turn was
	// started and no reply streamed.
	Reply(text string)
	// Close reports nothing, because a transcript that failed to flush its last line is
	// not something the caller who ended the call can do anything about.
	Close()
}

// TranscriptFactory opens the transcript for a session, in the Stream app the session is
// pinned to. A nil factory, or one that declines, means the conversation is simply not kept.
type TranscriptFactory func(ctx context.Context, spec Spec, stream streamapp.Bound, logger *slog.Logger) (Transcript, error)

// ManagerOptions is everything a session needs that is the same for all of them.
type ManagerOptions struct {
	LLM *llmrouter.Router
	// Speech routers are optional for text sessions and native speech-to-speech.
	STT *sttrouter.Router
	TTS *ttsrouter.Router
	// STS is optional, and is what a session naming a speech-to-speech target holds its
	// conversation with instead of the three above. A deployment without one refuses
	// such a session rather than falling back to the cascade unasked.
	STS *stsrouter.Router

	// Edge is required: without it there is no call to join.
	Edge EdgeFactory
	// Transcript is optional.
	Transcript TranscriptFactory
	// AgentLog is the publisher of a session's agent-log rows (AgentLog.For). Nil writes none.
	AgentLog func(*Session) publish.Publisher[Event]
	// Memory is optional. Without it every session starts knowing nothing.
	Memory *metered.Memory
	// MemoryMoves paces moving a claimed guest's memories (MoveGuestMemories). Zero is
	// memoryMovePacing.
	MemoryMoves MemoryMovePacing
	// Knowledge is optional, and is what a session with a namespace looks things up in.
	Knowledge *metered.Knowledge
	// Search is optional, and is what every session finds out what is true now with.
	Search *searchrouter.Router
	// Drawings is optional, and is where a session whose config names an image target queues
	// the pictures it is asked for, to be drawn after the turn and posted into its conversation.
	Drawings *imagejobs.Service
	// Classifier is optional, and is what a session with a guardrail asks whether a turn
	// may be answered. Without it a session declaring a guardrail that needs one is
	// refused rather than held unguarded.
	Classifier *decisionrouter.Router
	// FlowJudge is the Classifier target every agent's flow controller asks in place of a
	// language model. Empty keeps the language model.
	FlowJudge string
	// AudioFloor is optional, and is the chorus-asr model an agent's flow controller asks as
	// its own floor control says (Spec.FloorControl), or FloorControlDefault where it chose
	// none. Without one no session asks about turns.
	AudioFloor *audiofloor.Client
	// FloorControlDefault is what controls the floor of an agent that chose no floor control
	// of its own (config.Agent.FloorControlDefault): empty, the flow controller, or
	// store.FloorControlChorusASR, chorus-asr at the server's default point when AudioFloor
	// is set, and nothing when it is not (FloorControlOf). An agent's own choice wins.
	FloorControlDefault string
	// Phone is optional, and is what a session with a number transfers through.
	Phone *phone.Service
	// SpeculativeReplies has every agent start its reply before the flow controller has
	// ruled on the words, and hold it until the ruling says to answer.
	SpeculativeReplies bool
	// UnifiedReplies has the conversation model rule on a settled turn in its reply.
	UnifiedReplies bool
	// Stream says which Stream app, and with which credential, each session acts in. It
	// is optional: without it a session has no app, and anything needing one fails where
	// it needs it, as it does on a deployment with no Stream credentials.
	Stream *streamapp.Clients
	// Conversations is optional, and is the persistent text store a caller already holds.
	// Without one the manager opens its own over the configured outbox directory.
	Conversations *persistent.Service

	Store *store.Store
	// Policies is what each session's tool output retention is held to: the app's and the
	// organization's, which its agent config can shorten and not lengthen. Nil holds it to
	// the agent config alone.
	Policies *policy.Enforcer
	Live     *live.Client
	// Pricer and Writer are the process's price list and usage writer, for what a session
	// records of its own rather than through a router or internal/metered, such as the time
	// it runs; memory and knowledge record through the recorders they are built with. Nothing
	// reads them yet. Nil prices nothing, and gives each such recorder a writer of its own.
	Pricer pricing.Pricer
	Writer *routing.Writer
	// Directory is where this node says which sessions it is running, so the deployment's
	// other nodes can forward what only this one can answer. Nil keeps a session
	// reachable on this node alone.
	Directory *node.Directory
	// TurnLogger is where each turn a session takes is logged, one TurnLine at info once it
	// is over. Nil, or one that does not log info, logs none.
	TurnLogger *slog.Logger
	// Connectors is what a session opens its agent config's connector bindings with. Zero,
	// as on a deployment with connectors off, opens none: a required binding fails the
	// session, and an optional one is reported unavailable.
	Connectors Connectors
	// Sandboxes makes each session's sandbox, billed from when it is made until it is deleted.
	// Nil makes them unlabelled, on Daytona's default lifecycle, billed through a recorder of
	// the manager's own on Writer, as runtime is.
	Sandboxes *metered.Sandboxes
	// SandboxLimits says what sandbox each session's organization may have, and bounds how many
	// of them run at once. Nil bounds nothing.
	SandboxLimits *policy.Enforcer
	// ResumeHistories are the app and organization policies a session's resume_history
	// falls back to where its own and its config's say nothing. Nil leaves those two alone.
	ResumeHistories ResumeHistories
	// SandboxBroker is the code_sandbox.broker setting: what holds a connection's credential for
	// code in a sandbox, metered.SandboxSecretsBroker or egress.BrokerName.
	SandboxBroker string
	// SandboxProxy is the store, URL and CA certificate of egress.BrokerName's proxy; the
	// session fills in the rest.
	SandboxProxy egress.BrokerOptions
	// SandboxSecretPrefix is the code_sandbox.secret_prefix setting, which names this router's
	// environment in every credential a broker leaves with the sandbox provider. A session
	// with a sandbox binding is refused without it.
	SandboxSecretPrefix string
	// GuardrailHTTP posts a webhook guardrail's checks. Nil is the guardrail's own default,
	// egress's client, which dials public addresses alone; tests pass one that reaches their
	// local receiver.
	GuardrailHTTP *http.Client
	// DetachedGrace is how long a persistent text session outlives its last watcher.
	// Zero is defaultDetachedGrace.
	DetachedGrace time.Duration
	Logger        *slog.Logger
	// Permissions decides the features of a session an end user's device opened, and of one a
	// scheduled run opened for a device's task.
	Permissions *permission.Checker
}

// defaultDetachedGrace is long enough to finish a connector login in another tab, or to leave
// the page a conversation is on and come back to it.
const defaultDetachedGrace = 5 * time.Minute

// Manager owns the sessions this process is running.
type Manager struct {
	// forkReadLogs throttles the line a reopened fork whose parent's channel cannot be read
	// logs, to once a minute per app: every reopen of its forks would say so.
	forkReadLogs quota.Throttle

	// hookPins are the apps hooks came from, by the call or channel they named.
	hookPinsMu sync.Mutex
	hookPins   map[string]hookPinned

	// turnLogger is where each session logs its turns, nil when nothing is. turnGrace is how
	// long a finished turn waits for its last model call.
	turnLogger    *slog.Logger
	turnGrace     time.Duration
	conversations *persistent.Service
	options       ManagerOptions
	logger        *slog.Logger
	// outcomes is how each call the router placed ended, which a phone session is refused
	// on when nobody answered. Nil without a store.
	outcomes *outcome.Keeper
	// calls records conversations so they can be found after this process is gone. Nil
	// without a store, in which case a call is only ever what is happening now.
	calls *callRecorder
	// records keeps sessions, turns and what each turn did, which is what an old
	// conversation is read back from. Nil without a store, and never handed an incognito
	// session.
	records sessionRecords
	// invocations logs each connector tool call. Nil without a store or with connectors off,
	// where no session opens a connector.
	invocations *invocationRecorder
	// reviews says what a finished call went like, onto the row calls wrote.
	reviews *reviewer
	// titles names persistent conversations nobody renamed, on the session row and the channel.
	titles *titler
	// cards writes each phone call's episode card into the caller's omni-channel, and reads
	// the person's cards for a session to start with. Nil without a store or Stream clients.
	cards *callCards
	// hosts runs the tools workers host for an agent config. Nil offers none.
	hosts ToolHosts
	// slots caps each connection's connector calls in flight, across every session here.
	slots callSlots
	// concurrencySlots caps concurrent sessions per agent config across routers when Redis
	// is configured; localSlots enforces the same cap in-process when Redis is absent.
	concurrencySlots *concurrency.Slots
	localSlots       map[string]int
	// runtime records how long each session is open. Nil without a store or a writer, where
	// nothing is recorded, though every session is still timed.
	runtime *routing.Recorder
	// sliceEvery is how long a slice of a session's runtime runs. Zero is routing.SliceEvery.
	sliceEvery time.Duration

	mu       sync.Mutex
	sessions map[Key]*Session
	// opening is the set of ids that a Create is still opening, so a second Create of one of them is refused until the first returns.
	opening map[Key]struct{}
	// kickScheduler wakes the scheduled-task worker after a scheduling tool
	// makes or changes a task (SetSchedulerKick); nil where no worker runs.
	kickScheduler func()
	// templates sends WhatsApp templates for a thread. It is set with SetWhatsAppTemplates; while it
	// is nil, no session offers the tool.
	templates WhatsAppTemplates
	closed    bool
	// stopping is set as Shutdown starts.
	stopping atomic.Bool
	// closing counts the sessions taken off the map whose Close has not returned. They are
	// still writing how they ended, so a draining router waits on them and Shutdown keeps
	// the recorders open for them (ended).
	closing int
	// closingKeys are the ids of those sessions, by how many of them each names: a stop that
	// finds no session held must not end the row of one still writing how it ended (CloseRow).
	closingKeys map[Key]int
	ended       sync.WaitGroup
	// retiring holds the sessions retired (Retire) until they are closed (CloseRetired), or a
	// look at them finds them ended.
	retiring map[*Session]struct{}
}

// SetSchedulerKick hands the manager the scheduled-task worker's wake-up, so
// a task the agent makes or changes is claimed without waiting for the
// worker's next look at the store. Sessions opened from now on use it.
func (m *Manager) SetSchedulerKick(kick func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kickScheduler = kick
}

// NewManager validates the options and returns a Manager. It starts nothing.
func NewManager(options ManagerOptions) (*Manager, error) {
	// A missing checker stops the router at start. Without this check the router would fail on a device's first request.
	if options.Permissions == nil {
		return nil, errors.New("session: a permission checker is required")
	}
	if options.SandboxBroker == egress.BrokerName && options.SandboxProxy.Store == nil {
		return nil, errors.New("session: the proxy sandbox broker needs the store the egress proxy reads")
	}
	if options.LLM == nil {
		return nil, errors.New("session: an llm router is required")
	}
	if options.Edge == nil {
		return nil, errors.New("session: an edge factory is required")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.DetachedGrace == 0 {
		options.DetachedGrace = defaultDetachedGrace
	}

	manager := &Manager{
		hookPins:      map[string]hookPinned{},
		options:       options,
		logger:        options.Logger,
		sessions:      map[Key]*Session{},
		opening:       map[Key]struct{}{},
		closingKeys:   map[Key]int{},
		localSlots:    map[string]int{},
		conversations: options.Conversations,
	}
	if options.Live != nil && options.Live.Redis() != nil {
		manager.concurrencySlots = concurrency.New(options.Live.Redis(), nil)
	}
	if options.Conversations != nil && options.Store != nil {
		keepBranches(options.Conversations, options.Store)
	}
	if options.TurnLogger != nil && options.TurnLogger.Enabled(context.Background(), slog.LevelInfo) {
		manager.turnLogger, manager.turnGrace = options.TurnLogger, turnLogGrace
	}
	// Once, here, rather than for each session it would have ruled: the router runs, and the
	// flow controller rules every floor that chose nothing, as it would with no default.
	if options.FloorControlDefault == store.FloorControlChorusASR && options.AudioFloor == nil {
		options.Logger.Warn("agent.floor_control_default (ROUTER_FLOOR_CONTROL_DEFAULT) is stream/chorus-asr, and this router has " +
			"no chorus-asr server (ROUTER_CHORUS_ASR_URL): the flow controller rules the floor of every agent that chose none")
	}
	// written is the recorder behind records, which titles are written through too.
	var written *sessionRecorder
	if options.Store != nil {
		// Read only: the phone service's keeper is what counts calls, so this one names no vendors.
		manager.outcomes = outcome.NewKeeper(options.Store, time.Now, nil, options.Logger)
		written = newSessionRecorder(options.Store, options.Logger)
		manager.records = written
		manager.calls = &callRecorder{records: written}
		manager.reviews = newReviewer(options.LLM, options.Store, written, options.Logger)
		if options.Connectors.Transports != nil {
			manager.invocations = newInvocationRecorder(options.Store, options.Logger)
		}
	}
	manager.titles = newTitler(options.LLM, written, options.Logger)
	manager.cards = newCallCards(options.Store, manager.outcomes, options.Stream, options.Logger)
	switch {
	case options.Writer != nil:
		manager.runtime = routing.NewRecorderOn(routing.Runtime, options.Writer, options.Pricer, options.Logger)
	case options.Store != nil || options.Live != nil:
		manager.runtime = routing.NewRecorder(routing.Runtime, options.Store, options.Live, options.Pricer, options.Logger)
	}
	if options.Sandboxes == nil {
		// On runtime's writer, so Shutdown drains the sandboxes' last slices with runtime's.
		var recorder *routing.Recorder
		if manager.runtime != nil {
			recorder = manager.runtime.For(routing.Sandbox)
		}
		manager.options.Sandboxes = metered.NewSandboxes(metered.SandboxesOptions{Recorder: recorder, Logger: options.Logger})
	}
	return manager, nil
}

// owner is who a session's own time is billed to, its runtime and its sandbox's, and the region
// the sandbox runs in.
func owner(spec Spec) routing.Owner {
	return routing.Owner{
		CustomerID:  spec.CustomerID,
		Attribution: spec.Attribution,
		Caller:      spec.Caller,
		AgentID:     spendingAgent(spec),
		CallID:      spec.CallID,
		Region:      spec.Region,
		Tags:        spec.Tags,
	}
}

// runtimeProvider is who runtime rows are billed under: the deployment itself, which no
// vendor prices.
const runtimeProvider = "stream"

// startRuntime starts timing a session about to open, billed as what holds it: text or voice,
// in the session's region.
func (m *Manager) startRuntime(spec Spec) *routing.Slices {
	mode := store.ModalityVoice
	if spec.Text {
		mode = store.ModalityText
	}
	return routing.StartSlices(routing.SliceOptions{
		Recorder: m.runtime,
		Config:   routing.ProviderConfig{Provider: runtimeProvider, Model: mode, Region: spec.Region},
		Owner:    owner(spec),
		Kind:     string(routing.Runtime),
		ID:       spec.ID,
		Every:    m.sliceEvery,
	})
}

// newSession is the session spec opens, timed from now by runtime, which every session is
// given so that none is open unbilled.
func (m *Manager) newSession(ctx context.Context, spec Spec, conv *persistent.Conversation, skills harness.Skills, opening time.Time, runtime *routing.Slices) *Session {
	// The files a fork carried are pinned and kept below, and are not the session's to hand
	// on: a spec read off it (a fork, a reopen) reads its own files by their owner.
	held := spec
	held.Documents = nil
	created := &Session{
		ctx:       context.WithoutCancel(ctx),
		persisted: conv,
		id:        spec.ID,
		spec:      held,
		// Postgres keeps microseconds. The live session sorts by the same instant as its
		// row, or a cursor taken from one would hand the other back on the next page.
		created:       opening.Truncate(time.Microsecond),
		began:         time.Now(),
		logger:        m.logger,
		watchers:      map[uint64]*watcher{},
		detachedGrace: m.options.DetachedGrace,
		state:         Starting,
		modality:      store.ModalityVoice,
		runtime:       runtime,
		runtimeMode:   store.ModalityVoice,
		skills:        skills,
		moving:        make(chan struct{}, 1),
	}
	created.usePublishers(m.options.AgentLog)
	if spec.Text {
		created.modality = store.ModalityText
		created.runtimeMode = store.ModalityText
	}
	if m.turnLogger != nil {
		created.turnLog = newTurnLog(m.turnLogger, m.turnGrace, scopeOf(held), created.Voicing)
	}
	return created
}

// channelTeam is the Chat team a session's agent channels are made in. An app that keeps each
// team's agent configs to its own users keeps their channels in the config's team too, so
// that Chat shows them to that team's users alone. A config of no team asks nothing.
func (m *Manager) channelTeam(ctx context.Context, spec Spec) (string, error) {
	if spec.ConfigTeam == "" || m.options.Store == nil {
		return "", nil
	}
	settings, err := m.options.Store.Apps.GetSettings(ctx, spec.CustomerID)
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("%w: %w", ErrAppSettingsUnreadable, err))
	}
	if !settings.AgentTeamsChecked() {
		return "", nil
	}
	return spec.ConfigTeam, nil
}

// resolveThreadChannel keeps every session but the customer's backend out of a thread channel
// (internal/channelbridge), and binds the backend's own text session there. An unset kind counts as a device.
func (m *Manager) resolveThreadChannel(ctx context.Context, spec *Spec) (_ context.Context, barredChannel string) {
	keyed := spec.KeyedAgentID()
	folded := strings.ToLower(strings.TrimSpace(keyed))
	if m.options.Store == nil || spec.ConversationID != "" || !strings.HasPrefix(folded, persistent.ThreadChannelPrefix) {
		return ctx, ""
	}
	cid := streamapp.AgentChannelType + ":" + keyed
	serverSide := spec.CallerKind.IsServer()
	thread, err := m.options.Store.ChannelThreads.Get(ctx, folded)
	if err != nil && !errors.Is(err, store.ErrNoChannelThread) {
		// Whether it is a thread channel is not known, so a device is kept out of it.
		m.logger.Error("could not tell whether an agent id names a thread channel", "channel", keyed, "error", err)
		if !serverSide {
			return ctx, cid
		}
		return ctx, ""
	}
	if err != nil || thread.CustomerID != spec.CustomerID {
		return ctx, ""
	}
	if !serverSide {
		return ctx, cid
	}
	// The backend opens the thread channel by its exact id, as at base.
	if !spec.Text || !spec.PersistConversation || keyed != thread.ChannelID {
		return ctx, ""
	}
	spec.ConversationID = thread.CID()
	spec.Thread = true
	// A resumed conversation names its own agent (Spec.Normalize).
	spec.AgentID = ""
	return persistent.RouterOpensThread(ctx, spec.ConversationID), ""
}

// CheckVoiceModels refuses a normalized spec whose transcriber or voice could never start, as Create
// does: an stt that names no model or shortcut of this deployment, or one that serves only
// recordings, and then a tts that names no model or shortcut. A caller can check it before it
// rings anyone. A spec in writing or on a speech-to-speech model opens neither and passes.
func (m *Manager) CheckVoiceModels(spec Spec) error {
	if spec.Text || spec.Native() {
		return nil
	}
	if m.options.STT != nil {
		if err := agent.CheckSTTStart(m.options.STT, spec.STTTarget); err != nil {
			return err
		}
	}
	if m.options.TTS != nil {
		return agent.CheckTTS(m.options.TTS, spec.TTSTarget)
	}
	return nil
}

// Create joins a call and returns the session running it.
//
// The agent is joined before this returns, so a caller that gets a session back has one
// that is already listening. A failure anywhere unwinds what was opened: a half-joined
// session would hold a model session and a place in a call that nobody holds a handle to.
func (m *Manager) Create(ctx context.Context, spec Spec) (_ *Session, failure error) {
	if spec.Origin == "" {
		return nil, stack.Wrap(errNoOrigin)
	}
	began := time.Now()
	generated := spec.ID == ""
	ctx, barredChannel := m.resolveThreadChannel(ctx, &spec)
	if err := spec.Normalize(); err != nil {
		return nil, stack.Wrap(err)
	}
	if spec.Attribution.APIKey == "" {
		spec.Attribution = routing.AttributionFrom(ctx)
	}
	required, err := m.options.Policies.DataPolicy(ctx, spec.CustomerID)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("session: reading the app's data policy: %w", err))
	}
	spec.HIPAA = spec.HIPAA || required.NeedsBAA()
	spec.Attribution = spec.Attributed()
	if err := m.covered(ctx, spec); err != nil {
		return nil, err
	}
	spec.opener, _ = routing.ClientFrom(ctx)
	categories, err := usage.WithTeam(spec.Attribution.UsageCategories, spec.Team)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("session: counting the session under team %q: %w", spec.Team, err))
	}
	spec.Attribution.UsageCategories = categories
	spec.Attribution.SessionID = spec.ID
	if spec.within != nil {
		// What an inline subagent spends is its parent's session's.
		spec.Attribution.SessionID = spec.within.parent.ID()
	}
	// The check reads the merged spec, and Spec.features tells the features of the agent config
	// from all the others.
	if spec.Reopened.IsZero() {
		spec.BackendOpened = !DeviceKind(spec.CallerKind)
		spec.ServerOpened = spec.CallerKind.IsServer()
	}
	if err := m.checkPermissions(ctx, &spec); err != nil {
		return nil, err
	}
	// Refuse unsupported voice modes before opening a call or persistent resource.
	if spec.Native() && m.options.STS == nil {
		return nil, stack.Wrap(notConfigured(errors.New("session: this deployment routes no speech-to-speech model")))
	}
	if !spec.Text && !spec.Native() {
		if m.options.STT == nil {
			return nil, stack.Wrap(notConfigured(errors.New("session: an stt router is required for voice sessions")))
		}
		if m.options.TTS == nil {
			return nil, stack.Wrap(notConfigured(errors.New("session: a tts router is required for voice sessions")))
		}
		if err := m.CheckVoiceModels(spec); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, stack.Wrap(errors.New("session: the manager is shut down"))
	}
	key := Key{spec.CustomerID, spec.ID}
	held, live := m.sessions[key]
	_, reserved := m.opening[key]
	if m.heldByAnother(spec.CustomerID, spec.ID) || reserved || live && !replaces(spec, held) {
		m.mu.Unlock()
		return nil, stack.Wrap(ErrSessionExists)
	}
	// The id stays taken until this Create returns, so a second Create of it is refused here. Two
	// Creates that both got further would both write the session's row, and the loser's close
	// would close the winner's.
	m.opening[key] = struct{}{}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.opening, key)
		m.mu.Unlock()
	}()
	// The id is the row's primary key whoever owns it, so one somebody already used would
	// write this session over theirs. A reopened one is the same session, its owner checked
	// by whoever reopened it. One generated just now is a UUIDv7 nobody has, and asking every
	// shard about it would refuse the session whenever any one of them is down.
	if m.options.Store != nil && spec.Reopened.IsZero() && !generated {
		taken, err := m.options.Store.Sessions.Exists(ctx, spec.ID)
		if err != nil {
			return nil, stack.Wrap(err)
		}
		// A session's channel is named after it, and a thread channel's id is taken by the
		// external thread it holds. Compared case-folded, as resolveThreadChannel does.
		if folded := strings.ToLower(spec.ID); !taken && strings.HasPrefix(folded, persistent.ThreadChannelPrefix) {
			// Why: to an end user's device every id shaped like a thread channel's is taken, so
			// the answer does not tell it whether a thread channel has the id. Counted only
			// where that changes the answer: an id no thread channel has.
			probe := endUserKind(spec) && threadShaped(folded)
			if probe && ThreadSessionIDsSwitch.On(spec.CustomerID) {
				ThreadSessionIDsSwitch.Applies(spec.CustomerID, "CreateSession")
				taken = true
			} else {
				_, err := m.options.Store.ChannelThreads.Get(ctx, folded)
				if err != nil && !errors.Is(err, store.ErrNoChannelThread) {
					return nil, stack.Wrap(err)
				}
				taken = err == nil
				if probe && !taken {
					ThreadSessionIDsSwitch.Applies(spec.CustomerID, "CreateSession")
				}
			}
		}
		if taken {
			return nil, stack.Wrap(ErrSessionExists)
		}
	}
	// Before anything is joined or paid for: a vendor often says a call was busy before its
	// session opens.
	if err := m.unanswered(ctx, spec); err != nil {
		return nil, err
	}

	if m.records != nil && !spec.Incognito {
		floor, err := m.options.Policies.ToolOutputRetention(ctx, spec.CustomerID)
		if err != nil {
			m.logger.Warn("could not read the tool output retention, keeping none",
				"app_id", spec.CustomerID, "session", spec.ID, "error", err)
		}
		spec.ToolOutputRetention = floor.Shorter(spec.ToolOutputRetention)
	}
	loading := newToolLoading(spec)
	endpoint := "CreateSession"
	switch {
	case !spec.Reopened.IsZero():
		endpoint = "ResumeSession"
	case spec.ForkedFrom != "":
		endpoint = "ForkSession"
	}
	if ungrouped := loading.ungrouped(spec.Tools, endpoint); len(ungrouped) > 0 {
		// A conversation carried on from its row was opened with the tools its config named
		// then. One the config no longer names is left out rather than ending the conversation.
		if spec.Reopened.IsZero() {
			return nil, stack.Wrap(fmt.Errorf("%w %q", ErrToolNotConfigured, quote.Value(strings.Join(ungrouped, ", "))))
		}
		if !loading.configured {
			spec.Tools = nil
		} else {
			spec.Tools = slices.DeleteFunc(slices.Clone(spec.Tools), func(tool harness.Tool) bool { return !loading.grouped(tool.Name) })
		}
	}

	// Enforce max_concurrent before opening Stream channels or taking call holds so refused
	// requests leave no orphaned resources. Only a request that may free a predecessor's slot
	// via takeOver or supersede defers rejection until after those run.
	releaseSlot, slotTaken := m.takeSessionSlot(ctx, spec)
	if !slotTaken && !(spec.PersistConversation && spec.ConversationID != "") && !m.hasSameSeat(spec) {
		return nil, stack.Wrap(ErrConcurrencyLimited)
	}
	slotHeldBySession := false
	defer func() {
		if slotTaken && !slotHeldBySession {
			releaseSlot()
		}
	}()

	// The Stream app the session acts in is settled once, before anything is done there,
	// and the whole session keeps it: its call, its transcript and the rows it writes.
	stream, err := m.stream(ctx, spec, generated && spec.ownCall)
	if err != nil {
		return nil, err
	}
	spec.StreamApp = stream.Identity.StreamApp
	if err := m.keepable(ctx, spec, stream); err != nil {
		return nil, refusedAtStart(spec, began, err)
	}
	if err := m.callable(ctx, spec, stream); err != nil {
		return nil, stack.Wrap(refusedAtStart(spec, began, err))
	}
	// In app mode a session with no Stream app at all is pinned to none, rather than left
	// unpinned, which reads as the deployment's own app and would let that app's hooks and
	// backfill claim it.
	if stream.Client == nil && m.options.Stream != nil && m.options.Stream.PerApp() {
		spec.StreamApp = store.ForeignStreamApp
	}

	var remembering *metered.Memory
	// The memory settings a conversation is kept under are the ones asked for, so one opened
	// before memory was turned off below, under the same settings, still opens.
	scope := spec.conversationScope()
	if spec.Memory.UserID != "" {
		if m.options.Memory == nil {
			return nil, stack.Wrap(ErrNoMemory)
		}
		if cmp.Or(spec.Region, pricing.DefaultRegion) != pricing.DefaultRegion {
			return nil, stack.Wrap(ErrMemoryRegion)
		}
		remembering = m.options.Memory
	}
	// Why: the memory store reads "*" in a filter as any value, so it refuses to recall, list
	// or delete under a user id holding one (mem0 refuseWildcards), while a write still goes
	// through. Memories kept under such an id could never be read back or deleted, so the
	// session opens without memory instead.
	if wildcardMemoryUser(spec.Memory.UserID) {
		m.logger.WarnContext(ctx, `a session whose memory user id contains "*" opens without memory`,
			"app_id", spec.CustomerID, "session", spec.ID)
		spec.Memory, spec.unremembered, remembering = MemorySpec{}, scope, nil
	}
	// Set over whatever a forked spec was copied with: the app's setting is read now.
	if spec.ChannelTeam, err = m.channelTeam(ctx, spec); err != nil {
		return nil, err
	}

	opened := false
	// The agent joins agent:<id>, and calls are placed and people brought into it.
	named := spec.Reopened.IsZero() && !generated && !spec.MintedID
	var hold *callHold
	claim := func() (func(), error) {
		hold = &callHold{end: m.callLost}
		return m.claimCall(ctx, spec, named, hold.lose)
	}
	releaseCall, err := claim()
	if err != nil {
		return nil, err
	}
	defer func() {
		if !opened {
			releaseCall()
		}
	}()
	if cid, by, handed := m.handedOut(ctx, spec, stream); handed {
		spec.ConversationID, spec.Dispatched, spec.HandedOutBy = cid, true, by
		ctx = persistent.RouterOpensDispatched(ctx, cid)
	}
	ctx = persistent.WithCallerKind(ctx, spec.CallerKind)
	var conv *persistent.Conversation
	var releaseConv func()
	var previous []llm.Message
	if m.options.ResumeHistories != nil {
		spec.ResumeHistory = spec.ResumeHistory.Over(m.options.ResumeHistories.ResumeHistory(ctx, spec.CustomerID))
	}
	reading, err := m.restoring(ctx, spec)
	if err != nil {
		return nil, err
	}
	if spec.PersistConversation {
		service, err := m.Conversations()
		if err != nil {
			return nil, stack.Wrap(err)
		}
		// A channel OpenInApp refuses, such as a thread channel a request named, takes over
		// no session that holds it.
		if spec.ConversationID != "" && persistent.Openable(ctx, spec.ConversationID) {
			m.awaitRetiring(ctx, spec.CustomerID, spec.ConversationID)
			m.takeOver(ctx, service, OwnerOf(spec), spec.ConversationID, spec.Thread)
		}
		var truncated bool
		open := service.OpenInApp
		cid := spec.ConversationID
		// A new conversation is held on a channel named after its session.
		if cid == "" {
			open, cid = service.CreateInApp, streamapp.AgentChannelType+":"+spec.ID
		}
		// The session's branch switches are kept under its id, and one a router left unfinished
		// is finished as the conversation opens.
		conv, previous, truncated, err = open(persistent.WithAgentName(persistent.WithSession(reading, spec.ID), spec.AgentIDName), spec.StreamApp, spec.CustomerID, spec.AgentID, cid, spec.Caller.UserID, spec.UserID, spec.Custom, spec.ChannelTeam, scope)
		if errors.Is(err, streamapp.ErrReadOnly) {
			return nil, ErrConversationReadOnly
		}
		if unkept := unkeptIn(err, m.options.Stream != nil && m.options.Stream.PerApp()); unkept != nil {
			return nil, stack.Wrap(unkept)
		}
		if err != nil {
			return nil, stack.Wrap(err)
		}
		// A conversation is kept where it was first written, and a session resuming it
		// acts there too, whichever app its customer acts in now.
		if kept := conv.StreamApp(); kept != spec.StreamApp && m.options.Stream != nil {
			if stream, err = m.options.Stream.ForApp(ctx, spec.CustomerID, kept); err != nil {
				conv.Release()
				if errors.Is(err, streamapp.ErrReadOnly) {
					return nil, ErrConversationReadOnly
				}
				return nil, stack.Wrap(err)
			}
			spec.StreamApp = kept
			releaseCall()
			if releaseCall, err = claim(); err != nil {
				conv.Release()
				return nil, err
			}
		}
		spec.ConversationID, spec.MembersShared = conv.CID(), conv.Shared()
		conv.ShowTools(spec.VisibleTools)
		conv.Moderate(spec.Moderation)
		// A resume was deliberately not given an agent id, because only the conversation
		// knows the one its transcript was written under.
		spec.AgentID = conv.Agent()
		spec.ContextTruncated = truncated
		conv.DescribeTools(toolDisplays(spec.Tools))
		// A fork opens an empty channel of its own and then reads the parent's, so the model
		// carries on from what was said while the transcripts stay separate. The parent's
		// half goes first because it happened first.
		if spec.Recall != nil && spec.Recall.Messages == nil {
			recalled, cut, err := service.ContextForCaller(reading, spec.CustomerID,
				spec.Recall.AgentID, spec.Recall.ConversationID, spec.Caller.UserID)
			switch {
			case err != nil && !spec.Reopened.IsZero():
				if m.forkReadLogs.Due(spec.CustomerID, time.Minute) {
					m.logger.WarnContext(ctx, "could not read a reopened fork's parent conversation; it goes on without its parent's turns",
						"session", spec.ID, "conversation", spec.Recall.ConversationID, "error", err)
				}
			case err != nil:
				conv.Release()
				return nil, stack.Wrap(fmt.Errorf("session: reading the conversation being forked: %w", err))
			default:
				previous = append(recalled, previous...)
				spec.ContextTruncated = spec.ContextTruncated || cut
			}
		}
		// A Create that fails after its session exists closes the session, and that close already
		// releases the conversation (created.closers). This defer runs after it. releaseConv runs
		// once, since somebody may have reopened the conversation after the first release and a
		// second release would let go of the reopened one.
		releaseConv = sync.OnceFunc(conv.Release)
		defer func() {
			if !opened {
				releaseConv()
			}
		}()
	} else if spec.ConversationID != "" {
		service, err := m.Conversations()
		if err != nil {
			return nil, stack.Wrap(err)
		}
		// A call on a conversation writes its words into the conversation's channel, which
		// is only there in the app the conversation is kept in.
		if !spec.Text {
			if err := m.sameApp(ctx, service, spec); err != nil {
				return nil, err
			}
		}
		var truncated bool
		previous, truncated, spec.MembersShared, err = service.SharedContextForCaller(reading, spec.CustomerID, spec.AgentID, spec.ConversationID, spec.Caller.UserID, spec.UserID)
		if unkept := unkeptIn(err, m.options.Stream != nil && m.options.Stream.PerApp()); unkept != nil {
			return nil, stack.Wrap(unkept)
		}
		if err != nil {
			return nil, stack.Wrap(err)
		}
		spec.ContextTruncated = truncated
	}
	if spec.Recall != nil && spec.Recall.Messages != nil {
		previous = append(append([]llm.Message(nil), spec.Recall.Messages...), previous...)
	}
	// History the caller kept itself goes where a resumed conversation's goes, and only
	// there: it is never written down as turns, a transcript or Chat messages.
	if len(spec.History) > 0 {
		previous = append(persistent.Supplied(spec.History), previous...)
	}
	m.supersede(spec)
	m.think(ctx, &spec)

	if !slotTaken {
		if releaseSlot, slotTaken = m.takeSessionSlot(ctx, spec); !slotTaken {
			return nil, stack.Wrap(ErrConcurrencyLimited)
		}
	}

	// Before the call is joined, so a required connector that cannot be used refuses the
	// session rather than leaving it without the tools it was configured to need.
	connectors, connectorTools, connectorsUnavailable, err := m.attachConnectors(ctx, &spec)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !opened && connectors != nil {
			connectors.Close()
		}
	}()

	skills, err := m.skills(ctx, spec)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	box, withheld, err := m.box(ctx, spec, connectors)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	line, err := m.line(ctx, spec)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	opening := time.Now().UTC()
	if !spec.Reopened.IsZero() {
		opening = spec.Reopened.UTC()
	}
	// A session that fails to open is not billed for the time it spent trying.
	runtime := m.startRuntime(spec)
	defer func() {
		if !opened {
			runtime.Cancel()
		}
	}()
	created := m.newSession(ctx, spec, conv, skills, opening, runtime)
	if withheld != nil {
		created.logOnly.Publish(*withheld)
	}
	created.loading = loading
	created.closers = append(created.closers, func() {
		// Sessions are closed one after another as the router stops, and a Redis that does not
		// answer would have each wait. A hold not taken back lapses.
		if m.stopping.Load() {
			goroutine.Go(context.WithoutCancel(ctx), releaseCall)
			return
		}
		releaseCall()
	})
	// A session held ends where it closes (Session.counted); one never held ends here,
	// unless it was turned away for a router shutting down or for an id that another
	// customer's session holds: neither is a session that failed.
	turnedAway := false
	startup := newStartup(spec, began)
	defer func() {
		if !opened && !turnedAway {
			endCounter(createFailure(failure)).Inc()
			startup.Failed()
		}
	}()
	fail := func() {
		runtime.Cancel()
		created.Close()
	}
	created.toolCalls.approves = created.approves
	created.toolCalls.titles = created.toolTitle
	// The kept steps are titled as the live events are, from every tool the session offers:
	// the workers' join the caller's below, after the conversation was told the caller's.
	if conv != nil {
		conv.TitleTools(created.toolTitle)
	}
	created.tools = newBridge(
		time.Duration(spec.ToolTimeoutMs)*time.Millisecond,
		spec.Tools,
		created.askTool,
	)

	// The built-in tools are this process's to run rather than the caller's. They go
	// after the caller's so a caller cannot quietly replace a transfer, and the agent
	// drops whichever of them nothing on this call can carry out.
	tools := append([]harness.Tool(nil), spec.Tools...)
	sources := map[string]ToolSource{}
	markTools(sources, tools, ToolFromSession)
	var callers agent.ToolRunner = created.tools
	tools, created.hosted, created.ungroupedWorkerTools = m.hostedTools(spec, loading, created.id, hostedProgress{created}, tools, callers)
	if created.hosted != nil {
		callers = created.hosted
	}
	markTools(sources, tools[len(spec.Tools):], ToolFromWorker)
	tools, callers = moderationTools(spec, stream, tools, callers)
	if line != nil || m.reading(spec) || m.searching(spec) || spec.endsCalls() {
		builtin, err := harness.DefaultTools()
		if err != nil {
			return nil, stack.Wrap(err)
		}
		tools = append(tools, spec.callTools(builtin.Tools, spec.keepsDialOut(line != nil))...)
	}
	// A worker that is not connected, or an SDK that no longer defines a function, leaves
	// the agent without it. The session still opens and does what it can.
	if missing := loading.missing(tools); len(missing) > 0 {
		m.logger.Warn("the agent's tool groups name tools nothing on this session runs; it carries on without them",
			"session", created.id, "config", spec.ConfigID, "tools", missing)
	}

	// A config's plugins and MCP servers are no longer opened, whatever its row still names:
	// connectors replaced them, and a save refuses them.
	spec.ServerInstructions = serverInstructions(connectors.said())
	created.spec.ServerInstructions = spec.ServerInstructions
	var runner agent.ToolRunner = &videoRunner{next: callers, session: created}
	// A session opened without a zone runs in its user's stored one, so the agent's
	// clock line tells the day, and the scheduling tools read dates, in the zone its
	// tasks will run in.
	if user := zoneUser(spec); spec.Timezone == "" && user != "" && m.options.Store != nil {
		if zone, err := m.options.Store.Users.GetTimezone(ctx, spec.CustomerID, user); err == nil && zone != "" {
			spec.Timezone, created.spec.Timezone = zone, zone
		}
	}
	// A user with no zone of their own is in the config's default one, the zone a task they
	// scheduled would take, so the agent's clock line and the scheduling tools agree.
	zone := cmp.Or(spec.Timezone, spec.Scheduling.DefaultTimezone)
	// The scheduling tools are offered inside the connectors:
	// every layer in front passes their names through to here, and a caller that
	// declared one of the names keeps its own.
	if scheduling, offered := m.schedulingRunner(spec, created.id, tools); scheduling != nil {
		tools = append(tools, offered...)
		scheduling.next = runner
		runner = scheduling
		if conv != nil && spec.Phone == nil {
			scheduling.approvals.asksIn(conv)
		}
		scheduling.approvals.changed = created.trackToolCall
		scheduling.approvals.wait = m.options.Connectors.ApprovalWait
		scheduling.approvals.poll = m.options.Connectors.LoginPoll
		scheduling.approvals.permissions = m.options.Permissions
		created.scheduling = scheduling
	}
	templates, offered, err := m.templateRunner(ctx, spec, tools, conv)
	if err != nil {
		// The template tool is optional, so a failed lookup opens the session without it rather
		// than leave the person's message unanswered.
		m.logger.Warn("could not read the WhatsApp templates of a thread's line; the session opens without send_whatsapp_template",
			"session", created.id, "channel", spec.ThreadChannel, "error", err)
		created.templatesUnread = true
	}
	if templates != nil {
		tools = append(tools, offered...)
		templates.next = runner
		runner = templates
		created.templates = templates
	}
	// The dispatcher goes in front, so the names it opened are its own whatever else the
	// session offers.
	if connectors != nil {
		if err := connectorCollision(connectorTools, tools, spec.Tools); err != nil {
			return nil, err
		}
		tools = append(tools, connectorTools...)
		markTools(sources, connectorTools, ToolFromConnector)
		connectors.next = runner
		runner = connectors
		connectors.askIn(conv, created.chose)
		connectors.approvals.changed = created.trackToolCall
		connectors.stepUps = newStepUps(m.options.Connectors.Consents, func(e Event) { created.events.Publish(e) }, m.logger)
		created.connectors = connectors
		created.closers = append(created.closers, connectors.Close, connectors.closeLogins)
	}
	created.connectorsUnavailable = connectorsUnavailable
	created.toolSources = sources
	// Last, so every other tool's name is taken first and a child cannot shadow one.
	tools, runner = m.childAgents(spec, created, tools, runner)
	var spendRound func(string) bool
	if spec.within != nil {
		tools, runner = append(tools, spec.within.tools...), spec.within
		spendRound = spec.within.spend
	}
	if loading.summarises() {
		runner = newProgressiveRunner(runner, created.summarised)
	}
	created.otherTools = slices.Clone(tools[len(spec.Tools):])
	// A thread session that offers no tools is handed its replies as text unless a level set
	// include_tools (Manager.restoring): some providers refuse a request whose history holds
	// tool calls when it defines no tools. Only a thread session gets tool calls with it unset.
	if spec.ResumeHistory.IncludeTools == nil && len(tools) == 0 {
		previous = textOnly(previous)
	}

	var toolStarted func(agent.ToolStarted)
	if conv != nil {
		toolStarted = func(event agent.ToolStarted) { conv.Observe(event) }
	}
	// Only a connector binding's policy names a phrase or lets a call go on after an
	// interruption, and only a caller's or a worker's tool that says so is cancelled by one;
	// a session with neither runs its tools as it always has.
	var toolPolicy func(string) agent.ToolPolicy
	if connectors != nil {
		toolPolicy = connectors.toolPolicy
	}
	toolPolicy = created.toolPolicy(toolPolicy)
	screening, err := m.guardrail(ctx, spec, stream.Identity)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	if spec.Memory.UserID != "" && !spec.Incognito {
		// After the agent closed, so the memory writer has handed over all it was going to.
		created.closers = append(created.closers, func() {
			ending, done := context.WithTimeout(context.WithoutCancel(created.ctx), memoryMoveWrite)
			defer done()
			m.requeueClaimedGuest(ending, spec)
		})
	}
	closeScreening := func() {
		if err := screening.Close(); err != nil {
			m.logger.Error("could not close the guardrail",
				"session", created.id, "error", err)
		}
	}
	if screening != nil {
		created.closers = append(created.closers, closeScreening)
	}
	// The agent is built again whenever voice starts or stops, with everything wired up
	// here. A text session joins nothing, so no edge is opened for it: everything downstream
	// treats a missing edge as the conversation having no call rather than as a failure.
	created.supersede = m.supersede
	created.end = func(reason EndReason) { m.end(created, reason) }
	created.inVoice = !spec.Text
	created.maxDuration = spec.Limits.EffectiveMaxDuration()
	created.idle.timeout = spec.Limits.EffectiveMaxIdleTimeout()
	created.endCall = m.callEnder(stream)
	created.machine.unreported = func() {
		if reader := created.machine.reader; reader != nil {
			reader.bound()
			return
		}
		m.Machine(OwnerOf(created.Spec()).CustomerID, created.id, phone.MachineUnknown)
	}
	// Only a placed call is read: a person who rings in must never be taken for a machine.
	if spec.Voicemail != nil && spec.Phone != nil && spec.Phone.VendorCallID != "" && m.options.Phone != nil {
		m.readsMachines(ctx, created, spec)
	}
	created.think = m.think
	created.build = func(ctx context.Context, spec Spec) (*agent.Agent, error) {
		var edge agent.Edge
		switch {
		case spec.Text:
		case spec.Edge != nil:
			edge = spec.Edge
		default:
			if err := m.callable(ctx, spec, stream); err != nil {
				return nil, stack.Wrap(err)
			}
			opened, err := m.options.Edge(ctx, spec, stream, m.logger)
			if err != nil {
				return nil, stack.Wrap(err)
			}
			edge = opened
		}
		// What controls the floor: the spec's own choice, else the router's default.
		ruling := m.floorControl(spec)
		// Only a session on a phone line is offered transfer, so only one asks the database.
		var outside bool
		if line != nil {
			read, err := m.readsOutsideText(ctx, spec)
			if err != nil {
				return nil, err
			}
			outside = read
		}
		return agent.New(agent.Options{
			OnToolStarted: toolStarted,
			OnHeard:       created.heardCaller,
			ToolPolicy:    toolPolicy,
			Edge:          edge,
			Text:          spec.Text,
			Instructions:  spec.prompt(),
			Timezone:      zone,
			CustomerID:    spec.CustomerID,
			Attribution:   spec.Attribution,
			Caller:        spec.Caller,
			AgentID:       spendingAgent(spec),
			ConfigID:      spec.ConfigID,
			CallID:        spec.CallID,
			Region:        spec.Region,
			Tags:          spec.Tags,
			LLM:           m.options.LLM,
			LLMTarget:     spec.LLMTarget,
			LLMFallbacks:  spec.LLMFallbacks,
			LLMDataPolicy: spec.LLMDataPolicy,
			STT:           m.options.STT,
			STTTarget:     spec.STTTarget,
			TTS:           m.options.TTS,
			TTSTarget:     spec.TTSTarget,
			// Every router the deployment has is handed over, whichever pipeline the session
			// starts on, so it can be moved onto the other one mid-call.
			STS:                m.options.STS,
			STSTarget:          spec.STSTarget,
			SubagentTarget:     spec.SubagentTarget,
			ControllerTarget:   spec.ControllerTarget,
			Judge:              m.options.Classifier,
			JudgeTarget:        m.options.FlowJudge,
			AudioFloor:         m.options.AudioFloor,
			AudioFloorMode:     m.floorMode(created.id, ruling),
			EndOfTurn:          EndOfTurnOf(ruling),
			Skills:             skills,
			Telephony:          line,
			Destinations:       spec.destinations(),
			Ender:              m.ender(created, spec, stream),
			EndCallWhen:        spec.endCallWhen(),
			Keypad:             spec.keypad(),
			ToolRunner:         runner,
			CallersTool:        created.callersTool(spec),
			Tools:              created.offering(spec.Tools),
			Sandbox:            box,
			Publish:            publisher(conv),
			Tasks:              spec.Tasks,
			Duplex:             spec.duplex(),
			VideoSource:        spec.VideoSource,
			VideoMaxFrames:     spec.VideoMaxFrames,
			Voice:              spec.Voice,
			LanguageHints:      spec.LanguageHints,
			Keyterms:           spec.Keyterms,
			MaxTokens:          spec.MaxTokens,
			MaxToolRounds:      spec.MaxToolRounds,
			SpendToolRound:     spendRound,
			Overwrites:         spec.LLMOverwrites(),
			Memory:             remembering,
			Knowledge:          m.options.Knowledge,
			KnowledgeNamespace: spec.KnowledgeNamespace,
			ScreenKnowledge:    m.options.Policies.KnowledgeScreen(m.options.Classifier),
			Search:             m.options.Search,
			SearchTarget:       spec.searchTarget(),
			Draws:              m.drawer(spec, conv),
			ImageTarget:        spec.ImageTarget,
			Guardrail:          screening,
			SpeculativeReplies: m.options.SpeculativeReplies,
			UnifiedReplies:     m.options.UnifiedReplies,
			AppID:              spec.Memory.AppID,
			SessionID:          spec.ID,
			Incognito:          spec.Incognito,
			MemoryUserID:       spec.Memory.UserID,
			MemoryFilter:       spec.Memory.Filter,
			Store:              m.options.Store,
			Logger:             m.logger,

			// With no Destinations, the agent uses these two fields to decide which numbers a
			// transfer may dial.
			ReadsOutsideText:     outside,
			OperatorInstructions: spec.Instructions,
		})
	}
	built, err := created.build(ctx, spec)
	if err != nil {
		// The guardrail is closed here, since a session with no agent is never closed and its
		// closers never run.
		if screening != nil {
			closeScreening()
		}
		return nil, stack.Wrap(err)
	}
	created.held.Store(built)
	created.closers = append(created.closers, func() {
		// Sessions are closed one after another as the router stops, and a Redis that does not
		// answer would have each wait. A lease not taken back lapses on its own.
		if m.stopping.Load() {
			goroutine.Go(context.WithoutCancel(ctx), releaseSlot)
			return
		}
		releaseSlot()
	})
	slotHeldBySession = true

	if box != nil {
		created.closers = append(created.closers, func() {
			if err := box.Close(); err != nil {
				m.logger.Error("could not release the sandbox",
					"session", created.id, "error", err)
			}
		})
	}

	// A transcript is written into the conversation's channel, else the agent id's
	// (chatlog.Options.Channel). One a device asked for under a thread channel's agent id is
	// not written there (resolveThreadChannel).
	written := spec.ConversationID
	if written == "" {
		written = streamapp.AgentChannelType + ":" + spec.AgentID
	}
	barred := barredChannel != "" && barredChannel == written
	// Where the transcript actually goes, as the transcript factory picks it.
	if !barred {
		created.transcribedInto = spec.TranscriptChannel()
	}
	// refused is true when the channel is saved for a different customer. Then no transcript is
	// written, as for a barred channel.
	var refused atomic.Bool
	if m.options.Transcript != nil && !spec.Incognito && !barred {
		// A transcript that cannot be opened is not a reason to refuse the call. What was
		// said is worth keeping; it is not worth not having the conversation for.
		created.transcribe = func(ctx context.Context, spec Spec) Transcript {
			transcript, err := m.options.Transcript(ctx, spec, stream, m.logger)
			if err != nil {
				m.logger.Warn("not storing the transcript", "call", spec.CallID, "error", err)
				return nil
			}
			if err := transcript.Start(ctx); err != nil {
				refused.Store(errors.Is(err, persistent.ErrChannelOfAnother))
				m.logger.Warn("not storing the transcript", "call", spec.CallID, "error", err)
				transcript.Close()
				return nil
			}
			return transcript
		}
	}
	if !spec.Text && created.transcribe != nil {
		created.transcript = created.transcribe(ctx, spec)
		// The episode card names the channel the transcript went into, and it went into none.
		if refused.Load() {
			created.transcribedInto = ""
		}
	}

	if conv == nil && spec.ConversationID != "" {
		m.logger.Info("restored conversation history into the voice session",
			"call", spec.CallID, "conversation", spec.ConversationID,
			"turns", len(previous), "truncated", spec.ContextTruncated)
	}
	// The person's other episodes go first, as context before this conversation's own
	// history, and only to the model: not to the title, the review or the reopened summary.
	cards, person := m.cards.read(ctx, spec, stream)
	created.carded = len(cards) > 0
	if created.carded {
		created.cardsFor = person
	}
	created.cards = cards
	built.RestoreHistory(append(cards, previous...))
	if !spec.Native() {
		built.PinDocuments(m.documents(ctx, spec)...)
	}
	// A reopened chat is reviewed again when it ends, and its summary is of all of it.
	if !spec.Reopened.IsZero() {
		earlier := spokenOf(previous)
		created.said = earlier[:min(len(earlier), reviewLimit)]
	}
	if conv != nil {
		conv.Attach(func(update persistent.Updated) { created.events.Publish(update) })
		conv.AttachModeration(func(blocked persistent.ModerationBlocked) { created.events.Publish(blocked) })
		created.closers = append(created.closers, releaseConv)
		// A title the conversation opened with is a placeholder: what was said names it,
		// until somebody renames it.
		if service, err := m.Conversations(); err == nil {
			created.naming = &naming{titles: m.titles, service: service, earlier: spokenOf(previous)}
		}
	}

	// An incognito session is never handed the recorder, so nothing downstream has to
	// remember to check the flag: there is simply nowhere for it to write.
	//
	// It is handed over before the fan-out starts, which reads it on every event. What the
	// fan-out records is held until the row is queued below (startRecording).
	if m.records != nil && !spec.Incognito {
		created.records = m.records
		if m.options.Store != nil {
			created.tree = m.options.Store
			created.restoring = func(ctx context.Context) (context.Context, error) { return m.restoring(ctx, spec) }
		}
		// A reopened session carries on from the newest response on its conversation, which a
		// branch switch may have made an older one. Its last turns may still be on their way to
		// the store.
		if m.options.Store != nil && !spec.Reopened.IsZero() {
			// Carrying on from the wrong one would answer the next question after a response the
			// conversation does not show, so a store that cannot say refuses the reopen.
			if err := m.records.Flush(ctx); err != nil {
				fail()
				return nil, stack.Wrap(err)
			}
			leaf, err := m.options.Store.Responses.ActiveLeaf(ctx, spec.CustomerID, spec.ID)
			if err != nil {
				fail()
				return nil, err
			}
			created.leaf = leaf
		}
	}

	run := created.track(built)
	if spec.Greeting != "" && run != nil {
		run.holdGreeting(created.sayGreeting(ctx, built, spec))
	}
	// The fan-out starts before joining so nothing said between joining and the first
	// watcher attaching is lost to a channel nobody is reading.
	created.running.Add(1)
	go created.consume(built, created.transcript, run)

	// Join takes the background rather than the request's context: the conversation
	// outlives the HTTP call that asked for it, and a session cancelled when the request
	// returned would hang up on the caller immediately.
	if err := built.Join(agent.WithStartup(context.WithoutCancel(ctx), startup)); err != nil {
		fail()
		return nil, stack.Wrap(err)
	}
	if !spec.Text {
		created.startVoiceLimits(run, spec)
	}

	// If the call does not report its participants, or if the session is text only, the
	// agent says the greeting immediately after it joins.
	if spec.Greeting != "" && run == nil {
		if err := built.Greet(ctx, spec.Greeting, spec.VaryGreeting); err != nil {
			fail()
			return nil, stack.Wrap(fmt.Errorf("session: greet: %w", err))
		}
	}

	if spec.Phone != nil && m.options.Phone != nil {
		created.closers = append(created.closers, func() { m.hangUpRinging(created, spec) })
	}

	// The row is queued once the session has joined, so a call that refused it leaves no
	// session behind, and once search has started, so its tool is among the ones stored.
	// The turns held until now, the greeting's among them, are written after it.
	if created.records != nil {
		row := sessionRow(created)
		created.closers = append(created.closers, func() {
			m.records.Closed(spec.CustomerID, created.id, row.OpenedAt, time.Now().UTC(), created.kept())
		})
		m.records.Opened(row, toolRows(created), func() { m.idTaken(created) })
		created.startRecording()
	}

	// The call is queued behind the session row it names, and before the session is
	// reachable, so it cannot be recorded as ending before it is recorded as starting. An
	// incognito session has none: the row names the session, its caller and the
	// instructions it ran with.
	if m.calls != nil && !spec.Incognito {
		created.calls = m.calls
		// A reopened session's created is when it first opened; its new call starts now.
		started := created.created
		if !spec.Reopened.IsZero() {
			started = created.began.UTC().Truncate(time.Microsecond)
		}
		created.nextCall(started)
		created.closers = append(created.closers, func() {
			id, _ := created.callRow()
			m.calls.Ended(spec.CustomerID, id, time.Now().UTC())
			// The review runs on a model rather than in this closer, so it is started
			// here and lands on the row whenever it comes back.
			// A session whose row the store refused (idTaken) has no call row to land on.
			if !spec.NoReview && !created.idTaken.Load() {
				m.reviews.Review(row(created), spec.Attributed(), spec.Region, spec.reviewTarget(), spec.llmDataPolicy(), spec.ReviewInstructions, created.conversation())
			}
		})
		m.calls.Started(row(created))
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		turnedAway = true
		// Left ringing as a failed create leaves it: a hangup now would join m.ended after
		// Shutdown has stopped waiting on it.
		created.handedOver.Store(true)
		fail()
		return nil, stack.Wrap(errors.New("session: the manager is shut down"))
	}
	if m.heldByAnother(spec.CustomerID, created.id) {
		m.mu.Unlock()
		turnedAway = true
		created.handedOver.Store(true)
		fail()
		return nil, stack.Wrap(ErrSessionExists)
	}
	// Its row was refused or its call hold was lost before the session was held, so the callback
	// found nothing to end.
	if created.idTaken.Load() || !hold.bind(created) {
		m.mu.Unlock()
		turnedAway = true
		fail()
		return nil, stack.Wrap(ErrSessionExists)
	}
	m.sessions[created.Key()] = created
	if created.activate() {
		sessionsActive.Inc()
	}
	m.mu.Unlock()
	// A worker that came to host the agent's tools while the session opened told no session
	// of it (workerHosts).
	if created.hosted != nil {
		goroutine.Go(created.ctx, func() { m.takeHostedTools(created.ctx, created) })
	}

	// Said after the session is here to be found, so a peer that forwards a request on
	// the strength of it has somewhere to forward it to.
	if m.options.Directory != nil {
		m.options.Directory.Hold(ctx, spec.CustomerID, spec.StreamApp, created.id, spec.AgentID, spec.ConversationID)
	}
	// Asked again now the session is held: a status that came while the call was being
	// joined found no session to end, and one that comes after this finds it. The session
	// has joined by now, so a refusal here ends it rather than never opening it.
	err = m.unanswered(ctx, spec)
	if err != nil {
		opened = true
		m.end(created, TimeoutUnanswered)
	}
	m.mu.Lock()
	held, present := m.sessions[created.Key()]
	m.mu.Unlock()
	if err == nil && held != created {
		// Ended between going into the map and here, by a status, a takeover or shutdown:
		// the id is taken and nothing is left to answer with.
		opened = true
		err = stack.Wrap(ErrSessionExists)
	}
	if err != nil {
		// An end before the hold above found no claim to take back, so the hold would
		// otherwise be renewed for a session nobody holds. One reopened under the id since
		// holds its own.
		if !present {
			m.release(created)
		}
		return nil, err
	}
	// A phone call's episode card, once the session holds the call (T41).
	m.cards.started(created, stream)

	m.logger.Info("session joined",
		"session", created.id, "call", spec.CallID, "app_id", spec.CustomerID)
	opened = true
	return created, nil
}

// CallUnansweredError refuses a session for a placed call that already ended with nobody
// answering: the agent would join a call nobody will ever be on.
type CallUnansweredError struct {
	Outcome outcome.Outcome
}

func (e *CallUnansweredError) Error() string {
	return "session: the call ended without an answer: " + string(e.Outcome)
}

// unanswered is the CallUnansweredError a phone session is refused with, or nil. A call it
// cannot read is opened as before.
func (m *Manager) unanswered(ctx context.Context, spec Spec) error {
	if spec.Phone == nil || m.outcomes == nil {
		return nil
	}
	call, err := m.outcomes.Read(ctx, spec.CustomerID, spec.ID)
	if errors.Is(err, outcome.ErrUnknownCall) {
		return nil
	}
	if err != nil {
		m.logger.Warn("could not read whether a session's placed call went unanswered",
			"session", spec.ID, "error", err)
		return nil
	}
	if call.NobodyAnswered() {
		return stack.Wrap(&CallUnansweredError{Outcome: call.Outcome})
	}
	return nil
}

// replaces reports whether a session being reopened may take the place of the one held under
// its id, which it may once that one has ended.
func replaces(spec Spec, held *Session) bool {
	return !spec.Reopened.IsZero() && held.State() == Ended
}

// supersede ends whatever this agent was already doing in this call, before the new one
// joins rather than after.
//
// A session outlives the connection that asked for it, so an agent that was restarted or
// killed is still in its call. Two instances of one agent hear each other: each transcribes
// the other as a caller and they answer each other until nobody else can be heard. There is
// never a reason to want both, so the newest wins.
func (m *Manager) supersede(spec Spec) {
	m.mu.Lock()
	var left []*Session
	for key, found := range m.sessions {
		if sameSeat(found.Spec(), spec) {
			left = append(left, found)
			delete(m.sessions, key)
			m.closingKeys[key]++
		}
	}
	m.mu.Unlock()
	defer m.doneClosing(left)

	for _, found := range left {
		m.release(found)
	}

	for _, found := range left {
		m.logger.Info("ending the session this agent left behind in the call",
			"session", found.id, "call", spec.CallID, "user", spec.UserID)
		found.handedOver.Store(true)
		if err := found.Close(); err != nil {
			m.logger.Warn("the session left behind did not end cleanly",
				"session", found.id, "error", err)
		}
	}
}

// RetireWithin bounds how long a retiring session (Manager.Retire) may take to write the
// replies it owes before it is closed all the same: as long as a written message's answer may
// take (api.askTimeout).
const RetireWithin = 2 * time.Minute

// retirePoll is how often a session being opened checks whether a retiring one holding its
// conversation has ended. A choice: short against a reply of seconds.
const retirePoll = 50 * time.Millisecond

// Retire marks a session as closing once it has written the replies it owes, which its
// caller closes it after (CloseRetired, from api.retire), and reports whether it was not retiring already. A
// session opened on its conversation meanwhile waits for it to end (awaitRetiring), its close
// included: Close takes it off the map before its conversation is let go.
func (m *Manager) Retire(found *Session) bool {
	if !found.beginRetire() {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.retiring == nil {
		m.retiring = map[*Session]struct{}{}
	}
	m.retiring[found] = struct{}{}
	return true
}

// CloseRetired closes a session Retire retired and forgets it: Close is synchronous, so once it
// returns no session opened on its conversation has it to wait for (awaitRetiring).
func (m *Manager) CloseRetired(found *Session) (bool, error) {
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.retiring, found)
	}()
	return m.close(found)
}

// awaitRetiring waits for each retiring session holding the persistent conversation cid to
// end, so the session being opened on it neither takes it over, cutting the replies it owes
// short (takeOver), nor is refused it as open already. Bounded by RetireWithin, and the
// finishWithin its close may take, and by ctx; after that it is taken over as before. A
// retired session found ended is forgotten.
func (m *Manager) awaitRetiring(ctx context.Context, customer, cid string) {
	m.mu.Lock()
	var retiring []*Session
	for found := range m.retiring {
		switch {
		case found.State() == Ended:
			delete(m.retiring, found)
		case found.spec.CustomerID == customer && found.holds(cid):
			retiring = append(retiring, found)
		}
	}
	m.mu.Unlock()
	if len(retiring) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, RetireWithin+finishWithin)
	defer cancel()
	for _, found := range retiring {
		for found.State() != Ended && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(retirePoll):
			}
		}
	}
}

// takeOver ends the session holding the persistent conversation cid when nobody is
// watching it, so reopening the conversation does not wait out that session's grace: the
// client reopening it is most likely the one that stopped watching, after a crash. It runs
// before the conversation's own check of who may open it, so it ends only a session owner
// reaches, or one in a conversation shared with owner (sharedWith). Only the Router opening a
// thread channel (thread) takes over a session held on one.
func (m *Manager) takeOver(ctx context.Context, service *persistent.Service, owner Owner, cid string, thread bool) {
	m.mu.Lock()
	var held []*Session
	for _, found := range m.sessions {
		if found.spec.CustomerID == owner.CustomerID && found.spec.Thread == thread && found.unwatchedFor(cid) {
			held = append(held, found)
		}
	}
	m.mu.Unlock()

	var left []*Session
	for _, found := range held {
		if holder := OwnerOf(found.Spec()); !owner.Reaches(holder) && !sharedWith(ctx, service, owner, holder, found.spec.AgentID, cid) {
			continue
		}
		// Asked again: the conversation's read let go of the lock, and somebody may watch it now.
		m.mu.Lock()
		if m.sessions[found.Key()] == found && found.unwatchedFor(cid) {
			left = append(left, found)
			delete(m.sessions, found.Key())
			m.closingKeys[found.Key()]++
		}
		m.mu.Unlock()
	}
	defer m.doneClosing(left)

	for _, found := range left {
		m.release(found)
		m.logger.Info("reopening a conversation nobody was watching",
			"session", found.id, "conversation", cid)
		found.abandon()
	}
}

// sharedWith reports whether the conversation cid, which holder's session has, is shared with
// owner as another member of it, as the conversation's own read of it for owner says. A member is
// known by user id, so only a signed-in user is one: a guest's id may equal a member's, and the
// holder's id under another kind is not another member.
func sharedWith(ctx context.Context, service *persistent.Service, owner, holder Owner, agentID, cid string) bool {
	if owner.Kind != auth.KindAuthenticated || owner.UserID == holder.UserID {
		return false
	}
	page, err := service.HistoryForCaller(ctx, owner.CustomerID, agentID, cid, "", owner.UserID)
	return err == nil && page.Shared()
}

// sameSeat reports whether two specs put the same agent in the same call. A text session
// joins nothing, so it shares a seat with nobody.
func (m *Manager) hasSameSeat(spec Spec) bool {
	if spec.Text {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, found := range m.sessions {
		if sameSeat(found.Spec(), spec) {
			return true
		}
	}
	return false
}

func sameSeat(existing, wanted Spec) bool {
	return !existing.Text && !wanted.Text &&
		existing.CustomerID == wanted.CustomerID &&
		existing.CallType == wanted.CallType &&
		existing.CallID == wanted.CallID &&
		existing.UserID == wanted.UserID
}

// Owner is who a session belongs to: the customer it is billed to, and the end user it is
// for. That user is whoever asked from their own device, or whoever the customer's backend
// said it was asking on behalf of.
type Owner struct {
	CustomerID string
	UserID     string
	Kind       auth.Kind
}

// OwnerOf is who the session a spec describes will belong to.
func OwnerOf(spec Spec) Owner {
	return Owner{CustomerID: spec.CustomerID, UserID: spec.Caller.UserID, Kind: spec.CallerKind}
}

// Reaches reports whether a caller may have a session owned by other.
//
// Exported because the same question has to be asked of a session that has ended, which
// this package no longer holds: the row is read by the API and checked against this, so a
// stored conversation is reached on exactly the terms a live one is.
//
// A backend reaches every session its customer has: it runs the application, so closing a
// session a device left behind is its job. An end user reaches only their own, and both
// halves of who they are have to match. The kind is half of it because an anonymous
// caller may go by any name it likes: without it, typing somebody else's user id into a
// query parameter would be enough to read their conversation.
//
// An anonymous caller that names nobody at all owns nothing anybody else can be told
// apart from, so for those the session id is the whole of the authority — it is random
// and it is never listed. Naming a user id is what makes an anonymous session private.
//
// The one place the kinds need not be equal is a session a backend opened in somebody's
// name, which that person then reaches from their own device: a backend opening the
// conversation and handing over the id is the ordinary shape of an integration, and
// requiring equality would refuse them the session that was made for them. Anonymous is
// left out of that, because an anonymous name is a claim nobody checked and allowing it
// would make guessing whose a session was enough to read it.
func (o Owner) Reaches(other Owner) bool {
	if o.CustomerID != other.CustomerID {
		return false
	}
	if o.Kind == auth.KindServer {
		return true
	}
	if o.UserID != other.UserID {
		return false
	}
	return o.Kind.Reaches(other.Kind, o.UserID)
}

// reachedKinds is the kinds of caller whose sessions under this owner's user id the owner
// Reaches: always its own, and a backend's when the owner is somebody a backend may open a
// session for. Never empty, so it always narrows.
func (o Owner) reachedKinds() []string {
	kinds := []string{string(o.Kind)}
	if o.Reaches(Owner{CustomerID: o.CustomerID, UserID: o.UserID, Kind: auth.KindServer}) {
		kinds = append(kinds, string(auth.KindServer))
	}
	return kinds
}

// Get returns a session its owner may have. Two customers cannot see each other's and
// neither can two people, so an id that exists but belongs to somebody else is reported
// as not existing at all: a refusal would confirm it was real.
func (m *Manager) Get(id string, owner Owner) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	found, ok := m.sessions[Key{owner.CustomerID, id}]
	if !ok || !owner.Reaches(OwnerOf(found.Spec())) {
		return nil, false
	}
	return found, true
}

// ByAgent returns the session writing to an agent id, whoever it belongs to.
//
// No customer is asked for, unlike Get, because the callers that need this have no customer
// to ask with: an arriving message names a channel and nothing else, and the session running
// on it is what says whose it is. Several sessions may share an agent id: every session an
// agent config's identity names it for does, each in a conversation of its own
// (agent:<session id>).
//
// The newest wins, which is the one a person writing there is watching. A message hook hands a
// message to, or retires, only one a worker opened on the channel or one keeping no
// conversation of its own (api's routeArrivingMessage).
func (m *Manager) ByAgent(agentID string) (*Session, bool) {
	return m.ByAgentWhere(agentID, nil)
}

// ByAgentWhere is ByAgent among the sessions a test admits, by their customer and the Stream
// app they act in. An agent id is the caller's to choose, so two customers' sessions may
// share one, each in its own app.
func (m *Manager) ByAgentWhere(agentID string, admits func(customer string, app int64) bool) (*Session, bool) {
	if agentID == "" {
		return nil, false
	}
	return m.newest(func(spec Spec) bool { return spec.AgentID == agentID }, admits)
}

// ByConversationWhere is the newest running session holding the conversation cid, among the
// sessions a test admits, by their customer and the Stream app they act in. Unlike an agent
// id, which any caller may name, a conversation is held only by a session opened on it.
func (m *Manager) ByConversationWhere(cid string, admits func(customer string, app int64) bool) (*Session, bool) {
	if cid == "" {
		return nil, false
	}
	return m.newest(func(spec Spec) bool { return spec.ConversationID == cid }, admits)
}

// newest is the newest running session whose spec matches, among those admits takes.
func (m *Manager) newest(matches func(Spec) bool, admits func(customer string, app int64) bool) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var newest *Session
	for _, found := range m.sessions {
		if !matches(found.Spec()) {
			continue
		}
		if admits != nil && !admits(found.spec.CustomerID, found.spec.StreamApp) {
			continue
		}
		if newest == nil || found.created.After(newest.created) {
			newest = found
		}
	}
	return newest, newest != nil
}

// List returns the sessions an owner may have, newest first. A backend gets its
// customer's; an end user gets their own, which is what stops a list being a way to find
// out who else is talking to the agent.
func (m *Manager) List(owner Owner) []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()

	var theirs []*Session
	for _, found := range m.sessions {
		if !owner.Reaches(OwnerOf(found.Spec())) {
			continue
		}
		// An anonymous caller that named nobody is told about nothing. It reaches its
		// own session by holding the id, and listing them would hand one stranger
		// another's.
		if owner.Kind != auth.KindServer && owner.UserID == "" {
			continue
		}
		theirs = append(theirs, found)
	}
	sort.Slice(theirs, func(i, j int) bool {
		return theirs[i].created.After(theirs[j].created)
	})
	return theirs
}

// Found is a session a query turned up, whether or not this process still holds it.
//
// Live is the session if it is still running here, nil for one that ended or one another
// instance is holding. Stored is the row, nil for a session running without a store to
// record it. At least one of the two is set, and a caller rendering these reads the live
// one first: a session in flight knows what it resolved its models to, which the row does
// not carry.
type Found struct {
	Live   *Session
	Stored *store.AgentSession
}

// ID is the session's id whichever half is holding it.
func (f Found) ID() string {
	switch {
	case f.Live != nil:
		return f.Live.ID()
	case f.Stored != nil:
		return f.Stored.ID
	}
	return ""
}

// ConfigID is the id of the agent config the session was opened from, whichever half is
// holding it.
func (f Found) ConfigID() string {
	switch {
	case f.Live != nil:
		return f.Live.Spec().ConfigID
	case f.Stored != nil:
		return f.Stored.ConfigID
	}
	return ""
}

// BackendOpened reports whether a kind other than an end user's device opened the session, for a
// live session and for a stored one.
func (f Found) BackendOpened() bool {
	switch {
	case f.Live != nil:
		return f.Live.Spec().BackendOpened
	case f.Stored != nil:
		return !DeviceKind(auth.Kind(f.Stored.CallerKind))
	}
	return false
}

// ServerOpened reports whether a server-side caller opened the session, for a live session and for
// a stored one.
func (f Found) ServerOpened() bool {
	switch {
	case f.Live != nil:
		return f.Live.Spec().ServerOpened
	case f.Stored != nil:
		return auth.Kind(f.Stored.CallerKind).IsServer()
	}
	return false
}

// Query returns the sessions an owner may have, most recently updated first, including ones
// that have already ended.
//
// The live sessions and the stored rows are one list rather than two, deduplicated by id,
// because a caller asking for their conversations does not care which of them this process
// happens to be holding. A live session wins where both exist: it is the same conversation
// and the live one knows more about it.
//
// Without a store this is List with filters, which is the honest answer for a deployment
// that keeps nothing: there is no history to offer.
func (m *Manager) Query(ctx context.Context, owner Owner, filter store.SessionFilter) ([]Found, error) {
	return m.find(ctx, owner, "", filter)
}

// Search is Query with words instead of a filter, and needs a store: what it searches is
// what the caller named their conversations, which only the rows carry.
func (m *Manager) Search(ctx context.Context, owner Owner, text string, filter store.SessionFilter) ([]Found, error) {
	return m.find(ctx, owner, text, filter)
}

func (m *Manager) find(ctx context.Context, owner Owner, text string, filter store.SessionFilter) ([]Found, error) {
	// An end user only ever reaches their own, so the filter is narrowed here rather than
	// trusted from the request. A user id a caller could widen is not a boundary at all.
	if owner.Kind != auth.KindServer {
		if owner.UserID == "" {
			// An anonymous caller that named nobody is told about nothing, the same as in
			// List: they reach their own session by holding its id, and listing them would
			// hand one stranger another's.
			return nil, nil
		}
		filter.UserID = owner.UserID
		// The kind is narrowed too, in the query rather than after it so a page is still
		// full: a row is listed on exactly the terms its session is reached by id.
		filter.CallerKinds = owner.reachedKinds()
	}

	// A search is sorted by relevance and nothing else, as the store sorts it.
	if text != "" {
		filter.Order = store.SessionOrder{By: store.SessionSortRelevance}
	} else if filter.Order.By == store.SessionSortRelevance {
		filter.Order.By = store.SessionSortLastMessage
	}

	found := make([]Found, 0, filter.Limit)
	seen := map[string]int{}
	// Only a live session nothing records is listed from memory. A recorded one is listed
	// by its row, so it sorts and pages on the row's keys like every other.
	for _, live := range m.List(owner) {
		// A live session has no title to search, so a search skips them unless the row
		// behind them matches. Whatever the store turns up is merged in below.
		if text != "" || live.records != nil || !matchesLive(live, filter) {
			continue
		}
		seen[live.ID()] = len(found)
		found = append(found, Found{Live: live})
	}

	if m.options.Store != nil {
		// Rows are written behind the conversation, so a session opened a moment ago is
		// only listed once the writer has caught up with it.
		if m.records != nil {
			if err := m.records.Flush(ctx); err != nil {
				return nil, err
			}
		}
		var rows []store.AgentSession
		var err error
		if text != "" {
			rows, err = m.options.Store.Sessions.Search(ctx, owner.CustomerID, text, filter)
		} else {
			rows, err = m.options.Store.Sessions.Select(ctx, owner.CustomerID, filter)
		}
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			stored := row
			if at, already := seen[row.ID]; already {
				found[at].Stored = &stored
				continue
			}
			entry := Found{Stored: &stored}
			// A row this process is still holding is handed back with both halves even when
			// the live pass skipped it, which is what a search does.
			if live, ok := m.Get(row.ID, owner); ok {
				entry.Live = live
			}
			seen[row.ID] = len(found)
			found = append(found, entry)
		}
	}

	// Both halves are sorted here on the same keys as the store, so a cursor from either
	// half holds for both. The sort is stable and the store's rows arrive in this order
	// already, so it only places the sessions nothing records among them.
	sort.SliceStable(found, func(i, j int) bool {
		return filter.Order.Compare(found[i].Position(), found[j].Position()) < 0
	})
	// One more than the page, which is how the caller tells there is another.
	if limit := store.SessionLimit(filter.Limit) + 1; len(found) > limit {
		found = found[:limit]
	}
	return found, nil
}

// Position is where the session sits in the list it was found in, which is what a cursor
// holds: the row's keys, or for a session nothing records, when it began, which has no
// later message, pin or review written anywhere to sort by.
func (f Found) Position() store.SessionPosition {
	if f.Stored != nil {
		return f.Stored.Position()
	}
	if f.Live != nil {
		return livePosition(f.Live)
	}
	return store.SessionPosition{}
}

// livePosition is where a session nothing records sits. Its time is cut to the microsecond
// a row's is kept to, so a cursor on it compares the same way here and in the store.
func livePosition(live *Session) store.SessionPosition {
	return store.SessionPosition{LastMessageAt: live.CreatedAt().Truncate(time.Microsecond), ID: live.ID()}
}

// matchesLive applies the filter to a session that has not been written down, so a query
// answers the same way with a store and without one.
//
// The filter's own fields are who the caller may see, and what the request spelled out is
// its Where. They are ANDed here as the store ANDs them, so an $or in the request chooses
// among the caller's sessions and never reaches another's.
func matchesLive(live *Session, filter store.SessionFilter) bool {
	spec := live.Spec()
	state := store.SessionRunning
	if live.State() == Ended {
		state = store.SessionClosed
	}
	switch {
	case filter.UserID != "" && spec.Caller.UserID != filter.UserID:
		return false
	case len(filter.CallerKinds) > 0 && !slices.Contains(filter.CallerKinds, string(spec.CallerKind)):
		return false
	case filter.AgentID != "" && spec.AgentID != filter.AgentID:
		return false
	// Nobody has reviewed a session that is still running, so it has no score.
	case !filter.Where.Matches(store.SessionValues{
		Project: spec.Project, Agent: spec.AgentName, UserID: spec.Caller.UserID, ConfigID: spec.ConfigID,
		State: state, CreatedAt: live.CreatedAt().Truncate(time.Microsecond), Custom: spec.Custom,
	}):
		return false
	case filter.Cursor != nil && filter.Order.Compare(livePosition(live), *filter.Cursor) <= 0:
		return false
	}
	return true
}

// ErrNotRecorded is a session nothing records, which has no row to keep a pin on.
var ErrNotRecorded = errors.New("session: nothing records this session, so it cannot be pinned")

// Pin pins a running session, or unpins it, and returns when it was pinned: nil once it is
// not. The pin is kept on the session's row, which is written behind the conversation, so
// the writer is waited for first. A session nothing records is ErrNotRecorded.
func (m *Manager) Pin(ctx context.Context, live *Session, pinned bool) (*time.Time, error) {
	if live.records == nil || m.options.Store == nil {
		return nil, stack.Wrap(ErrNotRecorded)
	}
	if err := live.records.Flush(ctx); err != nil {
		return nil, stack.Wrap(err)
	}
	return m.options.Store.Sessions.Pin(ctx, live.spec.CustomerID, live.id, pinned, time.Now().UTC())
}

// Recorded reports whether the session has a row: false for an incognito one and for a
// deployment that keeps nothing.
func (s *Session) Recorded() bool { return s.records != nil }

// Close ends a session its owner may have, reporting whether they had one by that id.
func (m *Manager) Close(id string, owner Owner) (bool, error) {
	found, ok := m.Get(id, owner)
	if !ok {
		return false, nil
	}
	_, err := m.close(found)
	return true, err
}

// CloseRow ends a session its owner may have whose row says it runs while this process does
// not hold it, reporting whether there was one: the row of a session whose router went away
// before it could record the end. Nothing else will ever record it, so the row would say the
// session runs forever while no router can stop it. The caller is the one to know no other
// router holds it either; api's onOwningNode has sent a request about a session a router holds
// to that router before this runs.
//
// A row that already ended, belongs to somebody else, or is not there is false, and so is one
// written or beaten (Beat) under UnheldAfter ago. A session this process holds, is opening or is
// closing is false too: Close's, or Create's.
func (m *Manager) CloseRow(ctx context.Context, id string, owner Owner) (bool, error) {
	if m.options.Store == nil || id == "" {
		return false, nil
	}
	key := Key{owner.CustomerID, id}
	m.mu.Lock()
	_, held := m.sessions[key]
	_, opening := m.opening[key]
	closing := m.closingKeys[key] > 0
	m.mu.Unlock()
	// A Create here writes the row before it holds the session, and a session ending here is
	// taken off the map before its end is queued, so neither is taken for one nobody holds.
	if held || opening || closing {
		return false, nil
	}
	// Why: rows are written behind the conversation, so the end of a session that closed here a
	// moment ago, or a reopen of it, may still be queued; it lands first and is read below.
	if err := m.FlushRecords(ctx); err != nil {
		return false, err
	}
	row, err := m.options.Store.Sessions.Get(ctx, owner.CustomerID, id)
	if errors.Is(err, store.ErrNoSession) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if row.State != store.SessionRunning ||
		!owner.Reaches(Owner{CustomerID: row.CustomerID, UserID: row.UserID, Kind: auth.Kind(row.CallerKind)}) {
		return false, nil
	}
	opened := row.OpenedAt
	if opened.IsZero() {
		opened = row.CreatedAt
	}
	// Why: a claim in the directory says a session runs only while Redis keeps it. A Redis
	// failover, or a router stalled past the claim's 30 s, leaves a session that still runs with
	// no claim, and a Create on another router writes the row before it claims the session. The
	// row's last write and the beat of the router running it (Beat) are what say it ran lately.
	beat, beaten, err := m.options.Store.SessionHeartbeats.HeldAt(ctx, owner.CustomerID, id)
	if err != nil {
		return false, err
	}
	last := row.UpdatedAt
	if beaten && beat.After(last) {
		last = beat
	}
	if time.Since(last) < UnheldAfter {
		return false, nil
	}
	// The row's own opening, so a router that reopened it since this read keeps it open.
	ended, err := m.options.Store.Sessions.CloseRunning(ctx, owner.CustomerID, id, opened, time.Now().UTC(), string(EndClosed))
	if err != nil || !ended {
		return false, err
	}
	m.logger.Info("ended the row of a session no router holds", "session", id, "reason", EndClosed)
	return true, nil
}

// doneClosing says the sessions taken off the map, each counted in closingKeys, have closed.
func (m *Manager) doneClosing(sessions []*Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, found := range sessions {
		m.unmarkClosing(found.Key())
	}
}

// unmarkClosing counts one session under key as closed. m.mu is held.
func (m *Manager) unmarkClosing(key Key) {
	if m.closingKeys[key]--; m.closingKeys[key] <= 0 {
		delete(m.closingKeys, key)
	}
}

// HeartbeatEvery is how often a router says again that it runs each of its sessions (Beat).
const HeartbeatEvery = 5 * time.Minute

// UnheldAfter is how long a session's row and its beat must have been quiet for CloseRow to end
// it: three beats missed, so a router that missed one or two, or stalled for a while, keeps its
// session. A session whose router went away is stoppable that long after its last beat.
const UnheldAfter = 3 * HeartbeatEvery

// heartbeatsKept is how long a beat is kept. One older says no more than none does: the row's
// last write is then the only word, and it is older still.
const heartbeatsKept = time.Hour

// Beat says again, in one write, that this router runs each of the sessions it holds that keep a
// row, and prunes the beats nobody renews. It runs every HeartbeatEvery.
func (m *Manager) Beat(ctx context.Context) error {
	if m.options.Store == nil {
		return nil
	}
	m.mu.Lock()
	held := make([]store.SessionKey, 0, len(m.sessions))
	for key, found := range m.sessions {
		if found.records != nil {
			held = append(held, store.SessionKey{CustomerID: key.CustomerID, ID: key.ID})
		}
	}
	m.mu.Unlock()
	if err := m.options.Store.SessionHeartbeats.Beat(ctx, held, time.Now()); err != nil {
		return err
	}
	_, err := m.options.Store.SessionHeartbeats.Prune(ctx, time.Now().Add(-heartbeatsKept))
	return err
}

// close ends found and reports whether found was still the session registered under its id.
// If another call ended it first, or a newer session now uses the same id, close leaves that
// newer session and its claim in the directory alone.
func (m *Manager) close(found *Session) (bool, error) {
	done, held := m.take(found)
	if held {
		defer done()
		m.release(found)
	}
	return held, found.Close()
}

// end ends found when its timeout is reached, or its call will not be answered, as Close does but interrupting the agent:
// nobody is left to hear the end of its sentence. A reopened conversation can take the id
// of a session that ended, so it does nothing unless found is still the session held under
// its id.
func (m *Manager) end(found *Session, reason EndReason) {
	done, held := m.take(found)
	if !held {
		return
	}
	defer done()
	m.release(found)

	found.noteEnd(reason)
	m.logger.Info("ending the session", "session", found.id, "reason", reason)
	if (reason == TimeoutAlone || reason == TimeoutMaxDuration || reason == TimeoutIdle) && found.endCall != nil {
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(found.ctx), hangUpTimeout)
		if err := found.endCall(endCtx, found.Spec()); err != nil {
			m.logger.Warn("could not end the call at Stream", "session", found.id, "reason", reason, "error", err)
		}
		cancel()
	}
	found.abandon()
}

// idTaken ends created, whose row the store refused because another customer's session has its
// id: the check that an id is free (Create) runs before the row is written, so two routers
// opening one id for two customers both pass it. One not held yet is turned away by Create.
// It runs on the record writer, so the close, which may wait on the writer, runs beside it.
func (m *Manager) idTaken(created *Session) {
	created.idTaken.Store(true)
	m.logger.Warn("ending a session whose id another customer's session has",
		"session", created.id, "app_id", created.Spec().CustomerID)
	done, held := m.take(created)
	if !held {
		return
	}
	created.noteEnd(EndClosed)
	go func() {
		defer done()
		m.release(created)
		created.abandon()
	}()
}

// callLost ends created because another customer now holds its call in the directory.
// It runs on the directory's renewal goroutine, so the close, which releases the call in
// the directory, runs beside it.
func (m *Manager) callLost(created *Session) {
	done, held := m.take(created)
	if !held {
		return
	}
	m.logger.Warn("ending a session whose call another customer holds",
		"session", created.id, "app_id", created.Spec().CustomerID)
	created.noteEnd(EndClosed)
	go func() {
		defer done()
		m.release(created)
		created.abandon()
	}()
}

// callHold bridges a directory call hold taken before the session exists to the session once
// Create holds it: a loss before bind turns Create away, and one after ends the session.
type callHold struct {
	mu      sync.Mutex
	lost    bool
	session *Session
	end     func(*Session)
}

func (h *callHold) lose() {
	h.mu.Lock()
	h.lost = true
	s := h.session
	h.mu.Unlock()
	if s != nil {
		h.end(s)
	}
}

func (h *callHold) bind(s *Session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost {
		return false
	}
	h.session = s
	return true
}

// hangUp ends found for its agent hanging up, or reason. It closes as Close does, so the
// goodbye is not cut short, and in the background: the agent hangs up from inside its own
// tool call, and closing the session waits for the agent.
func (m *Manager) hangUp(found *Session, reason EndReason) {
	done, held := m.take(found)
	if !held {
		return
	}
	found.noteEnd(reason)
	go func() {
		defer done()
		m.release(found)
		m.logger.Info("ending the session", "session", found.id, "reason", reason)
		if err := found.Close(); err != nil {
			m.logger.Warn("could not close the session its agent hung up", "session", found.id, "error", err)
		}
	}()
}

// take stops holding found as it begins to end, reporting whether it was still the session
// held under its id. done is called once it has closed.
func (m *Manager) take(found *Session) (done func(), held bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, ok := m.sessions[found.Key()]; !ok || current != found {
		return nil, false
	}
	delete(m.sessions, found.Key())
	m.closing++
	m.closingKeys[found.Key()]++
	m.ended.Add(1)
	return func() {
		m.mu.Lock()
		m.closing--
		m.unmarkClosing(found.Key())
		m.mu.Unlock()
		m.ended.Done()
	}, true
}

// EndUnanswered ends the customer's phone session id if this node holds it and no phone caller
// has joined it, reporting whether this node holds it.
func (m *Manager) EndUnanswered(customerID, id string) bool {
	m.mu.Lock()
	found, held := m.sessions[Key{customerID, id}]
	m.mu.Unlock()
	if !held {
		return false
	}
	if found.Spec().Phone != nil && !found.CallerJoined() {
		m.end(found, TimeoutUnanswered)
	}
	return true
}

// voicemailWithin bounds leaving a voicemail: a message of up to 1,000 characters takes
// about a minute to say.
const voicemailWithin = 2 * time.Minute

// Machine acts on the vendor saying what picked up the customer's placed call id, reporting
// whether this node holds its session. A session whose plan is to leave a voicemail leaves it,
// or hangs up, once an answering machine's greeting has ended. It does the same when the
// vendor could not tell while the caller has said nothing to the agent: a vendor calls some
// mobile voicemail boxes unknown. A fax is hung up on. A person carries on.
// The message is left in the background, as it takes a while to say.
func (m *Manager) Machine(customerID, id string, machine phone.Machine) bool {
	m.mu.Lock()
	found, held := m.sessions[Key{customerID, id}]
	m.mu.Unlock()
	if !held {
		return false
	}
	spec := found.Spec()
	if spec.Phone == nil || spec.Voicemail == nil {
		return true
	}
	if machine == phone.MachineHuman {
		found.checked(true)
		// A person found some other way ends the reader, so only one detector acts on a call.
		found.machine.reader.stop()
		return true
	}
	// A hang-up the agent asked for meanwhile would cut the message off. A check already over
	// heard the caller speak to the agent, so a report that could not tell is a person.
	if !found.checked(false) && machine != phone.MachineGreetingEnded {
		return true
	}
	message := spec.Voicemail.Message
	if machine == phone.MachineFax {
		message = ""
	}
	// Vendors retry a report: only the first one to reach a session still running leaves the message.
	if found.endsFor(EndVoicemail) {
		go m.leaveVoicemail(found, spec, message)
	}
	return true
}

// readsMachines has the router read who picks up a placed call whose vendor reports nothing.
func (m *Manager) readsMachines(ctx context.Context, created *Session, spec Spec) {
	customerID := OwnerOf(spec).CustomerID
	reports, err := m.options.Phone.ReportsMachines(ctx, customerID, spec.Phone.Vendor, spec.Phone.Number)
	if err != nil {
		// The router does not read the call then, since the vendor may still report, and two
		// verdicts that disagree have no winner.
		m.logger.WarnContext(ctx, "could not tell whether the vendor of a placed call reports who picks up",
			"app_id", customerID, "session", created.id, "call", spec.CallID, "error", err)
		return
	}
	if reports {
		return
	}
	reading, cancel := context.WithCancel(created.ctx)
	reader := &machineReader{
		read: func(ctx context.Context, said string) (string, error) {
			return m.readMachine(ctx, created.Spec(), said)
		},
		tell:          func(machine phone.Machine) { m.Machine(customerID, created.id, machine) },
		logger:        m.logger.With("app_id", customerID, "session", created.id, "call", spec.CallID),
		ctx:           reading,
		leavesMessage: spec.Voicemail.Message != "",
		holdsReply:    !spec.Native(),
	}
	created.machine.reader = reader
	created.closers = append(created.closers, func() {
		cancel()
		reader.stop()
	})
}

// leaveVoicemail says message to the answering machine, waits for it to be heard out and
// hangs up. A session that began closing meanwhile, its call hung up, is left to close.
func (m *Manager) leaveVoicemail(found *Session, spec Spec, message string) {
	// Whatever the agent was saying to the greeting is not for the recording, and with no
	// message a reply still being written would only be paid for once the call is gone.
	if !found.closingNow() {
		found.Interrupt()
	}
	if message != "" && !found.closingNow() {
		ctx, cancel := context.WithTimeout(found.ctx, voicemailWithin)
		var sayErr error
		if spec.Native() {
			sayErr = found.current().Prompt(ctx, "An answering machine picked up. Leave this voicemail message now: "+message)
		} else {
			sayErr = found.Say(ctx, message)
		}
		if sayErr != nil && !found.closingNow() {
			m.logger.Warn("could not leave a voicemail", "session", found.id, "error", store.SafeLogText(sayErr.Error()))
		} else if err := found.current().Finish(ctx); err != nil && !found.closingNow() {
			m.logger.Warn("hung up on an answering machine before the voicemail was heard out",
				"session", found.id, "error", err)
		}
		cancel()
	}
	// Leaving the call alone would leave the machine recording until it gives up.
	if spec.Phone.Number != "" && !found.closingNow() {
		ctx, cancel := context.WithTimeout(found.ctx, hangUpTimeout)
		if err := m.options.Phone.EndCall(ctx, spec.CustomerID, spec.StreamApp, spec.CallType, spec.CallID); err != nil {
			m.logger.Warn("could not end the call of a voicemail left", "session", found.id, "error", err)
		}
		cancel()
	}
	m.hangUp(found, EndVoicemail)
}

// hangUpRinging hangs up the call created placed when it ends before anybody answered,
// which would otherwise ring on with no agent to answer it. In the background, so a slow
// vendor holds up neither the rest of the close nor a shutdown closing the next session.
func (m *Manager) hangUpRinging(created *Session, spec Spec) {
	if created.CallerJoined() || created.handedOver.Load() {
		return
	}
	m.ended.Add(1)
	go func() {
		defer m.ended.Done()
		ctx, cancel := context.WithTimeout(created.ctx, hangUpTimeout)
		defer cancel()
		if err := m.options.Phone.HangUpUnanswered(ctx, spec.CustomerID, spec.CallID); err != nil {
			m.logger.Warn("could not hang up the call its session left ringing", "session", created.id, "call", spec.CallID, "app_id", spec.CustomerID, "error", err)
		}
	}()
}

// hangUpTimeout bounds ending a call: at Stream once the voicemail is left, or at the vendor
// while it still rings.
const hangUpTimeout = 5 * time.Second

// releaseTimeout bounds taking back this node's claim on a session. Short, because a
// claim that is not taken back expires on its own.
const releaseTimeout = 2 * time.Second

// release stops telling this deployment's other nodes that a session is here.
func (m *Manager) release(found *Session) {
	if m.options.Directory == nil {
		return
	}
	// Not the caller's context: a session is let go of on paths that have none, and one
	// cancelled the moment the answer is written would leave the claim behind.
	ctx, cancel := context.WithTimeout(found.ctx, releaseTimeout)
	defer cancel()
	m.options.Directory.Release(ctx, found.spec.CustomerID, found.id)
}

// Running reports whether this process is running a customer's session, whoever of the
// customer's it belongs to.
//
// No owner is asked for, unlike Get, because which node holds a session is not a question
// about who may see it: the node that answers checks that for itself.
func (m *Manager) Running(customerID, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, running := m.sessions[Key{customerID, id}]
	return running
}

// HeldByAnother reports whether this process is running a session of the id for a customer
// other than customerID. A session's row is keyed by its id alone, whoever's it is, so a second
// customer's session under one is refused.
func (m *Manager) HeldByAnother(customerID, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.heldByAnother(customerID, id)
}

// heldByAnother is HeldByAnother with m.mu held.
func (m *Manager) heldByAnother(customerID, id string) bool {
	for key := range m.sessions {
		if key.ID == id && key.CustomerID != customerID {
			return true
		}
	}
	return false
}

// covered refuses a session that needs a business associate agreement a feature whose vendor has
// signed none. The models are left to routing, which picks a vendor that has.
func (m *Manager) covered(ctx context.Context, spec Spec) error {
	if spec.Memory.UserID != "" && m.options.Memory != nil {
		if err := m.options.Memory.Covered(ctx, owner(spec)); err != nil {
			return err
		}
	}
	if m.options.Knowledge != nil && spec.KnowledgeNamespace != "" {
		if err := m.options.Knowledge.For(owner(spec)).Covered(ctx, spec.KnowledgeNamespace); err != nil {
			return err
		}
	}
	if spec.Sandbox != "" {
		return m.SandboxCovered(ctx, owner(spec))
	}
	return nil
}

// SandboxCovered refuses owner's work a sandbox when it needs a business associate agreement the
// vendor has not signed. An agent that would run into it is refused as it is saved.
func (m *Manager) SandboxCovered(ctx context.Context, owner routing.Owner) error {
	return m.options.Sandboxes.Covered(ctx, owner)
}

// SandboxesIn reports whether a session's sandbox can be made in region: a config naming a
// sandbox in a region with no Daytona target here is refused as it is written.
func (m *Manager) SandboxesIn(region string) bool {
	return m.options.Sandboxes.Serves(region)
}

// SpeaksNative reports whether this deployment's sessions can run a speech-to-speech model.
func (m *Manager) SpeaksNative() bool {
	return m.options.STS != nil
}

// Len is how many sessions this process is running, which is what a draining router waits
// on before it ends the rest.
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.sessions) + m.closing
}

// FlushRecords waits until every row queued so far is written, so a session that ended a
// moment ago can be read back from the store.
func (m *Manager) FlushRecords(ctx context.Context) error {
	if m.records == nil {
		return nil
	}
	return m.records.Flush(ctx)
}

// ErrChannelDeleteFailed is returned by Delete when hard-deleting the Stream Chat transcript
// channel of an unowned ephemeral session fails transiently; the session row is kept so a retry
// or the hourly 24-hour sweep can finish cleanup without orphaning the channel.
var ErrChannelDeleteFailed = errors.New("session: could not delete transcript channel")

// PlaygroundRetention is how long an unowned ephemeral (playground/CLI test) session and its
// router-created transcript channel are kept if the caller exits without calling DeleteSession.
const PlaygroundRetention = 24 * time.Hour

const (
	playgroundChannelDeleteTimeout = 5 * time.Second
	playgroundPruneBatchSize       = 100
	playgroundPruneMaxBatches      = 5
)

// Delete stops a session if it is running and deletes it: its row, its turns, its scheduled
// tasks, and what it taught the memory store. For an unowned ephemeral session (ephemeral: true
// with no owning user), it also hard-deletes the router-created agent:<id> Stream Chat channel
// before removing the row so throwaway CLI/playground runs do not leave orphaned channels
// behind. Whoever asks has to have checked the session is the owner's, since one that ended is
// no longer here to check against.
func (m *Manager) Delete(ctx context.Context, id string, owner Owner) error {
	started := time.Now()
	if _, err := m.Close(id, owner); err != nil {
		return err
	}
	// The row is written behind the conversation, so a session opened a moment ago may not
	// have one yet; deleting before it lands would leave it to be written afterwards.
	if m.records != nil {
		if err := m.records.Flush(ctx); err != nil {
			return err
		}
	}
	var row store.AgentSession
	var hasRow bool
	if m.options.Store != nil {
		found, err := m.options.Store.Sessions.Get(ctx, owner.CustomerID, id)
		if err != nil && !errors.Is(err, store.ErrNoSession) {
			return err
		}
		if err == nil {
			row, hasRow = found, true
		}
	}
	// The memories go before the row, so a store that fails keeps the session to delete again.
	if m.options.Memory != nil && mayRememberRow(row, hasRow) {
		// Why: a deletion forwarded to the node running the session is given 30 s by the node
		// it reached first (forwardTimeout in internal/api), and closing the session can take
		// most of it. The store waits for what it is still extracting only within what is left;
		// one that runs out is unavailable (memoryFailed is given ctx, not this deadline), and
		// the session is kept to delete again.
		forgetCtx, cancel := context.WithDeadline(ctx, started.Add(deleteWithin))
		defer cancel()
		if _, err := m.options.Memory.For(forgetting(ctx, owner.CustomerID)).ForgetRun(forgetCtx, owner.CustomerID, id); err != nil {
			return memoryFailed(ctx, err)
		}
	}
	// The channel also goes before the row for unowned ephemeral sessions, so a transient Chat
	// failure keeps the row for the caller's retry or the hourly 24-hour sweep rather than
	// orphaning the channel.
	if hasRow && store.IsUnownedEphemeral(row) && row.ConversationID == streamapp.AgentChannelType+":"+id {
		if err := m.deletePlaygroundChannel(ctx, row.CustomerID, row.StreamAppPK, row.ID); err != nil {
			return fmt.Errorf("%w: %w", ErrChannelDeleteFailed, err)
		}
	}
	if m.options.Store == nil {
		return nil
	}
	// A deleted conversation takes its tasks with it: there is nowhere left for a follow-up to
	// land. They go before the row too, so a failure keeps the session to delete again.
	if err := m.options.Store.ScheduledTasks.DeleteForSession(ctx, owner.CustomerID, id); err != nil {
		return err
	}
	return m.options.Store.Sessions.Delete(ctx, owner.CustomerID, id)
}

// mayRememberRow reports whether a session could have taught the memory store anything. Only a
// stored row explicitly saying it was opened without a memory user id says no: asking the store
// to forget is a no-op when it has nothing, whereas a row made before remembers was recorded
// (nil), or a session whose row could not be read, must still be forgotten rather than risk
// leaving memories behind.
func mayRememberRow(row store.AgentSession, hasRow bool) bool {
	return !hasRow || row.Remembers == nil || *row.Remembers
}

// deletePlaygroundChannel hard-deletes the router-created Stream Chat channel of an unowned
// ephemeral session. Permanent non-resolvable app states (no Stream identity, moved/disconnected/
// read-only app) and missing/permanently refused channels (400/401/403/404) are treated as
// nothing reachable to delete so the session row is not stuck forever.
func (m *Manager) deletePlaygroundChannel(ctx context.Context, customerID string, streamAppPK int64, sessionID string) error {
	if m.options.Stream == nil {
		return nil
	}
	deleteCtx, cancel := context.WithTimeout(ctx, playgroundChannelDeleteTimeout)
	defer cancel()
	bound, err := m.options.Stream.ForApp(deleteCtx, customerID, streamAppPK)
	if err != nil {
		if errors.Is(err, streamapp.ErrNoIdentity) ||
			errors.Is(err, streamapp.ErrStreamAppMoved) ||
			errors.Is(err, streamapp.ErrStreamAppDisconnected) ||
			errors.Is(err, streamapp.ErrReadOnly) ||
			errors.Is(err, streamapp.ErrDeploymentAppMismatch) {
			return nil
		}
		return stack.Wrap(errors.New("stream app temporarily unavailable"))
	}
	hard := true
	_, err = bound.Client.Chat().DeleteChannel(deleteCtx, streamapp.AgentChannelType, sessionID, &getstream.DeleteChannelRequest{
		HardDelete: &hard,
	})
	if err == nil {
		return nil
	}
	if refused, ok := errors.AsType[*getstream.StreamError](err); ok {
		switch refused.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return nil
		}
		return stack.Wrap(fmt.Errorf("stream chat delete channel: status %d (code %d)", refused.StatusCode, refused.Code))
	}
	return stack.Wrap(errors.New("stream chat delete channel failed"))
}

// PrunePlaygroundSessions sweeps unowned ephemeral (playground/CLI test) sessions on this shard
// that have been inactive for longer than PlaygroundRetention (24h). It forgets memories and
// hard-deletes the router-created Stream Chat channel before removing the Postgres row; if
// either fails transiently, the row is kept so the next hourly sweep retries without orphaning
// data.
func (m *Manager) PrunePlaygroundSessions(ctx context.Context, now time.Time) (int, error) {
	if m.options.Store == nil {
		return 0, nil
	}
	cutoff := now.UTC().Add(-PlaygroundRetention)
	heldAfter := now.UTC().Add(-UnheldAfter)
	pruned := 0
	var firstErr error
	for range playgroundPruneMaxBatches {
		rows, err := m.options.Store.Sessions.ExpiredPlayground(ctx, cutoff, heldAfter, playgroundPruneBatchSize)
		if err != nil {
			return pruned, err
		}
		if len(rows) == 0 {
			break
		}
		progressed := 0
		for _, row := range rows {
			if m.isLive(row.CustomerID, row.ID) {
				continue
			}
			if m.options.Memory != nil && mayRememberRow(row, true) {
				forgetCtx, cancel := context.WithTimeout(ctx, deleteWithin)
				_, err := m.options.Memory.For(forgetting(ctx, row.CustomerID)).ForgetRun(forgetCtx, row.CustomerID, row.ID)
				cancel()
				if err != nil {
					m.logger.WarnContext(ctx, "could not forget expired ephemeral session memories; keeping session row to retry",
						"session", row.ID, "app_id", row.CustomerID)
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
			}
			if row.ConversationID == streamapp.AgentChannelType+":"+row.ID {
				if err := m.deletePlaygroundChannel(ctx, row.CustomerID, row.StreamAppPK, row.ID); err != nil {
					m.logger.WarnContext(ctx, "could not delete expired playground channel; keeping session row to retry",
						"session", row.ID, "app_id", row.CustomerID, "error", err)
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
			}
			if err := m.options.Store.ScheduledTasks.DeleteForSession(ctx, row.CustomerID, row.ID); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := m.options.Store.Sessions.Delete(ctx, row.CustomerID, row.ID); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			pruned++
			progressed++
		}
		if len(rows) < playgroundPruneBatchSize || progressed == 0 {
			break
		}
	}
	return pruned, firstErr
}

// isLive reports whether a session with id is currently held in memory and not ended.
func (m *Manager) isLive(customerID, id string) bool {
	m.mu.Lock()
	s := m.sessions[Key{customerID, id}]
	m.mu.Unlock()
	return s != nil && s.State() != Ended
}

// deleteWithin is how long after Delete starts the memory store has to forget the session, under
// the 30 s a forwarded deletion is given, keeping the rest for deleting its tasks and its row.
const deleteWithin = 25 * time.Second

// TruncateMemories deletes everything remembered about one of the customer's users, from
// every session and every agent, and says how many memories it deleted: the user's, and those
// of the guests the user claimed that were not moved to the user yet.
//
// The copies of the user's hidden branches go with them: they are what the user said as much
// as what was learned from it. They are not memories, and are not counted.
func (m *Manager) TruncateMemories(ctx context.Context, customerID, userID string) (int, error) {
	if m.options.Memory == nil {
		return 0, stack.Wrap(ErrNoMemory)
	}
	// A claimed guest's memories are the account's, moved or not: the guests of the moves
	// naming the user are truncated with the user's. The moves are deleted only once that
	// worked, so a truncate that failed is run again with the same guests; a pass that copied
	// meanwhile takes its copies back once it finds its move gone.
	truncating := []string{userID}
	if m.options.Store != nil {
		if _, err := m.options.Store.BranchMessages.DeleteUser(ctx, customerID, userID); err != nil {
			return 0, err
		}
		guests, err := m.options.Store.GuestMemoryMoves.Naming(ctx, customerID, userID)
		if err != nil {
			return 0, err
		}
		for _, guest := range guests {
			if !slices.Contains(truncating, guest) {
				truncating = append(truncating, guest)
			}
		}
	}
	owned := m.options.Memory.For(forgetting(ctx, customerID))
	deletedMemories := 0
	for _, truncated := range truncating {
		count, err := owned.Truncate(ctx, customerID, truncated)
		deletedMemories += count
		if err != nil {
			return deletedMemories, memoryFailed(ctx, err)
		}
	}
	if m.options.Store == nil {
		return deletedMemories, nil
	}
	// A pass that held its move through the truncate may have copied under the account since,
	// and a move queued meanwhile names a guest not truncated yet: once the moves are gone,
	// what they named is truncated again.
	deleted, err := m.options.Store.GuestMemoryMoves.DeleteFor(ctx, customerID, userID)
	if err != nil || len(deleted) == 0 {
		return deletedMemories, err
	}
	for _, guest := range deleted {
		if !slices.Contains(truncating, guest) {
			truncating = append(truncating, guest)
		}
	}
	for _, truncated := range truncating {
		count, err := owned.Truncate(ctx, customerID, truncated)
		deletedMemories += count
		if err != nil {
			return deletedMemories, memoryFailed(ctx, err)
		}
	}
	return deletedMemories, nil
}

// ForgetSession deletes what one session learned, and says how many memories it deleted.
// Whoever asks has to have checked the session is the customer's: the id alone says nothing
// about whose it is.
func (m *Manager) ForgetSession(ctx context.Context, customerID, sessionID string) (int, error) {
	if m.options.Memory == nil {
		return 0, stack.Wrap(ErrNoMemory)
	}
	deleted, err := m.options.Memory.For(forgetting(ctx, customerID)).ForgetRun(ctx, customerID, sessionID)
	return deleted, memoryFailed(ctx, err)
}

// ListMemories reads a page of what is remembered about one of the customer's users, or of
// what one of its sessions learned. Whoever asks has to have checked that the caller may read
// them: a user id or a session id alone says nothing about whose it is.
func (m *Manager) ListMemories(ctx context.Context, customerID string, of memory.Of, page memory.Page) (memory.Listed, error) {
	if m.options.Memory == nil {
		return memory.Listed{}, stack.Wrap(ErrNoMemory)
	}
	listed, err := m.options.Memory.For(forgetting(ctx, customerID)).List(ctx, customerID, of, page)
	return listed, memoryFailed(ctx, err)
}

// forgetting is who deleting a customer's memories is recorded for: the customer, and whoever
// asked through the request.
func forgetting(ctx context.Context, customerID string) routing.Owner {
	return routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx)}
}

// Shutdown ends every session, which is what a router does on its way down rather than
// dropping calls by exiting.
func (m *Manager) Shutdown() error {
	m.stopping.Store(true)
	m.mu.Lock()
	m.closed = true
	running := make([]*Session, 0, len(m.sessions))
	for key, found := range m.sessions {
		running = append(running, found)
		m.closingKeys[key]++
	}
	m.sessions = map[Key]*Session{}
	m.mu.Unlock()

	// Each close may wait for the agent to finish speaking, so every session stops being
	// billed before the first of them is closed, and all of them release their directory
	// claims and halt concurrently rather than serialising every release or finishWithin wait
	// behind the previous session. Releasing before halt ensures clients reconnecting after
	// the 1012 close frame are not routed back to this shutting-down node.
	for _, found := range running {
		found.runtime.Stop()
	}
	failures := make([]error, len(running))
	var halting sync.WaitGroup
	for i, found := range running {
		halting.Add(1)
		go func(idx int, sess *Session) {
			defer halting.Done()
			m.release(sess)
			failures[idx] = sess.halt()
		}(i, found)
	}
	halting.Wait()
	m.doneClosing(running)
	m.ended.Wait()

	// The recorders go last so the endings those closes queued are written rather than
	// lost on the way out. The reviews go with it: a summary is worth having, but not
	// worth holding a shutdown open for a model to finish writing.
	m.titles.Close()
	m.cards.Close()
	// A writer the manager shares is left open; its own is drained of the last slices.
	if m.runtime != nil {
		m.runtime.Close()
	}
	if m.calls != nil {
		m.reviews.Close()
		m.records.Close()
	}
	if m.invocations != nil {
		m.invocations.Close()
	}
	// A conversation store the caller passed in outlives this manager.
	if m.conversations != nil && m.options.Conversations == nil {
		m.conversations.Close()
	}
	return errors.Join(failures...)
}

// box is where the session's subagent runs the code it writes, which is nowhere unless the
// caller asked for a sandbox. Nothing is created here: the provider opens one the first
// time code is actually run, so a session that never delegates never pays for it. Neither
// is a credential handed to the broker before then.
//
// A sandbox bigger or more open than the organization's sandbox limits allow is not made: the
// session runs without one, as a session configured with none does, and withheld says why, for
// the session's agent log.
func (m *Manager) box(ctx context.Context, spec Spec, connectors *dispatcher) (box sandbox.Sandbox, withheld *SandboxWithheld, err error) {
	if spec.Sandbox == "" {
		return nil, nil, nil
	}
	if spec.Sandbox != daytonaProvider {
		return nil, nil, stack.Wrap(invalid(fmt.Errorf("the sandbox provider %q does not exist", quote.Value(spec.Sandbox))))
	}
	granted := connectors != nil && len(connectors.grants) > 0
	slots, err := m.options.SandboxLimits.Sandbox(ctx, owner(spec), policy.SandboxAsk{Config: spec.SandboxOptions, Granted: granted})
	if err != nil {
		m.logger.Warn("the session runs without its sandbox, which its organization's sandbox limits do not allow",
			"code", policy.SandboxLimitCode, "app_id", spec.CustomerID, "session", spec.ID, "error", err)
		return nil, &SandboxWithheld{Reason: err.Error()}, nil
	}
	asked := metered.SandboxSpec{Config: spec.SandboxOptions, Slots: slots}
	if granted {
		broker, err := m.broker(spec, connectors)
		if err != nil {
			return nil, nil, err
		}
		asked.Grants, asked.Broker = connectors.grants, broker
	}
	box, err = m.options.Sandboxes.Open(ctx, owner(spec), asked)
	if err != nil || connectors == nil || !slices.ContainsFunc(asked.Grants, func(grant sandbox.Grant) bool { return grant.Late }) &&
		len(connectors.reconnect) == 0 {
		return box, nil, err
	}
	return &connecting{Sandbox: box, d: connectors, delayed: m.options.SandboxBroker != egress.BrokerName, asks: spec.Text,
		opened: map[string]bool{}}, nil, nil
}

// reading reports whether this session has anything to look things up in, which is a
// knowledge store and a namespace to read out of it.
func (m *Manager) reading(spec Spec) bool {
	return m.options.Knowledge != nil && spec.KnowledgeNamespace != ""
}

// readsOutsideText gives agent.Options.ReadsOutsideText for a session. It is true when the
// session's config has a connector, when its sandbox lets code reach the internet, or when its
// knowledge base is filled from web pages. Web search is not checked here: the agent sets that
// itself once a search answers.
func (m *Manager) readsOutsideText(ctx context.Context, spec Spec) (bool, error) {
	if len(spec.ConnectorBindings) > 0 || spec.Sandbox != "" && !spec.SandboxOptions.Isolated() {
		return true, nil
	}
	if !m.reading(spec) || m.options.Store == nil {
		return false, nil
	}
	return m.options.Store.KnowledgeURLs.Any(ctx, spec.CustomerID, spec.KnowledgeNamespace)
}

// searching reports whether this session can find out what is true now. Unlike a handbook
// today is not scoped to a customer, so all this asks is that something routes the search.
func (m *Manager) searching(spec Spec) bool {
	return m.options.Search != nil && spec.searchTarget() != ""
}

// searchTarget is the target this session searches with, or empty for an agent that named
// NoSearch. The name stays on the spec, so that normalising it again does not put the
// default back.
func (s Spec) searchTarget() string {
	if s.SearchTarget == NoSearch {
		return ""
	}
	return s.SearchTarget
}

// guardrail builds what screens this session's turns, or nil where the agent declared no
// policy or switched it off.
//
// A policy that cannot be honoured refuses the session rather than starting one that
// screens nothing. That is the one decision in this feature worth being strict about:
// every other failure here loses a reply, and this one would answer a question the
// customer wrote a file to prevent being answered.
func (m *Manager) guardrail(ctx context.Context, spec Spec, stream streamapp.Identity) (guardrail.Guardrail, error) {
	if !guardrail.Screens(spec.Guardrail) {
		return nil, nil
	}

	// A native model hears the caller and speaks back on its own: nothing here sees the
	// words before they are answered, and there is no reply to hold while a verdict
	// arrives. Refusing is the honest answer - the alternative is a guardrail that is
	// configured, reported, and enforcing nothing.
	if spec.Native() {
		return nil, stack.Wrap(invalid(errors.New("a guardrail cannot check the turns of a speech-to-speech agent")))
	}

	policy, err := guardrail.Parse(spec.Guardrail)
	if err != nil {
		return nil, err
	}

	return guardrail.New(ctx, policy, guardrail.Deps{
		Owner: routing.Owner{
			CustomerID:  spec.CustomerID,
			Attribution: spec.Attribution,
			AgentID:     spec.AgentID,
			CallID:      spec.CallID,
			Region:      spec.Region,
			Tags:        spec.Tags,
		},
		Classifier: m.options.Classifier,
		LLM:        m.options.LLM,
		DataPolicy: spec.LLMDataPolicy,
		Secret:     stream.Secret.Reveal(),
		APIKey:     ownKey(spec.CustomerID, stream),
		HTTPClient: m.options.GuardrailHTTP,
		Logger:     m.logger,
	})
}

// stream is the Stream app a new session acts in. Having none is not an error here: an
// incognito session needs none, and what does need one, such as keeping the conversation
// (unkeptIn), fails where it needs it.
//
// newCall is a call named after an id generated for this session, which no line can have been
// made for yet, so no shard is asked about its lines.
func (m *Manager) stream(ctx context.Context, spec Spec, newCall bool) (streamapp.Bound, error) {
	nowhere := streamapp.Bound{Identity: streamapp.Identity{CustomerID: spec.CustomerID}}
	if m.options.Stream == nil {
		return nowhere, nil
	}
	// A session a hook started acts in the app the hook came from.
	if pin, ok := m.hookPin(spec); ok {
		bound, err := m.options.Stream.ForApp(ctx, spec.CustomerID, pin)
		if err != nil {
			return streamapp.Bound{}, stack.Wrap(err)
		}
		return bound, nil
	}
	// A call that already has lines, a number's or a placed call's, is in the app they were
	// made in, and the agent has to join it there.
	if m.options.Store != nil && spec.CallID != "" && !spec.Text && !newCall {
		pin, found, err := m.options.Store.CallResources.Pin(ctx, spec.CustomerID, spec.CallType, spec.CallID)
		if err != nil {
			return streamapp.Bound{}, err
		}
		if found {
			bound, err := m.options.Stream.ForApp(ctx, spec.CustomerID, pin)
			if err != nil {
				return streamapp.Bound{}, stack.Wrap(err)
			}
			return bound, nil
		}
	}
	bound, err := m.options.Stream.For(ctx, spec.CustomerID)
	if errors.Is(err, streamapp.ErrNoIdentity) {
		return nowhere, nil
	}
	if err != nil {
		return streamapp.Bound{}, stack.Wrap(err)
	}
	return bound, nil
}

// claimCall says the session's customer is on the call it is named after, agent:<id> in the
// Stream app it acts in, until the func it returns is called. Of a named session it is refused
// with ErrSessionExists when the call is another customer's, by its legs or by a session some node
// runs, and with store.ErrCallUnchecked when that cannot be told. A device's named session is also
// refused when a session of its own customer is on the call: a device names only its own call. An
// id the router made names nobody else's call, and a reopened session's is its own, so theirs is
// only said. A session of no Stream app has no call.
//
// What is said is the call the session is on: an agent call its caller named, else agent:<id>.
func (m *Manager) claimCall(ctx context.Context, spec Spec, named bool, onLost func()) (func(), error) {
	if spec.StreamApp == store.ForeignStreamApp {
		return func() {}, nil
	}
	var deployment int64
	if m.options.Stream != nil {
		deployment = m.options.Stream.DeploymentApp()
	}
	app, directory := spec.StreamApp, m.options.Directory
	if app == deployment {
		app = 0
	}
	on := store.NamedCall{Scope: store.AppOf(app, deployment), Alone: spec.openedByDevice()}
	held := spec.ID
	if spec.CallType == streamapp.AgentCallType && spec.CallID != "" {
		held = spec.CallID
	}
	hold := func(context.Context) error { return nil }
	release := func() {}
	if directory != nil {
		on.Holder = func(ctx context.Context) (string, error) { return directory.CallHolder(ctx, app, spec.ID) }
		hold = func(ctx context.Context) error {
			said, err := directory.HoldCall(ctx, spec.CustomerID, app, held, onLost)
			release = sync.OnceFunc(func() { said(context.WithoutCancel(ctx)) })
			return err
		}
	}
	if !named || m.options.Store == nil {
		if err := hold(ctx); err != nil {
			m.logger.Warn("could not say whose call a session is on", "session", spec.ID, "app_id", spec.CustomerID, "error", err)
		}
		return release, nil
	}
	err := m.options.Store.CallLegs.Claim(ctx, spec.CustomerID, streamapp.AgentCallType, spec.ID, on, hold)
	if err == nil {
		return release, nil
	}
	release()
	if errors.Is(err, store.ErrCallUnchecked) {
		m.logger.Warn("refused a session: could not tell whose its call is", "session", spec.ID, "app_id", spec.CustomerID, "error", err)
	}
	if errors.Is(err, store.ErrCallTaken) {
		err = stack.Wrap(ErrSessionExists)
	}
	return func() {}, err
}

// hookPinFor is how long a hook's app is remembered for the session it starts.
const hookPinFor = 10 * time.Minute

type hookPinned struct {
	app int64
	at  time.Time
	// handedOut is a channel a message in was handed to a worker (HandOut).
	handedOut bool
	// deployment is a hook the deployment signed, which pins no app: the session acts in
	// whatever app its customer acts in by the time it starts.
	deployment bool
	// user is the Stream user who wrote the message handed out (HandOut).
	user string
}

// PinHook remembers which app a hook for a customer's call or channel came from, for the
// session a worker opens to answer it, which acts there.
func (m *Manager) PinHook(customer, cid string, app int64) {
	m.pin(customer, cid, hookPinned{app: app})
}

// HandOut remembers that a message user wrote in a customer's channel cid was handed to one
// of its workers, from a hook of app (deployment: the deployment signed it). The text session
// the worker opens under the channel's id answers in that channel (handedOut), and may read
// user's episode cards (Spec.HandedOutBy). A hook of a registered app pins the session's app
// too, as PinHook does.
//
// The worker opens its session with a request of its own, which any node may take, so the
// Directory carries the hand-out to the others.
func (m *Manager) HandOut(ctx context.Context, customer, cid string, app int64, deployment bool, user string) {
	m.pin(customer, cid, hookPinned{app: app, handedOut: true, deployment: deployment, user: user})
	if m.options.Directory == nil {
		return
	}
	entry, err := json.Marshal(handOut{App: app, Deployment: deployment, User: user})
	if err != nil {
		m.logger.Warn("could not say a channel's message was handed to a worker", "channel", cid, "error", err)
		return
	}
	m.options.Directory.HandOut(ctx, customer, cid, entry, hookPinFor)
}

// handOut is a hand-out as the Directory carries it to the other nodes, for hookPinFor.
type handOut struct {
	App        int64 `json:"app"`
	Deployment bool  `json:"deployment"`
	// User is empty in a hand-out a node from before it made, which names nobody.
	User string `json:"user,omitempty"`
}

func (m *Manager) pin(customer, cid string, pinned hookPinned) {
	m.hookPinsMu.Lock()
	defer m.hookPinsMu.Unlock()
	now := time.Now()
	for key, pinned := range m.hookPins {
		if now.Sub(pinned.at) > hookPinFor {
			delete(m.hookPins, key)
		}
	}
	pinned.at = now
	m.hookPins[customer+"\x00"+cid] = pinned
}

// hookPin is the app a hook for the session's call or channel came from, if one did lately.
func (m *Manager) hookPin(spec Spec) (int64, bool) {
	cid := streamapp.AgentChannelType + ":" + spec.AgentID
	if spec.CallID != "" && !spec.Text {
		cid = spec.CallType + ":" + spec.CallID
	}
	m.hookPinsMu.Lock()
	defer m.hookPinsMu.Unlock()
	pinned, ok := m.hookPins[spec.CustomerID+"\x00"+cid]
	if !ok || pinned.deployment || time.Since(pinned.at) > hookPinFor {
		return 0, false
	}
	return pinned.app, true
}

// handedOut is the channel a text session answers in when a worker opens it to answer a
// message the router handed out there (HandOut): its customer's own backend, with no end user
// it acts for, asking under the channel's id, in the app the message was written in, for a
// persistent conversation it names no channel for, within hookPinFor of the hand-out. Any
// other session keeps a channel of its own, as it always has: a device or a backend acting
// for one of its users is not the worker, and a channel of another customer or app is not
// the one handed out. by is who wrote the message handed out.
func (m *Manager) handedOut(ctx context.Context, spec Spec, stream streamapp.Bound) (cid, by string, handed bool) {
	if !spec.Text || !spec.PersistConversation || spec.Incognito || spec.ConversationID != "" || spec.Recall != nil ||
		spec.CallerKind != auth.KindServer || spec.Caller.UserID != "" || stream.Client == nil {
		return "", "", false
	}
	cid = streamapp.AgentChannelType + ":" + spec.AgentID
	pinned, ok := m.handOutOf(ctx, spec.CustomerID, cid)
	if !ok {
		return "", "", false
	}
	if pinned.deployment == stream.Identity.Registered || (!pinned.deployment && stream.Identity.StreamApp != pinned.app) {
		return "", "", false
	}
	return cid, pinned.user, true
}

// handOutOf is the hand-out of a customer's channel within hookPinFor: this node's, else the
// one another node made (HandOut).
func (m *Manager) handOutOf(ctx context.Context, customer, cid string) (hookPinned, bool) {
	m.hookPinsMu.Lock()
	pinned, ok := m.hookPins[customer+"\x00"+cid]
	m.hookPinsMu.Unlock()
	if ok && pinned.handedOut && time.Since(pinned.at) <= hookPinFor {
		return pinned, true
	}
	if m.options.Directory == nil {
		return hookPinned{}, false
	}
	entry, err := m.options.Directory.HandedOut(ctx, customer, cid)
	if err != nil {
		m.logger.Warn("could not read whether a channel's message was handed to a worker", "channel", cid, "error", err)
		return hookPinned{}, false
	}
	var handed handOut
	if entry == nil || json.Unmarshal(entry, &handed) != nil {
		return hookPinned{}, false
	}
	return hookPinned{app: handed.App, deployment: handed.Deployment, handedOut: true, user: handed.User}, true
}

// ErrNoStreamApp is a conversation in writing asked to be kept by an app that has no Stream
// app to keep it in.
var ErrNoStreamApp = errors.New("the app has no Stream app for the conversation: " +
	"call through the gateway with Stream keys that belong to the app, or set incognito to true")

// ErrConversationReadOnly is a conversation kept in the router's shared Stream app, which its
// customer may read and no longer add to.
var ErrConversationReadOnly = errors.New("the conversation is in the shared Stream app of the router and is read-only: " +
	"fork a session of the conversation to continue it")

// ErrConversationElsewhere is a call bound to a conversation kept in another Stream app than
// the one the call is made in.
var ErrConversationElsewhere = errors.New("the conversation is in a different Stream app from the Stream app of the call: " +
	"fork a session of the conversation to continue it")

// keepable refuses a conversation that has nowhere safe to be kept. In app mode
// an app the router holds no token for has nowhere at all, which used to mean a
// conversation quietly not kept; and an app of its own whose agent channel type lets a
// client make, change or join a conversation's channel would keep it where anybody could
// rewrite whose it is.
func (m *Manager) keepable(ctx context.Context, spec Spec, stream streamapp.Bound) error {
	if m.options.Stream == nil || !m.options.Stream.PerApp() || !spec.PersistConversation {
		return nil
	}
	if stream.Client == nil {
		return ErrNoStreamApp
	}
	if !stream.Identity.Registered {
		return nil
	}
	// A conversation the Router holds on a channel of another type, one an agent config answers
	// in, trusts that type's grants as an agent channel's are trusted.
	channelType, _ := spec.ConversationChannel()
	named := cmp.Or(channelType, streamapp.AgentChannelType)
	readiness, err := m.options.Stream.ReadinessOf(ctx, stream, named)
	if err != nil {
		// Stream being out of reach is found out by the conversation itself, which says so.
		m.logger.Warn("could not check the Stream app a conversation is kept in", "customer_id", spec.CustomerID, "error", err)
		return nil
	}
	switch readiness.ChannelType {
	case streamapp.TypeMissing:
		return marked{fmt.Errorf(noChannelType, quote.Value(named)), ErrNoAgentChannelType}
	case streamapp.TypeUnsafe:
		return marked{fmt.Errorf(unsafeChannelType, quote.Value(named)), ErrUnsafeAgentChannelType}
	}
	return nil
}

// noChannelType and unsafeChannelType are the texts of ErrNoAgentChannelType and
// ErrUnsafeAgentChannelType for the channel type where the router stores a conversation.
const (
	noChannelType     = "the Stream app of the app has no channel type %q"
	unsafeChannelType = "the grants of the channel type %q let clients create, change or join channels, " +
		"or read channels that they are not members of: restrict the grants"
)

// ErrNoAgentChannelType is a conversation to keep in a Stream app of the customer's own that
// has no agent channel type.
var ErrNoAgentChannelType = fmt.Errorf(noChannelType, streamapp.AgentChannelType)

// ErrUnsafeAgentChannelType is a conversation to keep in a Stream app of the customer's own
// whose agent channel type lets clients make, change or join channels.
var ErrUnsafeAgentChannelType = fmt.Errorf(unsafeChannelType, streamapp.AgentChannelType)

// ErrNoAgentCallType is a session that would join an agent call in a Stream app of the
// customer's own that has no agent call type, which Stream refuses the call for.
var ErrNoAgentCallType = fmt.Errorf("session: this app's Stream app has no %s call type to make the agent's call in: "+
	`create it with getstream api CreateCallType --request '{"name":"%s"}'`, streamapp.AgentCallType, streamapp.AgentCallType)

// callable refuses a session that would join a Stream call of the agent call type in an
// app of the customer's own that Stream says has none. Only a definite answer refuses: an
// app that could not be asked is left to the call, as before.
func (m *Manager) callable(ctx context.Context, spec Spec, stream streamapp.Bound) error {
	if spec.Text || spec.Edge != nil || spec.CallType != streamapp.AgentCallType {
		return nil
	}
	if m.options.Stream == nil || stream.Client == nil || !stream.Identity.Registered {
		return nil
	}
	readiness, err := m.options.Stream.Readiness(ctx, stream)
	if err != nil {
		m.logger.Warn("could not check the Stream app a call is made in", "customer_id", spec.CustomerID, "error", err)
		return nil
	}
	if readiness.CallType == streamapp.TypeMissing {
		return ErrNoAgentCallType
	}
	return nil
}

// sameApp refuses a call on a conversation kept in another app than the call is made in:
// the agent would join the call in one app and look for the conversation's channel in it,
// where it is not.
func (m *Manager) sameApp(ctx context.Context, service *persistent.Service, spec Spec) error {
	if m.options.Stream == nil {
		return nil
	}
	kept, err := service.AppOf(ctx, spec.CustomerID, spec.ConversationID)
	if err != nil {
		return err
	}
	deployment := m.options.Stream.DeploymentApp()
	same := func(a, b int64) bool {
		if a == 0 {
			a = deployment
		}
		if b == 0 {
			b = deployment
		}
		return a == b
	}
	if !same(kept, spec.StreamApp) {
		return ErrConversationElsewhere
	}
	return nil
}

// ownKey is the key a guardrail webhook names when the session acts in its customer's own
// app, so the customer can tell which of their keys signed it. A session acting in the
// deployment's shared app names none, and is signed as it always was.
func ownKey(customer string, stream streamapp.Identity) string {
	if stream.StreamApp == 0 || streamapp.CustomerOf(stream.StreamApp) != customer {
		return ""
	}
	return stream.APIKey
}

// line is what the session may do to the call it is on, which is nothing unless it was
// given a number to act from.
func (m *Manager) line(ctx context.Context, spec Spec) (agent.Telephony, error) {
	if spec.Phone == nil || spec.Phone.Number == "" {
		return nil, nil
	}
	if m.options.Phone == nil {
		return nil, stack.Wrap(notConfigured(errors.New("session: this deployment has no telephony, so a number cannot be used")))
	}

	return m.options.Phone.Line(ctx, phone.LineOptions{
		Owner:        routing.Owner{CustomerID: spec.CustomerID, Attribution: spec.Attribution, Tags: spec.Tags},
		From:         spec.Phone.Number,
		CallID:       spec.CallID,
		CallType:     spec.CallType,
		StreamApp:    spec.StreamApp,
		Vendor:       spec.Phone.Vendor,
		VendorCallID: spec.Phone.VendorCallID,
	}), nil
}

// ErrSessionExists is a session asked for by an id some session already has.
var ErrSessionExists = errors.New("session: a session with that id already exists")

// ErrConcurrencyLimited refuses a new session when the agent config's max_concurrent limit
// is already reached.
var ErrConcurrencyLimited = errors.New("session: maximum concurrent sessions reached for this agent")

const sessionSlotLease = 2 * time.Minute

func (m *Manager) takeSessionSlot(ctx context.Context, spec Spec) (func(), bool) {
	limit := spec.Limits.EffectiveMaxConcurrent()
	if limit <= 0 {
		return func() {}, true
	}
	scope := "_default"
	if spec.ConfigID != "" {
		scope = spec.ConfigID
	}
	slotKey := "agent:sessions:" + url.QueryEscape(spec.CustomerID) + ":" + url.QueryEscape(scope)
	if m.concurrencySlots != nil {
		return m.concurrencySlots.Hold(ctx, slotKey, int64(limit), sessionSlotLease)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.localSlots[slotKey] >= limit {
		return func() {}, false
	}
	m.localSlots[slotKey]++
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			if m.localSlots[slotKey] <= 1 {
				delete(m.localSlots, slotKey)
			} else {
				m.localSlots[slotKey]--
			}
			m.mu.Unlock()
		})
	}, true
}

func (m *Manager) callEnder(stream streamapp.Bound) func(ctx context.Context, spec Spec) error {
	return func(ctx context.Context, spec Spec) error {
		switch {
		case spec.Phone != nil && spec.Phone.Number != "" && m.options.Phone != nil:
			return m.options.Phone.EndCall(ctx, spec.CustomerID, spec.StreamApp, spec.CallType, spec.CallID)
		case spec.ownCall && stream.Client != nil:
			_, err := stream.Client.Video().EndCall(ctx, spec.CallType, spec.CallID, &getstream.EndCallRequest{})
			return stack.Wrap(err)
		default:
			return nil
		}
	}
}

// ErrInvalid is a session or a turn asked for in a way it cannot be carried out: the
// request's own mistake, or its agent config's. Its message says what to change. A failure of
// the router's own, such as a database that failed, is never one.
var ErrInvalid = errors.New("session: invalid request")

// invalid marks err as ErrInvalid without changing its message.
func invalid(err error) error { return marked{err, ErrInvalid} }

// ErrNotConfigured is a session that needs something this deployment does not have, such as
// a speech-to-text router or telephony: the operator's to fix, not the request's.
var ErrNotConfigured = errors.New("session: not configured")

// notConfigured marks err as ErrNotConfigured without changing its message.
func notConfigured(err error) error { return marked{err, ErrNotConfigured} }

// marked is err that is also kind, with err's own message.
type marked struct{ err, kind error }

func (e marked) Error() string   { return e.err.Error() }
func (e marked) Unwrap() []error { return []error{e.err, e.kind} }

// ErrAppSettingsUnreadable is an app's settings that could not be read. It is the router's
// failure, not the caller's request.
var ErrAppSettingsUnreadable = errors.New("session: the app's settings could not be read")

// ErrNoMemory is memory asked of a deployment with no memory provider.
var ErrNoMemory = errors.New("session: memory is unavailable; configure the backend memory provider")

// ErrMemoryRegion is memory asked for an agent kept outside the default region. The memory
// provider keeps everything in the US, and an agent's work is done in its own region only.
var ErrMemoryRegion = errors.New(`memory is available only in the region "us"`)

// ErrMemoryFailed is a memory store that failed to do what it was asked, such as a vendor
// answering 429. Asking again later may succeed.
var ErrMemoryFailed = errors.New("session: the memory store failed")

// memoryFailed is err from the memory store, marked as the store's failure. Nil is nil.
// A caller who hung up is not the store failing, so err stays as it is once ctx is done.
func memoryFailed(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return stack.Wrap(fmt.Errorf("%w: %w", ErrMemoryFailed, err))
}

// newID is a handle for an agent or a turn. It is random rather than sequential because it
// is the only thing standing between two customers who both guessed at an id.
// NewAgentID is a fresh agent id, which nobody chose, for a session that must not be keyed under
// an id its caller picked.
func NewAgentID() string { return newID() }

func newID() string {
	raw := make([]byte, 16)
	// rand.Read on crypto/rand never returns an error, which is why the result is not
	// checked: the alternative would be a session that could not be created.
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// branchJournal is the store's copies of the messages branch switches hide and its journal of
// the switches, as conversations keep them.
type branchJournal struct {
	*store.BranchMessages
	*store.BranchSwitches
}

// keepBranches has service keep its conversations' branch switches in tree, and finish the
// ones a router left unfinished with the sessions' responses there.
func keepBranches(service *persistent.Service, tree *store.Store) {
	service.SetBranches(branchJournal{tree.BranchMessages, tree.BranchSwitches})
	service.SetSwitchHooks(switchHooks(tree))
}

func (m *Manager) Conversations() (*persistent.Service, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conversations == nil {
		// A conversation is kept in the Stream app its session acts in, so without a way
		// to say which app that is there is nowhere to keep one.
		if m.options.Stream == nil {
			return nil, stack.Wrap(notConfigured(errors.New("Stream Chat credentials are required for persistent conversations")))
		}
		service := persistent.NewForChats(persistent.StreamApps(m.options.Stream))
		if m.options.Store != nil {
			service.SetPins(m.options.Store.Sessions.ConversationPin)
			keepBranches(service, m.options.Store)
		}
		m.conversations = service
	}
	return m.conversations, nil
}

// drawer queues the pictures a session is asked for into its conversation, as the agent's
// messages. Nil, which offers no generate_image, without a deployment that draws, a
// conversation kept in a channel to post into, or an image target.
func (m *Manager) drawer(spec Spec, conv *persistent.Conversation) agent.Drawer {
	if m.options.Drawings == nil || conv == nil || spec.ImageTarget == "" {
		return nil
	}
	return func(ctx context.Context, request agent.DrawRequest) (bool, error) {
		return m.options.Drawings.Queue(ctx, imagejobs.Request{
			CustomerID: spec.CustomerID, StreamApp: conv.StreamApp(), CID: conv.CID(), AgentUser: conv.Agent(),
			SessionID: request.SessionID, TurnID: request.TurnID, ToolCallID: request.ToolCallID, AgentID: request.AgentID, CallID: request.CallID, Region: request.Region,
			Target: request.Target, Tags: request.Tags, Attribution: request.Attribution,
			Prompt: request.Prompt, AspectRatio: request.AspectRatio,
		})
	}
}

// publisher is where files the subagent's code hands back are shown: the conversation's
// channel when the session is kept in one, and nowhere when it is not.
func publisher(conv *persistent.Conversation) sandbox.Publisher {
	if conv == nil {
		return nil
	}
	return conv.Publish
}

// callTools is the built-in tools a config's calls settings leave on. A session opened
// from code, with no config, keeps all of them.
func (s Spec) callTools(builtin []harness.Tool, keepDialOut bool) []harness.Tool {
	var kept []harness.Tool
	for _, tool := range builtin {
		switch {
		case tool.Name == "end_call" && !s.endsCalls():
			continue
		// Why: with no config, nobody chose to let the agent dial out, and a device may not
		// decide that for the app.
		case !keepDialOut && (tool.Name == "transfer" || tool.Name == "press"):
			continue
		case s.ConfigID == "":
		case tool.Name == "transfer" && !s.Calls.TransferOn() || tool.Name == "press" && !s.Calls.PressOn():
			continue
		}
		kept = append(kept, tool)
	}
	return kept
}

// ThreadSessionIDsSwitch (CHA-7274) turns on answering a device's session id in the thread namespace as taken.
// Off, such an id is treated as before, and counted (transitional.Switch).
var ThreadSessionIDsSwitch = transitional.Switch{
	Name: "security.cha7274.device_thread_session_ids",
	Env:  "ROUTER_SECURITY_CHA7274_DEVICE_THREAD_SESSION_IDS",
}

// threadShaped reports whether a folded id has the shape of a thread channel's id: the thread
// prefix and a UUID (channelbridge). Other ids in the namespace no thread channel can have.
func threadShaped(folded string) bool {
	rest, _ := strings.CutPrefix(folded, persistent.ThreadChannelPrefix)
	_, err := uuid.Parse(rest)
	return err == nil && len(rest) == 36
}

// checkPermissions refuses a session that has a feature the device asked for and may not have.
// A feature that only the agent config turned on is taken out of the session instead. In shadow
// mode it only logs.
func (m *Manager) checkPermissions(ctx context.Context, spec *Spec) error {
	return m.checkFeatures(ctx, spec, guardedFeatures)
}

// checkFeatures is checkPermissions on a given table, so a test can give it a table that the
// production rows never make.
func (m *Manager) checkFeatures(ctx context.Context, spec *Spec, table []guardedFeature) error {
	// A permission the carried-on session already used is not checked again. Permissions are not
	// stored, so a fork of that session is checked in full (see Forked).
	inherited := spec.inherited()
	spec.checkedSkills = nil
	// No device waits for these sessions, so the router drops what the person may not use and
	// refuses nothing.
	caller, run := spec.Caller, spec.runForDevice() || spec.routerForPerson()
	if run {
		caller.ServerSide = false
	}
	set := permission.For(spec.checkedKind(), caller)
	// Reading the skills costs a store query, so only a caller that may lose session.video pays it, and never in off mode.
	// A device that carries on a backend's session keeps its config's features, so it is not checked. A run is checked
	// even if its session is marked as the backend's. Create marks it so when the session has no caller kind (the
	// router's session for a person), and when a run carries on a session the backend opened.
	mode := m.options.Permissions.Mode(spec.CustomerID)
	if mode != config.PermissionsOff && (run || endUserKind(*spec) && !spec.BackendOpened) && !set.Can(permission.SessionVideo) {
		captures, checked, err := m.capturing(ctx, *spec)
		// A skill that cannot be read counts as capturing video only in enforce, where that drops the camera. In shadow
		// it would report a camera that a session without a subagent never had.
		spec.configCaptures, spec.checkedSkills = captures || err != nil && mode == config.PermissionsEnforce, checked
	}
	served := slices.DeleteFunc(slices.Clone(table), func(feature guardedFeature) bool {
		return feature.served != nil && !feature.served(m, *spec)
	})
	asked, configured := spec.featuresIn(served)
	spec.inheritedPermissions, spec.inheritedTools, spec.backendChose = nil, nil, false
	if !run && !endUserKind(*spec) {
		return nil
	}
	if run {
		// The run acts for the router, so it is never refused. A device's task can send turns into
		// the session, so the session drops the features that device may not use.
		asked = permission.Features{}
	}
	result := m.options.Permissions.Session(ctx, set, asked, configured, inherited, spec.CustomerID, spec.ID)
	if err := spec.dropIn(table, result.Drop()); err != nil {
		return stack.Wrap(err)
	}
	return stack.Wrap(result.Err())
}

// errNoOrigin refuses a spec that does not say who opens the session.
var errNoOrigin = errors.New("session: spec.Origin is empty: set it to OriginDevice, OriginBackend, OriginRouter or OriginScheduledRun")

// endUserKind reports whether the caller is an end user's device and not the customer's backend or
// a scheduled task run.
func endUserKind(spec Spec) bool {
	return spec.Origin == OriginDevice
}

// runForDevice reports whether a scheduled run opened this session for a device's task.
func (s Spec) runForDevice() bool {
	return s.Origin == OriginScheduledRun && DeviceKind(s.CallerKind)
}

// routerForPerson reports whether the router opened this session for a person whose caller kind it
// knows, such as a guest that writes in a Chat channel.
func (s Spec) routerForPerson() bool {
	return s.Origin == OriginRouter && DeviceKind(s.checkedKind())
}

// OriginOf returns the origin for a request's caller. A caller that is not a device is the backend.
// A device that acts server-side is a scheduled run. Any other device is a device.
func OriginOf(serverSide bool, kind auth.Kind) Origin {
	switch {
	case !DeviceKind(kind):
		return OriginBackend
	case serverSide:
		return OriginScheduledRun
	default:
		return OriginDevice
	}
}

// DeviceKind reports whether kind belongs to an end user. Spec.BackendOpened uses it, since the row
// keeps only the kind, so a carry-on and a restart give the same answer.
func DeviceKind(kind auth.Kind) bool {
	return kind == auth.KindAuthenticated || kind == auth.KindGuest || kind == auth.KindAnonymous
}

// openedByDevice reports whether an end user's device opened the session, rather than the
// customer's backend or the router itself, which names no caller kind.
func (s Spec) openedByDevice() bool {
	return endUserKind(s)
}

// keepsDialOut reports whether the session keeps the built-in transfer and press. A session a
// device opened with no config does not, once deviceToolsSwitch is on: nobody chose to let its
// agent dial out. Counted only for a session on a phone line, the only one either can act on.
func (s Spec) keepsDialOut(onLine bool) bool {
	if s.ConfigID != "" || !s.openedByDevice() || !onLine {
		return true
	}
	return !deviceToolsSwitch.Applies(s.CustomerID, "session tools")
}

// callersTool is agent.Options.CallersTool for a session spec opened: the device's own tools,
// and any result handed back from an earlier session, when a device opened it; none when the
// backend did, whose tools are its own systems.
func (s *Session) callersTool(spec Spec) func(string, bool) bool {
	if !spec.openedByDevice() {
		return nil
	}
	// Why: a result handed back from an earlier session of the conversation may be of a tool
	// the device declared there and not here, which this session never heard of (CHA-7328).
	return func(name string, handedBack bool) bool {
		return (handedBack || s.devicesTool(name)) && deviceToolsSwitch.Applies(spec.CustomerID, "transfer")
	}
}

// deviceToolsSwitch turns on CHA-7261's two changes to a session a device opened: a result of
// the device's own tool is no source of a number to transfer to, and a session with no config
// is offered no transfer or press. Off, both are as before, and counted (transitional.Switch).
var deviceToolsSwitch = transitional.Switch{
	Name: "security.cha7261.device_transfer_sources",
	Env:  "ROUTER_SECURITY_CHA7261_DEVICE_TRANSFER_SOURCES",
}

// endsCalls reports whether the config lets the agent hang up. A session with no config
// never may.
func (s Spec) endsCalls() bool {
	return s.ConfigID != "" && s.Calls.EndCallOn()
}

// keypad is how the agent hears the keys pressed on the call, nil when the config does not
// turn it on.
func (s Spec) keypad() *agent.KeypadOptions {
	if !s.Calls.KeypadOn() {
		return nil
	}
	return &agent.KeypadOptions{
		EndKey: s.Calls.Keypad.EndKey,
		Wait:   time.Duration(s.Calls.Keypad.WaitMs) * time.Millisecond,
	}
}

// endCallWhen is when the config tells the agent to hang up, empty for the agent's default.
func (s Spec) endCallWhen() string {
	if s.Calls.EndCall == nil {
		return ""
	}
	return s.Calls.EndCall.When
}

// destinations are the places the config lets the agent transfer to. A session that
// declares its own transfer keeps it, and the router keeps running it with a number.
func (s Spec) destinations() []agent.Destination {
	if s.ConfigID == "" || s.Calls.Transfer == nil || !s.Calls.TransferOn() {
		return nil
	}
	for _, tool := range s.Tools {
		if tool.Name == "transfer" {
			return nil
		}
	}
	var destinations []agent.Destination
	for _, d := range s.Calls.Transfer.Destinations {
		destinations = append(destinations, agent.Destination{Name: d.Name, Number: d.Number, When: d.When, Warm: d.Warm})
	}
	for _, d := range s.Calls.Transfer.SipDestinations {
		destinations = append(destinations, agent.Destination{Name: d.Name, SipURI: d.SipURI, When: d.When, Warm: d.Warm})
	}
	return destinations
}
