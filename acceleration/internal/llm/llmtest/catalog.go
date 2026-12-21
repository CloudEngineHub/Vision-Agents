package llmtest

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

// CatalogModels is every language model of provider that router.yaml routes to or the vendor
// price list prices.
func CatalogModels(t testing.TB, provider string) []string {
	config, err := routing.DefaultConfig()
	require.NoError(t, err)
	var models []string
	for _, declared := range config[routing.LLM].Providers {
		if declared.Provider == provider {
			models = append(models, declared.Model)
		}
	}
	for _, entry := range prices.Vendor().Entries {
		if entry.Modality == string(routing.LLM) && entry.Provider == provider {
			models = append(models, entry.Model)
		}
	}
	require.NotEmpty(t, models)
	return models
}
