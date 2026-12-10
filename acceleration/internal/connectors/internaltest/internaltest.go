// Package internaltest holds an internal connector for tests: a manifest with internal: true that
// no router build ships. Tests seed it beside the built-ins, so import it only from _test.go files.
package internaltest

import "embed"

// ID is the internal connector's id, and its file in FS is ID + ".yaml".
const ID = "internal_data"

// FS holds the internal connector's manifest, in the layout store.ConnectorDefinitions.Seed reads.
//
//go:embed internal_data.yaml
var FS embed.FS
