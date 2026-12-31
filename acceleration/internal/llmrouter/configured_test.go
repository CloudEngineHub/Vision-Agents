package llmrouter

import (
	"os"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// configuration is every variable an LLM factory here reads its key, account or endpoint
// from: the names each package under internal/llm passes to keypool.Getenv, keypool.FromEnv
// and os.Getenv.
var configuration = map[string]string{
	"VERTEX_PROJECT_ID":          "project",
	"ANTHROPIC_API_KEY":          "key",
	"ATLASCLOUD_API_KEY":         "key",
	"BASETEN_API_KEY":            "key",
	"CEREBRAS_API_KEY":           "key",
	"CLOUDFLARE_ACCOUNT_ID":      "account",
	"CLOUDFLARE_API_KEY":         "key",
	"COREWEAVE_API_KEY":          "key",
	"DASHSCOPE_API_KEY":          "key",
	"DEEPINFRA_API_KEY":          "key",
	"DIGITALOCEAN_INFERENCE_KEY": "key",
	"FIREWORKS_API_KEY":          "key",
	"GEMMA_API_KEY":              "key",
	"GEMMA_BASE_URL":             "https://gemma.example.invalid/v1/",
	"GMI_API_KEY":                "key",
	"GOOGLE_API_KEY":             "key",
	"INCEPTRON_API_KEY":          "key",
	"IONET_API_KEY":              "key",
	"META_API_KEY":               "key",
	"MINIMAX_API_KEY":            "key",
	"MISTRAL_API_KEY":            "key",
	"MOONDREAM_API_KEY":          "key",
	"NEXTBIT_API_KEY":            "key",
	"NOVITA_API_KEY":             "key",
	"OLLAMA_API_KEY":             "key",
	"OPENAI_API_KEY":             "key",
	"PARASAIL_API_KEY":           "key",
	"PHALA_API_KEY":              "key",
	"QIANFAN_API_KEY":            "key",
	"SAIL_API_KEY":               "key",
	"SILICONFLOW_API_KEY":        "key",
	"TOGETHER_API_KEY":           "key",
	"VENICE_API_KEY":             "key",
	"WAFER_API_KEY":              "key",
	"XAI_API_KEY":                "key",
}

// configure sets every variable in configuration except leftOut, which it clears along with
// its numbered siblings (NAME_1 and on), since keypool reads those too. Vertex project vars
// are cleared so EU Vertex endpoints do not trigger ambient ADC/GCE metadata probes during tests.
func (s *LLMRouterSuite) configure(leftOut ...string) {
	s.T().Setenv("VERTEX_PROJECT_ID", "")
	s.T().Setenv("GOOGLE_CLOUD_PROJECT", "")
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

func (s *LLMRouterSuite) TestEveryUSModelInTheCatalogIsReadyOnceItsConfigIsSet() {
	s.configure()
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	registry := DefaultRegistry()
	RegisterMock(registry)

	for _, provider := range config[routing.LLM].Providers {
		if provider.Region != "" && provider.Region != pricing.DefaultRegion {
			continue
		}
		s.NoError(registry.ReadyAs(provider.Provider,
			routing.Spec{Model: provider.Model, Region: provider.Region, BaseURL: provider.Endpoint}), provider.Name())
	}
}

func (s *LLMRouterSuite) TestAModelWithoutItsKeyIsListedUnavailableAndNotCountedAsAVendorFailure() {
	s.configure("TOGETHER_API_KEY", "OPENAI_EU_API_KEY")
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := New(Options{Config: config[routing.LLM], Registry: DefaultRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	var togetherModel, openaiUSModel, openaiEUModel string
	availableUS := map[string]bool{}
	availableEU := map[string]bool{}
	for _, candidate := range router.Providers(s.ctx) {
		if candidate.Config.Provider == "together" && togetherModel == "" {
			togetherModel = candidate.Config.Name()
		}
		switch candidate.Config.Region {
		case pricing.RegionUS:
			if candidate.Config.Provider == "openai" && openaiUSModel == "" {
				openaiUSModel = candidate.Config.Name()
			}
			availableUS[candidate.Config.Name()] = candidate.Health.Available
		case pricing.RegionEU:
			if candidate.Config.Provider == "openai" && openaiEUModel == "" {
				openaiEUModel = candidate.Config.Name()
			}
			availableEU[candidate.Config.Name()] = candidate.Health.Available
		}
	}
	s.Require().NotEmpty(togetherModel, "the catalog must hold at least one together model")
	s.Require().NotEmpty(openaiUSModel, "the catalog must hold at least one US openai model")
	s.Require().NotEmpty(openaiEUModel, "the catalog must hold at least one EU openai model")
	avail, ok := availableUS[togetherModel]
	s.Require().True(ok)
	s.False(avail, "a model whose key is unset must be listed unavailable")
	avail, ok = availableUS[openaiUSModel]
	s.Require().True(ok)
	s.True(avail, "a model whose key is set stays available")
	avail, ok = availableEU[openaiEUModel]
	s.Require().True(ok)
	s.False(avail, "an EU model whose OPENAI_EU_API_KEY is unset is unavailable")

	// Asking for the unconfigured model directly must refuse naming the missing variable
	// without blaming the vendor (ErrVendorsFailed).
	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: togetherModel})
	s.Require().Error(err)
	s.ErrorContains(err, "TOGETHER_API_KEY")
	s.NotErrorIs(err, routing.ErrVendorsFailed, "a missing deployment key is not a vendor failure")
}
