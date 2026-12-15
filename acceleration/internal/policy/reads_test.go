package policy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// Defect: a router with no enforcer (no database) or no usage service read as funded false, or
// as a nil enforcer's panic, rather than as nothing read.
func TestFundedIsNotReadWithNoEnforcerOrUsageService(t *testing.T) {
	for name, enforcer := range map[string]*Enforcer{"no enforcer": nil, "no usage service": {}} {
		funded, ok, err := enforcer.Funded(t.Context(), []string{"org-1"})
		require.NoError(t, err, name)
		require.False(t, ok, name)
		require.Nil(t, funded, name)
	}
}

// Defect: a deployment with no enforcer or no usage service read as one that reads usage, so the
// usage report is served from a nil client, or a deployment that has one read as none.
func TestAnEnforcerReadsUsageOnlyWithAUsageService(t *testing.T) {
	require.False(t, (*Enforcer)(nil).ReadsUsage(), "no enforcer")
	require.False(t, (&Enforcer{}).ReadsUsage(), "no usage service")
	require.True(t, (&Enforcer{settings: Settings{Usage: &usage.Client{}}}).ReadsUsage(), "a usage service")
}
