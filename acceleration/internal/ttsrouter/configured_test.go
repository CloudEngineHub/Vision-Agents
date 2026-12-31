package ttsrouter

import (
	"encoding/json"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"os"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// configuration is every variable a text-to-speech factory here reads its key or endpoint
// from: the names each package under internal/tts passes to keypool.FromEnv and os.Getenv.
var configuration = map[string]string{
	"VERTEX_PROJECT_ID":  "project",
	"ASSEMBLYAI_API_KEY": "key",
	"BASETEN_API_KEY":    "key",
	"CARTESIA_API_KEY":   "key",
	"ELEVENLABS_API_KEY": "key",
	"FISH_API_KEY":       "key",
	"GOOGLE_API_KEY":     "key",
	"INWORLD_API_KEY":    "key",
	"MISTRAL_API_KEY":    "key",
	"SPEECHIFY_API_KEY":  "key",
	"BREEZE_WS_URL":      "wss://breeze.example.invalid",
	"S2PRO_WS_URL":       "wss://s2pro.example.invalid",
}

// configure sets every variable in configuration but the ones left out, which it clears
// along with their numbered siblings (NAME_1 and on), since keypool reads those too.
func (s *TTSRouterSuite) configure(leftOut ...string) {
	for name, value := range configuration {
		s.T().Setenv(name, value)
	}
	for _, name := range leftOut {
		s.T().Setenv(name, "")
		for _, pair := range os.Environ() {
			if key, _, _ := strings.Cut(pair, "="); strings.HasPrefix(key, name+"_") {
				s.T().Setenv(key, "")
			}
		}
	}
}

func (s *TTSRouterSuite) TestEveryVoiceInTheCatalogIsReadyOnceItsConfigIsSet() {
	s.configure()
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	live := DefaultRegistry()
	RegisterMock(live)
	recorded := DefaultRecorderRegistry()

	for _, provider := range config[routing.TTS].Providers {
		instance := routing.Spec{Model: provider.Model, Region: provider.Region, BaseURL: provider.Endpoint}
		s.NoError(live.ReadyAs(provider.Provider, instance), provider.Name())
		s.NoError(recorded.ReadyAs(provider.Provider, instance), provider.Name())
	}
}

func (s *TTSRouterSuite) TestAVoiceWithoutItsEndpointIsListedUnavailableAndRefusedNamingIt() {
	s.configure("BREEZE_WS_URL")
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := New(Options{Config: config[routing.TTS], Registry: DefaultRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	availableUS := map[string]bool{}
	availableEU := map[string]bool{}
	for _, candidate := range router.Providers(s.ctx) {
		switch candidate.Config.Region {
		case pricing.RegionUS:
			availableUS[candidate.Config.Name()] = candidate.Health.Available
		case pricing.RegionEU:
			availableEU[candidate.Config.Name()] = candidate.Health.Available
		}
	}
	s.False(availableUS["breeze/breeze-tts-2"])
	s.True(availableUS["elevenlabs/eleven_flash_v2_5"], "a voice whose key is set stays available")
	s.False(availableEU["elevenlabs/eleven_flash_v2_5"], "an EU voice whose ELEVENLABS_EU_API_KEY is unset is unavailable")

	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: "breeze/breeze-tts-2"})
	s.ErrorContains(err, "breeze: websocket url is required (set BREEZE_WS_URL)")
}

func (s *TTSRouterSuite) TestARecordingVoiceWithoutItsKeyIsNotReady() {
	s.configure("ELEVENLABS_API_KEY")

	s.ErrorContains(DefaultRecorderRegistry().Ready("elevenlabs", "eleven_multilingual_v2"),
		"elevenlabs: api key is required (set ELEVENLABS_API_KEY)")
}

// A Mistral overwrite may name a voice and nothing else: a field the factory has no use for
// is refused rather than dropped.
func (s *TTSRouterSuite) TestAMistralOverwriteRefusesAFieldItHasNoUseFor() {
	registry := DefaultRegistry()
	spec := routing.Spec{APIKey: "key", Model: "voxtral-mini-tts-3-1", Overwrites: json.RawMessage(`{"speed":1.2}`)}

	_, err := registry.Build("mistral", spec)

	s.ErrorContains(err, `the overwrites have no field "speed"`)

	spec.Overwrites = json.RawMessage(`{"voice_id":"a-voice"}`)
	voice, err := registry.Build("mistral", spec)
	s.Require().NoError(err)
	voiced, ok := voice.(tts.Voiced)
	s.Require().True(ok)
	s.Equal("a-voice", voiced.Voice(), "the overwrite names the voice")
	s.Require().NoError(voice.Close())
}
