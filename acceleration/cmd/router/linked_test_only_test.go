package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The router seeds providers.FS alone, so a package that holds connectors for tests must not be
// linked into it.
func TestTheRouterDoesNotLinkTheTestOnlyConnectors(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	require.NoError(t, err, string(out))

	linked := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Contains(t, linked, "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers", "the list is the router's")
	for _, path := range linked {
		require.NotContains(t, path, "/connectors/internaltest", "linked into the router")
	}
}
