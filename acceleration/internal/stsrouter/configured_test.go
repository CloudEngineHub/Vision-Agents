package stsrouter

import (
	"os"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// configuration is every variable a speech-to-speech factory here reads its key from.
var configuration = map[string]string{
	"DASHSCOPE_API_KEY": "key",
	"FISH_API_KEY":      "key",
	"GOOGLE_API_KEY":    "key",
	"META_API_KEY":      "key",
	"OPENAI_API_KEY":    "key",
	"OPENAI_EU_API_KEY": "key",
	"XAI_API_KEY":       "key",
}

// configure sets every variable in configuration except leftOut, which it clears along with
// its numbered siblings (NAME_1 and on), since keypool reads those too.
func (s *STSRouterSuite) configure(leftOut ...string) {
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

func (s *STSRouterSuite) TestEverySpeechModelInTheCatalogIsReadyOnceItsConfigIsSet() {
	s.configure()
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	registry := DefaultRegistry()

	for _, provider := range config[routing.STS].Providers {
		s.NoError(registry.Ready(provider.Provider, provider.Model), provider.Name())
	}
}

func (s *STSRouterSuite) TestASpeechModelWithoutItsKeyIsListedUnavailableAndNotCountedAsAVendorFailure() {
	s.configure("XAI_API_KEY")
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := New(Options{Config: config[routing.STS], Registry: DefaultRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	var xaiModel, openaiModel string
	available := map[string]bool{}
	for _, candidate := range router.Providers(s.ctx) {
		if candidate.Config.Provider == "xai" && xaiModel == "" {
			xaiModel = candidate.Config.Name()
		}
		if candidate.Config.Provider == "openai" && openaiModel == "" {
			openaiModel = candidate.Config.Name()
		}
		available[candidate.Config.Name()] = candidate.Health.Available
	}
	s.Require().NotEmpty(xaiModel, "the catalog must hold at least one xai speech model")
	s.Require().NotEmpty(openaiModel, "the catalog must hold at least one openai speech model")
	avail, ok := available[xaiModel]
	s.Require().True(ok)
	s.False(avail, "a speech model whose key is unset must be listed unavailable")
	avail, ok = available[openaiModel]
	s.Require().True(ok)
	s.True(avail, "a speech model whose key is set stays available")

	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: xaiModel})
	s.Require().Error(err)
	s.ErrorContains(err, "XAI_API_KEY")
	s.NotErrorIs(err, routing.ErrVendorsFailed, "a missing deployment key is not a vendor failure")
}
