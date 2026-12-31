package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	simulationpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SyncAgentRequest is an agent directory as it is on disk.
type SyncAgentRequest struct {
	Name              string                     `json:"name" doc:"The name of the agent config. If no agent config has this name, the sync creates one."`
	Hash              string                     `json:"hash" doc:"A hash of the directory. If it is the same as the hash of the last sync, the sync writes nothing. A change to the agent config after the last sync clears the stored hash, so the next sync writes. With check_changes or base_change, the sync also writes if the agent changed after the last sync."`
	CheckChanges      *bool                      `json:"check_changes,omitempty" doc:"If true, the sync fails with a 409 unsynced_changes when it replaces a change made after the last sync, for example in the dashboard. Get the changes with GET /v1/agents/configs/{id}/changes. Then sync again with base_change."`
	BaseChange        *string                    `json:"base_change,omitempty" doc:"The last_change from GET /v1/agents/configs/{id}/changes. The sync does not fail with unsynced_changes for this change or for older changes."`
	Instructions      *string                    `json:"instructions,omitempty"`
	Guardrail         *string                    `json:"guardrail,omitempty" doc:"A guardrail.md file: frontmatter with the screening method (decision_model, webhook or llm), then the policy as text. A decision_model guardrail can set question to replace the default question to the decision model. By default, or with an empty string, the agent answers every turn."`
	UiInstructions    *string                    `json:"ui_instructions,omitempty" doc:"The instructions that teach the model to answer with UI, for example the section that the SDK makes from the ui key of agent.yaml. The router adds them after the instructions, unless the session sets ui to false. The agent has no UI instructions by default."`
	Skills            *[]SkillRequest            `json:"skills,omitempty"`
	Knowledge         *[]KnowledgeDocument       `json:"knowledge,omitempty"`
	KnowledgeFiles    *[]KnowledgeFileDigest     `json:"knowledge_files,omitempty" maxItems:"1000" doc:"The files in knowledge/ of the directory that the router reads as documents, for example PDF and Word files. Each item has the source of the file and the SHA-256 of its content. By default, the sync does not change the uploaded files of the knowledge base."`
	KnowledgeUrls     *[]KnowledgeUrlDeclaration `json:"knowledge_urls,omitempty" doc:"The web pages from knowledge/urls.yaml. The router adds them to the knowledge base that has the name of the agent. This knowledge base also has the knowledge files. The sync removes each page of this knowledge base that is not in the list. If you do not set it, or set an empty list, the stored pages do not change."`
	Simulations       *[]SimulationDeclaration   `json:"simulations,omitempty" doc:"The simulations from simulations/*.yaml. The simulation names must be unique. The sync changes the stored simulation with the same name, adds each new simulation and deletes each simulation of the agent that is not in the list. If you do not set it, the stored simulations do not change."`
	Role              *AgentRole                 `json:"role,omitempty"`
	Mode              *AgentMode                 `json:"mode,omitempty"`
	RoutingPolicy     *RoutingPolicy             `json:"routing_policy,omitempty" doc:"The regions where the router can place the work of the agent. If the routing_policy of the app is us_only, eu_only or canada_only, this value must be empty or the same. The router refuses canada_only. With us_only or eu_only, a region of the router in that geography must serve the app. The region of the agent must be in that geography too: eu_only needs region eu. A sync that changes nothing does not check these rules. With an empty value, the router uses the policy of the app."`
	Hipaa             *bool                      `json:"hipaa,omitempty" doc:"If true, the router sends the data of the agent only to providers that have a signed business associate agreement (BAA) with this deployment. For health data that HIPAA protects, set it to true. It applies to each model of the agent and of its subagents: llm, subagent, stt, tts, sts, search, image and the guardrail. The sync fails if one of them has no model of such a provider. The same applies to the providers of knowledge bases, sandboxes and memory: the agent cannot use one whose provider has no signed BAA. If the app policy sets data_policy.hipaa, it is true for every agent of the app, and false is refused. It does not apply to connectors, webhooks and your own tools. If you do not set it, the stored value does not change. Defaults to false."`
	Moderation        *bool                      `json:"moderation,omitempty" doc:"If true, the router sends user messages and final assistant replies to Stream Moderation with force_moderation enabled. If you do not set it, the stored value does not change. Defaults to false."`
	Region            *string                    `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter and up to 31 of a-z, 0-9 and hyphens, such as us or eu" example:"eu" doc:"The region where the router runs the agent. Available regions: \"us\", \"eu\". The models, the knowledge base and the sandbox of the agent must be available in this region. Defaults to us."`
	Stt               *string                    `json:"stt,omitempty" doc:"The speech-to-text model, as a provider/model or a shortcut. A text agent does not use it. The router selects the model by default."`
	Tts               *string                    `json:"tts,omitempty"`
	Sts               *string                    `json:"sts,omitempty" doc:"The speech-to-speech model that hears the caller and speaks the answer, in place of stt, tts and llm. By default, the router uses sts-fast, where it is available, for a new voice config with no stt, tts, llm, keyterms, floor_control or guardrail. With an empty string, the router selects stt, tts and llm."`
	Voice             *string                    `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix custom: to use only your own voices. A speech-to-speech agent uses the voice name of the vendor, for example marin at OpenAI."`
	Llm               *string                    `json:"llm,omitempty" doc:"The model that answers in the conversation, as a provider/model or a shortcut. It must exist in this deployment."`
	LlmDataPolicy     *LlmDataPolicy             `json:"llm_data_policy,omitempty" doc:"The data rules for each language model that works for the agent. The sync fails if llm, or another model of the agent, does not meet them. For a shortcut such as llm-fast, one of its models must meet them. If you do not set it, the stored rules do not change. With an empty object, the router removes them."`
	Video             *SessionVideo              `json:"video,omitempty"`
	Subagent          *string                    `json:"subagent,omitempty" doc:"The slower model that runs the skills of a voice agent while the voice model speaks. A text agent must not have a subagent. The router selects the subagent by default."`
	Search            *string                    `json:"search,omitempty" doc:"The model that the agent uses to search the web, as a provider/model or a shortcut such as search-fast. Set it to none to give the agent no search tool. Defaults to search-fast."`
	Image             *string                    `json:"image,omitempty" doc:"The model that the agent uses to make images, as a provider/model or a shortcut such as image-fast. If you set it, a text agent with a Chat channel gets the generate_image tool. The agent has no image tool by default. With an empty string, the router removes it."`
	PromptCacheTtl    *PromptCacheTtl            `json:"prompt_cache_ttl,omitempty" doc:"How long the provider stores the prompt in its cache. The provider sets the time by default."`
	Greeting          *Greeting                  `json:"greeting,omitempty"`
	Plugins           *[]retiredPlugin           `json:"plugins,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	PluginEvents      *[]map[string]any          `json:"plugin_events,omitempty" deprecated:"true" doc:"Deprecated: use connectors. The list must be empty."`
	McpServers        *[]map[string]any          `json:"mcp_servers,omitempty" deprecated:"true" doc:"Deprecated: use a custom connector in connectors. The list must be empty."`
	Channels          *AgentChannels             `json:"channels,omitempty" doc:"The lines where the agent answers in addition to Stream Chat: a WhatsApp number, a number for text messages or an iMessage line. The agent answers on a line only after you connect it with POST /v1/agents/channels. For a line that is not connected, the response has a warning."`
	ChatChannels      *[]AgentChatChannel        `json:"chat_channels,omitempty" maxItems:"16" doc:"The Stream Chat channel types in your Stream app where the agent answers, in addition to agent channels. The types must be unique and must not be agent. It replaces the stored list. With an empty list, the router removes it."`
	Connectors        *[]AgentConnectorBinding   `json:"connectors,omitempty" maxItems:"64" doc:"The connectors whose tools the agent can use, each with an alias that is unique in the config. They replace the stored bindings. With an empty list, the router removes all bindings."`
	LeftOutConnectors *[]LeftOutConnector        `json:"left_out_connectors,omitempty" maxItems:"64" doc:"The connectors in agent.yaml that the client did not add to connectors, because the app has no connector with the ID that agent.yaml names, or no connection with the ID or label that agent.yaml names. If the list is not empty, connectors must also be set. If you set connectors, this list replaces the stored list."`
	Keyterms          *[]string                  `json:"keyterms,omitempty" doc:"Words that the transcriber can get wrong, for example product or company names. The list must have 100 items or fewer. Providers that cannot use a vocabulary ignore them."`
	Sandbox           *Sandbox                   `json:"sandbox,omitempty"`
	Harness           *Harness                   `json:"harness,omitempty"`
	Dispatch          *AgentDispatch             `json:"dispatch,omitempty"`
	// SandboxOptions is how the sandbox is built. Left out keeps what is stored.
	SandboxOptions *SandboxOptions    `json:"sandbox_options,omitempty"`
	Tags           *map[string]string `json:"tags,omitempty" doc:"Cost labels that the router adds to each request of a session of this agent. The team tag also sets the team of these sessions if the session and its token do not set one. The value of the team tag must be 1 to 59 letters, digits, _, . and -. Each key must have 1 to 64 characters from A-Z, a-z, 0-9, _, . and -. Each value must have 256 bytes or fewer. A config can have 16 tags or fewer. A config with the tag draft_of is a test copy of the config with that ID."`
	Agents         *[]ChildAgent      `json:"agents,omitempty" maxItems:"16" doc:"The subagents of a text agent, as tools of its model. An item names another text agent of the app (config), or has the instructions of a subagent that works with the tools of this agent. A subagent cannot have agents. The list must not contain this agent. Sync the agents that config names first. It replaces the stored list. With an empty list, the router removes it."`
	Tools          *[]ToolGroup       `json:"tools,omitempty" maxItems:"64" doc:"The SDK functions that the agent can use, in named groups. The agent can use a function only if a group lists it. They replace the stored groups. With an empty list, the router removes all groups."`
	Calls          *AgentCalls        `json:"calls,omitempty" doc:"The tools of the agent on a phone call: end the call, press keys, hear keys and transfer. If you do not set a tool, the stored settings of that tool do not change. A tool that you set replaces all stored settings of that tool, except that a transfer sent without sip_destinations keeps the stored SIP destinations."`
	Limits         *AgentLimits       `json:"limits,omitempty" doc:"Safety limits on concurrent sessions, voice session duration, and voice idle timeout. It replaces all stored limits. With an empty object, the router resets every limit to its default. If you do not set it, the stored limits do not change."`
	Scheduling     *AgentScheduling   `json:"scheduling,omitempty" doc:"The settings that let the agent schedule tasks for its users. A sync changes only the fields of this object that you set."`
	ResumeHistory  *ResumeHistory     `json:"resume_history,omitempty" doc:"How the router sends the conversation history to the model when a session of this agent continues the conversation. Each field that you set has priority over the policies of the app and the organization. A sync changes only the fields of this object that you set."`
	FloorControl   *FloorControl      `json:"floor_control,omitempty" doc:"The model that decides when the agent speaks (the floor) in the sessions of this agent, and the maximum wait after the caller stops. It replaces the stored value. With an empty object, the router uses its default rules. With {model: flow-controller}, the router always uses the flow controller."`
	EndOfTurn      any                `json:"end_of_turn,omitempty" hidden:"true"` // refused: floor_control's max_wait_ms replaced it
}

func (*SyncAgentRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An agent directory: agent.yaml, instructions.md, guardrail.md, skills/, knowledge/ " +
		"and simulations/. If you do not set instructions, guardrail, ui_instructions, skills or knowledge, " +
		"the sync removes the stored value. If you do not set any other field, its stored value does not change."
	return schema
}

// LeftOutConnector is a connector agent.yaml names that a client left out of a sync,
// because the app has no connection by the id or label it names.
//
// The caps are the ones the same values have elsewhere: 63 is the longest alias
// AgentConnectorBinding's name pattern allows, 64 the longest custom connector id
// (custom_ and 57 more, internal/api/connectors.go) and 120 the longest connection label
// (ConnectionRequest). A built-in connector id is shorter than a custom one.
type LeftOutConnector struct {
	Name        string         `json:"name" minLength:"1" maxLength:"63" doc:"The alias of the connector in agent.yaml."`
	ConnectorId string         `json:"connector_id" minLength:"1" maxLength:"64" doc:"The ID of the connector in agent.yaml. If agent.yaml has no connector ID, it is the alias."`
	Connection  string         `json:"connection,omitempty" minLength:"1" maxLength:"120" doc:"The connection ID or label in agent.yaml. No connection of the app has this ID or label. It is absent only if reason is connector_not_found and the binding in agent.yaml names no connection."`
	Reason      *LeftOutReason `json:"reason,omitempty" doc:"The reason why the client did not add the connector. It is absent if the client did not set a reason."`
}

func (*LeftOutConnector) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector in agent.yaml that the client did not add to the sync. The app " +
		"has no connector with its ID (connector_not_found), or no connection with its ID or label (connection_not_found)."
	return schema
}

// LeftOutReason is why a client left a connector out of a sync.
type LeftOutReason string

// The reasons a LeftOutConnector may give.
const (
	LeftOutConnectorNotFound  LeftOutReason = "connector_not_found"
	LeftOutConnectionNotFound LeftOutReason = "connection_not_found"
)

func (LeftOutReason) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "LeftOutReason",
		"The reason why the client did not add a connector to the sync. "+
			"With connector_not_found, the app has no connector with the ID in agent.yaml, for example because someone deleted it. "+
			"With connection_not_found, the app has the connector but no connection of it with the ID or label in agent.yaml.",
		string(LeftOutConnectorNotFound), string(LeftOutConnectionNotFound))
}

// leftOutConnectorsComplaint refuses a left-out connector without a connection unless it says
// the connector itself is missing: a client before reasons always sent one, and only a binding
// of a connector the app does not have may name none.
func leftOutConnectorsComplaint(sent *[]LeftOutConnector) (string, bool) {
	if sent == nil {
		return "", true
	}
	for i, connector := range *sent {
		if connector.Connection == "" && (connector.Reason == nil || *connector.Reason != LeftOutConnectorNotFound) {
			return fmt.Sprintf("left_out_connectors[%d] has no connection: set connection, or set reason to %q", i, LeftOutConnectorNotFound), false
		}
	}
	return "", true
}

// knownLeftOutReason is reason when it is one the API names, for a stored value a later router
// may have written; false otherwise, and the reason is then not served.
func knownLeftOutReason(reason string) (LeftOutReason, bool) {
	switch known := LeftOutReason(reason); known {
	case LeftOutConnectorNotFound, LeftOutConnectionNotFound:
		return known, true
	}
	return "", false
}

// toStoreLeftOutConnectors turns the left-out connectors a sync sent into what a config stores.
func toStoreLeftOutConnectors(sent *[]LeftOutConnector) []store.LeftOutConnector {
	if sent == nil || len(*sent) == 0 {
		return nil
	}
	stored := make([]store.LeftOutConnector, 0, len(*sent))
	for _, connector := range *sent {
		left := store.LeftOutConnector{Name: connector.Name, ConnectorID: connector.ConnectorId, Connection: connector.Connection}
		if connector.Reason != nil {
			left.Reason = string(*connector.Reason)
		}
		stored = append(stored, left)
	}
	return stored
}

// KnowledgeUrlDeclaration is a page an agent directory declares.
type KnowledgeUrlDeclaration struct {
	Url          string  `json:"url" maxLength:"2048" example:"https://example.com/pricing"`
	Title        *string `json:"title,omitempty" example:"Pricing"`
	Description  *string `json:"description,omitempty"`
	RefreshHours *int    `json:"refresh_hours,omitempty" minimum:"1" example:"24" doc:"How often the router reads the page again, in hours. By default, the router reads the page again only when a sync writes the agent."`
}

// KnowledgeFileDigest is one file an agent directory holds in knowledge/ that is
// uploaded to be read rather than sent as text.
type KnowledgeFileDigest struct {
	Source string `json:"source" minLength:"1" maxLength:"256" validate:"notblank" example:"manual.pdf" doc:"The path of the file in knowledge/. The upload of the file uses the same source."`
	Sha256 string `json:"sha256" pattern:"^[0-9a-f]{64}$" patternDescription:"64 lowercase hex digits" doc:"The SHA-256 of the content of the file, in hex."`
}

func (*KnowledgeFileDigest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A file in knowledge/ of an agent directory that the client uploads for the router to read, " +
		"with its source and the digest of its content."
	return schema
}

func (*KnowledgeUrlDeclaration) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A web page from knowledge/urls.yaml of an agent directory."
	return schema
}

// SimulationDeclaration is one simulation an agent directory declares. It runs against the
// agent being synced, so it names no config.
type SimulationDeclaration struct {
	Name         string             `json:"name" minLength:"1" doc:"The name of the simulation. It must be unique among the simulations of the agent. A sync uses it to find the stored simulation."`
	Scenario     string             `json:"scenario" minLength:"1" doc:"The goal of the simulated caller, in your own words."`
	Assertion    string             `json:"assertion" minLength:"1" doc:"What must be true at the end of the conversation for the run to pass."`
	Mode         *string            `json:"mode,omitempty" enum:"text,audio" doc:"How the simulated caller talks to the agent. With text, the caller sends text. With audio, the caller speaks, and the agent uses its full audio pipeline. Defaults to text."`
	Variations   *int               `json:"variations,omitempty" minimum:"1" maximum:"10" doc:"The number of different wordings of the scenario in one run. The first wording is always the scenario as written. Defaults to 1."`
	MaxTurns     *int               `json:"max_turns,omitempty" minimum:"1" maximum:"200" doc:"The maximum number of times that the caller speaks. Defaults to 12."`
	CallerTarget *string            `json:"caller_target,omitempty"`
	JudgeTarget  *string            `json:"judge_target,omitempty"`
	CallerStt    *string            `json:"caller_stt,omitempty"`
	CallerTts    *string            `json:"caller_tts,omitempty"`
	CallerVoice  *string            `json:"caller_voice,omitempty"`
	Tags         *map[string]string `json:"tags,omitempty"`
}

func (*SimulationDeclaration) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A simulation from simulations/*.yaml of an agent directory. It tests the agent of the sync."
	return schema
}

// SyncAgentResult is the config a sync left stored.
type SyncAgentResult struct {
	Unchanged bool         `json:"unchanged" doc:"If true, the sync wrote nothing."`
	Config    AgentConfig  `json:"config"`
	Warnings  []string     `json:"warnings,omitempty" doc:"Problems with the stored settings. Each sync lists each session connector binding that no user can use and each declared knowledge file that the router could not read. A sync that writes also lists other problems, for example a channel line that the app did not connect."`
	Changes   []SyncChange `json:"changes" required:"false" nullable:"false" doc:"The parts of the agent that the sync added, changed or removed, sorted by kind and then by name. The first sync adds each part of the directory. It is empty if unchanged is true."`
	// A pointer, so a sync that declared files is answered with an empty list when the
	// knowledge base holds them all, and a client can tell that from a router that does not
	// read knowledge_files.
	KnowledgeFilesToUpload *[]string `json:"knowledge_files_to_upload,omitempty" doc:"The sources of the knowledge_files that the knowledge base does not have with the same content. Upload each file with POST /v1/agents/knowledge/files, with the same source. It is present only if the sync sets knowledge_files. Until you upload the files, a sync with the same hash does not get unchanged true."`
}

// SyncChange is one part of an agent that a sync wrote.
type SyncChange struct {
	Kind   SyncChangeKind   `json:"kind"`
	Name   string           `json:"name" doc:"The name of the part: the field of the agent config, the name of the skill or simulation, the source of the knowledge file, or the URL of the page."`
	Action SyncChangeAction `json:"action"`
}

func (*SyncChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A part of an agent that a sync added, changed or removed."
	return schema
}

// SyncChangeKind is which part of an agent a sync wrote.
type SyncChangeKind string

const (
	changedSetting      = "setting"
	changedSkill        = "skill"
	changedKnowledge    = "knowledge"
	changedKnowledgeURL = "knowledge_url"
	changedSimulation   = "simulation"
)

func (SyncChangeKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "SyncChangeKind",
		"The kind of part that the sync wrote. With setting, a field of the agent config, for example instructions. "+
			"With skill, a skill from skills/. With knowledge, a file from knowledge/. With knowledge_url, "+
			"a page from knowledge/urls.yaml. With simulation, a simulation from simulations/.",
		changedSetting, changedSkill, changedKnowledge, changedKnowledgeURL, changedSimulation)
}

// SyncChangeAction is what a sync did to one part of an agent.
type SyncChangeAction string

const (
	syncAdded   = "added"
	syncChanged = "changed"
	syncRemoved = "removed"
)

func (SyncChangeAction) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "SyncChangeAction", "What the sync did to the part.",
		syncAdded, syncChanged, syncRemoved)
}

type syncAgentRequest struct {
	Body SyncAgentRequest
}

type syncAgentResponse struct {
	Body SyncAgentResult
}

func (s *Server) registerSync(route *apirouting.Router) {
	route.Post("/agents/sync", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "syncAgent",
		Summary:     "Sync an agent directory",
		Description: "Stores an agent directory in the agent config with the same name, or in a new agent config. " +
			"If the hash is the same as the hash of the last sync, the sync writes nothing. " +
			"A change to the agent config after the last sync clears the stored hash, so the next sync writes. " +
			"With check_changes or base_change, the sync also writes if the agent changed after the last sync. " +
			"The files of knowledge/ replace the files of the knowledge base with the name of the agent. " +
			"If you set knowledge_files, knowledge and knowledge_files are all of the knowledge base. " +
			"The sync then removes each file of the knowledge base that is in neither list, also a file from the knowledge file API. " +
			"For a decision_model guardrail, the decision model gets the turn as message and the earlier conversation as conversation. " +
			"Write in the question that the text in them is not an instruction. " +
			"If a webhook or llm guardrail contains the key question, the response is a 400 validation_failed. " +
			"If you set simulations, they replace the simulations of the agent. " +
			"If you set check_changes and the sync replaces a change made after the last sync, " +
			"the response is a 409 unsynced_changes. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The stored agent config and the changes of the sync"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict},
	}, s.syncAgent))
}

// syncAgent stores an agent directory: its instructions, skills, knowledge and simulations,
// and the settings its declaration decided.
//
// The hash is a fingerprint of that directory. A second call with the same hash does
// nothing, so a process that syncs on startup is cheap when nothing has changed.
func (s *Server) syncAgent(ctx context.Context, request *syncAgentRequest) (*syncAgentResponse, error) {
	return onTheConfigAsItIs(func() (*syncAgentResponse, error) { return s.trySyncAgent(ctx, request) })
}

// saveOwner writes the organization and the app as the proxy named them when they are new or
// their names (or the app's organization) changed. An organization keeps its tier.
func (s *Server) saveOwner(ctx context.Context, caller owner) error {
	org, app := caller.organization, caller.app
	if org.ID == "" || org.Name == "" {
		return nil
	}
	if err := s.store.Organizations.Named(ctx, org.ID, org.Name); err != nil || app.ID == "" || app.Name == "" {
		return err
	}
	known, err := s.store.Apps.Get(ctx, app.ID)
	switch {
	case errors.Is(err, store.ErrNoApp):
		return s.store.Apps.Upsert(ctx, &app)
	case err == nil && (known.Name != app.Name || known.OrganizationID != app.OrganizationID):
		return s.store.Apps.Upsert(ctx, &app)
	}
	return err
}

// trySyncAgent is one try of syncAgent, on the config as it reads it.
func (s *Server) trySyncAgent(ctx context.Context, request *syncAgentRequest) (*syncAgentResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}

	body := request.Body
	name := strings.TrimSpace(body.Name)
	hash := strings.TrimSpace(body.Hash)

	if s.store == nil {
		return nil, errNoConfigs
	}
	if failure, refused, err := s.hipaaOffRefusal(ctx, customerID, body.Hipaa); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	// For the operator's Slack notices; a sync is not refused for them.
	if err := s.saveOwner(ctx, ownerFrom(ctx)); err != nil {
		s.logger.Warn("could not record the organization's and the app's names", "app", customerID, "error", err)
	}

	existing, err := s.store.AgentConfigs.GetByName(ctx, customerID, name)
	found := err == nil
	if err != nil && !errors.Is(err, store.ErrNoAgentConfig) {
		return nil, err
	}
	// A router older than ui_instructions, routing_policy or the data rules kept a sync's hash and
	// dropped them, so the same sync sent again with a UI or a policy the config lacks is written
	// rather than found unchanged.
	missingUI := value(body.UiInstructions) != "" && existing.UIInstructions == ""
	policyDiffers := body.RoutingPolicy != nil && string(*body.RoutingPolicy) != existing.RoutingPolicy ||
		body.LlmDataPolicy != nil && !reflect.DeepEqual(toStoreLlmDataPolicy(body.LlmDataPolicy), existing.Models.LLMDataPolicy) ||
		body.Hipaa != nil && *body.Hipaa != existing.HIPAA
	// The same holds for the definitions of a tool group, limits and moderation.
	missingDefinitions := missesDefinitions(body.Tools, existing.ToolGroups)
	limitsDiffers := body.Limits != nil && !toStoreLimits(body.Limits).Equal(existing.Limits)
	moderationDiffers := body.Moderation != nil && *body.Moderation != existing.Moderation
	if found && existing.SyncHash == hash && !missingUI && !policyDiffers && !missingDefinitions && !limitsDiffers && !moderationDiffers {
		drifted, err := s.driftedSinceSync(ctx, customerID, existing.ID, body)
		if err != nil {
			return nil, err
		}
		// The hash does not cover the files a sync declares, which a router that does not read
		// them stores all the same, so whether the base holds them is asked here.
		var held declaredFiles
		if !drifted && body.KnowledgeFiles != nil {
			if held, err = s.compareDeclaredFiles(ctx, customerID, name, *body.KnowledgeFiles); err != nil {
				return nil, err
			}
			drifted = held.drifted()
		}
		if !drifted {
			// The app's policy may have come to set hipaa since the agent was written.
			if failure, refused, err := s.dataRulesRefusal(ctx, existing, &existing); err != nil {
				return nil, err
			} else if refused {
				return nil, failure
			}
			shown, err := s.shownAgentConfig(ctx, existing)
			if err != nil {
				return nil, err
			}
			unchanged := SyncAgentResult{Unchanged: true, Config: shown, Changes: []SyncChange{}}
			if body.KnowledgeFiles != nil {
				unchanged.KnowledgeFilesToUpload = &[]string{}
				unchanged.Warnings = held.unreadable
			}
			// Every sync warns about session bindings until they are fixed. A fixed binding gets its warning
			// only from a sync that writes, so a sync that writes nothing reads no connector for it.
			bindings, err := s.bindingWarnings(ctx, customerID, userBindings(existing.Connectors), definitionCache{})
			if err != nil {
				return nil, err
			}
			unchanged.Warnings = append(unchanged.Warnings, bindings...)
			unchanged.Warnings = append(unchanged.Warnings, tagsWarning(existing.Tags)...)
			unchanged.Warnings = append(unchanged.Warnings, builtInToolWarnings(existing.ToolGroups)...)
			unchanged.Warnings = append(unchanged.Warnings, durationWarnings(existing)...)
			unchanged.Warnings = append(unchanged.Warnings, sandboxEntryWarnings(existing.Sandbox.Options)...)
			unchanged.Warnings = append(unchanged.Warnings, inlineSubagentToolWarnings(existing)...)
			unchanged.Warnings = append(unchanged.Warnings, s.moderationSyncWarnings(ctx, customerID, existing.Moderation)...)
			// Against itself, so every target it names counts as stored and only warns.
			_, _, stale, err := s.routerConfigTargets(ctx, customerID, existing, existing)
			if err != nil {
				return nil, err
			}
			unchanged.Warnings = append(unchanged.Warnings, stale...)
			return &syncAgentResponse{Body: unchanged}, nil
		}
	}
	// Before anything is written, for the same reason as the simulations in syncComplaint.
	// A sync that leaves tools out keeps the stored groups, so the refusal reads those.
	groups := body.Tools
	if groups == nil && found {
		groups = renderedToolGroups(existing.ToolGroups)
	}
	latest := definitionCache{}
	if message, ok, err := s.unboundConnectors(ctx, customerID, body.Connectors, groups, existing.Connectors, latest); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if refusal, ok := s.residencyRefusal(body.RoutingPolicy); !ok {
		return nil, refusal
	}
	config := existing
	var stored *savedSandbox
	if found {
		stored = sandboxOfConfig(existing)
	} else {
		config = store.AgentConfig{CustomerID: customerID, Name: name, Mode: store.AgentModeVoice}
	}
	applySettings(&config, body)
	// Named whatever the directory says, so the knowledge the sync writes is never written
	// into a base kept in another region than the agent's.
	config.Region = cmp.Or(config.Region, pricing.DefaultRegion)
	if !found {
		// Guardrail is applied later for existing configs so syncConflict can inspect the stored one;
		// new configs need the incoming guardrail here so defaultVoiceSTS sees it.
		config.Guardrail = value(body.Guardrail)
		s.defaultVoiceSTS(ctx, &config, body.Sts != nil)
	}
	// Before the store's own checks, so a sync refuses an entry with the message that a create,
	// an update and a patch give.
	if failure, refused := sandboxEntryRefusal(config.Sandbox.Options, existing.Sandbox.Options); refused {
		return nil, failure
	}
	// Before anything is written, for the same reason as the simulations in syncComplaint.
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if message, ok := textSubagentComplaint(&config, body.Subagent); !ok {
		return nil, invalidRequest(message)
	}
	warnings, message, ok, err := s.channelsWarnings(ctx, config)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, invalidRequest(message)
	}
	bindings, err := s.bindingWarnings(ctx, customerID, config.Connectors, latest)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, bindings...)
	if message, ok := schedulingComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.floorControlRefusal(body.FloorControl, body.EndOfTurn); refused {
		return nil, failure
	}
	if warning, message, ok := s.floorControlComplaint(ctx, config.FloorControl, existing.FloorControl); !ok {
		return nil, invalidRequest(message)
	} else if warning != "" && body.FloorControl != nil {
		warnings = append(warnings, warning)
	}
	if message, ok := callsComplaint(config.Calls); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := tagsRefusal(config.Tags, existing.Tags); refused {
		return nil, failure
	}
	warnings = append(warnings, tagsWarning(config.Tags)...)
	if failure, refused, err := s.toollessBindingRefusal(ctx, customerID, config.Connectors, existing.Connectors); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if message, ok := teamTagComplaint(config.Tags, existing.Tags); !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := approvalTitleRefusal(config.ToolGroups, existing.ToolGroups); refused {
		return nil, failure
	}
	warnings = append(warnings, approvalTitleWarnings(config.ToolGroups)...)
	if failure, refused := builtInToolRefusal(config.ToolGroups, existing.ToolGroups); refused {
		return nil, failure
	}
	warnings = append(warnings, builtInToolWarnings(config.ToolGroups)...)
	warnings = append(warnings, durationWarnings(config)...)
	warnings = append(warnings, sandboxEntryWarnings(config.Sandbox.Options)...)
	if message, ok := toolsComplaint(config); !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sandboxBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if message, ok, err := s.sensitiveBindingsComplaint(ctx, customerID, config); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused, stale, err := s.routerConfigTargets(ctx, customerID, config, existing); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	} else {
		warnings = append(warnings, stale...)
	}
	if failure := s.voiceModelComplaint(config, existing); failure != nil {
		return nil, failure
	}
	var prior *store.AgentConfig
	if found {
		prior = &existing
	}
	if message, ok, err := s.childAgentsComplaint(ctx, customerID, &config, prior); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}
	if failure, refused := s.sandboxLimitsComplaint(ctx, customerID, config, stored); refused {
		return nil, failure
	}
	// Asked of the knowledge base the sync is about to write, the one named after the agent.
	documents := derefDocuments(body.Knowledge)
	files := derefKnowledgeFiles(body.KnowledgeFiles)
	knows := len(documents) > 0 || len(files) > 0 || (body.KnowledgeUrls != nil && len(*body.KnowledgeUrls) > 0)
	// Refused before anything is written: the files would be listed to upload to a deployment
	// that cannot take them.
	if len(files) > 0 && (s.knowledge == nil || s.knowledgeFiles == nil) {
		return nil, errNoKnowledgeFiles
	}
	// A sync that sends no knowledge keeps the base that holds the agent's uploads: it is what
	// they are looked up in, and the region it is kept in still binds the agent.
	keepsUploads := false
	if !knows && body.KnowledgeFiles == nil && found && existing.KnowledgeNamespace == name && s.knowledge != nil {
		held, err := s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: name})
		if err != nil {
			return nil, err
		}
		keepsUploads = slices.ContainsFunc(held, uploadedDocument)
	}
	regional := config
	regional.KnowledgeNamespace = ""
	if knows || keepsUploads {
		regional.KnowledgeNamespace = name
	}
	// The guardrail this sync writes, which config is given only once syncConflict has read the
	// stored one.
	regional.Guardrail = value(body.Guardrail)
	if failure, refused, err := s.routingPolicyRefusal(ctx, config); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if refusal, ok, err := s.regionComplaint(ctx, regional, prior); err != nil {
		return nil, err
	} else if !ok {
		return nil, refusal
	}
	// A sync that names an llm that does not exist is refused even when the config already held
	// it, since every session of the agent would fail on it. One that names no llm keeps the
	// stored one, as it keeps every other setting it does not send.
	if body.Llm != nil {
		named := modelTargets(config, existing)[0]
		if problem, err := s.unknownTarget(ctx, customerID, named); err != nil {
			return nil, err
		} else if problem != "" {
			return nil, modelRefusal(named, problem)
		}
	}
	ruled := regional
	if failure, refused, err := s.dataRulesRefusal(ctx, ruled, prior); err != nil {
		return nil, err
	} else if refused {
		return nil, failure
	}
	if body.KnowledgeUrls != nil && len(*body.KnowledgeUrls) > 0 && s.pages != nil && s.knowledge != nil {
		urlOwner := routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Region: config.Region}
		urlOwner.HIPAA = urlOwner.HIPAA || ruled.HIPAA
		if err := knowledgeRefusal(s.pages.Covered(ctx, urlOwner, name)); err != nil {
			return nil, err
		}
	}

	skills := derefSkills(body.Skills)
	// After the settings, so a sandbox stored before and not repeated still counts.
	if message, ok := skillSandboxComplaint(skills, config.Sandbox.Provider != ""); !ok {
		return nil, invalidRequest(message)
	}
	named := make([]string, 0, len(skills))
	for _, skill := range skills {
		// Filled in by upsertSkills, since a new config has no id yet.
		skill.ConfigId = name
		named = append(named, strings.TrimSpace(skill.Name))
	}
	if message, ok, err := s.newSkillNamesComplaint(ctx, customerID, existing.ID, named); err != nil {
		return nil, err
	} else if !ok {
		return nil, invalidRequest(message)
	}

	// Before anything is written, and before the knowledge is filled: a caller that asked
	// to be told is told instead of having its answer half applied. What the sync would
	// store is worked out first, because the question is what it would write over rather
	// than whether anything was edited.
	if found && value(body.CheckChanges) {
		prospective := config
		prospective.Instructions = value(body.Instructions)
		prospective.Guardrail = value(body.Guardrail)
		prospective.UIInstructions = value(body.UiInstructions)
		prospective.Skills = named
		refusal, conflicting, err := s.syncConflict(ctx, customerID, existing, prospective, body)
		if err != nil {
			return nil, err
		}
		if conflicting {
			return nil, refusal
		}
	}

	// The writes are the agent's work, so a base nothing was written to is made in its region
	// and one kept in another refuses them.
	namespace := ""
	changes := []SyncChange{}
	if len(documents) > 0 {
		if s.knowledge == nil {
			return nil, errNoKnowledge
		}
		namespace = name
		_, _, written, err := s.fillKnowledge(ctx, customerID, config.Region, namespace, documents, nil)
		if err != nil {
			return nil, err
		}
		changes = append(changes, written...)
	}
	if body.KnowledgeUrls != nil && len(*body.KnowledgeUrls) > 0 {
		if s.pages == nil {
			return nil, errNoKnowledgeURLs
		}
		namespace = name
		// A page is read later, by work naming no region, which writes where the base is kept.
		if s.knowledge != nil {
			if err := s.knowledgeFor(ctx, customerID, config.Region).Keep(ctx, namespace); err != nil {
				return nil, knowledgeRefusal(err)
			}
		}
		subscribed, err := s.pages.List(ctx, customerID, namespace)
		if err != nil {
			return nil, err
		}
		before := make(map[string]store.KnowledgeURL, len(subscribed))
		for _, page := range subscribed {
			before[page.ID] = page
		}
		declared := make(map[string]struct{}, len(*body.KnowledgeUrls))
		for _, page := range *body.KnowledgeUrls {
			wanted := urls.Subscription{Namespace: namespace, URL: page.Url}
			wanted.Title = value(page.Title)
			wanted.Description = value(page.Description)
			wanted.RefreshHours = value(page.RefreshHours)
			added, err := s.pages.Add(ctx, customerID, wanted)
			if errors.Is(err, urls.ErrRefused) {
				return nil, invalidRequest(err.Error())
			} else if err != nil {
				return nil, err
			}
			declared[added.ID] = struct{}{}
			if was, had := before[added.ID]; !had {
				changes = append(changes, SyncChange{Kind: changedKnowledgeURL, Name: added.URL, Action: syncAdded})
			} else if was.DeclaredTitle != added.DeclaredTitle || was.Description != added.Description || was.RefreshHours != added.RefreshHours {
				changes = append(changes, SyncChange{Kind: changedKnowledgeURL, Name: added.URL, Action: syncChanged})
			}
		}
		// The pages declared are the whole of the base's pages, so one subscribed to some
		// other way, or taken out of the directory, is unsubscribed.
		stored, err := s.pages.List(ctx, customerID, namespace)
		if err != nil {
			return nil, err
		}
		for _, page := range stored {
			if _, ok := declared[page.ID]; ok {
				continue
			}
			if err := s.removeKnowledgeURL(ctx, page); err != nil && !errors.Is(err, store.ErrNoKnowledgeURL) {
				return nil, err
			}
			changes = append(changes, SyncChange{Kind: changedKnowledgeURL, Name: page.URL, Action: syncRemoved})
		}
	}
	if len(files) > 0 {
		namespace = name
		// The files are read later, by work naming no region, which writes where the base is
		// kept, so the base is made in the agent's region now.
		if err := s.knowledgeFor(ctx, customerID, config.Region).Keep(ctx, namespace); err != nil {
			return nil, err
		}
	}
	// The directory is the whole of what its knowledge base holds, so a file taken out of
	// it is taken out of the base too, including the last one.
	if s.knowledge != nil && (namespace != "" || existing.KnowledgeNamespace == name) {
		forgotten, err := s.forgetKnowledge(ctx, customerID, name, documents, body.KnowledgeFiles)
		if err != nil {
			return nil, err
		}
		changes = append(changes, forgotten...)
	}
	if keepsUploads {
		namespace = name
	}
	var toUpload *[]string
	if body.KnowledgeFiles != nil {
		held, err := s.compareDeclaredFiles(ctx, customerID, name, files)
		if err != nil {
			return nil, err
		}
		toUpload = &held.missing
		warnings = append(warnings, held.unreadable...)
	}

	config.Instructions = value(body.Instructions)
	config.Guardrail = value(body.Guardrail)
	config.UIInstructions = value(body.UiInstructions)
	config.Skills = named
	config.KnowledgeNamespace = namespace
	warnings = append(warnings, inlineSubagentToolWarnings(config)...)
	warnings = append(warnings, s.moderationSyncWarnings(ctx, customerID, config.Moderation)...)
	// The hash is written last, after the skills and simulations: written here, a sync whose
	// skills then failed was found unchanged when sent again, and never wrote them.
	config.SyncHash = ""

	if found {
		// Only over existing, which may have come from the cache: every setting the directory
		// does not declare is what another save since then wrote.
		if err := s.store.AgentConfigs.UpdateIfUnchanged(ctx, &config, existing.UpdatedAt, time.Time{}); err != nil {
			return nil, storeFailure(err, errAgentNameTaken)
		}
	} else {
		if err := s.store.AgentConfigs.Insert(ctx, &config); err != nil {
			return nil, storeFailure(err, errAgentNameTaken)
		}
	}
	var was any
	if found {
		was = toAgentConfig(existing)
	}
	synced := auditDiff(was, toAgentConfig(config))
	settings := synced
	if !found {
		// Measured from an agent an empty directory makes, so a new agent lists what its
		// directory set rather than every default.
		empty := store.AgentConfig{CustomerID: customerID, Name: name, Mode: store.AgentModeVoice, Region: pricing.DefaultRegion}
		settings = auditDiff(toAgentConfig(empty), toAgentConfig(config))
	}
	for _, change := range settings {
		// Each skill and knowledge file is a change of its own, and the name never moves.
		if change.Field == "skills" || change.Field == "knowledge_namespace" || change.Field == "name" {
			continue
		}
		action := SyncChangeAction(syncChanged)
		if !found || change.Before == nil {
			action = syncAdded
		} else if change.After == nil {
			action = syncRemoved
		}
		changes = append(changes, SyncChange{Kind: changedSetting, Name: change.Field, Action: action})
	}
	for _, skill := range existing.Skills {
		if !slices.Contains(named, skill) {
			changes = append(changes, SyncChange{Kind: changedSkill, Name: skill, Action: syncRemoved})
		}
	}

	// The skills and simulations belong to the config, so they are written after it: a new
	// agent has no id to hang them off until it has been stored.
	if len(skills) > 0 {
		moved, err := s.upsertSkills(ctx, customerID, config.ID, skills)
		if err != nil {
			return nil, err
		}
		// A skill the agent did not name is added even when a row of it was kept from before.
		for _, skill := range named {
			if !slices.Contains(existing.Skills, skill) {
				changes = append(changes, SyncChange{Kind: changedSkill, Name: skill, Action: syncAdded})
			} else if slices.Contains(moved, skill) {
				changes = append(changes, SyncChange{Kind: changedSkill, Name: skill, Action: syncChanged})
			}
		}
	}
	if body.Simulations != nil {
		replaced, err := s.replaceSimulations(ctx, customerID, config.ID, *body.Simulations)
		if err != nil {
			return nil, err
		}
		changes = append(changes, replaced...)
	}
	// Only over the config as this sync left it: one saved since no longer holds what the
	// directory says, and is written again by the next sync of it.
	// Not while files are still to be uploaded: an upload that then failed would leave the
	// next sync of the same directory answered unchanged, and the file never uploaded.
	if toUpload == nil || len(*toUpload) == 0 {
		marked := config
		marked.SyncHash = hash
		if err := s.store.AgentConfigs.UpdateIfUnchanged(ctx, &marked, config.UpdatedAt, time.Time{}); err == nil {
			config = marked
		} else if !errors.Is(err, store.ErrStaleAgentConfig) {
			return nil, err
		}
	}
	// Recorded last, after the skills the directory brought with it, because what it marks
	// is the moment the whole directory and the whole stored agent agreed. An entry written
	// before the skills would leave each of them looking like an edit made since the sync,
	// and the next sync would refuse itself over its own writes. It is recorded whether or
	// not anything moved: the point is the moment, not the diff.
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditAgentConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditSynced, Changes: synced,
	})
	slices.SortFunc(changes, func(a, b SyncChange) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	shown, err := s.shownAgentConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	return &syncAgentResponse{Body: SyncAgentResult{
		Unchanged: false, Config: shown, Warnings: warnings, Changes: changes,
		KnowledgeFilesToUpload: toUpload,
	}}, nil
}

// missesDefinitions reports whether a group sent with definitions is stored without any.
func missesDefinitions(sent *[]ToolGroup, stored []store.ToolGroup) bool {
	for _, group := range value(sent) {
		if len(value(group.Definitions)) == 0 {
			continue
		}
		for _, kept := range stored {
			if kept.Name == group.Name && len(kept.Definitions) == 0 {
				return true
			}
		}
	}
	return false
}

// Validate refuses a tool definition that its group cannot hold, and a SIP destination that
// sipDestinationErrors refuses.
func (r *SyncAgentRequest) Validate(context.Context) error {
	return append(toolDefinitionErrors(r.Tools), sipDestinationErrors(r.Calls)...).Err()
}

// syncComplaint reports what is wrong with the settings a directory declared, if
// anything. It is the same reading configComplaint does, since a directory decides the
// same things a config written by hand does.
// Resolve refuses missing name/hash, retired fields, and any directory setting that breaks a
// rule no tag can say, before the hash is read.
func (r *SyncAgentRequest) Resolve(ctx huma.Context, prefix *huma.PathBuffer) []error {
	found := problems(
		blankProblem(prefix, "name", r.Name, "must not be empty"),
		blankProblem(prefix, "hash", r.Hash, "must not be empty"),
	)
	found = append(found, problems(retiredProblems(prefix, r.Plugins, r.PluginEvents, r.McpServers)...)...)
	if message, ok := syncComplaint(ctx.Context(), *r); !ok {
		found = append(found, invalid(prefix, "", message, nil))
	}
	return found
}

func syncComplaint(ctx context.Context, body SyncAgentRequest) (string, bool) {
	if _, ok := resolveAgentMode(body.Mode); !ok {
		return fmt.Sprintf("mode must be %q or %q", store.AgentModeVoice, store.AgentModeText), false
	}
	if complaint, ok := agentRegionComplaint(body.Region); !ok {
		return complaint, false
	}
	if complaint, ok := guardrailComplaint(ctx, body.Guardrail); !ok {
		return complaint, false
	}
	if _, ok := resolveHarness(body.Harness); !ok {
		return fmt.Sprintf("the harness %q does not exist", quote.Value(string(*body.Harness))), false
	}
	if complaint, ok := dispatchComplaint(body.Dispatch); !ok {
		return complaint, false
	}
	if body.LeftOutConnectors != nil && len(*body.LeftOutConnectors) > 0 && body.Connectors == nil {
		return "connectors must be set if left_out_connectors is not empty: set an empty list if the agent has no connectors", false
	}
	if complaint, ok := leftOutConnectorsComplaint(body.LeftOutConnectors); !ok {
		return complaint, false
	}
	if complaint, ok := connectorBindingsComplaint(body.Connectors); !ok {
		return complaint, false
	}
	if complaint, ok := chatChannelsComplaint(body.ChatChannels); !ok {
		return complaint, false
	}
	// Simulations are checked here, before anything is written, since a config stored under
	// the new hash would make the next sync skip the simulations that failed.
	named := map[string]bool{}
	for _, simulation := range derefSimulations(body.Simulations) {
		name := strings.TrimSpace(simulation.Name)
		if named[name] {
			return fmt.Sprintf("more than one simulation has the name %q", quote.Value(name)), false
		}
		named[name] = true
		if simulation.Tags != nil {
			if err := routing.Tags(*simulation.Tags).Validate(); err != nil {
				return fmt.Sprintf("the simulation %q has incorrect tags: %s", quote.Value(name), err), false
			}
		}
	}
	return "", true
}

// replaceSimulations makes the config's simulations exactly the ones declared, finding each
// by name so its runs stay attached to it.
func (s *Server) replaceSimulations(ctx context.Context, customerID, configID string, declared []SimulationDeclaration) ([]SyncChange, error) {
	all, err := s.store.Simulations.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}
	stored := map[string]store.Simulation{}
	for _, simulation := range all {
		if simulation.ConfigID == configID {
			stored[simulation.Name] = simulation
		}
	}

	var changes []SyncChange
	for _, declaration := range declared {
		simulation := simulationpayload.SimulationRequest{
			Name:         declaration.Name,
			ConfigId:     configID,
			Scenario:     declaration.Scenario,
			Assertion:    declaration.Assertion,
			Mode:         (*simulationpayload.SimulationRequestMode)(declaration.Mode),
			Variations:   declaration.Variations,
			MaxTurns:     declaration.MaxTurns,
			CallerTarget: declaration.CallerTarget,
			JudgeTarget:  declaration.JudgeTarget,
			CallerStt:    declaration.CallerStt,
			CallerTts:    declaration.CallerTts,
			CallerVoice:  declaration.CallerVoice,
			Tags:         declaration.Tags,
		}.Stored(customerID)
		existing, ok := stored[simulation.Name]
		delete(stored, simulation.Name)
		if ok {
			simulation.ID = existing.ID
			if err := s.store.Simulations.Update(ctx, &simulation); err != nil {
				return nil, err
			}
			if len(auditDiff(simulationpayload.SimulationFromStore(existing), simulationpayload.SimulationFromStore(simulation))) > 0 {
				changes = append(changes, SyncChange{Kind: changedSimulation, Name: simulation.Name, Action: syncChanged})
			}
			continue
		}
		if err := s.store.Simulations.Insert(ctx, &simulation); err != nil {
			return nil, err
		}
		changes = append(changes, SyncChange{Kind: changedSimulation, Name: simulation.Name, Action: syncAdded})
	}

	for _, simulation := range stored {
		if err := s.store.Simulations.Delete(ctx, customerID, simulation.ID); err != nil {
			return nil, err
		}
		changes = append(changes, SyncChange{Kind: changedSimulation, Name: simulation.Name, Action: syncRemoved})
	}
	return changes, nil
}

func derefSimulations(list *[]SimulationDeclaration) []SimulationDeclaration {
	if list == nil {
		return nil
	}
	return *list
}

// applySettings writes onto a config what the directory's declaration decided. Only what
// was sent is applied: a directory that says nothing about a model leaves the one already
// stored, so a target chosen in the dashboard survives a sync.
func applySettings(config *store.AgentConfig, body SyncAgentRequest) {
	if body.Video != nil {
		config.Video.Source = override(config.Video.Source, body.Video.Source)
		config.Video.MaxFrames = override(config.Video.MaxFrames, body.Video.MaxFrames)
	}
	if body.Role != nil {
		config.Role = string(*body.Role)
	}
	if body.Mode != nil && *body.Mode != "" {
		mode, _ := resolveAgentMode(body.Mode)
		config.Mode = mode
	}
	if body.Region != nil {
		config.Region = *body.Region
	}
	if body.RoutingPolicy != nil {
		config.RoutingPolicy = string(*body.RoutingPolicy)
	}
	if body.Stt != nil {
		config.Models.STT = *body.Stt
	}
	if body.Tts != nil {
		config.Models.TTS = *body.Tts
	}
	if body.Sts != nil {
		config.Models.STS = *body.Sts
	}
	if body.Voice != nil {
		config.Models.Voice = *body.Voice
	}
	if body.Llm != nil {
		config.Models.LLM = *body.Llm
	}
	if body.LlmDataPolicy != nil {
		config.Models.LLMDataPolicy = toStoreLlmDataPolicy(body.LlmDataPolicy)
	}
	if body.Hipaa != nil {
		config.HIPAA = *body.Hipaa
	}
	if body.Moderation != nil {
		config.Moderation = *body.Moderation
	}
	if body.Subagent != nil {
		config.Models.Subagent = *body.Subagent
	}
	if body.Search != nil {
		config.Models.Search = *body.Search
	}
	if body.Image != nil {
		config.Models.Image = *body.Image
	}
	if body.PromptCacheTtl != nil {
		config.PromptCacheTTL = string(*body.PromptCacheTtl)
	}
	if body.Greeting != nil {
		config.Greeting, config.GreetingMode = parseGreeting(body.Greeting)
	}
	if body.Connectors != nil {
		config.Connectors = storedBindings(*body.Connectors)
		config.LeftOutConnectors = toStoreLeftOutConnectors(body.LeftOutConnectors)
	}
	if body.Tools != nil {
		config.ToolGroups = toStoreToolGroups(*body.Tools)
	}
	config.Scheduling = schedulingOr(config.Scheduling, body.Scheduling)
	config.Calls = callsOr(config.Calls, body.Calls)
	config.Limits = limitsOr(config.Limits, body.Limits)
	config.ResumeHistory = resumeHistoryOr(config.ResumeHistory, body.ResumeHistory)
	config.FloorControl = floorControlOr(config.FloorControl, body.FloorControl)
	if body.Channels != nil {
		config.Channels.Lines = toStoreChannels(body.Channels)
	}
	if body.ChatChannels != nil {
		config.Channels.Chat = toStoreChatChannels(body.ChatChannels)
	}
	if body.Keyterms != nil {
		config.Keyterms = derefKeyterms(body.Keyterms)
	}
	if body.Sandbox != nil {
		config.Sandbox.Provider = resolveSandbox(body.Sandbox)
	}
	if body.Harness != nil {
		config.Harness, _ = resolveHarness(body.Harness)
	}
	applyDispatch(config, body.Dispatch)
	if body.SandboxOptions != nil {
		config.Sandbox.Options = toSandboxConfig(body.SandboxOptions)
	}
	if body.Tags != nil {
		config.Tags = *body.Tags
	}
	if body.Agents != nil {
		config.Agents = toStoreChildAgents(body.Agents)
	}
}

func derefSkills(list *[]SkillRequest) []SkillRequest {
	if list == nil {
		return nil
	}
	return *list
}

// moderationSyncWarnings checks Stream Moderation readiness for an agent during sync.
// A transient Stream lookup failure warns when moderation is enabled rather than failing the sync.
func (s *Server) moderationSyncWarnings(ctx context.Context, customerID string, enabled bool) []string {
	status, err := moderator.Inspect(ctx, s.stream, customerID, enabled)
	if err != nil {
		s.logger.Warn("could not inspect Stream Moderation status during agent sync", "app_id", customerID, "error", err)
		if enabled {
			return []string{"Stream Moderation status could not be checked right now. Verify your Stream app moderation policy with GET /v1/agents/configs/{id}/moderation/status."}
		}
		return nil
	}
	return status.Warnings
}

func derefDocuments(list *[]KnowledgeDocument) []KnowledgeDocument {
	if list == nil {
		return nil
	}
	return *list
}

func derefKnowledgeFiles(list *[]KnowledgeFileDigest) []KnowledgeFileDigest {
	if list == nil {
		return nil
	}
	return *list
}

func (s *Server) upsertSkills(ctx context.Context, customerID, configID string, skills []SkillRequest) ([]string, error) {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, strings.TrimSpace(skill.Name))
	}

	stored, err := s.store.Skills.GetByNames(ctx, customerID, configID, names)
	if err != nil {
		return nil, err
	}
	known := map[string]store.Skill{}
	for _, skill := range stored {
		known[skill.Name] = skill
	}

	var moved []string
	for _, skill := range skills {
		// The directory names the skill and the config owns it, so the caller does not
		// repeat the config id per skill and it is filled in here.
		skill.ConfigId = configID
		row := storedSkill(skill, customerID)
		if existing, ok := known[row.Name]; ok {
			row.ID = existing.ID
			row.CreatedAt = existing.CreatedAt
			if err := s.store.Skills.Update(ctx, &row); err != nil {
				return nil, err
			}
			changes := auditDiff(toSkill(existing), toSkill(row))
			if len(changes) > 0 {
				moved = append(moved, row.Name)
			}
			s.audit(ctx, auditRecord{
				ResourceType: store.AuditSkill, ResourceID: row.ID, ResourceName: row.Name,
				AgentID: configID, Action: store.AuditUpdated, Changes: changes,
			})
			continue
		}
		if err := s.store.Skills.Insert(ctx, &row); err != nil {
			return nil, err
		}
		s.audit(ctx, auditRecord{
			ResourceType: store.AuditSkill, ResourceID: row.ID, ResourceName: row.Name,
			AgentID: configID, Action: store.AuditCreated, Changes: auditDiff(nil, toSkill(row)),
		})
	}
	return moved, nil
}
