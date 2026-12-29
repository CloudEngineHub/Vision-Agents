package session

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

// On a call that writes its transcript, only a typed turn's events go to the person's
// conversation (typedEvent). A guardrail's refusal of that turn is one of them, so the typed
// reply there is marked blocked; a refusal of a spoken turn stays the transcript's.
func TestAGuardrailsRefusalOfATypedTurnGoesToTheConversation(t *testing.T) {
	s := &Session{}
	s.typeInto("Remind them to stretch")

	require.True(t, s.typedEvent(agent.Responding{TurnID: "turn-typed", Prompt: "Remind them to stretch"}))
	require.True(t, s.typedEvent(agent.Blocked{TurnID: "turn-typed", Kind: "decision_model"}))

	require.False(t, s.typedEvent(agent.Responding{TurnID: "turn-spoken", Prompt: "what is the weather"}))
	require.False(t, s.typedEvent(agent.Blocked{TurnID: "turn-spoken", Kind: "decision_model"}))
}

func TestTurnIDOfGuardrailFailed(t *testing.T) {
	s := &Session{}
	s.typeInto("Remind them to stretch")

	require.Equal(t, "turn-typed", turnIDOf(agent.GuardrailFailed{TurnID: "turn-typed", Kind: "decision_model"}))
	require.True(t, s.typedEvent(agent.Responding{TurnID: "turn-typed", Prompt: "Remind them to stretch"}))
	require.True(t, s.typedEvent(agent.GuardrailFailed{TurnID: "turn-typed", Kind: "decision_model"}))
	require.False(t, s.typedEvent(agent.GuardrailFailed{TurnID: "turn-spoken", Kind: "decision_model"}))
}
