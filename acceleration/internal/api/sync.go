package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	simulationpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SyncAgentRequest is an agent directory as it is on disk.
type SyncAgentRequest struct {
	Name              string                     `json:"name" doc:"What the config is called, which is also the directory's name."`
	Hash              string                     `json:"hash" doc:"A fingerprint of the directory. A second sync with the same hash does nothing."`
	CheckChanges      *bool                      `json:"check_changes,omitempty" doc:"Refuse the sync, with unsynced_changes, when somebody has changed one of the settings it would write since the last sync -- in the dashboard, say. A client that asks for this shows the person what changed (GET /v1/agents/configs/{id}/changes) and syncs again with base_change once they have decided. Omitted, the sync writes over whatever is there, which is what a process syncing on startup wants."`
	BaseChange        *string                    `json:"base_change,omitempty" doc:"The newest change the caller has already seen, as last_change named it. Everything up to it is taken as decided, so the sync is not refused for it again."`
	Instructions      *string                    `json:"instructions,omitempty"`
	Guardrail         *string                    `json:"guardrail,omitempty" doc:"The directory's guardrail.md, whole: frontmatter saying how to screen a turn, then the policy in prose. Empty means every turn is answered."`
	UiInstructions    *string                    `json:"ui_instructions,omitempty" doc:"What teaches the agent's model to answer with UI, which the SDK compiles from agent.yaml's ui key. Kept apart from instructions, so a session opened with ui false is not told them. Left out, the agent is taught none."`
	Skills            *[]SkillRequest            `json:"skills,omitempty"`
	Knowledge         *[]KnowledgeDocument       `json:"knowledge,omitempty"`
	KnowledgeFiles    *[]KnowledgeFileDigest     `json:"knowledge_files,omitempty" maxItems:"1000" doc:"The files in the directory's knowledge/ that are read rather than sent as text, such as PDF and Word documents, each by its source and the SHA-256 of its content. Sent, they and knowledge are the whole of the knowledge base: a file of it that neither names, including one uploaded through the knowledge file API, is removed. The answer's knowledge_files_to_upload names the ones the knowledge base does not hold with that content, which the client uploads with POST /v1/agents/knowledge/files under the same source. Left out, the uploaded files of the knowledge base are left alone."`
	KnowledgeUrls     *[]KnowledgeUrlDeclaration `json:"knowledge_urls,omitempty" doc:"The pages the directory's knowledge/urls.yaml declares, the whole of the pages its knowledge base is kept filled from: a page of that knowledge base not listed, including one subscribed to through the knowledge url API, is unsubscribed and its passages removed. Left out or empty, the pages stored stay as they are. They are subscribed to in the same knowledge base as the files, so one lookup covers both."`
	Simulations       *[]SimulationDeclaration   `json:"simulations,omitempty" doc:"The simulations the directory's simulations/*.yaml declare. Sent, they are the whole of the agent's simulations: each is found by name, and one no longer declared is deleted. Left out, the stored ones are left alone."`
	Role              *AgentRole                 `json:"role,omitempty"`
	Mode              *AgentMode                 `json:"mode,omitempty"`
	RoutingPolicy     *RoutingPolicy             `json:"routing_policy,omitempty" doc:"agent.yaml's routing_policy: the regions the agent's work may be placed in. An agent may narrow its app's policy but cannot loosen a strict one. A sync that changes the agent is refused (400) when the policy differs from the app's us_only or eu_only, when the policy in effect is canada_only, when it keeps work in a geography the app is not served from, when it keeps work in a geography this deployment has no region in, or when the agent's region is outside that geography: eu_only needs region eu. A repeat sync with nothing to write is answered unchanged first. Empty follows the app's. Left out, a new agent follows the app's and a stored one keeps its policy."`
	Region            *string                    `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter and up to 31 of a-z, 0-9 and hyphens, such as us or eu" example:"eu" doc:"agent.yaml's region: where the agent's work is done, us or eu for now. Every model its sessions run is served there and nowhere else, its knowledge base is kept there, and its sandbox is made there. A sync is refused (400), before anything is written, when a model the agent names has no instance there, naming each and the region, when its knowledge base is already kept in another region, since a knowledge base is never moved, or when it names a sandbox and none runs there. Left out, a new agent is in us and a stored one keeps its region."`
	Stt               *string                    `json:"stt,omitempty"`
	Tts               *string                    `json:"tts,omitempty"`
	Sts               *string                    `json:"sts,omitempty" doc:"A speech-to-speech target: one native audio model that hears the caller and speaks back. Naming one makes the agent native, and stt, tts and llm are then not used. Omitted when creating a new voice config with no cascade settings, it defaults to sts-fast where available; on an existing config, omitting it keeps what is stored. An empty string explicitly selects the cascade."`
	Voice             *string                    `json:"voice,omitempty" doc:"The voice the agent speaks in, as TtsOptions.voice takes it: a provider's own voice id, or one of your voices, with the custom: prefix to mean only yours. A native agent (sts) takes the vendor's own voice name instead."`
	Llm               *string                    `json:"llm,omitempty"`
	Video             *SessionVideo              `json:"video,omitempty"`
	Subagent          *string                    `json:"subagent,omitempty" doc:"Only a voice agent names one: a text agent runs everything on its llm."`
	Search            *string                    `json:"search,omitempty"`
	Image             *string                    `json:"image,omitempty" doc:"agent.yaml's image: what the agent draws pictures with. Left out, the stored one stays; an empty string removes it."`
	PromptCacheTtl    *PromptCacheTtl            `json:"prompt_cache_ttl,omitempty" doc:"agent.yaml's prompt_cache_ttl. Left out, the stored one stays."`
	Greeting          *Greeting                  `json:"greeting,omitempty"`
	Plugins           *[]retiredPlugin           `json:"plugins,omitempty" deprecated:"true" doc:"No longer read: plugins were replaced by connectors, so name the provider under connectors. A non-empty list is refused (400); an empty one names nothing."`
	PluginEvents      *[]map[string]any          `json:"plugin_events,omitempty" deprecated:"true" doc:"No longer read: plugins were replaced by connectors, so name the provider under connectors. A non-empty list is refused (400); an empty one names nothing."`
	McpServers        *[]map[string]any          `json:"mcp_servers,omitempty" deprecated:"true" doc:"No longer read: a server named by URL is now a custom connector, so create one for its URL and name it under connectors. A non-empty list is refused (400); an empty one names nothing."`
	Channels          *AgentChannels             `json:"channels,omitempty" doc:"Lines this agent answers on besides Stream Chat, each a number the app connected."`
	ChatChannels      *[]AgentChatChannel        `json:"chat_channels,omitempty" maxItems:"16" doc:"agent.yaml's chat_channels: the Stream Chat channel types of the app's own Stream app this agent answers in besides agent channels, as AgentConfigRequest's chat_channels names them, with the same rules. Sent, they replace the stored list whole, an empty list removing it. Left out, the stored list stays."`
	Connectors        *[]AgentConnectorBinding   `json:"connectors,omitempty" maxItems:"64" doc:"The connectors agent.yaml binds. Sent, they are the whole of the agent's bindings and replace the ones stored, an empty list removing them all. Left out, the stored ones are left alone."`
	LeftOutConnectors *[]LeftOutConnector        `json:"left_out_connectors,omitempty" maxItems:"64" doc:"The connectors agent.yaml names that the client left out of connectors, because the app has no connector by the id they name or no connection by the id or label they name. Stored as sent and served on the config, so the dashboard can say what the agent is missing. A non-empty list is refused without connectors: a sync that sends connectors replaces the stored ones with these, or with none when this is left out, and a sync that sends neither leaves them alone. At most 64, as connectors."`
	Keyterms          *[]string                  `json:"keyterms,omitempty"`
	Sandbox           *Sandbox                   `json:"sandbox,omitempty"`
	Harness           *Harness                   `json:"harness,omitempty"`
	Dispatch          *AgentDispatch             `json:"dispatch,omitempty"`
	// SandboxOptions is how the sandbox is built. Left out keeps what is stored.
	SandboxOptions *SandboxOptions    `json:"sandbox_options,omitempty"`
	Tags           *map[string]string `json:"tags,omitempty"`
	Agents         *[]ChildAgent      `json:"agents,omitempty" maxItems:"16" doc:"agent.yaml's agents: the app's other text agents this one may hand work to, each as a tool, by name. Sent, they replace the stored list whole, an empty list removing it; left out, the stored list stays. An agent named must already exist, so a directory is synced after the agents it names."`
	Tools          *[]ToolGroup       `json:"tools,omitempty" maxItems:"64" doc:"agent.yaml's tools: the functions an SDK provides that the agent may offer, in named groups, as AgentConfigRequest's tools names them, with the same rules. Sent, they replace the stored groups whole, an empty list removing them. Left out, the stored ones stay."`
	Calls          *AgentCalls        `json:"calls,omitempty" doc:"The tools an agent on a phone call is offered: end the call, press keys, transfer. A tool left out keeps what is stored; a tool sent replaces its settings whole."`
	Scheduling     *AgentScheduling   `json:"scheduling,omitempty" doc:"Whether the agent may schedule tasks for its users, and the defaults those tasks take. A setting left out keeps what is stored."`
	ResumeHistory  *ResumeHistory     `json:"resume_history,omitempty" doc:"How a conversation is handed back to the model when a session carries it on. A setting left out keeps what is stored."`
	FloorControl   *FloorControl      `json:"floor_control,omitempty" doc:"agent.yaml's floor_control: the model that controls the agent's floor, and how long a caller may wait once they stop. Sent, it replaces the stored choice whole, and an empty object is no choice again; left out or null, the stored one stays. An agent that chose none gets the router's default: the flow controller, or stream/chorus-asr at the server's default point where the router defaults every agent to it; {model: flow-controller} keeps the flow controller whatever that default. stream/chorus-asr on a router without a chorus-asr server is refused (400), and so is a max_wait_ms shorter than every point the chorus-asr server publishes, before anything is written. When the server cannot be asked the wait is kept and a warning says so, as it does of a point that fails the server's dictation guard."`
	EndOfTurn      any                `json:"end_of_turn,omitempty" hidden:"true"` // refused: floor_control's max_wait_ms replaced it
}

func (*SyncAgentRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An agent directory as it is on disk. Everything after the simulations " +
		"is what the directory's declaration decides rather than what it holds, and a setting " +
		"left out leaves whatever is stored, so a model chosen in the dashboard survives a sync " +
		"that says nothing about it."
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
	Name        string         `json:"name" minLength:"1" maxLength:"63" doc:"The alias agent.yaml gave the connector."`
	ConnectorId string         `json:"connector_id" minLength:"1" maxLength:"64" doc:"The connector agent.yaml named, or the alias when it named none."`
	Connection  string         `json:"connection,omitempty" minLength:"1" maxLength:"120" doc:"The connection id or label agent.yaml named, which no connection of the app has. Absent only with reason connector_not_found, for a binding that names no connection, such as one each user connects."`
	Reason      *LeftOutReason `json:"reason,omitempty" doc:"Why the client left the connector out, as it sent it. Absent when it sent none."`
}

func (*LeftOutConnector) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector agent.yaml names that a sync left out, because the app " +
		"has no connector by the id it names (connector_not_found) or no connection by the id " +
		"or label it names (connection_not_found)."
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
		"connector_not_found: the app has no connector by the id agent.yaml names, such as one that "+
			"was deleted. connection_not_found: the connector exists, and the app has no connection "+
			"of it by the id or label agent.yaml names.",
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
			return fmt.Sprintf("left_out_connectors[%d].connection is required unless reason is %s", i, LeftOutConnectorNotFound), false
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
	RefreshHours *int    `json:"refresh_hours,omitempty" minimum:"1" example:"24" doc:"How often the page is read again on its own, in hours. Omit it and the page is read on every sync that changes the directory, never on a schedule."`
}

// KnowledgeFileDigest is one file an agent directory holds in knowledge/ that is
// uploaded to be read rather than sent as text.
type KnowledgeFileDigest struct {
	Source string `json:"source" minLength:"1" maxLength:"256" validate:"notblank" example:"manual.pdf" doc:"The file's path under knowledge/, which the upload is keyed by."`
	Sha256 string `json:"sha256" pattern:"^[0-9a-f]{64}$" patternDescription:"64 lowercase hex digits" doc:"The hex SHA-256 of the file's content."`
}

func (*KnowledgeFileDigest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A file an agent directory holds in knowledge/ that is uploaded to be read, " +
		"named by its source and the digest of its content."
	return schema
}

func (*KnowledgeUrlDeclaration) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A page an agent directory declares, in the knowledge base named after it."
	return schema
}

// SimulationDeclaration is one simulation an agent directory declares. It runs against the
// agent being synced, so it names no config.
type SimulationDeclaration struct {
	Name         string             `json:"name" minLength:"1" doc:"Unique among the agent's simulations, and what a sync finds it again by."`
	Scenario     string             `json:"scenario" minLength:"1" doc:"What the caller wants, in your own words and over as many turns as it takes."`
	Assertion    string             `json:"assertion" minLength:"1" doc:"What has to be true at the end for a run to have passed."`
	Mode         *string            `json:"mode,omitempty" enum:"text,audio" doc:"Text when left out."`
	Variations   *int               `json:"variations,omitempty" minimum:"1" maximum:"10" doc:"How many ways of asking the same thing one run tries."`
	MaxTurns     *int               `json:"max_turns,omitempty" minimum:"1" maximum:"200" doc:"How many times the caller may speak. Twelve when left out."`
	CallerTarget *string            `json:"caller_target,omitempty"`
	JudgeTarget  *string            `json:"judge_target,omitempty"`
	CallerStt    *string            `json:"caller_stt,omitempty"`
	CallerTts    *string            `json:"caller_tts,omitempty"`
	CallerVoice  *string            `json:"caller_voice,omitempty"`
	Tags         *map[string]string `json:"tags,omitempty"`
}

func (*SimulationDeclaration) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A simulation an agent directory declares in simulations/*.yaml. It " +
		"runs against the agent being synced."
	return schema
}

// SyncAgentResult is the config a sync left stored.
type SyncAgentResult struct {
	Unchanged bool         `json:"unchanged" doc:"True when the hash matched and nothing was written."`
	Config    AgentConfig  `json:"config"`
	Warnings  []string     `json:"warnings,omitempty" doc:"What was stored but will not work yet, such as a channel line the app has not connected."`
	Changes   []SyncChange `json:"changes" required:"false" nullable:"false" doc:"What the sync added, changed or removed, sorted by kind and then name. A first sync adds each part of the directory. Empty when unchanged is true."`
	// A pointer, so a sync that declared files is answered with an empty list when the
	// knowledge base holds them all, and a client can tell that from a router that does not
	// read knowledge_files.
	KnowledgeFilesToUpload *[]string `json:"knowledge_files_to_upload,omitempty" doc:"Sent when the sync declared knowledge_files: the sources of those the knowledge base does not hold with the declared content, to upload with POST /v1/agents/knowledge/files under the same source. Until they are uploaded the sync is not recorded as done, so the next one with the same hash is not answered unchanged."`
}

// SyncChange is one part of an agent that a sync wrote.
type SyncChange struct {
	Kind   SyncChangeKind   `json:"kind"`
	Name   string           `json:"name" doc:"The setting as the config names it, the name of the skill or simulation, the source of the knowledge file, or the URL of the page."`
	Action SyncChangeAction `json:"action"`
}

func (*SyncChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One part of an agent that a sync added, changed or removed."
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
		"setting for a field of the config, such as instructions or guardrail. skill, knowledge, "+
			"knowledge_url and simulation for one item of skills/, knowledge/, knowledge/urls.yaml "+
			"and simulations/.",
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
		Summary:     "Store an agent directory's instructions, skills, knowledge, simulations and settings",
		Description: "Reads as \"this is what the agent is\", from a directory of agent.yaml, " +
			"instructions.md, skills/, knowledge/ and simulations/. The hash is a fingerprint of " +
			"that directory: a second call with the same hash does nothing, so a process that " +
			"syncs on startup is cheap when nothing has changed.\n\n" +
			"agent.yaml decides the models, the voice and the rest of a config, so an agent kept " +
			"in a repository needs nothing written by hand. A setting it leaves out is left alone " +
			"rather than blanked.\n\n" +
			"knowledge/ is the whole of the knowledge base named after the agent, and simulations/ " +
			"the whole of its simulations: a file taken out of the directory is taken out of the " +
			"backend on the next sync.\n\n" +
			"A directory is not the only thing that writes an agent: somebody may have changed " +
			"one of the same settings in the dashboard since the last sync. Send " +
			"`check_changes` and such a sync is refused with `unsynced_changes` instead of " +
			"writing over them -- only when it really would write over them, so a directory " +
			"that already holds what the dashboard says syncs without complaint. Read the " +
			"changes from `GET /v1/agents/configs/{id}/changes`, let the person decide, and " +
			"sync again with `base_change` to go ahead.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an end " +
			"user's device.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The config as stored, or as it already was"},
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
	stored, err := s.store.Organizations.Get(ctx, org.ID)
	switch {
	case errors.Is(err, store.ErrNoOrganization):
		err = s.store.Organizations.Upsert(ctx, &org)
	case err == nil && stored.Name != org.Name:
		stored.Name = org.Name
		err = s.store.Organizations.Upsert(ctx, &stored)
	}
	if err != nil || app.ID == "" || app.Name == "" {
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
	// For the operator's Slack notices; a sync is not refused for them.
	if err := s.saveOwner(ctx, ownerFrom(ctx)); err != nil {
		s.logger.Warn("could not record the organization's and the app's names", "app", customerID, "error", err)
	}

	existing, err := s.store.AgentConfigs.GetByName(ctx, customerID, name)
	found := err == nil
	if err != nil && !errors.Is(err, store.ErrNoAgentConfig) {
		return nil, err
	}
	// A router older than ui_instructions or routing_policy kept a sync's hash and dropped them, so
	// the same sync sent again with a UI or a policy the config lacks is written rather than found
	// unchanged.
	missingUI := value(body.UiInstructions) != "" && existing.UIInstructions == ""
	policyDiffers := body.RoutingPolicy != nil && string(*body.RoutingPolicy) != existing.RoutingPolicy
	// The same holds for the definitions of a tool group.
	missingDefinitions := missesDefinitions(body.Tools, existing.ToolGroups)
	if found && existing.SyncHash == hash && !missingUI && !policyDiffers && !missingDefinitions {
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
			unchanged := SyncAgentResult{Unchanged: true, Config: toAgentConfig(existing), Changes: []SyncChange{}}
			if body.KnowledgeFiles != nil {
				unchanged.KnowledgeFilesToUpload = &[]string{}
				unchanged.Warnings = held.unreadable
			}
			return &syncAgentResponse{Body: unchanged}, nil
		}
	}
	// Before anything is written, for the same reason as the simulations in syncComplaint.
	// A sync that leaves tools out keeps the stored groups, so the refusal reads those.
	groups := body.Tools
	if groups == nil && found {
		groups = renderedToolGroups(existing.ToolGroups)
	}
	if message, ok, err := s.unboundConnectors(ctx, customerID, body.Connectors, groups); err != nil {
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
	if message, ok := teamTagComplaint(config.Tags, existing.Tags); !ok {
		return nil, invalidRequest(message)
	}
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
	if message, ok := s.liveSTTComplaint(config, existing.Models.STT); !ok {
		return nil, invalidRequest(message)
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
				return nil, err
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
	return &syncAgentResponse{Body: SyncAgentResult{
		Unchanged: false, Config: toAgentConfig(config), Warnings: warnings, Changes: changes,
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

// Validate refuses a tool definition that its group cannot hold.
func (r *SyncAgentRequest) Validate(context.Context) error {
	return toolDefinitionErrors(r.Tools).Err()
}

// syncComplaint reports what is wrong with the settings a directory declared, if
// anything. It is the same reading configComplaint does, since a directory decides the
// same things a config written by hand does.
// Resolve refuses missing name/hash, retired fields, and any directory setting that breaks a
// rule no tag can say, before the hash is read.
func (r *SyncAgentRequest) Resolve(ctx huma.Context, prefix *huma.PathBuffer) []error {
	found := problems(
		blankProblem(prefix, "name", r.Name, "an agent config needs a name"),
		blankProblem(prefix, "hash", r.Hash, "a hash is required, so a second sync can do nothing"),
	)
	found = append(found, problems(retiredProblems(prefix, r.Plugins, r.PluginEvents, r.McpServers)...)...)
	if message, ok := syncComplaint(ctx.Context(), *r); !ok {
		found = append(found, invalid(prefix, "", message, nil))
	}
	return found
}

func syncComplaint(ctx context.Context, body SyncAgentRequest) (string, bool) {
	if _, ok := resolveAgentMode(body.Mode); !ok {
		return fmt.Sprintf("an agent is either %s or %s", store.AgentModeVoice, store.AgentModeText), false
	}
	if complaint, ok := agentRegionComplaint(body.Region); !ok {
		return complaint, false
	}
	if complaint, ok := guardrailComplaint(ctx, body.Guardrail); !ok {
		return complaint, false
	}
	if _, ok := resolveHarness(body.Harness); !ok {
		return fmt.Sprintf("there is no harness called %q", *body.Harness), false
	}
	if complaint, ok := dispatchComplaint(body.Dispatch); !ok {
		return complaint, false
	}
	if body.LeftOutConnectors != nil && len(*body.LeftOutConnectors) > 0 && body.Connectors == nil {
		return "left_out_connectors goes with connectors: send connectors too, an empty list if none is bound", false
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
			return fmt.Sprintf("two simulations are called %q", name), false
		}
		named[name] = true
		if simulation.Tags != nil {
			if err := routing.Tags(*simulation.Tags).Validate(); err != nil {
				return fmt.Sprintf("simulation %q: %s", name, err), false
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
