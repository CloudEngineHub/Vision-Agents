//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uptrace/bun"

	simulationpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type SyncSuite struct {
	RouterSuite
	// between runs a test's step in the middle of a sync, before a query of its choosing.
	between *beforeQuery
	// definitionReads counts the reads of a connector's definitions while a test has it count.
	definitionReads *definitionReads
}

// beforeQuery runs a test's step once, just before the first query that holds its marker, as
// another writer's save landing in the middle of a request.
type beforeQuery struct{ step atomic.Pointer[queryStep] }

type queryStep struct {
	marker string
	run    func()
}

func (b *beforeQuery) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if step := b.step.Load(); step != nil && strings.Contains(event.Query, step.marker) && b.step.CompareAndSwap(step, nil) {
		step.run()
	}
	return ctx
}

func (*beforeQuery) AfterQuery(context.Context, *bun.QueryEvent) {}

func TestSyncSuite(t *testing.T) {
	runSuite(t, new(SyncSuite))
}

// SetupSuite seeds the built-in connectors as a router start does, so a directory can bind
// one. Seeding is idempotent, so suites running beside this one see the same rows.
func (s *SyncSuite) SetupSuite() {
	s.speechToSpeech = true
	s.withKnowledgeURLs = true
	s.between = &beforeQuery{}
	s.definitionReads = &definitionReads{}
	s.queryHooks = append(s.queryHooks, s.between, s.definitionReads)
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

// SetupTest gives every test an app of its own, because a sync is named by what the agent
// is called and applying one again is what it means to change it.
func (s *SyncSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SyncSuite) TestSyncingAnAgentStoresItsInstructionsAndSkills() {
	declaration := map[string]any{
		"name": "support", "hash": "v1", "instructions": "Be brief.",
		"skills": []map[string]string{
			{"config_id": "", "name": "refund", "description": "work out a refund", "instructions": "Read the policy."},
		},
	}
	first := s.sync(declaration)
	s.False(first.Unchanged)
	s.Equal("support", first.Config.Name)
	s.Equal("Be brief.", value(first.Config.Instructions))
	s.Equal([]string{"refund"}, value(first.Config.Skills))
	s.Equal("v1", value(first.Config.SyncHash))

	second := s.sync(declaration)
	s.True(second.Unchanged, "the same hash means nothing was written")
	s.Equal(first.Config.Id, second.Config.Id)

	third := s.sync(map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be even briefer.",
	})
	s.False(third.Unchanged)
	s.Equal(first.Config.Id, third.Config.Id)
	s.Equal("Be even briefer.", value(third.Config.Instructions))
}

func (s *SyncSuite) TestSyncingAnAgentStoresWhatItsDeclarationRunsItOn() {
	result := s.sync(map[string]any{
		"name": "analyst", "hash": "v1", "mode": "text",
		"llm": "llm-flow", "tts": "en-low-latency", "voice": "aurora",
		"greeting": map[string]any{"text": "Hello.", "mode": "variation"}, "keyterms": []string{"Vision Agents"}, "sandbox": "daytona",
		"tags": map[string]string{"project": "analyst"},
	})

	s.Equal(AgentModeText, result.Config.Mode)
	s.Equal("llm-flow", value(result.Config.Llm))
	s.Equal("aurora", value(result.Config.Voice))
	s.Require().NotNil(result.Config.Greeting)
	s.Equal("Hello.", result.Config.Greeting.Text)
	s.Equal(GreetingModeVariation, value(result.Config.Greeting.Mode))
	s.Equal([]string{"Vision Agents"}, value(result.Config.Keyterms))
	s.Equal(Daytona, value(result.Config.Sandbox))
	s.Equal("analyst", value(result.Config.Tags)["project"])
}

func (s *SyncSuite) TestSyncingAnAgentStoresWhatItLeavesToDispatch() {
	result := s.sync(map[string]any{
		"name": "stream-product", "hash": "v1", "mode": "text",
		"dispatch": map[string]string{"incoming_call": "enabled", "text": "enabled"},
	})

	s.Equal(Enabled, value(value(result.Config.Dispatch).IncomingCall))
	s.Equal(Enabled, value(value(result.Config.Dispatch).Text))
}

// agent.yaml's chat_channels are stored as the config API stores them, and a later directory
// that says nothing about them leaves them.
func (s *SyncSuite) TestSyncingAnAgentStoresTheChannelTypesItAnswersIn() {
	result := s.sync(map[string]any{"name": "rota", "hash": "v1", "mode": "text",
		"chat_channels": []map[string]string{{"type": "callouts"}, {"type": "shifts"}}})
	s.Equal([]AgentChatChannel{{Type: "callouts"}, {Type: "shifts"}}, value(result.Config.ChatChannels))
	s.Equal(result.Config.ChatChannels, s.configsNamed("rota")[0].ChatChannels)

	again := s.sync(map[string]any{"name": "rota", "hash": "v2", "instructions": "Be brief."})
	s.Equal([]AgentChatChannel{{Type: "callouts"}, {Type: "shifts"}}, value(again.Config.ChatChannels),
		"a directory that says nothing leaves what is stored")

	cleared := s.sync(map[string]any{"name": "rota", "hash": "v3", "chat_channels": []map[string]string{}})
	s.Nil(cleared.Config.ChatChannels)
	s.Nil(s.configsNamed("rota")[0].ChatChannels)
}

// A directory's chat_channels follow the config API's rules: agent channels are answered
// already, and a type is named once. Nothing is stored.
func (s *SyncSuite) TestASyncNamingTheAgentTypeOrATypeTwiceIsRefused() {
	for _, named := range [][]map[string]string{{{"type": "agent"}}, {{"type": "callouts"}, {"type": "callouts"}}} {
		status := s.serverClient.do(http.MethodPost, "/v1/agents/sync",
			map[string]any{"name": "rota", "hash": "v1", "chat_channels": named}, nil)
		s.Equal(http.StatusBadRequest, status, named)
	}
	s.Empty(s.configsNamed("rota"))
}

func (s *SyncSuite) TestSyncingAnAgentStoresItsToolGroups() {
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "tools": []any{
		map[string]any{"name": "booking", "loading": "summary", "tools": []any{"lookup_booking"}},
	}})
	s.Require().NotNil(result.Config.Tools)
	s.Equal(ToolLoadingSummary, value((*result.Config.Tools)[0].Loading))

	again := s.sync(map[string]any{"name": "concierge", "hash": "v2"})
	s.Require().NotNil(again.Config.Tools, "a directory that says nothing leaves what is stored")
	s.Equal([]string{"lookup_booking"}, (*again.Config.Tools)[0].Tools)
}

func (s *SyncSuite) TestSyncingAnAgentStoresTheDefinitionsOfItsToolGroups() {
	device := map[string]any{"name": "device", "tools": []any{"get_location"}, "definitions": []any{
		map[string]any{"name": "get_location", "description": "Where the person is.",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"purpose": map[string]any{"type": "string"}}},
			"approval":   map[string]any{"title": "Share your location?"}},
	}}
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "tools": []any{device}})

	s.Require().NotNil(result.Config.Tools)
	definitions := value((*result.Config.Tools)[0].Definitions)
	s.Require().Len(definitions, 1)
	s.Equal("Where the person is.", definitions[0].Description)
	s.Equal("Share your location?", definitions[0].Approval.Title)
	s.Equal(map[string]any{"type": "object", "properties": map[string]any{"purpose": map[string]any{"type": "string"}}},
		value(definitions[0].Parameters))
}

func (s *SyncSuite) TestSyncingADefinitionOfAFunctionTheGroupDoesNotNameIsRefused() {
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "concierge", "hash": "v1", "tools": []any{map[string]any{"name": "device", "tools": []any{"get_location"},
			"definitions": []any{map[string]any{"name": "send_email", "description": "Sends an email."}}}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"tools.0.definitions.0.name": "must be one of the names in the tools of the group"},
		failure.ExceptionFields)
	s.Empty(s.configsNamed("concierge"))
}

func (s *SyncSuite) TestSyncingAGroupWithoutDefinitionsTakesTheStoredOnesAway() {
	s.sync(map[string]any{"name": "concierge", "hash": "v1", "tools": []any{map[string]any{"name": "device",
		"tools": []any{"get_location"}, "definitions": []any{map[string]any{"name": "get_location", "description": "Where."}}}}})

	again := s.sync(map[string]any{"name": "concierge", "hash": "v2", "tools": []any{
		map[string]any{"name": "device", "tools": []any{"get_location"}}}})

	s.Nil((*again.Config.Tools)[0].Definitions)
}

func (s *SyncSuite) TestSyncingAnEmptyParametersObjectStoresIt() {
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "tools": []any{map[string]any{"name": "device",
		"tools": []any{"get_location"}, "definitions": []any{map[string]any{"name": "get_location", "description": "Where.",
			"parameters": map[string]any{}}}}}})

	definitions := value((*result.Config.Tools)[0].Definitions)
	s.Require().Len(definitions, 1)
	s.Equal(&map[string]any{}, definitions[0].Parameters)
}

func (s *SyncSuite) TestTheSameSyncWritesTheDefinitionsAStoredGroupLacks() {
	declaration := map[string]any{"name": "concierge", "hash": "v1", "tools": []any{
		map[string]any{"name": "device", "tools": []any{"get_location"}, "definitions": []any{
			map[string]any{"name": "get_location", "description": "Where."}}},
		map[string]any{"name": "calendar", "tools": []any{"list_events"}, "definitions": []any{
			map[string]any{"name": "list_events", "description": "The events."}}},
		map[string]any{"name": "plain", "tools": []any{"lookup_booking"}},
	}}
	first := s.sync(declaration)
	s.Require().False(first.Unchanged)
	s.True(s.sync(declaration).Unchanged, "the same sync changes nothing while every definition is stored")

	// Only the second group lost its definitions, as an older router that dropped them leaves it.
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), first.Config.Id)
	s.Require().NoError(err)
	stored.ToolGroups[1].Definitions = nil
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &stored))

	again := s.sync(declaration)

	s.False(again.Unchanged, "a router that dropped the definitions stored the hash all the same")
	read, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), first.Config.Id)
	s.Require().NoError(err)
	s.Require().Len(read.ToolGroups, 3)
	s.Len(read.ToolGroups[0].Definitions, 1)
	s.Len(read.ToolGroups[1].Definitions, 1)
	s.Empty(read.ToolGroups[2].Definitions)
	s.True(s.sync(declaration).Unchanged, "with the definitions back, the same sync changes nothing")
}

func (s *SyncSuite) TestSyncingParametersThatNestTooDeepIsRefused() {
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "concierge", "hash": "v1", "tools": []any{map[string]any{"name": "device", "tools": []any{"get_location"},
			"definitions": []any{map[string]any{"name": "get_location", "description": "Where.",
				"parameters": map[string]any{"a": nested(32, false)}}}}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"tools.0.definitions.0.parameters": "must have 32 levels or fewer"}, failure.ExceptionFields)
	s.Empty(s.configsNamed("concierge"))
}

func (s *SyncSuite) TestSyncingTheToolSettingsOfBeforeGroupsIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "concierge", "hash": "v1", "tools": map[string]any{"progressive": true}})

	s.Equal(http.StatusBadRequest, status)
	s.Empty(s.configsNamed("concierge"))
}

// TestASyncLeavingToolsOutNamesTheStoredToolGroup: a sync that leaves tools out keeps the stored
// groups, so a binding naming one of their tools is refused saying so, as an update's is.
func (s *SyncSuite) TestASyncLeavingToolsOutNamesTheStoredToolGroup() {
	name := "weather-" + s.utils.uuid()
	s.sync(map[string]any{"name": name, "hash": "v1", "tools": weatherGroup})

	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": name, "hash": "v2", "connectors": []map[string]any{workerToolBinding()}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(answered.Message, `grant "weather_lookup" in the tool group "weather" under tools`)
}

func (s *SyncSuite) TestSyncingAnAgentStoresItsScheduling() {
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "scheduling": map[string]any{
		"enabled": true, "max_tasks_per_user": 5, "default_timezone": "Europe/Amsterdam",
	}})
	s.True(value(result.Config.Scheduling.Enabled))
	s.Equal(5, value(result.Config.Scheduling.MaxTasksPerUser))
	s.Equal("Europe/Amsterdam", value(result.Config.Scheduling.DefaultTimezone))

	again := s.sync(map[string]any{"name": "concierge", "hash": "v2"})
	s.True(value(again.Config.Scheduling.Enabled), "a directory that says nothing leaves what is stored")
	s.Equal("Europe/Amsterdam", value(again.Config.Scheduling.DefaultTimezone))
}

func (s *SyncSuite) TestSyncingAnAgentStoresItsCalls() {
	calls := callsExample()
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "calls": calls})

	other := s.sync(map[string]any{"name": "by-put", "hash": "v1"})
	var put AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+other.Config.Id,
		map[string]any{"name": "by-put", "calls": calls}, &put))
	synced, err := json.Marshal(result.Config.Calls)
	s.Require().NoError(err)
	direct, err := json.Marshal(put.Calls)
	s.Require().NoError(err)
	s.JSONEq(string(direct), string(synced))
	s.Contains(string(synced), "+442071234567")

	again := s.sync(map[string]any{"name": "concierge", "hash": "v2"})
	kept, err := json.Marshal(again.Config.Calls)
	s.Require().NoError(err)
	s.JSONEq(string(direct), string(kept), "a directory that says nothing leaves what is stored")

	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "concierge", "hash": "v3", "calls": map[string]any{
			"transfer": map[string]any{"destinations": []any{map[string]any{"name": "A", "number": "12"}}}}})
	s.Equal(http.StatusBadRequest, status)
}

func (s *SyncSuite) TestASyncNamingAnUnknownDefaultTimezoneIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "concierge", "hash": "v1",
			"scheduling": map[string]any{"default_timezone": "Nowhere/Special"}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "scheduling.default_timezone")
}

func (s *SyncSuite) TestSyncingAnAgentStoresHowItsSandboxIsBuilt() {
	result := s.sync(map[string]any{
		"name": "artist", "hash": "v1", "sandbox": "daytona",
		"sandbox_options": map[string]any{"setup": []string{"pip install bpy==5.2.2"}, "timeout_ms": 300000},
	})
	s.Equal([]string{"pip install bpy==5.2.2"}, value(value(result.Config.SandboxOptions).Setup))

	// A directory that stops saying how is not one that wants the build thrown away.
	again := s.sync(map[string]any{"name": "artist", "hash": "v2", "sandbox": "daytona"})
	s.Equal(300000, value(value(again.Config.SandboxOptions).TimeoutMs))
}

func (s *SyncSuite) TestSyncingAVoiceAgentStoresItsSubagent() {
	result := s.sync(map[string]any{
		"name": "support", "hash": "v1", "mode": "voice", "subagent": "llm-flow",
	})

	s.Equal("llm-flow", value(result.Config.Subagent))
}

func (s *SyncSuite) TestASyncGivingATextAgentASubagentIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v1", "mode": "text", "subagent": "llm-flow"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "subagent")
}

func (s *SyncSuite) TestASyncPinningABatchTranscriberIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "stt": "batch/" + batchModel})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "is a batch model for recordings: for a live call")
}

func (s *SyncSuite) TestASyncLeavingAStoredBatchTranscriberAsItWasIsStored() {
	pinned := "batch/" + batchModel
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "support", Mode: store.AgentModeVoice, Models: store.AgentModels{STT: pinned}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))

	result := s.sync(map[string]any{"name": "support", "hash": "v1", "stt": pinned, "instructions": "Be brief."})

	s.Equal(config.ID, result.Config.Id)
	s.Equal("Be brief.", value(result.Config.Instructions))
}

func (s *SyncSuite) TestASyncNamingATranscriberThatDoesNotExistIsRefused() {
	// Sync refuses such a config, because its voice sessions could not hear the caller.
	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *SyncSuite) TestASyncLeavingAStoredTranscriberThatDoesNotExistAsItWasIsStored() {
	config := s.storedVoiceConfig("support", madeUpSTT)

	result := s.sync(map[string]any{"name": "support", "hash": "v1", "stt": madeUpSTT, "instructions": "Be brief."})

	s.Equal(config.ID, result.Config.Id)
	s.Equal("Be brief.", value(result.Config.Instructions))
}

func (s *SyncSuite) TestASyncTurningATextConfigIntoVoiceChecksTheSTTItKept() {
	s.sync(map[string]any{"name": "analyst", "hash": "v1", "mode": "text", "stt": madeUpSTT})

	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v2", "mode": "voice", "stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *SyncSuite) TestASyncNamingAVoiceThatDoesNotExistIsRefused() {
	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *SyncSuite) TestASyncLeavingAStoredVoiceThatDoesNotExistAsItWasIsStored() {
	config := s.storedSpeakingConfig("support", madeUpTTS)

	result := s.sync(map[string]any{"name": "support", "hash": "v1", "stt": "en-low-latency", "tts": madeUpTTS,
		"instructions": "Be brief."})

	s.Equal(config.ID, result.Config.Id)
	s.Equal("Be brief.", value(result.Config.Instructions))
}

func (s *SyncSuite) TestASyncTurningATextConfigIntoVoiceChecksTheTTSItKept() {
	s.sync(map[string]any{"name": "analyst", "hash": "v1", "mode": "text", "tts": madeUpTTS})

	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v2", "mode": "voice", "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *SyncSuite) TestASyncAskingForTooMuchMemoryIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "artist", "hash": "v1", "sandbox": "daytona",
			"sandbox_options": map[string]any{"memory_gb": 1024}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "memory_gb")
}

func (s *SyncSuite) TestASyncAllowingAnIPAddressAsADomainIsRefused() {
	for _, address := range []string{"203.0.113.7", "203.0.113.7:443", "[2001:db8::7]"} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
			map[string]any{"name": "artist", "hash": "v1", "sandbox": "daytona",
				"sandbox_options": map[string]any{"allowed_domains": []string{"api.example.com", address}}})

		s.Equal(http.StatusBadRequest, status, address)
		s.Contains(failure, fmt.Sprintf("sandbox_options.allowed_domains has the incorrect domain %q", address), address)
	}
}

func (s *SyncSuite) TestASyncThatNamesNoModelLeavesTheOneStored() {
	first := s.sync(map[string]any{
		"name": "switchboard", "hash": "v1", "llm": "llm-flow", "sandbox": "daytona",
	})

	// A directory that says nothing about a model should not blank the one the dashboard
	// chose, so only what the declaration named is written.
	second := s.sync(map[string]any{
		"name": "switchboard", "hash": "v2", "instructions": "Be brief.",
	})

	s.Equal(first.Config.Id, second.Config.Id)
	s.Equal("llm-flow", value(second.Config.Llm))
	s.Equal(Daytona, value(second.Config.Sandbox))
}

func (s *SyncSuite) TestASyncNamingASandboxNobodyRunsIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v1", "sandbox": "docker"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "docker")
}

func (s *SyncSuite) TestASyncNamingAModeNobodyRunsIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v1", "mode": "txt"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "text")
}

func (s *SyncSuite) TestASyncedDirectoryListsItsFilesAndForgetsTheOnesTakenOut() {
	synced := s.sync(map[string]any{
		"name": "librarian", "hash": "v1",
		"knowledge": []map[string]string{
			{"source": "pricing.md", "text": "# Pricing\n\nA penny."},
			{"source": "refunds.md", "text": "# Refunds\n\nThirty days."},
		},
	})
	s.Require().NotNil(synced.Config.KnowledgeNamespace)
	s.Len(s.documents(*synced.Config.KnowledgeNamespace), 2)

	s.sync(map[string]any{
		"name": "librarian", "hash": "v2",
		"knowledge": []map[string]string{{"source": "pricing.md", "text": "# Pricing\n\nA penny."}},
	})
	listed := s.documents("librarian")
	s.Require().Len(listed, 1)
	s.Equal("pricing.md", listed[0].Source)

	s.sync(map[string]any{"name": "librarian", "hash": "v3"})
	s.Empty(s.documents("librarian"), "a directory with no knowledge left holds none")
}

func (s *SyncSuite) TestASyncedDirectorysPagesAreReadIntoItsKnowledge() {
	synced := s.sync(map[string]any{
		"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{
			{"url": "https://example.com/pricing", "title": "What a call costs", "refresh_hours": 24},
		},
	})
	s.Require().NotNil(synced.Config.KnowledgeNamespace, "pages alone are still a knowledge base")
	s.Equal("librarian", *synced.Config.KnowledgeNamespace)

	var listed []KnowledgeUrl
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/knowledge/urls?namespace=librarian", nil, &listed))
	s.Require().Len(listed, 1)
	s.Equal("https://example.com/pricing", listed[0].Url)
	s.Equal("What a call costs", value(listed[0].Title))
	s.Equal(24, value(listed[0].RefreshHours))
}

func (s *SyncSuite) TestASyncForgetsThePagesItsDirectoryNoLongerDeclares() {
	kept, dropped := "https://example.com/pricing", "https://example.com/refunds"
	first := s.sync(map[string]any{"name": "librarian", "hash": "v1", "knowledge_urls": []map[string]any{{"url": kept}, {"url": dropped}}})
	// Subscribed outside the sync, in the base the sync owns: still not in the directory.
	added := s.subscribePage("librarian", "https://example.com/added")
	before := s.indexedPages("librarian", 3)

	s.sync(map[string]any{"name": "librarian", "hash": "v2", "knowledge_urls": []map[string]any{{"url": kept}}})

	var removed []string
	for _, entry := range s.auditOf(first.Config.Id) {
		if entry.ResourceType == AuditResourceType(store.AuditKnowledgeURL) && entry.Action == AuditAction(store.AuditDeleted) {
			s.Equal(first.Config.Id, entry.AgentID)
			removed = append(removed, entry.ResourceName)
		}
	}
	s.ElementsMatch([]string{dropped, added.Url}, removed, "each page the sync removed is on the agent's history")

	listed := s.pagesOf("librarian")
	s.Require().Len(listed, 1)
	s.Equal(kept, listed[0].Url)
	s.Equal(before[kept].Id, listed[0].Id, "a page still declared is the same subscription")
	s.Positive(s.pagePassages("librarian", kept))
	s.Zero(s.pagePassages("librarian", dropped), "a page taken out is no longer answered from")
	s.Zero(s.pagePassages("librarian", added.Url))
}

func (s *SyncSuite) TestASyncThatDeclaresNoPagesKeepsTheOnesStored() {
	s.sync(map[string]any{"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}}})
	s.indexedPages("librarian", 1)

	s.sync(map[string]any{"name": "librarian", "hash": "v2", "instructions": "Be brief."})
	s.sync(map[string]any{"name": "librarian", "hash": "v3", "knowledge_urls": []map[string]any{}})

	s.Len(s.pagesOf("librarian"), 1, "left out or empty, the pages stored stay")
	s.Positive(s.pagePassages("librarian", "https://example.com/pricing"))
}

func (s *SyncSuite) TestAPageDeletedSinceTheLastSyncDoesNotRefuseACheckedSync() {
	s.sync(map[string]any{"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}}})
	gone := s.subscribePage("librarian", "https://example.com/gone")
	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/knowledge/urls/"+gone.Id, nil, nil))

	synced := s.sync(map[string]any{"name": "librarian", "hash": "v2", "check_changes": true,
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}}})

	s.False(synced.Unchanged, "a page nobody stores any more is nothing the sync would take away")
}

func (s *SyncSuite) TestAFileDeletedSinceTheLastSyncDoesNotRefuseACheckedSyncThatDropsIt() {
	s.sync(map[string]any{"name": "librarian", "hash": "v1",
		"knowledge": []map[string]string{
			{"source": "pricing.md", "text": "# Pricing\n\nA penny."},
			{"source": "refunds.md", "text": "# Refunds\n\nThirty days."},
		}})
	for _, document := range s.documents("librarian") {
		if document.Source == "refunds.md" {
			s.Require().Equal(http.StatusNoContent,
				s.serverClient.do(http.MethodDelete, "/v1/agents/knowledge/documents/"+document.Id, nil, nil))
		}
	}

	synced := s.sync(map[string]any{"name": "librarian", "hash": "v2", "check_changes": true,
		"knowledge": []map[string]string{{"source": "pricing.md", "text": "# Pricing\n\nA penny."}}})

	s.False(synced.Unchanged, "a file nobody stores any more is nothing the sync would take away")
	listed := s.documents("librarian")
	s.Require().Len(listed, 1)
	s.Equal("pricing.md", listed[0].Source)
}

func (s *SyncSuite) TestAFileAddedToTheBaseOfAnAgentWithNoKnowledgeYetStillRefusesACheckedSync() {
	s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.ingest("support", "added.md", "Somebody's work.")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v2", "check_changes": true, "instructions": "Be brief.",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge added.md, which this directory no longer has")
	s.Len(s.documents("support"), 1, "the file added outside the sync is kept")
}

func (s *SyncSuite) TestAFileAddedToTheBaseOfAnAgentPointedAtAnotherBaseStillRefusesACheckedSync() {
	first := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.ingest("docs", "manual.md", "A manual.")
	s.patch(first.Config.Id, map[string]any{"knowledge_namespace": "docs"})
	s.ingest("support", "added.md", "Somebody's work.")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v2", "check_changes": true, "instructions": "Be brief.",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge added.md, which this directory no longer has")
	s.Len(s.documents("support"), 1, "the file added outside the sync is kept")
}

func (s *SyncSuite) TestASyncLeavesThePagesOfAnotherKnowledgeBaseAlone() {
	other := s.subscribePage("docs", "https://example.com/elsewhere")
	s.indexedPages("docs", 1)

	s.sync(map[string]any{"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}}})

	listed := s.pagesOf("docs")
	s.Require().Len(listed, 1)
	s.Equal(other.Id, listed[0].Id)
	s.Positive(s.pagePassages("docs", other.Url))
}

func (s *SyncSuite) TestAPageAddedSinceTheLastSyncRefusesACheckedSyncThatWouldRemoveIt() {
	s.sync(map[string]any{"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}}})
	s.subscribePage("librarian", "https://example.com/added")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "librarian", "hash": "v2", "check_changes": true,
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge url https://example.com/added, which this directory no longer has")
	s.Len(s.pagesOf("librarian"), 2)
}

func (s *SyncSuite) TestASyncWhosePageCannotBeStoredIsAnInternalError() {
	s.failQueries("knowledge_urls")

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "https://example.com/pricing"}},
	})

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "store:")
	s.NotContains(string(body), "deadline")
}

// The hash was stored with the config, before the skills: a sync whose skills then failed was
// found unchanged when sent again, and its skills were never written.
func (s *SyncSuite) TestASyncWhoseSkillsFailedOnceWritesThemWhenSentAgain() {
	declaration := map[string]any{"name": "support", "hash": "v1", "skills": []map[string]string{
		{"config_id": "", "name": "refund", "description": "work out a refund", "instructions": "Read the policy."},
	}}
	s.failQueries(`INSERT INTO "skills"`)
	status, _ := s.serverClient.call(http.MethodPost, "/v1/agents/sync", declaration)
	s.Require().Equal(http.StatusInternalServerError, status)
	s.failing.value.Store(nil)

	again := s.sync(declaration)

	s.False(again.Unchanged, "the first sync did not finish, so this one has work to do")
	s.Equal("Read the policy.", s.skillNamed(again.Config.Id, "refund").Instructions)
	s.Equal("v1", value(again.Config.SyncHash))
}

// A sync wrote every setting from the copy of the config it read, which can come from the
// cache, so a model saved since that the directory does not declare went back to what the copy
// held. The update below goes past the store, as a save the cache has not heard of yet.
func (s *SyncSuite) TestASyncKeepsAModelSavedSinceItReadTheConfigThatItsDirectoryDoesNotDeclare() {
	declaration := map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief.", "llm": "llm-flow"}
	synced := s.sync(declaration)
	s.Require().True(s.sync(declaration).Unchanged, "read, and so cached, by name")
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set("llm = ?", "llm-thinking").Set("updated_at = now()").
		Where("id = ?", synced.Config.Id).Exec(context.Background())
	s.Require().NoError(err)

	result := s.sync(map[string]any{"name": "support", "hash": "v2", "instructions": "Be briefer."})

	s.Equal("Be briefer.", value(result.Config.Instructions))
	s.Equal("llm-thinking", value(result.Config.Llm), "the directory says nothing of the model")
}

// A sync whose copy of the config, read through the cache, missed a dashboard save kept the
// dashboard's wording of a setting its directory declares, and still wrote its hash: every later
// sync of the directory found nothing changed. The save goes past the store, as one the cache has
// not heard of yet.
func (s *SyncSuite) TestASyncWritesWhatItsDirectoryDeclaresOverASaveItsCachedCopyMissed() {
	declaration := map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."}
	synced := s.sync(declaration)
	s.Require().True(s.sync(declaration).Unchanged, "read, and so cached, by name")
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set("instructions = ?", "Dashboard wording.").Set("sync_hash = ''").Set("updated_at = now()").
		Where("id = ?", synced.Config.Id).Exec(context.Background())
	s.Require().NoError(err)

	result := s.sync(map[string]any{"name": "support", "hash": "v2", "instructions": "Be brief."})

	s.Equal("Be brief.", value(result.Config.Instructions))
	s.Equal("v2", value(result.Config.SyncHash))
	s.Equal("Be brief.", value(s.configsNamed("support")[0].Instructions))
}

// The hash said the config held the directory although a save landed between the sync's write
// of the config and of its hash, so every later sync of the directory found nothing changed and
// never wrote it again. The save goes past the store, as one the cache has not heard of yet.
func (s *SyncSuite) TestASyncLeavesItsHashOffAConfigSavedWhileItWroteItsSkills() {
	declaration := map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief.",
		"skills": []map[string]string{
			{"config_id": "", "name": "refund", "description": "work out a refund", "instructions": "Read the policy."},
		}}
	saved := make(chan error, 1)
	s.between.step.Store(&queryStep{marker: `INSERT INTO "skills"`, run: func() {
		_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
			Set("instructions = ?", "Dashboard wording.").Set("sync_hash = ''").Set("updated_at = now()").
			Where("customer_id = ?", s.customerID()).Where("name = ?", "support").Exec(context.Background())
		saved <- err
	}})
	s.T().Cleanup(func() { s.between.step.Store(nil) })

	s.sync(declaration)
	s.Require().Len(saved, 1, "the save landed in the middle of the sync")
	s.Require().NoError(<-saved)
	s.Empty(value(s.configsNamed("support")[0].SyncHash), "the config no longer holds the directory")

	again := s.sync(declaration)

	s.False(again.Unchanged)
	s.Equal("Be brief.", value(again.Config.Instructions))
}

func (s *SyncSuite) TestASyncDeclaringAPageThatIsNotAFetchablePageIsRefusedInItsWords() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": "mailto:sales@example.com"}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the url "mailto:sales@example.com" must start with http:// or https://`)
}

func (s *SyncSuite) TestASyncDeclaringAPageWithAUrlLongerThan2048CharactersIsRefused() {
	page := "https://example.com/"
	page += strings.Repeat("a", 2049-len(page))
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "librarian", "hash": "v1",
		"knowledge_urls": []map[string]any{{"url": page}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected length <= 2048")
	s.Empty(s.configsNamed("librarian"))
}

func (s *SyncSuite) TestASyncedDirectorysSimulationsAreFoundByNameAndForgottenWhenTakenOut() {
	first := s.sync(map[string]any{
		"name": "deli", "hash": "v1",
		"simulations": []map[string]any{
			{"name": "change of order", "scenario": "Swap the club for a wrap.", "assertion": "One wrap.", "variations": 3},
			{"name": "off the menu", "scenario": "Ask for a milkshake.", "assertion": "No milkshake."},
		},
	})
	stored := s.simulations(first.Config.Id)
	s.Require().Len(stored, 2)
	changed := stored["change of order"]
	s.Equal(3, changed.Variations)
	s.Equal(simulationpayload.SimulationModeText, changed.Mode)

	s.sync(map[string]any{
		"name": "deli", "hash": "v2",
		"simulations": []map[string]any{
			{"name": "change of order", "scenario": "Swap the club for a wrap.", "assertion": "One wrap, no fries.", "mode": "audio"},
		},
	})
	stored = s.simulations(first.Config.Id)
	s.Require().Len(stored, 1, "a simulation no longer declared is deleted")
	s.Equal(changed.Id, stored["change of order"].Id, "found by name, so its runs stay attached")
	s.Equal("One wrap, no fries.", stored["change of order"].Assertion)
	s.Equal(simulationpayload.SimulationModeAudio, stored["change of order"].Mode)

	s.sync(map[string]any{"name": "deli", "hash": "v3"})
	s.Len(s.simulations(first.Config.Id), 1, "a directory with no simulations/ leaves them alone")

	s.sync(map[string]any{"name": "deli", "hash": "v4", "simulations": []map[string]any{}})
	s.Empty(s.simulations(first.Config.Id), "an empty simulations/ holds none")
}

func (s *SyncSuite) TestASyncDeclaringTwoSimulationsWithOneNameIsRefused() {
	simulation := map[string]any{"name": "order", "scenario": "Order lunch.", "assertion": "Ordered."}
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "deli", "hash": "v1", "simulations": []map[string]any{simulation, simulation},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "order")
	s.Empty(s.configsNamed("deli"), "nothing is written when a simulation is refused")
}

func (s *SyncSuite) TestASyncDeclaringASimulationWithTooManyVariationsIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "deli", "hash": "v1",
		"simulations": []map[string]any{
			{"name": "order", "scenario": "Order lunch.", "assertion": "Ordered.", "variations": 11},
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "variations")
	s.Empty(s.configsNamed("deli"))
}

func (s *SyncSuite) TestOnlyTheAppsOwnBackendMaySyncAnAgent() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/sync",
			map[string]any{"name": "agent-" + s.utils.uuid(), "hash": "v1"}, nil)
	})
}

func (s *SyncSuite) TestASyncRecordsThePointTheDirectoryAndTheAgentAgreed() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})

	changes := s.changes(result.Config.Id)
	s.Empty(changes.Items, "nothing has been changed since the sync")
	s.Require().NotNil(changes.SyncedAt)
	s.False(changes.SyncedAt.IsZero())
}

func (s *SyncSuite) TestTheChangesSinceTheLastSyncAreWhatTheDashboardDid() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"instructions": "Be warm."})

	changes := s.changes(result.Config.Id)

	s.Require().Len(changes.Items, 1)
	s.Equal(AuditSource("dashboard"), changes.Items[0].Source)
	s.Equal("Ada Lovelace", changes.Items[0].ActorName)
	s.Require().NotNil(changes.LastChange)
	s.Equal(changes.Items[0].ID, *changes.LastChange)
}

func (s *SyncSuite) TestASyncAskedToCheckIsRefusedWhenTheSameSettingWasChangedSince() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"instructions": "Be warm."})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be brisk.", "check_changes": true,
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "instructions")
	s.Equal("Be warm.", value(s.configsNamed("support")[0].Instructions),
		"a refused sync writes nothing")
}

func (s *SyncSuite) TestASyncAskedToCheckIsNotRefusedForASettingItsDirectoryDoesNotDeclare() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"llm": "llm-fast"})

	second := s.sync(map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be brisk.", "check_changes": true,
	})

	s.Equal("Be brisk.", value(second.Config.Instructions))
	s.Equal("llm-fast", value(second.Config.Llm),
		"a model the directory says nothing about was never at risk")
}

func (s *SyncSuite) TestASyncIsNotRefusedWhenItsDirectoryAlreadyHoldsTheChange() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"instructions": "Be warm."})

	// What a client does after writing the change into its own files: the directory now
	// says what the dashboard says, so there is nothing left to write over.
	second := s.sync(map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be warm.", "check_changes": true,
	})

	s.Equal("Be warm.", value(second.Config.Instructions))
}

func (s *SyncSuite) TestASyncGoesAheadOnceTheChangeItWouldWriteOverIsAcknowledged() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"instructions": "Be warm."})
	changes := s.changes(result.Config.Id)
	s.Require().NotNil(changes.LastChange)

	second := s.sync(map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be brisk.",
		"check_changes": true, "base_change": *changes.LastChange,
	})

	s.Equal("Be brisk.", value(second.Config.Instructions))
	s.Empty(s.changes(result.Config.Id).Items, "the sync is the newest thing on record again")
}

func (s *SyncSuite) TestASyncThatDoesNotAskToBeCheckedWritesOverTheChange() {
	result := s.sync(map[string]any{"name": "support", "hash": "v1", "instructions": "Be brief."})
	s.patch(result.Config.Id, map[string]any{"instructions": "Be warm."})

	second := s.sync(map[string]any{
		"name": "support", "hash": "v2", "instructions": "Be brisk.",
	})

	s.Equal("Be brisk.", value(second.Config.Instructions),
		"a process syncing on startup is what the default is for")
}

func (s *SyncSuite) TestADocumentChangedSinceTheLastSyncRefusesASyncThatWouldRewriteIt() {
	s.sync(map[string]any{"name": "support", "hash": "v1",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})
	s.ingest("support", "faq.md", "Open at eight.")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v2", "check_changes": true,
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge faq.md")
}

// The step that has to terminate: a client told what changed writes it into its own files
// and syncs again, and the sync that now says what the dashboard says goes through.
func (s *SyncSuite) TestASyncIsNotRefusedWhenItsDirectoryAlreadyHoldsTheChangedDocument() {
	s.sync(map[string]any{"name": "support", "hash": "v1",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})
	s.ingest("support", "faq.md", "Open at eight.")

	second := s.sync(map[string]any{
		"name": "support", "hash": "v2", "check_changes": true,
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at eight."}},
	})

	s.False(second.Unchanged)
	s.Empty(s.changes(second.Config.Id).Items, "the sync is the newest thing on record again")
}

func (s *SyncSuite) TestResyncingAnUnchangedDocumentRecordsNoChange() {
	first := s.sync(map[string]any{"name": "support", "hash": "v1",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})
	s.patch(first.Config.Id, map[string]any{"instructions": "Be warm."})

	// A second sync of the same documents under a directory that moved elsewhere.
	second := s.sync(map[string]any{"name": "support", "hash": "v2", "instructions": "Be warm.",
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})

	for _, entry := range s.auditOf(second.Config.Id) {
		s.NotEqual(AuditResourceType("knowledge"), entry.ResourceType,
			"nobody rewrote the document, so nothing was changed about it")
	}
}

// Editing a config clears its sync_hash, so the next sync of the directory runs. Editing
// what hangs off it -- a document, a page, a skill -- does not, and an untouched directory
// then carries the hash the agent still has. The person at that directory is told anyway:
// theirs is the copy that has gone stale, and the hash is no longer evidence of agreement.
func (s *SyncSuite) TestASyncOfAnUnchangedDirectoryIsStillRefusedOverADocumentChangedSince() {
	declaration := map[string]any{"name": "support", "hash": "v1", "check_changes": true,
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}}
	s.sync(declaration)
	s.ingest("support", "faq.md", "Open at eight.")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", declaration)

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge faq.md")
}

func (s *SyncSuite) TestAnAcknowledgedSyncOfAnUnchangedDirectoryWritesItsDocumentBack() {
	declaration := map[string]any{"name": "support", "hash": "v1", "check_changes": true,
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}}
	result := s.sync(declaration)
	s.ingest("support", "faq.md", "Open at eight.")
	changes := s.changes(result.Config.Id)
	s.Require().NotNil(changes.LastChange)

	declaration["base_change"] = *changes.LastChange
	second := s.sync(declaration)

	s.False(second.Unchanged, "the directory had something left to write, untouched as it is")
	s.Equal("Open at nine.", s.documentText(result.Config.Id, "faq.md"))
}

func (s *SyncSuite) TestASyncOfAnUnchangedDirectoryNobodyElseTouchedWritesNothing() {
	declaration := map[string]any{
		"name": "support", "hash": "v1", "instructions": "Be brief.", "check_changes": true,
	}
	s.sync(declaration)

	s.True(s.sync(declaration).Unchanged)
}

func (s *SyncSuite) TestASkillChangedSinceTheLastSyncRefusesASyncThatWouldRewriteIt() {
	declaration := map[string]any{"name": "support", "hash": "v1", "skills": []map[string]string{
		{"config_id": "", "name": "refund", "description": "work out a refund",
			"instructions": "Read the policy."},
	}}
	result := s.sync(declaration)
	skill := s.skillNamed(result.Config.Id, "refund")
	s.Require().Equal(http.StatusOK, s.dashboard().do(http.MethodPut, "/v1/agents/skills/"+skill.Id,
		map[string]any{"config_id": result.Config.Id, "name": "refund",
			"description": "work out a refund", "instructions": "Read the new policy."}, nil))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v2", "check_changes": true,
		"skills": []map[string]string{
			{"config_id": "", "name": "refund", "description": "work out a refund",
				"instructions": "Read the policy."},
		},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "skill refund")
}

// changes are the edits made to an agent since its directory was last synced.
func (s *SyncSuite) changes(configID string) AgentChanges {
	var answered AgentChanges
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+configID+"/changes", nil, &answered))
	return answered
}

// patch is somebody changing a setting in the dashboard.
func (s *SyncSuite) patch(configID string, body map[string]any) {
	s.Require().Equal(http.StatusOK,
		s.dashboard().do(http.MethodPatch, "/v1/agents/configs/"+configID, body, nil))
}

// ingest is somebody rewriting a knowledge document in the dashboard.
func (s *SyncSuite) ingest(namespace, source, text string) {
	s.Require().Equal(http.StatusOK, s.dashboard().do(http.MethodPost, "/v1/agents/knowledge",
		map[string]any{"namespace": namespace,
			"documents": []map[string]string{{"source": source, "text": text}}}, nil))
}

// documentText is what one of an agent's knowledge documents now says.
func (s *SyncSuite) documentText(configID, source string) string {
	namespace := value(s.configsNamed("support")[0].KnowledgeNamespace)
	s.Require().NotEmpty(namespace, "agent "+configID+" has no knowledge base")
	for _, listed := range s.documents(namespace) {
		if listed.Source != source {
			continue
		}
		var document IndexedKnowledgeDocument
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
			"/v1/agents/knowledge/documents/"+listed.Id, nil, &document))
		return value(document.Text)
	}
	s.Require().Fail("no document called " + source)
	return ""
}

// auditOf is everything on one agent's record, newest first.
func (s *SyncSuite) auditOf(configID string) []AuditEntry {
	var answered AuditPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/audit/query",
		map[string]any{"filter": map[string]any{"agent_id": configID}}, &answered))
	return answered.Items
}

// dashboard is the backend saying it is the dashboard, with the operator who clicked save.
func (s *SyncSuite) dashboard() *testClient {
	return s.serverClient.from("dashboard", "volt-7", "Ada Lovelace")
}

// skillNamed is one of a config's skills.
func (s *SyncSuite) skillNamed(configID, name string) Skill {
	var listed []Skill
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/skills?config_id="+configID, nil, &listed))
	for _, skill := range listed {
		if skill.Name == name {
			return skill
		}
	}
	s.Require().Fail("no skill called " + name)
	return Skill{}
}

// sync applies a directory's declaration.
func (s *SyncSuite) TestSyncingAGuardrailWebhookOnAPrivateAddressIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v1", "guardrail": webhookGuardrail("https://10.1.2.3/check"),
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "the url of the guardrail must be a public https URL")

	public := webhookGuardrail("https://8.8.8.8/check") // public, Google DNS
	s.Equal(public, value(s.sync(map[string]any{"name": "support", "hash": "v2", "guardrail": public}).Config.Guardrail))
}

func (s *SyncSuite) sync(declaration map[string]any) SyncAgentResult {
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodPost, "/v1/agents/sync", declaration, &result))
	return result
}

// simulations are the app's simulations of one config, by name.
func (s *SyncSuite) simulations(configID string) map[string]simulationpayload.Simulation {
	var listed []simulationpayload.Simulation
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/simulations", nil, &listed))
	named := map[string]simulationpayload.Simulation{}
	for _, simulation := range listed {
		if simulation.ConfigId == configID {
			named[simulation.Name] = simulation
		}
	}
	return named
}

// configsNamed lists the app's configs called name.
func (s *RouterSuite) configsNamed(name string) []AgentConfig {
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs?name="+name, nil, &listed))
	return listed
}

// pagesOf lists the pages one of the app's knowledge bases is kept filled from.
func (s *SyncSuite) pagesOf(namespace string) []KnowledgeUrl {
	var listed []KnowledgeUrl
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/knowledge/urls?namespace="+namespace, nil, &listed))
	return listed
}

// subscribePage subscribes a knowledge base to a page through the API, as the dashboard does.
func (s *SyncSuite) subscribePage(namespace, url string) KnowledgeUrl {
	var created KnowledgeUrl
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/knowledge/urls",
		map[string]any{"namespace": namespace, "url": url}, &created))
	return created
}

// indexedPages waits for n pages of the base to have been read, and returns them by url.
func (s *SyncSuite) indexedPages(namespace string, n int) map[string]KnowledgeUrl {
	byURL := map[string]KnowledgeUrl{}
	s.Require().Eventually(func() bool {
		clear(byURL)
		for _, page := range s.pagesOf(namespace) {
			if page.State == KnowledgeUrlStateIndexed && s.pagePassages(namespace, page.Url) > 0 {
				byURL[page.Url] = page
			}
		}
		return len(byURL) == n
	}, settleFor, 10*time.Millisecond, "the pages were never read")
	return byURL
}

// pagePassages is how many passages the page reader holds for url in the base.
func (s *SyncSuite) pagePassages(namespace, url string) int {
	s.pageKnowledge.mu.Lock()
	defer s.pageKnowledge.mu.Unlock()
	count := 0
	for _, passage := range s.pageKnowledge.passages[knowledge.Scoped(s.customerID(), namespace)] {
		if passage.Source == url || strings.HasPrefix(passage.Source, url+" > ") {
			count++
		}
	}
	return count
}

// documents lists what one of the app's knowledge bases holds.
func (s *SyncSuite) documents(namespace string) []IndexedKnowledgeDocument {
	var listed []IndexedKnowledgeDocument
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/knowledge/documents?namespace="+namespace, nil, &listed))
	return listed
}

func (s *SyncSuite) TestASyncReplacesTheBindingsStored() {
	s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("inbox")}})

	second := s.sync(map[string]any{"name": "support", "hash": "v2", "connectors": []map[string]any{sessionSlack("crm")}})

	bindings := value(second.Config.Connectors)
	s.Require().Len(bindings, 1)
	s.Equal("crm", bindings[0].Name)
	s.Equal(second.Config.Connectors, s.configsNamed("support")[0].Connectors)
}

func (s *SyncSuite) TestASyncThatDeclaresNoBindingsLeavesTheOnesStored() {
	first := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("inbox")}})

	second := s.sync(map[string]any{"name": "support", "hash": "v2", "instructions": "Be brief."})

	s.Equal(first.Config.Connectors, second.Config.Connectors)
}

func (s *SyncSuite) TestASyncWithNoBindingsClearsThem() {
	s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("inbox")}})

	second := s.sync(map[string]any{"name": "support", "hash": "v2", "connectors": []map[string]any{}})

	s.Nil(second.Config.Connectors)
	s.Nil(s.configsNamed("support")[0].Connectors)
}

func (s *SyncSuite) TestASyncBindingAConnectorThatDoesNotExistIsRefusedAndStoresNothing() {
	binding := sessionSlack("crm")
	binding["connector_id"] = "custom_nothing_here"

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "custom_nothing_here")
	s.Empty(s.configsNamed("support"))
}

func (s *SyncSuite) TestASyncGrantingAToolItsConnectorLeavesOutIsRefusedAndStoresNothing() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v1", "connectors": []map[string]any{sessionMetabase("execute_sql")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, leftOutSQL)
	s.Empty(s.configsNamed("support"))
}

func (s *SyncSuite) TestASyncWithAnAliasHoldingTheToolSeparatorIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionSlack("team__inbox")}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "__")
	s.Empty(s.configsNamed("support"))
}

func (s *SyncSuite) TestASyncAnswersToolPatterns() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"*"}
	binding["require_approval"] = []string{"*"}

	synced := s.sync(map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{binding}})

	s.Equal([]string{"*"}, value(value(synced.Config.Connectors)[0].ToolPatterns))
	s.Empty(value(synced.Config.Connectors)[0].Tools)
	s.Equal([]string{"*"}, value(value(s.configsNamed("support")[0].Connectors)[0].ToolPatterns))
}

// pdfSkill is a skill synced from a folder that brings a reference and a script.
func pdfSkill() []map[string]any {
	return []map[string]any{{
		"config_id": "", "name": "pdf", "description": "fill PDF forms", "instructions": "Fill the form.",
		"files": map[string]string{"reference/forms.md": "# Forms", "scripts/fill.py": "print('filled')"},
	}}
}

func (s *SyncSuite) TestASkillThatRunsScriptsIsRefusedForAnAgentWithoutASandbox() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "forms", "hash": "v1", "skills": pdfSkill(),
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `skill "pdf" runs the scripts "scripts/fill.py": set sandbox to "daytona" in the agent config`)
	s.Empty(s.configsNamed("forms"), "nothing is written when a skill cannot run")
}

func (s *SyncSuite) TestASkillThatRunsScriptsSyncsForAnAgentWithASandbox() {
	result := s.sync(map[string]any{
		"name": "forms", "hash": "v1", "sandbox": "daytona", "skills": pdfSkill(),
	})

	skill := s.skillNamed(result.Config.Id, "pdf")
	s.Equal([]string{"reference/forms.md", "scripts/fill.py"}, value(skill.FilePaths))
}

func (s *SyncSuite) TestASandboxStoredBeforeStillCountsForASkillsScripts() {
	s.sync(map[string]any{"name": "forms", "hash": "v1", "sandbox": "daytona"})

	result := s.sync(map[string]any{"name": "forms", "hash": "v2", "skills": pdfSkill()})

	s.Equal([]string{"pdf"}, value(result.Config.Skills))
}

func (s *SyncSuite) TestASkillWithOnlyReferencesNeedsNoSandbox() {
	result := s.sync(map[string]any{
		"name": "forms", "hash": "v1",
		"skills": []map[string]any{{
			"config_id": "", "name": "pdf", "description": "fill PDF forms", "instructions": "Fill the form.",
			"files": map[string]string{"reference/forms.md": "# Forms"},
		}},
	})

	s.Equal([]string{"reference/forms.md"}, value(s.skillNamed(result.Config.Id, "pdf").FilePaths))
}

func (s *SyncSuite) TestASkillWithOnlyReferencesMayHaveLongFileNames() {
	long, deep := strings.Repeat("返", 86)+".md", strings.Repeat("reference/", 104)+"a.md"
	s.Require().Len(deep, 1044)
	result := s.sync(map[string]any{
		"name": "forms", "hash": "v1",
		"skills": []map[string]any{{
			"config_id": "", "name": "pdf", "description": "fill PDF forms", "instructions": "Fill the form.",
			"files": map[string]string{long: "# Forms", deep: "# Forms"},
		}},
	})

	s.ElementsMatch([]string{long, deep}, value(s.skillNamed(result.Config.Id, "pdf").FilePaths))
}

func (s *SyncSuite) TestASkillFileOutsideItsFolderIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "forms", "hash": "v1", "sandbox": "daytona",
		"skills": []map[string]any{{
			"config_id": "", "name": "pdf", "description": "fill PDF forms", "instructions": "Fill the form.",
			"files": map[string]string{"../secrets.py": "print('x')"},
		}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "is not in the folder of the skill")
}

func (s *SyncSuite) TestASyncRefusedForASkillLeavesItsConfigAsItWas() {
	kept := s.sync(map[string]any{"name": "forms", "hash": "v1", "sandbox": "daytona", "instructions": "Be kind.", "skills": pdfSkill()})
	refused := func(change func(skill map[string]any)) {
		extra := map[string]any{"config_id": "", "name": "extra", "description": "d", "instructions": "i"}
		change(extra)
		for _, name := range []string{"forms", "fresh"} {
			status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
				"name": name, "hash": "v2", "sandbox": "daytona", "instructions": "Be brief.", "skills": append(pdfSkill(), extra)})
			s.Equal(http.StatusBadRequest, status)
		}
	}
	refused(func(skill map[string]any) { skill["files"] = map[string]string{"../a.py": "x"} })
	refused(func(skill map[string]any) { skill["instructions"] = " " })
	refused(func(skill map[string]any) { skill["name"] = "a/b" })

	config := s.configsNamed("forms")[0]
	s.Equal("Be kind.", value(config.Instructions))
	s.Equal([]string{"pdf"}, value(config.Skills))
	s.Equal(value(kept.Config.SyncHash), value(config.SyncHash))
	s.Equal("v1", value(config.SyncHash))
	var skills []Skill
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/skills?config_id="+config.Id, nil, &skills))
	s.Len(skills, 1)
	s.Empty(s.configsNamed("fresh"))
}

func (s *SyncSuite) TestASkillWithScriptsCannotBeAddedToAnAgentWithoutASandbox() {
	result := s.sync(map[string]any{"name": "forms", "hash": "v1"})

	status, failure := s.dashboard().failure(http.MethodPost, "/v1/agents/skills", map[string]any{
		"config_id": result.Config.Id, "name": "pdf", "description": "fill PDF forms",
		"instructions": "Fill the form.", "files": map[string]string{"scripts/fill.py": "print('filled')"},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `skill "pdf" runs the scripts "scripts/fill.py": set sandbox to "daytona" in the agent config`)
}

func (s *SyncSuite) TestASessionFromAnAgentWhoseSkillRunsScriptsWithoutASandboxDoesNotStart() {
	// Every write refuses this, so it is put straight into the store, as a config older
	// than the check or edited by hand would be.
	result := s.sync(map[string]any{
		"name": "forms", "hash": "v1", "mode": "text", "llm": "en-low-latency",
		"sandbox": "daytona", "skills": pdfSkill(),
	})
	config, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), result.Config.Id)
	s.Require().NoError(err)
	config.Sandbox.Provider = ""
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &config))

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{ConfigId: &config.ID})

	s.NotEqual(http.StatusCreated, status)
	s.Contains(string(payload), `skill \"pdf\" runs the scripts \"scripts/fill.py\": set sandbox to \"daytona\" in the agent config`)
}

func (s *SyncSuite) TestASyncedGitHubSandboxBindingIsStored() {
	result := s.sync(map[string]any{"name": "builder", "hash": "v1", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true)}})

	s.Require().Len(value(result.Config.Connectors), 1)
	s.True(value(result.Config.Connectors)[0].Sandbox)
	s.True(value(s.configsNamed("builder")[0].Connectors)[0].Sandbox)
}

func (s *SyncSuite) TestASyncedSandboxBindingToAConnectorWithoutASandboxBlockIsRefusedAndStoresNothing() {
	slack := sessionSlack("inbox")
	slack["sandbox"] = true

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "builder", "hash": "v1", "sandbox": "daytona", "connectors": []map[string]any{slack},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector "slack" of the connector binding "inbox" has no sandbox access`)
	s.Empty(s.configsNamed("builder"))
}

// A sync stores a config as a save does, so it too refuses the sensitive connector beside an outbound tool.
func (s *SyncSuite) TestASyncedSensitiveConnectorBesideANetworkedSandboxIsRefusedAndStoresNothing() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "athena", "hash": "v1", "connectors": []map[string]any{sessionInternal("customers")},
		"sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, `+
		`and the sandbox's network access can send data out`)
	s.Empty(s.configsNamed("athena"))
}

// A sync that leaves connectors out keeps the stored bindings. A sandbox binding to a connector the
// app cannot see is kept too, and the sync is stored.
func (s *SyncSuite) TestASyncKeepingASandboxBindingToAConnectorTheAppNoLongerSeesIsStored() {
	s.useInternalApp()
	binding := sandboxBindingTo(s.sandboxedInternalConnector())
	s.sync(map[string]any{"name": "builder", "hash": "v1", "sandbox": "daytona", "connectors": []map[string]any{binding}})
	stored := s.configsNamed("builder")[0].Connectors
	s.dropInternalConnectors()

	s.sync(map[string]any{"name": "builder", "hash": "v2", "sandbox": "daytona", "instructions": "Be brief."})

	synced := s.configsNamed("builder")[0]
	s.Equal("v2", value(synced.SyncHash))
	s.Equal(stored, synced.Connectors)
}

// A sync that sends a sandbox binding to a connector the app cannot see is refused with the 400 of
// a connector nobody defined, and nothing is stored.
func (s *SyncSuite) TestASyncSendingASandboxBindingToAConnectorTheAppNoLongerSeesIsRefusedAndStoresNothing() {
	s.useInternalApp()
	connector := s.sandboxedInternalConnector()
	s.sync(map[string]any{"name": "builder", "hash": "v1", "sandbox": "daytona"})
	s.dropInternalConnectors()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "builder", "hash": "v2", "sandbox": "daytona", "connectors": []map[string]any{sandboxBindingTo(connector)},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownBindingConnector(connector), failure)
	s.Equal("v1", value(s.configsNamed("builder")[0].SyncHash))
}

func (s *SyncSuite) TestASyncedSandboxBindingWithoutASandboxIsRefusedAndStoresNothing() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "builder", "hash": "v1", "connectors": []map[string]any{sessionGitHub("code", true)},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the agent config has no sandbox for the connector binding "code"`)
	s.Empty(s.configsNamed("builder"))
}

func (s *SyncSuite) TestTwoSyncedSandboxBindingsGivingTheSandboxOneEnvVarAreRefusedAndStoreNothing() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "builder", "hash": "v1", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true), sessionGitHub("docs", true)},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector bindings "code" and "docs" both give the sandbox the variable`)
	s.Empty(s.configsNamed("builder"))
}

func (s *SyncSuite) TestSyncingAnAgentStoresHowLongEachGroupKeepsToolOutput() {
	result := s.sync(map[string]any{"name": "concierge", "hash": "v1", "tools": []any{
		map[string]any{"name": "cards", "output_retention": "30d", "tools": []any{"charge_card"}},
	}})
	s.Require().NotNil(result.Config.Tools)
	s.Equal("30d", value((*result.Config.Tools)[0].OutputRetention))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "concierge", "hash": "v3", "tools": []any{
			map[string]any{"name": "cards", "output_retention": "3651d", "tools": []any{"charge_card"}},
		},
	})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "tools[0].output_retention")
}

func (s *SyncSuite) TestSyncingANewVoiceAgentDefaultsToSTSFast() {
	result := s.sync(map[string]any{"name": "live-sync", "hash": "v1", "instructions": "Be brief."})
	s.Equal(stsDefaultTarget, value(result.Config.Sts))
}

func (s *SyncSuite) TestSyncingAnExistingCascadedAgentKeepsItCascaded() {
	created := s.sync(map[string]any{"name": "legacy-cascade", "hash": "v1", "sts": "", "instructions": "Be brief."})
	s.Nil(created.Config.Sts)

	updated := s.sync(map[string]any{"name": "legacy-cascade", "hash": "v2", "instructions": "Be briefer."})
	s.Nil(updated.Config.Sts, "updating an existing cascaded config without naming sts must keep it cascaded")
}

func (s *SyncSuite) TestSyncingANewVoiceAgentWithEmptySTSOrCascadeSettingsStaysCascaded() {
	explicit := s.sync(map[string]any{"name": "sync-cascade", "hash": "v1", "sts": ""})
	s.Nil(explicit.Config.Sts)

	withSTT := s.sync(map[string]any{"name": "sync-stt", "hash": "v1", "stt": "stub/stub-model"})
	s.Nil(withSTT.Config.Sts)

	withGuardrail := s.sync(map[string]any{
		"name": "sync-guardrail", "hash": "v1", "guardrail": webhookGuardrail("https://example.com/check"),
	})
	s.Nil(withGuardrail.Config.Sts)

	text := s.sync(map[string]any{"name": "sync-text", "hash": "v1", "mode": "text"})
	s.Nil(text.Config.Sts)
}

// ProxiedSyncSuite syncs behind Stream's proxy, whose token names the organization and the app.
type ProxiedSyncSuite struct {
	RouterSuite
}

func TestProxiedSyncSuite(t *testing.T) {
	proxied := new(ProxiedSyncSuite)
	proxied.proxied = true
	runSuite(t, proxied)
}

func (s *ProxiedSyncSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ProxiedSyncSuite) TestASyncSavesTheOrganizationAndTheAppTheProxyNamed() {
	ctx := context.Background()
	org := s.app.organization
	org.Tier = "enterprise"
	s.Require().NoError(s.store.Organizations.Upsert(ctx, &org))

	s.syncNamed("v1", "Łódź & Co", "Acme Prod")

	saved, err := s.store.Organizations.Get(ctx, org.ID)
	s.Require().NoError(err)
	s.Equal("Łódź & Co", saved.Name)
	s.Equal("enterprise", saved.Tier, "the organization keeps its tier")
	app, err := s.store.Apps.Get(ctx, s.customerID())
	s.Require().NoError(err)
	s.Equal("Acme Prod", app.Name)
	s.Equal(org.ID, app.OrganizationID)

	s.syncNamed("v2", "", "")
	saved, err = s.store.Organizations.Get(ctx, org.ID)
	s.Require().NoError(err)
	s.Equal("Łódź & Co", saved.Name, "a proxy that names none leaves the names")
}

func (s *ProxiedSyncSuite) TestAnyRequestSavesTheOrganizationNameTheProxyNamed() {
	ctx := context.Background()
	org := s.app.organization
	org.Tier = "enterprise"
	s.Require().NoError(s.store.Organizations.Upsert(ctx, &org))

	s.listConfigsNamed("Łódź & Co")
	saved, err := s.store.Organizations.Get(ctx, org.ID)
	s.Require().NoError(err)
	s.Equal("Łódź & Co", saved.Name, "a request that syncs nothing names the organization too")
	s.Equal("enterprise", saved.Tier, "the organization keeps its tier")

	s.listConfigsNamed("Acme Inc")
	saved, err = s.store.Organizations.Get(ctx, org.ID)
	s.Require().NoError(err)
	s.Equal("Acme Inc", saved.Name, "a renamed organization is written again")
}

func (s *ProxiedSyncSuite) TestSyncAgentPreservesOrganizationTier() {
	ctx := context.Background()
	syncWith := func(hash, orgName, appName, orgTier string) {
		tok := s.proxiedToken(auth.TokenClaims{
			Kind: auth.KindServer, APIKey: s.app.key, OrganizationName: orgName, AppName: appName, OrganizationTier: orgTier,
		})
		backend := &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, kind: server, token: tok}
		s.Require().Equal(http.StatusOK, backend.do(http.MethodPost, "/v1/agents/sync",
			map[string]any{"name": "support", "hash": hash, "instructions": "Be brief."}, nil))
	}

	syncWith("v1", "Acme Corp", "Support", "tier-a")
	syncWith("v2", "Acme Updated", "Support", "")
	saved, err := s.store.Organizations.Get(ctx, s.app.organization.ID)
	s.Require().NoError(err)
	s.Equal("Acme Updated", saved.Name)
	s.Equal("tier-a", saved.Tier)

	syncWith("v3", "", "", "tier-b")
	saved, err = s.store.Organizations.Get(ctx, s.app.organization.ID)
	s.Require().NoError(err)
	s.Equal("Acme Updated", saved.Name)
	s.Equal("tier-b", saved.Tier)
}

// listConfigsNamed lists the app's agent configs as its backend, with the organization's name
// in the proxy's token.
func (s *ProxiedSyncSuite) listConfigsNamed(organizationName string) {
	tok := s.proxiedToken(auth.TokenClaims{Kind: auth.KindServer, APIKey: s.app.key, OrganizationName: organizationName})
	backend := &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, kind: server, token: tok}
	s.Require().Equal(http.StatusOK, backend.do(http.MethodGet, "/v1/agents/configs", nil, nil))
}

// syncNamed syncs an agent as the app's backend, with the organization's and the app's names
// in the proxy's token.
func (s *ProxiedSyncSuite) syncNamed(hash, organizationName, appName string) {
	tok := s.proxiedToken(auth.TokenClaims{
		Kind: auth.KindServer, APIKey: s.app.key, OrganizationName: organizationName, AppName: appName,
	})
	backend := &testClient{suite: &s.RouterSuite, header: http.Header{"Authorization": {"Bearer " + tok}}, kind: server, token: tok}
	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, backend.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": hash, "instructions": "Be brief."}, &result))
}

func (s *SyncSuite) TestASyncRefusesASipAddressThatAVendorMustNotDial() {
	status, refusal := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": "support", "hash": "v1", "calls": map[string]any{"transfer": map[string]any{
			"sip_destinations": []any{map[string]any{"name": "Queue", "sip_uri": "sip:queue@10.0.0.5"}}}}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", refusal.Code)
	s.Contains(refusal.ExceptionFields, "calls.transfer.sip_destinations.0.sip_uri")
	s.Empty(s.configsNamed("support"))
}
