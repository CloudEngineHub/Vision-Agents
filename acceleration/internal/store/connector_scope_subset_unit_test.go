package store

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectorScopeSubsetValidate(t *testing.T) {
	valid := func() ConnectorScopeSubset {
		return ConnectorScopeSubset{CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"chat:write", "files:read"}}
	}
	subset := valid()
	require.NoError(t, subset.Validate())

	for name, broken := range map[string]struct {
		field  string
		reason string
		change func(*ConnectorScopeSubset)
	}{
		"no customer":   {"customer_id", "is required", func(c *ConnectorScopeSubset) { c.CustomerID = "" }},
		"no connector":  {"connector_id", "is required", func(c *ConnectorScopeSubset) { c.ConnectorID = " " }},
		"no scopes":     {"scopes", "is empty", func(c *ConnectorScopeSubset) { c.Scopes = nil }},
		"a blank scope": {"scopes", "has a blank scope", func(c *ConnectorScopeSubset) { c.Scopes = []string{"chat:write", " "} }},
		"a scope twice": {"scopes", `lists "chat:write" twice`, func(c *ConnectorScopeSubset) { c.Scopes = []string{"chat:write", "chat:write"} }},
	} {
		subset := valid()
		broken.change(&subset)
		var invalid *ValidationError
		require.True(t, errors.As(subset.Validate(), &invalid), name)
		require.Equal(t, broken.field, invalid.Field, name)
		require.Equal(t, broken.reason, invalid.Reason, name)
	}
}
