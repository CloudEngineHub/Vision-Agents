package api

import (
	"encoding/json"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	sessionpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
)

// AgentDispatch What the agent leaves to the customer's own server, which waits on /v1/dispatch. Omitted settings are disabled.
type AgentDispatch struct {
	IncomingCall *DispatchSetting `json:"incoming_call,omitempty" deprecated:"true" doc:"Deprecated: a call to a phone number with no agent config always goes to your dispatch worker."`
	Text         *DispatchSetting `json:"text,omitempty" doc:"If enabled, your dispatch worker answers the messages of end users. Each Stream Chat message of an end user goes to the worker. Each respond command of a client device on the session socket also goes to the worker. Both carry the ID of the session."`
}

func (*AgentDispatch) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The work of the agent that your own dispatch worker does. The worker connects to /v1/dispatch. Each setting is disabled by default. patchAgentConfig changes only the settings that you set."
	return schema
}

// AgentLog is the AgentLog schema.
type AgentLog struct {
	AgentId    string                  `json:"agent_id"`
	ConfigId   string                  `json:"config_id"`
	Cursor     *string                 `json:"cursor,omitempty"`
	Details    *map[string]interface{} `json:"details,omitempty"`
	EventType  string                  `json:"event_type"`
	Id         string                  `json:"id"`
	IngestedAt time.Time               `json:"ingested_at"`
	Message    string                  `json:"message"`
	OccurredAt time.Time               `json:"occurred_at"`
	SessionId  string                  `json:"session_id"`
	Severity   AgentLogSeverity        `json:"severity" enum:"info,warn,error"`
	Source     AgentLogSource          `json:"source" enum:"user,agent,tool,system"`
	UserId     *string                 `json:"user_id,omitempty"`
}

// AgentLogSeverity is the AgentLogSeverity schema.
type AgentLogSeverity string

// Defines values for AgentLogSeverity.
const (
	AgentLogSeverityError AgentLogSeverity = "error"
	AgentLogSeverityInfo  AgentLogSeverity = "info"
	AgentLogSeverityWarn  AgentLogSeverity = "warn"
)

// Valid indicates whether the value is a known member of the AgentLogSeverity enum.
func (e AgentLogSeverity) Valid() bool {
	switch e {
	case AgentLogSeverityError:
		return true
	case AgentLogSeverityInfo:
		return true
	case AgentLogSeverityWarn:
		return true
	default:
		return false
	}
}

// AgentLogSource is the AgentLogSource schema.
type AgentLogSource string

// Defines values for AgentLogSource.
const (
	Agent  AgentLogSource = "agent"
	System AgentLogSource = "system"
	Tool   AgentLogSource = "tool"
	User   AgentLogSource = "user"
)

// Valid indicates whether the value is a known member of the AgentLogSource enum.
func (e AgentLogSource) Valid() bool {
	switch e {
	case Agent:
		return true
	case System:
		return true
	case Tool:
		return true
	case User:
		return true
	default:
		return false
	}
}

// AgentMode Whether the agent is spoken to or written to. A voice agent joins a call, transcribes what it hears and speaks its replies. A text agent holds the same conversation in writing, so it uses neither speech target and a session created from it needs no call to join.
type AgentMode string

// Defines values for AgentMode.
const (
	AgentModeText  AgentMode = "text"
	AgentModeVoice AgentMode = "voice"
)

// Valid indicates whether the value is a known member of the AgentMode enum.
func (e AgentMode) Valid() bool {
	switch e {
	case AgentModeText:
		return true
	case AgentModeVoice:
		return true
	default:
		return false
	}
}

// Call is the Call schema.
type Call struct {
	AgentId      string             `json:"agent_id" doc:"The agent ID of the session."`
	CallId       string             `json:"call_id"`
	CampaignId   *string            `json:"campaign_id,omitempty"`
	ContactId    *string            `json:"contact_id,omitempty"`
	Direction    CallDirection      `json:"direction" enum:"inbound,outbound"`
	EndedAt      *time.Time         `json:"ended_at,omitempty" doc:"The time when the call ended. It is absent while the call runs."`
	FromNumber   *string            `json:"from_number,omitempty"`
	Id           string             `json:"id"`
	Instructions *string            `json:"instructions,omitempty" doc:"The instructions that the agent got on this call."`
	Llm          *string            `json:"llm,omitempty" doc:"The LLM of the call, as a provider/model or a shortcut."`
	LlmUsed      *string            `json:"llm_used,omitempty" doc:"The provider and model of the LLM, after routing selects one. After a failover, it is the last model that the call used. Only getCall returns it."`
	Mode         *SessionMode       `json:"mode,omitempty"`
	Region       *string            `json:"region,omitempty" readOnly:"true" doc:"The shard that stores the call. It is present on a listed call of a deployment with shards."`
	ReviewNotes  *string            `json:"review_notes,omitempty"`
	ReviewScore  *int               `json:"review_score,omitempty" doc:"The review score of the call, from 1 to 5. A model gives it to the last call of a session, after the session ends."`
	SessionId    *string            `json:"session_id,omitempty" doc:"The ID of the session of the call. A session starts a new call each time voice starts or stops. It is absent if the session was deleted."`
	Skills       *[]string          `json:"skills,omitempty" doc:"The names of the skills that the agent can use on this call. If the agent config has no skills, these are the built-in skills."`
	StartedAt    time.Time          `json:"started_at"`
	Sts          *string            `json:"sts,omitempty" doc:"The speech-to-speech model of a native call, as a provider/model or a shortcut. It is absent for a call that uses stt, llm and tts."`
	StsUsed      *string            `json:"sts_used,omitempty" doc:"The provider and model of the speech-to-speech model, after routing selects one. After a failover, it is the last model that the call used. Only getCall returns it."`
	Stt          *string            `json:"stt,omitempty" doc:"The speech-to-text model of the call, as a provider/model or a shortcut."`
	SttUsed      *string            `json:"stt_used,omitempty" doc:"The provider and model of the speech-to-text model, after routing selects one. After a failover, it is the last model that the call used. Only getCall returns it."`
	Subagent     *string            `json:"subagent,omitempty" doc:"The subagent of the call, as a provider/model or a shortcut. It is absent if the call had no subagent."`
	SubagentUsed *string            `json:"subagent_used,omitempty" doc:"The provider and model of the subagent, after routing selects one. Only getCall returns it."`
	Summary      *string            `json:"summary,omitempty" doc:"A summary of the call. A model writes it for the last call of a session, after the session ends."`
	Tags         *map[string]string `json:"tags,omitempty"`
	ToNumber     *string            `json:"to_number,omitempty"`
	Tts          *string            `json:"tts,omitempty" doc:"The text-to-speech model of the call, as a provider/model or a shortcut."`
	TtsUsed      *string            `json:"tts_used,omitempty" doc:"The provider and model of the text-to-speech model, after routing selects one. After a failover, it is the last model that the call used. Only getCall returns it."`
	Usage        *CallUsage         `json:"usage,omitempty"`
	Voice        *string            `json:"voice,omitempty" doc:"The voice that the call requested. It is absent if the call used the default voice of the provider."`
	VoiceUsed    *string            `json:"voice_used,omitempty" doc:"The voice that speaks on the call. Only getCall returns it, while the call runs."`
}

func (*Call) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["review_score"].Format = ""
	return schema
}

// CallEvent is the CallEvent schema.
type CallEvent struct {
	At          time.Time    `json:"at"`
	Kind        DecisionKind `json:"kind"`
	LatencyMs   *float64     `json:"latency_ms,omitempty" doc:"The time in milliseconds that the flow controller took to decide, or that the subagent took to answer. It is absent if the router sent no request to a model."`
	Participant *string      `json:"participant,omitempty" doc:"The ID of the participant that the decision is about."`
	Reason      string       `json:"reason" doc:"The reason for the decision, as text."`
	Said        *string      `json:"said,omitempty" doc:"The text of the decision: the words of the caller, the reply of the agent, the task for the subagent, or the answer or question of the subagent."`
	TurnId      *string      `json:"turn_id,omitempty" doc:"The ID of the turn that the decision is about."`
}

// ClassifyQuestion is the ClassifyQuestion schema.
type ClassifyQuestion struct {
	Instructions string               `json:"instructions" doc:"The question that the model gets." example:"Is the customer asking for a refund?"`
	Levels       *[]string            `json:"levels,omitempty" doc:"The levels of a score question, in order. Describe a concrete situation in each level. A score question must have 2 or more levels."`
	No           *string              `json:"no,omitempty" doc:"The meaning of no, for a question of type noul. Set it if the instructions do not state the meaning."`
	Options      *map[string]string   `json:"options,omitempty" doc:"The options of a choice question, keyed by name. Each value is a description of the option, or an empty string if the name is clear. A choice question must have 2 or more options. If the options do not cover all inputs, add an option for \"none of these\"."`
	Type         ClassifyQuestionType `json:"type"`
	Yes          *string              `json:"yes,omitempty" doc:"The meaning of yes, for a question of type noul. Set it if the instructions do not state the meaning."`
}

func (*ClassifyQuestion) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A question about state, with its type and the criteria of its answers."
	return schema
}

// ClassifyQuestionType noul is yes or no, answered as the probability of yes. choice picks one of named options. score places the state along ordered levels.
type ClassifyQuestionType string

// Defines values for ClassifyQuestionType.
const (
	Choice ClassifyQuestionType = "choice"
	Noul   ClassifyQuestionType = "noul"
	Score  ClassifyQuestionType = "score"
)

// Valid indicates whether the value is a known member of the ClassifyQuestionType enum.
func (e ClassifyQuestionType) Valid() bool {
	switch e {
	case Choice:
		return true
	case Noul:
		return true
	case Score:
		return true
	default:
		return false
	}
}

func (ClassifyQuestionType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ClassifyQuestionType", "The type of a question. With noul, the question is a yes or no question, and the answer is the probability of yes. With choice, the answer is one of the options. With score, the answer is a position on the levels. The position can be between two levels.", "noul", "choice", "score")
}

// CommandReceipt is the CommandReceipt schema.
type CommandReceipt struct {
	AssistantMessageId string `json:"assistant_message_id"`
	RequestId          string `json:"request_id"`
	Duplicate          bool   `json:"duplicate" doc:"If true, a command with this request_id already exists, and the router started no new turn."`
	State              string `json:"state" doc:"The state of the command when the router answered the request: queued, thinking, writing, tools, completed, failed, cancelled or interrupted. The router does not run an interrupted command again."`
	UserMessageId      string `json:"user_message_id"`
}

// ContentPart is the ContentPart schema.
type ContentPart struct {
	union json.RawMessage
}

// AsTextContentPart returns the union data inside the ContentPart as a TextContentPart
func (t ContentPart) AsTextContentPart() (TextContentPart, error) {
	var body TextContentPart
	err := json.Unmarshal(t.union, &body)
	return body, err
}

// FromTextContentPart overwrites any union data inside the ContentPart as the provided TextContentPart
func (t *ContentPart) FromTextContentPart(v TextContentPart) error {
	b, err := json.Marshal(v)
	t.union = b
	return err
}

// AsImageContentPart returns the union data inside the ContentPart as a ImageContentPart
func (t ContentPart) AsImageContentPart() (ImageContentPart, error) {
	var body ImageContentPart
	err := json.Unmarshal(t.union, &body)
	return body, err
}

// FromImageContentPart overwrites any union data inside the ContentPart as the provided ImageContentPart
func (t *ContentPart) FromImageContentPart(v ImageContentPart) error {
	b, err := json.Marshal(v)
	t.union = b
	return err
}

func (t ContentPart) MarshalJSON() ([]byte, error) {
	b, err := t.union.MarshalJSON()
	return b, err
}

func (t *ContentPart) UnmarshalJSON(b []byte) error {
	err := t.union.UnmarshalJSON(b)
	return err
}

type (
	CreateSessionRequest    = sessionpayload.CreateSessionRequest
	SessionConnectorBinding = sessionpayload.SessionConnectorBinding
)

// DataChangeOp is the DataChangeOp schema.
type DataChangeOp string

// Defines values for DataChangeOp.
const (
	Delete DataChangeOp = "delete"
	Insert DataChangeOp = "insert"
	Update DataChangeOp = "update"
)

// Valid indicates whether the value is a known member of the DataChangeOp enum.
func (e DataChangeOp) Valid() bool {
	switch e {
	case Delete:
		return true
	case Insert:
		return true
	case Update:
		return true
	default:
		return false
	}
}

// DataPolicy What a caller requires of what happens to what they send: the audio they had transcribed, or the text they had spoken and the voice speaking it. This is a requirement rather than a description: a request naming one is only routed to a model whose declared handling meets it, and if none does the request is refused rather than sent somewhere that does not.
type DataPolicy struct {
	AllowTraining *bool   `json:"allow_training,omitempty" doc:"If false, the router uses only models whose declared data handling says that the provider does not train on the data. A model with no such declaration counts as a model that trains on the data. By default, there is no training rule."`
	Retention     *string `json:"retention,omitempty" doc:"The maximum time that a provider can store the data: none, or a duration such as 30d or 24h. By default, there is no retention rule." example:"none"`
	Hipaa         *bool   `json:"hipaa,omitempty" doc:"If true, the router uses only models of providers that have a signed business associate agreement (BAA) with this deployment. For health data that HIPAA protects, set it to true. A model on your own provider key and a custom model do not count. By default, there is no BAA rule."`
	Region        *string `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter and up to 31 of a-z, 0-9 and hyphens, such as us or eu" example:"eu" doc:"The region where the router does the work. Available regions: \"us\", \"eu\". Only a model in this region serves the request. If no model runs there, the router refuses the request. By default, the router uses the region of the agent, or \"us\" if there is no agent. For the work of an agent, it must be the region of the agent."`
}

func (*DataPolicy) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The data rules of a request. The router sends the request only to a model whose declared data handling meets these rules and the rules of your organization and app. Otherwise, it refuses the request."
	return schema
}

// DispatchSetting Whether this kind of work is left to the customer's own dispatch worker.
type DispatchSetting string

// Defines values for DispatchSetting.
const (
	Disabled DispatchSetting = "disabled"
	Enabled  DispatchSetting = "enabled"
)

// Valid indicates whether the value is a known member of the DispatchSetting enum.
func (e DispatchSetting) Valid() bool {
	switch e {
	case Disabled:
		return true
	case Enabled:
		return true
	default:
		return false
	}
}

// Harness Which harness the agent's sessions run: what hands work to the subagent, loads skills, compacts the conversation and starts the sandbox. Set on the agent, never on a session. Omit it for the default, the only one there is.
type Harness string

// Defines values for Harness.
const (
	Default Harness = "default"
)

// Valid indicates whether the value is a known member of the Harness enum.
func (e Harness) Valid() bool {
	switch e {
	case Default:
		return true
	default:
		return false
	}
}

// AgentRole is what an agent config is for in the app around it, beyond answering people.
type AgentRole string

// Defines values for AgentRole.
const (
	AgentRoleAgentModerator AgentRole = "agent_moderator"
)

// Valid indicates whether the value is a known member of the AgentRole enum.
func (e AgentRole) Valid() bool {
	switch e {
	case AgentRoleAgentModerator:
		return true
	default:
		return false
	}
}

// EpisodeCardsMode is what an agent config does with episode cards: write none, write them
// and their summaries while no session reads them, or write them and read them.
type EpisodeCardsMode string

// Defines values for EpisodeCardsMode.
const (
	EpisodeCardsOff    EpisodeCardsMode = "off"
	EpisodeCardsRecord EpisodeCardsMode = "record"
	EpisodeCardsOn     EpisodeCardsMode = "on"
)

type (
	HistoryMessage = schema.HistoryMessage
	HistoryRole    = schema.HistoryRole
)

const (
	HistoryRoleAssistant = schema.HistoryRoleAssistant
	HistoryRoleUser      = schema.HistoryRoleUser
)

// ImageContentPart is the ImageContentPart schema.
type ImageContentPart struct {
	ImageUrl ImageSource          `json:"image_url"`
	Type     ImageContentPartType `json:"type" enum:"image_url"`
}

// ImageContentPartType is the ImageContentPartType schema.
type ImageContentPartType string

// Defines values for ImageContentPartType.
const (
	ImageUrl ImageContentPartType = "image_url"
)

// Valid indicates whether the value is a known member of the ImageContentPartType enum.
func (e ImageContentPartType) Valid() bool {
	switch e {
	case ImageUrl:
		return true
	default:
		return false
	}
}

// ImageGenerationStatus Whether the pictures were drawn. A failed generation says why in error_code and error.
type ImageGenerationStatus string

// Defines values for ImageGenerationStatus.
const (
	ImageGenerationStatusCompleted ImageGenerationStatus = "completed"
	ImageGenerationStatusFailed    ImageGenerationStatus = "failed"
)

// Valid indicates whether the value is a known member of the ImageGenerationStatus enum.
func (e ImageGenerationStatus) Valid() bool {
	switch e {
	case ImageGenerationStatusCompleted:
		return true
	case ImageGenerationStatusFailed:
		return true
	default:
		return false
	}
}

func (ImageGenerationStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ImageGenerationStatus", "The status of the image generation. With completed, the generation is done. With failed, error_code and error contain the reason.", "completed", "failed")
}

// ImageOptions are the options for the image generation. If you set size, aspect_ratio, seed, negative_prompt or output_format, the router uses only the models that declared support for it. If no model supports it, the generation fails with unsupported_option.
type ImageOptions struct {
	AspectRatio    *string                   `json:"aspect_ratio,omitempty" doc:"The aspect ratio of the images." pattern:"^[0-9]+:[0-9]+$" example:"1:1"`
	N              *int                      `json:"n,omitempty" doc:"The number of images to generate." minimum:"1" maximum:"4" default:"1"`
	NegativePrompt *string                   `json:"negative_prompt,omitempty" doc:"A description of what the images must not show."`
	OutputFormat   *ImageOptionsOutputFormat `json:"output_format,omitempty" doc:"The file format of the images. By default, the format depends on the model." enum:"png,jpeg"`
	Providers      *[]string                 `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The list must have 16 items or fewer."`
	Seed           *int64                    `json:"seed,omitempty" doc:"The seed of the generation. With the same prompt and seed, the model makes the same images." minimum:"0"`
	Size           *string                   `json:"size,omitempty" doc:"The size of the images in pixels, as width x height. Each side must be 1 to 4096 pixels." pattern:"^[0-9]+x[0-9]+$" example:"1024x1024"`
	Target         *string                   `json:"target,omitempty" doc:"The model, as a provider/model or a shortcut. Defaults to image-fast." example:"image-fast"`
}

func (*ImageOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["n"].Format = ""
	schema.Description = "Options for the image generation. If you set size, aspect_ratio, seed, negative_prompt or output_format, the router uses only models that support it. If no model supports it, the response has the status failed and the error_code unsupported_option."
	return schema
}

// ImageOptionsOutputFormat is the ImageOptionsOutputFormat schema.
type ImageOptionsOutputFormat string

// Defines values for ImageOptionsOutputFormat.
const (
	Jpeg ImageOptionsOutputFormat = "jpeg"
	Png  ImageOptionsOutputFormat = "png"
)

// Valid indicates whether the value is a known member of the ImageOptionsOutputFormat enum.
func (e ImageOptionsOutputFormat) Valid() bool {
	switch e {
	case Jpeg:
		return true
	case Png:
		return true
	default:
		return false
	}
}

// ImageSource is the ImageSource schema.
type ImageSource struct {
	Detail *ImageSourceDetail `json:"detail,omitempty" enum:"auto,low,high"`
	Url    string             `json:"url" doc:"The image, as an absolute HTTP or HTTPS URL or a base64 data URI. The URL must not contain a user name or a password. A data URI must contain a JPEG, PNG, WebP or GIF image."`
}

// AudioSource is a voice note sent with a question.
type AudioSource struct {
	Url string `json:"url" doc:"The voice note, as a public HTTP or HTTPS URL or a base64 data URI, for example data:audio/mp4;base64,.... The audio must be 8 MiB or less. The URL must resolve to a public address."`
}

// ImageSourceDetail is the ImageSourceDetail schema.
type ImageSourceDetail string

// Defines values for ImageSourceDetail.
const (
	ImageSourceDetailAuto ImageSourceDetail = "auto"
	ImageSourceDetailHigh ImageSourceDetail = "high"
	ImageSourceDetailLow  ImageSourceDetail = "low"
)

// Valid indicates whether the value is a known member of the ImageSourceDetail enum.
func (e ImageSourceDetail) Valid() bool {
	switch e {
	case ImageSourceDetailAuto:
		return true
	case ImageSourceDetailHigh:
		return true
	case ImageSourceDetailLow:
		return true
	default:
		return false
	}
}

// KnowledgeDocument is the KnowledgeDocument schema.
type KnowledgeDocument struct {
	Source string `json:"source" maxLength:"256" doc:"The name of the document, for example a file path. If the knowledge base has a document with the same source, the new text replaces it. It must not be empty or only spaces." example:"pricing.md"`
	Text   string `json:"text" doc:"The full text of the document. The router cuts it into passages. If the text has only spaces, the router skips the document."`
}

// KnowledgePassage is the KnowledgePassage schema.
type KnowledgePassage struct {
	Id     string `json:"id"`
	Source string `json:"source" doc:"The source of the document, with the heading of the passage if the passage has one. For a document with numbered pages, it also has the pages of the passage."`
	Text   string `json:"text"`
}

// LlmOptions How this config answers. The names are the response parameters the router already speaks rather than a second vocabulary for the same things. The system prompt is not among them: what the model answers under belongs to the agent asking, not to the config that decides where the asking goes.
type LlmOptions struct {
	DataPolicy      *DataPolicy                `json:"data_policy,omitempty"`
	Format          *LlmOptionsFormat          `json:"format,omitempty" doc:"The format of the answer. With text, the answer is text. With json_object, the answer is one JSON object." enum:"text,json_object"`
	MaxOutputTokens *int                       `json:"max_output_tokens,omitempty"`
	Metadata        *map[string]string         `json:"metadata,omitempty" doc:"Key-value pairs for the provider. Only some providers get them."`
	PromptCacheKey  *string                    `json:"prompt_cache_key,omitempty" doc:"The key of the prompt cache. Requests with the same key and the same prompt prefix can use the cache of the provider. Only some providers use it."`
	Providers       *[]string                  `json:"providers,omitempty" doc:"Models to try in order, if a model fails: provider names, provider/model names or shortcuts. If the list is not empty, the router ignores target. The list must have 16 items or fewer. In a router config, each item must exist in this deployment, except custom/<name> for one of your own models."`
	ReasoningEffort *LlmOptionsReasoningEffort `json:"reasoning_effort,omitempty" doc:"The reasoning effort of the model before it answers. The model must support reasoning and this value." enum:"minimal,low,medium,high"`
	Store           *bool                      `json:"store,omitempty" deprecated:"true" doc:"Deprecated: the router ignores it."`
	Target          *string                    `json:"target,omitempty" doc:"A provider/model or a capability shortcut." example:"llm-fast"`
	Temperature     *float32                   `json:"temperature,omitempty"`
	ToolChoice      *string                    `json:"tool_choice,omitempty" doc:"How the model uses the tools. Available values: \"auto\", \"none\", \"required\". The model must support the value."`
	Verbosity       *LlmOptionsVerbosity       `json:"verbosity,omitempty" enum:"low,medium,high"`
}

func (*LlmOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_output_tokens"].Format = ""
	schema.Description = "Options for the responses of an LLM."
	return schema
}

// MessageContent is the MessageContent schema.
type MessageContent struct {
	union json.RawMessage
}

// AsMessageContent0 returns the union data inside the MessageContent as a MessageContent0
func (t MessageContent) AsMessageContent0() (MessageContent0, error) {
	var body MessageContent0
	err := json.Unmarshal(t.union, &body)
	return body, err
}

// FromMessageContent0 overwrites any union data inside the MessageContent as the provided MessageContent0
func (t *MessageContent) FromMessageContent0(v MessageContent0) error {
	b, err := json.Marshal(v)
	t.union = b
	return err
}

// AsMessageContent1 returns the union data inside the MessageContent as a MessageContent1
func (t MessageContent) AsMessageContent1() (MessageContent1, error) {
	var body MessageContent1
	err := json.Unmarshal(t.union, &body)
	return body, err
}

// FromMessageContent1 overwrites any union data inside the MessageContent as the provided MessageContent1
func (t *MessageContent) FromMessageContent1(v MessageContent1) error {
	b, err := json.Marshal(v)
	t.union = b
	return err
}

func (t MessageContent) MarshalJSON() ([]byte, error) {
	b, err := t.union.MarshalJSON()
	return b, err
}

func (t *MessageContent) UnmarshalJSON(b []byte) error {
	err := t.union.UnmarshalJSON(b)
	return err
}

// MessageContent0 is the MessageContent0 schema.
type MessageContent0 = string

// MessageContent1 is the MessageContent1 schema.
type MessageContent1 = []ContentPart

// Modality What kind of work was done. The first nine are routed across providers; sts is speech to speech, one native audio model in place of a transcriber, a text model and a voice. decision_model is a decision model: it answers named questions about a piece of text with a typed value and the probability behind it rather than with prose, which is what a guardrail asks before a reply is spoken. image is pictures drawn from a prompt. Memory, knowledge and phone are recorded but not routed, since there is one memory store, one knowledge base and one vendor per number, so the provider paths do not serve them while the statistics paths do.
type Modality string

// Defines values for Modality.
const (
	DecisionModel Modality = "decision_model"
	Detection     Modality = "detection"
	Image         Modality = "image"
	Knowledge     Modality = "knowledge"
	Llm           Modality = "llm"
	Memory        Modality = "memory"
	Ocr           Modality = "ocr"
	Phone         Modality = "phone"
	Search        Modality = "search"
	Sts           Modality = "sts"
	Stt           Modality = "stt"
	Tts           Modality = "tts"
)

// Valid indicates whether the value is a known member of the Modality enum.
func (e Modality) Valid() bool {
	switch e {
	case DecisionModel:
		return true
	case Detection:
		return true
	case Image:
		return true
	case Knowledge:
		return true
	case Llm:
		return true
	case Memory:
		return true
	case Ocr:
		return true
	case Phone:
		return true
	case Search:
		return true
	case Sts:
		return true
	case Stt:
		return true
	case Tts:
		return true
	default:
		return false
	}
}

func (Modality) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "Modality", "The kind of model or work. With stt, a model changes speech into text. With tts, a model changes text into speech. With llm, a language model writes text. With sts, one speech-to-speech model hears the user and answers with speech. With search, a provider searches the web. With decision_model, a model answers named questions about a text with a typed value and a probability. With image, a model makes an image from a prompt. With detection, a model finds objects in an image and gives their boxes. With ocr, a model gets the text from an image of a page. With memory, the work is the memory store of the agent. With knowledge, the work is the knowledge base. With phone, the work is phone calls, text messages and 10DLC registration. Only the statistics operations accept memory, knowledge and phone.", "stt", "tts", "llm", "sts", "search", "decision_model", "image", "detection", "ocr", "memory", "knowledge", "phone")
}

// ModelVoice is a built-in voice a native speech model accepts by ID.
type ModelVoice struct {
	Default     *bool   `json:"default,omitempty" doc:"If true, the model uses this voice by default."`
	Description *string `json:"description,omitempty" doc:"A short description of the voice, for example its tone or style."`
	Gender      *string `json:"gender,omitempty" doc:"The gender of the voice, for example \"female\", \"male\" or \"neutral\"."`
	Id          string  `json:"id" example:"marin" doc:"The ID of the voice. Set it in voice to select this voice."`
	Name        string  `json:"name" example:"Marin" doc:"The display name of the voice."`
}

func (*ModelVoice) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A built-in voice of a speech-to-speech model."
	return schema
}

// Provider is the Provider schema.
type Provider struct {
	Benchmark   *ProviderBenchmark `json:"benchmark,omitempty"`
	Description *string            `json:"description,omitempty" doc:"A short description of the model, for example its strengths and speed. It is empty if the deployment has no description for the model."`
	Health      ProviderHealth     `json:"health"`
	Hipaa       bool               `json:"hipaa" doc:"If true, this deployment has a signed business associate agreement (BAA) with the provider for this model."`
	Languages   []string           `json:"languages" nullable:"false"`
	Model       string             `json:"model" example:"eleven_flash_v2_5"`
	Price       *ProviderPrice     `json:"price,omitempty"`
	Provider    string             `json:"provider" example:"elevenlabs"`
	Realtime    bool               `json:"realtime"`
	Region      string             `json:"region" example:"us" doc:"The region where this instance of the model runs. Available regions: \"us\", \"eu\". A model that runs in more than one region has one item for each region. A request uses only the instances in the region of its agent or of its data policy. The default region is \"us\". All instances of a model have the same health."`
	Regions     []string           `json:"regions" nullable:"false" example:"[\"us\",\"eu\"]" doc:"The regions where this model is available. Available regions: \"us\", \"eu\"."`
	Supports    []string           `json:"supports,omitempty" nullable:"false" example:"[\"keyterms\",\"diarize\"]" doc:"The options that the model supports, for example \"keyterms\", \"diarize\" or \"semantic_turns\". If a request sets an option, the router uses only the models that support it. If no model supports it, the request fails. It is absent if the model supports no options."`
	Tier        Tier               `json:"tier"`
	UsageShare  *float64           `json:"usage_share,omitempty" doc:"The share of this model in the requests of the modality from all customers in the last 7 days, from 0 to 1. It is 0 if the model served no requests or the deployment has no statistics."`
	Voices      []ModelVoice       `json:"voices,omitempty" nullable:"false" doc:"The built-in voices of a speech-to-speech model. It is absent if the model has no built-in voices."`
}

// RecordingSource Where the audio to work on comes from. A URL is what every vendor's batch API takes and what anything longer than a clip should use; inline bytes save a caller with a short local file from having to host it somewhere first.
type RecordingSource struct {
	Audio *[]byte `json:"audio,omitempty" doc:"The audio file, base64 encoded. The request body must be 12 MiB or less. Use url for a long recording. You cannot set both audio and url." format:"byte"`
	Url   *string `json:"url,omitempty" doc:"The URL of an audio or video file. The provider downloads the file. You cannot set both audio and url."`
}

func (*RecordingSource) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The audio to transcribe. You must set url or audio."
	return schema
}

// Route is the Route schema.
type Route struct {
	Candidates  []Candidate `json:"candidates" doc:"The models of the shortcut, best first. The order changes with the health of the models." nullable:"false"`
	Description string      `json:"description"`
	Id          string      `json:"id" doc:"The name of the shortcut. Set it in target to use the shortcut." example:"llm-fast"`
	Title       string      `json:"title" example:"Fast conversational"`
}

// RouterConfig is the RouterConfig schema.
type RouterConfig struct {
	CreatedAt time.Time      `json:"created_at"`
	Id        string         `json:"id"`
	Llm       *LlmOptions    `json:"llm,omitempty"`
	Name      string         `json:"name"`
	Search    *SearchOptions `json:"search,omitempty"`
	Sts       *StsOptions    `json:"sts,omitempty"`
	Stt       *SttOptions    `json:"stt,omitempty"`
	Tts       *TtsOptions    `json:"tts,omitempty"`
	SyncHash  string         `json:"sync_hash,omitempty" readOnly:"true" doc:"The hash of the file that the last sync wrote to this config. It is absent if no sync wrote the config, or if the config changed after the last sync."`
	UpdatedAt time.Time      `json:"updated_at"`
}

// Sandbox Where the agent may run code it writes. A text agent runs it itself; a voice agent hands it to the subagent, since running code takes seconds a call has none of. Omit it and the agent works everything out in its head.
type Sandbox string

// Defines values for Sandbox.
const (
	Daytona Sandbox = "daytona"
)

// Valid indicates whether the value is a known member of the Sandbox enum.
func (e Sandbox) Valid() bool {
	switch e {
	case Daytona:
		return true
	default:
		return false
	}
}

// SandboxOptions How the sandbox is built and how long code may run in it. Only meaningful with a sandbox. Omit it for the provider's own Python sandbox and a 30 second run.
type SandboxOptions struct {
	AllowedDomains   *[]string `json:"allowed_domains,omitempty" doc:"The domains that code in the sandbox can connect to, for example api.example.com. If you set it, the sandbox blocks all other domains, even if network is true. It also allows the hosts of a connector binding with sandbox true. You cannot set both allowed_domains and network_allow_list. Each item must be a host name, or *. and a domain, such as *.example.com. An item must not be an IP address or a public suffix such as com or co.uk. An item must be a domain on the internet, not a name such as metadata.google.internal or localhost. An item must not have a scheme, a port or a path." maxItems:"64"`
	Cpu              *int      `json:"cpu,omitempty" doc:"The number of CPUs of the sandbox. The value 0 means the default of the provider." minimum:"0" maximum:"16"`
	DiskGb           *int      `json:"disk_gb,omitempty" doc:"The disk size of the sandbox, in GiB. The value 0 means the default of the provider." minimum:"0" maximum:"100"`
	Image            *string   `json:"image,omitempty" doc:"The container image of the sandbox, for example python:3.13-slim-bookworm. It must have Python. If you set setup, cpu, memory_gb or disk_gb and no image, the sandbox uses a slim Python 3.13 image." maxLength:"256"`
	MemoryGb         *int      `json:"memory_gb,omitempty" doc:"The memory of the sandbox, in GiB. The value 0 means the default of the provider." minimum:"0" maximum:"64"`
	Network          *bool     `json:"network,omitempty" doc:"If true, code in the sandbox can connect to any host, unless you set allowed_domains or network_allow_list. By default, code can connect only to allowed_domains, network_allow_list and the hosts of connector bindings with sandbox true. If you set network_allow_list, the hosts of connector bindings are not added."`
	NetworkAllowList *[]string `json:"network_allow_list,omitempty" doc:"The IPv4 CIDR ranges that code in the sandbox can connect to, for example 203.0.113.0/24. If you set it, the sandbox blocks all other addresses, even if network is true. You cannot set both allowed_domains and network_allow_list. Each item must be an IPv4 CIDR range of public addresses, /8 or narrower. An item must not include a private, loopback, link-local, shared (CGNAT), multicast, reserved or unspecified address. IPv6 ranges are refused. The list must have 10 items or fewer." maxItems:"64"`
	Setup            *[]string `json:"setup,omitempty" doc:"Shell commands that run once on the image when the provider builds it, for example to install packages. The provider stores the built image, so only the first sandbox with the same setup waits for the build. Each command must contain a character that is not white space." maxItems:"32"`
	TimeoutMs        *int      `json:"timeout_ms,omitempty" doc:"The maximum time of one run of code, in milliseconds. Defaults to 30000. The value 0 means 30000. For code that a skill runs, the deadline of the skill also applies." minimum:"0" maximum:"1800000"`
}

func (*SandboxOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The image, resources, network access and run time of the sandbox. They apply only if sandbox is set."
	schema.AdditionalProperties = false
	schema.Properties["setup"].Items.MaxLength = itemLimit(2048)
	schema.Properties["allowed_domains"].Items.MaxLength = itemLimit(253)
	schema.Properties["network_allow_list"].Items.MaxLength = itemLimit(43)
	return schema
}

type (
	Session            = sessionpayload.Session
	SessionMemory      = sessionpayload.SessionMemory
	SessionModality    = sessionpayload.SessionModality
	SessionMode        = schema.SessionMode
	SessionCall        = sessionpayload.SessionCall
	SessionPhone       = sessionpayload.SessionPhone
	SessionVoicemail   = sessionpayload.SessionVoicemail
	VoicemailAction    = sessionpayload.VoicemailAction
	SessionCallOutcome = sessionpayload.SessionCallOutcome
	CallOutcome        = schema.CallOutcome
)

const (
	SessionModalityText  = sessionpayload.SessionModalityText
	SessionModalityVideo = sessionpayload.SessionModalityVideo
	SessionModalityVoice = sessionpayload.SessionModalityVoice

	SessionModeCascade = schema.SessionModeCascade
	SessionModeNative  = schema.SessionModeNative
	SessionModeText    = schema.SessionModeText

	VoicemailActionHangUp       = sessionpayload.VoicemailActionHangUp
	VoicemailActionLeaveMessage = sessionpayload.VoicemailActionLeaveMessage

	CallOutcomeCompleted = schema.CallOutcomeCompleted
	CallOutcomeBusy      = schema.CallOutcomeBusy
	CallOutcomeNoAnswer  = schema.CallOutcomeNoAnswer
	CallOutcomeFailed    = schema.CallOutcomeFailed
	CallOutcomeCanceled  = schema.CallOutcomeCanceled
	CallOutcomeUnknown   = schema.CallOutcomeUnknown
)

// CampaignVoicemailAction is what a campaign's agent does on reaching an answering machine.
type CampaignVoicemailAction string

const (
	CampaignVoicemailActionOff          CampaignVoicemailAction = "off"
	CampaignVoicemailActionHangUp       CampaignVoicemailAction = "hang_up"
	CampaignVoicemailActionLeaveMessage CampaignVoicemailAction = "leave_message"
)

func (CampaignVoicemailAction) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "CampaignVoicemailAction", "The action of the agent when an answering machine answers the call. "+
		"With off, the agent continues the call as with a person. "+
		"With hang_up, the agent ends the call and says nothing. "+
		"With leave_message, the agent says the text of message, then ends the call.",
		"off", "hang_up", "leave_message")
}

// SessionRespondCommand is the SessionRespondCommand schema.
type SessionRespondCommand struct {
	RequestId *string                   `json:"request_id,omitempty" doc:"A unique ID for each question. The SDKs make it. A retry with the same ID and content starts no new turn. You must set it in a text conversation that is personal and persistent. A session with no Stream Chat conversation ignores it." pattern:"^[A-Za-z0-9_-]{1,128}$"`
	Images    *[]ImageSource            `json:"images,omitempty"`
	Text      string                    `json:"text"`
	Type      SessionRespondCommandType `json:"type" enum:"respond"`
}

// SessionRespondCommandType is the SessionRespondCommandType schema.
type SessionRespondCommandType string

// Defines values for SessionRespondCommandType.
const (
	Respond SessionRespondCommandType = "respond"
)

// Valid indicates whether the value is a known member of the SessionRespondCommandType enum.
func (e SessionRespondCommandType) Valid() bool {
	switch e {
	case Respond:
		return true
	default:
		return false
	}
}

// SessionSettingsRequestThinking is the SessionSettingsRequestThinking schema.
type SessionSettingsRequestThinking string

// Defines values for SessionSettingsRequestThinking.
const (
	SessionSettingsRequestThinkingHigh    SessionSettingsRequestThinking = "high"
	SessionSettingsRequestThinkingLow     SessionSettingsRequestThinking = "low"
	SessionSettingsRequestThinkingMax     SessionSettingsRequestThinking = "max"
	SessionSettingsRequestThinkingMedium  SessionSettingsRequestThinking = "medium"
	SessionSettingsRequestThinkingMinimal SessionSettingsRequestThinking = "minimal"
	SessionSettingsRequestThinkingNone    SessionSettingsRequestThinking = "none"
)

// Valid indicates whether the value is a known member of the SessionSettingsRequestThinking enum.
func (e SessionSettingsRequestThinking) Valid() bool {
	switch e {
	case SessionSettingsRequestThinkingHigh:
		return true
	case SessionSettingsRequestThinkingLow:
		return true
	case SessionSettingsRequestThinkingMax:
		return true
	case SessionSettingsRequestThinkingMedium:
		return true
	case SessionSettingsRequestThinkingMinimal:
		return true
	case SessionSettingsRequestThinkingNone:
		return true
	default:
		return false
	}
}

// SessionSettingsRequestVerbosity is the SessionSettingsRequestVerbosity schema.
type SessionSettingsRequestVerbosity string

// Defines values for SessionSettingsRequestVerbosity.
const (
	SessionSettingsRequestVerbosityHigh   SessionSettingsRequestVerbosity = "high"
	SessionSettingsRequestVerbosityLow    SessionSettingsRequestVerbosity = "low"
	SessionSettingsRequestVerbosityMedium SessionSettingsRequestVerbosity = "medium"
)

// Valid indicates whether the value is a known member of the SessionSettingsRequestVerbosity enum.
func (e SessionSettingsRequestVerbosity) Valid() bool {
	switch e {
	case SessionSettingsRequestVerbosityHigh:
		return true
	case SessionSettingsRequestVerbosityLow:
		return true
	case SessionSettingsRequestVerbosityMedium:
		return true
	default:
		return false
	}
}

type (
	SessionState        = sessionpayload.SessionState
	SessionTool         = sessionpayload.SessionTool
	SessionToolExecutor = sessionpayload.SessionToolExecutor
	SessionToolApproval = sessionpayload.SessionToolApproval
	GreetingMode        = schema.GreetingMode
	Greeting            = schema.Greeting
	SessionVideo        = schema.SessionVideo
)

const (
	Ended = sessionpayload.Ended
	Live  = sessionpayload.Live

	SessionToolExecutorClient = sessionpayload.SessionToolExecutorClient
	SessionToolExecutorServer = sessionpayload.SessionToolExecutorServer

	GreetingModeExact     = schema.GreetingModeExact
	GreetingModeVariation = schema.GreetingModeVariation
)

// Skill is the Skill schema.
type Skill struct {
	CaptureVideo *bool     `json:"capture_video,omitempty" doc:"If true, the subagent gets frames from the video of the session before it runs the skill."`
	ConfigId     string    `json:"config_id"`
	CreatedAt    time.Time `json:"created_at"`
	DeadlineMs   *int64    `json:"deadline_ms,omitempty"`
	Description  string    `json:"description"`
	FilePaths    *[]string `json:"file_paths,omitempty" doc:"The paths of the files of the skill, relative to the skill folder."`
	Id           string    `json:"id"`
	Instructions string    `json:"instructions"`
	Name         string    `json:"name"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// SkillRequest is the SkillRequest schema.
type SkillRequest struct {
	CaptureVideo *bool              `json:"capture_video,omitempty" doc:"If true, the subagent gets frames from the video of the session before it runs the skill."`
	ConfigId     string             `json:"config_id" doc:"The ID of the agent config of the skill. Each agent config has its own skills."`
	DeadlineMs   *int64             `json:"deadline_ms,omitempty" doc:"The maximum time in milliseconds that the subagent can work on the skill. Defaults to 30000. The value 0 means 30000."`
	Description  string             `json:"description" doc:"The description of the skill. The conversation model gets only the name and the description of the skill."`
	Files        *map[string]string `json:"files,omitempty" doc:"The other files of the skill: the text of each file by its relative path, for example scripts/fill.py. Each path must be in the skill folder. The subagent reads a file only when it needs it. A file that does not end in .md, .mdx or .txt is a script for the sandbox. A skill with a script needs an agent config with a sandbox. The map must have 64 files or fewer, of 1 MiB or smaller in total."`
	Instructions string             `json:"instructions" doc:"The instructions of the skill. Only the subagent gets them."`
	Name         string             `json:"name" doc:"The name of the skill. It must be unique among the skills of the agent config. It must have 255 characters or fewer. It must not contain /, \\ or a control character, and it must not start with . or -."`
}

// Speech is the Speech schema.
type Speech struct {
	Audio           *[]byte         `json:"audio,omitempty" doc:"The audio, base64 encoded." format:"byte"`
	AudioDurationMs *int64          `json:"audio_duration_ms,omitempty"`
	Characters      *int64          `json:"characters,omitempty" doc:"The number of characters that the provider converted to speech."`
	CompletedAt     *time.Time      `json:"completed_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	Error           *string         `json:"error,omitempty"`
	ErrorCode       *string         `json:"error_code,omitempty" doc:"The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example invalid_request, model_failed or insufficient_credits. invalid_request means that the request has an error. The caller can correct the request. The field is absent when error is absent. An older job can have error and no error_code."`
	Format          *string         `json:"format,omitempty" doc:"The format of the audio: codec, sample rate and, for a compressed codec, the bitrate." example:"mp3_44100_128"`
	Id              string          `json:"id"`
	Model           *string         `json:"model,omitempty"`
	Provider        *string         `json:"provider,omitempty"`
	Status          RecordingStatus `json:"status"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Url             *string         `json:"url,omitempty" deprecated:"true" doc:"Deprecated: use audio."`
	Voice           *string         `json:"voice,omitempty" doc:"The voice of the audio, as the voice ID at the provider. If the request sets no voice, it is the default voice of the provider. It is absent if the provider does not report the voice."`
}

// StsOptions How this config holds a conversation with one native audio model, in place of a transcriber, a text model and a voice. What every such model takes is a field here; what only some take is a term, and a request naming a term is routed to a model that declared it or refused, never served by one that ignores it.
type StsOptions struct {
	DataPolicy        *DataPolicy              `json:"data_policy,omitempty"`
	Images            *bool                    `json:"images,omitempty" doc:"If true, the session sends images to the model. The router selects only a model that accepts images."`
	InputTranscript   *bool                    `json:"input_transcript,omitempty" doc:"If true, the model sends a transcript of the speech that it hears."`
	Instructions      *string                  `json:"instructions,omitempty" doc:"The system prompt of the model. The router sends it to the model when the session opens. A router config must not set it."`
	InterruptResponse *bool                    `json:"interrupt_response,omitempty" doc:"If true, the model stops its answer when it hears the caller. Only some providers use it. The provider sets the behavior by default."`
	Languages         *[]string                `json:"languages,omitempty"`
	OutputTranscript  *bool                    `json:"output_transcript,omitempty" doc:"If true, the model sends a transcript of its answer."`
	Overwrites        *map[string]interface{}  `json:"overwrites,omitempty" doc:"Settings for one provider that have no field here, keyed by the name of the provider, for example {\"openai\": {\"eagerness\": \"high\"}}. In a router config, each key must be a speech-to-speech provider of this deployment. If a model refuses its settings, the router tries only the other models of the same provider." example:"{\"openai\": {\"eagerness\": \"high\"}}"`
	PrefixPaddingMs   *int                     `json:"prefix_padding_ms,omitempty" doc:"The duration in milliseconds of audio before the detected speech that the turn includes. If you set it, turn_detection must be server_vad or not set. It must be 0 or higher."`
	Providers         *[]string                `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end of the list. The list must have 16 items or fewer."`
	SilenceMs         *int                     `json:"silence_ms,omitempty" doc:"The duration in milliseconds of a pause that ends the turn of the caller. If you set it, turn_detection must be server_vad or not set. It must be 0 or higher."`
	Target            *string                  `json:"target,omitempty" doc:"A provider/model or a capability shortcut." example:"sts-fast"`
	Text              *bool                    `json:"text,omitempty" doc:"If true, the session sends text turns to the model."`
	Tools             *bool                    `json:"tools,omitempty" doc:"If true, the session gives tools to the model. If a start frame has tools, the router sets it to true."`
	TurnDetection     *StsOptionsTurnDetection `json:"turn_detection,omitempty" doc:"How the model finds the end of the turn of the caller. With server_vad, a pause ends the turn. With semantic, the model uses the words of the caller. With none, the model does not find the end of the turn. The provider sets the method by default." enum:"server_vad,semantic,none"`
	Voice             *string                  `json:"voice,omitempty" doc:"The name of a voice of the provider, for example marin at OpenAI or Kore at Google. The router sends the name to the provider as it is." example:"marin"`
}

func (*StsOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["prefix_padding_ms"].Format = ""
	schema.Properties["silence_ms"].Format = ""
	schema.Description = "Options for a speech-to-speech model. If you set an option that only some models support, the router selects only a model that supports it."
	return schema
}

// SttOptions How this config transcribes, live or from a recording. A field that only means something on one of the two forms says so: a recording has no endpointing to do, and a socket has no file to write subtitles from. A provider that cannot express a term refuses the request rather than dropping it silently.
type SttOptions struct {
	Channels        *int                    `json:"channels,omitempty" doc:"The number of audio channels in a recording. With 2 or more, the provider transcribes each channel separately." minimum:"1"`
	DataPolicy      *DataPolicy             `json:"data_policy,omitempty"`
	DetectLanguage  *bool                   `json:"detect_language,omitempty" doc:"If true, the provider detects the language of the speech."`
	Diarize         *bool                   `json:"diarize,omitempty" doc:"If true, the transcript shows which speaker said each part. You cannot set it to true if mode is smart."`
	EagerEndOfTurn  *bool                   `json:"eager_end_of_turn,omitempty" doc:"If true, the model sends a transcript when it detects the probable end of the turn, before the end is certain. It applies only to a live transcription. A model without this feature transcribes as usual. Defaults to true if target is not set or is en-low-latency or multilingual-low-latency."`
	Endpointing     *Endpointing            `json:"endpointing,omitempty"`
	Entities        *bool                   `json:"entities,omitempty" doc:"If true, the provider finds named entities in the recording. It applies only to a recording."`
	Events          *bool                   `json:"events,omitempty" doc:"Tags for sounds that are not speech, for example laughter or music. If true, the router selects only a model that supports these tags."`
	Format          *bool                   `json:"format,omitempty" doc:"If true, the provider adds punctuation and capital letters, and formats numbers and dates."`
	Interim         *bool                   `json:"interim,omitempty" doc:"If true, the transcriber sends partial transcripts before each final transcript. The router selects only a model that supports them. It applies only to a live transcription."`
	Keyterms        *[]string               `json:"keyterms,omitempty" doc:"Words that the transcriber can get wrong, for example product or company names. The list must have 100 items or fewer."`
	Languages       *[]string               `json:"languages,omitempty" doc:"The languages of the speech, as ISO codes. The router selects only a model that supports all of these languages."`
	MaxSpeakers     *int                    `json:"max_speakers,omitempty" doc:"The maximum number of speakers for diarization. If you set it, the router selects only a model that supports diarization with a maximum number of speakers. You cannot set it if mode is smart." minimum:"1" maximum:"32"`
	Mode            *TranscriptionMode      `json:"mode,omitempty"`
	Output          *TranscriptFormat       `json:"output,omitempty"`
	Overwrites      *map[string]interface{} `json:"overwrites,omitempty" doc:"Settings for one provider that have no field here, keyed by the name of the provider, for example {\"deepgram\": {\"eot_threshold\": 0.6}}. In a router config, each key must be a speech-to-text provider of this deployment. If a model refuses its settings, the router tries only the other models of the same provider." example:"{\"deepgram\": {\"eot_threshold\": 0.6}}"`
	ProfanityFilter *bool                   `json:"profanity_filter,omitempty" doc:"If true, the provider masks offensive words in the transcript."`
	Providers       *[]string               `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end of the list. The list must have 16 items or fewer."`
	Redact          *bool                   `json:"redact,omitempty" doc:"If true, the provider removes personal information from the transcript."`
	SampleRate      *int                    `json:"sample_rate,omitempty" doc:"The sample rate in Hz of the PCM audio on the socket. Defaults to 16000. The value 0 means 16000. It applies only to a live transcription." example:"16000"`
	SilenceMs       *int                    `json:"silence_ms,omitempty" doc:"The duration in milliseconds of a pause that ends a turn. It applies only to a live transcription." example:"300"`
	Summary         *bool                   `json:"summary,omitempty" doc:"If true, the provider summarizes the recording. It applies only to a recording."`
	Target          *string                 `json:"target,omitempty" doc:"A provider/model or a capability shortcut, for example en-low-latency for a live transcription or en-recorded for a recording. For a live transcription, defaults to en-low-latency. For a recording, defaults to en-recorded, or to multilingual-recorded if languages has a language other than English." example:"en-low-latency"`
	UtteranceEndMs  *int                    `json:"utterance_end_ms,omitempty" doc:"A time in milliseconds after the last word. If you set it, the router selects only a model that supports endpointing. It applies only to a live transcription."`
	Words           *bool                   `json:"words,omitempty" doc:"If true, the transcript has a timestamp for each word. It applies only to a recording. You cannot set it to true if mode is smart."`
}

func (*SttOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["channels"].Format = ""
	schema.Properties["max_speakers"].Format = ""
	schema.Properties["sample_rate"].Format = ""
	schema.Properties["silence_ms"].Format = ""
	schema.Properties["utterance_end_ms"].Format = ""
	schema.Description = "Options for a speech-to-text model, for a live transcription or a recording. If you set an option that only some models support, the router selects only a model that supports it."
	return schema
}

// TextContentPart is the TextContentPart schema.
type TextContentPart struct {
	Text string              `json:"text"`
	Type TextContentPartType `json:"type" enum:"text"`
}

// TextContentPartType is the TextContentPartType schema.
type TextContentPartType string

// Defines values for TextContentPartType.
const (
	TextContentPartTypeText TextContentPartType = "text"
)

// Valid indicates whether the value is a known member of the TextContentPartType enum.
func (e TextContentPartType) Valid() bool {
	switch e {
	case TextContentPartTypeText:
		return true
	default:
		return false
	}
}

// ToolApprovalCommand A person's answer to a call awaiting their approval, from a persistent text command. It changes only how the call is shown; the call still needs a tool_result. With allowed false and only tool_call_id it declines the sign-in a connector call waits for (awaiting_authorization) instead, and the router answers that call itself. For a connector call whose binding sets require_approval, the answer decides whether the router sends it, and names tool_call_id and request_id; turn_id may be left out.
type ToolApprovalCommand struct {
	Allowed    bool                    `json:"allowed"`
	RequestId  string                  `json:"request_id"`
	Summary    *string                 `json:"summary,omitempty" doc:"A short text for a declined call, for example \"Location not shared\"." maxLength:"120"`
	ToolCallId string                  `json:"tool_call_id"`
	TurnId     *string                 `json:"turn_id,omitempty" doc:"The ID of the turn of the call. For a call of a durable command, you must set it."`
	Type       ToolApprovalCommandType `json:"type" enum:"tool_approval"`
}

func (*ToolApprovalCommand) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The answer of a person to a tool call that waits for approval. For a call of a durable command, the router records the answer, and the call still needs a tool_result. For a connector call whose binding sets require_approval, the router sends the call only if allowed is true."
	return schema
}

// ToolApprovalCommandType is the ToolApprovalCommandType schema.
type ToolApprovalCommandType string

// Defines values for ToolApprovalCommandType.
const (
	ToolApproval ToolApprovalCommandType = "tool_approval"
)

// Valid indicates whether the value is a known member of the ToolApprovalCommandType enum.
func (e ToolApprovalCommandType) Valid() bool {
	switch e {
	case ToolApproval:
		return true
	default:
		return false
	}
}

// ToolResultCommand is the ToolResultCommand schema.
type ToolResultCommand struct {
	RequestId  *string               `json:"request_id,omitempty"`
	Error      *string               `json:"error,omitempty"`
	Output     *MessageContent       `json:"output,omitempty"`
	ToolCallId string                `json:"tool_call_id"`
	TurnId     *string               `json:"turn_id,omitempty"`
	Type       ToolResultCommandType `json:"type" enum:"tool_result"`
}

// ToolResultCommandType is the ToolResultCommandType schema.
type ToolResultCommandType string

// Defines values for ToolResultCommandType.
const (
	ToolResultCommandTypeToolResult ToolResultCommandType = "tool_result"
)

// Valid indicates whether the value is a known member of the ToolResultCommandType enum.
func (e ToolResultCommandType) Valid() bool {
	switch e {
	case ToolResultCommandTypeToolResult:
		return true
	default:
		return false
	}
}

// TtsOptions How this config speaks. A provider that cannot express a term refuses the request rather than dropping it silently, since a voice asked to sound urgent and speaking flatly is worse than one that says it cannot.
type TtsOptions struct {
	DataPolicy     *DataPolicy             `json:"data_policy,omitempty"`
	Emotion        *string                 `json:"emotion,omitempty" doc:"The emotion of the voice. If you set it, the router selects only a model that supports emotions."`
	Format         *string                 `json:"format,omitempty" doc:"The audio format: codec, sample rate and bitrate in one name, for example pcm_16000, mp3_44100_128, or ulaw_8000 for a phone call." example:"pcm_16000"`
	Languages      *[]string               `json:"languages,omitempty"`
	Overwrites     *map[string]interface{} `json:"overwrites,omitempty" doc:"Settings for one provider that have no field here, keyed by the name of the provider. In a router config, each key must be a text-to-speech provider of this deployment. If you do not set voice and some providers have a voice_id here, the router tries only those providers, with that voice. If a model refuses its settings, the router tries only the other models of the same provider." example:"{\"elevenlabs\": {\"voice_id\": \"21m00Tcm4TlvDq8ikWAM\"}}"`
	Pronunciations *map[string]string      `json:"pronunciations,omitempty" doc:"Pronunciations of words, keyed by the word. If you set it, the router selects only a model that supports pronunciations."`
	Providers      *[]string               `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end of the list. The list must have 16 items or fewer."`
	Similarity     *float32                `json:"similarity,omitempty" doc:"The similarity of a cloned voice to its reference audio."`
	Speed          *float32                `json:"speed,omitempty" doc:"The speed of the speech. The value 1 is the usual speed of the voice. A provider refuses a speed outside its range." example:"1"`
	Stability      *float32                `json:"stability,omitempty" doc:"The stability of the voice. With a higher value, the voice has less variation."`
	Style          *string                 `json:"style,omitempty" doc:"The style of the speech. If you set it, the router selects only a model that supports emotions."`
	Target         *string                 `json:"target,omitempty" doc:"A provider/model or a capability shortcut. For a live voice, defaults to en-low-latency. For a recording, defaults to en-recorded, or to multilingual-recorded if languages has a language other than English." example:"en-low-latency"`
	Voice          *string                 `json:"voice,omitempty" doc:"The voice: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix custom: to use only your own voices. With the prefix, a name that is not one of your voices causes an error." example:"custom:receptionist"`
	Volume         *float32                `json:"volume,omitempty" doc:"The volume of the speech. If you set it, the router selects only a model that supports volume."`
}

func (*TtsOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Options for a text-to-speech voice. If you set an option that only some models support, the router selects only a model that supports it."
	return schema
}

// VideoSource is the VideoSource schema.
type VideoSource struct {
	MaxFrames *int   `json:"max_frames,omitempty" doc:"The maximum number of frames that the router takes from the clip, at equal intervals. Defaults to 8." minimum:"1" maximum:"32"`
	Url       string `json:"url" doc:"The clip, as a public HTTP or HTTPS URL or a base64 data URI, for example data:video/mp4;base64,.... The clip must be an MP4, MOV, 3GP, MKV or WebM file of 50 MiB or smaller. The URL must resolve to a public address."`
}

func (*VideoSource) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_frames"].Format = ""
	return schema
}

// Voice is the Voice schema.
type Voice struct {
	Bindings    *[]VoiceBinding `json:"bindings,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	Description *string         `json:"description,omitempty"`
	Id          string          `json:"id"`
	Name        string          `json:"name"`
	Samples     *[]VoiceSample  `json:"samples,omitempty"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// CommandID is the CommandID schema.
type CommandID = string

// Cursor is the Cursor schema.
type Cursor = string

// ResourceID is the ResourceID schema.
type ResourceID = string

// SessionID is the SessionID schema.
type SessionID = string

// SessionLimit is the SessionLimit schema.
type SessionLimit = int

func (ContentPart) Schema(registry huma.Registry) *huma.Schema {
	registry.Map()["ContentPart"] = &huma.Schema{OneOf: []*huma.Schema{
		registry.Schema(reflect.TypeFor[TextContentPart](), true, ""),
		registry.Schema(reflect.TypeFor[ImageContentPart](), true, ""),
	}}
	return &huma.Schema{Ref: "#/components/schemas/ContentPart"}
}

func (MessageContent) Schema(registry huma.Registry) *huma.Schema {
	registry.Map()["MessageContent"] = &huma.Schema{OneOf: []*huma.Schema{
		{Type: huma.TypeString},
		{Type: huma.TypeArray, Items: registry.Schema(reflect.TypeFor[ContentPart](), true, "")},
	}}
	return &huma.Schema{Ref: "#/components/schemas/MessageContent"}
}
