//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type ConfigsSuite struct {
	RouterSuite
	definitionReads *definitionReads
}

func TestConfigsSuite(t *testing.T) {
	// A database of its own: one of its tests puts a trigger on agent_configs.
	runSuite(t, &ConfigsSuite{RouterSuite: RouterSuite{database: "configs"}})
}

// SetupSuite registers the scheme the built-ins name, so the app can define a custom
// connector of its own, and seeds the built-ins as a router start does. Seeding is
// idempotent, so suites running beside this one see the same rows.
func (s *ConfigsSuite) SetupSuite() {
	s.connectors = core.Registry{Schemes: map[string]core.Scheme{"oauth2_code": namedScheme("oauth2_code")}}
	s.speechToSpeech = true
	s.definitionReads = &definitionReads{}
	s.queryHooks = append(s.queryHooks, s.definitionReads)
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

// SetupTest gives every test an app of its own, because a config's name has to be free and
// a list of skills is everything an app has.
func (s *ConfigsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// A 404 tells the client that the config is deleted, but the config is still there.
func (s *ConfigsSuite) TestADeleteThatTheDatabaseRefusesIsAFailureAndNotAMissingConfig() {
	created := s.data.createAgentConfig()
	s.trigger("refused_config_delete_"+strings.ReplaceAll(s.utils.uuid(), "-", ""), "agent_configs", "UPDATE",
		"OLD.id = '"+created.Id+"'", "RAISE EXCEPTION 'refused';")

	s.Equal(http.StatusInternalServerError, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+created.Id, nil, nil))
}

func (s *ConfigsSuite) TestAnAgentConfigSurvivesBeingStoredAndReadBack() {
	created := s.createConfig(map[string]any{
		"name": "support", "llm": "llm-flow", "tts": "en-low-latency", "voice": "aurora",
		"subagent": "llm-flow", "instructions": "be brief", "skills": []string{"think", "refund"},
		"keyterms":            []string{"Vision Agents", "Stream"},
		"knowledge_namespace": "handbook", "sandbox": "daytona",
		"tags": map[string]string{"project": "support"},
	})
	s.Require().NotEmpty(created.Id)
	s.Equal("support", created.Name)

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("llm-flow", value(read.Llm))
	s.Equal("llm-flow", value(read.Subagent))
	s.Equal("aurora", value(read.Voice))
	s.Equal([]string{"think", "refund"}, value(read.Skills))
	s.Equal([]string{"Vision Agents", "Stream"}, value(read.Keyterms))
	s.Equal("handbook", value(read.KnowledgeNamespace))
	s.Equal(Daytona, value(read.Sandbox))
	s.Equal("support", value(read.Tags)["project"])
}

func (s *ConfigsSuite) TestAConfigRemembersHowItGreets() {
	created := s.createConfig(map[string]any{"name": "support",
		"greeting": map[string]any{"text": "Hello.", "mode": "variation"}})

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Require().NotNil(read.Greeting)
	s.Equal("Hello.", read.Greeting.Text)
	s.Equal(GreetingModeVariation, value(read.Greeting.Mode))
}

func (s *ConfigsSuite) TestAGreetingWithNoModeIsSaidExactly() {
	created := s.createConfig(map[string]any{"name": "support", "greeting": map[string]any{"text": "Hello."}})

	s.Require().NotNil(created.Greeting)
	s.Equal(GreetingModeExact, value(created.Greeting.Mode))
}

func (s *ConfigsSuite) TestAGreetingWithAnUnknownModeIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "greeting": map[string]any{"text": "Hello.", "mode": "loud"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "mode")
}

func (s *ConfigsSuite) TestATextAgentNamingASubagentIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "analyst", "mode": "text", "subagent": "llm-thinking"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "subagent")
}

func (s *ConfigsSuite) TestSwitchingAnAgentToTextDropsItsSubagent() {
	created := s.createConfig(map[string]any{"name": "support", "subagent": "llm-thinking"})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"mode": "text"}, &patched))
	s.Equal(AgentModeText, patched.Mode)
	s.Nil(patched.Subagent)
}

func (s *ConfigsSuite) TestPatchingAnEmptyGreetingRemovesIt() {
	created := s.createConfig(map[string]any{"name": "support", "greeting": map[string]any{"text": "Hello."}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"greeting": map[string]any{"text": ""}}, &patched))

	s.Nil(patched.Greeting)
}

// A patch wrote every column from the copy it read, so of patches at once to different fields
// the last to write put back what the others had changed.
func (s *ConfigsSuite) TestPatchesAtOnceToDifferentFieldsAllSurvive() {
	created := s.createConfig(map[string]any{"name": "support"})
	for round := range 10 {
		patches := []map[string]any{
			{"instructions": fmt.Sprintf("Be brief, %d.", round)},
			{"ui_instructions": fmt.Sprintf("Answer with a card, %d.", round)},
			{"greeting": map[string]any{"text": fmt.Sprintf("Hello, %d.", round)}},
			{"keyterms": []string{fmt.Sprintf("Vision Agents %d", round)}},
		}
		statuses := make(chan int, len(patches))
		var wg sync.WaitGroup
		for _, patch := range patches {
			wg.Go(func() {
				statuses <- s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id, patch, nil)
			})
		}
		wg.Wait()
		close(statuses)
		for status := range statuses {
			s.Require().Equal(http.StatusOK, status)
		}

		var read AgentConfig
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
		s.Equal(fmt.Sprintf("Be brief, %d.", round), value(read.Instructions), "round %d", round)
		s.Equal(fmt.Sprintf("Answer with a card, %d.", round), value(read.UiInstructions), "round %d", round)
		s.Require().NotNil(read.Greeting, "round %d", round)
		s.Equal(fmt.Sprintf("Hello, %d.", round), read.Greeting.Text, "round %d", round)
		s.Equal([]string{fmt.Sprintf("Vision Agents %d", round)}, value(read.Keyterms), "round %d", round)
	}
}

// A patch sending the updated_at of the copy it was made from must not write over a save made
// after that copy was read.
func (s *ConfigsSuite) TestAPatchMadeFromACopyOlderThanTheConfigIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "instructions": "Be brief."})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be briefer."}, nil))

	status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be loud.", "updated_at": created.UpdatedAt})

	s.Equal(http.StatusConflict, status)
	s.Contains(string(body), `"code":"conflict"`)
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("Be briefer.", value(read.Instructions))
}

// The control: a client sending back the updated_at it was last given, by a read or by its own
// save, made its change on the config as it is, and is not refused. The two are not as precise
// as each other, a read's being the database's.
func (s *ConfigsSuite) TestAPatchSendingTheUpdatedAtItWasLastGivenIsWritten() {
	created := s.createConfig(map[string]any{"name": "support"})
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be brief.", "updated_at": read.UpdatedAt}, &patched))
	var again AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be briefer.", "updated_at": patched.UpdatedAt}, &again))

	s.Equal("Be briefer.", value(again.Instructions))
}

// A patch was checked against its copy of the config, read through the cache, and written onto
// a row another save had made a text agent of since: a text agent was stored with a subagent,
// which none may have. The save goes past the store, as one the cache has not heard of yet.
func (s *ConfigsSuite) TestAPatchIsCheckedAgainstTheConfigAsASaveItsCachedCopyMissedLeftIt() {
	created := s.createConfig(map[string]any{"name": "support"})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, nil),
		"read, and so cached, by id")
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set("mode = ?", store.AgentModeText).Set("updated_at = now()").
		Where("id = ?", created.Id).Exec(context.Background())
	s.Require().NoError(err)

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"subagent": "llm-thinking"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "subagent")
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal(AgentModeText, read.Mode)
	s.Nil(read.Subagent)
}

// A patch that sent the value its cached copy held kept what another save had written there
// since, and answered 200 with that: the field it sent was never written. The save goes past
// the store, as one the cache has not heard of yet.
func (s *ConfigsSuite) TestAPatchWritesAFieldItSendsThatItsCachedCopyAlreadyHeld() {
	created := s.createConfig(map[string]any{"name": "support", "instructions": "Be brief."})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, nil),
		"read, and so cached, by id")
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set("instructions = ?", "Be loud.").Set("updated_at = now()").
		Where("id = ?", created.Id).Exec(context.Background())
	s.Require().NoError(err)

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be brief."}, &patched))

	s.Equal("Be brief.", value(patched.Instructions))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("Be brief.", value(read.Instructions))
}

// The same through a replacement, which writes the whole config it is sent.
func (s *ConfigsSuite) TestAnUpdateWritesAFieldItSendsThatItsCachedCopyAlreadyHeld() {
	created := s.createConfig(map[string]any{"name": "support", "instructions": "Be brief."})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, nil),
		"read, and so cached, by id")
	_, err := s.store.GlobalDB().NewUpdate().Model((*store.AgentConfig)(nil)).
		Set("instructions = ?", "Be loud.").Set("updated_at = now()").
		Where("id = ?", created.Id).Exec(context.Background())
	s.Require().NoError(err)

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "instructions": "Be brief."}, &updated))

	s.Equal("Be brief.", value(updated.Instructions))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("Be brief.", value(read.Instructions))
}

func (s *ConfigsSuite) TestAnImageTargetIsStoredOnCreateAndOnEveryUpdate() {
	// An update writes a named list of columns; a field missing from it is kept on create and
	// silently dropped by every save after.
	created := s.createConfig(map[string]any{"name": "illustrator", "mode": "text", "image": "image-fast"})
	s.Equal("image-fast", value(created.Image))

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "illustrator", "mode": "text", "image": "image-quality"}, &updated))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("image-quality", value(read.Image))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "draw flat illustrations"}, &patched))
	s.Equal("image-quality", value(patched.Image), "a patch that leaves it out keeps it")
}

func (s *ConfigsSuite) TestAnImageTargetNothingDrawsWithIsRefused() {
	// The agent would be offered generate_image, and every picture would fail after its turn.
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "illustrator", "mode": "text", "image": "imagefast"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "imagefast")
}

func (s *ConfigsSuite) TestAConfigWithoutAnImageTargetHasNone() {
	created := s.createConfig(map[string]any{"name": "support", "mode": "text"})

	s.Nil(created.Image, "unlike search there is no default: a picture costs money")
}

func (s *ConfigsSuite) TestPatchingAnEmptyImageTargetRemovesIt() {
	created := s.createConfig(map[string]any{"name": "illustrator", "mode": "text", "image": "image-fast"})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"image": ""}, &patched))

	s.Nil(patched.Image)
}

func (s *ConfigsSuite) TestAPromptCacheTTLIsStoredOnCreateAndKeptByAPatchThatLeavesItOut() {
	created := s.createConfig(map[string]any{"name": "researcher", "mode": "text", "prompt_cache_ttl": "1h"})
	s.Equal(PromptCacheTtl("1h"), value(created.PromptCacheTtl))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "be thorough"}, &patched))
	s.Equal(PromptCacheTtl("1h"), value(patched.PromptCacheTtl))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"prompt_cache_ttl": "5m"}, &patched))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal(PromptCacheTtl("5m"), value(read.PromptCacheTtl))
}

func (s *ConfigsSuite) TestAPutThatLeavesOutThePromptCacheTTLKeepsIt() {
	// A client written before the field saves a config without it.
	created := s.createConfig(map[string]any{"name": "researcher", "mode": "text", "prompt_cache_ttl": "1h"})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "researcher", "mode": "text", "instructions": "be thorough"}, &updated))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal(PromptCacheTtl("1h"), value(read.PromptCacheTtl))
}

func (s *ConfigsSuite) TestAPromptCacheTTLNoProviderOffersIsRefused() {
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "mode": "text", "prompt_cache_ttl": "24h"})

	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestAConfigWithoutAPromptCacheTTLHasNone() {
	created := s.createConfig(map[string]any{"name": "support", "mode": "text"})

	s.Nil(created.PromptCacheTtl)
}

func (s *ConfigsSuite) TestAConfigKeepsItsLLMFallbacksInOrder() {
	created := s.createConfig(map[string]any{"name": "nora", "llm": "echo/echo-model",
		"llm_fallbacks": []string{"recites/recites-model", "checking/checking-model"}})

	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal([]string{"recites/recites-model", "checking/checking-model"}, value(read.LlmFallbacks))
}

func (s *ConfigsSuite) TestAnUpdateThatLeavesOutTheLLMFallbacksKeepsThemAndAnEmptyListRemovesThem() {
	created := s.createConfig(map[string]any{"name": "nora", "llm": "echo/echo-model",
		"llm_fallbacks": []string{"recites/recites-model"}})

	var kept AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "nora", "llm": "checking/checking-model"}, &kept))
	s.Equal([]string{"recites/recites-model"}, value(kept.LlmFallbacks), "a client that does not know the list keeps it")

	var removed AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "nora", "llm": "checking/checking-model", "llm_fallbacks": []string{}}, &removed))
	s.Nil(removed.LlmFallbacks)
}

func (s *ConfigsSuite) TestPatchingTheLLMFallbacksReplacesTheListWhole() {
	created := s.createConfig(map[string]any{"name": "nora", "llm": "echo/echo-model",
		"llm_fallbacks": []string{"recites/recites-model", "checking/checking-model"}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"llm_fallbacks": []string{"checking/checking-model"}}, &patched))

	s.Equal([]string{"checking/checking-model"}, value(patched.LlmFallbacks))
	s.Equal("echo/echo-model", value(patched.Llm), "llm stays the first choice")
}

func (s *ConfigsSuite) TestAnLLMFallbackThisDeploymentDoesNotRouteIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "nora", "llm": "echo/echo-model", "llm_fallbacks": []string{"xai/grok-typo"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "llm_fallbacks")
	s.Contains(failure, "xai/grok-typo")
}

func (s *ConfigsSuite) TestPatchingInAnLLMFallbackThisDeploymentDoesNotRouteIsRefused() {
	created := s.createConfig(map[string]any{"name": "nora", "llm": "echo/echo-model"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"llm_fallbacks": []string{"xai/grok-typo"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "xai/grok-typo")
}

func (s *ConfigsSuite) TestAConfigRemembersWhichSearchItRoutesTo() {
	created := s.createConfig(map[string]any{"name": "support", "search": "en-low-latency"})

	s.Equal("en-low-latency", value(created.Search))
}

func (s *ConfigsSuite) TestAConfigRunsTheDefaultHarnessUnlessItSaysOtherwise() {
	unnamed := s.createConfig(map[string]any{"name": "support"})
	s.Equal(Default, value(unnamed.Harness), "a config that names none runs the default")

	named := s.createConfig(map[string]any{"name": "sales", "harness": "default"})
	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+named.Id, nil, &read))
	s.Equal(Default, value(read.Harness))
}

func (s *ConfigsSuite) TestAConfigLeavesNothingToDispatchUnlessItSaysSo() {
	unnamed := s.createConfig(map[string]any{"name": "support"})
	s.Equal(Disabled, value(value(unnamed.Dispatch).Text))
	s.Equal(Disabled, value(value(unnamed.Dispatch).IncomingCall))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch,
		"/v1/agents/configs/"+unnamed.Id,
		map[string]any{"dispatch": map[string]any{"text": "enabled"}}, &patched))
	s.Equal(Enabled, value(value(patched.Dispatch).Text))
	s.Equal(Disabled, value(value(patched.Dispatch).IncomingCall), "a setting left out keeps what is stored")
}

// Episode cards are off unless a config says otherwise, each mode is read back as it was sent,
// and an update that leaves the setting out keeps it, so a client that does not know it cannot
// turn the cards off by saving. Catches a mode stored as another: record as off or on, which
// the two columns tell apart (store.AgentConfig.WritesCards), on stored without the column the
// previous release reads.
func (s *ConfigsSuite) TestAConfigWritesNoEpisodeCardsUnlessItSaysSo() {
	unnamed := s.createConfig(map[string]any{"name": "support"})
	s.Equal(EpisodeCardsOff, value(unnamed.EpisodeCards))
	s.storedCards(unnamed.Id, false, false)

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch,
		"/v1/agents/configs/"+unnamed.Id, map[string]any{"episode_cards": "record"}, &patched))
	s.Equal(EpisodeCardsRecord, value(patched.EpisodeCards))
	s.storedCards(unnamed.Id, false, true)

	var saved AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut,
		"/v1/agents/configs/"+unnamed.Id, map[string]any{"name": "support"}, &saved))
	s.Equal(EpisodeCardsRecord, value(saved.EpisodeCards), "a setting left out on an update stays")
	s.storedCards(unnamed.Id, false, true)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut,
		"/v1/agents/configs/"+unnamed.Id, map[string]any{"name": "support", "episode_cards": "on"}, &saved))
	s.Equal(EpisodeCardsOn, value(saved.EpisodeCards))
	s.storedCards(unnamed.Id, true, false)

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+unnamed.Id, nil, &read))
	s.Equal(EpisodeCardsOn, value(read.EpisodeCards))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch,
		"/v1/agents/configs/"+unnamed.Id, map[string]any{"episode_cards": "off"}, &patched))
	s.Equal(EpisodeCardsOff, value(patched.EpisodeCards))
	s.storedCards(unnamed.Id, false, false)

	created := s.createConfig(map[string]any{"name": "recorder", "episode_cards": "record"})
	s.Equal(EpisodeCardsRecord, value(created.EpisodeCards))
	s.storedCards(created.Id, false, true)
}

// A stored config with both columns on, which no write here makes, reads as on: the column the
// previous release reads decides, so both releases take it the same way.
func (s *ConfigsSuite) TestAConfigWithBothCardColumnsOnReadsAsOn() {
	created := s.createConfig(map[string]any{"name": "support"})
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE agent_configs SET episode_cards_on = true, episode_cards_record = true WHERE id = ?", created.Id)
	s.Require().NoError(err)

	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal(EpisodeCardsOn, value(read.EpisodeCards))
}

// episode_cards takes off, record and on alone, on create, update and patch: the boolean it was
// is refused (400), so a client written for it learns of the change rather than saving a mode
// it did not mean, and so is any other value, cased otherwise or empty. Catches a value
// accepted that the enum does not name, and stored as some mode.
func (s *ConfigsSuite) TestEpisodeCardsTakesOnlyOffRecordOrOn() {
	created := s.createConfig(map[string]any{"name": "support", "episode_cards": "record"})
	for _, sent := range []any{true, false, "true", "On", "", "recorded", 1} {
		for _, write := range []struct{ method, path string }{
			{http.MethodPost, "/v1/agents/configs"},
			{http.MethodPut, "/v1/agents/configs/" + created.Id},
			{http.MethodPatch, "/v1/agents/configs/" + created.Id},
		} {
			status, body := s.serverClient.call(write.method, write.path, map[string]any{"name": "support-" + s.utils.uuid(), "episode_cards": sent})
			s.Equal(http.StatusBadRequest, status, "%s %v", write.method, sent)
			s.Contains(string(body), `"code":"validation_failed"`, "%s %v", write.method, sent)
		}
	}
	s.storedCards(created.Id, false, true)
}

// storedCards checks the two columns a config's mode is stored in.
func (s *ConfigsSuite) storedCards(id string, on, record bool) {
	s.T().Helper()
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(on, stored.EpisodeCards.On, "episode_cards_on")
	s.Equal(record, stored.EpisodeCards.Record, "episode_cards_record")
}

// A config names its functions in tool groups, each offered whole unless it says otherwise,
// and an update that leaves the groups out keeps them.
func (s *ConfigsSuite) TestAConfigNamesItsToolsInGroups() {
	unnamed := s.createConfig(map[string]any{"name": "support"})
	s.Require().NotNil(unnamed.Tools)
	s.Empty(*unnamed.Tools, "a config names no function until it says so")

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+unnamed.Id,
		map[string]any{"tools": []any{
			map[string]any{"name": "booking", "tools": []any{"lookup_booking"}},
			map[string]any{"name": "refunds", "loading": "deferred", "tools": []any{"refund_booking", "void_ticket"}},
		}}, &patched))
	s.Require().NotNil(patched.Tools)
	s.Require().Len(*patched.Tools, 2)
	s.Equal(ToolLoadingFull, value((*patched.Tools)[0].Loading), "a group that says nothing is offered whole")
	s.Equal(ToolLoadingDeferred, value((*patched.Tools)[1].Loading))
	s.Equal([]string{"refund_booking", "void_ticket"}, (*patched.Tools)[1].Tools)

	var saved AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut,
		"/v1/agents/configs/"+unnamed.Id, map[string]any{"name": "support"}, &saved))
	s.Require().NotNil(saved.Tools, "groups left out on an update stay")
	s.Len(*saved.Tools, 2)
}

// locationDefinition is a definition of get_location with every field a definition has.
func locationDefinition() map[string]any {
	return map[string]any{
		"name":          "get_location",
		"description":   "Where the person is, as a city.",
		"display_title": "Checking your location",
		"parameters": map[string]any{
			"type": "object", "required": []any{"purpose"}, "additionalProperties": false,
			"properties": map[string]any{"purpose": map[string]any{"type": "string", "maxLength": 160}},
		},
		"approval": map[string]any{
			"title": "Share your location?", "message": "Only your city is shared.", "reason_argument": "purpose",
			"allow_title": "Share", "decline_title": "Not now",
		},
	}
}

// readToolGroups returns a config's tool groups as GET answers them.
func (s *ConfigsSuite) readToolGroups(id string) string {
	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+id, nil)
	s.Require().Equal(http.StatusOK, status)
	var read struct {
		Tools json.RawMessage `json:"tools"`
	}
	s.Require().NoError(json.Unmarshal(raw, &read))
	return string(read.Tools)
}

func (s *ConfigsSuite) TestAToolGroupKeepsTheDefinitionsOfItsFunctionsAsTheyWereWritten() {
	device := map[string]any{"name": "device", "loading": "full", "tools": []any{"get_location", "list_events"},
		"definitions": []any{locationDefinition(), map[string]any{"name": "list_events", "description": "The person's events."}}}
	created := s.createConfig(map[string]any{"name": "assistant", "tools": []any{device}})

	written, err := json.Marshal([]any{device})
	s.Require().NoError(err)
	s.JSONEq(string(written), s.readToolGroups(created.Id))

	var saved AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut,
		"/v1/agents/configs/"+created.Id, map[string]any{"name": "assistant"}, &saved))
	s.JSONEq(string(written), s.readToolGroups(created.Id), "an update that leaves tools out keeps the definitions")
}

// A group with names only comes back without a definitions key.
func (s *ConfigsSuite) TestAToolGroupOfNamesAloneReadsBackWithoutDefinitions() {
	created := s.createConfig(map[string]any{"name": "support", "tools": []any{
		map[string]any{"name": "booking", "tools": []any{"lookup_booking"}},
	}})

	s.JSONEq(`[{"name":"booking","loading":"full","tools":["lookup_booking"]}]`, s.readToolGroups(created.Id))
}

func (s *ConfigsSuite) TestAPatchReplacesTheDefinitionsOfAToolGroup() {
	created := s.createConfig(map[string]any{"name": "assistant", "tools": []any{
		map[string]any{"name": "device", "tools": []any{"get_location"}, "definitions": []any{locationDefinition()}},
	}})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"tools": []any{map[string]any{"name": "device", "tools": []any{"get_location"},
			"definitions": []any{map[string]any{"name": "get_location", "description": "Where the person is."}}}}}, nil))

	s.JSONEq(`[{"name":"device","loading":"full","tools":["get_location"],`+
		`"definitions":[{"name":"get_location","description":"Where the person is."}]}]`, s.readToolGroups(created.Id))
}

// definitionRefusal sends a config whose one group has these definitions, and returns the status
// and error the router answers.
func (s *ConfigsSuite) definitionRefusal(method, path string, definitions ...any) (int, ErrorDetail) {
	body := map[string]any{"name": "assistant-" + s.utils.uuid(), "tools": []any{
		map[string]any{"name": "device", "tools": []any{"get_location", "list_events"}, "definitions": definitions},
	}}
	return s.serverClient.failureDetail(method, path, body)
}

func (s *ConfigsSuite) TestADefinitionOfAFunctionTheGroupDoesNotNameIsRefused() {
	defined := map[string]any{"name": "send_email", "description": "Sends an email."}
	created := s.createConfig(map[string]any{"name": "assistant"})

	for method, path := range map[string]string{
		http.MethodPost:  "/v1/agents/configs",
		http.MethodPut:   "/v1/agents/configs/" + created.Id,
		http.MethodPatch: "/v1/agents/configs/" + created.Id,
	} {
		status, failure := s.definitionRefusal(method, path, defined)

		s.Equal(http.StatusBadRequest, status, method)
		s.Equal("validation_failed", failure.Code, method)
		s.Equal(map[string]string{"tools.0.definitions.0.name": "must be one of the names in the tools of the group"},
			failure.ExceptionFields, method)
	}
	s.JSONEq(`[]`, s.readToolGroups(created.Id), "nothing was stored")
}

func (s *ConfigsSuite) TestTwoDefinitionsOfOneFunctionAreRefused() {
	status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "list_events", "description": "The person's events."},
		map[string]any{"name": "get_location", "description": "Where the person is."},
		map[string]any{"name": "list_events", "description": "The events again."})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", failure.Code)
	s.Equal(map[string]string{"tools.0.definitions.2.name": "must have only one definition in the group"},
		failure.ExceptionFields)
}

func (s *ConfigsSuite) TestADefinitionWhoseParametersAreNotAnObjectIsRefused() {
	for _, parameters := range []any{"object", []any{map[string]any{"type": "object"}}, 3} {
		status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "get_location", "description": "Where the person is.", "parameters": parameters})

		s.Equal(http.StatusBadRequest, status, parameters)
		s.Equal("validation_failed", failure.Code, parameters)
		s.Contains(failure.ExceptionFields, "tools.0.definitions.0.parameters", parameters)
	}
}

func (s *ConfigsSuite) TestADefinitionWithoutADescriptionIsRefused() {
	for _, definition := range []map[string]any{
		{"name": "get_location", "description": " \t"},
		{"name": "get_location"},
	} {
		status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs", definition)

		s.Equal(http.StatusBadRequest, status, definition)
		s.Equal("validation_failed", failure.Code, definition)
		s.Contains(failure.ExceptionFields, "tools.0.definitions.0.description", definition)
	}
}

func (s *ConfigsSuite) TestADefinitionWithADisplayTitleLongerThan80CharactersIsRefused() {
	status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "get_location", "description": "Where the person is.", "display_title": strings.Repeat("a", 81)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", failure.Code)
	s.Contains(failure.ExceptionFields, "tools.0.definitions.0.display_title")
}

func (s *ConfigsSuite) TestADefinitionWithADisplayTitleOf80CharactersIsAccepted() {
	status, _ := s.definitionRefusal(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "get_location", "description": "Where the person is.", "display_title": strings.Repeat("a", 80)})

	s.Equal(http.StatusCreated, status)
}

// A group names at most 128 functions, so 128 definitions are the most a group holds without a repeat.
func (s *ConfigsSuite) TestAGroupOf128FunctionsHoldsADefinitionOfEach() {
	var names, definitions []any
	for i := range 128 {
		name := fmt.Sprintf("fn_%d", i)
		names = append(names, name)
		definitions = append(definitions, map[string]any{"name": name, "description": "Does " + name + "."})
	}
	status, _ := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant", "tools": []any{map[string]any{"name": "device", "tools": names, "definitions": definitions}}})

	s.Equal(http.StatusCreated, status)
}

func (s *ConfigsSuite) TestAGroupWithMoreThan128DefinitionsIsRefusedForTheirNumber() {
	var definitions []any
	for range 129 {
		definitions = append(definitions, map[string]any{"name": "get_location", "description": "Where the person is."})
	}
	status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs", definitions...)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure.ExceptionFields, "tools.0.definitions")
}

func (s *ConfigsSuite) TestADefinitionOfAFunctionOnlyAnotherGroupNamesIsRefused() {
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant", "tools": []any{
			map[string]any{"name": "device", "tools": []any{"get_location"}},
			map[string]any{"name": "calendar", "tools": []any{"list_events"},
				"definitions": []any{map[string]any{"name": "get_location", "description": "Where the person is."}}},
		}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"tools.1.definitions.0.name": "must be one of the names in the tools of the group"},
		failure.ExceptionFields)
}

func (s *ConfigsSuite) TestAGroupSentWithoutDefinitionsHasNoneAfterAnUpdateOrAPatch() {
	names := []any{map[string]any{"name": "device", "tools": []any{"get_location"}}}
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		created := s.createConfig(map[string]any{"name": "assistant-" + s.utils.uuid(), "tools": []any{
			map[string]any{"name": "device", "tools": []any{"get_location"}, "definitions": []any{locationDefinition()}},
		}})
		s.Require().Equal(http.StatusOK, s.serverClient.do(method, "/v1/agents/configs/"+created.Id,
			map[string]any{"name": created.Name, "tools": names}, nil))

		s.JSONEq(`[{"name":"device","loading":"full","tools":["get_location"]}]`, s.readToolGroups(created.Id), method)
	}
}

func (s *ConfigsSuite) TestAnEmptyParametersObjectComesBackAsAnEmptyObject() {
	created := s.createConfig(map[string]any{"name": "assistant", "tools": []any{
		map[string]any{"name": "device", "tools": []any{"get_location", "list_events"}, "definitions": []any{
			map[string]any{"name": "get_location", "description": "Where the person is.", "parameters": map[string]any{}},
			map[string]any{"name": "list_events", "description": "The person's events."},
		}},
	}})

	s.JSONEq(`[{"name":"device","loading":"full","tools":["get_location","list_events"],"definitions":[`+
		`{"name":"get_location","description":"Where the person is.","parameters":{}},`+
		`{"name":"list_events","description":"The person's events."}]}]`, s.readToolGroups(created.Id))
}

// nested is a JSON value of the given depth: objects (key "a") or arrays inside each other.
func nested(depth int, arrays bool) any {
	if depth == 1 {
		return map[string]any{}
	}
	if arrays {
		return []any{nested(depth-1, arrays)}
	}
	return map[string]any{"a": nested(depth-1, arrays)}
}

func (s *ConfigsSuite) TestADefinitionHoldsADescriptionOf4096CharactersAndNoMore() {
	for description, accepted := range map[string]bool{
		strings.Repeat("a", 4096): true,
		strings.Repeat("é", 4096): true,
		strings.Repeat("a", 4097): false,
	} {
		status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "get_location", "description": description})

		if accepted {
			s.Equal(http.StatusCreated, status)
			continue
		}
		s.Equal(http.StatusBadRequest, status)
		s.Contains(failure.ExceptionFields, "tools.0.definitions.0.description")
	}
}

func (s *ConfigsSuite) TestADefinitionHoldsParametersOf64KiBAndNoMore() {
	// {"a":"<x>"} is 8 bytes plus the text.
	for size, accepted := range map[int]bool{65528: true, 65529: false} {
		status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "get_location", "description": "Where the person is.",
			"parameters": map[string]any{"a": strings.Repeat("x", size)}})

		if accepted {
			s.Equal(http.StatusCreated, status, size)
			continue
		}
		s.Equal(http.StatusBadRequest, status, size)
		s.Equal("must be 65536 bytes or less as JSON", failure.ExceptionFields["tools.0.definitions.0.parameters"], size)
	}
}

func (s *ConfigsSuite) TestADefinitionCountsAngleBracketsAndAmpersandsAsOneByteEach() {
	// {"a":"<x>"} is 8 bytes plus the text; the text is made of the three characters JSON may escape.
	for size, accepted := range map[int]bool{65528: true, 65529: false} {
		status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "get_location", "description": "Where the person is.",
			"parameters": map[string]any{"a": strings.Repeat("<>&", size/3+1)[:size]}})

		if accepted {
			s.Equal(http.StatusCreated, status, size)
			continue
		}
		s.Equal(http.StatusBadRequest, status, size)
		s.Equal("must be 65536 bytes or less as JSON", failure.ExceptionFields["tools.0.definitions.0.parameters"], size)
	}
}

func (s *ConfigsSuite) TestADefinitionHoldsParametersNested32LevelsAndNoMore() {
	for _, arrays := range []bool{false, true} {
		for depth, accepted := range map[int]bool{32: true, 33: false} {
			status, failure := s.definitionRefusal(http.MethodPost, "/v1/agents/configs", map[string]any{
				"name": "get_location", "description": "Where the person is.", "parameters": map[string]any{"a": nested(depth-1, arrays)}})

			if accepted {
				s.Equal(http.StatusCreated, status, "%d arrays %v", depth, arrays)
				continue
			}
			s.Equal(http.StatusBadRequest, status, "%d arrays %v", depth, arrays)
			s.Equal("must have 32 levels or fewer", failure.ExceptionFields["tools.0.definitions.0.parameters"], "%d arrays %v", depth, arrays)
		}
	}
}

func (s *ConfigsSuite) TestAToolInTwoGroupsIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "tools": []any{
			map[string]any{"name": "booking", "tools": []any{"lookup_booking"}},
			map[string]any{"name": "lookups", "loading": "summary", "tools": []any{"lookup_booking"}},
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the tool "lookup_booking" in tools[1].tools is already in the tool group "booking"`)
}

func (s *ConfigsSuite) TestAToolGroupWithALoadingThereIsNoneOfIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "tools": []any{map[string]any{"name": "booking", "loading": "lazy", "tools": []any{"lookup_booking"}}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "loading")
}

func (s *ConfigsSuite) TestAFunctionTakingTheNameOfTheRoutersLoaderIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "tools": []any{map[string]any{"name": "mine", "tools": []any{"load_tool"}}},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "load_tool")
}

func (s *ConfigsSuite) TestTheToolSettingsOfBeforeGroupsAreRefused() {
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "tools": map[string]any{"progressive": true}})

	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestAConfigRemembersItsScheduling() {
	created := s.createConfig(map[string]any{"name": "support", "scheduling": map[string]any{
		"enabled": true, "max_tasks_per_user": 5, "default_timezone": "Europe/Amsterdam",
	}})
	s.Require().NotNil(created.Scheduling)
	s.True(value(created.Scheduling.Enabled))
	s.Equal(5, value(created.Scheduling.MaxTasksPerUser))
	s.Equal("Europe/Amsterdam", value(created.Scheduling.DefaultTimezone))

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.True(value(read.Scheduling.Enabled))
	s.Equal(5, value(read.Scheduling.MaxTasksPerUser))
	s.Equal("Europe/Amsterdam", value(read.Scheduling.DefaultTimezone))
}

func (s *ConfigsSuite) TestAConfigSchedulingStaysWhenAPatchLeavesItOut() {
	created := s.createConfig(map[string]any{"name": "support", "scheduling": map[string]any{
		"enabled": true, "default_timezone": "Europe/Amsterdam",
	}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch,
		"/v1/agents/configs/"+created.Id, map[string]any{"name": "help"}, &patched))
	s.True(value(patched.Scheduling.Enabled))
	s.Equal("Europe/Amsterdam", value(patched.Scheduling.DefaultTimezone))
}

// The dashboard saves an agent by sending back what it read, less the fields the router
// writes. A config that never set scheduling, or never set its task limit, takes that back.
func (s *ConfigsSuite) TestAConfigReadBackIsSavedAsItWas() {
	for name, scheduling := range map[string]map[string]any{
		"no scheduling":            nil,
		"scheduling with no limit": {"enabled": true},
	} {
		s.Run(name, func() {
			body := map[string]any{"name": "support-" + s.utils.uuid(), "instructions": "Be brief."}
			if scheduling != nil {
				body["scheduling"] = scheduling
			}
			created := s.createConfig(body)

			var read map[string]any
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
			for _, written := range []string{"id", "created_at", "updated_at", "sync_hash"} {
				delete(read, written)
			}

			var saved AgentConfig
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id, read, &saved))
			s.Equal("Be brief.", value(saved.Instructions))
			s.Contains(read, "calls", "every config renders its calls")
			savedCalls, err := json.Marshal(saved.Calls)
			s.Require().NoError(err)
			readCalls, err := json.Marshal(read["calls"])
			s.Require().NoError(err)
			s.JSONEq(string(readCalls), string(savedCalls), "a config saved as read keeps its calls")
			if scheduling == nil {
				s.NotContains(read, "scheduling", "a config that never set scheduling renders none")
				s.Nil(saved.Scheduling)
				return
			}
			s.Require().NotNil(saved.Scheduling)
			s.True(value(saved.Scheduling.Enabled))
			s.Nil(saved.Scheduling.MaxTasksPerUser, "a limit never set is left out, not rendered as 0")
		})
	}
}

// A scheduling block on an update keeps what it leaves out, as its doc says.
func (s *ConfigsSuite) TestAnUpdateNamingOnlyTheTaskLimitKeepsSchedulingOn() {
	created := s.createConfig(map[string]any{"name": "support", "scheduling": map[string]any{
		"enabled": true, "default_timezone": "Europe/Amsterdam",
	}})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "scheduling": map[string]any{"max_tasks_per_user": 7}}, &updated))

	s.Require().NotNil(updated.Scheduling)
	s.True(value(updated.Scheduling.Enabled))
	s.Equal(7, value(updated.Scheduling.MaxTasksPerUser))
	s.Equal("Europe/Amsterdam", value(updated.Scheduling.DefaultTimezone))
}

func (s *ConfigsSuite) TestAPaddedDefaultTimezoneIsTrimmedAndTheRoutersOwnIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "scheduling": map[string]any{
		"enabled": true, "default_timezone": " Europe/Amsterdam ",
	}})
	s.Equal("Europe/Amsterdam", value(created.Scheduling.DefaultTimezone))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"scheduling": map[string]any{"default_timezone": "Asia/Tokyo "}}, &patched))
	s.Equal("Asia/Tokyo", value(patched.Scheduling.DefaultTimezone))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "scheduling": map[string]any{"default_timezone": "Local"}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "scheduling.default_timezone")
}

func (s *ConfigsSuite) TestAConfigNamingAnUnknownDefaultTimezoneIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "scheduling": map[string]any{"default_timezone": "Nowhere/Special"}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "scheduling.default_timezone")

	created := s.createConfig(map[string]any{"name": "support"})
	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"scheduling": map[string]any{"default_timezone": "Nowhere/Special"}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "scheduling.default_timezone")
}

func (s *ConfigsSuite) TestADispatchSettingThatIsNeitherOnNorOffIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "dispatch": map[string]any{"text": "sometimes"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "dispatch.text")
}

func (s *ConfigsSuite) TestAConfigNamingAHarnessThatDoesNotExistIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "harness": "fancy"})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "fancy")

	created := s.createConfig(map[string]any{"name": "support"})
	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"harness": "fancy"})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "harness")
}

func (s *ConfigsSuite) TestAConfigRemembersHowItsSandboxIsBuilt() {
	created := s.createConfig(map[string]any{
		"name": "artist", "sandbox": "daytona",
		"sandbox_options": map[string]any{
			"image":      "python:3.13-slim-bookworm",
			"setup":      []string{"pip install bpy==5.2.2"},
			"timeout_ms": 300000, "cpu": 2, "memory_gb": 4,
		},
	})

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	options := value(read.SandboxOptions)
	s.Equal("python:3.13-slim-bookworm", value(options.Image))
	s.Equal([]string{"pip install bpy==5.2.2"}, value(options.Setup))
	s.Equal(300000, value(options.TimeoutMs))
	s.Equal(2, value(options.Cpu))
	s.Equal(4, value(options.MemoryGb))
}

func (s *ConfigsSuite) TestASandboxLeftAloneHasNoOptions() {
	created := s.createConfig(map[string]any{"name": "analyst", "sandbox": "daytona"})

	s.Nil(created.SandboxOptions, "the provider's own sandbox has nothing to say about how it is built")
}

func (s *ConfigsSuite) TestPatchingTheSandboxOptionsReplacesThem() {
	created := s.createConfig(map[string]any{"name": "artist", "sandbox": "daytona",
		"sandbox_options": map[string]any{"setup": []string{"pip install numpy"}, "timeout_ms": 60000}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sandbox_options": map[string]any{"timeout_ms": 600000}}, &patched))

	s.Equal(600000, value(value(patched.SandboxOptions).TimeoutMs))
	s.Empty(value(value(patched.SandboxOptions).Setup))
	s.Equal(Daytona, value(patched.Sandbox), "the sandbox itself is untouched")
}

func (s *ConfigsSuite) TestARunLongerThanThirtyMinutesIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "artist", "sandbox": "daytona",
			"sandbox_options": map[string]any{"timeout_ms": 3600000}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "timeout_ms")
}

func (s *ConfigsSuite) TestAnEmptySetupCommandIsRefused() {
	created := s.createConfig(map[string]any{"name": "artist", "sandbox": "daytona"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sandbox_options": map[string]any{"setup": []string{"  "}}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "setup")
}

func (s *ConfigsSuite) TestAConfigRemembersWhatItsSandboxMayReach() {
	created := s.createConfig(map[string]any{"name": "researcher", "sandbox": "daytona",
		"sandbox_options": map[string]any{
			"network":         true,
			"allowed_domains": []string{"api.example.com"},
		}})

	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	options := value(read.SandboxOptions)
	s.True(value(options.Network))
	s.Equal([]string{"api.example.com"}, value(options.AllowedDomains))
	s.Empty(value(options.NetworkAllowList))
}

func (s *ConfigsSuite) TestDomainsAndCIDRRangesTogetherAreRefused() {
	// Daytona takes one allow list per sandbox and refuses to create one given both, which
	// would fail every run of code rather than this one request.
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": map[string]any{
			"allowed_domains":    []string{"api.example.com"},
			"network_allow_list": []string{"203.0.113.0/24"},
		}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("sandbox_options must not have both allowed_domains and network_allow_list", failure)
}

func (s *ConfigsSuite) TestANetworkAllowListEntryThatIsNoCIDRIsRefused() {
	created := s.createConfig(map[string]any{"name": "researcher", "sandbox": "daytona"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sandbox_options": map[string]any{"network_allow_list": []string{"10.0.0.0"}}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`sandbox_options.network_allow_list[0] "10.0.0.0" is not a CIDR range`, failure)
}

func (s *ConfigsSuite) TestAnAllowedDomainWithACommaIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona",
			"sandbox_options": map[string]any{"allowed_domains": []string{"a.com,b.com"}}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`sandbox_options.allowed_domains[0] "a.com,b.com" is not a domain: set only the host name, with no scheme, port or path`, failure)
}

// The sandbox's egress proxy refuses every address host, so an address among the allowed
// domains would never be reached. A name that only starts like an address is a name.
func (s *ConfigsSuite) TestAnAllowedDomainThatIsAnIPAddressIsRefused() {
	for _, address := range []string{"203.0.113.7", "203.0.113.7:443", "203.0.113.7.", "2001:db8::7", "[2001:db8::7]",
		"[2001:db8::7]:443", "[2001:db8::7].", "::ffff:203.0.113.7", "fe80::1%eth0"} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "researcher", "sandbox": "daytona",
				"sandbox_options": map[string]any{"allowed_domains": []string{"api.example.com", address}}})

		s.Equal(http.StatusBadRequest, status, address)
		s.Contains(failure, fmt.Sprintf("sandbox_options.allowed_domains[1] %q ", address), address)
	}

	created := s.createConfig(map[string]any{"name": "researcher", "sandbox": "daytona",
		"sandbox_options": map[string]any{"allowed_domains": []string{"203.0.113.7.example.com", "1-2-3-4.example.com", "example.com."}}})
	s.Equal([]string{"203.0.113.7.example.com", "1-2-3-4.example.com", "example.com."},
		value(value(created.SandboxOptions).AllowedDomains))
	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sandbox_options": map[string]any{"allowed_domains": []string{"203.0.113.7"}}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(`sandbox_options.allowed_domains[0] "203.0.113.7" is an IP address: set a domain, or set the range in network_allow_list`, failure)
}

// webhookGuardrail is a guardrail.md asking the server at url.
func webhookGuardrail(url string) string {
	return "---\ntype: webhook\nurl: " + url + "\n---\nMy server decides."
}

// privateWebhookURLs are guardrail webhooks a session could never post to, since it dials
// only public addresses, with what refuses each: egress's check, or the https rule of a
// policy. A path and a query, the endpoint's own, are kept on each.
var privateWebhookURLs = map[string]string{
	"https://10.1.2.3/check":            "must be a public https URL", // Private-Use, RFC 1918
	"https://100.101.102.103/check":     "must be a public https URL", // Shared Address Space, RFC 6598
	"https://[fd7a:115c:a1e0::1]/check": "must be a public https URL", // Unique-Local, RFC 4193
	"https://127.0.0.1:8443/check?a=1":  "must be a public https URL", // Loopback, RFC 1122 section 3.2.1.3
	"https://169.254.169.254/check":     "must be a public https URL", // Link Local, RFC 3927: the cloud metadata server
	"https://[fe80::1]/check":           "must be a public https URL", // Link-Local Unicast, RFC 4291
	"https://localhost/check":           "must be a public https URL", // resolves to loopback, RFC 6761 section 6.3
	"https://2130706433/check":          "must be a public https URL", // 127.0.0.1 written as one number
	"https://hooks.acme.invalid/check":  "must be a public https URL", // never resolves, RFC 6761 section 6.4
	"https://user:pass@8.8.8.8/check":   "must be a public https URL", // userinfo, which egress never sends
	"https:///check":                    "must be a public https URL", // no host
	"https://hooks acme.com/check":      "must be a public https URL", // a host url.Parse refuses
	"http://8.8.8.8/check":              `must start with "https://"`, // plain http, which egress never sends
}

func (s *ConfigsSuite) TestAGuardrailWebhookOnAPrivateAddressIsRefused() {
	for url, complaint := range privateWebhookURLs {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "support", "guardrail": webhookGuardrail(url)})

		s.Equal(http.StatusBadRequest, status, url)
		s.Contains(failure, complaint, url)
	}
}

func (s *ConfigsSuite) TestAGuardrailWebhookRefusalDoesNotTellAnUnresolvableNameFromAPrivateOne() {
	refusals := map[string]bool{}
	for _, url := range []string{"https://hooks.acme.invalid/check", "https://localhost/check", "https://10.1.2.3/check"} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "support", "guardrail": webhookGuardrail(url)})
		s.Equal(http.StatusBadRequest, status, url)
		refusals[failure] = true
	}

	s.Len(refusals, 1, "every refusal reads the same")
}

func (s *ConfigsSuite) TestReplacingOrPatchingAConfigRefusesAPrivateGuardrailWebhook() {
	created := s.createConfig(map[string]any{"name": "support"})
	policy := webhookGuardrail("https://169.254.169.254/check")

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "guardrail": policy})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "the url of the guardrail must be a public https URL")

	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"guardrail": policy})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "the url of the guardrail must be a public https URL")
}

func (s *ConfigsSuite) TestAPublicGuardrailWebhookIsKeptAsWritten() {
	// Unchanged from before public addresses were required: the path and the query are the
	// endpoint's own.
	policy := webhookGuardrail("https://8.8.8.8/check?tenant=acme") // public, Google DNS
	created := s.createConfig(map[string]any{"name": "support", "guardrail": policy})
	s.Equal(policy, value(created.Guardrail))

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"guardrail": webhookGuardrail("https://[2001:4860:4860::8888]/check")}, &patched))
	s.Equal(webhookGuardrail("https://[2001:4860:4860::8888]/check"), value(patched.Guardrail))
}

func (s *ConfigsSuite) TestAVoiceConfigPinnedToABatchTranscriberIsRefused() {
	pinned := "batch/" + batchModel

	status, raw := s.serverClient.call(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "stt": pinned})

	s.Equal(http.StatusBadRequest, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(raw, &answered), "the error envelope: %s", raw)
	s.Equal(ErrorTypeInvalidRequest, answered.Error.Type)
	s.Equal(errcode.InvalidRequest, answered.Error.Code, "the batch refusal keeps its code")
	s.Equal(`the model "`+pinned+`" is a batch model for recordings: for a live call, use "en-low-latency"`,
		answered.Error.Message, "the refusal a session start gives, said at the save")
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs", nil, &listed))
	s.Empty(listed, "nothing was stored")
}

func (s *ConfigsSuite) TestAVoiceConfigWithALiveTranscriberIsSaved() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency"})

	s.Equal("en-low-latency", value(created.Stt))
}

func (s *ConfigsSuite) TestAConfigThatOpensNoTranscriberMayNameABatchOne() {
	pinned := "batch/" + batchModel

	written := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "stt": pinned})
	native := s.createConfig(map[string]any{"name": "concierge", "sts": "sts-fast", "stt": pinned})

	s.Equal(pinned, value(written.Stt), "a config written to has no transcriber")
	s.Equal(pinned, value(native.Stt), "an STS model hears for itself")
}

func (s *ConfigsSuite) TestUpdatingAConfigOntoABatchTranscriberIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency"})

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "stt": "batch/" + batchModel})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "is a batch model for recordings: for a live call")
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Stt), "the stored config is as it was")
}

func (s *ConfigsSuite) TestPatchingAConfigOntoABatchTranscriberIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"stt": "batch/" + batchModel})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "is a batch model for recordings: for a live call")
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Stt), "the stored config is as it was")
}

func (s *ConfigsSuite) TestAConfigStoredWithABatchTranscriberCanStillBeEdited() {
	// Stored before saves were checked; its sessions are refused as they start instead.
	pinned := "batch/" + batchModel
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "support", Mode: store.AgentModeVoice, Models: store.AgentModels{STT: pinned}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))

	var updated, patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+config.ID,
		map[string]any{"name": "support", "stt": pinned, "instructions": "Be brief."}, &updated))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"instructions": "Be briefer."}, &patched))

	s.Equal("Be brief.", value(updated.Instructions))
	s.Equal("Be briefer.", value(patched.Instructions))
	s.Equal(pinned, value(patched.Stt))
}

// madeUpSTT is an stt that no model and no shortcut of the suite's deployment has.
const madeUpSTT = "live-chat-stt"

// sttDoesNotExist is the message for a field that set madeUpSTT.
const sttDoesNotExist = `the target "` + madeUpSTT + `" does not exist`

// configSTTDoesNotExist is the message for a `config_id` or an agent whose config holds madeUpSTT.
const configSTTDoesNotExist = `the stt model "` + madeUpSTT + `" of the agent config does not exist: change stt in the agent config`

// unknownModel is the answer to a request whose stt or tts, set at the field at, does not exist.
func unknownModel(at, message string) ErrorDetail {
	return ErrorDetail{
		Type: ErrorTypeInvalidRequest, Code: errcode.ValidationFailed, DocURL: errcode.DocURL(errcode.ValidationFailed),
		Message:         "validation failed: " + message + " (body." + at + ")",
		ExceptionFields: map[string]string{at: message},
	}
}

// storedVoiceConfig stores a voice config with stt as it is, as one saved before the stt was checked.
func (s *RouterSuite) storedVoiceConfig(name, stt string) store.AgentConfig {
	return s.storedVoiceConfigWith(name, store.AgentModels{STT: stt})
}

// storedVoiceConfigWith stores a voice config with models as they are, as one saved before they were checked.
func (s *RouterSuite) storedVoiceConfigWith(name string, models store.AgentModels) store.AgentConfig {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: name, Mode: store.AgentModeVoice, Models: models}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	return config
}

// storedSpeakingConfig stores a voice config with tts as it is, as one saved before the tts was checked.
func (s *RouterSuite) storedSpeakingConfig(name, tts string) store.AgentConfig {
	return s.storedVoiceConfigWith(name, store.AgentModels{STT: "en-low-latency", TTS: tts})
}

func (s *ConfigsSuite) TestAVoiceConfigWhoseTranscriberDoesNotExistIsRefused() {
	// A config with an stt that does not exist is refused, not saved.
	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs", nil, &listed))
	s.Empty(listed, "nothing was stored")
}

func (s *ConfigsSuite) TestUpdatingAConfigOntoATranscriberThatDoesNotExistIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency"})

	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Stt), "the stored config is as it was")
}

func (s *ConfigsSuite) TestPatchingAConfigOntoATranscriberThatDoesNotExistIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency"})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Stt), "the stored config is as it was")
}

func (s *ConfigsSuite) TestAConfigStoredWithATranscriberThatDoesNotExistCanStillBeEdited() {
	// This config was stored before saves were checked, so its voice sessions are refused as they start instead.
	config := s.storedVoiceConfig("support", madeUpSTT)

	var updated, patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+config.ID,
		map[string]any{"name": "support", "stt": madeUpSTT, "instructions": "Be brief."}, &updated))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"instructions": "Be briefer."}, &patched))

	s.Equal("Be brief.", value(updated.Instructions))
	s.Equal("Be briefer.", value(patched.Instructions))
	s.Equal(madeUpSTT, value(patched.Stt))
}

func (s *ConfigsSuite) TestAConfigThatOpensNoTranscriberMayNameOneThatDoesNotExist() {
	// These configs open no transcriber, so they are saved with any stt.
	written := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "stt": madeUpSTT})
	native := s.createConfig(map[string]any{"name": "concierge", "sts": "sts-fast", "stt": madeUpSTT})
	cleared := s.createConfig(map[string]any{"name": "support", "stt": ""})

	s.Equal(madeUpSTT, value(written.Stt), "a config written to has no transcriber")
	s.Equal(madeUpSTT, value(native.Stt), "an STS model hears for itself")
	s.Empty(value(cleared.Stt), "an empty stt is the router's to choose")
}

func (s *ConfigsSuite) TestPatchingATextConfigIntoVoiceChecksTheSTTItKept() {
	created := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "stt": madeUpSTT})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"mode": "voice"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *ConfigsSuite) TestPatchingAConfigOffItsSTSModelChecksTheSTTItKept() {
	created := s.createConfig(map[string]any{"name": "concierge", "sts": "sts-fast", "stt": madeUpSTT})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sts": ""})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *ConfigsSuite) TestUpdatingATextConfigIntoVoiceChecksTheSTTItKept() {
	created := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "stt": madeUpSTT})

	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "analyst", "mode": "voice", "stt": madeUpSTT})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *ConfigsSuite) TestATextConfigWithAnSTTThatDoesNotExistCanStillBeEdited() {
	created := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "stt": madeUpSTT})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be brief."}, &patched))

	s.Equal("Be brief.", value(patched.Instructions))
	s.Equal(madeUpSTT, value(patched.Stt))
}

// ttsDoesNotExist is the message for a field that set madeUpTTS.
const ttsDoesNotExist = `the target "` + madeUpTTS + `" does not exist`

// configTTSDoesNotExist is the message for a `config_id` or an agent whose config holds madeUpTTS.
const configTTSDoesNotExist = `the tts model "` + madeUpTTS + `" of the agent config does not exist: change tts in the agent config`

func (s *ConfigsSuite) TestAVoiceConfigWhoseVoiceDoesNotExistIsRefused() {
	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs", nil, &listed))
	s.Empty(listed, "nothing was stored")
}

func (s *ConfigsSuite) TestAVoiceConfigWhoseTranscriberAndVoiceDoNotExistIsRefusedForItsTranscriber() {
	status, refused := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "stt": madeUpSTT, "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *ConfigsSuite) TestUpdatingAConfigOntoAVoiceThatDoesNotExistIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "tts": "en-low-latency"})

	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Tts), "the stored config is as it was")
}

func (s *ConfigsSuite) TestPatchingAConfigOntoAVoiceThatDoesNotExistIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "stt": "en-low-latency", "tts": "en-low-latency"})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("en-low-latency", value(read.Tts), "the stored config is as it was")
}

func (s *ConfigsSuite) TestAConfigStoredWithAVoiceThatDoesNotExistCanStillBeEdited() {
	// This config was stored before saves were checked, so its voice sessions are refused as they start instead.
	config := s.storedSpeakingConfig("support", madeUpTTS)

	var updated, patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+config.ID,
		map[string]any{"name": "support", "stt": "en-low-latency", "tts": madeUpTTS, "instructions": "Be brief."}, &updated))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"stt": "stub/stub-model"}, &patched))

	s.Equal("Be brief.", value(updated.Instructions))
	s.Equal("stub/stub-model", value(patched.Stt), "a new stt does not check the tts the config kept")
	s.Equal(madeUpTTS, value(patched.Tts))
}

func (s *ConfigsSuite) TestANewVoiceIsCheckedOnAConfigStoredWithATranscriberThatDoesNotExist() {
	config := s.storedVoiceConfig("support", madeUpSTT)

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused, "the stt the config kept is not checked")
}

func (s *ConfigsSuite) TestAConfigThatOpensNoVoiceMayNameOneThatDoesNotExist() {
	// These configs open no voice, so they are saved with any tts.
	written := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "tts": madeUpTTS})
	native := s.createConfig(map[string]any{"name": "concierge", "sts": "sts-fast", "tts": madeUpTTS})
	cleared := s.createConfig(map[string]any{"name": "support", "tts": ""})

	s.Equal(madeUpTTS, value(written.Tts), "a config written to has no voice")
	s.Equal(madeUpTTS, value(native.Tts), "an STS model speaks for itself")
	s.Empty(value(cleared.Tts), "an empty tts is the router's to choose")
}

func (s *ConfigsSuite) TestPatchingATextConfigIntoVoiceChecksTheTTSItKept() {
	created := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "tts": madeUpTTS})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"mode": "voice"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *ConfigsSuite) TestPatchingAConfigOffItsSTSModelChecksTheTTSItKept() {
	created := s.createConfig(map[string]any{"name": "concierge", "sts": "sts-fast", "tts": madeUpTTS})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"sts": ""})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *ConfigsSuite) TestUpdatingATextConfigIntoVoiceChecksTheTTSItKept() {
	created := s.createConfig(map[string]any{"name": "analyst", "mode": "text", "tts": madeUpTTS})

	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "analyst", "mode": "voice", "tts": madeUpTTS})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *ConfigsSuite) TestADeploymentWithoutATranscriberRouterRefusesNoConfig() {
	config := store.AgentConfig{Mode: store.AgentModeVoice,
		Models: store.AgentModels{STT: "batch/" + batchModel, TTS: madeUpTTS}}

	for name, server := range map[string]*Server{"no streams": {}, "no stt or tts router": {streams: &Streams{}}} {
		s.NoError(server.voiceModelComplaint(config, store.AgentConfig{}), name)
	}
}

func (s *ConfigsSuite) TestAConfigNamingASandboxNobodyRunsIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "sandbox": "docker"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "docker")
}

func (s *ConfigsSuite) TestAConfigNamingMoreKeytermsThanAnyProviderTakesIsRefused() {
	terms := make([]string, stt.MaxKeyterms+1)
	for i := range terms {
		terms[i] = fmt.Sprintf("term-%d", i)
	}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "keyterms": terms})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "keyterms")
}

func (s *ConfigsSuite) TestAConfigRemembersWhichToolsEndUsersSee() {
	created := s.createConfig(map[string]any{"name": "support", "visible_tools": []string{"athena_*", "search"}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"visible_tools": []string{"web_search"}}, &patched))

	s.Equal([]string{"athena_*", "search"}, value(created.VisibleTools))
	s.Equal([]string{"web_search"}, value(patched.VisibleTools))
}

func (s *ConfigsSuite) TestAVisibleToolPatternThatCannotMatchIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "visible_tools": []string{"athena_[*"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "visible_tools")
}

func (s *ConfigsSuite) TestUpdatingAConfigReplacesWhatItWas() {
	created := s.createConfig(map[string]any{
		"name": "support", "llm": "llm-flow", "instructions": "be brief",
	})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "llm": "en-low-latency"}, &updated))

	s.Equal(created.Id, updated.Id, "an update keeps the id callers already hold")
	s.Equal("en-low-latency", value(updated.Llm))
	s.Nil(updated.Instructions, "a field left out of a replacement is gone from it")
}

func (s *ConfigsSuite) TestPatchingAConfigKeepsWhatWasNotSent() {
	created := s.createConfig(map[string]any{
		"name": "support", "llm": "llm-flow", "instructions": "be brief",
		"skills": []string{"think"},
	})
	policy := "---\ntype: decision_model\n---\nOnly answer questions about Acme."

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"guardrail": policy}, &patched))

	s.Equal(policy, value(patched.Guardrail))
	s.Equal("llm-flow", value(patched.Llm))
	s.Equal("be brief", value(patched.Instructions))
	s.Equal([]string{"think"}, value(patched.Skills))
}

func (s *ConfigsSuite) TestAPatchWithAGuardrailThatDoesNotParseChangesNothing() {
	created := s.createConfig(map[string]any{"name": "support", "llm": "llm-flow"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"llm": "en-low-latency", "guardrail": "---\ntype: regex\n---\nNo."})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "regex")
	var read AgentConfig
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &read))
	s.Equal("llm-flow", value(read.Llm))
}

func (s *ConfigsSuite) TestAPatchNamingAFieldConfigsDoNotHaveIsRefused() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.Equal(http.StatusBadRequest, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"guardrails": "Only answer questions about Acme."}, nil))
}

func (s *ConfigsSuite) TestAnotherAppsConfigIsNotTheirsToPatch() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
			map[string]any{"instructions": "mine now"}, nil)
	})
}

func (s *ConfigsSuite) TestOnlyTheAppsOwnBackendMayPatchAConfig() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
			map[string]any{"instructions": "be brief"}, nil)
	})
}

func (s *ConfigsSuite) TestADeletedConfigCannotBeUsedAgain() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+created.Id, nil, nil))
	s.Equal(http.StatusNotFound,
		s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, nil))

	// The name is free again, which is what makes deleting one usable rather than final.
	s.createConfig(map[string]any{"name": "support"})
}

func (s *ConfigsSuite) TestAnUnknownAgentConfigErrorContainsTheConfigID() {
	missing := s.utils.uuid()

	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/configs/"+missing, nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(fmt.Sprintf("the agent config with ID %q does not exist", missing), failure)
}

func (s *ConfigsSuite) TestAnAgentConfigOfAnotherCustomerIsReportedAsMissing() {
	created := s.createConfig(map[string]any{"name": "support"})
	s.useApp(s.data.createApp())

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "be brief"})

	s.Equal(http.StatusNotFound, status)
	s.Equal(fmt.Sprintf("the agent config with ID %q does not exist", created.Id), failure)
}

func (s *ConfigsSuite) TestAnUnknownSkillErrorContainsTheSkillID() {
	missing := s.utils.uuid()

	status, failure := s.serverClient.failure(http.MethodDelete, "/v1/agents/skills/"+missing, nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(fmt.Sprintf("the skill with ID %q does not exist", missing), failure)
}

func (s *ConfigsSuite) TestAnotherAppsConfigIsNotFound() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, nil)
	})
}

func (s *ConfigsSuite) TestOnlyTheAppsOwnBackendMayStoreAConfig() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "config-" + s.utils.uuid()}, nil)
	})
}

func (s *ConfigsSuite) TestASkillIsStoredAndListed() {
	config := s.createConfig(map[string]any{"name": "support"})

	var created Skill
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/skills",
		map[string]any{
			"config_id": config.Id,
			"name":      "refund", "description": "work out what a caller is owed",
			"instructions": "Read the order and the policy, then say what to refund.",
			"deadline_ms":  20_000,
		}, &created))
	s.EqualValues(20_000, value(created.DeadlineMs))

	var listed []Skill
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/skills", nil, &listed))
	s.Require().Len(listed, 1)
	s.Equal("refund", listed[0].Name)
}

func (s *ConfigsSuite) TestASkillWithoutADescriptionIsRefused() {
	// The description is the whole of how the fast model decides when to hand work over,
	// so a skill without one would never be reached for.
	config := s.createConfig(map[string]any{"name": "support"})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/skills", map[string]any{
		"config_id": config.Id, "name": "refund", "description": "", "instructions": "work it out",
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "description")
}

func (s *ConfigsSuite) TestASkillBelongingToNoConfigIsRefused() {
	// A skill is not shared: it is one config's, so an unnamed config is a skill nothing
	// would ever reach for.
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/skills",
		map[string]any{"name": "refund", "description": "work it out", "instructions": "read the policy"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "config")
}

// createConfig stores a config the router must accept.
func (s *ConfigsSuite) createConfig(body map[string]any) AgentConfig {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated,
		s.serverClient.do(http.MethodPost, "/v1/agents/configs", body, &created))
	return created
}

func (s *ConfigsSuite) TestAConfigsBindingsAreReadBackExactlyAsTheyWereWritten() {
	bindings := []map[string]any{fixedLinear("crm", s.connection("")), sessionSlack("inbox")}
	created := s.createConfig(map[string]any{"name": "support", "connectors": bindings})

	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+created.Id, nil)
	s.Require().Equal(http.StatusOK, status)
	var read struct {
		Connectors json.RawMessage `json:"connectors"`
	}
	s.Require().NoError(json.Unmarshal(raw, &read))
	written, err := json.Marshal(bindings)
	s.Require().NoError(err)
	s.JSONEq(string(written), string(read.Connectors))
}

// readConnectors is a config's bindings as GET answers them, and as its row stores them.
func (s *ConfigsSuite) readConnectors(id string) (json.RawMessage, string) {
	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+id, nil)
	s.Require().Equal(http.StatusOK, status)
	var read struct {
		Connectors json.RawMessage `json:"connectors"`
	}
	s.Require().NoError(json.Unmarshal(raw, &read))
	var stored string
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT connectors::text FROM agent_configs WHERE id = ?", id).Scan(&stored))
	return read.Connectors, stored
}

func (s *ConfigsSuite) TestABindingsPolicyIsReadBackExactlyAsItWasWritten() {
	speaking := sessionSlack("inbox")
	speaking["policy"] = map[string]any{"pre_speech": "Let me look in Slack.", "on_interrupt": "wait", "cancellable": false}
	waiting := fixedLinear("crm", s.connection(""))
	waiting["policy"] = map[string]any{"on_interrupt": "cancel"}
	bindings := []map[string]any{speaking, waiting}

	created := s.createConfig(map[string]any{"name": "support", "connectors": bindings})

	read, _ := s.readConnectors(created.Id)
	written, err := json.Marshal(bindings)
	s.Require().NoError(err)
	s.JSONEq(string(written), string(read))
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	cancellable := false
	s.Equal(&store.BindingPolicy{PreSpeech: "Let me look in Slack.", OnInterrupt: store.InterruptWait, Cancellable: &cancellable},
		stored.Connectors[0].Policy)
	s.Equal(&store.BindingPolicy{OnInterrupt: store.InterruptCancel}, stored.Connectors[1].Policy)
}

func (s *ConfigsSuite) TestAPatchSetsABindingsPolicy() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})
	patched := sessionSlack("inbox")
	patched["policy"] = map[string]any{"on_interrupt": "wait"}

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{patched}}, nil))

	read, _ := s.readConnectors(created.Id)
	written, err := json.Marshal([]map[string]any{patched})
	s.Require().NoError(err)
	s.JSONEq(string(written), string(read))
}

func (s *ConfigsSuite) TestAPolicyTheSchemaCannotHoldIsRefused() {
	for name, policy := range map[string]map[string]any{
		"an on_interrupt that is neither cancel nor wait": {"on_interrupt": "ignore"},
		"an empty pre_speech":                             {"pre_speech": ""},
		"cancellable that is not a boolean":               {"cancellable": "no"},
	} {
		s.Run(name, func() {
			binding := sessionSlack("inbox")
			binding["policy"] = policy

			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": "support", "connectors": []map[string]any{binding}})

			s.Equal(http.StatusBadRequest, status)
			s.Contains(failure, "policy")
		})
	}
}

func (s *ConfigsSuite) TestABindingWithoutAPolicyIsStoredAndReadAsBefore() {
	// No policy key on the wire or in the row: what a binding was before policies existed.
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	read, stored := s.readConnectors(created.Id)

	s.NotContains(string(read), "policy")
	s.NotContains(stored, "policy")
}

func (s *ConfigsSuite) TestAConfigWithoutBindingsShowsNone() {
	created := s.createConfig(map[string]any{"name": "support"})

	s.Nil(created.Connectors)
}

func (s *ConfigsSuite) TestABindingToAConnectorThatDoesNotExistIsRefusedByName() {
	binding := sessionSlack("crm")
	binding["connector_id"] = "custom_nothing_here"

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "custom_nothing_here")
}

func (s *ConfigsSuite) TestABindingToTheAppsOwnCustomConnectorIsStored() {
	id := s.customConnector(s.serverClient)
	binding := sessionSlack("crm")
	binding["connector_id"] = id

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Require().Len(value(created.Connectors), 1)
	s.Equal(id, value(created.Connectors)[0].ConnectorId)
}

func (s *ConfigsSuite) TestABindingToAnotherAppsCustomConnectorIsRefused() {
	id := s.customConnector(s.data.backendOfAnotherApp())
	binding := sessionSlack("crm")
	binding["connector_id"] = id

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, id)
}

func (s *ConfigsSuite) TestAFixedBindingToAUsersConnectionIsRefused() {
	connection := s.connection(s.utils.uuid())

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{fixedLinear("crm", connection)}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `"crm"`)
	s.Contains(failure, "belongs to a user: set connection.type to session")
}

func (s *ConfigsSuite) TestAFixedBindingToAnotherAppsConnectionIsRefused() {
	mine := s.app
	s.useApp(s.data.createApp())
	theirs := s.connection("")
	s.useApp(mine)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{fixedLinear("crm", theirs)}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, theirs)
}

func (s *ConfigsSuite) TestAFixedBindingToADeletedConnectionIsRefused() {
	connection := s.connection("")
	s.Require().NoError(s.store.ConnectorConnections.Delete(context.Background(), s.customerID(), connection))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{fixedLinear("crm", connection)}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, connection)
}

func (s *ConfigsSuite) TestAFixedBindingNeedsAConnection() {
	binding := fixedLinear("crm", "")
	binding["connection"] = map[string]any{"type": "fixed"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "connection_id")
}

func (s *ConfigsSuite) TestASessionBindingCannotNameItsConnection() {
	binding := sessionSlack("inbox")
	binding["connection"] = map[string]any{"type": "session", "connection_id": s.connection(s.utils.uuid())}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `"inbox"`)
}

func (s *ConfigsSuite) TestABindingChosenNeitherFixedNorPerSessionIsRefused() {
	binding := sessionSlack("inbox")
	binding["connection"] = map[string]any{"type": "shared"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "shared")
}

func (s *ConfigsSuite) TestAnAliasHoldingTheToolSeparatorIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("team__inbox")}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "__")
}

func (s *ConfigsSuite) TestAnAliasThatIsNotLowercaseIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("Inbox")}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "Inbox")
}

func (s *ConfigsSuite) TestAnAliasOfSixtyThreeCharactersIsTheLongest() {
	longest := "a" + strings.Repeat("b", 62)

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack(longest)}})
	s.Equal(longest, value(created.Connectors)[0].Name)

	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "other", "connectors": []map[string]any{sessionSlack(longest + "c")}})
	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestTwoBindingsWithOneAliasAreRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "connectors": []map[string]any{sessionSlack("inbox"), sessionSlack("inbox")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `"inbox"`)
}

func (s *ConfigsSuite) TestADigestThatIsNotASHA256IsRefused() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{{"name": "search", "schema_digest": toolDigest[:63]}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "schema_digest")
}

func (s *ConfigsSuite) TestAToolGrantedTwiceIsRefused() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{
		{"name": "search", "schema_digest": toolDigest}, {"name": "search", "schema_digest": toolDigest},
	}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `has the tool "search" more than once`)
}

// TestASessionBindingMayGrantAToolByNameAlone: its connection is each person's own, so the
// digest is pinned per connection on first use, and the config is read back without one.
func (s *ConfigsSuite) TestASessionBindingMayGrantAToolByNameAlone() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{{"name": slackReadTool}, {"name": "slack_search_users", "schema_digest": toolDigest}}

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal([]ConnectorToolGrant{{Name: slackReadTool}, {Name: "slack_search_users", SchemaDigest: toolDigest}},
		value(s.read(created.Id).Connectors)[0].Tools)
}

// TestAFixedBindingCannotGrantAToolByNameAlone: its connection is the app's own, whose tools
// the developer lists and grants at their digests.
func (s *ConfigsSuite) TestAFixedBindingCannotGrantAToolByNameAlone() {
	binding := fixedLinear("inbox", s.connection(""))
	binding["tools"] = []map[string]any{{"name": "search"}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the fixed connector binding "inbox" has the tool "search" with no schema_digest`)
}

// leftOutSQL is the refusal of a Metabase binding granting execute_sql: revision 2 of
// providers/metabase.yaml says it needs agent:sql:run, which its scopes.list never asks for.
const leftOutSQL = `the connector "metabase" does not request the scopes "agent:sql:run" that the tool "execute_sql" ` +
	`of the connector binding "metabase" needs`

func (s *ConfigsSuite) TestASessionBindingGrantingAToolItsConnectorLeavesOutIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "connectors": []map[string]any{sessionMetabase("search", "execute_sql")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, leftOutSQL)
}

func (s *ConfigsSuite) TestAFixedBindingGrantingAToolItsConnectorLeavesOutIsRefused() {
	binding := fixedLinear("metabase", s.connectionTo("metabase", ""))
	binding["connector_id"] = "metabase"
	binding["tools"] = []map[string]any{{"name": "execute_sql", "schema_digest": toolDigest}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, leftOutSQL)
}

// TestAGrantIsJudgedByTheMCPSourceAlone: a source of another kind carrying a rule for the
// tool does not leave it out, as the mcp source's filter reads the mcp source only.
func (s *ConfigsSuite) TestAGrantIsJudgedByTheMCPSourceAlone() {
	manifest := core.Manifest{ToolSources: []core.SourceRule{
		{Kind: "rest", Tools: []core.ToolRule{{Name: "execute_sql", NeedsScopes: []string{"agent:sql:run"}}}},
		{Kind: core.SourceKindMCP},
	}}
	binding := AgentConnectorBinding{Name: "metabase", ConnectorId: "metabase", Tools: []ConnectorToolGrant{{Name: "execute_sql"}}}

	complaint, ok := leftOutGrant(binding, manifest)

	s.True(ok, complaint)
}

// TestAGrantOfAToolWhoseScopeAnAskedScopeCoversIsStored: scopes.list asks for agent:sql:all,
// which the manifest says covers the agent:sql:run execute_sql needs, so a consent grants it.
func (s *ConfigsSuite) TestAGrantOfAToolWhoseScopeAnAskedScopeCoversIsStored() {
	manifest := core.Manifest{
		Scopes:      core.ScopePolicy{List: []string{"agent:sql:all"}, CoveredBy: map[string][]string{"agent:sql:run": {"agent:sql:all"}}},
		ToolSources: []core.SourceRule{{Kind: core.SourceKindMCP, Tools: []core.ToolRule{{Name: "execute_sql", NeedsScopes: []string{"agent:sql:run"}}}}},
	}
	binding := AgentConnectorBinding{Name: "metabase", ConnectorId: "metabase", Tools: []ConnectorToolGrant{{Name: "execute_sql"}}}

	complaint, ok := leftOutGrant(binding, manifest)
	s.True(ok, complaint)

	manifest.Scopes.CoveredBy = nil
	complaint, ok = leftOutGrant(binding, manifest)
	s.False(ok)
	s.Contains(complaint, `does not request the scopes "agent:sql:run"`)
}

// TestAGrantOnAConnectorWithNoMCPSourceIsStored: linq, slack_bot, whatsapp and telnyx have
// no mcp source, so no filter leaves a tool out and the grant is not refused.
func (s *ConfigsSuite) TestAGrantOnAConnectorWithNoMCPSourceIsStored() {
	manifest := core.Manifest{ToolSources: []core.SourceRule{{Kind: "rest"}}}
	binding := AgentConnectorBinding{Name: "chat", ConnectorId: "linq", Tools: []ConnectorToolGrant{{Name: "send"}}}

	complaint, ok := leftOutGrant(binding, manifest)

	s.True(ok, complaint)
}

func (s *ConfigsSuite) TestReplacingOrPatchingInAToolTheConnectorLeavesOutIsRefused() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{sessionMetabase("execute_sql")}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, leftOutSQL)

	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sessionMetabase("execute_sql")}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, leftOutSQL)

	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

// TestABindingGrantingOnlyToolsItsConnectorOffersIsStored is the control: the same bindings
// without execute_sql are stored, as on the base b7cea98f.
func (s *ConfigsSuite) TestABindingGrantingOnlyToolsItsConnectorOffersIsStored() {
	fixed := fixedLinear("analytics", s.connectionTo("metabase", ""))
	fixed["connector_id"] = "metabase"
	fixed["tools"] = []map[string]any{{"name": "search", "schema_digest": toolDigest}}

	created := s.createConfig(map[string]any{
		"name": "support", "connectors": []map[string]any{fixed, sessionMetabase("search")},
	})

	got := value(s.read(created.Id).Connectors)
	s.Require().Len(got, 2)
	s.Equal([]ConnectorToolGrant{{Name: "search", SchemaDigest: toolDigest}}, got[0].Tools)
	s.Equal([]ConnectorToolGrant{{Name: "search"}}, got[1].Tools)
}

// TestAPatternBindingToAConnectorThatLeavesToolsOutIsStored: a pattern matches only the tools
// the connector lists, so it never grants one left out.
func (s *ConfigsSuite) TestAPatternBindingToAConnectorThatLeavesToolsOutIsStored() {
	binding := sessionMetabase()
	binding["tool_patterns"] = []string{"*"}

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal([]string{"*"}, value(value(s.read(created.Id).Connectors)[0].ToolPatterns))
}

// TestAnEmptyToolPatternsListIsRefused: tool_patterns [] is not a grant of every tool.
// The field requires at least one pattern, on create, replace, patch and sync.
func (s *ConfigsSuite) TestAnEmptyToolPatternsListIsRefused() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{}
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "patterned", "connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected array length >= 1")

	status, failure = s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected array length >= 1")

	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected array length >= 1")

	status, failure = s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "synced", "hash": "v1", "connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected array length >= 1")

	kept := value(s.read(created.Id).Connectors)[0]
	s.Nil(kept.ToolPatterns)
	s.Equal([]ConnectorToolGrant{{Name: slackReadTool, SchemaDigest: toolDigest}}, kept.Tools)
}

func (s *ConfigsSuite) TestPatternsAndToolsTogetherAreRefused() {
	binding := sessionSlack("inbox")
	binding["tool_patterns"] = []string{"*"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "has tool_patterns and tools: set only one of them")
}

func (s *ConfigsSuite) TestAToolPatternThatCannotMatchIsRefused() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"["}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector binding "inbox" has an incorrect tool name or pattern in tool_patterns`)
}

func (s *ConfigsSuite) TestMoreThan128ToolPatternsAreRefused() {
	patterns := make([]string, 129)
	for index := range patterns {
		patterns[index] = "search"
	}
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = patterns

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "128")
}

func (s *ConfigsSuite) TestAFixedBindingWithPatternsAndNoDigestsIsAccepted() {
	binding := fixedLinear("inbox", s.connection(""))
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"search", "linear_*"}
	binding["require_approval"] = []string{"search", "linear_*"}

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	got := value(s.read(created.Id).Connectors)[0]
	s.Empty(got.Tools)
	s.Equal([]string{"search", "linear_*"}, value(got.ToolPatterns))
}

func (s *ConfigsSuite) TestGetAndListAnswerToolPatterns() {
	binding := sessionSlack("inbox")
	binding["tools"] = []map[string]any{}
	binding["tool_patterns"] = []string{"*"}
	binding["require_approval"] = []string{"*"}
	created := s.createConfig(map[string]any{"name": "patterned", "connectors": []map[string]any{binding}})

	s.Equal([]string{"*"}, value(value(s.read(created.Id).Connectors)[0].ToolPatterns))
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs?name=patterned", nil, &listed))
	s.Require().NotEmpty(listed)
	s.Equal([]string{"*"}, value(value(listed[0].Connectors)[0].ToolPatterns))
}

func (s *ConfigsSuite) TestPutAndPatchStoreToolPatterns() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})
	put := sessionSlack("inbox")
	put["tools"] = []map[string]any{}
	put["tool_patterns"] = []string{"search_*"}
	put["require_approval"] = []string{"search_*"}

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{put}}, nil))
	s.Equal([]string{"search_*"}, value(value(s.read(created.Id).Connectors)[0].ToolPatterns))

	patched := sessionSlack("crm")
	patched["tools"] = []map[string]any{}
	patched["tool_patterns"] = []string{"*"}
	patched["require_approval"] = []string{"*"}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{patched}}, nil))

	got := value(s.read(created.Id).Connectors)[0]
	s.Equal("crm", got.Name)
	s.Equal([]string{"*"}, value(got.ToolPatterns))
}

// TestABindingWithOnlyToolsIsAnsweredWithoutToolPatterns is the control for the answer.
// On e70351d4 a tools-only binding's GET body has no tool_patterns key: the field did not
// exist. A binding that still grants tools by name is answered the same way.
func (s *ConfigsSuite) TestABindingWithOnlyToolsIsAnsweredWithoutToolPatterns() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	status, raw := s.serverClient.call(http.MethodGet, "/v1/agents/configs/"+created.Id, nil)

	s.Require().Equal(http.StatusOK, status)
	s.NotContains(string(raw), "tool_patterns")
	s.Equal([]ConnectorToolGrant{{Name: slackReadTool, SchemaDigest: toolDigest}}, value(s.read(created.Id).Connectors)[0].Tools)
}

func (s *ConfigsSuite) TestThirtySecondsIsTheLongestATimeoutMayBe() {
	binding := sessionSlack("inbox")
	binding["timeout_ms"] = 30000
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})
	s.Equal(30000, value(value(created.Connectors)[0].TimeoutMs))

	binding["timeout_ms"] = 30001
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "other", "connectors": []map[string]any{binding}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "timeout_ms")
}

func (s *ConfigsSuite) TestATimeoutOfNothingIsRefused() {
	binding := sessionSlack("inbox")
	binding["timeout_ms"] = 0

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "timeout_ms")
}

func (s *ConfigsSuite) TestUpdatingAConfigWithoutItsBindingsKeepsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "instructions": "be brief"}, &updated))

	s.Equal(created.Connectors, updated.Connectors)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestUpdatingAConfigWithNoBindingsClearsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	var updated AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{}}, &updated))

	s.Nil(updated.Connectors)
	s.Nil(s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestPatchingAConfigWithoutItsBindingsKeepsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	var patched AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "be brief"}, &patched))

	s.Equal(created.Connectors, patched.Connectors)
	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestPatchingAConfigWithNoBindingsClearsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{}}, nil))

	s.Nil(s.read(created.Id).Connectors)
}

// A null is read as left out, as it is for every field of a patch: Huma skips a null
// optional property before validating it, and Go decodes it to the nil a missing one is.
func (s *ConfigsSuite) TestPatchingBindingsToNullKeepsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": nil}, nil))

	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestUpdatingBindingsToNullKeepsThem() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": nil}, nil))

	s.Equal(created.Connectors, s.read(created.Id).Connectors)
}

func (s *ConfigsSuite) TestPatchingBindingsReplacesTheOnesStored() {
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox")}})
	connection := s.connection("")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{fixedLinear("crm", connection)}}, nil))

	bindings := value(s.read(created.Id).Connectors)
	s.Require().Len(bindings, 1)
	s.Equal("crm", bindings[0].Name)
	s.Equal(connection, value(bindings[0].Connection.ConnectionId))
}

func (s *ConfigsSuite) TestPatchingAFixedBindingToAUsersConnectionIsRefused() {
	created := s.createConfig(map[string]any{"name": "support"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{fixedLinear("crm", s.connection(s.utils.uuid()))}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "belongs to a user: set connection.type to session")
	s.Nil(s.read(created.Id).Connectors)
}

// toolDigest is a schema_digest of the right shape. Nothing in these suites discovers the
// tools it would pin.
var toolDigest = strings.Repeat("ab", 32)

// slackReadTool is a tool slack.yaml lists in read_only_tools. Slack is sensitive, so a binding
// that grants a tool outside that list is refused unless it holds the tool in require_approval.
const slackReadTool = "slack_search_public"

// fixedLinear binds Linear, which takes app and user connections, through a connection named in
// the config. It grants a tool linear.yaml lists in read_only_tools, so it may sit beside slack.
func fixedLinear(alias, connectionID string) map[string]any {
	return map[string]any{
		"name": alias, "connector_id": "linear",
		"connection": map[string]any{"type": "fixed", "connection_id": connectionID},
		"tools":      []map[string]any{{"name": "list_comments", "schema_digest": toolDigest}},
		"required":   true, "timeout_ms": 5000,
	}
}

// sessionSlack binds Slack through the connection a session's end user picks.
func sessionSlack(alias string) map[string]any {
	return map[string]any{
		"name": alias, "connector_id": "slack",
		"connection": map[string]any{"type": "session"},
		"tools":      []map[string]any{{"name": slackReadTool, "schema_digest": toolDigest}},
		"required":   false,
	}
}

// sessionMetabase binds Metabase through the connection a session's end user picks,
// granting tools by name.
func sessionMetabase(tools ...string) map[string]any {
	binding := sessionSlack("metabase")
	binding["connector_id"] = "metabase"
	grants := []map[string]any{}
	for _, tool := range tools {
		grants = append(grants, map[string]any{"name": tool})
	}
	binding["tools"] = grants
	return binding
}

// connection stores a Linear connection of the suite's app through the store and returns its id. It
// is the app's own when owner is empty, and that user's otherwise.
func (s *ConfigsSuite) connection(owner string) string {
	return s.connectionTo("linear", owner)
}

// connectionTo is connection to another built-in connector.
func (s *ConfigsSuite) connectionTo(connectorID, owner string) string {
	ctx := context.Background()
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, s.customerID(), connectorID)
	s.Require().NoError(err)
	connection := &store.ConnectorConnection{
		CustomerID: s.customerID(), ConnectorID: definition.ID, DefinitionRevision: definition.Revision,
		OwnerType: store.OwnerApp, AuthScheme: "oauth2_code",
	}
	if owner != "" {
		connection.OwnerType, connection.OwnerID = store.OwnerUser, owner
	}
	s.Require().NoError(s.store.ConnectorConnections.Insert(ctx, s.connectors, connection))
	return connection.ID
}

// customConnector defines a custom MCP connector as the app behind backend, and returns
// its id.
func (s *ConfigsSuite) customConnector(backend *testClient) string {
	id := "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.Require().Equal(http.StatusOK, backend.do(http.MethodPost, "/v1/agents/connectors", map[string]any{
		"id": id, "name": "Our CRM", "endpoint": "https://8.8.8.8/mcp", "schemes": []string{"oauth2_code"},
		"client": map[string]any{"registration": []string{"dcr"}},
	}, nil))
	return id
}

// read is a config as GET returns it.
func (s *ConfigsSuite) read(id string) AgentConfig {
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+id, nil, &read))
	return read
}

func (s *ConfigsSuite) TestAnAliasEndingInAnUnderscoreIsRefused() {
	// a_ and search would be offered as a___search, which splits back as a and _search.
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("a_")}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "connectors[0].name: a_")
}

func (s *ConfigsSuite) TestAFixedBindingThroughAnotherConnectorsConnectionIsRefused() {
	slack := s.connectionTo("slack", "")
	binding := fixedLinear("crm", slack)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "linear")
	s.Contains(failure, slack)
}

func (s *ConfigsSuite) TestABindingWithANullToolsListIsRefused() {
	binding := sessionSlack("inbox")
	binding["tools"] = nil

	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestMoreBindingsThanAConfigMayHoldAreRefused() {
	bindings := make([]map[string]any, 0, 65)
	for index := range 65 {
		bindings = append(bindings, sessionSlack(fmt.Sprintf("inbox-%d", index)))
	}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": bindings})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "64")
}

func (s *ConfigsSuite) TestMoreToolsThanABindingMayGrantAreRefused() {
	tools := make([]map[string]any, 0, 129)
	for index := range 129 {
		tools = append(tools, map[string]any{"name": fmt.Sprintf("tool-%d", index), "schema_digest": toolDigest})
	}
	binding := sessionSlack("inbox")
	binding["tools"] = tools

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "128")
}

func (s *ConfigsSuite) TestABindingWithoutAToolsListIsRefusedOnCreateAsOnPatch() {
	binding := sessionSlack("inbox")
	delete(binding, "tools")
	created := s.createConfig(map[string]any{"name": "support"})

	created400, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "other", "connectors": []map[string]any{binding}})
	patched400, _ := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, created400)
	s.Equal(http.StatusBadRequest, patched400)
}

// sessionGitHub binds GitHub, whose manifest has a sandbox block (GITHUB_TOKEN), through the
// connection a session's end user picks, granting no tools by name. sandbox sets the binding's
// sandbox key; false leaves it out, as a client written before it existed does.
func sessionGitHub(alias string, sandbox bool) map[string]any {
	binding := map[string]any{
		"name": alias, "connector_id": "github",
		"connection": map[string]any{"type": "session"},
		"tools":      []map[string]any{},
	}
	if sandbox {
		binding["sandbox"] = true
	}
	return binding
}

func (s *ConfigsSuite) TestAGitHubSandboxBindingIsStoredAndReadBack() {
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true)}})

	s.Require().Len(value(created.Connectors), 1)
	s.True(value(created.Connectors)[0].Sandbox)
	read, stored := s.readConnectors(created.Id)
	s.JSONEq(`[{"name":"code","connector_id":"github","connection":{"type":"session"},"tools":[],"required":false,"sandbox":true}]`, string(read))
	s.JSONEq(`[{"name":"code","connector_id":"github","connection":{"type":"session"},"tools":[],"required":false,"sandbox":true}]`, stored)
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs?name=builder", nil, &listed))
	s.Require().Len(listed, 1)
	s.True(value(listed[0].Connectors)[0].Sandbox)
}

// TestABindingWithoutSandboxIsReadAsOnTheBase is the control: the GET answer and the row are
// what the base, a8181c43b, answered and stored for the same request (pr-w13-bind/author-1.md,
// «Control probe»).
func (s *ConfigsSuite) TestABindingWithoutSandboxIsReadAsOnTheBase() {
	code := sessionGitHub("code", false)
	code["tool_patterns"] = []string{"*"}
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{code}})

	read, stored := s.readConnectors(created.Id)

	s.Equal(`[{"name":"code","connector_id":"github","connection":{"type":"session"},"tools":[],"tool_patterns":["*"],"required":false}]`, string(read))
	s.Equal(`[{"name": "code", "tools": [], "required": false, "connection": {"type": "session"}, "connector_id": "github", "tool_patterns": ["*"]}]`, stored)
}

func (s *ConfigsSuite) TestASandboxBindingToAConnectorWithoutASandboxBlockIsRefused() {
	slack := sessionSlack("inbox")
	slack["sandbox"] = true

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "builder", "sandbox": "daytona", "connectors": []map[string]any{slack}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector "slack" of the connector binding "inbox" has no sandbox access`)
}

func (s *ConfigsSuite) TestASandboxBindingInAConfigWithoutASandboxIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "builder", "connectors": []map[string]any{sessionGitHub("code", true)}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the agent config has no sandbox for the connector binding "code"`)
}

func (s *ConfigsSuite) TestTwoSandboxBindingsGivingTheSandboxOneEnvVarAreRefused() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true), sessionGitHub("docs", true)},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector bindings "code" and "docs" both give the sandbox the variable`)
	s.Contains(failure, "GITHUB_TOKEN")
}

// TestTwoSandboxBindingsToDifferentConnectorsGivingOneEnvVarAreRefused: the clash is on the env
// var the sandbox holds, not on the connector, so a custom connector naming GITHUB_TOKEN clashes
// with github.
func (s *ConfigsSuite) TestTwoSandboxBindingsToDifferentConnectorsGivingOneEnvVarAreRefused() {
	manifest := s.customGitHub()
	custom := sessionGitHub("docs", true)
	custom["connector_id"] = manifest.ID

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true), custom},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector bindings "code" and "docs" both give the sandbox the variable`)
	s.Contains(failure, "GITHUB_TOKEN")
}

func (s *ConfigsSuite) TestTwoBindingsToOneConnectorMayHaveSandboxOnOne() {
	docs := sessionGitHub("docs", false)
	docs["tool_patterns"] = []string{"*"}
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true), docs}})

	s.Len(value(created.Connectors), 2)
}

// TestReplacingAConfigWithoutItsSandboxRefusesTheSandboxBindingItKeeps: a replace that leaves
// connectors out keeps the bindings stored, and a sandbox binding needs the sandbox it drops.
func (s *ConfigsSuite) TestReplacingAConfigWithoutItsSandboxRefusesTheSandboxBindingItKeeps() {
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionGitHub("code", true)}})

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "builder"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the agent config has no sandbox for the connector binding "code"`)
	s.Equal(Daytona, value(s.read(created.Id).Sandbox))
}

func (s *ConfigsSuite) TestPatchingASandboxBindingOntoAConfigWithoutASandboxIsRefused() {
	created := s.createConfig(map[string]any{"name": "builder"})

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sessionGitHub("code", true)}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the agent config has no sandbox for the connector binding "code"`)
	s.Nil(s.read(created.Id).Connectors)
}

// sandboxedInternalConnector stores an internal connector that gives a sandbox a variable, and
// returns its ID. Only an app with internal_connectors sees it.
func (s *RouterSuite) sandboxedInternalConnector() string {
	return s.customGitHub(func(manifest *core.Manifest) { manifest.Internal = true }).ID
}

// customGitHub stores the app's own copy of the github connector under a new custom_ ID, after
// each edit has changed the manifest, and returns the stored manifest.
func (s *RouterSuite) customGitHub(edits ...func(*core.Manifest)) core.Manifest {
	source, err := providers.FS.ReadFile("github.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(source)
	s.Require().NoError(err)
	manifest.ID = "custom_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	for _, edit := range edits {
		edit(&manifest)
	}
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return manifest
}

// sandboxBindingTo is a session binding named "code" to connector, with sandbox set.
func sandboxBindingTo(connector string) map[string]any {
	binding := sessionGitHub("code", true)
	binding["connector_id"] = connector
	return binding
}

// configKeepingASandboxBindingToAConnectorTheAppNoLongerSees stores a config with a sandbox binding
// to an internal connector. It then removes internal_connectors from the app.
func (s *ConfigsSuite) configKeepingASandboxBindingToAConnectorTheAppNoLongerSees() AgentConfig {
	s.useInternalApp()
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sandboxBindingTo(s.sandboxedInternalConnector())}})
	s.dropInternalConnectors()
	return created
}

// unknownBindingConnector is the refusal of a sent binding named "code" whose connector the app
// cannot see, the same for a connector nobody defined.
func unknownBindingConnector(connector string) string {
	return `the connector "` + connector + `" of the connector binding "code" does not exist: ` +
		"grant a function of an SDK or a worker in a tool group under tools"
}

// A save that keeps a sandbox binding to a connector the app cannot see goes through, and the
// binding stays as stored. The other checks of a kept binding skip it too, and a session leaves
// it out.
func (s *ConfigsSuite) TestPatchingAConfigThatKeepsASandboxBindingToAConnectorTheAppNoLongerSeesKeepsTheBinding() {
	created := s.configKeepingASandboxBindingToAConnectorTheAppNoLongerSees()

	s.patch(created.Id, map[string]any{"instructions": "Be brief."})

	read := s.read(created.Id)
	s.Equal("Be brief.", value(read.Instructions))
	s.Equal(created.Connectors, read.Connectors)
}

func (s *ConfigsSuite) TestReplacingAConfigThatKeepsASandboxBindingToAConnectorTheAppNoLongerSeesKeepsTheBinding() {
	created := s.configKeepingASandboxBindingToAConnectorTheAppNoLongerSees()

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "builder", "sandbox": "daytona", "instructions": "Be brief."}, nil))

	read := s.read(created.Id)
	s.Equal("Be brief.", value(read.Instructions))
	s.Equal(created.Connectors, read.Connectors)
}

// A kept binding to a connector the app cannot see does not stop the sandbox check of a later kept
// binding: the later one still answers 400 when its connector lost the sandbox block.
func (s *ConfigsSuite) TestPatchingAConfigThatKeepsASandboxBindingToAConnectorTheAppNoLongerSeesStillChecksTheNextBinding() {
	s.useInternalApp()
	hidden := s.sandboxedInternalConnector()
	manifest := s.customGitHub(func(manifest *core.Manifest) { manifest.Sandbox.Env = "DOCS_TOKEN" })
	docs := sessionGitHub("docs", true)
	docs["connector_id"] = manifest.ID
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sandboxBindingTo(hidden), docs}})
	s.dropInternalConnectors()
	manifest.Revision++
	manifest.Sandbox = nil
	_, err := s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be brief."})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the connector "`+manifest.ID+`" of the connector binding "docs" has no sandbox access`)
}

// The control: when the store fails to read the connector of a kept sandbox binding, the save
// answers 500 and stores nothing. Only a connector the app cannot see is skipped.
func (s *ConfigsSuite) TestPatchingAConfigWhoseKeptSandboxBindingConnectorCannotBeReadAnswersInternalError() {
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sandboxBindingTo(s.customGitHub().ID)}})
	s.failFirstQueries(definitionsTable, 1)

	status, payload := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"instructions": "Be brief."})

	s.Equal(http.StatusInternalServerError, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(internalFailure, answered.Error)
	s.Nil(s.read(created.Id).Instructions)
}

// A sandbox binding the save sends to a connector the app cannot see is refused with the 400 of a
// connector nobody defined, and nothing is stored.
func (s *ConfigsSuite) TestPatchingInASandboxBindingToAConnectorTheAppNoLongerSeesIsRefusedAsAnUnknownOne() {
	s.useInternalApp()
	connector := s.sandboxedInternalConnector()
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona"})
	s.dropInternalConnectors()
	nobody := s.nobodysConnector()

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sandboxBindingTo(connector)}})
	unknownStatus, unknownFailure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sandboxBindingTo(nobody)}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownBindingConnector(connector), failure)
	s.Equal(http.StatusBadRequest, unknownStatus)
	s.Equal(unknownBindingConnector(nobody), unknownFailure)
	s.Nil(s.read(created.Id).Connectors)
}

// The control: the same save with the connector still visible goes through.
func (s *ConfigsSuite) TestPatchingAConfigThatKeepsASandboxBindingToAConnectorTheAppSeesIsStored() {
	s.useInternalApp()
	created := s.createConfig(map[string]any{"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sandboxBindingTo(s.sandboxedInternalConnector())}})

	s.patch(created.Id, map[string]any{"instructions": "Be brief."})

	s.Equal("Be brief.", value(s.read(created.Id).Instructions))
}

// seedConnectors seeds the built-ins as a router start does, and the internal connector that no
// router build ships, which only an app marked internal sees.
func (s *RouterSuite) seedConnectors() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), internaltest.FS))
}

// sessionInternal binds the internal connector, which internaltest marks sensitive, through the
// connection a session's end user picks, granting its read-only tool lookup.
func sessionInternal(alias string) map[string]any {
	return map[string]any{
		"name": alias, "connector_id": internaltest.ID,
		"connection": map[string]any{"type": "session"},
		"tools":      []map[string]any{{"name": "lookup"}},
	}
}

// sessionGitHubGranting is sessionGitHub granting tools by name, which github.yaml's source
// does not say only read.
func sessionGitHubGranting(alias string, tools ...string) map[string]any {
	binding := sessionGitHub(alias, false)
	granted := []map[string]any{}
	for _, tool := range tools {
		granted = append(granted, map[string]any{"name": tool})
	}
	binding["tools"] = granted
	return binding
}

// An app not marked internal cannot bind the internal connector: the answer is the one for an
// unknown connector id, and nothing is stored.
func (s *ConfigsSuite) TestAnAppNotMarkedInternalCannotBindTheInternalConnector() {
	for _, settings := range []store.AppSettings{{}, {InternalConnectors: new(false)}} {
		s.useApp(s.data.createAppAdmitting(settings))
		unknown := sessionInternal("crm")
		unknown["connector_id"] = unknownInternalID

		unknownStatus, unknownFailure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "support", "connectors": []map[string]any{unknown}})
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
			map[string]any{"name": "support", "connectors": []map[string]any{sessionInternal("crm")}})

		s.Equal(http.StatusBadRequest, status)
		s.Equal(unknownStatus, status)
		s.Equal(strings.ReplaceAll(unknownFailure, unknownInternalID, internaltest.ID), failure, "the answer for an unknown id")
		var listed []AgentConfig
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs?name=support", nil, &listed))
		s.Empty(listed, "nothing stored")
	}
}

// TestASensitiveConnectorBesideAnotherConnectorsWriteToolIsRefused is AI-1545's «Done when»: a config
// binding the internal connector and a tool that may send data out is a 400 naming both, and stores nothing.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAnotherConnectorsWriteToolIsRefused() {
	s.useInternalApp()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{sessionInternal("customers"), sessionGitHubGranting("code", "create_issue")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, `+
		`and connector binding "code" can send data out with no person's approval`)
	var listed []AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs?name=athena", nil, &listed))
	s.Empty(listed)
}

// A tool pattern grants whatever matches, so it is as outbound as a tool named.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAToolPatternBindingIsRefused() {
	s.useInternalApp()
	patterned := sessionGitHub("code", false)
	patterned["tool_patterns"] = []string{"list_*"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{patterned, sessionInternal("customers")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "code" can send data out`)
}

// A binding granting no tool offers the model nothing, so it sends nothing out, unless its
// sandbox key hands code the connector's whole API.
func (s *ConfigsSuite) TestASensitiveConnectorBesideABindingGrantingNoToolIsAcceptedUnlessItsCodeCallsTheAPI() {
	s.useInternalApp()
	// A new binding that grants nothing is refused (toollessBindingRefusal), so the config holds
	// one from before that rule, and a save of another field checks it beside the sensitive one.
	athena := s.storedWith(map[string]any{"name": "athena", "sandbox": "daytona",
		"connectors": []map[string]any{sessionInternal("customers")}},
		func(config *store.AgentConfig) {
			config.Connectors = append(config.Connectors, store.ConnectorBinding{Name: "code", ConnectorID: "github",
				Connection: store.ConnectionBinding{Type: "session"}, Tools: []store.ToolGrant{}})
		})
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+athena,
		map[string]any{"instructions": "Be brief."}, nil))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "builder", "sandbox": "daytona",
		"connectors": []map[string]any{sessionInternal("customers"), sessionGitHub("code", true)},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "code" can send data out`)
}

// whatsapp.yaml lists no source, so a binding to it offers no tool, whatever it grants.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAConnectorWithNoSourceIsAccepted() {
	s.useInternalApp()

	created := s.createConfig(map[string]any{"name": "athena",
		"connectors": []map[string]any{sessionInternal("customers"), fixedWhatsApp(s.appWhatsApp("1234567890"))}})

	s.Len(value(created.Connectors), 2)
}

// Every tool that sends data out is named, so one answer says all that has to go.
func (s *ConfigsSuite) TestASensitiveConnectorBesideSeveralOutboundToolsNamesThemAll() {
	s.useInternalApp()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
		"connectors": []map[string]any{sessionGitHubGranting("code", "create_issue"), sessionInternal("customers")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "customers" binds "`+internaltest.ID+`"`)
	s.Contains(failure, `and connector binding "code", `+
		`the sandbox's network access can send data out with no person's approval`)
}

// TestASensitiveConnectorBesideAConnectorWithOneOutboundSourceAmongSeveralIsRefused: a connector sends data
// out if any of its sources may, not only the first. Manifest.Validate accepts several sources
// and store.ConnectorDefinitions.Revise takes any manifest, so a custom connector can put a source that
// says outbound: false before one that does not.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAConnectorWithOneOutboundSourceAmongSeveralIsRefused() {
	s.useInternalApp()
	manifest := s.customGitHub(func(manifest *core.Manifest) {
		readOnly := manifest.ToolSources[0]
		readOnly.Outbound = new(false)
		manifest.ToolSources = []core.SourceRule{readOnly, manifest.ToolSources[0]}
	})
	custom := sessionGitHubGranting("code", "create_issue")
	custom["connector_id"] = manifest.ID

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{sessionInternal("customers"), custom},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "code" can send data out with no person's approval`)
}

// sessionGranting binds connectorID through the connection a session's end user picks,
// granting tools by name.
func sessionGranting(connectorID, alias string, tools ...string) map[string]any {
	binding := sessionGitHubGranting(alias, tools...)
	binding["connector_id"] = connectorID
	return binding
}

// Every tool google_drive.yaml, google_docs.yaml and bigquery.yaml list in read_only_tools
// only reads, so a binding granting only those sits beside the sensitive connector.
func (s *ConfigsSuite) TestASensitiveConnectorBesideOnlyTheReadOnlyToolsOfDriveDocsAndBigQueryIsAccepted() {
	s.useInternalApp()

	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"),
		sessionGranting("google_drive", "files", "download_file_content", "get_file_metadata",
			"get_file_permissions", "list_recent_files", "read_file_content", "search_files"),
		sessionGranting("google_docs", "docs", "read_doc"),
		sessionGranting("bigquery", "warehouse", "list_dataset_ids", "get_dataset_info", "list_table_ids",
			"get_table_info", "get_query_results", "get_job"),
	}})

	s.Len(value(created.Connectors), 4)
}

// bigquery.yaml revision 3 takes execute_sql_readonly out of read_only_tools: a SELECT can
// call a remote function, whose code may send the rows anywhere. So it is refused beside
// the sensitive connector, and accepted once the binding's require_approval holds it. The base, 8e132bd37,
// answered 201 to the refused request (ai1538-followups/pr2/author-1.md, «Control probe»).
func (s *ConfigsSuite) TestASensitiveConnectorBesideBigQuerysExecuteSQLReadonlyNeedsItsApproval() {
	s.useInternalApp()
	warehouse := sessionGranting("bigquery", "warehouse", "get_table_info", "execute_sql_readonly")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{sessionInternal("customers"), warehouse}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "warehouse" can send data out with no person's approval`)
	s.Contains(failure, `"warehouse" execute_sql_readonly`)
	warehouse["require_approval"] = []string{"execute_sql_readonly"}
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{sessionInternal("customers"), warehouse}})
	s.Len(value(created.Connectors), 2)
}

// A tool the source leaves out of read_only_tools may write, so a binding granting one beside
// tools that only read is refused, each such binding named.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAWriteToolOfDriveDocsOrBigQueryNamesEachBindingGrantingOne() {
	s.useInternalApp()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{
			sessionInternal("customers"),
			sessionGranting("google_drive", "drive_copy", "search_files", "copy_file"),
			sessionGranting("google_drive", "drive_create", "create_file"),
			sessionGranting("google_drive", "drive_read", "read_file_content"),
			sessionGranting("google_docs", "docs_update", "read_doc", "update_doc"),
			sessionGranting("bigquery", "bq_execute", "execute_sql"),
			sessionGranting("bigquery", "bq_cancel", "get_job", "cancel_job"),
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "customers" binds "`+internaltest.ID+`", whose tools read private data, `+
		`and connector binding "drive_copy", connector binding "drive_create", connector binding "docs_update", `+
		`connector binding "bq_execute", connector binding "bq_cancel" can send data out with no person's approval`)
}

// Every tool gmail.yaml, google_calendar.yaml, linear.yaml and slack.yaml list in
// read_only_tools only reads, so a binding granting only those sits beside the sensitive connector (AI-2756).
func (s *ConfigsSuite) TestASensitiveConnectorBesideOnlyTheReadOnlyToolsOfGmailCalendarLinearAndSlackIsAccepted() {
	s.useInternalApp()

	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"),
		sessionGranting("gmail", "mail", gmailReads...),
		sessionGranting("google_calendar", "calendar", "list_events", "get_event", "list_calendars",
			"suggest_time", "search_events"),
		sessionGranting("linear", "tracker", linearReads...),
		sessionGranting("linear", "tracker_renamed", linearRenamedReads...),
		sessionGranting("slack", "chat", slackReads...),
	}})

	s.Len(value(created.Connectors), 6)
}

// A tool missing from read_only_tools may send data out, such as one that writes or linear's
// extract_images, which fetches URLs from markdown the model passes. A binding that grants one is
// refused and named; a binding that grants only listed tools is accepted, and so is the same tool
// held by require_approval. When two bindings are sensitive, the message names the last one in the list.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAToolGmailCalendarLinearOrSlackLeaveOutNamesEachBindingGrantingOne() {
	s.useInternalApp()
	send := sessionGranting("gmail", "mail_send", "search_threads", "send_message")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{
			sessionInternal("customers"),
			sessionGranting("gmail", "mail_read", "search_threads", "get_thread"),
			send,
			sessionGranting("gmail", "mail_draft", "create_draft"),
			sessionGranting("google_calendar", "calendar_create", "list_events", "create_event"),
			sessionGranting("google_calendar", "calendar_respond", "respond_to_event"),
			sessionGranting("linear", "linear_save", "get_issue", "save_issue"),
			sessionGranting("linear", "linear_images", "extract_images"),
			sessionGranting("linear", "linear_images_renamed", "ExtractImages"),
			sessionGranting("linear", "linear_docs_renamed", "ListIssues", "SearchDocumentation"),
			sessionGranting("slack", "slack_send", "slack_read_channel", "slack_send_message"),
			sessionGranting("slack", "slack_schedule", "slack_schedule_message"),
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "slack_schedule" binds "slack", whose tools read private data, `+
		`and connector binding "mail_send", connector binding "mail_draft", connector binding "calendar_create", `+
		`connector binding "calendar_respond", connector binding "linear_save", connector binding "linear_images", `+
		`connector binding "linear_images_renamed", connector binding "linear_docs_renamed", `+
		`connector binding "slack_send", connector binding "slack_schedule" can send data out with no person's approval`)
	send["require_approval"] = []string{"send_message"}
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{sessionInternal("customers"), send}})
	s.Len(value(created.Connectors), 2)
}

// Gmail and Google Calendar have no golden, so this pins the tools their read_only_tools leave out
// (AI-2756): a binding that grants all of them is refused, and the 400 must name exactly these
// tools. A tool added to either list drops out of the message and fails the test.
func (s *ConfigsSuite) TestASensitiveConnectorBesideEveryToolGmailAndCalendarLeaveOutNamesExactlyThoseTools() {
	s.useInternalApp()
	gmail := gmailSends
	calendar := []string{"create_event", "update_event", "delete_event", "respond_to_event"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{
			sessionInternal("customers"),
			sessionGranting("gmail", "mail", gmail...),
			sessionGranting("google_calendar", "calendar", calendar...),
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `or add to each binding's require_approval its tools that do not only read: `+
		`"mail" `+strings.Join(gmail, ", ")+`; "calendar" `+strings.Join(calendar, ", "))
}

// linearReads and linearRenamedReads are written by hand, so a tool added to linear.yaml's read_only_tools fails
// this test until someone judges that it only reads. linear_app.yaml has the same list
// (TestLinearAppListsTheReadOnlyToolsLinearDoes).
func (s *ConfigsSuite) TestLinearsReadOnlyToolsAreExactlyTheOnesJudgedToOnlyRead() {
	linear, err := s.store.ConnectorDefinitions.Latest(s.T().Context(), s.customerID(), "linear")

	s.Require().NoError(err)
	s.ElementsMatch(slices.Concat(linearReads, linearRenamedReads), linear.Manifest.ToolSources[0].ReadOnlyTools)
}

// linearReads are the tools that only read under the names Linear's MCP server listed on 2026-11-04.
var linearReads = []string{
	"get_attachment", "list_agent_skills", "get_agent_skill", "list_comments", "list_cycles", "list_custom_views",
	"get_document", "list_documents", "get_issue", "list_issues", "list_issue_statuses", "get_issue_status",
	"list_issue_labels", "list_projects", "get_project", "list_project_labels", "list_release_pipelines",
	"list_releases", "get_release", "list_release_notes", "get_release_note", "list_milestones", "get_milestone",
	"get_notifications", "list_teams", "get_team", "get_triage_responsibility", "list_templates", "get_template",
	"list_users", "get_user", "get_workspace", "get_diff", "list_diffs", "get_diff_threads", "whoami",
	"list_customers", "list_customer_needs", "list_initiatives", "get_initiative", "list_initiative_labels",
	"get_status_updates",
}

// linearRenamedReads are the tools that only read under the names Linear's MCP server lists as of December 2026.
var linearRenamedReads = []string{
	"ListAutomationRepositories", "ListAutomations", "ListCustomerRequests", "ListCustomers", "ListCycles",
	"ListDocumentTemplates", "ListDocuments", "ListEligibleTeamsForSkillSharing", "ListInboxNotifications",
	"ListInitiativeLabels", "ListInitiativeUpdates", "ListInitiativeViews", "ListInitiativesInView",
	"ListIssueLabels", "ListIssueTemplates", "ListIssueViews", "ListIssues", "ListProjectLabels",
	"ListProjectTemplates", "ListProjectUpdates", "ListProjectViews", "ListProjects", "ListReleaseNotes",
	"ListReleasePipelines", "ListReleases", "ListReviewCriteria", "ListTeamMembers", "ListTeamResources",
	"ListTeams", "ListUserSkills", "ListUsers", "ListWorkspaceResources", "GetCurrentUser",
	"GetProjectUpdateDraft", "GetRiskAssessment", "CheckTriageResponsibility", "DescribeEntityTypes",
	"RetrieveEntities", "SearchEntities", "QueryInitiativeActivity", "QueryIssueActivity", "QueryProjectActivity",
	"AggregateCustomerRequests", "AggregateInitiatives", "AggregateProjects", "SuggestCustomerProperties",
	"SuggestCustomerRequestProperties", "SuggestDocumentProperties", "SuggestIconProperties",
	"SuggestInitiativeProperties", "SuggestIssueProperties", "SuggestProjectProperties",
	"SuggestReleaseProperties", "ReadFile", "ReadSkillGuide", "ViewImage",
}

// gmailReads are the tools gmail offers that only read. gmailSends are the ones that write drafts or send mail.
var (
	gmailReads = []string{"list_drafts", "get_draft", "get_thread", "get_message", "search_threads", "list_labels", "list_filters"}
	gmailSends = []string{"create_draft", "update_draft", "send_message", "reply"}
)

// Gmail reads a person's mail and can send it with send_message and reply. A config that lets the
// agent send without approval is refused, and so is one that binds another connector's sending tool.
func (s *ConfigsSuite) TestGmailBesideAToolThatSendsWithNoApprovalIsRefused() {
	every := sessionGranting("gmail", "mail")
	every["tool_patterns"] = []string{"*"}
	for _, c := range []struct {
		name       string
		connectors []map[string]any
		want       string
	}{
		{"assistant", []map[string]any{every},
			`connector binding "mail" binds "gmail", whose tools read private data, and connector binding "mail" ` +
				`can send data out with no person's approval: take them out of this config, or add to each binding's ` +
				`require_approval its tools that do not only read: "mail" *` + grantingOnlyReads("mail", gmailReads)},
		{"sender", []map[string]any{sessionGranting("gmail", "mail", append([]string{"search_threads"}, gmailSends...)...)},
			`connector binding "mail" binds "gmail", whose tools read private data, and connector binding "mail" ` +
				`can send data out with no person's approval: take them out of this config, or add to each binding's ` +
				`require_approval its tools that do not only read: "mail" create_draft, update_draft, send_message, reply`},
		{"coder", []map[string]any{sessionGranting("gmail", "mail", "search_threads", "get_thread"),
			sessionGitHubGranting("code", "issue_write")},
			`connector binding "mail" binds "gmail", whose tools read private data, and connector binding "code" ` +
				`can send data out with no person's approval: take them out of this config, or add to each binding's ` +
				`require_approval its tools that do not only read: "code" issue_write`},
	} {
		s.Run(c.name, func() {
			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": c.name, "connectors": c.connectors})

			s.Equal(http.StatusBadRequest, status)
			s.Equal(c.want, failure)
		})
	}
}

// A gmail binding that grants only the tools that read, or holds each tool that sends for a
// person's approval, is accepted.
func (s *ConfigsSuite) TestGmailWithOnlyItsReadToolsOrItsSendingToolsHeldForApprovalIsAccepted() {
	held := sessionGranting("gmail", "mail", append([]string{"search_threads"}, gmailSends...)...)
	held["require_approval"] = gmailSends
	every := sessionGranting("gmail", "mail")
	every["tool_patterns"], every["require_approval"] = []string{"*"}, []string{"*"}
	for name, binding := range map[string]map[string]any{
		"reader":    sessionGranting("gmail", "mail", gmailReads...),
		"sender":    held,
		"assistant": every,
	} {
		s.Run(name, func() {
			created := s.createConfig(map[string]any{"name": name, "connectors": []map[string]any{binding}})

			s.Len(value(created.Connectors), 1)
		})
	}
}

// The assistant sample binds gmail with create_draft held for approval, and linear by the names
// of its read tools. Every other way of writing those two bindings is refused, so the sample
// would not store. The bindings mirror examples/voice_agents/assistant/agent.yaml and must change
// with it.
func (s *ConfigsSuite) TestTheAssistantSampleConnectorsAreAcceptedAndWithoutApprovalOrByPatternAreNot() {
	gmail := sessionGranting("gmail", "gmail", "search_threads", "get_thread", "get_message", "list_labels",
		"list_drafts", "create_draft")
	gmail["require_approval"] = []string{"create_draft"}
	linear := sessionGranting("linear", "linear", "ListIssues", "SearchEntities", "RetrieveEntities",
		"DescribeEntityTypes", "GetCurrentUser", "ListProjects", "ListTeams", "ListUsers")
	patterns := sessionGranting("linear", "linear")
	patterns["tool_patterns"] = []string{"List*", "Get*", "Search*"}
	unheld := sessionGranting("gmail", "gmail", "search_threads", "create_draft")

	created := s.createConfig(map[string]any{"name": "assistant", "connectors": []map[string]any{gmail, linear}})
	s.Len(value(created.Connectors), 2)
	for name, connectors := range map[string][]map[string]any{
		"gmail draft without approval": {unheld, linear},
		"linear by pattern":            {gmail, patterns},
	} {
		s.Run(name, func() {
			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": name, "connectors": connectors})

			s.Equal(http.StatusBadRequest, status)
			s.Contains(failure, "can send data out with no person's approval")
		})
	}
}

// The label, trash, spam, forward and filter tools need a scope the consent never asks for, so a
// binding that grants one by name is refused.
func (s *ConfigsSuite) TestAGmailBindingGrantingAToolThatNeedsAScopeGmailDoesNotAskForIsRefused() {
	for tool, scope := range map[string]string{
		"label_thread":  "https://www.googleapis.com/auth/gmail.modify",
		"forward":       "https://www.googleapis.com/auth/gmail.modify",
		"create_filter": "https://www.googleapis.com/auth/gmail.settings.basic",
	} {
		s.Run(tool, func() {
			status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
				"name": tool, "connectors": []map[string]any{sessionGranting("gmail", "mail", "search_threads", tool)},
			})

			s.Equal(http.StatusBadRequest, status)
			s.Equal(`the connector "gmail" does not request the scopes "`+scope+`" that the tool "`+tool+
				`" of the connector binding "mail" needs`, failure)
		})
	}
}

// GET .../tools flags a tool read_only by the rule a config save checks beside the sensitive connector (AI-2788).
// linear.yaml lists ListIssues and list_issues (its old name) as read-only. It leaves out CreateIssue and
// SearchDocumentation, which looks like a read but sends text to Linear's documentation search. A binding that
// grants exactly the flagged tools is accepted. One that also grants an unflagged tool is refused, naming that tool.
func (s *ConfigsSuite) TestABindingBesideASensitiveConnectorMayGrantExactlyTheToolsFlaggedReadOnly() {
	s.useInternalApp()
	id := s.connectionTo("linear", "")
	s.listTools(id, "ListIssues", "list_issues", "SearchDocumentation", "CreateIssue")

	readOnly := s.readOnlyTools(id)

	s.Equal(map[string]bool{"ListIssues": true, "list_issues": true, "SearchDocumentation": false, "CreateIssue": false}, readOnly)
	var reads, others []string
	for name, only := range readOnly {
		if only {
			reads = append(reads, name)
		} else {
			others = append(others, name)
		}
	}
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"), sessionGranting("linear", "tracker", reads...)}})
	s.Len(value(created.Connectors), 2)
	for _, other := range others {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "triage", "connectors": []map[string]any{
				sessionInternal("customers"), sessionGranting("linear", "tracker", append(slices.Clone(reads), other)...)}})

		s.Equal(http.StatusBadRequest, status, other)
		s.Contains(failure, `"tracker" `+other)
	}
}

// read_only is read from the connector's latest revision, as a config save beside the sensitive connector reads
// it (sensitive.ConfigComplaint), not from the revision the connection pins: a connection
// pinned to revision 1, which leaves search_documentation out of read_only_tools, flags it
// read_only once revision 2 lists it, and a binding granting it sits beside the sensitive connector.
func (s *ConfigsSuite) TestReadOnlyIsTheConnectorsLatestRevisionsAsAConfigSaveChecks() {
	s.useInternalApp()
	ctx := context.Background()
	linear, err := s.store.ConnectorDefinitions.Latest(ctx, s.customerID(), "linear")
	s.Require().NoError(err)
	manifest := linear.Manifest
	manifest.ID = "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest.ToolSources = []core.SourceRule{{Kind: "mcp", Endpoint: "mcp", ReadOnlyTools: []string{"list_issues"}}}
	_, err = s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	id := s.connectionTo(manifest.ID, "")
	manifest.ToolSources = []core.SourceRule{{Kind: "mcp", Endpoint: "mcp",
		ReadOnlyTools: []string{"list_issues", "search_documentation"}}}
	revised, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	connection, err := s.store.ConnectorConnections.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	s.Require().Equal([]int{1, 2}, []int{connection.DefinitionRevision, revised.Revision})
	s.listTools(id, "list_issues", "search_documentation", "save_issue")

	readOnly := s.readOnlyTools(id)

	s.Equal(map[string]bool{"list_issues": true, "search_documentation": true, "save_issue": false}, readOnly)
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"), sessionGranting(manifest.ID, "tracker", "list_issues", "search_documentation")}})
	s.Len(value(created.Connectors), 2)
}

// AI-3675, from AI-3674's Q1: revision 1's tool x is a POST, revision 2 makes it a read-only GET,
// and a fixed connection stays on revision 1, validated there. A session opens x only at the
// digest its grant pins, which covers method and read_only, so x reads only for a grant pinned to
// revision 2's digest: the connection's x, at revision 1's digest, lists as not read_only, a
// config granting it at that digest or by name is refused beside the sensitive connector, and one granting it at
// revision 2's digest, which that connection never opens, is accepted. A connection validated at
// revision 2 lists x as read_only. Each revision also has y, a read-only GET whose digest is
// neither grant's.
func (s *ConfigsSuite) TestAnHTTPToolReadsOnlyAtTheDigestItsGrantPins() {
	s.useInternalApp()
	ctx := context.Background()
	id := "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	post := core.HTTPTool{Name: "x", Description: "Calls the API.", Method: http.MethodPost, Path: "/x"}
	get := core.HTTPTool{Name: "x", Description: "Calls the API.", Method: http.MethodGet, Path: "/x", ReadOnly: true}
	// linear.yaml's manifest with an http source in place of its mcp one: the suite registers
	// oauth2_code alone, which a custom http connector cannot have (core.CustomManifest).
	linear, err := s.store.ConnectorDefinitions.Latest(ctx, s.customerID(), "linear")
	s.Require().NoError(err)
	connectionAt := func(tool core.HTTPTool) (string, string) {
		manifest := linear.Manifest
		manifest.ID = id
		manifest.Endpoints = maps.Clone(manifest.Endpoints)
		manifest.Endpoints[core.SourceKindHTTP] = "https://8.8.8.8/api"
		manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{
			{Name: "y", Description: "Calls the API.", Method: http.MethodGet, Path: "/y", ReadOnly: true}, tool}}}
		definition, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
		s.Require().NoError(err)
		connection := &store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: id,
			DefinitionRevision: definition.Revision, OwnerType: store.OwnerApp, AuthScheme: "oauth2_code"}
		s.Require().NoError(s.store.ConnectorConnections.Insert(ctx, s.connectors, connection))
		digest, err := httpsource.ToolSchemaDigest(tool)
		s.Require().NoError(err)
		s.Require().NoError(s.store.ConnectorConnections.SetTools(ctx, s.customerID(), connection.ID,
			[]store.ConnectorTool{{Name: "x", InputSchema: map[string]any{"type": "object"}, SchemaDigest: digest}}, "digest", time.Now()))
		return connection.ID, digest
	}
	pinned, atRevision1 := connectionAt(post)
	current, atRevision2 := connectionAt(get)
	fixed := func(grant map[string]any) map[string]any {
		return map[string]any{"name": "api", "connector_id": id,
			"connection": map[string]any{"type": "fixed", "connection_id": pinned}, "tools": []map[string]any{grant}}
	}

	s.Equal(map[string]bool{"x": false}, s.readOnlyTools(pinned))
	s.Equal(map[string]bool{"x": true}, s.readOnlyTools(current))
	for name, binding := range map[string]map[string]any{
		"at revision 1's digest": fixed(map[string]any{"name": "x", "schema_digest": atRevision1}),
		"by name":                sessionGranting(id, "api", "x"),
	} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "triage", "connectors": []map[string]any{sessionInternal("customers"), binding}})

		s.Equal(http.StatusBadRequest, status, name)
		s.Contains(failure, `"api" x`, name)
	}
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"), fixed(map[string]any{"name": "x", "schema_digest": atRevision2})}})
	s.Len(value(created.Connectors), 2)
}

// An outdated HTTP connection keeps read_only true across description changes because both
// its revision and the latest revision mark the tool read_only.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionKeepsReadOnlyWhenBothRevisionsDeclareIt() {
	s.useInternalApp()
	ctx := s.T().Context()
	rev1Tool := core.HTTPTool{Name: "get_temperature", Description: "Weather v1.", Method: http.MethodGet, Path: "/v1/temperature", ReadOnly: true}
	rev2Tool := rev1Tool
	rev2Tool.Description = "Weather v2."
	_, connectionID, manifest, _ := s.httpConnection(rev1Tool, nil)
	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{rev2Tool}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)

	s.Equal(map[string]bool{rev1Tool.Name: true}, s.readOnlyTools(connectionID))
}

// An outdated HTTP connection reports read_only false once the latest revision removes
// read_only, because config saves check against the latest revision.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionDropsReadOnlyWhenLatestRevokesIt() {
	s.useInternalApp()
	ctx := s.T().Context()
	rev1Tool := core.HTTPTool{Name: "get_weather", Description: "Forecast v1.", Method: http.MethodGet, Path: "/v1/weather", ReadOnly: true}
	rev2Tool := rev1Tool
	rev2Tool.Description = "Forecast v2."
	rev2Tool.ReadOnly = false
	_, connectionID, manifest, _ := s.httpConnection(rev1Tool, nil)
	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{rev2Tool}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)

	s.Equal(map[string]bool{rev1Tool.Name: false}, s.readOnlyTools(connectionID))
}

// An outdated HTTP connection keeps write tools read_only false after a newer revision
// switches to MCP, because its pinned revision still runs HTTP.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionSwitchedToMCPKeepsWriteToolsNotReadOnly() {
	s.useInternalApp()
	ctx := s.T().Context()
	writeTool := core.HTTPTool{Name: "run", Description: "Writes.", Method: http.MethodPost, Path: "/run", ReadOnly: false}
	_, connectionID, manifest, _ := s.httpConnection(writeTool, nil)

	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, ReadOnlyTools: []string{writeTool.Name}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	s.Equal(map[string]bool{writeTool.Name: false}, s.readOnlyTools(connectionID))

	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindMCP, Endpoint: core.SourceKindMCP, Outbound: new(false)}}
	_, err = s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	s.Equal(map[string]bool{writeTool.Name: false}, s.readOnlyTools(connectionID))
}

// An outdated HTTP connection whose pinned revision was deleted reports read_only false even
// when its cached digest matches latest, so missing revisions fail closed.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionWhosePinnedRevisionWasDeletedListsToolsAsNotReadOnly() {
	s.useInternalApp()
	ctx := s.T().Context()
	rev1Tool := core.HTTPTool{Name: "read_item", Description: "Item v1.", Method: http.MethodGet, Path: "/items", ReadOnly: true}
	rev2Tool := core.HTTPTool{Name: "read_item", Description: "Item v2.", Method: http.MethodGet, Path: "/items", ReadOnly: true}
	connectorID, connectionID, manifest, _ := s.httpConnection(rev1Tool, &rev2Tool)

	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{rev2Tool}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(ctx,
		"DELETE FROM "+definitionsTable+" WHERE customer_id = ? AND id = ? AND revision = 1", s.customerID(), connectorID)
	s.Require().NoError(err)

	s.Equal(map[string]bool{rev1Tool.Name: false}, s.readOnlyTools(connectionID))
}

// A current HTTP connection reads only the latest connector definition when listing tools,
// since its pinned revision already matches latest.
func (s *ConfigsSuite) TestACurrentHTTPConnectionReadsOnlyItsLatestDefinition() {
	s.useInternalApp()
	tool := core.HTTPTool{Name: "list_items", Description: "Items.", Method: http.MethodGet, Path: "/list-items", ReadOnly: true}
	connectorID, connectionID, _, _ := s.httpConnection(tool, nil)

	reads := s.definitionReads.during(connectorID, func() {
		s.Equal(map[string]bool{tool.Name: true}, s.readOnlyTools(connectionID))
	})

	s.Equal(int64(1), reads)
}

// An outdated HTTP connection fails with an internal error when reading its pinned revision
// fails, so it never falls back to the latest revision.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionWhosePinnedRevisionCannotBeReadFailsWithInternalError() {
	s.useInternalApp()
	ctx := s.T().Context()
	rev1Tool := core.HTTPTool{Name: "fetch_item", Description: "Fetch v1.", Method: http.MethodGet, Path: "/item", ReadOnly: true}
	rev2Tool := core.HTTPTool{Name: "fetch_item", Description: "Fetch v2.", Method: http.MethodGet, Path: "/item", ReadOnly: true}
	_, connectionID, manifest, _ := s.httpConnection(rev1Tool, nil)
	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{rev2Tool}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)

	s.failQueriesAfter(definitionsTable, 1, 1)
	status, payload := s.serverClient.call(http.MethodGet, "/v1/agents/connections/"+connectionID+"/tools", nil)

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, answered.Error)
	s.NotContains(string(payload), definitionsTable)
}

// An outdated HTTP connection with a stale cached digest reports read_only false because
// the session checks the pinned revision's digest.
func (s *ConfigsSuite) TestAnOutdatedHTTPConnectionWithStaleCachedDigestListsToolsAsNotReadOnly() {
	s.useInternalApp()
	ctx := s.T().Context()
	rev1Tool := core.HTTPTool{Name: "get_item", Description: "Get v1.", Method: http.MethodGet, Path: "/get-item", ReadOnly: true}
	rev2Tool := core.HTTPTool{Name: "get_item", Description: "Get v2.", Method: http.MethodGet, Path: "/get-item", ReadOnly: true}
	_, connectionID, manifest, _ := s.httpConnection(rev1Tool, &rev2Tool)
	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{rev2Tool}}}
	_, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)

	s.Equal(map[string]bool{rev1Tool.Name: false}, s.readOnlyTools(connectionID))
}

// httpConnection creates a custom HTTP connector with tool at revision 1, inserts an app
// connection pinned to it, and caches cachedTool (or tool when nil) as its listed tool.
func (s *ConfigsSuite) httpConnection(tool core.HTTPTool, cachedTool *core.HTTPTool) (connectorID, connectionID string, manifest core.Manifest, digest string) {
	ctx := s.T().Context()
	connectorID = "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	linear, err := s.store.ConnectorDefinitions.Latest(ctx, s.customerID(), "linear")
	s.Require().NoError(err)
	manifest = linear.Manifest
	manifest.ID = connectorID
	manifest.Endpoints = maps.Clone(manifest.Endpoints)
	manifest.Endpoints[core.SourceKindHTTP] = "https://8.8.8.8/api"
	manifest.ToolSources = []core.SourceRule{{Kind: core.SourceKindHTTP, Endpoint: core.SourceKindHTTP, HTTPTools: []core.HTTPTool{tool}}}
	rev1, err := s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	connection := &store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: connectorID,
		DefinitionRevision: rev1.Revision, OwnerType: store.OwnerApp, AuthScheme: "oauth2_code"}
	s.Require().NoError(s.store.ConnectorConnections.Insert(ctx, s.connectors, connection))
	cached := tool
	if cachedTool != nil {
		cached = *cachedTool
	}
	digest, err = httpsource.ToolSchemaDigest(cached)
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorConnections.SetTools(ctx, s.customerID(), connection.ID,
		[]store.ConnectorTool{{Name: cached.Name, InputSchema: map[string]any{"type": "object"}, SchemaDigest: digest}}, "digest", time.Now()))
	return connectorID, connection.ID, manifest, digest
}

// A grant by name does not say which source of a connector a tool comes from, so a tool is
// read_only only when every source lists it in read_only_tools or says outbound: false, and the
// save beside the sensitive connector agrees. The first source lists search_documentation too, the second does not:
// it is not read_only and a binding granting it is refused, while list_issues and get_issue are
// listed by both and accepted. The third source says outbound: false and changes neither.
func (s *ConfigsSuite) TestReadOnlyOfAConnectorWithSeveralSourcesNeedsEverySourceToSayIt() {
	s.useInternalApp()
	ctx := context.Background()
	linear, err := s.store.ConnectorDefinitions.Latest(ctx, s.customerID(), "linear")
	s.Require().NoError(err)
	manifest := linear.Manifest
	manifest.ID = "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest.ToolSources = []core.SourceRule{
		{Kind: "mcp", Endpoint: "mcp", ReadOnlyTools: []string{"list_issues", "get_issue", "search_documentation"}},
		{Kind: "mcp", Endpoint: "mcp", ReadOnlyTools: []string{"list_issues", "get_issue"}},
		{Kind: "mcp", Endpoint: "mcp", Outbound: new(false)}}
	_, err = s.store.ConnectorDefinitions.Revise(ctx, s.customerID(), manifest)
	s.Require().NoError(err)
	id := s.connectionTo(manifest.ID, "")
	s.listTools(id, "list_issues", "get_issue", "search_documentation", "save_issue")

	readOnly := s.readOnlyTools(id)

	s.Equal(map[string]bool{"list_issues": true, "get_issue": true, "search_documentation": false, "save_issue": false}, readOnly)
	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"), sessionGranting(manifest.ID, "tracker", "list_issues", "get_issue")}})
	s.Len(value(created.Connectors), 2)
	for _, other := range []string{"search_documentation", "save_issue"} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": "triage", "connectors": []map[string]any{
				sessionInternal("customers"), sessionGranting(manifest.ID, "tracker", "list_issues", other)}})

		s.Equal(http.StatusBadRequest, status, other)
		s.Contains(failure, `"tracker" `+other)
	}
}

// A connection whose connector the app can no longer see (the internal connector, once the
// app loses internal_connectors) still lists its tools, none of them read_only: a config save skips
// a binding with no definition, so this read does not fail where it answered before (AI-2788).
func (s *ConfigsSuite) TestAConnectionWhoseConnectorTheAppCanNoLongerSeeListsItsToolsAsNotReadOnly() {
	s.useInternalApp()
	id := s.connectionTo(internaltest.ID, "")
	s.listTools(id, "lookup")
	_, err := s.store.GlobalDB().NewUpdate().Model(&store.App{ID: s.customerID(), Settings: store.AppSettings{}}).
		Column("settings").WherePK().Exec(context.Background())
	s.Require().NoError(err)

	var readOnly map[string]bool
	reads := s.definitionReads.during(internaltest.ID, func() {
		readOnly = s.readOnlyTools(id)
	})

	s.Equal(int64(1), reads)
	s.Equal(map[string]bool{"lookup": false}, readOnly)
}

// listTools stores names as the tools a validate of the connection listed.
func (s *ConfigsSuite) listTools(id string, names ...string) {
	tools := make([]store.ConnectorTool, 0, len(names))
	for _, name := range names {
		tools = append(tools, store.ConnectorTool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	s.Require().NoError(s.store.ConnectorConnections.SetTools(context.Background(), s.customerID(), id, tools,
		"digest", time.Now()))
}

// readOnlyTools is GET .../tools as each tool's name and read_only.
func (s *ConfigsSuite) readOnlyTools(id string) map[string]bool {
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	readOnly := make(map[string]bool, len(tools.Tools))
	for _, tool := range tools.Tools {
		readOnly[tool.Name] = tool.ReadOnly
	}
	return readOnly
}

// Every tool calcom.yaml, calendly.yaml, github.yaml, gong.yaml, hubspot.yaml, linear_app.yaml,
// metabase.yaml, notion.yaml and sentry.yaml list in read_only_tools only reads, so a binding
// granting only those sits beside the sensitive connector (AI-2777). linear_app grants a few of linear.yaml's,
// which it lists too (TestToolsetSuite/TestLinearAppListsTheReadOnlyToolsLinearDoes).
func (s *ConfigsSuite) TestASensitiveConnectorBesideOnlyTheReadOnlyToolsOfTheOtherMCPConnectorsIsAccepted() {
	s.useInternalApp()

	created := s.createConfig(map[string]any{"name": "athena", "connectors": []map[string]any{
		sessionInternal("customers"),
		sessionGranting("calcom", "scheduling", "get_app_link", "get_me", "get_event_types",
			"get_event_type", "get_event_type_settings", "get_event_type_history",
			"get_scheduling_config", "get_crm_sync_errors", "get_events", "get_event",
			"get_bookings", "get_booking", "get_booking_attendees", "get_booking_attendee",
			"get_booking_routing_trace", "get_org_team_bookings", "get_org_user_bookings",
			"get_schedules", "get_schedule", "get_default_schedule", "get_availability",
			"get_busy_times", "get_connected_calendars", "get_conferencing_apps", "get_my_teams",
			"get_org_teams", "get_team_memberships", "get_team_membership", "get_org_memberships",
			"get_org_membership", "get_org_attributes", "get_org_attribute",
			"get_attribute_options", "get_user_attributes", "get_user_attribute_history",
			"get_org_routing_forms", "get_org_routing_form_responses", "get_team_routing_forms",
			"get_routing_form", "get_routing_form_history", "describe_api_operation"),
		sessionGranting("calendly", "booking", "event_types-list_event_types",
			"event_types-get_event_type", "event_types-list_event_type_available_times",
			"event_types-list_event_type_availability_schedule",
			"locations-list_user_meeting_locations", "meetings-list_events", "meetings-get_event",
			"meetings-list_event_invitees", "meetings-get_event_invitee",
			"meetings-get_invitee_no_show", "availability-list_user_availability_schedules",
			"availability-get_user_availability_schedule", "availability-list_user_busy_times",
			"routing_forms-list_routing_forms", "routing_forms-get_routing_form",
			"routing_forms-list_routing_form_submissions",
			"routing_forms-get_routing_form_submission", "users-get_current_user",
			"users-get_user", "organizations-get_organization",
			"organizations-list_organization_memberships",
			"organizations-get_organization_membership",
			"organizations-list_organization_invitations", "notetaker-list_recaps",
			"notetaker-get_recap", "notetaker-get_recap_transcript", "list_calendly_skills"),
		sessionGranting("github", "code", "get_me", "get_team_members", "get_teams", "ui_get",
			"get_commit", "get_file_contents", "get_latest_release", "get_release_by_tag",
			"get_tag", "list_branches", "list_commits", "list_releases",
			"list_repository_collaborators", "list_tags", "search_code", "search_commits",
			"search_repositories", "get_label", "issue_read", "list_issue_fields",
			"list_issue_types", "list_issues", "search_issues", "list_pull_requests",
			"pull_request_read", "search_pull_requests", "search_users", "actions_get",
			"actions_list", "get_job_logs"),
		sessionGranting("gong", "calls", "generate_brief"),
		sessionGranting("hubspot", "crm", "get_user_details", "get_organization_details",
			"discover_hubspot_schema", "search_crm_objects", "get_crm_objects",
			"search_properties", "get_properties", "search_owners",
			"get_campaign_attribution_reports", "read_campaign_data", "search_conversations",
			"get_conversation_channel_metadata", "search_intent_signals",
			"get_marketing_email_analytics", "get_content_analytics_report", "get_aeo_metrics",
			"render_asset", "tool_guidance"),
		sessionGranting("metabase", "analytics", "browse_collection", "browse_data",
			"execute_query", "get_content", "get_parameter_values", "glossary", "learn",
			"render_drill_through", "run_saved_question", "search", "visualize_query"),
		sessionGranting("notion", "docs", "notion-download-attachment", "notion-download-skill",
			"notion-fetch", "notion-get-async-task", "notion-get-comments",
			"notion-get-enabled-skills", "notion-get-file-download-urls", "notion-get-groups",
			"notion-get-self", "notion-get-session-status", "notion-get-suggested-edit",
			"notion-get-teams", "notion-get-tool-access", "notion-get-users",
			"notion-get-version-changes", "notion-list-favorite-pages",
			"notion-list-page-backlinks", "notion-list-private-pages", "notion-list-recent-pages",
			"notion-list-session-events", "notion-list-shared-pages", "notion-memory-search",
			"notion-query-data-sources", "notion-query-meeting-notes",
			"notion-query-multiple-data-sources", "notion-query-sessions",
			"notion-read-session-event", "notion-search-agents",
			"notion-search-sessions", "notion-view-version", "notion-wait-session"),
		sessionGranting("sentry", "errors", "find_alert_rules", "find_dashboards",
			"find_dropped_events", "find_dsns", "find_metric_monitors", "find_monitors",
			"find_organizations", "find_projects", "find_releases", "find_teams",
			"find_uptime_monitors", "get_agent_conversation_details",
			"get_ai_conversation_details", "get_alert_options", "get_alert_rule",
			"get_dashboard_details", "get_event_attachment", "get_event_stacktrace",
			"get_issue_activity", "get_issue_breadcrumbs", "get_issue_details",
			"get_issue_tag_values", "get_issue_user_reports", "get_latest_base_snapshot",
			"get_metric_monitor_details", "get_monitor_details", "get_profile",
			"get_profile_details", "get_release_details", "get_replay_details",
			"get_sentry_mcp_info", "get_sentry_resource", "get_snapshot", "get_snapshot_image",
			"get_span_details", "get_trace_details", "get_uptime_monitor_details",
			"search_agent_conversations", "search_ai_conversations", "whoami"),
		sessionGranting("linear_app", "tracker", "get_issue", "list_issues", "get_attachment"),
	}})

	s.Len(value(created.Connectors), 10)
}

// HubSpot, Notion and Sentry have no golden, so this pins every tool their vendors list that
// their read_only_tools leave out (AI-2777): a binding granting all of them is refused, and the
// 400 names exactly these. Cal.com, Calendly, GitHub and Gong have goldens; their bindings grant the
// tools left out for a reason other than a write: a search of public docs or an API catalog, a
// call of any operation, a routing form response, a booking link anyone may open, a workflow
// run, a question the model sends to Gong's AI. A tool added to any list drops out of the message
// and fails the test.
func (s *ConfigsSuite) TestASensitiveConnectorBesideAToolTheOtherMCPConnectorsLeaveOutNamesExactlyThoseTools() {
	s.useInternalApp()
	calcom := []string{"search_docs", "find_api_operation", "call_api_operation",
		"calculate_routing_form_slots"}
	calendly := []string{"scheduling_links-create_single_use_scheduling_link", "shares-create_share"}
	github := []string{"actions_run_trigger", "issue_write"}
	hubspot := []string{"manage_aeo_prompts", "manage_aeo_recommendations", "manage_blog_post",
		"manage_campaign_objects", "manage_crm_objects", "manage_custom_pipelines",
		"manage_custom_properties", "manage_landing_page", "manage_marketing_email",
		"manage_onboarding", "manage_segment", "manage_website_page", "query_crm_data",
		"submit_feedback"}
	gong := []string{"ask_account", "ask_deal"}
	notion := []string{"notion-ai-search", "notion-calendar-cancel-events",
		"notion-calendar-create-events", "notion-calendar-list-calendar-resources",
		"notion-calendar-list-calendars", "notion-calendar-list-contacts",
		"notion-calendar-list-coworkers-events", "notion-calendar-list-events",
		"notion-calendar-update-events", "notion-connector-search", "notion-convert-page-to-skill",
		"notion-create-attachment", "notion-create-comment", "notion-create-database",
		"notion-create-file-upload", "notion-create-folder", "notion-create-pages",
		"notion-create-suggested-edit", "notion-create-view", "notion-delete-comment",
		"notion-delete-databases", "notion-delete-pages", "notion-duplicate-page",
		"notion-move-pages", "notion-resolve-suggested-edit", "notion-restore-pages",
		"notion-restore-version", "notion-search", "notion-send-message-to-session", "notion-set-comment-reaction",
		"notion-set-discussion-resolved", "notion-spawn-session", "notion-stop-session",
		"notion-update-comment", "notion-update-data-source", "notion-update-enabled-skills",
		"notion-update-folder", "notion-update-page", "notion-update-view", "notion-upload-skill"}
	sentry := []string{"add_issue_note", "add_team_to_project", "analyze_issue_with_seer",
		"create_alert_rule", "create_dsn", "create_metric_monitor", "create_monitor",
		"create_project", "create_team", "create_uptime_monitor", "delete_alert_rule",
		"delete_metric_monitor", "delete_monitor_environment", "delete_uptime_monitor", "get_doc",
		"link_issue", "onboarding_status_update", "remove_team_from_project", "search_docs",
		"search_errors", "search_events", "search_issue_events", "search_issues", "search_logs",
		"search_metrics", "search_profiles", "search_replays", "search_traces",
		"submit_feedback_to_sentry_team", "unlink_issue", "update_alert_rule", "update_dsn",
		"update_issue", "update_metric_monitor", "update_project", "update_uptime_monitor"}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{
			sessionInternal("customers"),
			sessionGranting("calcom", "scheduling", calcom...),
			sessionGranting("calendly", "booking", calendly...),
			sessionGranting("github", "code", github...),
			sessionGranting("gong", "calls", gong...),
			sessionGranting("hubspot", "crm", hubspot...),
			sessionGranting("notion", "docs", notion...),
			sessionGranting("sentry", "errors", sentry...),
		},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `or add to each binding's require_approval its tools that do not only read: `+
		`"scheduling" `+strings.Join(calcom, ", ")+`; "booking" `+strings.Join(calendly, ", ")+
		`; "code" `+strings.Join(github, ", ")+`; "calls" `+strings.Join(gong, ", ")+`; "crm" `+strings.Join(hubspot, ", ")+
		`; "docs" `+strings.Join(notion, ", ")+`; "errors" `+strings.Join(sentry, ", "))
}

// the internal connector's source says outbound: false, so the internal connector alone, or twice, is accepted.
func (s *ConfigsSuite) TestASensitiveConnectorAloneIsAccepted() {
	s.useInternalApp()

	created := s.createConfig(map[string]any{"name": "athena",
		"connectors": []map[string]any{sessionInternal("customers"), sessionInternal("billing")}})

	s.Len(value(created.Connectors), 2)
}

// A sandbox reaches no network unless its options open some (sandbox.Config.Isolated), and
// options with no sandbox run no code.
func (s *ConfigsSuite) TestASensitiveConnectorBesideASandboxIsRefusedOnlyWhenItReachesTheNetwork() {
	s.useInternalApp()
	s.createConfig(map[string]any{"name": "athena", "sandbox": "daytona",
		"connectors": []map[string]any{sessionInternal("customers")}})
	s.createConfig(map[string]any{"name": "researcher", "sandbox_options": map[string]any{"network": true},
		"connectors": []map[string]any{sessionInternal("customers")}})

	for name, options := range map[string]map[string]any{
		"network": {"network": true},
		"domains": {"allowed_domains": []string{"example.com"}},
		"cidrs":   {"network_allow_list": []string{"203.0.113.0/24"}},
	} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
			"name": name, "sandbox": "daytona", "sandbox_options": options,
			"connectors": []map[string]any{sessionInternal("customers")},
		})

		s.Equal(http.StatusBadRequest, status, name)
		s.Contains(failure, "and the sandbox's network access can send data out", name)
		s.NotContains(failure, "require_approval", "a sandbox has no tool a require_approval could hold")
	}
}

// An update and a patch read the config as it is about to be stored: a binding added to a
// config with an MCP server is refused, and so is the MCP server added to a config binding the internal connector.
func (s *ConfigsSuite) TestAnUpdateOrAPatchBringingASensitiveConnectorBesideAnOutboundToolIsRefused() {
	s.useInternalApp()
	created := s.createConfig(map[string]any{"name": "athena",
		"connectors": []map[string]any{sessionInternal("customers")}})

	updated, updateFailure := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "athena", "sandbox": "daytona", "sandbox_options": map[string]any{"network": true}})
	patched, patchFailure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{sessionInternal("customers"), sessionGitHubGranting("code", "create_issue")}})

	s.Equal(http.StatusBadRequest, updated)
	s.Contains(updateFailure, `and the sandbox's network access can send data out`)
	s.Equal(http.StatusBadRequest, patched)
	s.Contains(patchFailure, `and connector binding "code" can send data out`)
	s.Len(value(s.read(created.Id).Connectors), 1)
	s.Nil(s.read(created.Id).Sandbox)
}

// TestAConfigWithoutASensitiveConnectorKeepsItsOutboundTools is the control: the base,
// a103c19ab, answered 201 to the same request (ai1545/author-1.md, «Control probe»).
func (s *ConfigsSuite) TestAConfigWithoutASensitiveConnectorKeepsItsOutboundTools() {
	created := s.createConfig(map[string]any{
		"name": "builder", "sandbox": "daytona", "sandbox_options": map[string]any{"network": true},
		"connectors": []map[string]any{sessionGitHubGranting("code", "create_issue")},
	})

	s.Len(value(created.Connectors), 1)
}

// TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfDriveDocsAndBigQuery is the
// control: the base, 29091a594, answered 201 to the same request (ai-1844/author-1.md,
// «Control probe»), and 8e132bd37 with execute_sql_readonly granted too
// (ai1538-followups/pr2/author-1.md, «Control probe»).
func (s *ConfigsSuite) TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfDriveDocsAndBigQuery() {
	created := s.createConfig(map[string]any{"name": "builder", "connectors": []map[string]any{
		sessionGranting("google_drive", "files", "create_file", "copy_file"),
		sessionGranting("google_docs", "docs", "update_doc"),
		sessionGranting("bigquery", "warehouse", "execute_sql", "cancel_job", "execute_sql_readonly"),
	}})

	s.Len(value(created.Connectors), 3)
}

// TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfCalendarAndLinear is the control. Gmail
// and Slack are sensitive, so the config has neither.
func (s *ConfigsSuite) TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfCalendarAndLinear() {
	created := s.createConfig(map[string]any{"name": "builder", "connectors": []map[string]any{
		sessionGranting("google_calendar", "calendar", "create_event", "delete_event"),
		sessionGranting("linear", "tracker", "save_issue", "extract_images"),
	}})

	s.Len(value(created.Connectors), 2)
}

// TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfTheOtherMCPConnectors is the control:
// the base, f82b5987a, answered 201 to the same request (checked by running this test on that
// commit).
func (s *ConfigsSuite) TestAConfigWithoutASensitiveConnectorKeepsTheWriteToolsOfTheOtherMCPConnectors() {
	created := s.createConfig(map[string]any{"name": "builder", "connectors": []map[string]any{
		sessionGranting("calcom", "scheduling", "create_booking", "search_docs"),
		sessionGranting("calendly", "booking", "shares-create_share"),
		sessionGranting("github", "code", "issue_write"),
		sessionGranting("hubspot", "crm", "manage_crm_objects", "query_crm_data"),
		sessionGranting("linear_app", "tracker", "save_issue"),
		sessionGranting("notion", "docs", "notion-update-page", "notion-connector-search"),
		sessionGranting("sentry", "errors", "update_issue", "search_issues"),
	}})

	s.Len(value(created.Connectors), 7)
}

// TestAnUpdateKeepingABindingToAForceDeletedConnectorIsAccepted: a forced connector delete
// leaves its bindings behind (store.refuseUndefined), and a binding to a connector with no
// definition opens nothing. The base, a103c19ab, answered 200 (ai1545/author-1.md, «Control
// probe»).
func (s *ConfigsSuite) TestAnUpdateKeepingABindingToAForceDeletedConnectorIsAccepted() {
	manifest := s.customGitHub()
	custom := sessionGitHubGranting("code", "create_issue")
	custom["connector_id"] = manifest.ID
	created := s.createConfig(map[string]any{"name": "builder", "connectors": []map[string]any{custom}})
	s.Require().Equal(http.StatusNoContent,
		s.deleteConnector(manifest.ID, true))

	status, _ := s.serverClient.call(http.MethodPut, "/v1/agents/configs/"+created.Id, map[string]any{"name": "builder"})

	s.Equal(http.StatusOK, status)
}

// A group keeps its tools' output as long as it says, and a group that says nothing as long
// as the session.
func (s *ConfigsSuite) TestAToolGroupKeepsItsOutputForAsLongAsItSays() {
	created := s.createConfig(map[string]any{"name": "billing", "tools": []any{
		map[string]any{"name": "cards", "output_retention": "7d", "tools": []any{"charge_card"}},
		map[string]any{"name": "lookups", "tools": []any{"lookup_invoice"}},
	}})

	s.Require().NotNil(created.Tools)
	s.Equal("7d", value((*created.Tools)[0].OutputRetention))
	s.Nil((*created.Tools)[1].OutputRetention)
}

func (s *ConfigsSuite) TestAToolOutputRetentionOutsideItsBoundsIsRefusedOnEveryWrite() {
	created := s.createConfig(map[string]any{"name": "support"})
	tooLong := []any{map[string]any{"name": "cards", "output_retention": "3651d", "tools": []any{"charge_card"}}}

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "billing", "tools": tooLong})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "tools[0].output_retention")
	status, failure = s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "tools": tooLong})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "tools[0].output_retention")
	status, failure = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"tools": tooLong})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "tools[0].output_retention")
}

func callsExample() map[string]any {
	return map[string]any{
		"end_call": map[string]any{"enabled": true, "when": "the caller says goodbye"},
		"press":    map[string]any{"enabled": false},
		"keypad":   map[string]any{"enabled": true, "end_key": "*", "wait_ms": float64(1500)},
		"transfer": map[string]any{"enabled": true, "destinations": []any{
			map[string]any{"name": "Support", "number": "+15550001111", "when": "billing questions", "warm": true},
			map[string]any{"name": "Sales", "number": "+442071234567"},
		}},
	}
}

func (s *ConfigsSuite) readCalls(id string) map[string]any {
	var read map[string]any
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+id, nil, &read))
	calls, ok := read["calls"].(map[string]any)
	s.Require().True(ok, "calls rendered")
	return calls
}

func (s *ConfigsSuite) TestAConfigWithoutCallsReadsTheDefaults() {
	created := s.createConfig(map[string]any{"name": "support"})
	calls := s.readCalls(created.Id)
	s.Equal(false, calls["end_call"].(map[string]any)["enabled"])
	s.Equal(true, calls["press"].(map[string]any)["enabled"])
	s.Equal(map[string]any{"enabled": false, "end_key": "#", "wait_ms": float64(2000)}, calls["keypad"])
	transfer := calls["transfer"].(map[string]any)
	s.Equal(true, transfer["enabled"])
	s.Empty(transfer["destinations"])
}

func (s *ConfigsSuite) TestAConfigRemembersItsCalls() {
	created := s.createConfig(map[string]any{"name": "support", "calls": callsExample()})
	s.Equal(callsExample(), s.readCalls(created.Id))
}

func (s *ConfigsSuite) TestACallsToolLeftOutOfAnUpdateKeepsItsSettings() {
	created := s.createConfig(map[string]any{"name": "support", "calls": callsExample()})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"calls": map[string]any{"end_call": map[string]any{"enabled": false}}}, nil))
	calls := s.readCalls(created.Id)
	s.Equal(false, calls["end_call"].(map[string]any)["enabled"])
	s.Len(calls["transfer"].(map[string]any)["destinations"], 2, "transfer was not sent, so it stays")
	s.Equal(callsExample()["keypad"], calls["keypad"], "keypad was not sent, so it stays")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "calls": map[string]any{"transfer": map[string]any{"enabled": true}}}, nil))
	calls = s.readCalls(created.Id)
	s.Empty(calls["transfer"].(map[string]any)["destinations"], "a tool sent replaces its settings whole")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support"}, nil))
	s.Equal(false, s.readCalls(created.Id)["end_call"].(map[string]any)["enabled"], "calls left out keeps everything")
}

func (s *ConfigsSuite) TestAKeypadSetWithOnlyEnabledGetsTheDefaults() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{
		"keypad": map[string]any{"enabled": true}}})

	s.Equal(map[string]any{"enabled": true, "end_key": "#", "wait_ms": float64(2000)}, s.readCalls(created.Id)["keypad"])
}

func (s *ConfigsSuite) TestAKeypadSentWithoutEnabledIsOff() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{
		"keypad": map[string]any{"end_key": "*"}}})

	s.Equal(map[string]any{"enabled": false, "end_key": "*", "wait_ms": float64(2000)}, s.readCalls(created.Id)["keypad"],
		"the keypad is off unless a config turns it on")
}

func (s *ConfigsSuite) TestTheShortestAndLongestWaitsAreAccepted() {
	for _, wait := range []int{500, 10000} {
		created := s.createConfig(map[string]any{"name": "support-" + s.utils.uuid(), "calls": map[string]any{
			"keypad": map[string]any{"enabled": true, "wait_ms": wait}}})

		s.Equal(float64(wait), s.readCalls(created.Id)["keypad"].(map[string]any)["wait_ms"])
	}
}

func (s *ConfigsSuite) TestAKeypadWithNoEndKeyKeepsIt() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{
		"keypad": map[string]any{"enabled": true, "end_key": ""}}})

	s.Equal("", s.readCalls(created.Id)["keypad"].(map[string]any)["end_key"], "an empty end key means only the wait ends an entry")
}

func (s *ConfigsSuite) TestAKeypadIsChecked() {
	for name, keypad := range map[string]map[string]any{
		"a digit as the end key": {"enabled": true, "end_key": "1"},
		"two end keys":           {"enabled": true, "end_key": "#*"},
		"a wait too short":       {"enabled": true, "wait_ms": 499},
		"a wait too long":        {"enabled": true, "wait_ms": 10001},
	} {
		s.Run(name, func() {
			status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": "support-" + s.utils.uuid(), "calls": map[string]any{"keypad": keypad}})
			s.Equal(http.StatusBadRequest, status)
		})
	}
}

func (s *ConfigsSuite) TestCallsAreChecked() {
	destination := func(name, number string) map[string]any {
		return map[string]any{"name": name, "number": number}
	}
	many := []any{}
	for i := range 21 {
		many = append(many, destination(fmt.Sprintf("Desk %d", i), "+15550001111"))
	}
	for name, destinations := range map[string][]any{
		"number without plus":  {destination("Sales", "5550001111")},
		"number too short":     {destination("Sales", "+1555")},
		"duplicate name":       {destination("Sales", "+15550001111"), destination(" sales ", "+15550002222")},
		"empty name":           {destination("", "+15550001111")},
		"blank name":           {destination("  ", "+15550001111")},
		"too many":             many,
		"when over 1000 chars": {map[string]any{"name": "Sales", "number": "+15550001111", "when": strings.Repeat("a", 1001)}},
	} {
		s.Run(name, func() {
			calls := map[string]any{"transfer": map[string]any{"enabled": true, "destinations": destinations}}
			status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": "support-" + s.utils.uuid(), "calls": calls})
			s.Equal(http.StatusBadRequest, status)

			created := s.createConfig(map[string]any{"name": "ok-" + s.utils.uuid()})
			status, _ = s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
				map[string]any{"calls": calls})
			s.Equal(http.StatusBadRequest, status)
		})
	}
}

func (s *ConfigsSuite) TestCallsWhenIsCountedInCharactersNotBytes() {
	long := strings.Repeat("щ", 1000)
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{
		"end_call": map[string]any{"enabled": true, "when": long},
		"transfer": map[string]any{"enabled": true, "destinations": []any{
			map[string]any{"name": "Sales", "number": "+15550001111", "when": long}}},
	}})
	calls := s.readCalls(created.Id)
	s.Equal(long, calls["end_call"].(map[string]any)["when"])

	status, _ := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"calls": map[string]any{"end_call": map[string]any{"when": strings.Repeat("a", 1001)}}})
	s.Equal(http.StatusBadRequest, status)
}

func sipDestination(name, uri string) map[string]any {
	return map[string]any{"name": name, "sip_uri": uri}
}

func (s *ConfigsSuite) TestAConfigRemembersItsSipDestinations() {
	calls := callsExample()
	calls["transfer"].(map[string]any)["sip_destinations"] = []any{
		map[string]any{"name": "Queue", "sip_uri": "sips:queue@pbx.example.com", "when": "technical questions", "warm": true},
	}
	created := s.createConfig(map[string]any{"name": "support", "calls": calls})
	s.Equal(calls, s.readCalls(created.Id))
}

func (s *ConfigsSuite) TestATransferSentWithoutSipDestinationsKeepsThemAndAnEmptyListClearsThem() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{"transfer": map[string]any{
		"destinations":     []any{map[string]any{"name": "Sales", "number": "+15550001111"}},
		"sip_destinations": []any{sipDestination("Queue", "sip:queue@pbx.example.com")},
	}}})

	// A client that does not know sip_destinations saves transfer without it.
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"calls": map[string]any{"transfer": map[string]any{
			"destinations": []any{map[string]any{"name": "Billing", "number": "+15550002222"}}}}}, nil))
	transfer := s.readCalls(created.Id)["transfer"].(map[string]any)
	s.Equal([]any{map[string]any{"name": "Billing", "number": "+15550002222"}}, transfer["destinations"])
	s.Equal([]any{sipDestination("Queue", "sip:queue@pbx.example.com")}, transfer["sip_destinations"])

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "calls": map[string]any{"transfer": map[string]any{"sip_destinations": []any{}}}}, nil))
	transfer = s.readCalls(created.Id)["transfer"].(map[string]any)
	s.Nil(transfer["sip_destinations"], "an empty list clears the SIP destinations")
}

func (s *ConfigsSuite) TestANumberCannotTakeTheNameOfAStoredSipDestination() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{"transfer": map[string]any{
		"sip_destinations": []any{sipDestination("Sales", "sip:queue@pbx.example.com")},
	}}})

	// An update that leaves out sip_destinations keeps the stored list, so a number with the name
	// of a stored SIP destination must still be refused.
	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"calls": map[string]any{"transfer": map[string]any{
			"destinations": []any{map[string]any{"name": " sales ", "number": "+15550001111"}}}}})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "sip_destinations[0].name")
}

func (s *ConfigsSuite) TestASipAddressThatAVendorMustNotDialIsRefusedAtItsField() {
	for address, problem := range map[string]string{
		"sip:queue@10.0.0.5":                      "not an IP address",
		"sips:queue@[::1]":                        "not an IP address",
		"sip:pbx.example.com":                     "with a user and a host",
		"sip:queue@":                              "with a user and a host",
		"tel:+15550001111":                        "starts with sip: or sips:",
		"sip:queue@pbx.example.com;transport=udp": "parameters or headers",
		"sip:queue@pbx.example.com?X-Agent=1":     "parameters or headers",
		"sip:queue@pbx.example.com:5070":          "must not have a port",
		"sip:queue@pbx":                           "host name such as",
	} {
		s.Run(address, func() {
			calls := map[string]any{"transfer": map[string]any{"sip_destinations": []any{sipDestination("Queue", address)}}}
			status, refusal := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
				map[string]any{"name": "support-" + s.utils.uuid(), "calls": calls})
			s.Equal(http.StatusBadRequest, status)
			s.Equal("validation_failed", refusal.Code)
			s.Contains(refusal.Message, problem)
			s.Contains(refusal.ExceptionFields, "calls.transfer.sip_destinations.0.sip_uri")

			created := s.createConfig(map[string]any{"name": "ok-" + s.utils.uuid()})
			status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+created.Id,
				map[string]any{"calls": calls})
			s.Equal(http.StatusBadRequest, status)
			s.Contains(failure, problem)
		})
	}
}

func (s *ConfigsSuite) TestEverySipDestinationIsCheckedNotOnlyTheFirst() {
	status, refusal := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "calls": map[string]any{"transfer": map[string]any{"sip_destinations": []any{
			sipDestination("Queue", "sip:queue@pbx.example.com"), sipDestination("Lab", "sip:lab@10.0.0.5"),
		}}}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(refusal.ExceptionFields, "calls.transfer.sip_destinations.1.sip_uri")
	s.NotContains(refusal.ExceptionFields, "calls.transfer.sip_destinations.0.sip_uri")
}

func (s *ConfigsSuite) TestTwoSipDestinationsCannotShareAName() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "calls": map[string]any{"transfer": map[string]any{"sip_destinations": []any{
			sipDestination("Queue", "sip:queue@pbx.example.com"), sipDestination(" queue ", "sip:desk@pbx.example.com"),
		}}}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "sip_destinations[1].name")
}

func (s *ConfigsSuite) TestASipDestinationIsStoredWithoutSpacesAroundItsNameAndWhen() {
	created := s.createConfig(map[string]any{"name": "support", "calls": map[string]any{"transfer": map[string]any{
		"sip_destinations": []any{map[string]any{"name": " Queue ", "sip_uri": "sip:queue@pbx.example.com", "when": " broken "}},
	}}})

	stored := s.readCalls(created.Id)["transfer"].(map[string]any)["sip_destinations"].([]any)[0].(map[string]any)
	s.Equal("Queue", stored["name"])
	s.Equal("broken", stored["when"])
}

func (s *ConfigsSuite) TestAConfigTakesTwentySipDestinationsAndRefusesTwentyOne() {
	list := func(count int) []any {
		destinations := make([]any, count)
		for i := range destinations {
			destinations[i] = sipDestination(fmt.Sprintf("Queue %d", i), fmt.Sprintf("sip:queue%d@pbx.example.com", i))
		}
		return destinations
	}
	s.createConfig(map[string]any{"name": "twenty", "calls": map[string]any{"transfer": map[string]any{"sip_destinations": list(20)}}})

	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "twenty-one", "calls": map[string]any{"transfer": map[string]any{"sip_destinations": list(21)}}})
	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestASipDestinationNeedsAnAddress() {
	status, _ := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "support", "calls": map[string]any{"transfer": map[string]any{
			"sip_destinations": []any{map[string]any{"name": "Queue"}}}}})
	s.Equal(http.StatusBadRequest, status)
}

func (s *ConfigsSuite) TestANewVoiceConfigDefaultsToSTSFast() {
	created := s.createConfig(map[string]any{"name": "live-default-" + s.utils.uuid()})
	s.Equal(stsDefaultTarget, value(created.Sts))
	s.Equal(stsDefaultTarget, value(s.read(created.Id).Sts))
}

func (s *ConfigsSuite) TestATextConfigDoesNotDefaultToSTS() {
	created := s.createConfig(map[string]any{"name": "text-" + s.utils.uuid(), "mode": "text"})
	s.Nil(created.Sts)
	s.Nil(s.read(created.Id).Sts)
}

func (s *ConfigsSuite) TestAnExplicitEmptySTSSelectsTheCascade() {
	created := s.createConfig(map[string]any{"name": "cascade-opt-in-" + s.utils.uuid(), "sts": ""})
	s.Nil(created.Sts)
	s.Nil(s.read(created.Id).Sts)
}

func (s *ConfigsSuite) TestAVoiceConfigWithCascadeSettingsStaysCascaded() {
	withSTT := s.createConfig(map[string]any{"name": "with-stt-" + s.utils.uuid(), "stt": "stub/stub-model"})
	s.Nil(withSTT.Sts)

	withTTS := s.createConfig(map[string]any{"name": "with-tts-" + s.utils.uuid(), "tts": "stub/stub-model"})
	s.Nil(withTTS.Sts)

	withLLM := s.createConfig(map[string]any{"name": "with-llm-" + s.utils.uuid(), "llm": "stub/stub-model"})
	s.Nil(withLLM.Sts)

	withFallbacks := s.createConfig(map[string]any{"name": "with-fb-" + s.utils.uuid(), "llm_fallbacks": []string{"stub/stub-model"}})
	s.Nil(withFallbacks.Sts)

	withKeyterms := s.createConfig(map[string]any{"name": "with-kt-" + s.utils.uuid(), "keyterms": []string{"Stream"}})
	s.Nil(withKeyterms.Sts)

	withFloorControl := s.createConfig(map[string]any{
		"name":          "with-fc-" + s.utils.uuid(),
		"floor_control": map[string]any{"model": "flow-controller"},
	})
	s.Nil(withFloorControl.Sts)

	withGuardrail := s.createConfig(map[string]any{
		"name":      "with-gr-" + s.utils.uuid(),
		"guardrail": webhookGuardrail("https://example.com/check"),
	})
	s.Nil(withGuardrail.Sts)
}

func (s *ConfigsSuite) TestAVoiceConfigWithItsGuardrailSwitchedOffDefaultsToSTSFast() {
	// Catches a guardrail that screens nothing keeping a new voice agent off speech-to-speech.
	created := s.createConfig(map[string]any{
		"name":      "gr-off-" + s.utils.uuid(),
		"guardrail": "---\nenabled: false\n---\nOnly answer questions about Acme.",
	})
	s.Equal(stsDefaultTarget, value(created.Sts))
}

func (s *ConfigsSuite) TestAVoiceConfigInARegionWithoutSTSFastStaysCascaded() {
	// The suite's stub STS router only serves us, so an eu config has no sts-fast to default to.
	created := s.createConfig(map[string]any{"name": "eu-voice-" + s.utils.uuid(), "region": "eu"})
	s.Nil(created.Sts)
}

// Catches a routing policy dropped on create or read, an update that does not know the field
// moving the agent out of its regions, and a patch that cannot hand the choice back to the app.
func (s *ConfigsSuite) TestAnAgentsRoutingPolicyIsReadBackKeptByAnUpdateLeavingItOutAndClearedByAPatch() {
	name := "resident-" + s.utils.uuid()
	created := s.createConfig(map[string]any{"name": name, "routing_policy": "eu_only", "region": "eu"})
	s.Equal(RoutingPolicy("eu_only"), value(created.RoutingPolicy))

	var kept, changed AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": name, "instructions": "Be brief."}, &kept))
	s.Equal(RoutingPolicy("eu_only"), value(kept.RoutingPolicy))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": name, "routing_policy": "us_east"}, &changed))
	s.Equal(RoutingPolicy("us_east"), value(changed.RoutingPolicy))

	var cleared, reread AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"routing_policy": ""}, &cleared))
	s.Nil(cleared.RoutingPolicy, "the agent follows the app's again")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+created.Id, nil, &reread))
	s.Nil(reread.RoutingPolicy)
	policy, err := s.store.Apps.RoutingPolicy(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Equal(shardmap.PolicyClosest, policy)
}

func (s *ConfigsSuite) TestAPatchSetsAnAgentsRoutingPolicy() {
	created := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})
	s.Nil(created.RoutingPolicy)

	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"routing_policy": "us_only"}, &read))

	s.Equal(RoutingPolicy("us_only"), value(read.RoutingPolicy))
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Equal("us_only", stored.RoutingPolicy)
}

// Catches a create, update or patch that stores canada_only or us_only where the deployment has no region
// there, or refuses it with invalid_request and no field. The sync already names routing_policy.
func (s *ConfigsSuite) TestAResidencyPolicyOfAGeographyWithNoShardIsRefusedAtTheFieldOnEveryWriteOnAShardedDeployment() {
	created := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})
	sharded := s.onShardedNode()
	for _, refused := range []struct{ policy, place string }{{"canada_only", "Canada"}, {"us_only", "the US"}} {
		for _, write := range []struct{ method, path string }{
			{http.MethodPost, "/v1/agents/configs"},
			{http.MethodPut, "/v1/agents/configs/" + created.Id},
			{http.MethodPatch, "/v1/agents/configs/" + created.Id},
		} {
			label := write.method + " " + refused.policy
			status, body := sharded.call(write.method, write.path,
				map[string]any{"name": "resident-" + s.utils.uuid(), "routing_policy": refused.policy})

			message := s.refusedAt("routing_policy", writeAnswer{write: write.method, status: status, body: body})
			reason := "this deployment has no region in " + refused.place + `, where the routing_policy "` + refused.policy +
				`" keeps the work: set a different routing_policy`
			s.Contains(message, reason, label)
			s.Contains(message, "(body.routing_policy: "+refused.policy+")", label)
			s.NotContains(message, "shard_routing", label)
			var answered ErrorResponse
			s.Require().NoError(json.Unmarshal(body, &answered), label)
			s.Equal(map[string]string{"routing_policy": reason}, answered.Error.ExceptionFields, label)
		}
	}
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Empty(stored.RoutingPolicy)
	configs, err := s.store.AgentConfigs.Select(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Len(configs, 1, "the create was refused")
}

func (s *ConfigsSuite) TestAResidencyPolicyOfAGeographyWithAShardIsTakenOnAShardedDeployment() {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.onShardedNode().do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "resident-" + s.utils.uuid(), "routing_policy": "eu_only", "region": "eu"}, &created))

	s.Equal(RoutingPolicy("eu_only"), value(created.RoutingPolicy))
}

// An unsharded deployment keeps work where it lands, so no geography lacks a shard.
func (s *ConfigsSuite) TestAResidencyPolicyIsTakenOnAnUnshardedDeployment() {
	created := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "routing_policy": "us_only"})

	s.Equal(RoutingPolicy("us_only"), value(created.RoutingPolicy))
}

// Catches a value the enum does not name accepted and stored, on any of the three writes.
func (s *ConfigsSuite) TestARoutingPolicyThatIsNoneIsRefusedOnEveryWrite() {
	created := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "routing_policy": "us_only"})
	for _, sent := range []any{"eu", "EU_ONLY", "us-east", "canada", true} {
		for _, write := range []struct{ method, path string }{
			{http.MethodPost, "/v1/agents/configs"},
			{http.MethodPut, "/v1/agents/configs/" + created.Id},
			{http.MethodPatch, "/v1/agents/configs/" + created.Id},
		} {
			status, body := s.serverClient.call(write.method, write.path,
				map[string]any{"name": "resident-" + s.utils.uuid(), "routing_policy": sent})
			s.Equal(http.StatusBadRequest, status, "%s %v", write.method, sent)
			s.Contains(string(body), `"code":"validation_failed"`, "%s %v", write.method, sent)
		}
	}
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), created.Id)
	s.Require().NoError(err)
	s.Equal("us_only", stored.RoutingPolicy)
}
