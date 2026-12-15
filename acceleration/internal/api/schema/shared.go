package schema

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

// GreetingMode is how a greeting is said.
type GreetingMode string

const (
	GreetingModeExact     GreetingMode = "exact"
	GreetingModeVariation GreetingMode = "variation"
)

func (GreetingMode) Schema(registry huma.Registry) *huma.Schema {
	ref := NamedEnum(registry, "GreetingMode", "How the agent says the greeting. With exact, the agent says the text "+
		"word for word. With variation, the model says a variation of the text on each call. "+
		"A speech-to-speech model always says a variation.",
		string(GreetingModeExact), string(GreetingModeVariation))
	registry.Map()["GreetingMode"].Default = string(GreetingModeExact)
	return ref
}

// Greeting is the Greeting schema.
type Greeting struct {
	Mode *GreetingMode `json:"mode,omitempty"`
	Text string        `json:"text" doc:"The first words of the agent when it joins. If it is empty, the agent waits for a person to speak."`
}

func (*Greeting) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The first words of the agent when it joins, before a person speaks."
	return schema
}

// HistoryMessage is one message of a conversation the caller kept itself. Its name, text
// and created_at are what a TranscriptMessage calls them; a transcript line is not reused
// whole because its speaker and created_at are required, and a caller's thread may know
// neither.
//
// The 256 and 60000 here and the 100 on CreateSessionRequest.history are
// conversation.MaxAuthorName, MaxHistoryRunes and MaxHistoryMessages, which a tag cannot
// name; session.Spec.Normalize refuses past the constants whatever the tags say.
type HistoryMessage struct {
	CreatedAt *time.Time  `json:"created_at,omitempty" doc:"The time of the message. The model gets it next to the message of a person."`
	Name      *string     `json:"name,omitempty" doc:"The name of the author, if several people share the thread. The model gets it as a label." maxLength:"256"`
	Role      HistoryRole `json:"role"`
	Text      string      `json:"text" minLength:"1" maxLength:"60000"`
}

// HistoryRole user is what a person said, assistant what the agent answered.
type HistoryRole string

// Defines values for HistoryRole.
const (
	HistoryRoleAssistant HistoryRole = "assistant"
	HistoryRoleUser      HistoryRole = "user"
)

func (HistoryRole) Schema(registry huma.Registry) *huma.Schema {
	ref := NamedEnum(registry, "HistoryRole", "The author of the message. With user, a person wrote it. With assistant, "+
		"the agent wrote it. To give a system message, set instructions.", "user", "assistant")
	// AgentLogSource has user too, and oapi-codegen prefixes every constant of two enums
	// sharing a value, which would rename the Go SDK's User, Agent, System and Tool. Naming
	// these keeps them, as ConnectionOwnerType does.
	registry.Map()["HistoryRole"].Extensions = map[string]any{
		"x-enum-varnames": []string{"HistoryRoleUser", "HistoryRoleAssistant"},
	}
	return ref
}

// ModelOverwrites What to change about the models for one session, over whatever its agent config decided.
// It is one object rather than a dozen fields at the top level because it is one idea: everything here overrides the config, and a caller reading a session back wants to see what they changed in one place rather than diffed against a config they would have to fetch. Only the safe knobs are here. Instructions and tools are not, because a caller able to rewrite those could make a session impersonate a different agent. A backend sets one session's instructions with the instructions of CreateSessionRequest instead, which a device may not send.
type ModelOverwrites struct {
	Llm             *string                   `json:"llm,omitempty" doc:"The LLM, as provider/model or a capability shortcut. It replaces the llm of the agent config."`
	MaxOutputTokens *int                      `json:"max_output_tokens,omitempty" doc:"The maximum number of tokens in a reply, reasoning included. By default, the provider sets the limit."`
	Search          *string                   `json:"search,omitempty"`
	Sts             *string                   `json:"sts,omitempty" doc:"The speech-to-speech model. If you set it, the session is native and uses no stt, llm or tts, even if the agent config sets them."`
	Stt             *string                   `json:"stt,omitempty"`
	Temperature     *float64                  `json:"temperature,omitempty" doc:"The randomness of the answer. Lower values give more predictable answers. By default, the provider sets the temperature."`
	Thinking        *ModelOverwritesThinking  `json:"thinking,omitempty" doc:"The reasoning effort of the model before it answers. A model that does not reason ignores it." enum:"none,minimal,low,medium,high,max"`
	Tts             *string                   `json:"tts,omitempty"`
	Verbosity       *ModelOverwritesVerbosity `json:"verbosity,omitempty" doc:"The amount of detail in the answer. A model with no verbosity setting ignores it." enum:"low,medium,high"`
}

func (*ModelOverwrites) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_output_tokens"].Format = ""
	schema.Description = "Model settings of one session. They replace the settings of the agent config."
	return schema
}

// ModelOverwritesThinking is the ModelOverwritesThinking schema.
type ModelOverwritesThinking string

// Defines values for ModelOverwritesThinking.
const (
	ModelOverwritesThinkingHigh    ModelOverwritesThinking = "high"
	ModelOverwritesThinkingLow     ModelOverwritesThinking = "low"
	ModelOverwritesThinkingMax     ModelOverwritesThinking = "max"
	ModelOverwritesThinkingMedium  ModelOverwritesThinking = "medium"
	ModelOverwritesThinkingMinimal ModelOverwritesThinking = "minimal"
	ModelOverwritesThinkingNone    ModelOverwritesThinking = "none"
)

// Valid indicates whether the value is a known member of the ModelOverwritesThinking enum.
func (e ModelOverwritesThinking) Valid() bool {
	switch e {
	case ModelOverwritesThinkingHigh:
		return true
	case ModelOverwritesThinkingLow:
		return true
	case ModelOverwritesThinkingMax:
		return true
	case ModelOverwritesThinkingMedium:
		return true
	case ModelOverwritesThinkingMinimal:
		return true
	case ModelOverwritesThinkingNone:
		return true
	default:
		return false
	}
}

// ModelOverwritesVerbosity is the ModelOverwritesVerbosity schema.
type ModelOverwritesVerbosity string

// Defines values for ModelOverwritesVerbosity.
const (
	ModelOverwritesVerbosityHigh   ModelOverwritesVerbosity = "high"
	ModelOverwritesVerbosityLow    ModelOverwritesVerbosity = "low"
	ModelOverwritesVerbosityMedium ModelOverwritesVerbosity = "medium"
)

// Valid indicates whether the value is a known member of the ModelOverwritesVerbosity enum.
func (e ModelOverwritesVerbosity) Valid() bool {
	switch e {
	case ModelOverwritesVerbosityHigh:
		return true
	case ModelOverwritesVerbosityLow:
		return true
	case ModelOverwritesVerbosityMedium:
		return true
	default:
		return false
	}
}

const (
	FloorControlChorusASR      = "stream/chorus-asr"
	FloorControlFlowController = "flow-controller"
)

// FloorControl is the model that controls an agent's floor, and how long a caller may wait
// once they stop.
type FloorControl struct {
	Model     *string `json:"model,omitempty" pattern:"^(stream/chorus-asr|flow-controller)$" example:"stream/chorus-asr" doc:"The model that decides when the agent speaks (the floor). It hears the caller, finds the end of each turn and handles speech over the agent. With flow-controller, the flow controller does this, even if the router default is a model. If you set max_wait_ms, you must set model. If this deployment has no server for stream/chorus-asr, the router refuses that model with a 400 not_configured."`
	MaxWaitMs *int    `json:"max_wait_ms,omitempty" minimum:"1" example:"800" doc:"The longest time in milliseconds that a caller waits for the answer after they stop speaking. The router selects the setting with the fewest interruptions of the caller whose measured p90 wait is within this value. It must be at least the lowest p90 wait of the settings. You cannot set it with flow-controller. By default, the model uses its default setting."`
}

// Validate checks the pure input rules of FloorControl that need no deployment state: a wait
// requires a model, the model is recognized, flow-controller takes no wait, and a wait is
// positive. A nil or empty FloorControl is valid.
func (f *FloorControl) Validate() error {
	if f == nil {
		return nil
	}
	model := Value(f.Model)
	switch {
	case model == "" && f.MaxWaitMs != nil:
		return errors.New("floor_control.model is required when floor_control.max_wait_ms is set")
	case model != "" && model != FloorControlChorusASR && model != FloorControlFlowController:
		return fmt.Errorf("floor_control.model %q does not exist: use %q or %q",
			quote.Value(model), FloorControlChorusASR, FloorControlFlowController)
	case model == FloorControlFlowController && f.MaxWaitMs != nil:
		return fmt.Errorf("floor_control.max_wait_ms must not be set when floor_control.model is %q", FloorControlFlowController)
	case f.MaxWaitMs != nil && *f.MaxWaitMs < 1:
		return errors.New("floor_control.max_wait_ms must be 1 or higher")
	}
	return nil
}

func (*FloorControl) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The model that controls the floor of an agent, and the maximum wait after the caller stops. " +
		"With an empty object, the router uses its default rules. " +
		"In an update, if you do not set it or set it to null, the stored value does not change. " +
		"Any other value replaces the whole stored value."
	schema.AdditionalProperties = false
	return schema
}

// ResumeHistory is how a conversation is handed back to the model when a session carries
// it on.
type ResumeHistory struct {
	IncludeTools  *bool `json:"include_tools,omitempty" doc:"If true, the model gets each reply with its recorded tool calls and results, so the agent does not run its tools again. A reply with no recorded calls comes back as text. Results come back as recorded: credentials are redacted, and a result above 8 KB is cut to its first 2048 characters. Above max_characters, the router replaces the oldest results with [result trimmed] before it removes turns. It does not remove the first message. By default, it is true for a session with tools on a thread channel, for example SMS, WhatsApp, iMessage or Slack, and false for other sessions. A false value overrides true from a broader level."`
	MaxMessages   *int  `json:"max_messages,omitempty" minimum:"1" maximum:"100" doc:"The maximum number of turns that the model gets, newest first. Tool calls and results are not turns. Defaults to 100."`
	MaxCharacters *int  `json:"max_characters,omitempty" minimum:"1000" maximum:"400000" doc:"The maximum number of characters that the model gets, tool calls and results included, at about four characters for each token. The router sends and bills all of them with the first reply after the resume. A model with a cache caches them after that. Set it well below the context window of the model. Defaults to 60000."`
}

func (*ResumeHistory) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How the router gives a conversation back to the model when a session continues it."
	return schema
}

// CallUsage What the call spent, summed over every request it made. Counted once the call is over, so it is absent while one is still running. Requests that failed are included: a model that read the prompt and then fell over is still billed for it.
type CallUsage struct {
	CachedInputTokens int64 `json:"cached_input_tokens" doc:"The part of the input tokens that a provider served from its cache."`
	CostMicros        int64 `json:"cost_micros" doc:"The cost in millionths of a dollar, at the configured rates of the providers."`
	InputTokens       int64 `json:"input_tokens" doc:"All prompt tokens that the models receive, cached tokens included."`
	OutputTokens      int64 `json:"output_tokens" doc:"All tokens that the models generated, reasoning included."`
	Requests          int64 `json:"requests" doc:"The number of model requests, transcription and speech included."`
}

func (*CallUsage) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The usage of all requests of a call, failed requests included. It is absent while the call runs."
	return schema
}

// SessionVideo is the SessionVideo schema.
type SessionVideo struct {
	MaxFrames *int    `json:"max_frames,omitempty" doc:"The number of recent frames for a visual task. Defaults to 1." minimum:"1" maximum:"8"`
	Source    *string `json:"source,omitempty" doc:"The track or processor that gives the video. By default, the session uses the only available source. If there are several sources, you must set it."`
}

func (*SessionVideo) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_frames"].Format = ""
	return schema
}

// SessionMode How the session hears and speaks: a transcriber, a conversation model and a voice; one speech-to-speech model; or in writing.
type SessionMode string

// Defines values for SessionMode.
const (
	SessionModeCascade SessionMode = "cascade"
	SessionModeNative  SessionMode = "native"
	SessionModeText    SessionMode = "text"
)

// Valid indicates whether the value is a known member of the SessionMode enum.
func (e SessionMode) Valid() bool {
	switch e {
	case SessionModeCascade:
		return true
	case SessionModeNative:
		return true
	case SessionModeText:
		return true
	default:
		return false
	}
}

func (SessionMode) Schema(registry huma.Registry) *huma.Schema {
	return NamedEnum(registry, "SessionMode", "How the session hears and speaks. With cascade, it uses a transcriber, "+
		"an LLM and a voice. With native, it uses one speech-to-speech model. With text, the conversation is in text.",
		"cascade", "native", "text")
}

// CallOutcome is how a placed call ended.
type CallOutcome string

const (
	CallOutcomeCompleted CallOutcome = "completed"
	CallOutcomeBusy      CallOutcome = "busy"
	CallOutcomeNoAnswer  CallOutcome = "no_answer"
	CallOutcomeFailed    CallOutcome = "failed"
	CallOutcomeCanceled  CallOutcome = "canceled"
	CallOutcomeUnknown   CallOutcome = "unknown"
)

func (CallOutcome) Schema(registry huma.Registry) *huma.Schema {
	return NamedEnum(registry, "CallOutcome", "How a placed call ended. "+
		"With completed, the person answered and the call ended. "+
		"With busy, the line was busy or the person declined. "+
		"With no_answer, the phone rang and nobody answered. "+
		"With failed, the vendor could not place the call, for example because of an incorrect number or a carrier fault. "+
		"With canceled, the call ended before an answer. "+
		"With unknown, the vendor gave no outcome, and the phone did not join.",
		"completed", "busy", "no_answer", "failed", "canceled", "unknown")
}

// SessionEndReason is why a session ended: a session.EndReasons value a row can keep.
type SessionEndReason string

func (SessionEndReason) Schema(registry huma.Registry) *huma.Schema {
	var values, meanings []string
	for _, info := range session.EndReasons {
		// A session that never opened has no row to keep its reason on.
		if info.Stage == session.StageStarting {
			continue
		}
		values = append(values, string(info.Reason))
		meanings = append(meanings, string(info.Reason)+", "+info.Meaning+
			" (fault "+string(info.Fault)+", stage "+string(info.Stage)+")")
	}
	return NamedEnum(registry, "SessionEndReason", "The reason why the session ended. Each reason has a fault and a stage: "+
		strings.Join(meanings, "; ")+".", values...)
}

// SessionEndFault is whose doing a session's end was.
type SessionEndFault string

func (SessionEndFault) Schema(registry huma.Registry) *huma.Schema {
	return NamedEnum(registry, "SessionEndFault", "The party that caused the end of a session. With none, the agent or the app "+
		"ended it. With caller, the person on the call caused the end. With router, the router caused the end. "+
		"With vendor, a model vendor caused the end. With carrier, the phone carrier caused the end. "+
		"With customer_config, the configuration or the key of the app caused the end. "+
		"With customer_credit, the credit or the spend limits of the organization caused the end.",
		string(session.FaultNone), string(session.FaultCaller), string(session.FaultRouter), string(session.FaultVendor),
		string(session.FaultCarrier), string(session.FaultCustomerConfig), string(session.FaultCustomerCredit))
}

// SessionEndStage is how far a session had got when it ended.
type SessionEndStage string

func (SessionEndStage) Schema(registry huma.Registry) *huma.Schema {
	return NamedEnum(registry, "SessionEndStage", "The stage of a session when it ended. With ringing, no person was on "+
		"the line of the phone call yet. With conversation, the session was open.",
		string(session.StageRinging), string(session.StageConversation))
}
