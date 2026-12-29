package controller

import (
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentconfig"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SessionSpecOption customizes NewSessionSpec for non-HTTP transports (such as the
// direct audio WebSocket) before device-identity security rules are applied.
type SessionSpecOption func(*session.Spec)

// WithAudioEdge marks the session as carrying audio over edge (always voice, whatever
// the request says about start_voice) before device agent-id rules run.
func WithAudioEdge(edge agent.Edge) SessionSpecOption {
	return func(spec *session.Spec) {
		spec.Text = false
		spec.Edge = edge
	}
}

// NewSessionSpec turns a create-session request, verified caller identity, and optional
// agent config into a complete, security-enforced session.Spec.
//
// The customer and caller ownership come from identity rather than the body. The request
// wins wherever it says anything over config; a field neither mentions falls to session
// defaults. Device security invariants — scoping memory to a verified device's token user
// and assigning a fresh agent id to a device's voice session — are always applied here so
// no caller can omit or reorder them.
func NewSessionSpec(
	request payload.CreateSessionRequest,
	identity reqctx.Identity,
	config *store.AgentConfig,
	opts ...SessionSpecOption,
) session.Spec {
	var spec session.Spec
	if config != nil {
		spec = session.FromConfig(*config)
	}
	spec.ID = schema.Value(request.Id)
	spec.CustomerID = identity.AppID
	// A phone call is a call from the start. Anything else is held in writing until voice
	// is started, which start_voice does as the session opens.
	spec.Text = !schema.Value(request.StartVoice) && request.Phone == nil
	if request.Call != nil {
		spec.CallType, spec.CallID = request.Call.Type, request.Call.Id
	}
	// Over the config's team tag: the backend opening it knows which team the work is for.
	if request.Team != nil {
		spec.Team = *request.Team
	}
	// The conversation is kept in Stream Chat unless it is incognito, which Normalize turns
	// off, so any Chat client can read it back, typed and spoken.
	spec.PersistConversation = true
	spec.ConversationID = schema.Value(request.LegacyConversationId)
	for _, said := range schema.Value(request.History) {
		spec.History = append(spec.History, conversation.HistoryLine{
			Role: string(said.Role), Text: said.Text, Name: schema.Value(said.Name), At: schema.Value(said.CreatedAt),
		})
	}

	spec.Incognito = schema.Value(request.Incognito)
	spec.Ephemeral = schema.Value(request.Ephemeral)
	if schema.Value(request.Instructions) != "" {
		spec.Instructions = *request.Instructions
	}
	spec.NoUI = request.Ui != nil && !*request.Ui
	spec.Title = schema.Override(spec.Title, request.Title)
	spec.Description = schema.Override(spec.Description, request.Description)
	if request.Custom != nil {
		spec.Custom = *request.Custom
	}
	spec.ResumeHistory = agentconfig.ResumeHistoryOr(spec.ResumeHistory, request.ResumeHistory)
	spec.FloorControl = agentconfig.FloorControlOr(spec.FloorControl, request.FloorControl)
	if request.ModelOverwrites != nil {
		spec.ModelOverwrites = ToStoreModelOverwrites(*request.ModelOverwrites)
	}

	spec.Timezone = strings.TrimSpace(schema.Value(request.Timezone))
	spec.UserID = schema.Override(spec.UserID, request.UserId)
	spec.UserName = schema.Override(spec.UserName, request.UserName)
	spec.AgentID = schema.Override(spec.AgentID, request.AgentId)
	if config != nil {
		identifyAs(&spec, config.Identity)
	}
	if request.Greeting != nil {
		var mode string
		spec.Greeting, mode = agentconfig.ParseGreeting(request.Greeting)
		spec.VaryGreeting = mode == store.GreetingVariation
	}
	spec.Navigating = schema.Override(spec.Navigating, request.Navigating)
	spec.LLMTarget = schema.Override(spec.LLMTarget, request.Llm)
	spec.STTTarget = schema.Override(spec.STTTarget, request.Stt)
	spec.TTSTarget = schema.Override(spec.TTSTarget, request.Tts)
	spec.STSTarget = schema.Override(spec.STSTarget, request.Sts)
	spec.SearchTarget = schema.Override(spec.SearchTarget, request.Search)
	spec.Voice = schema.Override(spec.Voice, request.Voice)
	spec.MaxTokens = schema.Override(spec.MaxTokens, request.MaxTokens)
	spec.ToolTimeoutMs = schema.Override(spec.ToolTimeoutMs, request.ToolTimeoutMs)
	spec.MaxToolRounds = schema.Override(spec.MaxToolRounds, request.MaxToolRounds)
	if request.MaxDurationSeconds != nil {
		v := *request.MaxDurationSeconds
		spec.Limits.MaxDurationSeconds = &v
	}
	spec.Backchannel = schema.Override(spec.Backchannel, request.Backchannel)
	spec.MinConfidence = schema.Override(spec.MinConfidence, request.MinConfidence)

	if request.Languages != nil {
		spec.LanguageHints = *request.Languages
	}
	if request.Keyterms != nil {
		spec.Keyterms = *request.Keyterms
	}
	for _, chosen := range schema.Value(request.ConnectorBindings) {
		spec.ConnectorSelections = append(spec.ConnectorSelections,
			session.ConnectorSelection{Name: chosen.Name, ConnectionID: chosen.ConnectionId})
	}
	spec.ReturnURL = schema.Value(request.ReturnUrl)
	// Cost labels are merged rather than replaced: a config labels which agent the spend
	// belongs to and a call labels which conversation, and both are worth billing on.
	if request.Tags != nil {
		if spec.Tags == nil {
			spec.Tags = routing.Tags{}
		}
		for key, tag := range *request.Tags {
			spec.Tags[key] = tag
		}
	}
	if request.Memory != nil && request.Memory.Enabled {
		spec.Memory = session.MemorySpec{
			UserID: schema.Value(request.Memory.UserId),
			AppID:  schema.Value(request.Memory.AppId),
		}
		if request.Memory.Filter != nil {
			spec.Memory.Filter = *request.Memory.Filter
		}
	}
	if request.Phone != nil {
		spec.Phone = &session.PhoneSpec{
			Number:       request.Phone.Number,
			Vendor:       schema.Value(request.Phone.Vendor),
			VendorCallID: schema.Value(request.Phone.VendorCallId),
		}
		if plan := request.Phone.Voicemail; plan != nil {
			spec.Voicemail = &session.VoicemailPlan{}
			if plan.Action == payload.VoicemailActionLeaveMessage {
				spec.Voicemail.Message = schema.Value(plan.Message)
			}
		}
	}
	if request.Video != nil {
		spec.VideoSource = schema.Override(spec.VideoSource, request.Video.Source)
		spec.VideoMaxFrames = schema.Override(spec.VideoMaxFrames, request.Video.MaxFrames)
	}
	if request.Tools != nil {
		for _, tool := range *request.Tools {
			spec.Tools = append(spec.Tools, ToHarnessTool(tool))
		}
	}

	for _, opt := range opts {
		if opt != nil {
			opt(&spec)
		}
	}

	// Ownership comes from the verified credential. Both Caller and CallerKind are
	// recorded because the name is only worth what the kind says it is.
	spec.Caller = identity.Caller
	spec.CallerKind = identity.Kind
	spec.Origin = session.OriginOf(identity.Caller.ServerSide, identity.Kind)
	spec.NameProject(request.ProjectId, identity.Kind)

	// A device may not send memory.user_id: its memories belong to the verified user in its
	// token (never anonymous, never a Stream-reserved id). A backend keeps what it sent.
	if request.Memory != nil && request.Memory.Enabled && identity.IsEndUser() {
		if !validation.ReservedUserID(identity.Caller.UserID) {
			spec.Memory.UserID = identity.Caller.UserID
		}
	}

	// A device's voice session without an agent id would otherwise be keyed by its call id
	// (which the device chooses). Give it a fresh id unless it carries on a conversation or
	// already took one from its config.
	if !identity.ServerSide && !spec.Text && spec.AgentID == "" && spec.ConversationID == "" {
		spec.AgentID = session.NewAgentID()
	}

	return spec
}

// identifyAs gives a new session the user, user name and agent id from its config when the request
// names none.
//
// Why: user_id, user_name and agent_id are server-side only, so the app's backend sets them once
// on the config for its devices' sessions. A user_id or user_name equal to the default counts as
// not sent, because clients generated before CHA-7262 still send the defaults. A session that
// carries on a conversation gets no agent id, since the conversation supplies the one it was kept
// under. An incognito session gets none either: routeArrivingMessage hands a Chat message for
// agent:<agent id> to the newest session under that id that keeps no conversation, so a shared id
// would give one visitor's session another user's message. When a new conversation creates the
// agent id's Chat user, that user gets the config's user_name.
func identifyAs(spec *session.Spec, identity store.AgentIdentity) {
	ActAs(spec, identity)
	if identity.AgentID != "" && spec.AgentID == "" && spec.ConversationID == "" && !spec.Incognito {
		spec.AgentID, spec.AgentIDName = identity.AgentID, identity.UserName
	}
}

// ActAs gives a session the user its config's identity sets wherever it named none
// (identifyAs). A session carried on from its row or forked is rebuilt from the config as it is
// now, and its row keeps no agent user, so it takes the config's too.
func ActAs(spec *session.Spec, identity store.AgentIdentity) {
	if identity.UserID != "" && (spec.UserID == "" || spec.UserID == session.DefaultUserID) {
		spec.UserID = identity.UserID
	}
	if identity.UserName != "" && (spec.UserName == "" || spec.UserName == session.DefaultUserName) {
		spec.UserName = identity.UserName
	}
}

// ToHarnessTool converts a caller-declared session tool to the harness representation.
func ToHarnessTool(tool payload.SessionTool) harness.Tool {
	declared := harness.Tool{
		Name: tool.Name, Description: tool.Description, DisplayTitle: schema.Value(tool.DisplayTitle),
		Interruptible: schema.Value(tool.Interruptible), Timeout: time.Duration(schema.Value(tool.TimeoutMs)) * time.Millisecond,
	}
	if tool.Parameters != nil {
		declared.Parameters = *tool.Parameters
	}
	if tool.Executor != nil && *tool.Executor == payload.SessionToolExecutorClient {
		declared.Client = true
	}
	if approval := tool.Approval; approval != nil {
		declared.Approval = &harness.ToolApproval{
			Title: approval.Title, Message: schema.Value(approval.Message), ReasonArgument: schema.Value(approval.ReasonArgument),
			AllowTitle: schema.Value(approval.AllowTitle), DeclineTitle: schema.Value(approval.DeclineTitle),
		}
	}
	return declared
}

// ToStoreModelOverwrites converts wire model overwrites to the store representation.
func ToStoreModelOverwrites(sent schema.ModelOverwrites) store.ModelOverwrites {
	return store.ModelOverwrites{
		LLM: schema.Value(sent.Llm), STT: schema.Value(sent.Stt), TTS: schema.Value(sent.Tts),
		STS: schema.Value(sent.Sts), Search: schema.Value(sent.Search),
		Thinking:        string(schema.Value(sent.Thinking)),
		Temperature:     sent.Temperature,
		MaxOutputTokens: sent.MaxOutputTokens,
		Verbosity:       string(schema.Value(sent.Verbosity)),
	}
}
