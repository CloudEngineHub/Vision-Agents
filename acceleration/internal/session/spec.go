package session

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/mock"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// Recall names a conversation to read history out of. Both halves are needed because a
// channel is only readable as the agent it belongs to, and a fork onto a different agent
// still has to read the old one's words.
//
// Messages is the history itself, for a fork read out of what its parent recorded rather
// than out of a channel. When it is set the channel is not read.
//
// A fork carried on is handed its parent's recorded turns up to its cut (Messages). Its parent's
// channel is read again only as a fallback, by a fork that ended here with no cut or whose
// parent could not be re-read, and a channel that can no longer be read then leaves it without
// its parent's turns instead of refusing it (Spec.Reopened).
type Recall struct {
	AgentID        string
	ConversationID string
	Messages       []llm.Message
}

// Spec is a conversation somebody outside this process asked for.
//
// It is deliberately the same set of decisions cmd/agent takes on the command line. The
// difference is only who is deciding: a flag becomes a field, and the process that used to
// be started per call becomes a session in a process that is already running.
type Spec struct {
	// ID is the id the session is held by. Empty is generated as a UUIDv7; one the caller
	// chose has to be a UUID.
	ID string
	// MintedID is an ID the router made, or Stream for a caller of a number, which names no
	// other customer's call.
	MintedID            bool
	PersistConversation bool
	ConversationID      string
	// Thread holds ConversationID on a thread channel (internal/channelbridge), which only
	// the Router sets once it found the channel's channel_threads row (api.threadSession,
	// Manager.resolveThreadChannel). No request sets it.
	Thread bool
	// MembersShared holds ConversationID on a conversation that is open to every member of its
	// channel (persistent.Shared). Manager.Create finds this out while it reads the
	// conversation. No request sets it.
	MembersShared bool
	// Dispatched holds ConversationID on the channel a message the router handed to a worker
	// was written in, which the worker's session answers (Manager.handedOut). The person writes
	// there themselves, so the session writes only its replies. No request sets it.
	Dispatched bool
	// HandedOutBy is the Stream user who wrote the message handed out (Manager.HandOut) on a
	// Dispatched session, the person whose episode cards it may read (callCards.read). Empty
	// for a hand-out that names nobody. No request sets it.
	HandedOutBy string
	// ThreadPerson is the person a thread of one person answers (SMS, WhatsApp, a 1:1 iMessage chat): the
	// Stream user the channel bridge writes their messages as. The scheduling tools are offered
	// for them, and ThreadChannel is the thread channel their tasks keep.
	// Only the Router sets them (api.threadSession); a Slack thread or a Linq group chat has neither.
	ThreadPerson  string
	ThreadChannel string
	// ThreadDelivery is the channel the thread reaches its person on, sms, whatsapp or imessage: where
	// the tasks they schedule there are delivered (api.personalThreads).
	ThreadDelivery   string
	ContextTruncated bool
	// CallID is the call the agent is on while voice is started: agent:<ID>, which joining
	// creates, unless the caller named a call of its own. Empty while the conversation is
	// held in writing.
	CallID string
	// ownCall is whether CallID is the agent:<ID> call joining created rather than one the
	// caller named, which makes it the session's to end for everybody.
	ownCall bool
	// Text holds the conversation in writing: no call is joined, nothing is transcribed
	// and nothing is spoken. Everything between hearing and answering is unchanged, so a
	// text session has the same skills, knowledge and tools a call would have had. Starting
	// voice clears it (Voiced) and stopping it sets it again (Written).
	Text bool
	// heldSTS and heldSubagent are the speech-to-speech model and the subagent the
	// conversation runs on while voice is started, kept while it is held in writing.
	heldSTS      string
	heldSubagent string
	// heldCall is the call voice goes back to once started again: the one it was on when it
	// stopped. Zero is agent:<ID>.
	heldCall Call
	// Edge is a call the caller has already opened, used instead of the manager's own.
	// It is how a conversation is held against something other than a real transport: the
	// manager's factory is handed a spec and cannot be given a particular one back.
	Edge agent.Edge
	// NoReview leaves the conversation unreviewed when it ends. A call is summarised on a
	// model afterwards, which is worth paying for once per caller and not worth paying for
	// once per conversation in a batch that is already being judged.
	NoReview bool
	// CallType defaults to "agent".
	CallType string
	// UserID is who the agent joins the call as.
	UserID string
	// UserName is the display name that goes with it.
	UserName string

	// CustomerID owns the session and is what its usage is billed to. It comes from the
	// trusted header rather than the body, so it is filled in by the API.
	CustomerID string
	// StreamApp is the Stream app the session acts in, its pin: zero for the deployment's
	// own. The manager resolves it once, before anything is done in Stream, and the whole
	// session, its call, its transcript and its records, keeps it.
	StreamApp int64
	// Caller is the end user who asked for the session, which is not the same thing as
	// UserID above: that is who the agent joins the call as, this is who wanted it. It
	// comes from the credential rather than the body, so the API fills it in, and it is
	// what the session's daily limits are counted against. Empty for a session a
	// customer's own backend started, which is not limited.
	Caller routing.Caller
	// CallerKind is what sort of caller that was, and it qualifies Caller.UserID: an
	// anonymous caller may go by any name, so the name alone cannot be what one person's
	// conversation is kept from another by. The API fills it in from the credential.
	CallerKind auth.Kind
	// Origin is who opens this session. Create refuses a spec without one, so a new path that opens
	// a session cannot be taken for the backend by forgetting to say.
	Origin Origin
	// BackendOpened is true when the session was first opened by a kind that is not an end user's.
	// A carry-on keeps the value. It is false unless set, so a path that does not set it checks
	// the carry-on in full.
	BackendOpened bool
	// ServerOpened is true when the session was first opened by a server-side caller, whose kind is
	// auth.KindServer. A carry-on keeps the value. Unlike BackendOpened, it is false for any other kind.
	ServerOpened bool
	// weighed are the connections a delegation's sensitive check weighed for this child agent's
	// session bindings, by alias, "" for none (childRunner.sensitiveComplaint). Its session opens
	// each of those bindings there, so it opens no connection the check did not weigh.
	weighed map[string]string
	// personKind is the caller kind of the person the router's own session answers (ForPerson).
	// Only the permission check reads it, so the session stays the router's and no device owns it.
	personKind auth.Kind
	// inheritedPermissions are the permissions Create does not check again. A carry-on inherits those the
	// ended session used, and CheckedBefore adds those the route checked.
	inheritedPermissions []permission.Name
	// inheritedTools are the tools of the carried-on session. CarriedOn keeps them only when the new
	// caller is of the same kind, and inherited() compares them with the current tools.
	inheritedTools []harness.Tool
	// backendChose is true for a fork of a session the backend opened. Forked sets it, and Create
	// clears it after the check.
	backendChose bool
	// droppedFeatures are the permissions whose features the check took out. Manager.skills reads it,
	// since a skill's camera and scripts are not fields of the spec.
	droppedFeatures []permission.Name
	// opener is the device the session was opened from (routing.ClientFrom on Create), which
	// the turn log puts a turn nobody typed down to.
	opener routing.Client
	// Attribution is who every row the session writes is billed to and asked for by: the key
	// it was opened with, its user and its usage categories, kept for its whole life, and its
	// own id. Create takes it from the context it is given when the spec names no key, which
	// is the request's (routing.AttributionFrom).
	Attribution routing.Attribution
	// ConfigID names the agent config this session was created from, so a call can later
	// say what the agent was configured as. Empty for a session that spelled itself out.
	ConfigID string
	// Role is that config's role (store.AgentConfig.Role). Only a config gives a session one,
	// so a caller cannot ask for what a role is offered.
	Role string
	// AgentName is the name that config was found by, which is what a caller addressed the
	// agent as. Kept alongside the id because it is what a caller filters their old
	// conversations on, and because renaming a config must not rewrite what older sessions
	// were opened against.
	AgentName string
	// AgentID keys transcripts and statistics. Empty means the call id.
	AgentID string
	// AgentIDName is the name the Chat user AgentID is made with when the router makes it for a
	// new conversation: the user_name of the agent config identity that named AgentID. Empty
	// makes it with none.
	AgentIDName string
	// Region is where everything the session does is done: every model it routes to, its
	// knowledge and its sandbox. It is its config's, and a session that spelled itself out
	// names none, which is pricing.DefaultRegion.
	Region string
	// Tags are the caller's own cost labels, carried onto every request the session
	// makes.
	Tags routing.Tags
	// Team is the team the session's work is counted under, its limits included, when the
	// caller that opened it names none: a server-side caller's own choice, or else the agent
	// config's TeamTag. A team the caller's token signed is never moved by it. Not read from
	// Tags, which a device may send.
	Team string
	// ConfigTeam is the agent config's own TeamTag, the one an end user's teams are checked
	// against. Unlike Team, no caller moves it.
	ConfigTeam string
	// ChannelTeam is the Chat team the agent channels the session makes are in: ConfigTeam
	// in an app that keeps each team's configs to its own users (store.AppSettings.AgentTeams),
	// else none. Manager.Create sets it.
	ChannelTeam string

	// Incognito holds the conversation and records nothing about it: no session row, no
	// turns, no transcript. It is the one field that makes a session unfindable afterwards,
	// which is the whole point of it -- a person asking a question they would rather not
	// have kept should not have to trust that a "hidden" flag is honoured everywhere.
	//
	// It forces PersistConversation off, because a channel in Stream Chat is a record.
	//
	// One exception: each connector tool call still leaves its row in the connection's call
	// log (store.ConnectorInvocation), with no session id, no arguments and no results, and
	// the grant changes it causes are audited with no request or session id. The row is the
	// use of a credential, which its owner is owed; nothing in it names the conversation.
	Incognito bool
	// Ephemeral marks an unowned playground or CLI test session whose router-created Stream
	// Chat transcript channel is hard-deleted on DeleteSession and pruned after 24h of inactivity.
	Ephemeral bool
	// runIncognito is true when Manager.Run made the session incognito. The router chose it, so the
	// permission check does not count it as a feature the device asked for.
	runIncognito bool
	// Title and Description are the caller's own names for the conversation, for a list a
	// person reads. Never shown to the model: what a conversation is called is a label on
	// it rather than part of it.
	Title       string
	Description string
	// Project is what the conversation belongs to, which any caller names (NameProject).
	Project string
	// ProjectTag is the project a server-side caller named last, also merged into Tags, so spend
	// breaks down by project without the app labelling it twice. A device names no cost label.
	ProjectTag string
	// tagged is whether Tags holds ProjectTag because it was merged in, not spelled out.
	tagged bool
	// Custom is whatever the caller wants to remember about the session, handed back
	// untouched and never read here. A field this package interpreted would be a field it
	// could break.
	Custom map[string]any
	// ModelOverwrites is what the caller asked to change about the models for this session,
	// over whatever the config decided. The route fields are folded into the targets above
	// during Normalize; the rest reach the conversation model as options.
	ModelOverwrites store.ModelOverwrites
	// ForkedFrom is the session this one continued from, empty for one opened fresh.
	ForkedFrom string
	// ForkPoint is how much of its parent's history a fork carried, kept on its row so a fork
	// carried on from there reads the same history again (Recall). Nil for one opened fresh.
	ForkPoint *store.ForkPoint
	// Reopened is when a persistent text session that ended first opened, set to carry it
	// on under the same id rather than refuse an id already used. A chat is never over for
	// the person writing in it, so its session ending is not the conversation ending.
	Reopened time.Time
	// Recall is the conversation a fork starts from, which is not the conversation it
	// writes into. The parent's words are read out of its channel and given to the model;
	// the fork's own transcript goes into its own channel, so continuing a conversation
	// twice gives two transcripts rather than one with both halves interleaved.
	Recall *Recall
	// History is the conversation so far as the caller kept it, for a caller that holds its
	// own thread and opens a session to answer in it. The model is handed it before the
	// first response, where a resumed conversation's history goes, and it is recorded
	// nowhere: not as turns, not in a transcript, not in Chat.
	History []persistent.HistoryLine
	// Documents are files carried into this session from the conversation it forks, read
	// as text, the caller's own (store.DocumentScope). They are pinned ahead of every reply
	// and kept under this session as well, so a fork of it carries them on.
	Documents []store.ConversationDocument `json:"-"`

	Instructions string
	// Greeting is said on joining without going through the model. Empty means the agent
	// waits to be spoken to.
	Greeting string
	// VaryGreeting has the model say its own variation of Greeting rather than the words.
	VaryGreeting bool
	// Guardrail is a guardrail.md, whole: frontmatter saying how a turn is screened, then
	// the policy in prose. Empty means every turn is answered.
	Guardrail string
	// ReviewInstructions is what the call is judged by once it ends, from the agent's config.
	// Empty is the default scoring guide.
	ReviewInstructions string
	// UIInstructions teach the model to answer with UI, from the agent's config. They follow
	// Instructions in the prompt unless NoUI.
	UIInstructions string
	// NoUI leaves UIInstructions out: the session was opened with ui false, for a caller
	// that shows no UI.
	NoUI bool
	// Navigating tells an agent that placed this call how to get past whatever answers.
	Navigating bool

	// HIPAA keeps the session with vendors under a business associate agreement, from the
	// config's hipaa. Create sets it too when the app's policy asks it of every agent. Attributed
	// carries it onto every request the session makes, and Create refuses the features no such
	// vendor provides (covered).
	HIPAA bool
	// Moderation sends server-side user messages and final assistant replies through Stream
	// Moderation with force_moderation enabled, from the config's moderation.
	Moderation bool

	LLMTarget string
	// LLMFallbacks are tried in order when LLMTarget fails a turn, from the config's
	// llm_fallbacks.
	LLMFallbacks []string
	// LLMDataPolicy is what every language model that works for the session has to do with what
	// it is sent, from the config's llm_data_policy: the conversation's model, its fallbacks, the
	// subagent, and the ones that title, review and control it.
	LLMDataPolicy options.DataPolicy
	// Agents are the app's other text agents a text session may hand work to as tools,
	// from the config's agents.
	Agents []store.ChildAgent
	// within is the session an inline subagent works inside, nil for any other session.
	within *parentTools
	// maxCostMicros is what a run's model calls may cost before Manager.Run ends it. Zero is
	// no limit.
	maxCostMicros int64
	// RunDeadline is when the run this session answers is given up, and zero for a session
	// that is no run. Nothing it hands work to is given longer.
	RunDeadline time.Time
	STTTarget   string
	TTSTarget   string
	// STSTarget routes one native audio model that hears and speaks for itself. Naming
	// one makes this a native session: the agent opens that model and no transcriber,
	// conversation model or voice, so the three targets above are left as they are.
	STSTarget      string
	SubagentTarget string
	// ControllerTarget routes the flow controller. Internal rather than customer-facing:
	// a caller configures the conversation's model, not the classifier that decides who
	// holds the floor, so it is defaulted here rather than read from a config.
	ControllerTarget string
	// SearchTarget routes what the agent finds out about today. Unlike the three above it
	// is not needed for a conversation to happen, so a deployment that routes no search
	// simply leaves the tool unoffered, and so does an agent that names NoSearch.
	SearchTarget string
	// ImageTarget routes the pictures the agent draws. Unlike SearchTarget it has no
	// default and no per-session override: a picture costs enough that only the agent's
	// config turns drawing on, and a device opening a session cannot.
	ImageTarget   string
	Voice         string
	LanguageHints []string
	// Keyterms are the business-specific words a transcriber would otherwise get wrong.
	// A provider that cannot be told about vocabulary ignores them.
	Keyterms []string
	// VisibleTools are the tools whose steps end users see on a persistent conversation's
	// replies, as names or path.Match patterns. Empty shows search and web_search.
	VisibleTools []string
	MaxTokens    int
	Tasks        int

	// Harness is which harness the session runs, from the agent's config. Empty is the
	// default, and so is every session today; a caller cannot choose it.
	Harness string
	// DispatchText hands what an end user writes to the customer's dispatch worker rather
	// than the model, from the agent's config. The model answers only the server.
	DispatchText bool
	// EpisodeCards has a session on a thread channel, an app chat or a phone call start with
	// the person's other cards, and a phone call write its episode card into the caller's
	// omni-channel, from the agent's config: the on mode. EpisodeCardsRecord has the call
	// write its card while no session reads any: the record mode (WritesCards). Both off, the
	// session does what it did before the cards existed.
	EpisodeCards       bool
	EpisodeCardsRecord bool
	// ToolGroups are the agent config's groups of the functions an SDK provides: a session
	// under a config offers only the functions they name, each loaded as its group says.
	ToolGroups []store.ToolGroup
	// ToolOutputRetention is how long the turns this session records keep what any of its
	// tools were given and gave back: options.RetentionNone for not at all, a duration, or
	// empty for as long as the session. The manager sets it to the app's and the
	// organization's policies when the session is created; a tool's group or connector
	// binding can shorten it for that tool (toolLoading.retention).
	ToolOutputRetention options.Retention
	// ResumeHistory is how a conversation the session carries on is handed back to the
	// model: the session request's, else the agent config's. Zero is the router's default.
	ResumeHistory store.ResumeHistory
	// FloorControl is the model that controls the floor, and how long a caller may wait once
	// they stop: the session request's, else the agent config's. Zero is no choice, which the
	// router's default rules (FloorControlOf).
	FloorControl store.FloorControl
	// Scheduling is the agent config's scheduled-task settings: whether the
	// scheduling tools are offered, and the defaults a task takes.
	Scheduling store.AgentScheduling
	// Calls is the agent config's choice of which call tools the agent is offered.
	Calls store.AgentCalls
	// Limits bounds how many concurrent sessions the agent config may run, how long a voice
	// session may last, and how long a voice session may stay idle.
	Limits store.AgentLimits
	// Timezone is the end user's IANA zone for this session, from the session
	// request. Empty resolves at tool time (the user's stored zone, then the
	// config's default). The manager fills it in from the store when it can, so
	// the agent's clock line and the tools agree.
	Timezone string

	// SkillNames are the skills the voice model may hand to the subagent: the agent
	// config's own, or one of the built-in think, recall and explain. Empty means the
	// built-in set, which is only loaded when there is a subagent to run them.
	SkillNames []string
	// ConnectorBindings are the agent config's connector bindings: which connector's tools
	// the session may call, through which connection, and exactly which tools.
	ConnectorBindings []store.ConnectorBinding
	// ConnectorSelections are the connections the caller picked for the config's session
	// bindings, one per alias. Only references: the session checks each against the
	// binding and the verified Caller when it opens, and again on every call.
	ConnectorSelections []ConnectorSelection
	// ReturnURL is the app's page a consent this session asks for in the chat goes back to: the
	// session request's return_url. A device's return_url is checked when the session is created and
	// again when it is continued or forked. Empty is the dashboard.
	ReturnURL string
	// ServerInstructions are what those servers said at initialize about using their
	// tools, added after Instructions. The session fills it in once they are open.
	ServerInstructions string
	// KnowledgeNamespace is what the agent may look things up in. Empty means it knows
	// only what it was told.
	KnowledgeNamespace string
	// PromptCacheTTL is how long the model's cached prefix stays warm, as the config names
	// it (options.PromptCacheTTLs). Empty leaves the provider's default.
	PromptCacheTTL string
	// Sandbox names where the subagent may run code it writes, "daytona" being the one
	// provider there is. Empty means it runs none, and works everything out in its head.
	Sandbox string
	// SandboxOptions is how the sandbox is built and how long code may run in it.
	SandboxOptions sandbox.Config
	// Tools are what the voice model may do rather than say. These are the caller's own
	// functions: the session carries the request out to whoever asked for the session
	// and waits for them to answer it.
	Tools []harness.Tool
	// ToolTimeoutMs bounds how long the model waits on one of them. Zero is the default,
	// defaultToolTimeout.
	ToolTimeoutMs int
	// MaxToolRounds is the reply to a tool result, since the caller last spoke, made to
	// answer rather than reach for another tool. Zero is the agent's default; negative is
	// no limit.
	MaxToolRounds int

	// Backchannel murmurs while a participant is still talking, the way a person does.
	Backchannel bool
	// MinConfidence is how sure the transcriber must be before the agent answers rather
	// than checks what was meant.
	MinConfidence float64

	VideoSource    string
	VideoMaxFrames int
	// configVideo is the video source the agent config gave. The permission check reads it to
	// tell a video the config turned on from one the device's request asked for.
	configVideo string
	// configCaptures is true when a skill the config names captures video. The check looks it up only
	// when the caller may lose session.video. For everyone else it stays false.
	configCaptures bool
	// checkedSkills are the skills the check read. The session loads these, so a skill edited after
	// the check cannot turn the camera on for a device that lost it.
	checkedSkills *harness.Skills

	// Memory scopes what the session recalls and remembers. Without it the agent starts
	// the call knowing nothing but its instructions.
	Memory MemorySpec
	// unremembered is the memory asked for that the session was opened without, its user id
	// holding "*" (Create). Its conversation is kept under it, so a carry-on, which is opened
	// from this spec, opens that conversation again.
	unremembered memory.Scope
	// Phone attaches the session to a number, which is what turns transferring on.
	Phone *PhoneSpec
	// Voicemail is what the session does when the vendor says an answering machine picked
	// up its placed call. Nil carries on as with a person.
	Voicemail *VoicemailPlan

	// CampaignID and ContactID say which piece of outbound work this call is, so a
	// campaign can be told how its contacts went. Both are empty for a call nobody
	// scheduled.
	CampaignID string
	ContactID  string
}

// ConnectorSelection is the connection a caller picked for one session binding, by the
// binding's alias. It never carries a credential.
type ConnectorSelection struct {
	Name         string
	ConnectionID string
}

// conversationScope is the memory the session's conversation is kept under: the one asked for,
// also when the session was opened without it (unremembered).
func (s Spec) conversationScope() memory.Scope {
	if s.Memory.UserID == "" && s.unremembered.UserID != "" {
		return s.unremembered
	}
	return memory.Scope{AppID: s.Memory.AppID, UserID: s.Memory.UserID, Extra: s.Memory.Filter}
}

// KeepMemory gives a spec carried on from its row the memory its conversation is kept under. One
// whose user id holds "*" was opened without memory (Create), and goes on without it, as it does
// when carried on from the spec it ran on: Create then neither checks nor opens memory for it.
func (s *Spec) KeepMemory(kept MemorySpec) {
	if wildcardMemoryUser(kept.UserID) {
		s.Memory, s.unremembered = MemorySpec{}, memory.Scope{AppID: kept.AppID, UserID: kept.UserID, Extra: kept.Filter}
		return
	}
	s.Memory = kept
}

// MemorySpec is the caller's memory filter: who the memories are about, and what narrows
// them further.
type MemorySpec struct {
	// UserID is who the memories belong to. Empty means the customer.
	UserID string
	// AppID separates two deployments sharing one memory account.
	AppID string
	// Filter narrows recall with the caller's own labels.
	Filter map[string]string
}

// VoicemailPlan is the message left on an answering machine. Empty hangs up instead.
type VoicemailPlan struct {
	Message string
}

// PhoneSpec is the number the session acts from.
type PhoneSpec struct {
	// Number is one of the customer's own, which is what a transferred human sees.
	Number string
	// Vendor carries an outbound leg.
	Vendor string
	// VendorCallID is that leg, set for a call the agent placed. Without one the agent
	// has no keypad to press at.
	VendorCallID string
	// To is who was rung, set for a call the agent placed.
	To string
}

// Attributed is the session's attribution as every request made for it carries it. Work done for a
// session that Create has not opened yet, such as hearing a voice note, takes it from here too.
func (s Spec) Attributed() routing.Attribution {
	attribution := s.Attribution
	attribution.HIPAA = attribution.HIPAA || s.HIPAA
	return attribution
}

// llmDataPolicy is the effective language data policy for this session, including HIPAA when
// set on the spec or its attribution.
func (s Spec) llmDataPolicy() options.DataPolicy {
	policy := s.LLMDataPolicy
	if s.HIPAA || s.Attribution.HIPAA {
		hipaa := true
		policy.HIPAA = &hipaa
	}
	return policy
}

// llmRequest builds a policy-aware LLM request carrying this session's region and data rules.
func (s Spec) llmRequest(target string) llmrouter.Request {
	return llmrouter.ForAgent(s.CustomerID, s.Region, s.llmDataPolicy(), target).
		WithAgent(s.AgentID).
		WithCall(s.CallID).
		WithTags(s.Tags)
}

// FromConfig is what a stored agent config means as a spec: everything a caller would
// otherwise have had to spell out. What is left empty is what a config does not decide,
// starting with which call to join.
func FromConfig(config store.AgentConfig) Spec {
	return Spec{
		CustomerID: config.CustomerID,
		ConfigID:   config.ID,
		Role:       config.Role,
		AgentName:  config.Name,
		// Never empty, so the session's knowledge is never reached in another region than its own.
		Region:     cmp.Or(config.Region, pricing.DefaultRegion),
		HIPAA:      config.HIPAA,
		Moderation: config.Moderation,
		// A text agent holds its conversation in writing, so a session created from one
		// joins no call unless the request asks for a voice session explicitly.
		Text:           config.Mode == store.AgentModeText,
		STTTarget:      config.Models.STT,
		TTSTarget:      config.Models.TTS,
		STSTarget:      config.Models.STS,
		Voice:          config.Models.Voice,
		LLMTarget:      config.Models.LLM,
		LLMFallbacks:   config.Models.LLMFallbacks,
		LLMDataPolicy:  config.LanguagePolicy(),
		Agents:         config.Agents,
		SubagentTarget: config.Models.Subagent,
		VideoSource:    config.Video.Source, VideoMaxFrames: config.Video.MaxFrames, configVideo: config.Video.Source,
		SearchTarget:       config.Models.Search,
		ImageTarget:        config.Models.Image,
		Instructions:       config.Instructions,
		Greeting:           config.Greeting,
		VaryGreeting:       config.GreetingMode == store.GreetingVariation,
		Guardrail:          config.Guardrail,
		ReviewInstructions: config.ReviewInstructions,
		UIInstructions:     config.UIInstructions,
		SkillNames:         config.Skills,
		ConnectorBindings:  config.Connectors,
		Keyterms:           config.Keyterms,
		VisibleTools:       config.VisibleTools,
		KnowledgeNamespace: config.KnowledgeNamespace,
		PromptCacheTTL:     config.PromptCacheTTL,
		Sandbox:            config.Sandbox.Provider,
		SandboxOptions:     config.Sandbox.Options,
		Harness:            config.Harness,
		DispatchText:       config.Dispatch.Text,
		EpisodeCards:       config.EpisodeCards.On,
		EpisodeCardsRecord: config.EpisodeCards.Record,
		ToolGroups:         config.ToolGroups,
		ResumeHistory:      config.ResumeHistory,
		FloorControl:       config.FloorControl,
		Scheduling:         config.Scheduling,
		Calls:              config.Calls,
		Limits:             config.Limits,
		Tags:               routing.Tags(config.Tags),
		Team:               configTeam(config.Tags),
		ConfigTeam:         strings.TrimSpace(config.Tags[TeamTag]),
	}
}

// configTeam is the team a config's tags name. One that is no team's name is left out rather
// than failing every session of an agent saved before the tag was a team: config writes
// refuse it now, and it stays a cost label.
func configTeam(tags map[string]string) string {
	team := strings.TrimSpace(tags[TeamTag])
	if usage.CheckTeam(team) != nil {
		return ""
	}
	return team
}

// Normalize fills in the defaults a caller left out and reports what cannot be defaulted.
// What the caller can correct is marked routing.ErrRequest; a missing customer id is the
// router's own mistake and is not.
func (s *Spec) Normalize() error {
	// The overwrites are applied before anything is defaulted, so a target the caller asked
	// for is what gets defaulted around rather than one the config happened to name. A
	// caller who asks for a native model in a text session, say, should be refused for that
	// reason rather than have the refusal depend on which of the two was read first.
	s.applyOverwrites()

	if s.Harness == "" {
		s.Harness = harness.Default
	}
	if s.Harness != harness.Default {
		return routing.Refused(stack.Wrap(fmt.Errorf("the harness %q does not exist", quote.Value(s.Harness))))
	}

	if s.ID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return stack.Wrap(fmt.Errorf("session: generating an id: %w", err))
		}
		s.ID = id.String()
	} else if held, ok := persistent.SessionID(s.ID); ok {
		s.ID = held
	} else {
		return routing.Refused(stack.Wrap(fmt.Errorf(`the id %q must have only the letters A-Z and a-z, digits, "-" and "_", and 64 characters or fewer`,
			quote.Value(s.ID))))
	}

	// Checked before incognito clears the conversation id, so naming both is refused
	// whatever else the request says.
	if err := checkHistory(s.History, s.ConversationID); err != nil {
		return routing.Refused(err)
	}

	// Incognito is honoured here rather than at each of the places that records something,
	// because one place that forgot would be a conversation kept against its caller's
	// wishes. Everything downstream reads the spec, so turning persistence off here turns
	// it off everywhere.
	if s.Incognito {
		s.PersistConversation = false
		s.ConversationID = ""
		s.NoReview = true
	}

	// A project the app named is a cost label as much as it is a grouping, so it is merged into
	// the tags rather than the caller having to say it twice. An explicit tag wins: somebody who
	// spelled out project in tags meant that. The tags are copied: a fork's are its running
	// parent's map.
	if _, named := s.Tags[projectTag]; s.ProjectTag != "" && !named {
		tags := routing.Tags{projectTag: s.ProjectTag}
		maps.Copy(tags, s.Tags)
		s.Tags, s.tagged = tags, true
	}

	s.CallID = joinedCallID(s.CallID)
	// A voice session given no call to join holds its own, named after the session, which
	// joining creates.
	if !s.Text && s.CallID == "" {
		s.CallID, s.CallType, s.ownCall = s.ID, defaultCallType, true
	}
	// A speech-to-speech model is what the conversation speaks with once voice is started,
	// so a session held in writing keeps it rather than running it.
	if s.Text && s.STSTarget != "" {
		s.heldSTS, s.STSTarget = s.STSTarget, ""
	}
	switch {
	case !s.Reopened.IsZero() && !(s.Text && s.PersistConversation && s.ConversationID != ""):
		return routing.Refused(stack.Wrap(errors.New("only a persistent text conversation can open again")))
	case s.Text && s.CallID != "":
		return routing.Refused(stack.Wrap(errors.New("a text session cannot join a call")))
	case s.Text && s.Native():
		return routing.Refused(stack.Wrap(errors.New("a text session cannot use a speech-to-speech model")))
	case s.Native() && s.Voicemail != nil && s.Voicemail.Message != "":
		return routing.Refused(stack.Wrap(errors.New(`a speech-to-speech agent cannot leave a voicemail message: set action to "hang_up"`)))
	}
	if s.CustomerID == "" {
		return stack.Wrap(errors.New("session: a customer id is required"))
	}

	if s.CallType == "" {
		s.CallType = defaultCallType
	}
	if s.UserID == "" {
		s.UserID = defaultUserID
	}
	if s.UserName == "" {
		s.UserName = defaultUserName
	}
	// The agent id keys the transcript and the timings, so a text session is given one of
	// its own rather than the call id it does not have. A session resuming a conversation
	// is given none: the transcript it rejoins was keyed under whichever session opened
	// it, and a second id minted here would not match, so the conversation is asked for
	// the one it was written under instead.
	if s.AgentID == "" && !(s.Text && s.PersistConversation && s.ConversationID != "") {
		s.AgentID = s.KeyedAgentID()
		if s.Text {
			s.AgentID = newID()
		}
	}
	// A native session opens none of the cascade's three models, so none of their targets
	// is defaulted: the call row would otherwise name a model that never ran.
	if s.LLMTarget == "" && !s.Native() {
		s.LLMTarget = defaultLLMTarget
	}
	if s.Text {
		s.heldSubagent, s.SubagentTarget = s.SubagentTarget, ""
	}
	if s.ControllerTarget == "" && !s.Native() {
		s.ControllerTarget = s.controllerTarget()
	}
	if s.SearchTarget == "" {
		s.SearchTarget = defaultSearchTarget
	}
	// Neither speech target means anything without a voice, and defaulting them would
	// have a text session refused by a deployment that routes only a model.
	if !s.Text && !s.Native() {
		if s.STTTarget == "" {
			s.STTTarget = defaultSTTTarget
		}
		if s.TTSTarget == "" {
			s.TTSTarget = defaultTTSTarget
		}
	}

	s.Keyterms = stt.CleanKeyterms(s.Keyterms)
	if len(s.Keyterms) > stt.MaxKeyterms {
		return routing.Refused(stack.Wrap(fmt.Errorf("keyterms must have %d items or fewer", stt.MaxKeyterms)))
	}

	if s.VideoMaxFrames == 0 {
		s.VideoMaxFrames = 1
	}
	if s.VideoMaxFrames < 1 || s.VideoMaxFrames > 8 {
		return routing.Refused(stack.Wrap(errors.New("video.max_frames must be 1 to 8")))
	}

	if err := s.Tags.Validate(); err != nil {
		return routing.Refused(err)
	}
	// A project that is not the tag is as short as one: the session's row is indexed by it. One
	// carried on already has its row.
	if s.Reopened.IsZero() {
		if err := (routing.Tags{projectTag: s.Project}).Validate(); err != nil {
			return routing.Refused(err)
		}
	}
	// A session opened by an end user's device is held to the caller tool size and count caps,
	// except when it carries on or forks a stored conversation without declaring new tools.
	if s.openedByDevice() && s.Reopened.IsZero() && s.ForkedFrom == "" {
		if err := CheckCallerTools(s.Tools); err != nil {
			return routing.Refused(err)
		}
	}
	if err := (harness.Tools{Tools: s.Tools}).Validate(); err != nil {
		return routing.Refused(err)
	}
	return nil
}

// checkHistory refuses history from the caller that the model would not be handed whole.
// The limits are the ones history read back from Chat is cut to, so a caller's thread is
// held to what the router's own would be; a caller is told rather than cut, since only
// it knows which messages matter.
func checkHistory(lines []persistent.HistoryLine, conversationID string) error {
	if len(lines) == 0 {
		return nil
	}
	if conversationID != "" {
		return stack.Wrap(errors.New("you cannot set both history and conversation_id"))
	}
	if len(lines) > persistent.MaxHistoryMessages {
		return stack.Wrap(fmt.Errorf("history must have %d items or fewer", persistent.MaxHistoryMessages))
	}
	size := 0
	for i, line := range lines {
		switch {
		case line.Role != "user" && line.Role != "assistant":
			return stack.Wrap(fmt.Errorf(`history[%d].role must be "user" or "assistant"`, i))
		case line.Text == "":
			return stack.Wrap(fmt.Errorf("history[%d].text must not be empty", i))
		case utf8.RuneCountInString(line.Name) > persistent.MaxAuthorName:
			return stack.Wrap(fmt.Errorf("history[%d].name must have %d characters or fewer", i, persistent.MaxAuthorName))
		}
		size += utf8.RuneCountInString(line.Text)
	}
	if size > persistent.MaxHistoryRunes {
		return stack.Wrap(fmt.Errorf("history must have %d characters of text or fewer in total", persistent.MaxHistoryRunes))
	}
	return nil
}

// KeyedAgentID is the agent id a caller's spec names for the session, before Normalize: its
// own, else a voice session's call id, which Normalize gives it. A text session without one
// is given a new id, which no caller names, so it names none.
func (s Spec) KeyedAgentID() string {
	if s.AgentID != "" || s.Text {
		return s.AgentID
	}
	return joinedCallID(s.CallID)
}

// WritesCards is whether the session's agent config writes episode cards: on or record
// (store.AgentConfig.WritesCards).
func (s Spec) WritesCards() bool {
	return s.EpisodeCards || s.EpisodeCardsRecord
}

// Call is a Stream call: its type and its id.
type Call struct {
	Type string
	ID   string
}

// Holding is the spec with call as the one voice joins once started. The zero Call is
// agent:<ID>.
func (s Spec) Holding(call Call) Spec {
	s.heldCall = call
	if call.ID != "" {
		s.ownCall = false
	}
	return s
}

// Voiced is the spec once voice is started: on the call it holds, else agent:<ID>,
// speaking with the models the conversation was configured with, or the defaults.
func (s Spec) Voiced() Spec {
	if !s.Text {
		return s
	}
	s.Text = false
	if s.heldCall.ID == "" {
		s.CallID, s.CallType, s.ownCall = s.ID, defaultCallType, true
	} else {
		s.CallID, s.CallType = s.heldCall.ID, s.heldCall.Type
	}
	s.heldCall = Call{}
	s.STSTarget, s.heldSTS = s.heldSTS, ""
	s.SubagentTarget, s.heldSubagent = s.heldSubagent, ""
	if !s.Native() {
		if s.STTTarget == "" {
			s.STTTarget = defaultSTTTarget
		}
		if s.TTSTarget == "" {
			s.TTSTarget = defaultTTSTarget
		}
	}
	return s
}

// NameProject sets the project a caller of kind asked for. Nil asks for none.
func (s *Spec) NameProject(project *string, kind auth.Kind) {
	if project == nil {
		return
	}
	s.Project = *project
	if kind != auth.KindServer {
		return
	}
	s.ProjectTag = *project
	if s.tagged {
		// A fork's, merged into the tags of its running parent.
		s.Tags = maps.Clone(s.Tags)
		delete(s.Tags, projectTag)
	}
}

// ownTags are Tags without the project merged into them, which the row keeps as its ProjectTag.
func (s Spec) ownTags() routing.Tags {
	if !s.tagged {
		return s.Tags
	}
	tags := maps.Clone(s.Tags)
	delete(tags, projectTag)
	return tags
}

// KeepTags puts the tags a session's row keeps over the ones its config has now. The config's
// other tags fill only the room routing.TagLimit leaves, in key order, so a config edited since
// the session opened cannot get its reopen refused. Call it after KeepProject: Normalize merges
// the project into the tags, so its slot is held back.
func (s *Spec) KeepTags(row store.AgentSession) {
	if len(row.Tags) == 0 {
		return
	}
	tags := routing.Tags(maps.Clone(row.Tags))
	limit := routing.TagLimit
	if _, named := tags[projectTag]; s.ProjectTag != "" && !named {
		limit--
	}
	for _, key := range slices.Sorted(maps.Keys(s.Tags)) {
		if _, kept := tags[key]; !kept && len(tags) < limit {
			tags[key] = s.Tags[key]
		}
	}
	s.Tags = tags
}

// KeepProject sets the project as a session's row keeps it.
func (s *Spec) KeepProject(row store.AgentSession) {
	s.Project, s.ProjectTag = row.Project, row.TaggedProject()
}

// SetCustom sets one custom field the router itself puts on a session (the scheduled and channel
// markers), creating the map when it is nil.
func (s *Spec) SetCustom(key string, value any) {
	if s.Custom == nil {
		s.Custom = map[string]any{}
	}
	s.Custom[key] = value
}

// Written is the spec once voice is stopped: on no call, and on one model, as Normalize
// leaves a session held in writing.
func (s Spec) Written() Spec {
	if s.Text {
		return s
	}
	s.Text = true
	s.heldCall, s.CallID = Call{Type: s.CallType, ID: s.CallID}, ""
	s.heldSTS, s.STSTarget = s.STSTarget, ""
	if s.LLMTarget == "" {
		s.LLMTarget = defaultLLMTarget
	}
	s.heldSubagent, s.SubagentTarget = s.SubagentTarget, ""
	return s
}

// internalTarget is the model one of the router's own questions runs on: the one asked
// for, unless this conversation is on a mock, in which case it is that mock.
//
// The mock models exist for load tests (performance_benchmark/), and a load test that
// reached a real vendor to decide who holds the floor, or to name the conversation, would
// spend money and wait on a provider on every turn. What a mock conversation is worth
// measuring is the router, so everything the router asks on the way to a reply is asked
// of the mock too.
func (s Spec) internalTarget(asked string) string {
	if mocked(s.LLMTarget) {
		return s.LLMTarget
	}
	return asked
}

// controllerFollowsLLMEnvVar, when true, runs the flow controller on the conversation's own
// model rather than llm-flow, so a model under evaluation also makes the overlap rulings.
const controllerFollowsLLMEnvVar = "ROUTER_CONTROLLER_FOLLOWS_LLM"

// controllerTarget is the model the flow controller runs on when the caller names none.
func (s Spec) controllerTarget() string {
	if follows, _ := strconv.ParseBool(os.Getenv(controllerFollowsLLMEnvVar)); follows && s.LLMTarget != "" {
		return s.LLMTarget
	}
	return s.internalTarget(defaultControllerTarget)
}

// mocked reports whether a target names one of the load-test models.
func mocked(target string) bool {
	return strings.HasPrefix(target, mock.ProviderName+"/")
}

// reviewTarget is the model a finished conversation is reviewed on: the subagent's, or for
// one held in writing, the model that held it.
func (s Spec) reviewTarget() string {
	if s.Text && s.SubagentTarget == "" {
		return s.LLMTarget
	}
	return s.SubagentTarget
}

// joinedCallID is a call id as the session joins it and is keyed under: without the spaces
// around it. Normalize and KeyedAgentID both read a call id through it.
func joinedCallID(id string) string {
	return strings.TrimSpace(id)
}

// ConversationChannel is the type and id of the channel ConversationID names: the channel a
// call's transcript is written into (chatlog.Options.ChannelType and Channel). That is an agent
// channel, or for a Dispatched session, which only the Router opens, a channel of whichever type
// it opened, such as one an agent config answers in (store.AgentConfig.ChatChannels). Both are
// empty for a ConversationID that names neither, whose transcript goes into the agent id's.
func (s Spec) ConversationChannel() (channelType, channel string) {
	channelType, channel, _ = strings.Cut(s.ConversationID, ":")
	if channel == "" || channelType != streamapp.AgentChannelType && !s.Dispatched && !s.Thread {
		return "", ""
	}
	return channelType, channel
}

// TranscriptChannel is the cid of the channel a call's transcript is written into: the
// conversation's agent channel, else the agent id's, as chatlog.New picks it from
// ConversationChannel. Example: conversation_id "messaging:X" under agent id "front-desk" is
// written into agent:front-desk.
func (s Spec) TranscriptChannel() string {
	channelType, channel := s.ConversationChannel()
	if channelType == "" {
		channelType, channel = streamapp.AgentChannelType, s.AgentID
	}
	return channelType + ":" + channel
}

// Shared reports whether more than one verified person writes in the conversation: a thread
// channel (Thread), where everyone in the external thread does, such as a thread in a Slack
// channel. Such a session uses the app's connections only, never one person's: the
// multi-person rule (architecture doc on connectors/planning, «One-way doors» row 7).
func (s Spec) Shared() bool {
	return s.Thread
}

// Native reports whether this session is held by one speech-to-speech model rather than
// the cascade of a transcriber, a conversation model and a voice.
func (s Spec) Native() bool { return s.STSTarget != "" }

// projectTag is the cost label a project is carried as, which is the one the stats rollups
// already break spend down by.
const projectTag = "project"

// TeamTag is the agent config's cost label that is also the team its work is counted under
// (Spec.Team).
const TeamTag = "team"

// applyOverwrites folds what the caller asked to change about the models into the targets.
//
// Route names go onto the spec because that is where the rest of the package looks for
// them; the numbers do not, because they are per-request options rather than routing
// decisions, and they reach the model through LLMOptions instead.
func (s *Spec) applyOverwrites() {
	over := s.ModelOverwrites
	if over.LLM != "" {
		s.LLMTarget = over.LLM
	}
	if over.STT != "" {
		s.STTTarget = over.STT
	}
	if over.TTS != "" {
		s.TTSTarget = over.TTS
	}
	if over.STS != "" {
		s.STSTarget = over.STS
	}
	if over.Search != "" {
		s.SearchTarget = over.Search
	}
}

// LLMOverwrites is what the caller asked to change about the conversation model itself, as
// options to merge over whatever the route resolved.
//
// Separate from the routing half because they travel differently: a target is chosen once
// when the session opens, while these ride along on every request the session makes. The
// field names are the provider's own, which is why thinking arrives here as the reasoning
// effort the providers that support one already speak. The config's cache lifetime rides
// along with them, since it too is sent on every request.
func (s Spec) LLMOverwrites() options.LLM {
	over := s.ModelOverwrites
	return options.LLM{
		ReasoningEffort: over.Thinking,
		Temperature:     over.Temperature,
		MaxOutputTokens: over.MaxOutputTokens,
		Verbosity:       over.Verbosity,
		PromptCacheTTL:  s.PromptCacheTTL,
	}
}

// prompt is what the agent is told to be. An agent that placed the call is told how to get
// through whatever answers, ahead of whatever it was told to do once it has. The agent adds
// the clock line to every turn itself.
func (s Spec) prompt() string {
	var parts []string
	if s.Navigating {
		parts = append(parts, agent.NavigatingInstructions)
	}
	if s.Instructions != "" {
		parts = append(parts, s.Instructions)
	}
	if s.UIInstructions != "" && !s.NoUI {
		parts = append(parts, s.UIInstructions)
	}
	if s.ServerInstructions != "" {
		parts = append(parts, s.ServerInstructions)
	}
	return strings.Join(parts, "\n\n")
}

// duplex is how the agent listens and talks at the same time.
func (s Spec) duplex() agent.DuplexOptions {
	return agent.DuplexOptions{
		Backchannel:   s.Backchannel,
		MinConfidence: s.MinConfidence,
	}
}

// guardedFeature is one feature of a session that a permission guards. A new guarded feature is
// one more row of guardedFeatures.
type guardedFeature struct {
	name permission.Name
	// asked reports whether the device asked for the feature. The check refuses the request when
	// the device lacks the permission. Nil means a device cannot ask for it.
	asked func(Spec) bool
	// configured reports whether the agent config turned the feature on. The device did not choose
	// it, so the check drops it and does not refuse the request. Nil means the config cannot turn it on.
	configured func(Spec) bool
	// drop takes the feature out. A feature the config or a fork can turn on needs one.
	drop func(*Spec)
	// restore puts back what drop took out, with the values in config. Every feature that has a drop
	// and that the config can turn on needs a restore.
	restore func(*Spec, Spec)
	// served reports whether this deployment can give the feature. Nil means every deployment can.
	// A feature the deployment cannot give is not counted, since the session never had it.
	served func(*Manager, Spec) bool
	// forkCopies is true for a feature a fork copies from its parent. In a fork of a backend's
	// session, the backend chose it, so it counts as configured.
	forkCopies bool
	// callerActs is true for a feature that only works if the caller can answer something, such as
	// approvals. A carry-on does not copy it from the backend, because the new caller must pass that
	// check itself.
	callerActs bool
	// runCopies is true for a feature that only a scheduled run for a device's task counts as
	// configured: the run carries it on from the session it continues, and it needs a drop.
	runCopies bool
}

// guardedFeatures lists every guarded feature, in the order a refusal names them.
var guardedFeatures = []guardedFeature{
	{name: permission.SessionVoice, asked: func(s Spec) bool { return !s.Text }},
	{
		name:  permission.SessionVideo,
		asked: func(s Spec) bool { return s.VideoSource != "" && s.VideoSource != s.configVideo },
		// A skill that captures video turns the camera on as a video source does.
		configured: func(s Spec) bool {
			return s.VideoSource != "" && s.VideoSource == s.configVideo || s.configCaptures
		},
		// Manager.skills reads droppedFeatures to stop the skills from capturing.
		drop:       func(s *Spec) { s.VideoSource, s.configCaptures = "", false },
		restore:    func(s *Spec, config Spec) { s.VideoSource, s.configVideo = config.VideoSource, config.configVideo },
		forkCopies: true,
	},
	// Manager.Run sets runIncognito itself, so only a device's request counts.
	{name: permission.SessionIncognito, asked: func(s Spec) bool { return s.Incognito && !s.runIncognito }},
	{name: permission.SessionNavigate, asked: func(s Spec) bool { return s.Navigating }},
	{
		name:       permission.SessionMemory,
		asked:      func(s Spec) bool { return s.Memory.UserID != "" },
		drop:       func(s *Spec) { s.Memory = MemorySpec{} },
		forkCopies: true,
	},
	{
		name:      permission.SessionTools,
		asked:     func(s Spec) bool { return len(s.Tools) > 0 },
		drop:      func(s *Spec) { s.Tools = nil },
		runCopies: true,
	},
	{
		name:       permission.SessionConnectors,
		asked:      func(s Spec) bool { return len(s.ConnectorSelections) > 0 },
		configured: func(s Spec) bool { return len(s.ConnectorBindings) > 0 },
		drop:       func(s *Spec) { s.ConnectorBindings, s.ConnectorSelections = nil, nil },
		restore:    restoreBindings,
		forkCopies: true,
	},
	{
		// A caller who may not approve would wait out every call that needs approval, so it gets
		// none of the bindings that ask for it.
		name:       permission.ToolApprove,
		configured: func(s Spec) bool { return slices.ContainsFunc(s.ConnectorBindings, needsApproval) },
		drop:       (*Spec).dropApprovalBindings,
		restore:    restoreBindings,
		callerActs: true,
	},
	{
		// An empty SearchTarget means the default search, so it counts as on.
		name:       permission.SearchRun,
		configured: func(s Spec) bool { return s.SearchTarget != NoSearch },
		drop:       func(s *Spec) { s.SearchTarget = NoSearch },
		restore:    func(s *Spec, config Spec) { s.SearchTarget = config.SearchTarget },
		served:     (*Manager).searching,
	},
	{
		name:       permission.TaskManage,
		configured: func(s Spec) bool { return s.Scheduling.Enabled },
		drop:       func(s *Spec) { s.Scheduling.Enabled = false },
		restore:    func(s *Spec, config Spec) { s.Scheduling.Enabled = config.Scheduling.Enabled },
	},
	{
		name:       permission.SandboxRun,
		configured: func(s Spec) bool { return s.Sandbox != "" },
		drop:       func(s *Spec) { s.Sandbox = "" },
		restore:    func(s *Spec, config Spec) { s.Sandbox = config.Sandbox },
	},
	{
		// Only a text session offers generate_image, since a voice caller would not hear of a picture.
		name:       permission.ImageGenerate,
		configured: func(s Spec) bool { return s.Text && s.ImageTarget != "" },
		drop:       func(s *Spec) { s.ImageTarget = "" },
		restore:    func(s *Spec, config Spec) { s.ImageTarget = config.ImageTarget },
		served:     func(m *Manager, _ Spec) bool { return m.options.Drawings != nil },
	},
	{
		// Only a text session offers its child agents (Manager.childAgents).
		name:       permission.AgentDelegate,
		configured: func(s Spec) bool { return s.Text && len(s.Agents) > 0 },
		drop:       func(s *Spec) { s.Agents = nil },
		restore:    func(s *Spec, config Spec) { s.Agents = config.Agents },
	},
}

// restoreBindings puts back the config's connector bindings, with the ones that need approval.
func restoreBindings(s *Spec, config Spec) { s.ConnectorBindings = config.ConnectorBindings }

// needsApproval reports whether some call of the binding waits for a person to allow it.
func needsApproval(binding store.ConnectorBinding) bool {
	return len(binding.RequireApproval) > 0
}

// dropApprovalBindings takes out the bindings that need approval and the connections chosen for
// them. A chosen connection whose binding is gone would fail the session. The slices are new,
// because a fork shares its slices with its parent.
func (s *Spec) dropApprovalBindings() {
	var gone []string
	s.ConnectorBindings = slices.DeleteFunc(slices.Clone(s.ConnectorBindings), func(binding store.ConnectorBinding) bool {
		if needsApproval(binding) {
			gone = append(gone, binding.Name)
			return true
		}
		return false
	})
	s.ConnectorSelections = slices.DeleteFunc(slices.Clone(s.ConnectorSelections), func(selection ConnectorSelection) bool {
		return slices.Contains(gone, selection.Name)
	})
}

// on reports whether side turns the feature on. A nil side never does.
func on(side func(Spec) bool, s Spec) bool {
	return side != nil && side(s)
}

// features lists the guarded features the device asked for and those the agent config turned on.
// In a fork of a backend's session, what the fork copied counts as configured. A scheduled run
// for a device's task and the router's session for a person do the same, and they count the
// client tools as configured too.
func (s Spec) features() (asked, configured permission.Features) {
	return s.featuresIn(guardedFeatures)
}

func (s Spec) featuresIn(table []guardedFeature) (asked, configured permission.Features) {
	for _, feature := range table {
		isAsked, isConfigured := on(feature.asked, s), on(feature.configured, s)
		run := s.runForDevice() || s.routerForPerson()
		if (s.backendChose || run) && feature.forkCopies || run && feature.runCopies {
			isAsked, isConfigured = false, isAsked || isConfigured
		}
		if isAsked {
			asked = append(asked, feature.name)
		}
		if isConfigured {
			configured = append(configured, feature.name)
		}
	}
	return asked, configured
}

// dropIn turns off each feature of table by the name of its permission. It returns an error for a
// name with no drop, because that feature would stay on.
func (s *Spec) dropIn(table []guardedFeature, names []permission.Name) error {
	for _, name := range names {
		i := slices.IndexFunc(table, func(feature guardedFeature) bool { return feature.name == name })
		if i < 0 || table[i].drop == nil {
			return fmt.Errorf("session: cannot drop the feature of permission %q", name)
		}
		table[i].drop(s)
		s.droppedFeatures = append(s.droppedFeatures, name)
	}
	return nil
}

// dropped reports whether the check took out the feature of name.
func (s Spec) dropped(name permission.Name) bool {
	return slices.Contains(s.droppedFeatures, name)
}

// HasDroppedFeatures reports whether the permission check took a feature out of the spec.
func (s Spec) HasDroppedFeatures() bool {
	return len(s.droppedFeatures) > 0
}

// RestoreDropped gives back the features that the permission check took out of a device's session,
// with the values in config. A backend that continues the session is not checked, so it gets them back.
func (s *Spec) RestoreDropped(config Spec) {
	for _, name := range s.droppedFeatures {
		i := slices.IndexFunc(guardedFeatures, func(feature guardedFeature) bool { return feature.name == name })
		if i >= 0 && guardedFeatures[i].restore != nil {
			guardedFeatures[i].restore(s, config)
		}
	}
	s.droppedFeatures = nil
}

// Forked marks a fork's spec. When the backend opened the parent, the fork's video, memory and
// connections count as the backend's choice, so checkPermissions drops them and does not refuse them.
func (s *Spec) Forked(backendOpened bool) {
	s.backendChose = backendOpened
}

// ForPerson gives the router's own session the caller kind of the person it answers, for the
// permission check only. The session's owner, CallerKind, stays empty.
func (s *Spec) ForPerson(kind auth.Kind) {
	s.personKind = kind
}

// checkedKind is the caller kind the permission check reads: the caller's, or else the kind of the
// person the router's session answers.
func (s Spec) checkedKind() auth.Kind {
	if s.CallerKind != "" {
		return s.CallerKind
	}
	return s.personKind
}

// Origin is who opens a session. It decides how the permissions of its caller kind are checked.
type Origin string

const (
	// OriginDevice is an end user's device. What it asks for and may not have is refused.
	OriginDevice Origin = "device"
	// OriginBackend is the app's backend. Nothing is checked.
	OriginBackend Origin = "backend"
	// OriginRouter is the router itself, for example for a message in a Chat channel. When the session
	// has a person's caller kind, the router drops what that person may not use. Otherwise it checks nothing.
	OriginRouter Origin = "router"
	// OriginScheduledRun is a scheduled task's run. A device's task loses what that device may not use.
	OriginScheduledRun Origin = "scheduled_run"
)

// CarriedOn sets the new caller of an ended session. A session a device opened is checked in full.
// When the backend opened it, the permissions it already used are not checked again, except those
// that need the caller to answer. A scheduled run uses the permissions of its task's device.
func (s *Spec) CarriedOn(caller routing.Caller, kind auth.Kind) {
	// Delete this if to check every carry-on in full.
	if s.BackendOpened {
		asked, configured := s.features()
		s.inheritedPermissions = slices.DeleteFunc(slices.Concat(asked, configured), callerActs)
		if s.CallerKind == kind {
			s.inheritedTools = s.Tools
		}
	}
	s.Caller, s.CallerKind, s.Origin = caller, kind, OriginOf(caller.ServerSide, kind)
}

// callerActs reports whether the feature called name is marked callerActs.
func callerActs(name permission.Name) bool {
	return slices.ContainsFunc(guardedFeatures, func(feature guardedFeature) bool {
		return feature.name == name && feature.callerActs
	})
}

// CheckedBefore marks permissions that the route checked before it made the spec. Create does not
// check them again, so shadow mode counts a missing one once.
func (s *Spec) CheckedBefore(names []permission.Name) {
	s.inheritedPermissions = slices.Concat(s.inheritedPermissions, names)
}

// inherited returns inheritedPermissions without session.tools when the carry-on changed the tools, so the new tools are checked.
func (s Spec) inherited() []permission.Name {
	if reflect.DeepEqual(s.Tools, s.inheritedTools) {
		return s.inheritedPermissions
	}
	return slices.DeleteFunc(slices.Clone(s.inheritedPermissions), func(name permission.Name) bool {
		return name == permission.SessionTools
	})
}
