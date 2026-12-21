package routing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The fields and their order are those the "model call timing" line wrote before the speech
// lines shared them, so the line a log view already parses is the same.
func TestALoggedCallNamesWhoseItWasThenWhatServedIt(t *testing.T) {
	owner := Owner{CustomerID: "acme", AgentID: "concierge", CallID: "ignored:owner-call"}
	config := ProviderConfig{Provider: "gemma", Model: "gemma-4", Region: "eu", BYOK: true}

	require.Equal(t, []any{
		"call", "default:lobby", "app_id", "acme", "agent_id", "concierge",
		"provider", "gemma", "model", "gemma-4", "vendor_host", "gemma.example.test",
		"region", "eu", "byok", true,
	}, LoggedCall("default:lobby", owner, config, "vendor_host", "gemma.example.test"))
}

func TestALoggedCallLeavesOutWhatItDoesNotKnow(t *testing.T) {
	require.Equal(t, []any{"call", "", "provider", "gemma", "model", "gemma-4"},
		LoggedCall("", Owner{}, ProviderConfig{Provider: "gemma", Model: "gemma-4"}))
}

func TestALoggedCallCarriesCallerAttributionAndOrigin(t *testing.T) {
	owner := Owner{
		CustomerID: "acme",
		Attribution: Attribution{
			OrganizationID:   "org-1",
			OrganizationTier: "trial",
			APIKey:           "key-abc",
			CallerKind:       CallerServer,
			UserID:           "user-7",
		},
		Caller:  Caller{IP: "203.0.113.10"},
		AgentID: "concierge",
	}
	config := ProviderConfig{Provider: "anthropic", Model: "claude-opus-5-5"}

	require.Equal(t, []any{
		"call", "c1",
		"app_id", "acme",
		"organization_id", "org-1",
		"organization_tier", "trial",
		"api_key", "key-abc",
		"caller_kind", CallerServer,
		"user_id", "user-7",
		"client_ip", "203.0.113.10",
		"agent_id", "concierge",
		"provider", "anthropic",
		"model", "claude-opus-5-5",
	}, LoggedCall("c1", owner, config))

	owner.APIKey = OriginHookChat
	owner.Caller = Caller{}
	require.Equal(t, []any{
		"call", "c2",
		"app_id", "acme",
		"organization_id", "org-1",
		"organization_tier", "trial",
		"origin", OriginHookChat,
		"caller_kind", CallerServer,
		"user_id", "user-7",
		"agent_id", "concierge",
		"provider", "anthropic",
		"model", "claude-opus-5-5",
	}, LoggedCall("c2", owner, config))
}
