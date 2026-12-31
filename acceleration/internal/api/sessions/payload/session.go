// Package payload defines the wire request and response shapes for session operations.
package payload

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/returnurl"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

const (
	// createSessionOperation is the endpoint name the reserved user id switch logs for createSession.
	createSessionOperation = "CreateSession"

	// teamField is where a refusal of the request's team points.
	teamField = "team"
)

// CreateSessionInput is the createSession request.
type CreateSessionInput struct {
	Body CreateSessionRequest
}

// CreateSessionOutput is the createSession response.
type CreateSessionOutput struct {
	Body Session
}

// CreateSessionRequest is the CreateSessionRequest schema.
type CreateSessionRequest struct {
	Agent             *string                    `json:"agent,omitempty" doc:"The name of the agent config to start from. It must be the name of one of your agent configs. You cannot set both agent and config_id."`
	AgentId           *string                    `json:"agent_id,omitempty" doc:"The ID that groups the transcripts and statistics of the agent. Only a server-side caller can set it. By default, the router uses the agent_id of the agent config. Without one, a voice session of a server-side caller uses the call ID. Other sessions get a new ID." serverside:"true"`
	Backchannel       *bool                      `json:"backchannel,omitempty" doc:"If true, the agent makes short sounds of agreement while a participant speaks." default:"false"`
	Call              *SessionCall               `json:"call,omitempty" doc:"An existing Stream call for the agent to join. By default, the agent joins the call agent:<session id>. If you set call, start_voice must be true. You cannot set both call and phone. Only a server-side caller can set it." serverside:"true"`
	ConnectorBindings *[]SessionConnectorBinding `json:"connector_bindings,omitempty" maxItems:"64" doc:"The connections for the session connector bindings of the agent config. Each connection must be a connection of the verified caller to the connector of the binding. By default, a binding uses the only connection of the caller to its connector."`
	ConfigId          *string                    `json:"config_id,omitempty" doc:"The ID of the agent config to start from. The other fields of this request replace the values of the config. You cannot set both config_id and agent."`
	ContextTruncated  *bool                      `json:"context_truncated,omitempty" doc:"If true, the model context does not contain the older history."`
	Custom            *map[string]interface{}    `json:"custom,omitempty" doc:"Your own data about the session. The router stores it and does not read it. You can query sessions by it."`
	Description       *string                    `json:"description,omitempty" doc:"A long note about the conversation. A session search looks in it and in the title."`
	Ephemeral         *bool                      `json:"ephemeral,omitempty" doc:"If true and the session has no owning user, the router hard-deletes its router-created Stream Chat transcript channel when you delete the session, and prunes the session and channel after 24 hours of inactivity. Only a server-side caller can set it." serverside:"true"`
	Greeting          *schema.Greeting           `json:"greeting,omitempty" doc:"The first words of the agent on the call. It replaces the greeting of the agent config. Only a server-side caller can set it." serverside:"true"`
	History           *[]schema.HistoryMessage   `json:"history,omitempty" doc:"The previous messages of a conversation that your backend stores, oldest first. The model gets them before the first response. The router does not record them. The messages must have 60000 characters of text or fewer in total. Only a server-side caller can set it." maxItems:"100" serverside:"true"`
	Id                *string                    `json:"id,omitempty" doc:"The ID of the session. It must have only the letters A-Z and a-z, digits, \"-\" and \"_\", and 64 characters or fewer. It must not be the ID of an earlier session. The router stores a UUID in lowercase. By default, the router makes a UUIDv7."`
	// LegacyConversationId is the Stream Chat CID a session resumed before v0.6.35, which
	// clients built against an older SDK (the getstream.io Ask panel among them) still send.
	LegacyConversationId *string                 `json:"conversation_id,omitempty" hidden:"true"`
	Incognito            *bool                   `json:"incognito,omitempty" doc:"If true, the router records nothing about the session: no session record, turns, transcript or Stream Chat channel. You cannot fork the session. You cannot get it after it ends." default:"false"`
	Instructions         *string                 `json:"instructions,omitempty" doc:"Instructions for the agent in this session only. They replace the instructions of the agent config. By default, the agent uses the instructions of the config. Only a server-side caller can set them." serverside:"true"`
	Keyterms             *[]string               `json:"keyterms,omitempty" doc:"Words of your business that the transcriber can get wrong. The list must have 100 items or fewer. A provider with no vocabulary support ignores them."`
	Languages            *[]string               `json:"languages,omitempty" doc:"Language hints for all modalities."`
	Llm                  *string                 `json:"llm,omitempty" doc:"The LLM, as provider/model or a capability shortcut. Only a server-side caller can set it. By default, the session uses the llm of the agent config, or llm-fast if there is no config." serverside:"true"`
	MaxDurationSeconds   *int                    `json:"max_duration_seconds,omitempty" minimum:"0" doc:"The maximum duration of a voice call on this session in seconds before the router ends it automatically. It replaces limits.max_duration_seconds of the agent config. Only a server-side caller can set it. By default, the session uses the limit of the config (1800 seconds). The value 0 means unlimited." serverside:"true"`
	MaxTokens            *int                    `json:"max_tokens,omitempty" doc:"The maximum number of tokens in one response of the model. Only a server-side caller can set it." serverside:"true"`
	MaxToolRounds        *int                    `json:"max_tool_rounds,omitempty" doc:"The maximum number of tool rounds after the last user message. After them, the model gets no tools and must answer. With a negative number, the router never removes the tools. Only a server-side caller can set it. Defaults to 8. The value 0 means 8." serverside:"true"`
	Memory               *SessionMemory          `json:"memory,omitempty" doc:"The memory settings of the session. The session has no memory by default."`
	MinConfidence        *float64                `json:"min_confidence,omitempty" doc:"The minimum confidence of the transcript for the agent to answer. Below it, the agent asks what the user meant."`
	ModelOverwrites      *schema.ModelOverwrites `json:"model_overwrites,omitempty" doc:"Settings of the models for this session. Only a server-side caller can set it." serverside:"true"`
	FloorControl         *schema.FloorControl    `json:"floor_control,omitempty" doc:"The model that decides when the agent speaks (the floor) in this session, and the maximum wait after the caller stops. It replaces the floor_control of the agent config. With an empty object, the router uses its default rules. By default, the session uses the floor_control of the agent config. Only a server-side caller can set it." serverside:"true"`
	EndOfTurn            any                     `json:"end_of_turn,omitempty" hidden:"true"` // refused: floor_control's max_wait_ms replaced it
	ResumeHistory        *schema.ResumeHistory   `json:"resume_history,omitempty" doc:"How the router sends the earlier conversation of a continued session to the model. A field that you set replaces the same field of the agent config and of the policies of the app and the organization. The session stores these values and uses them when it opens again. Only a server-side caller can set it." serverside:"true"`
	Navigating           *bool                   `json:"navigating,omitempty" doc:"If true, the agent placed the call. The agent waits until a recording ends and answers phone menus." default:"false"`
	Phone                *SessionPhone           `json:"phone,omitempty" doc:"The phone line of the session. You cannot set both phone and call. Only a server-side caller can set it." serverside:"true"`
	ProjectId            *string                 `json:"project_id,omitempty" doc:"The project of the conversation. From a server-side caller, the router also adds it as the cost tag \"project\", unless tags or the agent config set that tag."`
	ReturnUrl            *string                 `json:"return_url,omitempty" doc:"The page of your app that the browser returns to after a login or a consent that the chat requires. The browser gets connection_id and status in the query. If the app policy sets require_consent_confirmation, the status for a native app scheme or a loopback http URL can be awaiting_confirmation. By default, the browser goes back to the dashboard. The URL must follow the rules of return_url of createAuthorization. A return_url from a client device must also match an entry in allowed_return_urls of the app policy. When you continue or fork a session that a client device opened, the new session keeps the return_url only while an entry still matches it. Otherwise the return_url is dropped, and the continue or fork still succeeds. A fork that a client device makes is checked the same way, whoever opened the session it forks."`
	Search               *string                 `json:"search,omitempty" doc:"The model for web search, or none for no search tool. Only a server-side caller can set it. By default, the session uses the search of the agent config, or search-fast if there is no config." serverside:"true"`
	StartVoice           *bool                   `json:"start_voice,omitempty" doc:"If true, voice starts when the session opens, as with startSessionVoice. The operation returns when the agent is on the call. If you set call, start_voice must be true." default:"false"`
	Sts                  *string                 `json:"sts,omitempty" doc:"The speech-to-speech model. When voice starts, this model hears and speaks, and the session uses no stt, llm or tts. Only a server-side caller can set it. By default, the session uses the sts of the agent config." serverside:"true"`
	Stt                  *string                 `json:"stt,omitempty" doc:"The speech-to-text model. Only a server-side caller can set it. By default, the session uses the stt of the agent config, or en-low-latency if there is no config." serverside:"true"`
	Tags                 *map[string]string      `json:"tags,omitempty" doc:"Cost labels that the router adds to each request of the session. The router merges them with the tags of the agent config. For a key in both, the router uses the value of the session. Only a server-side caller can set it." serverside:"true"`
	Team                 *string                 `json:"team,omitempty" minLength:"1" maxLength:"59" doc:"The team that the router counts the usage of the session under. The spend limits of the team apply. It must have only letters, digits, _, . and -. If the token has a team, the value must be that team. Only a server-side caller can set it. By default, the session uses the team of the token, or the team tag of the agent config." serverside:"true"`
	Timezone             *string                 `json:"timezone,omitempty" doc:"The IANA time zone of the end user, for example Europe/Amsterdam. The agent uses it for dates in this session. If the user is not anonymous and the session is not incognito, the router also stores it as the time zone of the user. It must be a valid IANA time zone."`
	Title                *string                 `json:"title,omitempty" doc:"The title of the conversation. A person reads it in a list. The router can replace it with a title from the conversation of a persistent session. The model does not get it."`
	ToolTimeoutMs        *int                    `json:"tool_timeout_ms,omitempty" doc:"The maximum wait of the model for the result of a tool that the caller or a worker runs, in milliseconds. The timeout_ms of a tool replaces it for that tool. Defaults to 30000. The value 0 means 30000."`
	Tools                *[]SessionTool          `json:"tools,omitempty" doc:"The tools of the caller. For a client device, the list must have 64 items or fewer. For a client device, the tools must be 64 KiB or less in total."`
	Tts                  *string                 `json:"tts,omitempty" doc:"The text-to-speech model. Only a server-side caller can set it. By default, the session uses the tts of the agent config, or en-low-latency if there is no config." serverside:"true"`
	Ui                   *bool                   `json:"ui,omitempty" doc:"If true, the model gets the ui_instructions of the agent config after the instructions. The value false does not remove UI blocks that the model writes. A continued session and a fork use the same value. Defaults to true."`
	UserId               *string                 `json:"user_id,omitempty" doc:"The user ID that the agent uses to join the call. This user does not own the session. Only a server-side caller can set it. By default, the router uses the user ID of the agent config, or vision-agent." serverside:"true"`
	UserName             *string                 `json:"user_name,omitempty" doc:"The name of the agent on the call and in Chat messages. Only a server-side caller can set it. By default, the router uses the user name of the agent config, or Vision Agent." serverside:"true"`
	Video                *schema.SessionVideo    `json:"video,omitempty"`
	Voice                *string                 `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix \"custom:\" to use only your own voices. A speech-to-speech session uses the voice name of the vendor, for example marin at OpenAI. Only a server-side caller can set it." serverside:"true"`
}

func (*CreateSessionRequest) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["max_duration_seconds"].Format = ""
	s.Properties["max_tokens"].Format = ""
	s.Properties["max_tool_rounds"].Format = ""
	s.Properties["tool_timeout_ms"].Format = ""
	return s
}

// Validate checks a new session's request in four steps and stops at the first that fails. First the caller: a
// device that names a conversation it may not gets a 403, and a backend acting for a user id that Stream
// keeps for itself gets a 400 invalid_request. Then the fields, with the call's errors listed before the others
// (400 validation_failed), then the timezone (400 invalid_timezone), then end_of_turn and floor_control
// (400 invalid_request). serverside.Refuse runs before Validate, so a device that sends a server-side field gets a
// 403 before any of these rules.
func (r *CreateSessionRequest) Validate(ctx context.Context) error {
	if err := r.refuseCaller(ctx); err != nil {
		return err
	}
	found := append(field.List(r.validateCall()), r.validateFields(ctx)...)
	if len(found) > 0 {
		return found
	}
	if zone := schema.Value(r.Timezone); zone != "" {
		if _, err := scheduling.LoadZone(zone); err != nil {
			return apierr.InvalidTimezone(fmt.Sprintf("timezone %q does not exist: use an IANA name, for example Europe/Amsterdam",
				quote.Value(zone)))
		}
	}
	if r.EndOfTurn != nil {
		return apierr.ErrEndOfTurn
	}
	if err := r.FloorControl.Validate(); err != nil {
		return apierr.InvalidRequest(err.Error())
	}
	return nil
}

// refuseCaller refuses requests that this caller may not make. A backend may not act for a user id that Stream
// keeps for itself. An anonymous caller may not name a conversation, because nobody checked its user id, so the
// conversation could belong to someone else.
func (r *CreateSessionRequest) refuseCaller(ctx context.Context) error {
	if failure, refused := actingfor.Refuse(ctx, createSessionOperation); refused {
		return failure
	}
	if schema.Value(r.LegacyConversationId) != "" && !reqctx.KindFrom(ctx).Verified() {
		return ErrAnonymousConversation
	}
	return nil
}

// validateFields lists every field of the request that is wrong.
func (r *CreateSessionRequest) validateFields(ctx context.Context) field.Errors {
	var errs field.Errors
	// The same rules as createAuthorization's, since it is the same attempt that seals it.
	if returnURL := schema.Value(r.ReturnUrl); returnURL != "" {
		if err := returnurl.Check(returnURL); err != nil {
			errs = append(errs, *field.Invalid("return_url", err.Error(), nil))
		}
	}
	if plan := r.Phone; plan != nil && plan.Voicemail != nil &&
		plan.Voicemail.Action == VoicemailActionLeaveMessage && strings.TrimSpace(schema.Value(plan.Voicemail.Message)) == "" {
		errs = append(errs, *field.Invalid("phone.voicemail.message",
			fmt.Sprintf("must not be empty or only spaces when action is %q", VoicemailActionLeaveMessage), nil))
	}
	if team := r.Team; team != nil {
		if err := usage.CheckTeam(*team); err != nil {
			errs = append(errs, *field.Invalid(teamField,
				fmt.Sprintf("must have 1 to %d letters, digits, _, . and -", usage.MaxTeamLength), *team))
		} else if signed := routing.AttributionFrom(ctx).Team(); signed != "" && signed != *team {
			errs = append(errs, *field.Invalid(teamField,
				fmt.Sprintf("must be the team %q of the token", signed), *team))
		}
	}
	for _, named := range []struct{ field, userID string }{
		{"user_id", schema.Value(r.UserId)},
		{"agent_id", schema.Value(r.AgentId)},
		{"memory.user_id", memoryUserID(r.Memory)},
	} {
		if err := validation.UserID(named.field, named.userID); err != nil {
			errs = append(errs, *err)
		}
	}
	// A device's memories are those of the user in its token (NewSessionSpec), so only a backend names the user.
	if r.Memory != nil && r.Memory.Enabled && memoryUserID(r.Memory) == "" && reqctx.ServerSideFrom(ctx) {
		errs = append(errs, *field.Invalid("memory.user_id",
			"must not be empty when enabled is true", nil))
	}
	if r.Memory != nil && r.Memory.Filter != nil {
		for _, label := range slices.Sorted(maps.Keys(*r.Memory.Filter)) {
			if memory.Reserved(label) {
				errs = append(errs, *field.Invalid("memory.filter", fmt.Sprintf("must not have the label %q", label), nil))
			}
		}
	}
	if err := validation.UserID("call.id", callAgentID(*r)); err != nil && actingfor.Applies(ctx, createSessionOperation) {
		errs = append(errs, *err)
	}
	if err := validation.RequestID("agent_id", schema.Value(r.AgentId)); err != nil {
		errs = append(errs, *err)
	}
	if r.Call != nil {
		if err := validation.RequestID("call.id", r.Call.Id); err != nil {
			errs = append(errs, *err)
		}
	}
	if r.Tags != nil {
		if err := routing.Tags(*r.Tags).Validate(); err != nil {
			errs = append(errs, *field.Invalid("tags", err.Error(), nil))
		}
	}
	if project := schema.Value(r.ProjectId); project != "" {
		if err := (routing.Tags{"project": project}).Validate(); err != nil {
			errs = append(errs, *field.Invalid("project_id", err.Error(), nil))
		}
	}
	return errs
}

// validateCall reports what is wrong with the call in a backend's request. The session socket refuses
// any call with errSocketCall before Validate runs, so these rules are only ever answered over HTTP.
func (r *CreateSessionRequest) validateCall() *field.Error {
	if r.Call == nil {
		return nil
	}
	var msg string
	switch {
	case r.Phone != nil:
		msg = "must not be set when phone is set"
	case !schema.Value(r.StartVoice):
		msg = "must not be set unless start_voice is true"
	default:
		return nil
	}
	return field.Invalid("call", msg, nil)
}

// callAgentID is the call id a voice session is keyed under as its agent id, when it names no
// agent id of its own (Spec.KeyedAgentID), and empty otherwise.
func callAgentID(request CreateSessionRequest) string {
	if request.Call == nil || schema.Value(request.AgentId) != "" {
		return ""
	}
	return request.Call.Id
}

// memoryUserID is the user id a session's memory names, empty when it names none.
func memoryUserID(memory *SessionMemory) string {
	if memory == nil {
		return ""
	}
	return schema.Value(memory.UserId)
}

// SessionConnectorBinding is the connection a session uses for one of its config's connector
// bindings. The alias pattern is AgentConnectorBinding's, so a name no binding could have is
// refused before the session looks for it. 64 is the most bindings a config holds
// (AgentConnectorBinding), so the most a session can choose for.
type SessionConnectorBinding struct {
	Name         string `json:"name" pattern:"^[a-z]([a-z0-9_-]{0,61}[a-z0-9-])?$" doc:"The alias of the binding in the agent config. It must be the alias of a session binding of the config."`
	ConnectionId string `json:"connection_id" minLength:"1" doc:"The ID of a connection of the caller to the connector of the binding."`
}

func (*SessionConnectorBinding) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The connection that a session uses for a session connector binding of its agent config."
	s.AdditionalProperties = false
	return s
}

// Session is the Session schema.
type Session struct {
	Agent              *string                  `json:"agent,omitempty" doc:"The name of the agent config that the session started from. It does not change when the config gets a new name."`
	AgentId            string                   `json:"agent_id"`
	CallId             string                   `json:"call_id" doc:"The ID of the call while voice runs. It is the session ID, unless the request set call. It is empty while the conversation is in text."`
	CallOutcome        *SessionCallOutcome      `json:"call_outcome,omitempty" doc:"How the call that the router placed for the session ended. Only a server-side caller gets it."`
	CallType           string                   `json:"call_type"`
	ClosedAt           *time.Time               `json:"closed_at,omitempty" doc:"The time when the session ended. It is absent while the session runs."`
	ConfigId           *string                  `json:"config_id,omitempty" doc:"The ID of the agent config of the session. It is absent for a session with no config."`
	ContextTruncated   *bool                    `json:"context_truncated,omitempty" doc:"If true, the model context does not contain the older history."`
	ConversationId     *string                  `json:"conversation_id,omitempty" doc:"The Stream Chat channel of the conversation, for text and speech. It is empty for an incognito session."`
	CreatedAt          time.Time                `json:"created_at"`
	Custom             *map[string]interface{}  `json:"custom,omitempty"`
	Description        *string                  `json:"description,omitempty"`
	EndFault           *schema.SessionEndFault  `json:"end_fault,omitempty" readOnly:"true" doc:"The party that caused end_reason. It is absent while the session runs."`
	EndReason          *schema.SessionEndReason `json:"end_reason,omitempty" readOnly:"true" doc:"The reason why the session ended. It is absent while the session runs, and for old sessions."`
	EndStage           *schema.SessionEndStage  `json:"end_stage,omitempty" readOnly:"true" doc:"The stage of the session when it ended. It is absent while the session runs."`
	ForkedFrom         *string                  `json:"forked_from,omitempty" doc:"The ID of the session that this session continues from. It is absent for a new session."`
	Id                 string                   `json:"id"`
	Incognito          *bool                    `json:"incognito,omitempty" doc:"If true, the router records nothing about the session."`
	Instructions       *string                  `json:"instructions,omitempty" doc:"The instructions of the agent: the session or config instructions while running, or the recorded call prompt after it ends. Only a server-side caller gets it."`
	LastResponseAt     *time.Time               `json:"last_response_at,omitempty" doc:"The time of the last answer of the agent. Use it to sort conversations by recent use."`
	Llm                *string                  `json:"llm,omitempty" doc:"The provider and model that receive each LLM request first, as provider/model. A different model can respond to a request, for example after an error."`
	MaxDurationSeconds *int                     `json:"max_duration_seconds,omitempty" doc:"The maximum duration of a voice call on this session in seconds, or 0 for unlimited. It is absent on a text-only session when neither the session nor its agent config set one."`
	Modality           SessionModality          `json:"modality"`
	Mode               *schema.SessionMode      `json:"mode,omitempty"`
	ModelOverwrites    *schema.ModelOverwrites  `json:"model_overwrites,omitempty"`
	OwnerUserId        *string                  `json:"owner_user_id,omitempty" readOnly:"true" doc:"The ID of the user that owns the session. It is absent if no user owns the session."`
	PinnedAt           *time.Time               `json:"pinned_at,omitempty" doc:"The time when the session was pinned. It is absent if the session is not pinned."`
	ProjectId          *string                  `json:"project_id,omitempty"`
	Region             *string                  `json:"region,omitempty" readOnly:"true" doc:"The shard that stores the session and its logs. It is present on a listed session of a deployment with shards."`
	ReviewNotes        *string                  `json:"review_notes,omitempty" doc:"The reasons for the review score. Only a server-side caller gets it."`
	ReviewScore        *int                     `json:"review_score,omitempty" doc:"The review score of the conversation, from 1 to 5. The router writes it a few seconds after the conversation ends. Only a server-side caller gets it."`
	State              SessionState             `json:"state"`
	Sts                *string                  `json:"sts,omitempty" doc:"The provider and model of a speech-to-speech conversation, after routing selects one."`
	Stt                *string                  `json:"stt,omitempty" doc:"The provider and model of the transcriber, after the agent first hears a person."`
	Subagent           *string                  `json:"subagent,omitempty" doc:"The provider and model of the subagent."`
	Summary            *string                  `json:"summary,omitempty" doc:"A model summary of the conversation, returned by getSession for server-side callers. If an ended session has no review summary, getSession uses description."`
	Team               *string                  `json:"team,omitempty" doc:"The team that the usage of the session counts against. It is the team of the token. If the token has no team, it is the team of the request. If the request has no team, it is the team tag of the agent config. It is absent if the session counts against no team."`
	Text               *bool                    `json:"text,omitempty" doc:"If true, the conversation is in text, with no call."`
	Title              *string                  `json:"title,omitempty"`
	Tts                *string                  `json:"tts,omitempty" doc:"The provider and model of the speech."`
	UserId             string                   `json:"user_id" doc:"The user ID that the agent used to join the call. This user does not own the session: owner_user_id is the owner. It is empty if the router did not record this user for the session."`
	Usage              *schema.CallUsage        `json:"usage,omitempty" doc:"The usage of all models of the conversation, for text and speech, after the conversation ends. Only a server-side caller gets it."`
	Video              *schema.SessionVideo     `json:"video,omitempty"`
	Voice              *string                  `json:"voice,omitempty" doc:"The voice ID of the provider. If the session set no voice, it is the default voice of the provider."`
}

// SessionMemory turns memory on for a session and says whose memories it keeps.
type SessionMemory struct {
	AppId   *string            `json:"app_id,omitempty" doc:"The ID of one deployment of your app. The router stores each memory with this ID. Recall gives only the memories that have the same ID. Use a different ID for each deployment that uses the same memory account. This ID is not a security control, because a device can set it."`
	Enabled bool               `json:"enabled" doc:"If true, the session recalls and stores the memories of one user: the user in the token of a device, or the user_id from a server-side caller."`
	Filter  *map[string]string `json:"filter,omitempty" doc:"Your own labels that limit recall. The router applies the filter together with the user ID. A device can set it, so a filter does not separate the memories of users. To separate memories by group, use a different user_id for each group from your backend. The filter must not have a label that the router writes."`
	UserId  *string            `json:"user_id,omitempty" doc:"The ID of the user whose memories the session recalls and stores. If enabled is true, a server-side caller must set it. Only a server-side caller can set it." serverside:"true"`
}

func (*SessionMemory) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The memory settings of a session."
	return s
}

// SessionModality How the user took part: text for a conversation held in writing, voice for a call, and video once the agent has seen the user's video. It only moves up, from text or voice to video.
type SessionModality string

// Defines values for SessionModality.
const (
	SessionModalityText  SessionModality = "text"
	SessionModalityVideo SessionModality = "video"
	SessionModalityVoice SessionModality = "voice"
)

// Valid indicates whether the value is a known member of the SessionModality enum.
func (e SessionModality) Valid() bool {
	switch e {
	case SessionModalityText:
		return true
	case SessionModalityVideo:
		return true
	case SessionModalityVoice:
		return true
	default:
		return false
	}
}

func (SessionModality) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "SessionModality", "How the user takes part in the session. With text, the conversation is in text. "+
		"With voice, it is on a call. With video, the agent receives video of the user. The value only goes from text or voice to video.",
		"text", "voice", "video")
}

// SessionCall is an existing Stream call for the agent to join.
type SessionCall struct {
	Type string `json:"type" minLength:"1" doc:"The call type, for example default."`
	Id   string `json:"id" minLength:"1" doc:"The ID of the call."`
}

func (*SessionCall) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "An existing Stream call, by its type and ID."
	return s
}

// SessionPhone The number the session acts from, which is what turns transferring on.
type SessionPhone struct {
	Number       string            `json:"number" doc:"One of your own phone numbers, in E.164 format, for example +15551234567."`
	Vendor       *string           `json:"vendor,omitempty" doc:"The vendor that carries the outbound call."`
	VendorCallId *string           `json:"vendor_call_id,omitempty" doc:"The ID of the outbound call at the vendor, for a call that the agent placed. Set it so that the agent can press keys and the router can detect an answering machine from the first words on the call."`
	Voicemail    *SessionVoicemail `json:"voicemail,omitempty" doc:"The action of the agent when an answering machine answers the placed call. The router uses the verdict of the vendor if the placed call sets detect_voicemail. If the vendor of the number cannot detect machines and the session sets vendor_call_id, the router detects them from the first words on the call. By default, the agent talks to a machine as to a person."`
}

func (*SessionPhone) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The phone number of a session. With it, the agent can transfer the call."
	return s
}

// SessionVoicemail is what the agent does when an answering machine picks up.
type SessionVoicemail struct {
	Action  VoicemailAction `json:"action"`
	Message *string         `json:"message,omitempty" maxLength:"1000" doc:"The words that the agent says after the greeting of the machine, or when the call counts as a machine. Then the agent ends the call. If action is leave_message, the message must not be empty or only spaces. The router ignores it if action is hang_up."`
}

func (*SessionVoicemail) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The action of the agent when an answering machine answers."
	return s
}

// VoicemailAction is what the agent does on reaching an answering machine.
type VoicemailAction string

const (
	VoicemailActionHangUp       VoicemailAction = "hang_up"
	VoicemailActionLeaveMessage VoicemailAction = "leave_message"
)

func (VoicemailAction) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "VoicemailAction", "The action of the agent when an answering machine answers. "+
		"With hang_up, the agent ends the call and says nothing. "+
		"With leave_message, the agent says message after the greeting of the machine, or when the call counts as a machine. "+
		"Then the agent ends the call.",
		"hang_up", "leave_message")
}

// SessionCallOutcome is how the call the router placed for a session ended.
type SessionCallOutcome struct {
	Outcome         *schema.CallOutcome `json:"outcome,omitempty" doc:"How the call ended. It is absent while the call rings or runs."`
	AnsweredAt      *time.Time          `json:"answered_at,omitempty" doc:"The time when the person answered and their phone joined the call."`
	DurationSeconds *int                `json:"duration_seconds,omitempty" doc:"The duration of the conversation from answered_at until the phone of the person leaves, in seconds. The router rounds it to the nearest second. It is absent until the phone leaves."`
}

func (*SessionCallOutcome) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "How the call that the router placed for a session ended."
	return s
}

// SessionState Whether the agent is still in the call.
type SessionState string

// Defines values for SessionState.
const (
	Ended SessionState = "ended"
	Live  SessionState = "live"
)

// Valid indicates whether the value is a known member of the SessionState enum.
func (e SessionState) Valid() bool {
	switch e {
	case Ended:
		return true
	case Live:
		return true
	default:
		return false
	}
}

func (SessionState) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "SessionState", "Whether the session still runs.", "live", "ended")
}

// SessionTool One of the caller's own functions. The model is offered it by name and description; running it is the caller's business, over the events socket.
type SessionTool struct {
	Approval     *SessionToolApproval `json:"approval,omitempty"`
	Description  string               `json:"description" doc:"The function of the tool. The model uses it to decide when to call the tool. For a client device, it must have 4096 characters or fewer."`
	DisplayTitle *string              `json:"display_title,omitempty" doc:"A short text about the call for the people in the conversation, for example \"Checking your location\". The ai_tool_call attachment of the reply shows it." maxLength:"80"`
	Executor     *SessionToolExecutor `json:"executor,omitempty" doc:"The side that runs the tool. A client tool runs on the device of a person. In a persistent conversation, the router holds the call until the device of the person whose command it answers responds. Every channel member can read the arguments of the call. The caller answers the call over the events socket. Defaults to server." enum:"server,client"`
	// Interruptible and TimeoutMs are the tool's own, beside the session's.
	Interruptible *bool                   `json:"interruptible,omitempty" doc:"If true, the router cancels a running call when a person interrupts the agent. The events socket gets tool_cancel, and the model answers the new turn without the result."`
	Name          string                  `json:"name"`
	Parameters    *map[string]interface{} `json:"parameters,omitempty" doc:"The arguments, as a JSON Schema object. For a client device, it must be 16 KiB or less as JSON. For a client device, it must have 32 levels or fewer."`
	TimeoutMs     *int                    `json:"timeout_ms,omitempty" doc:"The maximum duration of one call, in milliseconds. After it, the model gets a failure and the events socket gets tool_cancel. By default, or with 0, the tool uses tool_timeout_ms of the session." minimum:"0" maximum:"1800000"`
}

func (*SessionTool) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["executor"].Extensions = map[string]any{"x-enum-varnames": []any{"SessionToolExecutorServer", "SessionToolExecutorClient"}}
	s.Description = "A function of the caller that the model can call. The caller runs it and answers over the events socket."
	return s
}

// SessionToolExecutor is the SessionToolExecutor schema.
type SessionToolExecutor string

// Defines values for SessionToolExecutor.
const (
	SessionToolExecutorClient SessionToolExecutor = "client"
	SessionToolExecutorServer SessionToolExecutor = "server"
)

// Valid indicates whether the value is a known member of the SessionToolExecutor enum.
func (e SessionToolExecutor) Valid() bool {
	switch e {
	case SessionToolExecutorClient:
		return true
	case SessionToolExecutorServer:
		return true
	default:
		return false
	}
}

// SessionToolApproval Says a person must allow each call before it runs. In a persistent conversation the call's ai_tool_call attachment opens as awaiting_approval, addressed to the person whose command it answers (and, for a client tool, their install), and carries this question for their client to ask. The caller collects the answer and reports it over the events socket with tool_approval: allowed, the call goes on as it would have (awaiting_client for a client tool, running otherwise); declined, it is cancelled. The caller still answers the call with tool_result either way. Every channel member can read the question. On a voice call the router asks instead: it does not send the call, answers the model at once with the title, each {argument} in it filled in from the call, and offers the model confirm_tool_call. A cascade says the question as written; a speech-to-speech model is told to ask it in those words. Only a yes within 15 seconds of the question finishing sends the call, under its own id and with approved true, and the tool's timeout starts then. A no, or silence, declines it, and the call is never sent.
type SessionToolApproval struct {
	AllowTitle     *string `json:"allow_title,omitempty" doc:"The label of the button that approves the call." maxLength:"40"`
	DeclineTitle   *string `json:"decline_title,omitempty" doc:"The label of the button that declines the call." maxLength:"40"`
	Message        *string `json:"message,omitempty" doc:"The data that the tool shares, or the action that the tool does, if the person approves the call, for example \"Only your city is shared.\"" maxLength:"240"`
	ReasonArgument *string `json:"reason_argument,omitempty" doc:"The name of a string argument where the model gives the reason for the call. The approval shows the first 160 characters of it as the reason. Every channel member can read it, also for a server tool." maxLength:"64"`
	Title          string  `json:"title" doc:"The question, for example \"Share your location?\". In a tool definition of an agent config, it must not be blank. In a session tool, a blank title asks with the name of the tool." maxLength:"80"`
}

func (*SessionToolApproval) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The approval question that a person must answer before each call of the tool runs. " +
		"In a persistent conversation, the ai_tool_call attachment of the call opens as awaiting_approval for the person whose command it answers. " +
		"Every channel member can read the question. " +
		"The caller sends the answer with tool_approval on the events socket. After a decline, the router shows the call as cancelled. " +
		"The caller must still send tool_result for the call. " +
		"On a voice call, the agent asks the question, with each {argument} filled in from the call, and the model gets confirm_tool_call. " +
		"The router sends the call, with approved true, only if the person says yes within 15 seconds after the question ends. " +
		"The timeout of the tool starts then."
	return s
}
