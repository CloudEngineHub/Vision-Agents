// Package routingtest holds what tests of a resource's routes share.
package routingtest

import "github.com/danielgtaylor/huma/v2"

// Config is the Huma configuration that a test router mounts a resource's controllers with.
func Config() huma.Config {
	return huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI:    "3.1.0",
			Info:       &huma.Info{Title: "test", Version: "0"},
			Components: &huma.Components{Schemas: huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)},
		},
		Formats:       huma.DefaultFormats,
		DefaultFormat: "application/json",
	}
}
