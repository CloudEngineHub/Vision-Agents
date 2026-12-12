package providers_test

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// builtInManifest reads and parses the built-in manifest with this id.
func builtInManifest(t *testing.T, id string) core.Manifest {
	raw, err := fs.ReadFile(providers.FS, id+".yaml")
	require.NoError(t, err)
	manifest, err := core.ParseManifest(raw)
	require.NoError(t, err)
	return manifest
}
