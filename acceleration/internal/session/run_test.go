package session

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

func TestARunSaysItsLastAnswerWasCutOffAndNotAnEarlierOne(t *testing.T) {
	var run RunOutcome

	run.see(agent.Responded{Text: "Let me", PendingWork: true, IncompleteReason: llm.ReasonMaxOutputTokens})
	require.Equal(t, llm.ReasonMaxOutputTokens, run.IncompleteReason)

	run.see(agent.Responded{Text: "It is."})
	require.Equal(t, "It is.", run.FinalText)
	require.Empty(t, run.IncompleteReason)
}
